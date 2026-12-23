package service

import (
	"context"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/read"
)

// Fetching an entity's automatic front picture on request: an artist's
// from the enrichment sources, a show's from the address its feed named.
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

var errNoArtistArtSource = &Error{Kind: KindUnsupported,
	Msg: "no enabled source serves artist pictures; switch one on under Enrichment in the admin console, " +
		"or set WAXDECK_ARTIST_ART=true, and WAXDECK_FANARTTV_KEY for fanart.tv"}

// fetchedFront is a picture a source or a feed answered with, and how the
// catalog is to credit it.
type fetchedFront struct {
	raw  []byte
	opts waxbin.ArtEditOptions
}

// RefreshEntityArtwork fetches an artist's or a podcast show's automatic
// front picture now. Without replace it fills an empty slot alone. With it
// the picture found takes the place of the one there and the pin comes
// off, and with none found the one there stays as it stood.
func (l *Editor) RefreshEntityArtwork(ctx context.Context, uc *UserCtx, entityType, apiEntityPID string, replace bool) (string, error) {
	ent, _ := artEntityForType(entityType)
	if ent != model.ArtArtist && ent != model.ArtPodcast {
		return "", errInvalid("only an artist's or a podcast's picture can be fetched")
	}
	pid, err := editorEntityPID(entityType, apiEntityPID)
	if err != nil {
		return "", err
	}
	ask := l.Enrichment.askArtistFront
	if ent == model.ArtPodcast {
		if err := l.showArtworkReached(ctx, uc, ent, pid, apiEntityPID); err != nil {
			return "", err
		}
		ask = l.Podcasts.askShowFront
	}
	outcome, err := l.refreshFront(ctx, model.EntityRef{Type: ent, PID: pid}, replace, ask)
	return outcome, entityMiss(err, entityType, apiEntityPID)
}

// refreshFront is RefreshEntityArtwork over what ask answers for the
// entity: a picture, or the outcome that says why there is none.
func (l *Editor) refreshFront(ctx context.Context, ref model.EntityRef, replace bool,
	ask func(context.Context, model.PID) (*fetchedFront, string, error)) (string, error) {
	before, err := l.frontSlot(ctx, ref)
	if err != nil {
		return "", err
	}
	if !replace {
		switch {
		case before.SourceHash != "":
			return artRefreshFound, nil
		case before.Locked:
			return "", &Error{Kind: KindLocked, Msg: "the picture is kept empty by its pin"}
		}
	}
	pic, outcome, err := ask(ctx, ref.PID)
	if err != nil {
		return "", err
	}
	now, err := l.frontSlot(ctx, ref)
	if err != nil {
		return "", err
	}
	if now.SourceHash != "" && now.SourceHash != before.SourceHash {
		// Somebody chose another while the source was asked.
		return artRefreshFound, nil
	}
	if pic == nil {
		if outcome == artRefreshNone && replace && now.Locked && now.SourceHash == "" {
			// No longer kept empty, it is the next run's to fill.
			if _, err := l.lib.SetArtLock(ctx, ref.Type, ref.PID, model.ArtRoleFront, false); err != nil {
				return "", classify(err)
			}
		}
		return outcome, nil
	}
	if replace {
		pic.opts.Lock, pic.opts.Force = model.LockOff, true
	}
	if err := l.lib.SetEntityArt(ctx, ref.Type, ref.PID, model.ArtRoleFront, pic.raw, pic.opts); err != nil {
		return "", classify(err)
	}
	return artRefreshFound, nil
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

// askArtistFront asks the enabled sources of artist pictures about one
// artist, in the administrator's order, until one has a picture. An artist
// whose id was cleared and locked is asked of nobody, as in the catalog's
// pass: the name alone is what found the wrong artist.
func (l *Enrichment) askArtistFront(ctx context.Context, artist model.PID) (*fetchedFront, string, error) {
	sources := l.enrichProvidersWith(enrich.CapArtistFront, enrich.TargetArtist)
	if len(sources) == 0 {
		return nil, "", errNoArtistArtSource
	}
	info, err := l.lib.EntityByPID(ctx, read.EntityArtist, artist)
	if err != nil {
		return nil, "", classify(err)
	}
	if info.MBID == "" {
		rows, err := l.lib.EntityCuration(ctx, model.MergeArtist, artist)
		if err != nil {
			return nil, "", classify(err)
		}
		for _, r := range rows {
			if r.Field == "mbid" && r.Locked {
				return nil, artRefreshNone, nil
			}
		}
	}
	req := enrich.Request{Type: enrich.TargetArtist, Artist: info.Name, MBID: info.MBID, Force: true}
	outcome := artRefreshNone
	for _, p := range sources {
		img, err := l.askForFront(ctx, p, req)
		switch {
		case ctx.Err() != nil:
			return nil, "", ctx.Err()
		case err != nil:
			l.log.Warn("enrich: artist picture source", "provider", p.Name(), "err", err)
			outcome = artRefreshUnanswered
		case img != nil:
			return &fetchedFront{raw: img.Data, opts: waxbin.ArtEditOptions{
				Source: model.SourceEnrichment, Provider: p.Name(), SourceURL: img.SourceURL, Format: img.Format,
			}}, artRefreshFound, nil
		}
	}
	return nil, outcome, nil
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
func (l *Podcasts) askShowFront(ctx context.Context, show model.PID) (*fetchedFront, string, error) {
	pod, err := l.lib.Podcasts().Get(ctx, show)
	if err != nil {
		return nil, "", classify(err)
	}
	image := pod.ImageURL
	if image == "" && pod.SourceType == model.SourceYouTube {
		eps, err := l.lib.Podcasts().Episodes(ctx, show, 0)
		if err != nil {
			return nil, "", classify(err)
		}
		for _, ep := range eps {
			if image = ep.ImageURL; image != "" {
				break
			}
		}
		if image == "" {
			return nil, artRefreshUnanswered, nil
		}
	}
	if image == "" {
		return nil, artRefreshNone, nil
	}
	raw, err := l.fetchShowImage(ctx, pod, image)
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if err != nil {
		fault := hostFailure(ctx, "service.fetchShowImage", err)
		l.logFeedFailure("fetching a show's picture failed", image, feedReason(fault), fault)
		return nil, artRefreshUnanswered, nil
	}
	return &fetchedFront{raw: raw, opts: waxbin.ArtEditOptions{Source: model.SourceFeed, SourceURL: image}}, artRefreshFound, nil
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
