package match

import "slices"

// HeldReleases is what the library holds that a unit's files can join, by
// MusicBrainz ids.
type HeldReleases interface {
	// Holds reports whether an album is recorded as the release.
	Holds(releaseMBID string) bool
	// OfGroup is the releases the albums of a release group are recorded as.
	OfGroup(groupMBID string) []string
}

// maxHeldOffers is how many held releases a unit keeps beside the candidates
// the cut leaves it, found past the cut or fetched.
const maxHeldOffers = 2

// Contender is one scored candidate as PreferHeld weighs it.
type Contender struct {
	MBID string
	// Distance is the candidate's apart from the tracks the files lack
	// (WithoutMissing).
	Distance float64
	// Recordings is the recording each file pairs to, by the file's index.
	Recordings map[int]string
	// Joins says the library has an album of this very release that counts for
	// the files.
	Joins bool
	// Whole says the files are the release track for track, none missing and
	// none over.
	Whole bool
}

// PairedTrack is the release track a candidate pairs a lone file to.
type PairedTrack struct {
	Recording string
	Title     string
}

// OffersSong reports whether the track a held release pairs a lone file to
// (offer) is the song, going by the candidates gathered, closest first: the
// closest one's track names it, and so does every other of that recording or
// title. An album without the song pairs the file to whatever it reads most
// like, and offered as held it would be approved in that one's place.
func OffersSong(gathered []PairedTrack, offer PairedTrack) bool {
	if len(gathered) == 0 {
		return false
	}
	return slices.ContainsFunc(gathered, func(g PairedTrack) bool {
		return sameSong(gathered[0], g) && sameSong(g, offer)
	})
}

// sameSong reports whether two tracks are one recording or share a title.
func sameSong(a, b PairedTrack) bool {
	return a.Recording != "" && a.Recording == b.Recording || a.Title != "" && titleDist(a.Title, b.Title) == 0
}

// WithoutMissing is the distance components add up to apart from what the
// release tracks no file matched cost: an album the library has in part is no
// worse a match for the song that completes it.
func WithoutMissing(components []Component) float64 {
	var num, den float64
	for _, c := range components {
		if c.Name != "missing" {
			num += c.Distance * c.Weight
			den += c.Weight
		}
	}
	if den == 0 {
		return 0
	}
	return num / den
}

// PreferHeld is the index of the candidate to take first of ranked, the
// closest one the files can join an album of where that is as good a match as
// the top: near tied with the best, pairing each file to the recording the top
// does. Never where the files are tagged with another release that fits them as
// well (tagged), nor where several are the top whole: they complete no other. It
// is the top, 0, otherwise.
func PreferHeld(ranked []Contender, tagged string) int {
	if len(ranked) == 0 || ranked[0].Joins || ranked[0].Whole && len(ranked[0].Recordings) > 1 {
		return 0
	}
	best := ranked[0].Distance
	for _, c := range ranked {
		best = min(best, c.Distance)
	}
	if !slices.ContainsFunc(ranked, func(c Contender) bool { return c.MBID == tagged && c.Distance <= best+nearTieEpsilon }) {
		tagged = ""
	}
	pick := 0
	for i, c := range ranked {
		if !c.Joins || c.Distance > best+nearTieEpsilon || tagged != "" && tagged != c.MBID || !sameRecordings(ranked[0], c) {
			continue
		}
		if pick == 0 || c.Distance < ranked[pick].Distance {
			pick = i
		}
	}
	return pick
}

// sameRecordings reports whether other pairs every file top does, each to the
// same recording.
func sameRecordings(top, other Contender) bool {
	for file, recording := range top.Recordings {
		if recording == "" || other.Recordings[file] != recording {
			return false
		}
	}
	return len(top.Recordings) > 0
}

// Score scores one release for a unit as Identify scores a candidate.
func (e *Engine) Score(unit Unit, r *Release) Match {
	return Score(judgedUnit(unit), r, e.cfg.Weights)
}
