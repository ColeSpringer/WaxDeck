// Package testfpcalc writes stand-ins for the fpcalc binary, for tests
// of the paths that fingerprint files.
package testfpcalc

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// DecodeNote is what fpcalc prints for a damaged frame.
const DecodeNote = "ERROR: Error decoding audio frame (End of file)"

// Write returns the path of an executable that ignores its arguments,
// prints stdout and stderr, and exits with code. It is a shell script, so
// the test is skipped on Windows. The executable is written by a child
// process, so a concurrent fork in the test process cannot inherit its
// write descriptor and make exec fail with ETXTBSY.
func Write(t testing.TB, stdout, stderr string, code int) string {
	t.Helper()
	bin, _ := write(t, stdout, stderr, code)
	return bin
}

// WriteLogging is Write for a stand-in that also appends each run's
// arguments, a line per run, to the file it returns second.
func WriteLogging(t testing.TB, stdout, stderr string, code int) (bin, calls string) {
	t.Helper()
	return write(t, stdout, stderr, code)
}

// WriteHanging returns a stand-in that never finishes on its own. It
// becomes the sleep, so killing it ends the run at once.
func WriteHanging(t testing.TB) string {
	t.Helper()
	bin, _ := writeScript(t, "", "", 0, func(_, _ string) string { return "exec sleep 60\n" })
	return bin
}

// WriteSlow is Write for a stand-in that takes delay before it prints,
// as fpcalc does on a long file or slow hardware.
func WriteSlow(t testing.TB, stdout string, delay time.Duration) string {
	t.Helper()
	bin, _ := writeScript(t, stdout, "", 0, func(_, _ string) string {
		return fmt.Sprintf("sleep %.3f\n", delay.Seconds())
	})
	return bin
}

// WriteFor returns a stand-in that prints stdout for a file whose path
// holds match, and fails as fpcalc does on a file it cannot open for any
// other.
func WriteFor(t testing.TB, match, stdout string) string {
	t.Helper()
	bin, _ := writeScript(t, stdout, "", 0, func(_, _ string) string {
		return fmt.Sprintf("case \"$*\" in *'%s'*) ;; *) echo 'ERROR: Could not open the input file' >&2; exit 2 ;; esac\n", match)
	})
	return bin
}

func write(t testing.TB, stdout, stderr string, code int) (string, string) {
	t.Helper()
	return writeScript(t, stdout, stderr, code, nil)
}

// writeScript writes the stand-in, with body's lines, given the
// script's own folder and calls file, run before it prints.
func writeScript(t testing.TB, stdout, stderr string, code int, body func(dir, calls string) string) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fpcalc stand-in is a shell script")
	}
	dir := t.TempDir()
	for name, body := range map[string]string{"out": stdout, "err": stderr} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "fpcalc")
	calls := filepath.Join(dir, "calls")
	extra := ""
	if body != nil {
		extra = body(dir, calls)
	}
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> '%s'\n%scat '%s/out'\ncat '%s/err' >&2\nexit %d\n", calls, extra, dir, dir, code)
	cmd := exec.Command("/bin/sh", "-c", `cat > "$1" && chmod 755 "$1"`, "testfpcalc", bin)
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("write fpcalc stand-in: %v: %s", err, out)
	}
	return bin, calls
}

// Raw is fpcalc -json -raw output holding n fingerprint values, for a
// file of the given seconds: 948 values cover the 120 seconds fpcalc reads
// by default, 300 about 40.
func Raw(seconds float64, n int) string {
	vals := make([]string, n)
	for i := range vals {
		vals[i] = strconv.FormatUint(uint64(uint32(i)*2654435761&0x7fffffff|1), 10)
	}
	return fmt.Sprintf(`{"duration": %.2f, "fingerprint": [%s]}`, seconds, strings.Join(vals, ","))
}
