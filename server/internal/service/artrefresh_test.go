package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
)

// pictureSource is a source of artist pictures: one image for every
// artist, none, or a failure. onAsk runs inside each ask.
type pictureSource struct {
	mu    sync.Mutex
	asked int
	img   []byte
	err   error
	onAsk func()
}

func (p *pictureSource) Name() string                    { return "faces" }
func (p *pictureSource) Capabilities() enrich.Capability { return enrich.CapArtistFront }
func (p *pictureSource) Enrich(ctx context.Context, req enrich.Request) (*enrich.Candidate, error) {
	if req.Type != enrich.TargetArtist {
		return nil, nil
	}
	p.mu.Lock()
	p.asked++
	img, err, onAsk := p.img, p.err, p.onAsk
	p.mu.Unlock()
	if onAsk != nil {
		onAsk()
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || img == nil {
		return nil, err
	}
	return &enrich.Candidate{
		Confidence: 0.7,
		Art: map[model.ArtRole]*model.ArtImage{model.ArtRoleFront: {
			Data: img, Format: "png", Attribution: model.Attribution{SourceURL: "https://faces.example/one.png"},
		}},
	}, nil
}

func (p *pictureSource) answer(img []byte, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.img, p.err = img, err
}

func (p *pictureSource) asks() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asked
}

type artistArtFixture struct {
	ctx    context.Context
	svc    *Library
	uc     *UserCtx
	artist string
	ref    model.EntityRef
	source *pictureSource
}

func openArtistArt(t *testing.T) artistArtFixture {
	t.Helper()
	src := &pictureSource{}
	ctx, svc, uc := newCatalogFixtureWith(t, catalogFixtureOptions{enrichers: []enrich.Provider{src}})
	_, artist := fixtureEntityPIDs(t, ctx, svc, uc)
	return artistArtFixture{ctx: ctx, svc: svc, uc: uc, artist: artist, ref: apiRef(t, artist), source: src}
}

func apiRef(t *testing.T, pid string) model.EntityRef {
	t.Helper()
	ref, ok := apiArtRef(pid)
	if !ok {
		t.Fatalf("%s names no art level", pid)
	}
	return ref
}

func (f artistArtFixture) refresh(replace bool) (string, error) {
	return f.svc.Editor.RefreshEntityArtwork(f.ctx, f.uc, "artist", f.artist, replace)
}

// set stores a picture on the artist as a person does, which pins it.
func (f artistArtFixture) set(t *testing.T, raw []byte) {
	t.Helper()
	if _, err := f.svc.Editor.SetEntityArtwork(f.ctx, f.uc, "artist", f.artist, "", raw, false); err != nil {
		t.Fatal(err)
	}
}

// heldPicture is what an entity's front slot holds, no bytes when empty.
type heldPicture struct {
	raw    []byte
	attr   model.Attribution
	pinned bool
}

func frontHeld(t *testing.T, svc *Library, ref model.EntityRef) heldPicture {
	t.Helper()
	ctx := context.Background()
	var out heldPicture
	roles, err := svc.lib.ArtRoles(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range roles {
		if r.Role != model.ArtRoleFront {
			continue
		}
		out.pinned = r.Locked
		if r.SourceHash == "" {
			break
		}
		blob, err := svc.lib.ResolveArt(ctx, ref, model.ArtRoleFront, 0)
		if err != nil {
			t.Fatal(err)
		}
		out.raw, out.attr = blob.Bytes, r.Attribution
	}
	return out
}

func checkFront(t *testing.T, svc *Library, ref model.EntityRef, want heldPicture) {
	t.Helper()
	got := frontHeld(t, svc, ref)
	if !bytes.Equal(got.raw, want.raw) || got.attr != want.attr || got.pinned != want.pinned {
		t.Errorf("the slot holds %d bytes, %+v, pinned %v; want %d bytes, %+v, pinned %v",
			len(got.raw), got.attr, got.pinned, len(want.raw), want.attr, want.pinned)
	}
}

func fromFaces(raw []byte) heldPicture {
	return heldPicture{raw: raw, attr: model.Attribution{
		Source: model.SourceEnrichment, Provider: "faces", SourceURL: "https://faces.example/one.png",
	}}
}

func byHand(raw []byte) heldPicture {
	return heldPicture{raw: raw, attr: model.Attribution{Source: model.SourceUser}, pinned: true}
}

// Filling asks for an artist with an empty slot, and for one whose slot
// holds a picture asks nobody.
func TestAnArtistsPictureIsFetchedIntoAnEmptySlot(t *testing.T) {
	t.Parallel()
	f := openArtistArt(t)
	for _, c := range []struct {
		err  error
		want string
	}{
		{nil, "none"},
		{errors.New("the source is down"), "unanswered"},
		// A second failure is one too, not a lookup settled.
		{errors.New("the source is down"), "unanswered"},
	} {
		f.source.answer(nil, c.err)
		if got, err := f.refresh(false); err != nil || got != c.want {
			t.Fatalf("with the source answering %v = %q, %v; want %q", c.err, got, err, c.want)
		}
		checkFront(t, f.svc, f.ref, heldPicture{})
	}
	portrait := coverPNG(t, 90)
	f.source.answer(portrait, nil)
	if got, err := f.refresh(false); err != nil || got != "found" {
		t.Fatalf("with a picture to find = %q, %v; want found", got, err)
	}
	checkFront(t, f.svc, f.ref, fromFaces(portrait))

	asked := f.source.asks()
	f.source.answer(coverPNG(t, 20), nil)
	if got, err := f.refresh(false); err != nil || got != "found" {
		t.Fatalf("with a picture there = %q, %v; want found", got, err)
	}
	if n := f.source.asks(); n != asked {
		t.Errorf("a picture that stands cost %d asks, want none", n-asked)
	}
	checkFront(t, f.svc, f.ref, fromFaces(portrait))
}

// Kept empty by its pin, the slot is refused until replace lifts it.
func TestAnArtistKeptEmptyIsAskedOnlyWithReplace(t *testing.T) {
	t.Parallel()
	f := openArtistArt(t)
	if _, err := f.svc.lib.SetArtLock(f.ctx, f.ref.Type, f.ref.PID, model.ArtRoleFront, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.refresh(false); KindOf(err) != KindLocked {
		t.Fatalf("filling a slot kept empty = %v, want %s", err, KindLocked)
	}
	if n := f.source.asks(); n != 0 {
		t.Errorf("the refusal cost %d asks", n)
	}
	checkFront(t, f.svc, f.ref, heldPicture{pinned: true})

	if got, err := f.refresh(true); err != nil || got != "none" {
		t.Fatalf("replacing nothing with nothing = %q, %v; want none", got, err)
	}
	checkFront(t, f.svc, f.ref, heldPicture{})

	// A source that does not answer changes nothing. Unpinned, the slot is
	// the next pass's to fill.
	if _, err := f.svc.lib.SetArtLock(f.ctx, f.ref.Type, f.ref.PID, model.ArtRoleFront, true); err != nil {
		t.Fatal(err)
	}
	f.source.answer(nil, errors.New("the source is down"))
	if got, err := f.refresh(true); err != nil || got != "unanswered" {
		t.Fatalf("replacing nothing with the source down = %q, %v; want unanswered", got, err)
	}
	checkFront(t, f.svc, f.ref, heldPicture{pinned: true})
	if _, err := f.svc.lib.SetArtLock(f.ctx, f.ref.Type, f.ref.PID, model.ArtRoleFront, false); err != nil {
		t.Fatal(err)
	}
	portrait := coverPNG(t, 90)
	f.source.answer(portrait, nil)
	pid, err := f.svc.lib.StartEnrich(f.ctx, waxbin.EnrichOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitForJob(t, f.ctx, f.svc, pid)
	checkFront(t, f.svc, f.ref, fromFaces(portrait))
}

// Replacing takes a found picture over the one there and lifts its pin.
// With none found the one there stands as it stood, byte for byte.
func TestReplacingAnArtistsPicture(t *testing.T) {
	t.Parallel()
	f := openArtistArt(t)
	mine, found := coverPNG(t, 40), coverPNG(t, 90)
	f.set(t, mine)
	for _, c := range []struct {
		err  error
		want string
	}{{nil, "none"}, {errors.New("the source is down"), "unanswered"}} {
		f.source.answer(nil, c.err)
		if got, err := f.refresh(true); err != nil || got != c.want {
			t.Fatalf("with the source answering %v = %q, %v; want %q", c.err, got, err, c.want)
		}
		checkFront(t, f.svc, f.ref, byHand(mine))
	}
	f.source.answer(found, nil)
	if got, err := f.refresh(true); err != nil || got != "found" {
		t.Fatalf("with a picture to find = %q, %v; want found", got, err)
	}
	checkFront(t, f.svc, f.ref, fromFaces(found))

	// A fetched picture goes back with who supplied it, unpinned.
	f.source.answer(nil, nil)
	if got, err := f.refresh(true); err != nil || got != "none" {
		t.Fatalf("with nothing newer = %q, %v; want none", got, err)
	}
	checkFront(t, f.svc, f.ref, fromFaces(found))
}

// With no source of artist pictures on, the refusal says where one is
// switched on, and the picture there is not touched.
func TestReplacingAnArtistsPictureNeedsASource(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	_, artist := fixtureEntityPIDs(t, ctx, svc, uc)
	mine := coverPNG(t, 40)
	if _, err := svc.Editor.SetEntityArtwork(ctx, uc, "artist", artist, "", mine, false); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Editor.RefreshEntityArtwork(ctx, uc, "artist", artist, true)
	if KindOf(err) != KindUnsupported {
		t.Fatalf("with no source = %v, want %s", err, KindUnsupported)
	}
	for _, want := range []string{"Enrichment", "WAXDECK_ARTIST_ART", "WAXDECK_FANARTTV_KEY"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not name %s", err, want)
		}
	}
	checkFront(t, svc, apiRef(t, artist), byHand(mine))
	if got, err := svc.Editor.RefreshEntityArtwork(ctx, uc, "artist", artist, false); err != nil || got != "found" {
		t.Errorf("a picture that stands = %q, %v; want found, no source needed", got, err)
	}
}

// An ask does not wait for an enrichment pass, and nobody finds the artist
// without a picture meanwhile.
func TestReplacingAnArtistsPictureBesideAPass(t *testing.T) {
	t.Parallel()
	f := openArtistArt(t)
	mine, found := coverPNG(t, 40), coverPNG(t, 90)
	f.set(t, mine)
	f.source.answer(found, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	first := true
	f.source.mu.Lock()
	f.source.onAsk = func() {
		if first {
			// The pass, at the fixture's other artist.
			first = false
			close(entered)
			<-release
			return
		}
		checkFront(t, f.svc, f.ref, byHand(mine))
	}
	f.source.mu.Unlock()
	free := sync.OnceFunc(func() { close(release) })
	defer free()
	pid, err := f.svc.lib.StartEnrich(f.ctx, waxbin.EnrichOptions{})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if got, err := f.refresh(true); err != nil || got != "found" {
		t.Errorf("beside a pass = %q, %v; want found", got, err)
	}
	checkFront(t, f.svc, f.ref, fromFaces(found))
	free()
	waitForJob(t, f.ctx, f.svc, pid)
}

// The first source that has a picture answers, one that fails before it
// notwithstanding; and an artist whose id was cleared and locked is asked
// of nobody, whose name is what found the wrong one.
func TestAnArtistsSourcesAreAskedInOrder(t *testing.T) {
	t.Parallel()
	down, second := &namedSource{name: "down"}, &namedSource{name: "second"}
	down.answer(nil, errors.New("the source is down"))
	ctx, svc, uc := newCatalogFixtureWith(t, catalogFixtureOptions{enrichers: []enrich.Provider{down, second}})
	_, artist := fixtureEntityPIDs(t, ctx, svc, uc)
	refresh := func(replace bool) string {
		t.Helper()
		got, err := svc.Editor.RefreshEntityArtwork(ctx, uc, "artist", artist, replace)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := refresh(false); got != "unanswered" {
		t.Errorf("one down and one with none = %q, want unanswered", got)
	}
	portrait := coverPNG(t, 90)
	second.answer(portrait, nil)
	if got := refresh(false); got != "found" {
		t.Errorf("one down and one with a picture = %q, want found", got)
	}
	want := fromFaces(portrait)
	want.attr.Provider = "second"
	checkFront(t, svc, apiRef(t, artist), want)

	for _, id := range []string{"0b1d6a4e-6f0e-4b43-9b0f-3f6a1e2c9d10", ""} {
		if _, err := svc.Editor.EditEntity(ctx, "artist", artist, map[string]string{"mbid": id}, MetadataEditParams{Lock: true, Force: true}); err != nil {
			t.Fatal(err)
		}
	}
	asked := second.asks()
	if got := refresh(true); got != "none" || second.asks() != asked {
		t.Errorf("with its id cleared and locked = %q after %d asks, want none and nobody asked", got, second.asks()-asked)
	}
}

// namedSource is a pictureSource under a name of its own.
type namedSource struct {
	pictureSource
	name string
}

func (n *namedSource) Name() string { return n.name }

// A person who closes the page while the source is asked keeps their
// picture, and one set meanwhile is never overwritten.
func TestReplacingAnArtistsPictureCutShort(t *testing.T) {
	t.Parallel()
	f := openArtistArt(t)
	mine, other := coverPNG(t, 40), coverPNG(t, 200)
	f.set(t, mine)
	ctx, leave := context.WithCancel(f.ctx)
	defer leave()
	f.source.mu.Lock()
	f.source.onAsk = leave
	f.source.mu.Unlock()
	if got, err := f.svc.Editor.RefreshEntityArtwork(ctx, f.uc, "artist", f.artist, true); err == nil {
		t.Errorf("cut short = %q, want an error", got)
	}
	checkFront(t, f.svc, f.ref, byHand(mine))

	f.source.mu.Lock()
	f.source.onAsk = func() { f.set(t, other) }
	f.source.mu.Unlock()
	if got, err := f.refresh(true); err != nil || got != "found" {
		t.Errorf("with one set meanwhile = %q, %v; want found", got, err)
	}
	checkFront(t, f.svc, f.ref, byHand(other))
}

// Only an artist's and a show's picture are fetched.
func TestRefreshingAnotherEntitysPictureIsRefused(t *testing.T) {
	t.Parallel()
	f := openArtistArt(t)
	album, _ := fixtureEntityPIDs(t, f.ctx, f.svc, f.uc)
	for _, c := range [][2]string{{"album", album}, {"playlist", "pl-01JZX5N8QW3F4V9T2B7KD3M9R6"}, {"series", "se-1"}} {
		if _, err := f.svc.Editor.RefreshEntityArtwork(f.ctx, f.uc, c[0], c[1], true); KindOf(err) != KindInvalid {
			t.Errorf("%s = %v, want %s", c[0], err, KindInvalid)
		}
	}
}

// pictureFeed is a feed host that answers an unchanged feed Not Modified,
// as most hosts do, behind a login when one is set.
type pictureFeed struct {
	URL        string
	mu         sync.Mutex
	image      string // the image path the feed names, "" for none
	imageDown  bool
	down       int
	user, pass string
	episodes   int
	feeds      int
	onImage    func(*http.Request)
	cover      []byte
}

func newPictureFeed(t *testing.T) *pictureFeed {
	t.Helper()
	h := &pictureFeed{image: "/cover.png", episodes: 1, cover: coverPNG(t, 90)}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.user != "" {
			if user, pass, _ := r.BasicAuth(); user != h.user || pass != h.pass {
				w.Header().Set("WWW-Authenticate", "Basic")
				http.Error(w, "who", http.StatusUnauthorized)
				return
			}
		}
		if r.URL.Path != "/feed.xml" {
			if h.onImage != nil {
				h.onImage(r)
			}
			if h.imageDown {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.Write(h.cover)
			return
		}
		h.feeds++
		if h.down != 0 {
			http.Error(w, "not now", h.down)
			return
		}
		image := ""
		if h.image != "" {
			image = `<itunes:image href="http://` + r.Host + h.image + `"/>`
		}
		etag := fmt.Sprintf(`"%s-%d"`, h.image, h.episodes)
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		io.WriteString(w, `<?xml version="1.0"?><rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd"><channel><title>Picture Show</title>`+image)
		for i := range h.episodes {
			fmt.Fprintf(w, `<item><title>Part %d</title><guid>part-%d</guid><enclosure url="http://%s/%d.mp3" type="audio/mpeg" length="1"/></item>`,
				i+1, i+1, r.Host, i+1)
		}
		io.WriteString(w, `</channel></rss>`)
	}))
	t.Cleanup(ts.Close)
	h.URL = ts.URL + "/feed.xml"
	return h
}

func (h *pictureFeed) asks() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.feeds
}

func (h *pictureFeed) change(with func(*pictureFeed)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	with(h)
}

type showArtFixture struct {
	ctx  context.Context
	svc  *Library
	uc   *UserCtx
	host *pictureFeed
	show string
	ref  model.EntityRef
}

// openShowArt subscribes to a show on a feed that change shaped first.
func openShowArt(t *testing.T, change func(*pictureFeed)) showArtFixture {
	t.Helper()
	ctx, svc := openFeedClients(t, true)
	u, err := svc.Grants.UserByName(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	uc, err := svc.Grants.UserCtxFor(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	host := newPictureFeed(t)
	if change != nil {
		host.change(change)
	}
	sub, _, err := svc.Podcasts.Subscribe(ctx, uc, SubscribeRequest{URL: host.URL, Username: host.user, Password: host.pass})
	if err != nil {
		t.Fatal(err)
	}
	return showArtFixture{ctx: ctx, svc: svc, uc: uc, host: host, show: sub.Show.PID, ref: apiRef(t, sub.Show.PID)}
}

func (f showArtFixture) refresh(replace bool) (string, error) {
	return f.svc.Editor.RefreshEntityArtwork(f.ctx, f.uc, "podcast", f.show, replace)
}

func (f showArtFixture) set(t *testing.T, raw []byte) {
	t.Helper()
	if _, err := f.svc.Editor.SetEntityArtwork(f.ctx, f.uc, "podcast", f.show, "", raw, false); err != nil {
		t.Fatal(err)
	}
}

// feedsOwn is the feed's image as the show holds it.
func (f showArtFixture) feedsOwn() heldPicture {
	return heldPicture{raw: f.host.cover, attr: model.Attribution{
		Source: model.SourceFeed, SourceURL: strings.TrimSuffix(f.host.URL, "/feed.xml") + "/cover.png",
	}}
}

// The feed's image comes back over a hand-set cover, and into an empty
// slot, though the feed has not changed since the last sync.
func TestAShowsPictureComesBackFromAnUnchangedFeed(t *testing.T) {
	t.Parallel()
	f := openShowArt(t, nil)
	checkFront(t, f.svc, f.ref, f.feedsOwn())
	mine := coverPNG(t, 40)
	f.set(t, mine)
	asked := f.host.asks()
	if got, err := f.refresh(false); err != nil || got != "found" {
		t.Fatalf("with a cover there = %q, %v; want found", got, err)
	}
	checkFront(t, f.svc, f.ref, byHand(mine))
	if got, err := f.refresh(true); err != nil || got != "found" {
		t.Fatalf("replacing = %q, %v; want found", got, err)
	}
	checkFront(t, f.svc, f.ref, f.feedsOwn())
	if got, err := f.refresh(true); err != nil || got != "found" {
		t.Fatalf("replacing the feed's with the feed's = %q, %v; want found", got, err)
	}
	checkFront(t, f.svc, f.ref, f.feedsOwn())

	if err := f.svc.Editor.ClearEntityArtwork(f.ctx, f.uc, "podcast", f.show, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Editor.SetEntityArtworkLock(f.ctx, f.uc, "podcast", f.show, "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.refresh(false); KindOf(err) != KindLocked {
		t.Fatalf("filling a slot kept empty = %v, want %s", err, KindLocked)
	}
	checkFront(t, f.svc, f.ref, heldPicture{pinned: true})
	if _, err := f.svc.Editor.SetEntityArtworkLock(f.ctx, f.uc, "podcast", f.show, "", false); err != nil {
		t.Fatal(err)
	}
	if got, err := f.refresh(false); err != nil || got != "found" {
		t.Fatalf("filling = %q, %v; want found", got, err)
	}
	checkFront(t, f.svc, f.ref, f.feedsOwn())
	if n := f.host.asks(); n != asked {
		t.Errorf("the feed was asked %d times for its image, want never", n-asked)
	}
}

// A cover uploaded from the show's own image is the feed's again once
// asked for, its credit included.
func TestAShowsOwnImageSetByHandIsTheFeedsAgain(t *testing.T) {
	t.Parallel()
	f := openShowArt(t, nil)
	f.set(t, f.host.cover)
	checkFront(t, f.svc, f.ref, byHand(f.host.cover))
	if got, err := f.refresh(true); err != nil || got != "found" {
		t.Fatalf("replacing = %q, %v; want found", got, err)
	}
	checkFront(t, f.svc, f.ref, f.feedsOwn())
}

// The feed's own cover, kept with the pin, outlives a new image that does
// not load and a feed that stops naming one, and gives way to a new file
// at the old address.
func TestAShowsKeptFeedCover(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(*pictureFeed)
		want   string
	}{
		{"a new image that does not load", func(h *pictureFeed) { h.image, h.imageDown = "/new.png", true }, "unanswered"},
		{"no image any more", func(h *pictureFeed) { h.image = "" }, "none"},
		{"a new file at the old address", func(h *pictureFeed) { h.cover = coverPNG(t, 200) }, "found"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := openShowArt(t, nil)
			if _, err := f.svc.Editor.SetEntityArtworkLock(f.ctx, f.uc, "podcast", f.show, "", true); err != nil {
				t.Fatal(err)
			}
			want := f.feedsOwn()
			want.pinned = true
			f.host.change(c.change)
			// What the feed names is what the show's last sync read.
			if _, err := f.svc.lib.Podcasts().Sync(f.ctx, f.ref.PID); err != nil {
				t.Fatal(err)
			}
			if got, err := f.refresh(true); err != nil || got != c.want {
				t.Fatalf("replacing = %q, %v; want %q", got, err, c.want)
			}
			if c.want == "found" {
				want = f.feedsOwn()
			}
			checkFront(t, f.svc, f.ref, want)
		})
	}
}

// A hand-set cover the feed has nothing for stays, pinned as it was.
func TestAShowsHandSetCoverStaysWhenTheFeedHasNone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(*pictureFeed)
		want   string
	}{
		{"the image is gone", func(h *pictureFeed) { h.imageDown = true }, "unanswered"},
		{"the feed names none", func(h *pictureFeed) { h.image = "" }, "none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := openShowArt(t, c.change)
			mine := coverPNG(t, 40)
			f.set(t, mine)
			if got, err := f.refresh(true); err != nil || got != c.want {
				t.Fatalf("replacing = %q, %v; want %q", got, err, c.want)
			}
			checkFront(t, f.svc, f.ref, byHand(mine))

			// A slot kept empty is left for a later sync to fill once the
			// feed names no image, and stays kept when one did not load.
			if err := f.svc.Editor.ClearEntityArtwork(f.ctx, f.uc, "podcast", f.show, "", false); err != nil {
				t.Fatal(err)
			}
			if got, err := f.refresh(true); err != nil || got != c.want {
				t.Fatalf("replacing nothing = %q, %v; want %q", got, err, c.want)
			}
			checkFront(t, f.svc, f.ref, heldPicture{pinned: c.want == "unanswered"})
		})
	}
}

// A caller who leaves while the image is fetched leaves everything as it
// was, a slot kept empty included; a feed that is down is not in the way.
func TestAShowsPictureCutShort(t *testing.T) {
	t.Parallel()
	f := openShowArt(t, nil)
	mine := coverPNG(t, 40)
	f.set(t, mine)
	cut := func() {
		t.Helper()
		ctx, leave := context.WithCancel(f.ctx)
		defer leave()
		f.host.change(func(h *pictureFeed) {
			h.onImage = func(r *http.Request) {
				leave()
				<-r.Context().Done()
			}
		})
		if got, err := f.svc.Editor.RefreshEntityArtwork(ctx, f.uc, "podcast", f.show, true); err == nil {
			t.Errorf("cut short = %q, want an error", got)
		}
	}
	cut()
	checkFront(t, f.svc, f.ref, byHand(mine))
	if err := f.svc.Editor.ClearEntityArtwork(f.ctx, f.uc, "podcast", f.show, "", true); err != nil {
		t.Fatal(err)
	}
	cut()
	checkFront(t, f.svc, f.ref, heldPicture{pinned: true})

	f.host.change(func(h *pictureFeed) { h.onImage, h.down = nil, http.StatusServiceUnavailable })
	if got, err := f.refresh(true); err != nil || got != "found" {
		t.Errorf("with the feed down = %q, %v; want found", got, err)
	}
	checkFront(t, f.svc, f.ref, f.feedsOwn())
}

// A show behind a login has its image fetched with the one stored for it.
func TestAShowsPictureIsFetchedWithItsLogin(t *testing.T) {
	t.Parallel()
	f := openShowArt(t, func(h *pictureFeed) { h.user, h.pass = "listener", "hunter2" })
	f.set(t, coverPNG(t, 40))
	if got, err := f.refresh(true); err != nil || got != "found" {
		t.Fatalf("replacing = %q, %v; want found", got, err)
	}
	checkFront(t, f.svc, f.ref, f.feedsOwn())
}
