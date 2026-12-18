package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/colespringer/waxbin/art"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// candidateCoverDirName is the data dir folder the candidate cover store
// keeps its files in.
const candidateCoverDirName = "candidate-covers"

const (
	// candidateCoverCap bounds the bytes candidate covers hold on disk,
	// both files of each: about 2,000 covers.
	candidateCoverCap = 128 << 20
	// coverThumbSize is the longest side of the rendition a row draws.
	coverThumbSize = 256
	// coverNamedTTL is how long a candidate key outlives the last pending
	// entry that named it, so a Reopen or a search again finds it.
	coverNamedTTL = 24 * time.Hour
	// coverMissTTL is how old a miss is before an identification naming
	// its key has the archive asked again.
	coverMissTTL = 24 * time.Hour
	// coverTouchEvery is how far a cover's last-named time moves on before
	// its files' mtime follows it, which is what carries it over a
	// restart.
	coverTouchEvery = 6 * time.Hour
	// coverInFlight is the age under which an entry's rendition or a temp
	// file may be a write still in progress, which the sweep leaves alone.
	coverInFlight = time.Hour
	// pendingCandidatesPage is how many pending entries one read takes.
	pendingCandidatesPage = 500
)

// The parts of a stored picture's file name: "<stem>.<hash>.full.<format>"
// is a candidate cover as fetched, "<stem>.<hash>.256.<format>" the
// rendition, "<stem>.none" a miss.
const (
	coverFullRole  = "full"
	coverThumbRole = "256"
	coverMissExt   = ".none"
)

var (
	errCoverUnusable  = errors.New("no rendition can be made from the picture")
	errCoverStoreFull = errors.New("the candidate cover store is at its cap")
)

// coverKind is what a stored picture belongs to.
type coverKind uint8

const (
	coverRelease coverKind = iota + 1 // a candidate's release
	coverGroup                        // a candidate's release group
	coverEntry                        // a review entry's own picture
)

// coverPrefixes are the kinds' file name prefixes.
var coverPrefixes = [...]string{coverRelease: "release-", coverGroup: "group-", coverEntry: "entry-"}

// coverKey names what one stored picture is of: a release's or release
// group's front by its MusicBrainz id, lower-cased, or a review entry's
// own picture by the entry's id.
type coverKey struct {
	kind coverKind
	id   string
}

// releaseCoverKey is a release's key. ok is false for an id that is not
// a MusicBrainz UUID.
func releaseCoverKey(mbid string) (coverKey, bool) { return mbidCoverKey(coverRelease, mbid) }

// groupCoverKey is a release group's key. ok is false for an id that is
// not a MusicBrainz UUID.
func groupCoverKey(mbid string) (coverKey, bool) { return mbidCoverKey(coverGroup, mbid) }

func mbidCoverKey(kind coverKind, mbid string) (coverKey, bool) {
	if !isUUID(mbid) {
		return coverKey{}, false
	}
	return coverKey{kind: kind, id: strings.ToLower(mbid)}, true
}

// entryCoverKey is a review entry's key. ok is false for an id a file
// name cannot carry.
func entryCoverKey(entryID string) (coverKey, bool) {
	if entryID == "" || len(entryID) > 64 || strings.ContainsFunc(entryID, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
	}) {
		return coverKey{}, false
	}
	return coverKey{kind: coverEntry, id: entryID}, true
}

// stem is the key as its files' names begin.
func (k coverKey) stem() string { return coverPrefixes[k.kind] + k.id }

// candidate reports a release's or release group's key, which the cap
// counts and the worker fetches.
func (k coverKey) candidate() bool { return k.kind == coverRelease || k.kind == coverGroup }

// parseCoverStem reads a key back from a file name's stem, only as the
// store writes it.
func parseCoverStem(stem string) (coverKey, bool) {
	for kind := coverRelease; kind <= coverEntry; kind++ {
		id, ok := strings.CutPrefix(stem, coverPrefixes[kind])
		if !ok {
			continue
		}
		if kind == coverEntry {
			return entryCoverKey(id)
		}
		k, ok := mbidCoverKey(kind, id)
		return k, ok && k.id == id
	}
	return coverKey{}, false
}

// parseCoverName reads a file name the store writes: the key, and the
// picture's hash, the file's role (full, 256 or a miss) and its format.
func parseCoverName(name string) (k coverKey, hash, role, format string, ok bool) {
	if stem, miss := strings.CutSuffix(name, coverMissExt); miss {
		k, ok = parseCoverStem(stem)
		return k, "", "", "", ok && k.candidate()
	}
	parts := strings.Split(name, ".")
	if len(parts) != 4 || !contentHash(parts[1]) || !coverFormatToken(parts[3]) {
		return coverKey{}, "", "", "", false
	}
	if k, ok = parseCoverStem(parts[0]); !ok {
		return coverKey{}, "", "", "", false
	}
	switch role = parts[2]; {
	case role == coverThumbRole, role == coverFullRole && k.candidate():
		return k, parts[1], role, parts[3], true
	}
	return coverKey{}, "", "", "", false
}

// contentHash reports art.Hash's shape: 64 lower-case hex digits.
func contentHash(s string) bool {
	return len(s) == 64 && !strings.ContainsFunc(s, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') })
}

// coverFormatToken reports a format name the decoders give: a short run
// of lower-case letters and digits.
func coverFormatToken(s string) bool {
	return s != "" && len(s) <= 16 && !strings.ContainsFunc(s, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
}

// coverRecord is what the store holds for one key: a miss, or a picture
// by its hash with the formats its files carry.
type coverRecord struct {
	miss bool
	// hash is the picture's: as fetched for a candidate key, as embedded
	// for an entry's.
	hash string
	// format is the as-fetched file's, a candidate key's only, as the
	// decoders name it. thumbFormat is the rendition's, "jpeg" or "png".
	format, thumbFormat string
	// bytes is what its files hold on disk.
	bytes int64
	// stamped is its files' mtime: when written, or the last-named time a
	// sweep moved them on to. A miss's is when the archive was asked.
	stamped time.Time
	// named is when a pending entry last named the key, kept in memory.
	named time.Time
}

// candidateCoverStore keeps candidate covers and review entries' own
// pictures as files in one folder, which is the one truth: the index is
// rebuilt from a listing at open. A candidate key holds its cover as
// fetched beside a 256 px rendition, or a miss. An entry key holds the
// rendition alone.
type candidateCoverStore struct {
	dir string
	log *slog.Logger
	// capBytes bounds the candidate covers' bytes. A test lowers it.
	capBytes int64
	// now is the store's clock, which a test moves.
	now func() time.Time

	// writeMu serializes every change on disk, so a sweep or an eviction
	// never removes the files a write is putting in place.
	writeMu sync.Mutex
	// mu guards index, used and the records' fields.
	mu    sync.Mutex
	index map[coverKey]*coverRecord
	used  int64
}

// openCandidateCovers opens the store over dir, made when missing, its
// index read from the listing.
func openCandidateCovers(dir string, log *slog.Logger) (*candidateCoverStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &candidateCoverStore{dir: dir, log: log, capBytes: candidateCoverCap, now: time.Now, index: map[coverKey]*coverRecord{}}
	return s, s.load()
}

// load rebuilds the index from a listing. A key with files from two
// writes keeps the newer whole set and the rest go, as does a set missing
// a file: what a crash between a write and the removal it owed left.
// Temp files and names the store never writes are passed over. A cover's
// last-named time reads as its mtime plus coverTouchEvery, since a sweep
// moves the mtime on only that often: read back, a cover is kept at
// least as long as it would have been without the restart.
func (s *candidateCoverStore) load() error {
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	type set struct {
		rec         coverRecord
		full, thumb bool
		paths       []string
	}
	byKey := map[coverKey]map[string]*set{}
	for _, de := range ents {
		name := de.Name()
		if strings.HasPrefix(name, ".") || !de.Type().IsRegular() {
			continue
		}
		k, hash, role, format, ok := parseCoverName(name)
		if !ok {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		sets := byKey[k]
		if sets == nil {
			sets = map[string]*set{}
			byKey[k] = sets
		}
		f := sets[hash]
		if f == nil {
			f = &set{rec: coverRecord{miss: hash == "", hash: hash}}
			sets[hash] = f
		}
		f.paths = append(f.paths, filepath.Join(s.dir, name))
		f.rec.bytes += info.Size()
		if mt := info.ModTime(); mt.After(f.rec.stamped) {
			f.rec.stamped = mt
		}
		switch role {
		case coverFullRole:
			f.full, f.rec.format = true, format
		case coverThumbRole:
			f.thumb, f.rec.thumbFormat = true, format
		}
	}
	for k, sets := range byKey {
		var keep *set
		for _, f := range sets {
			whole := f.rec.miss || f.thumb && (f.full || k.kind == coverEntry)
			if whole && (keep == nil || f.rec.stamped.After(keep.rec.stamped)) {
				keep = f
			}
		}
		for _, f := range sets {
			if f == keep {
				continue
			}
			for _, p := range f.paths {
				if err := os.Remove(p); err != nil {
					s.log.Warn("removing a superseded candidate cover", "file", p, "err", err)
				}
			}
		}
		if keep == nil {
			continue
		}
		rec := keep.rec
		rec.named = rec.stamped
		if !rec.miss {
			rec.named = rec.stamped.Add(coverTouchEvery)
		}
		s.index[k] = &rec
		if k.candidate() {
			s.used += rec.bytes
		}
	}
	return nil
}

// files are the paths rec keeps for k.
func (s *candidateCoverStore) files(k coverKey, rec *coverRecord) []string {
	if rec.miss {
		return []string{filepath.Join(s.dir, k.stem()+coverMissExt)}
	}
	thumb := filepath.Join(s.dir, k.stem()+"."+rec.hash+"."+coverThumbRole+"."+rec.thumbFormat)
	if !k.candidate() {
		return []string{thumb}
	}
	return []string{filepath.Join(s.dir, k.stem()+"."+rec.hash+"."+coverFullRole+"."+rec.format), thumb}
}

// coverWriter says who a candidate cover's write is for, which decides
// what it may do at the cap.
type coverWriter uint8

const (
	// coverBackground is the worker fetching ahead of anyone looking:
	// refused at the cap, and never evicts.
	coverBackground coverWriter = iota
	// coverPerson is a write someone waits on, an opened entry's fetch or
	// an approval's write-through: at the cap it displaces the covers
	// named least recently until it fits.
	coverPerson
)

// putCover stores a candidate key's cover as fetched beside the 256 px
// rendition made from it here, replacing what the key held (a cover or a
// miss) once the new files are durable, and answers the cover's hash. A
// picture no rendition can be made from is refused (errCoverUnusable) and
// nothing is stored. A background write is refused once the store is at
// its cap (errCoverStoreFull) and may take it past by the one cover. A
// person's write first evicts the covers named least recently, never the
// key itself, a miss or an entry's picture, until it fits. Writing the
// cover a key already holds stores nothing.
func (s *candidateCoverStore) putCover(k coverKey, data []byte, by coverWriter) (string, error) {
	if !k.candidate() {
		return "", fmt.Errorf("a candidate cover under %s", k.stem())
	}
	info := art.Describe(data)
	thumb, thumbFormat, _, _, err := art.Thumbnail(data, coverThumbSize)
	if err != nil || info.Format == "" || !coverFormatToken(info.Format) {
		return "", fmt.Errorf("%w: %v", errCoverUnusable, err)
	}
	rec := &coverRecord{hash: info.Hash, format: info.Format, thumbFormat: thumbFormat, bytes: int64(len(data) + len(thumb))}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	old := s.index[k]
	if old != nil && !old.miss && old.hash == rec.hash {
		if now := s.now(); now.After(old.named) {
			old.named = now
		}
		s.mu.Unlock()
		return rec.hash, nil
	}
	if by == coverBackground && s.used >= s.capBytes {
		s.mu.Unlock()
		return "", errCoverStoreFull
	}
	var evict []coverKey
	if by == coverPerson {
		need := rec.bytes
		if old != nil {
			need -= old.bytes
		}
		evict = s.evictionLocked(k, need)
	}
	s.mu.Unlock()
	for _, e := range evict {
		s.drop(e)
	}
	if err := s.writeFiles(k, rec, data, thumb); err != nil {
		return "", err
	}
	s.install(k, rec, old)
	return rec.hash, nil
}

// putMiss records that the archive has no cover for a candidate key,
// asked now, replacing a cover the key held.
func (s *candidateCoverStore) putMiss(k coverKey) error {
	if !k.candidate() {
		return fmt.Errorf("a miss under %s", k.stem())
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	old := s.index[k]
	s.mu.Unlock()
	rec := &coverRecord{miss: true}
	if err := s.writeFiles(k, rec, nil); err != nil {
		return err
	}
	s.install(k, rec, old)
	return nil
}

// putEntryPicture stores a review entry's 256 px rendition, made here
// from picture as the entry's file embeds it, replacing the entry's
// earlier one once the new file is durable, and answers picture's hash.
// It never counts toward the cap and is never evicted. A picture no
// rendition can be made from is refused (errCoverUnusable) and nothing is
// stored.
func (s *candidateCoverStore) putEntryPicture(entryID string, picture []byte) (string, error) {
	k, ok := entryCoverKey(entryID)
	if !ok {
		return "", fmt.Errorf("a review entry id no file name carries: %q", entryID)
	}
	thumb, thumbFormat, _, _, err := art.Thumbnail(picture, coverThumbSize)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errCoverUnusable, err)
	}
	rec := &coverRecord{hash: art.Hash(picture), thumbFormat: thumbFormat, bytes: int64(len(thumb))}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	old := s.index[k]
	s.mu.Unlock()
	if old != nil && old.hash == rec.hash {
		return rec.hash, nil
	}
	if err := s.writeFiles(k, rec, thumb); err != nil {
		return "", err
	}
	s.install(k, rec, old)
	return rec.hash, nil
}

// dropEntryPicture removes a review entry's rendition.
func (s *candidateCoverStore) dropEntryPicture(entryID string) {
	k, ok := entryCoverKey(entryID)
	if !ok {
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.drop(k)
}

// forgetMiss forgets a key's miss asked at least olderThan ago, so the
// archive is asked again, and reports whether it did. A stored cover
// stays.
func (s *candidateCoverStore) forgetMiss(k coverKey, olderThan time.Duration) bool {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	rec := s.index[k]
	stale := rec != nil && rec.miss && s.now().Sub(rec.stamped) >= olderThan
	s.mu.Unlock()
	if stale {
		s.drop(k)
	}
	return stale
}

// writeFiles puts rec's files for k in place crash-safe, in files' order,
// each stamped with the store's clock, and on a failure removes again
// the ones it wrote. writeMu is held.
func (s *candidateCoverStore) writeFiles(k coverKey, rec *coverRecord, data ...[]byte) error {
	rec.stamped = s.now()
	rec.named = rec.stamped
	paths := s.files(k, rec)
	for i, p := range paths {
		var b []byte
		if i < len(data) {
			b = data[i]
		}
		if err := writeFileCrashSafe(p, b, 0o600); err != nil {
			for _, q := range paths[:i] {
				_ = os.Remove(q)
			}
			return err
		}
		if err := os.Chtimes(p, rec.stamped, rec.stamped); err != nil {
			s.log.Warn("stamping a candidate cover", "file", p, "err", err)
		}
	}
	return nil
}

// install indexes rec for k and removes the files of old, what it
// replaces. writeMu is held.
func (s *candidateCoverStore) install(k coverKey, rec, old *coverRecord) {
	s.mu.Lock()
	s.index[k] = rec
	if k.candidate() {
		s.used += rec.bytes
		if old != nil {
			s.used -= old.bytes
		}
	}
	s.mu.Unlock()
	if old == nil {
		return
	}
	keep := s.files(k, rec)
	for _, p := range s.files(k, old) {
		if !slices.Contains(keep, p) {
			s.remove(p)
		}
	}
}

// drop forgets k and removes its files. writeMu is held.
func (s *candidateCoverStore) drop(k coverKey) {
	s.mu.Lock()
	rec := s.index[k]
	if rec == nil {
		s.mu.Unlock()
		return
	}
	delete(s.index, k)
	if k.candidate() {
		s.used -= rec.bytes
	}
	s.mu.Unlock()
	for _, p := range s.files(k, rec) {
		s.remove(p)
	}
}

func (s *candidateCoverStore) remove(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.log.Warn("removing a candidate cover", "file", path, "err", err)
	}
}

// evictionLocked picks the covers a person's write displaces to make
// room for need more bytes: those named least recently first, never
// except (the key being written). mu is held.
func (s *candidateCoverStore) evictionLocked(except coverKey, need int64) []coverKey {
	over := s.used + need - s.capBytes
	if over <= 0 {
		return nil
	}
	var keys []coverKey
	for k, rec := range s.index {
		if k != except && k.candidate() && !rec.miss {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b coverKey) int { return s.index[a].named.Compare(s.index[b].named) })
	var out []coverKey
	for _, k := range keys {
		if over <= 0 {
			break
		}
		out = append(out, k)
		over -= s.index[k].bytes
	}
	return out
}

// coverState is what the store holds for a key: a picture by its hash, a
// miss with when the archive was asked, or neither.
type coverState struct {
	stored bool
	hash   string
	miss   bool
	asked  time.Time
}

// state answers what the store holds for k.
func (s *candidateCoverStore) state(k coverKey) coverState {
	if s == nil {
		return coverState{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch rec := s.index[k]; {
	case rec == nil:
		return coverState{}
	case rec.miss:
		return coverState{miss: true, asked: rec.stamped}
	default:
		return coverState{stored: true, hash: rec.hash}
	}
}

// thumb answers k's rendition: its bytes, the hash of the picture it was
// made from, and its format, "jpeg" or "png". ok is false when none is
// held.
func (s *candidateCoverStore) thumb(k coverKey) (data []byte, hash, format string, ok bool) {
	path, hash, format := s.picturePath(k, false)
	if path == "" {
		return nil, "", "", false
	}
	if data, ok = s.read(path); !ok {
		return nil, "", "", false
	}
	return data, hash, format, true
}

// fetched answers a candidate key's cover as fetched and its media type.
// ok is false when none is held.
func (s *candidateCoverStore) fetched(k coverKey) (data []byte, mediaType string, ok bool) {
	path, _, format := s.picturePath(k, true)
	if path == "" {
		return nil, "", false
	}
	if data, ok = s.read(path); !ok {
		return nil, "", false
	}
	return data, "image/" + format, true
}

// picturePath is the path of k's rendition, or of its cover as fetched
// with full, with the picture's hash and that file's format: "" when the
// key holds no such file.
func (s *candidateCoverStore) picturePath(k coverKey, full bool) (path, hash, format string) {
	if s == nil || (full && !k.candidate()) {
		return "", "", ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.index[k]
	if rec == nil || rec.miss {
		return "", "", ""
	}
	files := s.files(k, rec)
	if full {
		return files[0], rec.hash, rec.format
	}
	return files[len(files)-1], rec.hash, rec.thumbFormat
}

// read reads a stored file. One an eviction or a sweep removed since the
// index named it is no picture.
func (s *candidateCoverStore) read(path string) ([]byte, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.log.Warn("reading a candidate cover", "file", path, "err", err)
		}
		return nil, false
	}
	return data, true
}

// candidateCover answers the key whose cover a candidate shows, its
// release's else its release group's, with that cover's hash. ok is false
// when the store holds neither.
func (s *candidateCoverStore) candidateCover(mbid, groupMBID string) (coverKey, string, bool) {
	for _, k := range []func() (coverKey, bool){
		func() (coverKey, bool) { return releaseCoverKey(mbid) },
		func() (coverKey, bool) { return groupCoverKey(groupMBID) },
	} {
		if key, ok := k(); ok {
			if st := s.state(key); st.stored {
				return key, st.hash, true
			}
		}
	}
	return coverKey{}, "", false
}

// atCap reports whether the candidate covers fill the store's cap, past
// which nothing is fetched in the background.
func (s *candidateCoverStore) atCap() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used >= s.capBytes
}

// entryKeys lists the entry keys whose rendition was written at least
// age ago.
func (s *candidateCoverStore) entryKeys(age time.Duration) []coverKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var out []coverKey
	for k, rec := range s.index {
		if k.kind == coverEntry && now.Sub(rec.stamped) >= age {
			out = append(out, k)
		}
	}
	return out
}

// sweep applies one pass: every named key's last-named time moves to
// now, and a cover's files' mtime with it once it is coverTouchEvery
// behind. A candidate key not named for coverNamedTTL goes, and so does
// each of gone still older than coverInFlight. Temp files a crash left go
// once older than coverInFlight.
func (s *candidateCoverStore) sweep(named map[coverKey]bool, gone []coverKey) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	now := s.now()
	type touch struct {
		k     coverKey
		paths []string
	}
	var touches []touch
	var drops []coverKey
	s.mu.Lock()
	for k, rec := range s.index {
		switch {
		case !k.candidate():
		case named[k]:
			if now.After(rec.named) {
				rec.named = now
			}
			if !rec.miss && now.Sub(rec.stamped) >= coverTouchEvery {
				touches = append(touches, touch{k, s.files(k, rec)})
			}
		case now.Sub(rec.named) >= coverNamedTTL:
			drops = append(drops, k)
		}
	}
	for _, k := range gone {
		if rec := s.index[k]; rec != nil && now.Sub(rec.stamped) >= coverInFlight {
			drops = append(drops, k)
		}
	}
	s.mu.Unlock()
	for _, t := range touches {
		moved := true
		for _, p := range t.paths {
			if err := os.Chtimes(p, now, now); err != nil {
				s.log.Warn("stamping a named candidate cover", "file", p, "err", err)
				moved = false
			}
		}
		if moved {
			s.mu.Lock()
			s.index[t.k].stamped = now
			s.mu.Unlock()
		}
	}
	for _, k := range drops {
		s.drop(k)
	}
	s.removeStaleTemps(now)
}

// removeStaleTemps removes the temp files writeFileCrashSafe leaves only
// on a crash, once older than coverInFlight. writeMu is held.
func (s *candidateCoverStore) removeStaleTemps(now time.Time) {
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		s.log.Warn("listing candidate covers", "err", err)
		return
	}
	for _, de := range ents {
		name := de.Name()
		if !strings.HasPrefix(name, ".") || !strings.Contains(name, ".tmp") || !de.Type().IsRegular() {
			continue
		}
		if info, err := de.Info(); err == nil && now.Sub(info.ModTime()) >= coverInFlight {
			s.remove(filepath.Join(s.dir, name))
		}
	}
}

// sweepCandidateCovers drops what the cover store holds that nothing
// needs: a candidate key no pending entry has named for coverNamedTTL (a
// cover or a miss), an entry's rendition once its staged files are in the
// library or gone, and temp files a crash left. It moves on the
// last-named time of every candidate key a pending entry names. An
// entry's rendition younger than coverInFlight stays whatever the
// database says: an entry's opener writes it ahead of the row naming it.
// A read of the pending entries that fails sweeps nothing.
func (l *Ingest) sweepCandidateCovers(ctx context.Context) {
	s := l.candidateCovers
	if s == nil {
		return
	}
	named := map[coverKey]bool{}
	pending := map[string]bool{}
	err := l.eachPendingCandidates(ctx, func(e wdb.PendingCandidates) bool {
		pending[e.ID] = true
		for _, c := range e.Candidates {
			if k, ok := releaseCoverKey(c.MBID); ok {
				named[k] = true
			}
			if k, ok := groupCoverKey(c.ReleaseGroupMBID); ok {
				named[k] = true
			}
		}
		return true
	})
	if err != nil {
		l.log.Warn("sweeping candidate covers: reading the pending entries", "err", err)
		return
	}
	var gone []coverKey
	for _, k := range s.entryKeys(coverInFlight) {
		if !pending[k.id] && l.entryPictureGone(ctx, k.id) {
			gone = append(gone, k)
		}
	}
	s.sweep(named, gone)
}

// entryPictureGone reports whether an entry's own picture has nothing
// left to stand for: the entry is gone, or is neither pending nor a
// skipped import whose staged files still stand. A read that fails keeps
// it.
func (l *Ingest) entryPictureGone(ctx context.Context, id string) bool {
	e, err := l.db.ReviewEntryByID(ctx, id)
	switch {
	case errors.Is(err, wdb.ErrNotFound):
		return true
	case err != nil, e.Status == reviewPending:
		return false
	case e.Status == reviewSkipped && e.Kind == reviewKindImport:
		uploads, err := l.db.ListUploadsByReviewEntry(ctx, id)
		return err == nil && l.stagedFilesGone(uploads)
	}
	return true
}

// eachPendingCandidates walks the pending entries newest first, a page at
// a time, with the ids their candidates name. fn returning false stops
// the walk.
func (l *Ingest) eachPendingCandidates(ctx context.Context, fn func(wdb.PendingCandidates) bool) error {
	var beforeNS int64
	beforeID := ""
	for {
		page, err := l.db.ListPendingCandidates(ctx, beforeNS, beforeID, pendingCandidatesPage)
		if err != nil {
			return err
		}
		for _, e := range page {
			if !fn(e) {
				return nil
			}
		}
		if len(page) < pendingCandidatesPage {
			return nil
		}
		last := page[len(page)-1]
		beforeNS, beforeID = last.CreatedAtNS, last.ID
	}
}

// candidateArt is the hash of the cover each candidate shows, by index,
// "" where the store holds none.
func (l *Ingest) candidateArt(cands []reviewCandidateDoc) []string {
	out := make([]string, len(cands))
	for i, c := range cands {
		_, out[i], _ = l.candidateCovers.candidateCover(c.MBID, c.ReleaseGroupMBID)
	}
	return out
}

// ReviewArtDTO is a review picture's small rendition: its bytes, the
// hash of the picture it was made from (the version its URL carries), and
// its format, "jpeg" or "png".
type ReviewArtDTO struct {
	Bytes  []byte
	Hash   string
	Format string
}

// ReviewCandidateArt answers the rendition of the cover one of an
// entry's candidates shows, its release's else its release group's, for
// a caller who may read the entry. An entry the caller may not read, a
// release that is not one of its candidates, and one with no cover held
// are not found. It never asks the archive.
func (l *Ingest) ReviewCandidateArt(ctx context.Context, uc *UserCtx, entryID, mbid string) (ReviewArtDTO, error) {
	e, err := l.reviewEntryForCaller(ctx, uc, entryID)
	if err != nil {
		return ReviewArtDTO{}, err
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil {
		return ReviewArtDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	i := slices.IndexFunc(payload.Candidates, func(c reviewCandidateDoc) bool { return strings.EqualFold(c.MBID, mbid) })
	if i < 0 {
		return ReviewArtDTO{}, errNotFound("no such candidate on the review entry")
	}
	c := payload.Candidates[i]
	k, _, ok := l.candidateCovers.candidateCover(c.MBID, c.ReleaseGroupMBID)
	if !ok {
		return ReviewArtDTO{}, errNotFound("no cover held for the candidate")
	}
	data, hash, format, ok := l.candidateCovers.thumb(k)
	if !ok {
		return ReviewArtDTO{}, errNotFound("no cover held for the candidate")
	}
	return ReviewArtDTO{Bytes: data, Hash: hash, Format: format}, nil
}
