package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxdeck/server/internal/match"
)

// fillReleases answers a release's lookup with ask, and searches with
// nothing.
type fillReleases struct {
	bestReleases
	ask func(ctx context.Context, mbid string) (*match.Release, error)
}

func (s *fillReleases) ReleaseByMBID(ctx context.Context, mbid string) (*match.Release, error) {
	return s.ask(ctx, mbid)
}

func knownReleases(rels ...*match.Release) *fillReleases {
	return &fillReleases{ask: func(_ context.Context, mbid string) (*match.Release, error) {
		for _, r := range rels {
			if r.MBID == mbid {
				return r, nil
			}
		}
		return nil, nil
	}}
}

// pressing is a release of discs of the given track counts.
func pressing(mbid, barcode, label string, discs ...int) *match.Release {
	r := &match.Release{
		MBID: mbid, ReleaseGroupMBID: approvedGroup, Title: "Filled", Artist: "Test Ensemble", GroupType: "ep",
		Barcode: barcode, Label: label, Media: len(discs),
	}
	for i, n := range discs {
		for pos := range n {
			r.Tracks = append(r.Tracks, match.ReleaseTrack{Title: "Cut", Disc: i + 1, Position: pos + 1, TrackTotal: n})
		}
	}
	return r
}

// on puts each disc of r on the medium named for it.
func on(r *match.Release, media ...string) *match.Release {
	for i := range r.Tracks {
		r.Tracks[i].Medium = media[r.Tracks[i].Disc-1]
	}
	return r
}

func openFillFixture(t *testing.T, source match.CandidateSource, tracks ...approvalTrack) (tracksFixture, string) {
	t.Helper()
	f := openApprovalTracksWith(t, nil, func(c *Config) { c.MatchSource = source }, tracks...)
	return f, apiPID(PrefixAlbum, f.items[0].AlbumPID)
}

func (f tracksFixture) nameRelease(t *testing.T, mbid string) {
	t.Helper()
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, f.items[0].AlbumPID, map[string]string{"mbid": mbid},
		waxbin.EntityEditOptions{Lock: model.LockOn, Force: true}); err != nil {
		t.Fatal(err)
	}
}

func (f tracksFixture) fill(t *testing.T, album string, writeBack bool, want ...string) {
	t.Helper()
	out, err := f.svc.Ingest.FillAlbum(f.ctx, album, writeBack)
	if err != nil {
		t.Fatalf("fill: %v", err)
	}
	if out.Unanswered || out.UnknownRelease || !slices.Equal(out.Filled, want) || len(out.Failures) != 0 {
		t.Fatalf("fill = %+v, want %q filled", out, want)
	}
}

// A fill gives a two-disc album what its release has and it lacks, each
// track the count and the medium of its own disc, in the files as well, as MusicBrainz's
// and locked so that a person's edit still passes. A second finds nothing
// to do. The group is not an uploader's, so its type stays.
func TestAFillGivesAnAlbumWhatItLacks(t *testing.T) {
	t.Parallel()
	rel := on(pressing(approvedRelease, "0-75992-74942-8", "Their Label", 2, 5), "CD", "DVD-Video")
	rel.CatalogNumber, rel.Country = "TW019D", "XW"
	f, album := openFillFixture(t, knownReleases(rel),
		approvalTrack{title: "One", album: "Filled", tags: map[string]string{"LABEL": "File Label", "DISCNUMBER": "1", "TRACKNUMBER": "2"}},
		approvalTrack{title: "Two", album: "Filled", tags: map[string]string{"LABEL": "File Label", "DISCNUMBER": "2", "TRACKNUMBER": "3"}},
		approvalTrack{title: "Three", album: "Filled", tags: map[string]string{"LABEL": "File Label", "TRACKNUMBER": "4"}},
		approvalTrack{title: "Four", album: "Filled", tags: map[string]string{"LABEL": "File Label", "DISCNUMBER": "1", "TRACKNUMBER": "9"}})
	f.nameRelease(t, approvedRelease)
	f.fill(t, album, true, "barcode", "catalog_number", "country", "track_total", "disc_total", "media")
	if got, want := edition(albumFacts(t, f.ctx, f.svc, f.items[0].AlbumPID)), approvedBarcode+" | File Label | TW019D | CD; DVD-Video | XW"; got != want {
		t.Errorf("album = %s, want %s", got, want)
	}
	for i, want := range [][2]int{{2, 2}, {5, 2}, {0, 0}, {0, 2}} {
		if it := f.item(t, i); it.TrackTotal != want[0] || it.DiscTotal != want[1] {
			t.Errorf("track %d = of %d, of %d discs, want of %d and %d", i, it.TrackTotal, it.DiscTotal, want[0], want[1])
		}
	}
	for i, want := range []string{"CD", "DVD-Video", "", "CD"} {
		if it, file := f.item(t, i), fileTag(t, f.paths[i], tag.Media); it.Media != want || file != want {
			t.Errorf("track %d is on %q, and %q in its file, want %q", i, it.Media, file, want)
		}
	}
	if got := groupTypeOf(t, f.ctx, f.svc, f.items[0].ReleaseGroupPID); got != "album" {
		t.Errorf("group type = %q, want it untouched", got)
	}
	if got := fileTag(t, f.paths[1], tag.Barcode) + " " + fileTag(t, f.paths[1], tag.TrackTotal); got != approvedBarcode+" 5" {
		t.Errorf("the file's barcode and track total = %q", got)
	}
	if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, f.items[0].AlbumPID, "barcode"); row == nil || !row.Locked || row.Source != model.SourceEnrichment || row.Provider != reviewMatchProvider {
		t.Errorf("barcode = %+v, want it MusicBrainz's, locked", row)
	}
	f.fill(t, album, true)
	if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, apiPID(PrefixTrack, f.items[1].PID), map[string]string{"track_total": "6"}, MetadataEditParams{Lock: true}); err != nil {
		t.Errorf("editing a filled total without force: %v", err)
	}
	if _, err := f.svc.Editor.EditEntity(f.ctx, "album", album, map[string]string{"barcode": fileBarcode}, MetadataEditParams{Lock: true}); err != nil {
		t.Errorf("editing a filled barcode without force: %v", err)
	}
}

// The tracks of a one-disc release need no disc number to be on it.
func TestAFillKnowsTheOnlyDisc(t *testing.T) {
	t.Parallel()
	f, album := openFillFixture(t, knownReleases(pressing(approvedRelease, "", "", 3)),
		approvalTrack{title: "One", album: "Filled"}, approvalTrack{title: "Two", album: "Filled"}, approvalTrack{title: "Three", album: "Filled"})
	f.nameRelease(t, approvedRelease)
	f.fill(t, album, false, "track_total", "disc_total")
	for i := range f.items {
		if it := f.item(t, i); it.TrackTotal != 3 || it.DiscTotal != 1 {
			t.Errorf("track %d = of %d, of %d discs, want of 3 and 1", i, it.TrackTotal, it.DiscTotal)
		}
	}
	tracks, err := f.svc.Ingest.albumTracks(f.ctx, f.items[0].AlbumPID, 2)
	if err != nil || len(tracks) != 3 {
		t.Errorf("the album's tracks read two at a time = %d (%v), want all 3", len(tracks), err)
	}
}

// What a person locked empty, or typed, is not filled. A total they once
// locked and freed is, and its lock is the fill's.
func TestAFillLeavesWhatAPersonHolds(t *testing.T) {
	t.Parallel()
	rel := on(pressing(approvedRelease, approvedBarcode, "Their Label", 3), "CD")
	f, album := openFillFixture(t, knownReleases(rel), approvalTrack{title: "One", album: "Filled"}, approvalTrack{title: "Two", album: "Filled"})
	f.nameRelease(t, approvedRelease)
	if _, err := f.svc.Editor.EditEntity(f.ctx, "album", album, map[string]string{"barcode": "", "label": "My Label"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	one, two := apiPID(PrefixTrack, f.items[0].PID), apiPID(PrefixTrack, f.items[1].PID)
	for _, pid := range []string{one, two} {
		if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, pid, []string{"track_total"}, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, two, map[string]string{"track_total": ""}, MetadataEditParams{Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, one, map[string]string{"media": "Vinyl"}, MetadataEditParams{}); err != nil {
		t.Fatal(err)
	}
	f.fill(t, album, false, "track_total", "disc_total", "media")
	if a, b := f.item(t, 0).Media, f.item(t, 1).Media; a != "Vinyl" || b != "CD" {
		t.Errorf("on %q and %q, want the one typed left and the other filled", a, b)
	}
	if got := edition(albumFacts(t, f.ctx, f.svc, f.items[0].AlbumPID)); got != " | My Label |  | Vinyl; CD | " {
		t.Errorf("album = %s, want the person's empty barcode and their label", got)
	}
	if a, b := f.item(t, 0).TrackTotal, f.item(t, 1).TrackTotal; a != 0 || b != 3 {
		t.Errorf("track totals = %d and %d, want the one locked empty left and the other filled", a, b)
	}
	if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, two, map[string]string{"track_total": "4"}, MetadataEditParams{Lock: true}); err != nil {
		t.Errorf("editing the filled total without force: %v", err)
	}
}

// An album filled in from a wrong release id takes the right release's
// values once the id is corrected and it is filled in again. The files' own
// stand, and so does what the right release has nothing for: a fill clears
// nothing.
func TestAFillAfterACorrectedIDReplacesTheWrongReleases(t *testing.T) {
	t.Parallel()
	wrong := on(pressing(rematchRelease, fileBarcode, "Wrong Label", 9), "SHM-CD")
	wrong.Country = "JP"
	right := on(pressing(approvedRelease, approvedBarcode, "Right Label", 3), "Vinyl")
	right.CatalogNumber = "RIGHT 1"
	f, album := openFillFixture(t, knownReleases(wrong, right),
		approvalTrack{title: "One", album: "Filled", tags: map[string]string{"MEDIA": "CD", "TRACKTOTAL": "4"}},
		approvalTrack{title: "Two", album: "Filled"})
	f.nameRelease(t, rematchRelease)
	f.fill(t, album, true, "barcode", "label", "country", "track_total", "disc_total", "media")
	f.nameRelease(t, approvedRelease)
	f.fill(t, album, true, "barcode", "label", "catalog_number", "track_total", "media")
	if got, want := edition(albumFacts(t, f.ctx, f.svc, f.items[0].AlbumPID)), approvedBarcode+" | Right Label | RIGHT 1 | CD; Vinyl | JP"; got != want {
		t.Errorf("album = %s, want %s", got, want)
	}
	if a, b := f.item(t, 0).TrackTotal, f.item(t, 1).TrackTotal; a != 4 || b != 3 {
		t.Errorf("track totals = %d and %d, want the file's 4 and the right release's 3", a, b)
	}
	if got := fileTag(t, f.paths[1], tag.Barcode); got != approvedBarcode {
		t.Errorf("file barcode = %q, want the right release's", got)
	}
}

// Two ids a tagger joined into one name no release: there is nothing to ask,
// and the album says so before it is asked.
func TestAMalformedReleaseIDFillsNothingIn(t *testing.T) {
	t.Parallel()
	source := &fillReleases{ask: func(context.Context, string) (*match.Release, error) {
		return nil, errors.New("asked")
	}}
	f, album := openFillFixture(t, source, approvalTrack{title: "One", album: "Filled", tags: map[string]string{"MUSICBRAINZ_ALBUMID": priorRelease + "; " + rematchRelease}})
	if out, err := f.svc.Ingest.FillAlbum(f.ctx, album, false); KindOf(err) != KindConflict {
		t.Errorf("fill = %+v (%v), want a conflict", out, err)
	}
	if d, err := f.svc.Reads.Album(f.ctx, f.uc, album); err != nil || d.MayFill || !d.MayCurate {
		t.Errorf("the album says mayFill %v, mayCurate %v (%v), want no fill offered", d.MayFill, d.MayCurate, err)
	}
}

// Nothing is written where MusicBrainz did not answer, knows no such
// release, or the album's id changed while it was asked, and an album with
// no id has nothing to ask about.
func TestAFillThatHasNoReleaseWritesNothing(t *testing.T) {
	t.Parallel()
	source := &fillReleases{}
	f, album := openFillFixture(t, source, approvalTrack{title: "One", album: "Filled"})
	f.svc.Ingest.fillLookupBound = 50 * time.Millisecond
	if _, err := f.svc.Ingest.FillAlbum(f.ctx, album, false); KindOf(err) != KindConflict {
		t.Errorf("filling an album with no release id = %v, want a conflict", err)
	}
	if _, err := f.svc.Ingest.FillAlbum(f.ctx, apiPID(PrefixAlbum, "nope"), false); KindOf(err) != KindNotFound {
		t.Errorf("filling no album = %v, want not found", err)
	}
	f.nameRelease(t, approvedRelease)
	full := pressing(approvedRelease, approvedBarcode, "Their Label", 3)
	for name, tc := range map[string]struct {
		ask     func(context.Context, string) (*match.Release, error)
		want    AlbumFillDTO
		refused ErrorKind
	}{
		"failed": {ask: func(context.Context, string) (*match.Release, error) { return nil, errors.New("503") }, want: AlbumFillDTO{Unanswered: true}},
		"late": {ask: func(ctx context.Context, _ string) (*match.Release, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, want: AlbumFillDTO{Unanswered: true}},
		"unknown": {ask: func(context.Context, string) (*match.Release, error) { return nil, nil }, want: AlbumFillDTO{UnknownRelease: true}},
		"changed": {ask: func(context.Context, string) (*match.Release, error) {
			f.nameRelease(t, rematchRelease)
			return full, nil
		}, refused: KindConflict},
	} {
		f.nameRelease(t, approvedRelease)
		source.ask = tc.ask
		out, err := f.svc.Ingest.FillAlbum(f.ctx, album, false)
		if KindOf(err) != tc.refused || out.Unanswered != tc.want.Unanswered || out.UnknownRelease != tc.want.UnknownRelease || len(out.Filled) != 0 {
			t.Errorf("%s: fill = %+v (%v), want %+v (%s)", name, out, err, tc.want, tc.refused)
		}
		if got := edition(albumFacts(t, f.ctx, f.svc, f.items[0].AlbumPID)); got != " |  |  |  | " || f.item(t, 0).TrackTotal != 0 {
			t.Errorf("%s: album = %s, of %d tracks, want nothing written", name, got, f.item(t, 0).TrackTotal)
		}
	}
}
