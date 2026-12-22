package waxtapsource

import (
	"context"
	"errors"

	waxtap "github.com/colespringer/waxtap/v3"

	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// Probe decides what a link names from the link alone, as WaxTap's own
// command line does, then asks YouTube about it: a video's basic info, or a
// list's first entry. A link with a video id is the video unless
// wantPlaylist asks for the list it also names. The target carries the
// shape even when the question fails, so a caller that queues anyway knows
// the path to take. A link that is not a video, playlist or channel is
// refused before anything is asked.
func (p *Provider) Probe(ctx context.Context, url string, wantPlaylist bool) (syncsource.AcquireTarget, error) {
	link, err := linkShape(url, wantPlaylist)
	if err != nil {
		return syncsource.AcquireTarget{}, err
	}
	target := syncsource.AcquireTarget{Shape: link.Shape}
	if link.Shape == syncsource.ShapeVideo {
		v, err := p.tap.Info(ctx, url, waxtap.InfoBasic)
		if err != nil {
			return target, sourceErr(ctx, "waxtapsource.Probe", err)
		}
		target.Title = v.Title
		return target, nil
	}
	pl, err := p.tap.Enumerate(ctx, url, waxtap.EnumerateOptions{MaxItems: 1})
	if err != nil {
		return target, sourceErr(ctx, "waxtapsource.Probe", err)
	}
	target.Title, target.Count = pl.Title, pl.VideoCount
	return target, nil
}

// LinkShape decides what a link names without the network, refusing one
// that is not a video, playlist or channel.
func (p *Provider) LinkShape(url string, wantPlaylist bool) (syncsource.Link, error) {
	return linkShape(url, wantPlaylist)
}

// linkShape classifies a link without the network.
func linkShape(url string, wantPlaylist bool) (syncsource.Link, error) {
	l, err := waxtap.Classify(url)
	if err != nil {
		return syncsource.Link{}, &syncsource.Refusal{Reason: syncsource.ReasonUnsupportedURL, Err: err}
	}
	switch l.Kind {
	case waxtap.LinkVideo:
		if wantPlaylist && l.PlaylistID != "" {
			return syncsource.Link{Shape: syncsource.ShapePlaylist}, nil
		}
		return syncsource.Link{Shape: syncsource.ShapeVideo, VideoID: l.VideoID}, nil
	case waxtap.LinkPlaylist:
		return syncsource.Link{Shape: syncsource.ShapePlaylist}, nil
	case waxtap.LinkChannel:
		return syncsource.Link{Shape: syncsource.ShapeChannel}, nil
	}
	return syncsource.Link{}, &syncsource.Refusal{Reason: syncsource.ReasonUnsupportedURL}
}

// notAVideo reports a fetch's refusal of a link that names no single
// video, which WaxTap answers before any request.
func notAVideo(err error) bool {
	for _, s := range []error{waxtap.ErrIsPlaylist, waxtap.ErrIsChannel, waxtap.ErrInvalidVideoID,
		waxtap.ErrVideoIDTooShort, waxtap.ErrVideoIDTooLong} {
		if errors.Is(err, s) {
			return true
		}
	}
	return false
}
