package service

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxdeck/server/internal/match"
)

// TestCandidateDocCarriesEditionFacts: the edition facts and artist ids
// MusicBrainz sent are stored with the candidate, for the reviewer to tell
// editions apart and for the approval to read back.
func TestCandidateDocCarriesEditionFacts(t *testing.T) {
	front := false
	daftPunk := match.ArtistCredit{Name: "Daft Punk", MBID: "056e4f3e-d505-4dad-8ec1-d04f521cbb56"}
	pharrell := match.ArtistCredit{Name: "Pharrell Williams", MBID: "149f91ef-1287-46da-9a8e-87fee02f1471"}
	rel := &match.Release{
		MBID: "c7e5cfae-3313-40d5-88c8-cea90656eb45", Title: "Random Access Memories", Artist: "Daft Punk",
		Disambiguation: `1/2" 15 IPS`, Status: "Bootleg", Format: "Digital Media",
		Label: "Columbia; Daft Life", CatalogNumber: "88883716862", Barcode: "0888837168625", GroupType: "album",
		Credits: []match.ArtistCredit{daftPunk}, Front: &front,
		Tracks: []match.ReleaseTrack{
			{Title: "Get Lucky", Artist: "Daft Punk feat. Pharrell Williams", Credits: []match.ArtistCredit{daftPunk, pharrell}, Disc: 1, Position: 8,
				TrackTotal: 13, DiscSubtitle: "Side One", Medium: "Digital Media", ISRCs: []string{"USQX91300108", "USQX91300809"}},
			{Title: "Beyond", Disc: 1, Position: 9},
		},
	}
	m := &match.Match{Release: rel, Pairings: []match.Pairing{{TrackIndex: 0, ReleaseIndex: 0}, {TrackIndex: 1, ReleaseIndex: 1}}}
	unit := match.Unit{Tracks: []match.Track{{PID: "tr-1", Path: "08.flac"}, {PID: "tr-2", Path: "09.flac"}}}

	doc := candidateDoc(m, unit, nil)
	if doc.Disambiguation != `1/2" 15 IPS` || doc.Status != "Bootleg" || doc.Format != "Digital Media" {
		t.Fatalf("disambiguation/status/format = %q/%q/%q", doc.Disambiguation, doc.Status, doc.Format)
	}
	if doc.Label != "Columbia; Daft Life" || doc.CatalogNumber != "88883716862" || doc.Barcode != "0888837168625" || doc.ReleaseGroupType != "album" {
		t.Fatalf("label/catalog number/barcode/type = %q/%q/%q/%q", doc.Label, doc.CatalogNumber, doc.Barcode, doc.ReleaseGroupType)
	}
	if p := doc.Pairings[0]; p.TrackTotal != 13 || p.DiscSubtitle != "Side One" || p.Medium != "Digital Media" || !reflect.DeepEqual(p.ISRCs, []string{"USQX91300108", "USQX91300809"}) {
		t.Fatalf("pairing 0 total/disc title/medium/ISRCs = %d/%q/%q/%q", p.TrackTotal, p.DiscSubtitle, p.Medium, p.ISRCs)
	}
	if want := []reviewCreditDoc{{Name: "Daft Punk", MBID: daftPunk.MBID}}; !reflect.DeepEqual(doc.Credits, want) {
		t.Fatalf("Credits = %+v, want %+v", doc.Credits, want)
	}
	if doc.Front == nil || *doc.Front {
		t.Fatalf("Front = %v, want false", doc.Front)
	}
	if want := []reviewCreditDoc{{Name: "Daft Punk", MBID: daftPunk.MBID}, {Name: "Pharrell Williams", MBID: pharrell.MBID}}; !reflect.DeepEqual(doc.Pairings[0].Credits, want) {
		t.Fatalf("pairing 0 Credits = %+v, want %+v", doc.Pairings[0].Credits, want)
	}
	if doc.Pairings[1].Credits != nil {
		t.Fatalf("pairing 1 Credits = %+v, want none (the release's credit)", doc.Pairings[1].Credits)
	}

	// What the payload stores reads back the same.
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var back reviewCandidateDoc
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, doc) {
		t.Fatalf("round trip = %+v, want %+v", back, doc)
	}
}

// TestCandidateDocLeavesUnknownFactsOut: a release that did not say whether
// it has a front stores no flag, and a payload written before the facts
// existed reads them as empty.
func TestCandidateDocLeavesUnknownFactsOut(t *testing.T) {
	rel := &match.Release{MBID: "rel-1", Title: "Homework", Artist: "Daft Punk", Tracks: []match.ReleaseTrack{{Title: "Revolution 909", Disc: 1, Position: 3}}}
	m := &match.Match{Release: rel, Pairings: []match.Pairing{{TrackIndex: 0, ReleaseIndex: 0}}}
	raw, err := json.Marshal(candidateDoc(m, match.Unit{Tracks: []match.Track{{PID: "tr-1", Path: "03.flac"}}}, nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"front"`, `"credits"`, `"status"`, `"format"`, `"disambiguation"`,
		`"barcode"`, `"releaseGroupType"`, `"compilation"`, `"trackTotal"`, `"discSubtitle"`, `"isrcs"`} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("stored %s for a release that sent none: %s", key, raw)
		}
	}

	var old reviewCandidateDoc
	if err := json.Unmarshal([]byte(`{"mbid":"rel-1","title":"Homework","artist":"Daft Punk","trackCount":1,"similarityPct":90,"pairings":[{"trackIndex":0,"position":3,"title":"Revolution 909","distance":0}]}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Front != nil || old.Credits != nil || old.Status != "" || old.Format != "" || old.Disambiguation != "" || old.Pairings[0].Credits != nil {
		t.Fatalf("old payload read %+v, want the facts empty", old)
	}
}

// TestAGreatestHitsIsStoredAsItsArtists: MusicBrainz types one artist's
// greatest hits a compilation. It is scored and stored as that artist's
// release, and only one credited to Various Artists as a compilation.
func TestAGreatestHitsIsStoredAsItsArtists(t *testing.T) {
	unit := match.Unit{Tracks: []match.Track{{PID: "tr-1", Path: "01.flac",
		Tags: map[string]string{"TITLE": "Running Up That Hill", "ARTIST": "Kate Bush"}, DurationSec: 298}}}
	hits := &match.Release{
		MBID: "rel-whole-story", Title: "The Whole Story", Artist: "Kate Bush", GroupType: "compilation", Compilation: true,
		Tracks: []match.ReleaseTrack{{Title: "Running Up That Hill", Disc: 1, Position: 3, DurationSec: 298}},
	}
	m := match.Score(unit, hits, match.Weights{})
	doc := candidateDoc(&m, unit, nil)
	if doc.Compilation || doc.ReleaseGroupType != "compilation" {
		t.Fatalf("compilation %v, type %q; want the artist's own release of that type", doc.Compilation, doc.ReleaseGroupType)
	}
	if i := slices.IndexFunc(doc.Components, func(c reviewComponentDoc) bool { return c.Name == "artist" }); i < 0 || doc.Components[i].Distance != 0 {
		t.Fatalf("components = %+v, want the artist compared and agreeing", doc.Components)
	}

	various := *hits
	various.Artist, various.VariousArtists = "Various Artists", true
	m = match.Score(unit, &various, match.Weights{})
	if doc := candidateDoc(&m, unit, nil); !doc.Compilation {
		t.Fatal("a Various Artists release is stored as no compilation")
	}
}
