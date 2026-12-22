package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The list with a gap names three entries and serves no audio for the
// middle one, a 404 as a source that no longer has it answers.
func TestTheGapListHasNoAudioForItsMiddleEntry(t *testing.T) {
	dir := t.TempDir()
	if err := generateGap(dir); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&server{dir: dir})
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/playlist-gap")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m manifest
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	if m.ID != "PLstubgap" || m.Title != "Stub Gap" || len(m.Entries) != 3 {
		t.Fatalf("manifest = %+v, want three entries of its own", m)
	}
	for i, want := range []int{http.StatusOK, http.StatusNotFound, http.StatusOK} {
		resp, err := http.Get(srv.URL + "/audio/" + m.Entries[i].ID)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s (%s) answered %d, want %d", m.Entries[i].ID, m.Entries[i].Title, resp.StatusCode, want)
		}
	}
}
