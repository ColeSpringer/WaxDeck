import 'dart:async';

import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

/// A [DeckedEngine] over two [FakeEngine]s and a clock the test moves: the
/// decks' media, the engine's timers and its own measure of time all pass
/// together, and nothing passes by itself.
class DeckRig {
  DeckRig({
    FakeEngine? first,
    FakeEngine? second,
    Duration mediaDuration = const Duration(minutes: 2),
    double Function(double gain)? curve,
    bool isWeb = false,
    FutureOr<bool> keepsLevel = true,
  }) : first = first ?? FakeEngine(mediaDuration: mediaDuration),
       second = second ?? FakeEngine(mediaDuration: mediaDuration) {
    engine = DeckedEngine.withDecks(
      this.first,
      this.second,
      focus: focus,
      curve: curve ?? (gain) => gain,
      timer: _startTimer,
      clock: () => _now,
      isWeb: isWeb,
      keepsLevel: keepsLevel,
    );
  }

  final FakeEngine first;
  final FakeEngine second;
  final FakeAudioFocus focus = FakeAudioFocus();
  late final DeckedEngine engine;

  Duration _now = Duration.zero;
  final List<_RigTimer> _timers = <_RigTimer>[];

  List<FakeEngine> get decks => [first, second];

  /// The deck whose item is the loaded one, told by which holds [url].
  FakeEngine holding(String url) =>
      decks.singleWhere((deck) => deck.loadedUrl == url);

  Timer _startTimer(Duration after, void Function() fire) {
    final timer = _RigTimer(
      _now + (after > Duration.zero ? after : Duration.zero),
      fire,
    );
    _timers.add(timer);
    return timer;
  }

  /// Lets [wall] pass in steps that stop at every timer due and every item's
  /// end, so whatever either sets off starts on time.
  Future<void> elapse(Duration wall) async {
    var left = wall;
    await _settle();
    while (left > Duration.zero) {
      var step = left;
      for (final timer in _timers) {
        final due = timer.due - _now;
        if (due < step) step = due;
      }
      for (final deck in decks) {
        final end = deck is EarlyEnd ? deck.playsTo : deck.duration;
        if (!deck.playing || end == null) continue;
        final due = (end - deck.position) * (1 / deck.speed);
        if (due > Duration.zero && due < step) step = due;
      }
      if (step < const Duration(microseconds: 1)) {
        step = const Duration(microseconds: 1);
      }
      _now += step;
      left -= step;
      for (final deck in decks) {
        deck.advance(step);
      }
      await _settle();
    }
  }

  Future<void> _settle() async {
    // Everything the last step set off reaches its listeners first.
    await Future<void>.delayed(Duration.zero);
    while (true) {
      _timers.removeWhere((timer) => !timer.isActive);
      final due = _timers.where((timer) => timer.due <= _now).toList()
        ..sort((a, b) => a.due.compareTo(b.due));
      if (due.isEmpty) return;
      due.first.expire();
      await Future<void>.delayed(Duration.zero);
    }
  }

  /// How long each timer still running has to go: none once nothing is under
  /// way.
  List<Duration> get timersRunning => [
    for (final timer in _timers)
      if (timer.isActive) timer.due - _now,
  ];

  Future<void> dispose() => engine.dispose();
}

/// A player that says its item ended [early]: what it played by then is that
/// much short of the length it gives.
class EarlyEnd extends FakeEngine {
  EarlyEnd(this.early, {required super.mediaDuration});

  final Duration early;

  Duration? get playsTo => super.duration;

  @override
  Duration? get duration {
    final played = playsTo;
    return played == null ? null : played + early;
  }

  @override
  Duration get position => processingState == EngineProcessingState.completed
      ? duration!
      : super.position;
}

class _RigTimer implements Timer {
  _RigTimer(this.due, this._fire);

  final Duration due;
  final void Function() _fire;

  @override
  bool isActive = true;

  @override
  int tick = 0;

  void expire() {
    isActive = false;
    tick++;
    _fire();
  }

  @override
  void cancel() => isActive = false;
}

/// The audio session as a test plays it.
class FakeAudioFocus implements AudioFocus {
  final _changes = StreamController<AudioFocusChange>.broadcast();

  int activations = 0;

  /// What the next [activate] answers.
  bool grant = true;

  /// Holds the next [activate] open. One-shot.
  Completer<void>? gate;

  void say(AudioFocusChange change) => _changes.add(change);

  @override
  Future<bool> activate() async {
    activations++;
    final held = gate;
    gate = null;
    await held?.future;
    return grant;
  }

  @override
  Stream<AudioFocusChange> get changes => _changes.stream;

  @override
  Future<void> dispose() => _changes.close();
}
