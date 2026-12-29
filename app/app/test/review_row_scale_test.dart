import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/review/review_controller.dart';
import 'package:waxdeck/src/review/review_screen.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'android_text_scale.dart';
import 'app_host.dart';
import 'bundled_type.dart';
import 'fakes.dart';
import 'localized_host.dart';

// Queue rows at the text sizes Android's font slider offers, scaled
// linearly and as Android 14 scales them, in the faces the app ships:
// every row is drawn at one extent, so the tallest kind decides it, and
// none may overflow it.

Finder _row(String id) =>
    find.bySemanticsIdentifier(SemanticsIds.reviewRow(id));

const _best = CandidateSummary(
  mbid: 'mb-1',
  title: 'Neon Meridian',
  artist: 'The Cardinal Waves',
  similarityPct: 94,
);

/// Each row kind, pending and decided.
List<ReviewEntry> _kinds() => [
  testReviewEntry('rv-plain', origin: 'upload', best: _best),
  testReviewEntry(
    'rv-copies',
    origin: 'upload',
    best: _best,
    duplicateCount: 12,
  ),
  testReviewEntry(
    'rv-held',
    origin: 'upload',
    best: const CandidateSummary(
      mbid: 'mb-1',
      title: 'Neon Meridian',
      artist: 'The Cardinal Waves',
      similarityPct: 94,
      inLibrary: CandidateInLibrary(match: 'edition', trackCount: 9),
    ),
    duplicateCount: 12,
  ),
  testReviewEntry('rv-identifying', origin: 'acquisition', identifying: true),
  testReviewEntry('rv-none', origin: 'acquisition'),
  testReviewEntry(
    'rv-applied',
    kind: 'import',
    origin: 'acquisition',
    status: 'auto-applied',
    best: _best,
    artUrl: '/api/v1/items/al-1/art?v=1',
  ),
  testReviewEntry(
    'rv-kept',
    origin: 'upload',
    status: 'as-is',
    duplicateCount: 2,
  ),
];

ProviderContainer _queue(ReviewFilter filter) {
  final repo = FakeRepository()
    ..reviewEntries = _kinds()
    ..reviewEntryDetails['rv-open'] = ReviewEntryDetail(
      id: 'rv-open',
      kind: 'match',
      status: 'pending',
      mediaType: MediaType.music,
      origin: 'scan',
      trackCount: 1,
      createdAt: DateTime.utc(2026, 7, 1),
    );
  return appContainer(repo: repo)
    ..read(reviewFilterProvider.notifier).select(filter);
}

/// Frames enough to lay out and draw, for rows whose spinner never lets
/// the frames settle.
Future<void> _frames(WidgetTester tester) async {
  for (var i = 0; i < 5; i++) {
    await tester.pump(const Duration(milliseconds: 100));
  }
}

void main() {
  setUpAll(loadBundledType);

  for (final (layout, size, surface) in [
    ('on a 360 px phone', const Size(360, 800), const ReviewScreen()),
    (
      'in the narrowest list beside an open entry',
      const Size(
        ReviewSurface.listMin + WaxSplitter.hitWidth + ReviewSurface.paneMin,
        1000,
      ),
      const ReviewSurface(openEntryId: 'rv-open'),
    ),
  ]) {
    for (final (text, linear, android) in <(String, double?, TextScaler?)>[
      for (final scale in const [1.0, 1.3, 1.5, 1.8, 2.0])
        ('x$scale', scale, null),
      for (final step in androidTextSteps)
        ('Android x$step', null, AndroidTextScaler(step)),
    ]) {
      for (final filter in const [ReviewFilter.pending, ReviewFilter.decided]) {
        testWidgets('${filter.name} rows fit $layout at text $text, in '
            'Spanish, selecting or not', (tester) async {
          tester.view
            ..physicalSize = size
            ..devicePixelRatio = 1;
          addTearDown(tester.view.reset);
          if (linear != null) {
            tester.platformDispatcher.textScaleFactorTestValue = linear;
            addTearDown(
              tester.platformDispatcher.clearTextScaleFactorTestValue,
            );
          }
          const locale = Locale('es');
          final container = _queue(filter);
          if (android != null) {
            await mountHost(
              tester,
              MediaQuery(
                data: MediaQueryData(textScaler: android),
                child: localizedHost(surface, locale: locale),
              ),
              container: container,
            );
          } else {
            await mountApp(
              tester,
              surface,
              container: container,
              routed: false,
              locale: locale,
            );
          }
          await _frames(tester);
          final ids = [
            for (final entry in _kinds())
              if ((entry.status == 'pending') ==
                  (filter == ReviewFilter.pending))
                entry.id,
          ];

          void expectFit(String when) {
            final error = tester.takeException();
            expect(error, isNull, reason: '$when: $error');
            final heights = {
              for (final id in ids)
                if (_row(id).evaluate().isNotEmpty)
                  tester.getSize(_row(id)).height,
            };
            expect(heights, hasLength(1), reason: '$when: one extent');
            if (linear == 1.0) expect(heights.single, 76, reason: when);
          }

          expectFit('drawn');
          await tester.longPress(_row(ids.first));
          await _frames(tester);
          expectFit('selecting');
        });
      }
    }
  }
}
