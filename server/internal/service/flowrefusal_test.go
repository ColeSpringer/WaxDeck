package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/auth"
	"github.com/colespringer/waxdeck/server/internal/bridge/flow"
)

// offersOf counts the offers the bridge was made of name.
func (f *fakeFlowRoots) offersOf(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.synced {
		if r.Name == name {
			n++
		}
	}
	return n
}

// A root offered between the engine's answer after an outage and that
// answer's re-sync (a library's own sync, a folder back from an outage)
// was refused by the engine that answered: the re-sync leaves that
// refusal standing, so the root is not offered twice for one answer. A
// refusal from before an outage is let go at the answer that ends it,
// since the engine may be one restarted where it can see the root.
func TestAnAnswersResyncLeavesARefusalItsOwnEngineGave(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newCatalogFixture(t)
	libDir := svc.Roots.Table()[0].Path
	bridge := &hookedFlowRoots{}
	bridge.refuse(errors.New("opening root: no such file or directory"))
	svc.Roots.FollowEngine(ctx, bridge)
	waitFor(t, func() bool { return svc.Roots.flowRefusedAt("lib", libDir) }, "the boot's offer of lib refused")
	bridge.down()

	// The answer's re-sync waits on the lock this offer holds.
	svc.Roots.flowSyncMu.Lock()
	bridge.up(ctx)
	if warning := svc.Roots.teachFlowRoot(ctx, bridge, "lib", libDir); warning == "" {
		svc.Roots.flowSyncMu.Unlock()
		t.Fatal("the engine that answered took lib, want it refused")
	}
	// The re-sync's pass takes this owed unmount off first, which marks it.
	if err := svc.db.SettingSet(ctx, flowUnmountKey+"marker", "/gone", time.Now().UnixNano()); err != nil {
		svc.Roots.flowSyncMu.Unlock()
		t.Fatal(err)
	}
	bridge.refuse(nil)
	svc.Roots.flowSyncMu.Unlock()
	waitFor(t, func() bool { return slices.Contains(bridge.removedNames(), "marker") }, "the answer's re-sync to run")
	// It holds the lock for its whole pass.
	svc.Roots.flowSyncMu.Lock()
	offers := bridge.offersOf("lib")
	svc.Roots.flowSyncMu.Unlock()
	if offers != 2 {
		t.Fatalf("lib offered %d times, want twice: at the boot, and once after the answer", offers)
	}

	bridge.down()
	bridge.up(ctx)
	waitFor(t, func() bool { return slices.Contains(bridge.RootNames(), "lib") },
		"lib, refused before this outage, offered again at its answer")
}

// Through the real bridge, a library on a folder the engine cannot open is
// warned of and kept, not remembered as refused, and nothing is refused or
// warned of while the engine is away: a library created during an outage
// is held for the engine, and its answer offers it once and takes it.
func TestNothingIsRefusedWhileTheEngineIsAway(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	var logged lockedBuffer
	ctx, svc, uc, _ := openServiceAt(t, dataDir, func(c *Config) {
		c.Logger = slog.New(slog.NewTextHandler(&logged, nil))
	})
	configured := filepath.Join(dataDir, "configured")
	configPath := filepath.Join(t.TempDir(), "waxflow.json")
	if err := os.WriteFile(configPath, fmt.Appendf(nil, `{"roots":[{"name":"configured","path":%q}]}`, configured), 0o644); err != nil {
		t.Fatal(err)
	}
	sidecar, srv := newFakeSidecar(t, configPath, "")
	sidecar.away.Store(false)
	bridge, err := flow.New(ctx, flow.Config{
		BaseURL:    srv.URL,
		APIKey:     "key",
		Roots:      []flow.Root{{Name: "configured", Path: configured}},
		ConfigPath: configPath,
		Tokens:     auth.NewMediaTokens([]byte("test-secret-test-secret-test-sec"), 0),
		Resolver:   svc.Playback,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.Roots.FollowEngine(ctx, bridge)
	if err := bridge.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	later := filepath.Join(t.TempDir(), "later")
	if info, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "later", Path: later, AllowAbsent: true}); err != nil || info.StreamingWarning == "" {
		t.Fatalf("an absent folder: %+v %v, want a streaming warning", info, err)
	}
	waitFor(t, func() bool {
		running, err := svc.Jobs.catalogJobRunning(ctx)
		return err == nil && !running
	}, "the create's scan to end")
	if svc.Roots.flowRefusedAt("later", later) || !slices.Contains(bridge.RootNames(), "later") {
		t.Fatal("the engine kept the missing folder's root, so it is no refusal")
	}

	sidecar.away.Store(true)
	if bridge.Connect(ctx) == nil {
		t.Fatal("an engine that is away answered")
	}
	const warned = "the streaming sidecar cannot open a library's folder yet"
	warns := strings.Count(logged.String(), warned)
	talks := t.TempDir()
	if info, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "talks", Path: talks}); err != nil ||
		!strings.Contains(info.StreamingWarning, "when the streaming engine answers again") {
		t.Fatalf("a library created while the engine is away: %+v %v, want it to wait for the engine", info, err)
	}
	waitFor(t, func() bool {
		running, err := svc.Jobs.catalogJobRunning(ctx)
		return err == nil && !running
	}, "the second create's scan to end")
	svc.Roots.flowSyncMu.Lock()
	refused := len(svc.Roots.flowRefused)
	svc.Roots.flowSyncMu.Unlock()
	if refused != 0 {
		t.Errorf("%d roots remembered as refused while the engine was away, want none", refused)
	}
	if n := strings.Count(logged.String(), warned); n != warns {
		t.Errorf("%d refusals warned of while the engine was away, want none", n-warns)
	}
	if got := sidecarConfigNames(t, configPath); !slices.Equal(got, []string{"configured", "later"}) {
		t.Errorf("the config lists %v while the engine is away, want no unchecked root beside the one the engine kept", got)
	}

	reloads := func() int {
		sidecar.mu.Lock()
		defer sidecar.mu.Unlock()
		return len(sidecar.reloads)
	}
	before := reloads()
	sidecar.away.Store(false)
	if err := bridge.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		return slices.Contains(bridge.RootNames(), "talks")
	}, "the created library offered and taken at the engine's answer")
	svc.Roots.flowSyncMu.Lock()
	reloaded := reloads() - before
	svc.Roots.flowSyncMu.Unlock()
	if reloaded != 1 {
		t.Errorf("the answer reloaded %d times, want the one offer", reloaded)
	}
}

// A root the engine took but could not open is warned of, kept and not
// remembered as refused. The engine also answers a folder with nothing in
// it unmounted until a file lands: that is no warning, and the engine says
// which it is, so a folder it cannot open is warned of whatever WaxDeck
// sees there (the engine may run in a container that does not mount it).
// An engine that cannot say gets the warning.
func TestAnUnmountedRootIsWarnedOfUnlessTheEngineFindsItsFolderEmpty(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newCatalogFixture(t)
	bridge, e, _ := bridgeOverFakeSidecar(t, ctx, svc, "full,walled", &lockedBuffer{})
	e.away.Store(false)
	if err := bridge.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	teach := func(name, path string) string {
		svc.Roots.flowSyncMu.Lock()
		defer svc.Roots.flowSyncMu.Unlock()
		return svc.Roots.teachFlowRoot(ctx, bridge, name, path)
	}

	empty := t.TempDir()
	if err := os.WriteFile(filepath.Join(empty, ".hidden"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if w := teach("empty", empty); w != "" {
		t.Fatalf("a folder the engine finds empty warned %q, want nothing", w)
	}
	// A caller that gave up mid-create still gets the engine's answer.
	gaveUp, cancel := context.WithCancel(ctx)
	cancel()
	svc.Roots.flowSyncMu.Lock()
	w := svc.Roots.teachFlowRoot(gaveUp, bridge, "abandoned", t.TempDir())
	svc.Roots.flowSyncMu.Unlock()
	if w != "" {
		t.Fatalf("a cancelled caller over a folder the engine finds empty warned %q, want nothing", w)
	}
	full := t.TempDir()
	if err := os.WriteFile(filepath.Join(full, "a.flac"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if w := teach("full", full); !strings.Contains(w, "not available yet") {
		t.Fatalf("a folder the engine cannot open warned %q, want the streaming warning", w)
	}
	if w := teach("walled", t.TempDir()); !strings.Contains(w, "not available yet") {
		t.Fatalf("a folder the engine cannot open, empty where WaxDeck looks, warned %q, want the streaming warning", w)
	}
	if w := teach("gone", filepath.Join(t.TempDir(), "gone")); w == "" {
		t.Fatal("an absent folder gave no warning")
	}
	e.noStatus.Store(true)
	if err := bridge.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if w := teach("unasked", t.TempDir()); !strings.Contains(w, "not available yet") {
		t.Fatalf("an engine that cannot report its roots left %q, want the streaming warning", w)
	}
	if len(svc.Roots.flowRefused) != 0 {
		t.Fatalf("flowRefused = %v, want none: the engine kept the roots", svc.Roots.flowRefused)
	}
}
