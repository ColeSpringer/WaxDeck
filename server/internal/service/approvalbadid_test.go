package service

import (
	"fmt"
	"testing"

	"github.com/colespringer/waxlabel/tag"
)

// A file whose ids are no ids, two of each joined as some taggers save them,
// loses them alone to an approval: an undo puts all else back, in the catalog
// and the file, and leaves nothing of the release. So do two approvals undone
// in either order, and one that stopped and was tried again.
func TestAnUndoPutsAllButAMalformedIDBack(t *testing.T) {
	t.Parallel()
	const joined = priorRelease + "; " + rematchRelease
	other := approvedFacts("One", "Two")
	other.MBID, other.ReleaseGroupMBID, other.Title, other.Barcode, other.Label = rematchRelease, rematchGroup, "Other", "", "Other Label"
	for i := range other.Pairings {
		other.Pairings[i].RecordingMBID = fmt.Sprintf("9c3f6e40-ad5f-4071-9c2d-3e4f5a6b7c%02d", i)
	}
	for _, tc := range []struct {
		name string
		undo func(t *testing.T, f tracksFixture)
	}{
		{"one approval", func(t *testing.T, f tracksFixture) {
			id, _ := f.approve(t, approvedFacts("One", "Two"), 0, 1)
			f.revert(t, id)
		}},
		{"two approvals", func(t *testing.T, f tracksFixture) {
			first, _ := f.approve(t, other, 0, 1)
			second, _ := f.approve(t, approvedFacts("One", "Two"), 0, 1)
			f.revert(t, second)
			f.revert(t, first)
		}},
		{"stopped early, tried again", func(t *testing.T, f tracksFixture) {
			id := f.stopRematch(t, false, approvedFacts("One", "Two"), 0, 1)
			f.decide(t, id, "approve")
			f.revert(t, id)
		}},
		{"stopped late, tried again", func(t *testing.T, f tracksFixture) {
			id := f.stopRematch(t, true, approvedFacts("One", "Two"), 0, 1)
			f.decide(t, id, "approve")
			f.revert(t, id)
		}},
		{"stopped, then skipped", func(t *testing.T, f tracksFixture) {
			f.decide(t, f.stopRematch(t, true, approvedFacts("One", "Two"), 0, 1), "skip")
		}},
		{"a second one stopped, then skipped", func(t *testing.T, f tracksFixture) {
			first, _ := f.approve(t, other, 0, 1)
			f.decide(t, f.stopRematch(t, true, approvedFacts("One", "Two"), 0, 1), "skip")
			f.revert(t, first)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The same files without the ids say what is to be there.
			var states [2][]string
			for i, id := range []string{"", joined} {
				var tracks []approvalTrack
				for n, title := range []string{"One", "Two"} {
					tags := map[string]string{"BARCODE": fileBarcode, "LABEL": "File Label", "TRACKNUMBER": "7"}
					if id != "" {
						tags[string(tag.MBReleaseID)], tags[string(tag.MBReleaseGroupID)] = id, id
						tags[string(tag.MBRecordingID)] = fmt.Sprintf("%s; 7c3f6e40-ad5f-4071-9c2d-3e4f5a6b7c%02d", priorRelease, n)
					}
					tracks = append(tracks, approvalTrack{title: title, album: "Before", tags: tags})
				}
				f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
				if it := f.item(t, 0); it.AlbumMBID != id || it.ReleaseGroupMBID != id || it.MBID != tracks[0].tags[string(tag.MBRecordingID)] {
					t.Fatalf("the scan took %q, %q and %q, want the file's", it.AlbumMBID, it.ReleaseGroupMBID, it.MBID)
				}
				tc.undo(t, f)
				states[i] = []string{f.whole(t, 0), f.whole(t, 1)}
				if a, b := f.item(t, 0), f.item(t, 1); a.AlbumPID != b.AlbumPID || a.TrackNo != 7 {
					t.Errorf("undone: on %s and %s, number %d, want one album and their own number", a.AlbumPID, b.AlbumPID, a.TrackNo)
				}
			}
			for i := range states[0] {
				if states[1][i] != states[0][i] {
					t.Errorf("track %d of the malformed ids:\n%s\nwant what it is without them:\n%s", i, states[1][i], states[0][i])
				}
			}
		})
	}
}
