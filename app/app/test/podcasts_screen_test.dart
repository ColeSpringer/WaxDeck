import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/library/list_order.dart';
import 'package:waxdeck/src/player/play_progress.dart';
import 'package:waxdeck/src/podcasts/add_podcast.dart';
import 'package:waxdeck/src/podcasts/podcasts_controller.dart';
import 'package:waxdeck/src/podcasts/episode_screen.dart';
import 'package:waxdeck/src/podcasts/podcasts_screen.dart';
import 'package:waxdeck/src/podcasts/show_actions.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/sync/server_event_bus.dart';
import 'package:waxdeck/src/sync/streamed_play_states.dart';
import 'package:waxdeck/src/sync/sync_binder.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'bundled_type.dart';
import 'dialog_surface.dart';
import 'disclosure_glyph.dart';
import 'fakes.dart';
import 'player_host.dart';
import 'scroll_lane.dart';
import 'secondary_click.dart';
import 'wax_finders.dart';

Future<void> _pump(
  WidgetTester tester,
  FakeRepository repo, {
  Size size = const Size(900, 1600),
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await pumpApp(
    tester,
    const PodcastsScreen(),
    container: appContainer(repo: repo),
  );
}

/// Opens the add dialog's expert path: pasting a feed URL is a
/// disclosure under the name search now, not the first thing asked.
Future<void> _openUrlPath(WidgetTester tester) async {
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastAddByUrl));
  await tester.pumpAndSettle();
}

/// Follows a show that sorts first as the second page is asked for, which
/// moves the last row of the page before into it.
class _FollowedMeanwhile extends FakeRepository {
  @override
  Future<SubscriptionPage> listSubscriptions({String? cursor, int? limit}) {
    if (cursor != null) addSubscription(testShow('pc-new', title: 'Aardvark'));
    return super.listSubscriptions(cursor: cursor, limit: limit);
  }
}

FakeRepository _follows(FakeRepository repo, int shows) {
  for (var i = 1; i <= shows; i++) {
    final at = '$i'.padLeft(3, '0');
    repo.addSubscription(testShow('pc-$at', title: 'Show $at'));
  }
  return repo;
}

void main() {
  testWidgets('lists the caller subscriptions', (tester) async {
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..addSubscription(
        testShow('pc-B', title: 'Bravo Show', author: 'Rosie Cotton'),
      );
    await _pump(tester, repo);

    expect(find.text('Alpha Show'), findsOneWidget);
    expect(find.text('Rosie Cotton'), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.podcast('pc-A')),
      findsOneWidget,
    );
  });

  testWidgets('a tile says what is waiting, not what exists', (tester) async {
    // The count is the show's whole unplayed backlog, which is a number
    // only the server can answer: a client counting the page it loaded
    // would claim a window was the backlog.
    final semantics = tester.ensureSemantics();
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..unplayedCounts['pc-A'] = 4;
    await _pump(tester, repo);

    expect(find.text('4 unplayed'), findsOneWidget);
    // And announces it: the label is built with `excludeSemantics`, so a
    // count left out of it is unreadable.
    expect(
      tester
          .getSemantics(
            find.bySemanticsIdentifier(SemanticsIds.podcast('pc-A')),
          )
          .label,
      contains('4 unplayed'),
    );
    semantics.dispose();
  });

  testWidgets('a show with nothing waiting falls back to its size', (
    tester,
  ) async {
    // Both numbers ride the same walk on the real endpoint, so a tile
    // whose backlog is cleared still knows how big the show is.
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode('tr-a', showPid: 'pc-A'),
        testEpisode('tr-b', showPid: 'pc-A'),
      ]
      ..unplayedCounts['pc-A'] = 0;
    await _pump(tester, repo);

    expect(find.text('2 episodes'), findsOneWidget);
  });

  testWidgets('recent sort leads with the show that published last', (
    tester,
  ) async {
    // The sort is the hub's default, and it is driven by a field the
    // subscription row only carries because the listing fills it: a row
    // without it made the default order a no-op that fell through to
    // title.
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-old', title: 'Aardvark Weekly'))
      ..addSubscription(testShow('pc-new', title: 'Zebra Daily'))
      ..episodesByShow['pc-old'] = <EpisodeSummary>[
        testEpisode(
          'tr-old',
          showPid: 'pc-old',
          publishedAt: DateTime.utc(2026, 1),
        ),
      ]
      ..episodesByShow['pc-new'] = <EpisodeSummary>[
        testEpisode(
          'tr-new',
          showPid: 'pc-new',
          publishedAt: DateTime.utc(2026, 7),
        ),
      ];
    await _pump(tester, repo);

    final page = await repo.listSubscriptions();
    final sorted = sortSubscriptions(page.items, ListOrder.published);
    expect(sorted.first.show.title, 'Zebra Daily');
  });

  testWidgets('its shelves say where they could not be read', (tester) async {
    final repo = _follows(FakeRepository(), 1)
      ..subscribedEpisodesError = const WaxDeckApiException(
        code: 'internal',
        message: 'boom',
        statusCode: 500,
      );
    await _pump(tester, repo);
    expect(find.text('Up next'), findsOneWidget);
    expect(find.text('Latest episodes'), findsOneWidget);

    repo.subscribedEpisodesError = null;
    await tester.tap(find.text('Try again').first);
    await tester.tap(find.text('Try again').last);
    await tester.pumpAndSettle();
    expect(find.text('Try again'), findsNothing);
  });

  testWidgets('a list past one page shows every row', (tester) async {
    await _pump(tester, _follows(FakeRepository(), 101));

    expect(find.text('101 shows'), findsOneWidget);
    await tester.scrollUntilVisible(
      find.text('Show 101'),
      600,
      scrollable: find.byType(Scrollable).first,
    );
    expect(find.text('Show 101'), findsOneWidget);
  });

  testWidgets('a show followed while the list is read lists none twice', (
    tester,
  ) async {
    final container = appContainer(repo: _follows(_FollowedMeanwhile(), 101));
    addTearDown(container.dispose);
    final rows = await container.read(subscriptionsProvider.future);

    final pids = <String>[for (final row in rows) row.show.pid];
    expect(pids, contains('pc-101'));
    expect(pids.toSet(), hasLength(pids.length));
  });

  testWidgets('the shelves ask the podcast listing, not a discovery list', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode('tr-new', showPid: 'pc-A', title: 'Brand New'),
        testEpisode('tr-half', showPid: 'pc-A', title: 'Half Heard'),
      ]
      ..playPositions['tr-half'] = 60000;
    await _pump(tester, repo);

    // One read per shelf, each for its own filter: the rows carry
    // `showPid` and `hasEnclosure`, which is what a sifted discovery
    // list could not give them.
    expect(repo.subscribedEpisodeCalls, <SubscribedEpisodes>[
      SubscribedEpisodes.inProgress,
      SubscribedEpisodes.unplayed,
    ]);
    expect(find.text('Up next'), findsOneWidget);
    expect(find.text('Half Heard'), findsWidgets);
    expect(find.text('Latest episodes'), findsOneWidget);
    expect(find.text('Brand New'), findsWidgets);

    // The two shelves overlap by definition - `unplayed` is below the
    // played threshold and `in-progress` is any saved position, so an
    // episode a third of the way in is in both - so a shelf card and a
    // list row are two controls and wear two handles. One handle would
    // make a click on it a strict-mode violation rather than a tap.
    Finder byId(String id) => find.byWidgetPredicate(
      (widget) => widget is Semantics && widget.properties.identifier == id,
    );
    // This fixture is the overlap: a third of the way in is both. So the
    // same episode is on screen twice, and each control has a handle of
    // its own rather than the two sharing one.
    expect(byId(SemanticsIds.episodeContinue('tr-half')), findsOneWidget);
    expect(byId(SemanticsIds.episode('tr-half')), findsOneWidget);
  });

  testWidgets('the Latest rows carry the show page\'s fetch, remove and menu', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode(
          'tr-new',
          showPid: 'pc-A',
          title: 'Brand New',
          downloaded: false,
        ),
        testEpisode(
          'tr-held',
          showPid: 'pc-A',
          title: 'Already Held',
          publishedAt: DateTime.utc(2026, 7, 9),
        ),
      ];
    await _pump(tester, repo);

    Finder byId(String id) => find.byWidgetPredicate(
      (widget) => widget is Semantics && widget.properties.identifier == id,
    );
    expect(byId(SemanticsIds.episodeFetch('tr-new')), findsOneWidget);
    expect(byId(SemanticsIds.episodeMore('tr-new')), findsOneWidget);
    expect(byId(SemanticsIds.episodeRemove('tr-held')), findsOneWidget);
    expect(byId(SemanticsIds.episodeFetch('tr-held')), findsNothing);

    await tester.tap(byId(SemanticsIds.episodeFetch('tr-new')));
    await tester.pumpAndSettle();
    expect(repo.fetchEpisodeCalls, <String>['tr-new']);
    expect(
      find.text('Barliman Butterbur · Queued for download'),
      findsOneWidget,
    );
    // The fetch re-reads both shelves, not only the one on screen.
    expect(
      repo.subscribedEpisodeCalls.where(
        (f) => f == SubscribedEpisodes.inProgress,
      ),
      hasLength(2),
    );
    expect(byId(SemanticsIds.episodeFetch('tr-new')), findsNothing);

    await tester.tap(byId(SemanticsIds.episodeRemove('tr-held')));
    await tester.pumpAndSettle();
    expect(repo.removeDownloadCalls, <String>['tr-held']);
    expect(byId(SemanticsIds.episodeFetch('tr-held')), findsOneWidget);

    await tester.tap(byId(SemanticsIds.episodeMore('tr-new')));
    await tester.pumpAndSettle();
    expect(byId(SemanticsIds.itemMenuSheet('tr-new')), findsOneWidget);
    expect(byId(SemanticsIds.itemMenuOpenEpisode), findsNothing);

    // The hub never builds the show's own listing to flip a button.
    expect(repo.listEpisodesCalls, isEmpty);

    // Info is pushed over the hub, not gone to, so back lands here.
    await tester.tapAt(const Offset(1, 1));
    await tester.pumpAndSettle();
    await tester.tap(byId(SemanticsIds.episodeInfo('tr-new')));
    await tester.pumpAndSettle();
    final router = GoRouter.of(
      tester.element(find.byType(PodcastsScreen, skipOffstage: false)),
    );
    expect(router.canPop(), isTrue);
    expect(
      router.routeInformationProvider.value.uri.path,
      isNot(contains('tr-new')),
    );
  });

  testWidgets('on a phone a Latest row opens its episode from its menu, '
      'pushed over the hub', (tester) async {
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode(
          'tr-new',
          showPid: 'pc-A',
          title: 'Brand New',
          downloaded: false,
        ),
      ];
    await _pump(tester, repo, size: const Size(360, 1600));
    // The row's buttons gave way to its title.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.episodeInfo('tr-new')),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.episodeFetch('tr-new')),
      findsNothing,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.episodeMore('tr-new')),
    );
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuFetch),
      findsOneWidget,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuOpenEpisode),
    );
    await tester.pumpAndSettle();
    final screen = tester.widget<EpisodeScreen>(find.byType(EpisodeScreen));
    expect((screen.pid, screen.showPid), ('tr-new', 'pc-A'));
    // As info does: back lands on the hub.
    final router = GoRouter.of(
      tester.element(find.byType(PodcastsScreen, skipOffstage: false)),
    );
    expect(router.canPop(), isTrue);
  });

  testWidgets('a fetch on the episode screen pushed over the hub flips its '
      'Latest row', (tester) async {
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode(
          'tr-new',
          showPid: 'pc-A',
          title: 'Brand New',
          downloaded: false,
        ),
      ];
    await _pump(tester, repo);
    Finder byId(String id) => find.byWidgetPredicate(
      (widget) => widget is Semantics && widget.properties.identifier == id,
    );

    await tester.tap(byId(SemanticsIds.episodeInfo('tr-new')));
    await tester.pumpAndSettle();
    // The screen's own pill: the hub row beneath it is offstage.
    await tester.tap(byId(SemanticsIds.episodeFetch('tr-new')));
    await tester.pumpAndSettle();
    expect(repo.fetchEpisodeCalls, <String>['tr-new']);

    GoRouter.of(tester.element(find.byType(EpisodeScreen))).pop();
    await tester.pumpAndSettle();
    expect(byId(SemanticsIds.episodeFetch('tr-new')), findsNothing);
    expect(
      find.text('Barliman Butterbur · Queued for download'),
      findsOneWidget,
    );
  });

  testWidgets('a hub fetch reaches a show listing built earlier', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode(
          'tr-new',
          showPid: 'pc-A',
          title: 'Brand New',
          downloaded: false,
        ),
      ];
    await _pump(tester, repo);
    Finder byId(String id) => find.byWidgetPredicate(
      (widget) => widget is Semantics && widget.properties.identifier == id,
    );
    final container = ProviderScope.containerOf(
      tester.element(find.byType(PodcastsScreen)),
    );
    // A show page visited earlier leaves its listing built.
    final before = await container.read(episodesProvider('pc-A').future);
    expect(before.items.single.fetchState, isNull);

    await tester.tap(byId(SemanticsIds.episodeFetch('tr-new')));
    await tester.pumpAndSettle();
    expect(repo.fetchEpisodeCalls, <String>['tr-new']);

    final after = await container.read(episodesProvider('pc-A').future);
    expect(after.items.single.fetchState, 'queued');
  });

  testWidgets('a Latest row with no show title says just where its audio '
      'stands', (tester) async {
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode(
          'tr-new',
          showPid: 'pc-A',
          title: 'Brand New',
          artist: null,
          downloaded: false,
          fetchState: 'queued',
        ),
      ];
    await _pump(tester, repo);

    expect(find.text('Queued for download'), findsOneWidget);
  });

  testWidgets('a show card opens the show header\'s own actions', (
    tester,
  ) async {
    final repo = FakeRepository(sessionState: testListenerSession())
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'));
    await _pump(tester, repo);

    await rightClick(
      tester,
      find.bySemanticsIdentifier(SemanticsIds.podcast('pc-A')),
    );
    expect(find.text('Pin podcast to Home'), findsOneWidget);
    expect(find.text('Mark older episodes as played'), findsOneWidget);
    // Curating a cover takes the right this session lacks.
    expect(find.text('Set cover'), findsNothing);

    await tester.tap(find.text('Check for new episodes'));
    await tester.pumpAndSettle();
    expect(repo.refreshPodcastCalls, <String>['pc-A']);
  });

  testWidgets('a show card offers its cover to an account that may curate', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(
        authenticated: true,
        user: WaxDeckUser(
          id: 'us-01JZX5N8QW3F4V9T2B7KDCURATE',
          username: 'curator',
          roles: ['user'],
          managePodcasts: true,
        ),
      ),
    )..addSubscription(testShow('pc-A', title: 'Alpha Show'));
    await _pump(tester, repo);

    await rightClick(
      tester,
      find.bySemanticsIdentifier(SemanticsIds.podcast('pc-A')),
    );
    expect(find.text('Set cover'), findsOneWidget);
  });

  testWidgets('a position the stream reports moves an Up next ring at once '
      'and re-reads only its order', (tester) async {
    // A player checkpoints every few seconds, and each report used to
    // refetch every shelf the user stream feeds to move this one ring.
    // Up next is ordered by progress, so it alone is read again.
    final bus = ServerEventBus();
    addTearDown(bus.dispose);
    final repo = FakeRepository()
      ..sessionState = const SessionState(
        authenticated: true,
        user: WaxDeckUser(id: 'us-1', username: 'listener'),
      )
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode('tr-half', showPid: 'pc-A', title: 'Half Heard'),
      ]
      ..playPositions['tr-half'] = 60000;
    tester.view.physicalSize = const Size(900, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(
      tester,
      const PodcastsScreen(),
      container: appContainer(
        repo: repo,
        extra: [serverEventBusProvider.overrideWithValue(bus)],
      ),
    );
    final binder = ProviderScope.containerOf(
      tester.element(find.byType(PodcastsScreen)),
    ).listen(syncBinderProvider, (_, _) {});
    addTearDown(binder.close);
    ServerSyncEvent report(int positionMs, int minute) => ServerSyncEvent(
      kind: 'play-state',
      pid: 'tr-half',
      playState: PlayState(
        pid: 'tr-half',
        positionMs: positionMs,
        played: false,
        finished: false,
        playCount: 0,
        starred: false,
        updatedAt: DateTime.utc(2026, 10, 1, 12, minute),
      ),
    );
    // A first sighting can change what a shelf holds; its window is
    // waited out.
    bus.add(report(60000, 1));
    await tester.pump(const Duration(seconds: 6));
    await tester.pumpAndSettle();
    final reads = repo.subscribedEpisodeCalls.length;

    bus.add(report(107000, 2));
    await tester.pump();
    await tester.pump();

    double? ring() => tester
        .widgetList<MediaCard>(find.byType(MediaCard))
        .firstWhere(
          (card) =>
              card.data.semanticsId == SemanticsIds.episodeContinue('tr-half'),
        )
        .data
        .progress;
    expect(ring(), closeTo(0.5, 0.001));
    await tester.pump(const Duration(seconds: 6));
    expect(ring(), closeTo(0.5, 0.001));
    expect(repo.subscribedEpisodeCalls.sublist(reads), <SubscribedEpisodes>[
      SubscribedEpisodes.inProgress,
    ], reason: 'Up next for its order, and not the latest episodes');
  });

  testWidgets('a report for an episode not on Up next does not rebuild it', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode('tr-half', showPid: 'pc-A', title: 'Half Heard'),
      ]
      ..playPositions['tr-half'] = 60000;
    await _pump(tester, repo);
    final shelf = tester.element(
      find.byWidgetPredicate(
        (widget) => widget.runtimeType.toString() == '_UpNextShelf',
      ),
    );
    ProviderScope.containerOf(shelf)
        .read(streamedPlayStatesProvider.notifier)
        .record(
          PlayState(
            pid: 'tr-elsewhere',
            positionMs: 1000,
            played: false,
            finished: false,
            playCount: 0,
            starred: false,
            updatedAt: DateTime.utc(2026, 10, 1),
          ),
        );
    expect(shelf.dirty, isFalse);
  });

  testWidgets('an Up next card opens the item menu', (tester) async {
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode('tr-half', showPid: 'pc-A', title: 'Half Heard'),
      ]
      ..playPositions['tr-half'] = 60000;
    await _pump(tester, repo);

    await rightClick(
      tester,
      find.bySemanticsIdentifier(SemanticsIds.episodeContinue('tr-half')),
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuSheet('tr-half')),
      findsOneWidget,
    );
    expect(find.text('Details'), findsOneWidget);

    // The card resumes, so the menu is the way to the episode, beneath
    // the show the shelf knows.
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuOpenEpisode),
    );
    await tester.pumpAndSettle();
    final screen = tester.widget<EpisodeScreen>(find.byType(EpisodeScreen));
    expect((screen.pid, screen.showPid), ('tr-half', 'pc-A'));
  });

  testWidgets('a show card plays its newest unfinished episode', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode('tr-new', showPid: 'pc-A', title: 'Newest'),
        testEpisode('tr-mid', showPid: 'pc-A', title: 'Middle'),
        testEpisode('tr-old', showPid: 'pc-A', title: 'Oldest'),
      ]
      ..finishedPids.add('tr-new')
      ..playPositions['tr-new'] = 214000
      ..playPositions['tr-mid'] = 60000;
    final container = playbackContainer(repo: repo, engine: FakeEngine());
    tester.view.physicalSize = const Size(900, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(tester, const PodcastsScreen(), container: container);

    await hoverPlay(
      tester,
      find.byWidgetPredicate(
        (widget) => widget is MediaCard && widget.data.title == 'Alpha Show',
      ),
      label: 'Play latest from Alpha Show',
    );
    final queue = container.read(queueControllerProvider);
    expect(<String>[for (final e in queue.entries) e.pid], <String>['tr-mid']);
  });

  testWidgets('a show heard through starts its newest over', (tester) async {
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode('tr-new', showPid: 'pc-A', title: 'Newest'),
        testEpisode('tr-old', showPid: 'pc-A', title: 'Oldest'),
      ]
      ..finishedPids.add('tr-new')
      ..playPositions['tr-new'] = 200000
      ..finishedPids.add('tr-old')
      ..playPositions['tr-old'] = 214000;
    final engine = FakeEngine(
      mediaDuration: const Duration(milliseconds: 214000),
    );
    final container = playbackContainer(repo: repo, engine: engine);
    tester.view.physicalSize = const Size(900, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(tester, const PodcastsScreen(), container: container);

    await hoverPlay(
      tester,
      find.byWidgetPredicate(
        (widget) => widget is MediaCard && widget.data.title == 'Alpha Show',
      ),
      label: 'Play latest from Alpha Show',
    );
    expect(engine.loadedUrl, contains('tr-new'));
    expect(engine.position, Duration.zero);
  });

  testWidgets('a show heard through carries on a replay of its newest', (
    tester,
  ) async {
    // Playing a finished episode again clears finished and keeps played.
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode('tr-new', showPid: 'pc-A', title: 'Newest'),
        testEpisode('tr-old', showPid: 'pc-A', title: 'Oldest'),
      ]
      ..playedPids.add('tr-new')
      ..playPositions['tr-new'] = 90000
      ..finishedPids.add('tr-old')
      ..playPositions['tr-old'] = 214000;
    final engine = FakeEngine(
      mediaDuration: const Duration(milliseconds: 214000),
    );
    final container = playbackContainer(repo: repo, engine: engine);
    tester.view.physicalSize = const Size(900, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(tester, const PodcastsScreen(), container: container);

    await hoverPlay(
      tester,
      find.byWidgetPredicate(
        (widget) => widget is MediaCard && widget.data.title == 'Alpha Show',
      ),
      label: 'Play latest from Alpha Show',
    );
    expect(engine.loadedUrl, contains('tr-new'));
    expect(engine.position, const Duration(milliseconds: 90000));
  });

  testWidgets('a show whose next episode needs fetching reads its list once', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(testShow('pc-A', title: 'Alpha Show'))
      ..episodesByShow['pc-A'] = <EpisodeSummary>[
        testEpisode(
          'tr-bare',
          showPid: 'pc-A',
          title: 'No Audio',
          downloaded: false,
          hasEnclosure: false,
        ),
      ];
    final container = playbackContainer(repo: repo, engine: FakeEngine());
    tester.view.physicalSize = const Size(900, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(tester, const PodcastsScreen(), container: container);
    repo.listEpisodesCalls.clear();

    await hoverPlay(
      tester,
      find.byWidgetPredicate(
        (widget) => widget is MediaCard && widget.data.title == 'Alpha Show',
      ),
      label: 'Play latest from Alpha Show',
    );
    expect(repo.fetchEpisodeCalls, <String>['tr-bare']);
    // The hub draws no list of this show's, so none is built for it.
    expect(repo.listEpisodesCalls, <String>['pc-A']);
  });

  test('with every episode heard, a show plays its newest', () {
    final episodes = <EpisodeSummary>[
      testEpisode('tr-new', showPid: 'pc-A'),
      testEpisode('tr-old', showPid: 'pc-A'),
    ];
    final heard = PlayProgressView(<String, PlayProgress>{
      for (final episode in episodes)
        episode.pid: const PlayProgress(
          positionMs: 214000,
          played: true,
          finished: true,
        ),
    });
    expect(nextEpisodeOf(episodes, heard).pid, 'tr-new');
  });

  testWidgets('empty state invites a first show', (tester) async {
    await _pump(tester, FakeRepository());
    expect(find.text('No shows yet'), findsOneWidget);
    expect(find.text('Add a show'), findsOneWidget);
  });

  testWidgets('the add dialog starts from a name and subscribes to a match', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..podcastDirectoryEntries = const <PodcastDirectoryEntry>[
        PodcastDirectoryEntry(
          name: 'Pipeweed Economics',
          feedUrl: 'https://pony.example/feed.xml',
          author: 'Barliman Butterbur',
        ),
      ];
    await _pump(tester, repo);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastAdd));
    await tester.pumpAndSettle();

    // The name is the primary input, and the URL field is not even
    // drawn until somebody asks for it.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.podcastSearchField),
      findsOneWidget,
    );
    expect(find.byKey(const Key('podcast-url-field')), findsNothing);

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.podcastSearchField),
      'pipeweed',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastSearchRun));
    await tester.pumpAndSettle();

    expect(repo.podcastDirectoryQueries, ['pipeweed']);
    expect(find.text('Pipeweed Economics'), findsOneWidget);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSearchSubscribe(0)),
    );
    await tester.pumpAndSettle();

    // A directory match is always an RSS feed, so no kind is sent.
    expect(repo.subscribeCalls, hasLength(1));
    expect(repo.subscribeCalls.single.url, 'https://pony.example/feed.xml');
    expect(repo.subscribeCalls.single.sourceType, isNull);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.podcastSearchField),
      findsNothing,
    );
  });

  testWidgets('a directory that will not answer opens the URL path', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..podcastDirectoryError = const WaxDeckApiException(
        code: 'internal',
        message: 'the index did not answer',
        statusCode: 502,
      );
    await _pump(tester, repo);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastAdd));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.podcastSearchField),
      'pipeweed',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastSearchRun));
    await tester.pumpAndSettle();

    // Said, and opened: with no directory the feed URL is the only way
    // through, so it is not left behind a disclosure nobody would think
    // to press.
    expect(find.textContaining('Subscribe with a feed URL'), findsOneWidget);
    expect(find.byKey(const Key('podcast-url-field')), findsOneWidget);
    expect(
      tester.widget(find.byKey(const Key('podcast-url-field'))),
      isA<WaxTextField>(),
    );
  });

  testWidgets('the by-URL path points right closed and down open', (
    tester,
  ) async {
    await _pump(tester, FakeRepository());
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastAdd));
    await tester.pumpAndSettle();
    final byUrl = find.bySemanticsIdentifier(SemanticsIds.podcastAddByUrl);

    expectDisclosure(tester, byUrl, open: false);
    await _openUrlPath(tester);
    expectDisclosure(tester, byUrl, open: true);
  });

  testWidgets('the subscribe dialog flow adds a tile', (tester) async {
    final repo = FakeRepository();
    await _pump(tester, repo);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastAdd));
    await tester.pumpAndSettle();
    await _openUrlPath(tester);
    await tester.enterText(
      find.byKey(const Key('podcast-url-field')),
      'https://pony.example/feed.xml',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSubscribeConfirm),
    );
    await tester.pumpAndSettle();

    expect(repo.subscribeCalls, hasLength(1));
    expect(repo.subscribeCalls.single.url, 'https://pony.example/feed.xml');
    expect(repo.subscribeCalls.single.sourceType, 'rss');
    // The dialog closed and the new subscription is on screen.
    expect(find.byKey(const Key('podcast-url-field')), findsNothing);
    expect(find.text('Subscribed Show 1'), findsOneWidget);
  });

  testWidgets('the source selector carries YouTube through', (tester) async {
    final repo = FakeRepository();
    await _pump(tester, repo);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastAdd));
    await tester.pumpAndSettle();
    await _openUrlPath(tester);
    await tester.enterText(
      find.byKey(const Key('podcast-url-field')),
      'https://tube.example/@pony',
    );
    await tester.tap(find.text('YouTube'));
    await tester.pump();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSubscribeConfirm),
    );
    await tester.pumpAndSettle();

    expect(repo.subscribeCalls.single.sourceType, 'youtube');
  });

  testWidgets('the URL field label follows the selected source', (
    tester,
  ) async {
    final repo = FakeRepository();
    await _pump(tester, repo);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastAdd));
    await tester.pumpAndSettle();
    await _openUrlPath(tester);

    expect(find.text('Feed URL'), findsOneWidget);
    expect(find.text('Channel or playlist URL'), findsNothing);

    await tester.tap(find.text('YouTube'));
    await tester.pump();

    expect(find.text('Channel or playlist URL'), findsOneWidget);
    expect(find.text('Feed URL'), findsNothing);
  });

  testWidgets('a failed subscribe says why and keeps the dialog', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..subscribeError = const WaxDeckApiException(
        code: 'feed-unreachable',
        message: 'feed unreachable: connection refused',
        statusCode: 502,
      );
    await _pump(tester, repo);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastAdd));
    await tester.pumpAndSettle();
    await _openUrlPath(tester);
    await tester.enterText(
      find.byKey(const Key('podcast-url-field')),
      'https://dead.example/feed.xml',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSubscribeConfirm),
    );
    await tester.pumpAndSettle();

    // The code's sentence: the server's says "connection refused",
    // which names nothing the listener typed.
    expect(
      find.text(
        "The feed's own server did not answer, or did not answer with a "
        'feed.',
      ),
      findsOneWidget,
    );
    // The dialog stays open for another attempt.
    expect(find.byKey(const Key('podcast-url-field')), findsOneWidget);
  });

  testWidgets('a subscribe whose list reload fails still closes the dialog', (
    tester,
  ) async {
    final repo = FakeRepository();
    await _pump(tester, repo);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastAdd));
    await tester.pumpAndSettle();
    await _openUrlPath(tester);
    await tester.enterText(
      find.byKey(const Key('podcast-url-field')),
      'https://pony.example/feed.xml',
    );
    repo.listError = const WaxDeckApiException(
      code: 'internal',
      message: 'the list could not be read',
      statusCode: 500,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSubscribeConfirm),
    );
    await tester.pump();
    await tester.pump(const Duration(seconds: 1));

    expect(repo.subscribeCalls, hasLength(1));
    // Subscribed: the reload's failure is the list's to show, not the
    // dialog's.
    expect(find.byKey(const Key('podcast-url-field')), findsNothing);

    repo.listError = null;
    await tester.pump(const Duration(minutes: 1));
    await tester.pumpAndSettle();
    expect(find.text('Subscribed Show 1'), findsOneWidget);
  });

  /// The add dialog over a page of its own, so a pop meant for the
  /// dialog that lands on that page shows.
  Future<void> openDialogOverPage(
    WidgetTester tester,
    FakeRepository repo,
  ) async {
    await mountApp(
      tester,
      Builder(
        builder: (context) => WaxButton(
          label: 'Open',
          onPressed: () => Navigator.of(context).push(
            MaterialPageRoute<void>(
              builder: (context) => WaxButton(
                label: 'Add one',
                onPressed: () => showDialog<void>(
                  context: context,
                  builder: (_) => const SubscribeDialog(),
                ),
              ),
            ),
          ),
        ),
      ),
      container: appContainer(repo: repo),
      routed: false,
    );
    await tester.tap(find.text('Open'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Add one'));
    await tester.pumpAndSettle();
  }

  /// Cancels the dialog while the subscribe it sent is held, lets the
  /// subscribe land one frame into the dialog's exit, and checks the page
  /// under it stands.
  Future<void> landWhileClosing(
    WidgetTester tester,
    FakeRepository repo,
    Completer<void> gate,
  ) async {
    await tester.pump();
    await tester.tap(find.text('Cancel'));
    await tester.pump();
    // Still on its way out when the subscription lands.
    expect(find.byType(SubscribeDialog), findsOneWidget);

    gate.complete();
    await tester.pumpAndSettle();

    expect(repo.subscribeCalls, hasLength(1));
    expect(find.byType(SubscribeDialog), findsNothing);
    expect(find.text('Add one'), findsOneWidget);
  }

  testWidgets('a subscribe that lands while the dialog is closing leaves the '
      'page under it', (tester) async {
    final gate = Completer<void>();
    final repo = FakeRepository()..subscribeGate = gate;
    await openDialogOverPage(tester, repo);
    await _openUrlPath(tester);
    await tester.enterText(
      find.byKey(const Key('podcast-url-field')),
      'https://pony.example/feed.xml',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSubscribeConfirm),
    );
    await landWhileClosing(tester, repo, gate);
  });

  testWidgets('a directory match that lands while the dialog is closing '
      'leaves the page under it', (tester) async {
    final gate = Completer<void>();
    final repo = FakeRepository()
      ..subscribeGate = gate
      ..podcastDirectoryEntries = const <PodcastDirectoryEntry>[
        PodcastDirectoryEntry(
          name: 'Pipeweed Economics',
          feedUrl: 'https://pony.example/feed.xml',
        ),
      ];
    await openDialogOverPage(tester, repo);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.podcastSearchField),
      'pipeweed',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastSearchRun));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSearchSubscribe(0)),
    );
    await landWhileClosing(tester, repo, gate);
  });

  // Refused once the dialog was cancelled: the line it would have shown
  // is leaving or gone, so the shell says it.
  for (final directory in <bool>[false, true]) {
    for (final gone in <bool>[false, true]) {
      testWidgets('a ${directory ? 'directory match' : 'subscribe'} refused '
          'once the dialog was cancelled is said in the shell '
          '${gone ? 'once it has gone' : 'as it leaves'}', (tester) async {
        final gate = Completer<void>();
        final repo = FakeRepository()
          ..subscribeGate = gate
          ..subscribeError = const WaxDeckApiException(
            code: 'invalid-request',
            message: 'that address is not a feed',
          )
          ..podcastDirectoryEntries = const <PodcastDirectoryEntry>[
            PodcastDirectoryEntry(
              name: 'Pipeweed Economics',
              feedUrl: 'https://pony.example/feed.xml',
            ),
          ];
        await openDialogOverPage(tester, repo);
        if (directory) {
          await tester.enterText(
            find.bySemanticsIdentifier(SemanticsIds.podcastSearchField),
            'pipeweed',
          );
          await tester.tap(
            find.bySemanticsIdentifier(SemanticsIds.podcastSearchRun),
          );
          await tester.pumpAndSettle();
          await tester.tap(
            find.bySemanticsIdentifier(SemanticsIds.podcastSearchSubscribe(0)),
          );
        } else {
          await _openUrlPath(tester);
          await tester.enterText(
            find.byKey(const Key('podcast-url-field')),
            'https://pony.example/feed.xml',
          );
          await tester.tap(
            find.bySemanticsIdentifier(SemanticsIds.podcastSubscribeConfirm),
          );
        }
        await tester.pump();
        await tester.tap(find.text('Cancel'));
        if (gone) {
          await tester.pumpAndSettle();
        } else {
          await tester.pump();
        }
        gate.complete();
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        expect(find.byType(SubscribeDialog), findsNothing);
        expect(find.text('Add one'), findsOneWidget);
        expect(
          shellMessageText(raisedMessage(tester)),
          // A directory's feed is nothing anybody typed: the table's
          // sentence. A URL is, so the server's.
          directory
              ? 'That request was not something the server could act on.'
              : 'that address is not a feed',
        );
      });
    }
  }

  testWidgets('a directory row\'s Subscribe spins while it subscribes', (
    tester,
  ) async {
    final gate = Completer<void>();
    final repo = FakeRepository()
      ..subscribeGate = gate
      ..podcastDirectoryEntries = const <PodcastDirectoryEntry>[
        PodcastDirectoryEntry(
          name: 'Pipeweed Economics',
          feedUrl: 'https://pony.example/feed.xml',
        ),
        PodcastDirectoryEntry(
          name: 'Second Breakfast',
          feedUrl: 'https://pony.example/second.xml',
        ),
      ];
    await openDialogOverPage(tester, repo);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.podcastSearchField),
      'pipeweed',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastSearchRun));
    await tester.pumpAndSettle();
    final first = waxControl<WaxButton>(SemanticsIds.podcastSearchSubscribe(0));
    final second = waxControl<WaxButton>(
      SemanticsIds.podcastSearchSubscribe(1),
    );
    await tester.tap(first);
    await tester.pump();

    // The pressed row's button carries the wait; the other row's stands
    // unavailable until it lands.
    expect(tester.widget<WaxButton>(first).busy, isTrue);
    expect(tester.widget<WaxButton>(second).busy, isFalse);
    expect(tester.widget<WaxButton>(second).onPressed, isNull);
    gate.complete();
    await tester.pumpAndSettle();
  });

  testWidgets('folders group the shows that declare one', (tester) async {
    final repo = FakeRepository()
      ..addSubscription(
        testShow('pc-A', title: 'Alpha Show'),
        settings: const SubscriptionSettings(folder: 'Mornings'),
      )
      ..addSubscription(
        testShow('pc-B', title: 'Bravo Show'),
        settings: const SubscriptionSettings(folder: 'Mornings'),
      )
      ..addSubscription(testShow('pc-C', title: 'Charlie Show'));
    await _pump(tester, repo);

    expect(find.text('Mornings'), findsOneWidget);
    // The shows filed nowhere keep a group of their own rather than
    // disappearing under a folder they are not in.
    expect(find.text('Other shows'), findsOneWidget);
    expect(find.text('Charlie Show'), findsOneWidget);

    // Collapsing hides the folder's shows and leaves the rest standing.
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastFolder('Mornings')),
    );
    await tester.pumpAndSettle();
    expect(find.text('Alpha Show'), findsNothing);
    expect(find.text('Charlie Show'), findsOneWidget);
  });

  testWidgets('an accented folder files under its letter', (tester) async {
    final repo = FakeRepository();
    for (final folder in <String>['Zeta', 'Ópera', 'Mornings']) {
      repo.addSubscription(
        testShow('pc-$folder', title: 'In $folder'),
        settings: SubscriptionSettings(folder: folder),
      );
    }
    await _pump(tester, repo);
    double at(String name) => tester.getTopLeft(find.text(name)).dy;
    expect(at('Mornings'), lessThan(at('Ópera')));
    expect(at('Ópera'), lessThan(at('Zeta')));
  });

  testWidgets('a folder points down while open and right once closed', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(
        testShow('pc-A', title: 'Alpha Show'),
        settings: const SubscriptionSettings(folder: 'Mornings'),
      );
    final semantics = tester.ensureSemantics();
    await _pump(tester, repo);
    final folder = find.bySemanticsIdentifier(
      SemanticsIds.podcastFolder('Mornings'),
    );

    expectDisclosure(tester, folder, open: true);
    // Spoken as expanded or collapsed, never as selected.
    expect(
      tester.getSemantics(folder),
      isSemantics(
        hasExpandedState: true,
        isExpanded: true,
        hasSelectedState: false,
      ),
    );
    await tester.tap(folder);
    await tester.pumpAndSettle();
    expectDisclosure(tester, folder, open: false);
    expect(
      tester.getSemantics(folder),
      isSemantics(
        hasExpandedState: true,
        isExpanded: false,
        hasSelectedState: false,
      ),
    );
    semantics.dispose();
  });

  group('sortSubscriptions', () {
    Subscription sub(String title, {DateTime? published, DateTime? added}) =>
        Subscription(
          show: PodcastShow(
            pid: 'pc-$title',
            title: title,
            sourceType: 'rss',
            lastPublishedAt: published,
          ),
          settings: const SubscriptionSettings(),
          subscribedAt: added ?? DateTime.utc(2026),
        );

    test('recent leads with the newest publication', () {
      final sorted = sortSubscriptions(<Subscription>[
        sub('Older', published: DateTime.utc(2026, 1)),
        sub('Newer', published: DateTime.utc(2026, 7)),
      ], ListOrder.published);
      expect(sorted.map((s) => s.show.title), <String>['Newer', 'Older']);
    });

    test('a show that has never published sorts last, not first', () {
      // The trap a null-tolerant comparator falls into: an unpublished
      // feed compares "less" than every date and leads the list.
      final sorted = sortSubscriptions(<Subscription>[
        sub('Silent'),
        sub('Loud', published: DateTime.utc(2026, 1)),
      ], ListOrder.published);
      expect(sorted.map((s) => s.show.title), <String>['Loud', 'Silent']);
    });

    test('recently followed leads with the show followed last', () {
      final sorted = sortSubscriptions(<Subscription>[
        sub('First', added: DateTime.utc(2026, 1)),
        sub('Last', added: DateTime.utc(2026, 7)),
      ], ListOrder.followed);
      expect(sorted.map((s) => s.show.title), <String>['Last', 'First']);
    });

    test('by title they stay as the server has them, and so do ties', () {
      final served = <Subscription>[
        sub('Nadie sabe nada'),
        sub('Órbita Laika'),
        sub('Zeta'),
      ];
      for (final order in OrderedList.podcasts.orders) {
        expect(
          sortSubscriptions(served, order).map((s) => s.show.title),
          <String>['Nadie sabe nada', 'Órbita Laika', 'Zeta'],
          reason: order.name,
        );
      }
    });
  });

  test('groupByFolder keeps a nested path whole', () {
    // Flattening to the first segment would merge two folders the user
    // made.
    final groups = groupByFolder(<Subscription>[
      Subscription(
        show: const PodcastShow(pid: 'pc-A', title: 'A', sourceType: 'rss'),
        settings: const SubscriptionSettings(folder: 'News/Daily'),
        subscribedAt: DateTime.utc(2026),
      ),
      Subscription(
        show: const PodcastShow(pid: 'pc-B', title: 'B', sourceType: 'rss'),
        settings: const SubscriptionSettings(folder: 'News/Weekly'),
        subscribedAt: DateTime.utc(2026),
      ),
    ]);
    expect(groups.keys, containsAll(<String>['News/Daily', 'News/Weekly']));
  });

  group('the add dialog, filled in,', () {
    FakeRepository found() => FakeRepository()
      ..podcastDirectoryEntries = <PodcastDirectoryEntry>[
        for (var i = 0; i < 15; i++)
          PodcastDirectoryEntry(
            name: 'Pipeweed Economics $i',
            feedUrl: 'https://pony$i.example/feed.xml',
            author: 'Barliman Butterbur',
          ),
      ]
      ..subscribeError = const WaxDeckApiException(
        code: 'feed-unreachable',
        message: 'feed unreachable: connection refused',
        statusCode: 502,
      );
    Finder id(String id) => find.bySemanticsIdentifier(id);

    Future<void> search(WidgetTester tester) async {
      await tester.tap(id(SemanticsIds.podcastAdd));
      await tester.pumpAndSettle();
      await tester.enterText(id(SemanticsIds.podcastSearchField), 'pipeweed');
      await tester.tap(id(SemanticsIds.podcastSearchRun));
      await tester.pumpAndSettle();
    }

    testWidgets('results leave the search field still', (tester) async {
      await _pump(tester, found(), size: const Size(1280, 900));
      await tester.tap(id(SemanticsIds.podcastAdd));
      await tester.pumpAndSettle();
      final field = tester.getTopLeft(id(SemanticsIds.podcastSearchField));
      await tester.tap(find.text('Cancel'));
      await tester.pumpAndSettle();

      await search(tester);
      expect(tester.getTopLeft(id(SemanticsIds.podcastSearchField)), field);
      final byUrl = tester.getRect(id(SemanticsIds.podcastAddByUrl));
      expect(byUrl.top, greaterThan(field.dy));

      await _openUrlPath(tester);
      expect(tester.getTopLeft(id(SemanticsIds.podcastSearchField)), field);
      expect(tester.getRect(id(SemanticsIds.podcastAddByUrl)), byUrl);
    });

    testWidgets('keeps out of the scrollbars', (tester) async {
      await tester.runAsync(loadBundledType);
      await _pump(tester, found(), size: const Size(1280, 600));
      await search(tester);
      expectScrollLanesClear(tester, 'the results');

      await tester.ensureVisible(id(SemanticsIds.podcastAddByUrl));
      await tester.pumpAndSettle();
      await _openUrlPath(tester);
      await tester.enterText(
        find.byKey(const Key('podcast-url-field')),
        'https://dead.example/feed.xml',
      );
      await tester.tap(id(SemanticsIds.podcastSubscribeConfirm));
      await tester.pumpAndSettle();
      expect(
        find.textContaining('own server did not answer').hitTestable(),
        findsOneWidget,
      );
      expectScrollLanesClear(tester, 'the address form');
      await expectTallest(tester);
    }, variant: TargetPlatformVariant.only(TargetPlatform.linux));
  });
}
