import 'package:flutter_riverpod/flutter_riverpod.dart';

import 'playback_session.dart';

/// Tracks the playback session currently on screen, so loosely coupled
/// surfaces (a transcript cue tapping into the live player) can reach it
/// without threading the object through every route.
///
/// A plain service object on purpose: registration happens inside widget
/// lifecycles where provider state mutations are not allowed, and no one
/// needs change notifications; consumers read the current value at tap
/// time.
class CurrentSessionRegistry {
  PlaybackSession? _current;

  /// The last session let go, until another registers: a retry of its item
  /// carries on from it, and a mark made meanwhile is that one's too.
  PlaybackSession? _last;

  /// The session currently on screen, if any.
  PlaybackSession? get current => _current;

  void register(PlaybackSession session) {
    _current = session;
    _last = null;
  }

  /// Clears the registration, but only if [session] is still the one
  /// registered: a newer player screen must not be unregistered by an
  /// older one tearing down late.
  void unregister(PlaybackSession session) {
    if (!identical(_current, session)) return;
    _current = null;
    _last = session;
  }

  /// Runs [mark], a write that says [pid] is played or finished: through
  /// the session playing it, or that last did, whose next place, or a
  /// retry's, would take the mark back ([PlaybackSession.markedBy]).
  Future<T> marking<T>(String pid, Future<T> Function() mark) =>
      _of(pid)?.markedBy(mark) ?? mark();

  /// The mark on [pid] was undone.
  void takeBackMark(String pid) => _of(pid)?.takeBackMark();

  PlaybackSession? _of(String pid) {
    final session = _current ?? _last;
    return session?.item.pid == pid ? session : null;
  }
}

final currentSessionRegistryProvider = Provider<CurrentSessionRegistry>(
  (ref) => CurrentSessionRegistry(),
);
