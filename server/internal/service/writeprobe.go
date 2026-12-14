package service

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/colespringer/waxbin/model"
)

// probeWritable reports whether the server can create a file in dir, by
// creating one and removing it again.
func probeWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".waxdeck-write-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		os.Remove(name)
		return err
	}
	return os.Remove(name)
}

// probeRootWritable is probeWritable for a library root, inside its trash
// folder, made when absent: the library watcher ignores the trash, so the
// probe wakes no scan. A root that is not there stays so.
func probeRootWritable(root string) error {
	trash := filepath.Join(root, model.TrashDirName)
	if err := os.Mkdir(trash, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return probeWritable(trash)
}
