package config

import (
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

// loadBlackboardCfg 加载一份带指定 [blackboard] 段的最小配置，测试结束时恢复全局缺省。
func loadBlackboardCfg(t *testing.T, section string) *Config {
	t.Helper()
	t.Cleanup(func() {
		SetGlobalBlackboard(DefaultBlackboardConfig(), BlackboardPresence{})
	})
	cfg, err := LoadFromFile(minimalConfig(t, section))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	return cfg
}

// 老配置没有这一段：零值会把索引静默关掉，必须由整表缺省兜住。
func TestBlackboardDefaultsWhenSectionAbsent(t *testing.T) {
	cfg := loadBlackboardCfg(t, "")
	d := DefaultBlackboardConfig()

	if cfg.Blackboard != d {
		t.Errorf("cfg.Blackboard = %+v, want %+v（归一化后不留零值）", cfg.Blackboard, d)
	}

	active := GlobalBlackboard()
	if active != d {
		t.Errorf("effective config = %+v, want defaults %+v", active, d)
	}
	// 最危险的一条：没写这一段 ≠ index_max_notes = 0。
	if active.IndexMaxNotes != 12 {
		t.Errorf("IndexMaxNotes = %d, want 12 — 缺段落不能等于关掉索引", active.IndexMaxNotes)
	}
	if active.TTL != 168*time.Hour {
		t.Errorf("TTL = %v, want 168h", active.TTL)
	}
	if active.MaxNotesPerBoard != 200 {
		t.Errorf("MaxNotesPerBoard = %d, want 200", active.MaxNotesPerBoard)
	}
}

// index_max_notes 的 0 有意义（关掉索引注入），显式写出来就必须尊重。
func TestBlackboardExplicitZeroIndexMaxNotes(t *testing.T) {
	cfg := loadBlackboardCfg(t, "\n[blackboard]\nindex_max_notes = 0\n")
	if cfg.Blackboard.IndexMaxNotes != 0 {
		t.Errorf("cfg.Blackboard.IndexMaxNotes = %d, want 0", cfg.Blackboard.IndexMaxNotes)
	}
	active := GlobalBlackboard()
	if active.IndexMaxNotes != 0 {
		t.Errorf("IndexMaxNotes = %d, want the explicit 0（关掉索引注入）", active.IndexMaxNotes)
	}
	if active.IndexLineChars != 160 || active.SummaryMaxRunes != 1200 ||
		active.TTL != 168*time.Hour || active.MaxNotesPerBoard != 200 {
		t.Errorf("被删键必须取默认值: %+v", active)
	}
}

// 只写了一半的段：写过的尊重，没写的取默认。
func TestBlackboardPartialSection(t *testing.T) {
	loadBlackboardCfg(t, "\n[blackboard]\nindex_max_notes = 5\n")

	active := GlobalBlackboard()
	if active.IndexMaxNotes != 5 {
		t.Errorf("IndexMaxNotes = %d, want 5", active.IndexMaxNotes)
	}
	if active.IndexLineChars != 160 || active.SummaryMaxRunes != 1200 ||
		active.TTL != 168*time.Hour || active.MaxNotesPerBoard != 200 {
		t.Errorf("unset keys in a partially written section must still default: %+v", active)
	}
}

// 负数一律视为脏值（"不清理"/"关掉"必须显式写 0）。
func TestBlackboardNegativeValuesFallBackToDefaults(t *testing.T) {
	loadBlackboardCfg(t, "\n[blackboard]\nindex_max_notes = -1\n")

	active := GlobalBlackboard()
	if active.IndexMaxNotes != 12 {
		t.Errorf("IndexMaxNotes = %d, want 12 (负数不等于关掉)", active.IndexMaxNotes)
	}
	if active.IndexLineChars != 160 || active.SummaryMaxRunes != 1200 {
		t.Errorf("budget keys = (%d,%d), want (160,1200)", active.IndexLineChars, active.SummaryMaxRunes)
	}
	if active.MaxNotesPerBoard != 200 {
		t.Errorf("MaxNotesPerBoard = %d, want 200 (0 和负数都是脏值)", active.MaxNotesPerBoard)
	}
	if active.TTL != 168*time.Hour {
		t.Errorf("TTL = %v, want 168h", active.TTL)
	}
}

// 被删掉的四个键（index_line_chars / summary_max_runes / ttl / max_notes_per_board）
// 既不再生效，也必须在 removedKeyReports 里被点名。
func TestBlackboardRemovedKeysAreReportedAndIgnored(t *testing.T) {
	path := minimalConfig(t, `
[blackboard]
index_max_notes = 7
index_line_chars = 0
summary_max_runes = -5
ttl = "0"
max_notes_per_board = -1
`)
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Blackboard.IndexMaxNotes != 7 {
		t.Errorf("IndexMaxNotes = %d, want 7", cfg.Blackboard.IndexMaxNotes)
	}
	active := GlobalBlackboard()
	if active.IndexLineChars != 160 || active.SummaryMaxRunes != 1200 ||
		active.TTL != 168*time.Hour || active.MaxNotesPerBoard != 200 {
		t.Errorf("被删键不该改变生效值: %+v", active)
	}

	md, err := toml.DecodeFile(path, &rawConfig{})
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if reports := strings.Join(removedKeyReports(md), "; "); !strings.Contains(reports, "blackboard") {
		t.Errorf("removedKeyReports 里没有 [blackboard] 的已删键: %s", reports)
	}
}

// 只剩不认识键的段落等同于没写过：不能因为有 [blackboard] 表头就当成用户显式配置。
func TestBlackboardStaleOnlySectionFallsBackToDefaults(t *testing.T) {
	loadBlackboardCfg(t, "\n[blackboard]\nnotes_enabled = true\n")

	active := GlobalBlackboard()
	if active.IndexMaxNotes != 12 {
		t.Errorf("IndexMaxNotes = %d, want 12 (不能因为表头存在就留 0)", active.IndexMaxNotes)
	}
	if active.TTL != 168*time.Hour {
		t.Errorf("TTL = %v, want 168h", active.TTL)
	}
}

// 归一化规则本身的单元测试（不经过 TOML）：SetGlobalBlackboard 的签名与语义都没变，
// 只是调用点的 presence 由 raw 指针算出。
func TestSetGlobalBlackboardNormalization(t *testing.T) {
	defer SetGlobalBlackboard(DefaultBlackboardConfig(), BlackboardPresence{})

	SetGlobalBlackboard(BlackboardConfig{
		IndexMaxNotes:    0,
		IndexLineChars:   0,
		SummaryMaxRunes:  0,
		TTL:              -time.Hour,
		MaxNotesPerBoard: 0,
	}, BlackboardPresence{
		Section:        true,
		IndexMaxNotes:  true,
		IndexLineChars: true,
		TTL:            true,
	})

	got := GlobalBlackboard()
	if got.IndexMaxNotes != 0 {
		t.Errorf("IndexMaxNotes = %d, want 0", got.IndexMaxNotes)
	}
	if got.IndexLineChars != 0 {
		t.Errorf("IndexLineChars = %d, want 0（不裁剪）", got.IndexLineChars)
	}
	if got.SummaryMaxRunes != 1200 {
		t.Errorf("SummaryMaxRunes = %d, want default 1200", got.SummaryMaxRunes)
	}
	if got.MaxNotesPerBoard != 200 {
		t.Errorf("MaxNotesPerBoard = %d, want 200（0 是脏值，不是不限）", got.MaxNotesPerBoard)
	}

	// 段不存在时一切照默认，忽略传入的脏值。
	SetGlobalBlackboard(BlackboardConfig{IndexMaxNotes: 0, TTL: -time.Second}, BlackboardPresence{})
	if got = GlobalBlackboard(); got != DefaultBlackboardConfig() {
		t.Errorf("absent section = %+v, want defaults", got)
	}

	// 段存在但键没写：取默认。
	SetGlobalBlackboard(BlackboardConfig{}, BlackboardPresence{Section: true})
	if got = GlobalBlackboard(); got != DefaultBlackboardConfig() {
		t.Errorf("section without key presence = %+v, want defaults", got)
	}
}
