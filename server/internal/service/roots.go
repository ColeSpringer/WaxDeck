package service

import (
	"cmp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/colespringer/waxbin/watch"
)

// Roots is the library roots: creating, removing and probing them,
// watching them for changes, listing the libraries, and the bridge that
// hands them to the streaming engine.
type Roots struct {
	*core
	// roots is the root table, rebuilt from the catalog and swapped under
	// rootsMu (read it through libraryRoots, or rootsNow where waiting on
	// the lock must not happen); refreshMu keeps an older read from
	// landing after a newer one. configRoots are the configured ones.
	roots       []Root
	rootsNow    atomic.Pointer[[]Root]
	rootsBuilt  bool
	rootsMu     sync.RWMutex
	refreshMu   sync.Mutex
	configRoots []Root
	// refreshHook runs in a test between a refresh's read of the catalog
	// and its store of the table, under refreshMu; nothing in the server
	// sets it.
	refreshHook func()
	// rootsLeftOut are configured roots the catalog refused, warned of once.
	rootsLeftOut sync.Map
	// rootReach and rootProbe are what the console says of the roots
	// beyond the catalog's policy, reachTell tells the watcher's reach
	// words, and scopedScans marks the folder scans the job feed reads
	// (rootstate.go); removals the libraries the console removes
	// (rootremove.go); creates the ones it is adding (rootcreate.go).
	rootReach   rootReach
	reachTell   reachTell
	scopedScans scopedScans
	rootProbe   rootProbe
	removals    rootRemovals
	creates     rootCreates
	// rootProbeEvery is Config.RootProbeEvery.
	rootProbeEvery time.Duration
	// podcastRootName is Config.PodcastRootName, the name the episode
	// download library is mounted under for the streaming sidecar.
	podcastRootName string
	// flowRoots is the streaming sidecar's runtime-root surface, wired
	// after construction (the bridge needs this service as its resolver).
	flowRoots atomic.Pointer[FlowRootSync]
	// flowSyncMu serializes teaching the bridge: WaxFlow refuses a root
	// name it already maps, and two teachers could both see one as new.
	// flowRefused holds the paths it refused by name, not offered again,
	// each with flowOutages, the times the engine went away, as of its
	// offer.
	flowSyncMu  sync.Mutex
	flowRefused map[string]flowRefusal
	// flowUnmounted holds the roots the engine took but cannot open the
	// folder of yet, by name, with the warning they were given: a create
	// whose root a feed refresh taught first still says it.
	flowUnmounted map[string]flowUnmount
	flowOutages   atomic.Uint64
	// streaming is the streaming engine's state as the bridge last said
	// (SetEngineState), nil before anything was said.
	streaming atomic.Pointer[EngineState]
	// startupScan is whether this start scans every library, which takes
	// back what a removal the last stop cut short let go of. startScanOff
	// is whether the operator turned that scan off, which answers the first
	// watcher run's catch-ups of the libraries the catalog held before it.
	// startLaunched closes once that scan's launch settled (at once with
	// none), which the first watcher run waits for.
	startupScan   bool
	startScanOff  bool
	startLaunched chan struct{}
	launchOnce    sync.Once
	// watcher is the running watcher, nil between runs, and watchRuns
	// counts the runs: one after the first catches every library up.
	watcher   atomic.Pointer[watch.Watcher]
	watchRuns atomic.Int64
	// watchYield is the hold a person's file change takes on the
	// watcher's scans (holdWatcher).
	watchYield watchYield
	// watchTick and watchRescan are Config.WatchTick and WatchRescan, and
	// watchSettle is Config.WatchSettle or its default.
	watchTick   time.Duration
	watchRescan time.Duration
	watchSettle time.Duration
	// watchRescanHook runs as the watcher asks the engine for a scan, and
	// watchScanHook as the engine has scanned a folder ("" for a whole
	// library). Tests only: nothing in the server sets them.
	watchRescanHook atomic.Pointer[func(watch.Request)]
	watchScanHook   atomic.Pointer[func(pid, dir string)]
}

func newRoots(c *core, cfg Config) *Roots {
	r := &Roots{
		core:            c,
		configRoots:     cfg.Roots,
		startupScan:     cfg.ScanOnStart,
		startScanOff:    cfg.ScanOnStartOff,
		startLaunched:   make(chan struct{}),
		podcastRootName: cfg.PodcastRootName,
		rootProbeEvery:  cfg.RootProbeEvery,
		watchTick:       cfg.WatchTick,
		watchRescan:     cfg.WatchRescan,
		watchSettle:     cmp.Or(cfg.WatchSettle, watchSettleDefault),
	}
	if !cfg.ScanOnStart {
		close(r.startLaunched) // no start scan to wait for
	}
	return r
}
