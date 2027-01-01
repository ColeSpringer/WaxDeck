package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/meta"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel/tag"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

// fakeCredits answers a release's credits, or fail.
type fakeCredits struct {
	mu       sync.Mutex
	releases map[string]providers.ReleaseCredits
	fail     error
	asked    []string
}

func (c *fakeCredits) ask(_ context.Context, mbid string) (providers.ReleaseCredits, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, mbid)
	return c.releases[mbid], c.fail
}

// recordingOf is the id of the nth recording of a release told apart by of.
func recordingOf(of, n int) string { return fmt.Sprintf("%08d-0000-4000-8000-%012d", of, n) }

type roleNames = map[model.ContributorRole][]string

// creditedRelease is a release's first recordings, each with genres and roles.
func creditedRelease(of int, recordings ...providers.RecordingCredits) providers.ReleaseCredits {
	out := providers.ReleaseCredits{}
	for i, r := range recordings {
		out[recordingOf(of, i+1)] = r
	}
	return out
}

// tripHop is a song as MusicBrainz credits it.
var tripHop = providers.RecordingCredits{
	Genres: []string{"trip hop", "electronic", "downtempo", "acid jazz"},
	Roles:  roleNames{model.RoleWriter: {"Geoff Barrow", "Beth Gibbons"}, model.RoleComposer: {"Adrian Utley"}, model.RoleProducer: {"Portishead"}},
}

const tripHopState = "Trip Hop; Electronic; Downtempo | composer Adrian Utley | producer Portishead | writer Geoff Barrow, Beth Gibbons"

func openCreditsFixture(t *testing.T, credits *fakeCredits, tracks ...approvalTrack) tracksFixture {
	t.Helper()
	return openApprovalTracksWith(t, nil, func(c *Config) { c.ReleaseCredits = credits.ask }, tracks...)
}

// recordedCandidate is candidateOver naming the recordings of the release told
// apart by of.
func recordedCandidate(of int, release, group string, titles ...string) reviewCandidateDoc {
	c := candidateOver(release, group, titles...)
	for i := range c.Pairings {
		c.Pairings[i].RecordingMBID = recordingOf(of, i+1)
	}
	return c
}

// drain runs the identify worker until it finds nothing to do.
func (f tracksFixture) drain(t *testing.T) {
	t.Helper()
	for n := 0; f.svc.Ingest.DrainMatchQueue(f.ctx); n++ {
		if n > 20 {
			t.Fatal("the identify worker never comes to rest")
		}
	}
}

// credited is an item's genre and the people it credits but its artists, as
// the catalog has them, and then its file.
func (f tracksFixture) credited(t *testing.T, i int) (catalog, file string) {
	t.Helper()
	it := f.item(t, i)
	credits, err := f.svc.lib.Credits(f.ctx, it.PID)
	if err != nil {
		t.Fatal(err)
	}
	catalog, file = it.Genre, strings.Join(fileTags(t, f.paths[i], tag.Genre), "; ")
	for _, role := range []model.ContributorRole{model.RoleComposer, model.RoleProducer, model.RoleWriter} {
		var names []string
		for _, c := range credits {
			if c.Role == role {
				names = append(names, c.Name)
			}
		}
		if len(names) > 0 {
			catalog += " | " + string(role) + " " + strings.Join(names, ", ")
		}
		key, _ := meta.RoleTagKey(role)
		if in := fileTags(t, f.paths[i], tag.Key(key)); len(in) > 0 {
			file += " | " + string(role) + " " + strings.Join(in, ", ")
		}
	}
	return catalog, file
}

func (f tracksFixture) wantCredited(t *testing.T, when string, i int, want string) {
	t.Helper()
	if catalog, file := f.credited(t, i); catalog != want || file != want {
		t.Errorf("%s, track %d is\n%s, its file\n%s, want both\n%s", when, i, catalog, file, want)
	}
}

func (f tracksFixture) owedCredits(t *testing.T) []wdb.OwedLookup {
	t.Helper()
	owed, err := f.svc.db.OwedLookups(f.ctx, wdb.OwedCredits)
	if err != nil {
		t.Fatal(err)
	}
	return owed
}

// askAgain makes what is owed due.
func (f tracksFixture) askAgain(t *testing.T) {
	t.Helper()
	for _, o := range f.owedCredits(t) {
		o.NextAtNS = 0
		if err := f.svc.db.PutOffOwedLookup(f.ctx, o); err != nil {
			t.Fatal(err)
		}
	}
}

func (f tracksFixture) setCredit(t *testing.T, i int, role model.ContributorRole, names ...string) {
	t.Helper()
	if _, err := f.svc.Editor.SetItemCredits(f.ctx, f.uc, itemAPIPID(f.items[i]), string(role), names, MetadataEditParams{WriteBack: true, Lock: true}); err != nil {
		t.Fatal(err)
	}
}

// An approval asks for no credits itself. The worker asks for its release once
// and gives each track what it lacks, in the file too. A genre, a composer and a
// producer the file came with show and stay.
func TestAnApprovalFillsCreditsAndGenresLater(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"},
		approvalTrack{title: "Two", album: "Before", tags: map[string]string{"GENRE": "Polka", "COMPOSER": "Their Composer", "PRODUCER": "Their Own"}})
	f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One", "Two"), 0, 1)
	f.wantCredited(t, "approved", 0, "")
	f.wantCredited(t, "approved", 1, "Polka | composer Their Composer | producer Their Own")
	if len(credits.asked) != 0 || len(f.owedCredits(t)) != 2 {
		t.Fatalf("approved, %q were asked and %d are owed, want none and both tracks", credits.asked, len(f.owedCredits(t)))
	}
	f.drain(t)
	f.wantCredited(t, "paid", 0, tripHopState)
	f.wantCredited(t, "paid", 1, "Polka | composer Their Composer | producer Their Own | writer Geoff Barrow, Beth Gibbons")
	if !slices.Equal(credits.asked, []string{approvedRelease}) || len(f.owedCredits(t)) != 0 {
		t.Errorf("paid, %q were asked and %d are owed, want the release once and nothing", credits.asked, len(f.owedCredits(t)))
	}
	for _, field := range []string{"genre", model.CreditField(model.RoleWriter)} {
		if p := fieldRow(t, f.ctx, f.svc, f.items[0].PID, field); !p.Locked || p.Source != model.SourceEnrichment || p.Provider != reviewMatchProvider {
			t.Errorf("%s = %+v, want it MusicBrainz's, locked", field, p)
		}
	}
}

// A genre a person emptied and locked, before the approval or since, stays
// empty.
func TestALateGenreLeavesALockedEmptyOneAlone(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop, tripHop, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before", tags: map[string]string{"GENRE": "Polka"}},
		approvalTrack{title: "Two", album: "Before", tags: map[string]string{"GENRE": "Polka"}}, approvalTrack{title: "Three", album: "Before"})
	f.typeAndLock(t, 0, map[string]string{"genre": ""})
	f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One", "Two", "Three"), 0, 1, 2)
	f.typeAndLock(t, 1, map[string]string{"genre": ""})
	f.drain(t)
	for i, want := range []string{"", "", "Trip Hop; Electronic; Downtempo"} {
		if got := f.item(t, i).Genre; got != want {
			t.Errorf("track %d's genre = %q, want %q", i, got, want)
		}
	}
}

// So does a person's credit, one that says nobody included, and the roles
// beside it are filled.
func TestALateCreditLeavesAPersonsAlone(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before", tags: map[string]string{"COMPOSER": "File Composer"}})
	f.setCredit(t, 0, model.RoleProducer, "Somebody Else")
	f.setCredit(t, 0, model.RoleComposer)
	f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	f.drain(t)
	f.wantCredited(t, "paid", 0, "Trip Hop; Electronic; Downtempo | producer Somebody Else | writer Geoff Barrow, Beth Gibbons")
}

// A revert takes off what came late, and what is still owed never comes.
func TestARevertRemovesLateCreditsAndGenres(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"})
	before := f.states(t)
	for _, paid := range []bool{true, false} {
		id, _ := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
		if paid {
			f.drain(t)
			f.wantCredited(t, "paid", 0, tripHopState)
		}
		f.revert(t, id)
		f.wantStates(t, fmt.Sprintf("reverted, paid %v", paid), before)
		f.drain(t)
		f.wantCredited(t, fmt.Sprintf("reverted, paid %v", paid), 0, "")
	}
}

// A genre and a credit a person set since stay, and the rest goes.
func TestARevertKeepsAGenreSetSince(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"})
	id, _ := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	f.drain(t)
	f.wantCredited(t, "paid", 0, tripHopState)
	f.typeAndLock(t, 0, map[string]string{"genre": "Trip Hop"})
	f.setCredit(t, 0, model.RoleWriter, "Geoff Barrow")
	f.revert(t, id)
	f.wantCredited(t, "reverted", 0, "Trip Hop | writer Geoff Barrow")
}

// A match to another recording takes the place of the one before: what that
// gave late goes with the approval, the new release's comes, and undoing it
// brings the first's back, as it stood.
func TestARematchReplacesLateCreditsAndGenres(t *testing.T) {
	t.Parallel()
	house := providers.RecordingCredits{Genres: []string{"house"}, Roles: roleNames{model.RoleProducer: {"Another"}}}
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{
		approvedRelease: creditedRelease(1, tripHop), rematchRelease: creditedRelease(2, house)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"})
	before := f.states(t)
	first, _ := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	f.drain(t)
	paid := f.states(t)
	stopped := f.stopRematch(t, true, recordedCandidate(2, rematchRelease, rematchGroup, "One"), 0)
	f.wantCredited(t, "stopped", 0, "")
	f.decide(t, stopped, "skip")
	f.wantStates(t, "the stopped one skipped", paid)
	f.wantCredited(t, "the stopped one skipped", 0, tripHopState)
	second, _ := f.approve(t, recordedCandidate(2, rematchRelease, rematchGroup, "One"), 0)
	f.wantCredited(t, "matched again", 0, "")
	f.drain(t)
	f.wantCredited(t, "paid again", 0, "House | producer Another")
	f.revert(t, second)
	f.wantStates(t, "the second undone", paid)
	f.wantCredited(t, "the second undone", 0, tripHopState)
	f.revert(t, first)
	f.wantStates(t, "both undone", before)
	f.wantCredited(t, "both undone", 0, "")
}

// What an approval owes is no longer given once its album names another
// release.
func TestCreditsOfAReleaseTheAlbumLeftNeverCome(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"})
	f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	f.editAlbum(t, 0, true, map[string]string{"mbid": rematchRelease})
	f.drain(t)
	f.wantCredited(t, "on another release", 0, "")
	if owed := f.owedCredits(t); len(owed) != 0 {
		t.Errorf("%+v is still owed", owed)
	}
}

// While MusicBrainz does not answer, what two approvals of a release are owed
// is put off, for longer each time. A source left alone, and an entry in use,
// cost no attempt. It is paid with one request once there is an answer, and
// forgotten after a week without one.
func TestOwedCreditsSurviveAnOutage(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{fail: errors.New("timed out"),
		releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"}, approvalTrack{title: "Two", album: "Other"})
	cand := recordedCandidate(1, approvedRelease, approvedGroup, "One", "Two")
	one, two := cand, cand
	one.Pairings, two.Pairings = cand.Pairings[:1], slices.Clone(cand.Pairings[1:])
	two.Pairings[0].TrackIndex = 0
	first, _ := f.approve(t, one, 0)
	f.approve(t, two, 1)

	put := func(when string, asked, attempts int, from, to time.Duration) {
		t.Helper()
		began := time.Now()
		f.drain(t)
		if len(credits.asked) != asked {
			t.Fatalf("%s: %d requests, want %d", when, len(credits.asked), asked)
		}
		owed := f.owedCredits(t)
		if len(owed) != 2 {
			t.Fatalf("%s: %d are owed, want both", when, len(owed))
		}
		for _, o := range owed {
			if in := time.Unix(0, o.NextAtNS).Sub(began); o.Attempts != attempts || in < from || in > to {
				t.Errorf("%s: %d attempts and the next in %s, want %d and in %s to %s", when, o.Attempts, in, attempts, from, to)
			}
		}
	}
	put("no answer", 1, 1, 50*time.Second, 2*time.Minute)
	put("not due", 1, 1, 50*time.Second, 2*time.Minute)
	f.askAgain(t)
	put("no answer again", 2, 2, 110*time.Second, 3*time.Minute)
	f.askAgain(t)
	credits.fail = &providers.RestingError{Source: "musicbrainz", Until: time.Now().Add(20 * time.Minute)}
	put("left alone", 3, 2, 19*time.Minute, 21*time.Minute)

	f.askAgain(t)
	credits.fail = nil
	release, ok := f.svc.Ingest.claimEntry(first)
	if !ok {
		t.Fatal("the entry is in use")
	}
	f.drain(t)
	f.wantCredited(t, "in use", 0, "")
	f.wantCredited(t, "beside one in use", 1, tripHopState)
	if owed := f.owedCredits(t); len(owed) != 1 || owed[0].Attempts != 2 || time.Until(time.Unix(0, owed[0].NextAtNS)) > time.Minute {
		t.Errorf("in use, %+v is owed, want the entry's track again in a moment", owed)
	}
	release()
	f.askAgain(t)
	f.drain(t)
	f.wantCredited(t, "paid", 0, tripHopState)
	if len(credits.asked) != 5 {
		t.Errorf("%d requests, want one for the release each time", len(credits.asked))
	}

	f.approve(t, recordedCandidate(2, rematchRelease, rematchGroup, "One"), 0)
	credits.fail = errors.New("timed out")
	owed := f.owedCredits(t)[0]
	entry, err := f.svc.db.ReviewEntryByID(f.ctx, owed.EntryID)
	if err != nil {
		t.Fatal(err)
	}
	owed.CreatedAtNS = time.Now().Add(-8 * 24 * time.Hour).UnixNano()
	if err := f.svc.db.ApplyReviewEntry(f.ctx, entry, []wdb.OwedLookup{owed}); err != nil {
		t.Fatal(err)
	}
	f.drain(t)
	if owed := f.owedCredits(t); len(owed) != 0 {
		t.Errorf("a week on, %+v is owed, want nothing", owed)
	}
}

// A run that stopped between the catalog and the file is finished by the next.
func TestAStoppedPaymentIsFinished(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"})
	id, _ := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	owed := f.owedCredits(t)
	f.drain(t)
	// As the stop leaves it: the genre in the catalog alone, and still owed.
	if err := f.svc.lib.EditFields(f.ctx, f.items[0].PID, map[string]string{"genre": ""}, waxbin.EditOptions{Force: true, Source: model.SourceTag, Lock: model.LockOff, WriteBack: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.lib.EditFields(f.ctx, f.items[0].PID, map[string]string{"genre": "Trip Hop; Electronic; Downtempo"},
		waxbin.EditOptions{Source: model.SourceEnrichment, Provider: reviewMatchProvider, Lock: model.LockOn}); err != nil {
		t.Fatal(err)
	}
	entry, err := f.svc.db.ReviewEntryByID(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.db.ApplyReviewEntry(f.ctx, entry, owed); err != nil {
		t.Fatal(err)
	}
	f.drain(t)
	f.wantCredited(t, "finished", 0, tripHopState)
}

// Filling an album in gives its tracks their credits and genres too, one with
// no recording id by its disc and number, and undoing the approval that put
// them on the release takes them off. A lookup that fails leaves what the
// release's own gave.
func TestFillingAnAlbumInGivesItsTracksGenres(t *testing.T) {
	t.Parallel()
	for _, rename := range []bool{false, true} {
		t.Run(fmt.Sprintf("the vocabulary changed %v", rename), func(t *testing.T) {
			t.Parallel()
			rel := pressing(approvedRelease, "", "Their Label", 2)
			rel.Tracks[0].RecordingMBID, rel.Tracks[1].RecordingMBID = recordingOf(1, 1), recordingOf(1, 2)
			credits := &fakeCredits{fail: errors.New("timed out"),
				releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop, tripHop)}}
			f := openApprovalTracksWith(t, nil, func(c *Config) { c.MatchSource, c.ReleaseCredits = knownReleases(rel), credits.ask },
				approvalTrack{title: "One", album: "Filled"}, approvalTrack{title: "Two", album: "Filled"})
			before := f.states(t)
			cand := recordedCandidate(1, approvedRelease, approvedGroup, "One", "Two")
			cand.Pairings[1].RecordingMBID = ""
			id, _ := f.approve(t, cand, 0, 1)
			if err := f.svc.db.DropOwedOf(f.ctx, id); err != nil {
				t.Fatal(err)
			}
			album := apiPID(PrefixAlbum, f.item(t, 0).AlbumPID)
			out, err := f.svc.Ingest.FillAlbum(f.ctx, album, true)
			if err != nil || out.Unanswered || !out.CreditsUnanswered || !slices.Equal(out.Filled, []string{"label", "track_total", "disc_total"}) {
				t.Fatalf("with no answer for the credits: %+v, %v; want the rest filled and that said", out, err)
			}
			credits.fail = nil
			f.fill(t, album, true, "genre", "credits")
			for i := range f.items {
				f.wantCredited(t, "filled", i, tripHopState)
			}
			f.fill(t, album, true)
			if rename {
				f.renameElectronic(t)
				f.wantGenre(t, "respelled", 0, tripHopRespelled)
			}
			f.revert(t, id)
			f.wantStates(t, "reverted", before)
			for i := range f.items {
				f.wantCredited(t, "reverted", i, "")
			}
		})
	}
}

// MusicBrainz answers for a release it merged into another with the other,
// under its id. The album keeps its own.
func TestFillingAnAlbumOfAMergedReleaseGivesItsTracksGenres(t *testing.T) {
	t.Parallel()
	const merged = "3c9e1f7a-5b2d-4e8c-9a6f-0d1b2c3e4f5a"
	rel := pressing(approvedRelease, "", "Their Label", 1)
	rel.Tracks[0].RecordingMBID = recordingOf(1, 1)
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop)}}
	f := openApprovalTracksWith(t, nil, func(c *Config) {
		c.MatchSource, c.ReleaseCredits = &fillReleases{ask: func(context.Context, string) (*match.Release, error) { return rel, nil }}, credits.ask
	}, approvalTrack{title: "One", album: "Filled", tags: map[string]string{"MUSICBRAINZ_ALBUMID": merged, "TRACKNUMBER": "1"}})
	f.fill(t, apiPID(PrefixAlbum, f.item(t, 0).AlbumPID), true, "label", "track_total", "disc_total", "genre", "credits")
	f.wantCredited(t, "filled", 0, tripHopState)
}

// What a person approves goes ahead of what a scan found.
func TestCreditsComeBeforeAScansIdentifications(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"}, approvalTrack{title: "Two", album: "Scanned"})
	scanned := pendingMatch(t, f.ctx, f.svc, reviewCandidateDoc{}, f.items[1])
	scanned.Identifying = true
	if err := f.svc.db.UpdateReviewEntry(f.ctx, scanned); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.db.Writer().ExecContext(f.ctx, `INSERT INTO match_queue (entry_id, priority) VALUES (?, 1)`, scanned.ID); err != nil {
		t.Fatal(err)
	}
	f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	if !f.svc.Ingest.DrainMatchQueue(f.ctx) || len(credits.asked) != 1 {
		t.Fatalf("the first step asked %v for credits, want the approval's", credits.asked)
	}
	f.wantCredited(t, "ahead of the scan", 0, tripHopState)
	if !f.svc.Ingest.DrainMatchQueue(f.ctx) {
		t.Fatal("the scan's job did not follow")
	}
}

// A track whose file is out of reach is given its credits in the catalog all the
// same, and the entry names the file.
func TestCreditsForAFileOutOfReachGoToTheCatalog(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"})
	id, _ := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	if err := os.Chmod(f.paths[0], 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.paths[0], 0o644) })
	f.drain(t)
	if owed := f.owedCredits(t); len(owed) != 0 {
		t.Fatalf("still owed: %+v", owed)
	}
	if it := f.item(t, 0); it.Genre != "Trip Hop; Electronic; Downtempo" {
		t.Errorf("the track's genre = %q", it.Genre)
	}
	all, err := f.svc.lib.Credits(f.ctx, f.items[0].PID)
	if err != nil {
		t.Fatal(err)
	}
	if got := creditNames(all, model.RoleProducer); !slices.Equal(got, []string{"Portishead"}) {
		t.Errorf("producers = %q", got)
	}
	if _, p := decidedEntry(t, f.ctx, f.svc, id); len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], filepath.Base(f.paths[0])) {
		t.Errorf("the entry keeps %q, want the file named once", p.Warnings)
	}
}

// Files that did not take what came late are named on the entry, as they are
// for what the approval wrote itself.
func TestFilesThatRefuseLateCreditsAreNamed(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"})
	id, warnings := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	if len(warnings) != 0 {
		t.Fatalf("the approval says %q", warnings)
	}
	dir := filepath.Dir(f.paths[0])
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	f.drain(t)
	if catalog, _ := f.credited(t, 0); catalog != tripHopState {
		t.Fatalf("the catalog has %q", catalog)
	}
	if _, p := decidedEntry(t, f.ctx, f.svc, id); len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], filepath.Base(f.paths[0])) {
		t.Errorf("the entry keeps %q, want the file named once", p.Warnings)
	}
}

// An undo pressed while an album's credits are written is let in between
// tracks, and leaves none.
func TestAnUndoIsLetInWhileCreditsAreWritten(t *testing.T) {
	t.Parallel()
	var tracks []approvalTrack
	var titles []string
	var recordings []providers.RecordingCredits
	for i := range 3 * lateChunk {
		title := fmt.Sprintf("Song %02d", i)
		tracks, titles, recordings = append(tracks, approvalTrack{title: title, album: "Long"}), append(titles, title), append(recordings, tripHop)
	}
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, recordings...)}}
	f := openCreditsFixture(t, credits, tracks...)
	all := make([]int, len(tracks))
	for i := range all {
		all[i] = i
	}
	id, _ := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, titles...), all...)
	undone := make(chan error, 1)
	chunks := 0
	f.svc.Ingest.joinStepHook = func(what string) error {
		if what != "late credits" {
			return nil
		}
		if chunks++; chunks == 1 {
			by, _ := f.svc.Ingest.deciding.Load(id)
			go func() {
				_, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id)
				undone <- err
			}()
			for p := by.(*payment); !p.wanted.Load(); time.Sleep(time.Millisecond) {
			}
		}
		return nil
	}
	f.svc.Ingest.DrainMatchQueue(f.ctx)
	if chunks == 0 {
		t.Fatal("the album was written in one go")
	}
	if err := <-undone; err != nil {
		t.Fatalf("the undo: %v", err)
	}
	if chunks > 1 {
		t.Errorf("%d chunks were written with an undo waiting, want one", chunks)
	}
	for i := range tracks {
		f.wantCredited(t, "undone", i, "")
	}
	if owed := f.owedCredits(t); len(owed) != 0 {
		t.Errorf("still owed: %+v", owed)
	}
}
