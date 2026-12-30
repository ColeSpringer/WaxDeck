package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxlabel"
)

// The matching stack's half of sourceserv: downloads shaped as real
// music videos arrive, a stub MusicBrainz names the releases they are on,
// and a stub Cover Art Archive serves those releases' fronts and counts
// every request it is sent. Everything answers from the fixed table below.

// stubArtist is the one performer the table knows.
var stubArtist = mbArtistRef{ID: "0b1d5d4e-6a8f-4c3e-9f21-6d0e7a5b3c11", Name: "Mono Tides", SortName: "Mono Tides"}

// stubLabel issues every release in the table, and stubCoLabel the remixes
// with it.
var (
	stubLabel   = mbLabelRef{ID: "3f9c1a7e-2d4b-4e8f-b6a1-9c5e2d7f0a33", Name: "Tidal Works"}
	stubCoLabel = mbLabelRef{ID: "6d1e8b3c-9a4f-4c7d-8e25-1f7b3a9c5d44", Name: "Breakwater Recordings"}
)

type stubTrack struct {
	recording, title string
	lengthMS         int
	isrc             string
}

type stubGroup struct {
	id, primaryType, firstDate string
	// genre is the one genre the group has a vote for, "" for none.
	genre string
	// front says the archive holds a front for the group, drawn from
	// cover (a fixtures.RasterCover seed).
	front bool
	cover int
}

type stubRelease struct {
	id, title, date, country, status, format, catalogNumber, barcode string
	// coLabelNumber is the release's catalog number at stubCoLabel, "" where
	// it did not issue it, and discTitle its one disc's title.
	coLabelNumber, discTitle string
	group                    stubGroup
	// front is the release's `cover-art-archive.front` and whether the
	// archive serves its front, drawn from cover.
	front  bool
	cover  int
	tracks []stubTrack
	// producer and composer are who produced the release and wrote its
	// tracks, "" for nobody MusicBrainz names.
	producer, composer string
}

// The recordings the downloads are of.
const (
	longDiveRecording = "8e2f6a1c-4d9b-4b3e-a7c5-9d1e3f6b2a97"
	undertowRecording = "1c5a9e3f-6b2d-4f8a-b4e1-7a3c5d9f2e08"
	longDiveISRC      = "GBTDW1900141"
)

// stubReleases is the table. A group's front is the archive's pick among
// its releases' fronts, which is the release's own where the release has
// one. "Undertow" has none, so the worker goes to its group, whose front
// is another edition's. "Harbour Lights" is in it twice, as two pressings
// that differ in what an edition differs in and in nothing a file says.
// "Night Ferry" is the one with a genre and people behind it, and its group's
// front is another edition's.
var stubReleases = []stubRelease{
	{
		id: "7d4c2a90-3b1e-4f6a-8c2d-5e9b1a0f4d21", title: "Long Dive", date: "2019-03-08",
		country: "GB", status: "Official", format: "CD", catalogNumber: "TW014", barcode: "5056321640147",
		group:  stubGroup{id: "2a6f9c13-8e4d-4b7a-a5f0-3c1d7e9b6a42", primaryType: "Single", firstDate: "2019-03-08", front: true, cover: 1},
		front:  true,
		cover:  1,
		tracks: []stubTrack{{longDiveRecording, "Long Dive", 4000, longDiveISRC}},
	},
	{
		id: "c3e8b5f1-9a2d-4e6c-b7f4-1d0a6c8e2b53", title: "Long Dive (Remixes)", date: "2020-06-12",
		country: "US", status: "Official", format: "Digital Media", catalogNumber: "TW019D", barcode: "859723640198",
		coLabelNumber: "BWR 007", discTitle: "Remixes",
		group: stubGroup{id: "9f1b4e7a-2c5d-4a8e-8b3f-6e2c9d1a7f64", primaryType: "EP", firstDate: "2020-06-12", front: true, cover: 2},
		front: true,
		cover: 2,
		tracks: []stubTrack{
			{longDiveRecording, "Long Dive", 4000, longDiveISRC},
			{"5b8d2f4a-1e7c-4a9b-8d3e-2c6f9a1b4e75", "Long Dive (Low Tide Remix)", 6200, "GBTDW2000191"},
			{"a7c3e9b1-4f2d-4b6a-9e8c-5d1a3f7b2c86", "Long Dive (Breakwater Dub)", 7100, "GBTDW2000192"},
			{"d2f6b8a4-9c1e-4d3b-a5f7-8e2c4a6d1b97", "Long Dive (Instrumental)", 4000, ""},
		},
	},
	{
		id: "e5a2d8c4-7f1b-4c9e-a3d6-8b4f2e1c9a75", title: "Undertow", date: "2021-09-17",
		country: "XW", status: "Official", format: "Digital Media", catalogNumber: "TW023D",
		group:  stubGroup{id: "4b7e1c9d-5a3f-4e2b-9c8d-2f6a4e7b1d86", primaryType: "Single", firstDate: "2021-09-17", front: true, cover: 3},
		front:  false,
		tracks: []stubTrack{{undertowRecording, "Undertow", 5000, "GBTDW2100231"}},
	},
	{
		id: "1f6c8e2a-5d3b-4a7e-9c41-b8d2f0a6e351", title: "Harbour Lights", date: "2022-04-01",
		country: "GB", status: "Official", format: "CD", catalogNumber: "TW031", barcode: "5056321640314",
		group:  harbourLights,
		front:  true,
		cover:  6,
		tracks: harbourTracks,
	},
	{
		id: "b4a9d7e3-2c6f-4e1b-8a5d-7f3c1e9b0d62", title: "Harbour Lights", date: "2022-04-01",
		country: "US", status: "Official", format: "CD", catalogNumber: "TW031US", barcode: "859723640310",
		group:  harbourLights,
		front:  true,
		cover:  7,
		tracks: harbourTracks,
	},
	{
		id: "a8d3f6b1-4e9c-4b2d-9f7a-6c1e5b0d3a84", title: "Night Ferry", date: "2023-02-10",
		country: "GB", status: "Official", format: "Digital Media", catalogNumber: "TW036D", barcode: "5056321640369",
		group:    stubGroup{id: "c7e1b9d4-3f5a-4c8e-8d2b-0a6f4e9c1b37", primaryType: "Single", firstDate: "2023-02-10", genre: "dream pop", front: true, cover: 12},
		front:    true,
		cover:    10,
		tracks:   []stubTrack{{"f1a6c3e8-7b2d-4d9f-b5e0-3c8a1f7d6e42", "Night Ferry", 4000, "GBTDW2300361"}},
		producer: "Ines Vale", composer: "Tomas Reyes",
	},
}

// The album two of the downloads are songs of, each from a channel of its
// own.
var (
	harbourLights = stubGroup{id: "6e3b9f1d-8a2c-4d5e-b7f0-4c1a8d6e2b93", primaryType: "Album", firstDate: "2022-04-01", front: true, cover: 6}
	harbourTracks = []stubTrack{
		{"3a7d1f9c-6e4b-4c2a-8f5d-9b0e2c7a1d46", "Signal Fire", 4000, "GBTDW2200311"},
		{"c9e2b6d8-1a5f-4b3c-a7d4-0f8e6b3c2a59", "Slack Water", 5000, "GBTDW2200312"},
		{"74f0c3a5-9d8e-4e6b-b1c2-5a7f3d9e8b10", "Harbour Lights", 6000, "GBTDW2200313"},
	}
)

// matchDownload is one download the matching stack's specs acquire: its
// audio is tagged as the video a real download is, the uploader as the
// artist and "Artist - Song" as the title, with the thumbnail embedded.
type matchDownload struct {
	id, title, uploader string
	duration            time.Duration
	thumbnail           int // a fixtures.RasterCover seed
}

// matchTakes is how many takes of each matching download the stub serves,
// tagged alike, each with audio of its own. The catalog brings a deleted
// item back for the same audio, with what an earlier attempt left on it, so
// a spec retried on the same stack downloads a take its first attempt never
// did and meets a new item.
const matchTakes = 2

// takeID is the download id of take n, counted from 1: the first is the
// download's own id.
func (d matchDownload) takeID(n int) string {
	if n == 1 {
		return d.id
	}
	return fmt.Sprintf("%s-take-%d", d.id, n)
}

var matchDownloads = []matchDownload{
	{id: "vid-match-1", title: "Mono Tides - Long Dive", uploader: "TidesVEVO", duration: 4 * time.Second, thumbnail: 4},
	{id: "vid-match-2", title: "Mono Tides - Undertow (Slowed)", uploader: "Reverb Rooms", duration: 5 * time.Second, thumbnail: 5},
	{id: "vid-match-3", title: "Mono Tides - Signal Fire", uploader: "TidesVEVO", duration: 4 * time.Second, thumbnail: 8},
	{id: "vid-match-4", title: "Mono Tides - Slack Water", uploader: "Tidal Works Records", duration: 5 * time.Second, thumbnail: 9},
	{id: "vid-match-5", title: "Mono Tides - Night Ferry", uploader: "TidesVEVO", duration: 4 * time.Second, thumbnail: 11},
}

// generateMatching synthesizes every take of the matching downloads, each
// with its thumbnail as the embedded front. A take's audio is its own
// because the spec's name seeds the tone.
func generateMatching(dir string) error {
	for _, d := range matchDownloads {
		thumb, err := fixtures.RasterCover(d.thumbnail)
		if err != nil {
			return err
		}
		for n := 1; n <= matchTakes; n++ {
			id := d.takeID(n)
			paths, err := fixtures.Generate(dir, fixtures.Spec{
				Name:     "stub-" + id,
				Codec:    fixtures.CodecMP3,
				Duration: d.duration,
				Tags:     map[string]string{"TITLE": d.title, "ARTIST": d.uploader},
			})
			if err != nil {
				return err
			}
			if err := embedFront(paths[0], thumb); err != nil {
				return fmt.Errorf("%s: embedding the thumbnail: %w", id, err)
			}
			if err := os.Rename(paths[0], filepath.Join(dir, id+".mp3")); err != nil {
				return err
			}
		}
	}
	return nil
}

func embedFront(path string, png []byte) error {
	ctx := context.Background()
	doc, err := waxlabel.ParseFile(ctx, path)
	if err != nil {
		return err
	}
	ed := doc.Edit()
	ed.AddPicture(waxlabel.Picture{Type: waxlabel.PicFrontCover, MIME: "image/png", Data: png})
	plan, err := ed.Prepare()
	if err != nil {
		return err
	}
	_, _, err = plan.Execute(ctx, waxlabel.SaveBack())
	return err
}

// The MusicBrainz web service's JSON, as much of it as the table fills.

type mbArtistRef struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	SortName string `json:"sort-name"`
}

type mbCredit struct {
	Name       string      `json:"name"`
	JoinPhrase string      `json:"joinphrase"`
	Artist     mbArtistRef `json:"artist"`
}

type mbLabelRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type mbLabelInfo struct {
	CatalogNumber string     `json:"catalog-number"`
	Label         mbLabelRef `json:"label"`
}

type mbGroup struct {
	ID               string   `json:"id"`
	Title            string   `json:"title"`
	PrimaryType      string   `json:"primary-type"`
	SecondaryTypes   []string `json:"secondary-types"`
	FirstReleaseDate string   `json:"first-release-date"`
	// Genres is there only where a lookup asked for genres.
	Genres []mbGenre `json:"genres,omitempty"`
}

type mbGenre struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// mbRelation ties a recording to an artist or a work, and a work to an
// artist.
type mbRelation struct {
	Type       string       `json:"type"`
	TargetType string       `json:"target-type"`
	Attributes []string     `json:"attributes"`
	Artist     *mbArtistRef `json:"artist,omitempty"`
	Work       *mbWork      `json:"work,omitempty"`
}

type mbWork struct {
	ID        string       `json:"id"`
	Title     string       `json:"title"`
	Relations []mbRelation `json:"relations"`
}

type mbRecording struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Length int    `json:"length"`
	// ISRCs is an empty list where the recording has none.
	ISRCs []string `json:"isrcs"`
	// Relations is there only where a lookup asked for relationships.
	Relations []mbRelation `json:"relations,omitempty"`
}

type mbTrack struct {
	ID        string      `json:"id"`
	Position  int         `json:"position"`
	Number    string      `json:"number"`
	Title     string      `json:"title"`
	Length    int         `json:"length"`
	Recording mbRecording `json:"recording"`
}

type mbMedium struct {
	Position   int       `json:"position"`
	Title      string    `json:"title"`
	Format     string    `json:"format"`
	TrackCount int       `json:"track-count"`
	Tracks     []mbTrack `json:"tracks"`
}

type mbCoverArt struct {
	Artwork  bool `json:"artwork"`
	Count    int  `json:"count"`
	Front    bool `json:"front"`
	Back     bool `json:"back"`
	Darkened bool `json:"darkened"`
}

// mbRelease is a release as a lookup answers it with every inc the
// client asks for.
type mbRelease struct {
	ID             string        `json:"id"`
	Title          string        `json:"title"`
	Status         string        `json:"status"`
	Date           string        `json:"date"`
	Country        string        `json:"country"`
	Barcode        string        `json:"barcode"`
	Disambiguation string        `json:"disambiguation"`
	ArtistCredit   []mbCredit    `json:"artist-credit"`
	ReleaseGroup   mbGroup       `json:"release-group"`
	LabelInfo      []mbLabelInfo `json:"label-info"`
	Media          []mbMedium    `json:"media"`
	CoverArt       mbCoverArt    `json:"cover-art-archive"`
}

func credit() []mbCredit { return []mbCredit{{Name: stubArtist.Name, Artist: stubArtist}} }

func (r stubRelease) groupJSON() mbGroup {
	return mbGroup{ID: r.group.id, Title: r.title, PrimaryType: r.group.primaryType, SecondaryTypes: []string{}, FirstReleaseDate: r.group.firstDate}
}

func (r stubRelease) lookup() mbRelease {
	medium := mbMedium{Position: 1, Title: r.discTitle, Format: r.format, TrackCount: len(r.tracks)}
	for i, t := range r.tracks {
		isrcs := []string{}
		if t.isrc != "" {
			isrcs = append(isrcs, t.isrc)
		}
		medium.Tracks = append(medium.Tracks, mbTrack{
			// A track id of its own, derived so the table stays one list.
			ID: t.recording[:24] + r.id[24:], Position: i + 1, Number: fmt.Sprint(i + 1),
			Title: t.title, Length: t.lengthMS,
			Recording: mbRecording{ID: t.recording, Title: t.title, Length: t.lengthMS, ISRCs: isrcs},
		})
	}
	art := mbCoverArt{Front: r.front}
	if r.front {
		art.Artwork, art.Count = true, 1
	}
	labels := []mbLabelInfo{{CatalogNumber: r.catalogNumber, Label: stubLabel}}
	if r.coLabelNumber != "" {
		labels = append(labels, mbLabelInfo{CatalogNumber: r.coLabelNumber, Label: stubCoLabel})
	}
	return mbRelease{
		ID: r.id, Title: r.title, Status: r.status, Date: r.date, Country: r.country, Barcode: r.barcode,
		ArtistCredit: credit(),
		ReleaseGroup: r.groupJSON(),
		LabelInfo:    labels,
		Media:        []mbMedium{medium},
		CoverArt:     art,
	}
}

// credited is lookup with the genres and the relationships a lookup asks for
// by its inc.
func (r stubRelease) credited() mbRelease {
	out := r.lookup()
	if r.group.genre != "" {
		out.ReleaseGroup.Genres = []mbGenre{{Name: r.group.genre, Count: 3}}
	}
	person := func(name string) *mbArtistRef {
		return &mbArtistRef{ID: fmt.Sprintf("5c2e7a91-0000-4000-8000-%012x", len(name)), Name: name, SortName: name}
	}
	for i := range out.Media[0].Tracks {
		rec := &out.Media[0].Tracks[i].Recording
		if r.producer != "" {
			rec.Relations = append(rec.Relations, mbRelation{Type: "producer", TargetType: "artist", Attributes: []string{}, Artist: person(r.producer)})
		}
		if r.composer != "" {
			rec.Relations = append(rec.Relations, mbRelation{Type: "performance", TargetType: "work", Attributes: []string{}, Work: &mbWork{
				ID: "9d4b1c7e" + rec.ID[8:], Title: rec.Title,
				Relations: []mbRelation{{Type: "composer", TargetType: "artist", Attributes: []string{}, Artist: person(r.composer)}},
			}})
		}
	}
	return out
}

// phrases reads a Lucene query's quoted phrases by field, unescaped and
// case folded: `recording:"Long Dive" AND artist:"Mono Tides"`.
var phraseRE = regexp.MustCompile(`([a-z]+):"((?:[^"\\]|\\.)*)"`)

func phrases(query string) map[string][]string {
	out := map[string][]string{}
	for _, m := range phraseRE.FindAllStringSubmatch(query, -1) {
		v := strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(m[2])
		out[m[1]] = append(out[m[1]], strings.ToLower(v))
	}
	return out
}

// matches reports whether a title and the table's one artist answer a
// query's phrases for field: the title is one of them, and the artist is
// the one asked for where one is.
func matches(asked map[string][]string, field, title string) bool {
	if !slices.Contains(asked[field], strings.ToLower(title)) {
		return false
	}
	artists := asked["artist"]
	return len(artists) == 0 || slices.Contains(artists, strings.ToLower(stubArtist.Name))
}

// serveMusicBrainz answers the MusicBrainz web service under /ws/2: a
// recording search and a release search by the quoted phrases the client
// sends, and a release lookup by id. A search nothing in the table
// matches answers MusicBrainz's empty result, an unknown release its 404.
func serveMusicBrainz(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/ws/2/")
	query := r.URL.Query().Get("query")
	switch {
	case rest == "recording":
		writeJSON(w, recordingSearch(phrases(query)))
	case rest == "release":
		writeJSON(w, releaseSearch(phrases(query)))
	case strings.HasPrefix(rest, "release/"):
		id := strings.TrimPrefix(rest, "release/")
		i := slices.IndexFunc(stubReleases, func(rel stubRelease) bool { return rel.id == id })
		if i < 0 {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"Not Found","help":"For usage, please see: https://musicbrainz.org/development/mmd"}` + "\n"))
			return
		}
		if strings.Contains(r.URL.Query().Get("inc"), "genres") {
			writeJSON(w, stubReleases[i].credited())
			return
		}
		writeJSON(w, stubReleases[i].lookup())
	default:
		http.NotFound(w, r)
	}
}

func searchCreated() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

// recordingSearch lists each recording titled as asked, with the
// releases it is on, as the search index embeds them.
func recordingSearch(asked map[string][]string) map[string]any {
	type listedRelease struct {
		ID           string  `json:"id"`
		Title        string  `json:"title"`
		Status       string  `json:"status"`
		Date         string  `json:"date"`
		Country      string  `json:"country"`
		ReleaseGroup mbGroup `json:"release-group"`
	}
	type hit struct {
		ID           string          `json:"id"`
		Score        int             `json:"score"`
		Title        string          `json:"title"`
		Length       int             `json:"length"`
		ArtistCredit []mbCredit      `json:"artist-credit"`
		Releases     []listedRelease `json:"releases"`
	}
	hits := []hit{}
	for _, rel := range stubReleases {
		for _, t := range rel.tracks {
			if !matches(asked, "recording", t.title) {
				continue
			}
			i := slices.IndexFunc(hits, func(h hit) bool { return h.ID == t.recording })
			if i < 0 {
				hits = append(hits, hit{ID: t.recording, Score: 100, Title: t.title, Length: t.lengthMS, ArtistCredit: credit()})
				i = len(hits) - 1
			}
			hits[i].Releases = append(hits[i].Releases, listedRelease{
				ID: rel.id, Title: rel.title, Status: rel.status, Date: rel.date, Country: rel.country,
				ReleaseGroup: rel.groupJSON(),
			})
		}
	}
	return map[string]any{"created": searchCreated(), "count": len(hits), "offset": 0, "recordings": hits}
}

// releaseSearch lists each release titled as asked.
func releaseSearch(asked map[string][]string) map[string]any {
	type hit struct {
		ID           string     `json:"id"`
		Score        int        `json:"score"`
		Title        string     `json:"title"`
		Status       string     `json:"status"`
		ArtistCredit []mbCredit `json:"artist-credit"`
		ReleaseGroup mbGroup    `json:"release-group"`
	}
	hits := []hit{}
	for _, rel := range stubReleases {
		if matches(asked, "release", rel.title) {
			hits = append(hits, hit{ID: rel.id, Score: 100, Title: rel.title, Status: rel.status, ArtistCredit: credit(), ReleaseGroup: rel.groupJSON()})
		}
	}
	return map[string]any{"created": searchCreated(), "count": len(hits), "offset": 0, "releases": hits}
}

// archive is the stub Cover Art Archive under /coverart: the table's
// release and group fronts at the 500 and 1200 px renditions the client asks
// for, 404 for anything else, and a count of every request by path.
type archive struct {
	fronts map[string][]byte // by path under /coverart

	mu   sync.Mutex
	hits map[string]int
	// manner is how it answers for an id that a spec made unwell: "fail" is
	// a server error at once, "hang" no answer till the client gives up.
	manner map[string]string
}

func newArchive() (*archive, error) {
	a := &archive{fronts: map[string][]byte{}, hits: map[string]int{}, manner: map[string]string{}}
	add := func(path string, seed int) error {
		for _, size := range []int{500, 1200} {
			png, err := fixtures.RasterCoverAt(seed, size)
			if err != nil {
				return err
			}
			a.fronts[fmt.Sprintf("%s/front-%d", path, size)] = png
		}
		return nil
	}
	for _, rel := range stubReleases {
		if rel.front {
			if err := add("/coverart/release/"+rel.id, rel.cover); err != nil {
				return nil, err
			}
		}
		if rel.group.front {
			if err := add("/coverart/release-group/"+rel.group.id, rel.group.cover); err != nil {
				return nil, err
			}
		}
	}
	return a, nil
}

// hitsPath answers the counts, which a spec reads to see what the server
// asked the archive for. It is not counted itself.
const hitsPath = "/coverart/hits"

// mannerPath and a release's or a group's id sets how the archive answers
// for it (?as=fail, ?as=hang), until ?as=well.
const mannerPath = "/coverart/manner/"

func (a *archive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == hitsPath {
		a.mu.Lock()
		counts := make(map[string]int, len(a.hits))
		for k, v := range a.hits {
			counts[k] = v
		}
		a.mu.Unlock()
		writeJSON(w, counts)
		return
	}
	if id, ok := strings.CutPrefix(r.URL.Path, mannerPath); ok {
		a.mu.Lock()
		a.manner[id] = r.URL.Query().Get("as")
		a.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	id := strings.Split(strings.TrimPrefix(r.URL.Path, "/coverart/"), "/")
	a.mu.Lock()
	a.hits[r.URL.Path]++
	manner := ""
	if len(id) > 1 {
		manner = a.manner[id[1]]
	}
	a.mu.Unlock()
	switch manner {
	case "fail":
		http.Error(w, "the archive is unwell", http.StatusInternalServerError)
		return
	case "hang":
		<-r.Context().Done()
		return
	}
	png, ok := a.fronts[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	if _, err := w.Write(png); err != nil {
		log.Printf("sourceserv: writing a cover: %v", err)
	}
}
