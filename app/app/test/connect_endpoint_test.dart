import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/connect/connect_bus.dart';
import 'package:waxdeck/src/connect/connect_controller.dart';
import 'package:waxdeck/src/connect/connect_providers.dart';
import 'package:waxdeck/src/connect/queue_gateway.dart';
import 'package:waxdeck/src/player/autoplay_gate.dart';
import 'package:waxdeck/src/settings/prefs_controller.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/queue/queue_continuation.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_persistence.dart';
import 'package:waxdeck/src/radio/radio_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

import 'app_host.dart';
import 'fakes.dart';

const pidA = 'tr-01JZX5N8QW3F4V9T2B7KDAAAAA1';
const pidB = 'tr-01JZX5N8QW3F4V9T2B7KDBBBBB2';
const pidC = 'tr-01JZX5N8QW3F4V9T2B7KDCCCCC3';

/// Every fake stream is this long, matching the item durations, so a
/// track runs out at a number the test can name.
const _trackMs = 214000;

const _album = QueueSource(
  kind: QueueSourceKind.album,
  label: 'Kind of Blue',
  pid: 'al-1',
);

/// A stopped queue of the three tracks, on the second at 42 seconds.
PlaybackSessionHistoryEntry _stopped({
  List<String> pids = const [pidA, pidB, pidC],
  int index = 1,
  int durationMs = _trackMs,
  PlaybackQueueSource source = const PlaybackQueueSource(
    kind: 'album',
    label: 'Kind of Blue',
    pid: 'al-1',
  ),
}) => PlaybackSessionHistoryEntry(
  id: 'ps-1',
  endpointId: 'pe-1',
  authority: 'mirror',
  index: index,
  positionMs: 42000,
  positionAt: DateTime.utc(2026, 10, 2, 12),
  rate: 1,
  source: source,
  entries: [
    for (final pid in pids)
      PlaybackSessionEntry(pid: pid, title: 'T', durationMs: durationMs),
  ],
);

/// The whole client wiring, as the app builds it: the endpoint
/// controller over the real gateway, over the real queue and playback.
({
  ProviderContainer container,
  ConnectEndpointController controller,
  ConnectBus bus,
  List<Map<String, Object?>> sent,
  FakeRepository repo,
  FakeEngine engine,
})
_build({
  Prefs? prefs,
  List<ItemSummary>? items,
  void Function(FakeRepository)? seed,
}) {
  final sent = <Map<String, Object?>>[];
  final repo = FakeRepository(
    items: items ?? [testItem(pidA), testItem(pidB), testItem(pidC)],
  );
  seed?.call(repo);
  final engine = FakeEngine(
    mediaDuration: const Duration(milliseconds: _trackMs),
  );
  final container = appContainer(
    repo: repo,
    engine: engine,
    extra: [
      connectSenderProvider.overrideWithValue(
        ConnectSender()
          ..impl = (frame) {
            sent.add(Map.of(frame));
            return true;
          },
      ),
      if (prefs != null)
        prefsControllerProvider.overrideWith(() => _StubPrefs(prefs)),
    ],
  );
  final controller = container.read(connectControllerProvider)..wire();
  return (
    container: container,
    controller: controller,
    bus: container.read(connectBusProvider),
    sent: sent,
    repo: repo,
    engine: engine,
  );
}

/// A settled preference document. The real controller waits on a
/// session, which a bare container has none of.
class _StubPrefs extends PrefsController {
  _StubPrefs(this._prefs);

  final Prefs _prefs;

  @override
  Future<Prefs> build() async => _prefs;
}

extension on ProviderContainer {
  QueueState get queue => read(queueControllerProvider);
  NowPlayingController get playback => read(nowPlayingProvider.notifier);
}

Iterable<Map<String, Object?>> _ofType(
  List<Map<String, Object?>> sent,
  String type,
) => sent.where((f) => f['type'] == type);

/// The reports that carried the queue, which by contract is only the
/// ones where it changed.
List<Map<String, Object?>> _queued(List<Map<String, Object?>> sent) => [
  for (final frame in _ofType(sent, 'session-report'))
    if (frame['itemPids'] != null) frame,
];

/// Answers this client's session report the way the server does, so
/// the controller knows which session its local playback reports
/// under.
///
/// A transport verb is honoured only for that session, so a test that
/// starts playback locally and then routes a command at it has to say
/// what the server would have said. Without it the app itself would
/// refuse: an unanswered report means a client that does not know what
/// its own session is.
void _mirroring(
  ({
    ProviderContainer container,
    ConnectEndpointController controller,
    ConnectBus bus,
    List<Map<String, Object?>> sent,
    FakeRepository repo,
    FakeEngine engine,
  })
  h, {
  String id = 'ps-1',
}) {
  h.bus.handleFrame({
    'type': 'session',
    'session': <String, Object?>{'id': id, 'mine': true, 'authority': 'mirror'},
  });
}

/// Sends one routed endpoint command and lets it run.
Future<void> _cmd(
  ({
    ProviderContainer container,
    ConnectEndpointController controller,
    ConnectBus bus,
    List<Map<String, Object?>> sent,
    FakeRepository repo,
    FakeEngine engine,
  })
  h,
  String verb, {
  String id = 'e1',
  Map<String, Object?> args = const {},
}) async {
  h.bus.handleFrame({
    'type': 'endpoint-cmd',
    'id': id,
    'sessionId': 'ps-1',
    'verb': verb,
    ...args,
  });
  await pumpEventQueue();
}

void main() {
  test('registration acks resolve and mark the endpoint id', () async {
    final h = _build();
    final started = h.controller.start();
    final reg = _ofType(h.sent, 'register-endpoint').single;
    // Against a literal rather than against the same expression the
    // provider evaluates, which would pass even if it stopped naming
    // the device at all. The platform half varies with where the tests
    // run; that this endpoint introduces itself as a WaxDeck client
    // does not.
    expect(reg['name'], startsWith('WaxDeck '));
    h.bus.handleFrame({'type': 'ack', 'id': reg['id'], 'endpointId': 'pe-me'});
    await started;
    expect(h.controller.endpointId.value, 'pe-me');
  });

  test('a load becomes the local queue and plays it', () async {
    final h = _build();
    await _cmd(
      h,
      'load',
      args: {
        'itemPids': [pidA, pidB],
        'index': 0,
        'positionMs': 4000,
        'play': true,
      },
    );

    // The queue handed over is the one every surface reads, not one the
    // endpoint kept to itself.
    expect(h.container.queue.pids, [pidA, pidB]);
    expect(h.container.queue.currentIndex, 0);
    expect(h.engine.loadedUrl, contains(pidA));
    expect(h.engine.position, const Duration(seconds: 4));
    expect(h.engine.playing, isTrue);

    // Exactly one ok result answered the load.
    final results = _ofType(h.sent, 'cmd-result').toList();
    expect(results, hasLength(1));
    expect(results.single['id'], 'e1');
    expect(results.single['ok'], isTrue);

    // The queue rides the one report where it changed, and the load's
    // session id was adopted for later transfers from this device.
    expect(_queued(h.sent).single['itemPids'], [pidA, pidB]);
    expect(h.controller.mirrorSessionId, 'ps-1');
  });

  test('a load answers for a start that fails', () async {
    final h = _build();
    await _cmd(
      h,
      'load',
      args: {
        'itemPids': ['tr-01JZX5N8QW3F4V9T2B7KDNOSUCH'],
        'index': 0,
      },
    );
    final result = _ofType(h.sent, 'cmd-result').single;
    expect(result['ok'], isFalse);
    // Nothing plays, so nothing is reported as playing either.
    expect(_ofType(h.sent, 'session-report'), isEmpty);
  });

  test('a load with no items is refused', () async {
    final h = _build();
    await _cmd(h, 'load', args: {'itemPids': <String>[]});
    final result = _ofType(h.sent, 'cmd-result').single;
    expect(result['ok'], isFalse);
    expect(result['code'], 'invalid-request');
    expect(result['message'], contains('no items'));
  });

  test('local playback mirrors the queue it is playing from', () async {
    final h = _build();
    h.container.playback.play([
      testItem(pidA),
      testItem(pidB),
      testItem(pidC),
    ], source: _album);
    await pumpEventQueue();

    final queued = _queued(h.sent).single;
    expect(queued['itemPids'], [pidA, pidB, pidC]);
    expect(queued['index'], 0);
    expect(queued['repeat'], 'off');
    expect(queued['shuffle'], isFalse);
    expect(queued['queueVersion'], isNotNull);

    // A jump inside the same queue reports the new index without
    // re-sending a queue that did not change.
    h.container.read(queueControllerProvider.notifier).jumpTo(2);
    await pumpEventQueue();
    final second = _ofType(h.sent, 'session-report').last;
    expect(second['index'], 2);
    expect(second['itemPids'], isNull);
    expect(second['queueVersion'], isNull);

    // Repeat is the listener's, and a controller renders it from here.
    // It is queue state, so it rides a settled report like any edit,
    // and the queue itself did not change so it does not ride along.
    h.container
        .read(queueControllerProvider.notifier)
        .setRepeat(QueueRepeat.all);
    await Future<void>.delayed(const Duration(milliseconds: 500));
    final third = _ofType(h.sent, 'session-report').last;
    expect(third['repeat'], 'all');
    expect(third['itemPids'], isNull);
  });

  test('an edit to the queue is reported once it settles', () async {
    final h = _build();
    h.container.playback.play([testItem(pidA), testItem(pidB)], source: _album);
    await pumpEventQueue();
    final before = _ofType(h.sent, 'session-report').length;

    h.container.read(queueControllerProvider.notifier).addToEnd([pidC]);
    await pumpEventQueue();
    // Not on the edit itself: a drag emits a queue per frame.
    expect(_ofType(h.sent, 'session-report').length, before);

    await Future<void>.delayed(const Duration(milliseconds: 500));
    final after = _ofType(h.sent, 'session-report').last;
    expect(after['itemPids'], [pidA, pidB, pidC]);
    expect(after['queueVersion'], isNotNull);
  });

  test('seek, volume, and pause commands drive the engine', () async {
    final h = _build();
    await _cmd(
      h,
      'load',
      args: {
        'itemPids': [pidA],
        'index': 0,
      },
    );

    await _cmd(h, 'seek', id: 'e2', args: {'positionMs': 12000});
    expect(h.engine.position, const Duration(seconds: 12));

    await _cmd(h, 'set-volume', id: 'e3', args: {'volume': 0.25});
    expect(h.engine.volume, 0.25);

    await _cmd(h, 'pause', id: 'e4');
    expect(h.engine.playing, isFalse);

    final oks = _ofType(h.sent, 'cmd-result').map((f) => f['ok']).toList();
    expect(oks, everyElement(isTrue));
  });

  test('a routed seek that cannot load its part answers ok:false', () async {
    // The handler acks a command when its verb returns. A cross-part
    // seek whose load fails announces on sessionFailed rather than
    // throwing (its UI call sites are unawaited), and returning
    // normally here told the remote its seek worked while this device
    // tore the session down and stood an error pane.
    final h = _build();
    const bookPid = 'bk-01JZX5N8QW3F4V9T2B7KDBK0009';
    h.repo.libraryItems.add(
      testItem(bookPid, mediaType: MediaType.audiobook, durationMs: 120000),
    );
    h.repo.books[bookPid] = testBook(bookPid, durationMs: 120000, partCount: 2);
    await _cmd(
      h,
      'load',
      args: {
        'itemPids': [bookPid],
        'index': 0,
        'play': true,
      },
    );

    h.engine.failNextLoad = true;
    await _cmd(h, 'seek', id: 'e2', args: {'positionMs': 90000});

    final result = _ofType(h.sent, 'cmd-result').last;
    expect(result['id'], 'e2');
    expect(
      result['ok'],
      isFalse,
      reason: 'a seek that tore the session down must not ack as landed',
    );
    // The code is what the controller reads. `internal` would send the
    // listener to report a server bug, and the server never saw this;
    // `invalid-request` - what an unwhitelisted code degrades to -
    // would blame a command that was fine.
    expect(result['code'], 'endpoint-failed');
  });

  test('routed skips step the same queue the screen has', () async {
    final h = _build();
    h.container.playback.play([testItem(pidA), testItem(pidB)], source: _album);
    await pumpEventQueue();
    _mirroring(h);

    await _cmd(h, 'next', id: 'e1');
    expect(h.engine.loadedUrl, contains(pidB));
    expect(h.container.queue.currentIndex, 1);
    expect(_ofType(h.sent, 'session-report').last['index'], 1);

    // Past the end is a refusal the controller can render, by its code.
    await _cmd(h, 'next', id: 'e2');
    final refusal = _ofType(h.sent, 'cmd-result').last;
    expect(refusal['id'], 'e2');
    expect(refusal['ok'], isFalse);
    expect(refusal['code'], 'queue-end');
    expect(refusal['message'], 'already at the end of the queue');

    await _cmd(h, 'previous', id: 'e3');
    expect(h.engine.loadedUrl, contains(pidA));
    expect(h.container.queue.currentIndex, 0);

    // At the front, previous starts the entry over rather than refusing.
    await _cmd(h, 'previous', id: 'e4');
    expect(h.container.queue.currentIndex, 0);
    expect(_ofType(h.sent, 'cmd-result').last['ok'], isTrue);
  });

  test('a head unit skip steps the queue through the gateway', () async {
    final h = _build();
    h.container.playback.play([testItem(pidA), testItem(pidB)], source: _album);
    await pumpEventQueue();

    // What the Android Auto media session calls, on the same seam the
    // routed commands use.
    final gateway = h.container.read(queueGatewayProvider);
    expect(await gateway.next(), isTrue);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(pidB));
    expect(await gateway.next(), isFalse);

    // A browse leaf plays as a queue of its own.
    await gateway.playItem(pidC);
    await pumpEventQueue();
    expect(h.container.queue.pids, [pidC]);
    expect(h.engine.loadedUrl, contains(pidC));
  });

  test('repeat and shuffle commands land on the queue', () async {
    final h = _build();
    h.container.playback.play([testItem(pidA), testItem(pidB)], source: _album);
    await pumpEventQueue();
    _mirroring(h);

    await _cmd(h, 'set-repeat', id: 'e1', args: {'repeat': 'one'});
    expect(h.container.queue.repeat, QueueRepeat.one);

    await _cmd(h, 'set-shuffle', id: 'e2', args: {'shuffle': true});
    expect(h.container.queue.shuffled, isTrue);
    expect(_ofType(h.sent, 'session-report').last['shuffle'], isTrue);
  });

  test('a handed-over queue plays in the order it arrived', () async {
    final h = _build();
    h.container.read(queueControllerProvider.notifier).setShuffle(true);
    await _cmd(
      h,
      'load',
      args: {
        'itemPids': [pidA, pidB, pidC],
        'index': 0,
      },
    );

    // The controlling device's order is the order, and the local toggle
    // says so rather than claiming a shuffle the queue does not show.
    expect(h.container.queue.pids, [pidA, pidB, pidC]);
    expect(h.container.queue.shuffled, isFalse);
  });

  test('a handover waits to be tapped when autoplay is off', () async {
    final h = _build(prefs: const Prefs(autoplay: false));
    // The document is read at the moment the start is claimed, so it has
    // to have landed first.
    await h.container.read(prefsControllerProvider.future);
    await _cmd(
      h,
      'load',
      args: {
        'itemPids': [pidA, pidB],
        'index': 0,
        'play': true,
      },
    );

    // The handover still lands; only the audio is declined.
    expect(h.container.queue.pids, [pidA, pidB]);
    expect(h.engine.playing, isFalse);
    // Left in the same state a browser's own refusal leaves.
    expect(h.container.read(autoplayBlockedProvider), isTrue);
  });

  test('a handover in the startup window still honours autoplay', () async {
    // The document is still loading in the seconds after a launch, which
    // is exactly when another device hands a queue over. Reading it as
    // absent there would play out loud for an account that said not to.
    final h = _build(prefs: const Prefs(autoplay: false));
    await _cmd(
      h,
      'load',
      args: {
        'itemPids': [pidA],
        'index': 0,
        'play': true,
      },
    );
    expect(h.engine.playing, isFalse);
    expect(h.container.read(autoplayBlockedProvider), isTrue);
  });

  test('a stream reopening where it stood is reported as playing', () async {
    // A dropped connection is recovered by a fresh mint and a reload that
    // means to play; the engine reads stopped for it, and a mirror that
    // followed the engine alone would show every other device a pause.
    final h = _build();
    await h.container.playback.playPids([pidA], source: _album);
    await pumpEventQueue();
    h.engine.advance(const Duration(seconds: 10));
    final gate = Completer<void>();
    h.engine.loadGate = gate;
    h.engine.failPlayback();
    await pumpEventQueue();
    expect(_ofType(h.sent, 'session-report').last['playing'], isTrue);
    gate.complete();
    await pumpEventQueue();
    expect(h.engine.playing, isTrue);
    expect(_ofType(h.sent, 'session-report').last['playing'], isTrue);
  });

  test('stop ends the queue and the reports with it', () async {
    final h = _build();
    await _cmd(
      h,
      'load',
      args: {
        'itemPids': [pidA],
        'index': 0,
      },
    );

    await _cmd(h, 'stop', id: 'e2');
    expect(h.container.queue.isEmpty, isTrue);
    final before = _ofType(h.sent, 'session-report').length;

    // Later engine activity (another surface taking it) must not
    // produce session reports.
    await h.engine.load('http://x/other');
    await h.engine.play();
    await pumpEventQueue();
    expect(_ofType(h.sent, 'session-report').length, before);
  });

  test('a station taking the engine ends the item session here', () async {
    // A station is not a session and does not travel: it plays on the
    // device that tuned it. The item session it displaces is ended
    // rather than left standing, or another device would list a paused
    // queue on this one as something to pull, and the picker here would
    // offer to transfer a queue the engine no longer plays.
    final h = _build();
    h.container.playback.play([testItem(pidA), testItem(pidB)], source: _album);
    await pumpEventQueue();
    _mirroring(h);
    expect(h.controller.mirrorSessionId, 'ps-1');

    final station = RadioStation(
      pid: 'rs-1',
      name: 'Nightjar FM',
      streamUrl: 'https://stream.example/rs-1',
      createdAt: DateTime.utc(2026, 7, 1),
    );
    h.repo.radioStationsByPid['rs-1'] = station;
    await h.container.read(radioPlaybackProvider.notifier).play(station);
    await pumpEventQueue();

    expect(h.controller.mirrorSessionId, isNull);
    expect(h.repo.deletePlaybackSessionCalls, ['ps-1']);

    // And they stay stopped, because there is nothing left here to
    // report: the tune releases the item session
    // (`NowPlayingController._handOverToRadio`), so the gateway has no
    // local playback to describe. Pinned here because that is what
    // holds the whole radio path together - every reporting path, the
    // heartbeat included, asks this one question, and a report carrying
    // a queue creates a session, so an answer would mint the album all
    // over again moments after this deleted it.
    expect(h.container.read(queueGatewayProvider).snapshot(), isNull);
    final before = _ofType(h.sent, 'session-report').length;
    await pumpEventQueue();
    expect(_ofType(h.sent, 'session-report').length, before);
  });

  test(
    'the stop that ending it routes back leaves the station alone',
    () async {
      // The server ends a session by routing `stop` to the client whose
      // session it is - back to this very client, moments after it tuned
      // a station. Executed, that stop would release the station the
      // listener just asked for. The session guard is what makes it fall
      // on the floor: this device is no longer playing that session.
      final h = _build();
      h.container.playback.play([testItem(pidA)], source: _album);
      await pumpEventQueue();
      _mirroring(h);

      final station = RadioStation(
        pid: 'rs-1',
        name: 'Nightjar FM',
        streamUrl: 'https://stream.example/rs-1',
        createdAt: DateTime.utc(2026, 7, 1),
      );
      h.repo.radioStationsByPid['rs-1'] = station;
      await h.container.read(radioPlaybackProvider.notifier).play(station);
      await pumpEventQueue();

      await _cmd(h, 'stop', id: 'e2');
      await pumpEventQueue();

      final result = _ofType(h.sent, 'cmd-result').last;
      expect(result['id'], 'e2');
      expect(result['ok'], isFalse);
      expect(result['code'], 'no-session');
      expect(h.container.read(radioPlaybackProvider).station, isNotNull);
      expect(h.engine.playing, isTrue);
    },
  );

  test('a routed rate is the listener\'s own tap, and persists', () async {
    // A remote controller setting the speed means what the speed sheet
    // on this device means: a show is read at that rate from now on.
    // Applied without persisting it, the rate was thrown away at every
    // gapless boundary, because the crossing re-applies the show's
    // configured speed.
    const showPid = 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01';
    const episodePid = 'tr-01JZX5N8QW3F4V9T2B7KDEP0001';
    final h = _build(
      items: [testEpisode(episodePid)],
      seed: (repo) => repo
        ..addSubscription(testShow(showPid))
        ..episodesByShow[showPid] = [testEpisode(episodePid)],
    );
    await _cmd(
      h,
      'load',
      args: {
        'itemPids': [episodePid],
        'index': 0,
      },
    );

    await _cmd(h, 'set-rate', id: 'e2', args: {'rate': 1.5});
    await pumpEventQueue();

    expect(_ofType(h.sent, 'cmd-result').last['ok'], isTrue);
    expect(h.engine.speed, closeTo(1.5, 0.001));
    expect(h.repo.putSubscriptionSettingsCalls, hasLength(1));
    expect(h.repo.putSubscriptionSettingsCalls.single.pid, showPid);
    expect(
      h.repo.putSubscriptionSettingsCalls.single.settings.speed,
      closeTo(1.5, 0.001),
    );
  });

  test('a routed rate is answered once the rate changed, not after the '
      'show\'s speed is stored', () async {
    // The controlling device gives up on a command after ten seconds, and
    // a settings store can wait on a server slower than that.
    const showPid = 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01';
    const episodePid = 'tr-01JZX5N8QW3F4V9T2B7KDEP0001';
    final h = _build(
      items: [testEpisode(episodePid)],
      seed: (repo) => repo
        ..addSubscription(testShow(showPid))
        ..episodesByShow[showPid] = [testEpisode(episodePid)],
    );
    await _cmd(
      h,
      'load',
      args: {
        'itemPids': [episodePid],
        'index': 0,
      },
    );
    final stored = Completer<void>();
    h.repo.putSubscriptionSettingsGate = stored;

    await _cmd(h, 'set-rate', id: 'e2', args: {'rate': 1.5});
    await pumpEventQueue();
    final result = _ofType(h.sent, 'cmd-result').last;
    expect(result['id'], 'e2');
    expect(result['ok'], isTrue);
    expect(h.engine.speed, closeTo(1.5, 0.001));

    stored.complete();
    await pumpEventQueue();
    expect(h.repo.subscriptions[showPid]?.settings.speed, closeTo(1.5, 0.001));
  });

  test('a routed rate on music writes nothing back', () async {
    // Music has no stored speed, so a rate set on a track lapses at the
    // next track exactly as a locally set one does.
    final h = _build();
    await _cmd(
      h,
      'load',
      args: {
        'itemPids': [pidA],
        'index': 0,
      },
    );

    await _cmd(h, 'set-rate', id: 'e2', args: {'rate': 1.5});
    await pumpEventQueue();

    expect(h.engine.speed, closeTo(1.5, 0.001));
    expect(h.repo.putSubscriptionSettingsCalls, isEmpty);
    expect(h.repo.putBookSettingsCalls, isEmpty);
  });

  test('an unknown verb is answered as unknown, whatever session it '
      'names', () async {
    // The session guard covers the verbs the contract lists. A verb
    // this build does not know is a version skew, and saying "not that
    // session" would send whoever sent it looking in the wrong place.
    final h = _build();
    h.bus.handleFrame({
      'type': 'endpoint-cmd',
      'id': 'e9',
      'sessionId': 'ps-whatever',
      'verb': 'set-lighting',
    });
    await pumpEventQueue();

    final result = _ofType(h.sent, 'cmd-result').last;
    expect(result['ok'], isFalse);
    expect(result['message'], contains('unknown verb'));
  });

  test('a verb for some other session is refused, not obeyed', () async {
    // A controller acting on a stale list, or a device that moved on:
    // either way the queue playing here is not the one being addressed,
    // and a client that obeyed would pause music somebody is listening
    // to on the strength of a wrong id.
    final h = _build();
    h.container.playback.play([testItem(pidA)], source: _album);
    await pumpEventQueue();
    _mirroring(h);

    h.bus.handleFrame({
      'type': 'endpoint-cmd',
      'id': 'e9',
      'sessionId': 'ps-somebody-else',
      'verb': 'pause',
    });
    await pumpEventQueue();

    final result = _ofType(h.sent, 'cmd-result').last;
    expect(result['id'], 'e9');
    expect(result['ok'], isFalse);
    expect(result['code'], 'no-session');
    expect(h.engine.playing, isTrue);
  });

  test('a matching stop ends the mirror as well as the playback', () async {
    // A controller elsewhere moved this device's session away. The
    // session is no longer this client's to report under, so the id
    // goes with the playback - or a later handoff from here would aim a
    // transfer at a session this device does not drive.
    final h = _build();
    await _cmd(
      h,
      'load',
      args: {
        'itemPids': [pidA],
        'index': 0,
      },
    );
    expect(h.controller.mirrorSessionId, 'ps-1');

    await _cmd(h, 'stop', id: 'e2');
    expect(h.controller.mirrorSessionId, isNull);
    expect(h.container.queue.isEmpty, isTrue);
  });

  test(
    'a play with nothing left behind it is refused, not answered ok',
    () async {
      // The emptied queue ended its session, so a play sent for it, from a
      // remote that has yet to hear, names one that is gone.
      final h = _build();
      await _cmd(
        h,
        'load',
        args: {
          'itemPids': [pidA],
          'index': 0,
        },
      );
      h.container.read(queueControllerProvider.notifier).clear();
      await pumpEventQueue();

      await _cmd(h, 'play', id: 'e3');
      await pumpEventQueue();

      final result = _ofType(h.sent, 'cmd-result').last;
      expect(result['id'], 'e3');
      expect(result['ok'], isFalse);
      expect(result['code'], 'no-session');
    },
  );

  test('the queue that follows a stop is reported as a new one', () async {
    final h = _build();
    await _cmd(
      h,
      'load',
      id: 'e1',
      args: {
        'itemPids': [pidA, pidB],
        'index': 0,
      },
    );
    await _cmd(h, 'stop', id: 'e2');

    // The same queue again is a different session, and a creating
    // report the server can render has to carry it.
    await _cmd(
      h,
      'load',
      id: 'e3',
      args: {
        'itemPids': [pidA, pidB],
        'index': 0,
      },
    );
    expect(_queued(h.sent), hasLength(2));
    expect(_queued(h.sent).last['itemPids'], [pidA, pidB]);
  });

  test('a command that starts nothing is not blamed for an old '
      'failure', () async {
    final h = _build();
    // Already mirroring: a load that fails never installs the session
    // it names, and the verbs this is about are the ones a controller
    // sends to a client that was playing something before.
    _mirroring(h);
    await _cmd(
      h,
      'load',
      id: 'e1',
      args: {
        'itemPids': ['tr-01JZX5N8QW3F4V9T2B7KDNOSUCH'],
      },
    );
    expect(_ofType(h.sent, 'cmd-result').last['ok'], isFalse);

    // The entry that failed is still the current one, so previous has
    // nowhere to step back to and starts nothing: it answers for
    // itself, not for the load before it. And it says which of the two
    // refusals this is: the queue is not empty, nothing is playing.
    await _cmd(h, 'previous', id: 'e2');
    final result = _ofType(h.sent, 'cmd-result').last;
    expect(result['id'], 'e2');
    expect(result['ok'], isFalse);
    expect(result['code'], 'endpoint-idle');
    expect(result['message'], 'nothing is playing on this device');
  });

  test('a second failure that repeats the first is still answered', () async {
    final h = _build();
    _mirroring(h);
    // One exception object for both attempts, which is the ordinary
    // case rather than a contrived one: the type is const-constructible
    // and a client that holds one hands back the same instance. Telling
    // the two failures apart by the error alone cannot work.
    h.repo.playInfoError = const WaxDeckApiException(
      code: 'transport',
      message: 'network unreachable',
    );
    await _cmd(
      h,
      'load',
      id: 'e1',
      args: {
        'itemPids': [pidA, pidB],
        'index': 0,
      },
    );
    expect(_ofType(h.sent, 'cmd-result').last['ok'], isFalse);

    // The queue moves, the next entry starts, and it fails the same
    // way. The controller asked for it, so it is answered for.
    await _cmd(h, 'next', id: 'e2');
    final result = _ofType(h.sent, 'cmd-result').last;
    expect(result['id'], 'e2');
    expect(result['ok'], isFalse);
    expect(result['message'], 'network unreachable');
    // This device's network, not the sender's command. Forwarding
    // `transport` would reach the controller as `invalid-request`,
    // which is the whitelist's answer for a code it does not carry, and
    // would blame a command that was fine.
    expect(result['code'], 'endpoint-failed');
  });

  test('a burst of edits reports once, where the gesture left it', () async {
    final h = _build();
    h.container.playback.play([testItem(pidA)], source: _album);
    await pumpEventQueue();
    final before = _queued(h.sent).length;

    // A run of edits longer than the settle delay, which is what a drag
    // is: a timer armed on the first would fire partway through and
    // report an order nobody stopped on, then arm again for the rest.
    final queue = h.container.read(queueControllerProvider.notifier);
    for (final pid in [pidB, pidC, pidB, pidC, pidB]) {
      queue.addToEnd([pid]);
      await Future<void>.delayed(const Duration(milliseconds: 150));
    }
    await Future<void>.delayed(const Duration(milliseconds: 500));

    expect(_queued(h.sent).length, before + 1);
    expect(_queued(h.sent).last['itemPids'], [
      pidA,
      pidB,
      pidC,
      pidB,
      pidC,
      pidB,
    ]);
  });

  test('a load with no session id lets the old one go', () async {
    final h = _build();
    await _cmd(
      h,
      'load',
      id: 'e1',
      args: {
        'itemPids': [pidA],
        'index': 0,
      },
    );
    expect(h.controller.mirrorSessionId, 'ps-1');

    // A frame that names no session is not the session the last id
    // named; holding it would aim a transfer at playback this client
    // no longer drives.
    h.bus.handleFrame({
      'type': 'endpoint-cmd',
      'id': 'e2',
      'verb': 'load',
      'itemPids': [pidB],
      'index': 0,
    });
    await pumpEventQueue();
    expect(h.controller.mirrorSessionId, isNull);
  });

  test('a gapless crossing does not re-send the queue', () async {
    final h = _build();
    h.container.playback.play([testItem(pidA), testItem(pidB)], source: _album);
    await pumpEventQueue();
    expect(_queued(h.sent), hasLength(1));

    // Run the first item out through the prepared second one, which is
    // a crossing rather than the end of anything: the session changes
    // hands and the mirror does not.
    h.engine.advance(const Duration(milliseconds: _trackMs - 20000));
    await pumpEventQueue();
    expect(h.engine.preloadedUrl, contains(pidB));
    h.engine.advance(const Duration(milliseconds: 21000));
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(pidB));

    // Still one queue on the wire. Re-sending it has the server
    // re-resolve every entry, rewrite the session, and fan a
    // player-topic invalidation out to every client, once per track.
    expect(_queued(h.sent), hasLength(1));
    expect(_ofType(h.sent, 'session-report').last['index'], 1);
  });

  test('a watched session elsewhere is not adopted as this one', () async {
    final h = _build();
    final started = h.controller.start();
    final reg = _ofType(h.sent, 'register-endpoint').single;
    h.bus.handleFrame({'type': 'ack', 'id': reg['id'], 'endpointId': 'pe-me'});
    await started;
    h.container.playback.play([testItem(pidA)], source: _album);
    await pumpEventQueue();
    final before = _ofType(h.sent, 'session-report').length;

    // What a controller screen watching another device receives. It is
    // not this endpoint's session: taking it would aim a later "play
    // on the kitchen speaker" at someone else's playback, and its
    // ending would stop the reports for playback still running here.
    h.bus.handleFrame({
      'type': 'session',
      'session': {
        'id': 'ps-elsewhere',
        'endpointId': 'pe-other',
        'mine': false,
        'authority': 'mirror',
        'playing': true,
        'index': 0,
        'positionMs': 0,
        'positionAt': DateTime.now().toUtc().toIso8601String(),
        'rate': 1,
        'queueVersion': 1,
        'entries': <Object?>[],
      },
    });
    await pumpEventQueue();
    expect(h.controller.mirrorSessionId, isNot('ps-elsewhere'));

    // And its ending leaves this client's own reporting alone.
    h.bus.handleFrame({
      'type': 'session',
      'session': {
        'id': 'ps-elsewhere',
        'endpointId': 'pe-other',
        'mine': false,
        'authority': 'mirror',
        'ended': true,
        'playing': false,
        'index': 0,
        'positionMs': 0,
        'positionAt': DateTime.now().toUtc().toIso8601String(),
        'rate': 1,
        'queueVersion': 1,
        'entries': <Object?>[],
      },
    });
    await pumpEventQueue();
    h.engine.advance(const Duration(seconds: 2));
    await h.engine.pause();
    await pumpEventQueue();
    expect(
      _ofType(h.sent, 'session-report').length,
      greaterThan(before),
      reason: 'local playback keeps reporting',
    );
  });

  test('a report names what its queue was built from', () async {
    final h = _build();
    final queue = h.container.read(queueControllerProvider.notifier);
    h.container.playback.play([testItem(pidA), testItem(pidB)], source: _album);
    await pumpEventQueue();
    expect(_queued(h.sent).single['source'], {
      'kind': 'album',
      'label': 'Kind of Blue',
      'pid': 'al-1',
    });

    // Only with a queue: a steady report says neither.
    queue.jumpTo(1);
    await pumpEventQueue();
    expect(
      _ofType(h.sent, 'session-report').last.containsKey('source'),
      isFalse,
    );

    // A mix from one track has no name to give, and a queue put together
    // by hand no source.
    h.container.playback.play([
      testItem(pidB),
    ], source: const QueueSource(kind: QueueSourceKind.mix, label: ''));
    await pumpEventQueue();
    expect(_queued(h.sent).last['source'], {'kind': 'mix'});
    h.container.playback.play([testItem(pidC)], source: QueueSource.none);
    await pumpEventQueue();
    expect(_queued(h.sent).last.containsKey('source'), isFalse);
  });

  test('the same tracks from another source are another queue', () async {
    final h = _build();
    h.container.playback.play([testItem(pidA), testItem(pidB)], source: _album);
    await pumpEventQueue();
    h.container.playback.play(
      [testItem(pidA), testItem(pidB)],
      source: const QueueSource(
        kind: QueueSourceKind.playlist,
        label: 'Slow',
        pid: 'pl-1',
      ),
    );
    await pumpEventQueue();
    final last = _queued(h.sent).last;
    expect(_queued(h.sent), hasLength(2));
    expect(last['itemPids'], [pidA, pidB]);
    expect((last['source'] as Map)['pid'], 'pl-1');
  });

  test('an album that runs into the mix after it reports the mix', () async {
    final h = _build(
      seed: (repo) => repo.instantMixResult = InstantMix(
        basis: MixBasis.sonic,
        items: [testItem(pidB), testItem(pidC)],
      ),
    );
    final bound = h.container.listen(queueContinuationProvider, (_, _) {});
    addTearDown(bound.close);
    h.container.playback.play([testItem(pidA)], source: _album);
    await pumpEventQueue();
    await Future<void>.delayed(const Duration(milliseconds: 500));
    expect(_queued(h.sent).last['itemPids'], [pidA, pidB, pidC]);
    expect((_queued(h.sent).last['source'] as Map)['kind'], 'album');

    await h.container.playback.next();
    await pumpEventQueue();
    final last = _ofType(h.sent, 'session-report').last;
    expect(last['itemPids'], [pidA, pidB, pidC]);
    expect(last['source'], {'kind': 'mix'});
  });

  test('a queue put back after a mix is not that mix', () async {
    const lone = 'tr-01JZX5N8QW3F4V9T2B7KDDDDDD4';
    final mixed = [
      for (var i = 0; i < 6; i++) testItem('tr-01JZX5N8QW3F4V9T2B7KDMIXX0$i'),
    ];
    final h = _build(
      items: [
        for (final pid in [pidA, pidB, pidC, lone]) testItem(pid),
        ...mixed,
      ],
      seed: (repo) => repo.instantMixResult = InstantMix(
        basis: MixBasis.sonic,
        items: mixed,
      ),
    );
    final bound = h.container.listen(queueContinuationProvider, (_, _) {});
    addTearDown(bound.close);
    // A tapped song, whose mix is behind it at once.
    h.container.playback.play(
      [testItem(lone)],
      source: const QueueSource(
        kind: QueueSourceKind.single,
        label: 'Alone',
        pid: lone,
      ),
    );
    await pumpEventQueue();
    expect(h.container.queue.length, 7);

    h.container.playback.restore(
      queueFromSession(_stopped()),
      positionMs: 42000,
      autoplay: true,
    );
    await pumpEventQueue();
    final last = _queued(h.sent).last;
    expect(last['itemPids'], [pidA, pidB, pidC]);
    expect(last['source'], {
      'kind': 'album',
      'label': 'Kind of Blue',
      'pid': 'al-1',
    });
    expect(h.container.read(queueContinuationProvider), isEmpty);
  });

  test('a mix taken back with undo is still the mix', () async {
    final h = _build(
      seed: (repo) => repo.instantMixResult = InstantMix(
        basis: MixBasis.sonic,
        items: [testItem(pidC)],
      ),
    );
    final bound = h.container.listen(queueContinuationProvider, (_, _) {});
    addTearDown(bound.close);
    h.container.playback.play([testItem(pidA)], source: _album);
    await pumpEventQueue();
    await h.container.playback.next();
    await pumpEventQueue();
    final displaced = h.container.queue.pids;
    h.container.playback.restore(
      queueFromSession(_stopped(pids: const [pidB, pidA], index: 0)),
      positionMs: 42000,
      offerUndo: true,
    );
    await pumpEventQueue();
    h.container.playback.undoReplace();
    await pumpEventQueue();
    expect(_queued(h.sent).last['itemPids'], displaced);
    expect(_queued(h.sent).last['source'], {'kind': 'mix'});
  });

  for (final kind in ['single', 'search']) {
    test('a $kind item put back with its mix behind it is that item until it '
        'plays on into the mix', () async {
      final h = _build();
      h.container.playback.restore(
        queueFromSession(
          _stopped(
            index: 0,
            source: PlaybackQueueSource(kind: kind, label: 'A', pid: pidA),
          ),
        ),
        positionMs: 42000,
        autoplay: true,
      );
      await pumpEventQueue();
      expect((_queued(h.sent).last['source'] as Map)['kind'], kind);

      await h.container.playback.next();
      await pumpEventQueue();
      final last = _ofType(h.sent, 'session-report').last;
      expect(last['index'], 1);
      expect(last['itemPids'], [pidA, pidB, pidC]);
      expect(last['source'], {'kind': 'mix'});
    });
  }

  test('an item played from a head unit is named by its pid', () async {
    final h = _build();
    await h.container.read(queueGatewayProvider).playItem(pidB);
    await pumpEventQueue();
    expect(_queued(h.sent).single['source'], {'kind': 'single', 'pid': pidB});
  });

  test('a queue put back paused is reported where it stands', () async {
    final h = _build();
    h.container.playback.restore(
      queueFromSession(_stopped()),
      positionMs: 42000,
    );
    await pumpEventQueue();
    await Future<void>.delayed(const Duration(milliseconds: 500));
    for (final report in _ofType(h.sent, 'session-report')) {
      expect(report['playing'], isFalse);
      expect(report['index'], 1);
      expect(report['positionMs'], 42000);
    }
    expect(_queued(h.sent), hasLength(1));
  });

  test('a queue put back over another is never reported elsewhere', () async {
    final h = _build();
    h.container.playback.play([testItem(pidC)], source: QueueSource.none);
    await pumpEventQueue();
    h.engine.advance(const Duration(seconds: 90));
    await pumpEventQueue();
    h.sent.clear();

    h.container.playback.restore(
      queueFromSession(_stopped()),
      positionMs: 42000,
      autoplay: true,
    );
    // The item before it is still the one loaded.
    final gateway = h.container.read(queueGatewayProvider);
    expect(gateway.snapshot()!.index, 1);
    expect(gateway.snapshot()!.positionMs, 42000);
    await pumpEventQueue();
    final reports = _ofType(h.sent, 'session-report').toList();
    expect(reports, isNotEmpty);
    for (final report in reports) {
      expect(report['positionMs'], 42000);
    }

    // And the next one from its start, not from where this one stood.
    h.container.read(queueControllerProvider.notifier).skipNext();
    expect(gateway.snapshot()!.index, 2);
    expect(gateway.snapshot()!.positionMs, 0);
  });

  test('a long track put back is reported at the place it keeps', () async {
    const longMs = 45 * 60 * 1000;
    final h = _build(
      items: [
        testItem(pidA),
        testItem(pidB, durationMs: longMs),
      ],
    );
    h.repo.playInfoDurations[pidB] = longMs;
    h.engine.mediaDuration = const Duration(milliseconds: longMs);
    // Heard on from the session's place on another device since.
    h.repo.playPositions[pidB] = 1200000;
    final session = _stopped(pids: const [pidA, pidB], durationMs: longMs);
    h.container.playback.restore(
      queueFromSession(session),
      positionMs: restorePosition(session),
    );
    await pumpEventQueue();
    final last = _ofType(h.sent, 'session-report').last;
    expect(last['playing'], isFalse);
    expect(last['positionMs'], 1200000);
  });

  test('where a window stands in its listing is no change of queue', () async {
    final h = _build();
    h.container.playback.play([
      testItem(pidA),
      testItem(pidB),
    ], source: _album.copyWith(rolling: true, cursor: 'c1'));
    await pumpEventQueue();
    h.container.read(queueControllerProvider.notifier).sealWindow();
    await Future<void>.delayed(const Duration(milliseconds: 500));
    expect(_queued(h.sent), hasLength(1));
  });

  test('a load names what it was playing from', () async {
    final h = _build();
    await _cmd(
      h,
      'load',
      args: {
        'itemPids': [pidA, pidB],
        'source': {'kind': 'playlist', 'label': 'Slow', 'pid': 'pl-1'},
      },
    );
    final source = h.container.queue.source;
    expect(source.kind, QueueSourceKind.playlist);
    expect(source.label, 'Slow');
    expect(source.pid, 'pl-1');
    expect(source.rolling, isFalse);
    expect(_queued(h.sent).single['source'], {
      'kind': 'playlist',
      'label': 'Slow',
      'pid': 'pl-1',
    });

    await _cmd(
      h,
      'set-queue',
      args: {
        'itemPids': [pidC],
      },
    );
    expect(h.container.queue.source, QueueSource.none);
  });

  for (final (how, empty) in <(String, void Function(QueueController))>[
    ('cleared', (queue) => queue.clear()),
    ('emptied of its last entry', (queue) => queue.removeAt(0)),
  ]) {
    test('a queue $how is reported gone, ended where it stood', () async {
      final h = _build();
      h.container.playback.play([testItem(pidA)], source: _album);
      await pumpEventQueue();
      _mirroring(h);
      expect(h.controller.mirrorSessionId, isNotNull);
      // Past what the last report said.
      await h.container.playback.transportSeek(const Duration(seconds: 42));
      final before = _ofType(h.sent, 'session-report').length;

      empty(h.container.read(queueControllerProvider.notifier));
      await pumpEventQueue();
      await Future<void>.delayed(const Duration(milliseconds: 500));

      final reports = _ofType(h.sent, 'session-report').skip(before).toList();
      expect(reports, hasLength(1));
      expect(reports.single['playing'], isFalse);
      expect(reports.single['index'], 0);
      expect(reports.single['positionMs'], 42000);
      expect(reports.single['itemPids'], isEmpty);
      expect(h.controller.mirrorSessionId, isNull);
    });
  }

  test('a paused scrub is reported once, where it was let go', () async {
    final h = _build();
    h.container.playback.play([testItem(pidA)], source: _album);
    await pumpEventQueue();
    h.engine.advance(const Duration(seconds: 60));
    await pumpEventQueue();
    final session = h.container.playback.liveSession!;
    await session.pause();
    await pumpEventQueue();
    final before = _ofType(h.sent, 'session-report').length;

    for (final seconds in [90, 120, 180]) {
      await session.seek(Duration(seconds: seconds));
      await Future<void>.delayed(const Duration(milliseconds: 100));
    }
    await Future<void>.delayed(const Duration(milliseconds: 500));
    final report = _ofType(h.sent, 'session-report').skip(before).single;
    expect(report['playing'], isFalse);
    expect(report['positionMs'], 180000);
    expect(report.containsKey('itemPids'), isFalse);

    // Previous at the front of a paused queue goes back to its start.
    await h.container.playback.previous();
    await Future<void>.delayed(const Duration(milliseconds: 500));
    expect(_ofType(h.sent, 'session-report').last['positionMs'], 0);
    expect(_ofType(h.sent, 'session-report'), hasLength(before + 2));
  });

  test('a seek while playing is reported before the next heartbeat', () async {
    final h = _build();
    h.container.playback.play([testItem(pidA)], source: _album);
    await pumpEventQueue();
    _mirroring(h);
    final before = _ofType(h.sent, 'session-report').length;
    await h.container.playback.liveSession!.seek(const Duration(seconds: 90));
    await Future<void>.delayed(const Duration(milliseconds: 500));
    var report = _ofType(h.sent, 'session-report').skip(before).single;
    expect(report['playing'], isTrue);
    expect(report['positionMs'], 90000);

    // A routed one is answered for at once, and not again.
    await _cmd(h, 'seek', args: {'positionMs': 30000});
    await Future<void>.delayed(const Duration(milliseconds: 500));
    report = _ofType(h.sent, 'session-report').skip(before + 1).single;
    expect(report['positionMs'], 30000);
  });

  for (final (how, breaks) in <(String, void Function(FakeRepository))>[
    ('will not load', (repo) {}),
    (
      'cannot be asked for',
      (repo) => repo.playInfoError = const WaxDeckApiException(
        code: 'transport',
        message: 'offline',
      ),
    ),
  ]) {
    test('a tapped item that $how is reported as not playing', () async {
      final h = _build();
      h.container.playback.play([
        testItem(pidA),
        testItem(pidB),
      ], source: _album);
      await pumpEventQueue();
      h.engine.advance(const Duration(seconds: 60));
      await pumpEventQueue();

      h.engine.failEveryLoad = true;
      breaks(h.repo);
      h.container.playback.play([testItem(pidC)], source: QueueSource.none);
      await pumpEventQueue();
      await Future<void>.delayed(const Duration(milliseconds: 500));
      expect(h.container.read(nowPlayingProvider).error, isNotNull);

      // The queue it was tapped into, not where the one before it stood.
      expect(_queued(h.sent).last['itemPids'], [pidC]);
      final last = _ofType(h.sent, 'session-report').last;
      expect(last['playing'], isFalse);
      expect(last['index'], 0);
      expect(last['positionMs'], 0);
      final sent = _ofType(h.sent, 'session-report').length;

      // Played again it is reported playing, its queue already told.
      h.engine.failEveryLoad = false;
      h.repo.playInfoError = null;
      h.container.playback.resume();
      await pumpEventQueue();
      final after = _ofType(h.sent, 'session-report').skip(sent).toList();
      expect(after.last['playing'], isTrue);
      expect(after.every((r) => r['itemPids'] == null), isTrue);
    });
  }

  test('a stream that breaks is reported stopped where it broke', () async {
    final h = _build();
    h.container.playback.play([testItem(pidA)], source: _album);
    await pumpEventQueue();
    h.engine.advance(const Duration(seconds: 42));
    await pumpEventQueue();
    h.repo.playInfoError = const WaxDeckApiException(
      code: 'transport',
      message: 'offline',
    );
    h.engine.failPlayback();
    await pumpEventQueue();
    expect(h.container.read(nowPlayingProvider).error, isNotNull);
    final last = _ofType(h.sent, 'session-report').last;
    expect(last['playing'], isFalse);
    expect(last['positionMs'], 42000);
  });

  test('a file skipped past is no stop', () async {
    final h = _build();
    h.engine.failNextLoad = true;
    h.container.playback.play([testItem(pidA), testItem(pidB)], source: _album);
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains(pidB));
    final reports = _ofType(h.sent, 'session-report');
    expect(reports.map((r) => r['playing']), everyElement(isTrue));
    expect(reports.last['index'], 1);
  });

  group('a client told its session is over', () {
    void ended(ConnectBus bus, {String id = 'ps-1'}) => bus.handleFrame({
      'type': 'session',
      'session': <String, Object?>{
        'id': id,
        'mine': true,
        'authority': 'mirror',
        'ended': true,
      },
    });

    testWidgets('goes on reporting what plays here, its queue first', (
      tester,
    ) async {
      final h = _build();
      h.container.playback.play([testItem(pidA)], source: _album);
      await tester.pump();
      _mirroring(h);
      expect(_queued(h.sent), hasLength(1));

      ended(h.bus);
      expect(h.controller.mirrorSessionId, isNull);
      final before = _ofType(h.sent, 'session-report').length;
      await tester.pump(const Duration(seconds: 3));
      expect(_ofType(h.sent, 'session-report'), hasLength(before));
      await tester.pump(const Duration(seconds: 2));
      final next = _ofType(h.sent, 'session-report').skip(before).single;
      expect(next['playing'], isTrue);
      expect(next['itemPids'], [pidA]);
      expect((next['source'] as Map?)?['pid'], 'al-1');

      _mirroring(h, id: 'ps-2');
      expect(h.controller.mirrorSessionId, 'ps-2');
      await tester.pump(const Duration(seconds: 5));
      expect(_queued(h.sent), hasLength(2));
    });

    testWidgets('while paused says nothing until it is played', (tester) async {
      final h = _build();
      h.container.playback.play([testItem(pidA)], source: _album);
      await tester.pump();
      _mirroring(h);
      await h.container.playback.transportPause();
      await tester.pump();
      ended(h.bus);
      final before = _ofType(h.sent, 'session-report').length;
      await tester.pump(const Duration(seconds: 11));
      expect(_ofType(h.sent, 'session-report'), hasLength(before));
      await h.container.playback.transportPlay();
      await tester.pump();
      expect(_ofType(h.sent, 'session-report').last['itemPids'], [pidA]);
    });

    testWidgets('still stops for the device that took it', (tester) async {
      // Its report crossed the transfer, so it was answered before the stop
      // that ends its playback came.
      final h = _build();
      h.container.playback.play([testItem(pidA)], source: _album);
      await tester.pump();
      _mirroring(h);
      ended(h.bus);
      h.bus.handleFrame({
        'type': 'endpoint-cmd',
        'id': 'e1',
        'sessionId': 'ps-1',
        'verb': 'stop',
      });
      await tester.pump();
      expect(_ofType(h.sent, 'cmd-result').single['ok'], isTrue);
      expect(h.engine.playing, isFalse);
      expect(h.container.queue.isEmpty, isTrue);
      final before = _ofType(h.sent, 'session-report').length;
      await tester.pump(const Duration(seconds: 15));
      expect(_ofType(h.sent, 'session-report'), hasLength(before));
    });
  });

  test('a queue that moved away has nothing left to report', () async {
    final h = _build();
    h.container.playback.play([testItem(pidA)], source: _album);
    await pumpEventQueue();
    _mirroring(h);
    var before = _ofType(h.sent, 'session-report').length;
    await h.controller.handedOff();
    await pumpEventQueue();
    expect(_ofType(h.sent, 'session-report').length, before, reason: 'handoff');

    h.container.playback.play([testItem(pidB)], source: _album);
    await pumpEventQueue();
    _mirroring(h);
    before = _ofType(h.sent, 'session-report').length;
    await _cmd(h, 'stop');
    expect(_ofType(h.sent, 'session-report').length, before, reason: 'stop');

    h.container.playback.play([testItem(pidC)], source: _album);
    await pumpEventQueue();
    _mirroring(h);
    before = _ofType(h.sent, 'session-report').length;
    await h.container
        .read(radioPlaybackProvider.notifier)
        .play(
          RadioStation(
            pid: 'rs-1',
            name: 'Nightjar FM',
            streamUrl: 'https://stream.example/rs-1',
            createdAt: DateTime.utc(2026, 7, 1),
          ),
        );
    await pumpEventQueue();
    h.container.read(queueControllerProvider.notifier).clear();
    await pumpEventQueue();
    expect(_ofType(h.sent, 'session-report').length, before, reason: 'radio');
  });

  test('an unknown verb answers ok false', () async {
    final h = _build();
    await _cmd(h, 'levitate', id: 'e9');
    final result = _ofType(h.sent, 'cmd-result').single;
    expect(result['id'], 'e9');
    expect(result['ok'], isFalse);
  });
}
