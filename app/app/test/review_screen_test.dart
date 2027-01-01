import 'dart:async';
import 'dart:ui' show CheckedState, SemanticsFlags, Tristate;

import 'package:flutter/rendering.dart' show SemanticsData, SemanticsNode;
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/artwork/artwork_providers.dart';
import 'package:waxdeck/src/library/list_order.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/queue/queue_panel.dart';
import 'package:waxdeck/src/review/review_controller.dart';
import 'package:waxdeck/src/review/review_entry_screen.dart';
import 'package:waxdeck/src/review/review_screen.dart';
import 'package:waxdeck/src/shell/navigation_history.dart';
import 'package:waxdeck/src/shell/pending_actions.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/shell/shortcuts.dart';
import 'package:waxdeck/src/shell/side_panel.dart';
import 'package:waxdeck/src/sync/refresh_in_place.dart';
import 'package:waxdeck/src/uploads/uploads_controller.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'localized_host.dart';
import 'review_entry_harness.dart';
import 'wax_finders.dart';

/// Narrow enough that the queue is the whole page: the detail pane is
/// the two-pane arrangement's business and every test here is about the
/// list and its keys.
///
/// Unrouted unless [routed], the reverse of [mountApp]'s default: a test
/// here stays on the list unless it opens an entry, which takes the app's
/// routes.
Future<void> _pump(
  WidgetTester tester,
  ProviderContainer container, {
  bool routed = false,
  Locale locale = const Locale('en'),
}) async {
  tester.view.physicalSize = const Size(700, 1400);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await mountApp(
    tester,
    const ReviewScreen(),
    container: container,
    routed: routed,
    locale: locale,
  );
}

/// The surface at the location it publishes, with the entry open.
Future<void> _pumpOpenEntry(WidgetTester tester, ProviderContainer container) =>
    pumpApp(
      tester,
      const ReviewSurface(openEntryId: 'rv-1'),
      container: container,
      at: '/review/rv-1',
    );

/// The surface on its own, with the entry open.
Future<void> _pumpSurface(WidgetTester tester, ProviderContainer container) =>
    pumpApp(
      tester,
      const ReviewSurface(openEntryId: 'rv-1'),
      container: container,
      routed: false,
    );

Finder _row(String id) =>
    find.bySemanticsIdentifier(SemanticsIds.reviewRow(id));

/// The fill a row is drawn in: the accent where the cursor is.
Color? _surfaceOf(WidgetTester tester, String id) => tester
    .widget<Material>(
      find.descendant(of: _row(id), matching: find.byType(Material)).first,
    )
    .color;

/// A few frames, for a screen a spinner keeps from settling or a test
/// about what is drawn before something held lands.
Future<void> _frames(WidgetTester tester) async {
  for (var i = 0; i < 5; i++) {
    await tester.pump(const Duration(milliseconds: 50));
  }
}

/// The queue on Pending: rv-1 is pending and rv-2 decided.
void _expectPending() {
  expect(_row('rv-1'), findsOneWidget);
  expect(_row('rv-2'), findsNothing);
}

/// The queue on Decided.
void _expectDecided() {
  expect(_row('rv-1'), findsNothing);
  expect(_row('rv-2'), findsOneWidget);
}

/// A row's best candidate, which `a` from the list and a bulk approve
/// take.
const _best = CandidateSummary(
  mbid: 'mb-1',
  title: 'Neon Meridian',
  artist: 'The Cardinal Waves',
  similarityPct: 94,
);

/// [id]'s row with its tick on, selecting.
Finder _ticked(String id) => find.descendant(
  of: _row(id),
  matching: find.byWidgetPredicate(
    (w) => w is WaxIcon && w.glyph == WaxIcons.success,
  ),
);

/// Pumps the frames a bulk decision takes to land and be said, for a queue
/// whose identifying row never lets the frames settle.
Future<void> _settle(WidgetTester tester) async {
  for (var i = 0; i < 10; i++) {
    await tester.pump(const Duration(milliseconds: 100));
  }
}

/// A pending entry with a release to approve it against.
ReviewEntryDetail _matchable(String id, {String title = 'Neon Meridian'}) =>
    ReviewEntryDetail(
      id: id,
      title: title,
      kind: 'match',
      status: 'pending',
      mediaType: MediaType.music,
      origin: 'scan',
      trackCount: 1,
      createdAt: DateTime.utc(2026, 7, 1),
      candidates: const [
        ReviewCandidate(
          mbid: 'mb-1',
          title: 'Neon Meridian',
          artist: 'The Cardinal Waves',
          similarityPct: 94,
        ),
      ],
    );

/// Answers each read of the queue with the rows as they stood when it
/// was asked, held until [readGate] completes: a read the server answered
/// before a decision, landing after it.
class _StaleReads extends FakeRepository {
  Completer<void>? readGate;

  @override
  Future<ReviewEntryPage> listReviewQueue({
    String? status,
    String? cursor,
    int? limit,
  }) async {
    final page = await super.listReviewQueue(
      status: status,
      cursor: cursor,
      limit: limit,
    );
    await readGate?.future;
    return page;
  }
}

/// Counts the reads of the queue.
class _CountingReads extends FakeRepository {
  var reads = 0;

  @override
  Future<ReviewEntryPage> listReviewQueue({
    String? status,
    String? cursor,
    int? limit,
  }) {
    reads++;
    return super.listReviewQueue(status: status, cursor: cursor, limit: limit);
  }
}

/// Answers every decision as one the caller may not take back, as the
/// server does for one they have no right to revert.
class _NotRevertible extends FakeRepository {
  @override
  Future<ReviewDecideResult> decideReviewEntry(
    String entryId, {
    required String action,
    String? candidateMbid,
    String? mediaType,
    bool? useSuggested,
  }) async {
    final decided = await super.decideReviewEntry(
      entryId,
      action: action,
      candidateMbid: candidateMbid,
      mediaType: mediaType,
      useSuggested: useSuggested,
    );
    final e = decided.entry;
    return ReviewDecideResult(
      entry: ReviewEntry(
        id: e.id,
        kind: e.kind,
        status: e.status,
        mediaType: e.mediaType,
        origin: e.origin,
        trackCount: e.trackCount,
        createdAt: e.createdAt,
      ),
    );
  }
}

/// Decides, then fails every read of the queue after it.
class _RefetchFails extends FakeRepository {
  var _failing = false;

  @override
  Future<ReviewEntryPage> listReviewQueue({
    String? status,
    String? cursor,
    int? limit,
  }) async {
    if (_failing) {
      throw const WaxDeckApiException(
        code: 'transport',
        message: 'connection refused',
      );
    }
    return super.listReviewQueue(status: status, cursor: cursor, limit: limit);
  }

  @override
  Future<ReviewDecideResult> decideReviewEntry(
    String entryId, {
    required String action,
    String? candidateMbid,
    String? mediaType,
    bool? useSuggested,
  }) async {
    final decided = await super.decideReviewEntry(
      entryId,
      action: action,
      candidateMbid: candidateMbid,
      mediaType: mediaType,
      useSuggested: useSuggested,
    );
    _failing = true;
    return decided;
  }
}

/// rv-1 to rv-3 pending, in that order, rv-1 approvable.
void _seedThree(FakeRepository repo) {
  repo.reviewEntries = [
    testReviewEntry('rv-1'),
    testReviewEntry('rv-2', title: 'Second Album'),
    testReviewEntry('rv-3', title: 'Third Album'),
  ];
  repo.reviewEntryDetails['rv-1'] = _matchable('rv-1');
}

/// Holds a decision on [held] before it is made, until [release]
/// completes; every other decision goes at once.
class _HeldOn extends FakeRepository {
  _HeldOn(this.held);

  final String held;
  final release = Completer<void>();

  @override
  Future<ReviewDecideResult> decideReviewEntry(
    String entryId, {
    required String action,
    String? candidateMbid,
    String? mediaType,
    bool? useSuggested,
  }) async {
    if (entryId == held) await release.future;
    return super.decideReviewEntry(
      entryId,
      action: action,
      candidateMbid: candidateMbid,
      mediaType: mediaType,
      useSuggested: useSuggested,
    );
  }
}

/// Reads a decided entry's detail off its row, as the server does once
/// it is filed, so the pane draws it decided; holds a revert's answer
/// while [revertGate] is set.
class _Revertible extends FakeRepository {
  Completer<void>? revertGate;

  @override
  Future<ReviewDecideResult> decideReviewEntry(
    String entryId, {
    required String action,
    String? candidateMbid,
    String? mediaType,
    bool? useSuggested,
  }) {
    reviewEntryDetails.remove(entryId);
    return super.decideReviewEntry(
      entryId,
      action: action,
      candidateMbid: candidateMbid,
      mediaType: mediaType,
      useSuggested: useSuggested,
    );
  }

  @override
  Future<ReviewDecideResult> revertReviewEntry(String entryId) async {
    await revertGate?.future;
    return super.revertReviewEntry(entryId);
  }
}

/// Answers a decision on any entry in [warnings] with its warnings, as a
/// write-back that failed on a file.
class _Warns extends FakeRepository {
  _Warns({super.sessionState});

  final warnings = <String, List<String>>{};

  @override
  Future<ReviewDecideResult> decideReviewEntry(
    String entryId, {
    required String action,
    String? candidateMbid,
    String? mediaType,
    bool? useSuggested,
  }) async {
    final decided = await super.decideReviewEntry(
      entryId,
      action: action,
      candidateMbid: candidateMbid,
      mediaType: mediaType,
      useSuggested: useSuggested,
    );
    return ReviewDecideResult(
      entry: decided.entry,
      warnings: warnings[entryId] ?? const [],
    );
  }
}

/// Holds the read of an entry's detail while [detailGates] has a gate for
/// it, so the pane draws its skeleton for as long as a test needs.
class _DetailHeld extends FakeRepository {
  _DetailHeld({super.sessionState});

  final detailGates = <String, Completer<void>>{};

  @override
  Future<ReviewEntryDetail> getReviewEntry(String entryId) async {
    await detailGates[entryId]?.future;
    return super.getReviewEntry(entryId);
  }
}

const _admin = WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']);

/// Decides at once, then holds the answer until [release] completes.
class _HeldDecisions extends FakeRepository {
  _HeldDecisions({super.sessionState});

  final release = Completer<void>();

  @override
  Future<ReviewDecideResult> decideReviewEntry(
    String entryId, {
    required String action,
    String? candidateMbid,
    String? mediaType,
    bool? useSuggested,
  }) async {
    final decided = await super.decideReviewEntry(
      entryId,
      action: action,
      candidateMbid: candidateMbid,
      mediaType: mediaType,
      useSuggested: useSuggested,
    );
    await release.future;
    return decided;
  }

  @override
  Future<List<ReviewBulkOutcome>> decideReviewBulk(
    List<String> entryIds, {
    required String action,
  }) async {
    final outcomes = await super.decideReviewBulk(entryIds, action: action);
    await release.future;
    return outcomes;
  }
}

/// Pages the queue by keyset, as the server does: a cursor names the last
/// row read, and the page after it starts there wherever the rows before
/// it went. Holds every read while [gate] is set, and refuses each read
/// from the head while [headsFail] is.
class _Keyset extends FakeRepository {
  Completer<void>? gate;
  var headsFail = false;

  @override
  Future<ReviewEntryPage> listReviewQueue({
    String? status,
    String? cursor,
    int? limit,
  }) async {
    await gate?.future;
    if (headsFail && cursor == null) {
      throw const WaxDeckApiException(
        code: 'transport',
        message: 'connection refused',
      );
    }
    final after = cursor == null
        ? -1
        : reviewEntries.indexWhere((entry) => entry.id == cursor);
    final rows = [
      for (final (at, entry) in reviewEntries.indexed)
        if (at > after && (status == null || entry.status == status)) entry,
    ];
    final page = rows.take(limit ?? 50).toList();
    return ReviewEntryPage(
      entries: page,
      nextCursor: rows.length > page.length ? page.last.id : null,
    );
  }
}

void main() {
  testWidgets('a failed queue draws Try again busy while it retries', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..reviewError = const WaxDeckApiException(
        code: 'internal',
        message: 'down',
        statusCode: 500,
      );
    await _pump(tester, appContainer(repo: repo));
    await tester.pump();
    // Every retry from here on waits, as on a server that has gone away.
    repo.reviewQueueGate = Completer<void>();
    await tester.pump(const Duration(seconds: 1));
    await tester.pump();

    final retry = find.widgetWithText(WaxButton, 'Try again');
    expect(retry, findsOneWidget);
    expect(tester.widget<WaxButton>(retry).busy, isTrue);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('the next page of the queue is a ghost row that fits its slot', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..reviewEntries = [
        for (var i = 0; i <= ReviewQueueController.pageSize; i++)
          testReviewEntry('rv-$i'),
      ];
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();

    final rowHeight = tester.getSize(_row('rv-0')).height;
    repo.reviewQueueGate = Completer<void>();
    final loading = container.read(reviewQueueProvider.notifier).loadMore();
    await tester.pump();
    await tester.scrollUntilVisible(
      find.byType(SkeletonShapes),
      400,
      scrollable: find.byType(Scrollable).first,
    );

    // The slot is the list's fixed row extent, which is what the real
    // rows measure: the ghost stands exactly where one of them would.
    expect(
      tester.getSize(find.byType(SkeletonShapes)).height,
      moreOrLessEquals(rowHeight),
    );
    expect(find.byType(WaxSpinner), findsNothing);
    expect(tester.takeException(), isNull);
    repo.reviewQueueGate!.complete();
    await loading;
    await tester.pumpAndSettle();
  });

  testWidgets('the queue loading ghost fits a short window', (tester) async {
    tester.view.physicalSize = const Size(900, 240);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository()..reviewEntries = [testReviewEntry('rv-1')];
    repo.reviewQueueGate = Completer<void>();
    await mountApp(
      tester,
      const ReviewScreen(),
      container: appContainer(repo: repo),
      routed: false,
    );
    await tester.pump();

    expect(find.byType(SkeletonShapes), findsOneWidget);
    expect(tester.takeException(), isNull);
    repo.reviewQueueGate!.complete();
    await tester.pumpAndSettle();
  });

  testWidgets('the Decided chip counts skipped and discarded entries', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry('rv-1'),
      testReviewEntry('rv-2', status: 'applied'),
      testReviewEntry('rv-3', status: 'skipped'),
      testReviewEntry('rv-4', status: 'discarded'),
    ];
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    expect(find.text('Pending (1)'), findsOneWidget);
    expect(find.text('Decided (3)'), findsOneWidget);
  });

  testWidgets("the queue pads none of the window's insets: the page and "
      'its bar have taken them', (tester) async {
    const insets = FakeViewPadding(top: 24, bottom: 34);
    tester.view
      ..padding = insets
      ..viewPadding = insets;
    final repo = FakeRepository()..reviewEntries = [testReviewEntry('rv-1')];
    await _pump(tester, appContainer(repo: repo));
    await tester.pump();

    final list = find
        .ancestor(of: _row('rv-1'), matching: find.byType(ListView))
        .first;
    expect(
      tester
          .widget<SliverPadding>(
            find.descendant(of: list, matching: find.byType(SliverPadding)),
          )
          .padding,
      EdgeInsets.zero,
    );
    expect(tester.getRect(list).bottom, 1400 - 34, reason: 'its foot');
  });

  testWidgets("selecting, the bulk bar's surface reaches the window's edges "
      'at the foot, its controls and the queue above it clear of the '
      'insets', (tester) async {
    const insets = FakeViewPadding(left: 40, right: 30, bottom: 20);
    tester.view
      ..padding = insets
      ..viewPadding = insets;
    final repo = FakeRepository()..reviewEntries = [testReviewEntry('rv-1')];
    await _pump(tester, appContainer(repo: repo));
    // The count and the buttons on one line, in the test's wide glyphs.
    tester.view.physicalSize = const Size(900, 1400);
    await tester.pumpAndSettle();
    await tester.longPress(_row('rv-1'));
    await tester.pumpAndSettle();

    final bulk = tester.getRect(
      find.byWidgetPredicate(
        (widget) => widget.runtimeType.toString() == '_BulkBar',
      ),
    );
    expect((bulk.left, bulk.right, bulk.bottom), (0.0, 900.0, 1400.0));
    final skip = tester.getRect(
      find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip),
    );
    expect(skip.right, 900 - 30 - 16.0, reason: 'its controls, the end');
    expect(skip.bottom, lessThanOrEqualTo(1400 - 20.0));
    final queue = tester.getRect(
      find.ancestor(of: _row('rv-1'), matching: find.byType(ListView)).first,
    );
    expect((queue.left, queue.right, queue.bottom), (40.0, 870.0, bulk.top));
  });

  testWidgets('renders entries with best-candidate and identifying rows', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry(
        'rv-1',
        best: const CandidateSummary(
          mbid: 'mb-1',
          title: 'Neon Meridian',
          artist: 'The Cardinal Waves',
          year: 2011,
          similarityPct: 94,
        ),
      ),
      testReviewEntry(
        'rv-2',
        title: 'Mystery Tape',
        identifying: true,
        origin: 'upload',
      ),
    ];
    await _pump(tester, appContainer(repo: repo));
    // No pumpAndSettle: the identifying row's spinner animates forever.
    await tester.pump();
    await tester.pump();

    expect(_row('rv-1'), findsOneWidget);
    expect(
      find.text('10 tracks, 94% Neon Meridian, The Cardinal Waves (2011)'),
      findsOneWidget,
    );
    final identifyingRow = _row('rv-2');
    expect(
      find.descendant(of: identifyingRow, matching: find.byType(WaxSpinner)),
      findsOneWidget,
    );
    expect(
      find.descendant(of: identifyingRow, matching: find.text('Upload')),
      findsOneWidget,
    );
  });

  testWidgets("a row leads with the entry's picture, and without one its "
      "medium's glyph", (tester) async {
    const art = '/api/v1/review/queue/rv-1/art?v=c3';
    final repo = FakeRepository()
      ..reviewEntries = [
        testReviewEntry('rv-1', artUrl: art),
        testReviewEntry('rv-2', title: 'Second Album'),
        testReviewEntry(
          'rv-3',
          title: 'Third Album',
          mediaType: MediaType.audiobook,
        ),
      ];
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();

    final store = container.read(artworkStoreProvider) as FakeArtworkStore;
    expect(store.requested.toSet(), {art});
    for (final (id, glyph) in [
      ('rv-2', WaxIcons.music),
      ('rv-3', WaxIcons.audiobooks),
    ]) {
      final picture = find.descendant(
        of: _row(id),
        matching: find.byType(ArtworkImage),
      );
      expect(picture, findsOneWidget, reason: id);
      expect(
        find.descendant(
          of: picture,
          matching: find.byWidgetPredicate(
            (w) => w is WaxIcon && w.glyph == glyph,
          ),
        ),
        findsOneWidget,
        reason: id,
      );
      expect(tester.getRect(picture).size, const Size.square(56));
    }
    // The picture is decoration: the row says its text and nothing more.
    expect(
      tester.getSemantics(_row('rv-1')).label,
      'Neon Meridian by The Cardinal Waves, 10 tracks, no candidates, Music',
    );
  });

  group('a row speaks what it shows', () {
    String label(WidgetTester tester, String id) =>
        tester.getSemantics(_row(id)).label;

    testWidgets('its name, its best candidate with the percentage, and its '
        'origin', (tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry(
            'rv-1',
            best: const CandidateSummary(
              mbid: 'mb-1',
              title: 'Long Dive',
              artist: 'Mono Tides',
              year: 2019,
              similarityPct: 45.6,
            ),
          ),
          testReviewEntry('rv-2', title: 'Night Ferries', trackCount: 1),
        ];
      await _pump(tester, appContainer(repo: repo));
      await tester.pumpAndSettle();

      expect(
        label(tester, 'rv-1'),
        'Neon Meridian by The Cardinal Waves, '
        '10 tracks, 45% Long Dive, Mono Tides (2019), Music',
      );
      expect(
        label(tester, 'rv-2'),
        'Night Ferries by The Cardinal Waves, 1 track, no candidates, Music',
      );
    });

    testWidgets('an upload with duplicates says the origin and the chip, and '
        'one identifying says so', (tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry('rv-1', origin: 'upload', duplicateCount: 2),
          testReviewEntry(
            'rv-2',
            title: 'Mystery Tape',
            artist: null,
            identifying: true,
            origin: 'acquisition',
          ),
        ];
      await _pump(tester, appContainer(repo: repo));
      // No pumpAndSettle: the identifying row's spinner animates forever.
      await tester.pump();
      await tester.pump();

      expect(
        label(tester, 'rv-1'),
        'Neon Meridian by The Cardinal Waves, '
        '10 tracks, no candidates, Upload, 2 duplicates',
      );
      expect(label(tester, 'rv-2'), 'Mystery Tape, Identifying, Acquired');
    });

    testWidgets('a failed re-search wins over the best it kept', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry(
            'rv-1',
            title: 'Kept Tape',
            trackCount: 1,
            best: _best,
            identifyFailure: 'exhausted',
          ),
        ];
      await _pump(tester, appContainer(repo: repo));
      await tester.pump();
      await tester.pump();

      expect(
        find.descendant(
          of: _row('rv-1'),
          matching: find.text('1 track, could not identify'),
        ),
        findsOneWidget,
      );
      expect(
        label(tester, 'rv-1'),
        'Kept Tape by The Cardinal Waves, 1 track, could not identify, Music',
      );
    });

    testWidgets('an identifying row says where its identification stands, '
        'and a failed one says so', (tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry(
            'rv-1',
            title: 'Waiting Tape',
            identifying: true,
            identifyState: 'queued',
          ),
          testReviewEntry(
            'rv-2',
            title: 'Running Tape',
            identifying: true,
            identifyState: 'running',
          ),
          testReviewEntry(
            'rv-3',
            title: 'Retrying Tape',
            identifying: true,
            identifyState: 'retrying',
          ),
          testReviewEntry(
            'rv-4',
            title: 'Failed Tape',
            trackCount: 1,
            identifyFailure: 'exhausted',
          ),
        ];
      await _pump(tester, appContainer(repo: repo));
      // No pumpAndSettle: a running row's spinner animates forever.
      await tester.pump();
      await tester.pump();

      expect(
        find.descendant(of: _row('rv-1'), matching: find.byType(WaxSpinner)),
        findsNothing,
      );
      expect(
        find.descendant(of: _row('rv-2'), matching: find.byType(WaxSpinner)),
        findsOneWidget,
      );
      expect(
        find.descendant(of: _row('rv-3'), matching: find.byType(WaxSpinner)),
        findsNothing,
      );
      expect(
        find.descendant(
          of: _row('rv-1'),
          matching: find.text('Waiting to identify'),
        ),
        findsOneWidget,
      );
      expect(
        find.descendant(of: _row('rv-2'), matching: find.text('Identifying')),
        findsOneWidget,
      );
      expect(
        find.descendant(
          of: _row('rv-3'),
          matching: find.text('Lookup failed, it will be tried again'),
        ),
        findsOneWidget,
      );
      expect(
        find.descendant(
          of: _row('rv-4'),
          matching: find.text('1 track, could not identify'),
        ),
        findsOneWidget,
      );
      expect(
        label(tester, 'rv-1'),
        'Waiting Tape by The Cardinal Waves, Waiting to identify, Music',
      );
      expect(
        label(tester, 'rv-2'),
        'Running Tape by The Cardinal Waves, Identifying, Music',
      );
      expect(
        label(tester, 'rv-3'),
        'Retrying Tape by The Cardinal Waves, Lookup failed, it will be tried again, Music',
      );
      expect(
        label(tester, 'rv-4'),
        'Failed Tape by The Cardinal Waves, 1 track, could not identify, Music',
      );
    });

    testWidgets('a decided row leads its second line with how it was decided', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry(
            'rv-1',
            status: 'skipped',
            origin: 'upload',
            duplicateCount: 1,
          ),
        ];
      final container = appContainer(repo: repo);
      container
          .read(reviewFilterProvider.notifier)
          .select(ReviewFilter.decided);
      await _pump(tester, container);
      await tester.pumpAndSettle();

      // A decided row draws no duplicates chip, and says none.
      expect(
        label(tester, 'rv-1'),
        'Neon Meridian by The Cardinal Waves, '
        'Skipped: 10 tracks, no candidates, Upload',
      );
    });

    testWidgets('in Spanish, from the Spanish row', (tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry('rv-1', origin: 'upload', duplicateCount: 1),
        ];
      await _pump(tester, appContainer(repo: repo), locale: const Locale('es'));
      await tester.pumpAndSettle();

      expect(
        label(tester, 'rv-1'),
        'Neon Meridian de The Cardinal Waves, '
        '10 pistas, sin candidatos, Subida, 1 duplicado',
      );
    });
  });

  for (final (locale, sign, tracks) in const [
    ('en', '%', 'tracks'),
    ('es', ' %', 'pistas'),
  ]) {
    testWidgets('a best candidate reads 100 only for an identical match, '
        'in $locale', (tester) async {
      CandidateSummary best(double pct) => CandidateSummary(
        mbid: 'mb-1',
        title: 'Neon Meridian',
        artist: 'The Cardinal Waves',
        similarityPct: pct,
      );
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry('rv-1', best: best(100)),
          testReviewEntry('rv-2', best: best(99.6)),
          // 57 as a sum of weighted parts can arrive.
          testReviewEntry('rv-3', best: best(56.99999999999999)),
        ];
      await _pump(tester, appContainer(repo: repo), locale: Locale(locale));
      await tester.pumpAndSettle();

      for (final (id, figure) in [
        ('rv-1', '100'),
        ('rv-2', '99'),
        ('rv-3', '57'),
      ]) {
        expect(
          find.descendant(
            of: _row(id),
            matching: find.text(
              '10 $tracks, $figure$sign Neon Meridian, The Cardinal Waves',
            ),
          ),
          findsOneWidget,
          reason: id,
        );
      }
    });
  }

  testWidgets("a decided row's status is worded in the reader's language", (
    tester,
  ) async {
    final repo = FakeRepository()
      ..reviewEntries = [testReviewEntry('rv-1', status: 'as-is')];
    // Chosen ahead: the Spanish chips run past a phone's width.
    final container = appContainer(repo: repo);
    container.read(reviewFilterProvider.notifier).select(ReviewFilter.decided);
    await _pump(tester, container, locale: const Locale('es'));
    await tester.pumpAndSettle();

    expect(
      find.descendant(
        of: _row('rv-1'),
        matching: find.text('Conservada como llegó: 10 pistas, sin candidatos'),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(of: _row('rv-1'), matching: find.textContaining('as-is')),
      findsNothing,
    );
  });

  testWidgets('an as-is filed under the suggested name reads so on its '
      'row, and a plain one keeps its words', (tester) async {
    final repo = FakeRepository()
      ..reviewEntries = [
        testReviewEntry(
          'rv-1',
          status: 'as-is',
          filedName: const ReviewName(artist: 'Mono Tides', title: 'Long Dive'),
        ),
        testReviewEntry('rv-2', status: 'as-is'),
      ];
    final container = appContainer(repo: repo);
    container.read(reviewFilterProvider.notifier).select(ReviewFilter.decided);
    await _pump(tester, container);
    await tester.pumpAndSettle();

    expect(
      find.descendant(
        of: _row('rv-1'),
        matching: find.text('Suggested name: 10 tracks, no candidates'),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: _row('rv-2'),
        matching: find.text('Kept as delivered: 10 tracks, no candidates'),
      ),
      findsOneWidget,
    );
  });

  group('the filter', () {
    /// The app's own table at [width], on the queue, signed in as an
    /// account that can add, so home draws its review notice.
    Future<GoRouter> openQueue(
      WidgetTester tester,
      ProviderContainer container, {
      double width = 700,
    }) async {
      tester.view.physicalSize = Size(width, 1400);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await mountApp(tester, const Scaffold(), container: container);
      final router = GoRouter.of(tester.element(find.byType(Scaffold).first));
      router.go(WaxRoute.review);
      await tester.pumpAndSettle();
      return router;
    }

    FakeRepository seeded() =>
        FakeRepository(
            sessionState: const SessionState(
              authenticated: true,
              user: WaxDeckUser(
                id: 'us-1',
                username: 'admin',
                roles: ['admin'],
                uploadEnabled: true,
              ),
            ),
          )
          ..reviewEntries = [
            testReviewEntry('rv-1'),
            testReviewEntry(
              'rv-2',
              // Undone, an import stays among the decided.
              kind: 'import',
              status: 'applied',
              title: 'Second Album',
              revertible: true,
            ),
          ];

    Future<void> pickDecided(WidgetTester tester) async {
      await tester.tap(
        find.bySemanticsIdentifier(
          SemanticsIds.reviewFilter(ReviewFilter.decided.name),
        ),
      );
      await tester.pumpAndSettle();
      _expectDecided();
    }

    testWidgets("starts at Pending when home's notice opens the queue", (
      tester,
    ) async {
      final router = await openQueue(tester, appContainer(repo: seeded()));
      await pickDecided(tester);

      router.go(WaxRoute.home);
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.homeReviewPendingOpen),
      );
      await tester.pumpAndSettle();

      _expectPending();
    });

    // Home is another branch of the shell, which keeps the queue's page
    // while it shows. Tasks shares the queue's branch and replaces it.
    for (final elsewhere in [WaxRoute.home, WaxRoute.tasks]) {
      testWidgets('starts at Pending when the sidebar opens the queue from '
          '$elsewhere', (tester) async {
        final router = await openQueue(tester, appContainer(repo: seeded()));
        await pickDecided(tester);

        router.go(elsewhere);
        await tester.pumpAndSettle();
        // What the sidebar's review entry does.
        router.go(WaxRoute.review);
        await tester.pumpAndSettle();

        _expectPending();
      });
    }

    testWidgets('holds while an entry opens beside the queue, is decided '
        'and the queue is read again', (tester) async {
      final container = appContainer(repo: seeded());
      final router = await openQueue(tester, container, width: 1400);
      await pickDecided(tester);

      await tester.tap(_row('rv-2'));
      await tester.pumpAndSettle();
      expect(
        router.routerDelegate.currentConfiguration.uri.path,
        WaxRoute.reviewEntry('rv-2'),
      );
      _expectDecided();

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewRevert));
      await tester.pumpAndSettle();
      _expectDecided();

      container.invalidate(reviewQueueProvider);
      await tester.pumpAndSettle();
      _expectDecided();
    });

    testWidgets('holds while an entry takes the whole page and the queue '
        'comes back', (tester) async {
      final router = await openQueue(tester, appContainer(repo: seeded()));
      await pickDecided(tester);

      await tester.tap(_row('rv-2'));
      await tester.pumpAndSettle();
      expect(find.byType(ReviewEntryScreen), findsOneWidget);
      router.go(WaxRoute.review);
      await tester.pumpAndSettle();

      _expectDecided();
    });
  });

  group("the queue keeps its place where an entry takes the list's", () {
    const admin = SessionState(
      authenticated: true,
      user: WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']),
    );

    /// Forty pending entries, rv-00 to rv-39, then forty decided.
    FakeRepository forty() =>
        FakeRepository(sessionState: admin)
          ..reviewEntries = [
            for (var i = 0; i < 40; i++)
              testReviewEntry('rv-${'$i'.padLeft(2, '0')}', best: _best),
            for (var i = 0; i < 40; i++)
              testReviewEntry('dc-${'$i'.padLeft(2, '0')}', status: 'applied'),
          ];

    /// The app's own table at [width], on the queue.
    Future<GoRouter> openQueue(
      WidgetTester tester,
      ProviderContainer container, {
      double width = 700,
    }) async {
      tester.view
        ..physicalSize = Size(width, 1400)
        ..devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await mountApp(tester, const Scaffold(), container: container);
      final router = GoRouter.of(tester.element(find.byType(Scaffold).first));
      router.go(WaxRoute.review);
      await tester.pumpAndSettle();
      return router;
    }

    /// The queue's scroll position, from a row it draws.
    ScrollPosition list(WidgetTester tester, String id) =>
        Scrollable.of(tester.element(_row(id))).position;

    double topOf(WidgetTester tester, String id) =>
        tester.getTopLeft(_row(id)).dy;

    void expectCursor(WidgetTester tester, String id) => expect(
      _surfaceOf(tester, id),
      WaxColors.of(tester.element(_row(id))).accentContainer,
      reason: 'the cursor is on $id',
    );

    /// Scrolls the queue twenty rows down, then opens rv-25 by a tap.
    /// Answers where rv-25 was drawn.
    Future<double> scrollAndOpen(WidgetTester tester) async {
      list(tester, 'rv-00').jumpTo(20 * 76.0);
      await tester.pumpAndSettle();
      final top = topOf(tester, 'rv-25');
      await tester.tap(_row('rv-25'));
      await tester.pumpAndSettle();
      expect(find.byType(ReviewEntryScreen), findsOneWidget);
      return top;
    }

    testWidgets('across opening an entry and Back', (tester) async {
      await openQueue(tester, appContainer(repo: forty()));
      final top = await scrollAndOpen(tester);

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.navBack));
      await tester.pumpAndSettle();

      expect(find.byType(ReviewEntryScreen), findsNothing);
      expect(list(tester, 'rv-25').pixels, 20 * 76.0);
      expect(topOf(tester, 'rv-25'), top);
      expectCursor(tester, 'rv-25');
      // The keys go on from it.
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      expectCursor(tester, 'rv-26');
    });

    testWidgets('across deciding on the entry page: the decided row gone, '
        'the cursor on the row that took its place', (tester) async {
      final repo = forty();
      await openQueue(tester, appContainer(repo: repo));
      final top = await scrollAndOpen(tester);

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewSkip));
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls.single.entryId, 'rv-25');
      expect(find.byType(ReviewEntryScreen), findsNothing);
      expect(_row('rv-25'), findsNothing);
      expect(list(tester, 'rv-26').pixels, 20 * 76.0);
      expect(topOf(tester, 'rv-26'), top);
      expectCursor(tester, 'rv-26');
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.last.entryId, 'rv-26');
    });

    testWidgets('with rows arrived above meanwhile, its row where it was', (
      tester,
    ) async {
      final repo = forty();
      final container = appContainer(repo: repo);
      await openQueue(tester, container);
      final top = await scrollAndOpen(tester);

      // Two imports land while the entry is read: the queue is newest
      // first.
      repo.reviewEntries = [
        testReviewEntry('rv-new-1', best: _best),
        testReviewEntry('rv-new-2', best: _best),
        ...repo.reviewEntries,
      ];
      container.invalidate(reviewQueueProvider);
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.navBack));
      await tester.pumpAndSettle();

      expect(list(tester, 'rv-25').pixels, 22 * 76.0);
      expect(topOf(tester, 'rv-25'), top);
      expectCursor(tester, 'rv-25');
    });

    testWidgets('across a window resized across the two-pane width and back', (
      tester,
    ) async {
      await openQueue(tester, appContainer(repo: forty()));
      await scrollAndOpen(tester);

      // Wide enough for the list beside the entry it shows.
      tester.view.physicalSize = const Size(1400, 1400);
      await tester.pumpAndSettle();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewPane),
        findsOneWidget,
      );
      // The shell's chrome differs between the widths, the list's own
      // offset does not.
      expect(list(tester, 'rv-25').pixels, 20 * 76.0);
      expectCursor(tester, 'rv-25');

      // Scrolled beside the entry, then narrowed and widened again.
      list(tester, 'rv-25').jumpTo(15 * 76.0);
      await tester.pumpAndSettle();
      final beside = topOf(tester, 'rv-25');
      tester.view.physicalSize = const Size(700, 1400);
      await tester.pumpAndSettle();
      expect(find.byType(ReviewEntryScreen), findsOneWidget);
      tester.view.physicalSize = const Size(1400, 1400);
      await tester.pumpAndSettle();
      expect(list(tester, 'rv-25').pixels, 15 * 76.0);
      expect(topOf(tester, 'rv-25'), beside);

      // And the list alone below the width, the pane closed.
      await tester.sendKeyEvent(LogicalKeyboardKey.escape);
      await tester.pumpAndSettle();
      tester.view.physicalSize = const Size(700, 1400);
      await tester.pumpAndSettle();
      expect(list(tester, 'rv-25').pixels, 15 * 76.0);
      expectCursor(tester, 'rv-25');
    });

    /// The queue's scroll position, whatever rows it draws.
    ScrollPosition shown(WidgetTester tester) => tester
        .state<ScrollableState>(
          find
              .descendant(
                of: find.byType(ListView),
                matching: find.byType(Scrollable),
              )
              .first,
        )
        .position;

    Future<void> pick(WidgetTester tester, ReviewFilter filter) async {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewFilter(filter.name)),
      );
      await tester.pumpAndSettle();
    }

    testWidgets('a filter picked on the page starts its listing at the top', (
      tester,
    ) async {
      await openQueue(tester, appContainer(repo: forty()));
      list(tester, 'rv-00').jumpTo(20 * 76.0);
      await tester.pumpAndSettle();

      await pick(tester, ReviewFilter.decided);

      expect(shown(tester).pixels, 0);
    });

    testWidgets('a refresh in place of the same listing keeps the offset', (
      tester,
    ) async {
      final repo = forty();
      final container = appContainer(repo: repo);
      await openQueue(tester, container);
      list(tester, 'rv-00').jumpTo(20 * 76.0);
      await tester.pumpAndSettle();

      repo.reviewEntries = [
        for (final entry in repo.reviewEntries)
          if (entry.id != 'rv-02') entry,
      ];
      container.invalidate(reviewQueueProvider);
      await tester.pumpAndSettle();

      expect(_row('rv-02'), findsNothing);
      expect(shown(tester).pixels, 20 * 76.0);
    });

    testWidgets('the place it came back to is used once: a list drawn again '
        'after an empty filter starts at the top', (tester) async {
      await openQueue(tester, appContainer(repo: forty()));
      await scrollAndOpen(tester);
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.navBack));
      await tester.pumpAndSettle();
      expect(list(tester, 'rv-25').pixels, 20 * 76.0);
      list(tester, 'rv-25').jumpTo(0);
      await tester.pumpAndSettle();

      await pick(tester, ReviewFilter.autoApplied);
      expect(find.byType(ListView), findsNothing, reason: 'nothing there');
      await pick(tester, ReviewFilter.pending);

      expect(shown(tester).pixels, 0);
    });

    testWidgets('but a filter changed meanwhile starts at its top', (
      tester,
    ) async {
      final router = await openQueue(tester, appContainer(repo: forty()));
      await tester.tap(
        find.bySemanticsIdentifier(
          SemanticsIds.reviewFilter(ReviewFilter.decided.name),
        ),
      );
      await tester.pumpAndSettle();
      list(tester, 'dc-00').jumpTo(20 * 76.0);
      await tester.pumpAndSettle();
      await tester.tap(_row('dc-25'));
      await tester.pumpAndSettle();
      expect(find.byType(ReviewEntryScreen), findsOneWidget);

      // Away from review, which puts the filter back to Pending, and back
      // as the sidebar comes back.
      router.go(WaxRoute.home);
      await tester.pumpAndSettle();
      router.go(WaxRoute.review);
      await tester.pumpAndSettle();

      expect(list(tester, 'rv-00').pixels, 0);
      expect(
        _surfaceOf(tester, 'rv-00'),
        isNot(WaxColors.of(tester.element(_row('rv-00'))).accentContainer),
      );
    });
  });

  testWidgets('a row says how many of its files the library holds', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry('rv-1', origin: 'upload', duplicateCount: 2),
      testReviewEntry('rv-2', origin: 'upload'),
    ];
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    expect(
      find.descendant(of: _row('rv-1'), matching: find.text('2 duplicates')),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: _row('rv-2'),
        matching: find.textContaining('duplicate'),
      ),
      findsNothing,
    );
  });

  testWidgets('a decided row drops its duplicates chip', (tester) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry('rv-1', origin: 'upload', duplicateCount: 1),
      testReviewEntry(
        'rv-2',
        origin: 'upload',
        status: 'as-is',
        duplicateCount: 1,
      ),
    ];
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(
        SemanticsIds.reviewFilter(ReviewFilter.decided.name),
      ),
    );
    await tester.pumpAndSettle();

    expect(_row('rv-2'), findsOneWidget);
    expect(
      find.descendant(of: _row('rv-2'), matching: find.text('1 duplicate')),
      findsNothing,
    );
  });

  testWidgets('j and k move the selection and a approves it', (tester) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry('rv-1', best: _best),
      testReviewEntry('rv-2', title: 'Second Album', best: _best),
    ];
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    // Down twice, back up once: the selection must land on the first
    // row again, and a decides exactly that row.
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyK);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    await tester.pumpAndSettle();

    expect(repo.decideReviewCalls, hasLength(1));
    expect(repo.decideReviewCalls.single.entryId, 'rv-1');
    expect(repo.decideReviewCalls.single.action, 'approve');
    expect(repo.decideReviewCalls.single.mediaType, isNull);
  });

  testWidgets('a sends a staged row\'s medium', (tester) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry('rv-1', origin: 'upload', best: _best),
    ];
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    await tester.pumpAndSettle();

    expect(repo.decideReviewCalls.single.action, 'approve');
    expect(repo.decideReviewCalls.single.mediaType, 'music');
  });

  testWidgets('a does not approve an audiobook against a release', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry('rv-1', origin: 'upload', mediaType: MediaType.audiobook),
    ];
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();
    final raised = <String?>[];
    container.listen(
      shellMessagesProvider,
      (_, next) => raised.add(shellMessageText(next)),
    );

    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls, isEmpty);
    expect(raised, [
      'Neon Meridian: An audiobook cannot be matched to a release. Open it to '
          'import it as delivered.',
    ]);

    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls.single.action, 'skip');
  });

  group('off the entry shown, a key that cannot decide says so', () {
    /// The queue at [locale] over [entries], messages raised listened to.
    Future<(FakeRepository, List<String?>)> queueOf(
      WidgetTester tester,
      List<ReviewEntry> entries, {
      Locale locale = const Locale('en'),
    }) async {
      final repo = FakeRepository()..reviewEntries = entries;
      final container = appContainer(repo: repo);
      await _pump(tester, container, locale: locale);
      // Frames, not settling: an identifying row's spinner never stops.
      await _frames(tester);
      final raised = <String?>[];
      container.listen(
        shellMessagesProvider,
        (_, next) => raised.add(shellMessageText(next)),
      );
      return (repo, raised);
    }

    Future<void> press(WidgetTester tester, LogicalKeyboardKey key) async {
      await tester.sendKeyEvent(key);
      await _frames(tester);
    }

    testWidgets('a on a row still identifying', (tester) async {
      final (repo, raised) = await queueOf(tester, [
        testReviewEntry('rv-1', identifying: true, best: _best),
      ]);
      await press(tester, LogicalKeyboardKey.keyJ);
      await press(tester, LogicalKeyboardKey.keyA);

      expect(repo.decideReviewCalls, isEmpty);
      expect(raised, [
        'Neon Meridian: Identifying: approve once the candidate lookup has '
            'finished',
      ]);
    });

    testWidgets('a on a row with no candidate', (tester) async {
      final (repo, raised) = await queueOf(tester, [testReviewEntry('rv-1')]);
      await press(tester, LogicalKeyboardKey.keyJ);
      await press(tester, LogicalKeyboardKey.keyA);

      expect(repo.decideReviewCalls, isEmpty);
      expect(raised, ['Neon Meridian: No candidate to approve']);
    });

    testWidgets("in the reader's language", (tester) async {
      final (repo, raised) = await queueOf(tester, [
        testReviewEntry('rv-1', identifying: true, best: _best),
        testReviewEntry('rv-2', title: 'Second Album'),
      ], locale: const Locale('es'));
      await press(tester, LogicalKeyboardKey.keyJ);
      await press(tester, LogicalKeyboardKey.keyA);
      await press(tester, LogicalKeyboardKey.keyJ);
      await press(tester, LogicalKeyboardKey.keyA);

      expect(repo.decideReviewCalls, isEmpty);
      expect(raised, [
        'Neon Meridian: Identificando: aprueba cuando termine la búsqueda de '
            'candidatos',
        'Second Album: No hay ningún candidato que aprobar',
      ]);
    });

    // A skip or an unofficial release takes none of the candidates the
    // search is replacing.
    for (final (key, action) in [
      (LogicalKeyboardKey.keyS, 'skip'),
      (LogicalKeyboardKey.keyU, 'unofficial'),
    ]) {
      testWidgets('but $action decides a row still identifying', (
        tester,
      ) async {
        final (repo, raised) = await queueOf(tester, [
          testReviewEntry('rv-1', identifying: true),
        ]);
        await press(tester, LogicalKeyboardKey.keyJ);
        await press(tester, key);

        expect(repo.decideReviewCalls.single.action, action);
        expect(raised, ['Decided 1 entry']);
      });
    }
  });

  group('a key decision from the list confirms', () {
    for (final (key, action) in [
      (LogicalKeyboardKey.keyA, 'approve'),
      (LogicalKeyboardKey.keyS, 'skip'),
      (LogicalKeyboardKey.keyU, 'unofficial'),
    ]) {
      testWidgets('$action, with its undo', (tester) async {
        final repo = FakeRepository()
          ..reviewEntries = [
            testReviewEntry('rv-1', best: _best),
            testReviewEntry('rv-2', title: 'Second Album'),
          ];
        final container = appContainer(repo: repo);
        await _pump(tester, container);
        await tester.pumpAndSettle();

        await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
        await tester.pump();
        await tester.sendKeyEvent(key);
        await tester.pumpAndSettle();
        expect(repo.decideReviewCalls.single.action, action);
        final message = container.read(shellMessagesProvider)!;
        expect(shellMessageText(message), 'Decided 1 entry');
        expect(message.actionLabel, 'Undo');

        message.onAction!();
        await tester.pumpAndSettle();
        expect(repo.revertedReviewEntryIds, ['rv-1']);
        expect(
          shellMessageText(container.read(shellMessagesProvider)),
          '"Neon Meridian" is back in the queue.',
        );
        expect(_row('rv-1'), findsOneWidget);
      });
    }

    testWidgets('and says when a later decision has to be undone first', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..reviewEntries = [testReviewEntry('rv-1', best: _best)];
      final container = appContainer(repo: repo);
      await _pump(tester, container);
      await tester.pumpAndSettle();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.pumpAndSettle();

      repo.reviewError = const WaxDeckApiException(
        code: 'conflict',
        message: 'the server says so',
        statusCode: 409,
        params: {'reason': 'later-decision'},
      );
      container.read(shellMessagesProvider)!.onAction!();
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, isEmpty);
      expect(
        shellMessageText(container.read(shellMessagesProvider)),
        contains(
          'A later decision changed some of the same tracks. '
          'Revert that one first, then try again.',
        ),
      );
    });

    testWidgets('with no undo where the server says it cannot be taken back', (
      tester,
    ) async {
      final repo = _NotRevertible()
        ..reviewEntries = [testReviewEntry('rv-1', best: _best)];
      final container = appContainer(repo: repo);
      await _pump(tester, container);
      await tester.pumpAndSettle();

      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();

      final message = container.read(shellMessagesProvider)!;
      expect(shellMessageText(message), 'Decided 1 entry');
      expect(message.actionLabel, isNull);
      expect(message.onAction, isNull);
    });
  });

  group('a decided row leaves the list', () {
    testWidgets('before the queue reads again', (tester) async {
      final repo = FakeRepository();
      _seedThree(repo);
      await _pump(tester, appContainer(repo: repo));
      await tester.pumpAndSettle();
      final read = repo.reviewQueueGate = Completer<void>();

      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await _frames(tester);
      expect(repo.decideReviewCalls.single.entryId, 'rv-1');
      expect(_row('rv-1'), findsNothing);

      read.complete();
      await tester.pumpAndSettle();
      expect(_row('rv-1'), findsNothing);
      expect(_row('rv-2'), findsOneWidget);
    });

    testWidgets("with a bulk decision's others, before the queue reads "
        'again', (tester) async {
      final repo = FakeRepository();
      _seedThree(repo);
      await _pump(tester, appContainer(repo: repo));
      await tester.pumpAndSettle();
      final read = repo.reviewQueueGate = Completer<void>();

      await tester.longPress(_row('rv-1'));
      await tester.pump();
      await tester.tap(_row('rv-3'));
      await tester.pump();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
      await _frames(tester);
      expect(repo.decideBulkCalls.single.entryIds, ['rv-1', 'rv-3']);
      expect(_row('rv-1'), findsNothing);
      expect(_row('rv-3'), findsNothing);
      expect(_row('rv-2'), findsOneWidget);

      read.complete();
      await tester.pumpAndSettle();
    });

    testWidgets('and a read begun before the decision does not bring it '
        'back', (tester) async {
      final repo = _StaleReads();
      _seedThree(repo);
      final container = appContainer(repo: repo);
      await _pump(tester, container);
      await tester.pumpAndSettle();

      // A refresh out, as a hint starts one, holding the rows as they are.
      final stale = repo.readGate = Completer<void>();
      container.invalidate(reviewQueueProvider);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await _frames(tester);
      expect(repo.decideReviewCalls.single.entryId, 'rv-1');
      expect(_row('rv-1'), findsNothing);

      // It lands, the read the decision asked for still out.
      final reconcile = repo.readGate = Completer<void>();
      stale.complete();
      await _frames(tester);
      expect(_row('rv-1'), findsNothing);
      expect(_row('rv-2'), findsOneWidget);

      reconcile.complete();
      await tester.pumpAndSettle();
      expect(_row('rv-1'), findsNothing);
      expect(_row('rv-2'), findsOneWidget);
    });

    testWidgets("for a decision in the entry's own view, from a queue that "
        'is there, and builds none that is not', (tester) async {
      for (final queued in [false, true]) {
        final repo = reviewRepoWith(reviewDetail(origin: 'scan'));
        repo.reviewEntries = [
          ...repo.reviewEntries,
          testReviewEntry('rv-2', title: 'Second Album'),
        ];
        final container = appContainer(repo: repo);
        if (queued) {
          // Read once and left, as a list a page was opened from is.
          final sub = container.listen(reviewQueueProvider, (_, _) {});
          await container.read(reviewQueueProvider.future);
          sub.close();
          repo.reviewQueueGate = Completer<void>();
        }
        tester.view
          ..physicalSize = const Size(700, 1600)
          ..devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        await pumpApp(
          tester,
          const Scaffold(body: ReviewEntryView(entryId: 'rv-1')),
          container: container,
          routed: false,
        );

        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        );
        await tester.pumpAndSettle();
        expect(repo.decideReviewCalls.single.entryId, 'rv-1');

        expect(container.exists(reviewQueueProvider), queued);
        if (queued) {
          expect(
            container.read(reviewQueueProvider).value?.entries.map((e) => e.id),
            ['rv-2'],
            reason: 'dropped with the read still held',
          );
          repo.reviewQueueGate!.complete();
          await tester.pumpAndSettle();
        }
      }
    });

    // A phone: the entry page in place of the list, which nobody watches
    // then, and which the user stream may have marked to read again.
    testWidgets('for a decision on the entry page without a read of a queue '
        'nobody watches, marked to read again or not', (tester) async {
      for (final marked in [false, true]) {
        final repo = _CountingReads()
          ..reviewEntries = [
            testReviewEntry('rv-1'),
            testReviewEntry('rv-2', title: 'Second Album'),
          ];
        final container = appContainer(repo: repo);
        // Read once and left, as a list a page was opened from is.
        final sub = container.listen(reviewQueueProvider, (_, _) {});
        await container.read(reviewQueueProvider.future);
        sub.close();
        await tester.pump();
        if (marked) {
          // What the user stream's fan-out does for a review marker.
          container
              .read(owedDepthsProvider)
              .owe(reviewQueueProvider, CatalogRefresh.loaded);
          container.invalidate(reviewQueueProvider);
          await tester.pump();
        }
        final before = repo.reads;
        final entry = container.listen(reviewEntryProvider('rv-1'), (_, _) {});
        await container.read(reviewEntryProvider('rv-1').future);
        await container
            .read(reviewEntryProvider('rv-1').notifier)
            .decide('skip');
        for (var i = 0; i < 5; i++) {
          await tester.pump();
        }
        entry.close();
        expect(repo.reads - before, 0, reason: 'marked: $marked');

        // The list comes back without it, ahead of the one read it owes.
        repo.reviewQueueGate = Completer<void>();
        final back = container.listen(reviewQueueProvider, (_, _) {});
        expect(
          container.read(reviewQueueProvider).value?.entries.map((e) => e.id),
          ['rv-2'],
          reason: 'marked: $marked',
        );
        repo.reviewQueueGate!.complete();
        await tester.pump();
        expect(repo.reads - before, 1, reason: 'marked: $marked');
        back.close();
      }
    });

    testWidgets('and the cursor goes to the row that took its place', (
      tester,
    ) async {
      final repo = FakeRepository();
      _seedThree(repo);
      await _pump(tester, appContainer(repo: repo));
      await tester.pumpAndSettle();

      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.entryId, 'rv-2');

      final colors = WaxColors.of(tester.element(_row('rv-3')));
      expect(_surfaceOf(tester, 'rv-3'), colors.accentContainer);
      expect(_surfaceOf(tester, 'rv-1'), colors.canvas);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.last.entryId, 'rv-3');
    });
  });

  testWidgets('the cursor stays on its entry, and its row in place, while '
      'rows arrive and leave above it', (tester) async {
    final repo = FakeRepository()
      ..reviewEntries = [
        for (var i = 0; i < 30; i++)
          testReviewEntry('rv-$i', title: 'Album $i'),
      ];
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();
    for (var i = 0; i < 6; i++) {
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
    }
    await tester.pumpAndSettle();
    final at = tester.getTopLeft(_row('rv-5'));

    // Two new entries at the head, as an import adds them.
    repo.reviewEntries = [
      testReviewEntry('rv-a', title: 'Just Arrived'),
      testReviewEntry('rv-b', title: 'Also Arrived'),
      ...repo.reviewEntries,
    ];
    container.invalidate(reviewQueueProvider);
    await tester.pumpAndSettle();
    expect(tester.getTopLeft(_row('rv-5')), at);

    // Then one above it decided elsewhere.
    repo.reviewEntries = [
      for (final e in repo.reviewEntries)
        if (e.id != 'rv-1') e,
    ];
    container.invalidate(reviewQueueProvider);
    await tester.pumpAndSettle();
    expect(tester.getTopLeft(_row('rv-5')), at);

    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls.single.entryId, 'rv-5');
  });

  testWidgets('the cursor row stays in place when rows arrive above it '
      "during a key's scroll", (tester) async {
    final repo = FakeRepository()
      ..reviewEntries = [
        for (var i = 0; i < 60; i++)
          testReviewEntry('rv-$i', title: 'Album $i'),
      ];
    final container = appContainer(repo: repo);
    tester.view
      ..physicalSize = const Size(700, 1000)
      ..devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await mountApp(
      tester,
      const ReviewScreen(),
      container: container,
      routed: false,
    );
    await tester.pumpAndSettle();
    // Down to the list's foot, where each j scrolls.
    for (var i = 0; i < 20; i++) {
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pumpAndSettle();
    }
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 30));
    final list = tester.getRect(find.byType(ListView));
    final at = tester.getTopLeft(_row('rv-20'));

    // Three new entries at the head, as an import adds them, landing
    // while that scroll would still run.
    repo.reviewEntries = [
      testReviewEntry('rv-a', title: 'New A'),
      testReviewEntry('rv-b', title: 'New B'),
      testReviewEntry('rv-c', title: 'New C'),
      ...repo.reviewEntries,
    ];
    container
        .read(owedDepthsProvider)
        .owe(reviewQueueProvider, CatalogRefresh.loaded);
    container.invalidate(reviewQueueProvider);
    // Frame by frame, as a refresh lands within the scroll's span.
    for (var i = 0; i < 12; i++) {
      await tester.pump(const Duration(milliseconds: 8));
    }
    await tester.pumpAndSettle();

    expect(_row('rv-20'), findsOneWidget);
    final rect = tester.getRect(_row('rv-20'));
    expect(rect.bottom, lessThanOrEqualTo(list.bottom + 0.5));
    expect(rect.top, greaterThanOrEqualTo(list.top - 0.5));
    expect(rect.topLeft, at);
  });

  group('x and select all', () {
    Future<FakeRepository> queue(WidgetTester tester) async {
      final repo = FakeRepository();
      _seedThree(repo);
      await _pump(tester, appContainer(repo: repo));
      await tester.pumpAndSettle();
      return repo;
    }

    Future<void> chord(WidgetTester tester, LogicalKeyboardKey modifier) async {
      await tester.sendKeyDownEvent(modifier);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.sendKeyUpEvent(modifier);
      await tester.pumpAndSettle();
    }

    Finder bulkBar() => find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip);

    testWidgets('x checks the cursor row, selecting from it, and again '
        'unchecks it', (tester) async {
      await queue(tester);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();

      await tester.sendKeyEvent(LogicalKeyboardKey.keyX);
      await tester.pumpAndSettle();
      expect(bulkBar(), findsOneWidget);
      expect(find.text('1 selected'), findsOneWidget);

      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyX);
      await tester.pumpAndSettle();
      expect(find.text('2 selected'), findsOneWidget);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyX);
      await tester.pumpAndSettle();
      expect(find.text('1 selected'), findsOneWidget);
    });

    testWidgets('a ticked row says so and an unticked one not, each still a '
        'button and neither current', (tester) async {
      await queue(tester);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyX);
      await tester.pumpAndSettle();
      expect(find.text('1 selected'), findsOneWidget);

      SemanticsData data(String id) =>
          tester.getSemantics(_row(id)).getSemanticsData();
      expect(data('rv-1').value, 'Selected');
      expect(data('rv-2').value, 'Not selected');
      for (final id in ['rv-1', 'rv-2']) {
        final flags = data(id).flagsCollection;
        // A button, as outside select mode: the web builds a new element
        // for a new role and drops the identifier on it.
        expect(flags.isButton, isTrue);
        expect(flags.isChecked, CheckedState.none);
        expect(flags.isSelected, Tristate.none);
        expect(data(id).identifier, SemanticsIds.reviewRow(id));
      }

      await chord(tester, LogicalKeyboardKey.controlLeft);
      expect(find.text('3 selected'), findsOneWidget);
      expect(data('rv-2').value, 'Selected');
      expect(data('rv-3').value, 'Selected');
    });

    for (final (name, modifier) in [
      ('Ctrl', LogicalKeyboardKey.controlLeft),
      ('Cmd', LogicalKeyboardKey.metaLeft),
    ]) {
      testWidgets('$name+A checks every row loaded while selecting, and '
          'nothing otherwise', (tester) async {
        final repo = await queue(tester);
        await chord(tester, modifier);
        expect(bulkBar(), findsNothing);
        expect(repo.decideReviewCalls, isEmpty);

        await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
        await tester.pump();
        await tester.sendKeyEvent(LogicalKeyboardKey.keyX);
        await tester.pumpAndSettle();
        await chord(tester, modifier);
        expect(find.text('3 selected'), findsOneWidget);
        expect(repo.decideReviewCalls, isEmpty);

        await tester.tap(bulkBar());
        await tester.pumpAndSettle();
        expect(repo.decideBulkCalls.single.entryIds, ['rv-1', 'rv-2', 'rv-3']);
      });
    }
  });

  testWidgets('the medium chosen in the pane reaches the keys', (tester) async {
    final repo = FakeRepository()
      ..reviewEntries = [testReviewEntry('rv-1', origin: 'upload')];
    final container = appContainer(repo: repo);
    tester.view.physicalSize = const Size(1400, 1000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await _pumpOpenEntry(tester, container);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewMediumOption('audiobook')),
    );
    await tester.pumpAndSettle();

    // The pane has the audiobook's one answer picked, which `a` takes.
    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls.single.action, 'as-is');
    expect(repo.decideReviewCalls.single.mediaType, 'audiobook');
  });

  group('the keys and the answer the pane picked', () {
    const suggestion = ReviewOverride(artist: 'Mono Tides', title: 'Long Dive');

    /// An acquisition offering the suggested name and no candidate, open
    /// in the pane, with [pick] picked there.
    Future<FakeRepository> open(
      WidgetTester tester, {
      ReviewAnswer? pick,
    }) async {
      final repo = FakeRepository()
        ..reviewEntries = [testReviewEntry('rv-1', origin: 'acquisition')]
        ..reviewEntryDetails['rv-1'] = ReviewEntryDetail(
          id: 'rv-1',
          kind: 'match',
          status: 'pending',
          mediaType: MediaType.music,
          origin: 'acquisition',
          trackCount: 1,
          suggested: suggestion,
          suggestedName: const ReviewName(
            artist: 'Mono Tides',
            title: 'Long Dive',
          ),
          createdAt: DateTime.utc(2026, 7, 1),
        );
      tester.view.physicalSize = const Size(1400, 1000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await _pumpOpenEntry(tester, appContainer(repo: repo));
      if (pick != null) await pickReviewAnswer(tester, pick);
      return repo;
    }

    for (final (pick, action, flag) in const [
      (ReviewSuggestedAnswer(), 'as-is', true),
      (ReviewDeliveredAnswer(), 'as-is', null),
    ]) {
      testWidgets('a on the open entry sends $pick', (tester) async {
        final repo = await open(tester, pick: pick);
        await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
        await tester.pumpAndSettle();
        expect(repo.decideReviewCalls.single.action, action);
        expect(repo.decideReviewCalls.single.useSuggested, flag);
        expect(repo.decideReviewCalls.single.candidateMbid, isNull);
      });
    }

    for (final (pick, flag) in const [
      (ReviewSuggestedAnswer(), true),
      (ReviewDeliveredAnswer(), false),
    ]) {
      testWidgets('a with the switch on, and u with it off, mark $pick', (
        tester,
      ) async {
        for (final key in [LogicalKeyboardKey.keyA, LogicalKeyboardKey.keyU]) {
          final repo = await open(tester, pick: pick);
          if (key == LogicalKeyboardKey.keyA) await tapUnofficial(tester);
          await tester.sendKeyEvent(key);
          await tester.pumpAndSettle();
          expect(repo.decideReviewCalls.single.action, 'unofficial');
          expect(repo.decideReviewCalls.single.useSuggested, flag);
          expect(repo.decideReviewCalls.single.candidateMbid, isNull);
        }
      });
    }

    testWidgets('a sends nothing while the pane approves nothing', (
      tester,
    ) async {
      final repo = await open(tester);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls, isEmpty);
    });

    testWidgets('a sends nothing once the pane reads the entry decided', (
      tester,
    ) async {
      final repo = await open(tester, pick: const ReviewDeliveredAnswer());
      // Decided elsewhere: the pane reads it again before the queue does,
      // so its row still says pending.
      repo.reviewEntryDetails['rv-1'] = ReviewEntryDetail(
        id: 'rv-1',
        kind: 'match',
        status: 'unofficial',
        mediaType: MediaType.music,
        origin: 'acquisition',
        trackCount: 1,
        createdAt: DateTime.utc(2026, 7, 1),
      );
      ProviderScope.containerOf(tester.element(find.byType(ReviewEntryView)))
          .invalidate(reviewEntryProvider('rv-1'));
      await tester.pumpAndSettle();
      expect(repo.reviewEntries.single.status, 'pending');

      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls, isEmpty);
    });

    testWidgets('u with nothing picked leaves the name to the server', (
      tester,
    ) async {
      final repo = await open(tester);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyU);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.action, 'unofficial');
      expect(repo.decideReviewCalls.single.useSuggested, isNull);
    });

    testWidgets('u for an audiobook marks it with its own medium', (
      tester,
    ) async {
      final repo = await open(tester, pick: const ReviewSuggestedAnswer());
      await tester.tap(
        find.bySemanticsIdentifier(
          SemanticsIds.reviewMediumOption('audiobook'),
        ),
      );
      await tester.pumpAndSettle();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyU);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.action, 'unofficial');
      expect(repo.decideReviewCalls.single.mediaType, 'audiobook');
      expect(repo.decideReviewCalls.single.useSuggested, isFalse);
    });

    testWidgets('u with the pane closed sends no flag', (tester) async {
      final repo = await open(tester, pick: const ReviewSuggestedAnswer());
      await tester.sendKeyEvent(LogicalKeyboardKey.escape);
      await tester.pumpAndSettle();
      expect(find.byType(ReviewEntryView), findsNothing);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyU);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.action, 'unofficial');
      expect(repo.decideReviewCalls.single.useSuggested, isNull);
    });

    testWidgets('reopening the entry finds nothing picked', (tester) async {
      await open(tester, pick: const ReviewSuggestedAnswer());
      await tapUnofficial(tester);
      await tester.sendKeyEvent(LogicalKeyboardKey.escape);
      await tester.pumpAndSettle();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyE);
      await tester.pumpAndSettle();
      expect(reviewUnofficialOn(tester), isFalse);
      expect(
        tester
            .widget<WaxButton>(
              waxControl<WaxButton>(SemanticsIds.reviewApprove),
            )
            .onPressed,
        isNull,
      );
    });

    testWidgets('s never sends the suggested name', (tester) async {
      final repo = await open(tester, pick: const ReviewSuggestedAnswer());
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.action, 'skip');
      expect(repo.decideReviewCalls.single.useSuggested, isNull);
    });
  });

  testWidgets('a medium picked before a track landed is not sent by a key', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..reviewEntries = [testReviewEntry('rv-1', origin: 'upload')];
    final container = appContainer(repo: repo);
    tester.view.physicalSize = const Size(1400, 1000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await _pumpOpenEntry(tester, container);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewMediumOption('audiobook')),
    );
    await tester.pumpAndSettle();

    repo.reviewEntryDetails['rv-1'] = ReviewEntryDetail(
      id: 'rv-1',
      kind: 'match',
      status: 'pending',
      mediaType: MediaType.music,
      origin: 'upload',
      mediumFixed: true,
      title: 'Neon Meridian',
      trackCount: 1,
      createdAt: DateTime.utc(2026, 7, 1),
      tracks: const [
        ReviewTrack(pid: 'tr-1', path: 'a.flac', title: 'a', durationMs: 1000),
      ],
    );
    container.invalidate(reviewEntryProvider('rv-1'));
    await tester.pumpAndSettle();

    await tester.sendKeyEvent(LogicalKeyboardKey.keyU);
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls.single.action, 'unofficial');
    expect(repo.decideReviewCalls.single.mediaType, 'music');
  });

  ReviewEntryDetail stagedDetail({String? libraryPid}) => ReviewEntryDetail(
    id: 'rv-1',
    kind: 'match',
    status: 'pending',
    mediaType: MediaType.music,
    origin: 'upload',
    libraryPid: libraryPid,
    title: 'Neon Meridian',
    trackCount: 1,
    createdAt: DateTime.utc(2026, 7, 1),
    tracks: const [ReviewTrack(path: 'a.flac', title: 'a', durationMs: 1000)],
  );

  testWidgets('a medium picked on a row whose pane is not open is not sent by '
      'a key', (tester) async {
    final repo = FakeRepository()
      ..reviewEntries = [testReviewEntry('rv-1', origin: 'upload')];
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();
    container
        .read(selectedMediumProvider('rv-1').notifier)
        .select(MediaType.audiobook);

    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyU);
    await tester.pumpAndSettle();

    expect(repo.decideReviewCalls.single.mediaType, 'music');
  });

  testWidgets('a medium the entry\'s library no longer takes is not sent', (
    tester,
  ) async {
    const mixed = UploadTarget(
      pid: 'lb-1',
      name: 'Library',
      mediaTypes: [MediaType.music, MediaType.audiobook],
      managed: true,
    );
    final repo = FakeRepository()
      ..reviewEntries = [testReviewEntry('rv-1', origin: 'upload')]
      ..reviewEntryDetails['rv-1'] = stagedDetail(libraryPid: 'lb-1')
      ..uploadTargets.add(mixed);
    final container = appContainer(repo: repo);
    tester.view.physicalSize = const Size(1400, 1000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await _pumpOpenEntry(tester, container);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewMediumOption('audiobook')),
    );
    await tester.pumpAndSettle();

    repo.uploadTargets
      ..clear()
      ..add(
        const UploadTarget(
          pid: 'lb-1',
          name: 'Library',
          mediaTypes: [MediaType.music],
          managed: true,
        ),
      );
    container.invalidate(uploadTargetsProvider);
    await tester.pumpAndSettle();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyU);
    await tester.pumpAndSettle();

    expect(repo.decideReviewCalls.single.mediaType, 'music');
  });

  testWidgets('deciding the last row keeps the keys working', (tester) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry('rv-1'),
      testReviewEntry('rv-2', title: 'Second Album'),
    ];
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    // Down to the last row and decide it: the queue shortens under the
    // cursor, which used to leave every decision key guarding itself
    // out until j or k pulled the index back into range.
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls.single.entryId, 'rv-2');

    // The next key decides the row the cursor landed on, with no j or k
    // in between.
    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls, hasLength(2));
    expect(repo.decideReviewCalls.last.entryId, 'rv-1');
  });

  testWidgets('the selected row is highlighted', (tester) async {
    final repo = FakeRepository();
    repo.reviewEntries = [testReviewEntry('rv-1')];
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    await tester.sendKeyEvent(LogicalKeyboardKey.arrowDown);
    await tester.pump();

    final material = tester.widget<Material>(
      find.descendant(of: _row('rv-1'), matching: find.byType(Material)).first,
    );
    final context = tester.element(_row('rv-1'));
    expect(material.color, WaxColors.of(context).accentContainer);
  });

  testWidgets('typing in a text field does not trigger shortcuts', (
    tester,
  ) async {
    // Exercises the AppShortcuts guard the review screen's bindings sit
    // behind: a binding fires while the shortcut scope holds focus, and
    // stays silent once an EditableText takes primary focus.
    var fired = 0;
    await tester.pumpWidget(
      localizedHost(
        Scaffold(
          body: AppShortcuts(
            bindings: {
              const SingleActivator(LogicalKeyboardKey.keyA): () => fired++,
            },
            child: const TextField(key: Key('guard-field')),
          ),
        ),
      ),
    );
    await tester.pump();

    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    expect(fired, 1);

    await tester.tap(find.byKey(const Key('guard-field')));
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    expect(fired, 1);
  });

  testWidgets('bulk select decides every checked entry', (tester) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry('rv-1'),
      testReviewEntry('rv-2', title: 'Second Album'),
    ];
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();

    await tester.longPress(_row('rv-1'));
    await tester.pumpAndSettle();
    await tester.tap(_row('rv-2'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
    await tester.pumpAndSettle();

    expect(
      repo.reviewEntries.where((e) => e.status == 'skipped'),
      hasLength(2),
    );
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Decided 2 entries',
    );
  });

  group('a bulk decision that takes every row loaded, with pages left', () {
    /// A queue of a page and one more row, every loaded row checked.
    Future<_Keyset> allChecked(WidgetTester tester) async {
      const page = ReviewQueueController.pageSize;
      final repo = _Keyset()
        ..reviewEntries = [
          for (var i = 0; i <= page; i++) testReviewEntry('rv-$i'),
        ];
      await _pump(tester, appContainer(repo: repo));
      await tester.pumpAndSettle();
      await tester.longPress(_row('rv-0'));
      await tester.pumpAndSettle();
      await tester.sendKeyDownEvent(LogicalKeyboardKey.controlLeft);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.sendKeyUpEvent(LogicalKeyboardKey.controlLeft);
      await tester.pumpAndSettle();
      expect(find.text('$page selected'), findsOneWidget);
      return repo;
    }

    Finder emptyQueue() => find.text('Nothing waiting for review');

    testWidgets('draws the loading row, then the next page', (tester) async {
      final repo = await allChecked(tester);
      final gate = repo.gate = Completer<void>();

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
      await _frames(tester);
      expect(repo.decideBulkCalls.single.entryIds, hasLength(50));
      expect(_row('rv-0'), findsNothing);
      expect(emptyQueue(), findsNothing);
      expect(find.byType(SkeletonShapes), findsOneWidget);

      repo.gate = null;
      gate.complete();
      await tester.pumpAndSettle();
      expect(emptyQueue(), findsNothing);
      expect(_row('rv-50'), findsOneWidget);
    });

    testWidgets('reads the next page when the read that reconciles it fails', (
      tester,
    ) async {
      final repo = await allChecked(tester);
      repo.headsFail = true;

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
      for (var i = 0; i < 10; i++) {
        await tester.pump(const Duration(milliseconds: 100));
        expect(emptyQueue(), findsNothing, reason: 'frame $i');
      }
      expect(_row('rv-50'), findsOneWidget);
      // The reconciling read's retries end with the scope.
      await tester.pumpWidget(const SizedBox());
    });

    testWidgets('says the queue is empty once it is', (tester) async {
      final repo = await allChecked(tester);
      repo.reviewEntries = [
        for (final entry in repo.reviewEntries)
          if (entry.id == 'rv-50')
            testReviewEntry('rv-50', status: 'skipped')
          else
            entry,
      ];

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
      await tester.pumpAndSettle();
      expect(emptyQueue(), findsOneWidget);
    });
  });

  testWidgets('a key pressed again while its decision runs sends nothing', (
    tester,
  ) async {
    final repo = _HeldDecisions();
    repo.reviewEntries = [
      testReviewEntry('rv-1'),
      testReviewEntry('rv-2', title: 'Second Album'),
    ];
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pump();
    expect(repo.decideReviewCalls, hasLength(1));

    repo.release.complete();
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls.single.action, 'skip');
  });

  testWidgets('a key for another entry goes while one decision runs', (
    tester,
  ) async {
    final repo = _HeldDecisions();
    repo.reviewEntries = [
      testReviewEntry('rv-1'),
      testReviewEntry('rv-2', title: 'Second Album'),
    ];
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pump();
    expect(repo.decideReviewCalls.map((c) => c.entryId), ['rv-1', 'rv-2']);

    repo.release.complete();
    await tester.pumpAndSettle();
  });

  testWidgets('a bulk decision in flight draws busy and takes no second '
      'press', (tester) async {
    final repo = _HeldDecisions();
    repo.reviewEntries = [
      testReviewEntry('rv-1'),
      testReviewEntry('rv-2', title: 'Second Album'),
    ];
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();

    await tester.longPress(_row('rv-1'));
    await tester.pumpAndSettle();
    await tester.tap(_row('rv-2'));
    await tester.pumpAndSettle();
    WaxButton button(String id) =>
        tester.widget<WaxButton>(waxControl<WaxButton>(id));
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
    await tester.pump();
    expect(button(SemanticsIds.reviewBulkSkip).busy, isTrue);
    expect(button(SemanticsIds.reviewBulkApprove).onPressed, isNull);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip),
      warnIfMissed: false,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewBulkApprove),
      warnIfMissed: false,
    );
    await tester.pump();
    expect(repo.decideBulkCalls, hasLength(1));

    repo.release.complete();
    await tester.pumpAndSettle();
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Decided 2 entries',
    );
  });

  testWidgets('a busy library offers the same decision again', (tester) async {
    final repo = FakeRepository();
    repo.reviewEntries = [testReviewEntry('rv-1', best: _best)];
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();

    repo.reviewError = const WaxDeckApiException(
      code: 'catalog-busy',
      message: 'a conflicting catalog job is already running',
      statusCode: 409,
    );
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    await tester.pumpAndSettle();
    final message = container.read(shellMessagesProvider)!;
    expect(
      shellMessageText(message),
      "Neon Meridian: Another job is holding the library's files. Try again "
      'shortly.',
    );
    expect(message.actionLabel, 'Retry');

    repo.reviewError = null;
    message.onAction!();
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls, hasLength(2));
    expect(repo.decideReviewCalls.last.entryId, 'rv-1');
    expect(repo.reviewEntries.single.status, isNot('pending'));
  });

  testWidgets('a bulk decision says what the server warned of and sends the '
      'busy entries again', (tester) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry('rv-1'),
      testReviewEntry('rv-2', title: 'Second Album'),
    ];
    repo.bulkOutcomes.addAll({
      'rv-1': const ReviewBulkOutcome(
        entryId: 'rv-1',
        ok: true,
        warnings: ['one.flac: already in the library; nothing was added'],
      ),
      'rv-2': const ReviewBulkOutcome(
        entryId: 'rv-2',
        ok: false,
        code: 'catalog-busy',
        error: 'a conflicting catalog job is already running',
      ),
    });
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();

    await tester.longPress(_row('rv-1'));
    await tester.pumpAndSettle();
    await tester.tap(_row('rv-2'));
    await tester.pumpAndSettle();
    final raised = <ShellMessage>[];
    container.listen(shellMessagesProvider, (_, next) => raised.add(next!));
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
    await tester.pumpAndSettle();

    final [_, message, warned] = raised;
    expect(
      shellMessageText(message),
      '1 entry could not be decided\n'
      "Another job is holding the library's files. Try again shortly.",
    );
    expect(
      shellMessageText(warned),
      'Neon Meridian: one.flac: already in the library; nothing was added',
    );
    expect(message.actionLabel, 'Retry');
    message.onAction!();
    await tester.pumpAndSettle();
    expect(repo.decideBulkCalls.last.entryIds, ['rv-2']);
    expect(repo.decideBulkCalls.last.action, 'skip');
  });

  testWidgets('a decision refused for a reason keeps the server\'s words', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.reviewEntries = [testReviewEntry('rv-1', origin: 'upload')];
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();

    repo.reviewError = const WaxDeckApiException(
      code: 'conflict',
      message: 'a.flac: destination already exists in the library',
      statusCode: 409,
    );
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pumpAndSettle();

    // Which file and why: the table's "something changed first" would
    // send the person to try the same thing again.
    final message = container.read(shellMessagesProvider)!;
    expect(
      shellMessageText(message),
      'Neon Meridian: a.flac: destination already exists in the library',
    );
    expect(message.actionLabel, isNull, reason: 'trying again changes nothing');
  });

  testWidgets('in Spanish, an entry someone already decided reads in Spanish '
      "and a refusal naming a file keeps the server's words", (tester) async {
    final repo = FakeRepository();
    repo.reviewEntries = [testReviewEntry('rv-1', origin: 'upload')];
    final container = appContainer(repo: repo);
    await _pump(tester, container, locale: const Locale('es'));
    await tester.pumpAndSettle();

    repo.reviewError = const WaxDeckApiException(
      code: 'conflict',
      message: 'the entry is already decided',
      statusCode: 409,
      params: {'reason': 'decided'},
    );
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pumpAndSettle();
    expect(
      shellMessageText(container.read(shellMessagesProvider)!),
      'Neon Meridian: Esta entrada ya estaba decidida.',
    );

    repo.reviewError = const WaxDeckApiException(
      code: 'conflict',
      message: 'a.flac: destination already exists in the library',
      statusCode: 409,
    );
    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pumpAndSettle();
    expect(
      shellMessageText(container.read(shellMessagesProvider)!),
      'Neon Meridian: a.flac: destination already exists in the library',
    );
  });

  testWidgets('in Spanish, a bulk decision meeting an entry someone already '
      'decided says so in Spanish', (tester) async {
    final repo = FakeRepository();
    repo.reviewEntries = [testReviewEntry('rv-1')];
    repo.bulkOutcomes['rv-1'] = const ReviewBulkOutcome(
      entryId: 'rv-1',
      ok: false,
      code: 'conflict',
      error: 'the entry is already decided',
      params: {'reason': 'decided'},
    );
    final container = appContainer(repo: repo);
    await _pump(tester, container, locale: const Locale('es'));
    await tester.pumpAndSettle();

    await tester.longPress(_row('rv-1'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
    await tester.pumpAndSettle();

    expect(
      shellMessageText(container.read(shellMessagesProvider)!),
      'No se ha podido decidir 1 entrada\nEsta entrada ya estaba decidida.',
    );
  });

  testWidgets('in Spanish, an entry another decision still holds reads in '
      'Spanish, by its key and in a bulk decision', (tester) async {
    final repo = FakeRepository();
    repo.reviewEntries = [testReviewEntry('rv-1', origin: 'upload')];
    repo.bulkOutcomes['rv-1'] = const ReviewBulkOutcome(
      entryId: 'rv-1',
      ok: false,
      code: 'conflict',
      error: 'the entry is being decided; ask again shortly',
      params: {'reason': 'busy'},
    );
    final container = appContainer(repo: repo);
    await _pump(tester, container, locale: const Locale('es'));
    await tester.pumpAndSettle();

    repo.reviewError = const WaxDeckApiException(
      code: 'conflict',
      message: 'the entry is being decided; ask again shortly',
      statusCode: 409,
      params: {'reason': 'busy'},
    );
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pumpAndSettle();
    expect(
      shellMessageText(container.read(shellMessagesProvider)!),
      'Neon Meridian: Esta entrada se está decidiendo. Inténtalo de nuevo en '
      'un momento.',
    );

    repo.reviewError = null;
    await tester.longPress(_row('rv-1'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
    await tester.pumpAndSettle();
    expect(
      shellMessageText(container.read(shellMessagesProvider)!),
      'No se ha podido decidir 1 entrada\n'
      'Esta entrada se está decidiendo. Inténtalo de nuevo en un momento.',
    );
  });

  testWidgets('a bulk decision names the one refusal it met', (tester) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry('rv-1'),
      testReviewEntry('rv-2', title: 'Second Album'),
    ];
    repo.bulkOutcomes['rv-2'] = const ReviewBulkOutcome(
      entryId: 'rv-2',
      ok: false,
      code: 'conflict',
      error: 'b.flac: destination already exists in the library',
    );
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();

    await tester.longPress(_row('rv-1'));
    await tester.pumpAndSettle();
    await tester.tap(_row('rv-2'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
    await tester.pumpAndSettle();

    final message = container.read(shellMessagesProvider)!;
    expect(
      shellMessageText(message),
      '1 entry could not be decided\n'
      'b.flac: destination already exists in the library',
    );
    expect(message.actionLabel, isNull);
  });

  testWidgets('a bulk approve passes over entries holding duplicates', (
    tester,
  ) async {
    // What the a and u keys do, for the same reason: the pane holds
    // those two back from a unit the library already has, and the row
    // only knows that something matched.
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry('rv-1', best: _best),
      testReviewEntry('rv-2', origin: 'upload', duplicateCount: 2),
      testReviewEntry('rv-3', origin: 'upload', duplicateCount: 1),
    ];
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();

    await tester.longPress(_row('rv-1'));
    await tester.pumpAndSettle();
    await tester.tap(_row('rv-2'));
    await tester.pumpAndSettle();
    await tester.tap(_row('rv-3'));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewBulkApprove),
    );
    await tester.pumpAndSettle();

    expect(repo.decideBulkCalls.single.entryIds, ['rv-1']);
    expect(
      {for (final e in repo.reviewEntries) e.id: e.status},
      {'rv-1': 'applied', 'rv-2': 'pending', 'rv-3': 'pending'},
    );
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      '2 entries hold duplicates, so open each to decide',
    );
  });

  testWidgets('a bulk approve of entries that all hold duplicates sends '
      'nothing, and a tap then opens one', (tester) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry('rv-1', origin: 'upload', duplicateCount: 2),
      testReviewEntry('rv-2'),
    ];
    final container = appContainer(repo: repo);
    await _pump(tester, container, routed: true);
    await tester.pumpAndSettle();

    await tester.longPress(_row('rv-1'));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewBulkApprove),
    );
    await tester.pumpAndSettle();

    expect(repo.decideBulkCalls, isEmpty);
    expect(repo.reviewEntries.first.status, 'pending');
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      '1 entry holds duplicates, so open it to decide',
    );
    // Left for its pane, as the line says: out of the selection, which
    // that empties, so a tap opens it.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewBulkApprove),
      findsNothing,
    );
    expect(_ticked('rv-1'), findsNothing);
    await tester.tap(_row('rv-1'));
    await tester.pumpAndSettle();
    expect(find.byType(ReviewEntryScreen), findsOneWidget);
  });

  group('a bulk decision and the medium chosen in a pane', () {
    /// rv-1 open beside the queue and switched to Audiobook, rv-3 an
    /// audiobook of its own; all three selected.
    Future<ProviderContainer> pumpSwitched(
      WidgetTester tester,
      FakeRepository repo, {
      List<ReviewEntry> more = const [],
    }) async {
      repo.reviewEntries = [
        testReviewEntry('rv-1', origin: 'upload'),
        testReviewEntry(
          'rv-2',
          origin: 'upload',
          title: 'Second Album',
          best: _best,
        ),
        testReviewEntry(
          'rv-3',
          origin: 'upload',
          title: 'Third Album',
          mediaType: MediaType.audiobook,
        ),
        ...more,
      ];
      final container = appContainer(repo: repo);
      tester.view.physicalSize = const Size(1400, 1200);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await _pumpOpenEntry(tester, container);
      await tester.tap(
        find.bySemanticsIdentifier(
          SemanticsIds.reviewMediumOption('audiobook'),
        ),
      );
      await tester.pumpAndSettle();
      await tester.longPress(_row('rv-1'));
      await tester.pumpAndSettle();
      await tester.tap(_row('rv-2'));
      await tester.pumpAndSettle();
      await tester.tap(_row('rv-3'));
      await tester.pumpAndSettle();
      for (final entry in more) {
        await tester.tap(_row(entry.id));
        await tester.pumpAndSettle();
      }
      return container;
    }

    testWidgets('keep as delivered holds back an entry switched to audiobook', (
      tester,
    ) async {
      final repo = FakeRepository();
      final container = await pumpSwitched(tester, repo);
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkAsIs));
      await tester.pumpAndSettle();

      expect(repo.decideBulkCalls.single.entryIds, ['rv-2', 'rv-3']);
      expect(
        shellMessageText(container.read(shellMessagesProvider)),
        '1 entry is set to a medium a bulk decision does not cover, so '
        'open it to decide',
      );
    });

    testWidgets('approve never sends an audiobook', (tester) async {
      final repo = FakeRepository();
      final container = await pumpSwitched(tester, repo);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewBulkApprove),
      );
      await tester.pumpAndSettle();

      expect(repo.decideBulkCalls.single.entryIds, ['rv-2']);
      expect(
        shellMessageText(container.read(shellMessagesProvider)),
        '2 entries are set to a medium a bulk decision does not cover, so '
        'open each to decide',
      );
    });

    testWidgets('approve says the duplicates and the medium apart', (
      tester,
    ) async {
      final repo = FakeRepository();
      final container = await pumpSwitched(
        tester,
        repo,
        more: [
          testReviewEntry(
            'rv-4',
            origin: 'upload',
            title: 'Fourth Album',
            duplicateCount: 1,
          ),
        ],
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewBulkApprove),
      );
      await tester.pumpAndSettle();

      expect(repo.decideBulkCalls.single.entryIds, ['rv-2']);
      expect(
        shellMessageText(container.read(shellMessagesProvider)),
        '1 entry holds duplicates, so open it to decide\n'
        '2 entries are set to a medium a bulk decision does not cover, so '
        'open each to decide',
      );
    });

    testWidgets('skip still decides every entry', (tester) async {
      final repo = FakeRepository();
      await pumpSwitched(tester, repo);
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
      await tester.pumpAndSettle();

      expect(repo.decideBulkCalls.single.entryIds, ['rv-1', 'rv-2', 'rv-3']);
    });
  });

  testWidgets('a bulk skip still decides entries holding duplicates', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      testReviewEntry('rv-1', origin: 'upload', duplicateCount: 2),
    ];
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();

    await tester.longPress(_row('rv-1'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
    await tester.pumpAndSettle();

    expect(repo.decideBulkCalls.single.entryIds, ['rv-1']);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Decided 1 entry',
    );
  });

  testWidgets('a bulk Retry leaves a selection made since alone', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.reviewEntries = [
      for (final id in ['rv-1', 'rv-2', 'rv-5', 'rv-6']) testReviewEntry(id),
    ];
    repo.bulkOutcomes['rv-2'] = const ReviewBulkOutcome(
      entryId: 'rv-2',
      ok: false,
      code: 'catalog-busy',
      error: 'a conflicting catalog job is already running',
    );
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();

    await tester.longPress(_row('rv-1'));
    await tester.pumpAndSettle();
    await tester.tap(_row('rv-2'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
    await tester.pumpAndSettle();
    final retry = container.read(shellMessagesProvider)!;
    expect(retry.actionLabel, 'Retry');

    // A new selection, then the old offer taken up.
    await tester.longPress(_row('rv-5'));
    await tester.pumpAndSettle();
    await tester.tap(_row('rv-6'));
    await tester.pumpAndSettle();
    retry.onAction!();
    await tester.pumpAndSettle();
    expect(repo.decideBulkCalls.last.entryIds, ['rv-2']);

    expect(find.text('2 selected'), findsOneWidget);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
    await tester.pumpAndSettle();
    expect(repo.decideBulkCalls.last.entryIds, ['rv-5', 'rv-6']);
  });

  group('a bulk approve and what it cannot take', () {
    /// rv-1 approvable, rv-2 still identifying, rv-3 and rv-4 with no
    /// candidate, all checked.
    Future<(FakeRepository, ProviderContainer)> pumpChecked(
      WidgetTester tester, {
      Locale locale = const Locale('en'),
    }) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry('rv-1', best: _best),
          testReviewEntry('rv-2', title: 'Second Album', identifying: true),
          testReviewEntry('rv-3', title: 'Third Album'),
          testReviewEntry('rv-4', title: 'Fourth Album'),
        ];
      final container = appContainer(repo: repo);
      await _pump(tester, container, locale: locale);
      // The identifying row's spinner turns for as long as it shows.
      await _settle(tester);
      await tester.longPress(_row('rv-1'));
      await _settle(tester);
      for (final id in ['rv-2', 'rv-3', 'rv-4']) {
        await tester.tap(_row(id));
        await _settle(tester);
      }
      return (repo, container);
    }

    testWidgets('holds back an entry still identifying and entries with no '
        'candidate, and counts each', (tester) async {
      final (repo, container) = await pumpChecked(tester);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewBulkApprove),
      );
      await _settle(tester);

      expect(repo.decideBulkCalls.single.entryIds, ['rv-1']);
      expect(
        shellMessageText(container.read(shellMessagesProvider)),
        '1 entry is still being identified, so approve it once that ends\n'
        '2 entries have no candidate to approve, so open each to decide',
      );
    });

    testWidgets('leaves checked the entry still identifying, which a later '
        'bulk approve can take, and not those left for their pane', (
      tester,
    ) async {
      final (repo, container) = await pumpChecked(tester);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewBulkApprove),
      );
      await _settle(tester);

      expect(find.text('1 selected'), findsOneWidget);
      expect(_ticked('rv-2'), findsOneWidget);
      for (final id in ['rv-3', 'rv-4']) {
        expect(_ticked(id), findsNothing, reason: id);
      }
      // Identified by now, and approved by the next bulk.
      repo.reviewEntries = [
        for (final e in repo.reviewEntries)
          if (e.id == 'rv-2')
            testReviewEntry('rv-2', title: 'Second Album', best: _best)
          else
            e,
      ];
      container.invalidate(reviewQueueProvider);
      await _settle(tester);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewBulkApprove),
      );
      await _settle(tester);
      expect(repo.decideBulkCalls.last.entryIds, ['rv-2']);
    });

    testWidgets('says so in Spanish', (tester) async {
      final (_, container) = await pumpChecked(
        tester,
        locale: const Locale('es'),
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewBulkApprove),
      );
      await _settle(tester);

      expect(
        shellMessageText(container.read(shellMessagesProvider)),
        '1 entrada se sigue identificando, así que apruébala cuando termine\n'
        '2 entradas no tienen ningún candidato que aprobar, así que abre '
        'cada una para decidir',
      );
    });

    for (final (id, action) in [
      (SemanticsIds.reviewBulkAsIs, 'as-is'),
      (SemanticsIds.reviewBulkSkip, 'skip'),
    ]) {
      testWidgets('$action holds back neither', (tester) async {
        final (repo, container) = await pumpChecked(tester);
        await tester.tap(find.bySemanticsIdentifier(id));
        await _settle(tester);

        expect(repo.decideBulkCalls.single.entryIds, [
          'rv-1',
          'rv-2',
          'rv-3',
          'rv-4',
        ]);
        expect(repo.decideBulkCalls.single.action, action);
        expect(
          shellMessageText(container.read(shellMessagesProvider)),
          'Decided 4 entries',
        );
      });
    }
  });

  testWidgets('a bulk decision keeps checked what a bulk can still take, and '
      'selecting until nothing is', (tester) async {
    final repo = FakeRepository()
      ..reviewEntries = [
        testReviewEntry('rv-1', best: _best),
        testReviewEntry('rv-2', title: 'Second Album', best: _best),
        testReviewEntry(
          'rv-3',
          title: 'Third Album',
          best: _best,
          origin: 'upload',
          duplicateCount: 1,
        ),
      ];
    repo.bulkOutcomes['rv-2'] = const ReviewBulkOutcome(
      entryId: 'rv-2',
      ok: false,
      code: 'conflict',
      error: 'b.flac: destination already exists in the library',
    );
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    await tester.pumpAndSettle();

    await tester.longPress(_row('rv-1'));
    await tester.pumpAndSettle();
    await tester.tap(_row('rv-2'));
    await tester.pumpAndSettle();
    await tester.tap(_row('rv-3'));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewBulkApprove),
    );
    await tester.pumpAndSettle();

    expect(repo.decideBulkCalls.single.entryIds, ['rv-1', 'rv-2']);
    expect(_row('rv-1'), findsNothing, reason: 'decided, so gone');
    // The failed, still checked under a bar that says so. The one held
    // for its pane, whose line says to open it, is not.
    expect(find.text('1 selected'), findsOneWidget);
    expect(_ticked('rv-2'), findsOneWidget);
    expect(_ticked('rv-3'), findsNothing);

    repo.bulkOutcomes.clear();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
    await tester.pumpAndSettle();
    expect(repo.decideBulkCalls.last.entryIds, ['rv-2']);
    // All of it decided: out of selection.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip),
      findsNothing,
    );
  });

  group('the selection follows the queue', () {
    Finder bulk(String id) => find.bySemanticsIdentifier(id);

    /// rv-1 and rv-3 checked with rv-2, which holds duplicates, and a bulk
    /// approve sent: rv-1 and rv-3 fail, so they stay checked, select mode
    /// stays on, and rv-2 is left for its pane.
    Future<FakeRepository> mixedBulk(WidgetTester tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry('rv-1', best: _best),
          testReviewEntry(
            'rv-2',
            title: 'Copies',
            origin: 'upload',
            duplicateCount: 2,
            best: _best,
          ),
          testReviewEntry('rv-3', title: 'Third Album', best: _best),
        ];
      for (final id in ['rv-1', 'rv-3']) {
        repo.bulkOutcomes[id] = ReviewBulkOutcome(
          entryId: id,
          ok: false,
          code: 'conflict',
          error: '$id.flac: destination already exists in the library',
        );
      }
      await _pump(tester, appContainer(repo: repo), routed: true);
      await tester.pumpAndSettle();
      await tester.longPress(_row('rv-1'));
      await tester.pumpAndSettle();
      for (final id in ['rv-2', 'rv-3']) {
        await tester.tap(_row(id));
        await tester.pumpAndSettle();
      }
      await tester.tap(bulk(SemanticsIds.reviewBulkApprove));
      await tester.pumpAndSettle();
      expect(repo.decideBulkCalls.single.entryIds, ['rv-1', 'rv-3']);
      expect(find.text('2 selected'), findsOneWidget);
      expect(_ticked('rv-2'), findsNothing);
      return repo;
    }

    testWidgets('a tap opens an entry a bulk left for its pane while what it '
        'kept stays checked', (tester) async {
      await mixedBulk(tester);

      await tester.tap(_row('rv-2'));
      await tester.pumpAndSettle();

      expect(find.byType(ReviewEntryScreen), findsOneWidget);
    });

    testWidgets('after a bulk, a tap on a row it kept checked still toggles '
        'it, and a tap then checks what it left for its pane', (tester) async {
      await mixedBulk(tester);

      await tester.tap(_row('rv-3'));
      await tester.pumpAndSettle();
      expect(find.byType(ReviewEntryScreen), findsNothing);
      expect(_ticked('rv-3'), findsNothing);
      expect(find.text('1 selected'), findsOneWidget);

      await tester.tap(_row('rv-2'));
      await tester.pumpAndSettle();
      expect(find.byType(ReviewEntryScreen), findsNothing);
      expect(_ticked('rv-2'), findsOneWidget);
      expect(find.text('2 selected'), findsOneWidget);
    });

    testWidgets('after a bulk, a long press still checks what it left for '
        'its pane', (tester) async {
      await mixedBulk(tester);

      await tester.longPress(_row('rv-2'));
      await tester.pumpAndSettle();

      expect(find.byType(ReviewEntryScreen), findsNothing);
      expect(_ticked('rv-2'), findsOneWidget);
      expect(find.text('3 selected'), findsOneWidget);
    });

    testWidgets('an entry a bulk left checked and its key then decided '
        'leaves it, and no bulk call sends it', (tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry('rv-1', best: _best),
          testReviewEntry('rv-2', title: 'Second Album', identifying: true),
          testReviewEntry('rv-3', title: 'Third Album', best: _best),
        ];
      repo.bulkOutcomes['rv-3'] = const ReviewBulkOutcome(
        entryId: 'rv-3',
        ok: false,
        code: 'conflict',
        error: 'c.flac: destination already exists in the library',
      );
      await _pump(tester, appContainer(repo: repo));
      await _settle(tester);
      await tester.longPress(_row('rv-1'));
      await _settle(tester);
      for (final id in ['rv-2', 'rv-3']) {
        await tester.tap(_row(id));
        await _settle(tester);
      }
      await tester.tap(bulk(SemanticsIds.reviewBulkApprove));
      await _settle(tester);
      expect(repo.decideBulkCalls.single.entryIds, ['rv-1', 'rv-3']);
      expect(find.text('2 selected'), findsOneWidget);

      // The entry still identifying, skipped by its own key.
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.entryId, 'rv-2');
      expect(find.text('1 selected'), findsOneWidget);
      expect(_ticked('rv-3'), findsOneWidget);

      repo.bulkOutcomes.clear();
      await tester.tap(bulk(SemanticsIds.reviewBulkSkip));
      await tester.pumpAndSettle();
      expect(repo.decideBulkCalls.last.entryIds, ['rv-3']);
      expect(bulk(SemanticsIds.reviewBulkSkip), findsNothing);
    });

    testWidgets('an entry its pane decides leaves it', (tester) async {
      final repo =
          FakeRepository(
              sessionState: const SessionState(
                authenticated: true,
                user: WaxDeckUser(
                  id: 'us-1',
                  username: 'admin',
                  roles: ['admin'],
                ),
              ),
            )
            ..reviewEntries = [
              testReviewEntry('rv-1'),
              testReviewEntry('rv-2', title: 'Second Album'),
              testReviewEntry('rv-3', title: 'Third Album'),
            ];
      tester.view
        ..physicalSize = const Size(1400, 1200)
        ..devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await mountApp(
        tester,
        const Scaffold(),
        container: appContainer(repo: repo),
      );
      GoRouter.of(tester.element(find.byType(Scaffold).first))
          .go(WaxRoute.reviewEntry('rv-1'));
      await tester.pumpAndSettle();
      await tester.longPress(_row('rv-1'));
      await tester.pumpAndSettle();
      await tester.tap(_row('rv-2'));
      await tester.pumpAndSettle();
      expect(find.text('2 selected'), findsOneWidget);

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewSkip));
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.entryId, 'rv-1');
      expect(find.text('1 selected'), findsOneWidget);
      expect(_ticked('rv-2'), findsOneWidget);

      // The pane, moved on to rv-2, decides the last one checked too.
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewSkip));
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.last.entryId, 'rv-2');
      expect(bulk(SemanticsIds.reviewBulkSkip), findsNothing);
      expect(repo.decideBulkCalls, isEmpty);
    });

    for (final alone in [false, true]) {
      testWidgets('an entry decided elsewhere leaves it, by the user stream'
          '${alone ? ', which ends selecting' : ''}', (tester) async {
        final repo = FakeRepository()
          ..reviewEntries = [
            testReviewEntry('rv-1'),
            testReviewEntry('rv-2', title: 'Second Album'),
            testReviewEntry('rv-3', title: 'Third Album'),
          ];
        final container = appContainer(repo: repo);
        await _pump(tester, container);
        await tester.pumpAndSettle();
        await tester.longPress(_row('rv-2'));
        await tester.pumpAndSettle();
        if (!alone) {
          await tester.tap(_row('rv-1'));
          await tester.pumpAndSettle();
        }

        // Skipped on another device, and the review marker it raises.
        repo.reviewEntries = [
          for (final e in repo.reviewEntries)
            if (e.id == 'rv-2')
              testReviewEntry('rv-2', title: 'Second Album', status: 'skipped')
            else
              e,
        ];
        container
            .read(owedDepthsProvider)
            .owe(reviewQueueProvider, CatalogRefresh.loaded);
        container.invalidate(reviewQueueProvider);
        await tester.pumpAndSettle();
        expect(_row('rv-2'), findsNothing);

        if (alone) {
          expect(bulk(SemanticsIds.reviewBulkSkip), findsNothing);
          return;
        }
        expect(find.text('1 selected'), findsOneWidget);
        await tester.tap(bulk(SemanticsIds.reviewBulkSkip));
        await tester.pumpAndSettle();
        expect(repo.decideBulkCalls.single.entryIds, ['rv-1']);
      });
    }

    testWidgets('a checked entry past where a shorter read stopped stays '
        'checked, and is counted and sent once drawn again', (tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          for (var i = 0; i < 55; i++)
            testReviewEntry('rv-${'$i'.padLeft(2, '0')}'),
        ];
      final container = appContainer(repo: repo);
      await _pump(tester, container);
      await tester.pumpAndSettle();
      // Every row of the first page.
      await tester.longPress(_row('rv-00'));
      await tester.pumpAndSettle();
      await tester.sendKeyDownEvent(LogicalKeyboardKey.controlLeft);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.sendKeyUpEvent(LogicalKeyboardKey.controlLeft);
      await tester.pumpAndSettle();
      expect(find.text('50 selected'), findsOneWidget);

      // Five imports land at the head, and the queue reads again over the
      // fifty rows it holds, which now stops five short of rv-49.
      repo.reviewEntries = [
        for (var i = 0; i < 5; i++) testReviewEntry('rv-new-$i'),
        ...repo.reviewEntries,
      ];
      container
          .read(owedDepthsProvider)
          .owe(reviewQueueProvider, CatalogRefresh.loaded);
      container.invalidate(reviewQueueProvider);
      await tester.pumpAndSettle();
      expect(
        container.read(reviewQueueProvider).value?.entries.last.id,
        'rv-44',
      );
      expect(find.text('45 selected'), findsOneWidget);

      await container.read(reviewQueueProvider.notifier).loadMore();
      await tester.pumpAndSettle();
      expect(find.text('50 selected'), findsOneWidget);
      await tester.tap(bulk(SemanticsIds.reviewBulkSkip));
      await tester.pumpAndSettle();
      expect(repo.decideBulkCalls.single.entryIds, hasLength(50));
      expect(repo.decideBulkCalls.single.entryIds, contains('rv-49'));
    });

    testWidgets('another filter neither counts nor sends a checked entry, '
        'and gives it back', (tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry('rv-1'),
          testReviewEntry('rv-2', title: 'Second Album', status: 'applied'),
        ];
      final container = appContainer(repo: repo);
      await _pump(tester, container);
      await tester.pumpAndSettle();
      await tester.longPress(_row('rv-1'));
      await tester.pumpAndSettle();

      Future<void> pick(ReviewFilter filter) async {
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.reviewFilter(filter.name)),
        );
        await tester.pumpAndSettle();
      }

      await pick(ReviewFilter.decided);
      expect(find.text('0 selected'), findsOneWidget);
      final raised = <String?>[];
      container.listen(
        shellMessagesProvider,
        (_, next) => raised.add(shellMessageText(next)),
      );
      await tester.tap(bulk(SemanticsIds.reviewBulkSkip));
      await tester.pumpAndSettle();
      expect(repo.decideBulkCalls, isEmpty);
      expect(raised, isEmpty);

      await pick(ReviewFilter.pending);
      expect(find.text('1 selected'), findsOneWidget);
      expect(_ticked('rv-1'), findsOneWidget);
    });
  });

  for (final locale in const [Locale('en'), Locale('es')]) {
    for (final scale in const [1.0, 1.3]) {
      testWidgets('the bulk bar fits a phone, in ${locale.languageCode} at '
          'text x$scale', (tester) async {
        final repo = FakeRepository()
          ..reviewEntries = [
            testReviewEntry('rv-1', best: _best),
            testReviewEntry('rv-2', title: 'Second Album'),
          ];
        tester.view
          ..physicalSize = const Size(360, 800)
          ..devicePixelRatio = 1;
        tester.platformDispatcher.textScaleFactorTestValue = scale;
        addTearDown(tester.view.reset);
        addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
        await mountApp(
          tester,
          const ReviewScreen(),
          container: appContainer(repo: repo),
          routed: false,
          locale: locale,
        );
        await tester.pumpAndSettle();
        await tester.longPress(_row('rv-1'));
        await tester.pumpAndSettle();
        await tester.tap(_row('rv-2'));
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        final bar = tester.getRect(
          find.byWidgetPredicate(
            (widget) => widget.runtimeType.toString() == '_BulkBar',
          ),
        );
        for (final id in const [
          SemanticsIds.reviewBulkApprove,
          SemanticsIds.reviewBulkAsIs,
          SemanticsIds.reviewBulkSkip,
        ]) {
          final button = find.bySemanticsIdentifier(id);
          expect(button.hitTestable(), findsOneWidget, reason: id);
          final rect = tester.getRect(button);
          expect(bar.contains(rect.topLeft), isTrue, reason: id);
          expect(bar.contains(rect.bottomRight - const Offset(1, 1)), isTrue);
        }
      });
    }
  }

  for (final (key, action) in [
    (LogicalKeyboardKey.keyA, 'approve'),
    (LogicalKeyboardKey.keyU, 'unofficial'),
  ]) {
    testWidgets('$action from the list opens an entry holding duplicates', (
      tester,
    ) async {
      // The pane can tell which decisions a copy of the library's own
      // audio leaves open; the row only knows that something matched.
      final repo = FakeRepository();
      repo.reviewEntries = [
        testReviewEntry('rv-1', origin: 'upload', duplicateCount: 2),
      ];
      final container = appContainer(repo: repo);
      await _pump(tester, container, routed: true);
      await tester.pumpAndSettle();

      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(key);
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls, isEmpty);
      expect(find.byType(ReviewEntryScreen), findsOneWidget);
    });
  }

  group("the keys on the entry shown act as the page form's", () {
    // One table run through the page of its own and the queue beside the
    // entry: what a, s and u decide on a loaded pending entry. The queue
    // keeps no check of its own on the entry its pane shows.
    ReviewTrack track(String? duplicate) => ReviewTrack(
      path: '/music/a.flac',
      title: 'opening tide',
      trackNo: 1,
      durationMs: 200000,
      duplicate: duplicate == null ? null : DuplicateWarning(kind: duplicate),
    );
    const candidates = [
      ReviewCandidate(
        mbid: 'mb-1',
        title: 'Neon Meridian',
        artist: 'The Cardinal Waves',
        similarityPct: 94,
      ),
    ];
    const skip = (action: 'skip', mbid: null, medium: null);
    const unofficial = (action: 'unofficial', mbid: null, medium: 'music');
    final cases =
        <
          String,
          (
            ReviewEntryDetail,
            Map<
              LogicalKeyboardKey,
              ({String action, String? mbid, String? medium})?
            >,
          )
        >{
          'a file that may be a duplicate': (
            reviewDetail(candidates: candidates, tracks: [track('name')]),
            {
              LogicalKeyboardKey.keyA: (
                action: 'approve',
                mbid: 'mb-1',
                medium: 'music',
              ),
              LogicalKeyboardKey.keyS: skip,
              LogicalKeyboardKey.keyU: unofficial,
            },
          ),
          'every file a copy': (
            reviewDetail(candidates: candidates, tracks: [track('content')]),
            {
              LogicalKeyboardKey.keyA: null,
              LogicalKeyboardKey.keyS: skip,
              LogicalKeyboardKey.keyU: null,
            },
          ),
          'still identifying': (
            reviewDetail(
              candidates: candidates,
              tracks: [track(null)],
              identifying: true,
            ),
            {
              LogicalKeyboardKey.keyA: null,
              LogicalKeyboardKey.keyS: skip,
              LogicalKeyboardKey.keyU: unofficial,
            },
          ),
          'an audiobook, its one answer picked': (
            reviewDetail(
              candidates: const [],
              tracks: [track(null)],
              mediaType: MediaType.audiobook,
            ),
            {
              LogicalKeyboardKey.keyA: (
                action: 'as-is',
                mbid: null,
                medium: 'audiobook',
              ),
              LogicalKeyboardKey.keyS: skip,
              LogicalKeyboardKey.keyU: (
                action: 'unofficial',
                mbid: null,
                medium: 'audiobook',
              ),
            },
          ),
        };

    /// The two forms, each mounting `rv-1` at its own location, unsettled:
    /// an identifying entry's spinner never stops.
    final forms = <String, Future<void> Function(WidgetTester, FakeRepository)>{
      'on a page of its own': (tester, repo) async {
        tester.view
          ..physicalSize = const Size(700, 1600)
          ..devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        await mountApp(
          tester,
          const ReviewEntryScreen(entryId: 'rv-1'),
          container: appContainer(repo: repo),
          at: WaxRoute.reviewEntry('rv-1'),
        );
      },
      'beside the queue': (tester, repo) async {
        tester.view
          ..physicalSize = const Size(1400, 1000)
          ..devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        await mountApp(
          tester,
          const ReviewSurface(openEntryId: 'rv-1'),
          container: appContainer(repo: repo),
          at: WaxRoute.reviewEntry('rv-1'),
        );
      },
    };

    for (final MapEntry(key: form, value: mount) in forms.entries) {
      for (final MapEntry(key: name, value: (detail, keys)) in cases.entries) {
        for (final MapEntry(key: key, value: want) in keys.entries) {
          testWidgets('$form, ${key.keyLabel.toLowerCase()} on $name', (
            tester,
          ) async {
            final repo = FakeRepository()
              ..reviewEntries = [
                testReviewEntry(
                  'rv-1',
                  origin: detail.origin,
                  mediaType: detail.mediaType,
                  identifying: detail.identifying,
                  duplicateCount: detail.tracks
                      .where((t) => t.duplicate != null)
                      .length,
                ),
              ]
              ..reviewEntryDetails['rv-1'] = detail;
            await mount(tester, repo);
            await _frames(tester);
            expect(
              find.bySemanticsIdentifier(SemanticsIds.reviewSkip),
              findsOneWidget,
              reason: 'the entry is drawn, its decisions offered',
            );

            await tester.sendKeyEvent(key);
            await _frames(tester);

            if (want == null) {
              expect(repo.decideReviewCalls, isEmpty);
            } else {
              final sent = repo.decideReviewCalls.single;
              expect((
                action: sent.action,
                mbid: sent.candidateMbid,
                medium: sent.mediaType,
              ), want);
            }
          });
        }
      }
    }
  });

  testWidgets('a on the entry its pane shows is its Approve, duplicates '
      'or not', (tester) async {
    // The pane tells a file that may match from a copy, which leaves no
    // answer to pick; the row only knows that something matched.
    final repo = FakeRepository()
      ..reviewEntries = [
        testReviewEntry('rv-1', origin: 'upload', duplicateCount: 1),
      ]
      ..reviewEntryDetails['rv-1'] = ReviewEntryDetail(
        id: 'rv-1',
        kind: 'match',
        status: 'pending',
        mediaType: MediaType.music,
        origin: 'upload',
        trackCount: 1,
        duplicateCount: 1,
        createdAt: DateTime.utc(2026, 7, 1),
        candidates: const [
          ReviewCandidate(
            mbid: 'mb-1',
            title: 'Neon Meridian',
            artist: 'The Cardinal Waves',
            similarityPct: 94,
          ),
        ],
        tracks: const [
          ReviewTrack(
            path: 'a.flac',
            title: 'opening tide',
            durationMs: 200000,
            duplicate: DuplicateWarning(kind: 'name'),
          ),
        ],
      );
    final container = appContainer(repo: repo);
    tester.view.physicalSize = const Size(1400, 1000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await _pumpOpenEntry(tester, container);

    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    await tester.pumpAndSettle();

    expect(repo.decideReviewCalls.single.action, 'approve');
    expect(repo.decideReviewCalls.single.candidateMbid, 'mb-1');
  });

  testWidgets('a failing queue shows the error with a retry', (tester) async {
    final repo = FakeRepository();
    repo.reviewError = const WaxDeckApiException(
      code: 'internal',
      message: 'queue exploded',
      statusCode: 500,
    );
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    // The code's own sentence rather than the server's: a failed read
    // refused nothing anybody typed. The title was drawn before the
    // conversion too, so the absent server line is what proves it.
    expect(find.text('Could not load the review queue'), findsOneWidget);
    expect(
      find.text('The server ran into a problem it could not handle.'),
      findsOneWidget,
    );
    expect(find.text('queue exploded'), findsNothing);
    repo.reviewError = null;
    await tester.tap(find.text('Try again'));
    await tester.pumpAndSettle();
    expect(find.text('Nothing waiting for review'), findsOneWidget);
  });

  testWidgets('an admin sets a library matching mode from the bar', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(
        authenticated: true,
        user: WaxDeckUser(
          id: 'us-01JZX5N8QW3F4V9T2B7KDEXAMPLE',
          username: 'admin',
          roles: ['admin'],
        ),
      ),
    );
    repo.libraries.add(const LibraryInfo(pid: 'lb-1', name: 'Music'));
    // Singles deliberately non-default, so the survival assert below
    // can only pass if the write actually carried the stored value.
    repo.matchingModes['lb-1'] = const LibraryMatching(
      mode: 'auto',
      singlesAutoApply: true,
    );
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.matchingMenu));
    await tester.pumpAndSettle();
    expect(find.text('Music: Review everything'), findsOneWidget);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.matchingOption('lb-1', 'review')),
    );
    await tester.pumpAndSettle();
    expect(repo.matchingModes['lb-1']!.mode, 'review');
    // A mode change is a full-replace write that must not flip the
    // singles switch along the way.
    expect(repo.matchingModes['lb-1']!.singlesAutoApply, isTrue);
  });

  testWidgets('an admin toggles singles auto-apply from the bar', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(
        authenticated: true,
        user: WaxDeckUser(
          id: 'us-01JZX5N8QW3F4V9T2B7KDEXAMPLE',
          username: 'admin',
          roles: ['admin'],
        ),
      ),
    );
    repo.libraries.add(const LibraryInfo(pid: 'lb-1', name: 'Music'));
    // A non-default mode, so the survival assert below can only pass
    // if the toggle's full-replace write re-sent the stored mode.
    repo.matchingModes['lb-1'] = const LibraryMatching(mode: 'review');
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.matchingMenu));
    await tester.pumpAndSettle();
    expect(find.text('Music: Auto-apply confident singles'), findsOneWidget);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.matchingSingles('lb-1')),
    );
    await tester.pumpAndSettle();
    expect(repo.matchingModes['lb-1']!.singlesAutoApply, isTrue);
    // The toggle rides the same full-replace write; the mode survives.
    expect(repo.matchingModes['lb-1']!.mode, 'review');

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.matchingMenu));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.matchingSingles('lb-1')),
    );
    await tester.pumpAndSettle();
    expect(repo.matchingModes['lb-1']!.singlesAutoApply, isFalse);
  });

  testWidgets('the matching control is hidden from non-admins', (tester) async {
    final repo = FakeRepository(
      sessionState: const SessionState(
        authenticated: true,
        user: WaxDeckUser(
          id: 'us-01JZX5N8QW3F4V9T2B7KDUSER001',
          username: 'plain',
          roles: ['user'],
        ),
      ),
    );
    repo.libraries.add(const LibraryInfo(pid: 'lb-1', name: 'Music'));
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    expect(find.bySemanticsIdentifier(SemanticsIds.matchingMenu), findsNothing);
  });

  testWidgets('the podcast library offers no matching rows', (tester) async {
    // Its episodes come from their feeds, and the server refuses a
    // matching change on it.
    final repo = FakeRepository(
      sessionState: const SessionState(
        authenticated: true,
        user: WaxDeckUser(
          id: 'us-01JZX5N8QW3F4V9T2B7KDEXAMPLE',
          username: 'admin',
          roles: ['admin'],
        ),
      ),
    );
    repo.libraries.addAll(const [
      LibraryInfo(pid: 'lb-1', name: 'Music'),
      LibraryInfo(pid: 'lb-p', name: 'Podcasts', media: 'podcast'),
    ]);
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.matchingMenu));
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.matchingOption('lb-1', 'auto')),
      findsOneWidget,
    );
    for (final mode in const ['auto', 'review', 'off']) {
      expect(
        find.bySemanticsIdentifier(SemanticsIds.matchingOption('lb-p', mode)),
        findsNothing,
      );
    }
    expect(
      find.bySemanticsIdentifier(SemanticsIds.matchingSingles('lb-p')),
      findsNothing,
    );
  });

  testWidgets('a server whose only library is the podcast one offers no '
      'matching menu', (tester) async {
    final repo = FakeRepository(
      sessionState: const SessionState(
        authenticated: true,
        user: WaxDeckUser(
          id: 'us-01JZX5N8QW3F4V9T2B7KDEXAMPLE',
          username: 'admin',
          roles: ['admin'],
        ),
      ),
    );
    repo.libraries.add(
      const LibraryInfo(pid: 'lb-p', name: 'Podcasts', media: 'podcast'),
    );
    await _pump(tester, appContainer(repo: repo));
    await tester.pumpAndSettle();

    expect(find.bySemanticsIdentifier(SemanticsIds.matchingMenu), findsNothing);
  });

  // The pane's decision bar and the bulk bar are on screen together, and
  // either can decide the entry the other is deciding.
  group('one entry decided from the pane and from the bulk bar', () {
    /// rv-1 open beside the queue, with a release to approve it against,
    /// and rv-1 and rv-2 selected.
    Future<ProviderContainer> pumpBoth(
      WidgetTester tester,
      _HeldDecisions repo,
    ) async {
      repo.reviewEntries = [
        testReviewEntry('rv-1'),
        testReviewEntry('rv-2', title: 'Second Album'),
      ];
      repo.reviewEntryDetails['rv-1'] = ReviewEntryDetail(
        id: 'rv-1',
        kind: 'match',
        status: 'pending',
        mediaType: MediaType.music,
        origin: 'scan',
        trackCount: 1,
        createdAt: DateTime.utc(2026, 7, 1),
        candidates: const [
          ReviewCandidate(
            mbid: 'mb-1',
            title: 'Neon Meridian',
            artist: 'The Cardinal Waves',
            similarityPct: 94,
          ),
        ],
      );
      final container = appContainer(repo: repo);
      tester.view.physicalSize = const Size(1400, 1200);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await _pumpOpenEntry(tester, container);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewPane),
        findsOneWidget,
      );
      await tester.longPress(_row('rv-1'));
      await tester.pumpAndSettle();
      await tester.tap(_row('rv-2'));
      await tester.pumpAndSettle();
      return container;
    }

    WaxButton button(WidgetTester tester, String id) =>
        tester.widget<WaxButton>(waxControl<WaxButton>(id));

    testWidgets("the pane's decision out holds the bulk bar, which sends "
        'nothing and reports no failure', (tester) async {
      final repo = _HeldDecisions();
      // What the server answers an entry already being decided.
      repo.bulkOutcomes['rv-1'] = const ReviewBulkOutcome(
        entryId: 'rv-1',
        ok: false,
        code: 'conflict',
        error: 'the entry is being decided; ask again shortly',
        params: {'reason': 'busy'},
      );
      final container = await pumpBoth(tester, repo);
      final raised = <String>[];
      container.listen(shellMessagesProvider, (_, next) {
        if (shellMessageText(next) case final text?) raised.add(text);
      });

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pump();
      expect(repo.decideReviewCalls.map((c) => c.entryId), ['rv-1']);
      expect(button(tester, SemanticsIds.reviewBulkAsIs).onPressed, isNull);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewBulkAsIs),
        warnIfMissed: false,
      );
      await tester.pump();

      repo.release.complete();
      await tester.pumpAndSettle();
      expect(repo.decideBulkCalls, isEmpty);
      expect(repo.decideReviewCalls, hasLength(1));
      // The pane's own confirmation, and no failure beside it.
      expect(raised, ['Decided 1 entry']);
    });

    testWidgets('a bulk decision out holds its entries from the pane and the '
        'queue keys', (tester) async {
      final repo = _HeldDecisions();
      final container = await pumpBoth(tester, repo);

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkAsIs));
      await tester.pump();
      expect(repo.decideBulkCalls.single.entryIds, ['rv-1', 'rv-2']);
      expect(button(tester, SemanticsIds.reviewApprove).onPressed, isNull);
      expect(button(tester, SemanticsIds.reviewApprove).busy, isFalse);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        warnIfMissed: false,
      );
      // The queue's own key, on the row the pane shows.
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pump();
      expect(repo.decideReviewCalls, isEmpty);
      // Refused whole: not even its action's key was taken.
      expect(container.read(pendingActionsProvider), {
        PendingAction.reviewEntry('rv-1'),
        PendingAction.reviewEntry('rv-2'),
      });

      repo.release.complete();
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls, isEmpty);
      expect(
        shellMessageText(container.read(shellMessagesProvider)),
        'Decided 2 entries',
      );
    });
  });

  group('the two panes', () {
    /// The width the report came from: a 1020-pixel window, less the
    /// shell rail and the console list that used to sit in front of
    /// this screen, is about what it gets to lay itself out in.
    Future<WaxSplitter> pumpSurface(
      WidgetTester tester,
      ProviderContainer container, {
      double width = 900,
    }) async {
      tester.view.physicalSize = Size(width, 1000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await _pumpSurface(tester, container);
      return tester.widget<WaxSplitter>(find.byType(WaxSplitter));
    }

    testWidgets('leave the majority to the entry somebody opened', (
      tester,
    ) async {
      final repo = FakeRepository()..reviewEntries = [testReviewEntry('rv-1')];
      final container = appContainer(repo: repo);
      final seam = await pumpSurface(tester, container);

      // A third of the room, bounded, which is well under half of it.
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewSplitter),
        findsOneWidget,
      );
      expect(seam.position, greaterThanOrEqualTo(ReviewSurface.listMin));
      expect(seam.position, lessThanOrEqualTo(ReviewSurface.listMax));
      expect(seam.min, ReviewSurface.listMin);

      // The point of the whole arrangement: the submission being read
      // gets more than the queue of one-line rows beside it, and never
      // less than the diff table's own minimum. It used to get 343
      // against the list's 380.
      final pane = tester
          .getSize(find.bySemanticsIdentifier(SemanticsIds.reviewPane))
          .width;
      expect(pane, greaterThanOrEqualTo(ReviewSurface.paneMin));
      expect(pane, greaterThan(seam.position));
      // Which is also the seam's own limit: dragging can take room from
      // the entry, but not the room the table needs to be read at all.
      expect(
        seam.max,
        lessThanOrEqualTo(seam.position + pane - ReviewSurface.paneMin),
      );
    });

    group("the foot bars stand on the window's foot", () {
      const insets = FakeViewPadding(left: 40, right: 30, bottom: 20);
      final bulkBar = find.byWidgetPredicate(
        (widget) => widget.runtimeType.toString() == '_BulkBar',
      );

      Future<void> pumpInset(WidgetTester tester) async {
        tester.view
          ..padding = insets
          ..viewPadding = insets;
        final repo = FakeRepository()
          ..reviewEntries = [testReviewEntry('rv-1'), testReviewEntry('rv-2')]
          ..reviewEntryDetails['rv-1'] = _matchable('rv-1');
        await pumpSurface(tester, appContainer(repo: repo));
        await tester.pumpAndSettle();
      }

      testWidgets("the pane's decision bar reaches the window's end and "
          'foot from the pane, its controls clear of the insets, and the '
          'queue beside it takes the foot itself', (tester) async {
        await pumpInset(tester);
        final pane = tester.getRect(
          find.bySemanticsIdentifier(SemanticsIds.reviewPane),
        );
        final bar = tester.getRect(find.byType(WaxFootBar));
        expect((bar.left, bar.right, bar.bottom), (pane.left, 900.0, 1000.0));
        final approve = tester.getRect(
          find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        );
        expect(approve.left, pane.left + 12);
        // The last of the wrapped buttons, on its last line.
        final skip = tester.getRect(
          find.bySemanticsIdentifier(SemanticsIds.reviewSkip),
        );
        expect(skip.bottom, 1000 - 20 - 12.0);
        final queue = tester.getRect(
          find
              .ancestor(of: _row('rv-1'), matching: find.byType(ListView))
              .first,
        );
        expect((queue.left, queue.bottom), (40.0, 1000 - 20.0));
      });

      testWidgets("selecting, the bulk bar takes the page's foot and the "
          "pane's bar stands on it", (tester) async {
        await pumpInset(tester);
        await tester.longPress(_row('rv-2'));
        await tester.pumpAndSettle();

        final bulk = tester.getRect(bulkBar);
        expect((bulk.left, bulk.right, bulk.bottom), (0.0, 900.0, 1000.0));
        final skip = tester.getRect(
          find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip),
        );
        expect(skip.right, 900 - 30 - 16.0, reason: 'its controls, the end');
        expect(skip.bottom, lessThanOrEqualTo(1000 - 20.0));
        final bar = tester.getRect(find.byType(WaxFootBar));
        expect(bar.bottom, bulk.top);
        expect(
          tester
              .getRect(find.bySemanticsIdentifier(SemanticsIds.reviewSkip))
              .bottom,
          bulk.top - 12,
        );
      });
    });

    group('hold their floors inside the side insets', () {
      const insets = FakeViewPadding(left: 44, right: 30);

      /// The narrowest window that holds both once the queue and the
      /// entry have taken the cutouts beside them.
      const fits =
          ReviewSurface.listMin +
          WaxSplitter.hitWidth +
          ReviewSurface.paneMin +
          44 +
          30;

      Future<void> pumpAt(WidgetTester tester, double width) async {
        tester.view
          ..physicalSize = Size(width, 1000)
          ..devicePixelRatio = 1
          ..padding = insets
          ..viewPadding = insets;
        addTearDown(tester.view.reset);
        final repo = FakeRepository()
          ..reviewEntries = [testReviewEntry('rv-1'), testReviewEntry('rv-2')]
          ..reviewEntryDetails['rv-1'] = _matchable('rv-1');
        await _pumpSurface(tester, appContainer(repo: repo));
        await tester.pumpAndSettle();
      }

      double queue(WidgetTester tester) => tester
          .getSize(
            find
                .ancestor(of: _row('rv-1'), matching: find.byType(ListView))
                .first,
          )
          .width;

      /// Whether the diff table stands its columns side by side, as it
      /// does while the entry has the width it declares: below that each
      /// row stacks them.
      bool tableSideBySide(WidgetTester tester) {
        Finder inPane(String text) => find.descendant(
          of: find.bySemanticsIdentifier(SemanticsIds.reviewPane),
          matching: find.text(text),
        );
        return tester.getTopLeft(inPane('Proposed')).dx >
            tester.getTopRight(inPane('Current')).dx;
      }

      testWidgets('one pane until the room inside the cutouts holds both', (
        tester,
      ) async {
        await pumpAt(tester, fits - 1);
        expect(find.byType(WaxSplitter), findsNothing);
        expect(find.byType(ReviewEntryScreen), findsOneWidget);

        await pumpAt(tester, fits);
        expect(find.byType(WaxSplitter), findsOneWidget);
        expect(queue(tester), ReviewSurface.listMin, reason: 'the queue');
        expect(tableSideBySide(tester), isTrue, reason: 'the diff table');
      });

      testWidgets('the seam dragged to either end leaves each part its '
          'floor inside the cutout beside it', (tester) async {
        await pumpAt(tester, 1100);
        Future<void> drag(double dx) async {
          final gesture = await tester.startGesture(
            tester.getCenter(find.byType(WaxSplitter)),
          );
          await gesture.moveBy(Offset(dx.sign * 40, 0));
          await gesture.moveBy(Offset(dx, 0));
          await gesture.up();
          await tester.pumpAndSettle();
        }

        await drag(2000);
        expect(tableSideBySide(tester), isTrue, reason: 'the diff table');
        await drag(-2000);
        expect(queue(tester), ReviewSurface.listMin, reason: 'the queue');
      });
    });

    testWidgets('remember where the seam was dragged to, and reset', (
      tester,
    ) async {
      final repo = FakeRepository()..reviewEntries = [testReviewEntry('rv-1')];
      final container = appContainer(repo: repo);
      // Wider than the threshold by enough to have somewhere to drag
      // to: at the narrowest two-pane width the seam is pinned between
      // the two floors, which is what those floors are for.
      await pumpSurface(tester, container, width: 1100);

      double seamAt() =>
          tester.widget<WaxSplitter>(find.byType(WaxSplitter)).position;

      // Two moves rather than one: the first crosses the drag slop the
      // arena withholds, and the second is what the seam has to follow
      // one for one - a splitter that lags the pointer by a constant is
      // a splitter nobody can put anywhere on purpose.
      final gesture = await tester.startGesture(
        tester.getCenter(find.byType(WaxSplitter)),
      );
      await gesture.moveBy(const Offset(60, 0));
      await tester.pump();
      final grabbed = seamAt();
      await gesture.moveBy(const Offset(40, 0));
      await tester.pump();
      expect(seamAt(), grabbed + 40);
      // Nothing is written down yet: a preference is what somebody
      // settled on, and a drag has not settled on anything.
      expect(container.read(reviewListWidthProvider), 0);

      await gesture.up();
      await tester.pumpAndSettle();
      expect(container.read(reviewListWidthProvider), seamAt().round());
      expect(seamAt(), greaterThan(ReviewSurface.listMin));

      // A double tap hands it back to the layout, which is the only way
      // out of a width somebody dragged and then regretted.
      await tester.tap(find.byType(WaxSplitter));
      await tester.pump(const Duration(milliseconds: 50));
      await tester.tap(find.byType(WaxSplitter));
      await tester.pumpAndSettle();
      expect(container.read(reviewListWidthProvider), 0);
    });

    testWidgets('give the whole page to the entry rather than a squeezed '
        'pair', (tester) async {
      final repo = FakeRepository()..reviewEntries = [testReviewEntry('rv-1')];
      final container = appContainer(repo: repo);
      // The width the report came from: a 1020-pixel window, less the
      // shell rail and the console list that used to sit in front of
      // this screen. Two panes here would leave the diff table 398 of
      // the 420 it declares, so the answer is one pane at 724 rather
      // than a split that brings the scrollbar back - and the
      // submission still goes from the 343 it had to the whole width.
      tester.view.physicalSize = const Size(724, 1000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await _pumpSurface(tester, container);

      expect(find.byType(WaxSplitter), findsNothing);
      expect(
        tester.getSize(find.byType(ReviewEntryScreen)).width,
        greaterThan(ReviewSurface.paneMin),
      );
    });

    testWidgets('are not drawn where the entry could not be read', (
      tester,
    ) async {
      final repo = FakeRepository()..reviewEntries = [testReviewEntry('rv-1')];
      final container = appContainer(repo: repo);
      tester.view.physicalSize = const Size(600, 1000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await _pumpSurface(tester, container);

      // The entry takes the screen, so there is nothing to divide - the
      // same answer a phone gets, and the reason the seam is not a
      // control anybody has to find on one.
      expect(find.byType(WaxSplitter), findsNothing);
    });

    /// The surface over the app's own table, open on [entryId]: one
    /// screen spans both review locations there, so its cursor carries
    /// across a move of the pane as it does in the app.
    Future<GoRouter> openOnTable(
      WidgetTester tester,
      ProviderContainer container,
      String entryId,
    ) async {
      tester.view.physicalSize = const Size(1400, 1000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await mountApp(tester, const Scaffold(), container: container);
      final router = GoRouter.of(tester.element(find.byType(Scaffold).first));
      router.go(WaxRoute.reviewEntry(entryId));
      await tester.pumpAndSettle();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewPane),
        findsOneWidget,
      );
      return router;
    }

    String location(GoRouter router) =>
        router.routerDelegate.currentConfiguration.uri.path;
    String paneEntry(WidgetTester tester) =>
        tester.widget<ReviewEntryView>(find.byType(ReviewEntryView)).entryId;
    Color? surfaceOf(WidgetTester tester, String id) => tester
        .widget<Material>(
          find.descendant(of: _row(id), matching: find.byType(Material)).first,
        )
        .color;

    testWidgets("a key's Retry sends what was refused once the pane has "
        'moved on', (tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry('rv-1', origin: 'acquisition'),
          testReviewEntry('rv-2', title: 'Second Album'),
        ]
        ..reviewEntryDetails['rv-1'] = ReviewEntryDetail(
          id: 'rv-1',
          kind: 'match',
          status: 'pending',
          mediaType: MediaType.music,
          origin: 'acquisition',
          trackCount: 1,
          createdAt: DateTime.utc(2026, 7, 1),
        );
      final container = appContainer(repo: repo);
      final router = await openOnTable(tester, container, 'rv-1');
      await tester.tap(
        find.bySemanticsIdentifier(
          SemanticsIds.reviewMediumOption('audiobook'),
        ),
      );
      await tester.pumpAndSettle();
      await tapUnofficial(tester);

      repo.reviewError = const WaxDeckApiException(
        code: 'catalog-busy',
        message: 'a conflicting catalog job is already running',
        statusCode: 409,
      );
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.action, 'unofficial');
      final message = container.read(shellMessagesProvider)!;
      expect(message.actionLabel, 'Retry');

      repo.reviewError = null;
      router.go(WaxRoute.reviewEntry('rv-2'));
      await tester.pumpAndSettle();
      expect(paneEntry(tester), 'rv-2');
      message.onAction!();
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls, hasLength(2));
      final retried = repo.decideReviewCalls.last;
      expect(retried.entryId, 'rv-1');
      expect(retried.action, 'unofficial');
      expect(retried.mediaType, 'audiobook');
      expect(retried.useSuggested, isFalse);
      expect(
        repo.reviewEntries.firstWhere((e) => e.id == 'rv-1').status,
        isNot('pending'),
      );
    });

    testWidgets('open the next entry once the open one is approved', (
      tester,
    ) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls.single.entryId, 'rv-1');
      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      expect(paneEntry(tester), 'rv-2');
      expect(_row('rv-1'), findsNothing);
      // One row lit, and it is the one the pane shows.
      final colors = WaxColors.of(tester.element(_row('rv-2')));
      expect(surfaceOf(tester, 'rv-2'), colors.accentContainer);
      expect(surfaceOf(tester, 'rv-3'), colors.canvas);
    });

    testWidgets('open the next entry before the queue reads again', (
      tester,
    ) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );
      final gate = repo.reviewQueueGate = Completer<void>();

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await _frames(tester);
      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      expect(paneEntry(tester), 'rv-2');
      expect(_row('rv-1'), findsNothing);
      final colors = WaxColors.of(tester.element(_row('rv-2')));
      expect(surfaceOf(tester, 'rv-2'), colors.accentContainer);
      expect(surfaceOf(tester, 'rv-3'), colors.canvas);

      gate.complete();
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      expect(_row('rv-1'), findsNothing);
    });

    testWidgets('move on when the queue cannot be read again', (tester) async {
      final repo = _RefetchFails();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      // No time passes: the move must not wait out Riverpod's retries.
      for (var i = 0; i < 5; i++) {
        await tester.pump();
      }

      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      // The retries end with the scope.
      await tester.pumpWidget(const SizedBox());
    });

    testWidgets('step back to the entry before the last one decided', (
      tester,
    ) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-3',
      );

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewSkip));
      await tester.pumpAndSettle();

      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      expect(paneEntry(tester), 'rv-2');
      final colors = WaxColors.of(tester.element(_row('rv-2')));
      expect(surfaceOf(tester, 'rv-2'), colors.accentContainer);
      expect(surfaceOf(tester, 'rv-1'), colors.canvas);
    });

    testWidgets('a decision on an entry open past the first page keeps the '
        'loaded rows, and the pane lands on its neighbour', (tester) async {
      const rows = ReviewQueueController.pageSize + 10;
      const at = ReviewQueueController.pageSize + 4;
      final repo = FakeRepository()
        ..reviewEntries = [
          for (var i = 0; i < rows; i++)
            testReviewEntry('rv-$i', title: 'Album $i'),
        ];
      final container = appContainer(repo: repo);
      final router = await openOnTable(tester, container, 'rv-$at');
      await container.read(reviewQueueProvider.notifier).loadMore();
      await tester.pumpAndSettle();

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewSkip));
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls.single.entryId, 'rv-$at');
      expect(location(router), WaxRoute.reviewEntry('rv-${at + 1}'));
      expect(paneEntry(tester), 'rv-${at + 1}');
      expect(
        container
            .read(reviewQueueProvider)
            .requireValue
            .entries
            .map((entry) => entry.id),
        [
          for (var i = 0; i < rows; i++)
            if (i != at) 'rv-$i',
        ],
      );
    });

    testWidgets('close onto the empty queue once the only entry is decided', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..reviewEntries = [testReviewEntry('rv-1')]
        ..reviewEntryDetails['rv-1'] = _matchable('rv-1');
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();

      expect(location(router), WaxRoute.review);
      expect(find.bySemanticsIdentifier(SemanticsIds.reviewPane), findsNothing);
      expect(find.text('Nothing waiting for review'), findsOneWidget);
    });

    testWidgets('follow a key decision on the row the pane shows', (
      tester,
    ) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );

      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.entryId, 'rv-1');
      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      expect(paneEntry(tester), 'rv-2');

      // The cursor came along, so the next key decides what is open.
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.last.entryId, 'rv-2');
      expect(location(router), WaxRoute.reviewEntry('rv-3'));
    });

    testWidgets('follow a key decision before the queue reads again, the '
        'next key deciding the entry shown', (tester) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );
      final queue = repo.reviewQueueGate = Completer<void>();

      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await _frames(tester);
      expect(repo.decideReviewCalls.map((c) => c.entryId), ['rv-1']);
      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      expect(_row('rv-1'), findsNothing);

      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await _frames(tester);
      expect(repo.decideReviewCalls.map((c) => c.entryId), ['rv-1', 'rv-2']);
      expect(location(router), WaxRoute.reviewEntry('rv-3'));

      queue.complete();
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls, hasLength(2));
      expect(location(router), WaxRoute.reviewEntry('rv-3'));
    });

    testWidgets('go on to the next entry as drawn, which reads decided where '
        'somebody else took it meanwhile, and j passes it', (tester) async {
      final repo = _HeldDecisions();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pump();
      // Another reviewer takes rv-2 while this decision is out.
      repo.reviewEntries = [
        for (final e in repo.reviewEntries)
          e.id == 'rv-2'
              ? testReviewEntry(
                  'rv-2',
                  status: 'skipped',
                  title: 'Second Album',
                )
              : e,
      ];
      repo.release.complete();
      await tester.pumpAndSettle();

      // The pane goes on at once, as the list was drawn, and reads the
      // entry as the server has it. The queue read takes its row off.
      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      expect(find.text('Decided: Skipped'), findsOneWidget);
      expect(_row('rv-2'), findsNothing);

      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.reviewEntry('rv-3'));
      expect(paneEntry(tester), 'rv-3');
    });

    testWidgets('stay on the open entry when somebody else decides it', (
      tester,
    ) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final container = appContainer(repo: repo);
      final router = await openOnTable(tester, container, 'rv-1');

      repo.reviewEntries = [
        testReviewEntry('rv-1', status: 'skipped'),
        ...repo.reviewEntries.skip(1),
      ];
      container.invalidate(reviewQueueProvider);
      container.invalidate(reviewEntryProvider('rv-1'));
      await tester.pumpAndSettle();

      expect(location(router), WaxRoute.reviewEntry('rv-1'));
      expect(paneEntry(tester), 'rv-1');
    });

    testWidgets('stay on an entry whose decision failed', (tester) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );
      repo.reviewError = const WaxDeckApiException(
        code: 'conflict',
        message: 'a.flac: destination already exists in the library',
        statusCode: 409,
      );

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();

      expect(location(router), WaxRoute.reviewEntry('rv-1'));
      expect(paneEntry(tester), 'rv-1');
      final message = raisedMessage(tester)!;
      expect(
        shellMessageText(message),
        'Neon Meridian: a.flac: destination already exists in the library',
      );
      expect(message.actionLabel, isNull);
    });

    testWidgets('stay on an import its revert sends back to the queue, once '
        'asked', (tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry(
            'rv-1',
            kind: 'import',
            status: 'applied',
            revertible: true,
          ),
          testReviewEntry(
            'rv-2',
            status: 'applied',
            title: 'Second Album',
            revertible: true,
          ),
        ];
      final container = appContainer(repo: repo);
      container
          .read(reviewFilterProvider.notifier)
          .select(ReviewFilter.decided);
      final router = await openOnTable(tester, container, 'rv-1');

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewRevert));
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmAccept));
      await tester.pumpAndSettle();

      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(location(router), WaxRoute.reviewEntry('rv-1'));
      expect(paneEntry(tester), 'rv-1');
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        findsOneWidget,
      );
      // Said here too, with nothing to press: the entry is what it opens.
      final undone = raisedMessage(tester)!;
      expect(
        shellMessageText(undone),
        '"Neon Meridian" is out of your library and back in the queue.',
      );
      expect(undone.onAction, isNull);
    });

    testWidgets('offer to undo an approve the pane moved off, and stay where '
        'it moved to', (tester) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      final message = raisedMessage(tester)!;
      expect(shellMessageText(message), 'Decided 1 entry');
      expect(message.actionLabel, 'Undo');

      await pressRaisedAction(tester);
      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      expect(paneEntry(tester), 'rv-2');
      expect(_row('rv-1'), findsOneWidget);
      // One row lit, so the keys act on the entry the pane shows.
      final colors = WaxColors.of(tester.element(_row('rv-2')));
      expect(surfaceOf(tester, 'rv-2'), colors.accentContainer);
      expect(surfaceOf(tester, 'rv-3'), colors.canvas);
      final undone = raisedMessage(tester)!;
      expect(shellMessageText(undone), '"Neon Meridian" is back in the queue.');
      expect(undone.actionLabel, 'Open');
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.last.entryId, 'rv-2');
      expect(repo.decideReviewCalls.last.action, 'skip');
    });

    /// The whole app at a desktop window, open on [entryId] beside the
    /// queue: the shell's message bar is drawn only there.
    Future<GoRouter> openInApp(
      WidgetTester tester,
      FakeRepository repo,
      String entryId,
    ) async {
      tester.view.physicalSize = const Size(1600, 1000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final container = appContainer(repo: repo);
      await pumpWholeApp(tester, container: container);
      final router = container.read(routerProvider)
        ..go(WaxRoute.reviewEntry(entryId));
      await tester.pumpAndSettle();
      return router;
    }

    ShellMessenger messengerOf(WidgetTester tester) =>
        ProviderScope.containerOf(
          tester.element(find.byType(Navigator).first),
          listen: false,
        ).read(shellMessengerProvider);

    /// The shell's bar drawing [text].
    Rect messageBar(WidgetTester tester, String text) => tester.getRect(
      find.ancestor(of: find.text(text), matching: find.byType(Material)).first,
    );

    /// How far above the window's bottom the bar drawing [text] rests.
    double restsAbove(WidgetTester tester, String text) =>
        tester.view.physicalSize.height - messageBar(tester, text).bottom;

    /// The pane's decision bar: the foot bar its buttons stand in.
    Rect decisionBar(WidgetTester tester) => tester.getRect(
      find
          .ancestor(
            of: find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
            matching: find.byType(WaxFootBar),
          )
          .first,
    );

    Future<void> outlast(WidgetTester tester) async {
      await tester.pump(const Duration(seconds: 5));
      await tester.pumpAndSettle();
    }

    FakeRepository signedIn() => FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );

    for (final (how, move, reported) in <(String, String, List<String>)>[
      (
        'is an answer with the pane moved on beside the queue',
        WaxRoute.reviewEntry('rv-3'),
        <String>[],
      ),
      (
        'is on the bell once the queue was left',
        WaxRoute.radio,
        <String>['Decided 2 entries'],
      ),
    ]) {
      testWidgets('a bulk decision that lands $how', (tester) async {
        final repo = _HeldDecisions(
          sessionState: const SessionState(authenticated: true, user: _admin),
        );
        _seedThree(repo);
        final router = await openInApp(tester, repo, 'rv-3');
        router.go(WaxRoute.review);
        await tester.pumpAndSettle();
        await tester.longPress(_row('rv-1'));
        await tester.pumpAndSettle();
        await tester.tap(_row('rv-2'));
        await tester.pumpAndSettle();
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip),
        );
        await tester.pump();
        router.go(move);
        await tester.pump(const Duration(seconds: 1));
        repo.release.complete();
        await tester.pumpAndSettle();

        final container = ProviderScope.containerOf(
          tester.element(find.byType(Navigator).first),
          listen: false,
        );
        expect(find.text('Decided 2 entries'), findsOneWidget);
        expect(reportedOnBell(container), reported);
      });
    }

    ProviderContainer containerOf(WidgetTester tester) =>
        ProviderScope.containerOf(
          tester.element(find.byType(Navigator).first),
          listen: false,
        );

    const takenSentence =
        'Neon Meridian: a.flac: destination already exists in the library';
    const taken = WaxDeckApiException(
      code: 'conflict',
      message: 'a.flac: destination already exists in the library',
      statusCode: 409,
    );

    for (final (how, width, move, reported)
        in <(String, double, String, List<String>)>[
          (
            'is on the bell with the pane moved on beside the queue',
            1600,
            WaxRoute.reviewEntry('rv-2'),
            <String>[takenSentence],
          ),
          (
            'is on the bell once the queue was left',
            1600,
            WaxRoute.radio,
            <String>[takenSentence],
          ),
          (
            'is on the bell once its own page was left for the list',
            700,
            WaxRoute.review,
            <String>[takenSentence],
          ),
        ]) {
      testWidgets('a refused decision made with the button $how', (
        tester,
      ) async {
        final repo = signedIn();
        _seedThree(repo);
        final router = await openInApp(tester, repo, 'rv-1');
        tester.view.physicalSize = Size(width, 1000);
        await tester.pumpAndSettle();
        expect(
          find.byType(ReviewEntryScreen),
          width == 700 ? findsOneWidget : findsNothing,
        );
        final gate = repo.decideReviewGate = Completer<void>();

        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        );
        await tester.pump();
        router.go(move);
        await tester.pump(const Duration(seconds: 1));
        gate.completeError(taken);
        await tester.pumpAndSettle();

        expect(find.text(takenSentence), findsOneWidget);
        expect(reportedOnBell(containerOf(tester)), reported);
      });
    }

    const busy = WaxDeckApiException(
      code: 'catalog-busy',
      message: 'a conflicting catalog job is already running',
      statusCode: 409,
    );
    const busySentence =
        "Neon Meridian: Another job is holding the library's files. Try again "
        'shortly.';

    /// Skips [entryId] on a page of its own, on a phone, and goes back to
    /// the list before the server answers.
    Future<Completer<void>> skipAndLeave(
      WidgetTester tester,
      FakeRepository repo,
      GoRouter router,
      String entryId,
    ) async {
      router.go(WaxRoute.reviewEntry(entryId));
      await tester.pumpAndSettle();
      final gate = repo.decideReviewGate = Completer<void>();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewSkip));
      await tester.pump();
      router.go(WaxRoute.review);
      await tester.pump(const Duration(seconds: 1));
      expect(find.byType(ReviewEntryScreen), findsNothing);
      return gate;
    }

    testWidgets('refused decisions on two entries are two rows, and deciding '
        'an entry at last takes its own off the bell', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');
      tester.view.physicalSize = const Size(700, 1000);
      await tester.pumpAndSettle();
      final container = containerOf(tester);
      for (final entry in ['rv-1', 'rv-2']) {
        (await skipAndLeave(tester, repo, router, entry)).completeError(taken);
        await tester.pumpAndSettle();
      }
      List<String> leads() => [
        for (final row in container.read(notificationsViewProvider).rows)
          row.location,
      ];
      expect(leads(), [
        WaxRoute.reviewEntry('rv-2'),
        WaxRoute.reviewEntry('rv-1'),
      ]);

      repo.decideReviewGate = null;
      router.go(WaxRoute.reviewEntry('rv-1'));
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewSkip));
      await tester.pumpAndSettle();
      expect(leads(), [WaxRoute.reviewEntry('rv-2')]);
    });

    testWidgets('a revert that lands takes an earlier refusal of it off the '
        'bell', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      repo.reviewEntries[0] = testReviewEntry(
        'rv-1',
        status: 'applied',
        revertible: true,
      );
      repo.reviewEntryDetails.remove('rv-1');
      await openInApp(tester, repo, 'rv-1');
      messengerOf(tester).report(
        takenSentence,
        about: NotificationKind.reviewQueue,
        location: WaxRoute.reviewEntry('rv-1'),
        channel: ShellChannel.review,
        subject: 'rv-1',
      );
      await tester.pumpAndSettle();
      expect(reportedOnBell(containerOf(tester)), [takenSentence]);

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewRevert));
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(reportedOnBell(containerOf(tester)), isEmpty);
    });

    testWidgets('deciding an entry among others takes its refusal off the '
        'bell', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');
      tester.view.physicalSize = const Size(700, 1000);
      await tester.pumpAndSettle();
      (await skipAndLeave(tester, repo, router, 'rv-1')).completeError(taken);
      await tester.pumpAndSettle();
      expect(reportedOnBell(containerOf(tester)), [takenSentence]);

      repo.decideReviewGate = null;
      await tester.longPress(_row('rv-1'));
      await tester.pumpAndSettle();
      await tester.tap(_row('rv-2'));
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
      await tester.pumpAndSettle();
      expect(find.text('Decided 2 entries'), findsOneWidget);
      expect(reportedOnBell(containerOf(tester)), isEmpty);
    });

    testWidgets('a busy library met once the entry was left offers to open '
        'it, as nothing is left there to send again', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');
      tester.view.physicalSize = const Size(700, 1000);
      await tester.pumpAndSettle();
      final gate = await skipAndLeave(tester, repo, router, 'rv-1');
      gate.completeError(busy);
      await tester.pumpAndSettle();
      expect(find.text(busySentence), findsOneWidget);
      expect(find.text('Retry'), findsNothing);

      await tester.tap(find.text('Open'));
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.reviewEntry('rv-1'));
      expect(find.byType(ReviewEntryScreen), findsOneWidget);
      // Open leads where its row does, and reads it as pressing that does.
      expect(containerOf(tester).read(unseenNotificationsProvider), 0);
    });

    testWidgets('a Retry pressed once its entry was left opens the entry', (
      tester,
    ) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');
      tester.view.physicalSize = const Size(700, 1000);
      await tester.pumpAndSettle();
      final sent = repo.decideReviewCalls.length;
      repo.reviewError = busy;
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls, hasLength(sent + 1));
      router.go(WaxRoute.review);
      await tester.pumpAndSettle();
      expect(find.byType(ReviewEntryScreen), findsNothing);

      await tester.tap(find.text('Retry'));
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls, hasLength(sent + 1));
      expect(location(router), WaxRoute.reviewEntry('rv-1'));
    });

    testWidgets('a bulk that met a busy library once the queue was left '
        'offers to open the queue', (tester) async {
      final repo = _HeldDecisions(
        sessionState: const SessionState(authenticated: true, user: _admin),
      );
      _seedThree(repo);
      repo.bulkOutcomes['rv-2'] = const ReviewBulkOutcome(
        entryId: 'rv-2',
        ok: false,
        code: 'catalog-busy',
        error: 'a conflicting catalog job is already running',
      );
      final router = await openInApp(tester, repo, 'rv-3');
      router.go(WaxRoute.review);
      await tester.pumpAndSettle();
      await tester.longPress(_row('rv-1'));
      await tester.pumpAndSettle();
      await tester.tap(_row('rv-2'));
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
      await tester.pump();
      // In place of the queue in its own tab, where a move to another tab
      // would keep it to retry from.
      router.go(WaxRoute.notifications);
      await tester.pumpAndSettle();
      repo.release.complete();
      await tester.pumpAndSettle();

      // Behind what took, which is said first.
      await outlast(tester);
      await tester.tap(find.text('Open'));
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.review);
    });

    for (final (how, move) in <(String, String)>[
      ('the pane moved on beside the queue', WaxRoute.reviewEntry('rv-2')),
      ('the queue left', WaxRoute.radio),
    ]) {
      testWidgets('a search again that is refused is on the bell, $how', (
        tester,
      ) async {
        final repo = signedIn();
        _seedThree(repo);
        repo.reviewEntryDetails['rv-1'] = ReviewEntryDetail(
          id: 'rv-1',
          kind: 'import',
          status: 'pending',
          mediaType: MediaType.music,
          origin: 'acquisition',
          trackCount: 1,
          createdAt: DateTime.utc(2026, 7, 1),
          identifyFailure: 'exhausted',
        );
        final router = await openInApp(tester, repo, 'rv-1');
        final gate = repo.reidentifyGate = Completer<void>();

        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyRetry),
        );
        await tester.pump();
        router.go(move);
        await tester.pump(const Duration(seconds: 1));
        gate.completeError(
          const WaxDeckApiException(code: 'rate-limited', message: 'slow down'),
        );
        await tester.pumpAndSettle();

        const said = 'Too many attempts. Wait a moment and try again.';
        expect(find.text(said), findsOneWidget);
        expect(reportedOnBell(containerOf(tester)), [
          '$said\nUntitled: Search again',
        ]);
      });
    }

    testWidgets('a decision that lands once the visitor went to another tab '
        'leaves them there, and back does not return to the decided entry', (
      tester,
    ) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');
      final gate = repo.decideReviewGate = Completer<void>();

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pump();
      router.go(WaxRoute.home);
      await tester.pumpAndSettle();
      gate.complete();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(repo.decideReviewCalls.single.entryId, 'rv-1');
      expect(location(router), WaxRoute.home);
      expect(find.text('Decided 1 entry'), findsOneWidget);
      final history = ProviderScope.containerOf(
        tester.element(find.byType(Navigator).first),
        listen: false,
      ).read(waxHistoryProvider)!;
      expect(history.isBehind(WaxRoute.reviewEntry('rv-1')), isFalse);
    });

    WaxHistory historyOf(WidgetTester tester) => ProviderScope.containerOf(
      tester.element(find.byType(Navigator).first),
      listen: false,
    ).read(waxHistoryProvider)!;

    Future<void> aFewFrames(WidgetTester tester) async {
      for (var i = 0; i < 5; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }
    }

    testWidgets('a decision that lands once the visitor went elsewhere in '
        'the branch is not somewhere back returns to', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');
      final gate = repo.decideReviewGate = Completer<void>();

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await aFewFrames(tester);
      router.go(WaxRoute.tasks);
      await tester.pumpAndSettle();
      expect(find.byType(ReviewScreen, skipOffstage: false), findsNothing);
      gate.complete();
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.tasks);

      historyOf(tester).back();
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.home);
    });

    testWidgets('a key decision that lands once the window narrowed to one '
        'pane leaves the decided entry, and back does not return to it', (
      tester,
    ) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');
      final gate = repo.decideReviewGate = Completer<void>();

      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await aFewFrames(tester);
      expect(repo.decideReviewCalls.single.entryId, 'rv-1');
      tester.view.physicalSize = const Size(700, 1000);
      await aFewFrames(tester);
      expect(find.byType(ReviewEntryScreen), findsOneWidget);
      gate.complete();
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.review);
      expect(find.byType(ReviewEntryView), findsNothing);

      historyOf(tester).back();
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.home);
    });

    testWidgets('a bulk decision that lands once the window narrowed to one '
        'pane leaves the open entry it took', (tester) async {
      final repo = _HeldDecisions(
        sessionState: const SessionState(authenticated: true, user: _admin),
      );
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');

      await tester.longPress(_row('rv-1'));
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
      await aFewFrames(tester);
      expect(repo.decideBulkCalls.single.entryIds, ['rv-1']);
      tester.view.physicalSize = const Size(700, 1000);
      await aFewFrames(tester);
      expect(find.byType(ReviewEntryScreen), findsOneWidget);
      repo.release.complete();
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.review);

      historyOf(tester).back();
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.home);
    });

    testWidgets("draw the confirmation clear of the next entry's decision "
        'bar', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      repo.reviewEntryDetails['rv-2'] = _matchable(
        'rv-2',
        title: 'Second Album',
      );
      final router = await openInApp(tester, repo, 'rv-1');

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      expect(find.text('Decided 1 entry'), findsOneWidget);
      expect(
        messageBar(tester, 'Decided 1 entry').overlaps(decisionBar(tester)),
        isFalse,
      );

      // At the button's centre, as a mouse would, the confirmation up.
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.map((c) => c.entryId), ['rv-1', 'rv-2']);
      expect(location(router), WaxRoute.reviewEntry('rv-3'));
    });

    testWidgets('draw the confirmation at a readable width beside a panel '
        'over the entry', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      await openInApp(tester, repo, 'rv-1');
      tester.view.physicalSize = const Size(1024, 1000);
      ProviderScope.containerOf(tester.element(find.byType(ReviewSurface)))
          .read(sidePanelProvider.notifier)
          .toggle(WaxPanel.queue);
      await tester.pumpAndSettle();
      expect(find.byType(ReviewEntryView), findsOneWidget);
      ProviderScope.containerOf(tester.element(find.byType(ReviewSurface)))
          .read(shellMessengerProvider)
          .answer('Decided 1 entry');
      await tester.pumpAndSettle();

      final bar = messageBar(tester, 'Decided 1 entry');
      expect(bar.right, lessThan(tester.getRect(find.byType(QueuePanel)).left));
      expect(bar.width, greaterThan(250));
    });

    testWidgets('leave the buttons under a confirmation drawn clear of them '
        'to a screen reader exploring by touch', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      repo.reviewEntryDetails['rv-2'] = _matchable(
        'rv-2',
        title: 'Second Album',
      );
      await openInApp(tester, repo, 'rv-1');
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      final bar = messageBar(tester, 'Decided 1 entry');
      expect(bar.bottom, lessThanOrEqualTo(decisionBar(tester).top));

      // The message is its bar to a screen reader, and nothing below it.
      final message = tester.getSemantics(find.text('Decided 1 entry'));
      expect(semanticsRectOnScreen(message), bar);
      // So a finger on a button under the lift lands on the button.
      final approve = find.bySemanticsIdentifier(SemanticsIds.reviewApprove);
      expect(
        touchExploredAt(tester, tester.getCenter(approve))?.id,
        tester.getSemantics(approve).id,
      );
    });

    testWidgets('undo from the confirmation drawn clear of the pane', (
      tester,
    ) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      expect(
        messageBar(tester, 'Decided 1 entry').overlaps(decisionBar(tester)),
        isFalse,
      );

      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();

      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      expect(
        find.text('"Neon Meridian" is back in the queue.'),
        findsOneWidget,
      );
    });

    testWidgets('draw the confirmation clear of a decision bar the bulk bar '
        'holds up', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      await openInApp(tester, repo, 'rv-1');
      await tester.longPress(_row('rv-3'));
      await tester.pumpAndSettle();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip),
        findsOneWidget,
      );

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();

      expect(find.text('Decided 1 entry'), findsOneWidget);
      expect(
        messageBar(tester, 'Decided 1 entry').overlaps(decisionBar(tester)),
        isFalse,
      );
    });

    testWidgets('draw the confirmation over the pane it was decided in, off '
        'the list, wherever the seam is', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      repo.reviewEntryDetails['rv-2'] = _matchable(
        'rv-2',
        title: 'Second Album',
      );
      await openInApp(tester, repo, 'rv-1');
      Rect pane() =>
          tester.getRect(find.bySemanticsIdentifier(SemanticsIds.reviewPane));

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      final bar = messageBar(tester, 'Decided 1 entry');
      expect(bar.left, greaterThanOrEqualTo(pane().left));
      expect(bar.bottom, lessThanOrEqualTo(decisionBar(tester).top));

      // The list dragged wider takes room the confirmation rested in.
      final was = pane().left;
      final gesture = await tester.startGesture(
        tester.getCenter(find.byType(WaxSplitter)),
      );
      await gesture.moveBy(const Offset(60, 0));
      await tester.pump();
      await gesture.moveBy(const Offset(100, 0));
      await tester.pump();
      expect(pane().left, greaterThan(bar.left));
      expect(
        messageBar(tester, 'Decided 1 entry').left,
        greaterThanOrEqualTo(pane().left),
      );
      await gesture.up();
      await tester.pumpAndSettle();
      expect(pane().left, greaterThan(was));
    });

    testWidgets('with no entry open, lift a bulk confirmation above the bulk '
        'bar of the next selection', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      tester.view.physicalSize = const Size(1600, 1000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final container = appContainer(repo: repo);
      await pumpWholeApp(tester, container: container);
      container.read(routerProvider).go(WaxRoute.review);
      await tester.pumpAndSettle();
      final bulkBar = find.byWidgetPredicate(
        (widget) => widget.runtimeType.toString() == '_BulkBar',
      );

      await tester.longPress(_row('rv-1'));
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
      await tester.pumpAndSettle();
      // The decision ends the selection, and its bar with it.
      expect(find.text('Decided 1 entry'), findsOneWidget);
      expect(bulkBar, findsNothing);

      await tester.longPress(_row('rv-2'));
      await tester.pumpAndSettle();
      expect(
        messageBar(tester, 'Decided 1 entry').bottom,
        lessThanOrEqualTo(tester.getRect(bulkBar).top),
      );
    });

    testWidgets('draw a message where it always rests once the entry '
        'closes', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');
      router.go(WaxRoute.review);
      await tester.pumpAndSettle();
      messengerOf(tester).answer('Scan started');
      await tester.pumpAndSettle();
      final resting = restsAbove(tester, 'Scan started');
      await outlast(tester);

      router.go(WaxRoute.reviewEntry('rv-1'));
      await tester.pumpAndSettle();
      messengerOf(tester).answer('Link copied');
      await tester.pumpAndSettle();
      expect(restsAbove(tester, 'Link copied'), greaterThan(resting));
      await outlast(tester);

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewPaneClose),
      );
      await tester.pumpAndSettle();
      expect(find.bySemanticsIdentifier(SemanticsIds.reviewPane), findsNothing);
      messengerOf(tester).answer('Saved');
      await tester.pumpAndSettle();
      expect(restsAbove(tester, 'Saved'), resting);
    });

    testWidgets('draw a message where it always rests while the pane is on '
        'a hidden tab', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');
      router.go(WaxRoute.review);
      await tester.pumpAndSettle();
      messengerOf(tester).answer('Scan started');
      await tester.pumpAndSettle();
      final resting = restsAbove(tester, 'Scan started');
      await outlast(tester);

      router.go(WaxRoute.reviewEntry('rv-1'));
      await tester.pumpAndSettle();
      router.go(WaxRoute.home);
      await tester.pumpAndSettle();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewPane),
        findsNothing,
        reason: 'the pane is mounted, on a tab out of sight',
      );
      messengerOf(tester).answer('Saved');
      await tester.pumpAndSettle();
      expect(restsAbove(tester, 'Saved'), resting);
    });

    _DetailHeld heldDetails() => _DetailHeld(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );

    Future<void> frames(WidgetTester tester, int count) async {
      for (var i = 0; i < count; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }
    }

    testWidgets('lift a message drawn between entries above the next '
        "entry's buttons once they are drawn", (tester) async {
      final repo = heldDetails();
      _seedThree(repo);
      await openInApp(tester, repo, 'rv-1');
      final detail = repo.detailGates['rv-2'] = Completer<void>();
      await tester.tap(_row('rv-2'));
      await frames(tester, 2);
      expect(paneEntry(tester), 'rv-2');
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        findsNothing,
        reason: 'the pane draws its skeleton',
      );

      messengerOf(tester).answer('Link copied');
      await frames(tester, 6);
      final up = tester.state(find.byType(WaxMessageBar));
      detail.complete();
      // The same bar moved, its entrance not played again.
      for (var i = 0; i < 6; i++) {
        await tester.pump(const Duration(milliseconds: 16));
        expect(tester.state(find.byType(WaxMessageBar)), same(up));
        expect(
          tester
              .widget<WaxMessageBar>(find.byType(WaxMessageBar))
              .animation!
              .value,
          1,
        );
      }
      await tester.pumpAndSettle();

      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        findsOneWidget,
      );
      expect(
        messageBar(tester, 'Link copied').bottom,
        lessThanOrEqualTo(decisionBar(tester).top),
      );
    });

    testWidgets('take a message moved up for a bar off when its time is '
        'out, not later', (tester) async {
      final repo = heldDetails();
      _seedThree(repo);
      await openInApp(tester, repo, 'rv-1');
      final detail = repo.detailGates['rv-2'] = Completer<void>();
      await tester.tap(_row('rv-2'));
      await frames(tester, 2);

      messengerOf(tester).answer('Link copied');
      await tester.pump();
      await frames(tester, 30);
      final before = messageBar(tester, 'Link copied');
      detail.complete();
      await frames(tester, 6);
      expect(
        messageBar(tester, 'Link copied').bottom,
        lessThan(before.bottom),
        reason: 'moved up for the bar under it',
      );

      // Up about 3.6 s, then about 5 s: a bar that started its time again
      // at the move would still be up.
      await tester.pump(const Duration(milliseconds: 1800));
      expect(find.text('Link copied'), findsOneWidget);
      await tester.pump(const Duration(milliseconds: 1400));
      await tester.pumpAndSettle();
      expect(find.text('Link copied'), findsNothing);
    });

    testWidgets('rest the confirmation of the last entry decided where a '
        'message always rests once the pane has closed', (tester) async {
      final repo = signedIn()
        ..reviewEntries = [testReviewEntry('rv-1')]
        ..reviewEntryDetails['rv-1'] = _matchable('rv-1');
      final router = await openInApp(tester, repo, 'rv-1');

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();

      expect(location(router), WaxRoute.review);
      expect(find.bySemanticsIdentifier(SemanticsIds.reviewPane), findsNothing);
      expect(find.text('Decided 1 entry'), findsOneWidget);
      expect(restsAbove(tester, 'Decided 1 entry'), 10);
    });

    testWidgets('rest a message drawn clear of the pane where a message '
        'always rests once the screen is left', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');
      messengerOf(tester).answer('Link copied');
      await tester.pumpAndSettle();
      expect(restsAbove(tester, 'Link copied'), greaterThan(10));

      router.go(WaxRoute.home);
      await tester.pumpAndSettle();

      expect(find.text('Link copied'), findsOneWidget);
      expect(restsAbove(tester, 'Link copied'), 10);
    });

    testWidgets('move a message drawn clear of the pane nowhere while the '
        'pane goes on to the next entry', (tester) async {
      final repo = heldDetails();
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');
      final detail = repo.detailGates['rv-2'] = Completer<void>();

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await frames(tester, 10);
      expect(paneEntry(tester), 'rv-2');
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        findsNothing,
        reason: 'the pane draws its skeleton',
      );
      final placed = messageBar(tester, 'Decided 1 entry');

      final drawn = <Rect>[];
      detail.complete();
      for (var i = 0; i < 10; i++) {
        await tester.pump(const Duration(milliseconds: 50));
        drawn.add(messageBar(tester, 'Decided 1 entry'));
      }

      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        findsOneWidget,
      );
      expect(drawn, everyElement(placed));
      expect(placed.bottom, lessThanOrEqualTo(decisionBar(tester).top));
    });

    testWidgets("keep a decision's warning on screen past the next "
        'decision', (tester) async {
      // The whole app, for the shell's bar: a run of confirmations may
      // replace one another there, and a warning must not go with them.
      const tags = 'a.flac: the tags could not be written';
      const warning = 'Neon Meridian: $tags';
      final repo = _Warns(
        sessionState: const SessionState(authenticated: true, user: _admin),
      );
      _seedThree(repo);
      repo.reviewEntryDetails['rv-2'] = _matchable(
        'rv-2',
        title: 'Second Album',
      );
      repo.warnings['rv-1'] = [tags];
      final router = await openInApp(tester, repo, 'rv-1');

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      // The confirmation and its undo first, the warning behind them.
      expect(find.text('Decided 1 entry'), findsOneWidget);
      expect(find.text('Undo'), findsOneWidget);
      expect(find.text(warning), findsNothing);
      // The next entry, decided at its button while the first
      // confirmation is up.
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.map((c) => c.entryId), ['rv-1', 'rv-2']);

      // Its turn comes once the newest confirmation has had its time, and
      // it gets the whole of its own.
      await tester.pump(const Duration(seconds: 5));
      await tester.pumpAndSettle();
      expect(find.text(warning), findsOneWidget);
      await tester.pump(const Duration(seconds: 3));
      expect(find.text(warning), findsOneWidget);
    });

    testWidgets("draw the next decision's confirmation at once over the "
        "last one's warning, which comes back after it", (tester) async {
      const tags = 'a.flac: the tags could not be written';
      const warning = 'Neon Meridian: $tags';
      final repo = _Warns(
        sessionState: const SessionState(authenticated: true, user: _admin),
      );
      _seedThree(repo);
      repo.reviewEntryDetails['rv-2'] = _matchable(
        'rv-2',
        title: 'Second Album',
      );
      repo.warnings['rv-1'] = [tags];
      final router = await openInApp(tester, repo, 'rv-1');
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      await outlast(tester);
      expect(find.text(warning), findsOneWidget);
      expect(location(router), WaxRoute.reviewEntry('rv-2'));

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.map((c) => c.entryId), ['rv-1', 'rv-2']);
      expect(find.text('Decided 1 entry'), findsOneWidget);
      expect(find.text('Undo'), findsOneWidget);
      expect(find.text(warning), findsNothing);

      await outlast(tester);
      expect(find.text(warning), findsOneWidget);
    });

    for (final viaKey in [false, true]) {
      testWidgets("draw a refusal at once over an earlier decision's warning, "
          'which comes back after it (${viaKey ? 'a' : 'Approve'})', (
        tester,
      ) async {
        const added =
            'lantern-one.mp3: already in the library; nothing was '
            'added';
        const warning = 'Neon Meridian: $added';
        const taken = 'a.flac: destination already exists in the library';
        const refusal = 'Second Album: $taken';
        final repo = _Warns(
          sessionState: const SessionState(authenticated: true, user: _admin),
        );
        _seedThree(repo);
        repo.reviewEntryDetails['rv-2'] = _matchable(
          'rv-2',
          title: 'Second Album',
        );
        repo.warnings['rv-1'] = [added];
        final router = await openInApp(tester, repo, 'rv-1');
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        );
        await tester.pumpAndSettle();
        expect(location(router), WaxRoute.reviewEntry('rv-2'));
        // The confirmation has had its time: the warning is on the bar.
        await outlast(tester);
        expect(find.text(warning), findsOneWidget);

        repo.reviewError = const WaxDeckApiException(
          code: 'conflict',
          message: taken,
          statusCode: 409,
        );
        if (viaKey) {
          await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
        } else {
          await tester.tap(
            find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
          );
        }
        await tester.pumpAndSettle();
        expect(repo.decideReviewCalls.last.entryId, 'rv-2');
        expect(find.text(refusal), findsOneWidget);
        expect(find.text(warning), findsNothing);

        // A warning is what a person must read: it comes back whole.
        await outlast(tester);
        await outlast(tester);
        expect(find.text(refusal), findsNothing);
        expect(find.text(warning), findsOneWidget);
      });
    }

    for (final viaKey in [false, true]) {
      testWidgets("draw a refusal at once over an earlier decision's "
          'confirmation, which goes for good with its Undo '
          '(${viaKey ? 'a' : 'Approve'})', (tester) async {
        const taken = 'a.flac: destination already exists in the library';
        const refusal = 'Second Album: $taken';
        final repo = signedIn();
        _seedThree(repo);
        repo.reviewEntryDetails['rv-2'] = _matchable(
          'rv-2',
          title: 'Second Album',
        );
        final router = await openInApp(tester, repo, 'rv-1');
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        );
        await tester.pumpAndSettle();
        expect(location(router), WaxRoute.reviewEntry('rv-2'));
        expect(find.text('Decided 1 entry'), findsOneWidget);
        expect(find.text('Undo'), findsOneWidget);

        repo.reviewError = const WaxDeckApiException(
          code: 'conflict',
          message: taken,
          statusCode: 409,
        );
        if (viaKey) {
          await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
        } else {
          await tester.tap(
            find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
          );
        }
        await tester.pumpAndSettle();
        expect(repo.decideReviewCalls.last.entryId, 'rv-2');
        expect(find.text(refusal), findsOneWidget);
        expect(find.text('Decided 1 entry'), findsNothing);
        expect(find.text('Undo'), findsNothing);

        // A confirmation names no entry: its Undo drawn again would read
        // as the latest press's.
        await outlast(tester);
        await outlast(tester);
        expect(find.text(refusal), findsNothing);
        expect(find.text('Decided 1 entry'), findsNothing);
        expect(find.text('Undo'), findsNothing);

        // The decided entry's own bar still takes it back.
        repo
          ..reviewError = null
          ..reviewEntryDetails.remove('rv-1');
        router.go(WaxRoute.reviewEntry('rv-1'));
        await tester.pumpAndSettle();
        expect(
          find.bySemanticsIdentifier(SemanticsIds.reviewRevert),
          findsOneWidget,
        );
      });
    }

    /// The whole app on the entry's page of its own: too narrow to hold
    /// the queue beside it, and wide enough for the sidebar, so no tab bar
    /// stands under a message.
    Future<GoRouter> openOnePane(
      WidgetTester tester,
      FakeRepository repo,
      String entryId,
    ) async {
      tester.view.physicalSize = const Size(900, 1000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final container = appContainer(repo: repo);
      await pumpWholeApp(tester, container: container);
      final router = container.read(routerProvider)
        ..go(WaxRoute.reviewEntry(entryId));
      await tester.pumpAndSettle();
      expect(find.byType(ReviewEntryScreen), findsOneWidget);
      return router;
    }

    testWidgets("draw a one-pane decision's confirmation where it always "
        'rests, and undo it from there', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openOnePane(tester, repo, 'rv-1');
      // Where a message rests on the queue, which has no bar to clear.
      router.go(WaxRoute.review);
      await tester.pumpAndSettle();
      messengerOf(tester).answer('Scan started');
      await tester.pumpAndSettle();
      final resting = restsAbove(tester, 'Scan started');
      expect(resting, 10);
      await outlast(tester);
      router.go(WaxRoute.reviewEntry('rv-1'));
      await tester.pumpAndSettle();

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();

      expect(location(router), WaxRoute.review);
      expect(find.byType(ReviewEntryScreen), findsNothing);
      expect(find.text('Decided 1 entry'), findsOneWidget);
      expect(restsAbove(tester, 'Decided 1 entry'), resting);
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(
        find.text('"Neon Meridian" is back in the queue.'),
        findsOneWidget,
      );
    });

    testWidgets("draw a one-pane page's refusal above its decision bar", (
      tester,
    ) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openOnePane(tester, repo, 'rv-1');
      repo.reviewError = const WaxDeckApiException(
        code: 'conflict',
        message: 'a.flac: destination already exists in the library',
        statusCode: 409,
      );

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();

      expect(location(router), WaxRoute.reviewEntry('rv-1'));
      const refusal =
          'Neon Meridian: a.flac: destination already exists in the library';
      expect(find.text(refusal), findsOneWidget);
      expect(
        messageBar(tester, refusal).bottom,
        lessThanOrEqualTo(decisionBar(tester).top),
      );
    });

    testWidgets('keep a newer decision on screen past an undo that lands '
        'after it', (tester) async {
      final repo = _Revertible()
        ..sessionState = const SessionState(authenticated: true, user: _admin);
      _seedThree(repo);
      repo.reviewEntryDetails['rv-2'] = _matchable(
        'rv-2',
        title: 'Second Album',
      );
      final router = await openInApp(tester, repo, 'rv-1');
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.reviewEntry('rv-2'));

      // The undo's revert is out while the next decision is made.
      final revert = repo.revertGate = Completer<void>();
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.map((c) => c.entryId), ['rv-1', 'rv-2']);
      expect(find.text('Decided 1 entry'), findsOneWidget);

      revert.complete();
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, ['rv-1']);
      // The newer confirmation and its undo are still the bar.
      expect(find.text('Decided 1 entry'), findsOneWidget);
      expect(find.text('Undo'), findsOneWidget);
      const undone = '"Neon Meridian" is back in the queue.';
      expect(find.text(undone), findsNothing);

      // Said after it, by the name of the entry it is of.
      await outlast(tester);
      expect(find.text(undone), findsOneWidget);
    });

    testWidgets('draw a newer decision at once over what an undo came to, '
        'which comes back after it', (tester) async {
      const undone = '"Neon Meridian" is back in the queue.';
      final repo = signedIn();
      _seedThree(repo);
      await openInApp(tester, repo, 'rv-1');
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewSkip));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(find.text(undone), findsOneWidget);

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewSkip));
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.last.entryId, 'rv-2');
      expect(find.text('Decided 1 entry'), findsOneWidget);
      expect(find.text(undone), findsNothing);

      await outlast(tester);
      expect(find.text(undone), findsOneWidget);
    });

    testWidgets("answer a key's refusal at once in place of a confirmation, "
        'which does not come back', (tester) async {
      final repo = signedIn()
        ..reviewEntries = [
          testReviewEntry('rv-1'),
          testReviewEntry('rv-2', title: 'Second Album'),
        ];
      final router = await openInApp(tester, repo, 'rv-2');
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewSkip));
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.entryId, 'rv-2');
      router.go(WaxRoute.review);
      await tester.pumpAndSettle();
      expect(find.text('Decided 1 entry'), findsOneWidget);

      // rv-1 has no candidate, which `a` says rather than sends.
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls, hasLength(1));
      expect(find.textContaining('No candidate to approve'), findsOneWidget);
      expect(find.text('Decided 1 entry'), findsNothing);

      await outlast(tester);
      await outlast(tester);
      expect(find.textContaining('No candidate to approve'), findsNothing);
      expect(find.text('Decided 1 entry'), findsNothing);
      await outlast(tester);
      expect(find.text('Decided 1 entry'), findsNothing);
    });

    testWidgets("let a key's newer refusal replace an older one and the "
        'confirmation for good', (tester) async {
      final repo = signedIn()
        ..reviewEntries = [
          testReviewEntry('rv-1'),
          testReviewEntry(
            'rv-2',
            title: 'Second Album',
            origin: 'upload',
            mediaType: MediaType.audiobook,
          ),
          testReviewEntry('rv-3', title: 'Third Album'),
        ];
      final router = await openInApp(tester, repo, 'rv-1');
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewSkip));
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.entryId, 'rv-1');
      router.go(WaxRoute.review);
      await tester.pumpAndSettle();
      expect(find.text('Decided 1 entry'), findsOneWidget);

      // Down the rows from the one the pane moved to, `a` on each: an
      // audiobook, then no candidate.
      final audiobook = find.textContaining('An audiobook cannot');
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.pumpAndSettle();
      expect(audiobook, findsOneWidget);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls, hasLength(1));
      expect(find.textContaining('No candidate to approve'), findsOneWidget);
      expect(audiobook, findsNothing);
      expect(find.text('Decided 1 entry'), findsNothing);

      await outlast(tester);
      await outlast(tester);
      expect(find.textContaining('No candidate to approve'), findsNothing);
      expect(find.text('Decided 1 entry'), findsNothing);
      expect(audiobook, findsNothing);
      await outlast(tester);
      expect(audiobook, findsNothing);
      expect(find.text('Decided 1 entry'), findsNothing);
    });

    /// The whole app at a desktop window on the queue alone, over three
    /// pending entries with no candidate.
    Future<FakeRepository> queueInApp(WidgetTester tester) async {
      final repo = signedIn()
        ..reviewEntries = [
          testReviewEntry('rv-1'),
          testReviewEntry('rv-2', title: 'Second Album'),
          testReviewEntry('rv-3', title: 'Third Album'),
        ];
      tester.view.physicalSize = const Size(1600, 1000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final container = appContainer(repo: repo);
      await pumpWholeApp(tester, container: container);
      container.read(routerProvider).go(WaxRoute.review);
      await tester.pumpAndSettle();
      return repo;
    }

    Future<void> press(WidgetTester tester, LogicalKeyboardKey key) async {
      await tester.sendKeyEvent(key);
      await tester.pumpAndSettle();
    }

    /// Two outlasts with nothing on the bar: no older message comes back.
    Future<void> nothingComesBack(WidgetTester tester) async {
      for (var i = 0; i < 2; i++) {
        await outlast(tester);
        expect(find.text('Decided 1 entry'), findsNothing);
        expect(find.textContaining('No candidate to approve'), findsNothing);
      }
    }

    testWidgets("draw a key's confirmation at once over the refusal before "
        'it, and bring neither that nor the confirmation before back', (
      tester,
    ) async {
      final repo = await queueInApp(tester);
      await press(tester, LogicalKeyboardKey.keyJ);
      await press(tester, LogicalKeyboardKey.keyS);
      expect(repo.decideReviewCalls.single.entryId, 'rv-1');
      expect(find.text('Decided 1 entry'), findsOneWidget);

      await press(tester, LogicalKeyboardKey.keyJ);
      await press(tester, LogicalKeyboardKey.keyA);
      expect(repo.decideReviewCalls, hasLength(1));
      expect(find.textContaining('No candidate to approve'), findsOneWidget);
      expect(find.text('Decided 1 entry'), findsNothing);

      await press(tester, LogicalKeyboardKey.keyS);
      expect(repo.decideReviewCalls, hasLength(2));
      expect(find.text('Decided 1 entry'), findsOneWidget);
      expect(find.text('Undo'), findsOneWidget);
      expect(find.textContaining('No candidate to approve'), findsNothing);

      await nothingComesBack(tester);
    });

    testWidgets("draw a key's confirmation at once over the refusal drawn "
        'over what an undo came to, and bring that alone back', (tester) async {
      const undone = '"Neon Meridian" is back in the queue.';
      final repo = await queueInApp(tester);
      await press(tester, LogicalKeyboardKey.keyJ);
      await press(tester, LogicalKeyboardKey.keyS);
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(find.text(undone), findsOneWidget);

      await press(tester, LogicalKeyboardKey.keyA);
      expect(repo.decideReviewCalls, hasLength(1));
      expect(find.textContaining('No candidate to approve'), findsOneWidget);
      expect(find.text(undone), findsNothing);

      await press(tester, LogicalKeyboardKey.keyS);
      expect(repo.decideReviewCalls, hasLength(2));
      expect(find.text('Decided 1 entry'), findsOneWidget);
      expect(find.textContaining('No candidate to approve'), findsNothing);

      await outlast(tester);
      expect(find.text(undone), findsOneWidget);
      await nothingComesBack(tester);
      expect(find.text(undone), findsNothing);
    });

    testWidgets('report the open row current, and in select mode each row '
        'ticked or not instead, a button with its identifier throughout', (
      tester,
    ) async {
      final repo = signedIn();
      _seedThree(repo);
      await openInApp(tester, repo, 'rv-1');
      SemanticsNode node(String id) => tester.getSemantics(_row(id));
      SemanticsFlags flags(String id) =>
          node(id).getSemanticsData().flagsCollection;
      final open = node('rv-1');
      expect(flags('rv-1').isSelected, Tristate.isTrue);
      expect(flags('rv-2').isSelected, Tristate.isFalse);
      expect(flags('rv-1').isButton, isTrue);
      expect(open.getSemanticsData().value, isEmpty);

      await tester.longPress(_row('rv-3'));
      await tester.pumpAndSettle();
      expect(find.text('1 selected'), findsOneWidget);
      expect(node('rv-3').getSemanticsData().value, 'Selected');
      expect(node('rv-1').getSemanticsData().value, 'Not selected');
      expect(flags('rv-1').isSelected, Tristate.none);
      for (final id in ['rv-1', 'rv-3']) {
        expect(flags(id).isButton, isTrue);
        expect(flags(id).isChecked, CheckedState.none);
      }
      // The same node, its identifier unchanged across the flip.
      expect(node('rv-1').id, open.id);
      expect(
        node('rv-1').getSemanticsData().identifier,
        SemanticsIds.reviewRow('rv-1'),
      );
    });

    testWidgets('undo from elsewhere without coming back', (tester) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      final undo = raisedMessage(tester)!.onAction!;

      router.go(WaxRoute.uploads);
      await tester.pumpAndSettle();
      undo();
      await tester.pumpAndSettle();

      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(location(router), WaxRoute.uploads);
    });

    testWidgets('stay put on an undo the server refuses, and say why', (
      tester,
    ) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final container = appContainer(repo: repo);
      final router = await openOnTable(tester, container, 'rv-1');
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      final raised = <String?>[];
      container.listen(
        shellMessagesProvider,
        (_, next) => raised.add(shellMessageText(next)),
      );

      repo.reviewError = const WaxDeckApiException(
        code: 'catalog-busy',
        message: 'a conflicting catalog job is already running',
        statusCode: 409,
      );
      await pressRaisedAction(tester);

      expect(repo.revertedReviewEntryIds, isEmpty);
      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      expect(raised, [
        'Taking it back...',
        "Neon Meridian: Undo: Another job is holding the library's files. "
            'Try again shortly.',
      ]);
    });

    testWidgets('keep the cursor on the open entry when an entry arrives '
        'above it', (tester) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final container = appContainer(repo: repo);
      await openOnTable(tester, container, 'rv-2');

      repo.reviewEntries = [
        testReviewEntry('rv-0', title: 'Just Arrived'),
        ...repo.reviewEntries,
      ];
      container.invalidate(reviewQueueProvider);
      await tester.pumpAndSettle();

      final colors = WaxColors.of(tester.element(_row('rv-2')));
      expect(surfaceOf(tester, 'rv-2'), colors.accentContainer);
      for (final id in ['rv-0', 'rv-1', 'rv-3']) {
        expect(surfaceOf(tester, id), colors.canvas, reason: id);
      }
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.entryId, 'rv-2');
    });

    testWidgets('open the next and the previous entry in place with j and k, '
        'one visit, the keys then deciding the entry shown', (tester) async {
      final repo = signedIn();
      _seedThree(repo);
      final router = await openInApp(tester, repo, 'rv-1');

      for (final (key, entry) in [
        (LogicalKeyboardKey.keyJ, 'rv-2'),
        (LogicalKeyboardKey.keyJ, 'rv-3'),
        (LogicalKeyboardKey.keyJ, 'rv-3'),
        (LogicalKeyboardKey.keyK, 'rv-2'),
        (LogicalKeyboardKey.arrowDown, 'rv-3'),
        (LogicalKeyboardKey.arrowUp, 'rv-2'),
      ]) {
        await tester.sendKeyEvent(key);
        await tester.pumpAndSettle();
        expect(location(router), WaxRoute.reviewEntry(entry));
        expect(paneEntry(tester), entry);
      }
      final colors = WaxColors.of(tester.element(_row('rv-2')));
      expect(surfaceOf(tester, 'rv-2'), colors.accentContainer);
      expect(surfaceOf(tester, 'rv-1'), colors.canvas);
      expect(surfaceOf(tester, 'rv-3'), colors.canvas);

      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.entryId, 'rv-2');
      expect(location(router), WaxRoute.reviewEntry('rv-3'));

      // Every move was in place: back leaves the queue in one step.
      historyOf(tester).back();
      await tester.pumpAndSettle();
      expect(location(router), WaxRoute.home);
    });

    testWidgets('open the row after the place of an open entry the list has '
        'dropped with j, and the row before it with k', (tester) async {
      for (final (key, entry) in [
        (LogicalKeyboardKey.keyJ, 'rv-3'),
        (LogicalKeyboardKey.keyK, 'rv-1'),
      ]) {
        final repo = FakeRepository();
        _seedThree(repo);
        final container = appContainer(repo: repo);
        final router = await openOnTable(tester, container, 'rv-2');
        // Taken by somebody else: the queue drops it, the pane keeps it.
        repo.reviewEntries = [
          for (final e in repo.reviewEntries)
            e.id == 'rv-2'
                ? testReviewEntry('rv-2', status: 'skipped', title: 'Second')
                : e,
        ];
        container.invalidate(reviewQueueProvider);
        await tester.pumpAndSettle();
        expect(_row('rv-2'), findsNothing);
        expect(paneEntry(tester), 'rv-2');

        await tester.sendKeyEvent(key);
        await tester.pumpAndSettle();
        expect(location(router), WaxRoute.reviewEntry(entry), reason: '$key');
      }
    });

    testWidgets('open the first row with j or k from an open entry the list '
        'never held', (tester) async {
      for (final key in [LogicalKeyboardKey.keyJ, LogicalKeyboardKey.keyK]) {
        final repo = FakeRepository();
        _seedThree(repo);
        repo.reviewEntries = [
          ...repo.reviewEntries,
          testReviewEntry('rv-9', status: 'applied', title: 'Linked'),
        ];
        final router = await openOnTable(
          tester,
          appContainer(repo: repo),
          'rv-9',
        );
        expect(_row('rv-9'), findsNothing);

        await tester.sendKeyEvent(key);
        await tester.pumpAndSettle();
        expect(location(router), WaxRoute.reviewEntry('rv-1'), reason: '$key');
      }
    });

    testWidgets('follow a key decision onto the entry the pane came back to '
        'while it was out', (tester) async {
      // The key decides rv-2 and is held. Meanwhile rv-1 is opened and
      // approved, which lands first and moves the pane back onto rv-2.
      final repo = _HeldOn('rv-2');
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-2',
      );
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pump();
      await tester.tap(_row('rv-1'));
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      // Frames rather than settling: rv-2's decision draws busy.
      for (var i = 0; i < 10; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }
      expect(location(router), WaxRoute.reviewEntry('rv-2'));

      repo.release.complete();
      await tester.pumpAndSettle();

      // Recorded as each lands: rv-2's was held.
      expect(repo.decideReviewCalls.map((c) => c.entryId), ['rv-1', 'rv-2']);
      expect(location(router), WaxRoute.reviewEntry('rv-3'));
      expect(paneEntry(tester), 'rv-3');
    });

    testWidgets('stay on the next entry for an undo pressed while the queue '
        'reads again', (tester) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );
      final queue = repo.reviewQueueGate = Completer<void>();

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await _frames(tester);
      expect(paneEntry(tester), 'rv-2');
      final confirmation = raisedMessage(tester)!;
      expect(confirmation.actionLabel, 'Undo');
      confirmation.onAction!();
      await _frames(tester);
      queue.complete();
      await tester.pumpAndSettle();

      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(location(router), WaxRoute.reviewEntry('rv-2'));
      expect(paneEntry(tester), 'rv-2');
      expect(_row('rv-1'), findsOneWidget);
      final colors = WaxColors.of(tester.element(_row('rv-2')));
      expect(surfaceOf(tester, 'rv-2'), colors.accentContainer);
      expect(surfaceOf(tester, 'rv-3'), colors.canvas);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.last.entryId, 'rv-2');
    });

    testWidgets('stay on the open entry when it is searched for again', (
      tester,
    ) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyToggle),
      );
      await tester.pumpAndSettle();
      final search = find.bySemanticsIdentifier(
        SemanticsIds.reviewIdentifySubmit,
      );
      await tester.ensureVisible(search);
      await tester.tap(search);
      await tester.pumpAndSettle();

      expect(repo.reidentifyCalls.single.entryId, 'rv-1');
      expect(location(router), WaxRoute.reviewEntry('rv-1'));
      expect(paneEntry(tester), 'rv-1');
    });

    testWidgets('offer no undo for a decision that cannot be reverted', (
      tester,
    ) async {
      final repo = _NotRevertible();
      _seedThree(repo);
      await openOnTable(tester, appContainer(repo: repo), 'rv-1');

      await approveDelivered(tester);
      await tester.pumpAndSettle();

      final message = raisedMessage(tester)!;
      expect(shellMessageText(message), 'Decided 1 entry');
      expect(message.actionLabel, isNull);
      expect(message.onAction, isNull);
    });

    testWidgets('follow a bulk decision that took the open entry past every '
        'entry it took', (tester) async {
      final repo = FakeRepository();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );

      await tester.longPress(_row('rv-1'));
      await tester.pumpAndSettle();
      await tester.tap(_row('rv-2'));
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
      await tester.pumpAndSettle();

      expect(repo.decideBulkCalls.single.entryIds, ['rv-1', 'rv-2']);
      expect(location(router), WaxRoute.reviewEntry('rv-3'));
      expect(paneEntry(tester), 'rv-3');
      final message = raisedMessage(tester)!;
      expect(shellMessageText(message), 'Decided 2 entries');
      expect(message.actionLabel, 'Undo');
    });

    testWidgets('follow a bulk decision onto the row the pane reached while '
        'it was out', (tester) async {
      // The bulk takes rv-2 while rv-1 is open; the pane moves onto rv-2
      // before the answer lands, and leaves it once it has.
      final repo = _HeldDecisions();
      _seedThree(repo);
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );

      await tester.longPress(_row('rv-2'));
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
      await tester.pump();
      expect(repo.decideBulkCalls.single.entryIds, ['rv-2']);
      router.go(WaxRoute.reviewEntry('rv-2'));
      // Frames rather than settling: the bulk's button draws busy.
      for (var i = 0; i < 10; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }
      expect(location(router), WaxRoute.reviewEntry('rv-2'));

      repo.release.complete();
      await tester.pumpAndSettle();

      expect(location(router), WaxRoute.reviewEntry('rv-3'));
      expect(paneEntry(tester), 'rv-3');
    });

    testWidgets('stay on the open entry when a bulk decision could not take '
        'it', (tester) async {
      final repo = FakeRepository();
      _seedThree(repo);
      repo.bulkOutcomes['rv-1'] = const ReviewBulkOutcome(
        entryId: 'rv-1',
        ok: false,
        code: 'conflict',
        error: 'the entry is being decided; ask again shortly',
        params: {'reason': 'busy'},
      );
      final router = await openOnTable(
        tester,
        appContainer(repo: repo),
        'rv-1',
      );

      await tester.longPress(_row('rv-1'));
      await tester.pumpAndSettle();
      await tester.tap(_row('rv-2'));
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
      await tester.pumpAndSettle();

      expect(location(router), WaxRoute.reviewEntry('rv-1'));
      expect(paneEntry(tester), 'rv-1');
    });
  });

  group('a decision is a catalog write', () {
    const MusicListing tracks = (
      dimension: null,
      segment: '',
      domain: BrowseDomain.music,
      order: ListOrder.label,
    );
    final decisions =
        <String, Future<void> Function(ProviderContainer container)>{
          'one decided from the queue': (container) => container
              .read(reviewQueueProvider.notifier)
              .decide('rv-1', 'approve'),
          'several decided together': (container) => container
              .read(reviewQueueProvider.notifier)
              .decideBulk(['rv-1'], 'approve'),
          'one decided from its pane': (container) => container
              .read(reviewEntryProvider('rv-1').notifier)
              .decide('approve'),
          'one reverted': (container) =>
              container.read(reviewEntryProvider('rv-1').notifier).revert(),
        };
    for (final MapEntry(key: name, value: decide) in decisions.entries) {
      test('$name has an open listing read again', () async {
        final repo = FakeRepository(items: [testItem('tr-1')])
          ..reviewEntries = [testReviewEntry('rv-1')];
        final container = appContainer(repo: repo);
        addTearDown(container.dispose);
        container.listen(musicItemsProvider(tracks), (_, _) {});
        await container.read(musicItemsProvider(tracks).future);
        container.listen(reviewEntryProvider('rv-1'), (_, _) {});
        await container.read(reviewEntryProvider('rv-1').future);
        final before = repo.listItemsCalls.length;

        await decide(container);
        await container.pump();
        await pumpEventQueue();

        expect(repo.listItemsCalls, hasLength(before + 1));
      });
    }
  });
}
