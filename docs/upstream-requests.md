# Upstream requests

The standing list of things WaxDeck wants from the sibling Wax repos.
Every entry is a candidate for whenever upstream work is next
scheduled; nothing here implies timing, and none of it is a WaxDeck
prerequisite (each entry notes the shipped workaround WaxDeck runs on
today). Agents: when you defer something because it needs upstream
support, add it here in the same change; do not bury it in a progress
note.

## WaxBin

- **A file's artist ids a credit edit clears cannot be written back.**
  An item edit with write-back that moves a track's artist or album
  artist credit to other people drops the `MUSICBRAINZ_ARTISTID` or
  `MUSICBRAINZ_ALBUMARTISTID` the file lists beside it
  (`creditIDClears`, `meta.CreditIDsClear`), and no call a host has
  writes those keys again: they are no item field
  (`meta.TagKeyForField`), `SetItemTags` refuses them as reserved, and
  an artist's `mbid` edit through `EditEntity` is catalog-only. Real
  use: a Picard-tagged album (Picard writes both ids on every track)
  matched again from the review queue, approved onto a release by
  another artist with Write tags to files on, found wrong and reverted.
  The catalog id comes back and the files' ids do not, so a later
  catalog reset or rebuild from disk loses them too. Wanted: an item
  edit that sets the ids a file lists beside a credit, or a write-back
  restore that puts back what the clear removed. Shipped workaround:
  none in code. The curation guide's Revert entry says the files'
  artist ids are not written back.
- **A catch-up the host answers without a scan drops the folder asks
  kept for its root.** `watch.Engine.Rescan` answers each ask with an
  `Outcome`, and the watcher counts every answer but a held lease as a
  whole scan: it deletes the root's kept whole and folder asks, and folds
  a kept catch-up into the next whole ask. A host that answers the
  start's catch-up without scanning, because its own start scan already
  reached the library, makes the watcher forget the folder asks a busy
  lease turned away meanwhile. Real use: a person copies an album into
  the music folder while WaxDeck's start scan, one job over music and
  books, is still walking books. The album's folder ask is kept, music's
  catch-up is answered, and the album is not cataloged until the next
  timed rescan, or with that off a scheduled scan. A second loss: while
  a root's catch-up is kept, `whole` sends every later whole ask for the
  root under the catch-up's `TriggerInitial` (the stronger of the ask's
  trigger and the kept one), so a collapsed event burst, a re-arm of
  more than 64 folders and a re-arm's follow reach the host as the
  catch-up, and a host that answers a covered catch-up without a scan
  answers them without one. `Request` carries one trigger, so the host
  cannot tell them from the plain retry. Real use: after a restart the
  start scan finishes the music library and walks books for minutes, and
  a download client moves a large batch of albums into music. WaxBin
  collapses the burst into a whole ask, folds it into music's kept
  catch-up, and the host skips it, so those albums stay uncataloged
  until the timed rescan (30 minutes by default), or with
  `WAXDECK_LIBRARY_RESCAN_MINUTES=0` a manual or scheduled scan. Wanted:
  an `Outcome` that says the host did not scan, which keeps the root's
  kept folder asks, or a root's kept folder asks made before its whole
  ask, and a live or follow ask kept apart from the catch-up it is
  folded into, or the triggers a request carries said on it. Shipped
  workaround: WaxDeck skips a covered catch-up only when it has answered
  none of the library's other asks with a held lease this run.
  Otherwise it scans the library whole. None for the folded ask, which
  the timed rescan catches.
- **A reach word does not say why.** `watch.Reach.Err` is a check's or a
  scan's error, and the sentinels that tell a root that did not answer
  (`fsx.ErrUnverified`) or stands empty (`fsx.ErrEmpty`) are internal,
  so a host can tell only `fs.ErrNotExist` and `fs.ErrPermission` apart.
  Real use: a library on an NFS or SMB share whose server goes down while
  WaxDeck runs. The watcher finds it within half a minute, and the
  libraries screen cannot say the share is not answering rather than
  gone. Wanted: the reason on the word (`watch.Reach.Reason` as a
  `scan.RootReason`), or an exported `scan.ReasonOf(error) RootReason`.
  Shipped workaround: WaxDeck names `gone` and `unreadable` from those
  two errors and lists any other word out of reach with no reason until
  a scan names one.
- **A host scan's finding is not told to the watcher.** The watcher
  holds a root out of reach only on the words of its own asks, so a
  root a scan the host ran finds empty or unreadable is not held, and
  the watcher has no word to send when its folder is readable again.
  Real use: `WAXDECK_LIBRARY_RESCAN_MINUTES=0`, and a scheduled or
  manual scan finds a library unreadable. An administrator then fixes
  the share's permissions, and nothing lists it back until the next scan.
  Wanted: a way for a host to tell the watcher a root's reach as its own
  scans find it. Shipped workaround: the docs say how it lifts, a
  rescan from the libraries screen, any file change inside the folder,
  or the scan schedule when it is on.
- **A scan job's row does not say what the scan walked or what it found
  out of reach.** `scanSpec` records no `Params`, so a folder scan's
  `SubPath` is lost, and a synchronous scan that changed nothing records
  no result even when a run's root was out of reach or the survival gate
  held files (`scan.Result.Changed()` counts neither `RootUnreachable`
  nor `MissingHeld`). Real use: WaxDeck lists each library's reach and
  held count from its scan rows, from the job feed while it runs and
  from the newest rows at a restart. A folder scan read from the feed
  could pass for a whole scan, and after a restart with
  `WAXDECK_SCAN_ON_START=false` a library whose folder only a watcher
  scan found empty lists reachable until a scan finds it empty again.
  Wanted: the scan's request in the row's `Params` (at least
  `LibraryPID` and `SubPath`), and the result recorded whenever a run's
  root was out of reach or held files, as `StartScan` always records
  it. Shipped workaround: WaxDeck marks its own inline folder scans
  while they run and reads a scan row begun during one as that folder
  scan, which leaves the library's held count at the last whole scan's.
  After a restart a folder scan's held count stands until the next whole
  scan, and the restart listing is documented in the configuration
  guide.
- **The scanner's reconcile hint names a command the host does not
  ship.** The warnings of an empty root and of a survival gate that
  held files (`scan/scan.go` `emptyRoot`, `gateHeld`) tell the reader
  to run `waxbin scan --library <pid> --reconcile-deletions` with no
  `waxbin watch` running, into whatever logger the host passed. Real
  use: WaxDeck in Docker, whose image ships no waxbin binary and whose
  API names libraries by prefixed pid. An operator reading the log for
  an unmounted NAS share is sent to a command they cannot run while the
  server does. Wanted: the hint left to the CLI, which prints its own
  (`cmd/waxbin/scan.go` `runLines`), or an option for the host's own
  words. Shipped workaround: WaxDeck's own warning for a library folder
  found empty names Mark gone files missing in the library's menu on
  the libraries screen, which also lists a library's held count beside
  the same action.
- **Detach's refusals carry no reason.** `Library.Detach` refuses with
  `CodeInvalid` sentences that name `waxbin entity` commands and raw
  pids, and no `waxerr.Reason` (`store/sqlite/detach.go`). Real use:
  WaxDeck's item menu offers Detach from release on any album with an
  id, and a track on an album the nightly pass matched is refused in
  words that name a CLI a WaxDeck user does not have, in English.
  Wanted: a reason per refusal (not a track, on no album, no id, kept
  by its own tags and folder, kept by a fold, last member, a strip owed
  without write-back, nothing moved), so a host can word each one.
  Shipped workaround: WaxDeck passes the sentence through.
- **The folder names a walk passes over are not exported as data.**
  `fsx.IsJunk` and `fsx.IsSystemFolder` decide which files and folders
  a scan, an inbox import and the watcher pass over: litter, recycle
  bins, snapshots, housekeeping folders and `.trash-<uid>`. The package
  is internal and the names live in code, so a host cannot read them.
  Real use: WaxDeck's upload picker walks a folder a person picks on a
  Synology or QNAP share with its recycle bin on, or on a USB drive
  used from Windows or macOS, and has to pass over the same folders
  before it uploads, in Dart on the client. Wanted: the names exported
  as data (litter, system folders and the `.trash-<uid>` rule), so
  WaxDeck's `make generate` can emit the picker's Dart set from them
  the way it emits the semantics ids. A Go predicate alone keeps no
  Dart mirror in step. Shipped workaround: a hand mirror in
  `app/app/lib/src/uploads/file_picker_port.dart`, whose comment says
  to keep it in step with both functions.
- **Enrichment coverage counts every entity enriched, whatever the
  library's rule.** `EnrichmentCoverage` narrows its track figures by
  `enrichment.exclude` but counts every artist, release group and book
  row in `entity_enrichment` (`store/sqlite/enrich.go`). Real use:
  WaxDeck's enrichment screen shows each tile as enriched of total, with
  totals that leave out what only excluded items hold (downloads marked
  unofficial). An item marked unofficial after the nightly pass enriched
  its artist or book, by a review decision on a cataloged item or the
  editor's toggle, keeps that row, so a tile can read more enriched than
  there are. Wanted: the artist, release-group and book figures under
  the library's rule, as the track figures already are, and each type's
  total beside them. Shipped workaround: WaxDeck caps the artist and
  book enriched figures at the totals it counts itself.

## WaxTap

- **A cover YouTube serves as AVIF is embedded as is.** For a video
  with no maxres or hq720 render, the cover walk takes the listed
  ladder's best rung, an `i.ytimg.com/vi/<id>/hqdefault.jpg?sqp=...`
  resize, which answers `image/avif` whatever the request accepts.
  `coverart.Square` cannot decode it, so the file carries a 336x188
  AVIF with no size in its picture block and the job warns
  `metadata-embed-failed`, though the unsigned `sddefault.jpg`
  (640x480) and `hqdefault.jpg` (480x360) JPEGs exist. Real use: one
  of the eighteen videos of a playlist acquired on 2026-12-19
  (`eNKRaMMqm_Q`). Its review entry shows no picture, since WaxDeck has
  no AVIF decoder to make one from, and the item keeps the AVIF as its
  cover. Wanted: a cover the shaper reads, by trying the unsigned JPEG
  rungs before the signed resizes, or passing over a candidate whose
  bytes are not JPEG or PNG. Shipped workaround: none.

## WaxSeal

- **`/ping` names refused sessions only in free text.** A session
  YouTube refuses is replaced, and past three in a row the next launch
  waits. Of `/ping`'s fields, only `retry_after_seconds` shows it, during
  the wait, with `consecutive_launch_failures` at 0. After the wait only
  the `error` sentence says so ("the last session was retired: waxseal:
  YouTube refused this browser session's attestation"), until a session
  holds, and WaxTap's `SidecarHealth` passes that on as `Error`. Real
  use: a WaxDeck host whose sessions YouTube refuses, from a flagged or
  datacenter address, or through a VPN exit in another timezone than
  `WAXDECK_SEAL_TZ` (which `make up` fills with the host's own).
  Downloads fail, and the dashboard's sidecar tile, which asks every
  five minutes and does not parse the sentence, reads refused only when
  it asks inside a wait. Wanted: a field for it, such as the refused
  streak or a reason word, in the `/ping` body and `SidecarHealth`, kept
  until a session holds. Shipped workaround: WaxDeck reads an open wait
  with no failed launch as refused.
