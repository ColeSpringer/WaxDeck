# Admin and ops

Running WaxDeck for a household means letting people in, keeping the
server healthy, and being able to undo mistakes. This page covers the
administration surface: accounts and permissions, invites and requests
to join, the audit log, backups and restore, scheduled jobs, the
trash, upload oversight, read-only mode, transcoding and transfer
limits, Prometheus metrics, and moving in from another server.

Everything here lives in the **admin console** at `/admin`, reached from
the Admin console row in the sidebar or from Settings > Server. The
console has a dashboard (health, the review queue's depth, jobs in
flight, the last backup, whether the streaming engine is connected,
unreachable or not configured, how the YouTube sidecar answered, and
the two long operations you start by hand) and a section per area, each
with a location of its own so "it is under Backups" is a link rather
than a set of directions. On a phone the console is a list of those
sections. An account without the administrator role that opens a
console location gets a page saying so rather than the console: the
link keeps its meaning, and nobody is left pressing controls that all
refuse.

The **YouTube sidecar** tile shows only on a server that downloads
through WaxSeal (`WAXDECK_SEAL_URL`). The server asks the sidecar how
it is soon after it starts and every five minutes after, a question
that never wakes it, and the tile says what it last heard: ready;
asleep, its browser closed after going unused, which the next download
reopens; refused by YouTube, with when it tries again, which is what a
datacenter or flagged address meets, or a sidecar whose timezone
(`WAXDECK_SEAL_TZ`) is far from where the address appears to be (when
the refusals keep coming, its log names the zone its browser runs in),
and while it lasts downloads take the key-free path, where such an
address may be refused as well (it lasts until a session holds, and
past any wait the next download tries again);
recovering, when its own check found a dead session or a wedged
browser and replaced it, which needs nothing from you unless the next
check fails too and the tile asks you to look at its container and
log; or unreachable (check the URL and key). The sidecar's container
stays healthy while YouTube refuses it, so this tile and the sidecar's
log are where that shows.

The **review queue** is not in the console. It has its own row and its
own location at `/review`: it is the surface an administrator opens
daily, and an uploader sees their own entries there, the counts on its
filter chips and the one on its sidebar row included.

## Accounts, roles, and permissions

Accounts are managed in the admin console (People) or over the API.
Wherever you say what an account may do (editing one, making one, an
invite, approving a request), **What they may do** offers **Member**,
**Child** and **Administrator**. **Child** sets no explicit content, no
deleting, downloading, or uploading, and no shared outputs or podcast
management, and everything it set stays editable. Kids mode is
administrator-configured - there is no separate kid-facing app. Every account has a role (`admin` or
`user`), library visibility (every library, or an explicit set), and a
set of permission toggles:

- **Upload** (the **May add music** switch) - bring audio into the
  library: chunked uploads from any client, and URL acquisitions, both
  staged for a review decision instead of landing directly. The grant
  carries item-scoped metadata editing over what the account's uploads
  bring in, and an optional **pending upload limit** caps how much the
  account may hold in staging at once (acquired bytes count against it
  too). It is a limit on the queue, not on what the account has
  contributed: importing a staged upload into the library frees the room
  it held, for good even where the import is reverted later, and nothing
  here bounds how much somebody adds to the library over time.
- **Download** - fetch original files for offline use: the app's
  downloads, the Subsonic `download` verb, and a share link's download
  offer. In the Details sheet of an item that holds copies it also
  lists the item's files by name.
  Streaming a file a client plays natively still sends its original
  bytes; that is what direct play is.
- **Delete** - delete visible library items to the trash. Permanent
  deletion is always admin-only, but for what an account sent in itself:
  a decision of its own taken back puts those files back in review, and
  with this grant it can discard them there for good. Without it the
  account can still take the decision back and decide again, and the
  files wait until it does or somebody who may delete discards them.
- **Explicit content** - see and play content marked explicit. Turning
  this off hides every song marked so and every podcast show and episode
  its feed flags, and an album or an artist with nothing else to show. A
  song is marked by its file (an `ITUNESADVISORY` tag, or an MP4's
  rating) or by you, in the metadata editor. Many files say nothing and
  no match fills it in, so a song nobody marked stays visible.
- **Shared outputs** - control shared device endpoints (cast targets,
  DLNA renderers, the jukebox). A user's own devices are always
  theirs to control.
- **Manage podcasts** - subscribe, unsubscribe, and trigger episode
  fetches. Off leaves existing subscriptions playable but frozen.
- **Tag allow / deny lists** - visibility rules over custom tags, never
  over a field the catalog keeps itself (genre, or the explicit mark).
  A deny rule hides items matching it; an allow list, when set, shows
  only items matching every rule. An item without the rule's tag
  passes a deny rule, which is exactly how a deny list should read.
  Together with the explicit toggle this is the parental-controls
  mechanism: a kids account with an allow list on `KIDS=yes` sees
  nothing else.
- **Max transcode bitrate** - a per-account ceiling on transcoded
  streams, overriding the server default. It holds every stream the
  server renders, a cast speaker's included, whether or not the player
  asks for a lower rate. An original played directly is the file
  itself and is not held to it, and neither is uncompressed audio for
  the jukebox or for a speaker that plays nothing else. A stream URL's
  format and bitrate are part of its credential, so nobody edits their
  way past it; a lowered ceiling holds a lossy stream from its next
  fetch (an HLS stream at its next segment), and a lossless one started
  before it plays out.
- **Download speed limit** - what this account's downloads get
  together, in place of the server's
  [per-listener limit](#transfer-limits). It reaches a download that is
  already running.

Administrators hold every permission implicitly. A new account starts
with everything granted except delete and upload, and no tag rules.
Changing a user's content rules retires their sync cursors, so offline
clients re-mirror under the new rules instead of keeping stale
content.

A change lands on an open session without a sign-out. Roles, the
disabled flag, upload rights, the permission toggles and library access
all mark the account changed on its sync stream; a client that hears it
re-reads `GET /auth/session`, so a promotion puts Server settings and
the console in the nav of an app somebody is already looking at. A
display name is not on that list: nothing gates on it. The session
itself is untouched either way - roles are read from the account row on
every request, so nobody is signed out by a permission change.

Ending a session ends everything it opened. Signing out, revoking a
device, signing an account out everywhere, resetting its password, and
disabling or deleting it all close the WebSockets those sessions hold
at once (status 4401; reconnecting answers 401), and an open socket
re-checks its session on every keepalive besides, so one that expired
or vanished closes within half a minute. An open client that hears the
close, or whose reconnect is refused, reads its session again until the
server answers, and lands on the sign-in screen or, when another account
signed in on the same browser meanwhile, as that account, starting
clean. A browser, which cannot tell a refused reconnect from a dead
network and whose cookie another tab can sign in over, also reads its
session after each failed reconnect and when its socket comes back,
before it catches up on what it missed. Until that read answers, the
tab sends nothing else: a request made after its socket dropped, after
the network came back, or after the browser froze the tab in the
background waits for the answer, goes out once the session stands, and
is never sent once the session has ended or another account holds the
cookie. Media URLs
(streams, downloads, artwork for casts) re-check on every fetch: one
minted under a session that has ended, an app password that was
revoked, or an account that lost the item stops opening, though a
stream already playing finishes. One account holds
at most `WAXDECK_SESSION_CAP` sessions; a sign-in past it ends the least
recently used.

Deleting an account asks what becomes of its playlists. The default
hands its shared playlists to the administrator who deletes it, with
their entries and a new owner shown, and deletes its private ones, which
nobody else could see; the other choice deletes every playlist it owns.
Over the API that is `DELETE /api/v1/users/{id}?playlists=transfer|delete`,
and `transferTo` names another account to take the shared playlists. A
smart playlist is evaluated against its owner, so one whose rule reads
the account's own stars, ratings or plays (or names one of its private
playlists) is handed over as a fixed list of the tracks it held for that
account, under the same name and visibility, and gets a new id; one whose
rule reads only the catalog is handed over as the smart playlist it is.
The home pins other accounts have of a playlist that becomes a fixed list
follow it. The account's public share links are handed to no one: a link
is served under the reach of the account that made it, which is wider or
narrower than the account that takes the playlist, so they end with the
account, on its playlists as on anything else it shared. The account is
disabled first, which is where the last administrator is refused, and a
deletion that stops part-way leaves it disabled; repeating the request
finishes it (a second request while one runs is refused). A fixed copy
that a stopped deletion left of a playlist, which carries the playlist's
id in its name until its handover has recorded it, is found by the next
request: with the playlists handed over it is brought up to what the
playlist evaluates to then and takes the playlist's place, and with the
answer to delete them it is removed. The audit entry says how many
playlists went where, how many of them became fixed lists, how many links
ended, and, for a deletion that stopped, that it did, and the fixed copy
of a playlist it left behind, if it did; the request that then finds the
copy says what became of it, removed or kept, by id. An administrator may
delete any shared playlist, but only its owner edits it.

## Inviting people, and requests to join

Accounts, invites and requests are all under Admin > People. **Add
person** there does one of two things:

- **Invite link**: a link to send. Whoever opens it picks a name and a
  password and is signed in at once, with the role, libraries, uploads
  and permissions the invite was made with. It is for one person and
  seven days unless you say otherwise. The link is shown once, with a QR
  code to scan from a phone.
- **Create account**: a name and a password, typed or made for you, to
  hand over yourself.

The link starts with `WAXDECK_PUBLIC_BASE` where that is set, else with
the address you have the app open at, which may only work on your own
network. What lets somebody in is the part after the `#`. A browser never
sends that part, so it is in no proxy's log.

An invite says who joined by it, and whoever made it is told. It can be
given more time or more uses, which brings back one that ran out under
the same link, or a new link, which stops the old one. Revoking ends it
for good and deleting takes its record away. The accounts it made stay.
An invite works for as long as whoever made it is an administrator: it
stops when their account is disabled, deleted or loses the role.

**Requests to join** are off until you switch on "People can ask to
join" (the console's Server settings). Somebody without an invite can
then ask from the sign-in screen, with a line that says who they are. A
request is not an account: its name and password open nothing until an
administrator approves it under People, and what the account may do is
chosen there. Declining can carry a message, which the person reads
where they follow their request and when they try to sign in. A declined
request stays under **Declined requests** on the same page for thirty
days and can be approved in that time, though its name is free for
somebody else at once. Sending an invite to somebody who asked works
too: joining with the name and password they asked with settles their
request. No more than 20 requests wait at a time (a setting beside the
switch, 0 for any number, which never turns a single sign-on newcomer
away), and one address that asks five times within fifteen minutes has
to wait before it asks again.

**Single sign-on** gives whoever your provider signs in an account the
first time. With "Approve new single sign-on accounts" on (the console's
Server settings), somebody new becomes a request instead. Members of
`WAXDECK_OIDC_ADMIN_GROUP` never wait. With `WAXDECK_OIDC_GROUPS_CLAIM`
set, the provider says at every sign-in who is an administrator,
whatever was chosen when they were approved.

The Admin console row in the sidebar counts who is waiting, every
administrator's inbox holds one entry that counts them, and the
`join-requested` event sends each request to a phone or a chat room (see
[notifications](playlists-radio-and-integrations.md#notifications)).

## The audit log

Every administrative and destructive action is recorded: who did it,
to what, and the detail of the change - account edits, permission
changes, password resets, sign-outs everywhere, share links created
(and revoked by an administrator), playlist deletions, entity merges,
item deletions and the deletes the filesystem refused
(`items.delete.refused`, and `items.delete-files.refused` for a
delete of some of an item's files), book merges and splits and CUE
splits (`book.merge`, `book.split`, `item.split-cue`; a merge or split
that failed after some of the book went to the trash is recorded too,
with `result` `failed`, what went and what was put back), trash
operations, backups and restores, settings changes, migration runs.
Names are captured at write time, so "who deleted this playlist" has
an answer even after the playlist, or the actor, is gone. The log is
admin-only, filterable by action prefix (`playlist.` matches every
playlist action), actor, and target.

An entry says what changed, not only that something did. An account
edit (`user.update`) lists each field it changed with its value before
and after, shown in the console as `field: from -> to` rows; no
credential is ever among them, and saving what the account already holds
records nothing. A deleted account's entry (`user.delete`) says how many
playlists were handed over, how many of those became fixed lists, how
many were deleted, and how many public links ended with the account; a
deletion that stopped records what it had done first, with `failed`, the
reason, and `fixedCopyLeft` when a copy of a playlist could not be taken
back, and a later one that finds such a copy names it in
`fixedCopiesRemoved` or `fixedCopiesKept`. An approved request
(`user.approve`) records everything the account got (roles, library
access, uploads and permissions) and a declined one (`join.decline`) the
message sent with it. Somebody who joins by an invite or asks to join
(`user.join`, `join.request`) is the actor of their own entry, and the
first names the invite and the administrator who made it (`invitedBy`).
An invite's own entries (`invite.create`, `.update`, `.reissue`,
`.revoke`, `.delete`) name it by its note. Server notification target
changes (`notification-target.create`, `.update`, `.delete`) name the
kind and label, never the address or its secrets. The library switches
(`library.read-only`, `library.folder-fallback`, `library.matching`,
`library.media`, `library.profile`) name the library, and
`trash.restore` names the file that came back. A
migration that failed for good is recorded too (`migration.run` with
`failed` and the reason, web addresses cut to their host), as one that
finished is. An Organizer run and an undo of one are recorded when they
end, failed or cut short too: `organize.apply` names the run's job and
the profile it laid out by, and `organize.undo` the run it undid, each
with how many files moved, were held back and failed.

## Backups and restore

A backup always holds the two databases, and the files of whichever
libraries you choose.

**The databases** are one zip: the catalog (through its own backup
facility) and the server database, as consistent snapshots. Your
settings, accounts, playlists, play history, lyrics and artwork all live
in them, so a backup without audio is everything but the audio. What
they leave out is made again: thumbnails (`waxbin.db.thumbs`), and the
review queue's picture folders in the data directory. Losing
`candidate-covers` costs the candidates' covers, which the server
fetches again for the entries still pending, and the pictures of entries
whose files are still staged, which their rows go without until the
files land. Losing `review-covers` costs the covers approvals replaced:
reverting such an approval then leaves its cover in place. Uploads
waiting for review are not in a backup either, those an Undo took back
out of the library included.

**A library's files** are a zip of their own for each library, off until
you turn it on under Backups > What to back up, the podcast downloads
included. It takes everything in the library's folder: the audio and the
covers, lyrics and other files beside it. It leaves out what a scan
leaves out (links, the library's trash, recycle bins, snapshot and
thumbnail folders of a NAS). The zip opens with any tool, the files
under a folder named after the library.

- **A library that has not changed is not copied again.** The backup
  points at the archive it has, so a weekly schedule over a library that
  stands still costs nothing. Changed means a file more or less, or
  another size or modification time. A library that did change is
  written whole again, beside the old archive, which goes once the new
  one is there: so the disk needs room for both for a while.
- **A library that is not all there keeps its last archive.** One whose
  folder is out of reach, stands empty where the catalog knows files, or
  stops answering for ten minutes while it is copied is passed over, and
  you are told.
- **A library that lost files keeps the older archive too.** When over a
  tenth of the files that one holds are missing, as when a disk of a pool
  is gone, it stays beside the new archive and you are told, each time,
  until a later backup has the files again. Restore them from it, or
  delete it if they were removed or renamed on purpose. A file that was
  only moved is not missing, and podcast downloads, which come and go,
  are left out of this. A library whose files come and go, recordings
  say, can so end up with several older archives: the notice says how
  many and what they take. An archive you restored files from stays the
  same way while the library lacks any of them.
- **A smaller loss is not noticed**, a deleted album say, and each backup
  of a library that changed replaces its oldest copy. With one copy kept
  the album is gone from the backups the next night. Seven nightly copies
  reach a week back, and each takes the library's full size.
- **A library that got another name** in `WAXDECK_LIBRARY_ROOTS` is
  reported as missed until you choose again what to back up. The archives
  under its old name stay until you delete them.
- **Files the server cannot read are left out**, counted and named on
  the backup, which is told as incomplete. An older archive that has them
  stays until a later one does.

**The encryption keyfile is never in a backup**: an archive holding both
the database and the key would be plaintext-equivalent for stored
credentials, so keep a copy of `secret.key` elsewhere. It is one line of
text in the data directory, which under compose
`docker compose exec waxdeck cat /data/secret.key` prints.

**Where they go**: the `backups` folder of the data directory, or
`WAXDECK_BACKUP_DIR`; under compose a volume of its own, or the folder
`WAXDECK_BACKUPS` names. Put them on another disk than the libraries, or
on two you swap: each is kept to the same rules while it is in. A folder
on another disk than last time, with none of the earlier archives in it,
most likely has its drive not mounted, so a scheduled backup stops there
and tells you. Make the first backup onto a new, empty disk by hand. A
backup that is known not to fit is refused with both figures, and a
library that turns out not to fit is left out and told. 512 MiB stay
free beside a library's archive, 64 MiB beside the databases'. The
databases are copied in the data directory first, which needs room for
them too. A disk formatted as FAT32, as many USB sticks are, takes no
file over 4 GB, so no library of any size: format it as exFAT, NTFS or
ext4.

**Compression** is None, Fast, Balanced or Small, one setting for the
databases (Balanced) and one for the files (None). Audio is compressed
already: anything but None takes hours for about one percent, except on
WAV and AIFF.

Back up on demand (**Back up now**, or **Databases only** before an
upgrade) or on a schedule, which follows the same choice. One backup
runs at a time. The databases are saved first, so they are safe within
minutes whatever comes after. A running backup shows how far it is and
can be canceled. A cancel or a restart costs the archive in hand, which
starts over next time, and keeps those already written.

Retention is by kind. The newest N archives of the databases and a total
size, both unlimited unless set. Of each library's files the newest
copies, one unless set, and a total size that never takes a library's
newest. Backups that saved nothing are forgotten once a newer one did.
Archives you uploaded or put into the folder yourself, one of this
server's own that you took out and brought back too, stay until you
delete them, and one a staged restore or a file restore needs is left
alone. So does an older archive of a library that can no longer be read:
it is marked, and the backup says so. Deleting a backup keeps a
library's archive that a later backup points at; **Delete archive of
...** frees it.

Archives can be downloaded from the UI, uploaded to another server (up to
16 GiB), or copied into the backup folder by hand: one whose name starts
with `waxdeck-backup` is listed the next time the screen reads the list.
Outcomes raise the `backup-completed` and `backup-failed` server
notification events, the second also when a backup could not take
everything it was asked for, so a schedule that quietly stops producing
archives is a notification, not a surprise during a restore.

**Restore is staged, then applied at the next server start.** Staging
validates the archive and answers with the plan: whether this server's
key opens the archive's sealed credentials, and exactly which
credentials break when it does not (they are marked pending re-auth
instead of surfacing as scattered errors). At the next start the current
databases are set aside, the archive's databases move into place, and
every client's sync cursor resets cleanly. Those set aside
(`*.pre-restore-*` in the data directory) are deleted after 30 days. A
staged restore can be cancelled any time before the restart. Staging
refuses an archive this server's schema cannot open, and one whose
databases do not fit in the data directory beside the live ones. The
start refuses too, for one staged before an upgrade: it sets nothing
aside and stops with the reason, and removing `restore-staged.json` from
the data directory starts without it.

**Restore files** puts a library's files back from a backup that holds
them: those that are missing, each where it was. It asks for no restart
and touches no database, so it serves for one deleted album as well as
for a whole disk.

- A file that is there stays, whatever it holds, and nothing is deleted.
  To go back to the backup's copy of a file, move the file out of the
  library first, or delete it.
- A file that was moved or renamed since the backup counts as there. One
  that was deleted since comes back, on purpose or not. For a single
  album you can also download the archive and open it with any zip tool.
- The newest archive may lack files an older one holds, as after a disk
  of a pool died: the dialog says so. Restore from the older one too.
- It is a task you follow in Tasks. It can be canceled, and what is back
  stays. After a restart it goes on, once the library's drive and the one
  the backups are on are there: it waits for them, up to six hours. Files
  the backup could not read whole are named there and stay missing.
- After a dead disk, put the new one at the same path and restore onto
  it. Make sure it is mounted first: an empty mount point looks just
  like a new disk. Under Docker restart the container once it is, which
  goes for the backups' drive as well: one the host mounted after the
  container started is not seen before. A read-only library is refused.
- A scan follows. Podcast downloads need none, and go back into the
  podcast downloads only.

To go back to the databases too, stage them first, restart, then restore
the files: the backup is still listed after the restart.

**Restoring onto a new host**, step by step:

1. Set `WAXDECK_SECRET_KEY` to the text of the old server's
   `secret.key`, start the server and set up an account: the restore
   brings the old ones back. Under compose the key goes into `.env`, and
   so does `WAXDECK_BACKUPS`, a folder of the host's that `WAXDECK_UID`
   can write to: the volume it stands for otherwise is hard to copy
   into. `docker compose up -d` takes up a changed `.env`, a restart
   alone does not. Without the old key everything restores except sealed
   credentials (app passwords, scrobbling connections, private feed
   logins, notification target configurations, the Last.fm secret),
   which need re-entering.
2. Copy the archives into the backup folder, or upload the databases'
   (**Import archive** in Backups, up to 16 GiB a file).
3. Stage the restore of the databases and restart.
4. Put the libraries' files back with Restore files. A library's archive
   can go into a library of another name.

The catalog alone can be restored live with the CLI:
`waxbin restore --force <backup.db>` runs through the server's socket
as a maintenance hand-off, during which catalog reads and writes answer
`catalog-maintenance`. The server then maps every account to the
restored catalog's users, rebuilds its library roots and asks every
client to re-mirror. The server database stays as it is, so health
issues and podcast subscriptions naming items or shows the restored
catalog lacks linger until the next health sweep or an unsubscribe, and
a library new to the server takes the default matching mode.

## Upgrades that reset the catalog

Before 1.0 the catalog's schema baseline is edited in place rather
than migrated, so an upgrade whose release notes say the baseline
moved is one your existing catalog cannot be opened with. The server
refuses to start rather than failing later on whichever write first
reaches a column that is not there.

The cure is `WAXDECK_RESET_CATALOG=true` (or `-reset-catalog`), set
once for that upgrade and removed afterwards. Two things make it safe
to set and worth removing:

- **It fires only on the refusal.** The server probes the catalog's
  baseline fingerprint and resets only when that is what refused the
  open. A healthy catalog starts normally with the flag on, and a
  catalog that is broken for some other reason is still refused rather
  than discarded.
- **The old catalog is set aside, not deleted.** It is renamed to a
  timestamped `<catalog>.stale-<ts>.bak` beside itself, WAL and shm
  included, so a reset you did not mean is recoverable by renaming the
  files back under the older server.

Leave it set and you have armed the same reset for the next refusal -
including the one a version *rollback* produces, since a fingerprint
that moved back looks the same from here as one that moved forward.
That reset would be silent and automatic. Set it for the upgrade,
restart, take it out.

With the compose stack that is four steps: add
`WAXDECK_RESET_CATALOG=true` to `deploy/.env`, run `make up` (it
rebuilds both images; the server sets the old catalog aside, builds a
new one and rescans, and the streaming sidecar starts once the server
answers healthy), then delete the line and run
`make up` again so the server is recreated without it. A bare binary
takes the flag for one start: `WAXDECK_RESET_CATALOG=true waxdeck ...`
or `-reset-catalog`. A catalog reset alone needs no `make reset`,
which would drop the accounts as well.

What a reset discards is everything the catalog holds that is not on
disk: play positions, ratings, stars, playlists, curation edits, kind
locks, podcast subscriptions, and trash. Media files are untouched, and
the startup scan re-indexes them. A book part's other encoding in its
own codec (a book sent again at another bit rate) pairs again when it
stands beside its part under the same name but for a copy mark in a
managed library, as a re-send or the Organizer leaves it. One kept
elsewhere, or in a library that is no longer managed, comes back as a
second part at its place, so delete those on the book's Details sheet
(each row's delete, or **Delete other encodings** for two or more)
before such an upgrade.
Accounts live in WaxDeck's own database and carry over, each given a
user in the new catalog at startup. Library roots added at runtime
rather than through configuration are the part startup will not put
back. The reset says so three times: a WARN in the server log and a
`catalog.reset` entry in the audit log, both naming the roots to add
again, and a `catalog-reset` notification to every administrator that
counts them (it can reach a chat service, so it leaves the folders to
the audit log). A root named in `WAXDECK_LIBRARY_ROOTS` comes back as
Mixed unless `WAXDECK_AUDIOBOOK_ROOTS` names it, so an audiobook folder
that was a Books library is added again as one, in the console or by
naming it there.

Things worth knowing before you take the upgrade this note is
attached to:

- **Before you upgrade, write out what your files still owe.** What was
  corrected with **Write tags to files** off, or while a library was
  read-only, is in the old catalog alone, and the new one is made from
  the files. Make a read-only library writable, then run the fix of
  **File tags out of sync with the catalog** on the Library health screen.
  What it writes comes back with the first scan: titles, credits, genres
  and ids. It leaves album covers, the sort names of albums and artists,
  and lyrics, so save those again in their own editors with writing on.
  Some things no file holds and nothing brings back: chapters typed for an
  audiobook, locks, merges, an album's medium, a release group's type and
  a picture chosen for an artist.
- **Before you upgrade, take out what you want to keep.** Each user
  exports their playlists, a static one with **Export M3U** and a smart
  one with **Export as NSP**, which keeps the rules NSP can carry and
  names the rest first, and their podcast subscriptions
  (**Export OPML**), to bring back through **Import playlist** and
  **Import OPML** once the new catalog has scanned. A rule on Year
  comes back on Original year, which is what NSP means by it. Note down your
  organize profiles, and save a genre tree you changed: what
  `GET /api/v1/admin/genre-tree` answers goes back as it is with a
  `PUT`. Decide every entry waiting in the review queue, and discard the
  uploads you do not want: an upload or a download not yet imported
  waits in the data directory's `staging` folder. Empty the trash, or
  restore what you want from it: a file left there stays in its
  library's `.waxbin-trash` folder, which the new catalog neither lists
  nor empties. Clear each device's downloads (**Manage downloads**,
  **Clear all**): the new catalog numbers every item afresh, so nothing
  a device downloaded carries over, and the old copies are not reclaimed
  on their own (afterwards, **Forget this server...** on the app's
  server address screen drops them).
- **The server database starts over.** The baseline of `waxdeck.db`
  moved, and it has no reset flag: the server stops with `db: this
  database was created by a different pre-release schema baseline` until
  the file is deleted, with its `-wal` and `-shm`. Under compose, with
  the stack down (`make down`):

  ```sh
  docker run --rm -v waxdeck_waxdeck-data:/data debian:bookworm-slim \
    sh -c 'rm -f /data/waxdeck.db*'
  ```

  Everything the server keeps outside the catalog goes with it: the
  accounts, settings, sessions, app passwords, Last.fm and ListenBrainz
  connections, share links, listening history, audiobook bookmarks,
  podcast subscriptions, radio stations and the songs saved from them,
  the sources of synced playlists, the review queue, notification
  targets, organize profiles, the genre tree, and the names given to
  libraries in the console, which go by their folder's name again.
  Create the administrator again. What the catalog holds for a person
  (stars, ratings, play positions, private playlists) stays with the old
  account and reaches no new one. Media files and `secret.key` are
  untouched.

  A managed library laid out by a profile of your own falls back to the
  built-in layout: an import is filed that way, and an organize pass
  moves what is there to it. Before either, save the profile again
  (**New profile** on the Organize files screen) and choose it on the
  Libraries screen.
- **A catalog from before its own baseline moved resets as well.** Start
  once with `WAXDECK_RESET_CATALOG=true`, as above. Under compose put it
  in `deploy/.env`, run `make up`, remove the line and run `make up`
  again. The flag does nothing to a catalog that is current. The old
  catalog is set aside as `<catalog>.stale-<ts>.bak`.
- **Every client starts over.** Sign in again, make new app passwords
  for Subsonic and gpodder apps, and download again what you want
  offline.
- **Analysis starts again.** Loudness and fingerprints come back as
  the analyze schedule passes over the library (or a
  run started with `POST /api/v1/library/analyze`), and the similarity
  behind instant mixes as the background analysis reaches each track.
- **Backups taken before the upgrade do not restore.** A byte copy of
  the old catalog hits the same refusal the reset exists for, and
  staging a WaxDeck backup archive from before the upgrade is refused
  for the same reason. Restore either under the version it was taken
  with. Those in the backup folder stay listed, as imported ones. A
  compose stack from before it had a `/backups` volume left them in
  `/data/backups` of the data volume, where nothing lists them: copy the
  ones you want into the new folder and delete the rest.
- **Rebuild the `waxbin` CLI from the new pin.** Its socket protocol is
  29, and a CLI built before the upgrade does not connect.
- **Some albums come back as one, some elsewhere.** Songs by "A" and by
  "A feat. B" in one folder are one album under A, where they used to be
  two. An album whose files carry the compilation flag and no album
  artist is under Various Artists, a best-of by one artist included: give
  it an album artist to have it under theirs. An album in two folders
  stays two until you organize it or merge it.
- **Explicit songs are hidden where explicit content is off.** The
  account switch covers songs now, by what their files say or what you
  mark in the metadata editor, and not podcasts alone. A tag rule on
  `ITUNESADVISORY`, which used to do this for music, can no longer be
  saved.
- **A custom provider is sent `catalogNumbers`.** The list takes the
  place of `catalogNumber`, since a release can have several. Change a
  provider of your own that reads it.

## Catalog check and repair

The catalog keeps some values derived from its own records: the search
index, the artist, genre and release-group totals, sort keys and the
sort spellings albums, release groups and artists take from their
tracks, book lengths and ISBN keys, album and release years, each
album's artist, label, barcode, catalog number, country and medium,
original release dates, each track's composers, covers read from files,
and playlist positions.
**Catalog check**, at the end of the Health screen (administrators
only), compares each with a fresh count and lists what disagrees (for
the search index, the items it has no entry for and the entries with no
item), beside the unused rows a repair deletes (images and thumbnails
nothing uses, tag records nothing can reach, audiobook part assignments
to items that are no longer books). A scan recounts the totals it
touches by its end, so a check during one lists those as still to
recount rather than as out of step. **Repair** asks first,
then queues a `catalog-repair` task you follow in Tasks: it recomputes
what the check counts, deletes artists, albums, release groups, genres
and series left with no items (once a repair at least a day earlier
found them so), deletes the unused rows, rebuilds the search index
(stale entries included), and checks again. Its row says what it
rewrote and how the catalog read after, and the audit log records it as
`catalog.repair`. One runs at a time, and it holds the catalog's write
lock while it writes, so edits and scans wait for it. It shares its
worker with health fixes, which can run as long, so one waits for the
other, while other tasks go on beside them. A run may take up to six
hours on a large catalog. One cut short for a reason that may pass (an
error, its time running out, the server stopping) is followed by
another that picks up after the last step it finished, three attempts
in all; one a maintenance hand-off cuts short waits it out and starts
over. A step the catalog refuses, or a third failed attempt, ends the
repair as failed. The task's summary lists the steps each run finished.
It writes no file in your libraries,
so it runs on a read-only server too. The artist, album and release
group sort keys a repair moves order what devices list and reach
devices no other way, so when a repair that moved one ends, every
device re-mirrors the catalog once: at once if it is connected,
otherwise when it next syncs. The book lengths a repair rewrites reach
devices as ordinary updates and re-mirror nothing. A catalog the
server built fresh reads consistent and stays so, which makes a repair
rarely needed: after an upgrade that kept the catalog, or after
something other than the server wrote to it. The same check and repair
are `GET /api/v1/admin/catalog/consistency` and
`POST /api/v1/admin/catalog/repair`.

## Scheduled jobs

Five schedules, each a five-field cron expression in server-local
time: **scan** (a full library scan), **backup**, **prune** (event
log, replay-guard stamps, audit history, ended playback sessions),
**analyze** (the audio-decoding loudness and fingerprint pass), and
**enrich** (the metadata enrichment pass, capped at 2000 targets a
night). Prune ships enabled at 03:30 nightly and enrich at 03:45; the
rest ship disabled until configured. Each schedule shows its last run,
last error, and next firing time.

The catalog keeps MusicBrainz's answers, and the Cover Art Archive's
records of which release each group's cover came from, in a cache
inside the catalog file.
`GET /admin/enrichment-cache` reports what it holds, by provider and
endpoint, and `POST /admin/enrichment-cache/prune` drops entries by age
or down to a byte budget. A pruned answer costs one request the next
time its target is asked about, never a catalog value; the Cover Art
Archive's group records are kept, since losing one costs a cover
download. The space is freed inside the catalog file, and a vacuum
returns it to the filesystem.

## Enrichment

**Enrichment** in the console gathers everything about where artwork,
lyrics and details come from. It says first whether a pass can do
anything at all (with no MusicBrainz contact and no provider configured
and switched on, none can) and whether one is running, then how much of
the library is covered: lyrics count the tracks holding them, whatever
supplied them, with the ones looked up and found to have none beside
that. A pass started from here can fill only
what is missing, ask again about everything, or walk only the phases
you pick, asking again about everything they reach; only the phases
this server can run are offered.

**Sources** lists the providers in the order they are asked, the
catalog's built-ins among them. Each can be moved up or down and
switched off, and **Save order** keeps the change without a restart. A
pass already running keeps the order it started with, and a source
switched back on is not asked about what a pass settled while it was off
until a run forces its phases or, for a miss, the retry window passes.
Switching off the MusicBrainz entry
leaves out its genres only; the identity lookups still run.

**Last run** shows what the newest finished pass looked up and what some
source answered, walk by walk, how many lookups a failing source left
owed for the next pass, how many MusicBrainz gave no answer to, which no
walk counts and a later pass asks, and which phases stopped early because
every source serving them failed three times in a row, and with tag
write-back on, how many files a read-only library kept unwritten and
how many files wait on an album or release-group id, which goes on
every member file in one pass or none.
**Response cache**
holds the census and prune described under scheduled jobs.

## The trash

Deletions go to the catalog's reversible trash - a same-volume
`.waxbin-trash` directory the scanner skips. The admin trash surface
lists every trashed file with where it lived and the library it came
from, restores files back into the catalog (re-scanned and
un-archived), and empties the trash permanently, reporting the space
reclaimed and how many entries read-only libraries kept. Deleting
items - from an item's page, a track's or a book's menu, or a whole
album from its overflow - previews what will be deleted (each file by
its place in its library, the covers, lyrics and other files named for
it that go with it, and the bytes) before anything moves. A cover or
lyrics file that another file of the same name still uses stays, and
goes with the last of them. A delete that leaves a folder in a managed
library holding only covers, notes and other companions removes the
folder with them, and the preview lists each such folder and what goes
with it: a trash delete keeps them in the trash, a permanent delete
removes them for good. An in-place library keeps its companions, and
their folder. A move the library's folder refuses (its permissions, or
a read-only mount) is reported, never recorded as done: the file stays,
a delete that moved nothing is refused and audited as refused, and one
that moved some files says how many stayed and why. A file whose move
or removal went through while its catalog record failed is said as
such: deleted though still listed, or in the trash, which the catalog
settles when it next opens. The tracks a cue sheet cuts from
one file share it, so they are deleted together or not at all: one
alone is refused, and the app offers the tracks asked for together with
every other track their file holds.
The files a book merge, a book split or a CUE split replaces go to the
trash under that tool's reason (`book-merge`, `book-split`,
`cue-split`). A merge or split takes the files it was queued with and
nothing else; one that cannot finish puts back what its trash took.

A file holding the same audio as one already cataloged, or another
encoding of its recording, does not become an item of its own: the
scan attaches it to that item as a copy, and the item's Details sheet
lists its files with each copy marked. A copy can be deleted there on
its own, leaving the item on its file, and two or more files that are
other encodings go together with **Delete other encodings**. A book's
sheet always lists its files, each with its place in the book (its part,
and its disc where the parts are numbered by disc) and its encoding (the
codec, and the bit rate or the bit depth and sample rate). A book
holding two or more files of its own can delete each of them one at a
time, which is how a book that holds a part twice loses the extra file.
Deleting the item's own file when it has a copy gives the copy its place.
Deleting a whole item takes its copies too, except one in a read-only
library or in a library the deleting account cannot see, which stays
and keeps the item.

## Upload oversight

Uploaded and acquired files stage under the data directory, never in
a library root, until a review decision imports them; staged bytes
live on the data volume and are not part of backups. The uploads screen
lists an uploader's own sessions; administrators see every account's,
with who owns each. Any unfinished or undecided session can be deleted
there, freeing its staged bytes and discarding its pending or skipped
review entry, except one whose review entry already landed part of its
unit, which stays until that entry is decided (its Discard drops what is
still staged). A file that already entered the library is deleted in the
library instead, like
any other item, and it stopped counting against the pending upload
limit the moment it was imported. A file that arrives whole but does
not read as audio, or does not match the checksum its client declared,
ends its session on the spot, so it never holds a place in the limit.
Staging never needs manual sweeping: stalled
transfers and staged files nobody decides on are reclaimed a week
after the session opened, their pending or skipped review entries
discarded with them (a partly landed unit's are kept for its
decision). Files that an Undo or a Revert took back out of the library
are never reclaimed, since staging then holds the only copy: they stay
until somebody decides on them or discards them. Granting upload rights
and setting quotas is covered above, and the upload flow itself,
grouping, and the review pipeline are in the
[curation guide](curation-and-metadata.md).

Three bounds apply whatever the per-account quota says, and none of
them is configurable: one upload may declare at most 16 GiB, one
request may carry at most 32 MiB of it, and a session is refused with
`storage-full` when the staging volume cannot hold what it declared
alongside what the transfers already running were promised, keeping
512 MiB spare for the databases and the backup archive that is written
beside them. A session's unwritten bytes stop being counted an hour
after it opened, so a transfer somebody abandoned reserves the volume
for an hour rather than for the retention window. That bound is the
server's disk rather than anybody's allowance, so it is yours: free
space on the data volume, or decide what is staged.

Opening a session, sealing one, opening or finalizing a batch and
starting an acquisition are paced per account - a burst of 600
refilling at 60 a second, which no real transfer approaches. Sending
bytes and abandoning a session are deliberately not: a transfer is
many chunks, so pacing those would be a throughput ceiling rather than
a pace, and pacing the discard would stop a client releasing the very
staging its failures reserved.

## Read-only mode

For media mounted read-only on principle: per library, or server-wide
(the console's Server settings). The per-library flag lives in the
catalog, which enforces it file by file, so `waxbin library set <pid>
--read-only` from the CLI does the same as the console's switch and
shows there as soon as it lands. A read-only library refuses uploads,
deletion (a quality upgrade's included), restoring or purging its trash
entries, and the file tools with the `read-only` error code, while
playback, browsing, and per-user state (stars, progress, playlists)
keep working.

Writes that reach many libraries go on and leave the read-only ones
alone: the enrichment pass writes no tags into their files (counted,
and written by the first pass after the flag clears), an album, release
group or artist edit writes back everywhere else and reports each
refused file, organizing and the health fixes that write files (paths
off the template, tags lagging the catalog) leave them where they are,
counted apart, and emptying the trash, by hand or by the retention
sweep, keeps their entries. The server-wide flag refuses all of these;
a fix already running when the server goes read-only skips what it has
not reached. The podcast download tree needs a writable root: while the
server is read-only, episode fetches and download removal are refused,
and the fetch queue and download retention wait for the flag to clear.

While the server-wide switch is on, every signed-in account's app shows
a banner saying so, and a refused write answers "the server is in
read-only mode". Turning the switch on or off reaches apps that are
already open without a reload.

## Naming untagged files from folders

An in-place library can name a track that carries no artist, album
artist or album at all from its folders: the grandparent folder as the
artist and the parent as the album, less a trailing ` (YYYY)`. It is a
per-library switch in the Libraries table ("Name from folders"), off
by default since a folder layout is a guess a tag is not; it needs a
file two folders down and never applies to a book. A managed library
has no such switch: its folders are the catalog's own rendering. Files
scanned from then on take it; files already scanned take it on a
rescan with "Re-read unchanged files". Files carrying only sort tags
(`sonm`, `soar`, `soal`) are named from those on their own, with a
`sort_name_fallback` diagnostic saying so.

## Adding a library at runtime

The console's Libraries section lists every root with its path, what it
holds, how many items the catalog has under it, the organize profile a
managed root is laid out by, its read-only flag, and its matching mode
(automatic, ask me, or leave alone). Under its name a row says when the
server's configuration names it, when its folder was out of reach at the
newest scan or watcher look (its items stay listed and play once it is
back), and, for a
managed library while neither it nor the server is read-only, when the
server cannot write to its folder. The server checks that when it
starts, when the library is added (here or with the `waxbin` CLI), when
its read-only flag or the server's is lifted, every half hour, and as
soon as a write into a library's folder is refused, so a folder whose
ownership was fixed by hand reads writable again within half an hour.
Adding one there creates a library root without restarting the server:
the path is validated (absolute, an existing folder the server can read
and list, answering within 15 seconds, writable by the server when the
library is managed and the server is not read-only, not overlapping an
existing root, the inbox, or the podcast download dir, as typed or
through a link), cataloged, and
scanned in the background. A path that is a symlink, or runs through
one, is stored as typed and scanned as the folder the link reaches, so
repointing the link later moves the library with it. Links inside a
library are not followed: a scan counts them, and its row says how many
it left out.
**Folder mounted later** registers a path whose folder is not there yet,
such as a drive that is mounted after the server starts: its scans
report it unreachable until the folder appears, and once it does the
library watcher (when on) finds it within a minute, scans it and
watches it, and the streaming engine is offered it again.
Browsing and downloading its files work as soon as the scan indexes
them. The catalog keeps the root with its managed policy and the server
keeps its name, so after a restart it is still watched, still an upload
target, and still named as it was. A root added with the `waxbin` CLI
shows up as soon as the catalog reports it, named after its directory,
and the streaming engine is taught it the same way as one added here.
The library name doubles as the streaming engine's root name, so it also
has to be free there - including the podcast root name, which the engine
mounts but the library list never shows. The engine takes no root name
holding `:`, so a library named that way browses, downloads and plays
its originals directly but never streams through the engine, and its
create says so.

What a library holds can be changed later from its row's **Holds**
choice, which asks first and then scans the library to apply it. Onto
**Books** an ordinary scan turns its audio files into books. Onto
**Music** or **Mixed** the scan re-reads every file, which takes longer:
in Music a book its parts' tags do not make is read as tracks again,
while in Mixed a book whose parts already make one keeps them. Items
whose kind was set by hand, or by an upload, keep it. That scan runs
to its end and cannot be canceled. When another catalog job is running
the change waits for a rescan, which the message says (with **Re-read
unchanged files** on, unless the move was onto
Books). A root named in `WAXDECK_AUDIOBOOK_ROOTS` is always Books and
cannot be changed here.

The compose stack mounts two libraries: `music` (`WAXDECK_MUSIC`),
registered as Mixed, and `books` (`WAXDECK_AUDIOBOOKS`), declared Books.
A folder added in the console instead has to be inside a volume both
containers mount.

Streaming needs the engine to mount the same root, which it can learn at
runtime. Point both sides at one JSON config file - `WAXDECK_FLOW_CONFIG`
for the server, `WAXFLOW_CONFIG` for the engine - and creating a library
rewrites the file's `roots` array and asks the engine to reconcile. A
server that finds no file at startup writes one with its configured
roots, and a configured root an existing file does not list is added the
same way when the server starts. While the engine
is not answering (still starting, or stopped), a library created or
removed changes the file at once, and the reload follows once it
answers: nothing the server writes there can keep the engine from
starting. A reload the engine answers
without the root just written means it reads another file; the
create's streaming warning then names the path. Under
compose the file lives in the `waxflow` volume both containers mount,
which is also why both run as the same user; it holds roots only, and
`WAXFLOW_API_KEYS` stays an environment variable the engine reapplies on
every reload.

Two limits are worth knowing. The engine advertises whether it reloads
at all (`delivery.rootsReload`), and it only does so when its roots come
from a config file - pinning them with `WAXFLOW_ROOTS` disables the
endpoint, since that variable is read once at process start. And a
runtime-added root only streams if its path is already inside a volume
the engine mounts; the reload reconciles names and paths, it cannot
mount a filesystem. A path the engine cannot open (or finds empty) does
not fail the reload: the engine keeps the root, asks players to retry
streams from it, and mounts it by itself within seconds of the folder
opening, with no restart. The library is created and keeps browsing and
downloading either way; when the engine could not open a new library's
folder, that reason comes back on the create response, stays on the
Libraries screen until the next one, and is recorded on the
`library.create` audit entry. A new library on a folder that is still
empty gets no such note.

A library whose folder goes away after it was mounted (a folder renamed
or deleted, a drive unplugged together with its mount point) stays in
the config and no longer stops the engine from starting: it starts, the
other libraries stream as before, and the missing one's streams answer
retries until the folder is back and the engine mounts it. Originals
keep playing meanwhile. Remove the library to take the folder out of the
config.

## Removing a library

A library added in the console, or with the `waxbin` CLI, is removed
from its row's menu: **Remove library** asks for the library's name
typed back, then runs as a job you can follow in Tasks. Its files stay
on disk. An item with a copy in another library carries on from that
copy; an item with no other copy is archived with its play state and
playlist entries, and comes back when the folder is added again and
scanned, a book made one by its kind lock alone coming back as that
book. The library's trash entries go, their files staying in its
trash folder. Once the job has taken the library out of the catalog, the
server drops the library's name, the grants naming it, from accounts and
from invites, and its matching settings, and records the removal as
`library.remove` in the audit log with what it let go of; whoever
started it is told whether the library went. Backups stop taking its
files, and take them again once you add a library of its name, as when
you move one to another disk. A job stopped before then
leaves the library, its name, grants and mount in place, though the
files of the batches it got through were let go of: when there were
any, the server scans the library as it follows the job's end, which
takes them back (a job a restart cut short is left to the startup scan
when `WAXDECK_SCAN_ON_START` runs one, and with another catalog job
running then, the library's next scan takes them back), and removing it
again finishes the job. The streaming engine's config file
stops naming the folder, so the engine never starts from it again; an
engine that reloads its roots from that file (see the limits above)
lets go of it at once, or once it is back when it is not reachable then,
and one that does not reload serves it until it restarts. When the
engine refuses that reload, or the config file cannot be written, the
audit entry's `streamingWarning` says why; a file the server could not
write is written at its next start, or when the engine comes back.

A library removed with the `waxbin` CLI while the server was stopped is
cleaned up at the next start: its name, the grants naming it, its
matching settings and the streaming engine's mount go, and the log says
so. A library that took its name in another folder meanwhile is mounted
from its own folder. The audit log has no entry for it, since the server
did not run that removal.

A library listed in `WAXDECK_LIBRARY_ROOTS` cannot be removed here:
every start registers it again. Take it out of the configuration and
restart, then remove it; it keeps its name meanwhile. The podcast
library follows the podcast download folder and is never removed.

## Marking gone files missing

A scan that finds a library's folder empty where the catalog knows
files, or reads fewer than half of the files it knows there, marks
nothing missing: an unmounted volume or a share answering in part looks
the same, and the row says the folder is empty or how many files it kept
listed. When those files were deleted on purpose, **Mark gone files
missing** in the library's row menu (offered only then) asks for the
library's name typed back and scans that one library, marking missing
every file it does not find (`POST /api/v1/libraries/{pid}/reconcile`).
A drive that is only unmounted wants mounting and a rescan instead.
Under Docker, a volume the host mounted after the container started is
seen once the container restarts, so restart it rather than marking
anything missing. Marked items keep their ids, and one whose file a
later scan finds again is back. The scan runs as a job you can follow
in Tasks, is refused while another catalog job runs, and is recorded as
`library.reconcile` in the audit log with the count and reason the row
showed. The server's log line for an empty folder names this menu item,
not the `waxbin` command line WaxBin's own line suggests.

## Manual files in the library folders

Dropping files into a library root by hand - a copy over the network, an
rsync, a beets import - is a supported intake path, not something to
clean up after. Roots are in-place by default: WaxDeck catalogs what it
finds where it finds it and never moves a file it did not place. Only
roots named in `WAXDECK_MANAGED_ROOTS` (or created as managed in the
console) receive uploads and organizer moves.

Discovery is live. The server watches the library roots
(`WAXDECK_LIBRARY_WATCH`, on by default) and scans a folder once its
contents have been event-quiet for ten seconds, so a multi-file album
copy arrives whole instead of one file at a time. Change events speed
discovery up; they are not what it rests on. On Linux a watch is armed
per folder, and a very large library can exhaust the kernel's inotify
budget, in which case the log says which library root could not be
watched whole and the sysctl to raise. The watcher tries that root again
after a minute, ten minutes and an hour, then every hour with no end,
and the timed rescan covers what it misses meanwhile, each root being
tried on its own schedule. On macOS and the BSDs each watched folder
holds a file descriptor open, and the watcher takes at most three
quarters of the open-file limit. A root whose watch runs the process out
of descriptors anyway, on any system, is tried again after a minute, ten
minutes and an hour, and then the log says its live events stay off
until the server restarts, the timed rescan covering it. On Windows one
watch covers a root whole, so folders inside it can still be renamed
while it runs. Network mounts (NFS, SMB, 9p) rarely deliver change
events at all. What events miss, the watcher's timed rescan covers: it
rescans each library whole `WAXDECK_LIBRARY_RESCAN_MINUTES` (30 by
default) after its last whole scan, whatever ran it, so a network mount
needs no scan schedule of its own, and `0` turns it off. Its scans are
the ordinary incremental kind that fast-path unchanged files. A library
is also scanned once its watch is armed (at a start, one the start scan
did not reach or, with the start scan off, one the last scan found
standing empty or unreadable or one new at this start, and when it is
added or its folder is back) and after filesystem events were lost. A
library new at a start is a folder newly named in
`WAXDECK_LIBRARY_ROOTS`, or any library after a catalog reset. With the
start scan off, a library lists at a restart by what the last scan job
(the start scan, a rescan from the libraries screen, a scheduled scan)
found, so one that went empty while the server was down, or that only
the watcher found empty, lists reachable until a scan finds it empty.
A library whose folder is out of reach, or stands empty where the
catalog knows files, is asked nothing until the watcher finds it back,
which it looks for every half minute, and is then caught up. A volume
mounted onto the folder is found that way. Under Docker a volume the
host mounts later is not seen inside a bind mount until the container
restarts, whose start scan reads it, or with that off the watcher's
first catch-up of a library a scan found empty. When a rescan from the
libraries screen or a scheduled scan finds the folder empty first, the
timed rescan still scans it once. After the start scan finds it empty,
the watcher's catch-up scans it once instead. A library a scan found
empty or unreadable lists so until a scan reaches its files again: a
rescan from the libraries screen, any file change inside the folder, or
a scheduled scan does. The scans step aside for a change someone makes
to a library's files (a delete, an organize, a kind change, an upload)
and are tried again within half a minute of it. A manual or scheduled
scan still holds the catalog until it ends, and such a change made
during one is still turned away as busy.

Scans, imports and the live watcher pass over the litter operating
systems and file servers leave in a folder: names starting `._` (macOS
resource forks), `.DS_Store`, `Thumbs.db`, `desktop.ini`, `Icon` with a
carriage return, `.AppleDouble`, and the `@eaDir`, `@__thumb` and
`.@__thumb` folders of Synology and QNAP. They also pass over the system
folders a volume or share keeps: recycle bins (`#recycle`, `@recycle`,
`$RECYCLE.BIN`, `.Trash`, `.Trash-<uid>`), snapshots (`#snapshot`,
`@Recently-Snapshot`, `.snapshot`, `.zfs`), sync tools' replaced files
and volume housekeeping. They are never cataloged, and a write to one
wakes no rescan.

Dropped files are cataloged as-is immediately; browsing and playback
never wait on identification. What a file becomes follows its library's
declared type, chosen when the library is added in the console and
changeable later from the Libraries table. In a Books library a scan
makes every audio file a book. In a Music or Mixed library it classifies
each file by its own tags (see
[Audiobooks](podcasts-and-audiobooks.md#how-a-file-becomes-a-book)).
The declared type also routes managed placement to type-specific roots.
Whether identification then runs is the per-library
matching mode on the Libraries screen - the intake flag for manual
files: **automatic** opens album-unit review entries and applies
confident matches itself, **ask me** holds every unit for review, and
**leave alone** skips identification entirely, which is the right
setting for a collection curated by beets or Picard. Under automatic,
a one-file unit still queues unless the library's singles auto-apply
switch - in the review queue's matching menu - is on.

## Transcoding limits

Transcode sessions are limited at the media proxy, where the server
knows the user: a server-wide concurrent cap, a per-account cap
(administrators exempt), and a default bitrate ceiling for accounts
without their own. Direct-played originals never count. An over-limit
stream answers `transcode-limited` (HTTP 429); the streaming engine's
own admission control remains the hard backstop, and its refusal reaches
the client as the same `transcode-limited`. A client that pins the
format the file is already in counts as a direct play too: nothing is
transcoded, so nothing is charged. Pinning any other format, asking for
one on a track carved out of a larger file, turning voice boost on, a
Subsonic client starting an original part way in (`timeOffset`), or any
Subsonic stream of a book in parts (one slot for the whole book) is a
real encode and takes a slot.

A queue playing gaplessly or crossfaded - on a cast speaker, or in a
browser - is a rendering the engine holds open, and it counts
too. One slot per listener rather than one per rendering: a queue edit
mints a replacement while the one playing is still being fetched, and
charging both would refuse the edit's own music. The slot is taken when
a timeline is minted, so a listener over the cap is told before anything
plays, and given back when the client says it stopped - a browser tab
closing says so on its way out. The idle sweep is the backstop for the
client that could not: every timeline of theirs unfetched for a minute.
Resuming a paused listen takes it again on the next fragment, which can
be refused in turn - the player says so rather than falling back, since
the ordinary path sits under the same cap. The admin console's activity
line counts it with the rest and says how many of its sessions are
gapless queues, and the info tip beside it says how they are counted.

The Android and desktop apps get a capped, voice-boosted or carved
stream as one item's HLS rendering they seek anywhere in, rather than as
a live encode, and it rides the same slot: the first fetch takes it when
the listener holds none, a quiet minute across all their renderings
gives it back, and the next fetch takes it again or is refused with
`transcode-limited`. Every fetch reads the account's bitrate ceiling
again, as a live stream's does: a lossy rendering above a ceiling
lowered meanwhile answers `stream-stale`, and the app asks again and is
handed one under the new ceiling, while a lossless one plays out. A
rendered queue keeps the rendering it was minted with until its next
mint. A browser plays the live encode.

A per-account bitrate ceiling applies to a rendered queue too: with one
set, the queue is rendered in a lossy format at the ceiling's rate even
when the player asks for lossless first, the same way a single track is
capped. What a player asks for says what it can decode, not what it is
allowed.

## Transfer limits

Server settings has three limits on how fast files move, in Mbit/s. An
empty field is no limit, which is how each starts out. A change holds at
once, for what is already running too.

- **Upload to all listeners** is what goes out altogether. Downloads
  wait their turn under it: the apps' offline downloads, the Subsonic
  `download` verb, a share link's downloads and backup archives.
  Playback counts toward it and is never slowed, so downloads make room
  while anyone listens. Listening that takes the whole limit, or more,
  leaves them a trickle until it stops. Pages and artwork do not count.
- **Upload to each listener** is what one account's downloads get
  together, on all its devices. **Download speed limit** on an account
  replaces it for that account; to free one account from it, give it a
  high number. Administrators are exempt from both, though not from the
  limit on everyone together. A share link's downloads count against the
  account that made the link.
- **Server downloads** is what the server itself fetches: downloads from
  a URL, playlist sync and YouTube shows. Only the audio is held to it,
  not the pages it reads first, and a long video under a low limit takes
  as long as it needs. Episodes of RSS podcasts are not held to it, but
  the server fetches one episode at a time, so they wait while one of a
  YouTube show comes in.

The server does not tell the home network from the internet: both count
toward these limits, and downloads on both are held to them.

Each phone or desktop can also hold itself back: **Download speed** in
its own Settings > Downloads and storage, from 1 to 25 Mbit/s for all its
downloads together. The server keeps to the lowest limit over a
download. However long one takes, it goes on by itself once a server or a
connection that was away is back, though Android may have it start the
file it was on again.

A Subsonic app that fills its offline cache by streaming rather than with
the `download` verb is playing, as far as the server can tell, and is not
held to any of these.

## Prometheus metrics

Set `WAXDECK_METRICS_TOKEN` to enable `GET /metrics` (Prometheus text
format), authenticated by that bearer token; without the token the
endpoint stays disabled. Metrics cover Go runtime health, accounts and
sessions, requests to join, listen sessions, active background
tasks, outbox depths, in-flight transcode sessions, and how many of
those are gapless queues.

```yaml
scrape_configs:
  - job_name: waxdeck
    authorization: { credentials: <token> }
    static_configs: [{ targets: ["waxdeck:4420"] }]
```

## Moving in from another server

The migration assistant (Admin console > Import from another server)
pulls listening state from a running server and matches it onto your
library through the same identifier-first resolve ladder the rest of
WaxDeck uses (MusicBrainz IDs, then fingerprints, then descriptive
metadata):

- **Navidrome / any Subsonic server** - starred songs, ratings, play
  counts, and bookmark positions, over the server's own Subsonic API.
- **Audiobookshelf** - book progress and finished flags, over its
  REST API with an API token.
- **Jellyfin** - favourites, play counts, last-played times and resume
  positions, over its REST API with either a login or a server API key
  (a key names nobody, so the username still says whose state to read).
- **Last.fm** - scrobble history and loved tracks, read from a public
  account with this server's own Last.fm API key. Set that under
  Settings > Integrations, Scrobbling, first; the import says so when it
  is missing.
- **ListenBrainz** - listens and loved recordings, from
  listenbrainz.org or a compatible server. A user token is optional and
  only widens what the service answers with.
- **Spotify** - the account data export Spotify hands over on request.
  Upload the zip on the import screen; the server reads the music
  streaming history and the saved tracks out of it, ignores the podcast
  and audiobook siblings, and deletes the file once the import has read
  it (a staged export that is never used is swept after a day).
- **Podcast apps** - subscriptions migrate via OPML import on the
  podcasts screen (Pocket Casts, AntennaPod, and friends all export
  it).

An import lands on the account you name, which defaults to your own.
That is how the rest of the household moves without anybody handing
over their password: one administrator holds the old server's
credentials and imports each person's listening onto their own login.

Last.fm, ListenBrainz and Spotify record a time per play, so their
history lands at the times it happened. The sources that report only a
play count are spread backwards a week apart instead, which keeps
charts from stacking a decade of listening on one day. Either way the
listen sessions carry deterministic ids, so re-running an import never
double-counts, and nothing imported is forwarded to a connected
scrobbler - the history has usually been scrobbled once already.

A dry run matches and reports without writing anything; the finished
task's summary shows what matched, what did not, and what was written.
Its listens are the plays that counted, the number Stats will show: a
stream skipped after a moment keeps its time and is not one. An entry
matches only what the account it lands on may see: one the library holds
only in libraries that account is not granted, or behind its content
settings, is counted as hidden from the account rather than unmatched.
An entry naming a recording the account can see more than once, with
nothing in it to tell the copies apart, lands on the present copy with
the lowest id, and the summary counts it as a tie. Credentials for the
source server are used for the run and sealed at rest.

## Catalog jobs and tasks

The tasks screen shows background work: file tooling, acquisitions,
migration imports (with their reports), health fixes, catalog repairs,
and, for an administrator, the catalog's own jobs (scans, analysis, enrichment,
organize runs and their undos, unfolds, library removals, emptying the
trash)
with their progress and, once they end, what they did. A running job is
listed however many newer ones came after it; finished jobs that answer
their own request (an upload's imports and their undoing, deletes,
restores, trash purges) are left out, and only the 20 newest finished
jobs are shown. A job on
one target, such as an enrichment of one item or the watcher's scan of
one library, is listed by that target's name only while it runs, except
a kind change, an organize undo and a library removal, which stay listed
once they end; only its starter hears of it while it runs (the watcher's
scans notify nobody). Task and job progress streams live over the
WebSocket channel; `GET /api/v1/tools/tasks/{id}/events` serves a task's
lifecycle as server-sent events for anything that prefers a plain HTTP
stream. The number beside Tasks in the sidebar counts what is queued or
running: your own tasks, or for an administrator everyone's and the
running catalog jobs.

An administrator can cancel a running scan, analysis or enrichment pass,
whoever or whatever started it (an administrator, the schedule, the
startup scan, a health fix, the `waxbin` command line): its row
has a stop control, which asks first. A canceled job reads Canceling
while it winds down and Stopped once it ends, or Done when it finished
first. It keeps what it did before it stopped (the files it scanned or
analyzed, the lookups it stored). An ordinary run's next pass carries
on from there; a forced one (a rescan that reads every file again, an
enrichment that asks again) is not resumed, so start it again to finish
it. A cancel somebody asked for files no notification for anyone, the
job's starter included, except a health fix: it still files its notice,
which says its pass was canceled and what its re-check found. A job the
server's shutdown stopped still tells its starter, as does one the
command line canceled. Stopping the server cancels a command line's
running job, which keeps what it did. Every other job runs
to its end: a kind change, a library removal, an unfold, an organize
run or its undo, the rescan a library's media change starts (stopped
part way, it would leave files in the old class), marking a library's
gone files missing, the per-request jobs (an upload's imports and their
undoing, deletes, restores, emptying the trash, purges), and a scan or
enrichment run inside other work, such as a single item's enrichment or the watcher's
scan of a folder, which ends with that work
(`POST /api/v1/jobs/{pid}/cancel` answers these with `conflict`).

A task that has not finished has a stop control too, for its owner and
for an administrator. A queued task, or one waiting to try again, is
canceled at once; a running one reads Canceling while it winds down and
then Canceled, or Done when it finished first. What a cancel keeps
depends on the task: an acquisition or a playlist sync keeps the review
entries it already opened; a genre normalize, a health fix, a catalog
repair and a migration import stop between items and keep what they
did, which their summary counts; a book merge or split, or a CUE split,
removes what it made when canceled before it starts moving library
files, and from then on cannot be canceled: it finishes, or puts things
back, on its own. The stop control asks first only for an acquisition
or a playlist sync that has already finished an item, saying those
entries stay in the review queue; any other task cancels at once. A
canceled task files no notification
(`POST /api/v1/tools/tasks/{id}/cancel`).

A book merge or split, or a CUE split, waiting out a passing failure
reads Waiting rather than running: why (the catalog busy, a library
read-only, a folder that refuses the server, the streaming engine
unreachable or unable to open a library's folder, as an unmounted drive
leaves it), what would end it where that takes somebody, and when it
tries next. Once a merge's or split's originals are in the trash, its
row says the book's files are there until it finishes; the next try is
said as a time of day, and once it comes, that the task is trying again.
One parked after its last three runs ended with the server reads Needs
attention, with why and where each file it made or moved is (a long
account folds to its first lines, and can be selected to copy out).
Parked counts as failed: dismissing it, clearing finished tasks and the
prune take it as they take any failed task, and until one does, the book
or rip it held takes no other merge or split. Clearing a merge or split
whose new files still wait hidden settles them first - removed with
every original in place, otherwise given their names for the next scan -
and the audit log records which; one whose folder will not let them be
named or removed stays, saying so and holding its book, until it does.
Clear finished says how many it kept that way, and the prune tries such
a task again each night without recording it again.

A finished scan counts files (added, updated, copies, which joined an
item as a copy, and errored) and the items it marked missing, and says
when it could not read an entry or reach a library's folder (a drive
that is not mounted, say), when it found a folder empty where the
catalog knows files ("folder empty"), and how many known files it did
not find and kept listed ("N kept though not found", for a folder it
reached), since none of these shows in those counts. [Marking gone
files missing](#marking-gone-files-missing) says what to do about the
kept ones. A scan of several libraries lists each one's files and
copies under it.

A kind change (**Treat as audiobook** or **Treat as music**) runs as a
job on its first item and says how many items changed and how many
folded into another, plus the files it could not write when write-back
was on. Its dialog follows it and opens the result; anyone who may edit
that item can read the finished job, so an uploader follows their own.

Whoever started a scan, an analysis, an enrichment pass, a health fix,
a kind change, an unfold, an organize run or an undo of one (an
`organize-undo` job) or a library removal gets a notification when it
ends, saying what it did or why it failed (a job cut off by the
server stopping says so), even when the server restarted in between.
A book merge or split, or a CUE split, that fails or is parked tells
whoever started it the same way, saying why and where its files are.
An organize run and its undo
answer the request that started them once the job ends. Emptying the
trash runs inside the request that started it: its starter hears of
success, and a failure is answered on the request. Work the server
started on its own schedule notifies nobody.

A finished task is a receipt, and receipts pile up on an account that
never opens this screen. The scheduled prune clears terminal rows past
`taskRetentionDays` (the console's Server settings); the default is 30
days, and 0 keeps them indefinitely. The same window ends the
Organizer's journal, so an organize run older than it can no longer be
undone. Only terminal rows go - a task still running or still waiting to
be claimed is work in progress whatever its age - and the setting is
re-read on every pass, so a change takes effect at the next run rather
than at the next restart. Clearing by hand still works and is
unaffected: a row's dismiss, or **Clear finished**, which clears your
own finished tasks. An administrator's list shows every account's, so
there the control is a menu of two sweeps - your own, or everyone's,
which asks first and takes the reports other accounts have not read
(`POST /api/v1/tools/tasks/clear-finished` with `scope` `mine`, the
default, or `all`, which is administrators only). Running and queued
tasks stay either way. On the Tasks screen either sweep makes a second
call, `POST /api/v1/jobs/clear-finished`, which hides the
administrator's own finished library jobs, for that administrator only;
`POST /api/v1/tools/tasks/clear-finished` alone hides no catalog jobs. A
finished library job's row has its own dismiss too, which hides that one
job for that administrator only (`POST /api/v1/jobs/{pid}/clear`). The
jobs themselves stay, and the prune never touches them.
