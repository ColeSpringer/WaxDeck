package flow

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/colespringer/waxflow/client"
	"github.com/colespringer/waxflow/waxerr"

	"github.com/colespringer/waxdeck/server/internal/auth"
)

// Part is one backing file of a multi-file book, as a joined stream reads
// it.
type Part struct {
	FilePID string
	Src     Source
	// Rate and Channels are the file's own, zero where the catalog has
	// none.
	Rate     int
	Channels int
}

// PartsResolver lays out a multi-file book for a joined stream. The
// bridge's SourceResolver implements it where books stream as one.
type PartsResolver interface {
	// StreamParts answers the book's parts in reading order, nil for an
	// item that is not a book in parts.
	StreamParts(ctx context.Context, apiItemPID string) ([]Part, error)
}

// LoudnessReader is a resolver that reads a source's stored loudness,
// which a joined stream is levelled from.
type LoudnessReader interface {
	FillLoudness(ctx context.Context, src *Source)
}

// JoinedPlayInfo mints a multi-file book as one stream, for a client that
// plays the book as one item: every part, as the engine's one encode of
// them as a timeline, in MP3, which every such client decodes, from
// opts.StartMS on the book's own clock, to the millisecond. The rate is
// the book's own, held to 32..320 kbps and lowered by opts.MaxBitrateKbps
// and the account's ceiling. The token binds the join and the rate as it
// binds any stream's shape; the start rides outside it, as every cut does.
//
// A book the engine cannot join answers ErrEngineDown, for the caller to
// play it as it does while the engine is away (JoinsParts).
func (b *Bridge) JoinedPlayInfo(ctx context.Context, user, apiItemPID string, opts PlayOptions) (PlayInfo, error) {
	if !b.joinsBooks() {
		return PlayInfo{}, ErrEngineDown
	}
	parts, err := b.joinedParts(ctx, apiItemPID)
	if err != nil {
		return PlayInfo{}, err
	}
	if !b.JoinsParts(parts) {
		return PlayInfo{}, ErrEngineDown
	}
	br := bookBitrate(parts)
	if opts.MaxBitrateKbps > 0 {
		br = min(br, opts.MaxBitrateKbps)
	}
	br = min(max(br, MinStreamBitrateKbps), MaxStreamBitrateKbps)
	if b.gate != nil {
		if ceiling := b.gate.MaxBitrateKbps(ctx, user); ceiling > 0 {
			br = min(br, ceiling)
		}
	}
	params := url.Values{}
	params.Set("join", "1")
	params.Set("fmt", "mp3")
	params.Set("br", strconv.Itoa(br))
	shapeKey := streamShape(params)
	token, exp := b.tokens.MintFor(auth.MediaClaims{
		User: user, Cred: opts.Cred, Purpose: auth.PurposeStream, PID: apiItemPID, Shape: shapeKey,
	}, opts.TTL)
	streamURL := "/media/stream?pid=" + url.QueryEscape(apiItemPID) + "&mt=" + url.QueryEscape(token) + "&" + shapeKey
	durationMS := bookMS(parts)
	offset := opts.StartMS
	if durationMS > 0 {
		offset = min(offset, durationMS-1)
	}
	if offset > 0 {
		streamURL += "&t=" + strconv.FormatFloat(float64(offset)/1000, 'f', -1, 64)
	} else {
		offset = 0
	}
	return PlayInfo{
		URL:                streamURL,
		MimeType:           formatMime["mp3"],
		DurationMS:         durationMS,
		ExpiresAt:          exp,
		AppliedBitrateKbps: br,
		StartOffsetMS:      offset,
	}, nil
}

// joinsBooks reports whether the engine streams a timeline progressively,
// which is what a joined book is.
func (b *Bridge) joinsBooks() bool {
	caps := b.Caps()
	return caps != nil && caps.Delivery.TimelineStream
}

// JoinsParts reports whether the engine can join a book's parts: it
// streams timelines and maps every part's root (a library it refused for
// its name it does not).
func (b *Bridge) JoinsParts(parts []Part) bool {
	if !b.joinsBooks() {
		return false
	}
	for _, p := range parts {
		if _, err := b.srcRef(p.Src.Path); err != nil {
			return false
		}
	}
	return true
}

// serveJoined answers a joined stream's fetch: the book's parts minted as
// a timeline (the same parts mint the same one, at no cost after the
// first), whose one progressive encode is proxied as any stream is, under
// one session slot.
func (b *Bridge) serveJoined(w http.ResponseWriter, r *http.Request, user, pid string, q url.Values) {
	ctx := r.Context()
	if !b.joinsBooks() {
		RefuseEngineDown(w)
		return
	}
	parts, err := b.joinedParts(ctx, pid)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "not-found", "no streamable item with pid "+pid)
		return
	}
	req := client.TimelineRequest{Srcs: make([]client.TimelineSrc, len(parts))}
	members := make([]TimelineMember, len(parts))
	for i, p := range parts {
		ref, err := b.srcRef(p.Src.Path)
		if err != nil {
			b.log.Error("joined stream resolution", "pid", pid, "part", p.FilePID, "err", err)
			writeJSONError(w, http.StatusInternalServerError, "internal", "item is not under a streamable root")
			return
		}
		req.Srcs[i] = client.TimelineSrc{Src: ref}
		members[i] = TimelineMember{PID: p.FilePID, Src: p.Src}
	}
	cut, _, err := streamCut(q.Get("t"), Shape{Format: "mp3"}, bookMS(parts))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid-request", err.Error())
		return
	}
	release, admitted := b.admit(ctx, w, user)
	if !admitted {
		return
	}
	defer release()

	tl, _, err := b.mintTimeline(ctx, req, b.joinedWait)
	switch {
	case ctx.Err() != nil:
		// A request cut off (a restart cancels every one) answers the
		// engine away, never an empty 200 a client reads as the book's end.
		RefuseEngineDown(w)
		return
	case b.engineGone(ctx, err):
		RefuseEngineDown(w)
		return
	case errors.Is(err, ErrTimelineUnrenderable):
		b.log.Warn("joined stream refused", "pid", pid, "err", err)
		writeJSONError(w, http.StatusUnprocessableEntity, "invalid-request",
			"the streaming engine cannot play this book's parts as one stream")
		return
	case waxerr.CodeOf(err) == waxerr.CodeRootUnavailable:
		// An unmounted drive or share, which the engine mounts once it opens.
		b.log.Warn("joined stream: library folder unavailable", "pid", pid, "err", err)
		w.Header().Set("Retry-After", strconv.Itoa(EngineRetrySeconds))
		writeJSONError(w, http.StatusServiceUnavailable, "internal", rootUnavailable)
		return
	case err != nil:
		b.log.Error("joined stream", "pid", pid, "err", err)
		w.Header().Set("Retry-After", strconv.Itoa(EngineRetrySeconds))
		writeJSONError(w, http.StatusServiceUnavailable, "internal", "the streaming engine could not serve this; retry shortly")
		return
	case tl == nil:
		// The engine measures on and keeps each part's length, so a
		// retry's mint is quick.
		w.Header().Set("Retry-After", strconv.Itoa(EngineRetrySeconds))
		writeJSONError(w, http.StatusServiceUnavailable, "internal", "the streaming engine is still measuring this book; retry shortly")
		return
	}

	// A timeline takes no tag's gain (many sources, one stream): the
	// parts' stored loudness, or none.
	if lr, ok := b.resolver.(LoudnessReader); ok {
		for i := range members {
			lr.FillLoudness(ctx, &members[i].Src)
		}
	}
	gain := "off"
	if db, ok := TimelineGainDB(members); ok {
		gain = trimFloat(db)
	}
	rate, channels := joinedEnvelope(parts)
	params := url.Values{}
	params.Set("tl", tl.Tl)
	params.Set("format", "mp3")
	params.Set("rate", strconv.Itoa(rate))
	params.Set("ch", strconv.Itoa(channels))
	params.Set("gain", gain)
	if br := b.heldBitrate(ctx, user, q.Get("br")); br > 0 {
		params.Set("bitrate", strconv.Itoa(br))
	}
	if cut != "" {
		params.Set("t", cut)
	}
	r = r.WithContext(context.WithValue(ctx, upstreamQueryKey{}, params.Encode()))
	b.proxy.ServeHTTP(w, r)
}

// joinedParts lays out the book.
func (b *Bridge) joinedParts(ctx context.Context, apiItemPID string) ([]Part, error) {
	pr, ok := b.resolver.(PartsResolver)
	if !ok {
		return nil, errors.New("flow: the resolver lays out no books")
	}
	parts, err := pr.StreamParts(ctx, apiItemPID)
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("flow: %s has no parts", apiItemPID)
	}
	return parts, nil
}

// bookMS is the book's length, as the catalog has its parts.
func bookMS(parts []Part) int64 {
	var ms int64
	for _, p := range parts {
		ms += p.Src.DurationMS
	}
	return ms
}

// bookBitrate is the rate that loses nothing of the book's best part: the
// highest part's own, or the top rate where a part is lossless or
// unmeasured.
func bookBitrate(parts []Part) int {
	br := 0
	for _, p := range parts {
		if lossless(p.Src.Codec) || p.Src.BitrateKbps <= 0 {
			return MaxStreamBitrateKbps
		}
		br = max(br, p.Src.BitrateKbps)
	}
	return br
}

// layerIIIRates are the sample rates an MP3 frame can state, ascending.
var layerIIIRates = []int{8000, 11025, 12000, 16000, 22050, 24000, 32000, 44100, 48000}

// joinedEnvelope is the one shape a joined stream is encoded to, since
// the engine's own envelope is the members' highest rate, which an MP3
// frame may not state: the highest part rate, rounded up to one a frame
// can state (48 kHz at most), and the most channels, two at most. What
// the catalog does not know is CD stereo.
func joinedEnvelope(parts []Part) (rate, channels int) {
	for _, p := range parts {
		rate = max(rate, p.Rate)
		channels = max(channels, p.Channels)
	}
	if rate == 0 {
		rate = 44100
	}
	i, _ := slices.BinarySearch(layerIIIRates, rate)
	rate = layerIIIRates[min(i, len(layerIIIRates)-1)]
	if channels == 0 {
		channels = 2
	}
	return rate, min(channels, 2)
}
