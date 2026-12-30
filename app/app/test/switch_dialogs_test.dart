import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/admin/libraries_screen.dart';
import 'package:waxdeck/src/library/item_detach.dart';
import 'package:waxdeck/src/library/item_kind.dart';
import 'package:waxdeck/src/sharing/share_dialog.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'bundled_type.dart';
import 'dialog_surface.dart';
import 'fakes.dart';
import 'scroll_lane.dart';

/// The small dialogs that ask something with a switch, where there is
/// least room for them: a phone on its side.
void main() {
  Future<void> fits(
    WidgetTester tester, {
    required Widget page,
    required FutureOr<void> Function(BuildContext context) open,
    required String last,
    required String confirm,
    void Function(FakeRepository repo)? seed,
  }) async {
    await tester.runAsync(loadBundledType);
    setWindow(tester, const Size(740, 360));
    final repo = FakeRepository();
    seed?.call(repo);
    await mountApp(tester, page, container: appContainer(repo: repo));
    await tester.pumpAndSettle();
    await open(tester.element(find.byType(page.runtimeType)));
    await tester.pumpAndSettle();
    expect(tester.takeException(), isNull);

    final control = find.bySemanticsIdentifier(last);
    await tester.ensureVisible(control);
    await tester.pumpAndSettle();
    expect(control.hitTestable(), findsOneWidget);
    expect(find.bySemanticsIdentifier(confirm).hitTestable(), findsOneWidget);

    setWindow(tester, const Size(1280, 600));
    await tester.pumpAndSettle();
    expectScrollLanesClear(tester, 'at 1280 wide');
  }

  const page = SizedBox.expand();
  final linux = TargetPlatformVariant.only(TargetPlatform.linux);

  testWidgets('a share link', (tester) async {
    await fits(
      tester,
      page: page,
      open: (context) => unawaited(
        showShareLinkDialog(
          context,
          pid: 'ep-1',
          title: 'Episode One',
          positionMs: 90000,
        ),
      ),
      last: SemanticsIds.shareStartAt,
      confirm: SemanticsIds.shareCreate,
    );
  }, variant: linux);

  testWidgets('taking a track off its release', (tester) async {
    await fits(
      tester,
      page: page,
      open: (context) =>
          unawaited(confirmDetachItem(context, pid: 'tr-1', title: 'One')),
      last: SemanticsIds.itemMenuDetachWriteBack,
      confirm: SemanticsIds.itemMenuDetachConfirm,
    );
  }, variant: linux);

  testWidgets('a change of kind', (tester) async {
    await fits(
      tester,
      page: page,
      open: (context) => unawaited(
        confirmSetKind(context, pids: ['tr-1', 'tr-2'], to: 'audiobook'),
      ),
      last: SemanticsIds.kindWriteBack,
      confirm: SemanticsIds.kindConfirm,
    );
  }, variant: linux);

  testWidgets('a rescan', (tester) async {
    await fits(
      tester,
      page: const LibrariesScreen(),
      open: (_) => tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.libraryRescan('lb-1')),
      ),
      last: SemanticsIds.libraryRescanForce,
      confirm: SemanticsIds.libraryRescanConfirm,
      seed: (repo) => repo.libraries.add(
        const LibraryInfo(pid: 'lb-1', name: 'music', path: '/srv/music'),
      ),
    );
  }, variant: linux);
}
