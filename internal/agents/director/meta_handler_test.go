//

package director

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
)

func makeCustomAgent(name, prompt string) *CustomAgent {
	return &CustomAgent{
		Name:         name,
		DisplayName:  name + " display",
		SystemPrompt: prompt,
		ToolsUsed:    []string{"read_file"},
		Description:  "test custom agent " + name,
	}
}

// ─── Register Tests ──────────────────────────────────────────────────────

func TestMetaAgentHandlerRegister(t *testing.T) {
	h := NewMetaAgentHandler()
	ca := makeCustomAgent("security_auditor", "You are a security auditor.")

	if err := h.Register(ca); err != nil {
		t.Fatalf("unexpected error on first register: %v", err)
	}
	if got := h.Len(); got != 1 {
		t.Fatalf("Len() = %d, want 1", got)
	}

	dup := makeCustomAgent("security_auditor", "DIFFERENT prompt")
	err := h.Register(dup)
	if err == nil {
		t.Fatal("expected error on duplicate register")
	}
	if !errors.Is(err, ErrAlreadyRegistered) {
		t.Errorf("error should wrap ErrAlreadyRegistered, got %v", err)
	}
	if want := "custom agent already registered: delegate_security_auditor"; err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}

	got, ok := h.Get("delegate_security_auditor")
	if !ok || got != ca {
		t.Errorf("duplicate register should keep the original entry, got %+v (ok=%v)", got, ok)
	}
	if got != nil && got.SystemPrompt != "You are a security auditor." {
		t.Errorf("original SystemPrompt was overwritten, got %q", got.SystemPrompt)
	}
	if h.Len() != 1 {
		t.Errorf("Len() after duplicate register = %d, want 1", h.Len())
	}
}

// ─── Get Tests ───────────────────────────────────────────────────────────

func TestMetaAgentHandlerGet(t *testing.T) {
	h := NewMetaAgentHandler()

	if got, ok := h.Get("delegate_missing"); ok || got != nil {
		t.Errorf("Get on empty registry = (%+v, %v), want (nil, false)", got, ok)
	}

	ca := makeCustomAgent("data_export", "You are a data exporter.")
	if err := h.Register(ca); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	got, ok := h.Get("delegate_data_export")
	if !ok {
		t.Fatal("Get should hit the registered agent")
	}
	if got != ca {
		t.Errorf("Get should return the same pointer, got %+v", got)
	}
	if got.SystemPrompt != "You are a data exporter." {
		t.Errorf("SystemPrompt = %q, want %q", got.SystemPrompt, "You are a data exporter.")
	}

	if got, ok := h.Get("delegate_nothing"); ok || got != nil {
		t.Errorf("Get miss on non-empty registry = (%+v, %v), want (nil, false)", got, ok)
	}
}

// ─── List / Names Tests ──────────────────────────────────────────────────

func TestMetaAgentHandlerListIsSorted(t *testing.T) {
	h := NewMetaAgentHandler()
	agents := []*CustomAgent{
		makeCustomAgent("beta", "B"),
		makeCustomAgent("alpha", "A"),
		makeCustomAgent("gamma", "G"),
	}
	for _, ca := range agents {
		if err := h.Register(ca); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	wantNames := []string{"delegate_alpha", "delegate_beta", "delegate_gamma"}
	gotNames := h.Names()
	if len(gotNames) != len(wantNames) {
		t.Fatalf("Names() = %v, want %v", gotNames, wantNames)
	}
	for i := range wantNames {
		if gotNames[i] != wantNames[i] {
			t.Errorf("Names()[%d] = %q, want %q (lexicographic order)", i, gotNames[i], wantNames[i])
		}
	}

	gotList := h.List()
	if len(gotList) != 3 {
		t.Fatalf("List() length = %d, want 3", len(gotList))
	}
	for i, want := range []*CustomAgent{agents[1], agents[0], agents[2]} {
		if gotList[i] != want {
			t.Errorf("List()[%d] = %q, want %q (lexicographic order)", i, gotList[i].Name, want.Name)
		}
	}

	gotNames[0] = "MUTATED"
	gotList[0] = nil
	if h.Names()[0] != "delegate_alpha" {
		t.Error("Names() should return a copy; internal state was mutated")
	}
	if h.List()[0] != agents[1] {
		t.Error("List() should return a copy; internal state was mutated")
	}
}

func TestMetaAgentHandlerEmptyRegistry(t *testing.T) {
	h := NewMetaAgentHandler()
	if got := h.Len(); got != 0 {
		t.Errorf("Len() = %d, want 0", got)
	}
	if l := h.List(); len(l) != 0 {
		t.Errorf("List() on empty registry = %v, want empty", l)
	}
	if n := h.Names(); len(n) != 0 {
		t.Errorf("Names() on empty registry = %v, want empty", n)
	}
}

// ─── Concurrency Tests ───────────────────────────────────────────────────

func TestMetaAgentHandlerConcurrent(t *testing.T) {
	h := NewMetaAgentHandler()
	const workers = 50

	var wg sync.WaitGroup
	var success atomic.Int64
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("agent_%02d", i)
			if err := h.Register(makeCustomAgent(name, "prompt "+name)); err != nil {
				t.Errorf("unexpected error registering %q: %v", name, err)
				return
			}
			success.Add(1)
			if got, ok := h.Get("delegate_" + name); !ok || got == nil {
				t.Errorf("Get(%q) after own register should hit", "delegate_"+name)
			}
			_ = h.Len()
			_ = h.Names()
			_ = h.List()
		}(i)
	}
	wg.Wait()

	if got := success.Load(); got != workers {
		t.Errorf("successful registers = %d, want %d", got, workers)
	}
	if got := h.Len(); got != workers {
		t.Errorf("Len() = %d, want %d", got, workers)
	}
	names := append([]string(nil), h.Names()...)
	sort.Strings(names)
	if len(names) != workers {
		t.Fatalf("len(Names()) = %d, want %d", len(names), workers)
	}
	for i, n := range names {
		if want := fmt.Sprintf("delegate_agent_%02d", i); n != want {
			t.Errorf("sorted Names()[%d] = %q, want %q", i, n, want)
		}
	}

	h2 := NewMetaAgentHandler()
	var wg2 sync.WaitGroup
	var dupOK, dupErr atomic.Int64
	for i := 0; i < 20; i++ {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			if err := h2.Register(makeCustomAgent("same", "same prompt")); err != nil {
				if errors.Is(err, ErrAlreadyRegistered) {
					dupErr.Add(1)
				} else {
					t.Errorf("unexpected error type: %v", err)
				}
				return
			}
			dupOK.Add(1)
		}()
	}
	wg2.Wait()
	if got := dupOK.Load(); got != 1 {
		t.Errorf("same-key concurrent register: ok = %d, want 1", got)
	}
	if got := dupErr.Load(); got != 19 {
		t.Errorf("same-key concurrent register: err = %d, want 19", got)
	}
	if got, ok := h2.Get("delegate_same"); !ok || got == nil {
		t.Error("winner entry should remain registered")
	}
}
