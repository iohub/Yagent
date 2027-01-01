package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestDelegateTotalTimeoutDefault(t *testing.T) {
	if DefaultDelegateTotalTimeout != 20*time.Minute {
		t.Fatalf("DefaultDelegateTotalTimeout = %v, want 20m", DefaultDelegateTotalTimeout)
	}

	for _, arm := range []struct {
		name string
		body string
	}{
		{"键不写", twoProviders},
		{"显式写 0s", twoProviders + "[agent]\ndelegate_total_timeout = \"0s\"\n"},
	} {
		cfg, err := LoadFromFile(writeCfg(t, arm.body))
		if err != nil {
			t.Fatalf("%s: load: %v", arm.name, err)
		}
		if got := cfg.Agent.DelegateTotalTimeout; got != DefaultDelegateTotalTimeout {
			t.Errorf("%s: 生效 delegate_total_timeout = %v, want 默认 %v", arm.name, got, DefaultDelegateTotalTimeout)
		}
	}

	explicit, err := LoadFromFile(writeCfg(t, twoProviders+"[agent]\ndelegate_total_timeout = \"7m\"\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := explicit.Agent.DelegateTotalTimeout; got != 7*time.Minute {
		t.Errorf("显式 delegate_total_timeout = %v, want 7m", got)
	}

	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	disabled, err := LoadFromFile(writeCfg(t, twoProviders+"[agent]\ndelegate_total_timeout = \"-1m\"\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := disabled.Agent.DelegateTotalTimeout; got >= 0 {
		t.Errorf("负 delegate_total_timeout = %v, want 保持负值（禁用哨兵，不能钳成 0）", got)
	}
	logged := buf.String()
	if !strings.Contains(logged, "delegate_total_timeout") {
		t.Errorf("显式禁用总上限没有点名该键的 warn：%q", logged)
	}
	if !strings.Contains(logged, "禁用") || !strings.Contains(logged, "无限等待") {
		t.Errorf("禁用告警没有说清后果（会无限等待）：%q", logged)
	}
}

func TestDelegateTotalTimeoutDefaultDoesNotTripIdleWarning(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	if _, err := LoadFromFile(writeCfg(t, twoProviders)); err != nil {
		t.Fatalf("load: %v", err)
	}
	if strings.Contains(buf.String(), "小于 delegate_idle_timeout") {
		t.Errorf("默认 20m 不该触发「总上限小于 idle」告警：%q", buf.String())
	}
}
