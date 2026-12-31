import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/library/list_order.dart';
import 'package:waxdeck/src/music/listing_screen.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';

const _user = WaxDeckUser(id: 'us-1', username: 'alice', roles: <String>[]);

const _page = MusicItemsController.pageSize;

/// Alpha to Charlie by name, and newest first the other way round.
FakeRepository _repo({Map<String, String>? listOrders}) {
  final tracks = <ItemSummary>[
    for (final title in <String>['Alpha', 'Bravo', 'Charlie'])
      testItem('tr-$title', title: title),
  ];
  return FakeRepository(
      items: tracks,
      sessionState: const SessionState(authenticated: true, user: _user),
    )
    ..prefs = Prefs(listOrders: listOrders)
    ..browseLists[DiscoveryList.recentlyAdded] = tracks.reversed.toList();
}

Future<ProviderContainer> _pumpAt(
  WidgetTester tester,
  FakeRepository repo,
  String location,
) async {
  final container = appContainer(repo: repo);
  await pumpWholeApp(tester, container: container);
  container.read(routerProvider).go(location);
  await tester.pumpAndSettle();
  return container;
}

String _locationOf(ProviderContainer container) => container
    .read(routerProvider)
    .routerDelegate
    .currentConfiguration
    .uri
    .toString();

/// The titles on screen, top to bottom.
List<String> _titles(WidgetTester tester) => <String>[
  for (final row in tester.widgetList<MediaListRow>(find.byType(MediaListRow)))
    row.data.title,
];

String _shown(WidgetTester tester) => tester
    .widget<WaxChoice<ListOrder>>(find.byType(WaxChoice<ListOrder>))
    .value
    .name;

Future<void> _choose(WidgetTester tester, ListOrder order) async {
  await tester.tap(find.byType(WaxChoice<ListOrder>));
  await tester.pumpAndSettle();
  await tester.tap(
    find.bySemanticsIdentifier(SemanticsIds.listSortOption(order.name)),
  );
  await tester.pumpAndSettle();
}

void main() {
  test('Recently added pages the browse list', () async {
    const newest = (
      dimension: null,
      segment: '',
      domain: BrowseDomain.music,
      order: ListOrder.added,
    );
    final tracks = <ItemSummary>[
      for (var i = 0; i <= _page; i++) testItem('tr-$i'),
    ];
    final repo = FakeRepository(items: tracks)
      ..browseLists[DiscoveryList.recentlyAdded] = tracks.reversed.toList();
    final container = appContainer(repo: repo);
    final held = container.listen(musicItemsProvider(newest), (_, _) {});
    addTearDown(held.close);

    final first = await container.read(musicItemsProvider(newest).future);
    expect(first.items.first.pid, 'tr-$_page');
    expect(first.hasMore, isTrue);
    await container.read(musicItemsProvider(newest).notifier).loadMore();
    final all = container.read(musicItemsProvider(newest)).requireValue;
    expect(all.items, hasLength(_page + 1));
    expect(all.items.last.pid, 'tr-0');
    expect(all.hasMore, isFalse);
    expect(repo.browseCalls, hasLength(2));
    expect(
      repo.browseCalls.toSet(),
      <({DiscoveryList list, MediaType? mediaType})>{
        (list: DiscoveryList.recentlyAdded, mediaType: MediaType.music),
      },
    );

    // A catalog change reads the same list again, in place.
    repo.browseLists[DiscoveryList.recentlyAdded]!.insert(
      0,
      testItem('tr-new'),
    );
    container.invalidate(musicItemsProvider(newest));
    final again = await container.read(musicItemsProvider(newest).future);
    expect(again.items.first.pid, 'tr-new');
    expect(again.items.length, greaterThan(_page));
    expect(repo.listItemsCalls, isEmpty);
  });

  testWidgets('the row above Tracks says how many are loaded and names the '
      'order in force', (tester) async {
    final repo = _repo();
    await _pumpAt(tester, repo, WaxRoute.musicTracks);

    expect(_titles(tester), <String>['Alpha', 'Bravo', 'Charlie']);
    expect(find.text('3 tracks'), findsOneWidget);
    expect(find.text('A to Z'), findsOneWidget);

    await _choose(tester, ListOrder.added);
    expect(_titles(tester), <String>['Charlie', 'Bravo', 'Alpha']);
    expect(find.text('Recently added'), findsOneWidget);
    expect(repo.prefs.listOrders, <String, String>{'tracks': 'added'});
  });

  testWidgets('Tracks with more behind them count as at least that many', (
    tester,
  ) async {
    final repo = _repo()
      ..libraryItems.addAll(<ItemSummary>[
        for (var i = 0; i < _page; i++) testItem('tr-$i', title: 'Track $i'),
      ]);
    await _pumpAt(tester, repo, WaxRoute.musicTracks);

    expect(find.text('$_page+ tracks'), findsOneWidget);
  });

  testWidgets('a bucket of tracks has one order and no control', (
    tester,
  ) async {
    final repo = _repo(listOrders: <String, String>{'tracks': 'added'})
      ..facetItems['genre ge-1'] = <ItemSummary>[
        testItem('tr-Alpha', title: 'Alpha'),
        testItem('tr-Bravo', title: 'Bravo'),
      ];
    await _pumpAt(
      tester,
      repo,
      '${WaxRoute.musicBucket(MusicDimension.genres, 'ge-1')}?sort=added',
    );

    expect(find.byType(MusicListingScreen), findsOneWidget);
    expect(_titles(tester), <String>['Alpha', 'Bravo']);
    expect(find.byType(ListHeaderRow), findsNothing);
  });

  testWidgets('the location\'s order wins and is not stored', (tester) async {
    final repo = _repo(listOrders: <String, String>{'tracks': 'label'});
    final container = await _pumpAt(
      tester,
      repo,
      WaxRoute.musicTracksIn(ListOrder.added),
    );

    expect(_titles(tester), <String>['Charlie', 'Bravo', 'Alpha']);
    expect(_shown(tester), 'added');
    expect(repo.prefs.listOrders, <String, String>{'tracks': 'label'});

    container.read(routerProvider).go(WaxRoute.musicTracks);
    await tester.pumpAndSettle();
    expect(_titles(tester), <String>['Alpha', 'Bravo', 'Charlie']);
    expect(_shown(tester), 'label');
  });

  testWidgets('an order Tracks does not offer is ignored', (tester) async {
    final repo = _repo(listOrders: <String, String>{'tracks': 'added'});
    await _pumpAt(tester, repo, WaxRoute.musicTracksIn(ListOrder.released));

    expect(_titles(tester), <String>['Charlie', 'Bravo', 'Alpha']);
    expect(_shown(tester), 'added');
  });

  testWidgets('choosing an order leaves the location\'s behind', (
    tester,
  ) async {
    final repo = _repo(listOrders: <String, String>{'tracks': 'added'});
    final container = await _pumpAt(
      tester,
      repo,
      WaxRoute.musicTracksIn(ListOrder.added),
    );

    await _choose(tester, ListOrder.label);
    expect(_locationOf(container), WaxRoute.musicTracks);
    expect(_titles(tester), <String>['Alpha', 'Bravo', 'Charlie']);
    expect(_shown(tester), 'label');
    expect(repo.prefs.listOrders, <String, String>{'tracks': 'label'});

    // The choice was made on the page, so back leaves it.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.navBack));
    await tester.pumpAndSettle();
    expect(_locationOf(container), WaxRoute.home);
  });

  testWidgets('Show all on the Music hub opens Tracks by Recently added', (
    tester,
  ) async {
    final container = await _pumpAt(tester, _repo(), WaxRoute.music);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.shelfAll('music-recent')),
    );
    await tester.pumpAndSettle();

    expect(find.byType(MusicListingScreen), findsOneWidget);
    expect(_locationOf(container), WaxRoute.musicTracksIn(ListOrder.added));
  });

  testWidgets('playing a track carries the order the list is in, and a '
      'shuffle carries none', (tester) async {
    final container = await _pumpAt(
      tester,
      _repo(),
      WaxRoute.musicTracksIn(ListOrder.added),
    );

    await tester.tap(find.text('Bravo'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));
    final played = container.read(queueControllerProvider);
    expect(played.pids, <String>['tr-Charlie', 'tr-Bravo', 'tr-Alpha']);
    expect(played.source.order, ListOrder.added);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.listingShuffle));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));
    final shuffled = container.read(queueControllerProvider).source;
    expect(shuffled.seed, isNotNull);
    expect(shuffled.order, ListOrder.label);

    container.read(queueControllerProvider.notifier).clear();
    await tester.pumpAndSettle();
  });
}
