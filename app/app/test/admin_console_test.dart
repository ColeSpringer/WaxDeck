import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/admin/admin_console.dart';
import 'package:waxdeck/src/admin/admin_providers.dart';
import 'package:waxdeck/src/admin/dashboard_screen.dart';
import 'package:waxdeck/src/admin/genres_screen.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'wax_finders.dart';

/// An administrator's session, which is what the console frame asks for
/// before it draws anything. Only the tests that mount the frame plant
/// one: the dashboard hands its whole page to the first-run wizard on a
/// server with an empty library, so a session the test does not need
/// changes what the screen under it is.
const _admin = WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']);

/// Holds the console's one-shot writes until [release], counting them.
class _HeldWrites extends FakeRepository {
  final release = Completer<void>();
  var backupsAsked = 0;
  var normalizesAsked = 0;

  @override
  Future<Backup> createBackup({BackupPlan? plan}) async {
    backupsAsked++;
    await release.future;
    return super.createBackup(plan: plan);
  }

  @override
  Future<ToolTask> normalizeGenres({bool dryRun = false}) async {
    normalizesAsked++;
    await release.future;
    return super.normalizeGenres(dryRun: dryRun);
  }
}

ProviderContainer _container(FakeRepository repo, {WaxDeckUser? user}) {
  if (user != null) {
    repo.sessionState = SessionState(authenticated: true, user: user);
  }
  return appContainer(repo: repo);
}

Future<void> _pump(
  WidgetTester tester,
  ProviderContainer container,
  Widget screen, {
  Size size = const Size(1280, 1600),
  String? at,
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await pumpApp(tester, screen, container: container, at: at);
}

void main() {
  group('the section list', () {
    test('claims a location by the longest declared prefix', () {
      // The dashboard's own location is a prefix of every other one, so
      // it wins only when nothing longer matches. A drill-in keeps its
      // section lit.
      expect(AdminSection.forLocation(WaxRoute.admin), AdminSection.dashboard);
      expect(AdminSection.forLocation(WaxRoute.trash), AdminSection.trash);
      expect(
        AdminSection.forLocation(WaxRoute.healthRule('missing-artwork')),
        AdminSection.health,
      );
      expect(
        AdminSection.forLocation(WaxRoute.adminSettings),
        AdminSection.settings,
      );
      // Not a console location at all.
      expect(AdminSection.forLocation(WaxRoute.home), isNull);
    });

    test('every section names a location the router declares', () {
      // A section pointing nowhere is a link to a 404; the route table
      // test covers the other direction.
      for (final section in AdminSection.values) {
        expect(section.location, startsWith(WaxRoute.admin));
      }
    });
  });

  testWidgets('the console draws its section list where there is room', (
    tester,
  ) async {
    final container = _container(FakeRepository(), user: _admin);
    await _pump(
      tester,
      container,
      const AdminConsole(location: WaxRoute.trash, child: SizedBox.shrink()),
    );

    expect(
      find.bySemanticsIdentifier(SemanticsIds.adminConsole),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(AdminSection.trash.semanticsId),
      findsOneWidget,
    );
    expect(find.text('Libraries'), findsOneWidget);
    expect(find.byType(WaxInkTappable), findsWidgets);
    expect(find.byType(WaxHairline), findsOneWidget);
  });

  testWidgets('the console refuses an account without the role', (
    tester,
  ) async {
    // In the frame's own build rather than in a redirect. Every console
    // location is shareable and the web build puts it in the URL, so a
    // member following a pasted link used to get the whole console with
    // panels that all answer 403; a redirect would land them elsewhere
    // without saying why, which reads as a broken link.
    final container = _container(
      FakeRepository(),
      user: const WaxDeckUser(id: 'us-2', username: 'sam', roles: ['user']),
    );
    await _pump(
      tester,
      container,
      const AdminConsole(location: WaxRoute.trash, child: SizedBox.shrink()),
    );

    expect(
      find.bySemanticsIdentifier(SemanticsIds.adminForbidden),
      findsOneWidget,
    );
    // A title naming who may, and the next step.
    expect(find.text('This area is for administrators'), findsOneWidget);
    expect(
      find.text('Ask an administrator if you need something here.'),
      findsOneWidget,
    );
    expect(find.bySemanticsIdentifier(SemanticsIds.adminConsole), findsNothing);
    expect(
      find.bySemanticsIdentifier(AdminSection.trash.semanticsId),
      findsNothing,
      reason: 'a list of rows that all refuse is worse than one sentence',
    );
  });

  testWidgets('waits for the session before it refuses anyone', (tester) async {
    // Until the session answers nobody is an administrator yet, and
    // refusing on that showed every administrator the refusal first.
    final repo = FakeRepository()..getSessionGate = Completer<void>();
    final container = _container(repo, user: _admin);
    tester.view.physicalSize = const Size(1280, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await mountApp(
      tester,
      const AdminConsole(location: WaxRoute.trash, child: SizedBox.shrink()),
      container: container,
    );
    await tester.pump();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.adminForbidden),
      findsNothing,
    );
    expect(find.byType(SkeletonShapes), findsOneWidget);

    repo.getSessionGate!.complete();
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.adminConsole),
      findsOneWidget,
    );
  });

  // Through the real table: a stub child carries no `ModalBarrier`, and
  // the barrier is what erased the section list from the semantics tree.
  testWidgets('the section list is exposed beside a routed page', (
    tester,
  ) async {
    final container = appContainer(
      repo: FakeRepository(
        sessionState: const SessionState(
          authenticated: true,
          user: WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']),
        ),
      ),
    );
    // The e2e viewport.
    tester.view.physicalSize = const Size(1280, 720);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);

    await pumpWholeApp(tester, container: container);
    container.read(routerProvider).go(WaxRoute.admin);
    await tester.pumpAndSettle();

    for (final section in AdminSection.values) {
      expect(
        find.bySemanticsIdentifier(section.semanticsId),
        findsOneWidget,
        reason: '${section.name} must be reachable from the console',
      );
    }
  });

  testWidgets("a row tap from a view of the row's own page is a move", (
    tester,
  ) async {
    // Who waits is a section in the query: the People row leaves it, and
    // back returns to it rather than to an earlier visit to everybody.
    final container = appContainer(
      repo: FakeRepository(
        sessionState: const SessionState(authenticated: true, user: _admin),
      ),
    );
    tester.view.physicalSize = const Size(1280, 720);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpWholeApp(tester, container: container);
    final router = container.read(routerProvider);
    String at() => router.routerDelegate.currentConfiguration.uri.toString();
    router.go(WaxRoute.people);
    await tester.pumpAndSettle();
    router.go(WaxRoute.peopleRequests);
    await tester.pumpAndSettle();

    await tester.tap(
      find.bySemanticsIdentifier(AdminSection.people.semanticsId),
    );
    await tester.pumpAndSettle();
    expect(at(), WaxRoute.people);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.navBack));
    await tester.pumpAndSettle();
    expect(at(), WaxRoute.peopleRequests);
  });

  testWidgets('below sidebar width the console is the page alone', (
    tester,
  ) async {
    final container = _container(FakeRepository(), user: _admin);
    await _pump(
      tester,
      container,
      const AdminConsole(location: WaxRoute.trash, child: SizedBox.shrink()),
      size: const Size(420, 900),
    );

    // No rail: a phone spends its width on the page, and `/admin` is the
    // list of sections instead.
    expect(find.bySemanticsIdentifier(SemanticsIds.adminConsole), findsNothing);
    expect(
      find.bySemanticsIdentifier(AdminSection.trash.semanticsId),
      findsNothing,
    );
  });

  testWidgets('the console and the compact dashboard say who waits beside '
      'People', (tester) async {
    final semantics = tester.ensureSemantics();
    final repo = FakeRepository()
      ..fileJoinRequest('pippin')
      ..fileJoinRequest('merry');
    final people = find.bySemanticsIdentifier(AdminSection.people.semanticsId);
    await _pump(
      tester,
      _container(repo, user: _admin),
      const AdminConsole(location: WaxRoute.trash, child: SizedBox.shrink()),
    );
    expect(tester.getSemantics(people).value, '2 waiting to join');
    expect(
      find.descendant(of: people, matching: find.text('2')),
      findsOneWidget,
    );

    // Signed out there is no first-run tour in place of the sections.
    repo.sessionState = const SessionState(authenticated: false);
    await _pump(
      tester,
      _container(repo),
      const AdminDashboardScreen(),
      size: const Size(390, 3000),
    );
    expect(
      find.descendant(of: people, matching: find.text('2 waiting to join')),
      findsOneWidget,
    );
    semantics.dispose();
  });

  testWidgets('the compact dashboard lists every section', (tester) async {
    final container = _container(FakeRepository());
    await _pump(
      tester,
      container,
      const AdminDashboardScreen(),
      size: const Size(420, 2400),
    );

    for (final section in AdminSection.values) {
      if (section == AdminSection.dashboard) continue;
      expect(
        find.bySemanticsIdentifier(section.semanticsId),
        findsOneWidget,
        reason: '${section.name} must be reachable where there is no rail',
      );
    }
  });

  testWidgets('the dashboard leaves read-only mode to the shell banner', (
    tester,
  ) async {
    // The shell draws one banner for every signed-in account while the
    // server is read-only; a second one on this page said it twice.
    final repo = FakeRepository()
      ..adminSettings = const AdminSettings(
        joinRequestsEnabled: false,
        readOnly: true,
        sonicAnalysis: true,
        backupKeepCount: 5,
        backupKeepBytes: 0,
        trashRetentionDays: 0,
        taskRetentionDays: 30,
        radioExternalArt: true,
      );
    final container = _container(repo);
    await _pump(tester, container, const AdminDashboardScreen());

    expect(find.textContaining('Read-only mode is on'), findsNothing);
    expect(find.byType(WaxBanner), findsNothing);
  });

  testWidgets('the dashboard starts a scan and says what happened', (
    tester,
  ) async {
    final repo = FakeRepository();
    final container = _container(repo);
    await _pump(tester, container, const AdminDashboardScreen());

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.adminAction('scan')),
    );
    await tester.pumpAndSettle();

    expect(repo.rescans, 1);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Scan started',
    );
  });

  testWidgets('Back up now takes one press while it runs, drawn busy', (
    tester,
  ) async {
    final repo = _HeldWrites();
    final container = _container(repo);
    await _pump(tester, container, const AdminDashboardScreen());
    final id = SemanticsIds.adminAction('backup');
    WaxButton button() => tester.widget<WaxButton>(waxControl<WaxButton>(id));

    await tester.tap(find.bySemanticsIdentifier(id));
    await tester.pump();
    expect(button().busy, isTrue);
    await tester.tap(find.bySemanticsIdentifier(id), warnIfMissed: false);
    await tester.pump();
    expect(repo.backupsAsked, 1);

    repo.release.complete();
    await tester.pumpAndSettle();
    expect(button().busy, isFalse);
    expect(repo.createBackupCalls, 1);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Backup started',
    );
    // The running archive has the list polling; one with none ends it.
    repo.backupsById.clear();
    await tester.pump(backupsRunningPoll);
    await tester.pumpAndSettle();
  });

  // A tile that landed after the page drew would push the actions down
  // under a press already on its way.
  testWidgets('a scan that starts leaves the actions where they were', (
    tester,
  ) async {
    // The warming card arrives the moment a scan runs, and the press that
    // started it may be followed by another on the same spot.
    final repo = FakeRepository();
    final container = _container(repo);
    await _pump(tester, container, const AdminDashboardScreen());
    final scan = find.bySemanticsIdentifier(SemanticsIds.adminAction('scan'));
    final before = tester.getTopLeft(scan);

    repo.jobs = <Job>[
      Job(
        pid: 'jb-1',
        kind: 'scan',
        state: 'running',
        startedAt: DateTime.utc(2026, 10, 1),
      ),
    ];
    container.invalidate(adminJobsProvider);
    // Not settled: the running scan's spinner never stops.
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 100));

    expect(find.text('Scanning your library'), findsOneWidget);
    expect(tester.getTopLeft(scan), before);
  });

  testWidgets('the tiles hold still while the similarity status loads', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..similarityStatusGate = Completer<void>()
      ..similarityStatus = const SimilarityStatus(
        enabled: true,
        embeddedTracks: 3,
        totalTracks: 4,
        coveragePct: 75,
        queueDepth: 0,
      );
    final container = _container(repo);
    // Three tiles to a row, as a desktop console beside its section list.
    await _pump(
      tester,
      container,
      const AdminDashboardScreen(),
      size: const Size(831, 1600),
    );
    final after = <Finder>[
      find.bySemanticsIdentifier(SemanticsIds.adminTile('thumbnails')),
      find.bySemanticsIdentifier(SemanticsIds.adminTile('sessions')),
    ];
    final before = after.map(tester.getTopLeft).toList();

    repo.similarityStatusGate!.complete();
    await tester.pumpAndSettle();

    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.adminTile('similarity')),
        matching: find.text('75%'),
      ),
      findsOneWidget,
    );
    expect(after.map(tester.getTopLeft), before);
  });

  testWidgets('a similarity status that fails for good gives up its tile', (
    tester,
  ) async {
    final repo = FakeRepository()..similarityStatusGate = Completer<void>();
    final container = _container(repo);
    await _pump(tester, container, const AdminDashboardScreen());
    final tile = find.bySemanticsIdentifier(
      SemanticsIds.adminTile('similarity'),
    );
    expect(tile, findsOneWidget, reason: 'held while it loads');

    repo.similarityStatusGate!.completeError(Exception('offline'));
    await tester.pump();
    expect(tile, findsOneWidget, reason: 'held while it is retried');

    // Past Riverpod's ten retries, about 38 seconds of backoff.
    await tester.pump(const Duration(minutes: 1));
    await tester.pumpAndSettle();
    expect(tile, findsNothing);
  });

  testWidgets('the genre editor edits a draft and saves it whole', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..genreTree = <GenreNode>[
        const GenreNode(name: 'Metal'),
        const GenreNode(name: 'Doom Metal', parent: 'Metal'),
      ];
    final container = _container(repo);
    await _pump(tester, container, const GenreTreeScreen());

    expect(
      find.bySemanticsIdentifier(SemanticsIds.genreNode('Doom Metal')),
      findsOneWidget,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.genreNode('Doom Metal')),
    );
    await tester.pumpAndSettle();

    // Typed and not submitted. Waiting for Enter is what made Save
    // write the vocabulary without whatever had just been typed.
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.genreAliases),
      'Funeral Doom, Sludge',
    );
    await tester.pumpAndSettle();

    // Nothing has been written yet: the whole vocabulary goes in one
    // call, because every save rewinds the normalization sweeper.
    expect(repo.genreTree.first.aliases, isEmpty);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.genreSave));
    await tester.pumpAndSettle();

    final doom = repo.genreTree.firstWhere((g) => g.name == 'Doom Metal');
    expect(doom.aliases, <String>['Funeral Doom', 'Sludge']);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Genre tree saved',
    );
  });

  // Removing a parent must not take its children with it: they come up a
  // level, because a genre whose parent is gone would otherwise vanish
  // from the editor while still being sent back on save.
  testWidgets('removing a parent lifts what grouped under it', (tester) async {
    final repo = FakeRepository()
      ..genreTree = <GenreNode>[
        const GenreNode(name: 'Metal'),
        const GenreNode(name: 'Doom Metal', parent: 'Metal'),
      ];
    final container = _container(repo);
    await _pump(tester, container, const GenreTreeScreen());

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.genreNode('Metal')),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.genreDelete));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.genreSave));
    await tester.pumpAndSettle();

    expect(repo.genreTree.map((g) => g.name), <String>['Doom Metal']);
    expect(repo.genreTree.single.parent, isNull);
  });

  // The contract's own revert: an empty vocabulary clears the override
  // rather than storing a copy of the shipped tree.
  testWidgets('reverting stores an empty vocabulary once confirmed', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..genreTree = <GenreNode>[const GenreNode(name: 'Metal')];
    final container = _container(repo);
    await _pump(tester, container, const GenreTreeScreen());

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.genreRevert));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.confirmField),
      'REVERT',
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmAccept));
    await tester.pumpAndSettle();

    expect(repo.genreTree, isEmpty);
  });

  // Renaming onto a name another genre already has would leave two
  // nodes sharing it: the tree is keyed by name, so the next edit would
  // merge their children and the vocabulary would post unresolvable.
  testWidgets('a rename onto an existing name is refused on the field', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..genreTree = <GenreNode>[
        const GenreNode(name: 'Hip Hop'),
        const GenreNode(name: 'Rap'),
      ];
    final container = _container(repo);
    await _pump(tester, container, const GenreTreeScreen());

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.genreNode('Hip Hop')),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.genreName),
      'Rap',
    );
    await tester.pumpAndSettle();

    expect(find.textContaining('already called Rap'), findsOneWidget);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.genreSave));
    await tester.pumpAndSettle();

    // Both genres survive under their own names.
    expect(repo.genreTree.map((g) => g.name).toList()..sort(), <String>[
      'Hip Hop',
      'Rap',
    ]);
  });

  testWidgets('a name a tag would take for two genres is refused on the '
      'field', (tester) async {
    final repo = FakeRepository()
      ..genreTree = <GenreNode>[const GenreNode(name: 'Soul')];
    await _pump(tester, _container(repo), const GenreTreeScreen());
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.genreNode('Soul')),
    );
    await tester.pumpAndSettle();
    final name = find.bySemanticsIdentifier(SemanticsIds.genreName);
    for (final typed in ['R&B/Soul', r'R&B\Soul', 'R&B; Soul']) {
      await tester.enterText(name, typed);
      await tester.pumpAndSettle();
      expect(
        find.textContaining('separates genres'),
        findsOneWidget,
        reason: typed,
      );
    }
    await tester.enterText(name, 'R&B-Soul');
    await tester.pumpAndSettle();
    expect(find.textContaining('separates genres'), findsNothing);
  });

  testWidgets('the normalize actions start dry and wet runs', (tester) async {
    final repo = FakeRepository();
    final container = _container(repo);
    await _pump(tester, container, const GenreTreeScreen());

    // The catch-up note rides the button's detail, not a printed line.
    expect(find.textContaining('use it to catch up'), findsNothing);
    expect(
      find.byWidgetPredicate(
        (w) => w is WaxButton && (w.detail ?? '').contains('catch up'),
      ),
      findsOneWidget,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.genreNormalizeDryRun),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.genreNormalize));
    await tester.pumpAndSettle();

    expect(repo.genreNormalizations, <bool>[true, false]);
  });

  testWidgets('a normalize answered once the screen was left is offered in '
      'the shell', (tester) async {
    final repo = _HeldWrites();
    final container = _container(repo);
    await _pump(tester, container, const GenreTreeScreen());

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.genreNormalize));
    await tester.pump();
    await leaveScreen(tester, container);
    repo.release.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    final message = container.read(shellMessagesProvider);
    expect(
      shellMessageText(message),
      AppLocalizationsEn().adminGenreNormalizing,
    );
    expect(message?.actionSemanticsId, SemanticsIds.adminAction('genre-tasks'));
  });

  testWidgets('a normalize takes one press while it runs, and holds the '
      'other maintenance buttons', (tester) async {
    final repo = _HeldWrites();
    final container = _container(repo);
    await _pump(tester, container, const GenreTreeScreen());
    WaxButton button(String id) =>
        tester.widget<WaxButton>(waxControl<WaxButton>(id));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.genreNormalize));
    await tester.pump();
    expect(button(SemanticsIds.genreNormalize).busy, isTrue);
    expect(button(SemanticsIds.genreNormalizeDryRun).onPressed, isNull);
    expect(button(SemanticsIds.genreRevert).onPressed, isNull);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.genreNormalize),
      warnIfMissed: false,
    );
    await tester.pump();
    expect(repo.normalizesAsked, 1);

    repo.release.complete();
    await tester.pumpAndSettle();
    expect(button(SemanticsIds.genreNormalize).busy, isFalse);
    expect(button(SemanticsIds.genreNormalizeDryRun).onPressed, isNotNull);
    expect(repo.genreNormalizations, <bool>[false]);
  });
}
