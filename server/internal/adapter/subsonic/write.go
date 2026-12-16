// The interactive half of the compatibility surface: playlists, stars
// and ratings, scrobbling, bookmarks, and the internet radio library.
// Everything still flows through the service layer, so ownership,
// visibility, and scrobble queueing apply exactly as they do for
// first-party traffic.
package subsonic

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// failFromService maps a service error onto the protocol's error codes.
func (h *Handler) failFromService(w http.ResponseWriter, r *http.Request, err error, notFoundMsg string) {
	switch service.KindOf(err) {
	case service.KindNotFound:
		h.fail(w, r, 70, notFoundMsg)
	case service.KindForbidden:
		h.fail(w, r, 50, "not authorized for this operation")
	case service.KindInvalid:
		h.fail(w, r, 10, err.Error())
	case service.KindConflict:
		h.fail(w, r, 0, err.Error())
	case service.KindMaintenance:
		h.fail(w, r, 0, "the catalog is temporarily under maintenance; retry shortly")
	default:
		h.fail(w, r, 0, "the operation failed")
	}
}

// --- playlists ---------------------------------------------------------------

// allPlaylists pages the service listing to completion.
func (h *Handler) allPlaylists(ctx context.Context, uc *service.UserCtx) ([]service.Playlist, error) {
	var out []service.Playlist
	cursor := ""
	for {
		page, err := h.svc.Playlists.List(ctx, uc, "", cursor, 500)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Playlists...)
		if page.Next == "" {
			return out, nil
		}
		cursor = page.Next
	}
}

// playlistEntries pages one playlist's members to completion.
func (h *Handler) playlistEntries(ctx context.Context, uc *service.UserCtx, id string) ([]service.PlaylistEntry, error) {
	var out []service.PlaylistEntry
	cursor := ""
	for {
		page, err := h.svc.Playlists.Items(ctx, uc, id, cursor, 500)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Entries...)
		if page.Next == "" {
			return out, nil
		}
		cursor = page.Next
	}
}

func (h *Handler) getPlaylists(w http.ResponseWriter, r *http.Request, uc *service.UserCtx, username string) {
	// No read lists another account's playlists, not even for an
	// administrator, so naming one is refused rather than answered with
	// the caller's own.
	if asked := r.Form.Get("username"); asked != "" && !strings.EqualFold(asked, username) {
		h.fail(w, r, 50, "only your own playlists can be listed")
		return
	}
	rows, err := h.allPlaylists(r.Context(), uc)
	if err != nil {
		h.failFromService(w, r, err, "listing playlists failed")
		return
	}
	out := &playlists{}
	scope := uc.ScopeKey()
	for _, pl := range rows {
		// Both fields: a count disagreeing with the duration beside it
		// would be the same bug in a new place. Best effort, and said
		// out loud: the fallback is the stored count, which is the wrong
		// answer this computation exists to replace.
		songs, seconds, read, err := h.playlistTotals(r.Context(), uc, scope, pl)
		if read {
			// The members read brings a stale mosaic up to date, so the
			// header names the cover that read left.
			if fresh, err := h.svc.Playlists.ByPID(r.Context(), uc, pl.PID); err == nil {
				pl = fresh
			}
		}
		shape := playlistHeader(pl)
		if err == nil {
			shape.SongCount, shape.Duration = songs, seconds
		} else {
			h.warn("subsonic playlist totals", "playlist", pl.PID, "err", err)
		}
		out.Playlists = append(out.Playlists, shape)
	}
	h.ok(w, r, envelope{Playlists: out})
}

// playlistTotals answers one playlist's song count and duration as this
// caller sees it, from the cache where the answer still holds, and
// whether it read the members for them.
//
// The cache stays even though the REST listing's count is a live indexed
// COUNT now: Subsonic wants a duration beside the count, and duration
// still has to hydrate the members. One hydration yields both numbers,
// so counting separately would add a query without removing the walk.
// The price is lag the REST listing no longer has: a change that moves
// neither UpdatedAt nor the caller's scope - a member trashed, a
// subscription dropped - reads stale here for up to the TTL.
func (h *Handler) playlistTotals(ctx context.Context, uc *service.UserCtx, scope string, pl service.Playlist) (int, int, bool, error) {
	key := playlistTotalKey{userID: uc.ID, scope: scope, pid: pl.PID}
	updated := pl.UpdatedAt.UnixNano()
	now := time.Now()

	h.totalsMu.Lock()
	held, ok := h.totals[key]
	h.totalsMu.Unlock()
	if ok && held.updatedAtNS == updated && now.Sub(held.at) < playlistTotalsTTL {
		return held.songs, held.seconds, false, nil
	}

	counted, fell := h.watchReads(ctx)
	entries, err := h.playlistEntries(counted, uc, pl.PID)
	if err != nil {
		return 0, 0, false, err
	}
	var durMS int64
	for _, e := range entries {
		durMS += e.Item.DurationMS
	}
	fresh := playlistTotal{
		updatedAtNS: updated,
		at:          now,
		songs:       len(entries),
		seconds:     int(durMS / 1000),
	}
	if fell() {
		return fresh.songs, fresh.seconds, true, nil
	}

	h.totalsMu.Lock()
	if h.totals == nil {
		h.totals = make(map[playlistTotalKey]playlistTotal)
	} else if len(h.totals) >= playlistTotalsCap {
		// Emptied, not replaced: a fresh map would regrow from nothing.
		clear(h.totals)
	}
	h.totals[key] = fresh
	h.totalsMu.Unlock()
	return fresh.songs, fresh.seconds, true, nil
}

func (h *Handler) getPlaylist(w http.ResponseWriter, r *http.Request, uc *service.UserCtx) {
	id := r.Form.Get("id")
	if id == "" {
		h.fail(w, r, 10, "missing id")
		return
	}
	h.respondWithPlaylist(w, r, uc, id)
}

func (h *Handler) renderPlaylist(w http.ResponseWriter, r *http.Request, uc *service.UserCtx, pl service.Playlist, entries []service.PlaylistEntry) {
	idx, err := h.index(r.Context(), uc)
	if err != nil {
		h.fail(w, r, 0, "reading the library failed")
		return
	}
	out := &playlistWithSongs{playlistShape: playlistHeader(pl)}
	var durMS int64
	for _, e := range entries {
		out.Entries = append(out.Entries, h.entryChild(idx, e.Item))
		durMS += e.Item.DurationMS
	}
	out.SongCount = len(entries)
	out.Duration = int(durMS / 1000)
	h.ok(w, r, envelope{Playlist: out})
}

// entryChild renders one playlist or list member: tracks resolve
// through the grouped index for full album linkage, everything else
// renders from the summary row.
func (h *Handler) entryChild(idx *index, it service.ItemSummary) child {
	if tr := idx.trackByPID[it.PID]; tr != nil {
		return songChild(*tr, idx.albumForTrack(*tr))
	}
	c := child{
		ID:       it.PID,
		Title:    it.Title,
		Album:    it.Album,
		Artist:   it.Artist,
		CoverArt: it.PID,
		Duration: int(it.DurationMS / 1000),
		Type:     it.MediaType,
		// The summary row carries no container, so the floor stands in:
		// contentType is load-bearing on every child (formatFacts says
		// why), and bookmarks, starred, and playlist entries all render
		// episodes and books through this arm.
		ContentType: "application/octet-stream",
	}
	if it.AdvisoryFlagged {
		// The episode advisory (own or show-level), so an episode here
		// answers what getPodcasts answers for the same id. Positive-only
		// for episodeShape's reason.
		c.ExplicitStatus = "explicit"
	}
	return c
}

func (h *Handler) createPlaylist(w http.ResponseWriter, r *http.Request, uc *service.UserCtx) {
	songIDs := r.Form["songId"]
	if existing := r.Form.Get("playlistId"); existing != "" {
		// The protocol's replace form: the playlist keeps its identity,
		// the member list becomes exactly the given songs.
		if err := h.svc.Playlists.ReplacePlaylistItems(r.Context(), uc, existing, songIDs, nil); err != nil {
			h.failFromService(w, r, err, "no such playlist")
			return
		}
		h.respondWithPlaylist(w, r, uc, existing)
		return
	}
	name := r.Form.Get("name")
	if name == "" {
		h.fail(w, r, 10, "missing name")
		return
	}
	pl, err := h.svc.Playlists.CreatePlaylist(r.Context(), uc, service.PlaylistCreate{
		Name:        name,
		Description: r.Form.Get("comment"),
		Kind:        "static",
		ItemPIDs:    songIDs,
	})
	if err != nil {
		h.failFromService(w, r, err, "creating the playlist failed")
		return
	}
	h.respondWithPlaylist(w, r, uc, pl.PID)
}

func (h *Handler) respondWithPlaylist(w http.ResponseWriter, r *http.Request, uc *service.UserCtx, id string) {
	// Members first: their read brings a stale mosaic up to date, and the
	// header must name the cover that read left.
	entries, err := h.playlistEntries(r.Context(), uc, id)
	if err != nil {
		h.failFromService(w, r, err, "no such playlist")
		return
	}
	pl, err := h.svc.Playlists.ByPID(r.Context(), uc, id)
	if err != nil {
		h.failFromService(w, r, err, "no such playlist")
		return
	}
	h.renderPlaylist(w, r, uc, pl, entries)
}

func (h *Handler) updatePlaylist(w http.ResponseWriter, r *http.Request, uc *service.UserCtx) {
	id := r.Form.Get("playlistId")
	if id == "" {
		h.fail(w, r, 10, "missing playlistId")
		return
	}
	upd := service.PlaylistUpdate{}
	if name := r.Form.Get("name"); name != "" {
		upd.Name = &name
	}
	if pub := r.Form.Get("public"); pub != "" {
		vis := "private"
		if pub == "true" {
			vis = "shared"
		}
		upd.Visibility = &vis
	}
	// Only a comment that is sent changes it, and an empty one clears it.
	if _, ok := r.Form["comment"]; ok {
		comment := r.Form.Get("comment")
		upd.Description = &comment
	}
	if upd.Name != nil || upd.Visibility != nil || upd.Description != nil {
		if _, err := h.svc.Playlists.UpdatePlaylist(r.Context(), uc, id, upd); err != nil {
			h.failFromService(w, r, err, "no such playlist")
			return
		}
	}
	if removes := r.Form["songIndexToRemove"]; len(removes) > 0 {
		// songIndexToRemove is an offset into the listing this server
		// rendered, and that listing is filtered: renderPlaylist iterates
		// the caller's own membership and carries no position field, so
		// the array index is the client's only handle. The stored
		// position is a different number whenever anything is hidden -
		// a trashed member, a library the caller cannot see, an
		// unsubscribed show - and passing the index through as a
		// position removes some other track. Map it back through the
		// entry that was rendered.
		entries, err := h.playlistEntries(r.Context(), uc, id)
		if err != nil {
			h.failFromService(w, r, err, "no such playlist")
			return
		}
		idxs := make([]int, 0, len(removes))
		for _, raw := range removes {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 || n >= len(entries) {
				h.fail(w, r, 10, "malformed songIndexToRemove")
				return
			}
			idxs = append(idxs, n)
		}
		positions := make([]int, 0, len(idxs))
		expects := make([]string, 0, len(idxs))
		for _, i := range idxs {
			if entries[i].Position == nil {
				// Positions go only to the owner of a static list, the one
				// caller that can remove by them. Refuse rather than guess,
				// as not authorized where the list is somebody else's.
				if pl, err := h.svc.Playlists.ByPID(r.Context(), uc, id); err == nil && !pl.IsOwner {
					h.fail(w, r, 50, "not authorized for this operation")
					return
				}
				h.fail(w, r, 0, "this playlist's members cannot be removed by index")
				return
			}
			positions = append(positions, *entries[i].Position)
			expects = append(expects, entries[i].Item.PID)
		}
		// One write, every position naming the listing read above; the
		// items it showed guard the window between that read and this.
		if err := h.svc.Playlists.RemovePlaylistItemsAt(r.Context(), uc, id, positions, expects); err != nil {
			h.failFromService(w, r, err, "no such playlist")
			return
		}
	}
	if adds := r.Form["songIdToAdd"]; len(adds) > 0 {
		if err := h.svc.Playlists.AddPlaylistItems(r.Context(), uc, id, adds); err != nil {
			h.failFromService(w, r, err, "no such playlist")
			return
		}
	}
	h.ok(w, r, envelope{})
}

func (h *Handler) deletePlaylist(w http.ResponseWriter, r *http.Request, uc *service.UserCtx) {
	if r.Form.Get("id") == "" {
		h.fail(w, r, 10, "missing id")
		return
	}
	if err := h.svc.Playlists.DeletePlaylist(r.Context(), uc, r.Form.Get("id")); err != nil {
		h.failFromService(w, r, err, "no such playlist")
		return
	}
	h.ok(w, r, envelope{})
}

// --- stars and ratings -------------------------------------------------------

// Entity identifier kinds the protocol's parameters name. An empty want
// searches both, which is what a folder-mode `id` needs: it can name a
// song, an album directory, or an artist directory.
const (
	wantAlbum  = "album"
	wantArtist = "artist"
)

// resolveEntityID resolves an artist or album identifier the protocol
// handed us, in either identifier scheme, to the catalog entity pid the
// entity-state service takes. A group with no entity behind it (a loose
// track's minted album bucket) has nothing to star, and reports why
// rather than claiming the server does not support entity stars at all.
func resolveEntityID(idx *index, id, want string) (pid, reason string) {
	var al *album
	var a *artist
	if want != wantArtist {
		al = idx.findAlbum(id)
	}
	if want != wantAlbum {
		a = idx.findArtist(id)
	}
	switch {
	case al != nil && al.pid != "":
		return al.pid, ""
	case a != nil && a.pid != "":
		return a.pid, ""
	case al != nil:
		return "", "this album is a grouping of tracks with no catalog album, so it cannot be starred or rated"
	case a != nil:
		return "", "this artist is a grouping of untagged tracks, not a catalog artist, so it cannot be starred or rated"
	case want == wantAlbum:
		return "", "no such album"
	case want == wantArtist:
		return "", "no such artist"
	}
	return "", "no such album or artist"
}

func (h *Handler) setStar(w http.ResponseWriter, r *http.Request, uc *service.UserCtx, starred bool) {
	albumIDs, artistIDs := r.Form["albumId"], r.Form["artistId"]
	ids := r.Form["id"]
	if len(ids) == 0 && len(albumIDs) == 0 && len(artistIDs) == 0 {
		h.fail(w, r, 10, "missing id")
		return
	}
	// albumId and artistId are ID3 mode's explicit forms, but folder
	// mode stars an album or artist through the same `id` parameter it
	// stars a song with, so each id is sorted by the scheme it is in
	// rather than by which parameter carried it.
	var itemIDs []string
	type entityTarget struct{ id, want string }
	targets := make([]entityTarget, 0, len(albumIDs)+len(artistIDs))
	for _, id := range ids {
		if entityGroupID(id) {
			targets = append(targets, entityTarget{id, ""})
			continue
		}
		itemIDs = append(itemIDs, id)
	}
	for _, id := range artistIDs {
		targets = append(targets, entityTarget{id, wantArtist})
	}
	for _, id := range albumIDs {
		targets = append(targets, entityTarget{id, wantAlbum})
	}

	// Every entity id resolves before anything is written: a request
	// naming several must not half-apply and then report failure. Item
	// ids cannot be pre-validated without a read apiece, so a bad one
	// still fails mid-batch, which is the protocol's own shape.
	pids := make([]string, 0, len(targets))
	if len(targets) > 0 {
		idx, err := h.index(r.Context(), uc)
		if err != nil {
			h.fail(w, r, 0, "reading the library failed")
			return
		}
		for _, t := range targets {
			pid, reason := resolveEntityID(idx, t.id, t.want)
			if reason != "" {
				h.fail(w, r, 70, reason)
				return
			}
			pids = append(pids, pid)
		}
	}
	for _, id := range itemIDs {
		if _, err := h.svc.Playback.SetStar(r.Context(), uc, id, starred, nil); err != nil {
			h.failFromService(w, r, err, "no such song")
			return
		}
	}
	for _, pid := range pids {
		if _, err := h.svc.Identity.SetEntityStar(r.Context(), uc, pid, starred, nil); err != nil {
			h.failFromService(w, r, err, "no such entity")
			return
		}
	}
	h.ok(w, r, envelope{})
}

func (h *Handler) setRating(w http.ResponseWriter, r *http.Request, uc *service.UserCtx) {
	id := r.Form.Get("id")
	raw := r.Form.Get("rating")
	if id == "" || raw == "" {
		h.fail(w, r, 10, "missing id or rating")
		return
	}
	stars, err := strconv.Atoi(raw)
	if err != nil || stars < 0 || stars > 5 {
		h.fail(w, r, 10, "rating must be 0 to 5")
		return
	}
	var rating *int
	if stars > 0 {
		v := stars * 20
		rating = &v
	}
	// The protocol overloads one id parameter across songs, albums, and
	// artists. Item pids route to the item surface; anything in the
	// entity or minted schemes routes to the entity surface, resolved
	// across both kinds since the parameter does not say which it is.
	if entityGroupID(id) {
		idx, err := h.index(r.Context(), uc)
		if err != nil {
			h.fail(w, r, 0, "reading the library failed")
			return
		}
		pid, reason := resolveEntityID(idx, id, "")
		if reason != "" {
			h.fail(w, r, 70, reason)
			return
		}
		if _, err := h.svc.Identity.SetEntityRating(r.Context(), uc, pid, rating, nil); err != nil {
			h.failFromService(w, r, err, "no such entity")
			return
		}
		h.ok(w, r, envelope{})
		return
	}
	if _, err := h.svc.Playback.SetRating(r.Context(), uc, id, rating, nil); err != nil {
		h.failFromService(w, r, err, "no such song")
		return
	}
	h.ok(w, r, envelope{})
}

// starredSongs walks the caller's starred items into Subsonic children.
// Under a music folder only that folder's tracks are listed, which leaves
// out the books and episodes a folder never holds.
func (h *Handler) starredSongs(r *http.Request, uc *service.UserCtx, idx *index) ([]child, error) {
	inFolder := idx.folder != ""
	var out []child
	cursor := ""
	for {
		page, err := h.svc.Reads.Browse(r.Context(), uc, "starred", service.ItemFilter{}, 0, cursor, 500)
		if err != nil {
			return nil, err
		}
		for _, it := range page.Items {
			if inFolder && idx.trackByPID[it.PID] == nil {
				continue
			}
			out = append(out, h.entryChild(idx, it))
		}
		if page.Next == "" {
			return out, nil
		}
		cursor = page.Next
	}
}

// starredGroups maps the caller's starred entities back through the
// index. An entity with no index entry is dropped rather than emitted:
// it would otherwise hand the client an id that 404s on the follow-up
// getArtist or getAlbum.
//
// Three cases reach that: an entity whose tracks all sit outside the
// caller's grant, one with no tracks at all, and an artist who only
// ever appears as a track artist under someone else's album artist (a
// compilation guest), since the index groups artists by album artist.
// The star itself is intact and shows on the first-party surface; what
// the compatibility surface cannot list is an artist it does not
// model.
func (h *Handler) starredGroups(ctx context.Context, uc *service.UserCtx, idx *index) ([]*artist, []*album, error) {
	res, err := h.svc.Identity.StarredEntities(ctx, uc)
	if err != nil {
		return nil, nil, err
	}
	var artists []*artist
	for _, hit := range res.Artists {
		if a := idx.artistByID[hit.PID]; a != nil {
			artists = append(artists, a)
		}
	}
	var albums []*album
	for _, hit := range res.Albums {
		if al := idx.albumByID[hit.PID]; al != nil {
			albums = append(albums, al)
		}
	}
	return artists, albums, nil
}

func (h *Handler) getStarred2(w http.ResponseWriter, r *http.Request, uc *service.UserCtx) {
	idx, ok := h.scopedIndex(w, r, uc)
	if !ok {
		return
	}
	songs, err := h.starredSongs(r, uc, idx)
	if err != nil {
		h.failFromService(w, r, err, "listing starred items failed")
		return
	}
	artists, albums, err := h.starredGroups(r.Context(), uc, idx)
	if err != nil {
		h.failFromService(w, r, err, "listing starred entities failed")
		return
	}
	out := &starred2{Songs: songs}
	for _, a := range artists {
		out.Artists = append(out.Artists, a.id3())
	}
	for _, al := range albums {
		out.Albums = append(out.Albums, al.id3())
	}
	h.ok(w, r, envelope{Starred2: out})
}

// --- scrobbling --------------------------------------------------------------

func (h *Handler) scrobble(w http.ResponseWriter, r *http.Request, uc *service.UserCtx) {
	ids := r.Form["id"]
	if len(ids) == 0 {
		h.fail(w, r, 10, "missing id")
		return
	}
	submission := r.Form.Get("submission") != "false"
	if !submission {
		// A now-playing update: ephemeral, best effort, first id only
		// (the protocol sends one).
		if err := h.svc.Integrations.NowPlayingScrobble(r.Context(), uc, ids[0]); err != nil {
			h.failFromService(w, r, err, "no such song")
			return
		}
		h.ok(w, r, envelope{})
		return
	}
	times := r.Form["time"]
	client := r.Form.Get("c")
	sessions := make([]service.ListenSession, 0, len(ids))
	untimed := map[string]int{}
	for i, id := range ids {
		// The duration alone: a detail read would resolve and discard a
		// full-size cover per submitted id, and an offline queue
		// flushes them in bulk.
		durationMS, err := h.svc.Reads.ItemDuration(r.Context(), uc, id)
		if err != nil {
			h.failFromService(w, r, err, "no such song")
			return
		}
		now := time.Now()
		started, timed := now, false
		if i < len(times) {
			if at, ok := scrobbleTime(times[i], now); ok {
				started, timed = at, true
			}
		}
		sessionID := timedScrobbleID(uc.ID, id, started)
		if !timed {
			sessionID = untimedScrobbleID(uc.ID, client, id, untimed[id], now, durationMS)
			untimed[id]++
		}
		s := service.ListenSession{
			SessionID: sessionID,
			PID:       id,
			StartedAt: started.UTC(),
			MsPlayed:  durationMS,
			Client:    client,
			Source:    "live",
		}
		// A submission asserts the client played the item; when the
		// catalog has no duration the played threshold cannot compute,
		// so the finished flag carries the assertion instead.
		if durationMS <= 0 {
			s.Finished = true
		}
		sessions = append(sessions, s)
	}
	res, err := h.svc.Playback.IngestListens(r.Context(), uc, sessions)
	if err != nil {
		h.failFromService(w, r, err, "no such song")
		return
	}
	if len(res.Rejected) > 0 {
		h.fail(w, r, 10, res.Rejected[0].Message)
		return
	}
	h.ok(w, r, envelope{})
}

var (
	// subsonicOldestScrobble and subsonicClockSkew bound a submitted
	// scrobble time to what a play can have been, so a value outside it
	// costs one play's timestamp rather than the whole submission.
	subsonicOldestScrobble = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	subsonicClockSkew      = 24 * time.Hour
)

// scrobbleTime reads a submitted time. Milliseconds is what the protocol
// says, and clients send seconds, microseconds and nanoseconds instead;
// the magnitude tells them apart, since no two units' plausible values
// overlap. A device with a badly set clock sends a real number that is
// simply wrong, so the result must also fall between 2000 and a day
// ahead, else the play is untimed rather than refused: the ingest
// refuses a time outside what it keeps per session, and this adapter's
// answer to any refusal is to fail the whole submission, which a
// client's offline queue reads as retryable and replays forever,
// re-sending every id beside it.
func scrobbleTime(raw string, now time.Time) (time.Time, bool) {
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return time.Time{}, false
	}
	var at time.Time
	switch {
	case v < 1e11:
		at = time.Unix(v, 0)
	case v < 1e14:
		at = time.UnixMilli(v)
	case v < 1e17:
		at = time.UnixMicro(v)
	default:
		at = time.Unix(0, v)
	}
	if at.Before(subsonicOldestScrobble) || at.After(now.Add(subsonicClockSkew)) {
		return time.Time{}, false
	}
	return at.UTC(), true
}

// timedScrobbleID derives a timed listen's idempotency id from when it
// played, so an offline queue replaying the same scrobble dedupes.
func timedScrobbleID(userID, itemPID string, started time.Time) string {
	sum := md5.Sum(fmt.Appendf(nil, "%s|%s|%d", userID, itemPID, started.UnixMilli()))
	return "subsonic-" + hex.EncodeToString(sum[:])
}

// untimedScrobbleID derives an untimed listen's id from the window it
// arrived in, the item's length held to ten seconds to ten minutes, and
// which of the submission's untimed entries for the item it is (nth from
// 0): a listener cannot finish one item twice faster than it plays, so a
// client retrying a submission it timed out on records each of its plays
// once, while one submission naming an item twice records two. A retry
// that straddles a window's edge records again, the accepted residue.
func untimedScrobbleID(userID, client, itemPID string, nth int, now time.Time, durationMS int64) string {
	window := min(max(time.Duration(durationMS)*time.Millisecond, 10*time.Second), 10*time.Minute)
	sum := md5.Sum(fmt.Appendf(nil, "untimed|%s|%s|%s|%d|%d", userID, client, itemPID, nth, now.Truncate(window).UnixNano()))
	return "subsonic-" + hex.EncodeToString(sum[:])
}

// --- bookmarks ---------------------------------------------------------------

// Bookmarks hold for every kind of item. A book's or an episode's is its
// resume position, the one the WaxDeck apps resume from, so the clients
// that keep audiobook and podcast progress in bookmarks and the apps
// agree; any other item's is its own and leaves the item's resume
// position alone. The comment is kept either way.

func (h *Handler) getBookmarks(w http.ResponseWriter, r *http.Request, uc *service.UserCtx, username string) {
	idx, err := h.index(r.Context(), uc)
	if err != nil {
		h.fail(w, r, 0, "reading the library failed")
		return
	}
	saved, err := h.svc.Playback.SubsonicBookmarks(r.Context(), uc)
	if err != nil {
		h.failFromService(w, r, err, "listing bookmarks failed")
		return
	}
	out := &bookmarks{Bookmarks: make([]bookmark, 0, len(saved))}
	for _, b := range saved {
		out.Bookmarks = append(out.Bookmarks, bookmark{
			Position: b.PositionMS,
			Username: username,
			Comment:  b.Comment,
			Created:  b.CreatedAt.UTC().Format(time.RFC3339),
			Changed:  b.ChangedAt.UTC().Format(time.RFC3339),
			Entry:    h.entryChild(idx, b.Item),
		})
	}
	h.ok(w, r, envelope{Bookmarks: out})
}

func (h *Handler) createBookmark(w http.ResponseWriter, r *http.Request, uc *service.UserCtx) {
	id := r.Form.Get("id")
	pos, err := strconv.ParseInt(r.Form.Get("position"), 10, 64)
	if id == "" || err != nil || pos < 0 {
		h.fail(w, r, 10, "missing or malformed id or position")
		return
	}
	if err := h.svc.Playback.SaveSubsonicBookmark(r.Context(), uc, id, pos, r.Form.Get("comment")); err != nil {
		h.failFromService(w, r, err, "no such item")
		return
	}
	h.ok(w, r, envelope{})
}

func (h *Handler) deleteBookmark(w http.ResponseWriter, r *http.Request, uc *service.UserCtx) {
	id := r.Form.Get("id")
	if id == "" {
		h.fail(w, r, 10, "missing id")
		return
	}
	if err := h.svc.Playback.DeleteSubsonicBookmark(r.Context(), uc, id); err != nil {
		h.failFromService(w, r, err, "no such item")
		return
	}
	h.ok(w, r, envelope{})
}

// --- internet radio ----------------------------------------------------------

func (h *Handler) getInternetRadioStations(w http.ResponseWriter, r *http.Request) {
	stations, err := h.svc.Radio.Stations(r.Context())
	if err != nil {
		h.fail(w, r, 0, "listing stations failed")
		return
	}
	out := &internetRadioStations{}
	for _, st := range stations {
		out.Stations = append(out.Stations, internetRadioStation{
			ID:          st.PID,
			Name:        st.Name,
			StreamURL:   st.StreamURL,
			HomepageURL: st.HomepageURL,
		})
	}
	h.ok(w, r, envelope{InternetRadioStations: out})
}

func (h *Handler) createInternetRadioStation(w http.ResponseWriter, r *http.Request, uc *service.UserCtx) {
	if _, err := h.svc.Radio.CreateRadioStation(r.Context(), uc, service.RadioStationEdit{
		Name:        r.Form.Get("name"),
		StreamURL:   r.Form.Get("streamUrl"),
		HomepageURL: r.Form.Get("homepageUrl"),
	}); err != nil {
		h.failFromService(w, r, err, "creating the station failed")
		return
	}
	h.ok(w, r, envelope{})
}

func (h *Handler) updateInternetRadioStation(w http.ResponseWriter, r *http.Request) {
	if r.Form.Get("id") == "" {
		h.fail(w, r, 10, "missing id")
		return
	}
	_, err := h.svc.Radio.UpdateRadioStation(r.Context(), r.Form.Get("id"), service.RadioStationEdit{
		Name:        r.Form.Get("name"),
		StreamURL:   r.Form.Get("streamUrl"),
		HomepageURL: r.Form.Get("homepageUrl"),
	})
	if err != nil {
		h.failFromService(w, r, err, "no such station")
		return
	}
	h.ok(w, r, envelope{})
}

func (h *Handler) deleteInternetRadioStation(w http.ResponseWriter, r *http.Request) {
	if r.Form.Get("id") == "" {
		h.fail(w, r, 10, "missing id")
		return
	}
	if err := h.svc.Radio.DeleteRadioStation(r.Context(), r.Form.Get("id")); err != nil {
		h.failFromService(w, r, err, "no such station")
		return
	}
	h.ok(w, r, envelope{})
}

// playlistHeader converts the service playlist to the protocol header.
func playlistHeader(pl service.Playlist) playlistShape {
	out := playlistShape{
		ID:      pl.PID,
		Name:    pl.Name,
		Comment: pl.Description,
		Owner:   pl.OwnerName,
		Public:  pl.Visibility == "shared",
		Created: pl.CreatedAt.UTC().Format(time.RFC3339),
		Changed: pl.UpdatedAt.UTC().Format(time.RFC3339),
	}
	out.CoverArt = coverID(pl.PID, pl.ArtHash)
	if pl.ItemCount != nil {
		out.SongCount = *pl.ItemCount
	}
	return out
}
