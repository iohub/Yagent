package ptc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"yagent/internal/toolspec"
)

// RunStats 是一次运行的宿主侧统计：tool_calls 由宿主计数（不信 runner 的自报），
// distinct_tools 是本次调过的不同工具数，wall_ms 是宿主墙钟（§11.1）。
type RunStats struct {
	ToolCalls     int   `json:"tool_calls"`
	DistinctTools int   `json:"distinct_tools"`
	WallMS        int64 `json:"wall_ms"`
}

// RunError 是脚本级失败（运行时异常 / 超限 / 超时）的结构化描述。
type RunError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
	Code    string `json:"code,omitempty"`
}

// RunResult 是 ptc_run 的宿主返回值。Emitted 是唯一回灌给模型的内容（中间工具结果
// 一个字节都不进上下文）。Gate 由上层对最终返回值做，本包不 gate。
type RunResult struct {
	OK          bool          `json:"ok"`
	Emitted     []interface{} `json:"emitted"`
	Stats       RunStats      `json:"stats"`
	Truncated   bool          `json:"truncated"`
	Diagnostics Diagnostics   `json:"diagnostics,omitempty"`
	Error       *RunError     `json:"error,omitempty"`
	CheckRan    bool          `json:"-"`
}

// CheckResult 是 ptc_check / ptc_write / ptc_edit 的校验段。
type CheckResult struct {
	OK          bool        `json:"ok"`
	SHA256      string      `json:"sha256"`
	Diagnostics Diagnostics `json:"diagnostics"`
	Lines       int         `json:"lines"`
}

// WriteResult 是 ptc_write 的宿主返回值（与 §5 的 {name,path,sha256,lines,check} 对齐）。
// OK 表示「文件已落盘」；是否通过静态校验看 Check.OK。
type WriteResult struct {
	OK     bool        `json:"ok"`
	Name   string      `json:"name"`
	Path   string      `json:"path"`
	SHA256 string      `json:"sha256"`
	Lines  int         `json:"lines"`
	Check  CheckResult `json:"check"`
}

// EditResult 是 ptc_edit 的宿主返回值（§5：{applied, diff, sha256, lines, check}）。
type EditResult struct {
	OK      bool        `json:"ok"`
	Applied int         `json:"applied"`
	Diff    string      `json:"diff"`
	SHA256  string      `json:"sha256"`
	Lines   int         `json:"lines"`
	Check   CheckResult `json:"check"`
}

// ReadResult 是 ptc_read 的返回值：行号化内容 + 供下一次 ptc_edit 用的 sha256。
type ReadResult struct {
	Content    string `json:"content"`
	SHA256     string `json:"sha256"`
	TotalLines int    `json:"total_lines"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	Truncated  bool   `json:"truncated"`
}

// ScriptInfo 是 ptc_help(topic="scripts") 列表里的一条：实时反映磁盘现状（§4.4）。
type ScriptInfo struct {
	Name        string `json:"name"`
	Lines       int    `json:"lines"`
	Bytes       int64  `json:"bytes"`
	SHA256      string `json:"sha256"`
	UpdatedAt   string `json:"updated_at"`
	LastRunOK   bool   `json:"last_run_ok"`
	LastCheckOK bool   `json:"last_check_ok"`
}

// toolResultFrame 是宿主 → runner 的 tool_result 帧（§10）。
// Result 不带 omitempty：工具可能返回 ""/0/false，省略了 runner 会读成 None。
type toolResultFrame struct {
	Type   string           `json:"type"`
	ID     int              `json:"id"`
	OK     bool             `json:"ok"`
	Result interface{}      `json:"result"`
	Error  *toolResultError `json:"error,omitempty"`
}

type toolResultError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// RunScript 校验（缓存命中则跳过）→ 子进程执行 → 收集 emit。整条在 flock 临界区内。
//
// 返回的 error 是宿主级失败（InvalidName / UnsafeRoot / UnsafeFile / ScriptMissing /
// RunnerMissing …）；脚本级失败（校验诊断 / 运行时异常 / 超限 / 超时）走 RunResult。
func RunScript(ctx context.Context, projectPath, name, entry string, args map[string]interface{}, m Manifest, port toolspec.PTCPort, lim Limits) (RunResult, error) {
	lim = lim.withDefaults()
	if entry == "" {
		entry = "main"
	}
	if args == nil {
		args = map[string]interface{}{}
	}

	p, err := Resolve(projectPath, name)
	if err != nil {
		return RunResult{}, err
	}
	unlock, err := Lock(p.Dir)
	if err != nil {
		return RunResult{}, err
	}
	defer unlock()

	source, sha, err := readScriptSource(p)
	if err != nil {
		return RunResult{}, err
	}

	// 步骤 2：state.json 的 cache_key 命中就跳过校验；未命中现跑一次并记回 state。
	diag, curState, ran, err := ensureChecked(ctx, projectPath, p, name, source, sha, m, lim)
	if err != nil {
		return RunResult{}, err
	}
	if len(diag.Issues) > 0 {
		// 校验失败：直接返回诊断，不执行（未校验的代码永远不跑，§8）。
		return RunResult{OK: false, Diagnostics: diag, CheckRan: ran}, nil
	}

	runCtx, cancel := context.WithTimeout(ctx, lim.Timeout)
	defer cancel()

	started := time.Now()
	var (
		emitted   []interface{}
		emitBytes int
		toolCalls int
		distinct  = map[string]bool{}
	)
	statsNow := func() RunStats {
		return RunStats{ToolCalls: toolCalls, DistinctTools: len(distinct), WallMS: time.Since(started).Milliseconds()}
	}
	failed := func(kind, msg string, line int) RunResult {
		return RunResult{OK: false, Stats: statsNow(), CheckRan: ran, Error: &RunError{Kind: kind, Code: kind, Message: msg, Line: line}}
	}

	sess, err := startSession(runCtx, projectPath, lim, "--run")
	if err != nil {
		if runCtx.Err() != nil {
			// ctx 先到期（Start 之前就死了）：按超时算，而不是 Launch。
			return failed("Timeout", fmt.Sprintf("脚本执行超过 %s 被终止", lim.Timeout), 0), nil
		}
		return RunResult{}, err
	}
	defer sess.Close()

	if err := sess.begin(name, m, lim, entry, args, source); err != nil {
		return RunResult{}, err
	}

	limit := frameLimit(lim)
	for {
		f, readErr := sess.recv(limit)
		if readErr != nil {
			if errors.Is(readErr, errFrameTooLarge) {
				return failed("LimitExceeded", "runner 发来的协议帧超过上限（emit 的值太大）", 0), nil
			}
			if runCtx.Err() != nil {
				return failed("Timeout", fmt.Sprintf("脚本执行超过 %s 被终止（进程组已 SIGKILL）", lim.Timeout), 0), nil
			}
			// 子进程在给出 done/error 之前就退出了。
			_ = sess.wait()
			msg := "PTC 执行器未给出结果就退出了"
			if code := exitCodeOf(sess.cmd); code != 0 {
				msg = fmt.Sprintf("PTC 执行器异常退出（exit %d）", code)
			}
			if tail := sess.stderr.String(); tail != "" {
				msg += "：" + tail
			}
			return failed("Launch", msg, 0), nil
		}

		switch f.Type {
		case "tool_call":
			toolCalls++
			// 超限即终止（不是"拒绝这一次继续跑"）：预算存在的意义是给脚本上界。
			if lim.MaxToolCalls > 0 && toolCalls > lim.MaxToolCalls {
				return failed("LimitExceeded", fmt.Sprintf("工具调用次数超过预算 %d，本次 run 已终止", lim.MaxToolCalls), 0), nil
			}
			resp := handleToolCall(runCtx, f, m, port, lim, distinct)
			if sErr := sess.send(resp); sErr != nil {
				return RunResult{}, sErr
			}
		case "emit":
			var v interface{}
			if len(f.Value) > 0 {
				if uErr := json.Unmarshal(f.Value, &v); uErr != nil {
					return failed("Launch", fmt.Sprintf("runner 的 emit 帧不可解析: %v", uErr), 0), nil
				}
			}
			emitBytes += len(f.Value)
			if lim.MaxEmitBytes > 0 && emitBytes > lim.MaxEmitBytes {
				return failed("LimitExceeded", fmt.Sprintf("emit 总量超过预算 %d 字节，本次 run 已终止", lim.MaxEmitBytes), 0), nil
			}
			emitted = append(emitted, v)
		case "done":
			st := statsNow()
			if curState != nil {
				next := *curState
				next.LastRun = &st
				if wErr := WriteState(p, &next); wErr != nil {
					return RunResult{}, wErr
				}
			}
			if emitted == nil {
				emitted = []interface{}{}
			}
			return RunResult{OK: true, Emitted: emitted, Stats: st, Truncated: false, CheckRan: ran}, nil
		case "error":
			re := &RunError{Kind: "Runtime", Code: "Runtime", Message: "脚本运行失败"}
			if f.Error != nil {
				if f.Error.Kind != "" {
					re.Kind = f.Error.Kind
				}
				if f.Error.Message != "" {
					re.Message = f.Error.Message
				}
				re.Line = f.Error.Line
				if f.Error.Code != "" {
					re.Code = f.Error.Code
				}
			}
			return RunResult{OK: false, Stats: statsNow(), CheckRan: ran, Error: re}, nil
		case "check_failed":
			d := BudgetIssues(f.Issues, lim.MaxDiagnostics, lim.MaxDiagBytes)
			d.Elided += f.Elided
			return RunResult{OK: false, Diagnostics: d, Stats: statsNow(), CheckRan: ran}, nil
		}
		// 其它帧（如 --check 才会发的 check_ok）忽略，等下一条终止帧。
	}
}

// handleToolCall 是宿主侧的准入边界（§3 D4）：脚本发来的每个 tool_call 都要过
// manifest 准入（未知工具回错，不抛给 runner）→ port.PTCCall（内部再走 Lookup/Callers/Guard）。
func handleToolCall(ctx context.Context, f frame, m Manifest, port toolspec.PTCPort, lim Limits, distinct map[string]bool) toolResultFrame {
	resp := toolResultFrame{Type: "tool_result", ID: f.ID}
	if _, ok := m.Entry(f.Tool); !ok {
		resp.Error = &toolResultError{Code: "UnknownTool", Message: fmt.Sprintf("工具 %s 不在本次 manifest 里", f.Tool)}
		return resp
	}
	distinct[f.Tool] = true
	if port == nil {
		resp.Error = &toolResultError{Code: "Unavailable", Message: "宿主没有装配工具端口"}
		return resp
	}
	argsJSON := strings.TrimSpace(string(f.Args))
	if argsJSON == "" || argsJSON == "null" {
		argsJSON = "{}"
	}
	result, err := port.PTCCall(ctx, f.Tool, argsJSON)
	if err != nil {
		code := CodeOf(err)
		if code == "" {
			code = "ToolError"
		}
		resp.Error = &toolResultError{Code: code, Message: err.Error()}
		return resp
	}
	// 单次结果硬上限：超限回错、不截断（截断后的 JSON 不再是合法结构，§11.1）。
	if lim.MaxResultBytes > 0 {
		if raw, mErr := json.Marshal(result); mErr == nil && len(raw) > lim.MaxResultBytes {
			resp.Error = &toolResultError{
				Code:    "ResultTooLarge",
				Message: fmt.Sprintf("工具 %s 的结果 %d 字节超过上限 %d（不会被截断）", f.Tool, len(raw), lim.MaxResultBytes),
			}
			return resp
		}
	}
	resp.OK = true
	resp.Result = result
	return resp
}

// ensureChecked 决定这次要不要跑校验（§8）：state.json 的 cache_key 与当前
// (内容 sha256, manifest hash, validator version) 一致且上次通过 → 跳过；否则跑
// CheckSource 并把结果记回 state。ran 表示这次真的跑了校验（缓存命中为 false）。
func ensureChecked(ctx context.Context, projectPath string, p *Paths, name, source, sha string, m Manifest, lim Limits) (Diagnostics, *State, bool, error) {
	key := CacheKey(sha, m.Hash)
	prev, err := ReadState(p)
	if err != nil {
		return Diagnostics{}, nil, false, err
	}
	if StateCacheFresh(prev, key) {
		return Diagnostics{}, prev, false, nil
	}
	diag, err := CheckSource(ctx, projectPath, name, source, m, lim)
	if err != nil {
		return Diagnostics{}, prev, false, err
	}
	ok := len(diag.Issues) == 0
	st, err := recordCheck(p, prev, sha, key, ok, &diag, lim)
	if err != nil {
		return Diagnostics{}, nil, true, err
	}
	return diag, st, true, nil
}

// recordCheck 把一次校验的结果记进 state 并原子写回：fail_streak 成功清零、失败 +1；
// 连续失败 ≥ MaxCheckFailures 时在诊断尾部追加一条软提示（不硬阻断 —— 模型仍然可以
// 用 ptc_edit 继续修，§12）。
func recordCheck(p *Paths, prev *State, sha, key string, ok bool, diag *Diagnostics, lim Limits) (*State, error) {
	st := &State{
		SHA256:    sha,
		CacheKey:  key,
		CheckOK:   ok,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if prev != nil {
		st.LastRun = prev.LastRun
		st.FailStreak = prev.FailStreak
	}
	if ok {
		st.FailStreak = 0
	} else {
		st.FailStreak++
		if lim.MaxCheckFailures > 0 && st.FailStreak >= lim.MaxCheckFailures {
			diag.Issues = append(diag.Issues, softHintIssue(st.FailStreak))
		}
		st.Diagnostics = diag.Issues
		st.Elided = diag.Elided
	}
	if err := WriteState(p, st); err != nil {
		return st, err
	}
	return st, nil
}

// softHintIssue 是连续校验失败后的软提示（§12：先 ptc_read + ptc_help 复核签名）。
func softHintIssue(streak int) Issue {
	return Issue{
		Kind:    "Hint",
		Message: fmt.Sprintf("连续 %d 次校验失败（fail_streak=%d）", streak, streak),
		Line:    1,
		Col:     1,
		Hint:    "先 ptc_read + ptc_help 复核签名，再决定下一次 ptc_edit 改什么",
	}
}

// CheckScript 只校验不执行（ptc_check）。整条在 flock 临界区内。
func CheckScript(ctx context.Context, projectPath, name string, m Manifest, lim Limits) (CheckResult, error) {
	lim = lim.withDefaults()
	p, err := Resolve(projectPath, name)
	if err != nil {
		return CheckResult{}, err
	}
	unlock, err := Lock(p.Dir)
	if err != nil {
		return CheckResult{}, err
	}
	defer unlock()

	source, sha, err := readScriptSource(p)
	if err != nil {
		return CheckResult{}, err
	}
	diag, _, _, err := ensureChecked(ctx, projectPath, p, name, source, sha, m, lim)
	if err != nil {
		return CheckResult{}, err
	}
	return CheckResult{OK: len(diag.Issues) == 0, SHA256: sha, Diagnostics: diag, Lines: countLines(source)}, nil
}

// WriteScript 创建脚本（ptc_write）。已存在且 overwrite=false → Exists（引导改用 ptc_edit）；
// 预检字节/行数（超限 TooLarge）→ 原子写 → 紧接着 CheckSource 并写 state。整条在 flock 内。
//
// 没有 ctx 参数：校验的超时由 lim.Timeout 在 CheckSource 内建（与 ptc_run 同一份预算）。
func WriteScript(projectPath, name, code string, overwrite bool, lim Limits, m Manifest) (*WriteResult, error) {
	lim = lim.withDefaults()
	p, err := Resolve(projectPath, name)
	if err != nil {
		return nil, err
	}
	unlock, err := Lock(p.Dir)
	if err != nil {
		return nil, err
	}
	defer unlock()

	if _, statErr := os.Lstat(p.Script); statErr == nil {
		if !overwrite {
			return nil, &Error{
				Code:    CodeExists,
				Message: fmt.Sprintf("脚本 %s 已存在", name),
				Hint:    "首版用 ptc_write；之后一律用 ptc_edit 增量修改",
			}
		}
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return nil, &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("Lstat %s 失败: %v", filepath.Base(p.Script), statErr), Hint: hintUnsafeFile, Err: statErr}
	}

	if err := precheckSize(code, lim); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(p.Script, []byte(code), 0o600); err != nil {
		return nil, err
	}

	ctx := context.Background()
	sha := sha256Hex([]byte(code))
	diag, err := CheckSource(ctx, projectPath, name, code, m, lim)
	if err != nil {
		return nil, err
	}
	prev, stateErr := ReadState(p)
	if stateErr != nil {
		return nil, stateErr
	}
	ok := len(diag.Issues) == 0
	if _, err := recordCheck(p, prev, sha, CacheKey(sha, m.Hash), ok, &diag, lim); err != nil {
		return nil, err
	}
	lines := countLines(code)
	return &WriteResult{
		OK:     true,
		Name:   name,
		Path:   p.Script,
		SHA256: sha,
		Lines:  lines,
		Check:  CheckResult{OK: ok, SHA256: sha, Diagnostics: diag, Lines: lines},
	}, nil
}

// EditScript 是 ptc_edit：读文件 → base_sha256 比对（不等 → Stale）→ ApplyEdits（整批原子）
// → 原子写 → CheckSource → state。整条在 flock 临界区内。
func EditScript(projectPath, name, baseSHA string, edits []Edit, lim Limits, m Manifest) (*EditResult, error) {
	lim = lim.withDefaults()
	p, err := Resolve(projectPath, name)
	if err != nil {
		return nil, err
	}
	unlock, err := Lock(p.Dir)
	if err != nil {
		return nil, err
	}
	defer unlock()

	source, sha, err := readScriptSource(p)
	if err != nil {
		return nil, err
	}
	if baseSHA != sha {
		return nil, &Error{
			Code:    CodeStale,
			Message: fmt.Sprintf("base_sha256 不是当前脚本的哈希（当前 sha256 是 %s）", sha),
			Hint:    "先 ptc_read 拿最新 sha256 再编辑",
		}
	}
	outcome, err := ApplyEdits(source, edits)
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(p.Script, []byte(outcome.Content), 0o600); err != nil {
		return nil, err
	}

	ctx := context.Background()
	newSHA := sha256Hex([]byte(outcome.Content))
	diag, err := CheckSource(ctx, projectPath, name, outcome.Content, m, lim)
	if err != nil {
		return nil, err
	}
	prev, stateErr := ReadState(p)
	if stateErr != nil {
		return nil, stateErr
	}
	ok := len(diag.Issues) == 0
	if _, err := recordCheck(p, prev, newSHA, CacheKey(newSHA, m.Hash), ok, &diag, lim); err != nil {
		return nil, err
	}
	return &EditResult{
		OK:      true,
		Applied: outcome.Applied,
		Diff:    outcome.Diff,
		SHA256:  newSHA,
		Lines:   outcome.Lines,
		Check:   CheckResult{OK: ok, SHA256: newSHA, Diagnostics: diag, Lines: outcome.Lines},
	}, nil
}

// ReadScript 行号化读回脚本（`<n>\t<line>`）。startLine <= 0 按 1；maxLines <= 0 表示读到尾。
// 只读、不加锁：原子写保证读到的永远是完整的一份（旧版或新版）。
func ReadScript(projectPath, name string, startLine, maxLines int) (*ReadResult, error) {
	p, err := Resolve(projectPath, name)
	if err != nil {
		return nil, err
	}
	source, sha, err := readScriptSource(p)
	if err != nil {
		return nil, err
	}
	lines := splitLines(source)
	total := len(lines)
	start := startLine
	if start < 1 {
		start = 1
	}
	if total == 0 {
		return &ReadResult{Content: "", SHA256: sha, TotalLines: 0, StartLine: 1, EndLine: 0}, nil
	}
	if start > total {
		start = total
	}
	end := total
	if maxLines > 0 && start-1+maxLines < end {
		end = start - 1 + maxLines
	}
	var b strings.Builder
	for i := start; i <= end; i++ {
		fmt.Fprintf(&b, "%d\t%s\n", i, lines[i-1])
	}
	return &ReadResult{
		Content:    b.String(),
		SHA256:     sha,
		TotalLines: total,
		StartLine:  start,
		EndLine:    end,
		Truncated:  end < total,
	}, nil
}

// ListScripts 列出当前项目目录下的脚本（按名排序；ptc_help(topic="scripts") 用）。
// 不安全的条目（符号链接/他人文件）直接跳过，不因为一条坏条目让整张表失败。
func ListScripts(projectPath string) ([]ScriptInfo, error) {
	p, err := resolveDir(projectPath)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(p.Dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("读脚本目录失败: %v", err), Hint: hintUnsafeRoot, Err: err}
	}
	out := make([]ScriptInfo, 0, len(entries))
	for _, ent := range entries {
		filename := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(filename, ".py") {
			continue
		}
		base := strings.TrimSuffix(filename, ".py")
		if ValidateName(base) != nil {
			continue
		}
		scriptPath := filepath.Join(p.Dir, filename)
		source, sha, readErr := readScriptSource(&Paths{Script: scriptPath})
		if readErr != nil {
			continue
		}
		info := ScriptInfo{
			Name:   base,
			Lines:  countLines(source),
			Bytes:  int64(len(source)),
			SHA256: sha,
		}
		if fi, statErr := os.Lstat(scriptPath); statErr == nil {
			info.UpdatedAt = fi.ModTime().UTC().Format(time.RFC3339)
		}
		if st, stateErr := ReadState(&Paths{State: filepath.Join(p.Dir, filename+".state.json")}); stateErr == nil && st != nil {
			info.LastCheckOK = st.CheckOK
			info.LastRunOK = st.LastRun != nil
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// precheckSize 是写入前的 L5 预算预检：字节数/行数超限直接拒，不等 runner
// （也不必先把一份注定校验失败的脚本落盘）。
func precheckSize(code string, lim Limits) error {
	if lim.MaxScriptBytes > 0 && len(code) > lim.MaxScriptBytes {
		return &Error{
			Code:    CodeTooLarge,
			Message: fmt.Sprintf("脚本 %d 字节超过上限 %d", len(code), lim.MaxScriptBytes),
			Hint:    "把脚本压到上限以内（拆成多次 ptc_run，或把逻辑写成循环而不是展开）",
		}
	}
	if lim.MaxLines > 0 && countLines(code) > lim.MaxLines {
		return &Error{
			Code:    CodeTooLarge,
			Message: fmt.Sprintf("脚本 %d 行超过上限 %d", countLines(code), lim.MaxLines),
			Hint:    "把脚本压到上限以内（拆成多次 ptc_run，或把逻辑写成循环而不是展开）",
		}
	}
	return nil
}
