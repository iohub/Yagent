package blueprint

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
)

// This file implements the merge and supersede rules of §7.4: **deterministic pure functions, zero LLM, zero filesystem**.
//
// Three rules jointly determine the exact semantics of "generate or update", and also determine whether I20 holds:
//   - Short IDs are derived from **content** (section + field + claim): the same batch of atoms folded twice produces identical bytes,
//     unordered input produces the same body — multi-process CAS dares to replay because of these two properties.
//   - Within a section, sorted by (where, claim) lexicographically: if order is not reproducible, every fold produces a whole diff,
//     human review and provider prefix cache both break (§6.2 billing depends on this).
//   - Same module+field new value **only overwrites if non-empty**: empty fields must not erase the previous content.

// mergeState is the working copy during fold (original doc unchanged).
type mergeState struct {
	snap     *Snapshot
	sections map[Section][]Atom
	// owners records id → content key that generated it. Short ID collision with different content must fail (§7.4 rule 1 last item).
	owners map[string]string
	// claims records normalized claim existence (dedupe criterion).
	claims map[string]bool
	order  []Section
	// fs is the I14 existence/ownership evidence source (may be nil = fall back to pure derived evidence).
	fs *AnchorChecker
}

func newMergeState(blocks []SectionBlock, snap *Snapshot, fs *AnchorChecker) *mergeState {
	st := &mergeState{
		snap:     snap,
		sections: map[Section][]Atom{},
		owners:   map[string]string{},
		claims:   map[string]bool{},
		order:    []Section{SecArchitecture, SecFlows, SecConventions, SecDependencies, SecGotchas},
		fs:       fs,
	}
	for _, b := range blocks {
		if b.Heading == "" {
			continue
		}
		heading := Section(b.Heading)
		if _, seen := st.sections[heading]; !seen {
			st.order = append(st.order, heading)
		}
		for _, a := range b.Atoms {
			st.sections[heading] = append(st.sections[heading], a)
			st.track(heading, a)
		}
	}
	return st
}

func (st *mergeState) track(heading Section, a Atom) {
	if a.ID != "" {
		st.owners[a.ID] = contentKey(heading, a.Field, a.Text)
	}
	if n := normalizeClaim(a.Text); n != "" {
		st.claims[n] = true
	}
}

// apply puts a validated atom into the working copy, recording full accounting.
func (st *mergeState) apply(item mergeItem, src, seen string, res *FoldResult) {
	heading := item.section
	if item.module != "" {
		heading = ModuleHeading(item.module)
	}

	// Handle supersedes first. Citing a non-existent old ID: don't error, don't pretend success (§7.4 rule 3) —
	// log it and write the new entry anyway. Models citing wrong IDs is normal;
	// swallowing a correct observation costs more than keeping a noise entry.
	for _, id := range item.supersedes {
		if st.removeByID(id) {
			res.Supersede++
			continue
		}
		res.DroppedSupersedes++
		res.Rejected = append(res.Rejected, Rejection{
			Reason: RejectIDConflict, Detail: "supersedes 指认了不存在的短 ID: " + id, Module: item.module,
		})
	}

	// dedupe (§7.4 rule 2): normalized claim matches → only update existing entry's seen/src/state, claim text unchanged.
	if n := normalizeClaim(item.claim); n != "" && st.claims[n] {
		if heading, idx, ok := st.findByClaim(n); ok {
			a := st.sections[heading][idx]
			a.Seen, a.Src = seen, src
			a.State = pickState(item.state)
			st.sections[heading][idx] = a
			st.noteModule(res, item.module)
			res.Deduped++
			return
		}
	}

	newAtom := Atom{
		ID:    shortID(contentKey(heading, item.field, item.claim)),
		Text:  item.claim,
		Field: item.field,
		Where: item.where,
		Src:   src,
		Seen:  seen,
		State: pickState(item.state),
		Extra: map[string]string{},
	}
	if owner, taken := st.owners[newAtom.ID]; taken && owner != contentKey(heading, item.field, item.claim) {
		res.Rejected = append(res.Rejected, Rejection{
			Reason: RejectIDConflict,
			Detail: "短 ID " + newAtom.ID + " 已被另一条内容占用",
			Module: item.module,
		})
		return
	}

	// Modules section: same module+field has only one slot (§7.4 rule 4, new value only overwrites if non-empty).
	if item.module != "" && item.field != "" {
		if idx := st.fieldSlot(heading, item.field); idx >= 0 {
			atoms := st.sections[heading]
			// When overwriting, **reuse the slot ID**: readers of this document use the same ID to identify the same slot.
			delete(st.owners, atoms[idx].ID)
			if n := normalizeClaim(atoms[idx].Text); n != "" {
				delete(st.claims, n)
			}
			newAtom.ID = atoms[idx].ID
			st.sections[heading][idx] = newAtom
			st.track(heading, newAtom)
			st.noteModule(res, item.module)
			res.Updated++
			return
		}
	}

	if _, exists := st.sections[heading]; !exists {
		st.order = append(st.order, heading)
	}
	st.sections[heading] = append(st.sections[heading], newAtom)
	st.track(heading, newAtom)
	st.noteModule(res, item.module)
	res.Added++
}

func (st *mergeState) noteModule(res *FoldResult, module string) {
	if module == "" || containsModule(res.Modules, module) {
		return
	}
	res.Modules = append(res.Modules, module)
}

// findByClaim finds existing entry with same normalized claim.
func (st *mergeState) findByClaim(norm string) (Section, int, bool) {
	for _, heading := range st.order {
		for i, a := range st.sections[heading] {
			if normalizeClaim(a.Text) == norm {
				return heading, i, true
			}
		}
	}
	return "", 0, false
}

func (st *mergeState) fieldSlot(heading Section, field string) int {
	for i, a := range st.sections[heading] {
		if a.Field == field {
			return i
		}
	}
	return -1
}

func (st *mergeState) removeByID(id string) bool {
	if id == "" {
		return false
	}
	for _, heading := range st.order {
		atoms := st.sections[heading]
		for i, a := range atoms {
			if a.ID != id {
				continue
			}
			st.sections[heading] = append(atoms[:i:i], atoms[i+1:]...)
			delete(st.owners, id)
			if n := normalizeClaim(a.Text); n != "" {
				delete(st.claims, n)
			}
			return true
		}
	}
	return false
}

// render produces the body: fixed section order + module path lexicographic order, stable (where, claim) sort within section,
// over-quota evicts by "keep ok first, evict oldest seen first" (§7.4 rules 5, 6).
func (st *mergeState) render(res *FoldResult) string {
	// Section order: five repo-level sections fixed at front (they are the index, schema, verification keys shared by three parties),
	// then all Modules/<path> sections sorted by module path.
	var moduleHeadings []Section
	for _, h := range st.order {
		if !strings.HasPrefix(string(h), SecModules) {
			continue
		}
		moduleHeadings = append(moduleHeadings, h)
	}
	sort.Slice(moduleHeadings, func(i, j int) bool { return moduleHeadings[i] < moduleHeadings[j] })

	ordered := make([]Section, 0, len(st.order))
	for _, name := range AssertedSections {
		if name == SecModules {
			continue
		}
		ordered = append(ordered, name)
	}
	ordered = append(ordered, moduleHeadings...)

	var b strings.Builder
	for _, heading := range ordered {
		atoms := st.sections[heading]
		kept := applySectionQuota(atoms, &res.Evicted)
		if len(kept) == 0 && !st.mustRender(heading) {
			continue
		}
		sortAtomsStable(kept)
		b.WriteString("## " + string(heading) + "\n")
		for _, a := range kept {
			b.WriteString(a.Line())
			b.WriteByte('\n')
		}
	}
	return strings.TrimSpace(b.String())
}

// mustRender decides "whether an empty section stays in the document".
// Five repo-level sections keep their headers (§3.2 example does this, so readers know which slots are empty),
// Modules sections with no atoms are omitted entirely.
func (st *mergeState) mustRender(heading Section) bool {
	for _, name := range AssertedSections {
		if name == heading {
			return true
		}
	}
	return false
}

// applySectionQuota implements §7.4 rule 6: over quota keeps ok first, then evicts oldest seen first.
func applySectionQuota(atoms []Atom, evicted *int) []Atom {
	if len(atoms) <= MaxAtomsPerSection {
		return atoms
	}
	ranked := make([]int, len(atoms))
	for i := range atoms {
		ranked[i] = i
	}
	// Sort key is "**most deserving to keep comes first**", tail len-quota entries evicted (§7.4 rule 6).
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := atoms[ranked[i]], atoms[ranked[j]]
		ra, rb := stateRank(a.State), stateRank(b.State)
		if ra != rb {
			return ra > rb // Prefer ok (unanchored is one tier weaker than stale: no provenance given)
		}
		if a.Seen != b.Seen {
			return a.Seen > b.Seen // Newer stays, older evicts first
		}
		return a.ID < b.ID
	})
	drop := map[int]bool{}
	for _, i := range ranked[MaxAtomsPerSection:] {
		drop[i] = true
	}
	kept := make([]Atom, 0, MaxAtomsPerSection)
	for i, a := range atoms {
		if !drop[i] {
			kept = append(kept, a)
		}
	}
	*evicted += len(atoms) - len(kept)
	return kept
}

func stateRank(s string) int {
	switch s {
	case StateStale:
		return 0
	case StateUnanchored:
		return 1
	default:
		return 2
	}
}

// sortAtomsStable pins section-internal order to (where, claim) lexicographic — reproducible order
// is the prerequisite for "each fold only touches that one line".
func sortAtomsStable(atoms []Atom) {
	sort.SliceStable(atoms, func(i, j int) bool {
		if atoms[i].Where != atoms[j].Where {
			return atoms[i].Where < atoms[j].Where
		}
		if atoms[i].Text != atoms[j].Text {
			return atoms[i].Text < atoms[j].Text
		}
		return atoms[i].ID < atoms[j].ID
	})
}

// normalizeClaim collapses whitespace, lowercases, strips trailing period: dedupe criterion must be wider than
// "byte-for-byte equal", otherwise the model re-emits the same claim every time it changes a punctuation mark.
func normalizeClaim(s string) string {
	n := strings.ToLower(strings.Join(strings.Fields(s), " "))
	return strings.TrimRight(n, ".")
}

func contentKey(heading Section, field, claim string) string {
	return strings.Join([]string{string(heading), field, normalizeClaim(claim)}, "\x00")
}

func shortID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:4]
}

func pickState(s string) string {
	if s == "" {
		return StateOK
	}
	return s
}

func containsModule(in []string, want string) bool {
	for _, s := range in {
		if s == want {
			return true
		}
	}
	return false
}

// mergeSources accumulates {agent: atom count} into the accounting (front-matter written by program, I5).
func mergeSources(old map[string]int, src string, n int) map[string]int {
	out := map[string]int{}
	for k, v := range old {
		out[k] = v
	}
	if src != "" && n > 0 {
		agent := src
		if at := strings.Index(src, "@"); at > 0 {
			agent = src[:at]
		}
		out[agent] += n
	}
	return out
}

// foreignPath implements I14: path-like tokens in prose must belong to the module's derived fact set
// (files ∪ neighbor module paths). os.Stat only proves "this path exists", but a model can use a real path
// to support a false claim; membership proves "it belongs to this module", which is what actually gets mistaken.
//
// When fs is nil (pure derived evidence unit tests, callers not hitting the filesystem), falls back to the
// old "ModuleOf + prefix relation" criterion — better conservative than permissive when evidence is missing.
//
// When fs is present, two additional **gatekeepers that only tighten false positives, never loosen true positives**:
//   - Ownership first asks "which patches does it actually point to in the repo" (including short paths and bare filenames, see prosepath.go);
//     if the same name appears in multiple patches and any matches, **no decision** — undecided != violation (same I19 discipline);
//   - Not found in repo ⇒ not a path assertion, just a slash in prose
//     ("Name/Brief/Effect/Frequency" identifier lists appear daily in Chinese technical writing;
//     2026-10-19 one real commit had three killed by this, fold became NoOp, blueprint file never appeared).
//     "Making up a path" is caught by `where` anchor review, not this gate.
func foreignPath(claim, module string, snap *Snapshot, fs *AnchorChecker) (string, bool) {
	if snap == nil {
		return "", false
	}
	neighbors := neighborSet(snap, module)
	for _, tok := range pathTokens(claim) {
		if tok == "" {
			continue
		}
		if belongsToPatch(tok, module, neighbors) {
			continue
		}
		if fs == nil {
			if m, ok := snap.ModuleOf(tok); ok {
				if m == module || neighbors[m] {
					continue
				}
				return tok, true
			}
			return tok, true
		}
		owners := fs.ownersOf(snap, tok)
		if len(owners) > 0 {
			if len(owners) > 1 {
				continue // multiple owners: undecided, don't pretend verified
			}
			if owners[0] == module || neighbors[owners[0]] {
				continue
			}
			return tok, true
		}
		if !fs.existsUnderRoot(tok) {
			continue // not a path assertion
		}
		return tok, true
	}
	return "", false
}

// belongsToPatch collects three forms of "token has direct literal relationship with this patch": the patch itself,
// the patch's directory, and the patch's ancestor directories. It must run before ownership determination —
// ancestors like "internal" would be traced by ModuleOf to the root patch, but the root patch is not the
// ownership for this claim.
func belongsToPatch(tok, module string, neighbors map[string]bool) bool {
	if tok == module || strings.HasPrefix(tok, module+"/") || strings.HasPrefix(module, tok+"/") {
		return true
	}
	for n := range neighbors {
		if n == tok || strings.HasPrefix(n, tok+"/") || strings.HasPrefix(tok, n+"/") {
			return true
		}
	}
	return false
}

// neighborSet is a module's direct out/in edge counterparts (the "neighbors" item in §4.3 derived facts).
func neighborSet(snap *Snapshot, module string) map[string]bool {
	out := map[string]bool{}
	leaf, ok := snap.moduleByDir(module)
	if !ok {
		return out
	}
	for _, e := range leaf.EdgesOut {
		out[e.To] = true
	}
	for _, e := range leaf.EdgesIn {
		out[e.From] = true
	}
	return out
}

// pathTokens extracts "path-like tokens" from a claim. Split on whitespace and common wrapping punctuation,
// and strip `:line` / `:symbol` suffixes — ownership judgment uses the file itself.
func pathTokens(claim string) []string {
	fields := strings.FieldsFunc(claim, func(r rune) bool {
		switch r {
		case ' ', '\t', '(', ')', '[', ']', ',', ';', ':', '"', '\'', '`', '<', '>', '{', '}':
			return true
		}
		return false
	})
	var out []string
	for _, f := range fields {
		f = strings.Trim(f, "/.")
		if f == "" || !looksLikePath(f) {
			continue
		}
		if head, _, hasColon := strings.Cut(f, ":"); hasColon && looksLikePath(head) {
			f = head
		}
		out = append(out, f)
	}
	return out
}
