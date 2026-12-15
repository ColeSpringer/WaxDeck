package service

import (
	"context"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/oklog/ulid/v2"
)

// marksFixture is the catalog fixture plus a second account, whose marks
// must never show up in the first one's reads.
func marksFixture(t *testing.T) (context.Context, *Library, *UserCtx, *UserCtx) {
	t.Helper()
	ctx, svc, admin := newCatalogFixture(t)
	acct, err := svc.Identity.CreateAccount(ctx, AccountCreate{Username: "other", Password: "correct-horse-2"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.Grants.UserCtxFor(ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, svc, admin, other
}

func fixtureEntityPIDs(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) (album, artist string) {
	t.Helper()
	res, err := svc.Reads.Search(ctx, uc, "Signal Garden", 10)
	if err != nil || len(res.Albums) == 0 {
		t.Fatalf("fixture album not found: %+v (%v)", res, err)
	}
	res2, err := svc.Reads.Search(ctx, uc, "Test Ensemble", 10)
	if err != nil || len(res2.Artists) == 0 {
		t.Fatalf("fixture artist not found: %+v (%v)", res2, err)
	}
	return res.Albums[0].PID, res2.Artists[0].PID
}

func TestItemMarksAreTheCallersOwnInOneBatch(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, other := marksFixture(t)
	starred, _ := fixtureTrackPID(t, ctx, svc, uc, "Amber Waves")
	rated, _ := fixtureTrackPID(t, ctx, svc, uc, "Basalt Steps")
	played, _ := fixtureTrackPID(t, ctx, svc, uc, "Cobalt Sky")
	untouched, _ := fixtureTrackPID(t, ctx, svc, uc, "Delta Groove")

	before := time.Now().Add(-time.Second)
	if _, err := svc.Playback.SetStar(ctx, uc, starred, true, nil); err != nil {
		t.Fatal(err)
	}
	r := 80
	if _, err := svc.Playback.SetRating(ctx, uc, rated, &r, nil); err != nil {
		t.Fatal(err)
	}
	if res, err := svc.Playback.IngestListens(ctx, uc, []ListenSession{{
		SessionID: "m-1", PID: played, StartedAt: time.Now().UTC(), MsPlayed: 3000, Finished: true,
	}}); err != nil || res.Accepted != 1 {
		t.Fatalf("ingest = %+v (%v)", res, err)
	}

	marks, err := svc.Reads.ItemMarks(ctx, uc, []string{starred, rated, played, untouched, "nonsense", starred})
	if err != nil {
		t.Fatal(err)
	}
	if m := marks[starred]; m.StarredAt.Before(before) || m.Rating != nil {
		t.Errorf("starred track mark = %+v, want a star time and no rating", m)
	}
	if m := marks[rated]; m.Rating == nil || *m.Rating != 80 || !m.StarredAt.IsZero() {
		t.Errorf("rated track mark = %+v, want rating 80 and no star", m)
	}
	if m := marks[played]; m.PlayCount != 1 || m.LastPlayedAt.Before(before) {
		t.Errorf("played track mark = %+v, want one play just now", m)
	}
	if m, ok := marks[untouched]; ok {
		t.Errorf("untouched track carries a mark: %+v", m)
	}

	theirs, err := svc.Reads.ItemMarks(ctx, other, []string{starred, rated, played})
	if err != nil {
		t.Fatal(err)
	}
	if len(theirs) != 0 {
		t.Errorf("another account reads %+v, want none of the first one's marks", theirs)
	}
}

// Stars and ratings come for any number of entities, the caller's own,
// and a rating written is read back at once.
func TestEntityMarksStarsAndRatings(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, other := marksFixture(t)
	album, artist := fixtureEntityPIDs(t, ctx, svc, uc)

	before := time.Now().Add(-time.Second)
	if _, err := svc.Identity.SetEntityStar(ctx, uc, album, true, nil); err != nil {
		t.Fatal(err)
	}
	r := 60
	if _, err := svc.Identity.SetEntityRating(ctx, uc, artist, &r, nil); err != nil {
		t.Fatal(err)
	}

	marks, err := svc.Reads.EntityMarks(ctx, uc, []string{album, artist, "nonsense", "tr-" + ulid.Make().String()})
	if err != nil {
		t.Fatal(err)
	}
	if m := marks[album]; m.StarredAt.Before(before) || m.Rating != nil {
		t.Errorf("starred album mark = %+v, want a star time and no rating", m)
	}
	if m := marks[artist]; m.Rating == nil || *m.Rating != 60 || !m.StarredAt.IsZero() {
		t.Errorf("rated artist mark = %+v, want rating 60 and no star", m)
	}

	// A response naming a whole library of artists and albums carries
	// their ratings too, and a rating just written.
	many := []string{artist, album}
	for len(many) <= 2000 {
		many = append(many, "ar-"+ulid.Make().String())
	}
	r = 40
	if _, err := svc.Identity.SetEntityRating(ctx, uc, artist, &r, nil); err != nil {
		t.Fatal(err)
	}
	all, err := svc.Reads.EntityMarks(ctx, uc, many)
	if err != nil {
		t.Fatal(err)
	}
	if m := all[artist]; m.Rating == nil || *m.Rating != 40 || all[album].StarredAt.IsZero() {
		t.Errorf("a request naming %d entities = artist %+v album %+v, want the new rating 40 and the star", len(many), m, all[album])
	}

	theirs, err := svc.Reads.EntityMarks(ctx, other, []string{album, artist})
	if err != nil {
		t.Fatal(err)
	}
	if len(theirs) != 0 {
		t.Errorf("another account reads %+v, want none of the first one's marks", theirs)
	}
}

// twoAlbumFixture is the catalog fixture plus a second album by the same
// artist, for merging one into the other.
func twoAlbumFixture(t *testing.T) (context.Context, *Library, *UserCtx, string, string) {
	t.Helper()
	ctx, svc, uc := newCatalogFixtureWith(t, catalogFixtureOptions{extra: func(t *testing.T, dir string) {
		if _, err := fixtures.Generate(dir, fixtures.Spec{Name: "echo", Codec: fixtures.CodecFLAC, Duration: time.Second,
			Tags: map[string]string{"TITLE": "Echo Field", "ARTIST": "Test Ensemble", "ALBUM": "Signal Gardens"}}); err != nil {
			t.Fatal(err)
		}
	}})
	find := func(name string) string {
		t.Helper()
		res, err := svc.Reads.Search(ctx, uc, name, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, hit := range res.Albums {
			if hit.Title == name {
				return hit.PID
			}
		}
		t.Fatalf("no album %q in %+v", name, res.Albums)
		return ""
	}
	return ctx, svc, uc, find("Signal Garden"), find("Signal Gardens")
}

// A merge moves every user's rating onto the survivor without any write
// of theirs, and the next read answers it there.
func TestEntityRatingsFollowAMerge(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, survivor, loser := twoAlbumFixture(t)

	r := 80
	if _, err := svc.Identity.SetEntityRating(ctx, uc, loser, &r, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Reads.EntityMarks(ctx, uc, []string{survivor, loser}); err != nil || len(got) != 1 ||
		got[loser].Rating == nil || *got[loser].Rating != 80 {
		t.Fatalf("marks = %+v (%v), want the loser at 80", got, err)
	}
	if _, err := svc.Health.MergeDuplicates(ctx, uc, "album", survivor, []string{loser}); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Reads.EntityMarks(ctx, uc, []string{survivor}); err != nil || got[survivor].Rating == nil ||
		*got[survivor].Rating != 80 {
		t.Fatalf("marks after the merge = %+v (%v), want the survivor at 80", got, err)
	}
}

// An entity the catalog no longer holds carries no marks rather than
// failing the read.
func TestEntityMarksOutliveAVanishedEntity(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, _ := marksFixture(t)
	album, _ := fixtureEntityPIDs(t, ctx, svc, uc)
	gone := PrefixAlbum + "-" + ulid.Make().String()
	r := 60
	if _, err := svc.Identity.SetEntityRating(ctx, uc, album, &r, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Identity.SetEntityStar(ctx, uc, album, true, nil); err != nil {
		t.Fatal(err)
	}
	marks, err := svc.Reads.EntityMarks(ctx, uc, []string{album, gone})
	if err != nil {
		t.Fatal(err)
	}
	if m := marks[album]; len(marks) != 1 || m.StarredAt.IsZero() || m.Rating == nil || *m.Rating != 60 {
		t.Errorf("marks = %+v, want the album's star and rating 60 alone", marks)
	}
}

// The starred albums come in one read with their marks, ratings
// included; an album rated and not starred is not among them.
func TestStarredAlbumMarksCarryTheirRatings(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, starred, rated := twoAlbumFixture(t)
	r := 80
	if _, err := svc.Identity.SetEntityStar(ctx, uc, starred, true, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Identity.SetEntityRating(ctx, uc, starred, &r, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Identity.SetEntityRating(ctx, uc, rated, &r, nil); err != nil {
		t.Fatal(err)
	}
	order, marks, err := svc.Reads.StarredAlbumMarks(ctx, uc)
	if err != nil {
		t.Fatal(err)
	}
	m := marks[starred]
	if len(order) != 1 || order[0] != starred || m.StarredAt.IsZero() || m.Rating == nil || *m.Rating != 80 {
		t.Fatalf("starred albums = %v %+v, want %s alone, starred and rated 80", order, marks, starred)
	}
}

// The rated albums come in one read, best first, with their marks, stars
// included; an album whose rating is cleared leaves the list.
func TestRatedAlbumMarksRankTheirRatings(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, first, second := twoAlbumFixture(t)
	for _, w := range []struct {
		pid    string
		rating int
	}{{second, 80}, {first, 60}} {
		r := w.rating
		if _, err := svc.Identity.SetEntityRating(ctx, uc, w.pid, &r, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Identity.SetEntityStar(ctx, uc, first, true, nil); err != nil {
		t.Fatal(err)
	}
	order, marks, err := svc.Reads.RatedAlbumMarks(ctx, uc)
	if err != nil {
		t.Fatal(err)
	}
	if len(order) != 2 || order[0] != second || order[1] != first {
		t.Fatalf("rated albums = %v, want %s then %s", order, second, first)
	}
	if m := marks[first]; m.Rating == nil || *m.Rating != 60 || m.StarredAt.IsZero() {
		t.Errorf("%s = %+v, want rated 60 and starred", first, m)
	}
	if _, err := svc.Identity.SetEntityRating(ctx, uc, second, nil, nil); err != nil {
		t.Fatal(err)
	}
	if order, _, err := svc.Reads.RatedAlbumMarks(ctx, uc); err != nil || len(order) != 1 || order[0] != first {
		t.Fatalf("rated albums after clearing one = %v (%v), want %s alone", order, err, first)
	}
}
