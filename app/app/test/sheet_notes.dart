import 'package:flutter_test/flutter_test.dart';

/// [text] said by [sheet] itself: inside it, on screen without a scroll,
/// and read out to a screen reader.
void expectSaidIn(WidgetTester tester, Finder sheet, String text) {
  final line = find.descendant(of: sheet, matching: find.text(text));
  expect(line.hitTestable(), findsOneWidget);
  expect(tester.getSemantics(line).flagsCollection.isLiveRegion, isTrue);
}
