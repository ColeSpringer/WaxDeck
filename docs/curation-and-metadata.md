# Curation and metadata

WaxDeck is a metadata completer as much as a player. This page covers
the matching review queue, uploads, the metadata editor, the health
dashboard, duplicates and upgrades, the file organizer, and the
audiobook and CUE tooling.

## Matching and the review queue

WaxDeck identifies music against MusicBrainz the way beets does, not
the way a lookup box does: files group into album units (tags first,
directories for untagged files, disc folders folded in), candidate
releases arrive by tagged MusicBrainz ids, acoustic fingerprints, and
text search, every candidate is scored by weighted field distances
over an optimal track assignment, and the unit is decided as a whole.
A unit never half applies.

Files reach the pipeline four ways: an upload, a URL acquisition, a
rematch pressed on an item, and a scan. A rematch takes the album's
songs that are in the library, and waits in the queue for whoever
pressed it, whatever the library's matching mode, though in one set to
**Leave alone** nothing is searched for it. One pressed by an uploader
rather than an administrator opens an entry of their own, holding only
the tracks their uploads brought in. A scan is what covers
files dropped into a library root by hand: the server watches its roots
and scans a dropped directory seconds after it goes quiet (on a network
mount without change events, its timed rescan of the library finds it
instead), and a
background pass follows the catalog's change log and opens an album-unit
entry for what a scan added, waiting for the scan to settle first so an
album arrives whole rather than one entry per file indexed so far. It watches from the
moment the feature lands rather than sweeping up what was already there,
so an upgrade does not drop an existing library into the queue; a
library set to **Leave alone** in the console (matching mode `off`) is
never touched at all.

Confident matches apply themselves and appear in the queue as
auto-applied, with a revert button. One that could not be applied waits
with the rest, and its entry says why. So does one that would change a
field somebody locked: no match applies itself over that. What a
decision could not do (a
file whose tags were not written, a cover that could not be fetched)
stays on its entry under **What this decision could not do**, for a
match that applied itself too, which for an upload or a download also
leaves its uploader an unread notification. Everything else waits for
review,
where an entry lists the names it can be filed under as rows: the
ranked candidates, then the name suggested for a download where it
differs from the one the track carries, then the tags as delivered. A
switch under the rows marks the entry an unofficial release. A
candidate row shows the release's cover, a match percentage and its
edition facts: a release MusicBrainz lists as
a bootleg or promotional says so first, then come its year,
MusicBrainz's own comment, label, catalog number, country, format as
MusicBrainz names it ("2xCD") and track count, with the barcode under
them, so two editions of one album can be told apart. A track carved
from a CUE rip has no fingerprint of its own and
goes by its tags and length. A trimmed track's is its whole file's and
is looked up by that file's length, while releases are compared with
the trimmed one. Where fingerprints point at a release
group, identification reads the editions in it (up to a hundred to a
paced request, fewer where they are long, and up to ten requests) so
that the right edition can rank among the five candidates
an entry keeps, and among editions that score alike the one the files
are already tagged with ranks first and an official release ranks
ahead of the others.

A candidate whose album the library has says so under its name: **In
your library** for that very release, **Another edition is in your
library**, or **Album in your library, edition unknown** where the album
names no release, and beside the counts how many of the entry's tracks
that album has already. It is read off the library each time the entry
is, so an approval, an undo or a deletion elsewhere shows at once, and
it speaks only of albums the reader may see, in a library the files can
land in. A release the library holds is offered even where no search
lists it, up to two beside the five, and is the one picked first
wherever it fits the files as well as the best does, unless the files
name another release or are an album that matches another whole.
Where it fits less well, a video cut of a song against the album's say,
it stands right under the best. So the
songs of an album that arrive one by one keep to the edition the
first was approved to, in a bulk approval as well.

Picking a row previews it in
a side-by-side table of current against proposed track metadata, the
values it would change standing out from those it keeps and each track's
number given out of its disc's total, and the
table's heading carries an "Unofficial" tag while the switch is on.
Under the rows, **Search for something else** searches again for a typed
artist and album, and for a single file a title. It asks MusicBrainz
anew rather than reading the answers it keeps for a week, so a release
somebody just added there is found. The button stays busy until the
search ends, and a line under it says what was asked, what came of it,
the same candidates as before included, and when. A decided entry shows the row
it was decided with, picked and read-only, and the switch where it was
marked unofficial.

The percentage reflects what the unit asked for: an album rip is
charged for every release track it is missing, while a single file
(one acquired video, one uploaded track) is scored on its own evidence
and the rest of the release is shown as context, not counted against
it. It rounds down, so only an identical match reads 100%. The
picked candidate shows what the score is made of as labelled bars
(Artist, Album, Year, and Track or Tracks by how many files the unit
holds), and the line under its edition facts opens with counts: the
release's tracks no file matched, where the score counts them ("2 tracks
missing"), and the files the release has no track for ("1 extra
file"). A download's
upload date only says the recording existed by then: a release dated
later is charged for the gap, and one dated that year or earlier is
not compared on year at all, which keeps an original ahead of a later
reissue without charging it for an upload made years after its
release. Decisions:

- **Approve** applies the picked row. A candidate, the ranked best or
  the library's own release unless another is picked, is written into the files' tags, and the
  applied fields are locked so a rescan cannot undo the acceptance (a
  lock of this kind keeps nobody from editing the field, see below).
  Beside the names and numbers each track takes its disc's track total,
  the disc total, the disc's title and its medium (CD, DVD-Video) where
  it has them, and an ISRC where
  the track has none. A release MusicBrainz has no date for is shown with
  the year its group first came out, and leaves the tracks their own
  year, taking back one an earlier approval wrote. The album takes the
  release's barcode, label, catalog number and country, several
  labels or catalog numbers joined with a semicolon, and the release
  group its type. All but the
  type go into the files. An album's medium is what its tracks say, each
  once in disc order, unless somebody typed one for the album. Songs that
  joined an album with tracks of its own have no say in it. An album's
  field, a disc title or a track's medium
  somebody typed or locked stays, and one the release has nothing for
  keeps what it held, unless an earlier approval wrote it: a rematch that
  corrects a wrong approval takes the wrong release's barcode away with
  it, and brings back what the files said before where the right release
  is silent. The release's labels and catalog numbers take the place of
  all a file names. An approval marks tracks as part of a
  compilation only where the release is credited to Various Artists, so
  one artist's greatest hits stay that artist's; a mark the files bring
  stays. The release and
  release group ids go into the files too, locked as the fields are,
  also where the nightly pass had matched the album to that release
  before, and so does the recording
  id, unless another track in the library already holds it - a
  download of a song the library has as a CD rip, say: written into
  the download's file, it would make the next scan merge the two, so
  it stays in the catalog and the decision says so. A release that
  lists one recording twice writes it into the first of the two
  tracks' files alone, for the same reason.

  An approved album keeps its songs whatever another program writes into
  their files afterwards. A file that then names another release is listed
  in Library health as out of sync, and the fix there writes the approved
  release's ID over it. Where the other release is the right one, match
  the album again or give it that ID in its form. To tag the files by
  hand, Revert the approval first.

  Where an album of the same library holds the release already, the
  tracks join it, whatever folder they lie in, and stay on it when the
  files are read again or moved. An upload's or a download's files go
  into the album's folder. They take the title, album artist and
  year its own tracks state. The release's ids go into their files where
  the album's own files name them, and so does what an approval or
  somebody gave the album, such as a label, but nothing that only its
  files say. The album keeps its own fields, locks and
  cover, and those of the release's it lacks are filled in, in WaxDeck
  alone: an approval writes no file but its entry's own, and those of
  songs approved to the same release before. What is filled in so belongs
  to the album's release ID: it needs no MusicBrainz contact, no file is
  listed in Library health for it, and it goes when the album is given
  another ID or none. Where every other track of the album was approved to
  the release too, the album takes its fields as one of the entry's own
  does, the files included. The album a track came from
  keeps its star and its cover for the day the approval is taken back.
  With no track left on it its Home tile is the joined album's until
  then, and the joined album has the star and the rating of each account
  that had given it none. An album with no tracks is not listed among
  the favourites.

  The tracks stay an album of their own where that album has one of the
  songs already, and the decision names the song: delete one of the two
  and press **Rematch** to join them. A song whose file is gone from disk
  does not count. A second copy in the album's own folder is on the
  album all the same, as an album is told by its names and folder, and
  the decision says which song it then has twice. Tracks stay apart as
  well where the album is in another library. Tracks of one entry that
  lie in several folders are one album. An album or release group shared
  with tracks that are not approved to the release, and that names none
  or another one, takes neither the ids nor the fields, and the decision
  says so of an album. Songs of one folder approved one by one so get the
  release with the last of them.

  An approval also gives the tracks the release's cover (its front, else
  its release group's, else a cover provider's) where an item has none,
  a download's thumbnail, or an earlier approval's cover. The release's
  own front also replaces a provider's cover found by name or by release
  group, a looser match, and another release's. A cover someone set or
  locked, on the track or on its album, and a file's own art stay. The
  approval waits for no
  cover. The small one the queue drew shows at once, and the full-sized
  one is fetched right after and written into the files, locked. While a
  source does not answer, the next best cover stands in, the entry says
  that the cover is still on its way and which source is asked again
  when, and the server keeps asking for seven days, restarts included,
  at most six hours apart. The files are written once, with the cover
  that ends the wait. A cover you set by hand meanwhile stays and ends
  it. An item that gets no cover is named on the entry, and a
  notification says so.

  The release's genres and credits follow the same way: a track without
  a genre takes up to three, the ones MusicBrainz has the most votes for
  on the song, the release and its group, or on the release's artists
  where those have none, and a track without a composer, lyricist,
  writer, arranger, conductor, producer or remixer
  takes those MusicBrainz names. What a track has already stays, but for
  the genre a source gave it, and the credits MusicBrainz did, under an
  earlier match to another recording, and so does a genre or credit
  somebody emptied and locked. The release's artist ids go onto the
  artists the tracks credit, as
  performers and
  as album artist, wherever such an artist holds no id of its own, or
  only the one the nightly pass found by the name, which can be somebody
  else's of that name. An id out of the files, one somebody typed or
  locked and one an earlier approval gave are never replaced. An id goes
  into the files where
  these tracks are all the library has of the artist. Of one with other
  tracks it stays in WaxDeck, and Library health lists no file for it.
  An artist who has an id from an earlier approval is another matter:
  these tracks' files take it with the artist's name, and no other file
  is written. They keep it after a Revert where they credit that artist
  still.
  An artist the approval renames, because these tracks were its only
  ones, first gives up the id it held under its old name, one an earlier
  approval gave it included, unless someone set or locked it, and takes
  the release's. Where the two are one id, the name only spelled another
  way, its picture stays. A track marked unofficial loses the mark, unless
  MusicBrainz lists the approved release as a bootleg.
- **The suggested name**, a row offered for a single song downloaded
  as music whose own tags do not read it already, files the track under
  the artist and title parsed from its
  source title, field by field replaced by what the reviewer last
  searched for (typed text not yet searched is no part of it), and its
  detail line says which of the two it came from. Approved, it is
  written onto the track as the reviewer's own edit, and the row and
  the table show what the track will read.
- **As delivered**, the last row, files the tracks with the tags they
  carry and identifies nothing: on a download that offers a suggested
  name it reads as the track itself does. A downloaded music track
  still without an album gets the "<Title> - Single" album described
  under acquiring from a URL. Where every file is already in the
  library no row can be picked, and **Add as another copy** adds them.
- **Unofficial release**, the switch, adds a locked `RELEASESTATUS`
  custom tag to what the picked name files, written into the files too:
  edits, remixes, mixes and personal recordings that no label released
  have no canonical release, and marking them says so. It goes with the
  suggested name or the tags as delivered: turned on over a release, it
  moves the pick to the suggested name, or to the tags as delivered
  where none is offered, and back when it is turned off again. Picking a
  release turns it off. Unofficial
  content is excluded from match retries, health penalties
  and every unscoped enrichment pass (the nightly one, an
  administrator's and a health fix's), and a fetch for the item alone
  fills nothing. It stays browsable by the tag and remains fully
  hand-editable. Files that arrive already tagged with a `bootleg`
  release status are treated the same way.
- **Skip** sets the entry aside without touching anything. **Reopen**
  brings it back to pending with its candidates and search, and an
  entry skipped while it was being identified is searched again. An
  upload's or a download's entry reopens while its staged files are
  still there: once the server reclaims them, or the upload is
  deleted, the skipped entry reads Discarded. Files a Revert put back
  in staging are not reclaimed.
- **Discard**, on an upload's or a download's entry, asks first, with
  the number of files it deletes, then deletes its
  staged files and closes the entry. Files a decision that stopped
  partway had already moved into the library stay there, and the
  discard says how many still are. Files a Revert took out of the library
  are discarded only by an account with the Delete permission, and the
  button is not there for any other.
- **Revert** undoes an approval, or a decision that filed the tracks
  under the suggested name or marked them unofficial: each field it
  wrote that nobody changed since reads as before it, in the files as
  well, the recording id included, with the locks the fields had. A
  value somebody changed, cleared or locked after the approval stays, in
  the files too, such as a corrected title or a renamed album, and goes
  along with a song that returns to an album of its own. Where the
  tracks are an album of their own and no other track has joined it
  since, the release ids go back too, and so do the other fields of the
  album and its release group. What the album was filled in with from
  that release since goes with its id. A MusicBrainz id in the files
  that is not one, such as two joined with a semicolon, is not put back.
  Decisions over the same tracks are reverted newest first: while a later
  approval, suggested name or unofficial mark stands over any of an
  entry's tracks, its Revert changes nothing and asks to revert the later
  one first. Each then gives back what the tracks read before it. A song
  that shares the release's album with others comes off it, whichever of
  them began it, with the release's ids and fields out of its file, and
  goes back to the album it was on. The others stay, and so does what
  the approval filled in on their album, since it is that release's and
  goes with its ID. An album title or album artist those others state
  too came with the album and goes with it. A song whose own names and
  folder are that album's stays on it, which the Revert says. Revert
  puts back the cover the approval replaced, or removes one it added,
  however late it came, with the late genres and credits, and nothing
  still awaited comes any more. One you pinned since stays. A star or a
  rating the joined album took along goes off it again, unless that
  account changed it since. A song still
  on the album the approval put it on keeps a cover you set for that
  album since. It takes off an artist id the approval gave wherever no
  other track credits that artist. Where it took the place of one the
  nightly pass had found, that one comes back, with other tracks or
  without, unless another approval or another track's own file says the
  same as this one did. An artist the approval renamed is the
  one it was, with its name, its star and the id it held under that
  name, attributed and locked as it was, whatever id somebody gave the
  release's artist since. What the nightly pass had found for an artist
  comes back to whoever has the name again: the id it had guessed, where
  they have none, and the picture, where they have no other by then. The
  other names the pass knew them by come with its next run. A file names
  every label, catalog number and
  artist it named before, with the MusicBrainz ids it listed for those
  artists. The sort names of the title and the album come back with
  them, and the artist's where the library has no other tracks of the
  artist. Beside songs by the artist alone, one with a guest is then
  sorted as they are. The sort name of an album artist
  (`ALBUMARTISTSORT`) stays out of a file the approval gave another album
  artist, and so does that of an artist with other tracks. One somebody
  set since stays. What the files say of the album is theirs again, so a later
  retag changes the album, and what the nightly pass had found by its
  release ID comes back with that. Where a decision of another entry
  stopped part way over the same tracks, Revert and any decision but
  Skip and Discard first take back what it left, and that entry waits as
  before. A track deleted, then brought back by a later upload or
  download whose decision wrote it as its own (an approval, the
  suggested name or the unofficial mark), is that decision's alone:
  Revert on an earlier entry leaves it as it is, and an earlier rematch
  left with nothing else to undo has no Revert. A later decision for
  the tags as delivered, unmarked, or a download that declined
  identification, leaves the track it brought back as it came back, so
  the earlier rematch still reverts it.
  Reverts of entries the matcher applied at its own threshold feed a
  calibration statistic the API answers (`GET /review/stats`), so trust
  in auto-apply is measured, not asserted; an accept-the-best-match
  apply, which also reads auto-applied, does not count.

  The entry goes back to the queue with its candidates, and nothing but
  a person decides it from then on. What became of its songs goes by
  where the files were:

  - **Files an upload or a download brought in** leave the library and
    wait in staging again, with the tags they were delivered with (and
    the id of an artist the library still has other songs of). That
    goes for any decision, **as delivered** included. Revert on the
    entry's page asks first, since others may be listening to the songs
    by then. Approved again, to the right release this time, it is the
    same song, with its plays, its stars and its places in playlists.
    Edits, lyrics and covers somebody gave it in between are not kept.
    Where the same recording came in again meanwhile and brought the
    song back, the song is that entry's: this one's file joins it, and it
    keeps its details. A rematch still waiting over the song cannot be
    approved while the song is out of the library, nor can one over a
    deleted song. **Skip** closes it.
    The files wait for as long as it takes: only a decision or a discard
    ends that. What you kept beside the last song of a folder, such as a
    booklet, goes along and comes back with it.
  - **Files the library held already**, a rematch's or a scan's, stay
    where they are. One kept **as delivered** can be taken back too,
    though it changed nothing.

  A file that cannot leave stays in the library, the Undo names it, and
  the next decision applies to it there: one kept as delivered that
  another program changed since the last scan, or one that plays the
  tracks of its own cue sheet. Where none could leave, the entry stays
  decided and says why: the songs were deleted since, the library has to
  be scanned first, another job is moving files (press Retry), or the
  library is read-only. What else could not be put back is said too, such as a
  file that could not be written or a song that has become an audiobook
  since. Taking back a rematch while its library is read-only leaves
  the release's values in the files for good, so make the library
  writable first.

Revert and Reopen are an administrator's, and an uploader's on their
own entry where they made the decision themselves or it applied
itself. The confirmation of a decision offers **Undo** wherever the
decided entry can be reverted or reopened, and says so where a later
decision has to be reverted first: a decided entry leaves the
list and the screen at once, so that is where it is taken back. The
confirmation of a bulk decision takes back those of its entries that can
be, and says how many cannot. An
Undo says that it is at work, which for an album's files can be a while,
and then that the entry is back in the queue, and whether its files left
the library.

An uploaded or downloaded entry whose files are not yet in the library
says what it imports as, Music or Audiobook, and the reviewer can switch
it before deciding: it imports as the medium chosen, which becomes the
entry's own, so a decision retried after it stopped partway finishes
under it. The switch offers only the media the entry's library takes,
and is left out when that is only the entry's own; once any of the
unit's files has landed, the unit keeps the medium they landed as. An
audiobook is offered no candidate and no suggested name (a MusicBrainz
release is music): its one row, the tags as delivered, is picked from
the start, and **Approve** imports it as a book.

A match applied on its own writes the files the same way. A file in a
read-only library keeps its tags, which the health rule for tags out of
sync lists as owed, while the unit's other files are written; a unit
with no file that may be written changes only the catalog. A file that
cannot be written leaves the decision standing and is named in its
warnings.

The suggested-name and as-delivered rows show the picture the entry's
own files carry, which is what the tracks show once filed that way, and so
does the entry's row in the queue. While the files are staged it is
read once, when the entry opens: the cover the catalog would file the
unit with, taken from the files' own pictures (an album's first track
with a real cover, else its first with a download's stand-in picture,
and a book's first part with a picture, starting from its primary
part), and kept as a small rendition until the files land. Files with
no picture that join an album or book the library holds show that
one's cover instead, to a caller who can open it. After they land it
is the first filed item's cover, or the held book's for parts that
joined one, where that is the item's own, its album's or its release
group's (an artist's photo or a genre's picture is not the unit's). No
outside service is asked for it. A unit with no picture shows a glyph,
and so does a candidate whose cover has not arrived.

Candidate covers come from the Cover Art Archive, fetched by the server
in the background while matching is on, so that they are there when
someone opens the entry. One worker asks for one cover at a time,
through the same client radio artwork and approvals use, at its pace
of one request every 1.1 seconds: first the entries people have just
opened, then those an identification just named, then every other
pending entry, newest first. For each candidate it asks for
the release's front, and for the release group's where the release has
none. The release data identification already read says whether the
archive holds a front for the release, so a release without one costs
no request and goes straight to its group. Each cover is fetched once
per release and kept, as fetched beside a small rendition for the rows,
in the data directory's `candidate-covers` folder, where every entry
and every search naming the release finds it again, across restarts. A
release the archive has no front for is remembered as well, and asked
about again only when an identification names it a day or more later.
The folder holds at most 128 MiB of covers, about 2,000: at that cap
the worker stops fetching in the background, rather than evict a cover
a pending entry shows, until covers no pending entry names any more
have aged out, while an entry a person opens is still fetched,
displacing the covers named least recently. A cover no pending entry
has named for a day is dropped, so a Reopen or a search again within
the day costs no request. When the
archive fails three times in a row, the worker leaves it alone for a
while (see When a source does not answer), and a cover that has failed
three times is passed over until an identification names it again. A
folder that takes nothing, as on a full disk, has it wait five minutes
and counts against no cover. Once every cover an entry's
candidates name is stored, known to be missing or passed over, the
server tells the entry's readers, and an open entry reads itself again
and shows them, keeping the row picked. An approval takes the release's
cover from that folder where the worker has fetched it. The full-sized
covers approvals wait for are fetched by the same worker, after those of
the entries people have open and ahead of everything else, one request
for all the tracks of a release.

The queue works from the keyboard, though never while a text field has
focus. `j` and `k`, or the arrow keys, move down and up the list, and
with an entry open beside it they open the next or previous entry in
its place, so the keys always act on the entry on screen. `a` approves,
`s` skips and `u` files as an unofficial release. On the open entry
`a` and `s` are the buttons they stand for, `a` applying the picked row
and saying why while Approve is unavailable, and `u` is Approve with
the unofficial switch on: under the entry's own name picked, or, with a
release or nothing picked, under the suggested name where one is
offered. On a row of the list `u` does the same with nothing picked,
and `a` approves
the candidate the row names, and answers in words instead where the entry is still
being identified, is an audiobook or has no candidate. A row with
possible duplicates opens instead of taking `a` or `u`, and one whose
album has the song already instead of taking `a`, so the decision
is made where they show. `1` to `9` pick a row of the open entry, `e`
opens the row under the cursor, `x` checks it for a bulk decision,
Ctrl+A or Cmd+A checks every loaded row while selecting, and Escape
leaves select mode or closes the open entry. An entry on a page of its
own takes `a`, `s`, `u` and `1` to `9` the same way. Checked entries take
**Approve**, **Keep as delivered** or **Skip** together, a bulk approve
taking for each entry the candidate its row names as its turn comes. What a bulk decision cannot settle is
left for its own screen and counted by reason: an entry switched to another
medium than its own, and for an approve an audiobook, an entry with
possible duplicates, one whose album has the song already, one still
being identified and one with no candidate. Entries whose decision failed stay checked. The sidebar's
review row counts the entries waiting for the account, up to "99+",
and shows nothing when none is.

Per-library matching modes: `auto` (the default), `review` (nothing
applies itself), and `off` for libraries the engine must never touch.
The podcast library takes none: its episodes come from their feeds.
Under `auto`, one-file units still queue for review by default: a lone
track picking among near-tied releases (the album, its deluxe, every
compilation carrying the recording) is the kind of wrong-release risk
a person should accept deliberately. A per-library "auto-apply
confident singles" switch - beside the matching mode in the review
queue's menu - opts in, and even then a single applies itself only at
a stricter confidence than albums, never to a recording titled as
another cut than the file (a live take, a remix, a demo, an edit, a
clean or 8D cut, or another take or part such as "(Take 2)", that only
one of them names; a bonus track, album version, explicit or original
mix note, or a title that only continues the other's words, is no cut
there), and never while a session, a re-recording or another track at
about its length could be the file instead, as accepting the best match
(below) judges that. An upload or URL acquisition follows the library
picked under **Library**, which both sheets offer where several could
take the files: it picks whose settings apply, not where the files go.
With none picked it follows the one library that could hold the music,
and among several the most careful of them: `review` where any of them
is, `off` only where all are, and singles apply themselves only where
every one has the switch on.

An upload or acquisition can also ask to **accept the best match** (a
second switch under Identify in both sheets, seeded from an account
preference that is off by default). Its entry then takes its top
candidate without waiting when that candidate is close enough and
clearly ahead of any candidate naming a different recording; a closer
candidate on the same recording is only another edition of it. A
single file titled "Artist - Title", as a download under a channel's
name often is, is scored (its percentages included) and judged on the
artist and title it splits into, upload and remaster notes dropped but
anything marking another cut kept (a clean edit, 8D audio, a live
take). The search itself, derived or typed, asks for the song alone (a
live take is catalogued under the song's own title, and a remix is
listed with it) and, in the same request, for the title as named,
which ranks a remix or a live take named so ahead of the song's other
recordings, however many those are; what the title names then picks
among the recordings found. A guest credit is set aside when titles
are compared, and nothing after it is: a best titled as another cut
than the download (a live take, a demo, a clean edit, a bonus track,
album version, explicit or original mix note that only one of them
names, or a title one of them only continues, such as "Part II" or
"(Take 2)") waits however alike the two titles read. Every recording
the search listed counts against the best, not only the releases it
fetched; a search that counted more recordings than it lists, the last
listed matching as well as the best, leaves it waiting, since one past
the list could be closer. This reaches past the singles switch and a
library in `review`, never past `off`, a typed search, a possible
duplicate, or a release whose album in the library has the song already.
The distance it must be within is the same for every unit size, so an
album
the library's own `auto` mode would apply can still
wait under accept-best in a `review` library. Otherwise the entry
waits as usual and says why: the best was too far, another recording
was too close or could not be ruled out, or nothing was found. Such an
apply reads auto-applied but stays out of the calibration statistic,
which measures only the matcher's own threshold.

Matching needs the network. MusicBrainz lookups are paced to their
etiquette (one request per second) and cached; AcoustID fingerprint
evidence requires an API key (`WAXDECK_ACOUSTID_KEY`) and the
`fpcalc` binary, and matching degrades gracefully to tag and search
evidence without them or with a key AcoustID rejects (logged once as a
warning). `WAXDECK_MATCHING=false` disables the engine
entirely. A request a busy service refuses (429 or 503) is asked again
after the wait it names, up to four more times, unless the caller's
time would run out first. A lookup that still fails in a way a later
try can cure (refused as busy, timed out, unreachable or failing on the
service's side) while other evidence found candidates leaves the
identification incomplete: nothing is applied and it is tried again later, up to five
attempts, the last of which keeps what was found for review, with
accepting the best match withheld as unable to rule another recording
out.

Entries are identified one at a time: what somebody is waiting on (an
upload, a download, a rematch, a typed search, a reopened entry) goes
ahead of what a scan found. An entry's row in the queue reads
**Waiting to identify**, **Identifying** or **Lookup failed, it will be
tried again**. An attempt's lookups get five minutes, and a failed
attempt is tried again after one, two, four and then eight minutes, five
attempts in all. While MusicBrainz is away, entries wait for it instead
and keep their attempts, for up to two hours (see [When a source does
not answer](#when-a-source-does-not-answer)). An entry whose every
attempt failed reads **Could not identify**, which is not the same as
finding no match:
**Search again** starts it over, and candidates an earlier search found
stay.

## Uploads

Users with upload rights (an admin grant, with an optional per-user
pending upload limit) can push audio from any client: uploads are chunked and
resumable, carry a required media type label (music or audiobook;
podcasts are added by subscribing to a feed), and stage outside the
library until a review decision imports them. The label is also what
the imported file becomes: an audiobook upload is cataloged as a book
and a music upload as a track, whatever its tags say, and later scans
keep that kind. Items a user's own uploads bring into the library stay
editable by that user afterward: the full-depth editor's item-scoped
operations accept the uploader as well as administrators. The
identify pipeline runs on every completed upload, so a well-tagged
file usually arrives with its candidates already scored. Duplicate
warnings (the same audio, the same recording by its MusicBrainz id or
acoustically, or a matching name) inform the decision instead of
blocking it, and name the item only to someone who can see it. Importing
a file whose audio the library holds adds it to that item as another
copy: it changes nothing about the item and gives the uploader no right
to edit it, and the same goes for a further part of a book the library
already has. Uploading or downloading again the audio of an item
deleted since can bring that item back, with its plays and stars. A
decision by an administrator, or by the uploader whose upload first
brought it in (an automatic one is the uploader's), takes it as the
entry's own: an approval, the suggested name and the unofficial
mark write it as they would a new item, over the locks it came back
with, while the tags as delivered, unmarked, and a submission that
declines identification,
leave it as it came back, an earlier rematch of it still revertible.
Anyone else's decision leaves it as it was. A unit that duplicates something waits for a decision
even where matching applies on its own. A submission that declines
identification is imported as it arrived (once another catalog job
holding the library ends, a restart in between included), unless it
duplicates something or its
library takes no writes, when it waits for a decision too. The uploads
screen shows
what the account currently has waiting at the top of the session list.
The limit caps what may sit in staging awaiting a decision, so
importing an upload frees the room it held. Files a Revert puts back in
review do not take it up again.

Files reach the flow three ways: a file picker on every platform, a
folder picker on every platform WaxDeck builds for - the web build,
the Linux and Windows desktops, and Android, where folder access is
the system tree picker (SAF) - and drag-and-drop onto the library or
uploads screen on web and desktop. A picked folder is walked
recursively and its shape rides along, so disc subfolders survive to
the grouping step. Web and Android transfers read their file handles
in windows, so picking a multi-hundred-megabyte album never loads it
into memory.

Uploading says what the files are before it asks anything else. Opened
from the music or Books section, the dialog states the kind in its title
("Upload 12 files as an audiobook") and does not ask it; opened from
anywhere else (home, Past uploads, a drop) it asks Music or Audiobook,
preselected as Audiobook when any file is an `.m4b`, and as Music for
one file or loose files. Several files from a folder with no `.m4b`
could as well be an album as a book, so the dialog opens with neither
chosen and uploads once one is. The choice is the person's to change.

Uploading several files at once asks a grouping question so an album
folder does not flood the review queue with per-file entries, worded
for the kind. For music: **Auto-detect** (the default) clusters files
into album units by their tags and relative folders - disc subfolders
like `CD1` fold into one release - **One album** reviews everything
as a single release, and **Separate tracks** opens one entry per
file. For an audiobook: **One book in N parts** reviews everything
as one book, **Auto-detect** groups files that name their album by
their tags; those naming none gather into one book per folder where
any of them there is a numbered part (disc and part subfolders such as
`CD1` and `Part 2` fold into their parent, and files from no folder
share one), and any other file, an `.m4b` always, is a book of its
own; **Separate books** opens one entry per file. Whichever the kind,
a unit's files are ordered by the disc number they carry, then by the
folder each was sent from, then by track number, and a unit decided as
the other kind keeps that order. Folders compare level by level, each
name naturally: a run of digits by its number, the text between as
text, so `Part 2` comes before `Part 10`, `Vol 1 Part 2` before `Vol 1
Part 10`, `Part 2/CD10` before `Part 10/CD1`, and `Side A` before
`Side B`. A disc or track number written with its total (`3/12` or
`3 of 12`) orders by the number before it. Files that came with no folder, such
as a music acquisition's downloads, go by disc and track number; an
audiobook acquired from a list keeps the list's order. A book's parts
often name only their chapters, or albums of their own, so a book in
parts is titled as a unit, never after a chapter: the album title
typed for it, else an album every part shares, else the folder it was
picked from, else what its file names share at their start (less
numbering and words such as "Chapter" or "Part"), else "Untitled
audiobook". Its review entry shows that title, and the import files
every part into that book at its place, whatever the part's own tags
say, keeping it there through later scans. A part whose place the book
already holds in another encoding joins that part as its other
encoding; parts sent after the book's first, whose places it holds,
are numbered after its last part (by their names where those number
them). Parts that each run as long as the part at their place are the
book sent again: each pairs with its part whatever the codec, the
better encoding playing and the other kept beside it as its other
encoding, listed on the book's Details sheet, where it can be deleted,
or with the others at once by **Delete other encodings** once there
are two or more. In the part's own codec, parts placed by the batch's
order or a list's rather than by their own tags pair only at another
bit rate: as long as the parts at their places at the same rate, they
are taken as other chapters of a book cut at fixed times, and the
batch is refused, naming the book that holds the places. Better files
of the part's own file type sent after their parts land under copy
names (` (2)` after the part's own name) and keep them once the other
encodings are deleted, until the Organizer gives them the plain names
(the Health dashboard lists them as paths off the organize template
meanwhile). In a managed library, a part's other encoding in its own
codec (a book sent again at another bit rate) that stands beside the
part under the same name but for a copy mark pairs again when the
catalog is made again. One kept elsewhere, or in a library no longer
managed, comes back as a second part at its place: delete it before an
[upgrade that resets the
catalog](admin-and-ops.md#upgrades-that-reset-the-catalog). Parts
whose own tags place them where the book's parts stand, and that run
as long as those parts or carry their titles, are the book sent again,
as is a one-file book sent again whole under its title and running as
long, even tagged track 1 of 1. At another bit rate they pair. At the
part's own rate, or for a tag-placed part at another length under its
title, the batch is refused, naming the book. A book that holds a part
twice (one doubled before the catalog knew such a book sent again, or
a one-file book sent again under another title or at another length)
loses the extra file on its Details sheet, told apart by place and bit
rate. Parts of such a batch at places the book
lacks join it as new parts. An upload where a part
at a held place runs another length is taken as later parts, and a
list's download where one does is refused. Once the import is
planned, and before anything moves, the staged files are also given
that title, its author and each part's place wherever a tag is missing
or disagrees across them, so the files
name their book on their own; a part whose file will not take them (a
download delivered as a fragmented MP4) lands in its book all the
same, and a decision the plan refuses leaves the files as they were
uploaded. An audiobook acquired from a playlist or channel is one
book, the list's title standing in for the folder and the list's order
giving each part's place. An audiobook opens on **One book** when its
files sit in one folder (or in disc or part subfolders such as `CD1`
and `Part 2` of one folder) and are not several `.m4b` files, each of
which is normally a whole book; loose files and a folder of book
folders open on **Auto-detect**. Either holds until the person picks a
grouping. The grouping rides an upload batch: members upload
individually (per-file failures never sink the rest), and the batch
finalizes into review entries when the transfer finishes - or within a
day, with whatever arrived, if the client vanished. Files shared to
the Android app group by auto-detection without asking, and a share
that includes an `.m4b` uploads as an audiobook.

Uploads accept the same extensions the scanner catalogs by default -
mp3, mpga, flac, wav, wave, ogg, oga, opus, m4a, m4b, m4r, mp4, alac,
aac, adts, wma, aiff, aif, aifc, afc, ape, wv, mpc, mp+, and mka - so
a file that uploads is a file the next scan picks up. That rules webm
out: the scanner has always skipped it, because a WebM routinely
carries video. `WAXDECK_UPLOAD_FORMATS` swaps in an
operator's own list (replacing that set, not extending it). Audible's
DRM containers (aax, aaxc) are refused by name whatever the set says -
the files are encrypted, so no format list can make them playable -
and the refusal says so instead of implying a codec gap. The health
payload reports the effective sets, and the client's pick dialogs,
folder walks, and drop zones filter against what it says, so a custom
format set filters correctly rather than being second-guessed by a
client-side mirror; the mirror remains only as the fallback for
servers older than the field, whose custom formats stay reachable
through the dialogs' "All files" group. The server-side format check
at session create is the real gate either way. A folder pick or a
drop reports DRM files it filtered out by name, and explains itself
when nothing survived the filter at all; the cover images and logs an
album folder is expected to shed are left behind without commentary, and
so is the litter a system leaves among them (macOS `._` forks and
`.DS_Store`, `Thumbs.db`, `desktop.ini`, a Synology's `@eaDir`) and the
recycle bins and snapshots of a volume (`#recycle`, `$RECYCLE.BIN`,
`.Trash-1000`, `@Recently-Snapshot`) and a library's own trash
(`.waxbin-trash`), which are pruned with everything under them and not
counted as skipped either.

Three ceilings sit on a session before a byte moves, alongside the
per-account pending-upload limit: one file may declare at most 16 GiB,
one request may carry at most 32 MiB of it, and a session is refused
outright when the staging volume has no room for what it declared -
counting what the transfers already running have been promised and
leaving half a gigabyte spare. Opening sessions is paced per account
too, generously enough that no real transfer meets it; sending bytes
is not, so a folder of any size moves at whatever the link does. See
[upload oversight](admin-and-ops.md).

Imports move files into the library, so at least one library root
must be opted into managed placement with `WAXDECK_MANAGED_ROOTS`
(root names, comma separated). Unlisted roots are never written: the
conservative default is that WaxDeck moves nothing it did not place.

## Acquiring from a URL

Users with upload rights can also pull audio in by URL from the
library's **+** button (Add from URL): a single YouTube video, a
playlist, or a channel (bounded to a thousand entries per
acquisition; a channel you want to keep up with is better followed as a
show). The downloader is on by default; it needs a managed library
root for the files to land in (`WAXDECK_MANAGED_ROOTS`), and
`WAXDECK_YOUTUBE=false` turns it off. See the getting-started guide.
Once a playlist or channel is queued, the confirmation says about how
many videos YouTube lists for it, and past the cap that only the first
thousand download.

A music playlist or channel downloads only what you do not have: a video
an earlier download already put in the library, or that still waits in
your own review queue, is left out. One you trashed or discarded
downloads again. A video that was removed, is private or age-restricted,
or cannot be delivered for another such reason is skipped, and the rest
of the list goes on. The download's row in Tasks says how many were in
your library already and which were not available, and a notification
names the skipped ones once it has finished. An audiobook's playlist is
one book: every part downloads, whatever you have already, a part the
list shows as removed, private or otherwise not available is left out
and named the same way, and one that fails after that stops it. With
**Also make a playlist** on, a playlist's download makes a playlist
here too, as a one-time copy or, with **Keep it in sync**, one that follows
its source. See "Synced from a source" in the playlists guide.

The download runs as a background task through the acquisition bridge,
with SponsorBlock cuts and embedded source metadata (title, channel,
thumbnail) plus provenance tags recording where the audio came from. A
YouTube "<Artist> - Topic" channel loses its suffix, and a music
download also loses upload notes such as "(Official Video)" from its
title and takes its artists, album and release date from an
auto-generated Art Track description. A video whose page names the song
it plays is credited to that song's artist. A VEVO channel is named for
its artist in one word ("OliviaRodrigoVEVO"), so its videos are tagged
with the artist as their titles write the name, and a title that opens
with the artist alone loses it. On any other channel the "Artist -
Title" a video title may spell is only offered in review, never written
unasked. The files then stage exactly like uploads and flow through the
same identify and review pipeline, grouped into album units. A playlist
or channel reaches the queue as it downloads rather than at its end: a
track that names no album opens its entry as soon as it is staged, the
tracks naming one album open theirs together once an item that does not
name that album (another album, or none) is staged, or the download
ends, and an audiobook's parts wait for the download to end.

Downloads and playlist syncs run one at a time, in the order they were
asked for, but a new one need not wait out a long one. Once a run has
gone on for ten minutes it stops after a song or an album, the new one
gets ten minutes of its own, and the line then goes on as it was. An
audiobook's download is never stopped for another.

This is where the honest-metadata story matters most: an album's
playlist with clean titles will often match its release and arrive
fully tagged, while an unofficial remix or live set may match nothing
that exists outside that video. Both are first-class outcomes. The
review queue offers the suggested name and the tags as delivered, which
keep the source-derived metadata, as rows beside any candidates, and a
switch that marks an unofficial release under either. The suggested
name replaces that metadata once the files
land, as a metadata edit would (the suggestion drops upload and
remaster notes but keeps what marks another cut, so a clean edit or a
live take is not filed as the plain song, and an artist the track
already credits, alone or beside others, stays as it is). Approved to a
release instead, a download's artist takes the release's MusicBrainz
id where it holds none and its name matches the release's credit. The
person who acquired the content keeps item-scoped editing rights over
it afterward, so hand-naming a remix does not require an
administrator. A downloaded
track still without an album once it is kept, or once its
identification was declined, is given the album "<Title> - Single" by
its artist: a placeholder the matcher ignores, which any later match,
enrichment or edit replaces.

Each file lands where the names its decision gives it put it: an
approved one under the release's artist and album, or in the folder of
the library's album of that release, and a kept one under its suggested
name or its single's album. Files of your own that name no release and
lie in the folder those names give are that album already, and the song
is one more of it. Where another file has that place, as another
pressing's copy of the song does, the file lands where its delivered
tags put it, until it is organized.

## The metadata editor

Every field in the vocabulary is editable, not a five-field form:
scalar fields per media type (including identifiers like ISRC, ASIN,
ISBN, and MusicBrainz ids, validated on write), typed credits with
per-kind role vocabularies, lyrics (timed LRC or plain text),
chapters on single-file audiobooks, front-cover artwork for items and
entities, custom tags (which are full browse dimensions), and entity
edits (sort names, identifiers, release group types) with their own
provenance. Changing an artist's, album's or release group's
MusicBrainz id drops the artwork the enrichment pass fetched for the
old identity, in every role no pin holds, so the next pass fetches the
new one's; artwork you set or pinned stays. Changing or clearing an
artist's or a release group's id also has it identified again: the
artist's names and relations from the old id go, and the release
group's type and genres are decided again. An artist's id cleared with
its lock on lets no match by name land and fetches no picture by name.
A title's sort spelling (a
track's or a book's) and a track's album sort spelling are fields too:
written to the file, lockable, and what lists order that title or album
by.

Each field is edited with the control its type wants rather than a
bare text box: counts (year, track and disc numbers and totals,
seasons) take digits only, booleans (compilation, an episode's
explicit flag) are switches, a song is Explicit, Clean (the clean version
of a song that has an explicit one) or Not marked, an episode's type is a
closed choice over the three values
the server accepts, and genres are chips backed by a picker. An administrator's
picker lists the canonical genre tree - the vocabulary the normalizer
rewrites onto - and finds a genre by its aliases too, so typing "Rap"
offers Hip Hop. Anyone may still type a genre as free text, which
is what the server accepts from every session. Credits are chips per
role, driven by the same per-kind role vocabulary the server
advertises: remove a name from its chip, add names under a chosen
role, and only the roles that changed are written. Several names typed
at once are parted by semicolons only: a comma stays in the name, as in
"Tyler, The Creator". So are a custom tag's values. A performer is shown
and typed with what they play, "Ann (guitar, lead vocals)", and one typed
by name alone has no instrument. A track's `artist` credit is shown but not
chip-edited - the artist field is what resolves it. Re-crediting a track so that an artist loses its last
track renames that artist, and the rename drops the id, names and
fetched pictures it had under the old name unless someone set or
locked the id. When another artist already holds the new name, the
artist is merged into that one instead, which takes none of them. With
Write tags to files on, the file's MusicBrainz artist ids beside a
credit that now names other people go too. The artist editor's rename
keeps the artist's identity.

Everything on the screen stages into one draft, and the sticky save
bar at the bottom is the only thing that writes: fields, credits,
tags, lyrics (emptying the lyrics field removes them on save),
chapters, and the release status go in one press, with the bar
counting what is unsaved. Going back or anywhere else that would drop
something unsaved asks first, here and in the album, artist and release
group editors. Write-back failures are reported beside that bar, where
the next save is decided. Artwork is the exception: a cover applies when
it is chosen, and with Write tags to files on it is embedded in the
track's file too. An episode's picture is the feed's:
the editor shows it and offers nothing to change it.

On a single-file audiobook the chapter list is part of that draft: a
row per chapter with its start stamp and title, each chapter running
to the next one's start and the last to the end of the book, plus a
restore that hands the marks back to what the file embeds. A
multi-file book keeps its part-boundary marks - they are the merge
tool's contract, not the editor's to redraw.

The catalog database is the working copy: edits land there first and
touch files only when the request opts into write-back. Edits lock
their fields by default so scans and enrichment respect curation.
A lock somebody set, by an edit or with the lock button, holds against
other edits too, which take **Force** to pass it. Set with the button
beside something typed and not saved yet, it is for that: the save goes
through, and the field stays locked. A rename, an album's
genres, the removal of a custom tag and the unofficial mark pass it
without. Each lock says who set it last, a person or an approved match:
a person's is drawn filled and a match's in outline, and its tooltip, a
long press on a phone, says which, with the service a match came from.
Which person it was is not recorded. A picture's pin says the same, the
front cover's under the picture.
A match's keeps out scans and enrichment alone, over a field somebody
had locked too: the next edit of the field goes through, and is locked
as that person's. A match's value somebody locks with the lock button,
or merges a duplicate into whose value they had locked, is theirs: no
match applies itself over it, and no Revert takes it away. The button
opens a match's lock first, and a second press makes the lock yours. A date and
its year are under one lock. The fields of the item, album, artist and
release group editors have a lock button each, which locks or unlocks at
once without an edit. An empty field can be locked too: it stays empty,
and enrichment looks nothing up for it. An empty sort name is the
exception, filled with the name the artist or release sorts by now, which
the lock then keeps. Each field and credit role
names where its value came from: the file's tags, a hand edit, the
provider by name, the organizer, a podcast's feed, or the
clean-up pass for a genre put under the vocabulary's name. The header
says how long the item is. A write-back that fails after the catalog
committed
reports per-file detail and surfaces as an out-of-sync diagnostic
rather than failing the edit. Lyrics write-back writes the `.lrc`
sidecar, with its audio file's permissions, so corrections stay
portable to every other player. A trimmed track's lyrics are typed on
its trimmed clock and the sidecar has them on the file's, so a scan reads
them back where they were; lines outside the trim go when the lyrics are
saved. Removing the lyrics with write-back
deletes that sidecar, while lyrics embedded in the audio's own tags
stay. Custom tags and the unofficial mark are written with the rest.

What the editor writes, listeners read. A track's tempo, its ISRC and
its MusicBrainz recording id come back on the item read, and the app's
Details sheet (any item's overflow menu) shows them beside the file's
technical facts, so a curated tempo or identifier is visible to
everyone rather than only to whoever opens the editor.

### A track's start and end

A song taken from a music video often opens with talking or sound
effects and closes with credits. **Start and end**, under the tags in a
track's editor, sets where in its file the track begins and where it
stops. Drag the two handles over the file's waveform, step a handle with
the arrow keys, or type the times, with a fraction where a second is too
coarse ("0:12.34"); an empty End is the end of the file. While the track
plays in the app, **Use the playing position** fills either time with
where it is. In an MP3 or a bare AAC file that is a guess once you have
jumped around in it, and the editor says so: listen to it with one of
the two buttons below before you save. **Play the start** and **Play the
end** play the five seconds after the one and before the other, before
anything is saved, and **Use the whole file** takes both off. They are
saved by the same bar as the rest of the form.

Everybody hears the change, in every client: the track's length is the
trimmed one wherever it is shown, and a place somebody had saved before
the start or after the end reads as that edge. Administrators can set a
start and an end, and so can whoever's upload or download brought the
track in.

The file is never changed, so nothing is lost: take the trim off and the
track plays whole again, its saved places where they were. It also means
that a track of a read-only library takes one. The trim belongs to the
audio. It stays through a retag by any program, a move, a rescan and the
trash, and goes when the file is replaced by other audio or the track is
made an audiobook. A track of a CUE rip already starts and ends where its
sheet says, so its editor has no such section, and neither does a book's
or an episode's.

Timed lyrics follow: the editor shows them timed from the trimmed start,
and lines outside the trim are left out. Lyrics saved together with a new
start are read as timed by the track as it played before.

Players place a start exactly in a FLAC, WAV, M4A, Ogg or Opus file. In an
MP3 or a bare AAC file many of them only estimate it, so a trimmed one is
cut by the streaming engine, which encodes an MP3 again for it. Where there
is no engine, and in the app from a downloaded copy, the file is played as
it is: an MP3 of a constant bitrate is still exact, and one of a variable
bitrate can start or stop up to a few seconds off. On Android and Linux a
downloaded one is exact too.

### Where a cover came from

Covers and lyrics carry the same attribution the scalar fields do:
whether they were read out of the file's own tags, out of an image or
`.lrc` sitting beside the audio, out of a podcast feed, fetched from a
metadata provider (which is named), or set by hand. A download's
picture, such as a video thumbnail, stands in for a cover: it is named
as the source it came from ("Art from YouTube") rather than as the
file's, on the track and on an album showing it, and shows only where
no real cover does. A track filed onto an album shows the album's
cover, or another track's, ahead of its own thumbnail; the catalog's
enrichment pass fills the album's cover over it; and any better cover
may replace it on the track. A cover written into the files keeps who
chose it through a rescan: one set on an album and written to its
tracks reads as set by hand on each of them, not as the file's.

Wherever a cover is drawn large enough to carry a caption - the
artwork manager, the album, artist, book and show headers, the radio
face, and the full-screen player - a line under it says which. It is
always on and nothing hides it. The grids do not carry it, because a
48-pixel thumbnail has no room for a line and no listener reads two
hundred of them; the player pays a read of its own for the one track on
screen rather than putting provenance on every listing row.

A release usually holds no cover of its own and shows one of its
tracks' instead. Its caption says both things - where that track's
picture came from, and that the release did not choose it - rather
than reporting a decision nobody made. On radio the picture is the
station's own announcement or a provider's answer for the title it
announced, and the caption names which; the station logo underneath
is the station's and carries no mark.

### Every picture on the player

A cover is often not the only picture: an album may also hold a back
cover, a disc and booklet pages. The full-screen player shows them all,
the track's own first and then its album's; a book shows its own, and a
radio station only the one. Tapping the artwork turns to the next, and
the caption under it names which picture it is and where it came from.
On the web and desktop the player also turns them itself every 15
seconds while nothing is open over it and reduced motion is off;
Settings, Playback, Cycle through artwork turns that off for the
device.

### Pinned covers

Setting a cover pins it, which is what keeps it through an enrichment
run, a rescan, and a podcast feed changing its image URL. A pin governs
writes and nothing else: what you see is always the first level of the
chain that holds a picture, so a track with no cover of its own shows
its album's and an album with none shows a member track's, pinned or
not.

Clearing removes the picture at that level and leaves the pin exactly as
it stands, on an item as on a release. The read then falls back down the
chain as usual - what the pin buys is that nothing automatic puts a new
cover in the slot you just emptied, which is the difference between
"this has no cover of its own" and "refill this from wherever you can".

That state - pinned with nothing behind it - is visible rather than
silent. On a release, a track, or a book the artwork grid draws it as a
pinned empty slot instead of an ordinary empty one, and its **Pin this
cover** switch is how the pin comes off. An artist and a podcast show
have one picture each, and the switch under it says what it keeps:
**Keep this picture** or **Keep this cover** where there is one, **Keep
it empty** where there is none. On a release, an artist, or a podcast
show the switch rides
`PUT /entities/{entityType}/{entityPid}/artwork/lock`; on an item it
rides the item's own `art` field lock, the same surface the scalar
locks use. Playlists are refused the entity switch: a playlist's
cover authority is its own uploaded-versus-generated marker, and
clearing an uploaded playlist cover hands the slot back to the mosaic
built from the members.

For that one picture, **Choose picture** or **Choose cover** (or an
image dropped on it) sets it and pins it, and **Remove picture** or
**Remove cover** asks first, then takes it away and keeps the slot
empty, so nothing automatic brings it back. Where the picture was set
by hand or is kept, **Use the automatic picture** (**Use the feed's
image** on a show) fetches one now, puts it in place of what is there
and lifts the pin; when none comes, a picture that was there stays, and
when a source does not answer nothing changes at all.
Where the slot is empty and not kept, **Look again now** fetches at
once instead of waiting for the next enrichment run or feed change.

A podcast show's cover is the one entity not administrators-only:
accounts with the manage-podcasts permission choose, remove, and keep it
too, through **Set cover** in the show's own menu. A hand-set show
cover is pinned, which is what keeps the next feed sync from fetching
the feed's image over it; **Use the feed's image** is the way back to
the feed's.

That mosaic marks itself. It is stored with the source `generated`, so
the source mark under it reads as the server's own composition rather
than as a picture somebody chose - which is what it read as before the
vocabulary had a word for it.

### Editing a release: the workbench

An album opens the release workbench, reached from the album's
overflow, for administrators and for somebody whose uploads brought in
every track on it. One track of somebody else's on the album, in a
library the uploader cannot see too, and it is an administrator's again:
a later download approved to the same release can do that. An uploader
finds the edition fields there, the album's genres and their tracks' own
editors. The album's name, sort name, release ID, cover and release
group, and the bulk form, are an administrator's, since those reach past
the album or can merge it into another. Where there is room it is two
panes with a draggable seam the client remembers: the release and its
member tracks on the left, and an editor for whatever is selected on the
right. The album row opens the release's own form; a track row opens
that track's full item editor - the same typed form, staged draft, and
save bar it has at its own location; checking several tracks opens a
bulk form over the selection. On a phone the workbench is the track
list: a track pushes its own editor, and the album and bulk forms open
as sheets. A window made too narrow for both panes keeps a form with
unsaved changes in the list's place, and back returns to the list. The
list drives from the keyboard - j/k and the arrows move, space checks, e
opens, Escape backs out - and never while a text field has focus.

The album form holds the cover in the same artwork grid the item editor
uses (set, clear, the source mark, and the pin), the release's own name
and handle (**Sort name** and the **MusicBrainz release ID**), and its
edition columns (barcode, label, catalog number, media, country), each
showing where its current value came from, with a lock button beside it:
that keeps a right value from the nightly pass and the next match without
typing it again, but for the release ID, which an approved match decides
whoever locked it. An uploader has the button on the edition columns,
which are what they may edit. A lock on the release ID also keeps the
album's tracks on it, whatever release their files come to name.
Unlocking an edition column or the sort name gives it back to the files
where the lock alone held it, so the value shown can change. The media
are those its tracks name, each once, until one is typed here. On a
release with an ID, **Fill in from the release** asks MusicBrainz for
that release and fills in the edition columns that are empty, and its
tracks' missing track and disc totals, media, genres and credits: for an album
approved before approvals wrote these, or whose release ID was typed by
hand. The genres and credits are a second question to MusicBrainz, and
one it does not answer is said, with the rest filled in. It writes over
nothing but what MusicBrainz gave earlier, so it can be pressed again
once a wrong ID is put right: the edition columns, the totals and the
media are corrected where the right release has them, while genres and credits the
wrong one gave stay. A field somebody cleared and locked stays
empty. The values go into the files with the write-back switch on.
Behind the write-back switch the sort name, the release ID and every
edition column but media reach the member files' tags, the release ID
only when every file can take it. A track's file takes its medium from
the track's own editor or the bulk form, which is how to say that disc 2
is a DVD. Clearing the release ID with
write-back off leaves it in the member files: the form counts the files
that still name it and offers to write the clear now. A clear of an ID
the enrichment pass matched, with its tag writes off, owes nothing: no
file names it. Putting another ID in a wrong one's place, or clearing
it, can also leave the label, catalog number, barcode and country that
enrichment wrote into the files by the old ID. The form counts those
files too, and its offer sends the same ID again with write-back, which
takes the old release's values off. When the clear merged the album into
another, the files refused the write, or the server is read-only, the
form points to Health's **File tags out of sync with the catalog** rule
instead. An edit that leaves files owing either queues a health sweep, so
that rule lists them. Only the fields that changed are sent, so a one-word
correction does not lock the other six. Total tracks appears among them
as a derived number, not a field: the release stores none - it is its
membership counted - so the row shows the count and marks it derived.
Each track keeps its own track and disc totals, the "of 12" its file
carries, and the track editor edits them; renumbering a track past a
total the edit does not also set clears that total, in the file too
under write-back, so nothing reads "7 of 1".

Where the album or its release group has a MusicBrainz ID, **Use the
release's cover** in the artwork grid fetches what an approval gives:
the release's front from the Cover Art Archive, else its group's, else a
cover provider's. It takes the place of the cover there and lifts the
pin. A cover that is not the archive's says whose it is. The cover there
stays where no source has one, and where one did not answer and no other
has one, which is said with its name.

An album's genres are its tracks' genres, counted. The album's page and
its form list them, the one most tracks have first, and in the form a
genre only some tracks have says how many ("Dub · 1 of 12"). **Add
genre** puts a genre on every track that lacks it, removing one takes it
off every track that has it, and each track keeps its others. The form
says what a save would do before it is made ("Adds Ska to 12 tracks").
Only the tracks it changes are written, all at once, over a genre
somebody locked too, and their genre is locked, so a rescan or the genre
clean-up leaves it alone. With the section's own write-back switch on,
their files take it too. A track that
joins the album later keeps its own genres: the form then reads
"Rock · 12 of 13", and ticking Rock in the picker completes it.

The album title and album artist live on the tracks rather than the
release: an album's page is headed by the album artist most of its
tracks state, and names a guest on the guest's own track. So the album
form ends with a rewrite section that applies both to every member in
one batch. Because every member moves at once,
the release is renamed in place: it keeps its entry, and its artwork,
pins, curation and play history with it. A name another release
already owns merges the two instead, and the workbench follows the pid
the response reports either way. The rewrite locks what it writes, so
the old name folds into the release (see Folded names under Duplicates
and upgrades) and files still tagged that way stay with it. With its own
write-back switch on it writes the files too. Names an edit left in the
catalog alone can follow later: with the switch on and nothing typed, the
button counts the tracks whose file lacks them and writes those files,
leaving every other as it is.
Editing only some of a release's members is the other case - those fork
onto a new entry and the rest stay behind - which is what the bulk form
over a checked subset does. The year lives on the tracks too but keys
nothing: an album's year follows its tracks', so editing it on them moves
no release.

The bulk form works over any checked set of tracks. A field the
selection agrees on opens on that value; one it disagrees on opens
empty under a **Mixed** chip, and typing there sets it on every
track. Genres are added and removed by name instead, as on the album
form, so no track loses one the form does not name. Only edited fields
ride the batch, which reports what it edited, what it skipped for locks
(a choice on the form: refuse the batch, skip locked tracks, or override
the locks), and any files whose tags could not be rewritten. A bulk save
locks every field it writes, and one batch takes at most 1,000 items -
the form says both.

### Artists and release groups

The other two catalog entities edit at the same location, by their
own pids. An artist's editor is headed by the artist's own name and
holds their picture (see Pinned covers), the sort name, the MusicBrainz
artist ID, and the rename, which starts from that name and has a
write-back switch of its own. Behind the editor's write-back switch the
sort name goes into the files of the songs the artist is the main artist
of, and the ID into every file that credits them where the IDs of
everybody else it credits are known: a file lists an ID for each of them
or for none. In a credit the artist shares, only their name changes: with Alpha renamed
Gamma, "Alpha feat. Beta" reads "Gamma feat. Beta". A name that a credit
reads as several artists, such as "Gamma feat. Delta", is refused.
A release group's holds its sort name, its MusicBrainz ID, and its type
(album, EP, single, compilation, audiobook). Behind its own write-back
switch the ID reaches every file of its releases, only when every file can
take it; the sort name and type are database-only overrides. Clearing the
ID with write-back off leaves it in those files, and the editor counts
the files that still name it and offers to write the clear, as the
album form does. Its picture is its releases' and is not managed here.
Both are administrators-only. The ID and the
type open on what the catalog holds, whoever set it, so a wrong ID out
of a file's tags can be cleared here. A sort name nobody has set opens
empty rather than echoing the derived one. An ID says beside
it where it came from: the files, a hand edit, or MusicBrainz, whether a
match or the enrichment pass found it there. A type nobody stated says
nothing. Each field has the lock
button, and one on a release group's ID keeps its tracks on it as an
album's does.
The doors are the artist screen's overflow, the overflow on an author's
or a narrator's page (**Edit author**, **Edit narrator**) and, for the
release group, the workbench's album pane; only the fields that changed
are sent.

## The genre vocabulary

Genre tags are whatever the files say, which means one genre arrives
under several names. WaxDeck normalizes them onto a canonical
vocabulary: a two-level tree of top-level genres and the genres
grouped under them, each with one display spelling and the aliases
that resolve to it. Case, diacritics, and punctuation already fold in
the catalog ("Hip-Hop" and "hip hop" are one genre there), so the
aliases are for the synonyms folding cannot reach: "Rap" onto
"Hip Hop", "DnB" onto "Drum & Bass", a run-together "HipHop". A genre
the tree does not know is left exactly as it is, never guessed at.

A background sweeper keeps the catalog folded onto the vocabulary
continuously, following the catalog's change log, so a library
scanned tomorrow normalizes shortly after it lands rather than
waiting for anyone to press a button. A genre you locked in the editor
is yours and is left alone, while one an approval gave follows the
vocabulary. An edit writes the vocabulary's names itself, so one saved
as "Rap" is stored as Hip Hop.
`POST /admin/genre-normalize` runs a full-catalog pass for a library
older than the change log retains, or to apply a vocabulary edit at
once; `dryRun` reports what would change first.

WaxDeck ships a broad default tree. The admin console's Genre tree
section edits it: the vocabulary on one side, one genre's name, parent,
and aliases on the other, with the whole tree saved in one write
(every save rewinds the sweeper, so a rename and a re-parent should be
one change rather than two full re-checks). Reverting to the shipped
default and starting a normalization pass, dry-run first, are both
there. Over the API, `GET /admin/genre-tree` reads whatever is in force
and `PUT` replaces it wholesale (an empty list goes back to the shipped
default). A tree that could not resolve one way is refused rather than
stored, so an alias claimed by two genres or a genre nested three levels
deep is a clear error, not a silent coin flip. So is a name with a
slash, a backslash or a semicolon, which separate genres in a tag
("R&B/Soul" is two). The `genre-whitelist` health rule lists what is
still off-tree, which is the list to work from when deciding what the
vocabulary should learn next.

## Health dashboard

The health sweep scores the library for completeness: missing or
small artwork, missing identifiers, years, genres, lyrics, narrators
and ASINs on books, genres outside the canonical tree, files whose
paths disagree with the organize template, files whose tags lag the
catalog, legacy-only tag values, and corrupt audio. Files whose
header states a length the audio does not have (off by more than two
seconds and two percent) are listed with both lengths as the sweep
found them, naming the part of a book or, for a cue-carved or trimmed
track, the whole file; the check reads the analyze pass's
measurements, so it covers analyzed files only. The
file rules (corrupt audio, tags lagging the catalog, legacy-only tags,
a misstated length) look at every part of a multi-file book, so one
damaged part flags the book. Tags lag the catalog when a write-back
was refused or failed, when a format could not store a value, and when
an edit changed a value in the catalog without writing it; a value the
genre clean-up rewrote is the catalog's alone by design and does not
count. An artist's MusicBrainz id counts where a person set or cleared
it, not where an approval gave it. A file lists an id for everybody it
credits or for nobody, so one with a guest whose id is not known refuses
the artist's: it is not listed after that, the item editor goes on
saying who is missing, and setting the guest's id brings it back.
Fixing that rule writes each lagging value through the editor
that owns it (fields, credits with a performer's instruments, custom
tags, the item's own cover, its release's and release group's
MusicBrainz ids, its album's barcode, label, catalog number and country,
and its artists' ids, each of which goes into every file crediting that
artist), keeping who set it,
and counts an item only once nothing is left owed; an album's or an
artist's sort name, an album's cover and an origin are written by their
own editors. A release or release group id cleared in the catalog alone,
or a track detached
without writing its file, counts too: the fix strips the old id
through the album or release group the files sit under now, clearing
its id again with write-back, which changes nothing in the catalog, or
setting the id that entity holds. What enrichment wrote into the files
by a release ID the album has since lost comes off the same way, and a
label or catalog number a file states of its own stays, so the discs of
a set keep their own numbers. One payment settles every file
under the entity, so the fix counts each track it settled as filled. A
clear or a detach owes the strip only on files that name the id, those
whose tags gave it and those a write put it on. An entity edit or a
detach that leaves strips owed queues a sweep, so the rule lists them
without waiting for the next scheduled one. A detach without write-back
says that the track's file still names the release, or still has the
label and other details enrichment wrote there from it, and offers to
write, or on a read-only library or server points at this rule instead.
Items marked unofficial are exempt from the rules that assume a
canonical release.
An administrator can fix a rule in bulk where this install has what
the fix needs; a rule it cannot fix says what is missing: the
enrichment contact, a lyrics, artwork, genre or book source, or a
managed library. Fixing missing art, lyrics, genres, narrators or
ASINs across the library runs the catalog's enrichment pass as a job
that walks only the phases that fill them, forced to re-ask every item,
and the identity phases those key on (a source for either the album's or
the release group's cover is enough for missing art; fixing genres
re-asks MusicBrainz about every album). Fixing one item asks only the
phases its missing pieces need, and theirs. A read-only library is left
out of the path rule, as an in-place one is: nothing lays it out. A file
whose move is held back (its destination taken, or its folder out of
reach) still counts as misplaced. The path rule is fixed in bulk on the
Organize screen: **Preview moves** on its row opens Organize with every
library's dry run under way, and nothing moves until Apply is pressed
there. One misplaced file moves from its row in the rule's list with
**Move into place**, which shows where the file is and where it goes
before anything moves. Fixing named items, or tags that lag the
catalog, runs a health-fix task that works item by item, on a worker it
shares only with catalog repairs and file restores, so a long fix holds
up nothing but those; a path fix moves its items as organize runs, which
the Organizer's history lists and can
undo. Either is listed in Tasks while it runs. When it ends, the items
it reached are re-checked (for a pass, every item failing the rule),
and whoever started it gets a notification saying what it filled (for
a path fix, what it moved and what it held back), counting an item
only where the rule now passes, or why it failed; the score itself
refreshes at the next full sweep.
The rule reads as being fixed, on every administrator's screen, from
the start until that re-check lands, and a second fix is refused
meanwhile. A sweep asked for by hand shows as running until it lands;
one that fails says so, and the numbers stay the last landed sweep's.
A fresh install shows a warming-up state with honest progress instead
of a wall of red.

## Duplicates and upgrades

The audit's duplicate findings (artists, albums, release groups,
genres) surface with suggested survivors, each side with the tracks it
holds and the group with why it was paired (albums are also paired by
name, where folders keep apart two albums of one title and album
artist); merging re-parents
everything onto the survivor, play history included, and survives
rescans because the survivor keeps its identity. A merge also folds
each loser's name into the survivor, so a file still tagged the old way
files under the survivor when it is read again, and the merge's message
says how many names it folded. **Folded names**, under the duplicates,
lists them by type, each as it was spelled when it folded, beside the
entry it files under, which a row opens. A genre's says whether it is a
genre or a mood, and an album's names the folder its files sat in and
the library holding it, since copies of one release in different
folders fold apart; one whose files sat at the top of their library
says when it was folded instead. A rename that locks folds the name it
leaves too, and so does a series merged from a book.
**Unfold** releases a name, for a merge that joined two things that
were different after all. It runs as a library job, shown in Tasks,
that reads again the files the fold kept under the entry, so each is
filed under its own name. Its result in Tasks says how many it could
not read (a library offline, a file missing); those, and any the job
never reached because the server stopped during it, stay under the
entry until they change or move, or until a rescan with **Re-read
unchanged files** reads them again once their library is back. The job
needs the library's files, so it is refused as busy while a scan or
another file job runs; ask again once that ends. Quality upgrade
groups list the same recording in different encodings: first the
encodings one item holds, which need no analysis, then items the
fingerprint index ties together once the library is analyzed. A group
resolves by keeping the best and trashing the rest, recoverable within
the trash window: within one item, its lesser files and any copy of
their audio, the item staying on the kept file; across items, the
lesser items whole. A copy in a read-only library refuses a resolve
before anything moves, unless the kept file's own library is writable
and nobody named the copy, in which case it stays where it is.

## Organizer

Template-driven renames and moves with a dry-run preview. A profile
lays out music, audiobooks and podcasts by a path template each; the
catalog's built-in `waxbin-native` profile files music by album artist,
album and numbered track, audiobooks by author, series and title, and
podcasts by show. **New profile** and **Edit profile** open an editor
for the three templates and tag writing, showing as you type where the
profile would put a sample track, book, episode and compilation track;
an empty template keeps the built-in's, and saving a profile under the
built-in's name overrides it. Its compilation folder says where
compilations go: Various Artists unless it is set, each one's own
tagged album artist when it is set empty, and otherwise the folder
named; tag writing gives them that album artist.
Each managed library is laid out by a profile of its own,
chosen on the Libraries screen, and a pass either uses each library's
own or one profile for all of them. A profile a library is laid out by
cannot be deleted until the library moves to another. Organizing works
within managed libraries only (`WAXDECK_MANAGED_ROOTS` names them);
with none, the screen says so rather than offering a preview. Preview
checks every managed library against the profile, so it is worth running
even when nothing was changed on purpose: files added or moved by hand
since the last run show up as moves. A read-only library is left as it
is and the preview and the result say how many were; while the server is
read-only every move is held back. Moves the catalog cannot make are
held back too, and counted: a destination another file holds, an item
with nothing to file it under, a file missing from disk, a cue rip's
shared file, a part of a book whose other parts cannot move. The preview
lists them under the moves, each with why. Discard preview drops the
plan, and nothing moves until Apply is pressed, which runs at once with
nothing to confirm: the preview was the check and the run can be undone.
Apply runs as a catalog job, listed in Tasks, and the result says what
moved, what failed and how many folders the moves emptied and removed,
and lists each file held back with why; the moved files leave the path
rule when the run ends. A book's other encodings move with their parts,
each beside its part under the part's name with a copy mark, and one an
earlier run left elsewhere in the library is gathered back. Sidecars
(covers, lyrics, cue sheets) ride along with their files, moves are
crash safe, and templates are sandboxed per path segment so they cannot
escape the library root. WaxDeck never fights an externally managed
library: organizing is always explicit.

Every run is journaled. **History** lists the runs the server still
keeps a journal for, newest first, fifty at a time: **Show older runs**
lists the next fifty, back to the oldest run the journal holds. **Undo
moves**, which runs at once from the history row or from the run's
result, moves a run's files back where it found them, with their
sidecars and the covers it carried; tags it wrote stay. A file moved
again since, one the catalog no longer holds, one whose old place
another file now holds, one gone from disk and one in a read-only
library stay where they are, and the result lists them with why. An undo
is a run of its own, listed and undoable in turn, and the health counts
catch up at the sweep it asks for. A run applied here, and every undo,
is in the audit log as `organize.apply` or `organize.undo` when it ends,
with what it moved, even one whose request was gone before it did; a
path fix's runs are in it as the fix's `health.fix`, with one entry when
the fix ends, however it ends, naming every job it ran and what they
moved. The scheduled prune drops a run's journal, and with it the undo,
once the run is older than the task retention window
(`taskRetentionDays`, 30 days by default).

## Audiobook and CUE tooling

With the streaming engine configured:

- **Merge** a multi-file audiobook into one chaptered file: parts
  join gaplessly, re-encoded to AAC so any mix of part formats
  merges, chapter marks land at the part boundaries with
  sensible titles, tags and cover carry over, and everyone's resume
  position survives the merge. The merged file is written beside the
  parts in the book's own library, so who can see the book does not
  change. The parts it was queued with go to the trash first, and only
  those: a book that changed since stops the merge with nothing moved,
  and a part the trash cannot take puts back the parts that went and
  stops it with nothing written. Kept parts stay whole, and the merged
  copy, titled "(Merged)", gets a folder of its own beside the book.
- **Split** a single-file audiobook at its chapters, or a CUE rip
  into real per-track files (sample exact, lossless for lossless
  sources). A book's pieces go into its folder when the folder is named
  for it, else a new folder named for the book; with the original
  kept, they get a "(Split)" folder beside it. CUE albums already
  browse and play as native per-track items without splitting; the
  physical split is for people who want real files with working
  write-back and fingerprints.

Merge and split are offered while the streaming engine can run them: on
a server without one, or while its engine is unreachable, the book's
menu leaves them out. They ask first, with a switch that keeps the
originals, and refuse up front when a folder they would write in, or the
one their trash is made in, is not writable by the server, when a file
already holds a name they would give, when another merge or split of the
book has not finished, when one stopped and waits in Tasks to be cleared
(Needs attention), when an earlier one that did not finish left some of
the book's files in the trash and none of its new files holds them (the
refusal names a few and counts the rest; restored, the book takes a
merge again), or, unless the originals stay, when the book has a copy
elsewhere, which would be left as the book.

What you see while one runs: the Tasks row follows it, and reads
Waiting, with why and the time of its next try, while it waits out
something that passes on its own (the catalog busy with a scan, a
library flagged read-only, the streaming engine unreachable, a library
folder the engine cannot open, such as an unmounted drive), and that
it is trying again once that time comes; while the originals are in the
trash it says the book's files are there until it finishes. A task waits
six hours in a row at most. One that fails, or whose runs kept ending
with the server and is parked (Needs attention), tells whoever started
it in their notifications, and its row says why and where each file it
made or moved is; dismissing it, or Clear finished, frees the book for
another merge or split, and the row says beforehand what that does with
new files still hidden beside the book. A finished merge or split whose
source audio was damaged or ended short says about how much: damaged
stretches play as silence in the new files, and a cut-short end is left
out.

What a run guarantees:

- A restart or a shutdown part way loses nothing: the finished files
  wait beside the book under hidden names until the originals are in
  the trash, and the engine is not asked twice.
- It does not give up with the book in the trash unless it cannot put
  the originals back, and then it says where every file is. Past the
  six hours it ends by how far it went: before the trash it removes its
  new files and frees the book; after it, it puts the originals back,
  or, where that is blocked, keeps every file; with its new files in
  place, it finishes.
- Putting back never removes the new files until every original is
  back, a file of the book again where it was or wherever the catalog
  has moved it since; originals gone from the trash for good (emptied,
  or past retention) leave nothing to put back, so the merge or split
  finishes instead.
- It removes only files it wrote, known by what it recorded of each,
  catalogs only its own, and follows a file the catalog moved meanwhile
  (an organize run, a health fix), writing its new files beside where
  the originals are now.
- Clearing its task (by hand or by the retention prune) leaves nothing
  hidden: with every original in place (one put back from the trash
  counts, wherever the catalog has moved it since) the hidden files go,
  otherwise they take their names for the next scan, and the audit log
  says which. Where the folder will not let them be named or removed,
  the task stays, saying so and holding the book, to be cleared once it
  does.

A CUE split is held to the same: one at a time per rip, after a restart
it imports no track twice, and the rip goes to the trash only once
every piece is a track; a piece that did not land keeps the rip and the
pieces that did, the task naming it, and the next try imports only what
is missing. A track it made is never imported again, wherever it was
moved or whatever became of it since; and pieces the import refuses for
good (their places taken, as by an earlier split that kept the rip) end
the split at once, the rip kept, rather than wait. It cuts the rip where
the catalog has it then, by the sheet of the rip's own name beside it (a
rip without one is refused), so a rip moved since the split was queued is
split all the same; the sheet goes to the trash with the rip, unless
another encoding of the rip still uses it.

Tool tasks run in the background and report progress over the event
channel; the task log lives under the tools API.

## Enrichment

The catalog's enrichment pass (MusicBrainz identity first, then
providers in priority order) fills artwork, genres, lyrics, and book
metadata, respecting locks and never overwriting curated values.
WaxDeck registers its own providers ahead of the catalog's built-ins:
Deezer and iTunes artwork (key free), Audnexus audiobook metadata
(key free, keyed on ASIN), fanart.tv artwork when
`WAXDECK_FANARTTV_KEY` is set, Discogs artwork and genres when
`WAXDECK_DISCOGS_TOKEN` is set, and a book ladder past Audnexus:
Hardcover bridges an ASIN to the ISBN (`WAXDECK_HARDCOVER_KEY`), and
Google Books and Open Library answer by ISBN, or by a title-and-author
search that must match both names (key free; a Google Books key only
raises its quota). By default any custom providers the install wired
through `WAXDECK_ENRICH_PROVIDER_URLS` - self-hosted services
implementing the contract in `docs/custom-provider-api/` - ride ahead
of all of them; once an administrator has saved an order, one wired
later joins its end. The editor's per-item fetch uses the same providers for one item at a
time.

The pass runs in two halves, and they are configured separately. The
MusicBrainz identity phases - matching artists, release groups and
books, resolving which pressing the library holds, and filling an
identified album's details from its release - need
`WAXDECK_ENRICHMENT_CONTACT`, because MusicBrainz requires an
identifying agent before anything is sent. The contact gates the
catalog's key-free sources as well (the Cover Art Archive's covers,
MusicBrainz's and ListenBrainz's genres, LRCLIB's lyrics): none needs a
key, but the catalog will not dial a public service without an agent to
identify itself with. The provider-gated phases - artist art,
release-group artwork, and the fields walks - answer to their own providers and run
without it, and so do album art where a provider supplies covers or
auxiliary art and lyrics where one supplies them. So a server with no
contact still enriches; it just does not resolve identity. The status surface says which half is
live: `configured` is whether a pass would do anything at all,
`musicbrainzConfigured` is the contact, and `phases` names exactly what
a run started now would execute.

A nightly pass runs by default (the `enrich` schedule, 03:45), capped
at 2000 targets a night so a large library's first pass is paid over
several nights rather than in one unattended run - and so a limited
pass's tag write-back is bounded to what it looked up. An
administrator's own run through the enrichment surface is uncapped.

Every unscoped pass, the nightly's, an administrator's and a health
fix's, leaves out the items marked unofficial or bootleg in their
`RELEASESTATUS` tag, in any case, and the artists, release groups,
albums and books only those items hold. The cap is not spent on them.
The coverage figures leave them out too: the lyrics tile shows how many
tracks it left out, and the artist and book totals count only what the
pass can reach.

The cap is spent in phase order, which matters on a first pass: the
identity phases come first and take what they need, so on a library
with a contact configured the artwork and fields walks see nothing
until the identity queues drain - several nights on a large library,
and longer for the album rung. Switch the schedule off, or run an
uncapped pass by hand, if that ordering is not what you want.

The precedence between them is one rule, and it is what makes the
key-free providers safe to run beside the identity pass. MusicBrainz
matching is authoritative for identity fields and locks what it writes,
so nothing below it can move those values. Every injected provider
writes fill-when-empty and lock-respecting: it fills a field nothing has
claimed, and never replaces a value a person, a tag, or the match put
there. Genres merge in the sources' order - the injected providers
first by default, because they answer where MusicBrainz has no genre at
all, and MusicBrainz's own where its entry sits - and a MusicBrainz genre
is never evicted.

The order the sources are asked in is the administrator's, the
catalog's key-free built-ins included: the **Enrichment** screen in the
admin console moves each one up or down and switches it off. Order
decides which provider fills an empty field first, since the next one
finds it filled. A pass keeps the list it started with. A source
switched off opens no phase and fills nothing, in a pass or a fetch,
though review approvals, **Fill in from the release** and **Use the
release's cover** ask MusicBrainz and the Cover Art Archive all the
same. Nothing records that it was off, so switched back on it is not
asked about what a pass settled meanwhile until a run forces those
phases or, for a miss, the
retry window passes.

Artist portraits come from one pass. The catalog's enrichment walk
reaches every artist by name, whether or not MusicBrainz matched one,
and asks fanart.tv (by MusicBrainz id, where the artist has one and the
key is set) and Deezer (by an exact-ish name match) through the same
provider port everything else goes through; fanart.tv also supplies a
scenic background there, and disc art on a release group, since it is
the one provider that answers per role. Writes are fill-when-empty and
pin-respecting like every other enrichment write, and compilation
stand-ins like Various Artists are skipped rather than given a
stranger's face. `WAXDECK_ARTIST_ART=false` takes artist art off
fanart.tv and Deezer, so the walk never asks them; a custom provider
that advertises artist art is still asked.

Album art has a backfill of its own. An album that resolves no front
cover at all (a picture embedded in any member counts) is asked about by
its own identifiers, so the cover is that pressing's: Deezer answers by
barcode, the Cover Art Archive by the album's MusicBrainz release id. In
the default order Deezer is asked first, at two requests a second to the
archive's one, and the archive only where Deezer holds no picture for
the barcode. The same walk asks auxiliary-art providers for an album's
back, disc, booklet and background slots. fanart.tv answers those for a
release group, not for one pressing, so at this rung only a custom
provider that declares it answers today. iTunes has no per-pressing
lookup and is not asked here. The write is fill-when-empty and
lock-respecting like every other.

Two more walks fill scalar metadata with no artwork in it. The track
walk asks about a track's tempo, ISRC and composer; the album walk about
an album's label and year, which fans out to every track on the album
and is refused where the tracks already disagree. Deezer answers both
(keyed on the ISRC or the barcode where the catalog holds one, and on a
name-and-duration match otherwise), iTunes answers the album's year, and
a custom provider joins them by advertising `fields`. The book walk is
the same idea for audiobooks and now runs library-wide rather than only
on an item somebody opened, filling publisher, year, description,
narrator, subtitle, edition and the identifiers.

What a first pass costs is worth knowing before switching write-back on.
At Deezer's half-second pacing the track walk is a search plus a track
fetch for each track still missing a value - about a second each - so a
twenty-thousand-track library's first full pass is most of a day of
Deezer time. Later passes touch only what is new. That is why the
nightly schedule is capped and an administrator's own run is not.

One thing to know about the walks' memory: a target nothing could answer
for is marked - an artist, a release group, an album's cover, a book, a
track's lyrics or fields - and a marked miss is asked about again only
once the retry window has passed: 30 days by default,
`WAXDECK_ENRICHMENT_RETRY_MISSES_DAYS`, `0` for never. A match is
durable. A lookup a source failed (a timeout, a server error, a page
where an answer was promised) is not a miss: it stays owed and is asked
once more on the next pass, after that pass's new targets, which settles
it even if it fails again, or as it stands if a week goes by with no
pass asking. One MusicBrainz gives no answer to, in the lookups that are
its alone, leaves its target as it was, due until it does answer. A
source that fails three times in a row sits out the rest
of the pass, the slots it serves marked as misses on the targets after
it, and a phase left with no source still answering stops early; the
last run reports both. To ask sooner, `forcePhases` on the enrichment
run re-asks the named phases alone, which is how a provider added after
the markers settled is asked about them, and `force` re-asks everything.
The nightly schedule above therefore reaches what is new and, once a
window passes, what stayed missing.

That fetch previews before it applies. The editor's Fetch button asks
`POST /items/{pid}/enrich/preview` what the providers would change -
field diffs and the cover image, each naming its provider, plus the
reasons for what was skipped - and shows the answer as a sheet.
Applying passes the previewed proposal back, and the server commits
exactly those values rather than fetching fresh ones a moment later:
what was approved is what lands, with the local guards re-run so a
field locked or filled since the preview is skipped, never
overwritten. The catalog's key-free built-ins cannot be previewed, but
for a cover asked for by its release (below): their fetch and write are
one engine pass, so they run fill-when-empty when the apply lands, and
the sheet says so; an empty preview offers the
fetch for exactly that reason. An item marked unofficial is left out of
that pass, and the fetch's answer says so: the pass matches by name,
and would give an edit the official release's cover. For a track whose
album or release group has a MusicBrainz ID, the cover is asked for by
that first, the Cover Art Archive ahead of the cover providers as an
approval asks, and by the album's name after. Otherwise the fetch keeps
the source order: a want that a switched-on built-in ranks ahead of
this server's providers for is left to that pass, which asks the
built-in first and the rest after it. The bodyless `enrichItem` stays
as the blind one-shot for older clients.

### When a source does not answer

WaxDeck gives a source ten seconds to connect and fifteen to send
something, so a slow picture that keeps arriving is not cut short, up to
a minute. One that says it is busy is asked again when it says so. After
three failures in a row the source is left alone for a minute, and twice
as long after each failure from then on, up to half an hour. What runs in
the background waits meanwhile and nothing is lost: an entry waiting to
be identified keeps its tries for the first two hours MusicBrainz is
away, and covers, credits and genres that approvals wait for are asked
for later. What you
wait for yourself, such as **Fetch metadata** or **Fill in from the
release**, still asks, but for a search in the review queue, which waits
as well. The **Enrichment** screen says since when a source
has not answered and when it is asked next, and the dashboard shows a
tile while there is one. The catalog's own pass asks its built-in
sources by itself and keeps to its own rules, above.
