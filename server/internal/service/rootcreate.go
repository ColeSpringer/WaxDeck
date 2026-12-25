package service

import (
	"cmp"
	"context"
	"io/fs"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/colespringer/waxbin/model"
)

// folderCheckWait bounds a create's look at its folder: a folder on a
// mount that stopped answering fails its own create.
const folderCheckWait = 15 * time.Second

// rootCreates are the console's library creates in flight: the name and
// folder each holds until it lands or fails, and the looks at folders
// still out, one per folder. mu spans only these, never a call into the
// filesystem.
type rootCreates struct {
	mu     sync.Mutex
	claims []*rootClaim
	looks  map[string]*folderLook
	// folders are the stats of libraries' folders still out, one per
	// folder, which every create comparing with that folder shares: one
	// that hangs holds a single worker, however often creates ask.
	folders map[string]*folderStat
	// look, wait and stat stand in for lookAt, folderCheckWait and the stat
	// of a library's folder in tests; free, when set, runs once a create's
	// checks have passed and before it stores anything.
	look func(path string) folderAnswer
	wait time.Duration
	stat func(path string) (fs.FileInfo, error)
	free func()
}

// folderStat is a stat of a library's folder under way; folder is set,
// nil for none there, before done closes.
type folderStat struct {
	done   chan struct{}
	folder fs.FileInfo
}

// rootClaim is a create in flight; probe is its asking that the server can
// write to the folder, and folder is the folder it found there, once it
// has checked no library holds it by another path.
type rootClaim struct {
	name, path string
	probe      bool
	folder     fs.FileInfo
}

// folderLook is a look at a folder under way, which every create at that
// folder waits on. answer, probed, probeErr, empty (whether a probed folder
// held nothing) and folder (the folder found when the path answered as one)
// are set before done closes.
type folderLook struct {
	done     chan struct{}
	answer   folderAnswer
	probed   bool
	probeErr error
	empty    bool
	folder   fs.FileInfo
}

// claimRoot answers a path or name that a library or a create in flight
// holds, and otherwise holds both for this create until release, so no
// other create looks at a folder this one is adding. A managed create asks
// for the write probe, unless the server is read-only or the folder is a
// library's own, holds one or lies inside one.
func (l *Roots) claimRoot(ctx context.Context, name, path string, managed bool) (*rootClaim, func(), error) {
	c := &l.creates
	c.mu.Lock()
	defer c.mu.Unlock()
	libs, err := l.lib.Libraries(ctx)
	if err != nil {
		return nil, nil, classify(err)
	}
	if err := l.taken(ctx, name, path, libs); err != nil {
		return nil, nil, err
	}
	for _, other := range c.claims {
		if pathsOverlap(other.path, path) {
			return nil, nil, &Error{Kind: KindConflict, Msg: "a library at " + other.path + " is being added"}
		}
		if other.name == name {
			return nil, nil, &Error{Kind: KindConflict, Msg: "a library named " + name + " is being added"}
		}
	}
	// The probe goes to the typed path, decided before the look resolves
	// it: re-deciding after would take a second look, and a probe file
	// written through a link is removed at once all the same.
	claim := &rootClaim{name: name, path: path, probe: managed && !l.Settings.currentToggles().readOnly &&
		!slices.ContainsFunc(libs, func(lib *model.Library) bool { return pathsOverlap(rootKey(lib.DisplayRoot), path) })}
	c.claims = append(c.claims, claim)
	return claim, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.claims = slices.DeleteFunc(c.claims, func(x *rootClaim) bool { return x == claim })
	}, nil
}

// stillFree repeats the cheap checks once the folder has answered:
// the CLI may have added the folder, or a root taken the name, meanwhile.
// It also refuses a folder that a library, or another create in flight,
// holds by another path - a symlinked parent or a bind mount names one
// folder twice, and two libraries on it would catalog it twice. Paths
// cannot tell that; only the folders can, and they are looked at off the
// lock, again for a library that landed meanwhile.
func (l *Roots) stillFree(ctx context.Context, claim *rootClaim, path string, folder fs.FileInfo) error {
	c := &l.creates
	compared := map[string]bool{}
	for {
		libs, err := l.lib.Libraries(ctx)
		if err != nil {
			return classify(err)
		}
		if err := l.folderNotHeld(ctx, folder, libs, compared); err != nil {
			return err
		}
		c.mu.Lock()
		libs, err = l.lib.Libraries(ctx)
		if err != nil {
			c.mu.Unlock()
			return classify(err)
		}
		if err := l.taken(ctx, claim.name, path, libs); err != nil {
			c.mu.Unlock()
			return err
		}
		if slices.ContainsFunc(libs, func(lib *model.Library) bool { return !compared[rootKey(lib.DisplayRoot)] }) {
			c.mu.Unlock()
			continue
		}
		for _, other := range c.claims {
			if other != claim && folder != nil && other.folder != nil && os.SameFile(folder, other.folder) {
				c.mu.Unlock()
				return &Error{Kind: KindConflict, Msg: "a library at " + other.path + " is being added, which is the folder at " + claim.path}
			}
		}
		claim.folder = folder
		c.mu.Unlock()
		return nil
	}
}

// folderNotHeld refuses folder when it is the folder of one of libs not
// compared yet, marking those it compares. Each library's folder is
// stat'ed on a worker of its own within the create's bound, so one that
// does not answer holds only its own stat, and is not compared.
func (l *Roots) folderNotHeld(ctx context.Context, folder fs.FileInfo, libs []*model.Library, compared map[string]bool) error {
	var roots []string
	var stats []*folderStat
	for _, lib := range libs {
		root := rootKey(lib.DisplayRoot)
		if compared[root] {
			continue
		}
		compared[root] = true
		if folder == nil {
			continue
		}
		if st := l.folderStatAt(root); st != nil {
			roots, stats = append(roots, root), append(stats, st)
		}
	}
	timer := time.NewTimer(cmp.Or(l.creates.wait, folderCheckWait))
	defer timer.Stop()
	expired := false
	unanswered := 0
	for i, st := range stats {
		if !expired {
			select {
			case <-st.done:
			case <-timer.C:
				expired = true
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		select {
		case <-st.done:
			if st.folder != nil && os.SameFile(folder, st.folder) {
				return &Error{Kind: KindConflict, Msg: "a library at " + roots[i] + " already holds that folder"}
			}
		default:
			unanswered++
		}
	}
	if unanswered > 0 {
		l.log.Warn("a library's folder did not answer; a new library was not compared with it", "libraries", unanswered)
	}
	return nil
}

// folderStatAt is the stat of a library's folder under way, or a new one
// on a worker; nil when the server is stopping.
func (l *Roots) folderStatAt(path string) *folderStat {
	c := &l.creates
	c.mu.Lock()
	defer c.mu.Unlock()
	if st := c.folders[path]; st != nil {
		return st
	}
	stat := c.stat
	if stat == nil {
		stat = os.Stat
	}
	st := &folderStat{done: make(chan struct{})}
	started := l.workers.GoOnce(l.procCtx, "library-folder", func(context.Context) error {
		if info, err := stat(path); err == nil && info.IsDir() {
			st.folder = info
		}
		c.mu.Lock()
		delete(c.folders, path)
		c.mu.Unlock()
		close(st.done)
		return nil
	})
	if !started {
		return nil
	}
	if c.folders == nil {
		c.folders = map[string]*folderStat{}
	}
	c.folders[path] = st
	return st
}

// lookAtFolder answers whether the claimed folder can be the new library,
// whether the look probed it for writes and the folder it found.
func (l *Roots) lookAtFolder(ctx context.Context, claim *rootClaim, allowAbsent bool) (bool, fs.FileInfo, error) {
	look, err := l.answeredLook(ctx, claim)
	if err != nil {
		return false, nil, err
	}
	if look == nil {
		l.log.Warn("a new library's folder did not answer; its create is refused", "path", claim.path)
		return false, nil, errInvalid("the server cannot read the library path: the folder at " + claim.path + " did not answer")
	}
	if err := folderRefusal(claim.path, look.answer, allowAbsent); err != nil {
		return false, nil, err
	}
	if claim.probe && look.probeErr != nil {
		return false, nil, errInvalid("the library path is not writable by the server, so it cannot be managed; fix its ownership or add it unmanaged")
	}
	return claim.probe && look.probed, look.folder, nil
}

// probeFolder looks at the folder of a library there is and probes it for
// writes when it can be listed; nil when it did not answer in time.
func (l *Roots) probeFolder(ctx context.Context, path string) (*folderLook, error) {
	c := &l.creates
	claim := &rootClaim{path: path, probe: true}
	c.mu.Lock()
	c.claims = append(c.claims, claim)
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.claims = slices.DeleteFunc(c.claims, func(x *rootClaim) bool { return x == claim })
	}()
	return l.answeredLook(ctx, claim)
}

// answeredLook waits on the look at the claimed folder within the bound,
// nil when it did not answer. A look that settled before this claim could
// ask it for the probe is followed by another.
func (l *Roots) answeredLook(ctx context.Context, claim *rootClaim) (*folderLook, error) {
	timer := time.NewTimer(cmp.Or(l.creates.wait, folderCheckWait))
	defer timer.Stop()
	for {
		look, err := l.folderLookAt(claim.path)
		if err != nil {
			return nil, err
		}
		select {
		case <-look.done:
		case <-timer.C:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if claim.probe && look.answer == folderListed && !look.probed {
			continue
		}
		return look, nil
	}
}

// folderLookAt is the look at the folder under way, or a new one on a
// worker. Once the folder has answered, the look writes the probe only
// while a create still waiting at the folder asks for it: one that gave up
// asks nothing, and by then the folder may be a library's. A look that
// breaks still ends, answering folderBroken.
func (l *Roots) folderLookAt(path string) (*folderLook, error) {
	c := &l.creates
	c.mu.Lock()
	defer c.mu.Unlock()
	if look := c.looks[path]; look != nil {
		return look, nil
	}
	look := &folderLook{done: make(chan struct{}), answer: folderBroken}
	at := c.look
	if at == nil {
		at = lookAt
	}
	started := l.workers.GoOnce(l.procCtx, "library-folder", func(context.Context) error {
		defer func() {
			c.mu.Lock()
			delete(c.looks, path)
			c.mu.Unlock()
			close(look.done)
		}()
		answer := at(path)
		if answer == folderListed || answer == folderUnlisted || answer == folderMissing {
			if st, err := os.Stat(path); err == nil && st.IsDir() {
				look.folder = st
			}
		}
		if answer == folderListed && l.probeAsked(path) {
			look.empty = folderEmpty(path)
			look.probed, look.probeErr = true, probeWritable(path)
		}
		look.answer = answer
		return nil
	})
	if !started {
		return nil, &Error{Kind: KindInternal, Msg: "the server is stopping"}
	}
	if c.looks == nil {
		c.looks = map[string]*folderLook{}
	}
	c.looks[path] = look
	return look, nil
}

// probeAsked reports whether a create still waiting at the folder asks for
// the write probe.
func (l *Roots) probeAsked(path string) bool {
	l.creates.mu.Lock()
	defer l.creates.mu.Unlock()
	return slices.ContainsFunc(l.creates.claims, func(x *rootClaim) bool { return x.path == path && x.probe })
}
