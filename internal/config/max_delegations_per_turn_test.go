package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// [agent] max_delegations_per_turn：0 = 不限制（默认，等于旧行为），正数 = 单 turn 委派上限。
// 负数是**非法值：validate() 返回 error**，与本文件隔壁 tool_result_max_tokens 的"负数钳成 0"
// 刻意相反 —— 0 在这里同样表示"不限制"，而它是唯一能收口"一个 turn 无限委派"的预算
// （没有默认闸门兜底），钳成 0 等于把一次配置笔误变成"限额整体静默失效"。
func TestMaxDelegationsPerTurn(t *testing.T) {
	if DefaultMaxDelegationsPerTurn != 0 {
		t.Errorf("DefaultMaxDelegationsPerTurn = %d, want 0（默认不限制 = 旧行为）", DefaultMaxDelegationsPerTurn)
	}

	t.Run("未配与正数", func(t *testing.T) {
		for _, arm := range []struct {
			name string
			body string
			want int
		}{
			{"整段 [agent] 都没写", twoProviders, 0},
			{"段里没提这个键", twoProviders + "\n[agent]\ndirector_max_steps = 100\n", 0},
			{"显式写 0 = 不限制", twoProviders + "\n[agent]\nmax_delegations_per_turn = 0\n", 0},
			{"正数原样保留", twoProviders + "\n[agent]\nmax_delegations_per_turn = 3\n", 3},
		} {
			cfg, err := LoadFromFile(writeCfg(t, arm.body))
			if err != nil {
				t.Fatalf("%s: load: %v", arm.name, err)
			}
			if cfg.Agent.MaxDelegationsPerTurn != arm.want {
				t.Errorf("%s: MaxDelegationsPerTurn = %d, want %d", arm.name, cfg.Agent.MaxDelegationsPerTurn, arm.want)
			}
		}
	})

	// 负数必须让 LoadFromFile 失败，而不是静默变成 0（= 无限委派）。
	t.Run("负数被拒收而不是钳成0", func(t *testing.T) {
		path := writeCfg(t, twoProviders+"\n[agent]\nmax_delegations_per_turn = -1\n")
		cfg, err := LoadFromFile(path)
		if err == nil {
			t.Fatalf("负数居然加载成功了（MaxDelegationsPerTurn = %d）—— 钳成 0 等于把限额静默关掉",
				cfg.Agent.MaxDelegationsPerTurn)
		}
		if !strings.Contains(err.Error(), "max_delegations_per_turn") {
			t.Errorf("错误文案没点名这个键：%v", err)
		}
	})

	// 模板是用户看到的那份配置：缺了它"默认 0 = 不限制"只活在代码里。
	t.Run("模板带这个键且校验通过", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.toml")
		if _, err := EnsureConfigExists(path); err != nil {
			t.Fatalf("EnsureConfigExists: %v", err)
		}
		cfg, err := LoadFromFile(path)
		if err != nil {
			t.Fatalf("load 模板: %v", err)
		}
		if cfg.Agent.MaxDelegationsPerTurn != 0 {
			t.Errorf("模板里的 max_delegations_per_turn = %d, want 0", cfg.Agent.MaxDelegationsPerTurn)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read 模板: %v", err)
		}
		if !strings.Contains(string(raw), "\nmax_delegations_per_turn = ") {
			t.Error("模板里没有 max_delegations_per_turn 这一行")
		}
	})

	// 运行期写回只走 SetKeyInSection（不整文件重编码）：新键写不进去 = 这个开关在写回路径上是死的。
	t.Run("persist可写且注释逐字节保留", func(t *testing.T) {
		path := writeCfg(t, twoProviders+"\n[agent]\nmax_steps = 50 # keep me\n")

		if err := SetKeyInSection(path, "agent", "max_delegations_per_turn", "2"); err != nil {
			t.Fatalf("SetKeyInSection: %v", err)
		}
		cfg, err := LoadFromFile(path)
		if err != nil {
			t.Fatalf("load after write: %v", err)
		}
		if cfg.Agent.MaxDelegationsPerTurn != 2 {
			t.Errorf("写回后 MaxDelegationsPerTurn = %d, want 2", cfg.Agent.MaxDelegationsPerTurn)
		}
		rawBytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read file: %v", err)
		}
		if !strings.Contains(string(rawBytes), "max_steps = 50 # keep me") {
			t.Errorf("写回把同段其它行的注释改了：\n%s", rawBytes)
		}
		// 键已存在，走替换分支：写 0 要能把它关回"不限制"。
		if err := SetKeyInSection(path, "agent", "max_delegations_per_turn", "0"); err != nil {
			t.Fatalf("SetKeyInSection(2): %v", err)
		}
		cfg, err = LoadFromFile(path)
		if err != nil {
			t.Fatalf("load after second write: %v", err)
		}
		if cfg.Agent.MaxDelegationsPerTurn != 0 {
			t.Errorf("第二次写回后 MaxDelegationsPerTurn = %d, want 0（显式 0 = 不限制）", cfg.Agent.MaxDelegationsPerTurn)
		}
	})
}
