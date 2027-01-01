package memory

// rollout_sessions.go - inventory and metadata of rollout session files (read-side helper).
//
// Responsibilities:
// - list the session files under the rollout root (depth <= 2: root/<projectID>/<file>.jsonl),
//   newest mtime first, head-scanning each for identity and a session preview;
// - identity comes from the file's session_meta header when present, otherwise from the file name (mirroring the writer's naming).

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Constants

const (
	rolloutFileExt                 = ".jsonl"
	rolloutHeadScanMaxBytes        = 256 * 1024 // head-scan byte limit
	rolloutHeadScanMaxLines        = 300        // head-scan line limit, whichever comes first stops the scan
	rolloutPreviewMaxRunes         = 100        // Preview truncation length (runes)
	rolloutSessionListDefaultLimit = 200        // default number of entries when limit <= 0
)

// Session information

// RolloutSessionInfo is one inventory entry for a rollout session file.
type RolloutSessionInfo struct {
	Path      string // absolute path of the file (read-only, never modified)
	ProjectID string // the projectID it belongs to (empty for files directly under root)
	SessionID string // meta.session_id when present, otherwise parsed from the file name
	TaskID    string // meta.task_id (written since B1; empty for older files)
	// BoardID is the blackboard used by this session (meta.board_id). Since boards moved to session level,
	// one board spans several tasks, and /resume can only resume the notes if it knows it; empty for older files.
	BoardID string
	// DelegationID is the tool_call_id of the parent Director's `delegate_*` for this file
	// (meta.delegation_id). Empty means either it is the Director's own session or an older file written before
	// this change - the restore side must read an empty string as "no coordinates, cannot be replayed verbatim", not as "it is the root".
	DelegationID string
	// ParentSessionID is the parent rollout's session_id, so parent and child can be located both ways (§5.1).
	ParentSessionID string
	AgentName       string // non-empty only when the file name has an agent segment (sub-agent files)
	CWD             string // the first session_meta.cwd / the first turn_context.cwd
	Model           string // the first turn_context.model
	GitBranch       string // the first session_meta.git.branch
	Preview         string // the first user message text truncated to 100 runes (very long messages are skipped, see headScanLine)
	StartedAt       time.Time
	ModTime         time.Time
	SizeBytes       int64
	// HeadMessages is the number of message-type response_items seen in the head-scan window.
	HeadMessages int
	// Empty means the whole file was scanned (the window did not truncate it) and it holds no message entry -
	// restoring such a file always reports "no messages", so the inventory filters it out.
	Empty bool
}

// ListRolloutSessions lists the rollout session files.
//
// root is the rollout root (production code passes RolloutRootDir()). filepath.WalkDir collects *.jsonl up
// to depth 2 (ignoring symlinks / permission errors / non-jsonl), os.Stat then sorts newest mtime first and
// takes the first limit entries (limit <= 0 uses the default 200); each file is head-scanned (<= 256KB or the
// first 300 lines, whichever comes first) for metadata. A corrupt file is not skipped: the file name fallback
// identity is kept and returned (it is absent from the result only when the file itself cannot be opened to Stat).
func ListRolloutSessions(root string, limit int) ([]RolloutSessionInfo, error) {
	if limit <= 0 {
		limit = rolloutSessionListDefaultLimit
	}
	if _, err := os.Stat(root); err != nil {
		return nil, fmt.Errorf("rollout sessions: %w", err)
	}

	type fileMeta struct {
		path      string
		projectID string
		modTime   time.Time
		size      int64
	}
	var files []fileMeta

	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // permission / delete races and the like: skip that subtree or file
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			rel, rerr := filepath.Rel(root, path)
			if rerr != nil {
				return fs.SkipDir
			}
			if strings.Count(rel, string(filepath.Separator)) >= 2 {
				return fs.SkipDir // a deeper directory is skipped entirely (files are only taken to depth 2)
			}
			return nil
		}
		if !d.Type().IsRegular() { // symlinks / devices and the like: ignored
			return nil
		}
		if filepath.Ext(path) != rolloutFileExt { // not jsonl: ignored
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		depth := strings.Count(rel, string(filepath.Separator)) + 1
		if depth > 2 {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		projectID := ""
		if depth == 2 {
			projectID = strings.SplitN(rel, string(filepath.Separator), 2)[0]
		}
		files = append(files, fileMeta{
			path:      path,
			projectID: projectID,
			modTime:   info.ModTime(),
			size:      info.Size(),
		})
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("rollout sessions: walk %s: %w", root, walkErr)
	}

	// newest mtime first, cut at limit.
	sort.Slice(files, func(i, j int) bool {
		if files[i].modTime.Equal(files[j].modTime) {
			return files[i].path < files[j].path // a stable sort on equal mtime keeps the result deterministic
		}
		return files[i].modTime.After(files[j].modTime)
	})
	if len(files) > limit {
		files = files[:limit]
	}

	result := make([]RolloutSessionInfo, 0, len(files))
	for _, fm := range files {
		si := headScanRolloutFile(fm.path, fm.projectID, fm.modTime, fm.size)
		if si == nil {
			continue // cannot be opened (already deleted, for example): skip
		}
		if si.Empty {
			continue // the whole file was scanned and holds no message entry: restoring would always fail, so it is not listed
		}
		result = append(result, *si)
	}
	return result, nil
}

// head-scan

// rolloutHeadScanState is the collection state of the head-scan targets.
type rolloutHeadScanState struct {
	metaSeen    bool
	turnSeen    bool
	previewDone bool
	// previewFallback is the first over-long user message (such as a delegate-injected role definition block, 13k+ characters
	// in practice) - not used directly as the preview, kept as fallback material for "no short message follows".
	previewFallback string
}

// complete: whether all three extraction targets were obtained (the scan may stop early).
func (s *rolloutHeadScanState) complete() bool {
	return s.metaSeen && s.turnSeen && s.previewDone
}

// rolloutPreviewMaxUserRunes is the length limit for one user message used as a preview: anything longer is treated as an
// injected context block rather than a real task description (resolveDelegateRefs packs context into the delegate task).
const rolloutPreviewMaxUserRunes = 2000

// headScanRolloutFile head-scans one session file (read-only).
// Returns nil when the file cannot be opened; corrupt lines are tolerated: identity falls back to the file name parse.
func headScanRolloutFile(path, projectID string, modTime time.Time, size int64) *RolloutSessionInfo {
	si := &RolloutSessionInfo{
		Path:      path,
		ProjectID: projectID,
		ModTime:   modTime,
		SizeBytes: size,
	}

	// Identity fallback: parsed from the file name (the writer's shape: <date>_<time>_<session...>[_<agentName>].jsonl).
	stem := strings.TrimSuffix(filepath.Base(path), rolloutFileExt)
	si.SessionID, si.AgentName = parseRolloutFilename(stem)

	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 64*1024)
	var scanned int64
	scanComplete := false
	var state rolloutHeadScanState
	for lineNo := 0; lineNo < rolloutHeadScanMaxLines && scanned < rolloutHeadScanMaxBytes; lineNo++ {
		raw, readErr := reader.ReadBytes('\n')
		scanned += int64(len(raw))
		if len(raw) > 0 {
			si.headScanLine(raw, &state)
		}
		if readErr != nil {
			// io.EOF -> the whole file was scanned, so the Empty verdict is usable; other IO errors do not decide emptiness
			scanComplete = readErr == io.EOF
			break
		}
		if state.complete() {
			break
		}
	}
	if si.Preview == "" && state.previewFallback != "" {
		// fallback for when there is only an over-long injected block: the task description is usually at the end of the block, so the tail is used
		r := []rune(state.previewFallback)
		if len(r) > rolloutPreviewMaxRunes {
			r = r[len(r)-rolloutPreviewMaxRunes:]
		}
		si.Preview = string(r)
	}
	// the whole file was scanned and the window holds no message entry -> restoring would report no messages
	si.Empty = scanComplete && si.HeadMessages == 0
	if si.StartedAt.IsZero() {
		si.StartedAt = modTime
	}
	return si
}

// headScanLine parses one line, extracting in order: the first session_meta / the model and cwd of the first
// turn_context / the first user message preview / the first envelope timestamp. Corrupt lines are ignored silently.
func (si *RolloutSessionInfo) headScanLine(raw []byte, state *rolloutHeadScanState) {
	line := trimJSONLRaw(raw)
	if len(line) == 0 {
		return
	}
	var env rawEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return // tolerate corrupt lines
	}
	if si.StartedAt.IsZero() {
		if ts, ok := parseRolloutTimestamp(env.Timestamp); ok {
			si.StartedAt = ts
		}
	}
	switch env.Type {
	case "session_meta":
		if state.metaSeen {
			return // the first one is the baseline
		}
		var meta SessionMeta
		if err := json.Unmarshal(env.Payload, &meta); err != nil {
			return
		}
		state.metaSeen = true
		if id := rolloutFirstNonEmpty(meta.SessionID, meta.ID); id != "" {
			si.SessionID = id
		}
		si.TaskID = meta.TaskID
		si.BoardID = meta.BoardID
		si.DelegationID = meta.DelegationID
		si.ParentSessionID = meta.ParentSessionID
		if meta.Cwd != "" {
			si.CWD = meta.Cwd
		}
		if meta.Git.Branch != "" {
			si.GitBranch = meta.Git.Branch
		}
	case "turn_context":
		if state.turnSeen {
			return // the first one is the baseline (unlike the reader's "latest" semantics: the inventory wants first-turn identity)
		}
		var tc TurnContext
		if err := json.Unmarshal(env.Payload, &tc); err != nil {
			return
		}
		state.turnSeen = true
		if tc.Model != "" {
			si.Model = tc.Model
		}
		if si.CWD == "" && tc.Cwd != "" { // when meta has no cwd, fall back to turn_context
			si.CWD = tc.Cwd
		}
	case "response_item":
		var item ResponseItem
		if err := json.Unmarshal(env.Payload, &item); err != nil {
			return
		}
		if item.Type == "message" {
			si.HeadMessages++
		}
		if state.previewDone || item.Type != "message" || item.Role != "user" {
			return
		}
		text := rolloutExtractText(item.Content, "input_text")
		if utf8.RuneCountInString(text) > rolloutPreviewMaxUserRunes {
			// over-long messages are skipped (mostly injected context blocks) and kept as fallback while looking for a real task description
			if state.previewFallback == "" {
				state.previewFallback = text
			}
			return
		}
		state.previewDone = true
		si.Preview = truncateRunes(text, rolloutPreviewMaxRunes)
	}
}

// File name parsing (the read-side mirror of the writer's naming rule)

// parseRolloutFilename parses identity from the rollout file name stem (the fallback path).
//
// The writer produces <date>_<time>_<sessionID>[_<agentName>].jsonl, where
// <date>_<time> is the file creation timestamp (2 segments) and <sessionID> is itself <date>_<time>_<hex>
// (3 segments). So, splitting on "_":
// - len >= 6: the first 2 segments are the file timestamp, the next 3 the sessionID, the rest joined is agentName;
// - 3 <= len < 6: the first 2 segments are the file timestamp, the rest is the sessionID (no agentName);
// - len < 3 (malformed name): the whole stem is the sessionID.
func parseRolloutFilename(stem string) (sessionID, agentName string) {
	seg := strings.Split(stem, "_")
	switch {
	case len(seg) >= 6:
		return strings.Join(seg[2:5], "_"), strings.Join(seg[5:], "_")
	case len(seg) >= 3:
		return strings.Join(seg[2:], "_"), ""
	default:
		return stem, ""
	}
}

// Helpers

// truncateRunes truncates a string by rune count (no marker, only when over-long).
func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

// trimJSONLRaw strips the trailing \r\n and leading/trailing whitespace.
func trimJSONLRaw(raw []byte) []byte {
	return []byte(strings.TrimSpace(string(raw)))
}
