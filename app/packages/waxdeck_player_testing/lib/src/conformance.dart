/// Behavioral conformance suite for [AudioEnginePort] implementations.
///
/// The same assertions run against any engine through an
/// [AudioEngineHarness]: the deterministic fake in this package's own
/// tests, and the real engines in the app's integration tests.
library;

import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

/// Adapts one engine implementation to the shared suite.
abstract class AudioEngineHarness {
  /// A fresh engine per test.
  ///
  /// A real-engine harness is expected to silence what it returns here:
  /// the suite plays minutes of a test tone through the machine's real
  /// output, and whoever is at the keyboard should not have to hear it.
  Future<AudioEnginePort> createEngine();

  /// The engine exactly as its constructor leaves it, for the few cases
  /// whose subject is that initial state - a harness that silences in
  /// [createEngine] has already destroyed what they assert on.
  ///
  /// Only a test that never plays may use this, which is what keeps the
  /// suite quiet: loading and reading make no sound. Fakes silence
  /// nothing, so for them the two are the same engine.
  Future<AudioEnginePort> createUnsilencedEngine() => createEngine();

  /// A URL the engine can load.
  String get mediaUrl;

  /// Duration of the media behind [mediaUrl].
  Duration get mediaDuration;

  /// Slack allowed when comparing positions and durations. Fakes are
  /// sample-exact and keep the default of zero; real engines interpolate
  /// positions between backend updates and need honest slack.
  Duration get tolerance => Duration.zero;

  /// A second URL the engine can load, used as the preloaded item at a
  /// boundary. The same media twice is fine: what the boundary cases
  /// assert is the crossing, not which file is playing.
  String get nextMediaUrl => mediaUrl;

  /// The seams the engine passes by, which must be what its
  /// [AudioEnginePort.supportsSeam] answers with a single item loaded. The
  /// port lets an engine that cannot degrade to load-on-advance, so a kind
  /// left out here is held to that instead.
  ///
  /// Asked of the harness rather than of the engine because it selects
  /// which tests are declared, and the engine does not exist until
  /// `setUp` has built one.
  Set<SeamKind> get seams => const {SeamKind.gapless};

  /// Advances playback by [amount] of media time and lets events settle.
  /// Fakes step a manual clock; a real-engine harness waits in wall
  /// time, seeking ahead first when the amount is large.
  Future<void> advance(AudioEnginePort engine, Duration amount);

  /// Lets [wall] of wall time pass, whatever playback does with it, and
  /// events settle. What the seam cases measure by: the silence between
  /// two items is time in which no position moves.
  Future<void> elapse(AudioEnginePort engine, Duration wall) =>
      Future<void>.delayed(wall);

  /// A URL no engine can open, for an item that cannot be prepared.
  String get unopenableUrl => '$mediaUrl.gone';

  /// Whether the engine opens any URL at all, as a fake does: the case that
  /// needs one refused is skipped with this reason, null to run it.
  String? get opensAnything => null;

  /// A timeline this harness's engine can actually play, or null for an
  /// engine that only ever holds one item. Non-null selects the
  /// timeline group, so the members here must line up with real media:
  /// the suite plays across their seams.
  TimelineMedia? get timeline => null;

  /// Makes the loaded timeline unservable, the way an expired token or
  /// an aged-out mint does. Only called when [timeline] is non-null.
  Future<void> loseTimeline(AudioEnginePort engine) async {}

  /// Whether [failPlayback] can make loaded media fail. Selects the
  /// failure group, like [timeline] selects the timeline one.
  bool get canFailPlayback => false;

  /// The media the failure group plays, which [failPlayback] must be able
  /// to cut. A real engine playing a local file has nothing to cut, so a
  /// real harness serves its own; fresh per call, since a cut is for good.
  /// Only called when [canFailPlayback] is true.
  Future<String> failableMedia() async => mediaUrl;

  /// Makes the media from [failableMedia] fail mid-play, the way a dropped
  /// connection does. Only called when [canFailPlayback] is true.
  Future<void> failPlayback(AudioEnginePort engine) async {}

  /// The formats [presentation] serves, the engine's own names; empty for
  /// a harness that serves none. Non-empty selects the presentation group,
  /// like [canFailPlayback] selects the failure one.
  List<String> get presentationFormats => const [];

  /// The media behind [mediaUrl] as an HLS presentation in [format], the
  /// way the server renders one item for a player that plays HLS, served
  /// fresh per call. With [refuseFrom], every segment from that index on
  /// is refused the way a busy server refuses a listen it had let go of:
  /// a 429 carrying the server's `transcode-limited` envelope, while both
  /// playlists still answer. Only called with a format from
  /// [presentationFormats].
  Future<String> presentation(String format, {int? refuseFrom}) async =>
      mediaUrl;

  Future<void> disposeEngine(AudioEnginePort engine) => engine.dispose();
}

void runAudioEngineConformance(String name, AudioEngineHarness harness) {
  // Seek targets scale with the media, so short real files and long fake
  // ones exercise the same shape: one quarter in, then three quarters.
  final quarter = harness.mediaDuration ~/ 4;
  final threeQuarters = harness.mediaDuration * 3 ~/ 4;

  void expectNear(Duration actual, Duration expected, String what) {
    expect(
      (actual - expected).abs(),
      lessThanOrEqualTo(harness.tolerance),
      reason:
          '$what should be within ${harness.tolerance} '
          'of $expected, was $actual',
    );
  }

  /// Plays [engine] on until [done], or for 20 seconds, then one beat
  /// more for anything that follows to show.
  ///
  /// The fake answers on the spot. A real engine hears of a dropped
  /// connection only when a reconnect is refused, and ExoPlayer only once
  /// its retries are spent and its buffer has played out, seconds later.
  /// The cap stays inside a test's own 30 seconds, so a miss reads as the
  /// event not arriving rather than as a timeout.
  Future<void> advanceUntil(
    AudioEnginePort engine,
    bool Function() done,
  ) async {
    final waited = Stopwatch()..start();
    while (!done() && waited.elapsed < const Duration(seconds: 20)) {
      await harness.advance(engine, Duration.zero);
    }
    await harness.advance(engine, Duration.zero);
  }

  group('$name conformance', () {
    late AudioEnginePort engine;

    setUp(() async {
      engine = await harness.createEngine();
    });

    tearDown(() => harness.disposeEngine(engine));

    test('load prepares media and reports ready', () async {
      await engine.load(harness.mediaUrl);
      expect(engine.processingState, EngineProcessingState.ready);
      expect(engine.duration, isNotNull);
      expectNear(engine.duration!, harness.mediaDuration, 'duration');
      expect(engine.playing, isFalse);
      expectNear(engine.position, Duration.zero, 'position after load');
    });

    test('load honors an initial position', () async {
      await engine.load(harness.mediaUrl, initialPosition: quarter);
      expectNear(engine.position, quarter, 'initial position');
    });

    test('load then play reports playing', () async {
      await engine.load(harness.mediaUrl);
      final transitions = <bool>[];
      final sub = engine.playingStream.listen(transitions.add);
      await engine.play();
      await harness.advance(engine, const Duration(seconds: 1));
      expect(engine.playing, isTrue);
      expect(transitions, contains(true));
      await sub.cancel();
    });

    test('play answers while the item is still playing', () async {
      // The port's promise is that play resolves once the request has
      // been taken, never when the item ends. Awaiting the end instead
      // is what one backend did for a whole phase: a caller waiting on
      // it published its transport only when the track finished, and a
      // live stream, which never finishes, published none at all. This
      // asks for the answer before the item can possibly be over.
      await engine.load(harness.mediaUrl);
      var answered = false;
      final request = engine.play().then((_) => answered = true);
      await harness.advance(engine, quarter);
      expect(
        answered,
        isTrue,
        reason:
            'play should answer when the request is taken, '
            'not when the item ends',
      );
      expect(engine.playing, isTrue);
      await engine.pause();
      await request;
    });

    test('a start that is taken reports no refusal', () async {
      // The other half of that contract: a platform that turns a start
      // down says so here rather than by throwing, so an engine that is
      // playing must stay silent on this stream. A refusal itself
      // cannot be provoked from a test - it takes a browser's autoplay
      // policy - so the surfaces that read it are exercised against the
      // fake instead.
      final refusals = <Object>[];
      final sub = engine.playbackRefused.listen(refusals.add);
      await engine.load(harness.mediaUrl);
      await engine.play();
      await harness.advance(engine, quarter);
      expect(refusals, isEmpty);
      await sub.cancel();
    });

    test('pause clears playing and keeps the position', () async {
      await engine.load(harness.mediaUrl);
      await engine.play();
      await harness.advance(engine, const Duration(seconds: 2));
      final before = engine.position;
      await engine.pause();
      expect(engine.playing, isFalse);
      expectNear(engine.position, before, 'position across pause');
    });

    test('seek updates the position', () async {
      await engine.load(harness.mediaUrl);
      final positions = <Duration>[];
      final sub = engine.positionStream.listen(positions.add);
      await engine.seek(threeQuarters);
      await harness.advance(engine, Duration.zero);
      expectNear(engine.position, threeQuarters, 'position after seek');
      expect(
        positions.any((p) => (p - threeQuarters).abs() <= harness.tolerance),
        isTrue,
        reason:
            'positionStream should report the seek target; '
            'saw $positions',
      );
      await sub.cancel();
    });

    test('a clip window plays as if it were the whole media', () async {
      await engine.load(
        harness.mediaUrl,
        clipStart: quarter,
        clipEnd: threeQuarters,
      );
      expect(engine.duration, isNotNull);
      expectNear(engine.duration!, threeQuarters - quarter, 'clipped duration');
      expectNear(engine.position, Duration.zero, 'position at the window head');
      // Window-relative to the caller: half way in is half way through
      // the window, not through the file it was carved from.
      final half = (threeQuarters - quarter) ~/ 2;
      await engine.seek(half);
      await harness.advance(engine, Duration.zero);
      expectNear(engine.position, half, 'position after seeking in a window');
    });

    test('a clip loaded part way in starts there in its window', () async {
      // By when it ends too, so that a player that starts at that place of
      // the file, and says another, is found out: it ends later by the
      // clip's start, which has to be longer than what is waited here.
      final start = harness.mediaDuration ~/ 2;
      final end = harness.mediaDuration * 7 ~/ 8;
      final at = harness.mediaDuration ~/ 8;
      await engine.load(
        harness.mediaUrl,
        clipStart: start,
        clipEnd: end,
        initialPosition: at,
      );
      expectNear(engine.position, at, 'position after the load');
      await engine.play();
      final done = engine.completed.first;
      await harness.advance(
        engine,
        end - start - at + const Duration(seconds: 1),
      );
      await done.timeout(const Duration(seconds: 1));
    });

    test('a window that names no start runs from the head', () async {
      // The first track carved out of a rip: a window that ends early
      // and starts where the file does.
      await engine.load(harness.mediaUrl, clipEnd: threeQuarters);
      expect(engine.duration, isNotNull);
      expectNear(engine.duration!, threeQuarters, 'open-start clip duration');
    });

    test('a clipped item ends at the end of its window', () async {
      await engine.load(
        harness.mediaUrl,
        clipStart: quarter,
        clipEnd: threeQuarters,
      );
      await engine.play();
      final done = engine.completed.first;
      await harness.advance(
        engine,
        threeQuarters - quarter + const Duration(seconds: 1),
      );
      await done.timeout(const Duration(seconds: 5));
      expect(engine.processingState, EngineProcessingState.completed);
      expect(engine.playing, isFalse);
    });

    test('completed fires when playback reaches the end', () async {
      await engine.load(harness.mediaUrl);
      await engine.play();
      final done = engine.completed.first;
      await harness.advance(
        engine,
        harness.mediaDuration + const Duration(seconds: 1),
      );
      await done.timeout(const Duration(seconds: 5));
      expect(engine.processingState, EngineProcessingState.completed);
      expect(engine.playing, isFalse);
    });

    // The pair to the assertion above. `playing` going false at the end
    // is what puts a play button back on every surface that has one -
    // the deck, the lock screen, a headset button, a head unit - so a
    // play from there has to be able to start the item again. An engine
    // whose underlying player treats "completed" as still-playing will
    // take the request and do nothing, which reads as a dead button.
    test('play after completion starts the item again', () async {
      await engine.load(harness.mediaUrl);
      await engine.play();
      final done = engine.completed.first;
      await harness.advance(
        engine,
        harness.mediaDuration + const Duration(seconds: 1),
      );
      await done.timeout(const Duration(seconds: 5));
      expect(engine.playing, isFalse, reason: 'precondition: it ended');

      await engine.play();
      expect(engine.playing, isTrue);
      expect(
        engine.processingState,
        isNot(EngineProcessingState.completed),
        reason: 'a replay leaves the completed state behind',
      );
      expectNear(engine.position, Duration.zero, 'a replay starts at the top');
      // The assertion with teeth. `playing` and the processing state
      // both turn on leaving `completed`, so a rewind that never
      // actually asked the platform to play would satisfy them both.
      // Only the clock moving says the sound is running again.
      await harness.advance(engine, quarter);
      expectNear(engine.position, quarter, 'the replay is really running');
    });

    test('the position at the end is the end', () async {
      await engine.load(harness.mediaUrl);
      await engine.play();
      final done = engine.completed.first;
      await harness.advance(
        engine,
        harness.mediaDuration + const Duration(seconds: 1),
      );
      await done.timeout(const Duration(seconds: 5));
      expectNear(engine.position, engine.duration!, 'position at the end');
    });

    // A listener who scrubs back once the last item is over, then presses
    // play: from the place they chose, not from the top.
    test('a seek back from the end is where the next play starts', () async {
      await engine.load(harness.mediaUrl);
      await engine.play();
      final done = engine.completed.first;
      await harness.advance(
        engine,
        harness.mediaDuration + const Duration(seconds: 1),
      );
      await done.timeout(const Duration(seconds: 5));
      await engine.seek(quarter);
      await harness.elapse(engine, const Duration(milliseconds: 500));
      expect(engine.playing, isFalse, reason: 'a seek starts nothing');
      expect(engine.processingState, isNot(EngineProcessingState.completed));
      expectNear(engine.position, quarter, 'position after the seek');

      await engine.play();
      await harness.advance(engine, const Duration(seconds: 1));
      expect(engine.playing, isTrue);
      // Counted from when play answered, so a slow device is further on.
      expect(
        engine.position,
        _between(quarter, quarter + const Duration(milliseconds: 2500)),
        reason: 'playing on from there, not from the top',
      );
    });

    test('bufferedPosition never exceeds the duration', () async {
      await engine.load(harness.mediaUrl);
      await engine.play();
      await harness.advance(engine, quarter);
      final duration = engine.duration;
      expect(duration, isNotNull);
      expect(
        engine.bufferedPosition,
        lessThanOrEqualTo(duration! + harness.tolerance),
      );
      expect(engine.bufferedPosition, greaterThanOrEqualTo(Duration.zero));
    });

    test('stop clears playing and returns to idle', () async {
      await engine.load(harness.mediaUrl);
      await engine.play();
      await engine.stop();
      expect(engine.playing, isFalse);
      expect(engine.processingState, EngineProcessingState.idle);
    });

    test('speed defaults to 1.0 and setSpeed reads back', () async {
      await engine.load(harness.mediaUrl);
      expect(engine.speed, closeTo(1.0, 0.001));
      await engine.setSpeed(1.5);
      expect(engine.speed, closeTo(1.5, 0.001));
    });

    test('speedStream emits the new speed', () async {
      await engine.load(harness.mediaUrl);
      final emitted = <double>[];
      final sub = engine.speedStream.listen(emitted.add);
      await engine.setSpeed(1.5);
      await harness.advance(engine, Duration.zero);
      expect(emitted.any((s) => (s - 1.5).abs() < 0.001), isTrue);
      await sub.cancel();
    });

    // Volume had no cases at all until a surface drew it: the two callers
    // it started with were the endpoint controller's session report and
    // its routed `set-volume`, neither of which reads the level back, so
    // nothing here was ever verified against a real engine.
    //
    // The only case that builds its own engine, because a real harness
    // silences the shared one - so the default asserted below would be
    // the harness's 0 rather than the engine's. Nothing here plays; it
    // loads and reads, which is what makes an unsilenced engine safe.
    test('volume defaults to 1.0 and setVolume reads back', () async {
      final fresh = await harness.createUnsilencedEngine();
      try {
        await fresh.load(harness.mediaUrl);
        expect(fresh.volume, closeTo(1.0, 0.001));
        await fresh.setVolume(0.4);
        expect(fresh.volume, closeTo(0.4, 0.001));
      } finally {
        await harness.disposeEngine(fresh);
      }
    });

    test('volumeStream emits the new volume', () async {
      await engine.load(harness.mediaUrl);
      final emitted = <double>[];
      final sub = engine.volumeStream.listen(emitted.add);
      await engine.setVolume(0.25);
      await harness.advance(engine, Duration.zero);
      expect(emitted.any((v) => (v - 0.25).abs() < 0.001), isTrue);
      await sub.cancel();
    });

    // Every case above subscribes before the level moves, which is the one
    // arrangement that cannot tell a seeded stream from a plain broadcast
    // one.
    test('volumeStream replays the current volume on listen', () async {
      await engine.load(harness.mediaUrl);
      await engine.setVolume(0.35);
      await harness.advance(engine, Duration.zero);
      expect(
        await engine.volumeStream.first,
        closeTo(0.35, 0.001),
        reason: 'volumeStream must seed a new listener with the current level',
      );
    });

    // The level is the listener's, not the track's: a queue crossing must
    // not put the room back to full.
    test('volume survives loading new media', () async {
      await engine.load(harness.mediaUrl);
      await engine.setVolume(0.3);
      await engine.load(harness.mediaUrl);
      expect(engine.volume, closeTo(0.3, 0.001));
    });

    test('speed persists across pause and play', () async {
      await engine.load(harness.mediaUrl);
      await engine.setSpeed(2.0);
      await engine.play();
      await harness.advance(engine, const Duration(seconds: 1));
      await engine.pause();
      expect(engine.speed, closeTo(2.0, 0.001));
      await engine.play();
      expect(engine.speed, closeTo(2.0, 0.001));
    });
  });

  group('$name gapless', () {
    late AudioEnginePort engine;

    setUp(() async {
      engine = await harness.createEngine();
    });

    tearDown(() => harness.disposeEngine(engine));

    /// Plays from wherever the engine sits off the end of the loaded
    /// item, then lets the crossing (or the completion) reach its
    /// listeners.
    Future<void> playPastTheEnd() async {
      await engine.play();
      await harness.advance(
        engine,
        harness.mediaDuration + const Duration(seconds: 1),
      );
      await harness.advance(engine, Duration.zero);
    }

    if (!harness.seams.contains(SeamKind.gapless)) {
      test('an engine that cannot preload still ends the queue', () async {
        await engine.load(harness.mediaUrl);
        await engine.preloadNext(harness.nextMediaUrl);
        var crossings = 0;
        var queueEnded = 0;
        final b = engine.itemBoundary.listen((_) => crossings++);
        final c = engine.completed.listen((_) => queueEnded++);
        await playPastTheEnd();
        expect(crossings, 0, reason: 'a no-op preload has nothing to cross');
        expect(
          queueEnded,
          1,
          reason:
              'the caller advances on completed, so degrading to '
              'load-on-advance has to reach it',
        );
        expect(engine.processingState, EngineProcessingState.completed);
        await b.cancel();
        await c.cancel();
      });
      return;
    }

    test('an item ending into a preloaded one fires the boundary', () async {
      await engine.load(harness.mediaUrl);
      await engine.preloadNext(harness.nextMediaUrl);
      var crossings = 0;
      var queueEnded = 0;
      final b = engine.itemBoundary.listen((_) => crossings++);
      final c = engine.completed.listen((_) => queueEnded++);
      await playPastTheEnd();
      expect(
        crossings,
        1,
        reason: 'the engine crossed into the preloaded item',
      );
      expect(
        queueEnded,
        0,
        reason:
            'an item ending into a preloaded one is item-ended, '
            'never queue-ended',
      );
      expect(engine.processingState, EngineProcessingState.ready);
      expect(engine.playing, isTrue);
      await b.cancel();
      await c.cancel();
    });

    test('the boundary neither pauses nor reloads', () async {
      await engine.load(harness.mediaUrl);
      await engine.preloadNext(harness.nextMediaUrl);
      await engine.play();
      // Subscribed after play, so what these collect is the crossing
      // and nothing else. Sample adjacency itself is asserted where a
      // manual clock makes it exact (the fake's own tests); across a
      // real backend the honest statement is that playback never
      // stopped and the media was never re-prepared.
      final playing = <bool>[];
      final states = <EngineProcessingState>[];
      final p = engine.playingStream.listen(playing.add);
      final s = engine.processingStateStream.listen(states.add);
      await harness.advance(
        engine,
        harness.mediaDuration + const Duration(seconds: 1),
      );
      await harness.advance(engine, Duration.zero);
      expect(
        playing,
        isNot(contains(false)),
        reason: 'playback should not stop across the boundary',
      );
      expect(
        states,
        isNot(contains(EngineProcessingState.idle)),
        reason: 'the media should not be released and re-prepared',
      );
      expect(states, isNot(contains(EngineProcessingState.completed)));
      await p.cancel();
      await s.cancel();
    });

    test('positions read against the item now playing', () async {
      await engine.load(harness.mediaUrl);
      await engine.preloadNext(harness.nextMediaUrl);
      await playPastTheEnd();
      expect(
        engine.position,
        lessThan(harness.mediaDuration),
        reason:
            'the position should have restarted against the preloaded '
            'item, not carried the finished one',
      );
      final before = engine.position;
      await harness.advance(engine, const Duration(seconds: 1));
      expect(
        engine.position,
        greaterThan(before),
        reason: 'the new item should still be running',
      );
    });

    test('a clip window is honored across the boundary', () async {
      await engine.load(harness.mediaUrl);
      await engine.preloadNext(
        harness.nextMediaUrl,
        clipStart: quarter,
        clipEnd: threeQuarters,
      );
      await playPastTheEnd();
      expect(engine.duration, isNotNull);
      expectNear(
        engine.duration!,
        threeQuarters - quarter,
        'preloaded clip duration',
      );
    });

    test('preloading again replaces what was waiting', () async {
      await engine.load(harness.mediaUrl);
      await engine.preloadNext(
        harness.nextMediaUrl,
        clipStart: quarter,
        clipEnd: threeQuarters,
      );
      await engine.preloadNext(harness.nextMediaUrl);
      await playPastTheEnd();
      expect(engine.duration, isNotNull);
      expectNear(
        engine.duration!,
        harness.mediaDuration,
        'duration after the replacing preload',
      );
    });

    test('the item after a boundary ends the queue', () async {
      await engine.load(harness.mediaUrl);
      await engine.preloadNext(harness.nextMediaUrl);
      var queueEnded = 0;
      final c = engine.completed.listen((_) => queueEnded++);
      await playPastTheEnd();
      expect(queueEnded, 0);
      await playPastTheEnd();
      expect(
        queueEnded,
        1,
        reason: 'nothing was preloaded behind the second item',
      );
      expect(engine.processingState, EngineProcessingState.completed);
      expect(engine.playing, isFalse);
      await c.cancel();
    });

    test(
      'clearPreload makes the end of the item the end of the queue',
      () async {
        await engine.load(harness.mediaUrl);
        await engine.preloadNext(harness.nextMediaUrl);
        await engine.clearPreload();
        var crossings = 0;
        var queueEnded = 0;
        final b = engine.itemBoundary.listen((_) => crossings++);
        final c = engine.completed.listen((_) => queueEnded++);
        await playPastTheEnd();
        expect(crossings, 0);
        expect(queueEnded, 1);
        await b.cancel();
        await c.cancel();
      },
    );

    test('loading clears a pending preload', () async {
      await engine.load(harness.mediaUrl);
      await engine.preloadNext(harness.nextMediaUrl);
      await engine.load(harness.mediaUrl);
      var crossings = 0;
      var queueEnded = 0;
      final b = engine.itemBoundary.listen((_) => crossings++);
      final c = engine.completed.listen((_) => queueEnded++);
      await playPastTheEnd();
      expect(
        crossings,
        0,
        reason: 'a fresh load starts a fresh window, preload included',
      );
      expect(queueEnded, 1);
      await b.cancel();
      await c.cancel();
    });

    test('a load that interrupts a preload owns the window', () async {
      await engine.load(harness.mediaUrl);
      // The shape of a real queue jump, and the one that actually races:
      // a preload that replaces a previous one has to drop the old
      // source before adding the new one, and the load lands in between.
      // What the load leaves behind has to be its own item and nothing
      // else. An engine that lets the interrupted preload settle into
      // the new window plays a track nobody queued, gaplessly.
      await engine.preloadNext(harness.nextMediaUrl);
      final preloading = engine.preloadNext(harness.nextMediaUrl);
      await Future<void>.delayed(Duration.zero);
      await engine.load(harness.mediaUrl);
      await preloading;
      var crossings = 0;
      var queueEnded = 0;
      final b = engine.itemBoundary.listen((_) => crossings++);
      final c = engine.completed.listen((_) => queueEnded++);
      await playPastTheEnd();
      expect(
        crossings,
        0,
        reason: 'the interrupted preload does not follow the loaded item',
      );
      expect(queueEnded, 1);
      await b.cancel();
      await c.cancel();
    });

    test('preloading before anything is loaded does nothing', () async {
      await engine.preloadNext(harness.nextMediaUrl);
      await engine.load(harness.mediaUrl);
      var crossings = 0;
      var queueEnded = 0;
      final b = engine.itemBoundary.listen((_) => crossings++);
      final c = engine.completed.listen((_) => queueEnded++);
      await playPastTheEnd();
      expect(
        crossings,
        0,
        reason: 'there was no item for the preload to follow',
      );
      expect(queueEnded, 1);
      await b.cancel();
      await c.cancel();
    });
  });

  _runSeamConformance(name, harness);

  if (harness.canFailPlayback) {
    // Media that loaded and then failed: the load had answered, so the
    // failure has nowhere to go but this stream, and a transport that went
    // on reading playing over it is the silence this exists to end.
    group('$name a failure after load', () {
      late AudioEnginePort engine;

      setUp(() async {
        engine = await harness.createEngine();
      });

      tearDown(() => harness.disposeEngine(engine));

      // The beat after the first failure is for a second one to show.
      Future<void> untilFailed(List<MediaFailure> failures) =>
          advanceUntil(engine, () => failures.isNotEmpty);

      test('is announced once, with the play intent', () async {
        final failures = <MediaFailure>[];
        final sub = engine.mediaFailed.listen(failures.add);
        await engine.load(await harness.failableMedia());
        await engine.play();
        await harness.advance(engine, quarter);
        expect(engine.playing, isTrue, reason: 'precondition: it was playing');
        await harness.failPlayback(engine);
        await untilFailed(failures);

        expect(failures, hasLength(1));
        expect(failures.single.wasPlaying, isTrue);
        expect(
          failures.single.fault,
          MediaFault.transport,
          reason: 'a dropped connection is the way to the media, not the media',
        );
        expect(engine.playing, isFalse, reason: 'nothing is playing now');
        await sub.cancel();
      });

      test('a later load works', () async {
        final failures = <MediaFailure>[];
        final sub = engine.mediaFailed.listen(failures.add);
        await engine.load(await harness.failableMedia());
        await engine.play();
        await harness.failPlayback(engine);
        await untilFailed(failures);
        expect(failures, isNotEmpty, reason: 'precondition: it failed');
        // The media that was cut stays cut; the later load is of the one
        // every other group plays.
        await engine.load(harness.mediaUrl);
        await engine.play();
        await harness.advance(engine, quarter);

        expect(engine.playing, isTrue);
        expect(engine.processingState, EngineProcessingState.ready);
        await sub.cancel();
      });
    });
  }

  final formats = harness.presentationFormats;
  if (formats.isNotEmpty) {
    // What the native apps play every capped, voice-boosted or carved
    // stream as: one item's HLS presentation, which the engine positions
    // itself. Opus is what a cap or a boost renders to, FLAC what a track
    // carved from a lossless rip does.
    group('$name an HLS presentation', () {
      late AudioEnginePort engine;

      setUp(() async {
        engine = await harness.createEngine();
      });

      tearDown(() => harness.disposeEngine(engine));

      for (final format in formats) {
        test('in $format loads at an initial position, its length the '
            'playlist\'s', () async {
          await engine.load(
            await harness.presentation(format),
            initialPosition: quarter,
          );
          expect(engine.processingState, EngineProcessingState.ready);
          expect(engine.duration, isNotNull);
          expectNear(engine.duration!, harness.mediaDuration, 'duration');
          expectNear(engine.position, quarter, 'initial position');
        });

        test('in $format seeks into a later segment and plays on', () async {
          await engine.load(await harness.presentation(format));
          await engine.play();
          await harness.advance(engine, const Duration(seconds: 1));
          await engine.seek(threeQuarters);
          // Settled, as the other seeks are: a position tick from before
          // the seek can land while the platform is still answering it.
          await harness.advance(engine, Duration.zero);
          final from = engine.position;
          expect(
            (from - threeQuarters).inMilliseconds,
            inInclusiveRange(
              -harness.tolerance.inMilliseconds,
              harness.tolerance.inMilliseconds * 2,
            ),
            reason: 'position after the seek, $from',
          );
          await harness.advance(engine, const Duration(milliseconds: 500));
          expect(engine.playing, isTrue);
          expect(engine.position, greaterThan(from), reason: 'it plays on');
        });

        test('in $format ends with completed at its length', () async {
          await engine.load(await harness.presentation(format));
          await engine.play();
          final done = engine.completed.first;
          await harness.advance(
            engine,
            harness.mediaDuration + const Duration(seconds: 1),
          );
          await done.timeout(const Duration(seconds: 5));
          expect(engine.processingState, EngineProcessingState.completed);
          expect(engine.playing, isFalse);
        });
      }

      // ExoPlayer retries a refused segment and then fails; mpv's demuxer
      // steps over it, plays what it had and ends. Either way the listener
      // has to hear that the stream stopped short, never that it ended:
      // an end marks an episode finished and rolls a book on.
      test('segments refused mid-listen fail it rather than end it', () async {
        final failures = <MediaFailure>[];
        var ended = false;
        final f = engine.mediaFailed.listen(failures.add);
        final c = engine.completed.listen((_) => ended = true);
        await engine.load(
          await harness.presentation(formats.first, refuseFrom: 2),
        );
        await engine.play();
        await advanceUntil(engine, () => failures.isNotEmpty || ended);

        expect(ended, isFalse, reason: 'it stopped short of its end');
        expect(failures, isNotEmpty, reason: 'and said so');
        expect(failures.first.fault, MediaFault.transport);
        expect(
          failures.first.refusal?.code,
          'transcode-limited',
          reason: 'the refusal is read off the segment it met',
        );
        expect(engine.playing, isFalse);
        await f.cancel();
        await c.cancel();
      });
    });
  }

  final timeline = harness.timeline;
  if (timeline == null) return;

  // A timeline engine crosses items inside media that never stops, so
  // the gapless contract above is met by an entirely different
  // mechanism. These assert that the seam still reads the same from
  // outside: same stream order, same accounting, same silence about a
  // move the caller made itself.
  group('$name timeline', () {
    late TimelineAudioEngine engine;

    setUp(() async {
      engine = await harness.createEngine() as TimelineAudioEngine;
    });

    tearDown(() => harness.disposeEngine(engine));

    test('a timeline loads at the member it was asked for', () async {
      await engine.loadTimeline(timeline, member: 1);
      expect(engine.processingState, EngineProcessingState.ready);
      expect(engine.loadedTimeline?.url, timeline.url);
      expect(engine.currentMember, 1);
      expectNear(engine.position, Duration.zero, 'position');
      expectNear(
        engine.duration ?? Duration.zero,
        Duration(milliseconds: timeline.memberDurationMs(1)),
        'the member\'s own duration',
      );
    });

    test(
      'crossing a seam reports the new member and then the boundary',
      () async {
        await engine.loadTimeline(timeline);
        final order = <String>[];
        final d = engine.durationStream.listen((_) => order.add('duration'));
        final b = engine.itemBoundary.listen((_) => order.add('boundary'));
        var queueEnded = 0;
        final c = engine.completed.listen((_) => queueEnded++);
        await engine.play();
        await harness.advance(
          engine,
          Duration(milliseconds: timeline.seamMs(0) + 200),
        );

        expect(engine.currentMember, 1);
        expect(order.contains('boundary'), isTrue);
        expect(
          order.indexOf('duration'),
          lessThan(order.indexOf('boundary')),
          reason: 'the new member\'s duration lands before the crossing',
        );
        expect(engine.playing, isTrue, reason: 'a seam does not stop playback');
        expect(queueEnded, 0, reason: 'the queue has not ended at a seam');
        await d.cancel();
        await b.cancel();
        await c.cancel();
      },
    );

    test('seekToMember moves without a crossing', () async {
      await engine.loadTimeline(timeline);
      var crossings = 0;
      final b = engine.itemBoundary.listen((_) => crossings++);
      await engine.seekToMember(1, Duration.zero);
      await harness.advance(engine, Duration.zero);

      expect(engine.currentMember, 1);
      expect(
        crossings,
        0,
        reason: 'nothing played its way over, so nothing crossed',
      );
      await b.cancel();
    });

    test('the last member ends the queue', () async {
      final last = timeline.members.length - 1;
      await engine.loadTimeline(timeline, member: last);
      var queueEnded = 0;
      final c = engine.completed.listen((_) => queueEnded++);
      await engine.play();
      await harness.advance(
        engine,
        Duration(milliseconds: timeline.memberDurationMs(last)) +
            const Duration(seconds: 1),
      );

      expect(queueEnded, 1);
      expect(engine.processingState, EngineProcessingState.completed);
      await c.cancel();
    });

    test('a timeline that stops being servable is announced', () async {
      await engine.loadTimeline(timeline);
      final losses = <bool>[];
      final l = engine.timelineLost.listen(losses.add);
      await engine.play();
      // Read before the loss rather than assumed: a harness whose
      // browser refuses a play no gesture led to never got there, and
      // the contract is that a loss reports the state it interrupted -
      // not that there was always one to interrupt.
      final wasPlaying = engine.playing;
      await harness.loseTimeline(engine);
      await harness.advance(engine, Duration.zero);

      expect(losses, hasLength(1));
      // The one thing a reload cannot read back: silencing the stream
      // is part of losing it, so `playing` is already false by the time
      // anybody is told, and a recovery that consulted it would bring
      // the music back stopped.
      expect(
        losses.single,
        wasPlaying,
        reason: 'a loss says whether it was playing when it happened',
      );
      expect(engine.playing, isFalse);
      await l.cancel();
    });

    test('a lost timeline that was not playing says so', () async {
      await engine.loadTimeline(timeline);
      final losses = <bool>[];
      final l = engine.timelineLost.listen(losses.add);
      await harness.loseTimeline(engine);
      await harness.advance(engine, Duration.zero);

      expect(losses, <bool>[false]);
      await l.cancel();
    });
  });
}

/// The silence the pause cases ask for, and the overlap the crossfade
/// ones do. Short enough for a real engine's wall clock, long enough to
/// tell from its slack.
const _pause = Duration(seconds: 1);
const _overlap = Duration(seconds: 2);

/// How often the seam cases look: fine enough to time a seam by.
const _look = Duration(milliseconds: 50);

Matcher _between(Duration low, Duration high) =>
    allOf(greaterThanOrEqualTo(low), lessThanOrEqualTo(high));

/// How an item passes into the one prepared behind it, for each kind of
/// seam the harness says its engine has.
///
/// Read off what the port promises: when the crossing is announced, what
/// the engine reads meanwhile, and what a listener's hand on the transport
/// does to it. What is heard, the levels of a fade above all, is measured
/// off a recording instead (an engine has no way to hear itself).
void _runSeamConformance(String name, AudioEngineHarness harness) {
  final length = harness.mediaDuration;
  final quarter = length ~/ 4;
  final slack = harness.tolerance;

  group('$name seams', () {
    late AudioEnginePort engine;
    late List<bool> playing;
    late List<EngineProcessingState> states;
    late int crossings;
    late int ends;
    final subs = <StreamSubscription<Object?>>[];

    setUp(() async {
      engine = await harness.createEngine();
      playing = [];
      states = [];
      crossings = 0;
      ends = 0;
    });

    tearDown(() async {
      for (final sub in subs) {
        await sub.cancel();
      }
      subs.clear();
      await harness.disposeEngine(engine);
    });

    /// Loads an item [before] its end with the next one behind it by
    /// [seam], and plays. What the collectors hold starts here.
    Future<void> approach(
      Seam seam, {
      Duration before = const Duration(seconds: 3),
      Duration? clipStart,
      Duration? clipEnd,
      Duration? initialPosition,
      double? speed,
    }) async {
      await engine.load(harness.mediaUrl, initialPosition: length - before);
      await engine.preloadNext(
        harness.nextMediaUrl,
        clipStart: clipStart,
        clipEnd: clipEnd,
        seam: seam,
        initialPosition: initialPosition,
        speed: speed,
      );
      await engine.play();
      subs
        ..add(engine.itemBoundary.listen((_) => crossings++))
        ..add(engine.completed.listen((_) => ends++))
        ..add(engine.playingStream.listen(playing.add))
        ..add(engine.processingStateStream.listen(states.add));
    }

    /// Lets wall time pass until [done], up to [most]; answers how much
    /// did.
    Future<Duration> until(
      bool Function() done, {
      Duration most = const Duration(seconds: 12),
    }) async {
      final real = Stopwatch()..start();
      var stepped = Duration.zero;
      while (!done() && stepped < most) {
        await harness.elapse(engine, _look);
        stepped += _look;
      }
      // A fake's time is what it was stepped by, a real engine's the wall
      // clock's, which each look can run over.
      return slack == Duration.zero ? stepped : real.elapsed;
    }

    bool atTheEnd() => engine.position >= length - slack ~/ 4;

    void expectNeverStopped() {
      expect(playing, isNot(contains(false)), reason: 'it never stopped');
      expect(states, isNot(contains(EngineProcessingState.idle)));
      expect(states, isNot(contains(EngineProcessingState.completed)));
      expect(ends, 0, reason: 'a crossing is no end of the queue');
    }

    test('supportsSeam answers what the engine passes by', () async {
      await engine.load(harness.mediaUrl);
      expect({
        for (final kind in SeamKind.values)
          if (engine.supportsSeam(kind)) kind,
      }, harness.seams);
    });

    for (final (kind, seam) in [
      (SeamKind.gapless, const Seam.gapless()),
      (SeamKind.pause, const Seam.pause(_pause)),
      (SeamKind.crossfade, const Seam.crossfade(_overlap)),
    ]) {
      if (!harness.seams.contains(kind)) {
        test('a ${kind.name} seam it has not got ends the queue', () async {
          await approach(seam);
          await until(() => ends > 0 || crossings > 0);
          expect(crossings, 0);
          expect(ends, 1);
        });
        continue;
      }

      test('a ${kind.name} seam starts the next item at its own place and '
          'speed', () async {
        final speeds = <double>[];
        await approach(seam, initialPosition: quarter, speed: 1.5);
        subs.add(engine.speedStream.listen(speeds.add));
        await until(() => crossings > 0);
        expect(crossings, 1);
        expect(engine.position, greaterThanOrEqualTo(quarter - slack));
        expect(engine.position, lessThan(quarter + slack + _overlap));
        expect(engine.speed, closeTo(1.5, 0.001));
        expect(speeds.last, closeTo(1.5, 0.001));
        final from = engine.position;
        await harness.elapse(engine, const Duration(seconds: 1));
        expect(engine.position, greaterThan(from), reason: 'it plays on');
        expectNeverStopped();
      });

      test('a ${kind.name} seam cleared before the end is the end', () async {
        await approach(seam);
        await engine.clearPreload();
        await until(() => ends > 0 || crossings > 0);
        expect(crossings, 0);
        expect(ends, 1);
        expect(engine.processingState, EngineProcessingState.completed);
      });

      // Only a join is left to a player with a list of its own.
      final mayCross = kind == SeamKind.gapless;

      test('a ${kind.name} seam waits for a play where a paused item is moved '
          'to its end', () async {
        await approach(seam, before: const Duration(seconds: 6));
        await engine.pause();
        await engine.seek(length);
        await harness.elapse(engine, const Duration(seconds: 2));
        expect(engine.playing, isFalse, reason: 'nobody asked for sound');
        expect(ends, 0);
        // Such a player may step on to the next item, paused.
        if (!mayCross) expect(crossings, 0);

        await engine.play();
        await until(() => crossings > 0);
        expect(crossings, 1);
        expect(ends, 0);
        expect(engine.playing, isTrue);
      });

      // A player with a list of its own may open the item only as it gets to
      // it: it then crosses, and fails it as it would any item it holds.
      // What no player may do is fall silent with nothing said, or fail the
      // item before it.
      test('a ${kind.name} seam into media that will not open ends the queue'
          '${mayCross ? ' or fails the item' : ''}', () async {
        final failures = <MediaFailure>[];
        await engine.load(
          harness.mediaUrl,
          initialPosition: length - const Duration(seconds: 2),
        );
        subs
          ..add(engine.itemBoundary.listen((_) => crossings++))
          ..add(engine.completed.listen((_) => ends++))
          ..add(engine.mediaFailed.listen(failures.add));
        // Not waited for: an engine may take its whole load deadline to
        // give up on it, and the item before it ends meanwhile.
        final prepared = engine.preloadNext(harness.unopenableUrl, seam: seam);
        await engine.play();
        await until(() => ends > 0 || crossings > 0 || failures.isNotEmpty);
        if (mayCross && crossings > 0) {
          await until(() => failures.isNotEmpty);
          expect(failures, hasLength(1));
          expect(engine.playing, isFalse);
          expect(ends, 0);
          return;
        }
        expect(failures, isEmpty);
        expect(ends, 1);
        expect(crossings, 0);
        await prepared;
      }, skip: harness.opensAnything);

      test('a load ends a ${kind.name} seam under way', () async {
        await approach(seam);
        await until(() => crossings > 0 || atTheEnd());
        await engine.load(
          harness.mediaUrl,
          initialPosition: length - const Duration(seconds: 1),
        );
        crossings = 0;
        await engine.play();
        await until(() => ends > 0 || crossings > 0);
        expect(crossings, 0, reason: 'nothing follows what was loaded');
        expect(ends, 1);
      });

      test('a stop ends a ${kind.name} seam under way', () async {
        await approach(seam);
        await until(() => crossings > 0 || atTheEnd());
        await engine.stop();
        crossings = 0;
        await harness.elapse(engine, _pause + _overlap);
        expect(engine.playing, isFalse);
        expect(engine.processingState, EngineProcessingState.idle);
        expect(crossings, 0);
      });
    }

    if (harness.seams.contains(SeamKind.pause)) {
      test('a pause crosses once its silence is over', () async {
        await approach(const Seam.pause(_pause));
        await until(atTheEnd);
        expect(crossings, 0, reason: 'nothing follows straight away');
        final silence = await until(() => crossings > 0);
        expect(crossings, 1);
        expect(
          silence,
          _between(_pause - slack, _pause + slack * 2),
          reason: 'the silence between the two',
        );
        expect(engine.duration, isNotNull);
        expect(engine.position, lessThan(length - slack));
        final from = engine.position;
        await harness.elapse(engine, const Duration(seconds: 1));
        expect(engine.position, greaterThan(from), reason: 'it plays on');
        expectNeverStopped();
      });

      test('the silence reads as the end of the item before it', () async {
        await approach(const Seam.pause(_pause));
        await until(atTheEnd);
        await harness.elapse(engine, _pause ~/ 3);
        expect(crossings, 0, reason: 'precondition: still silent');
        expect(engine.playing, isTrue);
        expect(engine.processingState, EngineProcessingState.ready);
        expect(
          (engine.position - length).abs(),
          lessThanOrEqualTo(slack),
          reason: 'position in the silence, ${engine.position}',
        );
      });

      test('a pause in the silence holds what is left of it', () async {
        await approach(const Seam.pause(_pause));
        await until(atTheEnd);
        await engine.pause();
        expect(engine.playing, isFalse);
        await harness.elapse(engine, _pause * 2);
        expect(crossings, 0, reason: 'a paused silence does not run out');
        await engine.play();
        expect(engine.playing, isTrue);
        final rest = await until(() => crossings > 0);
        expect(crossings, 1);
        expect(rest, lessThanOrEqualTo(_pause + slack * 2));
        expect(ends, 0);
      });

      test('a seek in the silence takes the item up again', () async {
        await approach(const Seam.pause(_pause));
        await until(atTheEnd);
        await harness.elapse(engine, _look);
        await engine.seek(length - const Duration(seconds: 2));
        await harness.elapse(engine, const Duration(seconds: 1));
        expect(crossings, 0, reason: 'its silence went with the seek');
        expect(engine.playing, isTrue);
        expect(
          engine.position,
          greaterThan(length - const Duration(seconds: 2)),
          reason: 'playing on from there',
        );
        await until(() => crossings > 0);
        expect(crossings, 1, reason: 'the next item is still behind it');
        expect(ends, 0);
      });

      test('moved back out of the silence and on to the end again, both '
          'paused, it still waits for a play', () async {
        await approach(const Seam.pause(_pause));
        await until(atTheEnd);
        await harness.elapse(engine, _look);
        await engine.pause();
        await engine.seek(quarter);
        await harness.elapse(engine, _look);
        await engine.seek(length);
        await harness.elapse(engine, _pause + _look);
        expect(engine.playing, isFalse);
        expect(crossings, 0);

        await engine.play();
        await until(() => crossings > 0);
        expect(crossings, 1);
        expect(ends, 0);
      });

      test('an item cleared in the silence leaves the end', () async {
        await approach(const Seam.pause(_pause));
        await until(atTheEnd);
        await harness.elapse(engine, _look);
        expect(ends, 0, reason: 'precondition: still silent');
        await engine.clearPreload();
        await harness.elapse(engine, _pause);
        expect(ends, 1);
        expect(crossings, 0);
        expect(engine.playing, isFalse);
      });
    }

    if (harness.seams.contains(SeamKind.crossfade)) {
      /// Where the item before stood when the next one was crossed into:
      /// the furthest it was reported at, since the next one's own first
      /// position lands ahead of the crossing.
      Future<Duration> leftAt() async {
        var last = engine.position;
        final watch = engine.positionStream.listen((position) {
          if (position > last) last = position;
        });
        await until(() => crossings > 0);
        await watch.cancel();
        return last;
      }

      test('a crossfade crosses its length before the end', () async {
        await approach(
          const Seam.crossfade(_overlap),
          before: const Duration(seconds: 4),
        );
        final left = await leftAt();
        expect(crossings, 1);
        expect(
          (length - left - _overlap).abs(),
          lessThanOrEqualTo(slack + _look),
          reason: 'the item before stood at $left of $length',
        );
        // The overlap plays out, and the item before it ends inside it.
        await harness.elapse(engine, _overlap + _pause);
        expect(crossings, 1, reason: 'one seam, one crossing');
        expect(
          engine.position,
          _between(_overlap, _overlap + _pause + slack * 2),
          reason: 'the next item has run since the crossing',
        );
        expectNeverStopped();
      });

      test('a crossfade takes a third of a short item at most', () async {
        await approach(
          const Seam.crossfade(_overlap),
          before: const Duration(seconds: 4),
          clipEnd: const Duration(seconds: 3),
        );
        final left = await leftAt();
        expect(
          (length - left - const Duration(seconds: 1)).abs(),
          lessThanOrEqualTo(slack + _look),
          reason: 'the item before stood at $left of $length',
        );
      });

      test('the level set is the level read through a crossfade', () async {
        await engine.setVolume(0.004);
        final levels = <double>[];
        await approach(const Seam.crossfade(_overlap));
        await until(() => crossings > 0);
        subs.add(engine.volumeStream.listen(levels.add));
        await harness.elapse(engine, _overlap ~/ 4);
        expect(engine.volume, closeTo(0.004, 0.0001));
        // As the sleep timer turns it down, over whichever items sound.
        await engine.setVolume(0.002);
        await harness.elapse(engine, _overlap);
        expect(engine.volume, closeTo(0.002, 0.0001));
        expect(
          levels.toSet().difference({0.004, 0.002}),
          isEmpty,
          reason: 'the fade is no change of level, saw $levels',
        );
      });

      test('a pause holds a crossfade, and a play goes on with it', () async {
        await approach(const Seam.crossfade(_overlap));
        await until(() => crossings > 0);
        await harness.elapse(engine, _overlap ~/ 4);
        await engine.pause();
        final at = engine.position;
        await harness.elapse(engine, _overlap);
        expect(engine.playing, isFalse);
        expect((engine.position - at).abs(), lessThanOrEqualTo(slack));
        await engine.play();
        await harness.elapse(engine, _overlap);
        expect(engine.playing, isTrue);
        expect(engine.position, greaterThan(at));
        expect(crossings, 1);
        expect(ends, 0, reason: 'the item before it is nobody\'s to end');
      });

      test('a seek in a crossfade moves the item crossed into', () async {
        await approach(const Seam.crossfade(_overlap));
        await until(() => crossings > 0);
        await engine.seek(quarter * 2);
        await harness.elapse(engine, _overlap);
        expect(engine.playing, isTrue);
        expect(
          engine.position,
          _between(
            quarter * 2 + _overlap - slack * 2,
            quarter * 2 + _overlap + slack * 2,
          ),
        );
        expect(ends, 0);
        expect(crossings, 1);
      });

      test('the next item can be prepared while the last one fades', () async {
        await approach(const Seam.crossfade(_overlap));
        await until(() => crossings > 0);
        // Which may wait for what is still fading out.
        var prepared = false;
        unawaited(
          engine
              .preloadNext(
                harness.nextMediaUrl,
                seam: const Seam.crossfade(_overlap),
              )
              .then((_) => prepared = true),
        );
        await until(() => prepared);
        await engine.seek(length - const Duration(seconds: 3));
        await until(() => crossings > 1);
        expect(crossings, 2);
        expect(ends, 0);
      });
    }
  });
}
