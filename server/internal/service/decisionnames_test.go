package service

import (
	"maps"
	"reflect"
	"testing"
)

// What an approval calls a track, field by field, and the artists it lists.
func TestTheNamesAMatchGivesATrack(t *testing.T) {
	t.Parallel()
	pair := []reviewCreditDoc{{Name: "Nina"}, {Name: "Hal"}}
	opera := reviewCandidateDoc{MBID: approvedRelease, Title: "A Night at the Opera", Artist: "Queen", Year: 1975}
	with := func(change func(*reviewCandidateDoc)) reviewCandidateDoc {
		c := opera
		change(&c)
		return c
	}
	for _, c := range []struct {
		name    string
		cand    reviewCandidateDoc
		p       reviewPairingDoc
		on      *albumNames
		want    tagSet
		artists []string
	}{
		{name: "a release", cand: opera, p: reviewPairingDoc{Title: "Bohemian Rhapsody", Position: 11, Disc: 1},
			want: tagSet{"title": "Bohemian Rhapsody", "artist": "Queen", "album": "A Night at the Opera", "album_artist": "Queen", "track_no": "11", "disc_no": "1", "year": "1975"}},
		{name: "a release with no disc, and no title for the track", cand: opera, p: reviewPairingDoc{Position: 11},
			want: tagSet{"artist": "Queen", "album": "A Night at the Opera", "album_artist": "Queen", "track_no": "11", "year": "1975"}},
		{name: "a release whose group alone has a year", cand: with(func(c *reviewCandidateDoc) { c.GroupYear = true }), p: reviewPairingDoc{Title: "Seaside Rendezvous", Position: 7},
			want: tagSet{"title": "Seaside Rendezvous", "artist": "Queen", "album": "A Night at the Opera", "album_artist": "Queen", "track_no": "7"}},
		{name: "a compilation's track by an artist of its own", cand: with(func(c *reviewCandidateDoc) { c.Title, c.Artist, c.Compilation = "Now 50", "Various Artists", true }),
			p:    reviewPairingDoc{Title: "Song", Position: 2, Artist: "Kylie"},
			want: tagSet{"title": "Song", "artist": "Kylie", "album": "Now 50", "album_artist": "Various Artists", "track_no": "2", "year": "1975"}},
		{name: "a compilation's track by nobody named", cand: with(func(c *reviewCandidateDoc) { c.Title, c.Artist, c.Compilation = "Now 50", "Various Artists", true }),
			p:    reviewPairingDoc{Title: "Song", Position: 2},
			want: tagSet{"title": "Song", "album": "Now 50", "album_artist": "Various Artists", "track_no": "2", "year": "1975"}},
		{name: "a collaboration", cand: with(func(c *reviewCandidateDoc) { c.Artist, c.Credits = "Nina & Hal", pair }), p: reviewPairingDoc{Title: "Duet", Position: 1},
			want:    tagSet{"title": "Duet", "album": "A Night at the Opera", "album_artist": "Nina & Hal", "track_no": "1", "year": "1975"},
			artists: []string{"Nina", "Hal"}},
		{name: "a song of an album the library has", cand: with(func(c *reviewCandidateDoc) { c.Title, c.Year = "A Night at the Opera (Deluxe)", 2011 }), p: reviewPairingDoc{Title: "'39", Position: 5},
			on:   &albumNames{Title: "Night at the Opera", Artist: "QUEEN", Year: 1975},
			want: tagSet{"title": "'39", "artist": "Queen", "album": "Night at the Opera", "album_artist": "QUEEN", "track_no": "5", "year": "1975"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			n := matchNames(&c.cand, c.p)
			n.under(c.on)
			if fields, artists := n.fields(); !maps.Equal(fields, c.want) || !reflect.DeepEqual(artists, c.artists) {
				t.Errorf("names = %v and artists %v, want %v and %v", fields, artists, c.want, c.artists)
			}
		})
	}
}

// What keeping a download with no match calls its track.
func TestTheNamesALooseDownloadGets(t *testing.T) {
	t.Parallel()
	in := nameInputs{artist: "Blue Room Records", credited: []string{"Blue Room Records"}, title: "Nas - How Ya Livin' (Official Video)"}
	named := &reviewName{Artist: "Nas", Title: "How Ya Livin'"}
	for _, c := range []struct {
		name  string
		as    *reviewName
		in    nameInputs
		album string
		want  tagSet
	}{
		{"as delivered", nil, in, "", tagSet{"album": "Nas - How Ya Livin' (Official Video) - Single", "album_artist": "Blue Room Records"}},
		{"under its suggested name", named, in, "", tagSet{"artist": "Nas", "title": "How Ya Livin'", "album": "How Ya Livin' - Single", "album_artist": "Nas"}},
		{"under its suggested name, with an album", named, in, "Nastradamus", tagSet{"artist": "Nas", "title": "How Ya Livin'"}},
		{"reading the name already", named, nameInputs{artist: "Nas", title: "How Ya Livin'"}, "Nastradamus", tagSet{}},
		{"with no title", nil, nameInputs{artist: "Nas"}, "", tagSet{}},
		{"with no artist", nil, nameInputs{title: "How Ya Livin'"}, "", tagSet{"album": "How Ya Livin' - Single"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if fields, artists := looseNames(c.as, c.in, c.album).fields(); !maps.Equal(fields, c.want) || artists != nil {
				t.Errorf("names = %v and artists %v, want %v", fields, artists, c.want)
			}
		})
	}
}
