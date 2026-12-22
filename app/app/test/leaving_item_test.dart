import 'dart:async';

import 'package:flutter/widgets.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/library/item_play.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/player/play_progress.dart';
import 'package:waxdeck/src/player/session_registry.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/radio/radio_controller.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

import 'app_host.dart';
import 'debug_prints.dart';
import 'fakes.dart';

const _a = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';
const _b = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKB';
const _c = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKC';
const _set = 'tr-01JZX5N8QW3F4V9T2B7KDLONGST';
const _episode = 'ep-01JZX5N8QW3F4V9T2B7KDEP0001';
const _book = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK01';
const _show = 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01';

const _trackMs = 214000;
const _longMs = 40 * 60000;

const _album = QueueSource(
  kind: QueueSourceKind.album,
  label: 'Kind of Blue',
  pid: 'al-1',
);

const _offline = WaxDeckApiException(code: 'transport', message: 'offline');

final _tracks = [testItem(_a), testItem(_b), testItem(_c)];
final _longSet = testItem(_set, title: 'Live Set', durationMs: _longMs);
final _anEpisode = testEpisode(_episode, showPid: _show, durationMs: _longMs);
final _aBook = testItem(
  _book,
  mediaType: MediaType.audiobook,
  durationMs: _longMs,
);

class _Harness {
  _Harness() {
    repo = FakeRepository(items: [..._tracks, _longSet, _aBook, _anEpisode])
      ..addSubscription(testShow(_show))
      ..episodesByShow[_show] = [_anEpisode]
      ..playInfoDurations[_set] = _longMs
      ..playInfoDurations[_book] = _longMs;
    container = appContainer(repo: repo, engine: engine);
  }

  late final FakeRepository repo;
  final engine = FakeEngine(
    mediaDuration: const Duration(milliseconds: _trackMs),
  );
  late final ProviderContainer container;

  NowPlayingController get playback =>
      container.read(nowPlayingProvider.notifier);
  QueueController get queue => container.read(queueControllerProvider.notifier);

  /// The places written for [pid], oldest first.
  List<int> placesOf(String pid) => [
    for (final call in repo.putPlayStateCalls)
      if (call.pid == pid) call.positionMs,
  ];

  Future<void> start(
    List<ItemSummary> items, {
    int startIndex = 0,
    int lengthMs = _longMs,
    int? positionMs,
  }) async {
    engine.mediaDuration = Duration(milliseconds: lengthMs);
    playback.play(
      items,
      source: _album,
      startIndex: startIndex,
      positionMs: positionMs,
    );
    await pumpEventQueue();
    expect(engine.playing, isTrue);
  }

  /// Plays [seconds] in steps that count as listening.
  Future<void> listen(int seconds) async {
    for (var i = 0; i < seconds; i++) {
      engine.advance(const Duration(seconds: 1));
      await pumpEventQueue();
    }
  }

  Future<void> skipTo(int ms) async {
    engine.advance(Duration(milliseconds: ms - engine.position.inMilliseconds));
    await pumpEventQueue();
  }

  /// A tap on another album.
  Future<void> tapElsewhere() async {
    playback.play([testItem(_c)], source: _album);
    await pumpEventQueue();
  }

  /// The stream breaks and cannot be had again, which leaves the retry.
  Future<void> failStream() async {
    repo.playInfoError = _offline;
    engine.failPlayback();
    await pumpEventQueue();
    expect(container.read(nowPlayingProvider).error, isNotNull);
  }

  Future<void> retry() async {
    repo.playInfoError = null;
    playback.resume();
    await pumpEventQueue();
    expect(engine.playing, isTrue);
  }

  Future<void> tuneIn() async {
    await container
        .read(radioPlaybackProvider.notifier)
        .play(
          RadioStation(
            pid: 'st-1',
            name: 'Prancing Pony FM',
            streamUrl: 'https://pony.example/stream',
            createdAt: DateTime.utc(2026, 7, 25),
          ),
        );
    await pumpEventQueue();
  }

  /// Marks [pid] played, as its menus do.
  Future<void> mark(String pid) async {
    await container.read(currentSessionRegistryProvider).marking(pid, () async {
      await repo.putPlayState(pid, _longMs);
      repo.finishedPids.add(pid);
    });
  }

  void expectStoredPlace(String pid, int positionMs) {
    expect(repo.playPositions[pid], positionMs);
    expect(placesOf(pid).last, positionMs);
  }
}

void main() {
  group('a track left for another entry goes back to its head', () {
    test('by Next one second from its end', () async {
      final h = _Harness();
      h.engine.canPreloadWindow = false;
      await h.start(_tracks, lengthMs: _trackMs);
      await h.skipTo(_trackMs - 1000);
      await h.playback.next();
      await pumpEventQueue();

      expect(h.engine.loadedUrl, contains(_b));
      expect(h.placesOf(_a), [0]);
    });

    test('by Next with its place just written', () async {
      final h = _Harness();
      await h.start(_tracks);
      await h.skipTo(60000);
      await h.engine.pause();
      await pumpEventQueue();
      await h.playback.next();
      await pumpEventQueue();
      expect(h.placesOf(_a), [60000, 0]);
    });

    test('behind a slow write of where it stood', () async {
      final h = _Harness();
      await h.start(_tracks);
      await h.skipTo(60000);
      final slow = Completer<void>();
      h.repo.putPlayStateHolds.add(slow);
      await h.engine.pause();
      await pumpEventQueue();
      await h.playback.next();
      await pumpEventQueue();
      slow.complete();
      await pumpEventQueue();
      expect(h.placesOf(_a), [60000, 0]);
    });

    test('by Previous', () async {
      final h = _Harness();
      await h.start(_tracks, startIndex: 1);
      await h.skipTo(60000);
      await h.playback.previous();
      await pumpEventQueue();
      expect(h.engine.loadedUrl, contains(_a));
      h.expectStoredPlace(_b, 0);
    });

    test('by a jump in the queue', () async {
      final h = _Harness();
      await h.start(_tracks);
      await h.skipTo(60000);
      h.queue.jumpTo(2);
      await pumpEventQueue();
      h.expectStoredPlace(_a, 0);
    });

    test('by a tap on another album', () async {
      final h = _Harness();
      await h.start([testItem(_a)]);
      await h.skipTo(60000);
      await h.tapElsewhere();
      h.expectStoredPlace(_a, 0);
    });

    test('by another queue put back under the same entry id', () async {
      final h = _Harness();
      await h.start([testItem(_a)]);
      await h.skipTo(60000);
      // Entry ids are minted from zero, so a queue of another run has them.
      final other = appContainer();
      other.read(queueControllerProvider.notifier).playNow([
        _b,
      ], source: _album);
      h.playback.restore(other.read(queueControllerProvider));
      await pumpEventQueue();
      expect(h.engine.loadedUrl, contains(_b));
      h.expectStoredPlace(_a, 0);
    });

    test('and back again by the undo of that queue', () async {
      final h = _Harness();
      await h.start([testItem(_a)]);
      await h.skipTo(60000);
      // A book opened from Earlier by mistake, under the same entry id.
      h.engine.mediaDuration = const Duration(milliseconds: _longMs);
      final other = appContainer();
      other.read(queueControllerProvider.notifier).playNow([
        _book,
      ], source: _album);
      h.playback.restore(
        other.read(queueControllerProvider),
        positionMs: 1800000,
        offerUndo: true,
      );
      await pumpEventQueue();
      expect(h.playback.liveSession!.item.pid, _book);

      h.engine.mediaDuration = const Duration(milliseconds: _trackMs);
      h.playback.undoReplace();
      await pumpEventQueue();
      expect(h.container.read(queueControllerProvider).currentPid, _a);
      expect(h.playback.liveSession!.item.pid, _a);
      expect(h.engine.loadedUrl, contains(_a));
      expect(h.engine.position, const Duration(seconds: 60));
      expect(h.engine.playing, isTrue);
      expect(h.placesOf(_book), isNot(contains(60000)));
    });

    test('and back again by an undo before that queue loaded', () async {
      final h = _Harness();
      await h.start([testItem(_a)]);
      await h.skipTo(60000);
      final other = appContainer();
      other.read(queueControllerProvider.notifier).playNow([
        _b,
      ], source: _album);
      h.playback
        ..restore(other.read(queueControllerProvider), offerUndo: true)
        ..undoReplace();
      await pumpEventQueue();
      expect(h.playback.liveSession!.item.pid, _a);
      expect(h.engine.loadedUrl, contains(_a));
      expect(h.engine.position, const Duration(seconds: 60));
      expect(h.engine.playing, isTrue);
      expect(h.placesOf(_b), isEmpty);
    });

    test('and back again by the undo of one that will not play', () async {
      final h = _Harness();
      await h.start([testItem(_a), testItem(_c)]);
      await h.skipTo(60000);
      final other = appContainer();
      other.read(queueControllerProvider.notifier).playNow([
        _b,
      ], source: _album);
      h.engine.failNextLoad = true;
      h.playback.restore(
        other.read(queueControllerProvider),
        offerUndo: true,
        autoplay: true,
      );
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).error, isNotNull);

      h.playback.undoReplace();
      await pumpEventQueue();
      // Not the entry after it: the file that failed was the other queue's.
      expect(h.container.read(queueControllerProvider).currentPid, _a);
      expect(h.playback.liveSession!.item.pid, _a);
      expect(h.engine.position, const Duration(seconds: 60));
      expect(h.engine.playing, isTrue);
    });

    test('by one put back over a file that will not play', () async {
      final h = _Harness();
      h.engine.failNextLoad = true;
      h.playback.play([testItem(_b)], source: _album);
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).error, isNotNull);

      final other = appContainer();
      other.read(queueControllerProvider.notifier).playNow([
        _a,
        _c,
      ], source: _album);
      h.playback.restore(
        other.read(queueControllerProvider),
        positionMs: 60000,
      );
      await pumpEventQueue();
      expect(h.playback.liveSession!.item.pid, _a);
      expect(h.engine.position, const Duration(seconds: 60));
    });

    test('put back at launch and never played', () async {
      final h = _Harness();
      h.repo.playPositions[_a] = 60000;
      h.queue.playNow([_a], source: _album);
      h.playback;
      await pumpEventQueue();
      expect(h.engine.position, const Duration(seconds: 60));
      await h.tapElsewhere();
      expect(h.repo.playPositions[_a], 0);
    });
  });

  group('what is no leave keeps the place', () {
    test('a pause', () async {
      final h = _Harness();
      await h.start(_tracks);
      await h.skipTo(60000);
      await h.playback.transportPause();
      await pumpEventQueue();
      h.expectStoredPlace(_a, 60000);
    });

    test('a cleared queue', () async {
      final h = _Harness();
      await h.start(_tracks);
      await h.skipTo(60000);
      h.queue.clear();
      await pumpEventQueue();
      h.expectStoredPlace(_a, 60000);
    });

    test('a sign-out', () async {
      final h = _Harness();
      await h.start(_tracks);
      await h.skipTo(60000);
      h.container.dispose();
      await pumpEventQueue();
      h.expectStoredPlace(_a, 60000);
    });

    test('the app closing', () async {
      final h = _Harness();
      await h.start(_tracks);
      await h.skipTo(60000);
      await h.playback.goingAway();
      h.expectStoredPlace(_a, 60000);
    });

    test('a station taking the engine', () async {
      final h = _Harness();
      await h.start(_tracks);
      await h.skipTo(60000);
      await h.tuneIn();
      h.expectStoredPlace(_a, 60000);
    });

    test('the same queue put back over itself', () async {
      final h = _Harness();
      await h.start([testItem(_a)]);
      await h.skipTo(60000);
      h.playback.restore(h.container.read(queueControllerProvider));
      await pumpEventQueue();
      expect(h.engine.position, Duration.zero, reason: 'nothing stored yet');
      expect(h.placesOf(_a), isNot(contains(0)));
      expect(h.repo.playPositions[_a], 60000);
    });
  });

  for (final (name, item, startMs) in [
    ('an episode', _anEpisode, null as int?),
    ('a 40-minute track', _longSet, null),
    ('an episode started at a bookmark', _anEpisode, 1200000),
  ]) {
    final from = startMs ?? 0;
    group('$name left for another entry', () {
      test('after 5 seconds with no earlier place goes to its head', () async {
        final h = _Harness();
        await h.start([item], positionMs: startMs);
        await h.listen(5);
        await h.tapElsewhere();
        h.expectStoredPlace(item.pid, 0);
      });

      test(
        'after 35 seconds with no earlier place keeps where it stands',
        () async {
          final h = _Harness();
          await h.start([item], positionMs: startMs);
          await h.listen(35);
          await h.tapElsewhere();
          h.expectStoredPlace(item.pid, from + 35000);
        },
      );

      test('after 5 seconds gets its earlier place back', () async {
        final h = _Harness();
        h.repo.playPositions[item.pid] = 600000;
        await h.start([item], positionMs: startMs);
        await h.listen(5);
        // Where it stands is written meanwhile, as a pause does.
        await h.engine.pause();
        await pumpEventQueue();
        await h.tapElsewhere();
        h.expectStoredPlace(item.pid, 600000);
      });

      test('after 35 seconds moves on from its earlier place', () async {
        final h = _Harness();
        h.repo.playPositions[item.pid] = 600000;
        await h.start([item], positionMs: startMs);
        final began = h.engine.position.inMilliseconds;
        await h.listen(35);
        await h.tapElsewhere();
        h.expectStoredPlace(item.pid, began + 35000);
      });

      test('counts what was heard across a reported listen', () async {
        final h = _Harness();
        h.repo.playPositions[item.pid] = 600000;
        await h.start([item], positionMs: startMs);
        final began = h.engine.position.inMilliseconds;
        await h.listen(20);
        await h.engine.pause();
        await pumpEventQueue();
        await h.engine.play();
        await h.listen(15);
        await h.tapElsewhere();
        h.expectStoredPlace(item.pid, began + 35000);
      });
    });
  }

  group('an episode', () {
    test('that was finished, left after 5 seconds, goes to its head', () async {
      final h = _Harness();
      h.repo
        ..playPositions[_episode] = _longMs
        ..finishedPids.add(_episode);
      await h.start([_anEpisode]);
      expect(h.engine.position, Duration.zero);
      await h.listen(5);
      await h.tapElsewhere();
      h.expectStoredPlace(_episode, 0);
    });

    test('started over has no earlier place to go back to', () async {
      final h = _Harness();
      h.repo.playPositions[_episode] = 600000;
      await h.start([_anEpisode]);
      await h.listen(35);
      await h.playback.previous();
      await pumpEventQueue();
      await h.listen(5);
      await h.tapElsewhere();
      h.expectStoredPlace(_episode, 0);
    });

    test('that ended keeps its end as the queue moves on', () async {
      final h = _Harness();
      h.repo.playPositions[_episode] = _longMs - 20000;
      await h.start([_anEpisode, _anEpisode.copyWith(pid: 'ep-2')]);
      await h.listen(21);
      expect(h.container.read(queueControllerProvider).currentPid, 'ep-2');
      h.expectStoredPlace(_episode, _longMs);
      expect(h.placesOf(_episode).where((ms) => ms < _longMs), isEmpty);
    });

    test(
      'left before its stored place was read keeps where it stands',
      () async {
        final h = _Harness();
        final gate = Completer<void>();
        h.repo
          ..playPositions[_set] = 600000
          ..playStateReadGate = gate;
        await h.start([_longSet]);
        await h.listen(5);
        await h.tapElsewhere();
        gate.complete();
        await pumpEventQueue();
        h.expectStoredPlace(_set, 5000);
      },
    );
  });

  test(
    'an episode past its outro cutoff keeps its end as it is left',
    () async {
      final h = _Harness();
      h.repo
        ..addSubscription(
          testShow(_show),
          settings: const SubscriptionSettings(skipOutroSeconds: 60),
        )
        ..playPositions[_episode] = _longMs - 70000;
      await h.start([_anEpisode]);
      await h.listen(11);
      expect(h.engine.playing, isFalse, reason: 'at the cutoff');
      h.expectStoredPlace(_episode, _longMs);
      await h.tapElsewhere();
      expect(h.placesOf(_episode).last, _longMs);
    },
  );

  test(
    'a long track crossed into and left at once gets its place back',
    () async {
      final h = _Harness();
      h.repo.playPositions[_set] = 600000;
      await h.start([testItem(_a), _longSet], lengthMs: _trackMs);
      await h.skipTo(_trackMs - 20000);
      expect(h.engine.preloadedUrl, contains(_set));
      await h.listen(25);
      expect(h.engine.loadedUrl, contains(_set));
      await h.tapElsewhere();
      h.expectStoredPlace(_set, 600000);
    },
  );

  test('a book left after 5 seconds keeps where it stands', () async {
    final h = _Harness();
    h.repo.playPositions[_book] = 600000;
    await h.start([_aBook]);
    await h.listen(5);
    await h.tapElsewhere();
    h.expectStoredPlace(_book, 605000);
  });

  test('the same long track tapped again keeps the place it had', () async {
    final h = _Harness();
    h.repo.playPositions[_set] = 600000;
    await h.start([_longSet]);
    await h.listen(6);
    await h.engine.pause();
    await pumpEventQueue();
    await h.start([_longSet]);
    expect(h.engine.position, Duration.zero);
    await h.listen(5);
    await h.tapElsewhere();
    h.expectStoredPlace(_set, 600000);
  });

  group('a track that ended', () {
    test('in a queue is back at its head, its listen finished once', () async {
      final h = _Harness();
      h.engine.canPreloadWindow = false;
      await h.start(_tracks, lengthMs: _trackMs);
      await h.skipTo(_trackMs - 4000);
      await h.listen(5);
      expect(h.engine.loadedUrl, contains(_b));
      expect(h.placesOf(_a), [0]);
      final heard = h.repo.reportedSessions.where((s) => s.pid == _a);
      expect(heard.single.finished, isTrue);
    });

    test('by a gapless crossing is back at its head', () async {
      final h = _Harness();
      await h.start(_tracks, lengthMs: _trackMs);
      await h.skipTo(_trackMs - 20000);
      expect(h.engine.preloadedUrl, contains(_b));
      await h.listen(21);
      expect(h.engine.loadedUrl, contains(_b));
      expect(h.placesOf(_a), [0]);
      final heard = h.repo.reportedSessions.where((s) => s.pid == _a);
      expect(heard.single.finished, isTrue);
    });

    test('as the last entry writes its head and never its end', () async {
      final h = _Harness();
      await h.start([testItem(_a)], lengthMs: _trackMs);
      await h.skipTo(_trackMs - 4000);
      await h.listen(5);
      expect(h.placesOf(_a), [0]);
      final session = h.playback.liveSession!;
      expect(session.exitReport(ending: false)?.positionMs, isNull);
      h.queue.clear();
      await pumpEventQueue();
      expect(h.placesOf(_a), [0]);
      expect(h.repo.reportedSessions.single.finished, isTrue);
    });

    test('is taken up again by a seek back', () async {
      final h = _Harness();
      await h.start([testItem(_a)], lengthMs: _trackMs);
      await h.skipTo(_trackMs - 4000);
      await h.listen(5);
      await h.playback.liveSession!.seek(const Duration(seconds: 60));
      h.queue.clear();
      await pumpEventQueue();
      h.expectStoredPlace(_a, 60000);
    });
  });

  group('another entry that will not start', () {
    test('leaves the one before it by the rule', () async {
      await captureDebugPrints(() async {
        final h = _Harness();
        await h.start([testItem(_a)]);
        await h.skipTo(60000);
        // Its summary cannot be had, so no session is ever built for it.
        await h.playback.playPids(['tr-unknown'], source: _album);
        await pumpEventQueue();
        expect(h.container.read(nowPlayingProvider).error, isNotNull);
        h.expectStoredPlace(_a, 0);
      });
    });

    test('and a retry of the same entry keeps its place', () async {
      await captureDebugPrints(() async {
        final h = _Harness();
        await h.start([testItem(_a)]);
        await h.skipTo(60000);
        h.repo.playInfoError = const WaxDeckApiException(
          code: 'not-found',
          message: 'gone',
          statusCode: 404,
        );
        h.engine.failPlayback();
        await pumpEventQueue();
        expect(h.container.read(nowPlayingProvider).error, isNotNull);
        h.expectStoredPlace(_a, 60000);
        h.repo.playInfoError = null;
        h.playback.resume();
        await pumpEventQueue();
        expect(h.engine.position, const Duration(seconds: 60));
        expect(h.placesOf(_a), isNot(contains(0)));
      });
    });
  });

  group('an item taken up again after its stream failed', () {
    for (final item in [_anEpisode, _longSet]) {
      test('${item.title} keeps what the server missed when left at once', () {
        return captureDebugPrints(() async {
          final h = _Harness();
          await h.start([item], positionMs: 600000);
          await h.listen(35);
          await h.engine.pause();
          await pumpEventQueue();
          await h.engine.play();
          h.repo.putPlayStateError = _offline;
          await h.listen(35);
          await h.failStream();
          h.repo.putPlayStateError = null;
          expect(h.repo.playPositions[item.pid], 635000);

          await h.retry();
          expect(h.engine.position, const Duration(seconds: 670));
          await h.listen(5);
          await h.tapElsewhere();
          h.expectStoredPlace(item.pid, 670000);
        });
      });

      test('${item.title} still has its earlier place to go back to', () {
        return captureDebugPrints(() async {
          final h = _Harness();
          h.repo.playPositions[item.pid] = 600000;
          await h.start([item], positionMs: 1200000);
          await h.listen(5);
          await h.failStream();
          expect(h.repo.playPositions[item.pid], 1205000);

          // The first retry finds the server still away.
          h.playback.resume();
          await pumpEventQueue();
          expect(h.container.read(nowPlayingProvider).error, isNotNull);

          await h.retry();
          expect(h.engine.position, const Duration(seconds: 1205));
          await h.listen(5);
          await h.tapElsewhere();
          h.expectStoredPlace(item.pid, 600000);
        });
      });
    }

    test('started again from its album has that place too', () {
      return captureDebugPrints(() async {
        final h = _Harness();
        h.repo.playPositions[_set] = 600000;
        await h.start([_longSet]);
        await h.listen(5);
        await h.failStream();
        h.repo.playInfoError = null;
        await h.start([_longSet]);
        await h.listen(5);
        await h.tapElsewhere();
        h.expectStoredPlace(_set, 600000);
      });
    });

    for (final (moment, onThePane) in [
      ('before the failure', false),
      ('while the retry stood', true),
    ]) {
      test('writes no more places when marked played $moment', () {
        return captureDebugPrints(() async {
          final h = _Harness();
          await h.start([_anEpisode], positionMs: 600000);
          await h.listen(35);
          if (!onThePane) await h.mark(_episode);
          await h.failStream();
          if (onThePane) await h.mark(_episode);
          final marked = h.placesOf(_episode).length;

          await h.retry();
          expect(h.engine.position, const Duration(seconds: 635));
          await h.listen(35);
          await h.engine.pause();
          await pumpEventQueue();
          expect(h.placesOf(_episode), hasLength(marked));

          // The listener's own move lifts it, here as anywhere.
          await h.playback.liveSession!.seek(const Duration(minutes: 5));
          await pumpEventQueue();
          h.expectStoredPlace(_episode, 300000);
        });
      });
    }

    test('writes places again when the mark was undone meanwhile', () {
      return captureDebugPrints(() async {
        final h = _Harness();
        await h.start([_aBook], positionMs: 600000);
        await h.listen(5);
        await h.mark(_book);
        await h.failStream();
        h.container.read(currentSessionRegistryProvider).takeBackMark(_book);
        await h.retry();
        await h.listen(5);
        await h.engine.pause();
        await pumpEventQueue();
        h.expectStoredPlace(_book, 610000);
      });
    });

    for (final (what, letGo) in <(String, Future<void> Function(_Harness))>[
      ('another entry', (h) => h.tapElsewhere()),
      (
        'an emptied queue',
        (h) async {
          h.queue.clear();
          await pumpEventQueue();
        },
      ),
    ]) {
      test('begins afresh after $what', () {
        return captureDebugPrints(() async {
          final h = _Harness();
          await h.start([_anEpisode], positionMs: 600000);
          await h.listen(35);
          await h.mark(_episode);
          await h.failStream();
          h.repo.playInfoError = null;
          await letGo(h);

          // Heard elsewhere since.
          h.repo
            ..finishedPids.remove(_episode)
            ..playPositions[_episode] = 900000;
          await h.start([_anEpisode], positionMs: 0);
          await h.listen(5);
          await h.engine.pause();
          await pumpEventQueue();
          h.expectStoredPlace(_episode, 5000);
          await h.tapElsewhere();
          h.expectStoredPlace(_episode, 900000);
        });
      });
    }
  });

  group('an item a station gives back', () {
    test('still has its earlier place to go back to', () async {
      final h = _Harness();
      h.repo.playPositions[_episode] = 600000;
      await h.start([_anEpisode], positionMs: 1200000);
      await h.listen(5);
      await h.tuneIn();
      await h.playback.playEntryAt(0);
      await pumpEventQueue();
      expect(h.engine.position, const Duration(seconds: 1205));
      await h.listen(5);
      await h.tapElsewhere();
      h.expectStoredPlace(_episode, 600000);
    });

    test('marked played plays on where it stood and stays marked', () async {
      final h = _Harness();
      await h.start([_anEpisode], positionMs: 600000);
      await h.listen(35);
      await h.mark(_episode);
      final marked = h.placesOf(_episode).length;
      await h.tuneIn();
      await h.playback.playEntryAt(0);
      await pumpEventQueue();
      expect(h.engine.position, const Duration(seconds: 635));
      await h.listen(5);
      await h.tapElsewhere();
      expect(h.placesOf(_episode), hasLength(marked));
    });
  });

  group('an item over here and played again, left at once,', () {
    for (final item in [_anEpisode, _longSet]) {
      test('goes to its head: ${item.title} marked played', () async {
        final h = _Harness();
        await h.start([item], positionMs: 600000);
        await h.listen(35);
        await h.mark(item.pid);
        await h.start([item], positionMs: 0);
        await h.listen(5);
        await h.tapElsewhere();
        h.expectStoredPlace(item.pid, 0);
      });

      test('goes to its head: ${item.title} heard to its end', () async {
        final h = _Harness();
        await h.start([item], positionMs: _longMs - 3000);
        await h.listen(4);
        await h.start([item], positionMs: 0);
        await h.listen(5);
        await h.tapElsewhere();
        h.expectStoredPlace(item.pid, 0);
      });
    }
  });

  group('a place already written', () {
    test('is not written again by a pause, a hidden tab or a close', () async {
      final h = _Harness();
      await h.start([testItem(_a)]);
      await h.skipTo(60000);
      await h.engine.pause();
      await pumpEventQueue();
      final session = h.playback.liveSession!;
      expect(session.exitReport(ending: false)?.positionMs, isNull);
      expect(session.exitReport(ending: true)?.positionMs, isNull);
      expect(session.exitReport(ending: true)?.listen, isNull);

      // Another device moved on meanwhile.
      h.repo.playPositions[_a] = 120000;
      h.queue.clear();
      await pumpEventQueue();
      expect(h.placesOf(_a), [60000]);
      expect(h.repo.playPositions[_a], 120000);
    });

    test('is no other for an engine that settles as it pauses', () async {
      final h = _Harness();
      await h.start([testItem(_a)]);
      await h.skipTo(60000);
      await h.engine.pause();
      await pumpEventQueue();
      // The platform's own word on where it stopped.
      await h.engine.seek(const Duration(milliseconds: 60120));
      await pumpEventQueue();
      final session = h.playback.liveSession!;
      expect(session.exitReport(ending: false)?.positionMs, isNull);

      // A move of the listener's is one, however short.
      await session.seek(const Duration(milliseconds: 60200));
      await pumpEventQueue();
      h.expectStoredPlace(_a, 60200);
    });

    test('is written once the session moved from it', () async {
      final h = _Harness();
      await h.start([testItem(_a)]);
      await h.skipTo(60000);
      await h.engine.pause();
      await pumpEventQueue();
      await h.engine.play();
      await h.listen(5);
      final session = h.playback.liveSession!;
      expect(session.exitReport(ending: false)?.positionMs, 65000);
      h.queue.clear();
      await pumpEventQueue();
      expect(h.placesOf(_a), [60000, 65000]);
    });

    test('that failed is written by the next that goes', () async {
      final h = _Harness();
      await h.start([testItem(_a)]);
      await h.skipTo(60000);
      h.repo.putPlayStateError = const WaxDeckApiException(
        code: 'transport',
        message: 'offline',
      );
      await h.engine.pause();
      await pumpEventQueue();
      h.repo.putPlayStateError = null;
      final session = h.playback.liveSession!;
      expect(session.exitReport(ending: false)?.positionMs, 60000);
      h.queue.clear();
      await pumpEventQueue();
      expect(h.placesOf(_a), [60000]);
    });

    test('elsewhere, and only stood on here, is left alone', () async {
      final h = _Harness();
      h.repo.playPositions[_episode] = 600000;
      h.playback._restorePaused(h, _episode);
      await pumpEventQueue();
      expect(h.engine.position, const Duration(minutes: 10));
      final session = h.playback.liveSession!;
      expect(session.exitReport(ending: false)?.positionMs, isNull);
      expect(session.exitReport(ending: true)?.positionMs, isNull);
      h.repo.playPositions[_episode] = 900000;
      h.queue.clear();
      await pumpEventQueue();
      expect(h.placesOf(_episode), isEmpty);
    });
  });

  group('an item marked played while it plays', () {
    testWidgets('writes no more places until the listener moves it', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem(_c)])
        ..addSubscription(testShow(_show))
        ..episodesByShow[_show] = [_anEpisode];
      final engine = FakeEngine(
        mediaDuration: const Duration(milliseconds: _longMs),
      );
      final container = appContainer(repo: repo, engine: engine);
      final playback = container.read(nowPlayingProvider.notifier)
        ..play([_anEpisode], source: _album);
      await tester.pumpAndSettle();
      List<int> places() => [
        for (final call in repo.putPlayStateCalls)
          if (call.pid == _episode) call.positionMs,
      ];
      Future<void> tick() async {
        for (var i = 0; i < 6; i++) {
          engine.advance(const Duration(seconds: 1));
          await tester.pump(const Duration(seconds: 1));
        }
      }

      for (var i = 0; i < 6; i++) {
        await tick();
      }
      expect(places(), isNotEmpty);

      final key = playPidsKey([_episode]);
      container.listen(playProgressProvider(key), (_, _) {});
      // A tick is on its way as the mark is made, and lands before it.
      final slow = Completer<void>();
      repo.putPlayStateHolds.add(slow);
      await tick();
      final marking = container
          .read(playProgressProvider(key).notifier)
          .markPlayed(_episode, _longMs);
      await tester.pump();
      slow.complete();
      await tester.pump();
      expect(await marking, isTrue);
      expect(places().last, _longMs);
      final marked = places().length;

      await tick();
      expect(
        playback.liveSession!.exitReport(ending: false)?.positionMs,
        isNull,
      );
      expect(places(), hasLength(marked));

      // A seek takes it up again.
      await playback.liveSession!.seek(const Duration(minutes: 5));
      await tester.pump();
      expect(places().last, 300000);

      // Marked again, and left: the mark stands.
      await container
          .read(playProgressProvider(key).notifier)
          .markPlayed(_episode, _longMs);
      await tick();
      playback.play([testItem(_c)], source: _album);
      await tester.pumpAndSettle();
      expect(places().last, _longMs);
      expect(
        repo.reportedSessions.where((s) => s.pid == _episode),
        hasLength(1),
      );

      container.read(queueControllerProvider.notifier).clear();
      await tester.pumpAndSettle();
    });

    test('goes on writing them when the mark is refused', () async {
      final h = _Harness();
      await h.start([_anEpisode]);
      await h.listen(35);
      final key = playPidsKey([_episode]);
      h.container.listen(playProgressProvider(key), (_, _) {});
      h.repo.putPlayStateError = const WaxDeckApiException(
        code: 'transport',
        message: 'offline',
      );
      await expectLater(
        h.container
            .read(playProgressProvider(key).notifier)
            .markPlayed(_episode, _longMs),
        throwsA(isA<WaxDeckApiException>()),
      );
      h.repo.putPlayStateError = null;
      await h.engine.pause();
      await pumpEventQueue();
      h.expectStoredPlace(_episode, 35000);
    });
  });

  group('a card for a longer track', () {
    final l10n = AppLocalizationsEn();
    const partWay = PlayProgress(
      positionMs: 1500000,
      played: false,
      finished: false,
    );

    Future<WidgetRef> refOver(WidgetTester tester, _Harness h) async {
      late WidgetRef held;
      await mountApp(
        tester,
        Consumer(
          builder: (_, ref, _) {
            held = ref;
            return const SizedBox();
          },
        ),
        container: h.container,
      );
      await tester.pumpAndSettle();
      return held;
    }

    testWidgets('part way through resumes there and says so', (tester) async {
      final h = _Harness();
      h.engine.mediaDuration = const Duration(milliseconds: _longMs);
      // The newest place, moved on from what the card drew.
      h.repo.playPositions[_set] = 1560000;
      final ref = await refOver(tester, h);
      expect(resumeLabel(l10n, _longSet, partWay), 'Resume Live Set');
      playOrResumeItem(ref, _longSet, partWay);
      await tester.pumpAndSettle();
      expect(h.engine.position, const Duration(milliseconds: 1560000));
      h.queue.clear();
      await tester.pumpAndSettle();
    });

    testWidgets('reads and starts as any track with no place', (tester) async {
      final h = _Harness();
      final ref = await refOver(tester, h);
      h.repo.playPositions[_a] = 60000;
      expect(resumeLabel(l10n, _longSet, PlayProgress.none), isNull);
      expect(resumeLabel(l10n, testItem(_a), partWay), isNull);
      playOrResumeItem(ref, testItem(_a), partWay);
      await tester.pumpAndSettle();
      expect(h.engine.position, Duration.zero);
      h.queue.clear();
      await tester.pumpAndSettle();
    });

    test('from a listing starts at the head', () async {
      final h = _Harness();
      h.repo.playPositions[_set] = 1500000;
      await h.start([testItem(_a), _longSet], startIndex: 1);
      expect(h.engine.position, Duration.zero);
    });
  });

  test('a track put back at launch goes to its place under a finished flag an '
      'older release left', () async {
    final h = _Harness();
    h.repo
      ..playPositions[_a] = 60000
      ..finishedPids.add(_a);
    h.playback._restorePaused(h, _a);
    await pumpEventQueue();
    expect(h.engine.position, const Duration(seconds: 60));
  });
}

extension on NowPlayingController {
  /// Puts [pid]'s queue back as a launch does: at its place, paused.
  void _restorePaused(_Harness h, String pid) {
    h.engine.mediaDuration = const Duration(milliseconds: _longMs);
    h.queue.playNow([pid], source: _album);
    final queue = h.container.read(queueControllerProvider);
    h.queue.clear();
    restore(queue);
  }
}
