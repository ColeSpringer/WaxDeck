import 'dart:async';
import 'dart:io';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/books/books_screen.dart';
import 'package:waxdeck/src/library/list_order.dart';
import 'package:waxdeck/src/music/index_screen.dart';
import 'package:waxdeck/src/music/listing_screen.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/playlists/playlists_screen.dart';
import 'package:waxdeck/src/podcasts/podcasts_screen.dart';
import 'package:waxdeck/src/settings/prefs_controller.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'repo_files.dart';

const _user = WaxDeckUser(id: 'us-1', username: 'alice', roles: <String>[]);

FakeRepository _repo({Map<String, String>? listOrders}) => FakeRepository()
  ..sessionState = const SessionState(authenticated: true, user: _user)
  ..prefs = Prefs(listOrders: listOrders);

void main() {
  test('the orders each list offers are the contract\'s', () {
    // One `list: [order, order]` line each, under the key the server's own
    // copy is held to as well.
    final bundle = File(repoFile('api/openapi.yaml')).readAsLinesSync();
    final at = bundle.indexWhere((l) => l.trim() == 'x-list-orders:');
    expect(at, isNonNegative, reason: 'the contract lost x-list-orders');
    final row = RegExp(r'^\s+(\w+):\s*\[?([\w, ]*)\]?$');
    final item = RegExp(r'^\s+- (\w+)$');
    final indent = bundle[at].length - bundle[at].trimLeft().length;
    final offered = <String, List<String>>{};
    for (final line in bundle.skip(at + 1)) {
      if (line.length - line.trimLeft().length <= indent) break;
      if (item.firstMatch(line) case final found?) {
        offered.values.last.add(found[1]!);
      } else if (row.firstMatch(line) case final found?) {
        offered[found[1]!] = <String>[
          for (final order in found[2]!.split(','))
            if (order.trim().isNotEmpty) order.trim(),
        ];
      }
    }
    expect(offered, <String, List<String>>{
      for (final list in OrderedList.values)
        list.name: <String>[for (final order in list.orders) order.name],
    });
  });

  test('a list opens in its first order, and in the stored one it offers', () {
    final container = appContainer(
      repo: _repo(
        listOrders: const <String, String>{
          'albums': 'released',
          'artists': 'released',
        },
      ),
    );
    container.listen(prefsControllerProvider, (_, _) {});
    return container.read(prefsControllerProvider.future).then((_) {
      ListOrder orderOf(OrderedList list) =>
          container.read(listOrderProvider(list));
      expect(orderOf(OrderedList.albums), ListOrder.released);
      expect(orderOf(OrderedList.artists), ListOrder.label);
      expect(orderOf(OrderedList.books), ListOrder.added);
    });
  });

  testWidgets('the control names the order, and a choice is kept beside the '
      'others', (tester) async {
    final repo = _repo(listOrders: const <String, String>{'books': 'author'});
    await pumpApp(
      tester,
      const Material(
        child: ListHeaderRow(
          leading: Text('3 albums'),
          sort: ListOrderChoice(OrderedList.albums),
        ),
      ),
      container: appContainer(repo: repo),
      routed: false,
    );
    expect(find.text('A to Z'), findsOneWidget);
    expect(
      tester.getSize(find.byType(ListOrderChoice)).height,
      greaterThanOrEqualTo(WaxSpace.touchTarget),
    );

    await tester.tap(find.text('A to Z'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Newest release first'));
    await tester.pumpAndSettle();

    expect(find.text('Newest release first'), findsOneWidget);
    expect(repo.prefs.listOrders, <String, String>{
      'books': 'author',
      'albums': 'released',
    });
  });

  testWidgets('a short heading leaves the control the rest of the row', (
    tester,
  ) async {
    await pumpApp(
      tester,
      const Material(
        child: Center(
          child: SizedBox(
            width: 500,
            child: ListHeaderRow(
              leading: SectionHeader(title: 'All'),
              sort: ListOrderChoice(OrderedList.albums),
            ),
          ),
        ),
      ),
      container: appContainer(
        repo: _repo(listOrders: const <String, String>{'albums': 'released'}),
      ),
      routed: false,
    );
    expect(
      tester.getSize(find.byType(WaxChoice<ListOrder>)).width,
      greaterThan(300),
      reason: 'more than the half a heading may take',
    );
  });

  // Read before the account's settings are in, a list kept in another order
  // would be asked for twice, and drawn in the wrong one between.
  group('until the account\'s settings are in', () {
    const chosen = <String, String>{
      'albums': 'released',
      'tracks': 'added',
      'books': 'author',
      'podcasts': 'label',
      'playlists': 'updated',
    };
    const book = ItemSummary(
      pid: 'bk-1',
      mediaType: MediaType.audiobook,
      title: 'A book',
      durationMs: 1000,
    );
    FakeRepository kept() => _repo(listOrders: chosen)
      ..facets['album'] = const <FacetBucket>[
        FacetBucket(key: 'A', label: 'Alpha', count: 1, entityPid: 'al-A'),
      ]
      ..libraryItems.addAll(<ItemSummary>[testItem('tr-1'), book])
      // Scripted, or the fake answers them from the items' own listing.
      ..browseLists[DiscoveryList.recentlyAdded] = <ItemSummary>[
        testItem('tr-1'),
      ]
      ..browseLists[DiscoveryList.byAuthor] = <ItemSummary>[book]
      ..addSubscription(testShow('pc-1', title: 'A show'))
      ..playlistsByPid['pl-1'] = Playlist(
        pid: 'pl-1',
        name: 'A list',
        kind: 'static',
        visibility: 'private',
        ownerName: 'alice',
        isOwner: true,
        createdAt: DateTime.utc(2026),
        updatedAt: DateTime.utc(2026),
      );

    Iterable<Object?> asked(FakeRepository repo) => <Object?>[
      for (final read in repo.facetReads)
        if (read.dimension == 'album' && read.sort != null) read.sort,
      for (final _ in repo.listItemsCalls) 'items',
      for (final call in repo.browseCalls)
        if (call.list != DiscoveryList.inProgress) call.list,
    ];

    for (final (name, screen, reads, row)
        in <(String, Widget, List<Object?>, Finder Function())>[
          (
            'albums',
            const MusicIndexScreen(dimension: MusicDimension.albums),
            <Object?>[FacetSort.released],
            () => find.text('Alpha'),
          ),
          (
            'tracks',
            const MusicListingScreen(),
            <Object?>[DiscoveryList.recentlyAdded],
            () => find.byType(MediaListRow),
          ),
          (
            'audiobooks',
            const BooksScreen(),
            <Object?>[DiscoveryList.byAuthor],
            () => find.bySemanticsIdentifier(SemanticsIds.book('bk-1')),
          ),
          (
            'shows',
            const PodcastsScreen(),
            const <Object?>[],
            () => find.text('A show'),
          ),
          (
            'playlists',
            const PlaylistsScreen(),
            const <Object?>[],
            () => find.text('A list'),
          ),
        ]) {
      testWidgets('$name are not drawn, nor read in an order nobody chose', (
        tester,
      ) async {
        final repo = kept();
        final gate = repo.prefsReadGate = Completer<void>();
        await mountApp(tester, screen, container: appContainer(repo: repo));
        for (var i = 0; i < 6; i++) {
          await tester.pump(const Duration(milliseconds: 50));
        }
        expect(asked(repo), isEmpty);
        expect(row(), findsNothing);

        gate.complete();
        await tester.pumpAndSettle();
        expect(asked(repo), containsAll(reads));
        expect(asked(repo).toSet(), hasLength(reads.length));
        expect(row(), findsOneWidget);
      });
    }

    test(
      'signed in again as the same account, a list waits as it did',
      () async {
        final repo = kept()..signsIn = _user;
        final container = appContainer(repo: repo);
        // As the app's own language and theme hold it.
        final held = container.listen(prefsControllerProvider, (_, _) {});
        addTearDown(held.close);
        final auth = container.read(authControllerProvider.notifier);
        await container.read(prefsControllerProvider.future);
        expect(container.read(listOrdersKnownProvider), isTrue);

        // With no list open to see the account go.
        await auth.signOutLocally();
        await container.read(prefsControllerProvider.future);
        final gate = repo.prefsReadGate = Completer<void>();
        expect(await auth.login(username: 'alice', password: 'pw'), isTrue);
        expect(container.read(listOrdersKnownProvider), isFalse);

        gate.complete();
        await container.read(prefsControllerProvider.future);
        expect(container.read(listOrdersKnownProvider), isTrue);

        // Read again, as each change to them has it, it says so still.
        repo.prefsReadGate = Completer<void>();
        container.invalidate(prefsControllerProvider);
        expect(container.read(prefsControllerProvider).isLoading, isTrue);
        expect(container.read(listOrdersKnownProvider), isTrue);
      },
    );

    testWidgets('settings that cannot be read hold nothing back', (
      tester,
    ) async {
      final repo = kept()
        ..prefsReadError = const WaxDeckApiException(
          code: 'internal',
          message: 'boom',
          statusCode: 500,
        );
      await mountApp(
        tester,
        const MusicIndexScreen(dimension: MusicDimension.albums),
        container: appContainer(repo: repo),
      );
      for (var i = 0; i < 6; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }
      expect(find.text('Alpha'), findsOneWidget);
      expect(asked(repo).toSet(), <Object?>{FacetSort.label});
    });
  });
}
