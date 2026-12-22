import 'package:waxdeck_api/waxdeck_api.dart';

import '../l10n/l10n.dart';
import '../player/long_track.dart';
import '../player/now_playing_controller.dart';
import '../queue/queue_persistence.dart';
import '../queue/queue_state.dart';

/// A music queue that stopped part way, as Home's Continue listening and
/// the car's Continue folder offer it back.
///
/// [title] is what the queue was built from, and [caption] the track it
/// stopped on. One nothing names goes by that track over its artist, and
/// [tracks] is how many it was among where somebody put it together by
/// hand: behind a tapped song they are the mix the app added.
typedef StoppedQueue = ({
  PlaybackSessionHistoryEntry session,
  String title,
  String? caption,
  int? tracks,
});

/// How many are offered, so that a day of albums does not push the books
/// off.
const _kMost = 3;

/// How close to its last entry's end a queue counts as played out, since
/// what was reported last can fall a little short of the end.
const _kQueueTail = Duration(seconds: 3);

/// The queues among [sessions] to carry on, in their order (the newest
/// first). One with no title is left out: nothing names it, and it stopped
/// on a track gone from the library since.
List<StoppedQueue> stoppedQueues(
  Iterable<PlaybackSessionHistoryEntry> sessions,
  AppLocalizations l10n,
) => sessions
    .where(_leftPartWay)
    .map((session) => _named(session, l10n))
    .where((queue) => queue.title.isNotEmpty)
    .take(_kMost)
    .toList();

/// Whether [session] stopped in the middle of its music. One stopped on
/// something that keeps a place of its own is offered as that item, and one
/// that never moved or ran to its end has nothing to carry on.
bool _leftPartWay(PlaybackSessionHistoryEntry session) {
  final entry = session.currentEntry;
  if (entry == null) return false;
  final durationMs = entry.durationMs ?? 0;
  final type = mediaTypeOfPid(entry.pid);
  if (type != MediaType.music || isLongTrack(type, durationMs)) return false;
  if (session.index == 0 && session.positionMs == 0) return false;
  final playedOut =
      QueueRepeat.fromWire(session.repeat ?? '') == QueueRepeat.off &&
      session.index == session.entries.length - 1 &&
      durationMs > 0 &&
      session.positionMs >= durationMs - _kQueueTail.inMilliseconds;
  return !playedOut;
}

StoppedQueue _named(
  PlaybackSessionHistoryEntry session,
  AppLocalizations l10n,
) {
  final entry = session.currentEntry;
  final track = entry?.title ?? '';
  final count = session.entries.length;
  final source = QueueSource.fromWire(session.source);
  // An item somebody tapped is no name for what came after it.
  final tapped =
      source.kind == QueueSourceKind.single ||
      source.kind == QueueSourceKind.search;
  final name = count == 1 || tapped
      ? null
      : switch (source.kind) {
          QueueSourceKind.unknown => null,
          // Worded from the kind, as `queueProvenance` words it.
          QueueSourceKind.library => l10n.homeContinueLibrary,
          QueueSourceKind.mix when source.label.isEmpty =>
            l10n.discoveryInstantMixTitle,
          _ => source.label.isEmpty ? null : source.label,
        };
  return (
    session: session,
    title: name ?? track,
    caption: switch (name) {
      null => entry?.artist,
      _ => track.isEmpty ? null : track,
    },
    tracks: name == null && count > 1 && !tapped ? count : null,
  );
}

/// Puts [session]'s queue back at the track and position it stopped on,
/// playing.
void resumeStoppedQueue(
  NowPlayingController playback,
  PlaybackSessionHistoryEntry session,
) => playback.restore(
  queueFromSession(session),
  positionMs: restorePosition(session),
  autoplay: true,
);

/// [items] in their order, each of [others] before the first item left
/// longer ago than it. [at] is when an entry was left, null only for an
/// item nobody stamped.
List<T> mergedByAge<T>(
  List<T> items,
  List<T> others,
  DateTime? Function(T entry) at,
) {
  final waiting = <T>[...others]..sort((a, b) => at(b)!.compareTo(at(a)!));
  final out = <T>[];
  for (final item in items) {
    final left = at(item);
    while (waiting.isNotEmpty &&
        (left == null || at(waiting.first)!.isAfter(left))) {
      out.add(waiting.removeAt(0));
    }
    out.add(item);
  }
  return out..addAll(waiting);
}
