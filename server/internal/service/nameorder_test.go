package service

import (
	"slices"
	"testing"

	"github.com/colespringer/waxbin/model"
)

// A list by name files an accented one under its letter, as the indexes do.
func TestNamesFileUnderTheirLetter(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	want := []string{"alba", "Éclair", "Most played", "Órbita Laika", "Zeta"}
	stations := []string{"alba", "Éclair", "Órbita Laika", "Zeta"}
	for _, name := range []string{"Zeta", "Órbita Laika", "alba", "Éclair"} {
		if _, err := svc.Playlists.CreatePlaylist(ctx, uc, PlaylistCreate{Name: name, Kind: string(model.PlaylistStatic)}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Radio.CreateRadioStation(ctx, uc, RadioStationEdit{Name: name, StreamURL: "http://radio.example/" + name}); err != nil {
			t.Fatal(err)
		}
	}
	for _, limit := range []int{1, 2, 50} {
		var got []string
		for cursor := ""; ; {
			page, err := svc.Playlists.List(ctx, uc, "", cursor, limit)
			if err != nil {
				t.Fatal(err)
			}
			for _, pl := range page.Playlists {
				got = append(got, pl.Name)
			}
			if page.Next == "" || len(got) > 10 {
				break
			}
			cursor = page.Next
		}
		if !slices.Equal(got, want) {
			t.Errorf("playlists, %d a page: %q, want %q", limit, got, want)
		}
	}
	rows, err := svc.Radio.Stations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range rows {
		got = append(got, s.Name)
	}
	if !slices.Equal(got, stations) {
		t.Errorf("stations: %q, want %q", got, stations)
	}
}

// A playlist deleted between two pages moves none of the rest off them.
func TestPlaylistPagesOutliveADelete(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	pids := map[string]string{}
	for _, name := range []string{"A", "B", "C", "D"} {
		pl, err := svc.Playlists.CreatePlaylist(ctx, uc, PlaylistCreate{Name: name, Kind: string(model.PlaylistStatic)})
		if err != nil {
			t.Fatal(err)
		}
		pids[name] = pl.PID
	}
	first, err := svc.Playlists.List(ctx, uc, "", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Playlists.DeletePlaylist(ctx, uc, pids["A"]); err != nil {
		t.Fatal(err)
	}
	second, err := svc.Playlists.List(ctx, uc, "", first.Next, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Playlists) != 2 || second.Playlists[0].Name != "C" {
		t.Errorf("the page after A and B, with A deleted since, is %+v, want C first", second.Playlists)
	}
}
