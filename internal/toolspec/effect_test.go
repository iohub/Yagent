package toolspec

import (
	"testing"
)

func TestEffectBitsAreDistinctPowersOfTwo(t *testing.T) {
	all := append([]Effect(nil),
		EffectFSRead, EffectSearchRegex, EffectCodeSemantic, EffectCodeGraph, EffectContext, EffectToolLoad,
		EffectCogReflect, EffectCogSubLLM, EffectCogDeep, EffectCogDesign,
		EffectFSWrite, EffectShell, EffectBrowserObserve, EffectBrowserAct, EffectBrowserEval,
		EffectBrowserArtifact, EffectCheckpoint,
		EffectFlow, EffectDelegate,
		EffectExternalRead, EffectExternalWrite, EffectSkill, EffectPtc,
	)

	seen := map[Effect]string{}
	for _, e := range all {
		if e == 0 {
			t.Fatal("an Effect constant is zero")
		}
		if e&(e-1) != 0 {
			t.Fatalf("Effect %d is not a single bit — bit arithmetic is wrong", e)
		}
		if prev, dup := seen[e]; dup {
			t.Fatalf("duplicate bit value %d shared by two Effects (%s)", e, prev)
		}
		names := e.Names()
		if len(names) == 0 {
			t.Errorf("Effect %d 在 effectNames 里没有名字：新增常量请同步Names()表与本测试清单", e)
			continue
		}
		seen[e] = names[0]
	}
	if len(seen) != len(all) {
		t.Errorf("got %d distinct bits, want %d", len(seen), len(all))
	}

	if len(effectNames) != len(all) {
		t.Errorf("effectNames 有 %d 项，测试清单有 %d 项 —— 新增/删除 Effect 常量请同步两处",
			len(effectNames), len(all))
	}
	listed := make(map[Effect]bool, len(all))
	for _, e := range all {
		listed[e] = true
	}
	for _, c := range effectNames {
		if !listed[c.bit] {
			t.Errorf("effectNames 里的 %s (bit %d) 不在测试清单中", c.name, c.bit)
		}
	}
	for _, e := range all {
		found := false
		for _, c := range effectNames {
			if c.bit == e {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("清单里的 Effect %d 在 effectNames 没有对应名字 —— Names() 会把它读成空", e)
		}
	}

	for _, name := range Names() {
		spec, ok := Get(name)
		if !ok {
			continue
		}
		if spec.Effect == 0 {
			continue

		}
		if len(spec.Effect.Names()) != bitCount(spec.Effect) {
			t.Errorf("%s: Effect %d 有 %d 个置位但只有 %d 个名字",
				name, spec.Effect, bitCount(spec.Effect), len(spec.Effect.Names()))
		}
	}
}

func bitCount(e Effect) int {
	n := 0
	for e != 0 {
		e &= e - 1
		n++
	}
	return n
}

func TestEffectNamesRoundTrip(t *testing.T) {
	got := (EffectFSRead | EffectShell).Names()
	if len(got) != 2 || got[0] != "fs_read" || got[1] != "shell" {
		t.Errorf("Names() = %v, want [fs_read shell]", got)
	}
	if !(EffectFSRead | EffectShell).Has(EffectShell) {
		t.Error("Has(EffectShell) = false, want true")
	}
	if (EffectFSRead | EffectShell).Has(EffectFlow) {
		t.Error("Has(EffectFlow) = true, want false")
	}
}

func TestTruncTierZeroValueMatchesLegacyDefault(t *testing.T) {
	if got := TruncNormal.ToPriority(); got != 1 {
		t.Errorf("TruncNormal → %d, want 1", got)
	}
	if got := TruncFirst.ToPriority(); got != 0 {
		t.Errorf("TruncFirst → %d, want 0", got)
	}
	if got := TruncProtected.ToPriority(); got != -1 {
		t.Errorf("TruncProtected → %d, want -1", got)
	}
}

func TestFrequencyStringRoundTrip(t *testing.T) {
	for _, want := range []Frequency{Hot, Warm, Cold} {
		got, ok := FrequencyFromString(want.String())
		if !ok || got != want {
			t.Errorf("FrequencyFromString(%q) = (%v,%v), want (%v,true)", want, got, ok, want)
		}
	}
	if _, ok := FrequencyFromString("bogus"); ok {
		t.Error("unknown tier accepted")
	}
}
