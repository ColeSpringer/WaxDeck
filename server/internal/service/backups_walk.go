package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/colespringer/waxbin/model"
)

// A library's folder as a backup reads it: every file a scan would look
// at, the covers, lyrics and other files beside the audio included, and
// what tells one state of the folder from another.

// libraryFile is a file by its path in the library, with slashes, its size
// and when it was modified: whole seconds, which is what a zip and every
// disk keep, so a library copied or put back reads as unchanged.
type libraryFile struct {
	path     string
	size     int64
	modified int64
}

// libraryListing is what a walk of a library's folder found. unread is
// what in it could not be read, by path, a folder with a slash after it.
type libraryListing struct {
	files  []libraryFile
	unread []string
	bytes  int64
}

// errFolderAway is a library's folder that is gone, does not answer or
// cannot be read.
var errFolderAway = errors.New("the library's folder is out of reach")

// passedOverFolders are the folders a system, a share or a sync tool keeps
// inside a library, whose files are not the library's, and passedOverNames
// the litter one leaves in a folder it has shown: the names a WaxBin scan
// passes over (its fsx.IsSystemFolder and fsx.IsJunk, which are internal).
// A share's snapshot folder holds the library many times over.
var (
	passedOverFolders = []string{
		"#recycle", "@recycle", "$recycle.bin", ".trashes", ".trash", ".recycle", ".recycle.bin",
		".stversions", ".sync", ".dropbox.cache",
		"#snapshot", "@recently-snapshot", ".zfs", ".snapshot", ".snapshots",
		"lost+found", "system volume information", ".spotlight-v100", ".fseventsd", ".documentrevisions-v100", ".temporaryitems",
	}
	passedOverNames = []string{".ds_store", "thumbs.db", "desktop.ini", "icon\r", "@eadir", "@__thumb", ".@__thumb", ".appledouble"}
	// ownTempPrefixes start the names WaxDeck and its libraries give files
	// they are part way through writing.
	ownTempPrefixes = []string{".waxdeck-", ".waxlabel-", "waxbin-move-"}
)

// passesOver reports whether a backup leaves out what is called name.
func passesOver(name string, folder bool) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(name, "._") || slices.Contains(passedOverNames, lower) {
		return true
	}
	if !folder {
		return slices.ContainsFunc(ownTempPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
	}
	if uid, ok := strings.CutPrefix(lower, ".trash-"); ok && uid != "" && strings.Trim(uid, "0123456789") == "" {
		return true
	}
	return model.IsTrashName(name) || slices.Contains(passedOverFolders, lower)
}

// listLibrary walks a library's folder, reading no file. A link to a
// folder is walked as that folder, as a scan walks it, and no link below
// it is followed. notHere are folders left out wherever they turn up. A
// folder in it that cannot be read is named and passed over; once the
// library's own stops answering the answer is errFolderAway, since half a
// listing would pass for a library that lost the other half. beat is called
// for each name.
func listLibrary(ctx context.Context, root string, notHere []fs.FileInfo, beat func()) (libraryListing, error) {
	var out libraryListing
	start := root
	if info, err := os.Lstat(root); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		start = root + string(filepath.Separator)
	}
	err := filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		beat()
		top := path == start
		rel := ""
		if !top {
			var relErr error
			if rel, relErr = filepath.Rel(root, path); relErr != nil {
				return relErr
			}
			rel = filepath.ToSlash(rel)
		}
		if err != nil {
			if top || !folderHolds(root) {
				return fmt.Errorf("%w: %w", errFolderAway, err)
			}
			// Not one that went between its parent's listing and its own.
			if !errors.Is(err, fs.ErrNotExist) {
				out.unread = append(out.unread, rel+"/")
			}
			return fs.SkipDir
		}
		if top {
			return nil
		}
		folder := d.IsDir()
		if passesOver(d.Name(), folder) {
			if folder {
				return fs.SkipDir
			}
			return nil
		}
		if !folder && !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if !folderHolds(root) {
				return fmt.Errorf("%w: %w", errFolderAway, err)
			}
			if !errors.Is(err, fs.ErrNotExist) {
				out.unread = append(out.unread, rel)
			}
			return nil
		}
		if folder {
			if slices.ContainsFunc(notHere, func(x fs.FileInfo) bool { return os.SameFile(x, info) }) {
				return fs.SkipDir
			}
			return nil
		}
		out.files = append(out.files, libraryFile{path: rel, size: info.Size(), modified: info.ModTime().Unix()})
		out.bytes += info.Size()
		return nil
	})
	if err != nil {
		return libraryListing{}, err
	}
	return out, nil
}

// folderHolds reports whether a folder answers and holds anything, which
// a mount point whose drive went away does not.
func folderHolds(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	names, _ := f.Readdirnames(1)
	return len(names) > 0
}

// room is how big the listing's archive can get: the files, stored, and
// what a zip keeps of each beside it.
func (l *libraryListing) room() int64 {
	n := l.bytes + 1<<16
	for _, f := range l.files {
		n += 256 + 2*int64(len(f.path))
	}
	return n
}

// fingerprint tells the files, and what could not be read, from any other
// state of the library.
func (l *libraryListing) fingerprint() string {
	h := sha256.New()
	for _, f := range l.files {
		fmt.Fprintf(h, "%s\x00%d\x00%d\n", f.path, f.size, f.modified)
	}
	for _, dir := range l.unread {
		fmt.Fprintf(h, "%s\x00unread\n", dir)
	}
	return hex.EncodeToString(h.Sum(nil))
}
