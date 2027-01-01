package service

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/inbox"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxlabel/tag"
)

// openQueen is a managed library whose album of the release, where songs names
// any, lies as its layout files it.
func openQueen(t *testing.T, more tagSet, songs ...string) *joinRig {
	t.Helper()
	r := newJoinRig(t)
	for _, s := range songs {
		tags := tagSet{"TITLE": s, "ARTIST": "Queen", "ALBUMARTIST": "Queen", "ALBUM": "A Night at the Opera", "DATE": "1975", "TRACKNUMBER": operaNumbers[s], "DISCNUMBER": "1"}
		maps.Copy(tags, more)
		for k, v := range more {
			if v == "" {
				delete(tags, k)
			}
		}
		r.put("in", s, tags)
	}
	if len(songs) > 0 {
		r.scan(false)
		r.move(songs...)
		r.scan(true)
	}
	return r
}

var operaNumbers = map[string]string{"Death on Two Legs": "1", "'39": "5", "Bohemian Rhapsody": "11", "God Save the Queen": "12"}

// opera offers the release with the songs paired in order.
func opera(songs ...string) reviewCandidateDoc {
	c := reviewCandidateDoc{MBID: approvedRelease, ReleaseGroupMBID: approvedGroup, Title: "A Night at the Opera", Artist: "Queen", Year: 1975,
		MediaCount: 1, TrackCount: 12, SimilarityPct: 97}
	for i, s := range songs {
		c.Pairings = append(c.Pairings, reviewPairingDoc{TrackIndex: i, Position: match.ParseOrdinal(operaNumbers[s]), Disc: 1, Title: s})
	}
	return c
}

// video is a song as YouTube gives it: by its channel, on no album, of the year
// it was uploaded in.
func video(song string) tagSet {
	return tagSet{"TITLE": "Queen - " + song + " (Official Video)", "ARTIST": "Queen Official", "DATE": "2011"}
}

// downloaded is uploaded for a download.
func (r *joinRig) downloaded(cand reviewCandidateDoc, name string, tags tagSet) string {
	r.t.Helper()
	_, id := r.uploaded(cand, name, tags)
	e, p := r.row(id)
	e.Origin, e.Identifying = reviewOriginAcquire, false
	p.Tracks[0].SourceType, p.Tracks[0].SourceURL = model.SourceYouTube, "https://www.youtube.com/watch?v=fJ9rUzIMcZQ"
	e.Payload = marshalJSON(p)
	r.must(r.svc.db.UpdateReviewEntry(r.ctx, e))
	return id
}

// land approves an entry and names the songs of it that landed, in its order.
func (r *joinRig) land(id string, songs ...string) decided {
	r.t.Helper()
	d, err := r.tryApprove(id)
	r.must(err)
	r.landed(id, songs...)
	return d
}

func (r *joinRig) landed(id string, songs ...string) {
	r.t.Helper()
	_, p := r.row(id)
	for i, s := range songs {
		r.pid[s] = model.PID(p.Tracks[i].PID)
	}
}

// at is where a song's file lies below the library's root.
func (r *joinRig) at(song string) string {
	r.t.Helper()
	rel, err := filepath.Rel(r.root, string(r.item(song).Path))
	r.must(err)
	return rel
}

// settled fails where an organize of the library would move anything, as it
// stands and once every file was read again.
func (r *joinRig) settled() {
	r.t.Helper()
	for _, when := range []string{"", ", read again"} {
		plan, err := r.svc.lib.PlanOrganize(r.ctx, query.New(query.EntityItems).Build(), waxbin.OrganizeOptions{})
		r.must(err)
		for _, a := range plan.Actions {
			if !a.Skip {
				r.t.Errorf("an organize%s would take %s to %s (%s)", when, a.Src, a.Dst, a.Reason)
			}
		}
		r.scan(true)
	}
}

// A video from the channel "Queen Official", approved to Queen's release, lies
// with the album's other songs, whatever its channel, its upload's year or the
// match call it.
func TestAnApprovedDownloadLiesBesideItsAlbum(t *testing.T) {
	t.Parallel()
	const song = "Bohemian Rhapsody"
	for _, c := range []struct {
		name  string
		has   tagSet // what the library's own songs say otherwise
		ids   bool   // in its files, as Picard writes them, or the catalog's alone
		cand  func(*reviewCandidateDoc)
		lies  string
		reads albumNames
	}{
		{name: "its ids in its files", ids: true,
			lies: "Queen/A Night at the Opera (1975)/1-11 - Bohemian Rhapsody.flac", reads: albumNames{Title: "A Night at the Opera", Artist: "Queen", Year: 1975}},
		{name: "its ids found", cand: func(c *reviewCandidateDoc) { c.Title, c.Year = "A Night At The Opera (2011 Remaster)", 2011 },
			lies: "Queen/A Night at the Opera (1975)/1-11 - Bohemian Rhapsody.flac", reads: albumNames{Title: "A Night at the Opera", Artist: "Queen", Year: 1975}},
		{name: "its artist spelled otherwise", has: tagSet{"ARTIST": "QUEEN", "ALBUMARTIST": "QUEEN"},
			lies: "QUEEN/A Night at the Opera (1975)/1-11 - Bohemian Rhapsody.flac", reads: albumNames{Title: "A Night at the Opera", Artist: "QUEEN", Year: 1975}},
		{name: "no year", has: tagSet{"DATE": ""},
			lies: "Queen/A Night at the Opera/1-11 - Bohemian Rhapsody.flac", reads: albumNames{Title: "A Night at the Opera", Artist: "Queen"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			has := maps.Clone(c.has)
			if c.ids {
				has = tagSet{"MUSICBRAINZ_ALBUMID": approvedRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}
			}
			r := openQueen(t, has, "Death on Two Legs", "'39")
			if !c.ids {
				r.identify(model.MergeAlbum, r.album("'39"), approvedRelease, true)
				r.identify(model.MergeReleaseGroup, r.item("'39").ReleaseGroupPID, approvedGroup, true)
			}
			r.settled()
			cand := opera(song)
			if c.cand != nil {
				c.cand(&cand)
			}
			r.quiet("the approval", r.land(r.downloaded(cand, song, video(song)), song).warnings)
			if got := r.at(song); got != c.lies {
				t.Errorf("it lies at %s, want %s", got, c.lies)
			}
			it := r.item(song)
			if got := (albumNames{Title: it.Album, Artist: it.AlbumArtist, Year: it.Year}); got != c.reads || it.Title != song || it.Artist != "Queen" {
				t.Errorf("it is %q by %q on %+v, want %+v", it.Title, it.Artist, got, c.reads)
			}
			r.on("approved", r.album("'39"), map[string]bool{song: true})
			r.settled()
		})
	}
}

// The first song of a release the library has nothing of starts the album's own
// folder, and the next joins it there.
func TestAnApprovedDownloadStartsItsAlbumsFolder(t *testing.T) {
	t.Parallel()
	r := openQueen(t, nil)
	for _, song := range []string{"Bohemian Rhapsody", "'39"} {
		r.land(r.downloaded(opera(song), song, video(song)), song)
		if got, want := filepath.Dir(r.at(song)), "Queen/A Night at the Opera (1975)"; got != want {
			t.Errorf("%s lies in %s, want %s", song, got, want)
		}
	}
	r.on("approved", r.album("'39"), map[string]bool{"Bohemian Rhapsody": true})
	r.settled()
}

// A download approved, undone and approved again reads and lies as the release has
// it, whatever it was delivered with and whichever release the first was: the album
// that one left behind with no song is called after the channel by then, and has no
// year. The next song of the release joins it as it is.
func TestAnUndoneDownloadApprovedAgainReadsAsItsRelease(t *testing.T) {
	t.Parallel()
	const song, next = "Bohemian Rhapsody", "'39"
	other := opera(song)
	other.MBID, other.Year = "6defd963-fe91-4550-b18e-82c685603c2b", 2011
	for _, c := range []struct {
		name  string
		date  string
		first reviewCandidateDoc
	}{
		{"dated by its upload", "2011", opera(song)},
		{"with no date", "", opera(song)},
		{"with no date, to another pressing first", "", other},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := openQueen(t, nil)
			tags := video(song)
			if delete(tags, "DATE"); c.date != "" {
				tags["DATE"] = c.date
			}
			id := r.downloaded(c.first, song, tags)
			r.quiet("the undo", r.undo(r.land(id, song)))
			e, p := r.row(id)
			p.Candidates = []reviewCandidateDoc{opera(song)}
			e.BestMBID, e.Payload = approvedRelease, marshalJSON(p)
			r.must(r.svc.db.UpdateReviewEntry(r.ctx, e))
			r.land(id, song)
			r.land(r.downloaded(opera(next), next, video(next)), next)
			for _, s := range []string{song, next} {
				it := r.item(s)
				if it.Album != "A Night at the Opera" || it.AlbumArtist != "Queen" || it.Year != 1975 {
					t.Errorf("%s reads %q by %q of %d, want the release's", s, it.Album, it.AlbumArtist, it.Year)
				}
				if by, date := r.file(s, tag.AlbumArtist), r.file(s, tag.RecordingDate); by != "Queen" || date != "1975" {
					t.Errorf("the file of %s names %q as album artist and %q as its date, want Queen and 1975", s, by, date)
				}
				if got, want := filepath.Dir(r.at(s)), "Queen/A Night at the Opera (1975)"; got != want {
					t.Errorf("%s lies in %s, want %s", s, got, want)
				}
			}
			r.on("approved again", r.album(song), map[string]bool{next: true})
			r.settled()
		})
	}
}

// A poor copy is deleted and a better one approved to the same release: it is on the
// album the old one left, called as that was, and lies where its names put it, the
// year included, which went with the last song.
func TestABetterCopyOfADeletedSongLiesInItsAlbumsFolder(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ mode, album string }{
		{"trash", "A Night at the Opera"}, {"permanent", "A Night at the Opera"},
		{"trash", "A Night at the Opera (2011 Remaster)"}, {"permanent", "A Night at the Opera (2011 Remaster)"},
	} {
		t.Run(c.mode+" of "+c.album, func(t *testing.T) {
			t.Parallel()
			const song = "Bohemian Rhapsody"
			r := openQueen(t, tagSet{"MUSICBRAINZ_ALBUMID": approvedRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup, "ALBUM": c.album}, song)
			if _, err := r.svc.Tools.DeleteItems(r.ctx, r.uc, []string{itemAPIPID(r.item(song))}, c.mode, false); err != nil {
				t.Fatal(err)
			}
			r.land(r.downloaded(opera(song), "better rip", video(song)), song)
			if got, want := r.at(song), "Queen/"+c.album+" (1975)/1-11 - Bohemian Rhapsody.flac"; got != want {
				t.Errorf("it lies at %s, want %s", got, want)
			}
			if it := r.item(song); it.Album != c.album || it.AlbumArtist != "Queen" || it.Year != 1975 {
				t.Errorf("it reads %q by %q of %d, want %q by Queen of 1975", it.Album, it.AlbumArtist, it.Year, c.album)
			}
			r.settled()
		})
	}
}

// An album of files of another year is cut off after its first song: the second try
// has the rest read as the release too, not as that song was delivered.
func TestAnAlbumLandedInTwoTriesIsOfOneYear(t *testing.T) {
	t.Parallel()
	r := openQueen(t, nil)
	songs := []string{"Death on Two Legs", "'39"}
	var paths []string
	for _, s := range songs {
		paths = append(paths, flacTagged(t, s, tagSet{"TITLE": s, "ARTIST": "Queen", "ALBUMARTIST": "Queen", "ALBUM": "A Night at the Opera", "DATE": "2011", "TRACKNUMBER": operaNumbers[s]}))
	}
	id := pendingUnit(t, r.ctx, r.svc, r.uc, paths...)
	e, p := r.row(id)
	p.Candidates = []reviewCandidateDoc{opera(songs...)}
	for i := range p.Candidates[0].Pairings {
		p.Candidates[0].Pairings[i].TrackIndex = slices.IndexFunc(p.Tracks, func(d reviewTrackDoc) bool { return d.Title == songs[i] })
	}
	e.Identifying, e.Payload = false, marshalJSON(p)
	r.must(r.svc.db.UpdateReviewEntry(r.ctx, e))
	r.svc.Ingest.applyImportHook = func(ctx context.Context, plan *inbox.Plan) (*inbox.Report, error) {
		cut := *plan
		cut.Actions = cut.Actions[:1]
		return r.svc.lib.ApplyImport(ctx, &cut)
	}
	if _, err := r.tryApprove(id); err == nil {
		t.Fatal("the approval finished with one of two songs")
	}
	r.svc.Ingest.applyImportHook = nil
	_, err := r.tryApprove(id)
	r.must(err)
	_, p = r.row(id)
	for _, d := range p.Tracks {
		it, err := r.svc.lib.Get(r.ctx, model.PID(d.PID))
		r.must(err)
		if it.Year != 1975 {
			t.Errorf("%s is of %d, want 1975", it.Title, it.Year)
		}
	}
	r.settled()
}

// The library keeps its own albums in one managed library and takes downloads in
// another: a song of an album of the first is approved all the same, and starts
// that album in the second.
func TestAnApprovedDownloadLandsBesideAnotherLibrarysAlbum(t *testing.T) {
	t.Parallel()
	const song = "Bohemian Rhapsody"
	r := openQueen(t, tagSet{"MUSICBRAINZ_ALBUMID": approvedRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}, "Death on Two Legs")
	downloads := t.TempDir()
	_, err := r.svc.Roots.AddLibrary(r.ctx, r.uc, AddLibraryInput{Name: "downloads", Path: downloads, Managed: true, Media: "music"})
	r.must(err)
	r.land(r.downloaded(opera(song), song, video(song)), song)
	if got, want := string(r.item(song).Path), filepath.Join(downloads, "Queen", "A Night at the Opera (1975)", "1-11 - Bohemian Rhapsody.flac"); got != want {
		t.Errorf("it lies at %s, want %s", got, want)
	}
	if got := r.item(song).AlbumPID; got == r.album("Death on Two Legs") {
		t.Error("it is on the other library's album")
	}
	r.settled()
}

// A song of an album whose discs have folders of their own lies in the album's,
// and is on it still once every file is read again.
func TestAnApprovedDownloadJoinsAnAlbumInDiscFolders(t *testing.T) {
	t.Parallel()
	const song = "Bohemian Rhapsody"
	r := openQueen(t, nil)
	for i, s := range []string{"Death on Two Legs", "God Save the Queen"} {
		r.put("Queen/A Night at the Opera (1975)/CD"+string(rune('1'+i)), s, tagSet{"TITLE": s, "ARTIST": "Queen", "ALBUMARTIST": "Queen",
			"ALBUM": "A Night at the Opera", "DATE": "1975", "TRACKNUMBER": "1", "DISCNUMBER": string(rune('1' + i)),
			"MUSICBRAINZ_ALBUMID": approvedRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup})
	}
	r.scan(false)
	r.land(r.downloaded(opera(song), song, video(song)), song)
	if got, want := r.at(song), "Queen/A Night at the Opera (1975)/1-11 - Bohemian Rhapsody.flac"; got != want {
		t.Errorf("it lies at %s, want %s", got, want)
	}
	r.on("approved", r.album("God Save the Queen"), map[string]bool{song: true, "Death on Two Legs": true})
}

// A release somebody merged into another they have finds the album it went into,
// and a try that a stop cuts short after the file landed gives it the same names.
func TestAnApprovedDownloadJoinsTheAlbumItsReleaseWentInto(t *testing.T) {
	t.Parallel()
	const song = "Bohemian Rhapsody"
	r := openQueen(t, tagSet{"MUSICBRAINZ_ALBUMID": "6defd963-fe91-4550-b18e-82c685603c2b"}, "'39")
	r.put("other", "God Save the Queen", tagSet{"TITLE": "God Save the Queen", "ARTIST": "Queen", "ALBUMARTIST": "Queen", "ALBUM": "Opera (Deluxe)",
		"DATE": "1975", "TRACKNUMBER": "12", "DISCNUMBER": "1", "MUSICBRAINZ_ALBUMID": approvedRelease})
	r.scan(false)
	into := r.album("'39")
	_, err := r.svc.lib.Merge(r.ctx, model.MergeAlbum, into, r.album("God Save the Queen"))
	r.must(err)
	cand := opera(song)
	cand.Title, cand.Year = "Opera (Deluxe)", 2011
	id := r.downloaded(cand, song, video(song))
	r.svc.Ingest.joinStepHook = func(string) error { return errors.New("stopped") }
	if _, err := r.tryApprove(id); err == nil {
		t.Fatal("the approval finished past the stop")
	}
	r.goOn()
	r.land(id, song)
	if got, want := r.at(song), "Queen/A Night at the Opera (1975)/1-11 - Bohemian Rhapsody.flac"; got != want {
		t.Errorf("it lies at %s, want %s", got, want)
	}
	if it := r.item(song); it.Album != "A Night at the Opera" || it.Year != 1975 {
		t.Errorf("it is on %q of %d, want the album's own names", it.Album, it.Year)
	}
	r.on("approved", into, map[string]bool{song: true})
}

// Somebody's own rip, on no release, has the album's names and folder: the song
// is one of its songs, the album stays on no release, and the approval says so.
func TestAnApprovedDownloadJoinsARipOfNoRelease(t *testing.T) {
	t.Parallel()
	const song = "Bohemian Rhapsody"
	r := openQueen(t, nil, "Death on Two Legs", "'39")
	d := r.land(r.downloaded(opera(song), song, video(song)), song)
	if got, want := r.at(song), "Queen/A Night at the Opera (1975)/1-11 - Bohemian Rhapsody.flac"; got != want {
		t.Errorf("it lies at %s, want %s", got, want)
	}
	r.on("approved", r.album("'39"), map[string]bool{song: true, "Death on Two Legs": true})
	if id := r.item("'39").AlbumMBID; id != "" {
		t.Errorf("the rip's album took the release %s", id)
	}
	if said := told(d.warnings); len(said) != 1 || !strings.Contains(said[0], "release") {
		t.Errorf("the approval said %q, want why the release is not on the album", said)
	}
	r.settled()
	r.undo(d)
	if it := r.item(song); it.AlbumPID == r.album("'39") || it.Title != video(song)["TITLE"] {
		t.Errorf("undone it is %q, on the rip's album %t", it.Title, it.AlbumPID == r.album("'39"))
	}
}

// The library has the song already, on another pressing filed under the same
// names, so its place is taken: the download lands by its own tags, and is
// approved.
func TestAnApprovalWhosePlaceIsTakenStillLands(t *testing.T) {
	t.Parallel()
	const song = "Bohemian Rhapsody"
	r := openQueen(t, tagSet{"MUSICBRAINZ_ALBUMID": "6defd963-fe91-4550-b18e-82c685603c2b"}, song)
	mine := r.at(song)
	r.pid["mine"] = r.pid[song]
	id := r.downloaded(opera(song), "another rip", video(song))
	r.land(id, song)
	if got, want := r.at(song), "Queen Official/Unknown Album (2011)/Queen - Bohemian Rhapsody (Official Video).flac"; got != want || r.at("mine") != mine {
		t.Errorf("it lies at %s and the library's at %s, want %s and %s", got, r.at("mine"), want, mine)
	}
	if it := r.item(song); it.Title != song || it.AlbumPID == r.album("mine") || r.file(song, tag.MBReleaseID) != approvedRelease {
		t.Errorf("it is %q on the library's pressing %t, naming %q", it.Title, it.AlbumPID == r.album("mine"), r.file(song, tag.MBReleaseID))
	}
}

// An album sent in whose songs have guests lands in one folder, the songs its
// release does not list with the rest.
func TestAnUploadedAlbumWithGuestsLandsInOneFolder(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		date   string // what the files say
		paired int
		want   string
	}{
		{"all of it on the release", "1975", 3, "Queen/A Night at the Opera (1975)"},
		{"with a song the release does not list", "1975", 2, "Queen/A Night at the Opera (1975)"},
		{"with no dates, and a song the release does not list", "", 2, "Queen/A Night at the Opera (1975)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := openQueen(t, nil)
			songs := []string{"Death on Two Legs", "'39", "Bohemian Rhapsody"}
			var paths []string
			for i, s := range songs {
				tags := tagSet{"TITLE": s, "ARTIST": []string{"Queen", "Queen feat. Kiri", "Queen"}[i], "ALBUM": "A Night at the Opera", "TRACKNUMBER": operaNumbers[s]}
				if c.date != "" {
					tags["DATE"] = c.date
				}
				paths = append(paths, flacTagged(t, s, tags))
			}
			id := pendingUnit(t, r.ctx, r.svc, r.uc, paths...)
			e, p := r.row(id)
			p.Candidates = []reviewCandidateDoc{opera(songs[:c.paired]...)}
			for i := range p.Candidates[0].Pairings {
				p.Candidates[0].Pairings[i].TrackIndex = slices.IndexFunc(p.Tracks, func(d reviewTrackDoc) bool { return d.Title == songs[i] })
			}
			e.Identifying, e.Payload = false, marshalJSON(p)
			r.must(r.svc.db.UpdateReviewEntry(r.ctx, e))
			_, err := r.tryApprove(id)
			r.must(err)
			_, p = r.row(id)
			for _, d := range p.Tracks {
				r.pid[d.Title] = model.PID(d.PID)
			}
			for _, s := range songs {
				if got := filepath.Dir(r.at(s)); got != c.want {
					t.Errorf("%s lies in %s, want %s", s, got, c.want)
				}
				if r.album(s) != r.album(songs[0]) {
					t.Errorf("%s is on an album of its own", s)
				}
			}
			r.settled()
		})
	}
}

// Of an album sent in of which the library has a song, kept in a folder the
// layout would not give it, each song goes there, the one the release does not
// list included.
func TestAnUploadGoesWhereItsAlbumLies(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	album := r.held(heldHow{place: "elsewhere"})
	songs := []string{"Two", "Bonus"}
	id := pendingUnit(t, r.ctx, r.svc, r.uc, flacTagged(t, "Two", ripped("Two")), flacTagged(t, "Bonus", ripped("Bonus")))
	e, p := r.row(id)
	p.Candidates = []reviewCandidateDoc{r.release("Two")}
	p.Candidates[0].Pairings[0].TrackIndex = slices.IndexFunc(p.Tracks, func(d reviewTrackDoc) bool { return d.Title == "Two" })
	e.Identifying, e.Payload = false, marshalJSON(p)
	r.must(r.svc.db.UpdateReviewEntry(r.ctx, e))
	_, err := r.tryApprove(id)
	r.must(err)
	_, p = r.row(id)
	for _, d := range p.Tracks {
		r.pid[d.Title] = model.PID(d.PID)
	}
	for _, s := range songs {
		if got, want := filepath.Dir(r.at(s)), "First Channel/Album"; got != want {
			t.Errorf("%s lies in %s, want %s", s, got, want)
		}
	}
	r.on("approved", album, map[string]bool{"One": true, "Two": true, "Bonus": true})
}

// A download kept with no match lies where the names it is kept under put it.
func TestAKeptDownloadLiesUnderItsNames(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		artists []string
		use     bool
		want    string
	}{
		{"its suggested name", []string{"Blue Room Records"}, true, "Nas/How Ya Livin' - Single/How Ya Livin'.flac"},
		{"its own", []string{"Blue Room Records"}, false, "Blue Room Records/Nas - How Ya Livin' (Live) - Single/Nas - How Ya Livin' (Live).flac"},
		{"its own, by two", []string{"Nas", "AZ"}, false, "Nas, AZ/Nas - How Ya Livin' (Live) - Single/Nas - How Ya Livin' (Live).flac"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			id := stagedSingle(t, r.ctx, r.svc, r.uc, "Nas - How Ya Livin' (Live)", c.artists, &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
			_, _, err := r.svc.Ingest.DecideReviewEntry(r.ctx, r.uc, id, "as-is", "", "", new(c.use))
			r.must(err)
			r.landed(id, "song")
			if got := r.at("song"); got != c.want {
				t.Errorf("it lies at %s, want %s", got, c.want)
			}
			r.settled()
		})
	}
}
