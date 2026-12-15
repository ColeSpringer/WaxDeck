package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/colespringer/waxflow/client"
	"github.com/colespringer/waxflow/source"
)

// Every runtime change to the roots the bridge maps goes through
// ChangeRoots, whether the engine is answering or not. The sidecar's
// config file is what it opens at its next start, and a reload answers
// which roots it could not open (it keeps them unmounted and retries them
// itself). Nothing the bridge writes there can stop a start, a name the
// engine would refuse being refused here first, so while the engine is
// away, or a reload gets no answer, a change is written at once and the
// engine's next answer reloads it.

// rootsPending is a change written to the config file that the engine has
// not reloaded yet. Guarded by reloadMu.
type rootsPending struct {
	// drops are names let go meanwhile, already out of the table and the
	// file, which the reload carries.
	drops []string
}

// ChangeRoots is the one way the bridge's root set changes at runtime: it
// takes add in and lets the roots named in drop go, in the bridge's table
// and in the sidecar's config file. While the engine answers, the file is
// rewritten and the sidecar reloaded at once; a refused reload takes the
// adds back out of both and answers why, and a reload that gets no
// answer keeps the change for the engine's next one. While it is away the
// change is written and its reload left pending. A nil error means the
// change is made, or waits for the engine; any other error says what an
// administrator still has to do.
func (b *Bridge) ChangeRoots(ctx context.Context, add []Root, drop []string) error {
	b.noteNameRefused(add, drop)
	if err := engineNames(add); err != nil {
		return err
	}
	b.reloadMu.Lock()
	defer b.reloadMu.Unlock()
	if b.configPath == "" {
		// No file to write: the change is the bridge's own, and the
		// sidecar's configuration is the operator's to match.
		b.applyRoots(add, drop)
		return byHand(add, "no sidecar config file is configured (set --flow-config), so")
	}
	caps := b.Caps()
	if caps == nil {
		return b.changeWhileAwayLocked(add, drop)
	}
	if !caps.Delivery.RootsReload {
		return b.changeUnreloadableLocked(add, drop)
	}
	return b.changeAndReloadLocked(ctx, add, drop)
}

// UnmountedError is the answer for roots the engine took but could not open
// yet: they stay in the bridge's table and the sidecar's file, the engine
// retries them itself, and streams on them answer busy until a folder opens.
// An empty folder is also answered unmounted until something lands in it;
// that is no error here, since the engine says so itself (GET /roots) and
// the bridge asks it, so it names only the roots the engine could not open.
type UnmountedError struct{ Roots []string }

func (e *UnmountedError) Error() string {
	return fmt.Sprintf("the streaming engine cannot open the folder of %s yet; streaming starts by itself once it can, "+
		"and when the engine runs in a container that means mounting the folder into that container too", strings.Join(e.Roots, ", "))
}

// unmountedAdds is the error for the added roots the engine answered
// unmounted, or nil.
func unmountedAdds(add []Root, unmounted []string) error {
	var names []string
	for _, r := range add {
		if slices.Contains(unmounted, r.Name) {
			names = append(names, r.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	return &UnmountedError{Roots: names}
}

// unmountedBesidesEmpty drops from names the roots the engine reports
// unmounted for nothing but an empty folder, which it mounts by itself once
// a file lands. An engine that cannot be asked leaves the list as it is.
// caps is the engine's answer, which a reload on that answer has before
// the bridge takes it.
func (b *Bridge) unmountedBesidesEmpty(ctx context.Context, caps *client.Caps, names []string) []string {
	if len(names) == 0 {
		return names
	}
	if caps == nil || !caps.Delivery.RootsStatus {
		return names
	}
	// Asked as the reload was: cut loose from a caller that gave up, and
	// bounded, since the reload lock is held for the answer.
	ctx = context.WithoutCancel(ctx)
	if b.reloadTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, b.reloadTimeout)
		defer cancel()
	}
	status, err := b.client.Roots(ctx)
	if err != nil {
		b.log.Warn("asking the streaming engine why a root is unmounted", "err", err)
		return names
	}
	var out []string
	for _, name := range names {
		i := slices.IndexFunc(status.Roots, func(r client.RootStatus) bool { return r.Name == name })
		if i < 0 {
			out = append(out, name)
			continue
		}
		// The engine's text for an empty folder ends in the error's own:
		// "read /music: the folder is empty". One that mounted since
		// answered is no warning either.
		if r := status.Roots[i]; !r.Mounted && !strings.HasSuffix(r.Error, ": "+source.ErrRootEmpty.Error()) {
			out = append(out, name)
		}
	}
	return out
}

// RootNameError is a root name the engine's configuration does not take:
// one empty or holding '/' or ':', its reference syntax's separators. In
// its config file such a name would stop it starting, so it never goes
// there, and the refusal is for good.
type RootNameError struct{ Name string }

func (e *RootNameError) Error() string {
	return fmt.Sprintf("the streaming engine cannot take a library named %q: its name cannot be empty or hold '/' or ':'", e.Name)
}

// engineNames refuses the first add whose name the engine cannot take.
func engineNames(add []Root) error {
	for _, r := range add {
		if r.Name == "" || strings.ContainsAny(r.Name, "/:") {
			return &RootNameError{Name: r.Name}
		}
	}
	return nil
}

// byHand is the error for roots added where WaxDeck cannot reach the
// sidecar's configuration, nil when nothing was added: a removal needs no
// hand, since a sidecar serving a root nothing maps any more harms nothing.
func byHand(add []Root, why string) error {
	if len(add) == 0 {
		return nil
	}
	return fmt.Errorf("%s this root has to be added to the sidecar's own configuration and the sidecar restarted before it streams", why)
}

// changeAndReloadLocked makes a change while the engine answers: the
// table, then the file, then the reload.
func (b *Bridge) changeAndReloadLocked(ctx context.Context, add []Root, drop []string) error {
	if len(add) == 0 && !b.namesAnyLocked(drop) {
		// Neither the table nor the file names a root to let go: there is
		// nothing for the sidecar to reconcile.
		return nil
	}
	added, dropped := b.applyRoots(add, drop)
	unmounted, err := b.reloadRootsLocked(ctx, drop)
	if err == nil {
		// The reload carried every change left pending too.
		b.clearPendingLocked()
		return unmountedAdds(add, b.unmountedBesidesEmpty(ctx, b.Caps(), unmounted))
	}
	if notAnswered(err) {
		// The engine never said: the change goes back into the file the
		// reload restored and waits for its next answer, which the probe
		// asked for here finds.
		b.log.Warn("the streaming engine did not answer a root reload; the change waits for its next answer",
			"added", rootNames(added), "removed", rootNames(dropped), "err", err)
		_ = b.writeSetLocked(drop)
		b.pendLocked(drop)
		b.reloadUnanswered(err)
		return nil
	}
	// Refused: the file is back as it was (reloadRootsLocked) and the adds
	// go back out of the table. A removal stands whatever the reload said.
	b.applyRoots(nil, rootNames(added))
	if len(drop) > 0 {
		_, _ = b.writeWithoutLocked(drop)
	}
	return err
}

// changeUnreloadableLocked takes a change for a sidecar that serves no
// reloads. A removal is written to its config, which takes effect at its
// next start, whether or not the bridge mapped the root. An add is not:
// the reload is what tells whether the sidecar can see a path. The bridge keeps the root either way:
// its table is WaxDeck's own view, and an operator who adds the root to
// the sidecar and restarts it gets streaming without restarting WaxDeck
// too.
func (b *Bridge) changeUnreloadableLocked(add []Root, drop []string) error {
	b.applyRoots(add, drop)
	if len(drop) > 0 {
		if _, err := b.writeWithoutLocked(drop); err != nil {
			return err
		}
	}
	return byHand(add, fmt.Sprintf("the sidecar at %s does not accept root reloads, so", b.base))
}

// changeWhileAwayLocked takes a change while the engine is away: it goes
// into the table and the file at once, the file whether or not the bridge
// mapped a removed root (a start maps only the catalog's roots), and its
// reload is left pending.
func (b *Bridge) changeWhileAwayLocked(add []Root, drop []string) error {
	// A path this server cannot see as a directory is refused now, in
	// words the administrator can act on, rather than left to the engine.
	for _, r := range add {
		if info, err := os.Stat(r.Path); err != nil || !info.IsDir() {
			return fmt.Errorf("%s is not a directory this server can see, so the streaming sidecar could not open it either", r.Path)
		}
	}
	added, dropped := b.applyRoots(add, drop)
	var listed bool
	if len(drop) > 0 {
		// The removal stands in the table whatever the file says, so
		// nothing mints a stream under the root; the caller makes it again.
		var err error
		if listed, err = b.writeWithoutLocked(drop); err != nil {
			b.applyRoots(nil, rootNames(added))
			return err
		}
	}
	if len(added) > 0 {
		if err := b.writeSetLocked(nil); err != nil {
			// Out of the table again, so the caller's next offer makes it.
			b.applyRoots(nil, rootNames(added))
			return err
		}
	}
	var removed []string
	if len(dropped) > 0 || listed {
		removed = drop
	}
	if len(added) == 0 && len(removed) == 0 {
		return nil
	}
	b.pendLocked(drop)
	b.log.Info("waxflow roots changed while it is away; written for its next start and reloaded when it answers",
		"added", rootNames(added), "removed", removed)
	return nil
}

// reloadPending reloads the changes written while the engine was away (or
// a reload got no answer), once, on an answer: the one that ends the
// outage, before it is taken, so the crossing's hooks see the table
// settled, and again just after, for a change made while it was being
// taken. A reload that gets no answer is returned, and the changes wait
// for the next answer; a refused one is said once and let go, since the
// file already holds them.
func (b *Bridge) reloadPending(ctx context.Context, caps *client.Caps) error {
	b.reloadMu.Lock()
	defer b.reloadMu.Unlock()
	if b.pending == nil {
		return nil
	}
	drops := b.pending.drops
	if !caps.Delivery.RootsReload {
		b.log.Info("the streaming sidecar serves no root reloads; the root changes written to its config while it was away take effect when it next starts",
			"removed", drops)
		b.clearPendingLocked()
		return nil
	}
	unmounted, err := b.reloadRootsLocked(ctx, drops)
	switch {
	case err == nil:
		// Nobody waits on this reload's answer, so a folder the engine
		// cannot open is said here.
		if names := b.unmountedBesidesEmpty(ctx, caps, unmounted); len(names) > 0 {
			b.log.Warn("the streaming engine cannot open the folder of these roots yet", "roots", names)
		}
	case notAnswered(err):
		return err
	default:
		b.log.Warn("the streaming sidecar refused a reload of the root changes written while it was away; they take effect when it next starts",
			"removed", drops, "err", err)
	}
	b.clearPendingLocked()
	return nil
}

// notAnswered reports whether err is a call to the engine that got no
// answer at all (a connection refused, dropped or reset, or none in
// time), which is no refusal: the engine never said.
func notAnswered(err error) bool {
	var transport *url.Error
	return errors.As(err, &transport)
}

// reloadUnanswered is a reload that got no answer: one cut off finds the
// engine gone, one that ran out of time asks for a probe, as a stream
// does.
func (b *Bridge) reloadUnanswered(err error) {
	var transport *url.Error
	if errors.As(err, &transport) && transport.Timeout() {
		b.probeSoon()
		return
	}
	b.lost(err)
}

// pendLocked notes a written change for the next answer to reload, with
// the removals it carries.
func (b *Bridge) pendLocked(drops []string) {
	if b.pending == nil {
		b.pending = &rootsPending{}
	}
	for _, name := range drops {
		if !slices.Contains(b.pending.drops, name) {
			b.pending.drops = append(b.pending.drops, name)
		}
	}
}

// clearPendingLocked forgets the change left pending, which a reload has
// carried.
func (b *Bridge) clearPendingLocked() {
	b.pending = nil
}

// writeSetLocked writes the table's roots into the config file, the named
// ones taken out, every other entry and key left as it was.
func (b *Bridge) writeSetLocked(drop []string) error {
	raw, perm, err := readRootsConfig(b.configPath)
	if err == nil {
		err = writeRootSet(b.configPath, raw, perm, b.snapshotRoots(), drop)
	}
	if err != nil {
		b.log.Warn("writing the roots into the sidecar config", "path", b.configPath, "err", err)
	}
	return err
}

// writeWithoutLocked takes the named roots out of the config file, every
// other entry and key left as it was, answering whether it listed any; a
// file that lists none is left as it is.
func (b *Bridge) writeWithoutLocked(drop []string) (bool, error) {
	raw, perm, err := readRootsConfig(b.configPath)
	var listed bool
	if err == nil {
		var out []byte
		if out, listed, err = withoutRoots(raw, b.configPath, drop); err == nil && listed {
			err = writeRootsConfig(b.configPath, out, perm, nil)
		}
	}
	if err != nil {
		b.log.Warn("taking removed roots out of the sidecar config", "path", b.configPath, "removed", drop, "err", err)
	}
	return listed, err
}

// namesAnyLocked reports whether the table maps, or the config file lists,
// a root of one of the names. A file that cannot be read counts, so the
// change that meets it says why.
func (b *Bridge) namesAnyLocked(names []string) bool {
	if slices.ContainsFunc(b.RootNames(), func(name string) bool { return slices.Contains(names, name) }) {
		return true
	}
	raw, _, err := readRootsConfig(b.configPath)
	if err != nil {
		return true
	}
	_, listed, err := withoutRoots(raw, b.configPath, names)
	return listed || err != nil
}

// applyRoots changes the bridge's table: the roots named in drop go, then
// the ones in add come in unless one of that name is there. It answers
// what changed.
func (b *Bridge) applyRoots(add []Root, drop []string) (added, dropped []Root) {
	b.rootsMu.Lock()
	defer b.rootsMu.Unlock()
	roots := make([]Root, 0, len(b.roots)+len(add))
	for _, r := range b.roots {
		if slices.Contains(drop, r.Name) {
			dropped = append(dropped, r)
			continue
		}
		roots = append(roots, r)
	}
	for _, r := range add {
		if !slices.ContainsFunc(roots, func(have Root) bool { return have.Name == r.Name }) {
			roots = append(roots, r)
			added = append(added, r)
		}
	}
	sortRoots(roots)
	b.roots = roots
	return added, dropped
}

// rootNames lists the roots' names.
func rootNames(roots []Root) []string {
	names := make([]string, len(roots))
	for i, r := range roots {
		names[i] = r.Name
	}
	return names
}

// writeRootSet writes the config file's roots as the bridge has them:
// the names in drop taken out, then every root in roots the file lacks
// merged in, every other key left as it was.
func writeRootSet(path string, raw []byte, perm os.FileMode, roots []Root, drop []string) error {
	if len(drop) > 0 {
		var err error
		if raw, _, err = withoutRoots(raw, path, drop); err != nil {
			return err
		}
	}
	return writeRootsConfig(path, raw, perm, roots)
}

// withoutRoots takes the named roots out of the config file's bytes, the
// way mergeRootsConfig puts them in: by name, every other entry and key
// left as it was. It answers whether the file listed any of them, and the
// bytes as they were when it listed none.
func withoutRoots(raw []byte, path string, drop []string) ([]byte, bool, error) {
	cfg := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, false, fmt.Errorf("flow: sidecar config %s is not a JSON object: %w", path, err)
		}
	}
	existing, _ := cfg["roots"].([]any)
	kept := make([]any, 0, len(existing))
	for _, e := range existing {
		if obj, ok := e.(map[string]any); ok {
			if name, _ := obj["name"].(string); slices.Contains(drop, name) {
				continue
			}
		}
		kept = append(kept, e)
	}
	if len(kept) == len(existing) {
		return raw, false, nil
	}
	cfg["roots"] = kept
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, false, fmt.Errorf("flow: encoding sidecar config: %w", err)
	}
	return append(out, '\n'), true, nil
}
