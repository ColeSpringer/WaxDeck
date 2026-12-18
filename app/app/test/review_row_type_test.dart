import 'package:flutter/rendering.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/review/review_controller.dart';
import 'package:waxdeck/src/review/review_screen.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'bundled_type.dart';
import 'fakes.dart';

// A decided queue row's worded status beside the entry's picture, in the
// faces the app ships: the square test glyphs are about twice as wide, so
// the narrowest list could hold no status in them at all.

Finder _row(String id) =>
    find.bySemanticsIdentifier(SemanticsIds.reviewRow(id));

/// Every decided status, in a download's row with a picture, by row: a
/// Keep as is filed under the suggested name has words of its own.
const _statuses = <(String, String, String)>[
  ('applied', 'applied', 'Aplicada'),
  ('auto-applied', 'auto-applied', 'Aplicada automáticamente'),
  ('as-is', 'as-is', 'Conservada tal cual'),
  ('suggested', 'as-is', 'Nombre sugerido'),
  ('unofficial', 'unofficial', 'Lanzamiento no oficial'),
  ('skipped', 'skipped', 'Omitida'),
  ('discarded', 'discarded', 'Descartada'),
  ('reverted', 'reverted', 'Revertida'),
];

ProviderContainer _decided() {
  final repo = FakeRepository()
    ..reviewEntries = [
      for (final (row, status, _) in _statuses)
        testReviewEntry(
          'rv-$row',
          kind: 'import',
          origin: 'acquisition',
          status: status,
          filedName: row == 'suggested'
              ? const ReviewName(artist: 'Mono Tides', title: 'Long Dive')
              : null,
          artUrl: '/api/v1/items/al-1/art?v=1',
        ),
    ]
    ..reviewEntryDetails['rv-1'] = ReviewEntryDetail(
      id: 'rv-1',
      kind: 'match',
      status: 'pending',
      mediaType: MediaType.music,
      origin: 'scan',
      trackCount: 1,
      createdAt: DateTime.utc(2026, 7, 1),
    );
  return appContainer(repo: repo)
    ..read(reviewFilterProvider.notifier).select(ReviewFilter.decided);
}

/// Fails where the line leading with [status] in [id]'s row cuts into
/// it: the line's tail may give way to an ellipsis, the status may not.
void _expectWhole(WidgetTester tester, String id, String status) {
  final row = _row(id);
  expect(
    find.descendant(of: row, matching: find.byType(ArtworkImage)),
    findsOneWidget,
    reason: '$id draws its picture',
  );
  final paragraph = tester.renderObject<RenderParagraph>(
    find.descendant(of: row, matching: find.textContaining('$status: ')),
  );
  if (!paragraph.didExceedMaxLines) return;
  final text = paragraph.text.toPlainText();
  final painter = TextPainter(
    text: TextSpan(
      text: '${text.substring(0, text.indexOf(status) + status.length)}\u2026',
      style: paragraph.text.style,
    ),
    textDirection: paragraph.textDirection,
    textScaler: paragraph.textScaler,
    maxLines: 1,
  )..layout();
  addTearDown(painter.dispose);
  expect(
    painter.width,
    lessThanOrEqualTo(paragraph.constraints.maxWidth),
    reason: '$id: "$status" is cut',
  );
}

void main() {
  setUpAll(loadBundledType);

  group("a decided row's status reads whole beside its picture", () {
    testWidgets('in the narrowest list beside an open entry', (tester) async {
      tester.view
        ..physicalSize = const Size(
          ReviewSurface.listMin + WaxSplitter.hitWidth + ReviewSurface.paneMin,
          1000,
        )
        ..devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await mountApp(
        tester,
        const ReviewSurface(openEntryId: 'rv-1'),
        container: _decided(),
        routed: false,
        locale: const Locale('es'),
      );
      await tester.pumpAndSettle();

      expect(
        tester.getSize(_row('rv-applied')).width,
        lessThanOrEqualTo(ReviewSurface.listMin),
      );
      for (final (row, _, label) in _statuses) {
        _expectWhole(tester, 'rv-$row', label);
      }

      // Selecting puts a tick on each row, which takes none of the width.
      await tester.longPress(_row('rv-applied'));
      await tester.pumpAndSettle();
      for (final (row, _, label) in _statuses) {
        _expectWhole(tester, 'rv-$row', label);
      }
    });

    testWidgets('on a phone with larger text', (tester) async {
      tester.view
        ..physicalSize = const Size(360, 800)
        ..devicePixelRatio = 1;
      tester.platformDispatcher.textScaleFactorTestValue = 1.3;
      addTearDown(tester.view.reset);
      addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
      await mountApp(
        tester,
        const ReviewScreen(),
        container: _decided(),
        routed: false,
        locale: const Locale('es'),
      );
      await tester.pumpAndSettle();

      for (final (row, _, label) in _statuses) {
        _expectWhole(tester, 'rv-$row', label);
      }
    });
  });
}
