package flow

import (
	"math"

	"github.com/colespringer/waxflow/client"
)

// neighbours reports whether into is the track after from on one album, the
// first of the next disc included. A disc nobody numbered is the first.
func neighbours(from, into Source) bool {
	if from.AlbumPID == "" || from.AlbumPID != into.AlbumPID || from.TrackNo <= 0 || into.TrackNo <= 0 {
		return false
	}
	disc, next := max(from.DiscNo, 1), max(into.DiscNo, 1)
	if next == disc {
		return into.TrackNo == from.TrackNo+1
	}
	return next == disc+1 && into.TrackNo == 1
}

// seamFade is how long from fades into into, in seconds, where a crossfade of
// asked is wanted. The app's own players follow the same rule (seam_policy.dart,
// and crossfadeBetween in waxdeck_player).
//
// Neighbours on one album join: the record already says how one runs into the
// next. Any other fade is at most a third of either track, so an interlude
// between two long ones is still heard at its own level; a length nobody knows
// shortens nothing. Whole milliseconds, so a queue asked for again is the
// rendering there is. An engine that takes no fade per member joins them all.
func seamFade(caps *client.Caps, from, into Source, asked float64) float64 {
	if caps == nil || !caps.Delivery.TimelineMemberCrossfades || neighbours(from, into) {
		return 0
	}
	ms := int64(math.Round(asked * 1000))
	for _, track := range []Source{from, into} {
		if track.DurationMS > 0 {
			ms = min(ms, track.DurationMS/3)
		}
	}
	return float64(ms) / 1000
}

// SeamFade is how long a queue rendered with a crossfade of asked fades from
// one source into the next, in seconds.
func (b *Bridge) SeamFade(from, into Source, asked float64) float64 {
	return seamFade(b.Caps(), from, into, asked)
}
