import 'dart:async';
import 'dart:math';

import 'package:waxdeck_player/waxdeck_player.dart';

/// Deterministic in-memory engine for tests.
///
/// Time never passes on its own: tests drive playback with [advance], so
/// every assertion about position, accounting, and completion is exact.
class FakeEngine implements TimelineAudioEngine {
  FakeEngine({this.mediaDuration = const Duration(minutes: 3)});

  /// Duration assigned to whatever gets loaded next.
  Duration mediaDuration;

  /// Last URL passed to [load], for assertions.
  String? loadedUrl;

  /// Every URL [load] was called with, in order, the ones that failed
  /// included: a re-mint shows up here as a second, different URL.
  final List<String> loadedUrls = <String>[];

  /// Every position [seek] was called with, in order.
  final List<Duration> seekCalls = <Duration>[];

  /// How many times [play] was called, refused or not.
  int playCalls = 0;

  /// How far the loaded media is buffered; null reads as all of it. A test
  /// sets it to stand in for a live stream that has only reached so far.
  Duration? buffered;

  /// What [seeksWithinUnrangedStream] answers: true is a browser, false
  /// stands in for Android.
  @override
  bool seeksWithinUnrangedStream = true;

  /// What [playsHls] answers. False, the browser's answer, unless a test
  /// stands in for Android or the desktops.
  @override
  bool playsHls = false;

  /// The clip window the last [load] carried, when any.
  Duration? loadedClipStart;
  Duration? loadedClipEnd;

  /// Last MIME hint passed to [load], for assertions.
  String? loadedMimeType;

  /// What [preloadNext] put behind the loaded item, or null when nothing
  /// is preloaded. Cleared when the boundary is crossed, so these read
  /// as the item waiting, never the one playing.
  String? preloadedUrl;
  String? preloadedMimeType;
  Duration? preloadedClipStart;
  Duration? preloadedClipEnd;

  /// The seam, the start and the speed it was prepared with, the last two
  /// null where the caller named none.
  Seam? preloadedSeam;
  Duration? preloadedPosition;
  double? preloadedSpeed;

  /// What is left of the silence between the item that ended and the one
  /// waiting behind it; null outside one.
  Duration? silenceLeft;

  /// The crossfade under way: how long it runs and what is left of it;
  /// null outside one.
  ({Duration length, Duration left})? overlap;

  /// What the item crossed out of and the loaded one are each heard at,
  /// before [volume]: the loaded one alone outside a crossfade.
  ({double outgoing, double incoming}) get levels {
    final fade = overlap;
    if (fade == null) return (outgoing: 0, incoming: 1);
    final done = 1 - fade.left.inMicroseconds / fade.length.inMicroseconds;
    return (outgoing: cos(done * pi / 2), incoming: sin(done * pi / 2));
  }

  /// Holds the next [preloadNext] open until the test completes it, as a
  /// slow network does: an item not ready by the time the one before it
  /// ends is not prepared. One-shot, like [loadGate].
  Completer<void>? preloadGate;

  /// Fails the media of the next [preloadNext]: nothing is prepared and
  /// nothing is thrown, which is the port's best effort. Cleared as it
  /// fires.
  bool failNextPreload = false;

  /// The timeline [loadTimeline] holds, or null when a single item does.
  @override
  TimelineMedia? loadedTimeline;

  /// Which member of [loadedTimeline] is playing.
  @override
  int currentMember = 0;

  /// Where the loaded timeline stands as a whole, which is what a real
  /// timeline engine actually reads off its media element; the member
  /// and the position within it are derived from it.
  int _timelineAbsMs = 0;

  /// Whether [dispose] has run.
  bool disposed = false;

  /// Refuses the next [play] the way a browser refuses a programmatic
  /// resume: the request is dropped, nothing plays, and the reason
  /// arrives on [playbackRefused]. Cleared as it fires, so the tap that
  /// follows is allowed.
  bool refuseNextPlay = false;

  /// Fails the next [load] the way media that will not open fails: it
  /// throws, and nothing else about the engine moves. Cleared as it
  /// fires, so the load after it is allowed.
  ///
  /// A thrown load is what a dead stream or a deleted file looks like from
  /// here, and it is not a [WaxDeckApiException]: the server answered
  /// fine and the media is what did not. Callers that caught the API type
  /// alone are the ones this exists to catch out.
  bool failNextLoad = false;

  /// Fails every [load] rather than one, standing in for a queue of
  /// files none of which will open. What a skip-past-the-broken-one
  /// policy has to stop walking, as opposed to the single bad rip
  /// [failNextLoad] covers.
  bool failEveryLoad = false;

  /// Fails the next [play] that restarts a completed item, the way a
  /// replay whose reload does not finish fails: it throws a
  /// [MediaLoadException] carrying [loadFault], nothing plays, and the
  /// item stays where it ended. Cleared as it fires.
  bool failNextReplay = false;

  /// Which fault a refused [load] reports.
  ///
  /// [MediaFault.source] by default, which is the file that will not
  /// open. A test arranging a server restart or a dropped connection
  /// sets [MediaFault.transport] instead - the two are opposite
  /// instructions to a caller, and only one of them may walk a queue.
  MediaFault loadFault = MediaFault.source;

  /// The server's refusal a failed [load] carries, as the probe would have
  /// read it; null for a failure the server never explained.
  StreamRefusal? loadRefusal;

  /// Fails the next [setVolume] the way a platform that will not take the
  /// write fails: it throws and the gain does not move. Cleared as it
  /// fires.
  bool failNextSetVolume = false;

  /// Holds the next [load] open until the test completes it, after its
  /// state has applied: a real platform swaps the source at dispatch and
  /// only its resolution takes time, so a caller parked in a load has
  /// already replaced what the engine holds. One-shot - consumed as it
  /// fires - so the load that takes over afterwards runs free.
  Completer<void>? loadGate;

  /// Fails the next [stop] the way a platform that will not release the
  /// media fails: it throws and nothing about the engine moves. Cleared
  /// as it fires.
  bool failNextStop = false;

  /// Holds [pause] open until the test completes it, so a caller can be
  /// caught still inside one.
  ///
  /// The flag drops before the gate, which is the order just_audio uses:
  /// it moves its playing flag and *then* asks the platform (see the note
  /// on the engine's refusal path). A caller suspended in a pause has
  /// therefore already published that it is not playing, which is what
  /// lets a second caller run straight past the pause and reach the code
  /// after it first. Null leaves [pause] as immediate as it has always
  /// been.
  Completer<void>? pauseGate;

  /// Holds the next [play] open until the test completes it, after the
  /// playing flag has risen, so a caller can be caught still inside one.
  /// One-shot, like [loadGate].
  Completer<void>? playGate;

  final _positions = StreamController<Duration>.broadcast();
  final _durations = StreamController<Duration?>.broadcast();
  final _playings = StreamController<bool>.broadcast();
  final _states = StreamController<EngineProcessingState>.broadcast();
  final _completions = StreamController<void>.broadcast();
  final _boundaries = StreamController<void>.broadcast();
  final _refusals = StreamController<Object>.broadcast();
  final _failures = StreamController<MediaFailure>.broadcast();
  final _speeds = StreamController<double>.broadcast();
  final _volumes = StreamController<double>.broadcast();

  Duration _position = Duration.zero;
  Duration? _duration;

  /// Whether the loaded item has run out and no play has followed: the
  /// next one restarts it ([failNextReplay]), wherever a seek has put it
  /// since.
  bool _ranOut = false;

  /// Bumped by whatever decides what is prepared, so a [preloadNext] held
  /// open ([preloadGate]) finds out it was overtaken.
  int _preloadGeneration = 0;

  /// Duration the preloaded item takes on when it is crossed into,
  /// resolved at [preloadNext] time from the [mediaDuration] then in
  /// force and the window it carried.
  Duration? _preloadedDuration;
  bool _playing = false;
  double _speed = 1.0;
  double _volume = 1.0;
  EngineProcessingState _state = EngineProcessingState.idle;

  @override
  Duration get position => _position;

  @override
  Stream<Duration> get positionStream =>
      _replaying(_positions, () => _position);

  @override
  Duration? get duration => _duration;

  @override
  Stream<Duration?> get durationStream =>
      _replaying(_durations, () => _duration);

  @override
  bool get playing => _playing;

  @override
  Stream<bool> get playingStream => _replaying(_playings, () => _playing);

  /// [changes], each listener first told what [now] reads, as every real
  /// player's are: one that took the first word for a change would pass
  /// over a fake that kept quiet.
  static Stream<T> _replaying<T>(
    StreamController<T> changes,
    T Function() now,
  ) => Stream<T>.multi((listener) {
    listener.add(now());
    final told = changes.stream.listen(
      listener.addSync,
      onDone: listener.closeSync,
    );
    listener.onCancel = told.cancel;
  }, isBroadcast: true);

  @override
  EngineProcessingState get processingState => _state;

  @override
  Stream<EngineProcessingState> get processingStateStream =>
      _replaying(_states, () => _state);

  @override
  Stream<void> get completed => _completions.stream;

  @override
  Stream<void> get itemBoundary => _boundaries.stream;

  @override
  Stream<Object> get playbackRefused => _refusals.stream;

  @override
  Stream<MediaFailure> get mediaFailed => _failures.stream;

  @override
  Duration get bufferedPosition {
    final length = _duration ?? Duration.zero;
    final held = buffered ?? length;
    return held > length ? length : held;
  }

  /// Stands the loaded media still while it waits for data (a slow
  /// network mid-play), or lets it go on: loading while [on], ready after.
  /// The play intent is untouched, as a real engine's is.
  void buffer({bool on = true}) {
    if (loadedUrl == null) return;
    _setState(on ? EngineProcessingState.loading : EngineProcessingState.ready);
  }

  /// Fails the loaded media the way a dropped connection or an expired
  /// token does mid-play: the engine stops (`playing` false, idle) and
  /// [mediaFailed] says whether it was playing, carrying [refusal] when
  /// the server explained itself. Does nothing with nothing loaded.
  ///
  /// [dropPosition] stands in for a platform that forgets where the media
  /// stood once it has failed: the position reads zero afterwards, with no
  /// report of the change.
  void failPlayback({
    MediaFault fault = MediaFault.transport,
    StreamRefusal? refusal,
    bool dropPosition = false,
  }) {
    if (loadedUrl == null) return;
    final wasPlaying = playing;
    _setPlaying(false);
    _setState(EngineProcessingState.idle);
    if (dropPosition) _position = Duration.zero;
    if (!_failures.isClosed) {
      _failures.add(
        MediaFailure(
          fault,
          const PlaybackDropped(),
          wasPlaying: wasPlaying,
          refusal: refusal,
        ),
      );
    }
  }

  @override
  double get speed => _speed;

  @override
  Stream<double> get speedStream => _replaying(_speeds, () => _speed);

  @override
  Future<void> setSpeed(double speed) async {
    _speed = speed;
    if (!_speeds.isClosed) _speeds.add(speed);
  }

  @override
  Future<void> setVolume(double volume) async {
    if (failNextSetVolume) {
      failNextSetVolume = false;
      throw const VolumeRefused();
    }
    _volume = volume;
    if (!_volumes.isClosed) _volumes.add(volume);
  }

  @override
  double get volume => _volume;

  @override
  Stream<double> get volumeStream => _replaying(_volumes, () => _volume);

  @override
  Future<void> load(
    String url, {
    String? mimeType,
    Duration? initialPosition,
    Duration? clipStart,
    Duration? clipEnd,
  }) async {
    loadedUrls.add(url);
    final generation = ++_loadGeneration;
    if (failNextLoad || failEveryLoad) {
      failNextLoad = false;
      // As the real engines do: the outgoing media is stopped before the
      // incoming one is tried, and what reads afterwards is the incoming
      // media's requested start on a player holding nothing.
      _setPlaying(false);
      _setPosition(initialPosition ?? Duration.zero);
      _setState(EngineProcessingState.idle);
      // Through the port's own type, because that is the port's own
      // promise: a caller reads the fault to decide whether to skip
      // past the item or offer a retry, and a fake that threw something
      // untyped would exercise the fallback rather than the decision.
      throw MediaLoadException(
        loadFault,
        const MediaWillNotOpen(),
        refusal: loadRefusal,
      );
    }
    // The real facade stops the transport before replacing sources (the
    // web platform's per-playlist player cache makes the stop
    // mandatory), so a session watching the engine hears playing go
    // false mid-load with the outgoing media's position still standing.
    // Announced before the first suspension so the event lands exactly
    // in that window, which is where a checkpoint fired off the pause
    // has to read the old timeline and not a half-updated one.
    _setPlaying(false);
    // A fresh load starts a fresh window, preload included, and takes
    // the engine off any timeline it was on.
    _endSeam();
    await clearPreload();
    loadedTimeline = null;
    currentMember = 0;
    _timelineAbsMs = 0;
    loadedUrl = url;
    loadedMimeType = mimeType;
    loadedClipStart = clipStart;
    loadedClipEnd = clipEnd;
    _setState(EngineProcessingState.loading);
    _duration = _windowDuration(clipStart, clipEnd);
    if (!_durations.isClosed) _durations.add(_duration);
    _setPosition(initialPosition ?? Duration.zero);
    _setState(EngineProcessingState.ready);
    final gate = loadGate;
    loadGate = null;
    if (gate != null) await gate.future;
    // A load or a stop that came after this one took the player from it,
    // and just_audio says so by failing the older load.
    if (generation != _loadGeneration) {
      throw MediaLoadException(MediaFault.transport, const LoadInterrupted());
    }
  }

  /// Bumped by every [load] and [stop]: a load whose number is no longer
  /// the newest was interrupted.
  int _loadGeneration = 0;

  /// The seams this fake passes by. All of them by default, which is the
  /// engine the app is written against; a test narrows them to stand in for
  /// one that cannot, down to none at all, where every item ends by running
  /// off its end rather than by a boundary.
  Set<SeamKind> seams = {...SeamKind.values};

  @override
  bool supportsSeam(SeamKind kind) =>
      loadedTimeline == null && seams.contains(kind);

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
    if (!supportsSeam(seam.kind)) return;
    // Nothing loaded means nothing to follow, exactly as the real engine
    // treats an empty source list.
    if (loadedUrl == null) return;
    await clearPreload();
    final generation = _preloadGeneration;
    final length = _windowDuration(clipStart, clipEnd);
    final gate = preloadGate;
    preloadGate = null;
    if (gate != null) await gate.future;
    if (failNextPreload) {
      failNextPreload = false;
      return;
    }
    if (generation != _preloadGeneration) return;
    preloadedUrl = url;
    preloadedMimeType = mimeType;
    preloadedClipStart = clipStart;
    preloadedClipEnd = clipEnd;
    preloadedSeam = seam;
    preloadedPosition = initialPosition;
    preloadedSpeed = speed;
    _preloadedDuration = length;
  }

  @override
  Future<void> clearPreload() async {
    _preloadGeneration++;
    // The silence was the one before the item going.
    if (silenceLeft != null) {
      silenceLeft = null;
      _end();
    }
    preloadedUrl = null;
    preloadedMimeType = null;
    preloadedClipStart = null;
    preloadedClipEnd = null;
    preloadedSeam = null;
    preloadedPosition = null;
    preloadedSpeed = null;
    _preloadedDuration = null;
  }

  /// Ends a silence or an overlap where it stands, for whatever takes the
  /// engine from it.
  void _endSeam() {
    silenceLeft = null;
    overlap = null;
    _ranOut = false;
  }

  /// What [supportedTimelineFormats] answers; a test narrows it to
  /// stand in for a browser that decodes only some of them.
  List<String> timelineFormats = const <String>['flac', 'aac'];

  @override
  List<String> get supportedTimelineFormats => timelineFormats;

  final _timelineLosses = StreamController<bool>.broadcast();
  final _timelineRefusals = StreamController<String>.broadcast();

  @override
  Stream<bool> get timelineLost => _timelineLosses.stream;

  /// Whether [prepareTimelines] answers true; a test sets it false to
  /// stand in for a browser that cannot play one at all.
  bool timelinesReady = true;

  @override
  Future<bool> prepareTimelines() async => timelinesReady;

  @override
  Stream<String> get timelineRefused => _timelineRefusals.stream;

  @override
  Future<void> loadTimeline(
    TimelineMedia media, {
    int member = 0,
    Duration? position,
    bool play = false,
  }) async {
    if (failNextLoad || failEveryLoad) {
      failNextLoad = false;
      // As a [load] does: the stream before it is gone by then.
      _setPlaying(false);
      loadedTimeline = null;
      _setPosition(Duration.zero);
      _setState(EngineProcessingState.idle);
      throw MediaLoadException(
        loadFault,
        const MediaWillNotOpen(),
        refusal: loadRefusal,
      );
    }
    final same = loadedTimeline?.url == media.url;
    if (!same) {
      _setPlaying(false);
      await clearPreload();
      loadedUrl = media.url;
      loadedMimeType = media.mimeType;
      loadedClipStart = null;
      loadedClipEnd = null;
      loadedTimeline = media;
      _setState(EngineProcessingState.loading);
    } else if (!play) {
      // Already loaded: a move inside this stream is a seek, and the
      // caller starts playback itself.
      _setPlaying(false);
    }
    loadedTimeline = media;
    _seekWithinTimeline(member, position ?? Duration.zero);
    _setState(EngineProcessingState.ready);
    if (play) _setPlaying(true);
    final gate = loadGate;
    loadGate = null;
    if (gate != null) await gate.future;
  }

  @override
  Future<void> seekToMember(int member, Duration position) async {
    if (loadedTimeline == null) return;
    timelineSeeks.add(member);
    _seekWithinTimeline(member, position);
  }

  /// Every member a caller seeked to through the port, in order. A load
  /// positions itself and is not one of these: what this records is
  /// somebody moving inside a stream that was already playing.
  final List<int> timelineSeeks = <int>[];

  void _seekWithinTimeline(int member, Duration position) {
    final media = loadedTimeline!;
    final at = member.clamp(0, media.members.length - 1);
    currentMember = at;
    _timelineAbsMs = media.absolute(at, position.inMilliseconds);
    _duration = Duration(milliseconds: media.memberDurationMs(at));
    if (!_durations.isClosed) _durations.add(_duration);
    _setPosition(position);
  }

  /// Fires [timelineLost] the way an expired token or an aged-out
  /// timeline does: the stream stops where it stood, and says whether
  /// it was playing when it did.
  void loseTimeline() {
    final wasPlaying = playing;
    _setPlaying(false);
    if (!_timelineLosses.isClosed) _timelineLosses.add(wasPlaying);
  }

  /// Fires [timelineRefused] with a server refusal met mid-stream.
  void refuseTimeline(String code) {
    _setPlaying(false);
    if (!_timelineRefusals.isClosed) _timelineRefusals.add(code);
  }

  /// Walks a loaded timeline forward, crossing seams as they arrive.
  /// Split from [advance] because a timeline has no preload window and
  /// no per-item media to swap: one stream runs and the member playing
  /// is a function of where it stands.
  void _advanceTimeline(Duration amount) {
    final media = loadedTimeline!;
    final last = media.members.length - 1;
    var remaining = (amount * _speed).inMilliseconds;
    while (true) {
      final seam = media.seamMs(currentMember);
      final target = _timelineAbsMs + remaining;
      if (target < seam) {
        _timelineAbsMs = target;
        _setPosition(
          Duration(milliseconds: media.memberPosition(currentMember, target)),
        );
        return;
      }
      if (currentMember >= last) {
        // Off the end of the whole timeline: the queue ended. Told as a
        // browser's element tells it, paused first and ended once that has
        // been heard.
        _timelineAbsMs = seam;
        _setPosition(Duration(milliseconds: media.memberDurationMs(last)));
        _setPlaying(false);
        scheduleMicrotask(_end);
        return;
      }
      remaining = target - seam;
      _timelineAbsMs = seam;
      currentMember++;
      _duration = Duration(milliseconds: media.memberDurationMs(currentMember));
      if (!_durations.isClosed) _durations.add(_duration);
      _setPosition(
        Duration(milliseconds: media.memberPosition(currentMember, seam)),
      );
      if (!_boundaries.isClosed) _boundaries.add(null);
    }
  }

  /// Duration an item plays for: its clip window, or the whole media.
  Duration _windowDuration(Duration? clipStart, Duration? clipEnd) {
    if (clipStart == null && clipEnd == null) return mediaDuration;
    final start = clipStart ?? Duration.zero;
    final end = clipEnd ?? mediaDuration;
    // Floor at zero: a window past the media's end plays nothing, never
    // a negative duration.
    return end > start ? end - start : Duration.zero;
  }

  @override
  Future<void> play() async {
    playCalls++;
    if (refuseNextPlay) {
      // The refusal is announced rather than thrown, which is the port's
      // contract: it lands after the request has been dispatched, so
      // nothing awaiting the start is waiting for it.
      refuseNextPlay = false;
      if (!_refusals.isClosed) _refusals.add(const _RefusedByPlatform());
      return;
    }
    if (_ranOut) {
      if (failNextReplay) {
        failNextReplay = false;
        throw MediaLoadException(loadFault, const MediaWillNotOpen());
      }
      _ranOut = false;
      // From the top, unless a seek has moved it off its end since.
      if (_state == EngineProcessingState.completed) {
        _setPosition(Duration.zero);
        _setState(EngineProcessingState.ready);
      }
    }
    _setPlaying(true);
    final gate = playGate;
    playGate = null;
    if (gate != null) await gate.future;
  }

  @override
  Future<void> pause() async {
    _setPlaying(false);
    await pauseGate?.future;
  }

  @override
  Future<void> seek(Duration position) async {
    seekCalls.add(position);
    final max = _duration ?? position;
    final at = position < Duration.zero
        ? Duration.zero
        : (position > max ? max : position);
    final media = loadedTimeline;
    if (media != null) {
      _timelineAbsMs = media.absolute(currentMember, at.inMilliseconds);
    }
    silenceLeft = null;
    overlap = null;
    _setPosition(at);
    if (_state == EngineProcessingState.completed && at < max) {
      _setState(EngineProcessingState.ready);
    }
    if (endsPaused &&
        !_playing &&
        at >= max &&
        media == null &&
        _state == EngineProcessingState.ready) {
      preloadedUrl == null ? _end() : _crossBoundary();
    }
  }

  /// Whether a paused item moved to its end has ended there, and gone on
  /// into the next, as a player that ends whatever has nothing left does.
  /// Otherwise it stands at its end until it is played.
  bool endsPaused = false;

  @override
  Future<void> stop() async {
    if (failNextStop) {
      failNextStop = false;
      throw const MediaWillNotRelease();
    }
    _loadGeneration++;
    _setPlaying(false);
    _setState(EngineProcessingState.idle);
    // Stopping releases the media, and the window and the timeline with
    // it.
    loadedTimeline = null;
    currentMember = 0;
    _timelineAbsMs = 0;
    _endSeam();
    await clearPreload();
  }

  @override
  Future<void> dispose() async {
    disposed = true;
    _setPlaying(false);
    // Closes are not awaited: a listener-free broadcast controller hands
    // back the root-zone done future, which never resumes inside the
    // fake-async zone widget tests run in.
    unawaited(_positions.close());
    unawaited(_durations.close());
    unawaited(_playings.close());
    unawaited(_states.close());
    unawaited(_completions.close());
    unawaited(_boundaries.close());
    unawaited(_refusals.close());
    unawaited(_failures.close());
    unawaited(_speeds.close());
    unawaited(_volumes.close());
    unawaited(_timelineLosses.close());
    unawaited(_timelineRefusals.close());
  }

  /// Advances the manual clock by [amount] of wall time.
  ///
  /// Media time advances proportionally to the playback speed: at 2.0x,
  /// one second of wall time covers two seconds of media, exactly like a
  /// real engine. Does nothing while paused. Reaching the end of the
  /// media passes into the preloaded item when there is one, by the seam
  /// it was prepared with, firing [itemBoundary]; with nothing preloaded it
  /// fires [completed] and leaves the engine in the completed state with
  /// playback stopped.
  ///
  /// [coarse] stands in for a platform whose last position report falls
  /// short of the end: the position stops a millisecond before it and the
  /// media ends with no report at the end itself. A real engine clamps its
  /// position to the media's length and reports on a tick, so a boundary
  /// placed exactly at the end is crossed in the same instant the media
  /// ends, and either can arrive first; this is the order where the end
  /// wins.
  void advance(Duration amount, {bool coarse = false}) {
    if (!_playing || _state != EngineProcessingState.ready) return;
    if (loadedTimeline != null) {
      _advanceTimeline(amount);
      return;
    }
    // Wall time still to pass. What runs past the end of an item is spent
    // on the silence behind it, then at the head of the next one: only one
    // item is ever preloaded, so this crosses at most once.
    var wall = amount;
    while (true) {
      final silence = silenceLeft;
      if (silence != null) {
        if (wall < silence) {
          silenceLeft = silence - wall;
          return;
        }
        wall -= silence;
        _crossBoundary();
        continue;
      }
      final end = _duration;
      final leaves = _leavesAt(end);
      final target = _position + wall * _speed;
      if (leaves == null || target < leaves) {
        _fade(wall);
        _setPosition(target);
        return;
      }
      final played = leaves > _position
          ? (leaves - _position) * (1 / _speed)
          : Duration.zero;
      _fade(played);
      wall -= played;
      switch (preloadedSeam) {
        case null:
          _setPosition(coarse ? end! - const Duration(milliseconds: 1) : end!);
          _end();
          return;
        case PauseSeam(:final length):
          _setPosition(end!);
          silenceLeft = length;
        case GaplessSeam():
          _crossBoundary();
        case CrossfadeSeam():
          // What is left of this item is what the next one can fade over.
          final from = leaves > _position ? leaves : _position;
          _crossBoundary(over: (end! - from) * (1 / _speed));
      }
    }
  }

  /// Where in the loaded media playback leaves for the preloaded item: its
  /// end, or as far ahead of it as a crossfade runs. Null for media that
  /// never ends.
  Duration? _leavesAt(Duration? end) {
    final seam = preloadedSeam;
    final into = _preloadedDuration;
    if (end == null || seam is! CrossfadeSeam || into == null) return end;
    final fade = crossfadeBetween(
      seam.length,
      from: end * (1 / _speed),
      into: into - (preloadedPosition ?? Duration.zero),
    );
    return end - fade * _speed;
  }

  /// Passes [wall] of a crossfade under way.
  void _fade(Duration wall) {
    final fade = overlap;
    if (fade == null) return;
    final left = fade.left - wall;
    overlap = left > Duration.zero ? (length: fade.length, left: left) : null;
  }

  /// Announces the end of the loaded media once more, with nothing moving:
  /// a platform whose end lands after whatever the position that reached
  /// it set off, in an order a test can place.
  void announceEnd() {
    if (loadedUrl == null) return;
    _end();
  }

  /// The media ran out. The end is told before the stop, the order
  /// just_audio reports them in (the end rides its playback events, the
  /// stop its player state, a hop later); the getters read stopped at
  /// once.
  void _end() {
    _ranOut = true;
    // An item still being prepared was not ready in time.
    _preloadGeneration++;
    final wasPlaying = _playing;
    _playing = false;
    _setState(EngineProcessingState.completed);
    if (!_completions.isClosed) _completions.add(null);
    if (wasPlaying && !_playings.isClosed) _playings.add(false);
  }

  /// Makes the preloaded item the loaded one, as the engine walking into
  /// it does, the one before it fading out under it for [over].
  void _crossBoundary({Duration over = Duration.zero}) {
    silenceLeft = null;
    overlap = over > Duration.zero ? (length: over, left: over) : null;
    final at = preloadedPosition ?? Duration.zero;
    final speed = preloadedSpeed;
    loadedUrl = preloadedUrl;
    loadedMimeType = preloadedMimeType;
    loadedClipStart = preloadedClipStart;
    loadedClipEnd = preloadedClipEnd;
    _duration = _preloadedDuration;
    preloadedUrl = null;
    preloadedMimeType = null;
    preloadedClipStart = null;
    preloadedClipEnd = null;
    preloadedSeam = null;
    preloadedPosition = null;
    preloadedSpeed = null;
    _preloadedDuration = null;
    if (!_durations.isClosed) _durations.add(_duration);
    _setPosition(at);
    if (speed != null && speed != _speed) {
      _speed = speed;
      if (!_speeds.isClosed) _speeds.add(speed);
    }
    if (!_boundaries.isClosed) _boundaries.add(null);
  }

  void _setPosition(Duration position) {
    _position = position;
    if (!_positions.isClosed) _positions.add(position);
  }

  void _setPlaying(bool playing) {
    if (_playing == playing) return;
    _playing = playing;
    if (!_playings.isClosed) _playings.add(playing);
  }

  void _setState(EngineProcessingState state) {
    if (_state == state) return;
    _state = state;
    if (!_states.isClosed) _states.add(state);
  }
}

/// What [FakeEngine.refuseNextPlay] reports, standing in for the browser's
/// "play() failed because the user didn't interact with the document
/// first". Nothing reads its contents; the refusal itself is the signal.
class _RefusedByPlatform implements Exception {
  const _RefusedByPlatform();

  @override
  String toString() => 'the platform refused to start playback';
}

/// What [FakeEngine.failNextLoad] puts inside the [MediaLoadException]
/// it throws.
///
/// Public, so a test can name the failure it arranged rather than
/// asserting on whatever type happened to come out.
class MediaWillNotOpen implements Exception {
  const MediaWillNotOpen();

  @override
  String toString() => 'the media would not open';
}

/// What a [FakeEngine.load] overtaken by a newer load or a stop throws
/// inside its [MediaLoadException], as just_audio interrupts one.
class LoadInterrupted implements Exception {
  const LoadInterrupted();

  @override
  String toString() => 'the load was interrupted';
}

/// What [FakeEngine.failPlayback] reports as the cause. Public for the
/// same reason as [MediaWillNotOpen].
class PlaybackDropped implements Exception {
  const PlaybackDropped();

  @override
  String toString() => 'the media stopped playing';
}

/// What [FakeEngine.failNextSetVolume] throws. Public for the same
/// reason as [MediaWillNotOpen].
class VolumeRefused implements Exception {
  const VolumeRefused();

  @override
  String toString() => 'the platform would not take the level';
}

/// What [FakeEngine.failNextStop] throws. Public for the same reason as
/// [MediaWillNotOpen].
class MediaWillNotRelease implements Exception {
  const MediaWillNotRelease();

  @override
  String toString() => 'the media would not be released';
}
