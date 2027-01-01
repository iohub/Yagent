package blueprint

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// This file holds the five checks of §7.5 and the on-disk discipline of §8 (archive, CAS, bookkeeping).
// The pure merge algorithm lives in merge.go — the split is not cosmetic: I20 (idempotence / order-independence /
// replay safety) can only hold for the function that touches no filesystem.

// Reject-reason vocabulary. I18 requires "not updated" and "update failed" to be distinguishable in the
// ledger, so each reason is a ledger entry a human can read, not an error string.
type RejectReason string

const (
	RejectSection      RejectReason = "unknown-section"       // section is not in the enumeration
	RejectEmptyClaim   RejectReason = "empty-claim"           // claim is empty
	RejectModuleField  RejectReason = "missing-module-field"  // the Modules section is missing module or field
	RejectUnknownMod   RejectReason = "unknown-module"        // module is not in this derivation set (the model may not create modules)
	RejectNoEvidence   RejectReason = "outside-evidence-set"  // module is outside the files this run actually opened
	RejectPathForeign  RejectReason = "path-not-in-module"    // a path in the prose does not belong to this section (I14)
	RejectTooLong      RejectReason = "over-length"           // claim/where over the limit (drop the whole field, never half a sentence)
	RejectIDConflict   RejectReason = "id-conflict"           // a short ID collides with different content
	RejectNoReadAtAll  RejectReason = "no-evidence-in-run"    // no evidence at all in the whole run
	RejectUnknownField RejectReason = "unknown-field"         // field is not one of the three module fields
	RejectRevision     RejectReason = "revision-write-failed" // archiving failed (does not block this commit)
	RejectOverflow     RejectReason = "over-submission-limit" // one submission exceeds maxItems, or supersedes exceeds its cap
)

// Rejection is one rejection ledger entry (with provenance, so slog and rollout event_msg share one copy).
type Rejection struct {
	Reason RejectReason
	Detail string
	Module string
}

func (r Rejection) String() string {
	if r.Module == "" {
		return fmt.Sprintf("%s: %s", r.Reason, r.Detail)
	}
	return fmt.Sprintf("%s: %s (module %s)", r.Reason, r.Detail, r.Module)
}

// FoldItem is one submitted prose item (schema in §7.2 agent_exit.blueprint[]).
type FoldItem struct {
	Section    string
	Module     string
	Field      string
	Claim      string
	Where      string
	Supersedes []string
}

// FoldRequest is the input of one fold.
//
// The three Git values are passed in by the caller (gitinfo forks a subprocess, and a leaf package does not touch it);
// Evidence is "the set of modules owning files this run actually opened" (§7.5 item 2),
// computed by the agents side with Snapshot.EvidenceModules — the validation still uses the derivation set itself.
type FoldRequest struct {
	Items    []FoldItem
	Src      string // {agent}@{first 8 chars of the session}
	Now      time.Time
	Evidence map[string]bool // set of modules owning files this run actually opened (§7.5 item 2)

	// ProjectID/ProjectPath are passed in by the assembly layer: the front-matter needs its own identity when the first
	// document lands, and the single source of projectID is projectid.Compute(projectPath) (I12: same as the rollout).
	ProjectID   string
	ProjectPath string

	GitSHA    string
	GitBranch string
	GitOrigin string
}

// FoldResult is the ledger of this fold. The caller must emit it or write it into the rollout (I18).
type FoldResult struct {
	Added      int
	Updated    int
	Deduped    int
	Supersede  int
	Stale      int // number of items whose anchor was already stale when written (§7.5 item 5: not rejected, marked stale)
	Unanchored int // number of items with an empty where
	Evicted    int // number of items evicted by the per-section quota
	Rejected   []Rejection
	// DroppedSupersedes counts supersedes naming a non-existent old ID: neither an error nor a pretend success (§7.4 item 3).
	DroppedSupersedes int
	Modules           []string // sections actually written by this call (their fingerprints must be refreshed)
	// NoOp marks "the body did not change byte for byte": Commit then writes no file and does not advance Folds.
	// "not updated" and "update failed" must be distinguishable (I18), and replay safety (I20) relies on it too.
	NoOp bool
}

// Merge is pure: given the old document + derivation snapshot + request, it returns the new document and the ledger.
//
// Idempotence (folding the same batch twice changes no byte) and order-independence (shuffled input gives the same
// bytes) are the two assertions of I20, and the premise for replaying under multi-process CAS.
// Implementation rule: it touches no filesystem (except anchor re-checking, which is the Checker's job, injected by the caller).
func Merge(doc *Doc, snap *Snapshot, req FoldRequest, anchors *AnchorChecker) (*Doc, FoldResult) {
	base := req.Now.UTC().Format(time.RFC3339)
	if doc == nil {
		doc = EmptyDoc("", "")
	}
	res := FoldResult{}
	if snap == nil {
		return doc, res
	}

	derived := snap.DerivedModuleSet()
	blocks, _ := doc.Sections()
	state := newMergeState(blocks, snap, anchors)

	for i, raw := range req.Items {
		if i >= MaxSubmitItems {
			// if the schema says maxItems=8, someone must enforce it: if extras neither land nor error,
			// the model will only submit more next time (§11 pitfall 25: writing it down is not enforcing it).
			res.Rejected = append(res.Rejected, Rejection{
				Reason: RejectOverflow, Module: raw.Module,
				Detail: fmt.Sprintf("一次提交最多 %d 条，第 %d 条起被丢弃", MaxSubmitItems, MaxSubmitItems+1),
			})
			break
		}
		if len(raw.Supersedes) > MaxSupersedes {
			res.Rejected = append(res.Rejected, Rejection{
				Reason: RejectOverflow, Module: raw.Module,
				Detail: fmt.Sprintf("supersedes 最多 %d 个，本次给了 %d 个（多余的不生效）", MaxSupersedes, len(raw.Supersedes)),
			})
			raw.Supersedes = raw.Supersedes[:MaxSupersedes]
		}
		item, reason, detail := validate(raw, derived, req.Evidence, state)
		if reason != "" {
			res.Rejected = append(res.Rejected, Rejection{Reason: reason, Detail: detail, Module: raw.Module})
			continue
		}
		if anchors != nil && item.where != "" {
			verdict := anchors.Check(item.where)
			switch verdict.State {
			case StateStale:
				res.Stale++
			case StateUnanchored:
				res.Unanchored++
			}
			// A stale anchor is not rejected (§7.5 item 5): writing it and marking it stale immediately
			// carries more information than rejecting — rejection would make "the last correct statement" disappear.
			if verdict.State != StateOK {
				item.state = verdict.State
			}
		} else if item.where == "" {
			item.state = StateUnanchored
			res.Unanchored++
		}
		state.apply(item, req.Src, base, &res)
	}

	out := *doc
	body := state.render(&res)
	if body == strings.TrimSpace(doc.Body) {
		// The body is byte-identical (same batch replayed, or dedupe never even moved seen) → this is not a fold.
		// Folds/Sources record how many times something was written: letting an empty replay advance them makes
		// "did this round update anything" unanswerable in the ledger (I18), and I20's "folding twice changes no byte" goes red.
		res.NoOp = true
		return doc, res
	}
	out.Body = body
	out.Front.Folds = doc.Front.Folds + 1
	out.Front.UpdatedAt = base
	out.Front.Sources = mergeSources(doc.Front.Sources, req.Src, res.Added+res.Updated)
	if out.Front.ProjectID == "" {
		out.Front.ProjectID = req.ProjectID
	}
	if out.Front.ProjectPath == "" {
		out.Front.ProjectPath = req.ProjectPath
	}
	// Quota eviction is a cumulative ledger: once an atom is pushed out of a section it is gone from the body, and
	// the only place that can still say "this did not fit" is the front-matter (§7.4 item 6).
	if res.Evicted > 0 {
		out.Front.Evicted = doc.Front.Evicted + res.Evicted
	}
	if req.GitSHA != "" {
		out.Front.GitSHA, out.Front.GitBranch, out.Front.GitOrigin = req.GitSHA, req.GitBranch, req.GitOrigin
	}
	// The fingerprints of sections written this call are refreshed: that is the only baseline for "which shape was this prose about" (§5.2(a)).
	if len(res.Modules) > 0 {
		fp := map[string]string{}
		for k, v := range doc.Front.ModuleFingerprints {
			fp[k] = v
		}
		for _, m := range res.Modules {
			if leaf, ok := snap.moduleByDir(m); ok {
				fp[m] = leaf.Fingerprint
			}
		}
		out.Front.ModuleFingerprints = fp
	}
	sort.Strings(res.Modules)
	return &out, res
}

// mergeItem is the internal form after validation passed.
type mergeItem struct {
	section    Section
	module     string
	field      string
	claim      string
	where      string
	state      string
	supersedes []string
}

// validate runs the first four checks of §7.5 (the fifth, the anchor, is in Merge because it does not reject).
func validate(raw FoldItem, derived, evidence map[string]bool, st *mergeState) (mergeItem, RejectReason, string) {
	section, ok := NormaliseSection(raw.Section)
	if !ok {
		return mergeItem{}, RejectSection, fmt.Sprintf("section %q 不在枚举里", raw.Section)
	}
	claim := strings.TrimSpace(raw.Claim)
	if claim == "" {
		return mergeItem{}, RejectEmptyClaim, "claim 为空"
	}
	if len([]rune(claim)) > MaxClaimRunes {
		return mergeItem{}, RejectTooLong, fmt.Sprintf("claim %d rune 超过 %d（丢弃整字段，不截半句）", len([]rune(claim)), MaxClaimRunes)
	}
	where := strings.TrimSpace(raw.Where)
	if len([]rune(where)) > MaxWhereRunes {
		return mergeItem{}, RejectTooLong, fmt.Sprintf("where %q 超过 %d rune", where, MaxWhereRunes)
	}

	item := mergeItem{section: section, module: raw.Module, field: raw.Field, claim: claim, where: where, supersedes: raw.Supersedes}

	if section == SecModules {
		if item.module == "" || item.field == "" {
			return mergeItem{}, RejectModuleField, "Modules 段必须同时给 module 与 field"
		}
		if !IsModuleField(item.field) {
			return mergeItem{}, RejectUnknownField, fmt.Sprintf("field %q 不在 purpose/data_flow/add_here 里", item.field)
		}
	} else {
		// Repository-level sections have no module/field: drop them when present, so they do not become a second key space.
		item.module, item.field = "", ""
	}

	if item.module != "" {
		if !derived[item.module] {
			// The boundary is the scanner's decision — the model may not create modules (§7.5 item 1).
			return mergeItem{}, RejectUnknownMod, fmt.Sprintf("module %q 不在本次派生的模块集合里", item.module)
		}
		if evidence != nil && !evidence[item.module] {
			return mergeItem{}, RejectNoEvidence, fmt.Sprintf("本次 run 没有打开过 %q 里的文件", item.module)
		}
		// I14: path-like tokens in the prose must belong to this section. os.Stat only proves "it exists";
		// membership proves "it belongs to this module" — the latter is what actually gets it wrong.
		// Undecidable (same name in several places, not found in the repo) is not a violation: rejecting would drop a correct claim too.
		if bad, yes := foreignPath(claim, item.module, st.snap, st.fs); yes {
			return mergeItem{}, RejectPathForeign, fmt.Sprintf("路径 %q 不属于 %s", bad, item.module)
		}
	} else if evidence != nil && len(evidence) == 0 {
		return mergeItem{}, RejectNoReadAtAll, "本次 run 一条文件证据都没有"
	}
	return item, "", ""
}

// MaxClaimRunes / MaxWhereRunes are the constants of §7.5 item 4 (over the limit drops the whole field).
const (
	MaxClaimRunes = 400
	MaxWhereRunes = 120
	// MaxAtomsPerSection is the per-section quota of §7.4 item 6.
	MaxAtomsPerSection = 40
	// MaxSubmitItems / MaxSupersedes are the two schema upper bounds (§7.2).
	// **If the schema says it, someone must enforce it**: otherwise the model thinks it can submit 40 items
	// while the extras neither error nor land (§11 pitfall 25: writing it down is not enforcing it).
	MaxSubmitItems = 8
	MaxSupersedes  = 4
)

// LoadForFold reads the raw document bytes plus the parsed result (the fold CAS needs the same bytes for comparison).
func LoadForFold(root string) (*Doc, []byte, error) {
	raw, err := os.ReadFile(DocPath(root))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	doc, err := Parse(raw)
	if err != nil {
		return nil, raw, err
	}
	return doc, raw, nil
}
