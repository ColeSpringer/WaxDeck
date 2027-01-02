part of '../playback_session.dart';

/// The part of a book that follows the loaded one, as [prepareNextPart] put
/// it behind it: from the server's [info], or a [local] copy.
typedef _NextPart = ({
  String url,
  PlayInfo? info,
  LocalPlayback? local,
  int index,
  int count,
  int startMs,
  int durationMs,
});

/// What cannot be prepared behind another item, and starts by loading.
class _Unprepared implements Exception {
  const _Unprepared();
}

/// Getting ahead of the end of what plays: this item prepared behind another,
/// and the parts of one book behind each other. Whoever holds the engine's
/// one place behind the loaded item calls these, and hears the crossing.
extension SessionAhead on PlaybackSession {
  /// Opens this item behind the one playing, to be passed into by [seam], in
  /// place of [start]: what it plays from, its place and its speed are worked
  /// out the same way, and nothing playing is touched. [takeOver] follows the
  /// crossing, and a session never crossed into is disposed.
  ///
  /// False where only a load can start it right: a stream the server encodes
  /// as it goes, which cannot begin part way through, an episode whose place
  /// lies past the length its feed gives, which the audio's own length
  /// decides, or a server that did not answer.
  Future<bool> prepare(Seam seam) async {
    _behind = seam;
    // It is to sound, so a server that keeps it waiting is given up on for a
    // downloaded copy as a start would.
    _resumeWanted = true;
    try {
      await _open(autoplay: true);
      return !_disposed;
    } on _Unprepared {
      return false;
    } on Object catch (error) {
      debugPrint('not prepared: $error');
      return false;
    } finally {
      _resumeWanted = false;
      _loadTarget = null;
    }
  }

  /// Takes the engine over once it has crossed into what [prepare] put behind
  /// the item before this one, which plays on.
  void takeOver() {
    PlaybackSession._engineOwners[engine] = this;
    _behind = null;
    final speed = _configuredSpeed();
    if (engine.speed != speed) unawaited(engine.setSpeed(speed));
    _lastPosition = engine.position;
    _loaded = true;
    _watchEngine();
    if (trimEnabled.value) unawaited(_loadSkipMap());
    if (_configFailed) _keepWaiting();
    if (engine.playing) _onPlayingChanged(true);
    _hearLostFailure();
  }

  /// The downloaded copy the item plays from, null for the server's stream.
  LocalPlayback? get copyPlayed => _info == null ? _copy ?? _localParts : null;

  /// Whether playback rests where the loaded media ends, for a stop armed
  /// there: nothing is to follow it. A stop further into a book is a later
  /// part's.
  bool get stopsAtEnd {
    final stop = _stopAtMs;
    if (stop == null) return false;
    final end = _mediaEndMs;
    return end == null ||
        stop >= end - PlaybackSession._stopSlackMs &&
            (stop <= end + PlaybackSession._stopSlackMs || !_hasNextPart);
  }

  /// Whether the item is over before its media is, at an outro still ahead.
  bool get endsEarly => !_outroFired && _outroCutoffMs != null;

  /// Whether a load of this session's own is under way.
  bool get isMoving => _busy;

  /// Settles once none is.
  Future<void> get landed async {
    if (_busy) await _landed?.future;
  }

  /// Whether the book has a part after the loaded one.
  bool get hasNextPart => _hasNextPart;

  /// What is left to play of the loaded part.
  Duration get leftOfPart =>
      Duration(milliseconds: _partStartMs + _loadedDurationMs) -
      displayPosition;

  /// Prepares the book's next part behind the loaded one, to run on into with
  /// nothing between them. Answers whether it did; a part it could not is
  /// loaded as the one before it ends.
  Future<bool> prepareNextPart() async {
    if (_disposed || _busy || !_hasNextPart) return false;
    final index = _partIndex! + 1;
    if (_unpreparedPart == index) return false;
    final loads = _loadsBegun;
    final boosted = _boostOn;
    final part = await _resolveNextPart(index);
    if (part == null) {
      _unpreparedPart = index;
      return false;
    }
    // Moved, or its effects changed, while the part was resolving.
    if (_disposed || _busy || _loadsBegun != loads || _boostOn != boosted) {
      return false;
    }
    await engine.preloadNext(part.url, mimeType: part.info?.mimeType);
    if (_disposed || _loadsBegun != loads) return false;
    _nextPart = part;
    return true;
  }

  /// The part at [index] from where [_loadAt] would load it.
  Future<_NextPart?> _resolveNextPart(int index) async {
    final atMs = _partStartMs + _loadedDurationMs;
    final copy = _copy;
    final local = switch (copy) {
      null => _localParts,
      _ when _copyPlays => _socketUp && !_matchesBook(copy) ? null : copy,
      _ => _socketUp ? null : _localParts,
    };
    if (local != null && local.sequenced) {
      final at = local.partAt(atMs);
      if (at.index != index) return null;
      return (
        url: Uri.file(at.part.path).toString(),
        info: null,
        local: local,
        index: index,
        count: local.parts.length,
        startMs: at.startMs,
        durationMs: at.part.durationMs ?? 0,
      );
    }
    final PlayInfo info;
    try {
      info = await _mint(atMs);
    } on WaxDeckApiException {
      return null;
    }
    if (!info.seekable || info.partIndex != index) return null;
    return (
      url: info.url,
      info: info,
      local: null,
      index: index,
      count: info.partCount ?? index + 1,
      startMs: info.partStartMs ?? atMs,
      durationMs: info.durationMs,
    );
  }

  /// The engine ran on into the part [prepareNextPart] put behind the loaded
  /// one: the book's timeline moves to it, the listen going on.
  void enterNextPart() {
    final part = _nextPart;
    _nextPart = null;
    if (part == null || _disposed) return;
    _localParts = part.local;
    _moveTimeline(
      info: part.info,
      durationMs: part.durationMs,
      partIndex: part.index,
      partCount: part.count,
      partStartMs: part.startMs,
    );
    _newPart();
    _stirs++;
    final stop = _stopAtMs;
    if (stop != null && stop <= part.startMs + PlaybackSession._stopSlackMs) {
      // In the part left, past the last position it told: the book rests
      // here, the next play starting this one.
      _stopAtMs = null;
      unawaited(_stopHere(part.startMs));
      return;
    }
    unawaited(_checkpointMs(part.startMs));
  }
}
