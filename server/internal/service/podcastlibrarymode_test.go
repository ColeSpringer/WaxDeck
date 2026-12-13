package service

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// mustAdmin answers the service's administrator.
func mustAdmin(t *testing.T, svc *Library) *UserCtx {
	t.Helper()
	u, err := svc.Grants.UserByName(t.Context(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	uc, err := svc.Grants.UserCtxFor(t.Context(), u)
	if err != nil {
		t.Fatal(err)
	}
	return uc
}

// A moved podcast directory has a library of its own from the start,
// the one downloads land in now, and the earlier one stays known for the
// episodes fetched under it.
func TestAMovedPodcastDirectoryHasItsOwnLibrary(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	podcasts := filepath.Join(dataDir, "podcasts")
	moved := filepath.Join(dataDir, "moved")
	if err := os.MkdirAll(podcasts, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(podcasts, moved); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	open := func(dir string) (*Library, func()) {
		t.Helper()
		_, svc, _, stop := openServiceAt(t, dataDir, func(cfg *Config) {
			cfg.PodcastDir, cfg.PodcastRootName = dir, "podcasts"
		})
		return svc, stop
	}

	svc, stop := open(podcasts)
	old, _ := svc.Grants.podcastLibrary(t.Context())
	if old == "" {
		t.Fatal("no podcast library at the first directory")
	}
	stop()

	svc, _ = open(moved)
	fresh, _ := svc.Grants.podcastLibrary(t.Context())
	if fresh == "" || fresh == old {
		t.Errorf("the podcast library at the moved directory = %q, want one of its own beside %q", fresh, old)
	}
	all, err := svc.Grants.podcastLibraries(t.Context())
	if err != nil || !slices.Contains(all, old) || !slices.Contains(all, fresh) {
		t.Errorf("the podcast libraries = %v (%v), want both %q and %q", all, err, old, fresh)
	}
}
