package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	waxlabel "github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"
	"github.com/oklog/ulid/v2"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/fingerprint"
	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/inbox"
	"github.com/colespringer/waxbin/meta"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"
	"github.com/colespringer/waxbin/scan"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
)

// Upload session states.
const (
	uploadReceiving = "receiving"
	uploadStaged    = "staged"
	uploadImported  = "imported"
	uploadDiscarded = "discarded"
)

// MaxUploadChunk bounds one data request's body, as the contract
// promises. Without it a session's own declared size is the only bound
// on a single PUT, so one request could legitimately stream gigabytes.
const MaxUploadChunk = 32 << 20

// MaxUploadSize bounds one session's declared size. It is the schema's
// own maximum, and the reason the quota arithmetic further down is safe
// to do in int64 at all: an unbounded sizeBytes overflows `used + size`
// and wraps past the very limit it is being checked against.
//
// 16 GiB clears the largest single file anybody uploads - a long
// hi-res or DSD single-file release, a hundred-hour audiobook - by
// enough that it refuses nothing real. What actually decides whether a
// big upload is accepted is the caller's quota and the room on the
// staging volume, both of which move; this one does not.
const MaxUploadSize int64 = 16 << 30

// stagingReserve is the room checkStagingRoom leaves free after an
// upload it accepts. Staging shares its volume with the catalog, its
// write-ahead log, and the archive a scheduled backup builds beside
// them, and a volume driven to zero fails in ways a refused upload does
// not.
//
// It does not cover the import: that renames within the volume when the
// library lives on it (`Copy: false`), and copies onto a different one
// when it does not - a volume this check never probes. Nor does it
// scale: it is a floor for the databases, not a fraction of the disk.
const stagingReserve = 512 << 20

// stagingReservationWindow is how long a session's unwritten bytes keep
// holding room. See db.UploadBytesOutstanding for why a promise needs
// an expiry at all, and which way the error runs.
const stagingReservationWindow = time.Hour

// drmFormats are containers that are encrypted by construction, refused
// with their own sentence rather than the generic format refusal: ".aax
// files are not accepted" reads as a codec gap somebody might ask
// to have widened, when no format set can ever make the file playable.
// Checked before - and winning over - the operator's format set, which
// replaces the default rather than extending it and so could otherwise
// quietly admit them.
var drmFormats = map[string]bool{"aax": true, "aaxc": true}

var drmFormatsList = slices.Sorted(maps.Keys(drmFormats))

// uploadFormatSet builds the accepted-extension set (lowercase, no
// dot). The default is the scanner's own extension set, so an upload
// that lands is an upload the next scan catalogs. Two entries moved
// with it: .mka is in the scanner's set now and comes alive here, and
// .webm leaves - the scanner has always excluded it (a WebM routinely
// carries video), so accepting one only ever wrote a file nothing
// would pick up.
func uploadFormatSet(formats []string) map[string]bool {
	if len(formats) == 0 {
		formats = []string{
			"mp3", "mpga", "flac", "wav", "wave", "ogg", "oga", "opus",
			"m4a", "m4b", "m4r", "mp4", "alac", "aac", "adts", "wma",
			"aiff", "aif", "aifc", "afc", "ape", "wv", "mpc", "mp+", "mka",
		}
	}
	out := make(map[string]bool, len(formats))
	for _, f := range formats {
		out[strings.ToLower(strings.TrimPrefix(strings.TrimSpace(f), "."))] = true
	}
	return out
}

// setUploadFormats installs the accepted-format set plus the sorted
// list the health payload reports: both are fixed for the process, so
// the list is computed here rather than per request. The deny-list is
// subtracted - an operator listing aax has every aax refused at
// session create regardless, so reporting it as accepted would have
// pickers admitting files the server then refuses one by one.
func (l *Ingest) setUploadFormats(formats []string) {
	l.uploadFormats = uploadFormatSet(formats)
	list := slices.Sorted(maps.Keys(l.uploadFormats))
	l.uploadFormatsList = slices.DeleteFunc(list, func(f string) bool { return drmFormats[f] })
}

// UploadFormats reports the effective accepted-extension set, sorted,
// DRM deny-list subtracted. The health payload serves it so pickers
// filter against what this server actually takes rather than a
// client-side mirror.
func (l *Ingest) UploadFormats() []string {
	return slices.Clone(l.uploadFormatsList)
}

// RejectedFormats reports the DRM deny-list, sorted.
func (l *Ingest) RejectedFormats() []string {
	return slices.Clone(drmFormatsList)
}

// UploadDTO is the API-facing session shape.
type UploadDTO struct {
	ID            string
	FileName      string
	SizeBytes     int64
	ReceivedBytes int64
	// Idle is how long the server had gone without taking a byte for the
	// session when the DTO was made (Ingest.uploadIdle).
	Idle          time.Duration
	MediaType     string
	LibraryPID    string
	BatchID       string
	State         string
	ReviewEntryID string
	Duplicate     *DuplicateDTO
	UploadedBy    string
	CreatedAt     time.Time
	ExpiresAt     time.Time
}

// UploadQuotaDTO is the caller's allowance snapshot: declared bytes of
// sessions still in staging against the account's pending-upload limit
// (0 meaning no limit).
type UploadQuotaDTO struct {
	BytesInUse int64
	QuotaBytes int64
}

// DuplicateDTO is the dedupe warning payload.
type DuplicateDTO struct {
	ItemPID string
	Kind    string
	Title   string
	Artist  string
}

// UploadCreateParams are the session parameters.
type UploadCreateParams struct {
	FileName   string
	SizeBytes  int64
	MediaType  string
	LibraryPID string
	SHA256     string
	BatchID    string
	BatchPath  string
	// Identify is the submission's identification choice; nil means the
	// account default. Joining a batch overwrites it with the batch's,
	// so every file in a batch is treated alike.
	Identify *bool
	// AcceptBest is the submission's accept-best choice, resolved and
	// overwritten by a batch the same way.
	AcceptBest *bool
}

func uploadDTO(u wdb.Upload) UploadDTO {
	dto := UploadDTO{
		ID:            u.ID,
		FileName:      u.FileName,
		SizeBytes:     u.SizeBytes,
		ReceivedBytes: u.ReceivedBytes,
		MediaType:     u.MediaType,
		LibraryPID:    u.LibraryPID,
		BatchID:       u.BatchID,
		State:         u.State,
		ReviewEntryID: u.ReviewEntryID,
		UploadedBy:    u.UserID,
		CreatedAt:     time.Unix(0, u.CreatedAtNS).UTC(),
	}
	if u.ExpiresAtNS > 0 {
		dto.ExpiresAt = time.Unix(0, u.ExpiresAtNS).UTC()
	}
	return dto
}

// requireUploader gates the upload surface.
func (l *Ingest) requireUploader(uc *UserCtx) error {
	if !uc.UploadEnabled {
		return &Error{Kind: KindForbidden, Msg: "your account has no upload rights"}
	}
	return nil
}

// requireUploadMediaType resolves the kind an upload surface files a
// media type under. A podcast is a feed's show, so it has no upload: an
// episode filed any other way belongs to no subscriber.
func requireUploadMediaType(mediaType string) (model.Kind, error) {
	kind, ok := kindForMediaType(mediaType)
	switch {
	case !ok:
		return "", errInvalid("unknown media type")
	case kind == model.KindEpisode:
		return "", errInvalid("podcasts are added by subscribing to a feed")
	}
	return kind, nil
}

// validateUploadTargetLibrary checks a caller-named target library for
// the upload surfaces (sessions, batches, and acquisitions): it must
// exist, not be the internal episode library, be visible to the
// caller, and be writable. Empty means the server routes by media type
// and passes here.
//
// The predicate is UploadTargets' own, so what the picker offers and
// what create accepts cannot drift: offering a destination the create
// call refuses is the obvious half, and accepting one the picker
// deliberately withholds is the same drift in the other direction.
func (l *Ingest) validateUploadTargetLibrary(ctx context.Context, uc *UserCtx, apiPID string) error {
	if apiPID == "" {
		return nil
	}
	prefix, pid, ok := parseAPIPID(apiPID)
	if !ok || prefix != PrefixLibrary {
		return errNotFound("no such library")
	}
	lib, err := l.Roots.libraryByPID(ctx, pid)
	if err != nil {
		return err
	}
	// Episodes ingest into the podcast library by their own path and
	// never through this pid; filing a music upload under it would give
	// the entry that library's matching mode and singles setting.
	// Defence in depth rather than a door somebody is knocking on: no
	// client read hands out that library's pid, which is also why there
	// is no test for it here.
	if lib.Mode == model.ModePodcast {
		return errNotFound("no such library")
	}
	if !uc.AllLibraries && !uc.Libraries[string(pid)] {
		return errNotFound("no such library")
	}
	return l.Settings.CheckWritable(ctx, string(pid))
}

// UploadTargetDTO is one library an upload or acquisition may name.
type UploadTargetDTO struct {
	PID  string
	Name string
	// MediaTypes is what the library accepts, resolved for the caller:
	// a mixed library lists every kind, so a picker filters on
	// membership rather than teaching itself what "mixed" means.
	MediaTypes []string
	Managed    bool
}

// UploadTargets lists the libraries the caller may name as an upload's
// or acquisition's target: visible to them, and not read-only. It is
// the read behind the destination picker, and deliberately narrow -
// no paths, no counts - so a plain uploader learns nothing about the
// server's filesystem from it. The admin library listing stays
// admin-only for exactly that reason.
//
// Managed is reported and not filtered on. Placement is the catalog's
// own routing, which sends each kind to the one managed root that
// accepts it and never reads the pid a caller named; what the pid
// selects is the library whose settings govern the import and whose
// read-only state gates it. So an unmanaged library is a legitimate
// answer here, and filtering it out would hide a real choice.
func (l *Ingest) UploadTargets(ctx context.Context, uc *UserCtx) ([]UploadTargetDTO, error) {
	if err := l.requireUploader(uc); err != nil {
		return nil, err
	}
	libs, err := l.lib.Libraries(ctx)
	if err != nil {
		return nil, classify(err)
	}
	roots := l.Roots.libraryRoots()
	names := make(map[string]string, len(roots))
	managed := make(map[string]bool, len(roots))
	for _, r := range roots {
		clean := cleanRootPath(r.Path)
		names[clean] = r.Name
		if r.Managed {
			managed[clean] = true
		}
	}
	out := make([]UploadTargetDTO, 0, len(libs))
	for _, lib := range libs {
		// The internal episode library is not an upload target: episodes
		// ingest into it by their own path and never through this pid.
		if lib.Mode == model.ModePodcast {
			continue
		}
		bare := string(lib.PID)
		if !uc.AllLibraries && !uc.Libraries[bare] {
			continue
		}
		if l.Settings.CheckWritable(ctx, bare) != nil {
			continue
		}
		clean := cleanRootPath(lib.DisplayRoot)
		name := names[clean]
		if name == "" {
			name = filepath.Base(lib.DisplayRoot)
		}
		out = append(out, UploadTargetDTO{
			PID:        apiPID(PrefixLibrary, lib.PID),
			Name:       name,
			MediaTypes: acceptedMediaTypes(lib.MediaType()),
			Managed:    managed[clean],
		})
	}
	return out, nil
}

// acceptedMediaTypes flattens a library's media class into the media
// types a client filters on, in the contract's own order.
func acceptedMediaTypes(m model.MediaType) []string {
	out := make([]string, 0, 2)
	for _, mt := range []struct {
		name string
		kind model.Kind
	}{{"music", model.KindTrack}, {"audiobook", model.KindBook}} {
		if m.Accepts(mt.kind) {
			out = append(out, mt.name)
		}
	}
	return out
}

// CreateUpload opens a resumable session, charging the declared size
// against the caller's pending-upload limit up front.
func (l *Ingest) CreateUpload(ctx context.Context, uc *UserCtx, p UploadCreateParams) (UploadDTO, error) {
	if err := l.requireUploader(uc); err != nil {
		return UploadDTO{}, err
	}
	if err := l.Settings.CheckWritable(ctx, ""); err != nil {
		return UploadDTO{}, err
	}
	name := filepath.Base(strings.TrimSpace(p.FileName))
	if name == "" || name == "." || name != p.FileName {
		return UploadDTO{}, errInvalid("fileName must be a bare file name")
	}
	if p.SizeBytes <= 0 {
		return UploadDTO{}, errInvalid("an empty file cannot be uploaded")
	}
	if p.SizeBytes > MaxUploadSize {
		// Invalid rather than over-quota: nothing the caller or the
		// operator can free moves a compile-time ceiling, and
		// `quota-exceeded` reads as "clear some space and retry" in
		// every client that words it. A refused declaration keeps the
		// server's own sentence, which is the one that names the size.
		return UploadDTO{}, errInvalid(fmt.Sprintf(
			"one upload may declare at most %d bytes; this one declares %d",
			MaxUploadSize, p.SizeBytes))
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	if drmFormats[ext] {
		return UploadDTO{}, &Error{Kind: KindDRM, Msg: "Audible DRM files can't be played"}
	}
	if !l.uploadFormats[ext] {
		msg := "." + ext + " files are not accepted"
		if ext == "" {
			msg = "files without an extension are not accepted"
		}
		return UploadDTO{}, &Error{Kind: KindFormat, Msg: msg}
	}
	if _, err := requireUploadMediaType(p.MediaType); err != nil {
		return UploadDTO{}, err
	}
	if err := l.validateUploadTargetLibrary(ctx, uc, p.LibraryPID); err != nil {
		return UploadDTO{}, err
	}
	if err := l.batchForMember(ctx, uc, &p); err != nil {
		return UploadDTO{}, err
	}
	// The two allowance checks and the insert that spends them run one
	// caller at a time. Both read a total and then add to it, so
	// concurrent creates otherwise all read the same pre-insert figure,
	// all pass, and all insert - which is the overrun the staging check
	// exists to stop, arriving by a different door. Creates are paced
	// and never hot, so the cost of serializing them is nothing.
	l.admitUpload.Lock()
	defer l.admitUpload.Unlock()
	if uc.UploadQuotaBytes > 0 {
		used, err := l.db.UploadBytesInUse(ctx, uc.ID)
		if err != nil {
			return UploadDTO{}, &Error{Kind: KindInternal, Err: err}
		}
		if used+p.SizeBytes > uc.UploadQuotaBytes {
			return UploadDTO{}, &Error{Kind: KindQuota, Msg: fmt.Sprintf(
				"uploads waiting for review may total %d bytes, %d in use; this one needs %d more. Importing or discarding what is staged frees the room",
				uc.UploadQuotaBytes, used, p.SizeBytes)}
		}
	}
	// Last of the three ceilings, and the only one the caller cannot
	// clear by deciding their own staged uploads: it is the server's
	// disk. Checked after the quota so somebody who is simply over their
	// own allowance hears that instead.
	if err := l.checkStagingRoom(ctx, p.SizeBytes); err != nil {
		return UploadDTO{}, err
	}

	now := time.Now()
	u := wdb.Upload{
		ID:           "up-" + ulid.Make().String(),
		UserID:       uc.ID,
		FileName:     name,
		SizeBytes:    p.SizeBytes,
		MediaType:    p.MediaType,
		LibraryPID:   p.LibraryPID,
		BatchID:      p.BatchID,
		BatchPath:    p.BatchPath,
		SHA256:       strings.ToLower(p.SHA256),
		State:        uploadReceiving,
		Identify:     l.resolveIdentify(ctx, uc.ID, p.Identify),
		AcceptBest:   l.resolveAcceptBest(ctx, uc.ID, p.AcceptBest),
		CreatedAtNS:  now.UnixNano(),
		ReceivedAtNS: now.UnixNano(),
		ExpiresAtNS:  now.Add(l.uploadRetention).UnixNano(),
	}

	// The up-front exact-duplicate warning, when the caller sent the
	// hash: any cataloged file with identical bytes.
	if u.SHA256 != "" {
		if pid, ok := l.findContentDuplicate(ctx, u.SHA256); ok {
			u.DuplicatePID = pid
			u.DuplicateKind = "content"
		}
	}

	dir := filepath.Join(l.stagingDir, u.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return UploadDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	if err := l.db.InsertUpload(ctx, u); err != nil {
		return UploadDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	l.emitUserEvent(ctx, uc.ID, eventUpload, u.ID)
	return l.hydrateUploadDuplicate(ctx, uc, u), nil
}

// checkStagingRoom refuses a session the staging volume cannot hold.
//
// Free space alone is not the answer. It already reflects the bytes
// that landed, and says nothing about the bytes every session still
// receiving has been promised room for, so those are counted against it
// here - without them, a hundred sessions that each fit are each
// accepted and together overrun the volume.
//
// A platform that cannot answer, or a staging directory that has gone
// missing underneath the server, skips the check: refusing every upload
// on a number nobody could read is worse than the hole it closes.
func (l *Ingest) checkStagingRoom(ctx context.Context, size int64) error {
	// Absent in a Library built by hand rather than opened, which is how
	// several tests reach the surfaces around this one.
	if l.stagingFree == nil {
		return nil
	}
	free, ok := l.stagingFree(l.stagingDir)
	if !ok {
		return nil
	}
	since := time.Now().Add(-stagingReservationWindow).UnixNano()
	owed, err := l.db.UploadBytesOutstanding(ctx, since)
	if err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	if free-owed-size < stagingReserve {
		// The figures stay in the log. Free space on the host and the
		// bytes every other account has in flight are the operator's to
		// see, and answering them to any caller with an upload grant
		// makes this endpoint an oracle for both.
		l.log.Warn("refusing an upload for want of staging room",
			"free", free, "promised", owed, "reserve", stagingReserve, "needs", size)
		return &Error{Kind: KindStorageFull,
			Msg: "the server has no room to stage this upload"}
	}
	return nil
}

// findContentDuplicate resolves a byte-identical content hash to an
// existing item.
func (l *Ingest) findContentDuplicate(ctx context.Context, sha string) (string, bool) {
	// The catalog's content-hash index answers "do I already hold these
	// exact bytes" across the whole library, the strongest pre-transfer
	// signal. The store tags the hash with its algorithm ("sha256:" plus
	// hex), so the bare upload digest is prefixed to match. A single-file
	// CUE album returns one item per virtual track sharing the file; any
	// of them is a fair warning, so the first wins.
	if items, err := l.lib.ItemsByContentHash(ctx, "sha256:"+sha); err == nil && len(items) > 0 {
		return string(items[0].PID), true
	}
	// A byte-identical upload still in flight (received, not yet
	// cataloged) is caught by this server's own upload history, for as
	// long as the item it joined still has a file. The completion-time
	// essence check remains the real net: it survives a retag the content
	// hash does not.
	pid, ok, err := l.db.ContentDuplicateByHash(ctx, sha, uploadImported)
	if err != nil || !ok {
		return "", false
	}
	if !l.holdsFiles(ctx, model.PID(pid)) {
		return "", false
	}
	return pid, true
}

// holdsFiles reports whether an item still has a file: a delete takes
// the files and can leave the item behind, which no upload duplicates.
func (l *Ingest) holdsFiles(ctx context.Context, pid model.PID) bool {
	refs, err := l.lib.ItemFiles(ctx, pid)
	return err == nil && len(refs) > 0
}

// hydrateUploadDuplicate names the duplicate: its prefixed pid, title
// and artist for a caller who can see it, and nothing but the kind of
// match for one who cannot, since the match is catalog-wide.
func (l *Ingest) hydrateUploadDuplicate(ctx context.Context, uc *UserCtx, u wdb.Upload) UploadDTO {
	dto := uploadDTO(u)
	dto.Duplicate = l.duplicateFor(ctx, uc, u.DuplicatePID, u.DuplicateKind)
	dto.Idle = l.uploadIdle(u, time.Now())
	return dto
}

// uploadIdle is how long the server had gone without taking a byte for u
// at now, on its own clock: none while a chunk's bytes are arriving or its
// seal is running, otherwise the time since the last arrived, or since the
// session opened before any did. A client judges by this rather than by
// comparing a time of the server's with its own clock.
func (l *Ingest) uploadIdle(u wdb.Upload, now time.Time) time.Duration {
	if l.appendLocks.live(u.ID) {
		return 0
	}
	last := time.Unix(0, cmp.Or(u.ReceivedAtNS, u.CreatedAtNS))
	return max(now.Sub(last), 0)
}

// duplicateFor is the warning an upload's match carries for the caller:
// the item named only when the caller can see it.
func (l *Ingest) duplicateFor(ctx context.Context, uc *UserCtx, pid, kind string) *DuplicateDTO {
	if pid == "" {
		return nil
	}
	d := &DuplicateDTO{Kind: kind}
	if it, ok := l.itemInReach(ctx, uc, model.PID(pid)); ok {
		d.ItemPID, d.Title, d.Artist = itemAPIPID(it), it.Title, it.Artist
	}
	return d
}

// itemInReach reads the item a bare pid names when the caller may see
// it.
func (l *Ingest) itemInReach(ctx context.Context, uc *UserCtx, pid model.PID) (*model.ItemView, bool) {
	it, err := l.lib.Get(ctx, pid)
	if err != nil || !l.Grants.viewVisible(ctx, uc, it) || !l.Grants.allowedByContent(ctx, uc, it) {
		return nil, false
	}
	return it, true
}

// uploadForCaller loads a session the caller may touch.
func (l *Ingest) uploadForCaller(ctx context.Context, uc *UserCtx, id string) (wdb.Upload, error) {
	u, err := l.db.UploadByID(ctx, id)
	if errors.Is(err, wdb.ErrNotFound) {
		return wdb.Upload{}, errNotFound("no such upload")
	}
	if err != nil {
		return wdb.Upload{}, &Error{Kind: KindInternal, Err: err}
	}
	if u.UserID != uc.ID && !uc.Admin {
		return wdb.Upload{}, errNotFound("no such upload")
	}
	return u, nil
}

// GetUpload reads one session.
func (l *Ingest) GetUpload(ctx context.Context, uc *UserCtx, id string) (UploadDTO, error) {
	u, err := l.uploadForCaller(ctx, uc, id)
	if err != nil {
		return UploadDTO{}, err
	}
	return l.hydrateUploadDuplicate(ctx, uc, u), nil
}

// ListUploadsPage pages the caller's sessions (everyone's for
// administrators). The quota snapshot is always the caller's own; it
// rides the page because usage is volatile and the uploads screen
// refetches this listing anyway.
func (l *Ingest) ListUploadsPage(ctx context.Context, uc *UserCtx, cursor string, limit int) ([]UploadDTO, string, UploadQuotaDTO, error) {
	owner := uc.ID
	if uc.Admin {
		owner = ""
	}
	beforeNS, beforeID, err := decodeTimeCursor(cursor)
	if err != nil {
		return nil, "", UploadQuotaDTO{}, errInvalid("bad cursor")
	}
	rows, err := l.db.ListUploads(ctx, owner, beforeNS, beforeID, limit)
	if err != nil {
		return nil, "", UploadQuotaDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	used, err := l.db.UploadBytesInUse(ctx, uc.ID)
	if err != nil {
		return nil, "", UploadQuotaDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	quota := UploadQuotaDTO{BytesInUse: used, QuotaBytes: uc.UploadQuotaBytes}
	out := make([]UploadDTO, 0, len(rows))
	for _, r := range rows {
		out = append(out, l.hydrateUploadDuplicate(ctx, uc, r))
	}
	next := ""
	if len(rows) == limit {
		last := rows[len(rows)-1]
		next = encodeTimeCursor(last.CreatedAtNS, last.ID)
	}
	return out, next, quota, nil
}

// sessionLocks serializes work per key: an upload session's appends and
// seals, and a tool task's end steps (Tools.settleLocks). An entry lives
// only while a holder, waiter or seal references it, so nothing leaks, and
// a key never has two live locks. Keying by session confines a stalled
// client to its own session's later appends, and the API's idle bound on a
// chunk's body read ends the stall itself. A waiter leaves when its
// context ends.
type sessionLocks struct {
	mu      sync.Mutex
	entries map[string]*sessionLock
}

type sessionLock struct {
	refs int
	slot chan struct{}
	// reading is whether the turn's holder is reading a chunk's body:
	// the session is taking bytes now. sealing counts the seals working on
	// the session, which take no turn. Both are guarded by sessionLocks.mu.
	reading bool
	sealing int
}

// ref takes a reference on id's entry, making the entry if there is none.
func (s *sessionLocks) ref(id string) *sessionLock {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[id]
	if e == nil {
		if s.entries == nil {
			s.entries = map[string]*sessionLock{}
		}
		e = &sessionLock{slot: make(chan struct{}, 1)}
		s.entries[id] = e
	}
	e.refs++
	return e
}

func (s *sessionLocks) acquire(ctx context.Context, id string) (release func(), err error) {
	e := s.ref(id)
	select {
	case e.slot <- struct{}{}:
		return func() {
			<-e.slot
			s.unref(id, e)
		}, nil
	case <-ctx.Done():
		s.unref(id, e)
		return nil, ctx.Err()
	}
}

func (s *sessionLocks) unref(id string, e *sessionLock) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.refs--; e.refs == 0 {
		delete(s.entries, id)
	}
}

// read marks whether the holder of id's turn is reading a chunk's body.
func (s *sessionLocks) read(id string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[id]; e != nil {
		e.reading = on
	}
}

// seal marks id as being sealed until the returned func is called. A seal
// takes no turn, so it holds no append up: it only keeps the session from
// reading as idle while the work, which takes no bytes, runs.
func (s *sessionLocks) seal(id string) (done func()) {
	e := s.ref(id)
	s.mu.Lock()
	e.sealing++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		e.sealing--
		s.mu.Unlock()
		s.unref(id, e)
	}
}

// live reports whether id is at work now: a chunk's body is being read, or
// a seal is running.
func (s *sessionLocks) live(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[id]
	return e != nil && (e.reading || e.sealing > 0)
}

// landingReader notes when a read of a chunk's body last brought bytes.
type landingReader struct {
	r      io.Reader
	lastNS int64
}

func (r *landingReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.lastNS = time.Now().UnixNano()
	}
	return n, err
}

// AppendUploadData writes one chunk at offset, which must equal the
// session's received byte count.
func (l *Ingest) AppendUploadData(ctx context.Context, uc *UserCtx, id string, offset int64, body io.Reader) (UploadDTO, error) {
	// The read, the compare, the write and the advance are one turn per
	// session; the advance's own compare-and-set backstops it.
	release, err := l.appendLocks.acquire(ctx, id)
	if err != nil {
		return UploadDTO{}, err
	}
	defer release()
	u, err := l.uploadForCaller(ctx, uc, id)
	if err != nil {
		return UploadDTO{}, err
	}
	if u.State != uploadReceiving {
		return UploadDTO{}, &Error{Kind: KindConflict, Msg: "the upload is no longer receiving bytes"}
	}
	if offset != u.ReceivedBytes {
		return UploadDTO{}, &Error{Kind: KindConflict, Msg: fmt.Sprintf(
			"offset %d does not match the %d bytes received; resume there", offset, u.ReceivedBytes)}
	}
	if u.ReceivedBytes == u.SizeBytes {
		// Every byte is here, and a complete that went away may already
		// have promoted them: nothing on disk is this write's to touch, or
		// a stray part would be taken for the upload.
		if n, _ := io.Copy(io.Discard, io.LimitReader(body, 1)); n > 0 {
			return UploadDTO{}, errInvalid("more bytes than the declared size")
		}
		return l.hydrateUploadDuplicate(ctx, uc, u), nil
	}
	part := l.uploadPartPath(u)
	// Only the first write makes the part; a later one finding it gone
	// has nothing to append to.
	flags := os.O_WRONLY
	if offset == 0 {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(part, flags, 0o644)
	if errors.Is(err, fs.ErrNotExist) {
		return UploadDTO{}, &Error{Kind: KindConflict, Msg: "the bytes received so far are gone; start the upload again"}
	}
	if err != nil {
		return UploadDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return UploadDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	remaining := u.SizeBytes - u.ReceivedBytes
	// Two bounds, and reading one byte past whichever binds first is how
	// they are told apart from a body that fits. The chunk cap is the
	// contract's promise about a single request; the remainder is this
	// session's own. Nothing is read past either, so a client streaming
	// an endless body gets one chunk's worth of disk and a refusal.
	limit := min(remaining, MaxUploadChunk)
	// Bytes that arrive count as the session taking them, kept or not: a
	// chunk that fails late was still being sent, and its retry follows.
	// The session reads as taking them until that is on its row, so a read
	// between the last byte and the stamp does not see the stamp before.
	landed := &landingReader{r: body}
	stored := false
	l.appendLocks.read(id, true)
	defer func() {
		if !stored && landed.lastNS != 0 {
			if err := l.db.TouchUploadReceived(context.WithoutCancel(ctx), u.ID, landed.lastNS); err != nil {
				l.log.Warn("recording an upload's arrived bytes", "upload", u.ID, "err", err)
			}
		}
		l.appendLocks.read(id, false)
	}()
	n, err := io.Copy(f, io.LimitReader(landed, limit+1))
	if l.bodyReadHook != nil {
		l.bodyReadHook()
	}
	if err != nil {
		return UploadDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	if n > limit {
		// The over-length bytes already hit disk at this offset; truncate back
		// to the last good length so a corrected retry cannot leave a stray
		// trailing byte past the declared size.
		if terr := f.Truncate(offset); terr != nil {
			l.log.Warn("truncating over-length upload chunk", "upload", u.ID, "err", terr)
		}
		if limit < remaining {
			return UploadDTO{}, errInvalid(fmt.Sprintf(
				"a chunk may carry at most %d bytes; resume at this offset with a shorter one",
				MaxUploadChunk))
		}
		return UploadDTO{}, errInvalid("more bytes than the declared size")
	}
	if err := f.Sync(); err != nil {
		return UploadDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	at := time.Now().UnixNano()
	moved, err := l.db.AdvanceUploadReceived(ctx, u.ID, offset, offset+n, at)
	if err != nil {
		return UploadDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	if !moved {
		// Lost to a writer the lock does not cover: a discard or the
		// expiry sweep.
		cur, err := l.uploadForCaller(ctx, uc, id)
		if err != nil {
			return UploadDTO{}, err
		}
		if cur.State != uploadReceiving {
			return UploadDTO{}, &Error{Kind: KindConflict, Msg: "the upload is no longer receiving bytes"}
		}
		return UploadDTO{}, &Error{Kind: KindConflict, Msg: fmt.Sprintf(
			"offset %d does not match the %d bytes received; resume there", offset, cur.ReceivedBytes)}
	}
	stored = true
	u.ReceivedBytes += n
	u.ReceivedAtNS = at
	return l.hydrateUploadDuplicate(ctx, uc, u), nil
}

func (l *Ingest) uploadPartPath(u wdb.Upload) string {
	return filepath.Join(l.stagingDir, u.ID, u.FileName+".part")
}

func (l *Ingest) uploadFinalPath(u wdb.Upload) string {
	return filepath.Join(l.stagingDir, u.ID, u.FileName)
}

// ErrUnreadableUpload marks a completed upload whose bytes do not read
// as audio: a damaged file, not a format the server refuses.
var ErrUnreadableUpload = errors.New("upload does not read as audio")

// ErrChecksumMismatch marks a completed upload whose bytes do not match
// the SHA-256 it declared, a refusal that ended its session.
var ErrChecksumMismatch = errors.New("upload checksum mismatch")

// unreadableUpload reports whether a parse refusal is about the bytes,
// which no retry mends, rather than a request that went away or a disk
// that did not answer.
func unreadableUpload(ctx context.Context, err error) bool {
	var pathErr *fs.PathError
	return ctx.Err() == nil && !errors.Is(err, context.Canceled) &&
		!errors.Is(err, context.DeadlineExceeded) && !errors.As(err, &pathErr)
}

// releaseDeadSession ends a session whose bytes no retry can mend, so
// it stops holding quota: its staging goes, then its row. Staging that
// will not go keeps the row, expired, for the janitor to try again: the
// row is all that would ever find those bytes. A failure is logged; the
// refusal the caller gets stands either way.
func (l *Ingest) releaseDeadSession(ctx context.Context, uc *UserCtx, u wdb.Upload) {
	ctx = context.WithoutCancel(ctx)
	if err := os.RemoveAll(filepath.Join(l.stagingDir, u.ID)); err != nil {
		l.log.Warn("releasing an unreadable upload's staging", "upload", u.ID, "err", err)
		u.ExpiresAtNS = time.Now().UnixNano()
		if err := l.db.UpdateUpload(ctx, u); err != nil {
			l.log.Warn("leaving an unreadable upload to the janitor", "upload", u.ID, "err", err)
		}
	} else if err := l.db.DeleteUpload(ctx, u.ID); err != nil && !errors.Is(err, wdb.ErrNotFound) {
		l.log.Warn("releasing an unreadable upload", "upload", u.ID, "err", err)
	}
	l.emitUserEvent(ctx, uc.ID, eventUpload, u.ID)
}

// CompleteUpload verifies the staged bytes, promotes them to their
// final staging name (crash-safe), runs the duplicate checks, and
// opens the review entry the identify pipeline fills.
func (l *Ingest) CompleteUpload(ctx context.Context, uc *UserCtx, id string) (UploadDTO, error) {
	// One at a time per session, and the row read inside the turn: a
	// second complete arriving mid-import would find the bytes already
	// promoted.
	if _, busy := l.completing.LoadOrStore(id, struct{}{}); busy {
		return UploadDTO{}, &Error{Kind: KindConflict, Msg: "the upload is still being completed; ask again shortly"}
	}
	defer l.completing.Delete(id)
	u, err := l.uploadForCaller(ctx, uc, id)
	if err != nil {
		return UploadDTO{}, err
	}
	switch u.State {
	case uploadReceiving:
	case uploadStaged:
		// Idempotent: a retried complete answers the same session.
		return l.hydrateUploadDuplicate(ctx, uc, u), nil
	default:
		return UploadDTO{}, &Error{Kind: KindConflict, Msg: "the upload is already decided"}
	}
	if u.ReceivedBytes != u.SizeBytes {
		return UploadDTO{}, &Error{Kind: KindConflict, Msg: fmt.Sprintf(
			"%d of %d bytes received; the upload is incomplete", u.ReceivedBytes, u.SizeBytes)}
	}
	// The seal can outlast the time a session may go quiet, with no bytes
	// arriving to show for it.
	defer l.appendLocks.seal(id)()
	part, final := l.uploadPartPath(u), l.uploadFinalPath(u)
	// A complete that went away after promoting the file (a crash, or a
	// request its client gave up on mid-import) left only the final
	// copy, its bytes already checked: this one carries on from it.
	promoted := false
	if _, err := os.Stat(part); errors.Is(err, fs.ErrNotExist) {
		_, err := os.Stat(final)
		promoted = err == nil
	}
	if u.SHA256 != "" && !promoted {
		sum, err := fileSHA256(part)
		if err != nil {
			return UploadDTO{}, &Error{Kind: KindInternal, Err: err}
		}
		if sum != u.SHA256 {
			l.releaseDeadSession(ctx, uc, u)
			return UploadDTO{}, &Error{Kind: KindConflict, Err: ErrChecksumMismatch,
				Msg: "the received bytes do not match the declared SHA-256; send the file again"}
		}
	}
	// The audio must at least parse; garbage fails here, not at import.
	src := part
	if promoted {
		src = final
	}
	doc, err := waxlabel.ParseFile(ctx, src)
	if err != nil {
		if !unreadableUpload(ctx, err) {
			return UploadDTO{}, &Error{Kind: KindInternal, Err: err}
		}
		l.releaseDeadSession(ctx, uc, u)
		return UploadDTO{}, &Error{Kind: KindFormat, Msg: "the file does not read as audio", Err: ErrUnreadableUpload}
	}
	if !promoted {
		if err := os.Rename(part, final); err != nil {
			return UploadDTO{}, &Error{Kind: KindInternal, Err: err}
		}
		if dir, err := os.Open(filepath.Dir(final)); err == nil {
			_ = dir.Sync()
			dir.Close()
		}
	}
	// From here the session settles even if its caller hangs up: a
	// promoted file with no staged row is what the carry-on above has
	// to mend. A server stopping still stops it.
	ctx, cancel := l.untilShutdown(ctx)
	defer cancel()
	u.State = uploadStaged
	u.StagingPath = final

	// Duplicate checks: exact essence through the import planner, then
	// an acoustic fingerprint resolve when the tooling is present. An
	// essence check that ran answers for the bytes that arrived, over the
	// warning the session opened with, whose item may have gone since;
	// one that could not run leaves that warning standing.
	tags := flatTags(doc)
	kind, _ := kindForMediaType(u.MediaType)
	// No SourceType: an upload knows the bytes arrived, not where they
	// came from, and a standing origin is left alone rather than claimed
	// as manual.
	res, err := l.planUnit(ctx, []waxbin.AcquiredFile{{Path: final}}, kind, waxbin.AcquiredMeta{
		Copy: true, DupPolicy: model.DupAllow,
	})
	if err == nil && len(res.Files) == 1 {
		u.DuplicatePID, u.DuplicateKind = "", ""
		if pid := res.Files[0].AlreadyPresentPID; pid != "" {
			u.DuplicatePID = string(pid)
			u.DuplicateKind = "content"
		}
	}
	// The file's own length, which fpcalc's whole seconds only stand in
	// for when the parse could not say.
	length := doc.Properties().Duration()
	fp, rawFP, fpSecs := l.fingerprintFile(ctx, final, length)
	durMS := cmp.Or(length.Milliseconds(), int64(fpSecs)*1000)
	if u.DuplicatePID == "" {
		ref := model.PortableRef{
			Kind:       kind,
			Artist:     firstNonEmpty(tags["ARTIST"], tags["ALBUMARTIST"]),
			Title:      tags["TITLE"],
			Album:      tags["ALBUM"],
			DurationMS: durMS,
		}
		// A recording id names one track. A book's release id is every
		// part's, so it cannot tell a part the book holds from one that
		// would join it; a book's file goes by the other rungs.
		if kind != model.KindBook {
			ref.MBID = doc.Fields().MusicBrainz.RecordingID
		}
		if len(rawFP) > 0 {
			ref.Fingerprint, ref.FingerprintAlgo = fingerprint.Pack(rawFP), fingerprint.ChromaprintAlgoVersion
		}
		if it, rung, err := l.lib.ResolveRef(ctx, ref); err == nil && it != nil && l.holdsFiles(ctx, it.PID) {
			switch rung {
			case model.MatchStrongID:
				u.DuplicatePID, u.DuplicateKind = string(it.PID), "id"
			case model.MatchFingerprint:
				u.DuplicatePID, u.DuplicateKind = string(it.PID), "fingerprint"
			case model.MatchDescriptive:
				u.DuplicatePID, u.DuplicateKind = string(it.PID), "name"
			}
		}
	}

	track := reviewTrackDoc{
		Path:        final,
		Title:       firstNonEmpty(tags["TITLE"], strings.TrimSuffix(u.FileName, filepath.Ext(u.FileName))),
		Artist:      stagedArtist(tags),
		TrackNo:     match.ParseOrdinal(tags["TRACKNUMBER"]),
		DiscNo:      match.ParseOrdinal(tags["DISCNUMBER"]),
		DurationMS:  durMS,
		Tags:        tags,
		Fingerprint: fp,
	}
	if u.BatchID != "" {
		// A batch member defers entry opening to the batch finalize,
		// persisting the built document instead. The conditional write
		// races finalize correctly under either ordering: it lands only
		// while the batch is open (finalize's gather then covers the
		// member), and a batch closed mid-work affects zero rows, so
		// the member falls through to the per-file path below -
		// exactly one review entry either way.
		staged, err := l.db.StageBatchMember(ctx, u, marshalJSON(track))
		if err != nil {
			return UploadDTO{}, &Error{Kind: KindInternal, Err: err}
		}
		if staged {
			l.emitUserEvent(ctx, uc.ID, eventUpload, u.ID)
			return l.hydrateUploadDuplicate(ctx, uc, u), nil
		}
	}
	entry := wdb.ReviewEntry{
		Kind:       reviewKindImport,
		MediaType:  u.MediaType,
		Origin:     reviewOriginUpload,
		LibraryPID: u.LibraryPID,
		UploadedBy: u.UserID,
		Title:      firstNonEmpty(tags["ALBUM"], track.Title),
		Artist:     firstNonEmpty(tags["ALBUMARTIST"], tags["ARTIST"]),
	}
	entryID, err := l.openReviewEntry(ctx, entry, reviewPayload{Tracks: []reviewTrackDoc{track}, AcceptBest: u.AcceptBest}, u.Identify)
	if err != nil {
		return UploadDTO{}, err
	}
	u.ReviewEntryID = entryID
	if err := l.db.UpdateUpload(ctx, u); err != nil {
		return UploadDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	if !u.Identify {
		// The session is linked, so settling can find it. This rewrites
		// the row (staged -> imported), which is why the answer is read
		// back rather than built from the copy above.
		// On procCtx, as batch finalize is: a client hanging up mid-copy
		// must not leave half an import behind.
		l.importDeclinedEntry(l.procCtx, entryID)
		if fresh, ferr := l.db.UploadByID(ctx, u.ID); ferr == nil {
			u = fresh
		}
	}
	l.emitUserEvent(ctx, uc.ID, eventUpload, u.ID)
	return l.hydrateUploadDuplicate(ctx, uc, u), nil
}

// DeleteUpload abandons a session and reclaims its staged bytes. It
// waits for neither a complete of the session, nor a decision of its
// entry, nor a finalize of its batch: each, finishing after, would open
// or record what is gone.
func (l *Ingest) DeleteUpload(ctx context.Context, uc *UserCtx, id string) error {
	u, err := l.uploadForCaller(ctx, uc, id)
	if err != nil {
		return err
	}
	if l.discardReadHook != nil {
		l.discardReadHook()
	}
	if _, busy := l.completing.LoadOrStore(id, struct{}{}); busy {
		return &Error{Kind: KindConflict, Msg: "the upload is still being completed; ask again shortly"}
	}
	defer l.completing.Delete(id)
	if u.BatchID != "" {
		l.batchFinalizeMu.Lock()
		defer l.batchFinalizeMu.Unlock()
	}
	u, release, err := l.holdSession(ctx, func(ctx context.Context) (wdb.Upload, error) {
		return l.uploadForCaller(ctx, uc, id)
	})
	if err != nil {
		return err
	}
	defer release()
	if u.State == uploadImported {
		return &Error{Kind: KindConflict, Msg: "the upload already entered the library; delete the item there"}
	}
	if l.pendingEntryHasLanded(ctx, u.ReviewEntryID) {
		return &Error{Kind: KindConflict,
			Msg: "part of this upload's review unit is already in the library; retry the decision or discard the entry, or delete the imported items first"}
	}
	if err := mayDiscard(uc, []wdb.Upload{u}); err != nil {
		return err
	}
	if u.State == uploadStaged && u.ExpiresAtNS == 0 {
		// Its entry closes with it, and nothing would reclaim the others.
		rows, err := l.db.ListUploadsByReviewEntry(ctx, u.ReviewEntryID)
		if err != nil {
			return &Error{Kind: KindInternal, Err: err}
		}
		if slices.ContainsFunc(rows, func(o wdb.Upload) bool { return o.ID != u.ID && o.State == uploadStaged }) {
			return &Error{Kind: KindConflict,
				Msg:    "this file went back to review with others of its entry; decide on the entry or discard it in Review",
				Params: map[string]string{"reason": "waits-together"}}
		}
	}
	if err := os.RemoveAll(filepath.Join(l.stagingDir, u.ID)); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	l.discardStagedEntry(ctx, u.ReviewEntryID, uc.ID)
	if err := l.db.DeleteUpload(ctx, id); err != nil && !errors.Is(err, wdb.ErrNotFound) {
		return &Error{Kind: KindInternal, Err: err}
	}
	l.emitUserEvent(ctx, uc.ID, eventUpload, id)
	return nil
}

// holdSession reads a session whose complete the caller holds off and
// claims the entry it names, reading it again under the claim: what a
// complete, a decision or a link made before stands. An entry a change
// still holds, or one linked between the two reads, is busy.
func (l *Ingest) holdSession(ctx context.Context, read func(context.Context) (wdb.Upload, error)) (wdb.Upload, func(), error) {
	u, err := read(ctx)
	if err != nil || u.ReviewEntryID == "" {
		return u, func() {}, err
	}
	release, ok := l.claimEntry(u.ReviewEntryID)
	if !ok {
		return u, nil, errEntryBusy()
	}
	again, err := read(ctx)
	if err == nil && again.ReviewEntryID != u.ReviewEntryID {
		err = errEntryBusy()
	}
	if err != nil {
		release()
		return again, nil, err
	}
	return again, release, nil
}

// applyImport applies a unit's planned import.
func (l *Ingest) applyImport(ctx context.Context, plan *inbox.Plan) (*inbox.Report, error) {
	if l.applyImportHook != nil {
		return l.applyImportHook(ctx, plan)
	}
	return l.lib.ApplyImport(ctx, plan)
}

// planUnit plans staged files as one import, hashing each file's audio.
func (l *Ingest) planUnit(ctx context.Context, files []waxbin.AcquiredFile, kind model.Kind, meta waxbin.AcquiredMeta) (*waxbin.AcquiredUnitResult, error) {
	if l.planUnitHook != nil {
		return l.planUnitHook(ctx, files, kind, meta)
	}
	return l.lib.ImportAcquiredUnit(ctx, files, kind, meta)
}

// acquiredFiles is how the catalog is handed the staged files docs[rest]
// of an entry, in that order. A download's picture stands in for a
// cover, an upload's is the file's own. Each file records the address it
// was downloaded from, its id coming from its own tags, and lies by the
// names a decision gives it, by index, where it does.
func acquiredFiles(docs []reviewTrackDoc, rest []int, names map[int]decisionNames) []waxbin.AcquiredFile {
	files := make([]waxbin.AcquiredFile, len(rest))
	for j, i := range rest {
		doc := &docs[i]
		files[j].Path, files[j].PlaceholderCover, files[j].SourceURL = doc.Path, doc.SourceType != "", doc.SourceURL
		if n, named := names[i]; named {
			files[j].Place = n.place()
		}
	}
	return files
}

// acquiredFront reads the front staged files would give their unit.
func (l *Ingest) acquiredFront(ctx context.Context, files []waxbin.AcquiredFile, kind model.Kind, meta waxbin.AcquiredMeta) (*waxbin.AcquiredFront, error) {
	if l.acquiredFrontHook != nil {
		return l.acquiredFrontHook(ctx, files, kind, meta)
	}
	return l.lib.AcquiredUnitFront(ctx, files, kind, meta)
}

// heldFile is a staged file whose audio the library holds, or will once
// the unit lands, right where it would go.
type heldFile struct {
	doc     int
	holder  model.PID
	essence string
}

// importEntryFiles moves an import entry's staged files into the
// library as one planned unit and fills in the resulting item pids. A
// unit the plan refuses any file of moves nothing. A file that fails to
// enter the library keeps its staged bytes and session, whatever did
// import is settled and persisted on the entry, and the returned error
// carries the import's own reason - so the caller leaves the decision
// unmade and it can be retried once the cause is fixed. A refusal names
// the item holding a place only to a decider who may see it, and to none
// for an import nobody decides. What the files that landed said stays on
// the entry for the next try. names is what the decision calls the files, by
// index, which lie by that; the others lie by their own tags.
func (l *Ingest) importEntryFiles(ctx context.Context, readers decisionReaders, entry *wdb.ReviewEntry, payload *reviewPayload, names map[int]decisionNames) ([]decisionWarning, error) {
	uc := readers.decider
	var warnings []decisionWarning
	var failures, unwritable []string
	// A part held only with its book says nothing of its own: it waits
	// for a part refused on its own, whose words say what to fix.
	var heldWithBook []string
	refuse := func(name string, code inbox.HoldCode, reason string, occ *inbox.Occupant) {
		words := l.refusalWords(ctx, uc, name, code, reason, occ)
		if code == inbox.HoldBook {
			heldWithBook = append(heldWithBook, words)
		} else {
			failures = append(failures, words)
		}
	}
	refusals := func() []string {
		if len(failures) > 0 {
			return failures
		}
		return heldWithBook
	}
	// Staging path -> what landed, for every file that entered the
	// library (a zero value when the imported item did not resolve).
	// Settling keys on membership, and a failed decide persists the
	// pids that did land: staged copies are moved rather than copied,
	// so a retry must skip them or it would re-import files that are no
	// longer staged. The essence rides along because the resolve step
	// is the only place that knows it, and the playlist-sync map keeps
	// it for its self-heal.
	imported := map[string]importedFile{}
	// What landed is recorded even when a server stop cuts the decide
	// short: its staged copies have moved, so an entry that forgot them
	// could never be retried.
	record := context.WithoutCancel(ctx)
	fail := func(err error) ([]decisionWarning, error) {
		payload.LandedWarnings = addKept(payload.LandedWarnings, warnings)
		l.persistDecideProgress(record, entry, payload)
		l.settleImportedUploads(record, entry, payload.Tracks, imported)
		return warnings, err
	}
	// What an earlier attempt created is this entry's own, as is what it was
	// before an undo (wasOwn): a retried decide lands the rest of a book onto it.
	owned := map[string]bool{}
	var rest []int
	for i, doc := range payload.Tracks {
		if doc.PID == "" && !doc.Imported && !doc.Held {
			rest = append(rest, i)
			if doc.Was != "" && !owned[doc.Was] {
				own, err := l.wasOwn(ctx, entry.ID, doc.Was)
				if err != nil {
					return warnings, err
				}
				owned[doc.Was] = own
			}
			continue
		}
		if doc.PID != "" && !doc.heldBefore() {
			owned[doc.PID] = true
		}
		// Already in the library.
		imported[doc.Path] = importedFile{pid: doc.PID, joined: doc.heldBefore()}
	}
	if len(rest) == 0 {
		l.landArt(record, entry, payload, false)
		l.settleImportedUploads(ctx, entry, payload.Tracks, imported)
		return warnings, nil
	}
	kind, _ := kindForMediaType(entry.MediaType)
	files := acquiredFiles(payload.Tracks, rest, names)
	// An entry's files all came one way: uploaded, or from one source.
	meta := waxbin.AcquiredMeta{SourceType: payload.Tracks[rest[0]].SourceType, Copy: false, DupPolicy: model.DupAllow}
	var book *bookUnit
	if kind == model.KindBook {
		// A book downloaded from a list records the list, whose id
		// rides with its address so the row never pairs the list with
		// a chapter's id.
		meta.SourceURL, meta.SourceID = payload.ListURL, payload.ListID
		book = l.fileBookUnit(ctx, entry, payload, rest, files, &meta)
	}
	res, err := l.planUnit(ctx, files, kind, meta)
	if err == nil && kind == model.KindBook {
		switch pid, places, later := l.resentBook(ctx, res.Plan, payload.Tracks, rest); {
		case pid != "":
			// Each file keeps its place, one held for a part's place takes
			// that part's, one its tags number the place the plan read
			// from them, and the book keeps its count.
			placeByPlan(files, res.Plan, places)
			meta.Book = &waxbin.AcquiredBook{PID: pid, Encodings: true}
			if book != nil {
				// The files name the count the book holds, not the batch's.
				book.total = max(book.total, l.lastPart(ctx, pid))
			}
			res, err = l.planUnit(ctx, files, kind, meta)
		case later && book != nil && book.given:
			book.unplace(files, &meta)
			res, err = l.planUnit(ctx, files, kind, meta)
		}
	}
	own := itemPIDs(ownTracks(payload))
	// Off an emptied album first, then off a place something else has.
	for try := 0; err == nil && try < 2 && l.yieldPlaces(ctx, res.Plan, files, own); try++ {
		res, err = l.planUnit(ctx, files, kind, meta)
	}
	if err != nil {
		// A file the planner refuses is this unit's failure; anything
		// else (no library to place it, a read that failed) is the
		// planner's own, answered as what it is.
		if out := classify(err); KindOf(out) != KindConflict {
			return fail(out)
		}
		return fail(&Error{Kind: KindConflict, Msg: l.failureWords(cmp.Or(waxDetail(err), err.Error()))})
	}
	if res.Plan == nil {
		return fail(&Error{Kind: KindConflict, Msg: "the import planner produced nothing"})
	}
	bySrc := actionsBySrc(res.Plan)
	// Actions come in landing order, so a file finds its own by path.
	actionOf := func(doc *reviewTrackDoc) *inbox.Action {
		return bySrc[stagedSrc(doc.Path)]
	}
	// The unit lands whole or not at all: before anything moves, any
	// file the plan refuses stops it, but one whose audio stands where
	// it would go, which adds nothing.
	var held []heldFile
	for _, i := range rest {
		doc := &payload.Tracks[i]
		name := filepath.Base(doc.Path)
		a := actionOf(doc)
		switch {
		case a == nil:
			failures = append(failures, name+": the import produced nothing")
		case a.Outcome == inbox.OutcomeImport:
		default:
			holder := l.heldWhereItGoes(ctx, a)
			if holder == "" && !claimedBySameAudio(a, bySrc) {
				refuse(name, a.Code, a.Reason, a.Occupant)
				continue
			}
			held = append(held, heldFile{doc: i, holder: holder, essence: a.Essence})
		}
	}
	if words := refusals(); len(words) > 0 {
		return fail(&Error{Kind: KindConflict, Msg: failuresMessage(words)})
	}
	for _, h := range held {
		// Settling removes the staged copy, granting nothing.
		doc := &payload.Tracks[h.doc]
		doc.Held = true
		imported[doc.Path] = importedFile{pid: string(h.holder), essence: h.essence, joined: true}
		warnings = append(warnings, everyones(heldWords(filepath.Base(doc.Path))))
	}
	if res.Plan.Importable() > 0 {
		if book != nil {
			l.stampBookUnit(ctx, payload, rest, book, actionOf)
		}
		for j, i := range rest {
			if doc := &payload.Tracks[i]; !doc.Held {
				a := actionOf(doc)
				doc.Essence, doc.Dst, doc.Beside = a.Essence, a.Dst, nil
				if files[j].Place != nil && a.AlbumPID != "" && l.hasSongs(ctx, a.AlbumPID, own) {
					doc.Beside = &albumNames{Release: names[i].release, Title: a.AlbumTitle, Artist: a.AlbumArtist, Year: a.AlbumYear, Compilation: a.AlbumCompilation}
				}
			}
		}
		if err := l.noteTracks(record, entry.ID, payload.Tracks); err != nil {
			return fail(err)
		}
		defer l.Roots.holdWatcher()()
		report, applyErr := l.applyImport(ctx, res.Plan)
		if report == nil {
			report = &inbox.Report{}
		}
		landed := make(map[string]*inbox.FileOutcome, len(report.Files))
		var curator *UserCtx
		curatorRead := false
		for k := range report.Files {
			f := &report.Files[k]
			landed[f.Path] = f
			// What this import made is the entry's own too, so a book's
			// later parts that join it join nothing the library held, and
			// so is an item it brought back that it takes back.
			if f.ItemPID == "" {
				continue
			}
			switch f.Verdict {
			case scan.VerdictCreated:
				owned[string(f.ItemPID)] = true
			case scan.VerdictRevived:
				if !curatorRead {
					curator, curatorRead = l.importCurator(ctx, uc, entry), true
				}
				if !owned[string(f.ItemPID)] && l.takesBack(ctx, curator, kind, f.ItemPID) {
					owned[string(f.ItemPID)] = true
				}
			}
		}
		holds := make(map[string]*inbox.Held, len(report.Holds))
		for k := range report.Holds {
			holds[report.Holds[k].Src] = &report.Holds[k]
		}
		errored := make(map[string]string, len(report.Failures))
		for _, f := range report.Failures {
			errored[f.Src] = f.Err
		}
		readOnly := false
		for _, i := range rest {
			doc := &payload.Tracks[i]
			a := actionOf(doc)
			if doc.Held || a == nil || a.Outcome != inbox.OutcomeImport {
				continue
			}
			name := filepath.Base(doc.Path)
			f := landed[a.Dst]
			if f == nil {
				switch h, why := holds[a.Src], errored[a.Src]; {
				case h != nil && h.Code == inbox.HoldReadOnlyLibrary:
					readOnly = true
				case h != nil:
					refuse(name, h.Code, h.Reason, h.Occupant)
				case why != "":
					if cause := l.Roots.storageRefused(why); cause != "" {
						unwritable = append(unwritable, errStorageUnwritableFor(name, cause).Msg)
					} else {
						failures = append(failures, name+": "+l.failureWords(why))
					}
				case applyErr == nil:
					failures = append(failures, name+": the import produced nothing")
				}
				continue
			}
			doc.Imported, doc.FilePID, doc.Rip = true, string(f.FilePID), f.ItemPID == ""
			// Until the item resolves the file grants nothing.
			imported[doc.Path] = importedFile{joined: true}
			out, err := l.landedItem(ctx, a, f, owned)
			if err != nil {
				warnings = append(warnings, l.errorWarning(readers, name+": imported but not yet resolvable: ", err))
				continue
			}
			doc.PID, doc.Joined, doc.Revived = out.pid, out.joined, f.Verdict == scan.VerdictRevived
			imported[doc.Path] = out
			if out.joined {
				switch {
				case doc.Revived:
					warnings = append(warnings, noted(revivedWords(name)))
				case kind == model.KindBook && a.Alternate && !l.copiesItsPart(ctx, a, f.Verdict, model.PID(out.pid)):
					// Another encoding of a book's part, whichever codec.
					warnings = append(warnings, noted(l.encodingWords(ctx, uc, name, f.Verdict, a.Position, model.PID(out.pid))))
				case kind == model.KindBook && !a.Alternate && f.Verdict == scan.VerdictJoined:
					// A part of its own, added to a book the library held.
					title, at := l.bookPlaceWords(ctx, uc, a.Position, model.PID(out.pid))
					if at == "" {
						warnings = append(warnings, noted(name+": added to "+title))
					} else {
						warnings = append(warnings, noted(name+": added to "+title+" as "+at))
					}
				default:
					warnings = append(warnings, noted(name+": already in the library; added to the item that holds it, which keeps its details"))
				}
				continue
			}
			owned[out.pid] = true
		}
		if applyErr != nil {
			if cause := l.Roots.storageRefused(applyErr.Error()); cause != "" {
				return fail(errStorageUnwritable(cause))
			}
			// Another job holding the file-mutation scope clears on its
			// own: catalog-busy, not a conflict to fix.
			return fail(classifyMutation(applyErr))
		}
		if readOnly {
			// Flagged since the plan.
			return fail(errReadOnly("this library"))
		}
	}
	// A folder that refused a file is said first: it is the operator's
	// to fix, and the other failures may be its echo.
	words := refusals()
	if len(unwritable) > 0 {
		return fail(&Error{Kind: KindStorageUnwritable, Msg: failuresMessage(append(unwritable, words...))})
	}
	if len(words) > 0 {
		return fail(&Error{Kind: KindConflict, Msg: failuresMessage(words)})
	}
	// The caller records the decision, which a stop can cut short too.
	payload.LandedWarnings = addKept(payload.LandedWarnings, warnings)
	l.landArt(record, entry, payload, true)
	l.settleImportedUploads(record, entry, payload.Tracks, imported)
	return warnings, nil
}

// noteTracks stores a pending entry's tracks ahead of the import that moves
// them, so one a stop cuts short can still tell which landed. An identify
// run's result written meanwhile stands.
func (l *Ingest) noteTracks(ctx context.Context, entryID string, tracks []reviewTrackDoc) error {
	for range 3 {
		now, err := l.db.ReviewEntryByID(ctx, entryID)
		if err != nil {
			return &Error{Kind: KindInternal, Err: err}
		}
		var p reviewPayload
		if err := json.Unmarshal([]byte(now.Payload), &p); err != nil {
			return &Error{Kind: KindInternal, Err: err}
		}
		for i, was := range p.Tracks {
			if tracks[i].Fingerprint == "" {
				tracks[i].Fingerprint = was.Fingerprint
			}
		}
		p.Tracks = tracks
		if ok, err := l.db.SwapReviewPayload(ctx, entryID, now.Payload, marshalJSON(p)); err != nil {
			return &Error{Kind: KindInternal, Err: err}
		} else if ok {
			return nil
		}
	}
	return errEntryBusy()
}

// landArt points an import's art at what its whole unit landed as and
// records it with the landed files, letting the staged picture go once
// the row no longer names it. With nothing newly moved, a reference
// already right writes nothing.
func (l *Ingest) landArt(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload, moved bool) {
	was := entry.ArtRef
	entry.ArtRef = landedArtRef(entry, payload)
	if !moved && entry.ArtRef == was {
		return
	}
	if l.storeLanded(ctx, entry, payload) {
		l.dropRendition(entry.ID)
	}
}

// hasSongs reports whether an album has a song in the library besides own. One whose
// songs all left keeps its row, called after what the last of them read.
func (l *Ingest) hasSongs(ctx context.Context, album model.PID, own []model.PID) bool {
	songs, err := l.everyoneOn(ctx, model.MergeAlbum, album)
	if err != nil {
		l.log.Warn("reading the album an import lies on", "album", album, "err", err)
	}
	return slices.ContainsFunc(songs, func(it *model.ItemView) bool { return !archived(it) && !slices.Contains(own, it.PID) })
}

// yieldPlaces takes its names off each file whose place by them something else
// takes, and the release off each that led to an album with no song but own, and
// reports whether it did: planned once more, such a file lies by its own tags, or by
// its names alone.
func (l *Ingest) yieldPlaces(ctx context.Context, plan *inbox.Plan, files []waxbin.AcquiredFile, own []model.PID) bool {
	if plan == nil {
		return false
	}
	bySrc := actionsBySrc(plan)
	yields := false
	for i := range files {
		a := bySrc[stagedSrc(files[i].Path)]
		if files[i].Place == nil || a == nil {
			continue
		}
		switch a.Code {
		case inbox.HoldExists, inbox.HoldOccupiedCase, inbox.HoldCataloged, inbox.HoldClaimed, inbox.HoldLinkedFolder, inbox.HoldNoDestination:
			if l.heldWhereItGoes(ctx, a) == "" && !claimedBySameAudio(a, bySrc) {
				files[i].Place, yields = nil, true
				continue
			}
		}
		if p := files[i].Place; p.ReleaseID != "" && a.AlbumPID != "" && !l.hasSongs(ctx, a.AlbumPID, own) {
			p.ReleaseID, yields = "", true
		}
	}
	return yields
}

// actionsBySrc is a plan's actions by the staged file each is of.
func actionsBySrc(plan *inbox.Plan) map[string]*inbox.Action {
	out := make(map[string]*inbox.Action, len(plan.Actions))
	for i := range plan.Actions {
		out[plan.Actions[i].Src] = &plan.Actions[i]
	}
	return out
}

// stagedSrc is a staged file's path as a plan's actions name it.
func stagedSrc(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// persistDecideProgress records how far a stopped decision got: the
// files that landed and the medium and title the decision chose, written
// against the freshest row so the identify side's fields stand, since a
// stale full-row write would revert candidates on an entry that stays
// pending and lose a typed search silently.
func (l *Ingest) persistDecideProgress(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload) {
	row := *entry
	if fresh, ferr := l.db.ReviewEntryByID(ctx, entry.ID); ferr == nil {
		var fp reviewPayload
		if json.Unmarshal([]byte(fresh.Payload), &fp) == nil {
			payload.Candidates, payload.Tagged, payload.Listed = fp.Candidates, fp.Tagged, fp.Listed
			payload.LastSearch, payload.SearchAnew = fp.LastSearch, fp.SearchAnew
			payload.Override = fp.Override
			payload.Suggested = fp.Suggested
			payload.IdentifyDeclined = fp.IdentifyDeclined
		}
		row = fresh
	}
	row.MediaType, row.Title = entry.MediaType, entry.Title
	row.Payload = marshalJSON(*payload)
	if uerr := l.db.UpdateReviewEntry(ctx, row); uerr != nil {
		l.log.Warn("persisting partial import", "entry", entry.ID, "err", uerr)
	}
	*entry = row
}

// storeLanded records on the stored entry what a decision that goes on
// moved, the medium it landed as and the art it now shows, leaving the
// caller's entry and payload to the decision it records next: a stop
// that cuts that short leaves an entry a retry finishes, not one naming
// staged files that have moved. It reports whether the record stands.
func (l *Ingest) storeLanded(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload) bool {
	row, stored := *entry, *payload
	if fresh, err := l.db.ReviewEntryByID(ctx, entry.ID); err == nil {
		var fp reviewPayload
		if json.Unmarshal([]byte(fresh.Payload), &fp) == nil {
			fp.Tracks, fp.LandedWarnings = payload.Tracks, payload.LandedWarnings
			stored = fp
		}
		row = fresh
	}
	row.MediaType, row.Title, row.ArtRef = entry.MediaType, entry.Title, entry.ArtRef
	row.Payload = marshalJSON(stored)
	if err := l.db.UpdateReviewEntryArt(ctx, row); err != nil {
		l.log.Warn("recording an import's landed files", "entry", entry.ID, "err", err)
		return false
	}
	return true
}

// isBookMedia reports whether an API media type selects books.
func isBookMedia(mt string) bool {
	kind, _ := kindForMediaType(mt)
	return kind == model.KindBook
}

// bookUnit is how a book's remaining parts are filed: the identity
// stamped into them and each part's place (by doc), with the count of
// parts.
type bookUnit struct {
	title, artist, albumArtist string
	places                     []int
	total                      int
	// given says the places are the unit's own order, which parts the
	// book holds there of other lengths refuse. renumbered says the
	// final plan numbered the parts instead.
	given, renumbered bool
}

// fileBookUnit names the book a book's remaining parts are filed into,
// with each part's place and the count of parts. A book in parts is
// named for the unit, never after a part, and a part lands in it
// whatever its tags say; one part alone is left to its own tags unless a
// list numbers it, and is answered nil. A retry names the book an
// earlier attempt made, so a title edited since cannot split it.
func (l *Ingest) fileBookUnit(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload,
	rest []int, files []waxbin.AcquiredFile, meta *waxbin.AcquiredMeta) *bookUnit {
	docs := payload.Tracks
	listed := len(docs) > 0 && !slices.ContainsFunc(docs, func(d reviewTrackDoc) bool { return d.ListPosition == 0 })
	if len(docs) < 2 && !listed {
		return nil
	}
	b := &bookUnit{title: l.importBookTitle(ctx, entry, payload)}
	b.places, b.total = bookPlaces(docs, listed)
	b.given = !listed && b.total > 0
	b.artist, b.albumArtist = bookUnitCredits(entry, payload)
	for j, i := range rest {
		files[j].Part = b.places[i]
	}
	meta.Book = &waxbin.AcquiredBook{Title: b.title, Author: b.albumArtist, Parts: b.total}
	for _, d := range docs {
		if d.PID == "" || d.heldBefore() {
			continue
		}
		if it, err := l.lib.Get(ctx, model.PID(d.PID)); err == nil && it.Kind == model.KindBook {
			meta.Book = &waxbin.AcquiredBook{PID: it.PID, Parts: b.total}
		}
		break
	}
	return b
}

// unplace leaves a book's parts for the import to number after the
// parts the book holds, by their names where those number them: for
// parts sent after the book's first, whose places it holds.
func (b *bookUnit) unplace(files []waxbin.AcquiredFile, meta *waxbin.AcquiredMeta) {
	for j := range files {
		files[j].Part = 0
	}
	meta.Book.Parts = 0
	b.total, b.given, b.renumbered = 0, false, true
}

// resentBook reads a book's first plan for parts sent again: when each
// file the plan holds for a place a part of its book takes runs as long
// as that part in another encoding, all in the one book the plan
// names, the files are other encodings of those parts. It answers that
// book, and for each file's staged path the position of the part it was
// held for. later says such a part runs another length, so the files
// are the book's later parts. Anything else answers neither.
func (l *Ingest) resentBook(ctx context.Context, plan *inbox.Plan, docs []reviewTrackDoc, rest []int) (book model.PID, places map[string]int, later bool) {
	if plan == nil {
		return "", nil, false
	}
	length := make(map[string]int64, len(rest))
	for _, i := range rest {
		length[stagedSrc(docs[i].Path)] = docs[i].DurationMS
	}
	held := map[string]model.PID{}
	other := false
	for i := range plan.Actions {
		a := &plan.Actions[i]
		if a.Code != inbox.HoldPlaceTaken || a.Occupant == nil {
			continue
		}
		f, err := l.lib.File(ctx, a.Occupant.FilePID)
		if err != nil || !model.EncodingLengthsMatch(length[a.Src], f.DurationMS) {
			later, other = true, true
			continue
		}
		if !otherEncoding(ctx, a, f) {
			// A book cut at fixed times runs every part as long: in the
			// part's own encoding the file is another chapter, which the
			// place refuses.
			other = true
			continue
		}
		if a.BookPID == "" || (book != "" && a.BookPID != book) {
			other = true
			continue
		}
		book, held[a.Src] = a.BookPID, a.Occupant.FilePID
	}
	if other || book == "" {
		return "", nil, later
	}
	refs, err := l.lib.ItemFiles(ctx, book)
	if err != nil {
		return "", nil, false
	}
	places = make(map[string]int, len(held))
	for src, file := range held {
		i := slices.IndexFunc(refs, func(r model.ItemFileRef) bool { return r.FilePID == file })
		if i < 0 {
			return "", nil, false
		}
		places[src] = refs[i].Position
	}
	return book, places, false
}

// otherEncoding says a staged file the plan held for a part's place is
// that part in another encoding: another codec, sample rate or bit depth
// by WaxBin's own rule, or the part's codec at a rate far apart, which
// that rule leaves to a word. The first plan holds the rate case
// wherever the file lands, and the codec case where the file states a
// place its part does not stand at (track 1 of 1 for a book's one file).
// A file either side cannot read is no other encoding.
func otherEncoding(ctx context.Context, a *inbox.Action, part *model.File) bool {
	fm, err := meta.NewReader().Inspect(ctx, a.Src)
	if err != nil {
		return false
	}
	t := fm.Tags
	staged := model.File{EssenceHash: a.Essence, Codec: t.Codec, SampleRate: t.SampleRate,
		BitDepth: t.BitDepth, Bitrate: t.Bitrate, DurationMS: t.DurationMS}
	return model.OtherEncoding(staged, *part, false) || ratesApart(t.Bitrate, part.Bitrate)
}

// ratesApart says two average bit rates are two encodings: the higher
// above the lower by more than a sixth. Chapters cut from one VBR file
// average a few percent apart, and the steps a re-encode usually takes
// (64, 96, 128, 160, 192 kb/s) a fifth or more.
func ratesApart(a, b int) bool {
	if a <= 0 || b <= 0 {
		return false
	}
	return max(a, b)*6 > min(a, b)*7
}

// lastPart is the highest place a part of an item stands at, 0 for a
// book on discs, whose places a count of parts does not give.
func (l *Ingest) lastPart(ctx context.Context, item model.PID) int {
	refs, err := l.lib.ItemFiles(ctx, item)
	if err != nil {
		return 0
	}
	last := 0
	for _, r := range refs {
		if r.Role == fileRoleAlternate {
			continue
		}
		disc, place := bookPartNumber(r.Position)
		if disc > 0 {
			return 0
		}
		last = max(last, place)
	}
	return last
}

// placeByPlan gives each file with no place in its book the place of
// the part it was held for in places, else the place a plan read from
// its tags.
func placeByPlan(files []waxbin.AcquiredFile, plan *inbox.Plan, places map[string]int) {
	pos := make(map[string]int, len(plan.Actions))
	for _, a := range plan.Actions {
		pos[a.Src] = a.Position
	}
	maps.Copy(pos, places)
	for j := range files {
		if files[j].Disc == 0 && files[j].Part == 0 {
			files[j].Disc, files[j].Part = model.SplitPartPosition(pos[stagedSrc(files[j].Path)])
		}
	}
}

// copiesItsPart says a file kept beside a book's part is that part's own
// audio, as the Details sheet tells a same-audio copy from another
// encoding.
func (l *Ingest) copiesItsPart(ctx context.Context, a *inbox.Action, v scan.Verdict, book model.PID) bool {
	if v != scan.VerdictCopy || a.Essence == "" {
		return false
	}
	refs, err := l.lib.ItemFiles(ctx, book)
	if err != nil {
		return false
	}
	for _, r := range refs {
		if r.Role == fileRoleAlternate || r.Position != a.Position {
			continue
		}
		if f, err := l.lib.File(ctx, r.FilePID); err == nil && f.EssenceHash == a.Essence {
			return true
		}
	}
	return false
}

// bookPlaceWords are a book's quoted title and a place in it, for the
// person deciding, the place "" for a file at no part number. The title
// is named only to someone who may see the book.
func (l *Ingest) bookPlaceWords(ctx context.Context, uc *UserCtx, position int, book model.PID) (title, at string) {
	title = "the book"
	if uc != nil {
		if it, ok := l.itemInReach(ctx, uc, book); ok && it.Title != "" {
			title = `"` + it.Title + `"`
		}
	}
	disc, part := bookPartNumber(position)
	if part == 0 {
		return title, ""
	}
	if disc > 0 {
		return title, fmt.Sprintf("part %d of disc %d", part, disc)
	}
	return title, fmt.Sprintf("part %d", part)
}

// encodingWords says what a file landed as another encoding of a book's
// part does there: plays in the part's place, the other file kept beside
// it, or waits beside the part, which goes on playing.
func (l *Ingest) encodingWords(ctx context.Context, uc *UserCtx, name string, v scan.Verdict, position int, book model.PID) string {
	title, part := l.bookPlaceWords(ctx, uc, position, book)
	at := title
	if part != "" {
		at = part + " of " + title
	}
	if v == scan.VerdictCopy {
		return name + ": kept beside " + at + " as another encoding, and the part's own file plays. It can be deleted from the book's details"
	}
	return name + ": plays as " + at + ", and the file it was sent again for stays beside it as another encoding, which can be deleted from the book's details"
}

// bookPlaces is each part's place in its book, 0 where the part's own
// tags give it, and how many parts the book has, 0 to leave that to the
// parts: a list's order for parts acquired as a list, the unit's order
// for parts that do not number themselves apart.
func bookPlaces(docs []reviewTrackDoc, listed bool) ([]int, int) {
	places := make([]int, len(docs))
	total := 0
	switch {
	case listed:
		for i, d := range docs {
			places[i] = d.ListPosition
			total = max(total, d.ListTotal, d.ListPosition)
		}
	case !partsNumbered(docs):
		for i := range docs {
			places[i] = i + 1
		}
		total = len(docs)
	}
	return places, total
}

// bookUnitCredits is who a book's parts are credited to where they do
// not already agree: parts crediting different artists (a narrator
// beside the author on some) keep them, the author going in as album
// artist alone, by which the catalog files a book.
func bookUnitCredits(entry *wdb.ReviewEntry, payload *reviewPayload) (artist, albumArtist string) {
	docs := payload.Tracks
	switch {
	case !sameTag(docs, "ARTIST"):
		return "", bookKeyAuthor(payload)
	case !partsAgree(docs, "ALBUMARTIST") || !partsAgree(docs, "ARTIST"):
		author := bookUnitAuthor(entry, payload)
		return author, author
	}
	return "", ""
}

// stampBookUnit writes a book's identity into its remaining staged
// parts where a tag is missing or differs: its title as album, its
// credits and each part's final place, the one the unit gave it or the
// one the plan numbered it at. It runs after the final plan, which
// reads the files as sent, and before the apply, which takes each
// part's place from the plan. The import files the parts by the book it
// is told, so this is only so the files name their book too, which a
// catalog rebuilt from disk reads them by; a part that will not take it
// (a fragmented MP4) lands in its book all the same.
func (l *Ingest) stampBookUnit(ctx context.Context, payload *reviewPayload, rest []int, b *bookUnit, actionOf func(*reviewTrackDoc) *inbox.Action) {
	for _, i := range rest {
		doc := &payload.Tracks[i]
		if doc.Held {
			continue
		}
		album := b.title
		if doc.Tags["ALBUM"] == b.title {
			album = ""
		}
		setArtist, setAlbumArtist := b.artist, b.albumArtist
		if doc.Tags["ARTIST"] == b.artist {
			setArtist = ""
		}
		if doc.Tags["ALBUMARTIST"] == b.albumArtist {
			setAlbumArtist = ""
		}
		position, partTotal := b.places[i], b.total
		if b.renumbered {
			position = 0
			if a := actionOf(doc); a != nil {
				// A place on a disc past the first is left to the catalog.
				if disc, place := bookPartNumber(a.Position); disc == 0 {
					position = place
				}
			}
		}
		if position == doc.TrackNo {
			position, partTotal = 0, 0
		}
		if album == "" && setArtist == "" && setAlbumArtist == "" && position == 0 {
			continue
		}
		if err := stampBookPart(ctx, l.log, doc.Path, album, setArtist, setAlbumArtist, position, partTotal); err != nil {
			l.log.Warn("a book part did not take the book's details; it is filed in the book all the same",
				"file", filepath.Base(doc.Path), "err", err)
			continue
		}
		tags := make(map[string]string, len(doc.Tags)+4)
		maps.Copy(tags, doc.Tags)
		set := func(key, v string) {
			if _, kept := doc.Delivered[key]; !kept {
				if doc.Delivered == nil {
					doc.Delivered = map[string]string{}
				}
				doc.Delivered[key] = doc.Tags[key]
			}
			tags[key] = v
		}
		if album != "" {
			set("ALBUM", album)
		}
		if setArtist != "" {
			set("ARTIST", setArtist)
			doc.Artist = setArtist
		}
		if setAlbumArtist != "" {
			set("ALBUMARTIST", setAlbumArtist)
		}
		if position > 0 {
			set("TRACKNUMBER", strconv.Itoa(position))
			if partTotal > 0 {
				set("TRACKTOTAL", strconv.Itoa(partTotal))
			}
			doc.TrackNo = position
		}
		doc.Tags = tags
	}
}

// anyLanded reports whether any of a unit's files entered the library
// or was already in it.
func anyLanded(docs []reviewTrackDoc) bool {
	return slices.ContainsFunc(docs, func(d reviewTrackDoc) bool { return d.PID != "" || d.Imported || d.Held })
}

// mediumFixed reports whether a file of the unit is in the library, one that
// was there before it included.
func (l *Ingest) mediumFixed(ctx context.Context, payload *reviewPayload) bool {
	return l.landedTracks(ctx, payload) > 0 || slices.ContainsFunc(payload.Tracks, func(d reviewTrackDoc) bool { return d.Held })
}

// importBookTitle is the title a book's parts land under, worked out from
// what the unit recorded (the list it was acquired from, the folders its
// uploads were sent from) rather than from the entry's title, which an
// entry opened as music took from its first part.
func (l *Ingest) importBookTitle(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload) string {
	if payload.List != "" {
		return bookUnitTitle(payload.Override, payload.Tracks, payload.List, entry.ID)
	}
	folder := ""
	if rows, err := l.db.ListUploadsByReviewEntry(ctx, entry.ID); err == nil {
		parts := make(map[string]bool, len(payload.Tracks))
		for _, doc := range payload.Tracks {
			parts[doc.Path] = true
		}
		var dirs []string
		for _, r := range rows {
			if parts[r.StagingPath] {
				dirs = append(dirs, r.BatchPath)
			}
		}
		folder = unitFolderName(dirs)
	}
	return bookUnitTitle(payload.Override, payload.Tracks, folder, entry.ID)
}

// untitledAudiobook begins the title of a book in parts nothing else
// names.
const untitledAudiobook = "Untitled audiobook"

// untitledBookTitle is untitledAudiobook told apart by the end of the
// entry's id: the catalog keys a book by its author and title, so two
// such books by one author, or by none, would otherwise be one.
func untitledBookTitle(entryID string) string {
	if r := []rune(entryID); len(r) > 6 {
		return untitledAudiobook + " (" + string(r[len(r)-6:]) + ")"
	}
	return untitledAudiobook
}

// genericFolders name a format or a container, not a book: audiobook(s),
// audio book(s), audio, book(s), mp3, m4a, m4b, aac, flac, ogg, opus,
// wav, download(s), new folder, untitled, untitled folder.
var genericFolders = map[string]bool{
	"audiobook": true, "audiobooks": true, "audio book": true, "audio books": true, "audio": true,
	"book": true, "books": true, "mp3": true, "m4a": true, "m4b": true, "aac": true, "flac": true,
	"ogg": true, "opus": true, "wav": true, "download": true, "downloads": true,
	"new folder": true, "untitled": true, "untitled folder": true,
}

// bookUnitTitle is a book in parts' title: the album typed for it, an
// album every part shares, the folder or list it came from unless that
// is a generic name, what its file names share, else untitledBookTitle
// for its entry. Never one part's own title, typed or tagged.
func bookUnitTitle(o *reviewOverride, docs []reviewTrackDoc, folder, entryID string) string {
	if o != nil && o.Album != "" {
		return o.Album
	}
	if partsAgree(docs, "ALBUM") {
		return docs[0].Tags["ALBUM"]
	}
	if folder != "" && !genericFolders[strings.ToLower(strings.TrimSpace(folder))] {
		return folder
	}
	names := make([]string, 0, len(docs))
	for _, d := range docs {
		names = append(names, filepath.Base(d.Path))
	}
	return firstNonEmpty(sharedNameTitle(names), untitledBookTitle(entryID))
}

// partWords number a book's files rather than name it.
var partWords = map[string]bool{"chapter": true, "part": true, "track": true, "disc": true, "cd": true, "side": true}

// sharedNameTitle is the text file names share at their start, cut at a
// word boundary and trimmed of numbering, separators and part words; empty
// unless a real word is left.
func sharedNameTitle(names []string) string {
	if len(names) == 0 {
		return ""
	}
	stems := make([][]rune, len(names))
	for i, n := range names {
		stems[i] = []rune(strings.TrimSuffix(n, filepath.Ext(n)))
	}
	common := stems[0]
	for _, st := range stems[1:] {
		n := 0
		for n < len(common) && n < len(st) && common[n] == st[n] {
			n++
		}
		common = common[:n]
	}
	wordy := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	// A word the prefix ends inside is not shared.
	for _, st := range stems {
		if n := len(common); n > 0 && n < len(st) && wordy(common[n-1]) && wordy(st[n]) {
			for len(common) > 0 && wordy(common[len(common)-1]) {
				common = common[:len(common)-1]
			}
			break
		}
	}
	numbering := func(r rune) bool {
		return unicode.IsDigit(r) || unicode.IsSpace(r) || strings.ContainsRune("-_.,:;#~|/\\\u2013\u2014", r)
	}
	title := strings.TrimLeftFunc(string(common), numbering)
	for {
		title = strings.TrimRightFunc(title, numbering)
		word := title
		if cut := strings.LastIndexFunc(title, func(r rune) bool { return !wordy(r) }); cut >= 0 {
			_, size := utf8.DecodeRuneInString(title[cut:])
			word = title[cut+size:]
		}
		if title == "" || !partWords[strings.ToLower(word)] {
			break
		}
		title = title[:len(title)-len(word)]
	}
	for _, w := range strings.FieldsFunc(title, func(r rune) bool { return !wordy(r) }) {
		if strings.IndexFunc(w, unicode.IsLetter) >= 0 && !partWords[strings.ToLower(w)] {
			return title
		}
	}
	return ""
}

// bookUnitAuthor is who a book's parts are credited to: the artist typed
// for it, else the entry's, else one every part already names.
func bookUnitAuthor(entry *wdb.ReviewEntry, payload *reviewPayload) string {
	typed := ""
	if payload.Override != nil {
		typed = payload.Override.Artist
	}
	agreed := func(key string) string {
		if partsAgree(payload.Tracks, key) {
			return payload.Tracks[0].Tags[key]
		}
		return ""
	}
	return firstNonEmpty(typed, strings.TrimSpace(entry.Artist), agreed("ALBUMARTIST"), agreed("ARTIST"))
}

// bookKeyAuthor is who a book whose parts credit different artists is
// filed under: the artist typed for it, an album artist every part
// carries, the first name every part credits (split as the catalog
// splits credits), else the first name a part credits.
func bookKeyAuthor(payload *reviewPayload) string {
	docs := payload.Tracks
	if payload.Override != nil && payload.Override.Artist != "" {
		return payload.Override.Artist
	}
	if partsAgree(docs, "ALBUMARTIST") {
		return docs[0].Tags["ALBUMARTIST"]
	}
	credits := func(d reviewTrackDoc) []string {
		return identity.SplitCredits(firstNonEmpty(d.Tags["ALBUMARTIST"], d.Tags["ARTIST"]))
	}
	for _, name := range credits(docs[0]) {
		key := identity.MatchKey(name)
		if !slices.ContainsFunc(docs[1:], func(d reviewTrackDoc) bool {
			return !slices.ContainsFunc(credits(d), func(c string) bool { return identity.MatchKey(c) == key })
		}) {
			return name
		}
	}
	for _, d := range docs {
		if c := credits(d); len(c) > 0 {
			return c[0]
		}
	}
	return ""
}

// sameTag reports whether every part carries the same value for the
// tag, none counting as a value.
func sameTag(docs []reviewTrackDoc, key string) bool {
	return !slices.ContainsFunc(docs[1:], func(d reviewTrackDoc) bool { return d.Tags[key] != docs[0].Tags[key] })
}

// partsAgree reports whether every part carries one non-empty value
// for the tag.
func partsAgree(docs []reviewTrackDoc, key string) bool {
	v := docs[0].Tags[key]
	if v == "" {
		return false
	}
	for _, d := range docs[1:] {
		if d.Tags[key] != v {
			return false
		}
	}
	return true
}

// partsNumbered reports whether every part has a place of its own.
func partsNumbered(docs []reviewTrackDoc) bool {
	seen := make(map[[2]int]bool, len(docs))
	for _, d := range docs {
		at := [2]int{d.DiscNo, d.TrackNo}
		if d.TrackNo <= 0 || seen[at] {
			return false
		}
		seen[at] = true
	}
	return true
}

// failuresMessage is the first file's failure, and how many more.
func failuresMessage(failures []string) string {
	msg := failures[0]
	if len(failures) > 1 {
		msg = fmt.Sprintf("%s (and %d more)", msg, len(failures)-1)
	}
	return msg
}

// importedFile is what settling needs to know about one landed file:
// the item it resolved to, the audio essence the resolution rode, and
// whether the file joined an item the import did not create or take
// back, which grants nothing.
type importedFile struct {
	pid     string
	essence string
	joined  bool
}

// settleImportedUploads marks the upload sessions whose staged files
// entered the library and reclaims their staging space; every other
// session stays staged so its bytes survive for a retry. The recorded
// item pid is what grants the uploader item-scoped editing rights
// afterward, so a file that joined an item the import did not create
// or take back records none: another account's item, or one the library
// held before, stays theirs. tracks are the entry's, which say where each
// file went.
func (l *Ingest) settleImportedUploads(ctx context.Context, entry *wdb.ReviewEntry, tracks []reviewTrackDoc, imported map[string]importedFile) {
	if entry.Origin != reviewOriginUpload && entry.Origin != reviewOriginAcquire {
		return
	}
	rows, err := l.db.ListUploadsByReviewEntry(ctx, entry.ID)
	if err != nil {
		return
	}
	var landed []string
	for _, r := range rows {
		if r.State != uploadStaged {
			continue
		}
		f, ok := imported[r.StagingPath]
		if !ok {
			continue
		}
		r.State = uploadImported
		r.ItemPID = f.pid
		if f.joined {
			r.ItemPID = ""
		}
		if err := l.db.UpdateUpload(ctx, r); err != nil {
			l.log.Warn("marking upload imported", "upload", r.ID, "err", err)
		}
		// The one funnel every import path settles through, so it is
		// where a playlist-sync download's map row learns its item and
		// the essence its self-heal re-resolves by. An unresolvable
		// import (pid "") leaves the row pending.
		if f.pid != "" {
			changed, err := l.db.CompletePlaylistSourceMap(ctx, r.ID, f.pid, f.essence, time.Now().UnixNano())
			if err != nil {
				l.log.Warn("completing source map row", "upload", r.ID, "err", err)
			}
			if changed {
				landed = append(landed, r.ID)
			}
		}
		dir := filepath.Join(l.stagingDir, r.ID)
		at := slices.IndexFunc(tracks, func(d reviewTrackDoc) bool { return d.Path == r.StagingPath && d.Dst != "" })
		if r.ExpiresAtNS != 0 || at < 0 || l.companionsFollow(r.StagingPath, filepath.Dir(tracks[at].Dst), tracks) {
			_ = os.RemoveAll(dir)
		}
		l.emitUserEvent(ctx, r.UserID, eventUpload, r.ID)
	}
	// The playlists waiting on what just became an item attach it at the
	// sweeper's next tick rather than at their next interval, which is what
	// makes "joins once its review entry resolves" mean a minute, not a day.
	l.Playlists.wakeWaiting(ctx, landed, false)
}

// companionsFollow moves what an undo brought to staging beside a file, such as a
// booklet or the folder's cover, to the folder the file is in now, but what has a
// namesake there, and a picture or an .nfo where songs that are none of tracks lie:
// those tell of another album. It reports whether the rest may go.
func (l *Ingest) companionsFollow(staged, to string, tracks []reviewTrackDoc) bool {
	from := filepath.Dir(staged)
	left, err := os.ReadDir(from)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	there, _ := os.ReadDir(to)
	shared := slices.ContainsFunc(there, func(e fs.DirEntry) bool {
		return l.uploadFormats[fileExt(e.Name())] && !slices.ContainsFunc(tracks, func(d reviewTrackDoc) bool { return filepath.Base(d.Dst) == e.Name() })
	})
	all := true
	for _, e := range left {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || e.Name() == filepath.Base(staged) {
			continue
		}
		src, dst := filepath.Join(from, e.Name()), filepath.Join(to, e.Name())
		if shared && ofAnAlbum[fileExt(e.Name())] {
			continue
		}
		if _, err := os.Lstat(dst); err == nil {
			continue
		}
		if os.Rename(src, dst) == nil {
			continue
		}
		// The library is on another filesystem as often as not.
		if err := copyToolFile(src, dst, info.Mode().Perm()); err != nil {
			l.log.Warn("a file that lay beside a song stays in staging", "file", src, "to", dst, "err", err)
			all = false
		}
	}
	return all
}

// ofAnAlbum is the extensions of what tells of the album a folder holds.
var ofAnAlbum = map[string]bool{"jpg": true, "jpeg": true, "png": true, "webp": true, "gif": true, "bmp": true, "nfo": true}

func fileExt(name string) string {
	return strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
}

// scrubStoragePaths strips server filesystem layout from a message
// bound for a client, matching the read surface's base-name posture:
// staging and library-root prefixes reduce to the path's own tail.
func (l *Ingest) scrubStoragePaths(s string) string {
	if l.stagingDir != "" {
		s = strings.ReplaceAll(s, l.stagingDir+string(filepath.Separator), "")
	}
	var roots []string
	for _, r := range l.Roots.libraryRoots() {
		if p := cleanRootPath(r.Path); p != "" && p != "." {
			roots = append(roots, p)
		}
	}
	// Longest first, so a root whose path begins another's cannot cut
	// that one's name in half.
	slices.SortFunc(roots, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, p := range roots {
		s = strings.ReplaceAll(s, p+string(filepath.Separator), "")
		s = nameBareRoot(s, p)
	}
	return s
}

// failureWords is a recorded failure's text for someone who is not an
// administrator: without the operation names a library threads onto it
// and without the server's storage paths.
func (l *Ingest) failureWords(s string) string {
	return l.scrubStoragePaths(withoutOpNames(s))
}

// nameBareRoot calls a root's path the library where the path ends, not
// where it only begins a longer name.
func nameBareRoot(s, root string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, root)
		if i < 0 {
			break
		}
		end := i + len(root)
		b.WriteString(s[:i])
		if end < len(s) && nameByte(s[end]) {
			b.WriteString(root)
		} else {
			b.WriteString("the library")
		}
		s = s[end:]
	}
	b.WriteString(s)
	return b.String()
}

// nameByte reports whether c can go on in a name: a word character, one
// of . ~ + -, or a byte of a letter outside ASCII.
func nameByte(c byte) bool {
	return c == '_' || c == '.' || c == '~' || c == '+' || c == '-' || c >= 0x80 ||
		'0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// pendingEntryHasLanded reports whether an upload's linked review entry
// is still pending with tracks already in the library. Such an entry's
// staged bytes must survive (a retried decision needs them), and
// discarding it would orphan the landed items.
func (l *Ingest) pendingEntryHasLanded(ctx context.Context, reviewEntryID string) bool {
	if reviewEntryID == "" {
		return false
	}
	entry, err := l.db.ReviewEntryByID(ctx, reviewEntryID)
	if err != nil || entry.Status != reviewPending {
		return false
	}
	var payload reviewPayload
	if json.Unmarshal([]byte(entry.Payload), &payload) != nil {
		return false
	}
	return l.landedTracks(ctx, &payload) > 0
}

// landedTracks counts a payload's tracks that entered the library and
// still hold a file there, plus imported docs whose pid never resolved
// (those cannot be re-checked, so they count).
func (l *Ingest) landedTracks(ctx context.Context, payload *reviewPayload) int {
	n := 0
	for _, doc := range payload.Tracks {
		if doc.Held {
			// Nothing of it entered the library.
			continue
		}
		if doc.PID == "" {
			if doc.Imported {
				n++
			}
			continue
		}
		if l.holdsFiles(ctx, model.PID(doc.PID)) {
			n++
		}
	}
	return n
}

// CanCurateItem reports whether the caller may run item-scoped
// metadata mutations on the item: administrators always, anyone else
// for the items their own uploads and acquisitions brought into the
// library and the parts a kind change split out of those.
//
// A lookup that fails reads as no, which is the only safe answer for a
// gate. Callers that are describing the permission rather than
// enforcing it want the failure itself, and take [MayCurateItem].
func (l *Ingest) CanCurateItem(ctx context.Context, uc *UserCtx, apiItemPID string) bool {
	may, err := l.MayCurateItem(ctx, uc, apiItemPID)
	if err != nil {
		l.log.Warn("checking upload ownership", "item", apiItemPID, "err", err)
		return false
	}
	return may
}

// MayCurateItem is [CanCurateItem] with a failed lookup kept rather
// than folded into a no.
//
// The metadata read wants that difference. A gate that cannot answer
// must refuse; a document that says "you may not" when the truth is
// "the database did not answer" sends the person whose upload brought
// the item in to a refusal screen for an item their next save would be
// given - and a 200 carrying it is not something a client retries.
func (l *Ingest) MayCurateItem(ctx context.Context, uc *UserCtx, apiItemPID string) (bool, error) {
	if uc.Admin {
		return true, nil
	}
	_, pid, ok := parseAPIPID(apiItemPID)
	if !ok {
		return false, nil
	}
	return l.db.UploadOwnsItem(ctx, uc.ID, string(pid))
}

// CanCurateAlbum reports whether the caller may change an album's own
// facts: administrators always, anyone else when every track on it is
// theirs by [Ingest.CanCurateItem]'s rule. As there, a lookup that fails
// reads as no.
func (l *Ingest) CanCurateAlbum(ctx context.Context, uc *UserCtx, apiAlbumPID string) bool {
	may, err := l.MayCurateAlbum(ctx, uc, apiAlbumPID)
	if err != nil {
		l.log.Warn("checking album ownership", "album", apiAlbumPID, "err", err)
		return false
	}
	return may
}

// MayCurateAlbum is [Ingest.CanCurateAlbum] with a failed lookup kept, for
// a read that describes the permission.
func (l *Ingest) MayCurateAlbum(ctx context.Context, uc *UserCtx, apiAlbumPID string) (bool, error) {
	if uc.Admin {
		return true, nil
	}
	prefix, pid, ok := parseAPIPID(apiAlbumPID)
	if !ok || prefix != PrefixAlbum {
		return false, nil
	}
	return l.ownsAlbum(ctx, uc.ID, pid, 200)
}

// ownsAlbum reports whether an album has tracks and all of them are the
// user's, reading pageSize at a time. The members are read past the user's
// own scope, so a track they cannot see counts.
func (l *Ingest) ownsAlbum(ctx context.Context, userID string, album model.PID, pageSize int) (bool, error) {
	// Over items rather than tracks: a condition on the kind keeps the
	// catalog off its album index.
	q := visibleItems().Where("album_pid", query.OpIs, string(album)).Build()
	for cursor := read.Cursor(""); ; {
		page, err := l.lib.QueryPage(ctx, q, cursor, pageSize, false, "")
		if err != nil {
			return false, classify(err)
		}
		if len(page.Items) == 0 {
			return cursor != "", nil
		}
		pids := make([]string, len(page.Items))
		for i, it := range page.Items {
			pids[i] = string(it.PID)
		}
		if owns, err := l.db.UploadOwnsItems(ctx, userID, pids); err != nil || !owns {
			return false, err
		}
		if !page.HasMore {
			return true, nil
		}
		cursor = page.Next
	}
}

// resolveImportedItem finds the item an applied import produced from a
// staged file's audio essence.
func (l *Ingest) resolveImportedItem(ctx context.Context, essence string) (string, error) {
	if essence == "" {
		return "", errors.New("no essence recorded for the staged file")
	}
	it, _, err := l.lib.ResolveRef(ctx, model.PortableRef{Essence: essence})
	if err != nil {
		return "", err
	}
	if it == nil {
		return "", errors.New("essence did not resolve")
	}
	return string(it.PID), nil
}

// discardStagedEntry marks an upload's linked review entry discarded when
// its staged file goes while the entry is pending or skipped, so an
// abandoned or reclaimed upload never leaves an entry to decide, or to
// reopen, pointing at a file that is gone. decidedBy is the acting user,
// or empty for the janitor.
func (l *Ingest) discardStagedEntry(ctx context.Context, reviewEntryID, decidedBy string) {
	if reviewEntryID == "" {
		return
	}
	entry, err := l.db.ReviewEntryByID(ctx, reviewEntryID)
	if err != nil || (entry.Status != reviewPending && entry.Status != reviewSkipped) {
		return
	}
	markDecided(&entry, reviewDiscarded, decidedBy)
	entry.ArtRef = ""
	if err := l.db.UpdateReviewEntryArt(ctx, entry); err == nil {
		l.dropRendition(entry.ID)
		l.notifyReview(ctx, entry.ID, entry.UploadedBy, entry.Origin, reviewNoJoin)
	}
}

// DrainExpiredUploads reclaims one batch of expired sessions; true
// means a session was fully reclaimed. A round where every row failed
// reports false so the caller's drain loop waits for the next tick
// instead of hot-looping over the same failures (a failed row stays
// expired and is re-listed).
func (l *Ingest) DrainExpiredUploads(ctx context.Context) bool {
	rows, err := l.db.ExpiredUploads(ctx, time.Now().UnixNano(), 20)
	if err != nil {
		l.log.Warn("listing expired uploads", "err", err)
		return false
	}
	if len(rows) == 0 {
		return false
	}
	progress := false
	for _, u := range rows {
		if !l.drainExpiredUpload(ctx, u) {
			continue
		}
		progress = true
	}
	return progress
}

// drainExpiredUpload reclaims one expired session, true once it is. One
// a complete, a decision or a finalize is still working on waits for a
// later round.
func (l *Ingest) drainExpiredUpload(ctx context.Context, listed wdb.Upload) bool {
	if _, busy := l.completing.LoadOrStore(listed.ID, struct{}{}); busy {
		return false
	}
	defer l.completing.Delete(listed.ID)
	if listed.BatchID != "" {
		l.batchFinalizeMu.Lock()
		defer l.batchFinalizeMu.Unlock()
	}
	u, release, err := l.holdSession(ctx, func(ctx context.Context) (wdb.Upload, error) {
		return l.db.UploadByID(ctx, listed.ID)
	})
	if err != nil {
		return false
	}
	defer release()
	if u.State != uploadReceiving && u.State != uploadStaged {
		return false
	}
	if l.pendingEntryHasLanded(ctx, u.ReviewEntryID) {
		// Keep the bytes: the pending entry needs them for a
		// retried decision, and discarding it would orphan its
		// landed items. Push the expiry forward so the row leaves
		// the expired set instead of clogging every drain round.
		u.ExpiresAtNS = time.Now().Add(l.uploadRetention).UnixNano()
		if err := l.db.UpdateUpload(ctx, u); err != nil {
			l.log.Warn("deferring partially imported upload", "upload", u.ID, "err", err)
		}
		return false
	}
	if err := os.RemoveAll(filepath.Join(l.stagingDir, u.ID)); err != nil {
		l.log.Warn("reclaiming expired upload", "upload", u.ID, "err", err)
		return false
	}
	u.State = uploadDiscarded
	if err := l.db.UpdateUpload(ctx, u); err != nil {
		l.log.Warn("marking upload expired", "upload", u.ID, "err", err)
		return false
	}
	// A completed upload's pending or skipped entry points at the file
	// just removed, so it is closed and cannot later import a missing path.
	l.discardStagedEntry(ctx, u.ReviewEntryID, "")
	l.emitUserEvent(ctx, u.UserID, eventUpload, u.ID)
	return true
}

// stagedArtistsKey keeps every value of a repeated ARTIST in a staged
// file's tag map, joined by stagedArtistsSep, beside the first value
// ARTIST holds: the catalog credits a repeated ARTIST as a stated list,
// which the suggested name's preview has to see before the file lands.
// Nothing the engine reads.
const (
	stagedArtistsKey = "ARTISTS"
	stagedArtistsSep = "\x1f"
)

// stagedArtists is every value of a staged file's repeated ARTIST, none
// when it carries one value or none.
func stagedArtists(tags map[string]string) []string {
	raw := tags[stagedArtistsKey]
	if raw == "" {
		return nil
	}
	var out []string
	for v := range strings.SplitSeq(raw, stagedArtistsSep) {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// flatTags flattens a parsed document's typed tag projection into the
// engine's canonical uppercase map.
func flatTags(doc *waxlabel.Document) map[string]string {
	t := doc.Fields()
	out := map[string]string{}
	set := func(k, v string) {
		if v != "" {
			out[k] = v
		}
	}
	set("TITLE", t.Title)
	if len(t.Artists) > 0 {
		set("ARTIST", t.Artists[0])
	}
	var artists []string
	for _, a := range t.Artists {
		if a = strings.TrimSpace(a); a != "" {
			artists = append(artists, a)
		}
	}
	if len(artists) > 1 {
		set(stagedArtistsKey, strings.Join(artists, stagedArtistsSep))
	}
	set("ALBUM", t.Album)
	set("ALBUMARTIST", t.AlbumArtist)
	if t.TrackNumber > 0 {
		out["TRACKNUMBER"] = strconv.Itoa(t.TrackNumber)
	}
	if t.TrackTotal > 0 {
		out["TRACKTOTAL"] = strconv.Itoa(t.TrackTotal)
	}
	if t.DiscNumber > 0 {
		out["DISCNUMBER"] = strconv.Itoa(t.DiscNumber)
	}
	set("DATE", matchDate(t))
	if vals, ok := doc.Get(tag.Key("MUSICBRAINZ_ALBUMID")); ok && len(vals) > 0 {
		set("MUSICBRAINZ_ALBUMID", vals[0])
	}
	return out
}

// matchDate is the date an uploaded file files and scores under.
//
// Recording first, then release, then original - the order both siblings
// already use (waxbin's firstYear, WaxFlow's stream tag set). Read the
// other way round, a reissue carrying both scores against the year it
// was reissued rather than the year it was made, and matches a different
// release.
func matchDate(t tag.Tags) string {
	return firstNonEmpty(t.RecordingDate, t.ReleaseDate, t.OriginalDate)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// encodeTimeCursor and decodeTimeCursor are the (created_at_ns, id)
// keyset cursor used by the curation listings.
func encodeTimeCursor(ns int64, id string) string {
	return fmt.Sprintf("%d.%s", ns, id)
}

func decodeTimeCursor(cursor string) (int64, string, error) {
	if cursor == "" {
		return 0, "", nil
	}
	nsStr, id, ok := strings.Cut(cursor, ".")
	if !ok || id == "" {
		return 0, "", errors.New("bad cursor")
	}
	var ns int64
	if _, err := fmt.Sscanf(nsStr, "%d", &ns); err != nil {
		return 0, "", errors.New("bad cursor")
	}
	return ns, id, nil
}

// marshalJSON is a tiny helper for payload persistence sites that
// cannot reasonably fail.
func marshalJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(raw)
}
