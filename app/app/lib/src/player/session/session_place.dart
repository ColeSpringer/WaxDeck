part of '../playback_session.dart';

/// A place to write, and the count of what had moved the item when it was
/// read there ([PlaybackSession._stirs]).
typedef _Place = ({int ms, int stirs});

/// The item's place: what is written for it as it stands, ends or is left.
extension _SessionPlace on PlaybackSession {
  bool get _isMusic => item.mediaType == MediaType.music;

  /// A track short of a long one ([isLongTrack]), which keeps no place once
  /// it is left.
  bool get _isShortTrack =>
      _isMusic && !isLongTrack(item.mediaType, item.durationMs);

  /// Where [stored] says the item was left: its head for a finished one. A
  /// track has no finished state, so the flag an older release left on one
  /// says nothing.
  int _placeIn(PlayState stored) =>
      stored.finished && !_isMusic ? 0 : stored.positionMs;

  /// Notes the place the item had before this sitting. The first word on it
  /// stands: a read that answers late never undoes a replay's.
  void _hadPlace(PlayState stored) => _placeBefore ??= _placeIn(stored);

  /// Reads the place the item had before this sitting, for a start that did
  /// not read it itself, and never in that start's way: one left before the
  /// answer has no earlier place to go back to.
  Future<void> _readPlaceBefore() async {
    if (_isBook || _isShortTrack || _placeBefore != null) return;
    PlayState? stored;
    if (_reach != _Reach.out) {
      try {
        stored = await repository.getPlayState(item.pid);
      } on WaxDeckApiException {
        // The mirror's, below.
      }
    }
    stored ??= await sync?.localPlayState(item.pid);
    if (stored != null) _hadPlace(stored);
  }

  /// The item reached its end at display position [atMs], and has ended
  /// whatever lets it go afterwards, until a seek or a replay takes it up
  /// again.
  void _end(int atMs) => _endedMs = atMs;

  /// The place to write for an item standing at [standingMs]: its head for
  /// a track that ended, its end for anything else that did.
  _Place _placeAt(int standingMs) => (
    ms: switch (_endedMs) {
      null => standingMs,
      final end => _isMusic ? 0 : end,
    },
    stirs: _stirs,
  );

  /// Whether a write of [place] would say nothing, or something it should
  /// not: the item was marked played while it played, or it stands where it
  /// was found or where the last write left it, and another device may have
  /// moved on since. A paused engine can settle a little off where it said
  /// it stood, which is no move; a head and an end are exact.
  bool _nothingToWrite(_Place place) {
    if (_placeHeld || !_moved) return true;
    final landed = _placeLanded;
    if (landed == null) return false;
    if (place.ms == landed.ms) return true;
    return place.stirs == landed.stirs &&
        place.ms != 0 &&
        _endedMs == null &&
        (place.ms - landed.ms).abs() < PlaybackSession._settleSlackMs;
  }

  /// Whether [placeMs] is part way through an item, so that one finished
  /// before is being played again: the server's own rule, for the mirror a
  /// queued place reaches ahead of it. A track at any place, anything else
  /// from [PlaybackSession._heardEnoughMs] in to its last hundredth.
  bool _playedAgain(int placeMs) {
    if (_endedMs != null) return false;
    if (_isMusic) return true;
    final length = item.durationMs;
    return placeMs >= PlaybackSession._heardEnoughMs &&
        (length <= 0 || placeMs < length - length ~/ 100);
  }
}
