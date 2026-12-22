import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/connect/queue_gateway.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/queue/queue_continuation.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/settings/client_prefs.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

import 'app_host.dart';
import 'fakes.dart';

const _a = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';
const _b = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKB';
const _mixed = 'tr-01JZX5N8QW3F4V9T2B7KDMIXED1';
const _book = 'tr-01JZX5N8QW3F4V9T2B7KDBOOK01';
const _episode = 'tr-01JZX5N8QW3F4V9T2B7KDEP0001';

const _album = QueueSource(
  kind: QueueSourceKind.album,
  label: 'Kind of Blue',
  pid: 'al-1',
);

/// A container with the continuation bound the way the signed-in shell
/// binds it, so the queue's own notifications reach it.
({ProviderContainer container, FakeRepository repo}) _harness({
  List<ItemSummary>? items,
  FakeEngine? engine,
}) {
  final repo = FakeRepository(
    items:
        items ??
        <ItemSummary>[
          testItem(_a),
          testItem(_b),
          testItem(_mixed),
          testItem(_book, mediaType: MediaType.audiobook),
        ],
  );
  final container = appContainer(
    repo: repo,
    engine: engine,
    settings: MemoryClientSettingsStore(),
  );
  final sub = container.listen(queueContinuationProvider, (_, _) {});
  addTearDown(sub.close);
  return (container: container, repo: repo);
}

extension on ProviderContainer {
  NowPlayingController get playback => read(nowPlayingProvider.notifier);
  QueueController get queue => read(queueControllerProvider.notifier);
  QueueState get queueState => read(queueControllerProvider);
}

void main() {
  late InstantMix mix;

  setUp(() {
    mix = InstantMix(
      basis: MixBasis.sonic,
      items: <ItemSummary>[testItem(_mixed)],
    );
  });

  test('the mirror hears a mix once playback is on what was added', () async {
    final h = _harness();
    h.repo.instantMixResult = mix;
    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();
    QueueSource told() =>
        h.container.read(queueGatewayProvider).snapshot()!.source;

    expect(told().kind, QueueSourceKind.album, reason: 'still on the album');
    await h.container.playback.next();
    await pumpEventQueue();
    expect(h.container.queueState.currentPid, _mixed);
    expect(told().wire?.kind, 'mix');
    expect(told().wire?.label, isNull);
    expect(told().wire?.pid, isNull);
    expect(h.container.queueState.source.sameAs(_album), isTrue);

    await h.container.playback.previous();
    await pumpEventQueue();
    expect(told().kind, QueueSourceKind.album);
  });

  test('a music queue that runs out keeps going', () async {
    final h = _harness();
    h.repo.instantMixResult = mix;

    // One track from a shelf is the case the report named: its
    // `unplayed` is zero the moment it starts.
    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();

    expect(h.container.queueState.pids, <String>[_a, _mixed]);
    // And the appended entry is marked, which is what the queue surface
    // draws its divider above.
    expect(h.container.read(queueContinuationProvider), {
      h.container.queueState.entries.last,
    });
  });

  test(
    'a lone track that cannot play says so before the mix takes over',
    () async {
      final engine = FakeEngine()
        ..failNextLoad = true
        ..loadFault = MediaFault.source;
      final h = _harness(engine: engine);
      h.repo.instantMixResult = mix;
      final raised = <ShellMessage>[];
      h.container.listen(shellMessagesProvider, (_, next) {
        if (next != null) raised.add(next);
      });

      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();

      final l10n = AppLocalizationsEn();
      final skipped = l10n.playerSkippedUnplayable(testItem(_a).title);
      expect(h.container.queueState.currentPid, _mixed);
      expect(raised.map((m) => m.resolve(l10n)), contains(skipped));
      expect(
        h.container.read(shellMessagesProvider)?.resolve(l10n),
        skipped,
        reason: 'nothing the mix starts says anything over it',
      );
    },
  );

  test(
    'a lone track that failed before its mix arrived moves on to it',
    () async {
      final engine = FakeEngine()
        ..failNextLoad = true
        ..loadFault = MediaFault.source;
      final h = _harness(engine: engine);
      h.repo.instantMixResult = mix;
      final gate = Completer<void>();
      h.repo.instantMixGate = gate;
      final raised = <ShellMessage>[];
      h.container.listen(shellMessagesProvider, (_, next) {
        if (next != null) raised.add(next);
      });

      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.container.queueState.currentPid, _a, reason: 'nothing follows');

      gate.complete();
      await pumpEventQueue();
      await pumpEventQueue();

      final l10n = AppLocalizationsEn();
      expect(h.container.queueState.currentPid, _mixed);
      expect(
        h.container.read(shellMessagesProvider)?.resolve(l10n),
        l10n.playerSkippedUnplayable(testItem(_a).title),
      );
    },
  );

  test('a lone track put back paused waits paused on the mix that follows '
      'it', () async {
    final engine = FakeEngine()
      ..failNextLoad = true
      ..loadFault = MediaFault.source;
    final h = _harness(engine: engine);
    h.repo.instantMixResult = mix;
    final gate = Completer<void>();
    h.repo.instantMixGate = gate;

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
          sourcePid: 'al-1',
          nextQueueId: 1,
          updatedAt: DateTime.utc(2026, 7, 25),
        ),
      ),
    );
    await pumpEventQueue();
    await pumpEventQueue();
    gate.complete();
    await pumpEventQueue();
    await pumpEventQueue();

    expect(h.container.queueState.currentPid, _mixed);
    expect(engine.playing, isFalse, reason: 'nobody pressed play');
  });

  test(
    'repeat all over a lone track that cannot play keeps its pane',
    () async {
      final engine = FakeEngine()
        ..failNextLoad = true
        ..loadFault = MediaFault.source;
      final h = _harness(engine: engine);
      h.container.read(keepPlayingSimilarProvider.notifier).set(false);
      final raised = <ShellMessage>[];
      h.container.listen(shellMessagesProvider, (_, next) {
        if (next != null) raised.add(next);
      });
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      expect(h.container.read(nowPlayingProvider).error, isNotNull);

      h.container.queue.setRepeat(QueueRepeat.all);
      await pumpEventQueue();
      await pumpEventQueue();

      final l10n = AppLocalizationsEn();
      expect(h.container.read(nowPlayingProvider).error, isNotNull);
      expect(
        raised.map((m) => m.resolve(l10n)),
        isNot(contains(l10n.playerSkippedUnplayable(testItem(_a).title))),
      );
    },
  );

  test('a retry that played is never skipped when the mix lands', () async {
    final engine = FakeEngine()
      ..failNextLoad = true
      ..loadFault = MediaFault.source;
    final h = _harness(engine: engine);
    h.repo.instantMixResult = mix;
    final gate = Completer<void>();
    h.repo.instantMixGate = gate;

    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();
    await pumpEventQueue();
    h.container.playback.resume();
    await pumpEventQueue();
    await pumpEventQueue();
    expect(engine.playing, isTrue);

    gate.complete();
    await pumpEventQueue();
    await pumpEventQueue();
    expect(h.container.queueState.currentPid, _a);
  });

  test('the mix does not repeat anything the queue held', () async {
    final h = _harness();
    h.repo.instantMixResult = mix;

    // The whole queue, played history included: the continuation runs
    // standing on the last entry, and the seed's nearest neighbours are
    // what just played - excluding only the upcoming side would loop a
    // small library's album straight back with repeat off.
    h.container.playback.play(
      [testItem(_a), testItem(_b)],
      source: _album,
      startIndex: 1,
    );
    await pumpEventQueue();

    expect(h.repo.instantMixCalls, hasLength(1));
    expect(h.repo.instantMixCalls.single.seedPid, _b);
    expect(h.repo.instantMixCalls.single.excludePids, <String>[_a, _b]);
  });

  test('turned off, the queue ends where it was built to end', () async {
    final h = _harness();
    h.repo.instantMixResult = mix;
    h.container.read(keepPlayingSimilarProvider.notifier).set(false);

    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();

    expect(h.repo.instantMixCalls, isEmpty);
    expect(h.container.queueState.pids, <String>[_a]);
  });

  test('a rolling window refills itself instead', () async {
    final h = _harness();
    h.repo.instantMixResult = mix;

    h.container.playback.play(
      [testItem(_a)],
      source: const QueueSource(
        kind: QueueSourceKind.library,
        label: '',
        rolling: true,
      ),
    );
    await pumpEventQueue();

    expect(h.repo.instantMixCalls, isEmpty);
  });

  test('repeat-all loops rather than growing', () async {
    final h = _harness();
    h.repo.instantMixResult = mix;
    // Set before the queue is built: `unplayed` is zero on the last
    // track whatever the repeat mode is, so the continuation would fire
    // on the first notification otherwise.
    h.container.queue.setRepeat(QueueRepeat.all);

    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    h.container.queue.jumpTo(1);
    await pumpEventQueue();

    expect(h.repo.instantMixCalls, isEmpty);
    expect(h.container.queueState.pids, <String>[_a, _b]);
  });

  test('spoken word is left alone', () async {
    final h = _harness();
    h.repo.instantMixResult = mix;

    h.container.playback.play([
      testItem(_book, mediaType: MediaType.audiobook),
    ], source: const QueueSource(kind: QueueSourceKind.book, label: 'A Book'));
    await pumpEventQueue();

    expect(h.repo.instantMixCalls, isEmpty);
    expect(h.container.queueState.pids, <String>[_book]);
  });

  test('an episode is left alone too', () async {
    final h = _harness(
      items: <ItemSummary>[
        testItem(_a),
        testItem(_episode, mediaType: MediaType.podcast),
      ],
    );
    h.repo.instantMixResult = mix;

    h.container.playback.play(
      [testItem(_episode, mediaType: MediaType.podcast)],
      source: const QueueSource(
        kind: QueueSourceKind.single,
        label: 'An Episode',
      ),
    );
    await pumpEventQueue();

    expect(h.repo.instantMixCalls, isEmpty);
    expect(h.container.queueState.pids, <String>[_episode]);
  });

  test('a mix answer appends only its music', () async {
    // The server builds mixes from tracks alone; what is appended behind
    // music is held to that here as well.
    final h = _harness(
      items: <ItemSummary>[
        testItem(_a),
        testItem(_mixed),
        testItem(_book, mediaType: MediaType.audiobook),
        testItem(_episode, mediaType: MediaType.podcast),
      ],
    );
    h.repo.instantMixResult = InstantMix(
      basis: MixBasis.metadata,
      items: <ItemSummary>[
        testItem(_book, mediaType: MediaType.audiobook),
        testItem(_mixed),
        testItem(_episode, mediaType: MediaType.podcast),
      ],
    );

    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();

    expect(h.container.queueState.pids, <String>[_a, _mixed]);
  });

  test('a restored queue continues without knowing what it played', () async {
    final h = _harness();
    h.repo.instantMixResult = mix;

    // A queue adopted whole: nothing has resolved the entry before the
    // current one, so nothing knows it was music. Asking the whole queue
    // rather than the seed is what used to leave a resumed session
    // stopping dead where a fresh one carried on.
    h.container.playback.restore(
      QueueState.fromStored(
        StoredQueue(
          entries: const <StoredQueueEntry>[
            StoredQueueEntry(queueId: 'q0', pid: _a, sourceRank: 0),
            StoredQueueEntry(queueId: 'q1', pid: _b, sourceRank: 1),
          ],
          currentIndex: 1,
          shuffled: false,
          repeat: 'off',
          sourceKind: 'album',
          sourceLabel: 'Kind of Blue',
          nextQueueId: 2,
          updatedAt: DateTime.utc(2026, 8, 22),
        ),
      ),
    );
    await pumpEventQueue();

    expect(h.container.playback.summaryFor(_a), isNull);
    expect(h.repo.instantMixCalls, hasLength(1));
    expect(h.container.queueState.pids, <String>[_a, _b, _mixed]);
  });

  test('switching it on continues a queue that has already run out', () async {
    final h = _harness();
    h.repo.instantMixResult = mix;
    h.container.read(keepPlayingSimilarProvider.notifier).set(false);

    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();
    expect(h.repo.instantMixCalls, isEmpty);

    // The moment the switch is most likely to be reached is the moment
    // the music has just stopped - and a queue that has run out sends no
    // further notification, so the switch has to be its own trigger.
    h.container.read(keepPlayingSimilarProvider.notifier).set(true);
    await pumpEventQueue();

    expect(h.repo.instantMixCalls, hasLength(1));
    expect(h.container.queueState.pids, <String>[_a, _mixed]);
  });

  test('a queue replaced mid-request is continued in its turn', () async {
    final h = _harness();
    h.repo.instantMixResult = mix;

    h.container.playback.play([testItem(_a)], source: _album);
    // Replaced before the first mix lands: that mix is for a queue that
    // is gone and is dropped on arrival, and the queue standing now has
    // run out too - with nothing left to notify anyone about it.
    h.container.playback.play([testItem(_b)], source: _album);
    await pumpEventQueue();

    expect(h.container.queueState.pids, <String>[_b, _mixed]);
    expect(h.repo.instantMixCalls.last.seedPid, _b);
  });

  test('a mix that comes back empty does not retry in a loop', () async {
    final h = _harness();
    h.repo.instantMixResult = const InstantMix(basis: MixBasis.sonic);

    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();
    // The queue cannot move on its own once it has run out, so every
    // later notification would be another attempt without the block.
    h.container.queue.setShuffle(true);
    await pumpEventQueue();

    expect(h.repo.instantMixCalls, hasLength(1));
  });
}
