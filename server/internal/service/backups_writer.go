package service

import (
	"archive/zip"
	"cmp"
	"compress/flate"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sync/atomic"
	"time"
)

// The writing of archives, and the waits it puts up with: a disk may be
// slow, and one on a share may stop answering for good.

const (
	// backupStall is how long a disk may stand still, not one stretch read
	// or written, before a run goes on without it. One bad spot on a disk
	// takes minutes to be given up.
	backupStall = 10 * time.Minute
	// backupGrace is how long a canceled run waits for the stretch in hand.
	backupGrace = 5 * time.Second
	// archiveSyncEvery is how much of an archive the system may hold back
	// unwritten, which on a slow disk would stand still at the end for
	// longer than backupStall.
	archiveSyncEvery = 256 << 20
)

// errStalled is a disk that stood still for too long.
var errStalled = errors.New("the disk stopped answering")

// apart runs do on a worker and waits while do says, by beat, that it gets
// on. A disk that stands still, or a cancel that does not get through to
// one, leaves the worker behind: it ends by itself once the disk lets go,
// with its ctx ended, and must touch nothing the caller goes on to use.
func (b *Backups) apart(ctx context.Context, do func(ctx context.Context, beat func()) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	began := time.Now()
	var last atomic.Int64
	done := make(chan error, 1)
	if !b.workers.GoOnce(b.procCtx, "backup-files", func(context.Context) error {
		err := errors.New("the copy broke off")
		defer func() { done <- err }()
		err = do(ctx, func() { last.Store(int64(time.Since(began))) })
		return nil
	}) {
		return errors.New("the server is stopping")
	}
	stall := cmp.Or(b.stall, backupStall)
	look := time.NewTicker(stall / 10)
	defer look.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-look.C:
			if time.Since(began)-time.Duration(last.Load()) > stall {
				return errStalled
			}
		case <-ctx.Done():
			grace := time.NewTimer(min(stall, backupGrace))
			defer grace.Stop()
			select {
			case err := <-done:
				return err
			case <-grace.C:
				return ctx.Err()
			}
		}
	}
}

// writeArchive writes a zip beside its name with fill, reads it back and
// renames it in, answering its size. A failure leaves nothing, and once ctx
// has ended nothing lands.
func (b *Backups) writeArchive(ctx context.Context, name, compression string, fill func(*archiveWriter) error) (int64, error) {
	f, err := os.CreateTemp(b.dir, backupTempPrefix+name+backupTempMark+"-*")
	if err != nil {
		return 0, err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	defer f.Close()
	zw := newArchiveWriter(&syncedWriter{f: f, left: archiveSyncEvery}, compression)
	if err := fill(zw); err != nil {
		return 0, err
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	if err := f.Sync(); err != nil {
		return 0, err
	}
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	// Verify before landing: the archive must read back as a valid
	// backup, or the row must fail instead of pointing at garbage.
	if _, err := readArchiveManifest(tmp); err != nil {
		return 0, fmt.Errorf("verifying archive: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := os.Rename(tmp, b.archivePath(name)); err != nil {
		return 0, err
	}
	backupFsyncDir(b.dir)
	return st.Size(), nil
}

// syncedWriter has the system write out what it holds back of a file every
// archiveSyncEvery bytes.
type syncedWriter struct {
	f    *os.File
	left int64
}

func (w *syncedWriter) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	if w.left -= int64(n); err == nil && w.left <= 0 {
		w.left, err = archiveSyncEvery, w.f.Sync()
	}
	return n, err
}

// archiveWriter writes an archive's entries with one preset.
type archiveWriter struct {
	*zip.Writer
	method uint16
	buf    []byte
}

func newArchiveWriter(w io.Writer, compression string) *archiveWriter {
	a := &archiveWriter{Writer: zip.NewWriter(w), method: zip.Deflate, buf: make([]byte, 1<<20)}
	level := compressLevels[compression]
	if level == flate.NoCompression {
		a.method = zip.Store
	}
	a.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) { return flate.NewWriter(w, level) })
	return a
}

// addFile copies the file at path in as name, calling beat for each stretch
// and ending with ctx.
func (a *archiveWriter) addFile(ctx context.Context, name, path string, beat func()) error {
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	w, err := a.CreateHeader(&zip.FileHeader{Name: name, Method: a.method})
	if err != nil {
		return err
	}
	for {
		n, rerr := src.Read(a.buf)
		if _, err := w.Write(a.buf[:n]); err != nil {
			return err
		}
		beat()
		switch {
		case errors.Is(rerr, io.EOF):
			return nil
		case rerr != nil:
			return rerr
		case ctx.Err() != nil:
			return ctx.Err()
		}
	}
}

// addManifest writes the manifest, an archive's last entry.
func (a *archiveWriter) addManifest(m backupManifest) error {
	w, err := a.CreateHeader(&zip.FileHeader{Name: archiveEntryManifest, Method: zip.Deflate})
	if err != nil {
		return err
	}
	m.Unread, m.PartRead = respell(m.Unread, spelled), respell(m.PartRead, spelled)
	return json.NewEncoder(w).Encode(m)
}

// errArchiveWrite is a failure to write the archive, as opposed to read
// the file going into it, and errPartRead a file that stopped reading part
// way, its start in the archive already.
var (
	errArchiveWrite = errors.New("writing the archive")
	errPartRead     = errors.New("the file stopped reading part way")
)

// openedFile is what a copy needs of a file.
type openedFile interface {
	io.ReadCloser
	Stat() (fs.FileInfo, error)
}

// addLibraryFile copies a library's file in as name and answers it as it
// was read: its size and time as they were before the first byte, so one
// that changes meanwhile differs at the next look.
func (a *archiveWriter) addLibraryFile(ctx context.Context, name string, src openedFile, f libraryFile, moved func(n int64)) (libraryFile, error) {
	info, err := src.Stat()
	if err != nil {
		return f, err
	}
	// The first stretch before the entry: a file that cannot be read at
	// all then leaves none.
	n, err := src.Read(a.buf)
	if n == 0 && err != nil && !errors.Is(err, io.EOF) {
		return f, err
	}
	h := &zip.FileHeader{Name: name, Method: a.method, Modified: info.ModTime()}
	h.SetMode(info.Mode().Perm())
	w, werr := a.CreateHeader(h)
	if werr != nil {
		return f, fmt.Errorf("%w: %w", errArchiveWrite, werr)
	}
	for {
		if n > 0 {
			if _, werr := w.Write(a.buf[:n]); werr != nil {
				return f, fmt.Errorf("%w: %w", errArchiveWrite, werr)
			}
			moved(int64(n))
		}
		switch {
		case errors.Is(err, io.EOF):
			return libraryFile{path: f.path, size: info.Size(), modified: info.ModTime().Unix()}, nil
		case err != nil:
			return f, fmt.Errorf("%w: %w", errPartRead, err)
		case ctx.Err() != nil:
			return f, ctx.Err()
		}
		n, err = src.Read(a.buf)
	}
}
