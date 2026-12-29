package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/auth"
)

// rootEngine is a fake sidecar for root changes. It can be away, answer
// a root it cannot open as unmounted (the reload still succeeds), drop a reload's
// connection unanswered, or hold a reload until released; it records
// each reload with the root names its config file held then, as the real
// one reconciles against that file.
type rootEngine struct {
	srv  *httptest.Server
	away atomic.Bool
	// cannotOpen is a root name the engine keeps but answers unmounted.
	cannotOpen atomic.Pointer[string]
	dropReload atomic.Bool
	// refuseReload answers a reload with a refusal that is not about a
	// name.
	refuseReload atomic.Bool
	// hold, when set, keeps a reload waiting until it is closed, after
	// saying so on entered.
	hold    chan struct{}
	entered chan struct{}
	mu      sync.Mutex
	reloads [][]string
}

func newRootEngine(t *testing.T, configPath string) *rootEngine {
	t.Helper()
	e := &rootEngine{}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.away.Load() {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				conn.Close()
			}
			return
		}
		switch r.URL.Path {
		case "/caps":
			fmt.Fprint(w, reloadCapsJSON())
		case "/roots/reload":
			names := configRootNames(t, configPath)
			e.mu.Lock()
			e.reloads = append(e.reloads, names)
			hold := e.hold
			e.mu.Unlock()
			if e.dropReload.Load() {
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					conn.Close()
				}
				return
			}
			if e.refuseReload.Load() {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"schemaVersion":1,"code":"invalid-request","error":"two roots share a path"}`)
				return
			}
			if hold != nil {
				e.entered <- struct{}{}
				<-hold
			}
			// The real engine answers with the roots it now serves, and
			// lists the ones it could not open as unmounted.
			unmounted := []string{}
			if bad := e.cannotOpen.Load(); bad != nil && slices.Contains(names, *bad) {
				unmounted = append(unmounted, *bad)
			}
			served, _ := json.Marshal(names)
			gone, _ := json.Marshal(unmounted)
			fmt.Fprintf(w, `{"schemaVersion":1,"added":[],"removed":[],"changed":[],"roots":%s,"unmounted":%s,"remounted":[]}`, served, gone)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(e.srv.Close)
	return e
}

// holdReloads has every reload from now on wait until release is called,
// saying first on the returned channel that one has arrived.
func (e *rootEngine) holdReloads() (entered <-chan struct{}, release func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	hold := make(chan struct{})
	e.hold, e.entered = hold, make(chan struct{}, 4)
	return e.entered, func() {
		e.mu.Lock()
		e.hold = nil
		e.mu.Unlock()
		close(hold)
	}
}

// reloadsSoFar copies the reloads the engine has taken.
func (e *rootEngine) reloadsSoFar() [][]string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.reloads)
}

// configRootNames reads the root names a config file lists, in order.
func configRootNames(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("reading the config: %v", err)
		return nil
	}
	var cfg struct {
		Roots []struct {
			Name string `json:"name"`
		} `json:"roots"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Errorf("the config is not JSON: %v\n%s", err, raw)
		return nil
	}
	names := []string{}
	for _, r := range cfg.Roots {
		names = append(names, r.Name)
	}
	return names
}

// awayRootBridge is a bridge over e with the config file at path and the
// given starting roots, whose engine has not answered yet.
func awayRootBridge(t *testing.T, e *rootEngine, path string, roots []Root, log *slog.Logger) *Bridge {
	t.Helper()
	e.away.Store(true)
	b, err := New(context.Background(), Config{
		BaseURL:    e.srv.URL,
		APIKey:     "key",
		Roots:      roots,
		ConfigPath: path,
		Tokens:     auth.NewMediaTokens([]byte("test-secret-test-secret-test-sec"), 0),
		Resolver:   staticResolver{},
		Logger:     log,
	})
	if err != nil {
		t.Fatal(err)
	}
	if b.Connect(context.Background()) == nil {
		t.Fatal("an engine that is away answered")
	}
	return b
}

// libRoots is the one root writeConfig's file lists.
var libRoots = []Root{{Name: "lib", Path: "/library"}}

// A removal while the engine is away is written to its config at once
// (a removal can never stop it starting) and reloaded by its next answer:
// once, carrying the current set.
func TestARemovalWhileAwayIsWrittenAndReloadedOnceItAnswers(t *testing.T) {
	path := writeConfig(t, t.TempDir())
	e := newRootEngine(t, path)
	b := awayRootBridge(t, e, path, libRoots, nil)

	if err := b.ChangeRoots(context.Background(), nil, []string{"lib"}); err != nil {
		t.Fatalf("a removal while away = %v, want it taken", err)
	}
	if got := configRootNames(t, path); len(got) != 0 {
		t.Fatalf("config after the removal = %v, want lib gone", got)
	}
	if got := b.RootNames(); len(got) != 0 {
		t.Fatalf("bridge roots = %v, want lib gone", got)
	}
	if n := len(e.reloadsSoFar()); n != 0 {
		t.Fatalf("%d reloads asked of an engine that is away", n)
	}

	e.away.Store(false)
	connect(t, b)
	connect(t, b)
	reloads := e.reloadsSoFar()
	if len(reloads) != 1 || len(reloads[0]) != 0 {
		t.Fatalf("reloads after two answers = %v, want one carrying the current set (no roots)", reloads)
	}
}

// An add while the engine is away is written to its config at once, as a
// removal is: a root whose folder does not open, or opens empty, never
// stops the engine starting, which keeps it unmounted and retries it. Its
// next answer reloads it, once, and a folder the engine could not open is
// warned of by name.
func TestAnAddWhileAwayIsWrittenAndReloadedOnceItAnswers(t *testing.T) {
	path := writeConfig(t, t.TempDir())
	e := newRootEngine(t, path)
	bad := "books"
	e.cannotOpen.Store(&bad)
	logs := &lockedBuffer{}
	b := awayRootBridge(t, e, path, libRoots, slog.New(slog.NewTextHandler(logs, nil)))

	books := t.TempDir()
	if err := b.SyncRoot(context.Background(), "books", books); err != nil {
		t.Fatalf("an add while away = %v, want it taken", err)
	}
	if got := configRootNames(t, path); !slices.Equal(got, []string{"lib", "books"}) {
		t.Fatalf("config after an add while away = %v, want lib and books", got)
	}
	if got := b.RootNames(); !slices.Equal(got, []string{"books", "lib"}) {
		t.Fatalf("bridge roots = %v, want books mapped", got)
	}
	if n := len(e.reloadsSoFar()); n != 0 {
		t.Fatalf("%d reloads asked of an engine that is away", n)
	}

	e.away.Store(false)
	connect(t, b)
	connect(t, b)
	reloads := e.reloadsSoFar()
	if len(reloads) != 1 || !slices.Equal(reloads[0], []string{"lib", "books"}) {
		t.Fatalf("reloads after two answers = %v, want one carrying lib and books", reloads)
	}
	if got := configRootNames(t, path); !slices.Equal(got, []string{"lib", "books"}) {
		t.Fatalf("config after the answer = %v, want the unmounted root kept", got)
	}
	if logs.count(`level=WARN msg="the streaming engine cannot open the folder of these roots yet" roots=[books]`) != 1 {
		t.Fatal("no warning naming books, whose folder the engine could not open")
	}
}

// A name the engine's configuration refuses (one holding ':' or '/') would
// stop it starting, so the bridge refuses it itself, while the engine is
// away too, and nothing reaches the file.
func TestAnAddTheEngineCannotNameIsRefused(t *testing.T) {
	path := writeConfig(t, t.TempDir())
	e := newRootEngine(t, path)
	b := awayRootBridge(t, e, path, libRoots, nil)
	dir := t.TempDir()
	if err := b.SyncRoot(context.Background(), "Jazz: Live", dir); err == nil {
		t.Fatal("a root name with ':' was taken")
	}
	if got := configRootNames(t, path); !slices.Equal(got, []string{"lib"}) {
		t.Fatalf("config = %v, want it untouched", got)
	}
	if got := b.RootNames(); !slices.Equal(got, []string{"lib"}) {
		t.Fatalf("bridge roots = %v, want the refused name unmapped", got)
	}
	if !b.NameRefusedFor(filepath.Join(dir, "a.mp3")) || b.NameRefusedFor("/library/a.mp3") {
		t.Fatal("NameRefusedFor does not tell the refused library from a mapped one")
	}
	e.away.Store(false)
	connect(t, b)
	if n := len(e.reloadsSoFar()); n != 0 {
		t.Fatalf("reloads = %d, want none: nothing was left pending", n)
	}
}

// A library the engine refused a reload of for another cause is unmapped
// but not refused for its name: a later reload may take it.
func TestAnAddWhoseReloadIsRefusedIsNotRefusedForItsName(t *testing.T) {
	path := writeConfig(t, t.TempDir())
	e := newRootEngine(t, path)
	b := awayRootBridge(t, e, path, libRoots, nil)
	e.away.Store(false)
	connect(t, b)
	e.refuseReload.Store(true)
	dir := t.TempDir()
	if err := b.SyncRoot(context.Background(), "books", dir); err == nil {
		t.Fatal("a refused reload answered nil")
	}
	if file := filepath.Join(dir, "a.mp3"); b.Maps(file) || b.NameRefusedFor(file) {
		t.Fatalf("Maps %v, NameRefusedFor %v; want unmapped and not refused for its name", b.Maps(file), b.NameRefusedFor(file))
	}
}

// A starting root whose name the engine cannot take is never mapped, and
// counts as refused for its name; removing it forgets it.
func TestAStartingRootTheEngineCannotNameIsRefusedForItsName(t *testing.T) {
	path := writeConfig(t, t.TempDir())
	e := newRootEngine(t, path)
	dir := t.TempDir()
	b := awayRootBridge(t, e, path, append([]Root{{Name: "Jazz: Live", Path: dir}}, libRoots...), nil)
	file := filepath.Join(dir, "a.mp3")
	if got := b.RootNames(); !slices.Equal(got, []string{"lib"}) || !b.NameRefusedFor(file) {
		t.Fatalf("roots %v, NameRefusedFor %v; want the name unmapped and refused", got, b.NameRefusedFor(file))
	}
	if err := b.RemoveRoot(context.Background(), "Jazz: Live"); err != nil {
		t.Fatal(err)
	}
	if b.NameRefusedFor(file) {
		t.Fatal("a removed library is still refused for its name")
	}
}

// A reload that gets no answer is not a refusal: the change it carried
// stays in the table and the file and waits for the engine's next answer
// to reload it.
func TestAReloadThatGetsNoAnswerKeepsTheChangeForTheNextAnswer(t *testing.T) {
	t.Run("a removal at the reconnect", func(t *testing.T) {
		path := writeConfig(t, t.TempDir())
		e := newRootEngine(t, path)
		b := awayRootBridge(t, e, path, libRoots, nil)
		ctx := context.Background()
		if err := b.ChangeRoots(ctx, nil, []string{"lib"}); err != nil {
			t.Fatal(err)
		}
		e.away.Store(false)
		e.dropReload.Store(true)
		if b.Connect(ctx) == nil || b.Up() {
			t.Fatal("an answer whose reload went unanswered took the engine up")
		}
		e.dropReload.Store(false)
		connect(t, b)
		connect(t, b)
		if n := len(e.reloadsSoFar()); n != 2 {
			t.Fatalf("reloads = %d, want the unanswered one and the next answer's", n)
		}
	})
	t.Run("an add while up", func(t *testing.T) {
		path := writeConfig(t, t.TempDir())
		e := newRootEngine(t, path)
		b := awayRootBridge(t, e, path, libRoots, nil)
		ctx := context.Background()
		e.away.Store(false)
		connect(t, b)
		e.dropReload.Store(true)
		if err := b.SyncRoot(ctx, "books", t.TempDir()); err != nil {
			t.Fatalf("an add whose reload went unanswered = %v, want it kept for the next answer", err)
		}
		if got := configRootNames(t, path); !slices.Equal(got, []string{"lib", "books"}) {
			t.Fatalf("config = %v, want the add in it", got)
		}
		if got := b.RootNames(); !slices.Equal(got, []string{"books", "lib"}) {
			t.Fatalf("bridge roots = %v, want the add mapped", got)
		}
		if b.Up() {
			t.Fatal("a reload that found the engine gone left it up")
		}
		e.dropReload.Store(false)
		connect(t, b)
		connect(t, b)
		reloads := e.reloadsSoFar()
		if len(reloads) != 2 || !slices.Equal(reloads[1], []string{"lib", "books"}) {
			t.Fatalf("reloads = %v, want the unanswered one and one at the next answer carrying books", reloads)
		}
	})
}

// A change made while the engine's answer is being taken (after the
// answer's reload, before the engine reads as up) found it away; the
// answer reloads it too, rather than leaving it for the next probe.
func TestAChangeMadeWhileTheAnswerIsTakenIsReloaded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "waxflow.json")
	if err := os.WriteFile(path, []byte(`{"roots":[{"name":"lib","path":"/library"},{"name":"talks","path":"/talks"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newRootEngine(t, path)
	b := awayRootBridge(t, e, path, []Root{{Name: "lib", Path: "/library"}, {Name: "talks", Path: "/talks"}}, nil)
	ctx := context.Background()
	if err := b.ChangeRoots(ctx, nil, []string{"lib"}); err != nil {
		t.Fatal(err)
	}

	entered, release := e.holdReloads()
	e.away.Store(false)
	connected := make(chan error, 1)
	go func() { connected <- b.Connect(ctx) }()
	<-entered
	// The answer is reloading; it reads as up only once settle takes the
	// link lock, which this holds until the change below has gone in.
	b.linkMu.Lock()
	changed := make(chan error, 1)
	go func() { changed <- b.ChangeRoots(ctx, nil, []string{"talks"}) }()
	release()
	if err := <-changed; err != nil {
		b.linkMu.Unlock()
		t.Fatal(err)
	}
	b.linkMu.Unlock()
	if err := <-connected; err != nil {
		t.Fatal(err)
	}
	reloads := e.reloadsSoFar()
	if len(reloads) != 2 || len(reloads[1]) != 0 {
		t.Fatalf("reloads = %v, want the answer's and one more carrying the change (no roots)", reloads)
	}
	connect(t, b)
	if n := len(e.reloadsSoFar()); n != 2 {
		t.Fatalf("reloads after the next probe = %d, want nothing left pending", n)
	}
}

// A root this server cannot see as a directory is refused while the
// engine is away, in words the administrator can act on now.
func TestAnAddWhileAwayThatCannotBeSeenIsRefused(t *testing.T) {
	path := writeConfig(t, t.TempDir())
	e := newRootEngine(t, path)
	b := awayRootBridge(t, e, path, libRoots, nil)
	missing := filepath.Join(t.TempDir(), "gone")
	if err := b.SyncRoot(context.Background(), "books", missing); err == nil {
		t.Fatal("an unseen path was taken while away")
	}
	e.away.Store(false)
	connect(t, b)
	if n := len(e.reloadsSoFar()); n != 0 {
		t.Fatalf("reloads = %d, want none: nothing was left pending", n)
	}
}

// A removal while the engine answers rewrites the file and reloads at
// once, like an add.
func TestARemovalWhileUpReloadsAtOnce(t *testing.T) {
	path := writeConfig(t, t.TempDir())
	e := newRootEngine(t, path)
	b := awayRootBridge(t, e, path, libRoots, nil)
	e.away.Store(false)
	connect(t, b)
	if err := b.ChangeRoots(context.Background(), nil, []string{"lib"}); err != nil {
		t.Fatal(err)
	}
	reloads := e.reloadsSoFar()
	if len(reloads) != 1 || len(reloads[0]) != 0 {
		t.Fatalf("reloads = %v, want one carrying no roots", reloads)
	}
}

// An add whose reload runs out of time while the engine stays up is kept
// in the table and the file, and the probe the timeout asks for reloads
// it, though nothing crosses.
func TestAnAddWhoseReloadTimesOutWhileUpIsReloadedAtTheNextAnswer(t *testing.T) {
	path := writeConfig(t, t.TempDir())
	e := newRootEngine(t, path)
	b := awayRootBridge(t, e, path, libRoots, nil)
	b.reloadTimeout = 50 * time.Millisecond
	ups, downs := countCrossings(b)
	e.away.Store(false)
	connect(t, b)
	ctx := context.Background()

	_, release := e.holdReloads()
	err := b.SyncRoot(ctx, "books", t.TempDir())
	release()
	// The next one is to end, on a loaded machine too.
	b.reloadTimeout = 10 * time.Second
	if err != nil {
		t.Fatalf("an add whose reload ran out of time = %v, want it kept for the next answer", err)
	}
	if !b.Up() {
		t.Fatal("a reload that ran out of time took the engine down")
	}
	if got := configRootNames(t, path); !slices.Equal(got, []string{"lib", "books"}) {
		t.Fatalf("config = %v, want the add in it", got)
	}
	wantProbeAsked(t, b, "a reload that ran out of time")

	connect(t, b) // the probe it asked for: answers, and crosses nothing
	connect(t, b)
	if ups.Load() != 1 || downs.Load() != 0 {
		t.Fatalf("crossings: OnUp %d, OnDown %d; want the first answer's alone", ups.Load(), downs.Load())
	}
	reloads := e.reloadsSoFar()
	if len(reloads) != 2 || !slices.Equal(reloads[1], []string{"lib", "books"}) {
		t.Fatalf("reloads = %v, want the timed-out one and one at the next answer carrying books", reloads)
	}
}
