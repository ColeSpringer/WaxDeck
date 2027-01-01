package service

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxdeck/fixtures"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

// notForKids is the rule an account in these tests is kept from songs by.
var notForKids = TagRule{Key: "KIDS", Value: "no"}

// newAdvisoryFixture is a scanned library whose files carry the
// ITUNESADVISORY tag the way real encoders write it, so the flag travels
// the whole scan path rather than being injected through the editor. The
// file of "Flagged" carries what notForKids denies as well.
func newAdvisoryFixture(t *testing.T) (context.Context, *Library, *UserCtx) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	track := func(name, title, advisory string, d time.Duration) fixtures.Spec {
		tags := map[string]string{
			"TITLE":  title,
			"ARTIST": "Advisory Ensemble",
			"ALBUM":  "Sticker Season",
		}
		if advisory != "" {
			tags["ITUNESADVISORY"] = advisory
		}
		if title == "Flagged" {
			tags[notForKids.Key] = notForKids.Value
		}
		return fixtures.Spec{Name: name, Codec: fixtures.CodecFLAC, Duration: d, Tags: tags}
	}
	libDir := t.TempDir()
	if _, err := fixtures.Generate(libDir,
		track("flagged", "Flagged", "1", 2*time.Second),
		track("legacy", "Legacy Sticker", "4", 2500*time.Millisecond),
		track("declared-clean", "Declared Clean", "2", 3*time.Second),
		track("unsaid", "Unsaid", "", 3500*time.Millisecond),
	); err != nil {
		t.Fatalf("generating fixtures: %v", err)
	}

	dataDir := t.TempDir()
	store, err := wdb.Open(ctx, filepath.Join(dataDir, "waxdeck.db"))
	if err != nil {
		t.Fatal(err)
	}
	group := supervise.NewGroup(log)
	svc, err := Open(ctx, Config{
		DataDir: dataDir,
		Roots:   []Root{{Name: "lib", Path: libDir}},
		Logger:  log,
	}, store, group)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		group.Wait()
		svc.Close()
		store.Close()
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatalf("scanning fixture library: %v", err)
	}

	acct, err := svc.Identity.CreateAccount(ctx, AccountCreate{
		Username: "admin", Password: "correct-horse", Roles: []string{"admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	uc, err := svc.Grants.UserCtxFor(ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, svc, uc
}

// TestTrackFactsCarryTheAdvisory pins the advisory contract the Subsonic
// emission rides on: ITUNESADVISORY "1" and the legacy "4" mark a track
// explicit, "2" is clean, and an edit of the field reaches the facts once
// the change feed consumes it - the cached sweep keys on the feed
// position, so an edit that failed to move it would serve a stale
// advisory forever.
func TestTrackFactsCarryTheAdvisory(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newAdvisoryFixture(t)

	rows, err := svc.Reads.TrackFacts(ctx, uc)
	if err != nil {
		t.Fatalf("TrackFacts: %v", err)
	}
	want := map[string]string{
		"Flagged": AdvisoryExplicit, "Legacy Sticker": AdvisoryExplicit,
		"Declared Clean": AdvisoryClean, "Unsaid": "",
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %d, want the %d fixture tracks", len(rows), len(want))
	}
	var unsaidPID string
	for _, tr := range rows {
		says, ok := want[tr.Title]
		if !ok {
			t.Fatalf("unexpected fixture track %q", tr.Title)
		}
		if tr.Advisory != says {
			t.Errorf("%q advisory = %q, want %q", tr.Title, tr.Advisory, says)
		}
		if tr.Title == "Unsaid" {
			unsaidPID = tr.PID
		}
	}

	if _, err := svc.Editor.EditItemMetadata(ctx, uc, unsaidPID, map[string]string{"explicit": "true"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatalf("marking through the editor: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		rows, err := svc.Reads.TrackFacts(ctx, uc)
		if err != nil {
			t.Fatalf("TrackFacts after the edit: %v", err)
		}
		flagged := false
		for _, tr := range rows {
			if tr.PID == unsaidPID {
				flagged = tr.Advisory == AdvisoryExplicit
			}
		}
		if flagged {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the editor-set advisory never reached the facts sweep")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestTrackFactsCarryContentRules: an account must not receive the
// tracks its content rules hide, by a tag rule or by the explicit content
// it lacks - the compatibility surface's browse verbs all render this
// sweep. The admin call ahead of it seeds the shared cache, so the
// restricted rows also prove a narrowed sweep is never served from (or
// published to) that entry.
func TestTrackFactsCarryContentRules(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newAdvisoryFixture(t)

	if _, err := svc.Reads.TrackFacts(ctx, uc); err != nil {
		t.Fatalf("seeding the unrestricted cache: %v", err)
	}

	for _, tc := range []struct {
		name string
		uc   *UserCtx
		want []string
	}{
		// The rule hides what its author wrote, not what says explicit.
		{"tag rule", &UserCtx{Explicit: true, TagDeny: []TagRule{notForKids}}, []string{"Declared Clean", "Legacy Sticker", "Unsaid"}},
		{"no explicit content", &UserCtx{}, []string{"Declared Clean", "Unsaid"}},
	} {
		tc.uc.ID, tc.uc.CatalogPID, tc.uc.AllLibraries = uc.ID, uc.CatalogPID, true
		rows, err := svc.Reads.TrackFacts(ctx, tc.uc)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var got []string
		for _, tr := range rows {
			got = append(got, tr.Title)
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: sweep = %v, want %v", tc.name, got, tc.want)
		}
	}

	// The narrowed sweep must not have poisoned the shared entry.
	rows, err := svc.Reads.TrackFacts(ctx, uc)
	if err != nil {
		t.Fatalf("unrestricted TrackFacts after the restricted one: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("unrestricted rows = %d after a restricted sweep, want 4", len(rows))
	}
}
