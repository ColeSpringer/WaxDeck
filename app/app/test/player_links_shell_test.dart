import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/books/book_screen.dart';
import 'package:waxdeck/src/music/artist_screen.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/player/player_screen.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/shell/adaptive_shell.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'player_host.dart';

const _track = ItemSummary(
  pid: 'tr-01JZX5N8QW3F4V9T2B7KDTRACK1',
  mediaType: MediaType.music,
  title: 'Low Tide',
  artist: 'The Shore',
  artistPid: 'ar-01JZX5N8QW3F4V9T2B7KDARTIST',
  durationMs: 200000,
);

const _book = ItemSummary(
  pid: 'bk-01JZX5N8QW3F4V9T2B7KDBOOK01',
  mediaType: MediaType.audiobook,
  title: 'There And Back Again',
  artist: 'B. Baggins',
  durationMs: 3600000,
);

void main() {
  /// The whole app at [page] with [item] playing and the player over it.
  Future<(ProviderContainer, GoRouter)> openPlayer(
    WidgetTester tester,
    ItemSummary item,
    String page,
  ) async {
    tester.view.physicalSize = const Size(500, 1000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final container = await pumpWholeApp(
      tester,
      container: appContainer(
        repo: FakeRepository(
          sessionState: const SessionState(
            authenticated: true,
            user: WaxDeckUser(
              id: 'us-1',
              username: 'reader',
              roles: <String>['member'],
            ),
          ),
          items: const <ItemSummary>[_track, _book],
        ),
      ),
    );
    final router = container.read(routerProvider)..go(page);
    await tester.pumpAndSettle();
    container.read(nowPlayingProvider.notifier).play(<ItemSummary>[
      item,
    ], source: playedAlone(item));
    await tester.pumpAndSettle();
    unawaited(router.push<void>(WaxRoute.nowPlaying));
    await tester.pumpAndSettle();
    expect(find.byType(PlayerScreen), findsOneWidget);
    return (container, router);
  }

  Future<void> end(WidgetTester tester, ProviderContainer container) async {
    container.read(queueControllerProvider.notifier).clear();
    await tester.pump(const Duration(seconds: 1));
  }

  Future<void> tap(WidgetTester tester, String id) async {
    await tester.tap(find.bySemanticsIdentifier(id));
    await tester.pumpAndSettle();
  }

  void leftForOneShell(WidgetTester tester) {
    expect(tester.takeException(), isNull);
    expect(find.byType(PlayerScreen, skipOffstage: false), findsNothing);
    expect(find.byType(AdaptiveShell, skipOffstage: false), findsOneWidget);
  }

  testWidgets('a door from the player leaves it and stacks one shell', (
    tester,
  ) async {
    final (container, router) = await openPlayer(
      tester,
      _track,
      WaxRoute.books,
    );
    await tap(tester, SemanticsIds.playerArtist);
    leftForOneShell(tester);
    expect(find.byType(ArtistScreen), findsOneWidget);

    router.pop();
    await tester.pumpAndSettle();
    expect(router.topLocation, WaxRoute.books);
    await end(tester, container);
  });

  testWidgets('so does one in its menu', (tester) async {
    final (container, router) = await openPlayer(tester, _book, WaxRoute.music);
    await tap(tester, SemanticsIds.playerMore);
    await tap(tester, SemanticsIds.playerGoToBook);
    leftForOneShell(tester);
    expect(find.byType(BookScreen), findsOneWidget);

    router.pop();
    await tester.pumpAndSettle();
    expect(router.topLocation, WaxRoute.music);
    await end(tester, container);
  });

  testWidgets('a door to the page under the player only closes the player', (
    tester,
  ) async {
    final page = WaxRoute.musicBucket(
      MusicDimension.artists,
      _track.artistPid!,
    );
    final (container, router) = await openPlayer(tester, _track, page);
    await tap(tester, SemanticsIds.playerArtist);
    leftForOneShell(tester);
    expect(find.byType(ArtistScreen, skipOffstage: false), findsOneWidget);
    expect(router.topLocation, page);
    await end(tester, container);
  });
}
