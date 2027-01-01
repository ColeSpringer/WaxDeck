package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/colespringer/waxbin/inbox"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxdeck/server/internal/match"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// fileBack is a file an import brought into the library, as its undo finds it: the
// upload it came with, none once the account that sent it is deleted, its row in the
// library and the folder it lies in, "" once it is not there, and whether it is in
// staging again.
type fileBack struct {
	doc    *reviewTrackDoc
	upload wdb.Upload
	file   model.PID
	folder string
	staged bool
}

// name is what a warning calls the file: its name in the library, as a download
// was staged under none of its own.
func (f *fileBack) name() string { return filepath.Base(cmp.Or(f.doc.Dst, f.doc.Path)) }

// filesBack finds the files an undo takes out of the library. It refuses where one is
// in a library that takes no writes, and where none is there any more.
func (l *Ingest) filesBack(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload) ([]fileBack, error) {
	rows, err := l.db.ListUploadsByReviewEntry(ctx, entry.ID)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	uploads := make(map[string]wdb.Upload, len(rows))
	for _, r := range rows {
		uploads[r.StagingPath] = r
	}
	trash := sync.OnceValues(func() ([]model.TrashEntry, error) { return l.lib.Trash(ctx, true, 0) })
	var files []fileBack
	gone := true
	for i := range payload.Tracks {
		doc := &payload.Tracks[i]
		if doc.FilePID == "" {
			continue
		}
		f := fileBack{doc: doc, upload: uploads[doc.Path]}
		file, err := l.importedFileOf(ctx, entry.ID, doc, trash)
		if err != nil {
			return nil, err
		}
		if file != nil {
			if err := l.Settings.checkPathWritable(ctx, string(file.Path)); err != nil {
				return nil, err
			}
			f.file, f.folder = file.PID, filepath.Dir(string(file.Path))
		} else if f.upload.ID != "" {
			_, err := os.Stat(l.uploadFinalPath(f.upload))
			f.staged = err == nil
		}
		gone = gone && f.file == "" && !f.staged
		files = append(files, f)
	}
	if len(files) > 0 && gone {
		return nil, errSongsGone()
	}
	return files, nil
}

// errSongsGone refuses the undo of an import with nothing left of it to take out, and
// a decision over the library's own songs that none of is there to write.
func errSongsGone() *Error {
	return &Error{Kind: KindConflict, Msg: "none of the entry's songs is in the library any more",
		Params: map[string]string{"reason": "songs-gone"}}
}

// importedFileOf is the file of the library an import made of a track, nil where that
// one is gone, missing on disk or holds other audio by now. One restored from the
// trash has a new row, and is found by its audio at its place, or where trash says an
// organize had taken it, where no other entry brought it in. By its audio alone it
// could be the owner's own copy.
func (l *Ingest) importedFileOf(ctx context.Context, entryID string, doc *reviewTrackDoc, trash func() ([]model.TrashEntry, error)) (*model.File, error) {
	file, err := l.lib.File(ctx, model.PID(doc.FilePID))
	if err == nil {
		if _, err := os.Stat(string(file.Path)); errors.Is(err, fs.ErrNotExist) || otherAudio(doc.Essence, file.EssenceHash) {
			return nil, nil
		}
		return file, nil
	}
	if KindOf(classify(err)) != KindNotFound {
		return nil, classify(err)
	}
	file, _, err = l.fileAt(ctx, doc.Essence, doc.Dst)
	if file == nil && err == nil {
		var places []string
		if places, err = restoredTo(doc, trash); err == nil && len(places) > 0 {
			file, _, err = l.fileAt(ctx, doc.Essence, places...)
		}
	}
	if file == nil || err != nil {
		return nil, err
	}
	if other, err := l.db.OtherEntryNamesFile(ctx, entryID, string(file.PID)); err != nil || other {
		return nil, err
	}
	return file, nil
}

// otherAudio reports that two hashes of a file's audio tell of different audio. One of
// the whole file changes with its tags, and one counted another way tells nothing.
func otherAudio(was, now string) bool {
	how, _, _ := strings.Cut(was, ":")
	nowHow, _, _ := strings.Cut(now, ":")
	return was != now && how == nowHow && strings.Contains(how, "/")
}

// restoredTo is where the files of a track's song that held its audio were restored
// to from the trash.
func restoredTo(doc *reviewTrackDoc, trash func() ([]model.TrashEntry, error)) ([]string, error) {
	entries, err := trash()
	if err != nil {
		return nil, classify(err)
	}
	var out []string
	for _, e := range entries {
		if _, its := e.Item(model.PID(doc.PID)); its && e.RestoredAt > 0 && e.EssenceHash == doc.Essence {
			out = append(out, string(e.OrigPath))
		}
	}
	return out, nil
}

// fileAt is the file of the library that holds an audio at one of places, with the
// item it backs. Nil is for none.
func (l *Ingest) fileAt(ctx context.Context, essence string, places ...string) (*model.File, *model.ItemView, error) {
	items, err := l.lib.ItemsByEssence(ctx, essence)
	if err != nil {
		return nil, nil, classify(err)
	}
	for _, it := range items {
		files, err := l.lib.ItemFiles(ctx, it.PID)
		if err != nil {
			return nil, nil, classify(err)
		}
		for _, f := range files {
			if slices.Contains(places, string(f.Path)) {
				file, err := l.lib.File(ctx, f.FilePID)
				return file, it, classify(err)
			}
		}
	}
	return nil, nil, nil
}

// takeFilesBack moves files out of the library to where they were staged and says of
// each that stays why. Where none went and a later try may take one, it refuses.
func (l *Ingest) takeFilesBack(ctx context.Context, files []fileBack, said *undoWords) error {
	// What else a folder holds follows its files where one call takes them all to one
	// place, and each goes to a staging folder of its own. So the first of each folder
	// is asked for by itself, after the others.
	var firsts, others []inbox.TakeBackFile
	folders := map[string]bool{}
	for i := range files {
		f := &files[i]
		switch {
		case f.staged:
		case f.file == "":
			said.add(everyones(f.name() + ": its file is not in the library any more, so it could not go back to the queue"))
		case f.upload.ID == "":
			said.add(everyones(f.name() + ": the account that sent it is gone, so it stays in the library"))
		default:
			back := inbox.TakeBackFile{FilePID: f.file, Dst: l.uploadFinalPath(f.upload)}
			if folders[f.folder] {
				others = append(others, back)
			} else {
				folders[f.folder], firsts = true, append(firsts, back)
			}
		}
	}
	if len(firsts) == 0 {
		return nil
	}
	// Last first: as a book's first part goes WaxBin makes the next its first, and takes
	// that one for changed for the rest of the call.
	var calls [][]inbox.TakeBackFile
	if len(others) > 0 {
		slices.Reverse(others)
		calls = append(calls, others)
	}
	for _, f := range slices.Backward(firsts) {
		calls = append(calls, []inbox.TakeBackFile{f})
	}
	if err := l.stopHere("take back"); err != nil {
		return err
	}
	became := map[model.PID]inbox.TakenBack{}
	var err error
	release := l.Roots.holdWatcher()
	for _, call := range calls {
		var rep *inbox.TakeBackReport
		rep, err = l.lib.TakeBack(ctx, call)
		for _, r := range rep.Files {
			became[r.FilePID] = r
		}
		if err != nil {
			break
		}
	}
	release()
	var refusal *Error
	for i := range files {
		f := &files[i]
		r, got := became[f.file]
		if !got || f.staged {
			continue
		}
		if r.Code == "" {
			f.staged = true
			continue
		}
		words, refuses := l.staysWords(f.name(), r, said.readers)
		said.add(words)
		// What a later try can mend is the one to say.
		if refuses != nil && (refusal == nil || refusal.Params["reason"] == "songs-gone") {
			refusal = refuses
		}
	}
	switch {
	case err != nil:
		return classifyMutation(err)
	case refusal != nil && !anyStaged(files):
		return refusal
	}
	return nil
}

func anyStaged(files []fileBack) bool {
	return slices.ContainsFunc(files, func(f fileBack) bool { return f.staged })
}

// staysWords says why a file asked back stays in the library, and how an undo that
// takes none is refused for it, nil where no later try would take it either.
func (l *Ingest) staysWords(name string, r inbox.TakenBack, readers decisionReaders) (decisionWarning, *Error) {
	switch r.Code {
	case inbox.TakeBackRip:
		return everyones(name + ": it plays the tracks of its cue sheet, so it stays in the library"), nil
	case inbox.TakeBackNotImported:
		return everyones(name + ": its library no longer lets the server move files, so it stays there"), nil
	case inbox.TakeBackReadOnly:
		return everyones(name + ": its library is read-only, so it stays there"), &Error{Kind: KindReadOnly, Msg: errReadOnly("this library").Error()}
	case inbox.TakeBackGone, inbox.TakeBackUnknown:
		return everyones(name + ": its file is not in the library any more, so it could not go back to the queue"), errSongsGone()
	case inbox.TakeBackChanged:
		return everyones(name + ": another program changed it since the library last read it, so it stays there"), &Error{Kind: KindConflict,
			Msg:    name + ": another program changed it since the library last read it. Scan the library, then try again",
			Params: map[string]string{"reason": "file-changed"}}
	}
	opening := name + ": it could not be moved back: "
	refuses := &Error{Kind: KindConflict, Msg: opening + l.failureWords(r.Reason)}
	if cause := l.Roots.storageRefused(r.Reason); cause != "" {
		refuses = &Error{Kind: KindStorageUnwritable, Msg: opening + cause}
	}
	return l.errorWarning(readers, opening, errors.New(r.Reason)), refuses
}

// sentInAgain makes an import what it was before its decision, as far as its files are
// in staging again: their tracks as they were delivered, and the medium, title and
// picture it was sent in with. One that asked not to be identified imported itself, and
// waits for a person now. It answers where the files are by their uploads.
func (l *Ingest) sentInAgain(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload, files []fileBack, said *undoWords) map[string]string {
	payload.ImportStalled = payload.ImportStalled || payload.IdentifyDeclined
	staged := map[string]string{}
	medium := ""
	for i := range files {
		if f := &files[i]; f.staged {
			l.stageAgain(ctx, f, said)
			staged[f.upload.ID], medium = f.doc.Path, f.upload.MediaType
		}
	}
	if len(staged) == 0 {
		return nil
	}
	if !anyLanded(payload.Tracks) {
		l.setMedium(ctx, entry, payload, medium)
	}
	entry.ArtRef = l.openingArtRef(ctx, entry, payload.Tracks)
	return staged
}

// stageAgain makes of a file in staging again the track it was as it was delivered.
func (l *Ingest) stageAgain(ctx context.Context, f *fileBack, said *undoWords) {
	doc := f.doc
	if !doc.heldBefore() {
		doc.Was = doc.PID
	}
	doc.Path = l.uploadFinalPath(f.upload)
	doc.PID, doc.FilePID, doc.Essence, doc.Dst = "", "", "", ""
	doc.Imported, doc.Joined, doc.Revived = false, false, false
	if len(doc.Delivered) > 0 {
		if err := l.writeDelivered(ctx, doc); err != nil {
			said.add(l.errorWarning(said.readers, f.name()+": tags not written: ", err))
		} else {
			doc.Delivered = nil
		}
	}
	tags, _, err := parseFileTags(ctx, doc.Path)
	if err != nil {
		l.log.Warn("reading a file an undo staged again", "upload", f.upload.ID, "err", err)
		return
	}
	doc.Tags, doc.Title, doc.Artist = tags, firstNonEmpty(tags["TITLE"], doc.Title), stagedArtist(tags)
	doc.TrackNo, doc.DiscNo = match.ParseOrdinal(tags["TRACKNUMBER"]), match.ParseOrdinal(tags["DISCNUMBER"])
}

// writeDelivered writes back into a staged file the tags a book's details were written
// over (stampBookUnit).
func (l *Ingest) writeDelivered(ctx context.Context, doc *reviewTrackDoc) error {
	file, err := waxlabel.ParseFile(ctx, doc.Path)
	if err != nil {
		return fmt.Errorf("parsing %s: %w", filepath.Base(doc.Path), err)
	}
	ed := file.Edit()
	for key, was := range doc.Delivered {
		switch artists := stagedArtists(doc.Tags); {
		case was == "":
			ed.Clear(tag.Key(key))
		case key == "ARTIST" && len(artists) > 1:
			ed.Set(tag.Artist, artists...)
		default:
			ed.Set(tag.Key(key), was)
		}
	}
	return saveTagEdit(ctx, l.log, ed, doc.Path)
}

// undoRefused notes that an undo that had begun was refused to whoever asked for it:
// it is theirs to ask again, and no start goes on with it.
func (l *Ingest) undoRefused(ctx context.Context, id string) {
	entry, err := l.db.ReviewEntryByID(ctx, id)
	var snap reviewSnapshot
	if err == nil && entry.Snapshot != "" {
		err = json.Unmarshal([]byte(entry.Snapshot), &snap)
	}
	if err == nil && snap.Undoing {
		snap.Refused = true
		err = l.keepUndo(ctx, &entry, snap)
	}
	if err != nil {
		l.log.Warn("recording a refused undo", "entry", id, "err", err)
	}
}

// finishUndo ends the undo of a decided entry that a stop cut off. One that meets
// another job holding the catalog waits for it, as a declined import does.
func (l *Ingest) finishUndo(ctx context.Context, entry *wdb.ReviewEntry) {
	var snap reviewSnapshot
	if entry.Snapshot == "" || json.Unmarshal([]byte(entry.Snapshot), &snap) != nil || !snap.Undoing || snap.Refused {
		return
	}
	switch _, err := l.revertEntry(ctx, entry, nil); {
	case KindOf(err) == KindCatalogBusy || isEntryBusy(err):
		l.waitingForCatalog.Store(entry.ID, struct{}{})
	case err != nil:
		l.log.Warn("finishing an undo a stop cut off", "entry", entry.ID, "err", err)
	default:
		l.log.Info("finished an undo a stop cut off", "entry", entry.ID)
	}
}

// settleImports finds the files of the imports a stop cut off after they moved, whose
// entries name none of them. Such an entry waits with them landed, as one a decision
// stopped on.
func (l *Ingest) settleImports(ctx context.Context) {
	ids, err := l.db.ReviewEntriesMidImport(ctx)
	if err != nil {
		l.log.Warn("listing imports a stop cut off", "err", err)
	}
	for _, id := range ids {
		if err := l.settleImport(ctx, id); err != nil {
			l.log.Warn("finding the files of an import a stop cut off", "entry", id, "err", err)
		}
	}
}

func (l *Ingest) settleImport(ctx context.Context, id string) error {
	release, ok := l.claimEntry(id)
	if !ok {
		return nil
	}
	defer release()
	entry, err := l.db.ReviewEntryByID(ctx, id)
	if err != nil || entry.Status != reviewPending {
		return err
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(entry.Payload), &payload); err != nil {
		return err
	}
	found := map[*reviewTrackDoc]*model.ItemView{}
	for i := range payload.Tracks {
		doc := &payload.Tracks[i]
		if doc.Essence == "" || doc.Imported {
			continue
		}
		if _, err := os.Stat(doc.Path); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		file, it, err := l.fileAt(ctx, doc.Essence, doc.Dst)
		if err != nil {
			return err
		}
		if file == nil {
			l.log.Warn("a file an import was moving is neither staged nor in the library", "entry", id, "file", filepath.Base(doc.Path))
			continue
		}
		found[doc] = it
		doc.FilePID = string(file.PID)
	}
	if len(found) == 0 {
		return nil
	}
	own := ownTracks(&payload)
	landed := map[string]importedFile{}
	for doc, it := range found {
		// As the decision had them land, whatever medium the entry was sent in as.
		l.setMedium(ctx, &entry, &payload, mediaTypeForKind(it.Kind))
		if doc.Joined, doc.Revived, err = l.joinedItem(ctx, &entry, &payload, doc, it, own); err != nil {
			return err
		}
		doc.Imported, doc.PID, doc.Rip = true, string(it.PID), it.Virtual
		landed[doc.Path] = importedFile{pid: doc.PID, essence: doc.Essence, joined: doc.Joined}
	}
	l.persistDecideProgress(ctx, &entry, &payload)
	l.settleImportedUploads(ctx, &entry, payload.Tracks, landed)
	l.log.Info("found the files of an import a stop cut off", "entry", id, "files", len(found))
	return nil
}

// joinedItem reports of an item a cut-off import's file landed on what the import's own
// answer would have said (landedItem): whether the library had it, and whether the file
// brought it back. One with files of others was there, and one older than the entry
// came back.
func (l *Ingest) joinedItem(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload, doc *reviewTrackDoc, it *model.ItemView, own []string) (joined, revived bool, err error) {
	mine := slices.Contains(own, string(it.PID))
	if !mine && doc.Was == string(it.PID) {
		if mine, err = l.wasOwn(ctx, entry.ID, doc.Was); err != nil {
			return false, false, err
		}
	}
	if mine {
		return false, doc.Was != "", nil
	}
	files, err := l.lib.ItemFiles(ctx, it.PID)
	if err != nil {
		return false, false, classify(err)
	}
	for _, f := range files {
		if !slices.ContainsFunc(payload.Tracks, func(d reviewTrackDoc) bool { return d.FilePID == string(f.FilePID) }) {
			return true, false, nil
		}
	}
	if it.CreatedAt >= entry.CreatedAtNS {
		return false, false, nil
	}
	return !l.takesBack(ctx, l.importCurator(ctx, nil, entry), it.Kind, it.PID), true, nil
}
