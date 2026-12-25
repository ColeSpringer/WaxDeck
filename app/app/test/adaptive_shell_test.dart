import 'dart:async';

import 'package:flutter/semantics.dart' show SemanticsNode;
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/admin/people_providers.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/books/book_dimension.dart';
import 'package:waxdeck/src/books/book_screen.dart';
import 'package:waxdeck/src/books/books_screen.dart';
import 'package:waxdeck/src/books/series_index_screen.dart';
import 'package:waxdeck/src/discovery/track_list_screen.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/music/listing_screen.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/music/music_hub_screen.dart';
import 'package:waxdeck/src/home/home_screen.dart';
import 'package:waxdeck/src/library/item_delete.dart';
import 'package:waxdeck/src/metadata/release_workbench.dart';
import 'package:waxdeck/src/music/album_screen.dart';
import 'package:waxdeck/src/player/deck_bar_host.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/player/player_screen.dart';
import 'package:waxdeck/src/podcasts/episode_screen.dart';
import 'package:waxdeck/src/podcasts/podcasts_screen.dart';
import 'package:waxdeck/src/podcasts/show_screen.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_screen.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/radio/radio_screen.dart';
import 'package:waxdeck/src/review/review_controller.dart';
import 'package:waxdeck/src/search/search_controller.dart';
import 'package:waxdeck/src/search/search_screen.dart';
import 'package:waxdeck/src/settings/settings_screen.dart';
import 'package:waxdeck/src/tools/tasks_screen.dart';
import 'package:waxdeck/src/uploads/uploads_screen.dart';
import 'package:waxdeck/src/shell/adaptive_shell.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/shell/side_panel.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'debug_prints.dart';
import 'fakes.dart';
import 'router_stack.dart';

const _showPid = 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01';
const _episodePid = 'tr-01JZX5N8QW3F4V9T2B7KDEP0001';
const _bookPid = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK01';

const _admin = WaxDeckUser(
  id: 'us-1',
  username: 'admin',
  roles: ['admin'],
  uploadEnabled: true,
);
const _listener = WaxDeckUser(id: 'us-2', username: 'sam', roles: ['user']);

/// Mounts the whole app at [size], which is what picks the chrome.
Future<ProviderContainer> _pumpShell(
  WidgetTester tester, {
  Size size = const Size(1000, 900),
  WaxDeckUser user = _admin,
  bool hasBooks = true,
  bool hasDownloads = true,
  bool podcastsOn = true,
  FakeRepository? server,
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final repo = (server ?? FakeRepository())
    ..sessionState = SessionState(authenticated: true, user: user)
    ..addSubscription(testShow(_showPid))
    // The show's episodes, so the drill-in assertions render a
    // screen rather than a not-found: a chrome test is about what
    // the chrome highlights, not about a failed fetch.
    ..episodesByShow[_showPid] = <EpisodeSummary>[testEpisode(_episodePid)]
    ..libraryItems.addAll(<ItemSummary>[
      if (hasBooks)
        testItem(
          _bookPid,
          mediaType: MediaType.audiobook,
          title: 'There And Back Again',
        ),
    ])
    ..books[_bookPid] = testBook(_bookPid)
    ..serverPodcasts = podcastsOn ? null : false;
  final container = appContainer(
    repo: repo,
    // Downloads is a native destination, and a widget test has no
    // manager unless it is given one.
    downloads: hasDownloads ? FakeDownloads() : null,
  );
  return pumpWholeApp(tester, container: container, disableAnimations: true);
}

/// A server holding [pending] entries in review, counting the stats
/// reads. [gate] holds each read until it completes, and [refusal]
/// fails it.
class _ReviewCountServer extends FakeRepository {
  _ReviewCountServer({this.pending = 0});

  int pending;
  int statsReads = 0;
  Completer<void>? gate;
  WaxDeckApiException? refusal;

  @override
  Future<ReviewStats> getReviewStats() async {
    statsReads++;
    await gate?.future;
    if (refusal case final refused?) throw refused;
    return ReviewStats(
      pending: pending,
      decided: 0,
      applied: 0,
      autoApplied: 0,
      reverted: 0,
      revertedAutoApplied: 0,
    );
  }
}

/// A destination below the domains, as the frame was handed it.
WaxDestination _secondary(WidgetTester tester, WaxNavTarget target) => tester
    .widget<WaxShellFrame>(find.byType(WaxShellFrame))
    .secondary
    .whereType<WaxNavLink>()
    .map((link) => link.destination)
    .firstWhere((d) => d.name == target.name);

/// The sidebar's row named [label], as a screen reader finds it.
SemanticsNode _sidebarRow(WidgetTester tester, String label) =>
    tester.getSemantics(
      find.descendant(
        of: find.byType(WaxSidebar),
        matching: find.bySemanticsLabel(label),
      ),
    );

WaxDestination _reviewEntry(WidgetTester tester) =>
    _secondary(tester, WaxNavTarget.review);

SemanticsNode _reviewRow(WidgetTester tester) =>
    _sidebarRow(tester, 'Review queue');

/// A server [waiting] people asked to join.
FakeRepository _waitingServer(int waiting) {
  final server = FakeRepository();
  for (var i = 0; i < waiting; i++) {
    server.fileJoinRequest('somebody$i');
  }
  return server;
}

/// A server with [tasks] tool tasks and [jobs] library jobs under way, and
/// [unread] notifications.
FakeRepository _busyServer({int tasks = 0, int jobs = 0, int unread = 0}) =>
    FakeRepository()
      ..activeTaskCount = ActiveTaskCount(toolTasks: tasks, jobs: jobs)
      ..inbox = <ServerNotification>[
        for (var i = 0; i < unread; i++)
          ServerNotification(
            id: 'nf-$i',
            event: 'feed-disabled',
            title: 'Feed',
            body: '',
            createdAt: DateTime.utc(2026, 10, 1),
            updatedAt: DateTime.utc(2026, 10, 1),
            count: 1,
          ),
      ];

/// Presses system back the way the platform does.
///
/// Through the navigation channel rather than `routerDelegate.popRoute()`:
/// the router's back-button dispatcher is consulted first, and the shell's
/// handler lives there, so calling the delegate directly would skip the
/// thing under test.
Future<void> _systemBack(WidgetTester tester) async {
  await tester.binding.defaultBinaryMessenger.handlePlatformMessage(
    'flutter/navigation',
    const JSONMethodCodec().encodeMethodCall(const MethodCall('popRoute')),
    (_) {},
  );
  await tester.pumpAndSettle();
}

/// Whether a system back press reached the platform, which is what
/// leaving the app looks like from inside a test: nothing in the app
/// answered the press, so the binding asked the platform to pop.
Future<bool> _systemBackLeftTheApp(WidgetTester tester) async {
  var left = false;
  final messenger = tester.binding.defaultBinaryMessenger;
  messenger.setMockMethodCallHandler(SystemChannels.platform, (call) async {
    if (call.method == 'SystemNavigator.pop') left = true;
    return null;
  });
  addTearDown(
    () => messenger.setMockMethodCallHandler(SystemChannels.platform, null),
  );
  await _systemBack(tester);
  return left;
}

/// Every location on the stack, the shells' pushes included: the
/// top-level matches stay one signed-in shell whatever is pushed into it,
/// and the reported URI leaves a push out.
List<String> _stack(GoRouter router) {
  List<String> walk(List<RouteMatchBase> matches) => <String>[
    for (final match in matches)
      if (match is ShellRouteMatch)
        ...walk(match.matches)
      else
        match.matchedLocation,
  ];
  return walk(router.routerDelegate.currentConfiguration.matches);
}

String _location(ProviderContainer container) => container
    .read(routerProvider)
    .routerDelegate
    .currentConfiguration
    .uri
    .toString();

Finder _nav(String name) => find
    .byWidgetPredicate(
      (widget) =>
          widget is Semantics &&
          widget.properties.identifier == SemanticsIds.navDestination(name),
    )
    .first;

/// The destination the chrome is showing as active.
String? _selected(WidgetTester tester) =>
    tester.widget<WaxShellFrame>(find.byType(WaxShellFrame)).selected;

Future<void> _tapNav(WidgetTester tester, String name) async {
  await tester.tap(_nav(name));
  await tester.pumpAndSettle();
}

FakeRepository _similarRepo(ProviderContainer container) =>
    container.read(repositoryProvider) as FakeRepository;

final _kelpLine = SimilarTracks(
  basis: MixBasis.sonic,
  items: [testItem('tr-B', title: 'Kelp Line')],
);

/// Plays a track, opens the player over the shell, and asks it for
/// similar tracks.
Future<void> _askForSimilar(
  WidgetTester tester,
  ProviderContainer container,
) async {
  container.read(nowPlayingProvider.notifier).play(
    [testItem('tr-A', title: 'Salt Harbour')],
    source: const QueueSource(
      kind: QueueSourceKind.single,
      label: 'Salt Harbour',
    ),
  );
  await tester.pumpAndSettle();
  container.read(routerProvider).push<void>(WaxRoute.nowPlaying);
  await tester.pumpAndSettle();
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playerDiscover));
  await tester.pumpAndSettle();
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.similarTracks));
  await tester.pumpAndSettle();
}

void main() {
  // Each width mounts the whole app, so they run as their own tests: two
  // apps in one body would tear the first down with its timers pending.
  for (final entry in <String, (Size, Type)>{
    'compact': (Size(400, 800), WaxNavBar),
    'medium': (Size(700, 900), WaxNavRail),
    'expanded': (Size(1000, 900), WaxSidebar),
    'wide': (Size(1400, 900), WaxSidebar),
  }.entries) {
    final (size, chrome) = entry.value;
    testWidgets('${entry.key} wears $chrome around the same screen', (
      tester,
    ) async {
      await _pumpShell(tester, size: size);
      expect(find.byType(chrome), findsOneWidget);
      expect(find.byType(HomeScreen), findsOneWidget);
    });
  }

  testWidgets('a destination puts itself in the address bar', (tester) async {
    // The deferred item this phase closes: tapping into a screen used to
    // leave the bar wherever the last `go` had left it.
    final container = await _pumpShell(tester);

    await _tapNav(tester, WaxNavTarget.podcasts.name);
    expect(_location(container), WaxRoute.podcasts);
    expect(find.byType(PodcastsScreen), findsOneWidget);

    await _tapNav(tester, WaxNavTarget.radio.name);
    expect(_location(container), WaxRoute.radio);
    expect(find.byType(RadioScreen), findsOneWidget);
  });

  testWidgets('an entity detail is its own location, under its index', (
    tester,
  ) async {
    final container = await _pumpShell(tester);
    final router = container.read(routerProvider);

    router.go(WaxRoute.show(_showPid));
    await tester.pumpAndSettle();

    expect(_location(container), WaxRoute.show(_showPid));
    expect(find.byType(ShowScreen), findsOneWidget);
    // The hub is built underneath, so back lands where a push would have.
    expect(router.canPop(), isTrue);
  });

  group('a domain with nothing behind it', () {
    Finder navFor(WaxNavTarget target) => find.byWidgetPredicate(
      (widget) =>
          widget is Semantics &&
          widget.properties.identifier ==
              SemanticsIds.navDestination(target.name),
    );

    testWidgets('an empty library keeps its Books tab', (tester) async {
      await _pumpShell(tester, hasBooks: false);
      expect(navFor(WaxNavTarget.books), findsWidgets);
      expect(navFor(WaxNavTarget.podcasts), findsWidgets);
      expect(navFor(WaxNavTarget.home), findsWidgets);
    });

    testWidgets('keeps its tab where the library has one', (tester) async {
      await _pumpShell(tester);
      expect(navFor(WaxNavTarget.books), findsWidgets);
    });

    testWidgets('podcasts loses its tab on a server that keeps none', (
      tester,
    ) async {
      // A server whose podcasts are turned off refuses every subscribe,
      // so the door to a domain that can only ever be empty goes.
      await _pumpShell(tester, podcastsOn: false);
      expect(navFor(WaxNavTarget.podcasts), findsNothing);
      expect(navFor(WaxNavTarget.books), findsWidgets);
    });

    // Two mounts in one body would tear the first app down with its
    // timers pending, which is why every width above is its own test.
    testWidgets('downloads is absent where this build keeps none', (
      tester,
    ) async {
      await _pumpShell(tester, hasDownloads: false);
      expect(navFor(WaxNavTarget.downloads), findsNothing);
    });

    testWidgets('downloads is offered where this build keeps some', (
      tester,
    ) async {
      await _pumpShell(tester);
      expect(navFor(WaxNavTarget.downloads), findsWidgets);
    });
  });

  testWidgets('every destination is exposed to assistive tech and the suite', (
    tester,
  ) async {
    // Not a formality. A routed content pane carries a ModalBarrier per
    // route, and a barrier blocks the semantics of everything painted
    // before it in its container, so the sidebar rendered and announced
    // nothing until the frame gave the pane a boundary of its own. The
    // chrome is where the suite steers from after the flip, so this is
    // the shape that has to hold.
    final semantics = tester.ensureSemantics();
    // Tall enough that the whole list is built: the sidebar scrolls, and
    // a lazily-built row that is off screen is not the thing under test.
    final container = await _pumpShell(tester, size: const Size(1000, 1400));
    // The indexes start closed away from what they hold, so their
    // children are not built until it is opened; every one of them has to
    // carry a handle once they are. Nothing else discloses: the
    // administrative rows are rows.
    await tester.tap(find.bySemanticsLabel('Expand Music'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsLabel('Expand Books'));
    await tester.pumpAndSettle();

    for (final target in WaxNavTarget.values) {
      expect(
        find.byWidgetPredicate(
          (widget) =>
              widget is Semantics &&
              widget.properties.identifier ==
                  SemanticsIds.navDestination(target.name),
        ),
        findsWidgets,
        reason: '${target.name} has no handle',
      );
    }
    expect(find.bySemanticsLabel('Main navigation'), findsOneWidget);
    expect(
      tester.getSemantics(
        find.descendant(
          of: find.byType(WaxSidebar),
          matching: find.bySemanticsLabel('Podcasts'),
        ),
      ),
      matchesSemantics(
        label: 'Podcasts',
        isButton: true,
        isEnabled: true,
        hasEnabledState: true,
        hasSelectedState: true,
        hasTapAction: true,
        isFocusable: true,
        hasFocusAction: true,
      ),
    );

    container.read(routerProvider).go(WaxRoute.podcasts);
    await tester.pumpAndSettle();
    expect(
      tester
          .getSemantics(
            find.descendant(
              of: find.byType(WaxSidebar),
              matching: find.bySemanticsLabel('Podcasts'),
            ),
          )
          .getSemanticsData()
          .toString(),
      contains('isSelected'),
    );
    semantics.dispose();
  });

  test('an index target goes where its dimension\'s index is', () {
    expect(
      <WaxNavTarget, (MusicDimension?, BookDimension?)>{
        for (final t in WaxNavTarget.values)
          if (t.musicIndex != null || t.bookIndex != null)
            t: (t.musicIndex, t.bookIndex),
      },
      <WaxNavTarget, (MusicDimension?, BookDimension?)>{
        WaxNavTarget.artists: (MusicDimension.artists, null),
        WaxNavTarget.albums: (MusicDimension.albums, null),
        WaxNavTarget.genres: (MusicDimension.genres, null),
        WaxNavTarget.years: (MusicDimension.years, null),
        WaxNavTarget.authors: (null, BookDimension.authors),
        WaxNavTarget.narrators: (null, BookDimension.narrators),
        WaxNavTarget.bookGenres: (null, BookDimension.genres),
      },
    );
    for (final t in WaxNavTarget.values) {
      if (t.musicIndex case final d?) {
        expect(t.location, WaxRoute.musicIndex(d), reason: t.name);
      }
      if (t.bookIndex case final d?) {
        expect(t.location, WaxRoute.bookIndex(d), reason: t.name);
      }
    }
  });

  testWidgets('the sidebar lists the books indexes under Books', (
    tester,
  ) async {
    final container = await _pumpShell(tester, size: const Size(1000, 1400));
    expect(WaxNavTarget.books.indexes, <WaxNavTarget>[
      WaxNavTarget.authors,
      WaxNavTarget.narrators,
      WaxNavTarget.bookGenres,
      WaxNavTarget.series,
    ]);
    expect(WaxNavTarget.music.indexes, <WaxNavTarget>[
      WaxNavTarget.artists,
      WaxNavTarget.albums,
      WaxNavTarget.tracks,
      WaxNavTarget.genres,
      WaxNavTarget.years,
      WaxNavTarget.playlists,
    ]);
    await tester.tap(find.bySemanticsLabel('Expand Books'));
    await tester.pumpAndSettle();

    Finder row(String label) => find.descendant(
      of: find.byType(WaxSidebar),
      matching: find.text(label),
    );
    final books = tester.getTopLeft(row('Books')).dy;
    final radio = tester.getTopLeft(row('Radio')).dy;
    for (final label in <String>['Authors', 'Narrators', 'Series']) {
      final at = tester.getTopLeft(row(label)).dy;
      expect(at, greaterThan(books), reason: '$label sits under Books');
      expect(at, lessThan(radio), reason: '$label sits under Books');
    }

    await _tapNav(tester, WaxNavTarget.authors.name);
    expect(
      container
          .read(routerProvider)
          .routerDelegate
          .currentConfiguration
          .uri
          .path,
      WaxRoute.bookIndex(BookDimension.authors),
    );
    await _tapNav(tester, WaxNavTarget.narrators.name);
    expect(
      container
          .read(routerProvider)
          .routerDelegate
          .currentConfiguration
          .uri
          .path,
      WaxRoute.bookIndex(BookDimension.narrators),
    );
    await _tapNav(tester, WaxNavTarget.bookGenres.name);
    expect(
      container
          .read(routerProvider)
          .routerDelegate
          .currentConfiguration
          .uri
          .path,
      WaxRoute.bookIndex(BookDimension.genres),
    );
    await _tapNav(tester, WaxNavTarget.series.name);
    expect(
      container
          .read(routerProvider)
          .routerDelegate
          .currentConfiguration
          .uri
          .path,
      WaxRoute.bookSeriesIndex,
    );
  });

  testWidgets('the sidebar rows move with the section that opens', (
    tester,
  ) async {
    // Music's indexes close and Books' open in the same slots, so an
    // unkeyed row would keep the identifier of the row it replaced.
    final container = await _pumpShell(tester, size: const Size(1000, 1400));
    final router = container.read(routerProvider);
    router.go(WaxRoute.music);
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.navDestination('genres')),
      findsOneWidget,
    );
    router.go(WaxRoute.books);
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.navDestination('bookGenres')),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.navDestination('genres')),
      findsNothing,
    );
    router.go(WaxRoute.music);
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.navDestination('genres')),
      findsOneWidget,
    );
  });

  testWidgets('an author page lights Authors', (tester) async {
    final container = await _pumpShell(tester);
    container
        .read(routerProvider)
        .go(WaxRoute.bookBucket(BookDimension.authors, 'ar-1'));
    await tester.pumpAndSettle();
    expect(_selected(tester), WaxNavTarget.authors.name);
  });

  testWidgets('a drilled-in screen keeps its domain highlighted', (
    tester,
  ) async {
    // The chrome reads the matched location, so it stays truthful when
    // navigation happens somewhere other than the chrome itself.
    final container = await _pumpShell(tester);

    container.read(routerProvider).go(WaxRoute.show(_showPid));
    await tester.pumpAndSettle();
    expect(_selected(tester), WaxNavTarget.podcasts.name);

    container.read(routerProvider).go(WaxRoute.book(_bookPid));
    await tester.pumpAndSettle();
    expect(_selected(tester), WaxNavTarget.books.name);

    // A console section lights the console's own row: the chrome has one
    // entry for the whole of it, and the section list inside it says
    // which one is open.
    container.read(routerProvider).go(WaxRoute.trash);
    await tester.pumpAndSettle();
    expect(_selected(tester), WaxNavTarget.admin.name);

    // The show-less episode location, which a search hit opens because a
    // hit carries no show, cannot sit under `/podcasts`, so nothing but
    // home claims it by prefix. The branch on screen is what settles it;
    // lighting Home here would have the chrome contradict the router.
    // (The canonical location has the show in the path and is claimed by
    // prefix like any other drill-in.)
    container.read(routerProvider).go(WaxRoute.episode(_episodePid));
    await tester.pumpAndSettle();
    expect(_selected(tester), WaxNavTarget.podcasts.name);
  });

  testWidgets('a domain keeps the stack it had while another is showing', (
    tester,
  ) async {
    // The whole point of a branch per domain: leaving podcasts mid-drill
    // and coming back lands on the show again, not on the hub.
    final container = await _pumpShell(tester);
    final router = container.read(routerProvider);

    router.go(WaxRoute.show(_showPid));
    await tester.pumpAndSettle();
    await _tapNav(tester, WaxNavTarget.home.name);
    expect(find.byType(HomeScreen), findsOneWidget);

    await _tapNav(tester, WaxNavTarget.podcasts.name);
    expect(find.byType(ShowScreen), findsOneWidget);
    expect(_location(container), WaxRoute.show(_showPid));
  });

  testWidgets('tapping the domain you are on returns to its root', (
    tester,
  ) async {
    final container = await _pumpShell(tester);
    container.read(routerProvider).go(WaxRoute.show(_showPid));
    await tester.pumpAndSettle();

    await _tapNav(tester, WaxNavTarget.podcasts.name);

    expect(find.byType(PodcastsScreen), findsOneWidget);
    expect(_location(container), WaxRoute.podcasts);
  });

  testWidgets('settings never becomes what the home tab restores', (
    tester,
  ) async {
    // Everything that is not a domain shares one branch for exactly this
    // reason: a secondary destination must not be pinned to a tab.
    final container = await _pumpShell(tester);

    await _tapNav(tester, WaxNavTarget.settings.name);
    expect(find.byType(SettingsScreen), findsOneWidget);
    expect(_location(container), WaxRoute.settings);

    await _tapNav(tester, WaxNavTarget.home.name);
    expect(find.byType(HomeScreen), findsOneWidget);
    expect(find.byType(SettingsScreen), findsNothing);
  });

  testWidgets('a pushed excursion keeps the stack it came from', (
    tester,
  ) async {
    // A book is declared under the audiobooks hub, so `go` from anywhere
    // else rebuilds that ancestry and takes the stack with it - here, a
    // drilled genre three levels into the music branch. Pushing is what
    // makes the excursion an excursion.
    final container = await _pumpShell(tester);
    final router = container.read(routerProvider);

    router.go(WaxRoute.musicBucket(MusicDimension.genres, 'jazz'));
    await tester.pumpAndSettle();
    expect(find.byType(MusicListingScreen), findsOneWidget);

    router.push<void>(WaxRoute.book(_bookPid));
    await tester.pumpAndSettle();
    expect(find.byType(BookScreen), findsOneWidget);

    router.pop();
    await tester.pumpAndSettle();
    expect(
      find.byType(MusicListingScreen),
      findsOneWidget,
      reason: 'the excursion has to come back where it started',
    );
  });

  testWidgets('a destination of its own reached from a snackbar returns '
      'where it started', (tester) async {
    // `/tasks` has a place in the chrome, so it is gone to, not pushed:
    // a push would file it inside whichever tab is on screen. The way
    // back is the shell's own memory of where the visitor stood.
    final container = await _pumpShell(tester);
    final router = container.read(routerProvider);

    router.go(WaxRoute.podcasts);
    await tester.pumpAndSettle();
    router.go(WaxRoute.tasks);
    await tester.pumpAndSettle();
    expect(find.byType(TasksScreen), findsOneWidget);

    await _systemBack(tester);
    expect(find.byType(PodcastsScreen), findsOneWidget);
    expect(_location(container), WaxRoute.podcasts);
  });

  testWidgets('a destination of its own opened from a domain is never what '
      'that domain tab restores', (tester) async {
    final container = await _pumpShell(tester);
    final router = container.read(routerProvider);

    router.go(WaxRoute.music);
    await tester.pumpAndSettle();
    router.go(WaxRoute.tasks);
    await tester.pumpAndSettle();
    expect(find.byType(TasksScreen), findsOneWidget);

    await _tapNav(tester, WaxNavTarget.home.name);
    await _tapNav(tester, WaxNavTarget.music.name);

    expect(find.byType(MusicHubScreen), findsOneWidget);
    expect(find.byType(TasksScreen), findsNothing);
    expect(_location(container), WaxRoute.music);
    expect(_selected(tester), WaxNavTarget.music.name);
    expect(_stack(router), isNot(contains(WaxRoute.tasks)));
  });

  testWidgets('the acquire snackbar opens Tasks without filing it under the '
      'tab it was raised on', (tester) async {
    final container = await _pumpShell(tester);
    final router = container.read(routerProvider);
    router.go(WaxRoute.music);
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.musicAdd));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.addFromUrl));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.acquireUrl),
      'https://tube.example/watch?v=neon-meridian',
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.acquireSubmit));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.acquireTasks));
    await tester.pumpAndSettle();
    expect(find.byType(TasksScreen), findsOneWidget);

    await _tapNav(tester, WaxNavTarget.home.name);
    await _tapNav(tester, WaxNavTarget.music.name);

    expect(find.byType(MusicHubScreen), findsOneWidget);
    expect(find.byType(TasksScreen), findsNothing);
    expect(_location(container), WaxRoute.music);
    expect(_selected(tester), WaxNavTarget.music.name);
    expect(_stack(router), isNot(contains(WaxRoute.tasks)));
  });

  testWidgets('the uploads list opened from the add sheet is not what its '
      'tab restores', (tester) async {
    final container = await _pumpShell(tester);
    final router = container.read(routerProvider);
    router.go(WaxRoute.music);
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.musicAdd));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.addUploadSessions),
    );
    await tester.pumpAndSettle();
    expect(find.byType(UploadsScreen), findsOneWidget);
    expect(pushesOn(router), 0);

    await _tapNav(tester, WaxNavTarget.home.name);
    await _tapNav(tester, WaxNavTarget.music.name);

    expect(find.byType(MusicHubScreen), findsOneWidget);
    expect(_location(container), WaxRoute.music);
  });

  testWidgets('the doors between uploads and the review entry go, not '
      'push', (tester) async {
    final container = await _pumpShell(tester);
    final router = container.read(routerProvider);
    final repo = _similarRepo(container);
    repo.uploadsById['up-2'] = testUpload(
      'up-2',
      state: 'staged',
      reviewEntryId: 'rv-9',
    );
    repo.reviewEntryDetails['rv-9'] = ReviewEntryDetail(
      id: 'rv-9',
      kind: 'import',
      status: 'pending',
      mediaType: MediaType.music,
      origin: 'upload',
      title: 'Neon Meridian',
      artist: 'The Cardinal Waves',
      trackCount: 1,
      createdAt: DateTime.utc(2026, 8, 1),
      candidates: const [],
    );
    router.go(WaxRoute.uploads);
    await tester.pumpAndSettle();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.uploadReview('up-2')),
    );
    await tester.pumpAndSettle();
    expect(_location(container), WaxRoute.reviewEntry('rv-9'));
    expect(pushesOn(router), 0);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewOpenUploads),
    );
    await tester.pumpAndSettle();
    expect(_location(container), WaxRoute.uploads);
    expect(find.byType(UploadsScreen), findsOneWidget);
    expect(pushesOn(router), 0);
  });

  testWidgets('the tab a pushed excursion lights goes to its root', (
    tester,
  ) async {
    // A book opened from Music lights Books while the Music branch is the
    // one on screen. Tapping the lit tab is "the tab I am on", so it goes
    // to Books' root rather than restoring the drill-in Books held.
    final container = await _pumpShell(tester);
    final router = container.read(routerProvider);

    router.go(WaxRoute.bookSeriesIndex);
    await tester.pumpAndSettle();
    expect(find.byType(BookSeriesIndexScreen), findsOneWidget);
    router.go(WaxRoute.music);
    await tester.pumpAndSettle();
    router.push<void>(WaxRoute.book(_bookPid));
    await tester.pumpAndSettle();
    expect(find.byType(BookScreen), findsOneWidget);
    expect(_selected(tester), WaxNavTarget.books.name);

    await _tapNav(tester, WaxNavTarget.books.name);

    expect(find.byType(BooksScreen), findsOneWidget);
    expect(find.byType(BookScreen), findsNothing);
    expect(_location(container), WaxRoute.books);
  });

  testWidgets('the hub drawn lit for an index excursion goes to its root', (
    tester,
  ) async {
    // An artist page lights Artists, and the tab bar draws that as the
    // Music tab (a hub stands for its indexes there). The visitor sees
    // Music lit while standing on Home's pushed page, so tapping it is
    // "the tab I am on", not a request for the page Music last held.
    final container = await _pumpShell(tester, size: const Size(400, 800));
    final router = container.read(routerProvider);

    router.go(WaxRoute.musicIndex(MusicDimension.albums));
    await tester.pumpAndSettle();
    router.go(WaxRoute.home);
    await tester.pumpAndSettle();
    router.push<void>(
      WaxRoute.musicBucket(
        MusicDimension.artists,
        'ar-01JZX5N8QW3F4V9T2B7KDART01',
      ),
    );
    await tester.pumpAndSettle();
    expect(_selected(tester), WaxNavTarget.artists.name);

    await _tapNav(tester, WaxNavTarget.music.name);

    expect(find.byType(MusicHubScreen), findsOneWidget);
    expect(_location(container), WaxRoute.music);
    expect(
      _stack(router),
      isNot(contains(WaxRoute.musicIndex(MusicDimension.albums))),
    );
  });

  group('a tab brings its stack back without the pages another tab '
      'lights on top', () {
    final albumA = WaxRoute.musicBucket(MusicDimension.albums, 'al-A');
    final albumB = WaxRoute.musicBucket(MusicDimension.albums, 'al-B');

    testWidgets('Home after an album opened from it and left sideways', (
      tester,
    ) async {
      // A pinned album opened from Home is filed in Home's branch, and a
      // sidebar tap leaves it there. Home then answers with Home.
      final container = await _pumpShell(tester);
      final router = container.read(routerProvider);
      expect(find.byType(HomeScreen), findsOneWidget);

      router.push<void>(albumA);
      await tester.pumpAndSettle();
      expect(find.byType(AlbumScreen), findsOneWidget);
      await _tapNav(tester, WaxNavTarget.albums.name);
      router.go(albumB);
      await tester.pumpAndSettle();

      await _tapNav(tester, WaxNavTarget.home.name);

      expect(find.byType(HomeScreen), findsOneWidget);
      expect(find.byType(AlbumScreen), findsNothing);
      expect(_location(container), WaxRoute.home);
      expect(_selected(tester), WaxNavTarget.home.name);
      expect(_stack(router), isNot(contains(albumA)));
    });

    testWidgets('Home after an album opened from it, its editor opened over '
        'it and left sideways', (tester) async {
      // The editor lights Home, but it was opened from the album, which is
      // Music's: Home drops both.
      final container = await _pumpShell(tester);
      final router = container.read(routerProvider);

      router.push<void>(albumA);
      await tester.pumpAndSettle();
      unawaited(router.push<void>(WaxRoute.metadata('al-A')));
      await tester.pumpAndSettle();
      expect(find.byType(ReleaseWorkbench), findsOneWidget);
      await _tapNav(tester, WaxNavTarget.music.name);

      await _tapNav(tester, WaxNavTarget.home.name);

      expect(find.byType(HomeScreen), findsOneWidget);
      expect(find.byType(ReleaseWorkbench), findsNothing);
      expect(find.byType(AlbumScreen), findsNothing);
      expect(_location(container), WaxRoute.home);
      expect(_selected(tester), WaxNavTarget.home.name);
      expect(_stack(router), isNot(contains(albumA)));
    });

    testWidgets('Home after an album opened from it, its editor opened over '
        'it and left from the full player over it', (tester) async {
      final container = await _pumpShell(tester);
      final router = container.read(routerProvider);
      container.read(nowPlayingProvider.notifier).play(
        [testItem('tr-A', title: 'Salt Harbour')],
        source: const QueueSource(
          kind: QueueSourceKind.single,
          label: 'Salt Harbour',
        ),
      );
      await tester.pumpAndSettle();

      router.push<void>(albumA);
      await tester.pumpAndSettle();
      unawaited(router.push<void>(WaxRoute.metadata('al-A')));
      await tester.pumpAndSettle();
      router.push<void>(WaxRoute.nowPlaying);
      await tester.pumpAndSettle();
      router.go(WaxRoute.music);
      await tester.pumpAndSettle();

      await _tapNav(tester, WaxNavTarget.home.name);

      expect(find.byType(HomeScreen), findsOneWidget);
      expect(find.byType(ReleaseWorkbench), findsNothing);
      expect(find.byType(AlbumScreen), findsNothing);
      expect(find.byType(PlayerScreen), findsNothing);
      expect(_location(container), WaxRoute.home);
    });

    testWidgets('Home after an album opened from it and left from the full '
        'player over it', (tester) async {
      // The player lies beside the shell, so it neither keeps the album
      // nor is what Home brings back.
      final container = await _pumpShell(tester);
      final router = container.read(routerProvider);
      container.read(nowPlayingProvider.notifier).play(
        [testItem('tr-A', title: 'Salt Harbour')],
        source: const QueueSource(
          kind: QueueSourceKind.single,
          label: 'Salt Harbour',
        ),
      );
      await tester.pumpAndSettle();

      router.push<void>(albumA);
      await tester.pumpAndSettle();
      router.push<void>(WaxRoute.nowPlaying);
      await tester.pumpAndSettle();
      expect(find.byType(PlayerScreen), findsOneWidget);
      router.go(WaxRoute.music);
      await tester.pumpAndSettle();

      await _tapNav(tester, WaxNavTarget.home.name);

      expect(find.byType(HomeScreen), findsOneWidget);
      expect(find.byType(AlbumScreen), findsNothing);
      expect(find.byType(PlayerScreen), findsNothing);
      expect(_location(container), WaxRoute.home);
    });

    testWidgets('Music keeps its album and loses the book pushed over it', (
      tester,
    ) async {
      final container = await _pumpShell(tester);
      final router = container.read(routerProvider);

      router.go(albumA);
      await tester.pumpAndSettle();
      router.push<void>(WaxRoute.book(_bookPid));
      await tester.pumpAndSettle();
      expect(find.byType(BookScreen), findsOneWidget);
      await _tapNav(tester, WaxNavTarget.radio.name);

      await _tapNav(tester, WaxNavTarget.music.name);

      expect(find.byType(AlbumScreen), findsOneWidget);
      expect(find.byType(BookScreen), findsNothing);
      expect(_location(container), albumA);
      expect(_selected(tester), WaxNavTarget.albums.name);
    });

    testWidgets('Books after an album opened over its hub', (tester) async {
      final container = await _pumpShell(tester);
      final router = container.read(routerProvider);

      router.go(WaxRoute.books);
      await tester.pumpAndSettle();
      router.push<void>(albumA);
      await tester.pumpAndSettle();
      expect(find.byType(AlbumScreen), findsOneWidget);
      await _tapNav(tester, WaxNavTarget.radio.name);

      await _tapNav(tester, WaxNavTarget.books.name);

      expect(find.byType(BooksScreen), findsOneWidget);
      expect(find.byType(AlbumScreen), findsNothing);
      expect(_location(container), WaxRoute.books);
      expect(_selected(tester), WaxNavTarget.books.name);
    });

    testWidgets('system back climbs to Home, not to the album opened '
        'from it', (tester) async {
      final container = await _pumpShell(tester, size: const Size(400, 800));
      final router = container.read(routerProvider);

      router.push<void>(albumA);
      await tester.pumpAndSettle();
      expect(find.byType(AlbumScreen), findsOneWidget);
      await _tapNav(tester, WaxNavTarget.music.name);
      expect(find.byType(MusicHubScreen), findsOneWidget);

      await _systemBack(tester);

      expect(find.byType(HomeScreen), findsOneWidget);
      expect(find.byType(AlbumScreen), findsNothing);
      expect(_location(container), WaxRoute.home);
      expect(_stack(router), isNot(contains(albumA)));
    });

    testWidgets('system back climbs to Home, not to the album or the editor '
        'opened over it', (tester) async {
      final container = await _pumpShell(tester, size: const Size(400, 800));
      final router = container.read(routerProvider);

      router.push<void>(albumA);
      await tester.pumpAndSettle();
      unawaited(router.push<void>(WaxRoute.metadata('al-A')));
      await tester.pumpAndSettle();
      expect(find.byType(ReleaseWorkbench), findsOneWidget);
      await _tapNav(tester, WaxNavTarget.music.name);
      expect(find.byType(MusicHubScreen), findsOneWidget);

      await _systemBack(tester);

      expect(find.byType(HomeScreen), findsOneWidget);
      expect(find.byType(ReleaseWorkbench), findsNothing);
      expect(find.byType(AlbumScreen), findsNothing);
      expect(_location(container), WaxRoute.home);
      expect(_stack(router), isNot(contains(albumA)));
    });

    testWidgets('Home after an episode opened from its card, left by '
        'Podcasts', (tester) async {
      // The show-less episode lights no tab by its path, but Podcasts'
      // branch declares it, so it is Podcasts' page and Home drops it.
      final container = await _pumpShell(tester);
      final router = container.read(routerProvider);
      expect(find.byType(HomeScreen), findsOneWidget);
      // As a podcast card on Home opens it.
      unawaited(router.push<void>(WaxRoute.episode(_episodePid)));
      await tester.pumpAndSettle();
      expect(find.byType(EpisodeScreen), findsOneWidget);
      await _tapNav(tester, WaxNavTarget.podcasts.name);
      expect(find.byType(PodcastsScreen), findsOneWidget);

      await _tapNav(tester, WaxNavTarget.home.name);

      expect(find.byType(HomeScreen), findsOneWidget);
      expect(find.byType(EpisodeScreen), findsNothing);
      expect(_location(container), WaxRoute.home);
    });

    testWidgets('system back climbs to Home, not to the episode opened '
        'from it', (tester) async {
      final container = await _pumpShell(tester, size: const Size(400, 800));
      final router = container.read(routerProvider);

      unawaited(router.push<void>(WaxRoute.episode(_episodePid)));
      await tester.pumpAndSettle();
      expect(find.byType(EpisodeScreen), findsOneWidget);
      await _tapNav(tester, WaxNavTarget.music.name);
      expect(find.byType(MusicHubScreen), findsOneWidget);

      await _systemBack(tester);

      expect(find.byType(HomeScreen), findsOneWidget);
      expect(find.byType(EpisodeScreen), findsNothing);
      expect(_location(container), WaxRoute.home);
    });
  });

  testWidgets('compact reaches settings through the account menu', (
    tester,
  ) async {
    // A phone's tab bar holds the domains and nothing else, and the
    // screens' own navigation rows are gone, so this is the whole route
    // to the secondary destinations there.
    final container = await _pumpShell(tester, size: const Size(400, 800));

    await tester.tap(find.bySemanticsLabel('Account'));
    await tester.pumpAndSettle();
    expect(find.text('admin'), findsOneWidget, reason: 'who is signed in');

    await tester.tap(find.text('App settings'));
    await tester.pumpAndSettle();

    expect(find.byType(SettingsScreen), findsOneWidget);
    expect(_location(container), WaxRoute.settings);
  });

  testWidgets('the account menu signs out', (tester) async {
    final container = await _pumpShell(tester, size: const Size(400, 800));

    await tester.tap(find.bySemanticsLabel('Account'));
    await tester.pumpAndSettle();
    // An administrator's menu is longer than a phone, so the last row is
    // scrolled to rather than tapped where it is not.
    await tester.ensureVisible(find.text('Sign out'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Sign out'));
    await tester.pumpAndSettle();

    expect(
      container.read(authControllerProvider).value?.authenticated,
      isFalse,
    );
    // Nothing unwinds the stack by hand: dropping the session moves the
    // redirect, and the whole signed-in shell goes with it.
    expect(_location(container), WaxRoute.login);
  });

  testWidgets('the administrative rows are hidden from an account without', (
    tester,
  ) async {
    // They were folded into one Curation group, which meant one row to
    // hide; they are rows of their own now, so each carries its own gate
    // and this is what says so.
    await _pumpShell(tester, user: _listener);

    expect(find.text('Review queue'), findsNothing);
    expect(find.text('Tasks'), findsNothing);
    expect(find.text('Admin console'), findsNothing);
    expect(find.text('App settings'), findsOneWidget);
    expect(find.text('Notifications'), findsOneWidget);
  });

  testWidgets('the sidebar closes with the lower entries in a fixed order', (
    tester,
  ) async {
    // The rail's More menu and the phone's account menu read the same
    // list, so one pin on what the frame is handed and one on what the
    // sidebar draws covers all three.
    await _pumpShell(tester, size: const Size(1000, 1400));
    const labels = <String>[
      'App settings',
      'Notifications',
      'Downloads',
      'Review queue',
      'Tasks',
      'Admin console',
      'Listening stats',
    ];

    final handed = tester
        .widget<WaxShellFrame>(find.byType(WaxShellFrame))
        .secondary
        .whereType<WaxNavLink>()
        .map((link) => link.destination.label)
        .toList();
    expect(handed, labels);

    final tops = <double>[
      for (final label in labels)
        tester
            .getTopLeft(
              find.descendant(
                of: find.byType(WaxSidebar),
                matching: find.text(label),
              ),
            )
            .dy,
    ];
    expect(tops, orderedEquals(<double>[...tops]..sort()));
  });

  group('the review queue counts on its destination', () {
    testWidgets('three waiting reads 3, with the destination', (tester) async {
      final semantics = tester.ensureSemantics();
      await _pumpShell(tester, server: _ReviewCountServer(pending: 3));

      expect(_reviewEntry(tester).badge, '3');
      expect(
        find.descendant(of: find.byType(WaxSidebar), matching: find.text('3')),
        findsOneWidget,
      );
      // One node: the count rides the row's own, after its name.
      final row = _reviewRow(tester);
      expect(row.label, 'Review queue');
      expect(row.value, '3 waiting');
      semantics.dispose();
    });

    testWidgets('nothing waiting draws and says nothing', (tester) async {
      final semantics = tester.ensureSemantics();
      final server = _ReviewCountServer();
      await _pumpShell(tester, server: server);

      expect(server.statsReads, greaterThan(0));
      expect(_reviewEntry(tester).badge, isNull);
      expect(_reviewRow(tester).value, isEmpty);
      semantics.dispose();
    });

    testWidgets('past 99 the badge reads 99+ and the count is spoken whole', (
      tester,
    ) async {
      final semantics = tester.ensureSemantics();
      await _pumpShell(tester, server: _ReviewCountServer(pending: 120));

      expect(_reviewEntry(tester).badge, '99+');
      expect(
        find.descendant(
          of: find.byType(WaxSidebar),
          matching: find.text('99+'),
        ),
        findsOneWidget,
      );
      expect(_reviewRow(tester).value, '120 waiting');
      semantics.dispose();
    });

    testWidgets('an account that cannot see the queue never reads the stats', (
      tester,
    ) async {
      final server = _ReviewCountServer(pending: 3);
      await _pumpShell(tester, user: _listener, server: server);

      expect(find.text('Review queue'), findsNothing);
      expect(find.text('3'), findsNothing);
      expect(server.statsReads, 0);
    });

    testWidgets('the badge follows the count when it is read again', (
      tester,
    ) async {
      final server = _ReviewCountServer(pending: 3);
      final container = await _pumpShell(tester, server: server);
      expect(_reviewEntry(tester).badge, '3');

      server.pending = 1;
      container.invalidate(pendingReviewCountProvider);
      await tester.pumpAndSettle();
      expect(_reviewEntry(tester).badge, '1');

      server.pending = 0;
      container.invalidate(pendingReviewCountProvider);
      await tester.pumpAndSettle();
      expect(_reviewEntry(tester).badge, isNull);
    });

    testWidgets('a count still loading or refused draws nothing', (
      tester,
    ) async {
      final gate = Completer<void>();
      final server = _ReviewCountServer(pending: 3)..gate = gate;
      final container = await _pumpShell(tester, server: server);
      expect(_reviewEntry(tester).badge, isNull, reason: 'still loading');

      gate.complete();
      await tester.pumpAndSettle();
      expect(_reviewEntry(tester).badge, '3');

      // A refused read drops the count it had rather than standing on it.
      server.refusal = const WaxDeckApiException(
        code: 'internal',
        message: 'restarting',
        statusCode: 500,
      );
      container.invalidate(pendingReviewCountProvider);
      await tester.pumpAndSettle();
      expect(_reviewEntry(tester).badge, isNull, reason: 'refused');
    });

    testWidgets('compact: the account control wears a dot, its row the count', (
      tester,
    ) async {
      final semantics = tester.ensureSemantics();
      await _pumpShell(
        tester,
        size: const Size(400, 800),
        server: _ReviewCountServer(pending: 3),
      );

      final account = tester.getSemantics(find.bySemanticsLabel('Account'));
      expect(account.value, 'Something waiting');

      await tester.tap(find.bySemanticsLabel('Account'));
      await tester.pumpAndSettle();
      await tester.ensureVisible(find.text('Review queue'));
      await tester.pumpAndSettle();
      expect(find.text('3'), findsOneWidget);
      // The menu item's node, which a screen reader reads merged.
      final row = tester
          .getSemantics(find.bySemanticsLabel('Review queue'))
          .getSemanticsData();
      expect(row.label, 'Review queue');
      expect(row.value, '3 waiting');
      semantics.dispose();
    });

    testWidgets('compact: no dot while nothing waits', (tester) async {
      final semantics = tester.ensureSemantics();
      await _pumpShell(
        tester,
        size: const Size(400, 800),
        server: _ReviewCountServer(),
      );

      expect(
        tester.getSemantics(find.bySemanticsLabel('Account')).value,
        isEmpty,
      );
      semantics.dispose();
    });

    testWidgets("the rail's overflow wears the dot", (tester) async {
      final semantics = tester.ensureSemantics();
      await _pumpShell(
        tester,
        size: const Size(700, 900),
        server: _ReviewCountServer(pending: 3),
      );

      expect(
        tester.getSemantics(find.bySemanticsLabel('More')).value,
        'Something waiting',
      );
      // The rail's account menu lists no destination, so it has none.
      expect(
        tester.getSemantics(find.bySemanticsLabel('Account')).value,
        isEmpty,
      );
      semantics.dispose();
    });
  });

  group('the sidebar counts who waits to join beside Admin', () {
    testWidgets('two read 2, and say what they are', (tester) async {
      final semantics = tester.ensureSemantics();
      final container = await _pumpShell(tester, server: _waitingServer(2));

      final entry = _secondary(tester, WaxNavTarget.admin);
      expect(entry.badge, '2');
      expect(entry.badgeWaits, isTrue);
      expect(_sidebarRow(tester, 'Admin console').value, '2 waiting to join');

      final repo = container.read(repositoryProvider) as FakeRepository;
      repo.joinRequestsById.clear();
      container.invalidate(waitingPeopleProvider);
      await tester.pumpAndSettle();
      expect(_secondary(tester, WaxNavTarget.admin).badge, isNull);
      semantics.dispose();
    });

    testWidgets('a menu that hides the row wears the dot', (tester) async {
      final semantics = tester.ensureSemantics();
      await _pumpShell(
        tester,
        size: const Size(400, 800),
        server: _waitingServer(1),
      );
      expect(
        tester.getSemantics(find.bySemanticsLabel('Account')).value,
        'Something waiting',
      );
      semantics.dispose();
    });

    testWidgets('an account that is no administrator never asks', (
      tester,
    ) async {
      final server = _waitingServer(1)
        ..listError = const WaxDeckApiException(
          code: 'forbidden',
          message: 'not an administrator',
          statusCode: 403,
        );
      final container = await _pumpShell(
        tester,
        user: _listener,
        server: server,
      );
      expect(container.exists(waitingPeopleProvider), isFalse);
    });
  });

  group('the sidebar counts active tasks and unread notifications', () {
    testWidgets('tool tasks and library jobs read as one count beside Tasks', (
      tester,
    ) async {
      final semantics = tester.ensureSemantics();
      await _pumpShell(tester, server: _busyServer(tasks: 2, jobs: 1));

      expect(_secondary(tester, WaxNavTarget.tasks).badge, '3');
      expect(
        find.descendant(of: find.byType(WaxSidebar), matching: find.text('3')),
        findsOneWidget,
      );
      final row = _sidebarRow(tester, 'Tasks');
      expect(row.value, '3 active');
      semantics.dispose();
    });

    testWidgets('unread notifications read beside Notifications', (
      tester,
    ) async {
      final semantics = tester.ensureSemantics();
      await _pumpShell(tester, server: _busyServer(unread: 2));

      expect(_secondary(tester, WaxNavTarget.notifications).badge, '2');
      expect(
        find.descendant(of: find.byType(WaxSidebar), matching: find.text('2')),
        findsOneWidget,
      );
      expect(_sidebarRow(tester, 'Notifications').value, '2 unread');
      semantics.dispose();
    });

    testWidgets('nothing under way and nothing unread draws nothing', (
      tester,
    ) async {
      final semantics = tester.ensureSemantics();
      final server = _busyServer();
      await _pumpShell(tester, server: server);

      expect(server.activeTaskCountReads, greaterThan(0));
      expect(_secondary(tester, WaxNavTarget.tasks).badge, isNull);
      expect(_secondary(tester, WaxNavTarget.notifications).badge, isNull);
      expect(_sidebarRow(tester, 'Tasks').value, isEmpty);
      expect(_sidebarRow(tester, 'Notifications').value, isEmpty);
      semantics.dispose();
    });

    testWidgets('an account without the Tasks row never reads the count', (
      tester,
    ) async {
      final server = _busyServer(tasks: 2);
      await _pumpShell(tester, user: _listener, server: server);

      expect(find.text('Tasks'), findsNothing);
      expect(server.activeTaskCountReads, 0);
    });

    // A scan under way is nobody's to answer, so it is a count and no dot.
    for (final (what, server, label, spoken, waiting) in [
      (
        'an active task leaves the account control as it is',
        () => _busyServer(tasks: 2),
        'Tasks',
        '2 active',
        '',
      ),
      (
        'an unread notification dots the account control',
        () => _busyServer(unread: 1),
        'Notifications',
        '1 unread',
        'Something waiting',
      ),
      (
        'an unread notification beside a task dots the account control',
        () => _busyServer(tasks: 2, unread: 1),
        'Tasks',
        '2 active',
        'Something waiting',
      ),
    ]) {
      testWidgets('compact: $what, its row the count', (tester) async {
        final semantics = tester.ensureSemantics();
        await _pumpShell(tester, size: const Size(400, 800), server: server());

        expect(
          tester.getSemantics(find.bySemanticsLabel('Account')).value,
          waiting,
        );

        await tester.tap(find.bySemanticsLabel('Account'));
        await tester.pumpAndSettle();
        await tester.ensureVisible(find.text(label));
        await tester.pumpAndSettle();
        final row = tester
            .getSemantics(find.bySemanticsLabel(label))
            .getSemanticsData();
        expect(row.value, spoken);
        semantics.dispose();
      });
    }

    testWidgets("a running task leaves the rail's overflow with no dot", (
      tester,
    ) async {
      final semantics = tester.ensureSemantics();
      await _pumpShell(
        tester,
        size: const Size(700, 900),
        server: _busyServer(tasks: 2),
      );
      expect(tester.getSemantics(find.bySemanticsLabel('More')).value, isEmpty);
      semantics.dispose();
    });
  });

  testWidgets('a console location lights the console row', (tester) async {
    final container = await _pumpShell(tester, size: const Size(1000, 1400));
    container.read(routerProvider).go(WaxRoute.trash);
    await tester.pumpAndSettle();

    // Arriving by URL must never hide where you are, and there is no
    // disclosure to open on the way any more: the row is simply there,
    // and lit.
    expect(
      find.descendant(
        of: find.byType(WaxSidebar),
        matching: find.text('Admin console'),
      ),
      findsOneWidget,
    );
    expect(
      tester.widget<WaxShellFrame>(find.byType(WaxShellFrame)).selected,
      WaxNavTarget.admin.name,
    );
  });

  testWidgets('the player covers the chrome and back closes it', (
    tester,
  ) async {
    final container = await _pumpShell(tester);
    final router = container.read(routerProvider);

    router.push<void>(WaxRoute.nowPlaying);
    await tester.pumpAndSettle();

    expect(find.byType(PlayerScreen), findsOneWidget);
    expect(find.byType(WaxSidebar), findsNothing, reason: 'it is an overlay');

    await router.routerDelegate.popRoute();
    await tester.pumpAndSettle();
    expect(find.byType(PlayerScreen), findsNothing);
    expect(find.byType(WaxSidebar), findsOneWidget);
  });

  testWidgets('similar tracks leaves the player for a list in the shell', (
    tester,
  ) async {
    // The list lives in the shell and the player is an overlay over it,
    // so pushing one from the other built a second shell whose navigator
    // keys the first still held.
    final container = await _pumpShell(tester);
    final router = container.read(routerProvider);
    _similarRepo(container).similarTracksResult = _kelpLine;

    await _askForSimilar(tester, container);

    expect(tester.takeException(), isNull);
    expect(find.byType(PlayerScreen), findsNothing);
    expect(find.byType(TrackListScreen), findsOneWidget);
    expect(find.text('Kelp Line'), findsOneWidget);
    expect(find.byType(WaxSidebar), findsOneWidget);

    // And the list is an excursion from where the player was opened.
    await router.routerDelegate.popRoute();
    await tester.pumpAndSettle();
    expect(find.byType(TrackListScreen), findsNothing);
    expect(find.byType(HomeScreen), findsOneWidget);

    container.read(queueControllerProvider.notifier).clear();
    await tester.pump(const Duration(seconds: 1));
  });

  testWidgets('similar tracks found once the queue was opened over the '
      'player are offered there, and land past every overlay', (tester) async {
    // The queue opened over the player is a place the visitor went to: the
    // list is offered there rather than pushed past it. Taken, the offer
    // reads the overlays up at that moment, so it lands in the shell past
    // both, with no second shell.
    final container = await _pumpShell(tester);
    final gate = Completer<void>();
    _similarRepo(container)
      ..similarTracksResult = _kelpLine
      ..similarTracksGate = gate;

    await _askForSimilar(tester, container);
    expect(find.byType(PlayerScreen), findsOneWidget);
    container.read(routerProvider).push<void>(WaxRoute.queue);
    await tester.pumpAndSettle();
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(find.byType(QueueScreen), findsOneWidget, reason: 'it stays');
    expect(find.byType(TrackListScreen), findsNothing);
    final ready = AppLocalizationsEn().discoverySimilarReady('Salt Harbour');
    expect(find.text(ready), findsOneWidget, reason: 'offered');

    await tester.tap(
      find.descendant(
        of: find.byType(WaxMessageBar),
        matching: find.text(AppLocalizationsEn().commonOpen),
      ),
    );
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(find.byType(PlayerScreen), findsNothing);
    expect(find.byType(QueueScreen), findsNothing);
    expect(find.byType(TrackListScreen), findsOneWidget);
    expect(find.byType(WaxSidebar), findsOneWidget);

    container.read(queueControllerProvider.notifier).clear();
    await tester.pump(const Duration(seconds: 1));
  });

  testWidgets('a similar tracks failure is told on the player', (tester) async {
    await captureDebugPrints(() async {
      final container = await _pumpShell(tester);
      _similarRepo(container).discoveryError = const WaxDeckApiException(
        code: 'transport',
        message: 'network unreachable',
      );

      await _askForSimilar(tester, container);

      expect(find.byType(PlayerScreen), findsOneWidget);
      expect(find.byType(WaxMessageBar), findsOneWidget);
      expect(find.byType(TrackListScreen), findsNothing);

      container.read(queueControllerProvider.notifier).clear();
      await tester.pump(const Duration(seconds: 1));
    });
  });

  testWidgets('playback keeps its slot across every destination', (
    tester,
  ) async {
    // The deck bar is the shell's, not a screen's: it sits outside the
    // branch navigators, so walking between domains never unmounts it
    // and playback never loses its one home.
    final container = await _pumpShell(tester);
    container.read(nowPlayingProvider.notifier).play(
      [testItem('tr-A', title: 'Salt Harbour')],
      source: const QueueSource(
        kind: QueueSourceKind.single,
        label: 'Salt Harbour',
      ),
    );
    await tester.pump();
    await tester.pump();

    final frame = tester.widget<WaxShellFrame>(find.byType(WaxShellFrame));
    expect(frame.bottom, isA<DeckBarHost>());
    expect(find.text('Salt Harbour'), findsOneWidget);

    await _tapNav(tester, WaxNavTarget.radio.name);
    expect(find.text('Salt Harbour'), findsOneWidget);

    container.read(queueControllerProvider.notifier).clear();
    // Long enough for the queue's own save debounce and Connect's report
    // settle to fire: both are the app's, and the test outlives them.
    await tester.pump(const Duration(seconds: 1));
  });

  testWidgets('the deck bar slot is empty while there is nothing to draw', (
    tester,
  ) async {
    // The frame gives the window's bottom inset to whatever stands at the
    // foot, so an empty slot must say so rather than draw nothing.
    WaxShellFrame frame() =>
        tester.widget<WaxShellFrame>(find.byType(WaxShellFrame));
    final container = await _pumpShell(tester);
    expect(frame().bottom, isNull);

    container.read(nowPlayingProvider.notifier).play(
      [testItem('tr-A', title: 'Salt Harbour')],
      source: const QueueSource(
        kind: QueueSourceKind.single,
        label: 'Salt Harbour',
      ),
    );
    await tester.pump();
    await tester.pump();
    expect(frame().bottom, isA<DeckBarHost>());

    container.read(queueControllerProvider.notifier).clear();
    await tester.pump(const Duration(seconds: 1));
    expect(frame().bottom, isNull);
  });

  testWidgets('a replacing play verb says nothing and keeps the queue', (
    tester,
  ) async {
    // The toast is gone: replacing the queue is what every play verb
    // does, and the audio changing says so. What it announced is not -
    // the displaced queue is still kept, and session history is where it
    // is offered back.
    final container = await _pumpShell(tester);
    final playback = container.read(nowPlayingProvider.notifier);
    const source = QueueSource(
      kind: QueueSourceKind.single,
      label: 'Salt Harbour',
    );

    playback.play([testItem('tr-A', title: 'Salt Harbour')], source: source);
    await tester.pump();
    await tester.pump();
    playback.play([testItem('tr-B', title: 'Kelp Line')], source: source);
    await tester.pump();
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 750));

    expect(find.text('Replaced what was playing'), findsNothing);
    expect(container.read(queueControllerProvider).currentPid, 'tr-B');

    // The displacement is still there to take back, which is the half
    // that had to survive removing the offer.
    playback.undoReplace();
    await tester.pump();
    await tester.pump();
    expect(container.read(queueControllerProvider).currentPid, 'tr-A');

    container.read(queueControllerProvider.notifier).clear();
    await tester.pump(const Duration(seconds: 1));
  });

  testWidgets('a replacing play verb does not eat another surface\'s toast', (
    tester,
  ) async {
    // One bar serves the whole app, so hiding unconditionally would take
    // down an error nobody has read.
    final container = await _pumpShell(tester);
    container.read(shellMessengerProvider).answer('Could not save');
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 750));

    final playback = container.read(nowPlayingProvider.notifier);
    const source = QueueSource(
      kind: QueueSourceKind.single,
      label: 'Salt Harbour',
    );
    playback.play([testItem('tr-A', title: 'Salt Harbour')], source: source);
    await tester.pump();
    await tester.pump();
    playback.play([testItem('tr-B', title: 'Kelp Line')], source: source);
    await tester.pump();
    await tester.pump();

    expect(find.text('Could not save'), findsOneWidget);

    container.read(queueControllerProvider.notifier).clear();
    await tester.pump(const Duration(seconds: 1));
  });

  testWidgets('the panel takes its slot only once something opens it', (
    tester,
  ) async {
    final container = await _pumpShell(tester, size: const Size(1400, 900));
    expect(
      tester.widget<WaxShellFrame>(find.byType(WaxShellFrame)).panel,
      isNull,
      reason: 'an empty panel is a stripe of surface with a close button',
    );

    container.read(sidePanelProvider.notifier).toggle(WaxPanel.queue);
    await tester.pumpAndSettle();

    expect(find.byType(WaxSidePanel), findsOneWidget);
    // Shell state, so it survives the destination that was showing when
    // it opened.
    await _tapNav(tester, WaxNavTarget.radio.name);
    expect(find.byType(WaxSidePanel), findsOneWidget);

    await tester.tap(find.bySemanticsLabel('Close panel'));
    await tester.pumpAndSettle();
    expect(find.byType(WaxSidePanel), findsNothing);
  });

  testWidgets('back steps from a domain to home once, then leaves', (
    tester,
  ) async {
    await _pumpShell(tester, size: const Size(400, 800));

    await _tapNav(tester, WaxNavTarget.radio.name);
    await _systemBack(tester);
    expect(find.byType(HomeScreen), findsOneWidget);

    // Home's own root has nothing behind it, so the press falls through
    // to the platform and the app closes.
    //
    // Asserted through the platform channel rather than by calling the
    // delegate, and that is the whole value of this line: the delegate
    // never consults the back-button dispatcher, so it cannot see the
    // shell's own handler at all. Driven that way, the step to Home
    // above recorded itself as somewhere to come back to, the next
    // press spent that record returning to Radio, and back alternated
    // between two tabs forever without ever reaching the platform - and
    // a test that skips the dispatcher passes throughout.
    expect(await _systemBackLeftTheApp(tester), isTrue);
  });

  testWidgets('back returns to a tab that was tapped while already on it', (
    tester,
  ) async {
    // Tapping the tab you are showing, at its root, navigates to where
    // the router already is: nothing rebuilds, so nothing consumes the
    // mark that tap left behind. Left set, it was spent on the *next*
    // move instead - which then went unrecorded, and back skipped past
    // the spot that move actually left.
    final container = await _pumpShell(tester, size: const Size(400, 800));

    await _tapNav(tester, WaxNavTarget.radio.name);
    await _tapNav(tester, WaxNavTarget.radio.name);
    expect(_location(container), WaxRoute.radio);

    container.read(routerProvider).go(WaxRoute.search);
    await tester.pumpAndSettle();
    expect(find.byType(SearchScreen), findsOneWidget);

    await _systemBack(tester);
    expect(find.byType(RadioScreen), findsOneWidget);
    expect(_location(container), WaxRoute.radio);
  });

  testWidgets('back inside one branch keeps the query it left with', (
    tester,
  ) async {
    // The shell is handed the matched path, which carries no query, so a
    // step back inside a branch used to `go` to the bare location - and
    // search is in the same branch as playlists, so returning to it
    // landed on an empty screen with the results gone.
    final container = await _pumpShell(tester, size: const Size(400, 800));
    final router = container.read(routerProvider);

    router.go('${WaxRoute.search}?${WaxRoute.searchParam}=jazz');
    await tester.pumpAndSettle();
    router.go(WaxRoute.playlists);
    await tester.pumpAndSettle();

    await _systemBack(tester);
    expect(find.byType(SearchScreen), findsOneWidget);
    expect(
      _location(container),
      '${WaxRoute.search}?${WaxRoute.searchParam}=jazz',
    );
  });

  testWidgets('back from a drill-in gone to from home returns home, then '
      'leaves', (tester) async {
    final container = await _pumpShell(tester);

    container.read(routerProvider).go(WaxRoute.show(_showPid));
    await tester.pumpAndSettle();

    await _systemBack(tester);
    expect(find.byType(HomeScreen), findsOneWidget);
    expect(_location(container), WaxRoute.home);
    expect(await _systemBackLeftTheApp(tester), isTrue);
  });

  testWidgets('back from a cold link to a drill-in climbs out and never '
      'returns to it', (tester) async {
    tester.platformDispatcher.defaultRouteNameTestValue = WaxRoute.show(
      _showPid,
    );
    addTearDown(tester.platformDispatcher.clearDefaultRouteNameTestValue);
    final container = await _pumpShell(tester, size: const Size(400, 800));
    expect(find.byType(ShowScreen), findsOneWidget);

    await _systemBack(tester);
    expect(find.byType(PodcastsScreen), findsOneWidget);
    expect(_location(container), WaxRoute.podcasts);

    await _systemBack(tester);
    expect(find.byType(HomeScreen), findsOneWidget);
    expect(find.byType(ShowScreen), findsNothing);

    expect(await _systemBackLeftTheApp(tester), isTrue);
    expect(find.byType(ShowScreen), findsNothing);
  });

  testWidgets('back from a show opened on a tapped tab returns to the hub, '
      'then climbs out', (tester) async {
    final container = await _pumpShell(tester, size: const Size(400, 800));

    await _tapNav(tester, WaxNavTarget.podcasts.name);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcast(_showPid)),
    );
    await tester.pumpAndSettle();
    expect(find.byType(ShowScreen), findsOneWidget);

    await _systemBack(tester);
    expect(find.byType(PodcastsScreen), findsOneWidget);
    expect(_location(container), WaxRoute.podcasts);

    await _systemBack(tester);
    expect(find.byType(HomeScreen), findsOneWidget);
    expect(find.byType(ShowScreen), findsNothing);

    expect(await _systemBackLeftTheApp(tester), isTrue);
    expect(find.byType(ShowScreen), findsNothing);
  });

  testWidgets('back at home leaves while another domain is drilled in', (
    tester,
  ) async {
    // go_router wraps every branch navigator in a PopScope that refuses
    // while its branch holds a drill-in, mounted or not, so the router
    // answered this press itself and the app stayed open.
    final container = await _pumpShell(tester, size: const Size(400, 800));
    container.read(routerProvider).go(WaxRoute.show(_showPid));
    await tester.pumpAndSettle();
    await _tapNav(tester, WaxNavTarget.home.name);
    expect(find.byType(HomeScreen), findsOneWidget);

    expect(await _systemBackLeftTheApp(tester), isTrue);
  });

  testWidgets('back closes a dialog before it steps back', (tester) async {
    final container = await _pumpShell(tester);
    final router = container.read(routerProvider);
    router.go(WaxRoute.tasks);
    await tester.pumpAndSettle();
    router.go(WaxRoute.show(_showPid));
    await tester.pumpAndSettle();

    unawaited(
      showDialog<void>(
        context: tester.element(find.byType(ShowScreen)),
        builder: (context) => const AlertDialog(content: Text('Unsubscribe?')),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('Unsubscribe?'), findsOneWidget);

    await _systemBack(tester);
    expect(find.text('Unsubscribe?'), findsNothing);
    expect(find.byType(ShowScreen), findsOneWidget);
    expect(_location(container), WaxRoute.show(_showPid));

    await _systemBack(tester);
    expect(find.byType(TasksScreen), findsOneWidget);
    expect(_location(container), WaxRoute.tasks);
  });

  testWidgets('back with the player up collapses it and nothing else', (
    tester,
  ) async {
    final container = await _pumpShell(tester);
    final router = container.read(routerProvider);
    router.go(WaxRoute.show(_showPid));
    await tester.pumpAndSettle();
    router.push<void>(WaxRoute.nowPlaying);
    await tester.pumpAndSettle();
    expect(find.byType(PlayerScreen), findsOneWidget);

    await _systemBack(tester);

    expect(find.byType(PlayerScreen), findsNothing);
    expect(find.byType(ShowScreen), findsOneWidget);
    expect(_location(container), WaxRoute.show(_showPid));
  });

  testWidgets('back after three tab taps steps home once and then leaves', (
    tester,
  ) async {
    await _pumpShell(tester, size: const Size(400, 800));
    await _tapNav(tester, WaxNavTarget.radio.name);
    await _tapNav(tester, WaxNavTarget.music.name);
    await _tapNav(tester, WaxNavTarget.podcasts.name);

    await _systemBack(tester);
    expect(find.byType(HomeScreen), findsOneWidget);
    expect(await _systemBackLeftTheApp(tester), isTrue);
  });

  testWidgets('a book deleted once the visitor has moved on is not brought '
      'back by system back climbing home', (tester) async {
    // Pushed over Home, which keeps it in that tab when the visitor taps
    // Radio while the server holds the delete.
    final container = await _pumpShell(tester, size: const Size(400, 800));
    final router = container.read(routerProvider);
    final gate = Completer<void>();
    _similarRepo(container).deleteItemsGate = gate;
    unawaited(router.push<void>(WaxRoute.book(_bookPid)));
    await tester.pumpAndSettle();
    unawaited(
      confirmDeleteItem(
        tester.element(find.byType(BookScreen)),
        pid: _bookPid,
        onDeleted: router.leave,
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.itemDeleteConfirm),
    );
    await tester.pumpAndSettle();
    await _tapNav(tester, WaxNavTarget.radio.name);

    gate.complete();
    await tester.pumpAndSettle();
    expect(find.byType(RadioScreen), findsOneWidget);

    await _systemBack(tester);

    expect(find.byType(BookScreen), findsNothing);
    expect(find.byType(HomeScreen), findsOneWidget);
  });

  group('after a delete on a page a tab tap restored', () {
    /// An episode pushed over its hub, which the tab taps away from and
    /// back to (the push comes back with the tap's mark), then deleted
    /// the way the player's menu asks for it.
    Future<ProviderContainer> deleted(WidgetTester tester) async {
      final container = await _pumpShell(tester, size: const Size(400, 800));
      final router = container.read(routerProvider);
      await _tapNav(tester, WaxNavTarget.podcasts.name);
      unawaited(router.push<void>(WaxRoute.episode(_episodePid)));
      await tester.pumpAndSettle();
      await _tapNav(tester, WaxNavTarget.radio.name);
      await _tapNav(tester, WaxNavTarget.podcasts.name);
      expect(find.byType(EpisodeScreen), findsOneWidget);

      unawaited(
        confirmDeleteItem(
          tester.element(find.byType(EpisodeScreen)),
          pid: _episodePid,
          onDeleted: router.leave,
        ),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.itemDeleteConfirm),
      );
      await tester.pumpAndSettle();
      expect(find.byType(PodcastsScreen), findsOneWidget);
      expect(find.byType(EpisodeScreen), findsNothing);
      return container;
    }

    testWidgets('system back climbs out to home, then leaves', (tester) async {
      await deleted(tester);

      await _systemBack(tester);

      expect(find.byType(HomeScreen), findsOneWidget);
      expect(await _systemBackLeftTheApp(tester), isTrue);
    });

    testWidgets('the arrow from the hub goes to the other tab', (tester) async {
      final container = await deleted(tester);

      tester.element(find.byType(WaxScaffold).last).back();
      await tester.pumpAndSettle();

      expect(find.byType(RadioScreen), findsOneWidget);
      expect(_location(container), WaxRoute.radio);
    });
  });

  testWidgets('leaving reports a refusal the way the binding does', (
    tester,
  ) async {
    await _pumpShell(tester, size: const Size(400, 800));
    final messenger = tester.binding.defaultBinaryMessenger;
    messenger.setMockMethodCallHandler(SystemChannels.platform, (call) async {
      if (call.method == 'SystemNavigator.pop') {
        throw PlatformException(code: 'refused');
      }
      return null;
    });
    addTearDown(
      () => messenger.setMockMethodCallHandler(SystemChannels.platform, null),
    );

    await _systemBack(tester);

    expect(tester.takeException(), isA<PlatformException>());
  });

  testWidgets('back steps to home from a domain that had been drilled into', (
    tester,
  ) async {
    // The state a `PopScope` on the shell page never sees: once a branch
    // has held two pages and stepped back to one, `popRoute`'s walk halts
    // before reaching that scope, so the press used to leave the app from
    // a domain root instead of stepping to Home.
    final container = await _pumpShell(tester, size: const Size(400, 800));
    final router = container.read(routerProvider);

    await _tapNav(tester, WaxNavTarget.podcasts.name);
    router.go(WaxRoute.show(_showPid));
    await tester.pumpAndSettle();
    await _tapNav(tester, WaxNavTarget.podcasts.name);
    expect(_location(container), WaxRoute.podcasts);
    expect(router.canPop(), isFalse, reason: 'the branch is back at its root');

    await _systemBack(tester);

    expect(find.byType(HomeScreen), findsOneWidget);
    expect(_location(container), WaxRoute.home);
  });

  group('leaving search', () {
    testWidgets(
      'goes back to the domain it was opened over, drill-in and all',
      (tester) async {
        // The whole point of recording a branch index rather than a
        // location: the show is a pushed-under drill-in the branch's own
        // navigator is still holding, and `goBranch` hands it back. A
        // recorded location could only have rebuilt the hub.
        final container = await _pumpShell(tester);
        final router = container.read(routerProvider);

        router.go(WaxRoute.show(_showPid));
        await tester.pumpAndSettle();
        expect(find.byType(ShowScreen), findsOneWidget);

        router.go(WaxRoute.search);
        await tester.pumpAndSettle();
        expect(find.byType(SearchScreen), findsOneWidget);

        await tester.tap(find.bySemanticsLabel('Back'));
        await tester.pumpAndSettle();

        expect(find.byType(ShowScreen), findsOneWidget);
        expect(_location(container), WaxRoute.show(_showPid));
      },
    );

    testWidgets('uses the location for a hop inside the shared branch', (
      tester,
    ) async {
      // Playlists and search share the last branch, so the index alone
      // says nothing about which of them to go back to.
      final container = await _pumpShell(tester);
      final router = container.read(routerProvider);

      router.go(WaxRoute.playlists);
      await tester.pumpAndSettle();
      router.go(WaxRoute.search);
      await tester.pumpAndSettle();

      await tester.tap(find.bySemanticsLabel('Back'));
      await tester.pumpAndSettle();

      expect(_location(container), WaxRoute.playlists);
      expect(find.byType(SearchScreen), findsNothing);
    });

    testWidgets('falls to home when the link went straight there', (
      tester,
    ) async {
      final container = await _pumpShell(tester);

      container.read(routerProvider).go(WaxRoute.search);
      await tester.pumpAndSettle();

      await tester.tap(find.bySemanticsLabel('Back'));
      await tester.pumpAndSettle();

      expect(find.byType(HomeScreen), findsOneWidget);
      expect(_location(container), WaxRoute.home);
    });

    testWidgets('answers the system back the same way', (tester) async {
      final container = await _pumpShell(tester, size: const Size(400, 800));
      final router = container.read(routerProvider);

      await _tapNav(tester, WaxNavTarget.radio.name);
      router.go(WaxRoute.search);
      await tester.pumpAndSettle();

      await _systemBack(tester);

      expect(find.byType(RadioScreen), findsOneWidget);
      expect(_location(container), WaxRoute.radio);

      // And the rung after it is the convention as it was: a domain tab
      // steps to home once, then the press leaves the app.
      await _systemBack(tester);
      expect(find.byType(HomeScreen), findsOneWidget);
      expect(await router.routerDelegate.popRoute(), isFalse);
    });
  });

  group('the sidebar search field', () {
    testWidgets('is live, and the only field on the search screen', (
      tester,
    ) async {
      final container = await _pumpShell(tester, size: const Size(1000, 900));

      // One field, in the chrome, before anything has been searched: the
      // header used to be a launcher that opened a screen with a second
      // field in it, so the click landed somewhere the typing did not.
      final field = find.bySemanticsIdentifier(SemanticsIds.searchField);
      expect(field, findsOne);
      expect(_location(container), WaxRoute.home);

      // Submitting is what opens the screen, and the caret stays put
      // because the field is in the shell frame rather than in the route.
      await tester.enterText(field, 'night');
      await tester.testTextInput.receiveAction(TextInputAction.search);
      await tester.pumpAndSettle();
      expect(_location(container), startsWith(WaxRoute.search));
      expect(
        tester.widget<TextField>(find.byType(TextField)).focusNode?.hasFocus,
        isTrue,
      );

      // And from there it is live: typing over it swaps the results
      // underneath without another navigation.
      await tester.enterText(field, 'nightjar');
      await tester.pump(SearchQuery.debounce);
      await tester.pumpAndSettle();

      // Still one field: the screen brings none of its own.
      expect(find.bySemanticsIdentifier(SemanticsIds.searchField), findsOne);
      expect(container.read(searchQueryProvider), 'nightjar');
    });

    testWidgets('typing carries nobody anywhere', (tester) async {
      // The report this answers: clicking the field on Radio and typing
      // took the dial off screen mid-word. Focus used to navigate and so
      // did the first keystroke, so a caret landing in the header was
      // enough to leave whatever was being read.
      final container = await _pumpShell(tester, size: const Size(1000, 900));
      final router = container.read(routerProvider);
      router.go(WaxRoute.radio);
      await tester.pumpAndSettle();
      final stack = _stack(router);
      final field = find.bySemanticsIdentifier(SemanticsIds.searchField);

      await tester.tap(field);
      await tester.pumpAndSettle();
      expect(_location(container), WaxRoute.radio, reason: 'focus alone');

      for (final prefix in <String>['n', 'ni', 'nig', 'nigh', 'night']) {
        await tester.enterText(field, prefix);
        await tester.pump(SearchQuery.debounce);
      }
      await tester.pumpAndSettle();

      expect(_location(container), WaxRoute.radio);
      expect(_stack(router), stack, reason: 'nothing pushed either');
      // The query is still written, which is what keeps the field and
      // the provider in step: a provider that stopped hearing keystrokes
      // off search would leave text here that nothing could clear, since
      // arriving at a bare `/search` submits the empty query it already
      // holds and no listener fires on a value that did not change.
      expect(container.read(searchQueryProvider), 'night');
      expect(
        tester.widget<TextField>(find.byType(TextField)).controller?.text,
        'night',
      );
    });

    testWidgets('a bare arrival clears what was typed and not submitted', (
      tester,
    ) async {
      final container = await _pumpShell(tester, size: const Size(1000, 900));
      final field = find.bySemanticsIdentifier(SemanticsIds.searchField);
      await tester.enterText(field, 'night');
      await tester.pump(SearchQuery.debounce);
      await tester.pumpAndSettle();

      // The app-bar control and the palette both open a bare `/search`,
      // whose query is empty. The screen answers that, so the field has
      // to say it too - it read "night" over a nothing-typed screen
      // while the provider was left out of the keystrokes.
      container.read(routerProvider).go(WaxRoute.search);
      await tester.pumpAndSettle();

      expect(container.read(searchQueryProvider), isEmpty);
      expect(
        tester.widget<TextField>(find.byType(TextField)).controller?.text,
        isEmpty,
      );
    });

    testWidgets('a submit from elsewhere is answered under All', (
      tester,
    ) async {
      // The screen resets the chip on every arrival, but in a post-frame
      // callback - a frame later than the submit that carries the query.
      // Without the reset here the query is published under whichever
      // chip the last search ended on: a library query asking the
      // station directory, and never remembered as a recent.
      final container = await _pumpShell(tester, size: const Size(1000, 900));
      container.read(searchScopeProvider.notifier).select(SearchScope.radio);
      container.read(routerProvider).go(WaxRoute.radio);
      await tester.pumpAndSettle();

      final field = find.bySemanticsIdentifier(SemanticsIds.searchField);
      await tester.enterText(field, 'nightjar');
      await tester.testTextInput.receiveAction(TextInputAction.search);
      await tester.pumpAndSettle();

      expect(container.read(searchScopeProvider), SearchScope.all);
      expect(container.read(recentSearchesProvider), contains('nightjar'));
    });

    testWidgets('navigates once, however many characters are typed', (
      tester,
    ) async {
      final container = await _pumpShell(tester, size: const Size(1000, 900));
      final router = container.read(routerProvider);
      final field = find.bySemanticsIdentifier(SemanticsIds.searchField);
      await tester.enterText(field, 'n');
      await tester.testTextInput.receiveAction(TextInputAction.search);
      await tester.pumpAndSettle();
      final stack = _stack(router);
      // How the router is asked to move while typing. The screen writes
      // its settled query with `swap`, a `replace` that adds no history
      // entry; a `go` or a push would, and the location alone cannot tell
      // them apart.
      final navigations = <NavigatingType>[];
      void record() {
        final state = router.routeInformationProvider.value.state;
        if (state is RouteInformationState) navigations.add(state.type);
      }

      router.routeInformationProvider.addListener(record);
      addTearDown(() => router.routeInformationProvider.removeListener(record));

      // On web every `go` mints a history entry, so routing per keystroke
      // would make one word several back presses. The one navigation this
      // feature makes is the submit, already spent above.
      for (final prefix in <String>['ni', 'nig', 'nigh', 'night']) {
        await tester.enterText(field, prefix);
        await tester.pump(SearchQuery.debounce);
      }
      await tester.pumpAndSettle();
      expect(navigations, everyElement(NavigatingType.replace));

      expect(_location(container), startsWith(WaxRoute.search));
      expect(_stack(router), stack, reason: 'nothing pushed either');
    });

    testWidgets('an empty submit still opens the screen', (tester) async {
      // Focusing the field used to be the only way to reach search with
      // nothing typed, which is how the Radio chip is reached. Enter has
      // to keep that door open now that focus does not.
      final container = await _pumpShell(tester, size: const Size(1000, 900));
      final field = find.bySemanticsIdentifier(SemanticsIds.searchField);

      await tester.tap(field);
      await tester.pumpAndSettle();
      await tester.testTextInput.receiveAction(TextInputAction.search);
      await tester.pumpAndSettle();

      expect(_location(container), WaxRoute.search);
      expect(find.byType(SearchScreen), findsOneWidget);
    });

    testWidgets('takes its text with it when submit opens the screen', (
      tester,
    ) async {
      final container = await _pumpShell(tester, size: const Size(1000, 900));
      final field = find.bySemanticsIdentifier(SemanticsIds.searchField);

      // The query travels in the location, not only in the provider: the
      // search screen adopts what the location says, so opening it with a
      // bare `/search` would submit an empty query and the shell would
      // write that emptiness straight back into the field - the same
      // class of failure as the launcher this replaced.
      container.read(routerProvider).go(WaxRoute.music);
      await tester.pumpAndSettle();
      await tester.enterText(field, 'nightjar');
      await tester.pump(SearchQuery.debounce);
      await tester.testTextInput.receiveAction(TextInputAction.search);
      await tester.pumpAndSettle();

      expect(_location(container), WaxRoute.searchFor('nightjar'));
      expect(
        tester.widget<TextField>(find.byType(TextField)).controller?.text,
        'nightjar',
      );
      expect(container.read(searchQueryProvider), 'nightjar');
    });

    testWidgets(
      'remembers what was submitted, like the screen own field does',
      (tester) async {
        final container = await _pumpShell(tester, size: const Size(1000, 900));
        final field = find.bySemanticsIdentifier(SemanticsIds.searchField);

        // At sidebar width the screen draws no field, so this is the only
        // one there is: without the second step a desktop session never
        // accumulates a recent search and the surface offering them back
        // stays empty for good.
        await tester.enterText(field, 'nightjar');
        await tester.testTextInput.receiveAction(TextInputAction.search);
        await tester.pumpAndSettle();

        expect(container.read(recentSearchesProvider), contains('nightjar'));
      },
    );

    testWidgets('keeps its text when the branch under it swaps', (
      tester,
    ) async {
      final container = await _pumpShell(tester, size: const Size(1000, 900));
      final field = find.bySemanticsIdentifier(SemanticsIds.searchField);
      await tester.enterText(field, 'night');
      await tester.pump(SearchQuery.debounce);
      await tester.pumpAndSettle();

      // The controller lives in the shell frame, above the routed
      // navigator, which is the whole reason this shape works: results
      // swap in underneath and the field keeps what was typed in it.
      container.read(routerProvider).go(WaxRoute.music);
      await tester.pumpAndSettle();
      expect(
        tester.widget<TextField>(find.byType(TextField)).controller?.text,
        'night',
      );
    });

    testWidgets('hands its text to the screen field when the sidebar goes', (
      tester,
    ) async {
      // Two fields, one query. Only one of them is on screen at a time,
      // so whichever was hidden while the other was typed in has to
      // catch up before it is shown: the screen used to seed from the
      // location it arrived with and never look again - `didUpdateWidget`
      // returns early on the location this screen itself writes - so
      // collapsing the sidebar mounted an empty field over unchanged
      // results.
      //
      // Collapsed first, deliberately. The screen's controller is `late`,
      // so it is built on the frame its field is first drawn: reaching
      // the screen with the header showing would build it fresh from the
      // location that had already caught up, and the drift this is about
      // would never appear.
      final container = await _pumpShell(tester, size: const Size(1000, 900));
      container.read(sidebarCollapsedProvider.notifier).toggle();
      container.read(routerProvider).go(WaxRoute.search);
      await tester.pumpAndSettle();
      expect(find.bySemanticsIdentifier(SemanticsIds.searchField), findsOne);

      container.read(sidebarCollapsedProvider.notifier).toggle();
      await tester.pumpAndSettle();
      final header = find.bySemanticsIdentifier(SemanticsIds.searchField);
      await tester.enterText(header, 'nightjar');
      await tester.pump(SearchQuery.debounce);
      await tester.pumpAndSettle();

      container.read(sidebarCollapsedProvider.notifier).toggle();
      await tester.pumpAndSettle();

      expect(find.bySemanticsIdentifier(SemanticsIds.searchField), findsOne);
      expect(
        tester.widget<TextField>(find.byType(TextField)).controller?.text,
        'nightjar',
      );
      expect(container.read(searchQueryProvider), 'nightjar');
    });

    testWidgets('takes the screen field text back when the sidebar returns', (
      tester,
    ) async {
      // The reverse, which failed for its own reason: the header's
      // listener only fires on a change, so a header field built over a
      // query that was already set drew empty.
      final container = await _pumpShell(tester, size: const Size(1000, 900));
      container.read(sidebarCollapsedProvider.notifier).toggle();
      container.read(routerProvider).go(WaxRoute.search);
      await tester.pumpAndSettle();

      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.searchField),
        'nightjar',
      );
      await tester.pump(SearchQuery.debounce);
      await tester.pumpAndSettle();

      container.read(sidebarCollapsedProvider.notifier).toggle();
      await tester.pumpAndSettle();

      expect(find.bySemanticsIdentifier(SemanticsIds.searchField), findsOne);
      expect(
        tester.widget<TextField>(find.byType(TextField)).controller?.text,
        'nightjar',
      );
    });

    testWidgets('does not drag a leaving visitor back to search', (
      tester,
    ) async {
      // Arriving at search asks for the caret two frames later, which is
      // long enough to tap a rail destination. The continuation used to
      // re-check `mounted` and the header's presence but not the
      // location, so `requestFocus` pulled the caret out of the screen
      // the visitor had just arrived at - and, while focus still
      // navigated, took them back to the one they had left.
      final container = await _pumpShell(tester, size: const Size(1000, 900));
      container.read(routerProvider).go(WaxRoute.search);
      await tester.pump();
      await _tapNav(tester, WaxNavTarget.music.name);

      expect(_location(container), isNot(startsWith(WaxRoute.search)));
    });

    testWidgets('is absent below sidebar width, where the screen owns one', (
      tester,
    ) async {
      final container = await _pumpShell(tester, size: const Size(400, 800));
      expect(
        find.bySemanticsIdentifier(SemanticsIds.searchField),
        findsNothing,
      );

      container.read(routerProvider).go(WaxRoute.search);
      await tester.pumpAndSettle();
      // Exactly one, and it is the screen's: two would be the
      // synchronisation problem the launcher used to avoid by being dead.
      expect(find.bySemanticsIdentifier(SemanticsIds.searchField), findsOne);
    });
  });

  group('active destination', () {
    test('is the longest declared location a screen sits under', () {
      const targets = WaxNavTarget.values;
      expect(activeNavTarget(WaxRoute.home, targets), WaxNavTarget.home);
      expect(
        activeNavTarget(WaxRoute.book('bk-1'), targets),
        WaxNavTarget.books,
      );
      expect(
        activeNavTarget(WaxRoute.show(_showPid), targets),
        WaxNavTarget.podcasts,
      );
      expect(
        activeNavTarget(WaxRoute.playlist('pl-1'), targets),
        WaxNavTarget.playlists,
      );
      expect(activeNavTarget(WaxRoute.listenLog, targets), WaxNavTarget.stats);
      // A curation area lights its own row, not the branch's tab.
      expect(
        activeNavTarget(WaxRoute.reviewEntry('re-1'), targets),
        WaxNavTarget.review,
      );
      expect(activeNavTarget(WaxRoute.tasks, targets), WaxNavTarget.tasks);
      expect(
        activeNavTarget(
          WaxRoute.bookBucket(BookDimension.authors, 'ar-1'),
          targets,
        ),
        WaxNavTarget.authors,
      );
      expect(
        activeNavTarget(
          WaxRoute.bookBucket(BookDimension.narrators, 'ar-1'),
          targets,
        ),
        WaxNavTarget.narrators,
      );
      expect(
        activeNavTarget(WaxRoute.bookSeries('sr-1'), targets),
        WaxNavTarget.series,
      );
      expect(
        activeNavTarget(
          WaxRoute.bookBucket(BookDimension.genres, 'g-fantasy'),
          targets,
        ),
        WaxNavTarget.bookGenres,
      );
    });

    test('falls to the branch on screen when only home would claim it', () {
      const targets = WaxNavTarget.values;
      final podcasts = waxShellBranches.indexOf(WaxNavTarget.podcasts);
      expect(
        activeNavTarget(
          WaxRoute.episode('ep-1'),
          targets,
          branchIndex: podcasts,
        ),
        WaxNavTarget.podcasts,
      );
      // A prefix match is the stronger signal and outranks the branch.
      expect(
        activeNavTarget(WaxRoute.show('pc-1'), targets, branchIndex: 0),
        WaxNavTarget.podcasts,
      );
      // Home's own branch still answers home, for a location only home
      // claims - every domain's own drill-ins are claimed by prefix now
      // that the last of them has a hub.
      expect(
        activeNavTarget(WaxRoute.home, targets, branchIndex: 0),
        WaxNavTarget.home,
      );
      // And the shared branch names no destination, so a location nothing
      // there claims lights nothing rather than lighting Home.
      expect(
        activeNavTarget(
          WaxRoute.metadata('tr-1'),
          targets,
          branchIndex: waxShellBranches.length,
        ),
        isNull,
      );
    });
  });
}
