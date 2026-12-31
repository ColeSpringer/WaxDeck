import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/library/list_order.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_refiller.dart';
import 'package:waxdeck/src/queue/queue_source_pager.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import 'app_host.dart';
import 'fakes.dart';

const _genre = QueueSource(
  kind: QueueSourceKind.genre,
  label: 'Jazz',
  pid: 'ge-1',
  rolling: true,
  cursor: 'c-1',
);

List<String> _tracks(int count, {int from = 0}) => [
  for (var i = from; i < from + count; i++) 'tr-$i',
];

/// A pager whose answers a test writes, and which records what it was
/// asked. Standing in for the network, so the refill's own decisions -
/// when to draw, when to stop, what a failure costs - are what is under
/// test.
class _FakePager implements QueueSourcePager {
  _FakePager(this.answers);

  /// Answered in order; the last one repeats once the list runs out.
  final List<Object?> answers;
  final List<({String cursor, String? afterPid})> asks = [];
  var _at = 0;

  @override
  Future<QueueDraw?> draw(QueueSource source, {String? afterPid}) async {
    asks.add((cursor: source.cursor, afterPid: afterPid));
    final answer = answers[_at < answers.length ? _at : answers.length - 1];
    _at++;
    if (answer is Object && answer is! QueueDraw) throw answer;
    return answer as QueueDraw?;
  }
}

void main() {
  /// A container with the refiller held open the way the signed-in
  /// scope holds it: it is auto-disposing, so a container that only read
  /// it once would drop it before the queue ever drained.
  ProviderContainer harness(QueueSourcePager pager) {
    final container = appContainer(
      extra: [queueSourcePagerProvider.overrideWithValue(pager)],
    );
    final subscription = container.listen(queueRefillProvider, (_, _) {});
    addTearDown(subscription.close);
    return container;
  }

  group('the refiller', () {
    test('a draining window draws more of its scope', () async {
      final pager = _FakePager([
        QueueDraw(pids: _tracks(4, from: 5), cursor: 'c-2', more: true),
      ]);
      final container = harness(pager);
      final queue = container.read(queueControllerProvider.notifier);

      queue.playNow(_tracks(5), source: _genre);
      await pumpEventQueue();

      expect(container.read(queueControllerProvider).pids, _tracks(9));
      expect(container.read(queueControllerProvider).source.cursor, 'c-2');
      expect(pager.asks.single.cursor, 'c-1');
    });

    test('a window with plenty ahead of it is left alone', () async {
      final pager = _FakePager([
        const QueueDraw(pids: [], cursor: '', more: true),
      ]);
      final container = harness(pager);
      final queue = container.read(queueControllerProvider.notifier);

      queue.playNow(_tracks(kQueueRefillLead + 5), source: _genre);
      await pumpEventQueue();

      expect(pager.asks, isEmpty);
    });

    test('a queue that is not a window is never drawn against', () async {
      final pager = _FakePager([
        const QueueDraw(pids: [], cursor: '', more: true),
      ]);
      final container = harness(pager);
      final queue = container.read(queueControllerProvider.notifier);

      queue.playNow(
        _tracks(3),
        source: const QueueSource(
          kind: QueueSourceKind.album,
          label: 'Kind of Blue',
        ),
      );
      await pumpEventQueue();

      expect(pager.asks, isEmpty);
    });

    test('a scope with nothing left seals the window', () async {
      final pager = _FakePager([
        const QueueDraw(pids: [], cursor: '', more: false),
      ]);
      final container = harness(pager);
      final queue = container.read(queueControllerProvider.notifier);

      queue.playNow(_tracks(3), source: _genre);
      await pumpEventQueue();

      expect(container.read(queueControllerProvider).source.rolling, isFalse);
      expect(pager.asks, hasLength(1));
    });

    test('a source nothing can page seals the window once', () async {
      final pager = _FakePager([null]);
      final container = harness(pager);
      final queue = container.read(queueControllerProvider.notifier);

      queue.playNow(_tracks(3), source: _genre);
      await pumpEventQueue();
      queue.jumpTo(1);
      await pumpEventQueue();

      expect(container.read(queueControllerProvider).source.rolling, isFalse);
      expect(pager.asks, hasLength(1));
    });

    test('an empty page moves on rather than giving up', () async {
      final pager = _FakePager([
        const QueueDraw(pids: [], cursor: 'c-2', more: true),
        QueueDraw(pids: _tracks(2, from: 3), cursor: 'c-3', more: true),
      ]);
      final container = harness(pager);
      final queue = container.read(queueControllerProvider.notifier);

      queue.playNow(_tracks(3), source: _genre);
      await pumpEventQueue();

      expect(container.read(queueControllerProvider).pids, _tracks(5));
      expect(pager.asks.map((a) => a.cursor), ['c-1', 'c-2']);
    });

    test('a run of empty pages stops rather than walking the scope', () async {
      final pager = _FakePager([
        const QueueDraw(pids: [], cursor: 'c-x', more: true),
      ]);
      final container = harness(pager);
      final queue = container.read(queueControllerProvider.notifier);

      queue.playNow(_tracks(3), source: _genre);
      await pumpEventQueue();

      expect(pager.asks.length, lessThanOrEqualTo(5));
    });

    test(
      'a failed draw waits for the next entry before trying again',
      () async {
        final pager = _FakePager([
          const WaxDeckApiException(code: 'internal', message: 'down'),
          QueueDraw(pids: _tracks(2, from: 3), cursor: 'c-2', more: true),
        ]);
        final container = harness(pager);
        final queue = container.read(queueControllerProvider.notifier);

        queue.playNow(_tracks(3), source: _genre);
        await pumpEventQueue();
        expect(pager.asks, hasLength(1));

        // An edit that leaves the queue on the same entry does not retry.
        queue.setRepeat(QueueRepeat.all);
        await pumpEventQueue();
        expect(pager.asks, hasLength(1));

        // Moving on does.
        queue.jumpTo(1);
        await pumpEventQueue();
        expect(pager.asks, hasLength(2));
        expect(container.read(queueControllerProvider).pids, _tracks(5));
      },
    );

    test(
      'the draw is placed by the frontier when there is no cursor',
      () async {
        final pager = _FakePager([
          QueueDraw(pids: _tracks(2, from: 5), cursor: 'c-2', more: true),
        ]);
        final container = harness(pager);
        final queue = container.read(queueControllerProvider.notifier);

        // An ordered window cut short of what its caller had loaded keeps
        // no cursor, so the frontier entry is how the draw finds its place.
        queue.playNow(
          _tracks(kQueueCap + 20),
          source: const QueueSource(
            kind: QueueSourceKind.genre,
            label: 'Jazz',
            pid: 'ge-1',
            rolling: true,
            cursor: 'c-1',
          ),
        );
        queue.jumpTo(kQueueCap - 1);
        await pumpEventQueue();

        expect(pager.asks.last.cursor, isEmpty);
        expect(pager.asks.last.afterPid, 'tr-${kQueueCap - 1}');
      },
    );
  });

  group('the repository pager', () {
    RepositoryQueueSourcePager pagerOver(FakeRepository repository) =>
        RepositoryQueueSourcePager(repository);

    test('a bucket draws its facet from the cursor it was given', () async {
      final repository = FakeRepository();
      repository.facetItems['genre ge-1'] = [
        for (var i = 0; i < 250; i++) testItem('tr-$i'),
      ];
      final draw = await pagerOver(repository).draw(
        const QueueSource(
          kind: QueueSourceKind.genre,
          label: 'Jazz',
          pid: 'ge-1',
          rolling: true,
          cursor: '100',
        ),
      );

      expect(draw!.pids.first, 'tr-100');
      expect(draw.pids, hasLength(kQueueDrawSize));
      expect(draw.more, isTrue);
      expect(repository.facetDrills.last, ('genre', 'ge-1'));
    });

    test('an unscoped bucket draw keeps its music alone', () async {
      // A source stored before sources named their scope pages under no
      // scope, so its cursor does too; what it draws is music.
      final repository = FakeRepository();
      repository.facetItems['artist 1'] = [
        testItem('tr-1'),
        testItem('bk-1', mediaType: MediaType.audiobook),
        testItem('ep-1', mediaType: MediaType.podcast),
        testItem('tr-2'),
      ];
      final draw = await pagerOver(repository).draw(
        const QueueSource(
          kind: QueueSourceKind.artist,
          label: 'Miles',
          pid: 'ar-1',
          rolling: true,
          cursor: '0',
        ),
      );

      expect(draw!.pids, ['tr-1', 'tr-2']);
    });

    // The scope a source names is the one its cursor was minted under:
    // the listing that minted it stamps it, whatever the handle looks
    // like.
    QueueSource stamped(MediaType? mediaType, {int? seed}) => QueueSource(
      kind: QueueSourceKind.genre,
      label: 'Jazz',
      pid: 'ge-1',
      rolling: true,
      cursor: '0',
      seed: seed,
      mediaType: mediaType,
    );

    test('a books-scoped bucket keeps its books', () async {
      final repository = FakeRepository();
      repository.facetItems['genre ge-1'] = [
        testItem('tr-1'),
        testItem('bk-1', mediaType: MediaType.audiobook),
        testItem('ep-1', mediaType: MediaType.podcast),
      ];
      final draw = await pagerOver(repository)
          .draw(stamped(MediaType.audiobook));

      expect(draw!.pids, ['bk-1']);
    });

    test('a bucket draws under the scope its source names', () async {
      final repository = FakeRepository();
      final pager = pagerOver(repository);
      for (final mediaType in <MediaType?>[
        null,
        MediaType.music,
        MediaType.audiobook,
      ]) {
        await pager.draw(stamped(mediaType));
      }

      expect(
        repository.listItemsCalls.map((call) => call.mediaType).toList(),
        <MediaType?>[null, MediaType.music, MediaType.audiobook],
      );
    });

    test('a seeded bucket draws under the scope its shuffle paged', () async {
      final repository = FakeRepository();
      final pager = pagerOver(repository);
      for (final mediaType in <MediaType?>[
        null,
        MediaType.music,
        MediaType.audiobook,
      ]) {
        await pager.draw(stamped(mediaType, seed: 7));
      }

      expect(
        repository.browseCalls.map((call) => call.mediaType).toList(),
        <MediaType?>[null, MediaType.music, MediaType.audiobook],
      );
    });

    test(
      'a seeded window with no cursor places itself in its permutation',
      () async {
        // What a shuffle of an unscoped listing leaves: the play scoped it
        // to the kind it plays and dropped the cursor the unscoped page
        // minted, so the draw finds the frontier in the scoped permutation
        // and goes on from there, rather than walking it from its head.
        final repository = FakeRepository();
        repository.facetItems['genre ge-1'] = [
          for (var i = 0; i < 30; i++)
            i.isOdd
                ? testItem('bk-$i', mediaType: MediaType.audiobook)
                : testItem('tr-$i'),
        ];
        final draw = await pagerOver(repository).draw(
          const QueueSource(
            kind: QueueSourceKind.genre,
            label: 'Jazz',
            pid: 'ge-1',
            rolling: true,
            seed: 7,
            mediaType: MediaType.music,
          ),
          afterPid: 'tr-20',
        );

        expect(draw!.pids, ['tr-22', 'tr-24', 'tr-26', 'tr-28']);
        expect(draw.seed, 7);
        expect(
          repository.listItemsCalls.map((call) => call.mediaType).toSet(),
          {MediaType.music},
        );
      },
    );

    test('a restored window places itself where its listing stood', () async {
      // The queue's tail is a hand add; the source remembers the last
      // listing item the queue took, and a restore keeps it.
      final repository = FakeRepository();
      repository.facetItems['genre ge-1'] = [
        for (var i = 0; i < 30; i++) testItem('tr-$i'),
      ];
      const source = QueueSource(
        kind: QueueSourceKind.genre,
        label: 'Jazz',
        pid: 'ge-1',
        rolling: true,
        mediaType: MediaType.music,
        listedThrough: 'tr-9',
      );
      final stored = QueueState(
        entries: const [
          QueueEntry(queueId: 'q0', pid: 'tr-9'),
          QueueEntry(queueId: 'q1', pid: 'tr-20'),
        ],
        sourceOrder: const ['q0', 'q1'],
        currentIndex: 0,
        shuffled: false,
        repeat: QueueRepeat.off,
        source: source,
        nextQueueId: 2,
      ).toStored(updatedAt: DateTime.utc(2026, 11, 22));
      final restored = QueueState.fromStored(stored);
      expect(restored.source, source);

      final draw = await pagerOver(repository)
          .draw(restored.source, afterPid: restored.frontierPid);

      expect(draw!.pids.first, 'tr-10');
    });

    test('a recorded listing item that has left the listing places the '
        'draw after the queue\'s frontier', () async {
      // tr-9 was deleted; the recheck dropped it, so the queue's frontier
      // moved back to tr-8.
      final repository = FakeRepository();
      repository.facetItems['genre ge-1'] = [
        for (var i = 0; i < 30; i++)
          if (i != 9) testItem('tr-$i'),
      ];
      final draw = await pagerOver(repository).draw(
        const QueueSource(
          kind: QueueSourceKind.genre,
          label: 'Jazz',
          pid: 'ge-1',
          rolling: true,
          mediaType: MediaType.music,
          listedThrough: 'tr-9',
        ),
        afterPid: 'tr-8',
      );

      expect(draw!.pids.first, 'tr-10');
    });

    test('a recorded listing item converted to another kind places the '
        'draw after the queue\'s frontier', () async {
      // tr-9 became an audiobook: it answers as bk-9, outside the music
      // scope the draw asks under.
      final repository = FakeRepository();
      repository.facetItems['genre ge-1'] = [
        for (var i = 0; i < 30; i++)
          i == 9
              ? testItem('bk-$i', mediaType: MediaType.audiobook)
              : testItem('tr-$i'),
      ];
      final draw = await pagerOver(repository).draw(
        const QueueSource(
          kind: QueueSourceKind.genre,
          label: 'Jazz',
          pid: 'ge-1',
          rolling: true,
          mediaType: MediaType.music,
          listedThrough: 'tr-9',
        ),
        afterPid: 'tr-8',
      );

      expect(draw!.pids.first, 'tr-10');
      expect(draw.pids, isNot(contains('bk-9')));
    });

    test('an album longer than two queues plays from its first track to its '
        'last', () async {
      // The listing answers by title, which is not the order pressed.
      const count = 2 * kQueueCap + 100;
      const album = QueueSource(
        kind: QueueSourceKind.album,
        label: 'The Complete Works',
        pid: 'al-01ABC',
      );
      final repository = FakeRepository();
      repository.facetItems['album 01ABC'] = [
        for (var i = count; i > 0; i--) testItem('tr-$i', trackNumber: i),
      ];
      final container = harness(pagerOver(repository));
      final queue = container.read(queueControllerProvider.notifier);
      QueueState state() => container.read(queueControllerProvider);

      queue.playNow([for (var i = 1; i <= count; i++) 'tr-$i'], source: album);
      final played = <String>[state().currentPid!];
      while (state().currentIndex < state().length - 1) {
        queue.jumpTo(state().currentIndex + 1);
        await pumpEventQueue();
        played.add(state().currentPid!);
      }

      expect(played, [for (var i = 1; i <= count; i++) 'tr-$i']);
      expect(state().source.rolling, isFalse);
    });

    test('an album is drawn a few at a time, in its own order', () async {
      final repository = FakeRepository();
      repository.facetItems['album 01ABC'] = [
        for (var i = 620; i > 0; i--) testItem('tr-$i', trackNumber: i),
      ];
      QueueSource through(String pid) => QueueSource(
        kind: QueueSourceKind.album,
        label: 'The Collected Works',
        pid: 'al-01ABC',
        rolling: true,
        listedThrough: pid,
      );

      final first = await pagerOver(repository).draw(through('tr-500'));
      expect(first!.pids, [
        for (var i = 501; i < 501 + kQueueDrawSize; i++) 'tr-$i',
      ]);
      expect(first.more, isTrue);

      final last = await pagerOver(repository).draw(through('tr-600'));
      expect(last!.pids, [for (var i = 601; i <= 620; i++) 'tr-$i']);
      expect(last.more, isFalse);
    });

    test('an entity bucket drills by its key, not by its pid', () async {
      final repository = FakeRepository();
      repository.facetItems['artist 01ABC'] = [testItem('tr-1')];
      await pagerOver(repository).draw(
        const QueueSource(
          kind: QueueSourceKind.artist,
          label: 'Miles',
          pid: 'ar-01ABC',
          rolling: true,
          cursor: '0',
        ),
      );

      expect(repository.facetDrills.last, ('artist', '01ABC'));
    });

    test('a cursorless draw pages from the head to find its place', () async {
      final repository = FakeRepository();
      repository.facetItems['genre ge-1'] = [
        for (var i = 0; i < 900; i++) testItem('tr-$i'),
      ];
      final draw = await pagerOver(repository).draw(
        const QueueSource(
          kind: QueueSourceKind.genre,
          label: 'Jazz',
          pid: 'ge-1',
          rolling: true,
        ),
        afterPid: 'tr-620',
      );

      expect(draw!.pids.first, 'tr-621');
      expect(draw.more, isFalse);
    });

    test('a frontier the source no longer holds draws nothing', () async {
      final repository = FakeRepository();
      repository.facetItems['genre ge-1'] = [testItem('tr-1')];
      final draw = await pagerOver(repository).draw(
        const QueueSource(
          kind: QueueSourceKind.genre,
          label: 'Jazz',
          pid: 'ge-1',
          rolling: true,
        ),
        afterPid: 'tr-gone',
      );

      expect(draw, isNull);
    });

    test('a seeded library window walks the same permutation', () async {
      final repository = FakeRepository(
        items: [for (var i = 0; i < 300; i++) testItem('tr-$i')],
      );
      final draw = await pagerOver(repository).draw(
        const QueueSource(
          kind: QueueSourceKind.library,
          label: 'All music',
          rolling: true,
          cursor: '100',
          seed: 99,
        ),
      );

      expect(draw!.pids.first, 'tr-100');
      expect(repository.randomBrowses.single, (seed: 99, cursor: '100'));
    });

    test('a source with no listing behind it cannot be drawn from', () async {
      final repository = FakeRepository();
      final draw = await pagerOver(repository).draw(
        const QueueSource(
          kind: QueueSourceKind.mix,
          label: 'Instant mix',
          rolling: true,
          cursor: 'c-1',
        ),
      );

      expect(draw, isNull);
    });

    // Persisted cursors outlive a server upgrade, so a rejected one
    // reaches clients. Without the fallback the window blocks and the
    // rolling queue silently ends at its last entry.
    // Paging the bucket's listing shuffled each page among itself.
    // Scoped, it is one permutation over the whole.
    test('a seeded bucket draws the random list scoped to itself', () async {
      final repository = FakeRepository();
      repository.facetItems['genre ge-1'] = [
        for (var i = 0; i < 250; i++) testItem('tr-$i'),
      ];
      final draw = await pagerOver(repository).draw(
        const QueueSource(
          kind: QueueSourceKind.genre,
          label: 'Jazz',
          pid: 'ge-1',
          rolling: true,
          cursor: '0',
          seed: 42,
        ),
      );

      expect(draw, isNotNull);
      expect(repository.scopedBrowses.single, (
        facet: 'genre',
        facetKey: 'ge-1',
        seed: 42,
      ));
    });

    test('an unseeded bucket still pages its own listing', () async {
      // No seed is no shuffle.
      final repository = FakeRepository();
      repository.facetItems['genre ge-1'] = [
        for (var i = 0; i < 250; i++) testItem('tr-$i'),
      ];
      await pagerOver(repository).draw(
        const QueueSource(
          kind: QueueSourceKind.genre,
          label: 'Jazz',
          pid: 'ge-1',
          rolling: true,
          cursor: '0',
        ),
      );

      expect(repository.scopedBrowses, isEmpty);
      expect(repository.facetDrills.last, ('genre', 'ge-1'));
    });

    test('a refused cursor falls through to a placed draw', () async {
      final repository = FakeRepository();
      repository.facetItems['genre ge-1'] = [
        for (var i = 0; i < 900; i++) testItem('tr-$i'),
      ];
      repository.rejectedCursors.add('stale-cursor');
      final draw = await pagerOver(repository).draw(
        const QueueSource(
          kind: QueueSourceKind.genre,
          label: 'Jazz',
          pid: 'ge-1',
          rolling: true,
          cursor: 'stale-cursor',
        ),
        afterPid: 'tr-620',
      );

      expect(draw, isNotNull);
      expect(draw!.pids.first, 'tr-621');
    });

    test('a refused cursor on a browse-backed source places too', () async {
      // The seeded library window reads through browse rather than
      // listItems, and persists its cursor the same way.
      final repository = FakeRepository(
        items: [for (var i = 0; i < 900; i++) testItem('tr-$i')],
      );
      repository.rejectedCursors.add('stale-cursor');
      final draw = await pagerOver(repository).draw(
        const QueueSource(
          kind: QueueSourceKind.library,
          label: 'All music',
          rolling: true,
          cursor: 'stale-cursor',
          seed: 99,
        ),
        afterPid: 'tr-620',
      );

      expect(draw, isNotNull);
      expect(draw!.pids.first, 'tr-621');
    });

    test(
      'a refused cursor with no frontier seals rather than retries',
      () async {
        // A rejected cursor is permanently rejected, so rethrowing would
        // block the window and retry per track forever while it kept
        // claiming there was more. Null is what the no-cursor path answers
        // in the same spot, and it seals.
        final repository = FakeRepository();
        repository.facetItems['genre ge-1'] = [testItem('tr-1')];
        repository.rejectedCursors.add('stale-cursor');
        final draw = await pagerOver(repository).draw(
          const QueueSource(
            kind: QueueSourceKind.genre,
            label: 'Jazz',
            pid: 'ge-1',
            rolling: true,
            cursor: 'stale-cursor',
          ),
        );

        expect(draw, isNull);
      },
    );

    group('a queue from Recently added refills in that order', () {
      // Newest first is the other way round from the A to Z listing.
      FakeRepository newestFirst() {
        final tracks = [for (var i = 0; i < 900; i++) testItem('tr-$i')];
        return FakeRepository(items: tracks)
          ..browseLists[DiscoveryList.recentlyAdded] = tracks.reversed.toList();
      }

      QueueSource source({String cursor = '', String? listedThrough}) =>
          QueueSource(
            kind: QueueSourceKind.library,
            label: '',
            rolling: true,
            cursor: cursor,
            order: ListOrder.added,
            mediaType: MediaType.music,
            listedThrough: listedThrough,
          );

      test('from its cursor', () async {
        final repository = newestFirst();
        final draw = await pagerOver(repository).draw(source(cursor: '500'));

        expect(draw!.pids.first, 'tr-399');
        expect(draw.pids, hasLength(kQueueDrawSize));
        expect(repository.listItemsCalls, isEmpty);
      });

      test('placed again where its cursor is refused', () async {
        final repository = newestFirst()..rejectedCursors.add('stale');
        final draw = await pagerOver(repository)
            .draw(source(cursor: 'stale', listedThrough: 'tr-450'));

        expect(draw!.pids.first, 'tr-449');
        expect(repository.listItemsCalls, isEmpty);
      });

      test('after it was stored and read back', () {
        QueueState holding(QueueSource source) => QueueState.empty.copyWith(
          entries: const [QueueEntry(queueId: 'q0', pid: 'tr-400')],
          sourceOrder: const ['q0'],
          source: source,
        );
        QueueSource again(QueueSource source) => QueueState.fromStored(
          holding(source).toStored(updatedAt: DateTime.utc(2026)),
        ).source;

        for (final one in <QueueSource>[
          source(cursor: 'c-1', listedThrough: 'tr-400'),
          source(listedThrough: 'tr-400'),
          source(cursor: 'c-1'),
        ]) {
          expect(again(one), one);
        }
        // What was stored before a source named its order.
        final before = decodeQueueCursor('music@c-1~tr-400');
        expect(before.order, ListOrder.label);
        expect(before.cursor, 'c-1');
        expect(before.mediaType, MediaType.music);
        expect(before.listedThrough, 'tr-400');
      });

      test('through every draw of its window', () async {
        final repository = newestFirst();
        final container = harness(pagerOver(repository));
        final queue = container.read(queueControllerProvider.notifier);

        queue.playNow([
          for (var i = 899; i >= 400; i--) 'tr-$i',
        ], source: source(cursor: '500'));
        queue.jumpTo(kQueueCap - 1);
        await pumpEventQueue();
        queue.jumpTo(container.read(queueControllerProvider).length - 1);
        await pumpEventQueue();

        final state = container.read(queueControllerProvider);
        expect(state.pids.last, 'tr-200');
        expect(state.source.order, ListOrder.added);
        expect(repository.listItemsCalls, isEmpty);
      });
    });

    test('any other failure still throws', () async {
      // Only a rejected cursor is recoverable. Swallowing a transport
      // failure would seal a window that is merely offline.
      final repository = FakeRepository();
      repository.facetItems['genre ge-1'] = [testItem('tr-1')];
      repository.listError = const WaxDeckApiException(
        code: 'internal',
        message: 'the catalog is busy',
      );
      await expectLater(
        pagerOver(repository).draw(
          const QueueSource(
            kind: QueueSourceKind.genre,
            label: 'Jazz',
            pid: 'ge-1',
            rolling: true,
            cursor: 'c-1',
          ),
          afterPid: 'tr-1',
        ),
        throwsA(isA<WaxDeckApiException>()),
      );
    });
  });
}
