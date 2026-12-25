package service

import (
	"archive/zip"
	"compress/flate"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// What a backup is asked for and what became of it: the plan, the parts a
// backup's row keeps, and the manifest every archive carries.

// The compression presets, each slower and tighter than the one before.
const (
	compressNone     = "none"
	compressFast     = "fast"
	compressBalanced = "balanced"
	compressSmall    = "small"
)

// compressLevels are the presets' Deflate levels; compressNone stores.
var compressLevels = map[string]int{
	compressNone:     flate.NoCompression,
	compressFast:     flate.BestSpeed,
	compressBalanced: flate.DefaultCompression,
	compressSmall:    flate.BestCompression,
}

// BackupPlan is what a backup takes beside the two databases, which are
// always in. Libraries are named, not numbered: a name outlives a catalog
// reset and means the same on another server.
type BackupPlan struct {
	Libraries           []string `json:"libraries"`
	DatabaseCompression string   `json:"databaseCompression"`
	AudioCompression    string   `json:"audioCompression"`
}

// filled is the plan with what it leaves out at its default, each library
// once.
func (p BackupPlan) filled() BackupPlan {
	if p.DatabaseCompression == "" {
		p.DatabaseCompression = compressBalanced
	}
	if p.AudioCompression == "" {
		p.AudioCompression = compressNone
	}
	seen := map[string]bool{}
	p.Libraries = slices.DeleteFunc(append([]string{}, p.Libraries...), func(name string) bool {
		again := seen[name]
		seen[name] = true
		return again
	})
	return p
}

// checkCompression refuses a preset there is not.
func (p BackupPlan) checkCompression() error {
	for _, preset := range []string{p.DatabaseCompression, p.AudioCompression} {
		if _, ok := compressLevels[preset]; !ok {
			return errInvalid("compression is none, fast, balanced or small, not " + preset)
		}
	}
	return nil
}

// A part's kinds.
const (
	partDatabases = "databases"
	partAudio     = "audio"
)

// A part's states. partMissing is never stored: it is what a listing says
// of an archive that is not in the folder.
const (
	partPending   = "pending"
	partDone      = "done"
	partUnchanged = "unchanged"
	partSkipped   = "skipped"
	partFailed    = "failed"
	partCanceled  = "canceled"
	partRemoved   = "removed"
	partMissing   = "missing"
)

// Why a part was skipped or failed, where a client can word it.
const (
	partUnreachable = "unreachable"
	partEmpty       = "empty"
	partNoLibrary   = "no-library"
	partNoFiles     = "no-files"
	partNoRoom      = "no-room"
	partTooBig      = "too-big"
	// partShrunk is an archive's that lacks files an older one holds.
	partShrunk = "shrunk"
)

// BackupPart is one archive of a backup, or what became of it. Its JSON is
// what the backup's row keeps.
type BackupPart struct {
	Kind    string `json:"kind"`
	Library string `json:"library,omitempty"`
	// Media is the library's, "podcast" for the podcast downloads.
	Media  string `json:"media,omitempty"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	Error  string `json:"error,omitempty"`
	// NeedBytes and FreeBytes are partNoRoom's figures.
	NeedBytes int64 `json:"needBytes,omitempty"`
	FreeBytes int64 `json:"freeBytes,omitempty"`
	// Older are the archives of the library this one was compared with that
	// hold files it lacks, or could not be read.
	Older []olderArchive `json:"older,omitempty"`
	// What a listing says of them, never stored: of the older ones by the
	// library's newest archive, and by an older one that it alone holds
	// files the newest lacks, or could not be read.
	OlderSummary `json:"-"`
	HoldsLost    bool `json:"-"`
	CannotRead   bool `json:"-"`

	// The archive: for partUnchanged an earlier backup's.
	FileName    string `json:"fileName,omitempty"`
	SizeBytes   int64  `json:"sizeBytes,omitempty"`
	WrittenAtNS int64  `json:"writtenAtNs,omitempty"`
	Compression string `json:"compression,omitempty"`

	// A library's files: how many the archive holds, those it lacks for
	// want of leave to read them, and what tells them from another state
	// of the library.
	Files       int      `json:"files,omitempty"`
	UnreadFiles int      `json:"unreadFiles,omitempty"`
	Unread      []string `json:"unread,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`

	// ByHand is an archive somebody put into the folder, or took out of it,
	// which retention leaves alone.
	ByHand bool `json:"byHand,omitempty"`
}

// olderArchive is an older archive as the library's newest speaks of it.
type olderArchive struct {
	File string `json:"file"`
	Why  string `json:"why"`
	// Lost is how many of its files the newest lacks, where that is why.
	Lost int `json:"lost,omitempty"`
}

// Why the newest archive of a library speaks of an older one.
const (
	// olderKept is there for what it alone holds, past what the policy
	// keeps.
	olderKept = "kept"
	// olderCounted holds such files too, but the policy keeps it anyway,
	// and olderTold is the one of those that the backup which wrote the
	// newest speaks of, once.
	olderCounted = "counted"
	olderTold    = "told"
	// olderDamaged could not be read to be compared.
	olderDamaged = "damaged"
)

// OlderSummary is what a part's Older come to while they are there.
// LostFiles is how many of their files the part's own archive lacks, under
// partShrunk, and OlderAtNS when the oldest of them was written. OlderKept
// says that they are there for those files alone, or for ones this archive
// could not read: OlderArchives of them, OlderBytes together. OlderDamaged
// are those that could not be compared.
type OlderSummary struct {
	LostFiles     int
	OlderAtNS     int64
	OlderKept     bool
	OlderArchives int
	OlderBytes    int64
	OlderDamaged  int
}

// tellOlder says what the part's Older come to, by the parts of theirs that
// archive finds; one it does not find is gone.
func (p *BackupPart) tellOlder(archive func(file string) *BackupPart) {
	p.OlderSummary = OlderSummary{}
	for _, why := range []string{olderKept, olderTold, olderDamaged} {
		for _, o := range p.Older {
			older := archive(o.File)
			switch {
			case o.Why != why || older == nil:
				continue
			case why == olderDamaged:
				p.OlderDamaged++
				continue
			case why == olderTold && p.OlderKept:
				continue
			case why == olderKept:
				p.OlderKept = true
				p.OlderArchives++
				p.OlderBytes += older.SizeBytes
			}
			p.LostFiles += o.Lost
			if p.OlderAtNS == 0 || older.WrittenAtNS < p.OlderAtNS {
				p.OlderAtNS = older.WrittenAtNS
			}
		}
	}
	if p.LostFiles > 0 {
		p.Reason = partShrunk
	} else if p.Reason == partShrunk {
		p.Reason = ""
	}
}

// held reports whether the part has an archive to download or restore.
func (p *BackupPart) held() bool {
	return p.State == partDone || p.State == partUnchanged
}

// BackupProgress is how far a running backup is. The counts are of every
// library being archived.
type BackupProgress struct {
	Phase                 string
	Library               string
	FilesDone, FilesTotal int
	BytesDone, BytesTotal int64
}

// A running backup's phases.
const (
	phaseDatabases = "databases"
	phaseCounting  = "counting"
	phaseAudio     = "audio"
)

// backupContents is a backup row's contents column.
type backupContents struct {
	Plan  BackupPlan   `json:"plan"`
	Parts []BackupPart `json:"parts"`
}

// Backup is one backup.
type Backup struct {
	ID           string
	State        string
	Origin       string
	FileName     string
	SizeBytes    int64
	Error        string
	CreatedAtNS  int64
	FinishedAtNS int64
	Plan         BackupPlan
	Parts        []BackupPart
	// Progress and CancelRequested are a running backup's.
	Progress        *BackupProgress
	CancelRequested bool
}

// part is the backup's databases, or library's files; nil for none.
func (b *Backup) part(library string) *BackupPart {
	for i := range b.Parts {
		p := &b.Parts[i]
		if library == "" && p.Kind == partDatabases || library != "" && p.Kind == partAudio && p.Library == library {
			return p
		}
	}
	return nil
}

// readBackup reads a row. What a row that ended left pending never came.
func readBackup(row wdb.Backup) Backup {
	var c backupContents
	_ = json.Unmarshal([]byte(row.Contents), &c)
	if row.State != backupStateRunning {
		for i := range c.Parts {
			if c.Parts[i].State == partPending {
				c.Parts[i].State = partCanceled
			}
		}
	}
	return Backup{
		ID: row.ID, State: row.State, Origin: row.Origin, FileName: row.FileName, SizeBytes: row.SizeBytes,
		Error: row.Error, CreatedAtNS: row.CreatedAtNS, FinishedAtNS: row.FinishedAtNS, Plan: c.Plan, Parts: c.Parts,
	}
}

// row is the backup as its row keeps it.
func (b *Backup) row() wdb.Backup {
	parts := slices.Clone(b.Parts)
	for i := range parts {
		// Said by Older, for as long as the older archives are there.
		if parts[i].Reason == partShrunk {
			parts[i].Reason = ""
		}
	}
	return wdb.Backup{
		ID: b.ID, State: b.State, Origin: b.Origin, FileName: b.FileName, SizeBytes: b.SizeBytes,
		Error: b.Error, Contents: marshalJSON(backupContents{Plan: b.Plan, Parts: parts}),
		CreatedAtNS: b.CreatedAtNS, FinishedAtNS: b.FinishedAtNS,
	}
}

// backupFormatVersion is the manifest's. A kind it does not name is the
// databases', which is all an archive held before there were kinds.
const backupFormatVersion = 1

// backupManifest is an archive's self-description, its last entry: the run
// and the server it came from, so an archive the backups table does not
// know can be taken in as what it was.
type backupManifest struct {
	FormatVersion int    `json:"formatVersion"`
	Kind          string `json:"kind,omitempty"`
	CreatedAt     string `json:"createdAt"`
	Backup        string `json:"backup,omitempty"`
	Server        string `json:"server,omitempty"`
	Trigger       string `json:"trigger,omitempty"`
	Compression   string `json:"compression,omitempty"`
	// The databases' archive.
	WaxdeckSchema int      `json:"waxdeckSchema,omitempty"`
	FileNames     []string `json:"fileNames,omitempty"`
	// A library's: its files lie under Folder by their path in it.
	Library     string   `json:"library,omitempty"`
	Media       string   `json:"media,omitempty"`
	Folder      string   `json:"folder,omitempty"`
	Files       int      `json:"files,omitempty"`
	Bytes       int64    `json:"bytes,omitempty"`
	UnreadFiles int      `json:"unreadFiles,omitempty"`
	Unread      []string `json:"unread,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`
	// PartRead are the files that stopped reading part way, every one: the
	// archive holds their start alone, so a restore passes them over.
	PartRead []string `json:"partRead,omitempty"`
}

// createdAt is when the archive says it was made, zero when it does not.
func (m *backupManifest) createdAt() time.Time {
	at, _ := time.Parse(time.RFC3339, m.CreatedAt)
	return at
}

// maxManifestBytes bounds a manifest's read.
const maxManifestBytes = 32 << 20

// readArchiveManifest validates that path is a WaxDeck backup archive, the
// two databases or one library's files, and returns its manifest.
func readArchiveManifest(path string) (backupManifest, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return backupManifest{}, errors.New("not a zip archive")
	}
	defer zr.Close()
	return manifestOf(&zr.Reader)
}

// spelled is a file's name as a manifest has it. JSON keeps no byte that is
// not UTF-8, which old collections have in their names, so such a name is
// quoted, as is one that would read as quoted.
func spelled(name string) string {
	if utf8.ValidString(name) && !strings.HasPrefix(name, `"`) {
		return name
	}
	return strconv.QuoteToASCII(name)
}

// unspelled is the name spelled wrote.
func unspelled(name string) string {
	if raw, err := strconv.Unquote(name); err == nil && strings.HasPrefix(name, `"`) {
		return raw
	}
	return name
}

// respell answers names through how, as a copy.
func respell(names []string, how func(string) string) []string {
	out := slices.Clone(names)
	for i := range out {
		out[i] = how(out[i])
	}
	return out
}

// manifestOf is readArchiveManifest for an open archive.
func manifestOf(zr *zip.Reader) (backupManifest, error) {
	has := map[string]*zip.File{}
	// A library's archive can hold a file for every one it has: only these
	// names are looked for.
	for _, f := range zr.File {
		if !strings.Contains(f.Name, "/") {
			has[f.Name] = f
		}
	}
	entry := has[archiveEntryManifest]
	if entry == nil {
		return backupManifest{}, fmt.Errorf("missing %s", archiveEntryManifest)
	}
	rc, err := entry.Open()
	if err != nil {
		return backupManifest{}, err
	}
	defer rc.Close()
	var m backupManifest
	if err := json.NewDecoder(io.LimitReader(rc, maxManifestBytes)).Decode(&m); err != nil {
		return backupManifest{}, errors.New("unreadable manifest")
	}
	if m.FormatVersion != backupFormatVersion {
		return backupManifest{}, fmt.Errorf("unsupported format version %d", m.FormatVersion)
	}
	m.Unread, m.PartRead = respell(m.Unread, unspelled), respell(m.PartRead, unspelled)
	switch m.Kind {
	case "", partDatabases:
		m.Kind = partDatabases
		for _, want := range []string{archiveEntryWaxbin, archiveEntryWaxdeck} {
			if has[want] == nil {
				return backupManifest{}, fmt.Errorf("missing %s", want)
			}
		}
	case partAudio:
		if m.Library == "" || m.Folder != archiveFolder(m.Folder) {
			return backupManifest{}, errors.New("a library's archive that does not name it")
		}
	default:
		return backupManifest{}, fmt.Errorf("an archive of an unknown kind, %q", m.Kind)
	}
	return m, nil
}

// archiveFolder is the folder a library's files lie under in its archive,
// and the part of the archive's file name that tells it from the others: the
// library's name, but for what no disk or zip tool takes in a name.
func archiveFolder(library string) string {
	name := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-_.", r) {
			return r
		}
		return '-'
	}, library)
	if name = strings.Trim(name, "-."); name == "" {
		return "library"
	}
	return name
}
