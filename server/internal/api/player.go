package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/colespringer/waxdeck/server/internal/auth"
	"github.com/colespringer/waxdeck/server/internal/bridge/flow"
	"github.com/colespringer/waxdeck/server/internal/connect"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// ConnectResolver implements connect.MediaResolver over the service
// layer and the streaming bridge: queue hydration, device-fetchable
// stream URLs, and gapless timelines. Every path re-enforces the
// owning user's visibility.
type ConnectResolver struct {
	Svc    *service.Library
	Bridge *flow.Bridge
	Media  *auth.MediaTokens
}

// Entries hydrates queue entries, enforcing visibility per pid.
func (r *ConnectResolver) Entries(ctx context.Context, userID string, pids []string) ([]connect.QueueEntry, error) {
	entries, err := r.Svc.Playback.QueueEntries(ctx, userID, pids)
	if err != nil {
		if service.KindOf(err) == service.KindNotFound {
			return nil, connect.ErrNotFound
		}
		return nil, err
	}
	return entries, nil
}

// delivery is what one endpoint's render needs beyond the queue
// itself: where its URLs hang off, how long the tokens on them have to
// live, and the format floor its kind imposes.
type delivery struct {
	base    string
	ttl     time.Duration
	force   string
	formats []string
	// cast is a Chromecast, which is sent only what it decodes.
	cast bool
	// engineOnly is an endpoint that plays only what the engine makes
	// (the jukebox, which reads WAV), for which an original is no
	// fallback while the engine is away.
	engineOnly bool
}

// StreamItems builds absolute media URLs for a device endpoint. The
// jukebox gets wav, a Chromecast the file itself where it decodes that
// and an encode where not, and renderers the best format they and the
// engine agree on, falling back to the mp3 floor. Without the engine,
// span tracks are refused, each on its own item: partial support that
// loses positions is worse than a clear error. While a configured engine
// is away the refusal says so, and so does the jukebox's, for the whole
// queue, since it plays nothing but what the engine makes.
//
// A multi-file audiobook is one entry rendered as one item per part,
// because a device fetches whole files and steps through them itself.
// The session manager reads the parts back as one book from `Entry` and
// `PartStartMS`, so every position that crosses this boundary - what
// watchers see, what the listener resumes at - stays in book
// milliseconds.
func (r *ConnectResolver) StreamItems(ctx context.Context, userID string, entries []connect.QueueEntry, target connect.EndpointTarget, base string, ttl time.Duration) ([]connect.MediaItem, error) {
	uc, err := r.Svc.Grants.UserCtxByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	d := delivery{base: base, ttl: ttl}
	// formats is what the endpoint said it accepts, handed to the
	// bridge rather than resolved here: picking well needs the source
	// (whether the renderer already plays these bytes, whether the
	// source is lossy), and the bridge is where the source is resolved.
	// The jukebox declares nothing on purpose: it reads a wav preamble
	// off its input and fails on anything else, so there is nothing to
	// negotiate.
	switch target.Kind {
	case connect.KindCast:
		d.cast = true
	case connect.KindDLNA:
		// mp3 is the floor rather than the answer: every renderer plays
		// it, so it is what a renderer that declared nothing (or nothing
		// the engine can produce) gets.
		d.force = "mp3"
		d.formats = target.Formats
	case connect.KindJukebox:
		d.force, d.engineOnly = "wav", true
	}
	out := make([]connect.MediaItem, 0, len(entries))
	for i, e := range entries {
		art := ""
		if r.Media != nil {
			// The art token takes the ttl this call was handed, which
			// connect sizes to the whole queue's duration plus a margin.
			// A fresh mint with a hand-picked lifetime is the bug it
			// looks like the fix for: art would start 401-ing partway
			// into a long queue while the audio played on.
			//
			// Set unconditionally, exactly as the item read surface sets
			// `artUrl` unconditionally: whether art exists behind a pid
			// is only knowable by resolving it, which loads the whole
			// source image, and a queue load would pay that per entry to
			// learn something a 404 says for free. A renderer handed a
			// URL that 404s draws no art, which is what it would have
			// done without the URL.
			token, _ := r.Media.MintFor(auth.MediaClaims{User: userID, Purpose: auth.PurposeArt, PID: e.PID}, ttl)
			art = base + mediaArtURL(e.PID, token, castArtSize)
		}
		// A multi-file audiobook lays out as one item per part,
		// resolved together: the item and the book are read once
		// between them however many parts there are.
		pieces, err := r.Svc.Playback.BookPieces(ctx, uc, e.PID)
		if err != nil {
			return nil, err
		}
		if len(pieces) == 0 {
			item, err := r.wholeItem(ctx, uc, userID, e, d)
			if err != nil {
				return nil, err
			}
			item.ArtURL, item.Entry = art, i
			out = append(out, item)
			continue
		}
		// Resolved once for the book rather than once per part: it is
		// the listener's setting for the book, not for a file in it.
		voiceBoost := r.Svc.Playback.EffectiveVoiceBoost(ctx, uc, e.PID, nil, false)
		for _, piece := range pieces {
			item, err := r.partItem(ctx, userID, e, piece, d, voiceBoost)
			if err != nil {
				return nil, err
			}
			item.ArtURL, item.Entry = art, i
			out = append(out, item)
		}
	}
	return out, nil
}

// wholeItem renders one queue entry served as itself: a track, an
// episode, or a single-file book.
//
// This is where the awkward cases live, and they are all properties of
// a whole item: an episode whose audio was never fetched relays from
// the feed, and a track carved out of a larger file is refused where
// there is no engine to cut it. A book's parts are neither, which is
// why they take their own path.
func (r *ConnectResolver) wholeItem(ctx context.Context, uc *service.UserCtx, userID string, e connect.QueueEntry, d delivery) (connect.MediaItem, error) {
	item := connect.MediaItem{PID: e.PID, Title: e.Title, Artist: e.Artist, DurationMS: e.DurationMS}
	if r.Bridge.Up() {
		// The stored voice boost setting routes here exactly as it does
		// at play-info: a device endpoint has no local DSP, so the
		// engine applies it server side when the user asked.
		info, err := r.Bridge.PlayInfoFor(ctx, userID, e.PID, flow.PlayOptions{
			TTL:           d.ttl,
			ForceFormat:   d.force,
			DeviceFormats: d.formats,
			Cast:          d.cast,
			VoiceBoost:    r.Svc.Playback.EffectiveVoiceBoost(ctx, uc, e.PID, nil, false),
		})
		switch {
		case err == nil:
			item.URL, item.MimeType = d.base+info.URL, info.MimeType
			return item, nil
		case !errors.Is(err, flow.ErrEngineDown):
			if u, mime, ok := r.enclosureItem(ctx, userID, e.PID, d.ttl, d.force, err); ok {
				item.URL, item.MimeType = d.base+u, mime
				return item, nil
			}
			return connect.MediaItem{}, err
		}
		// The engine went away since it was asked: the original, below.
	}
	res, err := r.Svc.Playback.DirectPlayInfo(ctx, uc, e.PID, "")
	if err != nil {
		if u, mime, ok := r.enclosureItem(ctx, userID, e.PID, d.ttl, d.force, err); ok {
			item.URL, item.MimeType = d.base+u, mime
			return item, nil
		}
		return connect.MediaItem{}, err
	}
	if d.engineOnly {
		return connect.MediaItem{}, r.engineRefusal(e.PID, res.File.Path, "", "this endpoint plays only what the streaming engine renders")
	}
	if res.HasSpan {
		item.Refusal = r.unconverted(e.PID, res.File.Path, "windowed-track", "this track is a window into a larger file, which only the streaming engine cuts")
		return item, nil
	}
	if d.cast {
		src, err := r.Svc.Playback.StreamSource(ctx, e.PID, "")
		if err != nil {
			return connect.MediaItem{}, err
		}
		item.Refusal = r.castRefusal(e.PID, src)
	}
	item.URL = r.downloadURL(userID, e.PID, res.File.ETag, "", d)
	item.MimeType = res.File.MimeType
	return item, nil
}

// castRefusal is why a Chromecast is not sent the file behind src as it is,
// with no engine there to convert it: a codec it does not decode. Nil where it
// decodes it, or nobody knows what it is.
func (r *ConnectResolver) castRefusal(pid string, src flow.Source) error {
	if src.Codec == "" || flow.CastPlays(src) {
		return nil
	}
	return r.unconverted(pid, src.Path, "cast-format", "a cast device does not decode this file, which only the streaming engine converts")
}

// unconverted refuses an item only the engine can render for the endpoint, on
// a server that runs none (feature then names what the device cannot play), or
// one whose engine is away or refused the library.
func (r *ConnectResolver) unconverted(pid, path, feature, why string) connect.InvalidError {
	if r.Bridge != nil {
		return r.engineRefusal(pid, path, feature, why)
	}
	return connect.InvalidError{
		Msg:    why + ", and this server runs none: " + pid,
		Code:   "feature-unavailable",
		Params: map[string]string{"feature": feature, "pid": pid},
	}
}

// partItem renders one part of a multi-file audiobook from the
// resolution BookPieces already did: everything the mint reads is in
// the piece, so nothing here goes back to the catalog for it.
func (r *ConnectResolver) partItem(ctx context.Context, userID string, e connect.QueueEntry, piece service.PlayPiece, d delivery, voiceBoost bool) (connect.MediaItem, error) {
	item := connect.MediaItem{
		PID:         e.PID,
		Title:       e.Title,
		Artist:      e.Artist,
		DurationMS:  piece.Part.DurationMS,
		PartStartMS: piece.Part.StartMS,
	}
	if r.Bridge.Up() {
		info, err := r.Bridge.PlayInfoForSource(ctx, userID, e.PID, piece.Src, flow.PlayOptions{
			TTL:           d.ttl,
			ForceFormat:   d.force,
			DeviceFormats: d.formats,
			Cast:          d.cast,
			FilePID:       piece.Part.FilePID,
			VoiceBoost:    voiceBoost,
		})
		if err == nil {
			item.URL, item.MimeType = d.base+info.URL, info.MimeType
			return item, nil
		}
		if !errors.Is(err, flow.ErrEngineDown) {
			return connect.MediaItem{}, err
		}
	}
	if d.engineOnly {
		return connect.MediaItem{}, r.engineRefusal(e.PID, piece.Src.Path, "", "this endpoint plays only what the streaming engine renders")
	}
	if d.cast {
		item.Refusal = r.castRefusal(e.PID, piece.Src)
	}
	item.URL = r.downloadURL(userID, e.PID, piece.File.ETag, piece.Part.FilePID, d)
	item.MimeType = piece.File.MimeType
	return item, nil
}

// engineRefusal refuses an item at path only the engine can render for
// the endpoint: for good in a library the engine is up and refused for
// its name (feature, when set, names what the device cannot play), else
// in the outage's words.
func (r *ConnectResolver) engineRefusal(pid, path, feature, why string) connect.InvalidError {
	if !r.Bridge.Up() || !r.Bridge.NameRefusedFor(path) {
		return engineAwayRefusal(pid, why)
	}
	params := map[string]string{"pid": pid}
	if feature != "" {
		params["feature"] = feature
	}
	return connect.InvalidError{Msg: why + ", and " + flow.NameRefused + ": " + pid, Code: "feature-unavailable", Params: params}
}

// engineAwayRefusal refuses an item only the engine can render for the
// endpoint while a configured engine is away, in the outage's words,
// which a controller reads as "shortly" rather than "never here".
func engineAwayRefusal(pid, why string) connect.InvalidError {
	return connect.InvalidError{
		Msg:    why + ", and " + flow.ErrEngineDown.Error() + ": " + pid,
		Code:   "feature-unavailable",
		Params: map[string]string{"feature": flow.FeatureStreamingEngine, "pid": pid},
	}
}

// downloadURL builds the original-bytes URL a device fetches on a
// server running without the engine. filePID names one file of a
// multi-file book, the same selector play-info hangs on a download
// URL: the pid names the book, and this names the file inside it.
func (r *ConnectResolver) downloadURL(userID, pid, etag, filePID string, d delivery) string {
	token, _ := r.Media.MintFor(auth.MediaClaims{User: userID, Purpose: auth.PurposeStream, PID: pid}, d.ttl)
	u := d.base + "/media/download?pid=" + url.QueryEscape(pid) +
		"&mt=" + url.QueryEscape(token) + "&id=" + url.QueryEscape(etag)
	if filePID != "" {
		u += "&f=" + url.QueryEscape(filePID)
	}
	return u
}

// Timeline renders the queue as one HLS stream when its owner's music
// joins or fades between tracks, the engine supports timelines, and every
// entry is a whole track. A nil result means "use StreamItems".
//
// Standard means it: the device's own break between items is the second
// of silence that setting asks for, and a rendering has no way to carry
// one. So does a podcast or a book in the queue: spoken word is never
// faded, one length covers every seam of a rendering, and a book in parts
// has a reading order the boundary table cannot hold. The music around it
// loads item by item until it leaves.
//
// It is to be started at positionMS into entry index. An entry's own place
// in a crossfaded rendering has the entry before it fading out there, which
// a start is not to sound, so one that begins inside the fade is rendered
// from that entry on.
func (r *ConnectResolver) Timeline(ctx context.Context, userID string, entries []connect.QueueEntry, index int, positionMS int64, base string) (*connect.TimelineMedia, error) {
	if !r.Bridge.Up() || !r.Bridge.TimelinesSupported() {
		return nil, nil
	}
	// The session owner's, not the caller's: a household member with
	// permission to drive somebody else's cast session must not have
	// their own crossfade rewrite how it sounds mid-queue.
	prefs := r.Svc.Identity.PrefsForUser(ctx, userID)
	switch prefs.MusicTransition {
	case service.TransitionGapless, service.TransitionCrossfade:
	default:
		return nil, nil
	}
	// The queue is the session's stored one, hydrated against the
	// owner's reach when it was set; a grant or rule may have narrowed
	// since. An entry the owner can no longer see mints no timeline, and
	// the per-item load, which refuses it, answers instead.
	reach, uc, err := r.Svc.Identity.TimelineReach(ctx, userID)
	if err != nil {
		return nil, err
	}
	opts := flow.TimelineOptions{
		Cred:             reach,
		CrossfadeSeconds: prefs.CrossfadeLength(),
		ReplayGain:       prefs.ReplayGain,
	}
	members := make([]flow.TimelineMember, 0, len(entries))
	for _, e := range entries {
		book, err := r.Svc.Grants.VisibleBook(ctx, uc, e.PID)
		if err != nil {
			if service.KindOf(err) == service.KindNotFound {
				return nil, nil
			}
			return nil, err
		}
		if book {
			return nil, nil
		}
		src, err := r.Svc.Playback.StreamSource(ctx, e.PID, "")
		if err != nil || src.SpokenWord {
			return nil, nil
		}
		if src.Virtual && !r.Bridge.TimelineMemberWindowsSupported() {
			// A carved track can join a gapless timeline only where the
			// sidecar takes member windows; otherwise fall back per item.
			return nil, nil
		}
		if opts.ReplayGain {
			r.Svc.Playback.FillLoudness(ctx, &src)
		}
		members = append(members, flow.TimelineMember{PID: e.PID, Src: src})
	}
	asked, first := opts.CrossfadeSeconds, 0
	opts.CrossfadeSeconds = fadeAcross(asked, members)
	if index > 0 && index < len(members) && float64(positionMS) < opts.CrossfadeSeconds*1000 {
		// The level stays the whole queue's, or a skip would make a track
		// louder or quieter.
		level, _ := flow.TimelineGainDB(members)
		opts.GainDB = &level
		first, members = index, members[index:]
		opts.CrossfadeSeconds = fadeAcross(asked, members)
	}
	res, err := r.Bridge.TimelineFor(ctx, userID, members, opts)
	if errors.Is(err, flow.ErrEngineDown) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if res.JobPID != "" {
		// Measurement is running; the cast load falls back to per-item
		// URLs rather than waiting.
		return nil, nil
	}
	tm := &connect.TimelineMedia{
		Item: connect.MediaItem{
			URL:        base + res.URL,
			MimeType:   res.MimeType,
			DurationMS: res.DurationMS,
			Title:      "Queue",
		},
		EnvelopeRate: res.EnvelopeRate,
		DurationMS:   res.DurationMS,
		First:        first,
		FadeMS:       int64(res.CrossfadeSeconds * 1000),
	}
	if first < len(entries) {
		tm.Item.Title = entries[first].Title
		tm.Item.Artist = entries[first].Artist
	}
	for _, b := range res.Boundaries {
		tm.Boundaries = append(tm.Boundaries, connect.TimelineBoundary(b))
	}
	return tm, nil
}

// fadeAcross is the crossfade a rendering of members takes: the one asked
// for, or half the shortest of them where that is less. A rendering has
// one fade for every seam and the engine refuses it whole over a member too
// short for the fades on both its sides, which would leave the device's own
// gap at every seam of the queue; one interlude shortens the fades instead.
// Under half a second it is no fade.
func fadeAcross(asked float64, members []flow.TimelineMember) float64 {
	fade := asked
	for _, m := range members {
		// A tick under half: the catalog's length and the engine's own
		// measure of it part by milliseconds.
		if half := math.Floor(float64(m.Src.DurationMS)/200-0.5) / 10; m.Src.DurationMS > 0 && half < fade {
			fade = half
		}
	}
	if fade < 0.5 {
		return 0
	}
	return fade
}

// ConnectSink implements connect.ProgressSink over the service layer.
type ConnectSink struct {
	Svc *service.Library
}

func (s *ConnectSink) Progress(userID, pid string, positionMS int64, takenUp time.Time) {
	s.Svc.Playback.PlayerProgress(userID, pid, positionMS, takenUp)
}

func (s *ConnectSink) Checkpoint(ctx context.Context, userID, pid string, positionMS int64, takenUp time.Time) {
	s.Svc.Playback.PlayerCheckpoint(ctx, userID, pid, positionMS, takenUp)
}

func (s *ConnectSink) SetQueue(ctx context.Context, userID string, pids []string) {
	s.Svc.Playback.PlayerSetQueue(ctx, userID, pids)
}

func (s *ConnectSink) Listen(ctx context.Context, userID, pid string, msPlayed int64, startedAt time.Time) {
	s.Svc.Playback.PlayerListen(ctx, userID, pid, msPlayed, startedAt)
}

func (s *ConnectSink) Left(ctx context.Context, userID string, e connect.LeftEntry) {
	s.Svc.Playback.PlayerLeft(ctx, userID, e)
}

func (s *ConnectSink) Place(ctx context.Context, userID, pid string) int64 {
	return s.Svc.Playback.PlayerPlace(ctx, userID, pid)
}

// --- REST handlers ---------------------------------------------------------------

// endpointJSON converts registry metadata for the caller.
func (s *Server) endpointJSON(userID string, ep connect.Endpoint) PlayerEndpoint {
	out := PlayerEndpoint{
		Id:            ep.ID,
		Kind:          ep.Kind,
		Name:          ep.Name,
		Online:        ep.Online,
		Shared:        ep.Shared,
		Mine:          ep.OwnerUserID == userID,
		VolumeControl: ep.VolumeControl,
		RateControl:   ep.RateControl,
	}
	if id := s.connect.ActiveSessionID(userID, ep.ID); id != "" {
		out.ActiveSessionId = &id
	}
	return out
}

// sessionJSON converts a session snapshot for the caller. REST always
// carries entries.
func sessionJSON(userID string, snap connect.Session) PlaybackSession {
	out := PlaybackSession{
		Id:           snap.ID,
		EndpointId:   snap.EndpointID,
		Mine:         snap.OwnerUserID == userID,
		Authority:    snap.Authority,
		Playing:      snap.Playing,
		Index:        snap.Index,
		PositionMs:   snap.PositionMS,
		PositionAt:   snap.PositionAt,
		Rate:         snap.Rate,
		QueueVersion: snap.QueueVersion,
		UpdatedAt:    snap.UpdatedAt,
	}
	if snap.EndpointName != "" {
		out.EndpointName = &snap.EndpointName
	}
	if !out.Mine && snap.OwnerName != "" {
		out.OwnerName = &snap.OwnerName
	}
	if snap.Volume != nil {
		out.Volume = snap.Volume
	}
	if snap.Repeat != "" {
		out.Repeat = &snap.Repeat
	}
	if snap.Shuffle {
		v := true
		out.Shuffle = &v
	}
	entries := queueEntriesJSON(snap.Entries)
	out.Entries = &entries
	return out
}

// The most characters of a source this server keeps. It is client input,
// held for as long as the queue is, and the pid it should carry is thirty.
const (
	maxSourceKind  = 32
	maxSourceLabel = 256
	maxSourcePID   = 64
)

// queueSource is a client's account of what a queue was built from,
// bounded. One without a kind says nothing.
func queueSource(src *PlaybackQueueSource) *connect.QueueSource {
	if src == nil || src.Kind == "" {
		return nil
	}
	out := connect.QueueSource{Kind: firstRunes(src.Kind, maxSourceKind)}
	if src.Label != nil {
		out.Label = firstRunes(*src.Label, maxSourceLabel)
	}
	if src.Pid != nil {
		out.PID = firstRunes(*src.Pid, maxSourcePID)
	}
	return &out
}

// firstRunes is v cut to its first n characters.
func firstRunes(v string, n int) string {
	for i := range v {
		if n == 0 {
			return v[:i]
		}
		n--
	}
	return v
}

func queueEntriesJSON(in []connect.QueueEntry) []PlaybackSessionEntry {
	out := make([]PlaybackSessionEntry, 0, len(in))
	for _, e := range in {
		entry := PlaybackSessionEntry{Pid: e.PID, Title: e.Title}
		if e.Artist != "" {
			a := e.Artist
			entry.Artist = &a
		}
		if e.DurationMS > 0 {
			d := e.DurationMS
			entry.DurationMs = &d
		}
		out = append(out, entry)
	}
	return out
}

// endedSessionJSON converts one history row. Nothing here is a live
// value: no `mine` (the list is the caller's own by construction), no
// `playing`, no queue version.
func endedSessionJSON(e connect.EndedSession) PlaybackSessionHistoryEntry {
	out := PlaybackSessionHistoryEntry{
		Id:         e.ID,
		EndpointId: e.EndpointID,
		Authority:  e.Authority,
		Index:      e.Index,
		PositionMs: e.PositionMS,
		PositionAt: e.PositionAt,
		Rate:       e.Rate,
		Entries:    queueEntriesJSON(e.Entries),
	}
	if e.EndpointName != "" {
		out.EndpointName = &e.EndpointName
	}
	if e.Repeat != "" {
		out.Repeat = &e.Repeat
	}
	if e.Shuffle {
		v := true
		out.Shuffle = &v
	}
	if src := e.Source; src != nil {
		out.Source = &PlaybackQueueSource{Kind: src.Kind}
		if src.Label != "" {
			out.Source.Label = &src.Label
		}
		if src.PID != "" {
			out.Source.Pid = &src.PID
		}
	}
	return out
}

// connectRefusal is the refusal a connect error answers with, or nil for
// one the hub did not word, which the handler returns as it is. The hub's
// sentinels keep their codes; an InvalidError's goes through the refusal
// whitelist. An engine that is away answers 503 with when to ask again.
func connectRefusal(err error) error {
	var inv connect.InvalidError
	switch {
	case errors.Is(err, connect.ErrNotFound):
		return refuse(http.StatusNotFound, "not-found", "no such endpoint or session is visible to you")
	case errors.Is(err, connect.ErrEndpointOffline):
		return refuse(http.StatusConflict, "endpoint-offline", ownWords(err))
	case errors.Is(err, connect.ErrEndpointBusy):
		// The server's to say, not an endpoint's, and so not routed
		// through the refusal whitelist: the device answered a question
		// about what it was doing and this is that answer.
		return refuse(http.StatusConflict, "endpoint-busy", ownWords(err))
	case errors.Is(err, connect.ErrForbidden):
		return refuse(http.StatusForbidden, "forbidden", ownWords(err))
	case errors.Is(err, connect.ErrTimeout):
		// `timeout`, not `endpoint-offline`: the endpoint is connected
		// and silent, and telling a controller to refresh the endpoint
		// list would send it looking for a departure that did not
		// happen. The socket has always said `timeout` here.
		return refuse(http.StatusConflict, "timeout", "the endpoint did not answer in time")
	case errors.As(err, &inv):
		// An engine that is away is a wait rather than a lack: the
		// outage's own status, with when to ask again. Only the server
		// sets params, so no endpoint's refusal can claim it.
		if inv.Code == "feature-unavailable" && inv.Params["feature"] == flow.FeatureStreamingEngine {
			return refuseEngineAway(inv.Msg, inv.Params)
		}
		return refusalErrorParams(inv.Code, inv.Msg, inv.Params)
	}
	return nil
}

func (s *Server) ListPlayerEndpoints(ctx context.Context, _ ListPlayerEndpointsRequestObject) (ListPlayerEndpointsResponseObject, error) {
	p, _ := principalFromContext(ctx)
	if s.connect == nil {
		return ListPlayerEndpoints200JSONResponse{Endpoints: []PlayerEndpoint{}}, nil
	}
	eps := s.connect.Endpoints(p.User.ID)
	out := make([]PlayerEndpoint, 0, len(eps))
	for _, ep := range eps {
		out = append(out, s.endpointJSON(p.User.ID, ep))
	}
	return ListPlayerEndpoints200JSONResponse{Endpoints: out}, nil
}

func (s *Server) ListPlaybackSessions(ctx context.Context, _ ListPlaybackSessionsRequestObject) (ListPlaybackSessionsResponseObject, error) {
	p, _ := principalFromContext(ctx)
	if s.connect == nil {
		return ListPlaybackSessions200JSONResponse{Sessions: []PlaybackSession{}}, nil
	}
	snaps := s.connect.Sessions(p.User.ID)
	out := make([]PlaybackSession, 0, len(snaps))
	for _, snap := range snaps {
		out = append(out, sessionJSON(p.User.ID, snap))
	}
	return ListPlaybackSessions200JSONResponse{Sessions: out}, nil
}

func (s *Server) ListPlaybackSessionHistory(ctx context.Context, _ ListPlaybackSessionHistoryRequestObject) (ListPlaybackSessionHistoryResponseObject, error) {
	p, _ := principalFromContext(ctx)
	if s.connect == nil {
		return ListPlaybackSessionHistory200JSONResponse{Sessions: []PlaybackSessionHistoryEntry{}}, nil
	}
	ended, err := s.connect.SessionHistory(ctx, p.User.ID, sessionIDOf(p))
	if err != nil {
		return nil, err
	}
	art := make([]service.QueueArt, len(ended))
	for i, e := range ended {
		if e.Source != nil {
			art[i].Source = e.Source.PID
		}
		if e.Index >= 0 && e.Index < len(e.Entries) {
			art[i].Entry = e.Entries[e.Index].PID
		}
	}
	covers, err := s.svc.Reads.QueueCovers(ctx, userCtx(ctx), art)
	if err != nil {
		// The queues are the answer; the pictures only draw them.
		s.log.Warn("reading stopped queues' covers", "err", err)
		covers = make([]service.QueueCover, len(ended))
	}
	out := make([]PlaybackSessionHistoryEntry, 0, len(ended))
	for i, e := range ended {
		entry := endedSessionJSON(e)
		if c := covers[i]; c.PID != "" {
			entry.ArtUrl = artURL(c.PID, c.Hash)
		}
		out = append(out, entry)
	}
	return ListPlaybackSessionHistory200JSONResponse{Sessions: out}, nil
}

func (s *Server) CreatePlaybackSession(ctx context.Context, req CreatePlaybackSessionRequestObject) (CreatePlaybackSessionResponseObject, error) {
	p, _ := principalFromContext(ctx)
	if s.connect == nil {
		return nil, errors.New("connect is not wired")
	}
	body := req.Body
	create := connect.SessionRequest{
		EndpointID: body.EndpointId,
		PIDs:       body.ItemPids,
		Play:       true,
	}
	if body.Index != nil {
		create.Index = *body.Index
	}
	if body.PositionMs != nil {
		create.PositionMS = *body.PositionMs
	}
	if body.Play != nil {
		create.Play = *body.Play
	}
	create.Rate = body.Rate
	if body.Repeat != nil {
		create.Repeat = *body.Repeat
	}
	if body.Shuffle != nil {
		create.Shuffle = *body.Shuffle
	}
	create.Source = queueSource(body.Source)
	if body.HandoffFrom != nil {
		create.HandoffFrom = *body.HandoffFrom
	}
	snap, err := s.connect.CreateSession(ctx, p.User.ID, p.User.Username, create)
	if err != nil {
		if refusal := connectRefusal(err); refusal != nil {
			return nil, refusal
		}
		return nil, err
	}
	return CreatePlaybackSession201JSONResponse(sessionJSON(p.User.ID, snap)), nil
}

func (s *Server) GetPlaybackSession(ctx context.Context, req GetPlaybackSessionRequestObject) (GetPlaybackSessionResponseObject, error) {
	p, _ := principalFromContext(ctx)
	if s.connect == nil {
		return nil, refuse(http.StatusNotFound, "not-found", "no such session")
	}
	snap, err := s.connect.Session(p.User.ID, req.SessionId)
	if err != nil {
		return nil, refuse(http.StatusNotFound, "not-found", "no such session is visible to you")
	}
	return GetPlaybackSession200JSONResponse(sessionJSON(p.User.ID, snap)), nil
}

func (s *Server) DeletePlaybackSession(ctx context.Context, req DeletePlaybackSessionRequestObject) (DeletePlaybackSessionResponseObject, error) {
	p, _ := principalFromContext(ctx)
	if s.connect == nil {
		return nil, refuse(http.StatusNotFound, "not-found", "no such session")
	}
	if err := s.connect.End(ctx, p.User.ID, req.SessionId); err != nil {
		return nil, refuse(http.StatusNotFound, "not-found", "no such session is visible to you")
	}
	return DeletePlaybackSession204Response{}, nil
}

func (s *Server) TransferPlaybackSession(ctx context.Context, req TransferPlaybackSessionRequestObject) (TransferPlaybackSessionResponseObject, error) {
	p, _ := principalFromContext(ctx)
	if s.connect == nil {
		return nil, refuse(http.StatusNotFound, "not-found", "no such session")
	}
	snap, err := s.connect.Transfer(ctx, p.User.ID, req.SessionId, req.Body.EndpointId)
	if err != nil {
		// A forbidden target answers 403, not a 404 wearing a `forbidden`
		// code: both refusals here are about the target endpoint, and the
		// session the caller named is one they can see and drive.
		if refusal := connectRefusal(err); refusal != nil {
			return nil, refusal
		}
		return nil, err
	}
	return TransferPlaybackSession200JSONResponse(sessionJSON(p.User.ID, snap)), nil
}

func (s *Server) CreateQueueTimeline(ctx context.Context, req CreateQueueTimelineRequestObject) (CreateQueueTimelineResponseObject, error) {
	p, _ := principalFromContext(ctx)
	// One reading of the engine decides the call: two reads either side
	// of it going away would answer as though there were none.
	engine := s.bridge.Status()
	if s.bridge != nil && !engine.Connected {
		return nil, engineAwayTimeline()
	}
	if !engine.Timelines {
		return nil, refuse(http.StatusNotImplemented, "feature-unavailable", "queue timelines need the streaming engine")
	}
	body := req.Body
	crossfade := 0.0
	if body.CrossfadeSeconds != nil {
		crossfade = *body.CrossfadeSeconds
	}
	if crossfade < 0 || crossfade > 12 {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "crossfadeSeconds must be between 0 and 12")
	}
	if body.GainDb != nil && (*body.GainDb < -60 || *body.GainDb > 12) {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "gainDb must be between -60 and 12")
	}
	// The crossfade is the request's, since a caller minting its own
	// timeline is deciding this queue's presentation. Leveling is not on
	// the request at all: it says whether this listener wants a level
	// playing field, which is a fact about them and not about a queue.
	var formats []string
	if body.Formats != nil {
		formats = make([]string, 0, len(*body.Formats))
		for _, f := range *body.Formats {
			if !f.Valid() {
				return nil, refuse(http.StatusBadRequest, "invalid-request", "unknown timeline format "+string(f))
			}
			formats = append(formats, string(f))
		}
	}
	// The rules come with the reach rather than off the principal, whose
	// copy of the account was read before either.
	cred, uc, err := s.svc.Identity.TimelineReach(ctx, p.User.ID)
	if err != nil {
		return nil, err
	}
	// The queue's URL outlives a stream's, so it dies with the session too.
	if se := sessionCred(p); se != "" {
		cred += "," + se
	}
	opts := flow.TimelineOptions{
		Cred:             cred,
		CrossfadeSeconds: crossfade,
		ReplayGain:       s.svc.Identity.PrefsForUser(ctx, p.User.ID).ReplayGain,
		GainDB:           body.GainDb,
		Formats:          formats,
	}
	members := make([]flow.TimelineMember, 0, len(body.ItemPids))
	for _, pid := range body.ItemPids {
		if err := s.svc.Grants.VisibleItem(ctx, uc, pid); err != nil {
			return nil, refuse(http.StatusNotFound, "not-found", "no item with pid "+pid)
		}
		src, err := s.svc.Playback.StreamSource(ctx, pid, "")
		if err != nil {
			return nil, refuse(http.StatusConflict, "conflict", "this item cannot join a timeline: "+pid)
		}
		if src.Virtual && !engine.TimelineWindows {
			return nil, refuse(http.StatusConflict, "conflict", "virtual tracks cannot join a timeline: "+pid)
		}
		if opts.ReplayGain {
			s.svc.Playback.FillLoudness(ctx, &src)
		}
		members = append(members, flow.TimelineMember{PID: pid, Src: src})
	}
	res, err := s.bridge.TimelineFor(ctx, p.User.ID, members, opts)
	if err != nil {
		if errors.Is(err, flow.ErrEngineDown) {
			return nil, engineAwayTimeline()
		}
		if errors.Is(err, flow.ErrTranscodeLimited) {
			return nil, refuse(http.StatusTooManyRequests, "transcode-limited", "the server's transcode session limit is reached; retry when a session ends")
		}
		msg := ownWords(err)
		if strings.Contains(msg, "crossfade") {
			return nil, refuse(http.StatusBadRequest, "invalid-request", msg)
		}
		// The engine would not render this queue. Every member was
		// visible and resolvable, so this is not an internal fault: it
		// is the same "these items cannot join a timeline" the checks
		// above answer, discovered by the renderer rather than by us,
		// and a caller's move is the same either way - play per item.
		if errors.Is(err, flow.ErrTimelineUnrenderable) {
			return nil, refuse(http.StatusConflict, "conflict", msg)
		}
		// Everything else is the server being broken - the sidecar down,
		// a signature that would not sign - and belongs in the error
		// rate rather than in a refusal. Returned rather than worded,
		// because the wording would carry an internal host, port or
		// library path back to whoever asked.
		return nil, err
	}
	if res.JobPID != "" {
		state := "running"
		return CreateQueueTimeline202JSONResponse(Job{Pid: res.JobPID, Kind: "timeline", State: state}), nil
	}
	out := CreateQueueTimeline201JSONResponse{
		Url:          res.URL,
		MimeType:     res.MimeType,
		DurationMs:   res.DurationMS,
		ExpiresAt:    res.ExpiresAt,
		EnvelopeRate: res.EnvelopeRate,
	}
	if res.PID != "" {
		pid := res.PID
		out.Pid = &pid
	}
	if res.Format != "" {
		format := res.Format
		out.Format = &format
	}
	if res.CrossfadeSeconds > 0 {
		cf := res.CrossfadeSeconds
		out.CrossfadeSeconds = &cf
	}
	out.GainDb = res.GainDB
	for _, b := range res.Boundaries {
		out.Boundaries = append(out.Boundaries, TimelineBoundary{
			Pid:             b.PID,
			OffsetSamples:   b.OffsetSamples,
			DurationSamples: b.DurationSamples,
		})
	}
	return out, nil
}

// engineAwayTimeline refuses a timeline while a configured engine is
// not answering: the queue plays per item until it does.
func engineAwayTimeline() error {
	return refuseEngineAway(flow.ErrEngineDown.Error(), nil)
}

// ReleaseQueueTimeline hands a listener's transcode slot back the
// moment they stop, rather than the minute later the idle sweep would.
// A server with no engine has nothing to release, which is the same
// answer an id it never minted gets.
func (s *Server) ReleaseQueueTimeline(ctx context.Context, req ReleaseQueueTimelineRequestObject) (ReleaseQueueTimelineResponseObject, error) {
	p, _ := principalFromContext(ctx)
	id := strings.TrimPrefix(req.Pid, flow.TimelinePIDPrefix)
	if s.bridge == nil || !s.bridge.ReleaseTimeline(p.User.ID, id) {
		return nil, refuse(http.StatusNotFound, "not-found", "no live timeline with pid "+req.Pid)
	}
	return ReleaseQueueTimeline204Response{}, nil
}

func (s *Server) GetCastPreflight(ctx context.Context, _ GetCastPreflightRequestObject) (GetCastPreflightResponseObject, error) {
	var bases []string
	if s.bases.Public != "" {
		bases = append(bases, s.bases.Public)
	}
	if s.bases.LAN != "" && s.bases.LAN != s.bases.Public {
		bases = append(bases, s.bases.LAN)
	}
	return GetCastPreflight200JSONResponse{Bases: s.reachability(ctx, bases)}, nil
}

// baseSource says where a candidate advertise base came from, in the
// vocabulary the preflight schema documents.
func (s *Server) baseSource(base string) string {
	switch base {
	case s.bases.Public:
		return "configured"
	case s.bases.LAN:
		return "detected"
	case s.bases.Loopback:
		return "loopback"
	}
	return "unknown"
}

// reachability builds one server-side verdict per base: whether this
// server can fetch itself through the address, plus the plain-language
// caveats a device would run into.
//
// The fetches are independent and each waits up to its timeout, so
// they run concurrently: two dead bases cost one timeout rather than
// two stacked.
func (s *Server) reachability(ctx context.Context, bases []string) []CastPreflightBase {
	out := make([]CastPreflightBase, len(bases))
	client := &http.Client{Timeout: 3 * time.Second}
	done := make(chan struct{}, len(bases))
	for i, base := range bases {
		// The bool matters: a cancelled context makes GoOnce refuse to
		// spawn, and a worker that never runs never signals - so
		// ignoring it is a handler that waits forever on a request
		// nobody is listening to any more.
		if !s.group.GoOnce(ctx, "cast-preflight-probe", func(context.Context) error {
			defer func() { done <- struct{}{} }()
			entry := CastPreflightBase{Base: base, Source: s.baseSource(base), Notes: []string{}}
			resp, err := client.Get(strings.TrimRight(base, "/") + "/api/v1/health")
			if err != nil {
				entry.Reachable = false
				entry.Notes = append(entry.Notes, "the server could not reach itself through this address: "+ownWords(err))
			} else {
				resp.Body.Close()
				entry.Reachable = resp.StatusCode == http.StatusOK
				if !entry.Reachable {
					entry.Notes = append(entry.Notes, fmt.Sprintf("this address answered status %d instead of the health check", resp.StatusCode))
				}
			}
			if u, err := url.Parse(base); err == nil {
				if u.Scheme == "https" {
					entry.Notes = append(entry.Notes, "cast devices require a publicly trusted certificate for HTTPS addresses; private or self-signed authorities fail silently")
				} else {
					entry.Notes = append(entry.Notes, "plain HTTP needs no TLS setup; the default cast receiver plays it out of the box")
				}
				host := u.Hostname()
				if host != "" && net.ParseIP(host) == nil && u.Scheme != "https" {
					entry.Notes = append(entry.Notes, "the device must resolve this name itself; many cast devices ignore LAN DNS, so an IP address is more reliable")
				}
			}
			out[i] = entry
			return nil
		}) {
			out[i] = CastPreflightBase{
				Base:      base,
				Source:    s.baseSource(base),
				Reachable: false,
				Notes:     []string{"the check was cancelled before this address was tried"},
			}
			done <- struct{}{}
		}
	}
	for range bases {
		<-done
	}
	return out
}

// probeTokenTTL covers a whole probe run - every base, each with its
// own wait - and the slack a device takes to actually fetch.
const probeTokenTTL = 5 * time.Minute

// probeMimeFor picks how to describe the probe to the endpoint about
// to fetch it.
//
// Renderers refuse a resource whose type is absent from the sink they
// advertised, and they disagree about how to spell wav, so a renderer
// that named one of its spellings is handed that one - the same
// courtesy the stream resolver pays a declared format. A renderer that
// declared nothing, or nothing wav-shaped, gets the plain type: it may
// still take it, and where it does not the fault it answers with says
// so in the verdict.
func probeMimeFor(target connect.EndpointTarget) string {
	for _, f := range target.Formats {
		switch strings.ToLower(strings.TrimSpace(f)) {
		case "audio/wav", "audio/x-wav", "audio/wave", "audio/vnd.wave":
			return f
		}
	}
	return "audio/wav"
}

// ProbeCastEndpoint is the device half of the connection check: the
// device fetches a second of silence through each advertise base and
// says what happened, which is the failure mode a server checking
// itself is blind to.
func (s *Server) ProbeCastEndpoint(ctx context.Context, req ProbeCastEndpointRequestObject) (ProbeCastEndpointResponseObject, error) {
	p, _ := principalFromContext(ctx)
	if s.connect == nil {
		return nil, refuse(http.StatusNotFound, "not-found", "no such endpoint or session is visible to you")
	}
	if s.media == nil {
		return nil, errors.New("media tokens are not configured on this server")
	}
	// One token for the whole run: it names the probe rather than any
	// item, so it opens nothing in the library whichever base the
	// device fetches it from. Each address gets its own marker on the
	// URL, so a request arriving back here says which one the device
	// could reach.
	token, _ := s.media.MintFor(auth.MediaClaims{
		User: p.User.ID, Cred: sessionCred(p), Purpose: auth.PurposeProbe, PID: probePID,
	}, probeTokenTTL)
	s.probes.begin(token)
	defer s.probes.end(token)
	markers := map[string]string{}
	media := connect.ProbeMedia{
		Item: func(target connect.EndpointTarget, base string) connect.MediaItem {
			marker := strconv.Itoa(len(markers))
			markers[base] = marker
			return connect.MediaItem{
				PID:        probePID,
				URL:        base + mediaProbeURL(token, marker),
				MimeType:   probeMimeFor(target),
				Title:      "WaxDeck connection check",
				DurationMS: probeSeconds * 1000,
			}
		},
		Fetched: func(base string) bool { return s.probes.fetched(token, markers[base]) },
	}
	res, err := s.connect.Probe(ctx, p.User.ID, req.EndpointId, media)
	if err != nil {
		if refusal := connectRefusal(err); refusal != nil {
			return nil, refusal
		}
		return nil, err
	}
	// The bases the device was actually tried against, in that order,
	// each carrying the server-side row beside the device's verdict:
	// one row saying both halves is what makes an answer readable.
	bases := make([]string, len(res.Bases))
	for i, v := range res.Bases {
		bases[i] = v.Base
	}
	out := ProbeCastEndpoint200JSONResponse{
		EndpointId: res.EndpointID,
		Name:       res.Name,
		Kind:       res.Kind,
		Bases:      s.reachability(ctx, bases),
	}
	for i, v := range res.Bases {
		verdict := CastDeviceVerdict{Verdict: v.Verdict, LatencyMs: v.LatencyMS}
		if v.Detail != "" {
			verdict.Detail = &v.Detail
		}
		out.Bases[i].Device = &verdict
	}
	return out, nil
}
