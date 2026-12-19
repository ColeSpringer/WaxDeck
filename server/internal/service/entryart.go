package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// An entry's picture reference (review_entries.art_ref) is one of: empty
// for none, renditionRefPrefix and the hash of the picture whose
// rendition the cover store keeps under the entry's id while its files
// are staged, the type-prefixed pid of the album or book that staged
// files carrying no picture join (al-, bk-), or the type-prefixed pid of
// the first file's item (tr-, bk-) once they are in the library (the
// book they joined, for parts that made no item of their own), whose art
// walk answers its album's or release group's cover where the file has
// none: an item outlives every album merge.
const renditionRefPrefix = "entry:"

// artRefPending is the reference of an entry whose opener reads its
// picture after opening it (fillEntryPictures). It names no picture: it
// is neither a rendition's reference nor a pid.
const artRefPending = "pending"

// renditionHash is the picture hash a rendition reference names, ok false
// for any other reference.
func renditionHash(ref string) (string, bool) {
	return strings.CutPrefix(ref, renditionRefPrefix)
}

// openingArtRef is the picture reference an entry opens with. Staged
// files give the front the catalog would file them with, read from their
// tags in the order the decision hands them over, stored under the
// entry's id ahead of the row naming it. When they carry no picture and
// join an album or book the library holds, they give that one's pid.
// Cataloged tracks give the first one's item.
func (l *Ingest) openingArtRef(ctx context.Context, e *wdb.ReviewEntry, tracks []reviewTrackDoc) string {
	if e.Kind != reviewKindImport {
		if len(tracks) == 0 {
			return ""
		}
		return unitArtRef(e.MediaType, model.PID(tracks[0].PID))
	}
	if l.candidateCovers == nil {
		return ""
	}
	var staged []int
	for i, doc := range tracks {
		if doc.PID == "" && doc.Path != "" {
			staged = append(staged, i)
		}
	}
	kind, ok := kindForMediaType(e.MediaType)
	if len(staged) == 0 || !ok {
		return ""
	}
	meta := waxbin.AcquiredMeta{SourceType: tracks[staged[0]].SourceType, DupPolicy: model.DupAllow}
	front, err := l.acquiredFront(ctx, acquiredFiles(tracks, staged), kind, meta)
	if err != nil {
		l.log.Warn("reading a staged unit's picture", "entry", e.ID, "err", err)
		return ""
	}
	if front.Art == nil || len(front.Art.Data) == 0 {
		switch {
		case front.AlbumPID != "":
			return apiPID(PrefixAlbum, front.AlbumPID)
		case front.BookPID != "":
			return apiPID(PrefixBook, front.BookPID)
		}
		return ""
	}
	hash, err := l.candidateCovers.putEntryPicture(e.ID, front.Art.Data)
	if errors.Is(err, errCoverUnusable) {
		// The catalog's own pick: another file's picture is not the one
		// the unit will have.
		l.log.Info("passing over a staged unit's picture", "entry", e.ID, "file", front.Path, "err", err)
		return ""
	}
	if err != nil {
		l.log.Warn("storing a review entry's picture", "entry", e.ID, "err", err)
		return ""
	}
	return renditionRefPrefix + hash
}

// unitArtRef is the catalog reference of a unit's picture: its first
// file's item, for one file or several. Empty when the media type names
// no item kind.
func unitArtRef(mediaType string, pid model.PID) string {
	kind, ok := kindForMediaType(mediaType)
	if !ok || pid == "" {
		return ""
	}
	return apiPID(prefixForKind(kind), pid)
}

// landedArtRef is the picture reference of an import whose whole unit is
// in the library: its first own item's, else the held book its files
// joined (parts, or another encoding of them), which they showed while
// waiting. Files that joined anything else the library held give none.
func landedArtRef(e *wdb.ReviewEntry, payload *reviewPayload) string {
	if own := ownLanded(payload); len(own) > 0 {
		return unitArtRef(e.MediaType, own[0])
	}
	if kind, ok := kindForMediaType(e.MediaType); !ok || kind != model.KindBook {
		return ""
	}
	for _, doc := range payload.Tracks {
		if doc.Joined && doc.PID != "" {
			return unitArtRef(e.MediaType, model.PID(doc.PID))
		}
	}
	return ""
}

// entryArtAnswer is the art an entry reads with: the catalog pid whose
// cover it is ("" for the entry's own rendition) and the version its URL
// carries.
type entryArtAnswer struct{ ref, hash string }

// entriesArt is the art each of rows reads with for uc, by entry id, an
// entry with none absent. A rendition answers while the store holds it,
// from the store's index alone. The catalog references cost one read for
// all the rows, past the reach gate's own (artRefsInReach), and each
// stands only where the item's own cover, its album's or its release
// group's answers: an artist's photo or a genre's picture is not the
// unit's.
func (l *Ingest) entriesArt(ctx context.Context, uc *UserCtx, rows []wdb.ReviewEntry) map[string]entryArtAnswer {
	out := make(map[string]entryArtAnswer, len(rows))
	refs := make(map[string]model.EntityRef, len(rows))
	var named []string
	for i := range rows {
		e := &rows[i]
		if e.ArtRef == "" || e.ArtRef == artRefPending {
			continue
		}
		if hash, ok := renditionHash(e.ArtRef); ok {
			k, ok := entryCoverKey(e.ID)
			if st := l.candidateCovers.state(k); ok && st.stored && st.hash == hash {
				out[e.ID] = entryArtAnswer{hash: hash}
			}
			continue
		}
		if ref, ok := apiArtRef(e.ArtRef); ok {
			refs[e.ID] = ref
			named = append(named, e.ArtRef)
		}
	}
	if len(named) == 0 {
		return out
	}
	reach, err := l.artRefsInReach(ctx, uc, named)
	if err != nil {
		l.log.Warn("reading the reach of review entries' covers", "err", err)
		return out
	}
	var want []model.EntityRef
	for i := range rows {
		e := &rows[i]
		ref, ok := refs[e.ID]
		if !ok {
			continue
		}
		if reach != nil && !reach[e.ArtRef] {
			delete(refs, e.ID)
			continue
		}
		want = append(want, ref)
	}
	if len(want) == 0 {
		return out
	}
	fronts, err := l.lib.ArtFronts(ctx, want)
	if err != nil {
		l.log.Warn("reading the covers of review entries", "err", err)
		return out
	}
	for i := range rows {
		e := &rows[i]
		ref, ok := refs[e.ID]
		if !ok {
			continue
		}
		f := fronts[ref]
		switch f.Level {
		case model.ArtTrack, model.ArtAlbum, model.ArtReleaseGroup:
		default:
			continue
		}
		if f.SourceHash == "" {
			continue
		}
		out[e.ID] = entryArtAnswer{ref: e.ArtRef, hash: f.SourceHash}
	}
	return out
}

// entryArt is entriesArt for one entry.
func (l *Ingest) entryArt(ctx context.Context, uc *UserCtx, e wdb.ReviewEntry) (pid, hash string) {
	a := l.entriesArt(ctx, uc, []wdb.ReviewEntry{e})[e.ID]
	return a.ref, a.hash
}

// artRefsInReach answers which of the catalog references (API pids) uc
// may open, as getItemArt gates them: an album through the caller's
// listings, an item through its library and the caller's content rules.
// An entry's files can land in a library its uploader's grants leave out.
// One read for the albums and one for the items, with their tag rules'
// verdicts batched. Nil, reading nothing, for an administrator.
func (l *Ingest) artRefsInReach(ctx context.Context, uc *UserCtx, refs []string) (map[string]bool, error) {
	if uc.Admin {
		return nil, nil
	}
	out := make(map[string]bool, len(refs))
	var albums, items []model.PID
	seen := map[model.PID]bool{}
	for _, ref := range refs {
		prefix, pid, ok := parseAPIPID(ref)
		if !ok || seen[pid] {
			continue
		}
		seen[pid] = true
		switch {
		case prefix == PrefixAlbum:
			albums = append(albums, pid)
		case itemPrefix(prefix):
			items = append(items, pid)
		}
	}
	var albumSeen map[model.PID]bool // nil: every album, at full reach
	if len(albums) > 0 && !fullReach(uc) {
		vis, err := l.Reads.visibleEntities(ctx, uc, PrefixAlbum, albums)
		if err != nil {
			return nil, err
		}
		albumSeen = vis
	}
	itemKind := map[model.PID]model.Kind{}
	if len(items) > 0 {
		views, err := l.lib.GetMany(ctx, items)
		if err != nil {
			return nil, classify(err)
		}
		verdicts, err := l.Grants.tagVerdicts(ctx, uc, views)
		if err != nil {
			return nil, err
		}
		for _, it := range views {
			if it != nil && l.Grants.viewVisible(ctx, uc, it) && l.Grants.contentAllows(ctx, uc, verdicts, it) {
				itemKind[it.PID] = it.Kind
			}
		}
	}
	for _, ref := range refs {
		prefix, pid, ok := parseAPIPID(ref)
		if !ok {
			continue
		}
		switch {
		case prefix == PrefixAlbum:
			out[ref] = albumSeen == nil || albumSeen[pid]
		case itemPrefix(prefix):
			kind, ok := itemKind[pid]
			out[ref] = ok && prefixFitsKind(prefix, kind)
		}
	}
	return out, nil
}

// dropRendition lets an entry's stored picture go once its row no longer
// names one: the files landed or are gone. Whatever reference the
// writer read, since a fill may have stored one after that read.
func (l *Ingest) dropRendition(id string) {
	k, ok := entryCoverKey(id)
	if ok && l.candidateCovers.state(k).stored {
		l.candidateCovers.dropEntryPicture(id)
	}
}

// fillEntryPictures reads the pictures of entries opened with a pending
// reference, one fill at a time, and sends one review marker for each
// uploader whose entries gained one.
func (l *Ingest) fillEntryPictures(ctx context.Context, ids []string) {
	if len(ids) == 0 {
		return
	}
	l.pictureFillMu.Lock()
	defer l.pictureFillMu.Unlock()
	l.fillPictures(ctx, ids)
}

// fillLeftPictures reads, off the start, the pictures of the entries an
// earlier process opened and stopped before reading. The fill's lock is
// taken here and handed to it, so any later fill goes after it.
func (l *Ingest) fillLeftPictures() {
	ids, err := l.db.ReviewEntriesWithArt(l.procCtx, artRefPending)
	if err != nil {
		l.log.Warn("listing the review entries whose pictures a stop left", "err", err)
		return
	}
	if len(ids) == 0 {
		return
	}
	l.pictureFillMu.Lock()
	if !l.workers.GoOnce(l.procCtx, "entry-pictures", func(ctx context.Context) error {
		defer l.pictureFillMu.Unlock()
		l.fillPictures(ctx, ids)
		return nil
	}) {
		l.pictureFillMu.Unlock()
	}
}

// fillPictures is fillEntryPictures with pictureFillMu held.
func (l *Ingest) fillPictures(ctx context.Context, ids []string) {
	filled := map[string]wdb.ReviewEntry{}
	var uploaders []string
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		e, ok := l.fillEntryPicture(ctx, id)
		if !ok {
			continue
		}
		if _, seen := filled[e.UploadedBy]; !seen {
			uploaders = append(uploaders, e.UploadedBy)
		}
		filled[e.UploadedBy] = e
	}
	for _, by := range uploaders {
		e := filled[by]
		l.notifyReview(ctx, e.ID, by, e.Origin, reviewNoJoin)
	}
}

// fillEntryPicture gives an entry whose reference is still pending the
// picture its staged files carry, while it is an import still pending or
// skipped, else none. The rendition is stored before the swap that names
// it and dropped again where a landing or a discard wrote the reference
// first. It reports whether the entry gained a picture.
func (l *Ingest) fillEntryPicture(ctx context.Context, id string) (wdb.ReviewEntry, bool) {
	e, err := l.db.ReviewEntryByID(ctx, id)
	if err != nil || e.ArtRef != artRefPending {
		return e, false
	}
	ref := ""
	var payload reviewPayload
	if e.Kind == reviewKindImport && (e.Status == reviewPending || e.Status == reviewSkipped) &&
		json.Unmarshal([]byte(e.Payload), &payload) == nil {
		ref = l.openingArtRef(ctx, &e, payload.Tracks)
	}
	if l.pictureFillHook != nil {
		l.pictureFillHook(id)
	}
	swapped, err := l.db.SwapReviewEntryArt(ctx, id, artRefPending, ref)
	if err != nil && ctx.Err() == nil {
		l.log.Warn("recording a review entry's picture", "entry", id, "err", err)
	}
	if !swapped {
		if _, ok := renditionHash(ref); ok {
			l.dropRendition(id)
		}
		return e, false
	}
	return e, ref != ""
}

// ReviewEntryArt answers the rendition of the picture an entry's staged
// files carry, for a caller who may read the entry. An entry the caller
// may not read, one whose files carry no picture or whose picture is not
// read yet, and one whose files are in the library (its art is then its
// first item's) are not found. It never opens a staged file.
func (l *Ingest) ReviewEntryArt(ctx context.Context, uc *UserCtx, entryID string) (ReviewArtDTO, error) {
	e, err := l.reviewEntryForCaller(ctx, uc, entryID)
	if err != nil {
		return ReviewArtDTO{}, err
	}
	if _, ok := renditionHash(e.ArtRef); !ok {
		return ReviewArtDTO{}, errNotFound("no picture held for the review entry")
	}
	k, ok := entryCoverKey(e.ID)
	if !ok {
		return ReviewArtDTO{}, errNotFound("no picture held for the review entry")
	}
	data, hash, format, ok := l.candidateCovers.thumb(k)
	if !ok {
		return ReviewArtDTO{}, errNotFound("no picture held for the review entry")
	}
	return ReviewArtDTO{Bytes: data, Hash: hash, Format: format}, nil
}
