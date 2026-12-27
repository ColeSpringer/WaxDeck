package waxtapsource

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/syncsource"

	waxtap "github.com/colespringer/waxtap/v3"
)

func snapshotProvider(f *fakeTap, maxItems int) *Provider {
	return newProvider(f, Config{WorkDir: "unused", MaxItems: maxItems},
		slog.New(slog.DiscardHandler), nil)
}

func TestPlaylistSnapshotKeepsOrderAndFlagsUnavailable(t *testing.T) {
	idA, idB, idC := vid(1), vid(2), vid(3)
	f := &fakeTap{
		playlist: waxtap.Playlist{
			ID: "PL1", Title: "Road Tapes", Author: "someone",
			Entries: []waxtap.PlaylistEntry{
				{VideoID: idA, Title: "a", Index: 0, Duration: 2 * time.Minute},
				{VideoID: idB, Title: "b", Index: 1},
				{VideoID: idC, Title: "c", Index: 2},
			},
		},
		infos: map[string]*waxtap.Video{
			idA: {ID: idA, Title: "Track A", Thumbnails: webLadder(idA)},
			idC: {ID: idC, Title: "Track C", Thumbnails: webLadder(idC)},
		},
		infoErrs: map[string]error{idB: waxtap.ErrMembersOnly},
	}
	snap, err := snapshotProvider(f, 0).PlaylistSnapshot(context.Background(), "https://youtube.example/pl", syncsource.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if snap.ID != "PL1" || snap.Title != "Road Tapes" || snap.Author != "someone" {
		t.Fatalf("playlist identity: %+v", snap)
	}
	if len(snap.Entries) != 3 {
		t.Fatalf("an unavailable entry was dropped: %+v", snap.Entries)
	}
	for i, want := range []string{idA, idB, idC} {
		if snap.Entries[i].ID != want || snap.Entries[i].Index != i {
			t.Fatalf("order broke at %d: %+v", i, snap.Entries[i])
		}
	}
	b := snap.Entries[1]
	if !b.Unavailable || !b.AvailabilityKnown {
		t.Fatalf("members-only entry not flagged: %+v", b)
	}
	if b.Title != "b" {
		t.Fatalf("unavailable entry lost its listing title: %+v", b)
	}
	a := snap.Entries[0]
	if a.Unavailable || !a.AvailabilityKnown || a.Title != "Track A" || a.ThumbnailURL != coverOf(idA) {
		t.Fatalf("enriched entry: %+v", a)
	}
	if snap.Truncated {
		t.Fatal("nothing was truncated")
	}
}

// TestPlaylistSnapshotLeavesDeferredEntriesUnknown is the same
// sentinel under the other status: an entry enumeration ran out of
// budget on says nothing about the video, so it must not come back
// marked unavailable - a mirror would drop it, permanently, on nothing.
func TestPlaylistSnapshotLeavesDeferredEntriesUnknown(t *testing.T) {
	f := &fakeTap{
		playlist: waxtap.Playlist{
			ID: "PL1", Title: "Road Tapes",
			Entries: []waxtap.PlaylistEntry{
				{VideoID: "vid-a", Title: "a", Index: 0},
				{VideoID: "vid-b", Title: "b", Index: 1},
				{VideoID: "vid-c", Title: "c", Index: 2},
			},
		},
		infos:    map[string]*waxtap.Video{"vid-a": {ID: "vid-a", Title: "Track A"}},
		infoErrs: map[string]error{"vid-b": deferredErr()},
	}
	snap, err := snapshotProvider(f, 0).PlaylistSnapshot(context.Background(), "https://youtube.example/pl", syncsource.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Entries) != 3 {
		t.Fatalf("entries = %d, want all three", len(snap.Entries))
	}
	b := snap.Entries[1]
	if b.Unavailable || b.AvailabilityKnown {
		t.Fatalf("deferred entry reported an availability verdict: %+v", b)
	}
	if b.Title != "b" {
		t.Fatalf("deferred entry lost its listing title: %+v", b)
	}
	// The entries around it are settled all the same: enumeration owns
	// the budget and spent it on them under a rotated identity.
	if a := snap.Entries[0]; !a.AvailabilityKnown || a.Unavailable {
		t.Errorf("entry before the deferral: %+v", a)
	}
	if c := snap.Entries[2]; !c.AvailabilityKnown || c.Unavailable {
		t.Errorf("entry after the deferral: %+v", c)
	}
}

// A bot check at a lookup is about the server's address and settles nothing
// of the video: the entry stays for a download to ask about. A wall with
// other words may be the video's own, which is flagged as before and holds
// up no cover behind it.
func TestPlaylistSnapshotLeavesABotCheckedEntryUnknown(t *testing.T) {
	warned := &waxtap.PlayabilityError{Status: "CONTENT_CHECK_REQUIRED", Reason: "The following content may contain suicide or self-harm topics.", Sentinel: waxtap.ErrLoginRequired}
	botCheck := &waxtap.PlayabilityError{Status: "LOGIN_REQUIRED", Reason: "Sign in to confirm you\u2019re not a bot", Sentinel: waxtap.ErrLoginRequired}
	idA, idB, idC := vid(1), vid(2), vid(3)
	f := &fakeTap{
		playlist: waxtap.Playlist{
			ID: "PL1",
			Entries: []waxtap.PlaylistEntry{
				{VideoID: idA, Title: "a", Index: 0},
				{VideoID: idB, Title: "b", Index: 1},
				{VideoID: idC, Title: "c", Index: 2},
			},
		},
		infos:    map[string]*waxtap.Video{idB: {ID: idB, Title: "Track B", Thumbnails: webLadder(idB)}},
		infoErrs: map[string]error{idA: warned, idC: botCheck},
	}
	snap, err := snapshotProvider(f, 0).PlaylistSnapshot(context.Background(), "https://youtube.example/pl", syncsource.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Entries) != 3 {
		t.Fatalf("entries = %d, want all three", len(snap.Entries))
	}
	if a := snap.Entries[0]; !a.Unavailable || !a.AvailabilityKnown {
		t.Errorf("the entry behind a content warning is not flagged: %+v", a)
	}
	if c := snap.Entries[2]; c.Unavailable || c.AvailabilityKnown {
		t.Errorf("the bot-checked entry reads as settled: %+v", c)
	}
	if snap.CoverURL != coverOf(idB) || snap.CoverUnknown {
		t.Errorf("cover = %q (unknown %v), want the first available entry's %q", snap.CoverURL, snap.CoverUnknown, coverOf(idB))
	}
}

// TestPlaylistSnapshotLeavesAWhollyRefusedPassUnknown: a mirror that
// believed a flagged address would drop every track in the playlist.
func TestPlaylistSnapshotLeavesAWhollyRefusedPassUnknown(t *testing.T) {
	var entries []waxtap.PlaylistEntry
	errs := map[string]error{}
	for i := range wholesaleFloor {
		id := "vid-" + string(rune('a'+i))
		entries = append(entries, waxtap.PlaylistEntry{VideoID: id, Title: id, Index: i})
		errs[id] = provenUnplayableErr()
	}
	f := &fakeTap{playlist: waxtap.Playlist{ID: "PL1", Entries: entries}, infoErrs: errs}
	p := snapshotProvider(f, 0)
	var logs bytes.Buffer
	p.log = slog.New(slog.NewTextHandler(&logs, nil))
	snap, err := p.PlaylistSnapshot(context.Background(), "u", syncsource.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("the refused pass was not logged:\n%s", logs.String())
	}
	for _, e := range snap.Entries {
		if e.AvailabilityKnown || e.Unavailable {
			t.Fatalf("a wholly refused pass produced a verdict: %+v", e)
		}
	}
	if !snap.CoverUnknown || snap.CoverURL != "" {
		t.Fatalf("cover = %q (unknown %v), want it unknown after a refused pass", snap.CoverURL, snap.CoverUnknown)
	}
}

func TestPlaylistSnapshotFlagsLiveEntriesUnavailable(t *testing.T) {
	f := &fakeTap{playlist: waxtap.Playlist{ID: "PL1", Entries: []waxtap.PlaylistEntry{
		{VideoID: "vid-a", Title: "a", Index: 0, LiveStatus: waxtap.LiveUpcoming},
		{VideoID: "vid-b", Title: "b", Index: 1, LiveStatus: waxtap.LiveNow},
		{VideoID: "vid-c", Title: "c", Index: 2, LiveStatus: waxtap.LiveWasLive},
	}}}
	snap, err := snapshotProvider(f, 0).PlaylistSnapshot(context.Background(), "u", syncsource.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Entries) != 3 {
		t.Fatalf("entries = %d, want all three", len(snap.Entries))
	}
	for _, e := range snap.Entries[:2] {
		if !e.AvailabilityKnown || !e.Unavailable {
			t.Errorf("live entry not flagged unavailable: %+v", e)
		}
	}
	if c := snap.Entries[2]; !c.AvailabilityKnown || c.Unavailable {
		t.Errorf("a finished stream is an ordinary entry: %+v", c)
	}
}

// The cover is the first available entry's thumbnail as a JPEG: the WEB
// ladder's own best rung is a signed resize that can answer AVIF, which the
// server cannot scale and the desktop apps cannot draw.
func TestPlaylistSnapshotCoverIsFirstAvailableThumbnail(t *testing.T) {
	gone, idA := vid(1), vid(2)
	f := &fakeTap{
		playlist: waxtap.Playlist{
			ID: "PL1",
			Entries: []waxtap.PlaylistEntry{
				{VideoID: gone, Index: 0},
				{VideoID: idA, Index: 1},
			},
		},
		infos: map[string]*waxtap.Video{
			idA: {ID: idA, Thumbnails: webLadder(idA)},
		},
		infoErrs: map[string]error{gone: waxtap.ErrVideoUnavailable},
	}
	snap, err := snapshotProvider(f, 0).PlaylistSnapshot(context.Background(), "u", syncsource.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if snap.CoverURL != coverOf(idA) || snap.CoverUnknown {
		t.Fatalf("cover = %q (unknown %v), want the first available entry's JPEG %q", snap.CoverURL, snap.CoverUnknown, coverOf(idA))
	}
}

// The cover is only known once every entry ahead of the first available
// one is settled. A throttled lookup, or an entry past the lookup budget,
// ahead of it leaves the cover unknown rather than taking a later entry's
// thumbnail or none, which a sync would read as the source's cover
// changing or gone. A list with no available entry has none.
func TestPlaylistSnapshotCoverWaitsOnUnsettledEntries(t *testing.T) {
	first, second := vid(1), vid(2)
	for _, tc := range []struct {
		name        string
		firstErr    error
		enrichLimit int
		secondErr   error
		wantUnknown bool
	}{
		{name: "a throttled lookup ahead of it", firstErr: deferredErr(), wantUnknown: true},
		{name: "an unlooked entry ahead of any available one", firstErr: waxtap.ErrMembersOnly, enrichLimit: 1, wantUnknown: true},
		{name: "no available entry", firstErr: waxtap.ErrMembersOnly, secondErr: waxtap.ErrVideoUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeTap{
				playlist: waxtap.Playlist{ID: "PL1", Entries: []waxtap.PlaylistEntry{
					{VideoID: first, Index: 0},
					{VideoID: second, Index: 1},
				}},
				infos:    map[string]*waxtap.Video{second: {ID: second, Thumbnails: webLadder(second)}},
				infoErrs: map[string]error{first: tc.firstErr},
			}
			if tc.secondErr != nil {
				f.infoErrs[second] = tc.secondErr
			}
			snap, err := snapshotProvider(f, 0).PlaylistSnapshot(context.Background(), "u",
				syncsource.SnapshotOptions{EnrichLimit: tc.enrichLimit})
			if err != nil {
				t.Fatal(err)
			}
			if snap.CoverURL != "" || snap.CoverUnknown != tc.wantUnknown {
				t.Fatalf("cover = %q (unknown %v), want none (unknown %v)", snap.CoverURL, snap.CoverUnknown, tc.wantUnknown)
			}
		})
	}
}

func TestPlaylistSnapshotBoundsEnrichmentNotTheListing(t *testing.T) {
	var entries []waxtap.PlaylistEntry
	for i := range enrichLimit + 10 {
		entries = append(entries, waxtap.PlaylistEntry{
			VideoID: string(rune('a'+i%26)) + "-vid", Index: i, Title: "t",
		})
	}
	// Distinct ids so the info-call count is honest.
	for i := range entries {
		entries[i].VideoID = "vid-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
	}
	f := &fakeTap{playlist: waxtap.Playlist{ID: "PL1", Entries: entries}}
	snap, err := snapshotProvider(f, 0).PlaylistSnapshot(context.Background(), "u", syncsource.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Entries) != enrichLimit+10 {
		t.Fatalf("listing was capped: %d", len(snap.Entries))
	}
	if len(f.infoCalls) != enrichLimit {
		t.Fatalf("info calls: %d want %d", len(f.infoCalls), enrichLimit)
	}
	tail := snap.Entries[enrichLimit]
	if tail.AvailabilityKnown || tail.Unavailable {
		t.Fatalf("past the budget availability must be unknown: %+v", tail)
	}
}

func TestPlaylistSnapshotHardErrorFailsTheRun(t *testing.T) {
	wire := errors.New("network down")
	f := &fakeTap{
		playlist: waxtap.Playlist{ID: "PL1", Entries: []waxtap.PlaylistEntry{{VideoID: "vid-a"}}},
		infoErrs: map[string]error{"vid-a": wire},
	}
	if _, err := snapshotProvider(f, 0).PlaylistSnapshot(context.Background(), "u", syncsource.SnapshotOptions{}); !errors.Is(err, wire) {
		t.Fatalf("hard error swallowed: %v", err)
	}
}

func TestPlaylistSnapshotHonorsProbeOptions(t *testing.T) {
	f := &fakeTap{
		playlist: waxtap.Playlist{
			ID: "PL1", Title: "Road Tapes", VideoCount: 3000,
			Entries: []waxtap.PlaylistEntry{
				{VideoID: vid(1), Index: 0},
				{VideoID: vid(2), Index: 1},
				{VideoID: vid(3), Index: 2},
			},
		},
		infos: map[string]*waxtap.Video{
			vid(1): {ID: vid(1), Thumbnails: webLadder(vid(1))},
		},
	}
	// The bind-time probe: a couple of entries, one lookup, and the
	// identity, cover and stated count are in hand without paging the
	// source.
	snap, err := snapshotProvider(f, 0).PlaylistSnapshot(context.Background(), "u",
		syncsource.SnapshotOptions{MaxEntries: 2, EnrichLimit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if snap.IdentityKey != "youtube:PL1" || snap.CoverURL != coverOf(vid(1)) || snap.VideoCount != 3000 {
		t.Fatalf("probe identity/cover/count: %+v", snap)
	}
	if len(snap.Entries) != 2 || len(f.infoCalls) != 1 {
		t.Fatalf("probe bounds: %d entries, %d lookups", len(snap.Entries), len(f.infoCalls))
	}
}

func TestPlaylistSnapshotReportsTruncation(t *testing.T) {
	f := &fakeTap{
		playlist: waxtap.Playlist{
			ID: "PL1",
			Entries: []waxtap.PlaylistEntry{
				{VideoID: "vid-a", Index: 0},
				{VideoID: "vid-b", Index: 1},
				{VideoID: "vid-c", Index: 2},
			},
		},
	}
	snap, err := snapshotProvider(f, 2).PlaylistSnapshot(context.Background(), "u", syncsource.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Entries) != 2 || !snap.Truncated {
		t.Fatalf("cap not reported: %d entries, truncated=%v", len(snap.Entries), snap.Truncated)
	}
}
