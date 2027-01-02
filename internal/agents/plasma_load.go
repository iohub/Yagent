package agents

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"yagent/internal/config"
	"yagent/internal/plasma"
	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

// This file is the P9b three-piece assembly, all around **persisted generative Agents**:
//
//  1. Load phase (§6.5): during Director construction, load store Agents into `metaHandler` + tool surface.
//     Load phase only runs stages 1–3 (`plasma.LoadLink`), not stage 4 (token counting) — §6.1 states this explicitly.
//  2. Escalation approval loop (§6.6 / ADR-4): escalated bundle's grade ceiling is provisional, first delegation
//     must get explicit approval via `UserConfirmManager`; approval written to `meta.json` **by bundle hash**.
//  3. Telemetry coordinates (ADR-6): `plasmaAgentInfo` is the sole source of "which bundle and what tier this delegate corresponds to",
//     read by `directorToolRunner.Call` convergence point when writing ledger.
//
// Three design orientations, missing any becomes a silent defect:
//   - **Accounts must be visible**: rejection/omission/over-budget each gets a log line with name (gotcha 43), not Debug;
//   - **Approval must be by hash**: recording by name would let one approval be inherited by all subsequent mutations (ADR-4 / T7);
//   - **No hot-swap at runtime**: `plasmaAgentInfo.Hash` fixed at load, one delegation uses it to the end;
//     version changes only take effect on next round Surface rebuild (new process / new Run's load).

// UserConfirmer is the narrow interface for escalation approval. `*tools.UserConfirmManager` naturally implements it;
// Narrow interface rationale same as PlasmaGenerator: Director only needs "ask once, get answer",
// doesn't know message bus, request_id, or timeout details.
type UserConfirmer interface {
	RequestConfirmation(ctx context.Context, question, options string, extra ...map[string]interface{}) (string, error)
}

// plasmaAgentInfo is coordinates and tier of a loaded Agent (key = `CustomAgent.Name`).
//
// Tools / Palette are the **currently effective** tool surface, not bundle's declared raw list: unapproved escalated tools
// already rejected in stage 2 (not in Tools); after approval, applyEscalation swaps to re-validated version.
// Trying to "directly read bundle.tools to assemble" would bypass the escalation gate — exactly the hole ADR-4 fixes.
type plasmaAgentInfo struct {
	Hash               string
	Grade              plasma.Grade
	EscalationRequired bool
	EscalationApproved bool
	// AutoDelegate is computed on the spot per `[plasma] auto_delegate_min_grade` for admission conclusion.
	// It is a **derived value** (grade + approval state), stored here so ledger and criteria read the same conclusion.
	AutoDelegate bool
	Tools        []string
	Palette      toolspec.Effect
}

// rememberPlasmaAgent registers coordinates of a loaded Agent. plan must come from validation (Link/LoadLink).
func (a *DirectorAgent) rememberPlasmaAgent(plan *plasma.LinkPlan, meta plasma.Meta) {
	if plan == nil || plan.Agent.Name == "" {
		return
	}
	minGrade := plasma.NormalizeMinGrade(config.GlobalPlasma().AutoDelegateMinGrade)
	approved := plan.EscalationApproved || meta.EscalationApproved
	info := plasmaAgentInfo{
		Hash:               plan.Hash,
		Grade:              plan.Grade,
		EscalationRequired: plan.EscalationRequired,
		EscalationApproved: approved,
		AutoDelegate:       plasma.CanAutoDelegate(plan.Grade, plan.EscalationRequired, approved, minGrade),
		Tools:              append([]string(nil), plan.Agent.Tools...),
		Palette:            plan.Profile.Palette,
	}
	a.plasmaMu.Lock()
	if a.plasmaAgents == nil {
		a.plasmaAgents = make(map[string]plasmaAgentInfo)
	}
	a.plasmaAgents[plan.Agent.Name] = info
	a.plasmaMu.Unlock()
}

// plasmaAgentInfoOf returns a copy of an Agent's coordinates. ok=false means it's not a plasma product
// (built-in Agent or legacy-registered CustomAgent) — caller must use this to skip escalation gate and bundle fields.
func (a *DirectorAgent) plasmaAgentInfoOf(name string) (plasmaAgentInfo, bool) {
	a.plasmaMu.RLock()
	defer a.plasmaMu.RUnlock()
	info, ok := a.plasmaAgents[name]
	return info, ok
}

func (a *DirectorAgent) storePlasmaAgentInfo(name string, info plasmaAgentInfo) {
	a.plasmaMu.Lock()
	defer a.plasmaMu.Unlock()
	if a.plasmaAgents == nil {
		a.plasmaAgents = make(map[string]plasmaAgentInfo)
	}
	a.plasmaAgents[name] = info
}

// loadPlasmaAgents is the sole entry point of load phase (§6.5). Called once during Director construction.
//
// Order is contract: **first** register into `metaHandler` (registry), **then** into tool surface (Surface.Add,
// done in one go by registerCustomAgent). Reverse would make "tool surface has, registry lacks" Agent
// unresolvable in `delegateTo` — a delegation that will inevitably fail.
func (a *DirectorAgent) loadPlasmaAgents(max int) (loaded int) {
	if !config.PlasmaEnabled() {
		slog.Info("plasma: load phase skipped ([plasma] enable=false or YAGENT_PLASMA=0)")
		return 0
	}
	if a.plasmaStore == nil {
		// When assembly layer omits store, do **not** fall back to config.PlasmaStoreDir(): that would let unit tests
		// load Agents from user's home (one assertion depending on dev machine's persisted state). This line is that executable hint.
		slog.Warn("plasma: load phase PlasmaStore not assembled, persisted Agents will not be loaded",
			"fix", "in internal/app pass plasma.NewStore(config.PlasmaStoreDir()) to DirectorAgentParams.PlasmaStore")
		return 0
	}
	if max <= 0 {
		max = config.GlobalPlasma().MaxLoadedAgents
	}

	start := time.Now()
	compiler := &plasma.Compiler{Palette: plasma.PlasmaPalette}
	entries, skipped, omitted := plasma.LoadAll(a.plasmaStore, compiler, max)
	names := make([]string, 0, len(entries))
	for _, item := range entries {
		if !a.registerLoadedPlasmaAgent(item) {
			continue
		}
		names = append(names, item.Plan.Agent.Name)
	}
	loaded = len(names)
	elapsed := time.Since(start)

	// One-line load phase ledger: count, budget, latency. Latency in log because §9.2 has 25ms budget —
	// without this number, "did load phase block first frame" is only a guess.
	slog.Info("plasma: load phase complete", "loaded", loaded, "skipped", len(skipped),
		"omitted", omitted, "budget", max, "load_ms", elapsed.Milliseconds(), "agents", names)
	if elapsed > plasmaLoadBudget {
		slog.Warn("plasma: load phase over budget (next phase should switch to first-round lazy load)",
			"load_ms", elapsed.Milliseconds(), "budget_ms", plasmaLoadBudget.Milliseconds())
	}
	for _, s := range skipped {
		// One line per rejection, name / hash / reason (reason includes tool name and diagnostic code, see plasma.LoadAll).
		slog.Warn("plasma: Agent rejected", "agent", s.Name, "hash", shortHash(s.Hash),
			"reason", s.Reason, "fix", "regenerate that Agent, or delete/rollback that one in store")
	}
	if omitted > 0 {
		// Omission ledger: a few Agents missing and no one says, indistinguishable from "it never existed".
		slog.Warn("plasma: load budget truncated (remaining Agents not loaded)",
			"omitted", omitted, "budget", max, "fix", "increase [plasma] max_loaded_agents, or clean up low-value old hashes")
	}
	return loaded
}

// plasmaLoadBudget is the §9.2 load latency budget. Exceeding does **not** roll back behavior, only leaves one visible ledger line —
// silent slowdown is as hard to debug as silent reduction.
const plasmaLoadBudget = 25 * time.Millisecond

// registerLoadedPlasmaAgent assembles a Loaded into a delegatable tool, and registers execution params and coordinates.
func (a *DirectorAgent) registerLoadedPlasmaAgent(item plasma.Loaded) bool {
	if item.Plan == nil {
		return false
	}
	ca := customAgentFromPlan(item.Plan)
	if !a.registerCustomAgent(ca) {
		// Same name already registered: don't overwrite (bundle immutable, tool executor also can't be silently swapped).
		slog.Warn("plasma: load phase name conflict, keeping existing registration", "agent", ca.Name, "hash", shortHash(item.Plan.Hash))
		return false
	}
	a.setExecutorConfig(ca.Name, item.Plan.Config)
	a.rememberPlasmaAgent(item.Plan, item.Meta)
	if item.Plan.EscalationRequired && !item.Plan.EscalationApproved {
		// First visible ledger of escalation gate: it was loaded, but capabilities are partial, first delegation asks user.
		slog.Info("plasma: this Agent needs escalation approval (first delegation will prompt user)",
			"agent", ca.Name, "hash", shortHash(item.Plan.Hash), "grade", string(item.Plan.Grade))
	}
	return true
}

// ensureEscalationApproved is the **sole** entry point of escalation gate: when approval needed but not yet approved, ask user on the spot.
//
// Returns nil means "can continue assembling". Returns error means this delegation must wrap up (not crash): caller passes
// error message verbatim to model, model sees "needs user approval for write/shell capability", not an anonymous failure.
func (a *DirectorAgent) ensureEscalationApproved(ctx context.Context, name string) error {
	info, ok := a.plasmaAgentInfoOf(name)
	if !ok || !info.EscalationRequired || info.EscalationApproved {
		return nil
	}

	if a.yoloMode() {
		// YOLO still bypasses prompt, but does **not** write meta.json: user approval and policy pass-through are different things,
		// writing YOLO as "user approved" would let next non-YOLO run silently pass. Ledger records escalated=true.
		slog.Warn("plasma: escalation capability passed in YOLO (no meta.json approval written)",
			"agent", name, "hash", shortHash(info.Hash))
		return a.applyEscalation(name, info, false)
	}
	if a.userConfirm == nil {
		return fmt.Errorf("Agent %s needs user approval for write/shell capability, but this run has no user confirmation channel assembled; "+
			"fix: in internal/app pass globalCtx.UserConfirmMgr to DirectorAgentParams.UserConfirm", name)
	}

	answer, err := a.userConfirm.RequestConfirmation(ctx,
		fmt.Sprintf("plasma Agent %q requests write/shell capability (bundle %s). Approval recorded by bundle hash, new version needs re-approval.",
			name, shortHash(info.Hash)),
		"yes/no",
		map[string]interface{}{
			"agent":       name,
			"bundle_hash": info.Hash,
			"tool_name":   "delegate_" + name,
			"reason":      "plasma escalation gate（ADR-4）",
		})
	if err != nil {
		return fmt.Errorf("Agent %s needs user approval for write/shell capability, confirmation channel failed: %w", name, err)
	}
	if !tools.IsAffirmativeAnswer(answer) {
		return fmt.Errorf("Agent %s needs user approval for write/shell capability (user didn't approve: %q); "+
			"approval recorded by bundle hash, re-delegate after approval", name, strings.TrimSpace(answer))
	}
	if err := a.plasmaStoreFor().ApproveEscalation(name, info.Hash); err != nil {
		// If can't write meta.json, don't pass: approval must be auditable, cross-process reproducible,
		// "make it work this time" would make same bundle unavailable again after restart.
		return fmt.Errorf("Agent %s escalation approval write failed (this time not passed): %w", name, err)
	}
	return a.applyEscalation(name, info, true)
}

// applyEscalation re-validates the same hash with **approval bit**, and swaps effective tool surface to re-validation result.
//
// Why must re-Link: unapproved escalated tools rejected in stage 2, not in `info.Tools` at all;
// just flipping bool to true would make "approved" a hollow word that doesn't affect assembly.
//
// Re-read uses `info.Hash` not index's current value: one delegation keeps load-time version ("no hot-swap at runtime").
// Version changes only take effect on next load (new process / next Run's rebuild).
func (a *DirectorAgent) applyEscalation(name string, info plasmaAgentInfo, metaRecorded bool) error {
	store := a.plasmaStoreFor()
	bundle, _, err := store.Load(name, info.Hash)
	if err != nil {
		return fmt.Errorf("Agent %s escalation re-validation read failed: %w", name, err)
	}
	approved := plasma.EscalationEffects(bundle, plasma.PlasmaPalette)
	compiler := &plasma.Compiler{Palette: plasma.PlasmaPalette, EscalationApproved: approved}
	plan, err := compiler.LoadLink(bundle, info.Hash)
	if err != nil {
		return fmt.Errorf("Agent %s escalation re-validation failed (tool may have been renamed/deleted in registry): %w", name, err)
	}

	info.EscalationApproved = true
	info.Tools = append([]string(nil), plan.Agent.Tools...)
	info.Palette = plan.Profile.Palette
	info.Grade = plan.Grade // approval doesn't change grade: verified still needs 5b behavioral fixture evidence
	info.AutoDelegate = plasma.CanAutoDelegate(plan.Grade, info.EscalationRequired, true,
		plasma.NormalizeMinGrade(config.GlobalPlasma().AutoDelegateMinGrade))
	a.storePlasmaAgentInfo(name, info)

	slog.Warn("plasma: escalation passed", "agent", name, "hash", shortHash(info.Hash),
		"escalation_bits", approved.Names(), "tools", info.Tools,
		"meta_recorded", metaRecorded, "grade", string(info.Grade), "auto_delegate", info.AutoDelegate)
	return nil
}

// yoloMode reads YOLO criteria. env may be nil (CLI/test partial paths), nil always treated as "non-YOLO":
// Treating "not assembled" as "all pass" is the most dangerous default.
func (a *DirectorAgent) yoloMode() bool {
	return a.env != nil && a.env.FullYoloMode()
}

// shortHash truncates 64-char hash to first 12 chars, for logs and user prompts (full goes to telemetry).
func shortHash(h string) string {
	h = strings.TrimSpace(h)
	if len(h) <= 12 {
		return h
	}
	return h[:12]
}

// clipCatalogLine truncates a catalog description line by rune. limit<=0 = no truncate (explicit 0 of `[plasma]
// catalog_line_chars` means this, strictly distinct from "not written" defaulting to 120).
// Returns (text, whether actually truncated): omission ledger wants "how many lines truncated", not "how many times truncated".
func clipCatalogLine(s string, limit int) (string, bool) {
	s = strings.TrimSpace(s)
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s, false
	}
	runes := []rune(s)
	return string(runes[:limit]) + "…", true
}
