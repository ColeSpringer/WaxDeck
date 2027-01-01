# Configuration reference

Every knob the server and the compose stack read. You do not need this
page to run WaxDeck: `make up` (or the compose snippet in the README)
starts a working stack from `deploy/.env`, and that file's few lines
are the whole day-one surface. Come here when you want to change
something beyond them.

## How configuration reaches the server

Under compose, `.env` is handed to the waxdeck container verbatim
(`env_file`), so any `WAXDECK_*` variable you set there reaches the
server as-is - adding a line to `.env` is all it takes, with no compose
editing. The exceptions are the topology variables compose sets itself
to wire the containers together (`WAXDECK_DATA_DIR`,
`WAXDECK_LIBRARY_ROOTS`, `WAXDECK_AUDIOBOOK_ROOTS`, `WAXDECK_FLOW_CONFIG`,
`WAXDECK_FLOW_API_KEY`, `WAXDECK_SEAL_API_KEY`, `WAXDECK_PODCAST_DIR`,
`WAXDECK_PODCAST_ROOT_NAME`, `WAXDECK_BACKUP_DIR`);
those win over `.env`, because changing them would detach the server
from its own volumes and sidecars. `WAXDECK_FLOW_URL` and
`WAXDECK_SEAL_URL` stay `.env` lines on purpose: each is half of the
switch that runs its sidecar (see [What runs beside the
server](#what-runs-beside-the-server)).

Running the bare binary instead, nearly every variable below is also a
command-line flag (`WAXDECK_COOKIE_SECURE` is `-cookie-secure`, and so
on; `WAXDECK_SECRET_KEY` is environment-only). `waxdeck -h` prints the
same descriptions, and a flag beats the environment.

A switch takes `true` or `false` (`1`, `0` and capitalized spellings
work too), and a number takes whole digits. Any other value, such as
`yes` or `30m`, stops the server at startup with a line naming the
variable, rather than letting it run on the default, unless the flag
is given too. The analyzer below reads its numbers the same way.

Defaults shown are the server's own. The compose stack overrides a few
of them where the topology demands it.

## Compose-only variables

Read by compose itself, not the server. Paths resolve beside
`compose.yaml` (`deploy/` in a clone).

- `WAXDECK_MUSIC` (default `./music`) and `WAXDECK_AUDIOBOOKS` (default
  `./audiobooks`): host paths of your music and your audiobooks. Both
  are mounted read-write into the server, which manages imports and
  sidecar files there, and read-only into the engine; they are the
  roots `music` and `books`, the second an audiobook root, so a folder
  of plain MP3 parts needs no tagging. An empty folder is fine. `make up`
  creates a missing one as the user that runs it; with plain `docker
  compose`, create it first, or Docker may make it root-owned and
  unwritable to the server.
- `WAXDECK_BACKUPS` (default a Docker volume of its own): host path of
  the folder backups go into, mounted as the stack's
  `WAXDECK_BACKUP_DIR`. Put it on another disk than the rest, with room
  for the libraries whose files you back up. `make up` creates a missing
  one, and plain `docker compose` needs it created first, as above.
- `WAXDECK_UID` / `WAXDECK_GID`: the user the server and the engine run
  as, so they can write into the folders above. The example sets
  `1000`, the usual first user; `make up` sets them to the user that
  runs it. The images' own user is 10001.
- `WAXDECK_INTERNAL_KEY`: the one secret the server shares with its
  sidecars. Compose hands it to the engine as its key list, to the
  server as the key it presents, and to WaxSeal as its single tenant
  key, so the key required and the key sent cannot drift apart. Any
  long random string; `make up` generates one, and the stack refuses
  to start without it.
- `WAXDECK_SEAL_KEY`: a key of WaxSeal's own, used in place of the shared
  one for that sidecar, so the WaxSeal container never holds the key
  that opens the engine.
- `WAXDECK_ENGINE` and `WAXDECK_SEAL` (default `1`): how many of the
  engine and of WaxSeal run, `1` or `0`. See [What runs beside the
  server](#what-runs-beside-the-server).
- `WAXDECK_SEAL_TZ`: the timezone WaxSeal's browser runs in, a tz
  database name such as `Europe/Berlin` (older names such as
  `US/Eastern` or `CET` work too). YouTube compares it with where
  the server's address appears to be and can refuse a browser whose
  zone is far from it, so it is your own zone, or the exit's when a VPN
  routes the machine. The stack refuses to start without it, even with
  WaxSeal off. `make up` writes this machine's into `deploy/.env` when
  the file names none (on Windows through PowerShell 7, and without it
  asks you to set the line). Servers often keep UTC wherever they are,
  so when it writes UTC it says to check it. WaxSeal's log names the
  zone its browser runs in on each session's `waxseal: identity` line,
  and warns when the name is misspelled, which runs the browser in
  UTC, or is no tz database name (`BST` runs it in Asia/Dhaka).
- `WAXDECK_TAG` and `WAXFLOW_TAG` (default `latest`): image tags of the
  server and of the engine, for pinning a release
  (`WAXDECK_TAG=v1.0.0`).

## Address, data, and identity

- `WAXDECK_ADDR` (default `:4420`): listen address. Under compose the
  server shares the host's network, so the default binds the host's
  port 4420 directly.
- `WAXDECK_DATA_DIR` (default `./data`): data directory (waxbin.db +
  waxdeck.db, the secret keyfile, and by default the podcast
  downloads). It also holds the review queue's pictures:
  `candidate-covers` keeps the covers fetched for review candidates and
  the pictures of entries' staged files, and `review-covers` the covers
  an approval replaced, which its revert puts back.
- `WAXDECK_BACKUP_DIR` (default the data directory's `backups` folder):
  where [backups](admin-and-ops.md#backups-and-restore) are kept.
  Another disk is the place for them, one with room for the libraries
  whose files they take. Give each server a folder of its own. Other
  tools may keep files there too: the server touches only names that
  start with `waxdeck-backup` or `.waxdeck-`. Move the archives along
  when you change it, and they are listed again.
- `WAXDECK_SECRET_KEY`: hex-encoded server secret (at least 16 bytes).
  Unset, the server generates a keyfile in the data dir on first run,
  which is right for almost everyone; set it only to inject the secret
  from outside (a secrets manager), or to bring over the one of a server
  you restore from, the text of its `secret.key`. Backups should exclude
  this key: an archive holding both the databases and the key is
  plaintext-equivalent for every credential it protects.
- `WAXDECK_WEB_DIR`: serve the web UI from this directory instead of
  the embedded build (dev flag; `--web-dir app/app/build/web`). A
  directory without an `index.html` refuses to start; the startup log
  says which web UI the server serves (`source=dir`, `embedded` or
  `placeholder`).
- `WAXDECK_PUBLIC_BASE`: the externally reachable base URL as browsers
  see it, e.g. `https://wax.example.com`. Required for single sign-on
  (the OIDC callback derives from it), and what notification deliveries
  build their links from: without it a delivery says what happened but
  not where, rather than pointing at a host the reader cannot resolve.
  Invite links start with it too, or with the address the administrator
  has open. Harmless to leave empty otherwise.
- `WAXDECK_COOKIE_SECURE` (default `false`): set `true` whenever the
  deployed origin is HTTPS so session cookies never ride cleartext.
  See [Reverse proxy](reverse-proxy.md).
- `WAXDECK_SESSION_CAP` (default `250`): how many signed-in sessions one
  account may hold at once. Signing in past it ends that account's least
  recently used session, and anything it had open with it. There is no
  "no cap": a value below 1 stops the server at startup.
- `WAXDECK_TRUSTED_PROXIES`: comma-separated CIDRs or addresses of the
  reverse proxies in front of this server. Without it the login
  limiter counts the proxy rather than the caller, so five failed
  logins from one person lock the household out. The forwarded header
  is believed only for requests that actually arrive from one of
  these, so nobody can spoof it; empty keeps the socket address, and
  an unparseable value refuses to start.
- `WAXDECK_CORS_ORIGINS`: comma-separated origins allowed to call this
  server from a browser page served somewhere else - a self-hosted
  Feishin or Airsonic web app on its own origin, talking to the
  `/rest` surface. Empty (the default) serves same-origin only, which
  is what the bundled web app needs, but for the streams a Chromecast
  reads from an origin of its own. Write each origin exactly as the
  browser sends it: scheme, host, and port, no path. The match is
  exact; a trailing slash is tolerated and nothing else is.
  Credentials are never allowed - Subsonic authenticates per request,
  so a browser client needs no cookie, and this way a named origin
  cannot act as somebody's signed-in session.
- `WAXDECK_METRICS_TOKEN`: bearer token protecting `GET /metrics`
  (Prometheus). Unset leaves the endpoint off.
- `WAXDECK_LOG_LEVEL`: `debug`, `info`, `warn`, or `error`; default
  `info`. Any other value refuses to start. `debug` adds one line for
  every answer an outside lookup service gives (host, path without its
  query string, status, milliseconds), which is how to see why
  identification or a cover keeps failing. The lookups the catalog's
  enrichment pass makes itself (MusicBrainz and the key-free built-ins)
  add none. A 429 or 503 line also carries the Retry-After the service
  sent, the wait applied before the service is asked again, any
  X-RateLimit headers and the first 200 bytes of the body.

## Library

- `WAXDECK_LIBRARY_ROOTS`: library roots as `name=path` pairs, comma
  separated. Root names must match the WaxFlow roots serving the same
  directories; under compose this is pinned to
  `music=/music,books=/audiobooks`. A name holding `/` or `:` is never
  given to the streaming engine: that library browses, downloads and
  plays its originals directly. A root
  overlapping a library added in the console is left out, with a
  warning in the log. A root set here is registered as Mixed - each
  file classified by its own tags - unless `WAXDECK_AUDIOBOOK_ROOTS`
  names it; one whose type was later changed in the console keeps that
  change. A root listed here cannot be removed from the console. One
  taken out of the list stays in the catalog under its name, no longer
  marked as configured on the Libraries screen, until it is removed
  there (see [Removing a library](admin-and-ops.md#removing-a-library)).
- `WAXDECK_AUDIOBOOK_ROOTS`: root names (comma separated) that hold
  audiobooks. Every audio file in such a root is cataloged as a book, so
  a folder of plain MP3 parts needs no tagging. The setting wins at every
  start, so a named root is put back to Books whatever set it otherwise
  (the `waxbin` CLI, or the console before the root was named); the
  console does not offer to change it. Under compose this is pinned to
  `books`, the folder `WAXDECK_AUDIOBOOKS` names.
- `WAXDECK_MANAGED_ROOTS`: root names (comma separated) the catalog
  may place files into - uploads import there and the organizer may
  move files there; unlisted roots stay strictly in place. The compose
  folders are WaxDeck-managed by design, so the example seeds
  `music,books`; set it empty to keep them strictly scan-only, or name
  only `books` if your music is managed by beets or Picard.
- `WAXDECK_SCAN_ON_START` (default `true`): launch a library scan at
  startup. A scan is incremental - files whose size and mtime are
  unchanged are skipped. The rescan action (the admin libraries
  screen, or `POST /library/rescan` with `{"force": true}`) can
  instead re-read every file: the repair pass for rows written before
  a tag-parser fix (ALAC files scanned before waxlabel 1.4.2 store a
  wrong bit depth, and only a forced rescan heals them), or after a
  library is moved off Books when another job kept that move's own scan
  from starting, so its files are classified by their tags again. It
  also files each file under the names its tags state, which a plain
  scan of unchanged files does not redo (after an unfold that could not
  read some files, say). Curated edits survive it.
  With the library watcher on, each library is also scanned once its
  watch is armed after the start. A library the startup scan reached is
  not scanned a second time, so a start scans each library once. A
  console-managed install names no roots in `WAXDECK_LIBRARY_ROOTS` and
  has no startup scan, so its libraries get that one scan instead.
  Turned off with the watcher on, a start scans nothing but a library
  the last scan found standing empty or unreadable, or one first added
  at this start (a new folder in `WAXDECK_LIBRARY_ROOTS`, or every
  library after a catalog reset), each of which it scans once.
  It still looks at each library's folder as it arms the watch, so one
  that is missing or not answering is listed unreachable and one that is
  back is listed reachable. A library whose folder is out of reach at
  the start is scanned once the watcher finds it back, and one added
  later once it is watched, whether or not the start scan is on. With
  the start scan off, a library whose folder stands empty at a restart
  lists by what the last scan job (the start scan, a rescan from the
  libraries screen, a scheduled scan) found, so one that went empty
  while the server was down, or that only the watcher found empty,
  lists reachable until a scan finds it empty.
- `WAXDECK_LIBRARY_WATCH` (default `true`): watch the library roots
  and catalog files placed there by hand without waiting for a rescan.
  Network mounts (NFS, SMB, 9p) rarely deliver change events; the
  watcher's own timed rescan below covers them, so it can stay on there.
- `WAXDECK_LIBRARY_RESCAN_MINUTES` (default `30`): while the watcher
  runs, rescan each library whole this many minutes after its last
  whole scan, whatever ran it (the start scan, the scan schedule, a
  rescan from the console, the watcher's own), catching what change
  events missed: a network mount, a spent inotify budget, an overflow.
  The rescan is the incremental kind, but on a network share it still
  reads every file's size and time. `0` turns it off, and the scan
  schedule then stands alone. A library whose folder is out of reach, or
  stands empty where the catalog knows files, is not rescanned until it
  is back, which the watcher looks for every half minute. When a rescan
  from the console or the scan schedule finds the folder empty first,
  the rescan still runs once. After the start scan finds it empty, the
  watcher's catch-up scans it once instead. The rescan steps aside for a
  change someone makes to a library's files (a delete, an organize, a
  kind change, an upload) and is tried again within half a minute of it.
  A manual or scheduled scan still holds the catalog until it ends. A
  library a scan found empty or unreadable lists so until a scan reaches
  its files again. Mounting its volume, any file change inside it, a
  rescan from the libraries screen, the timed rescan, or the scan
  schedule when it is on, all do that. With the timed rescan off, a
  folder made readable again waits for one of the others.
- `WAXDECK_UPLOAD_FORMATS`: file extensions uploads accept, comma
  separated. Replaces the default set (see
  [uploads](curation-and-metadata.md)) rather than extending it; empty
  keeps the default. DRM containers (aax, aaxc) are refused regardless.
  The effective set rides the `/health` payload, so clients filter
  their pickers and drop zones against what is configured here.
- `WAXDECK_RESET_CATALOG` (default `false`): when the catalog was
  built from a different schema baseline (which pre-1.0 is edited in
  place rather than migrated), move it aside and start on a fresh one
  instead of refusing to start. Discards play positions, ratings,
  stars, playlists, curation edits, podcast subscriptions and trash;
  accounts carry over, and media on disk is untouched and re-indexed
  by the startup scan. The accounts' own database, `waxdeck.db`, is
  refused the same way and has no such flag: see
  [upgrades](admin-and-ops.md#upgrades-that-reset-the-catalog).

## Streaming engine

WaxDeck works without an engine (originals stream directly); the engine
adds transcoding, gapless and crossfaded music in browsers and on cast
speakers, voice boost, and the file tools. Under compose the engine runs
by default and the three settings below are wired; `WAXDECK_ENGINE=0`
with an empty `WAXDECK_FLOW_URL` in `.env` runs without it.

- `WAXDECK_FLOW_URL`: WaxFlow sidecar base URL (empty serves originals
  directly: no transcoding, no voice boost, and no joined or faded tracks
  in browsers and on cast speakers). The
  server starts whether or not the engine answers: one that is down at
  start, or goes away later, is retried in the background while
  originals play directly, and `/health` reports `streaming.connected`.
  An engine that answers without what the server needs (one that does
  not serve progressive streams) is logged once as an error naming what
  it lacks and stays not connected; the server keeps asking it, so an
  upgraded sidecar is taken on without a restart.
- `WAXDECK_FLOW_API_KEY`: the key WaxDeck presents to the sidecar, one
  of the engine's `WAXFLOW_API_KEYS`; under compose both are
  `WAXDECK_INTERNAL_KEY`.
- `WAXDECK_FLOW_CONFIG`: the sidecar's JSON config file as WaxDeck
  sees it. One that does not exist when the server starts is written
  with the configured roots, which is how the compose stack seeds it:
  the server starts first, and the engine then reads
  `/waxflow/waxflow.json` from the volume the two share. WaxDeck owns
  the file and rewrites its roots when a library
  is created at runtime, then asks the sidecar to reload, so the new
  root streams without a restart. While the sidecar is not answering, a
  new or removed root still changes the file at once and the reload
  follows its answer; a folder the sidecar cannot open never keeps it
  from starting.

## Single sign-on

Optional OIDC; leave the issuer empty to disable. Local accounts
always keep working. Register the redirect URI
`<WAXDECK_PUBLIC_BASE>/api/v1/auth/oidc/callback` with your identity
provider.

- `WAXDECK_OIDC_ISSUER`: issuer URL (empty disables single sign-on).
- `WAXDECK_OIDC_ID` (default `sso`): provider id shown in start URLs.
- `WAXDECK_OIDC_NAME`: provider display name for login buttons.
- `WAXDECK_OIDC_CLIENT_ID` / `WAXDECK_OIDC_CLIENT_SECRET`: the client
  registration.
- `WAXDECK_OIDC_GROUPS_CLAIM`: ID-token claim holding groups (empty
  manages roles locally).
- `WAXDECK_OIDC_ADMIN_GROUP`: members of this group (via the claim
  above) get the admin role on every login.

Whoever the provider signs in gets an account the first time. To decide
about each one yourself, switch on "Approve new single sign-on accounts"
(see [requests to join](admin-and-ops.md#inviting-people-and-requests-to-join)).

## Podcasts

- `WAXDECK_PODCAST_DIR`: episode download directory - its own library,
  never inside a library root. Defaults to `<data-dir>/podcasts`; an
  explicit empty (`-podcast-dir=""`, or `WAXDECK_PODCAST_DIR` set and
  empty) disables podcasts: every subscribe is refused, in the apps, an
  OPML import and podcast apps alike, and the apps hide their podcast
  entry points.
- `WAXDECK_PODCAST_ROOT_NAME` (default `podcasts`): WaxFlow root name
  the podcast dir is mounted under.
- `WAXDECK_FEED_REFRESH_MINUTES` (default `30`): minutes between
  scheduled feed refreshes.
- `WAXDECK_PODCAST_RETENTION_DEFAULT` (default `0`): keep the newest N
  downloaded episode files per show, for subscribers who leave their
  own retention unset. 0 keeps everything; the effective policy per
  show is the most generous union across its subscribers.
- `WAXDECK_PODCAST_DIRECTORY_BASE`: podcast name-search API base URL
  (empty selects the public iTunes search endpoint).
- `WAXDECK_ALLOW_PRIVATE_FEED_HOSTS` (default `false`): set `true`
  when your feeds live on the LAN (a private podcast host on your own
  network); relaxes the private-address fetch guard.
- `WAXDECK_PODPING` (default `false`): watch the Hive blockchain for
  "this feed changed" notifications, so a subscribed show whose host
  publishes them refreshes within seconds instead of at the next
  scheduled refresh. Off by default: it is a standing outbound
  connection to a third-party public node, and the schedule above
  stays the floor either way.
- `WAXDECK_PODPING_NODE`: Hive API node the watcher reads (empty picks
  a public one).
- `WAXDECK_PODPING_WRITERS`: trusted Podping writer accounts, comma
  separated. Empty (the default) resolves the published podping.cloud
  writer set from the chain, which is how it is meant to be read; a
  list here pins it instead.

## Radio, scrobbling, and notifications

- `WAXDECK_RADIO_DIRECTORY_BASE`: radio-browser directory API base URL
  (empty selects the public instance).
- `WAXDECK_LASTFM_API_KEY` / `WAXDECK_LASTFM_SECRET`: Last.fm
  scrobbling needs server API credentials - each install registers its
  own API account at last.fm/api/account/create. Without them the
  Last.fm connect button in settings stays disabled. ListenBrainz
  needs nothing here (users paste their own token).
- `WAXDECK_ALLOW_PRIVATE_SCROBBLE_HOSTS` (default `false`): allow
  ListenBrainz-compatible API bases on private addresses (a LAN
  Maloja).
- `WAXDECK_ALLOW_PRIVATE_RADIO_HOSTS` (default `false`): allow radio
  stream URLs on private addresses (a LAN icecast).
- `WAXDECK_ALLOW_PRIVATE_NOTIFY_HOSTS` (default `false`): allow
  user-pointed notification destinations on private addresses (a LAN
  ntfy or Gotify).

The private-address guard behind these flags and
`WAXDECK_ALLOW_PRIVATE_FEED_HOSTS` also covers carrier-grade NAT
addresses (100.64.0.0/10, where Tailscale and similar overlay networks
put their hosts), and the same flags let them in.

Feeds, episode audio, transcripts, chapters, synced playlist covers,
radio streams, ListenBrainz and user-pointed notification destinations,
while `WAXDECK_ALLOW_PRIVATE_NOTIFY_HOSTS` is off, are fetched directly,
never through `HTTP_PROXY` or `HTTPS_PROXY`: the guard on each judges
the address it dials, which behind a proxy would be the proxy's. A
deployment whose only way out is a proxy loses those.

## Matching and enrichment

- `WAXDECK_MATCHING` (default `true`): identify new and uploaded music
  against MusicBrainz (paced background lookups).
- `WAXDECK_ACOUSTID_KEY`: AcoustID application API key (the one an
  application registered at acoustid.org gets, not the user API key);
  empty disables fingerprint evidence in matching. A key AcoustID
  rejects is logged once as a warning, and matching goes on without
  fingerprint evidence.
- `WAXDECK_FANARTTV_KEY`: fanart.tv API key; empty leaves that artwork
  provider unconfigured. It answers art by role, so it supplies disc art
  and artist backgrounds as well as front covers. It knows release
  groups and artists, not single pressings, so it is asked at those two
  rungs only.
- `WAXDECK_ARTIST_ART` (default `true`): fill missing artist portraits
  during the catalog's enrichment pass, which walks every artist by
  name - the ones MusicBrainz matched and the ones it did not. fanart.tv
  answers by MusicBrainz artist id where its key is set; Deezer answers
  by name. Set `false` and the providers stop advertising artist art, so
  the pass never asks either service for one.
- `WAXDECK_DISCOGS_TOKEN`: Discogs personal access token; empty leaves
  that artwork and genre provider unconfigured.
- `WAXDECK_HARDCOVER_KEY`: Hardcover API token; empty leaves that
  audiobook provider unconfigured.
- `WAXDECK_GOOGLE_BOOKS_KEY`: Google Books API key; optional - the
  provider works keyless and a key only raises the quota. Open Library
  runs keyless alongside it.
- `WAXDECK_ENRICH_PROVIDER_URLS`: custom enrichment providers as
  `name=url` pairs, comma separated, each implementing the contract in
  `docs/custom-provider-api/`. Validated at startup (the capabilities
  document must answer and advertise a name) and asked first, ahead of
  the providers WaxDeck ships; once an administrator has saved an
  order, one wired later joins its end until it is moved.
- `WAXDECK_ENRICH_PROVIDER_AUTH`: bearer tokens for custom enrichment
  providers as `name=token` pairs, comma separated; names must match
  the URLs variable.
- `WAXDECK_MUSICBRAINZ_BASE`: MusicBrainz API base override (a local
  mirror) for matching, the ISRC upgrade and radio artwork. The
  catalog's enrichment pass always asks the public service.
- `WAXDECK_COVERART_BASE`: Cover Art Archive base override (a mirror)
  for radio artwork, review candidates' covers, the covers approvals get
  and those fetched for an album or a track by its release. All of them
  ask the archive only when matching is on.
  The enrichment pass's Cover Art Archive source always uses the public
  host.
- `WAXDECK_ENRICHMENT_CONTACT`: MusicBrainz contact (an email or a
  URL) the whole-library enrichment pass identifies itself with.
  MusicBrainz requires an identifying agent, so empty leaves the
  identity phases disabled - matching artists, release groups and books
  against MusicBrainz, the release match below, and the release details,
  which give an album that holds a release id the label, catalog
  numbers, barcode, country and medium it lacks. An approved match fills
  those in itself, and the album form's **Fill in from the release** asks
  for them, both without a contact: what it buys is that every other album
  with a release id has them too. It also gates the
  catalog's built-ins (the Cover Art Archive's album art, MusicBrainz's
  and ListenBrainz's genres, LRCLIB's lyrics): none needs a key, but the
  catalog registers them only when it has an identifying agent to dial
  with. The phases that answer to WaxDeck's own providers
  run without a contact: artist art, release-group artwork, album art
  and lyrics where a provider supplies them, and the fields walks. The
  enrichment status surface reports both halves and names the phases a
  run would execute.
- `WAXDECK_ENRICHMENT_MATCH_RELEASES` (default `true`): during
  enrichment, resolve which pressing of a record the library holds
  from its barcode or catalog number, deciding ties on medium and
  country. Needs the contact above to have any effect. Off, an album
  that already holds a release id still gets its release's details.
- `WAXDECK_ENRICHMENT_RETRY_MISSES_DAYS` (default `30`): days a target
  nothing answered for waits before a pass asks about it again, so a
  source that has since learned it is reached without a forced run. `0`
  never asks again, and a negative value is refused at startup. A match
  is never re-asked.

The sources are asked custom ones first, then fanart.tv, Deezer, iTunes,
Discogs, Audnexus, Hardcover, Google Books and Open Library, then the
catalog's key-free built-ins (the Cover Art Archive, MusicBrainz's
genres, ListenBrainz, LRCLIB), unless an administrator sets another
order: **Enrichment** in the admin console moves each one up or down and
switches it off, built-ins included, without a restart. A pass keeps
the list it started with; the next one takes the new order. A source
switched off opens no phase and fills nothing, in a pass or a fetch,
though review approvals and the album editor ask MusicBrainz and the
Cover Art Archive for a release all the same. Nothing records that it
was off: switched back on, it is not asked about what a pass settled
meanwhile until a run forces those phases or, for a miss, the retry
window passes. Switching off the
MusicBrainz entry leaves its genres out; the identity lookups still
run.

## YouTube

The acquisition bridge is on by default: subscribe to a channel or
playlist as a podcast, or acquire a video, playlist, or channel into a
music or audiobook library by URL (URL acquisition needs a managed
root).

- `WAXDECK_YOUTUBE` (default `true`): set `false` to disable the
  downloader entirely.
- `WAXDECK_YOUTUBE_THUMBNAIL` (default `true`): embed the source
  thumbnail as cover art on acquired audio, cropped to a square once
  the bars around release art or a widescreen video's letterbox are
  off, until enrichment finds official artwork.
- `WAXDECK_YOUTUBE_SPONSORBLOCK` (default `sponsor,music_offtopic`):
  SponsorBlock categories to cut from acquired audio, comma separated;
  the default drops sponsor reads and the non-music parts of a music
  video. Set it empty to keep every second.
- `WAXDECK_SEAL_URL` / `WAXDECK_SEAL_API_KEY`: the optional WaxSeal
  attestation sidecar, which unlocks the full-quality path. Under
  compose it runs by default, `WAXDECK_SEAL=1` with
  `WAXDECK_SEAL_URL=http://waxseal:4416` in `.env`, and `0` with an
  empty URL runs without it; the key is the stack's `WAXDECK_INTERNAL_KEY`
  (or `WAXDECK_SEAL_KEY` when set),
  which compose gives to the daemon as its only tenant key (in
  `WAXSEAL_TENANT_KEYS`, so `ps` does not show it) and to WaxDeck as
  the key it sends, so the two cannot drift apart. Without
  the URL acquisitions stay on the key-free path, which a download
  takes too where the sidecar fails it, with a `web-context-fallback`
  warning in the server's log. The container's
  health is the image's own probe, which since WaxSeal v1.3.0 needs no
  key: it
  checks the shared browser and relaunches a dead one. An image cached
  from before that answers a keyed daemon 401 and reports unhealthy
  until `docker compose pull waxseal`; the sidecar still serves.
  A daemon YouTube refuses at start, which a datacenter address can
  meet, serves anyway and retries the session in the background (its
  log says `startup warm-up failed; serving`), and stays healthy while
  it has none, so the container's health does not show it: the admin
  dashboard's YouTube sidecar tile does (see
  [Admin and ops](admin-and-ops.md)). An image from before WaxSeal 1.6.0
  restarts without end instead (`ytcfg visitor_data not available`),
  which `make up` or `docker compose up -d --wait` reports as unhealthy
  with the rest of the stack running: `docker compose pull waxseal`, or
  turn it off as above.
  Compose sets `WAXSEAL_IDLE_TIMEOUT: 45m`: Chromium, which holds about
  300 MB between requests, closes after 45 idle minutes, and the next
  acquisition pays its launch (under a second, since a session older
  than 45 minutes is replaced anyway), well inside the 60 seconds
  WaxDeck waits for a context.
  Its browser runs in `WAXDECK_SEAL_TZ` (see [Compose-only
  variables](#compose-only-variables)). A session YouTube refuses, which
  a zone far from where the server's address appears to be can cause,
  streams only about the first minute of a video, so WaxSeal replaces
  it, and after a few in a row waits before the next; the dashboard's
  tile reads refused until a session holds.
  Compose runs `waxseal:latest`, which `make up` pulls each time; this
  release was run against WaxSeal 1.7.3. Under an image from before
  1.7.0, YouTube refuses a download's stream past its first minute,
  before 1.7.1 the tile reads refused sessions only while their wait is
  open, 1.7.1 warns that an older zone name such as `US/Central`
  runs the browser in UTC, which it does not, and before 1.7.3 the
  sidecar refuses a video that opens on an ad, as most music videos do:
  `docker compose pull waxseal`. The image is public, so a pull that
  answers `denied` sent a saved `ghcr.io` login that no longer works:
  `docker logout ghcr.io` removes it, and the pull needs none.
- `WAXDECK_SOURCE_STUB_URL`: base URL of a `sourceserv` fixture host to
  use as the acquisition source. Test stacks only - the end-to-end
  suite drives acquisition and playlist syncing against it - and never
  a production bridge: no auth, no pacing, canned audio. Leave it
  unset.

## Casting and jukebox

See [Connect and casting](connect-and-casting.md) for the network
shapes. Under compose the server shares the host's network, so
discovery works as shipped; on Docker Desktop, or with the server moved
onto Docker's network, multicast never arrives, so list devices with
the two variables below and set `WAXDECK_ADVERTISE_BASE` to the host's
LAN address.

- `WAXDECK_ADVERTISE_BASE`: plain-HTTP LAN base URL cast devices fetch
  media from (empty auto-detects the LAN address).
- `WAXDECK_CAST_DISCOVERY` (default `true`): discover Chromecast and
  DLNA devices on the LAN (mDNS and SSDP).
- `WAXDECK_CAST_DEVICES`: static cast devices as `name=host:port`
  pairs, comma separated (networks without multicast); an entry that is
  not one refuses to start.
- `WAXDECK_DLNA_DEVICES`: static DLNA renderer description URLs, comma
  separated.
- `WAXDECK_JUKEBOX` (default `false`): play out the server's own audio
  device as a selectable endpoint (needs the streaming engine, and
  under compose a `/dev/snd` device mount).
- `WAXDECK_JUKEBOX_CMD`: player command the jukebox pipes WAV into
  (default `aplay`; PipeWire hosts use `pw-cat -p -`).
- `WAXDECK_JUKEBOX_NAME` (default `Server audio`): display name of the
  jukebox endpoint.

## Sonic similarity

See [the similarity worker](similarity-worker.md) for the offloading
architecture.

- `WAXDECK_SONIC_ANALYSIS` (default `true`): boot default for
  background analysis with the embedded analyzer (powers instant
  mixes, similar tracks, and sonic paths). Administrators toggle it at
  runtime in the server settings; this is only the default before that
  setting is first saved.
- `WAXDECK_WORKER_TOKENS`: tokens the server accepts from external
  analysis workers, comma separated; empty disables the worker API.
  Pair a worker with
  `WAXDECK_SONIC_ANALYSIS=false` when the server should stop analyzing
  itself.
- `WAXDECK_WORKER_LOCAL_PATHS` (default `false`): expose
  library-relative source paths in work items, so a same-host worker
  with the library mounted read-only decodes locally instead of
  pulling audio over HTTP.

The `waxdeck-analyzer` binary (a release artifact, run on the other
machine as [the similarity worker](similarity-worker.md) shows) reads
its own variables:

- `WAXDECK_ANALYZER_URL`: the WaxDeck server to pull work from.
- `WAXDECK_ANALYZER_TOKEN`: one of the server's worker tokens,
  presented verbatim.
- `WAXDECK_ANALYZER_FORMAT` (default `wav`): transfer format; `flac`
  halves the bytes on the wire, `wav` needs no worker-side decode.
- `WAXDECK_ANALYZER_LIBRARY`: local library mount for the local-paths
  mode above.
- `WAXDECK_ANALYZER_POLL_SECONDS` (default `60`): idle sleep between
  polls when the server suggests none.
- `WAXDECK_ANALYZER_BATCH` (default `10`): work items leased and
  posted per cycle (1 to 50).

## What runs beside the server

Two optional parts, both on by default, each a `1`/`0` count in `.env`
plus the address the server reaches it at. Change both, then
`docker compose up -d` (`make up` from a clone, which also passes the
dev tags and your uid): a part at `0` has no container at all, and a
URL left behind points the server at a sidecar that is gone (a standing
warning for the engine, degraded acquisitions for WaxSeal). Both bind
the host's loopback on the host network, so the stack publishes no
port anywhere; the server reaches them through `extra_hosts`.

- The streaming engine: `WAXDECK_ENGINE=1` with
  `WAXDECK_FLOW_URL=http://waxflow:4418`. Without it originals play
  directly.
- WaxSeal, full-quality YouTube through a headless browser:
  `WAXDECK_SEAL=1` with `WAXDECK_SEAL_URL=http://waxseal:4416`.

Sonic analysis is the server's own (`WAXDECK_SONIC_ANALYSIS` and the
switch in the server settings); the worker binary is for another machine.
