import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/downloads/held_covers.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_persistence.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

import 'app_host.dart';
import 'artwork_fixtures.dart';
import 'debug_prints.dart';
import 'fakes.dart';

const _album = QueueSource(
  kind: QueueSourceKind.album,
  label: 'Kind of Blue',
  pid: 'al-1',
);

/// A store that records what it was asked to do, so a test can tell one
/// coalesced write from three, and can refuse to write at all.
class RecordingQueueStore implements QueueStore {
  StoredQueue? saved;
  int saves = 0;
  int clears = 0;

  /// Stands in for a locked database or a full disk.
  bool failClears = false;

  @override
  Future<StoredQueue?> load() async => saved;

  @override
  Future<void> save(StoredQueue queue) async {
    saved = queue;
    saves++;
  }

  @override
  Future<void> clear() async {
    clears++;
    if (failClears) throw StateError('database is locked');
    saved = null;
  }
}

StoredQueue _storedTrack() => StoredQueue(
  entries: const [StoredQueueEntry(queueId: 'q0', pid: 'tr-A', sourceRank: 0)],
  currentIndex: 0,
  shuffled: false,
  repeat: 'off',
  sourceKind: 'album',
  sourceLabel: 'Kind of Blue',
  nextQueueId: 1,
  updatedAt: DateTime.utc(2026, 7, 25),
);

const _tick = Duration(milliseconds: 5);

Future<void> _settle() => Future<void>.delayed(_tick * 4);

ProviderContainer _container(
  RecordingQueueStore store, {
  MirrorDatabase? db,
  FakeRepository? repository,
}) {
  return appContainer(
    repo:
        repository ??
        FakeRepository(items: [testItem('tr-A'), testItem('tr-B')]),
    mirror: db,
    extra: [
      queueStoreProvider.overrideWithValue(store),
      queueSaveDebounceProvider.overrideWithValue(_tick),
    ],
  );
}

/// Mounts the persister the way the signed-in scope does: watched, so
/// it lives as long as the session rather than as long as one read.
QueuePersister _bind(ProviderContainer container) {
  final keepAlive = container.listen(queuePersistenceProvider, (_, _) {});
  addTearDown(keepAlive.close);
  return container.read(queuePersistenceProvider);
}

void main() {
  group('persisting', () {
    test('a run of edits settles into one write', () async {
      final store = RecordingQueueStore();
      final container = _container(store);
      _bind(container);
      final queue = container.read(queueControllerProvider.notifier);

      queue.playNow(['tr-A', 'tr-B', 'tr-C'], source: _album);
      queue.reorder(2, 0);
      queue.reorder(2, 1);
      expect(store.saves, 0);

      await _settle();
      expect(store.saves, 1);
      expect(
        [for (final e in store.saved!.entries) e.pid],
        ['tr-C', 'tr-B', 'tr-A'],
      );
      expect(store.saved!.sourceKind, 'album');
      expect(store.saved!.sourceLabel, 'Kind of Blue');
    });

    test('the empty queue a launch starts on is not written', () async {
      final store = RecordingQueueStore();
      final container = _container(store);
      _bind(container);
      final queue = container.read(queueControllerProvider.notifier);

      // Standing preferences can change before anything is queued; none
      // of that may erase the queue the launch is about to offer.
      queue.setRepeat(QueueRepeat.all);
      queue.setShuffle(true);
      await _settle();

      expect(store.saves, 0);
      expect(store.clears, 0);
    });

    test('emptying a queue that held something forgets it', () async {
      final store = RecordingQueueStore();
      final container = _container(store);
      _bind(container);
      final queue = container.read(queueControllerProvider.notifier);

      queue.playNow(['tr-A'], source: _album);
      await _settle();
      expect(store.saves, 1);

      queue.clear();
      await _settle();
      expect(store.clears, 1);
      expect(store.saved, isNull);
    });

    test('a pending write lands when the session ends', () async {
      final store = RecordingQueueStore();
      final container = _container(store);
      final persister = _bind(container);
      final queue = container.read(queueControllerProvider.notifier);

      queue.playNow(['tr-A'], source: _album);
      await persister.flush();

      expect(store.saves, 1);
      expect(store.saved!.entries.single.pid, 'tr-A');
    });

    test('signing out leaves nothing for the next account', () async {
      final store = RecordingQueueStore();
      final container = _container(store);
      _bind(container);
      final queue = container.read(queueControllerProvider.notifier);
      queue.playNow(['tr-A'], source: _album);
      queue.setRepeat(QueueRepeat.all);
      queue.setShuffle(true);
      await _settle();
      expect(store.saved, isNotNull);

      await container.read(authControllerProvider.notifier).signOutLocally();

      expect(container.read(queueControllerProvider).isEmpty, isTrue);
      expect(await store.load(), isNull);
      // Repeat and shuffle were the departing listener's preferences,
      // not the install's.
      expect(container.read(queueControllerProvider).repeat, QueueRepeat.off);
      expect(container.read(queueControllerProvider).shuffled, isFalse);
      // The queue is empty again, so an offer is free to build: it has
      // to find nothing, or the next account is asked whether to resume
      // an album it has never heard.
      expect(await container.read(queueRestoreProvider.future), isNull);
    });

    test('a store that will not clear cannot strand the sign-out', () async {
      final store = RecordingQueueStore()..failClears = true;
      final container = _container(store);
      _bind(container);
      container.read(queueControllerProvider.notifier).playNow([
        'tr-A',
      ], source: _album);
      await _settle();

      await container.read(authControllerProvider.notifier).signOutLocally();

      // The session is what matters: a queue left on disk is a stale
      // offer, a session left signed in is a dead credential the UI
      // keeps using.
      expect(
        container.read(authControllerProvider).value!.authenticated,
        isFalse,
      );
      expect(container.read(queueControllerProvider).isEmpty, isTrue);
    });

    test('a queue already playing when the binder mounts is written', () async {
      final store = RecordingQueueStore();
      final container = _container(store);
      // Queued before anything binds persistence: a Connect load, a
      // deep link, a restore accepted while the shell was mounting.
      container.read(queueControllerProvider.notifier).playNow([
        'tr-A',
      ], source: _album);

      _bind(container);
      await _settle();

      expect(store.saved!.entries.single.pid, 'tr-A');
    });

    test('a flush with nothing pending writes nothing', () async {
      final store = RecordingQueueStore();
      final container = _container(store);
      final persister = _bind(container);

      await persister.flush();
      expect(store.saves, 0);
      expect(store.clears, 0);
    });
  });

  group('restoring', () {
    test('nothing saved offers nothing', () async {
      final container = _container(RecordingQueueStore());

      expect(await container.read(queueRestoreProvider.future), isNull);
    });

    test('a saved queue comes back as an offer', () async {
      final store = RecordingQueueStore();
      final container = _container(store);
      _bind(container);
      final queue = container.read(queueControllerProvider.notifier);
      queue.playNow(['tr-A', 'tr-B', 'tr-C'], source: _album, startIndex: 1);
      queue.setRepeat(QueueRepeat.all);
      await _settle();

      // A fresh launch over the same store.
      final relaunch = _container(store);
      final offer = await relaunch.read(queueRestoreProvider.future);

      expect(offer, isNotNull);
      expect(offer!.length, 3);
      expect(offer.queue.currentPid, 'tr-B');
      expect(offer.queue.repeat, QueueRepeat.all);
      expect(offer.queue.source.label, 'Kind of Blue');
      expect(offer.currentItem, isNull);
    });

    test('the offer names the item when the mirror knows it', () async {
      final db = inMemoryMirrorDatabase();
      addTearDown(db.close);
      await db
          .into(db.mirrorItems)
          .insert(
            MirrorItemsCompanion.insert(
              pid: 'tr-A',
              ulid: 'A',
              mediaType: 'music',
              title: 'So What',
              durationMs: 545000,
              sortKey: 'so what',
            ),
          );
      final store = RecordingQueueStore()
        ..saved = StoredQueue(
          entries: const [
            StoredQueueEntry(queueId: 'q0', pid: 'tr-A', sourceRank: 0),
          ],
          currentIndex: 0,
          shuffled: false,
          repeat: 'off',
          sourceKind: 'album',
          sourceLabel: 'Kind of Blue',
          nextQueueId: 1,
          updatedAt: DateTime.utc(2026, 7, 25),
        );

      final offer = await _container(
        store,
        db: db,
      ).read(queueRestoreProvider.future);

      expect(offer!.currentItem!.title, 'So What');
      expect(offer.savedAt, DateTime.utc(2026, 7, 25));
    });

    group('an offer whose mirrored item has no cover', () {
      const art = '/api/v1/items/tr-A/art';

      /// The offer off the disk over a mirror that knows its item and
      /// pins no cover for it, the server's answer held by [gate].
      Future<ProviderContainer> offered(FakeRepository repository) async {
        final db = inMemoryMirrorDatabase();
        addTearDown(db.close);
        await db
            .into(db.mirrorItems)
            .insert(
              MirrorItemsCompanion.insert(
                pid: 'tr-A',
                ulid: 'A',
                mediaType: 'music',
                title: 'So What',
                durationMs: 545000,
                sortKey: 'so what',
              ),
            );
        return _container(
          RecordingQueueStore()..saved = _storedTrack(),
          db: db,
          repository: repository,
        );
      }

      FakeRepository serving(Completer<void> gate) => FakeRepository(
        items: [
          ItemSummary(
            pid: 'tr-A',
            mediaType: MediaType.music,
            title: 'So What',
            durationMs: 545000,
            artUrl: art,
          ),
        ],
      )..getItemGate = gate;

      test('shows at once, and takes the server\'s when it answers', () async {
        final gate = Completer<void>();
        final container = await offered(serving(gate));

        final before = await container.read(queueRestoreProvider.future);
        expect(before!.currentItem!.title, 'So What');
        expect(before.currentItem!.artUrl, isNull);
        gate.complete();
        await _settle();

        final after = container.read(queueRestoreProvider).value!;
        expect(after.currentItem!.artUrl, art);
        expect(after.queue, same(before.queue));
        expect(after.savedAt, before.savedAt);
      });

      test('takes it from a server that answers straight away', () async {
        final container = await offered(serving(Completer<void>()..complete()));
        await container.read(queueRestoreProvider.future);
        await _settle();

        final offer = container.read(queueRestoreProvider).value!;
        expect(offer.currentItem!.artUrl, art);
      });

      test('keeps the mirror\'s item where the server refuses', () async {
        final printed = await captureDebugPrints(() async {
          final container = await offered(FakeRepository());
          final before = await container.read(queueRestoreProvider.future);
          await _settle();

          expect(container.read(queueRestoreProvider).value, same(before));
        });
        expect(printed, [startsWith('offered item tr-A unavailable')]);
      });

      test('leaves an offer turned down meanwhile turned down', () async {
        final gate = Completer<void>();
        final container = await offered(serving(gate));
        await container.read(queueRestoreProvider.future);
        await container.read(queueRestoreProvider.notifier).dismiss();
        gate.complete();
        await _settle();

        expect(container.read(queueRestoreProvider).value, isNull);
      });
    });

    test('the offer carries the cover pinned for its item', () async {
      // Read with no server: the pin is the only cover the deck bar can
      // draw, and the store reaches it only through a URL.
      const pid = 'tr-01JZX5N8QW3F4V9T2B7KDSOWHAT';
      const art = 'http://deck.local:4420/api/v1/items/$pid/art';
      final db = inMemoryMirrorDatabase();
      addTearDown(db.close);
      await db
          .into(db.mirrorItems)
          .insert(
            MirrorItemsCompanion.insert(
              pid: pid,
              ulid: pid.substring(3),
              mediaType: 'music',
              title: 'So What',
              durationMs: 545000,
              sortKey: 'so what',
            ),
          );
      await DriftArtworkPinStore(db).put(
        ArtworkPinRecord(
          pid: pid,
          sizePx: 1024,
          // Pinned while the server was at another address.
          artUrl: 'http://old.local:4420/api/v1/items/$pid/art',
          etag: '"1024"',
          localPath: '/art/$pid-1024.img',
          sizeBytes: 1024,
          pinnedAt: DateTime.utc(2026, 11, 18),
        ),
      );
      final store = RecordingQueueStore()
        ..saved = StoredQueue(
          entries: const [
            StoredQueueEntry(queueId: 'q0', pid: pid, sourceRank: 0),
          ],
          currentIndex: 0,
          shuffled: false,
          repeat: 'off',
          sourceKind: 'album',
          sourceLabel: 'Kind of Blue',
          nextQueueId: 1,
          updatedAt: DateTime.utc(2026, 7, 25),
        );

      final offer = await _container(
        store,
        db: db,
        repository: ArtUnderBase('http://deck.local:4420'),
      ).read(queueRestoreProvider.future);

      expect(offer!.currentItem!.artUrl, art);
    });

    test('a cover pinned for a held download after the offer was read '
        'reaches the offer', () async {
      // A launch offline after a sign-out took the pins: the offer reads
      // its item with no cover, and the server comes into reach later.
      const pid = 'tr-01JZX5N8QW3F4V9T2B7KDSOWHAT';
      // Pinned under the version it was fetched at.
      const art = 'http://deck.local:4420/api/v1/items/$pid/art?v=$_pinnedV';
      final db = inMemoryMirrorDatabase();
      addTearDown(db.close);
      await db
          .into(db.mirrorItems)
          .insert(
            MirrorItemsCompanion.insert(
              pid: pid,
              ulid: pid.substring(3),
              mediaType: 'music',
              title: 'So What',
              durationMs: 545000,
              sortKey: 'so what',
            ),
          );
      final store = RecordingQueueStore()
        ..saved = StoredQueue(
          entries: const [
            StoredQueueEntry(queueId: 'q0', pid: pid, sourceRank: 0),
          ],
          currentIndex: 0,
          shuffled: false,
          repeat: 'off',
          sourceKind: 'album',
          sourceLabel: 'Kind of Blue',
          nextQueueId: 1,
          updatedAt: DateTime.utc(2026, 7, 25),
        );
      final downloads = FakeDownloads()
        ..setStored(const <DownloadedItem>[
          DownloadedItem(pid: pid, sizeBytes: 1024, files: 1, complete: true),
        ]);
      addTearDown(downloads.dispose);
      final container = appContainer(
        repo: ArtUnderBase('http://deck.local:4420'),
        mirror: db,
        downloads: downloads,
        artwork: _PinsWhenAsked(db),
        extra: [
          queueStoreProvider.overrideWithValue(store),
          queueSaveDebounceProvider.overrideWithValue(_tick),
        ],
      );
      final shown = container.listen(queueRestoreProvider, (_, _) {});
      addTearDown(shown.close);
      final before = await container.read(queueRestoreProvider.future);
      expect(before!.currentItem!.artUrl, isNull);

      await pinHeldCovers(container);
      await _settle();

      final after = container.read(queueRestoreProvider).value!;
      expect(after.currentItem!.artUrl, art);
      expect(after.currentItem!.title, 'So What');
      expect(after.queue, same(before.queue));
      expect(after.savedAt, before.savedAt);
    });

    test('a replaced cover the server serves ahead of its pin reaches the '
        'offer', () async {
      // Wifi-only downloads on mobile data: the compare names the new
      // version, and the pin's fetch waits for wifi.
      const pid = 'tr-01JZX5N8QW3F4V9T2B7KDSOWHAT';
      const base = 'http://deck.local:4420/api/v1/items/$pid/art';
      final db = inMemoryMirrorDatabase();
      addTearDown(db.close);
      await db
          .into(db.mirrorItems)
          .insert(
            MirrorItemsCompanion.insert(
              pid: pid,
              ulid: pid.substring(3),
              mediaType: 'music',
              title: 'So What',
              durationMs: 545000,
              sortKey: 'so what',
            ),
          );
      await DriftArtworkPinStore(db).put(
        ArtworkPinRecord(
          pid: pid,
          sizePx: 1024,
          artUrl: '$base?v=old',
          etag: '"1024"',
          localPath: '/art/$pid-1024.img',
          sizeBytes: 1024,
          pinnedAt: DateTime.utc(2026, 11, 18),
        ),
      );
      final store = RecordingQueueStore()
        ..saved = StoredQueue(
          entries: const [
            StoredQueueEntry(queueId: 'q0', pid: pid, sourceRank: 0),
          ],
          currentIndex: 0,
          shuffled: false,
          repeat: 'off',
          sourceKind: 'album',
          sourceLabel: 'Kind of Blue',
          nextQueueId: 1,
          updatedAt: DateTime.utc(2026, 7, 25),
        );
      final downloads = FakeDownloads()
        ..setStored(const <DownloadedItem>[
          DownloadedItem(pid: pid, sizeBytes: 1024, files: 1, complete: true),
        ]);
      addTearDown(downloads.dispose);
      final container = appContainer(
        repo: ArtUnderBase('http://deck.local:4420'),
        mirror: db,
        downloads: downloads,
        artwork: _ServesAhead(),
        extra: [
          queueStoreProvider.overrideWithValue(store),
          queueSaveDebounceProvider.overrideWithValue(_tick),
        ],
      );
      final shown = container.listen(queueRestoreProvider, (_, _) {});
      addTearDown(shown.close);
      final before = await container.read(queueRestoreProvider.future);
      expect(before!.currentItem!.artUrl, '$base?v=old');

      await pinHeldCovers(container);
      await _settle();

      final after = container.read(queueRestoreProvider).value!;
      expect(after.currentItem!.artUrl, '$base?v=new');
      expect(after.queue, same(before.queue));
    });

    test(
      'a server-side session is offered with the real item behind it',
      () async {
        // The session history is the wire's own record of what played: a
        // pid, a title, an artist, and no artwork or media type at all.
        // Built from that alone the offer drew an initials monogram where
        // the cover belongs and guessed the shape from the pid prefix, so
        // coming back to a session looked nothing like leaving it. The
        // catalogue is asked for the item instead.
        final repository =
            FakeRepository(
                items: [
                  ItemSummary(
                    pid: 'tr-A',
                    mediaType: MediaType.audiobook,
                    title: 'So What',
                    artist: 'Miles Davis',
                    durationMs: 545000,
                    artUrl: '/api/v1/items/tr-A/art',
                  ),
                ],
              )
              ..sessionHistory = <PlaybackSessionHistoryEntry>[
                PlaybackSessionHistoryEntry(
                  id: 'ps-1',
                  endpointId: 'pe-1',
                  authority: 'mirror',
                  index: 0,
                  positionMs: 42000,
                  positionAt: DateTime.utc(2026, 7, 28, 9),
                  rate: 1,
                  entries: const <PlaybackSessionEntry>[
                    PlaybackSessionEntry(
                      pid: 'tr-A',
                      title: 'So What',
                      artist: 'Miles Davis',
                    ),
                  ],
                ),
              ];

        final offer = await _container(
          RecordingQueueStore(),
          repository: repository,
        ).read(queueRestoreProvider.future);

        final item = offer!.currentItem!;
        expect(
          item.artUrl,
          isNotNull,
          reason: 'the offer draws the real cover',
        );
        expect(item.mediaType, MediaType.audiobook);
        expect(item.durationMs, 545000);
      },
    );

    test('an offered item the catalogue lost still names itself', () async {
      final printed = await captureDebugPrints(() async {
        // Deleted while the account was away. An offer that names what it
        // was playing beats no offer at all, so the entry's own fields
        // stand in rather than the whole thing being dropped.
        final repository = FakeRepository()
          ..sessionHistory = <PlaybackSessionHistoryEntry>[
            PlaybackSessionHistoryEntry(
              id: 'ps-1',
              endpointId: 'pe-1',
              authority: 'mirror',
              index: 0,
              positionMs: 42000,
              positionAt: DateTime.utc(2026, 7, 28, 9),
              rate: 1,
              entries: const <PlaybackSessionEntry>[
                PlaybackSessionEntry(
                  pid: 'tr-GONE',
                  title: 'So What',
                  artist: 'Miles Davis',
                ),
              ],
            ),
          ];

        final offer = await _container(
          RecordingQueueStore(),
          repository: repository,
        ).read(queueRestoreProvider.future);

        expect(offer!.currentItem!.title, 'So What');
        expect(offer.currentItem!.artUrl, isNull);
      });
      expect(printed, [startsWith('offered item tr-GONE unavailable')]);
    });

    test('accepting starts the entry named by the offer\'s own read', () async {
      final repository = FakeRepository(items: [testItem('tr-A')])
        ..sessionHistory = <PlaybackSessionHistoryEntry>[
          PlaybackSessionHistoryEntry(
            id: 'ps-1',
            endpointId: 'pe-1',
            authority: 'mirror',
            index: 0,
            positionMs: 42000,
            positionAt: DateTime.utc(2026, 7, 28, 9),
            rate: 1,
            entries: const <PlaybackSessionEntry>[
              PlaybackSessionEntry(pid: 'tr-A', title: 'So What'),
            ],
          ),
        ];
      final container = _container(
        RecordingQueueStore(),
        repository: repository,
      );
      final offer = await container.read(queueRestoreProvider.future);
      expect(offer!.currentItem, isNotNull);

      final gate = repository.getItemGate = Completer<void>();
      container.read(queueRestoreProvider.notifier).accept();
      await pumpEventQueue();
      expect(container.read(nowPlayingProvider).item?.pid, 'tr-A');
      gate.complete();
      await pumpEventQueue();
    });

    // The session's own place for music, whose checkpoint is cleared as
    // the track is left; the checkpoint for a book, which another device
    // may have moved on.
    for (final (pid, type, at) in <(String, MediaType, int)>[
      ('tr-A', MediaType.music, 42),
      ('bk-A', MediaType.audiobook, 90),
    ]) {
      test('accepting a server session puts $pid at $at seconds', () async {
        final repository =
            FakeRepository(
                items: [testItem(pid, mediaType: type, durationMs: 545000)],
              )
              ..books[pid] = testBook(pid, durationMs: 545000)
              ..playPositions[pid] = 90000
              ..sessionHistory = <PlaybackSessionHistoryEntry>[
                PlaybackSessionHistoryEntry(
                  id: 'ps-1',
                  endpointId: 'pe-1',
                  authority: 'mirror',
                  index: 0,
                  positionMs: 42000,
                  positionAt: DateTime.utc(2026, 7, 28, 9),
                  rate: 1,
                  entries: <PlaybackSessionEntry>[
                    PlaybackSessionEntry(pid: pid, title: 'Left here'),
                  ],
                  source: const PlaybackQueueSource(
                    kind: 'playlist',
                    label: 'Slow',
                    pid: 'pl-1',
                  ),
                ),
              ];
        final container = _container(
          RecordingQueueStore(),
          repository: repository,
        );
        await container.read(queueRestoreProvider.future);
        container.read(queueRestoreProvider.notifier).accept();
        await pumpEventQueue();

        expect(
          container.read(audioEngineProvider).position,
          Duration(seconds: at),
        );
        expect(container.read(audioEngineProvider).playing, isTrue);
        final source = container.read(queueControllerProvider).source;
        expect(source.kind, QueueSourceKind.playlist);
        expect(source.label, 'Slow');
        expect(source.pid, 'pl-1');
        expect(source.rolling, isFalse);
      });
    }

    test('accepting puts the queue back and retires the offer', () async {
      final store = RecordingQueueStore()
        ..saved = StoredQueue(
          entries: const [
            StoredQueueEntry(queueId: 'q0', pid: 'tr-A', sourceRank: 1),
            StoredQueueEntry(queueId: 'q1', pid: 'tr-B', sourceRank: 0),
          ],
          currentIndex: 1,
          shuffled: true,
          repeat: 'one',
          sourceKind: 'playlist',
          sourceLabel: 'Roadtrip',
          nextQueueId: 2,
          updatedAt: DateTime.utc(2026, 7, 25),
        );
      final container = _container(store);
      await container.read(queueRestoreProvider.future);

      container.read(queueRestoreProvider.notifier).accept();

      final queue = container.read(queueControllerProvider);
      expect(queue.pids, ['tr-A', 'tr-B']);
      expect(queue.currentPid, 'tr-B');
      expect(queue.shuffled, isTrue);
      expect(queue.repeat, QueueRepeat.one);
      expect(queue.source.kind, QueueSourceKind.playlist);
      expect(container.read(queueRestoreProvider).value, isNull);
    });

    test('starting to play retires the offer', () async {
      final store = RecordingQueueStore()..saved = _storedTrack();
      final container = _container(store);
      _bind(container);
      expect(await container.read(queueRestoreProvider.future), isNotNull);

      // The listener ignores the offer and taps something else.
      container.read(queueControllerProvider.notifier).playNow([
        'tr-B',
      ], source: _album);
      await _settle();

      // Accepting now would replace live playback with a snapshot of
      // what came before it, so there is nothing left to accept.
      expect(container.read(queueRestoreProvider).value, isNull);
      container.read(queueRestoreProvider.notifier).accept();
      expect(container.read(queueControllerProvider).pids, ['tr-B']);
    });

    test('a queue already playing is never offered one', () async {
      final store = RecordingQueueStore()..saved = _storedTrack();
      final container = _container(store);
      container.read(queueControllerProvider.notifier).playNow([
        'tr-B',
      ], source: _album);

      expect(await container.read(queueRestoreProvider.future), isNull);
    });

    test('an offer that cannot be forgotten is still turned down', () async {
      final store = RecordingQueueStore()
        ..saved = _storedTrack()
        ..failClears = true;
      final container = _container(store);
      await container.read(queueRestoreProvider.future);

      await container.read(queueRestoreProvider.notifier).dismiss();

      expect(container.read(queueRestoreProvider).value, isNull);
    });

    test('turning the offer down forgets the queue for good', () async {
      final store = RecordingQueueStore()
        ..saved = StoredQueue(
          entries: const [
            StoredQueueEntry(queueId: 'q0', pid: 'tr-A', sourceRank: 0),
          ],
          currentIndex: 0,
          shuffled: false,
          repeat: 'off',
          sourceKind: 'album',
          sourceLabel: 'Kind of Blue',
          nextQueueId: 1,
          updatedAt: DateTime.utc(2026, 7, 25),
        );
      final container = _container(store);
      await container.read(queueRestoreProvider.future);

      await container.read(queueRestoreProvider.notifier).dismiss();

      expect(store.clears, 1);
      expect(await store.load(), isNull);
      expect(container.read(queueControllerProvider).isEmpty, isTrue);
    });
  });
}

/// Names a new version of each held download's cover and says so, as the
/// native store's compare does while the pins' fetches wait.
class _ServesAhead extends FakeArtworkStore {
  String? _served;

  @override
  String? servedCoverVersion(String pid) => _served;

  @override
  void pinHeld(Set<String> held, {void Function(String pid)? landed}) {
    _served = 'new';
    held.forEach(landed ?? (_) {});
  }
}

/// The version [_PinsWhenAsked] pins each cover at.
const _pinnedV = 'c0ffee';

/// Pins a cover in the mirror for each held download it is handed, and
/// says so, as the native store does once the server answers.
class _PinsWhenAsked extends FakeArtworkStore {
  _PinsWhenAsked(this.db);

  final MirrorDatabase db;

  @override
  void pinHeld(Set<String> held, {void Function(String pid)? landed}) =>
      unawaited(() async {
        for (final pid in held) {
          await DriftArtworkPinStore(db).put(
            ArtworkPinRecord(
              pid: pid,
              sizePx: 1024,
              artUrl:
                  'http://deck.local:4420/api/v1/items/$pid/art?v=$_pinnedV',
              etag: '"1024"',
              localPath: '/art/$pid-1024.img',
              sizeBytes: 1024,
              pinnedAt: DateTime.utc(2026, 11, 18),
            ),
          );
          landed?.call(pid);
        }
      }());
}
