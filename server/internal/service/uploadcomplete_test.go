package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxdeck/fixtures"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/supervise"
	"github.com/colespringer/waxdeck/server/internal/testfpcalc"
	"github.com/colespringer/waxlabel/waxerr"
)

// receivedUpload opens a session and sends it a real FLAC whole, so
// all that is left is the complete.
func receivedUpload(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) UploadDTO {
	t.Helper()
	return receivedUploadAsking(t, ctx, svc, uc, false)
}

// receivedUploadAsking is receivedUpload for a session that asks, or
// does not, to be identified.
func receivedUploadAsking(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, identify bool) UploadDTO {
	t.Helper()
	paths, err := fixtures.Generate(t.TempDir(), fixtures.Spec{
		Name: "kept", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": "Kept", "ARTIST": "Night Transit"},
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	up, err := svc.Ingest.CreateUpload(ctx, uc, UploadCreateParams{
		FileName: "kept.flac", SizeBytes: int64(len(data)), MediaType: "music", Identify: &identify,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Ingest.AppendUploadData(ctx, uc, up.ID, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	return up
}

// A complete that went away after promoting the file (a crash, or a
// request the client gave up on mid-import) left the row receiving
// with only the final copy. The retry carries on from it rather than
// calling the bytes unreadable and deleting them.
func TestARetriedCompleteCarriesOnFromThePromotedFile(t *testing.T) {
	ctx, svc, uc := uploadFixture(t)
	up := receivedUpload(t, ctx, svc, uc)
	row, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	final := svc.Ingest.uploadFinalPath(row)
	if err := os.Rename(svc.Ingest.uploadPartPath(row), final); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID)
	if err != nil {
		t.Fatalf("retried complete: %v", err)
	}
	if got.State != uploadStaged && got.State != uploadImported {
		t.Fatalf("retried complete answered state %q, want it settled", got.State)
	}
	if _, err := svc.db.UploadByID(ctx, up.ID); err != nil {
		t.Fatalf("the session is gone after the retry: %v", err)
	}
	if got.State == uploadStaged {
		if _, err := os.Stat(final); err != nil {
			t.Fatalf("the staged file is gone after the retry: %v", err)
		}
	}
}

// Once every byte is in, a further write changes nothing on disk: after a
// complete that promoted the file and went away, a stray part would be
// taken for the upload and the good file thrown out with it.
func TestAWriteToAFullSessionLeavesItsFilesAlone(t *testing.T) {
	ctx, svc, uc := uploadFixture(t)
	up := receivedUpload(t, ctx, svc, uc)
	row, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(svc.Ingest.uploadPartPath(row), svc.Ingest.uploadFinalPath(row)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Ingest.AppendUploadData(ctx, uc, up.ID, row.SizeBytes, bytes.NewReader(nil)); err != nil {
		t.Fatalf("an empty write at the end = %v, want it answered as is", err)
	}
	if _, err := svc.Ingest.AppendUploadData(ctx, uc, up.ID, row.SizeBytes, bytes.NewReader([]byte{1})); KindOf(err) != KindInvalid {
		t.Fatalf("a byte past the end = %v, want it refused", err)
	}
	if _, err := os.Stat(svc.Ingest.uploadPartPath(row)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a part file is back: %v", err)
	}
	got, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID)
	if err != nil || (got.State != uploadStaged && got.State != uploadImported) {
		t.Fatalf("the complete after = %+v, %v; want it settled from the promoted file", got, err)
	}
}

// A dead session whose staged bytes could not be removed keeps its row,
// expired, so the janitor removes them later: without the row nothing
// would ever find them.
func TestADeadSessionsBytesThatWouldNotGoAreLeftToTheJanitor(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes what a folder's mode forbids")
	}
	ctx, svc, uc := uploadFixture(t)
	data := []byte("bytes that a declared checksum does not describe")
	up, err := svc.Ingest.CreateUpload(ctx, uc, UploadCreateParams{
		FileName: "dead.flac", SizeBytes: int64(len(data)), MediaType: "music",
		SHA256: strings.Repeat("0", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Ingest.AppendUploadData(ctx, uc, up.ID, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(svc.Ingest.stagingDir, up.ID)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("complete = %v, want the checksum refused", err)
	}
	row, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatalf("the row went with its bytes still there: %v", err)
	}
	if row.ExpiresAtNS > time.Now().UnixNano() {
		t.Fatalf("row expires at %d, want it expired for the janitor", row.ExpiresAtNS)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	svc.Ingest.DrainExpiredUploads(ctx)
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the janitor left the bytes: %v", err)
	}
}

// Two completes of one session never run at once: the second hears the
// first is still at it, and nothing of the session is touched.
func TestAnOverlappingCompleteIsToldToWait(t *testing.T) {
	ctx, svc, uc := uploadFixture(t)
	up := receivedUpload(t, ctx, svc, uc)
	svc.Ingest.completing.Store(up.ID, struct{}{})
	if _, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID); KindOf(err) != KindConflict {
		t.Fatalf("overlapping complete = %v, want a conflict", err)
	}
	row, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatalf("the session is gone: %v", err)
	}
	if _, err := os.Stat(svc.Ingest.uploadPartPath(row)); err != nil {
		t.Fatalf("the received bytes are gone: %v", err)
	}
}

// A seal can run longer than a session may go quiet, and no bytes arrive
// to show for it: the session reads as live until the seal ends, and the
// seal holds no append up meanwhile.
func TestASessionIsNotIdleWhileItsSealRuns(t *testing.T) {
	ctx, svc, uc := uploadFixture(t)
	up := receivedUpload(t, ctx, svc, uc)
	// The last bytes were ten minutes ago.
	if moved, err := svc.db.AdvanceUploadReceived(ctx, up.ID, up.SizeBytes, up.SizeBytes,
		time.Now().Add(-10*time.Minute).UnixNano()); err != nil || !moved {
		t.Fatalf("backdating = (%v, %v)", moved, err)
	}
	idle := func() time.Duration {
		t.Helper()
		got, err := svc.Ingest.GetUpload(ctx, uc, up.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Idle
	}

	// Parked at the seal's duplicate check, which follows its checksum,
	// parse and promotion.
	reached, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	var once sync.Once
	svc.Ingest.planUnitHook = func(ctx context.Context, files []waxbin.AcquiredFile, kind model.Kind, meta waxbin.AcquiredMeta) (*waxbin.AcquiredUnitResult, error) {
		once.Do(func() {
			close(reached)
			<-release
		})
		return svc.lib.ImportAcquiredUnit(ctx, files, kind, meta)
	}
	done := make(chan error, 1)
	go func() {
		_, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID)
		done <- err
	}()
	select {
	case <-reached:
	case err := <-done:
		t.Fatalf("the seal ended before its duplicate check: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the seal never reached its duplicate check")
	}
	if got := idle(); got != 0 {
		t.Errorf("idle %v while the seal runs, want none", got)
	}

	// A seal takes no turn: an append to the complete session is answered.
	turn, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if _, err := svc.Ingest.AppendUploadData(turn, uc, up.ID, up.SizeBytes, bytes.NewReader(nil)); err != nil {
		t.Errorf("an append during the seal = %v, want it answered", err)
	}

	letGo()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := idle(); got < 10*time.Minute {
		t.Errorf("idle %v after the seal ended, want the ten minutes since the last bytes", got)
	}
	if svc.Ingest.appendLocks.live(up.ID) {
		t.Error("the session still reads as live after its seal ended")
	}
	if n := len(svc.Ingest.appendLocks.entries); n != 0 {
		t.Errorf("%d lock entries left behind", n)
	}
}

// A session a complete is still working on is not discarded under it:
// the complete would go on to open a review entry for bytes already gone.
func TestASessionStillCompletingIsNotDiscarded(t *testing.T) {
	ctx, svc, uc := uploadFixture(t)
	up := receivedUpload(t, ctx, svc, uc)
	svc.Ingest.completing.Store(up.ID, struct{}{})
	if err := svc.Ingest.DeleteUpload(ctx, uc, up.ID); KindOf(err) != KindConflict {
		t.Fatalf("discard during a complete = %v, want a conflict", err)
	}
	row, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatalf("the session is gone: %v", err)
	}
	if _, err := os.Stat(svc.Ingest.uploadPartPath(row)); err != nil {
		t.Fatalf("the received bytes are gone: %v", err)
	}
}

// A discard reads the session as a complete that finished just before
// it left it: one that imported stays, with what it grants its
// uploader, and one that opened an entry takes the entry with it.
func TestADiscardReadsWhatAJustFinishedCompleteLeft(t *testing.T) {
	for _, identify := range []bool{false, true} {
		t.Run(fmt.Sprintf("identify %v", identify), func(t *testing.T) {
			ctx, svc, uc := managedUploadFixture(t)
			up := receivedUploadAsking(t, ctx, svc, uc, identify)
			var entryID string
			svc.Ingest.discardReadHook = func() {
				svc.Ingest.discardReadHook = nil
				done, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID)
				if err != nil {
					t.Error(err)
				}
				entryID = done.ReviewEntryID
			}
			err := svc.Ingest.DeleteUpload(ctx, uc, up.ID)
			row, rerr := svc.db.UploadByID(ctx, up.ID)
			if !identify {
				if KindOf(err) != KindConflict || rerr != nil || row.ItemPID == "" {
					t.Fatalf("discard of a session that imported = %v; row %+v, %v; want a conflict and the session kept", err, row, rerr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if e, err := svc.db.ReviewEntryByID(ctx, entryID); err != nil || e.Status == reviewPending {
				t.Fatalf("the session's entry after the discard = %+v, %v; want it gone with the session", e, err)
			}
		})
	}
}

// The janitor reads an expired session as it is when it claims it, so
// an entry a complete opened since its listing is one it waits on while
// a decision holds it.
func TestTheJanitorLeavesAnEntryADecisionHolds(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	up := receivedUploadAsking(t, ctx, svc, uc, true)
	listed, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	done, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	release, ok := svc.Ingest.claimEntry(done.ReviewEntryID)
	if !ok {
		t.Fatal("the entry is already claimed")
	}
	defer release()
	if svc.Ingest.drainExpiredUpload(ctx, listed) {
		t.Fatal("the janitor reclaimed a session whose entry a decision holds")
	}
	e, err := svc.db.ReviewEntryByID(ctx, done.ReviewEntryID)
	if err != nil || e.Status != reviewPending {
		t.Fatalf("entry = %+v, %v; want it still pending", e, err)
	}
	stagedStill(t, ctx, svc, up.ID)
}

// A skipped upload whose staged file expires reads discarded once the
// janitor reclaims it, as an undecided one does: nothing is left to
// reopen.
func TestTheJanitorDiscardsASkippedEntryItReclaims(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	up, id := pendingUploadEntry(t, ctx, svc, uc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "skip", "", "", false); err != nil {
		t.Fatal(err)
	}
	row, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	row.ExpiresAtNS = 1
	if err := svc.db.UpdateUpload(ctx, row); err != nil {
		t.Fatal(err)
	}
	if !svc.Ingest.drainExpiredUpload(ctx, row) {
		t.Fatal("the janitor did not reclaim the expired session")
	}
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if e.Status != reviewDiscarded || e.DecidedBy != "" {
		t.Fatalf("entry = %s decided by %q, want discarded by nobody", e.Status, e.DecidedBy)
	}
	if _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); KindOf(err) != KindConflict {
		t.Errorf("reopening a discarded entry = %v, want a conflict", err)
	}
}

// Only bytes that do not read as audio end a session; a request that
// went away or a disk that did not answer says nothing about them.
func TestOnlyUnreadableBytesEndASession(t *testing.T) {
	live := context.Background()
	gone, cancel := context.WithCancel(live)
	cancel()
	for _, c := range []struct {
		name string
		ctx  context.Context
		err  error
		dead bool
	}{
		{"not audio", live, fmt.Errorf("%w: could not identify", waxerr.ErrUnsupportedFormat), true},
		{"damaged", live, fmt.Errorf("%w: bad frame", waxerr.ErrInvalidData), true},
		{"request gone", gone, context.Canceled, false},
		{"request gone mid-parse", gone, fmt.Errorf("%w: bad frame", waxerr.ErrInvalidData), false},
		{"file missing", live, &fs.PathError{Op: "open", Path: filepath.Join("x", "a.part"), Err: fs.ErrNotExist}, false},
		{"disk error", live, &fs.PathError{Op: "read", Path: "a.part", Err: errors.New("input/output error")}, false},
	} {
		if got := unreadableUpload(c.ctx, c.err); got != c.dead {
			t.Errorf("%s: unreadableUpload = %v, want %v", c.name, got, c.dead)
		}
	}
}

// A complete runs fpcalc once per file: the one -raw read serves both the
// catalog's comparison and the compressed form AcoustID takes.
func TestACompleteRunsFpcalcOnce(t *testing.T) {
	ctx, svc, uc := uploadFixture(t)
	bin, calls := testfpcalc.WriteLogging(t, testfpcalc.Raw(2, 30), "", 0)
	svc.Ingest.fpcalcPath = bin
	up := receivedUpload(t, ctx, svc, uc)
	if _, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	runs := strings.Split(strings.TrimSpace(string(log)), "\n")
	if len(runs) != 1 || !strings.Contains(runs[0], "-raw") {
		t.Fatalf("fpcalc runs:\n%s\nwant one run, with -raw", log)
	}
}

// A complete whose fpcalc never finishes gives up on the fingerprint
// after a while, rather than holding the session, and every retry of
// it, for good.
func TestAHungFpcalcDoesNotHoldACompleteForever(t *testing.T) {
	ctx, svc, uc := uploadFixture(t)
	svc.Ingest.fpcalcPath = testfpcalc.WriteHanging(t)
	svc.Ingest.fpcalcTimeout = 200 * time.Millisecond
	up := receivedUpload(t, ctx, svc, uc)
	start := time.Now()
	if _, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("the complete waited %v on a hung fpcalc", took)
	}
}

// Work detached from the client that asked for it outlives the client,
// and still ends with the server.
func TestUntilShutdownOutlivesTheCallerButNotTheServer(t *testing.T) {
	server, stop := context.WithCancel(context.Background())
	defer stop()
	l := bareLibrary(&core{})
	l.procCtx = server
	caller, hangUp := context.WithCancel(context.Background())
	ctx, cancel := l.untilShutdown(caller)
	defer cancel()
	hangUp()
	if ctx.Err() != nil {
		t.Fatal("the work ended with its caller")
	}
	stop()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the work outlived the server")
	}
}

// A decided album is planned once, as one unit: every file's audio is
// hashed once, and the plan sees the files beside each other.
func TestADecidedUnitIsPlannedOnce(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnit(t, ctx, svc, uc, unitTrack(t, dir, "once-1", "Once One", "1"),
		unitTrack(t, dir, "once-2", "Once Two", "2"), unitTrack(t, dir, "once-3", "Once Three", "3"))
	plans := 0
	svc.Ingest.planUnitHook = func(ctx context.Context, files []waxbin.AcquiredFile, kind model.Kind, meta waxbin.AcquiredMeta) (*waxbin.AcquiredUnitResult, error) {
		plans++
		return svc.lib.ImportAcquiredUnit(ctx, files, kind, meta)
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", false); err != nil {
		t.Fatal(err)
	}
	if plans != 1 {
		t.Fatalf("the decision planned %d times, want its unit once", plans)
	}
}

// managedUploadFixture is uploadFixture with a managed library, where a
// decided upload's files go, and any other roots named.
func managedUploadFixture(t *testing.T, others ...Root) (context.Context, *Library, *UserCtx) {
	t.Helper()
	return managedUploadFixtureWith(t, nil, others...)
}

// managedUploadFixtureWith is managedUploadFixture with the service's
// configuration adjusted by with.
func managedUploadFixtureWith(t *testing.T, with func(*Config), others ...Root) (context.Context, *Library, *UserCtx) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dataDir := t.TempDir()
	store, err := wdb.Open(ctx, filepath.Join(dataDir, "waxdeck.db"))
	if err != nil {
		t.Fatal(err)
	}
	group := supervise.NewGroup(log)
	roots := append([]Root{{Name: "lib", Path: t.TempDir(), Managed: true}}, others...)
	cfg := Config{DataDir: dataDir, Roots: roots, Logger: log}
	if with != nil {
		with(&cfg)
	}
	svc, err := Open(ctx, cfg, store, group)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		group.Wait()
		svc.Close()
		store.Close()
	})
	acct, err := svc.Identity.CreateAccount(ctx, AccountCreate{Username: "admin", Password: "correct-horse", Roles: []string{"admin"}})
	if err != nil {
		t.Fatal(err)
	}
	uc, err := svc.Grants.UserCtxFor(ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, svc, uc
}

// pendingUploadEntry completes an upload that asks to be identified, so
// its review entry waits for a decision, and answers the entry's id.
func pendingUploadEntry(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) (UploadDTO, string) {
	t.Helper()
	up := receivedUploadAsking(t, ctx, svc, uc, true)
	if _, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID); err != nil {
		t.Fatal(err)
	}
	row, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.ReviewEntryID == "" {
		t.Fatal("the completed upload opened no review entry")
	}
	return up, row.ReviewEntryID
}
