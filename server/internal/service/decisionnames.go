package service

import (
	"cmp"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/identity"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// decisionNames is what a decision calls one of an entry's files: what it writes
// once the file has landed, and what the import lays the file out by. What it
// leaves empty stays as delivered.
type decisionNames struct {
	title string
	// artists is the track's credit: one is a name as a tag states it, a guest
	// in it included, and several are written as the list they are.
	artists            []string
	album, albumArtist string
	trackNo, discNo    int
	year               int
	compilation        bool
	release            string // the match's
}

// albumNames is what an album of the library is called, which a song that joins
// it is called by too: under the release's own names it would read otherwise than
// the rest, and start an album of its own.
type albumNames struct {
	// Release is the match that led the song there.
	Release     string `json:"release"`
	Title       string `json:"title"`
	Artist      string `json:"artist,omitempty"`
	Year        int    `json:"year,omitempty"`
	Compilation bool   `json:"compilation,omitempty"`
}

// matchNames is what approving cand calls the track of one of its pairings. A
// collaboration the artist field would keep as one artist ("A & B") is the list
// MusicBrainz credits, so each artist keeps its own entity and takes its own id.
// The album artist stays the release's one credit.
func matchNames(cand *reviewCandidateDoc, p reviewPairingDoc) decisionNames {
	n := decisionNames{
		title: p.Title, album: cand.Title, albumArtist: cand.Artist,
		trackNo: p.Position, discNo: p.Disc, year: ownYear(cand),
		compilation: cand.Compilation, release: cand.MBID,
	}
	joined, credits := cand.Artist, cand.Credits
	switch {
	case p.Artist != "":
		joined, credits = p.Artist, p.Credits
	case cand.Compilation:
		// A compilation pairing without its own artist keeps the file's.
		return n
	}
	if n.artists = statedArtists(joined, credits); n.artists == nil {
		n.artists = []string{joined}
	}
	return n
}

// ownYear is the year of a release, 0 where all that is known is its group's.
func ownYear(cand *reviewCandidateDoc) int {
	if cand.GroupYear {
		return 0
	}
	return max(0, cand.Year)
}

// under has the track called as the songs of an album are.
func (n *decisionNames) under(al *albumNames) {
	if al != nil {
		n.album, n.albumArtist, n.year, n.compilation = al.Title, cmp.Or(al.Artist, n.albumArtist), al.Year, al.Compilation
	}
}

// looseNames is what keeping a download with no match calls a track that reads
// in, on album: as name where the decision takes the suggestion, and where it has
// no album, as the single it is.
func looseNames(name *reviewName, in nameInputs, album string) decisionNames {
	var n decisionNames
	reads := reviewName{Artist: in.artist, Title: in.title}
	if name != nil {
		var artist, title bool
		if reads, artist, title = fileUnder(*name, in); artist {
			n.artists = []string{reads.Artist}
		}
		if title {
			n.title = reads.Title
		}
	}
	if album == "" && reads.Title != "" {
		n.album, n.albumArtist = reads.Title+singleAlbumSuffix, reads.Artist
	}
	return n
}

// fields is the names by the field each is written to, and apart, the artists
// where they are written as a list.
func (n decisionNames) fields() (fields map[string]string, artists []string) {
	fields = map[string]string{}
	for field, v := range map[string]string{
		"title": n.title, "album": n.album, "album_artist": n.albumArtist,
		"track_no": zeroableInt(n.trackNo), "disc_no": zeroableInt(n.discNo), "year": zeroableInt(n.year),
	} {
		if v != "" {
			fields[field] = v
		}
	}
	if len(n.artists) == 1 {
		fields["artist"] = n.artists[0]
		return fields, nil
	}
	return fields, n.artists
}

// place is the names as the import lays a file out by them.
func (n decisionNames) place() *waxbin.AcquiredPlace {
	p := &waxbin.AcquiredPlace{
		Title: n.title, Artists: n.artists, Album: n.album, TrackNo: n.trackNo, DiscNo: n.discNo, Year: n.year,
	}
	if n.albumArtist != "" {
		p.AlbumArtists = []string{n.albumArtist}
	}
	if n.compilation {
		p.Compilation = new(true)
	}
	if isUUID(n.release) {
		p.ReleaseID = n.release
	}
	return p
}

// matchPlaces is what approving cand calls the files of an entry, by index, for
// the import to lay them out by: none of them where the album join finds has one of
// the songs, which stay beside it. A file the match leaves out whose own tags name
// that album lies with the others, its names as they are.
func matchPlaces(cand *reviewCandidateDoc, tracks []reviewTrackDoc, join *heldJoin) map[int]decisionNames {
	out := map[int]decisionNames{}
	if join != nil && len(join.already) > 0 {
		return out
	}
	title, by := cand.Title, cand.Artist
	if join != nil && join.names != nil {
		title, by = join.names.Title, join.names.Artist
	}
	for i, doc := range tracks {
		if namesAlbum(doc.Tags, title, by, cand.Compilation) {
			out[i] = decisionNames{release: cand.MBID}
		}
	}
	for _, p := range cand.Pairings {
		n := matchNames(cand, p)
		if join != nil {
			n.under(join.names)
		}
		out[p.TrackIndex] = n
	}
	return out
}

// namesAlbum reports whether a staged file's own tags put it on an album of a
// title by an artist.
func namesAlbum(tags map[string]string, title, artist string, compilation bool) bool {
	performers := stagedArtists(tags)
	if performers == nil {
		performers = identity.SplitPerformerCredit(tags["ARTIST"])
	}
	by := identity.AlbumAnchor(tags["ALBUMARTIST"], nil, compilation, performers)
	return tags["ALBUM"] != "" && identity.TitleKey(tags["ALBUM"]) == identity.TitleKey(title) &&
		identity.NameKey(by) == identity.NameKey(artist)
}

// loosePlaces is what keeping an entry with no match calls its files, by index, for
// the import to lay them out by: a music download's, where it calls them anything. One
// that says no title is called by its file's name once it landed, and stays where
// its tags put it.
func loosePlaces(e *wdb.ReviewEntry, name *reviewName, tracks []reviewTrackDoc) map[int]decisionNames {
	out := map[int]decisionNames{}
	if !acquiredMusic(e) {
		return out
	}
	for i, doc := range tracks {
		if n := looseNames(name, stagedNameInputs(doc), doc.Tags["ALBUM"]); doc.Tags["TITLE"] != "" && (n.title != "" || n.artists != nil || n.album != "") {
			out[i] = n
		}
	}
	return out
}
