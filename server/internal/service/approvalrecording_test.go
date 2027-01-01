package service

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxdeck/fixtures"
)

// ownRecording is a recording id a file arrives carrying.
const ownRecording = "9d4a7f51-be60-4182-ad3e-4f5a6b7c8d9e"

// otherRecording is a recording id no file carries.
const otherRecording = "3e5b7a90-1c2d-4e3f-8a9b-0c1d2e3f4a5b"

type recordingFixture struct {
	ctx  context.Context
	svc  *Library
	uc   *UserCtx
	root string
	path string
	pid  string // the track's API pid
}

// openRecordingFixture is one scanned track in a managed library, tagged
// with extra.
func openRecordingFixture(t *testing.T, extra map[string]string) recordingFixture {
	t.Helper()
	tags := map[string]string{"TITLE": "Stray", "ARTIST": "Nomad", "ALBUM": "Wander", "TRACKNUMBER": "1"}
	maps.Copy(tags, extra)
	var root string
	var paths []string
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) {
		c.Roots[0].Managed = true
		root = c.Roots[0].Path
		var err error
		if paths, err = fixtures.Generate(root, fixtures.Spec{
			Name: "stray", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second, Tags: tags,
		}); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	pid, _ := fixtureTrackPID(t, ctx, svc, uc, "Stray")
	return recordingFixture{ctx: ctx, svc: svc, uc: uc, root: root, path: paths[0], pid: pid}
}

// withRip adds a CD rip of the same song, other audio whose file names
// recording, and answers its API pid.
func (f recordingFixture) withRip(t *testing.T, recording string) string {
	t.Helper()
	if _, err := fixtures.Generate(f.root, fixtures.Spec{
		Name: "stray-cd", Codec: fixtures.CodecFLAC, Duration: 3 * time.Second,
		Tags: map[string]string{"TITLE": "Stray (CD)", "ARTIST": "Nomad", "ALBUM": "Wander CD", "MUSICBRAINZ_TRACKID": recording},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	pid, _ := fixtureTrackPID(t, f.ctx, f.svc, f.uc, "Stray (CD)")
	return pid
}

// withTrack adds another track of the album, titled title, and answers
// its file's path and its item.
func (f recordingFixture) withTrack(t *testing.T, name, title string, number int) (string, *model.ItemView) {
	t.Helper()
	paths, err := fixtures.Generate(f.root, fixtures.Spec{
		Name: name, Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": title, "ARTIST": "Nomad", "ALBUM": "Wander", "TRACKNUMBER": strconv.Itoa(number)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	_, bare := fixtureTrackPID(t, f.ctx, f.svc, f.uc, title)
	it, err := f.svc.lib.Get(f.ctx, bare)
	if err != nil {
		t.Fatal(err)
	}
	return paths[0], it
}

func (f recordingFixture) item(t *testing.T) *model.ItemView {
	t.Helper()
	_, bare, _ := parseAPIPID(f.pid)
	it, err := f.svc.lib.Get(f.ctx, bare)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

// approve applies a release whose recording for the track is recording,
// and answers the entry and the decision's warnings.
func (f recordingFixture) approve(t *testing.T, recording string) (string, []string) {
	t.Helper()
	cand := reviewCandidateDoc{
		MBID: approvedRelease, ReleaseGroupMBID: approvedGroup,
		Title: "The Release", Artist: "The Release Artist", TrackCount: 1, SimilarityPct: 97,
		Pairings: []reviewPairingDoc{{TrackIndex: 0, Position: 1, Title: "Stray", RecordingMBID: recording}},
	}
	e := pendingMatch(t, f.ctx, f.svc, cand, f.item(t))
	_, said, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	return e.ID, said.Warnings
}

// reread forces a re-read of every file and returns the pid of the track
// titled title after it: the catalog is the one to key the file.
func (f recordingFixture) reread(t *testing.T, title string) string {
	t.Helper()
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
		t.Fatal(err)
	}
	pid, _ := fixtureTrackPID(t, f.ctx, f.svc, f.uc, title)
	return pid
}

// locked reports whether one of the track's fields is locked.
func (f recordingFixture) locked(t *testing.T, field string) bool {
	t.Helper()
	prov, err := f.svc.lib.Provenance(f.ctx, f.item(t).PID)
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(prov, func(p model.FieldProvenance) bool { return p.Field == field && p.Locked })
}

// An approval writes the track's recording id into its file with the
// rest, and the track keeps its pid when the file is read again.
func TestAnApprovedTrackKeepsItsPidThroughAForcedReRead(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, nil)
	f.approve(t, approvedTrack)
	if got := fileTag(t, f.path, tag.Album); got != "The Release" {
		t.Errorf("file album = %q, want the approved release written", got)
	}
	if got := fileTag(t, f.path, tag.MBRecordingID); got != approvedTrack {
		t.Errorf("file recording id = %q, want the approval's written", got)
	}
	if got := f.reread(t, "Stray"); got != f.pid {
		t.Fatalf("pid after a forced re-read = %s, want %s kept", got, f.pid)
	}
	if it := f.item(t); it.MBID != approvedTrack || it.Album != "The Release" {
		t.Fatalf("after the re-read: recording %q, album %q; want the approval's", it.MBID, it.Album)
	}
	items, err := f.svc.lib.Query(f.ctx, visibleTracks().Where("mbid", query.OpIs, approvedTrack).Build(), "")
	if err != nil || len(items) != 1 || apiPID(PrefixTrack, items[0].PID) != f.pid {
		t.Fatalf("tracks by the recording id = %v (%v), want the approved track", items, err)
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 0 {
		t.Fatalf("tags out of sync = %v, want none", got)
	}
}

// The organize move an approval's new album asks for keeps the pid, and
// so does reading the moved file again.
func TestAnApprovedTrackKeepsItsPidThroughAnOrganizeMove(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, nil)
	f.approve(t, approvedTrack)
	start, err := f.svc.Health.StartHealthFix(f.ctx, f.uc, rulePathMismatch, []string{f.pid})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, f.ctx, f.svc, f.uc, start.TaskID); sum.Moved == nil || *sum.Moved != 1 {
		t.Fatalf("path fix %+v, want the approved track moved", sum)
	}
	if it := f.item(t); it.PID == "" || string(it.Path) == f.path {
		t.Fatalf("item after the move = %s at %s, want it moved under its pid", it.PID, it.Path)
	}
	if got := f.reread(t, "Stray"); got != f.pid {
		t.Fatalf("pid after the move and a re-read = %s, want %s kept", got, f.pid)
	}
}

// An approval naming another recording than the file's own replaces it
// in the file, and the pid stays.
func TestAnApprovalReplacesTheFilesOwnRecordingID(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, map[string]string{"MUSICBRAINZ_TRACKID": ownRecording})
	f.approve(t, approvedTrack)
	if got := fileTag(t, f.path, tag.MBRecordingID); got != approvedTrack {
		t.Errorf("file recording id = %q, want the approval's", got)
	}
	if got := f.reread(t, "Stray"); got != f.pid {
		t.Fatalf("pid after a forced re-read = %s, want %s kept", got, f.pid)
	}
	if it := f.item(t); it.MBID != approvedTrack {
		t.Fatalf("recording id after the re-read = %q, want the approval's", it.MBID)
	}
}

// A revert takes the recording id back out of the catalog and the file,
// unlocked, and the pid stays.
func TestRevertingAnApprovalRestoresTheRecordingID(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, nil)
	id, _ := f.approve(t, approvedTrack)
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if it := f.item(t); it.MBID != "" || it.Album != "Wander" {
		t.Fatalf("after the revert: recording %q, album %q; want the file's", it.MBID, it.Album)
	}
	if f.locked(t, recordingIDField) {
		t.Fatal("recording id still locked after the revert")
	}
	if got := fileTag(t, f.path, tag.MBRecordingID); got != "" {
		t.Fatalf("file recording id = %q, want none", got)
	}
	if got := f.reread(t, "Stray"); got != f.pid {
		t.Fatalf("pid after a re-read = %s, want %s kept", got, f.pid)
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 0 {
		t.Fatalf("tags out of sync = %v, want none", got)
	}
}

// Reverting a second approval writes the first's recording id back into
// the file, so a forced re-read keeps it and the pid.
func TestRevertingASecondApprovalRestoresTheFirstsRecordingID(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, nil)
	f.approve(t, approvedTrack)
	id, _ := f.approve(t, ownRecording)
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if got := fileTag(t, f.path, tag.MBRecordingID); got != approvedTrack {
		t.Errorf("file recording id = %q, want the first approval's", got)
	}
	if got := f.reread(t, "Stray"); got != f.pid {
		t.Fatalf("pid after a forced re-read = %s, want %s kept", got, f.pid)
	}
	if it := f.item(t); it.MBID != approvedTrack {
		t.Fatalf("recording id after the revert and a re-read = %q, want the first approval's", it.MBID)
	}
}

// A revert puts the file's own recording id back in the file, unlocked.
func TestRevertingToAFilesOwnRecordingIDWritesItBack(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, map[string]string{"MUSICBRAINZ_TRACKID": ownRecording})
	id, _ := f.approve(t, approvedTrack)
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if got := fileTag(t, f.path, tag.MBRecordingID); got != ownRecording {
		t.Errorf("file recording id = %q, want its own back", got)
	}
	if it := f.item(t); it.MBID != ownRecording {
		t.Fatalf("recording id after the revert = %q, want the file's", it.MBID)
	}
	if f.locked(t, recordingIDField) {
		t.Fatal("the file's own recording id is locked after the revert, want it unlocked")
	}
}

// A hand edit of a track's recording id with write-back writes it into
// the file, single or bulk, and the pid survives the next read of it.
func TestAHandEditedRecordingIDReachesTheFile(t *testing.T) {
	t.Parallel()
	edit := map[string]string{"mbid": approvedTrack, "genre": "Dub"}
	for name, apply := range map[string]func(t *testing.T, f recordingFixture){
		"single": func(t *testing.T, f recordingFixture) {
			out, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, f.pid, edit, MetadataEditParams{WriteBack: true, Lock: true})
			if err != nil || len(out.Failures) != 0 || len(out.Warnings) != 0 {
				t.Fatalf("edit = %+v (%v), want it clean", out, err)
			}
		},
		"bulk": func(t *testing.T, f recordingFixture) {
			out, err := f.svc.Editor.BulkEditMetadata(f.ctx, f.uc, []string{f.pid}, BulkEditParams{Fields: edit, WriteBack: true})
			if err != nil || len(out.Edited) != 1 || len(out.Failures) != 0 {
				t.Fatalf("bulk edit = %+v (%v), want the track edited", out, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := openRecordingFixture(t, nil)
			apply(t, f)
			if got := fileTag(t, f.path, tag.MBRecordingID); got != approvedTrack {
				t.Errorf("file recording id = %q, want the edit written", got)
			}
			if got := fileTag(t, f.path, tag.Genre); got != "Dub" {
				t.Errorf("file genre = %q, want the edit written", got)
			}
			if got := f.reread(t, "Stray"); got != f.pid {
				t.Fatalf("pid after a forced re-read = %s, want %s kept", got, f.pid)
			}
			if it := f.item(t); it.MBID != approvedTrack {
				t.Fatalf("recording id after the re-read = %q, want the edit's", it.MBID)
			}
		})
	}
}

// The editor's vocabulary writes every MusicBrainz id but an artist's
// into the files.
func TestTheEditorWritesTheReleaseAndRecordingIDsBack(t *testing.T) {
	t.Parallel()
	for _, f := range editorFieldsForKind(model.KindTrack) {
		if f.Name == recordingIDField && !f.WriteBack {
			t.Errorf("track %s stays in the catalog, want it written back", f.Name)
		}
	}
	for _, et := range editorEntityFields {
		for _, f := range et.Fields {
			if f.Name == "mbid" && f.WriteBack != (et.EntityType != "artist") {
				t.Errorf("%s mbid writeBack = %v", et.EntityType, f.WriteBack)
			}
		}
	}
}

// A recording id an edit left in the catalog alone is listed as owed, and
// the write fix puts it in the file with the rest.
func TestAWriteFixPaysAnOwedRecordingID(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, nil)
	if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, f.pid,
		map[string]string{"mbid": approvedTrack, "genre": "Dub"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 1 || got[0] != f.pid {
		t.Fatalf("tags out of sync = %v, want the track", got)
	}
	start, err := f.svc.Health.StartHealthFix(f.ctx, f.uc, ruleWriteUnsynced, []string{f.pid})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, f.ctx, f.svc, f.uc, start.TaskID); sum.Filled != 1 {
		t.Fatalf("write fix %+v, want the track filled", sum)
	}
	if got := fileTag(t, f.path, tag.MBRecordingID); got != approvedTrack {
		t.Errorf("file recording id = %q, want the owed id written", got)
	}
	if got := fileTag(t, f.path, tag.Genre); got != "Dub" {
		t.Errorf("file genre = %q, want the owed genre written", got)
	}
	if got := f.reread(t, "Stray"); got != f.pid {
		t.Fatalf("pid after a forced re-read = %s, want %s kept", got, f.pid)
	}
}

// keptApart checks that the download and the rip are still two tracks
// after a forced re-read, each under its pid, the download's recording
// id held in the catalog alone and owed to no write fix.
func (f recordingFixture) keptApart(t *testing.T, rip string) {
	t.Helper()
	if got := fileTag(t, f.path, tag.MBRecordingID); got != "" {
		t.Errorf("download's file recording id = %q, want it kept out", got)
	}
	if got := f.reread(t, "Stray"); got != f.pid {
		t.Fatalf("download's pid after a forced re-read = %s, want %s kept", got, f.pid)
	}
	if got, _ := fixtureTrackPID(t, f.ctx, f.svc, f.uc, "Stray (CD)"); got != rip {
		t.Fatalf("rip's pid after a forced re-read = %s, want %s kept", got, rip)
	}
	if it := f.item(t); it.MBID != approvedTrack {
		t.Fatalf("download's recording id after the re-read = %q, want the one set", it.MBID)
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 0 {
		t.Fatalf("tags out of sync = %v, want none for an id another track holds", got)
	}
}

// A download of a song the library holds as a CD rip, approved to the
// rip's recording, keeps that id out of its file: written there, the next
// read would fold the download into the rip. The decision says so.
func TestAnApprovalKeepsARecordingIDAnotherTrackHoldsOutOfTheFile(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, nil)
	rip := f.withRip(t, approvedTrack)
	_, warnings := f.approve(t, approvedTrack)
	if !hasWarning(warnings, "stray.flac: "+heldRecordingWords) {
		t.Errorf("warnings = %v, want the download's kept recording id named", warnings)
	}
	if got := fileTag(t, f.path, tag.Album); got != "The Release" {
		t.Errorf("download's file album = %q, want the rest written", got)
	}
	f.keptApart(t, rip)
}

// A hand edit naming the rip's recording on the download keeps it out of
// the file too, single or bulk, and says so where each reports a file
// the edit missed.
func TestAnEditKeepsARecordingIDAnotherTrackHoldsOutOfTheFile(t *testing.T) {
	t.Parallel()
	edit := map[string]string{"mbid": approvedTrack, "genre": "Dub"}
	for name, apply := range map[string]func(t *testing.T, f recordingFixture){
		"single": func(t *testing.T, f recordingFixture) {
			out, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, f.pid, edit, MetadataEditParams{WriteBack: true, Lock: true})
			if err != nil || !hasWarning(out.Warnings, heldRecordingWords) || len(out.Failures) != 0 {
				t.Fatalf("edit = %+v (%v), want the kept recording id named", out, err)
			}
		},
		// Kept out of the file, the id is locked whatever the switch
		// says, or the next read of the file would clear it.
		"single, unlocked": func(t *testing.T, f recordingFixture) {
			out, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, f.pid, edit, MetadataEditParams{WriteBack: true})
			if err != nil || !hasWarning(out.Warnings, heldRecordingWords) || len(out.Failures) != 0 {
				t.Fatalf("edit = %+v (%v), want the kept recording id named", out, err)
			}
			if !f.locked(t, recordingIDField) {
				t.Error("kept recording id unlocked, want it locked")
			}
		},
		"bulk": func(t *testing.T, f recordingFixture) {
			out, err := f.svc.Editor.BulkEditMetadata(f.ctx, f.uc, []string{f.pid}, BulkEditParams{Fields: edit, WriteBack: true})
			if err != nil || len(out.Edited) != 1 || len(out.Failures) != 1 ||
				out.Failures[0].Key != recordingIDField || out.Failures[0].Path != f.path {
				t.Fatalf("bulk edit = %+v (%v), want the track edited and its kept recording id named", out, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := openRecordingFixture(t, nil)
			rip := f.withRip(t, approvedTrack)
			apply(t, f)
			if got := fileTag(t, f.path, tag.Genre); got != "Dub" {
				t.Errorf("download's file genre = %q, want the rest written", got)
			}
			f.keptApart(t, rip)
		})
	}
}

// A track the library holds twice under one recording (an album and a
// compilation), retitled with that id in one save, drops its file's title
// sort tag as any retitle does, single or bulk; the id stays out of the
// file, locked in the catalog.
func TestARetitleSavedWithAHeldRecordingIDDropsTheFilesTitleSort(t *testing.T) {
	t.Parallel()
	edit := map[string]string{"mbid": approvedTrack, "title": "Drifter"}
	for name, apply := range map[string]func(t *testing.T, f recordingFixture){
		"single": func(t *testing.T, f recordingFixture) {
			out, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, f.pid, edit, MetadataEditParams{WriteBack: true})
			if err != nil || !hasWarning(out.Warnings, heldRecordingWords) || len(out.Failures) != 0 {
				t.Fatalf("edit = %+v (%v), want the kept recording id named", out, err)
			}
		},
		"bulk": func(t *testing.T, f recordingFixture) {
			out, err := f.svc.Editor.BulkEditMetadata(f.ctx, f.uc, []string{f.pid}, BulkEditParams{Fields: edit, WriteBack: true})
			if err != nil || len(out.Edited) != 1 || len(out.Failures) != 1 || out.Failures[0].Key != recordingIDField {
				t.Fatalf("bulk edit = %+v (%v), want the track edited and its kept recording id named", out, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := openRecordingFixture(t, map[string]string{"TITLESORT": "Stray, The"})
			f.withRip(t, approvedTrack)
			if fileTag(t, f.path, tag.TitleSort) == "" {
				t.Fatal("the file carries no title sort")
			}
			apply(t, f)
			if got := fileTag(t, f.path, tag.Title); got != "Drifter" {
				t.Errorf("file title = %q, want the new one", got)
			}
			if got := fileTag(t, f.path, tag.TitleSort); got != "" {
				t.Errorf("file title sort = %q, want the old title's dropped", got)
			}
			if got := fileTag(t, f.path, tag.MBRecordingID); got != "" {
				t.Errorf("file recording id = %q, want it kept out", got)
			}
			if it := f.item(t); it.MBID != approvedTrack || !f.locked(t, recordingIDField) {
				t.Errorf("catalog recording id = %q (locked %v), want the held id locked", it.MBID, f.locked(t, recordingIDField))
			}
		})
	}
}

// A locked recording id refuses an edit that would keep it out of the
// file as it refuses any other: nothing reaches the catalog or the file.
// Skipping locked items, a bulk edit skips the track whole.
func TestALockedHeldRecordingIDRefusesTheWholeEdit(t *testing.T) {
	t.Parallel()
	edit := map[string]string{"mbid": approvedTrack, "genre": "Dub"}
	for name, apply := range map[string]func(t *testing.T, f recordingFixture){
		"single": func(t *testing.T, f recordingFixture) {
			if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, f.pid, edit, MetadataEditParams{WriteBack: true, Lock: true}); KindOf(err) != KindLocked {
				t.Fatalf("edit err = %v, want the lock's refusal", err)
			}
		},
		"bulk": func(t *testing.T, f recordingFixture) {
			if _, err := f.svc.Editor.BulkEditMetadata(f.ctx, f.uc, []string{f.pid}, BulkEditParams{Fields: edit, WriteBack: true}); KindOf(err) != KindLocked {
				t.Fatalf("bulk edit err = %v, want the lock's refusal", err)
			}
		},
		"bulk, skipping locked": func(t *testing.T, f recordingFixture) {
			out, err := f.svc.Editor.BulkEditMetadata(f.ctx, f.uc, []string{f.pid}, BulkEditParams{Fields: edit, WriteBack: true, SkipLocked: true})
			if err != nil || len(out.Edited) != 0 || !slices.Equal(out.Skipped, []string{f.pid}) || len(out.Failures) != 0 {
				t.Fatalf("bulk edit = %+v (%v), want the track skipped", out, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := openRecordingFixture(t, nil)
			f.withRip(t, approvedTrack)
			if err := f.svc.lib.Lock(f.ctx, f.item(t).PID, waxbin.LockOptions{}, recordingIDField); err != nil {
				t.Fatal(err)
			}
			apply(t, f)
			if it := f.item(t); it.MBID != "" || it.Genre != "" {
				t.Errorf("catalog recording id %q, genre %q after a refused edit, want neither", it.MBID, it.Genre)
			}
			if got := fileTag(t, f.path, tag.Genre); got != "" {
				t.Errorf("file genre = %q after a refused edit, want none", got)
			}
		})
	}
}

// A release whose tracklist names one recording twice writes the id into
// the first of the two files alone: written into both, the next read
// would fold one track into the other.
func TestAnApprovalWritesARecordingTheReleaseRepeatsIntoOneFile(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, nil)
	againPath, again := f.withTrack(t, "stray-again", "Stray Again", 2)
	cand := reviewCandidateDoc{
		MBID: approvedRelease, ReleaseGroupMBID: approvedGroup,
		Title: "The Release", Artist: "The Release Artist", TrackCount: 2, SimilarityPct: 97,
		Pairings: []reviewPairingDoc{
			{TrackIndex: 0, Position: 1, Title: "Stray", RecordingMBID: approvedTrack},
			{TrackIndex: 1, Position: 2, Title: "Stray Again", RecordingMBID: approvedTrack},
		},
	}
	e := pendingMatch(t, f.ctx, f.svc, cand, f.item(t), again)
	_, said, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	written := 0
	for _, p := range []string{f.path, againPath} {
		if fileTag(t, p, tag.MBRecordingID) == approvedTrack {
			written++
		}
	}
	if written != 1 {
		t.Errorf("files carrying the recording id = %d, want one", written)
	}
	held := 0
	for _, w := range said.Warnings {
		if strings.Contains(w, heldRecordingWords) {
			held++
		}
	}
	if held != 1 {
		t.Errorf("warnings = %v, want the other track's kept recording id named once", said.Warnings)
	}
	if got := f.reread(t, "Stray"); got != f.pid {
		t.Fatalf("pid after a forced re-read = %s, want %s kept", got, f.pid)
	}
	if got, _ := fixtureTrackPID(t, f.ctx, f.svc, f.uc, "Stray Again"); got != apiPID(PrefixTrack, again.PID) {
		t.Fatalf("second track's pid after a forced re-read = %s, want %s kept", got, apiPID(PrefixTrack, again.PID))
	}
	items, err := f.svc.lib.Query(f.ctx, visibleTracks().Where("mbid", query.OpIs, approvedTrack).Build(), "")
	if err != nil || len(items) != 2 {
		t.Fatalf("tracks by the recording id = %v (%v), want both", items, err)
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 0 {
		t.Fatalf("tags out of sync = %v, want none", got)
	}
}

// A library whose files took no writes owes each matched track its
// recording id. The sweep reads which tracks hold the ids a page owes in
// one query, and not at all for a track that owes another key besides,
// which is out of sync whatever the answer.
func TestASweepReadsWhoHoldsAPagesOwedRecordingIDsAtOnce(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, nil)
	f.withTrack(t, "second", "Second", 2)
	f.withTrack(t, "third", "Third", 3)
	for title, edit := range map[string]map[string]string{
		"Stray":  {"mbid": approvedTrack},
		"Second": {"mbid": otherRecording},
		"Third":  {"mbid": ownRecording, "genre": "Dub"},
	} {
		pid, _ := fixtureTrackPID(t, f.ctx, f.svc, f.uc, title)
		if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, pid, edit, MetadataEditParams{Lock: true}); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	var reads [][]string
	f.svc.Health.heldReadHook = func(ids []string) {
		mu.Lock()
		defer mu.Unlock()
		reads = append(reads, slices.Sorted(slices.Values(ids)))
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 3 {
		t.Fatalf("tags out of sync = %v, want the three tracks", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := slices.Sorted(slices.Values([]string{approvedTrack, otherRecording})); len(reads) != 1 || !slices.Equal(reads[0], want) {
		t.Fatalf("reads of who holds the owed ids = %v, want one of %v", reads, want)
	}
}

// An album's and a release group's ids set in the catalog alone are owed
// to the member files, and the write fix puts them there.
func TestAWriteFixPaysOwedReleaseIDs(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, nil)
	if _, err := f.svc.Editor.EditEntity(f.ctx, "album", apiPID(PrefixAlbum, f.item(t).AlbumPID),
		map[string]string{"mbid": approvedRelease}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	group := f.item(t).ReleaseGroupPID
	if group == "" {
		t.Fatal("the track has no release group")
	}
	if _, err := f.svc.Editor.EditEntity(f.ctx, "release-group", apiPID(PrefixReleaseGroup, group),
		map[string]string{"mbid": approvedGroup}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 1 || got[0] != f.pid {
		t.Fatalf("tags out of sync = %v, want the track", got)
	}
	start, err := f.svc.Health.StartHealthFix(f.ctx, f.uc, ruleWriteUnsynced, []string{f.pid})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, f.ctx, f.svc, f.uc, start.TaskID); sum.Filled != 1 {
		t.Fatalf("write fix %+v, want the track filled", sum)
	}
	if got := fileTag(t, f.path, tag.MBReleaseID); got != approvedRelease {
		t.Errorf("file release id = %q, want the owed id written", got)
	}
	if got := fileTag(t, f.path, tag.MBReleaseGroupID); got != approvedGroup {
		t.Errorf("file release group id = %q, want the owed id written", got)
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 0 {
		t.Fatalf("tags out of sync after the fix = %v, want none", got)
	}
}

// releaseTags are the two release ids a pinned fixture's files carry.
var releaseTags = map[string]string{"MUSICBRAINZ_ALBUMID": approvedRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}

// withPinnedTrack adds another track of the album whose file carries both
// release ids, and answers its file's path and its item.
func (f recordingFixture) withPinnedTrack(t *testing.T, name, title string, number int) (string, *model.ItemView) {
	t.Helper()
	tags := map[string]string{"TITLE": title, "ARTIST": "Nomad", "ALBUM": "Wander", "TRACKNUMBER": strconv.Itoa(number)}
	maps.Copy(tags, releaseTags)
	paths, err := fixtures.Generate(f.root, fixtures.Spec{Name: name, Codec: fixtures.CodecFLAC, Duration: 2 * time.Second, Tags: tags})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	_, bare := fixtureTrackPID(t, f.ctx, f.svc, f.uc, title)
	it, err := f.svc.lib.Get(f.ctx, bare)
	if err != nil {
		t.Fatal(err)
	}
	return paths[0], it
}

// writeFix runs the write fix over the fixture's track and answers its
// summary.
func (f recordingFixture) writeFix(t *testing.T) healthFixSummary {
	t.Helper()
	start, err := f.svc.Health.StartHealthFix(f.ctx, f.uc, ruleWriteUnsynced, []string{f.pid})
	if err != nil {
		t.Fatal(err)
	}
	return fixSummary(t, f.ctx, f.svc, f.uc, start.TaskID)
}

// An album's or a release group's id cleared in the catalog alone, the
// album form's default, is listed out of sync, and the write fix strips
// that id from the file and keeps the other. A cover fetched for the
// cleared entity after the clear stands.
func TestACatalogOnlyReleaseIDClearIsStrippedByTheWriteFix(t *testing.T) {
	t.Parallel()
	for et, c := range map[string]struct {
		entity     func(it *model.ItemView) string
		art        func(it *model.ItemView) model.EntityRef
		gone, kept tag.Key
		keptID     string
	}{
		"album": {func(it *model.ItemView) string { return apiPID(PrefixAlbum, it.AlbumPID) },
			func(it *model.ItemView) model.EntityRef {
				return model.EntityRef{Type: model.ArtAlbum, PID: it.AlbumPID}
			},
			tag.MBReleaseID, tag.MBReleaseGroupID, approvedGroup},
		"release-group": {func(it *model.ItemView) string { return apiPID(PrefixReleaseGroup, it.ReleaseGroupPID) },
			func(it *model.ItemView) model.EntityRef {
				return model.EntityRef{Type: model.ArtReleaseGroup, PID: it.ReleaseGroupPID}
			},
			tag.MBReleaseGroupID, tag.MBReleaseID, approvedRelease},
	} {
		t.Run(et, func(t *testing.T) {
			t.Parallel()
			f := openRecordingFixture(t, releaseTags)
			out, err := f.svc.Editor.EditEntity(f.ctx, et, c.entity(f.item(t)), map[string]string{"mbid": ""}, MetadataEditParams{Lock: true})
			if err != nil {
				t.Fatal(err)
			}
			if out.StripsOwed != 1 {
				t.Fatalf("strips owed = %d, want the track's file", out.StripsOwed)
			}
			ref := c.art(f.item(t))
			if err := f.svc.lib.SetEntityArt(f.ctx, ref.Type, ref.PID, model.ArtRoleBack, coverPNG(t, 90), waxbin.ArtEditOptions{
				Source: model.SourceEnrichment, Provider: "fixturecovers", SourceURL: "https://covers.test/back",
			}); err != nil {
				t.Fatal(err)
			}
			before := f.fetchedArt(t, ref)
			if len(before) == 0 {
				t.Fatalf("%s holds no fetched art", ref.Type)
			}
			if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 1 || got[0] != f.pid {
				t.Fatalf("tags out of sync = %v, want the track", got)
			}
			if sum := f.writeFix(t); sum.Filled != 1 {
				t.Fatalf("write fix %+v, want the track filled", sum)
			}
			if got := fileTag(t, f.path, c.gone); got != "" {
				t.Errorf("file %s = %q, want the cleared id stripped", c.gone, got)
			}
			if got := fileTag(t, f.path, c.kept); got != c.keptID {
				t.Errorf("file %s = %q, want %q kept", c.kept, got, c.keptID)
			}
			if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 0 {
				t.Fatalf("tags out of sync after the fix = %v, want none", got)
			}
			if got := f.fetchedArt(t, ref); !maps.Equal(got, before) {
				t.Errorf("%s art after the fix = %+v, want %+v", ref.Type, got, before)
			}
		})
	}
}

// A release id clear written back while the library was read-only leaves
// the id in the files. It is listed, the fix holds it back while the
// library stays read-only, and strips it once the library takes writes.
func TestAReleaseIDClearAReadOnlyLibraryRefusedIsStrippedOnceItTakesWrites(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, releaseTags)
	setLibrariesReadOnly(t, f.ctx, f.svc, f.uc, true)
	out, err := f.svc.Editor.EditEntity(f.ctx, "album", apiPID(PrefixAlbum, f.item(t).AlbumPID), map[string]string{"mbid": ""},
		MetadataEditParams{WriteBack: true, Lock: true})
	if err != nil || len(out.Failures) == 0 {
		t.Fatalf("album clear = %+v (%v), want its write refused", out.Failures, err)
	}
	if out.StripsOwed != 1 {
		t.Fatalf("strips owed = %d, want the refused file", out.StripsOwed)
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 1 || got[0] != f.pid {
		t.Fatalf("tags out of sync = %v, want the track", got)
	}
	if sum := f.writeFix(t); sum.Filled != 0 || sum.Skipped[readOnlyReason] != 1 {
		t.Fatalf("write fix %+v, want the track held back as read-only", sum)
	}
	if got := fileTag(t, f.path, tag.MBReleaseID); got != approvedRelease {
		t.Fatalf("file release id = %q, want it kept while read-only", got)
	}
	setLibrariesReadOnly(t, f.ctx, f.svc, f.uc, false)
	if sum := f.writeFix(t); sum.Filled != 1 {
		t.Fatalf("write fix %+v, want the track filled", sum)
	}
	if got := fileTag(t, f.path, tag.MBReleaseID); got != "" {
		t.Errorf("file release id = %q, want it stripped", got)
	}
}

// A track detached in the catalog alone, the detach dialog's write switch
// off, still names both release ids. It is listed, and the fix strips both
// through the album and release group it sits on now, leaving it there.
func TestACatalogOnlyDetachIsStrippedByTheWriteFix(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, releaseTags)
	otherPath, other := f.withPinnedTrack(t, "second", "Second", 2)
	if other.AlbumPID != f.item(t).AlbumPID {
		t.Fatal("the two tracks do not share the pinned album")
	}
	out, err := f.svc.Editor.DetachItem(f.ctx, f.uc, f.pid, false)
	if err != nil {
		t.Fatal(err)
	}
	if out.OldAlbumPID == "" || out.NewAlbumPID == "" || out.NewAlbumPID == out.OldAlbumPID {
		t.Fatalf("detach = %+v, want the track moved to an album of its own", out)
	}
	landed := f.item(t).AlbumPID
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 1 || got[0] != f.pid {
		t.Fatalf("tags out of sync = %v, want the detached track", got)
	}
	if sum := f.writeFix(t); sum.Filled != 1 {
		t.Fatalf("write fix %+v, want the track filled", sum)
	}
	for _, k := range []tag.Key{tag.MBReleaseID, tag.MBReleaseGroupID} {
		if got := fileTag(t, f.path, k); got != "" {
			t.Errorf("file %s = %q, want it stripped", k, got)
		}
	}
	if got := f.item(t).AlbumPID; got != landed {
		t.Errorf("album after the fix = %s, want %s kept", got, landed)
	}
	if fileTag(t, otherPath, tag.MBReleaseID) != approvedRelease {
		t.Error("the member left behind lost its release id")
	}
	if got := writeUnsyncedIssues(t, f.ctx, f.svc, f.uc); len(got) != 0 {
		t.Fatalf("tags out of sync after the fix = %v, want none", got)
	}
}

// An album's id cleared in the catalog alone reports every member file
// that still names it, and the same clear made again with write-back
// strips them and reports none.
func TestAnAlbumClearReportsTheStripsItOwes(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, releaseTags)
	otherPath, _ := f.withPinnedTrack(t, "second", "Second", 2)
	album := apiPID(PrefixAlbum, f.item(t).AlbumPID)
	out, err := f.svc.Editor.EditEntity(f.ctx, "album", album, map[string]string{"mbid": ""}, MetadataEditParams{Lock: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.StripsOwed != 2 {
		t.Fatalf("strips owed = %d, want both member files", out.StripsOwed)
	}
	if out.MergedInto != "" {
		t.Fatalf("the clear merged into %s, want the album kept", out.MergedInto)
	}
	out, err = f.svc.Editor.EditEntity(f.ctx, "album", album, map[string]string{"mbid": ""},
		MetadataEditParams{WriteBack: true, Lock: true, Force: true})
	if err != nil || len(out.Failures) != 0 {
		t.Fatalf("repeated clear = %+v (%v), want it written", out.Failures, err)
	}
	if out.StripsOwed != 0 {
		t.Fatalf("strips owed after the repeat = %d, want none", out.StripsOwed)
	}
	for _, p := range []string{f.path, otherPath} {
		if got := fileTag(t, p, tag.MBReleaseID); got != "" {
			t.Errorf("file release id = %q, want it stripped", got)
		}
	}
}

// fetchedArt is an entity's own art rows, by role: the picture and its
// label.
func (f recordingFixture) fetchedArt(t *testing.T, ref model.EntityRef) map[model.ArtRole]model.ArtRoleInfo {
	t.Helper()
	roles, err := f.svc.lib.ArtRoles(f.ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	out := map[model.ArtRole]model.ArtRoleInfo{}
	for _, r := range roles {
		r.UpdatedAt = 0
		out[r.Role] = r
	}
	return out
}

// Paying an owed release id keeps the covers enrichment fetched for the
// album and its release group: the same pictures, under the same labels.
func TestAWriteFixPayingReleaseIDsKeepsTheFetchedCovers(t *testing.T) {
	t.Parallel()
	f := openRecordingFixture(t, nil)
	album := f.item(t).AlbumPID
	if _, err := f.svc.Editor.EditEntity(f.ctx, "album", apiPID(PrefixAlbum, album),
		map[string]string{"mbid": approvedRelease}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	group := f.item(t).ReleaseGroupPID
	if _, err := f.svc.Editor.EditEntity(f.ctx, "release-group", apiPID(PrefixReleaseGroup, group),
		map[string]string{"mbid": approvedGroup}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	// The album's front goes into the files too, so it is not owed: a
	// fetched cover the enrichment pass fills owes the files nothing.
	refs := []model.EntityRef{{Type: model.ArtAlbum, PID: album}, {Type: model.ArtReleaseGroup, PID: group}}
	for i, ref := range refs {
		for role, shade := range map[model.ArtRole]uint8{model.ArtRoleFront: 40, model.ArtRoleBack: 120} {
			if err := f.svc.lib.SetEntityArt(f.ctx, ref.Type, ref.PID, role, coverPNG(t, shade+uint8(i)), waxbin.ArtEditOptions{
				Source: model.SourceEnrichment, Provider: "fixturecovers", SourceURL: "https://covers.test/" + string(role),
				WriteBack: ref.Type == model.ArtAlbum && role == model.ArtRoleFront,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	before := map[model.EntityRef]map[model.ArtRole]model.ArtRoleInfo{}
	for _, ref := range refs {
		before[ref] = f.fetchedArt(t, ref)
	}
	start, err := f.svc.Health.StartHealthFix(f.ctx, f.uc, ruleWriteUnsynced, []string{f.pid})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, f.ctx, f.svc, f.uc, start.TaskID); sum.Filled != 1 {
		t.Fatalf("write fix %+v, want the track filled", sum)
	}
	if fileTag(t, f.path, tag.MBReleaseID) != approvedRelease || fileTag(t, f.path, tag.MBReleaseGroupID) != approvedGroup {
		t.Fatal("the owed ids are not in the file")
	}
	for _, ref := range refs {
		if got := f.fetchedArt(t, ref); !maps.Equal(got, before[ref]) {
			t.Errorf("%s art after the fix = %+v, want %+v", ref.Type, got, before[ref])
		}
	}
}

// An album of more tracks than one membership test of the catalog takes, each
// with a recording id, is approved and undone. All but its first file are in
// a read-only library, for the time writing them takes.
func TestAnAlbumPastTheCatalogsSetCapIsApprovedAndUndone(t *testing.T) {
	t.Parallel()
	const n = catalogSetCap + 120
	recording := func(kind, i int) string { return fmt.Sprintf("%08x-1111-4111-8111-%012x", kind, i) }
	var f tracksFixture
	var titles []string
	f.ctx, f.svc, f.uc = openEnrichFixture(t, func(c *Config) {
		c.ReleaseCovers = &fakeReleaseCovers{}
		dir := c.Roots[0].Path
		f.other = t.TempDir()
		c.Roots = append(c.Roots, Root{Name: "other", Path: f.other})
		for i := range n {
			titles = append(titles, fmt.Sprintf("Cut %03d", i))
			paths, err := fixtures.Generate(dir, fixtures.Spec{
				Name: fmt.Sprintf("cut%03d", i), Codec: fixtures.CodecFLAC, Duration: 20 * time.Millisecond, SampleRate: 8000, Channels: 1,
				Tags: map[string]string{"TITLE": titles[i], "ARTIST": "Test Ensemble", "ALBUM": "Before", "MUSICBRAINZ_TRACKID": recording(1, i)},
			})
			if err != nil {
				t.Fatal(err)
			}
			f.paths, dir = append(f.paths, paths[0]), f.other
		}
	})
	if err := f.svc.Settings.LibraryReadOnlySet(f.ctx, f.uc, libraryAt(t, f.ctx, f.svc, f.other).PID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	items, err := f.svc.lib.Query(f.ctx, visibleItems().Build(), "")
	if err != nil || len(items) != n {
		t.Fatalf("%d tracks (%v), want %d", len(items), err, n)
	}
	slices.SortFunc(items, func(a, b *model.ItemView) int { return cmp.Compare(a.Title, b.Title) })
	c := candidateOver(approvedRelease, approvedGroup, titles...)
	var order []int
	for i := range items {
		c.Pairings[i].RecordingMBID = recording(2, i)
		order = append(order, i)
	}
	f.items = items
	holds := func(when, album string, kind int) {
		t.Helper()
		if it := f.item(t, n-1); it.Album != album || it.MBID != recording(kind, n-1) {
			t.Fatalf("%s: the last track is on %q with recording %q, want %q and %q", when, it.Album, it.MBID, album, recording(kind, n-1))
		}
		if got := fileTag(t, f.paths[0], tag.MBRecordingID); got != recording(kind, 0) {
			t.Fatalf("%s: the first file has recording %q, want %q", when, got, recording(kind, 0))
		}
	}
	id, _ := f.approve(t, c, order...)
	holds("approved", c.Title, 2)
	f.revert(t, id)
	holds("undone", "Before", 1)
}
