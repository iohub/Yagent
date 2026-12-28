package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// delegate_total_timeout 的三态语义（P1-B）：
//
//	未配 / 0 → 回填 DefaultDelegateTotalTimeout（20m）
//	正数     → 用配置值
//	负值     → 显式禁用总上限（原样保留 + warn，会无限等待）
//
// 为什么默认不再是"不限"：执行期有 activity 心跳，idle 看门狗会被一直续期、永不触发，
// 不设总上限的话一个"每轮都能推进但永不收尾"的子 Agent 可以无限占着一格并发槽。
func TestDelegateTotalTimeoutDefault(t *testing.T) {
	if DefaultDelegateTotalTimeout != 20*time.Minute {
		t.Fatalf("DefaultDelegateTotalTimeout = %v, want 20m", DefaultDelegateTotalTimeout)
	}

	// 未配 → 默认 20m（键不写与写 0 是同一条路径：分析出来都是零值）。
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

	// 显式正数 → 用配置值，不被默认覆盖。
	explicit, err := LoadFromFile(writeCfg(t, twoProviders+"[agent]\ndelegate_total_timeout = \"7m\"\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := explicit.Agent.DelegateTotalTimeout; got != 7*time.Minute {
		t.Errorf("显式 delegate_total_timeout = %v, want 7m", got)
	}

	// 显式禁用：负值必须原样保留（0 已经表示"取默认 20m"了，钳成 0 等于静默加上限），
	// 并且必须打一条 warn —— 无限等待会卡住一格并发槽，不能静默生效。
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

// 默认的 20m 与派生 idle（max(10m, llm timeout+5m)）不冲突：默认 llm timeout 10m →
// 派生 idle 15m < 20m，不该有"总上限先于空闲阈值触发"的告警。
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
