import 'package:flutter/rendering.dart' show RenderParagraph;
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/notifications/notifications_screen.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';

Finder _byId(String id) => find.bySemanticsIdentifier(id);

Future<ProviderContainer> _pump(
  WidgetTester tester, {
  Locale locale = const Locale('en'),
}) async {
  tester.view.physicalSize = const Size(1000, 2000);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return pumpApp(
    tester,
    const NotificationsScreen(),
    locale: locale,
    container: appContainer(
      repo: FakeRepository(
        sessionState: const SessionState(
          authenticated: true,
          user: WaxDeckUser(id: 'us-1', username: 'sam', roles: <String>[]),
        ),
      ),
    ),
  );
}

/// The router the screen is mounted in. Held before a tap that
/// navigates: the screen goes with it, so asking afterwards finds no
/// element to ask.
GoRouter _router(WidgetTester tester) =>
    GoRouter.of(tester.element(find.byType(NotificationsScreen)));

String _location(GoRouter router) =>
    router.routerDelegate.currentConfiguration.uri.toString();

void main() {
  testWidgets('says what happened and where it says it', (tester) async {
    final container = await _pump(tester);
    container
        .read(localNotificationsProvider.notifier)
        .recordDownloadCompleted(at: DateTime.now());
    await tester.pumpAndSettle();

    expect(_byId(SemanticsIds.notificationsScreen), findsOneWidget);
    expect(find.text('A download finished.'), findsOneWidget);
    // The second half of the topic, and the reason this is a destination
    // rather than the bell drawn larger: the delivery targets were a row
    // inside a settings section nobody looking for "stop telling me
    // about this" would think to open.
    expect(_byId(SemanticsIds.notifyTargetAdd), findsOneWidget);
  });

  testWidgets('a row is a link to the surface it is about', (tester) async {
    final container = await _pump(tester);
    final repo = container.read(repositoryProvider) as FakeRepository;
    final router = _router(tester);
    repo.inbox = <ServerNotification>[
      ServerNotification(
        id: 'nf-show',
        event: 'feed-disabled',
        title: 'A show kept failing',
        body: 'Alpha stopped refreshing',
        targetPid: 'pc-1',
        createdAt: DateTime.now(),
        updatedAt: DateTime.now(),
      ),
    ];
    container.invalidate(notificationsProvider);
    await tester.pumpAndSettle();

    await tester.tap(
      _byId(SemanticsIds.notificationRow('feed-disabled', 'nf-show')),
    );
    await tester.pumpAndSettle();

    // The entity the row named, not the kind's own surface.
    expect(_location(router), WaxRoute.show('pc-1'));
  });

  testWidgets('reading the list is something the reader says', (tester) async {
    final container = await _pump(tester);
    final notifications = container.read(localNotificationsProvider.notifier);

    // Arriving no longer reads everything for you. It did when the list
    // was this session's alone: nothing outlived the page, so the only
    // thing a badge over an open list could mean was noise. An inbox
    // outlives it, and rows on it are work; the affordance is what says
    // the work is done.
    notifications.recordDownloadCompleted(at: DateTime.now());
    await tester.pumpAndSettle();
    expect(container.read(unseenNotificationsProvider), 1);

    await tester.tap(_byId(SemanticsIds.notificationsMarkAllRead));
    await tester.pumpAndSettle();
    expect(container.read(unseenNotificationsProvider), 0);
    // And the control goes with the badge it clears.
    expect(_byId(SemanticsIds.notificationsMarkAllRead), findsNothing);
  });

  testWidgets('an inbox row says whether it has been dealt with, and can '
      'be thrown away', (tester) async {
    final container = await _pump(tester);
    final repo = container.read(repositoryProvider) as FakeRepository;
    repo.inbox = <ServerNotification>[
      ServerNotification(
        id: 'nf-1',
        event: 'backup-completed',
        title: 'A backup completed',
        body: 'All of it',
        createdAt: DateTime.now(),
        updatedAt: DateTime.now(),
      ),
    ];
    container.invalidate(notificationsProvider);
    await tester.pumpAndSettle();

    expect(find.textContaining('Unread'), findsOneWidget);
    expect(
      find.text('A backup completed'),
      findsNothing,
      reason: "a known event is worded in this app's own words",
    );
    expect(find.text('Backup finished'), findsOneWidget);

    await tester.tap(_byId(SemanticsIds.notificationDelete('nf-1')));
    await tester.pumpAndSettle();

    expect(repo.inboxDeleted, <String>['nf-1']);
    expect(find.text('Backup finished'), findsNothing);
  });

  testWidgets('a download that skipped videos names each of them, and leads '
      'to Tasks', (tester) async {
    final container = await _pump(tester);
    final repo = container.read(repositoryProvider) as FakeRepository;
    final router = _router(tester);
    final body = <String>[
      'Live sets: 12 videos were skipped.',
      for (var i = 1; i <= 12; i++) 'Video $i: This video is private.',
    ].join('\n');
    repo.inbox = <ServerNotification>[
      ServerNotification(
        id: 'nf-1',
        event: 'download-incomplete',
        title: 'Server title',
        body: body,
        createdAt: DateTime.now(),
        updatedAt: DateTime.now(),
      ),
    ];
    container.invalidate(notificationsProvider);
    await tester.pumpAndSettle();

    expect(find.text('Download finished without some videos'), findsOneWidget);
    final drawn = tester.renderObject<RenderParagraph>(
      find.textContaining('Live sets: 12 videos were skipped.'),
    );
    expect(drawn.didExceedMaxLines, isFalse);
    expect(drawn.text.toPlainText(), contains(body));
    await tester.tap(
      _byId(SemanticsIds.notificationRow('download-incomplete', 'nf-1')),
    );
    await tester.pumpAndSettle();
    expect(_location(router), WaxRoute.tasks);
  });

  testWidgets('Clear asks first, and empties the list when answered', (
    tester,
  ) async {
    final container = await _pump(tester);
    container
        .read(localNotificationsProvider.notifier)
        .recordDownloadCompleted(at: DateTime.now());
    await tester.pumpAndSettle();

    // Cancelled, the list stands: this deletes durable history on every
    // device, so the first tap is not the decision.
    await tester.tap(_byId(SemanticsIds.notificationsClear));
    await tester.pumpAndSettle();
    expect(
      find.descendant(
        of: find.byType(AlertDialog),
        matching: find.byType(WaxButton),
      ),
      findsNWidgets(2),
    );
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(container.read(notificationsViewProvider).rows, hasLength(1));

    await tester.tap(_byId(SemanticsIds.notificationsClear));
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.notificationsClearConfirm));
    await tester.pumpAndSettle();

    expect(container.read(notificationRowsProvider), isEmpty);
    // The control goes with the rows: an empty list has nothing to clear.
    expect(_byId(SemanticsIds.notificationsClear), findsNothing);
    expect(find.text('Nothing to report'), findsOneWidget);
  });

  testWidgets('an empty session is a legitimate state, not a broken page', (
    tester,
  ) async {
    await _pump(tester);

    expect(find.text('Nothing to report'), findsOneWidget);
    // Said out loud, because the halves keep different promises: the inbox
    // reaches the other device, this device's problems outlive a relaunch
    // here, and its other news does not.
    expect(find.textContaining('for 30 days or until deleted'), findsOneWidget);
  });

  group('a report', () {
    Future<(ProviderContainer, ShellMessenger)> signedIn(
      WidgetTester tester, {
      Locale locale = const Locale('en'),
    }) async {
      final container = await _pump(tester, locale: locale);
      await container.read(authControllerProvider.future);
      await tester.pumpAndSettle();
      return (container, container.read(shellMessengerProvider));
    }

    List<WaxNotification> rows(ProviderContainer container) =>
        container.read(notificationsViewProvider).rows;

    for (final (locale, title) in <(Locale, String)>[
      (const Locale('en'), 'Library'),
      (const Locale('es'), 'Biblioteca'),
    ]) {
      testWidgets('is titled by its surface in $locale and says the whole of '
          'its news', (tester) async {
        final (container, messenger) = await signedIn(tester, locale: locale);
        String said(AppLocalizations l10n) => <String>[
          l10n.metadataMergedReady,
          for (var line = 1; line <= 6; line++) 'track-$line.flac',
          l10n.metadataWriteBackWarning,
        ].join('\n');
        messenger.reportLocalized(said, about: NotificationKind.library);
        await tester.pumpAndSettle();

        final row = _byId(rows(container).single.semanticsId);
        expect(
          find.descendant(of: row, matching: find.text(title)),
          findsOneWidget,
        );
        final l10n = lookupAppLocalizations(locale);
        final detail = find.descendant(
          of: row,
          matching: find.textContaining(said(l10n)),
        );
        expect(detail, findsOneWidget);
        expect(
          tester.renderObject<RenderParagraph>(detail).didExceedMaxLines,
          isFalse,
        );
      });
    }

    testWidgets('of a whole upload names every file it kept', (tester) async {
      final (container, messenger) = await signedIn(tester);
      final details = <String>[
        for (var i = 1; i <= 10; i++) 'track $i.flac: Not enough room',
        'and 4 more',
      ];
      messenger.report(
        '14 files were not uploaded',
        about: NotificationKind.uploads,
        details: details,
      );
      await tester.pumpAndSettle();
      final row = _byId(
        container.read(notificationsViewProvider).rows.single.semanticsId,
      );
      final drawn = tester.renderObject<RenderParagraph>(
        find.descendant(
          of: row,
          matching: find.textContaining('14 files were not uploaded'),
        ),
      );
      for (final line in details) {
        expect(drawn.text.toPlainText(), contains(line));
      }
      expect(drawn.didExceedMaxLines, isFalse);
    });

    testWidgets('of one kind with another is a row each, and Delete takes '
        'one', (tester) async {
      final (container, messenger) = await signedIn(tester);
      messenger
        ..report('a.flac failed', about: NotificationKind.uploads)
        ..report('b.flac failed', about: NotificationKind.uploads);
      await tester.pumpAndSettle();
      expect(find.textContaining('a.flac failed'), findsOneWidget);
      expect(find.textContaining('b.flac failed'), findsOneWidget);

      await tester.tap(
        _byId(SemanticsIds.notificationDelete(rows(container).last.rowId!)),
      );
      await tester.pumpAndSettle();
      expect(find.textContaining('a.flac failed'), findsNothing);
      expect(find.textContaining('b.flac failed'), findsOneWidget);
    });

    testWidgets('of a problem copies its whole text, and good news offers no '
        'copy', (tester) async {
      final copied = <Object?>[];
      final messages = tester.binding.defaultBinaryMessenger;
      messages.setMockMethodCallHandler(SystemChannels.platform, (call) async {
        if (call.method == 'Clipboard.setData') {
          copied.add((call.arguments as Map<Object?, Object?>)['text']);
        }
        return null;
      });
      addTearDown(
        () => messages.setMockMethodCallHandler(SystemChannels.platform, null),
      );
      final (container, messenger) = await signedIn(tester);
      messenger.report('Your mix is ready', about: NotificationKind.library);
      for (var said = 0; said < 2; said++) {
        messenger.problem(
          '2 files were not deleted',
          about: NotificationKind.library,
          channel: ShellChannel.itemDelete,
          subject: 'al-1',
          details: const <String>['a.flac: In use', 'b.flac: In use'],
        );
      }
      await tester.pumpAndSettle();
      expect(find.bySemanticsLabel('Copy text'), findsOneWidget);
      final id = rows(container).first.rowId!;
      await tester.tap(_byId(SemanticsIds.notificationCopy(id)));
      await tester.pumpAndSettle();
      expect(copied, <String>[
        '2 files were not deleted\na.flac: In use\nb.flac: In use',
      ]);
      expect(rows(container), hasLength(2), reason: 'the row stays');
    });

    testWidgets('opens what it holds, else where it leads', (tester) async {
      final (container, messenger) = await signedIn(tester);
      final router = _router(tester);
      var opened = 0;
      messenger.report(
        'Your mix is ready',
        about: NotificationKind.library,
        open: () => opened++,
      );
      await tester.pumpAndSettle();
      final before = _location(router);
      await tester.tap(_byId(rows(container).single.semanticsId));
      await tester.pumpAndSettle();
      expect(opened, 1);
      expect(_location(router), before);
      expect(rows(container).single.read, isTrue, reason: 'it was opened');

      messenger.report('Could not tune KEXP', about: NotificationKind.radio);
      await tester.pumpAndSettle();
      await tester.tap(_byId(rows(container).first.semanticsId));
      await tester.pumpAndSettle();
      expect(_location(router), WaxRoute.radio);
    });

    testWidgets('about playback puts the player over the list', (tester) async {
      final (container, messenger) = await signedIn(tester);
      final router = _router(tester);
      messenger.report('Skipped', about: NotificationKind.playback);
      await tester.pumpAndSettle();
      await tester.tap(_byId(rows(container).single.semanticsId));
      await tester.pumpAndSettle();
      expect(router.state.uri.path, WaxRoute.nowPlaying);
      router.pop();
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.notificationsScreen), findsOneWidget);
    });
  });
}
