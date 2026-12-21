import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/books/book_bucket_screen.dart';
import 'package:waxdeck/src/books/book_dimension.dart';
import 'package:waxdeck/src/books/series_screen.dart';
import 'package:waxdeck/src/home/pinned_controller.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/music/artist_screen.dart';
import 'package:waxdeck/src/podcasts/show_screen.dart';
import 'package:waxdeck/src/search/search_controller.dart';
import 'package:waxdeck/src/search/search_screen.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'row_finders.dart';
import 'wax_finders.dart';

SearchResults _results({
  List<SearchHit> artists = const <SearchHit>[],
  List<SearchHit> authors = const <SearchHit>[],
  List<SearchHit> narrators = const <SearchHit>[],
  List<SearchHit> series = const <SearchHit>[],
  List<SearchHit> albums = const <SearchHit>[],
  List<SearchHit> tracks = const <SearchHit>[],
  List<SearchHit> podcasts = const <SearchHit>[],
  List<SearchHit> episodes = const <SearchHit>[],
  bool truncated = false,
}) => SearchResults(
  query: 'night',
  artists: artists,
  authors: authors,
  narrators: narrators,
  series: series,
  albums: albums,
  tracks: tracks,
  podcasts: podcasts,
  episodes: episodes,
  truncated: truncated,
);

SearchHit _hit(String kind, String title, {String? pid, bool exact = false}) =>
    SearchHit(
      pid: pid ?? '$kind-$title',
      kind: kind,
      title: title,
      exact: exact,
    );

Future<ProviderContainer> _pump(
  WidgetTester tester,
  FakeRepository repository, {
  String initialQuery = '',

  /// Mounts the screen at the location it publishes to, so a settled query
  /// reuses this State instead of replacing the page - which is what the
  /// app does, and what a test about the filter surviving a keystroke has
  /// to reproduce.
  bool atOwnLocation = false,

  /// Turns off the container's retry, so a failure holds still. The
  /// search providers keep their own retry setting, which wins over the
  /// container's.
  bool retryFailures = true,
}) async {
  // Below sidebar width, which is where the screen owns a field. At and
  // above it the shell's header is the live field and the screen draws
  // none, so these cases would have nothing to type into; the pairing is
  // covered at its own width by `the sidebar's field is the only one`.
  tester.view.physicalSize = const Size(800, 1400);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return pumpApp(
    tester,
    SearchScreen(initialQuery: initialQuery),
    container: appContainer(
      repo: repository,
      retry: retryFailures ? ProviderContainer.defaultRetry : (_, _) => null,
    ),
    at: atOwnLocation ? WaxRoute.search : null,
  );
}

void main() {
  testWidgets('a chosen filter survives the next keystroke', (tester) async {
    // The address bar follows the settled query, and the screen adopts the
    // query the location arrives with - including the one it just wrote
    // itself, which reset the chips on every character typed. Picking
    // Podcasts and typing put them back to All, and picking Radio also
    // fired a library search the screen had no group left to show.
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        episodes: <SearchHit>[_hit('episode', 'Nightjar Weekly')],
      );
    final container = await _pump(tester, repository, atOwnLocation: true);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchFilter('podcasts')),
    );
    await tester.pumpAndSettle();
    expect(container.read(searchScopeProvider), SearchScope.podcasts);

    await tester.enterText(find.byType(TextField), 'night');
    await tester.pump(SearchQuery.debounce);
    await tester.pumpAndSettle();

    expect(container.read(searchScopeProvider), SearchScope.podcasts);
    expect(find.text('Nightjar Weekly'), findsOneWidget);
  });

  testWidgets('typing is debounced into one query', (tester) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Nightjar')],
      );
    await _pump(tester, repository);

    // Five keystrokes inside the window are one search, not five: a
    // query over a large catalog is real work, and answering prefixes
    // nobody asked about is the way to make a search field feel slow.
    for (final prefix in <String>['n', 'ni', 'nig', 'nigh', 'night']) {
      await tester.enterText(find.byType(TextField), prefix);
      await tester.pump(const Duration(milliseconds: 40));
    }
    await tester.pump(SearchQuery.debounce);
    await tester.pumpAndSettle();

    expect(repository.searchCalls, <String>['night']);
    expect(find.text('Nightjar'), findsOneWidget);
  });

  testWidgets('clearing empties the results without waiting', (tester) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Nightjar')],
      );
    await _pump(tester, repository, initialQuery: 'night');
    expect(find.text('Nightjar'), findsOneWidget);

    await tester.tap(find.bySemanticsLabel('Clear Search'));
    // No debounce wait: a quarter second of stale results after a clear
    // reads as a stuck screen.
    await tester.pump();
    await tester.pumpAndSettle();

    expect(find.text('Nightjar'), findsNothing);
    expect(find.text('Search your library'), findsOneWidget);
  });

  testWidgets('the address bar follows the query nobody submitted', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Nightjar')],
      );
    await _pump(tester, repository);
    final router = GoRouter.of(tester.element(find.byType(SearchScreen)));

    await tester.enterText(find.byType(TextField), 'night');
    await tester.pump(SearchQuery.debounce);
    await tester.pumpAndSettle();

    // Results on screen and nothing in the bar is a result set that
    // cannot be shared or reloaded, which is the whole reason the query
    // is a query parameter.
    expect(find.text('Nightjar'), findsOneWidget);
    expect(
      router.routerDelegate.currentConfiguration.uri.toString(),
      WaxRoute.searchFor('night'),
    );
  });

  testWidgets('a query nobody submitted does not stack a history entry', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..searchResults['nig'] = _results()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Nightjar')],
      );
    await _pump(tester, repository);
    final router = GoRouter.of(tester.element(find.byType(SearchScreen)));
    final depth = router.routerDelegate.currentConfiguration.matches.length;

    // Two settled queries, because the typist paused in the middle. Each
    // replaces the last: back leaves search rather than walking back
    // through every prefix.
    await tester.enterText(find.byType(TextField), 'nig');
    await tester.pump(SearchQuery.debounce);
    await tester.pumpAndSettle();
    await tester.enterText(find.byType(TextField), 'night');
    await tester.pump(SearchQuery.debounce);
    await tester.pumpAndSettle();

    expect(
      router.routerDelegate.currentConfiguration.matches,
      hasLength(depth),
    );
    expect(
      router.routerDelegate.currentConfiguration.uri.toString(),
      WaxRoute.searchFor('night'),
    );
  });

  testWidgets('arriving with no query clears the one left behind', (
    tester,
  ) async {
    // The query outlives the screen, so coming back to a bare `/search`
    // after a search would otherwise show the old results under an empty
    // field.
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Nightjar')],
      );
    final container = appContainer(repo: repository);
    container.read(searchQueryProvider.notifier).submit('night');

    tester.view.physicalSize = const Size(900, 1400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(tester, const SearchScreen(), container: container);

    expect(container.read(searchQueryProvider), isEmpty);
    expect(find.text('Nightjar'), findsNothing);
  });

  testWidgets('re-entering search from itself starts over', (tester) async {
    // One click: the sidebar launcher is on screen the whole time search
    // is, and go_router keys a page by its path and path parameters, so
    // `/search` over `/search?q=night` reuses the same State and
    // initState never runs again. Left alone, the field still reads
    // "night", the results are still night's, and the bar says the
    // search is empty.
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Nightjar')],
      );
    final container = await _pump(tester, repository, initialQuery: 'night');
    expect(find.text('Nightjar'), findsOneWidget);

    final router = GoRouter.of(tester.element(find.byType(SearchScreen)));
    router.go(WaxRoute.search);
    await tester.pumpAndSettle();

    expect(container.read(searchQueryProvider), isEmpty);
    expect(find.text('Nightjar'), findsNothing);
    expect(
      tester.widget<TextField>(find.byType(TextField)).controller!.text,
      isEmpty,
    );
  });

  testWidgets('a link arrives under the filter it was shared with', (
    tester,
  ) async {
    // The scope outlives the screen the same way the query does, so
    // somebody who last picked Audiobooks would open a shared music link
    // onto "Nothing for nightjar" with a full result set behind it.
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Nightjar')],
      );
    final container = appContainer(repo: repository);
    container.read(searchScopeProvider.notifier).select(SearchScope.books);

    tester.view.physicalSize = const Size(900, 1400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(
      tester,
      const SearchScreen(initialQuery: 'night'),
      container: container,
    );

    expect(container.read(searchScopeProvider), SearchScope.all);
    expect(find.text('Nightjar'), findsOneWidget);
  });

  testWidgets('a forgotten recent search does not come back', (tester) async {
    final container = await _pump(tester, FakeRepository());
    container.read(recentSearchesProvider.notifier).remember('nightjar');
    await tester.pumpAndSettle();
    expect(find.text('nightjar'), findsOneWidget);

    // Its own control beside the row, per 6.2: each recent search is
    // removable, and a menu holding one item is not the way.
    await tester.tap(find.bySemanticsLabel('Forget nightjar'));
    await tester.pumpAndSettle();

    expect(container.read(recentSearchesProvider), isEmpty);
    expect(find.text('nightjar'), findsNothing);
  });

  testWidgets('a link opens with its query already answered', (tester) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        tracks: <SearchHit>[_hit('track', 'Night Drive')],
      );
    await _pump(tester, repository, initialQuery: 'night');

    // The whole reason the query is in the URL: a shared result set has
    // to answer before anybody types.
    expect(repository.searchCalls, <String>['night']);
    expect(find.text('Night Drive'), findsOneWidget);
  });

  testWidgets('a group caps its hits until it is expanded', (tester) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        tracks: <SearchHit>[
          for (var i = 0; i < 8; i++) _hit('track', 'Track $i'),
        ],
      );
    await _pump(tester, repository, initialQuery: 'night');

    expect(find.byType(MediaListRow), findsNWidgets(searchGroupPreview));
    await tester.tap(find.text('Show all'));
    await tester.pumpAndSettle();
    expect(find.byType(MediaListRow), findsNWidgets(8));
    expect(find.text('Show all'), findsNothing);
  });

  testWidgets('track hits wear their play counts from one read, and opening '
      'the group reads nothing again', (tester) async {
    // Heard, but not a track: the episode is never asked about.
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Nightjar')],
        tracks: <SearchHit>[
          for (var i = 0; i < 8; i++) _hit('track', 'Track $i'),
        ],
        episodes: <SearchHit>[_hit('episode', 'Nightjar Weekly')],
      )
      ..finishedPids.addAll(<String>[
        'track-Track 1',
        'track-Track 6',
        'episode-Nightjar Weekly',
      ]);
    await _pump(tester, repository, initialQuery: 'night');

    final trackPids = <String>[for (var i = 0; i < 8; i++) 'track-Track $i'];
    expect(repository.playStateBatches, <List<String>>[trackPids]);
    MediaTileData row(String title) => tester
        .widgetList<MediaListRow>(find.byType(MediaListRow))
        .singleWhere((row) => row.data.title == title)
        .data;
    expect(row('Track 1').playCount, 1);
    expect(row('Track 1').playCountLabel, 'played once');
    expect(row('Track 0').playCount, 0);
    expect(row('Nightjar').playCount, isNull);
    expect(row('Nightjar Weekly').playCount, isNull);

    await tester.tap(find.text('Show all'));
    await tester.pumpAndSettle();

    expect(row('Track 6').playCount, 1);
    expect(repository.playStateBatches, hasLength(1));
  });

  testWidgets('a filter chip narrows to the groups it covers', (tester) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Nightjar')],
        tracks: <SearchHit>[_hit('track', 'Night Drive')],
      );
    await _pump(tester, repository, initialQuery: 'night');
    expect(find.text('Nightjar'), findsOneWidget);

    await tester.tap(find.text('Audiobooks'));
    await tester.pumpAndSettle();

    // Not an empty screen with hits behind it: a filter that hides
    // everything says so.
    expect(find.text('Nightjar'), findsNothing);
    expect(find.textContaining('Nothing for'), findsOneWidget);
  });

  testWidgets('narrowing filters the answer rather than asking again', (
    tester,
  ) async {
    // Every library chip filters a result set already in hand. Watching the
    // whole chip re-executed the provider on each tap, refiring the
    // identical query behind a skeleton.
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Nightjar')],
        tracks: <SearchHit>[_hit('track', 'Night Drive')],
      );
    await _pump(tester, repository, initialQuery: 'night');
    expect(repository.searchCalls, ['night']);

    for (final chip in <String>['music', 'podcasts', 'books', 'all']) {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.searchFilter(chip)),
      );
      await tester.pumpAndSettle();
    }
    expect(repository.searchCalls, ['night']);
    expect(find.text('Nightjar'), findsOneWidget);
  });

  testWidgets('an entity hit opens its location, a track plays', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[
          _hit('artist', 'Nightjar', pid: 'ar-01JZXNIGHTJAR'),
        ],
      )
      ..facetItems['artist 01JZXNIGHTJAR'] = <ItemSummary>[
        const ItemSummary(
          pid: 'tr-1',
          mediaType: MediaType.music,
          title: 'Gullwing',
          artist: 'Nightjar',
          durationMs: 200000,
        ),
      ];
    await _pump(tester, repository, initialQuery: 'night');

    await tester.tap(find.text('Nightjar'));
    await tester.pumpAndSettle();

    // An artist is somewhere to go, and where it goes is the same
    // location the index would have sent them to: the artist's own
    // screen, which drills the same bucket behind it.
    expect(find.byType(ArtistScreen), findsOneWidget);

    // Opened over the results rather than instead of them: an artist is
    // declared under the artists index, so going there would rebuild
    // that ancestry and throw the query away. Back is the results.
    await tester.tap(find.bySemanticsLabel('Back'));
    await tester.pumpAndSettle();
    expect(find.byType(SearchScreen), findsOneWidget);
    // `contains` rather than `.last`: the artist screen also drills
    // `credit-artist` for its "appears on" shelf.
    expect(repository.facetDrills, contains(('artist', '01JZXNIGHTJAR')));
  });

  testWidgets('an author hit sits under Authors and opens their books', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Nightjar', pid: 'ar-1')],
        authors: <SearchHit>[_hit('author', 'Night Writer', pid: 'ar-2')],
      )
      ..facetItems['author 2'] = <ItemSummary>[
        const ItemSummary(
          pid: 'bk-1',
          mediaType: MediaType.audiobook,
          title: 'The Long Dark',
          artist: 'Night Writer',
          durationMs: 3600000,
        ),
      ];
    await _pump(tester, repository, initialQuery: 'night');

    expect(find.text('Authors'), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.searchHit('authors', 0)),
      findsOneWidget,
    );
    // Under its own heading, not the artists one.
    expect(
      tester.getTopLeft(find.text('Authors')).dy,
      greaterThan(tester.getTopLeft(find.text('Nightjar')).dy),
    );

    await tester.tap(find.text('Night Writer'));
    await tester.pumpAndSettle();

    expect(find.byType(BookBucketScreen), findsOneWidget);
    expect(find.byType(ArtistScreen), findsNothing);
    expect(repository.facetDrills, contains(('author', '2')));

    // Pushed over the results, like the artist arm: back is the search.
    await tester.tap(find.bySemanticsLabel('Back'));
    await tester.pumpAndSettle();
    expect(find.byType(SearchScreen), findsOneWidget);
  });

  testWidgets('a narrator, a series and a show each open their own page', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        narrators: <SearchHit>[_hit('narrator', 'Night Reader', pid: 'ar-3')],
        series: <SearchHit>[_hit('series', 'Night Cycle', pid: 'sr-1')],
        podcasts: <SearchHit>[_hit('podcast', 'Night Shift', pid: 'pc-1')],
      );
    await _pump(tester, repository, initialQuery: 'night');

    for (final (kind, heading) in <(String, String)>[
      ('narrators', 'Narrators'),
      ('series', 'Series'),
      ('podcasts', 'Shows'),
    ]) {
      expect(find.text(heading), findsOneWidget);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.searchHit(kind, 0)),
        findsOneWidget,
      );
    }

    Future<void> back() async {
      await tester.tap(find.bySemanticsLabel('Back'));
      await tester.pumpAndSettle();
      expect(find.byType(SearchScreen), findsOneWidget);
    }

    await tester.tap(find.text('Night Reader'));
    await tester.pumpAndSettle();
    final bucket = tester.widget<BookBucketScreen>(
      find.byType(BookBucketScreen),
    );
    expect(bucket.dimension, BookDimension.narrators);
    expect(bucket.segment, 'ar-3');
    await back();

    await tester.tap(find.text('Night Cycle'));
    await tester.pumpAndSettle();
    expect(find.byType(BookSeriesScreen), findsOneWidget);
    expect(repository.bookSeriesDetailReads, contains('sr-1'));
    await back();

    await tester.tap(find.text('Night Shift'));
    await tester.pumpAndSettle();
    expect(tester.widget<ShowScreen>(find.byType(ShowScreen)).pid, 'pc-1');
    await back();
  });

  testWidgets('narrators and series travel with Audiobooks, shows with '
      'Podcasts', (tester) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        narrators: <SearchHit>[_hit('narrator', 'Night Reader')],
        series: <SearchHit>[_hit('series', 'Night Cycle')],
        podcasts: <SearchHit>[_hit('podcast', 'Night Shift')],
      );
    await _pump(tester, repository, initialQuery: 'night');

    for (final (chip, shown, hidden) in <(String, List<String>, List<String>)>[
      ('books', ['Night Reader', 'Night Cycle'], ['Night Shift']),
      ('podcasts', ['Night Shift'], ['Night Reader', 'Night Cycle']),
      ('music', [], ['Night Reader', 'Night Cycle', 'Night Shift']),
    ]) {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.searchFilter(chip)),
      );
      await tester.pumpAndSettle();
      for (final title in shown) {
        expect(find.text(title), findsOneWidget, reason: '$title on $chip');
      }
      for (final title in hidden) {
        expect(find.text(title), findsNothing, reason: '$title on $chip');
      }
    }
  });

  testWidgets('the Authors group caps its hits until it is expanded', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        authors: <SearchHit>[
          for (var i = 0; i < 8; i++) _hit('author', 'Writer $i', pid: 'ar-$i'),
        ],
      );
    await _pump(tester, repository, initialQuery: 'night');

    expect(find.byType(MediaListRow), findsNWidgets(searchGroupPreview));
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchShowAll('authors')),
    );
    await tester.pumpAndSettle();
    expect(find.byType(MediaListRow), findsNWidgets(8));
    expect(find.text('Show all'), findsNothing);
  });

  testWidgets('a person in both Artists and Authors draws in both', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Night Both', pid: 'ar-1')],
        authors: <SearchHit>[_hit('author', 'Night Both', pid: 'ar-1')],
      );
    await _pump(tester, repository, initialQuery: 'night');

    expect(
      find.bySemanticsIdentifier(SemanticsIds.searchHit('artists', 0)),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.searchHit('authors', 0)),
      findsOneWidget,
    );
    expect(find.text('Night Both'), findsNWidgets(2));
  });

  testWidgets('Authors belong to the Audiobooks chip, not the Music one', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Nightjar')],
        authors: <SearchHit>[_hit('author', 'Night Writer')],
      );
    await _pump(tester, repository, initialQuery: 'night');

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchFilter('music')),
    );
    await tester.pumpAndSettle();
    expect(find.text('Nightjar'), findsOneWidget);
    expect(find.text('Night Writer'), findsNothing);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchFilter('books')),
    );
    await tester.pumpAndSettle();
    expect(find.text('Night Writer'), findsOneWidget);
    expect(find.text('Nightjar'), findsNothing);
  });

  testWidgets('a capped answer says so rather than looking complete', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        tracks: <SearchHit>[_hit('track', 'Night Drive')],
        truncated: true,
      );
    await _pump(tester, repository, initialQuery: 'night');

    expect(find.textContaining('Refine your search'), findsOneWidget);
  });

  testWidgets('an empty query offers what was searched before', (tester) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        tracks: <SearchHit>[_hit('track', 'Night Drive')],
      );
    final container = await _pump(tester, repository);
    container.read(recentSearchesProvider.notifier).remember('night');
    await tester.pumpAndSettle();

    expect(find.text('night'), findsOneWidget);
    await tester.tap(find.text('night'));
    await tester.pumpAndSettle();

    expect(find.text('Night Drive'), findsOneWidget);
  });

  test('recent searches are newest first and never doubled', () {
    final container = ProviderContainer();
    addTearDown(container.dispose);
    final recents = container.read(recentSearchesProvider.notifier);

    recents.remember('nightjar');
    recents.remember('mogwai');
    // Case-insensitively the same query, so it moves rather than
    // appearing twice.
    recents.remember('Nightjar');
    expect(container.read(recentSearchesProvider), <String>[
      'Nightjar',
      'mogwai',
    ]);

    for (var i = 0; i < RecentSearches.limit + 5; i++) {
      recents.remember('query $i');
    }
    expect(
      container.read(recentSearchesProvider),
      hasLength(RecentSearches.limit),
    );

    recents.forget(container.read(recentSearchesProvider).first);
    expect(
      container.read(recentSearchesProvider),
      hasLength(RecentSearches.limit - 1),
    );
  });

  testWidgets('the podcasts chip lists library episodes and directory shows', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        episodes: <SearchHit>[_hit('episode', 'Night Shift Ep. 4')],
      )
      ..podcastDirectoryEntries = <PodcastDirectoryEntry>[
        const PodcastDirectoryEntry(
          name: 'Nightjar Radio Hour',
          feedUrl: 'https://feeds.example/nightjar',
          author: 'Nightjar Media',
        ),
      ];
    await _pump(tester, repository, initialQuery: 'night');

    // The library half is not asked to make room for the directory half:
    // this chip answers from both.
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchFilter('podcasts')),
    );
    await tester.pumpAndSettle();

    expect(find.text('Night Shift Ep. 4'), findsOneWidget);
    expect(find.text('Nightjar Radio Hour'), findsOneWidget);
    expect(repository.podcastDirectoryQueries, <String>['night']);

    // Subscribing takes the feed URL the match carried and asks no source
    // kind: a directory hit is always RSS.
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSearchSubscribe(0)),
    );
    await tester.pumpAndSettle();
    expect(repository.subscribeCalls, <({String url, String? sourceType})>[
      (url: 'https://feeds.example/nightjar', sourceType: null),
    ]);
  });

  testWidgets('a directory Subscribe spins while it subscribes, and once', (
    tester,
  ) async {
    final gate = Completer<void>();
    final repository = FakeRepository()
      ..subscribeGate = gate
      ..searchResults['night'] = _results()
      ..podcastDirectoryEntries = <PodcastDirectoryEntry>[
        const PodcastDirectoryEntry(
          name: 'Nightjar Radio Hour',
          feedUrl: 'https://feeds.example/nightjar',
        ),
        const PodcastDirectoryEntry(
          name: 'Night Owls',
          feedUrl: 'https://feeds.example/owls',
        ),
      ];
    await _pump(tester, repository, initialQuery: 'night');
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchFilter('podcasts')),
    );
    await tester.pumpAndSettle();
    final first = waxControl<WaxButton>(SemanticsIds.podcastSearchSubscribe(0));
    final second = waxControl<WaxButton>(
      SemanticsIds.podcastSearchSubscribe(1),
    );

    await tester.tap(first);
    await tester.pump();
    await tester.tap(first);
    await tester.pump();

    expect(tester.widget<WaxButton>(first).busy, isTrue);
    expect(tester.widget<WaxButton>(second).onPressed, isNull);
    expect(repository.subscribeCalls, hasLength(1));
    gate.complete();
    await tester.pumpAndSettle();
    expect(tester.widget<WaxButton>(first).busy, isFalse);
  });

  testWidgets('a directory Add spins while it adds, and once', (tester) async {
    final gate = Completer<void>();
    final repository = FakeRepository()
      ..createStationGate = gate
      ..searchResults['jazz'] = _results()
      ..directoryEntries = const <RadioDirectoryEntry>[
        RadioDirectoryEntry(
          name: 'Jazz24',
          streamUrl: 'https://jazz24.example/stream',
        ),
        RadioDirectoryEntry(
          name: 'Jazz Lounge',
          streamUrl: 'https://lounge.example/stream',
        ),
      ];
    await _pump(tester, repository, initialQuery: 'jazz');
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchFilter('radio')),
    );
    await tester.pumpAndSettle();
    final first = waxControl<WaxButton>(SemanticsIds.radioSearchAdd(0));
    final second = waxControl<WaxButton>(SemanticsIds.radioSearchAdd(1));

    await tester.tap(first);
    await tester.pump();
    await tester.tap(first);
    await tester.pump();

    expect(tester.widget<WaxButton>(first).busy, isTrue);
    expect(tester.widget<WaxButton>(second).onPressed, isNull);
    expect(repository.createStationCalls, ['https://jazz24.example/stream']);
    gate.complete();
    await tester.pumpAndSettle();
    expect(tester.widget<WaxButton>(first).busy, isFalse);
  });

  testWidgets('a directory Add refused once search was left is said in the '
      'shell', (tester) async {
    final gate = Completer<void>();
    final repository = FakeRepository()
      ..createStationGate = gate
      ..createStationError = const WaxDeckApiException(
        code: 'conflict',
        message: 'that stream is already Jazz24',
        statusCode: 409,
      )
      ..searchResults['jazz'] = _results()
      ..directoryEntries = const <RadioDirectoryEntry>[
        RadioDirectoryEntry(
          name: 'Jazz24',
          streamUrl: 'https://jazz24.example/stream',
        ),
      ];
    final container = await _pump(tester, repository, initialQuery: 'jazz');
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchFilter('radio')),
    );
    await tester.pumpAndSettle();
    await tester.tap(waxControl<WaxButton>(SemanticsIds.radioSearchAdd(0)));
    await tester.pump();

    await leaveScreen(tester, container);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'that stream is already Jazz24',
    );
  });

  testWidgets('a directory Subscribe refused once search was left is said '
      'in the shell', (tester) async {
    final gate = Completer<void>();
    const refusal = WaxDeckApiException(
      code: 'conflict',
      message: 'already subscribed',
      statusCode: 409,
    );
    final repository = FakeRepository()
      ..subscribeGate = gate
      ..subscribeError = refusal
      ..searchResults['night'] = _results()
      ..podcastDirectoryEntries = <PodcastDirectoryEntry>[
        const PodcastDirectoryEntry(
          name: 'Nightjar Radio Hour',
          feedUrl: 'https://feeds.example/nightjar',
        ),
      ];
    final container = await _pump(tester, repository, initialQuery: 'night');
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchFilter('podcasts')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      waxControl<WaxButton>(SemanticsIds.podcastSearchSubscribe(0)),
    );
    await tester.pump();

    await leaveScreen(tester, container);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    // Off the directory, not typed: the table's sentence.
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      explainError(AppLocalizationsEn(), refusal),
    );
  });

  testWidgets('a Subscribe in flight stays on its show while the results '
      'are asked again', (tester) async {
    // A new query answers new entry objects, the show among them; the
    // busy row is the one whose feed is being subscribed to.
    PodcastDirectoryEntry entry(String name, String feed) =>
        PodcastDirectoryEntry(name: name, feedUrl: feed);
    final gate = Completer<void>();
    final repository = FakeRepository()
      ..subscribeGate = gate
      ..searchResults['night'] = _results()
      ..searchResults['nightjar'] = _results()
      ..podcastDirectoryEntries = <PodcastDirectoryEntry>[
        entry('Night Owls', 'https://feeds.example/owls'),
        entry('Nightjar Radio Hour', 'https://feeds.example/nightjar'),
      ];
    await _pump(tester, repository, initialQuery: 'night');
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchFilter('podcasts')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      waxControl<WaxButton>(SemanticsIds.podcastSearchSubscribe(1)),
    );
    await tester.pump();

    repository.podcastDirectoryEntries = <PodcastDirectoryEntry>[
      entry('Nightjar Radio Hour', 'https://feeds.example/nightjar'),
    ];
    await tester.enterText(find.byType(TextField), 'nightjar');
    await tester.pump(SearchQuery.debounce);
    await tester.pump();
    await tester.pump();

    expect(repository.podcastDirectoryQueries.last, 'nightjar');
    final row = waxControl<WaxButton>(SemanticsIds.podcastSearchSubscribe(0));
    expect(tester.widget<WaxButton>(row).busy, isTrue);
    gate.complete();
    await tester.pumpAndSettle();
    expect(tester.widget<WaxButton>(row).busy, isFalse);
  });

  testWidgets('no directory call goes out under the library chips', (
    tester,
  ) async {
    // The directory is a public service over the internet. A query typed
    // with no chip chosen must not reach it.
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[_hit('artist', 'Nightjar')],
      );
    await _pump(tester, repository, initialQuery: 'night');

    for (final chip in <String>['all', 'music', 'books']) {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.searchFilter(chip)),
      );
      await tester.pumpAndSettle();
    }
    expect(repository.podcastDirectoryQueries, isEmpty);
  });

  testWidgets('a station directory that fails with nothing local keeps the '
      'stream-URL way out on its error card', (tester) async {
    final repository = FakeRepository()
      ..directoryError = WaxDeckApiException(
        statusCode: 502,
        code: 'directory-unavailable',
        message: 'the station directory could not be reached',
      );
    await _pump(tester, repository, atOwnLocation: true, retryFailures: false);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchFilter('radio')),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.searchField),
      'nowhere',
    );
    await tester.pump(SearchQuery.debounce);
    await tester.pumpAndSettle();
    await tester.pump(const Duration(minutes: 1));

    // Retry is the card's one action, so its sentence says where the
    // other way out is; the technical line under it stays empty.
    final card = tester.widget<ErrorState>(find.byType(ErrorState));
    expect(
      card.message,
      'The station directory did not answer. Add a station by its stream '
      'URL in Radio.',
    );
    expect(card.detail, isNull);
    expect(find.byType(WaxBanner), findsNothing);
  });

  testWidgets('a silent podcast directory leaves the library half standing', (
    tester,
  ) async {
    // The library answered, and it holds what the listener already has.
    // Replacing that with an error page would lose the half that worked.
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        episodes: <SearchHit>[_hit('episode', 'Night Shift Ep. 4')],
      )
      ..podcastDirectoryError = WaxDeckApiException(
        statusCode: 502,
        code: 'directory-unavailable',
        message: 'the podcast directory could not be reached',
      );
    await _pump(
      tester,
      repository,
      initialQuery: 'night',
      retryFailures: false,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchFilter('podcasts')),
    );
    await tester.pumpAndSettle();

    expect(find.text('Night Shift Ep. 4'), findsOneWidget);
    expect(
      find.text(
        'Podcast directory unreachable. Subscribe by feed URL in Podcasts.',
      ),
      findsOneWidget,
    );
  });

  testWidgets('a silent podcast directory\'s Retry is busy while it retries', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        episodes: <SearchHit>[_hit('episode', 'Night Shift Ep. 4')],
      )
      ..podcastDirectoryError = WaxDeckApiException(
        statusCode: 502,
        code: 'directory-unavailable',
        message: 'the podcast directory could not be reached',
      );
    await _pump(tester, repository, initialQuery: 'night');
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchFilter('podcasts')),
    );
    await tester.pump();
    await tester.pump();
    // Every retry from here on waits, as on a directory that is gone.
    repository.podcastDirectoryGate = Completer<void>();
    await tester.pump(const Duration(seconds: 1));
    await tester.pump();

    final retry = find.descendant(
      of: find.byType(WaxBanner),
      matching: find.byType(WaxButton),
    );
    expect(retry, findsOneWidget);
    expect(tester.widget<WaxButton>(retry).busy, isTrue);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('a failed library search draws Try again busy while it retries', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..searchError = const WaxDeckApiException(
        code: 'internal',
        message: 'the catalog is busy',
      );
    // Mounted by hand rather than through _pump, whose settle would run
    // Riverpod's whole backoff down before the test could look.
    tester.view.physicalSize = const Size(800, 1400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await mountApp(
      tester,
      const SearchScreen(initialQuery: 'night'),
      container: appContainer(repo: repository),
    );
    await tester.pump(SearchQuery.debounce);
    await tester.pump();
    // The first read failed; every retry from here on waits.
    repository.searchGate = Completer<void>();
    await tester.pump(const Duration(seconds: 1));
    await tester.pump();

    final retry = find.widgetWithText(WaxButton, 'Try again');
    expect(retry, findsOneWidget);
    expect(tester.widget<WaxButton>(retry).busy, isTrue);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('a failed library search does not take the directory with it', (
    tester,
  ) async {
    // Two servers, two questions. The directory used to be read only
    // inside the library result's data branch, so a library search that
    // failed meant the directory half was never even asked for.
    final repository = FakeRepository()
      ..searchError = const WaxDeckApiException(
        code: 'internal',
        message: 'the catalog is busy',
      )
      ..podcastDirectoryEntries = <PodcastDirectoryEntry>[
        const PodcastDirectoryEntry(
          name: 'Nightjar Radio Hour',
          feedUrl: 'https://feeds.example/nightjar',
        ),
      ];
    await _pump(
      tester,
      repository,
      initialQuery: 'night',
      retryFailures: false,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchFilter('podcasts')),
    );
    await tester.pumpAndSettle();

    // The code's own sentence rather than the server's: nothing anybody
    // typed was refused. The title alone would pass on a revert, so the
    // server's line has to be gone as well.
    expect(find.text('Could not search'), findsOneWidget);
    expect(find.text('the catalog is busy'), findsNothing);
    expect(find.text('Nightjar Radio Hour'), findsOneWidget);
    expect(repository.podcastDirectoryQueries, <String>['night']);
  });

  test('forgetting a query matches it the way remembering does', () {
    // The list holds one casing of a query because remember dedups
    // case-insensitively, so forget has to mean that one. Every caller
    // today passes a string read off the list; a screen that forgot what
    // was typed rather than what was drawn would not.
    final container = appContainer(
      extra: [signedInAccountProvider.overrideWithValue('us-listener')],
    );
    final recents = container.read(recentSearchesProvider.notifier);

    recents.remember('Nightjar');
    recents.forget('  nightjar ');
    expect(container.read(recentSearchesProvider), isEmpty);
  });

  testWidgets('an episode hit\'s menu has no Open episode: its tap is that', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        episodes: <SearchHit>[
          _hit('episode', 'Night Shift', pid: 'tr-01JZXNIGHTSHIFT'),
        ],
      );
    await _pump(tester, repository, initialQuery: 'night');

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchHitMore('episodes', 0)),
    );
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(
        SemanticsIds.itemMenuSheet('tr-01JZXNIGHTSHIFT'),
      ),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuOpenEpisode),
      findsNothing,
    );
  });

  testWidgets('a pinnable hit offers the pin from its overflow, a track '
      'its own menu', (tester) async {
    // Artists, albums, and books pin; a track cannot (a kept set of
    // tracks is a playlist), and its hit carries no handle to a
    // container the way a listing row does - so its menu holds what a
    // bare pid supports: the mix, and the editor door.
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        artists: <SearchHit>[
          _hit('artist', 'Nightjar', pid: 'ar-01JZXNIGHTJAR'),
        ],
        tracks: <SearchHit>[_hit('track', 'Night Drive')],
      );
    await _pump(tester, repository, initialQuery: 'night');

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchHitMore('tracks', 0)),
    );
    await tester.pumpAndSettle();
    expect(find.text('Pin artist to Home'), findsNothing);
    expect(find.text('Go to album'), findsNothing);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuMix),
      findsOneWidget,
    );
    Navigator.of(
      tester.element(find.bySemanticsIdentifier(SemanticsIds.itemMenuMix)),
    ).pop();
    await tester.pumpAndSettle();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchHitMore('artists', 0)),
    );
    await tester.pumpAndSettle();

    expect(find.text('Pin artist to Home'), findsOneWidget);
    expect(find.text('Nightjar'), findsWidgets);
    expect(
      find.bySemanticsIdentifier(
        SemanticsIds.pinSheetTarget('ar-01JZXNIGHTJAR'),
      ),
      findsOneWidget,
    );
  });

  testWidgets("an author hit's pin sheet says author", (tester) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        authors: <SearchHit>[_hit('author', 'Night Writer', pid: 'ar-2')],
      );
    final container = await _pump(tester, repository, initialQuery: 'night');
    final more = find.bySemanticsIdentifier(
      SemanticsIds.searchHitMore('authors', 0),
    );

    await tester.tap(more);
    await tester.pumpAndSettle();
    expect(find.text('Pin author to Home'), findsOneWidget);
    expect(find.text('Pin to Home'), findsNothing);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.pinSheetTarget('ar-2')),
    );
    await tester.pumpAndSettle();
    expect(container.read(pinnedEntitiesProvider), contains('ar-2'));

    await tester.tap(more);
    await tester.pumpAndSettle();
    expect(find.text('Unpin author from Home'), findsOneWidget);
    expect(find.text('Unpin from Home'), findsNothing);
  });

  testWidgets("a show hit pins from its overflow", (tester) async {
    final repository = FakeRepository()
      ..searchResults['night'] = _results(
        podcasts: <SearchHit>[_hit('podcast', 'Night Shift', pid: 'pc-1')],
      );
    final container = await _pump(tester, repository, initialQuery: 'night');

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.searchHitMore('podcasts', 0)),
    );
    await tester.pumpAndSettle();
    expect(find.text('Pin podcast to Home'), findsOneWidget);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.pinSheetTarget('pc-1')),
    );
    await tester.pumpAndSettle();
    expect(container.read(pinnedEntitiesProvider), contains('pc-1'));
  });

  group('the top result', () {
    Finder topResult() =>
        find.bySemanticsIdentifier(SemanticsIds.searchTopResult);

    Finder topResultRow() => rowWithIdentifier(SemanticsIds.searchTopResult);

    /// Where a text sits down the screen.
    double at(WidgetTester tester, Finder finder) =>
        tester.getTopLeft(finder.first).dy;

    testWidgets('an artist named as the query leads the screen', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..searchResults['night'] = _results(
          artists: <SearchHit>[
            _hit('artist', 'Night', exact: true),
            _hit('artist', 'Nightjar'),
          ],
          tracks: <SearchHit>[_hit('track', 'Night Drive')],
        );
      await _pump(tester, repository, initialQuery: 'night');

      expect(find.text('Top result'), findsOneWidget);
      expect(topResult(), findsOneWidget);
      // Over the groups, and the group still lists it where it was: the
      // rows below keep their places.
      expect(find.text('Night'), findsNWidgets(2));
      expect(
        at(tester, find.text('Top result')),
        lessThan(at(tester, find.text('Night'))),
      );
      expect(
        at(tester, find.text('Night')),
        lessThan(at(tester, find.text('Artists'))),
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.searchHit('artists', 0)),
        findsOneWidget,
      );
    });

    testWidgets('an album leads when no artist is named as the query', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..searchResults['night'] = _results(
          artists: <SearchHit>[_hit('artist', 'Nightjar')],
          albums: <SearchHit>[
            _hit('album', 'Night', exact: true),
            _hit('album', 'Night Songs'),
          ],
        );
      await _pump(tester, repository, initialQuery: 'night');

      expect(topResult(), findsOneWidget);
      expect(find.text('Night'), findsNWidgets(2));
      expect(
        at(tester, find.text('Night')),
        lessThan(at(tester, find.text('Nightjar'))),
      );
    });

    testWidgets('the artist leads when the album is named too', (tester) async {
      final repository = FakeRepository()
        ..searchResults['night'] = _results(
          artists: <SearchHit>[_hit('artist', 'Night', exact: true)],
          albums: <SearchHit>[_hit('album', 'Night Album', exact: true)],
        );
      await _pump(tester, repository, initialQuery: 'night');

      // One top result, and it is the artist's: the album's title is only
      // in its own group.
      expect(topResult(), findsOneWidget);
      expect(find.text('Night'), findsNWidgets(2));
      expect(find.text('Night Album'), findsOneWidget);
    });

    testWidgets('no hit named as the query, no top result', (tester) async {
      final repository = FakeRepository()
        ..searchResults['night'] = _results(
          artists: <SearchHit>[_hit('artist', 'Nightjar')],
          tracks: <SearchHit>[_hit('track', 'Night Drive')],
        );
      await _pump(tester, repository, initialQuery: 'night');

      expect(topResult(), findsNothing);
      expect(find.text('Top result'), findsNothing);
      expect(find.text('Nightjar'), findsOneWidget);
    });

    testWidgets('a filter that hides its kind hides it', (tester) async {
      final repository = FakeRepository()
        ..searchResults['night'] = _results(
          artists: <SearchHit>[_hit('artist', 'Night', exact: true)],
          episodes: <SearchHit>[_hit('episode', 'Night Shift Ep. 4')],
        );
      await _pump(tester, repository, initialQuery: 'night');
      expect(topResult(), findsOneWidget);

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.searchFilter('podcasts')),
      );
      await tester.pumpAndSettle();

      expect(topResult(), findsNothing);
      expect(find.text('Night Shift Ep. 4'), findsOneWidget);
    });

    testWidgets('an author named as the query leads like an artist', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..searchResults['night'] = _results(
          authors: <SearchHit>[
            _hit('author', 'Night', pid: 'ar-01JZXNIGHT', exact: true),
          ],
          albums: <SearchHit>[_hit('album', 'Night Shift')],
        )
        ..facetItems['author 01JZXNIGHT'] = <ItemSummary>[
          const ItemSummary(
            pid: 'bk-1',
            mediaType: MediaType.audiobook,
            title: 'The Long Dark',
            artist: 'Night',
            durationMs: 3600000,
          ),
        ];
      await _pump(tester, repository, initialQuery: 'night');

      expect(find.text('Top result'), findsOneWidget);
      expect(topResult(), findsOneWidget);

      await tester.tap(topResultRow());
      await tester.pumpAndSettle();
      expect(find.byType(BookBucketScreen), findsOneWidget);
    });

    testWidgets('a show named as the query leads, and opens the show', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..searchResults['night'] = _results(
          podcasts: <SearchHit>[
            _hit('podcast', 'Night', pid: 'pc-1', exact: true),
          ],
          episodes: <SearchHit>[_hit('episode', 'Night Shift Ep. 4')],
        );
      await _pump(tester, repository, initialQuery: 'night');

      expect(find.text('Top result'), findsOneWidget);
      await tester.tap(topResultRow());
      await tester.pumpAndSettle();
      expect(tester.widget<ShowScreen>(find.byType(ShowScreen)).pid, 'pc-1');
    });

    testWidgets('it opens what its group row opens', (tester) async {
      final repository = FakeRepository()
        ..searchResults['night'] = _results(
          artists: <SearchHit>[
            _hit('artist', 'Night', pid: 'ar-01JZXNIGHT', exact: true),
          ],
        )
        ..facetItems['artist 01JZXNIGHT'] = <ItemSummary>[
          const ItemSummary(
            pid: 'tr-1',
            mediaType: MediaType.music,
            title: 'Gullwing',
            artist: 'Night',
            durationMs: 200000,
          ),
        ];
      await _pump(tester, repository, initialQuery: 'night');

      await tester.tap(topResultRow());
      await tester.pumpAndSettle();

      expect(find.byType(ArtistScreen), findsOneWidget);
      expect(find.text('Gullwing'), findsWidgets);
    });

    testWidgets('its overflow is its kind\'s', (tester) async {
      final repository = FakeRepository()
        ..searchResults['night'] = _results(
          artists: <SearchHit>[
            _hit('artist', 'Night', pid: 'ar-01JZXNIGHT', exact: true),
          ],
        );
      await _pump(tester, repository, initialQuery: 'night');

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.searchTopResultMore),
      );
      await tester.pumpAndSettle();

      expect(find.text('Pin artist to Home'), findsOneWidget);
    });
  });
}
