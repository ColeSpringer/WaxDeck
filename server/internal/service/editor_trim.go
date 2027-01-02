package service

import (
	"context"
	"strings"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/waxerr"

	"github.com/colespringer/waxdeck/server/internal/bridge/flow"
)

// TrimDTO is where in its own file a track starts and ends, in
// milliseconds of the file. An end of 0 is the file's.
type TrimDTO struct {
	StartMS int64
	EndMS   int64
}

// trimRefusals is what the API says for each reason the catalog refuses a
// trim for; it carries the reason too, for a client to word.
var trimRefusals = map[waxerr.Reason]struct {
	kind ErrorKind
	msg  string
}{
	model.ReasonTrimBook:       {KindInvalid, "an audiobook cannot be given a start and an end"},
	model.ReasonTrimEpisode:    {KindInvalid, "a podcast episode cannot be given a start and an end"},
	model.ReasonTrimCueTrack:   {KindInvalid, "the track starts and ends where its cue sheet says"},
	model.ReasonTrimEmpty:      {KindInvalid, "the end has to come after the start"},
	model.ReasonTrimOutside:    {KindInvalid, "the start or the end is not inside the track's file"},
	model.ReasonTrimNoFile:     {KindConflict, "the track has no file to be trimmed in"},
	model.ReasonTrimUnmeasured: {KindConflict, "the length of the track's file is not known"},
}

// SetTrim gives a track a start and an end inside its file, or with both 0
// takes them off. Only the catalog is written, so a read-only library's
// track takes one.
func (l *Editor) SetTrim(ctx context.Context, uc *UserCtx, apiPID string, t TrimDTO) error {
	it, err := l.Grants.getVisibleItem(ctx, uc, apiPID)
	if err != nil {
		return err
	}
	err = l.lib.SetTrim(ctx, it.PID, t.StartMS, t.EndMS)
	if refused := refuseTrim(waxerr.ReasonOf(err), err); refused != nil {
		return refused
	}
	return classify(err)
}

// refuseTrim is the refusal of a trim for reason, nil for no reason there is.
func refuseTrim(reason waxerr.Reason, err error) error {
	r, ok := trimRefusals[reason]
	if !ok {
		return nil
	}
	return &Error{Kind: r.kind, Msg: r.msg, Err: err,
		Params: map[string]string{"reason": strings.ReplaceAll(string(reason), "_", "-")}}
}

// SourceTrimmedTo is an item's stream source as if it were trimmed to t,
// whatever trim it has. Nothing is written, and it is refused what SetTrim
// refuses, which the catalog has no way to ask it without setting one.
func (l *Playback) SourceTrimmedTo(ctx context.Context, uc *UserCtx, apiPID string, t TrimDTO) (flow.Source, error) {
	it, err := l.Grants.getVisibleItem(ctx, uc, apiPID)
	if err != nil {
		return flow.Source{}, err
	}
	switch {
	case it.Kind == model.KindBook:
		return flow.Source{}, refuseTrim(model.ReasonTrimBook, nil)
	case it.Kind == model.KindEpisode:
		return flow.Source{}, refuseTrim(model.ReasonTrimEpisode, nil)
	case it.Virtual:
		return flow.Source{}, refuseTrim(model.ReasonTrimCueTrack, nil)
	case it.FilePID == "" && t != TrimDTO{}:
		return flow.Source{}, refuseTrim(model.ReasonTrimNoFile, nil)
	}
	_, src, f, err := l.streamItem(ctx, apiPID, "")
	if err != nil {
		return flow.Source{}, err
	}
	src = src.Untrimmed()
	if t == (TrimDTO{}) {
		return src, nil
	}
	end := t.EndMS
	if end == 0 {
		end = f.DurationMS
	}
	switch {
	case f.EssenceHash == "" || f.DurationMS <= 0 || f.SampleRate <= 0:
		return flow.Source{}, refuseTrim(model.ReasonTrimUnmeasured, nil)
	case t.StartMS < 0 || t.EndMS < 0 || t.StartMS > f.DurationMS || end > f.DurationMS:
		return flow.Source{}, refuseTrim(model.ReasonTrimOutside, nil)
	case t.StartMS >= end:
		return flow.Source{}, refuseTrim(model.ReasonTrimEmpty, nil)
	case t.StartMS == 0 && end == f.DurationMS:
		return src, nil
	case end == f.DurationMS:
		t.EndMS = 0
	}
	if err := playTrim(&src, f, t.StartMS, t.EndMS); err != nil {
		return flow.Source{}, err
	}
	return src, nil
}
