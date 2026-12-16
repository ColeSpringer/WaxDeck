# Upstream requests

The standing list of things WaxDeck wants from the sibling Wax repos.
Every entry is a candidate for whenever upstream work is next
scheduled; nothing here implies timing, and none of it is a WaxDeck
prerequisite (each entry notes the shipped workaround WaxDeck runs on
today). Agents: when you defer something because it needs upstream
support, add it here in the same change; do not bury it in a progress
note.

## WaxBin

- **A unit plan records one origin for all its files.**
  `ImportAcquiredUnit` takes the origin on `AcquiredMeta`, and
  `ApplyImport` records that one `Plan.Acquisition` on every file it
  lands, so a YouTube playlist downloaded as an album, each track from
  its own video's address, cannot record each track's address with its
  file; setting it afterwards with `SetAcquisition` notes an owed
  acquisition tag write on every track. Wanted: an origin per
  `AcquiredFile` (or per action) that the apply records with that file.
  Shipped workaround: WaxDeck plans the unit once, then applies it as
  one plan per address in plan order, each carrying that address as its
  `Acquisition`; a failure in a later one leaves the earlier ones
  landed, for the retry to resume.
- **A part landing at a book's end unfinishes its listeners silently.**
  `unfinishForArrivalTx` (store/sqlite/fold.go) clears `finished` with
  no `play_state` row, unlike every place the catalog moves itself
  (`playStateMovedTx`), and a part at the end shifts no place that would
  log one. Real use: a multi-part audiobook whose last part downloads
  after the listener reached the end of the others, which marked it
  finished; their other devices keep showing it finished. Wanted: the
  same `play_state` row when the clear changes one. Shipped workaround:
  none; the holder's next write of the book refreshes their devices.
- **A repair's book lengths move with no change row.** `RefreshRollups`
  rewrites each drifted `book.total_duration_ms`
  (`refreshAllBookDurations`) without logging a change, though a book's
  item view reads its length from that column; the release years, album
  years and covers the same call rewrites each log their own update.
  Real use: an audiobook that lost its last part before its total was
  cleared keeps its old length, and so wrong progress and time left, on
  every mirrored device after an admin runs the repair the health check
  offers. Wanted: an item update row for each book whose total it
  rewrote. Shipped workaround: a repair that rewrote any book's length
  sends every client back to a snapshot, a whole re-mirror of the
  catalog for each device.
- **The watcher refuses to start with no root.** `watch.Run` fails
  `CodeInvalid` on an empty root set, though its tick idles on one once
  running. Real use: a first-run server has no library until the admin
  creates one in the console. Wanted: `Run` idling on an empty set until
  `Engine.Roots` answers one. Shipped workaround: WaxDeck's worker waits
  for the first root (the create's nudge) and only then builds the
  watcher.
- **No ignore hook for a host's own files in a root.** The live layer
  filters only the library trash, so a file the host writes and removes
  in a root's own folder settles as that folder, a whole-library scan.
  Real use: WaxDeck probes every managed root for writes each half hour,
  and a book tool probes the folders it writes in, a library's root among
  them. Wanted: an `Options` predicate the read loop asks before an event
  enters the debouncer. Shipped workaround: both probes write inside
  `<root>/.waxbin-trash`, made when absent; a root whose own folder alone
  stops taking writes (its trash still writable) lists as writable, and a
  book tool that makes a new folder there fails at that step, not before
  it is queued.
- **Live events end for good when nothing arms at the start.** When no
  folder can be armed (`lw.total() == 0` with a root in reach, as with a
  spent inotify budget) `runLive` marks the watcher degraded and returns,
  and the process never tries again; a partial arm stays partial. Real
  use: a desktop or NAS whose inotify budget an indexer or IDE has spent
  when the server boots, and frees later. Wanted: the live layer trying
  again on a slow schedule, as it already does after running out of
  descriptors. Shipped workaround: WaxDeck checks `Degraded()` ten
  minutes after the start and restarts a watcher that reads degraded
  then, checking again ten minutes after the first restart, an hour
  after the second and six hours after the third; still degraded at
  that last check, it restarts no more until the server restarts (a
  library past the watch budget reads degraded at every start) and logs
  once that live events stay as they are. A start
  healthy at its check is never restarted; the backstop rescan covers
  the gap.
- **The tick's rescan cannot be paced apart from its root refresh.** One
  `Interval` drives both the re-read and re-arm of the roots and the
  whole rescan of every library, so a re-arm within a minute costs a
  whole rescan a minute. Real use: a library on a network share, where a
  whole rescan stats every file, wants a returning drive armed within a
  minute and a rescan every half hour. Wanted: a rescan interval of its
  own, apart from the root refresh. Shipped workaround: the WaxDeck
  engine answers each tick at once and scans a library whole only when
  `WAXDECK_LIBRARY_RESCAN_MINUTES` have passed since a whole scan of it
  last ended, which it tracks itself, joined with the catalog's scan
  jobs, and one library a tick.
- **One live worker serves every root.** The event worker arms new
  folders, follows the root set and stats for every root in turn, so a
  hard mount that hangs under one root holds back arming and events for
  all of them. Real use: a server with a local library and a library on
  an NFS or SMB share whose server goes away. Wanted: arming and checks
  per root, so a root delays only itself. Shipped workaround: WaxDeck's
  scans run off the watcher's loop on its own worker; none for the live
  worker's own looks.
- **The watcher's goroutines run outside the host's recover boundary.**
  `Run` starts the live layer, its event worker, the debouncer's timers
  and the Windows and kqueue sources' readers with bare `go`, so a panic
  in one ends the host process. Real use: a server run from the macOS or
  Windows release binary, whose watcher reads through those sources,
  loses playback and every other subsystem to a panic there, where
  WaxDeck's supervisor degrades only the failing worker. Wanted: a spawn
  hook in `Options` (a
  `func(name string, fn func())`) the watcher starts its goroutines
  through. Shipped workaround: none.
- **A folder armed after the start gets no rescan after its arm.** A
  root back from an outage, a root added at runtime and every folder a
  restarted watcher arms are armed silently at a tick; nothing scans
  them after the watch exists, so what lands between a scan's walk and
  the arm waits for the next whole rescan, and the engine cannot tell a
  root came back. Real use: a USB drive or NAS share that drops and
  returns, a library an admin creates and starts copying into at once.
  Wanted: the live layer scheduling a folder it arms after its start, as
  it does a created one. Shipped workaround: the WaxDeck engine looks, at
  each tick, at every library its last scan found missing and scans it
  whole once the look finds the folder (which can run before the arm);
  a runtime-added library is scanned whole at its first tick unless its
  create's scan covered it; the backstop rescan covers the rest.
- **A root added between ticks waits for the next tick.** The watcher
  re-reads `Engine.Roots` only at its tick, and nothing lets the host ask
  for a re-read sooner, so a new library is watched up to a tick after
  its create. Real use: an admin creates a library in the console and
  copies an album in right away; files landing after the create's scan
  and before the arm wait for the backstop rescan. Wanted: a
  `Watcher.Refresh()` that re-reads the roots and follows them now.
  Shipped workaround: a one-minute tick, and the backstop rescan.
- **An overflow leaves folders born in its gap unwatched.** On an
  overflow the live layer schedules every root, but arms nothing: a
  folder created while events were lost is never armed, so later changes
  inside it raise no event until a restart. Real use: a bulk copy or
  rsync of a collection into a library overruns the inotify queue, then
  the owner adds tracks to one of the new album folders. Wanted: an
  overflow re-walking the roots and arming the folders it does not
  hold, as the tick does for a dropped watch. Shipped workaround: the
  backstop rescan finds what lands there.
- **A book part re-encoded in its own codec does not pair with its
  part.** The import pairs a staged part with the part at its place as
  that part's other encoding only through `model.OtherEncoding`, which
  needs another codec, sample rate or bit depth (so a splitter's parts,
  alike in all three, never fold into one), so a part sent again in the
  same codec at another bit rate reads as a new part. Real use:
  replacing a 64 kb/s MP3 audiobook with a 128 kb/s MP3 of the same
  edition. Wanted: a way for the host to say an import re-encodes the
  book's parts, so a staged part at a place the host gives pairs with
  the part there when their lengths match (`EncodingLengthsMatch`).
  Shipped workaround: WaxDeck refuses such a batch, naming the parts
  that hold the places, so the person removes the old parts first.
- **A catalog-only release id clear can never reach the files.**
  `EditEntity` clearing an album's or a release group's `mbid` without
  `WriteBack` leaves `album.mbid` (or `release_group.mbid`) owed on
  every member file, and nothing strips it later: a later clear strips
  only the ids it takes back itself (`entityMBIDStripEdits`,
  `ClearedIDs`), and the entity holds none by then. Real use: the
  album form clears a wrong release id with its write-back switch off,
  its default. Wanted: an owed id clear that a later write-back (or a
  dedicated call) strips from the member files still naming the
  cleared id. Shipped workaround: WaxDeck leaves an owed clear out of
  the write-drift rule, so the files keep the old id until a person
  sets it and clears it again with write-back on.
- **An unchanged id still resets an entity's fetched art.** Every
  `EditEntity` naming `mbid` clears the album's or release group's
  unlocked enrichment art and deletes its art backfill marker, even
  when the id equals the stored one, so re-asserting an owed album or
  release-group id to write it into the files wipes fetched covers;
  setting a cover back through `SetEntityArt` is no answer, since an
  album front set over an empty slot is owed to every member file.
  Real use: a track joining an album whose id a person set owes
  `album.mbid`, and so does an approval made while the library was
  read-only; Health's tags fix writes the id once the files take it.
  Wanted: an edit whose id equals the stored one is no id change (no
  art clear, no marker delete), or a write-back-only call for an owed
  entity id. Shipped workaround: WaxDeck's drift fix pins the entity's
  unlocked fetched art across the re-assert and releases it after, so
  the pictures and their labels stand.
