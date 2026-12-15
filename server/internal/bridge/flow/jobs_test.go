package flow

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxflow/waxerr"
)

// A job's result lands in the mode its caller names, not the 0600 of the
// temp file it is staged in, so no caller can leave a library file only
// the server's uid can read.
func TestAJobResultLandsInTheModeItsCallerNames(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("file modes are POSIX")
	}
	dir := t.TempDir()
	b := newTestBridge(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jobs/jb-result/result/0" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, "merged audio")
	}, Source{Path: filepath.Join(dir, "book.m4b")})
	dst := filepath.Join(dir, "merged.m4b")
	if err := b.DownloadJobResult(context.Background(), "jb-result", 0, dst, 0o640); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o640 {
		t.Fatalf("result mode = %v, want the caller's 0640", st.Mode().Perm())
	}
	if raw, err := os.ReadFile(dst); err != nil || string(raw) != "merged audio" {
		t.Fatalf("result = %q (%v), want the job's bytes", raw, err)
	}
}

// Deleting a job asks the engine to stop it and drop it, by its id.
func TestDeletingAJobAsksTheEngineToDropIt(t *testing.T) {
	t.Parallel()
	var (
		mu    sync.Mutex
		asked []string
	)
	b := newTestBridge(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Method != http.MethodDelete || r.URL.Path != "/jobs/jb-merge" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}, Source{Path: t.TempDir()})
	if err := b.DeleteJob(context.Background(), "jb-merge"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := slices.Clone(asked)
	mu.Unlock()
	if len(got) != 1 || got[0] != "DELETE /jobs/jb-merge" {
		t.Fatalf("the engine was asked %v, want the job's delete", got)
	}
	if err := b.DeleteJob(context.Background(), "jb-other"); err == nil {
		t.Fatal("a delete the engine refused answered no error")
	}
}

// Every engine code is placed on one side on purpose, so a code a later
// WaxFlow adds fails here instead of silently reading as transient.
func TestPermanentJobErrClassifiesEveryCode(t *testing.T) {
	t.Parallel()
	permanent := map[waxerr.Code]bool{
		waxerr.CodeInvalidRequest: true,
		// The engine refusing this server's credentials is the server
		// misconfigured, which a fixed configuration cures for the
		// same input.
		waxerr.CodeUnauthorized:       false,
		waxerr.CodeSignatureInvalid:   false,
		waxerr.CodeSignatureExpired:   false,
		waxerr.CodeSourceChanged:      true,
		waxerr.CodeNotFound:           true,
		waxerr.CodeUnsupportedFormat:  true,
		waxerr.CodeUnsupportedSource:  true,
		waxerr.CodeMalformedInput:     true,
		waxerr.CodePayloadTooLarge:    true,
		waxerr.CodeSourceUnreadable:   false,
		waxerr.CodeOutputUnwritable:   false,
		waxerr.CodeOverloaded:         false,
		waxerr.CodeCanceled:           false,
		waxerr.CodeCatalogUnavailable: false,
		waxerr.CodeRootUnavailable:    false,
		waxerr.CodeInternal:           false,
	}
	for _, code := range waxerr.Codes() {
		want, ok := permanent[code]
		if !ok {
			t.Errorf("%s is unclassified: does the same input always reproduce it?", code)
			continue
		}
		if got := PermanentJobErr(waxerr.New(code, "x")); got != want {
			t.Errorf("PermanentJobErr(%s) = %v, want %v", code, got, want)
		}
	}
}

// A job's status carries how many seconds of its sources' audio were
// damaged or missing, over every output, and why a queued job waits to
// run again.
func TestAJobStatusSaysHowMuchAudioWasDamagedAndWhyItWaits(t *testing.T) {
	t.Parallel()
	b := newTestBridge(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/jobs/jb-split":
			fmt.Fprint(w, `{"schemaVersion":1,"id":"jb-split","type":"split","state":"done","outputs":[
				{"file":"0.m4a","rate":44100,"samples":441000,"lostSamples":44100},
				{"file":"1.m4a","rate":48000,"samples":480000,"truncatedSamples":24000},
				{"file":"silence.json"}]}`)
		case "/jobs/jb-wait":
			fmt.Fprint(w, `{"schemaVersion":1,"id":"jb-wait","type":"merge","state":"queued",
				"waiting":{"code":"root-unavailable","message":"root unavailable","until":"2026-12-15T10:00:30Z"}}`)
		default:
			http.NotFound(w, r)
		}
	}, Source{Path: t.TempDir()})
	st, err := b.JobStatus(context.Background(), "jb-split")
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "done" || st.Outputs != 3 || st.DamagedSeconds != 1.5 || st.Wait != nil {
		t.Errorf("split status = %+v, want done, three outputs and 1.5 s damaged", st)
	}
	st, err = b.JobStatus(context.Background(), "jb-wait")
	if err != nil {
		t.Fatal(err)
	}
	until := time.Date(2026, 12, 15, 10, 0, 30, 0, time.UTC)
	if st.State != "queued" || st.Wait == nil || st.Wait.Code != "root-unavailable" || !st.Wait.Until.Equal(until) {
		t.Errorf("waiting status = %+v (wait %+v), want the root-unavailable wait until %v", st, st.Wait, until)
	}
}
