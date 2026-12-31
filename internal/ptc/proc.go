package ptc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"yagent/internal/embedbin"
	"yagent/internal/sandbox"
)

// RunnerName 是执行器在 ~/.yagent/bin 下的文件名（与 plasma.pyz 同一分发机制，§4.1）。
const RunnerName = "ptc_runner.py"

// stderrTailBytes 是子进程 stderr 的尾巴上限（§10：2 KiB tail，只用于拼错误消息）。
const stderrTailBytes = 2048

// runnerPathOverride 只给测试覆盖（例如指向 ../../dist/bin/ptc_runner.py）。
var runnerPathOverride string

// RunnerPath 解析 ptc_runner.py 的位置：先 ~/.yagent/bin（embedbin 分发，随产品走）；
// 文件不存在时回落仓库内的 dist/bin（go test 的 cwd 在 internal/ptc，所以也试 ../../dist/bin）。
// 找不到任何候选时返回 embedbin 的默认路径 —— spawn 前的存在性检查会报 RunnerMissing。
func RunnerPath() string {
	if runnerPathOverride != "" {
		return runnerPathOverride
	}
	primary := ""
	if p, err := embedbin.BinPath(RunnerName); err == nil {
		primary = p
		if isRegularFile(p) {
			return p
		}
	}
	for _, cand := range []string{
		filepath.Join("dist", "bin", RunnerName),
		filepath.Join("..", "..", "dist", "bin", RunnerName),
	} {
		if isRegularFile(cand) {
			return cand
		}
	}
	if primary != "" {
		return primary
	}
	return filepath.Join("dist", "bin", RunnerName)
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// tailBuffer 保留最后 max 字节：stderr 只留诊断尾巴，前面的溢出部分丢弃。
// 带锁：os/exec 的拷贝 goroutine 在写，事件循环随时可能读（超时/异常退出时拼 message）。
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func newTailBuffer(max int) *tailBuffer { return &tailBuffer{max: max} }

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max <= 0 {
		return len(p), nil
	}
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return len(p), nil
	}
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.max {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-b.max:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.buf))
}

// frame 是 runner → 宿主 的全部帧的并集（一个 struct 覆盖 check_ok / check_failed /
// tool_call / emit / done / error；字段名与 ptc_runner.py 的 _write_frame 逐字一致）。
type frame struct {
	Type   string          `json:"type"`
	ID     int             `json:"id"`
	Tool   string          `json:"tool"`
	Args   json.RawMessage `json:"args"`
	Value  json.RawMessage `json:"value"`
	Issues []Issue         `json:"issues"`
	Elided int             `json:"elided"`
	Error  *frameError     `json:"error"`
	Stats  *frameStats     `json:"stats"`
}

type frameError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Line    int    `json:"line"`
	Code    string `json:"code,omitempty"`
}

type frameStats struct {
	ToolCalls int   `json:"tool_calls"`
	WallMS    int64 `json:"wall_ms"`
}

// sourceFrame 是宿主 → runner 的第二帧（§10）。
type sourceFrame struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// initLimits 是 init 帧的 limits 段（键名与 runner 的 normalize_limits 逐字一致）。
type initLimits struct {
	MaxScriptBytes int `json:"max_script_bytes"`
	MaxLines       int `json:"max_lines"`
	MaxToolCalls   int `json:"max_tool_calls"`
	MaxEmitBytes   int `json:"max_emit_bytes"`
	MaxResultBytes int `json:"max_result_bytes"`
	MaxDiagnostics int `json:"max_diagnostics"`
	MaxDiagBytes   int `json:"max_diag_bytes"`
	MemoryLimitMB  int `json:"memory_limit_mb"`
}

// initTool 是 init 帧 tools[] 的一条：params/output 与 toolspec.PTCatalogEntry 对齐。
type initTool struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Params      map[string]interface{} `json:"params"`
	Output      map[string]interface{} `json:"output,omitempty"`
}

// initFrame 是宿主 → runner 的首帧（§10）。
type initFrame struct {
	Type   string                 `json:"type"`
	Name   string                 `json:"name"`
	Tools  []initTool             `json:"tools"`
	Limits initLimits             `json:"limits"`
	Entry  string                 `json:"entry"`
	Args   map[string]interface{} `json:"args"`
}

func (l Limits) initLimits() initLimits {
	return initLimits{
		MaxScriptBytes: l.MaxScriptBytes,
		MaxLines:       l.MaxLines,
		MaxToolCalls:   l.MaxToolCalls,
		MaxEmitBytes:   l.MaxEmitBytes,
		MaxResultBytes: l.MaxResultBytes,
		MaxDiagnostics: l.MaxDiagnostics,
		MaxDiagBytes:   l.MaxDiagBytes,
		MemoryLimitMB:  l.MemoryLimitMB,
	}
}

func initFrameFor(name string, m Manifest, lim Limits, entry string, args map[string]interface{}) initFrame {
	tools := make([]initTool, 0, len(m.Entries))
	for _, e := range m.Entries {
		tools = append(tools, initTool{Name: e.Name, Description: e.Description, Params: e.Parameters, Output: e.Output})
	}
	if entry == "" {
		entry = "main"
	}
	if args == nil {
		args = map[string]interface{}{}
	}
	return initFrame{Type: "init", Name: name, Tools: tools, Limits: lim.initLimits(), Entry: entry, Args: args}
}

// session 是一个 runner 子进程 + 它的管道。
type session struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  *bufio.Reader
	stderr  *tailBuffer
	waited  bool
	waitErr error
}

// startSession 起一个 python3 -I -S -B ptc_runner.py <mode> 子进程（§7.1 / §10）。
// mode 是 "--check"（只校验）或 "--run"（校验后执行）。ctx 到期时 exec 会调 Cancel
// 打整个进程组（Setpgid），WaitDelay 兜住管道没收干净的尾巴。
//
// projectPath 只用于装配沙箱策略（工作区）与推导脚本目录；cmd.Dir 不动。
func startSession(ctx context.Context, projectPath string, lim Limits, mode string) (*session, error) {
	runner := RunnerPath()
	if runner == "" || !isRegularFile(runner) {
		return nil, &Error{
			Code:    CodeRunnerMissing,
			Message: fmt.Sprintf("找不到 PTC 执行器 %s", runner),
			Hint:    "确认 ~/.yagent/bin/ptc_runner.py 存在（go test 时是 dist/bin/ptc_runner.py）",
		}
	}
	// runner 的路径要交给沙箱策略（FSRead 必须有它所在的目录），所以在这里就绝对化 ——
	// 相对路径还跟着子进程的 cwd 漂（go test 的 cwd 是 internal/ptc）。
	if abs, absErr := filepath.Abs(runner); absErr == nil {
		runner = abs
	}
	python := lim.Python
	if python == "" {
		python = "python3"
	}
	pythonPath, lookErr := exec.LookPath(python)
	if lookErr != nil {
		return nil, &Error{
			Code:    CodeRunnerMissing,
			Message: fmt.Sprintf("找不到 python 解释器 %q", python),
			Hint:    "确认 PATH 上有 python3（ptc_runner.py 需要 Python 3.9+）",
			Err:     lookErr,
		}
	}

	cmd := exec.CommandContext(ctx, pythonPath, "-I", "-S", "-B", runner, mode)
	// env 只留 PATH/HOME/LANG：-I 已忽略 PYTHON* 变量，裁剪环境是第二道保险
	// （别把 API key 之类的东西漏给脚本能碰到的进程，§7.1）。
	cmd.Env = minimalEnv()
	// 独立进程组：脚本若派生了孙进程，超时后也要一起带走。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	// 沙箱是 PTC 这一侧唯一的能力上界（docs/ptc-design.md:377 留的就是这一行接缝）：
	// -I -S -B 与 L0–L5 静态护栏都约束不了"脚本能读到什么、写到哪儿"。
	// Wrap 只改 Path/Args/Env，预算、Setpgid、Cancel、WaitDelay 都不受影响。
	if err := wrapPTCSandbox(cmd, projectPath, pythonPath, runner); err != nil {
		return nil, err
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, &Error{Code: CodeLaunch, Message: fmt.Sprintf("建 stdin 管道失败: %v", err), Err: err}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, &Error{Code: CodeLaunch, Message: fmt.Sprintf("建 stdout 管道失败: %v", err), Err: err}
	}
	stderr := newTailBuffer(stderrTailBytes)
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		return nil, &Error{Code: CodeLaunch, Message: fmt.Sprintf("启动 PTC 执行器失败: %v", err), Hint: "确认 python3 可执行且 ptc_runner.py 完整", Err: err}
	}
	return &session{
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReaderSize(stdout, 64*1024),
		stderr: stderr,
	}, nil
}

// wrapPTCSandbox 装配 runner 的策略并调 sandbox.Wrap。
//
// 沙箱没启用（enabled=false 或 min_tier="none"）时跳过策略装配：Wrap 在那两个闸门下只看
// env 清洗，而 [tools.sandbox] 里写坏的显式路径不该让已经关掉沙箱的 PTC 整个不可用。
func wrapPTCSandbox(cmd *exec.Cmd, projectPath, pythonPath, runnerPath string) error {
	pol := sandbox.Policy{}
	if sandbox.Engaged() {
		var err error
		pol, err = sandbox.PolicyForPTC(projectPath, pythonPath, workDirFor(projectPath), runnerPath)
		if err != nil {
			return sandboxLaunchErr(err)
		}
	}
	if err := sandbox.Wrap(cmd, pol); err != nil {
		return sandboxLaunchErr(err)
	}
	return nil
}

// sandboxLaunchErr 把沙箱失败翻成宿主级 *Error：CodeLaunch 是现有码里"子进程没起来"
// 的那一类，不新增错误码。Wrap 的文案已自带 min_tier 提示，只在缺前缀时补
// "sandbox unavailable: "，避免把两段话粘给模型。
func sandboxLaunchErr(err error) *Error {
	msg := err.Error()
	if !strings.Contains(msg, "sandbox unavailable") {
		msg = "sandbox unavailable: " + msg
	}
	return &Error{
		Code:    CodeLaunch,
		Message: msg,
		Hint:    "核对 [tools.sandbox]（min_tier = \"none\" 可显式降级；python 前缀/workDir 必须在 FSRead 里）",
		Err:     err,
	}
}

// minimalEnv 裁剪子进程环境：只留 PATH/HOME/LANG（§7.1）。
func minimalEnv() []string {
	env := []string{"PATH=" + os.Getenv("PATH")}
	if home := os.Getenv("HOME"); home != "" {
		env = append(env, "HOME="+home)
	}
	lang := os.Getenv("LANG")
	if lang == "" {
		lang = "C.UTF-8"
	}
	return append(env, "LANG="+lang)
}

// send 写一帧 JSON 到子进程 stdin（一行、UTF-8）。
func (s *session) send(v interface{}) error {
	data, err := json.Marshal(v)
	if err != nil {
		return &Error{Code: CodeInvalid, Message: "帧无法序列化: " + err.Error(), Err: err}
	}
	data = append(data, '\n')
	if _, wErr := s.stdin.Write(data); wErr != nil {
		return &Error{Code: CodeLaunch, Message: fmt.Sprintf("写帧给 runner 失败: %v", wErr), Err: wErr}
	}
	return nil
}

// begin 发送 init + source 两帧（--check 与 --run 都一样）。
func (s *session) begin(name string, m Manifest, lim Limits, entry string, args map[string]interface{}, source string) error {
	if err := s.send(initFrameFor(name, m, lim, entry, args)); err != nil {
		return err
	}
	return s.send(sourceFrame{Type: "source", Text: source})
}

// errFrameTooLarge 表示单行协议帧超过硬上限（防一行天文数字的 JSON 打爆宿主内存）。
var errFrameTooLarge = errors.New("ptc: 协议帧超过上限")

// readLine 从 bufio.Reader 读一整行（不含换行）。用 ReadSlice 循环拼接而不是
// bufio.Scanner：Scanner 有 64 KiB 的默认行上限，大 emit 会被直接判错。
// 超过 limit 字节时把该行剩余部分消费掉并返回 errFrameTooLarge。
func readLine(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if err == nil {
			buf = append(buf, chunk...)
			if limit > 0 && len(buf) > limit {
				return nil, errFrameTooLarge
			}
			return bytes.TrimRight(buf, "\r\n"), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			buf = append(buf, chunk...)
			if limit > 0 && len(buf) > limit {
				for errors.Is(err, bufio.ErrBufferFull) {
					_, err = r.ReadSlice('\n')
				}
				return nil, errFrameTooLarge
			}
			continue
		}
		// EOF 或其它错误：把已经读到的半行交出去；下一轮会读到真正的 EOF。
		buf = append(buf, chunk...)
		if len(buf) > 0 {
			return bytes.TrimRight(buf, "\r\n"), nil
		}
		return nil, err
	}
}

// recv 读一帧 JSON 并解成 frame。读到 EOF 返回 io.EOF（调用方据此判"子进程提前退出"）。
func (s *session) recv(limit int) (frame, error) {
	for {
		line, err := readLine(s.stdout, limit)
		if err != nil {
			return frame{}, err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var f frame
		if uErr := json.Unmarshal(trimmed, &f); uErr != nil {
			return frame{}, &Error{Code: CodeLaunch, Message: fmt.Sprintf("runner 发来非法 JSON 帧: %v", uErr), Err: uErr}
		}
		return f, nil
	}
}

// kill 向子进程组发 SIGKILL（幂等：进程已退出时是 ESRCH，忽略）。
func (s *session) kill() {
	if s.cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
}

// wait 回收子进程（只做一次，重复调用返回同一结果）。
func (s *session) wait() error {
	if s.waited {
		return s.waitErr
	}
	s.waited = true
	s.waitErr = s.cmd.Wait()
	return s.waitErr
}

// Close 收尾：关 stdin（runner 读帧会得 EOF 自行退出）→ 杀进程组 → 回收。
// 收到终止帧之后调用它也不会丢东西：那时 runner 已经没有别的帧要写了。
func (s *session) Close() {
	if s.stdin != nil {
		_ = s.stdin.Close()
	}
	s.kill()
	_ = s.wait()
}

// exitCodeOf 取子进程退出码（未退出/被信号打死时返回 -1）。
func exitCodeOf(cmd *exec.Cmd) int {
	if cmd == nil || cmd.ProcessState == nil {
		return -1
	}
	return cmd.ProcessState.ExitCode()
}

// frameLimit 是单行协议帧的硬上限：合法帧远小于它（emit 总量受 MaxEmitBytes 约束）。
// 这个上限只防「脚本 emit 一个天文数字的 JSON 把宿主内存打爆」。
func frameLimit(lim Limits) int {
	limit := lim.MaxEmitBytes*2 + lim.MaxDiagBytes*2 + 64*1024
	if limit < 1<<20 {
		limit = 1 << 20
	}
	return limit
}

// recvFailure 把「等帧时出的错」翻成调用方能懂的 *Error：
// 帧过大/超时 → LimitExceeded；子进程提前退出 → Launch（message 带 stderr 尾巴）。
// kind 由调用方决定怎么落进 RunResult.Error。
func recvFailure(ctx context.Context, err error, sess *session) *Error {
	switch {
	case errors.Is(err, errFrameTooLarge):
		return &Error{Code: CodeLimitExceeded, Message: "runner 发来的协议帧超过上限", Hint: "emit 一个太大的值会被终止；把结果聚合后再 emit"}
	case ctx.Err() != nil:
		return &Error{Code: CodeLimitExceeded, Message: fmt.Sprintf("PTC 执行超时或已被取消: %v", ctx.Err()), Hint: "缩短脚本的工作量（减少工具调用/循环）或拆成多次 ptc_run"}
	}
	// 子进程在给出终止帧之前就退出了（或发来坏帧）。
	_ = sess.wait()
	msg := "PTC 执行器未给出结果就退出了"
	if code := exitCodeOf(sess.cmd); code != 0 {
		msg = fmt.Sprintf("PTC 执行器异常退出（exit %d）", code)
	}
	if tail := sess.stderr.String(); tail != "" {
		msg += "：" + tail
	}
	if errors.Is(err, io.EOF) {
		return &Error{Code: CodeLaunch, Message: msg, Err: err}
	}
	var e *Error
	if errors.As(err, &e) {
		if e.Message != "" {
			e.Message = msg + "；" + e.Message
		}
		return e
	}
	return &Error{Code: CodeLaunch, Message: msg + "；" + err.Error(), Err: err}
}
