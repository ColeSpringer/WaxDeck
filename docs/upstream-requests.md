# Upstream requests

The standing list of things WaxDeck wants from the sibling Wax repos.
Every entry is a candidate for whenever upstream work is next
scheduled; nothing here implies timing, and none of it is a WaxDeck
prerequisite (each entry notes the shipped workaround WaxDeck runs on
today). Agents: when you defer something because it needs upstream
support, add it here in the same change; do not bury it in a progress
note.

## WaxBin

- **A system recycle bin under a library root is cataloged.** Scans and
  inbox plans pass over only WaxBin's own trash and its litter list
  (`fsx.IsJunk`), so a Synology `#recycle`, a QNAP `@Recycle`, a Windows
  `$RECYCLE.BIN`, a macOS `.Trashes` or a Linux desktop's `.Trash-<uid>`
  at a library root is walked like any folder. Audio a person deleted
  through the share or the desktop is cataloged again, and since a scan
  pairs a moved file with its item by the audio's essence hash, the
  deletion reads as a move into the bin and the item stays, playing from
  the bin. Real use: a library on a NAS share with its recycle bin on,
  or a USB drive used from Windows, macOS or a Linux desktop. Wanted:
  those folders passed over as the litter list is. Shipped workaround:
  none, the bin can be turned off on the share or emptied.
- **The scheduled rescan counts from the watcher's start, whatever
  scanned a root since.** `watch.Options.Interval` is a ticker begun when
  `Run` starts, and each tick asks `Engine.Rescan(ctx, pid, "", false)`
  for every root, so a root scanned a minute ago by the nightly scan or a
  person's rescan is asked again at the next tick, and one whose scan
  outlasts the interval is asked again whether or not it has ended. Real
  use: a library on a network share, where a whole rescan stats every
  file, rescanned minutes after the nightly scan or a manual rescan.
  Wanted: a root's scheduled rescan due an interval after the end of its
  last whole scan, whoever ran it. Shipped workaround: none, WaxDeck
  scans every whole ask the watcher makes.
- **The scheduled rescan cannot be turned off.** A non-positive
  `Options.Interval` becomes 30 seconds, where `FullRescanInterval`
  reads zero as none. Real use: an operator who set
  `WAXDECK_LIBRARY_RESCAN_MINUTES=0` so the scan schedule stands alone.
  Wanted: a non-positive `Interval` (or a switch) meaning no scheduled
  rescan, as `FullRescanInterval` reads it. Shipped workaround: WaxDeck
  passes an interval of a hundred years.
- **An engine cannot tell why a whole rescan is asked, or whether a root
  is in reach.** The scheduled rescan, a root's catch-up after its arm,
  a root back from an outage and the rescan after lost events all reach
  `Engine.Rescan` as `(pid, "", false)`, and only `Notify` names the
  trigger, after the calls. A root's unit knows when the root is out of
  reach, at its arm or at a later tick (it logs so), and tells the host
  nothing, so a host learns a root's reach only from a scan of it. Real
  use: WaxDeck's startup scan has just scanned every library when each
  root's first catch-up arrives, a second pass over a network share at
  every boot, and with `WAXDECK_SCAN_ON_START=false` the catch-up would
  scan at boot all the same. A USB drive unplugged while the server runs
  is logged out of reach within half a minute but stays listed reachable
  until the next whole scan of it, up to the rescan interval later.
  Wanted: the trigger passed to `Rescan`, or an option to skip the
  catch-up of the roots a watcher starts with, and a root's reach told
  to the host whenever the watcher finds it out of reach or back.
  Shipped workaround: the first whole ask of each library the process
  starts with is dropped when the start's own scan reached that
  library's folder or the start scan is off (a start scan that failed,
  was canceled or found the folder out of reach covers nothing), and for
  each library whose first scan a start with the start scan off passes
  over, WaxDeck looks once at its folder, bounded to about five seconds,
  and lists the library reachable or unreachable by what the look finds.
  Every other whole ask scans.
- **A root the live layer knows is out of reach is still asked every
  interval.** `Options.Interval` asks `Engine.Rescan(ctx, pid, "",
  false)` for every root, so a root whose unit holds it out of reach (an
  unmounted drive) gets a whole scan each interval that only finds it
  missing again, though its return already owes a catch-up. Each is a
  scan job that ends with "library root is not reachable", takes the
  catalog's file lease and stays in the catalog as a row. While the
  drive is away an administrator sees one WaxBin watch warning when the
  live layer finds the folder gone, one WaxBin scan warning and one
  WaxDeck warning at the first scan after, then nothing. The libraries
  screen lists the library unreachable from that first scan until the
  first scan after the drive is back. No notification is raised and no
  job shows in the console, since its job list leaves out ended jobs
  that name one library. Real use: an unplugged USB drive or a NAS that
  is down for a day under a library while the timed rescan is on, which
  costs a stat, a lease and a job row each interval for each such root
  (48 rows a day at the default). Wanted: no scheduled rescan of a root
  whose unit holds it out of reach, since its return already owes the
  catch-up. Shipped workaround: none, WaxDeck adds no skip of its own
  and scans every ask.
- **A scan whose survival gate trips tells the host nothing.** When a
  scan of a root that is there reads no file, or fewer than half of the
  files it knew, it keeps every row and logs "skipping deletion
  reconciliation (survival gate)" once, and `scan.Result` carries no
  sign of it, so a root that stands empty reads as a reachable, empty
  library. Real use: a NAS share mounted at a folder under `/mnt` with
  fstab `nofail`, whose volume did not mount, so the folder stands empty.
  Every whole scan of it, each interval and the catch-up after a
  re-arm, logs that warning and nothing else, while the libraries
  screen lists the library reachable and its items fail to play. Wanted:
  the gate's trip reported in the scan result, or such a root reported
  out of reach as a missing root is, so a host can list it. Shipped
  workaround: none, the gate keeps the rows and the library lists
  reachable until the volume is mounted, since WaxDeck cannot list it
  without re-implementing the gate.
- **A plan names no standing book for a book part it files by its
  tags.** `AcquiredBook.Encodings` pairs a re-encode with its part only
  under the book's PID, and a host learns that PID before the apply only
  from a refusal's `Occupant`. A one-file book, or parts numbered by
  their own tags whose organized names do not collide with the standing
  parts' files, plan as ordinary imports: no `inbox.Action` or
  `AcquiredFileResult` field names the book the file will join. Parts
  miss the collision when they sit at names of their own, and when a
  book of 50 to 99 parts is sent again whole: `organize.NumberParts`
  numbers the standing parts and the batch together, so the last number
  passes 99 and the new parts take three-digit names beside the
  standing two-digit ones. Real use: a 64 kb/s M4B, an MP3 audiobook
  whose parts carry track numbers and sit in the library at names of
  their own, or an MP3 audiobook numbered straight through in 50 to 99
  tracks, downloaded again at 128 kb/s. Wanted: a plan's book part
  naming the standing book it joins, so a host can plan it again with
  `Encodings`. Shipped workaround: none. The M4B lands as a second part
  at place 1 beside the part at no number and the book plays twice. The
  numbered parts land as a second part at each place and the book plays
  doubled. Both decides succeed, each new file's warning reading `added
  to "<book>" as part N`. The doubled files are listed on the book's
  Details sheet as parts, each with its place and encoding, where the
  per-file delete removes the extra one.
- **A part's other encoding in its own codec is known to the catalog
  alone.** `AcquiredBook.Encodings` records a host's word that a file
  re-encodes a part in `assigned_part.encoding`, and no tag carries it.
  A scan pairs two files at one place of a book by
  `model.OtherEncoding`, which without that word wants another codec,
  sample rate or bit depth, so a catalog reset or a catalog rebuilt from
  disk reads a part and its re-encode in one codec as two parts at that
  place, and the book plays doubled. Real use: a 64 kb/s MP3 audiobook
  replaced by a 128 kb/s MP3 of the same edition, then a catalog reset
  (`WAXDECK_RESET_CATALOG` on an upgrade that moves the catalog
  baseline, routine before 1.0). Wanted: the pairing recoverable from
  the files, by a tag the import writes and the scan reads, or by a scan
  rule that pairs files of one book at one place that run as long.
  Shipped workaround: the docs advise deleting the other encodings on
  the book's Details sheet (each row's delete, or **Delete other
  encodings** for two or more) before such an upgrade. A book already
  doubled has its extra files deleted on the same sheet, one file at a
  time.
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
- **The sort place a back-matter part takes is not exported.** A book
  part named or titled as back matter ("Epilogue", "Credits") with no
  track number takes the place 1000 (`scan/partname.go`, `backMatter`,
  unexported), and `model.SplitPartPosition` returns it as a place, so
  a host reads it as a part number. Real use: an MP3 audiobook folder of
  untagged files named "Chapter 01.mp3" to "Epilogue.mp3", whose
  epilogue a host's file list shows as part 1000 and whose partial
  re-send stamps a track count of 1000. Wanted: the bound exported, or a
  part's position telling a sort place from a number. Shipped
  workaround: WaxDeck treats places from 1000 up as no part number,
  mirroring the constant.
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
- **Re-crediting an artist's last track hands its MusicBrainz id to the
  artist the track goes to.** When an edit moves every track of an
  artist onto a name another artist already holds, the rename pre-pass
  merges the two, and the merge copies the moved artist's id onto the
  survivor where it holds none (`unionMBID` in `store/sqlite/merge.go`).
  When no artist holds the name, the entity is renamed in place and keeps
  its id under the new name. A re-credit says who a track is by, not that
  two artists are one. Real use: undoing a review decision that filed a
  download under a new artist after the nightly pass gave that artist its
  id puts the id on the channel's artist the download goes back to, and a
  person re-crediting a track in the metadata editor to an artist the
  library holds does the same. Wanted: an edit-driven merge or rename
  that carries no MusicBrainz id onto an artist that did not hold it.
  Shipped workaround: a review revert takes the id off each artist it is
  about to leave with no tracks before it re-credits them; none for an
  edit in the metadata editor.
- **Clearing an artist's MusicBrainz id keeps its identity marker.**
  Clearing an album's or a release group's `mbid` drops its identity
  marker, "or leaving it would mean the undo silently prevented the
  entity from ever being re-decided" (`store/sqlite/entityedit.go`), but
  an artist's clear drops only its art-backfill marker
  (`artistMBIDLandedTx`), so a matched marker stays and every non-forced
  pass passes the artist over (`notEnriched`). Real use: a person
  clearing a wrong artist id in the metadata editor, and a review revert
  taking off an id an approval gave after the nightly pass looked the
  artist up by it: the artist never gets an id again unattended. Wanted:
  an artist's id clear drops its identity marker as an album's and a
  group's do. Shipped workaround: an administrator's forced identity run
  (`runEnrichment` with `forcePhases: [identity]`).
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
