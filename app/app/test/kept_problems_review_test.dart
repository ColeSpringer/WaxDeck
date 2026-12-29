import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/review/review_controller.dart';
import 'package:waxdeck/src/review/review_entry_screen.dart';
import 'package:waxdeck/src/review/review_screen.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'left_page.dart';

/// Every failure and warning the review queue has is an unread row on the
/// bell while the queue is still open, and the same work done again takes
/// it away.
const _busy = WaxDeckApiException(
  code: 'catalog-busy',
  message: 'a conflicting catalog job is already running',
  statusCode: 409,
);
const _busySaid =
    "Another job is holding the library's files. Try again shortly.";

/// Answers a decision with [warnings] and [notes].
class _Decides extends FakeRepository {
  List<String> warnings = const [];
  List<String> notes = const [];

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
      warnings: warnings,
      notes: notes,
    );
  }
}

const _best = CandidateSummary(
  mbid: 'mb-1',
  title: 'Neon Meridian',
  artist: 'The Cardinal Waves',
  similarityPct: 94,
);

/// The queue over [repo], signed in, with every message it raises.
Future<(ProviderContainer, List<ShellMessage>)> _queue(
  WidgetTester tester,
  FakeRepository repo, {
  Locale locale = const Locale('en'),
}) async {
  tester.view.physicalSize = const Size(700, 1400);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final container = appContainer(
    repo: repo,
    extra: [signedInAccountProvider.overrideWith((ref) => 'ada')],
  );
  await pumpApp(
    tester,
    const ReviewScreen(),
    container: container,
    at: WaxRoute.review,
    locale: locale,
  );
  final raised = <ShellMessage>[];
  container.listen(shellMessagesProvider, (_, next) {
    if (next != null) raised.add(next);
  });
  return (container, raised);
}

Finder _row(String id) =>
    find.bySemanticsIdentifier(SemanticsIds.reviewRow(id));

/// Checks [ids] and takes the bulk [control].
Future<void> _bulk(
  WidgetTester tester,
  List<String> ids, {
  String control = SemanticsIds.reviewBulkSkip,
}) async {
  await tester.longPress(_row(ids.first));
  await tester.pumpAndSettle();
  for (final id in ids.skip(1)) {
    await tester.tap(_row(id));
    await tester.pumpAndSettle();
  }
  await tester.tap(find.bySemanticsIdentifier(control));
  await tester.pumpAndSettle();
}

/// The bell's problems, each its words, the lines of what is still open, then
/// the rest; every one unread.
List<List<String>> _kept(ProviderContainer container) => [
  for (final row in bellRows(container))
    if (row.problem) ...[
      () {
        expect(row.read, isFalse, reason: row.text);
        return [row.text!, ...row.openNames, ...row.details];
      }(),
    ],
];

void main() {
  FakeRepository three() => FakeRepository()
    ..reviewEntries = [
      testReviewEntry('rv-1', title: 'First Album'),
      testReviewEntry('rv-2', title: 'Second Album'),
      testReviewEntry('rv-3', title: 'Third Album'),
    ];

  testWidgets('a refused decision is kept, and deciding the entry takes it', (
    tester,
  ) async {
    final repo = three();
    final (container, raised) = await _queue(tester, repo);
    repo.reviewError = _busy;
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pumpAndSettle();
    expect(_kept(container).single.first, 'First Album: $_busySaid');
    expect(shellMessageText(raised.last), 'First Album: $_busySaid');

    repo.reviewError = null;
    raised.last.onAction!();
    await tester.pumpAndSettle();
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a key that cannot decide the row is kept, until it is decided', (
    tester,
  ) async {
    final repo = FakeRepository()..reviewEntries = [testReviewEntry('rv-1')];
    final (container, _) = await _queue(tester, repo);
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    await tester.pumpAndSettle();
    expect(
      _kept(container).single.first,
      'Neon Meridian: No candidate to approve',
    );

    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pumpAndSettle();
    expect(bellRows(container), isEmpty);
  });

  group("a decision's warnings", () {
    const cover = 'a.flac: the cover could not be fetched';
    const tags = 'b.flac: the tags could not be written';

    Future<void> decide(WidgetTester tester) async {
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
    }

    testWidgets('are a problem of their own beside the confirmation, which '
        'keeps its Undo, and undoing takes them', (tester) async {
      final repo = _Decides()
        ..reviewEntries = [testReviewEntry('rv-1', revertible: true)]
        ..warnings = const [cover];
      final (container, raised) = await _queue(tester, repo);
      await decide(tester);

      expect(
        [for (final m in raised) shellMessageText(m)],
        ['Decided 1 entry', 'Neon Meridian: $cover'],
      );
      expect(raised.first.actionLabel, 'Undo');
      expect(raised.last.channel, isNot(raised.first.channel));
      expect(_kept(container), [
        ['Neon Meridian: $cover'],
      ]);

      raised.first.onAction!();
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(bellRows(container), isEmpty);
    });

    for (final (locale, said) in const [
      (Locale('en'), 'Neon Meridian: decided, but 2 things could not be done'),
      (
        Locale('es'),
        'Neon Meridian: decidida, pero no se han podido hacer 2 cosas',
      ),
    ]) {
      testWidgets('of several files are one row with a line each, in '
          '$locale', (tester) async {
        final repo = _Decides()
          ..reviewEntries = [testReviewEntry('rv-1')]
          ..warnings = const [cover, tags];
        final (container, _) = await _queue(tester, repo, locale: locale);
        await decide(tester);
        final [text, ...details] = _kept(container).single;
        expect(text, said);
        expect(details, [cover, tags]);
        expect(
          bellRows(container).single.location,
          WaxRoute.reviewEntry('rv-1'),
        );
      });
    }

    test('begin with the entry they are of, once', () {
      final l10n = AppLocalizationsEn();
      expect(
        entrySaid(l10n, 'First Album', '1.flac: tags'),
        'First Album: 1.flac: tags',
      );
      // A single's file is often named as the entry is.
      expect(entrySaid(l10n, 'A - B', 'A - B.mp3: tags'), 'A - B.mp3: tags');
      expect(entrySaid(l10n, null, 'x.mp3: tags'), 'Untitled: x.mp3: tags');
    });

    testWidgets('and its notes are told apart: a note is good news', (
      tester,
    ) async {
      final repo = _Decides()
        ..reviewEntries = [testReviewEntry('rv-1')]
        ..notes = const ['a.mp3: added to The Long Book as a part'];
      final (container, raised) = await _queue(tester, repo);
      await decide(tester);
      expect(
        shellMessageText(raised.single),
        'Decided 1 entry\na.mp3: added to The Long Book as a part',
      );
      expect(bellRows(container), isEmpty);
    });
  });

  group('a bulk decision', () {
    testWidgets('says what took, then one problem for what did not, every '
        'line under it with its entry', (tester) async {
      final repo = three();
      repo.bulkOutcomes.addAll({
        'rv-1': const ReviewBulkOutcome(
          entryId: 'rv-1',
          ok: true,
          warnings: ['1.flac: cover', '2.flac: cover', '3.flac: cover'],
          notes: ['4.flac: brought back Old Song'],
        ),
        'rv-2': const ReviewBulkOutcome(
          entryId: 'rv-2',
          ok: false,
          code: 'conflict',
          error: 'b.flac: destination already exists in the library',
        ),
        'rv-3': const ReviewBulkOutcome(
          entryId: 'rv-3',
          ok: true,
          warnings: ['5.flac: tags'],
        ),
      });
      final (container, raised) = await _queue(tester, repo);
      await _bulk(tester, ['rv-1', 'rv-2', 'rv-3']);

      expect(raised, hasLength(3));
      expect(
        shellMessageText(raised.first),
        'Decided 2 entries\nFirst Album: 4.flac: brought back Old Song',
      );
      expect(raised.first.problem, isFalse);
      expect(_kept(container), [
        [
          'Decided, but not all of it could be done',
          'First Album: 1.flac: cover\n'
              'First Album: 2.flac: cover\n'
              'First Album: 3.flac: cover',
          'Third Album: 5.flac: tags',
        ],
        [
          '1 entry could not be decided\n'
              'b.flac: destination already exists in the library',
          'Second Album: b.flac: destination already exists in the library',
        ],
      ]);
    });

    testWidgets('stops naming an entry once it is decided alone', (
      tester,
    ) async {
      final repo = three();
      for (final id in ['rv-1', 'rv-2']) {
        repo.bulkOutcomes[id] = ReviewBulkOutcome(
          entryId: id,
          ok: false,
          code: 'conflict',
          error: '$id.flac: destination already exists in the library',
        );
      }
      final (container, _) = await _queue(tester, repo);
      await _bulk(tester, ['rv-1', 'rv-2']);
      final [_, ...both] = _kept(container).single;
      expect(both, [
        'First Album: rv-1.flac: destination already exists in the library',
        'Second Album: rv-2.flac: destination already exists in the library',
      ]);

      await tester.sendKeyEvent(LogicalKeyboardKey.escape);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.entryId, 'rv-1');
      expect(_kept(container).single.skip(1), [both.last]);
    });

    testWidgets('with nothing wrong is good news alone', (tester) async {
      final (container, raised) = await _queue(tester, three());
      await _bulk(tester, ['rv-1', 'rv-2']);
      expect(shellMessageText(raised.single), 'Decided 2 entries');
      expect(bellRows(container), isEmpty);
    });

    testWidgets('keeps its row for what is left, by whichever way the rest '
        'is decided', (tester) async {
      final repo = three();
      for (final id in ['rv-1', 'rv-2']) {
        repo.bulkOutcomes[id] = ReviewBulkOutcome(
          entryId: id,
          ok: false,
          code: 'catalog-busy',
          error: 'busy',
        );
      }
      final (container, raised) = await _queue(tester, repo);
      await _bulk(tester, ['rv-1', 'rv-2']);
      expect(_kept(container), hasLength(1));
      final retry = raised.last;
      expect(retry.actionLabel, 'Retry');

      // One by its key, on its own.
      repo.bulkOutcomes.clear();
      await tester.sendKeyEvent(LogicalKeyboardKey.escape);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.entryId, 'rv-1');
      expect(_kept(container), hasLength(1));

      // The other by the bar's Retry.
      retry.onAction!();
      await tester.pumpAndSettle();
      expect(repo.decideBulkCalls.last.entryIds, ['rv-2']);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('leaves what its Retry does not send unread', (tester) async {
      final repo = three();
      repo.bulkOutcomes.addAll(const {
        'rv-1': ReviewBulkOutcome(
          entryId: 'rv-1',
          ok: true,
          warnings: ['1.flac: tags'],
        ),
        'rv-2': ReviewBulkOutcome(
          entryId: 'rv-2',
          ok: false,
          code: 'catalog-busy',
          error: 'busy',
        ),
        'rv-3': ReviewBulkOutcome(
          entryId: 'rv-3',
          ok: false,
          code: 'conflict',
          error: 'b.flac: destination already exists in the library',
        ),
      });
      final (container, raised) = await _queue(tester, repo);
      await _bulk(tester, ['rv-1', 'rv-2', 'rv-3']);
      repo.bulkOutcomes.remove('rv-2');
      raised.singleWhere((m) => m.actionLabel == 'Retry').onAction!();
      await tester.pumpAndSettle();
      expect(repo.decideBulkCalls.last.entryIds, ['rv-2']);
      final lines = _kept(container).expand((row) => row);
      expect(lines, contains('First Album: 1.flac: tags'));
      expect(
        lines,
        contains(
          'Third Album: b.flac: destination already exists in the library',
        ),
      );
    });

    testWidgets('refused an entry which, decided alone, leaves nothing on the '
        'bell, and nor does one warned of and undone', (tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry('rv-1'),
          testReviewEntry('rv-2', revertible: true),
        ]
        ..bulkOutcomes['rv-1'] = const ReviewBulkOutcome(
          entryId: 'rv-1',
          ok: false,
          code: 'conflict',
          error: 'b.flac: destination already exists in the library',
        )
        ..bulkOutcomes['rv-2'] = const ReviewBulkOutcome(
          entryId: 'rv-2',
          ok: true,
          warnings: ['5.flac: tags'],
        );
      final (container, _) = await _queue(tester, repo);
      await _bulk(tester, ['rv-1', 'rv-2']);
      expect(_kept(container), hasLength(2));

      await tester.sendKeyEvent(LogicalKeyboardKey.escape);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.entryId, 'rv-1');
      expect(_kept(container), hasLength(1), reason: 'rv-2 is still short');

      repo.reviewEntries = [
        testReviewEntry('rv-2', status: 'applied', revertible: true),
      ];
      GoRouter.of(tester.element(find.byType(ReviewScreen)))
          .go(WaxRoute.reviewEntry('rv-2'));
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewRevert));
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, ['rv-2']);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('tells an entry held back, which its own decision settles', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry('rv-1', best: _best),
          testReviewEntry('rv-2', title: 'Second Album'),
        ];
      final (container, raised) = await _queue(tester, repo);
      await _bulk(tester, [
        'rv-1',
        'rv-2',
      ], control: SemanticsIds.reviewBulkApprove);
      expect(shellMessageText(raised.first), 'Decided 1 entry');
      expect(_kept(container).single, [
        '1 entry has no candidate to approve, so open it to decide',
        'Second Album',
      ]);

      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.entryId, 'rv-2');
      expect(bellRows(container), isEmpty);
    });

    testWidgets('that never reached the server is kept, until it does', (
      tester,
    ) async {
      final repo = three();
      final (container, _) = await _queue(tester, repo);
      repo.reviewError = const WaxDeckApiException(
        code: 'transport',
        message: 'no route',
      );
      await _bulk(tester, ['rv-1', 'rv-2']);
      expect(_kept(container).single.skip(1), ['First Album', 'Second Album']);

      repo.reviewError = null;
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
      await tester.pumpAndSettle();
      expect(repo.decideBulkCalls.last.entryIds, ['rv-1', 'rv-2']);
      expect(bellRows(container), isEmpty);
    });
  });

  testWidgets('an Undo that was refused names its entry, on its bar too', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..reviewEntries = [
        testReviewEntry('rv-1', title: 'First Album', revertible: true),
        testReviewEntry('rv-2', title: 'Second Album'),
      ];
    final (container, raised) = await _queue(tester, repo);
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pumpAndSettle();
    final undo = raised.last.onAction!;
    repo.reviewError = _busy;
    undo();
    await tester.pumpAndSettle();
    expect(_kept(container).single, [_busySaid, 'First Album: Undo']);
    expect(shellMessageText(raised.last), 'First Album: Undo: $_busySaid');

    repo.reviewError = null;
    undo();
    await tester.pumpAndSettle();
    expect(bellRows(container), isEmpty);
  });

  testWidgets(
    'a Revert and a search again that were refused name their entry',
    (tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry(
            'rv-1',
            title: 'First Album',
            status: 'applied',
            revertible: true,
          ),
          testReviewEntry('rv-2', title: 'Second Album'),
        ]
        ..reviewEntryDetails['rv-2'] = ReviewEntryDetail(
          id: 'rv-2',
          kind: 'import',
          status: 'pending',
          mediaType: MediaType.music,
          origin: 'scan',
          title: 'Second Album',
          trackCount: 1,
          createdAt: DateTime.utc(2026, 7, 1),
          identifyFailure: 'exhausted',
        );
      final (container, _) = await _queue(tester, repo);
      final router = GoRouter.of(tester.element(find.byType(ReviewScreen)));
      Future<void> open(String id) async {
        router.go(WaxRoute.reviewEntry(id));
        await tester.pumpAndSettle();
      }

      await open('rv-1');
      repo.reviewError = _busy;
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewRevert));
      await tester.pumpAndSettle();
      expect(_kept(container).single, [_busySaid, 'First Album: Revert']);

      repo.reviewError = null;
      await open('rv-2');
      repo.reviewError = _busy;
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyRetry),
      );
      await tester.pumpAndSettle();
      expect(_kept(container).first, [_busySaid, 'Second Album: Search again']);
    },
  );

  for (final (error, kept) in const [
    (_busy, true),
    (
      WaxDeckApiException(
        code: 'invalid-request',
        message: 'type an artist or a title to search for',
      ),
      false,
    ),
  ]) {
    testWidgets('a search for something else refused with ${error.code} is '
        '${kept ? 'on the bell' : 'under its fields alone'}', (tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [testReviewEntry('rv-2', title: 'Second Album')]
        ..reviewEntryDetails['rv-2'] = ReviewEntryDetail(
          id: 'rv-2',
          kind: 'import',
          status: 'pending',
          mediaType: MediaType.music,
          origin: 'scan',
          title: 'Second Album',
          trackCount: 1,
          createdAt: DateTime.utc(2026, 7, 1),
          identifyOverride: const ReviewOverride(artist: 'Nas'),
        );
      final (container, _) = await _queue(tester, repo);
      GoRouter.of(tester.element(find.byType(ReviewScreen)))
          .go(WaxRoute.reviewEntry('rv-2'));
      await tester.pumpAndSettle();
      final submit = find.bySemanticsIdentifier(
        SemanticsIds.reviewIdentifySubmit,
      );
      await Scrollable.ensureVisible(tester.element(submit), alignment: 0.5);
      await tester.pumpAndSettle();
      repo.reviewError = error;
      await tester.tap(submit);
      await tester.pumpAndSettle();
      if (!kept) {
        expect(find.text(error.message), findsOneWidget);
        expect(bellRows(container), isEmpty);
        return;
      }
      expect(_kept(container).single, [
        _busySaid,
        'Second Album: Search again',
      ]);
    });
  }

  testWidgets('more rows that could not be loaded are kept, until they are', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..reviewEntries = [for (var i = 0; i < 60; i++) testReviewEntry('rv-$i')];
    final (container, _) = await _queue(tester, repo);
    final queue = container.read(reviewQueueProvider.notifier);
    repo.reviewError = _busy;
    await queue.loadMore();
    await tester.pumpAndSettle();
    expect(
      _kept(container).single.first,
      'Could not load more. Scroll to retry.',
    );

    repo.reviewError = null;
    final gate = repo.reviewQueueGate = Completer<void>();
    unawaited(queue.loadMore());
    await tester.pump();
    expect(_kept(container), hasLength(1), reason: 'nothing loaded yet');
    gate.complete();
    await tester.pumpAndSettle();
    expect(container.read(reviewQueueProvider).value!.entries, hasLength(60));
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a matching mode refused is kept, until it is set', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(
        authenticated: true,
        user: WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']),
      ),
    )..setLibraryMatchingError = _busy;
    repo.libraries.add(const LibraryInfo(pid: 'lb-1', name: 'Music'));
    final (container, raised) = await _queue(tester, repo);
    Future<void> review() async {
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.matchingMenu));
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(
          SemanticsIds.matchingOption('lb-1', 'review'),
        ),
      );
      await tester.pumpAndSettle();
    }

    await review();
    expect(_kept(container).single, [_busySaid, 'Matching for Music']);
    repo.setLibraryMatchingError = null;
    await review();
    expect(bellRows(container), isEmpty);
    expect(shellMessageText(raised.last), 'Saved for Music: Review everything');
  });

  for (final (locale, on, off) in const [
    (
      Locale('en'),
      'Saved for Music: Auto-apply confident singles',
      'Saved for Music: Do not auto-apply singles',
    ),
    (
      Locale('es'),
      'Guardado para Music: Aplicar automáticamente las coincidencias seguras '
          'de archivos sueltos',
      'Guardado para Music: No aplicar automáticamente los archivos sueltos',
    ),
  ]) {
    testWidgets('the singles switch says which way it went, in $locale', (
      tester,
    ) async {
      final repo = FakeRepository(
        sessionState: const SessionState(
          authenticated: true,
          user: WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']),
        ),
      );
      repo.libraries.add(const LibraryInfo(pid: 'lb-1', name: 'Music'));
      final (_, raised) = await _queue(tester, repo, locale: locale);
      for (final said in [on, off]) {
        await tester.tap(find.bySemanticsIdentifier(SemanticsIds.matchingMenu));
        await tester.pumpAndSettle();
        final row = find.bySemanticsIdentifier(
          SemanticsIds.matchingSingles('lb-1'),
        );
        await tester.ensureVisible(row);
        await tester.tap(row);
        await tester.pumpAndSettle();
        expect(shellMessageText(raised.last), said);
      }
    });
  }
}
