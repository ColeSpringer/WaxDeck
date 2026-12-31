# Upstream requests

The standing list of things WaxDeck wants from the sibling Wax repos.

## WaxBin

- **Undoing an approval that renamed an artist makes a new artist where
  the file states no album artist.** At `353d513` an edit that gives a
  song's artist and album artist back, the second as empty, does not
  rename the artist in place. The credit row the approval wrote under
  `album_artist` counts as one the batch leaves behind, since the batch
  names no album artist for that song (`artistRenameCoveredTx`, the
  `RoleAlbumArtist` case, in `store/sqlite/editrename.go`), so the old
  name gets a new artist. The one it was before keeps nothing of its own:
  its pid, star and MusicBrainz id are gone. At `378ad58` all three
  survive. Real use: a download, whose files seldom state an album
  artist, approved to the wrong artist in the review queue and undone.
  Wanted: a song whose album artist the edit leaves empty counts as moved
  where the name it is filed under then is the new one. Shipped
  workaround: none, WaxDeck stays on `378ad58` until then. A host can
  write the id again, but neither the pid nor the star.
- **The last song an album has of its own cannot leave it alone.** At
  `353d513` a song put on an album (`AlbumTarget{On}`) stays there only
  while a song that is there by its own names or ids does. When the last
  of those is taken off by `Detach` or `AlbumTarget{Off}`, the album goes
  along with it and gives up its release id, and the songs put there lose
  the release too, out of their files as well with write-back
  (`takeAlongTx`, `guestsGiveUpTx`). When its album title is edited
  instead, the album is renamed under them and keeps the id. Real use:
  two downloads of one release approved one by one in the review queue.
  The first began the album and the second was put on it. The first turns
  out wrong and is undone, detached from the item menu, or retitled by
  hand, and the second loses its release, or is on an album of another
  name. Wanted: in all three the song that leaves goes to an album of its
  own names, and the songs put there stay on the album, which keeps its
  pid, id, facts and cover. Shipped workaround: none, WaxDeck stays on
  `378ad58` until then, where an approval joins albums by a merge.
- **An album cannot be given the facts of its release by a host that has
  them.** What the pass finds by an album's release id is recorded as the
  release's: no file owes it, and it goes when the id does
  (`ApplyAlbumFacts` on the store, new after `378ad58`). `Library` does
  not offer that call. A host has `EditEntity` alone, which records an
  edit whatever source it names: it outlives the id, stands over the
  files, and every file that lacks it owes it. The pass itself looks up
  an album's release only where a MusicBrainz contact is set. Real use: a
  download approved onto an album of somebody else's files, on a server
  with no contact set, which is the default. The approval has the release
  in hand, and either the album goes without its label and barcode, or
  every other file on it is listed as out of sync. Wanted:
  `ApplyAlbumFacts` on `Library`, by the album's pid and the release id,
  with the pass's own rules. Shipped workaround: none, WaxDeck stays on
  `378ad58` until then, where filling a shared album's facts leaves its
  files owing nothing.
- **A music track cannot be marked explicit.** `explicit` is an episode's
  field alone (`episodeEditFields`), and `ItemView.AdvisoryFlagged` is
  always false for a track. What a file states, `ITUNESADVISORY` in a
  tag or the rating atom of an MP4, reaches the catalog as a custom tag.
  MusicBrainz does not give the flag, so for most songs a person has to
  set it. Real use: a parent whose child's account may not play explicit
  content. The setting hides explicit episodes and leaves every song, and
  the editor has no switch to mark one. Wanted: `explicit` as a field
  of a track, read from `ITUNESADVISORY` and MP4's rating (1 and the old
  4 are explicit, 2 is clean), set and cleared by an item edit, locked
  and written back as other fields are, queried by the same `explicit`
  field, and counted by `AdvisoryFlagged`. Shipped workaround: the custom
  tag, which a person can type under the editor's Tags. Subsonic clients
  are told of it, and an administrator can deny it to an account by a tag
  rule. The explicit setting does not read it.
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
  the server's log warns of a failure that is none. Wanted: a canceled
  load ends the scan as canceled, with no warning. Shipped workaround:
  none. `TestADeleteWhileTheTimedRescanRunsGoesAhead`, which holds that a
  rescan stepping aside is not logged as a failure, passes over the line.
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
- **A track cannot be taken off its release group alone.** `Detach`
  frees a track from an album that holds a release id, and the group's
  id comes off its file with that one. Where the album holds none it
  refuses, although the file names the group's, and it refuses an
  album's only track. That one's way out is to clear the album's id,
  which leaves the group's in the file where the group has another
  album. Editing the track back to its own names leaves it there too, so
  the next forced rescan files the track in that group again. Real use:
  the library has a rip the nightly pass matched to its group and to no
  edition. A song from YouTube is approved to one edition of it, the
  next pass, writing into files, gives the song's file the group's id as
  well, and the approval is undone. Wanted: `Detach` takes a track off
  its group wherever the file names the group's id, an album's only
  track included. The id comes off the file, and the track is filed by
  its own names. The group and its other albums keep theirs. Shipped
  workaround: an undo gives the song an album title of its own, which
  takes it to a group of its own, writes a made-up id over that group's
  and clears it.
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
- **An edit cannot put a track on an album in another folder.** An item
  edit files a track by its names and its folder (`albumChainKeys`), so
  one given the artist and title of an album kept elsewhere starts a
  second album of that name, and `EditEntity` refuses that one the
  release id the first holds. No field names an album, and `SetItemTags`
  refuses `MUSICBRAINZ_ALBUMID` as reserved. A host can merge the second
  album into the first and write both ids again. To undo it, it gives
  the track an album title of its own, detaches it, forgets the fold and
  edits it back. That is seven calls, any of which can fail with the
  others done, and a track detached under the album's own names keeps
  the group's id in its file. Real use: a song of an album the library
  has, downloaded later or lying in a folder of its own, approved to
  that release in the review queue. Wanted: an item edit that names, by
  pid, the album to file the track on, with the fields it writes and in
  the same transaction. The track stays there when it is read again or
  moved, as a merged one does, and with write-back its file takes the
  release ids the album's own files name. Naming no album takes it off
  again and files it by its names and folder, also where its title is
  that album's own: the album's and the group's ids come off its file,
  no fold is left that only this track needed (another song of its
  folder may rest on the same one), and the album keeps its ids and its
  artist. An album of another library is refused. Shipped workaround:
  WaxDeck merges the second album into the first as it approves, writes
  the ids again, and keeps in the review entry what an undo needs. The
  undo gives the song a title only it has, detaches it, writes a made-up
  id over any its file still names, clears that, forgets the folds it
  alone rested on and edits it back.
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
- **A guest in ARTIST splits an album that states no album artist.**
  With no ALBUMARTIST an album is keyed on the whole ARTIST text
  (`anchorCredit`), so in one folder "A" and "A feat. B" make two albums
  of one title, both under A's name, and the organizer and the importer
  lay them out in two folders ("A", "A feat. B"). A file that repeats
  ARTIST, one value per artist, goes by the first and stays with the
  rest. Real use: rips and downloads tagged with a guest on some tracks
  and no album artist. Wanted: a credit in one value treated as a
  repeated one is. The album is keyed on the first artist the credit
  names, as the track's own artists are read from it
  (`SplitPerformerCredit`, or the whole text where one id makes it one
  artist), in a scan, an edit and the importer (`releaseGroupKey`), and
  `{albumartist}` is that artist. A stated album artist and a
  compilation are left as they are. An album whose key this changes
  keeps its pid when its files are read again. Shipped workaround: one
  album artist given to every track and written to the files, which
  makes one album, in one folder once it is organized. Merging the pair
  Health's Duplicates lists ("Same title and album artist") lasts only
  until then: the files go to two folders, and at the version WaxDeck
  runs on a forced rescan parts the album again.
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
- **A genre rule cannot match one genre of several.** The query field
  `genre` compares an item's genres joined as one text
  (`store/sqlite/fields.go`), so `is Rock` misses a track holding "Rock;
  Dub", `isNot Rock` keeps it, and `contains Rock` takes "Punk Rock" as
  well. It compares letter for letter, so `hip hop` misses "Hip-Hop",
  which the catalog files as the same genre. `genre_pid` compares each
  genre but takes a catalog id, which a person writing a rule and an
  imported `.nsp` do not have. Real use: a smart playlist "genre is
  Rock", made in the app or brought from Navidrome, over files that list
  two genres. Wanted: `genre` compared with each of an item's genres by
  name, a book's included. `is` and `in` match an item that has the
  genre, under the key the catalog files a genre by
  (`identity.MatchKey`), and a name merged into another genre finds that
  one. `isNot` and `notIn` are their opposites, as they are on
  `genre_pid`: an item with that genre among others is left out, and one
  with no genre is kept. `contains`, `startsWith` and `endsWith` look
  within one genre at a time. Presence, and sorting by `genre`, stay as
  they are. Shipped workaround: none. A rule written with `contains`
  reaches the track, and "Punk Rock" with it.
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
- **A lock does not say who set it.** A row of `field_provenance` or
  `entity_curation` holds one source, the value's, and the lock is a bit
  beside it. `Library.Lock` keeps the source it finds, and on a field
  locked already it writes nothing (`setLock` in
  `store/sqlite/provenance.go`). So a lock a person puts on a value from
  MusicBrainz reads the same as the one a review approval set as it
  wrote that value. A merge has the same effect on an album, a group or
  an artist: the survivor keeps its source and takes the other's lock.
  Real use: an approval locks each field it writes, so that no rescan
  undoes it. A person who then corrects a typo in an approved title is
  refused, though nobody meant to keep them out, and a host cannot let
  that edit through without also passing over what people locked
  themselves. Wanted: the lock's own source and provider beside the
  value's, on `FieldProvenance` and `EntityCuration`, an `art` or
  `lyrics` row included, where the picture's or the words' source now
  hides the lock's. An edit with `LockOn` records its own attribution as
  the lock's. `Lock` and `SetArtLock` record a person's unless the
  caller names another, which a host putting an earlier lock back needs,
  and so may an edit. The last to lock is the one recorded, a `Lock` on
  a locked field included. `LockUnchanged` leaves the record alone and
  an unlock clears it. A lock that moves, in a merge or between `artist`
  and `credit.artist`, takes its record along, and where both sides were
  locked a person's stands. What a lock refuses stays as it is. Shipped
  workaround: WaxDeck lets an ordinary edit pass a lock whose source is
  `enrichment`, and keeps a table of the fields people locked with the
  editor's lock button, since `Lock` leaves the value's source on those.
  A merge still hides who locked a field of the album, group or artist
  that is left.
- **A track's medium cannot be written to its file.** `MEDIA` is read
  onto the album alone, from the first of its files a scan reads
  (`newAlbumTx` in `store/sqlite/entities.go`), so a set of a CD and a
  DVD reads "CD" and no track says which disc it is on. An album's
  `media` edit stays in the catalog with write-back on, since one value
  for every file would be wrong for such a set
  (`meta.EntityFieldTagKey`), a track has no such field, and
  `SetItemTags` refuses the key as reserved. Real use: albums with a
  bonus DVD, tagged by Picard, which writes each disc's own medium. A
  medium an administrator types for an album whose files name none is
  also lost when the catalog is reset or rebuilt from the files, where
  the label typed beside it comes back. Wanted: `media` as a field of a
  track, read from `MEDIA`, set and cleared by an item edit, and written
  back as its other fields are. The album's is then what its tracks say,
  each medium once in disc order, joined as the release matcher splits
  it (`mediaAlternatives`), and one set on the album by hand stands over
  that. One the pass filled stands only while no track names a medium.
  Shipped workaround: none. An album's medium, typed or taken from an
  approved release, is in the catalog alone, and the editor says so.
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
- **An album that holds a release id is not given that release's
  facts.** The release match walks albums with no id
  (`AlbumsNeedingReleaseMatch`), and the album fields phase asks
  injected providers alone and takes a label and a year from them
  (`model.AlbumFillFields`), so no phase looks up an album's release.
  Where the match itself finds the release by its barcode, the answer
  holds the label, catalog number, medium and country too, and only the
  id is kept. A book's release id is looked up for its publisher, ASIN
  and ISBN (`enrichBook`). Real use: an administrator pastes a
  MusicBrainz release id into the album editor, or a nightly pass
  matches an album from its barcode, and the album page goes on showing
  the rest blank. Wanted: an album's barcode, label, catalog number,
  medium and country filled from the release its id names, whoever set
  the id, each only where it is empty and unlocked, recorded as
  MusicBrainz's. All but the medium are written back as an enriched
  label is. Where the edition tier guessed the id, none of them is, as
  the id itself is kept out of the files. The label and catalog number
  are the first the release lists, `[no label]` counting as none. The
  medium goes on the album in the catalog alone, and only where every
  disc has the same one. It gives way to what the tracks say once they
  carry a medium of their own ("A track's medium cannot be written to
  its file"). A scoped run on the album does it at once. What was filled
  from an id goes when the id is changed or cleared, as the art fetched
  for it does, and from the files where that edit is written back.
  Otherwise a wrong release's barcode would have the next pass match
  that release again. Shipped workaround: a review approval writes them,
  and a button in the album editor fills them in from the id the album
  holds, one album at a time.
- **A file's second label or catalog number is dropped.** A scan keeps
  the first `LABEL` and the first `CATALOGNUMBER` a file states
  (`meta/waxlabel.go`), and an album's write-back writes one value over
  all of them. Real use: Picard writes each label and catalog number of
  a release as a value of its own, and releases with two are common. The
  album shows the first alone, and an edit of either field with
  write-back, a review approval included, takes the others out of every
  file. A host that puts the edit back has only the first to put. Wanted:
  both fields read, kept and written back as the list they are, shown
  joined, an edit taking several values. Shipped workaround: an approval
  leaves alone a label or catalog number from the files that is one of
  those the release lists. It writes over any other, and a second one in
  the file is lost.
- **A scan drops the credits a file names.** Of a track's credits a scan
  keeps its artists, album artist and composers (`meta/waxlabel.go`).
  `LYRICIST`, `WRITER`, `ARRANGER`, `CONDUCTOR`, `PRODUCER`, `REMIXER`
  and the like are written by a credit edit (`roleTagKeys` in
  `meta/writer.go`) and read by nothing. Real use: Picard writes all of
  them, so a tagged library shows no producer or lyricist though every
  file names one, and a host that fills in empty credits takes them for
  missing: its write replaces what the file says, and taking it back
  leaves the tag empty. Wanted: those keys read into the item's credits as
  the composers are, with the file as their source. Shipped workaround:
  WaxDeck looks into the file first and leaves alone a credit it names,
  which then shows nowhere.
- **The rule that names a release group's type is not exported.**
  `mapReleaseGroupType` in `enrich/map.go` turns MusicBrainz's primary
  and secondary types into the five words `release_group.type` takes, and
  a host has `model.ValidReleaseGroupType` alone. Real use: a review
  approval records the approved release's type on its group, which the
  nightly pass records too. Told by two copies of the rule, two albums of
  one kind are typed apart once one of them changes. Wanted: the rule
  exported from `model`, beside `ValidReleaseGroupType`. Shipped
  workaround: WaxDeck's MusicBrainz client carries the same rule.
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
