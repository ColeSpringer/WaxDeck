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
