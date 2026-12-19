# Upstream requests

The standing list of things WaxDeck wants from the sibling Wax repos.
Every entry is a candidate for whenever upstream work is next
scheduled; nothing here implies timing, and none of it is a WaxDeck
prerequisite (each entry notes the shipped workaround WaxDeck runs on
today). Agents: when you defer something because it needs upstream
support, add it here in the same change; do not bury it in a progress
note.

## WaxBin

- **A clear owes its strip on every member file, whatever the file's
  tags named.** An album's or a release group's `mbid` clear notes the
  strip of the ids it took back on each owable member file
  (`owableMemberFilesTx`, `noteOwedStripTx`) without asking which files
  can name them, and `EntityEditReport.StripsOwed` counts those rows. An
  id enrichment set while its tag writes are off lives in the catalog
  alone, so its clear reports every member file as owing a strip none of
  them needs, and the health rule for tags lagging the catalog lists
  them all. Real use: undoing a wrong enrichment match from the album
  form with enrichment tag writes off, the default. Wanted: a strip owed
  only on the files that can name the id, the ones a key is anchored on
  or a write of it landed on. Shipped workaround: WaxDeck's form says
  the files may still name it, and Health lists them until its fix
  settles each with a write that changes nothing.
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
- **An enrichment pass cannot keep marked items out.** `EnrichOptions`
  scopes a run to one item or entity, but an unscoped pass (WaxDeck's
  nightly run passes only `WriteTags` and `Limit`) walks every entity,
  and nothing in it reads an item's `RELEASESTATUS=unofficial` mark. The
  group-art backfill asks every cover provider by the group's title and
  artist, and a provider that matches the title exactly fills the
  group's front, which the art walk then answers above the item's own
  picture. Real use: an edit or remix downloaded from a URL and filed as
  an unofficial release under the same title and artist as the official
  single (the "<Title> - Single" album WaxDeck gives an unmatched
  download is how such a provider names singles) takes that single's
  cover from the nightly pass. Wanted: a run option, or a rule in the
  pass, that leaves items marked unofficial, and the entities only such
  items hold, out of the provider phases. Shipped workaround: none.
  WaxDeck's own item-scoped fetch skips the catalog pass for such an
  item, but a lock on the release group would also stop the cover of
  any official album that shares it.
- **The front a set of files not yet cataloged would give their unit
  cannot be asked.** A file's half is exported (`meta.NewReader().Inspect`
  gives `FileMeta.CoverArt`, `scan.NewCovers().Stated` the scan's
  embedded-or-folder rule), but the unit's lives only in the catalog: an
  album takes the cover of its earliest-cataloged member that has a real
  one, else of its earliest member with a placeholder
  (`store/sqlite/artwalk.go`), and a book its
  primary part's, else the first part after it that states one
  (`model/repo.go`). `ImportAcquiredUnit` reads every file of the unit
  and answers no cover (`AcquiredUnitResult`, `AcquiredFileResult`).
  Real use: an uploaded album folder, a playlist downloaded as an album,
  and an audiobook uploaded or downloaded in parts, each waiting in the
  review queue, whose row and entry show the picture the files carry.
  Wanted: a side-effect-free call over `[]AcquiredFile` and a kind that
  answers the front the unit would draw once filed (the picture, and
  whether it is a placeholder) by the same rules, without hashing the
  audio. Shipped workaround: the first file in plan order whose picture
  `Inspect` reads, which equals WaxBin's answer for the units hosts
  send (an album's tracks carry one cover, a playlist album is all
  placeholders, a book's primary part is its first).
- **A cover's hash and the level that answered it are two calls.**
  `ArtHashes` answers many references' cover hashes in one call but not
  the level of the walk that answered, and `ArtProvenance` answers the
  level for one reference. Real use: the review queue shows a filed
  entry's art only where its first item's own cover, its album's or its
  release group's answers, since an untagged rip with no cover file
  walks to its artist's photo or its genre's picture, which is not the
  unit's. Wanted: `ArtHashes` with the answering level (or a batch
  `ArtProvenance`). Shipped workaround: one `ArtProvenance` per filed
  entry on each queue page.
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
