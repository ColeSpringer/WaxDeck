package service

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"

	"github.com/colespringer/waxdeck/fixtures"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// Two sessions of one item from one start and one client, as an untimed
// scrobble naming a song twice records, are two entries the log tells
// apart by their ids.
func TestTheListenLogAnswersEachSessionsOwnID(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := spellingLibrary(t, spellingTrack("twice", time.Second, map[string]string{"TITLE": "Twice"}))
	items := spellingWalk(t, ctx, svc, admin, 10)
	if len(items) != 1 {
		t.Fatalf("scanned %d items, want 1", len(items))
	}
	_, pid, _ := parseAPIPID(items[0].PID)
	at := time.Now().Add(-time.Minute).UTC()
	var sessions []wdb.ListenSession
	for _, id := range []string{"twice-a", "twice-b"} {
		sessions = append(sessions, wdb.ListenSession{UserID: admin.ID, SessionID: id, ItemPID: string(pid),
			MediaType: "music", StartedAt: at, MsPlayed: 1000, Client: "a-client", Counted: true})
	}
	if _, err := svc.db.InsertListens(ctx, sessions); err != nil {
		t.Fatal(err)
	}
	log, err := svc.Reads.ListenLog(ctx, admin, "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(log.Sessions) != 2 {
		t.Fatalf("log = %+v, want two sessions", log.Sessions)
	}
	got := map[string]bool{log.Sessions[0].SessionID: true, log.Sessions[1].SessionID: true}
	if !got["twice-a"] || !got["twice-b"] {
		t.Fatalf("session ids = %q and %q, want twice-a and twice-b", log.Sessions[0].SessionID, log.Sessions[1].SessionID)
	}
}

// A row draws the cover of an item the caller can open, or its station's
// logo. One in the trash, outside the caller's libraries or gone draws
// nothing and keeps its pid.
func TestTheListenLogPicturesWhatTheCallerCanOpen(t *testing.T) {
	t.Parallel()
	libA, libB := t.TempDir(), t.TempDir()
	for _, s := range []struct{ lib, title string }{
		{libA, "Covered"}, {libA, "Bare"}, {libA, "Trashed"}, {libB, "Elsewhere"},
	} {
		if _, err := fixtures.Generate(filepath.Join(s.lib, s.title), fixtures.Spec{
			Name: s.title, Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
			Tags: map[string]string{"TITLE": s.title, "ARTIST": s.title, "ALBUM": s.title},
		}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.Roots = []Root{{Name: "a", Path: libA}, {Name: "b", Path: libB}}
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	items := map[string]string{} // title to API pid
	for _, it := range spellingWalk(t, ctx, svc, admin, 10) {
		items[it.Title] = it.PID
	}
	if len(items) != 4 {
		t.Fatalf("scanned %v, want four tracks", items)
	}
	for _, title := range []string{"Covered", "Trashed", "Elsewhere"} {
		if _, err := svc.Editor.SetItemArtwork(ctx, admin, items[title], "front", coverPNG(t, 40), false, false); err != nil {
			t.Fatal(err)
		}
	}
	hashes, err := svc.Reads.ArtVersions(ctx, []string{items["Covered"], items["Elsewhere"]})
	if err != nil || len(hashes) != 2 {
		t.Fatalf("cover versions = %v (%v)", hashes, err)
	}
	var stations []string
	for _, name := range []string{"Still Here", "Deleted"} {
		st, err := svc.Radio.CreateRadioStation(ctx, admin, RadioStationEdit{Name: name, StreamURL: "https://ice.example.net/" + name[:4]})
		if err != nil {
			t.Fatal(err)
		}
		stations = append(stations, st.PID)
	}

	var sessions []wdb.ListenSession
	listen := func(id, apiPID, mt string) {
		_, bare, _ := parseAPIPID(apiPID)
		sessions = append(sessions, wdb.ListenSession{UserID: admin.ID, SessionID: id, ItemPID: string(bare),
			MediaType: mt, StartedAt: time.Now().Add(-time.Minute).UTC(), MsPlayed: 60_000, Counted: true})
	}
	for title, pid := range items {
		listen(title, pid, "music")
	}
	listen("Still Here", stations[0], "radio")
	listen("Deleted", stations[1], "radio")
	if _, err := svc.db.InsertListens(ctx, sessions); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Tools.DeleteItems(ctx, admin, []string{items["Trashed"]}, "trash", false); err != nil {
		t.Fatal(err)
	}
	if err := svc.Radio.DeleteRadioStation(ctx, stations[1]); err != nil {
		t.Fatal(err)
	}

	covered, err := svc.lib.GetMany(ctx, []model.PID{mustBare(t, items["Covered"])})
	if err != nil || len(covered) != 1 {
		t.Fatalf("covered view = %v (%v)", covered, err)
	}
	granted := &UserCtx{ID: admin.ID, CatalogPID: admin.CatalogPID, Explicit: true,
		Libraries: map[string]bool{string(covered[0].LibraryPID): true}}

	type picture struct{ pid, art, hash string }
	read := func(uc *UserCtx) map[string]picture {
		t.Helper()
		log, err := svc.Reads.ListenLog(ctx, uc, "", "", 20)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]picture{}
		for _, e := range log.Sessions {
			out[e.SessionID] = picture{e.PID, e.ArtPID, e.ArtHash}
		}
		return out
	}
	want := map[string]picture{
		"Covered":    {items["Covered"], items["Covered"], hashes[items["Covered"]]},
		"Bare":       {items["Bare"], items["Bare"], ""},
		"Trashed":    {items["Trashed"], "", ""},
		"Elsewhere":  {items["Elsewhere"], "", ""},
		"Still Here": {stations[0], stations[0], ""},
		"Deleted":    {stations[1], "", ""},
	}
	got := read(granted)
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s = %+v, want %+v", id, got[id], w)
		}
	}
	// The administrator reaches the other library.
	if g, w := read(admin)["Elsewhere"], (picture{items["Elsewhere"], items["Elsewhere"], hashes[items["Elsewhere"]]}); g != w {
		t.Errorf("Elsewhere for the administrator = %+v, want %+v", g, w)
	}
}
