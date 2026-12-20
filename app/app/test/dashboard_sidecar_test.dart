import 'dart:async';

import 'package:flutter/widgets.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/admin/admin_providers.dart';
import 'package:waxdeck/src/admin/dashboard_screen.dart';
import 'package:waxdeck/src/l10n/formats.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_es.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import 'app_host.dart';
import 'fakes.dart';

/// The dashboard says how the YouTube sidecar answered its last check:
/// ready, asleep, refused by YouTube and when it tries again, its browser
/// lost, or not answering. A server without one shows no tile.
void main() {
  final en = AppLocalizationsEn();
  Finder tile() =>
      find.bySemanticsIdentifier(SemanticsIds.adminTile('sidecar'));

  Future<void> pump(
    WidgetTester tester,
    SidecarStatus status, {
    Locale locale = const Locale('en'),
  }) async {
    tester.view.physicalSize = const Size(1280, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository()..sidecarStatus = status;
    await pumpApp(
      tester,
      const AdminDashboardScreen(),
      container: appContainer(repo: repo),
      locale: locale,
    );
  }

  SidecarStatus answered(
    String state, {
    bool reachable = true,
    int launchFailures = 0,
    int refusedSessions = 0,
    DateTime? retryAt,
    int? failedChecks,
  }) => SidecarStatus(
    configured: true,
    reachable: reachable,
    state: state,
    launchFailures: launchFailures,
    refusedSessions: refusedSessions,
    retryAt: retryAt,
    failedChecks: failedChecks,
    checkedAt: DateTime.now().subtract(const Duration(minutes: 3)),
  );

  Finder inTile(String text) =>
      find.descendant(of: tile(), matching: find.text(text));

  // The slot stays empty until an answer says a sidecar is there, so a
  // server without one never shifts the tiles after it.
  for (final (name, configured) in [
    ('without one', false),
    ('with one', true),
  ]) {
    testWidgets('a server $name shows the tile only once it says so', (
      tester,
    ) async {
      tester.view.physicalSize = const Size(1280, 1600);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final repo = _HeldSidecar();
      await mountApp(
        tester,
        const AdminDashboardScreen(),
        container: appContainer(repo: repo),
      );
      await tester.pump();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.adminTile('health')),
        findsOneWidget,
      );
      expect(tile(), findsNothing);
      repo.answer.complete(
        configured
            ? answered('ready')
            : const SidecarStatus(
                configured: false,
                reachable: false,
                state: 'not-configured',
                launchFailures: 0,
                refusedSessions: 0,
              ),
      );
      await tester.pumpAndSettle();
      expect(tile(), configured ? findsOneWidget : findsNothing);
    });
  }

  testWidgets('before its first check it reads checking', (tester) async {
    await pump(
      tester,
      const SidecarStatus(
        configured: true,
        reachable: false,
        state: 'checking',
        launchFailures: 0,
        refusedSessions: 0,
      ),
    );
    expect(inTile(en.adminTileSidecar), findsOneWidget);
    expect(inTile(en.adminSidecarChecking), findsOneWidget);
  });

  testWidgets('the tile follows the probe while the dashboard is open', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(1280, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository()
      ..sidecarStatus = const SidecarStatus(
        configured: true,
        reachable: false,
        state: 'checking',
        launchFailures: 0,
        refusedSessions: 0,
      );
    await pumpApp(
      tester,
      const AdminDashboardScreen(),
      container: appContainer(repo: repo),
    );
    expect(inTile(en.adminSidecarChecking), findsOneWidget);
    repo.sidecarStatus = answered('ready');
    await tester.pump(sidecarStatusPoll);
    await tester.pump();
    expect(inTile(en.adminSidecarReady), findsOneWidget);
  });

  testWidgets('a ready sidecar says when it was checked', (tester) async {
    await pump(tester, answered('ready'));
    expect(inTile(en.adminSidecarReady), findsOneWidget);
    expect(inTile(en.adminSidecarChecked(en.relMinutesAgo(3))), findsOneWidget);
  });

  testWidgets('an asleep sidecar wakes on the next download', (tester) async {
    await pump(tester, answered('asleep'));
    expect(inTile(en.adminSidecarAsleep), findsOneWidget);
    expect(inTile(en.adminSidecarAsleepCaption), findsOneWidget);
  });

  for (final (name, l10n, locale) in <(String, AppLocalizations, Locale)>[
    ('en', en, const Locale('en')),
    ('es', AppLocalizationsEs(), const Locale('es')),
  ]) {
    testWidgets('a refused sidecar names YouTube and when it retries ($name)', (
      tester,
    ) async {
      final at = DateTime.now().add(const Duration(minutes: 12, seconds: 30));
      await pump(
        tester,
        answered('refused', launchFailures: 4, retryAt: at),
        locale: locale,
      );
      expect(inTile(l10n.adminSidecarRefused), findsOneWidget);
      expect(
        inTile(l10n.adminSidecarRefusedRetry(l10n.relativeUntil(at))),
        findsOneWidget,
      );
    });
  }

  // With no wait ahead, run out or never sent, the next download tries
  // again. The tile reads the state and the wait alone: which count put
  // the server in refused is the server's to say (sidecar_test.go).
  for (final (shape, status) in [
    (
      'its wait over',
      answered(
        'refused',
        launchFailures: 2,
        retryAt: DateTime.now().subtract(const Duration(minutes: 1)),
      ),
    ),
    ('no wait sent', answered('refused', refusedSessions: 4)),
  ]) {
    for (final (name, l10n, locale) in <(String, AppLocalizations, Locale)>[
      ('en', en, const Locale('en')),
      ('es', AppLocalizationsEs(), const Locale('es')),
    ]) {
      testWidgets('a refused sidecar with $shape tries on the next download '
          '($name)', (tester) async {
        await pump(tester, status, locale: locale);
        expect(inTile(l10n.adminSidecarRefused), findsOneWidget);
        expect(inTile(l10n.adminSidecarRefusedNextDownload), findsOneWidget);
      });
    }
  }

  testWidgets('one failed check reads as recovering on its own', (
    tester,
  ) async {
    await pump(tester, answered('failing', failedChecks: 1));
    expect(inTile(en.adminSidecarFailing), findsOneWidget);
    expect(inTile(en.adminSidecarFailingCaption), findsOneWidget);
  });

  testWidgets('a check that keeps failing says to look at its container', (
    tester,
  ) async {
    await pump(tester, answered('failing', failedChecks: 2));
    expect(inTile(en.adminSidecarFailingStuck), findsOneWidget);
    expect(inTile(en.adminSidecarFailingStuckCaption), findsOneWidget);
  });

  testWidgets('a sidecar that does not answer reads unreachable', (
    tester,
  ) async {
    await pump(tester, answered('unreachable', reachable: false));
    expect(inTile(en.adminSidecarUnreachable), findsOneWidget);
    expect(inTile(en.adminSidecarUnreachableCaption), findsOneWidget);
  });
}

/// A repository whose sidecar read waits for [answer].
class _HeldSidecar extends FakeRepository {
  final answer = Completer<SidecarStatus>();

  @override
  Future<SidecarStatus> getSidecarStatus() => answer.future;
}
