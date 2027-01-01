import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/admin/admin_providers.dart';
import 'package:waxdeck/src/admin/enrichment_screen.dart';
import 'package:waxdeck/src/l10n/formats.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'wax_finders.dart';

const _coverage = EnrichmentCoverage(
  artists: CoverageCount(enriched: 12, total: 40),
  releaseGroups: CoverageCount(enriched: 3, total: 0),
  books: CoverageCount(enriched: 1, total: 2),
  lyrics: CoverageCount(enriched: 0, total: 90),
  lyricsAsked: 7,
);

EnrichmentStatus _status({
  bool configured = true,
  bool running = false,
  String? runningJob,
  List<String> phases = const ['group-art', 'lyrics', 'track-fields'],
  EnrichmentLastRun? lastRun,
}) => EnrichmentStatus(
  providers: const [
    EnrichmentProvider(
      name: 'fanarttv',
      displayName: 'fanart.tv',
      capabilities: ['aux-art', 'artist-art'],
      configured: true,
      builtin: false,
    ),
    EnrichmentProvider(
      name: 'deezer',
      displayName: 'Deezer',
      capabilities: ['cover', 'lyrics'],
      configured: true,
      builtin: false,
    ),
    EnrichmentProvider(
      name: 'lrclib',
      displayName: 'LRCLIB',
      capabilities: ['lyrics'],
      configured: false,
      builtin: true,
    ),
  ],
  coverage: _coverage,
  running: running,
  runningJob: runningJob,
  configured: configured,
  phases: phases,
  lastRun: lastRun,
);

({FakeRepository repo, ProviderContainer container}) _setUp(
  WidgetTester tester, {
  EnrichmentStatus? status,
}) {
  final repo = FakeRepository()..enrichmentStatus = status ?? _status();
  final container = appContainer(repo: repo);
  tester.view.physicalSize = const Size(1400, 4000);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return (repo: repo, container: container);
}

Future<FakeRepository> _pump(
  WidgetTester tester, {
  EnrichmentStatus? status,
}) async {
  final (:repo, :container) = _setUp(tester, status: status);
  await _pumpScreen(tester, container);
  return repo;
}

Future<void> _pumpScreen(WidgetTester tester, ProviderContainer container) =>
    pumpApp(
      tester,
      const EnrichmentScreen(),
      container: container,
      routed: false,
    );

Finder _id(String id) => find.bySemanticsIdentifier(id);

Future<void> _tap(WidgetTester tester, String id) async {
  await tester.ensureVisible(_id(id));
  await tester.tap(_id(id));
  await tester.pumpAndSettle();
}

void main() {
  testWidgets('a server with nothing to run says so and offers no run', (
    tester,
  ) async {
    final repo = await _pump(
      tester,
      status: _status(configured: false, phases: const []),
    );

    expect(find.textContaining('Nothing can run'), findsOneWidget);
    await _tap(tester, SemanticsIds.enrichmentRun);
    expect(repo.runEnrichmentCalls, isEmpty);
  });

  testWidgets('a server whose sources are all off says to switch one on', (
    tester,
  ) async {
    final all = _status(configured: false, phases: const []);
    await _pump(
      tester,
      status: EnrichmentStatus(
        providers: [
          for (final p in all.providers)
            EnrichmentProvider(
              name: p.name,
              displayName: p.displayName,
              capabilities: p.capabilities,
              configured: p.configured,
              builtin: p.builtin,
              enabled: p.builtin,
            ),
        ],
        coverage: all.coverage,
        running: false,
        configured: false,
        phases: const [],
      ),
    );
    expect(
      find.text(
        'Nothing can run: switch a source on below or set a MusicBrainz '
        'contact.',
      ),
      findsOneWidget,
    );
    expect(find.textContaining('configure a provider'), findsNothing);
  });

  testWidgets('runs a pass, and a forced one over the phases chosen', (
    tester,
  ) async {
    final repo = await _pump(tester);

    await _tap(tester, SemanticsIds.enrichmentRun);
    expect(repo.runEnrichmentCalls.single.force, isFalse);
    expect(repo.runEnrichmentCalls.single.forcePhases, isEmpty);

    // Only the phases this server runs can be forced.
    await _tap(tester, SemanticsIds.enrichmentRunMode('phases'));
    expect(_id(SemanticsIds.enrichmentPhase('identity')), findsNothing);
    expect(find.text('Release-group artwork'), findsWidgets);
    // What a phase fills rides an info tip, not a printed line.
    expect(find.text('Lyrics for tracks without them'), findsNothing);
    final tip = infoTipHolding('Lyrics for tracks without them');
    expect(tip, findsOneWidget);
    expect(
      hasOwnSemanticsNode(tester, tip),
      isTrue,
      reason: 'a tap must reach the tip on web',
    );
    await _tap(tester, SemanticsIds.enrichmentPhase('lyrics'));
    await _tap(tester, SemanticsIds.enrichmentRun);
    expect(repo.runEnrichmentCalls.last.forcePhases, ['lyrics']);
    expect(repo.runEnrichmentCalls.last.phases, [
      'lyrics',
    ], reason: 'only the chosen phases walk');

    await _tap(tester, SemanticsIds.enrichmentRunMode('all'));
    await _tap(tester, SemanticsIds.enrichmentRun);
    expect(repo.runEnrichmentCalls.last.force, isTrue);
  });

  testWidgets('moves and switches the sources, then saves the order', (
    tester,
  ) async {
    final repo = await _pump(tester);
    // The catalog's built-in moves and switches like the rest, is marked
    // built in with or without a contact, and switched on with none set
    // says what it waits on.
    expect(
      find.text(
        'Lyrics. Built into the catalog. Waits on a MusicBrainz contact',
      ),
      findsOneWidget,
    );
    await _tap(tester, SemanticsIds.enrichmentSourceUp('lrclib'));
    await _tap(tester, SemanticsIds.enrichmentSourceEnabled('lrclib'));
    // Switched off, it waits on nothing; it is still built in.
    expect(find.textContaining('Waits on a MusicBrainz contact'), findsNothing);
    expect(
      find.descendant(
        of: _id(SemanticsIds.enrichmentSource('lrclib')),
        matching: find.text('Lyrics. Built into the catalog'),
      ),
      findsOneWidget,
    );
    await _tap(tester, SemanticsIds.enrichmentSourceDown('fanarttv'));
    await _tap(tester, SemanticsIds.enrichmentSourceEnabled('fanarttv'));
    await _tap(tester, SemanticsIds.enrichmentSourcesSave);

    final saved = repo.putEnrichmentSourcesCalls.single;
    expect(saved.map((s) => s.name), ['lrclib', 'fanarttv', 'deezer']);
    expect(saved.map((s) => s.enabled), [false, false, true]);
    // Saved is saved: nothing is left to revert.
    await _tap(tester, SemanticsIds.enrichmentSourcesSave);
    expect(repo.putEnrichmentSourcesCalls, hasLength(1));
  });

  testWidgets('a chosen phase the server stops offering runs nothing', (
    tester,
  ) async {
    final (:repo, :container) = _setUp(tester);
    await _pumpScreen(tester, container);
    await _tap(tester, SemanticsIds.enrichmentRunMode('phases'));
    await _tap(tester, SemanticsIds.enrichmentPhase('lyrics'));

    repo.enrichmentStatus = _status(
      phases: const ['group-art', 'track-fields'],
    );
    container.invalidate(enrichmentStatusProvider);
    await tester.pumpAndSettle();
    await _tap(tester, SemanticsIds.enrichmentRun);
    // Not a normal pass in its place.
    expect(repo.runEnrichmentCalls, isEmpty);
  });

  testWidgets('the move buttons point the way they move', (tester) async {
    await _pump(tester);
    WaxGlyph glyph(String id) => tester
        .widget<WaxIconButton>(
          find.ancestor(of: _id(id), matching: find.byType(WaxIconButton)),
        )
        .glyph;
    expect(glyph(SemanticsIds.enrichmentSourceUp('deezer')), WaxIcons.expand);
    expect(
      glyph(SemanticsIds.enrichmentSourceDown('deezer')),
      WaxIcons.collapse,
    );
  });

  testWidgets('a running pass is read again until it ends', (tester) async {
    final repo = await _pump(tester, status: _status(running: true));
    expect(find.text('A pass is running now.'), findsOneWidget);

    repo
      ..enrichmentStatus = _status()
      ..enrichmentCache = const EnrichmentCacheReport(rows: 4242, bytes: 0);
    await tester.pump(const Duration(seconds: 10));
    await tester.pumpAndSettle();
    expect(find.text('A pass is running now.'), findsNothing);
    // What the pass cached is read once it ends.
    expect(find.text('4242'), findsOneWidget);
  });

  testWidgets('a revisit reads the status and the cache again', (tester) async {
    final (:repo, :container) = _setUp(tester, status: _status(running: true));
    await _pumpScreen(tester, container);
    expect(find.text('A pass is running now.'), findsOneWidget);

    await leaveScreen(tester, container);
    await tester.pumpAndSettle();
    repo
      ..enrichmentStatus = _status()
      ..enrichmentCache = const EnrichmentCacheReport(rows: 4242, bytes: 0);
    await _pumpScreen(tester, container);
    expect(find.text('A pass is running now.'), findsNothing);
    expect(find.text('4242'), findsOneWidget);
  });

  testWidgets('revert puts back the order the server holds', (tester) async {
    final repo = await _pump(tester);
    await _tap(tester, SemanticsIds.enrichmentSourceUp('deezer'));
    await _tap(tester, SemanticsIds.enrichmentSourcesRevert);
    await _tap(tester, SemanticsIds.enrichmentSourcesSave);

    expect(repo.putEnrichmentSourcesCalls, isEmpty);
    final order = [
      for (final name in ['fanarttv', 'deezer'])
        tester.getTopLeft(_id(SemanticsIds.enrichmentSource(name))).dy,
    ];
    expect(order.first, lessThan(order.last));
  });

  testWidgets('the last run shows its walks, and none says so', (tester) async {
    await _pump(tester);
    expect(find.text('No pass has finished yet.'), findsOneWidget);
  });

  testWidgets('a finished pass is listed walk by walk', (tester) async {
    await _pump(
      tester,
      status: _status(
        lastRun: EnrichmentLastRun(
          artistsEnriched: 314,
          artistsMatched: 271,
          artFetched: 58,
          tagsReadOnly: 9,
          idsHeld: 4,
          finishedAt: DateTime.utc(2026, 9, 27, 3, 45),
        ),
      ),
    );
    expect(find.text('314'), findsOneWidget);
    expect(find.text('271'), findsOneWidget);
    expect(find.text('58'), findsOneWidget);
    final readOnly = find.ancestor(
      of: find.text('Files in read-only libraries'),
      matching: find.byType(StatTile),
    );
    expect(
      find.descendant(of: readOnly, matching: find.text('9')),
      findsOneWidget,
    );
    final held = find.ancestor(
      of: find.text('Files waiting on an album or release-group id'),
      matching: find.byType(StatTile),
    );
    expect(find.descendant(of: held, matching: find.text('4')), findsOneWidget);
    expect(find.text('No pass has finished yet.'), findsNothing);
  });

  testWidgets('prunes the cache by age once the dialog is confirmed', (
    tester,
  ) async {
    final (:repo, :container) = _setUp(tester);
    repo.pruneEnrichmentCacheResult = const EnrichmentCachePruneResult(
      removed: 1,
      freedBytes: 2048,
    );
    await _pumpScreen(tester, container);
    await tester.enterText(_id(SemanticsIds.enrichmentCacheOlderThan), '30');
    await tester.pumpAndSettle();
    await _tap(tester, SemanticsIds.enrichmentCachePrune);
    expect(repo.pruneEnrichmentCacheCalls, isEmpty);
    expect(_id(SemanticsIds.confirmField), findsNothing);

    await _tap(tester, SemanticsIds.confirmAccept);

    expect(repo.pruneEnrichmentCacheCalls, hasLength(1));
    expect(repo.pruneEnrichmentCacheCalls.single.olderThanSeconds, 30 * 86400);
    expect(repo.pruneEnrichmentCacheCalls.single.maxBytes, isNull);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      startsWith('1 answer pruned,'),
    );
  });

  testWidgets('cancelling the prune dialog sends nothing', (tester) async {
    final (:repo, :container) = _setUp(tester);
    await _pumpScreen(tester, container);
    await tester.enterText(_id(SemanticsIds.enrichmentCacheOlderThan), '30');
    await tester.pumpAndSettle();
    await _tap(tester, SemanticsIds.enrichmentCachePrune);
    await _tap(tester, SemanticsIds.confirmCancel);

    expect(find.byType(AlertDialog), findsNothing);
    expect(repo.pruneEnrichmentCacheCalls, isEmpty);
  });

  testWidgets('coverage reads each class against its total', (tester) async {
    await _pump(tester);
    expect(find.text('12 of 40'), findsOneWidget);
    // An unknown total is not a total of zero.
    expect(find.text('3'), findsWidgets);
    expect(find.text('3 of 0'), findsNothing);
    expect(find.text('0 of 90'), findsOneWidget);
    expect(find.text('7 looked up, none found'), findsOneWidget);
  });

  testWidgets('a captioned coverage tile is as tall as a bare one', (
    tester,
  ) async {
    await _pump(tester);
    Size tileOf(String label) => tester.getSize(
      find.ancestor(of: find.text(label), matching: find.byType(StatTile)),
    );
    expect(find.text('7 looked up, none found'), findsOneWidget);
    expect(tileOf('Lyrics').height, tileOf('Artists').height);
  });

  testWidgets('lyrics nobody has looked up yet carry no caption', (
    tester,
  ) async {
    await _pump(
      tester,
      status: EnrichmentStatus(
        coverage: const EnrichmentCoverage(
          artists: CoverageCount(enriched: 0, total: 0),
          releaseGroups: CoverageCount(enriched: 0, total: 0),
          books: CoverageCount(enriched: 0, total: 0),
          lyrics: CoverageCount(enriched: 0, total: 12),
        ),
        running: false,
      ),
    );
    expect(find.text('0 of 12'), findsOneWidget);
    expect(find.textContaining('none found'), findsNothing);
  });

  testWidgets('lyrics left out as unofficial say how many, beside the asked', (
    tester,
  ) async {
    EnrichmentCoverage lyrics({required int asked, required int left}) =>
        EnrichmentCoverage(
          artists: const CoverageCount(enriched: 0, total: 0),
          releaseGroups: const CoverageCount(enriched: 0, total: 0),
          books: const CoverageCount(enriched: 0, total: 0),
          lyrics: const CoverageCount(enriched: 0, total: 12),
          lyricsAsked: asked,
          lyricsExcluded: left,
        );
    for (final (asked, left, caption) in <(int, int, String?)>[
      (0, 0, null),
      (0, 3, '3 left out as unofficial'),
      (7, 0, '7 looked up, none found'),
      (7, 3, '7 none found, 3 unofficial'),
    ]) {
      await _pump(
        tester,
        status: EnrichmentStatus(
          coverage: lyrics(asked: asked, left: left),
          running: false,
        ),
      );
      if (caption == null) {
        expect(find.textContaining('left out'), findsNothing);
        expect(find.textContaining('none found'), findsNothing);
      } else {
        expect(find.text(caption), findsOneWidget);
      }
    }
  });

  testWidgets('a pass that owed lookups or stopped early says so', (
    tester,
  ) async {
    await _pump(
      tester,
      status: _status(
        lastRun: EnrichmentLastRun(
          deferred: 17,
          stalled: const ['lyrics', 'group-art'],
          finishedAt: DateTime.utc(2026, 9, 27, 3, 45),
        ),
      ),
    );
    expect(find.text('17'), findsOneWidget);
    expect(find.text('Left owed'), findsOneWidget);
    expect(
      find.text(
        'Stopped early: Lyrics, Release-group artwork. Their sources failed '
        'three times. Asked again next pass.',
      ),
      findsOneWidget,
    );
  });

  testWidgets('a pass shows the releases it filled albums from and what '
      'MusicBrainz left unanswered', (tester) async {
    await _pump(
      tester,
      status: _status(
        phases: const ['identity', 'album-facts'],
        lastRun: EnrichmentLastRun(
          albumFactsEnriched: 41,
          albumFactsMatched: 37,
          unanswered: 23,
          stalled: const ['album-facts'],
          finishedAt: DateTime.utc(2026, 9, 27, 3, 45),
        ),
      ),
    );
    final table = find.byWidgetPredicate((w) => w is WaxTable);
    for (final text in ['Release details', '41', '37']) {
      expect(
        find.descendant(of: table, matching: find.text(text)),
        findsOneWidget,
        reason: text,
      );
    }
    final unanswered = find.ancestor(
      of: find.text('MusicBrainz did not answer'),
      matching: find.byType(StatTile),
    );
    expect(
      find.descendant(of: unanswered, matching: find.text('23')),
      findsOneWidget,
    );
    expect(
      find.textContaining('Stopped early: Release details.'),
      findsOneWidget,
    );
    await _tap(tester, SemanticsIds.enrichmentRunMode('phases'));
    expect(
      find.descendant(
        of: find.byType(WaxSettingRow),
        matching: find.text('Release details'),
      ),
      findsOneWidget,
    );
  });

  testWidgets('a pass that walked to the end says nothing of stalls', (
    tester,
  ) async {
    await _pump(
      tester,
      status: _status(
        lastRun: EnrichmentLastRun(finishedAt: DateTime.utc(2026, 9, 27)),
      ),
    );
    expect(find.textContaining('Stopped early'), findsNothing);
  });

  testWidgets('the MusicBrainz genres entry and one artist half read as such', (
    tester,
  ) async {
    await _pump(
      tester,
      status: const EnrichmentStatus(
        providers: [
          EnrichmentProvider(
            name: 'deezer',
            displayName: 'Deezer',
            capabilities: ['cover', 'artist-front', 'fields'],
            configured: true,
            builtin: false,
          ),
          EnrichmentProvider(
            name: 'musicbrainz',
            displayName: 'MusicBrainz',
            capabilities: ['genres'],
            configured: true,
            builtin: true,
          ),
          EnrichmentProvider(
            name: 'lrclib',
            displayName: 'LRCLIB',
            capabilities: ['lyrics'],
            configured: true,
            builtin: true,
          ),
        ],
        coverage: _coverage,
        running: false,
      ),
    );
    expect(find.text('Covers, Artist portraits, Details'), findsOneWidget);
    expect(find.text('Lyrics. Built into the catalog'), findsOneWidget);
    // Marked built in like its peer, and saying what its switch leaves
    // running: it ranks only the genres, so identification still asks.
    expect(
      find.text(
        'Genres. Built into the catalog. Identification still asks '
        'MusicBrainz',
      ),
      findsOneWidget,
    );
  });

  testWidgets('the run modes print only the cost a label hides', (
    tester,
  ) async {
    await _pump(tester);
    expect(find.text('Everything again. Slow on a large library.'), findsOne);
    expect(find.text('What has no answer yet'), findsNothing);
    expect(find.text('Only chosen phases'), findsNothing);
  });

  testWidgets('the source order is the heading\'s tip, not a line under it', (
    tester,
  ) async {
    await _pump(tester);
    expect(find.text('Sources are asked in this order.'), findsNothing);
    expect(
      find.descendant(
        of: find.byWidgetPredicate(
          (w) => w is SectionHeader && w.title == 'Sources',
        ),
        matching: infoTipHolding('Sources are asked in this order.'),
      ),
      findsOneWidget,
    );
  });

  testWidgets('an empty cache is said by its zero counts alone', (
    tester,
  ) async {
    await _pump(tester);
    expect(find.text('Nothing is cached yet.'), findsNothing);
  });

  testWidgets('a status read that fails keeps the page and the edits', (
    tester,
  ) async {
    final (:repo, :container) = _setUp(tester, status: _status(running: true));
    await _pumpScreen(tester, container);
    await tester.enterText(_id(SemanticsIds.enrichmentCacheOlderThan), '30');
    await _tap(tester, SemanticsIds.enrichmentSourceDown('fanarttv'));

    repo.enrichmentStatusError = const WaxDeckApiException(
      code: 'catalog-maintenance',
      message: 'busy',
      statusCode: 503,
    );
    await tester.pump(enrichmentRunningPoll);
    await tester.pump(const Duration(milliseconds: 50));

    expect(find.text('Could not load the enrichment status.'), findsNothing);
    expect(find.text('30'), findsOneWidget);
    final order = [
      for (final name in ['deezer', 'fanarttv'])
        tester.getTopLeft(_id(SemanticsIds.enrichmentSource(name))).dy,
    ];
    expect(order.first, lessThan(order.last));

    // Read again, once it answers.
    repo.enrichmentStatusError = null;
    repo.enrichmentStatus = _status();
    await tester.pump(const Duration(seconds: 2));
    await tester.pumpAndSettle();
    expect(find.text('A pass is running now.'), findsNothing);
  });

  testWidgets('a moved source keeps its row, and the focus in it', (
    tester,
  ) async {
    await _pump(tester);
    final before = tester.element(
      _id(SemanticsIds.enrichmentSource('fanarttv')),
    );
    await _tap(tester, SemanticsIds.enrichmentSourceDown('fanarttv'));
    final after = tester.element(
      _id(SemanticsIds.enrichmentSource('fanarttv')),
    );
    expect(identical(before, after), isTrue);
  });

  testWidgets('a save is not undone by a read already out', (tester) async {
    final (:repo, :container) = _setUp(tester, status: _status(running: true));
    await _pumpScreen(tester, container);
    await _tap(tester, SemanticsIds.enrichmentSourceDown('fanarttv'));
    final gate = repo.enrichmentStatusGate = Completer<void>();
    await tester.pump(enrichmentRunningPoll);

    repo.enrichmentStatusGate = null;
    await _tap(tester, SemanticsIds.enrichmentSourcesSave);
    gate.complete();
    await tester.pumpAndSettle();

    final order = [
      for (final name in ['deezer', 'fanarttv'])
        tester.getTopLeft(_id(SemanticsIds.enrichmentSource(name))).dy,
    ];
    expect(order.first, lessThan(order.last));
    // Nothing left unsaved to offer.
    await _tap(tester, SemanticsIds.enrichmentSourcesSave);
    expect(repo.putEnrichmentSourcesCalls, hasLength(1));
  });

  testWidgets('a refused run reads the status and the jobs again', (
    tester,
  ) async {
    final (:repo, :container) = _setUp(tester);
    container.listen(adminJobsProvider, (_, _) {});
    await _pumpScreen(tester, container);
    final reads = (status: repo.enrichmentStatusReads, jobs: repo.jobReads);
    repo.runEnrichmentError = const WaxDeckApiException(
      code: 'conflict',
      message: 'an enrichment pass is already running',
      statusCode: 409,
    );

    await _tap(tester, SemanticsIds.enrichmentRun);

    expect(repo.enrichmentStatusReads, greaterThan(reads.status));
    expect(repo.jobReads, greaterThan(reads.jobs));
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'A pass is already running.',
    );
  });

  testWidgets('a started run shows on the jobs too', (tester) async {
    final (:repo, :container) = _setUp(tester);
    container.listen(adminJobsProvider, (_, _) {});
    await _pumpScreen(tester, container);
    final jobs = repo.jobReads;

    await _tap(tester, SemanticsIds.enrichmentRun);

    expect(repo.jobReads, greaterThan(jobs));
  });

  testWidgets('prune bounds that are not whole numbers are refused', (
    tester,
  ) async {
    final repo = await _pump(tester);
    for (final (field, typed) in [
      (SemanticsIds.enrichmentCacheMaxBytes, '1.5'),
      (SemanticsIds.enrichmentCacheOlderThan, '-5'),
      (SemanticsIds.enrichmentCacheMaxBytes, '17592186044416'),
    ]) {
      await tester.enterText(_id(SemanticsIds.enrichmentCacheOlderThan), '');
      await tester.enterText(_id(SemanticsIds.enrichmentCacheMaxBytes), '');
      await tester.enterText(_id(field), typed);
      await tester.pumpAndSettle();
      await _tap(tester, SemanticsIds.enrichmentCachePrune);
      expect(
        find.textContaining('whole number'),
        findsOneWidget,
        reason: typed,
      );
      expect(_id(SemanticsIds.confirmField), findsNothing, reason: typed);
    }
    expect(repo.pruneEnrichmentCacheCalls, isEmpty);
  });

  testWidgets('a prune confirmed after the screen went sends nothing', (
    tester,
  ) async {
    final (:repo, :container) = _setUp(tester);
    await _pumpScreen(tester, container);
    await tester.enterText(_id(SemanticsIds.enrichmentCacheOlderThan), '30');
    await tester.pumpAndSettle();
    await _tap(tester, SemanticsIds.enrichmentCachePrune);

    // The screen's own route goes from under the dialog, as Back does.
    final screen = tester.element(find.byType(EnrichmentScreen));
    Navigator.of(screen).replace(
      oldRoute: ModalRoute.of(screen)!,
      newRoute: MaterialPageRoute<void>(builder: (_) => const SizedBox()),
    );
    await tester.pump();
    await tester.pump(const Duration(seconds: 1));
    await _tap(tester, SemanticsIds.confirmAccept);

    expect(tester.takeException(), isNull);
    expect(repo.pruneEnrichmentCacheCalls, isEmpty);
  });

  testWidgets('a pass still running says so, whatever is left to run', (
    tester,
  ) async {
    final (:repo, :container) = _setUp(
      tester,
      status: _status(configured: false, running: true, phases: const []),
    );
    await _pumpScreen(tester, container);
    expect(find.text('A pass is running now.'), findsOneWidget);
  });

  testWidgets('sources are read by name, not by id', (tester) async {
    final served = _status();
    await _pump(
      tester,
      status: EnrichmentStatus(
        providers: [
          const EnrichmentProvider(
            name: 'googlebooks',
            displayName: 'Google Books',
            capabilities: ['book'],
            configured: true,
            builtin: false,
          ),
          const EnrichmentProvider(
            name: 'attic',
            displayName: 'The Attic Scans',
            capabilities: ['cover'],
            configured: true,
            builtin: false,
          ),
          ...served.providers,
        ],
        coverage: served.coverage,
        running: false,
        phases: served.phases,
      ),
    );
    expect(find.text('fanart.tv'), findsOneWidget);
    expect(find.text('Deezer'), findsOneWidget);
    expect(find.text('Google Books'), findsOneWidget);
    // A source of the operator's own, which no list here could hold.
    expect(find.text('The Attic Scans'), findsOneWidget);
    expect(find.text('fanarttv'), findsNothing);
  });

  testWidgets('a running pass is followed by its job alone', (tester) async {
    final (:repo, :container) = _setUp(
      tester,
      status: _status(running: true, runningJob: 'jb-1'),
    );
    repo.jobs = [const Job(pid: 'jb-1', kind: 'enrich', state: 'running')];
    await _pumpScreen(tester, container);
    final reads = repo.enrichmentStatusReads;

    await tester.pump(enrichmentRunningPoll);
    await tester.pump(enrichmentRunningPoll);
    expect(repo.enrichmentStatusReads, reads);
    expect(repo.jobByPidReads, 2);

    repo
      ..jobs = [const Job(pid: 'jb-1', kind: 'enrich', state: 'done')]
      ..enrichmentStatus = _status();
    await tester.pump(enrichmentRunningPoll);
    await tester.pumpAndSettle();
    expect(repo.enrichmentStatusReads, reads + 1);
    expect(find.text('A pass is running now.'), findsNothing);
  });

  testWidgets('a job read that fails in passing waits, and one the server '
      'refuses reads the status again', (tester) async {
    final (:repo, :container) = _setUp(
      tester,
      status: _status(running: true, runningJob: 'jb-1'),
    );
    repo.jobs = [const Job(pid: 'jb-1', kind: 'enrich', state: 'running')];
    await _pumpScreen(tester, container);
    final reads = repo.enrichmentStatusReads;

    for (final passing in const [
      WaxDeckApiException(code: 'transport', message: 'connection refused'),
      WaxDeckApiException(
        code: 'unavailable',
        message: 'busy',
        statusCode: 503,
      ),
    ]) {
      repo.getJobError = passing;
      await tester.pump(enrichmentRunningPoll);
      await tester.pump();
    }
    expect(repo.enrichmentStatusReads, reads);

    repo
      ..getJobError = const WaxDeckApiException(
        code: 'not-found',
        message: 'no such job',
        statusCode: 404,
      )
      ..enrichmentStatus = _status();
    await tester.pump(enrichmentRunningPoll);
    await tester.pumpAndSettle();
    expect(repo.enrichmentStatusReads, reads + 1);
    expect(find.text('A pass is running now.'), findsNothing);
  });

  testWidgets('a save the server refuses reads the sources again', (
    tester,
  ) async {
    final (:repo, :container) = _setUp(tester);
    await _pumpScreen(tester, container);
    await _tap(tester, SemanticsIds.enrichmentSourceDown('fanarttv'));
    repo.putEnrichmentSourcesError = const WaxDeckApiException(
      code: 'invalid-request',
      message:
          'the order must name every provider this server adds; missing itunes',
      statusCode: 400,
    );
    final reads = repo.enrichmentStatusReads;

    await _tap(tester, SemanticsIds.enrichmentSourcesSave);

    expect(repo.enrichmentStatusReads, greaterThan(reads));
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'The sources changed on the server. Look them over and save again.',
    );
  });

  testWidgets('the cache is asked for beside the status, not after it', (
    tester,
  ) async {
    final (:repo, :container) = _setUp(tester);
    repo.enrichmentStatusGate = Completer<void>();
    await mountApp(
      tester,
      const EnrichmentScreen(),
      container: container,
      routed: false,
    );
    await tester.pump();

    expect(repo.enrichmentCacheReads, 1);
    repo.enrichmentStatusGate!.complete();
    await tester.pumpAndSettle();
    expect(repo.enrichmentCacheReads, 1);
  });

  testWidgets('a save that fails on the way keeps the edit', (tester) async {
    final (:repo, :container) = _setUp(tester);
    await _pumpScreen(tester, container);
    await _tap(tester, SemanticsIds.enrichmentSourceDown('fanarttv'));
    repo.putEnrichmentSourcesError = const WaxDeckApiException(
      code: 'transport',
      message: 'connection refused',
    );

    await _tap(tester, SemanticsIds.enrichmentSourcesSave);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Could not reach the server. Check the connection and try again.',
    );

    // The edit is still there to save once the server answers.
    repo.putEnrichmentSourcesError = null;
    await _tap(tester, SemanticsIds.enrichmentSourcesSave);
    expect(repo.putEnrichmentSourcesCalls, hasLength(2));
    expect(repo.putEnrichmentSourcesCalls.last.map((s) => s.name), [
      'deezer',
      'fanarttv',
      'lrclib',
    ]);
  });

  testWidgets('a save while a pass runs says that pass keeps its order', (
    tester,
  ) async {
    final (:repo, :container) = _setUp(
      tester,
      status: _status(running: true, runningJob: 'jb-1'),
    );
    repo.jobs = [const Job(pid: 'jb-1', kind: 'enrich', state: 'running')];
    await _pumpScreen(tester, container);
    await _tap(tester, SemanticsIds.enrichmentSourceDown('fanarttv'));

    await _tap(tester, SemanticsIds.enrichmentSourcesSave);

    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Source order saved. The pass running now keeps the order it started '
      'with.',
    );
  });

  testWidgets('a status rebuilt while it reads polls once', (tester) async {
    final (:repo, :container) = _setUp(
      tester,
      status: _status(running: true, runningJob: 'jb-1'),
    );
    repo.jobs = [const Job(pid: 'jb-1', kind: 'enrich', state: 'running')];
    final gate = repo.enrichmentStatusGate = Completer<void>();
    final listen = container.listen(enrichmentStatusProvider, (_, _) {});
    await tester.pump();
    container
      ..invalidate(enrichmentStatusProvider)
      ..read(enrichmentStatusProvider);
    await tester.pump();
    expect(repo.enrichmentStatusReads, 2, reason: 'both builds are out');
    repo.enrichmentStatusGate = null;
    gate.complete();
    await container.read(enrichmentStatusProvider.future);
    await tester.pump();

    await tester.pump(enrichmentRunningPoll);
    await tester.pump();

    // One poll, not one per build.
    expect(repo.jobByPidReads, 1);
    listen.close();
    container.dispose();
  });

  testWidgets('run is busy until the pass has started', (tester) async {
    tester.platformDispatcher.accessibilityFeaturesTestValue =
        const FakeAccessibilityFeatures(disableAnimations: true);
    addTearDown(tester.platformDispatcher.clearAccessibilityFeaturesTestValue);
    final repo = await _pump(tester);
    repo.runEnrichmentGate = Completer<void>();

    await _tap(tester, SemanticsIds.enrichmentRun);
    WaxButton run() => tester.widget<WaxButton>(
      waxControl<WaxButton>(SemanticsIds.enrichmentRun),
    );
    expect(run().busy, isTrue);

    repo.runEnrichmentGate!.complete();
    await tester.pumpAndSettle();
    expect(run().busy, isFalse);
  });

  for (final (locale, since, next) in const [
    (Locale('en'), 'Not answering since', 'Next try in 12 min.'),
    (Locale('es'), 'Sin responder desde', 'Próximo intento en 12 min.'),
  ]) {
    testWidgets('a source that does not answer says so on its row, one with '
        'no row on a line of its own, and the next try while it is ahead '
        '($locale)', (tester) async {
      final now = DateTime.now();
      final from = now.subtract(const Duration(hours: 2));
      SourceUnanswered resting(String id, String name, DateTime next) =>
          SourceUnanswered(
            provider: id,
            providerName: name,
            since: from,
            nextTryAt: next,
            reason: 'timed out',
          );
      final (:repo, :container) = _setUp(tester);
      repo.unansweredSources = [
        resting(
          'deezer',
          'Deezer',
          now.add(const Duration(minutes: 12, seconds: 30)),
        ),
        resting(
          'acoustid',
          'AcoustID',
          now.subtract(const Duration(minutes: 2)),
        ),
      ];
      await pumpApp(
        tester,
        const EnrichmentScreen(),
        container: container,
        routed: false,
        locale: locale,
      );
      final line =
          '$since ${lookupAppLocalizations(locale).formatStamp(from)}.';
      for (final (id, texts) in [
        ('deezer', ['Deezer', '$line $next']),
        ('acoustid', ['AcoustID', line]),
      ]) {
        final row = _id(SemanticsIds.enrichmentSource(id));
        expect(row, findsOneWidget, reason: id);
        for (final text in texts) {
          expect(
            find.descendant(of: row, matching: find.text(text)),
            findsOneWidget,
            reason: id,
          );
        }
      }
      expect(find.textContaining(since), findsNWidgets(2));
      expect(
        _id(SemanticsIds.enrichmentSourceEnabled('acoustid')),
        findsNothing,
      );

      repo
        ..unansweredError = const WaxDeckApiException(
          code: 'transport',
          message: 'connection refused',
        )
        ..unansweredSources = const [];
      final reads = repo.enrichmentStatusReads;
      await tester.pump(const Duration(minutes: 1));
      await tester.pumpAndSettle();
      expect(find.textContaining(since), findsNothing);
      expect(
        repo.enrichmentStatusReads,
        reads,
        reason: 'it counts the library',
      );
    });
  }
}
