import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/settings/settings_registry.dart';
import 'package:waxdeck/src/settings/settings_section_screen.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'wax_finders.dart';
import 'scroll_lane.dart';

const _user = WaxDeckUser(
  id: 'us-01JZX5N8QW3F4V9T2B7KDEXAMPLE',
  username: 'admin',
  roles: ['admin'],
);

/// These controls live in the Account section now (the similarity
/// readout in Server), which is where the settings rebuild put them; the
/// widgets themselves are unchanged.
Future<void> _mount(
  WidgetTester tester,
  FakeRepository repo, {
  SettingsSection section = SettingsSection.account,
}) => mountApp(
  tester,
  SettingsSectionScreen(section: section),
  container: appContainer(repo: repo),
);

FakeRepository _signedInRepo() => FakeRepository(
  sessionState: const SessionState(authenticated: true, user: _user),
);

/// A similarity status the server fails to read while [down].
class _SimilarityDown extends FakeRepository {
  _SimilarityDown()
    : super(sessionState: const SessionState(authenticated: true, user: _user));

  var down = true;

  @override
  Future<SimilarityStatus> getSimilarityStatus() async {
    if (down) {
      throw const WaxDeckApiException(
        code: 'internal',
        message: 'boom',
        statusCode: 500,
      );
    }
    return super.getSimilarityStatus();
  }
}

Future<void> _show(WidgetTester tester, Key key) => tester.scrollUntilVisible(
  find.byKey(key),
  200,
  scrollable: find.byType(Scrollable).first,
);

void main() {
  testWidgets('the similarity readout draws a skeleton while it loads', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(800, 320);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = _signedInRepo()..similarityStatusGate = Completer<void>();
    await _mount(tester, repo, section: SettingsSection.server);
    await tester.pump();
    await tester.scrollUntilVisible(
      find.byType(SkeletonShapes),
      200,
      scrollable: find.byType(Scrollable).first,
    );
    expect(find.byType(SkeletonShapes), findsOneWidget);
    expect(find.byType(WaxSpinner), findsNothing);
  });

  testWidgets('the shared-stats switch round-trips the opt-out', (
    tester,
  ) async {
    final repo = _signedInRepo();
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await _show(tester, const Key(SemanticsIds.sharedStatsSwitch));
    final switchFinder = find.descendant(
      of: find.byKey(const Key(SemanticsIds.sharedStatsSwitch)),
      matching: find.byType(WaxSwitch),
    );
    // Nothing stored yet reads as included.
    expect(tester.widget<WaxSwitch>(switchFinder).value, isTrue);

    await tester.tap(switchFinder);
    await tester.pumpAndSettle();
    expect(repo.prefs.sharedStatsOptOut, isTrue);
    expect(tester.widget<WaxSwitch>(switchFinder).value, isFalse);

    await tester.tap(switchFinder);
    await tester.pumpAndSettle();
    expect(repo.prefs.sharedStatsOptOut, isFalse);
  });

  testWidgets('a switch whose write fails once its page was left is on the '
      'bell, leading back to it', (tester) async {
    final gate = Completer<void>();
    final repo = _signedInRepo()
      ..putPrefsGate = gate
      ..putPrefsError = const WaxDeckApiException(
        code: 'transport-timeout',
        message: 'no answer',
      );
    final container = await pumpWholeApp(
      tester,
      container: appContainer(repo: repo),
    );
    final at = WaxRoute.settingsSection(SettingsSection.account);
    final router = container.read(routerProvider)..go(at);
    await tester.pumpAndSettle();
    await _show(tester, const Key(SemanticsIds.sharedStatsSwitch));
    await tester.tap(
      find.descendant(
        of: find.byKey(const Key(SemanticsIds.sharedStatsSwitch)),
        matching: find.byType(WaxSwitch),
      ),
    );
    await tester.pump();
    router.go(WaxRoute.radio);
    await tester.pumpAndSettle();
    gate.complete();
    await tester.pumpAndSettle();

    expect(reportedOnBell(container), [
      'The server did not answer in time.\nInclude me in server-wide stats',
    ]);
    expect(container.read(notificationsViewProvider).rows.single.location, at);
    await tester.pump(const Duration(seconds: 5));
  });

  testWidgets('a setting refused, then saved, leaves nothing on the bell', (
    tester,
  ) async {
    final repo = _signedInRepo()
      ..putPrefsError = const WaxDeckApiException(
        code: 'transport-timeout',
        message: 'no answer',
      );
    final container = await pumpWholeApp(
      tester,
      container: appContainer(repo: repo),
    );
    container
        .read(routerProvider)
        .go(WaxRoute.settingsSection(SettingsSection.account));
    await tester.pumpAndSettle();
    await _show(tester, const Key(SemanticsIds.sharedStatsSwitch));
    final toggle = find.descendant(
      of: find.byKey(const Key(SemanticsIds.sharedStatsSwitch)),
      matching: find.byType(WaxSwitch),
    );
    await tester.tap(toggle);
    await tester.pumpAndSettle();
    expect(reportedOnBell(container), [
      'The server did not answer in time.\nInclude me in server-wide stats',
    ]);
    expect(container.read(unseenNotificationsProvider), 1);

    repo.putPrefsError = null;
    await tester.tap(toggle);
    await tester.pumpAndSettle();
    expect(repo.prefs.sharedStatsOptOut, isTrue);
    expect(reportedOnBell(container), isEmpty);
    await tester.pump(const Duration(seconds: 10));
  });

  testWidgets('the timezone editor saves and shows the stored zone', (
    tester,
  ) async {
    final repo = _signedInRepo();
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await _show(tester, const Key(SemanticsIds.timezoneEdit));
    await tester.tap(find.byKey(const Key(SemanticsIds.timezoneEdit)));
    await tester.pumpAndSettle();

    expect(
      tester.widget(find.byKey(const Key('timezone-field'))),
      isA<WaxTextField>(),
    );
    expect(waxControl<WaxButton>(SemanticsIds.timezoneSave), findsOneWidget);
    await tester.enterText(
      find.byKey(const Key('timezone-field')),
      'Europe/Amsterdam',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.timezoneSave));
    await tester.pumpAndSettle();

    expect(repo.prefs.timezone, 'Europe/Amsterdam');
    expect(find.byKey(const Key('timezone-field')), findsNothing);
    expect(find.text('Europe/Amsterdam'), findsOneWidget);
  });

  testWidgets('a rejected timezone shows the server message in place', (
    tester,
  ) async {
    final repo = _signedInRepo()
      ..putPrefsError = const WaxDeckApiException(
        code: 'invalid-request',
        message: 'unknown timezone',
        statusCode: 400,
      );
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await _show(tester, const Key(SemanticsIds.timezoneEdit));
    await tester.tap(find.byKey(const Key(SemanticsIds.timezoneEdit)));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.byKey(const Key('timezone-field')),
      'Middle/Earth',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.timezoneSave));
    await tester.pumpAndSettle();

    // The dialog stays open with the validation feedback.
    expect(find.byKey(const Key('timezone-field')), findsOneWidget);
    expect(find.text('unknown timezone'), findsOneWidget);
    expect(repo.prefs.timezone, isNull);
  });

  testWidgets("a timezone lost to a dropped connection is said in the app's "
      'words', (tester) async {
    final repo = _signedInRepo()
      ..putPrefsError = const WaxDeckApiException(
        code: 'transport',
        message: 'DioException [connection error]',
      );
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await _show(tester, const Key(SemanticsIds.timezoneEdit));
    await tester.tap(find.byKey(const Key(SemanticsIds.timezoneEdit)));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.byKey(const Key('timezone-field')),
      'Europe/Amsterdam',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.timezoneSave));
    await tester.pumpAndSettle();

    expect(
      tester
          .widget<WaxTextField>(find.byKey(const Key('timezone-field')))
          .errorText,
      AppLocalizationsEn().errorNetwork,
    );
    expect(find.textContaining('DioException'), findsNothing);
  });

  // Dismissed while the server answers: the section under it stays,
  // whether the answer comes as the dialog leaves or once it has gone, and
  // a refusal reaches the shell instead.
  for (final refused in <bool>[false, true]) {
    for (final gone in <bool>[false, true]) {
      testWidgets('a timezone dismissed while it saves leaves the section '
          'up, ${refused ? 'refused' : 'saved'} '
          '${gone ? 'once the dialog has gone' : 'as it leaves'}', (
        tester,
      ) async {
        final gate = Completer<void>();
        final repo = _signedInRepo()..putPrefsGate = gate;
        if (refused) {
          repo.putPrefsError = const WaxDeckApiException(
            code: 'invalid-request',
            message: 'unknown timezone',
            statusCode: 400,
          );
        }
        await mountApp(
          tester,
          const SettingsSectionScreen(section: SettingsSection.account),
          container: appContainer(repo: repo),
          pushed: true,
        );
        await tester.pumpAndSettle();
        await _show(tester, const Key(SemanticsIds.timezoneEdit));
        await tester.tap(find.byKey(const Key(SemanticsIds.timezoneEdit)));
        await tester.pumpAndSettle();
        await tester.enterText(
          find.byKey(const Key('timezone-field')),
          'Europe/Amsterdam',
        );
        await tester.tap(find.bySemanticsIdentifier(SemanticsIds.timezoneSave));
        await tester.pump();

        // The scrim.
        await tester.tapAt(const Offset(4, 4));
        if (gone) {
          await tester.pumpAndSettle();
        } else {
          await tester.pump();
        }
        gate.complete();
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        expect(find.byType(SettingsSectionScreen), findsOneWidget);
        expect(find.byKey(const Key('timezone-field')), findsNothing);
        if (refused) {
          expect(shellMessageText(raisedMessage(tester)), 'unknown timezone');
        }
      });
    }
  }

  testWidgets('the share-links row opens the shares screen', (tester) async {
    final repo = _signedInRepo();
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await _show(tester, const Key(SemanticsIds.openShareLinks));
    await tester.tap(find.byKey(const Key(SemanticsIds.openShareLinks)));
    await tester.pumpAndSettle();

    expect(find.text('No share links yet'), findsOneWidget);
  });

  testWidgets('a similarity status that fails says why, and asking again '
      'reads it', (tester) async {
    final repo = _SimilarityDown()
      ..similarityStatus = const SimilarityStatus(
        enabled: true,
        embeddedTracks: 80,
        totalTracks: 100,
        coveragePct: 80,
        queueDepth: 5,
      );
    await _mount(tester, repo, section: SettingsSection.server);
    // Past the default ladder's ten attempts: the failure is final.
    await tester.pump(const Duration(seconds: 40));
    await tester.pump();

    final en = AppLocalizationsEn();
    final retry = find.widgetWithText(WaxButton, 'Try again');
    await tester.scrollUntilVisible(
      retry,
      200,
      scrollable: find.byType(Scrollable).first,
    );
    expect(find.text(en.settingsSimilarityError), findsOneWidget);
    expect(find.text(en.errorInternal), findsOneWidget);
    repo.down = false;
    await tester.tap(retry);
    await tester.pumpAndSettle();
    expect(find.text('Coverage 80%'), findsOneWidget);
  });

  testWidgets('administrators see the sonic-similarity coverage', (
    tester,
  ) async {
    final repo = _signedInRepo()
      ..similarityStatus = const SimilarityStatus(
        enabled: true,
        model: 'wax-embed-1',
        dims: 512,
        embeddedTracks: 80,
        totalTracks: 100,
        coveragePct: 80,
        queueDepth: 5,
      );
    await _mount(tester, repo, section: SettingsSection.server);
    await tester.pumpAndSettle();

    await _show(tester, const Key('similarity-status'));
    expect(find.text('Coverage 80%'), findsOneWidget);
    expect(find.text('80 of 100 tracks analyzed, 5 queued'), findsOneWidget);
  });
  testWidgets('clearing the timezone returns to the server default', (
    tester,
  ) async {
    final repo = _signedInRepo()
      ..prefs = const Prefs(timezone: 'Europe/Amsterdam');
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await _show(tester, const Key(SemanticsIds.timezoneEdit));
    await tester.tap(find.byKey(const Key(SemanticsIds.timezoneEdit)));
    await tester.pumpAndSettle();

    await tester.enterText(find.byKey(const Key('timezone-field')), '');
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.timezoneSave));
    await tester.pumpAndSettle();

    expect(repo.prefs.timezone, isNull);
    expect(find.text('Server default'), findsOneWidget);
  });

  testWidgets('the timezone editor keeps clear of its scrollbar', (
    tester,
  ) async {
    tester.view.devicePixelRatio = 1;
    tester.view.physicalSize = const Size(1280, 600);
    addTearDown(tester.view.reset);
    final repo = _signedInRepo()
      ..putPrefsError = const WaxDeckApiException(
        code: 'invalid-request',
        message: 'unknown timezone',
        statusCode: 400,
      );
    await _mount(tester, repo);
    await tester.pumpAndSettle();
    await _show(tester, const Key(SemanticsIds.timezoneEdit));
    await tester.tap(find.byKey(const Key(SemanticsIds.timezoneEdit)));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.byKey(const Key('timezone-field')),
      'Middle/Earth',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.timezoneSave));
    await tester.pumpAndSettle();
    expectScrollLanesClear(tester, 'the zone and the refusal');
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));
}
