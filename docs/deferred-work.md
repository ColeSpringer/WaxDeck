# Deferred work

The tracked list of WaxDeck work that was cut from an otherwise
shipped slice.

Every entry carries a gate tag saying what actually blocks it:

- `[in-repo]` nothing blocks it; it was cut for scope and is ours to
  build whenever it is picked up.
- `[upstream]` needs sibling-repo work first; the ask itself lives in
  upstream-requests.md and the entry names it.
- `[hardware]` needs a device or environment the dev box lacks
  (a phone, a head unit, real cast hardware). Docker used to be on that
  list and is not: it is available here, and `make up`, `make dist`, and
  `make goldens-linux` all depend on it.
- `[roadmap]` deliberately rides a named later slice; listed here
  only because the cut happened mid-slice and would otherwise read
  as forgotten.
- `[third-party]` needs a fix in a dependency outside the Wax repos;
  the entry names the package and what WaxDeck does meanwhile.
- `[decision]` held by a product call that is the owner's to make; the
  entry says when it was made and what lifts it.

## Playback and apps

- `[decision]` **The engine is addressed by root-relative paths, not
  pids** (2026-11-05). The bridge spells every source as
  `root/relative/path` and proxies every stream through the server. The
  engine can resolve `pid:` over HTTP without reading the catalog
  (`pidLookupURL`, answered by a lookup route built on WaxBin's `pidpath`,
  whose package example shows one), but taking that up adds an
  authenticated route the engine calls back into, and every uncached
  resolution then depends on the server. Pids
  would buy location-free references and a transcode cache that survives
  a move; neither is wanted while every stream is proxied through the one
  origin. Lifts when clients fetch from the engine directly.
- `[third-party]` **The Linux tray icon does not come back when the
  panel restarts.** cnativeapi (under tray_manager 0.6+) registers the
  StatusNotifierItem with the watcher once, at creation, and never
  watches the watcher's name; restart waybar, xfce4-panel or kded, or
  start a bar after the app, and the icon is gone until the app
  restarts. The appindicator library behind tray_manager 0.5 re-registered
  on `NameOwnerChanged`. Wanted from cnativeapi: watch the two watcher
  names and re-register when one appears. Meanwhile: none; the app is
  reachable from its window and the tray is a convenience.

- `[third-party]` **Installing the Linux tray icon can stall the UI for
  up to two seconds per watcher name.** cnativeapi registers with
  `g_dbus_connection_call_sync` and a 2000 ms timeout, tried for the
  KDE and then the Canonical watcher name, on the thread Flutter's UI
  runs on. A watcher that is present but slow to answer freezes the app
  right after sign-in. Wanted from cnativeapi: the asynchronous call, or
  registration off the UI thread. Meanwhile: none; a missing watcher
  answers at once and a slow one is rare.

- `[in-repo]` **A touch never holds the browser menu off before a
  sheet appears.** `WaxSecondaryTapRegion` is pointer-driven, and
  Flutter's mouse tracker raises enter and exit for mouse and stylus
  only. The window that matters is covered from the other side -
  `waxWithoutBrowserMenu` holds it across every menu route and option
  sheet, whatever opened it - which leaves only the long press itself,
  before the menu appears. On a canvas-drawn card no browser has much to
  offer there, so this is recorded rather than fixed: closing it means
  raising the hold on a touch pointer-down and releasing it on up, and a
  `Listener` per row on every platform is a poor trade for a menu that
  may never render.

- `[third-party]` **On the web a press in a card chip's square corner
  that overlaps the play disc goes to the chip.** On a cover narrower
  than about 147 px a chip's 44 px square reaches into the hover play
  disc's circle. Natively the shape drawn on top takes the press
  (`_OutsideDisc` in `cards.dart`): inside the chip's circle the chip,
  in the rest of the disc's circle the disc. With semantics on (a screen
  reader, the e2e suite) Flutter's web engine routes a click to the
  topmost semantics node's rectangle instead, so the chip's whole square
  takes it; a headless run at 111 and 120 px tiles opened the menu and
  toggled the pin there, where the rule says play. Raising the disc's
  node above the chips would give part of each visible chip to the disc,
  which is worse. Wanted from Flutter: route a semantics click through
  the hit test at its point. Meanwhile: none; the lens is a few pixels
  deep, on narrow covers only.

- `[in-repo]` **The rule editor does not say which fields can never
  reach `.nsp`.** An export's report names every loss after the fact;
  WaxBin's `playlist.NSPExportableFields()` lists the query fields that
  have an `.nsp` name at all, alias spellings included, which is enough
  to grey a field in the editor before it is picked. Not adopted: a
  field on the list can still be lost for its operator or value, which
  only the export report answers.

- `[decision]` **Leaving the playlist rule editor drops what was typed in
  it, unasked** (2026-12-21, narrowed 2026-12-28). It keeps a draft only
  while its page stands: its own back arrow, the browser's back, a move
  that replaces the page, and a tab tap that clears another section's
  pages off a tab's saved stack all drop it. The metadata editors ask
  first, through `LeaveGuard` (`metadata/leave_guard.dart`), which this
  one could sit in too. Lifts when the owner wants its drafts kept.

- `[in-repo]` **A platform call that never answers wedges the player
  until restart.** `JustAudioEngine` bounds loads, window edits, and a
  replay, and a load stuck behind a held edit reports the transport, but
  just_audio runs every playlist call in turn under one lock (media_kit
  adds its own on mpv), so one call that never returns holds every later
  load there for good. The app plays through two such players
  (`DeckedEngine`), and a load goes to whichever is in use, so the other
  one is reached only by an item already waiting on it. Recovering means
  giving the stuck one a new `AudioPlayer`: `JustAudioEngine` keeps its
  own for life, and `DeckedEngine` builds its two decks once. The port's
  own `seek`, `pause`, `stop`, and `dispose` are still unbounded, so on
  such a player the seek a session's replay starts with waits forever
  before the bounded replay is reached.

- `[in-repo]` **Preferences have no offline copy.** A change made offline
  waits in the outbox and is laid over every read, but a launch with no
  server cannot read the document at all, so preference surfaces draw
  their defaults and a change waits for the first read. A mirror of the
  document beside the outbox would close it.
- `[in-repo]` **A show's or a book's playback settings changed with the
  server out of reach are kept for the playing session only.** A speed or
  voice-boost choice that cannot be stored is kept in memory, heard at
  once, and written over a fresh read of the stored settings when the
  server answers; if the item changes, the account signs out or the app
  closes first, the choice is gone and the next episode or start plays
  the stored settings. The outbox (which already carries play states,
  ratings, bookmarks and preference patches across restarts) would carry
  it with a settings-patch kind replayed as a fresh read and a write of
  the changed fields.

- `[in-repo]` **A persistent server error on an outbox entry makes the
  sync socket flap.** Reconcile drops the channel on any failure but a
  401, and the backoff resets only on a walk that gets through, so an
  entry the server keeps answering with a 5xx reconnects the engine on
  waits that double from a second to a minute, for as long as it keeps
  failing, and each reconnect reads as the server coming back: the
  screens leave their offline state and the player takes it as a
  return, once an attempt. Whether such an entry
  should drop the socket at all, or be parked and retried on its own
  clock, is the open question.

- `[in-repo]` **Lists are read again for changes their first read already
  saw.** A cold start after the catalog moved reads Home's lists twice: they
  are read as they are built, then the server's answer to the position the
  client last acted on says something changed since, which those reads
  already show, and nothing tells the client which, so the pass it
  prompts reads each open list again. A reconnect after changes made
  while away reads them three times within seconds: Home's online lists
  are built, the answer's pass reads them, and the reconnect walk's own
  report of the same changes lands inside the pacing window and reads
  them once more. (A reconnect with nothing changed reads each list
  once.) Telling them apart needs a position stamped on each read, or the
  server answering a subscribe that presents no cursor with where it
  stands, and the walk's report folded into the answer's pass.

- `[in-repo]` **A mirror can name the wrong account for its catalog
  position.** The mirror records which account its server cursor was
  pulled for, and a process that starts on a mirror another account
  walked last presents no catalog position. That record is written by the
  server half of a walk, so a walk whose catalog half landed and whose
  server half failed leaves it naming the account before; a later start
  as that account presents the other's position, the server cannot serve
  it, and the client reads its listings once more. The catalog cursor
  carrying its own account would close it, which is a mirror schema
  change.

- `[in-repo]` **On the web a reconnect reads the lists built on the
  listener's own plays once more, whatever changed.** The web keeps no
  user cursor (it has no mirror), so nothing tells it whether plays were
  made elsewhere while it was away, and its catch-up reads in-progress,
  never played, rediscover and most played again at every reconnect. A
  server answer to a presented user cursor, as `unchanged` answers the
  catalog's, would let it skip them.

- `[in-repo]` **The play-state mirror belongs to the server, not the
  account.** Signing out keeps `mirror_play_states`; only forgetting the
  server wipes it. The next account to sign in on the device reads the
  last one's play states offline, and its re-mint refreshes only
  downloaded items. Queued writes are keyed to their account and wait for
  it (one queued while signed out goes with whoever flushes next).
  The rest is a decision: drop the mirror at sign-out, or key its rows to
  the account the way the queue is.

- `[in-repo]` **The enrichment source set has never been reviewed as a
  set.** Operators order and switch the providers now, the catalog's
  built-ins among them, but the confidence numbers (Deezer 0.7, and
  friends) were picked one at a time and never compared, nothing says
  which provider a self-hoster with no keys ends up on, and iTunes sits
  awkwardly: its terms restrict artwork use to promoting store content,
  and a radio cover chain that asked it too would share its per-IP
  budget.
  Radio's cover chain (`CoverChain` in
  `server/internal/providers/coverart.go`) deliberately does not follow
  the operator's order: it is built once at boot, Deezer first for speed
  and the archive behind it for coverage and licensing.

- `[in-repo]` **Android UnifiedPush distributor integration.** The server, API,
  and settings surface shipped; the client still needs the
  distributor plugin wrapped behind a WaxDeck-owned interface. An
  emulator with a distributor app installed (ntfy's, say) is enough to
  verify it against; no device is needed.
- `[in-repo]` **The Android Auto tree draws no covers.** Its entries
  carry an id, a title and a subtitle. The offline mirror now hands each
  summary the cover pinned for it, so the tree has a picture to offer
  for every downloaded item, but a head unit takes art only as a
  `content://` URI the app serves, never a file path or a URL that
  needs the session's token. Building it is an art field on the browse
  entry, the handler's mapping of it, and a content provider over the
  pinned files; a media browser on the emulator can show the provider
  answering.
- `[in-repo]` **An artist screen has no biography.** "Appears on" landed
  on the `credit-artist` browse dimension. The biography still needs an
  enrichment field nothing writes yet: artist art filled the pictures
  half of that gap, but no provider supplies prose and no catalog field
  holds it, so this stays sequenced behind that rather than behind a
  query.
- `[in-repo]` **A download in the background goes on by Android's
  leave.** One begun with the app in front keeps going for six hours of
  background time, and one that waits for its server or for wifi wakes
  the app (`Wake.kt`). Two cases still stand until the app is opened or
  the phone charges. An app swiped away while nothing plays, or dropped
  by a phone short of memory, has no Flutter engine left to wake. And
  what begins in the background, every later file of a book among it,
  runs as a plain job, as everything does where notices are refused.
  Android gives those some ten minutes in every few hours on battery:
  stopped there, or for a network lost, a file starts over, and stopped
  twice it waits for a charger. Real use: a long download under a speed
  limit, the phone in a pocket. The first wants the download manager and
  the mirror started from the worker without a screen, with the app's
  own engine kept from running a second manager beside it. The second
  wants transfers scheduled as user-initiated jobs, which the plugin
  offers from Android 14 on (priority 0) for what begins with the app in
  front.
- `[third-party]` **Android stopping a transfer costs the file what it
  had.** background_downloader 9.6.3 deletes the partial file of a
  worker that Android stops, as it does for one the listener cancels.
  Android stops one for a lost network too, and does so before the
  connection itself has broken, which would have kept the file, about as
  often as not (six times of twelve on Android 16). WaxDeck keeps the
  item and its finished files and starts that one file over. A Cancel in
  the notice can read as such a stop too, where the app had gone before:
  the download is back as the app opens, rather than lost to a stop
  nobody asked for. Android's own list of works tells the two apart, as
  it queues again what it stopped, but reading it wants androidx.work in
  the app. Real use: a long file under a speed limit on a phone that
  leaves the house. It wants the plugin to report a stop as a failure,
  with where the file had got to. Without that, the engine could hold
  the partial file open while its transfer runs, since what is open
  outlives its deletion, and copy it back.
- `[in-repo]` **The downloads manager reports what WaxDeck holds and not
  what the device has left.** The storage header adds up used bytes by
  medium, which is the half a listener can act on; the layout also asks
  for device free space beside it, and that half is cut rather than faked.
  Nothing in Dart's own libraries answers how much room a volume has left:
  `dart:io` has no `statvfs`, there is no `df` on Windows, and shelling
  out on Android is at the mercy of SELinux policy, so the subprocess
  route is broken exactly where downloads live. What it
  wants is a plugin behind a WaxDeck-owned port per the wrapping rule,
  which is a pinned dependency and a decision of its own for one number.
  Worth taking with the next plugin that lands for another reason.

- `[in-repo]` **How far ahead the artwork precacher warms is a guess.**
  The music listing and the music indexes call it when a scroll stops,
  naming the two viewports past the one on screen, and it starts once the
  scroll has rested for 200 ms (`ArtworkPrecacher.settle`), measured
  2026-12-21, since a mouse wheel ends a scroll at every notch. Two
  viewports is the number still left for the web perf gate
  (`perf-web.spec.ts`) to settle: `_viewportsAhead` in
  `artwork_precache.dart`.

  Settling it should weigh one thing first, about web. A warm is only
  plainly cheap where there is a cache of our own to fill: on web the
  cache is the browser's, the only way to fill it is a real request
  through dio into the Dart heap, and that request shares a connection
  pool and a main isolate with the media element.
- `[decision]` **The web build skips tracks the browser cannot decode.**
  Monkey's Audio, WavPack, WMA, Musepack and (outside Safari) AIFF stream
  as the file is, and a browser refuses them (media error 4), so the queue
  skips each one as a failed start. Play-info's `maxBitrateKbps` is not
  enough: it re-encodes only a lossless source (APE, WavPack, WMA
  Lossless, AIFF) or a lossy one above the cap or of unknown bitrate,
  so a 128 kbps WMA or a Musepack file would still stream as-is.
  The fix is for the client to say which formats it can decode (from
  `canPlayType`) and the server to encode the rest, counted against the
  caller's transcode limits. Held by the owner's call of 2026-09-27,
  which named it a deferred feature rather than part of the slice that
  found it; it is built when the owner schedules it.
- `[third-party]` **Every selectable area on desktop web mounts a
  context-menu view.** Flutter's `SelectableRegion` puts a platform view
  over its text for the browser's own menu whenever that menu is on. With
  the semantics tree off, as every visitor has it until a screen reader
  turns it on, that view does take a right-click; the app holds the
  browser's menu off there and `WaxProse` shows its own. Each area is one
  more DOM element, layer and focus node (kept out of Tab order), and costs
  every frame. Measured 2026-12-21 in headless Chromium at 1280x720 with
  4x CPU throttling, scrolling, against a build that turns the browser
  menu off at startup so no view mounts: the main thread was busy 73%
  of the time against 59% on the track editor (8 views) and 39% against
  33% on Playback settings (4); at 6x the editor drew 56 fps against 60.
  So one-line text is plain (help under a setting, an option or a field,
  a group's note, an artwork caption, the editor's origin line), and only
  prose keeps selection: dialog bodies, descriptions, states. On Android
  each area likewise asks the platform for its text actions once as it
  mounts. Wanted from Flutter:
  a way to build an area without either, or a view mounted only when a
  right-click asks for one.
- `[third-party]` **The web engine drops a node's e2e handle when the
  node changes role.** Flutter's web semantics builds a new element
  when a node's role changes - a control gaining or losing its adjust
  or tap actions - and re-applies only the fields that changed in that
  update, so the new element has no `flt-semantics-identifier` and a
  screen reader loses its place. The deck seek bar did it on every
  track load; `WaxSeekBar` now keeps its steps while it has no length,
  disabled and inert, so it never changes role. A review queue row in
  select mode says whether it is ticked as its value, not as checked,
  so it stays a button rather than turning into a checkbox. Any other
  identified control whose actions come and go loses its handle the
  same way.
  Wanted from Flutter: re-apply every field when a role is swapped.
- `[third-party]` **A node whose only change is its identifier keeps
  its old one.** Flutter decides a semantics node needs resending by
  comparing every annotation but the identifier, so a node handed a new
  identifier and nothing else is never resent, and the platform keeps
  the old `flt-semantics-identifier`. A list matched by position does it
  whenever it shifts under an open screen: a label-less row, or a button
  that reads the same on every row ("Revoke link"), keeps the previous
  item's handle, and e2e finds the wrong row or none. Rows in lists that
  change while open are keyed by what they show (`WaxTable` and
  `ShelfRow` key their own), lazy lists find them with `indexByKey`
  (`app/packages/waxdeck_ui/lib/src/components/keyed_rows.dart`), and
  `app/app/test/flutter_test_config.dart` fails any widget test that
  leaves such a change. Wanted from Flutter: compare the identifier with
  the rest.

- `[in-repo]` **The audiobook journey once failed to open a book from the
  hub.** One run of `audiobooks.spec.ts` ("a multi-part book resumes at the
  right chapter across devices") in 37 whole runs: a click on the book
  card's caption completed as the pointer entered the card, and no book
  read or navigation followed before the step's time ran out; the hub was
  re-reading its lists every few seconds under the other workers' catalog
  changes. The rerun passed. The card keeps one tap target across hover,
  so the hover itself is not it. Whether a press on the web can be lost as
  the pointer enters a card, or the driver's budget runs short when a
  first attempt spends most of it bringing the card into reach, is open.

## Connect and casting

- `[hardware]` **Stop on a DLNA renderer's own remote in the middle of a
  queue starts the next item.** The driver polls, and a stop there reads
  as the item's end, so it moves on. The place in the item that was
  stopped is kept. Telling the two apart means comparing the last position
  with the item's length, but some renderers report neither, some move
  their clock only every few seconds, and a stream that broke reads the
  same. Judged wrong once, an album stops after one track, so it needs
  trying on several real renderers.

## Curation and metadata

- `[in-repo]` **The MusicBrainz and Cover Art Archive base overrides
  stop short of enrichment.** `WAXDECK_MUSICBRAINZ_BASE` and
  `WAXDECK_COVERART_BASE` reach matching, radio artwork, review
  candidates' covers and the cover a review approval fetches (the
  Cover Art Archive one those three only), while the catalog's
  enrichment pass always asks the public services:
  `library.go` never hands WaxBin `MusicBrainzBaseURL` or
  `CoverArtBaseURL`. The wiring is a few lines, but the pass's
  private-address guard refuses a mirror on a private address unless
  `WAXDECK_ALLOW_PRIVATE_FEED_HOSTS` is on, so it wants a decision on
  whether a configured mirror is exempt.

- `[in-repo]` **A folded-away item that was playing stops rather than
  carrying on in its book.** When a kind change folds the item playing
  into a book, the app stops it, drops the folded items from its queue,
  that one included, and opens the book, whose resume starts the book
  from its own position. Carrying on at the same moment would need the part's
  offset in the book, which the job result does not carry.

- `[in-repo]` **A kind change leaves a folded-away item's references
  behind.** A converted item keeps its pid, and either prefix reaches
  it, so every reference to it still resolves; `RemapItems` also
  revokes the folded-away (absorbed) items' shares and moves their
  listens, play-state stamps and playlist-source entries. A converted
  item's tool tasks (and the result lists that name it), audit entries
  and Subsonic bookmarks take its current prefix too. A folded item's
  stay on its pid by design: a queued task must not run on another item
  than asked, a record of what was done to an item keeps naming it, and
  a place inside it means nothing on the item that took it in. Not
  moved: a folded item's `book_settings`, `book_bookmarks` and
  `embeddings` rows (rare: a folded item is almost always a track), and
  a folded item's pid in a Connect session's queue
  (`playback_sessions.state` JSON and the live sessions in
  `connect.Service`, which would need a rewrite hook) or in a review
  entry's payload, which then name an item that is gone, as a deleted
  one would. Nor does the fold outlive the remap: a write that names a
  folded pid after it - a listen or position a phone queued offline, a
  star - is answered not-found and dropped, where a kept fold map could
  carry a listen or a star to the item that took it in (a position
  inside a folded chapter means nothing on the book).

- `[in-repo]` **A recording search keeps a title's guest credit.** A
  download titled "Song (feat. Guest)" is searched for under that whole
  title, which finds nothing where MusicBrainz titles the recording
  "Song" and carries the guest in its artist credit, its usual style.
  Dropping the clause from the search would reach those plain titles,
  and with them the solo cut of a song that also has a featured one:
  the title comparison sets a guest clause aside, so the two read
  alike. It needs that comparison to keep the guest comparable and
  accept-best to require the guest in the accepted recording's credit;
  built when the owner says.

- `[in-repo]` **Books' Authors and Narrators index rows offer no pin.**
  Search's author hits carry the pin sheet artist hits do, and a pinned
  author opens their page under Books; the rows of the Books Authors and
  Narrators indexes, like Books' other indexes, have no such sheet, so
  an author is pinned from search only and a narrator not at all.

- `[in-repo]` **An entry that offers no suggested name cannot be filed
  under a typed one.** A review entry's suggested-name row is drawn only
  where the server parsed a name out of a download's source title. An
  untagged upload searched by hand offers no row that files its tracks
  under what was typed: the search finds candidates, and without one
  approved the files keep their own tags until someone edits them. The
  owner left it out of the review overhaul as its natural next step, to
  be built when the owner says.

- `[upstream]` **An approved download is filed under the name it came
  with.** WaxBin lays an import out by the file's own tags, so a song
  from the channel "Queen Official", approved to Queen's release, lands
  in the channel's folder, and where the library has that release
  already it starts a second album there. Waits on "An import is placed
  by the file's own tags alone" in upstream-requests.md. With it, one
  pure function builds both the names an approval writes and the names
  it places the file by, so that the two cannot disagree, and the
  suggested name and the "Title - Single" album go the same way. For a
  release the library holds, both take the title, album artist and year
  of the album there, not the match's, and the song joins it as the
  approval writes them. Where that album is kept in a folder the layout
  would not give it, the song starts one beside it, which is then merged
  into it. "An edit cannot put a track on an album in another folder"
  would make that one call. Meanwhile an administrator moves the file,
  with Move into place under Health's path rule or from the Organize
  screen.

- `[decision]` **Undoing an approval leaves the song in the library.**
  Undo puts the song's tags and cover back and marks its entry reverted,
  which is final: the song stays, and the entry does not return to the
  queue. The owner's decision of 2026-12-26 is that it leaves the
  library and waits in the queue again, once WaxBin can take an import
  back ("An import cannot be taken back" in upstream-requests.md). It
  has turned out since that the WaxBin in use can do it in two steps, a
  copy back to staging and a permanent delete: importing the copy brings
  the same song back with its star, plays and playlist places (tried
  2026-12-26). Nothing holds the file between the two, so a change
  another program makes to it in that moment is lost. Lifts when the
  owner says to build it that way, or when WaxBin has the one call. Undo
  then restores the song, takes its file back to staging, marks the
  upload staged again and returns the entry to the queue with its
  candidates. The reverted status goes, and a download kept as delivered
  can be undone too.

- `[upstream]` **A track's start and end cannot be set.** The talking a
  music video opens with, or the credits it ends on, stay in the song.
  The file itself is never to be changed for this (the owner's decision
  of 2026-12-26), so it waits on "A track cannot be given a start and an
  end inside its own file" in upstream-requests.md. With it:
  `PUT /items/{pid}/trim` with a start and an end in milliseconds, taken
  by every player, stream, download, share and cast that knows a cue
  track's window, without the refusals a shared rip needs, and a section
  in the metadata editor with the waveform, typed times, "Use the
  playing position" and a preview of both ends.

- `[in-repo]` **A fix on Health leaves the bell's rows about files that
  owed their tags.** A save whose files kept their old tags is a row on
  the bell until it is put right. Another save that writes the files
  takes it away. Health's fix for "File tags out of sync with the
  catalog" does not: it works through the last sweep's list, so its end
  does not say whether a file that fell behind after that sweep was
  written, and the row stays until it is read. Real use: titles saved
  while a share was away, written later from Health. Wanted: a fix that
  answers which items' files it wrote, so the app takes off the rows
  about those alone.

- `[third-party]` **Swiping a form's sheet down drops unsaved typing
  without asking** (2026-12-28). On a phone the workbench's album and
  bulk forms are sheets. Back, and a tap beside the sheet, ask before
  typing is lost. A swipe down does not: `material_ui` 1.11.1, the pinned
  version, pops the sheet outright at the end of the drag. 1.14.0 asks
  the route first, so the question comes once the pin moves, which it
  does with `go_router` and the whole design system. Until then the
  swipe closes the form as it always has.

- `[roadmap]` **A song that joins an album already approved is not given
  the album's tags** (2026-12-28). A song approved to the release its
  album holds takes its own names, numbers and ISRC, but neither the
  release ids nor the barcode, label, catalog number and country go into
  its file: the album holds them, and nothing is written again. The ids
  were left out so from the start. Real use: an album downloaded song by
  song from one channel. Its page is complete, while another player, or
  a catalog rebuilt from the files, finds the release in the first file
  alone. Writing them wants an undo that takes them out again. Both come
  with the work that has a song join the album the library holds.

- `[roadmap]` **A song typed back onto its old album brings a wrong
  release with it** (2026-12-28). Real use: one song of an album is
  approved to a wrong release, and somebody types its old album and
  artist back instead of pressing Revert. The whole album then holds the
  wrong release's MusicBrainz id, locked, and Revert leaves it, since
  other songs share the album. Clearing the id in the album's editor
  takes it off the album and its files. Comes with the work that has a song join the album the
  library holds, which decides what a joining song may bring.

## Localization

- `[in-repo]` **RTL is uncertified.** It rides the first Arabic or
  Hebrew locale. The design system is Directional-swept and the faces
  ship, but app code converted only what the sweep touched and nothing
  ratchets the rest - `EdgeInsets.only(left:/right:)` is still legal in
  an app screen - so an RTL locale wants a directional sweep of app
  code and a mirrored-layout pass before it ships.
- `[in-repo]` **Weblate is not onboarded.** ARB is what Weblate
  consumes, which is the GPL/F-Droid path to community locales. Two
  components, app and design system, sharing a vocabulary that only
  tests hold together (`durationHours` parity, the select-arm walk), so
  onboarding configures both or the tests catch the drift. The es
  corpus arrives bulk-marked needs-native-review through
  `@@x-machine-translated`. No service-side configuration exists in the
  repo yet.
- `[in-repo]` **Outbound notification prose leaves the app in
  English.** Titles and bodies are composed in Go ("Backup failed";
  "Backup completed" with its file name and size,
  `server/internal/service/backups.go`) and delivered through
  `EmitServerNotification` to ntfy, Discord, and webhooks - read
  outside the app, where no client table can follow. If it ever
  localizes it is server-side, and the reader is known: a delivery
  target belongs to an account, and accounts carry `Prefs.locale`, so
  the emitting path could word each delivery for its recipient -
  though one instance-wide notification locale is probably the honest
  size of the feature. Waits for someone to ask; recorded so the asker
  is not told it is a client gap.
- `[in-repo]` **A review decision's warnings read in English.** The
  server writes them as sentences with the file's name in them ("a.flac:
  the tags could not be written", "already in the library; added to the
  item that holds it"), and so are the refusals that name a file, so the
  Spanish app shows those lines as the server wrote them. Wording them
  in the app's language means the server sending each as a code with
  the names it carries, a few dozen sentences across the decision path,
  and the app keeping a line for each. Built when the owner says.

## Infrastructure

- `[third-party]` **Safari is handed the JavaScript build, not the wasm
  one.** Firefox and Chromium run the wasm build; WebKit holds twice the
  memory for it at the pixel ratio every Mac and iPhone has. Measured
  2026-11-27 on Playwright's WebKit 26.6, one page on home, the web
  process's resident size: 1.90 GB on the wasm build against 0.94 GB on
  the JavaScript one at a device pixel ratio of 2, and 747 MB against
  752 MB at 1. Firefox 155 at 2 showed 342 MB against 285 MB in its
  content process, 1.24 GB against 1.28 GB in all. iOS reloads a tab that
  outgrows its memory budget, and the wasm build's speed in Safari is
  unmeasured, so `index.html` leaves `webkit` out of `wasmAllowList` and
  `engines.spec.ts` holds Safari to the JavaScript build. Lifted by a
  WebKit whose footprint at a ratio of 2 drops, measured the same way, or
  by a measurement on a real iPhone that contradicts this one.
- `[third-party]` **WebKit loses about one first load in three hundred.**
  The app shell is served with `Cross-Origin-Opener-Policy: same-origin`,
  which has WebKit change web processes as the answer arrives, and
  sometimes the page then never commits: the answer is whole on the wire,
  no error is said, and the old document stays until the visitor loads it
  again. Measured 2026-12-28 on Playwright's WebKit against a page of a
  few bytes: 4 of 1,485 loads lost on 26.6 and 7 of 1,176 on 27.2 with the
  header, none of 6,985 and 1,960 without it. WebKitGTK does the same and
  Safari is untested (https://bugs.webkit.org/show_bug.cgi?id=327297,
  open). Meanwhile the e2e suite asks once more for a document WebKit has
  not committed in thirty seconds, and prints a line when it does
  (`e2e/tests/support/webkit-navigation.ts`); the app does nothing. Lifted
  by a Playwright whose WebKit has the fix, which takes that file out.
- `[third-party]` **In Firefox, every web frame is read back to the CPU
  before it is shown.** Firefox visitors run the wasm build, whose
  renderer draws on a worker into an OffscreenCanvas and hands each
  frame to the page with `transferToImageBitmap`. Firefox runs WebGL out
  of process and makes that bitmap with a synchronous pixel readback
  (`PWebGL::Msg_ReadPixels` in the Gecko profiler), so each frame waits
  for its drawing to finish and copies the whole canvas (3.7 MB at
  1280x720, four times that at a pixel ratio of 2). Measured 2026-12-21
  in Playwright's Firefox 155 on software GL: scrolling the tracks index
  fast, the worker spends 47% of the time blocked in it and 10% copying,
  and 32% on the first Home visit. Chromium on software GL spends 40% of
  its worker in the same call, so this box cannot say how much of it a
  GPU desktop keeps. The JavaScript build measured slower than the wasm
  one on every page in Firefox, so nothing in WaxDeck helps meanwhile.
  Wanted from Flutter: presenting frames in Firefox without the per-frame
  readback. Lifted by a release that does, or a measurement on a GPU
  desktop showing it costs nothing.
- `[in-repo]` **The web engine fetches Noto shards that 404 whenever
  text beats its deferred face.** `FontWarmupInterceptor` starts the CJK
  face (16 MB) or the emoji face (10 MB) when an API response names its
  script, but the screen lays that text out in the same frame, and the
  face installs 150 to 200 ms later on localhost (seconds over a LAN).
  Flutter 3.50's `FallbackFontService` finds the codepoints unresolved
  and asks `vendor/wax-font-fallback/` for Noto shards, which 404 by
  design. It tries up to five candidate fonts per Unicode component
  (Han in an English browser: SC, TC, HK, JP, KR) and switches itself
  off for the session after ten failures. Measured 2026-12-15 on one
  load of a list with Han, kana, Hangul and emoji names: 10 failed
  requests and 23 console warnings, in Chrome and Firefox alike. The
  text renders right once the owned face lands; until then it draws
  boxes. Release builds cannot turn the engine's fallback off
  (`ui_web.TestEnvironment.setUp` throws outside debug). The fix is a
  placeholder face of about 1 KB whose format-13 cmap maps every
  codepoint `WaxFonts` routes to a deferred face onto one glyph,
  generated from the same ranges, last in the owned chain, and loaded
  at startup on the web only (native draws those codepoints with system
  faces until the bundled one lands, and must not see it). The engine
  then finds nothing unresolved and never fetches. Checked 2026-12-15
  against the shipped CanvasKit: a paragraph naming such a face reports
  none of its CJK codepoints unresolved; skwasm, which the wasm build
  runs, is unchecked. Open when it is built: a blank glyph avoids the
  flash of boxes but needs typed text (the search field) warmed too, a
  box keeps today's look. It also wants an assertion in `fonts.spec.ts`
  that no shard is requested, and the `fontFallbackBaseUrl` comment in
  `web/index.html`, which describes the requests it ends, rewritten.
  Holding the response in the interceptor until the face lands was the
  other route: it reverses the rule that rendering never waits on a
  font, and a slow first load still races. Deferred by the owner on
  2026-12-15.
- `[decision]` **CI runs the engine at the go.mod pin, not the image
  users pull** (2026-11-06). `deploy/compose.yaml` names WaxFlow's own
  image, which does not exist yet, so the compose job builds the stock
  CLI at the pin under that name and `make up` does the same. A change
  in upstream's `latest` leaves CI green while users get an untested
  pair. Moving the job and `make up` onto the published image, pinned
  with `WAXFLOW_TAG`, waits on that image existing, and on the owner's
  standing call to make no upstream release asks.

- `[in-repo]` **A live catalog restore leaves server rows naming the old
  catalog's pids.** Podcast subscriptions and feed state keep shows the
  restored catalog may lack, so the feed refresh keeps asking the
  catalog for them; health rows wait for the next sweep. Reconciling
  them at the replacement (dropping what the new catalog lacks, after
  telling each subscriber) is the fix.

- `[in-repo]` **A show whose feed moved to another host cannot be moved
  by its followers.** A show's refreshes and its followers' takeovers
  move it only within its stored address's host, by design, so no
  account can move a show onto a feed it controls. A show whose host
  migrated to another, and whose old address later stops answering,
  stays on the dead address however its followers subscribe again. An
  administrator's "this feed moved" action over WaxBin's
  `ReplaceAddress` would move it.

- `[decision]` **A worker stuck in a hung stat holds up server
  shutdown.** A console create's look at a library folder (one per
  folder however often it is asked) runs on a supervised worker, and so
  does the library watcher's run, whose scans go one at a time. A stat
  on a hard mount whose server is gone never returns, so `group.Wait()`
  in `cmd/waxdeck` waits on it unbounded and the service manager's stop
  timeout ends the process. A hung folder holds at most one look, and a
  scan hung in a walk holds the watcher's run. A backup goes on without a
  disk that stands still for ten minutes and leaves the worker on it
  behind, as do the count of a library's files for the Backups screen
  (one per library) and the question how much room the backup folder has
  (one in all): each ends once the disk lets go. WaxBin's own looks and
  live units stat off the group and never hold shutdown. The ways out
  each change a contract: a probe-worker kind in `supervise` that `Wait`
  does not count, or a bounded wait in main, which would let `svc.Close`
  race workers that are slow rather than hung. Blocked on the owner's
  call on that trade-off.

- `[third-party]` **desktop_drop still applies the Kotlin Gradle plugin.**
  Flutter 3.50's Android build warns that the 0.8.4 pin applies it while
  the app builds on built-in Kotlin (`android.builtInKotlin=true`), and
  that a later Flutter will refuse to build with such a plugin. 0.9.2
  stops applying it, but 0.9 requires `cross_file` 0.4, which removed
  `XFile(path)`, `XFile.fromData` and `XFile.path`; every released
  `file_selector` package builds its files with those and pins
  `cross_file ^0.3`, so the two cannot resolve together and an override
  would not compile. Blocked on flutter/packages#13147 (`file_selector`
  on `cross_file` 0.4, itself a breaking release), open on 2026-11-27.
  When it ships, the picker port and `uploads/audio_drop_area.dart` move
  together: 0.9's `onDrop` hands typed items whose provider-backed data
  is readable only inside the callback.

- `[third-party]` **The Android build turns Kotlin's incremental compiler
  off on Windows, and should stop having to.** Kotlin 2.3.20 opened a
  cache file it already held open while closing it, and every module
  with Kotlin in it fails to compile: "Could not close incremental
  caches ... Storage for class-fq-name-to-source.tab is already
  registered". It reproduces from an empty build directory, so cleaning
  is no answer, and it is the platform rather than the project - the
  Linux runners that build the shipped APKs do the same from-scratch
  compile with incremental on and are green. `android/settings.gradle.kts`
  sets `kotlin.incremental=false` for Windows hosts only, and yields to
  an explicit `-Pkotlin.incremental`. Retire it at the next Kotlin bump
  that fixes the cache double-registration: delete the block, build an
  APK on Windows, and if it survives the flag is no longer needed. The
  Kotlin version it is pinned against sits just above it in the same
  file. The move to Flutter 3.50 took the pin to that template's 2.4.20
  without that Windows build, so whether 2.4.20 fixed it is still unknown.

- `[third-party]` **The web engine shows screen readers its hidden autofill
  form.** Since Flutter 3.50 (flutter/flutter#187108, which links
  text fields to a hidden `<form>` so a password manager can fill a
  whole login), that form sits in `<flt-text-editing-host>`, and nothing
  hides it from assistive technology or the Tab order: a screen reader
  meets an unnamed Submit input and copies of fields ahead of the real
  ones. `web/index.html` marks every input in the form `aria-hidden`
  and `tabindex=-1` except the one being typed in, as the form changes
  and as focus moves, never the form itself (with the semantics tree
  off, every visitor until a screen reader turns it on, each field's
  real input joins the form and stays there after focus leaves it), and
  autofill reads neither mark. A screen-reader user meets the form once
  the tree is on, and `a11y-audit.spec.ts` asserts the login page then
  shows none of it. Wanted from Flutter: the engine hiding the form
  itself. Retire the observer when a release does, by deleting it and
  seeing that spec stay green.
- `[third-party]` **`make test-app-chrome` cannot run on Windows.**
  flutter_tools' own test server answers every CanvasKit request with a
  404: `_localCanvasKitHandler` gates on
  `path.fromUri(request.url).startsWith('canvaskit/')`, and `fromUri`
  hands back backslashes on Windows. The web engine never boots and the
  suite never connects - a bare `flutter create` project fails the same
  way, so there is nothing in this repo to fix and no workaround short
  of patching the SDK. CI runs the browser suites on Linux, which is
  where they ratchet; the Makefile target carries the same note. Worth
  filing upstream (`path.posix.fromUri` is the one-line fix) if it is
  still there on the next Flutter bump. `--platform chrome` is itself
  deprecated: 3.44 hides the option and marks it as for testing the
  framework, removable at any time. It is still the only backend that
  runs an `@TestOn('browser')` suite, and `-d chrome` is not the
  replacement - `flutter test -d` applies to `package:integration_test`
  alone, which rejects web devices outright. If the flag does go, these
  suites move to `flutter drive` plus chromedriver, or into the
  Playwright suite under `e2e/`.
- `[in-repo]` **The perf timings are reported, not gated.** `perf-ui.spec.ts`
  records scroll pacing on the tracks index and the track editor, and the
  time of a push, a pop and a sidebar switch, as test annotations in CI's
  Playwright report: Chromium in `wave` at full speed and at four times
  slower, Firefox in the engines job. They are not assertions because a
  timing is measured beside whatever else the runner is doing. Wanted:
  a budget for each, set from the spread a run of green CI builds shows.
  Unblocked by enough CI runs to see that spread.

## Discovery and stats

- `[in-repo]` **The web build has no downloads of its own to announce.**
  The bell now reports what this device finished transferring
  (`NotificationKind.download`), which the web build can never produce:
  it has no local download manager at all, so there is no transfer of
  its own whose completion it could announce. Not a platform-notification
  limitation and not a missing API - what is missing is the download
  manager. Recorded here so the next
  reader does not go looking for a notification API to fix it with.
  Server-side enclosure fetches are a different event and do reach every
  platform, through the `episode-downloaded` marker on the user stream.
- `[in-repo]` **Time and mood mixes.** Daylist-style rotating mixes
  with scheduled auto-names are a scheduler and a naming table over
  the instant-mix engine that shipped; nothing else blocks them.
- `[in-repo]` **Clip cards for episode shares are not built.** The
  year-in-review cards render, export, and now draw their top artists'
  covers. A clip card is the same shape of
  work for a different subject - a quotable span of an episode, cut to
  the same two canvases - and none of it exists: no span picker, no
  card, no export entry. The artwork half is solved and reusable
  (pre-fetch and decode before the one frame is captured, monogram
  where a cover is missing), which is what makes this a card to draw
  rather than a pipeline to design.
