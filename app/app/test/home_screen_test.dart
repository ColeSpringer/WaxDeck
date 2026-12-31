import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/books/book_screen.dart';
import 'package:waxdeck/src/discovery/track_list_screen.dart';
import 'package:waxdeck/src/home/home_screen.dart';
import 'package:waxdeck/src/home/home_shelves.dart';
import 'package:waxdeck/src/home/item_shelf.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/library/list_order.dart';
import 'package:waxdeck/src/library/page_walk.dart';
import 'package:waxdeck/src/music/artist_screen.dart';
import 'package:waxdeck/src/music/index_screen.dart';
import 'package:waxdeck/src/music/listing_screen.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/podcasts/episode_screen.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/review/review_controller.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/sync/server_event_bus.dart';
import 'package:waxdeck/src/sync/streamed_play_states.dart';
import 'package:waxdeck/src/sync/sync_binder.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'player_host.dart';
import 'router_stack.dart';
import 'secondary_click.dart';

const _uploader = WaxDeckUser(
  id: 'us-01JZX5N8QW3F4V9T2B7KDUPLOAD',
  username: 'uploader',
  roles: ['member'],
  uploadEnabled: true,
);

const _sealed = 'tr-01JZX5N8QW3F4V9T2B7KDSEALED';
const _halfHeard = 'tr-01JZX5N8QW3F4V9T2B7KDHALF01';
const _favourite = 'tr-01JZX5N8QW3F4V9T2B7KDFAVE01';
const _book = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK01';

ItemSummary _track(String pid, String title) =>
    testItem(pid, title: title, artist: 'The Bree Trio');

Finder _byId(String id) => find.bySemanticsIdentifier(id);

/// A library with something on every shelf, so the screen's own hiding
/// rule is what a missing shelf means rather than an empty fixture.
FakeRepository _repo() {
  final repo = FakeRepository(
    items: <ItemSummary>[
      _track(_sealed, 'Still Sealed'),
      _track(_halfHeard, 'Half Heard'),
      _track(_favourite, 'Old Favourite'),
      ItemSummary(
        pid: _book,
        mediaType: MediaType.audiobook,
        title: 'There And Back Again',
        artist: 'B. Baggins',
        durationMs: 3600000,
      ),
    ],
  );
  repo.browseLists[DiscoveryList.recentlyAdded] = <ItemSummary>[
    _track(_sealed, 'Still Sealed'),
  ];
  repo.browseLists[DiscoveryList.neverPlayed] = <ItemSummary>[
    _track(_sealed, 'Still Sealed'),
  ];
  repo.browseLists[DiscoveryList.rediscover] = <ItemSummary>[
    _track(_favourite, 'Old Favourite'),
  ];
  repo.browseLists[DiscoveryList.mostPlayed] = <ItemSummary>[
    _track(_halfHeard, 'Half Heard'),
  ];
  // Half heard counted a play once and is part way through again, which
  // is what puts a track on the resume shelf; the favourite was
  // finished, which keeps it off.
  repo.playPositions[_halfHeard] = 60000;
  repo.playStateLastPlayedAt[_halfHeard] = DateTime.utc(2026, 9, 30);
  repo.playStateUpdatedAt[_halfHeard] = DateTime.utc(2026, 10, 1);
  repo.playPositions[_favourite] = 214000;
  repo.finishedPids.add(_favourite);
  return repo;
}

/// The pids [shelf] draws, in its order.
List<String> _shelfOrder(WidgetTester tester, String shelf) {
  final prefix = SemanticsIds.shelfCard(shelf, '');
  return <String>[
    for (final card in tester.widgetList<MediaCard>(find.byType(MediaCard)))
      if (card.data.semanticsId case final id? when id.startsWith(prefix))
        id.substring(prefix.length),
  ];
}

/// Rows the listings drop for this caller after they cut a page, which
/// the contract allows (the server's content check still does it).
/// Titled to sort first, which is what puts whole empty pages at the head
/// of the listing.
List<ItemSummary> _foreignEpisodes(int count) => <ItemSummary>[
  for (var i = 0; i < count; i++)
    ItemSummary(
      pid: 'tr-01JZX5N8QW3F4V9T2B7KF${i.toString().padLeft(5, '0')}',
      mediaType: MediaType.podcast,
      title: '"a look into feed drops" $i',
      artist: 'Somebody Else\'s Show',
      durationMs: 1800000,
    ),
];

/// [repo] with [count] episodes at the head of the listing that this
/// caller's content settings refuse.
FakeRepository _behindForeignEpisodes(FakeRepository repo, int count) {
  final episodes = _foreignEpisodes(count);
  repo.libraryItems.insertAll(0, episodes);
  repo.hiddenFromListings.addAll(episodes.map((e) => e.pid));
  return repo;
}

/// The library-wide listing reads home's probe made.
List<ListItemsCall> _probeReads(FakeRepository repo) =>
    repo.listItemsCalls.where((call) => call.mediaType == null).toList();

int _browsesOf(FakeRepository repo, DiscoveryList list) =>
    repo.browseCalls.where((call) => call.list == list).length;

/// What [shelf]'s cover play over [pid] is called; null is the card's own
/// "Play {title}".
String? _coverLabel(WidgetTester tester, String shelf, String pid) {
  final row = tester.widget<ShelfRow>(
    find.descendant(
      of: _byId(SemanticsIds.shelf(shelf)),
      matching: find.byType(ShelfRow),
    ),
  );
  return row.playLabelAt?.call(_shelfOrder(tester, shelf).indexOf(pid));
}

/// How far round [shelf]'s card for [pid] draws its ring.
double? _ring(WidgetTester tester, String shelf, String pid) => tester
    .widgetList<MediaCard>(find.byType(MediaCard))
    .firstWhere(
      (card) => card.data.semanticsId == SemanticsIds.shelfCard(shelf, pid),
    )
    .data
    .progress;

/// Mounts home in a window tall enough to build every shelf. [bus] stands
/// in for the user stream, fed by hand.
///
/// The scaffold's scroll view is lazy, which is the whole point of it:
/// off-screen slivers are not built, so a default 800x600 test window
/// draws the first two shelves and nothing else. A test about which
/// shelves exist has to be able to see them all.
Future<void> _pumpHome(
  WidgetTester tester,
  FakeRepository repo, {
  ServerEventBus? bus,
}) async {
  tester.view.physicalSize = const Size(1200, 4000);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await pumpApp(
    tester,
    const HomeScreen(),
    container: appContainer(
      repo: repo,
      extra: [if (bus != null) serverEventBusProvider.overrideWithValue(bus)],
    ),
  );
}

/// [_pumpHome] over a container the test holds, for what a press starts.
Future<ProviderContainer> _pumpPlaying(
  WidgetTester tester,
  FakeRepository repo,
) async {
  tester.view.physicalSize = const Size(1200, 4000);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return pumpApp(
    tester,
    const HomeScreen(),
    container: playbackContainer(repo: repo, engine: FakeEngine()),
  );
}

void main() {
  testWidgets('every shelf that has something draws it', (tester) async {
    final repo = _repo();
    await _pumpHome(tester, repo);

    for (final shelf in <String>[
      'continue',
      'recent',
      'sealed',
      'rediscover',
      'most-played',
    ]) {
      expect(
        _byId(SemanticsIds.shelf(shelf)),
        findsOneWidget,
        reason: 'the $shelf shelf has rows and is not drawn',
      );
    }
    // Every card is addressed by its shelf, because the shelves overlap:
    // this track is on Recently added and on Never played at once.
    expect(_byId(SemanticsIds.shelfCard('recent', _sealed)), findsOneWidget);
    expect(_byId(SemanticsIds.shelfCard('sealed', _sealed)), findsOneWidget);
  });

  testWidgets('a shelf card names its album and offers the item menu', (
    tester,
  ) async {
    final repo = _repo();
    repo.browseLists[DiscoveryList.recentlyAdded] = <ItemSummary>[
      const ItemSummary(
        pid: 'tr-01JZX5N8QW3F4V9T2B7KDMENU1',
        mediaType: MediaType.music,
        title: 'Wide Angle',
        artist: 'Field Notes',
        album: 'Long Exposure',
        artistPid: 'ar-01JZX5N8QW3F4V9T2B7KDFIELD',
        albumPid: 'al-01JZX5N8QW3F4V9T2B7KDEXPO1',
        durationMs: 245000,
      ),
    ];
    await _pumpHome(tester, repo);

    // The caption line carries the release beside the artist.
    expect(find.text('Field Notes · Long Exposure'), findsOneWidget);

    // The card's overflow gesture (a long press; the hover chip and a
    // right click with a pointer) opens the item menu with the row's
    // handles - and, home being where the pinned shelf lives, the pin
    // rows.
    await tester.longPress(
      _byId(SemanticsIds.shelfCard('recent', 'tr-01JZX5N8QW3F4V9T2B7KDMENU1')),
    );
    await tester.pumpAndSettle();
    expect(find.text('Go to album'), findsOneWidget);
    expect(find.text('Go to artist'), findsOneWidget);
    expect(find.text('Pin album to Home'), findsOneWidget);
    expect(find.text('Pin artist to Home'), findsOneWidget);
  });

  testWidgets('an episode on a generic shelf says its show once and '
      'shares itself', (tester) async {
    // The server names an episode's artist and album both after the
    // show, so an undeduplicated caption read "The Show · The Show".
    // Its handles are all itself: no entity navigation into the Music
    // hub, and the share is the episode's own.
    final repo = _repo();
    repo.browseLists[DiscoveryList.recentlyAdded] = <ItemSummary>[
      const ItemSummary(
        pid: 'tr-01JZX5N8QW3F4V9T2B7KDEPMENU',
        mediaType: MediaType.podcast,
        title: 'Pipeweed Economics',
        artist: 'The Prancing Pony Hour',
        album: 'The Prancing Pony Hour',
        durationMs: 1800000,
      ),
    ];
    await _pumpHome(tester, repo);

    expect(find.text('The Prancing Pony Hour'), findsOneWidget);
    expect(
      find.text('The Prancing Pony Hour · The Prancing Pony Hour'),
      findsNothing,
    );

    await tester.longPress(
      _byId(SemanticsIds.shelfCard('recent', 'tr-01JZX5N8QW3F4V9T2B7KDEPMENU')),
    );
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.itemMenuShareItem), findsOneWidget);
    expect(find.text('Go to artist'), findsNothing);
    expect(_byId(SemanticsIds.itemMenuMix), findsNothing);
  });

  testWidgets('a new-episode card opens the episode; its menu plays and '
      'informs', (tester) async {
    const showPid = 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01';
    const episodePid = 'tr-01JZX5N8QW3F4V9T2B7KDEP0001';
    final repo = _repo()
      ..addSubscription(testShow(showPid))
      ..episodesByShow[showPid] = <EpisodeSummary>[testEpisode(episodePid)];
    await _pumpHome(tester, repo);

    // The card's menu names the episode's verbs.
    await tester.longPress(
      _byId(SemanticsIds.shelfCard('episodes', episodePid)),
    );
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.homeEpisodePlay), findsOneWidget);
    expect(_byId(SemanticsIds.homeEpisodeInfo), findsOneWidget);
    Navigator.of(tester.element(_byId(SemanticsIds.homeEpisodeInfo))).pop();
    await tester.pumpAndSettle();

    // A tap opens the episode's own screen, like every other shelf,
    // rather than starting playback.
    await tester.tap(_byId(SemanticsIds.shelfCard('episodes', episodePid)));
    await tester.pumpAndSettle();
    expect(find.byType(EpisodeScreen), findsOneWidget);
  });

  testWidgets('a finished item is not offered as something to continue', (
    tester,
  ) async {
    final repo = _repo();
    await _pumpHome(tester, repo);

    expect(
      _byId(SemanticsIds.shelfCard('continue', _halfHeard)),
      findsOneWidget,
    );
    expect(
      _byId(SemanticsIds.shelfCard('continue', _favourite)),
      findsNothing,
      reason: 'a finished item is an offer to hear it again, not to carry on',
    );
  });

  testWidgets('continue listening holds spoken word part way through, '
      'counted or not, and a track once a play of it has counted', (
    tester,
  ) async {
    // The checkpoints a player writes count no play below the medium's
    // bar, so a book or an episode left part way through has a position
    // and no play: a list of counted plays never offered it back.
    const skipped = 'tr-01JZX5N8QW3F4V9T2B7KDSKIP01';
    const episode = 'tr-01JZX5N8QW3F4V9T2B7KDEPISOD';
    final repo = _repo()
      ..libraryItems.addAll(<ItemSummary>[
        _track(skipped, 'Skipped Through'),
        const ItemSummary(
          pid: episode,
          mediaType: MediaType.podcast,
          title: 'Second Breakfast',
          artist: 'The Prancing Pony Hour',
          durationMs: 1800000,
        ),
      ])
      ..playPositions[_book] = 1800000
      ..playStateUpdatedAt[_book] = DateTime.utc(2026, 10, 3)
      ..playPositions[episode] = 600000
      ..playStateUpdatedAt[episode] = DateTime.utc(2026, 10, 2)
      // A track left a few seconds in: a position, and nothing counted.
      ..playPositions[skipped] = 5000
      ..playStateUpdatedAt[skipped] = DateTime.utc(2026, 10, 4);
    await _pumpHome(tester, repo);

    expect(_shelfOrder(tester, 'continue'), <String>[
      _book,
      episode,
      _halfHeard,
    ], reason: 'most recently progressed first');
  });

  testWidgets('a report for an item on no shelf rebuilds none of them', (
    tester,
  ) async {
    // The reports map is replaced on every report, for any item, and a
    // shelf that watched all of it re-sorted itself each time.
    await _pumpHome(tester, _repo());
    final shelves = tester.elementList(find.byType(ItemShelf)).toList();
    expect(shelves, isNotEmpty);
    ProviderScope.containerOf(shelves.first)
        .read(streamedPlayStatesProvider.notifier)
        .record(
          PlayState(
            pid: 'tr-01JZX5N8QW3F4V9T2B7KDELSEWH',
            positionMs: 1000,
            played: false,
            finished: false,
            playCount: 0,
            starred: false,
            updatedAt: DateTime.utc(2026, 10, 1),
          ),
        );
    expect(shelves.where((shelf) => shelf.dirty), isEmpty);
  });

  testWidgets('a book on continue listening carries on where it is, '
      'and its menu opens it', (tester) async {
    final repo = _repo()
      ..playPositions[_book] = 1800000
      ..playStateUpdatedAt[_book] = DateTime.utc(2026, 10, 3);
    final container = await _pumpPlaying(tester, repo);

    await tester.tap(_byId(SemanticsIds.shelfCard('continue', _book)));
    await tester.pumpAndSettle();
    final queue = container.read(queueControllerProvider);
    expect(<String>[for (final e in queue.entries) e.pid], <String>[_book]);
    expect(queue.source.kind, QueueSourceKind.book);
    expect(find.byType(BookScreen), findsNothing);

    await tester.longPress(_byId(SemanticsIds.shelfCard('continue', _book)));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.itemMenuPlay), findsOneWidget);
    await tester.tap(_byId(SemanticsIds.itemMenuOpenBook));
    await tester.pumpAndSettle();
    expect(find.byType(BookScreen), findsOneWidget);
  });

  testWidgets('an episode on continue listening carries on too, and its '
      'menu opens it', (tester) async {
    const episode = 'tr-01JZX5N8QW3F4V9T2B7KDEPISOD';
    final repo = _repo()
      ..libraryItems.add(
        const ItemSummary(
          pid: episode,
          mediaType: MediaType.podcast,
          title: 'Second Breakfast',
          artist: 'The Prancing Pony Hour',
          durationMs: 1800000,
        ),
      )
      ..playPositions[episode] = 600000
      ..playStateUpdatedAt[episode] = DateTime.utc(2026, 10, 2);
    final container = await _pumpPlaying(tester, repo);

    await tester.tap(_byId(SemanticsIds.shelfCard('continue', episode)));
    await tester.pumpAndSettle();
    expect(
      <String>[
        for (final e in container.read(queueControllerProvider).entries) e.pid,
      ],
      <String>[episode],
    );
    expect(find.byType(EpisodeScreen), findsNothing);

    await tester.longPress(_byId(SemanticsIds.shelfCard('continue', episode)));
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.itemMenuOpenEpisode));
    await tester.pumpAndSettle();
    expect(find.byType(EpisodeScreen), findsOneWidget);
  });

  testWidgets('an episode part way through on continue says Resume', (
    tester,
  ) async {
    const episode = 'tr-01JZX5N8QW3F4V9T2B7KDEPISOD';
    final repo = _repo()
      ..libraryItems.add(
        const ItemSummary(
          pid: episode,
          mediaType: MediaType.podcast,
          title: 'Second Breakfast',
          artist: 'The Prancing Pony Hour',
          durationMs: 1800000,
        ),
      )
      ..playPositions[episode] = 600000
      ..playStateUpdatedAt[episode] = DateTime.utc(2026, 10, 2);
    await _pumpHome(tester, repo);

    // Its press carries on from the checkpoint, so the word says so; a
    // track part way through starts at its head and keeps Play.
    expect(_coverLabel(tester, 'continue', episode), 'Resume Second Breakfast');
    expect(_coverLabel(tester, 'continue', _halfHeard), isNull);
  });

  testWidgets('a half-read book on a shelf without rings still says Resume', (
    tester,
  ) async {
    final repo = _repo()..playPositions[_book] = 1800000;
    repo.browseLists[DiscoveryList.recentlyAdded] = <ItemSummary>[
      repo.libraryItems.firstWhere((item) => item.pid == _book),
      _track(_sealed, 'Still Sealed'),
    ];
    await _pumpHome(tester, repo);

    expect(_coverLabel(tester, 'recent', _book), 'Resume There And Back Again');
    await tester.longPress(_byId(SemanticsIds.shelfCard('recent', _book)));
    await tester.pumpAndSettle();
    expect(
      find.descendant(
        of: _byId(SemanticsIds.itemMenuPlay),
        matching: find.text('Resume'),
      ),
      findsOneWidget,
    );
    // The shelf asks for its spoken word's positions alone, and a page of
    // music asks for none.
    expect(repo.playStateBatches, anyElement(equals(<String>[_book])));
    for (final batch in repo.playStateBatches) {
      expect(batch, isNot(contains(_sealed)), reason: '$batch');
      expect(batch, isNot(contains(_favourite)), reason: '$batch');
    }
  });

  testWidgets('a book elsewhere on home still opens on its tap', (
    tester,
  ) async {
    final repo = _repo();
    repo.browseLists[DiscoveryList.recentlyAdded] = <ItemSummary>[
      repo.libraryItems.firstWhere((item) => item.pid == _book),
    ];
    await _pumpHome(tester, repo);

    // The tap is the door, so the menu draws none.
    await tester.longPress(_byId(SemanticsIds.shelfCard('recent', _book)));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.itemMenuSheet(_book)), findsOneWidget);
    expect(_byId(SemanticsIds.itemMenuOpenBook), findsNothing);
    await tester.tapAt(Offset.zero);
    await tester.pumpAndSettle();

    await tester.tap(_byId(SemanticsIds.shelfCard('recent', _book)));
    await tester.pumpAndSettle();
    expect(find.byType(BookScreen), findsOneWidget);
  });

  testWidgets('an episode elsewhere on home opens on its tap, not its menu', (
    tester,
  ) async {
    const episode = ItemSummary(
      pid: 'tr-01JZX5N8QW3F4V9T2B7KDEPISOD',
      mediaType: MediaType.podcast,
      title: 'Second Breakfast',
      artist: 'The Prancing Pony Hour',
      durationMs: 1800000,
    );
    final repo = _repo()..libraryItems.add(episode);
    repo.browseLists[DiscoveryList.recentlyAdded] = <ItemSummary>[episode];
    await _pumpHome(tester, repo);

    await tester.longPress(
      _byId(SemanticsIds.shelfCard('recent', episode.pid)),
    );
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.itemMenuSheet(episode.pid)), findsOneWidget);
    expect(_byId(SemanticsIds.itemMenuOpenEpisode), findsNothing);
  });

  testWidgets('a position the stream reports moves the resume ring without '
      'a refetch', (tester) async {
    // A player checkpoints every few seconds; each report used to refetch
    // every shelf, which was also the only thing that moved the ring.
    final bus = ServerEventBus();
    addTearDown(bus.dispose);
    final repo = _repo()
      ..sessionState = const SessionState(
        authenticated: true,
        user: WaxDeckUser(id: 'us-1', username: 'listener'),
      );
    await _pumpHome(tester, repo, bus: bus);
    final binder = ProviderScope.containerOf(
      tester.element(find.byType(HomeScreen)),
    ).listen(syncBinderProvider, (_, _) {});
    addTearDown(binder.close);
    ServerSyncEvent report(int positionMs, int minute) => ServerSyncEvent(
      kind: 'play-state',
      pid: _halfHeard,
      playState: PlayState(
        pid: _halfHeard,
        positionMs: positionMs,
        played: false,
        finished: false,
        playCount: 0,
        starred: false,
        updatedAt: DateTime.utc(2026, 10, 1, 12, minute),
      ),
    );
    // The first report of an item can change what a shelf holds, so it
    // is let through; the window it opens is waited out.
    bus.add(report(60000, 1));
    await tester.pump(const Duration(seconds: 6));
    await tester.pumpAndSettle();
    final browses = repo.browseCalls.length;

    bus.add(report(107000, 2));
    await tester.pump();
    await tester.pump(const Duration(seconds: 6));

    expect(_ring(tester, 'continue', _halfHeard), closeTo(0.5, 0.001));
    expect(repo.browseCalls.length, browses);
  });

  testWidgets('a position the stream reports brings its card to the front '
      'of the resume shelf without a refetch', (tester) async {
    // The shelf is ordered by progress, and a report newer than the read
    // is progress made since it: newer than anything the read ordered.
    final bus = ServerEventBus();
    addTearDown(bus.dispose);
    final repo = _repo()
      ..sessionState = const SessionState(
        authenticated: true,
        user: WaxDeckUser(id: 'us-1', username: 'listener'),
      )
      ..playPositions[_book] = 1800000
      ..playStateUpdatedAt[_book] = DateTime.utc(2026, 10, 3);
    await _pumpHome(tester, repo, bus: bus);
    final binder = ProviderScope.containerOf(
      tester.element(find.byType(HomeScreen)),
    ).listen(syncBinderProvider, (_, _) {});
    addTearDown(binder.close);
    expect(_shelfOrder(tester, 'continue'), <String>[_book, _halfHeard]);
    ServerSyncEvent report(int positionMs, int minute) => ServerSyncEvent(
      kind: 'play-state',
      pid: _halfHeard,
      playState: PlayState(
        pid: _halfHeard,
        positionMs: positionMs,
        played: true,
        finished: false,
        playCount: 1,
        lastPlayedAt: DateTime.utc(2026, 9, 30),
        starred: false,
        updatedAt: DateTime.utc(2026, 10, 5, 12, minute),
      ),
    );
    // The first report of an item can change what a shelf holds, so it
    // is let through; the window it opens is waited out.
    bus.add(report(60000, 1));
    await tester.pump(const Duration(seconds: 6));
    await tester.pumpAndSettle();
    final browses = repo.browseCalls.length;

    bus.add(report(107000, 2));
    await tester.pump();
    await tester.pump(const Duration(seconds: 6));

    expect(_shelfOrder(tester, 'continue'), <String>[_halfHeard, _book]);
    expect(repo.browseCalls.length, browses);
  });

  testWidgets('a loading shelf ghosts instead of vanishing', (tester) async {
    final repo = _repo()..browseGate = Completer<void>();
    await _pumpHome(tester, repo);

    // Before the delay: nothing, the same as a warm cache.
    expect(find.text('Continue listening'), findsNothing);

    // Past it, the shelf's name and ghost cards hold the room.
    await tester.pump(const Duration(milliseconds: 250));
    expect(find.text('Continue listening'), findsOneWidget);
    expect(find.byType(SkeletonShapes), findsWidgets);

    repo.browseGate!.complete();
    repo.browseGate = null;
    await tester.pumpAndSettle();
    expect(find.byType(SkeletonShapes), findsNothing);
    expect(find.text('Half Heard'), findsWidgets);
  });

  testWidgets('a shelf with nothing on it is not drawn', (tester) async {
    final repo = _repo();
    repo.browseLists[DiscoveryList.rediscover] = const <ItemSummary>[];
    await _pumpHome(tester, repo);

    expect(_byId(SemanticsIds.shelf('rediscover')), findsNothing);
    expect(_byId(SemanticsIds.shelf('sealed')), findsOneWidget);
  });

  testWidgets('an empty library gets the first-run state, not empty shelves', (
    tester,
  ) async {
    final repo = FakeRepository();
    await _pumpHome(tester, repo);

    expect(find.text('Nothing here yet'), findsOneWidget);
    expect(_byId(SemanticsIds.shelf('recent')), findsNothing);
  });

  group('whether the library holds anything', () {
    testWidgets('a first page that is empty but continues is not first-run', (
      tester,
    ) async {
      // A show whose episodes sort first is one this caller's content
      // settings refuse, so the head of the listing is rows it may not
      // see.
      final repo = _behindForeignEpisodes(_repo(), 60);
      await _pumpHome(tester, repo);

      expect(find.text('Nothing here yet'), findsNothing);
      expect(_byId(SemanticsIds.shelf('recent')), findsOneWidget);
    });

    testWidgets('a listing read to its end with nothing in it is first-run', (
      tester,
    ) async {
      final repo = _behindForeignEpisodes(FakeRepository(), 120);
      await _pumpHome(tester, repo);

      expect(find.text('Nothing here yet'), findsOneWidget);
      expect(
        _probeReads(repo).last.cursor,
        isNotNull,
        reason: 'only the page without a cursor proves the library empty',
      );
    });

    testWidgets('the probe asks for one row, and reads wide only past a '
        'page that showed nothing', (tester) async {
      // A row answers the question whenever the listing shows it. Only a
      // hidden one leaves the page saying nothing, and then a wide page
      // is worth reading rather than a row at a time.
      final repo = _behindForeignEpisodes(_repo(), 60);
      await _pumpHome(tester, repo);

      final limits = <int?>[for (final read in _probeReads(repo)) read.limit];
      expect(limits.first, 1);
      expect(limits.skip(1), isNotEmpty);
      expect(limits.skip(1), everyElement(kProbePageSize));
    });

    testWidgets('a probe that cannot prove emptiness shows the shelves', (
      tester,
    ) async {
      // Past what the probe reads, it cannot say the library is empty,
      // and a first-run invitation over a full library is the worse
      // mistake: each shelf hides itself when it has nothing.
      final repo = _behindForeignEpisodes(_repo(), 400);
      await _pumpHome(tester, repo);

      expect(find.text('Nothing here yet'), findsNothing);
      expect(_byId(SemanticsIds.shelf('recent')), findsOneWidget);
      expect(
        _probeReads(repo),
        hasLength(kProbePageBudget),
        reason: 'the budget, no more',
      );
    });
  });

  group('a shelf over a filtered list', () {
    testWidgets('reads past an empty page that carries a cursor', (
      tester,
    ) async {
      final repo = _repo()
        ..browsePages[DiscoveryList.recentlyAdded] = <ItemPage>[
          const ItemPage(items: <ItemSummary>[], nextCursor: '1'),
          const ItemPage(items: <ItemSummary>[], nextCursor: '2'),
          ItemPage(items: <ItemSummary>[_track(_sealed, 'Still Sealed')]),
        ];
      await _pumpHome(tester, repo);

      expect(_byId(SemanticsIds.shelfCard('recent', _sealed)), findsOneWidget);
    });

    testWidgets('stops after its page budget', (tester) async {
      final repo = _repo()
        ..browsePages[DiscoveryList.recentlyAdded] = <ItemPage>[
          for (var i = 1; i <= 3; i++)
            ItemPage(items: const <ItemSummary>[], nextCursor: '$i'),
          ItemPage(items: <ItemSummary>[_track(_sealed, 'Still Sealed')]),
        ];
      await _pumpHome(tester, repo);

      expect(_byId(SemanticsIds.shelf('recent')), findsNothing);
      expect(_browsesOf(repo, DiscoveryList.recentlyAdded), 3);
    });

    testWidgets('keeps what it read when a later page fails', (tester) async {
      // A short page sends the shelf on to the next; that one failing is
      // no reason to throw away the cards the first already gave.
      final repo = _repo()
        ..browsePages[DiscoveryList.recentlyAdded] = <ItemPage>[
          ItemPage(
            items: <ItemSummary>[_track(_sealed, 'Still Sealed')],
            nextCursor: '1',
          ),
        ]
        ..rejectedCursors.add('1');
      await _pumpHome(tester, repo);

      expect(_byId(SemanticsIds.shelfCard('recent', _sealed)), findsOneWidget);
    });

    testWidgets('reads positions for each page it draws from', (tester) async {
      final repo = _repo()
        ..browsePages[DiscoveryList.inProgress] = <ItemPage>[
          ItemPage(
            items: <ItemSummary>[_track(_favourite, 'Old Favourite')],
            nextCursor: '1',
          ),
          ItemPage(items: <ItemSummary>[_track(_halfHeard, 'Half Heard')]),
        ];
      await _pumpHome(tester, repo);

      expect(
        repo.playStateBatches,
        containsAll(<Object>[
          <String>[_favourite],
          <String>[_halfHeard],
        ]),
      );
    });

    test('a failed position read keeps the shelf, unmarked, where the '
        'positions are only its decoration', () async {
      final repo =
          FakeRepository(
              items: <ItemSummary>[
                ItemSummary(
                  pid: _book,
                  mediaType: MediaType.audiobook,
                  title: 'There And Back Again',
                  durationMs: 3600000,
                ),
              ],
            )
            ..browseLists[DiscoveryList.recentlyAdded] = <ItemSummary>[
              ItemSummary(
                pid: _book,
                mediaType: MediaType.audiobook,
                title: 'There And Back Again',
                durationMs: 3600000,
              ),
            ]
            ..playStatesError = const WaxDeckApiException(
              code: 'transport',
              message: 'dropped',
            );
      final recent = FutureProvider.autoDispose<HomeShelfItems>(
        (ref) => readShelf(ref, DiscoveryList.recentlyAdded),
        retry: (_, _) => null,
      );
      final continuing = FutureProvider.autoDispose<HomeShelfItems>(
        (ref) =>
            readShelf(ref, DiscoveryList.recentlyAdded, withProgress: true),
        retry: (_, _) => null,
      );
      final container = appContainer(repo: repo);
      final held = <ProviderSubscription<Object?>>[
        container.listen(recent, (_, _) {}),
        container.listen(continuing, (_, _) {}),
      ];
      addTearDown(() {
        for (final h in held) {
          h.close();
        }
      });

      final read = await container.read(recent.future);
      expect(read.items.map((i) => i.pid), [_book]);
      expect(read.progress[_book].positionMs, 0);
      // Where positions are the content, a failed read still fails.
      await expectLater(
        container.read(continuing.future),
        throwsA(isA<WaxDeckApiException>()),
      );
    });

    test('a random list carries its seed to the next page', () async {
      // A shuffle read on with a fresh seed is a different shuffle, so
      // the second page would repeat or skip rows of the first.
      final repo =
          FakeRepository(
              items: <ItemSummary>[
                ..._foreignEpisodes(kHomeShelfCards),
                _track(_sealed, 'Still Sealed'),
              ],
            )
            ..hiddenFromListings.addAll(
              _foreignEpisodes(kHomeShelfCards).map((e) => e.pid),
            );
      final shelf = FutureProvider.autoDispose<HomeShelfItems>(
        (ref) => readShelf(ref, DiscoveryList.random),
      );
      final container = appContainer(repo: repo);
      final held = container.listen(shelf, (_, _) {});
      addTearDown(held.close);

      final read = await container.read(shelf.future);

      expect(read.items.map((i) => i.pid), [_sealed]);
      expect(repo.randomBrowses, [
        (seed: null, cursor: null),
        (seed: repo.randomSeed, cursor: '$kHomeShelfCards'),
      ]);
    });
  });

  testWidgets('an uploader gets the add top-right, not a floating one', (
    tester,
  ) async {
    final repo = _repo()
      ..sessionState = const SessionState(authenticated: true, user: _uploader);
    await _pumpHome(tester, repo);

    // The one floating button in the app is gone; the add sits in the
    // bar the way every hub's own add does, under the same gate the
    // FAB had.
    expect(_byId(SemanticsIds.homeAdd), findsOneWidget);
    expect(find.byType(WaxFab), findsNothing);
  });

  testWidgets('a listener without the upload right gets no add', (
    tester,
  ) async {
    final repo = _repo()..sessionState = testListenerSession();
    await _pumpHome(tester, repo);
    expect(_byId(SemanticsIds.homeAdd), findsNothing);
  });

  testWidgets('the first-run state carries the add for an uploader', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..sessionState = const SessionState(authenticated: true, user: _uploader);
    await _pumpHome(tester, repo);

    expect(find.text('Nothing here yet'), findsOneWidget);
    expect(find.text('Add to library'), findsOneWidget);
  });

  testWidgets('the shelves ask for the lists home draws, once each', (
    tester,
  ) async {
    final repo = _repo();
    await _pumpHome(tester, repo);

    final asked = repo.browseCalls.map((call) => call.list).toList();
    expect(asked.toSet(), <DiscoveryList>{
      DiscoveryList.inProgress,
      DiscoveryList.recentlyAdded,
      DiscoveryList.neverPlayed,
      DiscoveryList.rediscover,
      DiscoveryList.mostPlayed,
    }, reason: 'home draws the five item shelves over these five lists');
    // Home is cross-domain: none of its shelves is scoped to a medium.
    expect(repo.browseCalls.every((call) => call.mediaType == null), isTrue);
  });

  testWidgets('the mix shelf carries seeds and mints one on the tap', (
    tester,
  ) async {
    final repo = _repo();
    repo.topLists['genres'] = const TopList(
      kind: 'genres',
      range: '30d',
      entries: <TopEntry>[TopEntry(name: 'Shoegaze', plays: 12, ms: 600000)],
    );
    repo.topLists['artists'] = const TopList(
      kind: 'artists',
      range: '30d',
      entries: <TopEntry>[
        TopEntry(name: 'The Bree Trio', pid: 'ar-1', plays: 9, ms: 500000),
        // No pid: a name that no longer resolves is no seed at all.
        TopEntry(name: 'Gone Band', plays: 3, ms: 100000),
      ],
    );
    repo.instantMixResult = InstantMix(
      basis: MixBasis.metadata,
      items: <ItemSummary>[_track(_sealed, 'Still Sealed')],
    );
    await _pumpHome(tester, repo);

    expect(_byId(SemanticsIds.shelf('mixes')), findsOneWidget);
    // One genre card and one artist card; the artist with no pid is not
    // offered, because there would be nothing to mix from.
    expect(_byId(SemanticsIds.homeMix(0)), findsOneWidget);
    expect(_byId(SemanticsIds.homeMix(1)), findsOneWidget);
    expect(_byId(SemanticsIds.homeMix(2)), findsNothing);

    // Nothing is mixed until something is tapped: a shelf of eight cards
    // would otherwise be eight neighbour-graph walks per visit.
    expect(repo.instantMixCalls, isEmpty);
    await tester.tap(_byId(SemanticsIds.homeMix(0)).first);
    await tester.pumpAndSettle();
    expect(repo.instantMixCalls.single.genre, 'Shoegaze');
    expect(repo.instantMixCalls.single.seedPid, isNull);
  });

  group('a mix card\'s menu', () {
    FakeRepository mixRepo() {
      final repo = _repo();
      repo.topLists['genres'] = const TopList(
        kind: 'genres',
        range: '30d',
        entries: <TopEntry>[TopEntry(name: 'Shoegaze', plays: 12, ms: 600000)],
      );
      repo.topLists['artists'] = const TopList(
        kind: 'artists',
        range: '30d',
        entries: <TopEntry>[
          TopEntry(name: 'The Bree Trio', pid: 'ar-1', plays: 9, ms: 500000),
        ],
      );
      repo.instantMixResult = InstantMix(
        basis: MixBasis.metadata,
        items: <ItemSummary>[_track(_sealed, 'Still Sealed')],
      );
      return repo;
    }

    testWidgets('a mix that lands once Home was left for Music badges the '
        'bell, and its row opens the list', (tester) async {
      final gate = Completer<void>();
      final repo = mixRepo()
        ..instantMixGate = gate
        ..sessionState = const SessionState(
          authenticated: true,
          user: WaxDeckUser(id: 'us-1', username: 'sam', roles: <String>[]),
        );
      tester.view.physicalSize = const Size(1200, 4000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final container = await pumpWholeApp(
        tester,
        container: appContainer(repo: repo, engine: FakeEngine()),
      );
      final router = container.read(routerProvider);
      await tester.tap(_byId(SemanticsIds.homeMix(0)).first);
      await tester.pump();
      // Where a row about the library leads when it holds nothing.
      router.go(WaxRoute.music);
      await tester.pumpAndSettle();
      gate.complete();
      await tester.pumpAndSettle();

      expect(find.byType(TrackListScreen), findsNothing);
      expect(container.read(unseenNotificationsProvider), 1);
      router.go(WaxRoute.notifications);
      await tester.pumpAndSettle();
      final row = container.read(notificationsViewProvider).rows.single;
      await tester.tap(_byId(row.semanticsId));
      await tester.pumpAndSettle();
      expect(find.byType(TrackListScreen), findsOneWidget);
      container.read(queueControllerProvider.notifier).clear();
      await tester.pump(const Duration(seconds: 5));
    });

    testWidgets('shuffles the mix it mints', (tester) async {
      final repo = mixRepo();
      await _pumpHome(tester, repo);
      final container = ProviderScope.containerOf(
        tester.element(find.byType(HomeScreen)),
      );

      await rightClick(tester, _byId(SemanticsIds.homeMix(0)).first);
      expect(find.text('Play mix'), findsOneWidget);
      await tester.tap(find.text('Shuffle mix'));
      await tester.pumpAndSettle();

      expect(repo.instantMixCalls.single.genre, 'Shoegaze');
      expect(container.read(queueControllerProvider).shuffled, isTrue);
      container.read(queueControllerProvider.notifier).clear();
      await tester.pumpAndSettle();
    });

    testWidgets('opens the genre a genre card is drawn from', (tester) async {
      final repo = mixRepo()
        ..facets['genre'] = const <FacetBucket>[
          FacetBucket(key: 'gn-ambient', label: 'Ambient', count: 4),
          FacetBucket(key: 'gn-shoegaze', label: 'Shoegaze', count: 3),
        ];
      await _pumpHome(tester, repo);

      await rightClick(tester, _byId(SemanticsIds.homeMix(0)).first);
      await tester.tap(find.text('Go to genre'));
      await tester.pumpAndSettle();

      expect(repo.facetStartsAt.last, 'Shoegaze');
      expect(find.byType(MusicListingScreen), findsOneWidget);
      expect(repo.facetDrills.last, ('genre', 'gn-shoegaze'));
      expect(pushesOn(routerOf(tester)), 1, reason: 'a bucket is a drill-in');
    });

    testWidgets('goes to the genres index when no bucket carries the genre', (
      tester,
    ) async {
      final repo = mixRepo()
        ..facets['genre'] = const <FacetBucket>[
          FacetBucket(key: 'gn-ambient', label: 'Ambient', count: 4),
        ];
      await _pumpHome(tester, repo);

      await rightClick(tester, _byId(SemanticsIds.homeMix(0)).first);
      await tester.tap(find.text('Go to genre'));
      await tester.pumpAndSettle();

      final router = routerOf(tester);
      expect(repo.facetStartsAt, contains('Shoegaze'));
      expect(find.byType(MusicIndexScreen), findsOneWidget);
      expect(
        router.routerDelegate.currentConfiguration.uri.toString(),
        WaxRoute.musicIndex(MusicDimension.genres),
      );
      expect(pushesOn(router), 0, reason: 'the index is gone to, not pushed');
    });

    testWidgets('opens nothing once home is left while it looks', (
      tester,
    ) async {
      final gate = Completer<void>();
      final repo = mixRepo()
        ..facets['genre'] = const <FacetBucket>[
          FacetBucket(key: 'gn-shoegaze', label: 'Shoegaze', count: 3),
        ]
        ..facetGate = gate;
      await _pumpHome(tester, repo);
      final router = GoRouter.of(tester.element(find.byType(HomeScreen)));

      await rightClick(tester, _byId(SemanticsIds.homeMix(0)).first);
      await tester.tap(find.text('Go to genre'));
      await tester.pump();
      router.go(WaxRoute.playlists);
      await tester.pumpAndSettle();

      gate.complete();
      await tester.pumpAndSettle();
      expect(find.byType(MusicListingScreen), findsNothing);
    });

    // Found once home was left, the genre is offered where the visitor
    // went, and the offer opens what a press on home would have.
    testWidgets('offers the genre once home is left while it looks, and '
        'opens its bucket from where the visitor went', (tester) async {
      final gate = Completer<void>();
      final repo = mixRepo()
        ..facets['genre'] = const <FacetBucket>[
          FacetBucket(key: 'gn-shoegaze', label: 'Shoegaze', count: 3),
        ]
        ..facetGate = gate;
      await _pumpHome(tester, repo);
      final router = GoRouter.of(tester.element(find.byType(HomeScreen)));

      await rightClick(tester, _byId(SemanticsIds.homeMix(0)).first);
      await tester.tap(find.text('Go to genre'));
      await tester.pump();
      router.go(WaxRoute.playlists);
      await tester.pumpAndSettle();
      gate.complete();
      await tester.pumpAndSettle();

      expect(find.byType(MusicListingScreen), findsNothing);
      final offer = raisedMessage(tester);
      expect(shellMessageText(offer), 'Ready to open: Shoegaze');
      expect(offer?.actionLabelIn(AppLocalizationsEn()), 'Open');
      await pressRaisedAction(tester);

      expect(find.byType(MusicListingScreen), findsOneWidget);
      expect(repo.facetDrills.last, ('genre', 'gn-shoegaze'));
      expect(pushesOn(router), 1, reason: 'a drill-in, over where they went');
      expect(
        router.routerDelegate.currentConfiguration.uri.toString(),
        WaxRoute.playlists,
      );
    });

    testWidgets('offers the genres index once home is left where no bucket '
        'carries the genre, and goes to it', (tester) async {
      final gate = Completer<void>();
      final repo = mixRepo()
        ..facets['genre'] = const <FacetBucket>[
          FacetBucket(key: 'gn-ambient', label: 'Ambient', count: 4),
        ]
        ..facetGate = gate;
      await _pumpHome(tester, repo);
      final router = GoRouter.of(tester.element(find.byType(HomeScreen)));

      await rightClick(tester, _byId(SemanticsIds.homeMix(0)).first);
      await tester.tap(find.text('Go to genre'));
      await tester.pump();
      router.go(WaxRoute.playlists);
      await tester.pumpAndSettle();
      gate.complete();
      await tester.pumpAndSettle();

      expect(find.byType(MusicIndexScreen), findsNothing);
      expect(
        shellMessageText(raisedMessage(tester)),
        'Ready to open: Shoegaze',
      );
      await pressRaisedAction(tester);

      expect(find.byType(MusicIndexScreen), findsOneWidget);
      expect(
        router.routerDelegate.currentConfiguration.uri.toString(),
        WaxRoute.musicIndex(MusicDimension.genres),
      );
      expect(pushesOn(router), 0, reason: 'the index is gone to, not pushed');
    });

    testWidgets('opens the artist an artist card is drawn from', (
      tester,
    ) async {
      await _pumpHome(tester, mixRepo());

      await rightClick(tester, _byId(SemanticsIds.homeMix(1)).first);
      await tester.tap(find.text('Go to artist'));
      await tester.pumpAndSettle();

      expect(find.byType(ArtistScreen), findsOneWidget);
    });
  });

  testWidgets('a listener with no history is offered no mixes', (tester) async {
    final repo = _repo();
    await _pumpHome(tester, repo);

    expect(_byId(SemanticsIds.shelf('mixes')), findsNothing);
  });

  testWidgets('a shelf is a region, and its Show all is its own control', (
    tester,
  ) async {
    // A plain `Semantics` merges with everything under it, which turned
    // a shelf into one node announcing itself as a button - header,
    // action, and every card in one label, and nothing addressable
    // inside it.
    final semantics = tester.ensureSemantics();
    final repo = _repo();
    await _pumpHome(tester, repo);

    expect(_byId(SemanticsIds.shelfAll('recent')), findsOneWidget);
    expect(
      tester.getSemantics(_byId(SemanticsIds.shelfAll('recent'))).label,
      'Show all',
      reason: 'the action carries its own name, not the whole shelf\'s',
    );
    // And the cards under it stayed addressable rather than merging into
    // the region above them.
    expect(_byId(SemanticsIds.shelfCard('recent', _sealed)), findsOneWidget);
    // Disposed here rather than in a teardown: the framework verifies
    // handles before teardowns run.
    semantics.dispose();
  });

  testWidgets('Show all lists what the shelf holds, an audiobook too', (
    tester,
  ) async {
    final repo = _repo()
      ..browseLists[DiscoveryList.recentlyAdded] = <ItemSummary>[
        const ItemSummary(
          pid: 'bk-1',
          mediaType: MediaType.audiobook,
          title: 'The New Book',
          durationMs: 1000,
        ),
        _track('tr-01JZX5N8QW3F4V9T2B7KDROW001', 'New Song'),
      ];
    await _pumpHome(tester, repo);

    await tester.tap(_byId(SemanticsIds.shelfAll('recent')));
    await tester.pumpAndSettle();

    expect(find.byType(MusicListingScreen), findsOneWidget);
    expect(
      routerOf(tester).routerDelegate.currentConfiguration.uri.toString(),
      WaxRoute.recentlyAdded,
    );
    expect(pushesOn(routerOf(tester)), 0, reason: 'a place of its own');
    final page = find.byType(MusicListingScreen);
    for (final said in <String>['Recently added', 'The New Book', 'New Song']) {
      expect(find.descendant(of: page, matching: find.text(said)), findsOne);
    }
    // One order, so nothing to choose, and no count that calls a book a track.
    expect(find.byType(ListOrderChoice), findsNothing);
    expect(repo.browseCalls.last, (
      list: DiscoveryList.recentlyAdded,
      mediaType: null,
    ));
  });

  testWidgets('a shelf draws a card row, however long its list', (
    tester,
  ) async {
    final repo = _repo()
      ..browseLists[DiscoveryList.recentlyAdded] = <ItemSummary>[
        for (var i = 0; i < 2 * kHomeShelfCards; i++)
          _track(
            'tr-01JZX5N8QW3F4V9T2B7KDROW${'$i'.padLeft(3, '0')}',
            'Row $i',
          ),
      ];
    await _pumpHome(tester, repo);
    final container = ProviderScope.containerOf(
      tester.element(find.byType(HomeScreen)),
    );

    expect(
      container.read(recentlyAddedShelfProvider).value?.items,
      hasLength(kHomeShelfCards),
    );
  });

  testWidgets('additions waiting in review get a door on home', (tester) async {
    final repo = _repo()
      ..sessionState = const SessionState(authenticated: true, user: _uploader)
      ..reviewEntries = <ReviewEntry>[
        _pendingEntry('rv-1'),
        _pendingEntry('rv-2'),
      ];
    await _pumpHome(tester, repo);

    expect(_byId(SemanticsIds.homeReviewPending), findsOneWidget);
    expect(find.text('2 items are waiting in review'), findsOneWidget);
    expect(_byId(SemanticsIds.homeReviewPendingOpen), findsOneWidget);
  });

  testWidgets('the review notice reads the pending count from the stats', (
    tester,
  ) async {
    // More than one queue page: a count taken from the listing would stop
    // at its length.
    final repo = _repo()
      ..sessionState = const SessionState(authenticated: true, user: _uploader)
      ..reviewEntries = <ReviewEntry>[
        for (var i = 0; i < 60; i++) _pendingEntry('rv-$i'),
      ];
    await _pumpHome(tester, repo);

    expect(find.text('60 items are waiting in review'), findsOneWidget);
  });

  test('the review count is read again for the next account', () async {
    final repo = _repo()
      ..sessionState = const SessionState(authenticated: true, user: _uploader)
      ..reviewEntries = <ReviewEntry>[
        for (var i = 0; i < 5; i++) _pendingEntry('rv-$i'),
      ];
    final container = appContainer(repo: repo);
    final held = container.listen(pendingReviewCountProvider, (_, _) {});
    addTearDown(held.close);
    await container.read(authControllerProvider.future);
    expect(await container.read(pendingReviewCountProvider.future), 5);

    // Somebody else signs in on the same server, where nothing of theirs
    // waits.
    repo
      ..reviewEntries = <ReviewEntry>[]
      ..sessionState = const SessionState(
        authenticated: true,
        user: WaxDeckUser(
          id: 'us-01JZX5N8QW3F4V9T2B7KDOTHER1',
          username: 'other',
          roles: ['member'],
          uploadEnabled: true,
        ),
      );
    await container.read(authControllerProvider.notifier).refreshSession();

    expect(await container.read(pendingReviewCountProvider.future), 0);
  });

  testWidgets('the review door stands over the first-run state too', (
    tester,
  ) async {
    // The person the notice matters most to has just uploaded into an
    // empty library, whose home is the invitation that otherwise says
    // their music does not exist.
    final repo = FakeRepository()
      ..sessionState = const SessionState(authenticated: true, user: _uploader)
      ..reviewEntries = <ReviewEntry>[_pendingEntry('rv-1')];
    await _pumpHome(tester, repo);

    expect(find.text('Nothing here yet'), findsOneWidget);
    expect(find.text('1 item is waiting in review'), findsOneWidget);
  });

  testWidgets('nothing pending, no review banner', (tester) async {
    final repo = _repo()
      ..sessionState = const SessionState(authenticated: true, user: _uploader);
    await _pumpHome(tester, repo);
    expect(_byId(SemanticsIds.homeReviewPending), findsNothing);
  });

  testWidgets('a listener without the upload right sees no review door', (
    tester,
  ) async {
    // The fake counts the entry whoever asks, so only the upload gate
    // keeps the door off home.
    final repo = _repo()
      ..sessionState = testListenerSession()
      ..reviewEntries = <ReviewEntry>[_pendingEntry('rv-1')];
    await _pumpHome(tester, repo);
    expect(_byId(SemanticsIds.homeReviewPending), findsNothing);
  });
}

ReviewEntry _pendingEntry(String id) => ReviewEntry(
  id: id,
  kind: 'import',
  status: 'pending',
  mediaType: MediaType.music,
  origin: 'upload',
  trackCount: 1,
  createdAt: DateTime.utc(2026, 8, 20),
);
