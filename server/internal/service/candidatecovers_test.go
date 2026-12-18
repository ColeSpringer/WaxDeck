package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxbin/art"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

const (
	coverRelease1 = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	coverRelease2 = "1b2c3d4e-5f6a-4b7c-9d8e-0f1a2b3c4d5e"
	coverRelease3 = "2c3d4e5f-6a7b-4c8d-ae9f-1a2b3c4d5e6f"
	coverRelease4 = "3d4e5f6a-7b8c-4d9e-bf0a-2b3c4d5e6f7a"
	coverGroup1   = "4e5f6a7b-8c9d-4eaf-80b1-3c4d5e6f7a8b"
)

// coverImage encodes a w x h picture, a JPEG or a PNG, its shade making
// its bytes its own.
func coverImage(t *testing.T, w, h int, shade uint8, asJPEG bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{shade, uint8(x), uint8(y), 255})
		}
	}
	var buf bytes.Buffer
	var err error
	if asJPEG {
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90})
	} else {
		err = png.Encode(&buf, img)
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// coverClock is a test's clock for the store, which only the test moves.
type coverClock struct{ at time.Time }

func (c *coverClock) now() time.Time          { return c.at }
func (c *coverClock) advance(d time.Duration) { c.at = c.at.Add(d) }
func newCoverClock() *coverClock              { return &coverClock{at: time.Now().Truncate(time.Second)} }
func discardLog() *slog.Logger                { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// mustKey is a key a test spells out, which always parses.
func mustKey(k coverKey, ok bool) coverKey {
	if !ok {
		panic("a test key does not parse")
	}
	return k
}

// openCoverStore opens a store over dir on clock.
func openCoverStore(t *testing.T, dir string, clock *coverClock) *candidateCoverStore {
	t.Helper()
	s, err := openCandidateCovers(dir, discardLog())
	if err != nil {
		t.Fatal(err)
	}
	s.now = clock.now
	return s
}

// storeFiles lists the names the store's folder holds.
func storeFiles(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// keyFiles lists the names a key's files carry.
func keyFiles(t *testing.T, dir string, k coverKey) []string {
	t.Helper()
	var out []string
	for _, n := range storeFiles(t, dir) {
		if strings.HasPrefix(n, k.stem()+".") {
			out = append(out, n)
		}
	}
	return out
}

func putCoverOK(t *testing.T, s *candidateCoverStore, k coverKey, data []byte, by coverWriter) string {
	t.Helper()
	hash, err := s.putCover(k, data, by)
	if err != nil {
		t.Fatalf("putCover %s: %v", k.stem(), err)
	}
	return hash
}

// The folder is the one truth: a store opened again over it holds the
// covers, misses and entry pictures the last one wrote, and passes over
// a write a crash left half done.
func TestCandidateCoversComeBackFromAListing(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), candidateCoverDirName)
	clock := newCoverClock()
	s := openCoverStore(t, dir, clock)
	release := mustKey(releaseCoverKey(strings.ToUpper(coverRelease1)))
	group := mustKey(groupCoverKey(coverGroup1))
	cover := coverImage(t, 500, 500, 10, true)
	hash := putCoverOK(t, s, release, cover, coverBackground)
	if err := s.putMiss(group); err != nil {
		t.Fatal(err)
	}
	picture := coverImage(t, 300, 300, 20, false)
	entryHash, err := s.putEntryPicture("rv-01TEST", picture)
	if err != nil {
		t.Fatal(err)
	}
	if entryHash != art.Hash(picture) {
		t.Errorf("entry picture hash = %s, want the embedded picture's", entryHash)
	}
	thumb, _, _, _ := s.thumb(release)
	used := s.used
	// A write a crash cut short, and a file the store never writes.
	if err := os.WriteFile(filepath.Join(dir, "."+release.stem()+".tmp123"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	clock.advance(time.Hour)
	again := openCoverStore(t, dir, clock)
	if st := again.state(release); !st.stored || st.hash != hash {
		t.Errorf("release after a restart = %+v, want stored %s", st, hash)
	}
	if got, gotHash, format, ok := again.thumb(release); !ok || !bytes.Equal(got, thumb) || gotHash != hash || format != "jpeg" {
		t.Errorf("rendition after a restart: ok %v, same bytes %v, hash %s, format %s", ok, bytes.Equal(got, thumb), gotHash, format)
	}
	if got, mime, ok := again.fetched(release); !ok || !bytes.Equal(got, cover) || mime != "image/jpeg" {
		t.Errorf("as fetched after a restart: ok %v, same bytes %v, media type %s", ok, bytes.Equal(got, cover), mime)
	}
	if st := again.state(group); !st.miss || !st.asked.Equal(clock.at.Add(-time.Hour)) {
		t.Errorf("group after a restart = %+v, want a miss asked an hour ago", st)
	}
	entry := mustKey(entryCoverKey("rv-01TEST"))
	if _, gotHash, format, ok := again.thumb(entry); !ok || gotHash != entryHash || format != "png" {
		t.Errorf("entry picture after a restart: ok %v, hash %s, format %s", ok, gotHash, format)
	}
	if again.used != used || len(again.index) != 3 {
		t.Errorf("restart holds %d keys in %d bytes, want 3 in %d", len(again.index), again.used, used)
	}
	if names := storeFiles(t, dir); !slices.Contains(names, "notes.txt") || !slices.Contains(names, "."+release.stem()+".tmp123") {
		t.Errorf("open removed a file it never wrote: %v", names)
	}
}

// A write that replaced a key's picture and stopped before the old files
// went leaves both on disk: the newer whole set is what comes back, and a
// set missing its rendition is no cover.
func TestAListingKeepsTheNewerWholeWrite(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), candidateCoverDirName)
	clock := newCoverClock()
	s := openCoverStore(t, dir, clock)
	release := mustKey(releaseCoverKey(coverRelease1))
	putCoverOK(t, s, release, coverImage(t, 64, 64, 1, false), coverBackground)
	old := keyFiles(t, dir, release)
	clock.advance(time.Minute)
	s2 := openCoverStore(t, t.TempDir(), clock)
	newer := putCoverOK(t, s2, release, coverImage(t, 64, 64, 2, false), coverBackground)
	for _, n := range keyFiles(t, s2.dir, release) {
		raw, err := os.ReadFile(filepath.Join(s2.dir, n))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(dir, n), clock.at, clock.at); err != nil {
			t.Fatal(err)
		}
	}
	// A third write whose rendition never landed.
	half := mustKey(releaseCoverKey(coverRelease2))
	if err := os.WriteFile(filepath.Join(dir, half.stem()+"."+art.Hash([]byte("x"))+".full.png"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	again := openCoverStore(t, dir, clock)
	if st := again.state(release); st.hash != newer {
		t.Errorf("release = %+v, want the newer write %s", st, newer)
	}
	for _, n := range old {
		if _, err := os.Stat(filepath.Join(dir, n)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the replaced write's %s survived the listing: %v", n, err)
		}
	}
	if st := again.state(half); st.stored || st.miss {
		t.Errorf("a write without its rendition reads %+v, want nothing", st)
	}
}

// The rendition is 256 px on its longest side and never larger than the
// picture, a JPEG's a JPEG and anything else's a PNG, while the bytes as
// fetched come back as they went in.
func TestACandidateCoverKeepsItsBytesBesideA256Rendition(t *testing.T) {
	t.Parallel()
	s := openCoverStore(t, t.TempDir(), newCoverClock())
	for _, c := range []struct {
		name          string
		w, h          int
		asJPEG        bool
		wantW, wantH  int
		format, media string
	}{
		{"a large JPEG", 600, 400, true, 256, 171, "jpeg", "image/jpeg"},
		{"a small PNG", 100, 80, false, 100, 80, "png", "image/png"},
	} {
		k := mustKey(releaseCoverKey(coverRelease1))
		if c.asJPEG {
			k = mustKey(releaseCoverKey(coverRelease2))
		}
		data := coverImage(t, c.w, c.h, 30, c.asJPEG)
		hash := putCoverOK(t, s, k, data, coverBackground)
		if hash != art.Hash(data) {
			t.Errorf("%s: hash %s, want the bytes' own", c.name, hash)
		}
		thumb, thumbHash, format, ok := s.thumb(k)
		if !ok || thumbHash != hash || format != c.format {
			t.Fatalf("%s: rendition ok %v hash %s format %s", c.name, ok, thumbHash, format)
		}
		f, w, h, err := art.Probe(thumb)
		if err != nil || f != c.format || w != c.wantW || h != c.wantH {
			t.Errorf("%s: rendition is %s %dx%d (%v), want %s %dx%d", c.name, f, w, h, err, c.format, c.wantW, c.wantH)
		}
		got, media, ok := s.fetched(k)
		if !ok || !bytes.Equal(got, data) || media != c.media {
			t.Errorf("%s: as fetched ok %v, same bytes %v, media type %s", c.name, ok, bytes.Equal(got, data), media)
		}
	}
}

// What no rendition can be made from (an archive's HTML error page, a
// truncated download) is refused, and the store holds nothing for it.
func TestAPictureNoRenditionCanBeMadeFromStoresNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openCoverStore(t, dir, newCoverClock())
	k := mustKey(releaseCoverKey(coverRelease1))
	whole := coverImage(t, 200, 200, 5, true)
	for _, bad := range [][]byte{[]byte("<html><body>Service unavailable</body></html>"), whole[:len(whole)/3]} {
		if _, err := s.putCover(k, bad, coverPerson); !errors.Is(err, errCoverUnusable) {
			t.Errorf("putCover = %v, want errCoverUnusable", err)
		}
		if _, err := s.putEntryPicture("rv-01BAD", bad); !errors.Is(err, errCoverUnusable) {
			t.Errorf("putEntryPicture = %v, want errCoverUnusable", err)
		}
	}
	if st := s.state(k); st.stored || st.miss {
		t.Errorf("state = %+v, want nothing", st)
	}
	if names := storeFiles(t, dir); len(names) != 0 || s.used != 0 {
		t.Errorf("a refused picture left %v and %d bytes", names, s.used)
	}
}

// A miss is the time the archive was asked. Forgetting it lets the
// archive be asked again, and only once it is old enough.
func TestAMissAndForgettingIt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clock := newCoverClock()
	s := openCoverStore(t, dir, clock)
	k := mustKey(groupCoverKey(coverGroup1))
	asked := clock.at
	if err := s.putMiss(k); err != nil {
		t.Fatal(err)
	}
	if st := s.state(k); !st.miss || !st.asked.Equal(asked) {
		t.Fatalf("state = %+v, want a miss asked now", st)
	}
	if names := keyFiles(t, dir, k); !slices.Equal(names, []string{k.stem() + ".none"}) {
		t.Errorf("a miss is %v on disk, want %s.none", names, k.stem())
	}
	clock.advance(coverMissTTL - time.Minute)
	if s.forgetMiss(k, coverMissTTL) {
		t.Error("a miss younger than a day was forgotten")
	}
	clock.advance(2 * time.Minute)
	if !s.forgetMiss(k, coverMissTTL) {
		t.Error("a miss older than a day was not forgotten")
	}
	if st := s.state(k); st.miss || st.stored || len(keyFiles(t, dir, k)) != 0 {
		t.Errorf("after forgetting: state %+v, files %v", st, keyFiles(t, dir, k))
	}

	// A cover replaces a miss, and a miss a cover, once the new file is in.
	if err := s.putMiss(k); err != nil {
		t.Fatal(err)
	}
	hash := putCoverOK(t, s, k, coverImage(t, 64, 64, 9, false), coverPerson)
	if st := s.state(k); !st.stored || st.hash != hash || slices.Contains(keyFiles(t, dir, k), k.stem()+".none") {
		t.Errorf("a cover over a miss: state %+v, files %v", st, keyFiles(t, dir, k))
	}
	if s.forgetMiss(k, 0) {
		t.Error("forgetMiss forgot a stored cover")
	}
	if err := s.putMiss(k); err != nil {
		t.Fatal(err)
	}
	if names := keyFiles(t, dir, k); !slices.Equal(names, []string{k.stem() + ".none"}) || s.used != 0 {
		t.Errorf("a miss over a cover leaves %v and %d bytes", names, s.used)
	}
}

// At the cap the store says so and a background write is refused with
// nothing evicted. A person's write evicts the covers named least
// recently until it fits. Entry pictures count for nothing and stay.
func TestTheCapStopsBackgroundWritesAndPersonsWritesDisplaceTheOldest(t *testing.T) {
	t.Parallel()
	clock := newCoverClock()
	s := openCoverStore(t, t.TempDir(), clock)
	keys := []coverKey{
		mustKey(releaseCoverKey(coverRelease1)), mustKey(releaseCoverKey(coverRelease2)),
		mustKey(releaseCoverKey(coverRelease3)), mustKey(releaseCoverKey(coverRelease4)),
	}
	covers := make([][]byte, len(keys))
	for i := range keys {
		covers[i] = coverImage(t, 96, 96, uint8(40*i), false)
	}
	if _, err := s.putEntryPicture("rv-01ENTRY", coverImage(t, 400, 400, 200, false)); err != nil {
		t.Fatal(err)
	}
	if s.used != 0 {
		t.Fatalf("an entry picture counts %d bytes toward the cap", s.used)
	}
	putCoverOK(t, s, keys[0], covers[0], coverBackground)
	one := s.used
	s.capBytes = 2*one + one/2
	clock.advance(time.Minute)
	putCoverOK(t, s, keys[1], covers[1], coverBackground)
	if s.atCap() {
		t.Fatal("the store reads full under its cap")
	}
	clock.advance(time.Minute)
	putCoverOK(t, s, keys[2], covers[2], coverBackground) // lands below the cap and takes it past
	if !s.atCap() {
		t.Fatalf("the store holds %d of %d and does not read full", s.used, s.capBytes)
	}
	if _, err := s.putCover(keys[3], covers[3], coverBackground); !errors.Is(err, errCoverStoreFull) {
		t.Fatalf("a background write at the cap = %v, want errCoverStoreFull", err)
	}
	for _, k := range keys[:3] {
		if !s.state(k).stored {
			t.Errorf("%s was evicted for a background write", k.stem())
		}
	}

	// keys[0] is the oldest written, but a pending entry named it since:
	// keys[1] is the one named least recently.
	clock.advance(time.Minute)
	s.sweep(map[coverKey]bool{keys[0]: true}, nil)
	clock.advance(time.Minute)
	putCoverOK(t, s, keys[3], covers[3], coverPerson)
	if s.state(keys[1]).stored {
		t.Error("a person's write kept the cover named least recently")
	}
	for _, k := range []coverKey{keys[0], keys[3]} {
		if !s.state(k).stored {
			t.Errorf("%s is gone, want it kept", k.stem())
		}
	}
	if s.used > s.capBytes {
		t.Errorf("after the eviction the store holds %d of %d", s.used, s.capBytes)
	}
	if !s.state(mustKey(entryCoverKey("rv-01ENTRY"))).stored {
		t.Error("an entry picture was evicted")
	}
}

// Rows read covers while the worker writes, a person's write evicts and
// the sweep runs.
func TestCoverStoreReadsBesideWritesAndSweeps(t *testing.T) {
	t.Parallel()
	s := openCoverStore(t, t.TempDir(), newCoverClock())
	keys := []coverKey{
		mustKey(releaseCoverKey(coverRelease1)), mustKey(releaseCoverKey(coverRelease2)),
		mustKey(releaseCoverKey(coverRelease3)), mustKey(groupCoverKey(coverGroup1)),
	}
	covers := [][]byte{coverImage(t, 96, 96, 1, false), coverImage(t, 96, 96, 2, true), coverImage(t, 96, 96, 3, false)}
	putCoverOK(t, s, keys[0], covers[0], coverBackground)
	s.capBytes = 2 * s.used
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 30 {
			k := keys[i%len(keys)]
			if i%5 == 4 {
				_ = s.putMiss(k)
				continue
			}
			_, _ = s.putCover(k, covers[i%len(covers)], coverWriter(i%2))
		}
	})
	wg.Go(func() {
		for range 30 {
			s.sweep(map[coverKey]bool{keys[0]: true}, nil)
			s.forgetMiss(keys[3], 0)
		}
	})
	wg.Go(func() {
		for range 300 {
			for _, k := range keys {
				s.state(k)
				if data, hash, _, ok := s.thumb(k); ok && (len(data) == 0 || hash == "") {
					t.Error("a rendition read back empty")
				}
				s.fetched(k)
			}
			s.atCap()
			s.candidateCover(coverRelease2, coverGroup1)
		}
	})
	wg.Wait()
	var sum int64
	for k, rec := range s.index {
		if k.candidate() {
			sum += rec.bytes
		}
		for _, p := range s.files(k, rec) {
			if _, err := os.Stat(p); err != nil {
				t.Errorf("the index names %s, which is not on disk: %v", filepath.Base(p), err)
			}
		}
	}
	if sum != s.used {
		t.Errorf("the store counts %d bytes and holds %d", s.used, sum)
	}
	if names := storeFiles(t, s.dir); len(names) != len(s.index)*2-countMisses(s) {
		t.Errorf("the folder holds %v for %d keys", names, len(s.index))
	}
}

func countMisses(s *candidateCoverStore) int {
	n := 0
	for _, rec := range s.index {
		if rec.miss {
			n++
		}
	}
	return n
}

// coverSweepFixture is a service whose cover store runs on a test clock.
type coverSweepFixture struct {
	ctx   context.Context
	svc   *Library
	uc    *UserCtx
	s     *candidateCoverStore
	clock *coverClock
}

func openCoverSweepFixture(t *testing.T) coverSweepFixture {
	t.Helper()
	ctx, svc, uc := newAdminFixture(t)
	clock := newCoverClock()
	svc.Ingest.candidateCovers.now = clock.now
	return coverSweepFixture{ctx: ctx, svc: svc, uc: uc, s: svc.Ingest.candidateCovers, clock: clock}
}

// entry stores a review entry offering cands.
func (f coverSweepFixture) entry(t *testing.T, id, kind, status string, cands ...reviewCandidateDoc) {
	t.Helper()
	raw, err := json.Marshal(reviewPayload{Candidates: cands})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.db.InsertReviewEntry(f.ctx, wdb.ReviewEntry{
		ID: id, Kind: kind, Status: status, MediaType: "music", Origin: reviewOriginUpload,
		Payload: string(raw), CreatedAtNS: time.Now().UnixNano(),
	}); err != nil {
		t.Fatal(err)
	}
}

func (f coverSweepFixture) decide(t *testing.T, id, status string) {
	t.Helper()
	e, err := f.svc.db.ReviewEntryByID(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	markDecided(&e, status, f.uc.ID)
	if err := f.svc.db.UpdateReviewEntry(f.ctx, e); err != nil {
		t.Fatal(err)
	}
}

// A key a pending entry names stays however old it is. Once the entry is
// decided its covers and misses go a day after it last named them, not
// before, and what no entry named goes a day after it was written.
func TestADecidedEntrysCoversAreSweptADayLater(t *testing.T) {
	t.Parallel()
	f := openCoverSweepFixture(t)
	release := mustKey(releaseCoverKey(coverRelease1))
	group := mustKey(groupCoverKey(coverGroup1))
	missing := mustKey(releaseCoverKey(coverRelease2))
	unnamed := mustKey(releaseCoverKey(coverRelease3))
	f.entry(t, "rv-01SWEEP", reviewKindMatch, reviewPending,
		reviewCandidateDoc{MBID: coverRelease1, ReleaseGroupMBID: strings.ToUpper(coverGroup1)},
		reviewCandidateDoc{MBID: coverRelease2})
	putCoverOK(t, f.s, release, coverImage(t, 64, 64, 1, false), coverBackground)
	putCoverOK(t, f.s, group, coverImage(t, 64, 64, 2, false), coverBackground)
	putCoverOK(t, f.s, unnamed, coverImage(t, 64, 64, 3, false), coverBackground)
	if err := f.s.putMiss(missing); err != nil {
		t.Fatal(err)
	}

	f.clock.advance(3 * coverNamedTTL)
	f.svc.Ingest.sweepCandidateCovers(f.ctx)
	for _, k := range []coverKey{release, group, missing} {
		if st := f.s.state(k); !st.stored && !st.miss {
			t.Errorf("%s, named by a pending entry, was swept", k.stem())
		}
	}
	if st := f.s.state(unnamed); st.stored {
		t.Error("a cover no entry named for three days survived the sweep")
	}

	f.decide(t, "rv-01SWEEP", reviewApplied)
	f.clock.advance(coverNamedTTL - time.Minute)
	f.svc.Ingest.sweepCandidateCovers(f.ctx)
	for _, k := range []coverKey{release, group, missing} {
		if st := f.s.state(k); !st.stored && !st.miss {
			t.Errorf("%s was swept less than a day after it was last named", k.stem())
		}
	}
	f.clock.advance(2 * time.Minute)
	f.svc.Ingest.sweepCandidateCovers(f.ctx)
	for _, k := range []coverKey{release, group, missing} {
		if st := f.s.state(k); st.stored || st.miss {
			t.Errorf("%s outlived a day unnamed", k.stem())
		}
		if names := keyFiles(t, f.s.dir, k); len(names) != 0 {
			t.Errorf("%s left %v on disk", k.stem(), names)
		}
	}
}

// When a key was last named survives a restart in its files' mtime, which
// the sweep moves on only once it is hours behind, not on every pass.
func TestTheLastNamedTimeSurvivesARestart(t *testing.T) {
	t.Parallel()
	f := openCoverSweepFixture(t)
	release := mustKey(releaseCoverKey(coverRelease1))
	f.entry(t, "rv-01NAMED", reviewKindMatch, reviewPending, reviewCandidateDoc{MBID: coverRelease1})
	written := f.clock.at
	putCoverOK(t, f.s, release, coverImage(t, 64, 64, 1, false), coverBackground)
	mtimes := func() []time.Time {
		var out []time.Time
		for _, n := range keyFiles(t, f.s.dir, release) {
			fi, err := os.Stat(filepath.Join(f.s.dir, n))
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, fi.ModTime())
		}
		return out
	}

	f.clock.advance(time.Hour)
	f.svc.Ingest.sweepCandidateCovers(f.ctx)
	for _, m := range mtimes() {
		if !m.Equal(written) {
			t.Errorf("an hour on, the sweep moved an mtime to %v", m)
		}
	}
	f.clock.advance(coverTouchEvery)
	named := f.clock.at
	f.svc.Ingest.sweepCandidateCovers(f.ctx)
	for _, m := range mtimes() {
		if !m.Equal(named) {
			t.Errorf("hours on, an mtime reads %v, want %v", m, named)
		}
	}
	f.decide(t, "rv-01NAMED", reviewApplied)

	// Read back as written, the cover would go a day after it was written
	// plus the touch interval. It was named well after that.
	again := openCoverStore(t, f.s.dir, f.clock)
	f.svc.Ingest.candidateCovers = again
	f.clock.at = written.Add(coverTouchEvery + coverNamedTTL + time.Hour)
	f.svc.Ingest.sweepCandidateCovers(f.ctx)
	if !again.state(release).stored {
		t.Error("a restart lost when the cover was last named")
	}
	f.clock.at = named.Add(coverTouchEvery + coverNamedTTL)
	f.svc.Ingest.sweepCandidateCovers(f.ctx)
	if again.state(release).stored {
		t.Error("the cover outlived a day unnamed after the restart")
	}
}

// An entry's own picture stays while its staged files stand: the entry
// pending, or a skipped import whose staging is still there. It goes once
// the entry is gone or decided otherwise, and one younger than an hour
// stays whatever the database says, as does a temp file.
func TestAnEntrysPictureGoesWithItsStagedFiles(t *testing.T) {
	t.Parallel()
	f := openCoverSweepFixture(t)
	f.entry(t, "rv-01PEND", reviewKindImport, reviewPending)
	f.entry(t, "rv-01DONE", reviewKindImport, reviewAsIs)
	f.entry(t, "rv-01SKIPSTAGED", reviewKindImport, reviewSkipped)
	f.entry(t, "rv-01SKIPGONE", reviewKindImport, reviewSkipped)
	for _, u := range []struct{ id, entry string }{{"up-staged", "rv-01SKIPSTAGED"}, {"up-gone", "rv-01SKIPGONE"}} {
		if err := f.svc.db.InsertUpload(f.ctx, wdb.Upload{ID: u.id, UserID: f.uc.ID, FileName: u.id + ".flac",
			State: uploadStaged, ReviewEntryID: u.entry, CreatedAtNS: time.Now().UnixNano()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(f.svc.Ingest.stagingDir, "up-staged"), 0o755); err != nil {
		t.Fatal(err)
	}
	picture := coverImage(t, 64, 64, 7, false)
	for _, id := range []string{"rv-01PEND", "rv-01DONE", "rv-01SKIPSTAGED", "rv-01SKIPGONE", "rv-01ORPHAN"} {
		if _, err := f.s.putEntryPicture(id, picture); err != nil {
			t.Fatal(err)
		}
	}
	f.clock.advance(2 * coverInFlight)
	// An opener's picture written just ahead of its row.
	if _, err := f.s.putEntryPicture("rv-01OPENING", picture); err != nil {
		t.Fatal(err)
	}
	oldTemp := filepath.Join(f.s.dir, ".release-x.tmp1")
	newTemp := filepath.Join(f.s.dir, ".release-y.tmp2")
	for path, age := range map[string]time.Duration{oldTemp: 2 * coverInFlight, newTemp: time.Minute} {
		if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := f.clock.at.Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	f.clock.advance(time.Minute)

	f.svc.Ingest.sweepCandidateCovers(f.ctx)
	for id, want := range map[string]bool{
		"rv-01PEND": true, "rv-01SKIPSTAGED": true, "rv-01OPENING": true,
		"rv-01DONE": false, "rv-01SKIPGONE": false, "rv-01ORPHAN": false,
	} {
		k := mustKey(entryCoverKey(id))
		if got := f.s.state(k).stored; got != want {
			t.Errorf("%s kept = %v, want %v", id, got, want)
		}
		if got := len(keyFiles(t, f.s.dir, k)) > 0; got != want {
			t.Errorf("%s on disk = %v, want %v", id, got, want)
		}
	}
	if _, err := os.Stat(oldTemp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a temp file two hours old survived: %v", err)
	}
	if _, err := os.Stat(newTemp); err != nil {
		t.Errorf("a temp file a minute old was swept: %v", err)
	}
}

// Candidates read with the hash of the cover each shows, its release's
// else its group's, and the payload is never written for it.
func TestReviewCandidatesReadWithTheirStoredCovers(t *testing.T) {
	t.Parallel()
	f := openCoverSweepFixture(t)
	cands := []reviewCandidateDoc{
		{MBID: coverRelease1, ReleaseGroupMBID: coverGroup1},
		{MBID: coverRelease2, ReleaseGroupMBID: coverGroup1},
		{MBID: coverRelease3},
	}
	f.entry(t, "rv-01READ", reviewKindMatch, reviewPending, cands...)
	before, err := f.svc.db.ReviewEntryByID(f.ctx, "rv-01READ")
	if err != nil {
		t.Fatal(err)
	}
	own := putCoverOK(t, f.s, mustKey(releaseCoverKey(coverRelease1)), coverImage(t, 64, 64, 1, false), coverBackground)
	groups := putCoverOK(t, f.s, mustKey(groupCoverKey(coverGroup1)), coverImage(t, 64, 64, 2, false), coverBackground)
	if err := f.s.putMiss(mustKey(releaseCoverKey(coverRelease2))); err != nil {
		t.Fatal(err)
	}
	d, err := f.svc.Ingest.GetReviewEntry(f.ctx, f.uc, "rv-01READ")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{own, groups, ""}; !slices.Equal(d.CandidateArt, want) {
		t.Errorf("candidate art = %v, want %v", d.CandidateArt, want)
	}
	after, err := f.svc.db.ReviewEntryByID(f.ctx, "rv-01READ")
	if err != nil {
		t.Fatal(err)
	}
	if after.Payload != before.Payload {
		t.Error("reading the covers wrote the payload")
	}

	got, err := f.svc.Ingest.ReviewCandidateArt(f.ctx, f.uc, "rv-01READ", strings.ToUpper(coverRelease2))
	if err != nil || got.Hash != groups || got.Format != "png" || len(got.Bytes) == 0 {
		t.Errorf("the group's cover through the second candidate = %+v, %v", got.Hash, err)
	}
	for _, mbid := range []string{coverRelease3, coverRelease4} {
		if _, err := f.svc.Ingest.ReviewCandidateArt(f.ctx, f.uc, "rv-01READ", mbid); KindOf(err) != KindNotFound {
			t.Errorf("candidate art for %s = %v, want not found", mbid, err)
		}
	}
}
