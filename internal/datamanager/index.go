package datamanager

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"yagent/internal/util"
)

const (
	indexVersion  = 1
	indexFileName = "index.json"
	maxScanLines  = 50 // maximum number of lines scanned when extracting metadata
)

// IndexEntry is the lightweight metadata of one task.
type IndexEntry struct {
	TaskID    string    `json:"task_id"`
	Title     string    `json:"title"`      // first 30 characters of the first human message
	CreatedAt time.Time `json:"created_at"` // time of the first message
	UpdatedAt time.Time `json:"updated_at"` // time of the last message
	MsgCount  int       `json:"msg_count"`  // total number of messages
	FileSize  int64     `json:"file_size"`  // JSONL file size
	Mtime     time.Time `json:"mtime"`      // file modification time, used for the consistency check
}

type taskIndex struct {
	Version int                   `json:"version"`
	Tasks   map[string]IndexEntry `json:"tasks"`
}

// indexPath returns the index file path.
func (dm *DataManager) indexPath() string {
	// The index file lives in the .yagent directory (the parent of dataDir).
	return filepath.Join(filepath.Dir(dm.dataDir), indexFileName)
}

// ensureIndex makes sure the index is loaded (lazy loading, double-check locking).
func (dm *DataManager) ensureIndex() error {
	// first quick check (read lock)
	dm.indexMu.RLock()
	if dm.indexLoaded {
		dm.indexMu.RUnlock()
		return nil
	}
	dm.indexMu.RUnlock()

	// upgrade to a write lock, check again and load
	dm.indexMu.Lock()
	defer dm.indexMu.Unlock()

	if dm.indexLoaded {
		return nil
	}

	return dm.loadIndexLocked()
}

// loadIndexLocked loads the index while the caller already holds the indexMu write lock.
// Must be called under indexMu; it does not try to take the lock itself.
func (dm *DataManager) loadIndexLocked() error {
	if dm.indexLoaded && dm.index != nil {
		return nil
	}

	idx, err := dm.loadIndexFromDisk()
	if err != nil {
		slog.Warn("Failed to load index from disk, rebuilding", "error", err)
		idx, err = dm.rebuildIndex()
		if err != nil {
			return fmt.Errorf("rebuild index: %w", err)
		}
	}

	dm.index = idx
	dm.indexLoaded = true
	return nil
}

// loadIndexFromDisk reads and decodes the index from disk, with basic validation
func (dm *DataManager) loadIndexFromDisk() (*taskIndex, error) {
	path := dm.indexPath()

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read index file: %w", err)
	}

	var idx taskIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, fmt.Errorf("parse index file: %w", err)
	}

	if idx.Version != indexVersion {
		return nil, fmt.Errorf("unsupported index version: %d (expected %d)", idx.Version, indexVersion)
	}

	if idx.Tasks == nil {
		return nil, fmt.Errorf("index tasks is nil")
	}

	return &idx, nil
}

// rebuildIndex rebuilds the index from all .jsonl files when it is missing or corrupt.
// Key optimisation: only the first N lines of each file are read to extract metadata, no full scan
func (dm *DataManager) rebuildIndex() (*taskIndex, error) {
	idx := &taskIndex{
		Version: indexVersion,
		Tasks:   make(map[string]IndexEntry),
	}

	entries, err := os.ReadDir(dm.dataDir)
	if err != nil {
		return nil, fmt.Errorf("read task directory: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}

		path := filepath.Join(dm.dataDir, entry.Name())
		entry, err := dm.extractMetaFromFile(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[history] warning: failed to extract meta from %s: %v\n", path, err)
			continue
		}
		idx.Tasks[entry.TaskID] = entry
	}

	// try to write the rebuilt index atomically
	if err := dm.persistIndex(idx); err != nil {
		fmt.Fprintf(os.Stderr, "[history] warning: failed to persist rebuilt index: %v\n", err)
	}

	return idx, nil
}

// extractMetaFromFile extracts metadata from one .jsonl file.
// Only the first 50 lines are read for title/createdAt/updatedAt.
// Lightweight field parsing (like the fieldOnly trick in ListTaskHistoryFast)
func (dm *DataManager) extractMetaFromFile(path string) (IndexEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return IndexEntry{}, err
	}
	defer f.Close()

	// get file info
	info, err := os.Stat(path)
	if err != nil {
		return IndexEntry{}, err
	}

	// derive the taskID from the file name
	baseName := filepath.Base(path)
	taskID := strings.TrimSuffix(baseName, ".jsonl")

	var (
		fieldOnly struct {
			Type    string `json:"type"`
			Content string `json:"content"`
			TS      string `json:"timestamp"`
		}
		title      string
		createdAt  time.Time
		updatedAt  time.Time
		lineCount  int
		foundHuman bool
	)

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1024*1024), 10*1024*1024)

	for scanner.Scan() {
		line := scanner.Text()
		if len(line) == 0 {
			continue
		}
		lineCount++

		// quickly skip lines without a type field
		if !strings.Contains(line, `"type"`) {
			continue
		}

		if err := json.Unmarshal([]byte(line), &fieldOnly); err != nil {
			continue
		}

		// track the first human message
		if !foundHuman && fieldOnly.Type == "human" {
			title = strings.TrimSpace(fieldOnly.Content)
			if ts, err := time.Parse(time.RFC3339, fieldOnly.TS); err == nil {
				createdAt = ts
			}
			foundHuman = true
		}

		// track the timestamp of the last message
		if fieldOnly.TS != "" {
			if ts, err := time.Parse(time.RFC3339, fieldOnly.TS); err == nil {
				updatedAt = ts
			}
		}

		// only scan the first N lines
		if lineCount >= maxScanLines {
			// keep scanning but do not parse, only count
			for scanner.Scan() {
				lineCount++
				if len(scanner.Text()) == 0 {
					continue
				}
				// check whether a timestamp is present
				if strings.Contains(scanner.Text(), `"timestamp"`) {
					if err := json.Unmarshal([]byte(scanner.Text()), &fieldOnly); err == nil {
						if fieldOnly.TS != "" {
							if ts, err := time.Parse(time.RFC3339, fieldOnly.TS); err == nil {
								updatedAt = ts
							}
						}
					}
				}
			}
			break
		}
	}

	if err := scanner.Err(); err != nil {
		// do not return an error; still return the data collected so far
	}

	// with no human message found, use the file name as the title
	if !foundHuman || title == "" {
		title = taskID
	}

	// CreatedAt fallback
	if createdAt.IsZero() {
		createdAt = info.ModTime()
	}

	// UpdatedAt fallback
	if updatedAt.IsZero() {
		updatedAt = info.ModTime()
	}

	// truncate the title to 30 characters
	if runeCount := len([]rune(title)); runeCount > 30 {
		tr := []rune(title)
		title = string(tr[:30]) + "…"
	}

	return IndexEntry{
		TaskID:    taskID,
		Title:     title,
		CreatedAt: createdAt,
		UpdatedAt: updatedAt,
		MsgCount:  lineCount,
		FileSize:  info.Size(),
		Mtime:     info.ModTime(),
	}, nil
}

// persistIndex writes the index file atomically. The tmp+rename semantics live in util.AtomicWrite (the single copy in the repo, I21).
// The existing trade-off is kept: no directory creation (NewDataManager owns that; creating one silently here would hide an assembly error),
// file mode 0644. When two TUI tabs write the same index at once, the kernel's random tmp name keeps them from truncating each other.
func (dm *DataManager) persistIndex(idx *taskIndex) error {
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal index: %w", err)
	}
	return util.AtomicWrite(dm.indexPath(), data, util.AtomicWriteOptions{
		FilePerm:  0o644,
		TmpSuffix: ".tmp",
		Label:     "datamanager",
	})
}

// reconcileIndex is a lightweight check: does each task's mtime still match, and if not re-extract it from the file.
// Incremental, so it only handles tasks that changed
func (dm *DataManager) reconcileIndex(idx *taskIndex) error {
	if idx == nil {
		return nil
	}

	// step one: collect all .jsonl files on disk
	entries, err := os.ReadDir(dm.dataDir)
	if err != nil {
		return fmt.Errorf("reconcileIndex: read data dir: %w", err)
	}

	diskFiles := make(map[string]bool)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		taskID := strings.TrimSuffix(entry.Name(), ".jsonl")
		diskFiles[taskID] = true
	}

	// step two: handle the entries already in the index - is the file still there, did it change
	updatedCount := 0
	deletedCount := 0
	for taskID, entry := range idx.Tasks {
		path := filepath.Join(dm.dataDir, taskID+".jsonl")
		info, err := os.Stat(path)
		if err != nil {
			// file deleted, remove it from the index
			delete(idx.Tasks, taskID)
			deletedCount++
			continue
		}

		// check whether the mtime matches
		if !info.ModTime().Equal(entry.Mtime) || info.Size() != entry.FileSize {
			// file changed, re-extract the metadata
			newEntry, err := dm.extractMetaFromFile(path)
			if err != nil {
				continue
			}
			idx.Tasks[taskID] = newEntry
			updatedCount++
		}
	}

	// step three: add entries present on disk but missing from the index
	addedCount := 0
	for taskID := range diskFiles {
		if _, exists := idx.Tasks[taskID]; !exists {
			path := filepath.Join(dm.dataDir, taskID+".jsonl")
			newEntry, err := dm.extractMetaFromFile(path)
			if err != nil {
				slog.Warn("reconcileIndex: failed to extract meta for missing entry",
					"taskID", taskID, "error", err)
				continue
			}
			idx.Tasks[taskID] = newEntry
			addedCount++
		}
	}

	if updatedCount > 0 || deletedCount > 0 || addedCount > 0 {
		slog.Info("Index reconciliation completed",
			"added", addedCount,
			"updated", updatedCount,
			"deleted", deletedCount,
			"total", len(idx.Tasks))
		// persist the repaired index
		if err := dm.persistIndex(idx); err != nil {
			slog.Warn("Failed to persist reconciled index", "error", err)
		}
	}

	return nil
}

// updateIndexEntry updates the index entry of one task (thread-safe).
// Called from the write paths such as SaveTaskMemory/FlushTaskMemory
func (dm *DataManager) updateIndexEntry(taskID string, title string, createdAt, updatedAt time.Time, msgCount int, fileSize int64, mtime time.Time) {
	dm.indexMu.Lock()
	defer dm.indexMu.Unlock()

	// Fix: when the index is not loaded, load it inside the lock instead of dropping the update silently
	if !dm.indexLoaded || dm.index == nil {
		if err := dm.loadIndexLocked(); err != nil {
			slog.Warn("Failed to load index for updateIndexEntry, skipping",
				"taskID", taskID, "error", err)
			return
		}
	}

	entry, exists := dm.index.Tasks[taskID]
	if exists {
		// only update the fields that may have changed
		entry.Title = title
		entry.MsgCount = msgCount
		entry.FileSize = fileSize
		entry.Mtime = mtime
		// Note: UpdatedAt may already hold the right time from extractMetaFromFile
		entry.UpdatedAt = updatedAt
	} else {
		// new entry
		entry = IndexEntry{
			TaskID:    taskID,
			Title:     title,
			CreatedAt: createdAt,
			UpdatedAt: updatedAt,
			MsgCount:  msgCount,
			FileSize:  fileSize,
			Mtime:     mtime,
		}
		dm.index.Tasks[taskID] = entry
	}

	// trigger an asynchronous persist
	dm.schedulePersist()
}

// indexPersistLoop is the debounced persist loop (checks every 2 seconds for updates not yet persisted)
func (dm *DataManager) indexPersistLoop() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			// check whether there are unpersisted updates
			select {
			case <-dm.persistCh:
				dm.indexMu.RLock()
				idx := dm.index
				loaded := dm.indexLoaded
				dm.indexMu.RUnlock()

				if loaded && idx != nil {
					if err := dm.persistIndex(idx); err != nil {
						fmt.Fprintf(os.Stderr, "[history] persist index failed: %v\n", err)
					}
				}
			default:
				// nothing unpersisted, skip
			}

		case <-dm.stopCh:
			// flush one last time
			dm.indexMu.RLock()
			idx := dm.index
			loaded := dm.indexLoaded
			dm.indexMu.RUnlock()

			if loaded && idx != nil {
				// clear the pending persist
			drainLoop:
				for {
					select {
					case <-dm.persistCh:
					default:
						break drainLoop
					}
				}
				if err := dm.persistIndex(idx); err != nil {
					fmt.Fprintf(os.Stderr, "[history] final persist index failed: %v\n", err)
				}
			}
			return
		}
	}
}

// schedulePersist triggers one asynchronous persist (non-blocking)
func (dm *DataManager) schedulePersist() {
	select {
	case dm.persistCh <- struct{}{}:
	default:
		// the channel is full: a persist request is already waiting
	}
}

// Stop closes the DataManager, stops persistLoop and waits for it to really write the last index.
// It used to just close(stopCh) and return: the index could still be writing at exit, so the next start saw an
// old ledger - and that ledger is the only source of the task history list.
func (dm *DataManager) Stop() {
	select {
	case <-dm.stopCh:
		// already closed
	default:
		close(dm.stopCh)
	}
	if leaked := dm.grp.Drain(5 * time.Second); len(leaked) > 0 {
		slog.Warn("DataManager.Stop 仍有后台任务在跑", "leases", leaked)
	}
}

// listTaskHistoryFallback is the degraded path when the index is unavailable (reusing the original full-scan logic)
func (dm *DataManager) listTaskHistoryFallback(limit int) ([]TaskHistoryItem, error) {
	entries, err := os.ReadDir(dm.dataDir)
	if err != nil {
		return nil, err
	}

	var items []TaskHistoryItem
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(dm.dataDir, entry.Name())

		f, err := os.Open(path)
		if err != nil {
			continue
		}

		var (
			title      string
			createdAt  time.Time
			updatedAt  time.Time
			lineCount  int
			foundHuman bool
		)
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 1024*1024), 10*1024*1024)

		// lightweight struct that only decodes the fields it needs
		var fieldOnly struct {
			Type    string `json:"type"`
			Content string `json:"content"`
			TS      string `json:"timestamp"`
		}

		for scanner.Scan() {
			line := scanner.Text()
			if len(line) == 0 {
				continue
			}
			lineCount++

			// only decode lines that have a type field (fewer wasted parses)
			if !strings.Contains(line, `"type"`) {
				continue
			}

			if err := json.Unmarshal([]byte(line), &fieldOnly); err != nil {
				continue
			}

			// track the first human message
			if !foundHuman && fieldOnly.Type == "human" {
				title = strings.TrimSpace(fieldOnly.Content)
				if ts, err := time.Parse(time.RFC3339, fieldOnly.TS); err == nil {
					createdAt = ts
				}
				foundHuman = true
			}

			// track the timestamp of the last message
			if fieldOnly.TS != "" {
				if ts, err := time.Parse(time.RFC3339, fieldOnly.TS); err == nil {
					updatedAt = ts
				}
			}
		}
		f.Close()
		if err := scanner.Err(); err != nil {
			continue
		}

		// with no human message found, use the file name as the title
		if !foundHuman || title == "" {
			title = entry.Name()
		}

		// CreatedAt fallback
		if createdAt.IsZero() {
			if info, err := entry.Info(); err == nil {
				createdAt = info.ModTime()
			} else {
				createdAt = time.Now()
			}
		}

		// UpdatedAt fallback
		if updatedAt.IsZero() {
			if info, err := entry.Info(); err == nil {
				updatedAt = info.ModTime()
			} else {
				updatedAt = time.Now()
			}
		}

		// truncate the title to 30 characters
		if runeCount := len([]rune(title)); runeCount > 30 {
			tr := []rune(title)
			title = string(tr[:30]) + "…"
		}

		// the task ID is the file name without the extension
		nameLen := len(entry.Name())
		if nameLen > 6 {
			taskID := entry.Name()[:nameLen-6]
			items = append(items, TaskHistoryItem{
				TaskID:       taskID,
				Title:        title,
				CreatedAt:    createdAt,
				UpdatedAt:    updatedAt,
				MessageCount: lineCount,
			})
		}
	}

	// newest first
	sort.Slice(items, func(i, j int) bool {
		return items[i].UpdatedAt.After(items[j].UpdatedAt)
	})

	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}
