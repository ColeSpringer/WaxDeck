package service

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxdeck/fixtures"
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

// The nightly pass took an artist for somebody of the same name. An approved
// release says who it is, and the artist has that id from then on, under the
// approval's lock. Undone, the guess is back, as the pass's own, whoever else
// credits the artist, unless another approval that stands says the same, and the
// files say what they did.
func TestAnApprovalCorrectsAnArtistIDThePassGuessed(t *testing.T) {
	t.Parallel()
	const guess = trackArtistID
	for _, c := range []struct {
		name  string
		id    string
		other bool // another song of the artist, which no approval is for
	}{
		{"a namesake's", releaseArtistID, false},
		{"a namesake's, an artist with other songs", releaseArtistID, true},
		{"the right one", guess, false},
		{"the right one, an artist with other songs", guess, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			by := map[string]string{"ARTIST": "Nomad", "ALBUMARTIST": "Nomad"}
			tracks := []approvalTrack{{title: "One", album: "Wander", tags: by}, {title: "Two", album: "Settle", tags: by}}
			if c.other {
				tracks = append(tracks, approvalTrack{title: "Three", album: "Third", tags: by})
			}
			f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
			artist := f.artistOf(t, 0, "Nomad")
			f.passNames(t, artist, guess)
			var before []string
			for i := range f.items {
				before = append(before, f.carried(t, i))
			}
			wantGuess := func(when string) {
				t.Helper()
				if got, row := artistID(t, f.ctx, f.svc, artist); got != guess || row == nil || row.Source != model.SourceEnrichment || row.Provider != reviewMatchProvider || row.Locked {
					t.Errorf("%s, the artist's id = %q (%+v), want the pass's, unlocked", when, got, row)
				}
				for i := range f.items {
					if got := f.carried(t, i); got != before[i] {
						t.Errorf("%s, song %d's file:\n%s\nwant:\n%s", when, i, got, before[i])
					}
				}
				if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) > 0 {
					t.Errorf("%s, Health lists %q", when, got)
				}
			}
			approve := func(i int, release, group string) string {
				t.Helper()
				cand := candidateOver(release, group, tracks[i].title)
				cand.Title, cand.Artist, cand.Credits = tracks[i].album, "Nomad", []reviewCreditDoc{{Name: "Nomad", MBID: c.id}}
				id, _ := f.approve(t, cand, i)
				if got, row := artistID(t, f.ctx, f.svc, artist); !approvedArtistID(got, row, c.id) {
					t.Fatalf("approved, the artist's id = %q (%+v), want the release's, locked", got, row)
				}
				return id
			}

			first := approve(0, approvedRelease, approvedGroup)
			for i := 1; i < len(f.items); i++ {
				if got := f.carried(t, i); got != before[i] {
					t.Errorf("approved, song %d's file:\n%s\nwant:\n%s", i, got, before[i])
				}
			}
			f.revert(t, first)
			wantGuess("undone")

			first = approve(0, approvedRelease, approvedGroup)
			second := approve(1, rematchRelease, rematchGroup)
			f.revert(t, first)
			if got, row := artistID(t, f.ctx, f.svc, artist); !approvedArtistID(got, row, c.id) {
				t.Errorf("the first undone, the artist's id = %q (%+v), want the one the second says too", got, row)
			}
			f.revert(t, second)
			wantGuess("both undone")
		})
	}
}

// An approved song was all the library had of an artist, so its file took the
// release's artist id, and another song of theirs came after. Undone, the guess is
// back and the approved file says what it did, the other's untouched. Where the
// other's own file names the very id, that says more than a name: the artist keeps it.
func TestAnUndoneApprovalGivesAGuessBackToAnArtistWhoGrew(t *testing.T) {
	t.Parallel()
	for _, says := range []bool{false, true} {
		t.Run(fmt.Sprintf("the other song names the id %t", says), func(t *testing.T) {
			t.Parallel()
			by := map[string]string{"ARTIST": "Nomad", "ALBUMARTIST": "Nomad"}
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Wander", tags: by})
			artist := f.artistOf(t, 0, "Nomad")
			f.passNames(t, artist, trackArtistID)
			before := f.carried(t, 0)
			cand := candidateOver(approvedRelease, approvedGroup, "One")
			cand.Title, cand.Artist, cand.Credits = "Wander", "Nomad", []reviewCreditDoc{{Name: "Nomad", MBID: releaseArtistID}}
			id, _ := f.approve(t, cand, 0)
			if got := fileTag(t, f.paths[0], tag.MBArtistID); got != releaseArtistID {
				t.Fatalf("approved, the file names the artist %q, want the release's", got)
			}

			tags := map[string]string{"TITLE": "Two", "ARTIST": "Nomad", "ALBUMARTIST": "Nomad", "ALBUM": "Settle"}
			if says {
				tags["MUSICBRAINZ_ARTISTID"], tags["MUSICBRAINZ_ALBUMARTISTID"] = releaseArtistID, releaseArtistID
			}
			paths, err := fixtures.Generate(filepath.Dir(f.paths[0]), fixtures.Spec{Name: "later", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second, Tags: tags})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
				t.Fatal(err)
			}
			later, err := os.ReadFile(paths[0])
			if err != nil {
				t.Fatal(err)
			}

			f.revert(t, id)
			got, row := artistID(t, f.ctx, f.svc, artist)
			if says && !approvedArtistID(got, row, releaseArtistID) {
				t.Errorf("undone, the artist's id = %q (%+v), want the one the other song names", got, row)
			} else if !says && (got != trackArtistID || row == nil || row.Locked || row.Source != model.SourceEnrichment) {
				t.Errorf("undone, the artist's id = %q (%+v), want the pass's", got, row)
			}
			if now := f.carried(t, 0); !says && now != before {
				t.Errorf("undone, the song's file:\n%s\nwant:\n%s", now, before)
			}
			if now, err := os.ReadFile(paths[0]); err != nil || !bytes.Equal(now, later) {
				t.Errorf("undone, the other song's file was written (%v)", err)
			}
			if listed := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(listed) > 0 {
				t.Errorf("undone, Health lists %q", listed)
			}
		})
	}
}

// A duet is approved whose two artists both have other songs, so its file takes
// neither's id, and a song of the first comes after that another program tagged with
// the id the approval gave them. The duet undone, that song's file is as it was and
// the artist keeps the id it names.
func TestAnUndoneDuetLeavesAnothersTaggedSongAlone(t *testing.T) {
	t.Parallel()
	by := func(artist string) map[string]string {
		return map[string]string{"ARTIST": artist, "ALBUMARTIST": artist}
	}
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "Duet", album: "Together", tags: map[string]string{"ARTIST": "Nomad feat. Delta", "ALBUMARTIST": "Nomad"}},
		approvalTrack{title: "Alone", album: "Wander", tags: by("Nomad")}, approvalTrack{title: "Hers", album: "River", tags: by("Delta")})
	artist := f.artistOf(t, 0, "Nomad")
	f.passNames(t, artist, trackArtistID)
	cand := candidateOver(approvedRelease, approvedGroup, "Duet")
	cand.Title, cand.Artist, cand.Credits = "Together", "Nomad", []reviewCreditDoc{{Name: "Nomad", MBID: nomadArtistID}}
	cand.Pairings[0].Artist = "Nomad feat. Delta"
	cand.Pairings[0].Credits = []reviewCreditDoc{{Name: "Nomad", MBID: nomadArtistID}, {Name: "Delta", MBID: guestArtistID}}
	id, _ := f.approve(t, cand, 0)
	if got, row := artistID(t, f.ctx, f.svc, artist); !approvedArtistID(got, row, nomadArtistID) {
		t.Fatalf("approved, the artist's id = %q (%+v), want the release's", got, row)
	}
	tags := by("Nomad")
	tags["TITLE"], tags["ALBUM"], tags["MUSICBRAINZ_ARTISTID"], tags["MUSICBRAINZ_ALBUMARTISTID"] = "Later", "Settle", nomadArtistID, nomadArtistID
	paths, err := fixtures.Generate(filepath.Dir(f.paths[0]), fixtures.Spec{Name: "later", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second, Tags: tags})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	later, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	f.revert(t, id)
	if now, err := os.ReadFile(paths[0]); err != nil || !bytes.Equal(now, later) {
		t.Errorf("undone, the other song's file was written (%v): artist ids %q", err, fileTags(t, paths[0], tag.MBArtistID))
	}
	if got, row := artistID(t, f.ctx, f.svc, artist); !approvedArtistID(got, row, nomadArtistID) {
		t.Errorf("undone, the artist's id = %q (%+v), want the one their other song names", got, row)
	}
}

// An undo gives an artist back the picture the nightly pass had fetched, which goes
// with the id or the name it was found by: over a wrong guess, over the right one,
// over none, over a new name, and over two approvals undone in turn.
func TestAnUndoGivesAnArtistsFetchedPictureBack(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, guess, becomes string
		other, twice         bool
	}{
		{"a namesake's id", trackArtistID, "Nomad", false, false},
		{"a namesake's id, an artist with other songs", trackArtistID, "Nomad", true, false},
		{"the same id", releaseArtistID, "Nomad", false, false},
		{"no id", "", "Nomad", false, false},
		{"another name", trackArtistID, "The Release Artist", false, false},
		{"another name and no id", "", "The Release Artist", false, false},
		{"two approvals", trackArtistID, "Nomad", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			by := map[string]string{"ARTIST": "Nomad", "ALBUMARTIST": "Nomad"}
			tracks := []approvalTrack{{title: "One", album: "Wander", tags: by}}
			if c.other || c.twice {
				tracks = append(tracks, approvalTrack{title: "Two", album: "Settle", tags: by})
			}
			f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
			artist := f.artistOf(t, 0, "Nomad")
			if c.guess != "" {
				f.passNames(t, artist, c.guess)
			}
			hash := f.fetchedPicture(t, artist)
			approve := func(i int, release, group string) string {
				t.Helper()
				cand := candidateOver(release, group, tracks[i].title)
				cand.Title, cand.Artist, cand.Credits = tracks[i].album, c.becomes, []reviewCreditDoc{{Name: c.becomes, MBID: releaseArtistID}}
				id, _ := f.approve(t, cand, i)
				return id
			}
			first := approve(0, approvedRelease, approvedGroup)
			if c.twice {
				second := approve(1, rematchRelease, rematchGroup)
				f.revert(t, first)
				first = second
			}
			f.revert(t, first)
			if got := f.artistOf(t, 0, "Nomad"); got != artist {
				t.Fatalf("undone, the song is by %s, want the artist it was, %s", got, artist)
			}
			front := f.artistPicture(t, artist)
			if front.SourceHash != hash || front.Source != model.SourceEnrichment || front.Provider != "fanarttv" || front.SourceURL != "https://assets.fanart.tv/nomad.png" || front.Locked {
				t.Errorf("undone, the artist's picture = %+v, want the one fetched before, %s", front, hash)
			}
		})
	}
}

// wantFetched checks that an artist of the name has the nightly pass's id, unlocked,
// and the picture it had fetched.
func (f tracksFixture) wantFetched(t *testing.T, when string, song int, name, id, hash string) {
	t.Helper()
	artist := f.artistOf(t, song, name)
	got, row := artistID(t, f.ctx, f.svc, artist)
	if got != id || id != "" && (row == nil || row.Locked || row.Source != model.SourceEnrichment) {
		t.Errorf("%s, %s's id = %q (%+v), want the pass's, %q", when, name, got, row, id)
	}
	if front := f.artistPicture(t, artist); front.SourceHash != hash || front.Source != model.SourceEnrichment || front.Locked {
		t.Errorf("%s, %s's picture = %+v, want the one fetched before, %s", when, name, front, hash)
	}
}

// An approval takes the songs to an artist the library has already, whose id the pass
// guessed, or adds one of them as a guest: undone, that artist has the guess and the
// picture again, whom the songs do not credit then.
func TestAnUndoGivesALibraryArtistsPictureBack(t *testing.T) {
	t.Parallel()
	for _, credit := range []string{"Delta", "Nomad feat. Delta"} {
		t.Run(credit, func(t *testing.T) {
			t.Parallel()
			by := func(artist string) map[string]string {
				return map[string]string{"ARTIST": artist, "ALBUMARTIST": artist}
			}
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Wander", tags: by("Nomad")}, approvalTrack{title: "Hers", album: "River", tags: by("Delta")})
			delta := f.artistOf(t, 1, "Delta")
			f.passNames(t, delta, trackArtistID)
			hash := f.fetchedPicture(t, delta)
			cand := candidateOver(approvedRelease, approvedGroup, "One")
			cand.Title, cand.Artist, cand.Credits = "Wander", credit, []reviewCreditDoc{{Name: "Nomad", MBID: nomadArtistID}, {Name: "Delta", MBID: guestArtistID}}
			if credit == "Delta" {
				cand.Credits = cand.Credits[1:]
			}
			id, _ := f.approve(t, cand, 0)
			if got, row := artistID(t, f.ctx, f.svc, delta); !approvedArtistID(got, row, guestArtistID) {
				t.Fatalf("approved, Delta's id = %q (%+v), want the release's", got, row)
			}
			f.revert(t, id)
			f.wantFetched(t, "undone", 1, "Delta", trackArtistID, hash)
		})
	}
}

// Two albums of one artist are approved one by one under a corrected name, the second
// leaving the artist no song. Undone in either order, or the first alone, the artist is
// back with what the pass had found.
func TestAnArtistApprovedAwayAlbumByAlbumComesBackWhole(t *testing.T) {
	t.Parallel()
	for _, guess := range []string{trackArtistID, ""} {
		for _, undo := range [][]int{{0, 1}, {1, 0}, {0}, {1}} {
			t.Run(fmt.Sprintf("guess %q, undone %v", guess, undo), func(t *testing.T) {
				t.Parallel()
				by := map[string]string{"ARTIST": "Nomad", "ALBUMARTIST": "Nomad"}
				f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Wander", tags: by}, approvalTrack{title: "Two", album: "Settle", tags: by})
				artist := f.artistOf(t, 0, "Nomad")
				if guess != "" {
					f.passNames(t, artist, guess)
				}
				hash := f.fetchedPicture(t, artist)
				var ids []string
				for i, r := range [][2]string{{approvedRelease, approvedGroup}, {rematchRelease, rematchGroup}} {
					cand := candidateOver(r[0], r[1], []string{"One", "Two"}[i])
					cand.Title, cand.Credits = []string{"Wander", "Settle"}[i], []reviewCreditDoc{{Name: cand.Artist, MBID: releaseArtistID}}
					id, _ := f.approve(t, cand, i)
					ids = append(ids, id)
				}
				for _, i := range undo {
					f.revert(t, ids[i])
					f.wantFetched(t, fmt.Sprintf("song %d undone", i), i, "Nomad", guess, hash)
				}
			})
		}
	}
}

// An approval the server stopped in, at each of its steps, then given up or tried again
// and undone, costs the artist nothing the pass had fetched.
func TestAStoppedApprovalKeepsAnArtistsPicture(t *testing.T) {
	t.Parallel()
	for _, becomes := range []string{"Nomad", "The Release Artist"} {
		for _, step := range []string{"batch", "marks", "ids"} {
			for _, again := range []bool{false, true} {
				t.Run(fmt.Sprintf("to %s, stopped at %s, tried again %t", becomes, step, again), func(t *testing.T) {
					t.Parallel()
					f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Wander", tags: map[string]string{"ARTIST": "Nomad", "ALBUMARTIST": "Nomad"}})
					artist := f.artistOf(t, 0, "Nomad")
					f.passNames(t, artist, trackArtistID)
					hash := f.fetchedPicture(t, artist)
					cand := candidateOver(approvedRelease, approvedGroup, "One")
					cand.Title, cand.Artist, cand.Credits = "Wander", becomes, []reviewCreditDoc{{Name: becomes, MBID: releaseArtistID}}
					e := pendingMatch(t, f.ctx, f.svc, cand, f.items[0])
					stopped := errors.New("the server stopped")
					f.svc.Ingest.joinStepHook = func(at string) error {
						if at == step {
							return stopped
						}
						return nil
					}
					if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err == nil {
						t.Fatal("the approval went through")
					}
					f.svc.Ingest.joinStepHook = nil
					if again {
						f.decide(t, e.ID, "approve")
						f.revert(t, e.ID)
					} else {
						f.decide(t, e.ID, "skip")
					}
					f.wantFetched(t, "after it all", 0, "Nomad", trackArtistID, hash)
				})
			}
		}
	}
}

// The pass knew one of an artist's two spellings, and songs under that one are approved
// to the other, who is in the library and takes the id. Undone, the other keeps it, as
// its songs are not the approval's, and the first has the picture of before with no id.
// Where a person said since that the id is the other's, the picture is of nobody else.
func TestAnUndoGivesThePictureBackWhereTheIDStaysWithTheOtherSpelling(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		two, typed bool
	}{{"one approval", false, false}, {"the first of two", true, false}, {"a person's since", false, true}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			by := func(artist string) map[string]string {
				return map[string]string{"ARTIST": artist, "ALBUMARTIST": artist}
			}
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Wander", tags: by("Nomad")},
				approvalTrack{title: "Two", album: "Settle", tags: by(map[bool]string{true: "Nomad", false: "The Release Artist"}[c.two])},
				approvalTrack{title: "Three", album: "River", tags: by("The Release Artist")})
			artist, other := f.artistOf(t, 0, "Nomad"), f.artistOf(t, 2, "The Release Artist")
			f.passNames(t, artist, releaseArtistID)
			hash := f.fetchedPicture(t, artist)
			approve := func(i int, title, release, group string) string {
				cand := candidateOver(release, group, title)
				cand.Credits = []reviewCreditDoc{{Name: cand.Artist, MBID: releaseArtistID}}
				id, _ := f.approve(t, cand, i)
				return id
			}
			var id string
			if c.two {
				approve(1, "Two", rematchRelease, rematchGroup)
			}
			id = approve(0, "One", approvedRelease, approvedGroup)
			if got, row := artistID(t, f.ctx, f.svc, other); !approvedArtistID(got, row, releaseArtistID) {
				t.Fatalf("approved, the other's id = %q (%+v), want the release's", got, row)
			}
			if c.typed {
				f.setArtistID(t, other, releaseArtistID, MetadataEditParams{Lock: true, Force: true})
			}
			f.revert(t, id)
			if got, _ := artistID(t, f.ctx, f.svc, other); got != releaseArtistID {
				t.Errorf("undone, the other's id = %q, want it kept", got)
			}
			if c.typed {
				if front := f.artistPicture(t, f.artistOf(t, 0, "Nomad")); front.SourceHash != "" {
					t.Errorf("undone, Nomad's picture = %+v, want none: it is of the other", front)
				}
				return
			}
			f.wantFetched(t, "undone", 0, "Nomad", "", hash)
		})
	}
}

// An undo the server stopped in, as the approval's id was out of the files and the guess
// not back yet, ends like any other when it goes on.
func TestAnUndoStoppedBeforeTheGuessFinishes(t *testing.T) {
	t.Parallel()
	for _, guess := range []string{trackArtistID, releaseArtistID} {
		t.Run(guess, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Wander", tags: map[string]string{"ARTIST": "Nomad", "ALBUMARTIST": "Nomad"}})
			artist := f.artistOf(t, 0, "Nomad")
			f.passNames(t, artist, guess)
			hash := f.fetchedPicture(t, artist)
			cand := candidateOver(approvedRelease, approvedGroup, "One")
			cand.Title, cand.Artist, cand.Credits = "Wander", "Nomad", []reviewCreditDoc{{Name: "Nomad", MBID: releaseArtistID}}
			id, _ := f.approve(t, cand, 0)
			f.svc.Ingest.joinStepHook = func(at string) error {
				if at == "guess" {
					return errors.New("the server stopped")
				}
				return nil
			}
			if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err == nil {
				t.Fatal("the undo went through")
			}
			f.svc.Ingest.joinStepHook = nil
			f.revert(t, id)
			f.wantFetched(t, "undone at the second try", 0, "Nomad", guess, hash)
			if got := fileTag(t, f.paths[0], tag.MBArtistID); got != "" {
				t.Errorf("undone, the file names the artist %q, want nobody", got)
			}
		})
	}
}

// Songs an approval took while their library was read-only are made one audiobook, which
// leaves an item of the two: the undo passes over the one that is gone, and the author has
// the pass's id again.
func TestAnUndoOfAGuessPassesOverASongThatWentIntoABook(t *testing.T) {
	t.Parallel()
	by := map[string]string{"ARTIST": "Nomad", "ALBUMARTIST": "Nomad"}
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Wander", tags: by}, approvalTrack{title: "Two", album: "Wander", tags: by})
	artist := f.artistOf(t, 0, "Nomad")
	f.passNames(t, artist, trackArtistID)
	setLibrariesReadOnly(t, f.ctx, f.svc, f.uc, true)
	cand := candidateOver(approvedRelease, approvedGroup, "One", "Two")
	cand.Title, cand.Artist, cand.Credits = "Wander", "Nomad", []reviewCreditDoc{{Name: "Nomad", MBID: releaseArtistID}}
	id, _ := f.approve(t, cand, 0, 1)
	setLibrariesReadOnly(t, f.ctx, f.svc, f.uc, false)
	f.becomesABook(t, 0, 1)
	f.revert(t, id)
	if got, row := artistID(t, f.ctx, f.svc, artist); got != trackArtistID || row == nil || row.Locked {
		t.Errorf("undone, the author's id = %q (%+v), want the pass's, %q", got, row, trackArtistID)
	}
}

// An artist is renamed to the spelling the release has, under the id the pass had found:
// the picture fetched by that id is theirs under either name, and does not wait for the
// next pass. Undone, it is there again.
func TestAnArtistRenamedUnderItsOwnIDKeepsItsPicture(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Wander", tags: map[string]string{"ARTIST": "Beatles", "ALBUMARTIST": "Beatles"}})
	artist := f.artistOf(t, 0, "Beatles")
	f.passNames(t, artist, releaseArtistID)
	hash := f.fetchedPicture(t, artist)
	cand := candidateOver(approvedRelease, approvedGroup, "One")
	cand.Title, cand.Artist, cand.Credits = "Wander", "The Beatles", []reviewCreditDoc{{Name: "The Beatles", MBID: releaseArtistID}}
	id, _ := f.approve(t, cand, 0)
	if front := f.artistPicture(t, f.artistOf(t, 0, "The Beatles")); front.SourceHash != hash || front.Provider != "fanarttv" || front.Locked {
		t.Errorf("approved, the artist's picture = %+v, want the one fetched by the id, %s", front, hash)
	}
	f.revert(t, id)
	f.wantFetched(t, "undone", 0, "Beatles", releaseArtistID, hash)
}

// Two approvals that give an artist an id over the pass's each keep the picture that
// goes, and share the bytes. The one undone first takes its own share alone along.
func TestApprovalsShareAnArtistsKeptPicture(t *testing.T) {
	t.Parallel()
	by := map[string]string{"ARTIST": "Nomad", "ALBUMARTIST": "Nomad"}
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Wander", tags: by}, approvalTrack{title: "Two", album: "Settle", tags: by},
		approvalTrack{title: "Three", album: "Third", tags: by})
	artist := f.artistOf(t, 0, "Nomad")
	f.passNames(t, artist, trackArtistID)
	hash := f.fetchedPicture(t, artist)
	var ids []string
	var kept []os.FileInfo
	for i, album := range []string{"Wander", "Settle"} {
		cand := candidateOver([]string{approvedRelease, rematchRelease}[i], []string{approvedGroup, rematchGroup}[i], f.item(t, i).Title)
		cand.Title, cand.Artist, cand.Credits = album, "Nomad", []reviewCreditDoc{{Name: "Nomad", MBID: releaseArtistID}}
		id, _ := f.approve(t, cand, i)
		info, err := os.Stat(filepath.Join(f.svc.Ingest.reviewCoverDir, id, hash))
		if err != nil {
			t.Fatal(err)
		}
		ids, kept = append(ids, id), append(kept, info)
	}
	if !os.SameFile(kept[0], kept[1]) {
		t.Error("the second approval keeps a copy of the picture, want the first's bytes shared")
	}
	f.revert(t, ids[0])
	f.revert(t, ids[1])
	f.wantFetched(t, "both undone", 0, "Nomad", trackArtistID, hash)
}

// An artist who keeps an approval's id through its undo, since another song's file
// names it, loses nothing that was fetched by it.
func TestAnArtistWhoKeepsTheIDKeepsItsPicture(t *testing.T) {
	t.Parallel()
	by := map[string]string{"ARTIST": "Nomad", "ALBUMARTIST": "Nomad"}
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Wander", tags: by}, approvalTrack{title: "Two", album: "Settle", tags: by})
	artist := f.artistOf(t, 0, "Nomad")
	f.passNames(t, artist, trackArtistID)
	cand := candidateOver(approvedRelease, approvedGroup, "One")
	cand.Title, cand.Artist, cand.Credits = "Wander", "Nomad", []reviewCreditDoc{{Name: "Nomad", MBID: releaseArtistID}}
	id, _ := f.approve(t, cand, 0)
	hash := f.fetchedPicture(t, artist)
	setFileTag(t, f.paths[1], tag.MBArtistID, releaseArtistID)
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	f.revert(t, id)
	if got, row := artistID(t, f.ctx, f.svc, artist); !approvedArtistID(got, row, releaseArtistID) {
		t.Fatalf("undone, the artist's id = %q (%+v), want the one the other song names", got, row)
	}
	if front := f.artistPicture(t, artist); front.SourceHash != hash {
		t.Errorf("undone, the artist's picture = %+v, want it untouched", front)
	}
}

// fetchedPicture gives an artist a picture as the nightly pass fetches one, and
// answers its hash.
func (f tracksFixture) fetchedPicture(t *testing.T, artist model.PID) string {
	t.Helper()
	if err := f.svc.lib.SetEntityArt(f.ctx, model.ArtArtist, artist, model.ArtRoleFront, coverPNG(t, 90), waxbin.ArtEditOptions{
		Source: model.SourceEnrichment, Provider: "fanarttv", SourceURL: "https://assets.fanart.tv/nomad.png", Lock: model.LockOff}); err != nil {
		t.Fatal(err)
	}
	return f.artistPicture(t, artist).SourceHash
}

func (f tracksFixture) artistPicture(t *testing.T, artist model.PID) model.ArtRoleInfo {
	t.Helper()
	front, err := f.svc.Editor.frontSlot(f.ctx, model.EntityRef{Type: model.ArtArtist, PID: artist})
	if err != nil {
		t.Fatal(err)
	}
	return front
}

// passNames gives an artist an id as the nightly pass does.
func (f tracksFixture) passNames(t *testing.T, artist model.PID, id string) {
	t.Helper()
	for _, e := range unowedEdits(map[string]entityFact{"mbid": {Value: id, Source: model.SourceEnrichment, Provider: reviewMatchProvider}}) {
		if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeArtist, artist, e.fields, e.opts); err != nil {
			t.Fatal(err)
		}
	}
}
