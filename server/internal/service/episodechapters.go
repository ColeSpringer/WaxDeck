package service

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"
	"github.com/colespringer/waxbin/waxerr"
)

// A streamed episode's chapters are fetched by the catalog the first time a
// reader who may spend its feed opens it, and stored on the episode, so later
// opens, by anyone who sees it, read the catalog. The fetch sits on the
// detail read, so it is bounded here: a short budget, one fetch per episode
// at a time, and a memory of the episodes and hosts that gave nothing lately.

const (
	// chaptersFetchTimeout bounds one fetch.
	chaptersFetchTimeout = 3 * time.Second
	// chaptersMissTTL keeps an episode whose fetch failed or listed none,
	// and a host that did not answer, from being asked on every read.
	chaptersMissTTL = 10 * time.Minute
	// chaptersMissMax bounds the misses kept; past it the soonest to
	// expire goes first.
	chaptersMissMax = 1024
)

// chaptersGuard holds the fetches in flight and the recent misses, in
// memory. The zero value works.
type chaptersGuard struct {
	mu     sync.Mutex
	misses map[string]time.Time // by episode or host key, to expiry
	calls  map[model.PID]chan struct{}
	now    func() time.Time // test seam
	// timeout is a test seam: the fetch budget, zero for chaptersFetchTimeout.
	timeout time.Duration
}

func episodeMissKey(pid model.PID) string { return "episode " + string(pid) }
func hostMissKey(host string) string      { return "host " + strings.ToLower(host) }

func (g *chaptersGuard) clock() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

func (g *chaptersGuard) budget() time.Duration {
	if g.timeout > 0 {
		return g.timeout
	}
	return chaptersFetchTimeout
}

func (g *chaptersGuard) missedLocked(key string) bool {
	exp, ok := g.misses[key]
	if ok && !g.clock().Before(exp) {
		delete(g.misses, key)
		return false
	}
	return ok
}

// miss remembers keys for chaptersMissTTL.
func (g *chaptersGuard) miss(keys ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.misses == nil {
		g.misses = map[string]time.Time{}
	}
	now := g.clock()
	for _, key := range keys {
		if _, ok := g.misses[key]; !ok && len(g.misses) >= chaptersMissMax {
			g.evictLocked(now)
		}
		g.misses[key] = now.Add(chaptersMissTTL)
	}
}

// evictLocked drops the expired misses, and the soonest to expire when that
// frees no room.
func (g *chaptersGuard) evictLocked(now time.Time) {
	var first string
	var firstExp time.Time
	for key, exp := range g.misses {
		if !now.Before(exp) {
			delete(g.misses, key)
			continue
		}
		if first == "" || exp.Before(firstExp) {
			first, firstExp = key, exp
		}
	}
	if len(g.misses) >= chaptersMissMax {
		delete(g.misses, first)
	}
}

// claim answers whether the episode or its host missed lately, else the
// fetch in flight for the episode to wait on, else that the caller leads a
// fetch, which it ends with release.
func (g *chaptersGuard) claim(ep model.PID, host string) (missed bool, wait <-chan struct{}, lead bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.missedLocked(episodeMissKey(ep)) || g.missedLocked(hostMissKey(host)) {
		return true, nil, false
	}
	if call, ok := g.calls[ep]; ok {
		return false, call, false
	}
	if g.calls == nil {
		g.calls = map[model.PID]chan struct{}{}
	}
	g.calls[ep] = make(chan struct{})
	return false, nil, true
}

func (g *chaptersGuard) release(ep model.PID) {
	g.mu.Lock()
	defer g.mu.Unlock()
	close(g.calls[ep])
	delete(g.calls, ep)
}

// fetchedChapters has the catalog fetch and store the chapters of an episode
// that holds none, for the reader userID, and answers what it stored. A
// failure is no chapters: the read that asked has its answer without them.
// A reader who finds a fetch in flight waits for it and reads what it stored.
func (l *Podcasts) fetchedChapters(ctx context.Context, userID string, ep *model.Episode) []ChapterMark {
	target, err := url.Parse(strings.TrimSpace(ep.ChaptersURL))
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return nil
	}
	// A credentialed show's document is fetched on the terms its audio is
	// relayed: for a subscriber, and for no one else.
	pod, err := l.readShow(ctx, ep.PodcastPID)
	if err != nil {
		return nil
	}
	if _, _, err := l.feedCredentials(ctx, userID, pod); err != nil {
		return nil
	}
	missed, wait, lead := l.chapterDocs.claim(ep.PID, target.Host)
	switch {
	case missed:
		return nil
	case !lead:
		select {
		case <-wait:
			return l.storedChapters(ctx, ep.PID)
		case <-ctx.Done():
			return nil
		}
	}
	defer l.chapterDocs.release(ep.PID)

	fetchCtx, cancel := context.WithTimeout(ctx, l.chapterDocs.budget())
	defer cancel()
	fetch := l.lib.Podcasts().FetchChapters
	if l.chaptersFetchHook != nil {
		fetch = l.chaptersFetchHook
	}
	err = fetch(fetchCtx, ep.PID)
	switch {
	case err == nil:
		return l.storedChapters(ctx, ep.PID)
	case ctx.Err() != nil || KindOf(err) == KindMaintenance || l.library.Maintenance():
		// The reader left, or the catalog is away: nothing to remember.
		return nil
	}
	reason := waxerr.ReasonOf(err)
	cause, hostDown := string(reason), reason == source.ReasonTransport
	if errors.Is(fetchCtx.Err(), context.DeadlineExceeded) {
		cause, hostDown = "timeout", true
	} else if cause == "" {
		cause = string(waxerr.CodeOf(err))
	}
	keys := []string{episodeMissKey(ep.PID)}
	if hostDown {
		keys = append(keys, hostMissKey(target.Host))
	}
	l.chapterDocs.miss(keys...)
	// The host and the cause, never the error: its text can repeat the
	// document's address, which can carry the feed's token.
	l.log.Debug("fetching an episode's chapters", "episode", ep.PID, "host", target.Host, "cause", cause)
	return nil
}

// storedChapters reads the chapters the catalog holds for an episode.
func (l *Podcasts) storedChapters(ctx context.Context, pid model.PID) []ChapterMark {
	det, err := l.lib.Podcasts().Episode(ctx, pid)
	if err != nil {
		return nil
	}
	return chapterMarks(det.Chapters)
}

// chapterMarks maps the catalog's chapters onto the service DTO.
func chapterMarks(in []model.Chapter) []ChapterMark {
	var out []ChapterMark
	for i, ch := range in {
		out = append(out, ChapterMark{Index: i, Title: ch.Title, StartMS: ch.StartMS, EndMS: ch.EndMS})
	}
	return out
}
