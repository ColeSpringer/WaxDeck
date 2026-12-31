# Getting started

WaxDeck is a self-hosted player and library manager for music,
podcasts, and audiobooks. One server, one origin: the REST API, the
streaming surface, and the web UI all listen on port 4420.

There are two ways to run it. **`make up`** brings up the full,
realistic instance in Docker (the server, the streaming engine and
WaxSeal), and is the one to use for actual testing. **`make run`** is a faster
single-binary path for iterating on the app; it has no streaming
engine. Everything below the "Run with Docker Compose" section covers
`make run`.

## Run with Docker Compose

```sh
make up      # builds the images, generates deploy/.env, starts the stack
make logs    # follow the logs
make down    # stop it
make reset   # stop it and drop the data, for a first-run stack again
```

`make down` keeps the catalog, the accounts, the fetched episodes, the
backups, and the engine's cache, so `make up` resumes where you left
off. `make reset` is the one that does not: it drops those volumes and
the next `make up` is a first run, asking you to create the
administrator again. Your music is a bind mount rather than a volume, so
neither command touches it - nor `deploy/.env`, which holds your keys
and settings, nor a backup folder you named in `WAXDECK_BACKUPS`.

`make up` writes `deploy/.env` with a fresh internal key and this
machine's timezone on the first run. Set `WAXDECK_MUSIC` and
`WAXDECK_AUDIOBOOKS` in it to your folders (they default to empty
`deploy/music` and `deploy/audiobooks`), then `make up` again. Open
`http://localhost:4420`; the server scans the folders at startup and
watches them afterwards. Uploads and YouTube downloads are enabled and
land in the matching folder out of the box.

That file is also where every other setting goes: compose hands it to
the server verbatim, so adding a `WAXDECK_*` line to `deploy/.env` and
`make up` again is the whole procedure. The
[configuration reference](configuration.md) lists everything there is
- single sign-on, scrobbling, casting, similarity workers, and the
rest.

Without a clone, the install is the two files from `deploy/`:
`compose.yaml`, and `.env.example` saved as `.env` beside it with six
lines edited (the two folders, your uid and gid, a key, your timezone),
then `docker compose up -d`. Create the two folders first: Docker
creates a missing one root-owned, and uploads into it then fail. The
README has the commands.

The stack is three services. `waxdeck` owns the catalog, the API and
the web UI, and shares the host's network so Chromecast and DLNA
discovery work; it is the one address clients and reverse proxies
reach, since every stream is proxied through it. `waxflow` is the
streaming engine, WaxFlow's own image, and `waxseal` unlocks
full-quality YouTube. Both run by default; each is two lines in `.env`
to turn off, its `1`/`0` count and its URL (see [What runs beside the
server](configuration.md#what-runs-beside-the-server)). The sidecars
share the host's network too and bind its loopback, so nothing in the
stack publishes a port.

On Docker Desktop a container cannot join your LAN, and rootless Docker
or a userns-remapped daemon cannot share the host's network either.
There, and on any host that wants the stack off its network, save this
beside `compose.yaml` as `compose.override.yaml` (compose reads it on
its own) and list cast devices and `WAXDECK_ADVERTISE_BASE` in `.env`;
`make up` applies the same override itself:

```yaml
services:
  waxdeck:
    network_mode: !reset null
    extra_hosts: !reset []
    ports: ["4420:4420"]
  waxflow:
    network_mode: !reset null
    environment:
      WAXFLOW_ADDR: 0.0.0.0:4418
  waxseal:
    network_mode: !reset null
    command: ["server", "--host", "0.0.0.0"]
```

## Run from source

```sh
make run       # embeds the UI and serves on :4420
```

`make run` sources a gitignored `.env` in the repo root, so put your
config there once instead of retyping it:

```sh
# .env
WAXDECK_LIBRARY_ROOTS=music=/path/to/music
WAXDECK_MANAGED_ROOTS=music
```

It rebuilds the embedded web UI whenever the Dart sources changed, so
it never serves a stale build. (You can also run the binary directly
with the same env: `WAXDECK_LIBRARY_ROOTS=music=/path ./server/waxdeck`
after `make web build`.)

That alone plays: without a streaming engine configured, WaxDeck
serves your original files directly (ranged and seekable, no
transcoding), and tracks carved out of single-file rips by cue
sheets still play as themselves in the first-party apps. What you
give up is transcoding for constrained networks and picky clients,
gapless and crossfaded music in browsers and on cast speakers, and
voice boost; on the web, playable formats are whatever the browser
decodes. To add all of that, run the bundled engine and point the
server at it, with the same root names on both sides. Build it again
whenever you update the server:

```sh
cd server && go build -o waxflow github.com/colespringer/waxflow/cli/cmd/waxflow
WAXFLOW_ADDR=127.0.0.1:4418 \
WAXFLOW_ROOTS=music=/path/to/music \
WAXFLOW_API_KEYS=devkey \
./waxflow server
```

```sh
WAXDECK_LIBRARY_ROOTS=music=/path/to/music \
WAXDECK_FLOW_URL=http://127.0.0.1:4418 \
WAXDECK_FLOW_API_KEY=devkey \
./server/waxdeck
```

## What works today

- Library scan of the configured roots (FLAC, MP3, Opus, Vorbis, AAC,
  ALAC, WAV, AIFF, and more), with rescan at
  `POST /api/v1/library/rescan`.
- Browse, discovery lists, and full-text search over the catalog,
  including faceted browse: enumerate genres, artists, album artists,
  albums, years, kinds, or any custom tag with item counts, then drill a
  bucket into its items.
- Playback in the web UI and over the API: play-info returns a
  short-lived tokenized stream URL playable by bare audio elements.
- Resume: playback positions checkpoint to the server, so a killed
  client picks up where it left off on any device.
  **Continue listening** on Home holds what you left part way: books,
  episodes and tracks of half an hour or more, each at its own place,
  and the last few queues that stopped or are paused on another device,
  an album, a playlist or a mix, which a tap puts back at the same track
  and position. If radio was the last thing you played, its station is
  there too.
- Listen accounting: clients report listen sessions with idempotency
  IDs, so offline replays never double-count.
- Real accounts: argon2id passwords, per-device sessions with remote
  sign-out, admin and user roles, per-library visibility, per-user
  stars, ratings, resume positions, and preferences.
- OIDC single sign-on (optional): configure an issuer and every form
  factor logs in through one server-registered redirect URI.

## First run

A fresh server has no accounts. Open the web UI (or call
`POST /api/v1/auth/bootstrap`) and create the first administrator;
the setup door closes permanently once any account exists. Everybody
else comes in through Admin > People: **Add person** there makes a link
to send them, or an account to hand over (see
[inviting people](admin-and-ops.md#inviting-people-and-requests-to-join)).
If the server is reached over HTTPS, set `WAXDECK_COOKIE_SECURE=true`.

To enable single sign-on, set `WAXDECK_PUBLIC_BASE` and the
`WAXDECK_OIDC_*` variables (see
[single sign-on](configuration.md#single-sign-on)) and register
`<public base>/api/v1/auth/oidc/callback` with the identity provider.
Somebody the provider signs in for the first time gets an account, or
waits for an administrator with **Approve new single sign-on accounts**
on (the console's Server settings). Local accounts keep working
alongside; group-based role mapping is available via
`WAXDECK_OIDC_GROUPS_CLAIM` and `WAXDECK_OIDC_ADMIN_GROUP`.

## Every screen has an address

Screens in the web UI are real paths, so anything you are looking at
can be bookmarked, pasted into a chat, or typed by hand:
`/music/albums`, `/podcasts/pc-01J.../episodes/ep-01J...`,
`/settings/playback`, `/admin/backups`. Opening one signed out sends
you to the login form and then on to where you were going.

Overlays are the exception, and only in one direction: opening the
player, the queue, the visualizer, or car mode from inside the app does
not move the address bar, because each is a layer over the page you were
on rather than a page of its own. Typed or reloaded they still resolve -
`/now-playing` and `/queue` open on whatever is playing.

The one thing that genuinely cannot be reopened is a computed answer: an
instant mix or a similar-tracks list is held in memory and has no id to
put in a URL, so `/tracks` sends you home rather than showing an empty
screen.

Links from before this changed carried the location in a `#` fragment
(`/#/music/albums`). Those still work: the page rewrites them into the
path before the app starts.

## The order of a list

A list with more than one sensible order has a control at the end of the
row above it, which names the order the list is in. Your choice is kept
for that list, on your account, so it follows you to every device. The
first order here is the one a list opens in until you choose:

| List | Orders |
|---|---|
| Artists | A to Z, Most tracks |
| Albums | A to Z, Recently added, Newest release first |
| Tracks | A to Z, Recently added |
| Authors, narrators | A to Z, Most books |
| Audiobooks | Recently added, A to Z, Author A to Z |
| Podcast shows | Newest episode first, A to Z, Recently followed |
| A show's episodes | Newest first, Oldest first, kept for each show you follow |
| Playlists | A to Z, Recently changed |

The other lists have one order and no control: genres and release groups
are A to Z, years and an artist's releases have the newest first.
Whatever has no year comes after what has one.

An album counts as added when the library first held it. One that gains
a song later keeps its place under Recently added, and the song itself
leads Tracks in that order. **Show all** on the Recently added shelf in
Music opens Tracks there. The one on Home opens what the library took in
last, audiobooks too.

## Between one item and the next

**Transitions**, under Settings, Playback, sets what is heard when one
item gives way to the next. The choice is your account's, so it follows
you to every device.

**Music transition** has three:

- **Standard**, the default: one second of silence after each track,
  tracks of one album included.
- **Gapless**: each track starts as the last one ends.
- **Crossfade**: one track fades into the next over 2, 4, 6, 8 or 12
  seconds (6 until you pick). A fade takes at most a third of either
  track, and neighbouring tracks of one album join without one.

**Podcast and book transition** is Standard or Gapless. Spoken word is
never faded, and neither is a track next to it. The parts of one
audiobook join without a gap, whichever you choose.

Skipping by hand is always a straight cut, and live radio has no
transitions. With **Prepare the next track on wifi only** on, nothing
streamed over mobile data is fetched ahead, so it neither joins nor
fades, and a book has a gap between its parts. Speakers and browsers
differ from the apps in places:
[Connect and casting](connect-and-casting.md#transitions-on-speakers-and-in-browsers)
says how.

## Uploads and acquiring from YouTube

WaxDeck can bring new audio into the library two ways, both of which
land the files in the review queue (see `docs/curation-and-metadata.md`):
uploading them from a client, and acquiring them from a URL (a single
YouTube video, or a whole playlist or channel).

One thing has to be configured: **a managed library root.** Both paths
place files into the library, and WaxDeck never moves files into a
library it only scans, so mark at least one root managed. Managed
roots are named (by the same names as `WAXDECK_LIBRARY_ROOTS`) in
`WAXDECK_MANAGED_ROOTS`. Leave your existing beets- or Picard-managed
library out of it; use a separate root for imported audio. The server
has to be able to write to a managed root's folder: at start it warns
in the log about any managed root it cannot write to, unless the root
or the whole server is read-only, and the Libraries screen marks it,
since uploads, organize moves and deletes there would fail.

The YouTube downloader is on by default (it embeds WaxTap; no external
tools). Disable it with `WAXDECK_YOUTUBE=false`.

```sh
WAXDECK_LIBRARY_ROOTS=music=/path/to/music \
WAXDECK_MANAGED_ROOTS=music \
./server/waxdeck
```

Then, in the web UI, the **+** button on the library adds audio: **Add
from URL** acquires from a video, playlist, or channel, and **Upload
files** sends them from your device. Opened in the Music or Audiobooks
section, the dialogs take that section's type and do not ask; opened
anywhere else, such as home, they ask Music or Audiobook, with the
answer preselected from the files (Audiobook when one is an `.m4b`; a
link starts on Music). Podcasts are added by subscribing to a feed
instead, and the server refuses an upload or acquisition labelled as
one. The type is what the files become: an Audiobook upload is cataloged
as a book and a Music upload as a track, whatever their tags say, and
later scans keep it. **Past uploads**, in the same **+** sheet, lists
in-progress and past sessions with the quota they are spending; one
that another device or tab is still sending shows how far it has got,
and can be discarded only once nothing has arrived for six minutes. A
notification about an upload opens the same list, as does the origin
line on a review entry. Either way the download runs as a background
task: the files arrive with the source's title (a music download's
cleaned of upload notes such as "(Official Video)"), thumbnail, and
provenance tags, cluster into album units, and are identified. A
confident match applies itself, as for any file: a multi-track
download's album unit under the library's `auto` matching, and a
single download only when the "auto-apply confident singles" switch is
on. With **Accept the best match** on in the dialog, an entry also
takes a close, clear best on its own. Otherwise it waits in the review
queue, where you pick what it is called (a release MusicBrainz lists,
the name suggested from its title, or its tags as delivered), switch on
**Unofficial release** for an edit, remix or mix no label released, and
approve it. A music download filed with no album gets
"<Title> - Single". A user with upload rights
keeps editing rights over what their own uploads and acquisitions
bring in, so hand-naming an unofficial track does not need an
administrator.

By default an acquisition keeps the source's highest-quality audio with
no re-encode (Opus, in practice, for YouTube), delivered in a clean,
tag-and-cover-capable container, with the source thumbnail embedded as
cover art until enrichment finds official artwork. The **Add from URL**
dialog also offers a format choice (Best, Opus, M4A, MP3, FLAC) for
device compatibility; the others transcode, at some quality cost from a
lossy source. Embedded thumbnails can be turned off server-wide with
`WAXDECK_YOUTUBE_THUMBNAIL=false`.

Uploading also works from the API directly:
`POST /uploads` to open a session, `PUT /uploads/{id}/data` for each
chunk, `POST /uploads/{id}/complete`; acquisitions are one call,
`POST /acquisitions` with a `url` and `mediaType` (and an optional
`format`). `mediaType` is `music` or `audiobook` on all three.

## Sonic discovery

Nothing to set up: the server analyzes its own library in the
background (paced gently, so it never competes with playback) and
instant mixes, similar tracks, and sonic paths upgrade from metadata
to real audio similarity as coverage grows. Watch progress in the
app's settings or at `GET /api/v1/similarity/status`; administrators
turn analysis on and off with the Sonic analysis switch in the
server settings. Installs that want the analysis CPU on another
machine can offload it through the worker API instead, described in
[sonic analysis](similarity-worker.md).

## Useful endpoints

Everything lives under `/api/v1` (see `api/openapi.yaml` for the full
contract):

| Endpoint | What it does |
| --- | --- |
| `POST /auth/bootstrap` | Create the first administrator (one shot) |
| `POST /auth/login` | Establish a session (cookie plus bearer token) |
| `GET /auth/sessions` | List sessions and devices; DELETE one to sign it out |
| `GET /users` | Account administration (admin) |
| `GET/PUT /users/me/prefs` | Per-user preferences (timezone, locale, theme) |
| `GET /library/items` | Page the library (`mediaType`, `cursor`, `limit`) |
| `GET /library/browse?list=recently-added` | Discovery lists |
| `GET /library/facets?dimension=genre` | Browse-dimension buckets with counts |
| `GET /library/search?q=` | Grouped full-text search |
| `GET /items/{pid}/play-info` | Resolve a playable stream URL |
| `GET/PUT /items/{pid}/play-state` | Resume position |
| `PUT /items/{pid}/star` | Star or unstar an item |
| `PUT /items/{pid}/rating` | Rate an item (0 to 100, null clears) |
| `POST /listens` | Report listen sessions |
| `POST /library/rescan` | Start a scan; `{"force": true}` re-reads unchanged files; poll `GET /jobs/{pid}` (admin) |
| `POST /uploads` | Open a resumable upload session |
| `POST /acquisitions` | Acquire audio from a URL (YouTube; on by default) |
| `POST /acquisitions/probe` | See what a link names, without downloading it |
| `GET /review/queue` | The metadata review queue |
| `GET /tools/tasks/{id}` | Follow a background acquire, merge, split, or import task |
| `POST /auth/join` | Join by an invite, or ask to where the server takes requests |
| `GET /admin/audit` | The admin-action audit log (admin) |
| `POST /admin/backups` | Back up now; schedules and restore ride the same surface (admin) |

Administration - accounts and granular permissions, invites and
requests to join, the audit log, scheduled scans and backups, staged
restore, the trash, read-only mode, transcoding and transfer limits,
Prometheus metrics (set `WAXDECK_METRICS_TOKEN`), and the migration
assistant for moving in from Navidrome or Audiobookshelf - is covered in
[admin-and-ops.md](admin-and-ops.md).

## Maintenance and the waxbin CLI

The server owns the catalog's write lock for its whole lifetime, and it
serves a local IPC socket (`waxbin.sock` in the data directory) that
the standalone `waxbin` CLI discovers automatically: CLI mutations and
long jobs proxy through the running server. A data directory whose path
is too long for a unix socket gets it in a private directory under
`$XDG_RUNTIME_DIR` or the temp directory instead, named in the startup
log; the CLI finds it there the same way, through the catalog's
lockfile. Operations that need the
lock itself (rebuild, restore) put the server into a maintenance mode:
already-playing streams keep flowing, authentication and settings stay
live, and catalog reads and writes answer with a typed
`catalog-maintenance` error until the hand-off ends. `waxbin restore`
takes the hand-off itself. When it replaces the catalog, the server
maps every account to the restored catalog's users, rebuilds its
library roots (registering a configured root the backup lacks), drops
what it cached from the old catalog and starts a new sync generation,
so every client re-mirrors. The socket is a local admin plane, created
0600 for the server's own user.

Build the CLI from the `waxbin` pseudo-version pinned in
`server/go.mod`. The socket protocol is versioned and a mismatch is a
total refusal rather than a degrade, so a CLI built from a different
commit does not connect at all.
