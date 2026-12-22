import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/player/player_screen.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';

final _l10n = AppLocalizationsEn();

/// The five tab roots, by location and what each calls itself.
final _tabs = <(String, String)>[
  (WaxRoute.home, _l10n.homeTitle),
  (WaxRoute.music, _l10n.musicTitle),
  (WaxRoute.podcasts, _l10n.podcastsTitle),
  (WaxRoute.books, _l10n.booksTitle),
  (WaxRoute.radio, _l10n.radioTitle),
];

Finder _byId(String id) => find.bySemanticsIdentifier(id);
final _bell = _byId(SemanticsIds.notificationsBell);
final _search = _byId(SemanticsIds.searchAction);

/// The whole app in a window [width] wide, for an administrator who may add
/// to the library, with one unread row in the inbox.
Future<ProviderContainer> _pump(WidgetTester tester, double width) async {
  tester.view.physicalSize = Size(width, 800);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final at = DateTime.now();
  final container = appContainer(
    repo:
        FakeRepository(
            sessionState: const SessionState(
              authenticated: true,
              user: WaxDeckUser(
                id: 'us-1',
                username: 'sam',
                roles: <String>['admin'],
                uploadEnabled: true,
              ),
            ),
          )
          ..inbox = <ServerNotification>[
            ServerNotification(
              id: 'nf-1',
              event: 'backup-completed',
              title: 'A backup completed',
              body: '',
              createdAt: at,
              updatedAt: at,
            ),
          ],
  );
  await pumpWholeApp(tester, container: container, disableAnimations: true);
  await container.read(authControllerProvider.future);
  await container.read(notificationsProvider.future);
  await tester.pumpAndSettle();
  return container;
}

void main() {
  // From rail width up nothing else on the page need say there is news: a
  // short window scrolls the sidebar's own row out of view.
  for (final width in <double>[700, 1000, 1280]) {
    testWidgets('$width wide, every tab has the bell, and it and search stand '
        'in one place on all of them', (tester) async {
      final container = await _pump(tester, width);
      final router = container.read(routerProvider);
      final bells = <Rect>{};
      final searches = <Rect>{};
      for (final (location, title) in _tabs) {
        router.go(location);
        await tester.pumpAndSettle();
        expect(_bell, findsOneWidget, reason: title);
        expect(
          tester.getSemantics(_bell).label,
          _l10n.bellUnread(1),
          reason: title,
        );
        bells.add(tester.getRect(_bell));
        searches.add(tester.getRect(_search));
      }
      expect(bells, hasLength(1));
      expect(searches, hasLength(1));
      expect(searches.single.right, bells.single.left);
    });
  }

  testWidgets('on a phone the bell is Home\'s, and the account control says '
      'there is news on every tab', (tester) async {
    final container = await _pump(tester, 390);
    final router = container.read(routerProvider);
    for (final (location, title) in _tabs) {
      router.go(location);
      await tester.pumpAndSettle();
      expect(
        _bell,
        location == WaxRoute.home ? findsOneWidget : findsNothing,
        reason: title,
      );
      expect(
        tester.getSemantics(_byId(SemanticsIds.navAccount)).value,
        'Something waiting',
        reason: title,
      );
    }
  });

  testWidgets('the bell opens where it stands: a row it lists leads on, and '
      'the player it opens closes onto the same tab', (tester) async {
    final container = await _pump(tester, 1280);
    final router = container.read(routerProvider)..go(WaxRoute.music);
    await tester.pumpAndSettle();
    container
        .read(shellMessengerProvider)
        .report('Skipped a track', about: NotificationKind.playback);
    await tester.pumpAndSettle(const Duration(seconds: 6));

    final row = container.read(localNotificationsProvider).single;
    await tester.tap(_bell);
    await tester.pumpAndSettle();
    expect(
      _byId(SemanticsIds.notificationRow('backup-completed', 'nf-1')),
      findsOneWidget,
    );
    await tester.tap(_byId(row.semanticsId));
    await tester.pumpAndSettle();
    expect(find.byType(PlayerScreen), findsOneWidget);

    router.pop();
    await tester.pumpAndSettle();
    expect(find.byType(PlayerScreen), findsNothing);
    expect(router.state.uri.path, WaxRoute.music);
    expect(_bell, findsOneWidget);
  });
}
