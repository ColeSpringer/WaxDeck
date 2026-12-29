package service

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// stagedSingle uploads one file tagged with title and artists, ARTIST
// repeated for several as a download carries an Art Track's, and makes
// its entry a music acquisition whose identification found nothing,
// offering suggested, with override as its last search. Every one carries
// the same audio.
func stagedSingle(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, title string, artists []string, suggested, override *reviewOverride) string {
	t.Helper()
	return stagedRecording(t, ctx, svc, uc, "single", title, artists, suggested, override)
}

// stagedRecording is stagedSingle with the audio recording names, so two
// downloads of different recordings stay two items.
func stagedRecording(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, recording, title string, artists []string, suggested, override *reviewOverride) string {
	t.Helper()
	paths, err := fixtures.Generate(t.TempDir(), fixtures.Spec{
		Name: recording, Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": title, "ARTIST": artists[0]},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(artists) > 1 {
		doc, err := waxlabel.ParseFile(ctx, paths[0])
		if err != nil {
			t.Fatal(err)
		}
		ed := doc.Edit()
		ed.Set(tag.Artist, artists...)
		plan, err := ed.Prepare()
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := plan.Execute(ctx, waxlabel.SaveBack()); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	identify := true
	up, err := svc.Ingest.CreateUpload(ctx, uc, UploadCreateParams{
		FileName: "single.flac", SizeBytes: int64(len(data)), MediaType: "music", Identify: &identify,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Ingest.AppendUploadData(ctx, uc, up.ID, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	done, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	e, err := svc.db.ReviewEntryByID(ctx, done.ReviewEntryID)
	if err != nil {
		t.Fatal(err)
	}
	var p reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &p); err != nil {
		t.Fatal(err)
	}
	p.Suggested, p.Override = suggested, override
	e.Origin, e.Identifying, e.Payload = reviewOriginAcquire, false, marshalJSON(p)
	if err := svc.db.UpdateReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
	return e.ID
}

// entryItem reads the item an entry's first file landed as.
func entryItem(t *testing.T, ctx context.Context, svc *Library, id string) *model.ItemView {
	t.Helper()
	_, p := decidedEntry(t, ctx, svc, id)
	if len(p.Tracks) == 0 || p.Tracks[0].PID == "" {
		t.Fatalf("entry %s has no landed track: %+v", id, p.Tracks)
	}
	it, err := svc.lib.Get(ctx, model.PID(p.Tracks[0].PID))
	if err != nil {
		t.Fatal(err)
	}
	return it
}

// The name a decision files a download under is, field by field, what the
// last search searched and otherwise the parse. An album searched for is
// no part of it.
func TestASearchedFieldWinsOverTheParse(t *testing.T) {
	t.Parallel()
	parse := &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}
	for _, c := range []struct {
		name          string
		searched      *reviewOverride
		artist, title string
	}{
		{"a searched artist", &reviewOverride{Artist: "Nasir Jones"}, "Nasir Jones", "How Ya Livin'"},
		{"a searched title", &reviewOverride{Title: "How Ya Livin' (Remix)"}, "Nas", "How Ya Livin' (Remix)"},
		{"a searched album", &reviewOverride{Album: "Nastradamus"}, "Nas", "How Ya Livin'"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			id := stagedSingle(t, ctx, svc, uc, "Nas - How Ya Livin' (Official Video)", []string{"Blue Room Records"}, parse, c.searched)
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", new(true)); err != nil {
				t.Fatal(err)
			}
			if it := entryItem(t, ctx, svc, id); it.Artist != c.artist || it.Title != c.title {
				t.Errorf("filed as %q by %q, want %q by %q", it.Title, it.Artist, c.title, c.artist)
			}
		})
	}
}

// The preview runs the rule the write runs: for each way a download can
// already credit the suggested artist, what the detail says the track will
// read, staged and once landed, is what the decision writes.
func TestThePreviewIsWhatTheDecisionWrites(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		artists   []string
		title     string
		suggested reviewOverride
		want      ReviewNameDTO
	}{
		{"joined with a comma", []string{"Artist A, Artist B"}, "Song (Official Audio)",
			reviewOverride{Artist: "artist b", Title: "Song"}, ReviewNameDTO{Artist: "Artist A, Artist B", Title: "Song"}},
		{"credited in a repeated artist", []string{"Artist C", "Artist D"}, "Song",
			reviewOverride{Artist: "Artist D", Title: "Song"}, ReviewNameDTO{Artist: "Artist C, Artist D", Title: "Song"}},
		{"an uncredited channel", []string{"Some Channel"}, "Song",
			reviewOverride{Artist: "Someone Else", Title: "Song"}, ReviewNameDTO{Artist: "Someone Else", Title: "Song"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			id := stagedSingle(t, ctx, svc, uc, c.title, c.artists, &c.suggested, nil)
			staged, err := svc.Ingest.GetReviewEntry(ctx, uc, id)
			if err != nil {
				t.Fatal(err)
			}
			if staged.SuggestedName == nil || *staged.SuggestedName != c.want {
				t.Errorf("staged preview = %+v, want %+v", staged.SuggestedName, c.want)
			}
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", new(true)); err != nil {
				t.Fatal(err)
			}
			if it := entryItem(t, ctx, svc, id); it.Artist != c.want.Artist || it.Title != c.want.Title {
				t.Errorf("written = %q by %q, want %+v", it.Title, it.Artist, c.want)
			}
			landed, err := svc.Ingest.GetReviewEntry(ctx, uc, id)
			if err != nil {
				t.Fatal(err)
			}
			if landed.SuggestedName == nil || *landed.SuggestedName != c.want {
				t.Errorf("landed preview = %+v, want %+v", landed.SuggestedName, c.want)
			}
			if landed.FiledName == nil || *landed.FiledName != c.want {
				t.Errorf("filed name = %+v, want %+v", landed.FiledName, c.want)
			}
		})
	}
}

// A decision that files under the suggestion records the name it filed the
// track under, even when nothing needed writing, so the decided entry
// names its chosen row. An unofficial one files under it unless the flag
// is false. One that did not use it records none, and an import as an
// audiobook writes none and records none.
func TestADecisionRecordsTheNameItFiledUnder(t *testing.T) {
	t.Parallel()
	const raw = "Nas - How Ya Livin' (Official Video)"
	suggested := &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}
	named := &ReviewNameDTO{Artist: "Nas", Title: "How Ya Livin'"}
	for _, c := range []struct {
		name, action, medium string
		title                string
		artist               string
		use                  *bool
		filed                *ReviewNameDTO
		reads                string
	}{
		{"as-is with the suggestion", "as-is", "", raw, "Blue Room Records", new(true), named, "How Ya Livin'"},
		{"unofficial with the suggestion", "unofficial", "", raw, "Blue Room Records", new(true), named, "How Ya Livin'"},
		{"unofficial without the flag", "unofficial", "", raw, "Blue Room Records", nil, named, "How Ya Livin'"},
		{"unofficial with the delivered tags", "unofficial", "", raw, "Blue Room Records", new(false), nil, raw},
		{"as-is reading the name already", "as-is", "", "How Ya Livin'", "Nas", new(true), named, "How Ya Livin'"},
		{"as-is without it", "as-is", "", raw, "Blue Room Records", nil, nil, raw},
		{"as-is with the flag false", "as-is", "", raw, "Blue Room Records", new(false), nil, raw},
		{"an audiobook import", "as-is", "audiobook", raw, "Blue Room Records", new(true), nil, raw},
		{"an audiobook import marked unofficial", "unofficial", "audiobook", raw, "Blue Room Records", nil, nil, raw},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			id := stagedSingle(t, ctx, svc, uc, c.title, []string{c.artist}, suggested, nil)
			if d, err := svc.Ingest.GetReviewEntry(ctx, uc, id); err != nil || d.FiledName != nil {
				t.Fatalf("pending filed name = %+v, %v; want none", d.FiledName, err)
			}
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, c.action, "", c.medium, c.use); err != nil {
				t.Fatal(err)
			}
			d, err := svc.Ingest.GetReviewEntry(ctx, uc, id)
			if err != nil {
				t.Fatal(err)
			}
			if (d.FiledName == nil) != (c.filed == nil) || (c.filed != nil && *d.FiledName != *c.filed) {
				t.Errorf("filed name = %+v, want %+v", d.FiledName, c.filed)
			}
			if it := entryItem(t, ctx, svc, id); it.Title != c.reads {
				t.Errorf("track title = %q, want %q", it.Title, c.reads)
			}
		})
	}
}

// An unofficial decision on a download that offers a suggestion files it
// under the suggested name where the flag is true or absent, a searched
// field winning, and marks it: a bulk decision sends no flag.
func TestUnofficialFilesADownloadUnderItsSuggestedName(t *testing.T) {
	t.Parallel()
	const raw = "Nas - How Ya Livin' (Official Video)"
	want := ReviewNameDTO{Artist: "Nasir Jones", Title: "How Ya Livin'"}
	for _, use := range []*bool{nil, new(true)} {
		name := "without the flag"
		if use != nil {
			name = "with the flag"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			id := stagedSingle(t, ctx, svc, uc, raw, []string{"Blue Room Records"},
				&reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, &reviewOverride{Artist: "Nasir Jones"})
			got, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "unofficial", "", "", use)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != reviewUnofficial || !got.Revertible {
				t.Errorf("decided entry = %s (revertible %v), want unofficial and revertible", got.Status, got.Revertible)
			}
			it := entryItem(t, ctx, svc, id)
			if it.Artist != want.Artist || it.Title != want.Title {
				t.Errorf("filed as %q by %q, want %+v", it.Title, it.Artist, want)
			}
			if values, locked := releaseStatus(t, ctx, svc, it.PID); !slices.Equal(values, []string{releaseStatusUnofficial}) || !locked {
				t.Errorf("mark = %q (locked %v), want it set and locked", values, locked)
			}
			d, err := svc.Ingest.GetReviewEntry(ctx, uc, id)
			if err != nil {
				t.Fatal(err)
			}
			if d.FiledName == nil || *d.FiledName != want {
				t.Errorf("filed name = %+v, want %+v", d.FiledName, want)
			}
		})
	}
}

// An unofficial decision sending the flag false marks the download under
// the tags it was delivered with: it records no filed name, and a revert
// takes the mark back.
func TestUnofficialKeepsTheDeliveredTagsWhereAsked(t *testing.T) {
	t.Parallel()
	const raw = "Nas - How Ya Livin' (Official Video)"
	ctx, svc, uc := managedUploadFixture(t)
	id := stagedSingle(t, ctx, svc, uc, raw, []string{"Blue Room Records"},
		&reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
	got, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "unofficial", "", "", new(false))
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != reviewUnofficial || !got.Revertible || got.FiledName != nil {
		t.Errorf("decided entry = %s (revertible %v, filed %+v), want unofficial, revertible and no filed name",
			got.Status, got.Revertible, got.FiledName)
	}
	delivered := func(when string) *model.ItemView {
		it := entryItem(t, ctx, svc, id)
		if it.Artist != "Blue Room Records" || it.Title != raw {
			t.Errorf("%s, the track reads %q by %q, want its delivered tags", when, it.Title, it.Artist)
		}
		return it
	}
	it := delivered("decided")
	if values, locked := releaseStatus(t, ctx, svc, it.PID); !slices.Equal(values, []string{releaseStatusUnofficial}) || !locked {
		t.Errorf("mark = %q (locked %v), want it set and locked", values, locked)
	}
	if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); err != nil {
		t.Fatal(err)
	}
	it = delivered("reverted")
	if values, locked := releaseStatus(t, ctx, svc, it.PID); len(values) != 0 || locked {
		t.Errorf("mark after the revert = %q (locked %v), want none", values, locked)
	}
}

// An entry that offers no suggestion takes the flag either way with an
// unofficial decision, which has no name to file it under.
func TestUnofficialWithNoSuggestionTakesTheFlagEitherWay(t *testing.T) {
	t.Parallel()
	for _, use := range []bool{false, true} {
		t.Run(strconv.FormatBool(use), func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			id := stagedSingle(t, ctx, svc, uc, "Slow Burn", []string{"Nas"}, nil, nil)
			got, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "unofficial", "", "", new(use))
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != reviewUnofficial || got.FiledName != nil {
				t.Errorf("decided entry = %s (filed %+v), want unofficial and no filed name", got.Status, got.FiledName)
			}
			if it := entryItem(t, ctx, svc, id); it.Artist != "Nas" || it.Title != "Slow Burn" {
				t.Errorf("filed as %q by %q, want its own tags", it.Title, it.Artist)
			}
		})
	}
}

// A bulk unofficial decision, which carries no flag, files each download
// under its own suggested name.
func TestABulkUnofficialFilesEachDownloadUnderItsSuggestion(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	wants := map[string]ReviewNameDTO{}
	for _, c := range []struct{ recording, raw, artist, title string }{
		{"first", "Nas - How Ya Livin' (Official Video)", "Nas", "How Ya Livin'"},
		{"second", "Mobb Deep - Shook Ones (Official Video)", "Mobb Deep", "Shook Ones"},
	} {
		id := stagedRecording(t, ctx, svc, uc, c.recording, c.raw, []string{"Blue Room Records"},
			&reviewOverride{Artist: c.artist, Title: c.title}, nil)
		wants[id] = ReviewNameDTO{Artist: c.artist, Title: c.title}
	}
	ids := slices.Sorted(maps.Keys(wants))
	for _, o := range svc.Ingest.DecideReviewBulk(ctx, uc, ids, "unofficial") {
		if !o.OK {
			t.Fatalf("bulk outcome = %+v, want it decided", o)
		}
	}
	for _, id := range ids {
		if it := entryItem(t, ctx, svc, id); it.Artist != wants[id].Artist || it.Title != wants[id].Title {
			t.Errorf("filed as %q by %q, want %+v", it.Title, it.Artist, wants[id])
		}
	}
}

// A download acquired again, which the library already holds, is filed
// under nothing: the decision leaves the held item as it is, so the entry
// records no filed name.
func TestADownloadTheLibraryHoldsRecordsNoFiledName(t *testing.T) {
	t.Parallel()
	const raw = "Nas - How Ya Livin' (Official Video)"
	suggested := &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}
	ctx, svc, uc := managedUploadFixture(t)
	first := stagedSingle(t, ctx, svc, uc, raw, []string{"Blue Room Records"}, suggested, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, first, "as-is", "", "", new(true)); err != nil {
		t.Fatal(err)
	}
	again := stagedSingle(t, ctx, svc, uc, raw, []string{"Blue Room Records"}, suggested, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, again, "as-is", "", "", new(true)); err != nil {
		t.Fatal(err)
	}
	if _, p := decidedEntry(t, ctx, svc, again); len(p.Tracks) != 1 || !p.Tracks[0].heldBefore() {
		t.Fatalf("tracks = %+v, want the one file held before", p.Tracks)
	}
	d, err := svc.Ingest.GetReviewEntry(ctx, uc, again)
	if err != nil {
		t.Fatal(err)
	}
	if d.FiledName != nil {
		t.Errorf("filed name = %+v, want none", d.FiledName)
	}
}

// A suggestion writes as the metadata editor does, without forcing: a
// field already holding the suggested value is left as it is, lock and
// all, and a lock someone set since keeps their value and says so.
func TestASuggestionKeepsALockedHandEdit(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	_, id := pendingUploadEntry(t, ctx, svc, uc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	_, p := decidedEntry(t, ctx, svc, id)
	pid := model.PID(p.Tracks[0].PID)
	e.Kind, e.Origin = reviewKindImport, reviewOriginAcquire
	p.Suggested = &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}
	edit := func(fields map[string]string, lock model.LockChange) {
		t.Helper()
		if err := svc.lib.EditFields(ctx, pid, fields, waxbin.EditOptions{Lock: lock, Force: true}); err != nil {
			t.Fatal(err)
		}
	}
	item := func() *model.ItemView {
		t.Helper()
		it, err := svc.lib.Get(ctx, pid)
		if err != nil {
			t.Fatal(err)
		}
		return it
	}

	edit(map[string]string{"artist": "Nas", "title": "Hand Title"}, model.LockOn)
	warnings := saidWords(svc.Ingest.writeSuggested(ctx, &e, &p, decisionReaders{decider: uc, one: true})).Warnings
	if it := item(); it.Title != "Hand Title" || it.Artist != "Nas" {
		t.Errorf("item = %q by %q, want the locked hand edit kept", it.Title, it.Artist)
	}
	if len(warnings) != 1 || !strings.HasPrefix(warnings[0], filepath.Base(p.Tracks[0].Path)+": ") {
		t.Errorf("warnings = %q, want the file the lock kept named once", warnings)
	}

	// A lock on the title keeps only the title: the artist is its own edit.
	edit(map[string]string{"artist": "Hand Artist"}, model.LockOff)
	warnings = saidWords(svc.Ingest.writeSuggested(ctx, &e, &p, decisionReaders{decider: uc, one: true})).Warnings
	if it := item(); it.Title != "Hand Title" || it.Artist != "Nas" {
		t.Errorf("item = %q by %q, want the locked title kept and the suggested artist written", it.Title, it.Artist)
	}
	if len(warnings) != 1 {
		t.Errorf("warnings = %q, want the locked title's file named once", warnings)
	}

	edit(map[string]string{"title": "Hand Title"}, model.LockOff)
	if warnings := saidWords(svc.Ingest.writeSuggested(ctx, &e, &p, decisionReaders{decider: uc, one: true})).Warnings; len(warnings) != 0 {
		t.Errorf("warnings = %q, want none: the locked artist already reads Nas", warnings)
	}
	if it := item(); it.Title != "How Ya Livin'" || it.Artist != "Nas" {
		t.Errorf("item = %q by %q, want the suggested title", it.Title, it.Artist)
	}
	prov, err := svc.lib.Provenance(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	written := false
	for _, f := range prov {
		if f.Field == "title" {
			written = f.Source == model.SourceUser && f.Locked
		}
	}
	if !written {
		t.Errorf("title provenance = %+v, want a locked user edit", prov)
	}
}

// A suggestion corrects a channel credit and never thins a real one: an
// artist the track already credits, joined or as one of several credits,
// stays as it is, and only a title that differs is written.
func TestASuggestionKeepsEveryCreditedArtist(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	_, id := pendingUploadEntry(t, ctx, svc, uc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	_, p := decidedEntry(t, ctx, svc, id)
	pid := model.PID(p.Tracks[0].PID)
	e.Kind, e.Origin = reviewKindImport, reviewOriginAcquire
	item := func() *model.ItemView {
		t.Helper()
		it, err := svc.lib.Get(ctx, pid)
		if err != nil {
			t.Fatal(err)
		}
		return it
	}

	if err := svc.lib.EditFields(ctx, pid, map[string]string{"artist": "Artist A, Artist B", "title": "Song (Official Audio)"},
		waxbin.EditOptions{Lock: model.LockOff, Force: true}); err != nil {
		t.Fatal(err)
	}
	p.Suggested = &reviewOverride{Artist: "artist b", Title: "Song"}
	if w := saidWords(svc.Ingest.writeSuggested(ctx, &e, &p, decisionReaders{decider: uc, one: true})).Warnings; len(w) != 0 {
		t.Errorf("warnings = %q, want none", w)
	}
	if it := item(); it.Artist != "Artist A, Artist B" || it.Title != "Song" {
		t.Errorf("joined: item = %q by %q, want both artists kept and the suggested title", it.Title, it.Artist)
	}

	if _, _, err := svc.lib.SetCredits(ctx, pid, model.RoleArtist, []string{"Artist C", "Artist D"},
		waxbin.CreditEditOptions{Lock: model.LockOff, Force: true}); err != nil {
		t.Fatal(err)
	}
	before := item().Artist
	p.Suggested = &reviewOverride{Artist: "Artist D", Title: "Song"}
	if w := saidWords(svc.Ingest.writeSuggested(ctx, &e, &p, decisionReaders{decider: uc, one: true})).Warnings; len(w) != 0 {
		t.Errorf("warnings = %q, want none", w)
	}
	if it := item(); it.Artist != before {
		t.Errorf("credits: artist = %q, want %q kept: the suggestion is one of its credits", it.Artist, before)
	}
	credits, err := svc.lib.Credits(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range credits {
		if c.Role == model.RoleArtist {
			names = append(names, c.Name)
		}
	}
	if !slices.Equal(names, []string{"Artist C", "Artist D"}) {
		t.Errorf("artist credits = %q, want both kept", names)
	}

	// An artist the track does not credit is the channel's, and is replaced.
	p.Suggested = &reviewOverride{Artist: "Someone Else", Title: "Song"}
	svc.Ingest.writeSuggested(ctx, &e, &p, decisionReaders{decider: uc, one: true})
	if it := item(); it.Artist != "Someone Else" {
		t.Errorf("uncredited: artist = %q, want the suggestion written", it.Artist)
	}
}

// An import as an audiobook ignores useSuggested, so an entry that
// offers no suggestion is not refused for asking.
func TestAnAudiobookImportIgnoresUseSuggested(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	_, id := pendingUploadEntry(t, ctx, svc, uc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", new(true)); KindOf(err) != KindInvalid {
		t.Fatalf("as music = %v, want invalid: the entry offers no suggestion", err)
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "audiobook", new(true)); err != nil {
		t.Fatalf("as an audiobook = %v, want it to stand", err)
	}
}

// With only the artist typed the title half is derived, as the judged title:
// the search asks for the song alone either way, and the group that names the
// recording is what picks it among the hits.
func TestAHalfTypedOverrideKeepsWhatNamesTheRecording(t *testing.T) {
	tracks := []match.Track{{Tags: map[string]string{
		"ARTIST": "Some Channel", "TITLE": "Band - Song (X Remix) (Official Audio)",
	}}}
	applyQueryOverride(tracks, &reviewOverride{Artist: "The Band"})
	if q := tracks[0].Query; q == nil || q.Artist != "The Band" || q.Title != "Song (X Remix)" {
		t.Fatalf("query = %+v, want the typed artist and the judged title", q)
	}
	untitled := []match.Track{{Tags: map[string]string{"ARTIST": "Band - Topic"}}}
	applyQueryOverride(untitled, &reviewOverride{Album: "An Album"})
	if q := untitled[0].Query; q == nil || q.Artist != "Band" || q.Title != "" {
		t.Fatalf("untitled query = %+v, want the derived artist and no title", q)
	}
}

// A reverted approval leaves a download unmatched again, so it gets the
// single's album an unmatched download is given.
func TestARevertedDownloadGetsItsSinglesAlbum(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{origin: model.SourceYouTube})
	if err := f.svc.lib.EditFields(f.ctx, f.it.PID, map[string]string{"album": ""},
		waxbin.EditOptions{Lock: model.LockOff, Force: true}); err != nil {
		t.Fatal(err)
	}
	f.it.Album = ""
	e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.it)
	e.Kind, e.Origin = reviewKindImport, reviewOriginAcquire
	if err := f.svc.db.UpdateReviewEntry(f.ctx, e); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e.ID); err != nil {
		t.Fatalf("revert: %v", err)
	}
	it, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	if it.Album != "Approved Cut - Single" || it.AlbumArtist != "Test Ensemble" {
		t.Errorf("album after the revert = %q by %q, want the single's album", it.Album, it.AlbumArtist)
	}
}

// A credit the artist string does not spell still counts: a guest
// credited on its own beside a "feat." artist line.
func TestACreditTheArtistLineDoesNotSpellCounts(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	_, id := pendingUploadEntry(t, ctx, svc, uc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	_, p := decidedEntry(t, ctx, svc, id)
	pid := model.PID(p.Tracks[0].PID)
	if _, _, err := svc.lib.SetCredits(ctx, pid, model.RoleArtist, []string{"Artist C", "Artist D"},
		waxbin.CreditEditOptions{Lock: model.LockOff, Force: true}); err != nil {
		t.Fatal(err)
	}
	it, err := svc.lib.Get(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	// The line the artist string reads, apart from the credits behind it.
	it.Artist = "Artist C feat. Artist D"
	in := svc.Ingest.itemNameInputs(ctx, it)
	if !in.credits("artist d") {
		t.Error("a credited artist the artist line does not split out reads as uncredited")
	}
	if in.credits("Artist E") {
		t.Error("an uncredited artist reads as credited")
	}
}

// A download of audio the library already holds joins that item, which no
// decision edits: its preview reads as the item does, for its owner,
// before the decision and once it lands. Someone who cannot see the item
// is shown the file's own name.
func TestADownloadTheLibraryHoldsPreviewsItsItem(t *testing.T) {
	t.Parallel()
	const raw = "Nas - How Ya Livin' (Official Video)"
	suggested := &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}
	item := ReviewNameDTO{Artist: "Blue Room Records", Title: "How Ya Livin' (Album Version)"}
	own := ReviewNameDTO{Artist: "Some Channel", Title: raw}
	ctx, svc, uc := managedUploadFixture(t)
	first := stagedSingle(t, ctx, svc, uc, item.Title, []string{item.Artist}, nil, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, first, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	outsider := memberCtx(t, ctx, svc, "outsider")
	again := stagedSingle(t, ctx, svc, uc, raw, []string{own.Artist}, suggested, nil)
	preview := func(when string, reader *UserCtx, want ReviewNameDTO) {
		t.Helper()
		d, err := svc.Ingest.GetReviewEntry(ctx, reader, again)
		if err != nil {
			t.Fatal(err)
		}
		if d.SuggestedName == nil || *d.SuggestedName != want {
			t.Errorf("%s: preview = %+v, want %+v", when, d.SuggestedName, want)
		}
	}
	if d, err := svc.Ingest.GetReviewEntry(ctx, uc, again); err != nil || d.DuplicateCount != 1 {
		t.Fatalf("duplicates = %d (%v), want the staged file flagged", d.DuplicateCount, err)
	}
	asOutsider := func(when string) {
		t.Helper()
		changeEntry(t, ctx, svc, again, func(e *wdb.ReviewEntry, _ *reviewPayload) { e.UploadedBy = outsider.ID })
		preview(when, outsider, own)
		changeEntry(t, ctx, svc, again, func(e *wdb.ReviewEntry, _ *reviewPayload) { e.UploadedBy = uc.ID })
	}
	preview("staged", uc, item)
	asOutsider("staged, unseen")
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, again, "as-is", "", "", new(true)); err != nil {
		t.Fatal(err)
	}
	if _, p := decidedEntry(t, ctx, svc, again); len(p.Tracks) != 1 || !p.Tracks[0].heldBefore() {
		t.Fatalf("tracks = %+v, want the one file held before", p.Tracks)
	}
	preview("landed", uc, item)
	asOutsider("landed, unseen")
}
