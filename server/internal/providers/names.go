package providers

import (
	"cmp"
	"strings"

	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
)

// respelled marks the provider of a genre the clean-up has respelled since:
// that provider's still, in a spelling the file does not have.
const respelled = ":respelled"

// Respelled is a provider's id with that mark.
func Respelled(id string) string { return Giver(id) + respelled }

// IsRespelled reports an id with that mark.
func IsRespelled(id string) bool { return strings.HasSuffix(id, respelled) }

// Giver is a provider's id without that mark.
func Giver(id string) string { return strings.TrimSuffix(id, respelled) }

// displayNames are proper nouns, the same in every language.
var displayNames = map[string]string{
	enrich.ProviderMusicBrainz:    "MusicBrainz",
	model.EnrichProviderMBEdition: "MusicBrainz",
	ProviderCoverArtArchive:       "Cover Art Archive",
	enrich.ProviderListenBrainz:   "ListenBrainz",
	enrich.ProviderLRCLIB:         "LRCLIB",
	string(model.SourceYouTube):   "YouTube",
	"acoustid":                    "AcoustID",
	"audnexus":                    "Audnexus",
	"deezer":                      "Deezer",
	"discogs":                     "Discogs",
	"fanarttv":                    "fanart.tv",
	"googlebooks":                 "Google Books",
	"hardcover":                   "Hardcover",
	"itunes":                      "iTunes",
	"openlibrary":                 "Open Library",
}

// DisplayName is a provider id's name as a person reads it; an id it
// does not know answers itself.
func DisplayName(id string) string { return cmp.Or(displayNames[id], id) }
