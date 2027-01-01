package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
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

// refreshOutcome is a fetch's outcome alone.
func refreshOutcome(got ArtRefreshDTO, err error) (string, error) { return got.Outcome, err }

func (f artistArtFixture) refresh(replace bool) (string, error) {
	return refreshOutcome(f.svc.Editor.RefreshEntityArtwork(f.ctx, f.uc, "artist", f.artist, replace, false))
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
	if _, err := f.svc.lib.SetArtLock(f.ctx, f.ref.Type, f.ref.PID, model.ArtRoleFront, true, waxbin.LockOptions{}); err != nil {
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
	if _, err := f.svc.lib.SetArtLock(f.ctx, f.ref.Type, f.ref.PID, model.ArtRoleFront, true, waxbin.LockOptions{}); err != nil {
		t.Fatal(err)
	}
	f.source.answer(nil, errors.New("the source is down"))
	if got, err := f.refresh(true); err != nil || got != "unanswered" {
		t.Fatalf("replacing nothing with the source down = %q, %v; want unanswered", got, err)
	}
	checkFront(t, f.svc, f.ref, heldPicture{pinned: true})
	if _, err := f.svc.lib.SetArtLock(f.ctx, f.ref.Type, f.ref.PID, model.ArtRoleFront, false, waxbin.LockOptions{}); err != nil {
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
	_, err := svc.Editor.RefreshEntityArtwork(ctx, uc, "artist", artist, true, false)
	if KindOf(err) != KindUnsupported {
		t.Fatalf("with no source = %v, want %s", err, KindUnsupported)
	}
	for _, want := range []string{"Enrichment", "WAXDECK_ARTIST_ART", "WAXDECK_FANARTTV_KEY"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not name %s", err, want)
		}
	}
	checkFront(t, svc, apiRef(t, artist), byHand(mine))
	if got, err := svc.Editor.RefreshEntityArtwork(ctx, uc, "artist", artist, false, false); err != nil || got.Outcome != "found" {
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
	refresh := func(replace bool) ArtRefreshDTO {
		t.Helper()
		got, err := svc.Editor.RefreshEntityArtwork(ctx, uc, "artist", artist, replace, false)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := refresh(false); !reflect.DeepEqual(got, ArtRefreshDTO{Outcome: "unanswered", Provider: "down"}) {
		t.Errorf("one down and one with none = %+v, want down unanswered", got)
	}
	portrait := coverPNG(t, 90)
	second.answer(portrait, nil)
	if got := refresh(false); !reflect.DeepEqual(got, ArtRefreshDTO{Outcome: "found", Provider: "second"}) {
		t.Errorf("one down and one with a picture = %+v, want second's found", got)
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
	if got := refresh(true); !reflect.DeepEqual(got, ArtRefreshDTO{Outcome: "none"}) || second.asks() != asked {
		t.Errorf("with its id cleared and locked = %+v after %d asks, want none and nobody asked", got, second.asks()-asked)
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
	if got, err := f.svc.Editor.RefreshEntityArtwork(ctx, f.uc, "artist", f.artist, true, false); err == nil {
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

// Only an album's, an artist's and a show's picture are fetched.
func TestRefreshingAnotherEntitysPictureIsRefused(t *testing.T) {
	t.Parallel()
	f := openArtistArt(t)
	for _, c := range [][2]string{{"release-group", "rg-01JZX5N8QW3F4V9T2B7KD3M9R6"}, {"playlist", "pl-01JZX5N8QW3F4V9T2B7KD3M9R6"}, {"series", "se-1"}} {
		if _, err := f.svc.Editor.RefreshEntityArtwork(f.ctx, f.uc, c[0], c[1], true, false); KindOf(err) != KindInvalid {
			t.Errorf("%s = %v, want %s", c[0], err, KindInvalid)
		}
	}
}

// albumIDs are the tags that put a track's album on the approved release.
func albumIDs() map[string]string {
	return map[string]string{
		"MUSICBRAINZ_ALBUMID": approvedRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup, "BARCODE": "0602577915086",
	}
}

func (f tracksFixture) refreshAlbum(t *testing.T, replace, writeBack bool) ArtRefreshDTO {
	t.Helper()
	album := apiPID(PrefixAlbum, f.items[0].AlbumPID)
	got, err := f.svc.Editor.RefreshEntityArtwork(f.ctx, f.uc, "album", album, replace, writeBack)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (f tracksFixture) albumRef() model.EntityRef {
	return model.EntityRef{Type: model.ArtAlbum, PID: f.items[0].AlbumPID}
}

func fromArchive(raw []byte, of string) heldPicture {
	return heldPicture{raw: raw, attr: model.Attribution{
		Source: model.SourceEnrichment, Provider: enrich.ProviderCoverArt, SourceURL: fakeArchive + of + "/front-1200",
	}}
}

// An album's cover is its release's front, or its group's where the
// release has none, written into the files on request as an upload is, and
// what approvals owe its tracks is asked for again at once.
func TestAnAlbumsCoverIsFetchedByItsRelease(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{}, group: map[string][]byte{approvedGroup: coverPNG(t, 60)}}
	f := openApprovalTracks(t, covers,
		approvalTrack{title: "One", album: "Kept", tags: albumIDs()},
		approvalTrack{title: "Two", album: "Kept", tags: albumIDs(), picture: thumbnailPNG(t, 120)})
	album := apiPID(PrefixAlbum, f.items[0].AlbumPID)
	if err := f.svc.Editor.ClearEntityArtwork(f.ctx, f.uc, "album", album, "", true); err != nil {
		t.Fatal(err)
	}
	// Set by a person on the track alone, which hides the album's.
	own := coverPNG(t, 20)
	if _, err := f.svc.Editor.SetItemArtwork(f.ctx, f.uc, apiPID(PrefixTrack, f.items[1].PID), "front", own, false, true); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour).UnixNano()
	e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.items[0])
	e.Status = reviewApplied
	if err := f.svc.db.ApplyReviewEntry(f.ctx, e, []wdb.OwedLookup{{
		ItemPID: string(f.items[0].PID), What: wdb.OwedCover, EntryID: e.ID, ReleaseMBID: approvedRelease, NextAtNS: later, CreatedAtNS: 1,
	}}); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.Editor.RefreshEntityArtwork(f.ctx, f.uc, "album", album, false, false); KindOf(err) != KindLocked {
		t.Fatalf("filling a slot kept empty = %v, want %s", err, KindLocked)
	}
	want := ArtRefreshDTO{Outcome: "found", Provider: enrich.ProviderCoverArt}
	if got := f.refreshAlbum(t, true, false); !reflect.DeepEqual(got, want) {
		t.Fatalf("with a cover of the group = %+v, want %+v", got, want)
	}
	checkFront(t, f.svc, f.albumRef(), fromArchive(covers.group[approvedGroup], "/release-group/"+approvedGroup))
	if filePicture(t, f.paths[0]) != nil {
		t.Error("the cover went into a file unasked")
	}
	if owed, err := f.svc.db.OwedLookups(f.ctx, wdb.OwedCover); err != nil || len(owed) != 1 || owed[0].NextAtNS > time.Now().UnixNano() {
		t.Errorf("owed after a cover was found = %+v, %v; want the track's due now", owed, err)
	}

	covers.front[approvedRelease] = coverPNG(t, 90)
	if got := f.refreshAlbum(t, true, true); !reflect.DeepEqual(got, want) {
		t.Fatalf("with a cover of the release = %+v, want %+v", got, want)
	}
	checkFront(t, f.svc, f.albumRef(), fromArchive(covers.front[approvedRelease], "/release/"+approvedRelease))
	if !bytes.Equal(filePicture(t, f.paths[0]), covers.front[approvedRelease]) {
		t.Error("the file does not carry the cover it was to be given")
	}
	blob, err := f.svc.lib.ResolveArt(f.ctx, model.EntityRef{Type: model.ArtTrack, PID: f.items[1].PID}, model.ArtRoleFront, 0)
	if err != nil || !bytes.Equal(blob.Bytes, own) {
		t.Errorf("the track with a front of its own shows another (%v)", err)
	}

	dir := filepath.Dir(f.paths[0])
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	covers.front[approvedRelease] = coverPNG(t, 95)
	if got := f.refreshAlbum(t, true, true); got.Outcome != "found" || len(got.Failures) == 0 {
		t.Errorf("into a folder nothing may write to = %+v, want found with the files it missed", got)
	}

	// The slot kept what it held, so no source is named.
	if got := f.refreshAlbum(t, false, false); !reflect.DeepEqual(got, ArtRefreshDTO{Outcome: "found"}) {
		t.Errorf("with a cover there = %+v, want found, nobody named", got)
	}
}

// failingCover is a cover provider that does not answer.
type failingCover struct{}

func (failingCover) Name() string                    { return "deezer" }
func (failingCover) Capabilities() enrich.Capability { return enrich.CapCover }
func (failingCover) Enrich(context.Context, enrich.Request) (*enrich.Candidate, error) {
	return nil, errors.New("deezer: 503 Service Unavailable")
}

// With no cover to have, the answer names the first source that did not
// answer, and what the album holds stays.
func TestAnAlbumsCoverNamesWhoDidNotAnswer(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{fail: errors.New("archive: 503 Service Unavailable")}
	f := openApprovalTracksWith(t, covers, func(c *Config) { c.EnrichmentProviders = []enrich.Provider{failingCover{}} },
		approvalTrack{title: "One", album: "Unreached", tags: albumIDs()})
	mine := coverPNG(t, 40)
	if _, err := f.svc.Editor.SetEntityArtwork(f.ctx, f.uc, "album", apiPID(PrefixAlbum, f.items[0].AlbumPID), "", mine, false); err != nil {
		t.Fatal(err)
	}
	if got := f.refreshAlbum(t, true, false); !reflect.DeepEqual(got, ArtRefreshDTO{Outcome: "unanswered", Provider: enrich.ProviderCoverArt}) {
		t.Errorf("with everybody down = %+v, want the archive unanswered", got)
	}
	// Each silence can take fifteen seconds of a person's wait.
	if _, asked := covers.spentAsking(); len(asked) != 1 {
		t.Errorf("the archive that did not answer was asked for %v, want once", asked)
	}
	covers.fail = nil
	if got := f.refreshAlbum(t, true, false); !reflect.DeepEqual(got, ArtRefreshDTO{Outcome: "unanswered", Provider: "deezer"}) {
		t.Errorf("with the provider down = %+v, want deezer unanswered", got)
	}
	checkFront(t, f.svc, f.albumRef(), byHand(mine))
}

// An album with neither id is refused, and nobody is asked by its name.
func TestAnAlbumWithNoIDIsRefused(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{}
	f := openApprovalTracks(t, covers, approvalTrack{title: "One", album: "Nameless"})
	_, err := f.svc.Editor.RefreshEntityArtwork(f.ctx, f.uc, "album", apiPID(PrefixAlbum, f.items[0].AlbumPID), true, false)
	if KindOf(err) != KindConflict {
		t.Errorf("with no id = %v, want %s", err, KindConflict)
	}
	if _, asked := covers.spentAsking(); len(asked) != 0 {
		t.Errorf("the refusal asked for %v", asked)
	}
	_, err = f.svc.Editor.RefreshEntityArtwork(f.ctx, f.uc, "album", "al-01JZX5N8QW3F4V9T2B7KD3M9R6", true, false)
	if KindOf(err) != KindNotFound {
		t.Errorf("an album that is not there = %v, want %s", err, KindNotFound)
	}
}

// barcodeCover is a cover provider that knows every release by its barcode.
type barcodeCover struct{ data []byte }

func (barcodeCover) Name() string                    { return "deezer" }
func (barcodeCover) Capabilities() enrich.Capability { return enrich.CapCover }
func (p barcodeCover) Enrich(_ context.Context, req enrich.Request) (*enrich.Candidate, error) {
	if req.Type != enrich.TargetRelease || req.Barcode == "" {
		return nil, nil
	}
	return &enrich.Candidate{Cover: &model.ArtImage{
		Data: p.data, Format: "png", Attribution: model.Attribution{SourceURL: "https://cdn.deezer.test/cover/1000x1000.png"},
	}}, nil
}

// Fetching a track's cover asks for the release its album holds before it
// asks by name, and what the preview showed is what is stored. The archive
// is not asked where an administrator switched it off.
func TestFetchAsksForTheAlbumsRelease(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{approvedRelease: coverPNG(t, 90)}}
	f := openApprovalTracksWith(t, covers, func(c *Config) { c.EnrichmentProviders = []enrich.Provider{barcodeCover{coverPNG(t, 30)}} },
		approvalTrack{title: "One", album: "Known", tags: albumIDs()})
	track, wants := apiPID(PrefixTrack, f.items[0].PID), []string{enrichWantCover}
	preview := func() *EnrichCoverProposalDTO {
		t.Helper()
		got, err := f.svc.Enrichment.EnrichPreviewFor(f.ctx, f.uc, track, wants)
		if err != nil || got.Cover == nil {
			t.Fatalf("preview = %+v, %v; want a cover", got, err)
		}
		return got.Cover
	}
	found := preview()
	if found.Provider != enrich.ProviderCoverArt || !bytes.Equal(found.Data, covers.front[approvedRelease]) {
		t.Fatalf("the cover is %s's, want the release's from the archive", found.Provider)
	}

	// Switched off, neither the preview nor a proposal of its reaches it.
	off := func(on bool) {
		t.Helper()
		if _, err := f.svc.Enrichment.PutEnrichmentSources(f.ctx, f.uc, []EnrichmentSource{{enrich.ProviderCoverArt, on}, {"deezer", true}}); err != nil {
			t.Fatal(err)
		}
	}
	off(false)
	_, before := covers.spentAsking()
	if got := preview(); got.Provider != "deezer" {
		t.Errorf("with the archive off the cover is %s's, want deezer's", got.Provider)
	}
	if _, after := covers.spentAsking(); len(after) != len(before) {
		t.Errorf("switched off, the archive was asked for %v", after[len(before):])
	}
	if _, err := f.svc.Enrichment.EnrichItemFor(f.ctx, f.uc, track, wants, &EnrichProposalDTO{Cover: found}); KindOf(err) != KindInvalid {
		t.Errorf("applying a switched-off source's cover = %v, want %s", err, KindInvalid)
	}
	off(true)

	out, err := f.svc.Enrichment.EnrichItemFor(f.ctx, f.uc, track, wants, &EnrichProposalDTO{Cover: found})
	if err != nil || !slices.Equal(out.Applied, []string{"cover: Cover Art Archive"}) {
		t.Fatalf("apply = %+v, %v; want the archive's cover stored", out, err)
	}
	checkFront(t, f.svc, model.EntityRef{Type: model.ArtTrack, PID: f.items[0].PID}, fromArchive(covers.front[approvedRelease], "/release/"+approvedRelease))
}

// Each source that did not answer is named once, however often it was
// asked.
func TestFetchNamesTheSourceThatDidNotAnswer(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{fail: errors.New("archive: 503 Service Unavailable")}
	f := openApprovalTracksWith(t, covers, func(c *Config) { c.EnrichmentProviders = []enrich.Provider{failingCover{}} },
		approvalTrack{title: "One", album: "Unreached", tags: albumIDs()})
	got, err := f.svc.Enrichment.EnrichPreviewFor(f.ctx, f.uc, apiPID(PrefixTrack, f.items[0].PID), []string{enrichWantCover})
	if want := []string{"cover: Cover Art Archive, Deezer did not answer"}; err != nil || !slices.Equal(got.Warnings, want) {
		t.Errorf("warnings = %v, %v; want %v", got.Warnings, err, want)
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
	return refreshOutcome(f.svc.Editor.RefreshEntityArtwork(f.ctx, f.uc, "podcast", f.show, replace, false))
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
		if got, err := f.svc.Editor.RefreshEntityArtwork(ctx, f.uc, "podcast", f.show, true, false); err == nil {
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
