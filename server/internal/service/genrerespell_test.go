package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"

	"github.com/colespringer/waxdeck/server/internal/providers"
)

// What becomes of a genre an approval gave once the vocabulary changes.

// tripHopRespelled is tripHop's genres once the vocabulary calls Electronic Electronica.
const tripHopRespelled = "Trip Hop; Electronica; Downtempo"

// renameElectronic changes the vocabulary so, and has the clean-up go by it.
func (f tracksFixture) renameElectronic(t *testing.T) {
	t.Helper()
	if _, err := f.svc.Reads.PutGenreTree(f.ctx, f.uc, []GenreNodeDTO{{Name: "Trip Hop"}, {Name: "House"}, {Name: "Electronica", Aliases: []string{"Electronic"}}}); err != nil {
		t.Fatal(err)
	}
	f.sweepGenres(t)
}

func (f tracksFixture) sweepGenres(t *testing.T) {
	t.Helper()
	for more := true; more; {
		rep, err := f.svc.Reads.SweepGenres(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		more = rep.More
	}
}

func (f tracksFixture) wantGenre(t *testing.T, when string, i int, want string) {
	t.Helper()
	if got := f.item(t, i).Genre; got != want {
		t.Errorf("%s, track %d is %q, want %q", when, i, got, want)
	}
}

// A genre the vocabulary respelled is still the approval's: a match to another
// recording takes its place, and undoing that one brings it back.
func TestARematchReplacesAGenreTheVocabularyRespelled(t *testing.T) {
	t.Parallel()
	house := providers.RecordingCredits{Genres: []string{"house"}}
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{
		approvedRelease: creditedRelease(1, tripHop), rematchRelease: creditedRelease(2, house)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"})
	before := f.states(t)
	first, _ := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	f.drain(t)
	f.renameElectronic(t)
	f.wantGenre(t, "respelled", 0, tripHopRespelled)
	second, _ := f.approve(t, recordedCandidate(2, rematchRelease, rematchGroup, "One"), 0)
	f.wantGenre(t, "matched again", 0, "")
	f.drain(t)
	f.wantGenre(t, "paid again", 0, "House")
	f.revert(t, second)
	f.wantGenre(t, "the second undone", 0, tripHopRespelled)
	f.revert(t, first)
	f.wantStates(t, "both undone", before)
	f.wantCredited(t, "both undone", 0, "")
}

// Another edition of the same recording leaves the genre alone, so its undo
// does too, though the respelling came after it.
func TestUndoingAnotherEditionKeepsARespelledGenre(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{
		approvedRelease: creditedRelease(1, tripHop), rematchRelease: creditedRelease(1, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"})
	first, _ := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	f.drain(t)
	second, _ := f.approve(t, recordedCandidate(1, rematchRelease, rematchGroup, "One"), 0)
	f.drain(t)
	f.renameElectronic(t)
	f.wantGenre(t, "respelled", 0, tripHopRespelled)
	f.revert(t, second)
	f.wantGenre(t, "the second undone", 0, tripHopRespelled)
	f.revert(t, first)
	f.wantCredited(t, "both undone", 0, "")
}

// A change of the vocabulary respells the genre an approval gave, as it does a
// file's, unless a person pressed its lock. It stays locked, and the file is
// not behind for it. Undone after, the approval takes the genre along whatever
// it reads by then.
func TestTheVocabularyReachesAnApprovalsGenre(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"}, approvalTrack{title: "Two", album: "Before"})
	before := f.states(t)
	id, _ := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One", "Two"), 0, 1)
	f.drain(t)
	if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, itemAPIPID(f.items[1]), []string{"genre"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Reads.PutGenreTree(f.ctx, f.uc, []GenreNodeDTO{{Name: "Trip Hop"}, {Name: "House"}, {Name: "Electronica", Aliases: []string{"Electronic"}}}); err != nil {
		t.Fatal(err)
	}
	task, err := f.svc.Reads.StartGenreNormalize(f.ctx, f.uc, true)
	if err != nil {
		t.Fatal(err)
	}
	for f.svc.Tools.DrainToolTasks(f.ctx) {
	}
	var dry genreNormalizeSummary
	if err := json.Unmarshal([]byte(storedTask(t, f.ctx, f.svc, task.ID).Summary), &dry); err != nil {
		t.Fatal(err)
	}
	if dry.Normalized != 1 || dry.Locked != 1 {
		t.Errorf("a dry run finds %d to respell and %d locked, want one of each", dry.Normalized, dry.Locked)
	}
	f.renameElectronic(t)
	f.wantGenre(t, "after the change", 0, tripHopRespelled)
	f.wantGenre(t, "after the change", 1, "Trip Hop; Electronic; Downtempo")
	rows, err := f.svc.Ingest.itemRowsOf(f.ctx, f.items[0].PID)
	if err != nil {
		t.Fatal(err)
	}
	if !rows.genreGiven() || !rows.rows["genre"].Locked {
		t.Errorf("the respelled genre is %+v, want it the approval's, locked as it was", rows.rows["genre"])
	}
	if drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, f.item(t, 0)); err != nil || drift.any() {
		t.Errorf("the file is behind by %+v (%v), want nothing owed", drift, err)
	}
	findings, err := f.svc.Health.fileDiagnosticRules(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rules, _ := f.svc.Health.itemFileRules(f.ctx, f.item(t, 0), findings, nil); slices.Contains(rules, ruleWriteUnsynced) {
		t.Errorf("Health lists the track under %q, want it left out", rules)
	}
	if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, itemAPIPID(f.items[1]), []string{"genre"}, false); err != nil {
		t.Fatal(err)
	}
	f.revert(t, id)
	f.wantStates(t, "reverted", before)
	for i := range f.items {
		if catalog, file := f.credited(t, i); catalog != "" || file != "" {
			t.Errorf("reverted, track %d is %q, its file %q, want neither", i, catalog, file)
		}
	}
}

// readOnly sets every library so, or back.
func (f tracksFixture) readOnly(t *testing.T, on bool) {
	t.Helper()
	libs, err := f.svc.Roots.Libraries(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range libs {
		if err := f.svc.Settings.LibraryReadOnlySet(f.ctx, f.uc, lib.PID, on); err != nil {
			t.Fatal(err)
		}
	}
}

// A genre no file took is still owed once respelled: it is written as it reads
// by then when the library takes writes again. An undo before that says nothing
// of a file that never had it.
func TestARespelledGenreNoFileTookIsStillOwed(t *testing.T) {
	t.Parallel()
	for _, undone := range []bool{false, true} {
		t.Run(fmt.Sprintf("undone %v", undone), func(t *testing.T) {
			t.Parallel()
			credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, providers.RecordingCredits{Genres: tripHop.Genres})}}
			f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"})
			f.readOnly(t, true)
			id, _ := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
			f.drain(t)
			f.renameElectronic(t)
			f.wantGenre(t, "respelled", 0, tripHopRespelled)
			drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, f.item(t, 0))
			if err != nil || !slices.Contains(drift.owed, "genre") {
				t.Fatalf("the file is behind by %+v (%v), want its genre among it", drift, err)
			}
			if undone {
				_, warnings, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id)
				if err != nil || len(warnings.Warnings) > 0 {
					t.Errorf("the undo says %q (%v), want nothing: the file never had any of it", warnings, err)
				}
				f.wantGenre(t, "undone", 0, "")
				return
			}
			f.readOnly(t, false)
			var sum healthFixSummary
			f.svc.Ingest.fixWriteDrift(f.ctx, f.item(t, 0), &sum)
			if _, file := f.credited(t, 0); file != tripHopRespelled {
				t.Errorf("Health's fix left the file %q, want the genre as it reads now", file)
			}
		})
	}
}

// The clean-up goes by a page it read before. A decision taken back meanwhile,
// or matched to another recording, keeps what it left.
func TestTheCleanUpWritesNoGenreADecisionTookAwayMeanwhile(t *testing.T) {
	t.Parallel()
	for _, rematched := range []bool{false, true} {
		t.Run(fmt.Sprintf("rematched %v", rematched), func(t *testing.T) {
			t.Parallel()
			credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop)}}
			f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"})
			id, _ := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
			f.drain(t)
			page := []*model.ItemView{f.item(t, 0)}
			if rematched {
				f.approve(t, recordedCandidate(2, rematchRelease, rematchGroup, "One"), 0)
			} else {
				f.revert(t, id)
			}
			f.wantGenre(t, "taken away", 0, "")
			if _, err := f.svc.Reads.PutGenreTree(f.ctx, f.uc, []GenreNodeDTO{{Name: "Electronica", Aliases: []string{"Electronic"}}}); err != nil {
				t.Fatal(err)
			}
			norm, err := f.svc.Reads.genreNormalizer(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.Reads.normalizeGenres(f.ctx, norm, page, false, nil); err != nil {
				t.Fatal(err)
			}
			f.wantGenre(t, "after the clean-up", 0, "")
		})
	}
}

// A genre a track had as it was approved is not the approval's to take away,
// though the respelling came after it: a fill gave it, and no entry says so.
func TestUndoingAnApprovalKeepsAGenreFromBefore(t *testing.T) {
	t.Parallel()
	rel := pressing(approvedRelease, "", "Their Label", 1)
	rel.Tracks[0].RecordingMBID = recordingOf(1, 1)
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{
		approvedRelease: creditedRelease(1, tripHop), rematchRelease: creditedRelease(1, tripHop)}}
	f := openApprovalTracksWith(t, nil, func(c *Config) { c.MatchSource, c.ReleaseCredits = knownReleases(rel), credits.ask },
		approvalTrack{title: "One", album: "Filled", tags: map[string]string{"MUSICBRAINZ_TRACKID": recordingOf(1, 1), "MUSICBRAINZ_ALBUMID": approvedRelease}})
	if out, err := f.svc.Ingest.FillAlbum(f.ctx, apiPID(PrefixAlbum, f.item(t, 0).AlbumPID), true); err != nil || !slices.Contains(out.Filled, "genre") {
		t.Fatalf("fill = %+v, %v; want a genre", out, err)
	}
	id, _ := f.approve(t, recordedCandidate(1, rematchRelease, rematchGroup, "One"), 0)
	f.drain(t)
	f.renameElectronic(t)
	f.wantGenre(t, "respelled", 0, tripHopRespelled)
	f.revert(t, id)
	f.wantGenre(t, "undone", 0, tripHopRespelled)
}

// What a fill gave in the place of what a match to another recording cleared
// goes with that match, and what it cleared comes back.
func TestUndoingARematchTakesWhatAFillGaveSince(t *testing.T) {
	t.Parallel()
	house := providers.RecordingCredits{Genres: []string{"house"}, Roles: roleNames{model.RoleProducer: {"Another"}}}
	rel := pressing(rematchRelease, "", "Their Label", 1)
	rel.Tracks[0].RecordingMBID = recordingOf(2, 1)
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{
		approvedRelease: creditedRelease(1, tripHop), rematchRelease: creditedRelease(2, house)}}
	f := openApprovalTracksWith(t, nil, func(c *Config) { c.MatchSource, c.ReleaseCredits = knownReleases(rel), credits.ask },
		approvalTrack{title: "One", album: "Before"})
	f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	f.drain(t)
	paid := f.states(t)
	second, _ := f.approve(t, recordedCandidate(2, rematchRelease, rematchGroup, "One"), 0)
	if err := f.svc.db.DropOwedOf(f.ctx, second); err != nil {
		t.Fatal(err)
	}
	if out, err := f.svc.Ingest.FillAlbum(f.ctx, apiPID(PrefixAlbum, f.item(t, 0).AlbumPID), true); err != nil || !slices.Contains(out.Filled, "genre") {
		t.Fatalf("fill = %+v, %v; want a genre", out, err)
	}
	f.wantCredited(t, "filled", 0, "House | producer Another")
	f.revert(t, second)
	f.wantStates(t, "the rematch undone", paid)
	f.wantCredited(t, "the rematch undone", 0, tripHopState)
}

// A second change of the vocabulary, after which the old name leads nowhere,
// leaves the genre the approval's all the same.
func TestAnUndoTakesAGenreRespelledUnderAnotherVocabulary(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"})
	id, _ := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	f.drain(t)
	f.renameElectronic(t)
	if _, err := f.svc.Reads.PutGenreTree(f.ctx, f.uc, []GenreNodeDTO{{Name: "Trip Hop"}}); err != nil {
		t.Fatal(err)
	}
	f.sweepGenres(t)
	f.wantGenre(t, "the old name gone", 0, tripHopRespelled)
	f.revert(t, id)
	f.wantCredited(t, "undone", 0, "")
}

// passGives gives a track a genre as the catalog's own pass does: a
// provider's, unlocked, in the catalog alone, with nothing owed.
func (f tracksFixture) passGives(t *testing.T, i int, provider, genre string) {
	t.Helper()
	if err := f.svc.lib.EditField(f.ctx, f.items[i].PID, "genre", genre, waxbin.EditOptions{Source: model.SourceEnrichment, Provider: provider}); err != nil {
		t.Fatal(err)
	}
	if _, err := catalogDB(t, f.svc).Exec(`DELETE FROM file_diagnostic WHERE code = 'tag_write_owed' AND tag_key = 'genre'`); err != nil {
		t.Fatal(err)
	}
}

// A genre a pass gave under a wrong match goes with it, whoever gave it and
// however the clean-up has spelled it since. Another match tried and taken back
// in between makes no difference, and the file is behind for none of it.
func TestARematchReplacesAGenreAPassGave(t *testing.T) {
	t.Parallel()
	const third, thirdGroup = "33333333-cccc-4000-8000-000000000003", "33333333-dddd-4000-8000-000000000003"
	for _, tc := range []struct {
		name, provider string
		before         func(tracksFixture)
	}{
		{"MusicBrainz", "musicbrainz", nil},
		{"ListenBrainz", "listenbrainz", nil},
		{"one respelled before the clean-up kept whose it was", "musicbrainz", func(f tracksFixture) {
			if err := f.svc.lib.EditField(f.ctx, f.items[0].PID, "genre", "Trip Hop", waxbin.EditOptions{Source: model.SourceNormalize}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			genre := func(g string) providers.RecordingCredits { return providers.RecordingCredits{Genres: []string{g}} }
			credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{
				rematchRelease: creditedRelease(2, genre("house")), third: creditedRelease(3, genre("jazz"))}}
			f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before", tags: map[string]string{"MUSICBRAINZ_TRACKID": recordingOf(1, 1)}})
			f.passGives(t, 0, tc.provider, "trip hop")
			if tc.before != nil {
				tc.before(f)
			}
			f.sweepGenres(t)
			f.wantGenre(t, "given", 0, "Trip Hop")
			if tc.before == nil {
				m, err := f.svc.Editor.ItemMetadataFor(f.ctx, f.uc, itemAPIPID(f.items[0]))
				if err != nil {
					t.Fatal(err)
				}
				if i := slices.IndexFunc(m.Provenance, func(p FieldProvenanceDTO) bool { return p.Field == "genre" }); i < 0 || m.Provenance[i].Provider != tc.provider || m.Provenance[i].Locked {
					t.Errorf("the editor says %+v, want the genre %s's, unlocked", m.Provenance, tc.provider)
				}
				if drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, f.item(t, 0)); err != nil || drift.any() {
					t.Errorf("the file is behind by %+v (%v), want nothing owed", drift, err)
				}
			}
			wrong, _ := f.approve(t, recordedCandidate(2, rematchRelease, rematchGroup, "One"), 0)
			f.drain(t)
			f.wantGenre(t, "matched again", 0, "House")
			f.revert(t, wrong)
			f.wantGenre(t, "undone", 0, "Trip Hop")
			f.approve(t, recordedCandidate(3, third, thirdGroup, "One"), 0)
			f.drain(t)
			f.wantGenre(t, "matched a third time", 0, "Jazz")
		})
	}
}

// One given since an approval goes as that is undone, after another match over
// it was taken back too.
func TestAnUndoTakesAGenreAPassGaveSince(t *testing.T) {
	t.Parallel()
	f := openCreditsFixture(t, &fakeCredits{}, approvalTrack{title: "One", album: "Before"})
	first, _ := f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	f.passGives(t, 0, "listenbrainz", "trip hop")
	f.sweepGenres(t)
	f.wantGenre(t, "given", 0, "Trip Hop")
	second, _ := f.approve(t, recordedCandidate(2, rematchRelease, rematchGroup, "One"), 0)
	f.wantGenre(t, "matched again", 0, "")
	f.revert(t, second)
	f.wantGenre(t, "the second undone", 0, "Trip Hop")
	f.revert(t, first)
	f.wantCredited(t, "both undone", 0, "")
}

// endsOnce is a context that ends once done says so.
type endsOnce struct {
	context.Context
	done func() bool
}

func (c endsOnce) Err() error {
	if c.done() {
		return context.Canceled
	}
	return nil
}

// A pass that ends amid the locked genres of a value has counted what it wrote.
func TestAStoppedCleanUpCountsWhatItWrote(t *testing.T) {
	t.Parallel()
	credits := &fakeCredits{releases: map[string]providers.ReleaseCredits{approvedRelease: creditedRelease(1, tripHop)}}
	f := openCreditsFixture(t, credits, approvalTrack{title: "One", album: "Before"},
		approvalTrack{title: "Two", album: "Other", tags: map[string]string{"GENRE": "Trip Hop; Electronic; Downtempo"}})
	f.approve(t, recordedCandidate(1, approvedRelease, approvedGroup, "One"), 0)
	f.drain(t)
	page := []*model.ItemView{f.item(t, 0), f.item(t, 1)}
	if _, err := f.svc.Reads.PutGenreTree(f.ctx, f.uc, []GenreNodeDTO{{Name: "Trip Hop"}, {Name: "Electronica", Aliases: []string{"Electronic"}}}); err != nil {
		t.Fatal(err)
	}
	norm, err := f.svc.Reads.genreNormalizer(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	ending := endsOnce{f.ctx, func() bool {
		it, err := f.svc.lib.Get(f.ctx, page[1].PID)
		return err == nil && it.Genre == tripHopRespelled
	}}
	res, err := f.svc.Reads.normalizeGenres(ending, norm, page, false, nil)
	if !errors.Is(err, context.Canceled) || res.normalized != 1 || res.scanned != 1 {
		t.Errorf("a pass ended after its first write = %+v, %v; want that one counted, rewritten and scanned", res, err)
	}
}
