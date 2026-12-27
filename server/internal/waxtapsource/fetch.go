package waxtapsource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/source"
	"github.com/colespringer/waxbin/waxerr"
	waxtap "github.com/colespringer/waxtap/v3"

	"github.com/colespringer/waxdeck/server/internal/sourcetags"
	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// Fetch downloads one video's audio and streams it to w, copying the source's
// highest-quality audio without re-encoding. WaxTap lands the file atomically in
// WorkDir (remuxed to a clean container, with the configured SponsorBlock cut
// and embeds applied), the source tags pass runs best-effort, and the bytes
// are then copied to w through the same tagged hasher WaxBin's HTTP provider
// uses. The temp file is always removed. It is the path a podcast subscription
// takes, so the title stays as delivered.
func (p *Provider) Fetch(ctx context.Context, req source.FetchRequest, w io.Writer) (*source.FetchResult, error) {
	return p.fetch(ctx, req, w, syncsource.FetchOptions{})
}

// FetchWith is Fetch honouring an acquisition's options: a preferred output
// format (empty or "best" copies the source's highest-quality audio; "opus",
// "mp3", "m4a" and "flac" transcode to that container), and for music a
// cleaned title and an Art Track description's artists, album and date.
func (p *Provider) FetchWith(ctx context.Context, req source.FetchRequest, w io.Writer, opts syncsource.FetchOptions) (*source.FetchResult, error) {
	return p.fetch(ctx, req, w, opts)
}

func (p *Provider) fetch(ctx context.Context, req source.FetchRequest, w io.Writer, opts syncsource.FetchOptions) (*source.FetchResult, error) {
	const op = "waxtapsource.Fetch"

	// A FormatCopy remux muxes into the container named by the output path's
	// extension, so pick the extension from the same best-audio row the download
	// will select. The raw YouTube container (Opus-in-WebM) is remuxed, losslessly,
	// into the codec's recognized picture-capable container instead (Ogg-Opus),
	// which both the catalog imports and cover art can be embedded into. A
	// requested transcode names its own container (opus, mp3, m4a, flac).
	v, err := p.tap.Info(ctx, req.URL, waxtap.InfoBasic)
	if err != nil {
		if notAVideo(err) {
			// In WaxDeck's words rather than WaxTap's advice to enumerate.
			return nil, &syncsource.Refusal{Reason: syncsource.ReasonUnsupportedURL, Err: err}
		}
		return nil, err
	}
	tspec, ext := transcodeFor(opts.Format, v.Formats)

	tmp, err := os.CreateTemp(p.cfg.WorkDir, "fetch-*."+ext)
	if err != nil {
		return nil, waxerr.Wrap(waxerr.CodeIO, op, err)
	}
	path := tmp.Name()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(path)
		return nil, waxerr.Wrap(waxerr.CodeIO, op, err)
	}
	defer os.Remove(path)

	var cut *waxtap.CutSpec
	if len(p.categories) > 0 {
		cut = &waxtap.CutSpec{SponsorBlock: p.categories}
	}
	spec := waxtap.ProcessSpec{
		Output:         waxtap.ToFile(path),
		Transcode:      &tspec,
		Cut:            cut,
		EmbedThumbnail: p.cfg.EmbedThumbnail,
		EmbedMetadata:  p.cfg.EmbedMetadata,
		Events:         p.downloadEvents(ctx, req.URL, opts.OnEvent),
	}
	if p.cfg.EmbedThumbnail {
		// Conditional and not unconditional: a cover-art mode without an
		// embed to shape is ErrIncompatibleSpec, which would fail every
		// acquisition rather than shape none of them.
		//
		// No knob beside it, because there is no case for the frame: a
		// thumbnail is a 16:9 frame, or a 4:3 render letterboxing one when
		// the video has no HD thumbnail, and an Art Track's frame pillars
		// its square release art. The crop peels the bars and centers a
		// square, and waxtap embeds the unshaped image when it cannot.
		spec.CoverArt = waxtap.CoverArtSquare
	}
	// Whichever client delivers, the tags are the same: only the WEB one
	// dates a video by itself, and none reads the page's Music card.
	spec.IncludeMetadata = true
	res, err := p.tap.Download(ctx, waxtap.Request{URL: req.URL, FullMetadata: p.cfg.EmbedMetadata, ProcessSpec: spec})
	if err != nil {
		return nil, err
	}

	info, err := os.Stat(path)
	if err != nil {
		return nil, waxerr.Wrap(waxerr.CodeIO, op, err)
	}
	if req.MaxBytes > 0 && info.Size() > req.MaxBytes {
		// Mirrors the shape of WaxBin's HTTP provider over-size refusal.
		return nil, waxerr.New(waxerr.CodeInvalid, op,
			fmt.Sprintf("download from %s exceeds %d-byte limit", req.URL, req.MaxBytes))
	}

	videoID := res.VideoID
	if videoID == "" {
		videoID = v.ID
	}
	// Which door the bytes came through, which the client name cannot
	// say: the watch-page scrape and the player endpoint report the
	// same client and differ in what they need to work. It is the fact
	// that explains a run where one video needed the scrape and its
	// neighbours did not, and it exists only on a delivery, which is
	// why it is logged here and not on the Info path.
	p.log.Info("youtube download delivered", "video", videoID,
		"client", res.Client, "via_watch_page", res.ViaWatchPage)
	// What the download read of the video, its page included, over what the
	// lookup did.
	music := v.Music
	if res.Metadata != nil && res.Metadata.Music != nil {
		music = res.Metadata.Music
	}
	p.stampSourceTags(ctx, path, sourcetags.Source{
		URL: req.URL, ID: videoID, Author: v.Author, Title: v.Title,
		ArtTrack: artTrackOf(music), CardArtists: cardArtists(music), Music: opts.Music,
	})

	f, err := os.Open(path)
	if err != nil {
		return nil, waxerr.Wrap(waxerr.CodeIO, op, err)
	}
	defer f.Close()
	hasher, finalize := identity.StreamHasher()
	n, err := io.Copy(io.MultiWriter(w, hasher), f)
	if err != nil {
		return nil, waxerr.Wrap(waxerr.CodeIO, op, err)
	}
	return &source.FetchResult{
		Bytes:       n,
		ContentHash: finalize(),
		// ext is the container the file was actually muxed into (FormatCopy writes
		// the output path's container), so it names the delivered content exactly.
		ContentType: contentTypeFor(ext, path),
	}, nil
}

// recoveredWarnings are the WaxTap conditions that resolved themselves: the
// delivered audio is still what was asked for, so they are context rather than a
// problem. Everything else, including a code a later WaxTap adds, describes a
// degraded delivery and warns.
var recoveredWarnings = map[waxtap.WarningCode]bool{
	waxtap.WarnSponsorBlockEmpty:  true, // nothing matched, so nothing to cut
	waxtap.WarnURLReResolved:      true, // the signed URL expired and was re-signed
	waxtap.WarnRateLimitedRetried: true,
	waxtap.WarnThrottled:          true,
	waxtap.WarnWebContextRetry:    true, // the attested context was capped; a fresh one worked
	waxtap.WarnSessionRotated:     true, // googlevideo capped the identity; a fresh one worked
	waxtap.WarnInputNote:          true, // a remark about a well-formed file, not damage
}

// warningEvents returns the hook that surfaces a download's non-fatal conditions.
// WaxTap reports them instead of failing, so without this a SponsorBlock outage,
// an untagged embed, or a WaxSeal session googlevideo capped all look exactly like
// a clean acquisition.
//
// It reads the event stream rather than Result.Warnings because the Result only
// carries them on success: waxtap copies the accumulated warnings onto the Result
// when the job finishes, and a failed download has no Result to copy them onto.
// That drops them from the run whose warnings explain the failure, which is the
// one worth reading. Nothing is lost by the switch, since both places waxtap
// records a warning emit the same StageWarning event.
//
// The message tracks the level rather than naming WaxTap's "warning" both times:
// a recovery and a degraded delivery are different events, and anything grouping
// by message text would otherwise read every routine retry as a problem. The code
// attribute is what joins the two back together.
//
// Callbacks run synchronously on the worker, so this stays a log line and ignores
// every other stage.
func (p *Provider) warningEvents(ctx context.Context, url string) func(waxtap.Event) {
	return func(e waxtap.Event) {
		if e.Stage != waxtap.StageWarning || e.Warning == nil {
			return
		}
		level, msg := slog.LevelWarn, "youtube download degraded"
		if recoveredWarnings[e.Warning.Code] {
			level, msg = slog.LevelInfo, "youtube download recovered"
		}
		p.log.Log(ctx, level, msg, "url", url, "code", e.Warning.Code.String(), "detail", e.Warning.Detail)
	}
}

// downloadEvents is a download's event hook: the warnings are logged
// (warningEvents), and onEvent, when set, hears what the download does in
// a fetch's phases.
func (p *Provider) downloadEvents(ctx context.Context, url string, onEvent func(syncsource.FetchEvent)) func(waxtap.Event) {
	warn := p.warningEvents(ctx, url)
	return func(e waxtap.Event) {
		warn(e)
		if onEvent == nil {
			return
		}
		if ev, ok := fetchEventOf(e); ok {
			onEvent(ev)
		}
	}
}

// fetchEventOf is a WaxTap event as a fetch's: the client chain and the
// transfer are downloading, with the transfer's bytes, and every stage
// after it processing, which WaxTap reports only as each begins. A
// warning is activity in the phase at hand. The job's end says nothing
// the fetch's return does not.
func fetchEventOf(e waxtap.Event) (syncsource.FetchEvent, bool) {
	switch e.Stage {
	case waxtap.StageExtracting, waxtap.StageResolving:
		return syncsource.FetchEvent{Phase: syncsource.PhaseDownloading}, true
	case waxtap.StageDownloading:
		return syncsource.FetchEvent{Phase: syncsource.PhaseDownloading, Bytes: e.Bytes, Total: e.Total}, true
	case waxtap.StageWarning:
		return syncsource.FetchEvent{}, true
	case waxtap.StageDone, waxtap.StageFailed, waxtap.StageSkipped:
		return syncsource.FetchEvent{}, false
	}
	return syncsource.FetchEvent{Phase: syncsource.PhaseProcessing}, true
}

// stampSourceTags runs the source tags pass on the downloaded file: the
// provenance tags, and the clean artist, title, album and date where WaxTap
// embedded the video's own. Best effort: a container WaxLabel cannot parse or
// write is logged and the download proceeds as delivered.
func (p *Provider) stampSourceTags(ctx context.Context, path string, src sourcetags.Source) {
	if !p.cfg.EmbedMetadata {
		// Nothing was embedded, so there is nothing to clean.
		src.Author, src.Title, src.ArtTrack, src.CardArtists = "", "", nil, nil
	}
	err := sourcetags.Stamp(ctx, path, src)
	switch {
	case err == nil:
	case errors.Is(err, sourcetags.ErrPostCommit):
		p.log.Warn("source tags written; post-commit step failed", "path", path, "err", err)
	default:
		p.log.Warn("source tags skipped", "path", path, "err", err)
	}
}

// artTrackOf is the Art Track metadata WaxTap read from a video's
// description, nil for any other statement or none.
func artTrackOf(m *waxtap.Music) *sourcetags.ArtTrack {
	if m == nil || m.Source != waxtap.MusicFromDescription {
		return nil
	}
	at := &sourcetags.ArtTrack{Title: m.Title, Artists: m.Artists, Album: m.Album}
	if !m.ReleaseDate.IsZero() {
		at.Released = m.ReleaseDate.Format(time.DateOnly)
	}
	return at
}

// cardArtists is who the Music card on a video's page credits its song to, nil
// for any other statement or none.
func cardArtists(m *waxtap.Music) []string {
	if m == nil || m.Source != waxtap.MusicFromWatchPage {
		return nil
	}
	return m.Artists
}

// transcodeFor maps a caller's format preference to the WaxTap transcode spec
// and the delivered container extension. An empty or unrecognized preference is
// the lossless best-audio copy, whose container the codec decides; a named
// format transcodes into its own recognized, picture-capable container.
func transcodeFor(format string, formats []waxtap.Format) (waxtap.TranscodeSpec, string) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "opus":
		return waxtap.TranscodeSpec{Format: waxtap.FormatOpus}, "opus"
	case "mp3":
		return waxtap.TranscodeSpec{Format: waxtap.FormatMP3}, "mp3"
	case "m4a", "aac":
		return waxtap.TranscodeSpec{Format: waxtap.FormatAAC}, "m4a"
	case "flac":
		return waxtap.TranscodeSpec{Format: waxtap.FormatFLAC}, "flac"
	default:
		return waxtap.TranscodeSpec{Format: waxtap.FormatCopy}, stagingExtension(formats)
	}
}

// stagingExtension chooses the delivered container from the best-audio row the
// download will select (BestAudio with the stereo default under MinimizeLoss,
// mirroring the Download defaults so the extension names the codec the copy
// carries). The container has to satisfy two consumers the raw YouTube container
// does not: the catalog imports only known audio extensions (no .webm/.mka), and
// cover art embeds only into a picture-capable container. So the selected codec
// is remuxed, losslessly, into its recognized picture-capable native container.
// YouTube's best audio is Opus, so Ogg-Opus is the fallback when selection
// cannot name a codec.
func stagingExtension(formats []waxtap.Format) string {
	idx, err := waxtap.BestAudio().WithChannels(waxtap.LayoutStereo).
		Select(formats, waxtap.MinimizeLoss(), waxtap.Target{})
	if err != nil {
		return "opus"
	}
	return containerExtForCodec(formats[idx].Codec, formats[idx].Extension)
}

// containerExtForCodec maps a normalized codec id to the recognized,
// picture-capable container extension WaxDeck stages it in: Opus and Vorbis to
// Ogg, AAC to m4a, MP3 and FLAC to their own. It falls back to the row's native
// extension when that is already a recognized audio container, else to Ogg-Opus.
func containerExtForCodec(codec, native string) string {
	c := strings.ToLower(codec)
	switch {
	case strings.HasPrefix(c, "opus"):
		return "opus"
	case strings.HasPrefix(c, "vorbis"):
		return "ogg"
	// mp4a.40.34 is MP3 carried in an MP4 descriptor, so it is caught before the
	// general mp4a (AAC, any profile) case below.
	case c == "mp4a.40.34", strings.HasPrefix(c, "mp3"):
		return "mp3"
	case strings.HasPrefix(c, "mp4a"), strings.HasPrefix(c, "aac"):
		return "m4a"
	case strings.HasPrefix(c, "flac"):
		return "flac"
	}
	switch strings.ToLower(native) {
	case "m4a", "mp3", "ogg", "oga", "opus", "flac", "aac", "wav", "aiff", "aif":
		return strings.ToLower(native)
	}
	return "opus"
}

// contentTypeFor maps the delivered container to a media type, preferring the
// result's output format extension and falling back to the file extension.
func contentTypeFor(ext, path string) string {
	if ext == "" {
		ext = strings.TrimPrefix(filepath.Ext(path), ".")
	}
	switch strings.ToLower(ext) {
	case "m4a", "mp4", "m4b":
		return "audio/mp4"
	case "aac":
		return "audio/aac"
	case "webm":
		return "audio/webm"
	case "opus":
		return "audio/opus"
	case "ogg", "oga":
		return "audio/ogg"
	case "mp3":
		return "audio/mpeg"
	case "flac":
		return "audio/flac"
	case "mka":
		return "audio/x-matroska"
	default:
		return "application/octet-stream"
	}
}
