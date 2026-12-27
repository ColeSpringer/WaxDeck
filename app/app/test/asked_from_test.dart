import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/shell/asked_from.dart';
import 'package:waxdeck/src/shell/navigation_history.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart' show shellMessageText;
import 'localized_host.dart';
import 'routed_host.dart';

const _page = Key('page');
const _surface = Key('surface');

/// Who is signed in, as the test says.
class _Who extends Notifier<String?> {
  @override
  String? build() => 'ada';

  void signIn(String? account) => state = account;
}

final _who = NotifierProvider<_Who, String?>(_Who.new);

/// The app's host around a page, over a container whose account the test
/// moves, with every message raised to the shell kept in [raised].
Future<ProviderContainer> _host(
  WidgetTester tester,
  List<String> raised, {
  Widget? host,
  WaxHistory? Function()? history,
}) async {
  final container = appContainer(
    extra: [
      signedInAccountProvider.overrideWith((ref) => ref.watch(_who)),
      if (history != null) waxHistoryProvider.overrideWith((ref) => history()),
    ],
  );
  container.listen(shellMessagesProvider, (_, message) {
    if (message != null) raised.add(message.resolve(AppLocalizationsEn()));
  });
  await mountHost(
    tester,
    host ?? localizedHost(const SizedBox(key: _page)),
    container: container,
  );
  await tester.pumpAndSettle();
  return container;
}

/// Opens a dialog over the page, and answers the context inside it.
Future<BuildContext> _openSurface(WidgetTester tester) async {
  unawaited(
    showDialog<void>(
      context: tester.element(find.byKey(_page)),
      builder: (_) => const SizedBox(key: _surface),
    ),
  );
  await tester.pumpAndSettle();
  return tester.element(find.byKey(_surface));
}

void main() {
  testWidgets('a refusal is said on the surface while it is still there', (
    tester,
  ) async {
    final raised = <String>[];
    await _host(tester, raised);
    final from = AskedFrom.of(await _openSurface(tester));
    final inline = <String>[];

    from.refused(
      'taken',
      inline: inline.add,
      channel: ShellChannel.radio,
      subject: 'jazz',
      about: NotificationKind.radio,
    );

    expect(from.stillThere, isTrue);
    expect(inline, ['taken']);
    expect(raised, isEmpty);
  });

  testWidgets('something opened over the surface leaves it there', (
    tester,
  ) async {
    final raised = <String>[];
    await _host(tester, raised);
    final surface = await _openSurface(tester);
    final from = AskedFrom.of(surface);
    unawaited(
      showDialog<void>(context: surface, builder: (_) => const SizedBox()),
    );
    await tester.pumpAndSettle();
    final inline = <String>[];

    from.refused(
      'taken',
      inline: inline.add,
      about: NotificationKind.radio,
      channel: ShellChannel.radio,
      subject: 'jazz',
    );

    expect(inline, ['taken']);
    expect(raised, isEmpty);
  });

  testWidgets('a surface dismissed is said in the shell, on its way out and '
      'once gone', (tester) async {
    final raised = <String>[];
    await _host(tester, raised);
    final surface = await _openSurface(tester);
    final from = AskedFrom.of(surface);
    final inline = <String>[];

    Navigator.of(surface).pop();
    await tester.pump();
    expect(find.byKey(_surface), findsOneWidget, reason: 'on its way out');
    from.refused(
      'taken',
      inline: inline.add,
      about: NotificationKind.radio,
      channel: ShellChannel.radio,
      subject: 'jazz',
    );
    await tester.pumpAndSettle();
    from.refused(
      'still taken',
      inline: inline.add,
      about: NotificationKind.radio,
      channel: ShellChannel.radio,
      subject: 'jazz',
    );

    expect(from.stillThere, isFalse);
    expect(inline, isEmpty);
    expect(raised, ['taken', 'still taken']);
  });

  testWidgets('a surface in no route is there while it is mounted', (
    tester,
  ) async {
    final raised = <String>[];
    final container = await _host(
      tester,
      raised,
      host: const Directionality(
        textDirection: TextDirection.ltr,
        child: SizedBox(key: _surface),
      ),
    );
    final from = AskedFrom.of(tester.element(find.byKey(_surface)));
    final inline = <String>[];

    expect(from.route, isNull);
    from.refused(
      'taken',
      inline: inline.add,
      about: NotificationKind.radio,
      channel: ShellChannel.radio,
      subject: 'jazz',
    );
    expect(inline, ['taken']);

    await leaveScreen(tester, container);
    from.refused(
      'still taken',
      inline: inline.add,
      about: NotificationKind.radio,
      channel: ShellChannel.radio,
      subject: 'jazz',
    );
    expect(inline, ['taken']);
    expect(raised, ['still taken']);
  });

  testWidgets('with no place of its own on the surface, the shell says it', (
    tester,
  ) async {
    final raised = <String>[];
    await _host(tester, raised);
    final from = AskedFrom.of(await _openSurface(tester));

    from.refused(
      'taken',
      about: NotificationKind.radio,
      channel: ShellChannel.radio,
      subject: 'jazz',
    );

    expect(raised, ['taken']);
  });

  testWidgets('a dialog is shown over what is on screen once the surface '
      'has gone', (tester) async {
    final raised = <String>[];
    await _host(tester, raised);
    final surface = await _openSurface(tester);
    final from = AskedFrom.of(surface);
    Navigator.of(surface).pop();
    await tester.pumpAndSettle();

    unawaited(from.showDialogOnScreen<void>(builder: (_) => const Text('s3')));
    await tester.pumpAndSettle();

    expect(find.text('s3'), findsOneWidget);
  });

  testWidgets('no dialog once the session that asked has ended', (
    tester,
  ) async {
    final raised = <String>[];
    final container = await _host(tester, raised);
    final from = AskedFrom.of(await _openSurface(tester));
    container.read(_who.notifier).signIn('grace');

    final shown = from.showDialogOnScreen<bool>(
      builder: (_) => const Text('s3'),
    );
    await tester.pumpAndSettle();

    expect(await shown, isNull);
    expect(find.text('s3'), findsNothing);
  });

  group('what an answer that landed is', () {
    /// The app's route table around [page], with the history the app keeps
    /// beside its router, which knows what lies over a page.
    Future<(ProviderContainer, GoRouter)> routed(
      WidgetTester tester, {
      Widget page = const Scaffold(key: _page),
    }) async {
      WaxHistory? history;
      final container = await _host(
        tester,
        <String>[],
        host: routedHost(page),
        history: () => history,
      );
      final router = GoRouter.of(tester.element(find.byWidget(page)));
      history = WaxHistory(router, branchRoots: const <String>[]);
      addTearDown(history.dispose);
      container.invalidate(waxHistoryProvider);
      return (container, router);
    }

    List<String> bell(ProviderContainer container) => <String>[
      for (final row in container.read(notificationsViewProvider).rows)
        row.detailOf(AppLocalizationsEn()),
    ];

    void say(AskedFrom asked) =>
        asked.say('Imported', about: NotificationKind.administration);

    testWidgets('an answer while the page that asked is on screen', (
      tester,
    ) async {
      final (container, _) = await routed(tester);
      final asked = AskedFrom.of(tester.element(find.byKey(_page)));
      say(asked);
      expect(
        shellMessageText(container.read(shellMessagesProvider)),
        'Imported',
      );
      expect(bell(container), isEmpty);
    });

    // Its bar would be under what was opened, and gone by the time that is.
    testWidgets('a report while something lies over that page, and an answer '
        'once it is closed', (tester) async {
      final (container, _) = await routed(tester);
      final page = tester.element(find.byKey(_page));
      final surface = await _openSurface(tester);
      say(AskedFrom.of(page));
      expect(bell(container), ['Imported']);
      expect(container.read(unseenNotificationsProvider), 1);

      Navigator.of(surface).pop();
      await tester.pump();
      say(AskedFrom.of(page));
      expect(bell(container), ['Imported'], reason: 'the bar is in sight');
    });

    testWidgets('a report where the sheet that asked is still up', (
      tester,
    ) async {
      final (container, _) = await routed(tester);
      final asked = AskedFrom.of(await _openSurface(tester));
      expect(asked.left, isFalse);
      say(asked);
      expect(bell(container), ['Imported']);
    });

    testWidgets('a report while the app is out of sight', (tester) async {
      final (container, _) = await routed(tester);
      final asked = AskedFrom.of(tester.element(find.byKey(_page)));
      final binding = tester.binding;
      addTearDown(
        () => binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed),
      );
      binding
        ..handleAppLifecycleStateChanged(AppLifecycleState.inactive)
        ..handleAppLifecycleStateChanged(AppLifecycleState.hidden);
      say(asked);
      expect(bell(container), ['Imported']);
    });

    testWidgets('an answer where a part of the page that asked has gone', (
      tester,
    ) async {
      final row = ValueNotifier<bool>(true);
      addTearDown(row.dispose);
      final (container, _) = await routed(
        tester,
        page: Scaffold(
          body: ValueListenableBuilder<bool>(
            valueListenable: row,
            builder: (_, up, _) =>
                up ? const SizedBox(key: _surface) : const SizedBox(),
          ),
        ),
      );
      final asked = AskedFrom.of(tester.element(find.byKey(_surface)));
      // Its own success takes the row that asked away.
      row.value = false;
      await tester.pumpAndSettle();
      expect(find.byKey(_surface), findsNothing);
      say(asked);
      expect(bell(container), isEmpty);
    });

    testWidgets('a report with another page on top', (tester) async {
      final (container, router) = await routed(tester);
      final page = tester.element(find.byKey(_page));
      final pushed = AskedFrom.of(page);
      final left = AskedFrom.of(page);
      unawaited(router.push<void>(WaxRoute.nowPlaying));
      await tester.pumpAndSettle();
      say(pushed);
      expect(bell(container), ['Imported'], reason: 'covered, still mounted');

      router.go(WaxRoute.notifications);
      await tester.pumpAndSettle();
      say(left);
      expect(bell(container), ['Imported', 'Imported']);
    });

    testWidgets('a report once the dialog that asked was dismissed', (
      tester,
    ) async {
      final (container, _) = await routed(tester);
      final surface = await _openSurface(tester);
      final asked = AskedFrom.of(surface);
      Navigator.of(surface).pop();
      await tester.pumpAndSettle();
      // The work closes its dialog as it lands, where there is one.
      asked.closeFinished();
      say(asked);
      expect(bell(container), ['Imported']);
    });

    testWidgets('an answer where the work closed its own dialog', (
      tester,
    ) async {
      final (container, _) = await routed(tester);
      final asked = AskedFrom.of(await _openSurface(tester));
      asked.closeFinished();
      await tester.pumpAndSettle();
      expect(find.byKey(_surface), findsNothing);
      say(asked);
      expect(bell(container), isEmpty);
    });

    testWidgets('an answer where the work moved the visitor on', (
      tester,
    ) async {
      final (container, router) = await routed(tester);
      final asked = AskedFrom.of(tester.element(find.byKey(_page)));
      asked.settle();
      router.go(WaxRoute.notifications);
      await tester.pumpAndSettle();
      say(asked);
      expect(bell(container), isEmpty);
    });

    testWidgets('asked again from a bar, it is of the page on top then', (
      tester,
    ) async {
      final (container, router) = await routed(tester);
      final asked = AskedFrom.of(tester.element(find.byKey(_page)));
      router.go(WaxRoute.notifications);
      await tester.pumpAndSettle();
      final again = asked.again();
      say(again);
      expect(bell(container), isEmpty);
      router.go(WaxRoute.radio);
      await tester.pumpAndSettle();
      say(again);
      expect(bell(container), ['Imported']);
    });

    testWidgets('asked again on a surface of several locations, it is still '
        'of all of them', (tester) async {
      final (container, router) = await routed(tester);
      router.go(WaxRoute.reviewEntry('rv-1'));
      await tester.pumpAndSettle();
      final page = tester.element(find.byType(Navigator).first);
      final asked = AskedFrom.of(page, within: WaxRoute.review);

      router.go(WaxRoute.reviewEntry('rv-2'));
      await tester.pumpAndSettle();
      final again = asked.again();
      router.go(WaxRoute.reviewEntry('rv-3'));
      await tester.pumpAndSettle();
      say(again);
      expect(bell(container), isEmpty);

      // Pressed from elsewhere, it is of the page it was pressed on.
      router.go(WaxRoute.radio);
      await tester.pumpAndSettle();
      final elsewhere = asked.again();
      say(elsewhere);
      expect(bell(container), isEmpty);
      say(again);
      expect(bell(container), ['Imported']);
    });

    testWidgets('a refusal the surface has gone for is a report', (
      tester,
    ) async {
      final (container, _) = await routed(tester);
      final surface = await _openSurface(tester);
      final asked = AskedFrom.of(surface);
      final inline = <String>[];
      asked.refused(
        'taken',
        inline: inline.add,
        about: NotificationKind.radio,
        channel: ShellChannel.radio,
        subject: 'jazz',
      );
      expect(inline, ['taken']);
      expect(bell(container), isEmpty);
      Navigator.of(surface).pop();
      await tester.pumpAndSettle();
      asked.refused(
        'taken',
        inline: inline.add,
        about: NotificationKind.radio,
        channel: ShellChannel.radio,
        subject: 'jazz',
      );
      expect(bell(container), ['taken']);
    });

    testWidgets('a refusal of a page is kept while another is in front of it, '
        'and drawn there under a dialog and once it is back', (tester) async {
      final (container, router) = await routed(tester);
      final page = tester.element(find.byKey(_page));
      final inline = <String>[];
      void refuse(AskedFrom asked, String text) => asked.refused(
        text,
        inline: inline.add,
        about: NotificationKind.radio,
        channel: ShellChannel.radio,
        subject: text,
        name: 'Jazz',
      );
      final asked = AskedFrom.of(page);
      final surface = await _openSurface(tester);
      refuse(asked, 'under a dialog');
      expect(inline, ['under a dialog'], reason: 'there once it is closed');
      Navigator.of(surface).pop();
      await tester.pumpAndSettle();

      unawaited(router.push<void>(WaxRoute.nowPlaying));
      await tester.pumpAndSettle();
      expect(asked.stillThere, isTrue, reason: 'mounted under the other');
      refuse(asked, 'taken');
      expect(inline, ['under a dialog']);
      expect(bell(container), ['taken\nJazz']);

      router.pop();
      await tester.pumpAndSettle();
      refuse(asked, 'taken again');
      expect(inline, ['under a dialog', 'taken again']);
      expect(bell(container), ['taken\nJazz']);
    });

    void fail(AskedFrom asked) => asked.failed(
      'Not saved',
      about: NotificationKind.administration,
      channel: ShellChannel.people,
      subject: 'us-1',
    );

    testWidgets('a failure on the page that asked is a row on the bell, until '
        'it is settled', (tester) async {
      final (container, _) = await routed(tester);
      final asked = AskedFrom.of(tester.element(find.byKey(_page)));
      fail(asked);
      expect(
        shellMessageText(container.read(shellMessagesProvider)),
        'Not saved',
      );
      expect(bell(container), ['Not saved']);
      expect(container.read(unseenNotificationsProvider), 1);

      asked.settled(ShellChannel.people, 'us-2');
      expect(bell(container), ['Not saved'], reason: 'another account');
      asked.settled(ShellChannel.people, 'us-1');
      expect(bell(container), isEmpty);
    });

    testWidgets('a refusal with no place of its own on the page is a row on '
        'the bell', (tester) async {
      final (container, _) = await routed(tester);
      AskedFrom.of(tester.element(find.byKey(_page))).refused(
        'taken',
        about: NotificationKind.radio,
        channel: ShellChannel.radio,
        subject: 'jazz',
      );
      expect(bell(container), ['taken']);
    });

    testWidgets('outside a session a failure is an answer', (tester) async {
      final (container, _) = await routed(tester);
      container.read(_who.notifier).signIn(null);
      fail(AskedFrom.of(tester.element(find.byKey(_page))));
      expect(
        shellMessageText(container.read(shellMessagesProvider)),
        'Not saved',
      );
      expect(bell(container), isEmpty);
    });

    testWidgets('outside a session always an answer', (tester) async {
      final (container, _) = await routed(tester);
      container.read(_who.notifier).signIn(null);
      final surface = await _openSurface(tester);
      final asked = AskedFrom.of(surface);
      Navigator.of(surface).pop();
      await tester.pumpAndSettle();
      say(asked);
      expect(
        shellMessageText(container.read(shellMessagesProvider)),
        'Imported',
      );
      expect(bell(container), isEmpty);
    });
  });
}
