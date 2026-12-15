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
- **A feed's failure says why only in its words.** `AddSource` and
  `Sync` mark a failed enumeration as the provider's
  (`source.ProviderError`), but within it a page that is not a feed, a
  body over the size cap, a refused private address and the host's HTTP
  status differ only by text: `netsafe`, whose `TooLarge` tells the cap
  apart, is internal, and a status is a sentence ending `returned HTTP
  403`. Wanted: typed reasons on a provider failure (the status,
  too-large, blocked-address, not-a-feed), or `netsafe.TooLarge` and a
  status error exported. Shipped workaround: WaxDeck reads the reason
  off the stable fragments of those messages, and tests run each
  failure through the real client, so a change of wording fails there
  rather than reaching a listener as the wrong sentence.
- **An episode's chapters are read only by a download.** `Download`
  fetches the chapters document after attaching the file, and
  `PutEpisodeChapters` refuses an episode with no file, so one that is
  only streamed by enclosure never has chapters stored, while
  `FetchTranscript` fetches a transcript with no download. Wanted: a
  verb beside `FetchTranscript` that fetches and stores an episode's
  chapters without downloading it, which needs the store to hold them
  without a backing file. Shipped workaround: the episode detail read
  fetches the chapters document itself for display, through the guarded
  transcript client, and keeps the result in memory for hours (ten
  minutes when the fetch failed); chapters the catalog stored win. A
  credentialed show's document is read only for its subscribers, with the
  show's credentials sent at the feed's own origin and no other.
- **The download's type gate is not the relay's.** `HTTPProvider.Fetch`
  accepts `audio/*`, `video/*`, `application/ogg`, `application/mp4`
  and octet-stream, and requires a type, so a host labelling MP3
  `application/mpeg`, or sending no type, fails every fetch of an
  episode that streams fine, while a host answering a playlist or
  manifest type under `audio/` or `video/` (`audio/x-mpegurl`,
  `audio/x-scpls`) has the playlist stored as the episode. Wanted:
  `application/mpeg` and an untyped answer admitted, and the playlist
  and manifest types (M3U and HLS, PLS, ASX and its kin, RealMedia's,
  DASH) refused; or the accepted types and the required type as fetch
  options. Shipped workaround: WaxDeck queues nothing for an episode
  whose feed declares a playlist or manifest type, or whose host its
  relay saw answer one for the address the feed names, and drops such a
  fetch queued before anyone knew; an episode whose host labels its
  audio `application/mpeg` or leaves it untyped streams through the
  relay and cannot be fetched.
- **The feed client's address guard passes NAT64 forms of private
  addresses.** `netsafe`'s `isBlockedIP` judges an IPv4-mapped address by
  the IPv4 address in it but has no case for NAT64's well-known prefix,
  so `64:ff9b::a9fe:a9fe` (169.254.169.254) or `64:ff9b::a00:1`
  (10.0.0.1) passes it, and a subscribe, a sync, an episode download or
  a transcript capture dials it with `BlockPrivateIPs` set. Behind a
  translator that forwards non-global IPv4, that reaches the address
  the prefix carries. Wanted: a `64:ff9b::/96` address judged by the
  IPv4 address in its last four bytes. Shipped workaround: WaxDeck's own
  clients (the enclosure, transcript, chapters and radio relays,
  notifications, scrobbling) refuse the form, and a subscribe whose feed
  host is such a literal is refused with `blocked-address` (a name or a
  redirect that leads there is not); the catalog's fetches of addresses
  a feed names have none.
- **Feed and episode titles are kept at any length.** The feed parser
  trims a channel's and an item's title but never cuts one, so a feed
  can carry a title as long as the 16 MiB a feed may be, and every
  listing, export and API answer that names the show or the episode
  repeats it. Wanted: titles cut at parse, to a thousand characters or
  so, far past any real one. Shipped workaround: WaxDeck cuts show and
  episode titles to their first 1,000 characters where it maps them, in
  its REST and Subsonic answers, its notifications and its OPML export.
- **Art has no version a URL can carry.** Item views, entity cards and
  facet buckets carry nothing that changes when an entity's picture
  does, so WaxDeck's art URLs name the entity alone and their responses
  are fresh for a day and may be served stale for a week more: a cover
  replaced by enrichment, a scan or another device keeps drawing the
  old bytes on every client that already had it. Working a version out
  in WaxDeck is a provenance chain walk per row on every listing read,
  which `docs/deferred-work.md` measured and ruled out for the has-art
  signal. Wanted: the resolved front-art source hash (or an art-change
  sequence) on item views, entity cards and facet buckets, so every art
  URL can carry it and the response can be immutable. Shipped
  workaround: the catalog invalidation frame names the entities whose
  rows changed, the album beside each changed track, the tracks beside
  each changed album and the episodes beside a show whose cover was set
  in the editor, or says that entities changed which it does not name,
  and a client drops its cached covers to match: every picture of a
  named entity as it is named while a five-second window names at most
  64 entities and leaves none unnamed, and every cover at once, a
  window after a busier stretch (a scan) slows, not as each changes. A
  client that was away presents the position it last heard and is told
  what changed after it. A cover derived from a row the log did not
  name (a member deleted or moved away, a release group's, an artist's
  or a genre's picture drawn by what has none of its own, a cover that
  came with a show's feed) keeps the old picture until the cache
  expires.
- **An entity rename's report does not name the releases it folded.**
  `EntityRenameReport` (and `EntityEditReport` for an `mbid` clear)
  names the survivor of the entity renamed and the albums that moved
  between release groups, not the other albums and release groups the
  write dissolved into others: an artist merged into another folds its
  release group of a title the survivor has, and its album too where
  both editions sit in one folder. `RenameEntity` already reads the
  members' albums before and after inside its transaction
  (`albumGroupsTx`). Wanted: the folded pairs, each dissolved album or
  release group with the one it went into, on both reports. Shipped
  workaround: WaxDeck reads the members' releases before and after the
  write (one query each side, at most 5000 members) and answers the
  pairs as `folded`; the two reads are not the write's transaction.
- **A same-hash re-read rewrites a cover's attribution to `tag`.** When
  a rescan re-reads a file whose embedded picture has the hash of the
  standing front, `refreshArtProvenanceTx` (reached from the same-hash
  branch of `attachEntityArtTxChanged`, `store/sqlite/art.go`) stamps
  the row `tag`, so an unlocked `enrichment` or `user` cover that was
  written back into the file reads as the file's own after any forced
  rescan or external edit. Wanted: a scan's same-hash refresh leaves an
  attribution other than `tag` or `sidecar` alone. Shipped workaround:
  the cover a review approval writes is locked, and a download's
  thumbnail is known by the hash of the picture it landed with, which
  WaxDeck records, so a person's cover read back as `tag` is still the
  file's own rather than the download's. It still reads "from the
  file" rather than as theirs.
- **The album and group front fills cannot be told a front is a
  placeholder.** `albumArtHalves` (`store/sqlite/enrich.go`) and
  `albumFrontOpenTx`/`fillAlbumArtTx` (`store/sqlite/art.go`) count a
  member track's embedded front as resolving the album's, so a
  download's video thumbnail keeps the album and release-group fronts
  from being filled, and the track's row answers ahead of any album
  cover anyway. Wanted: a placeholder mark on an attachment that those
  fills may replace and the resolve chain ranks below an album's own.
  Shipped workaround: WaxDeck's cover want treats a download's
  thumbnail as vacant and writes the provider's cover on the track, and
  a review approval replaces it with the release's. The catalog's own
  enrichment pass cannot replace a thumbnail until this mark lands: it
  writes no track art, and its album fills count the thumbnail as the
  album's front.
- **A derived cover's provenance does not name the member that
  answered.** `ArtProvenance` and `ArtBlob` for an album with no front
  of its own carry `Derived` and the member track's attribution, not
  which track (`artInChain` takes the first member row by `rowid`), so a
  consumer that wants the member has to infer it. Wanted: the answering
  member's pid on both. Shipped workaround: the derived provenance
  carries the picture's `SourceHash`, and WaxDeck records the hash each
  download arrived with, so a derived album front whose hash is one of
  its members' arrival hashes is labelled as that acquisition source's;
  a read that needs the member itself still cannot name it.
- **A set album or release-group mbid cannot reach the files.**
  `EditEntity` with `WriteBack` fans no set entity mbid ("stay DB-only",
  `entityedit.go`), `SetItemTag` refuses `MUSICBRAINZ_ALBUMID` and
  `MUSICBRAINZ_RELEASEGROUPID` as reserved, and no item field carries
  them. A review approval records the release and its group on the
  album, and a re-read of a member whose file then carries both ids
  keeps the album's pid, so writing them is safe; there is no call to
  do it. Wanted: a set album or release-group mbid fanned into the
  member files with write-back, as a clear's strip already is. Shipped
  workaround: the approval's ids stay in the catalog, so another player
  reading the files sees none.
- **A recording id written into a track's file re-mints the item.**
  `scan.go` keys a track `identity.TrackKey(tags.MBID, essence)`, so a
  file whose MUSICBRAINZ_TRACKID is new or changed resolves no item on
  its next read (a forced rescan, an external edit, the watcher): the
  scan mints a fresh pid and folds the old item into it, and every
  client and WaxDeck table holding the old pid loses it. An `mbid` edit
  with `WriteBack` does exactly that, as does a hand-written id.
  `RekeyBook` and `reanchorBookIdentity` re-anchor a book after its
  identity fields are written; nothing does it for a track. Wanted: a
  track's `mbid` edit that lands in the file re-keys the item to
  `mbid:<id>` (the book re-anchor's twin), or a scan that adopts the
  item already holding that recording id in `mbid` for the file it
  backs. Shipped workaround: every WaxDeck writer (review approval and
  revert, the metadata editor's single and bulk edits) keeps a track's
  recording id in the catalog alone, locked so a read of the silent
  file cannot clear it, and the write-drift rule and fix
  never count or write a track's owed `mbid`, so another player reading
  the files sees none. WaxBin also offers no way to clear an owed tag a
  caller must not write: each such edit leaves an info-level
  `tag_write_owed` row for `mbid` on the file, which the diagnostics
  dashboard lists for good.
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
  in one ends the host process. Real use: WaxDeck runs every worker under
  a supervisor that degrades a failing subsystem rather than the server.
  Wanted: a spawn hook in `Options` (a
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

## WaxTap

- **A chunked download has no stall timeout.** `Timeouts.ChunkRetry`
  bounds a whole ranged chunk request, so it has to be sized for the
  slowest link a download may run over, and the stall guard that bounds
  sequential and SABR deliveries does not cover ranged chunks. A long
  file runs four 10 MiB chunks at once, so WaxDeck's 10 minutes still
  fails one below about 560 kbit/s, and a chunk that stalls outright
  takes the same 10 minutes to be retried. Wanted: an idle timeout for
  a chunk that has stopped receiving bytes, so a slow link finishes and
  a hung connection fails fast. Shipped workaround: the 10-minute
  chunk deadline, and WaxDeck's own stall watchdog over the download's
  events (`stallWatch` in `server/internal/service/tools_activity.go`):
  an acquisition or playlist sync whose download reports no activity
  for three minutes is stopped and the task waits as `stalled` to try
  again. It watches the whole download, not one chunk, so a chunk that
  hangs while the others still move goes on to the chunk deadline.
- **`PlaylistUnavailableError` does not say private from deleted.** A
  private list carries only YouTube's alert text, in YouTube's language,
  and a deleted one is `ErrPlaylistUnavailable` over an HTTP 404, so a
  caller can tell the two apart only by reading prose. Wanted: a
  structured kind on the error (private, deleted, unknown). Shipped
  workaround: WaxDeck refuses both under one reason,
  `playlist-unavailable` ("private or deleted").
- **No stable classifier for a link.** Telling a video from a playlist
  from a channel before any request means calling
  `youtube.ExtractVideoID`, `ExtractPlaylistID` and `ExtractChannelRef`
  from a package documented as unstable, and the foreign-host check
  lives only inside them. Wanted: a top-level `Classify(url)` answering
  the kind and its video, playlist and channel ids. Shipped workaround:
  `waxtapsource`'s probe calls the three extractors the way WaxTap's own
  command line does.
- **A playlist's video count.** `Playlist` carries entries and a
  continuation but not the header's total, so the check of a link
  before it is queued cannot say how many videos a list holds, nor warn
  that one runs past the 200-entry cap. Wanted: the header's video count
  on `Playlist`, a one-item `Enumerate` included. Shipped workaround:
  none; a list is named without a count.

## WaxFlow

- **A `pid:` resolver that asks the host over HTTP.** The stock build
  answers `pid:` with 501 and the only resolver seam is a Go hook, so a
  host wanting location-free source references has to publish its own
  engine image with a catalog reader linked in, which WaxDeck did and
  stopped doing. Wanted: a resolver configured by URL (`pid:<id>` becomes
  a GET the host answers with a root-relative path), so the published
  image serves pids for any host. Shipped workaround: WaxDeck sends
  root-relative references and proxies every stream, which needs no pid
  support.
- **The in-process analyzer cannot measure a window's bound the way the
  streaming engine does.** `Slice` bounds a window by the declared
  length, and the server package measures an advisory or absent length
  first (`measureLength`, `sliceMeasured`) before slicing, which is not
  exported. So the built-in sonic analysis refuses a carved window past
  an understated length that `/media/analysis` serves. Wanted: that
  measure exported (or a `Slice` that measures an advisory length).
  Shipped workaround: such a track rests unanalyzed until its audio
  changes, instead of being queued again.
- **A live encode nobody reads any more runs to the end.** A stream cut
  with `t` is a fresh encode of the whole remainder, and the read-behind
  model finishes it even after its last reader leaves, holding a live slot
  all the while. In a browser WaxDeck positions capped and voice-boosted
  streams by minting a cut at the listener's position (the native apps
  seek an HLS rendering instead), so scrubbing through a long boosted
  book part there starts an encode per distinct second the listener
  lands on, each running to the end of the part. Subsonic clients seeking
  with `timeOffset` (every seek into a book in parts) start the same
  per-second encodes, uncoalesced. The app's failure probe reaches them
  too: it asks a failed stream with a GET from the top, the one request
  the engine admits and so the only one its busy refusal answers, and an
  item rendering's segment the same way, whose worker likewise runs to
  the rendering's end. Wanted: cancel a live pipeline, or a segment
  worker, once no reader is left on it. Shipped workaround: the server
  floors every cut it mints to a whole second of the item, or of the
  part it lands in, and a Subsonic client's offset into a book in parts
  to a whole second of the book, so repeats near one spot share an
  encode, and the first-party web client coalesces a run of seeks into
  one reload at the last target.
- **A gapless timeline has no progressive form.** A Subsonic client plays
  a book in parts as one song, so WaxDeck joins the parts' MP3 encodes
  end to end. Each part is its own encode: its encoder priming at the
  head and its last partial frame of padding at the tail stay in the
  joined stream, a few tens of milliseconds a seam, so the client's clock
  runs ahead of the book by that much for every part it crosses, and
  each part needs a live slot of the engine's own at its seam. Wanted:
  a timeline (`tl=`) served progressively on `/stream`, MP3 at least: one
  encoder over the members, gapless at every seam, holding one live slot
  for the whole run. Shipped workaround: the per-part encodes joined
  frame by frame, the trailing frames that are padding alone dropped,
  and the engine's overload at a seam waited out a few times.
- **A missing root keeps the daemon from starting.** `source.OpenRoots`
  fails the whole open when any configured root cannot be opened, so a
  library whose folder went away (renamed, deleted, or an unplugged
  drive whose mount point went with it) stops the sidecar at its next
  start, and every library loses what the engine serves until the folder
  is back. Wanted: start with a missing root left unmounted, report it,
  serve the rest, and mount it once it appears. Shipped workaround: none
  in the code, since dropping a root from the config whenever its folder
  is unreachable would unmount a library over a passing blip; the
  server reports the engine unreachable, and docs/admin-and-ops.md tells
  the operator to bring the folder back or remove the library.
