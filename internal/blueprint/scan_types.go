package blueprint

import (
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// This file is the output contract of the R2 scanner: Snapshot and its subtypes (the derivation shape of §3.1).
//
// Immutability (the v1 form of I15): every field is assigned once while Scan assembles it, there are no setters,
// each Scan returns a brand-new copy, and consumers only read. R3 relies on this when swapping snapshots with atomic.Pointer.
// No timestamps or random fields — two scans of the same repo must be DeepEqual (a determinism test pins this).

// Edge is one module-level dependency edge (directory-to-directory edges aggregated to module level, §4.3).
// From/To are slice paths (relative POSIX, the root slice being "."); Imports is the aggregated import count —
// the render layer writes `+N` from it (I3/I4: truncation must be spoken).
type Edge struct {
	From    string
	To      string
	Imports int
	// Source says where this edge came from (§4.3: `*_source` must be rendered verbatim; mixing "guessed" with "AST-verified"
	// is the most self-defeating failure mode of a blueprint). v1 only implements Go extraction, so it is always SourceAST.
	Source string
}

// The three fact-source states (§4.3's `*_source`).
const (
	SourceAST      = "ast"                // verified by go/parser
	SourceManifest = "manifest"           // declared in Cargo.toml / package.json
	SourceFilename = "filename-heuristic" // file name existence (Makefile target / build.sh)
)

// Entry is one entry-point/command fact (§4.3). Names only, never executed.
type Entry struct {
	Kind   string // go-main / node-main / node-bin / node-script / cargo-bin
	Name   string
	Source string
}

// Leaf is one module slice: the emit unit of §4.2, the data source of `## Modules/<path>`.
// The slice path (Dir) is a relative POSIX path; the root slice is ".".
type Leaf struct {
	Dir string
	// Submodule marks this slice as a submodule declared in .gitmodules: the whole slice is one leaf, not recursed (§4.1)
	// measured bug: putting this check in the file branch produced 14 fake modules), and Files is always empty.
	Submodule bool

	// Files are the code files kept in this slice's coverage (tests included, generated files excluded), relative POSIX paths,
	// truncated for display. FilesTotal/OmittedFiles/Oversize speak the truncation (§4.2 conclusion 2).
	Files        []string
	FilesTotal   int
	OmittedFiles int
	Oversize     bool

	// TestsCount: the count of *_test.go / tests/ segments / test_*.py — counted here, not against the threshold
	// (§4.1: repos with 1:1 tests would otherwise never finish splitting).
	TestsCount int
	// GeneratedCount: number of generated files — counted here, not in Files (generated files are not evidence of "what this slice is responsible for").
	GeneratedCount int

	// DocsByKind is the doc/config count, e.g. {md:7, yaml:1} (§4.1: the render layer puts it on its own line `docs: 7 md`).
	DocsByKind map[string]int
	// LangHistogram is the extension-language histogram of the retained code files.
	LangHistogram map[string]int

	// EdgesOut/EdgesIn are the module-level outgoing/incoming edges, sorted by To/From then truncated to EdgeCap for display;
	// the Total fields are the untruncated counts. The fingerprint uses the full sets (see scan_fingerprint.go).
	EdgesOut      []Edge
	EdgesOutTotal int
	EdgesIn       []Edge
	EdgesInTotal  int

	// Entries are the entry-point/command facts (after the cap); EntriesTotal is the untruncated count.
	Entries      []Entry
	EntriesTotal int

	// MissingExtractors are the languages in the histogram with no edge extractor (§4.3: other languages render
	// `edges: (no extractor for rust)` rather than leaving it blank — a blank reads as "there really are no dependencies", a false fact).
	MissingExtractors []string

	// Fingerprint is the structural fingerprint of §5.2(a): sha256 of the sorted file list + language histogram + outgoing + incoming edges.
	// R3 writes it into the front-matter's module_fingerprints; identical bit for bit between two scans (deterministic).
	Fingerprint string
}

// Module is an alias for Leaf — the blueprint document and R6 validation use the word "module",
// while the code's unit is a slice; they are the same entity, so do not split off a third name.
type Module = Leaf

// CommandFacts are the build/test command facts of the repo root (the last line of §4.3).
// Names only, never executed — the blueprint derivation layer never runs builds on the task's critical path.
type CommandFacts struct {
	MakeTargets          []string
	MakeTargetsTruncated bool
	HasBuildSh           bool
	Source               string // always SourceFilename
}

// Snapshot is the complete derivation result of one scan: the single data source for R3 rendering and R6 evidence mapping.
// Consumers only read; each Scan returns a brand-new copy.
type Snapshot struct {
	Root string // cleaned absolute project root

	// ModulePath is the module value from go.mod (the package prefix for edge extraction); empty for non-Go repos.
	// Its *_source is always SourceManifest (from go.mod text, not the AST).
	ModulePath string

	// Leaves sorted by Dir.
	Leaves []Leaf

	// TotalEntries is the total number of entries the walk visited (the budget ledger).
	TotalEntries int

	// Truncated/TruncReason/TruncAt speak "not everything was seen" (§4.1: over the limit we stop at the current level —
	// better to say it was not finished than to silently drop a slice). TruncReason ∈ {"", "entries", "deadline"}.
	Truncated   bool
	TruncReason string
	TruncAt     string

	// RejectedSymlinks is the number of symlink entries refused (I6: one ln -s / can take the scanner outside the project root).
	RejectedSymlinks int

	// OrphanDocs is the number of docs covered by no slice (top-level docs when the root owns nothing and has several children).
	OrphanDocs       int
	OrphanDocsByKind map[string]int

	// Commands are the root Makefile/build.sh facts.
	Commands CommandFacts

	// dirIndex is the "covering directory -> slice path" index, frozen while Scan assembles it —
	// ModuleOf/EvidenceModules depend on it; it is invisible and immutable to consumers.
	dirIndex map[string]string
}

// ModuleOf maps a file path to the slice covering it (the atomic operation of R6 evidence mapping).
// filePath takes a relative POSIX path or an absolute path prefixed by Root; it is Clean-ed first,
// then looks up dirIndex as "exact directory hit -> walk up level by level". A miss returns ("", false).
//
// Why walk up: evidence paths are often files (scan.go) while dirIndex records directories (internal/blueprint).
func (s *Snapshot) ModuleOf(filePath string) (string, bool) {
	if s == nil || len(s.dirIndex) == 0 || filePath == "" {
		return "", false
	}
	p := filepath.ToSlash(filePath)
	// absolute paths have the Root prefix stripped (R6 evidence is often absolute)
	if s.Root != "" {
		root := filepath.ToSlash(s.Root)
		if p == root {
			p = "."
		} else if strings.HasPrefix(p, root+"/") {
			p = p[len(root)+1:]
		}
	}
	p = path.Clean(p)
	if p == ".." || strings.HasPrefix(p, "../") {
		return "", false // evidence outside the project root is not mapped (same origin as I6)
	}
	for {
		if leaf, ok := s.dirIndex[p]; ok {
			return leaf, true
		}
		if p == "." {
			return "", false
		}
		p = path.Dir(p)
	}
}

// EvidenceModules maps "the files this run actually opened" onto the derived module set (the input to R6's
// check "module ∈ derived module set"). Deduped, sorted (deterministic); misses are dropped silently —
// a path outside the project root does not belong to any derived module anyway.
func (s *Snapshot) EvidenceModules(files []string) []string {
	if s == nil || len(files) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(files))
	var out []string
	for _, f := range files {
		m, ok := s.ModuleOf(f)
		if !ok || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}
