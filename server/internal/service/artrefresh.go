package service

import (
	"context"
	"slices"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/read"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

// Fetching an entity's automatic front picture on request: an artist's
// from the enrichment sources, a show's from the address its feed named,
// an album's from whoever is asked for an approved release's cover.
// Nothing is written before the answer is in, so a failure changes
// nothing.

// The outcomes of a fetch, as the contract spells them.
const (
	artRefreshFound      = "found"
	artRefreshNone       = "none"
	artRefreshUnanswered = "unanswered"
)

// artistArtAskTimeout bounds one source's answer, as the catalog's own
// pass bounds it.
const artistArtAskTimeout = 15 * time.Second

// albumArtAskTimeout bounds asking every source for one album's cover.
const albumArtAskTimeout = 60 * time.Second

var errNoArtistArtSource = &Error{Kind: KindUnsupported,
	Msg: "no enabled source serves artist pictures; switch one on under Enrichment in the admin console, " +
		"or set WAXDECK_ARTIST_ART=true, and WAXDECK_FANARTTV_KEY for fanart.tv"}

var errAlbumNoID = &Error{Kind: KindConflict,
	Msg: "the album has no MusicBrainz release or release group id to ask for a cover by"}

// fetchedFront is a picture a source or a feed answered with, and how the
// catalog is to credit it.
type fetchedFront struct {
	raw  []byte
	opts waxbin.ArtEditOptions
}

// ArtRefreshDTO is what a fetch came to: its outcome, and the source that
// gave the picture or did not answer, by its id, empty where there is none
// to name.
type ArtRefreshDTO struct {
	Outcome  string
	Provider string
	// Failures are the files that did not take the picture.
	Failures []WriteBackFailureDTO
}

// frontAsk asks for an entity's front: a picture, or the outcome that says
// why there is none.
type frontAsk func(context.Context, model.PID) (*fetchedFront, ArtRefreshDTO, error)

// RefreshEntityArtwork fetches an album's, an artist's or a podcast show's
// automatic front picture now. Without replace it fills an empty slot
// alone. With it the picture found takes the place of the one there and the
// pin comes off, and with none found the one there stays as it stood.
// writeBack puts an album's into its files too, as an upload's is.
func (l *Editor) RefreshEntityArtwork(ctx context.Context, uc *UserCtx, entityType, apiEntityPID string, replace, writeBack bool) (ArtRefreshDTO, error) {
	ent, _ := artEntityForType(entityType)
	if ent != model.ArtAlbum && ent != model.ArtArtist && ent != model.ArtPodcast {
		return ArtRefreshDTO{}, errInvalid("only an album's, an artist's or a podcast's picture can be fetched")
	}
	pid, err := editorEntityPID(entityType, apiEntityPID)
	if err != nil {
		return ArtRefreshDTO{}, err
	}
	writeBack = writeBack && ent == model.ArtAlbum
	var ask frontAsk
	switch ent {
	case model.ArtAlbum:
		if writeBack {
			if err := l.Settings.CheckWritable(ctx, ""); err != nil {
				return ArtRefreshDTO{}, err
			}
		}
		ask = l.askAlbumFront
	case model.ArtArtist:
		ask = l.Enrichment.askArtistFront
	default:
		if err := l.showArtworkReached(ctx, uc, ent, pid, apiEntityPID); err != nil {
			return ArtRefreshDTO{}, err
		}
		ask = l.Podcasts.askShowFront
	}
	got, err := l.refreshFront(ctx, model.EntityRef{Type: ent, PID: pid}, replace, writeBack, ask)
	if err != nil {
		return ArtRefreshDTO{}, entityMiss(err, entityType, apiEntityPID)
	}
	if ent == model.ArtAlbum && got.Outcome == artRefreshFound {
		l.hastenAlbumCovers(ctx, pid)
	}
	return got, nil
}

// refreshFront is RefreshEntityArtwork over what ask answers for the
// entity.
func (l *Editor) refreshFront(ctx context.Context, ref model.EntityRef, replace, writeBack bool, ask frontAsk) (ArtRefreshDTO, error) {
	kept := ArtRefreshDTO{Outcome: artRefreshFound}
	before, err := l.frontSlot(ctx, ref)
	if err != nil {
		return ArtRefreshDTO{}, err
	}
	if !replace {
		switch {
		case before.SourceHash != "":
			return kept, nil
		case before.Locked:
			return ArtRefreshDTO{}, &Error{Kind: KindLocked, Msg: "the picture is kept empty by its pin"}
		}
	}
	pic, answer, err := ask(ctx, ref.PID)
	if err != nil {
		return ArtRefreshDTO{}, err
	}
	now, err := l.frontSlot(ctx, ref)
	if err != nil {
		return ArtRefreshDTO{}, err
	}
	if now.SourceHash != "" && now.SourceHash != before.SourceHash {
		// Somebody chose another while the source was asked.
		return kept, nil
	}
	if pic == nil {
		if answer.Outcome == artRefreshNone && replace && now.Locked && now.SourceHash == "" {
			// No longer kept empty, it is the next run's to fill.
			if _, err := l.lib.SetArtLock(ctx, ref.Type, ref.PID, model.ArtRoleFront, false, waxbin.LockOptions{}); err != nil {
				return ArtRefreshDTO{}, classify(err)
			}
		}
		return answer, nil
	}
	pic.opts.WriteBack = writeBack
	if replace {
		pic.opts.Lock, pic.opts.Force = model.LockOff, true
	}
	out, err := editOutcomeFromWriteBack(l.lib.SetEntityArt(ctx, ref.Type, ref.PID, model.ArtRoleFront, pic.raw, pic.opts))
	if err != nil {
		return ArtRefreshDTO{}, err
	}
	return ArtRefreshDTO{Outcome: artRefreshFound, Provider: pic.opts.Provider, Failures: out.Failures}, nil
}

// hastenAlbumCovers has the covers approvals owe an album's tracks asked
// for now. What fails here waits for its own time.
func (l *Editor) hastenAlbumCovers(ctx context.Context, album model.PID) {
	tracks, err := l.Ingest.albumTracks(ctx, album, 500)
	if err == nil {
		pids := make([]string, len(tracks))
		for i, it := range tracks {
			pids[i] = string(it.PID)
		}
		err = l.db.HastenOwedLookups(ctx, wdb.OwedCover, pids)
	}
	if err != nil {
		l.log.Warn("artwork: hastening the covers an album's tracks are owed", "album", album, "err", err)
		return
	}
	l.Ingest.coverWakeup()
}

// frontSlot reads an entity's own front slot. One with no SourceHash holds
// no picture, whether or not it is pinned.
func (l *Editor) frontSlot(ctx context.Context, ref model.EntityRef) (model.ArtRoleInfo, error) {
	infos, err := l.lib.ArtRoles(ctx, ref)
	if err != nil {
		return model.ArtRoleInfo{}, classify(err)
	}
	for _, i := range infos {
		if i.Role == model.ArtRoleFront {
			return i, nil
		}
	}
	return model.ArtRoleInfo{}, nil
}

// askAlbumFront asks for the cover of the release an album holds the ids
// of.
func (l *Editor) askAlbumFront(ctx context.Context, album model.PID) (*fetchedFront, ArtRefreshDTO, error) {
	r, err := l.Enrichment.albumRelease(ctx, album)
	if err != nil {
		return nil, ArtRefreshDTO{}, err
	}
	if !r.named() {
		return nil, ArtRefreshDTO{}, errAlbumNoID
	}
	askCtx, cancel := context.WithTimeout(providers.WithUrgency(ctx), albumArtAskTimeout)
	defer cancel()
	pic, failed := l.Enrichment.firstCover(askCtx, l.Ingest.coverSources(r))
	switch {
	case ctx.Err() != nil:
		return nil, ArtRefreshDTO{}, ctx.Err()
	case pic != nil:
		return pic, ArtRefreshDTO{Outcome: artRefreshFound}, nil
	case len(failed) > 0:
		return nil, ArtRefreshDTO{Outcome: artRefreshUnanswered, Provider: failed[0]}, nil
	}
	return nil, ArtRefreshDTO{Outcome: artRefreshNone}, nil
}

// albumRelease is the release an album's own ids name, by the title and
// artist the library has it under. An id that is no MusicBrainz id is left
// out.
func (l *Enrichment) albumRelease(ctx context.Context, album model.PID) (releaseAsk, error) {
	info, err := l.lib.EntityByPID(ctx, read.EntityAlbum, album)
	if err != nil {
		return releaseAsk{}, classify(err)
	}
	r := releaseAsk{barcode: info.Barcode, title: info.Name}
	if isUUID(info.MBID) {
		r.mbid = info.MBID
	}
	if info.ReleaseGroupPID == "" {
		return r, nil
	}
	group, err := l.lib.EntityByPID(ctx, read.EntityReleaseGroup, info.ReleaseGroupPID)
	if err != nil {
		return releaseAsk{}, classify(err)
	}
	if isUUID(group.MBID) {
		r.group = group.MBID
	}
	if group.ArtistPID != "" {
		artist, err := l.lib.EntityByPID(ctx, read.EntityArtist, group.ArtistPID)
		if err != nil {
			return releaseAsk{}, classify(err)
		}
		r.artist = artist.Name
	}
	return r, nil
}

// named reports an ask that holds an id.
func (r releaseAsk) named() bool { return r.mbid != "" || r.group != "" }

// firstCover asks in order until one has a picture, a provider that did not
// answer no second time. failed are those, in the order they were asked.
func (l *Enrichment) firstCover(ctx context.Context, asks []coverAsker) (pic *fetchedFront, failed []string) {
	for _, a := range asks {
		if slices.Contains(failed, a.provider) {
			continue
		}
		pic, err := a.ask(ctx)
		if err == nil && pic != nil {
			return pic, nil
		}
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			continue
		}
		l.log.Warn("enrich: release cover source", "provider", a.provider, "err", err)
		failed = append(failed, a.provider)
		if ctx.Err() != nil {
			break
		}
	}
	return nil, failed
}

// askArtistFront asks the enabled sources of artist pictures about one
// artist, in the administrator's order, until one has a picture. An artist
// whose id was cleared and locked is asked of nobody, as in the catalog's
// pass: the name alone is what found the wrong artist.
func (l *Enrichment) askArtistFront(ctx context.Context, artist model.PID) (*fetchedFront, ArtRefreshDTO, error) {
	ctx = providers.WithUrgency(ctx)
	sources := l.enrichProvidersWith(enrich.CapArtistFront, enrich.TargetArtist)
	if len(sources) == 0 {
		return nil, ArtRefreshDTO{}, errNoArtistArtSource
	}
	info, err := l.lib.EntityByPID(ctx, read.EntityArtist, artist)
	if err != nil {
		return nil, ArtRefreshDTO{}, classify(err)
	}
	if info.MBID == "" {
		rows, err := l.lib.EntityCuration(ctx, model.MergeArtist, artist)
		if err != nil {
			return nil, ArtRefreshDTO{}, classify(err)
		}
		for _, r := range rows {
			if r.Field == "mbid" && r.Locked {
				return nil, ArtRefreshDTO{Outcome: artRefreshNone}, nil
			}
		}
	}
	req := enrich.Request{Type: enrich.TargetArtist, Artist: info.Name, MBID: info.MBID, Force: true}
	answer := ArtRefreshDTO{Outcome: artRefreshNone}
	for _, p := range sources {
		img, err := l.askForFront(ctx, p, req)
		switch {
		case ctx.Err() != nil:
			return nil, ArtRefreshDTO{}, ctx.Err()
		case err != nil:
			l.log.Warn("enrich: artist picture source", "provider", p.Name(), "err", err)
			if answer.Provider == "" {
				answer = ArtRefreshDTO{Outcome: artRefreshUnanswered, Provider: p.Name()}
			}
		case img != nil:
			return &fetchedFront{raw: img.Data, opts: waxbin.ArtEditOptions{
				Source: model.SourceEnrichment, Provider: p.Name(), SourceURL: img.SourceURL, Format: img.Format,
			}}, ArtRefreshDTO{Outcome: artRefreshFound}, nil
		}
	}
	return nil, answer, nil
}

// askForFront is one source's front picture for req, nil for none. One the
// catalog could not store is an error, the next source's to answer.
func (l *Enrichment) askForFront(ctx context.Context, p enrich.Provider, req enrich.Request) (*model.ArtImage, error) {
	ctx, cancel := context.WithTimeout(ctx, artistArtAskTimeout)
	defer cancel()
	cand, err := enrichAsk(ctx, p, req, enrich.CapArtistFront)
	if err != nil || cand == nil {
		return nil, err
	}
	img := cand.Art[model.ArtRoleFront]
	if img == nil || len(img.Data) == 0 {
		img = cand.Cover
	}
	if img == nil || len(img.Data) == 0 {
		return nil, nil
	}
	return img, validateArtworkBytes(img.Data)
}

// askShowFront fetches the image a show's feed names. The address is the
// one the show's last sync recorded: an unchanged feed answers Not
// Modified and never names it again. A YouTube show's image is that of a
// video it listed, and a listing that looked up none newer names none, so
// the newest episode that has one stands in.
func (l *Podcasts) askShowFront(ctx context.Context, show model.PID) (*fetchedFront, ArtRefreshDTO, error) {
	pod, err := l.lib.Podcasts().Get(ctx, show)
	if err != nil {
		return nil, ArtRefreshDTO{}, classify(err)
	}
	image := pod.ImageURL
	if image == "" && pod.SourceType == model.SourceYouTube {
		eps, err := l.lib.Podcasts().Episodes(ctx, show, 0)
		if err != nil {
			return nil, ArtRefreshDTO{}, classify(err)
		}
		for _, ep := range eps {
			if image = ep.ImageURL; image != "" {
				break
			}
		}
		if image == "" {
			return nil, ArtRefreshDTO{Outcome: artRefreshUnanswered}, nil
		}
	}
	if image == "" {
		return nil, ArtRefreshDTO{Outcome: artRefreshNone}, nil
	}
	raw, err := l.fetchShowImage(ctx, pod, image)
	if ctx.Err() != nil {
		return nil, ArtRefreshDTO{}, ctx.Err()
	}
	if err != nil {
		fault := hostFailure(ctx, "service.fetchShowImage", err)
		l.logFeedFailure("fetching a show's picture failed", image, feedReason(fault), fault)
		return nil, ArtRefreshDTO{Outcome: artRefreshUnanswered}, nil
	}
	return &fetchedFront{raw: raw, opts: waxbin.ArtEditOptions{Source: model.SourceFeed, SourceURL: image}}, ArtRefreshDTO{Outcome: artRefreshFound}, nil
}

// fetchShowImage reads an image a show's feed named, with the show's own
// login at its feed's origin, as a sync reads it.
func (l *Podcasts) fetchShowImage(ctx context.Context, pod *model.Podcast, rawURL string) ([]byte, error) {
	login := feedLogin{feedURL: pod.FeedURL}
	if pod.AuthUser != "" {
		pass, err := l.feedSecret(ctx, pod.PID)
		if err != nil {
			return nil, err
		}
		login.user, login.pass = pod.AuthUser, pass
	}
	raw, _, err := l.fetchFeedDocument(ctx, rawURL, login, maxArtworkBytes)
	if err != nil {
		return nil, err
	}
	return raw, validateArtworkBytes(raw)
}
