package ptc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

// State 是 <name>.py.state.json 的内容：校验缓存 + 失败计数 + 上次运行统计（§8）。
type State struct {
	SHA256      string    `json:"sha256"`
	CacheKey    string    `json:"cache_key,omitempty"`
	CheckOK     bool      `json:"check_ok"`
	Diagnostics []Issue   `json:"diagnostics,omitempty"`
	Elided      int       `json:"elided,omitempty"`
	LastRun     *RunStats `json:"last_run,omitempty"`
	FailStreak  int       `json:"fail_streak"`
	UpdatedAt   string    `json:"updated_at"`
}

// maxStateBytes 是 state.json 的读取上限（它只是缓存，不需要很大）。
const maxStateBytes = 1 << 20

// ReadState 读 state.json。不存在（或内容坏）返回 (nil, nil)：缓存丢了只是重校验一次
// （§4.4），不该让 ptc_run 失败。只有「文件存在但不是我们的安全文件」
// （符号链接 / 他人文件 / 硬链接）才返回 UnsafeFile。
func ReadState(p *Paths) (*State, error) {
	if _, err := os.Lstat(p.State); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, &Error{Code: CodeUnsafeFile, Message: fmt.Sprintf("Lstat state 失败: %v", err), Hint: hintUnsafeFile, Err: err}
	}
	f, err := openNoFollow(p.State)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var st State
	if decErr := json.NewDecoder(io.LimitReader(f, maxStateBytes)).Decode(&st); decErr != nil {
		// 坏 JSON：按「没有缓存」处理（下面会重校验一次并把它覆盖掉）。
		return nil, nil
	}
	return &st, nil
}

// WriteState 原子写 state.json（0600）。
func WriteState(p *Paths, st *State) error {
	if st == nil {
		return nil
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return &Error{Code: CodeInvalid, Message: "state 无法序列化: " + err.Error(), Err: err}
	}
	b = append(b, '\n')
	return writeFileAtomic(p.State, b, 0o600)
}

// StateCacheFresh 判定 state 还能不能当校验缓存用：上一次校验必须成功过，且 cache_key
// 与当前的 (内容 sha256, manifest hash, validator version) 完全一致（§8）。
func StateCacheFresh(st *State, cacheKey string) bool {
	return st != nil && st.CheckOK && cacheKey != "" && st.CacheKey == cacheKey
}
