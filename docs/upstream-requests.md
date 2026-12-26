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
- **A scan canceled as it begins is warned of as a failure.** A scan
  loads its library's file index before the walk (`scan.Scan`), and
  whatever stops that load is logged as a warning, "scan fast-path
  disabled: could not preload file index", a canceled context included.
  Real use: a person deletes or moves a track just as the timed rescan
  begins. WaxDeck cancels the rescan so that the change goes ahead, and
  the server's log warns of a failure that is none. The same line now
  and then fails `TestADeleteWhileTheTimedRescanRunsGoesAhead`, which
  holds that a rescan stepping aside is not logged as a failure. Wanted:
  a canceled load ends the scan as canceled, with no warning. Shipped
  workaround: none.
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
  before it uploads, in Dart on the client. A backup of a library's
  files has to as well, on the server: a share's `#snapshot` holds the
  library many times over, and a `.DS_Store` Finder rewrites would have
  an unchanged library written again. Wanted: the names exported
  as data (litter, system folders and the `.trash-<uid>` rule), so
  WaxDeck's `make generate` can emit the picker's Dart set from them
  the way it emits the semantics ids, and a predicate for the server. A
  Go predicate alone keeps no Dart mirror in step. Shipped workaround:
  two hand mirrors, `app/app/lib/src/uploads/file_picker_port.dart` and
  `server/internal/service/backups_walk.go`, whose comments say to keep
  them in step with both functions. A test holds the second to what a
  scan passes over, for the names it knows.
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
- **One lookup MusicBrainz refuses ends the enrichment pass.** The
  client asks once: a 503 is neither waited out by its `Retry-After`
  nor asked again. `runSweep` then returns any identity error but a 404
  as the run's (`enrich/enrich.go`). The identity phases come first, so
  the art, lyrics and field phases, which ask other services, are
  skipped with them. Real use: MusicBrainz sheds load. On 2026-12-20 it
  answered 503 ("currently busy", `Retry-After: 1`) to half to two
  thirds of WaxDeck's identification lookups, at every pace tried. With
  `WAXDECK_ENRICHMENT_CONTACT` set, the nightly pass ends almost at once
  on such a night (against a stand-in refusing 55%, passes over 200
  artists ended after one to six requests), and a single stray 503 ends
  a quiet night's. Wanted: a 429 or 503 asked again a few times, each
  after its `Retry-After`, before it counts as a failure, and a
  MusicBrainz that stays out ending its own phases rather than the run,
  as a provider that trips ends its own (`stall`). Shipped workaround:
  none. The next night's pass goes on from where the last one ended.
- **A picture in an artist's folder is not read.** A scan looks for a
  cover in a track's own folder, or in the album folder above a disc
  subfolder (`scan/scan.go` `coverDirs`), and no higher, so an artist's
  front comes only from an enrichment provider or `SetEntityArt`. Real
  use: Lidarr with its Kodi and Emby metadata on, and Jellyfin saving
  artwork beside the media, both write an artist's picture as
  `folder.jpg` in the artist's folder, and a library kept for Navidrome
  can hold `artist.jpg` there, the first place Navidrome looks by
  default. WaxDeck passes over all of these. It asks fanart.tv, which
  needs a key, and Deezer, which goes by name and can answer with a
  namesake's face, and with `WAXDECK_ARTIST_ART=false` the artist stays
  initials. Wanted: `folder.*` or `artist.*` read as an artist's front
  from the folder that holds that album artist's albums and nobody
  else's, never the library root, ahead of the providers and leaving a
  pinned front alone. Shipped workaround: none. An administrator sets
  the picture by hand.
- **An RSS episode download cannot be paced.** The built-in `rss`
  provider copies an enclosure over the internal `netsafe` client as
  fast as the host sends it. Neither `PodcastConfig` nor `Options`
  carries a rate, a transport or a hook on the bytes, and
  `source.NewHTTP` takes the internal client, so a host can only swap
  the provider for one with its own address guard, login rule and media
  check. Real use: a WaxDeck server on a home connection downloads the
  new episodes its listeners' subscriptions ask for, and each can take
  the whole line while it runs. A limit on its downloads can hold
  URL downloads, playlist sync and YouTube shows through WaxTap's
  `HTTPClient`, which leaves RSS episodes the one bulk download outside
  it. Wanted: a hook on `Options` that the built-in provider calls for
  each stretch of an enclosure's bytes, such as
  `func(ctx context.Context, n int) error`, read live as
  `EnrichmentProviderList` is, so a limit can change without reopening
  the catalog. Time spent in it should not count as the host's silence,
  as time spent writing the file does not (`quietWrite`). Shipped
  workaround: none. The limit on the server's downloads leaves RSS
  episodes out, and its field and the admin guide say so.
- **Nothing says how big a library is.** The catalog holds each file's
  size (`file.size`), and no read adds them up: `Stats` counts items and
  duration over the whole catalog, `Libraries` lists the roots, and an
  item's `FileSize` is its primary file's, so summing a listing misses a
  book's other parts and counts a CUE rip once per track. Real use: an
  administrator choosing which libraries' audio a WaxDeck backup takes
  has to see each one's size beside the space free where backups go, and
  a choice that will not fit has to be refused before it starts. Wanted:
  each library's file count and bytes in one call, the podcast library
  included. Shipped workaround: a walk of each root that reads every
  file's size, over the network for a library on a NAS, started when the
  Backups screen asks and kept for ten minutes, the size reading as
  being counted until then.
- **A show with no cover is not given its feed's image while the feed
  stands still.** `Sync` sends the stored validators whatever the show
  holds (`podcast/podcast.go`), and a feed that answers Not Modified ends
  it there, so `upsert`, which would find the slot empty and fetch the
  image, never runs. Real use: the image host times out while a person
  subscribes, on a feed whose host honours validators, as most do. The
  show stays bare through every refresh until its next episode, which for
  a finished show is never. A cover cleared to go back to the feed's ends
  the same way. Wanted: `Sync` sending no validators while a show holds no
  cover, no pin stands on it and its feed names an image, and a call that
  fetches the image the show's row records on request, leaving the cover
  there until it has it. Shipped workaround: an ask for a show's picture
  fetches that image itself (`askShowFront` in `service/artrefresh.go`).
  Nobody asking, the show waits for its feed to change.
- **Writing an unchanged name can move a track to another album.** Any
  edit of a track's `artist`, `album_artist` or `album` files it anew,
  the value it has already included (`editTrackFieldsTx` in
  `store/sqlite/editfield.go`). With no album artist it is then filed by
  its first credited artist (`loadTrackForEditTx`), where a scan files
  it by its ARTIST text, and merging that artist into another changes
  the one and not the other. So one such track leaves for an album of
  its own, of the same name, and where all of them are written the old
  entry goes with the last: its cover and star are carried over, its id
  and a label set by hand are not. Real use: files with no ALBUMARTIST,
  their album renamed in the catalog alone, "The X" merged into "X"
  under Health's duplicates, and then the names written into the files,
  by Health's fix for tags out of sync or from the album editor. Wanted:
  an edit that leaves all three as they are leaves the track on its
  album. Shipped workaround: none.
- **Renaming an artist respells every credit they share.** `RenameEntity`
  writes each credit list that names the artist back joined with "; "
  (`substituteCredit` in `store/sqlite/entityrename.go`), so with Alpha
  renamed Gamma a track by "Alpha feat. Beta" reads "Gamma; Beta", in the
  catalog and, with write-back, in the file's ARTIST tag. Sent the name
  the artist has already, it changes nothing but those credits. Real use:
  guest credits, which most pop and hip-hop albums have. Wanted: only the
  artist's name replaced where it stands in the credit, its joining words
  kept where the splitter reads the same names back from the result, and
  a credit that reads the new name already left as it is. Shipped
  workaround: the artist editor sends a name only once it is changed
  (`metadata/rename_section.dart` in the app). One changed in the catalog
  alone goes into the files through Health's fix for tags out of sync,
  which writes each file its own credit.

## WaxTap

- **A widescreen video's cover URL keeps its letterbox.** For a video
  with no HD render, `Video.CoverURL` names a 4:3 render
  (`hqdefault.jpg` on the WEB client, which WaxDeck forces with
  WaxSeal) that letterboxes a widescreen picture, as its doc says. Real
  use: `eNKRaMMqm_Q`, one of a playlist acquired on 2026-12-19, whose
  `hqdefault.jpg` is 480x360 with 56 black rows at its top and bottom.
  A synced YouTube playlist whose first available entry is such a
  video takes it as its cover (`waxtapsource/snapshot.go`), a YouTube
  podcast takes its newest upload's as the show's image, and each such
  episode takes its own as the episode's art
  (`waxtapsource/provider.go`). A square tile draws each with a black
  band across its top and bottom. The WEB ladder's own URL, a 16:9 crop
  that leaves the letterbox off, answers WebP or AVIF. Wanted: a JPEG
  cover URL without the letterbox (the 16:9 `mqdefault.jpg` is one, at
  320x180), which serves all three, or the embed path's shaping
  (`internal/coverart` `Square`) exported, which serves the playlist
  cover alone: WaxBin fetches a show's and an episode's image by its
  URL. Shipped workaround: none.
- **An age-restricted video reads as a sign-in wall.** YouTube answers
  one with status `LOGIN_REQUIRED` and the reason "Sign in to confirm
  your age", which `ClassifyPlayability` gives `ErrLoginRequired`, what a
  bot check ("Sign in to confirm you're not a bot") answers too. So
  `ErrAgeRestricted` never comes. Real use: `HtVdAasjOgU` and
  `6kLq3WMV1nU`, looked up on 2026-12-22. A bot check passes and an age
  gate does not, so WaxDeck tries an age-restricted song's link three
  more times before it refuses it, and then says the video is private or
  needs a sign-in, where `age-restricted` is a refusal it gives at once
  (`acquireReason` in `service/acquire_failures.go`). One in a followed
  channel or playlist is looked up again on later checks for 90 days
  (`secondLook` in `waxtapsource/provider.go`). Wanted:
  `ErrAgeRestricted` where the reason asks for an age, as the one that
  says "private" already gives `ErrVideoRestricted`. Shipped workaround:
  a list skips a video the wall held back while others download.
- **A listing says how old each video is, and its entry does not.** The
  pages `Enumerate` reads give every video's age in words ("8 months
  ago", beside the view count in each `lockupViewModel`), and
  `PlaylistEntry` has no field for it. Real use: following a channel
  lists up to 1,000 videos and looks up 25 of them, since a lookup is two
  fetches, so the other 975 have no date. They are left out of Latest and
  Unplayed, and a show's page says no date for them. Wanted: the age on
  the entry as a time and its precision (a day, a month, a year).
  Shipped workaround: `undatedAt` and `listedBefore` in
  `service/podcasts_reads.go` place them where the list has them, and
  `dating` in `waxtapsource/provider.go` dates the new ones a poll finds
  past its 25 by the ones around them.

## WaxFlow

- **A timeline takes one fade for every seam.** `crossfadeSeconds` is a
  single number on `POST /hls/timeline` and on the signed render
  (`ConcatOptions.Crossfade`), so a queue fades at every seam or at
  none. Real use: an account with Crossfade set casts a live album, or
  plays it in a browser, and tracks that run into each other are faded
  at every join. A short track costs more: a fade it cannot carry on
  both sides refuses the whole timeline (`checkCrossfade`).
  Wanted: a fade per seam, zero for a butt join, in the mint's
  boundaries and the render alike, so WaxDeck can join album neighbours
  and shorten or drop the fade beside a short track. The render reads
  its fade from the signed URL rather than from the timeline, so the
  values have to reach it there for a queue of hundreds. Shipped
  workaround: `fadeAcross` in `internal/api/player.go` shortens every
  fade of a cast queue to half its shortest track, and `_holds` in
  `timeline_feeder.dart` ends a browser's run at a track shorter than
  the fade. Album neighbours fade.
