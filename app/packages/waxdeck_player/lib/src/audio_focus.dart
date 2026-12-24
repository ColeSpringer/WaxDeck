import 'dart:async';

import 'package:audio_session/audio_session.dart';

/// What the platform does to the sound of an app that is not the only one
/// making any.
enum AudioFocusChange {
  /// Something short wants to be heard over this app (Android 7 only: later
  /// versions turn the app down themselves and say nothing).
  duckBegan,

  duckEnded,

  /// Something else has the output: a call, another player.
  interrupted,

  /// The interruption is over and what it stopped may go on.
  interruptionEnded,

  /// The interruption is over, and what it stopped stays stopped.
  interruptionEndedForGood,

  /// The headphones came out, and the sound would go on through the
  /// speaker.
  becameNoisy,
}

/// The platform's audio session, held once for the whole app.
abstract interface class AudioFocus {
  /// Asks for the output before a start; false when the platform keeps it
  /// (a call under way).
  Future<bool> activate();

  Stream<AudioFocusChange> get changes;

  Future<void> dispose();
}

/// [AudioFocus] over the audio_session plugin, the only file that names it.
class SessionAudioFocus implements AudioFocus {
  SessionAudioFocus() {
    unawaited(_listen());
  }

  final _changes = StreamController<AudioFocusChange>.broadcast();
  final _subscriptions = <StreamSubscription<Object?>>[];

  Future<void> _listen() async {
    final session = await AudioSession.instance;
    if (_changes.isClosed) return;
    _subscriptions
      ..add(
        session.interruptionEventStream.listen(
          (event) => _say(switch ((event.type, event.begin)) {
            (AudioInterruptionType.duck, true) => AudioFocusChange.duckBegan,
            (AudioInterruptionType.duck, false) => AudioFocusChange.duckEnded,
            (_, true) => AudioFocusChange.interrupted,
            (AudioInterruptionType.pause, false) =>
              AudioFocusChange.interruptionEnded,
            (AudioInterruptionType.unknown, false) =>
              AudioFocusChange.interruptionEndedForGood,
          }),
        ),
      )
      ..add(
        session.becomingNoisyEventStream.listen(
          (_) => _say(AudioFocusChange.becameNoisy),
        ),
      );
  }

  void _say(AudioFocusChange change) {
    if (!_changes.isClosed) _changes.add(change);
  }

  @override
  Future<bool> activate() async =>
      (await AudioSession.instance).setActive(true);

  @override
  Stream<AudioFocusChange> get changes => _changes.stream;

  @override
  Future<void> dispose() async {
    for (final subscription in _subscriptions) {
      await subscription.cancel();
    }
    await _changes.close();
  }
}
