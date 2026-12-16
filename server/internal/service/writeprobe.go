package service

import (
	"os"
	"path/filepath"
	"strings"
)

// writeProbePrefix names the file a write probe makes: the library
// watcher ignores it, and a scan passes over it (no audio extension).
const writeProbePrefix = ".waxdeck-write-probe-"

// probeWritable reports whether the server can create a file in dir, by
// creating one and removing it again.
func probeWritable(dir string) error {
	f, err := os.CreateTemp(dir, writeProbePrefix+"*")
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

// isWriteProbe reports whether path is a write probe's file. It touches
// no disk, as the watcher's Ignore must not.
func isWriteProbe(path string) bool {
	return strings.HasPrefix(filepath.Base(path), writeProbePrefix)
}
