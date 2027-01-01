package api

import (
	"fmt"
	"slices"
	"testing"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// taggedRoot is a second root holding one remaster tagged with what the
// rule fields read, and one song with none of it.
func taggedRoot(t *testing.T) service.Root {
	t.Helper()
	dir := t.TempDir()
	if _, err := fixtures.Generate(dir,
		fixtures.Spec{Name: "remaster", Codec: fixtures.CodecFLAC, Tags: map[string]string{
			"TITLE": "Remaster Song", "ARTIST": "Old Band", "ALBUM": "Reissue",
			"DATE": "2011-09-26", "ORIGINALDATE": "1983-03-01", "MEDIA": "Vinyl",
			"PRODUCER": "Pia Producer", "DJMIXER": "Dee Mixer", "ITUNESADVISORY": "1",
		}},
		fixtures.Spec{Name: "plain", Codec: fixtures.CodecFLAC, Duration: 2e9, Tags: map[string]string{
			"TITLE": "Plain Song", "ARTIST": "New Band", "ALBUM": "Debut", "DATE": "2024",
		}},
	); err != nil {
		t.Fatalf("generating the tagged root: %v", err)
	}
	return service.Root{Name: "tagged", Path: dir}
}

// previewTitles is what a rule of one condition finds.
func previewTitles(t *testing.T, h *harness, cond map[string]any) []string {
	t.Helper()
	cond["type"] = "condition"
	resp := h.postJSON(t, "/api/v1/playlists/preview", map[string]any{"root": cond})
	if resp.StatusCode != 200 {
		t.Errorf("preview %v status = %d", cond, resp.StatusCode)
		resp.Body.Close()
		return nil
	}
	var titles []string
	for _, it := range decode[PlaylistPreview](t, resp).Items {
		titles = append(titles, it.Title)
	}
	return titles
}

// Who produced a song, when it came out and first came out, the medium of
// its disc and its advisory can all be asked for by a rule.
func TestARuleFindsCreditsDatesMediumAndAdvisory(t *testing.T) {
	t.Parallel()
	h := newHarness(t, taggedRoot(t))

	for _, c := range []struct {
		field, op, value string
		values           []string
		want             []string
	}{
		{field: "producer", op: "is", value: "Pia Producer", want: []string{"Remaster Song"}},
		{field: "djMixer", op: "is", value: "Dee Mixer", want: []string{"Remaster Song"}},
		{field: "originalYear", op: "inTheRange", values: []string{"1980", "1989"}, want: []string{"Remaster Song"}},
		{field: "originalDate", op: "startsWith", value: "1983-03", want: []string{"Remaster Song"}},
		{field: "releaseDate", op: "after", value: "2012", want: []string{"Plain Song"}},
		{field: "releaseDate", op: "is", value: "2011-09-26", want: []string{"Remaster Song"}},
		{field: "discMedia", op: "is", value: "Vinyl", want: []string{"Remaster Song"}},
		{field: "advisory", op: "is", value: "explicit", want: []string{"Remaster Song"}},
	} {
		cond := map[string]any{"field": c.field, "op": c.op}
		if c.values != nil {
			cond["values"] = c.values
		} else {
			cond["value"] = c.value
		}
		if got := previewTitles(t, h, cond); !slices.Equal(got, c.want) {
			t.Errorf("%s %s %q%q = %v, want %v", c.field, c.op, c.value, c.values, got, c.want)
		}
	}

	// Neither marking: every song but the explicit one.
	got := previewTitles(t, h, map[string]any{"field": "advisory", "op": "is", "value": ""})
	if slices.Contains(got, "Remaster Song") || !slices.Contains(got, "Plain Song") {
		t.Errorf("advisory is empty = %v, want the unmarked songs", got)
	}

	// A document may sort on these too, so a saved rule must take it.
	for _, field := range []string{"producer", "originalYear", "originalDate", "releaseDate", "advisory"} {
		resp := h.postJSON(t, "/api/v1/playlists/preview", map[string]any{
			"root":  map[string]any{"type": "all"},
			"sorts": []any{map[string]any{"field": field}},
		})
		wantStatus(t, resp, 200, "sorting by "+field)
		resp.Body.Close()
	}

	for _, bad := range []map[string]any{
		{"field": "releaseDate", "op": "is", "value": "2019-13"},
		{"field": "originalDate", "op": "before", "value": "last year"},
		{"field": "advisory", "op": "is", "value": "maybe"},
		{"field": "advisory", "op": "contains", "value": "explicit"},
	} {
		bad["type"] = "condition"
		resp := h.postJSON(t, "/api/v1/playlists/preview", map[string]any{"root": bad})
		wantStatus(t, resp, 400, "a value the field cannot hold")
		resp.Body.Close()
	}
}

// openImported imports a Navidrome document, saves the rule the editor
// reads unchanged, and answers it.
func openImported(t *testing.T, h *harness, name string, leaves ...any) []RuleNode {
	t.Helper()
	resp := h.postJSON(t, "/api/v1/playlists/nsp", map[string]any{"name": name, "all": leaves})
	if resp.StatusCode != 201 {
		t.Fatalf("%s: import status = %d", name, resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	resp = h.patchJSON(t, "/api/v1/playlists/"+pl.Pid, map[string]any{"rule": pl.Rule})
	if resp.StatusCode != 200 {
		t.Fatalf("%s: saving the imported rule unchanged = %d", name, resp.StatusCode)
	}
	saved := decode[Playlist](t, resp)
	if got, want := previewTotal(t, h, *saved.Rule), previewTotal(t, h, *pl.Rule); got != want {
		t.Errorf("%s: the saved rule finds %d, the imported one %d", name, got, want)
	}
	return deref2(saved.Rule.Root.Nodes)
}

func previewTotal(t *testing.T, h *harness, rule SmartRule) int {
	t.Helper()
	resp := h.postJSON(t, "/api/v1/playlists/preview", rule)
	if resp.StatusCode != 200 {
		t.Fatalf("preview status = %d", resp.StatusCode)
	}
	return decode[PlaylistPreview](t, resp).Total
}

// Navidrome's year is when the music first came out, so a decade
// playlist opens in the editor on the original year and saves as it is.
func TestANavidromeYearRuleOpensInTheEditor(t *testing.T) {
	t.Parallel()
	h := newHarness(t, taggedRoot(t))

	nodes := openImported(t, h, "Eighties",
		map[string]any{"inTheRange": map[string]any{"year": []any{1980, 1989}}},
		map[string]any{"before": map[string]any{"date": "1984-01-01"}},
	)
	if len(nodes) != 2 || deref(nodes[0].Field) != "originalYear" || deref(nodes[1].Field) != "originalDate" {
		t.Fatalf("imported rule = %+v, want originalYear and originalDate", nodes)
	}
	if got := previewTitles(t, h, map[string]any{"field": "originalYear", "op": "inTheRange",
		"values": []string{"1980", "1989"}}); !slices.Equal(got, []string{"Remaster Song"}) {
		t.Errorf("decade = %v, want the remaster", got)
	}
}

func TestANavidromeExplicitStatusRuleOpensInTheEditor(t *testing.T) {
	t.Parallel()
	h := newHarness(t, taggedRoot(t))

	for _, c := range []struct {
		op                string
		status            any
		wantOp, wantValue string
	}{
		{"is", "e", "is", "explicit"},
		{"isNot", "c", "isNot", "clean"},
		{"is", "", "is", ""},
		{"isMissing", true, "isMissing", ""},
		{"isPresent", true, "isPresent", ""},
	} {
		nodes := openImported(t, h, fmt.Sprint("Status ", c.op, c.status),
			map[string]any{c.op: map[string]any{"explicitstatus": c.status}})
		if len(nodes) != 1 || deref(nodes[0].Field) != "advisory" || deref(nodes[0].Op) != c.wantOp ||
			deref(nodes[0].Value) != c.wantValue {
			t.Errorf("%s %v imported as %+v, want advisory %s %q", c.op, c.status, nodes, c.wantOp, c.wantValue)
		}
	}
}

// A label's series is played in the order of its catalog numbers.
func TestANavidromePlaylistSortedByCatalogNumberSaves(t *testing.T) {
	t.Parallel()
	h := newHarness(t, taggedRoot(t))

	resp := h.postJSON(t, "/api/v1/playlists/nsp", map[string]any{"name": "Series",
		"all": []any{map[string]any{"isPresent": map[string]any{"catalognumber": true}}}, "sort": "catalognumber"})
	if resp.StatusCode != 201 {
		t.Fatalf("import status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	resp = h.patchJSON(t, "/api/v1/playlists/"+pl.Pid, map[string]any{"rule": pl.Rule})
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("saving the imported rule unchanged = %d", resp.StatusCode)
	}
}
