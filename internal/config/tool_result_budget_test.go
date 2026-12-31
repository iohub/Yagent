package config

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// tool_result_max_tokens 的 0 有语义（不限制 = 退回零闸门的旧行为），而"没写这个键"
// 解析出来同样是 0 —— 缺省判定必须看键的存在性（与 max_in_flight_requests 同一个坑 26）。
// 这里钉住四种写法各自落成什么数：缺省 4000、显式 0 保留 0、正数原样、负数归一成 0。
//
// 期望值写字面量 4000 而不是 DefaultToolResultMaxTokens：引用常量的话把默认值改成 0
// 这条测试照样绿，而"新机器默认有写入侧预算"正是它要守住的东西。
func TestLoadFromFile_ToolResultMaxTokens(t *testing.T) {
	if DefaultToolResultMaxTokens != 4000 {
		t.Errorf("DefaultToolResultMaxTokens = %d, want 4000", DefaultToolResultMaxTokens)
	}
	for _, arm := range []struct {
		line string
		want int
	}{
		{"", 4000},
		{"tool_result_max_tokens = 0", 0},
		{"tool_result_max_tokens = 1234", 1234},
		{"tool_result_max_tokens = -1", 0},
	} {
		body := twoProviders + fmt.Sprintf("\n[agent]\n%s\n", arm.line)
		cfg, err := LoadFromFile(writeCfg(t, body))
		if err != nil {
			t.Fatalf("line %q: load: %v", arm.line, err)
		}
		if cfg.Agent.ToolResultMaxTokens != arm.want {
			t.Errorf("line %q → ToolResultMaxTokens = %d, want %d", arm.line, cfg.Agent.ToolResultMaxTokens, arm.want)
		}
	}
}

// 整段 [agent] 都没写时也必须拿到默认上限，而不是 0（=不限制）。
func TestLoadFromFile_ToolResultBudgetDefaultWithoutAgentSection(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agent.ToolResultMaxTokens != 4000 {
		t.Errorf("没有 [agent] 段时 ToolResultMaxTokens = %d, want 4000", cfg.Agent.ToolResultMaxTokens)
	}
}

// SetKeyInSection 是运行期写回的唯一入口（不整文件重编码）。补一个新键之前必须确认
// 它能把 tool_result_max_tokens 写进 [agent] 段而且注释逐字节保留 —— 键存在性判定走
// tombstone 解码，写不进去等于这个开关在写回路径上是死的。
func TestSetKeyInSection_ToolResultMaxTokens(t *testing.T) {
	path := writeCfg(t, twoProviders+"\n[agent]\nmeta_retry_count = 7 # keep me\n")

	if err := SetKeyInSection(path, "agent", "tool_result_max_tokens", "2500"); err != nil {
		t.Fatalf("SetKeyInSection: %v", err)
	}
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("load after write: %v", err)
	}
	if cfg.Agent.ToolResultMaxTokens != 2500 {
		t.Errorf("写回后 ToolResultMaxTokens = %d, want 2500", cfg.Agent.ToolResultMaxTokens)
	}
	// 已有键的注释不许被吃掉（整文件重编码的典型症状）。
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	raw := string(rawBytes)
	if !strings.Contains(raw, "meta_retry_count = 7 # keep me") {
		t.Errorf("写回把同段其它行的注释改了：\n%s", raw)
	}
	// 再写一次（键已存在）走替换分支，同样生效。
	if err := SetKeyInSection(path, "agent", "tool_result_max_tokens", "0"); err != nil {
		t.Fatalf("SetKeyInSection(2): %v", err)
	}
	cfg, err = LoadFromFile(path)
	if err != nil {
		t.Fatalf("load after second write: %v", err)
	}
	if cfg.Agent.ToolResultMaxTokens != 0 {
		t.Errorf("第二次写回后 ToolResultMaxTokens = %d, want 0（显式 0 = 不限制）", cfg.Agent.ToolResultMaxTokens)
	}
}
