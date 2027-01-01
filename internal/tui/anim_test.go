package tui

import (
	"math"
	"testing"
	"time"
)

func TestAnimTimeBasedUniformSpeed(t *testing.T) {
	a := NewAnim(10)
	base := time.Unix(1700000000, 0)

	a.tickAt(base)
	p0 := a.pct

	a.tickAt(base.Add(100 * time.Millisecond))
	p1 := a.pct

	a.tickAt(base.Add(200 * time.Millisecond))
	p2 := a.pct

	d1 := p1 - p0
	d2 := p2 - p1
	if math.Abs(d1-d2) > 1e-9 {
		t.Fatalf("推进量不匀速: 第一段 %.12f, 第二段 %.12f", d1, d2)
	}

	want := float64(100*time.Millisecond) / float64(animCycleDuration)
	if math.Abs(d1-want) > 1e-9 {
		t.Fatalf("推进量与真实时间不成比例: got %.12f, want %.12f", d1, want)
	}

	before := a.pct
	for i := 0; i < 50; i++ {
		a.tickAt(base.Add(200 * time.Millisecond))
	}
	if math.Abs(a.pct-before) > 1e-12 {
		t.Fatalf("同一时间点重复调用导致额外推进: before %.12f, after %.12f", before, a.pct)
	}
}

func TestAnimWrapContinuous(t *testing.T) {
	a := NewAnim(10)
	base := time.Unix(1700000000, 0)
	a.pct = 0.95
	a.lastTick = base

	a.tickAt(base.Add(animCycleDuration / 10))
	if math.Abs(a.pct-0.05) > 1e-9 {
		t.Fatalf("回绕不正确: got %.9f, want 0.05", a.pct)
	}
}

func TestAnimClampLongGap(t *testing.T) {
	a := NewAnim(10)
	base := time.Unix(1700000000, 0)
	a.tickAt(base)
	before := a.pct

	a.tickAt(base.Add(10 * time.Minute))
	if a.pct < 0 || a.pct >= 1.0 {
		t.Fatalf("pct 越界: %.12f", a.pct)
	}
	if math.Abs(a.pct-before) > 1e-9 {
		t.Fatalf("长时间间隔未被截断为一整圈: before %.12f, after %.12f", before, a.pct)
	}
}

func TestEnsureTickIdempotent(t *testing.T) {
	m := &model{}

	if m.tickStarted {
		t.Fatal("新 model 的 tickStarted 应为 false")
	}

	cmd := m.ensureTick()
	if cmd == nil {
		t.Fatal("tickStarted=false 时 ensureTick 应返回非 nil cmd")
	}
	if !m.tickStarted {
		t.Fatal("ensureTick 应把 tickStarted 置为 true")
	}

	if again := m.ensureTick(); again != nil {
		t.Fatal("tickStarted=true 时 ensureTick 应返回 nil（链已在跑）")
	}

	m.stopTick()
	if m.tickStarted {
		t.Fatal("stopTick 应把 tickStarted 置为 false")
	}
	if cmd := m.ensureTick(); cmd == nil {
		t.Fatal("stopTick 之后 ensureTick 应能重新补链")
	}
}
