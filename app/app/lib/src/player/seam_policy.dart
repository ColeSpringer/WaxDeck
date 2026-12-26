import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import '../settings/transitions.dart';

/// What is heard between [from] and [into] when the queue passes from one to
/// the other by itself, or null where nothing is to be prepared.
///
/// Two tracks follow the music setting, and anything beside spoken word the
/// spoken one, which has no crossfade. Neighbours on one album are joined
/// rather than faded: the record already says how one runs into the next.
///
/// [stopArmed] is a stop at the end of [from], or past it: the listener asked
/// for playback to rest there.
///
/// [endKnown] is whether the player has the length of [from] right. A fade
/// begins by it, and for a file with none in its header it is a guess: too
/// short a one would fade out of the middle of the track.
///
/// A seam the engine cannot pass by ([supports]) falls to the next closest: a
/// crossfade to a gapless join, that to the shortest set silence.
Seam? seamBetween(
  ItemSummary from,
  ItemSummary into, {
  required Transitions transitions,
  required bool stopArmed,
  required bool Function(SeamKind kind) supports,
  bool endKnown = true,
}) {
  if (stopArmed) return null;
  final asked = _wanted(from, into, transitions);
  final wanted = asked is CrossfadeSeam && !endKnown
      ? const Seam.gapless()
      : asked;
  return [
    wanted,
    if (wanted is CrossfadeSeam) const Seam.gapless(),
    const Seam.pause(kStandardPause),
  ].where((seam) => supports(seam.kind)).firstOrNull;
}

/// Whether silence is wanted between [from] and [into], whatever the engine
/// could prepare: what a start that comes after a load is held back for.
bool pausesBetween(
  ItemSummary from,
  ItemSummary into,
  Transitions transitions,
) => _wanted(from, into, transitions) is PauseSeam;

Seam _wanted(ItemSummary from, ItemSummary into, Transitions transitions) {
  const pause = Seam.pause(kStandardPause);
  if (from.mediaType != MediaType.music || into.mediaType != MediaType.music) {
    return switch (transitions.spoken) {
      SpokenTransition.gapless => const Seam.gapless(),
      SpokenTransition.standard => pause,
    };
  }
  return switch (transitions.music) {
    MusicTransition.standard => pause,
    MusicTransition.crossfade when !_neighbours(from, into) => Seam.crossfade(
      transitions.crossfade,
    ),
    MusicTransition.crossfade ||
    MusicTransition.gapless => const Seam.gapless(),
  };
}

/// Whether [into] is the track after [from] on the same album, the first of
/// the next disc included. A disc nobody numbered is the first. The server
/// joins the same ones in a queue it renders (`seam.go`).
bool _neighbours(ItemSummary from, ItemSummary into) {
  final album = from.albumPid;
  final track = from.trackNumber;
  final next = into.trackNumber;
  if (album == null || album != into.albumPid) return false;
  if (track == null || next == null) return false;
  final disc = from.discNumber ?? 1;
  final nextDisc = into.discNumber ?? 1;
  return nextDisc == disc
      ? next == track + 1
      : nextDisc == disc + 1 && next == 1;
}
