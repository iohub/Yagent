package config

//

import (
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func loadResumeCfg(t *testing.T, section string) *Config {
	t.Helper()
	t.Cleanup(func() {
		SetGlobalResume(DefaultResumeConfig(), ResumePresence{})
	})
	cfg, err := LoadFromFile(minimalConfig(t, section))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	return cfg
}

func TestResumeDefaultsWhenSectionAbsent(t *testing.T) {
	cfg := loadResumeCfg(t, "")
	d := DefaultResumeConfig()

	if cfg.Resume != d {
		t.Errorf("cfg.Resume = %+v, want %+v（归一化后不留零值）", cfg.Resume, d)
	}
	active := GlobalResume()
	if active != d {
		t.Errorf("effective config = %+v, want defaults %+v", active, d)
	}
	if !active.Enable {
		t.Error("Enable = false 时整段缺省会把检查点与重放静默关掉")
	}
	if active.MaxReplayMessages != 2000 {
		t.Errorf("MaxReplayMessages = %d, want 2000", active.MaxReplayMessages)
	}
	if active.DegradeOnWorkspaceChange != DegradeWorkspaceWarn || !active.CheckpointWorkspace {
		t.Errorf("策略默认值变了: %+v", active)
	}
}

func TestResumeRemovedKeysAreReportedAndIgnored(t *testing.T) {
	path := minimalConfig(t, `
[resume]
max_replay_messages = 0
replay_token_budget = 12345
degrade_on_workspace_change = "blockk"
checkpoint_workspace = false
`)
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Resume != DefaultResumeConfig() {
		t.Errorf("被删键不该改变生效值: %+v", cfg.Resume)
	}
	if got := GlobalResume(); got != DefaultResumeConfig() {
		t.Errorf("全局 resume = %+v, want defaults", got)
	}

	md, err := toml.DecodeFile(path, &rawConfig{})
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if reports := strings.Join(removedKeyReports(md), "; "); !strings.Contains(reports, "resume") {
		t.Errorf("removedKeyReports 里没有 [resume] 的已删键: %s", reports)
	}
}

func TestResumeEnableFalseIsHonoured(t *testing.T) {
	loadResumeCfg(t, "\n[resume]\nenable = false\n")
	active := GlobalResume()
	if active.Enable {
		t.Error("Enable = false 被归一化改回了 true")
	}
	if ResumeEnabled() {
		t.Error("ResumeEnabled() 在 enable=false 时必须为假")
	}
	if !active.CheckpointWorkspace || active.MaxReplayMessages != 2000 {
		t.Errorf("其余字段必须取默认: %+v", active)
	}
}

func TestResumeKillSwitchBeatsConfig(t *testing.T) {
	loadResumeCfg(t, "")
	if !ResumeEnabled() {
		t.Fatal("整段缺省应当启用")
	}
	t.Setenv("YAGENT_RESUME", "0")
	if ResumeEnabled() {
		t.Error("YAGENT_RESUME=0 没有关掉这套机制")
	}
	t.Setenv("YAGENT_RESUME", "1")
	if !ResumeEnabled() {
		t.Error("只有取值恰好是 0 才算关闭，其它值必须忽略")
	}
}

func TestResumeStaleOnlySectionFallsBackToDefaults(t *testing.T) {
	loadResumeCfg(t, "\n[resume]\nenble = false\n")
	if !GlobalResume().Enable {
		t.Error("enble 不是合法键，不该被当成 enable=false 生效")
	}
	if GlobalResume().MaxReplayMessages != 2000 {
		t.Errorf("MaxReplayMessages = %d, want 2000", GlobalResume().MaxReplayMessages)
	}
}

func TestResumeStaleKeyAlongsideExplicitValve(t *testing.T) {
	loadResumeCfg(t, "\n[resume]\nenable = false\nenble = true\n")
	if GlobalResume().Enable {
		t.Error("显式的 enable=false 被拼错的键带偏了")
	}
}
