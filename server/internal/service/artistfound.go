package service

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/read"
)

// reviewFoundDoc is what the nightly pass had found for an artist as an approval began
// that takes songs off them or gives them an id: the id, where Guess says that it is
// the pass's, and the pictures fetched by the name and the id. The catalog drops the
// pictures with either, and the whole artist with the last song. They are kept with the
// entry's covers, by their hashes, for the undo to give back to who has the name again.
type reviewFoundDoc struct {
	Name     string             `json:"name"`
	ID       string             `json:"id,omitempty"`
	Guess    *reviewAttribution `json:"guess,omitempty"`
	Pictures []reviewPictureDoc `json:"pictures,omitempty"`
}

type reviewPictureDoc struct {
	Role      model.ArtRole `json:"role"`
	Hash      string        `json:"hash"`
	Format    string        `json:"format,omitempty"`
	Provider  string        `json:"provider,omitempty"`
	SourceURL string        `json:"sourceUrl,omitempty"`
	// Entry is whose folder has the bytes, "" while only memory does.
	Entry string `json:"entry,omitempty"`
	raw   []byte
}

func (d reviewFoundDoc) named(name string) bool {
	return identity.NameKey(d.Name) == identity.NameKey(name)
}

// foundFor reads what the nightly pass has found for an artist: its guess at the id, and
// the pictures in the roles no pin holds, which are those that go. A picture that cannot
// be read comes again with the pass. ok is false where it found nothing.
func (l *Ingest) foundFor(ctx context.Context, artist model.PID) (found reviewFoundDoc, ok bool, err error) {
	info, err := l.lib.EntityByPID(ctx, read.EntityArtist, artist)
	if err != nil {
		return found, false, classify(err)
	}
	facts, err := l.entityFacts(ctx, model.MergeArtist, artist)
	if err != nil {
		return found, false, err
	}
	found = reviewFoundDoc{Name: info.Name, ID: info.MBID}
	if id := facts["mbid"]; id.Value != "" && id.found() {
		found.Guess = &reviewAttribution{Source: id.Source, Provider: id.Provider}
	}
	ref := model.EntityRef{Type: model.ArtArtist, PID: artist}
	roles, err := l.lib.ArtRoles(ctx, ref)
	if err != nil {
		return found, false, classify(err)
	}
	for _, r := range roles {
		if r.SourceHash == "" || r.Source != model.SourceEnrichment || r.Locked {
			continue
		}
		blob, err := l.lib.ResolveArt(ctx, ref, r.Role, 0)
		if err != nil || blob.SourceHash != r.SourceHash {
			l.log.Warn("reading an artist's picture", "artist", artist, "role", r.Role, "err", err)
			continue
		}
		found.Pictures = append(found.Pictures, reviewPictureDoc{Role: r.Role, Hash: r.SourceHash,
			Format: blob.Format, Provider: r.Provider, SourceURL: r.SourceURL, raw: blob.Bytes})
	}
	return found, found.Guess != nil || len(found.Pictures) > 0, nil
}

// keepFound keeps what the pass had found for an artist in an entry's snapshot and
// folder, ahead of the write that takes it. What an earlier attempt kept stays.
func (l *Ingest) keepFound(entryID string, snap *reviewSnapshot, found reviewFoundDoc) {
	i := slices.IndexFunc(snap.Found, func(d reviewFoundDoc) bool { return d.named(found.Name) && strings.EqualFold(d.ID, found.ID) })
	if i < 0 {
		i = len(snap.Found)
		snap.Found = append(snap.Found, reviewFoundDoc{Name: found.Name, ID: found.ID, Guess: found.Guess})
	}
	for _, p := range found.Pictures {
		if slices.ContainsFunc(snap.Found[i].Pictures, func(k reviewPictureDoc) bool { return k.Role == p.Role }) {
			continue
		}
		from := p
		p.Entry, p.raw = entryID, nil
		if err := l.keepPicture(from, l.keptPicturePath(p)); err != nil {
			l.log.Warn("keeping an artist's picture for an undo", "entry", entryID, "artist", found.Name, "err", err)
			continue
		}
		snap.Found[i].Pictures = append(snap.Found[i].Pictures, p)
	}
}

// keepPicture puts a picture's bytes at path. Those another entry keeps are shared with
// it, where the disk can, and last until neither does.
func (l *Ingest) keepPicture(p reviewPictureDoc, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw := p.raw
	if raw == nil {
		err := os.Link(l.keptPicturePath(p), path)
		if err == nil || errors.Is(err, fs.ErrExist) {
			return nil
		}
		if raw, err = os.ReadFile(l.keptPicturePath(p)); err != nil {
			return err
		}
	}
	return writeFileCrashSafe(path, raw, 0o600)
}

// keepFoundOf is keepFound of artists as they stand. One that cannot be read costs the
// undo what the next pass finds again.
func (l *Ingest) keepFoundOf(ctx context.Context, entryID string, snap *reviewSnapshot, artists ...model.PID) {
	for _, artist := range artists {
		found, ok, err := l.foundFor(ctx, artist)
		if err != nil {
			l.log.Warn("keeping what was found for an artist", "entry", entryID, "artist", artist, "err", err)
		} else if ok {
			l.keepFound(entryID, snap, found)
		}
	}
}

func (l *Ingest) keptPicturePath(p reviewPictureDoc) string {
	return filepath.Join(l.reviewCoverDir, p.Entry, p.Hash)
}

// withBytes is found with the bytes of its pictures read, less those that cannot be.
func (l *Ingest) withBytes(found reviewFoundDoc) reviewFoundDoc {
	pictures := found.Pictures
	found.Pictures = nil
	for _, p := range pictures {
		if p.raw == nil {
			raw, err := os.ReadFile(l.keptPicturePath(p))
			if err != nil {
				l.log.Warn("reading an artist's picture kept for an undo", "entry", p.Entry, "artist", found.Name, "err", err)
				continue
			}
			p.raw = raw
		}
		found.Pictures = append(found.Pictures, p)
	}
	return found
}

// creditedBy is the artists items credit, as performers and as album artists. An item
// that is gone credits nobody.
func (l *Ingest) creditedBy(ctx context.Context, items []model.PID) ([]model.PID, error) {
	artists := map[model.PID]bool{}
	for _, item := range items {
		credits, err := l.lib.Credits(ctx, item)
		if KindOf(classify(err)) == KindNotFound {
			continue
		}
		if err != nil {
			return nil, classify(err)
		}
		for _, c := range credits {
			if (c.Role == model.RoleArtist || c.Role == model.RoleAlbumArtist) && c.ArtistPID != "" {
				artists[c.ArtistPID] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(artists)), nil
}

// foundStays gives the artists items credit, once an approval has given its ids, the
// pictures it found fetched by the id they have now: the catalog dropped those with the
// name, where the approval only spelled it another way.
func (l *Ingest) foundStays(ctx context.Context, snap *reviewSnapshot, items []model.PID) error {
	if !slices.ContainsFunc(snap.Found, func(d reviewFoundDoc) bool { return d.ID != "" && len(d.Pictures) > 0 }) {
		return nil
	}
	artists, err := l.creditedBy(ctx, items)
	if err != nil {
		return err
	}
	for _, artist := range artists {
		info, err := l.lib.EntityByPID(ctx, read.EntityArtist, artist)
		if err != nil {
			return classify(err)
		}
		for _, d := range snap.Found {
			if d.ID != "" && strings.EqualFold(d.ID, info.MBID) {
				if err := l.picturesBack(ctx, artist, l.withBytes(d)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// foundBack gives each of artists, once an undo is through, what the pass had found for
// the name: its guess where they have come back with no id at all, and the pictures
// where they have the id those were fetched by, in the roles that have none. An id that
// another of artists keeps from an approval is another spelling's of the same one, and
// the pictures are of both.
func (l *Ingest) foundBack(ctx context.Context, artists []model.PID, found []reviewFoundDoc) error {
	for _, artist := range artists {
		info, err := l.lib.EntityByPID(ctx, read.EntityArtist, artist)
		if KindOf(classify(err)) == KindNotFound {
			continue
		}
		if err != nil {
			return classify(err)
		}
		for _, d := range found {
			if !d.named(info.Name) {
				continue
			}
			shared := false
			if info.MBID == "" && d.Guess != nil {
				var held bool
				if info.MBID, held, err = l.guessOnce(ctx, artist, d); err != nil {
					return err
				}
				if held {
					if shared, err = l.approvedAmong(ctx, artists, d.ID); err != nil {
						return err
					}
				}
			}
			if shared || strings.EqualFold(info.MBID, d.ID) {
				if err := l.picturesBack(ctx, artist, l.withBytes(d)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// guessOnce gives an artist with no id the one the pass had found, and answers what the
// artist has then. One somebody cleared stays clear, and one another artist has by now,
// held, is that one's. The row of a clear an undo made and was stopped after names the
// files, and is nobody's.
func (l *Ingest) guessOnce(ctx context.Context, artist model.PID, d reviewFoundDoc) (id string, held bool, err error) {
	facts, err := l.entityFacts(ctx, model.MergeArtist, artist)
	if err != nil {
		return "", false, err
	}
	if !facts["mbid"].stated() {
		return "", false, nil
	}
	held, err = l.editFacts(ctx, model.MergeArtist, artist, map[string]string{"mbid": d.ID}, entityEditAs(d.Guess.Source, d.Guess.Provider, false, false))
	if err = classify(err); held || err != nil && catalogRefuses(err) {
		return "", held, nil
	} else if err != nil {
		return "", false, err
	}
	return d.ID, false, nil
}

// approvedAmong reports whether one of artists has an id from an approval.
func (l *Ingest) approvedAmong(ctx context.Context, artists []model.PID, id string) (bool, error) {
	for _, artist := range artists {
		facts, err := l.entityFacts(ctx, model.MergeArtist, artist)
		if KindOf(err) == KindNotFound {
			continue
		}
		if err != nil {
			return false, err
		}
		if f := facts["mbid"]; strings.EqualFold(f.Value, id) && f.approvals() {
			return true, nil
		}
	}
	return false, nil
}

// picturesBack puts pictures fetched for an artist in the roles that have none and no pin.
func (l *Ingest) picturesBack(ctx context.Context, artist model.PID, found reviewFoundDoc) error {
	roles, err := l.lib.ArtRoles(ctx, model.EntityRef{Type: model.ArtArtist, PID: artist})
	if err != nil {
		return classify(err)
	}
	for _, p := range found.Pictures {
		if slices.ContainsFunc(roles, func(r model.ArtRoleInfo) bool { return r.Role == p.Role && (r.SourceHash != "" || r.Locked) }) {
			continue
		}
		err := classify(l.lib.SetEntityArt(ctx, model.ArtArtist, artist, p.Role, p.raw, waxbin.ArtEditOptions{
			Lock: model.LockOff, Source: model.SourceEnrichment, Provider: p.Provider, SourceURL: p.SourceURL, Format: p.Format}))
		if err != nil && !catalogRefuses(err) {
			return err
		} else if err != nil {
			l.log.Warn("giving an artist's picture back", "artist", artist, "role", p.Role, "err", err)
		}
	}
	return nil
}
