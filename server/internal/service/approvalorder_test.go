package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
)

// wantUnderLater reverts an entry a later decision stands over, and wants the
// refusal that says so.
func wantUnderLater(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) {
	t.Helper()
	_, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id)
	var refused *Error
	if !errors.As(err, &refused) || refused.Kind != KindConflict || !maps.Equal(refused.Params, map[string]string{"reason": "later-decision"}) ||
		!strings.Contains(refused.Msg, "revert that one first") {
		t.Fatalf("revert under a later decision = %v, want it refused for that one", err)
	}
}

// state is whole with who holds the fields and the track's front.
func (f tracksFixture) state(t *testing.T, i int) string {
	t.Helper()
	front := approvalFixture{ctx: f.ctx, svc: f.svc, uc: f.uc, it: f.items[i], path: f.paths[i]}
	own := "none"
	if p := front.front(t); p != nil && p.SourceHash != "" {
		own = p.SourceHash
	}
	return fmt.Sprintf("%s\nheld %v\nartists %q\nfront %s locked %v, %d bytes in the file", f.whole(t, i), f.heldFields(t, i),
		artistCredits(t, f.ctx, f.svc, f.items[i].PID), own, front.locked(t), len(filePicture(t, f.paths[i])))
}

func (f tracksFixture) states(t *testing.T) []string {
	t.Helper()
	out := make([]string, len(f.items))
	for i := range f.items {
		out[i] = f.state(t, i)
	}
	return out
}

func (f tracksFixture) wantStates(t *testing.T, when string, want []string) {
	t.Helper()
	for i, got := range f.states(t) {
		if got == want[i] {
			continue
		}
		var diff []string
		have, wanted := strings.Split(got, "\n"), strings.Split(want[i], "\n")
		for _, l := range have {
			if !slices.Contains(wanted, l) {
				diff = append(diff, "got  "+l)
			}
		}
		for _, l := range wanted {
			if !slices.Contains(have, l) {
				diff = append(diff, "want "+l)
			}
		}
		t.Errorf("%s, track %d:\n%s", when, i, strings.Join(diff, "\n"))
	}
}

// numbered is the n-th release approved over tracks, no value of it another's.
func numbered(n int, name string, tracks ...int) reviewCandidateDoc {
	id := func(k int) string {
		return strings.Repeat(string("abcdef"[n]), 8) + fmt.Sprintf("-%[1]d%[1]d%[1]d%[1]d-4%[1]d11-8111-%012[2]d", k, n)
	}
	var titles []string
	for _, i := range tracks {
		titles = append(titles, fmt.Sprintf("Title %d.%d", n, i))
	}
	c := candidateOver(id(1), id(2), titles...)
	c.Title, c.Artist, c.Year = name, fmt.Sprintf("Band %d", n), 1990+n
	c.Credits = []reviewCreditDoc{{Name: c.Artist, MBID: id(3)}}
	c.Barcode, c.Country = []string{"075992749428", "4006381333931", "5901234123457"}[n], []string{"GB", "US", "DE"}[n]
	c.Label, c.CatalogNumber = fmt.Sprintf("Label %d", n), fmt.Sprintf("CAT%d", n)
	c.ReleaseGroupType, c.MediaCount = []string{"ep", "single", "live"}[n], n+2
	for i := range c.Pairings {
		p := &c.Pairings[i]
		p.RecordingMBID = fmt.Sprintf("%s%02d", id(5)[:34], tracks[i])
		p.Position, p.Disc, p.TrackTotal, p.DiscSubtitle = tracks[i]+2+n, 1, 20+n, fmt.Sprintf("Disc %d", n)
		p.Medium = []string{"CD", "Vinyl", "DVD-Video"}[n]
	}
	return c
}

func numberedTracks(n int, albumArtist, singles bool) []approvalTrack {
	var out []approvalTrack
	for i := range n {
		tr := approvalTrack{title: fmt.Sprintf("Song %d", i), album: "Before", tags: map[string]string{"LABEL": "File Label", "DATE": "1970", "TRACKNUMBER": fmt.Sprint(i + 7)}}
		if singles {
			tr.album = tr.title
		}
		if albumArtist {
			tr.tags["ALBUMARTIST"] = "Test Ensemble"
		}
		out = append(out, tr)
	}
	return out
}

// An older decision is not undone under a later one over any of its tracks
// that can itself be undone, and nothing is written. Any other decision since
// leaves it its undo.
func TestAnOlderDecisionWaitsForALaterOne(t *testing.T) {
	t.Parallel()
	decide := func(action string, on ...int) func(*testing.T, tracksFixture) string {
		return func(t *testing.T, f tracksFixture) string {
			var items []*model.ItemView
			for _, i := range on {
				items = append(items, f.items[i])
			}
			e := pendingMatch(t, f.ctx, f.svc, numbered(1, "Release 1", on...), items...)
			if action != "" {
				f.decide(t, e.ID, action)
			}
			return e.ID
		}
	}
	for _, tc := range []struct {
		name  string
		later func(*testing.T, tracksFixture) string
		waits bool
	}{
		{"approved", decide("approve", 0, 1), true},
		{"approved over one of its tracks", decide("approve", 1), true},
		{"applied by itself", func(t *testing.T, f tracksFixture) string {
			e := pendingMatch(t, f.ctx, f.svc, numbered(1, "Release 1", 0), f.items[0])
			_, payload := decidedEntry(t, f.ctx, f.svc, e.ID)
			f.svc.Ingest.autoApplyEntry(f.ctx, &e, &payload, e.BestMBID, false)
			if status, _ := decidedEntry(t, f.ctx, f.svc, e.ID); status != reviewAutoApplied {
				t.Fatalf("the later entry is %s, want it applied by itself", status)
			}
			return e.ID
		}, true},
		{"marked unofficial", decide("unofficial", 1), true},
		{"approved, and a third match stopped part way", func(t *testing.T, f tracksFixture) string {
			id := decide("approve", 0, 1)(t, f)
			f.stopRematch(t, true, numbered(2, "Release 2", 0, 1), 0, 1)
			return id
		}, true},
		{"approved and undone", func(t *testing.T, f tracksFixture) string {
			id := decide("approve", 0, 1)(t, f)
			f.revert(t, id)
			return id
		}, false},
		{"kept as it is", decide("as-is", 0, 1), false},
		{"skipped", decide("skip", 0, 1), false},
		{"waiting", decide("", 0, 1), false},
		{"approved over another track", decide("approve", 2), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(3, true, true)...)
			before := f.states(t)
			older, _ := f.approve(t, numbered(0, "Release 0", 0, 1), 0, 1)
			later := tc.later(t, f)
			if tc.waits {
				stands := f.states(t)
				wantUnderLater(t, f.ctx, f.svc, f.uc, older)
				f.wantStates(t, "refused", stands)
				if d, err := f.svc.Ingest.GetReviewEntry(f.ctx, f.uc, older); err != nil || d.Status != reviewApplied || !d.Revertible {
					t.Errorf("the older entry is %s, revertible %v (%v), want it as it was", d.Status, d.Revertible, err)
				}
				f.revert(t, later)
			}
			f.revert(t, older)
			before[2] = f.state(t, 2)
			f.wantStates(t, "undone", before)
		})
	}
}

// The older of two asked for while the later one's undo runs is refused, and
// goes once that is through.
func TestAnUndoDoesNotPassALaterOnesUndo(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(2, true, false)...)
	before := f.states(t)
	older, _ := f.approve(t, numbered(0, "Release 0", 0, 1), 0, 1)
	later, _ := f.approve(t, numbered(1, "Release 1", 0, 1), 0, 1)
	asked := make(chan error, 1)
	f.svc.Ingest.undoFieldsHook = func(ctx context.Context, edits []model.ItemFieldEdit, opts waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
		_, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, older)
		asked <- err
		return f.svc.lib.EditItemsFields(ctx, edits, opts)
	}
	f.revert(t, later)
	f.svc.Ingest.undoFieldsHook = nil
	if err := <-asked; KindOf(err) != KindConflict {
		t.Errorf("the older undo while the later one ran = %v, want it refused", err)
	}
	f.revert(t, older)
	f.wantStates(t, "both undone", before)
}

// Undone newest first, each approval leaves all as it stood before it,
// whichever of the tracks each was over: one, then more of its album, or some
// that go back to an album others kept, which stays the one it was.
func TestApprovalsAreUndoneNewestFirst(t *testing.T) {
	t.Parallel()
	for _, over := range [][][]int{
		{{0, 1, 2}, {0, 1, 2}},
		{{0, 1, 2}, {0, 1, 2}, {0, 1, 2}},
		{{0}, {0, 2}},
		{{2}, {1, 2}, {0, 1, 2}},
		{{0, 1, 2}, {1}},
		{{1, 2}, {0, 1}, {0, 1, 2}},
	} {
		for _, kind := range []string{"with an album artist", "without", "singles"} {
			for _, oneName := range []bool{false, true} {
				t.Run(fmt.Sprintf("%v %s, one name %v", over, kind, oneName), func(t *testing.T) {
					t.Parallel()
					f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(3, kind != "without", kind == "singles")...)
					var ids []string
					var before [][]string
					for n, on := range over {
						before = append(before, f.states(t))
						title := fmt.Sprintf("Release %d", n)
						if oneName {
							title = "Release"
						}
						id, _ := f.approve(t, numbered(n, title, on...), on...)
						ids = append(ids, id)
					}
					for n, id := range slices.Backward(ids) {
						var on []model.PID
						for i := range f.items {
							on = append(on, f.item(t, i).AlbumPID)
						}
						f.revert(t, id)
						f.wantStates(t, fmt.Sprint("undone ", n), before[n])
						for i, pid := range on {
							if now := f.item(t, i).AlbumPID; now != pid && !slices.Contains(over[n], i) {
								t.Errorf("undone %d: the album of track %d, which it was not over, is another", n, i)
							}
						}
					}
				})
			}
		}
	}
}

// What was typed on the album of a match is there on each album the tracks go
// back to, though the undo stops once it has parted them and is tried again.
func TestAStoppedUndoKeepsWhatWasTypedOnTheAlbum(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"barcode", "media"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(3, true, false)...)
			older, _ := f.approve(t, numbered(0, "Release 0", 1, 2), 1, 2)
			later := numbered(1, "Release 1", 0, 1, 2)
			later.Barcode, later.Label, later.Country = "", "", ""
			newer, _ := f.approve(t, later, 0, 1, 2)
			f.editAlbum(t, 0, false, map[string]string{field: map[string]string{"barcode": "9780201379624", "media": "SACD"}[field]})
			typed := func(when string) {
				t.Helper()
				for i := range f.items {
					info := albumFacts(t, f.ctx, f.svc, f.item(t, i).AlbumPID)
					if field == "media" && info.Media != "SACD" || field == "barcode" && (info.Barcode != "9780201379624" || fileTag(t, f.paths[i], tag.Barcode) != "9780201379624") {
						t.Errorf("%s, track %d: %s, barcode %q in its file, want what was typed", when, i, edition(info), fileTag(t, f.paths[i], tag.Barcode))
					}
				}
			}
			typed("under both")
			for _, id := range []string{newer, older} {
				f.stopUndo(t, id)
				f.revert(t, id)
				typed("undone")
			}
		})
	}
}

// stopUndo reverts an entry as if the server stopped once its fields were
// back.
func (f tracksFixture) stopUndo(t *testing.T, id string) {
	t.Helper()
	f.svc.Ingest.undoFieldsHook = func(ctx context.Context, edits []model.ItemFieldEdit, opts waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
		if _, err := f.svc.lib.EditItemsFields(ctx, edits, opts); err != nil {
			t.Error(err)
		}
		return nil, errors.New("the server stopped")
	}
	defer func() { f.svc.Ingest.undoFieldsHook = nil }()
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err == nil {
		t.Fatal("the undo succeeded, want it stopped")
	}
}

// An undo that stops once it has parted the tracks still gives each its own
// when it is tried again.
func TestAStoppedUndoThatPartedTheTracksFinishes(t *testing.T) {
	t.Parallel()
	for _, over := range [][][]int{{{0, 2}, {0, 1, 2}}, {{0, 1}, {1, 2}}} {
		t.Run(fmt.Sprint(over), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(3, true, true)...)
			var ids []string
			var before [][]string
			for n, on := range over {
				before = append(before, f.states(t))
				id, _ := f.approve(t, numbered(n, fmt.Sprintf("Release %d", n), on...), on...)
				ids = append(ids, id)
			}
			for n, id := range slices.Backward(ids) {
				f.stopUndo(t, id)
				f.revert(t, id)
				f.wantStates(t, fmt.Sprint("undone ", n), before[n])
			}
		})
	}
}

// What a person does to a track or its album before, between or after two or
// three approvals is there still once they are undone newest first, and every
// undo of an approval made after it leaves all as it stood before that one.
func TestAPersonsChangesOutliveTheApprovalsAroundThem(t *testing.T) {
	t.Parallel()
	typed := func(lock bool) func(*testing.T, tracksFixture, string) {
		return func(t *testing.T, f tracksFixture, _ string) {
			if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, itemAPIPID(f.items[0]), map[string]string{"title": "Right Title", "year": "1971"},
				MetadataEditParams{WriteBack: true, Lock: lock, Force: true}); err != nil {
				t.Fatal(err)
			}
		}
	}
	press := func(t *testing.T, f tracksFixture, lock bool) {
		if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, itemAPIPID(f.items[0]), []string{"title"}, lock); err != nil {
			t.Fatal(err)
		}
	}
	for _, act := range []struct {
		name string
		do   func(t *testing.T, f tracksFixture, title string)
		// alone is the same on files no approval ever touched, title being
		// what the first track read as it was done. Nil for the same.
		alone func(t *testing.T, f tracksFixture, title string)
	}{
		{"an edit", typed(false), nil},
		{"a lock by typing", typed(true), nil},
		{"a lock by the button", func(t *testing.T, f tracksFixture, _ string) { press(t, f, true) }, func(t *testing.T, f tracksFixture, title string) {
			if f.item(t, 0).Title == title {
				press(t, f, true)
				return
			}
			f.typeAndLock(t, 0, map[string]string{"title": title})
		}},
		// One taken off an approved value says nothing of the value before it,
		// which comes back with the lock it had.
		{"an unlock", func(t *testing.T, f tracksFixture, _ string) { press(t, f, false) }, func(t *testing.T, f tracksFixture, title string) {
			if f.item(t, 0).Title == title {
				press(t, f, false)
			}
		}},
		{"an album value", func(t *testing.T, f tracksFixture, _ string) {
			if _, err := f.svc.Editor.EditEntity(f.ctx, "album", apiPID(PrefixAlbum, f.item(t, 0).AlbumPID), map[string]string{"label": "Right Label", "country": "JP"},
				MetadataEditParams{WriteBack: true, Lock: true, Force: true}); err != nil {
				t.Fatal(err)
			}
		}, nil},
		{"a cover", func(t *testing.T, f tracksFixture, _ string) {
			if _, err := f.svc.Editor.SetItemArtwork(f.ctx, f.uc, itemAPIPID(f.items[0]), "front", thumbnailPNG(t, 220), true, true); err != nil {
				t.Fatal(err)
			}
		}, nil},
	} {
		for _, depth := range []int{2, 3} {
			for when := range depth + 1 {
				for _, albumArtist := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s ahead of %d of %d, album artist %v", act.name, when, depth, albumArtist), func(t *testing.T) {
						t.Parallel()
						covers := &fakeReleaseCovers{front: map[string][]byte{}}
						for n := range depth {
							covers.front[numbered(n, "").MBID] = thumbnailPNG(t, uint8(30*(n+1)))
						}
						open := func() tracksFixture {
							f := openApprovalTracks(t, covers, numberedTracks(2, albumArtist, false)...)
							if act.name == "an unlock" {
								f.typeAndLock(t, 0, map[string]string{"title": "Song Zero"})
							}
							return f
						}
						f, alone := open(), open()
						var ids []string
						var before [][]string
						did := func(n int) {
							if n != when {
								return
							}
							title := f.item(t, 0).Title
							act.do(t, f, title)
							if act.alone != nil {
								act.alone(t, alone, title)
							} else {
								act.do(t, alone, title)
							}
						}
						for n := range depth {
							did(n)
							before = append(before, f.states(t))
							id, _ := f.approve(t, numbered(n, fmt.Sprintf("Release %d", n), 0, 1), 0, 1)
							ids = append(ids, id)
						}
						did(depth)
						for n, id := range slices.Backward(ids) {
							f.revert(t, id)
							if n >= when {
								f.wantStates(t, fmt.Sprint("undone ", n), before[n])
							}
						}
						f.wantStates(t, "all undone", alone.states(t))
					})
				}
			}
		}
	}
}

// The fronts approvals set go back newest first, one two editions share
// included.
func TestCoversAreUndoneNewestFirst(t *testing.T) {
	t.Parallel()
	for _, own := range []bool{true, false} {
		for _, shared := range []bool{true, false} {
			t.Run(fmt.Sprintf("a front of its own %v, one for both %v", own, shared), func(t *testing.T) {
				t.Parallel()
				tr := approvalTrack{title: "One", album: "Before"}
				if own {
					tr.picture = thumbnailPNG(t, 200)
				}
				one, two := numbered(0, "Release", 0), numbered(1, "Release", 0)
				covers := &fakeReleaseCovers{front: map[string][]byte{one.MBID: thumbnailPNG(t, 30), two.MBID: thumbnailPNG(t, 60)}}
				if shared {
					two.ReleaseGroupMBID = one.ReleaseGroupMBID
					covers = &fakeReleaseCovers{group: map[string][]byte{one.ReleaseGroupMBID: thumbnailPNG(t, 30)}}
				}
				f := openApprovalTracks(t, covers, tr)
				before := f.states(t)
				first, _ := f.approve(t, one, 0)
				between := f.states(t)
				second, _ := f.approve(t, two, 0)
				wantUnderLater(t, f.ctx, f.svc, f.uc, first)
				f.revert(t, second)
				f.wantStates(t, "the second undone", between)
				f.revert(t, first)
				f.wantStates(t, "both undone", before)
			})
		}
	}
}

// Where one track's file is gone, the others keep no id of a release undone.
func TestAnUndoLeavesNoReleaseIDWhereAFileIsGone(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(3, true, false)...)
	before := f.states(t)
	one, two := numbered(0, "Release 0", 0, 1, 2), numbered(1, "Release 1", 0, 1, 2)
	first, _ := f.approve(t, one, 0, 1, 2)
	second, _ := f.approve(t, two, 0, 1, 2)
	if err := os.Remove(f.paths[2]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	f.items, f.paths = f.items[:2], f.paths[:2]
	f.revert(t, second)
	for i := range f.items {
		if it, id := f.item(t, i), fileTag(t, f.paths[i], tag.MBReleaseID); it.AlbumMBID != one.MBID || id == two.MBID {
			t.Errorf("track %d is on release %q, in its file %q, want the first and nothing of the second", i, it.AlbumMBID, id)
		}
	}
	f.revert(t, first)
	f.wantStates(t, "both undone", before)
}

// A track whose artist somebody put right, in files without an album artist,
// is on an album of its own that the catalog knows no label of. Its file's own
// is back after the undo all the same.
func TestAnUndoGivesATrackPutOnItsOwnAlbumItsLabelBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cand func() reviewCandidateDoc
		on   []int
	}{
		{"approved with its album", func() reviewCandidateDoc { return numbered(0, "Release 0", 0, 1, 2) }, []int{0, 1, 2}},
		{"approved alone", func() reviewCandidateDoc { return numbered(0, "Release 0", 0) }, []int{0}},
		{"approved to an album of the same name", func() reviewCandidateDoc {
			c := numbered(0, "Before", 0)
			c.Artist = "Right Artist"
			c.Credits[0].Name = c.Artist
			return c
		}, []int{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(3, false, false)...)
			f.typeAndLock(t, 0, map[string]string{"artist": "Right Artist"})
			carried := []string{f.carried(t, 0), f.carried(t, 1), f.carried(t, 2)}
			id, _ := f.approve(t, tc.cand(), tc.on...)
			f.revert(t, id)
			for i := range f.items {
				if got := f.carried(t, i); got != carried[i] {
					t.Errorf("track %d carries\n%s\nwant what it did before:\n%s", i, got, carried[i])
				}
			}
		})
	}
}

// A value a person holds that the match agrees with reaches a file that lacks
// it, still theirs, and an undo leaves it there.
func TestAnAgreedValueReachesTheFileThatLacksIt(t *testing.T) {
	t.Parallel()
	for _, credits := range []bool{false, true} {
		t.Run(fmt.Sprintf("artists as a list %v", credits), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(2, true, false)...)
			catalogOnly := MetadataEditParams{Lock: true, Force: true}
			cand := numbered(0, "Release 0", 0, 1)
			cand.Pairings[0].Title, cand.Year, cand.Artist = "Right Title", 1999, "Ada"
			cand.Credits = []reviewCreditDoc{{Name: "Ada"}}
			if credits {
				cand.Artist, cand.Credits = "Ada & Bo", []reviewCreditDoc{{Name: "Ada"}, {Name: "Bo"}}
			}
			if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, itemAPIPID(f.items[0]), map[string]string{"title": "Right Title", "year": "1999", "artist": cand.Artist}, catalogOnly); err != nil {
				t.Fatal(err)
			}
			artists := []string{"Ada"}
			if credits {
				artists = []string{"Ada", "Bo"}
				if _, err := f.svc.Editor.SetItemCredits(f.ctx, f.uc, itemAPIPID(f.items[0]), string(model.RoleArtist), artists, catalogOnly); err != nil {
					t.Fatal(err)
				}
			}
			theirs := func(when string) {
				t.Helper()
				if got := fileTag(t, f.paths[0], tag.Title); got != "Right Title" {
					t.Errorf("%s: the title in the file = %q, want the one typed", when, got)
				}
				if got := fileTag(t, f.paths[0], tag.RecordingDate); got != "1999" {
					t.Errorf("%s: the year in the file = %q, want the one typed", when, got)
				}
				if got := fileTags(t, f.paths[0], tag.Artist); !slices.Equal(got, artists) {
					t.Errorf("%s: the artists in the file = %q, want %q", when, got, artists)
				}
				if got := f.heldFields(t, 0); !slices.Equal(got, []string{"title", "artist", "year"}) {
					t.Errorf("%s: held by a person = %q, want what they typed", when, got)
				}
				rows, err := f.svc.Ingest.itemRowsOf(f.ctx, f.items[0].PID)
				if err != nil || !rows.typed("title") || !rows.typed("year") || !rows.typed("artist") {
					t.Errorf("%s: no longer the person's own values (%v)", when, err)
				}
				if drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, f.item(t, 0)); err != nil || drift.any() {
					t.Errorf("%s: the file is owed %v (%v), want nothing", when, drift.owed, err)
				}
				if a, b := f.item(t, 0).AlbumPID, f.item(t, 1).AlbumPID; a != f.items[0].AlbumPID && when == "approved" || a != b {
					t.Errorf("%s: on %s and %s, want the album they were on", when, a, b)
				}
			}
			if got := fileTag(t, f.paths[0], tag.Title); got != "Song 0" {
				t.Fatalf("the file reads %q before the match, want it to lack the title typed", got)
			}
			id, _ := f.approve(t, cand, 0, 1)
			theirs("approved")
			f.revert(t, id)
			theirs("undone")
		})
	}
}
