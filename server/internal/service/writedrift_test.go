package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	waxlabel "github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxdeck/fixtures"
)

// fileTag reads one tag off a file.
func fileTag(t *testing.T, path string, key tag.Key) string {
	t.Helper()
	doc, err := waxlabel.ParseFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if vals, ok := doc.Get(key); ok && len(vals) > 0 {
		return vals[0]
	}
	return ""
}

// writeUnsyncedIssues lists the items the rule for tags out of sync
// holds, after a sweep.
func writeUnsyncedIssues(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) []string {
	t.Helper()
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	issues, _, err := svc.Health.ListHealthIssuesFor(ctx, uc, ruleWriteUnsynced, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, it := range issues {
		out = append(out, it.PID)
	}
	return out
}

// A catalog-only edit owes the file its values: the rule lists the item,
// and its fix writes every owed value - a field, a credit, a custom tag -
// counting the item filled once nothing is owed.
func TestAWriteUnsyncedFixPaysWhatAnEditLeftOwed(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, path, pid := managedTrackFixture(t)
	if _, err := svc.Editor.EditItemMetadata(ctx, uc, pid, map[string]string{"genre": "Dub", "comment": "late night"},
		MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Editor.SetItemTag(ctx, uc, pid, "MOOD", []string{"calm"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	if got := writeUnsyncedIssues(t, ctx, svc, uc); len(got) != 1 || got[0] != pid {
		t.Fatalf("listed = %v, want the edited track", got)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	sum := fixSummary(t, ctx, svc, uc, start.TaskID)
	if sum.Attempted != 1 || sum.Filled != 1 {
		t.Fatalf("summary %+v, want the track filled", sum)
	}
	if fileTag(t, path, tag.Genre) != "Dub" || fileTag(t, path, tag.Comment) != "late night" || fileTag(t, path, tag.Key("MOOD")) != "calm" {
		t.Fatalf("file = genre %q, comment %q, mood %q; want the edits written",
			fileTag(t, path, tag.Genre), fileTag(t, path, tag.Comment), fileTag(t, path, tag.Key("MOOD")))
	}
	if got := writeUnsyncedIssues(t, ctx, svc, uc); len(got) != 0 {
		t.Fatalf("still listed = %v, want none", got)
	}
}

// A fix on an item whose file already carries its values does nothing
// and says so, rather than counting a fill.
func TestAWriteUnsyncedFixOnAnItemInSyncIsNotAFill(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, _, pid := managedTrackFixture(t)
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	sum := fixSummary(t, ctx, svc, uc, start.TaskID)
	if sum.Filled != 0 || sum.Skipped["already in sync"] != 1 {
		t.Fatalf("summary %+v, want the track skipped as already in sync", sum)
	}
}

// A value a clean-up pass normalized in the catalog alone is not counted
// against the file: a library-wide genre clean-up would otherwise list
// every item it touched.
func TestANormalizedValueIsNotOwedToTheRule(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, _, pid := managedTrackFixture(t)
	_, bare, _ := parseAPIPID(pid)
	if _, err := svc.lib.EditManyFields(ctx, []model.PID{bare}, map[string]string{"genre": "Rock"},
		waxbin.EditOptions{Lock: model.LockUnchanged, Source: model.SourceNormalize}); err != nil {
		t.Fatal(err)
	}
	if got := writeUnsyncedIssues(t, ctx, svc, uc); len(got) != 0 {
		t.Fatalf("listed = %v, want a normalized value left to the file", got)
	}
}

// Re-asserting a title its file supplied, to bring a merely unsynced
// file back in line, credits the tags with it, not a person.
func TestPayingUnsyncedDriftKeepsATagValueTheTags(t *testing.T) {
	t.Parallel()
	ctx, svc, _, _, pid := managedTrackFixture(t)
	it, err := svc.getItem(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Ingest.payWriteDrift(ctx, it, writeDrift{unsynced: true}); err != nil {
		t.Fatal(err)
	}
	prov, err := svc.lib.Provenance(ctx, it.PID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range prov {
		if p.Field == "title" && p.Source == model.SourceUser {
			t.Fatalf("title provenance = %+v, want it left the tags'", p)
		}
	}
}

// A cover cleared from a track has nothing of its own to embed: paying
// what the clear left owed does not make the album's picture the track's
// own, nor write it into the file.
func TestPayingOwedArtLeavesAClearedCoverCleared(t *testing.T) {
	t.Parallel()
	ctx, svc, _, _, pid := managedTrackFixture(t)
	it, err := svc.getItem(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.lib.SetEntityArt(ctx, model.ArtAlbum, it.AlbumPID, model.ArtRoleFront, coverPNG(t, 40),
		waxbin.ArtEditOptions{Source: model.SourceUser}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Ingest.payOwedArt(ctx, it, model.Attribution{Source: model.SourceUser}); err != nil {
		t.Fatal(err)
	}
	roles, err := svc.lib.ArtRoles(ctx, model.EntityRef{Type: model.ArtTrack, PID: it.PID})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range roles {
		if r.Role == model.ArtRoleFront && r.SourceHash != "" {
			t.Fatalf("the track holds a front cover of its own after the fix: %+v", r)
		}
	}
}

// A track's own cover set in the catalog alone is what paying owed art
// writes into its file.
func TestPayingOwedArtEmbedsTheTracksOwnCover(t *testing.T) {
	t.Parallel()
	ctx, svc, _, path, pid := managedTrackFixture(t)
	it, err := svc.getItem(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.lib.SetItemArt(ctx, it.PID, model.ArtRoleFront, coverPNG(t, 40),
		waxbin.ArtEditOptions{Source: model.SourceUser}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Ingest.payOwedArt(ctx, it, model.Attribution{Source: model.SourceUser}); err != nil {
		t.Fatal(err)
	}
	doc, err := waxlabel.ParseFile(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Pictures()) == 0 {
		t.Fatal("the track's own cover was not written into its file")
	}
}

// The fix grades an item by the files the sweep grades it by: a copy in
// a read-only library, which no write reaches, does not keep an item the
// rule no longer lists from counting as filled.
func TestAReadOnlyCopyDoesNotHoldAWriteDriftFixBack(t *testing.T) {
	t.Parallel()
	archive := t.TempDir()
	var paths []string
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) {
		c.Roots[0].Managed = true
		c.Roots = append(c.Roots, Root{Name: "archive", Path: archive})
		var err error
		if paths, err = fixtures.Generate(c.Roots[0].Path, fixtures.Spec{
			Name: "stray", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
			Tags: map[string]string{"TITLE": "Stray", "ARTIST": "Nomad", "ALBUM": "Wander", "TRACKNUMBER": "1"},
		}); err != nil {
			t.Fatal(err)
		}
	})
	raw, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archive, filepath.Base(paths[0])), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	libs, err := svc.lib.Libraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range libs {
		if filepath.Clean(lib.DisplayRoot) == filepath.Clean(archive) {
			if err := svc.Settings.LibraryReadOnlySet(ctx, uc, apiPID(PrefixLibrary, lib.PID), true); err != nil {
				t.Fatal(err)
			}
		}
	}
	items, err := svc.lib.Query(ctx, query.New(query.EntityItems).Build(), "")
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %v (%v), want the one track", items, err)
	}
	pid := apiPID(PrefixTrack, items[0].PID)
	if _, err := svc.Editor.EditItemMetadata(ctx, uc, pid, map[string]string{"genre": "Dub"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, ctx, svc, uc, start.TaskID); sum.Filled != 1 {
		t.Fatalf("summary %+v, want the track filled", sum)
	}
	if got := writeUnsyncedIssues(t, ctx, svc, uc); len(got) != 0 {
		t.Fatalf("still listed = %v, want none", got)
	}
}

// A write the item's own file refuses is skipped as refused, its values
// still owed.
func TestAWriteDriftFixTheFileRefusesIsSkippedAsRefused(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a folder cannot be made unwritable here")
	}
	ctx, svc, uc, path, pid := managedTrackFixture(t)
	if _, err := svc.Editor.EditItemMetadata(ctx, uc, pid, map[string]string{"genre": "Dub"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, ctx, svc, uc, start.TaskID); sum.Filled != 0 || sum.Skipped["write refused"] != 1 {
		t.Fatalf("summary %+v, want the track skipped as refused", sum)
	}
}

// A composer typed over the credit it retired is what the file is owed:
// the fix writes it, and re-asserting the retired credit, which has no
// names left, does not clear it from the catalog and the file.
func TestAWriteDriftFixKeepsAComposerTypedOverItsCredit(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, path, pid := managedTrackFixture(t)
	if _, err := svc.Editor.SetItemCredits(ctx, uc, pid, "composer", []string{"Ada Credit"}, MetadataEditParams{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Editor.EditItemMetadata(ctx, uc, pid, map[string]string{"composer": "Typed Composer"},
		MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, ctx, svc, uc, start.TaskID); sum.Filled != 1 {
		t.Fatalf("summary %+v, want the track filled", sum)
	}
	it, err := svc.getItem(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if it.Composer != "Typed Composer" || fileTag(t, path, tag.Composer) != "Typed Composer" {
		t.Fatalf("composer = catalog %q, file %q; want the typed value in both", it.Composer, fileTag(t, path, tag.Composer))
	}
}

// A composer credit a clean-up pass respelled in the catalog alone is
// paid under the clean-up's name: the file gets the column the catalog
// holds, and the retired credit, which has no names left, clears nothing.
func TestAWriteDriftFixPaysANormalizedComposerItsCreditStillOwes(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, path, pid := managedTrackFixture(t)
	_, bare, _ := parseAPIPID(pid)
	if _, err := svc.Editor.SetItemCredits(ctx, uc, pid, "composer", []string{"ada credit"}, MetadataEditParams{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.lib.EditManyFields(ctx, []model.PID{bare}, map[string]string{"composer": "Ada Credit"},
		waxbin.EditOptions{Lock: model.LockUnchanged, Source: model.SourceNormalize}); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, ctx, svc, uc, start.TaskID); sum.Filled != 1 {
		t.Fatalf("summary %+v, want the track filled", sum)
	}
	it, err := svc.getItem(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if it.Composer != "Ada Credit" || fileTag(t, path, tag.Composer) != "Ada Credit" {
		t.Fatalf("composer = catalog %q, file %q; want the respelled value in both", it.Composer, fileTag(t, path, tag.Composer))
	}
	prov, err := svc.lib.Provenance(ctx, bare)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range prov {
		if (p.Field == "composer" || p.Field == model.CreditField(model.RoleComposer)) && p.Source != model.SourceNormalize {
			t.Fatalf("provenance %s = %+v, want the clean-up's", p.Field, p.Attribution)
		}
	}
}

// A source's artist set over a person's credit is paid as the source's:
// the credit it retired is not re-asserted as a person's edit.
func TestAWriteDriftFixLeavesASourcesArtistTheSources(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, path, pid := managedTrackFixture(t)
	_, bare, _ := parseAPIPID(pid)
	if _, err := svc.Editor.SetItemCredits(ctx, uc, pid, "artist", []string{"Credit Person"}, MetadataEditParams{}); err != nil {
		t.Fatal(err)
	}
	if err := svc.lib.EditFields(ctx, bare, map[string]string{"artist": "Enriched Artist"}, waxbin.EditOptions{
		Source: model.SourceEnrichment, Provider: "musicbrainz",
	}); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, ctx, svc, uc, start.TaskID); sum.Filled != 1 {
		t.Fatalf("summary %+v, want the track filled", sum)
	}
	if got := fileTag(t, path, tag.Artist); got != "Enriched Artist" {
		t.Fatalf("file artist = %q, want the source's value", got)
	}
	prov, err := svc.lib.Provenance(ctx, bare)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range prov {
		if (p.Field == "artist" || p.Field == model.CreditField(model.RoleArtist)) && p.Source != model.SourceEnrichment {
			t.Fatalf("provenance %s = %+v, want the artist left the source's", p.Field, p.Attribution)
		}
	}
}

// Paying a fetched cover the catalog alone took keeps where it was
// fetched from, beside the source and provider.
func TestPayingOwedArtKeepsWhereTheCoverWasFetched(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, _, pid := managedTrackFixture(t)
	it, err := svc.getItem(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	const fetched = "https://covers.example.org/stray.png"
	if err := svc.lib.SetItemArt(ctx, it.PID, model.ArtRoleFront, coverPNG(t, 40), waxbin.ArtEditOptions{
		Source: model.SourceEnrichment, Provider: "musicbrainz", SourceURL: fetched,
	}); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, ctx, svc, uc, start.TaskID); sum.Filled != 1 {
		t.Fatalf("summary %+v, want the track filled", sum)
	}
	p, err := svc.lib.ArtProvenance(ctx, model.EntityRef{Type: model.ArtTrack, PID: it.PID}, model.ArtRoleFront)
	if err != nil {
		t.Fatal(err)
	}
	if p.Source != model.SourceEnrichment || p.Provider != "musicbrainz" || p.SourceURL != fetched {
		t.Fatalf("cover attribution = %+v, want the fetch's source, provider and url", p.Attribution)
	}
}

// A write the files refused is a refusal only when nothing else in the
// pass failed outright.
func TestAWriteDriftPassThatAlsoFailedIsNotARefusal(t *testing.T) {
	t.Parallel()
	refused := &waxbin.WriteBackError{ItemPID: "tr-refused"}
	if !writeBackRefusedOnly(errors.Join(refused, &waxbin.WriteBackError{ItemPID: "tr-other"})) {
		t.Error("refusals alone did not read as a refusal")
	}
	if writeBackRefusedOnly(errors.Join(refused, errors.New("store gone"))) {
		t.Error("a refusal joined with a hard failure read as a refusal")
	}
	if writeBackRefusedOnly(errors.Join(errors.New("store gone"), fmt.Errorf("pay: %w", refused))) {
		t.Error("a hard failure joined with a wrapped refusal read as a refusal")
	}
}

// A file a refused write left unsynced is rewritten by the fix even when
// all it still owes is its album's value, which only the album's editor
// writes.
func TestAWriteDriftFixRewritesAnUnsyncedFileThatOwesOnlyItsAlbum(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, _, pid := readOnlyFixture(t)
	it, err := svc.getItem(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := svc.Editor.EditEntity(ctx, "album", apiPID(PrefixAlbum, it.AlbumPID), map[string]string{"label": "Night Shift"},
		MetadataEditParams{WriteBack: true}); err != nil || len(out.Failures) != 1 {
		t.Fatalf("album edit = %+v (%v), want its write refused", out.Failures, err)
	}
	setLibrariesReadOnly(t, ctx, svc, uc, false)
	unsynced := func() bool {
		t.Helper()
		rows, err := svc.lib.FileDiagnostics(ctx, model.DiagnosticFilter{ItemPID: it.PID})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Code == model.DiagTagWriteUnsynced || r.Code == model.DiagTagWriteLost {
				return true
			}
		}
		return false
	}
	if !unsynced() {
		t.Fatal("the refused write left no unsynced row")
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	fixSummary(t, ctx, svc, uc, start.TaskID)
	if unsynced() {
		t.Fatal("the fix left the file unsynced")
	}
}

// A catalog-only release id clear owes every member file its strip, and
// the rule-wide fix pays them all through the album's first listed track:
// each later track reads in sync because the fix paid its album, so it
// counts as filled rather than already in sync.
func TestAWriteFixCountsTracksItsAlbumPaymentSettledAsFilled(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, releaseTags)
	second, _ := f.withPinnedTrack(t, "second", "Second", 2)
	third, _ := f.withPinnedTrack(t, "third", "Third", 3)
	album := apiPID(PrefixAlbum, f.item(t).AlbumPID)
	out, err := f.svc.Editor.EditEntity(f.ctx, "album", album, map[string]string{"mbid": ""}, MetadataEditParams{Lock: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.StripsOwed != 3 {
		t.Fatalf("strips owed = %d, want the three member files", out.StripsOwed)
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 3 {
		t.Fatalf("tags out of sync = %v, want the three tracks", got)
	}
	start, err := f.svc.Health.StartHealthFix(f.ctx, f.uc, ruleWriteUnsynced, nil)
	if err != nil {
		t.Fatal(err)
	}
	sum := fixSummary(t, f.ctx, f.svc, f.uc, start.TaskID)
	if sum.Attempted != 3 || sum.Filled != 3 || sum.Failed != 0 {
		t.Fatalf("write fix %+v, want all three tracks filled", sum)
	}
	for _, p := range []string{f.path, second, third} {
		if got := fileTag(t, p, tag.MBReleaseID); got != "" {
			t.Errorf("%s release id = %q, want it stripped", filepath.Base(p), got)
		}
	}
}

// An album clear that leaves strips owed asks for a health sweep, so the
// rule the client points at lists the files without waiting for the
// daily one. An edit that owes no strip asks for none.
func TestAnEntityClearOwingStripsQueuesAHealthSweep(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, releaseTags)
	album := apiPID(PrefixAlbum, f.item(t).AlbumPID)
	if _, err := f.svc.Editor.EditEntity(f.ctx, "album", album, map[string]string{"label": "Night Shift"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	if f.svc.Health.SweepRequested(f.ctx) {
		t.Fatal("an edit owing no strip asked for a sweep")
	}
	out, err := f.svc.Editor.EditEntity(f.ctx, "album", album, map[string]string{"mbid": ""}, MetadataEditParams{Lock: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.StripsOwed != 1 {
		t.Fatalf("strips owed = %d, want the track's file", out.StripsOwed)
	}
	if !f.svc.Health.SweepRequested(f.ctx) {
		t.Fatal("the clear left strips owed and asked for no sweep")
	}
}

// Writing a catalog-only clear to the files repeats it with write-back,
// which owes no strip: it asks for a sweep too, so the files the last
// sweep listed as out of sync leave the list without waiting for the
// daily one.
func TestAClearWrittenToTheFilesQueuesAHealthSweep(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, releaseTags)
	album := apiPID(PrefixAlbum, f.item(t).AlbumPID)
	if _, err := f.svc.Editor.EditEntity(f.ctx, "album", album, map[string]string{"mbid": ""}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Health.RunHealthSweep(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 1 {
		t.Fatalf("tags out of sync = %v, want the track", got)
	}
	out, err := f.svc.Editor.EditEntity(f.ctx, "album", album, map[string]string{"mbid": ""}, MetadataEditParams{WriteBack: true, Lock: true, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.StripsOwed != 0 {
		t.Fatalf("strips owed = %d, want none once written", out.StripsOwed)
	}
	if !f.svc.Health.SweepRequested(f.ctx) {
		t.Fatal("the clear written to the files asked for no sweep")
	}
	if err := f.svc.Health.RunHealthSweep(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 0 {
		t.Errorf("tags out of sync = %v after the sweep, want none", got)
	}
}

// An id enrichment set in the catalog alone (tag writes off) is named by
// no file, so clearing it owes no strip: the form answers none, and the
// rule lists nothing after a sweep.
func TestClearingAnEnrichmentMatchOwesNoStrip(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, nil)
	it := f.item(t)
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, it.AlbumPID, map[string]string{"mbid": approvedRelease},
		waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: "musicbrainz"}); err != nil {
		t.Fatal(err)
	}
	album := apiPID(PrefixAlbum, it.AlbumPID)
	out, err := f.svc.Editor.EditEntity(f.ctx, "album", album, map[string]string{"mbid": ""}, MetadataEditParams{})
	if err != nil {
		t.Fatal(err)
	}
	if out.StripsOwed != 0 {
		t.Fatalf("strips owed = %d, want none: no file named the id", out.StripsOwed)
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 0 {
		t.Fatalf("tags out of sync = %v, want none", got)
	}
}

// A catalog-only detach of a member whose file names the release owes
// that file its strip, and asks for a health sweep so the rule lists it
// without waiting for the daily one. Detaching again with write-back
// pays it and asks too, so the file leaves the list.
func TestADetachOwingAStripQueuesAHealthSweep(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, releaseTags)
	f.withPinnedTrack(t, "second", "Second", 2)
	f.withPinnedTrack(t, "third", "Third", 3)
	out, err := f.svc.Editor.DetachItem(f.ctx, f.uc, f.pid, false)
	if err != nil {
		t.Fatal(err)
	}
	if out.StripsOwed != 1 {
		t.Fatalf("strips owed = %d, want the track's file", out.StripsOwed)
	}
	if !f.svc.Health.SweepRequested(f.ctx) {
		t.Fatal("the detach left a strip owed and asked for no sweep")
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 1 {
		t.Fatalf("tags out of sync = %v, want the detached track", got)
	}
	if f.svc.Health.SweepRequested(f.ctx) {
		t.Fatal("the sweep left its request standing")
	}
	out, err = f.svc.Editor.DetachItem(f.ctx, f.uc, f.pid, true)
	if err != nil {
		t.Fatal(err)
	}
	if out.StripsOwed != 0 {
		t.Fatalf("strips owed = %d after the strip was written, want none", out.StripsOwed)
	}
	if !f.svc.Health.SweepRequested(f.ctx) {
		t.Fatal("the detach written to the files asked for no sweep")
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 0 {
		t.Fatalf("tags out of sync = %v after the strip, want none", got)
	}
}

// What an approval left a read-only library's files owing goes into them
// once the library takes writes: the tracks' own values and what the
// release gave their album, which one payment settles for all of them.
func TestAWriteDriftFixPaysWhatAnApprovalLeftOwed(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "One", album: "Owed", tags: map[string]string{"BARCODE": fileBarcode}},
		approvalTrack{title: "Two", album: "Owed", tags: map[string]string{"BARCODE": fileBarcode}})
	setLibrariesReadOnly(t, f.ctx, f.svc, f.uc, true)
	f.approve(t, approvedFacts("One", "Two"), 0, 1)
	if got := fileTag(t, f.paths[1], tag.Barcode); got != fileBarcode {
		t.Fatalf("file barcode in a read-only library = %q, want its own", got)
	}
	setLibrariesReadOnly(t, f.ctx, f.svc, f.uc, false)
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 2 {
		t.Fatalf("tags out of sync = %v, want both tracks", got)
	}
	start, err := f.svc.Health.StartHealthFix(f.ctx, f.uc, ruleWriteUnsynced, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, f.ctx, f.svc, f.uc, start.TaskID); sum.Attempted != 2 || sum.Filled != 2 {
		t.Fatalf("write fix %+v, want both tracks filled", sum)
	}
	for _, path := range f.paths {
		for key, want := range map[tag.Key]string{
			tag.Barcode: approvedBarcode, tag.Label: "Tidal Works; Breakwater", tag.CatalogNumber: "TW019D",
			tag.ReleaseCountry: "XW", tag.MBReleaseID: approvedRelease, tag.DiscTotal: "2",
		} {
			if got := strings.Join(fileTags(t, path, key), "; "); got != want {
				t.Errorf("%s %s = %q, want %q", filepath.Base(path), key, got, want)
			}
		}
	}
	if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, f.item(t, 0).AlbumPID, "barcode"); row == nil || !row.Locked || row.Provider != reviewMatchProvider {
		t.Errorf("barcode = %+v, want it still MusicBrainz's, locked", row)
	}
}

// fixUnsynced runs the write rule's fix over the library.
func (f tracksFixture) fixUnsynced(t *testing.T) healthFixSummary {
	t.Helper()
	start, err := f.svc.Health.StartHealthFix(f.ctx, f.uc, ruleWriteUnsynced, nil)
	if err != nil {
		t.Fatal(err)
	}
	return fixSummary(t, f.ctx, f.svc, f.uc, start.TaskID)
}

// wantUnsynced checks which tracks the write rule lists after a sweep.
func (f tracksFixture) wantUnsynced(t *testing.T, step string, tracks ...int) {
	t.Helper()
	want := []string{}
	for _, i := range tracks {
		want = append(want, itemAPIPID(f.items[i]))
	}
	got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s: tags out of sync = %v, want %v", step, got, want)
	}
}

// artistOf is the artist of a track's name.
func (f tracksFixture) artistOf(t *testing.T, i int, name string) model.PID {
	t.Helper()
	credits, err := f.svc.lib.Credits(f.ctx, f.items[i].PID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range credits {
		if c.Name == name && c.ArtistPID != "" {
			return c.ArtistPID
		}
	}
	t.Fatalf("no %q among %+v", name, credits)
	return ""
}

// setArtistID types an artist's id in the artist editor.
func (f tracksFixture) setArtistID(t *testing.T, artist model.PID, id string, p MetadataEditParams) EditOutcomeDTO {
	t.Helper()
	out, err := f.svc.Editor.EditEntity(f.ctx, "artist", apiPID(PrefixArtist, artist), map[string]string{"mbid": id}, p)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

const (
	nomadArtistID = "a1a1a1a1-0000-4000-8000-000000000001"
	guestArtistID = "b2b2b2b2-0000-4000-8000-000000000002"
)

// An artist's id typed without writing it is owed by every file crediting
// them, and one edit of the artist pays them all. Taken back the same way, it
// comes off them again.
func TestAWriteDriftFixPaysAnArtistIDAPersonGave(t *testing.T) {
	t.Parallel()
	for _, lock := range []bool{true, false} {
		t.Run(fmt.Sprintf("locked %v", lock), func(t *testing.T) {
			t.Parallel()
			nomad := map[string]string{"ARTIST": "Nomad"}
			f := openApprovalTracks(t, nil, approvalTrack{title: "One", album: "Wander", tags: nomad}, approvalTrack{title: "Two", album: "Settle", tags: nomad})
			artist := f.artistOf(t, 0, "Nomad")
			for _, id := range []string{nomadArtistID, ""} {
				f.setArtistID(t, artist, id, MetadataEditParams{Lock: lock, Force: true})
				f.wantUnsynced(t, fmt.Sprintf("id %q", id), 0, 1)
				at, err := f.svc.lib.LatestChangeSeq(f.ctx)
				if err != nil {
					t.Fatal(err)
				}
				if sum := f.fixUnsynced(t); sum.Attempted != 2 || sum.Filled != 2 {
					t.Fatalf("id %q: write fix %+v, want both tracks filled", id, sum)
				}
				for _, path := range f.paths {
					if got := fileTag(t, path, tag.MBArtistID); got != id {
						t.Errorf("%s artist id = %q, want %q", filepath.Base(path), got, id)
					}
				}
				changes, err := f.svc.lib.Changes(f.ctx, at)
				if err != nil {
					t.Fatal(err)
				}
				edits := 0
				for _, c := range changes {
					if c.EntityPID == artist {
						edits++
					}
				}
				if edits != 1 {
					t.Errorf("id %q: the fix edited the artist %d times, want once for both tracks", id, edits)
				}
				f.wantUnsynced(t, "after the fix")
			}
		})
	}
}

// An artist's id an approval gave, or an undo put back, is the catalog's: no
// file is asked to take it.
func TestAnArtistIDNobodyTypedIsNotOwedToTheRule(t *testing.T) {
	t.Parallel()
	for _, by := range []waxbin.EntityEditOptions{
		entityEditAs(model.SourceEnrichment, reviewMatchProvider, true, false),
		entityEditAs(model.SourceTag, "", false, false),
		entityEditAs(model.SourceNormalize, "", false, false),
	} {
		t.Run(string(by.Source), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, nil, approvalTrack{title: "One", album: "Wander", tags: map[string]string{"ARTIST": "Nomad"}})
			if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeArtist, f.artistOf(t, 0, "Nomad"), map[string]string{"mbid": nomadArtistID}, by); err != nil {
				t.Fatal(err)
			}
			f.wantUnsynced(t, "given to the catalog")
		})
	}
}

// A file lists an id for everybody it credits or for nobody, so one with a
// guest nobody knows the id of refuses the artist's, whatever the fix does: it
// is no longer listed, other edits of the track included, and the editor goes
// on saying who is missing. The guest's id brings it back, and in goes both.
func TestAFileThatCannotTakeAnArtistIDIsNotListed(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, nil,
		approvalTrack{title: "One", album: "Wander", tags: map[string]string{"ARTIST": "Nomad"}},
		approvalTrack{title: "Two", album: "Settle", tags: map[string]string{"ARTIST": "Nomad feat. Delta"}})
	f.setArtistID(t, f.artistOf(t, 0, "Nomad"), nomadArtistID, MetadataEditParams{Lock: true})
	if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, itemAPIPID(f.items[1]), map[string]string{"genre": "Dub"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	f.wantUnsynced(t, "before the fix", 0, 1)
	if sum := f.fixUnsynced(t); sum.Filled != 1 || sum.Skipped["write refused"] != 1 {
		t.Fatalf("write fix %+v, want one filled and one refused", sum)
	}
	if got := fileTag(t, f.paths[0], tag.MBArtistID); got != nomadArtistID {
		t.Errorf("artist id = %q, want the one typed", got)
	}
	if got, ids := fileTag(t, f.paths[1], tag.Genre), fileTags(t, f.paths[1], tag.MBArtistID); got != "Dub" || len(ids) != 0 {
		t.Errorf("the file with the guest has genre %q and ids %v, want the genre and no id", got, ids)
	}
	f.wantUnsynced(t, "after the fix")
	issues, err := f.svc.Editor.writeBackIssues(f.ctx, f.uc, f.items[1].PID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(issues, func(is WriteBackIssueDTO) bool { return strings.Contains(is.Detail, "none is known for Delta") }) {
		t.Errorf("issues = %+v, want the guest named", issues)
	}

	f.setArtistID(t, f.artistOf(t, 1, "Delta"), guestArtistID, MetadataEditParams{Lock: true})
	f.wantUnsynced(t, "the guest's id typed", 1)
	if sum := f.fixUnsynced(t); sum.Filled != 1 {
		t.Fatalf("write fix %+v, want the track filled", sum)
	}
	if got := fileTags(t, f.paths[1], tag.MBArtistID); !slices.Equal(got, []string{nomadArtistID, guestArtistID}) {
		t.Errorf("artist ids = %v, want both", got)
	}
	f.wantUnsynced(t, "after the second fix")
}

// What a pass wrote by an id the album has since lost comes off the files, and
// each disc keeps the catalog number and label its own file states.
func TestAWriteDriftFixTakesAWrongReleasesValuesOffAlone(t *testing.T) {
	t.Parallel()
	for _, lock := range []bool{true, false} {
		t.Run(fmt.Sprintf("locked %v", lock), func(t *testing.T) {
			t.Parallel()
			set := func(disc string) map[string]string {
				return map[string]string{"ALBUMARTIST": "Nomad", "DISCNUMBER": disc, "MUSICBRAINZ_ALBUMID": approvedRelease}
			}
			f := openApprovalTracksWith(t, nil, func(c *Config) { c.EnrichmentProviders = []enrich.Provider{narrator{}} },
				approvalTrack{title: "One", album: "Set", tags: set("1")}, approvalTrack{title: "Two", album: "Set", tags: set("2")}, approvalTrack{title: "Three", album: "Set", tags: set("3")})
			album := f.item(t, 0).AlbumPID
			if _, err := f.svc.lib.ApplyAlbumFacts(f.ctx, album, model.ReleaseFacts{MBID: approvedRelease,
				Labels: []string{"Wrong Label"}, CatalogNumbers: []string{"WRONG 1"}, Whole: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.lib.Enrich(f.ctx, waxbin.EnrichOptions{WriteTags: true}); err != nil {
				t.Fatal(err)
			}
			for _, path := range f.paths {
				if got := fileTag(t, path, tag.CatalogNumber); got != "WRONG 1" {
					t.Fatalf("%s catalog number = %q; the pass wrote none", filepath.Base(path), got)
				}
			}
			// The other discs are tagged by hand, each with the number on its spine.
			for i, number := range []string{"TW 2", "TW 3"} {
				setFileTag(t, f.paths[i+1], tag.CatalogNumber, number)
				setFileTag(t, f.paths[i+1], tag.Label, "Tidal Works")
			}
			if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.Editor.EditEntity(f.ctx, "album", apiPID(PrefixAlbum, album), map[string]string{"mbid": rematchRelease},
				MetadataEditParams{Lock: lock}); err != nil {
				t.Fatal(err)
			}
			f.wantUnsynced(t, "the id corrected", 0, 1, 2)
			if sum := f.fixUnsynced(t); sum.Filled != 3 {
				t.Fatalf("write fix %+v, want the three discs filled", sum)
			}
			for i, want := range []struct{ number, label string }{{}, {"TW 2", "Tidal Works"}, {"TW 3", "Tidal Works"}} {
				number, label, id := fileTag(t, f.paths[i], tag.CatalogNumber), fileTag(t, f.paths[i], tag.Label), fileTag(t, f.paths[i], tag.MBReleaseID)
				if number != want.number || label != want.label || id != rematchRelease {
					t.Errorf("disc %d has number %q, label %q, release %q; want %q, %q and the corrected one", i+1, number, label, id, want.number, want.label)
				}
			}
			f.wantUnsynced(t, "after the fix")
		})
	}
}

// A field the fix cannot read is left as it is: writing what it does not know
// would clear it.
func TestAWriteDriftFixLeavesAnOriginalDateAlone(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, path, pid := managedTrackFixture(t)
	it, err := svc.getItem(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.lib.EditEntity(ctx, model.MergeReleaseGroup, it.ReleaseGroupPID, map[string]string{"original_date": "1973-03-01"},
		waxbin.EntityEditOptions{Lock: model.LockOn}); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, ctx, svc, uc, start.TaskID); sum.Skipped["still out of sync"] != 1 {
		t.Errorf("summary %+v, want the track still out of sync", sum)
	}
	row := curationOf(t, ctx, svc, model.MergeReleaseGroup, it.ReleaseGroupPID, "original_date")
	if row == nil || row.Value != "1973-03-01" {
		t.Errorf("original date = %+v, want it kept", row)
	}
	if got := fileTag(t, path, tag.OriginalDate); got != "" {
		t.Errorf("file original date = %q, want none", got)
	}
}

// A release date owed to a file is written whole and stays whose it was, over
// a year typed before it that the file never took as well.
func TestAWriteDriftFixPaysAFullDate(t *testing.T) {
	t.Parallel()
	for _, typed := range []bool{false, true} {
		t.Run(fmt.Sprintf("year typed %v", typed), func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc, path, pid := managedTrackFixture(t)
			_, bare, _ := parseAPIPID(pid)
			if typed {
				if _, err := svc.Editor.EditItemMetadata(ctx, uc, pid, map[string]string{"year": "1999"}, MetadataEditParams{}); err != nil {
					t.Fatal(err)
				}
			}
			if err := svc.lib.EditFields(ctx, bare, map[string]string{"date": "2019-03-08"}, waxbin.EditOptions{
				Lock: model.LockOn, Source: model.SourceEnrichment, Provider: reviewMatchProvider,
			}); err != nil {
				t.Fatal(err)
			}
			start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
			if err != nil {
				t.Fatal(err)
			}
			if sum := fixSummary(t, ctx, svc, uc, start.TaskID); sum.Filled != 1 {
				t.Errorf("summary %+v, want the track filled", sum)
			}
			if got := fileTag(t, path, tag.RecordingDate); got != "2019-03-08" {
				t.Errorf("file date = %q, want the whole of it", got)
			}
			prov, err := svc.lib.Provenance(ctx, bare)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range prov {
				if (p.Field == "date" || p.Field == "year") && (p.Provider != reviewMatchProvider || !p.Locked) {
					t.Errorf("%s = %+v, want it MusicBrainz's, locked", p.Field, p)
				}
			}
		})
	}
}

// A performer is written with what they play, a value for each as taggers do.
func TestAWriteDriftFixKeepsAPerformersInstruments(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, path, pid := managedTrackFixture(t)
	if _, err := svc.Editor.SetItemCredits(ctx, uc, pid, "performer", []string{"Ann (guitar, lead vocals)", "Bo"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, ctx, svc, uc, start.TaskID); sum.Filled != 1 {
		t.Fatalf("summary %+v, want the track filled", sum)
	}
	if got := fileTags(t, path, tag.Performer); !slices.Equal(got, []string{"Ann (guitar)", "Ann (lead vocals)", "Bo"}) {
		t.Errorf("file performers = %v, want the instruments kept", got)
	}
}

// Two composers typed as chips are written apart, and stay two.
func TestAWriteDriftFixKeepsComposersApart(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, path, pid := managedTrackFixture(t)
	want := []string{"Ada Credit", "Bo Credit"}
	if _, err := svc.Editor.SetItemCredits(ctx, uc, pid, "composer", want, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, ctx, svc, uc, start.TaskID); sum.Filled != 1 {
		t.Fatalf("summary %+v, want the track filled", sum)
	}
	if got := fileTags(t, path, tag.Composer); !slices.Equal(got, want) {
		t.Errorf("file composers = %q, want %q", got, want)
	}
	md, err := svc.Editor.ItemMetadataFor(ctx, uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(md.Credits, func(c CreditDTO) bool { return c.Role == "composer" })
	if i < 0 || !slices.Equal(md.Credits[i].Names, want) {
		t.Errorf("credits = %+v, want both composers", md.Credits)
	}
	for _, p := range md.Provenance {
		if strings.HasSuffix(p.Field, "composer") && (p.Source != "user" || !p.Locked) {
			t.Errorf("provenance = %+v, want the person's, locked", p)
		}
	}
}
