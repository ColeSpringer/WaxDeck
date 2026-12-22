import 'dart:async';

import 'package:flutter/widgets.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auto/auto_browse.dart';
import 'package:waxdeck/src/auto/media_session_init.dart';
import 'package:waxdeck/src/l10n/off_tree.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/settings/prefs_controller.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'player_host.dart';

/// A container whose off-tree copy follows [system] alone.
ProviderContainer _copy([List<Locale> system = const [Locale('en')]]) {
  final container = appContainer(
    extra: [localeOverrideProvider.overrideWithValue(null)],
  );
  container.read(systemLocalesProvider.notifier).locales = system;
  return container;
}

MirrorBrowseSource _source(
  MirrorDatabase db,
  ProviderContainer copy, {
  Future<List<PlaybackSessionHistoryEntry>> Function()? history,
}) => MirrorBrowseSource(
  db,
  l10n: () => copy.read(offTreeL10nProvider),
  history: history ?? () async => const [],
  historyWait: const Duration(milliseconds: 50),
);

/// A queue of two songs, stopped 42 seconds into the second at [at].
PlaybackSessionHistoryEntry _stopped(
  String id, {
  required DateTime at,
  PlaybackQueueSource? source = const PlaybackQueueSource(
    kind: 'album',
    label: 'Kind of Blue',
    pid: 'al-1',
  ),
  int positionMs = 42000,
}) => PlaybackSessionHistoryEntry(
  id: id,
  endpointId: 'pe-1',
  authority: 'mirror',
  index: 1,
  positionMs: positionMs,
  positionAt: at,
  rate: 1,
  source: source,
  entries: const [
    PlaybackSessionEntry(
      pid: 'tr-1',
      title: 'So What',
      artist: 'Miles Davis',
      durationMs: 214000,
    ),
    PlaybackSessionEntry(
      pid: 'tr-2',
      title: 'Blue in Green',
      artist: 'Miles Davis',
      durationMs: 214000,
    ),
  ],
);

/// An item left a minute in, at [at].
Future<void> _progress(
  MirrorDatabase db,
  String pid, {
  String mediaType = 'music',
  required int durationMs,
  DateTime? at,
}) async {
  await db
      .into(db.mirrorItems)
      .insert(
        MirrorItemsCompanion.insert(
          pid: pid,
          ulid: pid.substring(3),
          mediaType: mediaType,
          title: pid,
          durationMs: durationMs,
          sortKey: pid,
        ),
      );
  await db
      .into(db.mirrorPlayStates)
      .insert(
        MirrorPlayStatesCompanion.insert(
          pid: pid,
          positionMs: const Value(60000),
          updatedAt: Value(at),
        ),
      );
}

/// Ends playback, whose timers would outlive the test.
Future<void> _end(ProviderContainer container) async {
  container.read(queueControllerProvider.notifier).clear();
  await pumpEventQueue();
}

void main() {
  test('the browse tree serves the mirror: root, library, leaves', () async {
    final db = inMemoryMirrorDatabase();
    addTearDown(db.close);
    await db.batch(
      (b) => b.insertAll(db.mirrorItems, [
        MirrorItemsCompanion.insert(
          pid: 'tr-BBB',
          ulid: 'BBB',
          mediaType: 'music',
          title: 'Bravo',
          artist: const Value('Fixture Artist'),
          durationMs: 1000,
          sortKey: 'bravo',
        ),
        MirrorItemsCompanion.insert(
          pid: 'tr-AAA',
          ulid: 'AAA',
          mediaType: 'music',
          title: 'Alpha',
          artist: const Value('Fixture Artist'),
          durationMs: 1000,
          sortKey: 'alpha',
        ),
      ]),
    );
    final source = _source(db, _copy());

    final root = await source.children(browseRootId);
    expect(root.map((e) => e.title), [
      'Continue',
      'Music',
      'Podcasts',
      'Audiobooks',
      'Downloads',
    ]);
    expect(root.every((e) => !e.playable), isTrue);

    final music = await source.children('music');
    expect(music.map((e) => e.title), ['Alpha', 'Bravo']);
    expect(music.every((e) => e.playable), isTrue);
    expect(music.first.id, 'tr-AAA');

    // The other media folders are empty for a music-only mirror, and
    // so are Continue and Downloads with no progress or files.
    expect(await source.children('podcasts'), isEmpty);
    expect(await source.children('continue'), isEmpty);
    expect(await source.children('downloads'), isEmpty);

    expect(await source.children('nonsense'), isEmpty);
  });

  test('continue and downloads folders serve progress and files', () async {
    final db = inMemoryMirrorDatabase();
    addTearDown(db.close);
    await db.batch(
      (b) => b.insertAll(db.mirrorItems, [
        MirrorItemsCompanion.insert(
          pid: 'bk-CCC',
          ulid: 'CCC',
          mediaType: 'audiobook',
          title: 'Charlie',
          durationMs: 1000,
          sortKey: 'charlie',
        ),
        MirrorItemsCompanion.insert(
          pid: 'tr-DDD',
          ulid: 'DDD',
          mediaType: 'music',
          title: 'Delta',
          durationMs: 1000,
          sortKey: 'delta',
        ),
      ]),
    );
    await db
        .into(db.mirrorPlayStates)
        .insert(
          MirrorPlayStatesCompanion.insert(
            pid: 'bk-CCC',
            positionMs: const Value(5000),
          ),
        );
    await db
        .into(db.downloadRecords)
        .insert(
          DownloadRecordsCompanion.insert(
            pid: 'tr-DDD',
            fileIndex: 0,
            essenceHash: 'hash',
            etag: 'etag',
            fileName: 'x.flac',
            sizeBytes: 1,
            localPath: '/tmp/x',
            state: 'complete',
          ),
        );
    final source = _source(db, _copy());

    final cont = await source.children('continue');
    expect(cont.map((e) => e.id), ['bk-CCC']);
    final downloads = await source.children('downloads');
    expect(downloads.map((e) => e.id), ['tr-DDD']);
  });

  test('continue leaves out a song left part way', () async {
    final db = inMemoryMirrorDatabase();
    addTearDown(db.close);
    await _progress(db, 'tr-SONG', durationMs: 214000);
    await _progress(db, 'tr-SHORTOFLONG', durationMs: 1800000 - 1);
    await _progress(db, 'tr-SET', durationMs: 1800000);
    await _progress(db, 'ep-SHORT', mediaType: 'podcast', durationMs: 300000);

    final cont = await _source(db, _copy()).children('continue');

    expect(cont.map((e) => e.title), unorderedEquals(['tr-SET', 'ep-SHORT']));
  });

  test('continue holds the stopped queues among the items by age, named as '
      'Home names them', () async {
    final db = inMemoryMirrorDatabase();
    addTearDown(db.close);
    await _progress(
      db,
      'bk-NEW',
      mediaType: 'audiobook',
      durationMs: 3600000,
      at: DateTime.utc(2026, 10, 3),
    );
    await _progress(
      db,
      'ep-OLD',
      mediaType: 'podcast',
      durationMs: 1800000,
      at: DateTime.utc(2026, 10, 1),
    );
    final source = _source(
      db,
      _copy(),
      history: () async => [
        _stopped('ps-new', at: DateTime.utc(2026, 10, 9)),
        _stopped('ps-out', at: DateTime.utc(2026, 10, 8), positionMs: 214000),
        _stopped(
          'ps-mid',
          at: DateTime.utc(2026, 10, 2),
          source: const PlaybackQueueSource(kind: 'library'),
        ),
        _stopped(
          'ps-song',
          at: DateTime.utc(2026, 9, 30),
          source: const PlaybackQueueSource(kind: 'single', pid: 'tr-1'),
        ),
        _stopped('ps-fourth', at: DateTime.utc(2026, 9, 29)),
      ],
    );

    final cont = await source.children('continue');

    expect(
      [for (final e in cont) (e.title, e.subtitle)],
      [
        ('Kind of Blue', 'Blue in Green'),
        ('bk-NEW', null),
        ('Your library', 'Blue in Green'),
        ('ep-OLD', null),
        ('Blue in Green', 'Miles Davis'),
      ],
    );
    expect(cont.every((e) => e.playable), isTrue);
  });

  test('continue shows its items where the queues cannot be read, or not '
      'soon', () async {
    final db = inMemoryMirrorDatabase();
    addTearDown(db.close);
    await _progress(db, 'bk-NEW', mediaType: 'audiobook', durationMs: 3600000);
    for (final history
        in <Future<List<PlaybackSessionHistoryEntry>> Function()>[
          () async => throw const WaxDeckApiException(code: 'x', message: 'no'),
          () => Completer<List<PlaybackSessionHistoryEntry>>().future,
        ]) {
      final cont = await _source(
        db,
        _copy(),
        history: history,
      ).children('continue');
      expect(cont.map((e) => e.id), ['bk-NEW']);
    }
  });

  group('a leaf tapped on the head unit', () {
    const long = 'tr-SET';

    Future<(ProviderContainer, MirrorBrowseSource, FakeRepository)>
    car() async {
      final db = inMemoryMirrorDatabase();
      addTearDown(db.close);
      await _progress(db, long, durationMs: 3600000);
      final repo =
          FakeRepository(
              sessionState: const SessionState(authenticated: true),
              items: [
                testItem('tr-1', title: 'So What'),
                testItem('tr-2', title: 'Blue in Green'),
                testItem(long, title: 'A Set', durationMs: 3600000),
              ],
            )
            ..playPositions[long] = 60000
            ..sessionHistory = [_stopped('ps-1', at: DateTime.utc(2026))];
      final container = playbackContainer(
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(hours: 1)),
      );
      return (container, browseSource(container, db), repo);
    }

    void expectQueueBack(ProviderContainer container) {
      final queue = container.read(queueControllerProvider);
      expect(queue.pids, ['tr-1', 'tr-2']);
      expect(queue.currentIndex, 1);
      expect(queue.source.kind, QueueSourceKind.album);
      final engine = container.read(audioEngineProvider);
      expect(engine.position, const Duration(seconds: 42));
      expect(engine.playing, isTrue);
    }

    Future<String> leaf(MirrorBrowseSource tree, String title) async =>
        (await tree.children('continue'))
            .singleWhere((e) => e.title == title)
            .id;

    test('puts a stopped queue back where it stood, playing', () async {
      final (container, tree, repo) = await car();
      final id = await leaf(tree, 'Kind of Blue');
      // The list the tap was made from is what it answers.
      repo.sessionHistory = const [];

      await playBrowseLeaf(container, tree, id);

      expectQueueBack(container);
      await _end(container);
    });

    test('reads the queue again where the tree has not listed it', () async {
      final (container, tree, _) = await car();
      final id = await leaf(tree, 'Kind of Blue');
      final db = inMemoryMirrorDatabase();
      addTearDown(db.close);

      await playBrowseLeaf(container, browseSource(container, db), id);

      expectQueueBack(container);
      await _end(container);
    });

    test('plays nothing for a queue that is gone', () async {
      final (container, tree, repo) = await car();
      repo.sessionHistory = const [];

      await playBrowseLeaf(container, tree, 'queue:ps-1');

      expect(container.read(queueControllerProvider).isEmpty, isTrue);
    });

    test('takes a long track up at its place, from Continue only', () async {
      final (container, tree, _) = await car();
      final engine = container.read(audioEngineProvider);

      await playBrowseLeaf(container, tree, await leaf(tree, long));
      expect(container.read(queueControllerProvider).pids, [long]);
      expect(engine.position.inSeconds, greaterThan(50));

      await playBrowseLeaf(
        container,
        tree,
        (await tree.children('music')).single.id,
      );
      expect(container.read(queueControllerProvider).pids, [long]);
      expect(engine.position, Duration.zero);
      await _end(container);
    });
  });

  group('the downloads folder', () {
    Future<MirrorDatabase> mirror(List<String> pids) async {
      final db = inMemoryMirrorDatabase();
      addTearDown(db.close);
      for (final pid in pids) {
        await db
            .into(db.mirrorItems)
            .insert(
              MirrorItemsCompanion.insert(
                pid: pid,
                ulid: pid.substring(3),
                mediaType: 'audiobook',
                title: pid,
                durationMs: 1000,
                sortKey: pid,
              ),
            );
      }
      return db;
    }

    Future<void> file(
      MirrorDatabase db,
      String pid,
      int index, {
      String state = 'complete',
    }) => db
        .into(db.downloadRecords)
        .insert(
          DownloadRecordsCompanion.insert(
            pid: pid,
            fileIndex: index,
            essenceHash: '$pid/$index',
            etag: 'etag',
            fileName: '$index.m4b',
            sizeBytes: 1,
            localPath: '/tmp/$pid/$index',
            state: state,
          ),
        );

    test('leaves out an item still on its way', () async {
      final db = await mirror(['bk-EEE', 'bk-FFF']);
      await file(db, 'bk-EEE', 0);
      await file(db, 'bk-EEE', 1, state: 'pending');
      await file(db, 'bk-FFF', 0);
      await file(db, 'bk-FFF', 1);

      final downloads = await _source(db, _copy()).children('downloads');

      expect(downloads.map((e) => e.id), ['bk-FFF']);
    });

    test('lists the newest first', () async {
      final db = await mirror(['bk-EEE', 'bk-FFF']);
      await file(db, 'bk-EEE', 0);
      await file(db, 'bk-FFF', 0);

      final downloads = await _source(db, _copy()).children('downloads');

      expect(downloads.map((e) => e.id), ['bk-FFF', 'bk-EEE']);
    });
  });

  test('the folders follow the app language', () async {
    final db = inMemoryMirrorDatabase();
    addTearDown(db.close);
    final copy = _copy();
    final source = _source(db, copy);
    expect((await source.children(browseRootId)).first.title, 'Continue');

    copy.read(systemLocalesProvider.notifier).locales = const [Locale('es')];

    final root = await source.children(browseRootId);
    expect(root.map((e) => e.title), [
      'Continuar',
      'Música',
      'Pódcast',
      'Audiolibros',
      'Descargas',
    ]);
  });
}
