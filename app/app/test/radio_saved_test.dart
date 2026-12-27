import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/explain_error.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/radio/radio_controller.dart';
import 'package:waxdeck/src/radio/radio_saved_controller.dart';
import 'package:waxdeck/src/radio/radio_saved_menu.dart';
import 'package:waxdeck/src/radio/radio_saved_screen.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'router_stack.dart';
import 'sheet_notes.dart';

RadioSavedSong _song({
  required String pid,
  required String line,
  String? artist,
  String? title,
  String? inLibraryPid,
  bool hasArt = false,
}) => RadioSavedSong(
  pid: pid,
  nowPlaying: line,
  artist: artist,
  title: title,
  stationPid: 'rs-01JZX5N8QW3F4V9T2B7KDSTATN1',
  stationName: 'Coastal FM',
  heardAt: DateTime.utc(2026, 7, 1),
  inLibraryPid: inLibraryPid,
  hasArt: hasArt,
);

FakeRepository _seeded(int count) {
  final repo = FakeRepository();
  for (var i = 0; i < count; i++) {
    repo.seedSavedSong(_song(pid: 'rw-$i', line: 'Artist - Song $i'));
  }
  return repo;
}

Future<ProviderContainer> _pump(
  WidgetTester tester,
  FakeRepository repo, {
  FakeEngine? engine,
  Size size = const Size(1600, 1000),
}) async {
  // Desktop-sized: the identify handoff pushes the review entry, which
  // sits inside the admin console's sidebar shell and wants the width.
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return pumpApp(
    tester,
    const RadioSavedScreen(),
    container: appContainer(
      repo: repo,
      engine: engine,
      // The tests that tune a station pass an engine to tune it through,
      // with an in-memory settings store beside it.
      settings: engine == null ? null : MemoryClientSettingsStore(),
    ),
  );
}

void main() {
  for (final left in <bool>[false, true]) {
    testWidgets(
      'a removal refused ${left ? 'once the list has gone' : 'while '
                'it is up'} is said in the shell',
      (tester) async {
        const refusal = WaxDeckApiException(
          code: 'unavailable',
          message: 'the server is restarting',
        );
        final gate = Completer<void>();
        final repo = FakeRepository()
          ..seedSavedSong(
            _song(pid: 'rw-1', line: 'Salt Harbour - The Bree Trio'),
          )
          ..deleteSavedSongGate = gate.future
          ..deleteSavedSongError = refusal;
        final container = await _pump(tester, repo);

        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.radioSavedRemove('rw-1')),
        );
        await tester.pump();
        if (left) await leaveScreen(tester, container);
        gate.complete();
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        expect(
          shellMessageText(container.read(shellMessagesProvider)),
          explainError(AppLocalizationsEn(), refusal),
        );
      },
    );
  }

  group('the list while a page loads', () {
    // Fifty-two songs: the second page holds rw-1 and rw-0.
    ({ProviderContainer container, FakeRepository repo}) paged() {
      final repo = FakeRepository();
      for (var i = 0; i < RadioSavedController.pageSize + 2; i++) {
        repo.seedSavedSong(_song(pid: 'rw-$i', line: 'Artist - Song $i'));
      }
      final container = appContainer(repo: repo);
      final held = container.listen(radioSavedProvider, (_, _) {});
      addTearDown(held.close);
      return (container: container, repo: repo);
    }

    List<String> pids(ProviderContainer container) => [
      for (final song in container.read(radioSavedProvider).value!.songs)
        song.pid,
    ];

    test('a song let go of meanwhile stays gone', () async {
      final h = paged();
      await h.container.read(radioSavedProvider.future);
      final list = h.container.read(radioSavedProvider.notifier);
      final gate = h.repo.savedPageGate = Completer<void>();
      final more = list.loadMore();
      list
        ..noteRemoved('rw-51')
        ..noteRemoved('rw-0');
      gate.complete();
      await more;

      expect(pids(h.container), isNot(contains('rw-51')));
      expect(pids(h.container), isNot(contains('rw-0')));
      expect(pids(h.container), contains('rw-1'));
    });

    test('a song kept meanwhile stays, once', () async {
      final h = paged();
      await h.container.read(radioSavedProvider.future);
      final list = h.container.read(radioSavedProvider.notifier);
      final gate = h.repo.savedPageGate = Completer<void>();
      final more = list.loadMore();
      list
        ..noteSaved(_song(pid: 'rw-new', line: 'New - Song'))
        ..noteSaved(_song(pid: 'rw-0', line: 'Artist - Song 0'));
      gate.complete();
      await more;

      final held = pids(h.container);
      expect(held.first, 'rw-0');
      expect(held, contains('rw-new'));
      expect(held.where((pid) => pid == 'rw-0'), hasLength(1));
      expect(held, hasLength(RadioSavedController.pageSize + 3));
    });

    test('a failed delete puts the row back and paging goes on', () async {
      final h = paged();
      await h.container.read(radioSavedProvider.future);
      final list = h.container.read(radioSavedProvider.notifier);
      final deleting = Completer<void>();
      h.repo
        ..deleteSavedSongGate = deleting.future
        ..deleteSavedSongError = const WaxDeckApiException(
          code: 'unavailable',
          message: 'the server is restarting',
        );
      final gate = h.repo.savedPageGate = Completer<void>();
      final more = list.loadMore();
      final removal = list.remove('rw-51');
      gate.complete();
      await more;
      deleting.complete();
      await expectLater(removal, throwsA(isA<WaxDeckApiException>()));

      final state = h.container.read(radioSavedProvider).value!;
      expect(state.loadingMore, isFalse);
      expect(pids(h.container).first, 'rw-51');
      expect(pids(h.container), contains('rw-0'));
    });
  });

  testWidgets('the list names what was heard and where', (tester) async {
    final repo = FakeRepository()
      ..seedSavedSong(
        _song(
          pid: 'rw-1',
          line: 'Salt Harbour - The Bree Trio',
          artist: 'Salt Harbour',
          title: 'The Bree Trio',
        ),
      )
      // An announcement nothing parsed out of still saves, and the row
      // leads with the line the listener saw.
      ..seedSavedSong(_song(pid: 'rw-2', line: 'Coastal FM overnight'));
    await _pump(tester, repo);

    expect(find.text('The Bree Trio'), findsOneWidget);
    // Who it is by and where it was heard ride one caption, so the
    // row's own controls keep the end of it.
    expect(find.text('Salt Harbour · Coastal FM'), findsOneWidget);
    expect(find.text('Coastal FM overnight'), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedEntry('rw-1')),
      findsOneWidget,
    );
  });

  testWidgets('a row the library has since acquired says so', (tester) async {
    final repo = FakeRepository()
      ..seedSavedSong(
        _song(
          pid: 'rw-1',
          line: 'Salt Harbour - The Bree Trio',
          artist: 'Salt Harbour',
          title: 'The Bree Trio',
          inLibraryPid: 'tr-01JZX5N8QW3F4V9T2B7KDEXAMPLE',
        ),
      )
      ..seedSavedSong(
        _song(
          pid: 'rw-2',
          line: 'Nobody - Nothing',
          artist: 'Nobody',
          title: 'Nothing',
        ),
      );
    await _pump(tester, repo);

    expect(find.textContaining('In your library now'), findsOneWidget);
  });

  testWidgets('a row can be forgotten and leaves the list', (tester) async {
    final repo = FakeRepository()
      ..seedSavedSong(
        _song(
          pid: 'rw-1',
          line: 'Salt Harbour - The Bree Trio',
          artist: 'Salt Harbour',
          title: 'The Bree Trio',
        ),
      );
    final container = await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedRemove('rw-1')),
    );
    await tester.pumpAndSettle();

    expect(find.text('The Bree Trio'), findsNothing);
    expect(container.read(radioSavedProvider).value?.songs, isEmpty);
    expect((await repo.listRadioSavedSongs()).songs, isEmpty);
  });

  testWidgets('forgetting the song on air empties its heart', (tester) async {
    final station = RadioStation(
      pid: 'rs-01JZX5N8QW3F4V9T2B7KDSTATN1',
      name: 'Coastal FM',
      streamUrl: 'https://radio.example/stream',
      createdAt: DateTime.utc(2026, 7, 1),
    );
    final repo = FakeRepository()
      ..radioStationsByPid[station.pid] = station
      ..radioNowPlaying[station.pid] = 'Salt Harbour - The Bree Trio'
      ..seedSavedSong(_song(pid: 'rw-1', line: 'Salt Harbour - The Bree Trio'));
    final container = await _pump(tester, repo, engine: FakeEngine());
    await container.read(radioPlaybackProvider.notifier).play(station);
    await tester.pumpAndSettle();
    expect(container.read(radioPlaybackProvider).nowPlayingSaved, isTrue);

    // Rather than on the next poll, a quarter-minute on.
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedRemove('rw-1')),
    );
    await tester.pumpAndSettle();
    expect(container.read(radioPlaybackProvider).nowPlayingSaved, isFalse);
    await container.read(radioPlaybackProvider.notifier).stop();
  });

  testWidgets('leaving the list mid-delete still empties the heart', (
    tester,
  ) async {
    // The list is released with its screen, so a delete that answers
    // after the listener left finds its controller gone: touching it
    // then threw into the zone, and the heart kept its song.
    final station = RadioStation(
      pid: 'rs-01JZX5N8QW3F4V9T2B7KDSTATN1',
      name: 'Coastal FM',
      streamUrl: 'https://radio.example/stream',
      createdAt: DateTime.utc(2026, 7, 1),
    );
    final gate = Completer<void>();
    final repo = FakeRepository()
      ..radioStationsByPid[station.pid] = station
      ..radioNowPlaying[station.pid] = 'Salt Harbour - The Bree Trio'
      ..seedSavedSong(_song(pid: 'rw-1', line: 'Salt Harbour - The Bree Trio'))
      ..deleteSavedSongGate = gate.future;
    final container = await _pump(tester, repo, engine: FakeEngine());
    await container.read(radioPlaybackProvider.notifier).play(station);
    await tester.pumpAndSettle();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedRemove('rw-1')),
    );
    await tester.pump();
    await leaveScreen(tester, container);
    await tester.pumpAndSettle();

    gate.complete();
    await tester.pumpAndSettle();
    expect(tester.takeException(), isNull);
    expect(container.read(radioPlaybackProvider).nowPlayingSaved, isFalse);
    await container.read(radioPlaybackProvider.notifier).stop();
  });

  testWidgets('the list is read again when it is opened again', (tester) async {
    // A song kept on another device showed up only after a restart: the
    // list was fetched once and held for the session.
    final repo = FakeRepository()
      ..seedSavedSong(
        _song(
          pid: 'rw-1',
          line: 'Salt Harbour - The Bree Trio',
          artist: 'Salt Harbour',
          title: 'The Bree Trio',
        ),
      );
    final container = await _pump(tester, repo);
    expect(find.text('The Bree Trio'), findsOneWidget);

    // Closed the way leaving the screen closes it: the scope stays, and
    // nothing reads the list any more.
    await leaveScreen(tester, container);
    await tester.pumpAndSettle();
    repo.seedSavedSong(
      _song(
        pid: 'rw-2',
        line: 'Nightjar - Harbour Lights',
        artist: 'Nightjar',
        title: 'Harbour Lights',
      ),
    );
    await pumpApp(tester, const RadioSavedScreen(), container: container);
    expect(find.text('Harbour Lights'), findsOneWidget);
  });

  testWidgets('half a parsed pair searches the announcement instead', (
    tester,
  ) async {
    // The schema makes artist and title independently optional even
    // though this server sends them as a pair, and half a pair
    // interpolated would put the word "null" in a search box.
    final repo = FakeRepository()
      ..seedSavedSong(
        _song(
          pid: 'rw-1',
          line: 'Salt Harbour - The Bree Trio',
          artist: 'Salt Harbour',
        ),
      );
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedFind('rw-1')),
    );
    await tester.pumpAndSettle();

    expect(find.textContaining('null'), findsNothing);
  });

  testWidgets('an empty list explains where rows come from', (tester) async {
    await _pump(tester, FakeRepository());

    expect(find.text('Nothing saved yet'), findsOneWidget);
    expect(
      find.textContaining('Tap the heart while a station plays'),
      findsOneWidget,
    );
  });

  testWidgets('the row menu hands the song to Add-from-URL', (tester) async {
    final repo = FakeRepository()
      ..seedSavedSong(
        _song(
          pid: 'rw-1',
          line: 'Salt Harbour - The Bree Trio',
          artist: 'Salt Harbour',
          title: 'The Bree Trio',
        ),
      );
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedMore('rw-1')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedAcquire),
    );
    await tester.pumpAndSettle();

    expect(find.text('Add from URL'), findsOneWidget);
  });

  testWidgets('finding a song and identifying one do not share a glyph', (
    tester,
  ) async {
    // Two actions on the same row drawn with the same magnifying glass:
    // the always-visible one searches the library for the title, and
    // the menu's one works out what the recording is. A glance could
    // not tell them apart.
    final repo = FakeRepository()
      ..seedSavedSong(
        _song(
          pid: 'rw-1',
          line: 'Salt Harbour - The Bree Trio',
          artist: 'Salt Harbour',
          title: 'The Bree Trio',
        ),
      );
    await _pump(tester, repo);

    expect(
      tester
          .widget<WaxIconButton>(
            find.ancestor(
              of: find.bySemanticsIdentifier(
                SemanticsIds.radioSavedFind('rw-1'),
              ),
              matching: find.byType(WaxIconButton),
            ),
          )
          .glyph,
      WaxIcons.search,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedMore('rw-1')),
    );
    await tester.pumpAndSettle();

    expect(
      tester
          .widget<WaxOptionRow>(
            find.ancestor(
              of: find.bySemanticsIdentifier(SemanticsIds.radioSavedIdentify),
              matching: find.byType(WaxOptionRow),
            ),
          )
          .glyph,
      WaxIcons.fingerprint,
    );
  });

  testWidgets('the identify sheet waits within a short window', (tester) async {
    final gate = Completer<void>();
    final repo = FakeRepository()
      ..seedSavedSong(
        _song(
          pid: 'rw-1',
          line: 'Salt Harbour - The Bree Trio',
          artist: 'Salt Harbour',
          title: 'The Bree Trio',
        ),
      )
      ..reviewQueueGate = gate;
    await _pump(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedMore('rw-1')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedIdentify),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 400));
    // The menu above it has rows of its own; the window shrinks once the
    // identify sheet is the one up.
    tester.view.physicalSize = const Size(360, 300);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.pump();

    expect(find.byType(SkeletonShapes), findsOneWidget);
    expect(tester.takeException(), isNull);
    tester.view.resetPhysicalSize();
    gate.complete();
    await tester.pumpAndSettle();
  });

  testWidgets('the identify handoff lists pending singles and hands the '
      'parse to the one picked', (tester) async {
    final repo = FakeRepository()
      ..seedSavedSong(
        _song(
          pid: 'rw-1',
          line: 'Salt Harbour - The Bree Trio',
          artist: 'Salt Harbour',
          title: 'The Bree Trio',
        ),
      );
    repo.reviewEntries = <ReviewEntry>[
      _reviewEntry('rv-1'),
      // An album-sized unit cannot honestly be one radio song, and a
      // decided entry has nothing left to search.
      _reviewEntry('rv-2', trackCount: 9),
      _reviewEntry('rv-3', status: 'applied'),
    ];
    repo.reviewEntryDetails['rv-1'] = _reviewEntry('rv-1');
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedMore('rw-1')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedIdentify),
    );
    await tester.pumpAndSettle();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedIdentifyEntry('rv-1')),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedIdentifyEntry('rv-2')),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedIdentifyEntry('rv-3')),
      findsNothing,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedIdentifyEntry('rv-1')),
    );
    await tester.pumpAndSettle();

    expect(repo.reidentifyCalls.single, (
      entryId: 'rv-1',
      artist: 'Salt Harbour',
      album: null,
      title: 'The Bree Trio',
    ));
    // Onto the entry, where the candidates the search finds land: the
    // route mounts the review surface with this entry open, and the
    // identify group is the part of it the handoff exists to reach.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyGroup),
      findsOneWidget,
    );
    expect(pushesOn(routerOf(tester)), 0);
  });

  testWidgets('an unparsed announcement hands the whole line', (tester) async {
    final repo = FakeRepository()
      ..seedSavedSong(_song(pid: 'rw-1', line: 'Coastal FM overnight'));
    repo.reviewEntries = <ReviewEntry>[_reviewEntry('rv-1')];
    repo.reviewEntryDetails['rv-1'] = _reviewEntry('rv-1');
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedMore('rw-1')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedIdentify),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedIdentifyEntry('rv-1')),
    );
    await tester.pumpAndSettle();

    expect(repo.reidentifyCalls.single, (
      entryId: 'rv-1',
      artist: null,
      album: null,
      title: 'Coastal FM overnight',
    ));
  });

  testWidgets('no pending singles says where they come from', (tester) async {
    final repo = FakeRepository()
      ..seedSavedSong(
        _song(
          pid: 'rw-1',
          line: 'Salt Harbour - The Bree Trio',
          artist: 'Salt Harbour',
          title: 'The Bree Trio',
        ),
      );
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedMore('rw-1')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.radioSavedIdentify),
    );
    await tester.pumpAndSettle();

    expect(find.textContaining('No pending single tracks'), findsOneWidget);
    expect(repo.reidentifyCalls, isEmpty);
  });

  // The sheet lies over the list the shell draws its bar on.
  group('what the identify sheet says for itself', () {
    const refusal = WaxDeckApiException(
      code: 'internal',
      message: 'boom',
      statusCode: 500,
    );
    final en = AppLocalizationsEn();
    Finder sheet() => find.byType(RadioSavedIdentifySheet);
    Finder entry() => find.bySemanticsIdentifier(
      SemanticsIds.radioSavedIdentifyEntry('rv-1'),
    );

    Future<(FakeRepository, ProviderContainer)> open(
      WidgetTester tester,
    ) async {
      final repo = FakeRepository(sessionState: testListenerSession())
        ..seedSavedSong(_song(pid: 'rw-1', line: 'Coastal FM overnight'));
      repo.reviewEntries = <ReviewEntry>[_reviewEntry('rv-1')];
      final container = await _pump(tester, repo, size: const Size(400, 800));
      // A bell row is a signed-in visitor's.
      await container.read(authControllerProvider.future);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.radioSavedMore('rw-1')),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.radioSavedIdentify),
      );
      await tester.pumpAndSettle();
      return (repo, container);
    }

    testWidgets('a refused search, until the next try', (tester) async {
      final (repo, container) = await open(tester);
      repo.reviewError = refusal;

      await tester.tap(entry());
      await tester.pumpAndSettle();
      final said = explainError(en, refusal);
      expectSaidIn(tester, sheet(), said);
      expect(container.read(shellMessagesProvider), isNull);

      repo.reidentifyGate = Completer<void>();
      await tester.tap(entry());
      await tester.pump();
      expect(find.text(said), findsNothing);
      repo.reidentifyGate!.complete();
      await tester.pumpAndSettle();
      expectSaidIn(tester, sheet(), said);
    });

    testWidgets('a refusal that lands once it was dismissed is on the bell', (
      tester,
    ) async {
      final (repo, container) = await open(tester);
      repo
        ..reviewError = refusal
        ..reidentifyGate = Completer<void>();
      await tester.tap(entry());
      await tester.pump();

      Navigator.of(tester.element(sheet())).pop();
      await tester.pumpAndSettle();
      repo.reidentifyGate!.complete();
      await tester.pumpAndSettle();

      expect(reportedOnBell(container), [
        '${explainError(en, refusal)}\nIdentify as "Coastal FM overnight"',
      ]);
    });
  });

  group('paging', () {
    Future<void> toTheEnd(WidgetTester tester) async {
      for (var i = 0; i < 20; i++) {
        await tester.drag(
          find.byType(CustomScrollView).first,
          const Offset(0, -2000),
        );
        await tester.pumpAndSettle();
      }
    }

    testWidgets('scrolling near the end reads the next page', (tester) async {
      final repo = _seeded(120);
      await _pump(tester, repo, size: const Size(800, 600));
      expect(repo.radioSavedCursors, <String?>[null]);

      await toTheEnd(tester);
      expect(
        repo.radioSavedCursors,
        containsAllInOrder(<String?>[null, '50', '100']),
      );
    });

    testWidgets('a window the first page cannot fill reads the next', (
      tester,
    ) async {
      final repo = _seeded(60);
      await _pump(tester, repo, size: const Size(800, 9000));

      expect(repo.radioSavedCursors, <String?>[null, '50']);
    });
  });
}

/// A review entry in the fake's queue; the defaults are the shape the
/// identify sheet offers, and a test departs from them one field at a
/// time.
ReviewEntryDetail _reviewEntry(
  String id, {
  int trackCount = 1,
  String status = 'pending',
}) => ReviewEntryDetail(
  id: id,
  kind: 'import',
  status: status,
  mediaType: MediaType.music,
  origin: 'acquisition',
  title: 'brree trio official audio',
  artist: 'Topic Channel',
  trackCount: trackCount,
  createdAt: DateTime.utc(2026, 8, 1),
  candidates: const [],
);
