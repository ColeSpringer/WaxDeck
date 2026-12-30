# Discovery and listening stats

This page covers sonic discovery (similar tracks, instant mixes,
sonic paths), the listening statistics dashboards, and the year in
review.

## Discovery works with zero setup

Every discovery surface has a metadata baseline that needs nothing
beyond your library: instant mixes and similar-tracks lists blend the
seed's genre and artist neighborhoods with a slice of the wider
catalog. Responses carry a `basis` field (`metadata` or `sonic`) so
clients can tell which engine answered.

As the server's background analysis works through the library (on by
default; see [sonic analysis](similarity-worker.md)), the same
surfaces upgrade to sonic answers: every analyzed track carries an
audio embedding, similarity is measured on the sound itself, and two
extra things become possible that metadata cannot do at all: the
adventurousness knob gets real teeth, and sonic paths exist.

## Instant mixes

`POST /api/v1/mixes/instant` builds a mix from a seed: a track pid, an
artist pid, an album pid, or a genre name. An album seed anchors on its
own tracks, addressed by entity identity rather than a display-string
match. A track with several genres belongs to each of them, so a Rock
mix draws on "Rock; Dub" too. In the apps it is the "Instant mix" action
on the playing track, the item menus on track rows, the artist and genre
cards on home, and the album screen's overflow and album rows, which
seed by the album pid.

The `adventurousness` knob (0 to 1) controls how far the mix wanders.
At 0 a sonic mix hugs the seed's closest neighbors; at 1 it samples
far into the neighborhood. On the metadata baseline the knob loosens
the genre bound instead, mixing in more of the wider catalog.

Mixes are computed fresh per request and never persisted. For endless
radio, request another mix and pass what already played in
`excludePids`. The response's `excluded` count says how many candidates
that list dropped, which is what tells an empty mix whose candidates
are all queued apart from a seed with none at all. The apps exclude
only the current track and what is still coming, so played history is
mixable again.

## Similar tracks

`GET /api/v1/items/{pid}/similar` answers tracks similar to a seed
track, most similar first. Sonic when the seed has an embedding, the
metadata baseline otherwise. The seed itself is never in the list.

## Sonic paths

`GET /api/v1/mixes/path?from=&to=` builds a listening path between two
tracks: each hop moves along precomputed nearest-neighbor edges, so
the sequence drifts gradually from the first track's sound to the
second's. Paths are the one surface with no metadata fallback; both
endpoints need embeddings, and without them the request answers
`feature-unavailable`.

Path queries never scan vectors. When the worker posts an embedding,
the server also computes that track's top nearest neighbors into a
graph, and pathfinding is plain traversal over those precomputed
edges. The graph maintains itself incrementally at ingest; deletions
prune edges and lazily repair only the affected nodes.

## Third-party clients

The Subsonic surface serves `getSimilarSongs` and `getSimilarSongs2`
(metadata fallback included, so they always answer), and advertises
the `sonicSimilarity` OpenSubsonic extension with two views:
`getSonicSimilarTracks` (empty rather than a metadata guess when the
seed has no embedding) and `findSonicPath` (`fromId`, `toId`,
optional `length`).

## Listening stats

Every client reports listen sessions with idempotency ids, so plays
are deduplicated across devices and offline replays never
double-count. Radio is the exception, and the reason is that nothing
on a listener's end knows it is playing something the stats can name:
the server's own stream proxy measures a tune-in while it relays it,
checkpointing as it goes so a long listen survives a restart. One row
per connection, so reconnecting counts as a second session while the
time stays right.

Not everything you play is a listen. A music track counts once you have
heard half of it, or four minutes of one up to 30 minutes long, so a
track you skip to the end of does not. A podcast or an audiobook counts
from 30 seconds in one sitting, and a station from 30 seconds tuned in.
History moved in from another service counts what that service called a
finished play, and what it measured without saying so counts by the same
rule. What does not count keeps its time: totals, the time-saved
counter, the days on the heatmap and both streaks take everything you
heard, while the number of listens, the top lists and the session log
hold only what counted. A day of nothing but skipped tracks is therefore
a day with time and no listens.

The stats surface aggregates all of it:

- `GET /api/v1/stats/listening` - listening time over a range (7d to
  all time), bucketed by day, week, or month for charts, split by
  media type, with the time-saved counter (what silence trimming and
  faster playback saved you, as reported by clients). `mediaType`
  (music, podcast, audiobook, or radio) narrows every figure to that
  medium; without it every medium counts.
- `GET /api/v1/stats/heatmap` - a calendar year of per-day listening
  plus streaks. The current streak counts runs ending today or
  yesterday, and streaks cross year boundaries honestly. `mediaType`
  narrows the days and both streaks the same way.
- `GET /api/v1/stats/top` - the most-listened entries of one kind over
  a range. Each kind counts one medium: artists, albums, tracks, and
  genres count music; shows and episodes podcasts; books and authors
  audiobooks; stations radio - so spoken-word hours never drown a music
  chart. A track with several genres counts in full under each. Every
  kind but genres groups by its entity rather than by the name it is
  shown with, so two albums that share a title are two entries and one
  artist credited under two spellings is one. Each entry grouped by an
  entity carries the entity's pid and picture (an artist, author or show
  with no picture of its own draws its most-listened item's); a listen
  whose item has no such entity counts under the name its item gives it,
  in an entry with no pid that draws that item's picture. A picture
  drawn from an item is always one you can open. An entry you cannot
  open now - a track, episode or book in the trash or outside what you
  may see, an artist, album or author none of whose items you may see, a
  show outside your reach - keeps its name and time with no pid and no
  picture. A track, episode, book, or station that has since left keeps
  its time under its pid with no name; in the grouped kinds, a listen
  whose item left or names nothing of the kind counts toward no entry.
- `GET /api/v1/stats/sessions` - the listens that counted, newest first,
  with the reporting client, so "what played on which device when" is
  answerable. Filter by client label.

Whenever your listening record grows - a client's listens are
accepted, or the stream proxy records a tune-in starting or ending -
the server's sync stream carries a `listens` marker, so an open stats
page re-reads.

All calendar bucketing happens in your preferred timezone (the
`timezone` preference; UTC when unset). Sessions store UTC and the
server does the calendar math per user, so a midnight-crossing session
lands on the right day for you, not for the server.

### Track details

The aggregate has a per-track half. `GET /api/v1/items/{pid}/play-state`
carries `playCount` and `lastPlayedAt`: how often you have played one
item and when the latest counted play happened - its own time, whether
it arrived live, late from an offline queue, or in an import of a
history from somewhere else. A play that reaches the server after a
newer one therefore fills in behind it rather than jumping the item to
the top of everything sorted by recency. Marking something played by
hand sets the flags without stamping `lastPlayedAt`, so the stamp reads
as the listening record rather than as the flag's age. It
does raise the count to one, though, so a hand-marked item reads as one
play at an unknown time - which is what the sheet below says, rather
than "never".

In the app, Details in any item's overflow menu opens a sheet holding
both, alongside what the catalog knows about the file: tempo, length,
year, genres, codec, container, sample rate, bitrate, when it entered
the library, and the recording's MusicBrainz ID and ISRC where it
carries them. Every music track list but the queue shows each row's
play count just before its running time, behind a play glyph, and
nothing for a track never played, so an album, an artist's tracks, a
playlist or a search reads as a listening history without opening
anything.

## Year in review

`GET /api/v1/stats/year-in-review` is your listening recap for any
calendar year: totals, the month-by-month shape, top artists, tracks,
genres, shows, books, and authors, the longest streak, the time-saved
counter, and how much joined the library that year. It is always
available and always current (rolling stats, not a December-only
event); ask for any year with data. Its top lists carry pids and
pictures the way `/stats/top` does.

`GET /api/v1/stats/server-year-in-review` is the same recap for the
whole server, aggregated across users; its top artists, tracks and
genres leave out what you cannot see. Participation is opt-out: the
`sharedStatsOptOut` preference removes your listening from every
server-wide figure while leaving your personal stats untouched. Each
participant's sessions are bucketed in their own timezone.
