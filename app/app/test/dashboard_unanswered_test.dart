import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/admin/dashboard_screen.dart';
import 'package:waxdeck/src/shell/navigation_history.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';

/// The dashboard says that an outside source does not answer for as long as
/// one does not, and leads to the screen that says more.
void main() {
  Finder tile() =>
      find.bySemanticsIdentifier(SemanticsIds.adminTile('unanswered'));

  SourceUnanswered source(String id, String name, {required int minutes}) =>
      SourceUnanswered(
        provider: id,
        providerName: name,
        since: DateTime.now().subtract(const Duration(minutes: 20)),
        nextTryAt: DateTime.now().add(Duration(minutes: minutes, seconds: 30)),
        reason: 'timed out',
      );

  Future<FakeRepository> pump(
    WidgetTester tester,
    List<SourceUnanswered> unanswered, {
    Locale locale = const Locale('en'),
  }) async {
    tester.view.physicalSize = const Size(1280, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository()..unansweredSources = unanswered;
    await pumpApp(
      tester,
      const AdminDashboardScreen(),
      container: appContainer(repo: repo),
      locale: locale,
    );
    return repo;
  }

  Finder inTile(String text) =>
      find.descendant(of: tile(), matching: find.text(text));

  for (final (locale, label, next, count) in const [
    (Locale('en'), 'Not answering', 'Next try in 12 min', '2 sources'),
    (Locale('es'), 'Sin responder', 'Próximo intento en 12 min', '2 fuentes'),
  ]) {
    testWidgets('one is named, several are counted, with the soonest try '
        '($locale)', (tester) async {
      final archive = source(
        'coverartarchive',
        'Cover Art Archive',
        minutes: 12,
      );
      await pump(tester, [archive], locale: locale);
      expect(inTile(label), findsOneWidget);
      expect(inTile('Cover Art Archive'), findsOneWidget);
      expect(inTile(next), findsOneWidget);

      await tester.pumpWidget(const SizedBox());
      await pump(tester, [
        source('acoustid', 'AcoustID', minutes: 25),
        archive,
      ], locale: locale);
      expect(inTile(count), findsOneWidget);
      expect(inTile(next), findsOneWidget);
    });
  }

  testWidgets('it comes and goes with the dashboard open', (tester) async {
    final repo = await pump(tester, const []);
    expect(tile(), findsNothing);

    repo.unansweredSources = [source('musicbrainz', 'MusicBrainz', minutes: 2)];
    await tester.pump(const Duration(minutes: 1));
    await tester.pumpAndSettle();
    expect(inTile('MusicBrainz'), findsOneWidget);

    repo.unansweredError = const WaxDeckApiException(
      code: 'transport',
      message: 'connection refused',
    );
    await tester.pump(const Duration(minutes: 1));
    await tester.pumpAndSettle();
    expect(tile(), findsNothing, reason: 'a failed read says nothing');

    repo.unansweredError = null;
    await tester.pump(const Duration(minutes: 1));
    await tester.pumpAndSettle();
    expect(inTile('MusicBrainz'), findsOneWidget);

    repo.unansweredSources = const [];
    await tester.pump(const Duration(minutes: 1));
    await tester.pumpAndSettle();
    expect(tile(), findsNothing);
    expect(repo.enrichmentStatusReads, 0, reason: 'it counts the library');
  });

  testWidgets('the next try is the soonest still ahead, and none once all '
      'have passed', (tester) async {
    final late = source('acoustid', 'AcoustID', minutes: -3);
    await pump(tester, [late, source('deezer', 'Deezer', minutes: 12)]);
    expect(inTile('Next try in 12 min'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await pump(tester, [late]);
    expect(inTile('AcoustID'), findsOneWidget);
    expect(find.textContaining('Next try'), findsNothing);
  });

  testWidgets('it leads to the sources', (tester) async {
    await pump(tester, [source('musicbrainz', 'MusicBrainz', minutes: 2)]);
    final router = GoRouter.of(
      tester.element(find.byType(AdminDashboardScreen)),
    );
    await tester.ensureVisible(tile());
    await tester.tap(tile());
    await tester.pumpAndSettle();
    expect(pageOnTop(router)!.location, WaxRoute.adminEnrichment);
  });
}
