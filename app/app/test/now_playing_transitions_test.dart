import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/connectivity/connectivity_port.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/player/playback_session.dart';
import 'package:waxdeck/src/player/sleep_timer.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/settings/client_prefs.dart';
import 'package:waxdeck/src/settings/transitions.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'transitions_host.dart';

const _a = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';
const _b = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKB';
const _c = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKC';
const _show = 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01';
const _e1 = 'ep-01JZX5N8QW3F4V9T2B7KDEP0001';
const _e2 = 'ep-01JZX5N8QW3F4V9T2B7KDEP0002';
const _book = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK01';

const _itemMs = 214000;
const _partMs = 60000;

const _standard = Transitions();
const _faded = Transitions(music: MusicTransition.crossfade);
const _spokenJoined = Transitions(spoken: SpokenTransition.gapless);
const _pause = Seam.pause(kStandardPause);

const _source = QueueSource(
  kind: QueueSourceKind.playlist,
  label: 'Mixed',
  pid: 'pl-1',
);

ItemSummary _track(String pid, int number) => ItemSummary(
  pid: pid,
  mediaType: MediaType.music,
  title: 'Track $number',
  durationMs: _itemMs,
  albumPid: 'al-1',
  trackNumber: number,
);

final _bookItem = testItem(
  _book,
  mediaType: MediaType.audiobook,
  title: 'Three Parts',
  durationMs: 3 * _partMs,
);

/// Playback over an app's engine: one that passes from item to item itself
/// and plays no timelines.
class _Harness {
  _Harness({
    Transitions transitions = _standard,
    SubscriptionSettings show = const SubscriptionSettings(),
    this.downloads,
    int episodeMs = _itemMs,
    bool fetched = true,
    FakeEngine? engine,
    DateTime Function()? clock,
    bool metered = false,
  }) : engine =
           engine ??
           FakeEngine(mediaDuration: const Duration(milliseconds: _itemMs)) {
    episodes = [
      for (final pid in [_e1, _e2])
        testEpisode(
          pid,
          showPid: _show,
          durationMs: episodeMs,
          downloaded: fetched,
        ),
    ];
    repo = FakeRepository(items: [testItem(_a), testItem(_b), testItem(_c)])
      ..addSubscription(testShow(_show), settings: show)
      ..episodesByShow[_show] = episodes
      ..books[_book] = testBook(_book, durationMs: 3 * _partMs, partCount: 3);
    this.engine.timelinesReady = false;
    container = appContainer(
      repo: repo,
      engine: this.engine,
      downloads: downloads,
      extra: [
        transitionsAs(transitions),
        if (clock != null) wallClockProvider.overrideWithValue(clock),
        if (metered) connectivityProvider.overrideWithValue(const _Metered()),
      ],
    );
  }

  final FakeDownloads? downloads;
  late final List<EpisodeSummary> episodes;
  late final FakeRepository repo;
  late final ProviderContainer container;
  final FakeEngine engine;

  NowPlayingController get playback =>
      container.read(nowPlayingProvider.notifier);
  QueueController get queue => container.read(queueControllerProvider.notifier);
  NowPlaying get now => container.read(nowPlayingProvider);
  String? get current => container.read(queueControllerProvider).currentPid;

  Iterable<ListenSession> listensOf(String pid) =>
      repo.reportedSessions.where((s) => s.pid == pid);

  List<int> placesOf(String pid) => [
    for (final call in repo.putPlayStateCalls)
      if (call.pid == pid) call.positionMs,
  ];

  void play(List<ItemSummary> items, {int? positionMs}) =>
      playback.play(items, source: _source, positionMs: positionMs);

  Future<void> start(List<ItemSummary> items, {int? positionMs}) async {
    play(items, positionMs: positionMs);
    await pumpEventQueue();
    expect(engine.playing, isTrue);
  }

  /// Jumps to [ms] of the loaded media, not listening to what it passes.
  Future<void> skipTo(int ms) async {
    final left = Duration(milliseconds: ms) - engine.position;
    engine.advance(left * (1 / engine.speed));
    await pumpEventQueue();
  }

  /// Plays [ms] in steps that count as listening.
  Future<void> listen(int ms) async {
    for (var played = 0; played < ms; played += 500) {
      engine.advance(const Duration(milliseconds: 500));
      await pumpEventQueue();
    }
  }
}

/// Tells where the item crossed into stands a turn of the event loop before
/// it tells of the crossing, as a player whose two reports are not one does.
class _PositionFirst extends FakeEngine {
  _PositionFirst({super.mediaDuration}) {
    super.itemBoundary.listen((_) => Timer.run(() => _told.add(null)));
  }

  final _told = StreamController<void>.broadcast();

  @override
  Stream<void> get itemBoundary => _told.stream;
}

/// A link that says it is metered.
class _Metered implements ConnectivityPort {
  const _Metered();

  @override
  Future<ConnectionCost> cost() async => ConnectionCost.metered;

  @override
  Stream<ConnectionCost> get costs => const Stream.empty();

  @override
  Stream<void> get returns => const Stream.empty();
}

/// Will not let go of what it was given to play next while [keeps].
class _HoldsOn extends FakeEngine {
  _HoldsOn({super.mediaDuration});

  bool keeps = false;

  @override
  Future<void> clearPreload() =>
      keeps ? Future.error(TimeoutException('kept')) : super.clearPreload();
}

void main() {
  group('music', () {
    test('standard passes on a second after the end, with no load', () async {
      final h = _Harness();
      await h.start([testItem(_a), testItem(_b)]);
      await h.skipTo(190000);
      expect(h.engine.preloadedUrl, contains(_b));
      expect(h.engine.preloadedSeam, _pause);

      await h.listen(24500);
      expect(h.engine.silenceLeft, isNotNull);
      expect(h.current, _a, reason: 'the silence is still the first one\'s');
      expect(h.playback.meansToPlay, isTrue);

      await h.listen(1000);
      expect(h.current, _b);
      expect(h.now.item?.pid, _b);
      expect(h.engine.loadedUrls, hasLength(1));
      expect(h.listensOf(_a).single.finished, isTrue);
      expect(h.placesOf(_a).last, 0);
    });

    test('gapless passes on at the end', () async {
      final h = _Harness(transitions: kGaplessMusic);
      await h.start([testItem(_a), testItem(_b)]);
      await h.skipTo(190000);
      expect(h.engine.preloadedSeam, const Seam.gapless());

      await h.listen(24500);
      expect(h.current, _b);
      expect(h.engine.loadedUrls, hasLength(1));
    });

    test('a crossfade passes on as the overlap begins, the first finished '
        'there', () async {
      final h = _Harness(transitions: _faded);
      await h.start([testItem(_a), testItem(_b)]);
      await h.skipTo(190000);
      expect(
        h.engine.preloadedSeam,
        const Seam.crossfade(Duration(seconds: 6)),
      );

      await h.listen(18500);
      expect(h.engine.overlap, isNotNull);
      expect(h.current, _b);
      expect(h.listensOf(_a).single.finished, isTrue);
      expect(h.placesOf(_a).last, 0);

      await h.listen(4000);
      h.queue.clear();
      await pumpEventQueue();
      expect(h.listensOf(_b).single.msPlayed, greaterThanOrEqualTo(4000));
    });

    test('a short track faded out of was still heard for over half', () async {
      final h = _Harness(
        transitions: const Transitions(
          music: MusicTransition.crossfade,
          crossfadeSeconds: 12,
        ),
      );
      h.engine.mediaDuration = const Duration(seconds: 24);
      final short = testItem(_a, durationMs: 24000);
      await h.start([short, testItem(_b, durationMs: 24000)]);
      await h.listen(16500);
      expect(h.current, _b);
      final heard = h.listensOf(_a).single;
      expect(heard.finished, isTrue);
      expect(heard.msPlayed, greaterThanOrEqualTo(12000));
    });

    test('a crossfade joins where the player takes the track for shorter '
        'than it is', () async {
      final h = _Harness(transitions: _faded);
      h.engine.mediaDuration = const Duration(seconds: 80);
      await h.start([testItem(_a, durationMs: 120000), testItem(_b)]);
      await h.skipTo(60000);
      expect(h.engine.preloadedSeam, const Seam.gapless());
    });

    test('a crossfade joins neighbours on an album', () async {
      final h = _Harness(transitions: _faded);
      await h.start([_track(_a, 1), _track(_b, 2)]);
      await h.skipTo(190000);
      expect(h.engine.preloadedSeam, const Seam.gapless());
    });

    test('a choice made mid-track, playing or paused, is the next seam\'s, '
        'and one that changes nothing leaves it', () async {
      final h = _Harness(transitions: _faded);
      await h.start([testItem(_a), testItem(_b)]);
      await h.skipTo(190000);
      h.container.choose(_standard);
      await pumpEventQueue();
      expect(h.engine.preloadedSeam, _pause);

      await h.playback.transportPause();
      h.container.choose(kGaplessMusic);
      await pumpEventQueue();
      expect(h.engine.preloadedSeam, const Seam.gapless());

      final asked = h.repo.playInfoCalls.length;
      h.container.choose(
        const Transitions(
          music: MusicTransition.gapless,
          spoken: SpokenTransition.gapless,
        ),
      );
      await pumpEventQueue();
      expect(h.engine.preloadedUrl, contains(_b));
      expect(h.repo.playInfoCalls, hasLength(asked));
    });

    test('a move back out of the last stretch lets the prepared track go, and '
        'it is prepared again', () async {
      final h = _Harness();
      await h.start([testItem(_a), testItem(_b)]);
      await h.skipTo(190000);
      expect(h.engine.preloadedUrl, contains(_b));

      await h.playback.liveSession!.seek(const Duration(seconds: 60));
      await pumpEventQueue();
      expect(h.engine.preloadedUrl, isNull);
      await h.skipTo(190000);
      expect(h.engine.preloadedUrl, contains(_b));
    });

    test(
      'a capped stream is prepared as HLS where the engine plays it',
      () async {
        final h = _Harness();
        h.engine.playsHls = true;
        h.repo.transcodedPids.add(_b);
        await h.start([testItem(_a), testItem(_b)]);
        await h.skipTo(190000);
        expect(h.engine.preloadedUrl, contains('master.m3u8?it=$_b'));
        expect(h.repo.playInfoHls, [true, true]);
      },
    );

    test('and loaded at the end where it is only an encode', () async {
      final h = _Harness();
      h.repo.transcodedPids.add(_b);
      await h.start([testItem(_a), testItem(_b)]);
      await h.skipTo(190000);
      expect(h.engine.preloadedUrl, isNull);
      expect(h.repo.playInfoHls, [null, null]);
    });

    test('a track being prepared as Next is pressed is not run into while '
        'the next one loads', () async {
      final h = _Harness(transitions: kGaplessMusic);
      await h.start([testItem(_a), testItem(_b), testItem(_c)]);
      final preparing = h.engine.preloadGate = Completer<void>();
      await h.skipTo(190000);
      expect(h.engine.preloadedUrl, isNull);

      final minting = h.repo.playInfoGate = Completer<void>();
      h.playback.playEntryAt(2);
      await pumpEventQueue();
      preparing.complete();
      await pumpEventQueue();
      expect(h.engine.preloadedUrl, isNull);
      await h.listen(26000);

      minting.complete();
      h.repo.playInfoGate = null;
      await pumpEventQueue();
      expect(h.current, _c);
      expect(h.engine.loadedUrl, contains(_c));
      expect(h.listensOf(_b), isEmpty);
    });

    test('Next in the silence moves one track on, at once', () async {
      final h = _Harness();
      await h.start([testItem(_a), testItem(_b), testItem(_c)]);
      await h.skipTo(190000);
      await h.listen(24500);
      expect(h.engine.silenceLeft, isNotNull);

      final gate = h.repo.playInfoGate = Completer<void>();
      unawaited(h.playback.next());
      await pumpEventQueue();
      h.engine.advance(const Duration(seconds: 2));
      await pumpEventQueue();
      gate.complete();
      await pumpEventQueue();

      expect(h.current, _b);
      expect(h.now.session?.item.pid, _b);
      expect(h.engine.loadedUrl, contains(_b));
      expect(h.engine.playing, isTrue);
      expect(h.listensOf(_a).single.finished, isTrue);
    });
  });

  test('a next track the server cannot give is not asked for at every '
      'tick', () async {
    var now = DateTime(2026, 12, 23, 9);
    final h = _Harness(clock: () => now);
    await h.start([testItem(_a), testItem(_b)]);
    h.repo.playInfoError = const WaxDeckApiException(
      statusCode: 0,
      code: 'unreachable',
      message: 'no answer',
    );
    h.repo.playInfoAsks = 0;
    await h.skipTo(190000);
    for (var tick = 0; tick < 100; tick++) {
      now = now.add(const Duration(milliseconds: 100));
      h.engine.advance(const Duration(milliseconds: 100));
      await pumpEventQueue();
    }
    expect(h.repo.playInfoAsks, inInclusiveRange(2, 4));

    // And is prepared all the same once it can be.
    h.repo.playInfoError = null;
    now = now.add(const Duration(seconds: 6));
    await h.listen(1000);
    expect(h.engine.preloadedUrl, contains(_b));
  });

  group('a pause made in the silence', () {
    Future<_Harness> paused(List<ItemSummary> Function(_Harness h) of) async {
      final h = _Harness();
      h.repo.playInfoLifetime = const Duration(milliseconds: 60400);
      await h.start(of(h));
      await h.skipTo(190000);
      await h.listen(24500);
      expect(h.engine.silenceLeft, isNotNull);
      await h.playback.transportPause();
      await pumpEventQueue();
      return h;
    }

    List<ItemSummary> tracks(_Harness h) => [
      testItem(_a),
      testItem(_b),
      testItem(_c),
    ];

    for (final (what, change, next)
        in <(String, void Function(_Harness), String)>[
          ('the queue', (h) => h.queue.removeAt(1), _c),
          ('the setting', (h) => h.container.choose(kGaplessMusic), _b),
        ]) {
      test('outlasts a change to $what, and the next play goes on', () async {
        final h = await paused(tracks);
        change(h);
        await pumpEventQueue();
        await Future<void>.delayed(const Duration(milliseconds: 1100));
        await pumpEventQueue();
        expect(h.engine.playing, isFalse);
        expect(h.playback.meansToPlay, isFalse);
        expect(h.current, _a);
        expect(h.listensOf(_a).single.finished, isTrue);

        await h.playback.transportPlay();
        await pumpEventQueue();
        expect(h.current, next);
        expect(h.engine.playing, isTrue);
        expect(h.engine.loadedUrl, contains(next));
        expect(h.listensOf(_a), hasLength(1));
      });
    }

    test('keeps the track\'s head as its place, and the episode\'s '
        'end', () async {
      for (final (of, place) in [
        (tracks, 0),
        ((_Harness h) => h.episodes, _itemMs),
      ]) {
        final h = await paused(of);
        h.queue.removeAt(1);
        await pumpEventQueue();
        expect(h.placesOf(of(h).first.pid).last, place);
      }
    });

    test('an ended track taken back and moved to its end again starts '
        'nothing', () async {
      final h = _Harness();
      h.engine.endsPaused = true;
      await h.start([testItem(_a)]);
      await h.skipTo(213000);
      await h.listen(1500);
      expect(h.engine.processingState, EngineProcessingState.completed);
      h.playback.enqueue([testItem(_b)]);
      await h.playback.transportSeek(const Duration(seconds: 100));
      await pumpEventQueue();
      await h.playback.transportSeek(const Duration(milliseconds: _itemMs));
      await pumpEventQueue();
      await Future<void>.delayed(const Duration(milliseconds: 1100));
      await pumpEventQueue();
      expect(h.current, _a);
      expect(h.engine.playing, isFalse);

      await h.playback.transportPlay();
      await pumpEventQueue();
      expect(h.current, _b);
      expect(h.engine.playing, isTrue);
    });

    for (final (what, of) in <(String, List<ItemSummary> Function(_Harness))>[
      ('track', tracks),
      ('episode', (h) => h.episodes),
    ]) {
      test('outliving the stream goes on to the next $what', () async {
        final h = await paused(of);
        final [first, second, ...] = of(h);
        await Future<void>.delayed(const Duration(milliseconds: 600));
        await h.playback.transportPlay();
        await pumpEventQueue();
        expect(h.current, second.pid);
        expect(h.engine.playing, isTrue);
        expect(h.engine.loadedUrl, contains(second.pid));
        expect(h.listensOf(first.pid).single.finished, isTrue);
      });
    }
  });

  group('a player that tells of the new item before the crossing', () {
    for (final book in [false, true]) {
      test(
        'still passes into ${book ? 'a book\'s next part' : 'it'}',
        () async {
          final h = _Harness(
            transitions: kGaplessMusic,
            engine: _PositionFirst(
              mediaDuration: Duration(milliseconds: book ? _partMs : _itemMs),
            ),
          );
          await h.start([if (book) _bookItem else testItem(_a), testItem(_b)]);
          await h.skipTo(book ? 40000 : 200000);
          expect(h.engine.preloadedUrl, isNotNull);
          await h.listen(book ? 21000 : 15000);
          expect(h.current, book ? _book : _b);
          expect(h.engine.loadedUrls, hasLength(1));
          expect(h.listensOf(_book), isEmpty);
        },
      );
    }

    test('is not sent past a silence of the item before it', () async {
      final h = _Harness(
        transitions: _spokenJoined,
        show: const SubscriptionSettings(trimSilence: true),
        engine: _PositionFirst(
          mediaDuration: const Duration(milliseconds: _itemMs),
        ),
      );
      h.repo.skipMaps[_e1] = const SkipMap(
        state: 'ready',
        spans: [SkipSpan(startMs: 0, endMs: 9000)],
      );
      await h.start(h.episodes, positionMs: 100000);
      await h.skipTo(190000);
      await h.listen(24000);
      await h.listen(500);
      expect(h.current, _e2);
      expect(h.engine.position, lessThan(const Duration(seconds: 9)));
    });
  });

  test('an episode that fails as it is crossed into is passed over', () async {
    final h = _Harness(transitions: _spokenJoined);
    await h.start([...h.episodes.take(2), testItem(_a)], positionMs: 100000);
    await h.skipTo(190000);
    expect(h.engine.preloadedUrl, contains(_e2));
    final failed = h.engine.itemBoundary.first.then((_) {
      h.engine
        ..failNextLoad = true
        ..loadFault = MediaFault.source
        ..failPlayback(fault: MediaFault.source);
    });
    await h.listen(24500);
    await failed;
    await pumpEventQueue();
    expect(h.current, _a);
    expect(h.engine.playing, isTrue);
  });

  group('a start after a load', () {
    // Pumped by hand: the wait is a timer, and the engine's own clock is
    // the test's.
    Future<_Harness> ended(
      WidgetTester tester, {
      Transitions transitions = _standard,
      List<ItemSummary>? items,
      void Function(_Harness h)? before,
    }) async {
      final h = _Harness(transitions: transitions);
      h.engine.seams = {};
      before?.call(h);
      h.play(items ?? [testItem(_a), testItem(_b)]);
      await tester.pump();
      h.engine.advance(const Duration(milliseconds: _itemMs));
      await tester.pump();
      return h;
    }

    testWidgets('comes a second after the end, reading as playing until '
        'then', (tester) async {
      final h = await ended(tester);
      expect(h.current, _b);
      expect(h.engine.loadedUrl, contains(_b));
      expect(h.engine.playing, isFalse);
      expect(h.playback.meansToPlay, isTrue);

      await tester.pump(const Duration(milliseconds: 990));
      expect(h.engine.playing, isFalse);
      await tester.pump(const Duration(milliseconds: 10));
      expect(h.engine.playing, isTrue);
      expect(h.now.session, isNotNull);
    });

    testWidgets('is not held once its load took longer', (tester) async {
      final gate = Completer<void>();
      final h = await ended(tester, before: (h) => h.engine.loadGate = null);
      h.queue.clear();
      await tester.pump();

      h.play([testItem(_a), testItem(_b)]);
      await tester.pump();
      h.repo.playInfoGate = gate;
      h.engine.advance(const Duration(milliseconds: _itemMs));
      await tester.pump(const Duration(seconds: 3));
      expect(h.engine.playing, isFalse);
      gate.complete();
      await tester.pump();
      expect(h.engine.playing, isTrue);
    });

    testWidgets('lands paused when paused in the wait, and plays at once '
        'when pressed again', (tester) async {
      final h = await ended(tester);
      await h.playback.transportPause();
      await tester.pump();
      expect(h.playback.meansToPlay, isFalse);
      expect(h.engine.playing, isFalse);
      expect(h.now.session, isNotNull);

      h.playback.togglePlayback();
      await tester.pump();
      expect(h.engine.playing, isTrue);
    });

    testWidgets('takes a seek made in the wait', (tester) async {
      final h = await ended(tester);
      unawaited(h.playback.transportSeek(const Duration(seconds: 30)));
      await tester.pump(const Duration(seconds: 1));
      expect(h.engine.position, const Duration(seconds: 30));
      expect(h.engine.playing, isTrue);
    });

    testWidgets('is not held for a skip, one in the wait included', (
      tester,
    ) async {
      final h = await ended(
        tester,
        items: [testItem(_a), testItem(_b), testItem(_c)],
      );
      expect(h.engine.playing, isFalse);
      unawaited(h.playback.next());
      await tester.pump();
      expect(h.engine.loadedUrl, contains(_c));
      expect(h.engine.playing, isTrue);
    });

    testWidgets('is not held where the listener wants no pause', (
      tester,
    ) async {
      final h = await ended(tester, transitions: kGaplessMusic);
      expect(h.engine.loadedUrl, contains(_b));
      expect(h.engine.playing, isTrue);
    });

    testWidgets('nor by the other setting', (tester) async {
      final h = _Harness(transitions: _spokenJoined);
      h.engine.seams = {};
      h.play([h.episodes.first, testItem(_a), testItem(_b)]);
      await tester.pump();
      h.engine.advance(const Duration(milliseconds: _itemMs));
      await tester.pump();
      expect(h.engine.loadedUrl, contains(_a));
      expect(h.engine.playing, isTrue);

      h.engine.advance(const Duration(milliseconds: _itemMs));
      await tester.pump();
      expect(h.engine.loadedUrl, contains(_b));
      expect(h.engine.playing, isFalse);
      await tester.pump(const Duration(seconds: 1));
      expect(h.engine.playing, isTrue);
    });

    testWidgets('repeat one plays again after the pause, and at once without '
        'one', (tester) async {
      final h = _Harness();
      h.queue.setRepeat(QueueRepeat.one);
      h.play([testItem(_a)]);
      await tester.pump();
      h.engine.advance(const Duration(milliseconds: _itemMs));
      await tester.pump();
      expect(h.engine.position, Duration.zero);
      expect(h.engine.playing, isFalse);
      expect(h.playback.meansToPlay, isTrue);
      await tester.pump(const Duration(seconds: 1));
      expect(h.engine.playing, isTrue);
      expect(h.engine.loadedUrls, hasLength(1));

      h.container.choose(kGaplessMusic);
      await tester.pump();
      h.engine.advance(const Duration(milliseconds: _itemMs));
      await tester.pump();
      expect(h.engine.playing, isTrue);
    });
  });

  group('spoken word', () {
    test('an episode is passed into at its own place and speed, and its '
        'session is any other\'s', () async {
      final h = _Harness(show: const SubscriptionSettings(speed: 1.5));
      h.repo.playPositions[_e1] = 60000;
      await h.start([testItem(_a), h.episodes.first]);
      await h.skipTo(190000);
      expect(h.engine.preloadedUrl, contains(_e1));
      expect(h.engine.preloadedSeam, _pause);
      expect(h.engine.preloadedPosition, const Duration(minutes: 1));
      expect(h.engine.speed, 1, reason: 'the track plays on as it was');
      expect(h.placesOf(_e1), isEmpty);

      await h.listen(25000);
      expect(h.current, _e1);
      expect(h.engine.loadedUrls, hasLength(1));
      expect(h.engine.speed, 1.5);
      expect(h.now.session?.isLoaded, isTrue);
      expect(h.listensOf(_a).single.finished, isTrue);

      await h.listen(6000);
      final standing = h.engine.position.inMilliseconds;
      h.playback.play([testItem(_c)], source: _source);
      await pumpEventQueue();
      // Under half a minute of it heard: it goes back to where it was.
      expect(standing, greaterThan(68000));
      expect(h.placesOf(_e1).last, 60000);
      final heard = h.listensOf(_e1).single;
      expect(heard.finished, isFalse);
      expect(heard.msPlayed, greaterThanOrEqualTo(8000));
      expect(heard.skippedMs, greaterThan(0));
    });

    test('a track after an episode is passed into at 1x', () async {
      final h = _Harness(
        transitions: _spokenJoined,
        show: const SubscriptionSettings(speed: 2),
      );
      await h.start([h.episodes.first, testItem(_a)]);
      expect(h.engine.speed, 2);
      await h.skipTo(200000);
      expect(h.engine.preloadedSeam, const Seam.gapless());
      await h.listen(1000);
      h.engine.advance(const Duration(seconds: 10));
      await pumpEventQueue();
      expect(h.current, _a);
      expect(h.engine.speed, 1);
      expect(h.engine.loadedUrls, hasLength(1));
      expect(h.placesOf(_e1).last, _itemMs);
    });

    test(
      'an episode starts past its show\'s intro, from its download',
      () async {
        final h = _Harness(
          show: const SubscriptionSettings(skipIntroSeconds: 20),
          downloads: FakeDownloads(
            local: {_e1: testLocal('/downloads/E.mp3', durationMs: _itemMs)},
          ),
        );
        await h.start([testItem(_a), h.episodes.first]);
        await h.skipTo(190000);
        expect(h.engine.preloadedUrl, Uri.file('/downloads/E.mp3').toString());
        expect(h.engine.preloadedPosition, const Duration(seconds: 20));
        expect(h.repo.playInfoCalls.where((c) => c.pid == _e1), isEmpty);
      },
    );

    test(
      'a download that goes before the crossing leaves the stream',
      () async {
        final downloads = FakeDownloads(
          local: {_e1: testLocal('/downloads/E.mp3', durationMs: _itemMs)},
        );
        final h = _Harness(downloads: downloads);
        await h.start([testItem(_a), h.episodes.first]);
        await h.skipTo(190000);
        expect(h.engine.preloadedUrl, startsWith('file:'));

        downloads
          ..byPid.remove(_e1)
          ..emit(
            const DownloadProgress(
              pid: _e1,
              fraction: 0,
              complete: false,
              stopped: true,
            ),
          );
        await pumpEventQueue();
        expect(h.engine.preloadedUrl, contains('pid=$_e1'));
      },
    );

    test('a silence at its head is trimmed once it plays', () async {
      final h = _Harness(show: const SubscriptionSettings(trimSilence: true));
      h.repo.skipMaps[_e1] = const SkipMap(
        state: 'ready',
        spans: [SkipSpan(startMs: 3000, endMs: 9000)],
      );
      await h.start([testItem(_a), h.episodes.first]);
      await h.skipTo(190000);
      await h.listen(25500);
      expect(h.current, _e1);
      await h.listen(3000);
      expect(
        h.engine.position,
        greaterThanOrEqualTo(const Duration(seconds: 9)),
      );
      expect(h.now.session?.trimEnabled.value, isTrue);
    });

    test('an episode left at its outro is followed by a load', () async {
      final h = _Harness(
        transitions: _spokenJoined,
        show: const SubscriptionSettings(skipOutroSeconds: 10),
      );
      await h.start([h.episodes.first, testItem(_a)]);
      await h.skipTo(190000);
      expect(h.engine.preloadedUrl, isNull);
      await h.listen(15000);
      expect(h.current, _a);
      expect(h.engine.loadedUrl, contains(_a));
      expect(h.placesOf(_e1).last, _itemMs);
    });

    test(
      'a place past the length its feed gives is left to the audio',
      () async {
        final h = _Harness(fetched: false);
        h.repo.playPositions[_e1] = 220000;
        await h.start([testItem(_a), h.episodes.first]);
        h.engine.mediaDuration = const Duration(seconds: 300);
        await h.skipTo(190000);
        expect(h.engine.preloadedUrl, isNull);
        final asked = h.repo.playInfoCalls.length;
        await h.listen(5000);
        expect(h.repo.playInfoCalls, hasLength(asked), reason: 'asked once');
      },
    );

    test(
      'a boosted episode is prepared as HLS, and not as an encode',
      () async {
        for (final hls in [true, false]) {
          final h = _Harness(
            show: const SubscriptionSettings(voiceBoost: true),
          );
          h.engine.playsHls = hls;
          h.repo.voiceBoostPids.add(_e1);
          await h.start([testItem(_a), h.episodes.first]);
          await h.skipTo(190000);
          expect(
            h.engine.preloadedUrl,
            hls ? contains('master.m3u8?it=$_e1') : isNull,
          );
        }
      },
    );

    test('an episode whose feed gives no length ends at its end', () async {
      final h = _Harness(episodeMs: 0);
      await h.start(h.episodes);
      await h.skipTo(190000);
      await h.listen(25500);
      expect(h.current, _e2);
      expect(h.listensOf(_e1).single.finished, isTrue);
      expect(h.placesOf(_e1).last, _itemMs);
    });

    test('a rate chosen for the show near the end is the next episode\'s '
        'too', () async {
      final h = _Harness(show: const SubscriptionSettings(speed: 1.2));
      await h.start(h.episodes);
      await h.skipTo(190000);
      expect(h.engine.preloadedSpeed, 1.2);
      await h.playback.liveSession!.setSpeed(2);
      await pumpEventQueue();
      expect(h.engine.preloadedUrl, contains(_e2));
      expect(h.engine.preloadedSpeed, 2);
    });

    test('the queue moving lets a prepared episode go, still reading or '
        'ready', () async {
      final h = _Harness();
      await h.start([testItem(_a), h.episodes.first, testItem(_b)]);
      final gate = h.repo.playStateReadGate = Completer<void>();
      await h.skipTo(190000);
      h.queue.removeAt(1);
      await pumpEventQueue();
      expect(h.engine.preloadedUrl, contains(_b), reason: 'not waited for');
      h.repo.playStateReadGate = null;
      gate.complete();
      await pumpEventQueue();
      expect(h.engine.preloadedUrl, contains(_b));

      h.playback.enqueueAt([h.episodes.last], 1);
      await pumpEventQueue();
      expect(h.engine.preloadedUrl, contains(_e2));
      h.queue.removeAt(1);
      await pumpEventQueue();
      expect(h.engine.preloadedUrl, contains(_b));
      await h.listen(26000);
      expect(h.current, _b);
      expect(h.placesOf(_e1), isEmpty);
      expect(h.placesOf(_e2), isEmpty);
    });

    test('an episode moved to its end while paused, and back, is heard as '
        'far as it is', () async {
      final h = _Harness();
      h.engine.endsPaused = true;
      await h.start(h.episodes);
      await h.playback.transportPause();
      await pumpEventQueue();
      await h.playback.transportSeek(const Duration(milliseconds: _itemMs));
      await pumpEventQueue();
      await h.playback.transportSeek(const Duration(seconds: 70));
      await pumpEventQueue();
      await h.playback.transportPlay();
      await pumpEventQueue();
      await h.listen(40000);
      await h.playback.next();
      await pumpEventQueue();
      expect(h.listensOf(_e1).last.finished, isFalse);
      expect(h.listensOf(_e1).last.msPlayed, 40000);
      expect(h.placesOf(_e1).last, 110000);
    });

    test('what was prepared before a long pause is prepared again', () async {
      var now = DateTime(2026, 12, 23, 9);
      final h = _Harness(clock: () => now);
      h.repo.playPositions[_e2] = 60000;
      await h.start(h.episodes);
      await h.skipTo(190000);
      expect(h.engine.preloadedPosition, const Duration(minutes: 1));
      await h.playback.transportPause();
      await pumpEventQueue();

      // Listened to on another device since.
      now = now.add(const Duration(hours: 9));
      h.repo.playPositions[_e2] = 150000;
      await h.playback.transportPlay();
      await pumpEventQueue();
      await h.listen(1000);
      expect(h.engine.preloadedUrl, contains(_e2));
      expect(h.engine.preloadedPosition, const Duration(seconds: 150));
      final minted = h.repo.playInfoCalls.length;
      await h.listen(5000);
      expect(h.repo.playInfoCalls, hasLength(minted), reason: 'once');
    });

    test('a timer for the last chapter rests at an outro', () async {
      final h = _Harness(
        show: const SubscriptionSettings(skipOutroSeconds: 20),
      );
      await h.start(h.episodes);
      await h.skipTo(180000);
      h.container
          .read(sleepTimerProvider.notifier)
          .startEndOfChapter(_itemMs, pid: _e1);
      await pumpEventQueue();
      await h.listen(20000);
      await Future<void>.delayed(const Duration(milliseconds: 1100));
      await pumpEventQueue();
      expect(h.current, _e1);
      expect(h.engine.playing, isFalse);
      expect(h.container.read(sleepTimerProvider).endOfChapterEndMs, isNull);
      expect(h.placesOf(_e1).last, _itemMs);
      expect(h.listensOf(_e1).single.finished, isTrue);

      await h.playback.transportPlay();
      await pumpEventQueue();
      expect(h.current, _e2);
      expect(h.engine.playing, isTrue);
    });

    test('a stop at the end of an episode rests there, with nothing behind '
        'it', () async {
      final h = _Harness();
      await h.start([h.episodes.first, h.episodes.last]);
      await h.skipTo(190000);
      expect(h.engine.preloadedUrl, contains(_e2));

      h.container
          .read(sleepTimerProvider.notifier)
          .startEndOfChapter(_itemMs, pid: _e1);
      await pumpEventQueue();
      expect(h.engine.preloadedUrl, isNull);

      await h.listen(26000);
      expect(h.current, _e1);
      expect(h.engine.playing, isFalse);
      expect(h.engine.loadedUrls, hasLength(1));
    });
  });

  group('the parts of a book', () {
    Future<_Harness> book({
      FakeDownloads? downloads,
      List<ItemSummary> then = const [],
      int? positionMs,
      bool metered = false,
    }) async {
      final h = _Harness(downloads: downloads, metered: metered);
      h.engine.mediaDuration = const Duration(milliseconds: _partMs);
      await h.start([_bookItem, ...then], positionMs: positionMs);
      return h;
    }

    for (final downloaded in [false, true]) {
      test('run on into each other with no load, '
          '${downloaded ? 'downloaded' : 'streamed'}', () async {
        final h = await book(
          downloads: FakeDownloads(
            local: {if (downloaded) _book: testLocalParts(3)},
          ),
          then: [testItem(_a)],
        );
        final session = h.playback.liveSession!;
        for (var part = 1; part < 3; part++) {
          await h.listen(40000);
          expect(
            h.engine.preloadedUrl,
            contains(downloaded ? 'part$part.flac' : 'part=$part'),
          );
          expect(h.engine.preloadedSeam, const Seam.gapless());
          await h.listen(20000);
          expect(h.engine.position, Duration.zero);
          expect(
            session.displayPosition,
            Duration(milliseconds: part * _partMs),
          );
          expect(h.placesOf(_book), contains(part * _partMs));
          expect(h.now.session, same(session));
          expect(h.current, _book);
        }
        expect(h.engine.loadedUrls, hasLength(1));
        expect(h.listensOf(_book), isEmpty, reason: 'one listen, still open');

        await h.listen(40000);
        expect(h.engine.preloadedUrl, contains(_a));
        expect(h.engine.preloadedSeam, _pause);
        await h.listen(21500);
        expect(h.current, _a);
        expect(h.placesOf(_book).last, 3 * _partMs);
        final heard = h.listensOf(_book).single;
        expect(heard.finished, isTrue);
        expect(heard.msPlayed, greaterThan(178000));
      });
    }

    for (final downloaded in [false, true]) {
      test('${downloaded ? 'are' : 'are not'} prepared on a metered link with '
          'preparing kept to wifi, ${downloaded ? 'downloaded' : 'streamed'}, '
          'and follow either way', () async {
        final h = await book(
          downloads: FakeDownloads(
            local: {if (downloaded) _book: testLocalParts(3)},
          ),
          metered: true,
        );
        h.container.read(preloadOnWifiOnlyProvider.notifier).set(true);
        await h.listen(40000);
        expect(h.engine.preloadedUrl, downloaded ? contains('part1') : isNull);
        await h.listen(21000);
        expect(h.engine.loadedUrl, contains(downloaded ? 'part1' : 'part=1'));
        expect(h.engine.loadedUrls, hasLength(downloaded ? 1 : 2));
        expect(h.engine.playing, isTrue);
      });
    }

    test('are passed into from a track at the part and the place the book '
        'was left at', () async {
      final h = _Harness();
      h.repo.playPositions[_book] = 75000;
      await h.start([testItem(_a), _bookItem]);
      h.engine.mediaDuration = const Duration(milliseconds: _partMs);
      await h.skipTo(190000);
      expect(h.engine.preloadedUrl, contains('part=1'));
      expect(h.engine.preloadedPosition, const Duration(seconds: 15));
      await h.listen(25500);
      expect(h.current, _book);
      final session = h.playback.liveSession!;
      expect(session.displayPosition.inMilliseconds, closeTo(75500, 600));
      expect(session.book, isNotNull);

      await h.skipTo(40000);
      await h.listen(21000);
      expect(session.displayPosition, greaterThan(const Duration(minutes: 2)));
      expect(h.engine.loadedUrls, hasLength(1));
    });

    test('go on where the listener left the second', () async {
      final h = await book(positionMs: 100000);
      expect(h.engine.position, const Duration(seconds: 40));
      await h.listen(21000);
      expect(h.engine.loadedUrls, hasLength(1));
      expect(
        h.playback.liveSession!.displayPosition,
        const Duration(seconds: 121),
      );
    });

    test(
      'a last part shorter than the lead is not mistaken for the end',
      () async {
        final h = _Harness();
        h.repo.books[_book] = BookDetail(
          pid: _book,
          title: 'A Short Last Part',
          durationMs: 70000,
          parts: const [
            BookPart(index: 0, startMs: 0, durationMs: 60000),
            BookPart(index: 1, startMs: 60000, durationMs: 10000),
          ],
          chapters: const [],
        );
        h.engine.mediaDuration = const Duration(milliseconds: _partMs);
        await h.start([
          testItem(_book, mediaType: MediaType.audiobook, durationMs: 70000),
          testItem(_a),
        ]);
        await h.skipTo(50000);
        expect(h.engine.preloadedUrl, contains('part=1'));
        h.engine.mediaDuration = const Duration(seconds: 10);
        await h.listen(11000);
        expect(h.current, _book);
        expect(h.engine.preloadedUrl, contains(_a));
      },
    );

    test('a chapter\'s stop at the end of a part rests on the next one\'s '
        'head', () async {
      final h = await book();
      await h.skipTo(40000);
      expect(h.engine.preloadedUrl, contains('part=1'));
      h.container
          .read(sleepTimerProvider.notifier)
          .startEndOfChapter(_partMs, pid: _book);
      await pumpEventQueue();
      expect(h.engine.preloadedUrl, isNull);
      await h.listen(21000);
      expect(h.engine.playing, isFalse);
      expect(h.engine.loadedUrl, contains('part=1'));
      expect(
        h.playback.liveSession!.displayPosition,
        const Duration(milliseconds: _partMs),
      );
    });

    test('a stop the last tick fell short of still rests, on the next '
        'part\'s head', () async {
      final h = _Harness();
      h.engine.mediaDuration = const Duration(milliseconds: _partMs);
      await h.start([_bookItem]);
      h.container
          .read(sleepTimerProvider.notifier)
          .startEndOfChapter(_partMs - 600, pid: _book);
      await h.skipTo(40000);
      await h.skipTo(_partMs - 1000);
      h.engine.advance(const Duration(seconds: 1));
      await pumpEventQueue();
      await h.listen(2000);
      expect(h.engine.playing, isFalse);
      expect(
        h.playback.liveSession!.displayPosition,
        const Duration(milliseconds: _partMs),
      );
      expect(h.container.read(sleepTimerProvider).endOfChapterEndMs, isNull);
    });

    test('a stop at the end of a part rests there though the player kept the '
        'next', () async {
      final engine = _HoldsOn(
        mediaDuration: const Duration(milliseconds: _partMs),
      );
      final h = _Harness(engine: engine);
      await h.start([_bookItem]);
      await h.skipTo(40000);
      engine.keeps = true;
      h.container
          .read(sleepTimerProvider.notifier)
          .startEndOfChapter(_partMs, pid: _book);
      await pumpEventQueue();
      await h.listen(22000);
      engine.keeps = false;
      expect(h.engine.playing, isFalse);
      expect(
        h.playback.liveSession!.displayPosition,
        const Duration(milliseconds: _partMs),
      );
    });

    test('a paused one that reaches its end rolls over paused', () async {
      final h = _Harness();
      h.engine
        ..mediaDuration = const Duration(milliseconds: _partMs)
        ..endsPaused = true;
      await h.start([_bookItem]);
      await h.skipTo(20000);
      await h.playback.transportPause();
      await h.engine.seek(const Duration(milliseconds: _partMs));
      await pumpEventQueue();
      expect(h.engine.loadedUrls, hasLength(2));
      expect(
        h.playback.liveSession!.displayPosition,
        const Duration(milliseconds: _partMs),
      );
      expect(h.engine.playing, isFalse);
      await h.playback.transportPlay();
      expect(h.engine.playing, isTrue);
    });

    test('a stop later in the book lets them run on', () async {
      final h = await book();
      h.container
          .read(sleepTimerProvider.notifier)
          .startEndOfChapter(90000, pid: _book);
      await h.skipTo(40000);
      expect(h.engine.preloadedUrl, contains('part=1'));
      await h.listen(52000);
      expect(h.engine.loadedUrls, hasLength(1));
      expect(h.engine.playing, isFalse);
      expect(
        h.playback.liveSession!.displayPosition,
        const Duration(seconds: 90),
      );
    });

    test('a seek into another part drops the one prepared', () async {
      final h = await book();
      await h.skipTo(40000);
      expect(h.engine.preloadedUrl, contains('part=1'));
      await h.playback.liveSession!.seek(const Duration(seconds: 130));
      await pumpEventQueue();
      expect(h.engine.loadedUrl, contains('part=2'));
      expect(h.engine.preloadedUrl, isNull);
      expect(
        h.playback.liveSession!.displayPosition,
        const Duration(seconds: 130),
      );
    });

    test('a boost turned on takes the next part with it', () async {
      final h = await book();
      h.engine.playsHls = true;
      await h.skipTo(40000);
      expect(h.engine.preloadedUrl, contains('part=1'));
      h.repo.voiceBoostPids.add(_book);
      await h.playback.liveSession!.setVoiceBoost(true);
      await pumpEventQueue();
      expect(h.engine.loadedUrl, contains('master.m3u8?it=$_book-0'));
      await h.listen(500);
      expect(h.engine.preloadedUrl, contains('master.m3u8?it=$_book-1'));
    });

    test('one the server will not give still rolls by loading', () async {
      final h = await book();
      h.repo.playInfoFailures.add(
        const WaxDeckApiException(code: 'transport', message: 'offline'),
      );
      await h.skipTo(40000);
      expect(h.engine.preloadedUrl, isNull);
      await h.listen(21000);
      expect(h.engine.loadedUrls, hasLength(2));
      expect(h.engine.loadedUrl, contains('part=1'));
      expect(h.engine.playing, isTrue);
    });

    test('its silences are trimmed by its own map', () async {
      final h = _Harness();
      h.engine.mediaDuration = const Duration(milliseconds: _partMs);
      h.repo
        ..skipMaps['$_book#0'] = const SkipMap(
          state: 'ready',
          spans: [SkipSpan(startMs: 1000, endMs: 5000)],
        )
        ..skipMaps['$_book#1'] = const SkipMap(
          state: 'ready',
          spans: [SkipSpan(startMs: 2000, endMs: 12000)],
        );
      await h.start([_bookItem]);
      final PlaybackSession session = h.playback.liveSession!
        ..setTrimEnabled(true);
      await pumpEventQueue();
      await h.listen(1000);
      expect(h.engine.position, const Duration(seconds: 5));
      await h.skipTo(40000);
      await h.listen(22000);
      expect(
        session.displayPosition,
        greaterThanOrEqualTo(const Duration(seconds: 72)),
      );
      expect(h.engine.loadedUrls, hasLength(1));
    });
  });
}
