package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/colespringer/waxbin/meta"
	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// An entry's picture reference (review_entries.art_ref) is one of: empty
// for none, renditionRefPrefix and the hash of the picture whose
// rendition the cover store keeps under the entry's id while its files
// are staged, or the type-prefixed pid of the first file's item (tr-,
// bk-) once they are in the library, whose art walk answers its album's
// or release group's cover where the file has none: an item outlives
// every album merge.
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
// files give the first one's picture, in plan order, that a rendition can
// be made from, stored under the entry's id ahead of the row naming it.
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
	reader := meta.NewReader()
	for _, doc := range tracks {
		if doc.PID != "" || doc.Path == "" {
			continue
		}
		fm, err := reader.Inspect(ctx, doc.Path)
		if err != nil {
			l.log.Warn("reading a staged file's picture", "entry", e.ID, "file", doc.Path, "err", err)
			continue
		}
		if fm.CoverArt == nil || len(fm.CoverArt.Data) == 0 {
			continue
		}
		hash, err := l.candidateCovers.putEntryPicture(e.ID, fm.CoverArt.Data)
		if errors.Is(err, errCoverUnusable) {
			l.log.Info("passing over a staged file's picture", "entry", e.ID, "file", doc.Path, "err", err)
			continue
		}
		if err != nil {
			l.log.Warn("storing a review entry's picture", "entry", e.ID, "err", err)
			return ""
		}
		return renditionRefPrefix + hash
	}
	return ""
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
// in the library: its first own item's. Files that joined what the
// library held before give none.
func landedArtRef(e *wdb.ReviewEntry, payload *reviewPayload) string {
	own := ownLanded(payload)
	if len(own) == 0 {
		return ""
	}
	return unitArtRef(e.MediaType, own[0])
}

// entryArt is the art an entry reads with: the catalog pid whose cover it
// is ("" for the entry's own rendition) and the version its URL carries,
// both empty for none. A rendition answers while the store holds it, from
// the store's index alone. A catalog reference costs one provenance read
// and stands only where the item's own cover, its album's or its release
// group's answers: an artist's photo or a genre's picture is not the
// unit's.
func (l *Ingest) entryArt(ctx context.Context, e *wdb.ReviewEntry) (pid, hash string) {
	if e.ArtRef == "" || e.ArtRef == artRefPending {
		return "", ""
	}
	if want, ok := renditionHash(e.ArtRef); ok {
		k, ok := entryCoverKey(e.ID)
		if st := l.candidateCovers.state(k); ok && st.stored && st.hash == want {
			return "", want
		}
		return "", ""
	}
	ref, ok := apiArtRef(e.ArtRef)
	if !ok {
		return "", ""
	}
	prov, err := l.lib.ArtProvenance(ctx, ref, model.ArtRoleFront)
	if err != nil || prov == nil || prov.SourceHash == "" {
		return "", ""
	}
	switch prov.Level {
	case model.ArtTrack, model.ArtAlbum, model.ArtReleaseGroup:
		return e.ArtRef, prov.SourceHash
	}
	return "", ""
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
