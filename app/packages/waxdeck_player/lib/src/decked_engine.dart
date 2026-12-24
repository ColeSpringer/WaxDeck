import 'dart:async';
import 'dart:math';

import 'package:flutter/foundation.dart';

import 'audio_engine_port.dart';
import 'audio_focus.dart';
import 'just_audio_engine.dart';
import 'web/element_level.dart';

/// Starts a timer, as [Timer.new] does.
typedef StartTimer = Timer Function(Duration after, void Function() fire);

/// [AudioEnginePort] over two players ("decks"), which is what a silence or
/// an overlap between two items takes: one player plays its list end to end
/// and nothing else.
///
/// The active deck holds the loaded item, and everything the port reads is
/// its. The spare one is idle, holds the item prepared to follow, paused, or
/// plays out the last seconds of the item a crossfade left. Crossing over
/// swaps the two.
///
/// A gapless seam at the head of the next item, at the speed playing, stays
/// on the active deck where that player has a window of its own
/// ([AudioEnginePort.supportsSeam]): nothing joins two items as closely as
/// the platform's own list. Every other seam is a hand-over.
///
/// The item prepared waits at level zero and is given its level the moment
/// the one before it ends, ahead of any silence. Safari plays an element
/// nobody has touched only within a second of the end of one that was, and a
/// play that comes after a second of silence is too late. Within that second
/// a new level counts as the touch, for good. Both elements cannot be
/// touched in the listener's first press instead: just_audio makes a new
/// one at every load.
///
/// Every event of a deck reaches this a microtask after what it tells of,
/// and a reader in between (the media session, a checkpoint) must not see a
/// player that ended with the next item waiting read as a stop. So nothing
/// here is a copy of what a deck last said: the getters work it out from the
/// decks and what is prepared ([_ending]), and the streams say what they
/// answer whenever it may have moved ([_publish]).
class DeckedEngine implements AudioEnginePort {
  /// The app's engine: two players on the platform's audio session.
  DeckedEngine()
    : this.withDecks(
        JustAudioEngine.deck(),
        JustAudioEngine.deck(),
        focus: SessionAudioFocus(),
        curve: platformVolumeFor,
        keepsLevel: elementKeepsLevel(),
      );

  /// The seams this is tested through: decks and a session a test drives,
  /// the volume curve, and the clock that times a silence and a fade.
  @visibleForTesting
  DeckedEngine.withDecks(
    AudioEnginePort first,
    AudioEnginePort second, {
    required this._focus,
    this._curve = _linear,
    this._timer = Timer.new,
    this._clock = _sinceStart,
    this._isWeb = kIsWeb,
    FutureOr<bool> keepsLevel = true,
  }) : _active = _Deck(first),
       _spare = _Deck(second),
       _level = first.volume {
    if (keepsLevel is Future<bool>) {
      unawaited(keepsLevel.then((keeps) => _keepsLevel = keeps));
    } else {
      _keepsLevel = keepsLevel;
    }
    for (final deck in [_active, _spare]) {
      _follow(deck);
    }
    _subscriptions.add(_focus.changes.listen(_onFocus));
  }

  final AudioFocus _focus;

  /// What a player's volume is set to for a gain, where it does not play
  /// the number it is given.
  final double Function(double gain) _curve;
  final StartTimer _timer;
  final Duration Function() _clock;
  final bool _isWeb;

  /// Whether a player keeps the level it is set to. Not known to, until a
  /// page has found out.
  bool _keepsLevel = false;

  _Deck _active;
  _Deck _spare;

  final _subscriptions = <StreamSubscription<Object?>>[];
  final _positions = StreamController<Duration>.broadcast();
  final _durations = StreamController<Duration?>.broadcast();
  final _playings = StreamController<bool>.broadcast();
  final _states = StreamController<EngineProcessingState>.broadcast();
  final _speeds = StreamController<double>.broadcast();
  final _volumes = StreamController<double>.broadcast();
  final _completions = StreamController<void>.broadcast();
  final _boundaries = StreamController<void>.broadcast();
  final _refusals = StreamController<Object>.broadcast();
  final _failures = StreamController<MediaFailure>.broadcast();

  /// The item prepared to follow, from the call that asked for it to the
  /// crossing or to whatever lets it go.
  _Next? _next;

  /// Bumped by whatever decides what is prepared, so a [preloadNext] still
  /// clearing the item before it finds out it was overtaken.
  int _asks = 0;

  /// Bumped by every [load] and [stop], so a load that fails once another
  /// has taken over says nothing of what is loaded.
  int _cuts = 0;

  /// Whether a load has given the prepared item something to follow.
  bool _loaded = false;

  /// The silence between the item that ended and the next.
  _Span? _silence;

  /// The crossfade under way, and what completes as it ends.
  _Span? _fade;
  Completer<void>? _fadeOver;

  /// Fires when what is left of the loaded item is the crossfade behind it.
  Timer? _crossing;

  /// Whether the end the active deck reads has been told, or has led into
  /// the next item: see [_ending].
  bool _told = false;

  /// A start that has been taken and has not reached the deck yet, waiting
  /// on the audio session or on a seek out of a silence. The engine reads
  /// playing from the press on.
  Object? _starting;

  /// The transport's last word: whether it asked for sound. A start that was
  /// refused asked for nothing.
  bool _wanted = false;

  /// An interruption paused this, so its end may start it again.
  bool _interrupted = false;

  /// The listener's level, which no fade and no duck moves.
  double _level;

  /// What a duck leaves of it.
  double _duck = 1;

  /// Where the loaded item last said it was, and when: what tells how much
  /// of it is still to be heard once its player says it ended.
  ({Duration at, Duration when})? _heard;

  /// What the streams last said.
  bool _saidPlaying = false;
  EngineProcessingState _saidState = EngineProcessingState.idle;
  Duration? _saidDuration;
  double _saidSpeed = 1;

  bool _disposed = false;

  // ---- What it reads.

  /// The active deck has ended and its end has not been dealt with: it is on
  /// its way here as an event, or one of the verbs gets to it first
  /// ([_meetEnd]).
  bool get _ending =>
      !_told &&
      _silence == null &&
      _active.engine.processingState == EngineProcessingState.completed;

  /// Whether the prepared item can be started now.
  bool get _canFollow {
    final next = _next;
    if (next == null || !next.ready) return false;
    return switch (_spare.engine.processingState) {
      EngineProcessingState.ready => true,
      // A browser says it stalled over a buffer that covers it, and nothing
      // when it goes on.
      EngineProcessingState.loading => _isWeb,
      _ => false,
    };
  }

  /// The loaded item is over and the next one follows: nothing has stopped.
  bool get _passing => _silence != null || (_ending && _canFollow);

  @override
  bool get playing {
    if (_starting != null) return true;
    final silence = _silence;
    if (silence != null) return !silence.held;
    return _passing ? _wanted : _active.engine.playing;
  }

  @override
  EngineProcessingState get processingState =>
      _passing ? EngineProcessingState.ready : _active.engine.processingState;

  @override
  Duration get position {
    final at = _active.engine.position;
    return _passing ? _active.engine.duration ?? at : at;
  }

  @override
  Duration? get duration => _active.engine.duration;

  @override
  Duration get bufferedPosition =>
      _passing ? position : _active.engine.bufferedPosition;

  @override
  double get speed => _active.engine.speed;

  @override
  double get volume => _level;

  @override
  bool get seeksWithinUnrangedStream =>
      _active.engine.seeksWithinUnrangedStream;

  @override
  bool get playsHls => _active.engine.playsHls;

  /// Every seam, save two in a browser. A background tab's timers fire once
  /// a second at best, which is no ramp for a crossfade. And where a page
  /// cannot set a level (iOS), Safari would refuse the play at the end of a
  /// silence: an item loaded as the one before it ends is let play instead.
  @override
  bool supportsSeam(SeamKind kind) => switch (kind) {
    SeamKind.gapless => true,
    SeamKind.pause => _keepsLevel,
    SeamKind.crossfade => !_isWeb,
  };

  /// The decks are asked for theirs once somebody asks for this: a player
  /// asked for its position tells it many times a second until it goes, and
  /// a station, whose place nobody follows, is to cost none of that.
  @override
  late final Stream<Duration> positionStream = _replaying(
    _positions,
    () => position,
    asked: _followPositions,
  );

  @override
  late final Stream<Duration?> durationStream = _replaying(
    _durations,
    () => duration,
  );

  @override
  late final Stream<bool> playingStream = _replaying(_playings, () => playing);

  @override
  late final Stream<EngineProcessingState> processingStateStream = _replaying(
    _states,
    () => processingState,
  );

  @override
  late final Stream<double> speedStream = _replaying(_speeds, () => speed);

  @override
  late final Stream<double> volumeStream = _replaying(_volumes, () => volume);

  @override
  Stream<void> get completed => _completions.stream;

  @override
  Stream<void> get itemBoundary => _boundaries.stream;

  @override
  Stream<Object> get playbackRefused => _refusals.stream;

  @override
  Stream<MediaFailure> get mediaFailed => _failures.stream;

  /// [changes], each listener first told what [now] reads, as just_audio's
  /// own streams do.
  static Stream<T> _replaying<T>(
    StreamController<T> changes,
    T Function() now, {
    void Function()? asked,
  }) => Stream<T>.multi((listener) {
    asked?.call();
    listener.add(now());
    final told = changes.stream.listen(
      listener.addSync,
      onDone: listener.closeSync,
    );
    listener.onCancel = told.cancel;
  }, isBroadcast: true);

  // ---- What it is asked to do.

  @override
  Future<void> load(
    String url, {
    String? mimeType,
    Duration? initialPosition,
    Duration? clipStart,
    Duration? clipEnd,
  }) async {
    final cut = _cut();
    _loaded = true;
    // The deck stops what it holds before it waits for anything.
    final loading = _active.engine.load(
      url,
      mimeType: mimeType,
      initialPosition: initialPosition,
      clipStart: clipStart,
      clipEnd: clipEnd,
    );
    _publish();
    try {
      await loading;
    } on Object {
      if (cut == _cuts) _loaded = false;
      rethrow;
    } finally {
      _publish();
    }
  }

  @override
  Future<void> preloadNext(
    String url, {
    String? mimeType,
    Duration? clipStart,
    Duration? clipEnd,
    Seam seam = const Seam.gapless(),
    Duration? initialPosition,
    double? speed,
  }) async {
    if (!_loaded || !supportsSeam(seam.kind)) return;
    final ask = ++_asks;
    await _dropNext();
    if (ask != _asks) return;
    final at = initialPosition ?? Duration.zero;
    final active = _active.engine;
    if (seam is GaplessSeam &&
        at <= Duration.zero &&
        (speed == null || speed == active.speed) &&
        active.supportsSeam(SeamKind.gapless)) {
      _next = _Next(seam, speed: speed, inWindow: true);
      await active.preloadNext(
        url,
        mimeType: mimeType,
        clipStart: clipStart,
        clipEnd: clipEnd,
      );
      return;
    }
    final next = _next = _Next(seam, at: at, speed: speed);
    unawaited(
      _prepare(
        next,
        (deck) => deck.load(
          url,
          mimeType: mimeType,
          initialPosition: at > Duration.zero ? at : null,
          clipStart: clipStart,
          clipEnd: clipEnd,
        ),
      ),
    );
    await next.answered.future;
  }

  @override
  Future<void> clearPreload() {
    _asks++;
    return _dropNext();
  }

  @override
  Future<void> play() async {
    // Ahead of the wish for sound, so that an end the listener was paused
    // at is started from as any other start is.
    _meetEnd();
    _wanted = true;
    _interrupted = false;
    if (playing) return;
    final start = _starting = Object();
    _publish();
    final bool granted;
    try {
      granted = await _focus.activate();
    } on Object catch (refusal) {
      if (!identical(_starting, start)) return;
      _starting = null;
      _wanted = false;
      _publish();
      if (!_refusals.isClosed) _refusals.add(refusal);
      return;
    }
    if (!identical(_starting, start)) return;
    if (!granted) {
      _starting = null;
      _wanted = false;
      _publish();
      return;
    }
    // The output is this app's again. Android says nothing more of a duck
    // that an interruption replaced.
    _setDuck(1);
    await _go(start);
  }

  @override
  Future<void> pause() {
    _interrupted = false;
    return _hold();
  }

  @override
  Future<void> seek(Duration position) async {
    _meetEnd();
    if (_silence != null) return _takeUpAgain(position);
    final moving = _active.engine.seek(position);
    if (_fade != null) _endFade();
    _moved();
    await moving;
    // An item taken back from its end and on to it again has ended with no
    // word of it: mpv never left that state.
    _meetEnd();
  }

  @override
  Future<void> stop() async {
    _cut();
    final stopping = _active.engine.stop();
    _publish();
    await stopping;
    await _spare.freed;
  }

  @override
  Future<void> setSpeed(double speed) async {
    final next = _next;
    final setting = _active.engine.setSpeed(speed);
    if (next != null && next.onDeck && next.speed == null) {
      _quietly(_spare.engine.setSpeed(speed));
    }
    await setting;
  }

  @override
  Future<void> setVolume(double volume) async {
    final before = _level;
    final deck = _active;
    _level = volume;
    if (!_volumes.isClosed) _volumes.add(volume);
    final level = deck.level = _levelOf(deck);
    final setting = deck.engine.setVolume(level);
    _write(_spare);
    try {
      await setting;
    } on Object {
      deck.level = null;
      // Unless it has been moved again since.
      if (_level == volume) {
        _level = before;
        if (!_volumes.isClosed) _volumes.add(before);
      }
      _write(_active);
      _write(_spare);
      rethrow;
    }
  }

  @override
  Future<void> dispose() async {
    _disposed = true;
    _asks++;
    _cuts++;
    _crossing?.cancel();
    _silence?.hold();
    _fade?.hold();
    _next?.answer();
    for (final subscription in _subscriptions) {
      unawaited(subscription.cancel());
    }
    for (final told in <StreamController<Object?>>[
      _positions,
      _durations,
      _playings,
      _states,
      _speeds,
      _volumes,
      _completions,
      _boundaries,
      _refusals,
      _failures,
    ]) {
      unawaited(told.close());
    }
    await Future.wait([
      _active.engine.dispose(),
      _spare.engine.dispose(),
      _focus.dispose(),
    ]);
  }

  // ---- The transport.

  /// Gets the start [start] stands for going, the session having let it:
  /// the rest of a silence, both decks of a fade, or the loaded item.
  Future<void> _go(Object start) async {
    final silence = _silence;
    if (silence != null) {
      _starting = null;
      _runSilence(silence);
      _publish();
      return;
    }
    final fade = _fade;
    if (fade != null) {
      fade.go();
      // An item whose player already said it ended would start again.
      if (_spare.engine.processingState != EngineProcessingState.completed) {
        _quietly(_spare.engine.play());
      }
      _ramp();
    } else {
      // A load or a stop cut it off in the middle of one.
      _unfaded(_active);
    }
    final deck = _active;
    try {
      await deck.engine.play();
    } finally {
      if (identical(_starting, start)) _starting = null;
      // A replay opens the item again before it starts it, and a pause made
      // meanwhile found nothing playing to stop.
      if (!_wanted) _quietly(deck.engine.pause());
      _publish();
      _aim();
    }
  }

  /// Holds whatever is going: the deck, both of them through a fade, or what
  /// is left of a silence.
  Future<void> _hold() async {
    _wanted = false;
    _starting = null;
    _meetEnd();
    final silence = _silence;
    if (silence != null) {
      silence.hold();
      _publish();
      // Its player still takes itself for playing, and times its position.
      await _active.engine.pause();
      return;
    }
    _crossing?.cancel();
    final pausing = _active.engine.pause();
    final fade = _fade;
    if (fade != null) {
      fade.hold();
      _quietly(_spare.engine.pause());
    }
    _publish();
    await pausing;
  }

  /// A seek in the silence: the item that ended is taken up again at
  /// [position], playing on if it was, and what follows it still does.
  Future<void> _takeUpAgain(Duration position) async {
    final silence = _silence!;
    final moving = _active.engine.seek(position);
    if (_active.engine.processingState == EngineProcessingState.completed) {
      // To its end, or as good as that, where it stands already: the silence
      // runs on.
      _moved();
      await moving;
      return;
    }
    final goesOn = !silence.held;
    silence.hold();
    _silence = null;
    _told = true;
    final start = Object();
    if (goesOn) _starting = start;
    _moved();
    try {
      await moving;
    } on Object {
      if (identical(_starting, start)) _starting = null;
      _publish();
      rethrow;
    }
    if (identical(_starting, start)) await _go(start);
  }

  /// What a load and a stop have in common: whatever is under way between
  /// two items is over, and the deck beside the active one is silenced, all
  /// before anything is waited for.
  int _cut() {
    _asks++;
    _wanted = false;
    _interrupted = false;
    _starting = null;
    _silence?.hold();
    _silence = null;
    _letNextGo();
    if (_fade != null) _endFade(raise: false);
    // An end still on its way here is the item's that is going.
    _told = _active.engine.processingState == EngineProcessingState.completed;
    return ++_cuts;
  }

  // ---- The item prepared to follow.

  /// Loads [next] onto the spare deck once that has nothing left to play
  /// out, and leaves it paused there. Whatever overtakes it answers for it.
  Future<void> _prepare(
    _Next next,
    Future<void> Function(AudioEnginePort deck) load,
  ) async {
    final deck = _spare;
    try {
      await _fadeOver?.future;
      if (!identical(_next, next)) return;
      await deck.freed;
      if (!identical(_next, next)) return;
      next.onDeck = true;
      deck.gain = 0;
      _write(deck);
      await load(deck.engine);
      if (!identical(_next, next)) return;
      final speed = next.speed ?? _active.engine.speed;
      if (deck.engine.speed != speed) await deck.engine.setSpeed(speed);
      if (!identical(_next, next)) return;
      next.ready = true;
      _aim();
    } on Object catch (failure) {
      if (!identical(_next, next)) return;
      debugPrint('audio engine: the next item could not be prepared: $failure');
      _letNextGo();
    } finally {
      next.answer();
    }
  }

  /// Drops the prepared item, wherever it is. In the silence before it,
  /// nothing is left to wait for: the item that ended has ended the queue.
  Future<void> _dropNext() async {
    final next = _next;
    if (next == null) return;
    if (next.inWindow) {
      await _active.engine.clearPreload();
      if (identical(_next, next)) _next = null;
      return;
    }
    _letNextGo();
    final silence = _silence;
    if (silence != null) {
      silence.hold();
      _silence = null;
      _finish();
    }
    await _spare.freed;
  }

  void _letNextGo() {
    final next = _next;
    if (next == null) return;
    _next = null;
    _crossing?.cancel();
    if (next.onDeck) _free(_spare);
    next.answer();
  }

  /// Stops [deck], and puts its level back once it has: before then the end
  /// of the item leaving would be heard to jump up. A player that never
  /// answers is not waited for past [_freeGrace].
  void _free(_Deck deck) {
    final stopping = deck.engine.stop();
    final freed = Completer<void>();
    final grace = _timer(_freeGrace, () {
      if (!freed.isCompleted) freed.complete();
    });
    deck.freed = freed.future;
    unawaited(
      stopping.then((_) => _unfaded(deck), onError: (Object _) {}).whenComplete(
        () {
          grace.cancel();
          if (!freed.isCompleted) freed.complete();
        },
      ),
    );
  }

  // ---- From one item into the next.

  /// Deals with the end the active deck reads, once: into the silence or
  /// straight over to the item that follows, or, with none ready, as the end
  /// of the queue.
  void _meetEnd() {
    if (!_ending) return;
    if (!_canFollow) {
      _letNextGo();
      _finish();
      return;
    }
    // Before the silence, not after it: see the class.
    _unfaded(_spare);
    final silence = switch (_next!.seam) {
      PauseSeam(:final length) => length,
      _ => Duration.zero,
    };
    // Moved to its end while paused, it rests there, nothing of it left to
    // be heard: what follows it waits for a play.
    final wait = _wanted ? _unheard() + silence : silence;
    if (wait <= Duration.zero && _wanted) {
      _cross();
      return;
    }
    _crossing?.cancel();
    final span = _silence = _Span(wait, _clock);
    if (_wanted) _runSilence(span);
    _say(_positions, position);
    _publish();
  }

  void _runSilence(_Span silence) {
    silence.go();
    silence.timer = _timer(silence.left, _cross);
  }

  /// How much of the item is still to be heard at the moment its player says
  /// it ended. mpv says so as its decoder runs dry, a third of a second
  /// before the last sample leaves its output, and a next item started then
  /// plays over it. What the last position it gave says is left is the
  /// answer, bounded because a length can be an estimate.
  ///
  /// A browser says so once the last of it is heard, and a hand-over there
  /// waits on no timer: a background tab's can be a second late.
  Duration _unheard() {
    if (_isWeb) return Duration.zero;
    final heard = _heard;
    final length = duration;
    if (heard == null || length == null) return Duration.zero;
    final left = (length - heard.at) * (1 / speed) - (_clock() - heard.when);
    if (left <= Duration.zero) return Duration.zero;
    return left < _longestDrain ? left : _longestDrain;
  }

  /// The end of the queue, which leaves nobody asking for more.
  void _finish() {
    if (_fade != null) _endFade();
    _told = true;
    _wanted = false;
    _interrupted = false;
    if (!_completions.isClosed) _completions.add(null);
    _publish();
  }

  /// Swaps the decks: the prepared item is the loaded one from here on and
  /// plays, the one before it fading out under it for [over].
  void _cross({Duration over = Duration.zero}) {
    if (_disposed) return;
    final next = _next!;
    final from = _active;
    final into = _spare;
    final speed = next.speed ?? from.engine.speed;
    _crossing?.cancel();
    _silence = null;
    _next = null;
    _told = false;
    _active = into;
    _spare = from;
    if (into.engine.speed != speed) _quietly(into.engine.setSpeed(speed));
    if (over > Duration.zero) {
      _fade = _Span(over, _clock)..go();
      _fadeOver = Completer<void>();
      _ramp();
    }
    _write(into);
    _quietly(into.engine.play());
    if (over <= Duration.zero) _free(from);
    _announce();
  }

  /// The active deck walked into the next item by itself.
  void _onWindowCrossing() {
    final next = _next;
    if (next != null && next.inWindow) {
      _next = null;
      // It plays at the rate of the item before it, which may have moved
      // since this one was given its own.
      final speed = next.speed;
      if (speed != null && speed != this.speed) {
        _quietly(_active.engine.setSpeed(speed));
      }
    }
    _told = false;
    _announce();
  }

  /// Tells of the new item before the crossing that made it the loaded one.
  void _announce() {
    _mark();
    _saidDuration = duration;
    _say(_durations, duration);
    _say(_positions, position);
    _publish();
    if (!_boundaries.isClosed) _boundaries.add(null);
    _aim();
  }

  // ---- A crossfade.

  /// Wall time until the crossfade behind the loaded item is due; null when
  /// none is, or while nothing passes.
  Duration? _untilFade() {
    final seam = _next?.seam;
    final length = duration;
    if (seam is! CrossfadeSeam ||
        length == null ||
        _silence != null ||
        _fade != null ||
        !_canFollow ||
        !_active.engine.playing ||
        _active.engine.processingState != EngineProcessingState.ready) {
      return null;
    }
    final next = _next!;
    final into = _spare.engine.duration;
    final fade = crossfadeBetween(
      seam.length,
      from: length * (1 / speed),
      into: into == null ? null : (into - next.at) * (1 / _spare.engine.speed),
    );
    if (fade <= Duration.zero) return null;
    return (length - position) * (1 / speed) - fade;
  }

  /// Sets the timer for the crossfade. Called wherever what is left of the
  /// item may have changed; the timer looks again as it fires, so media that
  /// stood still meanwhile only has it set once more.
  void _aim() {
    _crossing?.cancel();
    _crossing = null;
    if (_disposed) return;
    final left = _untilFade();
    if (left == null) return;
    _crossing = _timer(left > Duration.zero ? left : Duration.zero, () {
      _crossing = null;
      final left = _untilFade();
      if (left == null) return;
      if (left > _closeEnough) {
        _aim();
        return;
      }
      _cross(over: (duration! - position) * (1 / speed));
    });
  }

  /// One step of the crossfade: each deck at its share of the level, at
  /// equal power, until the item left is over and its deck is stopped.
  void _ramp() {
    final fade = _fade;
    if (fade == null) return;
    if (fade.left <= Duration.zero) {
      _endFade();
      return;
    }
    final done = fade.done.inMicroseconds / fade.length.inMicroseconds;
    _active.gain = sin(done * pi / 2);
    _spare.gain = cos(done * pi / 2);
    _write(_active);
    _write(_spare);
    fade.timer = _timer(fade.left < _rampStep ? fade.left : _rampStep, _ramp);
  }

  /// Ends the crossfade where it stands: the item left is silenced, and the
  /// loaded one comes up to its level, unless it is about to go too
  /// ([raise]) and would be heard to jump up first.
  void _endFade({bool raise = true}) {
    _fade?.hold();
    _fade = null;
    _free(_spare);
    if (raise) _unfaded(_active);
    _fadeOver?.complete();
    _fadeOver = null;
  }

  // ---- Levels.

  double _levelOf(_Deck deck) {
    final gain = deck.gain * _duck;
    return gain == 1 ? _level : _level * _curve(gain);
  }

  /// Sets [deck] to its level, unless it has it. One that will not take it
  /// is asked again the next time.
  void _write(_Deck deck) {
    final level = _levelOf(deck);
    if (deck.level == level || _disposed) return;
    deck.level = level;
    unawaited(
      deck.engine.setVolume(level).catchError((Object _) {
        if (deck.level == level) deck.level = null;
      }),
    );
  }

  /// Takes [deck] out of any fade it was in.
  void _unfaded(_Deck deck) {
    deck.gain = 1;
    _write(deck);
  }

  void _setDuck(double duck) {
    _duck = duck;
    _write(_active);
    _write(_spare);
  }

  // ---- The audio session.

  /// What just_audio does for one player, for both. A pause, a play, a stop
  /// or a load in between forgets what an interruption paused.
  void _onFocus(AudioFocusChange change) {
    switch (change) {
      case AudioFocusChange.duckBegan:
        _interrupted = false;
        _setDuck(_duckedTo);
      case AudioFocusChange.duckEnded:
        _interrupted = false;
        _setDuck(1);
      case AudioFocusChange.interrupted:
        if (playing) {
          _quietly(_hold());
          _interrupted = true;
        }
      case AudioFocusChange.interruptionEnded:
        if (_interrupted) _quietly(play());
        _interrupted = false;
      case AudioFocusChange.interruptionEndedForGood:
        _interrupted = false;
      case AudioFocusChange.becameNoisy:
        _quietly(pause());
    }
  }

  // ---- What the decks say.

  void _ifActive(_Deck deck, void Function() tell) {
    if (identical(deck, _active)) tell();
  }

  bool _positionsFollowed = false;

  void _followPositions() {
    if (_positionsFollowed || _disposed) return;
    _positionsFollowed = true;
    for (final deck in [_active, _spare]) {
      _subscriptions.add(
        deck.engine.positionStream.listen(
          (_) => _ifActive(deck, () {
            _mark();
            if (_silence == null) _say(_positions, position);
          }),
        ),
      );
    }
  }

  void _follow(_Deck deck) {
    void ifActive(void Function() tell) => _ifActive(deck, tell);

    final engine = deck.engine;
    _subscriptions.addAll([
      engine.completed.listen((_) => ifActive(_meetEnd)),
      engine.itemBoundary.listen((_) => ifActive(_onWindowCrossing)),
      engine.mediaFailed.listen((failure) => _onFailed(deck, failure)),
      engine.playbackRefused.listen(
        (reason) => ifActive(() {
          _wanted = false;
          _say(_refusals, reason);
        }),
      ),
      for (final stream in <Stream<Object?>>[
        engine.playingStream,
        engine.processingStateStream,
        engine.durationStream,
        engine.speedStream,
      ])
        stream.listen(
          (_) => ifActive(() {
            _mark();
            _publish();
            _aim();
          }),
        ),
    ]);
  }

  void _onFailed(_Deck deck, MediaFailure failure) {
    if (!identical(deck, _active)) {
      // The item prepared is let go; the one fading out is nobody's news.
      if (_next?.onDeck ?? false) _quietly(_dropNext());
      return;
    }
    // It had ended, and what follows it is ready.
    if (_silence != null) return;
    if (_fade != null) _endFade();
    _say(_failures, failure);
    _publish();
  }

  /// Notes where the loaded item is, for [_unheard].
  void _mark() {
    final engine = _active.engine;
    if (engine.processingState == EngineProcessingState.completed) return;
    _heard = (at: engine.position, when: _clock());
  }

  /// The item was moved: says where to, since a deck standing at its end may
  /// not.
  void _moved() {
    _mark();
    _say(_positions, position);
    _publish();
    _aim();
  }

  /// Tells the listeners what has changed in what this reads. Nothing until
  /// an end has been dealt with ([_ending]): it is told before the stop it
  /// makes, and with something to follow there is no stop to tell.
  void _publish() {
    if (_active.engine.processingState != EngineProcessingState.completed) {
      _told = false;
    }
    if (_ending) return;
    if (duration != _saidDuration) {
      _say(_durations, _saidDuration = duration);
    }
    if (speed != _saidSpeed) _say(_speeds, _saidSpeed = speed);
    if (playing != _saidPlaying) _say(_playings, _saidPlaying = playing);
    if (processingState != _saidState) {
      _say(_states, _saidState = processingState);
    }
  }

  static void _say<T>(StreamController<T> to, T what) {
    if (!to.isClosed) to.add(what);
  }

  /// Lets [work] fail unheard: about an item nobody is listening to, or a
  /// refusal the deck reports another way.
  static void _quietly(Future<void> work) =>
      unawaited(work.then((_) {}, onError: (Object _) {}));
}

/// One of the two players, and what is written to its volume.
class _Deck {
  _Deck(this.engine) : level = engine.volume;

  final AudioEnginePort engine;

  /// What a fade lets through of it, and nothing while it waits to follow; 1
  /// otherwise.
  double gain = 1;

  /// The volume it was last set to; null once it refused one.
  double? level;

  /// Completes once the last thing it was told to let go of has gone.
  Future<void> freed = Future<void>.value();
}

/// An item prepared to follow the loaded one.
class _Next {
  _Next(
    this.seam, {
    this.at = Duration.zero,
    this.speed,
    this.inWindow = false,
  });

  final Seam seam;
  final Duration at;

  /// Null to play at the speed the item before it had.
  final double? speed;

  /// It waits in the active deck's own window rather than on the spare deck.
  final bool inWindow;

  /// The spare deck is its own: opening it, or holding it.
  bool onDeck = false;

  /// It is loaded and waits, paused.
  bool ready = false;

  /// Completes once it is ready to follow, or was let go of.
  final answered = Completer<void>();

  void answer() {
    if (!answered.isCompleted) answered.complete();
  }
}

/// A stretch of wall time that a pause holds.
class _Span {
  _Span(this.length, this._clock);

  final Duration length;
  final Duration Function() _clock;
  Duration _before = Duration.zero;
  Duration? _since;

  /// What ends it, or takes its next step.
  Timer? timer;

  bool get held => _since == null;

  Duration get done {
    final since = _since;
    return since == null ? _before : _before + _clock() - since;
  }

  Duration get left => length - done;

  void go() => _since ??= _clock();

  void hold() {
    timer?.cancel();
    _before = done;
    _since = null;
  }
}

double _linear(double gain) => gain;

/// The volume a player is set to so that it plays at [gain]. mpv cubes what
/// it is given; every other player plays it as it is.
@visibleForTesting
double platformVolumeFor(double gain) => switch (defaultTargetPlatform) {
  TargetPlatform.linux ||
  TargetPlatform.windows when !kIsWeb => pow(gain, 1 / 3).toDouble(),
  _ => gain,
};

Duration _sinceStart() => _start.elapsed;

final Stopwatch _start = Stopwatch()..start();

/// How often a crossfade steps.
const Duration _rampStep = Duration(milliseconds: 50);

/// How near to its moment a crossfade may start.
const Duration _closeEnough = Duration(milliseconds: 10);

/// The most an ended item can still have to be heard: past this, the length
/// it is measured against was wrong.
const Duration _longestDrain = Duration(milliseconds: 500);

/// How long a deck gets to let its item go.
const Duration _freeGrace = Duration(seconds: 2);

/// What a duck leaves of the level.
const double _duckedTo = 0.5;
