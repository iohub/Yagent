package plasma_test

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"testing"

	"yagent/internal/plasma"
	"yagent/internal/toolspec"
)

//

func paletteDerivedTools(palette toolspec.Effect) []string {
	var names []string
	for _, s := range toolspec.Specs() {
		if s.Effect.Has(palette) {
			names = append(names, s.Name)
		}
	}
	sort.Strings(names)
	return names
}

func TestManifestToolsMatchPalette(t *testing.T) {
	m := (&plasma.Compiler{Palette: plasma.PlasmaPalette}).Manifest()
	want := paletteDerivedTools(plasma.PlasmaPalette)
	if len(want) == 0 {
		t.Fatal("palette 派生出 0 个工具 —— 注册表没有 populate（main_test.go 的空白 import 掉了？）")
	}
	got := make([]string, 0, len(m.Tools))
	for _, tool := range m.Tools {
		got = append(got, tool.Name)
		if len(tool.Effects) == 0 {
			t.Errorf("工具 %q 的 Effects 为空：Python 侧没法判断它的权限形状", tool.Name)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("manifest 工具数 = %d, palette 派生 = %d\n got=%v\nwant=%v", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("工具[%d] = %q, want %q（顺序必须是字典序）", i, got[i], want[i])
		}
	}
	if len(m.Palette) != len(plasma.PlasmaPalette.Names()) {
		t.Errorf("manifest.Palette = %v，与 PlasmaPalette.Names() 不等长", m.Palette)
	}
}

func TestManifestCapabilityLockIsStableAndPaletteSensitive(t *testing.T) {
	base := (&plasma.Compiler{Palette: plasma.PlasmaPalette}).Manifest()
	again := (&plasma.Compiler{Palette: plasma.PlasmaPalette}).Manifest()
	if base.CapabilityLock == "" {
		t.Fatal("CapabilityLock 为空：bundle.capability_lock 将无法溯源")
	}
	if base.CapabilityLock != again.CapabilityLock {
		t.Fatalf("同一份注册表两次得到不同的锁：%s vs %s", base.CapabilityLock, again.CapabilityLock)
	}

	narrow := plasma.PlasmaPalette &^ toolspec.EffectToolLoad
	narrowManifest := (&plasma.Compiler{Palette: narrow}).Manifest()
	if narrowManifest.CapabilityLock == base.CapabilityLock {
		t.Error("palette 改了一位，CapabilityLock 却没变 —— 锁没有覆盖 palette")
	}
	if len(narrowManifest.Tools) >= len(base.Tools) {
		t.Errorf("去掉 tool_load 后工具数没有下降：%d → %d",
			len(base.Tools), len(narrowManifest.Tools))
	}

	extra := plasma.BeyondBase(toolspec.EffectFSWrite|toolspec.EffectShell, plasma.PlasmaPalette)
	wideManifest := (&plasma.Compiler{Palette: plasma.PlasmaPalette | extra}).Manifest()
	if wideManifest.CapabilityLock == base.CapabilityLock {
		t.Error("palette 扩了能力位，CapabilityLock 却没变")
	}
}

func TestManifestRoundTripsThroughJSON(t *testing.T) {
	m := (&plasma.Compiler{Palette: plasma.PlasmaPalette}).Manifest()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back plasma.Manifest
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.CapabilityLock != m.CapabilityLock || len(back.Tools) != len(m.Tools) {
		t.Errorf("manifest 过一遍 JSON 后漂移: %+v", back)
	}
	if back.Defaults.LLMTimeout != m.Defaults.LLMTimeout {
		t.Errorf("defaults.llm_timeout = %q, want %q（必须是可读的 duration 文本）",
			back.Defaults.LLMTimeout, m.Defaults.LLMTimeout)
	}
}

func TestDiagCatalogMatchesCorpus(t *testing.T) {
	catalog := plasma.DiagCatalog()
	if len(catalog) == 0 {
		t.Fatal("DiagCatalog 为空")
	}
	inCatalog := make(map[string]bool, len(catalog))
	for _, c := range catalog {
		if c.Code == "" || c.Summary == "" {
			t.Errorf("码表条目不完整: %+v", c)
		}
		if c.Severity != plasma.SeverityError && c.Severity != plasma.SeverityWarning {
			t.Errorf("%s 的 severity = %q，只允许 error / warning", c.Code, c.Severity)
		}
		if inCatalog[c.Code] {
			t.Errorf("码表里 %s 重复", c.Code)
		}
		inCatalog[c.Code] = true
	}

	emitted := corpusEmittedCodes(t)
	for code := range inCatalog {
		if !emitted[code] {
			t.Errorf("码表里的 %s 没有任何 corpus 用例能发射它 —— 它的诊断文本没被钉住", code)
		}
	}
	for code := range emitted {
		if !inCatalog[code] {
			t.Errorf("corpus 发射了 %s，但 DiagCatalog 没登记 —— Python 侧会认不出它", code)
		}
	}
}

func corpusEmittedCodes(t *testing.T) map[string]bool {
	t.Helper()
	seen := map[string]bool{}
	for _, tc := range corpus {
		pal := testPalette
		if tc.palette != 0 {
			pal = tc.palette
		}
		bundle, err := plasma.Elaborate([]byte(tc.raw), plasma.DefaultDefaults())
		if err != nil {
			var de *plasma.DiagError
			if errors.As(err, &de) {
				seen[de.Diag.Code] = true
			}
			continue
		}
		r := (&plasma.Compiler{Palette: pal, EscalationApproved: tc.escalation}).
			Compile(context.Background(), bundle)
		for _, d := range r.Diagnostics {
			seen[d.Code] = true
		}
		if _, vrep, ok := verifyOne(tc); ok {
			for _, d := range vrep.Diagnostics {
				seen[d.Code] = true
			}
		}
	}
	return seen
}
