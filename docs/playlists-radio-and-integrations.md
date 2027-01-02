# Playlists, radio, and outbound integrations

This page covers the playlist system (manual and smart), the internet
radio library, outbound scrobbling, server notifications, and the
compatibility surfaces that expose them to third-party apps.

## Playlists

WaxDeck has two playlist kinds:

- **Manual playlists** are ordered lists you curate by hand: add from
  the player's add-to-playlist button, reorder by dragging, remove per
  row. Duplicates are allowed. A removal made from a stale view of the
  list (another device changed it since) is refused rather than taking
  another track that moved into that row, and the list reloads.
- **Smart playlists** are rules evaluated live: "rating at least 80",
  "unplayed podcasts under 30 minutes", "anything tagged MOOD=focus".
  Membership recomputes on every read, so a star or a rating change
  updates the list immediately, with no refresh job.

Both kinds are private by default. A shared playlist is visible to
every user on the server; only its owner can edit it. A shared smart
playlist always shows the owner's evaluation: "my top rated" means the
owner's ratings, and viewers see the owner's list. Each reader sees
only the members they could open themselves: a track outside their
libraries, one their content settings deny, or an episode of a show
they do not follow is left out of the listing, the count, and both
exports, on the Subsonic API as on REST.

A playlist may carry a description of up to 1,000 characters, set when
it is made or with **Edit details**. It travels with the list: an NSP
document's `comment` and a Subsonic client's `comment` are the
description, in both directions, and the portable export carries it to
the import on another server.

### The starter

Every account is created holding one smart playlist, **Most played**:
music you have played at least once, most played first, capped at 50.
It exists so a first sign-in lands on something rather than an empty
grid, and it is an ordinary playlist in every other way - yours to
rename, re-rule, share, or delete, and it is not special-cased
anywhere else in the server.

Deleting it sticks, permanently: the server remembers that the account
was offered the starter, so it does not come back on the next restart,
and it does not come back if the catalog is later rebuilt either. What
a rebuild does bring back is a starter nobody deleted, since that drops
the playlist while the record of the offer survives.

### The rule editor

Rules are groups of conditions. A group matches ALL of its children or
ANY of them, and groups nest, so "music AND (rating at least 80 OR
starred)" is three rows and one nested group. Fields cover the catalog
(title, artist, composer, album, genre, year, duration, codec, added
date, the file's path, MusicBrainz ids), the people a file credits
(producer, lyricist, writer, arranger, conductor, performer, engineer,
mixer, DJ mixer, remixer), when the music came out (year and release
date for your edition, original year and original date for the first),
the medium of a track's disc, its advisory (explicit, clean or not
marked), the spoken-word dimensions (show, season, published date,
author, narrator, series), your own listening state (starred, rating,
play count, played, finished, last played), and every custom tag as
`tag.KEY`. Listening state is per user, and a smart playlist reads its
owner's.

An artist, album artist, composer, genre or credit rule is asked of
each name of several, so "genre is Rock" finds a track tagged "Rock;
Dub" and not "Punk Rock". A release date or original date is a year, a
month or a day, compared as written: "starts with 2019" finds all of
2019, while "is 2019" finds only a date that says no more than the
year, and a range ending at 1989 stops before 1989-05. The year fields
are the ones for decades and for "2019 or later".

Sort keys and a member limit turn rules into charts: "my 25 most
played this collection" is one condition, one sort, one limit. The
editor previews the match count live while you build.

Date conditions read either way. `before`, `after` and `inTheRange`
compare a fixed date; `inTheLast` and `notInTheLast` take a window in
days and anchor it at read time, so "added in the last 30 days" moves
its own cutoff and never needs re-saving. Editing a rule updates the
playlist in place, so its pid and every link to it survive the edit.

Playlists round-trip M3U8 for interop with path-based players. Import
lives on the playlists screen (paste a file's contents; the server
matches entries against the library and reports what it could not
place), and every playlist detail menu offers Export M3U with a copy
button. A pasted file is checked before anything is created: the check
lists every line with what it matched, and Import then creates the
playlist. A line naming the item of the line before it through a
different path to it (another of its files, such as a book's next part
or a copy, or another spelling of the same file) joins that entry
rather than adding one; the same path given twice in a row is two
entries. A file naming more than 10,000 paths is refused, so a longer
one is imported in parts. Every import matches only what the importing account can see:
an entry naming a track outside its libraries or denied by its content
settings is reported as unmatched, the same as one nothing matched. M3U8 carries no cover: the format has no directive for one, so
an exported playlist is text and its cover stays on the server.

### Navidrome smart playlists (NSP)

A rule, unlike a member list, round-trips as a rule.
`POST /playlists/nsp` takes a Navidrome `.nsp` document as the request
body and creates a smart playlist from it; `GET /playlists/{pid}/nsp`
writes one back out. The conversion is the catalog's own, so the two
servers agree about what a field means rather than drifting apart as
either gains one.

Most fields keep their name. The rest map onto the rule's own:
Navidrome's `year` and `date` are when the music first came out, so they
are `originalYear` and `originalDate`; `explicitstatus` is `advisory`
and `djmixer` is `djMixer`; `loved` is `starred`, `duration` is
`durationMs`, `filepath` is `relPath` (the path under the library's
root, which is what Navidrome keeps), `catalognumber` is
`albumCatalogNumber`, the three `mbz_*` ids for a recording, an album
and a release group are `recordingMbid`, `albumMbid` and
`releaseGroupMbid`, and the times `dateadded`, `lastplayed` and
`dateloved` are `addedAt`, `lastPlayedAt` and `starredAt`. A document an
older WaxDeck exported calls the star `starred`, which is not NSP's name
for it, so the import reports it as a field it cannot read: rename it to
`loved`.

`rating` and `duration` are rescaled rather than copied: Navidrome rates
0 to 5 where the catalog rates 0 to 100, and counts seconds where a rule
counts milliseconds. An unscaled `rating gt 3` would mean "rated above 3
out of 100", which is every rated track: a playlist that looks imported
and is not the one you had. On the way out, a rating that is not a
whole number of stars, or a duration with a fraction of a millisecond,
is refused rather than written as a value Navidrome cannot mean.

That is the rule for both directions by default: **anything that cannot
be said exactly refuses the whole document, naming every part that
stopped it.** Half a rule is a different playlist, so nothing is quietly
dropped. On import that covers fields the catalog has no answer for
(`bitrate`, `size`, the artist `mbz_*` ids, and the rest),
`limitPercent` and any other unrecognised top-level key (including a
typo for `all`, which would otherwise import as a rule over your whole
library), `inPlaylist`, and every comparison of `dateadded`,
`lastplayed` or `dateloved` but a window of days back (`inTheLast`,
`notInTheLast`), since NSP's naive local dates have no faithful reading
against stored instants. On export it covers what the catalog can say
and NSP cannot, which is more: every negation but `notContains`, `gte`
and `lte`, `isPresent` and `isMissing` on a field Navidrome never leaves
empty, a time compared other than by a window of days, custom `tag.KEY`
fields, the budget limit modes, and the fields NSP does not carry at
all. Your edition's year and release date are among those last: an
exported file can say only when the music first came out, so build the
rule on original year or original date to carry it.

**A rule sorted on more than one term is one of them.** NSP orders on a
single `sort`, so a playlist ordered by play count and then by title
refuses rather than exporting with the second term silently gone - and
a rule may carry up to four, so this is a rule somebody has. Reordering
a playlist without saying so was worse than either answer.

You can accept the loss instead. **Export as NSP** asks first: a rule
that maps exactly hands back the document, and one that does not lists
every part that would go, each under the rule editor's name for its
field and in the app's language, then shows what the export keeps as
the same chips the playlist header draws, before offering to export
without them. The report carries a `ruleHash` the export takes
back, so a rule edited while the dialog is open (a shared playlist's
owner saving a change, say) is refused with `conflict` rather than
exported against a list that no longer describes it; the app reads the
new report and asks once more.

Import works the same way. On the playlists screen, **Import playlist**
then **Navidrome smart playlist** takes the pasted `.nsp` file, and
**Check** lists every part WaxDeck cannot read before anything is made:
**Import** when nothing is lost, **Import without them** (with what that
keeps) when something is. A damaged document (both an `all` and an
`any` group, a rule that is not one operator) is refused outright, since
a partial import of it would drop what somebody wrote without saying so.
A condition the rule editor would not save as written counts as a part
WaxDeck cannot read too: an operator its field does not take
(`contains` on `year`, `gt` on `title` or `date`), a value of the wrong
type, a window past 100000 days, or an `offset`, which a rule does not
hold.
The document's `public` sets the **Shared with everyone** switch, which
decides; the new playlist opens when it is made. Through the API,
`POST /playlists/nsp/report` says what a document would lose and what a
partial import would keep, and `?partial=true` on either operation takes
it. Both still refuse when nothing survives, since a rule with every
condition dropped selects the whole library rather than a smaller
version of what was asked for.

The report is its own request rather than something a successful export
carries back: the export's body is the document *another server reads*,
and a report key beside `all` and `sort` would either be rejected over
there or change what the document means.

### Synced from a source

A manual playlist can be bound to an external source and kept in step
with it. The owner opens **Sync from source** in the playlist menu,
pastes a YouTube playlist URL, and picks a mode and an interval (1, 3,
6, 12, or 24 hours). From then on the server re-enumerates the source
on that schedule and whenever **Sync now** is pressed; new entries are
downloaded through the same acquisition path as "Add from URL", ride
the normal review queue, and join the playlist in source order once
their review entries resolve into items. A video an earlier download -
yours or anybody else's, for a playlist or by its own link - brought
the library as a track you can see is recognized and attached without
downloading again, and Add from URL leaves out what you hold already in
the same way. A video somebody else's download has in review is waited
for, and downloaded for this playlist if they discard it. A download
that lands is told to the playlists waiting for that video alone, so
approving one never sends every synced playlist back to its source.

Canceling a sync, or the download a synced playlist was made with, holds
its downloads: what was already downloaded still joins as its review
entry resolves, and nothing more is fetched before the next scheduled
run, one interval after the cancel, or until you press **Sync now**. A
canceled sync does not start again by itself before then either, unless
a download the playlist waits for lands.

A playlist can also start from **Add from URL**: adding music from a
link to a YouTube playlist, **Also make a playlist** creates one beside
the download, named by **Playlist name** or, left blank, by the source's
title. With **Keep it in sync** on, it is an ordinary synced playlist, a
mirror every six hours, whose first sync runs once the download
ends and whose later downloads go to the same library, in the same
format and with the same matching choices. Its sheet changes the mode
and the interval as for any other. Off, it is a one-time copy of the
list as that download read it. What you hold already joins at once, and
every other track at its place in the source's order, as its review
entry resolves or as somebody else's download of it lands where you can
see it. A later change at the source does not reach it, and what you
add, move or remove while it fills stays as you left it. A copy is never
a synced playlist: it wears no sync chip, and binding it to a source
from its sheet, while it fills or after, makes it one. Either way a
video the source would not deliver is left out, and so is one you
discard in review, unless somebody else's download already put it in the
library. A download takes a list's first 1,000 videos, and a list
YouTube says holds more is refused with **Keep it in sync** on.

The mode is the intent. **Append** only adds: new source entries join
the end, your own edits are never touched, and a member you remove by
hand stays removed. **Mirror** makes membership and order follow the
source; a removed entry leaves the list but its file stays in the
library. **Mirror and trash** additionally moves a removed entry's
file to the recoverable trash - only files the sync itself brought in,
never something you added by hand - and selecting it needs the delete
right (administrators always hold it).

**Preview** dry-runs the same reconciler a sync runs and reports what
it would do - tracks that would join, downloads it would queue,
members that would leave, files that would go to the trash - without
changing anything, including before the binding is saved. Availability
is best-effort: enumeration inspects a bounded prefix of the source,
so a long playlist's later entries count as unknown until a download
is attempted.

A streaming export (Spotify, Apple Music, YouTube Music, CSV, text,
portable) can be recorded as a binding too. It reconciles match-only
and on demand: a sync re-runs the import resolve ladder against the
library, attaches what matched, and reports the misses, downloading
nothing - there is no live connector to re-fetch the export from, so
there is no schedule either. **Import playlist** offers to keep the new
playlist matched to what you pasted, and binds as mirror, because the
playlist is that export rather than a copy of it. The sync sheet is the
other door: a playlist you already have chooses between a link and an
export there, and pasting one binds it. A matched binding takes append
or mirror - it downloads nothing, so there are no files to trash.

Saving the sheet on a playlist that is already bound changes the
settings and nothing else: the export you pasted is not asked for
again, and a live binding's source is not re-fetched to change a mode.
Editing the URL on a live binding is what rebinds it.

Sync health rides the binding. The playlist header wears a chip
(Synced, Sync failing, Sync suspended - and, before any run has
completed, Sync scheduled for a live source or Matched for an export,
which has no schedule to be waiting for), the settings sheet shows the
last run's counts and the last error, and a binding that keeps failing
is suspended after ten consecutive misses - a successful manual sync
turns it back on. A sync never overwrites an edit you are making: a run
that collides with a concurrent change backs off whole and retries at
the next interval. The mirror modes also refuse a listing they cannot
trust - one cut short by the enumeration cap, or a clean empty answer
from a source that has synced before - rather than removing what a
partial page merely failed to show. The cap is a thousand entries, and
saving a link whose source states more says so at once: a mirror of it
may fail (the stated count includes videos the listing hides), and
append adds from the first thousand alone. A mirror's preview of a list
past the cap says so too.
**Stop syncing** removes the
binding and touches nothing else; the playlist keeps everything it
holds, and the source's thumbnail hands the cover back to the mosaic.

### Covers

Every playlist gets a cover without being given one. The server tiles
the first four member covers that differ into one square image,
deduplicated by the artwork itself, so a playlist drawn from a single
album shows that album's cover once instead of four times; below four
distinct covers it shows the first member's. The cover refreshes when
the membership moves or when a member's own artwork changes, which for a
smart playlist means the next time anyone opens it.

A synced playlist prefers its source's own thumbnail over the mosaic:
the sync fetches it when the playlist is bound and re-checks it on
every run, and an upstream source without a playlist-level image
contributes its first available entry's thumbnail, which is what the
platform itself shows for a playlist nobody gave a cover.

An owner can upload a cover instead (playlist menu, Set cover). It
replaces the generated one - and a synced list's source thumbnail -
everywhere at once, and Reset cover hands the slot back rather than
leaving the playlist bare. Covers serve at the same artwork endpoint as
everything else, under the playlist's own id, so third-party Subsonic
clients pick them up through `coverArt` with no extra work (a new cover
lists a new id); a private playlist's cover is as private as the
playlist. The cover belongs to the playlist, like its name, so a shared
list shows its readers the owner's cover. The one exception is a
generated cover drawn from a member a reader may not see (a library
they are not granted, a tag rule, explicit content kept from a kid
account): that reader is shown the cover of the first member they may
see that has one instead.

## Internet radio

The radio library is shared by the whole server: any user can add,
edit, or remove stations. Add stations by searching the public
radio-browser directory or by pasting a stream URL. Playback proxies
through the server's origin, so web clients are never blocked by a
station's missing CORS headers. The proxy relays audio only: a `.pls`
or `.m3u` playlist address is followed to the first stream it names,
and HLS station addresses are not supported.

Stream URLs pointing at private network addresses are refused by
default, since the server fetches them; set
`WAXDECK_ALLOW_PRIVATE_RADIO_HOSTS=true` for a LAN icecast.

The proxy also reads the station's in-stream ICY metadata, so the
radio screen shows the current song title while you listen. The
metadata is stripped from the audio it forwards, and the title is
visible to any user asking about the station (stations are a shared
library, so an active title also reveals that someone on the server
is streaming it).

Subsonic clients see the same library through
`getInternetRadioStations` and can manage it with the create, update,
and delete calls.

## Scrobbling

Each user connects their own accounts under Settings, Integrations:

- **ListenBrainz**: paste the user token from your profile page. A
  compatible server (Maloja and friends) can be set as the API URL.
  API URLs on private network addresses are refused by default, since
  the server delivers to them; set
  `WAXDECK_ALLOW_PRIVATE_SCROBBLE_HOSTS=true` for a LAN instance.
- **Last.fm**: needs server API credentials - the pair that
  identifies this install as a Last.fm application (register one at
  last.fm/api/account/create). An administrator sets them right in
  Settings under the Last.fm row (sealed at rest), or through
  `WAXDECK_LASTFM_API_KEY` and `WAXDECK_LASTFM_SECRET`; a pair set in
  the UI wins over the environment one. Users then link their own
  accounts through the standard browser authorization. Changing the
  API key invalidates existing links (session keys belong to the
  application that minted them); reconnecting fixes them.

Radio scrobbles too, where a station's stream titles parse as
"Artist - Title" and a segment played long enough to count. That is
right for a music station with honest metadata and wrong for a talk
station whose titles happen to fit, so **Scrobble radio** in the same
section turns it off for your account without touching library
listening.

That switch is the whole dial. One station at a time is the same
choice made from the station's own menu, on the hub's tile or on the
player's radio face: **Do not scrobble this station** keeps that
station's segments off your scrobblers while the rest still report.
The row is offered only where it means something, so it appears once
you have a scrobbler connected and the dial is not already silenced.

**Radio plays scrobble too.** While you listen to a station through
the proxy, the in-stream title's transitions bound the tracks: a
segment scrobbles when the title changes away from it after at least
thirty seconds (radio carries no track lengths, so the minimum listen
stands in for the half-track rule). Only segments with an observed
ending scrobble - a station whose "title" never changes produces
nothing, and the unfinished track at disconnect stays off the record.
Titles that do not honestly parse as "Artist - Title" (station
slogans, URLs, ads) are dropped rather than guessed at.

Scrobbling and your own listening stats are separate questions with
separate answers. Scrobbling needs a parseable song title and can be
turned off; the listening record only needs the connection, so radio
time counts toward your totals, your heatmap, and the **Stations** list
under **Top**, whatever a station's metadata says - or whether it sends
any.

A track scrobbles once it counts as a listen: half of it heard, or four
minutes of one up to 30 minutes long. Skipping to its end is not enough,
unless its length is not known. Those listens queue in a durable outbox
and deliver in the background with retries, so scrobbles survive restarts
and outages; offline listens replayed later scrobble with their
original timestamps. Tokens and session keys are sealed at rest.

Each connection row shows its delivery health: the last successful
delivery, or the standing error when deliveries are failing (a
revoked session key no longer fails silently). Reconnecting resets
the slate.

## Discord presence

On a Linux or Windows desktop, **Show what I am listening to** (Settings,
Integrations) sets your Discord status through the Discord app running
on the same machine: the track, the artist, the album, and a progress
bar. The image beside it is the album's cover from the Cover Art
Archive when the album carries a MusicBrainz release ID and **Show
album covers** is on. It is the archive's 250 px thumbnail, the
smallest the archive serves, which is plenty for the size Discord
draws it at. This device asks the archive for it, so the archive sees
the release ID and this machine's address, and Discord fetches the
image. Otherwise it is the image uploaded to the application presence
publishes as, and so it is when Discord refuses an image URL (the app
stops sending them until Discord is dialled again).
Presence describes this machine's own playback, so a session you drive
on another device through Connect is not published.

## Notifications

Every user picks where their events go on the **Notifications** screen,
which also holds the account's inbox (the same list the bell peeks at).
The sidebar carries a row for the screen with the number unread on it.
Home, Music, Podcasts, Books and Radio each have the bell in their top
bar, with a dot on it while anything is unread. On a phone the bell is on
Home alone, as Podcasts and Books have no room for it, and the account
button at the top of all five wears a dot instead, with the number in its
menu. The targets are on Settings, Integrations, My notifications as well.

The inbox is the server's own record of what happened to an account,
written whether or not a delivery target was configured for the event:
a target is how news leaves the server, not where it is kept, so a
device that was closed at the time still finds the news, and so does a
second one. A row names the event, so a client words it in its own
language and falls back to the server's wording only for an event it
does not know. Rows are read rather than removed - going where one
points marks it read, "mark all read" clears the badge, and delete is
what removes one - and the server prunes them by age (ninety days) and
by a per-account cap. Emptying the inbox is on the screen and asks
first: it is durable, shared by every device on the account, and there
is nothing to undo it with.

Beside the inbox the screen lists what this device had to say. Every
failure and warning a message told of is there, on the page you were on
as well: a setting that did not save, a track it could not play, a
review decision that could not
do everything, an upload that failed. Such a row keeps the whole text,
with a button that copies it, until you delete it, for thirty days at
most and the newest fifty. The same problem again counts the row up, with
a line for each thing it is about, and one put right (the setting saved
on the second try) takes its line away, the last one the row. So does
deleting the thing itself. A row about files that kept their old tags
goes once the files are written, whatever wrote them: a fix on Library
health, a save on another device, or a scan after another program
retagged them. The app asks about that as it starts, as a fix or a health
sweep ends, a few seconds after a scan's changes stop coming, and as you
open the bell or this screen. A row counts as read
once you open it, close its message by hand, see it whole in the bell's
list, leave the screen, or press **Mark all read**. Problems are this
device's own and your
account's: they outlive a reload, another account
here does not see them, and signing out removes them.

The other news of this device, the newest twenty, lasts for as long as
the app is open: a finished download, a result that came after you left
the page you asked
for it on. What answers a tap you just made (saved, added to the queue)
is said once and not listed, and a refusal of what you just typed stands
beside the field instead.

A message is up for four seconds, one about a problem for eight, longer
for a long one, and for as long as you point at it. One about a problem
has a close button and, where the bar does not say it all and has no
button of its own, a **Details** button that opens the screen.

A target is one destination: native Pushover, ntfy,
or Gotify delivery, a Discord or generic webhook, an
[Apprise](https://github.com/caronc/apprise) API server (one
integration, most notification services), or a UnifiedPush endpoint,
the URL a distributor hands out, so events push without any Google
services. Each target selects its own events (a subscribed show's new
episode, an episode you asked for downloaded, a podcast feed disabled,
a podcast app's subscription change refused or its device removed, the
review queue ready, an upload or acquisition filed without review, a
synced playlist pulling in changes or being suspended, a failed task
such as a URL download or a book merge, a URL download that finished
without some of its videos, a match you approved, or an upload of yours
that applied itself, that got no cover, and for an administrator
somebody joining by their invite and the end of a library job or a
health fix they started) from the server's event catalog, has
a per-target test button that waits for the delivery and says whether
it landed, and shows its delivery health:
the last successful delivery, or the standing error while deliveries
fail (a revoked token no longer fails silently). Configuration is
sealed at rest and round-trips verbatim to its owner for editing.

Server operations events (requests to join, backup outcomes) are a
separate scope: administrators manage server-wide destinations under
Settings, Integrations, Server notifications, and can additionally subscribe their
own personal targets to server events, so a request to join reaching
an administrator's phone is a personal choice, not server
configuration.

Per-kind options beyond the destination itself. A **webhook** takes up
to eight extra request headers (typed a line at a time as `Name: value`;
the transport's own names are refused) and a **signing secret**: with
one set, every post carries `X-WaxDeck-Timestamp` (unix seconds) and
`X-WaxDeck-Signature`, which is
`sha256=<hex HMAC-SHA256(secret, timestamp + "." + body)>` over the
exact bytes sent, so a receiver can tell a real delivery from a forged
one. **ntfy** deliveries carry a click destination and an Open action;
**Discord** embeds carry a timestamp, a colour per event family and a
WaxDeck footer. Every link needs `WAXDECK_PUBLIC_BASE`: without it the
server does not know a URL anybody outside its own network could
follow, and leaves the link out rather than sending a dead one.

Two ways to turn a destination down without deleting it. **Muted**
pauses it, keeping the configuration and the event selection; anything
already queued for it is dropped rather than held for the unmute.
**Seconds between deliveries** paces it, holding a delivery that lands
inside the gap rather than failing it. The cap is an hour, and it bounds
the wait rather than the queue: a target fed faster than its interval
queues faster than it drains, and the deliveries that cannot be reached
inside the outbox's day are shed with a line in the log. A per-target
test ignores both, and does not start the gap either, so a destination
can be checked while it is silenced or slowed without parking the next
real delivery. A destination that answers 429 or 503 with a
`Retry-After` is waited out for as long as it asked, up to the backoff
ceiling.

User-pointed destination URLs (ntfy, Gotify, webhooks, Apprise)
refuse private addresses unless the server opts in with
`WAXDECK_ALLOW_PRIVATE_NOTIFY_HOSTS` (for LAN ntfy or Gotify
instances). Pushover and Discord post to their services' own hosts,
and UnifiedPush endpoints are deliberately exempt: self-hosted LAN
distributors are legitimate.

## Third-party apps

Subsonic and OpenSubsonic clients sign in with an app password,
managed under Settings; the login password never works there.

Browsing covers the ID3 views and folder mode (`getIndexes`,
`getMusicDirectory`, `getAlbumList`, `getStarred`, emulated from tags
with the same ids as the ID3 views), search, `getRandomSongs`,
`getSongsByGenre`, `getGenres`, `getScanStatus` and cover art. A row
with no cover carries no `coverArt`, and a cover that does not exist
answers HTTP 404, so a client shows its own placeholder. A `coverArt`
id carries its cover's version after a dot, so a replaced cover lists a
new id and a client fetches it fresh, and the id listed now is cached
for good. An id without the version, as a client cached it before,
still answers, revalidated on every use through its ETag (a cheap 304
when the cover has not moved). Music folders are your music libraries,
each under an id that stays put as libraries come and go;
`musicFolderId` narrows browsing, the album and song lists, search and
the starred lists to one of them, and an album with tracks in two
libraries is in both. Audiobook libraries and the podcast library are
never music folders. Books and episodes appear as songs in the starred
lists (unless `musicFolderId` narrows them), playlists, bookmarks,
`getNowPlaying` and `getSong` on their own ids, and episodes in
`getPodcasts` and `getNewestPodcasts`. An episode names its show as its
parent, and `getMusicDirectory` on the show's id lists those of the
episodes `getPodcasts` lists for it (the newest 100) that can play, to
whoever it lists them to; to anyone else the show is not found. Apart
from that directory they never appear in the browse views, the album
lists, search, `getRandomSongs`, `getSongsByGenre`, `getGenres`,
`getTopSongs` or the similar-song views, and `getScanStatus` counts
music alone.

Album lists answer every type: `random`, `newest` (recently added),
`recent` (recently played), `frequent` (most played, an album's tracks
added up), `highest` (your album ratings), `starred`,
`alphabeticalByName`, `alphabeticalByArtist`, `byYear` (either
direction; albums with no year only when the range reaches 0) and
`byGenre` (any album with a track of that genre). A track with several
genres is found and counted under each, and songs and albums name all of
theirs in `genres`. `recent`, `frequent`,
`highest` and `starred` are the signed-in account's own; `recent` and
`frequent` can lag a play by up to a minute. `newest` lists every
album by when a track of it was last added, latest first, so paging
through it reaches the whole library. Songs, albums, artists and
folder-mode directories carry your star (`starred`, with when you
starred it) and your rating (`userRating`, 1 to 5); songs and albums
carry your play count and last play, and when they were added (an
album's is its first track's); songs also carry their file's size and
bitrate, and `bookmarkPosition` where you hold a bookmark on them.
Songs, albums and artists carry `sortName` where a file or an edit
states a sort spelling for them.
`getTopSongs` is your most played tracks by the artist. `getNowPlaying`
lists what the WaxDeck apps and devices are playing for you, and for
others on a device shared with you, a paused session until ten minutes
after it last moved; a Subsonic client's own plays are not sessions
there.

Stars and ratings write the same state the WaxDeck apps show, and so do
playlists (create, read, update, delete, reorder, remove by index,
several indexes in one write, each index naming the playlist as it
stands when the call arrives).
Scrobbles become listens with full dedup, and now-playing updates
forward to connected scrobblers. A scrobble time in seconds,
milliseconds, microseconds or nanoseconds lands when the play happened;
one before 2000 or more than a day ahead is stamped on arrival instead,
and a client resending an untimed scrobble straight away (within the
track's length, at most ten minutes) normally counts once, while one
submission naming a track twice counts twice. Bookmarks work for every
kind of item: every book and episode in progress is one, the position
the WaxDeck apps resume from (a finished one is not, unless you save a
bookmark on it), while a track's is kept on its own and leaves the
track's place alone, and stays when the track becomes a book. Comments
are kept, and an account holds up to 1000 bookmarks; those on items
hidden from you for now (a library or content setting) are kept without
counting, up to 1000 more, the oldest let go past that.

Song and album rows carry the OpenSubsonic `explicitStatus` advisory: a
song's is `explicit` or `clean` as it is marked, an album's `explicit`
where a song on it is and else `clean` where one is, and an episode's
`explicit` where its feed or its show's says so. An absent value means
nobody said. `getOpenSubsonicExtensions`
advertises `apiKeyAuthentication`, `formPost`, `sonicSimilarity` and,
on a server running the streaming engine, `transcodeOffset`, all real,
and `tokenInfo` names the account an API key belongs to. Podcasts are
read-only (`getPodcasts`, `getNewestPodcasts`: your subscriptions); an
episode plays whether or not the server has fetched it, relayed from
the feed's own file where the server can relay it, and its status says
whether it is on the server. A show and its episodes carry their
feed's description as plain text, cut to its first 1,000 characters. A
show you follow but may not hear (an explicit one, once your account
loses explicit content) is left out of both lists; asked for by id it
is not found. The internet radio library is there too.

What clients will not find: `getPlayQueue` and `savePlayQueue` are
refused, artist biographies are empty (and not found for an id you
cannot browse), and there are no share, jukebox, lyrics, scan or
podcast-management verbs; `getUser` claims no share or podcast role, so
clients hide those controls. `getPlaylists` lists only your own view,
so naming another account in `username` is refused (error 50), for an
administrator too; and the views answer GET, HEAD and POST, any other
method HTTP 405. A track cut from a CD image by a cue sheet, or given a
start and an end, carries no size. `recent` and `frequent` read at most the first 20,000 tracks of
the list each comes from (a music folder's own, under `musicFolderId`).

The test suite replays the startup, browse, and play request
sequences of DSub, Feishin, and Symfonium against a live server on
every run, so a regression on any of those paths fails CI rather than
a user's first connection.

Streaming honors `maxBitRate`: a client that asks for a cap gets an
encode at that number, clamped to a range a codec can actually speak
and then to the account's own transcode ceiling, and a lossy track
already inside the cap streams untouched rather than being re-encoded
to satisfy it. The habit several clients have of sending `maxBitRate=0`
or an empty value means "no cap" and still serves the original bytes.
A `format` pinned alongside a cap is honored where the server can
produce it, so a client that asks for 192 kbps mp3 gets mp3 rather than
whatever the ladder would have picked; one the server cannot produce
falls back to the ladder. A client that names no format gets a capped
stream, its own cap or the account's ceiling, as MP3, which every
client decodes. `format=raw` beats a cap outright and serves
the file as it is, which is what that value means everywhere else in the
protocol; a book in parts has no one file, and gets the joined stream
described below. A `format` on its own, with no cap beside it, leaves a
track that plays as its file alone: there is no encode for it to aim. A
cue track of an MP3 rip has to be encoded whatever the client asks, so
it arrives in the format named, or as MP3 when that is `raw` or none, at
the rip's own bitrate (Opus at the engine's default). So does an MP3 given
a start and an end: streams of a trimmed track are trimmed, in any format,
while `download` hands over the whole original. Without the streaming
engine the stream is the whole file too.

`timeOffset` starts the stream that many seconds in, fractions to the
millisecond, through the streaming engine. A track that would otherwise
play as the file is encoded from that point instead and counts as a
transcode like any other: lossless stays lossless and a lossy file
keeps its codec and bitrate where the engine writes them, unless a cap
or the account's transcode ceiling calls for less. `format=raw` beats
it, as it beats a cap. A podcast episode whose audio the server has not fetched has only
the feed's own file to relay, which nothing can cut, so a stream of one
asked to start part way in is refused rather than played from its start
under a clock that says otherwise; from its start it plays as ever.

A book in parts is one song to these clients, so its stream is the whole
book whatever is asked: one MP3 encode over every part, gapless at every
seam, from the offset on the book's own clock, at the book's own bitrate
(held to 32 to 320 kbps, and lowered by a cap or the account's transcode
ceiling), levelled by the parts' stored loudness where it was measured,
and counted as one transcode. It is MP3 because every Subsonic client
decodes it, so a `format` does not change it, and `format=raw` gets the
same stream, offset included, at the book's own bitrate. The first play
of a long book can answer busy while the engine measures its parts; the
engine keeps each part's length as it measures, so the client's retry
plays it. Without the streaming engine, or for a book in a library the
engine does not map, a book whose parts are all MP3 at one sample rate
and one channel count is joined frame by frame with nothing encoded, from
its start; any other book in parts streams its first part as its file.
