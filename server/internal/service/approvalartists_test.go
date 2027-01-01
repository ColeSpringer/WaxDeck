package service

import (
	"fmt"
	"slices"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel/tag"
)

// Songs whose files name several artists, a tag each, or one of them another artist
// than the rest, approved to somebody else and taken back: whose album it is, starred
// and known to MusicBrainz, is the artist they were all along, and the files say what
// they did, ids included.
func TestAnUndoGivesTheArtistsOfSeveralValuesBack(t *testing.T) {
	t.Parallel()
	const a, b = "JAY-Z", "Kanye West"
	ids := map[string]string{a: jayZID, b: kanyeID}
	for _, c := range []struct {
		name string
		// artists is who each song's file names, by whom its album.
		artists [][]string
		by      []string
		// approved is how many of them are, the rest being on an album of their own.
		approved int
	}{
		{"on every song", [][]string{{a, b}, {a, b}, {a, b}}, []string{a}, 3},
		{"with no album artist", [][]string{{a, b}, {a, b}}, nil, 2},
		{"on some, the guest first once", [][]string{{a, b}, {a}, {b, a}}, []string{a}, 3},
		{"on some, the guest first once, no album artist", [][]string{{a, b}, {a}, {b, a}}, nil, 3},
		{"on none, one song a guest's", [][]string{{a}, {b}, {a}}, []string{a}, 3},
		{"an album of both", [][]string{{a, b}, {a, b}}, []string{a, b}, 2},
		{"some of the artist's songs", [][]string{{a, b}, {a, b}, {a}}, []string{a}, 2},
	} {
		for _, inFiles := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, ids in the files %t", c.name, inFiles), func(t *testing.T) {
				t.Parallel()
				var tracks []approvalTrack
				for i := range c.artists {
					album := "Before"
					if i >= c.approved {
						album = "Other"
					}
					tracks = append(tracks, approvalTrack{title: fmt.Sprintf("Cut %d", i), album: album})
				}
				f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
				listed := func(names []string) (out []string) {
					for _, n := range names {
						out = append(out, ids[n])
					}
					return out
				}
				for i, names := range c.artists {
					setFileTag(t, f.paths[i], tag.Artist, names...)
					setFileTag(t, f.paths[i], tag.AlbumArtist, c.by...)
					if inFiles {
						setFileTag(t, f.paths[i], "MUSICBRAINZ_ARTISTID", listed(names)...)
						setFileTag(t, f.paths[i], "MUSICBRAINZ_ALBUMARTISTID", listed(c.by)...)
					}
				}
				if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
					t.Fatal(err)
				}
				artist := creditedArtist(t, f.ctx, f.svc, f.items[0].PID, a)
				if !inFiles {
					// As the nightly pass leaves it.
					if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeArtist, artist, map[string]string{"mbid": jayZID},
						waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: reviewMatchProvider}); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := f.svc.lib.SetEntityStar(f.ctx, model.PID(f.uc.CatalogPID), model.MergeArtist, artist, true, nil); err != nil {
					t.Fatal(err)
				}
				album := f.items[0].AlbumPID
				var before []string
				var credits [][]string
				for i := range f.items {
					before, credits = append(before, f.carried(t, i)), append(credits, artistCredits(t, f.ctx, f.svc, f.items[i].PID))
				}
				var titles []string
				var on []int
				for i := range c.approved {
					titles, on = append(titles, tracks[i].title), append(on, i)
				}
				cand := candidateOver(approvedRelease, approvedGroup, titles...)
				cand.Credits = []reviewCreditDoc{{Name: cand.Artist, MBID: releaseArtistID}}
				id, _ := f.approve(t, cand, on...)
				if got := artistCredits(t, f.ctx, f.svc, f.items[0].PID); !slices.Equal(got, []string{cand.Artist}) {
					t.Fatalf("approved, the song credits %q", got)
				}
				f.revert(t, id)
				for i := range f.items {
					if got := artistCredits(t, f.ctx, f.svc, f.items[i].PID); !slices.Equal(got, credits[i]) {
						t.Errorf("undone, song %d credits %q, want %q", i, got, credits[i])
					}
					if got := f.carried(t, i); got != before[i] {
						t.Errorf("undone, song %d's file:\n%s\nwant:\n%s", i, got, before[i])
					}
					if drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, f.item(t, i)); err != nil || drift.any() {
						t.Errorf("undone, song %d's file owes %v (%v)", i, drift.owed, err)
					}
				}
				if got := f.item(t, 0).AlbumPID; got != album {
					t.Errorf("undone, the songs are on %s, want their album of before, %s", got, album)
				}
				if got := creditedArtist(t, f.ctx, f.svc, f.items[0].PID, a); got != artist {
					t.Fatalf("undone, %s is %s, want the artist it was, %s", a, got, artist)
				}
				if got, row := artistID(t, f.ctx, f.svc, artist); got != jayZID {
					t.Errorf("undone, %s's id = %q (%+v), want its own", a, got, row)
				}
				if st, err := f.svc.lib.EntityPlayState(f.ctx, model.PID(f.uc.CatalogPID), model.MergeArtist, artist); err != nil || st == nil || !st.Starred {
					t.Errorf("undone, %s's star is gone (%v)", a, err)
				}
			})
		}
	}
}

// An approval of one album by an artist the library has others of, one as the
// artist's own and one as a guest's: the artist has the release's id, and no file
// but the approved one is written for it or listed in Health. Undone, both others
// credit the artist still, who keeps the id.
func TestAnApprovalsArtistIDStaysInItsOwnFiles(t *testing.T) {
	t.Parallel()
	for _, others := range []bool{true, false} {
		t.Run(fmt.Sprintf("with others %t", others), func(t *testing.T) {
			t.Parallel()
			tracks := []approvalTrack{{title: "One", album: "Before", tags: map[string]string{"ARTIST": "The Release Artist"}}}
			if others {
				tracks = append(tracks, approvalTrack{title: "Two", album: "Another", tags: map[string]string{"ARTIST": "The Release Artist"}},
					approvalTrack{title: "Three", album: "Third", tags: map[string]string{"ARTIST": "Somebody feat. The Release Artist"}})
			}
			f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
			var before []string
			for i := range f.items {
				before = append(before, f.carried(t, i))
			}
			cand := candidateOver(approvedRelease, approvedGroup, "One")
			cand.Credits = []reviewCreditDoc{{Name: cand.Artist, MBID: releaseArtistID}}
			id, warnings := f.approve(t, cand, 0)
			if hasWarning(warnings, "tags not written") {
				t.Errorf("the approval said %q", warnings)
			}
			artist := creditedArtist(t, f.ctx, f.svc, f.items[0].PID, cand.Artist)
			if got, row := artistID(t, f.ctx, f.svc, artist); !approvedArtistID(got, row, releaseArtistID) {
				t.Errorf("the artist's id = %q (%+v), want the release's", got, row)
			}
			if got := fileTag(t, f.paths[0], "MUSICBRAINZ_ARTISTID"); (got == releaseArtistID) == others {
				t.Errorf("the approved file names the artist %q", got)
			}
			check := func(when string) {
				t.Helper()
				for i := 1; i < len(f.items); i++ {
					if got := f.carried(t, i); got != before[i] {
						t.Errorf("%s, song %d's file:\n%s\nwant:\n%s", when, i, got, before[i])
					}
				}
				if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) > 0 {
					t.Errorf("%s, Health lists %q", when, got)
				}
			}
			check("approved")
			f.revert(t, id)
			check("undone")
			if got := f.carried(t, 0); got != before[0] {
				t.Errorf("undone, the song's file:\n%s\nwant:\n%s", got, before[0])
			}
			want := ""
			if others {
				want = releaseArtistID
			}
			if got, _ := artistID(t, f.ctx, f.svc, artist); got != want {
				t.Errorf("undone, the artist's id = %q, want %q", got, want)
			}
		})
	}
}

// Songs of two channels approved to one release one after the other, and taken back in
// either order: each channel has the id it had before, or none, and its file says what it
// did. The release's artist keeps its id while another song credits it.
func TestUndoingTwoChannelsSongsLeavesNeitherTheReleasesArtistID(t *testing.T) {
	t.Parallel()
	ids := func(own bool) []string { return map[bool][]string{true: {jayZID, kanyeID}, false: {"", ""}}[own] }
	for _, first := range []int{0, 1} {
		for _, writes := range []bool{true, false} {
			for _, known := range []bool{false, true} {
				for _, own := range []bool{false, true} {
					t.Run(fmt.Sprintf("song %d first, written %t, the artist known %t, ids of their own %t", first, writes, known, own), func(t *testing.T) {
						t.Parallel()
						tracks := []approvalTrack{{title: "One", album: "A's"}, {title: "Two", album: "B's"}}
						channels := []string{"Channel A", "Channel B"}
						for i, name := range channels {
							tracks[i].tags = map[string]string{"ARTIST": name, "ALBUMARTIST": name}
							if own {
								tracks[i].tags["MUSICBRAINZ_ARTISTID"], tracks[i].tags["MUSICBRAINZ_ALBUMARTISTID"] = ids(own)[i], ids(own)[i]
							}
						}
						if known {
							tracks = append(tracks, approvalTrack{title: "Three", album: "Another", tags: map[string]string{"ARTIST": "The Release Artist"}})
						}
						f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
						f.readOnly(t, !writes)
						var before, entries []string
						for i := range f.items {
							before = append(before, f.carried(t, i))
						}
						for i := range channels {
							cand := candidateOver(approvedRelease, approvedGroup, tracks[i].title)
							cand.Pairings[0].Position = i + 1
							cand.Credits = []reviewCreditDoc{{Name: cand.Artist, MBID: releaseArtistID}}
							id, _ := f.approve(t, cand, i)
							entries = append(entries, id)
						}
						artist := f.artistOf(t, 0, "The Release Artist")
						if got := f.artistOf(t, 1, "The Release Artist"); got != artist {
							t.Fatalf("approved, the songs are by %s and %s", artist, got)
						}
						holds := func(when string, pid model.PID, want string) {
							t.Helper()
							// An artist the catalog merged into another comes back without
							// its id, which a file nothing was written to still has.
							if got, row := artistID(t, f.ctx, f.svc, pid); got != want && (writes || want == releaseArtistID || got != "") {
								t.Errorf("%s, %s has the id %q (%+v), want %q", when, pid, got, row, want)
							}
						}
						holds("approved", artist, releaseArtistID)
						f.revert(t, entries[first])
						holds("one undone", f.artistOf(t, first, channels[first]), ids(own)[first])
						holds("one undone", f.artistOf(t, 1-first, "The Release Artist"), releaseArtistID)
						f.revert(t, entries[1-first])
						for _, when := range []string{"both undone", "both undone and read again"} {
							for i, name := range channels {
								holds(when, f.artistOf(t, i, name), ids(own)[i])
							}
							if known {
								holds(when, f.artistOf(t, 2, "The Release Artist"), releaseArtistID)
							}
							for i := range before {
								if got := f.carried(t, i); got != before[i] {
									t.Errorf("%s, song %d's file:\n%s\nwant:\n%s", when, i, got, before[i])
								}
							}
							f.reread(t)
						}
					})
				}
			}
		}
	}
}

// A release by two artists the library knew nothing of: each has its id, and the
// file lists both, which it does for everybody it credits or for nobody. Undone it
// lists none.
func TestAnApprovedFileListsEveryArtistsID(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
	before := f.carried(t, 0)
	cand := candidateOver(approvedRelease, approvedGroup, "One")
	cand.Artist, cand.Credits = "JAY-Z & Kanye West", []reviewCreditDoc{{Name: "JAY-Z", MBID: jayZID}, {Name: "Kanye West", MBID: kanyeID}}
	id, warnings := f.approve(t, cand, 0)
	if hasWarning(warnings, "tags not written") {
		t.Errorf("the approval said %q", warnings)
	}
	if got := fileTags(t, f.paths[0], "MUSICBRAINZ_ARTISTID"); !slices.Equal(got, []string{jayZID, kanyeID}) {
		t.Errorf("approved, the file lists %q, want both", got)
	}
	f.revert(t, id)
	if got := f.carried(t, 0); got != before {
		t.Errorf("undone, the file:\n%s\nwant:\n%s", got, before)
	}
}

// An undo that stops ahead of any of its writes and is asked for again leaves the
// artist of songs that name several who they were, and their files as they came.
func TestAStoppedUndoGivesTheArtistBack(t *testing.T) {
	t.Parallel()
	const a, b = "JAY-Z", "Kanye West"
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"}, approvalTrack{title: "Two", album: "Before"}, approvalTrack{title: "Three", album: "Before"})
	for i, names := range [][]string{{a, b}, {a}, {b, a}} {
		setFileTag(t, f.paths[i], tag.Artist, names...)
		setFileTag(t, f.paths[i], tag.AlbumArtist, a, b)
	}
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
		t.Fatal(err)
	}
	artist := creditedArtist(t, f.ctx, f.svc, f.items[0].PID, a)
	before := []string{f.carried(t, 0), f.carried(t, 1), f.carried(t, 2)}
	for stop, went := 0, true; went; stop++ {
		id, _ := f.approve(t, candidateOver(approvedRelease, approvedGroup, "One", "Two", "Three"), 0, 1, 2)
		n, what := 0, ""
		went = false
		f.svc.Ingest.joinStepHook = func(step string) error {
			if n++; n <= stop {
				return nil
			}
			what, went = step, true
			return fmt.Errorf("stopped ahead of %s", step)
		}
		_, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id)
		f.svc.Ingest.joinStepHook = nil
		if (err != nil) != went {
			t.Fatalf("stopped ahead of %q, the undo = %v", what, err)
		}
		if went {
			f.revert(t, id)
		}
		if got := creditedArtist(t, f.ctx, f.svc, f.items[0].PID, a); got != artist {
			t.Fatalf("stopped ahead of %q and undone again, %s is %s, want %s", what, a, got, artist)
		}
		for i := range before {
			if got := f.carried(t, i); got != before[i] {
				t.Errorf("stopped ahead of %q and undone again, song %d's file:\n%s\nwant:\n%s", what, i, got, before[i])
			}
			if got := lockedFields(t, f.ctx, f.svc, f.items[i].PID); len(got) > 0 {
				t.Errorf("stopped ahead of %q and undone again, song %d's locks = %v", what, i, got)
			}
		}
		if stop > 20 {
			t.Fatal("the undo never ends")
		}
	}
}
