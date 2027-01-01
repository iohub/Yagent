package blueprint

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// This file holds the structural layer owner of §5.1 and the three concurrency rows of §14:
// the derivation goroutine is the single writer (an atomic.Pointer swap once the whole snapshot is built),
// injection and read_blueprint only Load() (no lock, no blocking, no waiting on derivation, I15),
// and the persist hook writes only the document, never the snapshot.
//
// The snapshot must be immutable, otherwise atomic.Pointer only trades a data race for a visibility problem —
// guaranteed by the discipline at the top of scan_types.go: all fields are assigned only while Scan assembles it.

// Fallback constants for the render budget (§10: the config has only 5 keys, the rest are constants).
// The [blueprint] defaults in config must equal these two numbers, pinned by
// internal/config/blueprint_defaults_test.go (pitfall 18: two copies of the same shape drift on one side).
const (
	DefaultIndexMaxTokens    = 1000
	DefaultProseBudgetTokens = 1500
)

// DeriveBudget is the cost-adaptive boundary of §5.1: a scan below it re-derives every round (no cache, no
// invalidation criterion, no consistency problem — no cache means a whole class of bugs gone); above it,
// "cache + invalidate when the repo reading changes" is enabled.
//
// This overrides **conditionally**: once a repo scan exceeds 150ms (50k files), cache + sha-anchored
// incremental refresh becomes the right answer again. The expiry condition is written down so implementers
// do not treat the override as a belief, and do not silently re-add caching without stating the trigger.
const DeriveBudget = 150 * time.Millisecond

// deriveBudget is the test seam for that constant (same family as datamanager.taskFlushDebounce and
// agents.stepRetryBackoffBase): the mode criterion cannot be tested by really scanning a slow repo —
// that would add 150ms to the test and still not test "the decision only looks at the first sample".
var deriveBudget = DeriveBudget

// DeriveSpec is the input of the derivation layer.
type DeriveSpec struct {
	ProjectPath string
	Scan        Options

	// RepoToken is a cheap reading that changes when the repo moves: the git HEAD sha;
	// for a non-git repo the caller degrades it to the project root mtime (§5.1). Only used in cached mode.
	//
	// A parameter rather than an import of gitinfo: this package is a leaf, and "how to read HEAD" belongs to
	// the assembly layer (gitinfo forks a subprocess; a data-layer package should not decide that). "" means
	// a missing reading, which in cached mode means no rescan — so the assembly layer must supply a real fallback (I9).
	RepoToken func() string

	// ScanFn is the seam for the scan entry point, defaulting to Scan.
	// Its only reason to exist: cost adaptation (the DeriveBudget boundary) cannot be tested by really scanning a
	// slow repo, which would turn 150ms into test time and leave "the mode decision only looks at the first sample" untestable.
	ScanFn func(projectPath string, opts Options) (*Snapshot, error)
}

// Status is the derivation layer's ledger, answering "why is there no index this round" for the
// read_blueprint header and `/blueprint`.
type Status struct {
	Ready      bool
	Scanning   bool
	CachedMode bool          // false = re-derive every round (the default shape)
	Cost       time.Duration // duration of the last scan
	Head       string        // RepoToken at the last scan
	Modules    int
	LastErr    string
	// Requests/Skips are the cached-mode ledger: how many were requested and how many were skipped because "the repo did not move".
	// Without these two numbers, "do not rescan when the repo is unchanged" could only be shown by sleeping and counting — a test that never goes green.
	Requests int
	Skips    int
}

// Deriver holds the current snapshot. The zero value is unusable; go through NewDeriver.
type Deriver struct {
	spec DeriveSpec

	snap atomic.Pointer[Snapshot]

	mu     sync.Mutex
	status Status
	// firstSample records whether the cost mode has already sampled. It lives on Deriver rather than Status:
	// Status is a ledger for the caller to print, not a state machine that can be rewound.
	firstSample bool

	// wake has capacity 1: Request sends without blocking, so several requests arriving during a scan
	// naturally coalesce into one follow-up scan, with no extra pending flag.
	wake   chan struct{}
	quit   chan struct{}
	once   sync.Once
	closed atomic.Bool
}

// NewDeriver builds a derivation layer that has not started yet.
func NewDeriver(spec DeriveSpec) *Deriver {
	if spec.RepoToken == nil {
		spec.RepoToken = func() string { return "" }
	}
	if spec.ScanFn == nil {
		spec.ScanFn = Scan
	}
	return &Deriver{
		spec: spec,
		wake: make(chan struct{}, 1),
		quit: make(chan struct{}),
	}
}

// Run is the single-writer loop of §14: it blocks, and the caller decides which goroutine it runs on
// (production uses supervise.From(ctx).Go; tests can call DeriveOnce directly or not start a goroutine).
// It exits on ctx cancellation or Close and leaves no background work behind — that is what lets the
// one-shot `--prompt` path finish cleanly.
func (d *Deriver) Run(ctx context.Context) {
	// The first run goes through the same invalidation criterion: while not ready needsRescan is always true,
	// and once ready (e.g. the assembly layer derived synchronously first) it must not rescan unconditionally —
	// two entry points with two criteria would be a second source of truth, and that is what causes "scanning twice in one round".
	if d.needsRescan() {
		d.derive(ctx)
	}
	for {
		select {
		case <-ctx.Done():
			d.setScanning(false)
			return
		case <-d.quit:
			d.setScanning(false)
			return
		case <-d.wake:
			d.countRequest()
			if !d.needsRescan() {
				d.countSkip()
				continue
			}
			d.derive(ctx)
		}
	}
}

// DeriveOnce runs one derivation synchronously (CLI `yagent blueprint`, tests, and the fallback for "the
// injection side found it not ready yet and this is the first time"). It shares the storage path with Run, so
// both can coexist without a second writer: the snapshot is immutable, only the pointer is replaced.
func (d *Deriver) DeriveOnce(ctx context.Context) error {
	return d.derive(ctx)
}

// Request asks to "take a look at whether the repo moved". Never blocks, never fails (I15).
func (d *Deriver) Request() {
	if d.closed.Load() {
		return
	}
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Snapshot returns the current snapshot; nil while the first scan is still running (the caller renders ScanningLine from that).
func (d *Deriver) Snapshot() *Snapshot { return d.snap.Load() }

// CurrentStatus returns a snapshot of the ledger.
func (d *Deriver) CurrentStatus() Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.status
}

// Close makes Run exit and stops accepting new requests. Safe to call repeatedly (sync.Once).
// ("wait until it has really exited" is supervise's Drain; this package does not create a second WaitGroup.)
func (d *Deriver) Close() {
	d.closed.Store(true)
	d.once.Do(func() { close(d.quit) })
}

func (d *Deriver) countRequest() {
	d.mu.Lock()
	d.status.Requests++
	d.mu.Unlock()
}

func (d *Deriver) countSkip() {
	d.mu.Lock()
	d.status.Skips++
	d.mu.Unlock()
}

func (d *Deriver) derive(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.setScanning(true)

	start := time.Now()
	snap, err := d.spec.ScanFn(d.spec.ProjectPath, d.spec.Scan)
	cost := time.Since(start)
	if err != nil {
		// A failed scan does not clear the old snapshot: one failed git reading or a transient IO error
		// should not make the whole index disappear (same reason as §5.2 "a fingerprint mismatch does not delete").
		d.mu.Lock()
		d.status.LastErr = err.Error()
		d.status.Scanning = false
		d.mu.Unlock()
		return err
	}

	head := d.spec.RepoToken()
	d.snap.Store(snap)

	d.mu.Lock()
	// The mode is decided only at the first sample: flipping it back and forth later would make "cache or not"
	// follow two scans' jitter, which is the hardest class of failure to reproduce (§5.1's expiry condition is about repo shape, not single-scan jitter).
	if !d.firstSample {
		d.status.CachedMode = cost >= deriveBudget
		d.firstSample = true
	}
	d.status.Ready = true
	d.status.Scanning = false
	d.status.Cost = cost
	d.status.Head = head
	d.status.Modules = len(snap.Leaves)
	d.status.LastErr = ""
	d.mu.Unlock()
	return nil
}

// needsRescan is the invalidation criterion of cached mode: rescan only when the reading changed.
// In cheap mode it is always true — that is the shape of "no cache, no invalidation criterion".
func (d *Deriver) needsRescan() bool {
	d.mu.Lock()
	cached, head, ready := d.status.CachedMode, d.status.Head, d.status.Ready
	d.mu.Unlock()
	if !cached || !ready {
		return true
	}
	return d.spec.RepoToken() != head
}

func (d *Deriver) setScanning(v bool) {
	d.mu.Lock()
	d.status.Scanning = v
	d.mu.Unlock()
}
