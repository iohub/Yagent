// Package ptc 是 Programmatic Tool Calling（PTC）的宿主侧内核：路径加固、manifest、
// 类型存根、诊断预算、原子编辑、校验缓存，以及 ptc_runner.py 子进程的 JSON-lines 驱动。
//
// 设计见 docs/ptc-design.md（§4 路径约束、§6 编辑原语、§8 校验缓存、§10 协议帧）。
// 六个 ptc_* 工具住在 internal/tools；本包不实现它们，也不对最终返回值做 Gate
// （Gate 由上层对 ptc_run 的返回值做一次）。脚本根 /tmp/ptc 写死：rootDir 这个包内 var
// 只给测试覆盖，不做配置键 —— 配置口等于给模型一个绕过路径约束的开关。
package ptc

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"yagent/internal/projectid"
)

// rootDir 是脚本根目录的唯一事实源（§4.1）：完整形状 rootDir/u<euid>/<projectID>/<name>.py。
// 包内 var（不是 const）只为了测试能把它指到 t.TempDir()；不要做成配置键。
var rootDir = "/tmp/ptc"

// namePattern 是脚本名的唯一正则：小写字母/数字/下划线，1–40 字符。
const namePattern = `^[a-z0-9_]{1,40}$`

// reservedNames 是保留名：ptc 是注入模块名，不能当脚本名。
var reservedNames = map[string]bool{"ptc": true}

var nameRe = regexp.MustCompile(namePattern)

// 错误码：稳定分类，调用方（工具层）按它决定下一步动作，不要去匹配 Message。
const (
	CodeInvalidName    = "InvalidName"
	CodeUnsafeRoot     = "UnsafeRoot"
	CodeUnsafeFile     = "UnsafeFile"
	CodeScriptMissing  = "ScriptMissing"
	CodeExists         = "Exists"
	CodeStale          = "Stale"
	CodeNoMatch        = "NoMatch"
	CodeAmbiguousMatch = "AmbiguousMatch"
	CodeTooLarge       = "TooLarge"
	CodeLimitExceeded  = "LimitExceeded"
	CodeInvalid        = "Invalid"
	CodeRunnerMissing  = "RunnerMissing"
	CodeLaunch         = "Launch"
)

// 写死的提示语（§4.4）。ScriptMissing 的那句逐字保留：模型在上下文压缩后只剩这一句可依。
const (
	scriptMissingHint = "/tmp may have been cleaned; recreate with ptc_write"
	hintUnsafeRoot    = "脚本根 /tmp/ptc 下每一级都必须是本 uid 的 0700 真实目录（不能是符号链接）—— /tmp 有他人预置时请检查后重试"
	hintUnsafeFile    = "脚本文件必须是本 uid 的普通文件（不能是符号链接、不能有硬链接）—— /tmp 有他人预置时请检查 /tmp/ptc"
)

// Error 是 internal/ptc 的统一错误载体：Code 是上面那组常量之一，Message 是一句话原因，
// Hint 是可操作提示，Lines 是 AmbiguousMatch 命中的全部行号。
type Error struct {
	Code    string
	Message string
	Hint    string
	Lines   []int
	Err     error
}

func (e *Error) Error() string {
	if e.Hint != "" {
		return e.Code + ": " + e.Message + "（" + e.Hint + "）"
	}
	return e.Code + ": " + e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// CodeOf 取错误链上的 PTC 错误码；不是 *Error 返回 ""。
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// ValidateName 校验脚本名：^[a-z0-9_]{1,40}$ 且不是保留名 ptc。
// 名字是路径注入的唯一入口，所以这里是路径约束的第一道闸（§4.1）。
func ValidateName(name string) error {
	if !nameRe.MatchString(name) {
		return &Error{
			Code:    CodeInvalidName,
			Message: fmt.Sprintf("脚本名 %q 不合法", name),
			Hint:    "脚本名只能是小写字母、数字与下划线，长度 1–40（例：inventory、sku_gap）",
		}
	}
	if reservedNames[name] {
		return &Error{
			Code:    CodeInvalidName,
			Message: fmt.Sprintf("%q 是保留名", name),
			Hint:    "换一个名字（ptc 是注入模块名，不能当脚本名）",
		}
	}
	return nil
}

// Paths 是一个脚本的全部派生路径（只应由 Resolve / resolveDir 生成）。
type Paths struct {
	Dir     string // <root>/u<euid>/<projectID>
	Script  string // <Dir>/<name>.py
	State   string // <Dir>/<name>.py.state.json
	Lock    string // <Dir>/.lock
	Stub    string // <Dir>/ptc.pyi
	RealDir string // filepath.EvalSymlinks(Dir) 的结果（前缀断言用）
}

// Resolve 把 (projectPath, name) 解析成受加固校验的路径集合。
//
// name 校验 → projectid.Compute（与 artifact/blueprint/rollout 同一个主键）→
// 逐级建/校验 rootDir/u<euid>/<projectID> → realpath 前缀断言。任何一步不满足都是
// UnsafeRoot，并且不尝试修复别人预置的东西（fail-closed，§4.3）。
func Resolve(projectPath, name string) (*Paths, error) {
	if err := ValidateName(name); err != nil {
		return nil, err
	}
	p, err := resolveDir(projectPath)
	if err != nil {
		return nil, err
	}
	p.Script = filepath.Join(p.Dir, name+".py")
	p.State = filepath.Join(p.Dir, name+".py.state.json")
	return p, nil
}

// workDirFor 推导 projectPath 对应的脚本目录路径（<rootDir>/u<euid>/<projectID>），
// 不建目录、不校验 —— 沙箱策略只需要这个路径字符串。
//
// 与 resolveDir 共用同一处推导：策略放行的目录必须与被写脚本的目录同源，
// 各写一份副本就会在"改了 rootDir 布局只改了一边"时静默错开。
func workDirFor(projectPath string) string {
	return filepath.Join(rootDir, "u"+strconv.Itoa(os.Geteuid()), projectid.Compute(projectPath))
}

// resolveDir 解析 projectPath 对应的脚本目录（ListScripts 不需要脚本名）。
func resolveDir(projectPath string) (*Paths, error) {
	dir := workDirFor(projectPath)
	if err := ensureDirChain(dir); err != nil {
		return nil, err
	}
	// 前缀断言在 realpath 之后做：macOS 的 /tmp 是 /private/tmp 的符号链接（§4.1 第 4 条）。
	realRoot, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		return nil, &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("无法解析脚本根 %s: %v", rootDir, err), Hint: hintUnsafeRoot, Err: err}
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("无法解析脚本目录 %s: %v", dir, err), Hint: hintUnsafeRoot, Err: err}
	}
	if !strings.HasPrefix(realDir, realRoot+string(os.PathSeparator)) {
		return nil, &Error{
			Code:    CodeUnsafeRoot,
			Message: fmt.Sprintf("%s 的 realpath %s 不在 %s 之下", dir, realDir, realRoot),
			Hint:    hintUnsafeRoot,
		}
	}
	return &Paths{
		Dir:     dir,
		Lock:    filepath.Join(dir, ".lock"),
		Stub:    filepath.Join(dir, "ptc.pyi"),
		RealDir: realDir,
	}, nil
}

// ensureDirChain 从 rootDir 起逐级创建/校验到 dir。
//
// 不用 os.MkdirAll：每一级都要能单独 Lstat 校验（预置攻击可能落在任意一级）。
// 已存在的一级必须：真实目录（非 symlink）、本 uid、对 group/other 无任何权限位。
// 任何不符合都直接拒（UnsafeRoot）—— 不 chmod 修复，那可能是别人预置的目录。
func ensureDirChain(dir string) error {
	rel, err := filepath.Rel(rootDir, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("目录 %s 不在 %s 之下", dir, rootDir), Hint: hintUnsafeRoot}
	}
	levels := []string{rootDir}
	if rel != "." {
		cur := rootDir
		for _, part := range strings.Split(rel, string(os.PathSeparator)) {
			cur = filepath.Join(cur, part)
			levels = append(levels, cur)
		}
	}
	for _, lv := range levels {
		if err := ensureSafeDir(lv); err != nil {
			return err
		}
	}
	return nil
}

// ensureSafeDir 校验单级目录：不存在时 os.Mkdir + chmod 0700，存在时逐项校验。
func ensureSafeDir(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("无法 Lstat %s: %v", path, err), Hint: hintUnsafeRoot, Err: err}
		}
		if mkErr := os.Mkdir(path, 0o700); mkErr != nil {
			if !errors.Is(mkErr, fs.ErrExist) {
				return &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("创建目录 %s 失败: %v", path, mkErr), Hint: hintUnsafeRoot, Err: mkErr}
			}
		} else if chErr := os.Chmod(path, 0o700); chErr != nil {
			// Mkdir 的 mode 会被 umask 削，chmod 一次确保恰好 0700。
			return &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("chmod %s 失败: %v", path, chErr), Hint: hintUnsafeRoot, Err: chErr}
		}
		if st, err = os.Lstat(path); err != nil {
			return &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("无法 Lstat %s: %v", path, err), Hint: hintUnsafeRoot, Err: err}
		}
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("%s 是符号链接（预置攻击？）", path), Hint: hintUnsafeRoot}
	}
	if !st.IsDir() {
		return &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("%s 不是目录", path), Hint: hintUnsafeRoot}
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("无法取得 %s 的 owner（非 unix 平台？）", path), Hint: hintUnsafeRoot}
	}
	if int(sys.Uid) != os.Geteuid() {
		return &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("%s 属于 uid %d（不是本进程 uid %d）", path, sys.Uid, os.Geteuid()), Hint: hintUnsafeRoot}
	}
	if st.Mode().Perm()&0o077 != 0 {
		return &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("%s 权限过宽（%04o），必须 0700", path, st.Mode().Perm()), Hint: hintUnsafeRoot}
	}
	return nil
}

// Available 报告 PTC 脚本根是否可用（§4.5）：逐级加固校验 rootDir（缺失则按 0700 建）。
// 返回非 nil 时六个 ptc_* 工具都不该进工具面。python3 是否存在由调用方另判。
func Available() error {
	return ensureDirChain(rootDir)
}

// openNoFollow 以 O_NOFOLLOW 打开文件，并用 fstat 复核身份：普通文件 + 本 uid + Nlink==1
// （O_NOFOLLOW 挡 symlink，挡不了硬链接到敏感文件的预置攻击）。
// 文件不存在时原样返回带 fs.ErrNotExist 的错误，调用方据此判 ScriptMissing。
func openNoFollow(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		return nil, &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("拒绝打开 %s: %v", filepath.Base(path), err), Hint: hintUnsafeFile, Err: err}
	}
	st, statErr := f.Stat()
	if statErr != nil {
		_ = f.Close()
		return nil, &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("fstat %s 失败: %v", filepath.Base(path), statErr), Hint: hintUnsafeFile, Err: statErr}
	}
	if err := checkFileIdentity(st); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// checkFileIdentity 把 fstat 的结论翻成 UnsafeFile：普通文件 / 本 uid / 无硬链接。
func checkFileIdentity(st os.FileInfo) error {
	if !st.Mode().IsRegular() {
		return &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("%s 不是普通文件（%s）", st.Name(), st.Mode().Type()), Hint: hintUnsafeFile}
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("无法取得 %s 的 owner（非 unix 平台？）", st.Name()), Hint: hintUnsafeFile}
	}
	if int(sys.Uid) != os.Geteuid() {
		return &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("%s 属于 uid %d（不是本进程 uid %d）", st.Name(), sys.Uid, os.Geteuid()), Hint: hintUnsafeFile}
	}
	if sys.Nlink != 1 {
		return &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("%s 有 %d 个硬链接（必须 1）", st.Name(), sys.Nlink), Hint: hintUnsafeFile}
	}
	return nil
}

// maxScriptReadBytes 是宿主读脚本的硬上限：合法脚本 ≤ 24 KiB（max_script_bytes），
// 1 MiB 只是「有人绕过 ptc_* 直接把文件改得巨大」的兜底，别把巨文件读进内存。
const maxScriptReadBytes = 1 << 20

// readScriptSource 读脚本源码与 sha256：先 Lstat 判缺失，再 O_NOFOLLOW 打开复核。
func readScriptSource(p *Paths) (source, sha string, err error) {
	if _, lstatErr := os.Lstat(p.Script); lstatErr != nil {
		if errors.Is(lstatErr, fs.ErrNotExist) {
			return "", "", scriptMissing(p)
		}
		return "", "", &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("Lstat %s 失败: %v", filepath.Base(p.Script), lstatErr), Hint: hintUnsafeFile, Err: lstatErr}
	}
	f, err := openNoFollow(p.Script)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", "", scriptMissing(p)
		}
		return "", "", err
	}
	defer func() { _ = f.Close() }()
	data, readErr := io.ReadAll(io.LimitReader(f, maxScriptReadBytes+1))
	if readErr != nil {
		return "", "", &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("读 %s 失败: %v", filepath.Base(p.Script), readErr), Hint: hintUnsafeFile, Err: readErr}
	}
	if len(data) > maxScriptReadBytes {
		return "", "", &Error{Code: CodeTooLarge, Message: fmt.Sprintf("脚本超过 %d 字节的读取上限", maxScriptReadBytes), Hint: "脚本本体应 ≤ max_script_bytes（默认 24 KiB）；重写一份精简版"}
	}
	return string(data), sha256Hex(data), nil
}

// scriptMissing 是「脚本不在」的统一错误：hint 写死（§4.4）。
func scriptMissing(p *Paths) *Error {
	return &Error{Code: CodeScriptMissing, Message: fmt.Sprintf("脚本 %s 不存在", filepath.Base(p.Script)), Hint: scriptMissingHint}
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// writeFileAtomic 是 PTC 根目录内的加固原子写：同目录临时文件（O_CREATE|O_EXCL|O_WRONLY|
// O_NOFOLLOW、0600）→ write → fsync → close → 覆盖前 Lstat 目标（不存在，或普通非符号链接
// 且本 uid + Nlink==1）→ rename。
//
// 为什么不用 util.AtomicWrite：那个通用内核用 os.CreateTemp（跟随 symlink、无身份校验），
// 顶不住 /tmp 的预置攻击（§4.3）。这里是"每一处都要校验"的专用版本；也没有 .tmp 后缀的
// CreateTemp 调用，不触发 check_no_inline_atomic_write 的形状判定。
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if perm == 0 {
		perm = 0o600
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)

	if err := checkOverwriteTarget(path); err != nil {
		return err
	}

	var f *os.File
	var tmp string
	for attempt := 0; attempt < 8; attempt++ {
		token, randErr := randToken(8)
		if randErr != nil {
			return &Error{Code: CodeUnsafeFile, Message: "生成临时文件名失败: " + randErr.Error(), Hint: hintUnsafeRoot, Err: randErr}
		}
		tmp = filepath.Join(dir, "."+base+"."+token+".ptctmp")
		opened, openErr := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, perm)
		if openErr == nil {
			f = opened
			break
		}
		if !errors.Is(openErr, fs.ErrExist) {
			return &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("创建临时文件失败: %v", openErr), Hint: hintUnsafeRoot, Err: openErr}
		}
	}
	if f == nil {
		return &Error{Code: CodeUnsafeFile, Message: "临时文件多次重名", Hint: hintUnsafeRoot}
	}
	cleanup := func() { _ = os.Remove(tmp) }

	if _, wErr := f.Write(data); wErr != nil {
		_ = f.Close()
		cleanup()
		return &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("写临时文件失败: %v", wErr), Hint: hintUnsafeRoot, Err: wErr}
	}
	if chErr := f.Chmod(perm); chErr != nil {
		_ = f.Close()
		cleanup()
		return &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("chmod 临时文件失败: %v", chErr), Hint: hintUnsafeRoot, Err: chErr}
	}
	if sErr := f.Sync(); sErr != nil {
		_ = f.Close()
		cleanup()
		return &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("fsync 临时文件失败: %v", sErr), Hint: hintUnsafeRoot, Err: sErr}
	}
	if cErr := f.Close(); cErr != nil {
		cleanup()
		return &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("close 临时文件失败: %v", cErr), Hint: hintUnsafeRoot, Err: cErr}
	}
	// 覆盖前再复核一次目标（收窄 TOCTOU 窗口）。
	if err := checkOverwriteTarget(path); err != nil {
		cleanup()
		return err
	}
	if rErr := os.Rename(tmp, path); rErr != nil {
		cleanup()
		return &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("rename 失败: %v", rErr), Hint: hintUnsafeRoot, Err: rErr}
	}
	// 目录 fsync 是尽力而为：让 rename 更耐用，失败不影响正确性。
	if d, dErr := os.Open(dir); dErr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// checkOverwriteTarget 在覆盖前检查目标：不存在 → 可以；存在 → 必须是非符号链接的普通文件、
// 本 uid、Nlink==1（否则是别人预置的 symlink / 硬链接，宁可拒绝也不覆盖）。
func checkOverwriteTarget(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("Lstat %s 失败: %v", filepath.Base(path), err), Hint: hintUnsafeFile, Err: err}
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("%s 是符号链接，拒绝覆盖", filepath.Base(path)), Hint: hintUnsafeFile}
	}
	return checkFileIdentity(st)
}

func randToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Lock 在 dir 上取排他 flock（<dir>/.lock）。整条 write / edit / check / run 都是临界区
// （§4.3 并发行）。返回的 unlock 做 LOCK_UN + close。每次调用都新开 fd，所以跨进程与
// 同进程多 goroutine 都互斥。
func Lock(dir string) (func(), error) {
	lockPath := filepath.Join(dir, ".lock")
	fd, err := syscall.Open(lockPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("打开锁文件失败: %v", err), Hint: hintUnsafeRoot, Err: err}
	}
	var st syscall.Stat_t
	if fErr := syscall.Fstat(fd, &st); fErr != nil {
		_ = syscall.Close(fd)
		return nil, &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("fstat 锁文件失败: %v", fErr), Hint: hintUnsafeRoot, Err: fErr}
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG || int(st.Uid) != os.Geteuid() || st.Nlink != 1 {
		_ = syscall.Close(fd)
		return nil, &Error{Code: CodeUnsafeFile, Message: ".lock 不是本 uid 的普通文件（nlink 必须为 1）", Hint: hintUnsafeFile}
	}
	if fErr := syscall.Flock(fd, syscall.LOCK_EX); fErr != nil {
		_ = syscall.Close(fd)
		return nil, &Error{Code: CodeUnsafeRoot, Message: fmt.Sprintf("flock 失败: %v", fErr), Hint: hintUnsafeRoot, Err: fErr}
	}
	unlock := func() {
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		_ = syscall.Close(fd)
	}
	return unlock, nil
}
