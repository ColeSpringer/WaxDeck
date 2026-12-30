package providers

import (
	"cmp"

	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
)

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
