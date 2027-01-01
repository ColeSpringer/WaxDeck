import 'dart:async';
import 'dart:io';

import 'package:dio/dio.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
// Override lives here rather than in the root library.
import 'package:flutter_riverpod/misc.dart' show Override;
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/artwork/artwork_store.dart';
import 'package:waxdeck/src/artwork/artwork_store_io.dart';
import 'package:waxdeck/src/connectivity/connectivity_port.dart';
import 'package:waxdeck/src/downloads/download_state.dart';
import 'package:waxdeck/src/downloads/downloads_controller.dart';
import 'package:waxdeck/src/downloads/downloads_screen.dart';
import 'package:waxdeck/src/downloads/held_covers.dart';
import 'package:waxdeck/src/downloads/wifi_only_gate.dart';
import 'package:waxdeck/src/music/album_screen.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/notifications/notifications_screen.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/settings/client_prefs.dart';
import 'package:waxdeck/src/shell/async_sliver_face.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart'
    show AlbumDetail, ItemSummary, SessionState, WaxDeckUser;
import 'package:waxdeck_data/waxdeck_data.dart' hide QueueEntry;
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'artwork_fixtures.dart';
import 'fakes.dart';
import 'player_host.dart';

const _track = 'tr-01JZX5N8QW3F4V9T2B7KDTRACK1';
const _episode = 'tr-01JZX5N8QW3F4V9T2B7KDEP0001';
const _book = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK01';
const _album = 'al-01JZX5N8QW3F4V9T2B7KDALBUM1';
const _base = 'http://deck.local:4420';
const _trackArt = '$_base/api/v1/items/$_track/art';
const _bookArt = '$_base/api/v1/items/$_book/art';

DownloadedItem _stored(String pid, {int bytes = 4194304, int files = 1}) =>
    DownloadedItem(pid: pid, sizeBytes: bytes, files: files, complete: true);

/// A mirror holding the three items, so the rows can be about something.
Future<MirrorDatabase> _mirror() async {
  final db = inMemoryMirrorDatabase();
  addTearDown(db.close);
  for (final row in <(String, String, String)>[
    (_track, 'music', 'Prancing Pony Blues'),
    (_episode, 'podcast', 'Pipeweed Economics'),
    (_book, 'audiobook', 'There And Back Again'),
  ]) {
    await db
        .into(db.mirrorItems)
        .insert(
          MirrorItemsCompanion.insert(
            pid: row.$1,
            ulid: row.$1.substring(3),
            mediaType: row.$2,
            title: row.$3,
            durationMs: 3600000,
            sortKey: row.$3.toLowerCase(),
          ),
        );
  }
  return db;
}

Future<void> _addEpisode(MirrorDatabase db, String pid, String title) => db
    .into(db.mirrorItems)
    .insert(
      MirrorItemsCompanion.insert(
        pid: pid,
        ulid: pid.substring(3),
        mediaType: 'podcast',
        title: title,
        durationMs: 3600000,
        sortKey: title.toLowerCase(),
      ),
    );

/// [pid]'s mark as it is written while a listing of it is up.
Future<void> _moveOn(
  MirrorDatabase db,
  String pid, {
  required int positionMs,
  bool finished = false,
}) => db
    .into(db.mirrorPlayStates)
    .insertOnConflictUpdate(
      MirrorPlayStatesCompanion.insert(
        pid: pid,
        positionMs: Value(positionMs),
        finished: Value(finished),
      ),
    );

/// Records whether each play asked for the item's saved place.
class _AskedPlace extends RecordingNowPlaying {
  _AskedPlace(this.plays) : super(<({String pid, int? positionMs})>[]);

  final List<bool> plays;

  @override
  bool play(
    List<ItemSummary> items, {
    required QueueSource source,
    int startIndex = 0,
    bool shuffle = false,
    int? positionMs,
    bool useSavedPosition = false,
  }) {
    plays.add(useSavedPosition);
    return true;
  }
}

Finder _byId(String id) => find.byWidgetPredicate(
  (widget) => widget is Semantics && widget.properties.identifier == id,
);

Future<void> _tap(WidgetTester tester, String id) async {
  final finder = _byId(id).first;
  await tester.ensureVisible(finder);
  await tester.pumpAndSettle();
  await tester.tap(finder);
  await tester.pumpAndSettle();
}

void main() {
  late FakeDownloads downloads;
  late FakeArtworkStore artwork;

  setUp(() {
    downloads = FakeDownloads();
    artwork = FakeArtworkStore();
  });

  tearDown(() => downloads.dispose());

  Future<void> pump(
    WidgetTester tester, {
    List<DownloadedItem> stored = const <DownloadedItem>[],
    Map<String, int> positions = const <String, int>{},
    Set<String> finished = const <String>{},
    WifiOnlyGate? gate,
    MirrorDatabase? mirror,
    ArtworkStore? store,
    FakeEngine? engine,
    List<Override> extra = const <Override>[],
    Widget screen = const DownloadsScreen(),
  }) async {
    downloads.setStored(stored);
    final db = mirror ?? await _mirror();
    for (final entry in positions.entries) {
      await db
          .into(db.mirrorPlayStates)
          .insert(
            MirrorPlayStatesCompanion.insert(
              pid: entry.key,
              positionMs: Value(entry.value),
              finished: Value(finished.contains(entry.key)),
            ),
          );
    }
    final repo = ArtUnderBase(_base);
    await pumpApp(
      tester,
      screen,
      container: appContainer(
        repo: repo,
        engine: engine,
        mirror: db,
        downloads: downloads,
        artwork: store ?? artwork,
        sync: SyncEngine(
          db: db,
          repository: repo,
          channelFactory: deadChannelFactory(),
        ),
        extra: [
          if (gate != null) transferGateProvider.overrideWithValue(gate),
          ...extra,
        ],
      ),
    );
  }

  testWidgets('a refresh redraws the rows it already has', (tester) async {
    // Through the shared face, which decides from the value rather than
    // from the state's runtime type: a reload carries what it had.
    await pump(tester, stored: <DownloadedItem>[_stored(_track)]);
    expect(find.byType(AsyncSliverFace<DownloadsState>), findsOneWidget);
    expect(find.text('Prancing Pony Blues'), findsWidgets);

    final gate = Completer<void>();
    downloads.storedGate = gate;
    ProviderScope.containerOf(
      tester.element(find.byType(AsyncSliverFace<DownloadsState>)),
    ).invalidate(downloadsProvider);
    await tester.pump();
    await tester.pump();

    expect(find.text('Prancing Pony Blues'), findsWidgets);
    expect(
      find.byType(SkeletonShapes),
      findsNothing,
      reason: 'a reload must not blank the rows it already holds',
    );
    gate.complete();
    downloads.storedGate = null;
    await tester.pumpAndSettle();
  });

  testWidgets('nothing downloaded says what downloading is for', (
    tester,
  ) async {
    await pump(tester);
    expect(find.text('Nothing downloaded'), findsOneWidget);
    expect(_byId(SemanticsIds.downloadsStorage), findsNothing);
  });

  testWidgets('the header adds up what is held, per medium', (tester) async {
    await pump(
      tester,
      stored: <DownloadedItem>[
        _stored(_track, bytes: 10 * 1024 * 1024),
        _stored(_book, bytes: 300 * 1024 * 1024, files: 3),
      ],
    );

    expect(_byId(SemanticsIds.downloadsStorage), findsOneWidget);
    expect(find.text('310.0 MB'), findsOneWidget);
    expect(find.text('Audiobooks 300.0 MB'), findsOneWidget);
    expect(find.text('Music 10.0 MB'), findsOneWidget);
  });

  testWidgets('rows are grouped by medium, biggest group first', (
    tester,
  ) async {
    await pump(
      tester,
      stored: <DownloadedItem>[
        _stored(_track, bytes: 1024),
        _stored(_book, bytes: 1024 * 1024),
      ],
    );

    final headers = tester
        .widgetList<SectionHeader>(find.byType(SectionHeader))
        .map((h) => h.title)
        .toList();
    expect(headers, ['Audiobooks', 'Music']);
    expect(find.text('There And Back Again'), findsOneWidget);
    expect(find.text('Prancing Pony Blues'), findsOneWidget);
  });

  testWidgets('removing an item drops its audio and unpins its cover', (
    tester,
  ) async {
    await pump(tester, stored: <DownloadedItem>[_stored(_book)]);

    await _tap(tester, SemanticsIds.downloadRemove(_book));

    expect(downloads.removed, [_book], reason: 'the audio goes');
    expect(
      artwork.unpinned,
      [_book],
      reason:
          'and so does the cover pinned beside it, which nothing but a '
          'sign-out would otherwise reclaim',
    );
    expect(find.text('Nothing downloaded'), findsOneWidget);
  });

  testWidgets('clear all confirms, then reclaims everything', (tester) async {
    await pump(
      tester,
      stored: <DownloadedItem>[_stored(_track), _stored(_book)],
    );

    await _tap(tester, SemanticsIds.downloadsClearAll);
    expect(find.text('Remove every download?'), findsOneWidget);
    // Declining leaves the disk alone.
    await tester.tap(find.text('Keep them'));
    await tester.pumpAndSettle();
    expect(downloads.removed, isEmpty);

    await _tap(tester, SemanticsIds.downloadsClearAll);
    await tester.tap(find.text('Remove all'));
    await tester.pumpAndSettle();
    // The last one asked for first: the manager gives a place that comes free
    // to the next in line.
    expect(downloads.removed, <String>[_book, _track]);
    expect(artwork.unpinned, containsAll(<String>[_track, _book]));
  });

  testWidgets('remove-finished takes the played episodes and nothing else', (
    tester,
  ) async {
    await pump(
      tester,
      stored: <DownloadedItem>[
        _stored(_episode),
        _stored(_book),
        _stored(_track),
      ],
      positions: <String, int>{
        _episode: 3600000,
        _book: 3600000,
        _track: 3600000,
      },
      // The book is finished too, and stays: a book played through is one
      // somebody may want again, and an episode is the medium whose whole
      // point is that it is done with.
      finished: <String>{_episode, _book, _track},
    );

    await _tap(tester, SemanticsIds.downloadsOverflow);
    await _tap(tester, SemanticsIds.downloadsRemoveFinished);

    expect(downloads.removed, [_episode]);
    expect(shellMessageText(raisedMessage(tester)), 'Removed 1 episode');
  });

  testWidgets('remove-finished goes by the marks as they are now', (
    tester,
  ) async {
    const second = 'tr-01JZX5N8QW3F4V9T2B7KDEP0002';
    final db = await _mirror();
    await _addEpisode(db, second, 'Second Breakfast');
    await pump(
      tester,
      mirror: db,
      stored: <DownloadedItem>[_stored(_episode), _stored(second)],
      positions: <String, int>{_episode: 3600000, second: 1200000},
      finished: <String>{_episode},
    );
    // Since the list was read, one was taken up again and one heard out.
    await _moveOn(db, _episode, positionMs: 1200000);
    await _moveOn(db, second, positionMs: 3600000, finished: true);

    await _tap(tester, SemanticsIds.downloadsOverflow);
    await _tap(tester, SemanticsIds.downloadsRemoveFinished);

    expect(downloads.removed, <String>[second]);
    expect(shellMessageText(raisedMessage(tester)), 'Removed 1 episode');
  });

  test('the sweep keeps an episode taken up again since the list was '
      'read', () async {
    downloads.setStored(<DownloadedItem>[_stored(_episode)]);
    final db = await _mirror();
    final longAgo = DateTime.now().subtract(const Duration(days: 3));
    await db
        .into(db.mirrorPlayStates)
        .insert(
          MirrorPlayStatesCompanion.insert(
            pid: _episode,
            positionMs: const Value(3600000),
            finished: const Value(true),
            updatedAt: Value(longAgo),
          ),
        );
    final repo = FakeRepository();
    final container = appContainer(
      repo: repo,
      mirror: db,
      downloads: downloads,
      artwork: artwork,
      sync: SyncEngine(
        db: db,
        repository: repo,
        channelFactory: deadChannelFactory(),
      ),
    );
    await container.read(downloadsProvider.future);
    await _moveOn(db, _episode, positionMs: 1200000);

    final removed = await container
        .read(downloadsProvider.notifier)
        .removeFinishedEpisodes(
          finishedBefore: DateTime.now().subtract(const Duration(hours: 24)),
        );

    expect(removed, 0);
    expect(downloads.removed, isEmpty);
    expect(artwork.unpinned, isEmpty);
  });

  test('the sweep waits out its grace window', () async {
    // Two finished episodes, one past the window and one not.
    const stale = 'tr-01JZX5N8QW3F4V9T2B7KDEP0002';
    downloads.setStored(<DownloadedItem>[_stored(_episode), _stored(stale)]);
    final db = await _mirror();
    await _addEpisode(db, stale, 'Second Breakfast');
    for (final row in <(String, DateTime)>[
      (_episode, DateTime.now().subtract(const Duration(minutes: 10))),
      (stale, DateTime.now().subtract(const Duration(days: 3))),
    ]) {
      await db
          .into(db.mirrorPlayStates)
          .insert(
            MirrorPlayStatesCompanion.insert(
              pid: row.$1,
              positionMs: const Value(3600000),
              finished: const Value(true),
              updatedAt: Value(row.$2),
            ),
          );
    }

    final repo = FakeRepository();
    final container = appContainer(
      repo: repo,
      mirror: db,
      downloads: downloads,
      artwork: artwork,
      sync: SyncEngine(
        db: db,
        repository: repo,
        channelFactory: deadChannelFactory(),
      ),
    );
    await container.read(downloadsProvider.future);

    // Off is off: the binder holds no timer and sweeps nothing.
    final idle = container.listen(downloadsTidyBinderProvider, (_, _) {});
    await Future<void>.delayed(Duration.zero);
    expect(downloads.removed, isEmpty);
    idle.close();

    container.read(autoRemoveFinishedProvider.notifier).set(true);
    container.read(autoRemoveFinishedAfterHoursProvider.notifier).set(24);
    final alive = container.listen(downloadsTidyBinderProvider, (_, _) {});
    addTearDown(alive.close);
    await container.read(downloadsProvider.future);
    await pumpEventQueue();

    expect(downloads.removed, <String>[stale]);
    expect(artwork.unpinned, <String>[stale]);
  });

  testWidgets('remove-finished says so when there is nothing to remove', (
    tester,
  ) async {
    await pump(tester, stored: <DownloadedItem>[_stored(_episode)]);

    await _tap(tester, SemanticsIds.downloadsOverflow);
    await _tap(tester, SemanticsIds.downloadsRemoveFinished);

    expect(downloads.removed, isEmpty);
    expect(
      shellMessageText(raisedMessage(tester)),
      'No finished episodes to remove',
    );
  });

  testWidgets('the stale sweep asks for every held item again', (tester) async {
    await pump(
      tester,
      stored: <DownloadedItem>[_stored(_track), _stored(_book)],
    );

    await _tap(tester, SemanticsIds.downloadsOverflow);
    await _tap(tester, SemanticsIds.downloadsRefresh);

    // `download` is what compares essence hashes per file and re-fetches
    // only what moved, so asking for everything is the stale sweep.
    expect(downloads.downloaded, containsAll(<String>[_track, _book]));
  });

  group('a row', () {
    testWidgets('plays its stored item where it stands, from the mirror', (
      tester,
    ) async {
      final queue = <({String pid, int? positionMs})>[];
      await pump(
        tester,
        stored: <DownloadedItem>[
          _stored(_track),
          _stored(_episode),
          _stored(_book),
        ],
        positions: <String, int>{_book: 900000},
        extra: [
          nowPlayingProvider.overrideWith(() => RecordingNowPlaying(queue)),
        ],
      );

      for (final pid in <String>[_book, _episode, _track]) {
        final row = _byId(SemanticsIds.downloadRow(pid));
        expect(
          tester.getSemantics(row.first),
          isSemantics(isButton: true, hasTapAction: true),
        );
        await _tap(tester, SemanticsIds.downloadRow(pid));
      }

      expect(queue, <({String pid, int? positionMs})>[
        (pid: _book, positionMs: null),
        (pid: _episode, positionMs: null),
        (pid: _track, positionMs: null),
      ]);
      expect(find.byType(DownloadsScreen), findsOneWidget);
    });

    testWidgets('heard on since the list was read plays from its new place', (
      tester,
    ) async {
      final db = await _mirror();
      final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
      await pump(
        tester,
        mirror: db,
        stored: <DownloadedItem>[_stored(_episode)],
        positions: <String, int>{_episode: 300000},
        engine: engine,
      );
      final container = ProviderScope.containerOf(
        tester.element(find.byType(DownloadsScreen)),
      );
      // Heard on to 40:00, on the server and on the mirror behind it.
      (container.read(
        repositoryProvider,
      ) as FakeRepository).playPositions[_episode] = 2400000;
      await _moveOn(db, _episode, positionMs: 2400000);

      await _tap(tester, SemanticsIds.downloadRow(_episode));

      expect(engine.position, const Duration(minutes: 40));
      container.read(queueControllerProvider.notifier).clear();
      await tester.pumpAndSettle();
    });

    testWidgets('of a long track asks for the place it was given since', (
      tester,
    ) async {
      final db = await _mirror();
      final plays = <bool>[];
      await pump(
        tester,
        mirror: db,
        stored: <DownloadedItem>[_stored(_track)],
        extra: [nowPlayingProvider.overrideWith(() => _AskedPlace(plays))],
      );
      await _moveOn(db, _track, positionMs: 2400000);

      await _tap(tester, SemanticsIds.downloadRow(_track));

      expect(plays, <bool>[true]);
    });

    testWidgets('with no catalog entry, or still downloading, takes no tap', (
      tester,
    ) async {
      const gone = 'tr-01JZX5N8QW3F4V9T2B7KDGONE001';
      await pump(
        tester,
        stored: <DownloadedItem>[
          _stored(gone),
          const DownloadedItem(
            pid: _track,
            sizeBytes: 4194304,
            files: 1,
            complete: false,
          ),
        ],
      );

      for (final pid in <String>[gone, _track]) {
        expect(
          tester.getSemantics(_byId(SemanticsIds.downloadRow(pid)).first),
          isSemantics(isButton: false, hasTapAction: false),
        );
      }
    });

    testWidgets('one the library no longer lists, as a song back in review, '
        'keeps its title', (tester) async {
      await pump(
        tester,
        stored: const <DownloadedItem>[
          DownloadedItem(
            pid: 'tr-01JZX5N8QW3F4V9T2B7KDGONE001',
            sizeBytes: 2048,
            files: 1,
            complete: true,
            title: 'Bohemian Rhapsody',
          ),
        ],
      );

      expect(find.text('Bohemian Rhapsody'), findsOneWidget);
      expect(find.textContaining('tr-01JZX5N8'), findsNothing);
    });
  });

  group('transfers in flight', () {
    testWidgets('a pending item is a transfer, not a holding', (tester) async {
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 3,
            complete: false,
          ),
        ],
      );

      expect(find.text('Transferring'), findsOneWidget);
      expect(_byId(SemanticsIds.downloadCancel(_book)), findsOneWidget);
      expect(_byId(SemanticsIds.downloadPause(_book)), findsOneWidget);
      // And it is not counted as bytes on disk.
      expect(find.text('0 B'), findsOneWidget);
    });

    testWidgets('canceling stops it and drops the row', (tester) async {
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 3,
            complete: false,
          ),
        ],
      );

      await _tap(tester, SemanticsIds.downloadCancel(_book));
      expect(downloads.canceled, [_book]);
      expect(find.text('Transferring'), findsNothing);
    });

    testWidgets('a pause that finds nothing left to fetch flips nothing', (
      tester,
    ) async {
      downloads.pausable = false;
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 3,
            complete: false,
          ),
        ],
      );

      await _tap(tester, SemanticsIds.downloadPause(_book));

      expect(downloads.paused, [_book]);
      // It landed under the tap, and the row is about to say so.
      expect(_byId(SemanticsIds.downloadPause(_book)), findsOneWidget);
      expect(_byId(SemanticsIds.downloadResume(_book)), findsNothing);
      expect(raisedMessage(tester), isNull);
    });

    testWidgets('a pause from an earlier run offers resume', (tester) async {
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 3,
            complete: false,
            paused: true,
          ),
        ],
      );

      await _tap(tester, SemanticsIds.downloadResume(_book));

      expect(downloads.resumed, [_book]);
      expect(_byId(SemanticsIds.downloadPause(_book)), findsOneWidget);
    });

    testWidgets('a paused flag stays with its own row', (tester) async {
      // Unkeyed state follows position: a transfer finishing and dropping
      // out used to hand its paused flag to whichever row slid up.
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _track,
            sizeBytes: 1024,
            files: 1,
            complete: false,
          ),
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 3,
            complete: false,
          ),
        ],
      );

      await _tap(tester, SemanticsIds.downloadPause(_track));
      expect(_byId(SemanticsIds.downloadResume(_track)), findsOneWidget);

      // The track finishes and leaves; the book slides into its place.
      downloads.setStored(<DownloadedItem>[
        const DownloadedItem(
          pid: _book,
          sizeBytes: 4194304,
          files: 3,
          complete: false,
        ),
      ]);
      downloads.emit(
        const DownloadProgress(pid: _track, fraction: 1, complete: true),
      );
      await tester.pumpAndSettle();

      expect(
        _byId(SemanticsIds.downloadPause(_book)),
        findsOneWidget,
        reason: 'the book was never paused',
      );
      expect(_byId(SemanticsIds.downloadResume(_book)), findsNothing);
    });

    testWidgets('a paused transfer offers resume', (tester) async {
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 3,
            complete: false,
          ),
        ],
      );

      await _tap(tester, SemanticsIds.downloadPause(_book));
      expect(_byId(SemanticsIds.downloadResume(_book)), findsOneWidget);

      await _tap(tester, SemanticsIds.downloadResume(_book));
      expect(downloads.resumed, [_book]);
    });
    testWidgets('a transfer that completes turns into a holding', (
      tester,
    ) async {
      // The progress stream is what drives the bars, and a completion on
      // it re-reads the store from inside a stream callback - worth a
      // test of its own, because an invalidate from the wrong place
      // throws at runtime and nothing else here would see it.
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 3,
            complete: false,
          ),
        ],
      );
      expect(find.text('Transferring'), findsOneWidget);

      downloads.setStored(<DownloadedItem>[_stored(_book)]);
      downloads.emit(
        const DownloadProgress(pid: _book, fraction: 1, complete: true),
      );
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(find.text('Transferring'), findsNothing);
      expect(find.text('Audiobooks'), findsOneWidget);
    });

    // Ended away from this screen: the notification's cancel, a sync
    // commit's free, or the manager giving up. The row must go with it.
    for (final (name, ending) in <(String, DownloadProgress)>[
      (
        'a stop from outside',
        const DownloadProgress(
          pid: _book,
          fraction: 0,
          complete: false,
          stopped: true,
        ),
      ),
      (
        'a failure',
        const DownloadProgress(
          pid: _book,
          fraction: 0,
          complete: false,
          failure: DownloadFailure.interrupted,
        ),
      ),
    ]) {
      testWidgets('$name reloads the list and drops the transfer', (
        tester,
      ) async {
        await pump(
          tester,
          stored: <DownloadedItem>[
            const DownloadedItem(
              pid: _book,
              sizeBytes: 4194304,
              files: 3,
              complete: false,
            ),
          ],
        );
        downloads.emit(
          const DownloadProgress(pid: _book, fraction: 0.4, complete: false),
        );
        await tester.pumpAndSettle();
        expect(find.text('Transferring'), findsOneWidget);

        downloads.setStored(const <DownloadedItem>[]);
        downloads.emit(ending);
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        expect(find.text('Transferring'), findsNothing);
        expect(find.byType(MediaListRow), findsNothing);
      });
    }

    testWidgets('a transfer the wifi-only gate holds reads as held', (
      tester,
    ) async {
      // One state, one reading: the row says what the book's pill and the
      // player's icon say, and stops once the gate opens.
      final net = _Net();
      final gate = WifiOnlyGate(connectivity: net, wifiOnly: () => true);
      addTearDown(gate.dispose);
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 3,
            complete: false,
            active: true,
          ),
        ],
        gate: gate,
      );

      MediaTileData row() =>
          tester.widget<MediaListRow>(find.byType(MediaListRow).first).data;
      expect(row().status, 'Waiting for wifi');
      expect(
        row().statusSpoken,
        'Waiting for wifi. Download on wifi only is on',
      );

      net.move(ConnectionCost.unmetered);
      await tester.pumpAndSettle();
      expect(row().status, isNull);
    });

    testWidgets('a transfer that waits for its server says so until it goes '
        'on, and for wifi first', (tester) async {
      final net = _Net();
      final gate = WifiOnlyGate(connectivity: net, wifiOnly: () => true);
      addTearDown(gate.dispose);
      DownloadedItem item(DownloadWait? waiting) => DownloadedItem(
        pid: _book,
        sizeBytes: 4194304,
        files: 3,
        complete: false,
        active: true,
        waiting: waiting,
      );
      await pump(
        tester,
        stored: <DownloadedItem>[item(DownloadWait.server)],
        gate: gate,
      );
      MediaTileData row() =>
          tester.widget<MediaListRow>(find.byType(MediaListRow).first).data;
      expect(row().status, 'Waiting for wifi');

      net.move(ConnectionCost.unmetered);
      await tester.pumpAndSettle();
      expect(row().status, 'Waiting for server');
      expect(row().statusSpoken, 'Waiting for server. Tries again by itself');

      for (final (waiting, words) in [
        (null, null),
        (DownloadWait.server, 'Waiting for server'),
        (DownloadWait.leave, 'The server refused the download'),
      ]) {
        downloads.setStored(<DownloadedItem>[item(waiting)]);
        downloads.emit(
          DownloadProgress(
            pid: _book,
            fraction: 0.4,
            complete: false,
            waiting: waiting,
          ),
        );
        await tester.pumpAndSettle();
        expect(row().status, words);
        expect(row().progress, closeTo(0.4, 0.001));
      }
      await _tap(tester, SemanticsIds.downloadPause(_book));
      expect(row().status, isNull);
    });

    testWidgets('what happened with the screen closed is there as it opens '
        'again', (tester) async {
      final open = ValueNotifier(true);
      addTearDown(open.dispose);
      DownloadedItem item(DownloadWait? waiting) => DownloadedItem(
        pid: _book,
        sizeBytes: 4194304,
        files: 3,
        complete: false,
        active: true,
        waiting: waiting,
      );
      await pump(
        tester,
        stored: <DownloadedItem>[item(null)],
        screen: ValueListenableBuilder(
          valueListenable: open,
          builder: (_, open, _) =>
              open ? const DownloadsScreen() : const SizedBox.shrink(),
        ),
      );
      open.value = false;
      await tester.pumpAndSettle();
      downloads.setStored(<DownloadedItem>[item(DownloadWait.server)]);
      downloads.emit(
        const DownloadProgress(
          pid: _book,
          fraction: 0.4,
          complete: false,
          waiting: DownloadWait.server,
        ),
      );
      await tester.pumpAndSettle();

      open.value = true;
      await tester.pumpAndSettle();

      final row = tester.widget<MediaListRow>(find.byType(MediaListRow).first);
      expect(row.data.status, 'Waiting for server');
    });

    testWidgets('every row reads the one gate, and no row asks the device', (
      tester,
    ) async {
      final net = _Net();
      final gate = WifiOnlyGate(connectivity: net, wifiOnly: () => true);
      addTearDown(gate.dispose);
      downloads.dispose();
      final counting = downloads = _CountingDownloads();
      await pump(
        tester,
        stored: <DownloadedItem>[
          for (final pid in [_book, _track])
            DownloadedItem(
              pid: pid,
              sizeBytes: 1024,
              files: 1,
              complete: false,
              active: true,
            ),
        ],
        gate: gate,
      );

      final rows = tester.widgetList<MediaListRow>(find.byType(MediaListRow));
      expect(
        [for (final r in rows) r.data.status],
        ['Waiting for wifi', 'Waiting for wifi'],
      );
      expect(net.asked, 1);
      expect(counting.probes, 0);
    });

    testWidgets('a paused row is not held, and is again once resumed', (
      tester,
    ) async {
      final net = _Net();
      final gate = WifiOnlyGate(connectivity: net, wifiOnly: () => true);
      addTearDown(gate.dispose);
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 3,
            complete: false,
            active: true,
          ),
        ],
        gate: gate,
      );
      MediaTileData row() =>
          tester.widget<MediaListRow>(find.byType(MediaListRow).first).data;
      expect(row().status, 'Waiting for wifi');

      await _tap(tester, SemanticsIds.downloadPause(_book));
      expect(row().status, isNull);
      expect(row().statusSpoken, isNull);

      await _tap(tester, SemanticsIds.downloadResume(_book));
      expect(row().status, 'Waiting for wifi');
    });

    testWidgets('a pause keeps the bar where it was and reloads the row', (
      tester,
    ) async {
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 3,
            complete: false,
            active: true,
          ),
        ],
      );
      downloads.emit(
        const DownloadProgress(pid: _book, fraction: 0.4, complete: false),
      );
      await tester.pumpAndSettle();

      // Paused by something other than this screen's button.
      downloads.setStored(<DownloadedItem>[
        const DownloadedItem(
          pid: _book,
          sizeBytes: 4194304,
          files: 3,
          complete: false,
          paused: true,
        ),
      ]);
      downloads.emit(
        const DownloadProgress(
          pid: _book,
          fraction: 0.4,
          complete: false,
          paused: true,
        ),
      );
      await tester.pumpAndSettle();

      final row = tester.widget<MediaListRow>(find.byType(MediaListRow).first);
      expect(row.data.progress, closeTo(0.4, 0.001));
      expect(_byId(SemanticsIds.downloadResume(_book)), findsOneWidget);
    });

    testWidgets('a transfer nothing moves is not held, as its pill is not', (
      tester,
    ) async {
      // Parked on a not-found, or rows left with no transfer: the book's
      // pill offers the download, so the row must not say it is waiting.
      final net = _Net();
      final gate = WifiOnlyGate(connectivity: net, wifiOnly: () => true);
      addTearDown(gate.dispose);
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 3,
            complete: false,
          ),
        ],
        gate: gate,
      );

      final row = tester.widget<MediaListRow>(find.byType(MediaListRow).first);
      expect(row.data.status, isNull);
      expect(row.data.statusSpoken, isNull);
    });

    testWidgets('a bar moves as the stream reports', (tester) async {
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 3,
            complete: false,
          ),
        ],
      );

      downloads.emit(
        const DownloadProgress(pid: _book, fraction: 0.4, complete: false),
      );
      await tester.pumpAndSettle();

      final row = tester.widget<MediaListRow>(find.byType(MediaListRow).first);
      expect(row.data.progress, closeTo(0.4, 0.001));
    });

    testWidgets('a pause from an earlier run, resumed with the gate shut, '
        'reads held', (tester) async {
      final gate = WifiOnlyGate(connectivity: _Net(), wifiOnly: () => true);
      addTearDown(gate.dispose);
      await pump(
        tester,
        stored: <DownloadedItem>[
          // What the manager recovers a pause as: paused, and not active.
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 3,
            complete: false,
            paused: true,
          ),
        ],
        gate: gate,
      );
      MediaTileData row() =>
          tester.widget<MediaListRow>(find.byType(MediaListRow).first).data;
      expect(row().status, isNull);

      await _tap(tester, SemanticsIds.downloadResume(_book));

      expect(downloads.resumed, [_book]);
      expect(_byId(SemanticsIds.downloadPause(_book)), findsOneWidget);
      expect(row().status, 'Waiting for wifi');
    });

    testWidgets('a pause from an earlier visit, resumed with the gate shut, '
        'reads held', (tester) async {
      final gate = WifiOnlyGate(connectivity: _Net(), wifiOnly: () => true);
      addTearDown(gate.dispose);
      downloads.setStored(<DownloadedItem>[
        const DownloadedItem(
          pid: _book,
          sizeBytes: 4194304,
          files: 3,
          complete: false,
          active: true,
        ),
      ]);
      final db = await _mirror();
      final repo = FakeRepository();
      final visible = ValueNotifier<bool>(true);
      addTearDown(visible.dispose);
      await pumpApp(
        tester,
        ValueListenableBuilder<bool>(
          valueListenable: visible,
          builder: (context, shown, _) =>
              shown ? const DownloadsScreen() : const SizedBox.shrink(),
        ),
        container: appContainer(
          repo: repo,
          mirror: db,
          downloads: downloads,
          artwork: artwork,
          sync: SyncEngine(
            db: db,
            repository: repo,
            channelFactory: deadChannelFactory(),
          ),
          extra: [transferGateProvider.overrideWithValue(gate)],
        ),
      );
      MediaTileData row() =>
          tester.widget<MediaListRow>(find.byType(MediaListRow).first).data;
      await _tap(tester, SemanticsIds.downloadPause(_book));
      expect(row().status, isNull);

      // Leaving the screen takes the progress fold with it; the list of
      // what is held outlives it.
      visible.value = false;
      await tester.pumpAndSettle();
      visible.value = true;
      await tester.pumpAndSettle();
      await _tap(tester, SemanticsIds.downloadResume(_book));

      expect(downloads.resumed, [_book]);
      expect(_byId(SemanticsIds.downloadPause(_book)), findsOneWidget);
      expect(row().status, 'Waiting for wifi');
    });
  });

  group('covers pinned for offline', () {
    MediaTileData row(WidgetTester tester) =>
        tester.widget<MediaListRow>(find.byType(MediaListRow)).data;

    testWidgets('a row with nothing pinned draws its monogram and asks for '
        'nothing', (tester) async {
      await pump(tester, stored: <DownloadedItem>[_stored(_track)]);

      expect(row(tester).artwork, isNull);
      expect(artwork.requested, isEmpty);
    });

    group('with the real store', () {
      // Built outside the test's fake clock, as the compare awaits the mirror
      // from real time and a database opened under the fake one never
      // answers it there.
      var reach = false;
      // The art URL the server names for the track's cover now.
      const pinned = '$_trackArt?v=old';
      var cover = pinned;
      late Directory temp;
      late MirrorDatabase db;
      late FakeArtServer server;
      late FakeArtCache cache;
      late CachedArtworkStore store;

      setUp(() async {
        temp = Directory.systemTemp.createTempSync('waxdeck-downloads');
        db = await _mirror();
        // A pin is fetched only for an item the device holds.
        await db
            .into(db.downloadRecords)
            .insert(
              DownloadRecordsCompanion.insert(
                pid: _track,
                fileIndex: 0,
                essenceHash: 'essence',
                etag: '1-1',
                fileName: 'track.flac',
                localPath: '/downloads/track.flac',
                sizeBytes: 4194304,
                state: 'complete',
              ),
            );
        final pins = DriftArtworkPinStore(db);
        final old = await artPng(40);
        for (final rung in kOfflineArtworkRungs) {
          final file = File('${temp.path}/$rung.img')..writeAsBytesSync(old);
          await pins.put(
            ArtworkPinRecord(
              pid: _track,
              sizePx: rung,
              artUrl: pinned,
              etag: '"old-$rung"',
              localPath: file.path,
              sizeBytes: old.length,
              pinnedAt: DateTime.utc(2026, 11, 18),
            ),
          );
        }
        reach = false;
        cover = pinned;
        server = FakeArtServer();
        cache = FakeArtCache();
        store = CachedArtworkStore(
          baseUrl: _base,
          pins: pins,
          client: Dio()..httpClientAdapter = server,
          pinDirectory: temp,
          cache: cache,
          coverVersions: (pids) async => {for (final pid in pids) pid: cover},
          reachable: () => reach,
        );
      });

      tearDown(() async {
        store.dispose();
        temp.deleteSync(recursive: true);
      });

      testWidgets('a stored row draws its pinned cover with no server, and '
          'a catalog move that changed the cover rewrites the pin, which '
          'the row draws under its new version', (tester) async {
        await pump(
          tester,
          stored: <DownloadedItem>[_stored(_track)],
          mirror: db,
          store: store,
        );
        expect(row(tester).artwork!(64), store.imageFor(pinned, 64));
        await coverDraws(tester, 40);
        expect(cache.asked, isEmpty, reason: 'the disk cache fetches nothing');
        expect(
          server.requested,
          isEmpty,
          reason: 'the pin is read, and the store asks nothing of its own',
        );

        // What a catalog frame does, with the server back long enough for
        // the compare to bring the pin up to date.
        cover = '$_trackArt?v=new';
        final fresh = (await tester.runAsync(() => artPng(24)))!;
        for (final rung in kOfflineArtworkRungs) {
          server.serveBytes('$cover&size=$rung', fresh);
        }
        reach = true;
        await tester.runAsync(() async {
          store.catalogChanged();
          await store.settled;
        });
        expect(server.requested, [
          for (final rung in kOfflineArtworkRungs) '$cover&size=$rung',
        ]);
        for (final rung in kOfflineArtworkRungs) {
          server.cut('$cover&size=$rung');
        }
        reach = false;
        final held = await tester.runAsync(() => store.bytesFor(cover, 1024));
        expect(held, fresh, reason: 'drawn off the new pin from here on');
        expect(cache.asked, isEmpty);

        // The list read again, as a pin landing has it read: the row's
        // URL moved with the pin, so the new picture is drawn.
        ProviderScope.containerOf(tester.element(find.byType(DownloadsScreen)))
            .invalidate(downloadsProvider);
        await tester.pumpAndSettle();
        expect(row(tester).artwork!(64), store.imageFor(cover, 64));
        await coverDraws(tester, 24);
      });

      testWidgets('on a network the download setting refuses, a replaced '
          'cover reaches the row under its new version while its pin waits', (
        tester,
      ) async {
        final metered = CachedArtworkStore(
          baseUrl: _base,
          pins: DriftArtworkPinStore(db),
          client: Dio()..httpClientAdapter = server,
          pinDirectory: temp,
          cache: cache,
          pinGate: const _Shut(),
          coverVersions: (pids) async => {for (final pid in pids) pid: cover},
          reachable: () => reach,
        );
        addTearDown(metered.dispose);
        await pump(
          tester,
          stored: <DownloadedItem>[_stored(_track)],
          mirror: db,
          store: metered,
        );
        expect(row(tester).artwork!(64), metered.imageFor(pinned, 64));

        cover = '$_trackArt?v=new';
        reach = true;
        await tester.runAsync(() async {
          metered.catalogChanged();
          await metered.settled;
        });
        expect(server.requested, isEmpty, reason: 'the pin waits');

        ProviderScope.containerOf(tester.element(find.byType(DownloadsScreen)))
            .invalidate(downloadsProvider);
        await tester.pumpAndSettle();
        expect(row(tester).artwork!(64), metered.imageFor(cover, 64));
      });

      testWidgets('a row whose cover a sign-out took draws it once the server '
          'is in reach, and off its pin with the server gone again', (
        tester,
      ) async {
        // The audio kept, every pin dropped.
        await tester.runAsync(store.forgetEverything);
        final picture = (await tester.runAsync(() => artPng(24)))!;
        for (final rung in kOfflineArtworkRungs) {
          server.serveBytes('$pinned&size=$rung', picture);
        }
        await pump(
          tester,
          stored: <DownloadedItem>[_stored(_track)],
          mirror: db,
          store: store,
        );
        expect(row(tester).artwork, isNull);

        reach = true;
        final container = ProviderScope.containerOf(
          tester.element(find.byType(DownloadsScreen)),
        );
        await tester.runAsync(() async {
          await pinHeldCovers(container);
          await store.settled;
        });
        await tester.pumpAndSettle();
        expect(row(tester).artwork!(64), store.imageFor(pinned, 64));
        await coverDraws(tester, 24);

        // A later visit, nothing decoded and nobody to ask.
        reach = false;
        for (final rung in kOfflineArtworkRungs) {
          server.cut('$pinned&size=$rung');
        }
        server.requested.clear();
        cache.asked.clear();
        await tester.pumpWidget(const SizedBox());
        PaintingBinding.instance.imageCache.clear();
        await pump(
          tester,
          stored: <DownloadedItem>[_stored(_track)],
          mirror: db,
          store: store,
        );
        expect(row(tester).artwork!(64), store.imageFor(pinned, 64));
        await coverDraws(tester, 24);
        expect(cache.asked, isEmpty);
        expect(server.requested, isEmpty);
      });
    });

    testWidgets('a cover pinned while the server was at another address is '
        "the row's under this one", (tester) async {
      final db = await _mirror();
      await DriftArtworkPinStore(db).put(
        ArtworkPinRecord(
          pid: _track,
          sizePx: 1024,
          artUrl: 'http://old.local:4420/api/v1/items/$_track/art',
          etag: '"1024"',
          localPath: '/art/$_track-1024.img',
          sizeBytes: 1024,
          pinnedAt: DateTime.utc(2026, 11, 18),
        ),
      );

      await pump(tester, stored: <DownloadedItem>[_stored(_track)], mirror: db);

      expect(row(tester).artwork?.cover, _trackArt);
    });

    testWidgets('a cover pinned after the list was built reaches its row', (
      tester,
    ) async {
      final db = await _mirror();
      final pinning = _PinningArtworkStore(db);
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 1,
            complete: false,
          ),
        ],
        mirror: db,
        store: pinning,
      );
      final container = ProviderScope.containerOf(
        tester.element(find.byType(DownloadsScreen)),
      );
      final starting = container
          .read(downloadStateProvider(_book).notifier)
          .start(artUrl: _bookArt);
      await tester.pump();

      // The audio lands and the list is built again, before the cover has.
      downloads.byPid[_book] = testLocal('/books/one.m4b');
      downloads.setStored(<DownloadedItem>[_stored(_book)]);
      downloads.emit(
        const DownloadProgress(pid: _book, fraction: 1, complete: true),
      );
      await tester.pumpAndSettle();
      expect(pinning.pinned, [_book]);
      expect(row(tester).artwork, isNull);

      pinning.landing.complete();
      await tester.pumpAndSettle();
      await starting;

      expect(row(tester).artwork?.cover, _bookArt);
      expect(pinning.requested, contains(_bookArt));
    });

    testWidgets('a cover that lands after the app has let go of its '
        'providers is not an error', (tester) async {
      final db = await _mirror();
      final pinning = _PinningArtworkStore(db);
      await pump(
        tester,
        stored: <DownloadedItem>[
          const DownloadedItem(
            pid: _book,
            sizeBytes: 4194304,
            files: 1,
            complete: false,
          ),
        ],
        mirror: db,
        store: pinning,
      );
      final container = ProviderScope.containerOf(
        tester.element(find.byType(DownloadsScreen)),
      );
      final starting = container
          .read(downloadStateProvider(_book).notifier)
          .start(artUrl: _bookArt);
      await tester.pump();
      downloads.byPid[_book] = testLocal('/books/one.m4b');
      downloads.setStored(<DownloadedItem>[_stored(_book)]);
      downloads.emit(
        const DownloadProgress(pid: _book, fraction: 1, complete: true),
      );
      await tester.pumpAndSettle();
      expect(pinning.pinned, [_book]);

      // The tree goes, and its container with it.
      await tester.pumpWidget(const SizedBox());
      pinning.landing.complete();
      await tester.pumpAndSettle();
      await starting;
    });
  });

  testWidgets('a download notification opens the screen, and its arrow walks '
      'back through Notifications to the album', (tester) async {
    tester.view.physicalSize = const Size(1000, 900);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository(
      sessionState: const SessionState(
        authenticated: true,
        user: WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']),
      ),
    )..albums[_album] = const AlbumDetail(pid: _album, title: 'Gullwing');
    final container = await pumpWholeApp(
      tester,
      container: appContainer(repo: repo, downloads: downloads),
      disableAnimations: true,
    );
    final router = container.read(routerProvider);
    router.go(WaxRoute.musicBucket(MusicDimension.albums, _album));
    await tester.pumpAndSettle();
    router.go(WaxRoute.notifications);
    await tester.pumpAndSettle();
    container
        .read(localNotificationsProvider.notifier)
        .recordDownloadCompleted(at: DateTime.now());
    await tester.pumpAndSettle();

    await tester.tap(
      find.bySemanticsIdentifier(
        SemanticsIds.notificationRowPlain(NotificationKind.download.token),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byType(DownloadsScreen), findsOneWidget);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.navBack));
    await tester.pumpAndSettle();
    expect(find.byType(NotificationsScreen), findsOneWidget);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.navBack));
    await tester.pumpAndSettle();
    expect(find.byType(AlbumScreen), findsOneWidget);
  });
}

/// Pins a cover in the mirror once [landing] is let go: a cover still on
/// its way when the audio has landed.
class _PinningArtworkStore extends FakeArtworkStore {
  _PinningArtworkStore(this.db);

  final MirrorDatabase db;
  final landing = Completer<void>();

  @override
  Future<void> pinForOffline(String pid, String? artUrl) async {
    await super.pinForOffline(pid, artUrl);
    await landing.future;
    await DriftArtworkPinStore(db).put(
      ArtworkPinRecord(
        pid: pid,
        sizePx: 1024,
        artUrl: artUrl!,
        etag: '"1024"',
        localPath: '/art/$pid-1024.img',
        sizeBytes: 1024,
        pinnedAt: DateTime.utc(2026, 11, 18),
      ),
    );
  }
}

/// A connection that starts on mobile data and moves when told.
class _Net implements ConnectivityPort {
  ConnectionCost now = ConnectionCost.metered;
  final _costs = StreamController<ConnectionCost>.broadcast();

  /// How many times the platform was asked.
  var asked = 0;

  @override
  Future<ConnectionCost> cost() async {
    asked++;
    return now;
  }

  @override
  Stream<ConnectionCost> get costs => _costs.stream;

  @override
  Stream<void> get returns => const Stream<void>.empty();

  void move(ConnectionCost cost) {
    now = cost;
    _costs.add(cost);
  }
}

/// Counts the reads a per-item download state makes of the device.
class _CountingDownloads extends FakeDownloads {
  var probes = 0;

  @override
  Future<DownloadedItem?> storedItem(String pid) {
    probes++;
    return super.storedItem(pid);
  }

  @override
  Future<bool> isComplete(String pid) {
    probes++;
    return super.isComplete(pid);
  }
}

/// The gate on a network the download setting refuses.
class _Shut implements TransferGate {
  const _Shut();

  @override
  Future<bool> isOpen() async => false;

  @override
  Stream<bool> get changes => const Stream<bool>.empty();
}
