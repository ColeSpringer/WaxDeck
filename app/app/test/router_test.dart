import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/app.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/auth/join_link_provider.dart';
import 'package:waxdeck/src/auth/join_screen.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/player/now_playing_slot.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/radio/radio_controller.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'debug_prints.dart';
import 'fakes.dart';
import 'join_support.dart';

const _user = WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']);

FakeRepository _signedIn() => FakeRepository(
  sessionState: const SessionState(authenticated: true, user: _user),
  items: [testItem('tr-01JZX5N8QW3F4V9T2B7KDEXAMPLE')],
);

String _location(ProviderContainer container) => container
    .read(routerProvider)
    .routerDelegate
    .currentConfiguration
    .uri
    .toString();

void main() {
  testWidgets('a signed-out visitor is sent to login', (tester) async {
    final container = appContainer();
    await pumpWholeApp(tester, container: container);

    expect(_location(container), WaxRoute.login);
  });

  testWidgets('a server with no accounts sends every location to setup', (
    tester,
  ) async {
    final container = appContainer(repo: FakeRepository(bootstrapNeeded: true));
    await pumpWholeApp(tester, container: container);

    container.read(routerProvider).go(WaxRoute.settings);
    await tester.pumpAndSettle();

    expect(_location(container), WaxRoute.setup);
  });

  testWidgets('the auth screens are unreachable while signed in', (
    tester,
  ) async {
    final container = appContainer(repo: _signedIn());
    await pumpWholeApp(tester, container: container);

    container.read(routerProvider).go(WaxRoute.login);
    await tester.pumpAndSettle();

    expect(_location(container), WaxRoute.home);
  });

  testWidgets('a deep link survives the trip through the login form', (
    tester,
  ) async {
    final repo = FakeRepository();
    final container = appContainer(repo: repo);
    await pumpWholeApp(tester, container: container);

    container.read(routerProvider).go(WaxRoute.settings);
    await tester.pumpAndSettle();
    expect(
      _location(container),
      '${WaxRoute.login}?${WaxRoute.fromParam}=%2Fsettings',
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.loginUsername),
      findsOneWidget,
    );

    await container
        .read(authControllerProvider.notifier)
        .login(username: 'admin', password: 'wax-setup-pass');
    await tester.pumpAndSettle();

    expect(_location(container), WaxRoute.settings);
  });

  testWidgets('a from parameter pointing off the app is refused', (
    tester,
  ) async {
    final container = appContainer(repo: _signedIn());
    await pumpWholeApp(tester, container: container);

    // Each of these reads as an authority once a browser is done with
    // it: the second slash outright, the backslash because http(s)
    // treats it as one, and the tab because URL parsing strips it.
    for (final hostile in [
      '//example.com/',
      r'/\example.com/',
      '/%09/example.com/',
      'https://example.com/',
    ]) {
      container
          .read(routerProvider)
          .go('${WaxRoute.login}?${WaxRoute.fromParam}=$hostile');
      await tester.pumpAndSettle();

      expect(_location(container), WaxRoute.home, reason: hostile);
    }
  });

  testWidgets('signing out replaces the signed-in stack with login', (
    tester,
  ) async {
    final container = appContainer(repo: _signedIn());
    await pumpWholeApp(tester, container: container);

    container.read(routerProvider).push(WaxRoute.settings);
    await tester.pumpAndSettle();

    await container.read(authControllerProvider.notifier).logout();
    await tester.pumpAndSettle();

    expect(_location(container), WaxRoute.login);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.loginUsername),
      findsOneWidget,
    );
  });

  testWidgets('the player route stands on its own with nothing playing', (
    tester,
  ) async {
    final container = appContainer(repo: _signedIn());
    await pumpWholeApp(tester, container: container);

    // What a reload of /now-playing looks like. The player is a view of
    // whatever is playing, so the location needs nothing in memory to
    // resolve, and with nothing playing it says so rather than bouncing
    // the visitor somewhere else.
    container.read(routerProvider).go(WaxRoute.nowPlaying);
    await tester.pumpAndSettle();

    expect(_location(container), WaxRoute.nowPlaying);
    expect(find.byKey(const Key('player-idle')), findsOneWidget);
  });

  testWidgets('an unknown location renders the not-found screen', (
    tester,
  ) async {
    final container = appContainer(repo: _signedIn());
    await pumpWholeApp(tester, container: container);

    container.read(routerProvider).go('/no-such-place');
    await tester.pumpAndSettle();

    expect(find.text('That page does not exist.'), findsOneWidget);
    // The app's own page and state, not Material's top bar.
    expect(find.byType(WaxScaffold), findsOneWidget);
    expect(find.byType(EmptyState), findsOneWidget);

    await tester.tap(find.text('Go home'));
    await tester.pumpAndSettle();
    expect(_location(container), WaxRoute.home);
  });

  testWidgets('a screen opened directly can still leave', (tester) async {
    final repo = FakeRepository();
    repo.adminSettings = repo.adminSettings.copyWith(joinRequestsEnabled: true);
    final container = appContainer(repo: repo);
    await pumpWholeApp(tester, container: container);

    // Straight to the Join page with no login screen underneath, the way
    // a shared link arrives.
    container.read(routerProvider).go(WaxRoute.join);
    await tester.pumpAndSettle();

    for (final (id, text) in <(String, String)>[
      (SemanticsIds.joinUsername, 'pippin'),
      (SemanticsIds.joinPassword, 'second-breakfast'),
      (SemanticsIds.joinConfirm, 'second-breakfast'),
    ]) {
      await tester.enterText(find.bySemanticsIdentifier(id), text);
    }
    final submit = find.bySemanticsIdentifier(SemanticsIds.joinSubmit);
    await tester.ensureVisible(submit);
    await tester.pumpAndSettle();
    await tester.tap(submit);
    await tester.pumpAndSettle();

    final back = find.text('Back to sign-in');
    await tester.ensureVisible(back);
    await tester.pumpAndSettle();
    await tester.tap(back);
    await tester.pumpAndSettle();

    expect(_location(container), WaxRoute.login);
  });

  group('the Join page', () {
    ProviderContainer over(FakeRepository repo, {String? link}) => appContainer(
      repo: repo,
      extra: [joinLinkStoreProvider.overrideWithValue(FakeJoinLinkStore(link))],
    );

    testWidgets('stands for somebody signed out, link or none', (tester) async {
      for (final link in <String?>[null, 'wxi_abc']) {
        final container = over(FakeRepository(), link: link);
        await pumpWholeApp(tester, container: container);
        container.read(routerProvider).go(WaxRoute.join);
        await tester.pumpAndSettle();
        expect(_location(container), WaxRoute.join, reason: '$link');
        await tester.pumpWidget(const SizedBox());
      }
    });

    // A page loaded at the link: the address is read before the session.
    testWidgets('says nothing before the session is read', (tester) async {
      tester.platformDispatcher.defaultRouteNameTestValue = WaxRoute.join;
      addTearDown(tester.platformDispatcher.clearDefaultRouteNameTestValue);
      final repo = _signedIn()..getSessionGate = Completer<void>();
      final container = over(repo, link: 'wxi_abc');
      await mountHost(tester, const WaxDeckApp(), container: container);
      for (var i = 0; i < 5; i++) {
        await tester.pump(const Duration(milliseconds: 500));
        expect(find.byType(JoinScreen), findsNothing);
        expect(find.byType(WaxTextField), findsNothing);
      }
      repo.getSessionGate!.complete();
      await tester.pumpAndSettle();
      expect(_location(container), WaxRoute.join);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.joinSignedIn),
        findsOneWidget,
      );
    });

    testWidgets('gives way to setup on a server with no accounts', (
      tester,
    ) async {
      final container = over(
        FakeRepository(bootstrapNeeded: true),
        link: 'wxi_abc',
      );
      await pumpWholeApp(tester, container: container);
      container.read(routerProvider).go(WaxRoute.join);
      await tester.pumpAndSettle();
      expect(_location(container), WaxRoute.setup);
    });

    // A server adopted by an invite link may be asked for after the last
    // one's answer sent the visitor to setup.
    testWidgets('is where setup sends a link on a server that has accounts', (
      tester,
    ) async {
      final container = over(FakeRepository(), link: 'wxi_abc');
      await pumpWholeApp(tester, container: container);
      container.read(routerProvider).go(WaxRoute.setup);
      await tester.pumpAndSettle();
      expect(_location(container), WaxRoute.join);
    });

    testWidgets('gives way to the server address on a fresh native build', (
      tester,
    ) async {
      final container = appContainer(
        extra: [
          bootServerAddressProvider.overrideWithValue(null),
          joinLinkStoreProvider.overrideWithValue(FakeJoinLinkStore()),
        ],
      );
      await pumpWholeApp(tester, container: container);
      container.read(routerProvider).go(WaxRoute.join);
      await tester.pumpAndSettle();
      expect(_location(container), WaxRoute.serverConnect);
    });
  });

  testWidgets('a location change animates rather than cuts', (tester) async {
    // go_router picks each page by the MaterialApp above it, and one
    // from the other Material library turns every page into a cut.
    final container = appContainer();
    await pumpWholeApp(tester, container: container);

    container.read(routerProvider).go(WaxRoute.join);
    // The location is parsed asynchronously: the page lands a frame on.
    await tester.pump();
    await tester.pump();

    final entering = ModalRoute.of(tester.element(find.byType(JoinScreen)))!;
    expect(entering.animation!.status, AnimationStatus.forward);
    await tester.pumpAndSettle();
    expect(entering.animation!.status, AnimationStatus.completed);
  });

  testWidgets('a screen that needs a payload stays out of the address bar', (
    tester,
  ) async {
    // The other half of the rule. These locations resolve to something
    // else on their own, so reporting them would hand out a link that
    // lands somewhere the sender did not mean.
    final container = appContainer(repo: _signedIn());
    await pumpWholeApp(tester, container: container);

    container.read(routerProvider).push<void>(WaxRoute.nowPlaying);
    await tester.pumpAndSettle();

    expect(_location(container), WaxRoute.home);
  });

  testWidgets('the preserved metadata deep link still resolves', (
    tester,
  ) async {
    final container = appContainer(repo: _signedIn());
    await pumpWholeApp(tester, container: container);

    container.read(routerProvider).go(WaxRoute.metadata('tr-1'));
    await tester.pumpAndSettle();

    expect(_location(container), '/metadata/tr-1');
  });

  // The overlay routes sit on the root navigator while every domain
  // location lives inside the shell, so pushing a shell location from
  // one builds a second shell over the one already mounted and trips the
  // navigator's key reservation. The assertion loses the navigation and
  // the surface that asked for it: that is how the radio face's
  // find-in-library button came to look dead and blank the station's
  // title beside it.
  //
  // Driven through the whole app on purpose. `routedHost` puts a screen
  // at a route of its own rather than over the shell, and the push it
  // tolerates is exactly the one production refuses - so a face-level
  // test there passes either way and saw none of this.
  testWidgets('going where the news points is what clears it', (tester) async {
    // The bell used to hold a row until it was tapped or the list was
    // emptied, so dealing with the thing itself - opening the surface
    // from anywhere else - left a badge standing over work that was
    // done. The router is what sees an arrival, however it was reached.
    final repo = _signedIn();
    ServerNotification row(String event, int minutesAgo) {
      final at = DateTime.now().subtract(Duration(minutes: minutesAgo));
      return ServerNotification(
        id: 'nf-$event',
        event: event,
        title: 't',
        body: 'b',
        createdAt: at,
        updatedAt: at,
      );
    }

    repo.inbox = <ServerNotification>[
      row('review-ready', 1),
      row('job-finished', 2),
    ];
    final container = appContainer(repo: repo);
    await pumpWholeApp(tester, container: container);
    container.invalidate(notificationsProvider);
    await tester.pumpAndSettle();
    container
        .read(localNotificationsProvider.notifier)
        .recordDownloadCompleted(at: DateTime(2026, 8, 12, 9));
    await tester.pumpAndSettle();
    expect(container.read(unseenNotificationsProvider), 3);

    container.read(routerProvider).go(WaxRoute.review);
    await tester.pumpAndSettle();

    final rows = container.read(notificationsViewProvider).rows;
    expect(rows.where((r) => r.read).map((r) => r.kind), <NotificationKind>[
      NotificationKind.reviewReady,
    ], reason: 'the visit answers its own row and leaves the others');
    expect(container.read(unseenNotificationsProvider), 2);

    container.read(routerProvider).go(WaxRoute.downloads);
    await tester.pumpAndSettle();
    expect(container.read(localNotificationsProvider), isEmpty);
  });

  testWidgets('find-in-library leaves the player for search', (tester) async {
    const stationPid = 'rs-01JZX5N8QW3F4V9T2B7KDSTATN1';
    final station = RadioStation(
      pid: stationPid,
      name: 'Coastal FM',
      streamUrl: 'https://stream.example/coastal',
      createdAt: DateTime.utc(2026, 7, 1),
    );
    final repo = _signedIn()
      ..radioStationsByPid[stationPid] = station
      ..radioNowPlaying[stationPid] = 'Ashley McBryde - What if We Don\'t';
    final container = appContainer(
      repo: repo,
      settings: MemoryClientSettingsStore(),
    );
    await pumpWholeApp(tester, container: container);

    await container.read(radioPlaybackProvider.notifier).play(station);
    container.read(routerProvider).push<void>(WaxRoute.nowPlaying);
    // Pumped rather than settled: the platter ring turns for as long as a
    // station plays, so there is no still frame to settle on.
    for (var i = 0; i < 10; i++) {
      await tester.pump(const Duration(milliseconds: 100));
    }

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playerFindInLibrary),
    );
    for (var i = 0; i < 10; i++) {
      await tester.pump(const Duration(milliseconds: 100));
    }

    expect(tester.takeException(), isNull);
    expect(_location(container), startsWith(WaxRoute.search));
    // The station is still playing and still named; only the surface moved.
    expect(
      container.read(radioPlaybackProvider).nowPlaying,
      'Ashley McBryde - What if We Don\'t',
    );
    await container.read(radioPlaybackProvider.notifier).stop();
  });

  group('signing out over a station', () {
    final station = RadioStation(
      pid: 'rs-01JZX5N8QW3F4V9T2B7KDSTATN1',
      name: 'Coastal FM',
      streamUrl: 'https://stream.example/coastal',
      createdAt: DateTime.utc(2026, 7, 1),
    );

    ProviderContainer radioContainer(FakeRepository repo, FakeEngine engine) =>
        appContainer(
          repo: repo,
          engine: engine,
          settings: MemoryClientSettingsStore(),
        );

    // Pumped rather than settled while a station may be on: its face
    // turns for as long as it plays.
    Future<void> frames(WidgetTester tester) async {
      for (var i = 0; i < 10; i++) {
        await tester.pump(const Duration(milliseconds: 100));
      }
    }

    testWidgets('stops it, and the next account finds nothing tuned', (
      tester,
    ) async {
      final engine = FakeEngine();
      final container = radioContainer(_signedIn(), engine);
      await pumpWholeApp(tester, container: container);

      await container.read(radioPlaybackProvider.notifier).play(station);
      await frames(tester);
      expect(engine.playing, isTrue);
      expect(find.bySemanticsIdentifier(SemanticsIds.deckBar), findsOneWidget);

      await container.read(authControllerProvider.notifier).logout();
      await frames(tester);

      // The relay scrobbles and counts listening time for the account
      // that tuned it, for as long as it plays.
      expect(container.read(radioPlaybackProvider).station, isNull);
      expect(engine.playing, isFalse);
      expect(engine.processingState, EngineProcessingState.idle);

      await container
          .read(authControllerProvider.notifier)
          .login(username: 'admin', password: 'wax-setup-pass');
      await frames(tester);

      expect(container.read(nowPlayingSlotProvider), isNot(isA<StationSlot>()));
      expect(find.bySemanticsIdentifier(SemanticsIds.deckBar), findsNothing);
    });

    testWidgets('an engine that will not let go keeps nobody signed in', (
      tester,
    ) async {
      final engine = FakeEngine();
      final container = radioContainer(_signedIn(), engine);
      await pumpWholeApp(tester, container: container);
      await container.read(radioPlaybackProvider.notifier).play(station);
      await frames(tester);

      engine.failNextStop = true;
      final printed = await captureDebugPrints(
        () => container.read(authControllerProvider.notifier).logout(),
      );
      await frames(tester);

      expect(_location(container), WaxRoute.login);
      expect(container.read(radioPlaybackProvider).station, isNull);
      expect(printed, hasLength(1));
    });

    testWidgets('a tune still on its way is let go too', (tester) async {
      final repo = _signedIn();
      final gate = repo.radioPlayInfoGates[station.pid] = Completer<void>();
      final engine = FakeEngine();
      final container = radioContainer(repo, engine);
      await pumpWholeApp(tester, container: container);

      final tune = container.read(radioPlaybackProvider.notifier).play(station);
      await tester.pump();
      await container.read(authControllerProvider.notifier).logout();
      gate.complete();
      await tune;
      await frames(tester);

      expect(container.read(radioPlaybackProvider).station, isNull);
      expect(engine.loadedUrls, isEmpty);
      expect(engine.playing, isFalse);
    });
  });
}
