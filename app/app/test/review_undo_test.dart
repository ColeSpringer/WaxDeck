import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/settings/prefs_controller.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'bundled_type.dart';
import 'fakes.dart';
import 'left_page.dart';
import 'review_entry_harness.dart';

/// What taking a decision back says and offers, in the whole app: the bar
/// that says it is the shell's.
const _best = CandidateSummary(
  mbid: 'mb-1',
  title: 'Neon Meridian',
  artist: 'The Cardinal Waves',
  similarityPct: 94,
);

const _busy = WaxDeckApiException(
  code: 'catalog-busy',
  message: 'a conflicting catalog job is already running',
  statusCode: 409,
);
const _busySaid =
    "Another job is holding the library's files. Try again shortly.";

const _undoing = 'Taking it back...';
const _pendingSaid = '"First Album" is back in the queue.';
const _importSaid =
    'Undone. "First Album" has its earlier tags and cover back. It is still '
    'in your library.';

/// An undone import whose first file joined an item the library had, its
/// files deleted since at the places [gone] names.
ReviewEntryDetail _undoneImport({
  String title = 'First Album',
  MediaType mediaType = MediaType.music,
  List<String> warnings = const [],
  Set<int> gone = const {},
}) => ReviewEntryDetail(
  id: 'rv-1',
  kind: 'import',
  status: 'reverted',
  mediaType: mediaType,
  origin: 'upload',
  title: title,
  trackCount: 3,
  createdAt: DateTime.utc(2026, 7, 1),
  warnings: warnings,
  tracks: [
    for (final (i, pid) in const ['tr-1', null, 'tr-3', 'tr-4'].indexed)
      ReviewTrack(
        pid: pid,
        path: '$i.flac',
        title: 'Song $i',
        durationMs: 1000,
        joined: i == 0,
        gone: gone.contains(i),
      ),
  ],
);

const _stillSaid = 'Undone. "First Album" is still in your library.';
const _goneSaid = 'Undone. "First Album" is not in your library any more.';
const _inTrash = '2.flac: in the trash, so its file keeps the tags';

/// rv-1 of [kind] and two more, each with a release to approve it against.
FakeRepository _three({String kind = 'match'}) =>
    FakeRepository(
        sessionState: const SessionState(
          authenticated: true,
          user: WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']),
        ),
      )
      ..reviewEntries = [
        testReviewEntry('rv-1', title: 'First Album', kind: kind, best: _best),
        testReviewEntry('rv-2', title: 'Second Album', best: _best),
        testReviewEntry('rv-3', title: 'Third Album', best: _best),
      ];

/// Answers no read of an entry once it was taken back.
class _UnreadableOnceUndone extends FakeRepository {
  _UnreadableOnceUndone()
    : super(
        sessionState: const SessionState(
          authenticated: true,
          user: WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']),
        ),
      ) {
    reviewEntries = [
      testReviewEntry(
        'rv-1',
        title: 'First Album',
        kind: 'import',
        best: _best,
      ),
    ];
  }

  @override
  Future<ReviewEntryDetail> getReviewEntry(String entryId) {
    if (revertedReviewEntryIds.isNotEmpty) throw _busy;
    return super.getReviewEntry(entryId);
  }
}

/// The app at [at], too narrow for the pane beside the queue.
Future<(ProviderContainer, GoRouter)> _app(
  WidgetTester tester,
  FakeRepository repo, {
  String at = WaxRoute.review,
  double width = 700,
  Locale? locale,
}) async {
  tester.view.physicalSize = Size(width, 1400);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final container = appContainer(
    repo: repo,
    extra: [
      if (locale != null) localeOverrideProvider.overrideWithValue(locale),
    ],
  );
  await pumpWholeApp(tester, container: container);
  final router = container.read(routerProvider)..go(at);
  await tester.pumpAndSettle();
  return (container, router);
}

String _at(GoRouter router) =>
    router.routerDelegate.currentConfiguration.uri.path;

Finder _row(String id) =>
    find.bySemanticsIdentifier(SemanticsIds.reviewRow(id));

Finder _id(String id) => find.bySemanticsIdentifier(id);

/// Frames, for a screen a spinner keeps from settling.
Future<void> _settle(WidgetTester tester) async {
  for (var i = 0; i < 12; i++) {
    await tester.pump(const Duration(milliseconds: 100));
  }
}

/// Decides the queue's first row with [key].
Future<void> _decideFirst(
  WidgetTester tester, {
  LogicalKeyboardKey key = LogicalKeyboardKey.keyA,
}) async {
  await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
  await tester.pump();
  await tester.sendKeyEvent(key);
  await tester.pumpAndSettle();
}

/// Checks [ids] and takes the bulk [control].
Future<void> _bulk(
  WidgetTester tester,
  List<String> ids, {
  String control = SemanticsIds.reviewBulkApprove,
}) async {
  await tester.longPress(_row(ids.first));
  await tester.pumpAndSettle();
  for (final id in ids.skip(1)) {
    await tester.tap(_row(id));
    await tester.pumpAndSettle();
  }
  await tester.tap(_id(control));
  await tester.pumpAndSettle();
}

List<List<String>> _kept(ProviderContainer container) => [
  for (final row in bellRows(container))
    if (row.problem) [row.text!, ...row.openNames, ...row.details],
];

void main() {
  group('an Undo', () {
    testWidgets('puts the row back, says which, and opens it', (tester) async {
      final repo = _three();
      final (_, router) = await _app(tester, repo);
      await _decideFirst(tester);
      expect(repo.decideReviewCalls.single.action, 'approve');
      expect(_row('rv-1'), findsNothing);

      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(find.text(_pendingSaid), findsOneWidget);
      expect(_row('rv-1'), findsOneWidget);

      await tester.tap(find.text('Open'));
      await tester.pumpAndSettle();
      expect(_at(router), WaxRoute.reviewEntry('rv-1'));
      expect(_id(SemanticsIds.reviewApprove), findsOneWidget);
    });

    testWidgets('says it runs for as long as it does, then what came of it', (
      tester,
    ) async {
      final repo = _three();
      final gate = repo.revertReviewGate = Completer<void>();
      final (_, router) = await _app(tester, repo);
      await _decideFirst(tester);
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(find.text(_undoing), findsOneWidget);
      expect(find.text('Decided 1 entry'), findsNothing);
      await tester.pump(const Duration(minutes: 2));
      await tester.pumpAndSettle();
      expect(find.text(_undoing), findsOneWidget);
      router.go(WaxRoute.uploads);
      await tester.pumpAndSettle();
      expect(find.text(_undoing), findsOneWidget);

      gate.complete();
      await tester.pumpAndSettle();
      expect(find.text(_undoing), findsNothing);
      expect(find.text(_pendingSaid), findsOneWidget);
    });

    testWidgets('that runs on comes back after a decision made meanwhile, '
        'whose own Undo stands', (tester) async {
      final repo = _three();
      final gate = repo.revertReviewGate = Completer<void>();
      await _app(tester, repo);
      await _decideFirst(tester);
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      await tester.pump(const Duration(seconds: 6));

      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.last.entryId, 'rv-2');
      expect(find.text('Decided 1 entry'), findsOneWidget);
      expect(find.text(_undoing), findsNothing);
      await tester.pump(const Duration(seconds: 5));
      await tester.pumpAndSettle();
      expect(find.text(_undoing), findsOneWidget);

      gate.complete();
      await tester.pumpAndSettle();
      expect(find.text(_pendingSaid), findsOneWidget);
    });

    testWidgets('of an import says what it left, and Rematch takes a track '
        'of its own', (tester) async {
      final repo = _three(kind: 'import')
        ..reviewEntryDetails['rv-1'] = _undoneImport();
      final (_, router) = await _app(tester, repo);
      await _decideFirst(tester);
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(find.text(_importSaid), findsOneWidget);
      expect(_row('rv-1'), findsNothing);

      await tester.tap(find.text('Rematch'));
      await _settle(tester);
      expect(repo.rematchCalls, ['tr-3']);
      expect(_at(router), WaxRoute.reviewEntry(repo.reviewEntries.last.id));
      expect(repo.reviewEntries.last.origin, 'rematch');
    });

    for (final (what, detail, said, action) in [
      (
        'which could not put all of it back does not say that it did',
        _undoneImport(warnings: const [_inTrash]),
        _stillSaid,
        'Rematch',
      ),
      (
        'whose songs were deleted since says they are gone',
        _undoneImport(warnings: const [_inTrash], gone: const {0, 1, 2, 3}),
        _goneSaid,
        'Open',
      ),
      (
        'whose songs were deleted for good, nothing warned of, says so too',
        _undoneImport(gone: const {0, 1, 2, 3}),
        _goneSaid,
        'Open',
      ),
      (
        'of an audiobook offers no Rematch, which is for music',
        _undoneImport(mediaType: MediaType.audiobook),
        _importSaid,
        'Open',
      ),
    ]) {
      testWidgets('of an import $what', (tester) async {
        final repo = _three(kind: 'import')
          ..revertWarnings['rv-1'] = detail.warnings
          ..revertedReviewDetails['rv-1'] = detail;
        await _app(tester, repo);
        await _decideFirst(tester);
        await tester.tap(find.text('Undo'));
        await tester.pumpAndSettle();
        expect(find.text(said), findsOneWidget);
        expect(find.text(action), findsOneWidget);
        expect(
          find.text('Rematch'),
          findsNWidgets(action == 'Rematch' ? 1 : 0),
        );
      });
    }

    testWidgets('of an import that cannot be read again says only that it was '
        'undone', (tester) async {
      final repo = _UnreadableOnceUndone();
      final (_, router) = await _app(tester, repo);
      await _decideFirst(tester);
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(find.text(_undoing), findsNothing);
      expect(find.text('Undone: "First Album"'), findsOneWidget);
      await tester.tap(find.text('Open'));
      await tester.pumpAndSettle();
      expect(_at(router), WaxRoute.reviewEntry('rv-1'));
    });

    testWidgets('of an import, some of it deleted since, matches one that is '
        'there', (tester) async {
      final repo = _three(kind: 'import')
        ..revertedReviewDetails['rv-1'] = _undoneImport(gone: const {2});
      await _app(tester, repo);
      await _decideFirst(tester);
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(find.text(_importSaid), findsOneWidget);
      await tester.tap(find.text('Rematch'));
      await _settle(tester);
      expect(repo.rematchCalls, ['tr-4']);
    });

    testWidgets('of an import whose Rematch is refused says so of it, until '
        'one is taken', (tester) async {
      final repo = _three(kind: 'import')
        ..reviewEntryDetails['rv-1'] = _undoneImport();
      final (container, router) = await _app(tester, repo);
      await _decideFirst(tester);
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      repo.metadataError = _busy;
      await tester.tap(find.text('Rematch'));
      await tester.pumpAndSettle();
      expect(find.text('First Album: Rematch: $_busySaid'), findsOneWidget);
      expect(_kept(container).single, [_busySaid, 'First Album: Rematch']);
      expect(_at(router), WaxRoute.review);

      repo.metadataError = null;
      router.go(WaxRoute.reviewEntry('rv-1'));
      await tester.pumpAndSettle();
      await tester.tap(_id(SemanticsIds.reviewRematch));
      await _settle(tester);
      expect(repo.rematchCalls, ['tr-3']);
      expect(_kept(container), isEmpty);
    });

    testWidgets('keeps what it could not put back, the lines of its own', (
      tester,
    ) async {
      const lines = ['a.flac: the tags stay', 'the cover stays'];
      final repo = _three()..revertWarnings['rv-1'] = lines;
      final (container, _) = await _app(tester, repo);
      await _decideFirst(tester);
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(find.text(_pendingSaid), findsOneWidget);
      expect(_kept(container).single, [
        'First Album: taken back, but 2 things could not be put back',
        ...lines,
      ]);

      // Nor does the next Undo, of another entry, take them.
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, hasLength(2));
      expect(_kept(container), hasLength(1));
    });

    testWidgets('whose files are gone says so', (tester) async {
      final repo = _three();
      final (container, _) = await _app(tester, repo);
      await _decideFirst(tester, key: LogicalKeyboardKey.keyS);
      repo.reviewError = const WaxDeckApiException(
        code: 'conflict',
        message: 'the staged files are gone',
        statusCode: 409,
        params: {'reason': 'staged-files-gone'},
      );
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      const said = 'Its files are gone, so it cannot come back to the queue.';
      expect(find.text(_undoing), findsNothing);
      expect(find.text('First Album: Undo: $said'), findsOneWidget);
      expect(find.text('Retry'), findsNothing);
      expect(_kept(container).single, [said, 'First Album: Undo']);
    });

    testWidgets('that did not get through is sent again from its Retry', (
      tester,
    ) async {
      final repo = _three();
      final (container, _) = await _app(tester, repo);
      await _decideFirst(tester);
      repo.reviewError = const WaxDeckApiException(
        code: 'transport',
        message: 'connection refused',
      );
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(_kept(container).single.last, 'First Album: Undo');

      repo.reviewError = null;
      await tester.tap(find.text('Retry'));
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(find.text(_pendingSaid), findsOneWidget);
      expect(_kept(container), isEmpty);
    });

    testWidgets('that is refused leaves a newer decision its own', (
      tester,
    ) async {
      final repo = _three();
      final gate = repo.revertReviewGate = Completer<void>();
      final (container, _) = await _app(tester, repo);
      await _decideFirst(tester);
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(find.text('Undo'), findsOneWidget);
      gate.completeError(_busy);
      await tester.pumpAndSettle();
      expect(find.text('Undo'), findsOneWidget);
      expect(_kept(container).single, [_busySaid, 'First Album: Undo']);
    });

    testWidgets('of two entries says what came of each', (tester) async {
      final repo = _three();
      final gate = repo.revertReviewGate = Completer<void>();
      await _app(tester, repo);
      await _decideFirst(tester);
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(find.text(_undoing), findsOneWidget);

      gate.complete();
      await tester.pumpAndSettle();
      expect(find.text(_undoing), findsNothing);
      // Landing together, in either order: each has a bar of its own.
      const both = [_pendingSaid, '"Second Album" is back in the queue.'];
      final said = <String>[];
      for (var i = 0; i < 2; i++) {
        said.addAll(
          both.where((text) => find.text(text).evaluate().isNotEmpty),
        );
        await tester.pump(const Duration(seconds: 5));
        await tester.pumpAndSettle();
      }
      expect(said, unorderedEquals(both));
    });
  });

  group("an entry's own page", () {
    testWidgets('taking a decision back there says so too, with nothing to '
        'open', (tester) async {
      final repo = _three()
        ..reviewEntries = [
          testReviewEntry(
            'rv-1',
            title: 'First Album',
            status: 'applied',
            revertible: true,
          ),
        ];
      await _app(tester, repo, at: WaxRoute.reviewEntry('rv-1'));
      await tester.tap(_id(SemanticsIds.reviewRevert));
      await tester.pumpAndSettle();
      expect(find.text(_pendingSaid), findsOneWidget);
      expect(find.text('Open'), findsNothing);
      expect(_id(SemanticsIds.reviewApprove), findsOneWidget);
    });

    for (final (locale, said, button) in const [
      (Locale('en'), _importSaid, 'Rematch'),
      (
        Locale('es'),
        'Deshecho. «First Album» recupera sus etiquetas y su portada. Sigue '
            'en tu biblioteca.',
        'Volver a emparejar',
      ),
    ]) {
      testWidgets('of an undone import says what it left, and matches it '
          'again, in $locale', (tester) async {
        final repo = _three(kind: 'import')
          ..reviewEntryDetails['rv-1'] = _undoneImport();
        tester.platformDispatcher.textScaleFactorTestValue = 1.6;
        addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
        await pumpReviewEntry(
          tester,
          repo,
          locale: locale,
          size: const Size(360, 1600),
        );
        expect(find.text(said), findsOneWidget);
        expect(tester.takeException(), isNull);
        expect(tester.getRect(find.text(button)).right, lessThanOrEqualTo(360));
        expect(tester.getSize(find.text(said)).width, greaterThan(200));

        await tester.tap(find.text(button));
        await _settle(tester);
        expect(repo.rematchCalls, ['tr-3']);
        expect(
          reviewLocation(tester),
          WaxRoute.reviewEntry(repo.reviewEntries.last.id),
        );
      });
    }

    for (final (locale, detail, said, heading) in [
      (
        const Locale('en'),
        _undoneImport(warnings: const [_inTrash]),
        _stillSaid,
        'What could not be put back',
      ),
      (
        const Locale('es'),
        _undoneImport(warnings: const [_inTrash]),
        'Deshecho. «First Album» sigue en tu biblioteca.',
        'Lo que no se ha podido restaurar',
      ),
      (
        const Locale('en'),
        _undoneImport(warnings: const [_inTrash], gone: const {0, 1, 2, 3}),
        _goneSaid,
        'What could not be put back',
      ),
      (
        const Locale('es'),
        _undoneImport(warnings: const [_inTrash], gone: const {0, 1, 2, 3}),
        'Deshecho. «First Album» ya no está en tu biblioteca.',
        'Lo que no se ha podido restaurar',
      ),
    ]) {
      testWidgets('of an undone import says nothing its warnings deny: $said', (
        tester,
      ) async {
        final repo = _three(kind: 'import')
          ..reviewEntryDetails['rv-1'] = detail;
        await pumpReviewEntry(
          tester,
          repo,
          locale: locale,
          size: const Size(360, 1600),
        );
        expect(find.text(said), findsOneWidget);
        expect(find.text(heading), findsOneWidget);
        expect(find.text(_inTrash), findsOneWidget);
        expect(find.text('What this decision could not do'), findsNothing);
        expect(
          _id(SemanticsIds.reviewRematch),
          detail.tracks.last.gone ? findsNothing : findsOneWidget,
        );
      });
    }

    testWidgets('of an undone audiobook offers no Rematch', (tester) async {
      final repo = _three(kind: 'import')
        ..reviewEntryDetails['rv-1'] = _undoneImport(
          mediaType: MediaType.audiobook,
        );
      await pumpReviewEntry(tester, repo);
      expect(find.text(_importSaid), findsOneWidget);
      expect(_id(SemanticsIds.reviewRematch), findsNothing);
    });

    testWidgets('offers no Rematch where no track of its own is left', (
      tester,
    ) async {
      final undone = _undoneImport();
      final repo = _three(kind: 'import')
        ..reviewEntryDetails['rv-1'] = ReviewEntryDetail(
          id: undone.id,
          kind: undone.kind,
          status: undone.status,
          mediaType: undone.mediaType,
          origin: undone.origin,
          title: undone.title,
          trackCount: 1,
          createdAt: undone.createdAt,
          tracks: [undone.tracks.first],
        );
      await pumpReviewEntry(tester, repo);
      expect(find.text(_importSaid), findsOneWidget);
      expect(find.text('Rematch'), findsNothing);
    });
  });

  group("a bulk decision's Undo", () {
    testWidgets('takes back what took, and says how each part ended', (
      tester,
    ) async {
      final repo = _three()
        ..reviewEntries = [
          testReviewEntry('rv-1', title: 'First Album', best: _best),
          testReviewEntry(
            'rv-2',
            title: 'Second Album',
            kind: 'import',
            best: _best,
          ),
          testReviewEntry('rv-3', title: 'Third Album', best: _best),
          testReviewEntry('rv-4', title: 'Fourth Album', best: _best),
        ]
        ..bulkOutcomes['rv-4'] = const ReviewBulkOutcome(
          entryId: 'rv-4',
          ok: false,
          code: 'conflict',
          error: 'the album has it',
          params: {'reason': 'track-held'},
        )
        ..revertWarnings['rv-2'] = const ['b.flac: the tags stay']
        ..revertBulkOutcomes['rv-3'] = const ReviewBulkOutcome(
          entryId: 'rv-3',
          ok: false,
          code: 'conflict',
          error: 'the staged files are gone',
          params: {'reason': 'staged-files-gone'},
        );
      final (container, _) = await _app(tester, repo);
      await _bulk(tester, ['rv-1', 'rv-2', 'rv-3', 'rv-4']);
      expect(find.text('Decided 3 entries'), findsOneWidget);
      const held =
          'That album already has this song. Open the entry to decide.';
      expect(_kept(container).single, [
        '1 entry could not be decided\n$held',
        'Fourth Album: $held',
      ]);

      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(repo.revertReviewBulkCalls, [
        ['rv-1', 'rv-2', 'rv-3'],
      ]);
      expect(
        find.text(
          '1 entry is back in the queue\n1 undone, still in your library',
        ),
        findsOneWidget,
      );
      expect(_row('rv-1'), findsOneWidget);
      expect(_row('rv-2'), findsNothing);
      const gone = 'Its files are gone, so it cannot come back to the queue.';
      expect(_kept(container).first, [
        '1 could not be taken back\n$gone\n1 thing could not be put back',
        'Second Album: b.flac: the tags stay',
        'Third Album: $gone',
      ]);
    });

    testWidgets('names only what can be taken back, and says it runs', (
      tester,
    ) async {
      final repo = _three(kind: 'import');
      await _app(tester, repo);
      await _bulk(tester, [
        'rv-1',
        'rv-2',
        'rv-3',
      ], control: SemanticsIds.reviewBulkAsIs);
      expect(
        find.text('Decided 3 entries\nOnly 2 can be undone'),
        findsOneWidget,
      );
      final gate = repo.revertReviewGate = Completer<void>();
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(repo.revertReviewBulkCalls.single, ['rv-2', 'rv-3']);
      expect(find.text(_undoing), findsOneWidget);
      gate.complete();
      await tester.pumpAndSettle();
      expect(find.text(_undoing), findsNothing);
      expect(find.text('2 entries are back in the queue'), findsOneWidget);
    });

    testWidgets('that never reached the server names each entry, and one met '
        'by a busy library is sent again', (tester) async {
      final repo = _three();
      final (container, _) = await _app(tester, repo);
      await _bulk(tester, ['rv-1', 'rv-2']);
      repo.reviewError = _busy;
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(find.text(_undoing), findsNothing);
      expect(_kept(container).single, [
        _busySaid,
        'First Album: Undo',
        'Second Album: Undo',
      ]);
      repo.reviewError = null;
      await tester.tap(find.text('Retry'));
      await tester.pumpAndSettle();
      expect(repo.revertReviewBulkCalls, [
        ['rv-1', 'rv-2'],
        ['rv-1', 'rv-2'],
      ]);
      expect(find.text('2 entries are back in the queue'), findsOneWidget);
      expect(_kept(container), isEmpty);

      repo.revertBulkOutcomes['rv-3'] = const ReviewBulkOutcome(
        entryId: 'rv-3',
        ok: false,
        code: 'catalog-busy',
        error: 'busy',
      );
      await _bulk(tester, ['rv-3']);
      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(find.textContaining('1 could not be taken back'), findsOneWidget);
      await tester.tap(find.text('Retry'));
      await tester.pumpAndSettle();
      expect(repo.revertReviewBulkCalls.last, ['rv-3']);
      expect(find.text('1 entry is back in the queue'), findsOneWidget);
      expect(_kept(container), isEmpty);
    });

    testWidgets('says in Spanish how many it takes back, of one', (
      tester,
    ) async {
      final repo = _three(kind: 'import');
      await _app(tester, repo, locale: const Locale('es'));
      await _bulk(tester, [
        'rv-1',
        'rv-2',
      ], control: SemanticsIds.reviewBulkAsIs);
      expect(
        find.text('2 entradas decididas\nSolo se puede deshacer 1'),
        findsOneWidget,
      );
    });

    testWidgets('takes what those it took back were warned of off the bell, '
        'and leaves the rest', (tester) async {
      final repo = _three(kind: 'import');
      for (final (id, revertible) in [
        ('rv-1', false),
        ('rv-2', true),
        ('rv-3', true),
      ]) {
        repo.bulkOutcomes[id] = ReviewBulkOutcome(
          entryId: id,
          ok: true,
          status: 'as-is',
          revertible: revertible,
          warnings: ['$id.flac: tags', '$id.flac: cover'],
        );
      }
      final (container, _) = await _app(tester, repo);
      await _bulk(tester, ['rv-1', 'rv-2', 'rv-3']);
      const said = 'Decided, but not all of it could be done';
      expect(_kept(container).single, [
        said,
        'First Album: rv-1.flac: tags\nFirst Album: rv-1.flac: cover',
        'Second Album: rv-2.flac: tags\nSecond Album: rv-2.flac: cover',
        'Third Album: rv-3.flac: tags\nThird Album: rv-3.flac: cover',
      ]);

      await tester.tap(find.text('Undo'));
      await tester.pumpAndSettle();
      expect(repo.revertReviewBulkCalls.single, ['rv-2', 'rv-3']);
      expect(_kept(container).single, [
        said,
        'First Album: rv-1.flac: tags\nFirst Album: rv-1.flac: cover',
      ]);
    });

    testWidgets('of entries that cannot be is not offered', (tester) async {
      final repo = _three(kind: 'import');
      await _app(tester, repo);
      await _bulk(tester, ['rv-1'], control: SemanticsIds.reviewBulkAsIs);
      expect(find.text('Decided 1 entry'), findsOneWidget);
      expect(find.text('Undo'), findsNothing);
    });
  });

  group('Discard', () {
    ReviewEntryDetail upload(List<ReviewTrack> tracks) =>
        reviewDetail(tracks: tracks);
    const staged = ReviewTrack(path: 'a.flac', title: 'A', durationMs: 1);
    const landed = ReviewTrack(
      pid: 'tr-1',
      path: 'b.flac',
      title: 'B',
      durationMs: 1,
    );

    for (final (name, tracks, locale, body) in [
      (
        'two files',
        const [staged, staged],
        const Locale('en'),
        'Its 2 files are deleted. This cannot be undone.',
      ),
      (
        'one of two, the other in the library',
        const [staged, landed],
        const Locale('en'),
        'Its file is deleted. This cannot be undone.',
      ),
      (
        'none, all in the library',
        const [landed],
        const Locale('en'),
        'Its files are already in your library and stay there. The entry '
            'leaves the queue for good.',
      ),
      (
        'two files, in Spanish',
        const [staged, staged],
        const Locale('es'),
        'Se borrarán sus 2 archivos. No se puede deshacer.',
      ),
    ]) {
      testWidgets('asks first, naming $name', (tester) async {
        final repo = reviewRepoWith(upload(tracks));
        await pumpReviewEntry(
          tester,
          repo,
          locale: locale,
          size: const Size(360, 1600),
        );
        await tester.tap(_id(SemanticsIds.reviewDiscard));
        await tester.pumpAndSettle();
        expect(find.text(body), findsOneWidget);
        expect(tester.takeException(), isNull);

        await tester.tap(_id(SemanticsIds.confirmCancel));
        await tester.pumpAndSettle();
        expect(repo.decideReviewCalls, isEmpty);
        expect(reviewLocation(tester), WaxRoute.reviewEntry('rv-1'));

        await tester.tap(_id(SemanticsIds.reviewDiscard));
        await tester.pumpAndSettle();
        await tester.tap(_id(SemanticsIds.confirmAccept));
        await tester.pumpAndSettle();
        expect(repo.decideReviewCalls.single.action, 'discard');
      });
    }

    testWidgets('says what it did, and asks once for a retry', (tester) async {
      final repo = _three()
        ..reviewEntries = [testReviewEntry('rv-1', origin: 'upload')];
      await _app(tester, repo, at: WaxRoute.reviewEntry('rv-1'));
      repo.reviewError = _busy;
      await tester.tap(_id(SemanticsIds.reviewDiscard));
      await tester.pumpAndSettle();
      await tester.tap(_id(SemanticsIds.confirmAccept));
      await tester.pumpAndSettle();
      repo.reviewError = null;
      await tester.tap(find.text('Retry'));
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls, hasLength(2));
      expect(find.text('Discarded 1 entry and its files'), findsOneWidget);
      expect(find.text('Undo'), findsNothing);
    });
  });

  testWidgets('a discard whose files all stay in the library says only that '
      'the entry went', (tester) async {
    final repo = _three()
      ..reviewEntries = [testReviewEntry('rv-1', origin: 'upload')]
      ..reviewEntryDetails['rv-1'] = reviewDetail(
        tracks: const [
          ReviewTrack(pid: 'tr-1', path: 'a.flac', title: 'A', durationMs: 1),
        ],
      );
    await _app(tester, repo, at: WaxRoute.reviewEntry('rv-1'));
    await discardReviewEntry(tester);
    expect(find.text('Discarded 1 entry'), findsOneWidget);
  });

  group('a on an open entry with nothing picked answers', () {
    const copy = DuplicateWarning(kind: 'content', itemPid: 'tr-9');
    for (final (what, detail, said) in [
      (
        'with no candidate',
        reviewDetail(candidates: const []),
        'Neon Meridian: No candidate to approve',
      ),
      (
        'still identifying',
        reviewDetail(identifying: true, identifyState: 'queued'),
        'Neon Meridian: Identifying: approve once the candidate lookup has '
            'finished',
      ),
      (
        'with every file a copy',
        reviewDetail(
          tracks: const [
            ReviewTrack(
              path: 'a.flac',
              title: 'A',
              durationMs: 1,
              duplicate: copy,
            ),
          ],
        ),
        'Neon Meridian: Every file is already in your library. Add it as '
            'another copy, or discard it.',
      ),
    ]) {
      for (final width in <double>[700, 1600]) {
        testWidgets('$what, ${width == 700 ? 'on its page' : 'in the pane'}', (
          tester,
        ) async {
          final repo = _three()
            ..reviewEntries = [testReviewEntry('rv-1', origin: 'upload')]
            ..reviewEntryDetails['rv-1'] = detail;
          await _app(
            tester,
            repo,
            at: WaxRoute.reviewEntry('rv-1'),
            width: width,
          );
          await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
          await tester.pumpAndSettle();
          expect(repo.decideReviewCalls, isEmpty);
          expect(find.text(said), findsOneWidget);
        });
      }
    }

    testWidgets('and says nothing on a decided one', (tester) async {
      final repo = _three()
        ..reviewEntries = [testReviewEntry('rv-1', status: 'applied')];
      final (container, _) = await _app(
        tester,
        repo,
        at: WaxRoute.reviewEntry('rv-1'),
      );
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.pumpAndSettle();
      expect(_kept(container), isEmpty);
      expect(repo.decideReviewCalls, isEmpty);
    });
  });

  // Last, as the type it loads stays for what runs after it.
  group("what an import's undo came to leaves a phone's screen to use", () {
    setUpAll(loadBundledType);

    for (final locale in const [Locale('en'), Locale('es')]) {
      for (final scale in const [1.0, 1.6, 2.0]) {
        for (final title in const [
          'Midnight Harbour Sessions',
          'The Cardinal Waves - Neon Meridian (Official Full Album 2024 '
              'Remaster) [HD Audio]',
        ]) {
          testWidgets('${locale.languageCode}, text at $scale, '
              '${title.length} characters', (tester) async {
            tester.platformDispatcher.textScaleFactorTestValue = scale;
            addTearDown(
              tester.platformDispatcher.clearTextScaleFactorTestValue,
            );
            final repo = _three()
              ..reviewEntries = [
                testReviewEntry(
                  'rv-1',
                  title: title,
                  kind: 'import',
                  status: 'applied',
                  revertible: true,
                ),
              ]
              ..revertedReviewDetails['rv-1'] = _undoneImport(title: title);
            final (_, router) = await _app(
              tester,
              repo,
              locale: locale,
              at: WaxRoute.reviewEntry('rv-1'),
              width: 360,
            );
            tester.view.physicalSize = const Size(360, 740);
            await tester.pumpAndSettle();
            final gate = repo.revertReviewGate = Completer<void>();
            await tester.tap(_id(SemanticsIds.reviewRevert));
            // Its button draws busy.
            await _settle(tester);
            router.go(WaxRoute.review);
            await tester.pumpAndSettle();
            gate.complete();
            await tester.pumpAndSettle();

            final bar = find.byType(WaxMessageBar).first;
            final button = find.descendant(
              of: bar,
              matching: find.byType(WaxButton),
            );
            final drawn = tester.getRect(bar);
            expect(
              tester.widget<WaxButton>(button.first).label,
              locale.languageCode == 'es' ? 'Volver a emparejar' : 'Rematch',
            );
            expect(drawn.height, lessThan(740 * 0.7));
            expect(drawn.top, greaterThan(0));
            final at = tester.getRect(button.first);
            expect(at.top, greaterThan(drawn.top));
            expect(at.bottom, lessThan(drawn.bottom));
            expect(tester.takeException(), isNull);
          });
        }
      }
    }
  });
}
