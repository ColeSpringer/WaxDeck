import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/review/review_entry_screen.dart';
import 'package:waxdeck/src/review/review_screen.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'bundled_type.dart';
import 'fakes.dart';

/// The queue's word on an entry whose best candidate is an album the
/// library has: its row, the `a` key and a bulk approve.
void main() {
  CandidateSummary best(CandidateInLibrary? inLibrary) => CandidateSummary(
    mbid: 'mb-1',
    title: 'Neon Meridian',
    artist: 'The Cardinal Waves',
    similarityPct: 94,
    inLibrary: inLibrary,
  );
  const release = CandidateInLibrary(match: 'release', trackCount: 9);
  const held = CandidateInLibrary(
    match: 'release',
    trackCount: 9,
    heldTracks: 1,
  );

  Finder row(String id) =>
      find.bySemanticsIdentifier(SemanticsIds.reviewRow(id));
  Finder mark(String id) => find.descendant(
    of: row(id),
    matching: find.byWidgetPredicate(
      (w) => w is WaxIcon && w.glyph == WaxIcons.library,
    ),
  );

  Future<ProviderContainer> pump(
    WidgetTester tester,
    FakeRepository repo, {
    Size size = const Size(700, 1400),
    Locale locale = const Locale('en'),
    bool routed = false,
  }) {
    tester.view.physicalSize = size;
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    return pumpApp(
      tester,
      const ReviewScreen(),
      container: appContainer(repo: repo),
      routed: routed,
      locale: locale,
    );
  }

  FakeRepository queue() => FakeRepository()
    ..reviewEntries = [
      testReviewEntry('rv-1', best: best(release), trackCount: 1),
      testReviewEntry(
        'rv-2',
        best: best(const CandidateInLibrary(match: 'edition', trackCount: 9)),
        trackCount: 1,
      ),
      testReviewEntry('rv-3', best: best(held), trackCount: 1),
      testReviewEntry('rv-4', best: best(null), trackCount: 1),
      testReviewEntry(
        'rv-5',
        best: best(const CandidateInLibrary(match: 'box-set', trackCount: 9)),
        trackCount: 1,
      ),
      // The best an earlier search left is not what the row says.
      testReviewEntry(
        'rv-6',
        best: best(release),
        trackCount: 1,
        identifyFailure: 'exhausted',
      ),
    ];

  group('a row says its best candidate is in the library', () {
    for (final (locale, ours, edition, heldSaid) in [
      (
        'en',
        'In your library',
        'Another edition is in your library',
        '1 track already on it',
      ),
      (
        'es',
        'En tu biblioteca',
        'Otra edición en tu biblioteca',
        '1 pista ya está en ese álbum',
      ),
    ]) {
      testWidgets('in words where there is room, in $locale', (tester) async {
        await tester.runAsync(loadBundledType);
        await pump(tester, queue(), locale: Locale(locale));
        String spoken(String id) => tester.getSemantics(row(id)).label;
        void drawn(String id, String words, Matcher matcher) => expect(
          find.descendant(of: row(id), matching: find.text(words)),
          matcher,
          reason: '$id: $words',
        );

        drawn('rv-1', ours, findsOneWidget);
        drawn('rv-2', edition, findsOneWidget);
        drawn('rv-3', ours, findsOneWidget);
        expect(spoken('rv-1'), contains(', $ours, '));
        expect(spoken('rv-1'), isNot(contains(heldSaid)));
        expect(spoken('rv-2'), contains(', $edition, '));
        expect(spoken('rv-3'), contains(', $ours, $heldSaid, '));
        for (final id in ['rv-1', 'rv-2', 'rv-3']) {
          expect(mark(id), findsOneWidget, reason: id);
        }
        for (final id in ['rv-4', 'rv-5', 'rv-6']) {
          expect(mark(id), findsNothing, reason: id);
          expect(spoken(id), isNot(contains(ours)), reason: id);
        }
      });
    }

    testWidgets('by its mark alone on a phone, whose line the candidate '
        'fills', (tester) async {
      await tester.runAsync(loadBundledType);
      await pump(tester, queue(), size: const Size(360, 800));
      expect(mark('rv-1'), findsOneWidget);
      expect(find.text('In your library'), findsNothing);
      expect(
        tester.getSemantics(row('rv-1')).label,
        contains('In your library'),
      );
      expect(tester.takeException(), isNull);
    });
  });

  for (final (locale, scale) in [('es', 1.0), ('en', 1.0), ('es', 1.6)]) {
    testWidgets('its words give way before the candidate does, in $locale at '
        'text ${scale}x', (tester) async {
      await tester.runAsync(loadBundledType);
      tester.platformDispatcher.textScaleFactorTestValue = scale;
      addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
      final words = locale == 'es'
          ? 'Álbum en tu biblioteca, edición desconocida'
          : 'Album in your library, edition unknown';
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry(
            'rv-1',
            best: best(const CandidateInLibrary(match: 'album', trackCount: 9)),
            duplicateCount: 12,
          ),
        ];
      final container = appContainer(repo: repo);
      final drew = <bool>[];
      for (var width = 520.0; width <= 1400; width += 40) {
        tester.view.physicalSize = Size(width, 800);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        await pumpApp(
          tester,
          const ReviewScreen(),
          container: container,
          routed: false,
          locale: Locale(locale),
        );
        final summary = find.descendant(
          of: row('rv-1'),
          matching: find.textContaining('94'),
        );
        expect(mark('rv-1'), findsOneWidget, reason: '$width');
        final worded = find.text(words).evaluate().isNotEmpty;
        // At larger text the chip alone can leave less.
        if (worded || scale == 1) {
          expect(
            tester.getSize(summary.first).width,
            greaterThanOrEqualTo(180 * scale),
            reason: '$width',
          );
        }
        drew.add(worded);
      }
      expect(drew.first, isFalse);
      expect(drew.last, isTrue);
    });
  }

  testWidgets('a opens an entry whose album has its song already, and '
      'approves one it can join', (tester) async {
    final repo = FakeRepository()
      ..reviewEntries = [
        testReviewEntry('rv-1', best: best(release)),
        testReviewEntry('rv-2', best: best(held)),
      ];
    await pump(tester, repo, routed: true);
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls.single.entryId, 'rv-1');
    expect(find.byType(ReviewEntryScreen), findsNothing);

    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    await tester.pumpAndSettle();
    if (find.byType(ReviewEntryScreen).evaluate().isEmpty) {
      // The cursor fell to no row with the one decided.
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.pumpAndSettle();
    }
    expect(repo.decideReviewCalls, hasLength(1));
    expect(find.byType(ReviewEntryScreen), findsOneWidget);
  });

  testWidgets('u decides it from the list: it files no release', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..reviewEntries = [testReviewEntry('rv-1', best: best(held))];
    await pump(tester, repo, routed: true);
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyU);
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls.single.action, 'unofficial');
  });

  for (final (locale, words) in [
    ('en', "2 entries' albums already have the song, so open each to decide"),
    (
      'es',
      'Los álbumes de 2 entradas ya tienen la canción, así que abre cada una '
          'para decidir',
    ),
  ]) {
    testWidgets('a bulk approve holds such entries back, in $locale', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry('rv-1', best: best(release)),
          testReviewEntry('rv-2', best: best(held)),
          testReviewEntry('rv-3', best: best(held)),
        ];
      final container = await pump(tester, repo, locale: Locale(locale));
      await tester.longPress(row('rv-1'));
      await tester.pumpAndSettle();
      for (final id in ['rv-2', 'rv-3']) {
        await tester.tap(row(id));
        await tester.pumpAndSettle();
      }
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewBulkApprove),
      );
      await tester.pumpAndSettle();

      expect(repo.decideBulkCalls.single.entryIds, ['rv-1']);
      expect(shellMessageText(container.read(shellMessagesProvider)), words);
    });
  }

  testWidgets('a bulk skip still decides them', (tester) async {
    final repo = FakeRepository()
      ..reviewEntries = [testReviewEntry('rv-1', best: best(held))];
    await pump(tester, repo);
    await tester.longPress(row('rv-1'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewBulkSkip));
    await tester.pumpAndSettle();
    expect(repo.decideBulkCalls.single.entryIds, ['rv-1']);
  });
}
