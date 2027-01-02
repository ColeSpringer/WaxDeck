package service

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/read"
	"github.com/colespringer/waxbin/source"
	waxlabel "github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxdeck/fixtures"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

const (
	approvedRelease = "6a1f4c2e-8b3d-4e5f-9a0b-1c2d3e4f5a6b"
	approvedGroup   = "7b2e5d3f-9c4e-4f60-8b1c-2d3e4f5a6b7c"
	approvedTrack   = "8c3f6e40-ad5f-4071-9c2d-3e4f5a6b7c8d"
	rematchRelease  = "9d4a7f51-be60-4182-ad3e-4f5a6b7c8d9e"
	rematchGroup    = "ae5b8062-cf71-4293-be4f-5a6b7c8d9eaf"
	fakeArchive     = "https://archive.test"
)

// fakeReleaseCovers answers the covers it holds, each call after delay
// unless the caller's deadline comes first, and counts what it was asked
// and how long the asking took. A cover it lacks is the archive's miss,
// or fail when set: the archive not answering.
type fakeReleaseCovers struct {
	front, group map[string][]byte
	// large is the 1200 px front, by release, where it differs from front.
	large map[string][]byte
	delay time.Duration
	fail  error

	mu    sync.Mutex
	asked []string
	spent time.Duration
}

func (f *fakeReleaseCovers) wait(ctx context.Context, what string) error {
	start := time.Now()
	defer func() {
		f.mu.Lock()
		f.asked = append(f.asked, what)
		f.spent += time.Since(start)
		f.mu.Unlock()
	}()
	if f.delay == 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(f.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (f *fakeReleaseCovers) FrontCover(ctx context.Context, mbid string) ([]byte, string, error) {
	if err := f.wait(ctx, "release/"+mbid); err != nil {
		return nil, "", err
	}
	if b, ok := f.front[mbid]; ok {
		return b, "image/png", nil
	}
	return nil, "", f.miss()
}

func (f *fakeReleaseCovers) GroupFrontCover(ctx context.Context, mbid string) ([]byte, string, error) {
	if err := f.wait(ctx, "release-group/"+mbid); err != nil {
		return nil, "", err
	}
	if b, ok := f.group[mbid]; ok {
		return b, "image/png", nil
	}
	return nil, "", f.miss()
}

func (f *fakeReleaseCovers) LargeFront(ctx context.Context, mbid string) (providers.Front, error) {
	data, mime, err := f.FrontCover(ctx, mbid)
	if b, ok := f.large[mbid]; ok && ctx.Err() == nil {
		data, mime, err = b, "image/png", nil
	}
	return providers.Front{Data: data, MIME: mime, URL: fakeArchive + "/release/" + mbid + "/front-1200"}, err
}

func (f *fakeReleaseCovers) LargeGroupFront(ctx context.Context, mbid string) (providers.Front, error) {
	data, mime, err := f.GroupFrontCover(ctx, mbid)
	return providers.Front{Data: data, MIME: mime, URL: fakeArchive + "/release-group/" + mbid + "/front-1200"}, err
}

func (f *fakeReleaseCovers) miss() error {
	if f.fail != nil {
		return f.fail
	}
	return providers.ErrNoCover
}

func (f *fakeReleaseCovers) FrontCoverURL(mbid string) string {
	return fakeArchive + "/release/" + mbid + "/front-500"
}

func (f *fakeReleaseCovers) GroupFrontCoverURL(mbid string) string {
	return fakeArchive + "/release-group/" + mbid + "/front-500"
}

func (f *fakeReleaseCovers) spentAsking() (time.Duration, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.spent, append([]string(nil), f.asked...)
}

type approvalFixture struct {
	ctx    context.Context
	svc    *Library
	uc     *UserCtx
	it     *model.ItemView
	path   string
	root   string
	covers *fakeReleaseCovers
}

type approvalSetup struct {
	origin    model.SourceType // its picture marked as a download's when not manual
	picture   []byte           // the file's front picture; none when nil
	covers    *fakeReleaseCovers
	archive   ReleaseCovers // in place of covers, a real archive client
	providers []enrich.Provider
	artists   []string // the file's ARTIST, repeated for several; one when nil
	managed   bool     // the root takes imports
}

// openApprovalFixture is one scanned track under a server with a youtube
// source provider and the given release covers.
func openApprovalFixture(t *testing.T, s approvalSetup) approvalFixture {
	t.Helper()
	var root, path string
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) {
		c.SourceProviders = []source.Provider{registeredSource{typ: model.SourceYouTube}}
		if s.covers != nil {
			c.ReleaseCovers = s.covers
		}
		if s.archive != nil {
			c.ReleaseCovers = s.archive
		}
		c.EnrichmentProviders = s.providers
		c.Roots[0].Managed = s.managed
		root = c.Roots[0].Path
		paths, err := fixtures.Generate(root, fixtures.Spec{
			Name: "approved", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
			Tags: map[string]string{"TITLE": "Approved Cut", "ARTIST": "Test Ensemble", "ALBUM": "Loose Album"},
		})
		if err != nil {
			t.Fatal(err)
		}
		path = paths[0]
		if s.picture != nil {
			replacePicture(t, path, s.picture)
		}
		if len(s.artists) > 0 {
			setFileTag(t, path, tag.Artist, s.artists...)
		}
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	_, pid := fixtureTrackPID(t, ctx, svc, uc, "Approved Cut")
	if s.origin != "" {
		if err := svc.lib.SetAcquisition(ctx, pid, model.AcquisitionInput{
			SourceType: s.origin, SourceURL: "https://www.youtube.test/watch?v=abc123",
		}, waxbin.AcquisitionEditOptions{Lock: model.LockOff}); err != nil {
			t.Fatal(err)
		}
		if s.origin != model.SourceManual && s.picture != nil {
			markThumbnail(t, ctx, svc, pid)
		}
	}
	it, err := svc.lib.Get(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	return approvalFixture{ctx: ctx, svc: svc, uc: uc, it: it, path: path, root: root, covers: s.covers}
}

func approvedCandidate() reviewCandidateDoc {
	return reviewCandidateDoc{
		MBID: approvedRelease, ReleaseGroupMBID: approvedGroup,
		Title: "The Release", Artist: "The Release Artist", TrackCount: 1, SimilarityPct: 97,
		Pairings: []reviewPairingDoc{{TrackIndex: 0, Position: 1, Title: "Approved Cut", RecordingMBID: approvedTrack}},
	}
}

// pendingMatch opens a pending entry over items, as a scan does, offering cand.
func pendingMatch(t *testing.T, ctx context.Context, svc *Library, cand reviewCandidateDoc, items ...*model.ItemView) wdb.ReviewEntry {
	t.Helper()
	payload := reviewPayload{Candidates: []reviewCandidateDoc{cand}}
	for _, it := range items {
		payload.Tracks = append(payload.Tracks, reviewTrackDoc{PID: string(it.PID), Path: string(it.Path), Title: it.Title})
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	e := wdb.ReviewEntry{
		ID: newReviewID(), Kind: reviewKindMatch, Status: reviewPending, MediaType: "music",
		Origin: reviewOriginScan, Title: cand.Title, TrackCount: len(items),
		BestMBID: cand.MBID, Payload: string(raw), CreatedAtNS: time.Now().UnixNano(),
	}
	if err := svc.db.InsertReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
	return e
}

func (f approvalFixture) approve(t *testing.T) (string, []string) {
	t.Helper()
	return f.approveAs(t, approvedCandidate())
}

// approveAs approves cand over the fixture's track and pays what that owes,
// and answers the warnings the entry keeps then.
func (f approvalFixture) approveAs(t *testing.T, cand reviewCandidateDoc) (string, []string) {
	t.Helper()
	dto, _ := f.decide(t, cand)
	return dto.ID, paidWarnings(t, f.ctx, f.svc, dto.ID)
}

// paidWarnings runs the cover worker until nothing is due, and answers what an
// entry keeps of its warnings then.
func paidWarnings(t *testing.T, ctx context.Context, svc *Library, id string) []string {
	t.Helper()
	drainCovers(t, ctx, svc)
	_, p := decidedEntry(t, ctx, svc, id)
	return p.Warnings
}

func (f approvalFixture) front(t *testing.T) *model.ArtProvenance {
	t.Helper()
	prov, err := f.svc.lib.ArtProvenance(f.ctx, model.EntityRef{Type: model.ArtTrack, PID: f.it.PID}, model.ArtRoleFront)
	if err != nil {
		return nil
	}
	return prov
}

func (f approvalFixture) locked(t *testing.T) bool {
	t.Helper()
	locked, err := f.svc.lib.ArtLocked(f.ctx, model.ArtTrack, f.it.PID, model.ArtRoleFront)
	if err != nil {
		t.Fatal(err)
	}
	return locked
}

// storeCover puts a release's cover in the store, as the worker does for the
// review rows.
func (f approvalFixture) storeCover(t *testing.T, release string, data []byte) {
	t.Helper()
	putCoverOK(t, f.svc.Ingest.candidateCovers, mustKey(releaseCoverKey(release)), data, coverBackground)
}

// filePicture is the front picture the file itself carries.
func filePicture(t *testing.T, path string) []byte {
	t.Helper()
	doc, err := waxlabel.ParseFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range doc.Pictures() {
		if p.Type == waxlabel.PicFrontCover {
			return p.Data
		}
	}
	return nil
}

// fileTags is every value the file itself carries under key.
func fileTags(t *testing.T, path string, key tag.Key) []string {
	t.Helper()
	doc, err := waxlabel.ParseFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	vals, _ := doc.Get(key)
	return vals
}

// setFileTag writes values under key into the file.
func setFileTag(t *testing.T, path string, key tag.Key, values ...string) {
	t.Helper()
	doc, err := waxlabel.ParseFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	ed := doc.Edit()
	ed.Set(key, values...)
	plan, err := ed.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := plan.Execute(context.Background(), waxlabel.SaveBack()); err != nil {
		t.Fatal(err)
	}
}

// artistCredits is the names an item credits as its performing artists,
// in order.
func artistCredits(t *testing.T, ctx context.Context, svc *Library, item model.PID) []string {
	t.Helper()
	credits, err := svc.lib.Credits(ctx, item)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range credits {
		if c.Role == model.RoleArtist {
			names = append(names, c.Name)
		}
	}
	return names
}

func hasWarning(warnings []string, part string) bool {
	for _, w := range warnings {
		if strings.Contains(w, part) {
			return true
		}
	}
	return false
}

// An approval replaces a download's thumbnail with the release's front,
// attributed to the archive and keyed on the release, locked, and
// written into the file; the album records the release and its group.
func TestApprovalReplacesADownloadsThumbnailWithTheReleaseCover(t *testing.T) {
	t.Parallel()
	release := thumbnailPNG(t, 30)
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: release}},
	})
	if got := rankOf(f.ctx, f.svc, f.it.PID); got != artRankDownload {
		t.Fatalf("the thumbnail ranks %d before the approval, want %d", got, artRankDownload)
	}
	_, warnings := f.approve(t)
	if hasWarning(warnings, "cover") {
		t.Errorf("warnings = %v, want none about the cover", warnings)
	}
	prov := f.front(t)
	if prov == nil || prov.Source != model.SourceEnrichment || prov.Provider != enrich.ProviderCoverArt ||
		prov.SourceURL != fakeArchive+"/release/"+approvedRelease+"/front-1200" {
		t.Fatalf("front = %+v, want the archive's release front", prov)
	}
	if !f.locked(t) {
		t.Error("the approval's cover is not locked")
	}
	if got := artRank(prov, false); got != artRankRelease {
		t.Errorf("the approval's cover ranks %d unlocked, want %d", got, artRankRelease)
	}
	if !bytes.Equal(filePicture(t, f.path), release) {
		t.Error("the file's picture is not the release's front")
	}
	it, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	if it.AlbumMBID != approvedRelease || it.ReleaseGroupMBID != approvedGroup {
		t.Errorf("album ids = %q / %q, want the release and its group", it.AlbumMBID, it.ReleaseGroupMBID)
	}
}

// The approval's cover keeps the archive's label through a forced rescan
// that re-reads it from the file.
func TestAnApprovalsCoverKeepsItsLabelThroughAForcedRescan(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}},
	})
	f.approve(t)
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
		t.Fatal(err)
	}
	d, err := f.svc.Reads.Item(f.ctx, f.uc, apiPID(PrefixTrack, f.it.PID))
	if err != nil {
		t.Fatal(err)
	}
	if d.ArtSource.Source != string(model.SourceEnrichment) || d.ArtSource.Provider != enrich.ProviderCoverArt {
		t.Errorf("artSource after a forced rescan = %+v, want the archive's", d.ArtSource)
	}
}

// With no release front the group's is taken.
func TestApprovalFallsBackToTheGroup(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
		covers: &fakeReleaseCovers{group: map[string][]byte{approvedGroup: thumbnailPNG(t, 70)}},
	})
	f.approve(t)
	wantFront(t, "approved", f.front(t), fakeArchive+"/release-group/"+approvedGroup+"/front-1200")
	if !f.locked(t) {
		t.Error("the group front is not locked")
	}
}

// A person's cover, a locked cover, and an upload's own art all stay.
func TestApprovalKeepsCoversItMayNotReplace(t *testing.T) {
	t.Parallel()
	covers := func() *fakeReleaseCovers {
		return &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}}
	}
	for _, tc := range []struct {
		name  string
		setup approvalSetup
		prep  func(t *testing.T, f approvalFixture)
	}{
		{"a person's cover", approvalSetup{origin: model.SourceYouTube, picture: thumbnailPNG(t, 200)},
			func(t *testing.T, f approvalFixture) {
				if err := f.svc.lib.SetItemArt(f.ctx, f.it.PID, model.ArtRoleFront, thumbnailPNG(t, 120),
					waxbin.ArtEditOptions{Source: model.SourceUser, Lock: model.LockOff}); err != nil {
					t.Fatal(err)
				}
			}},
		{"a locked thumbnail", approvalSetup{origin: model.SourceYouTube, picture: thumbnailPNG(t, 200)},
			func(t *testing.T, f approvalFixture) {
				if _, err := f.svc.lib.SetArtLock(f.ctx, model.ArtTrack, f.it.PID, model.ArtRoleFront, true, waxbin.LockOptions{}); err != nil {
					t.Fatal(err)
				}
			}},
		{"an upload's embedded art", approvalSetup{origin: model.SourceManual, picture: thumbnailPNG(t, 200)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.setup.covers = covers()
			f := openApprovalFixture(t, tc.setup)
			if tc.prep != nil {
				tc.prep(t, f)
			}
			before := f.front(t)
			_, warnings := f.approve(t)
			after := f.front(t)
			if before == nil || after == nil || after.SourceHash != before.SourceHash || after.Source != before.Source {
				t.Fatalf("front %+v became %+v, want it kept", before, after)
			}
			if hasWarning(warnings, "cover") {
				t.Errorf("warnings = %v, want none: the cover was not the approval's to replace", warnings)
			}
			if _, asked := f.covers.spentAsking(); len(asked) != 0 {
				t.Errorf("the archive was asked %v for a cover nobody would take", asked)
			}
		})
	}
}

// A release no source has a cover for leaves the thumbnail, still the
// download's, and says so.
func TestApprovalMissLeavesTheThumbnailAndWarns(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200), covers: &fakeReleaseCovers{},
	})
	before := f.front(t)
	_, warnings := f.approve(t)
	if after := f.front(t); after == nil || after.SourceHash != before.SourceHash {
		t.Fatalf("front became %+v, want the thumbnail kept", after)
	}
	if got := rankOf(f.ctx, f.svc, f.it.PID); got != artRankDownload {
		t.Errorf("the kept thumbnail ranks %d, want %d (the download's, open to a later cover)", got, artRankDownload)
	}
	if f.locked(t) {
		t.Error("a missed cover locked the thumbnail")
	}
	if !hasWarning(warnings, "no cover found") {
		t.Errorf("warnings = %v, want the missing cover named", warnings)
	}
}

// Without the archive (matching off) an approval fetches no cover and
// says nothing about one.
func TestApprovalWithoutReleaseCoversLeavesArtAlone(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{origin: model.SourceYouTube, picture: thumbnailPNG(t, 200)})
	before := f.front(t)
	_, warnings := f.approve(t)
	if after := f.front(t); after == nil || after.SourceHash != before.SourceHash {
		t.Fatalf("front became %+v, want it kept", after)
	}
	if hasWarning(warnings, "cover") {
		t.Errorf("warnings = %v, want none about a cover", warnings)
	}
}

// A revert puts the thumbnail back as it was, unlocked and the
// download's again, in the catalog and the file, forgets the release
// identity, and drops the kept bytes.
func TestRevertRestoresTheThumbnail(t *testing.T) {
	t.Parallel()
	thumb := thumbnailPNG(t, 200)
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumb,
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}},
	})
	before := f.front(t)
	id, _ := f.approve(t)
	kept := filepath.Join(f.svc.Ingest.reviewCoverDir, id)
	if entries, err := os.ReadDir(kept); err != nil || len(entries) != 1 {
		t.Fatalf("kept fronts for the entry = %v (%v), want one", entries, err)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	after := f.front(t)
	if after == nil || after.SourceHash != before.SourceHash || after.Source != model.SourceTag {
		t.Fatalf("front after the revert = %+v, want the thumbnail as it was (%+v)", after, before)
	}
	if f.locked(t) {
		t.Error("the restored thumbnail is locked")
	}
	if got := rankOf(f.ctx, f.svc, f.it.PID); got != artRankDownload {
		t.Errorf("the restored thumbnail ranks %d, want %d", got, artRankDownload)
	}
	if !bytes.Equal(filePicture(t, f.path), thumb) {
		t.Error("the file's picture is not the thumbnail again")
	}
	it, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	if it.AlbumMBID != "" || it.ReleaseGroupMBID != "" {
		t.Errorf("album ids after the revert = %q / %q, want none", it.AlbumMBID, it.ReleaseGroupMBID)
	}
	if _, err := os.Stat(kept); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the kept fronts outlived the revert: %v", err)
	}
}

// TestRevertAfterACatalogRepairKeepsTheThumbnailAPlaceholder: once the
// release cover replaced it, no row maps the download's thumbnail, so a
// catalog repair's art sweep drops its placeholder mark; the revert puts
// the mark back with the bytes, and the thumbnail still reads as the
// download's.
func TestRevertAfterACatalogRepairKeepsTheThumbnailAPlaceholder(t *testing.T) {
	t.Parallel()
	thumb := thumbnailPNG(t, 200)
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumb,
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}},
	})
	if before := f.front(t); before == nil || !before.Placeholder {
		t.Fatalf("front before the approval = %+v, want a placeholder", before)
	}
	id, _ := f.approve(t)
	if _, _, err := f.svc.lib.GCArt(f.ctx); err != nil {
		t.Fatalf("the repair's art sweep: %v", err)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if after := f.front(t); after == nil || !after.Placeholder {
		t.Fatalf("front after the revert = %+v, want the thumbnail a placeholder again", after)
	}
	blob, err := f.svc.Reads.Art(f.ctx, f.uc, apiPID(PrefixTrack, f.it.PID), string(model.ArtRoleFront), 0)
	if err != nil {
		t.Fatal(err)
	}
	if blob.Source.Source != "acquisition" || blob.Source.Provider != "youtube" {
		t.Errorf("the restored thumbnail reads as %s/%s, want acquisition/youtube", blob.Source.Source, blob.Source.Provider)
	}
	if got := rankOf(f.ctx, f.svc, f.it.PID); got != artRankDownload {
		t.Errorf("the restored thumbnail ranks %d, want %d", got, artRankDownload)
	}
}

// A cover the approval gave an item that had none goes with the revert.
func TestRevertRemovesACoverTheApprovalAdded(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}},
	})
	if f.front(t) != nil {
		t.Fatal("the fixture already has a cover")
	}
	id, _ := f.approve(t)
	if prov := f.front(t); prov == nil || prov.Provider != enrich.ProviderCoverArt {
		t.Fatalf("front after the approval = %+v, want the release's", prov)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if prov := f.front(t); prov != nil {
		t.Errorf("front after the revert = %+v, want none", prov)
	}
	if f.locked(t) {
		t.Error("the emptied slot is locked")
	}
	if filePicture(t, f.path) != nil {
		t.Error("the file still carries the approval's picture")
	}
}

// A matching library applying a match on its own takes the same path.
func TestAutoApplyAppliesTheReleaseCover(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}},
	})
	e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.it)
	var payload reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	f.svc.Ingest.autoApplyEntry(f.ctx, &e, &payload, e.BestMBID, false)
	if status, _ := decidedEntry(t, f.ctx, f.svc, e.ID); status != reviewAutoApplied {
		t.Fatalf("entry = %s, want auto-applied", status)
	}
	drainCovers(t, f.ctx, f.svc)
	if prov := f.front(t); prov == nil || prov.Provider != enrich.ProviderCoverArt || !f.locked(t) {
		t.Fatalf("front = %+v, want the release's, locked", prov)
	}
}

// The cover store's cap has no say in what an approval owes, and the large
// picture never goes into the store.
func TestAnOwedCoverIsPaidAtTheCoverStoresCap(t *testing.T) {
	t.Parallel()
	release := thumbnailPNG(t, 30)
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: release}},
	})
	s := f.svc.Ingest.candidateCovers
	named := mustKey(releaseCoverKey(coverRelease1))
	pendingCovers(t, f.ctx, f.svc, "rv-01NAMED", "", time.Now().UnixNano(), coverCand(coverRelease1, ""))
	putCoverOK(t, s, named, thumbnailPNG(t, 10), coverBackground)
	s.mu.Lock()
	s.capBytes = s.used
	s.mu.Unlock()
	f.approve(t)
	if _, asked := f.covers.spentAsking(); !slices.Equal(asked, []string{"release/" + approvedRelease}) {
		t.Errorf("asked %v, want the release's front", asked)
	}
	if !bytes.Equal(filePicture(t, f.path), release) {
		t.Error("the file's picture is not the release's front")
	}
	if !s.state(named).stored || s.state(mustKey(releaseCoverKey(approvedRelease))).stored {
		t.Error("the store gave the named cover up, or kept the approval's")
	}
}

// In a read-only library the cover reaches the catalog alone: the file
// keeps its picture, owing the new one, and the approval stands.
func TestApprovalInAReadOnlyLibraryKeepsTheFile(t *testing.T) {
	t.Parallel()
	thumb := thumbnailPNG(t, 200)
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumb,
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}},
	})
	if err := f.svc.Settings.LibraryReadOnlySet(f.ctx, f.uc, libraryAt(t, f.ctx, f.svc, f.root).PID, true); err != nil {
		t.Fatal(err)
	}
	f.approve(t)
	if prov := f.front(t); prov == nil || prov.Provider != enrich.ProviderCoverArt || !f.locked(t) {
		t.Fatalf("front = %+v, want the release's in the catalog, locked", prov)
	}
	if !bytes.Equal(filePicture(t, f.path), thumb) {
		t.Error("a read-only library's file took the new picture")
	}
}

// The approval writes the release and group ids into the file, and the
// approved album keeps its pid through a forced re-read of it.
func TestApprovedReleaseIdentitySurvivesAReRead(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
	if _, warnings := f.approve(t); hasWarning(warnings, "not written") {
		t.Errorf("warnings = %v, want every write landed", warnings)
	}
	approved, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	if approved.AlbumMBID != approvedRelease || approved.AlbumPID == "" {
		t.Fatalf("approved album = %q (%s), want the release recorded", approved.AlbumMBID, approved.AlbumPID)
	}
	if got := fileTag(t, f.path, tag.MBReleaseID); got != approvedRelease {
		t.Errorf("file release id = %q, want the release's", got)
	}
	if got := fileTag(t, f.path, tag.MBReleaseGroupID); got != approvedGroup {
		t.Errorf("file release group id = %q, want the group's", got)
	}
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
		t.Fatal(err)
	}
	// By title: the item itself is the catalog's to key.
	_, pid := fixtureTrackPID(t, f.ctx, f.svc, f.uc, "Approved Cut")
	it, err := f.svc.lib.Get(f.ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if it.PID != f.it.PID || it.AlbumPID != approved.AlbumPID {
		t.Errorf("after a forced re-read: item %s, album %s; want %s, %s kept", it.PID, it.AlbumPID, f.it.PID, approved.AlbumPID)
	}
	if it.AlbumMBID != approvedRelease || it.ReleaseGroupMBID != approvedGroup {
		t.Errorf("after a forced re-read: ids %q / %q, want the release's", it.AlbumMBID, it.ReleaseGroupMBID)
	}
}

// Kept fronts outlive no entry that could restore them: an open sweeps
// those of entries that are no longer applied.
func TestKeptFrontsOfSettledEntriesAreSwept(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}},
	})
	id, _ := f.approve(t)
	orphan := filepath.Join(f.svc.Ingest.reviewCoverDir, "rv-gone")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "x"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.svc.Ingest.sweepReviewCovers(f.ctx)
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the orphan's kept front survived the sweep: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.svc.Ingest.reviewCoverDir, id)); err != nil {
		t.Errorf("an applied entry's kept front was swept: %v", err)
	}
}

// An approval keeps the front it replaced for its revert. Once the item
// is deleted and a later entry takes it back, through a copy of the file
// carrying the recording id the approval gave it, that revert no longer
// reaches the item, so the front it kept goes: the later approval's own
// kept front stays.
func TestATakenBackItemDropsTheFrontAnEarlierApprovalKept(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200), managed: true,
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30), priorRelease: thumbnailPNG(t, 90)}},
	})
	older, _ := f.approve(t)
	kept := f.svc.Ingest.keptCoverPath(older, f.it.PID)
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("the approval kept no front: %v", err)
	}
	it, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(string(it.Path))
	if err != nil {
		t.Fatal(err)
	}
	again := filepath.Join(t.TempDir(), "approved.flac")
	if err := os.WriteFile(again, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Tools.DeleteItems(f.ctx, f.uc, []string{itemAPIPID(it)}, "trash", false); err != nil {
		t.Fatal(err)
	}

	entry, _ := downloadedEntry(t, f.ctx, f.svc, f.uc, newReviewID(), map[string]string{again: "https://www.youtube.test/watch?v=abc123"})
	cand := approvedCandidate()
	cand.MBID = priorRelease
	changeEntry(t, f.ctx, f.svc, entry.ID, func(_ *wdb.ReviewEntry, p *reviewPayload) {
		p.Candidates = []reviewCandidateDoc{cand}
	})
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, entry.ID, "approve", priorRelease, "", nil); err != nil {
		t.Fatalf("approving the file sent again: %v", err)
	}
	drainCovers(t, f.ctx, f.svc)
	row, err := f.svc.db.ReviewEntryByID(f.ctx, entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(row.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	if tr := payload.Tracks; len(tr) != 1 || tr[0].PID != string(f.it.PID) || tr[0].Joined {
		t.Fatalf("the file sent again landed as %+v, want the item it brought back, %s, as the entry's own", tr, f.it.PID)
	}
	if _, err := os.Stat(kept); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the earlier approval's kept front outlived the takeback: %v", err)
	}
	if _, err := os.Stat(f.svc.Ingest.keptCoverPath(entry.ID, f.it.PID)); err != nil {
		t.Errorf("the later approval's own kept front: %v, want it kept", err)
	}
}

const priorRelease = "1f2e3d4c-5b6a-4789-8a7b-6c5d4e3f2a1b"

// approvalTrack is one file of a multi-track fixture; other places it in
// a second library, picture is its front picture, none when nil, tags are
// what it carries beside its title, artist and album, and codec is FLAC
// when empty.
type approvalTrack struct {
	title, album string
	other        bool
	picture      []byte
	tags         map[string]string
	codec        fixtures.Codec
}

type tracksFixture struct {
	ctx   context.Context
	svc   *Library
	uc    *UserCtx
	items []*model.ItemView
	paths []string
	other string
}

// openApprovalTracks scans tracks, in order, under the given release
// covers.
func openApprovalTracks(t *testing.T, covers *fakeReleaseCovers, tracks ...approvalTrack) tracksFixture {
	t.Helper()
	return openApprovalTracksWith(t, covers, nil, tracks...)
}

// openApprovalTracksWith is openApprovalTracks with the configuration
// adjusted by with.
func openApprovalTracksWith(t *testing.T, covers *fakeReleaseCovers, with func(*Config), tracks ...approvalTrack) tracksFixture {
	t.Helper()
	var f tracksFixture
	f.ctx, f.svc, f.uc = openEnrichFixture(t, func(c *Config) {
		if covers != nil {
			c.ReleaseCovers = covers
		}
		if with != nil {
			with(c)
		}
		f.other = t.TempDir()
		c.Roots = append(c.Roots, Root{Name: "other", Path: f.other})
		for i, tr := range tracks {
			dir := c.Roots[0].Path
			if tr.other {
				dir = f.other
			}
			tags := map[string]string{"TITLE": tr.title, "ARTIST": "Test Ensemble"}
			if tr.album != "" {
				tags["ALBUM"] = tr.album
			}
			maps.Copy(tags, tr.tags)
			paths, err := fixtures.Generate(dir, fixtures.Spec{
				Name: fmt.Sprintf("cut%02d", i), Codec: cmp.Or(tr.codec, fixtures.CodecFLAC), Duration: time.Second, Tags: tags,
			})
			if err != nil {
				t.Fatal(err)
			}
			if tr.picture != nil {
				replacePicture(t, paths[0], tr.picture)
			}
			f.paths = append(f.paths, paths[0])
		}
	})
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	for _, tr := range tracks {
		_, pid := fixtureTrackPID(t, f.ctx, f.svc, f.uc, tr.title)
		it, err := f.svc.lib.Get(f.ctx, pid)
		if err != nil {
			t.Fatal(err)
		}
		f.items = append(f.items, it)
	}
	return f
}

func (f tracksFixture) front(t *testing.T, i int) *model.ArtProvenance {
	t.Helper()
	prov, err := f.svc.lib.ArtProvenance(f.ctx, model.EntityRef{Type: model.ArtTrack, PID: f.items[i].PID}, model.ArtRoleFront)
	if err != nil {
		return nil
	}
	return prov
}

func (f tracksFixture) item(t *testing.T, i int) *model.ItemView {
	t.Helper()
	it, err := f.svc.lib.Get(f.ctx, f.items[i].PID)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

// candidateOver is a release whose tracks pair with titles in order.
func candidateOver(release, group string, titles ...string) reviewCandidateDoc {
	c := approvedCandidate()
	c.MBID, c.ReleaseGroupMBID, c.TrackCount, c.Pairings = release, group, len(titles), nil
	for i, title := range titles {
		c.Pairings = append(c.Pairings, reviewPairingDoc{TrackIndex: i, Position: i + 1, Title: title})
	}
	return c
}

func mbidCuration(t *testing.T, ctx context.Context, svc *Library, et model.MergeEntity, pid model.PID) *model.EntityCuration {
	t.Helper()
	return curationOf(t, ctx, svc, et, pid, "mbid")
}

func curationOf(t *testing.T, ctx context.Context, svc *Library, et model.MergeEntity, pid model.PID, field string) *model.EntityCuration {
	t.Helper()
	rows, err := svc.lib.EntityCuration(ctx, et, pid)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		if rows[i].Field == field {
			return &rows[i]
		}
	}
	return nil
}

// A rematch approving another release takes over what the first approval
// recorded: the album's release ids, and the cover the first approval
// wrote and locked. A cover a person chose since is kept. A revert of the
// rematch puts the first approval's back as it stood.
func TestARematchApprovalTakesTheNewRelease(t *testing.T) {
	t.Parallel()
	first, second := thumbnailPNG(t, 30), thumbnailPNG(t, 60)
	setup := func(t *testing.T) approvalFixture {
		return openApprovalFixture(t, approvalSetup{
			origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
			covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: first, rematchRelease: second}},
		})
	}
	rematch := approvedCandidate()
	rematch.MBID, rematch.ReleaseGroupMBID = rematchRelease, rematchGroup
	t.Run("the new release", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		f.approve(t)
		firstFront := f.front(t)
		id, warnings := f.approveAs(t, rematch)
		if len(warnings) != 0 {
			t.Errorf("warnings = %v, want none", warnings)
		}
		it, err := f.svc.lib.Get(f.ctx, f.it.PID)
		if err != nil {
			t.Fatal(err)
		}
		if it.AlbumMBID != rematchRelease || it.ReleaseGroupMBID != rematchGroup {
			t.Errorf("album ids = %q / %q, want the rematched release and its group", it.AlbumMBID, it.ReleaseGroupMBID)
		}
		if prov := f.front(t); prov == nil || prov.SourceURL != fakeArchive+"/release/"+rematchRelease+"/front-1200" {
			t.Fatalf("front = %+v, want the rematched release's", prov)
		}
		if !f.locked(t) {
			t.Error("the rematched release's cover is not locked")
		}
		if !bytes.Equal(filePicture(t, f.path), second) {
			t.Error("the file's picture is not the rematched release's")
		}
		if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
			t.Fatalf("revert: %v", err)
		}
		if prov := f.front(t); prov == nil || prov.SourceHash != firstFront.SourceHash || !f.locked(t) {
			t.Errorf("front after the revert = %+v (locked %v), want the first approval's, locked", prov, f.locked(t))
		}
		if it, err = f.svc.lib.Get(f.ctx, f.it.PID); err != nil {
			t.Fatal(err)
		}
		if it.AlbumMBID != approvedRelease {
			t.Errorf("album id after the revert = %q, want the first approval's", it.AlbumMBID)
		}
		// The restored cover is the first approval's again: a later
		// approval may still replace it.
		f.approveAs(t, rematch)
		if prov := f.front(t); prov == nil || prov.SourceURL != fakeArchive+"/release/"+rematchRelease+"/front-1200" {
			t.Errorf("front after approving again = %+v, want the rematched release's", prov)
		}
	})
	t.Run("a person's cover in between", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		f.approve(t)
		// The person picks another cover and pins it.
		if err := f.svc.lib.SetItemArt(f.ctx, f.it.PID, model.ArtRoleFront, thumbnailPNG(t, 120), waxbin.ArtEditOptions{
			Source: model.SourceEnrichment, Provider: "deezer", Lock: model.LockOn, Force: true,
		}); err != nil {
			t.Fatal(err)
		}
		before := f.front(t)
		_, warnings := f.approveAs(t, rematch)
		if after := f.front(t); after == nil || after.SourceHash != before.SourceHash {
			t.Fatalf("front %+v became %+v, want the person's kept", before, after)
		}
		if hasWarning(warnings, "cover") {
			t.Errorf("warnings = %v, want none about the cover", warnings)
		}
		it, err := f.svc.lib.Get(f.ctx, f.it.PID)
		if err != nil {
			t.Fatal(err)
		}
		if it.AlbumMBID != rematchRelease {
			t.Errorf("album id = %q, want the rematched release", it.AlbumMBID)
		}
	})
}

// An item keeping a provider's cover lost nothing when the release has
// none: only an item left with a thumbnail or nothing is warned about.
func TestApprovalWarnsOnlyWhereNoBetterCoverStands(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
	if err := f.svc.lib.SetItemArt(f.ctx, f.it.PID, model.ArtRoleFront, thumbnailPNG(t, 90), waxbin.ArtEditOptions{
		Source: model.SourceEnrichment, Provider: "deezer", SourceURL: "https://cdn.deezer.test/cover/1.png", Lock: model.LockOff,
	}); err != nil {
		t.Fatal(err)
	}
	if got := rankOf(f.ctx, f.svc, f.it.PID); got != artRankGroup {
		t.Fatalf("the provider's cover ranks %d, want %d", got, artRankGroup)
	}
	_, warnings := f.approve(t)
	if hasWarning(warnings, "cover") {
		t.Errorf("warnings = %v, want none: the item keeps a provider's cover", warnings)
	}
	if _, asked := f.covers.spentAsking(); len(asked) != 1 {
		t.Errorf("the archive was asked %v, want the release front alone", asked)
	}
}

// A revert gives the album back the release id it had, attributed as it
// was; and leaves the album's ids alone once other items share it.
func TestRevertRestoresTheAlbumsIdsAsTheyWere(t *testing.T) {
	t.Parallel()
	t.Run("as attributed", func(t *testing.T) {
		t.Parallel()
		f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
		if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, f.it.AlbumPID, map[string]string{"mbid": priorRelease},
			waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: enrich.ProviderMusicBrainz, Lock: model.LockOff}); err != nil {
			t.Fatal(err)
		}
		id, _ := f.approve(t)
		approved, err := f.svc.lib.Get(f.ctx, f.it.PID)
		if err != nil {
			t.Fatal(err)
		}
		if approved.AlbumMBID != approvedRelease {
			t.Fatalf("approved album id = %q, want the release", approved.AlbumMBID)
		}
		if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
			t.Fatalf("revert: %v", err)
		}
		row := mbidCuration(t, f.ctx, f.svc, model.MergeAlbum, approved.AlbumPID)
		if row == nil || row.Value != priorRelease || row.Source != model.SourceEnrichment ||
			row.Provider != enrich.ProviderMusicBrainz || row.Locked {
			t.Errorf("album id after the revert = %+v, want %s from musicbrainz, unlocked", row, priorRelease)
		}
		if got := fileTag(t, f.path, tag.MBReleaseID); got != priorRelease {
			t.Errorf("file release id after the revert = %q, want %s", got, priorRelease)
		}
		if got := fileTag(t, f.path, tag.MBReleaseGroupID); got != "" {
			t.Errorf("file release group id after the revert = %q, want none", got)
		}
	})
	t.Run("shared since", func(t *testing.T) {
		t.Parallel()
		f := openApprovalTracks(t, &fakeReleaseCovers{},
			approvalTrack{title: "First Cut", album: "First Album"}, approvalTrack{title: "Second Cut", album: "Second Album"})
		e1 := pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, "First Cut"), f.items[0])
		if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e1.ID, "approve", "", "", nil); err != nil {
			t.Fatal(err)
		}
		e2 := pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, "Second Cut"), f.items[1])
		if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e2.ID, "approve", "", "", nil); err != nil {
			t.Fatal(err)
		}
		a, b := f.item(t, 0), f.item(t, 1)
		if a.AlbumPID != b.AlbumPID || b.AlbumMBID != approvedRelease {
			t.Fatalf("approved albums = %s / %s (%q), want one album recording the release", a.AlbumPID, b.AlbumPID, b.AlbumMBID)
		}
		if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e1.ID); err != nil {
			t.Fatalf("revert: %v", err)
		}
		if b = f.item(t, 1); b.AlbumMBID != approvedRelease || b.ReleaseGroupMBID != approvedGroup {
			t.Errorf("the second entry's album ids = %q / %q after the first's revert, want the release kept", b.AlbumMBID, b.ReleaseGroupMBID)
		}
	})
}

// A release an album of the library holds already takes the songs of that
// library onto it. One of another library stays on an album of its own with no
// id, which is said once.
func TestApprovalNamesAReleaseAnotherAlbumHolds(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "Held Cut", album: "Held Album"}, approvalTrack{title: "New Cut", album: "New Album"},
		approvalTrack{title: "Newer Cut", album: "Newer Album", other: true})
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, f.items[0].AlbumPID, map[string]string{"mbid": approvedRelease},
		waxbin.EntityEditOptions{Lock: model.LockOn}); err != nil {
		t.Fatal(err)
	}
	e := pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, "New Cut", "Newer Cut"), f.items[1], f.items[2])
	_, said, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "The Release: an album of another library already holds this release, so it is not recorded on this one"
	if n := len(slices.DeleteFunc(slices.Clone(said.Warnings), func(w string) bool { return w != want })); n != 1 {
		t.Errorf("warnings = %q, want %q once", said.Warnings, want)
	}
	if one, two := f.item(t, 1), f.item(t, 2); one.AlbumPID != f.items[0].AlbumPID || two.AlbumPID == one.AlbumPID || two.AlbumMBID != "" {
		t.Errorf("the songs are on %s and %s (%q), want the first on %s and the other on one with no id", one.AlbumPID, two.AlbumPID, two.AlbumMBID, f.items[0].AlbumPID)
	}
}

// A person who pins an approval's cover makes it theirs: a later
// approval keeps it.
func TestAPersonsPinKeepsAnApprovalsCover(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30), rematchRelease: thumbnailPNG(t, 60)}},
	})
	f.approve(t)
	before := f.front(t)
	item := apiPID(PrefixTrack, f.it.PID)
	for _, lock := range []bool{false, true} {
		if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, item, []string{"art"}, lock); err != nil {
			t.Fatal(err)
		}
	}
	rematch := approvedCandidate()
	rematch.MBID, rematch.ReleaseGroupMBID = rematchRelease, rematchGroup
	_, warnings := f.approveAs(t, rematch)
	if after := f.front(t); after == nil || after.SourceHash != before.SourceHash || !f.locked(t) {
		t.Fatalf("front %+v became %+v, want the pinned cover kept", before, after)
	}
	if hasWarning(warnings, "cover") {
		t.Errorf("warnings = %v, want none about the cover", warnings)
	}
}

// In a unit one of whose files sits in a read-only library, that file
// keeps its picture and is named; the other takes the release's cover.
func TestApprovalNamesTheReadOnlyFileItsCoverMissed(t *testing.T) {
	t.Parallel()
	release := thumbnailPNG(t, 30)
	f := openApprovalTracks(t, &fakeReleaseCovers{front: map[string][]byte{approvedRelease: release}},
		approvalTrack{title: "Open Cut", album: "Split Album"}, approvalTrack{title: "Shut Cut", album: "Split Album", other: true})
	if err := f.svc.Settings.LibraryReadOnlySet(f.ctx, f.uc, libraryAt(t, f.ctx, f.svc, f.other).PID, true); err != nil {
		t.Fatal(err)
	}
	e := pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, "Open Cut", "Shut Cut"), f.items...)
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err != nil {
		t.Fatal(err)
	}
	kept := paidWarnings(t, f.ctx, f.svc, e.ID)
	open, shut := filepath.Base(f.paths[0]), filepath.Base(f.paths[1])
	if !hasWarning(kept, shut+": cover not written") {
		t.Errorf("warnings = %v, want %s named as not taking the cover", kept, shut)
	}
	if hasWarning(kept, open+": cover") {
		t.Errorf("warnings = %v, want nothing about %s's cover", kept, open)
	}
	if !bytes.Equal(filePicture(t, f.paths[0]), release) {
		t.Errorf("%s's picture is not the release's", open)
	}
	if filePicture(t, f.paths[1]) != nil {
		t.Errorf("%s took a picture in a read-only library", shut)
	}
	for i := range f.items {
		if prov := f.front(t, i); prov == nil || prov.Provider != enrich.ProviderCoverArt {
			t.Errorf("item %d front = %+v, want the release's in the catalog", i, prov)
		}
	}
}

// A front the approval cannot read is not taken for none: the item keeps
// it, unreplaced, so a revert never deletes it.
func TestApprovalKeepsAFrontItCannotRead(t *testing.T) {
	t.Parallel()
	thumb := thumbnailPNG(t, 200)
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumb,
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}},
	})
	f.svc.Ingest.resolveArtHook = func(context.Context, model.EntityRef, model.ArtRole, int) (*model.ArtBlob, error) {
		return nil, errors.New("the art store is unreadable")
	}
	before := f.front(t)
	f.storeCover(t, approvedRelease, thumbnailPNG(t, 30))
	_, warnings := f.decide(t, approvedCandidate())
	drainCovers(t, f.ctx, f.svc)
	if after := f.front(t); after == nil || after.SourceHash != before.SourceHash {
		t.Errorf("front became %+v, want the thumbnail kept", after)
	}
	if !bytes.Equal(filePicture(t, f.path), thumb) {
		t.Error("the file's picture was replaced")
	}
	if !hasWarning(warnings, "could not be kept for a revert") {
		t.Errorf("warnings = %v, want the unkept cover named", warnings)
	}
}

// A front the approval cannot keep for a revert is not replaced.
func TestApprovalKeepsAFrontItCannotKeepForARevert(t *testing.T) {
	t.Parallel()
	thumb := thumbnailPNG(t, 200)
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumb,
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}},
	})
	// A file where the kept fronts' directory belongs.
	blocked := filepath.Join(t.TempDir(), "covers")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.svc.Ingest.reviewCoverDir = blocked
	before := f.front(t)
	f.storeCover(t, approvedRelease, thumbnailPNG(t, 30))
	_, warnings := f.decide(t, approvedCandidate())
	drainCovers(t, f.ctx, f.svc)
	if after := f.front(t); after == nil || after.SourceHash != before.SourceHash {
		t.Errorf("front became %+v, want the thumbnail kept", after)
	}
	if !bytes.Equal(filePicture(t, f.path), thumb) {
		t.Error("the file's picture was replaced")
	}
	if !hasWarning(warnings, "could not be kept for a revert") {
		t.Errorf("warnings = %v, want the unkept cover named", warnings)
	}
}

// An approval records its release only on an album its items hold alone:
// a second edition approved into the album the first's track shares
// leaves the first's ids standing.
func TestApprovalRecordsTheReleaseOnlyOnAnAlbumItHoldsAlone(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "First Cut", album: "First Edition"}, approvalTrack{title: "Second Cut", album: "Second Edition"})
	e1 := pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, "First Cut"), f.items[0])
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e1.ID, "approve", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if a := f.item(t, 0); a.AlbumMBID != approvedRelease || a.ReleaseGroupMBID != approvedGroup {
		t.Fatalf("the first album's ids = %q / %q, want the release it holds alone recorded", a.AlbumMBID, a.ReleaseGroupMBID)
	}
	e2 := pendingMatch(t, f.ctx, f.svc, candidateOver(rematchRelease, rematchGroup, "Second Cut"), f.items[1])
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e2.ID, "approve", "", "", nil); err != nil {
		t.Fatal(err)
	}
	a, b := f.item(t, 0), f.item(t, 1)
	if a.AlbumPID != b.AlbumPID {
		t.Fatalf("albums = %s / %s, want the two editions in one album", a.AlbumPID, b.AlbumPID)
	}
	if b.AlbumMBID != approvedRelease || b.ReleaseGroupMBID != approvedGroup {
		t.Errorf("the shared album's ids = %q / %q, want the first approval's kept", b.AlbumMBID, b.ReleaseGroupMBID)
	}
}

// A revert leaves an album's id alone once a person has set another since.
func TestRevertKeepsAnAlbumIdAPersonSetSince(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
	id, _ := f.approve(t)
	approved, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, approved.AlbumPID, map[string]string{"mbid": priorRelease},
		waxbin.EntityEditOptions{Source: model.SourceUser, Lock: model.LockOn, Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	row := mbidCuration(t, f.ctx, f.svc, model.MergeAlbum, approved.AlbumPID)
	if row == nil || row.Value != priorRelease || row.Source != model.SourceUser || !row.Locked {
		t.Errorf("album id after the revert = %+v, want the person's %s, locked", row, priorRelease)
	}
}

// An apply whose last write failed leaves what it replaced on the entry:
// its retry, a restart in between, still reverts to what stood before the
// first attempt, fields, album id and cover alike.
func TestARetryAfterAFailedApplyRevertsToTheFirstBefore(t *testing.T) {
	t.Parallel()
	thumb := thumbnailPNG(t, 200)
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumb,
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}},
	})
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, f.it.AlbumPID, map[string]string{"mbid": priorRelease},
		waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: enrich.ProviderMusicBrainz, Lock: model.LockOff}); err != nil {
		t.Fatal(err)
	}
	beforeFront := f.front(t)
	e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.it)
	f.storeCover(t, approvedRelease, thumbnailPNG(t, 30))
	var fail atomic.Bool
	fail.Store(true)
	f.svc.Ingest.appliedWriteHook = func() error {
		if fail.Load() {
			return errors.New("the database is full")
		}
		return nil
	}
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err == nil {
		t.Fatal("the approval succeeded, want its last write to fail")
	}
	// A restart in between sweeps the kept fronts no revert can reach.
	f.svc.Ingest.sweepReviewCovers(f.ctx)
	if kept, err := os.ReadDir(filepath.Join(f.svc.Ingest.reviewCoverDir, e.ID)); err != nil || len(kept) != 1 {
		t.Fatalf("kept fronts after the restart = %v (%v), want the thumbnail kept", kept, err)
	}
	fail.Store(false)
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e.ID); err != nil {
		t.Fatalf("revert: %v", err)
	}
	it, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	if it.Album != f.it.Album || it.Artist != f.it.Artist || it.AlbumArtist != f.it.AlbumArtist || it.MBID != f.it.MBID {
		t.Errorf("fields after the revert = %q / %q / %q / %q, want %q / %q / %q / %q", it.Album, it.Artist, it.AlbumArtist, it.MBID,
			f.it.Album, f.it.Artist, f.it.AlbumArtist, f.it.MBID)
	}
	row := mbidCuration(t, f.ctx, f.svc, model.MergeAlbum, it.AlbumPID)
	if row == nil || row.Value != priorRelease || row.Source != model.SourceEnrichment || row.Locked {
		t.Errorf("album id after the revert = %+v, want %s from musicbrainz, unlocked", row, priorRelease)
	}
	if after := f.front(t); after == nil || after.SourceHash != beforeFront.SourceHash || after.Source != model.SourceTag {
		t.Errorf("front after the revert = %+v, want the thumbnail as it was (%+v)", after, beforeFront)
	}
	if !bytes.Equal(filePicture(t, f.path), thumb) {
		t.Error("the file's picture is not the thumbnail again")
	}
}

// An entry whose apply failed part way, then decided as it is, first
// takes back what that attempt wrote: fields, album id and cover read as
// before it.
func TestAnAsIsDecisionUndoesAFailedApply(t *testing.T) {
	t.Parallel()
	thumb := thumbnailPNG(t, 200)
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumb,
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}},
	})
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, f.it.AlbumPID, map[string]string{"mbid": priorRelease},
		waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: enrich.ProviderMusicBrainz, Lock: model.LockOff}); err != nil {
		t.Fatal(err)
	}
	beforeFront := f.front(t)
	e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.it)
	f.storeCover(t, approvedRelease, thumbnailPNG(t, 30))
	f.svc.Ingest.appliedWriteHook = func() error { return errors.New("the database is full") }
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err == nil {
		t.Fatal("the approval succeeded, want its last write to fail")
	}
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "as-is", "", "", nil); err != nil {
		t.Fatalf("as-is: %v", err)
	}
	it, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	if it.Album != f.it.Album || it.Artist != f.it.Artist || it.AlbumArtist != f.it.AlbumArtist || it.MBID != f.it.MBID {
		t.Errorf("fields after as-is = %q / %q / %q / %q, want %q / %q / %q / %q", it.Album, it.Artist, it.AlbumArtist, it.MBID,
			f.it.Album, f.it.Artist, f.it.AlbumArtist, f.it.MBID)
	}
	row := mbidCuration(t, f.ctx, f.svc, model.MergeAlbum, it.AlbumPID)
	if row == nil || row.Value != priorRelease || row.Source != model.SourceEnrichment || row.Locked {
		t.Errorf("album id after as-is = %+v, want %s from musicbrainz, unlocked", row, priorRelease)
	}
	if after := f.front(t); after == nil || after.SourceHash != beforeFront.SourceHash || after.Source != model.SourceTag {
		t.Errorf("front after as-is = %+v, want the thumbnail as it was (%+v)", after, beforeFront)
	}
	if !bytes.Equal(filePicture(t, f.path), thumb) {
		t.Error("the file's picture is not the thumbnail again")
	}
	if status, _ := decidedEntry(t, f.ctx, f.svc, e.ID); status != reviewAsIs {
		t.Errorf("status = %s, want %s", status, reviewAsIs)
	}
}

// A person's edit since the failed attempt stands through the undo.
func TestASkipAfterAFailedApplyKeepsAPersonsEdit(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
	e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.it)
	f.svc.Ingest.appliedWriteHook = func() error { return errors.New("the database is full") }
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err == nil {
		t.Fatal("the approval succeeded, want its last write to fail")
	}
	if _, err := f.svc.lib.EditItemsFields(f.ctx, []model.ItemFieldEdit{{ItemPID: f.it.PID, Fields: map[string]string{"title": "A Person's Title"}}},
		waxbin.EditOptions{Source: model.SourceUser, Lock: model.LockOn, Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "skip", "", "", nil); err != nil {
		t.Fatalf("skip: %v", err)
	}
	it, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	if it.Title != "A Person's Title" {
		t.Errorf("title after skip = %q, want the person's", it.Title)
	}
	if it.Album != f.it.Album || it.Artist != f.it.Artist {
		t.Errorf("fields after skip = %q / %q, want %q / %q", it.Album, it.Artist, f.it.Album, f.it.Artist)
	}
}

// A value the catalog stores trimmed still reads as the failed attempt's
// own: its retry keeps the before-value, and the revert puts it back.
func TestARetryKeepsTheBeforeOfAValueTheCatalogTrims(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
	cand := approvedCandidate()
	cand.Title = "  The Release  "
	e := pendingMatch(t, f.ctx, f.svc, cand, f.it)
	var fail atomic.Bool
	fail.Store(true)
	f.svc.Ingest.appliedWriteHook = func() error {
		if fail.Load() {
			return errors.New("the database is full")
		}
		return nil
	}
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err == nil {
		t.Fatal("the approval succeeded, want its last write to fail")
	}
	fail.Store(false)
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e.ID); err != nil {
		t.Fatalf("revert: %v", err)
	}
	it, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	if it.Album != f.it.Album {
		t.Errorf("album after the revert = %q, want %q", it.Album, f.it.Album)
	}
}

// Artist ids the approval tests credit.
const (
	releaseArtistID  = "0d1e2f3a-4b5c-4d6e-8f70-8192a3b4c5d6"
	daftPunkID       = "056e4f3e-d505-4dad-8ec1-d04f521cbb56"
	pharrellID       = "149f91ef-1287-46da-9a8e-87fee02f1471"
	jayZID           = "f82bcf78-5b69-4622-a5ef-73800768d9ac"
	kanyeID          = "164f0d73-1234-4e2c-8743-d77bf2191051"
	miguelID         = "a9c3e4f1-2b7d-4c6e-9f80-1a2b3c4d5e6f"
	simonGarfunkelID = "5d02f264-e225-41ff-83f7-d9b1f0b1874a"
	variousID        = "89ad4ac3-39f7-470e-963a-56509c546377"
	trackArtistID    = "2e3f4a5b-6c7d-4e8f-9a0b-1c2d3e4f5a6c"
)

// creditedArtist is the artist entity an item credits as a performer
// under name.
func creditedArtist(t *testing.T, ctx context.Context, svc *Library, item model.PID, name string) model.PID {
	t.Helper()
	credits, err := svc.lib.Credits(ctx, item)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range credits {
		if c.Role == model.RoleArtist && c.Name == name {
			return c.ArtistPID
		}
	}
	t.Fatalf("the item credits no artist %q: %+v", name, credits)
	return ""
}

// artistID is an artist entity's MusicBrainz id and its curation row.
func artistID(t *testing.T, ctx context.Context, svc *Library, pid model.PID) (string, *model.EntityCuration) {
	t.Helper()
	info, err := svc.lib.EntityByPID(ctx, read.EntityArtist, pid)
	if err != nil {
		t.Fatal(err)
	}
	return info.MBID, mbidCuration(t, ctx, svc, model.MergeArtist, pid)
}

// approvedArtistID reports an id the approval recorded: the credit's,
// locked, attributed to the match.
func approvedArtistID(id string, row *model.EntityCuration, want string) bool {
	return id == want && row != nil && row.Value == want && row.Locked &&
		row.Source == model.SourceEnrichment && row.Provider == reviewMatchProvider
}

// storedSnapshot is the snapshot an entry carries.
func storedSnapshot(t *testing.T, ctx context.Context, svc *Library, id string) reviewSnapshot {
	t.Helper()
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var snap reviewSnapshot
	if err := json.Unmarshal([]byte(e.Snapshot), &snap); err != nil {
		t.Fatalf("snapshot %q: %v", e.Snapshot, err)
	}
	return snap
}

// markUnofficialByDecision decides a first entry over the fixture's track
// unofficial, the mark a later rematch's approval meets.
func (f approvalFixture) markUnofficialByDecision(t *testing.T) {
	t.Helper()
	e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.it)
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "unofficial", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if values, locked := releaseStatus(t, f.ctx, f.svc, f.it.PID); !slices.Equal(values, []string{releaseStatusUnofficial}) || !locked {
		t.Fatalf("mark = %q (locked %v), want it set and locked", values, locked)
	}
}

// A track marked unofficial, then rematched and approved against a
// catalogue release, is that release's track: the approval clears the
// mark, in the catalog and the file, and a revert puts it back as it was.
// A bootleg release keeps the mark, and so does a candidate identified
// before releases carried their status.
func TestAnApprovalClearsTheUnofficialMarkUnlessTheReleaseIsABootleg(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status string
		clears bool
	}{{"Official", true}, {"Bootleg", false}, {"", false}} {
		t.Run(cmp.Or(c.status, "no status"), func(t *testing.T) {
			t.Parallel()
			f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
			f.markUnofficialByDecision(t)
			cand := approvedCandidate()
			cand.Status = c.status
			id, _ := f.approveAs(t, cand)
			values, locked := releaseStatus(t, f.ctx, f.svc, f.it.PID)
			inFile := fileTag(t, f.path, tag.ReleaseStatus)
			if !c.clears {
				if !slices.Equal(values, []string{releaseStatusUnofficial}) || !locked || inFile != releaseStatusUnofficial {
					t.Errorf("mark after the approval = %q (locked %v), file %q, want it kept", values, locked, inFile)
				}
				return
			}
			if len(values) != 0 || locked || inFile != "" {
				t.Fatalf("mark after the approval = %q (locked %v), file %q, want it cleared", values, locked, inFile)
			}
			if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
				t.Fatalf("revert: %v", err)
			}
			values, locked = releaseStatus(t, f.ctx, f.svc, f.it.PID)
			if inFile = fileTag(t, f.path, tag.ReleaseStatus); !slices.Equal(values, []string{releaseStatusUnofficial}) || !locked || inFile != releaseStatusUnofficial {
				t.Errorf("mark after the revert = %q (locked %v), file %q, want it back, locked", values, locked, inFile)
			}
		})
	}
}

// A new artist the approval files the track under takes the release's
// artist id, locked and attributed to the match, and a revert takes it
// off again: the entity outlives the revert, and an id left on it would
// keep the right artist from ever taking it.
func TestAnApprovalRecordsTheReleasesArtistID(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
	cand := approvedCandidate()
	cand.Credits = []reviewCreditDoc{{Name: "The Release Artist", MBID: releaseArtistID}}
	id, warnings := f.approveAs(t, cand)
	if hasWarning(warnings, "artist") {
		t.Errorf("warnings = %v, want none about the artist", warnings)
	}
	artist := creditedArtist(t, f.ctx, f.svc, f.it.PID, "The Release Artist")
	if got, row := artistID(t, f.ctx, f.svc, artist); !approvedArtistID(got, row, releaseArtistID) {
		t.Fatalf("artist id = %q (%+v), want the release's, locked, from the match", got, row)
	}
	if it, err := f.svc.lib.Get(f.ctx, f.it.PID); err != nil || it.AlbumArtistPID != artist {
		t.Fatalf("album artist = %v (%v), want the release's artist", it, err)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if got, row := artistID(t, f.ctx, f.svc, artist); got != "" || (row != nil && row.Locked) {
		t.Errorf("artist id after the revert = %q (%+v), want none, unlocked", got, row)
	}
}

// An artist whose id a person or an earlier approval gave keeps it, whatever the
// release says, and so does one a person locked with no id, as they do after
// clearing a wrong match.
func TestAnApprovalKeepsAnArtistsOwnID(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		edit waxbin.EntityEditOptions
		id   string
	}{
		{"a person's id", waxbin.EntityEditOptions{Source: model.SourceUser, Lock: model.LockOff}, trackArtistID},
		{"the pass's, which a person locked", waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: enrich.ProviderMusicBrainz, Lock: model.LockOn,
			LockBy: &model.Attribution{Source: model.SourceUser}}, trackArtistID},
		{"an earlier approval's", waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: enrich.ProviderMusicBrainz, Lock: model.LockOn}, trackArtistID},
		{"a lock on no id", waxbin.EntityEditOptions{Source: model.SourceUser, Lock: model.LockOn}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
			own := creditedArtist(t, f.ctx, f.svc, f.it.PID, "Test Ensemble")
			if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeArtist, own, map[string]string{"mbid": c.id}, c.edit); err != nil {
				t.Fatal(err)
			}
			before := mbidCuration(t, f.ctx, f.svc, model.MergeArtist, own)
			if before == nil {
				t.Fatal("the artist's id carries no curation row")
			}
			cand := approvedCandidate()
			cand.Artist = "Test Ensemble"
			cand.Credits = []reviewCreditDoc{{Name: "Test Ensemble", MBID: releaseArtistID}}
			f.approveAs(t, cand)
			got, row := artistID(t, f.ctx, f.svc, own)
			if got != c.id || row == nil || *row != *before {
				t.Errorf("artist id = %q (%+v), want %q as it stood (%+v)", got, row, c.id, before)
			}
		})
	}
}

// A credit MusicBrainz joins with "feat." names two artists, as the
// catalog splits it, and each takes its own id under MusicBrainz's
// display. One joined with "&" that MusicBrainz credits as two artists is
// filed under both, each with its own id, its file naming each, while the
// album artist stays the release's one credit. A duo MusicBrainz credits
// as one artist stays one, with that artist's id.
func TestAnApprovalGivesEachCreditedArtistItsOwnID(t *testing.T) {
	t.Parallel()
	t.Run("featuring", func(t *testing.T) {
		t.Parallel()
		f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
		cand := approvedCandidate()
		cand.Artist = "Daft Punk feat. Pharrell Williams"
		cand.Credits = []reviewCreditDoc{{Name: "Daft Punk", MBID: daftPunkID}, {Name: "Pharrell Williams", MBID: pharrellID}}
		f.approveAs(t, cand)
		for name, want := range map[string]string{"Daft Punk": daftPunkID, "Pharrell Williams": pharrellID} {
			pid := creditedArtist(t, f.ctx, f.svc, f.it.PID, name)
			if got, row := artistID(t, f.ctx, f.svc, pid); !approvedArtistID(got, row, want) {
				t.Errorf("%s's id = %q (%+v), want %s, locked, from the match", name, got, row, want)
			}
		}
		if it, err := f.svc.lib.Get(f.ctx, f.it.PID); err != nil || it.Artist != cand.Artist {
			t.Errorf("artist = %v (%v), want MusicBrainz's %q", it, err, cand.Artist)
		}
		if got := fileTags(t, f.path, tag.Artist); !slices.Equal(got, []string{cand.Artist}) {
			t.Errorf("file ARTIST = %q, want MusicBrainz's credit", got)
		}
	})
	t.Run("joint", func(t *testing.T) {
		t.Parallel()
		f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
		cand := approvedCandidate()
		cand.Artist = "JAY-Z & Kanye West"
		cand.Credits = []reviewCreditDoc{{Name: "JAY-Z", MBID: jayZID}, {Name: "Kanye West", MBID: kanyeID}}
		f.approveAs(t, cand)
		want := []string{"JAY-Z", "Kanye West"}
		if got := artistCredits(t, f.ctx, f.svc, f.it.PID); !slices.Equal(got, want) {
			t.Fatalf("artists = %q, want %q", got, want)
		}
		for name, id := range map[string]string{"JAY-Z": jayZID, "Kanye West": kanyeID} {
			pid := creditedArtist(t, f.ctx, f.svc, f.it.PID, name)
			if got, row := artistID(t, f.ctx, f.svc, pid); !approvedArtistID(got, row, id) {
				t.Errorf("%s's id = %q (%+v), want %s, locked, from the match", name, got, row, id)
			}
		}
		if got := fileTags(t, f.path, tag.Artist); !slices.Equal(got, want) {
			t.Errorf("file ARTIST = %q, want %q", got, want)
		}
		if it, err := f.svc.lib.Get(f.ctx, f.it.PID); err != nil || it.AlbumArtist != cand.Artist {
			t.Errorf("album artist = %v (%v), want the release's %q", it, err, cand.Artist)
		}
		if !lockedFields(t, f.ctx, f.svc, f.it.PID)[model.CreditField(model.RoleArtist)] {
			t.Error("the artists are not locked, as the approval's other values are")
		}
	})
	t.Run("one artist named for two", func(t *testing.T) {
		t.Parallel()
		f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
		cand := approvedCandidate()
		cand.Artist = "Simon & Garfunkel"
		cand.Credits = []reviewCreditDoc{{Name: "Simon & Garfunkel", MBID: simonGarfunkelID}}
		f.approveAs(t, cand)
		if got := artistCredits(t, f.ctx, f.svc, f.it.PID); !slices.Equal(got, []string{cand.Artist}) {
			t.Fatalf("artists = %q, want the one duo", got)
		}
		pid := creditedArtist(t, f.ctx, f.svc, f.it.PID, cand.Artist)
		if got, row := artistID(t, f.ctx, f.svc, pid); !approvedArtistID(got, row, simonGarfunkelID) {
			t.Errorf("the duo's id = %q (%+v), want its own, locked, from the match", got, row)
		}
	})
}

// A download stating two artists, a repeated ARTIST as an Art Track by
// two carries, keeps both through an approval of a release credited to
// the two, and gets both back from the revert of one credited to only
// one of them: never one artist named for the pair.
func TestAnApprovalKeepsADownloadsStatedArtistsApart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		artists  []string
		credit   string
		credits  []reviewCreditDoc
		approved []string
	}{
		{"credited to the two", []string{"JAY-Z", "Kanye West"}, "JAY-Z & Kanye West",
			[]reviewCreditDoc{{Name: "JAY-Z", MBID: jayZID}, {Name: "Kanye West", MBID: kanyeID}}, []string{"JAY-Z", "Kanye West"}},
		{"credited to one of them", []string{"Miguel", "PARTYNEXTDOOR"}, "Miguel",
			[]reviewCreditDoc{{Name: "Miguel", MBID: miguelID}}, []string{"Miguel"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}, artists: c.artists})
			if got := artistCredits(t, f.ctx, f.svc, f.it.PID); !slices.Equal(got, c.artists) {
				t.Fatalf("artists as scanned = %q, want %q", got, c.artists)
			}
			cand := approvedCandidate()
			cand.Artist, cand.Credits = c.credit, c.credits
			id, _ := f.approveAs(t, cand)
			if got := artistCredits(t, f.ctx, f.svc, f.it.PID); !slices.Equal(got, c.approved) {
				t.Errorf("artists after the approval = %q, want %q", got, c.approved)
			}
			if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
				t.Fatalf("revert: %v", err)
			}
			if got := artistCredits(t, f.ctx, f.svc, f.it.PID); !slices.Equal(got, c.artists) {
				t.Errorf("artists after the revert = %q, want %q", got, c.artists)
			}
			if got := fileTags(t, f.path, tag.Artist); !slices.Equal(got, c.artists) {
				t.Errorf("file ARTIST after the revert = %q, want %q", got, c.artists)
			}
			for _, name := range c.artists {
				if got, _ := artistID(t, f.ctx, f.svc, creditedArtist(t, f.ctx, f.svc, f.it.PID, name)); got != "" {
					t.Errorf("%s's id after the revert = %q, want none", name, got)
				}
			}
			locks := lockedFields(t, f.ctx, f.svc, f.it.PID)
			if locks["artist"] || locks[model.CreditField(model.RoleArtist)] {
				t.Errorf("the artists are locked after the revert: %v", locks)
			}
		})
	}
}

// An approval of a collaboration whose last write failed has already
// filed the track under the two artists: the retry keeps the one artist
// the first attempt found, once, and the revert gives the track that
// artist back.
func TestARetryAfterAFailedApprovalKeepsTheArtistsBefore(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
	cand := approvedCandidate()
	cand.Artist = "JAY-Z & Kanye West"
	cand.Credits = []reviewCreditDoc{{Name: "JAY-Z", MBID: jayZID}, {Name: "Kanye West", MBID: kanyeID}}
	e := pendingMatch(t, f.ctx, f.svc, cand, f.it)
	var fail atomic.Bool
	fail.Store(true)
	f.svc.Ingest.appliedWriteHook = func() error {
		if fail.Load() {
			return errors.New("the database is full")
		}
		return nil
	}
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err == nil {
		t.Fatal("the approval succeeded, want its last write to fail")
	}
	pair := []string{"JAY-Z", "Kanye West"}
	if got := artistCredits(t, f.ctx, f.svc, f.it.PID); !slices.Equal(got, pair) {
		t.Fatalf("artists after the failed attempt = %q, want %q", got, pair)
	}
	fail.Store(false)
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	own := []string{"Test Ensemble"}
	snap := storedSnapshot(t, f.ctx, f.svc, e.ID)
	if doc, ok := snap.Artists[string(f.it.PID)]; len(snap.Artists) != 1 || !ok || !slices.Equal(doc.Names, own) || doc.Locked {
		t.Errorf("snapshot artists = %+v, want the track's one artist as the first attempt found it", snap.Artists)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e.ID); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if got := artistCredits(t, f.ctx, f.svc, f.it.PID); !slices.Equal(got, own) {
		t.Fatalf("artists after the revert = %q, want %q", got, own)
	}
	if got, _ := artistID(t, f.ctx, f.svc, creditedArtist(t, f.ctx, f.svc, f.it.PID, own[0])); got != "" {
		t.Errorf("%s's id after the revert = %q, want none", own[0], got)
	}
	if it, err := f.svc.lib.Get(f.ctx, f.it.PID); err != nil || it.Artist != f.it.Artist {
		t.Errorf("artist after the revert = %v (%v), want %q", it, err, f.it.Artist)
	}
	if got := fileTags(t, f.path, tag.Artist); !slices.Equal(got, own) {
		t.Errorf("file ARTIST after the revert = %q, want %q", got, own)
	}
}

// A compilation's track takes its own credit's id for its artist, and the
// album artist, Various Artists, the release's.
func TestACompilationTrackTakesItsOwnCreditsID(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
	cand := approvedCandidate()
	cand.Compilation, cand.Artist = true, "Various Artists"
	cand.Credits = []reviewCreditDoc{{Name: "Various Artists", MBID: variousID}}
	cand.Pairings[0].Artist = "Track Artist"
	cand.Pairings[0].Credits = []reviewCreditDoc{{Name: "Track Artist", MBID: trackArtistID}}
	f.approveAs(t, cand)
	track := creditedArtist(t, f.ctx, f.svc, f.it.PID, "Track Artist")
	if got, row := artistID(t, f.ctx, f.svc, track); !approvedArtistID(got, row, trackArtistID) {
		t.Errorf("the track artist's id = %q (%+v), want the track credit's", got, row)
	}
	it, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	if got, row := artistID(t, f.ctx, f.svc, it.AlbumArtistPID); it.AlbumArtist != "Various Artists" || !approvedArtistID(got, row, variousID) {
		t.Errorf("album artist %q's id = %q (%+v), want the release credit's", it.AlbumArtist, got, row)
	}
}

// An id another artist already holds, as the library's other tracks credit
// the artist under another name, is not recorded: the decision names the
// artist, and the snapshot holds nothing for it.
func TestAnApprovalNamesAnArtistIDAnotherArtistHolds(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "Kept Cut", album: "Kept Album"}, approvalTrack{title: "New Cut", album: "New Album"})
	holder := creditedArtist(t, f.ctx, f.svc, f.items[0].PID, "Test Ensemble")
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeArtist, holder, map[string]string{"mbid": releaseArtistID},
		waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: enrich.ProviderMusicBrainz, Lock: model.LockOff}); err != nil {
		t.Fatal(err)
	}
	cand := candidateOver(approvedRelease, approvedGroup, "New Cut")
	cand.Credits = []reviewCreditDoc{{Name: "The Release Artist", MBID: releaseArtistID}}
	e := pendingMatch(t, f.ctx, f.svc, cand, f.items[1])
	_, said, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var held []string
	for _, w := range said.Warnings {
		if strings.Contains(w, "another artist") {
			held = append(held, w)
		}
	}
	if len(held) != 1 || !strings.HasPrefix(held[0], "The Release Artist: ") {
		t.Errorf("warnings = %v, want the id another artist holds named once, by the artist", said.Warnings)
	}
	artist := creditedArtist(t, f.ctx, f.svc, f.items[1].PID, "The Release Artist")
	if got, _ := artistID(t, f.ctx, f.svc, artist); got != "" {
		t.Errorf("the approved artist's id = %q, want none", got)
	}
	if got, _ := artistID(t, f.ctx, f.svc, holder); got != releaseArtistID {
		t.Errorf("the holder's id = %q, want it kept", got)
	}
	for _, d := range storedSnapshot(t, f.ctx, f.svc, e.ID).Entities {
		if d.Type == model.MergeArtist {
			t.Errorf("snapshot records %+v, want no artist", d)
		}
	}
}

// An approval whose last write failed has already cleared the mark and
// given the artist its id: the retry records each once, as it stood before
// the first attempt, and the revert puts the mark back and takes the id
// off.
func TestARetryAfterAFailedApprovalKeepsTheMarkAndTheArtistBefore(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
	f.markUnofficialByDecision(t)
	cand := approvedCandidate()
	cand.Status = "Official"
	cand.Credits = []reviewCreditDoc{{Name: "The Release Artist", MBID: releaseArtistID}}
	e := pendingMatch(t, f.ctx, f.svc, cand, f.it)
	var fail atomic.Bool
	fail.Store(true)
	f.svc.Ingest.appliedWriteHook = func() error {
		if fail.Load() {
			return errors.New("the database is full")
		}
		return nil
	}
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err == nil {
		t.Fatal("the approval succeeded, want its last write to fail")
	}
	artist := creditedArtist(t, f.ctx, f.svc, f.it.PID, "The Release Artist")
	if got, _ := artistID(t, f.ctx, f.svc, artist); got != releaseArtistID {
		t.Fatalf("artist id after the failed attempt = %q, want the attempt's", got)
	}
	fail.Store(false)
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	snap := storedSnapshot(t, f.ctx, f.svc, e.ID)
	var artists []reviewEntityDoc
	for _, d := range snap.Entities {
		if d.Type == model.MergeArtist {
			artists = append(artists, d)
		}
	}
	if len(artists) != 1 || artists[0].PID != string(artist) || artists[0].Fields["mbid"].Value != "" || artists[0].Fields["mbid"].Applied != releaseArtistID {
		t.Errorf("snapshot artists = %+v, want the one artist, with no id before", artists)
	}
	if mark := snap.Tags[string(f.it.PID)][releaseStatusKey]; !slices.Equal(mark.Values, []string{releaseStatusUnofficial}) || !mark.Locked {
		t.Errorf("snapshot mark = %+v, want it as the first attempt found it", mark)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e.ID); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if values, locked := releaseStatus(t, f.ctx, f.svc, f.it.PID); !slices.Equal(values, []string{releaseStatusUnofficial}) || !locked {
		t.Errorf("mark after the revert = %q (locked %v), want it back, locked", values, locked)
	}
	if got, row := artistID(t, f.ctx, f.svc, artist); got != "" || (row != nil && row.Locked) {
		t.Errorf("artist id after the revert = %q (%+v), want none, unlocked", got, row)
	}
}

// Undoing the approval of one track of an artist the library holds other
// tracks of files it under that artist again, which takes none of the
// approved artists' ids with it: the approval's artist, left crediting
// nothing, is folded into the one the track goes back to. As a person
// does who approved the wrong release for one song off an album and
// pressed Undo.
func TestARevertGivesTheArtistBeforeNoneOfTheApprovedIDs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, artist string
		credits      []reviewCreditDoc
	}{
		{"one artist", "The Release Artist", []reviewCreditDoc{{Name: "The Release Artist", MBID: releaseArtistID}}},
		{"a stated list", "JAY-Z & Kanye West", []reviewCreditDoc{{Name: "JAY-Z", MBID: jayZID}, {Name: "Kanye West", MBID: kanyeID}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{},
				approvalTrack{title: "Kept Cut", album: "Kept Album"}, approvalTrack{title: "New Cut", album: "New Album"})
			prior := creditedArtist(t, f.ctx, f.svc, f.items[1].PID, "Test Ensemble")
			cand := candidateOver(approvedRelease, approvedGroup, "New Cut")
			cand.Artist, cand.Credits = c.artist, c.credits
			e := pendingMatch(t, f.ctx, f.svc, cand, f.items[1])
			if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err != nil {
				t.Fatal(err)
			}
			for _, cr := range c.credits {
				if got, row := artistID(t, f.ctx, f.svc, creditedArtist(t, f.ctx, f.svc, f.items[1].PID, cr.Name)); !approvedArtistID(got, row, cr.MBID) {
					t.Fatalf("%s's id after the approval = %q (%+v), want %s", cr.Name, got, row, cr.MBID)
				}
			}
			if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e.ID); err != nil {
				t.Fatalf("revert: %v", err)
			}
			for i := range f.items {
				if got := creditedArtist(t, f.ctx, f.svc, f.items[i].PID, "Test Ensemble"); got != prior {
					t.Errorf("track %d credits %s after the revert, want the artist it had, %s", i, got, prior)
				}
			}
			if got, row := artistID(t, f.ctx, f.svc, prior); got != "" || (row != nil && row.Locked) {
				t.Errorf("Test Ensemble's id after the revert = %q (%+v), want none, unlocked", got, row)
			}
		})
	}
}

// The library's only track by an artist is filed under the release's
// artist by renaming that artist, which gives up the id the nightly pass
// matched under the old name for the release's. The revert renames it
// back with the id it held before the approval, as the nightly pass gave
// it, as for one song by an artist already identified, approved wrongly
// and undone.
func TestARevertKeepsTheOwnIDOfAnArtistTheApprovalRenamed(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
	own := creditedArtist(t, f.ctx, f.svc, f.it.PID, "Test Ensemble")
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeArtist, own, map[string]string{"mbid": trackArtistID},
		waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: enrich.ProviderMusicBrainz, Lock: model.LockOff}); err != nil {
		t.Fatal(err)
	}
	cand := approvedCandidate()
	cand.Credits = []reviewCreditDoc{{Name: "The Release Artist", MBID: releaseArtistID}}
	id, _ := f.approveAs(t, cand)
	renamed := creditedArtist(t, f.ctx, f.svc, f.it.PID, "The Release Artist")
	if got, row := artistID(t, f.ctx, f.svc, renamed); !approvedArtistID(got, row, releaseArtistID) {
		t.Fatalf("The Release Artist's id after the approval = %q (%+v), want the release's, %s", got, row, releaseArtistID)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	artist := creditedArtist(t, f.ctx, f.svc, f.it.PID, "Test Ensemble")
	got, row := artistID(t, f.ctx, f.svc, artist)
	if got != trackArtistID {
		t.Errorf("Test Ensemble's id after the revert = %q, want its own, %s", got, trackArtistID)
	}
	if row == nil || row.Source != model.SourceEnrichment || row.Provider != enrich.ProviderMusicBrainz || row.Locked {
		t.Errorf("Test Ensemble's id row after the revert = %+v, want the nightly pass's, unlocked", row)
	}
}

// A song approved onto the wrong artist, then, with no Revert between, onto
// the right one renames that artist again. The id the first approval gave
// goes with its name: the artist takes the second release's, or none where
// that names none or another artist holds it. Each Revert gives back the
// name and the id of its own step.
func TestASecondApprovalLeavesTheFirstOnesArtistIDBehind(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, credited, want, other string
	}{
		{"the release's id", kanyeID, kanyeID, ""},
		{"no id", "", "", ""},
		{"an id another artist holds", kanyeID, "", kanyeID},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{},
				approvalTrack{title: "The Song", album: "The Song"},
				approvalTrack{title: "Another", album: "Another", tags: map[string]string{"ARTIST": "Another Artist"}})
			give := func(artist model.PID, id string) {
				t.Helper()
				if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeArtist, artist, map[string]string{"mbid": id},
					waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: enrich.ProviderMusicBrainz, Lock: model.LockOff}); err != nil {
					t.Fatal(err)
				}
			}
			give(creditedArtist(t, f.ctx, f.svc, f.items[0].PID, "Test Ensemble"), trackArtistID)
			if c.other != "" {
				give(creditedArtist(t, f.ctx, f.svc, f.items[1].PID, "Another Artist"), c.other)
			}
			onto := func(release, group, artist, id string) string {
				t.Helper()
				cand := candidateOver(release, group, "The Song")
				cand.Artist, cand.Credits = artist, []reviewCreditDoc{{Name: artist, MBID: id}}
				entry, _ := f.approve(t, cand, 0)
				return entry
			}
			credited := func(name string) (string, *model.EntityCuration) {
				t.Helper()
				return artistID(t, f.ctx, f.svc, creditedArtist(t, f.ctx, f.svc, f.items[0].PID, name))
			}
			first := onto(approvedRelease, approvedGroup, "Alpha", releaseArtistID)
			second := onto(rematchRelease, rematchGroup, "Beta", c.credited)
			if got, row := credited("Beta"); got != c.want || c.want != "" && !approvedArtistID(got, row, c.want) || c.want == "" && row != nil && row.Locked {
				t.Fatalf("Beta's id = %q (%+v), want %q", got, row, c.want)
			}
			f.revert(t, second)
			if got, row := credited("Alpha"); !approvedArtistID(got, row, releaseArtistID) {
				t.Errorf("Alpha's id after one Revert = %q (%+v), want the first approval's, %s", got, row, releaseArtistID)
			}
			f.revert(t, first)
			if got, row := credited("Test Ensemble"); got != trackArtistID || row == nil || row.Locked {
				t.Errorf("Test Ensemble's id after both = %q (%+v), want its own, %s, unlocked", got, row, trackArtistID)
			}
		})
	}
}

// An id a person gave the artist an approval filed a song under stays when
// a second approval renames the artist, and an artist other songs credit
// keeps its name and its id, the song going to one of its own.
func TestASecondApprovalKeepsAnArtistIDThatIsNotTheFirstOnes(t *testing.T) {
	t.Parallel()
	approve := func(t *testing.T, f tracksFixture, release, group, artist, id string) {
		t.Helper()
		cand := candidateOver(release, group, "The Song")
		cand.Artist, cand.Credits = artist, []reviewCreditDoc{{Name: artist, MBID: id}}
		f.approve(t, cand, 0)
	}
	t.Run("a person's", func(t *testing.T) {
		t.Parallel()
		f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "The Song", album: "The Song"})
		approve(t, f, approvedRelease, approvedGroup, "Alpha", releaseArtistID)
		if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeArtist, creditedArtist(t, f.ctx, f.svc, f.items[0].PID, "Alpha"),
			map[string]string{"mbid": trackArtistID}, waxbin.EntityEditOptions{Lock: model.LockOn, Force: true}); err != nil {
			t.Fatal(err)
		}
		approve(t, f, rematchRelease, rematchGroup, "Beta", kanyeID)
		if got, row := artistID(t, f.ctx, f.svc, creditedArtist(t, f.ctx, f.svc, f.items[0].PID, "Beta")); got != trackArtistID || row == nil || row.Source != model.SourceUser {
			t.Errorf("Beta's id = %q (%+v), want the person's, %s", got, row, trackArtistID)
		}
	})
	t.Run("of an artist others credit", func(t *testing.T) {
		t.Parallel()
		f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "The Song", album: "The Song"},
			approvalTrack{title: "Another", album: "Another", tags: map[string]string{"ARTIST": "Alpha"}})
		approve(t, f, approvedRelease, approvedGroup, "Alpha", releaseArtistID)
		approve(t, f, rematchRelease, rematchGroup, "Beta", kanyeID)
		if got, row := artistID(t, f.ctx, f.svc, creditedArtist(t, f.ctx, f.svc, f.items[0].PID, "Beta")); !approvedArtistID(got, row, kanyeID) {
			t.Errorf("Beta's id = %q (%+v), want its own, %s", got, row, kanyeID)
		}
		if got, row := artistID(t, f.ctx, f.svc, creditedArtist(t, f.ctx, f.svc, f.items[1].PID, "Alpha")); !approvedArtistID(got, row, releaseArtistID) {
			t.Errorf("Alpha's id = %q (%+v), want it kept, %s", got, row, releaseArtistID)
		}
	})
}

// An id a person set or cleared in the artist editor after the approval renamed
// the artist was of the release's: undone, the song's own artist has the name and
// the id it had before, as the nightly pass gave it.
func TestARevertGivesAnArtistItsIDOverOneTypedSince(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, id string
		lock     model.LockChange
	}{
		{"a clear, locked", "", model.LockOn},
		{"a clear, unlocked", "", model.LockOff},
		{"another id", kanyeID, model.LockOn},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
			own := creditedArtist(t, f.ctx, f.svc, f.it.PID, "Test Ensemble")
			if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeArtist, own, map[string]string{"mbid": trackArtistID},
				waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: enrich.ProviderMusicBrainz, Lock: model.LockOff}); err != nil {
				t.Fatal(err)
			}
			cand := approvedCandidate()
			cand.Credits = []reviewCreditDoc{{Name: "The Release Artist", MBID: releaseArtistID}}
			id, _ := f.approveAs(t, cand)
			renamed := creditedArtist(t, f.ctx, f.svc, f.it.PID, "The Release Artist")
			if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeArtist, renamed, map[string]string{"mbid": c.id},
				waxbin.EntityEditOptions{Lock: c.lock, Force: true}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
				t.Fatalf("revert: %v", err)
			}
			artist := creditedArtist(t, f.ctx, f.svc, f.it.PID, "Test Ensemble")
			if got, row := artistID(t, f.ctx, f.svc, artist); got != trackArtistID || row == nil || row.Source != model.SourceEnrichment || row.Locked {
				t.Errorf("Test Ensemble's id after the revert = %q (%+v), want its own, %s", got, row, trackArtistID)
			}
		})
	}
}

// Two singles by one artist, each its own entry, approved one after the
// other: the first gives the artist its id, the second finds it. Undoing
// the first leaves the id on the artist the other approved single still
// credits, since the nightly pass would never give it one again.
func TestARevertKeepsAnArtistIDOtherTracksStillCredit(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "First Single", album: "First Single"}, approvalTrack{title: "Second Single", album: "Second Single"})
	approve := func(i int, release, group string) string {
		t.Helper()
		cand := candidateOver(release, group, f.items[i].Title)
		cand.Title, cand.Artist = f.items[i].Title, "Test Ensemble"
		cand.Credits = []reviewCreditDoc{{Name: "Test Ensemble", MBID: trackArtistID}}
		e := pendingMatch(t, f.ctx, f.svc, cand, f.items[i])
		if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	first := approve(0, approvedRelease, approvedGroup)
	approve(1, rematchRelease, rematchGroup)
	artist := creditedArtist(t, f.ctx, f.svc, f.items[1].PID, "Test Ensemble")
	if got, row := artistID(t, f.ctx, f.svc, artist); !approvedArtistID(got, row, trackArtistID) {
		t.Fatalf("the artist's id after both approvals = %q (%+v), want the first approval's", got, row)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, first); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if got := creditedArtist(t, f.ctx, f.svc, f.items[0].PID, "Test Ensemble"); got != artist {
		t.Fatalf("the reverted single credits %s, want %s", got, artist)
	}
	if got, row := artistID(t, f.ctx, f.svc, artist); !approvedArtistID(got, row, trackArtistID) {
		t.Errorf("the artist's id after the revert = %q (%+v), want it kept", got, row)
	}
}

// A file whose one ARTIST string the catalog splits into several artists
// (MusicBrainz's own "A feat. B & C", a store's "A feat. B", a rip's
// "A / B"), approved against a release whose credit is written as a list
// or through the field, reads and carries that one string again after the
// revert, locked only if it was.
func TestARevertGivesASplitCreditBackAsItRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, file, credit string
		credits            []reviewCreditDoc
		locked             bool
	}{
		{"featuring, written as a list", "Kanye West feat. JAY-Z", "JAY-Z & Kanye West",
			[]reviewCreditDoc{{Name: "JAY-Z", MBID: jayZID}, {Name: "Kanye West", MBID: kanyeID}}, false},
		{"featuring three, written as a list", "Daft Punk feat. Pharrell Williams & Nile Rodgers", "Daft Punk feat. Pharrell Williams & Nile Rodgers",
			[]reviewCreditDoc{{Name: "Daft Punk", MBID: daftPunkID}, {Name: "Pharrell Williams", MBID: pharrellID}, {Name: "Nile Rodgers", MBID: trackArtistID}}, false},
		{"a slash, written as a list", "JAY-Z / Kanye West", "JAY-Z & Kanye West",
			[]reviewCreditDoc{{Name: "JAY-Z", MBID: jayZID}, {Name: "Kanye West", MBID: kanyeID}}, false},
		{"locked, written as a list", "Kanye West feat. JAY-Z", "JAY-Z & Kanye West",
			[]reviewCreditDoc{{Name: "JAY-Z", MBID: jayZID}, {Name: "Kanye West", MBID: kanyeID}}, true},
		{"locked, written through the field", "Daft Punk feat. Pharrell Williams", "Daft Punk",
			[]reviewCreditDoc{{Name: "Daft Punk", MBID: daftPunkID}}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}, artists: []string{c.file}})
			if c.locked {
				if err := f.svc.lib.Lock(f.ctx, f.it.PID, waxbin.LockOptions{}, "artist"); err != nil {
					t.Fatal(err)
				}
			}
			before := artistCredits(t, f.ctx, f.svc, f.it.PID)
			if len(before) < 2 {
				t.Fatalf("artists as scanned = %q, want the string split", before)
			}
			cand := approvedCandidate()
			cand.Artist, cand.Credits = c.credit, c.credits
			id, _ := f.approveAs(t, cand)
			if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
				t.Fatalf("revert: %v", err)
			}
			it, err := f.svc.lib.Get(f.ctx, f.it.PID)
			if err != nil {
				t.Fatal(err)
			}
			if it.Artist != c.file {
				t.Errorf("artist after the revert = %q, want %q", it.Artist, c.file)
			}
			if got := artistCredits(t, f.ctx, f.svc, f.it.PID); !slices.Equal(got, before) {
				t.Errorf("artists after the revert = %q, want %q", got, before)
			}
			if got := fileTags(t, f.path, tag.Artist); !slices.Equal(got, []string{c.file}) {
				t.Errorf("file ARTIST after the revert = %q, want the one string %q", got, c.file)
			}
			locks := lockedFields(t, f.ctx, f.svc, f.it.PID)
			if got := locks["artist"] || locks[model.CreditField(model.RoleArtist)]; got != c.locked {
				t.Errorf("artist locked after the revert = %v, want %v (%v)", got, c.locked, locks)
			}
		})
	}
}

// An artist's id an approval records names MusicBrainz as its provider.
func TestApprovedArtistIDNamesItsProvider(t *testing.T) {
	t.Parallel()
	const artistID = "bf6c9173-d082-4304-8f50-6b7c8d9eafb1"
	f := openApprovalFixture(t, approvalSetup{covers: &fakeReleaseCovers{}})
	cand := approvedCandidate()
	cand.Credits = []reviewCreditDoc{{Name: cand.Artist, MBID: artistID}}
	f.approveAs(t, cand)
	it, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	cur, err := f.svc.Editor.EntityCurationFor(f.ctx, f.uc, "artist", apiPID(PrefixArtist, it.ArtistPID))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(cur.Curated, func(c EntityCuratedFieldDTO) bool { return c.Field == "mbid" })
	if i < 0 || cur.Curated[i].Value != artistID {
		t.Fatalf("curated = %+v, want the approved id", cur.Curated)
	}
	if got := cur.Curated[i].Provider; got != enrich.ProviderMusicBrainz {
		t.Errorf("provider = %q, want %q", got, enrich.ProviderMusicBrainz)
	}
	if got := f.svc.Enrichment.ProviderName(cur.Curated[i].Provider); got != "MusicBrainz" {
		t.Errorf("provider name = %q, want MusicBrainz", got)
	}
	if got := cur.Values["mbid"]; got != artistID {
		t.Errorf("values = %v, want the id held", cur.Values)
	}
}

// A guest on one track leaves the album its one artist's: both tracks
// state it, and so does the album.
func TestApprovingAGuestTrackKeepsTheAlbumArtist(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) {
		c.ReleaseCovers = &fakeReleaseCovers{}
		var specs []fixtures.Spec
		for i, title := range []string{"First Cut", "Second Cut"} {
			specs = append(specs, fixtures.Spec{
				Name: fmt.Sprintf("cut%d", i), Codec: fixtures.CodecFLAC, Duration: time.Duration(i+2) * time.Second,
				Tags: map[string]string{"TITLE": title, "ARTIST": "Uploader", "ALBUM": "Loose Album"},
			})
		}
		if _, err := fixtures.Generate(c.Roots[0].Path, specs...); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	var items []*model.ItemView
	for _, title := range []string{"First Cut", "Second Cut"} {
		_, pid := fixtureTrackPID(t, ctx, svc, uc, title)
		it, err := svc.lib.Get(ctx, pid)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, it)
	}
	e := pendingMatch(t, ctx, svc, reviewCandidateDoc{
		MBID: approvedRelease, ReleaseGroupMBID: approvedGroup, Title: "The Release", Artist: "Ann Rivers", TrackCount: 2,
		Pairings: []reviewPairingDoc{
			{TrackIndex: 0, Position: 1, Title: "First Cut"},
			{TrackIndex: 1, Position: 2, Title: "Second Cut", Artist: "Ann Rivers feat. Bo Lane"},
		},
	}, items...)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, e.ID, "approve", "", "", nil); err != nil {
		t.Fatal(err)
	}
	page, err := svc.Reads.Items(ctx, uc, ItemFilter{MediaType: "music"}, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.Items[0].AlbumPID == "" || page.Items[0].AlbumPID != page.Items[1].AlbumPID {
		t.Fatalf("items = %+v, want both on one album", page.Items)
	}
	i := slices.IndexFunc(page.Items, func(it ItemSummary) bool { return it.Artist == "Ann Rivers" })
	if i < 0 {
		t.Fatalf("items = %+v, want one by the album's artist alone", page.Items)
	}
	artist := page.Items[i].ArtistPID
	for _, it := range page.Items {
		if it.AlbumArtist != "Ann Rivers" || it.AlbumArtistPID != artist {
			t.Errorf("%q by %q states album artist %q (%s), want Ann Rivers (%s)", it.Title, it.Artist, it.AlbumArtist, it.AlbumArtistPID, artist)
		}
	}
	album, err := svc.Reads.Album(ctx, uc, page.Items[0].AlbumPID)
	if err != nil {
		t.Fatal(err)
	}
	if album.Artist != "Ann Rivers" || album.ArtistPID != artist {
		t.Errorf("the album is by %q (%s), want Ann Rivers (%s)", album.Artist, album.ArtistPID, artist)
	}
	for _, it := range page.Items {
		alone := it.Artist == "Ann Rivers"
		if album.ArtistKey == "" || (it.ArtistKey == album.ArtistKey) != alone || it.AlbumArtistKey != album.ArtistKey {
			t.Errorf("%q has the keys %q and %q beside the album's %q", it.Artist, it.ArtistKey, it.AlbumArtistKey, album.ArtistKey)
		}
	}
}

// Edition facts the approval tests approve.
const (
	approvedBarcode = "075992749428"
	fileBarcode     = "5012345678900"
	approvedISRC    = "GBAYE6700048"
)

// approved is a release with every fact MusicBrainz knows of one: two
// discs, a CD of two tracks and a DVD, titled, of five, on which
// titles are paired in turn.
func approvedFacts(titles ...string) reviewCandidateDoc {
	c := candidateOver(approvedRelease, approvedGroup, titles...)
	c.Barcode, c.Label, c.CatalogNumber = "0-75992-74942-8", "Tidal Works; Breakwater", "TW019D"
	c.Format, c.Country, c.ReleaseGroupType, c.MediaCount = "CD + DVD-Video", "XW", "ep", 2
	for i := range c.Pairings {
		p := &c.Pairings[i]
		p.RecordingMBID = fmt.Sprintf("8c3f6e40-ad5f-4071-9c2d-3e4f5a6b7c%02d", i)
		if i%2 == 0 {
			p.Disc, p.Position, p.TrackTotal, p.Medium = 1, 2, 2, "CD"
			continue
		}
		p.Disc, p.Position, p.TrackTotal, p.DiscSubtitle, p.Medium = 2, 3, 5, "Remixes", "DVD-Video"
		p.ISRCs = []string{"not a code", "gb-aye-67-00048"}
	}
	return c
}

// A release with no date leaves a track the year its file has: the year
// shown for it is its group's first, another pressing's.
func TestApprovingAnUndatedReleaseKeepsTheFilesYear(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before", tags: map[string]string{"DATE": "2011"}})
	cand, doc := approvedFacts("Approved One"), releaseDoc(&match.Release{Year: 1973, GroupYear: true})
	cand.Year, cand.GroupYear = doc.Year, doc.GroupYear
	f.approve(t, cand, 0)
	if it := f.item(t, 0); it.Title != "Approved One" || it.Year != 2011 {
		t.Errorf("track = %q of %d, want the approved title and the file's 2011", it.Title, it.Year)
	}
	if title, date := fileTag(t, f.paths[0], tag.Title), fileTag(t, f.paths[0], tag.RecordingDate); title != "Approved One" || date != "2011" {
		t.Errorf("the file = %q of %q, want the approved title and its own 2011", title, date)
	}
}

// A song approved onto the wrong release and then, with no Revert between,
// onto one with no date goes back to the year its file came with, or to none.
func TestAnUndatedReleaseTakesBackAnEarlierApprovalsYear(t *testing.T) {
	t.Parallel()
	for name, own := range map[string]string{"a dated file": "2011", "an undated file": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tags := map[string]string{}
			if own != "" {
				tags["DATE"] = own
			}
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "The Song", album: "The Song", tags: tags})
			reads := func(when, want string) {
				t.Helper()
				if year, date := zeroableInt(f.item(t, 0).Year), fileTag(t, f.paths[0], tag.RecordingDate); year != want || date != want {
					t.Errorf("%s: the catalog has the year %q and the file %q, want %q", when, year, date, want)
				}
			}
			wrong := candidateOver(approvedRelease, approvedGroup, "The Song")
			wrong.Year = 1995
			first, _ := f.approve(t, wrong, 0)
			reads("the wrong release", "1995")
			right := candidateOver(rematchRelease, rematchGroup, "The Song")
			right.Year, right.GroupYear = 1973, true
			second, _ := f.approve(t, right, 0)
			reads("the right one, undated", own)
			// The file's own, a retag of it is read again.
			if rows, err := f.svc.Ingest.itemRowsOf(f.ctx, f.items[0].PID); err != nil || rows.rows["year"].Locked || rows.approvals("year") {
				t.Errorf("the year's row = %+v (%v), want the file's, unlocked", rows.rows["year"], err)
			}
			f.revert(t, second)
			reads("one Revert", "1995")
			f.revert(t, first)
			reads("both", own)
		})
	}
}

// A year somebody typed and locked comes back as theirs, locked, when a
// release with no date takes back the one a wrong approval wrote over it.
func TestAnUndatedReleaseGivesBackALockedYear(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "The Song", album: "The Song", tags: map[string]string{"DATE": "2011"}})
	if err := f.svc.lib.EditFields(f.ctx, f.items[0].PID, map[string]string{"year": "2010"}, waxbin.EditOptions{Lock: model.LockOn}); err != nil {
		t.Fatal(err)
	}
	wrong := candidateOver(approvedRelease, approvedGroup, "The Song")
	wrong.Year = 1995
	f.approve(t, wrong, 0)
	right := candidateOver(rematchRelease, rematchGroup, "The Song")
	right.Year, right.GroupYear = 1973, true
	f.approve(t, right, 0)
	rows, err := f.svc.Ingest.itemRowsOf(f.ctx, f.items[0].PID)
	if err != nil {
		t.Fatal(err)
	}
	if year := f.item(t, 0).Year; year != 2010 || !rows.held["year"] {
		t.Errorf("the year = %d, %+v, want 2010, held by who locked it", year, rows.rows["year"])
	}
}

// albumFacts is what an album holds.
func albumFacts(t *testing.T, ctx context.Context, svc *Library, pid model.PID) *read.EntityInfo {
	t.Helper()
	info, err := svc.lib.EntityByPID(ctx, read.EntityAlbum, pid)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// edition is an album's five facts in one line, to compare them by.
func edition(info *read.EntityInfo) string {
	return strings.Join([]string{info.Barcode, info.Label, info.CatalogNumber, info.Media, info.Country}, " | ")
}

// approvedEdition is what an album of both discs of approvedFacts holds, and
// approvedCD one of its first alone.
const (
	approvedEdition = approvedBarcode + " | Tidal Works; Breakwater | TW019D | CD; DVD-Video | XW"
	approvedCD      = approvedBarcode + " | Tidal Works; Breakwater | TW019D | CD | XW"
)

func groupTypeOf(t *testing.T, ctx context.Context, svc *Library, pid model.PID) string {
	t.Helper()
	info, err := svc.lib.EntityByPID(ctx, read.EntityReleaseGroup, pid)
	if err != nil {
		t.Fatal(err)
	}
	return info.Type
}

func customTag(t *testing.T, ctx context.Context, svc *Library, pid model.PID, key string) []string {
	t.Helper()
	tags, err := svc.lib.ItemTags(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	for _, tg := range tags {
		if tg.Key == key {
			return tg.Values
		}
	}
	return nil
}

// fieldRow is a field's provenance row, zero with none.
func fieldRow(t *testing.T, ctx context.Context, svc *Library, pid model.PID, field string) model.FieldProvenance {
	t.Helper()
	prov, err := svc.lib.Provenance(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range prov {
		if p.Field == field {
			return p
		}
	}
	return model.FieldProvenance{}
}

// approve opens a pending match of cand over the fixture's items, approves it
// and pays what that owes.
func (f tracksFixture) approve(t *testing.T, cand reviewCandidateDoc, items ...int) (string, []string) {
	t.Helper()
	var its []*model.ItemView
	for _, i := range items {
		its = append(its, f.items[i])
	}
	e := pendingMatch(t, f.ctx, f.svc, cand, its...)
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err != nil {
		t.Fatalf("approve: %v", err)
	}
	return e.ID, paidWarnings(t, f.ctx, f.svc, e.ID)
}

func (f tracksFixture) revert(t *testing.T, id string) {
	t.Helper()
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
}

// An approval records what MusicBrainz knows of the release on the album,
// its group and its tracks, in the files too where a tag holds it, and a
// forced rescan of those files changes none of it.
func TestAnApprovalFillsTheAlbumsEditionFacts(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "One", album: "Facts"}, approvalTrack{title: "Two", album: "Facts"})
	id, warnings := f.approve(t, approvedFacts("One", "Two"), 0, 1)
	if hasWarning(warnings, "The Release") {
		t.Errorf("warnings = %v, want none about the release", warnings)
	}
	holds := func(when string) {
		t.Helper()
		one, two := f.item(t, 0), f.item(t, 1)
		if got := edition(albumFacts(t, f.ctx, f.svc, one.AlbumPID)); got != approvedEdition {
			t.Errorf("%s: album = %s, want %s", when, got, approvedEdition)
		}
		if got := groupTypeOf(t, f.ctx, f.svc, one.ReleaseGroupPID); got != "ep" {
			t.Errorf("%s: group type = %q, want ep", when, got)
		}
		if one.TrackTotal != 2 || two.TrackTotal != 5 || one.DiscTotal != 2 || two.DiscTotal != 2 {
			t.Errorf("%s: totals = %d and %d of %d and %d discs, want each its own disc's, of 2",
				when, one.TrackTotal, two.TrackTotal, one.DiscTotal, two.DiscTotal)
		}
		if one.Media != "CD" || two.Media != "DVD-Video" {
			t.Errorf("%s: on %q and %q, want each on its own disc's medium", when, one.Media, two.Media)
		}
		if one.ISRC != "" || two.ISRC != approvedISRC {
			t.Errorf("%s: isrc = %q and %q, want none and the first valid one", when, one.ISRC, two.ISRC)
		}
		if a, b := customTag(t, f.ctx, f.svc, one.PID, discTitleKey), customTag(t, f.ctx, f.svc, two.PID, discTitleKey); a != nil || !slices.Equal(b, []string{"Remixes"}) {
			t.Errorf("%s: disc titles = %q and %q, want the second disc's own", when, a, b)
		}
	}
	holds("approved")
	album := f.item(t, 0).AlbumPID
	for _, field := range []string{"barcode", "label", "catalog_number", "country", "mbid"} {
		if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, album, field); row == nil || !row.Locked ||
			row.Source != model.SourceEnrichment || row.Provider != reviewMatchProvider {
			t.Errorf("album %s = %+v, want it MusicBrainz's, locked", field, row)
		}
	}
	if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, album, "media"); row != nil {
		t.Errorf("album media = %+v, want it left to the tracks", row)
	}
	for _, field := range []string{"track_total", "disc_total", "media", "isrc", model.TagLockField(discTitleKey)} {
		if row := fieldRow(t, f.ctx, f.svc, f.items[1].PID, field); !row.Locked || row.Source != model.SourceEnrichment || row.Provider != reviewMatchProvider {
			t.Errorf("%s = %+v, want it MusicBrainz's, locked", field, row)
		}
	}
	for _, want := range []struct {
		key   tag.Key
		value string
	}{
		{tag.Barcode, approvedBarcode}, {tag.Label, "Tidal Works; Breakwater"}, {tag.CatalogNumber, "TW019D"},
		{tag.ReleaseCountry, "XW"}, {tag.TrackTotal, "5"}, {tag.DiscTotal, "2"}, {tag.Media, "DVD-Video"}, {tag.ISRC, approvedISRC}, {tag.DiscSubtitle, "Remixes"},
	} {
		if got := strings.Join(fileTags(t, f.paths[1], want.key), "; "); got != want.value {
			t.Errorf("file %s = %q, want %q", want.key, got, want.value)
		}
	}
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
		t.Fatal(err)
	}
	holds("after a forced rescan")

	f.revert(t, id)
	two := f.item(t, 1)
	if two.TrackTotal != 0 || two.DiscTotal != 0 || two.ISRC != "" || customTag(t, f.ctx, f.svc, two.PID, discTitleKey) != nil {
		t.Errorf("reverted track = %d of %d discs, isrc %q, disc title %q, want none of them", two.TrackTotal, two.DiscTotal, two.ISRC,
			customTag(t, f.ctx, f.svc, two.PID, discTitleKey))
	}
	if got := lockedFields(t, f.ctx, f.svc, two.PID); len(got) != 0 {
		t.Errorf("reverted track's locks = %v, want none", got)
	}
	for _, key := range []tag.Key{tag.DiscSubtitle, tag.ISRC, tag.TrackTotal, tag.Barcode} {
		if got := fileTag(t, f.paths[1], key); got != "" {
			t.Errorf("file %s after the revert = %q, want none", key, got)
		}
	}
}

// A track says which medium of a CD and DVD set it is on, in its file too, and
// the album each of them. An undo gives a file the medium it stated, or none.
func TestAnApprovalSaysWhichMediumEachTrackIsOn(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "One", album: "Set", tags: map[string]string{"MEDIA": "Digital Media"}}, approvalTrack{title: "Two", album: "Set"})
	wants := func(when, album string, tracks ...string) {
		t.Helper()
		for i, want := range tracks {
			if it, file := f.item(t, i), fileTag(t, f.paths[i], tag.Media); it.Media != want || file != want {
				t.Errorf("%s: track %d is on %q, and %q in its file, want %q", when, i, it.Media, file, want)
			}
		}
		if got := albumFacts(t, f.ctx, f.svc, f.item(t, 0).AlbumPID).Media; got != album {
			t.Errorf("%s: the album is on %q, want %q", when, got, album)
		}
	}
	id, _ := f.approve(t, approvedFacts("One", "Two"), 0, 1)
	wants("approved", "CD; DVD-Video", "CD", "DVD-Video")
	f.revert(t, id)
	wants("undone", "Digital Media", "Digital Media", "")
	for i := range f.items {
		if got := lockedFields(t, f.ctx, f.svc, f.items[i].PID); len(got) != 0 {
			t.Errorf("track %d's locks after the undo = %v, want none", i, got)
		}
	}
}

// A song approved onto the wrong release and then onto one MusicBrainz names
// no medium of goes back to the one its file came with, or to none.
func TestAReleaseOfNoKnownMediumTakesBackAnEarlierApprovals(t *testing.T) {
	t.Parallel()
	for name, own := range map[string]string{"a file with one": "Vinyl", "a file with none": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tags := map[string]string{}
			if own != "" {
				tags["MEDIA"] = own
			}
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before", tags: tags})
			reads := func(when, want string) {
				t.Helper()
				if it, file := f.item(t, 0), fileTag(t, f.paths[0], tag.Media); it.Media != want || file != want {
					t.Errorf("%s: on %q, and %q in its file, want %q", when, it.Media, file, want)
				}
			}
			first, _ := f.approve(t, approvedFacts("One"), 0)
			reads("the wrong release", "CD")
			second, _ := f.approve(t, candidateOver(rematchRelease, rematchGroup, "One"), 0)
			reads("the right one", own)
			f.revert(t, second)
			reads("one Revert", "CD")
			f.revert(t, first)
			reads("both", own)
		})
	}
}

// A disc numbered past the release's disc count, as MusicBrainz numbers a
// set with a disc missing from the entry, takes no disc total, and a
// candidate stored before candidates carried totals takes none.
func TestAnApprovalWritesOnlyTotalsItKnows(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "One", album: "Gap"}, approvalTrack{title: "Two", album: "Gap"})
	cand := approvedFacts("One", "Two")
	cand.Pairings[0].TrackTotal = 0
	cand.Pairings[1].Disc = 3
	f.approve(t, cand, 0, 1)
	if one, two := f.item(t, 0), f.item(t, 1); one.TrackTotal != 0 || one.DiscTotal != 2 || two.TrackTotal != 5 || two.DiscTotal != 0 {
		t.Errorf("totals = %d of %d discs and %d of %d, want 0 of 2 and 5 of 0", one.TrackTotal, one.DiscTotal, two.TrackTotal, two.DiscTotal)
	}
}

// What a person set of the album, its group or a track stands through an
// approval where the review does not show it changing: typed, locked empty
// or with the lock button. The release id is what they approve.
func TestAnApprovalKeepsAnAlbumFactAPersonSet(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "One", album: "Kept"},
		approvalTrack{title: "Two", album: "Kept", tags: map[string]string{discTitleKey: "Bonus"}})
	album, group := f.items[0].AlbumPID, f.items[0].ReleaseGroupPID
	edit := func(et model.MergeEntity, pid model.PID, lock model.LockChange, fields map[string]string) {
		t.Helper()
		if _, err := f.svc.lib.EditEntity(f.ctx, et, pid, fields, waxbin.EntityEditOptions{Lock: lock, Force: true}); err != nil {
			t.Fatal(err)
		}
	}
	edit(model.MergeAlbum, album, model.LockOn, map[string]string{"barcode": fileBarcode, "country": "", "mbid": priorRelease})
	edit(model.MergeAlbum, album, model.LockOff, map[string]string{"label": "My Label"})
	edit(model.MergeReleaseGroup, group, model.LockOn, map[string]string{"type": "single"})
	if err := f.svc.lib.EditFields(f.ctx, f.items[1].PID, map[string]string{"isrc": "USRC17607839", "compilation": "true", "media": "SACD"}, waxbin.EditOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, apiPID(PrefixTrack, f.items[1].PID), []string{model.TagLockField(discTitleKey)}, true); err != nil {
		t.Fatal(err)
	}
	f.approve(t, approvedFacts("One", "Two"), 0, 1)
	one, two := f.item(t, 0), f.item(t, 1)
	if one.AlbumPID != album || one.AlbumMBID != approvedRelease {
		t.Fatalf("album = %s holding %q, want %s holding the approved release", one.AlbumPID, one.AlbumMBID, album)
	}
	if got, want := edition(albumFacts(t, f.ctx, f.svc, album)), fileBarcode+" | My Label | TW019D | CD; SACD | "; got != want {
		t.Errorf("album = %s, want %s", got, want)
	}
	if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, album, "barcode"); row.Source != model.SourceUser || !row.Locked {
		t.Errorf("barcode = %+v, want it still the person's, locked", row)
	}
	if got := groupTypeOf(t, f.ctx, f.svc, one.ReleaseGroupPID); got != "single" {
		t.Errorf("group type = %q, want the person's", got)
	}
	if two.ISRC != "USRC17607839" || !two.Compilation || two.Media != "SACD" {
		t.Errorf("isrc = %q, compilation %v, on %q, want the person's", two.ISRC, two.Compilation, two.Media)
	}
	if got := customTag(t, f.ctx, f.svc, two.PID, discTitleKey); !slices.Equal(got, []string{"Bonus"}) {
		t.Errorf("disc title = %q, want the one locked by hand", got)
	}
}

// Tracks outside the entry on the album or the group: neither takes a
// fact, whichever release they are of. One holding this release's id
// already takes what it lacks, but nothing a person locked empty, and in the
// catalog alone.
func TestAnApprovalLeavesASharedAlbumsFactsAlone(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) tracksFixture {
		return openApprovalTracks(t, &fakeReleaseCovers{},
			approvalTrack{title: "One", album: "The Release", tags: map[string]string{"ALBUMARTIST": "The Release Artist", "LABEL": "Their Label"}},
			approvalTrack{title: "Two", album: "The Release", tags: map[string]string{"ALBUMARTIST": "The Release Artist", "LABEL": "Their Label"}})
	}
	t.Run("of no known release", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		f.approve(t, approvedFacts("One"), 0)
		one := f.item(t, 0)
		if one.AlbumPID != f.item(t, 1).AlbumPID {
			t.Fatal("the approval took the track off the shared album")
		}
		if got := edition(albumFacts(t, f.ctx, f.svc, one.AlbumPID)); got != " | Their Label |  | CD | " {
			t.Errorf("album = %s, want it as the files have it, the approved one's medium included", got)
		}
		if got := groupTypeOf(t, f.ctx, f.svc, one.ReleaseGroupPID); got != "album" {
			t.Errorf("group type = %q, want it untouched", got)
		}
		if one.TrackTotal != 2 {
			t.Errorf("track total = %d, want the approved track's own 2", one.TrackTotal)
		}
	})
	t.Run("of this release", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		album, group := f.items[0].AlbumPID, f.items[0].ReleaseGroupPID
		if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, album, map[string]string{"mbid": approvedRelease, "country": ""},
			waxbin.EntityEditOptions{Lock: model.LockOn}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeReleaseGroup, group, map[string]string{"mbid": approvedGroup},
			waxbin.EntityEditOptions{Lock: model.LockOn}); err != nil {
			t.Fatal(err)
		}
		f.approve(t, approvedFacts("One"), 0)
		if got, want := edition(albumFacts(t, f.ctx, f.svc, album)), approvedBarcode+" | Their Label | TW019D | CD | "; got != want {
			t.Errorf("album = %s, want %s", got, want)
		}
		if got := groupTypeOf(t, f.ctx, f.svc, group); got != "ep" {
			t.Errorf("group type = %q, want ep over the catalog's default", got)
		}
		if got := fileTag(t, f.paths[1], tag.Barcode); got != "" {
			t.Errorf("the other track's file barcode = %q, want it left alone", got)
		}
	})
}

// A barcode or country MusicBrainz has that the catalog takes for none is
// dropped alone, and the decision names it.
func TestABadBarcodeCostsOnlyItself(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Bad Barcode"})
	cand := approvedFacts("One")
	cand.Barcode = "12345678901234"
	_, warnings := f.approve(t, cand, 0)
	one := f.item(t, 0)
	if got, want := edition(albumFacts(t, f.ctx, f.svc, one.AlbumPID)), " | Tidal Works; Breakwater | TW019D | CD | XW"; got != want {
		t.Errorf("album = %s, want %s", got, want)
	}
	if one.AlbumMBID != approvedRelease {
		t.Errorf("album id = %q, want the release", one.AlbumMBID)
	}
	if !hasWarning(warnings, "The Release: ") || !hasWarning(warnings, "12345678901234") {
		t.Errorf("warnings = %v, want the barcode named", warnings)
	}
}

// An album that takes none of its release is named on the decision, with the
// tracks approved all the same, and a revert has nothing of it to undo.
func TestAnAlbumThatTakesNothingIsSaid(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Refused"})
	if _, err := catalogDB(t, f.svc).Exec(`CREATE TRIGGER refuse_label BEFORE UPDATE OF label ON album BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	id, warnings := f.approve(t, approvedFacts("One"), 0)
	if !hasWarning(warnings, "The Release: the release's details were not recorded") {
		t.Errorf("warnings = %v, want the album named", warnings)
	}
	if it := f.item(t, 0); it.Album != "The Release" || it.TrackTotal != 2 || it.AlbumMBID != "" {
		t.Errorf("track = on %q, of %d, album id %q; want it approved and the album without its release", it.Album, it.TrackTotal, it.AlbumMBID)
	}
	for _, d := range storedSnapshot(t, f.ctx, f.svc, id).Entities {
		if d.Type == model.MergeAlbum {
			t.Errorf("the snapshot keeps %+v of an album nothing was written on", d)
		}
	}
}

// A revert gives the album and its group back what they held, attributed
// and locked as it was, and leaves what a person changed since. A country
// only a scan can store is not replaced, since it could not go back.
func TestRevertRestoresTheAlbumsFactsAsTheyWere(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before", tags: map[string]string{
		"BARCODE": fileBarcode, "RELEASECOUNTRY": "US & Europe", "MEDIA": "CD", "MUSICBRAINZ_ALBUMID": priorRelease,
	}})
	album, group := f.items[0].AlbumPID, f.items[0].ReleaseGroupPID
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, album, map[string]string{"label": "Deezer Label"},
		waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: "deezer", Lock: model.LockOff}); err != nil {
		t.Fatal(err)
	}
	before := albumFacts(t, f.ctx, f.svc, album)
	id, _ := f.approve(t, approvedFacts("One"), 0)
	if got, want := edition(albumFacts(t, f.ctx, f.svc, album)), approvedBarcode+" | Tidal Works; Breakwater | TW019D | CD | US & Europe"; got != want {
		t.Fatalf("approved album = %s, want %s", got, want)
	}
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, album, map[string]string{"catalog_number": "MINE 1"},
		waxbin.EntityEditOptions{Lock: model.LockOn, Force: true}); err != nil {
		t.Fatal(err)
	}
	f.revert(t, id)
	after := albumFacts(t, f.ctx, f.svc, album)
	if got, want := edition(after), fileBarcode+" | Deezer Label | MINE 1 | CD | US & Europe"; got != want || after.MBID != before.MBID {
		t.Errorf("reverted album = %s holding %q, want %s holding %q", got, after.MBID, want, before.MBID)
	}
	if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, album, "label"); row == nil || row.Source != model.SourceEnrichment || row.Provider != "deezer" || row.Locked {
		t.Errorf("label = %+v, want it Deezer's, unlocked", row)
	}
	if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, album, "barcode"); row != nil {
		t.Errorf("barcode = %+v, want it left to the file", row)
	}
	if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, album, "catalog_number"); row == nil || row.Source != model.SourceUser || !row.Locked {
		t.Errorf("catalog number = %+v, want the person's, locked", row)
	}
	if got := groupTypeOf(t, f.ctx, f.svc, group); got != "album" {
		t.Errorf("reverted group type = %q, want the catalog's default", got)
	}
	detail, err := f.svc.Reads.Album(f.ctx, f.uc, apiPID(PrefixAlbum, album))
	if err != nil {
		t.Fatal(err)
	}
	if detail.ReleaseType != "" {
		t.Errorf("the album page's release type = %q after the revert, want none, as before", detail.ReleaseType)
	}
	if got := fileTag(t, f.paths[0], tag.Barcode); got != fileBarcode {
		t.Errorf("file barcode after the revert = %q, want its own", got)
	}
	if got := fileTag(t, f.paths[0], tag.ReleaseCountry); got != "US & Europe" {
		t.Errorf("file country = %q, want its own throughout", got)
	}
}

// A release id an album of another library holds costs the album that id alone.
func TestAReleaseAnotherAlbumHoldsCostsOnlyTheID(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "Held", album: "Held Album", other: true}, approvalTrack{title: "One", album: "New Album"})
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, f.items[0].AlbumPID, map[string]string{"mbid": approvedRelease},
		waxbin.EntityEditOptions{Lock: model.LockOn}); err != nil {
		t.Fatal(err)
	}
	id, warnings := f.approve(t, approvedFacts("One"), 1)
	if !hasWarning(warnings, "an album of another library already holds this release") {
		t.Errorf("warnings = %v, want the held release named", warnings)
	}
	one := f.item(t, 1)
	if got := edition(albumFacts(t, f.ctx, f.svc, one.AlbumPID)); got != approvedCD || one.AlbumMBID != "" {
		t.Errorf("album = %s holding %q, want %s holding no id", got, one.AlbumMBID, approvedCD)
	}
	f.revert(t, id)
	if got := edition(albumFacts(t, f.ctx, f.svc, f.item(t, 1).AlbumPID)); got != " |  |  |  | " {
		t.Errorf("reverted album = %s, want it empty again", got)
	}
}

// A rematch puts a wrong approval right: what the wrong release brought
// goes where the right one has nothing for it, and what the files brought
// stays. The undo of the rematch leaves the wrong approval's locks as
// MusicBrainz's, so the next edit needs no force, and a person's as theirs.
func TestARematchTakesTheWrongReleasesFactsAway(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) tracksFixture {
		return openApprovalTracks(t, &fakeReleaseCovers{},
			approvalTrack{title: "One", album: "Wrong", tags: map[string]string{"LABEL": "File Label"}},
			approvalTrack{title: "Two", album: "Wrong", tags: map[string]string{"LABEL": "File Label"}})
	}
	wrong := func() reviewCandidateDoc {
		c := approvedFacts("One", "Two")
		c.Label, c.Compilation = "", true
		return c
	}
	right := func() reviewCandidateDoc {
		c := candidateOver(rematchRelease, rematchGroup, "One", "Two")
		c.Title, c.CatalogNumber, c.MediaCount = "Right Release", "RIGHT 2", 1
		c.Pairings[1].RecordingMBID = "9c3f6e40-ad5f-4071-9c2d-3e4f5a6b7c01"
		for i := range c.Pairings {
			c.Pairings[i].Disc, c.Pairings[i].TrackTotal = 1, 2
		}
		return c
	}
	t.Run("the right release", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		f.approve(t, wrong(), 0, 1)
		if two := f.item(t, 1); !two.Compilation || two.ISRC != approvedISRC {
			t.Fatalf("the wrong approval left compilation %v, isrc %q", two.Compilation, two.ISRC)
		}
		f.approve(t, right(), 0, 1)
		one, two := f.item(t, 0), f.item(t, 1)
		if got, want := edition(albumFacts(t, f.ctx, f.svc, one.AlbumPID)), " | File Label | RIGHT 2 |  | "; got != want {
			t.Errorf("album = %s, want %s", got, want)
		}
		if got := groupTypeOf(t, f.ctx, f.svc, one.ReleaseGroupPID); got != "" {
			t.Errorf("group type = %q, want the wrong one gone", got)
		}
		if one.Compilation || two.Compilation {
			t.Error("the tracks still read as a compilation's")
		}
		if two.ISRC != "" || customTag(t, f.ctx, f.svc, two.PID, discTitleKey) != nil {
			t.Errorf("isrc = %q, disc title %q, want the wrong recording's gone", two.ISRC, customTag(t, f.ctx, f.svc, two.PID, discTitleKey))
		}
		if two.TrackTotal != 2 || two.DiscTotal != 1 || two.TrackNo != 2 {
			t.Errorf("track = %d of %d, of %d discs, want 2 of 2, of 1", two.TrackNo, two.TrackTotal, two.DiscTotal)
		}
		for _, key := range []tag.Key{tag.Barcode, tag.ISRC, tag.DiscSubtitle} {
			if got := fileTag(t, f.paths[1], key); got != "" {
				t.Errorf("file %s = %q, want the wrong release's gone", key, got)
			}
		}
	})
	t.Run("the same recording keeps its code", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		f.approve(t, wrong(), 0, 1)
		again := right()
		again.Pairings[1].RecordingMBID = wrong().Pairings[1].RecordingMBID
		f.approve(t, again, 0, 1)
		if got := f.item(t, 1).ISRC; got != approvedISRC {
			t.Errorf("isrc = %q, want the recording's kept", got)
		}
	})
	t.Run("undone", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		f.approve(t, wrong(), 0, 1)
		id, _ := f.approve(t, right(), 0, 1)
		f.revert(t, id)
		one, two := f.item(t, 0), f.item(t, 1)
		if one.AlbumPID != two.AlbumPID || one.Album != "The Release" {
			t.Fatalf("albums = %s and %s (%q), want the wrong release's one album back", one.AlbumPID, two.AlbumPID, one.Album)
		}
		if got, want := edition(albumFacts(t, f.ctx, f.svc, one.AlbumPID)), approvedBarcode+" | File Label | TW019D | CD; DVD-Video | XW"; got != want {
			t.Errorf("album = %s, want %s", got, want)
		}
		if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, one.AlbumPID, "barcode"); row == nil || !row.Locked || row.Source != model.SourceEnrichment || row.Provider != reviewMatchProvider {
			t.Errorf("barcode = %+v, want the first approval's again, locked", row)
		}
		for _, field := range []string{"title", "album", "track_total", "isrc", "compilation", model.TagLockField(discTitleKey)} {
			if row := fieldRow(t, f.ctx, f.svc, two.PID, field); !row.Locked || row.Source != model.SourceEnrichment || row.Provider != reviewMatchProvider {
				t.Errorf("%s = %+v, want the first approval's again, locked", field, row)
			}
		}
		if two.ISRC != approvedISRC || !slices.Equal(customTag(t, f.ctx, f.svc, two.PID, discTitleKey), []string{"Remixes"}) {
			t.Errorf("isrc = %q, disc title %q, want the first approval's", two.ISRC, customTag(t, f.ctx, f.svc, two.PID, discTitleKey))
		}
		api := apiPID(PrefixTrack, two.PID)
		if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, api, map[string]string{"title": "Typed", "artist": "Typed"}, MetadataEditParams{Lock: true}); err != nil {
			t.Errorf("editing the title and artist without force: %v", err)
		}
	})
}

// A person's lock comes back a person's, an approval's an approval's,
// where the two sit on one track, whatever the undone approval wrote.
func TestAnUndoneRematchGivesEachLockBackToWhoSetIt(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Locks"})
	api := apiPID(PrefixTrack, f.items[0].PID)
	first := approvedFacts("One")
	first.Credits = []reviewCreditDoc{{Name: "Ada"}, {Name: "Bo"}}
	first.Artist, first.Year = "Ada & Bo", 1999
	f.approve(t, first, 0)
	if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, api, []string{"year"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, api, map[string]string{"title": "Typed"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	second := candidateOver(rematchRelease, rematchGroup, "Rematched")
	second.Year = 2005
	id, _ := f.approve(t, second, 0)
	f.revert(t, id)
	if got := artistCredits(t, f.ctx, f.svc, f.items[0].PID); !slices.Equal(got, []string{"Ada", "Bo"}) {
		t.Fatalf("artists = %q, want the first approval's two", got)
	}
	held, err := f.svc.Editor.heldByHand(f.ctx, f.items[0].PID, "title", "year", "artist", "album", "album_artist", "track_no")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(held, []string{"title", "year"}) {
		t.Errorf("held by hand after the undo = %q, want the title and the year alone", held)
	}
	locks := lockedFields(t, f.ctx, f.svc, f.items[0].PID)
	for _, field := range []string{"album", "album_artist", "track_no"} {
		if !locks[field] {
			t.Errorf("%s is not locked after the undo, want the first approval's lock back", field)
		}
	}
	if !locks["artist"] && !locks[model.CreditField(model.RoleArtist)] {
		t.Error("the artists are not locked after the undo, want the first approval's lock back")
	}
}

// An approval stopped between its writes, tried again with another
// release and then undone, leaves what stood before the first try.
func TestARetryAfterAStopKeepsTheFactsBefore(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"after the fields", "after everything"} {
		t.Run(stop, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Stopped", tags: map[string]string{
				"BARCODE": fileBarcode, "TRACKTOTAL": "9", discTitleKey: "File Disc",
			}})
			var stopping atomic.Bool
			stopping.Store(true)
			stopped := errors.New("the server stopped")
			f.svc.Ingest.editFieldsHook = func(ctx context.Context, edits []model.ItemFieldEdit, opts waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
				res, err := f.svc.lib.EditItemsFields(ctx, edits, opts)
				if stop == "after the fields" && stopping.Load() {
					return nil, stopped
				}
				return res, err
			}
			f.svc.Ingest.appliedWriteHook = func() error {
				if stopping.Load() {
					return stopped
				}
				return nil
			}
			first := approvedFacts("One")
			first.Pairings[0].DiscSubtitle, first.Pairings[0].ISRCs = "First Disc", []string{approvedISRC}
			second := candidateOver(rematchRelease, rematchGroup, "One")
			if stop == "after everything" {
				second.Title = "Another Release"
			}
			second.Label, second.Pairings[0].RecordingMBID = "Second Label", "9c3f6e40-ad5f-4071-9c2d-3e4f5a6b7c00"
			e := pendingMatch(t, f.ctx, f.svc, first, f.items[0])
			changeEntry(t, f.ctx, f.svc, e.ID, func(_ *wdb.ReviewEntry, p *reviewPayload) { p.Candidates = append(p.Candidates, second) })
			if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", approvedRelease, "", nil); err == nil {
				t.Fatal("the approval succeeded, want it stopped")
			}
			stopping.Store(false)
			if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", rematchRelease, "", nil); err != nil {
				t.Fatalf("retry: %v", err)
			}
			one := f.item(t, 0)
			if got, want := edition(albumFacts(t, f.ctx, f.svc, one.AlbumPID)), fileBarcode+" | Second Label |  |  | "; got != want {
				t.Errorf("album after the retry = %s, want %s, none of the first try's", got, want)
			}
			if got := customTag(t, f.ctx, f.svc, one.PID, discTitleKey); !slices.Equal(got, []string{"File Disc"}) {
				t.Errorf("disc title after the retry = %q, want the file's", got)
			}
			if one.ISRC != "" {
				t.Errorf("isrc after the retry = %q, want the first try's gone", one.ISRC)
			}
			f.revert(t, e.ID)
			one = f.item(t, 0)
			if got, want := edition(albumFacts(t, f.ctx, f.svc, one.AlbumPID)), fileBarcode+" |  |  |  | "; got != want || one.AlbumMBID != "" {
				t.Errorf("album after the revert = %s holding %q, want %s holding none", got, one.AlbumMBID, want)
			}
			if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, one.AlbumPID, "barcode"); row != nil && (row.Locked || row.Source != model.SourceTag) {
				t.Errorf("barcode after the revert = %+v, want it the file's, unlocked", row)
			}
			if one.TrackTotal != 9 || one.DiscTotal != 0 || one.ISRC != "" {
				t.Errorf("track after the revert = of %d, of %d discs, isrc %q, want of 9 and nothing else", one.TrackTotal, one.DiscTotal, one.ISRC)
			}
			if got := customTag(t, f.ctx, f.svc, one.PID, discTitleKey); !slices.Equal(got, []string{"File Disc"}) {
				t.Errorf("disc title after the revert = %q, want the file's", got)
			}
			if got := lockedFields(t, f.ctx, f.svc, one.PID); len(got) != 0 {
				t.Errorf("locks after the revert = %v, want none", got)
			}
		})
	}
}

// A field somebody locked with the button and freed by an edit that locks
// nothing is the approval's once an approval locks it.
func TestAFreedFieldIsTheApprovalsOnceItLocksIt(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Freed"})
	api := apiPID(PrefixTrack, f.items[0].PID)
	f.approve(t, approvedFacts("One"), 0)
	if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, api, []string{"track_total"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, api, map[string]string{"track_total": "7"}, MetadataEditParams{Force: true}); err != nil {
		t.Fatal(err)
	}
	f.approve(t, approvedFacts("One"), 0)
	if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, api, map[string]string{"track_total": "8"}, MetadataEditParams{Lock: true}); err != nil {
		t.Errorf("editing the total without force: %v, want the approval's lock to give way", err)
	}
}

// A type the nightly pass gave a group is MusicBrainz's as an approval's is: a
// rematch to a release of no known type clears it.
func TestARematchClearsATypeTheNightlyPassGave(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Typed"})
	group := f.items[0].ReleaseGroupPID
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeReleaseGroup, group, map[string]string{"type": "single"},
		waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: reviewMatchProvider}); err != nil {
		t.Fatal(err)
	}
	id, _ := f.approve(t, candidateOver(approvedRelease, approvedGroup, "One"), 0)
	if got := groupTypeOf(t, f.ctx, f.svc, group); got != "" {
		t.Errorf("group type = %q, want none known", got)
	}
	f.revert(t, id)
	if got := groupTypeOf(t, f.ctx, f.svc, group); got != "single" {
		t.Errorf("group type after the revert = %q, want the pass's back", got)
	}
}

// autoApply runs the matcher's apply of cand over the fixture's items and
// answers the entry as it left it.
func (f tracksFixture) autoApply(t *testing.T, cand reviewCandidateDoc, waited bool, items ...int) (string, reviewPayload) {
	t.Helper()
	var its []*model.ItemView
	for _, i := range items {
		its = append(its, f.items[i])
	}
	e := pendingMatch(t, f.ctx, f.svc, cand, its...)
	_, payload := decidedEntry(t, f.ctx, f.svc, e.ID)
	if waited {
		payload.WaitingApply, payload.WaitingAsked, payload.WaitingForCatalog = cand.MBID, true, true
		payload.WaitingDigest = payload.waitDigest()
		f.svc.Ingest.applyWaitingEntry(f.ctx, &e, &payload)
	} else {
		f.svc.Ingest.autoApplyEntry(f.ctx, &e, &payload, cand.MBID, false)
	}
	return decidedEntry(t, f.ctx, f.svc, e.ID)
}

// An apply nobody asked for changes nothing a person holds: a locked field,
// the unofficial mark, a release id they typed. It waits instead, saying
// what and where, whether or not it had waited for the catalog first.
func TestAnAutoApplyWaitsAtWhatAPersonHolds(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) tracksFixture {
		return openApprovalTracksWith(t, &fakeReleaseCovers{}, func(c *Config) { c.MatchSource = bestReleases{} },
			approvalTrack{title: "One", album: "Held"}, approvalTrack{title: "Two", album: "Held"}, approvalTrack{title: "Three", album: "Held"})
	}
	type held struct {
		name string
		hold func(t *testing.T, f tracksFixture)
		says []string
	}
	lock := func(fields ...string) func(t *testing.T, f tracksFixture) {
		return func(t *testing.T, f tracksFixture) {
			for _, it := range f.items[1:] {
				if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, apiPID(PrefixTrack, it.PID), fields, true); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	for _, waited := range []bool{false, true} {
		for _, tc := range []held{
			{"two fields on two tracks", lock("album_artist", "year"), []string{"cut01.flac and 1 more track", "album artist and year"}},
			{"the artist, by its credit", lock(model.CreditField(model.RoleArtist)), []string{"cut01.flac", "the artist"}},
			{"the unofficial mark", func(t *testing.T, f tracksFixture) {
				if err := f.svc.Ingest.setReleaseStatus(f.ctx, f.items[0].PID, true, false); err != nil {
					t.Fatal(err)
				}
			}, []string{"cut00.flac", "unofficial mark"}},
			{"a typed release id", func(t *testing.T, f tracksFixture) {
				if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, f.items[0].AlbumPID, map[string]string{"mbid": priorRelease}, waxbin.EntityEditOptions{}); err != nil {
					t.Fatal(err)
				}
			}, []string{"Held: ", "release ID"}},
		} {
			t.Run(fmt.Sprintf("%s, waited %v", tc.name, waited), func(t *testing.T) {
				t.Parallel()
				f := setup(t)
				tc.hold(t, f)
				cand := approvedFacts("One", "Two", "Three")
				cand.Year, cand.Status = 1999, "Official"
				status, payload := f.autoApply(t, cand, waited, 0, 1, 2)
				if status != reviewPending || len(payload.Candidates) != 1 {
					t.Fatalf("entry = %s with %d candidates, want it pending with them", status, len(payload.Candidates))
				}
				for _, want := range tc.says {
					if !strings.Contains(payload.ApplyFailed, want) {
						t.Errorf("the entry says %q, want it to name %q", payload.ApplyFailed, want)
					}
				}
				for i := range f.items {
					if it := f.item(t, i); it.Album != "Held" || it.TrackTotal != 0 {
						t.Errorf("track %d is on %q, of %d, want nothing written", i, it.Album, it.TrackTotal)
					}
				}
			})
		}
	}
	t.Run("a typed release id other tracks share", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		for et, pid := range map[model.MergeEntity]model.PID{model.MergeAlbum: f.items[0].AlbumPID, model.MergeReleaseGroup: f.items[0].ReleaseGroupPID} {
			if _, err := f.svc.lib.EditEntity(f.ctx, et, pid, map[string]string{"mbid": priorRelease}, waxbin.EntityEditOptions{Lock: model.LockOn}); err != nil {
				t.Fatal(err)
			}
		}
		cand := approvedFacts("Two")
		cand.Title, cand.Artist = "Held", "Test Ensemble"
		status, payload := f.autoApply(t, cand, false, 1)
		if status != reviewAutoApplied {
			t.Fatalf("entry = %s (%s), want auto-applied: the approval leaves the id", status, payload.ApplyFailed)
		}
		if two := f.item(t, 1); two.AlbumMBID != priorRelease || two.TrackTotal != 2 {
			t.Errorf("track = of %d on an album holding %q, want it approved and the typed id kept", two.TrackTotal, two.AlbumMBID)
		}
	})
	t.Run("an earlier approval's lock", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		f.approve(t, approvedFacts("One", "Two", "Three"), 0, 1, 2)
		status, payload := f.autoApply(t, approvedFacts("First", "Second", "Third"), false, 0, 1, 2)
		if status != reviewAutoApplied || f.item(t, 0).Title != "First" {
			t.Fatalf("entry = %s (%s), the title %q; want it applied, that lock being no person's", status, payload.ApplyFailed, f.item(t, 0).Title)
		}
	})
	t.Run("nothing it would change", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		lock("title", model.TagLockField(discTitleKey), "isrc")(t, f)
		if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, f.items[0].AlbumPID, map[string]string{"mbid": approvedRelease, "label": "My Label"},
			waxbin.EntityEditOptions{Lock: model.LockOn}); err != nil {
			t.Fatal(err)
		}
		status, payload := f.autoApply(t, approvedFacts("One", "Two", "Three"), false, 0, 1, 2)
		if status != reviewAutoApplied {
			t.Fatalf("entry = %s (%s), want auto-applied: the title is equal and the rest is left to the person", status, payload.ApplyFailed)
		}
		if two := f.item(t, 1); two.ISRC != "" || albumFacts(t, f.ctx, f.svc, two.AlbumPID).Label != "My Label" {
			t.Errorf("isrc = %q, label %q, want the person's empty one and their own", two.ISRC, albumFacts(t, f.ctx, f.svc, two.AlbumPID).Label)
		}
	})
}

// releaseState is all that is recorded of the release a track is on: what its
// album and its group hold, and whose each value is where a file did not
// bring it.
func (f tracksFixture) releaseState(t *testing.T, i int) string {
	t.Helper()
	it := f.item(t, i)
	info := albumFacts(t, f.ctx, f.svc, it.AlbumPID)
	out := []string{it.Album, info.MBID, edition(info), it.ReleaseGroupMBID, groupTypeOf(t, f.ctx, f.svc, it.ReleaseGroupPID)}
	for _, e := range []struct {
		et  model.MergeEntity
		pid model.PID
	}{{model.MergeAlbum, it.AlbumPID}, {model.MergeReleaseGroup, it.ReleaseGroupPID}} {
		rows, err := f.svc.lib.EntityCuration(f.ctx, e.et, e.pid)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Source != model.SourceTag || r.Locked {
				out = append(out, fmt.Sprintf("%s %s: %s/%s locked %v", e.et, r.Field, r.Source, r.Provider, r.Locked))
			}
		}
	}
	return strings.Join(out, "\n")
}

// carried is every tag a track's file carries, as text to compare.
func (f tracksFixture) carried(t *testing.T, i int) string {
	t.Helper()
	doc, err := waxlabel.ParseFile(f.ctx, f.paths[i])
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for k, v := range doc.Tags().All() {
		out = append(out, fmt.Sprintf("%s=%q", k, v))
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

// A track of an album approved to a release of another name leaves for an
// album of its own. Its undo, and a rematch to the album it came from, bring
// it back with nothing of that release: the album, its group and the other
// tracks' files are as they were, and the track's own file has its tags back.
func TestAnApprovalTakenBackLeavesNothingOnTheAlbumItLeft(t *testing.T) {
	t.Parallel()
	tags := map[string]string{"ALBUMARTIST": "The Release Artist", "LABEL": "File Label", "TRACKNUMBER": "1"}
	deluxe := func() reviewCandidateDoc {
		c := approvedFacts("Bonus")
		c.Title, c.Year = "Household (Deluxe Edition)", 1999
		return c
	}
	setup := func(t *testing.T, elsewhere bool) tracksFixture {
		return openApprovalTracks(t, &fakeReleaseCovers{},
			approvalTrack{title: "Bonus", album: "Household", tags: tags},
			approvalTrack{title: "One", album: "Household", other: elsewhere, tags: tags})
	}
	for _, tc := range []struct {
		name string
		// elsewhere puts the other track in a folder of its own, so the two
		// share the group alone.
		elsewhere bool
	}{{"a track of a shared album", false}, {"an album of a shared group", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := setup(t, tc.elsewhere)
			state, bonus, one := f.releaseState(t, 1), f.carried(t, 0), f.carried(t, 1)
			id, _ := f.approve(t, deluxe(), 0)
			if it := f.item(t, 0); it.AlbumMBID != approvedRelease || it.AlbumPID == f.item(t, 1).AlbumPID {
				t.Fatalf("approved track = on %q holding %q, want it on the deluxe edition alone", it.Album, it.AlbumMBID)
			}
			f.revert(t, id)
			if got := f.releaseState(t, 1); got != state {
				t.Errorf("the album after the undo:\n%s\nwant it as it was:\n%s", got, state)
			}
			if !tc.elsewhere && f.item(t, 0).AlbumPID != f.item(t, 1).AlbumPID {
				t.Error("the track is not back on its album")
			}
			if got := f.carried(t, 1); got != one {
				t.Errorf("the other track's file after the undo:\n%s\nwant:\n%s", got, one)
			}
			if got := f.carried(t, 0); got != bonus {
				t.Errorf("the track's file after the undo:\n%s\nwant:\n%s", got, bonus)
			}
		})
	}
	t.Run("a rematch to its own album", func(t *testing.T) {
		t.Parallel()
		f := setup(t, false)
		state, bonus, one := f.releaseState(t, 1), f.carried(t, 0), f.carried(t, 1)
		first, _ := f.approve(t, deluxe(), 0)
		again := candidateOver(rematchRelease, rematchGroup, "Bonus")
		again.Title = "Household"
		second, _ := f.approve(t, again, 0)
		if f.item(t, 0).AlbumPID != f.item(t, 1).AlbumPID {
			t.Fatal("the rematch did not bring the track back to its album")
		}
		if got := f.releaseState(t, 1); got != state {
			t.Errorf("the album after the rematch:\n%s\nwant it as it was:\n%s", got, state)
		}
		for _, key := range []tag.Key{tag.Barcode, tag.CatalogNumber, tag.ReleaseCountry, tag.MBReleaseID, tag.MBReleaseGroupID} {
			if got := fileTag(t, f.paths[0], key); got != "" {
				t.Errorf("file %s after the rematch = %q, want the deluxe edition's gone", key, got)
			}
		}
		f.revert(t, second)
		f.revert(t, first)
		if got := f.releaseState(t, 1); got != state {
			t.Errorf("the album after both undos:\n%s\nwant it as it was:\n%s", got, state)
		}
		if got := f.carried(t, 0); got != bonus {
			t.Errorf("the track's file after both undos:\n%s\nwant:\n%s", got, bonus)
		}
		if got := f.carried(t, 1); got != one {
			t.Errorf("the other track's file after both undos:\n%s\nwant:\n%s", got, one)
		}
	})
}

// A download on no album leaves one behind as it goes back: its file keeps
// nothing of the release, and has its own label.
func TestAnUndoneDownloadWithoutAnAlbumIsAsItCame(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", tags: map[string]string{"LABEL": "File Label"}})
	if got := f.item(t, 0).AlbumPID; got != "" {
		t.Fatalf("the track is on album %s, want none", got)
	}
	file := f.carried(t, 0)
	id, _ := f.approve(t, approvedFacts("One"), 0)
	f.revert(t, id)
	if got := f.item(t, 0).AlbumPID; got != "" {
		t.Errorf("the track is on album %s after the undo, want none", got)
	}
	if got := f.carried(t, 0); got != file {
		t.Errorf("the file after the undo:\n%s\nwant:\n%s", got, file)
	}
}

// The album goes back before the tracks: an undo whose album cannot be
// written moves nothing, and takes everything back when tried again.
func TestAnUndoStopsAtAnAlbumItCannotWrite(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before", tags: map[string]string{"LABEL": "File Label"}})
	before := f.releaseState(t, 0)
	id, _ := f.approve(t, approvedFacts("One"), 0)
	approved := f.releaseState(t, 0)
	db := catalogDB(t, f.svc)
	if _, err := db.Exec(`CREATE TRIGGER refuse BEFORE UPDATE OF label ON album BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err == nil {
		t.Fatal("the undo succeeded, want it refused")
	}
	if got := f.releaseState(t, 0); got != approved {
		t.Errorf("after the refused undo:\n%s\nwant the approval whole:\n%s", got, approved)
	}
	if _, err := db.Exec(`DROP TRIGGER refuse`); err != nil {
		t.Fatal(err)
	}
	f.revert(t, id)
	if got := f.releaseState(t, 0); got != before {
		t.Errorf("after the undo:\n%s\nwant:\n%s", got, before)
	}
}

// An id the album had before the approval that another album has taken since
// stays there, and the approval's goes all the same.
func TestAnUndoneAlbumKeepsNoApprovedIDWhereItsOwnIsTaken(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "One", album: "Before", tags: map[string]string{"MUSICBRAINZ_ALBUMID": priorRelease}},
		approvalTrack{title: "Two", album: "Another"})
	id, _ := f.approve(t, approvedFacts("One"), 0)
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, f.items[1].AlbumPID, map[string]string{"mbid": priorRelease}, waxbin.EntityEditOptions{}); err != nil {
		t.Fatal(err)
	}
	f.revert(t, id)
	if got := f.item(t, 0).AlbumMBID; got != "" {
		t.Errorf("album id after the undo = %q, want none", got)
	}
	if got := f.item(t, 1).AlbumMBID; got != priorRelease {
		t.Errorf("the other album's id = %q, want it kept", got)
	}
}

// A file names each label and catalog number in a tag of its own, and the album
// has them all. An approval puts the release's in their place, a tag for each,
// and its undo gives the file its own again.
func TestAFilesSecondLabelIsKept(t *testing.T) {
	t.Parallel()
	f := openApprovalTracksWith(t, &fakeReleaseCovers{}, nil, approvalTrack{title: "One", album: "Before"})
	labels, numbers := []string{"tidal works", "Breakwater"}, []string{"TW 1", "BW 1"}
	setFileTag(t, f.paths[0], tag.Label, labels...)
	setFileTag(t, f.paths[0], tag.CatalogNumber, numbers...)
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	check := func(when, want string, labels, numbers []string) {
		t.Helper()
		if got := edition(albumFacts(t, f.ctx, f.svc, f.item(t, 0).AlbumPID)); got != want {
			t.Errorf("%s: album = %s, want %s", when, got, want)
		}
		if got := fileTags(t, f.paths[0], tag.Label); !slices.Equal(got, labels) {
			t.Errorf("%s: file labels = %q, want %q", when, got, labels)
		}
		if got := fileTags(t, f.paths[0], tag.CatalogNumber); !slices.Equal(got, numbers) {
			t.Errorf("%s: file catalog numbers = %q, want %q", when, got, numbers)
		}
	}
	check("scanned", " | tidal works; Breakwater | TW 1; BW 1 |  | ", labels, numbers)
	cand := approvedFacts("One")
	cand.Label, cand.CatalogNumber = "Tidal Works; Lighthouse", "TW 2; LH 2"
	id, _ := f.approve(t, cand, 0)
	check("approved", approvedBarcode+" | Tidal Works; Lighthouse | TW 2; LH 2 | CD | XW", []string{"Tidal Works", "Lighthouse"}, []string{"TW 2", "LH 2"})
	f.revert(t, id)
	check("undone", " | tidal works; Breakwater | TW 1; BW 1 |  | ", labels, numbers)
}

// A wrong approval, or two, replaced what the files brought, and the right
// release has nothing for it: the rematch puts the files' own back in the files,
// for the album to read there, and each undo gives back the approval before it.
func TestARematchPutsBackWhatAWrongApprovalReplaced(t *testing.T) {
	t.Parallel()
	wrong := func() reviewCandidateDoc {
		c := approvedFacts("One")
		c.Title, c.Pairings[0].DiscSubtitle = "Before", "Wrong Disc"
		return c
	}
	other := func() reviewCandidateDoc {
		c := approvedFacts("One")
		c.MBID, c.ReleaseGroupMBID = "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa", "aaaaaaaa-2222-4222-8222-aaaaaaaaaaaa"
		c.Title, c.Barcode, c.Label, c.CatalogNumber, c.Pairings[0].DiscSubtitle = "Another", "4006381333931", "Other Label", "", "Other Disc"
		return c
	}
	for name, wrongs := range map[string][]reviewCandidateDoc{"one": {wrong()}, "two": {wrong(), other()}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before", tags: map[string]string{
				"BARCODE": fileBarcode, "LABEL": "File Label", discTitleKey: "File Disc",
			}})
			if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, f.items[0].AlbumPID, map[string]string{"catalog_number": "DEEZER 1"},
				waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: "deezer", WriteBack: true}); err != nil {
				t.Fatal(err)
			}
			states, files := []string{f.releaseState(t, 0)}, []string{f.carried(t, 0)}
			var ids []string
			right := candidateOver(rematchRelease, rematchGroup, "One")
			right.Country = "GB"
			for _, c := range append(slices.Clone(wrongs), right) {
				id, _ := f.approve(t, c, 0)
				ids = append(ids, id)
				states, files = append(states, f.releaseState(t, 0)), append(files, f.carried(t, 0))
			}
			one := f.item(t, 0)
			if got, want := edition(albumFacts(t, f.ctx, f.svc, one.AlbumPID)), fileBarcode+" | File Label | DEEZER 1 |  | GB"; got != want {
				t.Errorf("album = %s, want %s", got, want)
			}
			for _, field := range []string{"barcode", "label", "catalog_number"} {
				if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, one.AlbumPID, field); row != nil {
					t.Errorf("%s = %+v, want it left to the file", field, row)
				}
			}
			if got := customTag(t, f.ctx, f.svc, one.PID, discTitleKey); !slices.Equal(got, []string{"File Disc"}) {
				t.Errorf("disc title = %q, want the file's", got)
			}
			if row := fieldRow(t, f.ctx, f.svc, one.PID, model.TagLockField(discTitleKey)); row.Source == model.SourceEnrichment || row.Locked {
				t.Errorf("disc title = %+v, want it the file's, unlocked", row)
			}
			for key, want := range map[tag.Key]string{tag.Barcode: fileBarcode, tag.Label: "File Label", tag.CatalogNumber: "DEEZER 1", tag.DiscSubtitle: "File Disc"} {
				if got := fileTag(t, f.paths[0], key); got != want {
					t.Errorf("file %s = %q, want its own %q", key, got, want)
				}
			}
			for i := len(ids) - 1; i >= 0; i-- {
				f.revert(t, ids[i])
				if got := f.releaseState(t, 0); got != states[i] {
					t.Errorf("undo %d left:\n%s\nwant:\n%s", i, got, states[i])
				}
				if got := f.carried(t, 0); got != files[i] {
					t.Errorf("undo %d left in the file:\n%s\nwant:\n%s", i, got, files[i])
				}
			}
		})
	}
}

// Two songs, each on an album of its own, approved to one release: whichever
// is undone last leaves an album with nothing of the release, and the second
// song's file never loses its own label to the first's.
func TestTwoSongsOfOneReleaseAreUndoneInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, order := range [][]int{{0, 1}, {1, 0}} {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{},
				approvalTrack{title: "One", album: "One", tags: map[string]string{"LABEL": "First Label"}},
				approvalTrack{title: "Two", album: "Two", tags: map[string]string{"LABEL": "Second Label"}})
			var ids []string
			for i, title := range []string{"One", "Two"} {
				cand := approvedFacts(title)
				cand.ReleaseGroupType = []string{"ep", "album"}[order[0]]
				id, _ := f.approve(t, cand, i)
				ids = append(ids, id)
			}
			if f.item(t, 0).AlbumPID != f.item(t, 1).AlbumPID {
				t.Fatal("the two songs are not on one album")
			}
			f.revert(t, ids[order[0]])
			left := f.item(t, order[1])
			if got := f.releaseState(t, order[1]); left.AlbumMBID != approvedRelease || !strings.Contains(got, approvedCD) {
				t.Errorf("the song still approved is on:\n%s\nwant the release's album", got)
			}
			f.revert(t, ids[order[1]])
			for i, title := range []string{"One", "Two"} {
				it := f.item(t, i)
				info := albumFacts(t, f.ctx, f.svc, it.AlbumPID)
				if it.Album != title || it.AlbumMBID != "" || it.ReleaseGroupMBID != "" || info.Barcode+info.CatalogNumber+info.Media+info.Country != "" ||
					strings.Contains(info.Label, "Tidal Works") || groupTypeOf(t, f.ctx, f.svc, it.ReleaseGroupPID) != "album" {
					t.Errorf("song %d after both undos:\n%s\nwant nothing of the release", i, f.releaseState(t, i))
				}
				if got := f.releaseState(t, i); strings.Contains(got, "locked true") {
					t.Errorf("song %d after both undos:\n%s\nwant nothing locked", i, got)
				}
			}
			if got := fileTag(t, f.paths[1], tag.Label); got != "Second Label" {
				t.Errorf("the second song's file label = %q, want its own", got)
			}
		})
	}
}

// Two songs wrongly on one release, and one of them matched again to another
// that lists no barcode or label: its file leaves the wrong release's behind
// and has its own label back, while the other song keeps what it was given.
func TestASongMatchedAwayTakesNothingOfTheWrongReleaseAlong(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "One", album: "One", tags: map[string]string{"LABEL": "First Label"}},
		approvalTrack{title: "Two", album: "Two", tags: map[string]string{"LABEL": "Second Label"}})
	for i, title := range []string{"One", "Two"} {
		f.approve(t, approvedFacts(title), i)
	}
	state, wrongLabel := f.releaseState(t, 1), fileTag(t, f.paths[0], tag.Label)
	right := candidateOver(rematchRelease, rematchGroup, "One")
	right.Title = "The Right One"
	id, _ := f.approve(t, right, 0)
	if got, want := edition(albumFacts(t, f.ctx, f.svc, f.item(t, 0).AlbumPID)), " | First Label |  |  | "; got != want {
		t.Errorf("album = %s, want %s", got, want)
	}
	for key, want := range map[tag.Key]string{tag.Barcode: "", tag.CatalogNumber: "", tag.ReleaseCountry: "", tag.Label: "First Label"} {
		if got := fileTag(t, f.paths[0], key); got != want {
			t.Errorf("file %s = %q, want %q", key, got, want)
		}
	}
	f.revert(t, id)
	if got := f.releaseState(t, 0); got != state || f.releaseState(t, 1) != state {
		t.Errorf("the songs' album after the undo:\n%s\nwant it as it was:\n%s", got, state)
	}
	if got := fileTag(t, f.paths[0], tag.Label); got != wrongLabel {
		t.Errorf("file label after the undo = %q, want the first approval's %q", got, wrongLabel)
	}
}

// A rematch to a release of another name first takes the earlier approval's
// release off the album. One that stops, before its fields, before the album
// or after everything, and is then skipped leaves the earlier approval as it
// stood.
func TestAStoppedRematchLeavesTheEarlierApproval(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"before the fields", "before the album", "after everything"} {
		t.Run(stop, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before", tags: map[string]string{"LABEL": "File Label"}})
			before := f.releaseState(t, 0)
			first, _ := f.approve(t, approvedFacts("One"), 0)
			state, file := f.releaseState(t, 0), f.carried(t, 0)
			stopped := errors.New("the server stopped")
			f.svc.Ingest.appliedWriteHook = func() error { return stopped }
			switch stop {
			case "before the fields":
				f.svc.Ingest.editFieldsHook = func(context.Context, []model.ItemFieldEdit, waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
					return nil, stopped
				}
			case "before the album":
				if _, err := catalogDB(t, f.svc).Exec(`CREATE TRIGGER not_reached BEFORE UPDATE OF label ON album WHEN NEW.label = 'Second Label'
					BEGIN SELECT RAISE(ABORT, 'not reached'); END`); err != nil {
					t.Fatal(err)
				}
			}
			second := candidateOver(rematchRelease, rematchGroup, "Another Song")
			second.Title, second.Artist, second.Country, second.Label = "Another Release", "Another Artist", "GB", "Second Label"
			second.Pairings[0].Position = 7
			e := pendingMatch(t, f.ctx, f.svc, second, f.item(t, 0))
			if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err == nil {
				t.Fatal("the rematch succeeded, want it stopped")
			}
			if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "skip", "", "", nil); err != nil {
				t.Fatalf("skip: %v", err)
			}
			if got := f.releaseState(t, 0); got != state {
				t.Errorf("the album after the skip:\n%s\nwant the earlier approval's:\n%s", got, state)
			}
			if got := f.carried(t, 0); got != file {
				t.Errorf("the file after the skip:\n%s\nwant:\n%s", got, file)
			}
			f.revert(t, first)
			if got := f.releaseState(t, 0); got != before {
				t.Errorf("the album after the undo:\n%s\nwant:\n%s", got, before)
			}
		})
	}
}

// ownTags is the barcode and label a song's album holds and its file carries.
func (f tracksFixture) ownTags(t *testing.T, i int) string {
	t.Helper()
	info := albumFacts(t, f.ctx, f.svc, f.item(t, i).AlbumPID)
	return fmt.Sprintf("album %s | %s, file %s | %s", info.Barcode, info.Label, fileTag(t, f.paths[i], tag.Barcode), fileTag(t, f.paths[i], tag.Label))
}

// Two bought singles, each with a barcode and label of its own, approved to
// one wrong release and then each matched to its own, which lists neither:
// each has its own back, also where the other was undone, and no undo gives
// one the other's.
func TestEachOfTwoSongsHasItsOwnTagsBackOnItsOwnRelease(t *testing.T) {
	t.Parallel()
	barcodes, labels := []string{fileBarcode, "4006381333931"}, []string{"First Label", "Second Label"}
	own := func(i int) string {
		return fmt.Sprintf("album %[1]s | %[2]s, file %[1]s | %[2]s", barcodes[i], labels[i])
	}
	setup := func(t *testing.T) (tracksFixture, []string) {
		f := openApprovalTracks(t, &fakeReleaseCovers{},
			approvalTrack{title: "One", album: "One", tags: map[string]string{"BARCODE": barcodes[0], "LABEL": labels[0]}},
			approvalTrack{title: "Two", album: "Two", tags: map[string]string{"BARCODE": barcodes[1], "LABEL": labels[1]}})
		var ids []string
		for i, title := range []string{"One", "Two"} {
			id, _ := f.approve(t, approvedFacts(title), i)
			ids = append(ids, id)
		}
		return f, ids
	}
	second := func() reviewCandidateDoc {
		c := candidateOver("aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa", "aaaaaaaa-2222-4222-8222-aaaaaaaaaaaa", "Two")
		c.Title = "Two - Single"
		return c
	}
	t.Run("undone newest first", func(t *testing.T) {
		t.Parallel()
		f, ids := setup(t)
		first := candidateOver(rematchRelease, rematchGroup, "One")
		first.Title = "One - Single"
		for i, c := range []reviewCandidateDoc{first, second()} {
			id, _ := f.approve(t, c, i)
			ids = append(ids, id)
		}
		for i := range 2 {
			if got := f.ownTags(t, i); got != own(i) {
				t.Errorf("song %d on its own release: %s, want its own: %s", i, got, own(i))
			}
		}
		for k, id := range slices.Backward(ids) {
			f.revert(t, id)
			for i := range 2 {
				if got := f.ownTags(t, i); strings.Contains(got, labels[1-i]) || strings.Contains(got, barcodes[1-i]) {
					t.Errorf("undo %d left song %d with the other's: %s", k, i, got)
				}
			}
		}
		if got := f.ownTags(t, 0); got != own(0) {
			t.Errorf("the first song after every undo: %s, want its own: %s", got, own(0))
		}
	})
	t.Run("the first undone instead", func(t *testing.T) {
		t.Parallel()
		f, ids := setup(t)
		f.revert(t, ids[0])
		id, _ := f.approve(t, second(), 1)
		if got := f.ownTags(t, 1); got != own(1) {
			t.Errorf("the second song on its own release: %s, want its own: %s", got, own(1))
		}
		f.revert(t, id)
		f.revert(t, ids[1])
		if got := f.ownTags(t, 1); got != own(1) {
			t.Errorf("the second song after its undos: %s, want its own: %s", got, own(1))
		}
	})
}

// Two songs of one wrong release matched again together, to one that lists no
// label, keep the label the one file that had one brought.
func TestSongsMatchedAgainTogetherKeepTheOneLabelTheyHad(t *testing.T) {
	t.Parallel()
	for labelled, title := range []string{"One", "Two"} {
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			tracks := []approvalTrack{{title: "One", album: "One"}, {title: "Two", album: "Two"}}
			tracks[labelled].tags = map[string]string{"LABEL": "File Label"}
			f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
			for i, title := range []string{"One", "Two"} {
				f.approve(t, approvedFacts(title), i)
			}
			f.approve(t, candidateOver(rematchRelease, rematchGroup, "One", "Two"), 0, 1)
			if got, want := f.ownTags(t, labelled), "album  | File Label, file  | File Label"; got != want {
				t.Errorf("the song that had a label: %s, want %s", got, want)
			}
		})
	}
}

// A wrongly approved song, deleted and sent again as it was tagged, comes back
// as the same item. The right release, which lists no barcode or label, gives
// back what the wrong one had replaced, though that approval no longer names
// the song.
func TestASongSentAgainHasItsOwnTagsBack(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{origin: model.SourceYouTube, picture: thumbnailPNG(t, 200), managed: true, covers: &fakeReleaseCovers{}})
	it, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	setFileTag(t, string(it.Path), tag.Barcode, fileBarcode)
	setFileTag(t, string(it.Path), tag.Label, "File Label")
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
		t.Fatal(err)
	}
	tf := tracksFixture{ctx: f.ctx, svc: f.svc, uc: f.uc, items: []*model.ItemView{it}, paths: []string{string(it.Path)}}
	tf.approve(t, approvedFacts(it.Title), 0)
	data, err := os.ReadFile(string(tf.item(t, 0).Path))
	if err != nil {
		t.Fatal(err)
	}
	again := filepath.Join(t.TempDir(), "approved.flac")
	if err := os.WriteFile(again, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Tools.DeleteItems(f.ctx, f.uc, []string{itemAPIPID(it)}, "trash", false); err != nil {
		t.Fatal(err)
	}
	entry, _ := downloadedEntry(t, f.ctx, f.svc, f.uc, newReviewID(), map[string]string{again: "https://www.youtube.test/watch?v=abc123"})
	changeEntry(t, f.ctx, f.svc, entry.ID, func(_ *wdb.ReviewEntry, p *reviewPayload) {
		p.Candidates = []reviewCandidateDoc{candidateOver(rematchRelease, rematchGroup, it.Title)}
	})
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, entry.ID, "approve", rematchRelease, "", nil); err != nil {
		t.Fatalf("approving the file sent again: %v", err)
	}
	now := tf.item(t, 0)
	tf.paths[0] = string(now.Path)
	if got, want := tf.ownTags(t, 0), fmt.Sprintf("album %[1]s | File Label, file %[1]s | File Label", fileBarcode); got != want || now.AlbumMBID != rematchRelease {
		t.Errorf("the song sent again, on %q: %s, want the right release and its own: %s", now.AlbumMBID, got, want)
	}
}

// A rematch to a release of another name stops once it took the earlier
// approval's release off the album, and that approval is then undone. The
// wrong release is gone for good, whether the entry is skipped or approved
// again and undone.
func TestAStoppedRematchBringsNoUndoneApprovalBack(t *testing.T) {
	t.Parallel()
	stopped := errors.New("the server stopped")
	for _, tc := range []struct {
		name  string
		late  bool
		tries int
		then  string
	}{
		{"before the fields, skipped", false, 1, "skip"},
		{"before the fields, approved", false, 1, "approve"},
		{"twice before the fields, skipped", false, 2, "skip"},
		{"after everything, skipped", true, 1, "skip"},
		{"after everything, approved", true, 1, "approve"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before", tags: map[string]string{
				"BARCODE": fileBarcode, "LABEL": "File Label", "TRACKNUMBER": "3",
			}})
			before, file := f.releaseState(t, 0), f.carried(t, 0)
			wrong := approvedFacts("One")
			wrong.Pairings[0].DiscSubtitle, wrong.Pairings[0].ISRCs = "Wrong Disc", []string{approvedISRC}
			first, _ := f.approve(t, wrong, 0)
			if tc.late {
				f.svc.Ingest.appliedWriteHook = func() error { return stopped }
			} else {
				f.svc.Ingest.editFieldsHook = func(context.Context, []model.ItemFieldEdit, waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
					return nil, stopped
				}
			}
			right := candidateOver(rematchRelease, rematchGroup, "One")
			right.Title, right.Country = "Another Release", "GB"
			e := pendingMatch(t, f.ctx, f.svc, right, f.item(t, 0))
			for range tc.tries {
				if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err == nil {
					t.Fatal("the rematch succeeded, want it stopped")
				}
			}
			f.svc.Ingest.appliedWriteHook, f.svc.Ingest.editFieldsHook = nil, nil
			f.revert(t, first)
			if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, tc.then, "", "", nil); err != nil {
				t.Fatalf("%s: %v", tc.then, err)
			}
			if tc.then == "approve" {
				f.revert(t, e.ID)
			}
			if got := f.releaseState(t, 0); got != before {
				t.Errorf("the album at the end:\n%s\nwant it as it was:\n%s", got, before)
			}
			if got := f.carried(t, 0); got != file {
				t.Errorf("the file at the end:\n%s\nwant:\n%s", got, file)
			}
			if got := lockedFields(t, f.ctx, f.svc, f.items[0].PID); len(got) != 0 {
				t.Errorf("locks at the end = %v, want none", got)
			}
		})
	}
}

// What an album was filled in with is no approval's: a rematch that stopped
// and was skipped gives it back.
func TestAStoppedRematchKeepsWhatAnAlbumWasFilledInWith(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before", tags: map[string]string{"LABEL": "File Label"}})
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, f.items[0].AlbumPID, map[string]string{"barcode": approvedBarcode, "country": "GB"},
		entityEditAs(model.SourceEnrichment, reviewMatchProvider, true, true)); err != nil {
		t.Fatal(err)
	}
	before, file := f.releaseState(t, 0), f.carried(t, 0)
	stopped := errors.New("the server stopped")
	f.svc.Ingest.editFieldsHook = func(context.Context, []model.ItemFieldEdit, waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
		return nil, stopped
	}
	right := candidateOver(rematchRelease, rematchGroup, "One")
	right.Title = "Another Release"
	e := pendingMatch(t, f.ctx, f.svc, right, f.items[0])
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err == nil {
		t.Fatal("the rematch succeeded, want it stopped")
	}
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "skip", "", "", nil); err != nil {
		t.Fatalf("skip: %v", err)
	}
	if got := f.releaseState(t, 0); got != before {
		t.Errorf("the album after the skip:\n%s\nwant it as it was filled in:\n%s", got, before)
	}
	if got := f.carried(t, 0); got != file {
		t.Errorf("the file after the skip:\n%s\nwant:\n%s", got, file)
	}
}

// stopRematch opens a pending match of cand over the fixture's items and
// approves it as if the server stopped before its fields, or, late, after
// everything.
func (f tracksFixture) stopRematch(t *testing.T, late bool, cand reviewCandidateDoc, items ...int) string {
	t.Helper()
	stopped := errors.New("the server stopped")
	if late {
		f.svc.Ingest.appliedWriteHook = func() error { return stopped }
	} else {
		f.svc.Ingest.editFieldsHook = func(context.Context, []model.ItemFieldEdit, waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
			return nil, stopped
		}
	}
	var its []*model.ItemView
	for _, i := range items {
		its = append(its, f.item(t, i))
	}
	e := pendingMatch(t, f.ctx, f.svc, cand, its...)
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err == nil {
		t.Fatal("the rematch succeeded, want it stopped")
	}
	f.svc.Ingest.appliedWriteHook, f.svc.Ingest.editFieldsHook = nil, nil
	return e.ID
}

// decide finishes a pending entry.
func (f tracksFixture) decide(t *testing.T, id, action string) {
	t.Helper()
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, id, action, "", "", nil); err != nil {
		t.Fatalf("%s: %v", action, err)
	}
}

// whole is all a track's fields, its album, its file and its locks hold, and
// what its file is owed.
func (f tracksFixture) whole(t *testing.T, i int) string {
	t.Helper()
	fields := applyFields(f.item(t, i))
	var out []string
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		out = append(out, k+"="+fields[k])
	}
	drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, f.item(t, i))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(append(out, f.releaseState(t, i), f.carried(t, i), fmt.Sprintf("owed %v %v", drift.unsynced, drift.owed), fmt.Sprint("locked ", lockedFields(t, f.ctx, f.svc, f.items[i].PID))), "\n")
}

// An undo under a rematch that stopped part way first takes that back: the
// tracks are as they were before the approval undone, whatever the rematch
// had got to, and the rematch waits as before.
func TestAnUndoFirstTakesBackAStoppedRematch(t *testing.T) {
	t.Parallel()
	const third, thirdGroup = "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa", "aaaaaaaa-2222-4222-8222-aaaaaaaaaaaa"
	for _, late := range []bool{false, true} {
		for _, then := range []string{"skip", "approve"} {
			for _, name := range []string{"totals filled in", "two approvals", "a cover"} {
				t.Run(fmt.Sprintf("%s, stopped late %v, %s", name, late, then), func(t *testing.T) {
					t.Parallel()
					covers := &fakeReleaseCovers{front: map[string][]byte{}}
					if name == "a cover" {
						covers.front[approvedRelease], covers.front[rematchRelease] = thumbnailPNG(t, 30), thumbnailPNG(t, 60)
					}
					f := openApprovalTracks(t, covers, approvalTrack{title: "One", album: "Before", tags: map[string]string{"LABEL": "File Label", "TRACKNUMBER": "3"}})
					wrong := approvedFacts("One")
					first := ""
					if name == "totals filled in" {
						wrong.Pairings[0].TrackTotal = 0
					}
					before := f.whole(t, 0)
					first, _ = f.approve(t, wrong, 0)
					switch name {
					case "totals filled in":
						if _, err := f.svc.lib.EditItemsFields(f.ctx, []model.ItemFieldEdit{{ItemPID: f.items[0].PID, Fields: map[string]string{"track_total": "9"}}},
							waxbin.EditOptions{Lock: model.LockOn, Force: true, WriteBack: true, Source: model.SourceEnrichment, Provider: reviewMatchProvider}); err != nil {
							t.Fatal(err)
						}
					case "two approvals":
						before = f.whole(t, 0)
						c := candidateOver(third, thirdGroup, "One")
						c.Title, c.Label, c.Barcode = "Third Release", "Third Label", "4006381333931"
						first, _ = f.approve(t, c, 0)
					}
					right := candidateOver(rematchRelease, rematchGroup, "One")
					right.Title, right.Country, right.Pairings[0].TrackTotal = "Another Release", "GB", 4
					id := f.stopRematch(t, late, right, 0)
					f.revert(t, first)
					check := func(when string) {
						t.Helper()
						got := f.whole(t, 0)
						if got != before {
							t.Errorf("%s:\n%s\nwant it as it was:\n%s", when, got, before)
						}
						if name == "a cover" && (f.front(t, 0) != nil && f.front(t, 0).SourceHash != "" || filePicture(t, f.paths[0]) != nil) {
							t.Errorf("%s: front = %+v, want none", when, f.front(t, 0))
						}
					}
					check("after the undo")
					e, err := f.svc.db.ReviewEntryByID(f.ctx, id)
					if err != nil || e.Status != reviewPending || !strings.Contains(e.Payload, rematchRelease) {
						t.Fatalf("the stopped rematch is %s (%v), want it pending with its candidate", e.Status, err)
					}
					f.decide(t, id, then)
					if then == "approve" {
						if got := f.item(t, 0); got.AlbumMBID != rematchRelease || got.TrackTotal != 4 {
							t.Errorf("approved then: %q with total %d, want the release", got.AlbumMBID, got.TrackTotal)
						}
						f.revert(t, id)
					}
					check("at the end")
				})
			}
		}
	}
}

// An approval over tracks another entry's stopped attempt left half written
// takes that back first, so its own undo leaves nothing of either.
func TestAnApprovalTakesBackWhatAnotherEntryLeftHalfDone(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprint("stopped late ", late), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before", tags: map[string]string{"LABEL": "File Label", "TRACKNUMBER": "3"}})
			before := f.whole(t, 0)
			stopped := f.stopRematch(t, late, approvedFacts("One"), 0)
			right := candidateOver(rematchRelease, rematchGroup, "One")
			right.Title = "Another Release"
			id, _ := f.approve(t, right, 0)
			f.revert(t, id)
			if got := f.whole(t, 0); got != before {
				t.Errorf("after the undo:\n%s\nwant it as it was:\n%s", got, before)
			}
			f.decide(t, stopped, "skip")
			if got := f.whole(t, 0); got != before {
				t.Errorf("after the skip:\n%s\nwant it as it was:\n%s", got, before)
			}
		})
	}
}

// While one entry is being decided over a track, another over the same track
// neither undoes nor decides.
func TestATrackBeingDecidedTakesNoOtherEntrysChange(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
	first, _ := f.approve(t, approvedFacts("One"), 0)
	right := candidateOver(rematchRelease, rematchGroup, "One")
	other := pendingMatch(t, f.ctx, f.svc, right, f.items[0]).ID
	e := pendingMatch(t, f.ctx, f.svc, right, f.items[0])
	busy := func(what string, err error) {
		t.Helper()
		if KindOf(err) != KindConflict || !strings.Contains(err.Error(), "being decided") {
			t.Errorf("%s during the decision = %v, want a conflict saying so", what, err)
		}
	}
	asked := false
	f.svc.Ingest.editFieldsHook = func(ctx context.Context, edits []model.ItemFieldEdit, opts waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
		asked = true
		_, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, first)
		busy("an undo", err)
		_, _, err = f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, other, "approve", "", "", nil)
		busy("an approval", err)
		return f.svc.lib.EditItemsFields(ctx, edits, opts)
	}
	f.decide(t, e.ID, "approve")
	if !asked || f.item(t, 0).AlbumMBID != rematchRelease {
		t.Fatalf("the decision left %q, want its release", f.item(t, 0).AlbumMBID)
	}
	f.svc.Ingest.editFieldsHook = nil
	f.revert(t, e.ID)
	f.revert(t, first)
	if got := f.item(t, 0); got.AlbumMBID != "" || got.Album != "Before" {
		t.Errorf("after both undos: %q on %q, want the album before", got.AlbumMBID, got.Album)
	}
}

// Songs of different albums approved to one release and undone: each file and
// each album has its own barcode, label, catalog number and country again. A
// label a person typed on the release's album since stays.
func TestSongsApprovedTogetherHaveTheirOwnTagsBack(t *testing.T) {
	t.Parallel()
	tracks := []approvalTrack{
		{title: "One", album: "One", tags: map[string]string{"BARCODE": fileBarcode, "LABEL": "First Label", "CATALOGNUMBER": "FIRST 1"}},
		{title: "Two", album: "Two", tags: map[string]string{"BARCODE": "4006381333931", "LABEL": "Second Label", "RELEASECOUNTRY": "GB"}},
		{title: "Three", album: "Three"},
	}
	t.Run("undone", func(t *testing.T) {
		t.Parallel()
		f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
		var before []string
		for i := range tracks {
			before = append(before, f.whole(t, i))
		}
		id, _ := f.approve(t, approvedFacts("One", "Two", "Three"), 0, 1, 2)
		if f.item(t, 0).AlbumPID != f.item(t, 1).AlbumPID {
			t.Fatal("the songs are not on one album")
		}
		f.revert(t, id)
		for i := range tracks {
			if got := f.whole(t, i); got != before[i] {
				t.Errorf("song %d after the undo:\n%s\nwant it as it was:\n%s", i, got, before[i])
			}
		}
	})
	// A re-read gives the album the first label a file has, which is that
	// file's word alone.
	t.Run("re-read since, the release naming no label", func(t *testing.T) {
		t.Parallel()
		f := openApprovalTracks(t, &fakeReleaseCovers{},
			approvalTrack{title: "One", album: "One"},
			approvalTrack{title: "Two", album: "Two", tags: map[string]string{"LABEL": "Second Label", "CATALOGNUMBER": "SECOND 2"}},
			approvalTrack{title: "Three", album: "Three", tags: map[string]string{"LABEL": "Third Label"}})
		silent := approvedFacts("One", "Two", "Three")
		silent.Label, silent.CatalogNumber = "", ""
		id, _ := f.approve(t, silent, 0, 1, 2)
		if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true, ReResolve: true}); err != nil {
			t.Fatal(err)
		}
		f.revert(t, id)
		for i, want := range [][2]string{{}, {"Second Label", "SECOND 2"}, {"Third Label", ""}} {
			al := albumFacts(t, f.ctx, f.svc, f.item(t, i).AlbumPID)
			if got := [2]string{al.Label, al.CatalogNumber}; got != want {
				t.Errorf("song %d's album = %q, want its own file's %q", i, got, want)
			}
		}
	})
	t.Run("a label typed since", func(t *testing.T) {
		t.Parallel()
		f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
		id, _ := f.approve(t, approvedFacts("One", "Two", "Three"), 0, 1, 2)
		if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, f.item(t, 0).AlbumPID, map[string]string{"label": "My Label"},
			waxbin.EntityEditOptions{Lock: model.LockOn, Force: true, WriteBack: true}); err != nil {
			t.Fatal(err)
		}
		f.revert(t, id)
		for i, code := range []string{fileBarcode, "4006381333931", ""} {
			if label, barcode := fileTag(t, f.paths[i], tag.Label), fileTag(t, f.paths[i], tag.Barcode); label != "My Label" || barcode != code {
				t.Errorf("song %d: file label %q, barcode %q, want the label typed and its own barcode %q", i, label, barcode, code)
			}
		}
	})
}

// An album in two entries, approved to a wrong release and then matched to
// another of another name: undoing both matches gives the wrong release's
// album its values back, and undoing all four leaves the files and the album
// as they were.
func TestAnAlbumInTwoEntriesMatchedTwiceIsUndone(t *testing.T) {
	t.Parallel()
	for _, order := range [][]int{{3, 2, 1, 0}, {2, 3, 0, 1}} {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			t.Parallel()
			var tracks []approvalTrack
			for i, title := range []string{"One", "Two", "Three", "Four"} {
				tracks = append(tracks, approvalTrack{title: title, album: "Before", tags: map[string]string{
					"BARCODE": fileBarcode, "LABEL": "File Label", "TRACKNUMBER": fmt.Sprint(i + 1),
				}})
			}
			f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
			owned := f.ownTags(t, 0)
			var before []string
			for i := range tracks {
				before = append(before, f.whole(t, i))
			}
			right := candidateOver(rematchRelease, rematchGroup, "One", "Two")
			right.Title, right.Country = "Another Release", "GB"
			var ids []string
			for _, c := range []reviewCandidateDoc{approvedFacts("One", "Two"), right} {
				for half := range 2 {
					id, _ := f.approve(t, c, 2*half, 2*half+1)
					ids = append(ids, id)
				}
			}
			f.revert(t, ids[order[0]])
			f.revert(t, ids[order[1]])
			for i := range tracks {
				if got := f.item(t, i); got.AlbumMBID != approvedRelease || edition(albumFacts(t, f.ctx, f.svc, got.AlbumPID)) != approvedEdition {
					t.Errorf("song %d after the matches' undo:\n%s\nwant the wrong release's album again", i, f.releaseState(t, i))
				}
				if drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, f.item(t, i)); err != nil || drift.any() {
					t.Errorf("song %d after the matches' undo: owed %v (%v), want nothing", i, drift.owed, err)
				}
			}
			f.revert(t, ids[order[2]])
			f.revert(t, ids[order[3]])
			for i := range tracks {
				if order[0] == 3 {
					if got := f.whole(t, i); got != before[i] {
						t.Errorf("song %d after every undo:\n%s\nwant it as it was:\n%s", i, got, before[i])
					}
					continue
				}
				if got := f.ownTags(t, i); got != owned || strings.Contains(f.releaseState(t, i), "locked true") {
					t.Errorf("song %d after every undo: %s\n%s\nwant its own: %s", i, got, f.releaseState(t, i), owned)
				}
			}
		})
	}
}

// Two songs of different albums, one still approved to a wrong release, matched
// together and undone: the one still approved has the whole release again, its
// id too, which the album they shared had held.
func TestASongApprovedBeforeAMatchOfTwoHasItsReleaseBack(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "One", album: "One", tags: map[string]string{"LABEL": "First Label"}},
		approvalTrack{title: "Two", album: "Two", tags: map[string]string{"LABEL": "Second Label"}})
	f.approve(t, approvedFacts("One"), 0)
	one, two := f.whole(t, 0), f.whole(t, 1)
	right := candidateOver(rematchRelease, rematchGroup, "One", "Two")
	right.Title = "Another Release"
	id, _ := f.approve(t, right, 0, 1)
	f.revert(t, id)
	if got := f.whole(t, 0); got != one {
		t.Errorf("the song still approved:\n%s\nwant it as it was:\n%s", got, one)
	}
	if got := f.whole(t, 1); got != two {
		t.Errorf("the other song:\n%s\nwant it as it was:\n%s", got, two)
	}
}

// A second song of a release whose file names two labels has both in the file
// and on its album again, where it is matched to a release that lists none, and
// where it is undone.
func TestASecondSongsTwoLabelsStay(t *testing.T) {
	t.Parallel()
	for _, undone := range []bool{false, true} {
		t.Run(fmt.Sprint("undone ", undone), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{},
				approvalTrack{title: "One", album: "One", tags: map[string]string{"LABEL": "First Label"}},
				approvalTrack{title: "Two", album: "Two"})
			setFileTag(t, f.paths[1], tag.Label, "Second Label", "Its Other Label")
			if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
				t.Fatal(err)
			}
			first, _ := f.approve(t, approvedFacts("One"), 0)
			second, _ := f.approve(t, approvedFacts("Two"), 1)
			f.revert(t, first)
			if undone {
				f.revert(t, second)
			} else {
				right := candidateOver(rematchRelease, rematchGroup, "Two")
				right.Title = "Two - Single"
				f.approve(t, right, 1)
			}
			if got := albumFacts(t, f.ctx, f.svc, f.item(t, 1).AlbumPID).Label; got != "Second Label; Its Other Label" {
				t.Errorf("the second song's album label = %q, want its file's two", got)
			}
			if got := fileTags(t, f.paths[1], tag.Label); !slices.Equal(got, []string{"Second Label", "Its Other Label"}) {
				t.Errorf("the second song's file labels = %q, want both", got)
			}
			if drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, f.item(t, 1)); err != nil || slices.Contains(drift.owed, "album.label") {
				t.Errorf("the second song's file is owed %v (%v), want no label", drift.owed, err)
			}
		})
	}
}

// editAlbum edits track i's album in the metadata editor, its files too.
func (f tracksFixture) editAlbum(t *testing.T, i int, lock bool, fields map[string]string) {
	t.Helper()
	if _, err := f.svc.Editor.EditEntity(f.ctx, "album", apiPID(PrefixAlbum, f.item(t, i).AlbumPID), fields, MetadataEditParams{WriteBack: true, Lock: lock}); err != nil {
		t.Fatal(err)
	}
}

// retag writes a tag into every file with a tagger, and rescans.
func (f tracksFixture) retag(t *testing.T, tags map[tag.Key]string) {
	t.Helper()
	for _, p := range f.paths {
		for k, v := range tags {
			if v == "" {
				setFileTag(t, p, k)
			} else {
				setFileTag(t, p, k, v)
			}
		}
	}
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
		t.Fatal(err)
	}
}

// What a person or a scan changed on the album since its approval stays when
// that is undone, value, source and lock alike, in the catalog and in every
// file, and what still is as the approval left it goes back.
func TestAnUndoKeepsWhatTheAlbumWasGivenSince(t *testing.T) {
	t.Parallel()
	const none, typedLocked = "/ locked false", "user/ locked true"
	oneAlbum := func(tags map[string]string) []approvalTrack {
		return []approvalTrack{{title: "One", album: "Before", tags: tags}, {title: "Two", album: "Before", tags: tags}}
	}
	singles := []approvalTrack{
		{title: "One", album: "One", tags: map[string]string{"BARCODE": fileBarcode, "LABEL": "First Label"}},
		{title: "Two", album: "Two", tags: map[string]string{"BARCODE": fileBarcode}},
	}
	own := map[string]string{"BARCODE": fileBarcode, "LABEL": "File Label"}
	for _, tc := range []struct {
		name   string
		tracks []approvalTrack
		silent bool
		change func(t *testing.T, f tracksFixture)
		// label is the album's and the files', row its attribution.
		label, row string
	}{
		{"nothing", oneAlbum(own), false, func(*testing.T, tracksFixture) {}, "File Label", none},
		{"a tagger adds a label", oneAlbum(map[string]string{"BARCODE": fileBarcode}), true, func(t *testing.T, f tracksFixture) {
			f.retag(t, map[tag.Key]string{tag.Label: "Tagger Label"})
		}, "Tagger Label", none},
		{"a tagger adds a label to singles", []approvalTrack{
			{title: "One", album: "One", tags: map[string]string{"BARCODE": fileBarcode}},
			{title: "Two", album: "Two", tags: map[string]string{"BARCODE": fileBarcode}},
		}, true, func(t *testing.T, f tracksFixture) {
			f.retag(t, map[tag.Key]string{tag.Label: "Tagger Label"})
		}, "Tagger Label", none},
		{"cleared", oneAlbum(own), false, func(t *testing.T, f tracksFixture) {
			f.editAlbum(t, 0, false, map[string]string{"label": ""})
		}, "", none},
		{"cleared and locked", oneAlbum(own), false, func(t *testing.T, f tracksFixture) {
			f.editAlbum(t, 0, true, map[string]string{"label": ""})
		}, "", typedLocked},
		{"cleared where the release lists none", oneAlbum(own), true, func(t *testing.T, f tracksFixture) {
			f.editAlbum(t, 0, true, map[string]string{"label": ""})
		}, "", typedLocked},
		{"set back and locked", oneAlbum(own), false, func(t *testing.T, f tracksFixture) {
			f.editAlbum(t, 0, true, map[string]string{"label": "File Label"})
		}, "File Label", typedLocked},
		{"the kept label locked", oneAlbum(own), true, func(t *testing.T, f tracksFixture) {
			f.editAlbum(t, 0, true, map[string]string{"label": "File Label"})
		}, "File Label", typedLocked},
		{"the release's label confirmed", oneAlbum(own), false, func(t *testing.T, f tracksFixture) {
			f.editAlbum(t, 0, true, map[string]string{"label": "Tidal Works; Breakwater"})
		}, "Tidal Works; Breakwater", typedLocked},
		{"singles, typed and locked", singles, false, func(t *testing.T, f tracksFixture) {
			f.editAlbum(t, 0, true, map[string]string{"label": "My Label"})
		}, "My Label", typedLocked},
		{"singles, cleared and locked", singles, false, func(t *testing.T, f tracksFixture) {
			f.editAlbum(t, 0, true, map[string]string{"label": ""})
		}, "", typedLocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, tc.tracks...)
			c := approvedFacts("One", "Two")
			if tc.silent {
				c.Label, c.CatalogNumber = "", ""
			}
			id, _ := f.approve(t, c, 0, 1)
			tc.change(t, f)
			f.revert(t, id)
			for i := range f.items {
				it := f.item(t, i)
				if it.Album != tc.tracks[i].album {
					t.Errorf("song %d is on %q, want %q", i, it.Album, tc.tracks[i].album)
				}
				info := albumFacts(t, f.ctx, f.svc, it.AlbumPID)
				if file := strings.Join(fileTags(t, f.paths[i], tag.Label), "; "); info.Label != tc.label || file != tc.label {
					t.Errorf("song %d: label %q, in the file %q, want %q", i, info.Label, file, tc.label)
				}
				var row model.EntityCuration
				if r := curationOf(t, f.ctx, f.svc, model.MergeAlbum, it.AlbumPID, "label"); r != nil && r.Source != model.SourceTag {
					row = *r
				}
				if got := fmt.Sprintf("%s/%s locked %v", row.Source, row.Provider, row.Locked); got != tc.row {
					t.Errorf("song %d: the label is %s, want %s", i, got, tc.row)
				}
				if info.Barcode != fileBarcode || fileTag(t, f.paths[i], tag.Barcode) != fileBarcode || info.MBID != "" {
					t.Errorf("song %d: barcode %q, in the file %q, release %q, want its own barcode and no release", i, info.Barcode, fileTag(t, f.paths[i], tag.Barcode), info.MBID)
				}
				if drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, it); err != nil || drift.any() {
					t.Errorf("song %d is owed %v (%v), want nothing", i, drift.owed, err)
				}
			}
		})
	}
}

// A label a tagger changed or took out since stays so in every file where the
// release lists none, as the approval never wrote it.
func TestAnUndoLeavesTheFilesALabelTheApprovalNeverWrote(t *testing.T) {
	t.Parallel()
	for _, tagged := range []string{"Tagger Label", ""} {
		for _, albums := range [][]string{{"Before", "Before"}, {"One", "Two"}} {
			t.Run(fmt.Sprintf("%q on %v", tagged, albums), func(t *testing.T) {
				t.Parallel()
				f := openApprovalTracks(t, &fakeReleaseCovers{},
					approvalTrack{title: "One", album: albums[0], tags: map[string]string{"BARCODE": fileBarcode, "LABEL": "File Label"}},
					approvalTrack{title: "Two", album: albums[1], tags: map[string]string{"BARCODE": fileBarcode, "LABEL": "File Label"}})
				c := approvedFacts("One", "Two")
				c.Label = ""
				id, _ := f.approve(t, c, 0, 1)
				f.retag(t, map[tag.Key]string{tag.Label: tagged})
				f.revert(t, id)
				for i, p := range f.paths {
					if label, barcode := fileTag(t, p, tag.Label), fileTag(t, p, tag.Barcode); label != tagged || barcode != fileBarcode {
						t.Errorf("song %d's file: label %q, barcode %q, want the tagger's %q and its own barcode", i, label, barcode, tagged)
					}
				}
			})
		}
	}
}

// The release type a person sets on the group since stays, their lock too,
// also where it is the one the group had before.
func TestAnUndoKeepsTheReleaseTypeSetSince(t *testing.T) {
	t.Parallel()
	for _, typed := range []string{"album", "single"} {
		t.Run(typed, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
			id, _ := f.approve(t, approvedFacts("One"), 0)
			if _, err := f.svc.Editor.EditEntity(f.ctx, "release-group", apiPID(PrefixReleaseGroup, f.item(t, 0).ReleaseGroupPID),
				map[string]string{"type": typed}, MetadataEditParams{WriteBack: true, Lock: true}); err != nil {
				t.Fatal(err)
			}
			f.revert(t, id)
			group := f.item(t, 0).ReleaseGroupPID
			row := curationOf(t, f.ctx, f.svc, model.MergeReleaseGroup, group, "type")
			if got := groupTypeOf(t, f.ctx, f.svc, group); got != typed || row == nil || row.Source != model.SourceUser || !row.Locked {
				t.Errorf("the group is %q, %+v, want %q as the person's, locked", got, row, typed)
			}
		})
	}
}

// Two entries on one album: a label typed there since stays with the song
// whose entry is undone, on the album it goes back to.
func TestAnUndoOfOneOfTwoEntriesKeepsTheLabelTypedSince(t *testing.T) {
	t.Parallel()
	for _, typed := range []string{"My Label", ""} {
		t.Run(fmt.Sprintf("%q", typed), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{},
				approvalTrack{title: "One", album: "One", tags: map[string]string{"BARCODE": fileBarcode, "LABEL": "First Label"}},
				approvalTrack{title: "Two", album: "Two", tags: map[string]string{"LABEL": "Second Label"}})
			first, _ := f.approve(t, approvedFacts("One"), 0)
			f.approve(t, approvedFacts("Two"), 1)
			f.editAlbum(t, 0, true, map[string]string{"label": typed})
			f.revert(t, first)
			info := albumFacts(t, f.ctx, f.svc, f.item(t, 0).AlbumPID)
			if info.Label != typed || fileTag(t, f.paths[0], tag.Label) != typed {
				t.Errorf("the undone song: label %q, in the file %q, want %q", info.Label, fileTag(t, f.paths[0], tag.Label), typed)
			}
			if info.Barcode != fileBarcode || fileTag(t, f.paths[0], tag.Barcode) != fileBarcode {
				t.Errorf("the undone song: barcode %q, in the file %q, want its own", info.Barcode, fileTag(t, f.paths[0], tag.Barcode))
			}
			if got := albumFacts(t, f.ctx, f.svc, f.item(t, 1).AlbumPID).Label; got != typed {
				t.Errorf("the other song's album: label %q, want %q", got, typed)
			}
		})
	}
}

// A label changed on the album after a rematch stopped part way stays when
// that is taken back and the approval before it undone.
func TestAnUndoUnderAStoppedRematchKeepsTheLabelChangedSince(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		for _, typed := range []string{"", "File Label", "My Label"} {
			t.Run(fmt.Sprintf("stopped late %v, %q", late, typed), func(t *testing.T) {
				t.Parallel()
				tags := map[string]string{"BARCODE": fileBarcode, "LABEL": "File Label"}
				f := openApprovalTracks(t, &fakeReleaseCovers{},
					approvalTrack{title: "One", album: "Before", tags: tags}, approvalTrack{title: "Two", album: "Before", tags: tags})
				id, _ := f.approve(t, approvedFacts("One", "Two"), 0, 1)
				right := candidateOver(rematchRelease, rematchGroup, "One", "Two")
				right.Title, right.Label = "Another Release", "Another Label"
				f.stopRematch(t, late, right, 0, 1)
				f.editAlbum(t, 0, true, map[string]string{"label": typed})
				f.revert(t, id)
				for i := range f.items {
					it := f.item(t, i)
					info := albumFacts(t, f.ctx, f.svc, it.AlbumPID)
					row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, it.AlbumPID, "label")
					if info.Label != typed || fileTag(t, f.paths[i], tag.Label) != typed || row == nil || row.Source != model.SourceUser || !row.Locked {
						t.Errorf("song %d: label %q (%+v), in the file %q, want %q as the person's, locked", i, info.Label, row, fileTag(t, f.paths[i], tag.Label), typed)
					}
					if it.Album != "Before" || info.Barcode != fileBarcode || fileTag(t, f.paths[i], tag.Barcode) != fileBarcode {
						t.Errorf("song %d on %q: barcode %q, in the file %q, want its own album and barcode", i, it.Album, info.Barcode, fileTag(t, f.paths[i], tag.Barcode))
					}
				}
			})
		}
	}
}

// A disc title and an ISRC a person changed or locked since the approval stay
// when that is undone. As the approval left them, or only unlocked, they go.
func TestAnUndoKeepsTheDiscTitleAndCodeSetSince(t *testing.T) {
	t.Parallel()
	const otherISRC = "USRC17607839"
	for _, tc := range []struct {
		name        string
		title, isrc []string
		lock        *bool
		wantTitle   string
		wantISRC    string
		wantLocked  bool
	}{
		{name: "nothing", wantTitle: "Bonus"},
		{name: "typed", title: []string{"My Remixes"}, isrc: []string{otherISRC}, wantTitle: "My Remixes", wantISRC: otherISRC, wantLocked: true},
		{name: "cleared", title: []string{}, isrc: []string{""}},
		{name: "locked", lock: new(true), wantTitle: "Remixes", wantISRC: approvedISRC, wantLocked: true},
		{name: "unlocked", lock: new(false), wantTitle: "Bonus"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{},
				approvalTrack{title: "One", album: "Before"}, approvalTrack{title: "Two", album: "Before", tags: map[string]string{discTitleKey: "Bonus"}})
			id, _ := f.approve(t, approvedFacts("One", "Two"), 0, 1)
			api := itemAPIPID(f.items[1])
			if tc.title != nil {
				if _, err := f.svc.Editor.SetItemTag(f.ctx, f.uc, api, discTitleKey, tc.title, MetadataEditParams{WriteBack: true, Lock: true}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.isrc != nil {
				if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, api, map[string]string{"isrc": tc.isrc[0]}, MetadataEditParams{WriteBack: true, Lock: true}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.lock != nil {
				if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, api, []string{"isrc", model.TagLockField(discTitleKey)}, *tc.lock); err != nil {
					t.Fatal(err)
				}
			}
			f.revert(t, id)
			it := f.item(t, 1)
			title := strings.Join(customTag(t, f.ctx, f.svc, it.PID, discTitleKey), "; ")
			if title != tc.wantTitle || fileTag(t, f.paths[1], discTitleKey) != tc.wantTitle {
				t.Errorf("disc title %q, in the file %q, want %q", title, fileTag(t, f.paths[1], discTitleKey), tc.wantTitle)
			}
			if it.ISRC != tc.wantISRC || fileTag(t, f.paths[1], tag.ISRC) != tc.wantISRC {
				t.Errorf("ISRC %q, in the file %q, want %q", it.ISRC, fileTag(t, f.paths[1], tag.ISRC), tc.wantISRC)
			}
			rows, err := f.svc.Ingest.itemRowsOf(f.ctx, it.PID)
			// The catalog drops a cleared tag's lock.
			if err != nil || rows.held["isrc"] != (tc.wantLocked || tc.name == "cleared") || rows.held[model.TagLockField(discTitleKey)] != tc.wantLocked {
				t.Errorf("held by a person: %v (%v), want the title %v", rows.held, err, tc.wantLocked)
			}
			if it.Album != "Before" || it.TrackTotal != 0 {
				t.Errorf("the track is on %q of %d, want all else as it was", it.Album, it.TrackTotal)
			}
		})
	}
}

// An undo that stopped before or after it wrote the tracks, asked for again,
// ends as one that did not, and keeps what a person set since.
func TestAStoppedUndoFinishesOnTheNext(t *testing.T) {
	t.Parallel()
	tracks := []approvalTrack{
		{title: "One", album: "One", tags: map[string]string{"BARCODE": fileBarcode, "LABEL": "First Label"}},
		{title: "Two", album: "Two", tags: map[string]string{"BARCODE": "4006381333931", "LABEL": "Second Label", discTitleKey: "Bonus"}},
	}
	for _, written := range []bool{false, true} {
		for _, typed := range []bool{false, true} {
			t.Run(fmt.Sprintf("written %v, typed %v", written, typed), func(t *testing.T) {
				t.Parallel()
				f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
				before := []string{f.whole(t, 0), f.whole(t, 1)}
				id, _ := f.approve(t, approvedFacts("One", "Two"), 0, 1)
				if typed {
					f.editAlbum(t, 0, true, map[string]string{"label": "My Label"})
				}
				stopped := errors.New("the server stopped")
				f.svc.Ingest.undoFieldsHook = func(ctx context.Context, edits []model.ItemFieldEdit, opts waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
					if written {
						if _, err := f.svc.lib.EditItemsFields(ctx, edits, opts); err != nil {
							t.Error(err)
						}
					}
					return nil, stopped
				}
				if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err == nil {
					t.Fatal("the undo succeeded, want it stopped")
				}
				f.svc.Ingest.undoFieldsHook = nil
				f.revert(t, id)
				for i, barcode := range []string{fileBarcode, "4006381333931"} {
					if !typed {
						if got := f.whole(t, i); got != before[i] {
							t.Errorf("song %d:\n%s\nwant it as it was:\n%s", i, got, before[i])
						}
						continue
					}
					info := albumFacts(t, f.ctx, f.svc, f.item(t, i).AlbumPID)
					if label := fileTag(t, f.paths[i], tag.Label); label != "My Label" || info.Barcode != barcode || fileTag(t, f.paths[i], tag.Barcode) != barcode {
						t.Errorf("song %d: label %q in the file, barcode %q, in the file %q, want the label typed and its own barcode", i, label, info.Barcode, fileTag(t, f.paths[i], tag.Barcode))
					}
				}
			})
		}
	}
}
