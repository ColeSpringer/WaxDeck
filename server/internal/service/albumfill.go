package service

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"

	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

// AlbumFillDTO is what filling an album in from its release did: the fields
// it wrote, in the order the answer lists them, or why it wrote none.
type AlbumFillDTO struct {
	Filled                     []string
	Unanswered, UnknownRelease bool
	// CreditsUnanswered says that MusicBrainz did not answer for the tracks'
	// genres and credits, the rest being filled in.
	CreditsUnanswered bool
	Failures          []WriteBackFailureDTO
}

// albumFillLookup bounds a fill's one lookup. MusicBrainz is asked at a
// pace, and an identification may be ahead.
const albumFillLookup = 20 * time.Second

// albumFillFields is what a fill may write, in the order it is answered.
var albumFillFields = []string{"barcode", "label", "catalog_number", "media", "country", "track_total", "disc_total", "genre", "credits"}

// FillAlbum looks up the release an album's id names and writes what the
// album and its tracks lack of it, and what MusicBrainz gave them before
// that this release has otherwise, as an earlier id's. It clears nothing,
// and changes nothing a person set or locked nor a value from the files or
// another provider. A second lookup gives its tracks the credits and genres
// they lack, as an approval's worker does. A release group is an
// administrator's, so its type is left. A lookup that fails or runs late, and
// an id MusicBrainz does not know, write nothing. A server with matching off
// refuses.
func (l *Ingest) FillAlbum(ctx context.Context, apiAlbumPID string, writeBack bool) (AlbumFillDTO, error) {
	if l.releases == nil {
		return AlbumFillDTO{}, &Error{Kind: KindFeature, Msg: "matching is off on this server, so it looks no release up",
			Params: map[string]string{"feature": "matching"}}
	}
	prefix, album, ok := parseAPIPID(apiAlbumPID)
	if !ok || prefix != PrefixAlbum {
		return AlbumFillDTO{}, errNotFound("no album with pid " + apiAlbumPID)
	}
	if writeBack {
		if err := l.Settings.CheckWritable(ctx, ""); err != nil {
			return AlbumFillDTO{}, err
		}
	}
	facts, err := l.entityFacts(ctx, model.MergeAlbum, album)
	if err != nil {
		return AlbumFillDTO{}, entityMiss(err, "album", apiAlbumPID)
	}
	id := facts["mbid"].Value
	if id == "" {
		return AlbumFillDTO{}, &Error{Kind: KindConflict, Msg: "the album has no MusicBrainz release ID to fill it in from"}
	}
	release, err := l.lookUpRelease(providers.WithUrgency(ctx), id)
	switch {
	case err != nil:
		l.log.Info("filling an album in: MusicBrainz did not answer", "album", apiAlbumPID, "release", id, "err", err)
		return AlbumFillDTO{Unanswered: true}, nil
	case release == nil:
		return AlbumFillDTO{UnknownRelease: true}, nil
	}

	// Read again: the lookup may have taken a while.
	if facts, err = l.entityFacts(ctx, model.MergeAlbum, album); err != nil {
		return AlbumFillDTO{}, entityMiss(err, "album", apiAlbumPID)
	}
	if facts["mbid"].Value != id {
		return AlbumFillDTO{}, &Error{Kind: KindConflict, Msg: "the album's release ID changed while MusicBrainz was asked, so nothing was filled in"}
	}
	var out AlbumFillDTO
	doc := releaseDoc(release)
	want, refused := releaseFacts(model.MergeAlbum, &doc)
	delete(want, "mbid")
	for _, r := range refused {
		l.log.Info("filling an album in: a value MusicBrainz has is no valid one", "album", apiAlbumPID, "field", r.field, "value", r.value)
	}
	filled := map[string]bool{}
	fields := map[string]string{}
	for field, v := range want {
		if facts[field].takes(field, v, reachFill) {
			fields[field], filled[field] = v, true
		}
	}
	if len(fields) > 0 {
		_, err := l.editFacts(ctx, model.MergeAlbum, album, fields, entityEditAs(model.SourceEnrichment, reviewMatchProvider, true, writeBack))
		if wbe, ok := errors.AsType[*waxbin.WriteBackError](err); ok {
			out.Failures = append(out.Failures, writeBackFailures(wbe)...)
		} else if err != nil {
			return AlbumFillDTO{}, classify(err)
		}
	}
	failures, err := l.fillTotals(ctx, album, release, writeBack, filled)
	if err != nil {
		return AlbumFillDTO{}, err
	}
	out.Failures = append(out.Failures, failures...)
	if failures, out.CreditsUnanswered, err = l.fillCredits(ctx, album, id, release, writeBack, filled); err != nil {
		return AlbumFillDTO{}, err
	}
	out.Failures = append(out.Failures, failures...)
	for _, field := range albumFillFields {
		if filled[field] {
			out.Filled = append(out.Filled, field)
		}
	}
	return out, nil
}

// lookUpRelease asks MusicBrainz for a release within the fill's bound; nil
// for one it does not have.
func (l *Ingest) lookUpRelease(ctx context.Context, id string) (*match.Release, error) {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(l.fillLookupBound, albumFillLookup))
	defer cancel()
	return l.releases.ReleaseByMBID(ctx, id)
}

// fillCredits gives the album's tracks the genres and credits of release they
// lack, each those of its recording, or of the one at its disc and number. It
// notes in filled which of the two any track took and answers the files that
// did not take them. id is the album's own, which release has another one than
// where MusicBrainz merged the two. A lookup that fails gives none, unanswered.
func (l *Ingest) fillCredits(ctx context.Context, album model.PID, id string, release *match.Release, writeBack bool, filled map[string]bool) (failures []WriteBackFailureDTO, unanswered bool, err error) {
	if l.releaseCredits == nil {
		return nil, false, nil
	}
	lookup, cancel := context.WithTimeout(providers.WithUrgency(ctx), cmp.Or(l.fillLookupBound, albumFillLookup))
	defer cancel()
	credits, err := l.releaseCredits(lookup, release.MBID)
	if err != nil {
		l.log.Info("filling an album in: MusicBrainz did not answer for its credits", "album", album, "release", release.MBID, "err", err)
		return nil, true, nil
	}
	tracks, err := l.albumTracks(ctx, album, 200)
	if err != nil {
		return nil, false, err
	}
	late := map[model.PID]lateCredits{}
	for _, it := range tracks {
		// Moved off the release while it was asked for, or without a file.
		if it.AlbumMBID != id || len(it.Path) == 0 {
			continue
		}
		rec, ok := credits[it.MBID]
		if disc := discOn(it, release); !ok {
			for _, t := range release.Tracks {
				if t.Disc == disc && t.Position == it.TrackNo {
					rec = credits[t.RecordingMBID]
				}
			}
		}
		c, err := l.lateFor(ctx, it, rec)
		if err != nil {
			l.log.Info("filling an album in: a track takes no credits or genre", "item", it.PID, "err", err)
			continue
		}
		late[it.PID] = c
		filled["genre"] = filled["genre"] || c.genre != ""
		filled["credits"] = filled["credits"] || len(c.roles) > 0
	}
	refused, err := l.writeLate(ctx, late, writeBack)
	for _, wbe := range refused {
		failures = append(failures, writeBackFailures(wbe)...)
	}
	return failures, false, err
}

// discOn is the disc of release a track is on: the one its number names, or
// the only one.
func discOn(it *model.ItemView, release *match.Release) int {
	if it.DiscNo == 0 && release.Media == 1 && len(release.Tracks) > 0 {
		return release.Tracks[0].Disc
	}
	return it.DiscNo
}

// fillTotals writes the album's tracks' totals from release in one batch,
// noting in filled which of the two any track took, and answers the files
// that did not take them. A track is on the disc its number names, or on
// the only one, and takes no total its own number has passed.
func (l *Ingest) fillTotals(ctx context.Context, album model.PID, release *match.Release, writeBack bool, filled map[string]bool) ([]WriteBackFailureDTO, error) {
	perDisc := map[int]int{}
	for _, t := range release.Tracks {
		perDisc[t.Disc] = t.TrackTotal
	}
	tracks, err := l.albumTracks(ctx, album, 200)
	if err != nil {
		return nil, err
	}
	var batch []model.ItemFieldEdit
	var pids []model.PID
	for _, it := range tracks {
		disc := discOn(it, release)
		want := map[string]int{"disc_total": discTotal(disc, release.Media)}
		if total := perDisc[disc]; it.TrackNo <= total {
			want["track_total"] = total
		}
		have := map[string]int{"disc_total": it.DiscTotal, "track_total": it.TrackTotal}
		for field, total := range want {
			if total == 0 || total == have[field] {
				delete(want, field)
			}
		}
		if len(want) == 0 {
			continue
		}
		rows, err := l.itemRowsOf(ctx, it.PID)
		if err != nil {
			return nil, err
		}
		fields := map[string]string{}
		for field, total := range want {
			now := zeroableInt(have[field])
			if !rows.persons(field, now) && (now == "" || rows.approvals(field)) {
				fields[field], filled[field] = zeroableInt(total), true
			}
		}
		if len(fields) > 0 {
			batch = append(batch, model.ItemFieldEdit{ItemPID: it.PID, Fields: fields})
			pids = append(pids, it.PID)
		}
	}
	if len(batch) == 0 {
		return nil, nil
	}
	if err := l.dropLooseHandLocks(ctx, pids); err != nil {
		return nil, err
	}
	res, err := l.lib.EditItemsFields(ctx, batch, waxbin.EditOptions{
		Lock: model.LockOn, Force: true, WriteBack: writeBack,
		Source: model.SourceEnrichment, Provider: reviewMatchProvider,
	})
	if err != nil {
		return nil, classify(err)
	}
	var failures []WriteBackFailureDTO
	for _, pid := range pids {
		if wbe := res.WriteBackErrors[pid]; wbe != nil {
			failures = append(failures, writeBackFailures(wbe)...)
		}
	}
	return failures, nil
}

// albumTracks reads an album's tracks pageSize at a time: trashed ones out,
// missing ones in.
func (l *Ingest) albumTracks(ctx context.Context, album model.PID, pageSize int) ([]*model.ItemView, error) {
	// Over items rather than tracks: a condition on the kind keeps the
	// catalog off its album index.
	q := visibleItems().Where("album_pid", query.OpIs, string(album)).Build()
	var out []*model.ItemView
	for cursor := read.Cursor(""); ; {
		page, err := l.lib.QueryPage(ctx, q, cursor, pageSize, false, "")
		if err != nil {
			return nil, classify(err)
		}
		out = append(out, page.Items...)
		if !page.HasMore {
			return slices.DeleteFunc(out, func(it *model.ItemView) bool { return it.Kind != model.KindTrack }), nil
		}
		cursor = page.Next
	}
}
