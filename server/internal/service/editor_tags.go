package service

import (
	"context"
	"strings"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
)

// kindTagRefusal refuses the custom tags that read as what an item is,
// before the catalog does: its own sentence sends a person to an edit
// surface a track does not have.
func kindTagRefusal(kind model.Kind, key string) error {
	switch strings.ToUpper(strings.TrimSpace(key)) {
	case "MEDIATYPE":
		return errInvalid("MEDIATYPE is not a custom tag; an item becomes an audiobook or music by changing its kind")
	case "NARRATOR":
		if kind == model.KindTrack {
			return errInvalid("NARRATOR is not a custom tag; a track becomes an audiobook by changing its kind, and then takes narrator credits")
		}
		return errInvalid("NARRATOR is not a custom tag; edit the narrator credits instead")
	}
	return nil
}

// SetItemTag replaces one custom tag's ordered values. The catalog
// canonicalizes the key and rejects reserved keys it owns through
// another surface.
func (l *Editor) SetItemTag(ctx context.Context, uc *UserCtx, apiPID, key string, values []string, p MetadataEditParams) (TagEditOutcomeDTO, error) {
	res, outcome, err := l.writeItemTags(ctx, uc, apiPID, []model.TagEdit{{Key: key, Values: values}}, 1, waxbin.TagEditOptions{
		Lock: model.LockOf(p.Lock), Force: p.Force, WriteBack: p.WriteBack,
	})
	if err != nil {
		return TagEditOutcomeDTO{}, err
	}
	canon, stored := key, 0
	if len(res.Tags) == 1 {
		canon, stored = res.Tags[0].Key, res.Tags[0].Stored
	}
	return TagEditOutcomeDTO{Key: canon, Stored: stored, Failures: outcome.Failures}, nil
}

// ClearItemTag removes the tag and its lock, from the files too with
// writeBack; the files it could not reach are answered for the commit
// to report, the edit standing either way.
func (l *Editor) ClearItemTag(ctx context.Context, uc *UserCtx, apiPID, key string, p MetadataEditParams) (EditOutcomeDTO, error) {
	_, outcome, err := l.writeItemTags(ctx, uc, apiPID, []model.TagEdit{{Key: key}}, 0, clearTagOpts(p))
	return outcome, err
}

// clearTagOpts are the options a tag removal writes under: forced, its
// lock dropped with it.
func clearTagOpts(p MetadataEditParams) waxbin.TagEditOptions {
	return waxbin.TagEditOptions{Lock: model.LockOff, Force: true, WriteBack: p.WriteBack}
}

// writeItemTags applies edits to an item in one catalog write, each file
// rewritten once with every key. The first typed edits are values a
// person set, refused here by key and size before anything is written.
// A file that could not take the values leaves the edit standing.
func (l *Editor) writeItemTags(ctx context.Context, uc *UserCtx, apiPID string, edits []model.TagEdit, typed int, opts waxbin.TagEditOptions) (waxbin.TagsResult, EditOutcomeDTO, error) {
	it, err := l.Grants.getVisibleItem(ctx, uc, apiPID)
	if err != nil {
		return waxbin.TagsResult{}, EditOutcomeDTO{}, err
	}
	for _, e := range edits[:typed] {
		if err := kindTagRefusal(it.Kind, e.Key); err != nil {
			return waxbin.TagsResult{}, EditOutcomeDTO{}, err
		}
		if len(e.Values) > 100 {
			return waxbin.TagsResult{}, EditOutcomeDTO{}, errInvalid("at most 100 values per tag")
		}
	}
	if opts.WriteBack {
		if err := l.Settings.checkPathWritable(ctx, string(it.Path)); err != nil {
			return waxbin.TagsResult{}, EditOutcomeDTO{}, err
		}
	}
	var res waxbin.TagsResult
	err = pastProviderLocks(opts.Force, func(force bool) (err error) {
		opts.Force = force
		res, err = l.lib.SetItemTags(ctx, it.PID, edits, opts)
		return err
	}, func() error {
		fields := make([]string, 0, len(edits))
		for _, e := range edits {
			key, _ := model.CanonicalTagKey(e.Key)
			fields = append(fields, model.TagLockField(key))
		}
		return l.refuseHeld(ctx, it.PID, fields...)
	})
	outcome, err := editOutcomeFromWriteBack(err)
	if err != nil {
		return waxbin.TagsResult{}, EditOutcomeDTO{}, err
	}
	return res, outcome, nil
}
