package api

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// fakeBookProvider is a book-metadata enrich provider that returns a fixed
// candidate, for driving the enrichBook provider loop from a test.
type fakeBookProvider struct {
	name string
	cand *enrich.Candidate
}

func (f fakeBookProvider) Name() string                    { return f.name }
func (f fakeBookProvider) Capabilities() enrich.Capability { return enrich.CapBookMeta }
func (f fakeBookProvider) Enrich(context.Context, enrich.Request) (*enrich.Candidate, error) {
	return f.cand, nil
}

// A provider whose only novel value is one WaxBin would reject (a bad-checksum
// ISBN) must not end the enrich pass: enrichBook has to fall through to the next
// provider, which here supplies a valid publisher. Regression guard for the
// skip-refactor that briefly returned early on an all-malformed candidate.
func TestEnrichBookFallsThroughMalformedProvider(t *testing.T) {
	t.Parallel()
	bad := fakeBookProvider{name: "bad", cand: &enrich.Candidate{ISBN: "9780306406158"}}     // valid shape, bad checksum
	good := fakeBookProvider{name: "good", cand: &enrich.Candidate{Publisher: "Beta House"}} // valid, fills the gap
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{bad, good}
	})
	if _, err := fixtures.GenerateBook(h.library); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)

	books := h.items(t, "?mediaType=audiobook")
	if len(books.Items) == 0 {
		t.Fatal("no audiobook scanned")
	}
	book := books.Items[0].Pid

	// Book providers key on an identifier, so the item needs one before
	// enrichBook runs.
	resp := h.patchJSON(t, "/api/v1/items/"+book+"/metadata", map[string]any{
		"fields": map[string]string{"asin": "B000002L5R"},
	})
	wantStatus(t, resp, 200, "set asin")

	resp = h.postJSON(t, "/api/v1/items/"+book+"/enrich", map[string]any{"want": []string{"book"}})
	wantStatus(t, resp, 200, "enrich book")

	// The bad provider ran first and offered only the malformed ISBN; the good
	// provider's publisher lands only if the pass fell through instead of ending.
	if got := h.itemMeta(t, book).Fields["publisher"]; got != "Beta House" {
		t.Fatalf("publisher = %q, want Beta House - enrich did not fall through the malformed provider", got)
	}
}

// captureBookProvider records the request it was asked and answers a
// fixed candidate, for asserting what the enrich pass hands providers.
type captureBookProvider struct {
	seen chan enrich.Request
	cand *enrich.Candidate
}

func (c captureBookProvider) Name() string                    { return "capture" }
func (c captureBookProvider) Capabilities() enrich.Capability { return enrich.CapBookMeta }
func (c captureBookProvider) Enrich(_ context.Context, req enrich.Request) (*enrich.Candidate, error) {
	select {
	case c.seen <- req:
	default:
	}
	return c.cand, nil
}

// An audiobook carrying an ISBN and no ASIN still reaches the book
// providers, and the request hands them the stored ISBN - the seam the
// ISBN-keyed fallbacks (Google Books, Open Library) key their lookups
// on, and the reason the guard reads "ASIN or ISBN" rather than the
// ASIN alone it required before those providers existed.
func TestEnrichBookRunsOnAnISBNAlone(t *testing.T) {
	t.Parallel()
	p := captureBookProvider{
		seen: make(chan enrich.Request, 1),
		cand: &enrich.Candidate{Publisher: "Bridge House"},
	}
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{p}
	})
	if _, err := fixtures.GenerateBook(h.library); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)

	books := h.items(t, "?mediaType=audiobook")
	if len(books.Items) == 0 {
		t.Fatal("no audiobook scanned")
	}
	book := books.Items[0].Pid

	const isbn = "9780306406157"
	resp := h.patchJSON(t, "/api/v1/items/"+book+"/metadata", map[string]any{
		"fields": map[string]string{"isbn": isbn},
	})
	wantStatus(t, resp, 200, "set isbn")

	resp = h.postJSON(t, "/api/v1/items/"+book+"/enrich", map[string]any{"want": []string{"book"}})
	wantStatus(t, resp, 200, "enrich book")

	select {
	case req := <-p.seen:
		if req.ISBN != isbn {
			t.Errorf("provider request ISBN = %q, want the stored one", req.ISBN)
		}
		if req.ASIN != "" {
			t.Errorf("provider request ASIN = %q, want empty", req.ASIN)
		}
	default:
		t.Fatal("the book provider was never asked")
	}
	if got := h.itemMeta(t, book).Fields["publisher"]; got != "Bridge House" {
		t.Errorf("publisher = %q, want the provider's fill", got)
	}
}

// A proposal commit is client-supplied values, so it re-checks the
// identifier precondition the propose half enforces: without this, an
// audiobook no provider could ever have been asked about (no ASIN, no
// ISBN) would still take hand-built fields stamped with a registered
// provider's provenance mark.
func TestEnrichCommitRefusesAnIdentifierlessBook(t *testing.T) {
	t.Parallel()
	p := fakeBookProvider{name: "capture", cand: &enrich.Candidate{Publisher: "Real House"}}
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{p}
	})
	if _, err := fixtures.GenerateBook(h.library); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)

	books := h.items(t, "?mediaType=audiobook")
	if len(books.Items) == 0 {
		t.Fatal("no audiobook scanned")
	}
	book := books.Items[0].Pid

	resp := h.postJSON(t, "/api/v1/items/"+book+"/enrich", map[string]any{
		"want": []string{"book"},
		"proposal": map[string]any{
			"fields": []map[string]any{
				{"name": "publisher", "proposed": "Forged House", "provider": "capture"},
			},
		},
	})
	wantStatus(t, resp, 200, "commit on an identifier-less book")
	if got := h.itemMeta(t, book).Fields["publisher"]; got != "" {
		t.Errorf("publisher = %q, want the identifier-less commit refused", got)
	}
}

// scopedGenreProvider records the want each ask carried, proving the
// propose loops stamp Request.Want rather than leaving it zero - the
// seam that keeps a multi-capability provider (Discogs) from
// downloading a cover on every genre ask. A zero want is the
// everything contract, so an unstamped ask is the failure to catch.
// The catalog's own item pass forces its asks, which keeps them apart.
type scopedGenreProvider struct {
	mu     sync.Mutex
	wants  []enrich.Capability
	passes []enrich.Capability
}

func (s *scopedGenreProvider) Name() string { return "scopey" }
func (s *scopedGenreProvider) Capabilities() enrich.Capability {
	return enrich.CapGenres | enrich.CapCover
}
func (s *scopedGenreProvider) Enrich(_ context.Context, req enrich.Request) (*enrich.Candidate, error) {
	s.mu.Lock()
	if req.Force {
		s.passes = append(s.passes, req.Want)
	} else {
		s.wants = append(s.wants, req.Want)
	}
	s.mu.Unlock()
	return &enrich.Candidate{Genres: []string{"House"}}, nil
}

func TestEnrichStampsTheWantOnTheRequest(t *testing.T) {
	t.Parallel()
	p := &scopedGenreProvider{}
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{p}
	})
	page := h.items(t, "")
	if len(page.Items) == 0 {
		t.Fatal("no items in the demo library")
	}
	pid := page.Items[0].Pid

	resp := h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{"want": []string{"genres"}})
	wantStatus(t, resp, 200, "enrich genres")

	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.wants) != 1 || p.wants[0] != enrich.CapGenres {
		t.Errorf("stamped wants = %v, want one CapGenres ask", p.wants)
	}
	// The ask met the want, so no catalog pass followed it: that pass
	// would walk the item's release group and ask for its front too.
	if len(p.passes) != 0 {
		t.Errorf("a catalog pass asked %v after the want was met", p.passes)
	}
}

// fakeCoverProvider is a cover-art enrich provider returning a fixed image,
// for driving the enrichCover provider loop from a test.
type fakeCoverProvider struct {
	name  string
	cover *model.ArtImage
}

func (f fakeCoverProvider) Name() string                    { return f.name }
func (f fakeCoverProvider) Capabilities() enrich.Capability { return enrich.CapCover }
func (f fakeCoverProvider) Enrich(context.Context, enrich.Request) (*enrich.Candidate, error) {
	return &enrich.Candidate{Cover: f.cover}, nil
}

// A cover the server fetched must not report itself as one a person chose.
// The enrich-now path holds the provider's name one line from the write, and
// this is what keeps it from being thrown away: the stored cover names the
// provider and the URL it came from, which is the difference between "someone
// picked this" and "a service offered it".
func TestEnrichCoverRecordsTheProviderThatSuppliedIt(t *testing.T) {
	t.Parallel()
	const sourceURL = "https://example.invalid/covers/fixture.png"
	p := fakeCoverProvider{name: "fixturecovers", cover: &model.ArtImage{
		Data:        tinyPNG(t),
		Attribution: model.Attribution{SourceURL: sourceURL},
	}}
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{p}
	})
	page := h.items(t, "")
	if len(page.Items) == 0 {
		t.Fatal("no items in the demo library")
	}
	pid := page.Items[0].Pid

	resp := h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{"want": []string{"cover"}})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("enrich cover status = %d", resp.StatusCode)
	}
	res := decode[EnrichItemResult](t, resp)
	if len(res.Applied) == 0 {
		t.Fatalf("nothing applied: applied=%v skipped=%v", res.Applied, res.Skipped)
	}

	art := getArt(t, h, "/api/v1/items/"+pid+"/art", "")
	art.Body.Close()
	if got := art.Header.Get("X-Art-Source"); got != "enrichment" {
		t.Errorf("X-Art-Source = %q, want enrichment - a fetched cover reads as hand-set", got)
	}
	if got := art.Header.Get("X-Art-Provider"); got != p.name {
		t.Errorf("X-Art-Provider = %q, want %q", got, p.name)
	}
	if got := art.Header.Get("X-Art-Source-Url"); got != sourceURL {
		t.Errorf("X-Art-Source-Url = %q, want %q", got, sourceURL)
	}

	// Enrichment forms no pin intent, so the slot it filled stays unpinned
	// and a later hand-set cover replaces it without a force.
	roles := decode[ArtRoles](t, get(t, h.ts, "/api/v1/items/"+pid+"/art-roles", h.token))
	front, ok := roleNamed(roles, "front")
	if !ok {
		t.Fatalf("art-roles missing front: %+v", roles.Roles)
	}
	if front.Locked != nil && *front.Locked {
		t.Error("the enriched cover pinned the slot; enrichment states no lock intent")
	}
}

// The catalog holds item-level art for tracks and books only, so an
// episode cover write is refused whatever the bytes are. The want has to
// say that up front rather than calling every cover provider first: the
// old order fetched a picture over somebody's network, had the store
// refuse it, and reported "no provider hit" - which reads as a lookup
// that missed, and re-fetches on the next request.
func TestEnrichCoverSkipsEpisodesWithoutFetching(t *testing.T) {
	t.Parallel()
	var called int
	p := countingCoverProvider{name: "shouldnotrun", calls: &called}
	h := newPodcastHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{p}
	})
	feed := newFeedServer(t, 1)
	resp := h.postJSON(t, "/api/v1/podcasts", map[string]any{"url": feed.feedURL()})
	if resp.StatusCode != 201 {
		t.Fatalf("subscribe status = %d", resp.StatusCode)
	}
	show := decode[Subscription](t, resp).Show.Pid

	resp = get(t, h.ts, "/api/v1/podcasts/"+show+"/episodes", h.token)
	eps := decode[EpisodePage](t, resp).Items
	if len(eps) == 0 {
		t.Fatal("the feed fixture produced no episodes")
	}

	resp = h.postJSON(t, "/api/v1/items/"+eps[0].Pid+"/enrich", map[string]any{"want": []string{"cover"}})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("enrich status = %d", resp.StatusCode)
	}
	res := decode[EnrichItemResult](t, resp)
	if len(res.Applied) != 0 {
		t.Errorf("applied = %v, want nothing: an episode cannot hold its own cover", res.Applied)
	}
	if len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0], "feed") {
		t.Errorf("skipped = %v, want one reason naming the feed", res.Skipped)
	}
	if called != 0 {
		t.Errorf("cover provider called %d times for an episode; the guard runs before the fetch", called)
	}
}

// countingCoverProvider records whether the cover loop reached it. With
// forced set, the catalog's item pass, which forces, is counted there.
type countingCoverProvider struct {
	name   string
	calls  *int
	forced *int
}

func (f countingCoverProvider) Name() string                    { return f.name }
func (f countingCoverProvider) Capabilities() enrich.Capability { return enrich.CapCover }
func (f countingCoverProvider) Enrich(_ context.Context, req enrich.Request) (*enrich.Candidate, error) {
	if req.Force && f.forced != nil {
		*f.forced++
	} else {
		*f.calls++
	}
	return nil, nil
}

// The preview is a read: it reports exactly what the providers would
// store - proposal rows and the cover bytes - and the item afterwards
// is byte-for-byte what it was before. Passing that same answer back
// as the proposal then lands it, which is the whole preview contract
// exercised end to end.
func TestEnrichPreviewWritesNothingAndItsProposalApplies(t *testing.T) {
	t.Parallel()
	book := fakeBookProvider{name: "bookfacts", cand: &enrich.Candidate{Publisher: "Beta House"}}
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{book}
	})
	if _, err := fixtures.GenerateBook(h.library); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	books := h.items(t, "?mediaType=audiobook")
	if len(books.Items) == 0 {
		t.Fatal("no audiobook scanned")
	}
	pid := books.Items[0].Pid
	resp := h.patchJSON(t, "/api/v1/items/"+pid+"/metadata", map[string]any{
		"fields": map[string]string{"asin": "B000002L5R"}, "lock": false,
	})
	wantStatus(t, resp, 200, "set asin")

	resp = h.postJSON(t, "/api/v1/items/"+pid+"/enrich/preview", map[string]any{"want": []string{"book"}})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("preview status = %d", resp.StatusCode)
	}
	preview := decode[EnrichPreview](t, resp)
	if len(preview.Fields) != 1 || preview.Fields[0].Name != "publisher" ||
		preview.Fields[0].Proposed != "Beta House" || preview.Fields[0].Provider != "bookfacts" {
		t.Fatalf("preview fields = %+v, want one publisher row from bookfacts", preview.Fields)
	}

	// The preview stored nothing: the publisher gap it reported is still a gap.
	if got := h.itemMeta(t, pid).Fields["publisher"]; got != "" {
		t.Fatalf("publisher = %q after a preview; a preview must not write", got)
	}

	// The preview's own answer is the proposal.
	resp = h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{
		"want":     []string{"book"},
		"proposal": map[string]any{"fields": preview.Fields},
	})
	wantStatus(t, resp, 200, "apply")
	if got := h.itemMeta(t, pid).Fields["publisher"]; got != "Beta House" {
		t.Fatalf("publisher = %q after apply, want the previewed proposal committed", got)
	}
}

// An apply that carries a proposal commits it verbatim and fetches
// nothing for it: a fresh fetch could answer differently than the
// preview the user approved. The injected provider counts its calls, and
// the stored cover names the proposal's provider.
func TestEnrichApplyCommitsTheProposalWithoutRefetching(t *testing.T) {
	t.Parallel()
	var called, passAsks int
	p := countingCoverProvider{name: "livecovers", calls: &called, forced: &passAsks}
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{p}
	})
	page := h.items(t, "")
	if len(page.Items) == 0 {
		t.Fatal("no items in the demo library")
	}
	pid := page.Items[0].Pid

	// The proposal names the registered provider - a preview's own answer
	// carries the name of the provider that supplied it - and the counter
	// is what proves the commit stored the bytes without consulting it.
	resp := h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{
		"want": []string{"cover"},
		"proposal": map[string]any{"cover": map[string]any{
			"provider": "livecovers",
			"data":     tinyPNG(t),
			"format":   "png",
		}},
	})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("apply status = %d", resp.StatusCode)
	}
	res := decode[EnrichItemResult](t, resp)
	if !containsString(res.Applied, "cover: livecovers") {
		t.Fatalf("applied = %v, want the proposal's cover committed", res.Applied)
	}
	if called != 0 {
		t.Fatalf("cover provider called %d times on an apply-with-proposal; the commit must not fetch", called)
	}
	// Nor does a catalog pass: the approved cover met the want, and a
	// pass would fill the release group's front with a picture nobody
	// previewed, which the album and its other tracks show.
	if passAsks != 0 {
		t.Errorf("a catalog pass asked the cover provider %d times after the approval", passAsks)
	}
	art := getArt(t, h, "/api/v1/items/"+pid+"/art", "")
	art.Body.Close()
	if got := art.Header.Get("X-Art-Provider"); got != "livecovers" {
		t.Errorf("X-Art-Provider = %q, want the proposal's provider", got)
	}
}

// The commit re-runs the local guards: a field filled between the
// preview and the apply is skipped with the reason, never overwritten.
func TestEnrichApplySkipsWhatFilledSinceThePreview(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{
			fakeBookProvider{name: "stalepreview"},
		}
	})
	page := h.items(t, "")
	if len(page.Items) == 0 {
		t.Fatal("no items in the demo library")
	}
	pid := page.Items[0].Pid
	resp := h.patchJSON(t, "/api/v1/items/"+pid+"/metadata", map[string]any{
		"fields": map[string]string{"genre": "Ambient"}, "lock": false,
	})
	wantStatus(t, resp, 200, "hand-set genre")

	resp = h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{
		"want": []string{"genres"},
		"proposal": map[string]any{"fields": []map[string]any{{
			"name": "genre", "proposed": "Jazz", "provider": "stalepreview",
		}}},
	})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("apply status = %d", resp.StatusCode)
	}
	res := decode[EnrichItemResult](t, resp)
	if !containsString(res.Skipped, "genres: already present") {
		t.Fatalf("skipped = %v, want the already-present guard", res.Skipped)
	}
	if got := h.itemMeta(t, pid).Fields["genre"]; got != "Ambient" {
		t.Fatalf("genre = %q, want the hand-set value kept", got)
	}
}

// A proposal can only carry fields enrichment proposes; anything else
// is a caller error, refused before any write.
func TestEnrichApplyRefusesForeignProposalFields(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	page := h.items(t, "")
	if len(page.Items) == 0 {
		t.Fatal("no items in the demo library")
	}
	resp := h.postJSON(t, "/api/v1/items/"+page.Items[0].Pid+"/enrich", map[string]any{
		"want": []string{"genres"},
		"proposal": map[string]any{"fields": []map[string]any{{
			"name": "title", "proposed": "Renamed", "provider": "sneaky",
		}}},
	})
	defer resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("apply with a title proposal status = %d, want 400", resp.StatusCode)
	}
}

// The whole proposal validates before the first write: a refusal must
// mean nothing landed, not that the valid half landed and the response
// then said 400 as if it had not.
func TestEnrichApplyRefusesTheWholeProposalBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{
			fakeBookProvider{name: "bookfacts"},
		}
	})
	page := h.items(t, "")
	if len(page.Items) == 0 {
		t.Fatal("no items in the demo library")
	}
	pid := page.Items[0].Pid
	resp := h.patchJSON(t, "/api/v1/items/"+pid+"/metadata", map[string]any{
		"fields": map[string]string{"genre": ""}, "lock": false,
	})
	wantStatus(t, resp, 200, "clear genre")

	// A valid genre row rides ahead of the foreign field; committing in
	// row order before validating would land it.
	resp = h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{
		"want": []string{"genres"},
		"proposal": map[string]any{"fields": []map[string]any{
			{"name": "genre", "proposed": "Jazz", "provider": "bookfacts"},
			{"name": "title", "proposed": "Renamed", "provider": "bookfacts"},
		}},
	})
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("mixed proposal status = %d, want 400", resp.StatusCode)
	}
	if got := h.itemMeta(t, pid).Fields["genre"]; got != "" {
		t.Fatalf("genre = %q after a refused proposal; a 400 must mean nothing landed", got)
	}
}

// A proposal only answers the wants beside it, and its providers must
// be registered on the port: the proposal is the preview's own answer
// passed back, so a cover nobody asked for or a name no provider
// carries is refused rather than stored under a false mark.
func TestEnrichApplyRefusesWantMismatchAndForeignProviders(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{
			fakeBookProvider{name: "bookfacts"},
		}
	})
	page := h.items(t, "")
	if len(page.Items) == 0 {
		t.Fatal("no items in the demo library")
	}
	pid := page.Items[0].Pid

	// A cover the request did not want.
	resp := h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{
		"want": []string{"genres"},
		"proposal": map[string]any{"cover": map[string]any{
			"provider": "bookfacts", "data": tinyPNG(t),
		}},
	})
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("unwanted cover status = %d, want 400", resp.StatusCode)
	}

	// A provider this server never registered.
	resp = h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{
		"want": []string{"genres"},
		"proposal": map[string]any{"fields": []map[string]any{{
			"name": "genre", "proposed": "Jazz", "provider": "forged",
		}}},
	})
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("foreign provider status = %d, want 400", resp.StatusCode)
	}

	// Bytes that are not an image are refused whole, not stored as a
	// cover the art surface would then attribute to a provider.
	resp = h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{
		"want": []string{"cover"},
		"proposal": map[string]any{"cover": map[string]any{
			"provider": "bookfacts", "data": []byte("not an image"),
		}},
	})
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("garbage cover status = %d, want 400", resp.StatusCode)
	}
}

// fakeFieldsProvider answers the fields capability on both rungs,
// recording the request so a test can prove the identifiers rode along.
type fakeFieldsProvider struct {
	mu     sync.Mutex
	name   string
	seen   []enrich.Request
	fields map[string]string
}

func (f *fakeFieldsProvider) Name() string {
	if f.name != "" {
		return f.name
	}
	return "factdb"
}
func (f *fakeFieldsProvider) Capabilities() enrich.Capability { return enrich.CapFields }
func (f *fakeFieldsProvider) Enrich(_ context.Context, req enrich.Request) (*enrich.Candidate, error) {
	f.mu.Lock()
	f.seen = append(f.seen, req)
	f.mu.Unlock()
	if req.Type != enrich.TargetRecording {
		return nil, nil
	}
	return &enrich.Candidate{Confidence: 0.7, Fields: f.fields}, nil
}

func (f *fakeFieldsProvider) lastRecording() (enrich.Request, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, v := range slices.Backward(f.seen) {
		if v.Type == enrich.TargetRecording {
			return v, true
		}
	}
	return enrich.Request{}, false
}

// The editor's Fetch offers a track's scalar fields, and the preview
// and commit halves agree: what the sheet showed is what lands.
func TestEnrichItemFillsTrackFields(t *testing.T) {
	t.Parallel()
	p := &fakeFieldsProvider{fields: map[string]string{
		"bpm": "123", "isrc": "GBDUW0000059", "composer": "Bangalter",
		// A key the track fill set does not take: dropped, never
		// written, and never proposed.
		"label": "Virgin",
	}}
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{p}
	})
	page := h.items(t, "?mediaType=music")
	if len(page.Items) == 0 {
		t.Fatal("no music items in the demo library")
	}
	pid := page.Items[0].Pid

	resp := h.postJSON(t, "/api/v1/items/"+pid+"/enrich/preview",
		map[string]any{"want": []string{"fields"}})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("preview track fields status = %d", resp.StatusCode)
	}
	preview := decode[EnrichPreview](t, resp)
	got := map[string]string{}
	for _, f := range preview.Fields {
		got[f.Name] = f.Proposed
		if f.Provider != "factdb" {
			t.Errorf("%s cites provider %q", f.Name, f.Provider)
		}
	}
	if got["bpm"] != "123" || got["isrc"] != "GBDUW0000059" || got["composer"] != "Bangalter" {
		t.Fatalf("preview fields = %v, want the track's own three", got)
	}
	if _, ok := got["label"]; ok {
		t.Errorf("preview offered an album field on the track rung: %v", got)
	}

	resp = h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{
		"want":     []string{"fields"},
		"proposal": map[string]any{"fields": preview.Fields},
	})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("apply track fields status = %d", resp.StatusCode)
	}
	res := decode[EnrichItemResult](t, resp)
	if !containsString(res.Applied, "fields: factdb") {
		t.Fatalf("applied = %v, want the fields edit", res.Applied)
	}
	meta := h.itemMeta(t, pid)
	if meta.Fields["bpm"] != "123" || meta.Fields["isrc"] != "GBDUW0000059" ||
		meta.Fields["composer"] != "Bangalter" {
		t.Fatalf("stored fields = %v", meta.Fields)
	}

	// A second fetch has nothing left to fill, and says so without
	// asking a provider at all - every key in the set is filled, so
	// there is nothing an answer could land.
	asked := len(p.seen)
	resp = h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{
		"want": []string{"fields"},
	})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("second fetch status = %d", resp.StatusCode)
	}
	res = decode[EnrichItemResult](t, resp)
	if !containsString(res.Skipped, "fields: nothing new to fill") {
		t.Fatalf("skipped = %v, want the fill-when-empty guard", res.Skipped)
	}
	if len(p.seen) != asked {
		t.Errorf("a full item still asked %d providers", len(p.seen)-asked)
	}

	// The request carries the identifier the walk keys on. A second
	// track with only its ISRC set is the shape that shows it: something
	// still to fill, and an identifier to ask by.
	if len(page.Items) < 2 {
		t.Fatal("the demo library holds one music item")
	}
	other := page.Items[1].Pid
	resp = h.patchJSON(t, "/api/v1/items/"+other+"/metadata", map[string]any{
		"fields": map[string]string{"isrc": "GBAYE0601498"},
	})
	wantStatus(t, resp, 200, "set isrc")
	resp = h.postJSON(t, "/api/v1/items/"+other+"/enrich/preview",
		map[string]any{"want": []string{"fields"}})
	wantStatus(t, resp, 200, "preview the second track")

	req, ok := p.lastRecording()
	if !ok {
		t.Fatal("the provider was never asked about a recording")
	}
	if req.ISRC != "GBAYE0601498" {
		t.Errorf("request ISRC = %q, want the stored one", req.ISRC)
	}
	if req.Title == "" || req.Artist == "" {
		t.Errorf("request = %+v, want the track's names for a text match", req)
	}
}

// The fields want is a track's. Asking for it on an audiobook is
// refused with the reason rather than silently filling nothing.
func TestEnrichItemRefusesFieldsForABook(t *testing.T) {
	t.Parallel()
	p := &fakeFieldsProvider{fields: map[string]string{"bpm": "123"}}
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{p}
	})
	if _, err := fixtures.GenerateBook(h.library); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	books := h.items(t, "?mediaType=audiobook")
	if len(books.Items) == 0 {
		t.Fatal("no audiobook scanned")
	}
	resp := h.postJSON(t, "/api/v1/items/"+books.Items[0].Pid+"/enrich",
		map[string]any{"want": []string{"fields"}})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("fields on a book status = %d", resp.StatusCode)
	}
	res := decode[EnrichItemResult](t, resp)
	if !containsString(res.Skipped, "fields: not a track") {
		t.Fatalf("skipped = %v, want the kind guard", res.Skipped)
	}
}

// The book want now fills upstream's whole book set, so the editor's
// Fetch offers exactly what the catalog's book walk would.
func TestEnrichBookFillsTheWholeFillSet(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{fakeBookProvider{
			name: "bookfacts",
			cand: &enrich.Candidate{
				Publisher: "Beta House",
				Fields: map[string]string{
					"subtitle": "A Study", "edition": "Unabridged",
					"narrator": "Reader One", "description": "Blurb.",
				},
			},
		}}
	})
	if _, err := fixtures.GenerateBook(h.library); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	books := h.items(t, "?mediaType=audiobook")
	if len(books.Items) == 0 {
		t.Fatal("no audiobook scanned")
	}
	book := books.Items[0].Pid
	resp := h.patchJSON(t, "/api/v1/items/"+book+"/metadata", map[string]any{
		"fields": map[string]string{"asin": "B000002L5R"},
	})
	wantStatus(t, resp, 200, "set asin")

	resp = h.postJSON(t, "/api/v1/items/"+book+"/enrich", map[string]any{"want": []string{"book"}})
	wantStatus(t, resp, 200, "enrich book")
	fields := h.itemMeta(t, book).Fields
	for name, want := range map[string]string{
		"publisher": "Beta House", "subtitle": "A Study",
		"edition": "Unabridged", "narrator": "Reader One", "description": "Blurb.",
	} {
		if fields[name] != want {
			t.Errorf("%s = %q, want %q", name, fields[name], want)
		}
	}
}

// The editor's Fetch offers what a nightly pass would fill, and the
// catalog's walk keeps the first answer per key across every capable
// provider. Two providers commonly split the set, so stopping at the
// first would leave the other's field for a later pass to find - and
// the sheet would promise less than the schedule delivers.
func TestEnrichItemMergesFieldsAcrossProviders(t *testing.T) {
	t.Parallel()
	tempo := &fakeFieldsProvider{fields: map[string]string{"bpm": "123"}}
	credits := &fakeFieldsProvider{fields: map[string]string{"composer": "Bangalter"}}
	credits.name = "creditdb"
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{tempo, credits}
	})
	page := h.items(t, "?mediaType=music")
	if len(page.Items) == 0 {
		t.Fatal("no music items in the demo library")
	}
	pid := page.Items[0].Pid

	resp := h.postJSON(t, "/api/v1/items/"+pid+"/enrich/preview",
		map[string]any{"want": []string{"fields"}})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("preview status = %d", resp.StatusCode)
	}
	preview := decode[EnrichPreview](t, resp)
	got := map[string]string{}
	for _, f := range preview.Fields {
		got[f.Name] = f.Provider
	}
	if got["bpm"] != "factdb" || got["composer"] != "creditdb" {
		t.Fatalf("preview providers = %v, want each field to cite the one that answered it", got)
	}

	// And the commit lands both, one edit per provider, so the
	// provenance the sheet showed is the provenance stored.
	resp = h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{
		"want":     []string{"fields"},
		"proposal": map[string]any{"fields": preview.Fields},
	})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("apply status = %d", resp.StatusCode)
	}
	res := decode[EnrichItemResult](t, resp)
	if !containsString(res.Applied, "fields: creditdb, factdb") {
		t.Fatalf("applied = %v, want both providers named", res.Applied)
	}
	meta := h.itemMeta(t, pid)
	if meta.Fields["bpm"] != "123" || meta.Fields["composer"] != "Bangalter" {
		t.Fatalf("stored fields = %v, want both providers' values", meta.Fields)
	}
}

// capProvider advertises a capability set and answers nothing.
type capProvider struct {
	name string
	caps enrich.Capability
}

func (c capProvider) Name() string                    { return c.name }
func (c capProvider) Capabilities() enrich.Capability { return c.caps }
func (c capProvider) Enrich(context.Context, enrich.Request) (*enrich.Candidate, error) {
	return nil, nil
}

// An administrator orders and switches the sources, the catalog's
// built-ins among them.
func TestEnrichmentSourcesOrderAndSwitch(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentContact = ""
		c.EnrichmentProviders = []enrich.Provider{
			capProvider{"lyrics-a", enrich.CapLyrics},
			capProvider{"fanart", enrich.CapAuxArt},
		}
	})
	const sources = "/api/v1/library/enrichment/sources"
	order := func(st EnrichmentStatus) []string {
		var out []string
		for _, p := range st.Providers {
			out = append(out, p.Name)
		}
		return out
	}

	st := decode[EnrichmentStatus](t, get(t, h.ts, "/api/v1/library/enrichment", h.token))
	for _, p := range st.Providers {
		if p.Enabled != nil && !*p.Enabled {
			t.Errorf("provider %s listed switched off before any save", p.Name)
		}
	}

	resp := h.putJSON(t, sources, map[string]any{"sources": []any{
		map[string]any{"name": "fanart", "enabled": true},
		map[string]any{"name": "lyrics-a", "enabled": true},
	}})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("reorder = %d", resp.StatusCode)
	}
	st = decode[EnrichmentStatus](t, resp)
	if got := order(st); len(got) < 2 || got[0] != "fanart" || got[1] != "lyrics-a" {
		t.Fatalf("order after the reorder = %v", got)
	}

	// Switching off group-art's only provider takes the phase with it, and
	// with nothing else configured, the whole pass.
	resp = h.putJSON(t, sources, map[string]any{"sources": []any{
		map[string]any{"name": "fanart", "enabled": false},
		map[string]any{"name": "lyrics-a", "enabled": false},
	}})
	st = decode[EnrichmentStatus](t, resp)
	if slices.Contains(st.Phases, "group-art") || slices.Contains(st.Phases, "lyrics") || st.Configured {
		t.Fatalf("with both off: phases %v, configured %v", st.Phases, st.Configured)
	}
	resp = h.postJSON(t, "/api/v1/library/enrichment/run", map[string]any{})
	wantStatus(t, resp, 501, "a run with every source off")

	// A built-in takes a place of its own; the rest follow it.
	resp = h.putJSON(t, sources, map[string]any{"sources": []any{
		map[string]any{"name": "lrclib", "enabled": false},
		map[string]any{"name": "fanart", "enabled": true},
		map[string]any{"name": "lyrics-a", "enabled": true},
	}})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("a save naming a built-in = %d", resp.StatusCode)
	}
	st = decode[EnrichmentStatus](t, resp)
	if got := order(st); len(got) != 6 || got[0] != "lrclib" || got[1] != "fanart" {
		t.Fatalf("order with lrclib placed = %v", got)
	}
	if first := st.Providers[0]; !first.Builtin || first.Enabled == nil || *first.Enabled {
		t.Fatalf("lrclib listed as %+v, want a built-in switched off", first)
	}

	for name, list := range map[string][]any{
		"empty":           {},
		"partial":         {map[string]any{"name": "fanart", "enabled": true}},
		"unknown":         {map[string]any{"name": "nobody", "enabled": true}},
		"duplicate":       {map[string]any{"name": "fanart", "enabled": true}, map[string]any{"name": "fanart", "enabled": false}},
		"built-ins alone": {map[string]any{"name": "lrclib", "enabled": false}},
	} {
		wantStatus(t, h.putJSON(t, sources, map[string]any{"sources": list}), 400, name)
	}

	audit := decode[AuditEventPage](t, get(t, h.ts, "/api/v1/admin/audit?action=enrichment.sources", h.token))
	if len(audit.Events) != 3 {
		t.Fatalf("audit = %+v, want the three saves", audit.Events)
	}

	resp = h.postJSON(t, "/api/v1/users", map[string]any{"username": "listener", "password": "long-enough-pw"})
	wantStatus(t, resp, 201, "create non-admin user")
	userToken := loginAs(t, h.ts, "listener", "long-enough-pw").Token
	wantStatus(t, reqAs(t, h, "PUT", sources, userToken, map[string]any{"sources": []any{}}), 403, "a user's reorder")
}

// namedCoverProvider is a custom provider that says how its name reads.
type namedCoverProvider struct{ fakeCoverProvider }

func (namedCoverProvider) DisplayName() string { return "Sleeve Notes" }

// failingProvider is a source whose service is down.
type failingProvider struct {
	name string
	caps enrich.Capability
}

func (f failingProvider) Name() string                    { return f.name }
func (f failingProvider) DisplayName() string             { return strings.ToUpper(f.name) }
func (f failingProvider) Capabilities() enrich.Capability { return f.caps }
func (f failingProvider) Enrich(context.Context, enrich.Request) (*enrich.Candidate, error) {
	return nil, errors.New("status 503")
}

// A source that did not answer is a warning on the want it left unmet, on
// the preview and the fetch, and is no miss. One another source made up
// for is nobody's concern, but a field only it might know is.
func TestASourceThatDidNotAnswerIsAWarning(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{
			failingProvider{"down", enrich.CapCover | enrich.CapGenres | enrich.CapFields},
			fakeCoverProvider{name: "livecovers", cover: &model.ArtImage{Data: tinyPNG(t)}},
			&fakeFieldsProvider{fields: map[string]string{"bpm": "123"}},
		}
	})
	pid := h.items(t, "?mediaType=music").Items[0].Pid
	wantStatus(t, h.patchJSON(t, "/api/v1/items/"+pid+"/metadata", map[string]any{
		"fields": map[string]string{"genre": ""}, "lock": false,
	}), 200, "clear the genre")
	want := map[string]any{"want": []string{"cover", "genres", "fields"}}
	warned := []string{"genres: DOWN did not answer", "fields: DOWN did not answer"}

	preview := decode[EnrichPreview](t, h.postJSON(t, "/api/v1/items/"+pid+"/enrich/preview", want))
	if preview.Warnings == nil || !slices.Equal(*preview.Warnings, warned) || len(preview.Skipped) != 0 {
		t.Errorf("preview warnings %v, skipped %v, want %q and nothing skipped", preview.Warnings, preview.Skipped, warned)
	}
	res := decode[EnrichItemResult](t, h.postJSON(t, "/api/v1/items/"+pid+"/enrich", want))
	if res.Warnings == nil || !slices.Equal(*res.Warnings, warned) || len(res.Skipped) != 0 {
		t.Errorf("fetch warnings %v, skipped %v, want %q and nothing skipped", res.Warnings, res.Skipped, warned)
	}
	if !slices.Equal(res.Applied, []string{"cover: livecovers", "fields: factdb"}) {
		t.Errorf("applied = %v, want what the others answered", res.Applied)
	}
}

// Everything that names a provider's id says its name beside it, a
// custom one's as it advertises it.
func TestAProviderIsNamedWhereverItsIDIs(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{
			namedCoverProvider{fakeCoverProvider{name: "sleeves", cover: &model.ArtImage{Data: tinyPNG(t)}}},
			&fakeFieldsProvider{fields: map[string]string{"bpm": "123"}},
		}
	})
	pid := h.items(t, "?mediaType=music").Items[0].Pid
	named := func(what string, id, name *string, wantID, wantName string) {
		t.Helper()
		if deref(id) != wantID || deref(name) != wantName {
			t.Errorf("%s = provider %q named %q, want %q named %q", what, deref(id), deref(name), wantID, wantName)
		}
	}

	want := map[string]any{"want": []string{"cover", "fields"}}
	preview := decode[EnrichPreview](t, h.postJSON(t, "/api/v1/items/"+pid+"/enrich/preview", want))
	if preview.Cover == nil || len(preview.Fields) != 1 {
		t.Fatalf("preview = %+v, want a cover and the tempo", preview)
	}
	named("the cover proposal", &preview.Cover.Provider, preview.Cover.ProviderName, "sleeves", "Sleeve Notes")
	named("the field proposal", &preview.Fields[0].Provider, preview.Fields[0].ProviderName, "factdb", "factdb")

	res := decode[EnrichItemResult](t, h.postJSON(t, "/api/v1/items/"+pid+"/enrich", want))
	if !slices.Equal(res.Applied, []string{"cover: Sleeve Notes", "fields: factdb"}) {
		t.Errorf("applied = %v, want each provider by name", res.Applied)
	}

	item := decode[Item](t, get(t, h.ts, "/api/v1/items/"+pid, h.token))
	if item.ArtSource == nil {
		t.Fatal("the fetched cover has no art source")
	}
	named("the art source", item.ArtSource.Provider, item.ArtSource.ProviderName, "sleeves", "Sleeve Notes")
	roles := decode[ArtRoles](t, get(t, h.ts, "/api/v1/items/"+pid+"/art-roles", h.token))
	if front, ok := roleNamed(roles, "front"); ok {
		named("the front slot", front.Provider, front.ProviderName, "sleeves", "Sleeve Notes")
	} else {
		t.Error("no front slot")
	}
	rows := 0
	for _, p := range h.itemMeta(t, pid).Provenance {
		switch p.Field {
		case "art":
			rows++
			named("the art row", p.Provider, p.ProviderName, "sleeves", "Sleeve Notes")
		case "bpm":
			rows++
			named("the tempo row", p.Provider, p.ProviderName, "factdb", "factdb")
		}
	}
	if rows != 2 {
		t.Errorf("provenance has %d of the two rows filled", rows)
	}

	st := decode[EnrichmentStatus](t, get(t, h.ts, "/api/v1/library/enrichment", h.token))
	names := map[string]string{}
	for _, p := range st.Providers {
		names[p.Name] = p.DisplayName
	}
	if names["sleeves"] != "Sleeve Notes" || names["coverartarchive"] != "Cover Art Archive" {
		t.Errorf("status names = %v, want each source's own", names)
	}
}
