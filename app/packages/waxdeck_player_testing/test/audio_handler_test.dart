import 'package:flutter/foundation.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

/// The handler drives every OS media surface - the Android notification
/// and Auto, MediaSession in the browser, MPRIS, the Windows transport
/// controls - because all of them are
/// implementations of the one interface it speaks. Its state is what
/// each of them draws, so what it publishes is worth pinning.
///
/// Built directly rather than through `initWaxDeckAudioService`, which
/// registers with the platform: what is under test is the handler, not
/// the registration.
///
/// The controls are asserted by their labels rather than by naming
/// audio_service's own action constants, so this package keeps the
/// wrapping rule too: the handler stays the one file that touches those
/// types.
void main() {
  late FakeEngine engine;
  late WaxDeckAudioHandler handler;
  late List<String> played;
  late List<int> jumped;

  setUp(() {
    engine = FakeEngine();
    played = <String>[];
    jumped = <int>[];
    handler = WaxDeckAudioHandler(
      engine: engine,
      onPlayFromMediaId: (pid) async => played.add(pid),
      onSkipNext: () async {},
      onSkipPrevious: () async {},
      onSkipToQueueItem: (index) async => jumped.add(index),
      controlLabels: _labels,
    );
  });

  MediaSessionItem item(
    String id, {
    String title = 'Track',
    bool live = false,
  }) => MediaSessionItem(
    id: id,
    title: title,
    artist: 'Artist',
    album: 'Album',
    duration: live ? null : const Duration(minutes: 3),
    artUri: live ? null : Uri.parse('file:///covers/$id'),
    live: live,
  );

  test('a load of the app\'s own reads as playing and loading', () async {
    // The engine reads stopped through a stream reopened where it stood,
    // and idle where a failure came first: the lock screen keeps the
    // transport the app draws, and Android keeps its service.
    await pumpEventQueue();
    final before = handler.playbackState.value;
    expect(before.playing, isFalse);
    expect(before.processingState.name, 'idle');

    handler.publishOpening(true);
    final opening = handler.playbackState.value;
    expect(opening.playing, isTrue);
    expect(opening.processingState.name, 'loading');
    expect(opening.controls.map((c) => c.label), contains('Pause'));

    handler.publishOpening(false);
    final after = handler.playbackState.value;
    expect(after.playing, isFalse);
    expect(after.processingState.name, 'idle');
    expect(after.controls.map((c) => c.label), contains('Play'));
  });

  test('what is playing reaches the OS as a media item', () {
    handler.publish(item('tr-1'));

    final published = handler.mediaItem.value!;
    expect(published.id, 'tr-1');
    expect(published.title, 'Track');
    expect(published.artist, 'Artist');
    expect(published.album, 'Album');
    expect(published.duration, const Duration(minutes: 3));
    expect(published.artUri, Uri.parse('file:///covers/tr-1'));
    expect(published.isLive, isFalse);
  });

  test('nothing playing clears the metadata rather than leaving it', () {
    handler.publish(item('tr-1'));
    handler.publish(null);
    expect(handler.mediaItem.value, isNull);
  });

  test('a queue is published with the row that is playing', () async {
    handler.publishQueue(<MediaSessionItem>[
      item('tr-1'),
      item('tr-2', title: 'Second'),
    ], index: 1);

    expect(handler.queue.value.map((m) => m.id), <String>['tr-1', 'tr-2']);
    expect(handler.playbackState.value.queueIndex, 1);

    // A row chosen on a head unit steps the app's queue by index: the
    // same item queued twice is ordinary, and an id would step to the
    // wrong one of the pair.
    await handler.skipToQueueItem(1);
    expect(jumped, <int>[1]);
  });

  test('an empty queue has no row playing', () {
    handler.publishQueue(const <MediaSessionItem>[]);
    expect(handler.queue.value, isEmpty);
    expect(handler.playbackState.value.queueIndex, isNull);
  });

  test('an item offers the whole transport', () {
    handler.publish(item('tr-1'));

    final state = handler.playbackState.value;
    expect(state.controls.map((c) => c.label), <String>[
      'Previous',
      'Back 10 seconds',
      'Play',
      'Forward 30 seconds',
      'Next',
      'Stop',
    ]);
    expect(state.systemActions.map((a) => a.name), contains('seek'));
  });

  test('a station offers only the verb it has', () {
    handler.publish(item('rs-1', title: 'Fixture FM', live: true));

    final state = handler.playbackState.value;
    // No seek, no skip, no jumps: a station has no position to move and
    // nothing to step to, and four dead buttons on a steering wheel read
    // as an app that has broken. What is left is the one verb it has.
    expect(state.controls.map((c) => c.label), <String>['Play', 'Stop']);
    expect(state.systemActions.map((a) => a.name), isNot(contains('seek')));
    expect(handler.mediaItem.value!.isLive, isTrue);
  });

  test('an item after a station gets its transport back', () {
    handler.publish(item('rs-1', live: true));
    handler.publish(item('tr-1'));

    final state = handler.playbackState.value;
    expect(state.systemActions.map((a) => a.name), contains('seek'));
    expect(state.controls.map((c) => c.label), contains('Next'));
  });

  test('a browse leaf plays through the app rather than the engine', () async {
    await handler.playFromMediaId('tr-9');
    expect(played, <String>['tr-9']);
    expect(engine.loadedUrl, isNull);
  });

  test('the browse tree is empty where the build has no mirror', () async {
    expect(await handler.getChildren(browseRootId), isEmpty);
  });

  test('a swiped-away task finalizes, and is not a stop', () async {
    // Android keeps the foreground service alive after the app leaves
    // recents, which is what makes a queue survive an app switch - and
    // what left music playing out of a window somebody had thrown
    // away. Routed to the app's finalize rather than to its stop, and
    // the difference is the whole point: a stop is defined as the verb
    // that silences playback and leaves the checkpoint, the listen
    // report and the session Connect is advertising exactly where they
    // stood.
    var stopped = 0;
    var finalized = 0;
    // Its own engine, not the shared one: a handler subscribes to four
    // of the engine's streams in its constructor and has nothing that
    // unsubscribes, so a second one over `engine` would publish state
    // beside the setUp handler for the rest of the file.
    final ownEngine = FakeEngine();
    final routed = WaxDeckAudioHandler(
      engine: ownEngine,
      onPlayFromMediaId: (_) async {},
      onStop: () async => stopped++,
      onGoingAway: () async => finalized++,
      controlLabels: _labels,
    );
    // Loaded first, so the engine's state is one it could have left
    // rather than the one it was born in.
    await ownEngine.load('https://example.test/a.flac');

    await routed.onTaskRemoved();

    expect(finalized, 1);
    expect(stopped, 0, reason: 'a departure is not a stop');
    // And the sound goes with it: the service outlives the task, so
    // finalizing without silencing would leave music playing out of an
    // app that is gone.
    expect(ownEngine.processingState, EngineProcessingState.idle);
  });

  group('seeking from an OS surface', () {
    // A book's lock-screen scrubber spans the whole book, and a stream the
    // server cuts starts its own clock at the cut: the engine's position
    // is neither, so a seek or a hop made on the engine's clock lands in
    // the wrong place. The app's position and its seek are the ones.
    late FakeEngine ownEngine;
    late WaxDeckAudioHandler routed;
    late List<Duration> sought;
    var appPosition = const Duration(minutes: 10);

    setUp(() async {
      ownEngine = FakeEngine();
      sought = <Duration>[];
      appPosition = const Duration(minutes: 10);
      routed = WaxDeckAudioHandler(
        engine: ownEngine,
        onPlayFromMediaId: (_) async {},
        onSeek: (position) async => sought.add(position),
        position: () => appPosition,
        controlLabels: _labels,
      );
      await ownEngine.load('https://example.test/part-2.flac');
      await ownEngine.seek(const Duration(seconds: 15));
    });

    test('a seek goes to the app, not the engine', () async {
      await routed.seek(const Duration(minutes: 12));
      expect(sought, <Duration>[const Duration(minutes: 12)]);
      expect(ownEngine.position, const Duration(seconds: 15));
    });

    test('the hops step from where the app says it stands', () async {
      await routed.rewind();
      await routed.fastForward();
      expect(sought, <Duration>[
        const Duration(minutes: 9, seconds: 50),
        const Duration(minutes: 10, seconds: 30),
      ]);
    });

    test('a hop back never goes before the start', () async {
      appPosition = const Duration(seconds: 4);
      await routed.rewind();
      expect(sought, <Duration>[Duration.zero]);
    });

    test('the OS is told the app\'s position', () async {
      await ownEngine.play();
      await Future<void>.delayed(Duration.zero);
      expect(
        routed.playbackState.value.updatePosition,
        const Duration(minutes: 10),
      );
    });
  });

  group('the clock the OS runs on by itself', () {
    late WaxDeckAudioHandler playing;
    late FakeEngine sound;
    late int published;

    /// Built inside the test, whose clock the state is timed by.
    Future<void> play(WidgetTester tester, MediaSessionItem what) async {
      sound = FakeEngine();
      playing = WaxDeckAudioHandler(
        engine: sound,
        onPlayFromMediaId: (_) async {},
        controlLabels: _labels,
      )..publish(what);
      await sound.load('https://example.test/a.flac');
      await sound.play();
      await tester.pump();
      published = 0;
      playing.playbackState.skip(1).listen((_) => published++);
    }

    /// [time] passes, and [heard] of the item with it.
    Future<void> pass(
      WidgetTester tester,
      Duration time, {
      Duration heard = Duration.zero,
    }) async {
      await tester.pump(time);
      sound.advance(heard);
      await tester.pump();
    }

    testWidgets('is put right where the sound comes late', (tester) async {
      await play(tester, item('tr-1'));
      await pass(tester, const Duration(milliseconds: 900));
      expect(published, 0);
      await pass(tester, const Duration(milliseconds: 200));
      expect(published, 1);
      expect(playing.playbackState.value.updatePosition, Duration.zero);
    });

    testWidgets('is left alone while it is right', (tester) async {
      await play(tester, item('tr-1'));
      const passed = Duration(seconds: 40);
      await pass(tester, passed, heard: passed);
      expect(published, 0);
    });

    testWidgets('is told every second on Linux, which runs none', (
      tester,
    ) async {
      await play(tester, item('tr-1'));
      const passed = Duration(milliseconds: 1100);
      for (var told = 1; told <= 3; told++) {
        await pass(tester, passed, heard: passed);
        expect(published, told);
      }
      expect(playing.playbackState.value.updatePosition, passed * 3);
    }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

    testWidgets('is not looked at for a station after an item', (tester) async {
      await play(tester, item('tr-1'));
      playing.publish(item('station', live: true));
      await tester.pump();
      published = 0;
      await pass(tester, const Duration(hours: 1));
      expect(published, 0);
    });

    test('a station alone is not asked where it stands', () {
      final asked = _Asked();
      WaxDeckAudioHandler(
          engine: asked,
          onPlayFromMediaId: (_) async {},
          controlLabels: _labels,
        )
        ..publish(item('station', live: true))
        ..publish(null);
      expect(asked.times, 0);
    });
  });

  test('a task removed with no app behind it still stops the sound', () async {
    // The fallback the whole handler is written around: a build with no
    // session layer has nobody to route to, and silence is still the
    // right answer.
    await engine.load('https://example.test/a.flac');
    await handler.onTaskRemoved();
    expect(engine.processingState, EngineProcessingState.idle);
  });
}

const _labels = MediaControlLabels(
  play: 'Play',
  pause: 'Pause',
  stop: 'Stop',
  previous: 'Previous',
  next: 'Next',
  back: 'Back 10 seconds',
  forward: 'Forward 30 seconds',
);

/// Counts how often its positions are asked for.
class _Asked extends FakeEngine {
  int times = 0;

  @override
  Stream<Duration> get positionStream {
    times++;
    return super.positionStream;
  }
}
