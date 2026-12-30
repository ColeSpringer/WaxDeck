import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

/// Where the open dialog's surface is.
Rect dialogSurface(WidgetTester tester) => tester.getRect(
  find
      .descendant(of: find.byType(Dialog), matching: find.byType(Material))
      .first,
);

/// Sets the window's size until the test ends.
void setWindow(WidgetTester tester, Size size) {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
}

/// Checks that the open form dialog, showing all it can, is as tall as its
/// [WaxFormDialog.tallest] says, which is rounded up to ten. For a test
/// that loaded the bundled type: the stand-in face wraps lines early.
Future<void> expectTallest(WidgetTester tester) async {
  setWindow(tester, const Size(1280, 2000));
  await tester.pumpAndSettle();
  expect(
    (dialogSurface(tester).height / 10).ceil() * 10,
    tester.widget<WaxFormDialog>(find.byType(WaxFormDialog)).tallest,
  );
}
