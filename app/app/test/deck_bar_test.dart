import 'dart:async';
import 'dart:ui' show PointerDeviceKind, Tristate;

import 'package:flutter/semantics.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/connect/connect_bus.dart';
import 'package:waxdeck/src/connect/connect_providers.dart';
import 'package:waxdeck/src/connect/remote_session.dart';
import 'package:waxdeck/src/books/book_dimension.dart';
import 'package:waxdeck/src/books/book_summary.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/player/autoplay_gate.dart';
import 'package:waxdeck/src/player/deck_bar_host.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/player/output_volume.dart';
import 'package:waxdeck/src/playlists/add_to_playlist_sheet.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_panel.dart';
import 'package:waxdeck/src/queue/queue_persistence.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/radio/radio_controller.dart';
import 'package:waxdeck/src/radio/radio_saved_controller.dart';
import 'package:waxdeck/src/shell/commands.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/side_panel.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'debug_prints.dart';
import 'fakes.dart';
import 'player_host.dart';
import 'queue_persistence_test.dart' show RecordingQueueStore;
import 'secondary_click.dart';

/// The widget carrying one semantics handle. By widget rather than by
/// semantics node, because these tests do not enable the semantics tree.
Finder _byId(String id) => find.byWidgetPredicate(
  (widget) => widget is Semantics && widget.properties.identifier == id,
);

const _album = QueueSource(
  kind: QueueSourceKind.album,
  label: 'Kind of Blue',
  pid: 'al-1',
);

/// The window's own metrics with animations off: a playing row's bars
/// repeat forever, which is the end of `pumpAndSettle`. Replacing the
/// whole [MediaQueryData] would wipe the size the size class reads.
Widget _reducedMotion(Widget child) => Builder(
  builder: (context) => MediaQuery(
    data: MediaQuery.of(context).copyWith(disableAnimations: true),
    child: child,
  ),
);

/// Mounts the deck bar the way the shell does: in a slot at the bottom
/// of the window, over the container that owns playback.
///
/// [size] picks which bar is drawn: the three-zone one needs a
/// sidebar's worth of width, and the compact one is everything below it.
/// [at] is `routedHost`'s: the page the bar stands over.
Future<PlayerHarness> _pumpDeck(
  WidgetTester tester, {
  required FakeRepository repo,
  required FakeEngine engine,
  Size size = const Size(1400, 900),
  ProviderContainer? container,
  bool routed = false,
  String? at,
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final harness = PlayerHarness(
    container ?? playbackContainer(repo: repo, engine: engine),
  );
  // The gate lives with the session in the app, so it is listening
  // before the refusal it exists to catch; here the container is the
  // session.
  harness.container.read(autoplayBlockedProvider.notifier);
  const slot = Scaffold(
    body: Align(alignment: Alignment.bottomCenter, child: DeckBarHost()),
  );
  // Over the app's own route table where a test needs one: the bar's
  // menu reaches the router, and the player it opens is a real route.
  await pumpApp(
    tester,
    _reducedMotion(slot),
    container: harness.container,
    routed: routed,
    at: at,
    theme: routed ? null : buildWaxTheme(),
  );
  return harness;
}

/// Where the wide bar's seek track, zones and cluster controls sit. A skip
/// that moves, adds or drops any of them is the bar reflowing under the
/// hand.
List<Rect> _layoutOf(WidgetTester tester) => <Rect>[
  tester.getRect(_byId(SemanticsIds.deckSeek)),
  ...tester
      .widgetList(
        find.descendant(
          of: find.byType(DeckBar),
          matching: find.byType(LayoutId),
        ),
      )
      .map((w) => tester.getRect(find.byWidget(w))),
];

const _onAlbum = ItemSummary(
  pid: 'tr-A',
  mediaType: MediaType.music,
  title: 'So What',
  artist: 'Miles Davis',
  artistPid: 'ar-1',
  album: 'Kind of Blue',
  albumPid: 'al-1',
  durationMs: 545000,
);

final _albumPage = WaxRoute.musicBucket(MusicDimension.albums, 'al-1');
final _artistPage = WaxRoute.musicBucket(MusicDimension.artists, 'ar-1');

/// A session on the kitchen speaker, playing [entry].
PlaybackSessionInfo _onKitchen(PlaybackSessionEntry entry) =>
    PlaybackSessionInfo(
      id: 'ps-kitchen',
      endpointId: 'pe-kitchen',
      endpointName: 'Kitchen speaker',
      mine: true,
      authority: 'remote',
      playing: false,
      index: 0,
      positionMs: 0,
      positionAt: DateTime.now().toUtc(),
      rate: 1,
      queueVersion: 1,
      entries: [entry],
    );

StoredQueue _storedAlbum() => StoredQueue(
  entries: const <StoredQueueEntry>[
    StoredQueueEntry(queueId: 'q0', pid: 'tr-A', sourceRank: 0),
    StoredQueueEntry(queueId: 'q1', pid: 'tr-B', sourceRank: 1),
  ],
  currentIndex: 0,
  shuffled: false,
  repeat: 'off',
  sourceKind: 'album',
  sourceLabel: 'Kind of Blue',
  sourcePid: 'al-1',
  nextQueueId: 2,
  updatedAt: DateTime.utc(2026, 7, 26),
);

/// Clicks [text] on the bar, and answers the page then on top.
Future<String?> _press(
  WidgetTester tester,
  GoRouter router,
  String text,
) async {
  await tester.tap(
    find.descendant(of: find.byType(DeckBar), matching: find.text(text)),
  );
  await tester.pumpAndSettle();
  return router.topLocation;
}

void main() {
  group('the bar', () {
    testWidgets('names what is playing and drives the transport', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);

      expect(find.byType(DeckBar), findsNothing, reason: 'nothing has played');

      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      expect(find.text('Prancing Pony Blues'), findsOneWidget);
      expect(engine.playing, isTrue);

      await tester.tap(find.bySemanticsLabel('Pause'));
      await tester.pumpAndSettle();
      expect(engine.playing, isFalse);

      await harness.endPlayback(tester);
      expect(find.byType(DeckBar), findsNothing);
    });

    testWidgets('a stalled stream draws the buffering ring', (tester) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();
      expect(find.byType(WaxSpinner), findsNothing);

      engine.buffer();
      await tester.pump();
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 100));
      expect(
        find.byType(WaxSpinner),
        findsNothing,
        reason: 'a wait that ends at once is not drawn',
      );
      await tester.pump(const Duration(milliseconds: 500));
      expect(find.byType(WaxSpinner), findsOneWidget);
      expect(find.bySemanticsLabel('Buffering'), findsOneWidget);
      expect(find.bySemanticsLabel('Pause'), findsOneWidget);

      engine.buffer(on: false);
      await tester.pump();
      await tester.pump();
      expect(find.byType(WaxSpinner), findsNothing);
    });

    testWidgets('a stream reopened where it stood reads as playing and '
        'waiting', (tester) async {
      final repo = FakeRepository(items: [testItem('tr-A')])
        ..transcodedPids.add('tr-A');
      final engine = FakeEngine()..buffered = const Duration(seconds: 5);
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      final gate = Completer<void>();
      engine.loadGate = gate;
      unawaited(
        harness.playback.liveSession!.seek(const Duration(seconds: 90)),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 500));
      expect(engine.playing, isFalse, reason: 'the load stopped it');
      expect(find.bySemanticsLabel('Pause'), findsOneWidget);
      expect(find.byType(WaxSpinner), findsOneWidget);

      gate.complete();
      await tester.pump();
      await tester.pump();
      expect(engine.playing, isTrue);
      expect(find.byType(WaxSpinner), findsNothing);
    });

    testWidgets('Pause pressed while a stream reopens keeps it paused', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-A')])
        ..transcodedPids.add('tr-A');
      final engine = FakeEngine()..buffered = const Duration(seconds: 5);
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      final gate = Completer<void>();
      engine.loadGate = gate;
      unawaited(
        harness.playback.liveSession!.seek(const Duration(seconds: 90)),
      );
      await tester.pump();
      await tester.tap(find.bySemanticsLabel('Pause'));
      await tester.pump();
      expect(find.bySemanticsLabel('Play'), findsOneWidget);

      gate.complete();
      await tester.pump();
      await tester.pump();
      expect(engine.playing, isFalse, reason: 'the press was a pause');
    });

    testWidgets('a track change reads Pause through its load, and a press '
        'there lands it paused', (tester) async {
      // The engine stands stopped for the incoming track's load, and the
      // transport used to read it: Play, said aloud to a screen reader on
      // every change of track, and a press that did nothing.
      final repo = FakeRepository(items: [testItem('tr-A'), testItem('tr-B')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      harness.play([testItem('tr-A'), testItem('tr-B')]);
      await tester.pumpAndSettle();

      final gate = Completer<void>();
      engine.loadGate = gate;
      unawaited(harness.playback.next());
      await tester.pump();
      await tester.pump();
      expect(engine.playing, isFalse, reason: 'the load stopped the engine');
      expect(find.bySemanticsLabel('Pause'), findsOneWidget);

      await tester.tap(find.bySemanticsLabel('Pause'));
      await tester.pump();
      expect(find.bySemanticsLabel('Play'), findsOneWidget);
      gate.complete();
      await tester.pumpAndSettle();
      expect(engine.loadedUrl, contains('tr-B'));
      expect(engine.playing, isFalse, reason: 'the press was a pause');
    });

    testWidgets('a load that lands at once never draws the ring', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      engine.buffer();
      await tester.pump();
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 100));
      expect(find.byType(WaxSpinner), findsNothing);
      engine.buffer(on: false);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 600));
      expect(find.byType(WaxSpinner), findsNothing);
    });

    testWidgets('shows the modes its own controls cycle', (tester) async {
      // A toggle that never changes when pressed is indistinguishable
      // from a dead one, in greyscale and to a screen reader alike.
      final repo = FakeRepository(items: [testItem('tr-A'), testItem('tr-B')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      harness.play([testItem('tr-A'), testItem('tr-B')], source: _album);
      await tester.pumpAndSettle();

      expect(find.bySemanticsLabel('Shuffle off'), findsOneWidget);
      expect(find.bySemanticsLabel('Repeat off'), findsOneWidget);

      await tester.tap(find.bySemanticsLabel('Shuffle off'));
      await tester.tap(find.bySemanticsLabel('Repeat off'));
      await tester.pumpAndSettle();

      expect(find.bySemanticsLabel('Shuffle on'), findsOneWidget);
      expect(find.bySemanticsLabel('Repeat all'), findsOneWidget);
      expect(harness.container.read(queueControllerProvider).shuffled, isTrue);

      await tester.tap(find.bySemanticsLabel('Repeat all'));
      await tester.pumpAndSettle();
      expect(find.bySemanticsLabel('Repeat one'), findsOneWidget);
    });

    testWidgets('steps the queue from the bar', (tester) async {
      final repo = FakeRepository(items: [testItem('tr-A'), testItem('tr-B')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);

      harness.play([
        testItem('tr-A', title: 'First'),
        testItem('tr-B', title: 'Second'),
      ], source: _album);
      await tester.pumpAndSettle();
      expect(find.text('First'), findsOneWidget);

      await tester.tap(find.bySemanticsLabel('Next'));
      await tester.pumpAndSettle();

      expect(find.text('Second'), findsOneWidget);
      expect(harness.container.read(queueControllerProvider).currentIndex, 1);
    });

    testWidgets('offers next only where the queue has one', (tester) async {
      final repo = FakeRepository(items: [testItem('tr-A'), testItem('tr-B')]);
      final harness = await _pumpDeck(tester, repo: repo, engine: FakeEngine());

      bool nextEnabled() => tester
          .widget<Semantics>(_byId(SemanticsIds.deckNext))
          .properties
          .enabled!;

      // An explicit source, so the only reason this can be false is the
      // lone entry: the harness default would answer for it too.
      harness.play([testItem('tr-A')], source: _album);
      await tester.pumpAndSettle();
      expect(nextEnabled(), isFalse, reason: 'nothing behind a lone entry');

      harness.play([testItem('tr-A'), testItem('tr-B')], source: _album);
      await tester.pumpAndSettle();
      expect(nextEnabled(), isTrue);

      await tester.tap(find.bySemanticsLabel('Next'));
      await tester.pumpAndSettle();
      expect(nextEnabled(), isFalse, reason: 'now standing on the last entry');
    });

    testWidgets('opens the words beside the page, for a track that has any', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: FakeEngine(),
        routed: true,
      );
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.deckLyrics));
      await tester.pumpAndSettle();
      expect(harness.container.read(sidePanelProvider), WaxPanel.lyrics);

      // A book's words are not a thing to follow, so the bar offers no
      // control for them.
      harness.play([
        testItem('bk-1', mediaType: MediaType.audiobook, title: 'A Book'),
      ]);
      await tester.pumpAndSettle();
      expect(find.bySemanticsIdentifier(SemanticsIds.deckLyrics), findsNothing);
    });

    testWidgets('and drops the control on a bar with no cluster', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: FakeEngine(),
        size: const Size(420, 900),
      );
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      expect(find.bySemanticsIdentifier(SemanticsIds.deckLyrics), findsNothing);
    });

    // Words, speed and timecode digits left while the next entry loaded,
    // resizing the zones twice a track.
    for (final spoken in <bool>[false, true]) {
      testWidgets('holds its layout through a skip'
          '${spoken ? ', spoken word' : ''}', (tester) async {
        final kind = spoken ? MediaType.audiobook : MediaType.music;
        final a = testItem(
          spoken ? 'bk-A' : 'tr-A',
          mediaType: kind,
          title: 'First',
          durationMs: 245000,
        );
        final b = testItem(
          spoken ? 'bk-B' : 'tr-B',
          mediaType: kind,
          title: 'Second',
          durationMs: 750000,
        );
        final repo = FakeRepository(items: [a, b]);
        final engine = FakeEngine(mediaDuration: const Duration(seconds: 245));
        final harness = await _pumpDeck(tester, repo: repo, engine: engine);
        harness.play([a, b], source: _album);
        await tester.pumpAndSettle();
        final playing = _layoutOf(tester);

        final gate = repo.playInfoGate = Completer<void>();
        engine.mediaDuration = const Duration(seconds: 750);
        unawaited(harness.playback.next());
        await tester.pumpAndSettle();
        expect(find.text('Second'), findsOneWidget);
        expect(
          harness.container.read(nowPlayingProvider).session,
          isNull,
          reason: 'the next entry is still loading',
        );
        expect(_layoutOf(tester), playing);

        gate.complete();
        await tester.pumpAndSettle();
        expect(harness.container.read(nowPlayingProvider).session, isNotNull);
        expect(_layoutOf(tester), playing);
      });
    }

    testWidgets('keeps an unresolved entry\'s controls, disabled', (
      tester,
    ) async {
      // Star, cast and menu need the item a pid-only entry has not
      // resolved yet; they wait in their slots rather than arrive later.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final harness = await _pumpDeck(tester, repo: repo, engine: FakeEngine());
      final gate = repo.getItemGate = Completer<void>();
      unawaited(harness.playback.playPids(['tr-A'], source: _album));
      await tester.pumpAndSettle();
      expect(harness.container.read(nowPlayingProvider).item, isNull);

      for (final id in <String>[
        SemanticsIds.deckStar,
        SemanticsIds.deckCast,
        SemanticsIds.deckMore,
      ]) {
        final control = tester.widget<Semantics>(_byId(id));
        expect(control.properties.enabled, isFalse, reason: id);
        expect(control.properties.label, isNotEmpty, reason: id);
      }
      final pending = _layoutOf(tester);

      gate.complete();
      await tester.pumpAndSettle();
      expect(harness.container.read(nowPlayingProvider).item, isNotNull);
      expect(
        tester
            .widget<Semantics>(_byId(SemanticsIds.deckMore))
            .properties
            .enabled,
        isTrue,
      );
      expect(_layoutOf(tester), pending);
    });

    testWidgets('draws the kind of an entry named by pid alone', (
      tester,
    ) async {
      // A track started after a book kept the book's transport until the
      // track resolved.
      final book = testItem(
        'bk-1',
        mediaType: MediaType.audiobook,
        title: 'A Book',
      );
      final repo = FakeRepository(items: [book, testItem('tr-A')]);
      final harness = await _pumpDeck(tester, repo: repo, engine: FakeEngine());
      harness.play([book]);
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.deckSkipBack), findsOneWidget);

      final gate = repo.getItemGate = Completer<void>();
      unawaited(harness.playback.playPids(['tr-A'], source: _album));
      await tester.pumpAndSettle();
      expect(harness.container.read(nowPlayingProvider).item, isNull);
      expect(_byId(SemanticsIds.deckSkipBack), findsNothing);
      expect(_byId(SemanticsIds.deckPrevious), findsOneWidget);
      expect(_byId(SemanticsIds.deckLyrics), findsOneWidget);

      gate.complete();
      await tester.pumpAndSettle();
    });

    testWidgets('holds nothing pending for an entry that failed to resolve', (
      tester,
    ) async {
      await captureDebugPrints(() async {
        final repo = FakeRepository(items: [testItem('tr-A')]);
        final harness = await _pumpDeck(
          tester,
          repo: repo,
          engine: FakeEngine(),
        );
        unawaited(harness.playback.playPids(['tr-gone'], source: _album));
        await tester.pumpAndSettle();
        expect(harness.container.read(nowPlayingProvider).error, isNotNull);

        for (final id in <String>[
          SemanticsIds.deckStar,
          SemanticsIds.deckCast,
          SemanticsIds.deckMore,
        ]) {
          expect(_byId(id), findsNothing, reason: id);
        }
      });
    });

    testWidgets('offers the words exactly when the command does', (
      tester,
    ) async {
      await captureDebugPrints(() async {
        final repo = FakeRepository(items: [testItem('tr-A')]);
        final harness = await _pumpDeck(
          tester,
          repo: repo,
          engine: FakeEngine(),
        );
        bool command() => waxStandingCommands
            .firstWhere((c) => c.id == 'lyrics')
            .isEnabled(tester.element(find.byType(DeckBarHost)) as WidgetRef);

        // Loading counts: the bar keeps the toggle through a skip.
        final gate = repo.playInfoGate = Completer<void>();
        harness.play([testItem('tr-A')]);
        await tester.pumpAndSettle();
        expect(harness.container.read(nowPlayingProvider).session, isNull);
        expect(_byId(SemanticsIds.deckLyrics), findsOneWidget);
        expect(command(), isTrue);
        gate.complete();
        await tester.pumpAndSettle();

        // A start that failed has nothing to follow the words of.
        unawaited(harness.playback.playPids(['tr-gone'], source: _album));
        await tester.pumpAndSettle();
        expect(harness.container.read(nowPlayingProvider).error, isNotNull);
        expect(_byId(SemanticsIds.deckLyrics), findsNothing);
        expect(command(), isFalse);
      });
    });

    testWidgets('ticks its progress without rebuilding the bar', (
      tester,
    ) async {
      // The bar is on screen for the whole session, so a rebuild per
      // position tick is the app's most repeated frame work. Only the
      // leaf that draws the position may rebuild.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine(mediaDuration: const Duration(minutes: 4));
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: engine,
        size: const Size(400, 800),
      );
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      final before = tester.widget<DeckBar>(find.byType(DeckBar));
      double progress() => tester
          .widget<LinearProgressIndicator>(find.byType(LinearProgressIndicator))
          .value!;
      final wasAt = progress();

      engine.advance(const Duration(minutes: 1));
      // Twice: the position rides a stream into the notifier, and the
      // leaf listening to it rebuilds on the frame after that.
      await tester.pump();
      await tester.pump();

      expect(progress(), greaterThan(wasAt), reason: 'the hairline moved');
      expect(
        identical(tester.widget<DeckBar>(find.byType(DeckBar)), before),
        isTrue,
        reason: 'the bar itself did not rebuild',
      );
    });

    testWidgets('says so when the browser refuses to resume', (tester) async {
      await captureDebugPrints(() async {
        final repo = FakeRepository(items: [testItem('tr-A')]);
        final engine = FakeEngine()..refuseNextPlay = true;
        final harness = await _pumpDeck(tester, repo: repo, engine: engine);

        harness.play([testItem('tr-A')]);
        await tester.pumpAndSettle();

        expect(engine.playing, isFalse);
        expect(find.bySemanticsLabel('Tap to resume'), findsOneWidget);

        await tester.tap(find.bySemanticsLabel('Tap to resume'));
        await tester.pumpAndSettle();

        expect(engine.playing, isTrue, reason: 'the tap is the gesture');
        expect(find.bySemanticsLabel('Pause'), findsOneWidget);
      });
    });

    testWidgets('does not restart a start that is still loading', (
      tester,
    ) async {
      // The bar's button is live while an entry is loading, because an
      // entry with no session is also what an engine hand-over leaves
      // behind. Pressing it there used to begin a second start: the
      // first was superseded mid-load, its stream token and listen
      // session re-minted, and the position it was asked for dropped. It
      // reads Pause there now, the start meaning to play, and pressing it
      // lands that start paused.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine(mediaDuration: const Duration(minutes: 5));
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      final gate = repo.playInfoGate = Completer<void>();

      harness.playback.play(
        [testItem('tr-A')],
        source: playedAlone(testItem('tr-A')),
        positionMs: 90000,
      );
      await tester.pump();
      final generation = harness.playback.startGeneration;

      await tester.tap(find.bySemanticsLabel('Pause'));
      await tester.pumpAndSettle();
      expect(
        harness.playback.startGeneration,
        generation,
        reason: 'the load in flight is the one that finishes',
      );

      gate.complete();
      await tester.pumpAndSettle();
      expect(engine.position, const Duration(seconds: 90));
      expect(engine.playing, isFalse, reason: 'the press was a pause');
    });

    testWidgets('offers the heart for a named song, at sidebar width only', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final station = RadioStation(
        pid: 'ra-1',
        name: 'Coastal FM',
        streamUrl: 'https://radio.example/stream',
        createdAt: DateTime.utc(2026, 7, 1),
      );
      repo.radioStationsByPid[station.pid] = station;
      repo.radioNowPlaying[station.pid] = 'Salt Harbour - The Bree Trio';
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      await harness.container
          .read(radioPlaybackProvider.notifier)
          .play(station);
      await tester.pumpAndSettle();

      final heart = _byId(SemanticsIds.deckSaveSong);
      expect(heart, findsOneWidget);
      await tester.tap(heart);
      await tester.pumpAndSettle();
      expect(repo.savedSongRequests, hasLength(1));
      expect(
        harness.container.read(radioPlaybackProvider).nowPlayingSaved,
        isTrue,
      );

      // The compact bar has no right cluster to put it in, and the full
      // face's own heart is one tap away through expand - the same
      // bargain the star and the level already make here.
      tester.view.physicalSize = const Size(600, 900);
      await tester.pumpAndSettle();
      expect(heart, findsNothing);
    });

    testWidgets("the bar's heart keeps an open saved list in step", (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final station = RadioStation(
        pid: 'ra-1',
        name: 'Coastal FM',
        streamUrl: 'https://radio.example/stream',
        createdAt: DateTime.utc(2026, 7, 1),
      );
      repo.radioStationsByPid[station.pid] = station;
      repo.radioNowPlaying[station.pid] = 'Salt Harbour - The Bree Trio';
      final harness = await _pumpDeck(tester, repo: repo, engine: FakeEngine());
      final list = harness.container.listen(radioSavedProvider, (_, _) {});
      addTearDown(list.close);
      await harness.container
          .read(radioPlaybackProvider.notifier)
          .play(station);
      await tester.pumpAndSettle();
      int? rows() =>
          harness.container.read(radioSavedProvider).value?.songs.length;
      expect(rows(), 0);

      await tester.tap(_byId(SemanticsIds.deckSaveSong));
      await tester.pumpAndSettle();
      expect(rows(), 1);

      await tester.tap(_byId(SemanticsIds.deckSaveSong));
      await tester.pumpAndSettle();
      expect(rows(), 0);
    });

    testWidgets('draws the matched song cover, not only the logo', (
      tester,
    ) async {
      // The face full screen has drawn the song's cover for a while; the
      // bar it collapses into drew the station logo, so what was playing
      // was visible only after expanding.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final station = RadioStation(
        pid: 'ra-2',
        name: 'Coastal FM',
        streamUrl: 'https://radio.example/stream',
        createdAt: DateTime.utc(2026, 7, 1),
      );
      repo
        ..radioStationsByPid[station.pid] = station
        ..radioNowPlaying[station.pid] = 'Salt Harbour - The Bree Trio'
        ..radioNowPlayingItemPid[station.pid] = 'tr-A';
      final engine = FakeEngine();
      final artwork = FakeArtworkStore();
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: engine,
        container: appContainer(repo: repo, engine: engine, artwork: artwork),
      );
      await harness.container
          .read(radioPlaybackProvider.notifier)
          .play(station);
      await tester.pumpAndSettle();

      expect(
        artwork.requested,
        contains('${repo.artUrlFor('tr-A')}?v=1'),
        reason: 'the bar must ask for the song the station is playing',
      );
      // And it is drawn as a sleeve, not as a logo: a cover cropped to a
      // circle loses its corners, which is most of an album cover.
      expect(
        tester.widget<ArtworkImage>(find.byType(ArtworkImage).first).shape,
        ArtworkShape.square,
      );

      // With nothing matched the logo is still what it draws.
      repo.radioNowPlayingItemPid.remove(station.pid);
      await harness.container.read(radioPlaybackProvider.notifier).stop();
      await harness.container
          .read(radioPlaybackProvider.notifier)
          .play(station);
      await tester.pumpAndSettle();
      expect(artwork.requested, contains(repo.radioLogoUrlFor('ra-2')));
      expect(
        tester.widget<ArtworkImage>(find.byType(ArtworkImage).first).shape,
        ArtworkShape.circle,
      );
    });

    testWidgets('follows live radio onto the station', (tester) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final station = RadioStation(
        pid: 'ra-1',
        name: 'Coastal FM',
        streamUrl: 'https://radio.example/stream',
        logoUrl: 'https://coastal.example/logo.png',
        createdAt: DateTime.utc(2026, 7, 1),
      );
      repo.radioStationsByPid[station.pid] = station;
      final engine = FakeEngine();
      final artwork = FakeArtworkStore();
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: engine,
        container: appContainer(repo: repo, engine: engine, artwork: artwork),
      );
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();
      engine.advance(const Duration(seconds: 30));
      await tester.pump();

      await harness.container
          .read(radioPlaybackProvider.notifier)
          .play(station);
      await tester.pumpAndSettle();

      expect(find.text('Coastal FM'), findsOneWidget);
      // A live stream has no pause that means anything, and no seek bar
      // to pretend it has a position.
      expect(find.bySemanticsLabel('Stop'), findsOneWidget);
      expect(find.byType(WaxSeekBar), findsNothing);

      // Through the proxy here too. The hub was converted and this face was
      // missed, so the station drawn on every screen was fetched from the
      // station host.
      expect(artwork.requested, contains(repo.radioLogoUrlFor('ra-1')));
      expect(
        artwork.requested.any((url) => url.startsWith('https://coastal')),
        isFalse,
      );

      // Stopping the station leaves nothing playing. The queue the station
      // displaced is offered back rather than drawn as if it were current.
      await harness.container.read(radioPlaybackProvider.notifier).stop();
      await tester.pumpAndSettle();
      expect(find.byType(DeckBar), findsNothing);
      expect(find.byType(WaxSeekBar), findsNothing);
      expect(_byId(SemanticsIds.deckOffer), findsOneWidget);
      expect(find.text('Prancing Pony Blues'), findsOneWidget);
      expect(find.text('Pick up where you left off'), findsOneWidget);
      // Said once, not as a heading and again as a caption.
      expect(
        tester
            .widget<Semantics>(_byId(SemanticsIds.deckOffer))
            .properties
            .label,
        'Pick up where you left off, Prancing Pony Blues',
      );
      expect(_byId(SemanticsIds.deckOfferResume), findsOneWidget);
      expect(_byId(SemanticsIds.deckOfferDismiss), findsOneWidget);
      expect(engine.playing, isFalse);
      expect(
        harness.container.read(queueControllerProvider).currentEntry?.pid,
        'tr-A',
      );

      await tester.tap(_byId(SemanticsIds.deckOfferResume));
      await tester.pumpAndSettle();
      expect(engine.playing, isTrue);
      expect(engine.loadedUrl, contains('tr-A'));
      expect(engine.position, const Duration(seconds: 30));
      expect(find.byType(DeckBar), findsOneWidget);
      expect(_byId(SemanticsIds.deckOffer), findsNothing);
    });

    testWidgets('a track queued under a station is offered as queued, and '
        'starts at its head', (tester) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      // Heard to 1:12 once, and never since.
      repo.playPositions['tr-A'] = 72000;
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      final radio = harness.container.read(radioPlaybackProvider.notifier);
      await radio.play(
        RadioStation(
          pid: 'ra-1',
          name: 'Coastal FM',
          streamUrl: 'https://radio.example/stream',
          createdAt: DateTime.utc(2026, 7, 1),
        ),
      );
      await tester.pumpAndSettle();
      harness.playback.enqueue([testItem('tr-A')]);
      await tester.pumpAndSettle();
      await radio.stop();
      await tester.pumpAndSettle();

      // It never played, so the offer names no place to come back to.
      expect(_byId(SemanticsIds.deckOffer), findsOneWidget);
      expect(find.text('Prancing Pony Blues'), findsOneWidget);
      expect(find.text('1 queued item'), findsOneWidget);
      expect(find.text('Pick up where you left off'), findsNothing);
      expect(
        tester
            .widget<Semantics>(_byId(SemanticsIds.deckOffer))
            .properties
            .label,
        '1 queued item, Prancing Pony Blues',
      );

      await tester.tap(_byId(SemanticsIds.deckOfferResume));
      await tester.pumpAndSettle();
      expect(engine.loadedUrl, contains('tr-A'));
      expect(engine.position, Duration.zero);
      expect(engine.playing, isTrue);
      expect(_byId(SemanticsIds.deckOffer), findsNothing);
    });

    testWidgets('an undo a station overtook before it loaded is offered as a '
        'place to pick up from', (tester) async {
      final repo = FakeRepository(items: [testItem('tr-A'), testItem('tr-B')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();
      engine.advance(const Duration(seconds: 6));
      await tester.pump();
      // A tap replaces it. Its summary is gone by the time the undo asks for
      // it back, so that start waits on a fetch.
      harness.play([testItem('tr-B')]);
      await tester.pumpAndSettle();
      harness.playback.forgetItems({'A'});
      final gate = Completer<void>();
      repo.getItemGate = gate;
      harness.playback.undoReplace();
      await tester.pump();
      final radio = harness.container.read(radioPlaybackProvider.notifier);
      await radio.play(
        RadioStation(
          pid: 'ra-1',
          name: 'Coastal FM',
          streamUrl: 'https://radio.example/stream',
          createdAt: DateTime.utc(2026, 7, 1),
        ),
      );
      await tester.pumpAndSettle();
      repo.getItemGate = null;
      gate.complete();
      await harness.playback.settled;
      await radio.stop();
      await tester.pumpAndSettle();

      // The undo was to resume at 0:06: the offer names a place to come
      // back to rather than a count.
      expect(_byId(SemanticsIds.deckOffer), findsOneWidget);
      expect(find.text('Pick up where you left off'), findsOneWidget);
      expect(find.text('1 queued item'), findsNothing);

      await tester.tap(_byId(SemanticsIds.deckOfferResume));
      await tester.pumpAndSettle();
      expect(engine.loadedUrl, contains('tr-A'));
      expect(engine.position, const Duration(seconds: 6));
      expect(engine.playing, isTrue);
    });

    testWidgets('a start given a place that a station overtook before it '
        'loaded is offered as a place to pick up from', (tester) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      final gate = Completer<void>();
      repo.getItemGate = gate;
      // A bookmark's, or a handoff's: a position asked for outright.
      final started = harness.playback.playPids(
        ['tr-A'],
        source: QueueSource.none,
        positionMs: 6000,
      );
      await tester.pump();
      final radio = harness.container.read(radioPlaybackProvider.notifier);
      await radio.play(
        RadioStation(
          pid: 'ra-1',
          name: 'Coastal FM',
          streamUrl: 'https://radio.example/stream',
          createdAt: DateTime.utc(2026, 7, 1),
        ),
      );
      await tester.pumpAndSettle();
      repo.getItemGate = null;
      gate.complete();
      await started;
      await radio.stop();
      await tester.pumpAndSettle();

      expect(_byId(SemanticsIds.deckOffer), findsOneWidget);
      expect(find.text('Pick up where you left off'), findsOneWidget);
      expect(find.text('1 queued item'), findsNothing);

      await tester.tap(_byId(SemanticsIds.deckOfferResume));
      await tester.pumpAndSettle();
      expect(engine.loadedUrl, contains('tr-A'));
      expect(engine.position, const Duration(seconds: 6));
      expect(engine.playing, isTrue);
    });

    testWidgets('an entry queued under a station that nothing has named '
        'says its count once', (tester) async {
      // A queue handed over by pid: only the entry that played resolved.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      unawaited(
        harness.playback.playPids(['tr-A', 'tr-B'], source: QueueSource.none),
      );
      await tester.pumpAndSettle();
      final radio = harness.container.read(radioPlaybackProvider.notifier);
      await radio.play(
        RadioStation(
          pid: 'ra-1',
          name: 'Coastal FM',
          streamUrl: 'https://radio.example/stream',
          createdAt: DateTime.utc(2026, 7, 1),
        ),
      );
      await tester.pumpAndSettle();
      // What lands in the parked entry's place never played, and was
      // never named.
      harness.playback.dropCurrent();
      await radio.stop();
      await tester.pumpAndSettle();

      expect(_byId(SemanticsIds.deckOffer), findsOneWidget);
      expect(find.text('1 queued item'), findsOneWidget);
      expect(find.text('Pick up where you left off'), findsNothing);
      expect(
        tester
            .widget<Semantics>(_byId(SemanticsIds.deckOffer))
            .properties
            .label,
        '1 queued item',
      );
    });

    testWidgets('a queue a stopped station displaced can be let go', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();
      final radio = harness.container.read(radioPlaybackProvider.notifier);
      await radio.play(
        RadioStation(
          pid: 'ra-1',
          name: 'Coastal FM',
          streamUrl: 'https://radio.example/stream',
          createdAt: DateTime.utc(2026, 7, 1),
        ),
      );
      await tester.pumpAndSettle();
      await radio.stop();
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.deckOffer), findsOneWidget);

      await tester.tap(_byId(SemanticsIds.deckOfferDismiss));
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.deckOffer), findsNothing);
      expect(find.byType(DeckBar), findsNothing);
      expect(harness.container.read(queueControllerProvider).isEmpty, isTrue);
      expect(engine.playing, isFalse);
    });

    testWidgets('a refused station says so instead of offering to stop', (
      tester,
    ) async {
      await captureDebugPrints(() async {
        // The gate is the engine's and a station rides the same engine, so
        // this bar is the only surface that could report a refusal. Left
        // unwired it drew "Play" over a silent stream and stopped the
        // station when that was pressed.
        final repo = FakeRepository(items: [testItem('tr-A')]);
        final station = RadioStation(
          pid: 'ra-1',
          name: 'Coastal FM',
          streamUrl: 'https://radio.example/stream',
          createdAt: DateTime.utc(2026, 7, 1),
        );
        repo.radioStationsByPid[station.pid] = station;
        final engine = FakeEngine()..refuseNextPlay = true;
        final harness = await _pumpDeck(tester, repo: repo, engine: engine);

        await harness.container
            .read(radioPlaybackProvider.notifier)
            .play(station);
        await tester.pumpAndSettle();

        expect(find.text('Coastal FM'), findsOneWidget);
        expect(find.bySemanticsLabel('Tap to resume'), findsOneWidget);

        await tester.tap(find.bySemanticsLabel('Tap to resume'));
        await tester.pumpAndSettle();

        expect(engine.playing, isTrue, reason: 'the tap is the gesture');
        expect(
          harness.container.read(radioPlaybackProvider).station,
          isNotNull,
          reason: 'the station is still tuned',
        );
      });
    });
  });

  group('a book with chapters', () {
    const bookPid = 'bk-01JZX5N8QW3F4V9T2B7KDSPAN01';

    testWidgets('spans the chapter on the deck by default and the book on '
        'request', (tester) async {
      final repo = FakeRepository()
        ..books[bookPid] = testBook(
          bookPid,
          durationMs: 3600000,
          chapters: const [
            ChapterMark(index: 0, title: 'An Unexpected Party', startMs: 0),
            ChapterMark(index: 1, title: 'Roast Mutton', startMs: 1800000),
          ],
        );
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(hours: 1)),
        routed: true,
      );
      harness.play([
        testItem(bookPid, mediaType: MediaType.audiobook, durationMs: 3600000),
      ]);
      await tester.pumpAndSettle();

      Finder timecode(String text) =>
          find.descendant(of: find.byType(DeckBar), matching: find.text(text));
      expect(timecode('30:00'), findsOneWidget, reason: 'the chapter');
      expect(timecode('1:00:00'), findsNothing);

      await tester.tap(_byId(SemanticsIds.deckSpan));
      await tester.pumpAndSettle();
      expect(timecode('1:00:00'), findsOneWidget, reason: 'the whole book');
      expect(timecode('30:00'), findsNothing);

      // The menu switches it too, which is the compact bar's only way.
      await tester.tap(find.bySemanticsLabel('More'));
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.deckSpanToggle));
      await tester.pumpAndSettle();
      expect(timecode('30:00'), findsOneWidget);
      await tester.tap(_byId(SemanticsIds.deckSpan));
      await tester.pumpAndSettle();

      // One scope: the full player opens on what the deck chose.
      await tester.tap(_byId(SemanticsIds.deckExpand));
      await tester.pumpAndSettle();
      expect(
        tester.getSemantics(
          find.bySemanticsIdentifier(SemanticsIds.playerTimeline('book')),
        ),
        isSemantics(isSelected: true),
      );
    });

    testWidgets('spans what the full player chose once it collapses', (
      tester,
    ) async {
      // The bar stays mounted under the player, so the switch reaches it
      // while it is covered.
      final repo = FakeRepository()
        ..books[bookPid] = testBook(
          bookPid,
          durationMs: 3600000,
          chapters: const [
            ChapterMark(index: 0, title: 'An Unexpected Party', startMs: 0),
            ChapterMark(index: 1, title: 'Roast Mutton', startMs: 1800000),
          ],
        );
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(hours: 1)),
        routed: true,
      );
      harness.play([
        testItem(bookPid, mediaType: MediaType.audiobook, durationMs: 3600000),
      ]);
      await tester.pumpAndSettle();
      Finder timecode(String text) =>
          find.descendant(of: find.byType(DeckBar), matching: find.text(text));
      expect(timecode('30:00'), findsOneWidget);

      await tester.tap(_byId(SemanticsIds.deckExpand));
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerTimeline('book')),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playerBack));
      await tester.pumpAndSettle();

      expect(timecode('1:00:00'), findsOneWidget);
      expect(timecode('30:00'), findsNothing);
    });

    testWidgets('draws no switch for a book without chapters', (tester) async {
      final repo = FakeRepository()
        ..books[bookPid] = testBook(bookPid, durationMs: 3600000);
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(hours: 1)),
      );
      harness.play([
        testItem(bookPid, mediaType: MediaType.audiobook, durationMs: 3600000),
      ]);
      await tester.pumpAndSettle();

      expect(
        find.descendant(
          of: find.byType(DeckBar),
          matching: find.text('1:00:00'),
        ),
        findsOneWidget,
      );
      expect(_byId(SemanticsIds.deckSpan), findsNothing);
    });
  });

  group('the volume slider', () {
    testWidgets('drives local output and follows it back', (tester) async {
      // The condition 5.2 gives desktop and web, which P7 built in
      // neither of the faces it belongs to. The level has to *follow* the
      // engine rather than store its own copy: a routed set-volume from
      // another device and the sleep timer's fade both write there
      // without asking any widget.
      // The gate is the platform, and flutter_test pins that to Android so
      // tests are deterministic - which is exactly the half of 5.2 that
      // gets no slider. Overridden through the provider rather than the
      // foundation global, which the harness checks nobody has moved.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: engine,
        container: playbackContainer(
          repo: repo,
          engine: engine,
          extra: [localVolumeAvailableProvider.overrideWithValue(true)],
        ),
      );
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      final slider = find.bySemanticsIdentifier(SemanticsIds.deckVolume);
      expect(slider, findsOneWidget);
      expect(tester.getSemantics(slider).value, '100%');

      // A screen reader can set it, which is the contract a semantic
      // slider makes and the reason this is not a bare gesture detector.
      tester.binding.performSemanticsAction(
        SemanticsActionEvent(
          type: SemanticsAction.decrease,
          nodeId: tester.getSemantics(slider).id,
          viewId: tester.view.viewId,
        ),
      );
      await tester.pumpAndSettle();
      expect(engine.volume, closeTo(0.95, 0.001));

      // Somebody else turns this device down: the slider says so, because
      // it reads the engine rather than remembering what it last sent.
      await engine.setVolume(0.25);
      await tester.pumpAndSettle();
      expect(tester.getSemantics(slider).value, '25%');

      // Mute remembers where it was, so it can be undone.
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.deckMute));
      await tester.pumpAndSettle();
      expect(engine.volume, 0);
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.deckMute));
      await tester.pumpAndSettle();
      expect(engine.volume, closeTo(0.25, 0.001));
    });

    testWidgets('the level moves under the finger, not on release', (
      tester,
    ) async {
      // The filed bug: the gain only changed when the finger let go.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: engine,
        container: playbackContainer(
          repo: repo,
          engine: engine,
          extra: [localVolumeAvailableProvider.overrideWithValue(true)],
        ),
      );
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      final slider = find.bySemanticsIdentifier(SemanticsIds.deckVolume);
      final before = engine.volume;
      final gesture = await tester.startGesture(tester.getCenter(slider));
      await gesture.moveBy(Offset(-tester.getSize(slider).width / 2 + 4, 0));
      await tester.pump();
      expect(
        engine.volume,
        lessThan(before),
        reason: 'the gain must follow the drag, not wait for release',
      );

      await gesture.up();
      await tester.pumpAndSettle();
    });

    testWidgets('a level set from elsewhere becomes the one to come back to', (
      tester,
    ) async {
      // What mute promises is "put it back where it was", and where it was
      // is whatever the engine last reported - not whatever this device set.
      // Another device raising the volume while muted clears the remembered
      // level through the stream, so the next mute records the new one.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final container = playbackContainer(
        repo: repo,
        engine: engine,
        extra: [localVolumeAvailableProvider.overrideWithValue(true)],
      );
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: engine,
        container: container,
      );
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      final volume = container.read(outputVolumeProvider.notifier);
      await volume.set(0.8);
      await volume.toggleMute();
      expect(engine.volume, 0);

      // Another device turns this one up while it is silenced. That is the
      // level now, so muting again records it and unmuting restores it -
      // 0.8 is gone, and putting it back would be this device overruling
      // the one the listener just used.
      await engine.setVolume(0.4);
      await tester.pumpAndSettle();
      expect(container.read(outputVolumeProvider), closeTo(0.4, 0.001));

      await volume.toggleMute();
      expect(engine.volume, 0);
      await volume.toggleMute();
      expect(engine.volume, closeTo(0.4, 0.001));

      // And with nothing ever recorded, unmuting goes to full rather than
      // staying silent: a control whose only effect is to do nothing is
      // worse than one that guesses.
      final fresh = playbackContainer(
        repo: repo,
        engine: FakeEngine(),
        extra: [localVolumeAvailableProvider.overrideWithValue(true)],
      );
      await fresh.read(audioEngineProvider).setVolume(0);
      await fresh.read(outputVolumeProvider.notifier).toggleMute();
      expect(fresh.read(audioEngineProvider).volume, 1.0);
    });

    testWidgets('is on the radio face too, over the same engine gain', (
      tester,
    ) async {
      // The reported bug: the bar carried a level on every face but the
      // one live radio was on. A station is the engine's output like an
      // item is, and the two faces share the gain, so a level set while a
      // station plays is still there when an item takes the engine back.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final station = RadioStation(
        pid: 'ra-1',
        name: 'Coastal FM',
        streamUrl: 'https://radio.example/stream',
        createdAt: DateTime.utc(2026, 7, 1),
      );
      repo.radioStationsByPid[station.pid] = station;
      final engine = FakeEngine();
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: engine,
        container: playbackContainer(
          repo: repo,
          engine: engine,
          extra: [localVolumeAvailableProvider.overrideWithValue(true)],
        ),
      );

      await harness.container
          .read(radioPlaybackProvider.notifier)
          .play(station);
      await tester.pumpAndSettle();
      expect(find.text('Coastal FM'), findsOneWidget);

      final slider = find.bySemanticsIdentifier(SemanticsIds.deckVolume);
      expect(slider, findsOneWidget);
      tester.binding.performSemanticsAction(
        SemanticsActionEvent(
          type: SemanticsAction.decrease,
          nodeId: tester.getSemantics(slider).id,
          viewId: tester.view.viewId,
        ),
      );
      await tester.pumpAndSettle();
      expect(engine.volume, closeTo(0.95, 0.001));

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.deckMute));
      await tester.pumpAndSettle();
      expect(engine.volume, 0);

      // One gain, whichever face is drawing it: the level the station was
      // set to is what the item plays at.
      await harness.container.read(radioPlaybackProvider.notifier).stop();
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();
      expect(engine.volume, 0);
      expect(tester.getSemantics(slider).value, '0%');
    });

    testWidgets('is absent on the compact bar, which has no cluster', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: engine,
        size: const Size(400, 900),
        // Desktop, so the only thing keeping the slider away is the width.
        container: playbackContainer(
          repo: repo,
          engine: engine,
          extra: [localVolumeAvailableProvider.overrideWithValue(true)],
        ),
      );
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      expect(find.byType(DeckBar), findsOneWidget);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.deckVolume),
        findsNothing,
        reason: 'a 64 px bar has no right cluster to hold a track',
      );
    });
  });

  group('the remote face', () {
    testWidgets('says where playback went, and drives it there', (
      tester,
    ) async {
      // The entry this closes: handing a session away used to leave the
      // bar with nothing at all, because the bar read local playback and
      // the remote control was a pushed screen holding its own state.
      final repo = FakeRepository(items: [testItem('tr-A')])
        ..playerEndpoints = const [
          PlayerEndpoint(
            id: 'pe-kitchen',
            kind: 'cast',
            name: 'Kitchen speaker',
            online: true,
            shared: true,
            mine: false,
            volumeControl: true,
            rateControl: false,
          ),
        ];
      final engine = FakeEngine();
      final sent = <Map<String, Object?>>[];
      final container = playbackContainer(
        repo: repo,
        engine: engine,
        extra: [
          connectBusProvider.overrideWith((ref) {
            final bus = ConnectBus(
              send: (frame) {
                sent.add(Map.of(frame));
                return true;
              },
            );
            ref.onDispose(bus.dispose);
            return bus;
          }),
        ],
      );
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: engine,
        container: container,
        routed: true,
      );
      expect(find.byType(DeckBar), findsNothing);

      harness.container
          .read(remoteSessionProvider.notifier)
          .adopt(
            PlaybackSessionInfo(
              id: 'ps-kitchen',
              endpointId: 'pe-kitchen',
              endpointName: 'Kitchen speaker',
              mine: true,
              authority: 'remote',
              playing: true,
              index: 0,
              positionMs: 0,
              positionAt: DateTime.now().toUtc(),
              rate: 1,
              volume: 0.5,
              queueVersion: 1,
              entries: const [
                PlaybackSessionEntry(
                  pid: 'tr-A',
                  title: 'Prancing Pony Blues',
                  artist: 'The Ponies',
                  durationMs: 200000,
                ),
              ],
            ),
          );
      await tester.pumpAndSettle();

      // The caption 5.2 asks for, so a silent device does not read as
      // broken.
      expect(find.byType(DeckBar), findsOneWidget);
      expect(find.textContaining('on Kitchen speaker'), findsOneWidget);

      // The transport is routed rather than local: the engine here is
      // untouched and the verb goes over the bus.
      await tester.tap(find.bySemanticsLabel('Pause'));
      await tester.pump();
      final cmd = sent.lastWhere((f) => f['type'] == 'cmd');
      expect(cmd['verb'], 'pause');
      expect(cmd['sessionId'], 'ps-kitchen');
      expect(engine.playing, isFalse, reason: 'nothing local was playing');
      // Answer the ack: a routed command waits ten seconds for one, and an
      // unanswered wait is a timer outliving the test.
      harness.container.read(connectBusProvider).handleFrame({
        'type': 'ack',
        'id': cmd['id'],
      });
      await tester.pump();

      // The endpoint reports volume control, so the bar draws its level -
      // the second of 5.2's two conditions, and the endpoint's own level
      // rather than this device's.
      final slider = find.bySemanticsIdentifier(SemanticsIds.deckVolume);
      expect(slider, findsOneWidget);
      expect(tester.getSemantics(slider).value, '50%');

      harness.container.read(remoteSessionProvider.notifier).release();
      await tester.pumpAndSettle();
      expect(find.byType(DeckBar), findsNothing);
    });

    testWidgets('a slot hidden from this account reads as playing', (
      tester,
    ) async {
      // Somebody else's queue on a shared device, its current item
      // outside this account's grants: the server empties the slot.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);

      harness.container
          .read(remoteSessionProvider.notifier)
          .adopt(
            PlaybackSessionInfo(
              id: 'ps-kitchen',
              endpointId: 'pe-kitchen',
              endpointName: 'Kitchen speaker',
              mine: false,
              ownerName: 'ana',
              authority: 'remote',
              playing: false,
              index: 0,
              positionMs: 0,
              positionAt: DateTime.now().toUtc(),
              rate: 1,
              queueVersion: 1,
              entries: const [PlaybackSessionEntry(pid: '', title: '')],
            ),
          );
      await tester.pumpAndSettle();

      expect(find.byType(DeckBar), findsOneWidget);
      expect(find.text('Playing'), findsOneWidget);
    });

    testWidgets('offers no seek over an entry with no length', (tester) async {
      // A frame may carry no duration per entry, and every position the
      // seek bar computes is a fraction of it: at zero a scrub would seek
      // the room back to the start.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);

      harness.container
          .read(remoteSessionProvider.notifier)
          .adopt(
            PlaybackSessionInfo(
              id: 'ps-kitchen',
              endpointId: 'pe-kitchen',
              endpointName: 'Kitchen speaker',
              mine: true,
              authority: 'remote',
              // Paused, so no position feed outlives the test.
              playing: false,
              index: 0,
              positionMs: 0,
              positionAt: DateTime.now().toUtc(),
              rate: 1,
              queueVersion: 1,
              entries: const [
                PlaybackSessionEntry(pid: 'tr-Z', title: 'Somewhere Else'),
              ],
            ),
          );
      await tester.pumpAndSettle();

      expect(find.text('Somewhere Else'), findsOneWidget);
      final seek = find.bySemanticsIdentifier(SemanticsIds.deckSeek);
      expect(seek, findsOneWidget);
      expect(
        tester.getSemantics(seek).getSemanticsData().flagsCollection.isEnabled,
        Tristate.isFalse,
        reason: 'a zero-length entry has nowhere to seek to',
      );
    });

    testWidgets('yields to what is playing on this device', (tester) async {
      // The bar's promise is "this is what you are listening to", and
      // local playback is what is coming out of this device. Opening
      // another device's session to skip a track must not take the bar
      // away from the album playing here.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      harness.container
          .read(remoteSessionProvider.notifier)
          .adopt(
            PlaybackSessionInfo(
              id: 'ps-kitchen',
              endpointId: 'pe-kitchen',
              endpointName: 'Kitchen speaker',
              mine: true,
              authority: 'remote',
              // Paused, so no position feed outlives the test.
              playing: false,
              index: 0,
              positionMs: 0,
              positionAt: DateTime.now().toUtc(),
              rate: 1,
              queueVersion: 1,
              entries: const [
                PlaybackSessionEntry(pid: 'tr-Z', title: 'Somewhere Else'),
              ],
            ),
          );
      await tester.pumpAndSettle();

      expect(find.text('Prancing Pony Blues'), findsOneWidget);
      expect(find.text('Somewhere Else'), findsNothing);
    });

    testWidgets('and follows the sound the moment a handoff silences this '
        'device', (tester) async {
      // The precedence rests on an assumption: handing a session away
      // stops local playback. It is the picker that makes it true -
      // this device silences itself as the call answers, rather than
      // waiting for a routed stop, which never arrives at all for a
      // client whose command bus is down. Without that the bar went on
      // naming the album here while the sound came out of the kitchen.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();
      expect(find.text('Prancing Pony Blues'), findsOneWidget);

      await harness.container.read(connectControllerProvider).handedOff();
      harness.container
          .read(remoteSessionProvider.notifier)
          .adopt(
            PlaybackSessionInfo(
              id: 'ps-kitchen',
              endpointId: 'pe-kitchen',
              endpointName: 'Kitchen speaker',
              mine: true,
              authority: 'remote',
              playing: false,
              index: 0,
              positionMs: 0,
              positionAt: DateTime.now().toUtc(),
              rate: 1,
              queueVersion: 1,
              entries: const [
                PlaybackSessionEntry(pid: 'tr-A', title: 'Prancing Pony Blues'),
              ],
            ),
          );
      await tester.pumpAndSettle();

      expect(engine.playing, isFalse);
      expect(find.textContaining('on Kitchen speaker'), findsOneWidget);
    });
  });

  group('opening the player', () {
    testWidgets('is one push however many times the bar is clicked', (
      tester,
    ) async {
      // The expand is one onTap, so a double click fires it twice. That
      // is correct behaviour and it has to be idempotent: without the
      // guard the second click stacks a second player over the first, and
      // backing out once looks like nothing happened. A double-tap
      // recogniser would be the wrong fix - it costs the disambiguation
      // delay and swallows the first tap.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: FakeEngine(),
        routed: true,
      );
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      final router = GoRouter.of(tester.element(find.byType(DeckBar)));
      final before = router.routerDelegate.currentConfiguration.matches.length;

      final expand = _byId(SemanticsIds.deckExpand);
      expect(expand, findsOne, reason: 'the bar says how to open the player');
      await tester.tap(expand);
      await tester.pumpAndSettle();
      expect(
        router.routerDelegate.currentConfiguration.matches,
        hasLength(before + 1),
      );

      // And again on a stack that already has it, which is what the
      // second half of a double click is. `pushOnce` is what makes it a
      // no-op; the bar itself is gone from this host once the player is
      // up, so the guard is exercised through the router.
      router.pushOnce(WaxRoute.nowPlaying);
      await tester.pumpAndSettle();
      expect(
        router.routerDelegate.currentConfiguration.matches,
        hasLength(before + 1),
        reason: 'a second click must not stack a second player',
      );
    });

    testWidgets('takes a click on the padding, not only on what is drawn', (
      tester,
    ) async {
      // deferToChild left the horizontal padding, the gutter between the
      // artwork and the title, and the slack around a shrink-wrapped
      // title block all falling through, which is the half of the bug
      // that reads as "sometimes works and sometimes does not".
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: FakeEngine(),
        size: const Size(500, 900),
        routed: true,
      );
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      final router = GoRouter.of(tester.element(find.byType(DeckBar)));
      final before = router.routerDelegate.currentConfiguration.matches.length;

      // The bar's left edge, inside its padding and over nothing drawn.
      final bar = tester.getRect(find.byType(DeckBar));
      await tester.tapAt(Offset(bar.left + 3, bar.center.dy));
      await tester.pumpAndSettle();
      expect(
        router.routerDelegate.currentConfiguration.matches,
        hasLength(before + 1),
      );
    });

    /// The wide bar over the route table, playing, and the route stack's
    /// depth.
    Future<(PlayerHarness, int Function())> pumpWide(
      WidgetTester tester, {
      FakeEngine? engine,
      FakeRepository? repo,
      ProviderContainer? container,
    }) async {
      repo ??= FakeRepository(items: [testItem('tr-A')]);
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: engine ?? FakeEngine(),
        container: container,
        routed: true,
      );
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();
      final router = GoRouter.of(tester.element(find.byType(DeckBar)));
      return (
        harness,
        () => router.routerDelegate.currentConfiguration.matches.length,
      );
    }

    Finder inBar(Finder finder) =>
        find.descendant(of: find.byType(DeckBar), matching: finder);

    // Every pixel that is not a control opens the player, not only the
    // title zone: the wide bar's dead space used to start at the elapsed
    // time.
    final blanks = <String, Offset Function(WidgetTester)>{
      'beside the transport': (tester) {
        final row = tester.getRect(
          find
              .ancestor(
                of: _byId(SemanticsIds.deckPlay),
                matching: find.byType(Row),
              )
              .first,
        );
        return Offset(row.right + 24, row.center.dy);
      },
      'right of the last control': (tester) {
        final more = tester.getRect(_byId(SemanticsIds.deckMore));
        final bar = tester.getRect(find.byType(DeckBar));
        return Offset((more.right + bar.right) / 2, more.center.dy);
      },
      'under the title': (tester) {
        final art = tester.getRect(inBar(find.byType(ArtworkImage)));
        final title = tester.getRect(
          inBar(find.text('Prancing Pony Blues')).first,
        );
        return Offset(title.center.dx, art.bottom + 4);
      },
      'on the elapsed time': (tester) =>
          tester.getCenter(inBar(find.text('0:00'))),
    };
    for (final MapEntry(key: name, value: spot) in blanks.entries) {
      testWidgets('a wide bar takes a click $name', (tester) async {
        final (_, depth) = await pumpWide(tester);
        final before = depth();
        await tester.tapAt(spot(tester));
        await tester.pumpAndSettle();
        expect(depth(), before + 1);
      });
    }

    testWidgets('a wide bar seeks from its track rather than opening', (
      tester,
    ) async {
      final engine = FakeEngine();
      final (_, depth) = await pumpWide(tester, engine: engine);
      final before = depth();
      engine.seekCalls.clear();
      await tester.tapAt(tester.getCenter(_byId(SemanticsIds.deckSeek)));
      await tester.pumpAndSettle();
      expect(engine.seekCalls, isNotEmpty, reason: 'the track keeps its tap');
      expect(depth(), before);
    });

    // A swipe up over a track or the blank band is a scroll or a scrub, not
    // a way in; over what is playing it is.
    final scrolls = <String, Offset Function(WidgetTester)>{
      'the blank band beside the transport': blanks['beside the transport']!,
      'the seek track': (tester) =>
          tester.getCenter(_byId(SemanticsIds.deckSeek)),
      'the volume slider': (tester) =>
          tester.getCenter(_byId(SemanticsIds.deckVolume)),
    };

    Future<(FakeEngine, int Function())> pumpWideLevel(
      WidgetTester tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final (_, depth) = await pumpWide(
        tester,
        repo: repo,
        engine: engine,
        container: playbackContainer(
          repo: repo,
          engine: engine,
          extra: [localVolumeAvailableProvider.overrideWithValue(true)],
        ),
      );
      return (engine, depth);
    }

    for (final MapEntry(key: name, value: spot) in scrolls.entries) {
      testWidgets('a wide bar stays shut to a touch fling up over $name', (
        tester,
      ) async {
        final (_, depth) = await pumpWideLevel(tester);
        final before = depth();
        await tester.flingFrom(spot(tester), const Offset(0, -80), 1000);
        await tester.pumpAndSettle();
        expect(depth(), before);
      });

      testWidgets('a wide bar stays shut to a trackpad swipe up over $name', (
        tester,
      ) async {
        final (_, depth) = await pumpWideLevel(tester);
        final before = depth();
        await tester.trackpadFlingFrom(
          spot(tester),
          const Offset(0, -80),
          1000,
        );
        await tester.pumpAndSettle();
        expect(depth(), before);
      });
    }

    testWidgets('a wide bar seeks from a touch drag that starts steeply up', (
      tester,
    ) async {
      final (engine, depth) = await pumpWideLevel(tester);
      final before = depth();
      final track = tester.getCenter(_byId(SemanticsIds.deckSeek));
      engine.seekCalls.clear();
      await tester.tapAt(track);
      await tester.pump(const Duration(milliseconds: 500));
      final middle = engine.seekCalls.last;

      engine.seekCalls.clear();
      final finger = await tester.startGesture(track);
      var at = Duration.zero;
      Future<void> move(Offset by) async {
        at += const Duration(milliseconds: 16);
        await finger.moveBy(by, timeStamp: at);
        await tester.pump(const Duration(milliseconds: 16));
      }

      await move(const Offset(4, -24));
      for (var i = 0; i < 12; i++) {
        await move(const Offset(8, 0));
      }
      await finger.up();
      await tester.pumpAndSettle();
      expect(depth(), before, reason: 'the player stayed shut');
      expect(engine.seekCalls, hasLength(1));
      expect(
        engine.seekCalls.single,
        greaterThan(middle),
        reason: 'the track followed the finger past the middle',
      );
    });

    testWidgets('a wide bar opens on a trackpad swipe up over what is playing, '
        'and not on a mouse drag', (tester) async {
      final (_, depth) = await pumpWideLevel(tester);
      final before = depth();
      Offset title() =>
          tester.getCenter(inBar(find.text('Prancing Pony Blues')).first);

      await tester.flingFrom(
        title(),
        const Offset(0, -80),
        1000,
        deviceKind: PointerDeviceKind.mouse,
      );
      await tester.pumpAndSettle();
      expect(depth(), before, reason: 'a mouse swipes nothing');

      await tester.trackpadFlingFrom(title(), const Offset(0, -80), 1000);
      await tester.pumpAndSettle();
      expect(depth(), before + 1);
    });

    testWidgets('a wide bar opens on a touch fling up over what is playing', (
      tester,
    ) async {
      final (_, depth) = await pumpWideLevel(tester);
      final before = depth();
      await tester.flingFrom(
        tester.getCenter(inBar(find.text('Prancing Pony Blues')).first),
        const Offset(0, -80),
        1000,
      );
      await tester.pumpAndSettle();
      expect(depth(), before + 1);
    });

    testWidgets('a track with no length opens nothing', (tester) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: FakeEngine(),
        routed: true,
      );
      harness.container
          .read(remoteSessionProvider.notifier)
          .adopt(
            PlaybackSessionInfo(
              id: 'ps-kitchen',
              endpointId: 'pe-kitchen',
              endpointName: 'Kitchen speaker',
              mine: true,
              authority: 'remote',
              playing: false,
              index: 0,
              positionMs: 0,
              positionAt: DateTime.now().toUtc(),
              rate: 1,
              queueVersion: 1,
              entries: const [
                PlaybackSessionEntry(pid: 'tr-Z', title: 'Somewhere Else'),
              ],
            ),
          );
      await tester.pumpAndSettle();
      expect(find.text('Somewhere Else'), findsOneWidget);

      final router = GoRouter.of(tester.element(find.byType(DeckBar)));
      final before = router.routerDelegate.currentConfiguration.matches.length;
      await tester.tapAt(tester.getCenter(_byId(SemanticsIds.deckSeek)));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 500));
      expect(
        router.routerDelegate.currentConfiguration.matches,
        hasLength(before),
        reason: 'a greyed track is not a way in',
      );
    });

    testWidgets('a greyed control over a station opens nothing', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final station = RadioStation(
        pid: 'ra-1',
        name: 'Coastal FM',
        streamUrl: 'https://radio.example/stream',
        createdAt: DateTime.utc(2026, 7, 1),
      );
      repo.radioStationsByPid[station.pid] = station;
      final engine = FakeEngine();
      final (harness, depth) = await pumpWide(
        tester,
        repo: repo,
        engine: engine,
        container: appContainer(repo: repo, engine: engine),
      );
      await harness.container
          .read(radioPlaybackProvider.notifier)
          .play(station);
      await tester.pumpAndSettle();
      expect(find.text('Coastal FM'), findsOneWidget);

      final before = depth();
      await tester.tap(_byId(SemanticsIds.deckShuffle));
      // Not settled: a station's player face never stops moving.
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 500));
      expect(depth(), before, reason: 'a dead control is not a way in');
    });

    testWidgets('a compact bar still skips on a horizontal fling', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-A'), testItem('tr-B')]);
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: FakeEngine(),
        size: const Size(500, 900),
        routed: true,
      );
      harness.play([testItem('tr-A'), testItem('tr-B', title: 'Second')]);
      await tester.pumpAndSettle();

      await tester.fling(
        find.text('Prancing Pony Blues').first,
        const Offset(-200, 0),
        1000,
      );
      await tester.pumpAndSettle();
      expect(harness.container.read(queueControllerProvider).currentIndex, 1);
    });
  });

  group('the item menu', () {
    testWidgets('outlives the bar that opened it', (tester) async {
      // A sheet outlives the surface that opened it, and this one is
      // opened from a bar that comes and goes on its own: a routed
      // Connect command clearing the queue replaces it while the menu is
      // still up. Reaching back through the bar's own context then lands
      // on an element no longer in the tree.
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: engine,
        routed: true,
      );
      harness.play([testItem('tr-A')]);
      await tester.pumpAndSettle();

      await tester.tap(find.bySemanticsLabel('More'));
      await tester.pumpAndSettle();
      expect(find.text('Add to playlist'), findsOneWidget);

      harness.container.read(queueControllerProvider.notifier).clear();
      await tester.pumpAndSettle();
      expect(find.byType(DeckBar), findsNothing, reason: 'the bar is gone');

      await tester.tap(find.text('Add to playlist'));
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(find.byType(AddToPlaylistSheet), findsOneWidget);
      await tester.pump(const Duration(seconds: 1));
    });

    testWidgets('the overflow offers Details and Go to album', (tester) async {
      final repo = FakeRepository(items: [_onAlbum]);
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: FakeEngine(),
        routed: true,
      );
      harness.play([_onAlbum]);
      await tester.pumpAndSettle();
      final router = GoRouter.of(tester.element(find.byType(DeckBar)));
      await tester.tap(_byId(SemanticsIds.deckMore));
      await tester.pumpAndSettle();

      expect(_byId(SemanticsIds.itemMenuDetails), findsOneWidget);
      expect(_byId(SemanticsIds.itemMenuGoArtist), findsOneWidget);
      // The bar's own rows beside them, a track's share link among them:
      // the album's is another row.
      for (final row in <String>[
        'Add to playlist',
        'Share link',
        'Open the player',
      ]) {
        expect(find.text(row), findsOneWidget, reason: row);
      }
      await tester.tap(_byId(SemanticsIds.itemMenuGoAlbum));
      await tester.pumpAndSettle();
      expect(router.topLocation, _albumPage);
    });

    testWidgets("an episode's offers its own page and its show, and shares "
        'from where it stands', (tester) async {
      final episode = testEpisode('ep-A', showPid: 'pc-1');
      final repo = FakeRepository(items: [episode]);
      final engine = FakeEngine();
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: engine,
        routed: true,
      );
      harness.play([episode]);
      await tester.pumpAndSettle();
      engine.advance(const Duration(seconds: 90));
      await tester.pump();
      final router = GoRouter.of(tester.element(find.byType(DeckBar)));
      await tester.tap(_byId(SemanticsIds.deckMore));
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.itemMenuOpenEpisode), findsOneWidget);
      expect(find.text('Share link'), findsOneWidget);
      await tester.tap(find.text('Share link'));
      await tester.pumpAndSettle();
      expect(find.text('Start at 1:30'), findsOneWidget);
      Navigator.of(tester.element(find.text('Start at 1:30'))).pop();
      await tester.pumpAndSettle();

      await tester.tap(_byId(SemanticsIds.deckMore));
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.itemMenuGoShow));
      await tester.pumpAndSettle();
      expect(router.topLocation, WaxRoute.show('pc-1'));
    });

    testWidgets('a compact bar raises the item menu on right-click and hold', (
      tester,
    ) async {
      final repo = FakeRepository(items: [_onAlbum]);
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: FakeEngine(),
        size: const Size(500, 900),
        routed: true,
      );
      harness.play([_onAlbum]);
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.deckTitle), findsNothing);
      expect(_byId(SemanticsIds.deckSubtitle), findsNothing);

      final sheet = _byId(SemanticsIds.itemMenuSheet('tr-A'));
      await tester.longPress(find.text('So What'));
      await tester.pumpAndSettle();
      expect(sheet, findsOneWidget);
      Navigator.of(tester.element(sheet)).pop();
      await tester.pumpAndSettle();
      await rightClick(tester, find.text('So What'));
      expect(sheet, findsOneWidget);
    });
  });

  group('what is playing leads', () {
    /// Plays [item] on a routed wide bar, and answers the router.
    Future<GoRouter> playing(
      WidgetTester tester,
      ItemSummary item, {
      Size size = const Size(1400, 900),
      FakeRepository? repo,
      String? at,
    }) async {
      final harness = await _pumpDeck(
        tester,
        repo: repo ?? FakeRepository(items: [item]),
        engine: FakeEngine(),
        size: size,
        routed: true,
        at: at,
      );
      harness.play([item]);
      await tester.pumpAndSettle();
      return GoRouter.of(tester.element(find.byType(DeckBar)));
    }

    testWidgets("a wide bar's title opens the album", (tester) async {
      final router = await playing(tester, _onAlbum);
      final page = router.topLocation;
      expect(await _press(tester, router, 'So What'), _albumPage);

      // Pushed over the page that was there, which back returns to.
      router.pop();
      await tester.pumpAndSettle();
      expect(router.topLocation, page);
    });

    testWidgets('the artist line opens the artist', (tester) async {
      final router = await playing(tester, _onAlbum);
      expect(await _press(tester, router, 'Miles Davis'), _artistPage);
    });

    testWidgets('a track with no album keeps the title as a way into the '
        'player', (tester) async {
      const single = ItemSummary(
        pid: 'tr-V',
        mediaType: MediaType.music,
        title: 'Live at the Quay',
        artist: 'Miles Davis',
        artistPid: 'ar-1',
        durationMs: 200000,
      );
      final router = await playing(tester, single);
      expect(_byId(SemanticsIds.deckTitle), findsNothing);
      expect(
        await _press(tester, router, 'Live at the Quay'),
        WaxRoute.nowPlaying,
      );
      router.pop();
      await tester.pumpAndSettle();
      expect(await _press(tester, router, 'Miles Davis'), _artistPage);
    });

    final book = bookItemSummary(testBook('bk-A', authorPid: 'ar-2'));
    final bare = ItemSummary(
      pid: 'ep-B',
      mediaType: MediaType.podcast,
      title: 'Pipeweed Economics',
      artist: 'Barliman Butterbur',
      durationMs: 214000,
    );
    for (final (kind, item, title, line)
        in <(String, ItemSummary, String, String)>[
          (
            'an episode',
            testEpisode('ep-A', showPid: 'pc-1'),
            WaxRoute.showEpisode('pc-1', 'ep-A'),
            WaxRoute.show('pc-1'),
          ),
          (
            'an episode whose show nobody named',
            bare,
            WaxRoute.episode('ep-B'),
            WaxRoute.nowPlaying,
          ),
          (
            'a book',
            book,
            WaxRoute.book('bk-A'),
            WaxRoute.bookBucket(BookDimension.authors, 'ar-2'),
          ),
        ]) {
      testWidgets('each kind links where it should: $kind', (tester) async {
        final repo = FakeRepository(items: [item])
          ..books['bk-A'] = testBook('bk-A', authorPid: 'ar-2');
        final router = await playing(tester, item, repo: repo);
        expect(await _press(tester, router, item.title), title);
        router.pop();
        await tester.pumpAndSettle();
        expect(await _press(tester, router, item.artist!), line);
      });
    }

    testWidgets('each kind links where it should: a station nowhere', (
      tester,
    ) async {
      final station = RadioStation(
        pid: 'ra-1',
        name: 'Coastal FM',
        streamUrl: 'https://radio.example/stream',
        createdAt: DateTime.utc(2026, 7, 1),
      );
      final repo = FakeRepository()..radioStationsByPid['ra-1'] = station;
      final harness = await _pumpDeck(
        tester,
        repo: repo,
        engine: FakeEngine(),
        routed: true,
      );
      await harness.container
          .read(radioPlaybackProvider.notifier)
          .play(station);
      await tester.pumpAndSettle();
      final router = GoRouter.of(tester.element(find.byType(DeckBar)));
      expect(_byId(SemanticsIds.deckTitle), findsNothing);
      expect(_byId(SemanticsIds.deckSubtitle), findsNothing);
      // A station's face never settles.
      await tester.tap(find.text('Coastal FM'));
      await tester.pump();
      expect(router.topLocation, WaxRoute.nowPlaying);
    });

    testWidgets('a link to the page on screen pushes nothing', (tester) async {
      final router = await playing(tester, _onAlbum, at: _albumPage);
      final depth = router.routerDelegate.currentConfiguration.matches.length;
      expect(await _press(tester, router, 'So What'), _albumPage);
      expect(
        router.routerDelegate.currentConfiguration.matches,
        hasLength(depth),
      );

      // And the menu draws no door to it.
      await tester.tap(_byId(SemanticsIds.deckMore));
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.itemMenuGoArtist), findsOneWidget);
      expect(_byId(SemanticsIds.itemMenuGoAlbum), findsNothing);
    });

    testWidgets('a door from the queue to the page beneath it only closes the '
        'queue', (tester) async {
      final router = await playing(
        tester,
        _onAlbum,
        size: const Size(500, 900),
        at: _albumPage,
      );
      final depth = router.routerDelegate.currentConfiguration.matches.length;
      unawaited(router.push<void>(WaxRoute.queue));
      await tester.pumpAndSettle();
      expect(router.topLocation, WaxRoute.queue);

      await rightClick(tester, find.text('So What').last);
      await tester.tap(_byId(SemanticsIds.itemMenuGoAlbum));
      await tester.pumpAndSettle();
      expect(router.topLocation, _albumPage);
      expect(
        router.routerDelegate.currentConfiguration.matches,
        hasLength(depth),
      );
    });

    testWidgets('a remote bar links the resolved entry', (tester) async {
      final harness = await _pumpDeck(
        tester,
        repo: FakeRepository(items: [_onAlbum]),
        engine: FakeEngine(),
        routed: true,
      );
      final remote = harness.container.read(remoteSessionProvider.notifier);
      remote.adopt(
        _onKitchen(
          const PlaybackSessionEntry(
            pid: 'tr-A',
            title: 'So What',
            artist: 'Miles Davis',
          ),
        ),
      );
      await tester.pumpAndSettle();
      final router = GoRouter.of(tester.element(find.byType(DeckBar)));
      await tester.tap(_byId(SemanticsIds.deckMore));
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.itemMenuDetails), findsOneWidget);
      expect(find.text('Add to playlist'), findsOneWidget);
      await tester.tap(_byId(SemanticsIds.itemMenuGoArtist));
      await tester.pumpAndSettle();
      expect(router.topLocation, _artistPage);
      router.pop();
      await tester.pumpAndSettle();
      expect(await _press(tester, router, 'So What'), _albumPage);
    });

    testWidgets('a remote entry this account cannot read stays text', (
      tester,
    ) async {
      final harness = await _pumpDeck(
        tester,
        repo: FakeRepository(),
        engine: FakeEngine(),
        routed: true,
      );
      harness.container
          .read(remoteSessionProvider.notifier)
          .adopt(
            _onKitchen(
              const PlaybackSessionEntry(pid: 'tr-gone', title: 'So What'),
            ),
          );
      await tester.pumpAndSettle();
      expect(find.text('So What'), findsOneWidget);
      expect(_byId(SemanticsIds.deckTitle), findsNothing);
      expect(_byId(SemanticsIds.deckMore), findsNothing);
    });

    for (final (pid, kind, title, line) in <(String, String, String, String)>[
      ('tr-A', 'music', _albumPage, _artistPage),
      (
        'bk-A',
        'audiobook',
        WaxRoute.book('bk-A'),
        WaxRoute.bookBucket(BookDimension.authors, 'ar-1'),
      ),
    ]) {
      testWidgets('a queue restored from disk keeps its '
          '${kind == 'music' ? 'album' : 'author'} link', (tester) async {
        final db = inMemoryMirrorDatabase();
        addTearDown(db.close);
        await db
            .into(db.mirrorItems)
            .insert(
              MirrorItemsCompanion.insert(
                pid: pid,
                ulid: 'A',
                mediaType: kind,
                title: 'So What',
                artist: const Value('Miles Davis'),
                artistPid: const Value('ar-1'),
                albumPid: Value(kind == 'music' ? 'al-1' : null),
                durationMs: 545000,
                sortKey: 'so what',
              ),
            );
        // The server is away: the item's own read fails, and so does the
        // start.
        final repo = FakeRepository()
          ..playInfoError = const WaxDeckApiException(
            code: 'transport',
            message: 'network unreachable',
          );
        final engine = FakeEngine();
        final downloads = FakeDownloads();
        addTearDown(downloads.dispose);
        final printed = await captureDebugPrints(() async {
          await _pumpDeck(
            tester,
            repo: repo,
            engine: engine,
            routed: true,
            container: appContainer(
              repo: repo,
              engine: engine,
              mirror: db,
              downloads: downloads,
              extra: [
                queueStoreProvider.overrideWithValue(
                  RecordingQueueStore()
                    ..saved = StoredQueue(
                      entries: [
                        StoredQueueEntry(
                          queueId: 'q0',
                          pid: pid,
                          sourceRank: 0,
                        ),
                      ],
                      currentIndex: 0,
                      shuffled: false,
                      repeat: 'off',
                      sourceKind: 'album',
                      sourceLabel: 'Kind of Blue',
                      nextQueueId: 1,
                      updatedAt: DateTime.utc(2026, 7, 26),
                    ),
                ),
              ],
            ),
          );
          await tester.tap(find.bySemanticsLabel('Resume'));
          await tester.pumpAndSettle();
        });
        expect(printed, isNotEmpty);
        final over = GoRouter.of(tester.element(find.byType(DeckBar)));
        expect(await _press(tester, over, 'So What'), title);
        over.pop();
        await tester.pumpAndSettle();
        expect(await _press(tester, over, 'Miles Davis'), line);
      });
    }
  });

  group('the launch offer', () {
    testWidgets('names the queue it found and Resume plays it', (tester) async {
      final repo = FakeRepository(items: [testItem('tr-A'), testItem('tr-B')]);
      final engine = FakeEngine();
      final store = RecordingQueueStore()..saved = _storedAlbum();
      final container = appContainer(
        repo: repo,
        engine: engine,
        extra: [queueStoreProvider.overrideWithValue(store)],
      );
      await _pumpDeck(tester, repo: repo, engine: engine, container: container);

      expect(find.byType(DeckBarOffer), findsOneWidget);
      expect(find.text('2 queued items'), findsOneWidget);
      expect(
        tester
            .widget<Semantics>(_byId(SemanticsIds.deckOffer))
            .properties
            .label,
        'Pick up where you left off, 2 queued items',
      );

      await tester.tap(find.bySemanticsLabel('Resume'));
      await tester.pumpAndSettle();

      final queue = container.read(queueControllerProvider);
      expect(queue.length, 2);
      expect(queue.currentPid, 'tr-A');
      // The control says Resume, under "Pick up where you left off", with
      // a play glyph: the tap is a press of play, and the gesture a
      // browser needs to allow one.
      expect(engine.playing, isTrue);
      expect(find.byType(DeckBarOffer), findsNothing);
      expect(find.byType(DeckBar), findsOneWidget);
    });

    testWidgets('can be turned down, and is forgotten when it is', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-A')]);
      final engine = FakeEngine();
      final store = RecordingQueueStore()..saved = _storedAlbum();
      final container = appContainer(
        repo: repo,
        engine: engine,
        extra: [queueStoreProvider.overrideWithValue(store)],
      );
      await _pumpDeck(tester, repo: repo, engine: engine, container: container);

      await tester.tap(find.bySemanticsLabel('Not now'));
      await tester.pumpAndSettle();

      expect(find.byType(DeckBarOffer), findsNothing);
      expect(store.saved, isNull, reason: 'a declined offer does not return');
    });
  });

  group('the queue panel', () {
    testWidgets('lists what is next, jumps into it, and drops rows', (
      tester,
    ) async {
      final repo = FakeRepository(
        items: [testItem('tr-A'), testItem('tr-B'), testItem('tr-C')],
      );
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      harness.play([
        testItem('tr-A', title: 'First'),
        testItem('tr-B', title: 'Second'),
        testItem('tr-C', title: 'Third'),
      ], source: _album);
      await tester.pumpAndSettle();

      await tester.tap(find.bySemanticsLabel('Queue'));
      await tester.pumpAndSettle();
      expect(
        harness.container.read(sidePanelProvider),
        WaxPanel.queue,
        reason: 'the bar opens the panel it names',
      );

      await pumpApp(
        tester,
        _reducedMotion(const Scaffold(body: QueuePanel())),
        container: harness.container,
        routed: false,
      );

      expect(find.text('Playing from Kind of Blue'), findsOneWidget);
      expect(find.text('First'), findsOneWidget);
      expect(find.text('Second'), findsOneWidget);

      await tester.tap(find.text('Third'));
      await tester.pumpAndSettle();
      expect(
        harness.container.read(queueControllerProvider).currentPid,
        'tr-C',
      );

      await tester.tap(find.bySemanticsLabel('Clear queue'));
      await tester.pumpAndSettle();
      expect(harness.container.read(queueControllerProvider).isEmpty, isTrue);
      expect(find.text('Nothing queued'), findsOneWidget);
      await tester.pump(const Duration(milliseconds: 500));
    });

    testWidgets('removes the row it is asked to, not the one beside it', (
      tester,
    ) async {
      // The panel renders the tail of the queue, so a row's own index in
      // that view is not the index the controller's verbs take.
      final repo = FakeRepository(
        items: [testItem('tr-A'), testItem('tr-B'), testItem('tr-C')],
      );
      final engine = FakeEngine();
      final harness = await _pumpDeck(tester, repo: repo, engine: engine);
      harness.play([
        testItem('tr-A', title: 'First'),
        testItem('tr-B', title: 'Second'),
        testItem('tr-C', title: 'Third'),
      ], source: _album);
      await tester.pumpAndSettle();

      await pumpApp(
        tester,
        _reducedMotion(const Scaffold(body: QueuePanel())),
        container: harness.container,
        routed: false,
      );

      await tester.tap(find.bySemanticsLabel('Remove from queue').last);
      await tester.pumpAndSettle();

      expect(harness.container.read(queueControllerProvider).pids, <String>[
        'tr-A',
        'tr-B',
      ]);
    });
  });
}
