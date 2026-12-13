package service

import (
	"cmp"
	"context"
	"path/filepath"
	"time"

	"github.com/colespringer/waxbin/fingerprint"
)

// defaultFpcalcTimeout bounds one fpcalc run. It reads two minutes of
// audio at most, in seconds, and one that never ends would hold whatever
// waits on it.
const defaultFpcalcTimeout = 2 * time.Minute

// fingerprintFile is a file's fingerprint in both forms from one fpcalc
// run, and the length fpcalc read in whole seconds: the compressed string
// AcoustID takes and the raw vector the catalog compares recordings by.
// It is nothing when fpcalc is absent or could not give one in
// fpcalcTimeout. expected is the file's own length: fpcalc exits non-zero
// on a damaged frame even past the span it needed, and such a read is
// kept when its fingerprint covers that span; with no length known, any
// failure is refused.
func (l *Ingest) fingerprintFile(ctx context.Context, path string, expected time.Duration) (compressed string, raw []uint32, secs int) {
	if l.fpcalcPath == "" {
		return "", nil, 0
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(l.fpcalcTimeout, defaultFpcalcTimeout))
	defer cancel()
	r, err := fingerprint.ChromaprintRawDetail(ctx, l.fpcalcPath, path, 0, expected)
	if err != nil {
		l.log.Debug("fpcalc could not fingerprint a file", "file", filepath.Base(path), "err", err)
		return "", nil, 0
	}
	if r.Partial {
		l.log.Debug("kept a fingerprint fpcalc read before an error",
			"file", filepath.Base(path), "exit", r.ExitCode, "note", r.Note)
	}
	if len(r.Sub) == 0 {
		return "", nil, r.DurationSec
	}
	comp, err := fingerprint.EncodeCompressed(r.Sub, fingerprint.ChromaprintAlgorithmDefault)
	if err != nil {
		l.log.Debug("could not encode a fingerprint", "file", filepath.Base(path), "err", err)
		return "", nil, 0
	}
	return comp, r.Sub, r.DurationSec
}
