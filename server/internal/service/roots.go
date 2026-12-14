package service

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/colespringer/waxbin/model"
)

// Roots is the library roots: creating, removing and probing them,
// watching them for changes, listing the libraries, and the bridge that
// hands them to the streaming engine.
type Roots struct {
	*core
	// roots is the root table, rebuilt from the catalog and swapped under
	// rootsMu (read it through libraryRoots); refreshMu keeps an older read
	// from landing after a newer one. configRoots are the configured ones.
	roots       []Root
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
	// beyond the catalog's policy (rootstate.go); removals the libraries
	// the console removes (rootremove.go); creates the ones it is adding
	// (rootcreate.go).
	rootReach rootReach
	rootProbe rootProbe
	removals  rootRemovals
	creates   rootCreates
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
	// back what a removal the last stop cut short let go of.
	startupScan bool
	// watchQueue holds what the library watcher asked to scan, for its
	// scan worker; watchNudge starts a watcher waiting for a first root.
	watchQueue *watchPending
	watchNudge chan struct{}
	// watchYield is the hold a person's file change takes on the
	// watcher's scans (holdWatcher).
	watchYield watchYield
	// watchTick and watchRescan are Config.WatchTick and WatchRescan.
	watchTick   time.Duration
	watchRescan time.Duration
	// watchDegraded counts the watcher's checks that read degraded in this
	// process, which pace its next check.
	watchDegraded atomic.Int32
	// watchDegradedChecks stands in for watchDegradedChecks, watchMaxDirs
	// caps the folders the live layer arms, watchRescanHook runs as the
	// watcher hands over a settled folder or a tick ("" for the folder),
	// and watchScanHook as the scan worker has scanned a folder ("" for a
	// whole library). Tests only: nothing in the server sets them.
	watchDegradedChecks atomic.Pointer[[]time.Duration]
	watchMaxDirs        atomic.Int64
	watchRescanHook     atomic.Pointer[func(pid model.PID, dir string)]
	watchScanHook       atomic.Pointer[func(pid, dir string)]
}

func newRoots(c *core, cfg Config) *Roots {
	return &Roots{
		core:            c,
		configRoots:     cfg.Roots,
		startupScan:     cfg.ScanOnStart,
		podcastRootName: cfg.PodcastRootName,
		rootProbeEvery:  cfg.RootProbeEvery,
		watchQueue:      newWatchPending(cfg.WatchSettle),
		watchTick:       cfg.WatchTick,
		watchRescan:     cfg.WatchRescan,
		watchNudge:      make(chan struct{}, 1),
	}
}
