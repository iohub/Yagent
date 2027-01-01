package agents

import (
	"reflect"
	"testing"

	"yagent/internal/compression"
	"yagent/internal/config"
)

func TestCompressionOptionsFromConfig_MapsEveryConfigField(t *testing.T) {
	ec := config.EnhancedCommanderConfig{
		EnableContextCompression:    true,
		ContextCompressionThreshold: 1234,
		ToolResultKeepTokens:        56,
		EnableUltimateCompression:   true,
	}

	got := compressionOptionsFromConfig(ec)
	want := compression.Options{
		Enabled:         true,
		Threshold:       1234,
		KeepTokens:      56,
		UltimateEnabled: true,
	}
	if got != want {
		t.Errorf("compressionOptionsFromConfig() = %+v, want %+v", got, want)
	}

	//
	cfgFields, optFields := configurableKeyCount(ec), reflect.TypeOf(got).NumField()
	if cfgFields != optFields {
		t.Errorf("config.EnhancedCommanderConfig 有 %d 个配置键，compression.Options 只有 %d 个 —— 新增压缩配置项必须同步扩展两侧", cfgFields, optFields)
	}
}

func configurableKeyCount(v interface{}) int {
	t := reflect.TypeOf(v)
	n := 0
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.PkgPath != "" {

			continue
		}
		if tag := f.Tag.Get("toml"); tag == "" || tag == "-" {
			continue
		}
		n++
	}
	return n
}

func TestCompressionOptionsFromConfig_ZeroConfigDefaultsToEnabled(t *testing.T) {
	if got := compressionOptionsFromConfig(config.EnhancedCommanderConfig{}); got != (compression.Options{Enabled: true}) {
		t.Errorf("零值配置的转换结果 = %+v, want Enabled=true（未设置 → 缺省启用）", got)
	}
	if DefaultExecutorConfig().Compression != (compression.Options{}) {
		t.Errorf("DefaultExecutorConfig().Compression = %+v, want 全零", DefaultExecutorConfig().Compression)
	}
}
