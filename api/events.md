# WaxDeck WebSocket events

> Status: the event hub, the invalidation channel, and the player command
> bus described here are implemented. Frame payload schemas are OpenAPI
> components in `openapi.yaml` (`WsSubscribeFrame`, `WsEventFrame`, and the
> `WsCommandFrame` family); this file specifies the transport.

## Endpoint and handshake

`GET /api/v1/ws` is a standard WebSocket upgrade, authenticated like any API
call (session cookie or bearer token). An unauthenticated upgrade is refused
with HTTP 401 before the handshake completes. Because WebSocket requests are
not bound by `SameSite` cookie rules or CORS, the server validates the
`Origin` header on cookie-authenticated upgrades: a browser-sent Origin that
is not the server's own origin is refused with 403. Bearer-authenticated
upgrades (native clients, which may send no Origin) are exempt.

One socket per client; all topics multiplex over it. Frames are JSON text
messages. A connection that has not sent its subscribe frame within a few
seconds is closed.

A socket is bound to the session that opened it. When that session ends
(sign-out, a revoke from another device, signing out everywhere, a password
reset, the account being disabled or deleted, or expiry) the server closes
the socket with status 4401, and reconnecting answers 401: sign in again.
Frames that race the close are not acted on.

## Model: invalidate, then pull; commands are a separate plane

For mirrored data the socket carries no entity payloads. It tells a client
*that* a stream its mirror follows has moved; the client pulls the sync
endpoints to catch up. This keeps the socket cheap, makes delivery loss
harmless (the next invalidation or a poll covers it), and means the sync
endpoints are the single hydration path whether or not a socket is
connected.

The player command bus (below) is deliberately different: it is a live
control plane, not a mirror. Command, ack, and session-state frames carry
data because they describe ephemeral remote-playback state that has no
cursor and needs no replay; a lost state frame is corrected by the next
report, and a lost command is the sender's to retry (commands are
idempotent absolute-state verbs, never deltas). The invalidate-then-pull
model still governs the *lists* around the command bus: session and
endpoint lifecycle changes arrive as `invalidate` frames on the `player`
topic, and the client pulls `/player/endpoints` and `/player/sessions`.

## Subscribe

The client sends exactly one subscribe frame, immediately after the upgrade
(`WsSubscribeFrame`):

```json
{ "catalogSince": "abc", "serverSince": "def", "topics": ["catalog", "user"] }
```

Cursors are opaque values. `serverSince` is the one the client's mirror is
at (the sync endpoints' `nextSince`). `catalogSince` is the `since` of the
last `catalog` invalidation the client acted on (below), or, before it has
acted on any, a `nextSince` it read all its listings after; not where a
later pull left a mirror: a pull moves past changes it does not show, so
an answer to that position does not tell of them. On a connection that takes the cursor's topic the server answers
each cursor at once, then goes live. A `serverSince` is answered with a
`user` invalidation. A `catalogSince` is answered with one `catalog`
invalidation that tells what changed after the cursor as a live one tells
it (below): `pids` names the entities whose rows changed after it, by the
rules `pids` follows on every frame, except that a show also names its
episodes when the server cannot tell whether its cover was what changed (a
change from before the server last started, or one behind many cover
changes). `unnamed` is sent in place of names when more changed than fit,
when the server could not read what changed in time, when it cannot decide
for the account whether it may see a name (as on a live frame), and when
the server cannot serve the cursor: another
server's, an earlier catalog generation's, one older than the history it
keeps or from before what the account may see last changed, or not a
cursor, which a pull of `/sync/catalog` from it refuses (410 `sync-reset`,
or 400 for what is not a cursor). The frame carries neither when nothing
that has a pid changed after the cursor, and then asks for a pull and a
refresh of listings as any other `catalog` invalidation does, unless it
carries `unchanged` (below): nothing in the catalog changed after the
cursor.

A client with no cursor omits them, receives only live invalidations, and
snapshots through the sync endpoints; subscribing before or after the
snapshot are both sound, because invalidations carry no entity data. To
change topics, reconnect.

Topic names the server does not recognize are ignored. Omitting `topics`,
sending an empty list, or sending a list with no recognized names all
subscribe to every topic: an extra invalidation costs one cheap pull, while
a connection that looks live but delivers nothing is silent staleness.

The subscribe frame must be the first client frame. After it, the client
may send command-bus frames (below) at any time; a client that only wants
invalidations never sends anything else.

## Server-to-client frames (event channel)

Every frame is a JSON object. The event channel uses two types
(`WsEventFrame`); the command bus below adds its own. Frames with an
unrecognized `type` must be ignored.

Invalidation, coalesced over roughly 250 ms windows:

```json
{ "type": "invalidate", "topic": "catalog" }
```

The named stream moved: pull the matching sync endpoint (`catalog` topic:
`/sync/catalog`; `user` topic: `/sync/server`) from the client's own cursor.
A `catalog` invalidation carrying `unchanged` (below) is the exception: it
asks for nothing.
One frame can cover many changes, and a redundant pull is harmless.

A `catalog` invalidation may also name the entities that changed, at most
64 of them:

```json
{ "type": "invalidate", "topic": "catalog", "pids": ["ar-01J...", "al-01J..."] }
```

`pids` names items, albums, artists, release groups, series and podcast
shows. A changed track names its album beside it, whose cover can be the
track's, and none of the album's other tracks. A changed album names its
tracks beside it, and a podcast show whose cover was set or cleared through
the API its episodes: they draw its cover when they have none of their own,
and those in the trash are left out. An album or show that is gone names
none, and so does a show that changed any other way, a cover that came with
its feed included. A changed artist or release group names nothing beside
it. It names the entities whose cached copies, covers above all, a client
should drop, never a replacement for the pull, and it is not everything the
frame covers: a genre has no pid and is named nowhere, so the client pulls
and refreshes its listings either way, as on every `catalog` invalidation
but one carrying `unchanged`. A named entity may already be gone.
An item is named with its kind's prefix as it is now, and one that is gone
with the track prefix whatever its kind was, so a client matches an item by
what follows the prefix.

A `catalog` invalidation without `pids` or `unchanged` means anything in
the catalog may have changed. A connection whose account is not an
administrator and has `granted` library access, a tag rule, or
`explicitContent` off is sent only the names it may see, decided as each
frame is sent: an item it may see; an album, release group or artist that
an item it may see, named in the same frame, belongs to; and a podcast show
when it may see the podcast library and, with `explicitContent` off, an
episode named in the same frame says the show is not marked explicit. An
item that is gone, an album or release group whose items named in the frame
it may see none of, and a show it may not see are left out. Where the frame
does not decide whether the account may see a name (an album or release
group with no item of it named, an artist that no item it may see named in
the frame belongs to, a series, or, with `explicitContent` off, a show with
no episode of it named), that account's frame carries `unnamed` in place of
`pids`. A frame that names nothing such an account may see carries neither.
No other frame carries `pids`, and a client may ignore it.

A `catalog` invalidation that leaves changed entities out of `pids` says so:

```json
{ "type": "invalidate", "topic": "catalog", "unnamed": true }
```

`unnamed` is true when entities of the kinds `pids` names changed and the
frame does not name them, so everything a client cached of any entity,
covers above all, may be stale. The server sends it when the entities to
name, those named beside a changed one included, are more than fit; when it
could not read which entities changed; when a `resync` or a catalog repair
was coalesced with the changes, in either order; in answer to a subscribe
whose `catalogSince` it cannot serve; and, in place of `pids`, to a
connection whose account could not be read as the frame was sent or for
which it cannot decide whether a name may be seen. It is never false and
never beside `pids`. A `catalog` invalidation with neither says nothing
about which entities changed: the server sends that for a change it has
nothing to name for (a genre, a catalog repair), for changes an earlier
frame already named, for names the account may see none of, and in answer
to a subscribe whose `catalogSince` nothing that has a pid changed after.
Such a frame asks for the pull and a refresh of listings like any other,
unless it carries `unchanged`. Any other invalidation that names nothing
and is coalesced with changes leaves their `pids` in the frame. No other
frame carries `unnamed`, and a client may ignore it.

The answer to a subscribe's `catalogSince` says so when nothing in the
catalog changed after the cursor:

```json
{ "type": "invalidate", "topic": "catalog", "unchanged": true, "since": "YzJ8MDFK..." }
```

`unchanged` is true when the frame answers only the cursor a subscribe
presented and nothing in the catalog changed after it: no entity the frame
would name or leave unnamed, and nothing that has no pid, a genre for one.
What changes only users' own state (plays, stars, ratings, bookmarks,
queues, playlists), files, libraries, jobs or accounts does not count: no
live `catalog` invalidation is sent for those either. It is the one
`catalog` invalidation that asks a client for no pull and no refresh: what
it holds from that cursor is current. It covers only what changed after the
cursor presented, which is why that cursor is the `since` of the last
`catalog` invalidation the client acted on (or, before it has acted on any,
a `nextSince` it read all its listings after) and not where a later pull
left a mirror: a pull moves past changes it does not show. It is never false and never
beside `pids` or `unnamed`, and it is absent on the answer when anything in
the catalog changed after the cursor or the server cannot serve it, and
when a live change, any other `catalog` invalidation, or a `resync` was
coalesced with the answer, in either order. No other frame carries
`unchanged`, and a client may ignore it.

A `catalog` invalidation carries the catalog position it covers up to:

```json
{ "type": "invalidate", "topic": "catalog", "since": "YzJ8MDFK..." }
```

`since` is an opaque catalog cursor of the form the sync endpoints hand out
as `nextSince`, minted for the connection's account; a frame that covers
several changes carries the newest position among them. A client that acted
on the frame presents it as `catalogSince` when it subscribes again, to be
told what changed while it was away. A mirror keeps the `nextSince` its own pulls hand it: a frame
announces changes and delivers none, so a mirror that pulled from `since`
would skip them. `since` is absent when the server could not read the
account as the frame was sent. No other frame carries it, and a client may
ignore it.

Resync:

```json
{ "type": "resync", "topic": "catalog" }
```

Continuity was lost for the named stream, or for every stream when `topic`
is absent (this connection's bounded send queue overflowed, retained
change history no longer reaches the client's cursor, or the catalog was
replaced by a restore, which moves what the user stream hydrates too). The client drops the
affected mirror halves, re-mirrors through the sync endpoints (snapshot for
`catalog`, re-mint and re-hydrate for `user`), then closes the socket,
reconnects, and resubscribes with the fresh cursors. Change-log pruning,
visibility-grant changes, a catalog repair, and a cursor past the end of
the server's history or from a history it has rolled back (a full restore
of the server) surface the same way through a 410 `sync-reset` on the sync
endpoints, so a full resync is a first-class client path, exercised
continuously in tests. A repair that moved an artist, album or
release-group sort key or rewrote a book's length changed what mirrors
hold with no change they receive, so when it ends every catalog cursor
from before then answers that 410, and connected clients get a
`catalog` invalidation to pull at once: every client re-mirrors the
catalog once. A snapshot carries no tombstones, so a client that holds
downloads asks `/sync/catalog/removed` about those it fetched from this
server and no longer lists, and frees what the server can never put
back.

## Topics and cursors

Two ordered streams, replayable independently through the sync endpoints,
plus two cursorless topics:

- `catalog` (`catalogSeq`): WaxBin catalog changes, item-granular, plus
  podcast show rows (a show is list-level metadata every subscriber's UI
  renders, and it is not per-user state; shows travel through
  `/sync/catalog` as their own `upsert-show` entries, which clients from
  before that operation existed drop harmlessly). WaxBin's own change
  feed also carries file, album, artist, and other entity rows; the hub
  relays only what a summary mirror can act on.
- `user` (`serverSeq`): the calling user's own WaxDeck-side state (playback
  state, preferences, podcast subscriptions and their settings, per-book
  playback settings), from the `event_log` table. Curation surfaces ride
  this stream as marker kinds (`review`, `upload`, `task`,
  `task-progress`, `job`) carrying only the pid to refetch by: the review
  queue, upload sessions, tool tasks and catalog jobs are live reads, not
  mirrored state, so the markers hydrate nothing. Review markers fan out
  to every administrator plus the entry's uploader; upload markers go to
  their owner alone; task markers go to their owner and the
  administrators when a task is queued, starts or ends, and
  `task-progress` markers to the same accounts as its progress moves,
  which is not news; job markers go to the administrators once when a job
  ends and, for a scan, analysis, enrichment, organize run, organize undo,
  library removal or emptying the trash, when it is first seen, crosses
  another five percent of progress or changes its message (at most every
  fifteen seconds); a targeted job's markers go only to whoever started
  it while it runs, and its end to every administrator as well. The
  pid-less `health` marker reaches every account when a sweep is queued,
  finishes or fails, and when a fix starts or finishes; the pid-less
  `libraries` marker reaches every account when a library is added,
  restored or changed, from anywhere; the pid-less `server` marker
  reaches every signed-in account when what `GET /health` reports moved
  (the streaming engine went away or came back).
- `player` (no cursor): the caller's visible player-endpoint and
  playback-session *lists* changed (an endpoint appeared or went offline,
  a session started, ended, or moved to another endpoint, or a session's
  queue was replaced). Pull `/player/endpoints` and `/player/sessions`;
  both always return current truth, so there is nothing to replay and no
  cursor to carry. Position movement and play/pause flips do not
  invalidate this topic; watchers get those as `session` frames.
- `radio` (no cursor): artwork the server was fetching for a station's
  announced title landed. The lookup runs on a detached worker seconds
  after the play-info poll that started it, and this is what fills a
  tuned face on the fetch rather than on its next fifteen-second poll.
  Re-read `/radio/stations/{pid}/play-info` for the station being
  listened to. Addressed rather than broadcast: a client names the
  station it is listening to with a `tune` frame (`WsTuneFrame`), and a
  landing wakes the connections tuned to that station alone. A client
  that never tunes hears nothing on this topic, which is what a client
  with no station to draw wants.

Cursors are opaque strings. Internally they bind a stream generation, so a
rebuilt catalog or restored database invalidates stale cursors instead of
silently serving diverged history.

## User-state scoping

WaxBin's change log has no user dimension for `play_state`, `bookmark`,
`play_queue`, and `playlist` rows. The hub filters those entity types out of
catalog fan-out entirely. Play state and bookmarks are re-emitted user-scoped
on the server cursor (`play-state` and `bookmarks`; WaxDeck knows the
acting user at write time, and a place the catalog moves itself, as when
a part joins or leaves a book, goes to every account holding play state
on the item); a queue travels no
stream, and a device restores one from the account's playback session
history. No client ever sees another user's listening activity.

Playlists ride the `user` stream too (the `playlist` event kind on
`/sync/server`): a mutation reaches the owner always, and a shared
playlist's mutation additionally reaches every other user, since shared
playlists are visible to all. A playlist leaving a viewer's visibility
(deletion, a shared list flipped private, or a rule-replace retiring the
old pid) reaches those viewers as a playlist-absent event, so mirrors never
strand a row they can no longer read. Private playlists never appear on
anyone else's stream, which is why playlist rows cannot ride the catalog
stream. A smart playlist's *membership* drift (an underlying star, rating,
or catalog change) emits no playlist event; clients re-evaluate on the
play-state and catalog invalidations they already receive.

Podcast subscriptions are WaxDeck-side per-user state and ride the `user`
stream (the `subscription` event kind on `/sync/server`), so one user's
subscribe never invalidates another user's *user* mirror; the show and
episode rows a first subscription creates are catalog entities like any
other and reach every client through the `catalog` stream. Per-book
playback settings are per-user state the same way (the `book-settings`
event kind).

## The player command bus

Everything below rides the same socket, after the subscribe frame. Frame
payload shapes are OpenAPI components (`WsCommandFrame`, `WsAckFrame`,
`WsErrorFrame`, `WsRegisterEndpointFrame`, `WsEndpointCommandFrame`,
`WsCommandResultFrame`, `WsSessionReportFrame`, `WsSessionFrame`,
`WsWatchFrame`, `WsPingFrame`, `WsPongFrame`); `WsTuneFrame` rides the
same socket and belongs to the `radio` topic rather than to the bus. The REST surface
(`/player/*`) owns endpoint listing, session creation, transfer, and
teardown; the bus owns the live verbs, endpoint registration, state
reporting, and clock sync. Server-to-client frames with an unrecognized
`type` must be ignored, exactly as on the event channel; client-to-server
frames with an unrecognized `type` are answered with an `error` frame
carrying `invalid-request` (and the frame's `id` when it sent one), never
with a closed socket.

### Correlation and errors

Every client-initiated request frame (`cmd`, `register-endpoint`) carries a
client-chosen `id`, opaque to the server and unique per connection while
the request is outstanding. The server answers each exactly once: an `ack`
frame echoing the `id` on success, or an `error` frame echoing it on
failure. `error` frames carry the API error vocabulary in `code` (
`invalid-request`, `not-found`, `forbidden`, `endpoint-offline`, plus
`timeout` when a routed command's target connection did not answer within
the server's routing deadline, ten seconds). A command routed to a client
endpoint may also come back with what that endpoint answered, from the
same short vocabulary the REST surface whitelists: `conflict`,
`feature-unavailable`, `endpoint-failed` where it took the command
and could not carry it out, and `endpoint-idle`, `no-session`,
`queue-end` and `queue-start` where it found nothing to act on. The
server says `queue-end` itself for a `next` past the end of a session
it drives on a cast or DLNA device. An `error` frame without an `id`
is connection-level (a malformed frame that could not be parsed far
enough to find one). A refusal whose code
covers several causes may also carry `params`, the same flat string
map on the same best-effort terms the REST `Error` schema documents,
so a refusal reachable over either transport says the same thing on
both. A `cmd-result` from a player
client never carries params: the codes a client endpoint may answer are
whitelisted before they reach the wire, and passing its own detail
through to other listeners would need the same treatment.

### Commands (controller to server)

```json
{ "type": "cmd", "id": "c7", "sessionId": "ps-01...", "verb": "seek",
  "positionMs": 83000 }
```

Verbs: `play`, `pause`, `stop`, `seek` (`positionMs`), `next`, `previous`,
`set-volume` (`volume`, 0 to 1), `set-rate` (`rate`), `set-queue`
(`itemPids`, `index`, optional `positionMs`), `set-repeat` (`repeat`:
`off`, `all`, `one`), `set-shuffle` (`shuffle`). Arguments are absolute
state, never deltas, so a retried command is harmless. Unknown verbs
answer `invalid-request`, and so do `set-volume` and `set-rate` against
an endpoint whose capability flag is false. The `ack` for a session
command carries the updated session snapshot when the server has one;
for commands routed to a playing client the snapshot may lag or be
absent (the client's own report is what updates the mirror), and
controllers render those results from the following `session` frame.
`stop` ends playback but keeps the session; deleting the session is
REST (`DELETE /player/sessions/{id}`).

Shuffle is applied to the queue itself: a session's entries always list
the true play order, `set-shuffle` on reorders the unplayed remainder
(bumping the queue version), and `set-shuffle` off keeps the current
order.

Commands are authorized like the REST session surface: your own sessions
always; another user's session only when it plays on a shared endpoint.
A `set-queue` on another user's session resolves its `itemPids` for you
first: one you may not see answers `not-found`, the queue unchanged.

### Endpoint registration (player client to server)

A first-party client that is willing to be controlled registers once per
connection:

```json
{ "type": "register-endpoint", "id": "r1", "name": "Kitchen laptop",
  "volumeControl": true, "rateControl": true }
```

The `ack` carries the endpoint's `endpointId`. The endpoint id is derived
from the client's device session, so the same signed-in device keeps its
id across reconnects; a second connection registering under the same
device session replaces the first as the routing target. The endpoint
exists while its connection lives: closing the socket removes it from
`/player/endpoints` and ends any active session on it (the session's
final state is checkpointed server-side). After a reconnect the client's
first report creates a fresh session id; session ids never survive their
session. Client endpoints are visible only to their owning user; device
endpoints the server itself drives (cast, DLNA renderers, the jukebox)
are shared and visible to every user.

### Routed commands (server to player client)

When a controller's command targets a session playing on a registered
client endpoint, the server routes it to that client:

```json
{ "type": "endpoint-cmd", "id": "e42", "sessionId": "ps-01...",
  "verb": "load", "itemPids": ["tr-01..."], "index": 0,
  "positionMs": 83000, "play": true }
```

Verbs are the command verbs plus `load` (start this queue at this index
and position; the client resolves play-info for the pids itself, so token
shaping stays where it lives). The client executes against its local
engine and answers exactly once:

```json
{ "type": "cmd-result", "id": "e42", "ok": true }
```

A `cmd-result` with `ok` false carries `code` and `message`. The server
converts a missing result within the routing deadline into a `timeout`
error for the controller, and ignores a result that arrives after the
deadline. After executing, the client reports state (next section); the
report, not the result, is what updates watchers. A `load` also
establishes the session's queue on the server, so the published queue
version bumps there, not on the client's report.

### Session reports (player client to server)

A client playing local audio is the authority for its own playback; the
server mirrors it. The client sends a report on every state change (play,
pause, seek, track change, queue change) and at least every five seconds
while playing:

```json
{ "type": "session-report", "playing": true, "positionMs": 84100,
  "index": 0, "rate": 1.0 }
```

The steady fields (`playing`, `positionMs`, `index`, `rate`, `volume`,
`repeat`, `shuffle`) carry current truth on every report; a track
advance is just a report with the new `index`. `itemPids` rides only
the reports where the queue itself changed, with a bumped
`queueVersion`, plus the first report of a connection that is already
playing, since that report creates (or, after a reconnect, re-creates
under a fresh id) the client's mirror session, and a session without a
queue is unrenderable; a creating report without `itemPids` is ignored.
The server answers a creating report with a `session` frame carrying
the assigned session id; subsequent reports are unacknowledged. The
queue version the server publishes on the session is its own monotone
counter (stable across transfers); the reported `queueVersion` is only
the change signal. A report for a session the server has ended (for
example, a transfer moved playback elsewhere and this client kept
reporting) is answered with a `session` frame for the ended id and
`ended` true, telling the client to stop treating its local playback as
that session.

After a `load` routed to a client endpoint, the client's own session
reports continue under the same session id the load named: the session
becomes client-authoritative again (its `authority` reads `mirror`), while
staying remotely controllable through routed commands. Authority states
who advances the queue and whose position wins, not who may control.

### Session state to watchers (server to controller)

A controller that is rendering one session live (remote-control screen,
device picker detail) watches it:

```json
{ "type": "watch", "sessionId": "ps-01..." }
```

Watching follows session visibility: your own sessions, others' only on
shared endpoints. One watched session per connection; a new `watch`
replaces the old one, and `watch` without `sessionId` stops watching. A
successful watch is not acked; the server immediately sends the current
state as a `session` frame, then pushes another on every state change
and about once per second while the session plays. A watch of an
unknown or invisible session answers an `error` frame with `not-found`,
echoing the frame's optional `id` when it sent one:

```json
{ "type": "session", "session": { "id": "ps-01...", "playing": true,
  "positionMs": 84100, "positionAt": "2026-07-19T18:30:00.123Z", ... } }
```

The `session` payload is the REST `PlaybackSession` schema, with one
economy: `entries` rides the first frame of a watch and every frame
where `queueVersion` bumped, and is omitted otherwise (state frames at
1 Hz must not carry a 500-row queue). On another user's session, an
entry you may not see arrives as an empty slot, as over REST.
Controllers render position by
extrapolating from `positionMs` at `positionAt` using `rate` while
`playing`, against the clock offset below, so scrubbers track smoothly
instead of jittering with delivery latency. A `session` frame with
`ended` true is terminal for that delivery context: the session ended
or left your visibility (a transfer to a private endpoint); re-list
`/player/sessions` to learn which. State frames are best-effort: they
are dropped rather than queued for a slow connection, because the next
report supersedes them anyway.

Play and pause flips on an unwatched session deliberately do not
invalidate the `player` topic (position movement never does): a device
picker rendering many sessions refetches when opened and watches the
one it focuses. What does invalidate `player` is lifecycle: sessions
starting, ending, changing endpoint, or replacing their queue, and
endpoints appearing or going offline.

### Naming the station being listened to (client to server)

A client with a station on screen names it, so a `radio` invalidation
reaches the connections it is about:

```json
{ "type": "tune", "station": "rs-01..." }
```

One tuned station per connection; a new `tune` replaces the old one, and
`tune` without `station` says this client is no longer listening. Never
acked and never refused - an unknown pid simply matches no landing - so
a client sends it on tuning and again on stopping, and re-sends it on
reconnect the way `watch` is re-sent. This frame belongs to the `radio`
topic rather than to the command bus, and works whether or not the bus
is available.

### Clock sync

```json
{ "type": "ping", "t": 1786213800123 }
{ "type": "pong", "t": 1786213800123, "at": 1786213800161 }
```

`t` is an opaque client timestamp echoed back; `at` is the server's clock
in Unix milliseconds when it handled the frame. NTP-style: offset is
`at - (send + receive) / 2` on the client's clock. Clients measure at
connect and refresh occasionally; the offset makes `positionAt`
extrapolation immune to clock skew. `ping` frames are unrelated to
WebSocket protocol pings, which the server also sends as keepalive.
