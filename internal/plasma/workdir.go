package plasma

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"yagent/internal/util"
)

// This file is the trampoline's **cross-language contract surface** (design draft §6.3 + ADR-14).
//
// Both directions have exactly one implementation:
//   - Go writes Python reads: req.json / manifest.json / llm_resp_NNN.json / diagnostics.json;
//   - Python writes Go reads: state.json (Python private, Go doesn't touch) / llm_req_NNN.json / bundle.json.
//
// Filenames and exit codes are part of the contract: changing a name must also change Python zipapp (P10),
// and out-of-sync between sides doesn't manifest as a crash, but as "subprocess exit 0 but Go can't find artifacts".
//
// Leaf constraint: only import stdlib + util. Subprocess injected by Spawner (interface declared here, implementation in agents).

// Exit code contract (§6.3). ExitSampling is "I need one sampling" signal, not a protocol error:
// it must be separate from ExitFailed, otherwise Go side can't distinguish "Python wants LLM" from "Python crashed".
const (
	ExitOK       = 0
	ExitFailed   = 1
	ExitUsage    = 2
	ExitTimeout  = 3
	ExitSampling = 4
)

// workdirPrefix lets startup GC only recognize directories it created (same base may have other temp dirs).
const workdirPrefix = "plasma-"

// Contract filenames. Changing these constants must also change Python; they are the sole cross-language constant source.
const (
	FileReq      = "req.json"
	FileManifest = "manifest.json"
	FileState    = "state.json"
	FileDiag     = "diagnostics.json"
	FileBundle   = "bundle.json"
)

// SpawnStderrLimit is the stderr tail cap carried in SpawnError.
// Don't stuff full stderr into error: Python traceback can be tens of KB, and it ends up
// in a tool result / log line — truncating to 2KB preserves "where it last failed" without blowing up context.
const SpawnStderrLimit = 2048

// Request is the content of req.json (Go writes, Python read-only).
// Context optional: not every delegation has extra context, better omit the key than write an empty string,
// otherwise Python side can't distinguish "no context" from "context is empty string".
type Request struct {
	Task    string `json:"task"`
	Context string `json:"context,omitempty"`
}

// Workdir is the unique directory for one delegation. Two concurrent delegate_meta calls get two different dirs (T8).
type Workdir struct {
	root string
}

// NewWorkdir creates a unique 0700 directory under base.
//
// When base is empty uses os.TempDir(): caller (assembly layer) should explicitly pass config value,
// but "unconfigured" shouldn't kill the entire generation capability — separate from workdir_ttl's 0 semantics (that 0 = no cleanup).
func NewWorkdir(base string) (*Workdir, error) {
	if strings.TrimSpace(base) == "" {
		base = os.TempDir()
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, fmt.Errorf("plasma: create workdir parent %s: %w", base, err)
	}
	root, err := os.MkdirTemp(base, workdirPrefix+"*")
	if err != nil {
		return nil, fmt.Errorf("plasma: create workdir: %w", err)
	}
	// MkdirTemp permissions affected by umask (0700 &^ umask); T8 requires 0700 as a **fact** not
	// "usually so", so explicitly chmod once.
	if err := os.Chmod(root, 0o700); err != nil {
		_ = os.RemoveAll(root)
		return nil, fmt.Errorf("plasma: chmod workdir %s: %w", root, err)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		_ = os.RemoveAll(root)
		return nil, fmt.Errorf("plasma: workdir absolute path: %w", err)
	}
	return &Workdir{root: abs}, nil
}

// Path returns directory absolute path. nil receiver returns empty string (formatter must still work safely on error path).
func (w *Workdir) Path() string {
	if w == nil {
		return ""
	}
	return w.root
}

// File joins contract filename to absolute path.
func (w *Workdir) File(name string) string {
	if w == nil {
		return ""
	}
	return filepath.Join(w.root, name)
}

// LLMReq / LLMResp aligned by **sequence number**, not timestamps, not directory scan order (§6.3).
// Python and Go each hold the same calls counter, so neither side needs to share any state.
func (w *Workdir) LLMReq(n int) string  { return w.File(fmt.Sprintf("llm_req_%03d.json", n)) }
func (w *Workdir) LLMResp(n int) string { return w.File(fmt.Sprintf("llm_resp_%03d.json", n)) }

// DiagnosticsPath is the diagnostics.json path (--fix round Python reads it).
func (w *Workdir) DiagnosticsPath() string { return w.File(FileDiag) }

// WriteReq atomically writes req.json. All persistence uses util.AtomicWrite (I21: repo's sole atomic write kernel).
func (w *Workdir) WriteReq(task, contextNote string) error {
	return w.writeJSON(FileReq, &Request{Task: task, Context: contextNote})
}

// WriteManifest atomically writes manifest.json (Python side's sole read-only capability/table source).
func (w *Workdir) WriteManifest(m *Manifest) error {
	if m == nil {
		return fmt.Errorf("plasma: manifest is nil, refusing to write %s", FileManifest)
	}
	return w.writeJSON(FileManifest, m)
}

// WriteDiagnostics atomically writes compilation diagnostics. Python's --fix round reads it, so key names must be
// the json tags from diag.go (lowercase), can't rely on struct field names.
func (w *Workdir) WriteDiagnostics(r *Report) error {
	if r == nil {
		return fmt.Errorf("plasma: report is nil, refusing to write %s", FileDiag)
	}
	return w.writeJSON(FileDiag, r)
}

// ReadDiagnostics reads back diagnostics. Go also reads back for accounting: can explain in Trace "why last round was rejected".
func (w *Workdir) ReadDiagnostics() (*Report, error) {
	raw, err := os.ReadFile(w.File(FileDiag))
	if err != nil {
		return nil, fmt.Errorf("plasma: read %s: %w", FileDiag, err)
	}
	var r Report
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("plasma: %s is not valid diagnostics JSON: %w", FileDiag, err)
	}
	return &r, nil
}

// ReadBundleRaw reads Python-written artifact. Returns raw bytes not *Bundle:
// parsing is Elaborate's job, plasma's Workdir shouldn't decide input shape for it (minimal spec or full IR).
func (w *Workdir) ReadBundleRaw() ([]byte, error) {
	raw, err := os.ReadFile(w.File(FileBundle))
	if err != nil {
		return nil, fmt.Errorf("plasma: read %s: %w", FileBundle, err)
	}
	return raw, nil
}

// WriteBundleRaw atomically writes artifact. Production path has Python write; Go provides it for
// fake Python (tests) and debug replay, keeping "two paths write same contract".
func (w *Workdir) WriteBundleRaw(raw []byte) error {
	if len(raw) == 0 {
		return fmt.Errorf("plasma: bundle is empty, refusing to write %s", FileBundle)
	}
	return util.AtomicWrite(w.File(FileBundle), raw, util.AtomicWriteOptions{
		DirPerm:  0o700,
		FilePerm: 0o600,
		Label:    "plasma: write " + FileBundle,
	})
}

// WriteLLMResp atomically writes one sampling response (Go side's sole write point, sequence number from caller's calls counter).
func (w *Workdir) WriteLLMResp(n int, raw []byte) error {
	if len(raw) == 0 {
		return fmt.Errorf("plasma: sampling response empty, refusing to write %s", filepath.Base(w.LLMResp(n)))
	}
	return util.AtomicWrite(w.LLMResp(n), raw, util.AtomicWriteOptions{
		DirPerm:  0o700,
		FilePerm: 0o600,
		Label:    "plasma: write llm_resp",
	})
}

// Cleanup idempotently deletes entire directory (non-existent not an error: normal path defer and startup GC may each delete once).
func (w *Workdir) Cleanup() error {
	if w == nil || w.root == "" {
		return nil
	}
	if err := os.RemoveAll(w.root); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("plasma: cleanup workdir %s: %w", w.root, err)
	}
	return nil
}

func (w *Workdir) writeJSON(name string, v interface{}) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("plasma: 序列化 %s: %w", name, err)
	}
	raw = append(raw, '\n')
	return util.AtomicWrite(w.File(name), raw, util.AtomicWriteOptions{
		DirPerm:  0o700,
		FilePerm: 0o600,
		Label:    "plasma: write " + name,
	})
}

// GCWorkdirs cleans up orphan directories under base that exceed ttl.
//
// defer alone is not enough: when the process is killed with kill -9, defer does not run,
// and each delegate_meta leaves a 0700 directory (T8 compensation control requires startup GC).
// ttl <= 0 means no cleanup — if the caller normalizes "unconfigured" to 0, the consequence
// must be "no cleanup" not "clean up everything".
func GCWorkdirs(base string, ttl time.Duration, now time.Time) (int, error) {
	if ttl <= 0 {
		return 0, nil
	}
	if strings.TrimSpace(base) == "" {
		base = os.TempDir()
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("plasma: 扫 workdir 父目录 %s: %w", base, err)
	}
	cutoff := now.Add(-ttl)
	removed := 0
	var firstErr error
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), workdirPrefix) {
			continue
		}
		info, infoErr := e.Info()
		if infoErr != nil {
			continue
		}
		if !info.ModTime().Before(cutoff) {
			continue
		}
		if rmErr := os.RemoveAll(filepath.Join(base, e.Name())); rmErr != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("plasma: 清理孤儿 workdir %s: %w", e.Name(), rmErr)
			}
			continue
		}
		removed++
	}
	return removed, firstErr
}

// Spawner is implemented by agents/app (which imports os/exec); plasma only declares
// the interface, so the leaf constraint is not broken (same orientation as FixtureRunner).
//
// Two conventions for the return (exitCode, err):
//   - exit 4 (ExitSampling) is a normal signal: implementation should return (4, nil);
//   - killed by timeout/cancellation returns (ExitTimeout, err), err non-nil — caller must
//     distinguish "business failure" from "timeout", which the shape of same exit code
//     and nil error cannot achieve.
type Spawner interface {
	Spawn(ctx context.Context, workdir string, args []string) (exitCode int, err error)
}

// SpawnError is a non-zero, non-4 exit code. It carries "which code + which stderr tail",
// so CLI/tool output can name the cause instead of just saying "subprocess failed".
type SpawnError struct {
	Code    int
	Workdir string
	Stderr  string
}

func (e *SpawnError) Error() string {
	if e == nil {
		return "plasma: 子进程失败"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "plasma: 子进程退出码 %d（%s）", e.Code, ExitCodeName(e.Code))
	if e.Workdir != "" {
		fmt.Fprintf(&b, "；workdir %s", e.Workdir)
	}
	if s := strings.TrimSpace(e.Stderr); s != "" {
		fmt.Fprintf(&b, "；stderr 尾部：%s", s)
	}
	return b.String()
}

// NewSpawnError constructs after truncating stderr to the limit. It keeps the **tail**:
// the last few lines of compilation errors and tracebacks are where the cause lies,
// the head is usually just command echo.
func NewSpawnError(code int, workdir string, stderr []byte) *SpawnError {
	return &SpawnError{Code: code, Workdir: workdir, Stderr: TruncateTail(string(stderr), SpawnStderrLimit)}
}

// ExitCodeName gives exit codes a human-readable name, shared by error messages and CLI output.
func ExitCodeName(code int) string {
	switch code {
	case ExitOK:
		return "ok"
	case ExitFailed:
		return "业务失败"
	case ExitUsage:
		return "用法错"
	case ExitTimeout:
		return "超时被杀"
	case ExitSampling:
		return "需要 LLM 采样"
	default:
		return "未知"
	}
}

// TruncateTail keeps at most limit bytes of the string tail (backs up on rune boundaries
// to avoid cutting a UTF-8 char in half). When truncated, adds a line noting
// "there is more above" so the reader knows content was omitted.
func TruncateTail(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	cut := len(s) - limit
	for cut < len(s) && !utf8Start(s[cut]) {
		cut++
	}
	return "...(truncated)\n" + s[cut:]
}

// utf8Start checks whether b is the starting byte of a UTF-8 character.
func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
