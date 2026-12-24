import 'dart:async';
import 'dart:js_interop';
import 'dart:js_interop_unsafe';

import 'package:flutter/foundation.dart' show debugPrint;
import 'package:web/web.dart' as web;

import '../audio_engine_port.dart';
import '../stream_probe/verdict.dart';
import '../timeline/timeline_media.dart';
import 'hls_error_policy.dart';

/// Plays a minted timeline in a browser, through hls.js over Media
/// Source Extensions.
///
/// The reason this exists at all: a browser's `<audio>` element takes
/// one source, and starting another as it ends leaves a hole, however
/// small. A timeline is one source that already contains the whole queue,
/// so the crossing is a position passing a number rather than a media
/// swap - which is the only way a browser joins two tracks to the sample,
/// or fades between them in a tab nobody is looking at.
///
/// hls.js is vendored and served from this origin (`web/vendor/`), and
/// the script is injected the first time a timeline is loaded: a
/// listener whose tracks have a pause between them never fetches it.
class HlsTimelinePlayer implements TimelineAudioEngine {
  HlsTimelinePlayer({
    web.HTMLAudioElement? element,
    Duration? loadDeadline,
    Duration? recoveryWindow,
  }) : _audio =
           element ??
           (web.document.createElement('audio') as web.HTMLAudioElement),
       _loadDeadline = loadDeadline ?? const Duration(seconds: 15),
       _recoveryWindow = recoveryWindow ?? const Duration(seconds: 30) {
    _audio.preload = 'auto';
    _listen('timeupdate', (_) => _tick());
    _listen('seeked', (_) => _tick());
    _listen('ended', (_) => _onEnded());
    _listen('play', (_) => _setPlaying(true));
    // The element pauses for reasons of its own - a media key, a call
    // taking the audio focus, a background tab suspended - and only its
    // own event says so.
    _listen('pause', (_) => _setPlaying(false));
  }

  /// Where the vendored script is served from, relative to the app's
  /// base href, so it works under a sub-path deployment too.
  static const String scriptPath = 'vendor/hls.min.js';

  /// The formats a timeline can be rendered in, in the order a browser
  /// should prefer them, paired with the codec strings MSE is asked
  /// about. Lossless first: bandwidth on a LAN is not the scarce thing,
  /// and a lossy re-encode of a lossless library is a loss the listener
  /// did not ask for. AAC last of the four because it is the one every
  /// browser has, so it is the fallback rather than the choice.
  static const Map<String, String> _codecs = <String, String>{
    'flac': 'audio/mp4; codecs="flac"',
    'alac': 'audio/mp4; codecs="alac"',
    'opus': 'audio/mp4; codecs="opus"',
    'aac': 'audio/mp4; codecs="mp4a.40.2"',
  };

  final web.HTMLAudioElement _audio;
  final Duration _loadDeadline;

  /// How long after a recovery a second media error is read as the
  /// first recovery not taking, rather than as a new hiccup on a stream
  /// that has been playing fine since.
  final Duration _recoveryWindow;

  JSObject? _hls;
  // Counts the players this engine has built, so an error a torn-down
  // player raises late is told from the live player's.
  int _hlsGeneration = 0;
  // When the live player was last asked to recover from a media error.
  // A second error inside the window is the pipeline saying the first
  // recovery did not take, and asking again is how a listener sits in
  // front of a silent player that never fails; one after a healthy
  // stretch is a new hiccup, and gets the same first answer.
  DateTime? _recoveredAt;
  // Set from the ask until the element can play again, so the ticker
  // does not read the reset clock as a crossing back to member 0.
  bool _recovering = false;

  /// Whether it plays once a recovery lets it: it did before, and has not been
  /// paused since.
  bool _resumes = false;
  TimelineMedia? _media;
  int _member = 0;

  /// Where playback is on the stream's own clock: where it was last sent, or
  /// has played to since. An element whose source is opened or replaced keeps
  /// no position, so a load and a recovery end by putting it here.
  int _standsMs = 0;

  /// The load under way, which such a move waits for and fails with.
  Future<void>? _opening;
  bool _disposed = false;
  Timer? _ticker;

  final _positions = StreamController<Duration>.broadcast();
  final _durations = StreamController<Duration?>.broadcast();
  final _playings = StreamController<bool>.broadcast();
  final _states = StreamController<EngineProcessingState>.broadcast();
  final _completions = StreamController<void>.broadcast();
  final _boundaries = StreamController<void>.broadcast();
  final _refusals = StreamController<Object>.broadcast();
  final _speeds = StreamController<double>.broadcast();
  final _volumes = StreamController<double>.broadcast();
  final _losses = StreamController<bool>.broadcast();
  final _timelineRefusals = StreamController<String>.broadcast();

  bool _playingFlag = false;
  EngineProcessingState _state = EngineProcessingState.idle;

  /// Set by a refusal met mid-stream. The server let the slot go and
  /// loading stopped, so the next play is a fresh mint (announced as the
  /// stream being lost), never a resume of a stream nothing is fetching.
  bool _refused = false;

  /// The level and the speed this engine was told to hold. Kept beside
  /// the element rather than read off it: attaching media resets an
  /// element's `playbackRate` to its default, so an engine that trusted
  /// the element would quietly hand a listener 1.0x on the next track
  /// after they chose 1.5x.
  double _speedValue = 1.0;
  double _volumeValue = 1.0;

  /// The element this player drives, so a composite engine can silence
  /// it without going through the port.
  web.HTMLAudioElement get element => _audio;

  /// Whether this browser can play a timeline at all: MSE, plus at
  /// least one format the mint can produce.
  bool get supported =>
      _hlsGlobal != null &&
      _isMSESupported() &&
      supportedTimelineFormats.isNotEmpty;

  @override
  List<String> get supportedTimelineFormats => <String>[
    for (final entry in _codecs.entries)
      if (web.MediaSource.isTypeSupported(entry.value)) entry.key,
  ];

  @override
  TimelineMedia? get loadedTimeline => _media;

  @override
  int get currentMember => _member;

  @override
  Stream<bool> get timelineLost => _losses.stream;

  @override
  Future<bool> prepareTimelines() async {
    await _ensureScript();
    return supported;
  }

  @override
  Stream<String> get timelineRefused => _timelineRefusals.stream;

  @override
  Future<void> loadTimeline(
    TimelineMedia media, {
    int member = 0,
    Duration? position,
    bool play = false,
  }) async {
    if (_disposed) return;
    final at = member.clamp(0, media.members.length - 1);
    if (_media?.url == media.url && _hls != null) {
      // The same stream: a move inside it is a seek, and there is
      // nothing to fetch. The swap at a seam is the one case that must
      // not pause on the way through.
      if (!play) await pause();
      _media = media;
      await seekToMember(at, position ?? Duration.zero);
      await _opening;
      return;
    }
    await _ensureScript();
    if (!supported) {
      throw MediaLoadException(
        MediaFault.source,
        StateError('this browser cannot play a timeline'),
      );
    }
    // Taking the source away stops the element without its saying so, and
    // whoever asks for a play next would be told it is playing.
    if (!play) await pause();
    final opening = _opening = _open(media, at, position ?? Duration.zero);
    try {
      if (await opening && play) await this.play();
    } finally {
      if (identical(_opening, opening)) _opening = null;
    }
  }

  /// Opens [media] in place of what there was, and leaves it paused. False,
  /// and never a failure, for one that another took the place of meanwhile:
  /// the element and what is told of it are that one's.
  Future<bool> _open(TimelineMedia media, int member, Duration position) async {
    _teardownHls();
    _refused = false;
    _media = media;
    _member = member;
    _standsMs = media.absolute(member, position.inMilliseconds);
    _setState(EngineProcessingState.loading);
    final ready = Completer<void>();
    final hls = _newHls();
    _hls = hls;
    _recoveredAt = null;
    _recovering = false;
    final generation = ++_hlsGeneration;
    hls.callMethod<JSAny?>(
      'on'.toJS,
      'hlsError'.toJS,
      ((JSAny? _, JSObject data) => _onHlsError(
        hls,
        generation,
        data,
        ready,
      )).toJS,
    );
    // hls.js leaves a recovery at the very start of a stream to its
    // automatic start, which does nothing for one with a fragment on its
    // way: the element then stands at zero, playing nothing. With that off
    // the load starts again as the element is re-attached, after a fatal
    // error by way of its interstitials controller (1.7.3: look again when
    // updating it). Only once loading has begun, which the automatic start
    // is what does.
    hls.callMethod<JSAny?>(
      'on'.toJS,
      'hlsFragLoading'.toJS,
      ((JSAny? _, JSAny? _) {
        hls
            .getProperty<JSObject?>('config'.toJS)
            ?.setProperty('autoStartLoad'.toJS, false.toJS);
      }).toJS,
    );
    void onCanPlay(web.Event _) {
      if (!ready.isCompleted) ready.complete();
    }

    final canPlay = onCanPlay.toJS;
    _audio.addEventListener('canplay', canPlay);
    try {
      hls.callMethod<JSAny?>('attachMedia'.toJS, _audio);
      hls.callMethod<JSAny?>('loadSource'.toJS, media.url.toJS);
      _audio.currentTime = _standsMs / 1000;
      await ready.future.timeout(_loadDeadline);
    } on Object catch (error) {
      if (generation != _hlsGeneration) return false;
      _pauseNow();
      _teardownHls();
      _media = null;
      _setState(EngineProcessingState.idle);
      if (error is! TimeoutException) rethrow;
      throw MediaLoadException(MediaFault.transport, error);
    } finally {
      _audio.removeEventListener('canplay', canPlay);
    }
    // The element tells every load under way that it can play.
    if (_disposed || generation != _hlsGeneration) return false;
    // Set again after the manifest parsed: an element with no duration
    // yet clamps a seek to zero, and the position asked for is where
    // this member begins. The level and the speed go back on for the
    // same reason - attaching media reset them.
    _audio.currentTime = _standsMs / 1000;
    _audio.playbackRate = _speedValue;
    _audio.volume = _volumeValue;
    _publishMember(_member, emitBoundary: false);
    _setState(EngineProcessingState.ready);
    return true;
  }

  @override
  Future<void> seekToMember(int member, Duration position) async {
    final media = _media;
    if (media == null) return;
    final at = member.clamp(0, media.members.length - 1);
    _sendTo(media.absolute(at, position.inMilliseconds));
    _publishMember(at, emitBoundary: false, position: position);
  }

  /// Moves the element, out of the ended state where that is short of the end:
  /// the next play goes on from there.
  void _sendTo(int absMs) {
    _standsMs = absMs;
    _audio.currentTime = absMs / 1000;
    if (_state == EngineProcessingState.completed &&
        absMs < _media!.durationMs) {
      _setState(EngineProcessingState.ready);
    }
  }

  @override
  Future<void> load(
    String url, {
    String? mimeType,
    Duration? initialPosition,
    Duration? clipStart,
    Duration? clipEnd,
  }) async {
    // A single item is not this engine's job: the composite routes it to
    // the standard one. Declared so the port is whole, and refused
    // rather than half-played.
    throw MediaLoadException(
      MediaFault.source,
      StateError('the timeline engine plays timelines, not single items'),
    );
  }

  @override
  bool supportsSeam(SeamKind kind) => false;

  @override
  Future<void> preloadNext(
    String url, {
    String? mimeType,
    Duration? clipStart,
    Duration? clipEnd,
    Seam seam = const Seam.gapless(),
    Duration? initialPosition,
    double? speed,
  }) async {}

  @override
  Future<void> clearPreload() async {}

  @override
  Future<void> play() async {
    if (_media == null) return;
    _resumes = true;
    if (_refused) {
      _refused = false;
      if (!_losses.isClosed) _losses.add(true);
      return;
    }
    // A stream that ran off its end restarts the member playing, the
    // way the port says a play after completion does.
    if (_state == EngineProcessingState.completed) {
      _sendTo(_media!.offsetMs(_member));
    }
    try {
      await _audio.play().toDart;
      _startTicker();
    } on Object catch (error) {
      // A browser refusing a resume no gesture led to. The media stays
      // where it is; only the start was turned down.
      _setPlaying(false);
      if (!_refusals.isClosed) _refusals.add(error);
    }
  }

  @override
  Future<void> pause() async {
    _resumes = false;
    _pauseNow();
  }

  /// Pauses and says so at once, rather than waiting for the element's
  /// own event. Every caller of this is a moment where `playing` has to
  /// read false by the time whatever caused it is announced - a pause,
  /// a lost stream, a refusal - and the event is a frame later.
  void _pauseNow() {
    _audio.pause();
    _stopTicker();
    _setPlaying(false);
  }

  @override
  Future<void> seek(Duration position) async {
    final media = _media;
    if (media == null) return;
    _sendTo(media.absolute(_member, position.inMilliseconds));
    _emitPosition(position);
  }

  @override
  Future<void> stop() async {
    _pauseNow();
    _teardownHls();
    _hlsGeneration++;
    _refused = false;
    _media = null;
    _member = 0;
    _setState(EngineProcessingState.idle);
  }

  @override
  Future<void> dispose() async {
    _disposed = true;
    await stop();
    for (final c in <StreamController<Object?>>[
      _positions,
      _durations,
      _playings,
      _states,
      _completions,
      _boundaries,
      _refusals,
      _speeds,
      _volumes,
      _losses,
      _timelineRefusals,
    ]) {
      unawaited(c.close());
    }
  }

  @override
  Duration get position {
    final media = _media;
    if (media == null) return Duration.zero;
    return Duration(
      milliseconds: media.memberPosition(
        _member,
        _clockless ? _standsMs : _absoluteMs,
      ),
    );
  }

  @override
  Stream<Duration> get positionStream => _positions.stream;

  @override
  Duration? get duration {
    final media = _media;
    if (media == null) return null;
    return Duration(milliseconds: media.memberDurationMs(_member));
  }

  @override
  Stream<Duration?> get durationStream => _durations.stream;

  /// How far the element holds the member playing: the end of the
  /// buffered range the playhead is in, never past the member's own end.
  @override
  Duration get bufferedPosition {
    final media = _media;
    if (media == null) return Duration.zero;
    final now = _audio.currentTime;
    var held = now;
    final ranges = _audio.buffered;
    for (var i = 0; i < ranges.length; i++) {
      // A sliver of slack: a seek lands on a frame boundary, which can sit
      // just before the range it opened.
      if (ranges.start(i) <= now + 0.05 && now <= ranges.end(i)) {
        held = ranges.end(i);
        break;
      }
    }
    final ms = media.memberPosition(_member, (held * 1000).round());
    final length = media.memberDurationMs(_member);
    return Duration(milliseconds: ms < length ? ms : length);
  }

  /// A timeline is ranged media, positioned by hls.js wherever it is.
  @override
  bool get seeksWithinUnrangedStream => true;

  /// hls.js plays the timelines handed to [loadTimeline]; a single item's
  /// HLS presentation is not one of them.
  @override
  bool get playsHls => false;

  @override
  bool get playing => _playingFlag;

  @override
  Stream<bool> get playingStream => _playings.stream;

  @override
  EngineProcessingState get processingState => _state;

  @override
  Stream<EngineProcessingState> get processingStateStream => _states.stream;

  @override
  Stream<void> get completed => _completions.stream;

  @override
  Stream<Object> get playbackRefused => _refusals.stream;

  /// Nothing: a timeline's failures arrive as [timelineLost] and
  /// [timelineRefused], which carry what its recovery needs.
  @override
  Stream<MediaFailure> get mediaFailed => const Stream<MediaFailure>.empty();

  @override
  Stream<void> get itemBoundary => _boundaries.stream;

  @override
  Future<void> setSpeed(double speed) async {
    _speedValue = speed;
    _audio.playbackRate = speed;
    if (!_speeds.isClosed) _speeds.add(speed);
  }

  @override
  double get speed => _speedValue;

  @override
  Stream<double> get speedStream => _speeds.stream;

  @override
  Future<void> setVolume(double volume) async {
    _volumeValue = volume;
    _audio.volume = volume;
    if (!_volumes.isClosed) _volumes.add(volume);
  }

  @override
  double get volume => _volumeValue;

  @override
  Stream<double> get volumeStream async* {
    yield _volumeValue;
    yield* _volumes.stream;
  }

  // ---- internals ----

  int get _absoluteMs => (_audio.currentTime * 1000).round();

  /// Whether the element has no clock to read, its source being opened or
  /// replaced.
  bool get _clockless => _recovering || _state == EngineProcessingState.loading;

  /// The `Hls` constructor, when the vendored script has run. Read off
  /// the window every time rather than cached: the browser suite plants
  /// a stub there, and a cache would pin whichever ran first.
  JSFunction? get _hlsGlobal => web.window.getProperty<JSFunction?>('Hls'.toJS);

  bool _isMSESupported() {
    final hls = _hlsGlobal;
    if (hls == null) return false;
    // Deliberately not `isSupported()`, which tests a video codec
    // string and answers false on a Chromium built without proprietary
    // codecs - a browser that plays every format this ever mints.
    final answer = hls.callMethod<JSBoolean?>('isMSESupported'.toJS);
    return answer?.toDart ?? false;
  }

  JSObject _newHls() {
    final config = JSObject();
    // fMP4 passthrough has nothing to transmux, so a worker buys
    // nothing and costs a blob URL the page's own policy would have to
    // permit.
    config['enableWorker'] = false.toJS;
    config['maxBufferLength'] = 60.toJS;
    // hls.js ignores Retry-After, so the two seconds the streaming
    // engine asks for is written here instead. Eight attempts covers a
    // sidecar restart without giving up on a listen.
    final policy = JSObject();
    final retry = JSObject();
    retry['maxNumRetry'] = 8.toJS;
    retry['retryDelayMs'] = 2000.toJS;
    retry['maxRetryDelayMs'] = 8000.toJS;
    retry['backoff'] = 'linear'.toJS;
    policy['default'] = _withRetry(retry);
    config['fragLoadPolicy'] = policy;
    config['manifestLoadPolicy'] = policy;
    config['playlistLoadPolicy'] = policy;
    final ctor = _hlsGlobal!;
    return ctor.callAsConstructor<JSObject>(config);
  }

  JSObject _withRetry(JSObject retry) {
    final out = JSObject();
    out['maxTimeToFirstByteMs'] = 10000.toJS;
    out['maxLoadTimeMs'] = 60000.toJS;
    out['timeoutRetry'] = retry;
    out['errorRetry'] = retry;
    return out;
  }

  Future<void> _ensureScript() async {
    if (_hlsGlobal != null) return;
    final existing = web.document.querySelector('script[data-waxdeck-hls]');
    if (existing == null) {
      final script =
          web.document.createElement('script') as web.HTMLScriptElement;
      script.src = scriptPath;
      script.setAttribute('data-waxdeck-hls', '');
      final loaded = Completer<void>();
      void done(web.Event _) {
        if (!loaded.isCompleted) loaded.complete();
      }

      script.addEventListener('load', done.toJS);
      script.addEventListener('error', done.toJS);
      web.document.head!.appendChild(script);
      await loaded.future.timeout(_loadDeadline, onTimeout: () {});
    } else {
      // Another load is already fetching it; wait for the global to
      // appear rather than injecting a second copy.
      for (var i = 0; i < 150 && _hlsGlobal == null; i++) {
        await Future<void>.delayed(const Duration(milliseconds: 100));
      }
    }
  }

  void _teardownHls() {
    final hls = _hls;
    _hls = null;
    if (hls == null) return;
    hls.callMethod<JSAny?>('stopLoad'.toJS);
    hls.callMethod<JSAny?>('detachMedia'.toJS);
    hls.callMethod<JSAny?>('destroy'.toJS);
  }

  void _onHlsError(
    JSObject hls,
    int generation,
    JSObject data,
    Completer<void> ready,
  ) {
    // A player torn down mid-error can still deliver it; nothing it says
    // is about the stream now loaded.
    if (generation != _hlsGeneration) return;
    final fatal = data.getProperty<JSBoolean?>('fatal'.toJS)?.toDart ?? false;
    final status = data
        .getProperty<JSObject?>('response'.toJS)
        ?.getProperty<JSNumber?>('code'.toJS)
        ?.toDartInt;
    final type = data.getProperty<JSString?>('type'.toJS)?.toDart ?? '';
    // hls.js's own name for what went wrong (`bufferAppendError`,
    // `bufferAddCodecError`, ...): the type says which subsystem, the
    // detail says what, and only the detail tells a decoder that cannot
    // play this rendering from a buffer that hiccuped under load.
    final details = data.getProperty<JSString?>('details'.toJS)?.toDart ?? '';
    // hls.js's own sentence about it, which for a media error names the
    // element's error and what the buffer was doing at the time.
    final reason =
        data
            .getProperty<JSObject?>('error'.toJS)
            ?.getProperty<JSString?>('message'.toJS)
            ?.toDart ??
        '';
    final kind = hlsErrorKind(status: status, type: type, details: details);
    final refused = kind == HlsErrorKind.refused;
    final gone = kind == HlsErrorKind.gone;
    // A media error is the browser's pipeline, not the file, and hls.js
    // documents the answer: ask it to recover in place, which rebuilds
    // the source buffers where it stands. Tried once per player, before
    // this is allowed to mean anything else - because the something
    // else, below, is a re-mint mid-stream and a skip during a load,
    // and a queue walked track by track over a buffer that stalled
    // under load is the failure this exists to prevent.
    final now = DateTime.now();
    final recoveredAt = _recoveredAt;
    final untried =
        recoveredAt == null || now.difference(recoveredAt) > _recoveryWindow;
    if (fatal && kind == HlsErrorKind.media && untried) {
      _recoveredAt = now;
      // Said out loud: the console is how a field report or a browser
      // test sees that a hiccup happened and was survived, where the
      // silence of a stream that kept playing says nothing.
      debugPrint('timeline media error recovered in place: $details $reason');
      // hls.js detaches, re-attaches and reloads at the position it had;
      // what it does not do is play, and detaching pauses the element.
      // Mid-stream the resume is this engine's to make, once the element
      // can play again. During a load the load's own tail does all of it.
      if (ready.isCompleted) _resumeAfterRecovery();
      hls.callMethod<JSAny?>('recoverMediaError'.toJS);
      return;
    }
    if (!fatal && details == 'mediaSourceRequiresReset') {
      // The browser let go of the source, and hls.js has recovered from it
      // by itself: re-attached by now, as above.
      debugPrint('timeline media source replaced: $reason');
      if (ready.isCompleted) _resumeAfterRecovery();
      return;
    }
    if (!ready.isCompleted) {
      // Still loading. Nothing has played, hls.js has nothing buffered
      // to keep playing while it retries, and each of these answers is
      // final for this attempt - so the load fails now rather than
      // spinning until the deadline over a refusal known at the first
      // fetch.
      if (!fatal && !refused && !gone) return;
      _pauseNow();
      // A refusal here is not [timelineRefused], which is a stream that
      // stopped mid-play: nothing played, the load fails carrying it, and
      // the teardown that follows stops hls.js retrying the fragment.
      // The fault means here what it means on every engine: only a
      // rendering that will not play here is the source's. One that is
      // gone - a lapsed token, a render let go, files that moved - is the
      // way to the track, which a fresh mint cures, and a media error that
      // survived a recovery is still the pipeline's: the caller offers a
      // retry rather than stepping past a track that is fine. The
      // server's refusal rides along as the stream probe would read it;
      // hls.js hands over the status and not the body, and each of these
      // statuses carries one code on the timeline routes.
      ready.completeError(
        MediaLoadException(
          kind == HlsErrorKind.unplayable
              ? MediaFault.source
              : MediaFault.transport,
          StateError(
            status == null
                ? (type.isEmpty ? 'hls error' : '$type $details $reason'.trim())
                : 'http $status',
          ),
          refusal: switch (status) {
            401 => const StreamRefusal(status: 401, code: 'unauthenticated'),
            410 => const StreamRefusal(status: 410, code: 'stream-stale'),
            429 => const StreamRefusal(status: 429, code: 'transcode-limited'),
            _ => null,
          },
        ),
      );
      return;
    }
    // Mid-stream, where there is a buffer to play out of. A non-fatal
    // error is one hls.js is still working on, and it is configured to
    // work on it for sixteen seconds - well inside the sixty it holds
    // buffered. Tearing the stream down over a fetch that would have
    // been made good is a re-mint, a slot and an audible reload the
    // listener never needed.
    if (!fatal) return;
    if (refused) {
      _pauseNow();
      _refuse();
      return;
    }
    // Fatal mid-stream: the stream is gone as far as this listener is
    // concerned, and a fresh mint is the recovery.
    final wasPlaying = _meantToPlay;
    _pauseNow();
    if (!_losses.isClosed) _losses.add(wasPlaying);
  }

  /// Whether it plays, or will once the recovery under way lets it: an
  /// element without its source is paused.
  bool get _meantToPlay => _recovering ? _resumes : _playingFlag;

  void _resumeAfterRecovery() {
    _resumes = _meantToPlay;
    _recovering = true;
    late final JSFunction onCanPlay;
    void resume(web.Event _) {
      _audio.removeEventListener('canplay', onCanPlay);
      _recovering = false;
      if (_disposed) return;
      // hls.js goes back to where it last looked, which for a stream it has
      // only just opened is the top.
      if ((_absoluteMs - _standsMs).abs() > 500) {
        _audio.currentTime = _standsMs / 1000;
      }
      // Attaching reset these, as loadTimeline's tail says.
      _audio.playbackRate = _speedValue;
      _audio.volume = _volumeValue;
      if (_resumes) unawaited(play());
    }

    onCanPlay = resume.toJS;
    _audio.addEventListener('canplay', onCanPlay);
  }

  void _refuse() {
    // hls.js retries a refused fragment on its own schedule, and every
    // retry is another request at a server that is already full.
    _hls?.callMethod<JSAny?>('stopLoad'.toJS);
    _refused = true;
    if (!_timelineRefusals.isClosed) _timelineRefusals.add('transcode-limited');
  }

  void _listen(String event, void Function(web.Event) handler) {
    _audio.addEventListener(event, handler.toJS);
  }

  void _startTicker() {
    _ticker?.cancel();
    // Between `timeupdate` events, which browsers fire about four times
    // a second: a seam landing a quarter second late is a quarter
    // second of the next track credited to this one.
    _ticker = Timer.periodic(const Duration(milliseconds: 100), (_) => _tick());
  }

  void _stopTicker() {
    _ticker?.cancel();
    _ticker = null;
  }

  void _tick() {
    if (_clockless) return;
    final media = _media;
    if (media == null) return;
    final abs = _standsMs = _absoluteMs;
    final located = media.locate(abs);
    if (located > _member) {
      // Crossed one or more seams. One boundary per tick even when a
      // member was shorter than the tick: the caller resyncs from
      // [currentMember], which is what it is for.
      _publishMember(located, emitBoundary: true);
      return;
    }
    if (located < _member) {
      // MSE snaps a seek back to the previous keyframe, which can land
      // just before the member asked for. Reported as the head of the
      // member the caller asked for rather than as a jump backwards
      // into the one before it.
      if (media.offsetMs(_member) - abs <= 300) {
        _emitPosition(Duration.zero);
        return;
      }
      _publishMember(located, emitBoundary: false);
      return;
    }
    _emitPosition(Duration(milliseconds: media.memberPosition(_member, abs)));
  }

  void _publishMember(
    int member, {
    required bool emitBoundary,
    Duration? position,
  }) {
    final media = _media;
    if (media == null) return;
    _member = member;
    final at =
        position ??
        Duration(milliseconds: media.memberPosition(member, _absoluteMs));
    // Port order: the new item's duration and position read true before
    // anything is told that the crossing happened.
    if (!_durations.isClosed) {
      _durations.add(Duration(milliseconds: media.memberDurationMs(member)));
    }
    _emitPosition(at);
    if (emitBoundary && !_boundaries.isClosed) _boundaries.add(null);
  }

  void _emitPosition(Duration at) {
    if (!_positions.isClosed) _positions.add(at);
  }

  void _onEnded() {
    _stopTicker();
    _setPlaying(false);
    _setState(EngineProcessingState.completed);
    if (!_completions.isClosed) _completions.add(null);
  }

  void _setPlaying(bool playing) {
    if (_playingFlag == playing) return;
    _playingFlag = playing;
    // Stopped as well as started, because most pauses do not come
    // through this engine at all: an OS media key, a hardware button, a
    // call taking audio focus, another tab claiming the output. Those
    // arrive only as the element's own `pause` event, and a ticker left
    // running past one polls the element ten times a second, for the
    // life of the page, over media that is not moving.
    if (playing) {
      _startTicker();
    } else {
      _stopTicker();
    }
    if (!_playings.isClosed) _playings.add(playing);
  }

  void _setState(EngineProcessingState state) {
    if (_state == state) return;
    _state = state;
    if (!_states.isClosed) _states.add(state);
  }
}
