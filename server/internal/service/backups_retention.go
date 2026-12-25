package service

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// Which archives stay: the retention policy, and what it must not take,
// since an older archive can hold what every newer one lacks.

// backupFailedKept is how many backups that saved nothing stay listed, of
// those newer than the last that did.
const backupFailedKept = 5

// keptArchive is an archive the retention policy judges, by the newest
// backup's part that has it.
type keptArchive struct {
	*BackupPart
	// keep says the count leaves it, and stays that the bytes do too.
	keep, stays bool
}

// ownArchives are the archives in the folder that are the policy's to
// judge, each once and newest first: in the order backups last pointed at
// them. Those of another server, and those somebody put there, are not.
func ownArchives(rows []Backup, files folderFiles) []*keptArchive {
	seen := map[string]bool{}
	for i := range rows {
		for _, p := range rows[i].Parts {
			if rows[i].Origin == originImported || p.ByHand {
				seen[p.FileName] = true
			}
		}
	}
	var own []*keptArchive
	for i := range rows {
		for j := range rows[i].Parts {
			if p := &rows[i].Parts[j]; rows[i].State != backupStateRunning && files.hold(p) && !seen[p.FileName] {
				seen[p.FileName] = true
				own = append(own, &keptArchive{BackupPart: p})
			}
		}
	}
	return own
}

// newestFirst puts the backup latest at the head of rows: it is the newest,
// whatever a clock that ran ahead once has dated later.
func newestFirst(rows []Backup, latest string) []Backup {
	if i := slices.IndexFunc(rows, func(bk Backup) bool { return bk.ID == latest }); i > 0 {
		bk := rows[i]
		rows = slices.Insert(slices.Delete(rows, i, i+1), 0, bk)
	}
	return rows
}

// lostTooMany reports whether an archive that lacks lost of an older one's
// files lacks what a disk of a pool may have held: over a tenth. Podcast
// downloads come and go by themselves.
func lostTooMany(media string, lost, files int) bool {
	return media != mediaPodcast && lost*10 > files
}

// judge compares p, the part a run has just settled for a library, with the
// older archives of it that the policy could let go, by the files they
// hold. One that holds too much of what p lacks is to stay, as is one a
// file restore did not bring all files back from while p lacks any, and p
// says so for as long as it does. Those that hold nothing p lacks are the
// run's spare; no other may go. fresh says that p was written just now:
// what it lost against the archive before it is said once, whatever is
// kept. When they cannot be compared p says what it did.
func (b *Backups) judge(ctx context.Context, run *backupRun, bk *Backup, p *BackupPart, fresh bool) (err error) {
	was := p.Older
	p.Older = nil
	var older []*keptArchive
	defer func() {
		if err != nil {
			p.Older = was
		}
		p.tellOlder(func(file string) *BackupPart {
			if i := slices.IndexFunc(older, func(a *keptArchive) bool { return a.FileName == file }); i >= 0 {
				return older[i].BackupPart
			}
			return nil
		})
	}()
	rows, err := b.allBackups(ctx)
	if err != nil {
		return err
	}
	files, err := b.folderFiles(ctx)
	if err != nil {
		return err
	}
	keep := b.Settings.backupKeep(ctx)
	sizes := map[string]int64{}
	for _, q := range bk.Parts {
		if q.Kind == partAudio && q.held() {
			sizes[q.FileName] = q.SizeBytes
		}
	}
	for _, a := range ownArchives(newestFirst(rows, bk.ID), files) {
		if a.Kind == partAudio {
			sizes[a.FileName] = a.SizeBytes
		}
		if a.Library == p.Library && a.Kind == partAudio && a.FileName != p.FileName {
			older = append(older, a)
		}
	}
	total := int64(0)
	for _, size := range sizes {
		total += size
	}
	full := keep.audioBytes > 0 && total > keep.audioBytes
	// Those the policy could let go, and those it keeps anyway.
	var past, counted []*keptArchive
	for i, a := range older {
		if full || keep.audioCount > 0 && i+1 >= keep.audioCount {
			past = append(past, a)
		} else {
			counted = append(counted, a)
		}
	}
	stayed := map[string]bool{}
	for _, o := range was {
		if o.Why == olderKept {
			stayed[o.File] = true
		}
	}
	if !fresh && len(past) == len(stayed) && !slices.ContainsFunc(past, func(a *keptArchive) bool { return !stayed[a.FileName] }) {
		// Nothing moved since they were compared last.
		for _, o := range was {
			if o.Why == olderTold {
				o.Why = olderCounted
			}
			p.Older = append(p.Older, o)
		}
		return nil
	}
	if len(older) == 0 {
		return nil
	}
	// Those that stay anyway come first: what they hold is not lost. Then
	// the one with the most files, which holds the most of what is.
	slices.SortStableFunc(past, func(x, y *keptArchive) int { return y.Files - x.Files })
	older = slices.Concat(counted, past)
	owed := b.owedArchives(ctx)
	var looks []archiveLook
	for i, a := range older {
		looks = append(looks, archiveLook{path: b.archivePath(a.FileName), counted: i < len(counted), owed: slices.Contains(owed, a.FileName)})
	}
	compared := make(chan []archiveLack, 1)
	newest, media := b.archivePath(p.FileName), p.Media
	if err := b.apart(ctx, func(ctx context.Context, beat func()) error {
		lacks, err := compareArchives(ctx, newest, looks, func(lost, files int) bool { return lostTooMany(media, lost, files) }, beat)
		compared <- lacks
		return err
	}); err != nil {
		return err
	}
	var settled []string
	for n, lack := range <-compared {
		a := older[n]
		if lack.settled {
			settled = append(settled, a.FileName)
		}
		o := olderArchive{File: a.FileName, Lost: lack.lost, Why: olderKept}
		switch {
		case lack.err != nil:
			b.log.Warn("an older archive of a library could not be compared with the newest and stays", "file", a.FileName, "err", lack.err)
			o.Why = olderDamaged
		case !lack.holds:
			run.spare[a.FileName] = true
			continue
		case looks[n].counted && n == 0 && fresh && lack.lost > 0:
			o.Why = olderTold
		case looks[n].counted:
			o.Why = olderCounted
		}
		p.Older = append(p.Older, o)
	}
	if len(settled) > 0 {
		b.filesMu.Lock()
		defer b.filesMu.Unlock()
		return b.noteOwed(ctx, nil, settled)
	}
	return nil
}

// owedArchives are the archives a file restore was asked for from which not
// every file is known to be back.
func (b *Backups) owedArchives(ctx context.Context) []string {
	var owed []string
	if raw, err := b.db.SettingGet(ctx, settingBackupOwed); err == nil {
		_ = json.Unmarshal([]byte(raw), &owed)
	}
	return owed
}

// noteOwed adds archives to those, or takes them out. The caller holds
// filesMu, under which retention reads them.
func (b *Backups) noteOwed(ctx context.Context, add, settled []string) error {
	rows, err := b.allBackups(ctx)
	if err != nil {
		return err
	}
	owed := slices.DeleteFunc(append(b.owedArchives(ctx), add...), func(name string) bool {
		return slices.Contains(settled, name) || !slices.ContainsFunc(rows, func(bk Backup) bool { return bk.pointsAt(name) })
	})
	slices.Sort(owed)
	return b.db.SettingSet(ctx, settingBackupOwed, marshalJSON(slices.Compact(owed)), b.now().UnixNano())
}

// archiveLook is an older archive to be compared with the newest. counted
// is one the policy keeps anyway, and owed one of owedArchives.
type archiveLook struct {
	path          string
	counted, owed bool
}

// archiveLack is what the newest archive lacks of an older one: unread
// files that could not be read when it was made, and lost others, 0 where
// those are too few to speak of. holds says that the older one is to stay
// for them, and settled that the newest has all of one that was owed.
type archiveLack struct {
	lost, unread   int
	holds, settled bool
	err            error
}

// compareArchives says of each archive in looks what the one at newest
// lacks of it. What one that stays holds is not lost to those after it.
func compareArchives(ctx context.Context, newest string, looks []archiveLook, tooMany func(lost, files int) bool, beat func()) ([]archiveLack, error) {
	has, err := readArchived(ctx, newest, beat)
	if err != nil {
		return nil, err
	}
	alone := &archivedFiles{files: maps.Clone(has.files), unread: has.unread}
	var out []archiveLack
	for _, look := range looks {
		theirs, err := readArchived(ctx, look.path, beat)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			out = append(out, archiveLack{err: err})
			continue
		}
		against := has
		if look.owed {
			// Another older one that has them too could go.
			against = alone
		}
		lack := against.lacks(theirs)
		lack.settled = look.owed && lack.lost+lack.unread == 0
		if !look.owed && !tooMany(lack.lost, len(theirs.files)) {
			lack.lost = 0
		}
		if lack.holds = lack.lost+lack.unread > 0; lack.holds || look.counted {
			maps.Copy(has.files, theirs.files)
		}
		out = append(out, lack)
	}
	return out, nil
}

// archivedFiles are the files an archive holds whole, by their path in the
// library, and the files and folders that could not be read when it was
// made, a folder with a slash after it.
type archivedFiles struct {
	files  map[string]archivedStat
	unread map[string]bool
}

// archivedStat is what a file keeps that is moved to another folder.
type archivedStat struct {
	size     uint64
	modified int64
}

func readArchived(ctx context.Context, path string, beat func()) (*archivedFiles, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	m, err := manifestOf(&zr.Reader)
	if err != nil {
		return nil, err
	}
	a := &archivedFiles{files: make(map[string]archivedStat, len(zr.File)), unread: map[string]bool{}}
	for _, name := range m.Unread {
		a.unread[name] = true
	}
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		beat()
		if rel, ok := strings.CutPrefix(f.Name, m.Folder+"/"); ok {
			a.files[rel] = archivedStat{f.UncompressedSize64, f.Modified.Unix()}
		}
	}
	for _, name := range m.PartRead {
		delete(a.files, name)
	}
	return a, nil
}

// lacks counts the files of older that a has not. One that a has under
// another path, with the size and time it had, was moved, and one that is
// empty now is not what it was.
func (a *archivedFiles) lacks(older *archivedFiles) archiveLack {
	var lack archiveLack
	moved := map[archivedStat]int{}
	for rel, st := range a.files {
		if _, both := older.files[rel]; !both {
			moved[st]++
		}
	}
	for rel, st := range older.files {
		got, both := a.files[rel]
		switch {
		case both && (got.size > 0 || st.size == 0):
		case moved[st] > 0:
			moved[st]--
		case a.missedFor(rel):
			lack.unread++
		default:
			lack.lost++
		}
	}
	return lack
}

// missedFor reports whether rel, or a folder it lies in, could not be read.
func (a *archivedFiles) missedFor(rel string) bool {
	if a.unread[rel] {
		return true
	}
	for i := range rel {
		if rel[i] == '/' && a.unread[rel[:i+1]] {
			return true
		}
	}
	return false
}

// applyRetention deletes what the policy no longer keeps. The databases'
// archives go past the count, oldest first, then past the bytes, never the
// newest. Each library's are counted by themselves, never the newest, and
// of the others only spare ones go, which the run of the backup latest
// found to hold nothing the newest lacks, unless a file restore was asked
// for from one since. One that is not in the folder counts for nothing:
// with its drive away, it must not push out the copy there is. One a
// restore needs waits. Backups that saved nothing go once a newer one did,
// but for a few.
func (b *Backups) applyRetention(ctx context.Context, latest string, spare map[string]bool) error {
	b.filesMu.Lock()
	defer b.filesMu.Unlock()
	keep := b.Settings.backupKeep(ctx)
	rows, err := b.allBackups(ctx)
	if err != nil {
		return err
	}
	rows = newestFirst(rows, latest)
	files, err := b.folderFiles(ctx)
	if err != nil {
		return err
	}
	if err := b.noteAbsent(ctx, rows, latest, files); err != nil {
		return err
	}
	staged, restoring, err := b.archivesInUse(ctx)
	if err != nil {
		return err
	}
	own, owed := ownArchives(rows, files), b.owedArchives(ctx)
	at := map[string]int{}
	for _, a := range own {
		i, limit := at[a.Library], keep.audioCount
		if a.Kind == partDatabases {
			limit = keep.count
		}
		a.keep, a.stays = limit <= 0 || i < limit, i == 0
		if a.Kind == partAudio && (!spare[a.FileName] || slices.Contains(owed, a.FileName)) {
			a.stays = true
		}
		a.keep = a.keep || a.stays
		at[a.Library]++
	}
	drop := map[string]bool{}
	trim := func(kind string, bytes int64) {
		var kept []*keptArchive
		var total int64
		for _, a := range own {
			if a.Kind != kind {
				continue
			}
			if !a.keep {
				drop[a.FileName] = true
				continue
			}
			kept = append(kept, a)
			total += a.SizeBytes
		}
		for _, a := range slices.Backward(kept) {
			if bytes > 0 && total > bytes && !a.stays {
				drop[a.FileName] = true
				total -= a.SizeBytes
			}
		}
	}
	trim(partDatabases, keep.bytes)
	trim(partAudio, keep.audioBytes)
	delete(drop, staged.FileName)
	for name := range restoring {
		delete(drop, name)
	}
	var names []string
	for name := range drop {
		names = append(names, name)
	}
	gone, err := b.dropArchives(ctx, rows, drop, "")
	if len(names) > 0 {
		slices.Sort(names)
		b.Audit.Record(ctx, nil, "backup.retention", AuditTarget{Kind: "backup"},
			map[string]any{"deleted": gone, "fileNames": names, "keepCount": keep.count, "keepBytes": keep.bytes,
				"audioKeepCount": keep.audioCount, "audioKeepBytes": keep.audioBytes})
	}
	if err != nil {
		return err
	}
	return b.dropEmpty(ctx, rows)
}

// folderEmptiedFor is how long a folder that lost all its archives counts as
// one something empties: a job that does it once a month is found out anew
// each time, and a bigger disk in the old one's port is one like any other
// after that.
const folderEmptiedFor = 40 * 24 * time.Hour

// lastSeen is the backup folder as a run left it: its path and the disk it
// is on, the archive of the databases the run wrote, and all there were.
// EmptiedAtNS is when a run last found it without any of the archives
// before, on the same disk: something moves them to another machine, say.
type lastSeen struct {
	Dir         string   `json:"dir"`
	Disk        uint64   `json:"disk,omitempty"`
	Wrote       string   `json:"wrote"`
	Names       []string `json:"names"`
	EmptiedAtNS int64    `json:"emptiedAtNs,omitempty"`
}

func (b *Backups) lastSeen(ctx context.Context) lastSeen {
	var seen lastSeen
	if raw, err := b.db.SettingGet(ctx, settingBackupSeen); err == nil {
		_ = json.Unmarshal([]byte(raw), &seen)
	}
	return seen
}

// folderDisk numbers the disk the backup folder is on, zero for not known.
func (b *Backups) folderDisk() uint64 {
	info, err := os.Stat(b.dir)
	if err != nil {
		return 0
	}
	return b.disk(info)
}

// gone reports whether the folder has no archive at all, those the backup
// but wrote aside, where a backup still holds one that seen names.
func (seen *lastSeen) gone(rows []Backup, files folderFiles, but string) bool {
	missed := false
	own := map[string]bool{}
	for i := range rows {
		for _, p := range rows[i].Parts {
			switch {
			case !p.held():
			case rows[i].ID == but:
				own[p.FileName] = p.State == partDone
			case slices.Contains(seen.Names, p.FileName):
				missed = true
			}
		}
	}
	for name := range files {
		if !own[name] {
			return false
		}
	}
	return missed
}

// strangeFolder reports whether the backup folder stands on another disk
// than after the last backup, with none of its archives: its drive is not
// mounted, most likely, or it is a new one. What the backup but wrote there
// does not count.
func (b *Backups) strangeFolder(ctx context.Context, but string) bool {
	seen, disk := b.lastSeen(ctx), b.folderDisk()
	if seen.Dir != b.dir || seen.Disk == 0 || disk == 0 || disk == seen.Disk {
		return false
	}
	if seen.EmptiedAtNS > 0 && b.now().Sub(time.Unix(0, seen.EmptiedAtNS)) < folderEmptiedFor {
		return false
	}
	rows, err := b.allBackups(ctx)
	if err != nil {
		return false
	}
	files, err := b.folderFiles(ctx)
	return err == nil && seen.gone(rows, files, but)
}

// noteAbsent notes, on the backups that hold them, the archives somebody
// took out of the folder since the last run, so that one put back later is
// left alone. Without the archive that run wrote it is another folder: a
// bare mount point, or the other of two disks used in turns.
func (b *Backups) noteAbsent(ctx context.Context, rows []Backup, latest string, files folderFiles) error {
	seen, disk := b.lastSeen(ctx), b.folderDisk()
	if _, same := files[seen.Wrote]; same {
		for i := range rows {
			moved := false
			for j := range rows[i].Parts {
				if p := &rows[i].Parts[j]; p.held() && !p.ByHand && !files.hold(p) && slices.Contains(seen.Names, p.FileName) {
					p.ByHand, moved = true, true
				}
			}
			if !moved {
				continue
			}
			if err := b.db.UpdateBackup(ctx, rows[i].row()); err != nil && !errors.Is(err, wdb.ErrNotFound) {
				return err
			}
		}
	}
	i := slices.IndexFunc(rows, func(bk Backup) bool { return bk.ID == latest })
	if i < 0 || !rows[i].Parts[0].held() {
		return nil
	}
	now, emptied := b.now().UnixNano(), int64(0)
	if seen.Dir == b.dir {
		if emptied = seen.EmptiedAtNS; disk == seen.Disk && seen.gone(rows, files, latest) {
			emptied = now
		}
	}
	seen = lastSeen{Dir: b.dir, Disk: disk, Wrote: rows[i].Parts[0].FileName, Names: slices.Sorted(maps.Keys(files)), EmptiedAtNS: emptied}
	return b.db.SettingSet(ctx, settingBackupSeen, marshalJSON(seen), now)
}

// dropArchives deletes the archives in drop, then says so on the backups
// that held them, in that order: a crash between the two leaves a row
// whose archive is missing, never an archive no row knows. A backup left
// holding nothing a newer one does not goes too, as the backup whole does.
// It answers the ids of those that went. rows are all of them, newest
// first, and the caller holds filesMu.
func (b *Backups) dropArchives(ctx context.Context, rows []Backup, drop map[string]bool, whole string) ([]string, error) {
	ctx = context.WithoutCancel(ctx)
	for name := range drop {
		if err := os.Remove(b.archivePath(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if len(drop) > 0 {
		backupFsyncDir(b.dir)
	}
	var gone []string
	newer := map[string]bool{}
	for i := range rows {
		bk := &rows[i]
		moved, holds := false, false
		for j := range bk.Parts {
			p := &bk.Parts[j]
			switch {
			case !p.held():
			case drop[p.FileName]:
				// What it lacked went with it.
				*p, moved = BackupPart{Kind: p.Kind, Library: p.Library, Media: p.Media, State: partRemoved,
					FileName: p.FileName, SizeBytes: p.SizeBytes, WrittenAtNS: p.WrittenAtNS}, true
			case !newer[p.FileName]:
				holds = true
			}
		}
		if bk.ID == whole || moved && !holds && bk.State != backupStateRunning {
			if err := b.db.DeleteBackup(ctx, bk.ID); err != nil && !errors.Is(err, wdb.ErrNotFound) {
				return gone, err
			}
			gone = append(gone, bk.ID)
			continue
		}
		if moved {
			if err := b.db.UpdateBackup(ctx, bk.row()); err != nil && !errors.Is(err, wdb.ErrNotFound) {
				return gone, err
			}
		}
		for _, p := range bk.Parts {
			if p.held() {
				newer[p.FileName] = true
			}
		}
	}
	return gone, nil
}

// dropEmpty forgets the backups that saved nothing and are old news.
func (b *Backups) dropEmpty(ctx context.Context, rows []Backup) error {
	kept, saved := 0, false
	for _, bk := range rows {
		empty := bk.State == backupStateFailed || bk.State == backupStateCanceled
		for _, p := range bk.Parts {
			empty = empty && p.FileName == ""
		}
		switch {
		case !empty:
			saved = saved || bk.State == backupStateDone
			continue
		case !saved && kept < backupFailedKept:
			kept++
			continue
		}
		if err := b.db.DeleteBackup(ctx, bk.ID); err != nil && !errors.Is(err, wdb.ErrNotFound) {
			return err
		}
	}
	return nil
}
