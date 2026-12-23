package config

import (
	"path/filepath"
	"testing"
)

// [agent] max_exit_payload_bytes 必须真的落到结构体上（"认了但取错名"）。
// 没写 → 零值：默认折叠在 agents.NormalizeMaxExitPayloadBytes 里，与 max_parallel_* 同一套
// "0 = 没配"的约定（但那一套是 1 = 串行，这里没有关掉的语义）。
func TestLoadFromFile_MaxExitPayloadBytes(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders+"\n[agent]\nmax_exit_payload_bytes = 1024\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agent.MaxExitPayloadBytes != 1024 {
		t.Errorf("MaxExitPayloadBytes = %d, want 1024", cfg.Agent.MaxExitPayloadBytes)
	}

	bare, err := LoadFromFile(writeCfg(t, twoProviders))
	if err != nil {
		t.Fatalf("load bare: %v", err)
	}
	if bare.Agent.MaxExitPayloadBytes != 0 {
		t.Errorf("没写这个键时 = %d, want 0（由 agents 折成默认 32768）", bare.Agent.MaxExitPayloadBytes)
	}
}

// 负数是非法值：validate() 把它钳成 0（= 取默认），别让"配错"与"没配"在日志和下游里无法区分。
func TestValidate_MaxExitPayloadBytesNegativeClampsToZero(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders+"\n[agent]\nmax_exit_payload_bytes = -1\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agent.MaxExitPayloadBytes != 0 {
		t.Errorf("负值没有被钳成 0: %d", cfg.Agent.MaxExitPayloadBytes)
	}
}

// 内嵌模板必须把默认值写出来：模板是用户看到的那份配置，缺了它"默认 32768"就只活在代码里。
func TestDefaultTemplateCarriesMaxExitPayloadBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := EnsureConfigExists(path); err != nil {
		t.Fatalf("EnsureConfigExists: %v", err)
	}
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agent.MaxExitPayloadBytes != 32768 {
		t.Errorf("模板里的 max_exit_payload_bytes = %d, want 32768", cfg.Agent.MaxExitPayloadBytes)
	}
}
