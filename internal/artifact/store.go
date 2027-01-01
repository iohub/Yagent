package artifact

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"yagent/internal/util"
)

// schemaVersion is the on-disk artifact format version:
//   - 1 = the whole Artifact as one JSON file (legacy, read-only; the body is escaped onto a huge single line)
//   - 2 = two-part form: JSON front-matter plus the raw body (see format.go)
//
// Reads accept both 1 and 2; writes always produce 2.
const schemaVersion = 2

// idPattern is the legal shape of an artifact ID: {8-digit date}-{6-digit time}-{8 lowercase hex}.
// Checked before every Load so a malformed ID cannot cause path traversal.
var idPattern = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{8}$`)

// projectIDPattern is the legal shape of a projectID, the same domain as projectid.Compute output:
// characters outside [A-Za-z0-9] are mapped to '_', truncated to 100 chars and given an "_" + 8 hex suffix,
// and the "default" value for an empty path fits this charset too. Path separators, '.', '..' and
// whitespace are inexpressible here, so a traversal shape fails validation without any path cleanup.
var projectIDPattern = regexp.MustCompile(`^[A-Za-z0-9_]{1,128}$`)

// Ref is an artifact reference: the lightweight pointer returned to the caller after a successful Save.
// Held by AgentResult.ArtifactRef; the Director re-reads details by ID when it needs them.
type Ref struct {
	ID        string // e.g. "20260219-120000-3fa9c2d1"
	CharCount int    // rune count of the full text
}

// Artifact is the full delegated result as stored: {root}/{projectID}/{id}.json.
// The on-disk form is the v2 two-part layout (front-matter + raw body, see format.go); FullText is not
// written into the front-matter - it lives only in this in-memory struct and in legacy v1 JSON files.
type Artifact struct {
	SchemaVersion int    `json:"schema_version"` // always 2 on write, both 1 and 2 accepted on read
	ID            string `json:"id"`
	Agent         string `json:"agent"`
	Task          string `json:"task"`
	ProjectID     string `json:"project_id"`
	Summary       string `json:"summary"`
	FullText      string `json:"full_text,omitempty"`  // empty when written as v2 (the body follows the separator)
	CharCount     int    `json:"char_count"`           // rune count of the full text
	LineCount     int    `json:"line_count,omitempty"` // line count of the full text; 0 = not recorded (recount on read)
	CreatedAt     string `json:"created_at"`           // RFC3339
	// Kind tags the write source, for future differentiated cleanup (e.g. only purging telemetry).
	// An empty value means untagged (old files, manual writes, callers that only call Save); omitempty keeps it out of old data.
	Kind string `json:"kind,omitempty"`
}

// Legal Kind values: one per write path. They are defined here instead of scattered string literals,
// because future per-kind cleanup or statistics will key on exactly these constants.
const (
	// KindDelegateResult: the delegated result text stored by FinalizeResult in internal/agents/result.go.
	KindDelegateResult = "delegate_result"
	// KindToolOutput: tool output text stored by the internal/agents/toolresult budget gate.
	KindToolOutput = "tool_output"
	// KindTelemetry: LLM request/response bodies stored by the internal/telemetry/genai ref mode.
	KindTelemetry = "telemetry"
)

// Store is the artifact store: one directory per project under the root, one file per ID.
// Concurrency-safe: no shared mutable state (IDs are generated with crypto/rand).
type Store struct {
	root string
}

// NewStore creates a store rooted at the given directory.
func NewStore(root string) *Store {
	if root == "" {
		root = "."
	}
	return &Store{root: root}
}

// DefaultStore returns the default store rooted at ~/.yagent/data/artifacts (following the home
// fallback convention of memory/rollout_writer.go: fall back to the working directory when home fails).
// YAGENT_ARTIFACT_ROOT overrides the root; it is read on every call so tests can use t.Setenv.
func DefaultStore() *Store {
	if root := os.Getenv("YAGENT_ARTIFACT_ROOT"); root != "" {
		return NewStore(root)
	}
	homeDir, err := os.UserHomeDir()
	if err != nil || homeDir == "" {
		homeDir = "."
	}
	return NewStore(filepath.Join(homeDir, ".yagent", "data", "artifacts"))
}

// Save writes the complete result to disk as an artifact and returns a reference to it.
// ID: {YYYYMMDD-HHmmss UTC}-{8 lowercase crypto/rand hex};
// path: {root}/{projectID}/{id}.json (MkdirAll 0700);
// atomic write: {id}.json.tmp (0600) then os.Rename, so a crash never leaves a half-written file.
// The on-disk format is the v2 two-part layout: front-matter (metadata) plus the raw body.
//
// Equivalent to SaveWithKind(..., kind=""): existing callers and tests are untouched and kind stays empty (omitempty keeps it off disk).
func (s *Store) Save(projectID, agent, task, summary, fullText string) (Ref, error) {
	return s.SaveWithKind(projectID, agent, task, summary, fullText, "")
}

// SaveWithKind is Save plus a kind field in the front-matter recording the write source
// (see KindDelegateResult / KindToolOutput / KindTelemetry).
//
// Why a variant rather than a new Save parameter: Save has 3 production call sites plus many in tests, so
// changing its signature would touch the whole repo, while kind is only a tag for future cleanup.
func (s *Store) SaveWithKind(projectID, agent, task, summary, fullText, kind string) (Ref, error) {
	id, err := newArtifactID()
	if err != nil {
		return Ref{}, err
	}
	projectID, err = normalizeProjectID(projectID)
	if err != nil {
		return Ref{}, err
	}
	art := Artifact{
		SchemaVersion: schemaVersion,
		ID:            id,
		Agent:         agent,
		Task:          task,
		ProjectID:     projectID,
		Summary:       summary,
		FullText:      fullText,
		CharCount:     utf8.RuneCountInString(fullText),
		LineCount:     countLines(fullText),
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Kind:          kind,
	}
	if err := s.write(projectID, art); err != nil {
		return Ref{}, err
	}
	return Ref{ID: id, CharCount: art.CharCount}, nil
}

// UpdateSummary updates the summary field of a stored artifact and writes it back to the same path.
// Used for the write-back step after saving first to get an ID and then reducing a summary carrying it.
// Under v2 the write-back must preserve the body: Load has already put it in FullText and write writes
// it back byte for byte; applied to a legacy v1 file this upgrades it to v2 (allowed and acceptable).
func (s *Store) UpdateSummary(projectID, id, summary string) error {
	art, err := s.Load(projectID, id)
	if err != nil {
		return err
	}
	art.Summary = summary
	return s.write(projectID, art)
}

// Load reads and decodes the artifact for projectID + id.
// Safety: id must match the whitelist and projectID too; symlinked project directories and files are rejected.
// Compatibility: v2 decodes as front-matter + body, v1 as one whole JSON document; an unknown version is an error.
func (s *Store) Load(projectID, id string) (Artifact, error) {
	_, path, err := s.artifactPath(projectID, id)
	if err != nil {
		return Artifact{}, err
	}
	if err := rejectSymlink(filepath.Dir(path)); err != nil {
		return Artifact{}, err
	}
	if err := rejectSymlink(path); err != nil {
		return Artifact{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Artifact{}, fmt.Errorf("artifact: load %s: %w", id, err)
	}
	return decodeArtifact(id, data)
}

// LoadMeta reads metadata only: FullText in the result is always empty, the other fields match Load.
//
// Why a separate entry point: the Director's artifactInfo only needs Summary/CharCount to render
// context_refs, and Load would decode the whole body (often tens of MB) just to drop it again.
// v2 needs only the front-matter section; v1 files have no separate front-matter and must be read in full
// and then stripped of the body (the compatibility path).
func (s *Store) LoadMeta(projectID, id string) (Artifact, error) {
	f, br, isV2, err := s.openReader(projectID, id)
	if err != nil {
		return Artifact{}, err
	}
	defer f.Close()

	if !isV2 {
		art, err := s.Load(projectID, id)
		if err != nil {
			return Artifact{}, err
		}
		art.FullText = ""
		return art, nil
	}
	fmJSON, err := readFrontMatter(br)
	if err != nil {
		return Artifact{}, fmt.Errorf("artifact: %s: %w", id, err)
	}
	return parseFrontMatter(id, fmJSON)
}

// List returns the metadata of every valid artifact in a project (FullText always empty), newest ID first.
//
// Descending ID order is descending time order: an ID starts with {YYYYMMDD-HHmmss UTC}-{8 hex}, so
// lexical order is time order (same-second entries sort by random hex: meaningless but stable).
//
// Tolerance differs from Load's per-file hard failure, because listing is an enumeration:
//   - a missing directory yields an empty slice, not an error (a new project has no artifacts yet);
//   - illegal names (.tmp leftovers, junk), directories and symlinks are skipped;
//   - a single bad file (truncated, bad front-matter, unknown schema version) is skipped, so one bad file
//     cannot fail the whole list - the caller wants a batch, not one item.
//
// The safety constraints match the read path: projectID whitelist plus no symlinked directories; only the
// regular files ReadDir reports are used (DirEntry does not follow symlinks), then LoadMeta re-checks the
// id whitelist. The full text is never loaded: each entry goes through LoadMeta only.
func (s *Store) List(projectID string) ([]Artifact, error) {
	projectID, err := normalizeProjectID(projectID)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(s.root, projectID)
	if err := rejectSymlink(dir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []Artifact{}, nil
		}
		return nil, fmt.Errorf("artifact: list %s: %w", projectID, err)
	}
	out := make([]Artifact, 0, len(entries))
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue // directory / symlink / other non-regular file
		}
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !idPattern.MatchString(id) {
			continue // illegal file name (.tmp leftovers, junk)
		}
		meta, err := s.LoadMeta(projectID, id)
		if err != nil {
			continue // bad file: skip it, the other entries are unaffected
		}
		meta.FullText = ""
		out = append(out, meta)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// LoadFullText is a convenience wrapper returning just the full text.
func (s *Store) LoadFullText(projectID, id string) (string, error) {
	art, err := s.Load(projectID, id)
	if err != nil {
		return "", err
	}
	return art.FullText, nil
}

// TotalLines returns the body line count, preferring the front-matter line_count (no body read, O(1));
// when it is missing (legacy v1 files or hand-written front-matter) it falls back to reading the whole body.
// The count matches strings.Split(fullText, "\n") - an empty body counts as one line.
func (s *Store) TotalLines(projectID, id string) (int, error) {
	meta, err := s.LoadMeta(projectID, id)
	if err != nil {
		return 0, err
	}
	if meta.LineCount > 0 {
		return meta.LineCount, nil
	}
	art, err := s.Load(projectID, id)
	if err != nil {
		return 0, err
	}
	return art.LineCount, nil
}

// WalkBody walks the artifact body line by line from line 1; line has its trailing '\n' removed.
// The sequence matches strings.Split(fullText, "\n") item for item (a body ending in '\n' yields a trailing "").
// Returning false from fn stops reading at once, so when paging hits its budget the remaining body never
// enters memory.
// v2 streams through bufio (a very long single line is not bounded by the buffer size); legacy v1 files
// have no body section, so they are loaded whole and walked in memory - an acceptable fallback.
func (s *Store) WalkBody(projectID, id string, fn func(lineNo int, line string) bool) error {
	if fn == nil {
		return fmt.Errorf("artifact: WalkBody needs a non-nil callback")
	}
	f, br, isV2, err := s.openReader(projectID, id)
	if err != nil {
		return err
	}
	defer f.Close()

	if isV2 {
		fmJSON, err := readFrontMatter(br)
		if err != nil {
			return fmt.Errorf("artifact: %s: %w", id, err)
		}
		// Version check and metadata parsing happen together: an unknown version never escapes the stream.
		if _, err := parseFrontMatter(id, fmJSON); err != nil {
			return err
		}
		if err := walkLines(br, fn); err != nil {
			return fmt.Errorf("artifact: %s: %w", id, err)
		}
		return nil
	}

	// v1 fallback: load the whole file and call back per line.
	art, err := s.Load(projectID, id)
	if err != nil {
		return err
	}
	for i, line := range strings.Split(art.FullText, "\n") {
		if !fn(i+1, line) {
			break
		}
	}
	return nil
}

// write performs the atomic write: 0700 directory, 0600 file, `.tmp` intermediate state.
// The tmp+rename semantics live in util.AtomicWrite (the single copy in the repo, I21); this only validates and serializes.
// Derived fields are filled in before writing (schema version, char count, line count) so the front-matter
// is self-consistent, and a v1 file written back by UpdateSummary is thereby upgraded to v2.
func (s *Store) write(projectID string, art Artifact) error {
	if !idPattern.MatchString(art.ID) {
		return fmt.Errorf("invalid artifact id: %q", art.ID)
	}
	projectID, err := normalizeProjectID(projectID)
	if err != nil {
		return err
	}
	dir := filepath.Join(s.root, projectID)
	finalPath := filepath.Join(dir, art.ID+".json")
	// Never write when the directory or the target is a symlink: an atomic rename would replace the link itself
	// or write somewhere else, and neither is what the caller wants.
	if err := rejectSymlink(dir); err != nil {
		return err
	}
	if err := rejectSymlink(finalPath); err != nil {
		return err
	}

	art.ProjectID = projectID
	art.SchemaVersion = schemaVersion
	art.CharCount = utf8.RuneCountInString(art.FullText)
	art.LineCount = countLines(art.FullText)
	data, err := encodeArtifact(art)
	if err != nil {
		return err
	}
	return util.AtomicWrite(finalPath, data, util.AtomicWriteOptions{
		DirPerm:   0o700,
		FilePerm:  0o600,
		TmpSuffix: ".tmp",
		Label:     "artifact",
	})
}

// artifactPath validates id / projectID and returns the project directory and the file path.
// Every read and write entry point goes through it, so traversal and illegal IDs have a single interception point.
func (s *Store) artifactPath(projectID, id string) (dir, path string, err error) {
	if !idPattern.MatchString(id) {
		return "", "", fmt.Errorf("invalid artifact id: %q", id)
	}
	projectID, err = normalizeProjectID(projectID)
	if err != nil {
		return "", "", err
	}
	dir = filepath.Join(s.root, projectID)
	return dir, filepath.Join(dir, id+".json"), nil
}

// openReader opens the stored file and returns a bufio reader plus whether it is the v2 two-part form.
// The caller owns f.Close(). The directory and the file are both symlink-checked: a symlinked project
// directory would make the reads below hit data from somewhere else.
func (s *Store) openReader(projectID, id string) (*os.File, *bufio.Reader, bool, error) {
	_, path, err := s.artifactPath(projectID, id)
	if err != nil {
		return nil, nil, false, err
	}
	if err := rejectSymlink(filepath.Dir(path)); err != nil {
		return nil, nil, false, err
	}
	if err := rejectSymlink(path); err != nil {
		return nil, nil, false, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, false, fmt.Errorf("artifact: load %s: %w", id, err)
	}
	br := bufio.NewReaderSize(f, walkBufferSize)
	head, perr := br.Peek(len(frontMatterStart))
	return f, br, perr == nil && string(head) == frontMatterStart, nil
}

// normalizeProjectID validates and normalizes projectID: the empty string keeps its meaning and becomes
// "default"; everything else must match the whitelist (otherwise it is a traversal attempt or dirty data).
func normalizeProjectID(projectID string) (string, error) {
	if projectID == "" {
		return "default", nil
	}
	if !projectIDPattern.MatchString(projectID) {
		return "", fmt.Errorf("invalid project id: %q", projectID)
	}
	return projectID, nil
}

// rejectSymlink Lstat's the path and rejects symlinks (mirroring internal/blackboard/gc.go: this package never
// follows symlinks, which would mean reading or writing elsewhere). A missing path is not an error: the
// following Open/ReadFile reports the natural not-found error.
func rejectSymlink(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("artifact: lstat %s: %w", path, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("artifact: refusing symlink %s", path)
	}
	return nil
}

// newArtifactID builds an ID of the form {YYYYMMDD-HHmmss UTC}-{8 lowercase crypto/rand hex}.
func newArtifactID() (string, error) {
	buf := make([]byte, 4) // 4 bytes -> 8 hex chars
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("artifact: generate random id: %w", err)
	}
	return time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(buf), nil
}
