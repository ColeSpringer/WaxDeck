/// Driving a piece of work whose page is left before the server answers,
/// and reading what reached the bell.
library;

import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
// Override lives here rather than in the root library.
import 'package:flutter_riverpod/misc.dart' show Override;
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';

/// [screen] pushed over a blank page, over [repo], signed in so a report
/// has a bell to go to. Not settled with [settles] off, for a screen that
/// draws something under way for as long as it is up.
Future<ProviderContainer> openPushed(
  WidgetTester tester,
  Widget screen,
  FakeRepository repo, {
  List<Override> extra = const <Override>[],
  bool settles = true,
}) async {
  final container = appContainer(
    repo: repo,
    extra: [signedInAccountProvider.overrideWith((ref) => 'ada'), ...extra],
  );
  await mountApp(tester, screen, container: container, pushed: true);
  if (settles) {
    await tester.pumpAndSettle();
  } else {
    await frames(tester);
  }
  return container;
}

/// Lets frames run without settling: a control waiting on the server may
/// animate for as long as it waits.
Future<void> frames(WidgetTester tester) async {
  for (var i = 0; i < 6; i++) {
    await tester.pump(const Duration(milliseconds: 100));
  }
}

/// Goes back from the pushed page holding a [screen].
Future<void> leavePage(WidgetTester tester, Type screen) async {
  GoRouter.of(tester.element(find.byType(screen))).pop();
  await frames(tester);
  expect(find.byType(screen), findsNothing, reason: 'the page was left');
}

/// The server answers what [gate] held.
Future<void> answer(WidgetTester tester, Completer<void> gate) async {
  gate.complete();
  await frames(tester);
}

List<WaxNotification> bellRows(ProviderContainer container) =>
    container.read(localNotificationsProvider);

List<String> bellWords(ProviderContainer container) => [
  for (final row in bellRows(container))
    // A problem keeps the words it was raised in.
    row.text ?? row.words!(AppLocalizationsEn()),
];

/// Keeps a failure of each of [subjects] on the bell, one row each, for a
/// test of what takes them back.
void keepProblems(
  ProviderContainer container,
  ShellChannel channel,
  List<String> subjects,
) {
  for (final subject in subjects) {
    container
        .read(shellMessengerProvider)
        .problem(
          '${channel.name} $subject',
          about: NotificationKind.library,
          channel: channel,
          subject: subject,
        );
  }
}
