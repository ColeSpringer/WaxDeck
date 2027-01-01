# Upstream requests

The standing list of things WaxDeck wants from the sibling Wax repos.

## WaxBin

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
  the server's log warns of a failure that is none. Wanted: a canceled
  load ends the scan as canceled, with no warning. Shipped workaround:
  none. `TestADeleteWhileTheTimedRescanRunsGoesAhead`, which holds that a
  rescan stepping aside is not logged as a failure, passes over the line.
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
- **An import is placed by the file's own tags alone.** `AcquiredFile`
  takes no names to lay a file out by, so a download approved to a match
  lands in the folder its delivered tags give, and the match's names are
  written once it is there. An album with no release id in its files is
  keyed by its folder, so where the library already holds that release
  the edit makes a second album of it. An organize joins the two later,
  unless the first is keyed by its release id. Real use: a video from
  the channel "Queen Official", approved to the release by Queen, is
  filed under "Queen Official/Unknown Album". A download kept as it is
  gets the album "Title - Single" only once it has landed under "Unknown
  Album". An uploaded album with no album artist and guests on some
  tracks ("A", "A feat. B"), approved to one release, lands in two
  folders and becomes two albums, the second refused the release id.
  Wanted: on `AcquiredFile`, for a track, the names to place it by:
  artist and album artist (each a name or a list), album, title, track
  and disc number, year, genre, composer, whether it is a compilation,
  and the MusicBrainz release id. One left empty is the file's own. They
  go through what tags go through (`alignAlbums`) and count for
  `HoldUnits`. The release id finds an album keyed by it, and also one
  that holds it in its `mbid` column alone, as a match leaves it, which
  `AlbumPIDs` misses today. The file is placed under that album's title,
  album artist and year: `alignAlbums` takes only the title of a
  standing album today, so a file dated 2011 lands beside its album of
  1975. The plan gives that album's own title, album artist and year
  beside `AlbumPID`, since the match's spelling of either name starts a
  second album in the same folder, and its year can move an album of one
  song. An organize then finds the file in place once the host has
  written all three. A track put on the album by its pid ("An edit
  cannot put a track on an album in another folder") may keep a title of
  its own, but not an album artist, which names its folder. A
  destination that is taken is held under the codes there are, with its
  occupant, in the plan and again as it is applied, and `AlbumPID` names
  the album a file of those names would join. `AcquiredUnitFront` takes
  them too. They place the file and no more: its tags, and the item made
  from them, stay as delivered, since the host writes the names next
  under their own source and has to be able to take them back. So a
  title or number the tags lack is read off the staged name, not the new
  one (`meta.DisplayFallbacks`). A book has `AcquiredBook` and needs
  none of this. Shipped workaround: none as it lands. An administrator
  moves the file afterwards, with Move into place under Health's path
  rule or from the Organize screen. The second album is merged into the
  first as the match is approved. Some downloads are tagged with their artist as
  they come in (`sourcetags.Stamp`), and so are filed under it: a Topic
  channel's, an Art Track, and a video whose page has a Music card. A
  VEVO channel's is tagged with the name its title or the channel
  spells, which is not the artist's where the channel is named otherwise
  ("Iamdoechii").
- **An import cannot be taken back.** `ImportAcquiredUnit` and
  `ApplyImport` move staged files into a library, and no call moves one
  out again: a delete takes it to the trash or off the disk. A host can
  copy the file out and then delete it for good, which archives the item
  and lets the same audio bring it back, but the copy is outside the
  file lease, and the delete does not notice a file written in between.
  Real use: a download approved to the wrong release and undone a second
  later. The reviewer expects it back in the queue as if it had never
  been approved, and it stays in the library. Wanted: a call that takes
  imported files back to paths the host names, under the file lease and
  crash safe, on another volume too, with the sidecars that came along
  and the emptied folders removed, as Organize's undo does. The item is
  archived under a reason of its own (`ArchiveReason`) with its plays,
  stars and playlist places, so that importing the same audio brings it
  back as it does a deleted one (`scan.VerdictRevived`). Until then it
  reads as a deleted one does, out of every count, the trash list and
  the missing check. A file that joined an item the library had leaves
  that item on the file it had. Albums, artists and groups left empty
  are settled as a delete settles them. Refused with a reason for a
  read-only library, a file replaced since, and a cue rip's. Shipped
  workaround: WaxDeck's undo puts the tags and cover back and marks the
  entry reverted. The song stays in the library, as the app says, and a
  Rematch offered beside it opens a new entry over it.
- **No lookup from a MusicBrainz id, or from names, to an album.**
  `EntityByPIDs` takes pids. A release or release group id can be asked
  for only through the item fields `album_mbid` and
  `release_group_mbid`, which answer tracks and read every song to do it
  (90 ms at 100,000), past the indexes on `album.mbid` and
  `release_group.mbid`. Names have `Search` alone, one album at a time
  and by title, since the item fields `album` and `album_artist` match
  only the exact spelling. Real use: the review queue offers up to five
  releases for a download, and the reviewer wants to see which of them
  the library holds, in that edition or another. A rip with no ids has
  to be found by its names. Wanted: the albums that answer to each of a
  batch of release ids, release group ids, or pairs of album artist and
  title, as pids for `EntityByPIDs`. An id finds an album keyed by it,
  one that holds it in its column alone, and one it was folded into by a
  merge. Names are folded as a scan folds them, whatever the folder, so
  a pair can answer several albums. An album with nothing but deleted
  tracks is answered too, its `ItemCount` saying so. Shipped workaround:
  WaxDeck keeps a map of which album and group holds which id, read once
  whole and then followed through the change log, and asks for the songs
  of the albums it names. A rip with no ids is not found by its names.
- **An album does not say who it is credited to.** `EntityInfo` leaves
  `ArtistPID` empty for an album, and an album's `read.Bucket` has no
  artist. Its release group names one artist, so an album by "A feat. B"
  or "A; B" is A's alone. `SearchHit.Subtitle` is the only read that
  gives the credit. Real use: a list of albums, where two of one title
  cannot be told apart, and an album's page, whose tracks name guests.
  Wanted: on an album's `EntityInfo` and its bucket, the album artist as
  its tracks state it, and the artists it credits, in order, by pid and
  name. Where the tracks disagree it is what most of the live ones
  state, chosen as the group's artist is (`settleGroupArtistsTx`). Where
  none states an album artist both are empty, so that a host can tell
  that from a stated one, and the group's artist says whose it is filed
  as. Shipped workaround: a pinned album and the Albums index show the
  release group's artist, so the second name is missing. The album page
  takes the album artist most of its tracks state. Where none states one
  it takes the group's artist if that artist is behind more than half of
  the tracks, else the one name the tracks share, else "Various
  artists".
- **An episode's date does not say how closely it is known.**
  `FeedEpisode` carries `PubDateNS` alone, and a provider can know a date
  only roughly. Real use: following a YouTube channel lists up to 1,000
  videos and looks up 25, and the list says the age of the rest in words
  ("8 months ago"), so 975 episodes have a date that is right to within a
  month or a year. An app has to show no more of it than that. Wanted: the
  unit beside the date, on the feed's episode and the stored one. Shipped
  workaround: YouTube's own dates are whole seconds, so
  `syncsource.Approximate` marks an estimate in the microseconds of
  `PubDateNS`, and `syncsource.PrecisionOf` reads the mark back.
- **A facet bucket does not say when its entity was added or released.**
  `read.Bucket` carries a count, a label and a cover, so a host that
  lists a library's albums by facet cannot put them in the order they
  arrived or came out. The arrival takes a read of every track. The year
  takes a second read through `EntityByPIDs`, which works out each
  album's counts, libraries and cover beside it: 0.4 s for 10,000
  albums, on top of the facet's 0.3 s. The store reads the years alone
  (`AlbumYears`), and the facade does not pass it on. Real use: opening
  Albums to find what was imported this week, or this year's releases.
  Wanted: on the album dimension, two more values on each bucket: the
  latest `created_at` among the items the bucket counts, so that a query
  kept to one library says nothing of a song in another, and the album's
  year, 0 where it has none, as `EntityInfo.Year` gives it. The bucket
  for items with no album needs neither, and no new `FacetOrder` is
  needed. Shipped workaround: the app's Albums index takes the years from
  a map of every album that the server keeps in step with the change log,
  and orders by arrival on the album's pid, which holds the time the
  catalog first saw the album. So an album that gains a song keeps its
  place, and one a retag files anew reads as new. The Subsonic lists
  `newest` and `byYear` are made from an index of every track the server
  keeps for that API.
- **An artist's id the enrichment pass finds records no source.**
  `ApplyArtistEnrichment` fills `artist.mbid` and writes no
  `entity_curation` row, where a release group's and an album's id each
  get an unlocked one that names MusicBrainz (`enrichedIDLandedTx` in
  `store/sqlite/enrich.go`). By the rule that no row means the files
  said it, the id then reads as the files' own. A release group's type
  is overwritten in the same way, and one a person set without a lock
  leaves their row behind, saying "ep" is theirs while the group reads
  "album". Real use: a library tagged without MusicBrainz ids goes
  through the nightly pass, a namesake is picked, and an administrator
  opens the artist to see where the wrong id came from. Wanted: the row
  the other two ids get on both writes, whenever the value changes,
  taking over an unlocked row that stands there. The id must still count
  as found and not as edited: `editedIDJoin`
  (`store/sqlite/creditlists.go`) reads any row naming the artist's id
  as an edit, so with the row alone the next credit written to a file
  leaves it owing the id. Shipped workaround: the artist editor shows
  the id and names no source for it, whether the pass found it or the
  files said it. Reverting a review that renamed the artist puts such an
  id back as the files'.
- **An organize tag write takes over the source of values it only
  copied.** Where organize changes any tag of a file it moves, it stamps
  `organize` over the source of every field it wrote
  (`organize/organize.go`): the album artist, the track and disc numbers
  and their totals, though each came from the catalog and the file may
  have held it already. Locked fields are left alone, and a file that
  changes nowhere gets no stamp. Real use: an administrator corrects the
  album artist of an album in the catalog, without a lock, and then
  organizes it under a profile that writes tags. The correction no
  longer says who made it, and the track numbers the files always had
  say the organizer supplied them. Wanted: the stamp only on a value
  that is organize's own, which `TagField.Substitute` marks already, a
  compilation's "Various Artists". Any other field keeps the row it has,
  or goes without one. Shipped workaround: none. The metadata editor
  names the organizer as the source.
- **A year written into a file cuts the date it has.** An edit of `year`
  with write-back puts the bare year over the file's date, also where
  the year is the same: `2019-03-08` becomes `2019`
  (`tagEditsForFields`, `meta/writer.go`). No call puts a full date
  back: `EditFields` refuses one ("field year must be an integer"), and
  `SetItemTags` refuses `DATE` and `RECORDINGDATE` as reserved. Real
  use: a rip that names its release's day, or a download that carries
  the day it was uploaded, is approved to a match in the review queue,
  and the approval is taken back. Wanted: a year write that leaves a
  date of that very year as it is, and an item edit that takes a full
  date, which the scan of the file reads the year of. Shipped
  workaround: none. The file has the year alone, after an undo as well.
- **An album's original release date is not kept.** A file's dates give
  one year, from `DATE`, else `RELEASEDATE`, else `ORIGINALDATE` (the
  order `meta/waxlabel.go` gives `firstYear`), and the rest is dropped:
  `ORIGINALDATE` lands nowhere, and `SetItemTags` refuses it as
  reserved. Real use: a 2011 remaster of a 1973 album tagged by Picard,
  which writes both dates. It is filed, sorted and shown under 2011, and
  1973 is shown and editable nowhere. Setting the year to 1973 is the
  one way to sort it there, and with write-back that replaces the file's
  `DATE=2011-09-26` with `1973`. Wanted: an original date on the release
  group, as precise as it is known (a year, a month or a day), beside
  the year, which stays the edition's. It is read from `ORIGINALDATE`.
  Where a group's files differ, the year is chosen by the rule the
  album's year has (`model.AlbumYear`), and the most precise date of
  that year stands. A file can give two values under that key, since
  Picard's `ORIGINALYEAR` is folded onto it, in an MP3 ahead of the full
  date, so the most precise one counts there too. `EditEntity` sets and
  clears it, with write-back into every member file, and one set by hand
  stands over what the files say. The pass fills an empty one from the
  `first-release-date` of a group it looks up. Albums and tracks can be
  sorted and queried by it, the year standing in where there is none. A
  file with no other date goes on reading its year from it. Shipped
  workaround: none.
- **The enrichment pass keeps a pace of its own beside its host's.**
  `enrich.New` builds the clients for MusicBrainz, the Cover Art Archive
  and AcoustID at a request a second each, and for ListenBrainz and
  LRCLIB at two, and neither `Options` nor `config.EnrichConfig` carries
  a pace, a client or a hook. So a host that asks MusicBrainz too cannot
  keep the two of them under its limit, which is one request a second
  for an address, and past which it declines every request until the
  rate drops. Real use: `WAXDECK_ENRICHMENT_CONTACT` is set, and a large
  upload is still being identified when the nightly pass starts. WaxDeck
  asks every 1.1 seconds and the pass every second, nearly twice the
  limit. Wanted: a hook on `Options` the pass calls before each request
  it sends, a repeated one included, with the context and the request's
  host, which may wait or return an error, and one it calls after with
  the host, the status, the `Retry-After` and any error, so that a
  refusal either side meets holds both back. The pass's own spacing
  stays beneath the hook. Time spent waiting in it counts neither
  against a provider's 15 seconds (`providerTimeout`) nor against how
  long a busy MusicBrainz is asked again. Injected providers pace
  themselves and do not pass through it. Shipped workaround: none. The
  two run side by side.
- **A track cannot be given a start and an end inside its own file.** A
  window exists only for the tracks a cue sheet carves out of a rip
  (`PutScannedVirtualTracks`), and no call sets one on a track that has
  a file to itself. The columns it uses would not do for one: a re-tag,
  a move, a forced scan or a restore from the trash links the file again
  whole (`linkPrimaryFile`), and `start_frames` marks a file as shared,
  so write-back refuses it, Organize holds it and it exports no
  fingerprint. Real use: a song downloaded as a music video opens with
  talking or ends on half a minute of credits, a live recording runs on
  into applause, a rip has ten minutes of silence before a hidden track.
  iTunes keeps a start and a stop time for this and leaves the file
  alone. Wanted: a call that sets or clears a track's start and end, in
  milliseconds (a CD frame turns a typed 12.34 s into 12.33 or 12.35),
  an end of 0 being the file's. It is refused, with a reason each, for a
  book, an episode, a cue track, a file whose length or sample rate is
  unknown, and a range that is empty or outside the file. Nothing is
  written to the file, and a read-only library's track takes one.
  - `ItemView` carries it apart from a cue window: `StartMS` and `EndMS`
    with a flag of its own, `Virtual` false. `Location.Span` answers it
    in samples.
  - The item's duration is the trimmed one, in the view, the
    `duration_ms` field, the rollups and the stats.
  - It belongs to the audio it was set on. It is kept through a forced
    scan, a re-tag from outside, a move, Organize, the trash and back,
    and where an identical copy takes the file's place. Another encoding
    that becomes the primary plays whole. It goes when the file's audio
    is replaced or the track is made a book.
  - Everything about the file stays the whole file's: tag write-back,
    Organize, delete, upgrades, loudness, peaks, the fingerprint, and
    the length a `PortableRef` is matched by.
  - Setting it moves resume positions and bookmarks with their audio, as
    `SetChapters` does, one left outside going to the nearer edge, and
    logs an item change.
  - `Lyrics` answers timed lines on the trimmed track's clock and
    `SetLyrics` takes them on it, so lines from the file, a sidecar or a
    person move with the start. A provider's were matched by the old
    length or by none, so they stand until a pass asks again by the new
    one.

  Shipped workaround: none. The track plays whole.
- **Another album title for one song of a merged album renames the whole
  album.** An album of three songs, one in folder a and two in folder b,
  made one by a merge or by moving two of the three. The song in a is the
  only one whose own names and folder make the album's key. Given another
  album title by `EditFields`, with or without `AlbumTarget{Off}`, it does
  not leave: the one row stays and takes the new title, with the other two
  songs, still titled as before, on it. Given to one of the other two, or
  with all three in one folder, the song leaves as it should. Seen at
  `98601d1`. Real use: a person merges the two halves of an album under
  Duplicates in Health, sees that one song belongs elsewhere, and corrects
  its album in the metadata editor. The album is then listed under that
  song's new title. Wanted: the song leaves and the others keep the album
  under the title it had, as songs put on an album do since `98601d1`.
  Shipped workaround: none in the editor. The undo of an approval puts
  the others on the album by its pid before the song leaves (`byItself`
  in `service/heldleave.go`).
- **One file's label, barcode, catalog number or country cannot be
  written.** They are an album's fields, and a write of one goes into
  every file of the album. Real use: two singles of two labels in one
  folder, or a download beside a rip, approved one by one and one of them
  undone. That song's file has to say its own label again while the
  others keep theirs. Wanted: a write of an album's tag fields into the
  files named alone, owed by none of the others. Shipped workaround: the
  undo gives the song an album title of its own in the catalog for a
  moment, writes there, and puts the song back (`ownWords` in
  `service/heldleave.go`).
- **An artist an edit merges away comes back as somebody else.** An edit
  that credits all of an artist's songs to one the library has merges the
  first into the second (`renameArtistTx`). Credited back, the first has
  its id and names again, but on a new row: its pid, its star and its
  picture are gone, and where nothing is written to the files its id is
  too. Where the library has nobody of the new name the row
  is renamed in place and all of it comes back. Of several artists that
  one edit gives one new name, the oldest row is renamed and the others
  are merged into it, so an album whose first song is a guest's loses its
  artist that way too. Real use: a download by a starred artist, approved
  to the wrong artist, who is in the library, and undone. Wanted: an
  artist whose songs an edit credits to another is kept with star and pid
  for when they come back, as an album with no songs is. Shipped
  workaround: none.
- **A track's ALBUMARTISTSORT cannot be written, nor one file's
  ARTISTSORT.** An edit that changes a track's artist or album artist
  takes the sort tag off with the name, and no edit puts it back: the
  artist's `sort` writes ARTISTSORT alone, one value into every track the
  artist is first credited in, those whose tag spelled a guest too
  ("Bowie, David feat. Queen"). Real use: files tagged by Picard, which
  writes both on every track, approved to a wrong match and taken back.
  Wanted: `artist_sort` and `album_artist_sort` as item fields, as
  `title_sort` and `album_sort` are. Shipped workaround: the artist's own
  edit where the entry's tracks are all the library has of the artist
  (`sortNamesBack` in `service/matching.go`), which goes then.
- **A best-of by one artist flagged as a compilation goes under Various
  Artists.** With no album artist, `identity.AlbumAnchor` files every
  flagged song there. Real use: files from iTunes, whose "compilation" box
  people tick on a greatest hits, with no album artist set. The album
  leaves that artist's page. Wanted: an album whose flagged songs all name
  one first artist stays that artist's. Shipped workaround: none in code,
  an album artist typed in the album form puts it back.
- **An artist's id cannot be written to chosen files.** `EditEntity`
  with write-back is the one call that puts an artist's id in a file, and
  it writes every file crediting the artist. An album's id reaches that
  album's files alone. Real use: approving one album by an artist with a
  hundred others in the library, with Write tags to files on. The approved
  files should take the artist's id beside the release's, and nobody asked
  for the other albums to be rewritten. Wanted: an item edit with
  write-back that also pays `artist.mbid` on the item's own files, or a
  list of members on the entity edit. Shipped workaround: an approval
  writes the ids to files only where no other track credits the artist,
  and otherwise leaves them in the catalog.
- **An artist's id cannot be given to the catalog alone.** Every
  `EditEntity` counts as somebody's word, so each file crediting the artist
  owes the id, whatever source the edit names. An album has
  `ApplyAlbumFacts` for this, an artist has nothing. Real use: the approval
  of the entry above. The artist's other files, which nobody asked to
  change, owe an id from then on. Wanted: the id recorded as the pass
  records one it found, owed to no file. Shipped workaround: Health lists
  an owed artist id only where a person gave it.
- **A guest's id the enrichment pass found does not count as known.** A
  file takes an artist's id only with one for everybody it credits, and a
  guest's is read from the file or a person's hand
  (`creditReader.id` in `meta/creditlists.go`), never from what the pass
  matched, though the catalog holds it. Real use: a wrong artist corrected
  by hand with write-back on, in a library of pop or hip-hop whose files
  carry no ids. The nightly pass has identified the guests, and every track
  with one is refused with "none is known for Delta". Wanted: the pass's id
  counted, or the reason saying that one is found and unconfirmed. Shipped
  workaround: none. The notice names the guest, and saving the guest's id
  in their editor writes both.
- **A file that cannot take an artist's id is out of sync for good.** A
  file that credits "A feat. B" with B unknown refuses A's id and goes on
  owing it. The refusal is a row of its own that the next write of any
  other tag drops (`PutWriteDiagnostics`), so nothing lasting says that
  the file cannot take it. Real use: an administrator corrects a popular
  artist's id, and every guest track with a lesser-known name owes it from
  then on, with no edit that clears it. Wanted: such a file owes nothing
  until the others' ids are known, or the refusal stays until then.
  Shipped workaround: Health leaves out a file whose refusal is newer than
  what it owes, and lists it again once another tag of it is written.
- **An owed row does not say whether a value is to be written or taken
  off.** `album.label` is owed both by a file that lacks an edited label
  and by one that still holds a label the catalog gave up. `OwedStrip` is
  not on `FileDiagnostic`, and only the wording of `Detail` differs. The
  first is paid by the label's edit, which for the second would clear a
  label the file has of its own. Real use: Health's fix after a wrong
  release id was corrected with write-back off, on a server that lets
  enrichment write tags. Wanted: the strip on the row, or one call that
  pays what an item's files owe. Shipped workaround: a value nobody gave is
  paid by making the album's id edit again.
- **An edit cannot pass a match's locks and stop at a person's.**
  `Force` passes every lock, so a host that lets an edit through what an
  approval locked must first be refused, read who holds each field, then
  force. A lock set in between is passed over, and a rename has to be
  checked across every member. Real use: a person corrects a typo in an
  approved title, on a server where others lock fields. Wanted: on each
  edit's options, a force that stops at locks held by `user`, for renames
  and batches too, with `SkipLocked` counting only those. Shipped
  workaround: `pastProviderLocks` runs the edit twice, with a copy of which
  names share a lock.
- **A merge drops a value a person locked for one a service locked.**
  Where both sides hold a field, the survivor's value stays whoever locked
  it, and takes the person's lock (`settleMergedValuesTx` in
  `store/sqlite/merge.go`). Real use: one album stands twice, one approved
  and one with a label an administrator typed and locked. Merged from
  Health's duplicates into the approved one, it keeps MusicBrainz's label,
  reads as locked by that person, and refuses the next match in their name.
  Wanted: a person's locked value beats a service's, as their lock already
  does. Shipped workaround: none.

## WaxTap

- **An entry that is looked up loses the channel its list credits.** A
  list credits a music video to the artist's own channel ("Doechii"), and
  the video names the VEVO channel that uploaded it ("IamdoechiiVEVO").
  `Enumerate` with `Enrich` puts the second over the first in
  `PlaylistEntry.Author`, and `Video` holds it too, so the list's credit is
  gone for the entries looked up. Real use: downloading a playlist of music
  videos. Wanted: the list's credit kept on the entry beside `Video`'s.
  Shipped workaround: `sourcenoise.VevoCredit` reads the artist off the
  title where that opens with the channel's name written out, and otherwise
  drops the suffix, so that song is filed under "Iamdoechii".
- **A sidecar that refuses every video still pings as ready.** WaxSeal
  counts the requests in a row it refused a video's context or stream
  token (`consecutive_player_context_failures` in `/ping`, since 1.7.3),
  and `PingSidecar` does not read it: `SidecarHealth` has the launches
  that failed and the sessions YouTube refused, and no count of this.
  Real use: the admin dashboard's YouTube sidecar tile, which says what
  the last ping said. A session that answers the probe and serves no
  video reads as ready there, while every download goes to YouTube's
  other clients and only the server's log says so
  (`web-context-fallback`). Wanted: the count on `SidecarHealth`. Shipped
  workaround: none. The tile reads ready, and each such download logs a
  warning.

## WaxFlow

- **A joined MP3 loses what lies behind a first file that was cut short.**
  The engine plays joined files to the length the first one's Xing or Info
  frame states. Where that file broke off, the count runs on into the next
  one and ends there: 4 s of an 8 s file with a 6 s file behind it play for
  8 s of their 10. Real use: an audiobook somebody made with `cat` or
  `copy /b` out of downloads, one of which broke off. Wanted: the files
  behind it played whole, as they are behind a whole one. Shipped
  workaround: none where the engine plays the book. Where the server joins
  the parts itself (`internal/mp3join`), all of it goes out.
- **An MP3 cannot be cut without re-encoding.** `cutCodecs` in `cut.go`
  holds Opus and AAC, so a from/to span of an MP3 is encoded again. Real
  use: an album ripped to one MP3 with a cue sheet. Each play of one of
  its tracks is encoded as it streams, which costs a second lossy pass
  and a transcode slot, where a track of an Opus or AAC rip is moved as
  it is. Wanted: one span of an MP3 on the packet cut, as an MP3. It
  starts one frame early, since the first frame kept overlaps the one
  before it, and as many more as that earlier frame's bit reservoir
  reaches back. Those frames, with what lies before the asked start, are
  stated as the Info frame's delay. In a trial with WaxFlow's own
  encoder a cut then decoded as the whole file does after 2 frames at
  320 kbps and 2 or 3 at 128. The plan declines where the delay is more
  than the frame's 12 bits hold (4 frames at 64 kbps mostly are), which
  `buildInfoFrame` writes as none today, and for several spans, since a
  later one would open on another frame's reservoir. The caps have to
  name it as well: `CutFormats` lists only formats that also have an HLS
  form, which MP3 has not, so a client has to be able to tell that this
  one is cut on the live stream alone. Shipped workaround: none. WaxDeck
  has the track encoded, to Opus or AAC as the player takes it. It is
  encoded to MP3 a second time for a DLNA renderer that does not take
  MP4 audio, and for a Subsonic client that sets a bitrate cap and names
  no format.
