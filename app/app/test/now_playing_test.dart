import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
// Override lives here rather than in the root library.
import 'package:flutter_riverpod/misc.dart' show Override;
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/connectivity/connectivity_port.dart';
import 'package:waxdeck/src/l10n/explain_error.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/player/now_playing_slot.dart';
import 'package:waxdeck/src/player/session_registry.dart';
import 'package:waxdeck/src/player/waveform.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_item.dart';
import 'package:waxdeck/src/queue/queue_recheck.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/radio/radio_controller.dart';
import 'package:waxdeck/src/settings/client_prefs.dart';
import 'package:waxdeck/src/settings/transitions.dart';
import 'package:waxdeck/src/shell/lifecycle_banners.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

import 'app_host.dart';
import 'debug_prints.dart';
import 'fakes.dart';
import 'transitions_host.dart';

/// The messages playback raises carry what to say rather than the words
/// themselves - a notifier has no `BuildContext` to read a locale from -
/// so a test that asserts on one picks the locale here.
final _l10n = AppLocalizationsEn();

/// Who is signed in, for the cases that change account mid-test.
final _account = NotifierProvider<_Account, String?>(_Account.new);

class _Account extends Notifier<String?> {
  @override
  String? build() => 'us-1';

  void set(String? id) => state = id;
}

const _a = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';
const _b = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKB';
const _c = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKC';
const _d = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKD';
const _e = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKE';
const _f = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKF';
const _showPid = 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01';
const _episode = 'tr-01JZX5N8QW3F4V9T2B7KDEP0001';

/// The episode as a list of items answers it.
const _plainEpisode = ItemSummary(
  pid: _episode,
  mediaType: MediaType.podcast,
  title: 'Pipeweed Economics',
  durationMs: _trackMs,
  showPid: _showPid,
);

/// Every fake stream is this long, and so is every play-info the fake
/// answers, so a checkpoint at an item's end is an exact number.
const _trackMs = 214000;

const _album = QueueSource(
  kind: QueueSourceKind.album,
  label: 'Kind of Blue',
  pid: 'al-1',
);

RadioStation _station([String pid = 'st-1']) => RadioStation(
  pid: pid,
  name: 'Prancing Pony FM',
  streamUrl: 'https://pony.example/stream',
  createdAt: DateTime.utc(2026, 7, 25),
);

({ProviderContainer container, FakeRepository repo, FakeEngine engine})
_harness({
  List<ItemSummary>? items,
  DateTime Function()? clock,
  FakeEngine? engine,
  DownloadManagerPort? downloads,
  Transitions transitions = kGaplessMusic,
  List<Override> extra = const <Override>[],
}) {
  final repo = FakeRepository(
    items: items ?? [testItem(_a), testItem(_b), testItem(_c)],
  );
  engine ??= FakeEngine(mediaDuration: const Duration(milliseconds: _trackMs));
  // An app's engine, which passes from item to item itself.
  engine.timelinesReady = false;
  final container = appContainer(
    repo: repo,
    engine: engine,
    downloads: downloads,
    extra: [
      transitionsAs(transitions),
      if (clock != null) wallClockProvider.overrideWithValue(clock),
      ...extra,
    ],
  );
  return (container: container, repo: repo, engine: engine);
}

/// An engine whose preload clear lands late, which opens the window in
/// which it crosses into an item the queue already let go of.
class _SlowClear extends FakeEngine {
  _SlowClear() : super(mediaDuration: const Duration(milliseconds: _trackMs));

  Completer<void>? clearGate;

  @override
  Future<void> clearPreload() async {
    await clearGate?.future;
    return super.clearPreload();
  }
}

/// Plays [_a] then [_b], lets [_b] go while the engine is committed to
/// it, and runs [_a] out: the engine crosses into [_b], the queue stands
/// at its end on [_a], and nothing drives it.
Future<({ProviderContainer container, FakeRepository repo, FakeEngine engine})>
_strayAtTheEnd() async {
  final engine = _SlowClear();
  final h = _harness(engine: engine);
  h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
  await pumpEventQueue();
  await _skipTo(engine, 190000);
  expect(engine.preloadedUrl, contains(_b));
  final gate = engine.clearGate = Completer<void>();
  h.container.queue.removeAt(1);
  await pumpEventQueue();
  engine.advance(const Duration(milliseconds: _trackMs));
  await pumpEventQueue();
  gate.complete();
  await pumpEventQueue();
  expect(h.container.read(nowPlayingProvider).entry?.pid, _a);
  expect(h.container.read(nowPlayingProvider).session, isNull);
  return h;
}

/// Downloads that count the lookups made of each pid.
class _CountedDownloads extends FakeDownloads {
  _CountedDownloads();

  final lookups = <String>[];

  @override
  Future<LocalPlayback?> localFor(String pid) {
    lookups.add(pid);
    return super.localFor(pid);
  }
}

/// An engine that counts what it was handed to play next.
class _CountedPreloads extends FakeEngine {
  _CountedPreloads()
    : super(mediaDuration: const Duration(milliseconds: _trackMs));

  final preloads = <String>[];

  @override
  Future<void> preloadNext(
    String url, {
    String? mimeType,
    Duration? clipStart,
    Duration? clipEnd,
    Seam seam = const Seam.gapless(),
    Duration? initialPosition,
    double? speed,
  }) {
    preloads.add(url);
    return super.preloadNext(
      url,
      mimeType: mimeType,
      clipStart: clipStart,
      clipEnd: clipEnd,
      seam: seam,
      initialPosition: initialPosition,
      speed: speed,
    );
  }
}

/// A link that says it is metered.
class _Metered implements ConnectivityPort {
  const _Metered();

  @override
  Future<ConnectionCost> cost() async => ConnectionCost.metered;

  @override
  Stream<ConnectionCost> get costs => const Stream.empty();

  @override
  Stream<void> get returns => const Stream<void>.empty();
}

class _Clock {
  DateTime now = DateTime.utc(2026, 10, 15, 12);

  DateTime call() => now;

  void advance(Duration by) => now = now.add(by);
}

extension on ProviderContainer {
  NowPlayingController get playback => read(nowPlayingProvider.notifier);
  QueueController get queue => read(queueControllerProvider.notifier);
  QueueState get queueState => read(queueControllerProvider);
}

/// Plays [ms] of media in steps small enough to count as listening
/// (deltas above two seconds read as seeks), letting the engine's events
/// land between them the way a real position stream does.
Future<void> _play(FakeEngine engine, int ms, {int stepMs = 2000}) async {
  for (var played = 0; played < ms; played += stepMs) {
    engine.advance(Duration(milliseconds: stepMs));
    await pumpEventQueue();
  }
}

/// Skips ahead without listening to it, for getting near the end of a
/// track the test does not care about the middle of.
Future<void> _skipTo(FakeEngine engine, int ms) async {
  engine.advance(Duration(milliseconds: ms - engine.position.inMilliseconds));
  await pumpEventQueue();
}

/// Runs the playing item off its end.
Future<void> _runOut(FakeEngine engine) async {
  engine.advance(const Duration(milliseconds: _trackMs + 1000));
  await pumpEventQueue();
}

/// Every message the shell is asked for, from now on, as worded.
List<String> _raisedOn(ProviderContainer container) {
  final raised = <String>[];
  final messages = container.listen(shellMessagesProvider, (_, next) {
    if (next != null) raised.add(next.resolve(_l10n));
  });
  addTearDown(messages.close);
  return raised;
}

void main() {
  group('following the queue', () {
    test('playing an item starts a session for it', () async {
      final h = _harness();
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();

      expect(h.engine.loadedUrl, contains(_a));
      expect(h.engine.playing, isTrue);
      expect(h.container.read(nowPlayingProvider).item?.pid, _a);
      expect(h.container.read(nowPlayingProvider).session, isNotNull);
    });

    test('a jump in the queue moves playback to that entry', () async {
      final h = _harness();
      h.container.playback.play([
        testItem(_a),
        testItem(_b),
        testItem(_c),
      ], source: _album);
      await pumpEventQueue();

      h.container.queue.jumpTo(2);
      await pumpEventQueue();

      expect(h.engine.loadedUrl, contains(_c));
      expect(h.container.read(nowPlayingProvider).item?.pid, _c);
    });

    test(
      'a new queue hands the engine over and finalizes the old item',
      () async {
        final h = _harness();
        h.container.playback.play([testItem(_a)], source: _album);
        await pumpEventQueue();
        await _play(h.engine, 4000);

        // A tap somewhere else, while the first item is still playing.
        h.container.playback.play([testItem(_c)], source: _album);
        await pumpEventQueue();

        expect(h.engine.loadedUrl, contains(_c));
        // The engine belongs to the new session, so the old one's teardown
        // cannot stop it.
        expect(h.engine.playing, isTrue);
        final reported = h.repo.reportedSessions.where((s) => s.pid == _a);
        expect(reported, hasLength(1));
        expect(reported.single.msPlayed, 4000);
        expect(reported.single.finished, isFalse);
        expect(h.repo.putPlayStateCalls.last.pid, _a);
        expect(
          h.repo.putPlayStateCalls.last.positionMs,
          0,
          reason: 'left for another item, a track goes back to its head',
        );
      },
    );

    test('a queue that empties mid-start never gets its media', () async {
      final h = _harness();
      final gate = Completer<void>();
      h.repo.playInfoGate = gate;
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();

      // The listener clears the queue while play-info is still
      // resolving. The session it started has to notice: loading here
      // would put audio on an engine nothing can reach any more.
      h.container.queue.clear();
      await pumpEventQueue();
      h.repo.playInfoGate = null;
      gate.complete();
      await pumpEventQueue();

      expect(h.engine.loadedUrl, isNull);
      expect(h.engine.playing, isFalse);
      expect(h.container.read(nowPlayingProvider).item, isNull);
    });

    test('a start that fails lets go of the engine and Connect', () async {
      final h = _harness();
      h.repo.playInfoError = const WaxDeckApiException(
        code: 'transport',
        message: 'network unreachable',
      );
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();

      // Installed before it was known to work, so it has to be let go
      // of when it is not: a session that never loaded cannot drive the
      // engine, and anything holding it would act on the item before it.
      expect(h.container.read(nowPlayingProvider).error, isNotNull);
      expect(h.container.read(nowPlayingProvider).session, isNull);
      expect(h.container.read(currentSessionRegistryProvider).current, isNull);
    });

    test('an emptied queue stops playback and lets the item go', () async {
      final h = _harness();
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 3000);

      h.container.queue.clear();
      await pumpEventQueue();

      expect(h.engine.playing, isFalse);
      expect(h.container.read(nowPlayingProvider).item, isNull);
      expect(h.repo.reportedSessions, hasLength(1));
      expect(h.repo.reportedSessions.single.pid, _a);
    });

    test(
      'a queue that was there first is picked up when playback wakes',
      () async {
        final h = _harness();
        // The queue built before anything read the playback layer, which
        // is what a restore accepted through a container that never had
        // one looks like.
        h.container.queue.playNow([_a], source: _album);
        await pumpEventQueue();
        expect(h.engine.loadedUrl, isNull);

        h.container.playback;
        await pumpEventQueue();

        expect(h.engine.loadedUrl, contains(_a));
        expect(h.container.read(nowPlayingProvider).item?.pid, _a);
      },
    );

    test('a restored queue comes back paused at its checkpoint', () async {
      final h = _harness();
      h.repo.playPositions[_a] = 60000;

      h.container.playback.restore(
        QueueState.fromStored(
          StoredQueue(
            entries: const [
              StoredQueueEntry(queueId: 'q0', pid: _a, sourceRank: 0),
            ],
            currentIndex: 0,
            shuffled: false,
            repeat: 'off',
            sourceKind: 'album',
            sourceLabel: 'Kind of Blue',
            nextQueueId: 1,
            updatedAt: DateTime.utc(2026, 7, 25),
          ),
        ),
      );
      await pumpEventQueue();

      expect(h.engine.loadedUrl, contains(_a));
      expect(h.engine.position, const Duration(seconds: 60));
      expect(h.engine.playing, isFalse);
    });

    test('restoring a session while playing replaces the audio', () async {
      final h = _harness();
      h.repo.playPositions[_b] = 60000;
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();
      expect(h.engine.loadedUrl, contains(_a));
      expect(h.engine.playing, isTrue);

      // A restored session numbers its entries from zero, and so did the live
      // queue's first: taken as they come, the current ids are one, no entry
      // changed, and track A plays on under B's face.
      h.container.playback.restore(
        QueueState.fromStored(
          StoredQueue(
            entries: const [
              StoredQueueEntry(queueId: 'q0', pid: _b, sourceRank: 0),
            ],
            currentIndex: 0,
            shuffled: false,
            repeat: 'off',
            sourceKind: 'album',
            sourceLabel: 'Blue Train',
            nextQueueId: 1,
            updatedAt: DateTime.utc(2026, 7, 25),
          ),
        ),
      );
      await pumpEventQueue();

      expect(h.engine.loadedUrl, contains(_b));
      expect(h.engine.position, const Duration(seconds: 60));
      expect(
        h.engine.playing,
        isFalse,
        reason: 'restore means put it back, paused',
      );
    });

    test('restoring the identical session reloads it', () async {
      final h = _harness();
      h.repo.playPositions[_a] = 60000;
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();
      expect(h.engine.playing, isTrue);
      expect(h.repo.playInfoCalls.where((c) => c.pid == _a), hasLength(1));

      h.container.playback.restore(
        QueueState.fromStored(
          StoredQueue(
            entries: const [
              StoredQueueEntry(queueId: 'q0', pid: _a, sourceRank: 0),
            ],
            currentIndex: 0,
            shuffled: false,
            repeat: 'off',
            sourceKind: 'album',
            sourceLabel: 'Kind of Blue',
            nextQueueId: 1,
            updatedAt: DateTime.utc(2026, 7, 25),
          ),
        ),
      );
      await pumpEventQueue();

      // A real reload at the checkpoint, not the old load left standing.
      expect(h.repo.playInfoCalls.where((c) => c.pid == _a), hasLength(2));
      expect(h.engine.playing, isFalse);
    });

    test('the pending pause never leaks into a later advance', () async {
      final h = _harness();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();

      // A colliding restore: the forced start consumes the paused flag.
      h.container.playback.restore(
        QueueState.fromStored(
          StoredQueue(
            entries: const [
              StoredQueueEntry(queueId: 'q0', pid: _a, sourceRank: 0),
              StoredQueueEntry(queueId: 'q1', pid: _b, sourceRank: 1),
            ],
            currentIndex: 0,
            shuffled: false,
            repeat: 'off',
            sourceKind: 'album',
            sourceLabel: 'Kind of Blue',
            nextQueueId: 2,
            updatedAt: DateTime.utc(2026, 7, 25),
          ),
        ),
      );
      await pumpEventQueue();
      expect(h.engine.playing, isFalse);

      // Pressing play and running A out must start B playing, not
      // stand it silently paused on a flag nothing consumed.
      await h.engine.play();
      await pumpEventQueue();
      await _runOut(h.engine);

      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.playing, isTrue);
    });
  });

  group('the end of an item', () {
    test('running out advances the queue and loads the next entry', () async {
      final h = _harness();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 4000);

      // Nothing was preloaded (the engine is not near the end yet), so
      // this is the degraded path the port allows: load on advance.
      await _runOut(h.engine);

      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.loadedUrl, contains(_b));
      expect(h.engine.playing, isTrue);
      // The item that ran out is reported finished, exactly once.
      final finished = h.repo.reportedSessions.where((s) => s.pid == _a);
      expect(finished, hasLength(1));
      expect(finished.single.finished, isTrue);
    });

    test(
      'an engine with no preload window still advances and reports',
      () async {
        // just_audio on the web has no window: appending behind the item
        // playing breaks it, so the port declines and every item ends by
        // running off the end. That path used to be reached only by a
        // queue's last entry - a queue with more to play stopped dead on
        // the track it was on and never reported the listen.
        final h = _harness();
        h.engine.seams = {};
        h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
        await pumpEventQueue();
        // Some of it actually listened to, so the session it reports is a
        // real one, then inside the lead a windowed engine would have
        // prepared on - and nothing was: the app does not pay for a
        // window that is not there.
        await _play(h.engine, 4000);
        await _skipTo(h.engine, 190000);
        expect(h.engine.preloadedUrl, isNull);
        expect(h.repo.playInfoCalls.where((c) => c.pid == _b), isEmpty);

        await _runOut(h.engine);

        expect(h.container.queueState.currentPid, _b);
        expect(h.engine.loadedUrl, contains(_b));
        expect(h.engine.playing, isTrue);
        final finished = h.repo.reportedSessions.where((s) => s.pid == _a);
        expect(finished, hasLength(1));
        expect(finished.single.finished, isTrue);
      },
    );

    test(
      'the last entry ends the queue and keeps showing what played',
      () async {
        final h = _harness();
        h.container.playback.play([testItem(_a)], source: _album);
        await pumpEventQueue();
        await _play(h.engine, 4000);

        await _runOut(h.engine);

        expect(h.engine.playing, isFalse);
        expect(h.container.read(nowPlayingProvider).item?.pid, _a);
        expect(h.repo.reportedSessions.single.finished, isTrue);
      },
    );

    test('repeat-one plays it again as its own listen session', () async {
      final h = _harness();
      h.container.queue.setRepeat(QueueRepeat.one);
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 4000);

      await _runOut(h.engine);

      // Back at the top, playing, with the first pass already reported.
      expect(h.engine.position, Duration.zero);
      expect(h.engine.playing, isTrue);
      expect(h.container.queueState.currentPid, _a);
      expect(h.repo.reportedSessions, hasLength(1));

      await _play(h.engine, 4000);
      h.container.queue.clear();
      await pumpEventQueue();

      expect(h.repo.reportedSessions, hasLength(2));
      expect(
        h.repo.reportedSessions.first.sessionId,
        isNot(h.repo.reportedSessions.last.sessionId),
      );
    });

    // Restarting a finished item is a reload on the platform that will
    // not leave the completed state by itself, and a reload can fail the
    // way any load does. The item is already underway, so the answer is
    // the pane and its retry - never a skip, whatever the fault says.
    test('a play after the end that cannot reload stands the pane', () async {
      final h = _harness();
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 4000);
      await _runOut(h.engine);

      h.engine.failNextReplay = true;
      h.container.playback.togglePlayback();
      await pumpEventQueue();

      final now = h.container.read(nowPlayingProvider);
      expect(now.error, isA<MediaLoadException>());
      expect(now.session, isNull);
      expect(h.container.queueState.currentPid, _a);
      expect(h.engine.playing, isFalse);
    });

    test('repeat-one that cannot reload stands the pane', () async {
      final h = _harness();
      h.container.queue.setRepeat(QueueRepeat.one);
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 4000);

      h.engine.failNextReplay = true;
      await _runOut(h.engine);
      await pumpEventQueue();

      final now = h.container.read(nowPlayingProvider);
      expect(now.error, isA<MediaLoadException>());
      expect(now.session, isNull);
      expect(h.container.queueState.currentPid, _a);
      // The pass that did play is reported, and finished.
      expect(h.repo.reportedSessions.single.finished, isTrue);
    });
  });

  group('preloading a downloaded next track', () {
    final copyOfB = Uri.file('/downloads/B.flac').toString();

    FakeDownloads bDownloaded() =>
        FakeDownloads(local: {_b: testLocal('/downloads/B.flac')});

    int mintsFor(FakeRepository repo, String pid) =>
        repo.playInfoCalls.where((c) => c.pid == pid).length;

    test('arms it from its file, asking the server for nothing', () async {
      final h = _harness(downloads: bDownloaded());
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);

      expect(h.engine.preloadedUrl, copyOfB);
      expect(mintsFor(h.repo, _b), 0);
    });

    test('arms it on a metered link with preloading kept to wifi', () async {
      final h = _harness(
        downloads: bDownloaded(),
        extra: [connectivityProvider.overrideWithValue(const _Metered())],
      );
      h.container.read(preloadOnWifiOnlyProvider.notifier).set(true);
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);

      expect(h.engine.preloadedUrl, copyOfB);
      expect(mintsFor(h.repo, _b), 0);
    });

    test('arms it and crosses into it with no server at all, the session '
        'taking over the file without a load or a mint', () async {
      final h = _harness(downloads: bDownloaded());
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      h.repo
        ..playInfoError = const WaxDeckApiException(
          code: 'transport',
          message: 'connection refused',
        )
        // A read nothing answers.
        ..getItemGate = Completer<void>();
      await _skipTo(h.engine, 190000);
      expect(h.engine.preloadedUrl, copyOfB);

      await _runOut(h.engine);

      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.loadedUrl, copyOfB);
      expect(h.engine.loadedUrls, isNot(contains(copyOfB)));
      expect(h.engine.playing, isTrue);
      final now = h.container.read(nowPlayingProvider);
      expect(now.item?.pid, _b);
      expect(now.session?.isLoaded, isTrue);
      expect(mintsFor(h.repo, _b), 0);
    });

    test('the crossing into it reports its listen and its play state as any '
        'play does, minting nothing', () async {
      final h = _harness(downloads: bDownloaded());
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);
      await _runOut(h.engine);

      await _play(h.engine, 6000);
      h.container.queue.clear();
      await pumpEventQueue();

      final listens = h.repo.reportedSessions.where((s) => s.pid == _b);
      expect(listens, hasLength(1));
      expect(listens.single.msPlayed, greaterThan(0));
      expect(h.repo.putPlayStateCalls.where((c) => c.pid == _b), isNotEmpty);
      expect(mintsFor(h.repo, _b), 0);
    });

    test('a next track whose download is removed before the crossing is '
        'armed again from the server\'s stream, and crossed into', () async {
      final downloads = bDownloaded();
      final h = _harness(downloads: downloads);
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);
      expect(h.engine.preloadedUrl, copyOfB);

      await downloads.remove(_b);
      await pumpEventQueue();

      expect(h.engine.preloadedUrl, contains('pid=$_b'));
      expect(mintsFor(h.repo, _b), 1);
      await _runOut(h.engine);
      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.loadedUrl, contains('pid=$_b'));
      expect(h.engine.playing, isTrue);
      final now = h.container.read(nowPlayingProvider);
      expect(now.error, isNull);
      expect(now.session?.isLoaded, isTrue);
    });

    test('a next track whose download a refresh replaced before the crossing '
        'is armed again from the new file', () async {
      final downloads = bDownloaded();
      final h = _harness(downloads: downloads);
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);
      expect(h.engine.preloadedUrl, copyOfB);

      downloads
        ..byPid[_b] = testLocal('/downloads/B2.flac')
        ..emit(const DownloadProgress(pid: _b, fraction: 1, complete: true));
      await pumpEventQueue();

      final newCopy = Uri.file('/downloads/B2.flac').toString();
      expect(h.engine.preloadedUrl, newCopy);
      await _runOut(h.engine);
      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.loadedUrl, newCopy);
      expect(h.engine.playing, isTrue);
      expect(mintsFor(h.repo, _b), 0);
    });

    test('a crossing into a file gone without a word plays the next track '
        'from the server\'s stream where the file failed', () async {
      final downloads = bDownloaded();
      final h = _harness(downloads: downloads);
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);
      expect(h.engine.preloadedUrl, copyOfB);
      downloads.byPid.remove(_b);

      await _runOut(h.engine);
      expect(h.engine.loadedUrl, copyOfB);
      h.engine.failPlayback(fault: MediaFault.source);
      await pumpEventQueue();

      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.loadedUrl, contains('pid=$_b'));
      expect(h.engine.playing, isTrue);
      final now = h.container.read(nowPlayingProvider);
      expect(now.error, isNull);
      expect(now.item?.pid, _b);
    });

    test('a next track not downloaded is looked up once while it stays next, '
        'not on every tick', () async {
      final downloads = _CountedDownloads();
      final h = _harness(
        downloads: downloads,
        extra: [connectivityProvider.overrideWithValue(const _Metered())],
      );
      h.container.read(preloadOnWifiOnlyProvider.notifier).set(true);
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);

      await _play(h.engine, 10000);

      expect(h.engine.preloadedUrl, isNull);
      expect(downloads.lookups.where((p) => p == _b), hasLength(1));
    });

    test(
      'a next track whose download a refresh is fetching stays armed '
      'from its file, and is armed again once, as the refresh lands',
      () async {
        final downloads = bDownloaded();
        final engine = _CountedPreloads();
        final h = _harness(downloads: downloads, engine: engine);
        h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
        await pumpEventQueue();
        await _skipTo(h.engine, 190000);
        expect(engine.preloads, [copyOfB]);

        for (final fraction in [0.25, 0.5, 0.75]) {
          downloads.emit(
            DownloadProgress(pid: _b, fraction: fraction, complete: false),
          );
          await pumpEventQueue();
        }
        expect(engine.preloads, [copyOfB], reason: 'the old file still holds');

        downloads
          ..byPid[_b] = testLocal('/downloads/B2.flac')
          ..emit(const DownloadProgress(pid: _b, fraction: 1, complete: true));
        await pumpEventQueue();

        final newCopy = Uri.file('/downloads/B2.flac').toString();
        expect(engine.preloads, [copyOfB, newCopy]);
        expect(engine.preloadedUrl, newCopy);
      },
    );

    test('a next track whose download completes while it is next is armed '
        'from its file', () async {
      final downloads = _CountedDownloads();
      final h = _harness(
        downloads: downloads,
        extra: [connectivityProvider.overrideWithValue(const _Metered())],
      );
      h.container.read(preloadOnWifiOnlyProvider.notifier).set(true);
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);
      await _play(h.engine, 4000);
      expect(h.engine.preloadedUrl, isNull);

      downloads
        ..byPid[_b] = testLocal('/downloads/B.flac')
        ..emit(const DownloadProgress(pid: _b, fraction: 1, complete: true));
      await pumpEventQueue();

      expect(h.engine.preloadedUrl, copyOfB);
      expect(mintsFor(h.repo, _b), 0);
    });

    test('a next track not downloaded is prepared from a minted stream, as '
        'ever', () async {
      final h = _harness(
        downloads: FakeDownloads(local: {_c: testLocal('/downloads/C.flac')}),
      );
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);

      expect(h.engine.preloadedUrl, contains('pid=$_b'));
      expect(mintsFor(h.repo, _b), 1);
    });
  });

  group('preloading the next entry', () {
    test('prepares the next item only as the playing one runs out', () async {
      final h = _harness();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();

      // Well before the end: nothing is prepared, because the stream URL
      // it would mint expires long before the crossing.
      await _skipTo(h.engine, 60000);
      expect(h.engine.preloadedUrl, isNull);

      await _skipTo(h.engine, 190000);
      expect(h.engine.preloadedUrl, contains(_b));
    });

    test('an entry the queue no longer wants next is dropped', () async {
      final h = _harness();
      h.container.playback.play([
        testItem(_a),
        testItem(_b),
        testItem(_c),
      ], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);
      expect(h.engine.preloadedUrl, contains(_b));

      // Drag the third track above the second: what follows changed.
      h.container.queue.reorder(2, 1);
      await pumpEventQueue();

      expect(h.engine.preloadedUrl, contains(_c));
    });

    test(
      'an encode made as it plays is not prepared, it loads on advance',
      () async {
        final h = _harness();
        h.repo.transcodedPids.add(_b);
        h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
        await pumpEventQueue();
        await _skipTo(h.engine, 190000);

        expect(h.engine.preloadedUrl, isNull);

        // And the refusal is remembered: the last thirty seconds are
        // hundreds of position ticks, and asking again on each of them
        // mints a stream token per tick for an item that will never be
        // prepared.
        final asked = h.repo.playInfoCalls.where((c) => c.pid == _b).length;
        await _play(h.engine, 10000);
        expect(
          h.repo.playInfoCalls.where((c) => c.pid == _b),
          hasLength(asked),
        );
      },
    );

    test('a saved position no longer blocks the arm', () async {
      // It used to: the port prepares an item at the head of its window,
      // so anything that would have resumed elsewhere had to load on
      // advance. Music always starts at the head now, so the guard was
      // refusing the gapless crossing into every track the listener had
      // once heard part of.
      final h = _harness();
      h.repo.playPositions[_b] = 45000;
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);

      expect(h.engine.preloadedUrl, contains(_b));
    });

    test('a queue edited while an arm is in flight drops it', () async {
      final h = _harness();
      h.container.playback.play([
        testItem(_a),
        testItem(_b),
        testItem(_c),
      ], source: _album);
      await pumpEventQueue();

      // Hold the next item's resolution open and edit the queue inside
      // that window: the request that arrives while an arm is in flight
      // has to run after it, not be dropped.
      final gate = Completer<void>();
      h.repo.playInfoGate = gate;
      await _skipTo(h.engine, 190000);
      h.container.queue.removeAt(1);
      await pumpEventQueue();
      expect(h.engine.preloadedUrl, isNull, reason: 'nothing armed yet');

      h.repo.playInfoGate = null;
      gate.complete();
      await pumpEventQueue();

      // The entry that was armed is gone from the queue; what follows
      // now is the one the engine holds.
      expect(h.engine.preloadedUrl, contains(_c));
    });

    test(
      'a paused queue that drops its next entry drops the preload',
      () async {
        final h = _harness();
        h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
        await pumpEventQueue();
        await _skipTo(h.engine, 190000);
        expect(h.engine.preloadedUrl, contains(_b));

        // Paused, so no position tick will come along to reconcile it.
        await h.engine.pause();
        await pumpEventQueue();
        h.container.queue.removeAt(1);
        await pumpEventQueue();

        expect(h.engine.preloadedUrl, isNull);
      },
    );

    test('a queue edit after a stray crossing at its end starts '
        'nothing', () async {
      final h = await _strayAtTheEnd();
      final loads = h.engine.loadedUrls.length;

      h.container.queue.setRepeat(QueueRepeat.all);
      await pumpEventQueue();

      expect(h.engine.loadedUrls, hasLength(loads));
      expect(h.engine.playing, isFalse);
    });

    test('a station after a stray crossing at the end parks the entry '
        'left standing', () async {
      final h = await _strayAtTheEnd();
      final radio = h.container.read(radioPlaybackProvider.notifier);

      await radio.play(_station());
      await pumpEventQueue();
      expect(h.container.read(parkedEntryProvider)?.entry.pid, _a);
      final loads = h.engine.loadedUrls.length;

      // An edit under the station takes nothing from it.
      h.container.queue.setRepeat(QueueRepeat.all);
      await pumpEventQueue();
      expect(h.container.read(radioPlaybackProvider).station, isNotNull);
      expect(h.engine.loadedUrls, hasLength(loads));

      await radio.stop();
      await pumpEventQueue();
      expect(h.container.read(nowPlayingSlotProvider), isA<ParkedSlot>());
      expect(h.engine.playing, isFalse);
    });
  });

  group('resolving an entry', () {
    test('an episode reached by pid alone still finds its show', () async {
      final h = _harness(items: [testItem(_a), testEpisode(_episode)]);
      h.repo
        ..addSubscription(
          testShow(_showPid),
          settings: const SubscriptionSettings(speed: 1.5),
        )
        ..episodesByShow[_showPid] = [testEpisode(_episode)];

      // No summary in hand, which is what a queue handed over by
      // another device and a browse leaf on a head unit both look like.
      await h.container.playback.playPids([_episode], source: QueueSource.none);
      await pumpEventQueue();

      expect(h.container.read(nowPlayingProvider).item?.showPid, _showPid);
      // The show's remembered speed is the visible half of it: without
      // the show, an item detail plays every episode at 1.0.
      expect(h.engine.speed, 1.5);
    });

    test('an episode queued from a list of items keeps its show\'s '
        'settings', () async {
      final h = _harness(items: [_plainEpisode]);
      h.repo.addSubscription(
        testShow(_showPid),
        settings: const SubscriptionSettings(speed: 1.5, trimSilence: true),
      );

      // A playlist's row, or Home's: an item, not an episode of a show.
      h.container.playback.play([_plainEpisode], source: _album);
      await pumpEventQueue();
      final session = h.container.read(nowPlayingProvider).session!;
      expect(h.engine.speed, 1.5);
      expect(session.trimEnabled.value, isTrue);

      await session.setSpeed(1.25);
      await pumpEventQueue();
      final (:pid, :settings) = h.repo.putSubscriptionSettingsCalls.single;
      expect(pid, _showPid);
      expect(settings.speed, 1.25);
      expect(settings.trimSilence, isTrue);
    });
  });

  group('the start window', () {
    test('an entry named by pid alone is named before it loads', () async {
      final h = _harness();
      final gate = h.repo.playInfoGate = Completer<void>();
      unawaited(h.container.playback.playPids([_a], source: _album));
      await pumpEventQueue();

      final now = h.container.read(nowPlayingProvider);
      expect(now.session, isNull);
      expect(now.loading, isTrue);
      expect(now.item?.pid, _a);

      gate.complete();
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).loading, isFalse);
    });

    test('a start that failed is not loading', () async {
      final h = _harness();
      await h.container.playback.playPids(['tr-gone'], source: _album);
      await pumpEventQueue();

      final now = h.container.read(nowPlayingProvider);
      expect(now.error, isNotNull);
      expect(now.loading, isFalse);
    });

    test('an episode a queue row read first is held with its show', () async {
      final h = _harness(items: [_plainEpisode]);
      final row = h.container.listen(queueItemProvider(_episode), (_, _) {});
      addTearDown(row.close);
      await h.container.read(queueItemProvider(_episode).future);
      expect(h.container.playback.summaryFor(_episode)?.showPid, _showPid);
      // The episode's own read can take the server seconds.
      expect(h.repo.getEpisodeCalls, isEmpty);
    });

    test('a summary a queue row fetched names its entry at once', () async {
      final h = _harness();
      final row = h.container.listen(queueItemProvider(_b), (_, _) {});
      addTearDown(row.close);
      await h.container.read(queueItemProvider(_b).future);

      final gate = h.repo.getItemGate = Completer<void>();
      unawaited(h.container.playback.playPids([_b], source: _album));
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).item?.pid, _b);
      gate.complete();
      await pumpEventQueue();
    });
  });

  group('crossing into the prepared item', () {
    // A guard on the decision, not on a bug: a crossing must not
    // publish a state with no session, because the item never stopped
    // playing and the transport would blink out for a frame.
    test('publishes the new session in one step, never an empty one', () async {
      final h = _harness();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);

      final published = <NowPlaying>[];
      final sub = h.container.listen(
        nowPlayingProvider,
        (_, next) => published.add(next),
      );
      addTearDown(sub.close);
      await _runOut(h.engine);

      // Nothing that leaves a surface with a session it cannot use: the
      // outgoing one has let go by then, and the item never stopped
      // playing, so there is no honest frame with no session at all.
      expect(published, isNotEmpty);
      expect(published.where((s) => s.session == null), isEmpty);
      expect(published.last.item?.pid, _b);
    });

    test('rolls the session over without reloading the stream', () async {
      final h = _harness();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 186000);
      await _play(h.engine, 4000);
      expect(h.engine.preloadedUrl, contains(_b));

      // Cross the boundary: playback never stops.
      await _runOut(h.engine);

      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.loadedUrl, contains(_b));
      expect(h.engine.playing, isTrue);
      expect(h.container.read(nowPlayingProvider).item?.pid, _b);
      // One play-info per item: the adopted session plays the stream the
      // preload minted rather than resolving its own.
      expect(h.repo.playInfoCalls.where((c) => c.pid == _b), hasLength(1));

      // The outgoing item is finalized as ended, which puts a track back
      // at its head, not at the engine's position, which by then belongs
      // to the new item.
      final checkpoint = h.repo.putPlayStateCalls.where((c) => c.pid == _a);
      expect(checkpoint.last.positionMs, 0);
      final reported = h.repo.reportedSessions.where((s) => s.pid == _a);
      expect(reported, hasLength(1));
      expect(reported.single.finished, isTrue);
    });

    test('the item crossed into keeps its own listen session', () async {
      final h = _harness();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);
      await _runOut(h.engine);

      await _play(h.engine, 6000);
      h.container.queue.clear();
      await pumpEventQueue();

      final reported = h.repo.reportedSessions.where((s) => s.pid == _b);
      expect(reported, hasLength(1));
      expect(reported.single.msPlayed, greaterThan(0));
      expect(reported.single.finished, isFalse);
    });
  });

  test('radio taking the engine takes the item off it too', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    await _play(h.engine, 4000);

    await h.container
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

    // The item let go where it stood, so the station's stream is never
    // counted as time listened to it.
    expect(h.container.read(nowPlayingProvider).session, isNull);
    expect(h.repo.reportedSessions, hasLength(1));
    expect(h.repo.reportedSessions.single.pid, _a);
    expect(h.repo.reportedSessions.single.msPlayed, 4000);
    expect(h.repo.reportedSessions.single.finished, isFalse);
    expect(h.repo.putPlayStateCalls.last.positionMs, 4000);

    // Radio plays on: nothing stopped the engine it had just taken.
    expect(h.engine.loadedUrl, contains('/media/radio/'));
    expect(h.engine.playing, isTrue);

    // And the stream dropping is not the end of a queue entry.
    final before = h.repo.reportedSessions.length;
    await _runOut(h.engine);
    expect(h.container.queueState.currentPid, _a);
    expect(h.repo.reportedSessions, hasLength(before));
  });

  test('radio taking the engine does not advance the queue', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();

    await h.container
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

    // The stream ends (a dropped connection, a station going off air):
    // that is not the end of a queue entry.
    await _runOut(h.engine);

    expect(h.container.queueState.currentPid, _a);
    expect(h.engine.loadedUrl, contains('/media/radio/'));
  });

  test('radio taking the engine retires the item from now playing', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(
      RadioStation(
        pid: 'st-1',
        name: 'Prancing Pony FM',
        streamUrl: 'https://pony.example/stream',
        createdAt: DateTime.utc(2026, 7, 25),
      ),
    );
    await pumpEventQueue();

    // The queue keeps its place; nothing names the item as playing.
    expect(h.container.read(nowPlayingProvider), same(NowPlaying.nothing));
    expect(h.container.queueState.currentPid, _a);
    expect(h.container.playback.parked?.entry.pid, _a);
    expect(h.container.playback.parked?.item?.pid, _a);

    await radio.stop();
    await pumpEventQueue();
    expect(h.container.read(nowPlayingProvider), same(NowPlaying.nothing));
    expect(h.engine.playing, isFalse);

    // Nothing takes the engine back without being asked to: not a queue
    // edit, not a play press on a surface that shows nothing.
    final loads = h.engine.loadedUrls.length;
    h.container.queue.addToEnd([_c]);
    await pumpEventQueue();
    h.container.playback.togglePlayback();
    await pumpEventQueue();
    expect(await h.container.playback.transportPlay(), isFalse);
    await pumpEventQueue();
    expect(h.engine.loadedUrls, hasLength(loads));
    expect(h.engine.playing, isFalse);
    expect(h.container.read(nowPlayingProvider).entry, isNull);
    expect(h.container.playback.parked?.entry.pid, _a);

    // The way back is asked for, and lands where the item let go.
    await h.container.playback.playEntryAt(h.container.queueState.currentIndex);
    await pumpEventQueue();
    expect(h.container.playback.parked, isNull);
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.playing, isTrue);
    expect(h.container.read(nowPlayingProvider).entry?.pid, _a);
  });

  test(
    'a resume declined while an overtaken start unwinds keeps the park',
    () async {
      final h = _harness();
      final gate = Completer<void>();
      h.repo.getItemGate = gate;
      final started = h.container.playback.playPids([
        _a,
      ], source: QueueSource.none);
      await pumpEventQueue();
      final radio = h.container.read(radioPlaybackProvider.notifier);
      await radio.play(
        RadioStation(
          pid: 'st-1',
          name: 'Prancing Pony FM',
          streamUrl: 'https://pony.example/stream',
          createdAt: DateTime.utc(2026, 7, 25),
        ),
      );
      await pumpEventQueue();
      await radio.stop();
      await pumpEventQueue();

      // The overtaken start still holds its window, so nothing can start:
      // the offer stays up rather than naming a park that is gone. Not
      // awaited: it settles with that start.
      unawaited(h.container.playback.playEntryAt(0));
      await pumpEventQueue();
      expect(h.container.playback.parked?.entry.pid, _a);
      expect(h.engine.playing, isFalse);

      h.repo.getItemGate = null;
      gate.complete();
      await started;
      await pumpEventQueue();
      await h.container.playback.playEntryAt(0);
      await pumpEventQueue();
      expect(h.container.playback.parked, isNull);
      expect(h.engine.loadedUrl, contains(_a));
      expect(h.engine.playing, isTrue);
    },
  );

  test('clearing a parked queue retires the park', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(
      RadioStation(
        pid: 'st-1',
        name: 'Prancing Pony FM',
        streamUrl: 'https://pony.example/stream',
        createdAt: DateTime.utc(2026, 7, 25),
      ),
    );
    await pumpEventQueue();
    await radio.stop();
    await pumpEventQueue();

    h.container.queue.clear();
    await pumpEventQueue();
    expect(h.container.playback.parked, isNull);

    // A queue built afterwards plays as any other does.
    h.container.playback.play([testItem(_b)], source: _album);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(_b));
    expect(h.engine.playing, isTrue);
  });

  for (final (verb, add) in <(String, void Function(NowPlayingController))>[
    ('an add', (playback) => playback.enqueue([testItem(_a)])),
    ('a drop', (playback) => playback.enqueueAt([testItem(_a)], 0)),
  ]) {
    test('$verb into an empty queue under a station waits, parked', () async {
      final h = _harness();
      // Heard to 1:12 once, and never since.
      h.repo.playPositions[_a] = 72000;
      final radio = h.container.read(radioPlaybackProvider.notifier);
      await radio.play(
        RadioStation(
          pid: 'st-1',
          name: 'Prancing Pony FM',
          streamUrl: 'https://pony.example/stream',
          createdAt: DateTime.utc(2026, 7, 25),
        ),
      );
      await pumpEventQueue();
      final loads = h.engine.loadedUrls.length;

      add(h.container.playback);
      await pumpEventQueue();

      // The station keeps the engine; the entry is queued, not started.
      expect(h.container.read(radioPlaybackProvider).station?.pid, 'st-1');
      expect(h.engine.loadedUrls, hasLength(loads));
      expect(h.engine.playing, isTrue);
      expect(h.container.queueState.currentPid, _a);
      expect(h.container.playback.parked?.entry.pid, _a);

      // Nothing starts when the station stops: the deck offers it.
      await radio.stop();
      await pumpEventQueue();
      expect(h.engine.loadedUrls, hasLength(loads));
      expect(h.engine.playing, isFalse);
      final slot = h.container.read(nowPlayingSlotProvider);
      expect(slot, isA<ParkedSlot>());
      expect((slot as ParkedSlot).parked.item?.pid, _a);
      expect(slot.parked.fresh, isTrue);

      // It never played, so it starts as any track does: at the head.
      await h.container.playback.playEntryAt(0);
      await pumpEventQueue();
      expect(h.engine.loadedUrl, contains(_a));
      expect(h.engine.position, Duration.zero);
      expect(h.engine.playing, isTrue);
    });
  }

  test('a station tuned over a queued entry displaces nothing', () async {
    final h = _harness();
    h.repo.playPositions[_a] = 72000;
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    h.container.playback.enqueue([testItem(_a)]);
    await pumpEventQueue();

    // Another station takes over from the first: the entry still never
    // played.
    await radio.play(_station('st-2'));
    await pumpEventQueue();
    await radio.stop();
    await pumpEventQueue();
    expect(h.container.playback.parked?.entry.pid, _a);
    expect(h.container.playback.parked?.fresh, isTrue);

    await h.container.playback.playEntryAt(0);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.position, Duration.zero);
  });

  test('what lands where a parked entry was dropped starts as any entry '
      'does', () async {
    final h = _harness();
    h.repo.playPositions[_b] = 72000;
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    expect(h.container.playback.parked?.fresh, isFalse);

    // The parked entry stops existing (a kind change folded it away):
    // the next takes over the park without ever having played.
    h.container.playback.dropCurrent();
    await pumpEventQueue();
    await radio.stop();
    await pumpEventQueue();
    expect(h.container.playback.parked?.entry.pid, _b);
    expect(h.container.playback.parked?.fresh, isTrue);

    await h.container.playback.playEntryAt(h.container.queueState.currentIndex);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(_b));
    expect(h.engine.position, Duration.zero);
    expect(h.engine.playing, isTrue);
  });

  test('a book queued under a station comes back at its own place', () async {
    const book = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK09';
    const item = ItemSummary(
      pid: book,
      mediaType: MediaType.audiobook,
      title: 'One Part',
      durationMs: 600000,
    );
    final h = _harness(items: [item]);
    h.repo
      ..books[book] = testBook(book, durationMs: 600000)
      ..playPositions[book] = 300000;
    h.engine.mediaDuration = const Duration(milliseconds: 600000);
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    h.container.playback.enqueue([item]);
    await pumpEventQueue();
    await radio.stop();
    await pumpEventQueue();

    await h.container.playback.playEntryAt(0);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(book));
    expect(h.engine.position, const Duration(minutes: 5));
    expect(h.engine.playing, isTrue);
  });

  test('what a station displaced comes back where it let go', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();
    await _play(h.engine, 6000);
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    await radio.stop();
    await pumpEventQueue();
    expect(h.container.playback.parked?.entry.pid, _a);
    expect(h.container.playback.parked?.fresh, isFalse);

    await h.container.playback.playEntryAt(0);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.position, const Duration(seconds: 6));
    expect(h.engine.playing, isTrue);
  });

  test('a start a station overtook before it loaded comes back as a '
      'start', () async {
    final h = _harness();
    h.repo.playPositions[_a] = 72000;
    final gate = Completer<void>();
    h.repo.getItemGate = gate;
    final started = h.container.playback.playPids([
      _a,
    ], source: QueueSource.none);
    await pumpEventQueue();
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    h.repo.getItemGate = null;
    gate.complete();
    await started;
    await radio.stop();
    await pumpEventQueue();
    expect(h.container.playback.parked?.fresh, isTrue);

    await h.container.playback.playEntryAt(0);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.position, Duration.zero);
    expect(h.engine.playing, isTrue);
  });

  test('the offer names a parked entry once its summary resolves', () async {
    final h = _harness();
    final gate = Completer<void>();
    h.repo.getItemGate = gate;
    final started = h.container.playback.playPids([
      _a,
    ], source: QueueSource.none);
    await pumpEventQueue();
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    final offered = h.container.listen(parkedEntryProvider, (_, _) {});
    addTearDown(offered.close);
    expect(offered.read()?.entry.pid, _a);
    expect(offered.read()?.item, isNull, reason: 'overtaken unnamed');

    h.repo.getItemGate = null;
    gate.complete();
    await started;
    await pumpEventQueue();

    expect(offered.read()?.item?.title, 'Prancing Pony Blues');
    await radio.stop();
  });

  test('the offer follows a parked entry whose kind changed', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    final offered = h.container.listen(parkedEntryProvider, (_, _) {});
    addTearDown(offered.close);
    expect(offered.read()?.item?.mediaType, MediaType.music);

    // Read again as what it is now.
    h.container.playback.refreshSummary(
      _a,
      testItem(_a, mediaType: MediaType.audiobook, title: 'The Bree Road'),
    );
    expect(offered.read()?.item?.mediaType, MediaType.audiobook);
    expect(offered.read()?.item?.title, 'The Bree Road');

    // Let go of by a watched change: no old summary is left offered.
    h.container.playback.forgetItems({ulidOf(_a)});
    expect(offered.read()?.entry.pid, _a);
    expect(offered.read()?.item, isNull);
    await radio.stop();
  });

  test('a start that failed comes back as a start', () async {
    final h = _harness();
    h.repo.playPositions[_a] = 72000;
    h.engine
      ..failNextLoad = true
      ..loadFault = MediaFault.source;
    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();
    expect(h.container.read(nowPlayingProvider).error, isNotNull);
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    await radio.stop();
    await pumpEventQueue();
    expect(h.container.playback.parked?.fresh, isTrue);

    await h.container.playback.playEntryAt(0);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.position, Duration.zero);
    expect(h.engine.playing, isTrue);
  });

  test('a failed start retried from the head and overtaken before it loaded '
      'comes back as a start', () async {
    final h = _harness();
    h.repo.playPositions[_a] = 72000;
    h.engine
      ..failNextLoad = true
      ..loadFault = MediaFault.source;
    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();
    expect(h.container.read(nowPlayingProvider).error, isNotNull);
    // The retry waits on a fetch, and a station is tuned meanwhile.
    h.container.playback.forgetItems({_a.substring(3)});
    final gate = Completer<void>();
    h.repo.getItemGate = gate;
    h.container.playback.resume();
    await pumpEventQueue();
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    h.repo.getItemGate = null;
    gate.complete();
    await h.container.playback.settled;
    await radio.stop();
    await pumpEventQueue();
    // It never played and was asked for the head: no place to come back to.
    expect(h.container.playback.parked?.fresh, isTrue);

    await h.container.playback.playEntryAt(0);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.position, Duration.zero);
    expect(h.engine.playing, isTrue);
  });

  test('a book whose start failed comes back where it was asked to '
      'start', () async {
    const book = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK10';
    const item = ItemSummary(
      pid: book,
      mediaType: MediaType.audiobook,
      title: 'One Part',
      durationMs: 600000,
    );
    final h = _harness(items: [item]);
    h.repo
      ..books[book] = testBook(book, durationMs: 600000)
      ..playPositions[book] = 60000
      ..playInfoError = const WaxDeckApiException(
        code: 'unavailable',
        message: 'the server is busy',
        statusCode: 503,
      );
    h.engine.mediaDuration = const Duration(milliseconds: 600000);
    // A bookmark's place, asked for and never reached.
    await h.container.playback.playPids(
      [book],
      source: QueueSource.none,
      positionMs: 300000,
    );
    await pumpEventQueue();
    expect(h.container.read(nowPlayingProvider).error, isNotNull);
    h.repo.playInfoError = null;
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    await radio.stop();
    await pumpEventQueue();
    // The place it was asked to start at is a place to pick up from.
    expect(h.container.playback.parked?.fresh, isFalse);

    await h.container.playback.playEntryAt(0);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(book));
    expect(h.engine.position, const Duration(minutes: 5));
  });

  test('an undo a station overtook before it loaded comes back at its '
      'place', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();
    await _play(h.engine, 6000);
    // A tap replaces it. Its summary is gone by the time the undo asks for
    // it back, so that start waits on a fetch.
    h.container.playback.play([testItem(_b)], source: _album);
    await pumpEventQueue();
    h.container.playback.forgetItems({_a.substring(3)});
    final gate = Completer<void>();
    h.repo.getItemGate = gate;
    h.container.playback.undoReplace();
    await pumpEventQueue();
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    h.repo.getItemGate = null;
    gate.complete();
    await h.container.playback.settled;
    await radio.stop();
    await pumpEventQueue();
    // The undo was to resume at 0:06, so it is offered as a place to pick
    // up from.
    expect(h.container.playback.parked?.fresh, isFalse);

    await h.container.playback.playEntryAt(0);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.position, const Duration(seconds: 6));
    expect(h.engine.playing, isTrue);
  });

  test('a start given a place that a station overtook before it loaded comes '
      'back there', () async {
    final h = _harness();
    final gate = Completer<void>();
    h.repo.getItemGate = gate;
    // A bookmark's, or a handoff's: a position asked for outright.
    final started = h.container.playback.playPids(
      [_a],
      source: QueueSource.none,
      positionMs: 6000,
    );
    await pumpEventQueue();
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    h.repo.getItemGate = null;
    gate.complete();
    await started;
    await radio.stop();
    await pumpEventQueue();
    expect(h.container.playback.parked?.fresh, isFalse);

    await h.container.playback.playEntryAt(0);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.position, const Duration(seconds: 6));
    expect(h.engine.playing, isTrue);
  });

  /// One stored entry, [_a], as a launch finds it.
  QueueState storedA() => QueueState.fromStored(
    StoredQueue(
      entries: const [StoredQueueEntry(queueId: 'q0', pid: _a, sourceRank: 0)],
      currentIndex: 0,
      shuffled: false,
      repeat: 'off',
      sourceKind: 'album',
      sourceLabel: 'Kind of Blue',
      nextQueueId: 1,
      updatedAt: DateTime.utc(2026, 7, 25),
    ),
  );

  test('a launch resume a station overtook before it loaded comes back at '
      'its checkpoint', () async {
    final h = _harness();
    h.repo.playPositions[_a] = 72000;
    final gate = Completer<void>();
    h.repo.getItemGate = gate;
    h.container.playback.restore(storedA(), autoplay: true);
    await pumpEventQueue();
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    h.repo.getItemGate = null;
    gate.complete();
    await h.container.playback.settled;
    await radio.stop();
    await pumpEventQueue();
    // It meant to resume, so it is offered as a place to pick up from.
    expect(h.container.playback.parked?.fresh, isFalse);

    await h.container.playback.playEntryAt(0);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.position, const Duration(seconds: 72));
  });

  test('a launch resume that failed comes back at its checkpoint', () async {
    final h = _harness();
    h.repo.playPositions[_a] = 72000;
    h.engine
      ..failNextLoad = true
      ..loadFault = MediaFault.source;
    h.container.playback.restore(storedA());
    await pumpEventQueue();
    expect(h.container.read(nowPlayingProvider).error, isNotNull);
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    await radio.stop();
    await pumpEventQueue();
    expect(h.container.playback.parked?.fresh, isFalse);

    await h.container.playback.playEntryAt(0);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.position, const Duration(seconds: 72));
  });

  test('a queue standing before playback, overtaken before it loaded, '
      'comes back at its checkpoint', () async {
    final h = _harness();
    h.repo.playPositions[_a] = 72000;
    final gate = Completer<void>();
    h.repo.getItemGate = gate;
    // Put back before playback was built, which starts what it stands on.
    h.container.queue.restore(storedA());
    h.container.read(nowPlayingProvider);
    await pumpEventQueue();
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    h.repo.getItemGate = null;
    gate.complete();
    await h.container.playback.settled;
    await radio.stop();
    await pumpEventQueue();
    expect(h.container.playback.parked?.fresh, isFalse);

    await h.container.playback.playEntryAt(0);
    await pumpEventQueue();
    expect(h.engine.position, const Duration(seconds: 72));
  });

  test('a queue put back paused is still a place to come back to', () async {
    final h = _harness();
    h.repo.playPositions[_a] = 60000;
    h.container.playback.restore(
      QueueState.fromStored(
        StoredQueue(
          entries: const [
            StoredQueueEntry(queueId: 'q0', pid: _a, sourceRank: 0),
          ],
          currentIndex: 0,
          shuffled: false,
          repeat: 'off',
          sourceKind: 'album',
          sourceLabel: 'Kind of Blue',
          nextQueueId: 1,
          updatedAt: DateTime.utc(2026, 7, 25),
        ),
      ),
    );
    await pumpEventQueue();
    expect(h.engine.position, const Duration(seconds: 60));
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    await radio.stop();
    await pumpEventQueue();
    expect(h.container.playback.parked?.fresh, isFalse);

    await h.container.playback.playEntryAt(0);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.position, const Duration(seconds: 60));
  });

  test('a file that would not play stays parked when the queue grows under a '
      'station', () async {
    final h = _harness();
    h.engine
      ..failNextLoad = true
      ..loadFault = MediaFault.source;
    // Put back to wait, with nothing to skip to: the pane stands.
    await h.container.playback.playPids(
      [_a],
      source: QueueSource.none,
      autoplay: false,
    );
    await pumpEventQueue();
    expect(h.container.read(nowPlayingProvider).error, isNotNull);
    final radio = h.container.read(radioPlaybackProvider.notifier);
    await radio.play(
      RadioStation(
        pid: 'st-1',
        name: 'Prancing Pony FM',
        streamUrl: 'https://pony.example/stream',
        createdAt: DateTime.utc(2026, 7, 25),
      ),
    );
    await pumpEventQueue();
    final raised = <ShellMessage>[];
    h.container.listen(shellMessagesProvider, (_, next) {
      if (next != null) raised.add(next);
    });

    // Somewhere to move on to arrives while the station plays.
    h.container.queue.addToEnd([_b]);
    await pumpEventQueue();
    await radio.stop();
    await pumpEventQueue();

    expect(raised, isEmpty, reason: 'nothing skips over a station');
    expect(h.container.read(nowPlayingProvider).entry, isNull);
    expect(h.container.playback.parked?.entry.pid, _a);
    expect(h.container.read(nowPlayingSlotProvider), isA<ParkedSlot>());

    // Taken back, it plays: the press is what says so now.
    await h.container.playback.playEntryAt(h.container.queueState.currentIndex);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.playing, isTrue);
  });

  test(
    'a station that overtakes a paused skip leaves the press playing',
    () async {
      final h = _harness();
      h.engine
        ..failNextLoad = true
        ..loadFault = MediaFault.source;
      final radio = h.container.read(radioPlaybackProvider.notifier);
      // Tuned between the skip and the step it schedules.
      h.container.listen(shellMessagesProvider, (_, next) {
        if (next == null) return;
        scheduleMicrotask(
          () => unawaited(
            radio.play(
              RadioStation(
                pid: 'st-1',
                name: 'Prancing Pony FM',
                streamUrl: 'https://pony.example/stream',
                createdAt: DateTime.utc(2026, 7, 25),
              ),
            ),
          ),
        );
      });
      await h.container.playback.playPids(
        [_a, _b],
        source: QueueSource.none,
        autoplay: false,
      );
      await pumpEventQueue();
      expect(h.container.playback.parked?.entry.pid, _a);
      await radio.stop();
      await pumpEventQueue();

      await h.container.playback.playEntryAt(
        h.container.queueState.currentIndex,
      );
      await pumpEventQueue();
      expect(h.engine.loadedUrl, contains(_a));
      expect(h.engine.playing, isTrue);
    },
  );

  group('engine rate across switches', () {
    test('a station tuned after a 1.5x show broadcasts at 1x', () async {
      final h = _harness(items: [testEpisode(_episode)]);
      h.repo
        ..addSubscription(
          testShow(_showPid),
          settings: const SubscriptionSettings(speed: 1.5),
        )
        ..episodesByShow[_showPid] = [testEpisode(_episode)];
      h.container.playback.play([testEpisode(_episode)], source: _album);
      await pumpEventQueue();
      expect(h.engine.speed, 1.5);

      await h.container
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

      expect(h.engine.speed, 1.0);
      expect(h.engine.playing, isTrue);
    });

    test('a cross-media tap never re-rates the outgoing item', () async {
      final h = _harness(items: [testItem(_a), testEpisode(_episode)]);
      h.repo
        ..addSubscription(
          testShow(_showPid),
          settings: const SubscriptionSettings(speed: 1.5),
        )
        ..episodesByShow[_showPid] = [testEpisode(_episode)];
      h.container.playback.play([testEpisode(_episode)], source: _album);
      await pumpEventQueue();
      expect(h.engine.speed, 1.5);

      // Hold the track's stream resolution open: the show is audible
      // through this whole window and must keep its own rate rather
      // than drop to the track's before the track has any media.
      final gate = Completer<void>();
      h.repo.playInfoGate = gate;
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();
      expect(
        h.engine.speed,
        1.5,
        reason: 'the outgoing show keeps its rate while the track resolves',
      );

      h.repo.playInfoGate = null;
      gate.complete();
      await pumpEventQueue();

      expect(h.engine.loadedUrl, contains(_a));
      expect(h.engine.speed, 1.0);
    });

    test('a 1.5x show still starts at 1.5x', () async {
      final h = _harness(items: [testItem(_a), testEpisode(_episode)]);
      h.repo
        ..addSubscription(
          testShow(_showPid),
          settings: const SubscriptionSettings(speed: 1.5),
        )
        ..episodesByShow[_showPid] = [testEpisode(_episode)];
      // From a 1x track into the show: the relocated rate write still
      // lands before the show becomes audible.
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();
      expect(h.engine.speed, 1.0);

      h.container.playback.play([testEpisode(_episode)], source: _album);
      await pumpEventQueue();

      expect(h.engine.speed, 1.5);
      expect(h.engine.playing, isTrue);
    });
  });

  test('an item start silences the station before it resolves', () async {
    final h = _harness();
    await h.container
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
    expect(h.engine.playing, isTrue);

    // Hold the item's stream resolution open: an item start runs several
    // round trips before its load replaces the source, and this is the
    // window the station used to keep playing through, audibly, under an
    // item face that said the podcast was on.
    final gate = Completer<void>();
    h.repo.playInfoGate = gate;
    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();

    expect(
      h.engine.playing,
      isFalse,
      reason: 'the station goes quiet as the start begins, not when it ends',
    );
    expect(h.container.read(radioPlaybackProvider).station, isNull);

    h.repo.playInfoGate = null;
    gate.complete();
    await pumpEventQueue();

    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.playing, isTrue);
  });

  test('an empty-queue start racing a tune loses to the station', () async {
    final h = _harness();
    // A pid-only start with its resolution held open: the window before
    // any session exists, which the hand-over's session guard used to
    // skip entirely - the parked start woke unsuperseded and loaded its
    // item over the station that had just won the engine.
    final gate = Completer<void>();
    h.repo.getItemGate = gate;
    final started = h.container.playback.playPids([
      _a,
    ], source: QueueSource.none);
    await pumpEventQueue();

    await h.container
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
    expect(h.engine.playing, isTrue);

    h.repo.getItemGate = null;
    gate.complete();
    await started;
    await pumpEventQueue();

    expect(
      h.engine.loadedUrl,
      contains('/media/radio/'),
      reason: 'the parked start must not load its item over the station',
    );
    expect(h.engine.playing, isTrue);
    expect(h.container.read(nowPlayingProvider).session, isNull);
    expect(h.container.read(currentSessionRegistryProvider).current, isNull);
    expect(h.container.read(radioPlaybackProvider).station, isNotNull);
  });

  test(
    'a tune landing in the boundary window never adopts the crossing',
    () async {
      final h = _harness();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 190000);
      expect(h.engine.preloadedUrl, contains(_b));

      // Cross the boundary and land a tune before the boundary event is
      // dispatched: the crossing's adopt has no media load of its own, so
      // a session built here would run its checkpoint timer against the
      // station's stream and write the crossed-into item's pid at the
      // station's position.
      h.engine.advance(const Duration(milliseconds: _trackMs));
      final tune = h.container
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
      await tune;
      await pumpEventQueue();

      expect(h.engine.loadedUrl, contains('/media/radio/'));
      expect(h.engine.playing, isTrue);
      expect(h.container.read(nowPlayingProvider).session, isNull);
      expect(h.container.read(currentSessionRegistryProvider).current, isNull);
      expect(h.repo.putPlayStateCalls.where((c) => c.pid == _b), isEmpty);
    },
  );

  test(
    'a start that dies before its session leaves the radio silent',
    () async {
      final h = _harness();
      await h.container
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
      expect(h.engine.playing, isTrue);

      // A pid the server does not know (a routed queue, a restored one):
      // the resolve throws before any session exists, so no session
      // teardown will ever run. The engine has to be silent already, or
      // the station plays forever under the error pane.
      await h.container.playback.playPids([
        'tr-01JZX5N8QW3F4V9T2B7KDGONE01',
      ], source: QueueSource.none);
      await pumpEventQueue();

      expect(h.engine.playing, isFalse);
      expect(h.container.read(nowPlayingProvider).error, isNotNull);
      expect(h.container.read(radioPlaybackProvider).station, isNull);
    },
  );

  test('previous at the front leaves a paused queue paused', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();
    await _play(h.engine, 4000);
    await h.engine.pause();
    await pumpEventQueue();

    // A skip is not a play command: it puts the entry back at its
    // start, it does not start it.
    expect(await h.container.playback.previous(), isTrue);
    await pumpEventQueue();
    expect(h.engine.position, Duration.zero);
    expect(h.engine.playing, isFalse);
  });

  group('a track trimmed while it plays', () {
    /// Plays [_a] from [media] up to [atMs] of its file, and trims it to [to],
    /// from [from] where it was trimmed before, to go on [landsMs] into that.
    Future<
      ({ProviderContainer container, FakeRepository repo, FakeEngine engine})
    >
    trimmed(
      String media, {
      required int atMs,
      required (int, int)? to,
      required int landsMs,
      (int, int)? from,
      bool paused = false,
    }) async {
      final cut = media == 'a stream the server cuts';
      final h = _harness(
        items: [
          testItem(_a, span: from),
          testItem(_b),
        ],
        downloads: media == 'its download'
            ? FakeDownloads(
                local: {
                  _a: testLocal(
                    '/downloads/a.mp3',
                    durationMs: _trackMs,
                    spanStartMs: from?.$1,
                    spanEndMs: from?.$2,
                  ),
                },
              )
            : null,
      );
      if (cut) h.repo.transcodedPids.add(_a);
      // A cut stream is as long as what is left of its stretch.
      void length((int, int)? span, {int lessMs = 0}) {
        if (!cut) return;
        final lasts = span == null ? _trackMs : span.$2 - span.$1;
        h.engine.mediaDuration = Duration(milliseconds: lasts - lessMs);
      }

      length(from);
      trimOnServer(h.repo, _a, from, cut: cut);
      h.container.playback.play(h.repo.libraryItems.toList(), source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, atMs - (from?.$1 ?? 0));
      if (paused) {
        h.container.playback.togglePlayback();
        await pumpEventQueue();
      }
      length(to, lessMs: landsMs);
      trimOnServer(h.repo, _a, to, cut: cut);
      await h.container.read(queueRecheckProvider).redraw();
      await pumpEventQueue();
      return h;
    }

    for (final media in [
      'its file',
      'a stream the server cuts',
      'its download',
    ]) {
      for (final (where, atMs, from, to, landsMs) in [
        ('inside what is left', 60000, null, (12000, 200000), 48000),
        ('before the new start', 5000, null, (12000, 200000), 0),
        ('past the new end', 205000, null, (12000, 200000), 187000),
        ('at the new end', 200000, null, (12000, 200000), 187000),
        ('and trimmed again', 60000, (12000, 200000), (30000, 90000), 30000),
        ('and whole again', 60000, (12000, 200000), null, 60000),
      ]) {
        for (final paused in [false, true]) {
          test('goes on in the new stretch of $media, '
              '${paused ? 'paused' : 'playing'} $where', () async {
            final h = await trimmed(
              media,
              atMs: atMs,
              from: from,
              to: to,
              landsMs: landsMs,
              paused: paused,
            );
            final now = h.container.read(nowPlayingProvider);
            final session = now.session!;
            final lasts = to == null ? _trackMs : to.$2 - to.$1;

            expect(session.displayPosition.inMilliseconds, landsMs);
            expect(h.engine.playing, !paused);
            expect(now.item?.durationMs, lasts);
            expect(session.item.durationMs, lasts);
            expect(session.mediaDuration.inMilliseconds, lasts);
            if (media == 'a stream the server cuts') {
              expect(h.engine.loadedClipStart, isNull);
              expect(h.repo.playInfoCalls.lastWhere((c) => c.pid == _a), (
                pid: _a,
                positionMs: landsMs > 0 ? landsMs : null,
              ));
            } else {
              expect(
                (
                  h.engine.loadedClipStart?.inMilliseconds,
                  h.engine.loadedClipEnd?.inMilliseconds,
                ),
                (to?.$1, to?.$2),
              );
            }
            if (media == 'its download') {
              expect(h.engine.loadedUrl, contains('/downloads/a.mp3'));
              expect(h.repo.playInfoCalls.where((c) => c.pid == _a), isEmpty);
            }

            // Its end is the new one, and one listen heard all of it.
            if (paused) h.container.playback.togglePlayback();
            h.engine.advance(const Duration(seconds: 1));
            await pumpEventQueue();
            h.engine.advance(Duration(milliseconds: lasts - landsMs));
            await pumpEventQueue();
            expect(h.container.read(nowPlayingProvider).entry?.pid, _b);
            expect(h.repo.reportedSessions.map((l) => (l.pid, l.finished)), [
              // The last second on its own is no listen.
              if (lasts - landsMs > 1000) (_a, true),
            ]);
          });
        }
      }
    }

    test('plays on as it is where its new media is refused, and is asked '
        'for again', () async {
      final h = _harness();
      h.repo.transcodedPids.add(_a);
      h.container.playback.play(h.repo.libraryItems.toList(), source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 60000);
      trimOnServer(h.repo, _a, (12000, 200000), cut: true);
      h.repo.playInfoFailures.add(
        const WaxDeckApiException(
          code: 'transcode-limited',
          message: 'busy',
          statusCode: 429,
        ),
      );
      final recheck = h.container.read(queueRecheckProvider);
      await recheck.redraw();
      await pumpEventQueue();

      var now = h.container.read(nowPlayingProvider);
      expect(now.error, isNull);
      expect(now.session!.displayPosition.inMilliseconds, 60000);
      expect(h.engine.loadedUrls, hasLength(1));
      expect(h.engine.playing, isTrue);

      h.engine.mediaDuration = const Duration(milliseconds: 188000);
      await recheck.redraw();
      await pumpEventQueue();
      now = h.container.read(nowPlayingProvider);
      expect(now.session!.displayPosition.inMilliseconds, 48000);
      expect(h.engine.playing, isTrue);
    });

    test('stands at its new start once it has ended, and a play is of the '
        'new stretch', () async {
      final h = _harness(items: [testItem(_a)]);
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 60000);
      await _play(h.engine, 2000);
      await _runOut(h.engine);
      expect(h.engine.processingState, EngineProcessingState.completed);

      trimOnServer(h.repo, _a, (12000, 200000));
      await h.container.read(queueRecheckProvider).redraw();
      await pumpEventQueue();
      expect(h.engine.playing, isFalse);
      expect(
        h.container.read(nowPlayingProvider).session!.displayPosition,
        Duration.zero,
      );

      h.container.playback.togglePlayback();
      await pumpEventQueue();
      expect(h.engine.playing, isTrue);
      expect(h.engine.loadedClipStart, const Duration(seconds: 12));
      await _play(h.engine, 2000);
      h.engine.advance(const Duration(milliseconds: 188000));
      await pumpEventQueue();
      expect(h.repo.reportedSessions.map((l) => l.finished), [true, true]);
    });

    test('keeps its place by the new stretch, where it is long enough to keep '
        'one', () async {
      const mixMs = 3600000;
      final h = _harness(
        items: [testItem(_a, durationMs: mixMs)],
        engine: FakeEngine(mediaDuration: const Duration(milliseconds: mixMs)),
      );
      trimOnServer(h.repo, _a, null, fileMs: mixMs);
      h.container.playback.play(h.repo.libraryItems.toList(), source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 600000);
      trimOnServer(h.repo, _a, (60000, 3000000), fileMs: mixMs);
      await h.container.read(queueRecheckProvider).redraw();
      await pumpEventQueue();

      expect(h.repo.playPositions[_a], 540000);
    });

    test('by the time its stream was asked for is left as it plays', () async {
      // Trimmed on another device a moment before: the stream is of the new
      // stretch, the list it was played from is not.
      final h = _harness();
      h.repo.transcodedPids.add(_a);
      h.engine.mediaDuration = const Duration(milliseconds: 188000);
      final stale = h.repo.libraryItems.toList();
      trimOnServer(h.repo, _a, (12000, 200000), cut: true);
      h.container.playback.play(stale, source: _album);
      await pumpEventQueue();
      await _skipTo(h.engine, 60000);
      await h.container.read(queueRecheckProvider).redraw();
      await pumpEventQueue();

      expect(h.engine.loadedUrls, hasLength(1));
      expect(h.engine.position, const Duration(seconds: 60));
    });

    for (final (what, cut, was, now) in [
      ('a stream the server cuts', true, null, (12000, 200000)),
      ('its file, whole again', false, (60000, 200000), null),
    ]) {
      test('by the time $what was asked for is trimmed again from where it '
          'really is', () async {
        final h = _harness(
          items: [
            testItem(_a, span: was),
            testItem(_b),
          ],
        );
        if (cut) h.repo.transcodedPids.add(_a);
        final stale = h.repo.libraryItems.toList();
        trimOnServer(h.repo, _a, now, cut: cut);
        if (cut) {
          h.engine.mediaDuration = const Duration(milliseconds: 188000);
        }
        h.container.playback.play(stale, source: _album);
        await pumpEventQueue();
        await _skipTo(h.engine, 50000);
        final recheck = h.container.read(queueRecheckProvider);
        await recheck.redraw();
        await pumpEventQueue();
        final inFile = 50000 + (now?.$1 ?? 0);
        final session = h.container.read(nowPlayingProvider).session!;
        expect(
          (session.item.spanStartMs ?? 0) +
              session.displayPosition.inMilliseconds,
          inFile,
          reason: 'the place the editor takes',
        );

        h.engine.mediaDuration = Duration(
          milliseconds: cut ? 180000 - (inFile - 20000) : _trackMs,
        );
        trimOnServer(h.repo, _a, (20000, 200000), cut: cut);
        await recheck.redraw();
        await pumpEventQueue();
        expect(session.displayPosition.inMilliseconds, inFile - 20000);
      });
    }

    test(
      'twice before this device heard of either goes on where it is',
      () async {
        final h = _harness(items: [testItem(_a, span: (60000, 200000))]);
        final stale = h.repo.libraryItems.toList();
        trimOnServer(h.repo, _a, null);
        h.container.playback.play(stale, source: _album);
        await pumpEventQueue();
        await _skipTo(h.engine, 50000);
        trimOnServer(h.repo, _a, (20000, 200000));
        await h.container.read(queueRecheckProvider).redraw();
        await pumpEventQueue();
        expect(
          h.container.read(nowPlayingProvider).session!.displayPosition,
          const Duration(seconds: 30),
        );
      },
    );

    test('and made an audiobook keeps the clock it plays by', () async {
      final h = _harness(items: [testItem(_a, span: (60000, 200000))]);
      trimOnServer(h.repo, _a, (60000, 200000));
      h.container.playback.play(h.repo.libraryItems.toList(), source: _album);
      await pumpEventQueue();
      await h.container.playback.followWindows({
        ulidOf(_a): ItemSummary(
          pid: 'bk-${ulidOf(_a)}',
          mediaType: MediaType.audiobook,
          title: 'A book now',
          durationMs: _trackMs,
        ),
      });
      expect(
        h.container.read(nowPlayingProvider).session!.item.spanStartMs,
        60000,
      );
    });

    for (final drawn in [true, false]) {
      test('has its waveform asked for again, '
          '${drawn ? 'drawn' : 'the player closed'}', () async {
        final h = _harness();
        h.container.playback.play(h.repo.libraryItems.toList(), source: _album);
        await pumpEventQueue();
        var bar = h.container.listen(waveformProvider(_a), (_, _) {});
        await pumpEventQueue();
        // Held for as long as the track plays, whether or not a bar draws it.
        if (!drawn) bar.close();
        await pumpEventQueue();
        trimOnServer(h.repo, _a, (12000, 200000));
        await h.container.read(queueRecheckProvider).redraw();
        await pumpEventQueue();
        if (!drawn) bar = h.container.listen(waveformProvider(_a), (_, _) {});
        await pumpEventQueue();
        bar.close();

        expect(h.repo.waveformCalls, [_a, _a]);
      });
    }
  });

  for (final (music, transitions) in [
    ('gapless', kGaplessMusic),
    ('crossfaded', const Transitions(music: MusicTransition.crossfade)),
  ]) {
    for (final copied in [false, true]) {
      test('a track trimmed as it waits to follow $music plays its new '
          'stretch${copied ? ' of its download' : ''}', () async {
        final downloads = FakeDownloads(
          local: {
            if (copied)
              _b: testLocal('/downloads/b.flac', durationMs: _trackMs),
          },
        );
        final h = _harness(downloads: downloads, transitions: transitions);
        h.container.playback.play(h.repo.libraryItems.toList(), source: _album);
        await pumpEventQueue();
        await _skipTo(h.engine, 190000);
        expect(h.engine.preloadedUrl, isNotNull);
        expect(h.engine.preloadedClipStart, isNull);

        trimOnServer(h.repo, _b, (12000, 200000));
        if (copied) {
          downloads.byPid[_b] = testLocal(
            '/downloads/b.flac',
            durationMs: _trackMs,
            spanStartMs: 12000,
            spanEndMs: 200000,
          );
        }
        await h.container.read(queueRecheckProvider).redraw();
        await pumpEventQueue();

        expect(
          h.engine.loadedUrls,
          hasLength(1),
          reason: 'what plays is not touched',
        );
        expect(h.engine.preloadedClipStart, const Duration(seconds: 12));
        expect(h.engine.preloadedClipEnd, const Duration(seconds: 200));
      });
    }
  }

  test('a track that fails as it is crossed into is passed over, as one '
      'that will not load is', () async {
    final h = _harness();
    h.container.playback.play(h.repo.libraryItems.toList(), source: _album);
    await pumpEventQueue();
    await _skipTo(h.engine, 190000);
    expect(h.engine.preloadedUrl, contains(_b));
    // ExoPlayer opens a file in its list early and says that it cannot play
    // it as the one before ends.
    final failed = h.engine.itemBoundary.first.then((_) {
      h.engine
        ..failNextLoad = true
        ..loadFault = MediaFault.source
        ..failPlayback(fault: MediaFault.source);
    });
    h.engine.advance(const Duration(milliseconds: _trackMs - 190000));
    await failed;
    await pumpEventQueue();
    await pumpEventQueue();

    expect(h.container.read(nowPlayingProvider).entry?.pid, _c);
    expect(h.engine.playing, isTrue);
  });

  test('a skip while radio has the engine does nothing', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();

    await h.container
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

    // A head unit or a controller pressing next: there is no queue
    // playing to step, and stepping would take the engine back from
    // the station.
    expect(await h.container.playback.next(), isFalse);
    expect(await h.container.playback.previous(), isFalse);
    await pumpEventQueue();

    expect(h.container.queueState.currentPid, _a);
    expect(h.engine.loadedUrl, contains('/media/radio/'));
  });

  group('the server out of reach', () {
    const offline = WaxDeckApiException(
      code: 'transport-unreachable',
      message: 'offline',
    );

    test(
      'a start that fails offline says so and offers to try again',
      () async {
        final h = _harness(
          extra: [signedInAccountProvider.overrideWithValue('us-1')],
        );
        h.container.read(liveLinkProvider.notifier).report(connected: false);
        h.repo.playInfoError = offline;
        h.container.playback;
        h.container.queue.playNow([_a, _b], source: _album);
        await pumpEventQueue();
        await pumpEventQueue();
        expect(reportedOnBell(h.container), [
          '${_l10n.playerOfflineStart}\n${testItem(_a).title}',
        ]);

        final message = h.container.read(shellMessagesProvider);
        expect(message?.resolve(_l10n), _l10n.playerOfflineStart);
        expect(message?.actionLabelIn(_l10n), _l10n.commonRetry);
        expect(h.container.queueState.currentPid, _a, reason: 'never a skip');

        h.repo.playInfoError = null;
        h.container.queue.clear();
        await pumpEventQueue();
      },
    );

    test(
      'a start that failed offline plays once the connection is back, and is '
      'no news then',
      () async {
        final h = _harness(
          extra: [signedInAccountProvider.overrideWithValue('us-1')],
        );
        final link = h.container.read(liveLinkProvider.notifier)
          ..report(connected: false);
        h.repo.playInfoError = offline;
        h.container.playback;
        h.container.queue.playNow([_a, _b], source: _album);
        await pumpEventQueue();
        await pumpEventQueue();
        expect(h.container.read(nowPlayingProvider).error, isNotNull);
        expect(reportedOnBell(h.container), hasLength(1));

        h.repo.playInfoError = null;
        link.report(connected: true);
        await pumpEventQueue();
        await pumpEventQueue();
        expect(reportedOnBell(h.container), isEmpty);

        final now = h.container.read(nowPlayingProvider);
        expect(now.error, isNull);
        expect(now.session, isNotNull);
        expect(h.engine.playing, isTrue);

        h.container.queue.clear();
        await pumpEventQueue();
      },
    );

    for (final (how, end)
        in <(String, Future<void> Function(ProviderContainer container))>[
          (
            'another start',
            (container) async => container.queue.playNow([_c], source: _album),
          ),
          (
            'a pause from outside',
            (container) => container.playback.transportPause(),
          ),
          (
            'a station',
            (container) =>
                container.read(radioPlaybackProvider.notifier).play(_station()),
          ),
          ('the queue emptied', (container) async => container.queue.clear()),
        ]) {
      test('the promise to play on once the connection is back goes with '
          '$how, and a plain failure stays', () async {
        for (final down in [true, false]) {
          final h = _harness(
            extra: [signedInAccountProvider.overrideWithValue('us-1')],
          );
          // Not known down, it promises nothing.
          if (down) {
            h.container
                .read(liveLinkProvider.notifier)
                .report(connected: false);
          }
          h.repo.playInfoError = offline;
          h.container.playback;
          h.container.queue.playNow([_a, _b], source: _album);
          await pumpEventQueue();
          await pumpEventQueue();
          final failed = _l10n.playerCouldNotStart(testItem(_a).title);
          expect(reportedOnBell(h.container), [
            down
                ? '${_l10n.playerOfflineStart}\n${testItem(_a).title}'
                : failed,
          ]);

          h.repo.playInfoError = null;
          await end(h.container);
          await pumpEventQueue();
          await pumpEventQueue();
          expect(reportedOnBell(h.container), down ? isEmpty : [failed]);

          await h.container.read(radioPlaybackProvider.notifier).stop();
          h.container.queue.clear();
          await pumpEventQueue();
        }
      });
    }

    test('what would not start is kept through another item, until it '
        'plays', () async {
      final h = _harness(
        extra: [signedInAccountProvider.overrideWithValue('us-1')],
      );
      h.repo.playInfoError = offline;
      h.container.playback;
      h.container.queue.playNow([_a], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      final failed = _l10n.playerCouldNotStart(testItem(_a).title);
      expect(reportedOnBell(h.container), [failed]);
      expect(h.container.read(unseenNotificationsProvider), 1);

      h.repo.playInfoError = null;
      h.container.queue.playNow([_b], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).session, isNotNull);
      expect(reportedOnBell(h.container), [failed]);

      h.container.queue.playNow([_a], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(reportedOnBell(h.container), isEmpty);

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a track that drops while it plays offline plays on once the '
        'connection is back', () async {
      // The lift, the tunnel: the stream breaks mid-track and the mint
      // that would recover it cannot reach the server.
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier);
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.engine.playing, isTrue);
      await _play(h.engine, 120000);

      link.report(connected: false);
      h.repo.playInfoError = offline;
      h.engine.failPlayback();
      await pumpEventQueue();
      await pumpEventQueue();
      expect(
        h.container.read(shellMessagesProvider)?.resolve(_l10n),
        _l10n.playerOfflineStart,
      );

      h.repo.playInfoError = null;
      link.report(connected: true);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.engine.playing, isTrue);
      expect(h.container.queueState.currentPid, _a);
      expect(
        h.engine.position,
        greaterThanOrEqualTo(const Duration(milliseconds: 118000)),
        reason: 'it plays on from where it dropped, not from the top',
      );

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a book whose next part cannot be reached offline plays on into '
        'it once the connection is back', () async {
      const book = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK07';
      final h = _harness(
        items: [
          const ItemSummary(
            pid: book,
            mediaType: MediaType.audiobook,
            title: 'Two Parts',
            durationMs: 1200000,
          ),
        ],
      );
      h.repo.books[book] = testBook(book, durationMs: 1200000, partCount: 2);
      h.engine.mediaDuration = const Duration(milliseconds: 600000);
      final link = h.container.read(liveLinkProvider.notifier);
      await h.container.playback.playPids(
        [book],
        source: _album,
        positionMs: 60000,
      );
      await pumpEventQueue();
      await pumpEventQueue();
      // Short of where the next part is prepared, so it is loaded.
      await _skipTo(h.engine, 560000);
      await pumpEventQueue();

      link.report(connected: false);
      h.repo.playInfoError = offline;
      h.engine.advance(const Duration(seconds: 40));
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).error, isNotNull);

      h.repo.playInfoError = null;
      link.report(connected: true);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.engine.playing, isTrue);
      expect(
        h.repo.playInfoCalls.last.positionMs,
        600000,
        reason: 'the head of the part it was rolling into, not the start',
      );

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a failure the link never went down for starts nothing on a much '
        'later reconnect', () async {
      final clock = _Clock();
      final h = _harness(clock: clock.call);
      final link = h.container.read(liveLinkProvider.notifier)
        ..report(connected: true);
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.engine.playing, isTrue, reason: 'precondition: it plays');
      h.repo.playInfoError = offline;
      h.engine.failPlayback();
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).error, isNotNull);
      h.repo.playInfoError = null;

      // Long after, the link blinks: a network change, a socket the OS
      // closed while the app slept.
      clock.advance(const Duration(minutes: 5));
      link.report(connected: false);
      await pumpEventQueue();
      link.report(connected: true);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.engine.playing, isFalse);

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a failure the link goes down for soon after still plays on once '
        'it is back', () async {
      // The stream usually breaks before the socket says so.
      final clock = _Clock();
      final h = _harness(clock: clock.call);
      final link = h.container.read(liveLinkProvider.notifier)
        ..report(connected: true);
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.engine.playing, isTrue, reason: 'precondition: it plays');
      h.repo.playInfoError = offline;
      h.engine.failPlayback();
      await pumpEventQueue();
      await pumpEventQueue();

      clock.advance(const Duration(seconds: 5));
      link.report(connected: false);
      await pumpEventQueue();
      clock.advance(const Duration(minutes: 10));
      h.repo.playInfoError = null;
      link.report(connected: true);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.engine.playing, isTrue);

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a part whose media fails to load keeps the place the book stood, '
        'for its checkpoint and its retry', () async {
      const book = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK08';
      final h = _harness(
        items: [
          const ItemSummary(
            pid: book,
            mediaType: MediaType.audiobook,
            title: 'Two Parts',
            durationMs: 1200000,
          ),
        ],
      );
      h.repo.books[book] = testBook(book, durationMs: 1200000, partCount: 2);
      h.engine.mediaDuration = const Duration(milliseconds: 600000);
      await h.container.playback.playPids(
        [book],
        source: _album,
        positionMs: 60000,
      );
      await pumpEventQueue();
      await pumpEventQueue();
      // Short of where the next part is prepared, so it is loaded.
      await _skipTo(h.engine, 560000);
      await pumpEventQueue();

      // Part two's mint answers, and its media fails both loads the way a
      // real engine fails one: the outgoing part already stopped, and the
      // position read afterwards is the incoming part's start.
      h.engine
        ..failEveryLoad = true
        ..loadFault = MediaFault.transport;
      h.engine.advance(const Duration(seconds: 40));
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).error, isNotNull);
      expect(h.repo.putPlayStateCalls.last.positionMs, 600000);

      h.engine.failEveryLoad = false;
      h.container.playback.resume();
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.repo.playInfoCalls.last.positionMs, 600000);

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a file that will not play is not tried again on reconnect', () async {
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier);
      h.engine
        ..failEveryLoad = true
        ..loadFault = MediaFault.source;
      h.container.playback;
      h.container.queue.playNow([_a], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      final loads = h.engine.loadedUrls.length;

      link.report(connected: false);
      await pumpEventQueue();
      link.report(connected: true);
      await pumpEventQueue();
      expect(h.engine.loadedUrls, hasLength(loads));

      h.engine.failEveryLoad = false;
      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a listen that could not be reported is sent when the server is '
        'back', () async {
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier)
        ..report(connected: true);
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 6000);

      h.repo.reportError = offline;
      link.report(connected: false);
      h.container.queue.clear();
      await pumpEventQueue();
      expect(h.repo.reportedSessions, isEmpty);

      h.repo.reportError = null;
      link.report(connected: true);
      await pumpEventQueue();
      expect(h.repo.reportedSessions.single.pid, _a);
    });

    test('a start that failed for want of the server before the link first '
        'answered plays when it does', () async {
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier);
      h.repo.playInfoError = offline;
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).error, isNotNull);
      expect(
        h.container.read(shellMessagesProvider)?.resolve(_l10n),
        _l10n.playerCouldNotStart(testItem(_a).title),
        reason: 'nothing has said the link is down',
      );

      h.repo.playInfoError = null;
      link.report(connected: true);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).error, isNull);
      expect(h.engine.playing, isTrue);

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a listen that could not be reported before the link first '
        'answered is sent when it does', () async {
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier);
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 6000);

      h.repo.reportError = offline;
      h.container.queue.clear();
      await pumpEventQueue();
      expect(h.repo.reportedSessions, isEmpty);

      h.repo.reportError = null;
      link.report(connected: true);
      await pumpEventQueue();
      expect(h.repo.reportedSessions.single.pid, _a);
    });

    test('the link\'s first answer, with nothing failed and nothing held, '
        'starts nothing and reports nothing', () async {
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier);
      h.container.playback;
      await pumpEventQueue();

      link.report(connected: true);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.repo.playInfoCalls, isEmpty);
      expect(h.repo.reportedSessions, isEmpty);
      expect(h.engine.loadedUrl, isNull);
      expect(h.engine.playing, isFalse);
    });

    test('a start that failed before the link first answered, which reads '
        'down only long after, still plays when it is back', () async {
      final clock = _Clock();
      final h = _harness(clock: clock.call);
      final link = h.container.read(liveLinkProvider.notifier);
      h.repo.playInfoError = offline;
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).error, isNotNull);

      clock.advance(const Duration(minutes: 5));
      link.report(connected: false);
      await pumpEventQueue();
      clock.advance(const Duration(minutes: 5));
      h.repo.playInfoError = null;
      link.report(connected: true);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).error, isNull);
      expect(h.engine.playing, isTrue);

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a start that failed before the link first answered says offline '
        'once the link reads down, in place of the offer standing', () async {
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier);
      final raised = _raisedOn(h.container);
      h.repo.playInfoError = offline;
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(raised, [_l10n.playerCouldNotStart(testItem(_a).title)]);

      link.report(connected: false);
      await pumpEventQueue();
      expect(raised, [
        _l10n.playerCouldNotStart(testItem(_a).title),
        _l10n.playerOfflineStart,
      ]);
      final message = h.container.read(shellMessagesProvider);
      expect(message?.channel, ShellChannel.startRetry);
      expect(message?.actionLabelIn(_l10n), _l10n.commonRetry);

      h.repo.playInfoError = null;
      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a start said offline as it failed is not said again when the link '
        'is lost and found down again', () async {
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier)
        ..report(connected: false);
      final raised = _raisedOn(h.container);
      h.repo.playInfoError = offline;
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(raised, [_l10n.playerOfflineStart]);

      link.forget();
      await pumpEventQueue();
      link.report(connected: false);
      await pumpEventQueue();
      expect(raised, [_l10n.playerOfflineStart]);

      h.repo.playInfoError = null;
      h.container.queue.clear();
      await pumpEventQueue();
    });

    /// A stream that breaks with the link up, which reads down [wait]
    /// later: what the shell was asked for.
    Future<List<String>> brokeThenDown(Duration wait) async {
      final clock = _Clock();
      final h = _harness(clock: clock.call);
      final link = h.container.read(liveLinkProvider.notifier)
        ..report(connected: true);
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.engine.playing, isTrue, reason: 'precondition: it plays');
      final raised = _raisedOn(h.container);
      h.repo.playInfoError = offline;
      h.engine.failPlayback();
      await pumpEventQueue();
      await pumpEventQueue();

      clock.advance(wait);
      link.report(connected: false);
      await pumpEventQueue();

      h.repo.playInfoError = null;
      h.container.queue.clear();
      await pumpEventQueue();
      return raised;
    }

    test('a failure the link goes down for soon after is then said to '
        'continue by itself', () async {
      expect(await brokeThenDown(const Duration(seconds: 5)), [
        _l10n.playerCouldNotContinue(testItem(_a).title),
        _l10n.playerOfflineStart,
      ]);
    });

    test('a failure the link goes down for long after is not said to '
        'continue', () async {
      expect(await brokeThenDown(const Duration(minutes: 5)), [
        _l10n.playerCouldNotContinue(testItem(_a).title),
      ]);
    });

    test('a failure the link then stops answering for, and is not known '
        'down, is not said to be offline', () async {
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier)
        ..report(connected: true);
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.engine.playing, isTrue, reason: 'precondition: it plays');
      final raised = _raisedOn(h.container);
      h.repo.playInfoError = offline;
      h.engine.failPlayback();
      await pumpEventQueue();
      await pumpEventQueue();
      expect(raised, hasLength(1));

      link.forget();
      await pumpEventQueue();
      expect(raised, hasLength(1));

      h.repo.playInfoError = null;
      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a start that failed before the link first answered, then a pause '
        'from outside: the link reading down says nothing more, and its '
        'return starts nothing', () async {
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier);
      final raised = _raisedOn(h.container);
      h.repo.playInfoError = offline;
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(raised, hasLength(1));
      await h.container.playback.transportPause();
      final asked = h.repo.playInfoCalls.length;

      h.repo.playInfoError = null;
      link.report(connected: false);
      await pumpEventQueue();
      expect(raised, hasLength(1));
      link.report(connected: true);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.repo.playInfoCalls, hasLength(asked));
      expect(h.engine.playing, isFalse);

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a start that failed before the link first answered, then a '
        'station: the link\'s first answer leaves the engine to the '
        'station', () async {
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier);
      h.repo.playInfoError = offline;
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).error, isNotNull);
      final radio = h.container.read(radioPlaybackProvider.notifier);
      await radio.play(_station());
      await pumpEventQueue();
      expect(h.engine.loadedUrl, contains('/media/radio/'));
      final asked = h.repo.playInfoCalls.length;

      h.repo.playInfoError = null;
      link.report(connected: true);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.repo.playInfoCalls, hasLength(asked));
      expect(h.engine.loadedUrl, contains('/media/radio/'));

      await radio.stop();
      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a start the server refused before the link first answered is not '
        'said to continue when the link reads down, and its return starts '
        'nothing', () async {
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier);
      final raised = _raisedOn(h.container);
      h.repo.playInfoError = const WaxDeckApiException(
        code: 'not-found',
        message: 'no such item',
        statusCode: 404,
      );
      h.container.playback;
      h.container.queue.playNow([_a], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(raised, [_l10n.playerCouldNotStart(testItem(_a).title)]);
      final asked = h.repo.playInfoCalls.length;

      h.repo.playInfoError = null;
      link.report(connected: false);
      await pumpEventQueue();
      expect(raised, hasLength(1));
      link.report(connected: true);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.repo.playInfoCalls, hasLength(asked));
      expect(h.engine.playing, isFalse);

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a paused start that failed offline waits for a press', () async {
      // Put back to wait (a queue restored at launch): the connection
      // coming back must not start it out loud.
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier)
        ..report(connected: false);
      h.repo.playInfoError = offline;
      h.container.playback.restore(
        QueueState.fromStored(
          StoredQueue(
            entries: const [
              StoredQueueEntry(queueId: 'q0', pid: _a, sourceRank: 0),
            ],
            currentIndex: 0,
            shuffled: false,
            repeat: 'off',
            sourceKind: 'album',
            sourceLabel: 'Kind of Blue',
            nextQueueId: 1,
            updatedAt: DateTime.utc(2026, 7, 25),
          ),
        ),
      );
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).error, isNotNull);
      expect(
        h.container.read(shellMessagesProvider)?.resolve(_l10n),
        _l10n.playerCouldNotStart(testItem(_a).title),
        reason: 'it will not continue by itself, so it does not say so',
      );

      h.repo.playInfoError = null;
      link.report(connected: true);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.engine.playing, isFalse);
      expect(h.container.read(nowPlayingProvider).session, isNull);

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a listen refused at sign-out is never sent later', () async {
      final h = _harness();
      final link = h.container.read(liveLinkProvider.notifier)
        ..report(connected: true);
      h.container.playback;
      h.container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 6000);

      h.repo.reportError = const WaxDeckApiException(
        code: 'unauthenticated',
        message: 'signed out',
        statusCode: 401,
      );
      h.container.queue.clear();
      await pumpEventQueue();
      h.repo.reportError = null;
      link.report(connected: false);
      await pumpEventQueue();
      link.report(connected: true);
      await pumpEventQueue();
      expect(h.repo.reportedSessions, isEmpty);
    });

    test('a held listen is never sent as another account\'s', () async {
      final repo = FakeRepository(items: [testItem(_a), testItem(_b)]);
      final engine = FakeEngine(
        mediaDuration: const Duration(milliseconds: _trackMs),
      );
      final container = appContainer(
        repo: repo,
        engine: engine,
        extra: [
          signedInAccountProvider.overrideWith((ref) => ref.watch(_account)),
        ],
      );
      final link = container.read(liveLinkProvider.notifier)
        ..report(connected: true);
      container.playback;
      container.queue.playNow([_a, _b], source: _album);
      await pumpEventQueue();
      await _play(engine, 6000);

      repo.reportError = offline;
      container.queue.clear();
      await pumpEventQueue();
      expect(repo.reportedSessions, isEmpty);

      container.read(_account.notifier).set('us-2');
      repo.reportError = null;
      link.report(connected: false);
      await pumpEventQueue();
      link.report(connected: true);
      await pumpEventQueue();
      expect(repo.reportedSessions, isEmpty);
    });

    test(
      'a held listen rides along with the next one that gets through',
      () async {
        final h = _harness();
        h.container.playback;
        h.container.queue.playNow([_a, _b, _c], source: _album);
        await pumpEventQueue();
        await _play(h.engine, 6000);

        h.repo.reportError = offline;
        await h.container.playback.next();
        await pumpEventQueue();
        expect(h.repo.reportedSessions, isEmpty);

        h.repo.reportError = null;
        await _play(h.engine, 6000);
        await h.container.playback.next();
        await pumpEventQueue();
        expect(
          h.repo.reportedSessions.map((s) => s.pid),
          containsAll([_a, _b]),
        );

        h.container.queue.clear();
        await pumpEventQueue();
      },
    );
  });

  group('an unplayable file', () {
    test('is skipped past rather than stopping the queue', () async {
      final h = _harness();
      // Read so the controller exists to follow the queue; nothing
      // plays until something is watching.
      h.container.playback;
      h.container.queue.playNow([_a, _b, _c], source: _album);
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).session, isNotNull);

      // The next load throws the way media that will not open throws.
      // The queue behind it is fine, and stopping there is what left a
      // whole album dead behind one bad rip.
      h.engine.failNextLoad = true;
      await h.container.playback.next();
      await pumpEventQueue();
      await pumpEventQueue();

      expect(h.container.queueState.currentPid, _c);
      final now = h.container.read(nowPlayingProvider);
      expect(now.error, isNull, reason: 'the queue moved, so there is no pane');
      expect(now.session, isNotNull);
      expect(
        h.container.read(shellMessagesProvider)?.resolve(_l10n),
        contains('Skipped'),
      );

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('so is an item the library no longer has, which says so', () async {
      // Deleted, or taken back to review, while it waited in the queue.
      final h = _harness();
      h.container.playback;
      h.repo.playInfoGone.add(_b);
      h.container.queue.playNow([_a, _b, _c], source: _album);
      await pumpEventQueue();

      await h.container.playback.next();
      await pumpEventQueue();
      await pumpEventQueue();

      expect(h.container.queueState.currentPid, _c);
      final now = h.container.read(nowPlayingProvider);
      expect(now.error, isNull);
      expect(now.session, isNotNull);
      expect(
        h.container.read(shellMessagesProvider)?.resolve(_l10n),
        _l10n.playerSkippedGone(testItem(_b).title),
      );

      h.container.queue.clear();
      await pumpEventQueue();
    });

    for (final (bad, many, over) in [
      (false, _l10n.playerSkippedGoneMany(2), _l10n.playerSkipsGaveUpGone(3)),
      // One bad file among them, and it is not all that they left.
      (true, _l10n.playerSkippedUnplayableMany(2), _l10n.playerSkipsGaveUp(3)),
    ]) {
      test(
        'a run of them says ${bad ? 'they cannot be played' : 'they are '
                  'not in the library'}',
        () async {
          final h = _harness();
          final raised = _raisedOn(h.container);
          h.container.playback;
          h.repo.playInfoGone.addAll([if (!bad) _b, _c, _d, _e]);
          h.container.queue.playNow([_a, _b, _c, _d, _e, _f], source: _album);
          await pumpEventQueue();

          h.engine.failNextLoad = bad;
          await h.container.playback.next();
          for (var i = 0; i < 8; i++) {
            await pumpEventQueue();
          }

          expect(raised, containsAllInOrder([many, over]));
          h.container.queue.clear();
          await pumpEventQueue();
        },
      );
    }

    test('a stream that could not be fetched is not one of them', () async {
      // The other half of the split, and the one that costs a listener
      // their queue if it is read wrong: a server restart, a 502, a
      // token that aged out. Nothing is wrong with the file, so walking
      // past it would spend a library one track at a time on a dropped
      // connection - and the retry the pane offers is a real offer,
      // because the state it failed on is one that changes.
      final h = _harness();
      h.container.playback;
      h.container.queue.playNow([_a, _b, _c], source: _album);
      await pumpEventQueue();

      h.engine.failEveryLoad = true;
      h.engine.loadFault = MediaFault.transport;
      final loadsBefore = h.engine.loadedUrls.length;
      await h.container.playback.next();
      await pumpEventQueue();
      await pumpEventQueue();

      expect(h.container.queueState.currentPid, _b, reason: 'it stayed put');
      final now = h.container.read(nowPlayingProvider);
      expect(now.error, isA<MediaLoadException>());
      expect(now.session, isNull);
      expect(
        h.engine.loadedUrls.length - loadsBefore,
        2,
        reason: 'minted once more before giving up',
      );

      h.engine.failEveryLoad = false;
      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a file that fails after it started is skipped past too', () async {
      final h = _harness();
      h.container.playback;
      h.container.queue.playNow([_a, _b, _c], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 4000);

      // A truncated rip: it loaded, played a little, and stopped decoding.
      h.engine.failPlayback(fault: MediaFault.source);
      await pumpEventQueue();
      await pumpEventQueue();

      expect(h.container.queueState.currentPid, _b);
      final now = h.container.read(nowPlayingProvider);
      expect(now.error, isNull);
      expect(now.session, isNotNull);
      expect(
        h.container.read(shellMessagesProvider)?.resolve(_l10n),
        contains('Skipped'),
      );

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('a stream that keeps failing after it started stands the pane and '
        'never skips', () async {
      final h = _harness();
      h.container.playback;
      h.container.queue.playNow([_a, _b, _c], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 4000);

      // The connection dropped, and the server is out of reach for the
      // re-mint as well.
      h.repo.playInfoFailures.add(
        const WaxDeckApiException(code: 'transport-unreachable', message: 'x'),
      );
      h.engine.failPlayback();
      await pumpEventQueue();
      await pumpEventQueue();

      expect(h.container.queueState.currentPid, _a);
      final now = h.container.read(nowPlayingProvider);
      expect(now.error, isA<WaxDeckApiException>());
      expect(now.session, isNull);

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test('the transcode cap stands the pane in the server\'s words and does '
        'not walk the queue', () async {
      final h = _harness();
      h.container.playback;
      h.container.queue.playNow([_a, _b, _c], source: _album);
      await pumpEventQueue();

      h.engine
        ..failNextLoad = true
        ..loadFault = MediaFault.transport
        ..loadRefusal = const StreamRefusal(
          status: 429,
          code: 'transcode-limited',
          message: 'too many streams',
        );
      await h.container.playback.next();
      await pumpEventQueue();
      await pumpEventQueue();

      expect(h.container.queueState.currentPid, _b);
      final error = h.container.read(nowPlayingProvider).error;
      expect(error, isA<WaxDeckApiException>());
      expect(explainError(_l10n, error!), _l10n.errorTranscodeLimited);

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test(
      'a refused fetch the browser called the file stands the pane',
      () async {
        // The web reports any failed first fetch as an unplayable source;
        // the probe read the server's 502, which no skip can help.
        final h = _harness();
        h.container.playback;
        h.container.queue.playNow([_a, _b, _c], source: _album);
        await pumpEventQueue();

        h.engine
          ..failEveryLoad = true
          ..loadFault = MediaFault.source
          ..loadRefusal = const StreamRefusal(status: 502, code: 'internal');
        await h.container.playback.next();
        await pumpEventQueue();
        await pumpEventQueue();

        expect(h.container.queueState.currentPid, _b);
        final error = h.container.read(nowPlayingProvider).error;
        expect(error, isA<WaxDeckApiException>());
        expect((error! as WaxDeckApiException).statusCode, 502);

        h.engine.failEveryLoad = false;
        h.container.queue.clear();
        await pumpEventQueue();
      },
    );

    test(
      'a stale stream on the first load is minted again and plays',
      () async {
        final h = _harness();
        h.repo.numberMints = true;
        h.container.playback;
        h.container.queue.playNow([_a, _b, _c], source: _album);
        await pumpEventQueue();

        h.engine
          ..failNextLoad = true
          ..loadFault = MediaFault.transport
          ..loadRefusal = const StreamRefusal(
            status: 401,
            code: 'unauthenticated',
          );
        final before = h.engine.loadedUrls.length;
        await h.container.playback.next();
        await pumpEventQueue();
        await pumpEventQueue();

        expect(h.repo.playInfoCalls.where((c) => c.pid == _b), hasLength(2));
        final now = h.container.read(nowPlayingProvider);
        expect(now.error, isNull);
        expect(now.session, isNotNull);
        final urls = h.engine.loadedUrls.skip(before).toList();
        expect(urls, hasLength(2));
        expect(urls.last, isNot(urls.first), reason: 'a fresh mint');

        h.container.queue.clear();
        await pumpEventQueue();
      },
    );

    test(
      'a start that fails says so on the shell and offers to try again',
      () async {
        final printed = await captureDebugPrints(() async {
          final h = _harness();
          h.engine
            ..failEveryLoad = true
            ..loadFault = MediaFault.transport;
          h.container.playback;
          h.container.queue.playNow([_a, _b], source: _album);
          await pumpEventQueue();
          await pumpEventQueue();

          final message = h.container.read(shellMessagesProvider);
          expect(
            message?.resolve(_l10n),
            _l10n.playerCouldNotStart(testItem(_a).title),
          );
          expect(message?.actionLabelIn(_l10n), _l10n.commonRetry);

          h.engine.failEveryLoad = false;
          message!.onAction!();
          await pumpEventQueue();
          await pumpEventQueue();
          final now = h.container.read(nowPlayingProvider);
          expect(now.session, isNotNull);
          expect(now.error, isNull);
          expect(h.container.queueState.currentPid, _a);

          h.container.queue.clear();
          await pumpEventQueue();
        });
        // The pane stays terse; the console carries the real failure.
        expect(
          printed,
          contains(
            'playback start failed: '
            'MediaLoadException(transport): the media would not open',
          ),
        );
      },
    );

    test('stops with the pane when there is nowhere to go', () async {
      final h = _harness();
      // One entry, and it is the one that refuses. A skip has nothing
      // to skip to, so the failure is the end of the line and the pane
      // with its retry is the honest answer.
      h.engine.failNextLoad = true;
      h.container.playback;
      h.container.queue.playNow([_a], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();

      final now = h.container.read(nowPlayingProvider);
      expect(now.error, isA<MediaLoadException>());
      expect(now.session, isNull);
      expect(h.container.queueState.currentPid, _a);

      h.container.queue.clear();
      await pumpEventQueue();
    });

    test(
      'gives up after a run of them rather than walking the queue',
      () async {
        // Deliberately longer than the cap plus one: the point of the cap
        // is that it stops while the queue still has somewhere to go, so
        // a queue that runs out from under it would prove nothing.
        final broken = <String>[for (var i = 0; i < 6; i++) 'tr-broken-$i'];
        final h = _harness(
          items: [for (final pid in broken) testItem(pid)],
          extra: [signedInAccountProvider.overrideWithValue('us-1')],
        );
        h.container.playback;
        // Every message the run raises, since the messenger holds only
        // the newest and what matters here is that they line up.
        final raised = <ShellMessage>[];
        h.container.listen(shellMessagesProvider, (_, next) {
          if (next != null) raised.add(next);
        });
        h.container.queue.playNow(broken, source: _album);
        await pumpEventQueue();
        expect(h.container.read(nowPlayingProvider).session, isNotNull);

        // Every load from here refuses. Without the cap this walks the
        // whole queue, one toast per entry, and calls it playback.
        h.engine.failEveryLoad = true;
        await h.container.playback.next();
        for (var i = 0; i < 12; i++) {
          await pumpEventQueue();
        }

        expect(
          h.container.read(nowPlayingProvider).error,
          isA<MediaLoadException>(),
        );
        final gaveUp = h.container.read(shellMessagesProvider);
        expect(gaveUp?.resolve(_l10n), contains('Stopped after 3'));
        // On the channel the skips used, so the shell replaces the
        // count still standing rather than stacking a second bar over
        // it. A channel rather than a button identifier: none of these
        // messages has a button, and inventing one to be coalesced by
        // is a hand-typed semantics string.
        expect(gaveUp?.channel, isNotNull);
        expect(gaveUp?.channel, raised.first.channel);
        expect(gaveUp?.actionSemanticsId, isNull);
        // One row on the bell for the run, with the last of it and the
        // files it went past.
        final row = h.container.read(localNotificationsProvider).single;
        expect(row.text, gaveUp?.resolve(_l10n));
        final titles = [
          for (final pid in broken.sublist(1, 4)) testItem(pid).title,
        ];
        expect(row.detailOf(_l10n), [row.text, ...titles].join('\n'));
        expect(row.count, 1);
        // And it stopped where it stopped rather than at the end: the
        // last entry is still ahead of it.
        expect(h.container.queueState.currentPid, isNot(broken.last));

        // One of them plays after all, its file mended.
        h.engine.failEveryLoad = false;
        h.container.queue.playNow([broken[2]], source: _album);
        await pumpEventQueue();
        expect(
          h.container.read(localNotificationsProvider).single.detailOf(_l10n),
          [row.text, titles.first, titles.last].join('\n'),
        );

        h.container.queue.clear();
        await pumpEventQueue();
      },
    );
  });
}
