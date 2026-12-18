package service

import (
	"context"
	"errors"
	"sync"

	"github.com/colespringer/waxdeck/server/internal/providers"
)

// The answers an archive ask's check after its pacing wait gives instead
// of letting the request go.
var (
	errCoverHeld = errors.New("the candidate cover store holds the cover")
	errCoverJoin = errors.New("a fetch of the cover is under way")
)

// coverFetch is one archive request under way for a key. Askers for the
// key that come while it runs wait for its answer instead of asking.
type coverFetch struct {
	done chan struct{}
	// Set before done closes.
	data      []byte
	mediaType string
	err       error
	// gone says the asker's own context ended the request unanswered,
	// which tells a joiner nothing about the archive.
	gone bool
}

// coverArchive asks the Cover Art Archive for candidates' covers, for the
// worker and for approvals alike, through the one paced client, and keeps
// what the archive answers in the cover store. An ask joins one under way
// for the same key only once that one is past its pacing wait, so an
// urgent approval never waits out the worker's place in the queue. Past
// its own wait an ask checks the store and the requests under way again.
type coverArchive struct {
	client ReleaseCovers
	store  *candidateCoverStore

	mu     sync.Mutex
	flight map[coverKey]*coverFetch
	// joinHook runs as an ask joins a request under way, in a test.
	// Nothing in the server sets it.
	joinHook func(coverKey)
}

func newCoverArchive(client ReleaseCovers, store *candidateCoverStore) *coverArchive {
	return &coverArchive{client: client, store: store, flight: map[coverKey]*coverFetch{}}
}

// coverAnswer is what one ask came to.
type coverAnswer struct {
	data      []byte
	mediaType string
	// err is the archive's word: nil with data, providers.ErrNoCover, or a
	// failure. It is the asker's own context's error when that ended it.
	err error
	// kept is the store's refusal of what this ask fetched, nil when it
	// was kept or another ask fetched it.
	kept error
	// held says the store held the key once the pacing wait was over, so
	// nothing was asked.
	held bool
}

// ask fetches k's front, mbid as the candidate names it, or joins the
// request under way for it. urgent takes the archive's next slot ahead of
// the asks that are not. A fetched answer is kept as by writes it.
func (a *coverArchive) ask(ctx context.Context, k coverKey, mbid string, urgent bool, by coverWriter) coverAnswer {
	for {
		a.mu.Lock()
		f := a.flight[k]
		a.mu.Unlock()
		if f == nil {
			var ans coverAnswer
			if f, ans = a.request(ctx, k, mbid, urgent, by); f == nil {
				return ans
			}
		}
		if a.joinHook != nil {
			a.joinHook(k)
		}
		select {
		case <-ctx.Done():
			return coverAnswer{err: ctx.Err()}
		case <-f.done:
		}
		// A request its own asker gave up on is asked again.
		if !f.gone {
			return coverAnswer{data: f.data, mediaType: f.mediaType, err: f.err}
		}
	}
}

// request asks the archive for k, or answers the request under way for k
// that its check found once the pacing wait was over.
func (a *coverArchive) request(ctx context.Context, k coverKey, mbid string, urgent bool, by coverWriter) (*coverFetch, coverAnswer) {
	mine := &coverFetch{done: make(chan struct{})}
	var joined *coverFetch
	registered, answered := false, false
	// Published and out of the flight however the request ends, a panic
	// included, so no later ask waits on it for good. One that never
	// answered sends its joiners to ask again.
	defer func() {
		if !registered {
			return
		}
		if !answered {
			mine.gone = true
		}
		a.mu.Lock()
		delete(a.flight, k)
		a.mu.Unlock()
		close(mine.done)
	}()
	// The archive client runs it on this goroutine, between its wait and
	// its request.
	check := func(context.Context) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if f := a.flight[k]; f != nil {
			joined = f
			return errCoverJoin
		}
		if st := a.store.state(k); st.stored || st.miss {
			return errCoverHeld
		}
		a.flight[k] = mine
		registered = true
		return nil
	}
	actx := providers.WithFetchCheck(ctx, check)
	if urgent {
		actx = providers.WithUrgency(actx)
	}
	fetch := a.client.FrontCover
	if k.kind == coverGroup {
		fetch = a.client.GroupFrontCover
	}
	data, mediaType, err := fetch(actx, mbid)
	switch {
	case errors.Is(err, errCoverJoin):
		return joined, coverAnswer{}
	case errors.Is(err, errCoverHeld):
		return nil, coverAnswer{held: true}
	}
	ans := coverAnswer{data: data, mediaType: mediaType, err: err}
	switch {
	case err == nil:
		_, ans.kept = a.store.putCover(k, data, by)
	case errors.Is(err, providers.ErrNoCover):
		ans.kept = a.store.putMiss(k)
	}
	// Kept before the request leaves the flight, so an ask past its wait
	// always finds the key held or under way.
	mine.data, mine.mediaType, mine.err, mine.gone = data, mediaType, err, err != nil && ctx.Err() != nil
	answered = true
	return nil, ans
}

type autoApplyKey struct{}

// withAutoApply marks ctx as an auto-apply's, whose covers the store
// keeps as background writes.
func withAutoApply(ctx context.Context) context.Context {
	return context.WithValue(ctx, autoApplyKey{}, true)
}

func autoApplying(ctx context.Context) bool {
	auto, _ := ctx.Value(autoApplyKey{}).(bool)
	return auto
}

// cover answers k's front as an approval asks for it: the store's, a
// stored miss under coverMissTTL old as providers.ErrNoCover, else the
// archive's, asked urgently and kept as a person's write, or under an
// auto-apply as a background write, which the cap refuses rather than
// evict what pending entries show. The bytes are answered either way. An
// older miss is no answer: the archive may have the cover by now.
func (a *coverArchive) cover(ctx context.Context, k coverKey, mbid string) ([]byte, string, error) {
	by := coverPerson
	if autoApplying(ctx) {
		by = coverBackground
	}
	for {
		switch st := a.store.state(k); {
		case st.miss && a.store.now().Sub(st.asked) < coverMissTTL:
			return nil, "", providers.ErrNoCover
		case st.miss:
			a.store.forgetMiss(k, coverMissTTL)
		case st.stored:
			// Read as not held when an eviction took it since.
			if data, mediaType, ok := a.store.fetched(k); ok {
				return data, mediaType, nil
			}
		}
		if ans := a.ask(ctx, k, mbid, true, by); !ans.held {
			return ans.data, ans.mediaType, ans.err
		}
	}
}

// storedReleaseCovers is the ReleaseCovers every approval asks, a
// person's decision, a bulk one and an auto-apply alike: the cover store
// first, then the archive urgently, joining a request under way for the
// same cover, and what the archive answers is kept as cover writes it. The
// URLs are the archive client's, which the covers are attributed to.
type storedReleaseCovers struct{ a *coverArchive }

func (s storedReleaseCovers) FrontCover(ctx context.Context, releaseMBID string) ([]byte, string, error) {
	k, ok := releaseCoverKey(releaseMBID)
	if !ok {
		return s.a.client.FrontCover(providers.WithUrgency(ctx), releaseMBID)
	}
	return s.a.cover(ctx, k, releaseMBID)
}

func (s storedReleaseCovers) GroupFrontCover(ctx context.Context, releaseGroupMBID string) ([]byte, string, error) {
	k, ok := groupCoverKey(releaseGroupMBID)
	if !ok {
		return s.a.client.GroupFrontCover(providers.WithUrgency(ctx), releaseGroupMBID)
	}
	return s.a.cover(ctx, k, releaseGroupMBID)
}

func (s storedReleaseCovers) FrontCoverURL(releaseMBID string) string {
	return s.a.client.FrontCoverURL(releaseMBID)
}

func (s storedReleaseCovers) GroupFrontCoverURL(releaseGroupMBID string) string {
	return s.a.client.GroupFrontCoverURL(releaseGroupMBID)
}
