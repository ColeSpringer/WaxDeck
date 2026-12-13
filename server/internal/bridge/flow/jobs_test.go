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
