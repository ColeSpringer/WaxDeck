package service

import (
	"strings"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/read"
)

// API-surface PID prefixes. WaxBin PIDs are bare ULIDs; the type prefix
// exists only at the API boundary, where it makes identifiers
// self-describing and lets the server reject a PID used against the
// wrong entity.
const (
	PrefixTrack        = "tr"
	PrefixAlbum        = "al"
	PrefixArtist       = "ar"
	PrefixReleaseGroup = "rg"
	PrefixPodcast      = "pc"
	PrefixEpisode      = "ep"
	PrefixBook         = "bk"
	PrefixSeries       = "sr"
	PrefixJob          = "jb"
	PrefixLibrary      = "lb"
	PrefixAppPassword  = "ap"
	PrefixPlaylist     = "pl"
	PrefixRadioStation = "rs"
	PrefixNotifyTarget = "nt"
	PrefixInvite       = "iv"
	PrefixJoinRequest  = "jr"
	PrefixBackup       = "bu"
	PrefixTrash        = "th"
	PrefixShare        = "sh"
	PrefixBookmark     = "bm"
	// PrefixRadioSaved names a song kept off the air. Its own prefix
	// because it is deliberately not an item: nothing behind one is in
	// the library, and nothing behind one plays.
	PrefixRadioSaved = "rw"
	// PrefixNotification names an inbox row: a thing that happened to
	// one account, not a thing in the library.
	PrefixNotification = "nf"
	// PrefixMigrationExport names an uploaded account data export
	// waiting for the import that reads it. Never in the library: it is
	// a file this server parses and then deletes.
	PrefixMigrationExport = "mx"
	// PrefixFile names a file behind an item: its primary, a part or a
	// copy.
	PrefixFile = "fl"
)

// FileAPIPID renders a bare file pid with the file prefix; an absent
// one stays empty.
func FileAPIPID(pid string) string {
	return entityAPIPID(PrefixFile, model.PID(pid))
}

// ParseFilePID reads a file pid the API was given back to the catalog's
// bare form; ok is false for anything that is not one.
func ParseFilePID(s string) (string, bool) {
	prefix, pid, ok := parseAPIPID(s)
	if !ok || prefix != PrefixFile {
		return "", false
	}
	return string(pid), true
}

// prefixForKind maps an item kind to its API prefix.
func prefixForKind(k model.Kind) string {
	switch k {
	case model.KindBook:
		return PrefixBook
	case model.KindEpisode:
		return PrefixEpisode
	default:
		return PrefixTrack
	}
}

// mediaTypeForKind maps an item kind to the API media type.
func mediaTypeForKind(k model.Kind) string {
	switch k {
	case model.KindBook:
		return "audiobook"
	case model.KindEpisode:
		return "podcast"
	default:
		return "music"
	}
}

// kindForMediaType maps an API media type to the item kind it selects.
func kindForMediaType(mt string) (model.Kind, bool) {
	switch mt {
	case "music":
		return model.KindTrack, true
	case "podcast":
		return model.KindEpisode, true
	case "audiobook":
		return model.KindBook, true
	default:
		return "", false
	}
}

// apiPID renders a bare catalog PID with its API prefix.
func apiPID(prefix string, pid model.PID) string {
	return prefix + "-" + string(pid)
}

// entityAPIPID renders an optional entity handle, which is legitimately
// absent (a loose track has no album, a facet bucket has no entity
// behind it). Prefixing an empty PID would mint "al-", which parseAPIPID
// then rejects as malformed; an absent handle stays the empty string.
func entityAPIPID(prefix string, pid model.PID) string {
	if pid == "" {
		return ""
	}
	return apiPID(prefix, pid)
}

// itemAPIPID renders an item's PID with the prefix its kind implies.
func itemAPIPID(it *model.ItemView) string {
	return apiPID(prefixForKind(it.Kind), it.PID)
}

// parseAPIPID splits an API PID into prefix and bare catalog PID. The
// ULID itself is validated; unknown prefixes are the caller's to judge.
func parseAPIPID(s string) (prefix string, pid model.PID, ok bool) {
	prefix, rest, found := strings.Cut(s, "-")
	if !found || len(prefix) != 2 {
		return "", "", false
	}
	// Crockford's alphabet reads either case; the stored spelling is upper.
	pid = model.PID(strings.ToUpper(rest))
	if !pid.Valid() {
		return "", "", false
	}
	return prefix, pid, true
}

// entityKindForPrefix maps an API entity prefix to the catalog entity
// kind it addresses. Item prefixes have no entity kind and report false.
//
// Wider than what an entity *edit* or a play-state accepts, which is
// artists and albums only: this answers what can be read, and a release
// group can be read (a pinned card resolves through it). The narrower
// surfaces gate on mergeEntityForPrefix before they ever reach this.
func entityKindForPrefix(prefix string) (read.EntityKind, bool) {
	switch prefix {
	case PrefixArtist:
		return read.EntityArtist, true
	case PrefixAlbum:
		return read.EntityAlbum, true
	case PrefixReleaseGroup:
		return read.EntityReleaseGroup, true
	default:
		return "", false
	}
}

// itemPrefix reports whether prefix names a playable item type.
func itemPrefix(prefix string) bool {
	return prefix == PrefixTrack || prefix == PrefixEpisode || prefix == PrefixBook
}

// prefixFitsKind reports whether an item pid's prefix reaches an item of
// kind: its own prefix always, and a track's or a book's the other's,
// since a kind change keeps the pid and only the prefix follows it.
func prefixFitsKind(prefix string, kind model.Kind) bool {
	own := prefixForKind(kind)
	return prefix == own || (bookOrTrackPrefix(prefix) && bookOrTrackPrefix(own))
}

// bookOrTrackPrefix reports a prefix a book route takes: a book's own,
// or a track's, which the item may have carried before it became one.
func bookOrTrackPrefix(prefix string) bool {
	return prefix == PrefixBook || prefix == PrefixTrack
}
