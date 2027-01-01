package subsonic

import "testing"

// A real client (Feishin's tracks index) dereferences contentType on
// every row without checking, so the fallback is part of the contract:
// every container value - composite label, unknown, or absent - yields
// a mime, and the suffix is an extension, never a probe label. The
// cases are the labels the scan actually stores: WaxLabel's names
// lowercased ("aac (adts)", "aifc", "matroska", "webm"), plus WaxBin's
// extension fallbacks for the vendored exotics ("asf", "ape",
// "wavpack").
func TestFormatFacts(t *testing.T) {
	cases := []struct{ container, suffix, mime string }{
		{"flac", "flac", "audio/flac"},
		{"mp3", "mp3", "audio/mpeg"},
		{"ogg", "ogg", "audio/ogg"},
		{"wav", "wav", "audio/wav"},
		{"mp4", "mp4", "audio/mp4"},
		{"aac (adts)", "aac", "audio/aac"},
		{"aiff", "aiff", "audio/aiff"},
		{"aifc", "aifc", "audio/aiff"},
		{"matroska", "mka", "audio/x-matroska"},
		{"webm", "webm", "audio/webm"},
		{"asf", "wma", "audio/x-ms-wma"},
		{"ape", "ape", "audio/x-ape"},
		{"wavpack", "wv", "audio/x-wavpack"},
		{"MP3", "mp3", "audio/mpeg"},
		{"mysteryformat", "mysteryformat", "application/octet-stream"},
		{"", "", "application/octet-stream"},
	}
	for _, tc := range cases {
		suffix, mime := formatFacts(tc.container)
		if suffix != tc.suffix || mime != tc.mime {
			t.Errorf("formatFacts(%q) = %q, %q; want %q, %q",
				tc.container, suffix, mime, tc.suffix, tc.mime)
		}
	}
}

// A song says what the catalog holds of it, and nothing where it says
// neither. An album is explicit where a song is, else clean where one is.
func TestExplicitStatusOfSongsAndAlbums(t *testing.T) {
	for _, says := range []string{"explicit", "clean"} {
		if got := songChild(track{PID: "tr-1", Advisory: says}, nil); got.ExplicitStatus != says {
			t.Errorf("%s track advisory = %q", says, got.ExplicitStatus)
		}
	}
	if got := songChild(track{PID: "tr-2"}, nil); got.ExplicitStatus != "" {
		t.Errorf("unasserted track advisory = %q, want empty", got.ExplicitStatus)
	}
	flagged := &album{id: "al-1", advisory: "explicit"}
	if got := flagged.id3(); got.ExplicitStatus != "explicit" {
		t.Errorf("flagged album id3 advisory = %q, want explicit", got.ExplicitStatus)
	}
	if got := albumDirChild(flagged); got.ExplicitStatus != "explicit" {
		t.Errorf("flagged album dir advisory = %q, want explicit", got.ExplicitStatus)
	}
	plain := &album{id: "al-2"}
	if got := plain.id3(); got.ExplicitStatus != "" {
		t.Errorf("plain album id3 advisory = %q, want empty", got.ExplicitStatus)
	}
	if got := albumDirChild(plain); got.ExplicitStatus != "" {
		t.Errorf("plain album dir advisory = %q, want empty", got.ExplicitStatus)
	}
	idx := buildIndex([]track{
		{PID: "tr-3", AlbumArtist: "X", Album: "A", Advisory: "clean"},
		{PID: "tr-4", AlbumArtist: "X", Album: "A", Advisory: "explicit"},
		{PID: "tr-5", AlbumArtist: "X", Album: "A", Advisory: "clean"},
		{PID: "tr-6", AlbumArtist: "X", Album: "B"},
		{PID: "tr-7", AlbumArtist: "X", Album: "B", Advisory: "clean"},
		{PID: "tr-8", AlbumArtist: "X", Album: "B"},
	}, nil)
	for pid, want := range map[string]string{"tr-3": "explicit", "tr-6": "clean"} {
		if al := idx.albumForTrack(track{PID: pid}); al == nil || al.advisory != want {
			t.Errorf("the album of %s = %+v, want %s", pid, al, want)
		}
	}
}
