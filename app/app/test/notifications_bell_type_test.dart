import 'package:flutter/rendering.dart' show RenderParagraph;
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/notifications/notifications_bell.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'bundled_type.dart';
import 'fakes.dart';

// In the type the app ships, on a phone: how much of a report the three
// lines of its row hold.
void main() {
  setUpAll(loadBundledType);

  for (final locale in const [Locale('en'), Locale('es')]) {
    testWidgets('a delete that kept some files says so on the bell in '
        '${locale.languageCode}, under what went', (tester) async {
      tester.view.physicalSize = const Size(360, 640);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final container = await pumpApp(
        tester,
        const Scaffold(body: NotificationsBell()),
        locale: locale,
        container: appContainer(
          repo: FakeRepository(sessionState: testListenerSession()),
        ),
      );
      await container.read(authControllerProvider.future);
      await tester.pumpAndSettle();
      final l10n = tester.element(find.byType(NotificationsBell)).l10n;
      final went = l10n.libraryDeleteTrashDone(9);
      final stayed = l10n.libraryDeleteTrashPartial(3, 12);
      container
          .read(shellMessengerProvider)
          .report('$went\n$stayed', about: NotificationKind.library);
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.notificationsBell),
      );
      await tester.pumpAndSettle();

      final drawn = tester.renderObject<RenderParagraph>(
        find.textContaining(stayed),
      );
      final end = drawn.getPositionForOffset(
        drawn.size.bottomRight(const Offset(0, -1)),
      );
      final seen = drawn.text.toPlainText().substring(0, end.offset);
      expect(seen, contains(went));
      // How many stayed, at the least, before any cut.
      expect(seen, contains(stayed.substring(0, '3 of 12 files'.length)));
    });
  }
}
