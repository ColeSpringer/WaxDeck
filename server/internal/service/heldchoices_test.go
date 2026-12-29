package service

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
)

// The ids the held-release tests share: releases of two groups, and a song's
// recordings.
var (
	heldR1, heldR2, heldR3 = heldUUID(4, 1), heldUUID(4, 2), heldUUID(4, 3)
	heldR9                 = heldUUID(4, 9)
	heldG1, heldG2, heldG3 = heldUUID(3, 1), heldUUID(3, 2), heldUUID(3, 3)
	heldRec1, heldRec2     = heldUUID(5, 1), heldUUID(5, 2)
)

// onAlbum is a file's tags for a song of a release, whose ids it names where
// given.
func onAlbum(title, album string, no int, release, group string) map[string]string {
	tags := map[string]string{"TITLE": title, "ARTIST": "Band", "ALBUMARTIST": "Band", "ALBUM": album, "TRACKNUMBER": fmt.Sprint(no)}
	if release != "" {
		tags["MUSICBRAINZ_ALBUMID"] = release
	}
	if group != "" {
		tags["MUSICBRAINZ_RELEASEGROUPID"] = group
	}
	return tags
}

// offered is a candidate over one song, its track no of the release, far from
// the file by far.
func offered(release, group, recording string, no int, far float64) reviewCandidateDoc {
	return reviewCandidateDoc{
		MBID: release, ReleaseGroupMBID: group, Title: "The Release", Artist: "Band", MediaCount: 1, TrackCount: 10,
		SimilarityPct: 100 * (1 - far), Components: []reviewComponentDoc{{Name: "title", Distance: far, Weight: 1}},
		Pairings: []reviewPairingDoc{{TrackIndex: 0, Position: no, Disc: 1, Title: "Song", RecordingMBID: recording}},
	}
}

// waits puts an entry over one downloaded file in the queue as an
// identification leaves it, sent in by uploader.
func (r heldRig) waits(t *testing.T, uploader, library string, cands ...reviewCandidateDoc) string {
	t.Helper()
	return r.waitsOver(t, wdb.ReviewEntry{Kind: reviewKindImport, Origin: reviewOriginUpload, UploadedBy: uploader, LibraryPID: library},
		[]reviewTrackDoc{{Path: "/staging/song.flac", Title: "Song", Artist: "Band"}}, cands...)
}

// waitsOver is waits for an entry over files.
func (r heldRig) waitsOver(t *testing.T, e wdb.ReviewEntry, tracks []reviewTrackDoc, cands ...reviewCandidateDoc) string {
	t.Helper()
	e.ID, e.Status, e.MediaType, e.TrackCount = newReviewID(), reviewPending, "music", len(tracks)
	e.Payload, e.CreatedAtNS = marshalJSON(reviewPayload{Tracks: tracks, Candidates: cands}), time.Now().UnixNano()
	if len(cands) > 0 {
		e.BestMBID, e.BestTitle, e.BestSimilarity = cands[0].MBID, cands[0].Title, cands[0].SimilarityPct
	}
	if err := r.svc.db.InsertReviewEntry(r.ctx, e); err != nil {
		t.Fatal(err)
	}
	return e.ID
}

// rematches is an entry over songs the library has.
func (r heldRig) rematches(t *testing.T, items []*model.ItemView, cands ...reviewCandidateDoc) string {
	t.Helper()
	var tracks []reviewTrackDoc
	for _, it := range items {
		tracks = append(tracks, itemTrackDoc(it))
	}
	return r.waitsOver(t, wdb.ReviewEntry{Kind: reviewKindMatch, Origin: reviewOriginRematch, LibraryPID: string(items[0].LibraryPID)}, tracks, cands...)
}

// shown is an entry's marks, one word a candidate ("release 2" with how many
// tracks, "release 2/1" with how many of them the entry's files repeat, "" for
// none), and the release its best names, which the queue's row has to agree on.
func (r heldRig) shown(t *testing.T, uc *UserCtx, id string) (marks []string, best string) {
	t.Helper()
	word := func(in *InLibraryDTO) string {
		switch {
		case in == nil:
			return ""
		case in.HeldTracks > 0:
			return fmt.Sprintf("%s %d/%d", in.Match, in.TrackCount, in.HeldTracks)
		}
		return fmt.Sprintf("%s %d", in.Match, in.TrackCount)
	}
	d, err := r.svc.Ingest.GetReviewEntry(r.ctx, uc, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range d.InLibrary {
		marks = append(marks, word(in))
	}
	rows, _, err := r.svc.Ingest.ListReviewQueue(r.ctx, uc, "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.ID != id {
			continue
		}
		if row.Best == nil || d.Best == nil {
			if row.Best != d.Best {
				t.Errorf("the row's best is %+v, the entry's %+v", row.Best, d.Best)
			}
			return marks, ""
		}
		if row.Best.MBID != d.Best.MBID || word(row.Best.InLibrary) != word(d.Best.InLibrary) {
			t.Errorf("the row's best is %+v, the entry's %+v", row.Best, d.Best)
		}
		for i, c := range d.Candidates {
			if c.MBID == d.Best.MBID && i < len(marks) && marks[i] != word(d.Best.InLibrary) {
				t.Errorf("the best is marked %q, its candidate %q", word(d.Best.InLibrary), marks[i])
			}
		}
		return marks, d.Best.MBID
	}
	t.Fatalf("no row for entry %s", id)
	return nil, ""
}

func (r heldRig) wantShown(t *testing.T, what string, uc *UserCtx, id, best string, marks ...string) {
	t.Helper()
	got, on := r.shown(t, uc, id)
	if !slices.Equal(got, marks) || on != best {
		t.Errorf("%s: marked %q, best %s; want %q, best %s", what, got, on, marks, best)
	}
}

// uploader is an account of its own that sees every library.
func (r heldRig) uploader(t *testing.T) *UserCtx {
	t.Helper()
	acct, err := r.svc.Identity.CreateAccount(r.ctx, AccountCreate{Username: "uploader", Password: "correct-horse"})
	if err != nil {
		t.Fatal(err)
	}
	uc, err := r.svc.Grants.UserCtxFor(r.ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	return uc
}

// A candidate says how the library has its album: as itself, as another edition
// of its group, or as one no release is known of. An edition whose own release
// is offered beside says nothing.
func TestACandidateInTheLibraryIsMarked(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	first := onAlbum("First", "One", 1, heldR1, heldG1)
	first["MUSICBRAINZ_TRACKID"] = heldRec1
	r.put(t, filepath.Join(r.main, "one"), "a1", first)
	r.put(t, filepath.Join(r.main, "one"), "a2", onAlbum("Second", "One", 2, heldR1, heldG1))
	second := onAlbum("Third", "Two", 3, heldR9, heldG2)
	second["MUSICBRAINZ_TRACKID"] = heldRec2
	r.put(t, filepath.Join(r.main, "two"), "b1", second)
	r.put(t, filepath.Join(r.main, "three"), "c1", onAlbum("Fourth", "Three", 4, "", heldG3))
	r.scan(t, false)

	other, off := heldUUID(4, 20), heldUUID(5, 20)
	for _, c := range []struct {
		what  string
		cands []reviewCandidateDoc
		best  string
		marks []string
	}{
		{"nothing held", []reviewCandidateDoc{offered(other, heldUUID(3, 20), off, 7, 0)}, other, []string{""}},
		{"the release itself", []reviewCandidateDoc{offered(heldR1, heldG1, off, 7, 0)}, heldR1, []string{"release 2"}},
		{"another edition", []reviewCandidateDoc{offered(heldR2, heldG2, off, 7, 0)}, heldR2, []string{"edition 1"}},
		{"an album of no release", []reviewCandidateDoc{offered(heldR3, heldG3, off, 7, 0)}, heldR3, []string{"album 1"}},
		{"its edition beside it", []reviewCandidateDoc{offered(other, heldG1, off, 7, 0), offered(heldR1, heldG1, off, 7, 0.5), offered(heldR2, heldG2, off, 7, 0.5)},
			other, []string{"", "release 2", "edition 1"}},
		{"near tied with the top", []reviewCandidateDoc{offered(other, heldG1, off, 7, 0), offered(heldR1, heldG1, off, 7, 0.01)}, heldR1, []string{"", "release 2"}},
		{"of the song's recording", []reviewCandidateDoc{offered(other, heldG1, heldRec1, 7, 0), offered(heldR1, heldG1, heldRec1, 7, 0)}, heldR1, []string{"", "release 2/1"}},
		{"under the song's number", []reviewCandidateDoc{offered(heldR1, heldG1, off, 2, 0)}, heldR1, []string{"release 2/1"}},
		{"an edition with the recording", []reviewCandidateDoc{offered(heldR2, heldG2, heldRec2, 7, 0)}, heldR2, []string{"edition 1/1"}},
		{"an edition with the number alone", []reviewCandidateDoc{offered(heldR2, heldG2, off, 3, 0)}, heldR2, []string{"edition 1"}},
	} {
		r.wantShown(t, c.what, r.uc, r.waits(t, "", "", c.cands...), c.best, c.marks...)
	}

	// A song whose file somebody deleted is there no more.
	if err := os.Remove(filepath.Join(r.main, "one", "a2.flac")); err != nil {
		t.Fatal(err)
	}
	r.scan(t, false)
	r.wantShown(t, "under a number whose file is gone", r.uc, r.waits(t, "", "", offered(heldR1, heldG1, off, 2, 0)), heldR1, "release 1")

	// A decided entry shows what was applied, and says nothing of now.
	id := r.waits(t, "", "", offered(other, heldG1, off, 7, 0), offered(heldR1, heldG1, off, 7, 0))
	e, _, err := r.svc.Ingest.DecideReviewEntry(r.ctx, r.uc, id, "skip", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.Best == nil || e.Best.MBID != other || e.Best.InLibrary != nil {
		t.Errorf("a decided entry's best = %+v, want the ranked best, unmarked", e.Best)
	}
	r.wantShown(t, "decided", r.uc, id, other)
}

// A mark tells a reviewer only of what they may see, where the entry can land.
func TestAMarkHidesWhatTheReviewerCannotSee(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	r.put(t, filepath.Join(r.main, "one"), "a1", onAlbum("First", "One", 1, heldR1, heldG1))
	kids := onAlbum("Second", "Two", 1, heldR2, heldG2)
	kids["MOOD"] = "Dark"
	r.put(t, filepath.Join(r.main, "two"), "b1", kids)
	r.put(t, r.other, "c1", onAlbum("Third", "Loose", 1, "", ""))
	r.scan(t, false)
	libs := r.libraries(t)
	sender := r.uploader(t)
	one := []reviewCandidateDoc{offered(heldR3, heldG1, heldRec1, 7, 0), offered(heldR1, heldG1, heldRec1, 7, 0)}
	two := []reviewCandidateDoc{offered(heldR3, heldG2, heldRec1, 7, 0), offered(heldR2, heldG2, heldRec1, 7, 0)}
	open := r.waits(t, sender.ID, "", one...)
	dark := r.waits(t, sender.ID, "", two...)
	elsewhere := r.rematches(t, []*model.ItemView{r.titled(t, "Third")}, one...)

	granted := func(lib string) *UserCtx {
		uc := *sender
		uc.AllLibraries, uc.Libraries = false, map[string]bool{string(libs[lib]): true}
		return &uc
	}
	r.wantShown(t, "an account that sees all", sender, open, heldR1, "", "release 1")
	r.wantShown(t, "granted the album's library", granted("lib"), open, heldR1, "", "release 1")
	r.wantShown(t, "granted another library", granted("other"), open, heldR3, "", "")
	r.wantShown(t, "of a song in another library", r.uc, elsewhere, heldR3, "", "")

	ruled := *sender
	ruled.TagDeny = []TagRule{{Key: "MOOD", Value: "dark"}}
	r.wantShown(t, "without the rule", sender, dark, heldR2, "", "release 1")
	r.wantShown(t, "under a tag rule", &ruled, dark, heldR3, "", "")
	r.wantShown(t, "of an album the rule lets by", &ruled, open, heldR1, "", "release 1")

	r.trash(t, "First")
	r.wantShown(t, "in the trash", r.uc, open, heldR3, "", "")
}

// An entry's own songs are not what the library has beside them.
func TestARematchDoesNotMarkItself(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	r.put(t, filepath.Join(r.main, "one"), "a1", onAlbum("First", "One", 1, heldR1, heldG1))
	r.put(t, filepath.Join(r.main, "one"), "a2", onAlbum("Second", "One", 2, heldR1, heldG1))
	r.scan(t, false)
	first, second := r.titled(t, "First"), r.titled(t, "Second")
	cands := []reviewCandidateDoc{offered(heldR3, heldG1, heldRec1, 1, 0), offered(heldR1, heldG1, heldRec1, 1, 0)}
	r.wantShown(t, "the whole album", r.uc, r.rematches(t, []*model.ItemView{first, second}, cands...), heldR3, "", "")
	r.wantShown(t, "one of its songs", r.uc, r.rematches(t, []*model.ItemView{first}, cands...), heldR1, "", "release 1")
}

// What one decision, its undo or a deletion does to the library shows on the
// other entries at their next read.
func TestApprovingOneEntryMarksTheOther(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	r.put(t, filepath.Join(r.main, "a"), "a1", onAlbum("First", "Loose A", 1, "", ""))
	r.put(t, filepath.Join(r.main, "b"), "b1", onAlbum("Second", "Loose B", 1, "", ""))
	r.scan(t, false)
	approve := func() string {
		t.Helper()
		cand := offered(heldR1, heldG1, heldRec1, 1, 0)
		cand.Pairings[0].Title = "First"
		id := r.rematches(t, []*model.ItemView{r.titled(t, "First")}, cand)
		if _, _, err := r.svc.Ingest.DecideReviewEntry(r.ctx, r.uc, id, "approve", "", "", nil); err != nil {
			t.Fatal(err)
		}
		return id
	}
	other := r.rematches(t, []*model.ItemView{r.titled(t, "Second")}, offered(heldR2, heldG1, heldRec2, 2, 0), offered(heldR1, heldG1, heldRec2, 2, 0.01))
	r.wantShown(t, "before", r.uc, other, heldR2, "", "")
	done := approve()
	r.wantShown(t, "approved", r.uc, other, heldR1, "", "release 1")
	if _, _, err := r.svc.Ingest.RevertReviewEntry(r.ctx, r.uc, done); err != nil {
		t.Fatal(err)
	}
	r.wantShown(t, "taken back", r.uc, other, heldR2, "", "")
	approve()
	r.wantShown(t, "approved again", r.uc, other, heldR1, "", "release 1")
	r.trash(t, "First")
	r.wantShown(t, "deleted", r.uc, other, heldR2, "", "")
}

// An album that came by a scan moves the choice as a decision does, and the
// decision that names no candidate takes it.
func TestAnAlbumAScanBroughtMovesTheChoice(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	r.put(t, filepath.Join(r.main, "b"), "b1", onAlbum("Song", "Loose", 1, "", ""))
	r.scan(t, false)
	id := r.rematches(t, []*model.ItemView{r.titled(t, "Song")}, offered(heldR2, heldG1, heldRec1, 7, 0), offered(heldR1, heldG1, heldRec1, 7, 0.01))
	r.wantShown(t, "before the scan", r.uc, id, heldR2, "", "")
	r.put(t, filepath.Join(r.main, "one"), "a1", onAlbum("First", "One", 1, heldR1, heldG1))
	r.scan(t, false)
	r.wantShown(t, "after it", r.uc, id, heldR1, "", "release 1")
	e, _, err := r.svc.Ingest.DecideReviewEntry(r.ctx, r.uc, id, "approve", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.AppliedMBID != heldR1 {
		t.Errorf("approved as %s, want the release the library has, %s", e.AppliedMBID, heldR1)
	}
}

// Of one album's songs approved together the later follow the first onto its
// release, though each entry ranks another pressing first.
func TestALaterEntryOfABulkApprovalTakesTheFirstOnesRelease(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	var ids []string
	for i, title := range []string{"First", "Second", "Third"} {
		r.put(t, filepath.Join(r.main, title), title, onAlbum(title, "Loose "+title, 1, "", ""))
		r.scan(t, false)
		rec, no := heldUUID(5, i+1), i+1
		// Each its own pressing on top, the first one's near tied.
		cands := []reviewCandidateDoc{offered(heldUUID(4, i+1), heldG1, rec, no, 0)}
		if i > 0 {
			cands = append(cands, offered(heldR1, heldG1, rec, no, 0.01))
		}
		cands[0].Pairings[0].Title = title
		ids = append(ids, r.rematches(t, []*model.ItemView{r.titled(t, title)}, cands...))
	}
	for i, o := range r.svc.Ingest.DecideReviewBulk(r.ctx, r.uc, ids, "approve") {
		if !o.OK {
			t.Fatalf("entry %d: %s: %s", i, o.Code, o.Error)
		}
		e, err := r.svc.db.ReviewEntryByID(r.ctx, o.EntryID)
		if err != nil {
			t.Fatal(err)
		}
		if e.AppliedMBID != heldR1 {
			t.Errorf("entry %d was approved as %s, want the first one's %s", i, e.AppliedMBID, heldR1)
		}
	}
}

// A page of the queue reads the library once, whatever waits on it.
func TestAPageOfTheQueueReadsTheLibraryOnce(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	for i := range 4 {
		r.put(t, filepath.Join(r.main, fmt.Sprint(i)), fmt.Sprintf("s%d", i), onAlbum(fmt.Sprintf("Song %d", i), fmt.Sprintf("Album %d", i), 1, heldUUID(4, i), heldUUID(3, i)))
	}
	r.scan(t, false)
	libs := r.libraries(t)
	for i := range 50 {
		lib := ""
		if i%2 == 0 {
			lib = apiPID(PrefixLibrary, libs["lib"])
		}
		r.waits(t, "", lib, offered(heldUUID(4, i%5), heldUUID(3, i%5), heldRec1, 7, 0), offered(heldUUID(4, 30+i), heldUUID(3, i%4), heldRec1, 7, 0))
	}
	var reads atomic.Int32
	r.svc.Ingest.heldSongsHook = func() { reads.Add(1) }
	rows, _, err := r.svc.Ingest.ListReviewQueue(r.ctx, r.uc, reviewPending, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	marked := 0
	for _, row := range rows {
		if row.Best.InLibrary != nil {
			marked++
		}
	}
	if len(rows) != 50 || marked != 40 || reads.Load() != 1 {
		t.Errorf("%d rows, %d marked, in %d reads of the library; want 50, 40 and one", len(rows), marked, reads.Load())
	}
}

// shelf is a MusicBrainz whose searches find found, and which has known too,
// by id. It counts the lookups by id, and answers none while down.
type shelf struct {
	found, known []*match.Release
	// listed is what a recording search lists beside found.
	listed []match.ListedRecording
	// merged are the ids it answers with another release.
	merged map[string]*match.Release

	mu    sync.Mutex
	asked []string
	down  bool
	// asking runs during a lookup by id.
	asking func()
}

func (s *shelf) ReleaseByMBID(_ context.Context, mbid string) (*match.Release, error) {
	if s.asking != nil {
		s.asking()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, mbid)
	if s.down {
		return nil, errors.New("musicbrainz is down")
	}
	for _, r := range append(slices.Clone(s.found), s.known...) {
		if r.MBID == mbid {
			return r, nil
		}
	}
	return s.merged[mbid], nil
}

func (s *shelf) lookups() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

func (s *shelf) ReleasesByGroup(context.Context, string) ([]*match.Release, error) { return nil, nil }

func (s *shelf) LookupFingerprint(context.Context, match.Fingerprint) ([]match.FingerprintHit, error) {
	return nil, nil
}

func (s *shelf) SearchReleases(context.Context, string, string, int) ([]*match.Release, error) {
	return s.found, nil
}

func (s *shelf) SearchRecordings(context.Context, string, string, string, string) (match.RecordingSearch, error) {
	return match.RecordingSearch{Releases: s.found, Listed: s.listed}, nil
}

// quietWireOn is a release of group carrying "Quiet Wire" as its track no.
func quietWireOn(mbid, group string, no int) *match.Release {
	r := &match.Release{MBID: mbid, ReleaseGroupMBID: group, Title: "Copper Album", Artist: "Band", Year: 2021, Media: 1}
	for i := 1; i <= no; i++ {
		r.Tracks = append(r.Tracks, match.ReleaseTrack{RecordingMBID: heldUUID(6, i), Title: fmt.Sprintf("Track %d", i), Disc: 1, Position: i, DurationSec: 40})
	}
	r.Tracks[no-1] = match.ReleaseTrack{RecordingMBID: heldRec1, Title: "Quiet Wire", Disc: 1, Position: no, DurationSec: 2}
	return r
}

// openShelfRig is a rig matching against s, whose first library applies
// confident singles unseen.
func openShelfRig(t *testing.T, s *shelf) heldRig {
	t.Helper()
	r := openHeldRig(t, func(c *Config) { c.MatchSource = s })
	r.matching(t, matchingAuto)
	return r
}

// Two uploads of one song, as two videos title it.
const (
	quietWire      = "Quiet Wire"
	quietWireAgain = "Quiet Wire (Official Audio)"
)

// sends uploads a song to the first library to be identified, as audio of its
// own, and answers its entry.
func (r heldRig) sends(t *testing.T, title string, best bool) string {
	t.Helper()
	return r.sendsNaming(t, title, apiPID(PrefixLibrary, r.libraries(t)["lib"]), best)
}

// sendsNaming is sends for an upload naming library, "" for none.
func (r heldRig) sendsNaming(t *testing.T, title, library string, best bool) string {
	t.Helper()
	data, err := os.ReadFile(flacTagged(t, title, map[string]string{"TITLE": title, "ARTIST": "Band"}))
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	up, err := r.svc.Ingest.CreateUpload(r.ctx, r.uc, UploadCreateParams{FileName: title + ".flac", SizeBytes: int64(len(data)), MediaType: "music",
		LibraryPID: library, Identify: &yes, AcceptBest: &best})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Ingest.AppendUploadData(r.ctx, r.uc, up.ID, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	done, err := r.svc.Ingest.CompleteUpload(r.ctx, r.uc, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	return done.ReviewEntryID
}

// drain runs the identify worker until it has nothing left to do.
func (r heldRig) drain() {
	for r.svc.Ingest.DrainMatchQueue(r.ctx) {
	}
}

func (r heldRig) row(t *testing.T, id string) (wdb.ReviewEntry, reviewPayload) {
	t.Helper()
	e, err := r.svc.db.ReviewEntryByID(r.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var p reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &p); err != nil {
		t.Fatal(err)
	}
	return e, p
}

// An unseen apply takes the release the library has where the file fits it as
// well as the top.
func TestAnUnseenApplyTakesTheReleaseTheLibraryHas(t *testing.T) {
	t.Parallel()
	for _, best := range []bool{false, true} {
		t.Run(fmt.Sprintf("asked %t", best), func(t *testing.T) {
			t.Parallel()
			r := openShelfRig(t, &shelf{found: []*match.Release{quietWireOn(heldR1, heldG1, 3), quietWireOn(heldR2, heldG1, 3)}})
			r.put(t, filepath.Join(r.main, "one"), "a1", onAlbum("First", "Copper Album", 1, heldR2, heldG1))
			r.scan(t, false)
			id := r.sends(t, quietWire, best)
			r.drain()
			if e, p := r.row(t, id); e.Status != reviewAutoApplied || e.AppliedMBID != heldR2 {
				t.Errorf("the entry is %s as %q (withheld %q), want it applied as %s, which the library has", e.Status, e.AppliedMBID, p.AcceptBestWithheld, heldR2)
			}
		})
	}
}

// One song in two playlists downloaded together: neither copy was in the
// library when both were staged. The first is filed and the second waits.
func TestTheSameSongTwiceIsNotAutoApplied(t *testing.T) {
	t.Parallel()
	for _, best := range []bool{false, true} {
		t.Run(fmt.Sprintf("asked %t", best), func(t *testing.T) {
			t.Parallel()
			r := openShelfRig(t, &shelf{found: []*match.Release{quietWireOn(heldR1, heldG1, 3)}})
			first, second := r.sends(t, quietWire, best), r.sends(t, quietWireAgain, best)
			r.drain()
			if e, _ := r.row(t, first); e.Status != reviewAutoApplied {
				t.Fatalf("the first copy is %s, want it applied", e.Status)
			}
			e, p := r.row(t, second)
			if e.Status != reviewPending || p.AcceptBestWithheld != "" || p.ApplyFailed != "" {
				t.Fatalf("the second copy is %s (withheld %q, failed %q), want it waiting for a person", e.Status, p.AcceptBestWithheld, p.ApplyFailed)
			}
			r.wantShown(t, "the second copy", r.uc, second, heldR1, "release 1/1")
		})
	}
}

// Of two copies that waited for the catalog one is filed when it frees and the
// other left to a person, and an entry that fits a release a scan brought
// meanwhile takes that.
func TestAWaitForTheCatalogEndsWithTheChoiceAsItStands(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T, s *shelf) (heldRig, *atomic.Bool) {
		t.Helper()
		r, busy := openShelfRig(t, s), &atomic.Bool{}
		busy.Store(true)
		busyCatalog(r.svc, busy)
		return r, busy
	}
	waiting := func(t *testing.T, r heldRig, id string) {
		t.Helper()
		if e, p := r.row(t, id); e.Status != reviewPending || p.WaitingApply != heldR1 {
			t.Fatalf("the entry is %s, waiting to apply %q; want it waiting for the catalog", e.Status, p.WaitingApply)
		}
	}
	t.Run("the same song twice", func(t *testing.T) {
		t.Parallel()
		r, busy := open(t, &shelf{found: []*match.Release{quietWireOn(heldR1, heldG1, 3)}})
		first, second := r.sends(t, quietWire, true), r.sends(t, quietWireAgain, true)
		r.drain()
		waiting(t, r, first)
		waiting(t, r, second)
		retryNow(t, r.ctx, r.svc, busy, first)
		retryNow(t, r.ctx, r.svc, busy, second)
		// The job follower takes them up too, in whatever order.
		one, _ := r.row(t, first)
		two, _ := r.row(t, second)
		if got := []string{one.Status, two.Status}; !slices.Contains(got, reviewAutoApplied) || !slices.Contains(got, reviewPending) {
			t.Fatalf("the copies are %q, want one applied and the other left to a person", got)
		}
	})
	t.Run("a release a scan brought", func(t *testing.T) {
		t.Parallel()
		r, busy := open(t, &shelf{found: []*match.Release{quietWireOn(heldR1, heldG1, 3), quietWireOn(heldR2, heldG1, 3)}})
		id := r.sends(t, quietWire, true)
		r.drain()
		waiting(t, r, id)
		r.put(t, filepath.Join(r.main, "one"), "a1", onAlbum("First", "Copper Album", 1, heldR2, heldG1))
		r.scan(t, false)
		retryNow(t, r.ctx, r.svc, busy, id)
		if e, _ := r.row(t, id); e.Status != reviewAutoApplied || e.AppliedMBID != heldR2 {
			t.Fatalf("the entry is %s as %q, want it applied as %s", e.Status, e.AppliedMBID, heldR2)
		}
	})
	t.Run("one the matcher would not apply", func(t *testing.T) {
		t.Parallel()
		sure, unsure := quietWireOn(heldR1, heldG1, 3), quietWireOn(heldR2, heldG1, 3)
		sure.Tracks[2].DurationSec, unsure.Tracks[2].DurationSec = 6, 6.8
		r, busy := open(t, &shelf{found: []*match.Release{sure, unsure}})
		id := r.sends(t, quietWire, false)
		r.drain()
		waiting(t, r, id)
		r.put(t, filepath.Join(r.main, "one"), "a1", onAlbum("First", "Copper Album", 1, heldR2, heldG1))
		r.scan(t, false)
		retryNow(t, r.ctx, r.svc, busy, id)
		if e, p := r.row(t, id); e.Status != reviewPending || p.WaitingApply != "" {
			t.Fatalf("the entry is %s as %q, want it left to a person", e.Status, e.AppliedMBID)
		}
		r.wantShown(t, "left to a person", r.uc, id, heldR2, "", "release 1")
	})
}

// copperEdition is an edition of one album of n songs, the first eight the same
// recordings on every edition.
func copperEdition(mbid string, year, n int) *match.Release {
	r := &match.Release{MBID: mbid, ReleaseGroupMBID: heldG1, Title: "Copper Album", Artist: "Band", Year: year, Media: 1, Status: "Official"}
	for i := range n {
		r.Tracks = append(r.Tracks, match.ReleaseTrack{RecordingMBID: heldUUID(6, i+1), Title: copperTitles[i], Disc: 1, Position: i + 1, DurationSec: 2})
	}
	return r
}

var copperTitles = []string{"Harbour Lights", "Salt Road", "Paper Moon", "Long Way Down", "Glass Hill", "Northern Line", "Afterglow", "Ember",
	"Cold Water", "Sparrow", "Midnight Post", "Tin Roof"}

// copies puts songs of an edition in a folder of the first library, from the
// first-th to the last-th, naming the release where they are matched already.
func (r heldRig) copies(t *testing.T, folder, album string, e *match.Release, first, last int, matched bool) {
	t.Helper()
	for i := first; i <= last; i++ {
		tags := onAlbum(copperTitles[i-1], album, i, "", "")
		if matched {
			tags = onAlbum(copperTitles[i-1], album, i, e.MBID, e.ReleaseGroupMBID)
			tags["MUSICBRAINZ_TRACKID"] = e.Tracks[i-1].RecordingMBID
		}
		tags["DATE"] = fmt.Sprint(e.Year)
		r.put(t, filepath.Join(r.main, folder), fmt.Sprintf("%s-%d", folder, i), tags)
	}
}

// discovers scans what add puts into the library as it stands, and answers the
// one entry the sweep of discoveries opens, once the worker went by.
func (r heldRig) discovers(t *testing.T, add func()) string {
	t.Helper()
	sweep := func() {
		t.Helper()
		r.scan(t, false)
		if _, err := r.svc.Similarity.SweepDiscoveries(r.ctx); err != nil {
			t.Fatal(err)
		}
	}
	sweep()
	add()
	sweep()
	r.drain()
	rows, _, err := r.svc.Ingest.ListReviewQueue(r.ctx, r.uc, "", "", 50)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%d entries (%v), want the scanned album's", len(rows), err)
	}
	return rows[0].ID
}

// Somebody adds another edition of an album their server has matched: its files
// are in the library already, and the edition the library has is not theirs to
// wait for.
func TestASecondEditionOfAnAlbumAppliesItself(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		what         string
		have, adds   *match.Release
		songs        int
		album, title string
	}{
		{"the remaster beside the CD", copperEdition(heldR1, 1997, 8), copperEdition(heldR2, 2009, 8), 8, "Copper Album", "Copper Album (2009 Remaster)"},
		{"the album beside its deluxe edition", copperEdition(heldR1, 1997, 12), copperEdition(heldR2, 1997, 8), 8, "Copper Album (Deluxe Edition)", "Copper Album"},
		{"most of the album beside it", copperEdition(heldR1, 1997, 12), copperEdition(heldR2, 1997, 8), 7, "Copper Album (Deluxe Edition)", "Copper Album"},
	} {
		for _, bulk := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, bulk %t", c.what, bulk), func(t *testing.T) {
				t.Parallel()
				r := openShelfRig(t, &shelf{found: []*match.Release{c.have, c.adds}})
				if bulk {
					r.matching(t, matchingReview)
				}
				r.copies(t, "first", c.album, c.have, 1, len(c.have.Tracks), true)
				id := r.discovers(t, func() { r.copies(t, "second", c.title, c.adds, 1, c.songs, false) })
				want := reviewAutoApplied
				if bulk {
					if o := r.svc.Ingest.DecideReviewBulk(r.ctx, r.uc, []string{id}, "approve")[0]; !o.OK {
						t.Fatalf("a bulk approval answers %s: %s", o.Code, o.Error)
					}
					want = reviewApplied
				}
				if e, _ := r.row(t, id); e.Status != want || e.AppliedMBID != heldR2 {
					t.Errorf("the second edition is %s as %q, want it %s as its own release %s", e.Status, e.AppliedMBID, want, heldR2)
				}
			})
		}
	}
}

// A CD of the standard album goes in beside one bonus track of the deluxe
// edition: it is the standard album whole, and completes nothing.
func TestAWholeAlbumStaysTheReleaseItIs(t *testing.T) {
	t.Parallel()
	deluxe, standard := copperEdition(heldR1, 1997, 12), copperEdition(heldR2, 1997, 8)
	for _, c := range []struct {
		what string
		last int
		want string
	}{{"whole", 8, heldR2}, {"but for one song", 7, heldR1}} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			r := openShelfRig(t, &shelf{found: []*match.Release{deluxe, standard}})
			r.matching(t, matchingReview)
			r.copies(t, "bonus", "Copper Album (Deluxe Edition)", deluxe, 9, 9, true)
			id := r.discovers(t, func() { r.copies(t, "cd", "Copper Album", standard, 1, c.last, false) })
			if _, best := r.shown(t, r.uc, id); best != c.want {
				t.Errorf("the album's best is %s, want %s", best, c.want)
			}
		})
	}
	t.Run("unseen", func(t *testing.T) {
		t.Parallel()
		r := openShelfRig(t, &shelf{found: []*match.Release{deluxe, standard}})
		r.copies(t, "bonus", "Copper Album (Deluxe Edition)", deluxe, 9, 9, true)
		id := r.discovers(t, func() { r.copies(t, "cd", "Copper Album", standard, 1, 8, false) })
		if e, _ := r.row(t, id); e.Status != reviewAutoApplied || e.AppliedMBID != heldR2 {
			t.Errorf("the CD is %s as %q, want it applied as the album it is, %s", e.Status, e.AppliedMBID, heldR2)
		}
	})
}

// A collection that is only scanned stands beside the library imports go to, as
// the guide has it. An upload lands in the second whichever of the two it names.
func TestAnImportIsMeasuredAgainstWhereItLands(t *testing.T) {
	t.Parallel()
	for _, named := range []string{"", "other"} {
		t.Run("naming "+cmp.Or(named, "none"), func(t *testing.T) {
			t.Parallel()
			r := openShelfRig(t, &shelf{found: []*match.Release{quietWireOn(heldR1, heldG1, 3), quietWireOn(heldR2, heldG1, 3)}})
			r.matching(t, matchingReview)
			library := ""
			if named != "" {
				library = apiPID(PrefixLibrary, r.libraries(t)[named])
			}
			r.put(t, r.other, "a1", onAlbum("First", "Copper Album", 9, heldR2, heldG1))
			r.scan(t, false)
			first := r.sendsNaming(t, quietWire, library, false)
			r.drain()
			r.wantShown(t, "an album of the collection alone", r.uc, first, heldR1, "", "")

			r.trash(t, "First")
			if _, _, err := r.svc.Ingest.DecideReviewEntry(r.ctx, r.uc, first, "approve", heldR1, "", nil); err != nil {
				t.Fatal(err)
			}
			second := r.sendsNaming(t, "Track 1", library, false)
			r.drain()
			r.wantShown(t, "beside the first song's", r.uc, second, heldR1, "release 1", "")
			if got := r.titled(t, quietWire).LibraryPID; got != r.libraries(t)["lib"] {
				t.Errorf("the first song lies in library %s, want the one imports go to", got)
			}
		})
	}
}

// The server stops while an apply that waited for the catalog stands behind
// another entry's: the next start takes it up again.
func TestAStopKeepsAWaitStandingBehindAnotherApply(t *testing.T) {
	t.Parallel()
	r, busy := openShelfRig(t, &shelf{found: []*match.Release{quietWireOn(heldR1, heldG1, 3)}}), &atomic.Bool{}
	busy.Store(true)
	busyCatalog(r.svc, busy)
	id := r.sends(t, quietWire, true)
	r.drain()
	r.svc.Ingest.unseenMu.Lock()
	ctx, stop := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.svc.Ingest.importDeclinedEntry(ctx, id)
	}()
	waitFor(t, func() bool {
		release, free := r.svc.Ingest.claimEntry(id)
		if free {
			release()
		}
		return !free
	}, "the waiting apply taken up")
	stop()
	r.svc.Ingest.unseenMu.Unlock()
	<-done
	waits, err := r.svc.db.ReviewEntriesWaitingForCatalog(r.ctx)
	if err != nil || !slices.Contains(waits, id) {
		t.Errorf("a restart takes up %v (%v), want the entry %s", waits, err, id)
	}
}

// A bulk approval leaves the second copy of a song to a person, who may still
// approve it alone.
func TestABulkApprovalLeavesTheSameSongTwice(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T, found ...*match.Release) heldRig {
		t.Helper()
		r := openShelfRig(t, &shelf{found: found})
		r.matching(t, matchingReview)
		return r
	}
	left := func(t *testing.T, r heldRig, o BulkOutcome) {
		t.Helper()
		if o.OK || o.Code != string(KindConflict) || o.Params["reason"] != "track-held" {
			t.Fatalf("the second copy = %+v, want it left for the album having the song", o)
		}
		if e, _ := r.row(t, o.EntryID); e.Status != reviewPending {
			t.Fatalf("the second copy is %s, want it waiting", e.Status)
		}
		if _, _, err := r.svc.Ingest.DecideReviewEntry(r.ctx, r.uc, o.EntryID, "approve", "", "", nil); err != nil {
			t.Fatalf("a person's own approve: %v", err)
		}
	}
	t.Run("together", func(t *testing.T) {
		t.Parallel()
		r := open(t, quietWireOn(heldR1, heldG1, 3))
		ids := []string{r.sends(t, quietWire, false), r.sends(t, quietWireAgain, false)}
		r.drain()
		out := r.svc.Ingest.DecideReviewBulk(r.ctx, r.uc, ids, "approve")
		if !out[0].OK {
			t.Fatalf("the first copy: %s: %s", out[0].Code, out[0].Error)
		}
		left(t, r, out[1])
	})
	// The pressing the library has stays the best though it has the song, which
	// must not be put on the one ranked first instead.
	t.Run("another pressing ranked first", func(t *testing.T) {
		t.Parallel()
		r := open(t, quietWireOn(heldR1, heldG1, 3), quietWireOn(heldR2, heldG1, 3))
		song := onAlbum("Quiet Wire", "Copper Album", 3, heldR2, heldG1)
		song["MUSICBRAINZ_TRACKID"] = heldRec1
		id := r.sends(t, quietWire, false)
		r.put(t, filepath.Join(r.main, "one"), "a1", song)
		r.scan(t, false)
		r.drain()
		r.wantShown(t, "the second copy", r.uc, id, heldR2, "", "release 1/1")
		left(t, r, r.svc.Ingest.DecideReviewBulk(r.ctx, r.uc, []string{id}, "approve")[0])
	})
}
