package service

// The inbox rows that tell an administrator their work ended. The bell
// is the only surface: nothing here pops up.

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/colespringer/waxbin/jobs"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/scan"
	"github.com/colespringer/waxbin/waxerr"
)

// jobNames words a job kind, as its finished and failed titles.
var jobNames = map[string][2]string{
	"scan":        {"Scan finished", "Scan failed"},
	"enrich":      {"Enrichment finished", "Enrichment failed"},
	"analyze":     {"Analysis finished", "Analysis failed"},
	"organize":    {"Organize finished", "Organize failed"},
	"empty-trash": {"Trash emptied", "Emptying the trash failed"},
	"set-kind":    {"Kind changed", "Changing the kind failed"},
	"unfold":      {"Unfold finished", "Unfold failed"},

	"organize-undo": {"Organize undone", "Undoing the organize failed"},
	"remove-root":   {"Library removed", "Removing the library failed"},
}

func jobTitle(kind string, failed bool) string {
	names, ok := jobNames[kind]
	if !ok {
		names = [2]string{"Library job finished", "Library job failed"}
	}
	if failed {
		return names[1]
	}
	return names[0]
}

// jobSubject opens a body with what ran, since the inbox row's own title
// is the event's, not the kind's.
func jobSubject(kind string) string {
	switch kind {
	case "scan":
		return "Scan"
	case "enrich":
		return "Enrichment"
	case "analyze":
		return "Analysis"
	case "organize":
		return "Organize"
	case "organize-undo":
		return "Organize undo"
	case "empty-trash":
		return "Trash"
	case "set-kind":
		return "Kind change"
	case "remove-root":
		return "Library removal"
	case "unfold":
		return "Unfold"
	}
	return "Library job"
}

// jobSubjectOf is jobSubject naming the job's target when it has one.
func jobSubjectOf(j Job) string {
	if j.Target != nil && j.Target.Name != "" {
		return jobSubject(j.Kind) + " of " + j.Target.Name
	}
	return jobSubject(j.Kind)
}

// jobBody says what a finished job did, from its summary.
func jobBody(j Job) string {
	subject := jobSubjectOf(j)
	switch {
	case j.Scan != nil:
		r := j.Scan
		body := fmt.Sprintf("%s: %d added, %d updated, %d copies, %d missing, %d errored",
			subject, r.Created, r.Updated, r.Copies, r.Missing, r.Errored)
		if r.WalkErrors > 0 {
			body += fmt.Sprintf(", %d unreadable", r.WalkErrors)
		}
		switch {
		case r.Links == 1:
			body += ", 1 link not followed"
		case r.Links > 1:
			body += fmt.Sprintf(", %d links not followed", r.Links)
		}
		if n := keptNotFound(r); n > 0 {
			body += fmt.Sprintf(", %d kept though not found", n)
		}
		if r.RootUnreachable {
			body += "; " + unreachableFolders(r)
		}
		return body
	case j.Analyze != nil:
		r := j.Analyze
		body := fmt.Sprintf("%s: %d analyzed, %d measured, %d errored",
			subject, r.Analyzed, r.LoudnessMeasured, r.Errored+r.MeasureFailed)
		if r.FingerprintFallbacks > 0 {
			body += fmt.Sprintf(", %d fingerprints without fpcalc", r.FingerprintFallbacks)
		}
		if r.FingerprintPartialReads > 0 {
			body += fmt.Sprintf(", %d read past an error", r.FingerprintPartialReads)
		}
		return body
	case j.Enrich != nil:
		r := j.Enrich
		body := fmt.Sprintf("%s: lyrics for %d tracks, %d covers and %d other pictures fetched",
			subject, r.LyricsMatched, r.ArtFetched, r.AuxArtFetched)
		if r.Deferred > 0 {
			body += fmt.Sprintf(", %d lookups owed", r.Deferred)
		}
		return body
	case j.Organize != nil:
		r := j.Organize
		return fmt.Sprintf("%s: %d moved, %d skipped, %d errored",
			subject, r.Moved, r.Skipped, r.Errored)
	case j.SetKind != nil:
		r := j.SetKind
		body := fmt.Sprintf("%s: %d changed, %d folded into another item",
			subject, len(r.Converted)+len(r.Created), len(r.Absorbed))
		if n := len(r.WriteBackFailures); n > 0 {
			body += fmt.Sprintf(", %d not written", n)
		}
		return body
	case j.RemoveRoot != nil:
		r := j.RemoveRoot
		return fmt.Sprintf("%s: %d detached, %d archived; the files stay on disk",
			subject, r.FilesDetached, r.ItemsArchived)
	case j.Unfold != nil:
		r := j.Unfold
		body := fmt.Sprintf("%s: %d read again", subject, r.Reread)
		if r.Skipped > 0 {
			body += fmt.Sprintf(", %d not reached; rescan with Re-read unchanged files to read those it can reach and mark gone ones missing", r.Skipped)
		}
		return body
	}
	return subject + " finished"
}

// keptNotFound counts the known files a scan did not find and kept
// listed in the libraries whose folder it reached.
func keptNotFound(r *ScanTallyDTO) int {
	if len(r.Runs) == 0 {
		if r.RootUnreachable {
			return 0
		}
		return r.MissingHeld
	}
	n := 0
	for _, run := range r.Runs {
		if !run.RootUnreachable {
			n += run.MissingHeld
		}
	}
	return n
}

// unreachableFolders says which library folder a scan could not reach
// and, for a folder standing empty, that its drive may not be mounted:
// the one library's, or each named run's under a scan of several.
func unreachableFolders(r *ScanTallyDTO) string {
	if len(r.Runs) > 1 {
		var out, empty []string
		for _, run := range r.Runs {
			switch {
			case !run.RootUnreachable || run.Library == "":
			case run.RootReason == string(scan.RootEmpty):
				empty = append(empty, run.Library)
			default:
				out = append(out, run.Library)
			}
		}
		var said []string
		switch len(out) {
		case 0:
			if len(empty) == 0 {
				return "a library folder is not reachable"
			}
		case 1:
			said = append(said, "the folder of "+out[0]+" is not reachable")
		default:
			said = append(said, "the folders of "+strings.Join(out, ", ")+" are not reachable")
		}
		switch len(empty) {
		case 0:
		case 1:
			said = append(said, "the folder of "+empty[0]+" is empty (is its drive mounted?)")
		default:
			said = append(said, "the folders of "+strings.Join(empty, ", ")+" are empty (are their drives mounted?)")
		}
		return strings.Join(said, " and ")
	}
	if len(r.Runs) == 1 && r.Runs[0].RootReason == string(scan.RootEmpty) {
		return "the library folder is empty (is its drive mounted?)"
	}
	return "the library folder is not reachable"
}

// notifyJobEnd files an ended job in its starter's inbox.
func (l *Jobs) notifyJobEnd(ctx context.Context, userID string, j Job) {
	if model.JobState(j.State) == model.JobDone {
		l.Integrations.EmitNotificationFor(ctx, "job-finished", jobTitle(j.Kind, false), jobBody(j), j.PID, []string{userID})
		return
	}
	// The recorded failure names the server's paths, which only an
	// administrator reads, and may name a library its starter is not
	// granted.
	u, err := l.db.UserByID(ctx, userID)
	var uc *UserCtx
	if err == nil {
		uc, err = l.Grants.UserCtx(ctx, u)
	}
	switch {
	case err != nil:
		j.Error = l.failureWordsFor(&UserCtx{}, j.Error)
	case !uc.Admin:
		j.Error = l.failureWordsFor(uc, j.Error)
	}
	l.Integrations.EmitNotificationFor(ctx, "job-failed", jobTitle(j.Kind, true),
		jobSubjectOf(j)+": "+jobFailure(j), j.PID, []string{userID})
}

// jobFailure says why a job did not finish. A cancel through the catalog
// (the command line's) says so; a server that stopped under it is said
// plainly: the catalog records that as a crashed or canceled job.
func jobFailure(j Job) string {
	if j.ErrorReason == string(jobs.ReasonCancelRequested) {
		return "it was canceled"
	}
	if s := model.JobState(j.State); s == model.JobCrashed || s == model.JobCanceled ||
		j.ErrorCode == string(waxerr.CodeCanceled) {
		return "the server stopped before it finished"
	}
	return cmp.Or(j.Error, "no reason was recorded")
}

// notifyWorkDone files the end of work an administrator ran inside their
// own request, which leaves no job for the follower to settle.
func (l *Jobs) notifyWorkDone(ctx context.Context, uc *UserCtx, j Job) {
	l.Integrations.EmitNotificationFor(ctx, "job-finished", jobTitle(j.Kind, false), jobBody(j), "", []string{uc.ID})
}

// trashBody says what emptying the trash did.
func trashBody(t TrashEmptyDTO) string {
	body := fmt.Sprintf("Trash: %d files purged, %s reclaimed, %d errored",
		t.Purged, sizeWords(t.ReclaimedBytes), t.Errored)
	if t.SkippedReadOnly > 0 {
		body += fmt.Sprintf(", %d kept in read-only libraries", t.SkippedReadOnly)
	}
	return body
}

// sizeWords is a byte count as the app writes one, so a notice and the
// screen it opens give one figure: by 1024, to a decimal from a megabyte on.
func sizeWords(n int64) string {
	switch size := float64(n); {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.0f KB", size/(1<<10))
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", size/(1<<20))
	case n < 1<<40:
		return fmt.Sprintf("%.1f GB", size/(1<<30))
	default:
		return fmt.Sprintf("%.1f TB", size/(1<<40))
	}
}
