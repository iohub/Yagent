// Package models provides the model metadata catalog (context window limits and benchmark scores).
//
// The catalog has two sources: the default is the embedded dist/data/models.json (injected by the main package via Load,
// embed.FS can only be declared in the repo root); when a local ~/.yagent/models.json exists (updated weekly
// via autoupdate.go), LoadFile is used to load it with priority. Any package can then use
// ContextWindow to query the context window limit by model name, used to derive the context compression threshold and the TUI
// context usage progress bar. If not injected or the model is not in the catalog, the query returns 0, and callers fall back to their own defaults.
package models

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
)

// CatalogPath is the path of the model catalog within the injected fs.FS.
const CatalogPath = "dist/data/models.json"

// fuzzyMinSimilarity is the minimum similarity for fuzzy matching (0~1); below this value the model is considered not in the catalog.
// 0.6 covers cases like "Qwen3.8-27B-GSQ-RCO" → "alibaba/qwen3.8-27b" (0.600),
// i.e., private deployment names with vendor suffixes, while keeping unrelated strings (measured ≤0.45) out.
const fuzzyMinSimilarity = 0.6

// benchmark is a single benchmark score in the catalog; score accepts both integers and floats (e.g., 18 and 86.6).
type benchmark struct {
	Name  string  `json:"name"`
	Score float64 `json:"score"`
}

// entry parses only the fields used from the catalog; the rest (description/modalities/weights etc.) are ignored.
type entry struct {
	Limit struct {
		Context int `json:"context"`
	} `json:"limit"`
	Benchmarks []benchmark `json:"benchmarks"`
}

// fuzzyItem is a fuzzy match index entry, sorted by id lexicographically to ensure deterministic selection when tied.
type fuzzyItem struct {
	id   string // full id ("org/model", lowercase), for logging
	norm string // normalized bare name (a-z0-9 only)
	ctx  int
}

var (
	mu sync.RWMutex
	// byID uses the full id ("org/model", lowercase) as the key.
	byID map[string]entry
	// byBare uses the bare model name without the org prefix (lowercase) as the key,
	// for when the config only specifies the model name (e.g., "qwen3-coder-plus"), or when the org differs from the catalog
	// (e.g., "deepseek-ai/DeepSeek-V4-Flash" vs "deepseek/deepseek-v4-flash") for matching.
	byBare map[string]entry
	// fuzzyIdx is used for similarity matching when both of the above miss.
	fuzzyIdx []fuzzyItem
	// fuzzyLogged records queries that have already been warned, to avoid repeated output on every step.
	fuzzyLogged sync.Map
)

// Load reads the embedded catalog at CatalogPath from fsys and rebuilds the index; repeatable (later calls override earlier ones).
func Load(fsys fs.FS) error {
	data, err := fs.ReadFile(fsys, CatalogPath)
	if err != nil {
		return fmt.Errorf("read embedded %s: %w", CatalogPath, err)
	}
	if err := loadBytes(data); err != nil {
		return fmt.Errorf("parse embedded %s: %w", CatalogPath, err)
	}
	return nil
}

// LoadFile reads the catalog from a local file (typically ~/.yagent/models.json) and rebuilds the index,
// repeatable (later calls override earlier ones). Read failures are wrapped with %w; errors.Is(err, fs.ErrNotExist)
// can be used to determine "no local copy", allowing the caller to fall back to the embedded catalog.
func LoadFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read model catalog %s: %w", path, err)
	}
	if err := loadBytes(data); err != nil {
		return fmt.Errorf("parse model catalog %s: %w", path, err)
	}
	return nil
}

// ValidateBytes only parses and validates the catalog content without modifying the global index: it must decode to an object with at least one
// valid entry to be considered valid (empty object {} and JSON null are treated as invalid). Auto-update uses it before writing to disk
// as a gatekeeper, to avoid overwriting an existing file with a bad catalog.
func ValidateBytes(data []byte) error {
	idx, err := parseIndex(data)
	if err != nil {
		return err
	}
	if len(idx.byID) == 0 {
		return fmt.Errorf("empty catalog: no entries")
	}
	return nil
}

// loadBytes is the "bytes → index" core: after parsing, it atomically replaces the global index (shared by Load and LoadFile).
func loadBytes(data []byte) error {
	idx, err := parseIndex(data)
	if err != nil {
		return err
	}
	mu.Lock()
	byID, byBare, fuzzyIdx = idx.byID, idx.byBare, idx.fuzzy
	mu.Unlock()
	fuzzyLogged.Clear()
	return nil
}

// index is the product of one parse: three index tables, waiting to be atomically swapped into package-level variables.
type index struct {
	byID   map[string]entry
	byBare map[string]entry
	fuzzy  []fuzzyItem
}

// parseIndex parses the catalog bytes into an index (pure function, no global state touched).
func parseIndex(data []byte) (*index, error) {
	var raw map[string]entry
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}

	items := make([]catalogItem, 0, len(raw))
	for id, e := range raw {
		if lower := strings.ToLower(strings.TrimSpace(id)); lower != "" {
			items = append(items, catalogItem{id: lower, e: e})
		}
	}
	// Build the index after sorting by id: when bare names conflict, the lexicographically smallest wins,
	// making query results independent of map iteration order.
	sort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })

	idx := &index{
		byID:   make(map[string]entry, len(items)),
		byBare: make(map[string]entry, len(items)),
		fuzzy:  make([]fuzzyItem, 0, len(items)),
	}
	for _, it := range items {
		idx.byID[it.id] = it.e
		bare := bareName(it.id)
		if _, dup := idx.byBare[bare]; !dup {
			idx.byBare[bare] = it.e
		}
		idx.fuzzy = append(idx.fuzzy, fuzzyItem{id: it.id, norm: normalize(bare), ctx: it.e.Limit.Context})
	}
	return idx, nil
}

// ContextWindow returns the model's context window limit (tokens), with the following match order:
//
//  1. Full id ("org/model");
//  2. Bare model name without the org prefix;
//  3. Similarity match after normalization (lowercase, drop non a-z0-9 chars), taking the most similar entry not below
//     fuzzyMinSimilarity.
//
// All three steps are case-insensitive; returns 0 if the catalog is not loaded, the model is not in the catalog, or the entry has no context data
// (e.g., embedding models).
func ContextWindow(model string) int {
	key := strings.ToLower(strings.TrimSpace(model))
	if key == "" {
		return 0
	}

	mu.RLock()
	defer mu.RUnlock()

	if e, ok := byID[key]; ok {
		return e.Limit.Context
	}
	bare := bareName(key)
	if e, ok := byBare[bare]; ok {
		return e.Limit.Context
	}
	if item, score, ok := fuzzyLookup(bare); ok {
		// Similarity matching may pick the wrong model (e.g., "gpt-5.4-turbo" matching "openai/gpt-4-turbo"),
		// log a clue on first hit to help trace the threshold source.
		warnFuzzyOnce(key, item.id, score)
		return item.ctx
	}
	return 0
}

// resolveEntry resolves the catalog entry using the same three-tier order as ContextWindow (full id → bare name → fuzzy),
// for reuse by callers like Benchmarks that need the full fields. Fuzzy hits do not emit extra warnings
// (the warning fires only once on the ContextWindow path).
func resolveEntry(model string) (entry, bool) {
	key := strings.ToLower(strings.TrimSpace(model))
	if key == "" {
		return entry{}, false
	}
	mu.RLock()
	defer mu.RUnlock()
	if e, ok := byID[key]; ok {
		return e, true
	}
	bare := bareName(key)
	if e, ok := byBare[bare]; ok {
		return e, true
	}
	if item, _, ok := fuzzyLookup(bare); ok {
		if e, ok2 := byID[item.id]; ok2 {
			return e, true
		}
	}
	return entry{}, false
}

// Benchmarks returns the model's benchmark scores (name → score); returns an empty map if not in the catalog or no benchmark data.
// When the same benchmark appears multiple times, the highest score is taken.
func Benchmarks(model string) map[string]float64 {
	e, ok := resolveEntry(model)
	if !ok || len(e.Benchmarks) == 0 {
		return nil
	}
	out := make(map[string]float64, len(e.Benchmarks))
	for _, b := range e.Benchmarks {
		name := strings.TrimSpace(b.Name)
		if name == "" {
			continue
		}
		if prev, dup := out[name]; !dup || b.Score > prev {
			out[name] = b.Score
		}
	}
	return out
}

// fuzzyLookup performs Levenshtein similarity matching on normalized bare names, returning the best match not below
// fuzzyMinSimilarity. The index is sorted by id and only replaced on strictly better scores,
// so ties in similarity deterministically pick the lexicographically smaller id.
func fuzzyLookup(bare string) (fuzzyItem, float64, bool) {
	query := normalize(bare)
	if query == "" || len(fuzzyIdx) == 0 {
		return fuzzyItem{}, 0, false
	}

	var best fuzzyItem
	bestScore := 0.0
	for _, it := range fuzzyIdx {
		if score := similarity(query, it.norm); score > bestScore {
			best, bestScore = it, score
		}
	}
	if bestScore < fuzzyMinSimilarity {
		return fuzzyItem{}, 0, false
	}
	return best, bestScore, true
}

func warnFuzzyOnce(query, matchedID string, score float64) {
	if _, loaded := fuzzyLogged.LoadOrStore(query, struct{}{}); loaded {
		return
	}
	slog.Warn("Model not in model catalog, fuzzy-matched to nearest entry",
		"query", query,
		"matched", matchedID,
		"similarity", math.Round(score*1000)/1000)
}

// similarity returns the similarity of two normalized strings: 1 - Levenshtein distance / longer string length.
func similarity(a, b string) float64 {
	if a == b {
		return 1
	}
	longer := max(len(a), len(b))
	if longer == 0 {
		return 0
	}
	return 1 - float64(levenshtein(a, b))/float64(longer)
}

// levenshtein computes the edit distance using a single-row rolling array.
func levenshtein(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(min(prev[j]+1, cur[j-1]+1), prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// normalize drops characters outside a-z0-9 and lowercases,
// so "claude-sonnet-4.5" aligns with "claude-sonnet-4-5" in the catalog.
func normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// catalogItem is an intermediate struct for building the index, with id already normalized to lowercase.
type catalogItem struct {
	id string
	e  entry
}

// bareName strips the "org/" prefix; input must already be lowercase.
func bareName(lowerID string) string {
	if i := strings.LastIndexByte(lowerID, '/'); i >= 0 {
		return lowerID[i+1:]
	}
	return lowerID
}
