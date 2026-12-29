package artifact

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"yagent/internal/util"
)

// schemaVersion 当前 artifact 落盘格式版本：
//   - 1 = 整份 Artifact 的 JSON 单文件（存量格式，只读不写；正文被转义成一条巨型单行）
//   - 2 = JSON front-matter + 原文 body 两段式（见 format.go）
//
// 读侧兼容 1 与 2；写侧恒写 2。
const schemaVersion = 2

// idPattern artifact ID 的合法形态：{8位日期}-{6位时间}-{8位小写hex}。
// Load 前强校验，防止非法 ID 引发路径穿越。
var idPattern = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{8}$`)

// projectIDPattern 合法 projectID 的形态：与 projectid.Compute 的输出同域 ——
// base 里非 [A-Za-z0-9] 的字符一律被映射成 '_'，截断 100 位再拼 "_" + 8 位 hex，
// 空路径归一的 "default" 也落在这个字符集里。路径分隔符、'.'、'..'、空白因此在
// 正则层面就不可表达：穿越形态连校验都过不去，不依赖事后清理路径。
var projectIDPattern = regexp.MustCompile(`^[A-Za-z0-9_]{1,128}$`)

// Ref artifact 引用：Save 成功后返回给调用方的轻量指针。
// 由 AgentResult.ArtifactRef 持有，Director 需要细节时按 ID 回查。
type Ref struct {
	ID        string // 形如 "20260219-120000-3fa9c2d1"
	CharCount int    // 全文 rune 数
}

// Artifact 落盘的完整委派返回物：按 {root}/{projectID}/{id}.json 组织。
// 磁盘形态是 v2 两段式（front-matter + 原文 body，见 format.go），FullText 不写进
// front-matter —— 它只在这个内存结构里持有，以及存在于 v1 老文件的 JSON 字段中。
type Artifact struct {
	SchemaVersion int    `json:"schema_version"` // 写侧恒为 2，读侧 1/2 都认
	ID            string `json:"id"`
	Agent         string `json:"agent"`
	Task          string `json:"task"`
	ProjectID     string `json:"project_id"`
	Summary       string `json:"summary"`
	FullText      string `json:"full_text,omitempty"`  // v2 写盘时留空（正文在分隔符之后）
	CharCount     int    `json:"char_count"`           // 全文 rune 数
	LineCount     int    `json:"line_count,omitempty"` // 全文行数，0 = 未记录（读侧回退统计）
	CreatedAt     string `json:"created_at"`           // RFC3339
	// Kind 是写入来源标签，供将来做差异化清理（比如只清 telemetry）。
	// 空串 = 未标注（老文件、手工写入、只走 Save 的调用方）——omitempty 因此不会污染旧数据。
	Kind string `json:"kind,omitempty"`
}

// Kind 的合法取值：三条写入路径各一个。定义在这里而不是散在各处字符串字面量里，
// 是因为将来「按 kind 差异化清理/统计」要看的就是这几个常量。
const (
	// KindDelegateResult：internal/agents/result.go 的 FinalizeResult 落盘的委派结果全文。
	KindDelegateResult = "delegate_result"
	// KindToolOutput：internal/agents/toolresult 预算闸门落盘的工具输出全文。
	KindToolOutput = "tool_output"
	// KindTelemetry：internal/telemetry/genai 的 ref 模式落盘的 LLM 请求/响应正文。
	KindTelemetry = "telemetry"
)

// Store artifact 存储：根目录下按项目分目录、按 ID 分文件。
// 并发安全：所有方法无共享可变状态（ID 生成用 crypto/rand）。
type Store struct {
	root string
}

// NewStore 以指定根目录创建存储。
func NewStore(root string) *Store {
	if root == "" {
		root = "."
	}
	return &Store{root: root}
}

// DefaultStore 返回默认存储：根目录 ~/.yagent/data/artifacts（沿用
// memory/rollout_writer.go 的 home fallback 惯例：home 获取失败回退当前目录）。
// 环境变量 YAGENT_ARTIFACT_ROOT 覆盖根目录——每次调用时读取，便于测试 t.Setenv。
func DefaultStore() *Store {
	if root := os.Getenv("YAGENT_ARTIFACT_ROOT"); root != "" {
		return NewStore(root)
	}
	homeDir, err := os.UserHomeDir()
	if err != nil || homeDir == "" {
		homeDir = "."
	}
	return NewStore(filepath.Join(homeDir, ".yagent", "data", "artifacts"))
}

// Save 将完整结果落盘为 artifact 并返回引用。
// ID 生成：{YYYYMMDD-HHmmss UTC}-{8位 crypto/rand 小写 hex}；
// 路径：{root}/{projectID}/{id}.json（MkdirAll 0700）；
// 原子写：先写 {id}.json.tmp（0600）再 os.Rename，崩溃不产生半写文件。
// 落盘格式为 v2 两段式：front-matter（元数据）+ 原文正文。
//
// 等价于 SaveWithKind(..., kind="")：既有调用方与测试一字不改，kind 留空（omitempty 不落盘）。
func (s *Store) Save(projectID, agent, task, summary, fullText string) (Ref, error) {
	return s.SaveWithKind(projectID, agent, task, summary, fullText, "")
}

// SaveWithKind 与 Save 相同，但额外把写入来源写进 front-matter 的 kind 字段
// （取值见 KindDelegateResult / KindToolOutput / KindTelemetry）。
//
// 为什么用"加变体"而不是给 Save 加参数：Save 有 3 处生产调用点 + 大量测试调用点，
// 改签名是一次全仓改动，而 kind 目前只是留给将来差异化清理的标签，不该改变任何写入语义。
func (s *Store) SaveWithKind(projectID, agent, task, summary, fullText, kind string) (Ref, error) {
	id, err := newArtifactID()
	if err != nil {
		return Ref{}, err
	}
	projectID, err = normalizeProjectID(projectID)
	if err != nil {
		return Ref{}, err
	}
	art := Artifact{
		SchemaVersion: schemaVersion,
		ID:            id,
		Agent:         agent,
		Task:          task,
		ProjectID:     projectID,
		Summary:       summary,
		FullText:      fullText,
		CharCount:     utf8.RuneCountInString(fullText),
		LineCount:     countLines(fullText),
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Kind:          kind,
	}
	if err := s.write(projectID, art); err != nil {
		return Ref{}, err
	}
	return Ref{ID: id, CharCount: art.CharCount}, nil
}

// UpdateSummary 更新已落盘 artifact 的 summary 字段并覆盖写回同路径。
// 用于先 Save 拿 ID、再 Reduce 生成带 ID 的摘要后的回写步骤。
// v2 下写回必须保住正文原文：Load 已经把 body 填进 FullText，write 会逐字节写回去；
// 对 v1 老文件执行 = 顺手升级成 v2（允许且可接受）。
func (s *Store) UpdateSummary(projectID, id, summary string) error {
	art, err := s.Load(projectID, id)
	if err != nil {
		return err
	}
	art.Summary = summary
	return s.write(projectID, art)
}

// Load 按 projectID + id 读取并反序列化 artifact。
// 安全：id 全匹配白名单、projectID 命中白名单，项目目录与文件都拒绝 symlink。
// 兼容：v2 两段式按 front-matter + 原文解；v1 存量文件按整份 JSON 解；未知版本报错。
func (s *Store) Load(projectID, id string) (Artifact, error) {
	_, path, err := s.artifactPath(projectID, id)
	if err != nil {
		return Artifact{}, err
	}
	if err := rejectSymlink(filepath.Dir(path)); err != nil {
		return Artifact{}, err
	}
	if err := rejectSymlink(path); err != nil {
		return Artifact{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Artifact{}, fmt.Errorf("artifact: load %s: %w", id, err)
	}
	return decodeArtifact(id, data)
}

// LoadMeta 只读元数据：返回值的 FullText 恒为空，其余字段与 Load 一致。
//
// 为什么单独一个入口：Director 的 artifactInfo 只为拿 Summary/CharCount 去渲染
// context_refs，用 Load 会把整份正文（动辄十几 MB）解进内存又立刻丢掉。
// v2 只读 front-matter 那一段就够；v1 存量文件没有独立 front-matter，只能整份读出来
// 再清掉正文（兼容路径）。
func (s *Store) LoadMeta(projectID, id string) (Artifact, error) {
	f, br, isV2, err := s.openReader(projectID, id)
	if err != nil {
		return Artifact{}, err
	}
	defer f.Close()

	if !isV2 {
		art, err := s.Load(projectID, id)
		if err != nil {
			return Artifact{}, err
		}
		art.FullText = ""
		return art, nil
	}
	fmJSON, err := readFrontMatter(br)
	if err != nil {
		return Artifact{}, fmt.Errorf("artifact: %s: %w", id, err)
	}
	return parseFrontMatter(id, fmJSON)
}

// List 列出某项目下全部合法 artifact 的元数据（FullText 恒为空），按 ID 倒序（新→旧）。
//
// 按 ID 倒序即时间倒序：ID 以 {YYYYMMDD-HHmmss UTC}-{8 hex} 开头，字典序即时间序
// （同秒内按随机 hex 排，时间上无意义但顺序稳定）。
//
// 容错取向（与 Load 的单件"硬失败"不同，列表是枚举场景）：
//   - 目录不存在 → 空切片，不是 error（新项目尚无 artifact 是常态）；
//   - 非法文件名（.tmp 残留、杂物）、目录、symlink 一律跳过；
//   - 单个坏文件（残缺/坏 front-matter/未知 schema 版本）跳过，不让一个坏文件
//     使整份列表失败 —— 调用方要的是一批，不是一个。
//
// 安全约束与读路径同源：projectID 白名单 + 目录拒绝 symlink；只认 ReadDir 报告的
// 普通文件（DirEntry 不跟随 symlink），再交给 LoadMeta 过一遍 id 白名单。
// 不 Load 全文：每条只走 LoadMeta（v2 只读 front-matter）。
func (s *Store) List(projectID string) ([]Artifact, error) {
	projectID, err := normalizeProjectID(projectID)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(s.root, projectID)
	if err := rejectSymlink(dir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []Artifact{}, nil
		}
		return nil, fmt.Errorf("artifact: list %s: %w", projectID, err)
	}
	out := make([]Artifact, 0, len(entries))
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue // 目录 / symlink / 其它非普通文件
		}
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !idPattern.MatchString(id) {
			continue // 非法文件名（.tmp 残留、杂物等）
		}
		meta, err := s.LoadMeta(projectID, id)
		if err != nil {
			continue // 坏文件：跳过，不影响其它条目
		}
		meta.FullText = ""
		out = append(out, meta)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// LoadFullText 便捷方法：仅取回完整文本。
func (s *Store) LoadFullText(projectID, id string) (string, error) {
	art, err := s.Load(projectID, id)
	if err != nil {
		return "", err
	}
	return art.FullText, nil
}

// TotalLines 返回正文行数：优先 front-matter 的 line_count（不读正文，O(1)）；
// 缺失（v1 老文件或手写 front-matter）才回退到整份读出来统计。
// 行数口径与 strings.Split(fullText, "\n") 一致 —— 空正文算 1 行。
func (s *Store) TotalLines(projectID, id string) (int, error) {
	meta, err := s.LoadMeta(projectID, id)
	if err != nil {
		return 0, err
	}
	if meta.LineCount > 0 {
		return meta.LineCount, nil
	}
	art, err := s.Load(projectID, id)
	if err != nil {
		return 0, err
	}
	return art.LineCount, nil
}

// WalkBody 按行遍历 artifact 正文，行号从 1 开始，line 已去掉行尾的 '\n'。
// 行序列与 strings.Split(fullText, "\n") 逐项一致（以 '\n' 收尾的正文末尾会多一行 ""）。
// fn 返回 false 立即停止读取 —— 分页命中预算时靠它提前退出，剩余正文不会进内存。
//
// v2 走 bufio 流式读（超长单行不受缓冲大小限制）；v1 存量文件没有原文段，只能整份
// Load 后按行遍历，这是可接受的降级路径（老文件只会越来越少）。
func (s *Store) WalkBody(projectID, id string, fn func(lineNo int, line string) bool) error {
	if fn == nil {
		return fmt.Errorf("artifact: WalkBody needs a non-nil callback")
	}
	f, br, isV2, err := s.openReader(projectID, id)
	if err != nil {
		return err
	}
	defer f.Close()

	if isV2 {
		fmJSON, err := readFrontMatter(br)
		if err != nil {
			return fmt.Errorf("artifact: %s: %w", id, err)
		}
		// 版本校验与元数据解析一并做：未知版本不允许从流式口漏出去。
		if _, err := parseFrontMatter(id, fmJSON); err != nil {
			return err
		}
		if err := walkLines(br, fn); err != nil {
			return fmt.Errorf("artifact: %s: %w", id, err)
		}
		return nil
	}

	// v1 降级：整份 Load 再按行回调。
	art, err := s.Load(projectID, id)
	if err != nil {
		return err
	}
	for i, line := range strings.Split(art.FullText, "\n") {
		if !fn(i+1, line) {
			break
		}
	}
	return nil
}

// write 原子写：0700 目录 / 0600 文件 / `.tmp` 中间态。
// tmp+rename 的语义在 util.AtomicWrite（全仓唯一一份，I21），这里只负责校验与序列化。
// 写前补齐派生字段（schema 版本、字符数、行数）：落盘 front-matter 因此自洽，
// v1 老文件被 UpdateSummary 写回时也就顺手升到 v2。
func (s *Store) write(projectID string, art Artifact) error {
	if !idPattern.MatchString(art.ID) {
		return fmt.Errorf("invalid artifact id: %q", art.ID)
	}
	projectID, err := normalizeProjectID(projectID)
	if err != nil {
		return err
	}
	dir := filepath.Join(s.root, projectID)
	finalPath := filepath.Join(dir, art.ID+".json")
	// 目录或目标是 symlink 一律不写：原子写的 rename 会把 symlink 本身换掉或跟着它
	// 写到别处，两种结果都不是调用方想要的。
	if err := rejectSymlink(dir); err != nil {
		return err
	}
	if err := rejectSymlink(finalPath); err != nil {
		return err
	}

	art.ProjectID = projectID
	art.SchemaVersion = schemaVersion
	art.CharCount = utf8.RuneCountInString(art.FullText)
	art.LineCount = countLines(art.FullText)
	data, err := encodeArtifact(art)
	if err != nil {
		return err
	}
	return util.AtomicWrite(finalPath, data, util.AtomicWriteOptions{
		DirPerm:   0o700,
		FilePerm:  0o600,
		TmpSuffix: ".tmp",
		Label:     "artifact",
	})
}

// artifactPath 校验 id / projectID 并返回项目目录与文件路径。
// 所有读写入口都从这里过一遍 —— 路径穿越与非法 ID 因此只有一个拦截点。
func (s *Store) artifactPath(projectID, id string) (dir, path string, err error) {
	if !idPattern.MatchString(id) {
		return "", "", fmt.Errorf("invalid artifact id: %q", id)
	}
	projectID, err = normalizeProjectID(projectID)
	if err != nil {
		return "", "", err
	}
	dir = filepath.Join(s.root, projectID)
	return dir, filepath.Join(dir, id+".json"), nil
}

// openReader 打开落盘文件并返回 bufio 读取器与「是否 v2 两段式」的判定。
// 调用方负责 f.Close()。目录与文件都先过 symlink 检查 —— 项目目录若是 symlink，
// 后面读到的就是别处的数据。
func (s *Store) openReader(projectID, id string) (*os.File, *bufio.Reader, bool, error) {
	_, path, err := s.artifactPath(projectID, id)
	if err != nil {
		return nil, nil, false, err
	}
	if err := rejectSymlink(filepath.Dir(path)); err != nil {
		return nil, nil, false, err
	}
	if err := rejectSymlink(path); err != nil {
		return nil, nil, false, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, false, fmt.Errorf("artifact: load %s: %w", id, err)
	}
	br := bufio.NewReaderSize(f, walkBufferSize)
	head, perr := br.Peek(len(frontMatterStart))
	return f, br, perr == nil && string(head) == frontMatterStart, nil
}

// normalizeProjectID 校验并归一 projectID：空串沿用既有语义落到 "default"，
// 其余必须命中白名单（否则是穿越尝试或脏数据）。
func normalizeProjectID(projectID string) (string, error) {
	if projectID == "" {
		return "default", nil
	}
	if !projectIDPattern.MatchString(projectID) {
		return "", fmt.Errorf("invalid project id: %q", projectID)
	}
	return projectID, nil
}

// rejectSymlink 显式 Lstat 目标路径并拒绝 symlink（照 internal/blackboard/gc.go 的
// 取向：本包绝不跟随 symlink —— 跟随意味着读到/写到别处去）。路径不存在不算错，
// 让后续 Open/ReadFile 报出自然的 not-found 错误。
func rejectSymlink(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("artifact: lstat %s: %w", path, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("artifact: refusing symlink %s", path)
	}
	return nil
}

// newArtifactID 生成 {YYYYMMDD-HHmmss UTC}-{8位 crypto/rand 小写 hex} 形态的 ID。
func newArtifactID() (string, error) {
	buf := make([]byte, 4) // 4 bytes -> 8 hex chars
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("artifact: generate random id: %w", err)
	}
	return time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(buf), nil
}
