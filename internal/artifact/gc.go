package artifact

// gc.go — artifact disk cleanup (TTL + per-project quota).
//
// Why it exists: artifacts are write-only (the first three phases only added read-side capability: LoadMeta /
// WalkBody / List / search_artifact), so files under `{root}/{projectID}/` pile up without bound.
// docs/plasma-architecture.md states "do not repeat the artifact-without-GC pitfall"; this file is the patch for that pitfall.
//
// Reusable precedent: internal/blackboard/gc.go's GC(opts, activeBoardIDs) — idempotent, stateless,
// explicit Lstat rejecting symlinks, single-item failure logged with slog.Warn then continue, zero value = do nothing,
// only a non-NotExist ReadDir error on the root returns an error. The approach is copied item by item, with one deliberate difference, see below.
//
// The TTL criterion is a single artifact's creation time, NOT the project directory's mtime:
// a blackboard board is a session-level container (one board per session, whole-board expiry makes sense), so it uses the directory mtime;
// an artifact project is a long-lived container (one directory per repository, and every new write refreshes the project directory's
// mtime), so copying directory-mtime TTL would never trigger — as long as work continues in this project, old artifacts
// would never be cleaned up. So each file is judged by its own creation time.
//
// Known gap (not addressed this round, product decision pending): this cleanup ignores references — an artifact may still be pointed at by
// some blackboard note's artifact_ids, some turn's messages reference text, or some agent's
// AgentResult.ArtifactRef, and GC deletes it anyway (afterwards read_artifact returns
// "artifact not found"). Exempting it would need an index of "who references it", and the artifact package has
// no reverse-reference information today (references live in blackboard / memory), so building one across packages is not
// something cleanup logic can decide alone. Off by default (both thresholds 0 = delete nothing) is exactly so this gap has no effect
// until the user explicitly flips the switch.

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// GCOptions are the artifact cleanup parameters. Both zero and negative mean "do not do this" —
// i.e. the default pair of zeros deletes no file; deletion must be enabled explicitly by the user.
type GCOptions struct {
	// TTL is a single artifact's lifetime: those created before now-TTL are removed.
	// <=0 means no TTL eviction.
	TTL time.Duration
	// MaxFilesPerProject is how many newest artifacts a projectID directory keeps;
	// beyond that they are removed oldest-first by ascending file name (= time order) until <= the cap.
	// <=0 means no quota eviction.
	MaxFilesPerProject int
}

// artifactIDTimeLayout is the layout of the ID prefix {YYYYMMDD-HHmmss} (UTC).
// Defined separately so its length (len(artifactIDTimeLayout) == 15) can be used as the slice bound directly.
const artifactIDTimeLayout = "20060102-150405"

// GC cleans the artifact root and returns the number of deleted files.
//
// The root has the same origin as the write side: it goes through DefaultStore() (which reads YAGENT_ARTIFACT_ROOT each time,
// default ~/.yagent/data/artifacts), and never invents a second path resolution.
//
// Idempotent, stateless, re-entrant; only a non-NotExist ReadDir error on the root returns an error —
// an undeletable single file is logged with slog.Warn and skipped so one bad entry cannot block the whole cleanup.
// The caller (startup assembly in internal/app) decides whether to call it: skipped when YAGENT_ARTIFACT_DISABLE=1,
// sharing the same kill switch as the write side.
func GC(opts GCOptions) (removed int, err error) {
	// Neither threshold enabled: delete nothing, not even read the directory (the landing point of "deletion off by default").
	if opts.TTL <= 0 && opts.MaxFilesPerProject <= 0 {
		return 0, nil
	}
	start := time.Now()
	removed, err = gcRoot(DefaultStore(), opts)
	if err != nil {
		return removed, err
	}
	// Telemetry: removed count + duration + opts (the write side has no telemetry today; this fills the gap, otherwise there is
	// no way to tell whether cleanup works). Cleanup runs on the startup path once per process, so stay quiet when idle: Info only when
	// something was removed, Debug for a no-op run. The log carries no body text.
	attrs := []any{
		"removed", removed,
		"ttl", opts.TTL.String(),
		"max_files_per_project", opts.MaxFilesPerProject,
		"duration_ms", time.Since(start).Milliseconds(),
	}
	if removed > 0 {
		slog.Info("artifact: gc", attrs...)
	} else {
		slog.Debug("artifact: gc", attrs...)
	}
	return removed, nil
}

// gcRoot walks the subdirectories of the root (each = one projectID).
func gcRoot(s *Store, opts GCOptions) (int, error) {
	root := s.root
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil // no artifact written yet: not an error
		}
		return 0, fmt.Errorf("artifact: gc read root: %w", err)
	}

	now := time.Now()
	removed := 0
	for _, e := range entries {
		name := e.Name()
		// The projectID whitelist has the same origin as the read/write paths: invalid directories (hand-placed junk, future layouts)
		// are never touched — cleanup is destructive, so the criterion can only be stricter than the read path, never looser.
		if !projectIDPattern.MatchString(name) {
			slog.Debug("artifact: gc skips a root entry that is not a project dir", "root", root, "entry", name)
			continue
		}
		dir := filepath.Join(root, name)
		// Explicit Lstat rather than relying on the DirEntry type bits: this package never follows symlinks;
		// following would delete files elsewhere based on another directory's contents.
		fi, err := os.Lstat(dir)
		if err != nil {
			slog.Warn("artifact: gc cannot stat project dir, skipping", "project_id", name, "error", err)
			continue
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			slog.Warn("artifact: gc refuses to descend into a symlinked project dir", "root", root, "entry", name)
			continue
		}
		if !fi.IsDir() {
			slog.Debug("artifact: gc skips a non-directory root entry", "root", root, "entry", name)
			continue
		}
		removed += gcProject(s, name, dir, opts, now)
	}
	return removed, nil
}

// gcCandidate is an artifact file to be judged/removed.
type gcCandidate struct {
	id      string
	path    string
	modTime time.Time // file mtime: fallback when neither the ID nor the front-matter yields a creation time
}

// gcProject cleans one project directory: TTL first, then quota (both can apply at once).
func gcProject(s *Store, projectID, dir string, opts GCOptions, now time.Time) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		slog.Warn("artifact: gc cannot scan project dir, skipping", "project_id", projectID, "error", err)
		return 0
	}

	cands := make([]gcCandidate, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || !idPattern.MatchString(id) {
			continue // invalid file name (.tmp leftovers, junk) or a directory
		}
		path := filepath.Join(dir, name)
		// IsRegular() is false for symlinks (DirEntry does not follow them); here an extra
		// Lstat is layered on: on some filesystems d_type is DT_UNKNOWN and Type() is then untrustworthy, and this path deletes.
		fi, err := os.Lstat(path)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		cands = append(cands, gcCandidate{id: id, path: path, modTime: fi.ModTime()})
	}
	if len(cands) == 0 {
		return 0
	}

	removed := 0
	// (1) TTL: judge each file by its own creation time.
	// Undeletable files (permissions, in use) stay on disk, so they must still count toward the quota below — otherwise a
	// self-contradictory state like "quota says keep 3, disk has 4" would be hidden by the log.
	survivors := make([]gcCandidate, 0, len(cands))
	for _, c := range cands {
		if opts.TTL > 0 {
			if now.Sub(artifactCreatedAt(s, projectID, c)) > opts.TTL {
				if removeCandidate(c, projectID, "ttl") {
					removed++
				} else {
					survivors = append(survivors, c)
				}
				continue
			}
		}
		survivors = append(survivors, c)
	}

	// (2) Quota: IDs start with a UTC timestamp => sorted by ascending ID, the front is the oldest.
	if opts.MaxFilesPerProject > 0 && len(survivors) > opts.MaxFilesPerProject {
		sort.Slice(survivors, func(i, j int) bool { return survivors[i].id < survivors[j].id })
		for _, c := range survivors[:len(survivors)-opts.MaxFilesPerProject] {
			if removeCandidate(c, projectID, "quota") {
				removed++
			}
		}
	}
	return removed
}

// artifactCreatedAt determines a single artifact's creation time (the sole criterion for TTL).
//
// Three-level fallback, the first two without opening the body:
//  1. UTC timestamp in the ID prefix — the write side's newArtifactID() always uses it, so most cases stop here,
//     without opening the file (GC scanning a directory of thousands of files should not become thousands of open+parse);
//  2. the front-matter created_at (LoadMeta only reads metadata) — covers ID timestamps that fail to parse
//     (e.g. hand-made files with a non-date ID);
//  3. file mtime — the fallback for corrupt files and broken front-matter: it must get a time, otherwise such files
//     would never expire and would stay on disk forever.
func artifactCreatedAt(s *Store, projectID string, c gcCandidate) time.Time {
	if t, ok := timeFromArtifactID(c.id); ok {
		return t
	}
	if meta, err := s.LoadMeta(projectID, c.id); err == nil {
		if t, err := time.Parse(time.RFC3339, meta.CreatedAt); err == nil {
			return t
		}
	}
	return c.modTime
}

// timeFromArtifactID parses the creation time from an ID shaped {YYYYMMDD-HHmmss UTC}-{8 hex}.
// Returns ok=false on parse failure (invalid date, too short), letting the caller fall back to front-matter / mtime.
func timeFromArtifactID(id string) (time.Time, bool) {
	if len(id) < len(artifactIDTimeLayout) {
		return time.Time{}, false
	}
	t, err := time.Parse(artifactIDTimeLayout, id[:len(artifactIDTimeLayout)])
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// removeCandidate deletes one artifact file and reports whether it counts as "removed".
// Not existing is not a failure (idempotent rerun: a previous run already deleted it) — same as blackboard's note deletion.
// reason only goes to the log, saying whether TTL or quota evicted this entry.
func removeCandidate(c gcCandidate, projectID, reason string) bool {
	if err := os.Remove(c.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("artifact: gc failed to remove artifact",
			"project_id", projectID, "artifact_id", c.id, "reason", reason, "error", err)
		return false
	}
	slog.Debug("artifact: gc removed artifact", "project_id", projectID, "artifact_id", c.id, "reason", reason)
	return true
}
