package service

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	delay        time.Duration
	fail         error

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

// coverProvider is an injected cover provider answering every release.
type coverProvider struct{ data []byte }

func (coverProvider) Name() string                    { return "deezer" }
func (coverProvider) Capabilities() enrich.Capability { return enrich.CapCover }
func (p coverProvider) Enrich(_ context.Context, req enrich.Request) (*enrich.Candidate, error) {
	if req.Type != enrich.TargetRelease {
		return nil, nil
	}
	return &enrich.Candidate{Cover: &model.ArtImage{
		Data: p.data, Format: "png", Attribution: model.Attribution{SourceURL: "https://cdn.deezer.test/cover/1000x1000.png"},
	}}, nil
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

// pendingMatch opens a pending rematch entry over items, offering cand.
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
		Origin: reviewOriginRematch, Title: cand.Title, TrackCount: len(items),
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

func (f approvalFixture) approveAs(t *testing.T, cand reviewCandidateDoc) (string, []string) {
	t.Helper()
	e := pendingMatch(t, f.ctx, f.svc, cand, f.it)
	_, said, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	return e.ID, said.Warnings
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
		prov.SourceURL != fakeArchive+"/release/"+approvedRelease+"/front-500" {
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

// With no release front the group's is taken, then a cover provider's.
func TestApprovalFallsBackToTheGroupThenAProvider(t *testing.T) {
	t.Parallel()
	t.Run("group", func(t *testing.T) {
		t.Parallel()
		f := openApprovalFixture(t, approvalSetup{
			origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
			covers: &fakeReleaseCovers{group: map[string][]byte{approvedGroup: thumbnailPNG(t, 70)}},
		})
		f.approve(t)
		prov := f.front(t)
		if prov == nil || prov.Provider != enrich.ProviderCoverArt ||
			prov.SourceURL != fakeArchive+"/release-group/"+approvedGroup+"/front-500" {
			t.Fatalf("front = %+v, want the archive's group front", prov)
		}
		if !f.locked(t) {
			t.Error("the group front is not locked")
		}
	})
	t.Run("provider", func(t *testing.T) {
		t.Parallel()
		f := openApprovalFixture(t, approvalSetup{
			origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
			covers:    &fakeReleaseCovers{},
			providers: []enrich.Provider{coverProvider{data: thumbnailPNG(t, 90)}},
		})
		f.approve(t)
		if prov := f.front(t); prov == nil || prov.Source != model.SourceEnrichment || prov.Provider != "deezer" {
			t.Fatalf("front = %+v, want the provider's", prov)
		}
	})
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
				if _, err := f.svc.lib.SetArtLock(f.ctx, model.ArtTrack, f.it.PID, model.ArtRoleFront, true); err != nil {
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
	if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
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
	if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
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
	if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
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
	if prov := f.front(t); prov == nil || prov.Provider != enrich.ProviderCoverArt || !f.locked(t) {
		t.Fatalf("front = %+v, want the release's, locked", prov)
	}
}

// At the cover store's cap an auto-apply's cover is a background write:
// the archive is asked and the item takes the cover, but the store evicts
// nothing a pending entry names and keeps no copy. A person's approval in
// the same state displaces the cover named least recently.
func TestAnAutoApplyAtTheCoverCapEvictsNothing(t *testing.T) {
	t.Parallel()
	for name, auto := range map[string]bool{"auto-apply": true, "person": false} {
		t.Run(name, func(t *testing.T) {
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

			e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.it)
			if auto {
				var payload reviewPayload
				if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil {
					t.Fatal(err)
				}
				f.svc.Ingest.autoApplyEntry(f.ctx, &e, &payload, e.BestMBID, false)
			} else if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err != nil {
				t.Fatal(err)
			}
			if status, _ := decidedEntry(t, f.ctx, f.svc, e.ID); status == reviewPending {
				t.Fatal("the entry is still pending")
			}
			if _, asked := f.covers.spentAsking(); !slices.Equal(asked, []string{"release/" + approvedRelease}) {
				t.Errorf("the approval asked %v, want the release's front", asked)
			}
			if !bytes.Equal(filePicture(t, f.path), release) {
				t.Error("the file's picture is not the release's front")
			}
			kept := s.state(mustKey(releaseCoverKey(approvedRelease))).stored
			if stays := s.state(named).stored; stays != auto || kept == auto {
				t.Errorf("the named cover stays %v and the release's is kept %v, want %v and %v", stays, kept, auto, !auto)
			}
		})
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

// A bulk approval's cover fetches share one time bound: the call
// returns inside it, and the entries it did not reach carry the warning
// and keep what they had.
func TestBulkApprovalStaysInsideItsCoverBudget(t *testing.T) {
	// Not parallel: it bounds the call's wall-clock time, which sibling
	// tests sharing the process would eat into.
	const n = 20
	covers := &fakeReleaseCovers{delay: 3 * time.Second}
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) {
		c.ReleaseCovers = covers
		for i := range n {
			if _, err := fixtures.Generate(c.Roots[0].Path, fixtures.Spec{
				Name: fmt.Sprintf("bulk%02d", i), Codec: fixtures.CodecFLAC, Duration: time.Second,
				Tags: map[string]string{"TITLE": fmt.Sprintf("Bulk Cut %02d", i), "ARTIST": "Bulk Ensemble"},
			}); err != nil {
				t.Fatal(err)
			}
		}
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range n {
		_, pid := fixtureTrackPID(t, ctx, svc, uc, fmt.Sprintf("Bulk Cut %02d", i))
		it, err := svc.lib.Get(ctx, pid)
		if err != nil {
			t.Fatal(err)
		}
		// A release and group each, so no decision finds the archive's
		// answer to an earlier one kept.
		cand := approvedCandidate()
		cand.MBID, cand.ReleaseGroupMBID = backlogRelease(300+i), backlogRelease(400+i)
		cand.Pairings[0].Title = it.Title
		ids = append(ids, pendingMatch(t, ctx, svc, cand, it).ID)
	}
	start := time.Now()
	out := svc.Ingest.DecideReviewBulk(ctx, uc, ids, "approve")
	elapsed := time.Since(start)
	spent, asked := covers.spentAsking()
	t.Logf("the bulk call took %v, its cover fetches %v", elapsed, spent)
	if spent > bulkCoverBudget+500*time.Millisecond {
		t.Errorf("cover fetches took %v over %d asks, want inside the %v bound", spent, len(asked), bulkCoverBudget)
	}
	// Past the bound is only the decisions' catalog work.
	if limit := bulkCoverBudget + n*bulkDecisionWork; elapsed > limit {
		t.Errorf("the bulk call took %v, want inside %v: the %v bound and its decisions' catalog work", elapsed, limit, bulkCoverBudget)
	}
	unreached := 0
	for _, o := range out {
		if !o.OK {
			t.Fatalf("entry %s: %s %s", o.EntryID, o.Code, o.Error)
		}
		if hasWarning(o.Warnings, "in time") {
			unreached++
		}
	}
	if unreached < n-5 {
		t.Errorf("%d entries carry the out-of-time warning, want the %d the bound could not reach", unreached, n-5)
	}
	if last := out[n-1]; !hasWarning(last.Warnings, "in time") {
		t.Errorf("the last entry's warnings = %v, want the out-of-time warning", last.Warnings)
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

// bulkDecisionWork is what a test's bulk call may take past the cover
// bound for each decision in it, its catalog work: about two hundred
// milliseconds under the race detector alone, the rest of the allowance
// for other packages' tests sharing the machine. Twenty of them add up
// to the bound itself, so a call that waited out the bound twice still
// fails.
const bulkDecisionWork = 500 * time.Millisecond

const priorRelease = "1f2e3d4c-5b6a-4789-8a7b-6c5d4e3f2a1b"

// approvalTrack is one file of a multi-track fixture; other places it in
// a second library, and picture is its front picture, none when nil.
type approvalTrack struct {
	title, album string
	other        bool
	picture      []byte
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
			paths, err := fixtures.Generate(dir, fixtures.Spec{
				Name: fmt.Sprintf("cut%02d", i), Codec: fixtures.CodecFLAC, Duration: time.Second,
				Tags: map[string]string{"TITLE": tr.title, "ARTIST": "Test Ensemble", "ALBUM": tr.album},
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
	rows, err := svc.lib.EntityCuration(ctx, et, pid)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		if rows[i].Field == "mbid" {
			return &rows[i]
		}
	}
	return nil
}

// The bound is on the cover fetches alone: catalog work, however slow,
// spends none of it, so quick covers reach every entry of a bulk call.
func TestBulkApprovalChargesItsBoundOnlyWithCoverFetches(t *testing.T) {
	t.Parallel()
	const n = 4
	// A release each, so no entry's album answers with another's cover.
	covers := &fakeReleaseCovers{front: map[string][]byte{}}
	var tracks []approvalTrack
	var cands []reviewCandidateDoc
	for i := range n {
		title := fmt.Sprintf("Slow Cut %02d", i)
		tracks = append(tracks, approvalTrack{title: title, album: fmt.Sprintf("Slow Album %02d", i)})
		c := candidateOver(fmt.Sprintf("6a1f4c2e-8b3d-4e5f-9a0b-1c2d3e4f5a%02d", i), approvedGroup, title)
		c.Title = fmt.Sprintf("The Release %02d", i)
		covers.front[c.MBID] = thumbnailPNG(t, uint8(30+i))
		cands = append(cands, c)
	}
	f := openApprovalTracks(t, covers, tracks...)
	// Each decision's catalog work takes a third of the whole bound.
	f.svc.Ingest.editFieldsHook = func(ctx context.Context, edits []model.ItemFieldEdit, opts waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
		time.Sleep(bulkCoverBudget / 3)
		return f.svc.lib.EditItemsFields(ctx, edits, opts)
	}
	var ids []string
	for i, it := range f.items {
		ids = append(ids, pendingMatch(t, f.ctx, f.svc, cands[i], it).ID)
	}
	out := f.svc.Ingest.DecideReviewBulk(f.ctx, f.uc, ids, "approve")
	for i, o := range out {
		if !o.OK {
			t.Fatalf("entry %d: %s %s", i, o.Code, o.Error)
		}
		if hasWarning(o.Warnings, "cover") {
			t.Errorf("entry %d warnings = %v, want its cover fetched", i, o.Warnings)
		}
		if prov := f.front(t, i); prov == nil || prov.Level != model.ArtTrack || prov.Provider != enrich.ProviderCoverArt {
			t.Errorf("entry %d front = %+v, want the release's own", i, prov)
		}
	}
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
		if prov := f.front(t); prov == nil || prov.SourceURL != fakeArchive+"/release/"+rematchRelease+"/front-500" {
			t.Fatalf("front = %+v, want the rematched release's", prov)
		}
		if !f.locked(t) {
			t.Error("the rematched release's cover is not locked")
		}
		if !bytes.Equal(filePicture(t, f.path), second) {
			t.Error("the file's picture is not the rematched release's")
		}
		if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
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
		if prov := f.front(t); prov == nil || prov.SourceURL != fakeArchive+"/release/"+rematchRelease+"/front-500" {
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

// An archive that does not answer is not a release without a cover.
func TestApprovalSaysTheArchiveDidNotAnswer(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
		covers: &fakeReleaseCovers{fail: errors.New("archive: 503 Service Unavailable")},
	})
	_, warnings := f.approve(t)
	if !hasWarning(warnings, "the cover could not be fetched") || hasWarning(warnings, "no cover found") {
		t.Errorf("warnings = %v, want the cover named as not fetched", warnings)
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
		if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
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
		if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e1.ID); err != nil {
			t.Fatalf("revert: %v", err)
		}
		if b = f.item(t, 1); b.AlbumMBID != approvedRelease || b.ReleaseGroupMBID != approvedGroup {
			t.Errorf("the second entry's album ids = %q / %q after the first's revert, want the release kept", b.AlbumMBID, b.ReleaseGroupMBID)
		}
	})
}

// A release another album already holds is not recorded on this one, and
// the decision says so once, naming the album.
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
	var held []string
	for _, w := range said.Warnings {
		if strings.Contains(w, "another album") {
			held = append(held, w)
		}
	}
	if len(held) != 1 || !strings.HasPrefix(held[0], "The Release: ") {
		t.Errorf("warnings = %v, want the release another album holds named once, by the album", said.Warnings)
	}
	for i := 1; i < 3; i++ {
		if got := f.item(t, i).AlbumMBID; got != "" {
			t.Errorf("item %d's album id = %q, want none", i, got)
		}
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
	_, said, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	open, shut := filepath.Base(f.paths[0]), filepath.Base(f.paths[1])
	if !hasWarning(said.Warnings, shut+": cover not written") {
		t.Errorf("warnings = %v, want %s named as not taking the cover", said.Warnings, shut)
	}
	if hasWarning(said.Warnings, open+": cover") {
		t.Errorf("warnings = %v, want nothing about %s's cover", said.Warnings, open)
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
	_, warnings := f.approve(t)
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
	_, warnings := f.approve(t)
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
	if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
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
	if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e.ID); err != nil {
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
	if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e.ID); err != nil {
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
			if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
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
	if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if got, row := artistID(t, f.ctx, f.svc, artist); got != "" || (row != nil && row.Locked) {
		t.Errorf("artist id after the revert = %q (%+v), want none, unlocked", got, row)
	}
}

// An artist that already holds an id keeps it, whatever the release says,
// and so does one a person locked with no id, as they do after clearing a
// wrong match.
func TestAnApprovalKeepsAnArtistsOwnID(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		edit waxbin.EntityEditOptions
		id   string
	}{
		{"its id", waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: enrich.ProviderMusicBrainz, Lock: model.LockOff}, trackArtistID},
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
			if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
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
	if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e.ID); err != nil {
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
	if len(artists) != 1 || artists[0].PID != string(artist) || artists[0].MBID != "" || artists[0].Applied != releaseArtistID {
		t.Errorf("snapshot artists = %+v, want the one artist, with no id before", artists)
	}
	if mark := snap.Tags[string(f.it.PID)][releaseStatusKey]; !slices.Equal(mark.Values, []string{releaseStatusUnofficial}) || !mark.Locked {
		t.Errorf("snapshot mark = %+v, want it as the first attempt found it", mark)
	}
	if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e.ID); err != nil {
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
			if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e.ID); err != nil {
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
	if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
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

// An artist id a person set or cleared in the artist editor after the
// approval renamed the artist stays as they left it when the approval is
// undone: the revert gives back no id the nightly pass gave it before.
func TestARevertLeavesAnArtistIDAHandChangedSince(t *testing.T) {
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
			if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
				t.Fatalf("revert: %v", err)
			}
			artist := creditedArtist(t, f.ctx, f.svc, f.it.PID, "Test Ensemble")
			if got, row := artistID(t, f.ctx, f.svc, artist); got != c.id || row == nil || row.Source != model.SourceUser {
				t.Errorf("Test Ensemble's id after the revert = %q (%+v), want the person's, %q", got, row, c.id)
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
	if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, first); err != nil {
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
				if err := f.svc.lib.Lock(f.ctx, f.it.PID, "artist"); err != nil {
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
			if _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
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
