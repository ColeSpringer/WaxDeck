import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_riverpod/misc.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/admin/people_providers.dart';
import 'package:waxdeck/src/admin/admin_providers.dart';
import 'package:waxdeck/src/admin/first_run_wizard.dart';
import 'package:waxdeck/src/health/health_controller.dart';
import 'package:waxdeck/src/home/home_shelves.dart';
import 'package:waxdeck/src/organize/organize_screen.dart';
import 'package:waxdeck/src/player/entity_play_state_controller.dart';
import 'package:waxdeck/src/review/review_controller.dart';
import 'package:waxdeck/src/settings/prefs_controller.dart';
import 'package:waxdeck/src/shell/server_health.dart';
import 'package:waxdeck/src/stats/stats_controller.dart';
import 'package:waxdeck/src/sync/server_event_bus.dart';
import 'package:waxdeck/src/sync/sync_binder.dart';
import 'package:waxdeck/src/tools/tool_tasks_provider.dart';
import 'package:waxdeck/src/sync/refresh_pacing.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

import 'app_host.dart';
import 'fakes.dart';

/// A native session with the binder mounted over [engine]'s mirror,
/// signed in as us-1 with [prefs], and the preference document watched.
Future<({ProviderContainer container, SyncEngine engine, FakeRepository repo})>
_bind({
  Prefs prefs = const Prefs(timezone: 'America/Denver'),
  List<ServerSyncPage> serverPages = const [],
  List<ProviderObserver> observers = const [],
  WaxDeckUser user = const WaxDeckUser(id: 'us-1', username: 'admin'),
}) async {
  final db = inMemoryMirrorDatabase();
  addTearDown(db.close);
  final downloads = FakeDownloads();
  addTearDown(downloads.dispose);
  final repo = _CountingRepository()
    ..sessionState = SessionState(authenticated: true, user: user)
    ..prefs = prefs
    ..serverPages.addAll(serverPages);
  final engine = SyncEngine(
    db: db,
    repository: repo,
    channelFactory: deadChannelFactory(),
  );
  addTearDown(engine.dispose);
  final container = appContainer(
    repo: repo,
    downloads: downloads,
    sync: engine,
    mirror: db,
    observers: observers,
  );
  final alive = container.listen(syncBinderProvider, (_, _) {});
  addTearDown(alive.close);
  container.listen(prefsControllerProvider, (_, _) {});
  await container.read(prefsControllerProvider.future);
  return (container: container, engine: engine, repo: repo);
}

/// One play state reported on the user stream, hydrated as the server
/// sends it.
ServerSyncPage _reported(
  String since, {
  String pid = 'tr-A',
  int positionMs = 0,
  bool finished = false,
  int minute = 0,
}) => ServerSyncPage(
  userId: 'us-1',
  events: [
    ServerSyncEvent(
      kind: 'play-state',
      pid: pid,
      playState: PlayState(
        pid: pid,
        positionMs: positionMs,
        played: finished,
        finished: finished,
        playCount: finished ? 1 : 0,
        starred: false,
        updatedAt: DateTime.utc(2026, 10, 1, 12, minute),
      ),
    ),
  ],
  nextSince: since,
);

/// Holds home's shelves open, as a mounted home does.
Future<void> _watchShelves(ProviderContainer container) async {
  for (final shelf in <FutureProvider<HomeShelfItems>>[
    continueListeningShelfProvider,
    recentlyAddedShelfProvider,
    mostPlayedShelfProvider,
  ]) {
    container.listen(shelf, (_, _) {});
    await container.read(shelf.future);
  }
}

/// Holds the stats page's reads open, with a recap and the listen log.
Future<void> _watchStats(ProviderContainer container) async {
  final reads = <ProviderListenable<AsyncValue<Object>>>[
    listeningStatsProvider,
    listeningHeatmapProvider,
    topListProvider,
    yearInReviewProvider(2026),
    listenLogProvider,
  ];
  for (final read in reads) {
    container.listen(read, (_, _) {});
  }
  await container.read(listeningStatsProvider.future);
  await container.read(listeningHeatmapProvider.future);
  await container.read(topListProvider.future);
  await container.read(yearInReviewProvider(2026).future);
  await container.read(listenLogProvider.future);
}

/// How often each of [_watchStats]'s reads was asked.
List<int> _statsReads(FakeRepository repo) => [
  repo.listeningStatsCalls.length,
  repo.heatmapCalls.length,
  repo.topListCalls.length,
  repo.yearInReviewCalls.length,
  repo.listenLogCalls.length,
];

/// Ends a session inside a fake-time test: the pacers' windows and the
/// engine's reconnect are timers, and one left pending fails the test.
Future<void> _signOut(WidgetTester tester, ProviderContainer container) async {
  container.dispose();
  await tester.pump();
}

/// Counts preference reads, which is what a user fan-out costs here,
/// health reads, which is what a health marker's costs, and task reads.
class _CountingRepository extends FakeRepository {
  int prefsReads = 0;
  int healthReads = 0;
  int taskReads = 0;

  /// Answers the next walk from a cursor with a sync-reset.
  bool resetServerNext = false;

  @override
  Future<ServerSyncPage> syncServer({String? since, int? limit}) {
    if (resetServerNext && since != null) {
      resetServerNext = false;
      throw const WaxDeckApiException(
        code: 'sync-reset',
        message: 'the cursor is too old',
        statusCode: 410,
      );
    }
    return super.syncServer(since: since, limit: limit);
  }

  @override
  Future<ToolTaskPage> listToolTasks({String? cursor, int? limit}) {
    taskReads++;
    return super.listToolTasks(cursor: cursor, limit: limit);
  }

  @override
  Future<Prefs> getPrefs() {
    prefsReads++;
    return super.getPrefs();
  }

  @override
  Future<HealthSummary> getLibraryHealth() {
    healthReads++;
    return super.getLibraryHealth();
  }

  int serverHealthReads = 0;

  @override
  Future<ServerHealth> health() {
    serverHealthReads++;
    return super.health();
  }

  int libraryReads = 0;

  @override
  Future<List<LibraryInfo>> listLibraries({bool counts = false}) {
    libraryReads++;
    return super.listLibraries(counts: counts);
  }

  int organizeProfileReads = 0;

  @override
  Future<OrganizeProfiles> listOrganizeProfiles() {
    organizeProfileReads++;
    return super.listOrganizeProfiles();
  }

  /// What the People screen's lists and count asked for, in order.
  final List<String> peopleReads = [];

  @override
  Future<JoinRequestPage> listJoinRequests({
    String? state,
    String? cursor,
    int? limit,
  }) {
    peopleReads.add(limit == 1 ? 'count' : state!);
    return super.listJoinRequests(state: state, cursor: cursor, limit: limit);
  }

  @override
  Future<List<Invite>> listInvites() {
    peopleReads.add('invites');
    return super.listInvites();
  }

  @override
  Future<UserPage> listUsers({String? cursor, int? limit}) {
    peopleReads.add('accounts');
    return super.listUsers(cursor: cursor, limit: limit);
  }

  int entityReads = 0;

  @override
  Future<EntityPlayState> getEntityPlayState(String pid) {
    entityReads++;
    return super.getEntityPlayState(pid);
  }

  int reviewStatsReads = 0;

  @override
  Future<ReviewStats> getReviewStats() {
    reviewStatsReads++;
    return super.getReviewStats();
  }
}

/// The user stream on native is walked by the sync engine, which mirrors
/// play states and publishes every event it walks. The surfaces that ride
/// the stream refresh through the user fan-out, which web runs on every
/// user invalidation - so native has to run it for every kind as well, not
/// only for the kinds its mirror stores.
void main() {
  test('a preference another device changed arrives', () async {
    final db = inMemoryMirrorDatabase();
    addTearDown(db.close);
    final downloads = FakeDownloads();
    addTearDown(downloads.dispose);
    final repo = FakeRepository()
      ..sessionState = const SessionState(
        authenticated: true,
        user: WaxDeckUser(id: 'us-1', username: 'admin'),
      )
      ..prefs = const Prefs(timezone: 'America/Denver')
      ..serverPages.addAll(const <ServerSyncPage>[
        // The first walk mints the cursor; what follows it is news.
        ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
        ServerSyncPage(
          userId: 'us-1',
          events: [
            ServerSyncEvent(
              kind: 'prefs',
              prefs: Prefs(timezone: 'Europe/Madrid'),
            ),
          ],
          nextSince: 'scur-2',
        ),
      ]);
    final engine = SyncEngine(
      db: db,
      repository: repo,
      channelFactory: deadChannelFactory(),
    );
    addTearDown(engine.dispose);
    final container = appContainer(
      repo: repo,
      downloads: downloads,
      mirror: db,
      sync: engine,
    );
    final alive = container.listen(syncBinderProvider, (_, _) {});
    addTearDown(alive.close);
    container.listen(prefsControllerProvider, (_, _) {});
    await container.read(prefsControllerProvider.future);
    await engine.pullServer();

    repo.prefs = const Prefs(timezone: 'Europe/Madrid');
    await engine.pullServer();
    await pumpEventQueue();
    final loaded = await container.read(prefsControllerProvider.future);

    expect(loaded.timezone, 'Europe/Madrid');
  });

  test('the session names whose waiting patch goes out', () async {
    // Patches are kept per account; a session that named nobody would
    // leave its own account's waiting for good.
    final b = await _bind();
    await b.engine.queuePrefsPatch({'locale': 'es'}, owner: 'us-1');

    await b.engine.flushOutbox();

    expect(b.repo.prefs.locale, 'es');
  });

  testWidgets('a walk that lost its place refreshes what the session holds', (
    tester,
  ) async {
    // What fell between the cursor and the one minted in its stead was
    // never walked, so nothing can say what moved: the session reads its
    // surfaces again, as it does on web.
    final b = await _bind();
    final repo = b.repo as _CountingRepository;
    await b.engine.pullServer();
    await b.engine.pullServer();
    final reads = repo.prefsReads;

    repo.resetServerNext = true;
    await b.engine.pullServer();
    await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));

    expect(repo.resetServerNext, isFalse, reason: 'the walk was reset');
    expect(repo.prefsReads, reads + 1);
    await _signOut(tester, b.container);
  });

  group("home's review count", () {
    /// A session with the count held, as the sidebar holds it, read once.
    Future<(ProviderContainer, SyncEngine, _CountingRepository)> held(
      List<ServerSyncPage> pages,
    ) async {
      final b = await _bind(
        serverPages: [
          const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
          ...pages,
        ],
      );
      b.container.listen(pendingReviewCountProvider, (_, _) {});
      await b.container.read(pendingReviewCountProvider.future);
      await b.engine.pullServer();
      return (b.container, b.engine, b.repo as _CountingRepository);
    }

    testWidgets('is not read again for a play state, which is a user pass', (
      tester,
    ) async {
      final (container, engine, repo) = await held([
        _reported('scur-2', minute: 1),
      ]);
      final (count, prefs) = (repo.reviewStatsReads, repo.prefsReads);

      await engine.pullServer();
      await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));

      expect(repo.prefsReads, prefs + 1, reason: 'the user pass ran');
      expect(repo.reviewStatsReads, count);
      await _signOut(tester, container);
    });

    testWidgets('is read again for a review marker', (tester) async {
      final (container, engine, repo) = await held(const [
        ServerSyncPage(
          userId: 'us-1',
          events: [ServerSyncEvent(kind: 'review', pid: 'rv-1')],
          nextSince: 'scur-2',
        ),
      ]);
      final count = repo.reviewStatsReads;

      await engine.pullServer();
      await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));

      expect(repo.reviewStatsReads, count + 1);
      await _signOut(tester, container);
    });

    testWidgets('is read again once a walk lost its place', (tester) async {
      final (container, engine, repo) = await held(const []);
      await engine.pullServer();
      final count = repo.reviewStatsReads;

      repo.resetServerNext = true;
      await engine.pullServer();
      await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));

      expect(repo.resetServerNext, isFalse, reason: 'the walk was reset');
      expect(repo.reviewStatsReads, count + 1);
      await _signOut(tester, container);
    });
  });

  group('the count beside Tasks', () {
    /// A session with the count held, as the sidebar holds it, read once.
    Future<(ProviderContainer, SyncEngine, _CountingRepository)> held(
      List<ServerSyncPage> pages,
    ) async {
      final b = await _bind(
        serverPages: [
          const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
          ...pages,
        ],
      );
      b.container.listen(activeTasksCountProvider, (_, _) {});
      await b.container.read(activeTasksCountProvider.future);
      await b.engine.pullServer();
      return (b.container, b.engine, b.repo as _CountingRepository);
    }

    ServerSyncPage marker(String kind) => ServerSyncPage(
      userId: 'us-1',
      events: [ServerSyncEvent(kind: kind, pid: 'tk-1')],
      nextSince: 'scur-2',
    );

    for (final kind in ['task', 'job']) {
      testWidgets('is read again for a $kind marker', (tester) async {
        final (container, engine, repo) = await held([marker(kind)]);
        final count = repo.activeTaskCountReads;

        await engine.pullServer();
        await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));

        expect(repo.activeTaskCountReads, count + 1);
        await _signOut(tester, container);
      });
    }

    testWidgets('is not read again for progress nor for a play state', (
      tester,
    ) async {
      final (container, engine, repo) = await held([
        marker('task-progress'),
        _reported('scur-3', minute: 1),
      ]);
      final count = repo.activeTaskCountReads;

      for (var i = 0; i < 2; i++) {
        await engine.pullServer();
        await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));
      }

      expect(repo.serverPages, isEmpty, reason: 'both pages were walked');
      expect(repo.activeTaskCountReads, count);
      await _signOut(tester, container);
    });

    testWidgets('is read again once a walk lost its place', (tester) async {
      final (container, engine, repo) = await held(const []);
      await engine.pullServer();
      final count = repo.activeTaskCountReads;

      repo.resetServerNext = true;
      await engine.pullServer();
      await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));

      expect(repo.resetServerNext, isFalse, reason: 'the walk was reset');
      expect(repo.activeTaskCountReads, count + 1);
      await _signOut(tester, container);
    });
  });

  group('the People screen', () {
    ServerSyncPage marker(String kind) => ServerSyncPage(
      userId: 'us-1',
      events: [ServerSyncEvent(kind: kind)],
      nextSince: 'scur-2',
    );

    /// A session with every list and the count held, each read once.
    Future<(ProviderContainer, SyncEngine, _CountingRepository)> held(
      List<ServerSyncPage> pages,
    ) async {
      final b = await _bind(
        serverPages: [
          const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
          ...pages,
        ],
      );
      final repo = b.repo as _CountingRepository;
      repo
        ..fileJoinRequest('pippin')
        ..fileJoinRequest('merry');
      for (final read in <ProviderListenable<AsyncValue<Object>>>[
        joinRequestsProvider,
        declinedRequestsProvider,
        invitesProvider,
        accountsProvider,
        waitingPeopleProvider,
      ]) {
        b.container.listen(read, (_, _) {});
      }
      await b.container.read(joinRequestsProvider.future);
      await b.container.read(declinedRequestsProvider.future);
      await b.container.read(invitesProvider.future);
      await b.container.read(accountsProvider.future);
      await b.container.read(waitingPeopleProvider.future);
      await b.engine.pullServer();
      return (b.container, b.engine, repo);
    }

    testWidgets("takes another administrator's decision off the list and the "
        'count, with one read of each', (tester) async {
      final (container, engine, repo) = await held([marker('people')]);
      expect(container.read(waitingPeopleProvider).value, 2);
      repo.decideJoinRequest(
        repo.joinRequestsById['jr-FAKE0']!,
        JoinRequestState.declined,
      );
      repo.peopleReads.clear();

      await engine.pullServer();
      await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));

      expect(repo.peopleReads..sort(), [
        'accounts',
        'count',
        'declined',
        'invites',
        'waiting',
      ]);
      expect(
        container.read(joinRequestsProvider).value!.rows.map((r) => r.username),
        ['merry'],
      );
      expect(
        container
            .read(declinedRequestsProvider)
            .value!
            .rows
            .map((r) => r.username),
        ['pippin'],
      );
      expect(container.read(waitingPeopleProvider).value, 1);
      await _signOut(tester, container);
    });

    testWidgets('is not read again for a review or a play state', (
      tester,
    ) async {
      final (container, engine, repo) = await held([
        marker('review'),
        _reported('scur-3', minute: 1),
      ]);
      repo.peopleReads.clear();
      for (var i = 0; i < 2; i++) {
        await engine.pullServer();
        await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));
      }
      expect(repo.serverPages, isEmpty, reason: 'both pages were walked');
      expect(repo.peopleReads, isEmpty);
      await _signOut(tester, container);
    });

    testWidgets('is read again once a walk lost its place', (tester) async {
      final (container, engine, repo) = await held(const []);
      await engine.pullServer();
      repo.peopleReads.clear();

      repo.resetServerNext = true;
      await engine.pullServer();
      await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));

      expect(repo.resetServerNext, isFalse, reason: 'the walk was reset');
      expect(repo.peopleReads, hasLength(5));
      await _signOut(tester, container);
    });
  });

  testWidgets('a play-state change refreshes the user surfaces once', (
    tester,
  ) async {
    // Hinted by both the mirror's play-state signal and the event itself,
    // it would run the fan-out again at the end of the pacing window.
    final b = await _bind(
      serverPages: [
        const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
        ServerSyncPage(
          userId: 'us-1',
          events: [
            ServerSyncEvent(
              kind: 'play-state',
              pid: 'tr-A',
              playState: const PlayState(
                pid: 'tr-A',
                positionMs: 1000,
                played: false,
                finished: false,
                playCount: 0,
                starred: false,
              ),
            ),
          ],
          nextSince: 'scur-2',
        ),
      ],
    );
    await b.engine.pullServer();
    final reads = (b.repo as _CountingRepository).prefsReads;

    await b.engine.pullServer();
    await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));

    expect((b.repo as _CountingRepository).prefsReads, reads + 1);
    await _signOut(tester, b.container);
  });

  testWidgets('a listen another device reported reads the stats again', (
    tester,
  ) async {
    // Listens are what the stats count, and they arrive on the user
    // stream as the play state they moved.
    final b = await _bind(
      serverPages: [
        const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
        _reported('scur-2', finished: true),
      ],
    );
    await _watchStats(b.container);
    await b.engine.pullServer();
    final repo = b.repo;
    final (stats, heatmap, top, recap) = (
      repo.listeningStatsCalls.length,
      repo.heatmapCalls.length,
      repo.topListCalls.length,
      repo.yearInReviewCalls.length,
    );

    await b.engine.pullServer();
    await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));

    expect(repo.listeningStatsCalls, hasLength(stats + 1));
    expect(repo.heatmapCalls, hasLength(heatmap + 1));
    expect(repo.topListCalls, hasLength(top + 1));
    expect(repo.yearInReviewCalls, hasLength(recap + 1), reason: 'the recap');
    await _signOut(tester, b.container);
  });

  testWidgets('a listens marker reads the stats, the open recap and the '
      'listen log again, and none of the other user surfaces', (tester) async {
    // A listen that crosses no played threshold moves no play state; the
    // server marks it on its own.
    final b = await _bind(
      serverPages: [
        const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
        const ServerSyncPage(
          userId: 'us-1',
          events: [ServerSyncEvent(kind: 'listens')],
          nextSince: 'scur-2',
        ),
      ],
    );
    await _watchStats(b.container);
    await b.engine.pullServer();
    final repo = b.repo as _CountingRepository;
    final before = _statsReads(repo);
    final prefs = repo.prefsReads;

    await b.engine.pullServer();
    await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));

    expect(_statsReads(repo), [for (final n in before) n + 1]);
    expect(repo.prefsReads, prefs, reason: 'no user pass');
    await _signOut(tester, b.container);
  });

  testWidgets('a walk that lost its place reads the listen log again', (
    tester,
  ) async {
    // A listens marker may have been in what the walk lost.
    final b = await _bind();
    await _watchStats(b.container);
    await b.engine.pullServer();
    await b.engine.pullServer();
    final repo = b.repo as _CountingRepository;
    final log = repo.listenLogCalls.length;

    repo.resetServerNext = true;
    await b.engine.pullServer();
    await tester.pump(kUserRefreshWindow + const Duration(seconds: 1));

    expect(repo.listenLogCalls, hasLength(log + 1));
    await _signOut(tester, b.container);
  });

  test('a bookmarks event refreshes none of the user surfaces', () async {
    // The mirror stores the book's list and says so itself; nothing in
    // the user fan-out reads bookmarks.
    final b = await _bind(
      serverPages: [
        const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
        ServerSyncPage(
          userId: 'us-1',
          events: [
            ServerSyncEvent(
              kind: 'bookmarks',
              pid: 'bk-A',
              bookmarks: [
                Bookmark(
                  id: 'bm-01JZX5N8QW3F4V9T2B7KD3M9R6',
                  positionMs: 1000,
                  createdAt: DateTime.utc(2026, 9, 1),
                ),
              ],
            ),
          ],
          nextSince: 'scur-2',
        ),
      ],
    );
    await b.engine.pullServer();
    final reads = (b.repo as _CountingRepository).prefsReads;

    await b.engine.pullServer();
    await Future<void>.delayed(const Duration(milliseconds: 1500));

    expect((b.repo as _CountingRepository).prefsReads, reads);
  });

  test(
    'a task-progress marker refreshes the tasks and none of the user surfaces',
    () async {
      // A long task reports every five percent; the user fan-out on each
      // would refetch every open list for the length of it.
      final b = await _bind(
        serverPages: [
          const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
          const ServerSyncPage(
            userId: 'us-1',
            events: [ServerSyncEvent(kind: 'task-progress', pid: 'tk-1')],
            nextSince: 'scur-2',
          ),
        ],
      );
      b.container.listen(toolTasksProvider, (_, _) {});
      await b.container.read(toolTasksProvider.future);
      await b.engine.pullServer();
      final repo = b.repo as _CountingRepository;
      final (prefs, tasks) = (repo.prefsReads, repo.taskReads);

      await b.engine.pullServer();
      await Future<void>.delayed(const Duration(milliseconds: 1500));

      expect(repo.taskReads, tasks + 1);
      expect(repo.prefsReads, prefs);
    },
  );

  test(
    'a stream that lost its place refreshes every surface it feeds',
    () async {
      // What fell between the lost cursor and the fresh one is gone, so
      // nothing per-kind can say what to refresh.
      // That includes what the server says of itself: an engine that
      // went away or came back in the gap left its marker there too.
      final b = await _bind();
      b.container
        ..listen(adminJobsProvider, (_, _) {})
        ..listen(healthProvider, (_, _) {})
        ..listen(serverHealthProvider, (_, _) {});
      await b.container.read(adminJobsProvider.future);
      await b.container.read(healthProvider.future);
      await b.container.read(serverHealthProvider.future);
      final repo = b.repo as _CountingRepository;
      final (prefs, jobs, health, server) = (
        repo.prefsReads,
        repo.jobReads,
        repo.healthReads,
        repo.serverHealthReads,
      );

      b.container.read(serverEventBusProvider).reset();
      await Future<void>.delayed(const Duration(milliseconds: 1500));

      expect(repo.prefsReads, prefs + 1);
      expect(repo.jobReads, jobs + 1);
      expect(repo.healthReads, health + 1);
      expect(repo.serverHealthReads, server + 1);
    },
  );

  test(
    'a job marker refreshes the jobs and none of the user surfaces',
    () async {
      // A running scan announces every five percent and its message
      // every fifteen seconds; running the user fan-out for each would
      // refetch every open list on every admin client for the length of
      // the scan.
      final b = await _bind(
        serverPages: [
          const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
          const ServerSyncPage(
            userId: 'us-1',
            events: [ServerSyncEvent(kind: 'job', pid: 'jb-1')],
            nextSince: 'scur-2',
          ),
        ],
      );
      b.container.listen(adminJobsProvider, (_, _) {});
      await b.container.read(adminJobsProvider.future);
      await b.engine.pullServer();
      final repo = b.repo as _CountingRepository;
      final prefs = repo.prefsReads;
      final jobs = repo.jobReads;

      await b.engine.pullServer();
      await Future<void>.delayed(const Duration(milliseconds: 1500));

      expect(repo.jobReads, jobs + 1);
      expect(repo.prefsReads, prefs);
    },
  );

  test(
    'a health marker refreshes health and none of the user surfaces',
    () async {
      final b = await _bind(
        serverPages: [
          const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
          const ServerSyncPage(
            userId: 'us-1',
            events: [ServerSyncEvent(kind: 'health')],
            nextSince: 'scur-2',
          ),
        ],
      );
      b.container.listen(healthProvider, (_, _) {});
      await b.container.read(healthProvider.future);
      await b.engine.pullServer();
      final repo = b.repo as _CountingRepository;
      final prefs = repo.prefsReads;
      final health = repo.healthReads;

      await b.engine.pullServer();
      await Future<void>.delayed(const Duration(milliseconds: 1500));

      expect(repo.healthReads, health + 1);
      expect(repo.prefsReads, prefs);
    },
  );

  test('a server marker re-reads what the server says of itself and none of '
      'the user surfaces', () async {
    final b = await _bind(
      serverPages: [
        const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
        const ServerSyncPage(
          userId: 'us-1',
          events: [ServerSyncEvent(kind: 'server')],
          nextSince: 'scur-2',
        ),
      ],
    );
    final repo = b.repo as _CountingRepository
      ..serverStreaming = const ServerStreaming(
        configured: true,
        connected: true,
      );
    b.container.listen(serverHealthProvider, (_, _) {});
    await b.container.read(serverHealthProvider.future);
    await b.engine.pullServer();
    final prefs = repo.prefsReads;
    final server = repo.serverHealthReads;

    // The engine went away.
    repo.serverStreaming = const ServerStreaming(
      configured: true,
      connected: false,
    );
    await b.engine.pullServer();
    await Future<void>.delayed(const Duration(milliseconds: 100));

    expect(repo.serverHealthReads, server + 1);
    expect(
      (await b.container.read(serverHealthProvider.future))
          .streaming
          ?.connected,
      isFalse,
    );
    expect(repo.prefsReads, prefs);
  });

  test(
    'a libraries marker refreshes the libraries and none of the user surfaces',
    () async {
      final b = await _bind(
        serverPages: [
          const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
          const ServerSyncPage(
            userId: 'us-1',
            events: [ServerSyncEvent(kind: 'libraries')],
            nextSince: 'scur-2',
          ),
        ],
      );
      b.container.listen(libraryCountsProvider, (_, _) {});
      await b.container.read(libraryCountsProvider.future);
      await b.engine.pullServer();
      final repo = b.repo as _CountingRepository;
      final prefs = repo.prefsReads;
      final libraries = repo.libraryReads;

      await b.engine.pullServer();
      await Future<void>.delayed(const Duration(milliseconds: 1500));

      expect(repo.libraryReads, libraries + 1);
      expect(repo.prefsReads, prefs);
    },
  );

  test('a libraries marker reads the organize profiles again, which count '
      'the managed libraries', () async {
    final b = await _bind(
      serverPages: [
        const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
        const ServerSyncPage(
          userId: 'us-1',
          events: [ServerSyncEvent(kind: 'libraries')],
          nextSince: 'scur-2',
        ),
      ],
    );
    b.container.listen(organizeProfilesProvider, (_, _) {});
    await b.container.read(organizeProfilesProvider.future);
    await b.engine.pullServer();
    final repo = b.repo as _CountingRepository;
    final reads = repo.organizeProfileReads;

    await b.engine.pullServer();
    await Future<void>.delayed(const Duration(milliseconds: 1500));

    expect(repo.organizeProfileReads, reads + 1);
  });

  group('the libraries\' item counts', () {
    Future<void> settle(WidgetTester tester) async {
      for (var i = 0; i < 6; i++) {
        await tester.pump(const Duration(milliseconds: 10));
      }
    }

    LibraryInfo library(int items) =>
        LibraryInfo(pid: 'lb-1', name: 'Music', itemCount: items);

    testWidgets('are read once a run of catalog changes goes quiet, so a '
        'scan\'s items show without a library marker', (tester) async {
      final b = await _bind();
      b.repo.libraries.add(library(0));
      b.container.listen(libraryCountsProvider, (_, _) {});
      expect(
        (await b.container.read(libraryCountsProvider.future)).single.itemCount,
        0,
      );
      int countReads() => b.repo.listLibrariesCalls.where((c) => c).length;
      final reads = countReads();

      b.repo.libraries[0] = library(40);
      for (var hint = 0; hint < 10; hint++) {
        await b.engine.pullCatalog();
        await tester.pump(const Duration(seconds: 1));
      }
      await tester.pump(kCatalogRefreshWindow + const Duration(seconds: 1));

      expect(countReads(), reads + 1, reason: 'one read for the run');
      expect(
        (await b.container.read(libraryCountsProvider.future)).single.itemCount,
        40,
      );
      await _signOut(tester, b.container);
    });

    testWidgets('keep the first-run tour off the scan step once a swept '
        'scan has landed its items', (tester) async {
      final b = await _bind(
        user: const WaxDeckUser(
          id: 'us-1',
          username: 'admin',
          roles: ['admin'],
        ),
      );
      b.repo.healthSummary = const HealthSummary(
        score: 0,
        totalItems: 0,
        evaluatedItems: 0,
        warmingUp: true,
      );
      b.container.listen(firstRunWizardProvider, (_, _) {});
      await settle(tester);
      expect(b.container.read(firstRunWizardProvider), FirstRunStep.addLibrary);

      // The library is declared with nothing read yet: the counts cache a
      // zero, and the tour offers the scan.
      b.repo.libraries.add(library(0));
      b.container.invalidate(librariesProvider);
      await settle(tester);
      expect(b.container.read(firstRunWizardProvider), FirstRunStep.scan);

      // A scan outside the dashboard lands its items and is swept from
      // Tasks. Nothing invalidates the counts by hand.
      b.repo.libraries[0] = library(40);
      await b.engine.pullCatalog();
      await tester.pump(kCatalogRefreshWindow + const Duration(seconds: 1));
      await settle(tester);

      expect(b.container.read(firstRunWizardProvider), FirstRunStep.warming);
      await _signOut(tester, b.container);
    });
  });

  group('home\'s library probe', () {
    const item = 'tr-01JZX5N8QW3F4V9T2B7KDHOME01';

    testWidgets('is asked once a run of catalog changes goes quiet, not '
        'on every pass', (tester) async {
      // A scan reports a change about once a second, and the probe was one
      // of the reads every pass cost an open home.
      final b = await _bind();
      b.repo.libraryItems.add(testItem(item));
      b.container.listen(libraryHasAnythingProvider, (_, _) {});
      expect(await b.container.read(libraryHasAnythingProvider.future), isTrue);
      final reads = b.repo.listItemsCalls.length;

      for (var hint = 0; hint < 10; hint++) {
        await b.engine.pullCatalog();
        await tester.pump(const Duration(seconds: 1));
      }
      await tester.pump(kCatalogRefreshWindow + const Duration(seconds: 1));

      expect(b.repo.listItemsCalls.length, reads + 1);
      await _signOut(tester, b.container);
    });

    testWidgets('a run that goes quiet over the probe\'s first read asks '
        'again once it lands', (tester) async {
      // A first read still out when the run goes quiet may have started
      // before the run's last change. The app's root container tracks
      // first builds; so does this one.
      final b = await _bind(observers: [FirstBuildObserver()]);
      b.repo.libraryItems.add(testItem(item));
      final gate = Completer<void>();
      b.repo.listItemsGate = gate;
      b.container.listen(libraryHasAnythingProvider, (_, _) {});
      await tester.pump();
      await b.engine.pullCatalog();
      await tester.pump(kCatalogRefreshWindow + const Duration(seconds: 1));
      final reads = b.repo.listItemsCalls.length;

      b.repo.listItemsGate = null;
      gate.complete();
      await tester.pump();
      await tester.pump(kCatalogRefreshWindow + const Duration(seconds: 1));

      expect(b.repo.listItemsCalls.length, greaterThan(reads));
      await _signOut(tester, b.container);
    });

    testWidgets('finds a library that emptied once its changes go quiet', (
      tester,
    ) async {
      // A scan that finds its files gone, or a delete made on another
      // device, arrives as catalog changes like any other: the library
      // can empty under a probe that said it held something.
      final b = await _bind();
      b.repo.libraryItems.add(testItem(item));
      b.container.listen(libraryHasAnythingProvider, (_, _) {});
      expect(await b.container.read(libraryHasAnythingProvider.future), isTrue);

      b.repo.libraryItems.clear();
      await b.engine.pullCatalog();
      await tester.pump(kCatalogRefreshWindow + const Duration(seconds: 1));

      expect(
        await b.container.read(libraryHasAnythingProvider.future),
        isFalse,
      );
      await _signOut(tester, b.container);
    });

    test(
      'is asked again by a catalog change while the library reads empty',
      () async {
        // The first-run state ends when a first scan or upload lands, and
        // that arrives as a catalog change.
        final b = await _bind();
        b.container.listen(libraryHasAnythingProvider, (_, _) {});
        expect(
          await b.container.read(libraryHasAnythingProvider.future),
          isFalse,
        );

        b.repo.libraryItems.add(testItem(item));
        await b.engine.pullCatalog();
        await Future<void>.delayed(const Duration(milliseconds: 1500));

        expect(
          await b.container.read(libraryHasAnythingProvider.future),
          isTrue,
        );
      },
    );

    test('is asked again when the libraries change', () async {
      // A library added, restored or taken away can change the answer
      // either way.
      final b = await _bind(
        serverPages: [
          const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
          const ServerSyncPage(
            userId: 'us-1',
            events: [ServerSyncEvent(kind: 'libraries')],
            nextSince: 'scur-2',
          ),
        ],
      );
      b.repo.libraryItems.add(testItem(item));
      b.container.listen(libraryHasAnythingProvider, (_, _) {});
      await b.container.read(libraryHasAnythingProvider.future);
      await b.engine.pullServer();
      final reads = b.repo.listItemsCalls.length;

      await b.engine.pullServer();
      await Future<void>.delayed(const Duration(milliseconds: 1500));

      expect(b.repo.listItemsCalls.length, reads + 1);
    });
  });

  group('home under a busy stream', () {
    testWidgets('a play-state report that only moves the position refetches '
        'no shelf', (tester) async {
      // A player checkpoints every few seconds, and each one came back as
      // a report that refetched every shelf of an open home.
      final b = await _bind(
        serverPages: [
          const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
          _reported('scur-2', positionMs: 1000, minute: 1),
          _reported('scur-3', positionMs: 6000, minute: 2),
        ],
      );
      final repo = b.repo as _CountingRepository;
      await _watchShelves(b.container);
      await b.engine.pullServer();
      // The first report of an item can put it on a shelf, so it hints.
      await b.engine.pullServer();
      await tester.pump(const Duration(seconds: 6));
      final (browses, prefs) = (repo.browseCalls.length, repo.prefsReads);

      await b.engine.pullServer();
      await tester.pump(const Duration(seconds: 6));

      expect(repo.browseCalls.length, browses);
      expect(repo.prefsReads, prefs, reason: 'no user pass at all');
      await _signOut(tester, b.container);
    });

    testWidgets('a report that finishes the item refetches the shelves', (
      tester,
    ) async {
      final b = await _bind(
        serverPages: [
          const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
          _reported('scur-2', positionMs: 1000, minute: 1),
          _reported('scur-3', positionMs: 214000, finished: true, minute: 2),
        ],
      );
      final repo = b.repo as _CountingRepository;
      await _watchShelves(b.container);
      await b.engine.pullServer();
      await b.engine.pullServer();
      await tester.pump(const Duration(seconds: 6));
      final (browses, prefs) = (repo.browseCalls.length, repo.prefsReads);

      await b.engine.pullServer();
      await tester.pump(const Duration(seconds: 6));

      expect(repo.browseCalls.length, greaterThan(browses));
      expect(repo.prefsReads, prefs + 1);
      await _signOut(tester, b.container);
    });

    testWidgets('an artist starred elsewhere refreshes the entity rows and '
        'no shelf', (tester) async {
      final b = await _bind(
        serverPages: [
          const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
          const ServerSyncPage(
            userId: 'us-1',
            events: [ServerSyncEvent(kind: 'entity-state', pid: 'ar-1')],
            nextSince: 'scur-2',
          ),
        ],
      );
      final repo = b.repo as _CountingRepository;
      await _watchShelves(b.container);
      final star = entityPlayStateControllerProvider('ar-1');
      b.container.listen(star, (_, _) {});
      await b.container.read(star.future);
      await b.engine.pullServer();
      final (browses, prefs, entities) = (
        repo.browseCalls.length,
        repo.prefsReads,
        repo.entityReads,
      );

      await b.engine.pullServer();
      await tester.pump(const Duration(seconds: 6));

      expect(repo.entityReads, entities + 1);
      expect(repo.browseCalls.length, browses);
      expect(repo.prefsReads, prefs);
      await _signOut(tester, b.container);
    });

    testWidgets('a scan costs one pass per window, not one per hint', (
      tester,
    ) async {
      // A running scan reports a catalog change about once a second, and
      // home refetched every shelf for each one.
      final b = await _bind();
      b.repo.libraryItems.add(testItem('tr-01JZX5N8QW3F4V9T2B7KDSCAN01'));
      await _watchShelves(b.container);
      int passes() => b.repo.browseCalls
          .where((call) => call.list == DiscoveryList.recentlyAdded)
          .length;
      final before = passes();

      for (var hint = 0; hint < 10; hint++) {
        await b.engine.pullCatalog();
        await tester.pump(const Duration(seconds: 1));
      }
      await tester.pump(const Duration(seconds: 6));

      // The leading pass, then at most one trailing pass per 5 s window
      // across the ten seconds the hints arrived over.
      expect(passes() - before, inInclusiveRange(2, 3));
      await _signOut(tester, b.container);
    });
  });
}
