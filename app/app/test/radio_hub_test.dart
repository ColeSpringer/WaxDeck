import 'dart:async';

import 'package:flutter/gestures.dart' show PointerDeviceKind, kSecondaryButton;

import 'package:flutter_riverpod/flutter_riverpod.dart';
// Override lives here rather than in the root library.
import 'package:flutter_riverpod/misc.dart' show Override;
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/player/output_volume.dart';
import 'package:waxdeck/src/radio/radio_controller.dart';
import 'package:waxdeck/src/radio/radio_screen.dart';
import 'package:waxdeck/src/search/search_controller.dart';
import 'package:waxdeck/src/search/search_screen.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/sheet_note.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'left_page.dart';
import 'app_host.dart';
import 'disclosure_glyph.dart';
import 'fakes.dart';
import 'secondary_click.dart';
import 'wax_finders.dart';
import 'bundled_type.dart';
import 'dialog_surface.dart';
import 'scroll_lane.dart';

RadioStation _station(
  String pid, {
  required String name,
  String? logoUrl,
  String? homepageUrl,
}) => RadioStation(
  pid: pid,
  name: name,
  streamUrl: 'https://stream.example/$pid',
  logoUrl: logoUrl,
  homepageUrl: homepageUrl,
  createdAt: DateTime.utc(2026, 7, 1),
);

FakeRepository _repo() {
  // Signed in, because the preference document the dial reads is only
  // fetched for an authenticated session - which is the point of moving
  // favourites onto the account.
  final repo = FakeRepository(
    items: <ItemSummary>[],
    sessionState: const SessionState(
      authenticated: true,
      user: WaxDeckUser(
        id: 'us-1',
        username: 'admin',
        roles: <String>['admin'],
      ),
    ),
  );
  for (final station in <RadioStation>[
    _station('rs-1', name: 'Coastal FM', logoUrl: 'https://coastal/logo.png'),
    _station('rs-2', name: 'Deck Radio'),
    _station('rs-3', name: 'Night Jazz', homepageUrl: 'https://jazz.example'),
  ]) {
    repo.radioStationsByPid[station.pid] = station;
  }
  return repo;
}

ProviderContainer _container(
  FakeRepository repo, {
  FakeEngine? engine,
  FakeArtworkStore? artwork,
  List<Override> extra = const <Override>[],

  /// Turns off the container's retry, so a failure holds still. A
  /// provider with its own retry setting keeps it: that wins over the
  /// container's.
  bool retryFailures = true,
}) => appContainer(
  repo: repo,
  engine: engine,
  artwork: artwork,
  settings: MemoryClientSettingsStore(),
  extra: extra,
  retry: retryFailures ? ProviderContainer.defaultRetry : (_, _) => null,
);

/// Opens a station tile's overflow the way a person does.
///
/// The tile has no button of its own any more: the card draws one chip
/// row in its corner - the pin, and its own overflow on hover - so the
/// menu is reached by the card's gesture, as it is on every other card
/// in the app.
Future<void> _openStationMenu(WidgetTester tester, String pid) async {
  await tester.longPress(_byId(SemanticsIds.radio(pid)));
  await tester.pumpAndSettle();
}

/// A repository whose account has [pids] pinned, and which is signed in -
/// the prefs document is only fetched for an authenticated session.
FakeRepository _repoWithFavorites(List<String> pids) {
  final repo = _repo();
  repo.prefs = Prefs(radioFavorites: pids);
  return repo;
}

/// The window's own metrics with animations off.
///
/// A station tile drawn as playing carries the playing bars, which
/// repeat forever - that is the point of them and the end of
/// `pumpAndSettle`.
/// Replacing the whole [MediaQueryData] instead would wipe the size the
/// size class reads, and every grid would draw one column.
Widget _reducedMotion(Widget child) => Builder(
  builder: (context) => MediaQuery(
    data: MediaQuery.of(context).copyWith(disableAnimations: true),
    child: child,
  ),
);

Future<void> _pumpHub(
  WidgetTester tester,
  ProviderContainer container, {
  Size size = const Size(1200, 900),
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await pumpApp(
    tester,
    _reducedMotion(const RadioScreen()),
    container: container,
  );
}

Finder _byId(String id) => find.bySemanticsIdentifier(id);

void main() {
  testWidgets('a dead station taken off the list takes what was said of it '
      'with it', (tester) async {
    tester.view.physicalSize = const Size(1200, 900);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = _repo();
    final container = _container(
      repo,
      engine: FakeEngine()..failNextLoad = true,
    );
    await mountApp(tester, const RadioScreen(), container: container);
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.radio('rs-2')));
    await tester.pumpAndSettle();
    expect(bellWords(container), ['Could not tune Deck Radio']);
    for (final pid in const ['rs-2', 'rs-1']) {
      keepProblems(container, ShellChannel.radio, [
        'stop:$pid',
        'pin:$pid',
        'scrobble:$pid',
        'remove:$pid',
        pid,
      ]);
    }

    await _openStationMenu(tester, 'rs-2');
    await tester.tap(_byId(SemanticsIds.radioDelete('rs-2')));
    await tester.pumpAndSettle();
    expect(repo.radioStationsByPid.keys, isNot(contains('rs-2')));
    expect(bellWords(container), hasLength(5));
    expect(bellWords(container), everyElement(endsWith('rs-1')));
  });

  testWidgets('the grid lists every station and the dial only the pinned', (
    tester,
  ) async {
    final repo = _repoWithFavorites(<String>['rs-1', 'rs-2', 'rs-3']);
    repo.radioStationsByPid['rs-4'] = _station('rs-4', name: 'Harbour AM');
    final container = _container(repo);
    await _pumpHub(tester, container);

    // Every station is a row in the grid, which is the primary surface and
    // the one carrying the semantics.
    expect(find.text('Coastal FM'), findsWidgets);
    expect(find.text('Deck Radio'), findsWidgets);
    expect(find.text('Night Jazz'), findsWidgets);
    expect(find.text('Harbour AM'), findsOneWidget);

    // The dial holds the pinned three and not the fourth.
    expect(_byId(SemanticsIds.radioDial), findsOneWidget);
    expect(container.read(radioDialProvider).map((s) => s.pid), [
      'rs-1',
      'rs-2',
      'rs-3',
    ]);

    // The logo band is decoration: the grid below has a row per station, so
    // twelve circular logos in the traversal order buy nothing and cost the
    // way out of them. The one tune control is not excluded, because it is
    // one control rather than twelve.
    expect(_byId(SemanticsIds.radioTune), findsOneWidget);
  });

  testWidgets('fewer pins than a dial needs draw as rows', (tester) async {
    final container = _container(_repoWithFavorites(<String>['rs-2', 'rs-3']));
    await _pumpHub(tester, container);

    // Two pins is not a dial: the ticks would sweep a width nothing
    // occupies and the needle would point through it.
    expect(_byId(SemanticsIds.radioDial), findsNothing);
    expect(_byId(SemanticsIds.radioTune), findsNothing);
    expect(find.text('Pinned'), findsOneWidget);
    expect(_byId(SemanticsIds.radioPinned('rs-2')), findsOneWidget);
    expect(_byId(SemanticsIds.radioPinned('rs-3')), findsOneWidget);
    // A row is a shortcut over the grid, never a second copy of it: the
    // unpinned station has no row of its own up here.
    expect(_byId(SemanticsIds.radioPinned('rs-1')), findsNothing);
  });

  testWidgets('a pinned row tunes the station it names', (tester) async {
    final container = _container(_repoWithFavorites(<String>['rs-2']));
    await _pumpHub(tester, container);

    await tester.tap(_byId(SemanticsIds.radioPinned('rs-2')));
    await tester.pumpAndSettle();

    expect(container.read(radioPlaybackProvider).station?.pid, 'rs-2');

    // A tuned station polls its title on a timer of its own.
    await container.read(radioPlaybackProvider.notifier).stop();
    await tester.pumpAndSettle();
  });

  testWidgets('a station logo is asked for through the proxy, never the '
      'station host', (tester) async {
    final repo = _repo();
    final artwork = FakeArtworkStore();
    await _pumpHub(tester, _container(repo, artwork: artwork));

    final cards = tester.widgetList<MediaCard>(find.byType(MediaCard)).toList();
    final coastal = cards.firstWhere((c) => c.data.title == 'Coastal FM');
    // Asked for at all, and asked for through the proxy: the station's own
    // URL is what an edit form shows and what the server fetches from, and
    // drawing it directly fails browser CORS, is mixed content on an https
    // page, and hands the listener's IP to a stranger's host.
    expect(coastal.data.artwork, isNotNull);
    expect(
      artwork.requested,
      contains(repo.radioLogoUrlFor('rs-1')),
      reason: 'the logo is fetched from this origin, not from the station',
    );
    expect(
      artwork.requested.any((url) => url.startsWith('https://coastal')),
      isFalse,
    );

    // A station whose row names no logo is asked for too, and that is the
    // bug this closes rather than a regression. It used to ask for
    // nothing, on the reasoning that the row already knew there was
    // nothing to get - but that is every By-URL station and every
    // directory entry whose favicon was blank, SVG, or dead, and they all
    // drew a monogram forever. The server now goes looking for one, so a
    // blank logoUrl no longer means there is nothing to fetch. A genuine
    // miss is still the 404 the monogram covers, cached server-side.
    final deck = cards.firstWhere((c) => c.data.title == 'Deck Radio');
    expect(deck.data.artwork, isNotNull);
    expect(artwork.requested, contains(repo.radioLogoUrlFor('rs-2')));
  });

  testWidgets('pinning puts a station on the dial and unpinning takes it '
      'off', (tester) async {
    final repo = _repo();
    final container = _container(repo);
    await _pumpHub(tester, container);

    expect(container.read(radioDialProvider), isEmpty);
    expect(_byId(SemanticsIds.radioPinned('rs-1')), findsNothing);

    await tester.tap(_byId(SemanticsIds.radioFavorite('rs-1')));
    await tester.pumpAndSettle();
    expect(container.read(radioDialProvider).map((s) => s.pid), ['rs-1']);
    expect(_byId(SemanticsIds.radioPinned('rs-1')), findsOneWidget);
    // Per account, so the pin is on the phone too and signing out takes it
    // with the account rather than leaving it on a shared machine.
    expect(repo.prefs.radioFavorites, ['rs-1']);

    await tester.tap(_byId(SemanticsIds.radioFavorite('rs-1')));
    await tester.pumpAndSettle();
    expect(container.read(radioDialProvider), isEmpty);
    expect(_byId(SemanticsIds.radioPinned('rs-1')), findsNothing);
    // An empty list is a value, not a "keep": copyWith treats only null
    // that way, so the last unpin carries through.
    expect(repo.prefs.radioFavorites, isEmpty);
  });

  // The dial's cap is a display bound. Presenting the stored list through
  // it and writing that back deletes another client's thirteenth pin.
  testWidgets('a stored list longer than the dial survives a write', (
    tester,
  ) async {
    final beyond = <String>[
      for (var i = 0; i < RadioFavorites.limit + 3; i++) 'rs-far-$i',
      'rs-1',
    ];
    final repo = _repoWithFavorites(beyond);
    final container = _container(repo);
    await _pumpHub(tester, container);

    // Held whole, drawn capped.
    expect(
      container.read(radioFavoritesProvider).length,
      beyond.length,
      reason: 'the stored list is held whole',
    );
    expect(
      container.read(radioDialProvider).length,
      lessThanOrEqualTo(RadioFavorites.limit),
    );

    // Unpinning one writes the rest back, all of them.
    await tester.tap(_byId(SemanticsIds.radioFavorite('rs-1')));
    await tester.pumpAndSettle();
    expect(repo.prefs.radioFavorites, beyond.sublist(0, beyond.length - 1));
  });

  testWidgets('a pin past the dial says so rather than vanishing', (
    tester,
  ) async {
    final full = <String>[
      for (var i = 0; i < RadioFavorites.limit; i++) 'rs-far-$i',
    ];
    final repo = _repoWithFavorites(full);
    await _pumpHub(tester, _container(repo));

    await tester.tap(_byId(SemanticsIds.radioFavorite('rs-1')));
    await tester.pumpAndSettle();

    // Said, and not written: a silent drop is a tap that reports success
    // and does nothing.
    expect(
      shellMessageText(raisedMessage(tester)),
      contains('Unpin one to make room'),
    );
    expect(repo.prefs.radioFavorites, full);
  });

  testWidgets('a refused pin springs back and says why', (tester) async {
    final repo = _repo()
      ..putPrefsError = const WaxDeckApiException(
        code: 'invalid-request',
        message: 'not a station pid',
      );
    final container = _container(repo);
    await _pumpHub(tester, container);

    await tester.tap(_byId(SemanticsIds.radioFavorite('rs-1')));
    await tester.pumpAndSettle();

    // The star goes back, and says why - worded from the code, since a
    // pid is this client's doing rather than something anybody typed.
    expect(container.read(radioFavoritesProvider), isEmpty);
    expect(
      shellMessageText(raisedMessage(tester)),
      'That request was not something the server could act on.',
    );
  });

  // PUT replaces the whole document and the server takes the last writer,
  // so two pins in flight would each build from the same loaded value.
  testWidgets('pins tapped in a run all reach the document', (tester) async {
    final repo = _repo();
    await _pumpHub(tester, _container(repo));

    await tester.tap(_byId(SemanticsIds.radioFavorite('rs-1')));
    await tester.tap(_byId(SemanticsIds.radioFavorite('rs-2')));
    await tester.tap(_byId(SemanticsIds.radioFavorite('rs-3')));
    await tester.pumpAndSettle();

    expect(repo.prefs.radioFavorites, ['rs-1', 'rs-2', 'rs-3']);
  });

  testWidgets('tuning a station in plays it, and tapping it again stops', (
    tester,
  ) async {
    final engine = FakeEngine();
    final container = _container(_repo(), engine: engine);
    await _pumpHub(tester, container);

    await tester.tap(_byId(SemanticsIds.radio('rs-1')));
    await tester.pumpAndSettle();
    expect(engine.playing, isTrue);
    expect(container.read(radioPlaybackProvider).station?.pid, 'rs-1');

    await tester.tap(_byId(SemanticsIds.radio('rs-1')));
    await tester.pumpAndSettle();
    expect(container.read(radioPlaybackProvider).station, isNull);
  });

  testWidgets('tuning to a station that will not open stops the one that was', (
    tester,
  ) async {
    // The reported bug: with the second station down, the hub and the bar
    // both moved onto it while the first one kept playing. Two faults met
    // there - a stream that will not open throws from the engine rather
    // than as an API error, which the catch did not cover, and nothing
    // released the engine on the way in, so the old stream stayed up.
    final engine = FakeEngine();
    final container = _container(_repo(), engine: engine);
    await _pumpHub(tester, container);

    await tester.tap(_byId(SemanticsIds.radio('rs-1')));
    await tester.pumpAndSettle();
    expect(engine.playing, isTrue);
    expect(engine.loadedUrl, contains('rs-1'));

    engine.failNextLoad = true;
    await tester.tap(_byId(SemanticsIds.radio('rs-2')));
    await tester.pumpAndSettle();

    // Nothing is on: the station that was playing was let go as the dial
    // turned, and the one that would not open never started.
    expect(engine.playing, isFalse);
    expect(
      container.read(radioPlaybackProvider).station,
      isNull,
      reason: 'the hub must not name a station making no sound',
    );
    // And the tap says so rather than reading as one that was dropped.
    expect(
      shellMessageText(raisedMessage(tester)),
      'Could not tune Deck Radio',
    );
    // Kept with the hub still open, until that station is on the air: not
    // for another's.
    List<String> kept() => reportedOnBell(container);
    expect(kept(), ['Could not tune Deck Radio']);
    expect(container.read(unseenNotificationsProvider), 1);
    await tester.tap(_byId(SemanticsIds.radio('rs-1')));
    await tester.pumpAndSettle();
    expect(kept(), ['Could not tune Deck Radio']);
    await tester.tap(_byId(SemanticsIds.radio('rs-2')));
    await tester.pumpAndSettle();
    expect(engine.loadedUrl, contains('rs-2'));
    expect(kept(), isEmpty);
    await container.read(radioPlaybackProvider.notifier).stop();
    await tester.pumpAndSettle();
  });

  testWidgets('a tune overtaken before it opens leaves the newer one alone', (
    tester,
  ) async {
    // Two taps in flight at once: the slow one must not open its stream
    // over the station that replaced it, nor publish itself as what is on
    // when it finally comes back.
    final repo = _repo();
    final engine = FakeEngine();
    final gate = Completer<void>();
    repo.radioPlayInfoGates['rs-1'] = gate;
    final container = _container(repo, engine: engine);
    await _pumpHub(tester, container);

    await tester.tap(_byId(SemanticsIds.radio('rs-1')));
    await tester.pump();
    expect(container.read(radioPlaybackProvider).starting, isTrue);

    await tester.tap(_byId(SemanticsIds.radio('rs-2')));
    await tester.pumpAndSettle();
    expect(container.read(radioPlaybackProvider).station?.pid, 'rs-2');
    expect(engine.loadedUrl, contains('rs-2'));

    gate.complete();
    await tester.pumpAndSettle();

    expect(container.read(radioPlaybackProvider).station?.pid, 'rs-2');
    expect(engine.loadedUrl, contains('rs-2'));
    expect(engine.playing, isTrue);

    // The title poll outlives the widget tree, like every other thing
    // playback owns: a station left on is a timer still firing.
    await container.read(radioPlaybackProvider.notifier).stop();
    await tester.pumpAndSettle();
  });

  testWidgets('a stop that fails is not reported as a failed tune', (
    tester,
  ) async {
    // Tapping the station that is on stops it. Naming every failure after
    // tuning told a listener their station could not be tuned while it
    // carried on playing.
    final engine = FakeEngine();
    final container = _container(_repo(), engine: engine);
    await _pumpHub(tester, container);

    await tester.tap(_byId(SemanticsIds.radio('rs-1')));
    await tester.pumpAndSettle();
    expect(container.read(radioPlaybackProvider).station?.pid, 'rs-1');

    engine.failNextStop = true;
    await tester.tap(_byId(SemanticsIds.radio('rs-1')));
    await tester.pumpAndSettle();

    expect(
      shellMessageText(raisedMessage(tester)),
      'Could not stop Coastal FM',
    );
  });

  testWidgets('an overtaken tune that then fails says nothing', (tester) async {
    // The failure belongs to a station the listener has already moved off,
    // and the one they moved to is tuning fine: reporting the old one puts
    // "could not tune" on screen over a station that is about to play.
    final repo = _repo();
    final engine = FakeEngine();
    final gate = Completer<void>();
    repo.radioPlayInfoGates['rs-1'] = gate;
    final container = _container(repo, engine: engine);
    await _pumpHub(tester, container);

    await tester.tap(_byId(SemanticsIds.radio('rs-1')));
    await tester.pump();

    await tester.tap(_byId(SemanticsIds.radio('rs-2')));
    await tester.pumpAndSettle();
    expect(container.read(radioPlaybackProvider).station?.pid, 'rs-2');

    // The overtaken tune comes back to a stream that will not open.
    engine.failNextLoad = true;
    gate.complete();
    await tester.pumpAndSettle();

    expect(raisedMessage(tester), isNull);
    expect(
      container.read(radioPlaybackProvider).station?.pid,
      'rs-2',
      reason: 'a failure it no longer owns must not clear the newer station',
    );

    await container.read(radioPlaybackProvider.notifier).stop();
    await tester.pumpAndSettle();
  });

  testWidgets('the hub carries the level while a station is on', (
    tester,
  ) async {
    // The compact deck bar has no right cluster to hold a track, so the
    // level lives on the surfaces that have the room: this hub and the
    // player's radio face. Without one here, a listener on the hub
    // below sidebar width had no way to set a station's loudness.
    final engine = FakeEngine();
    final container = _container(
      _repo(),
      engine: engine,
      extra: [localVolumeAvailableProvider.overrideWithValue(true)],
    );
    await _pumpHub(tester, container, size: const Size(700, 900));

    expect(
      _byId(SemanticsIds.radioVolume),
      findsNothing,
      reason: 'nothing is playing, so there is no output to set',
    );

    await tester.tap(_byId(SemanticsIds.radio('rs-1')));
    await tester.pumpAndSettle();

    final slider = _byId(SemanticsIds.radioVolume);
    expect(slider, findsOneWidget);
    // Straight onto the engine, and the control follows it back rather
    // than keeping a copy: the sleep timer's fade writes the same gain.
    await tester.tapAt(tester.getTopRight(slider) - const Offset(1, 0));
    await tester.pumpAndSettle();
    expect(engine.volume, closeTo(1.0, 0.02));

    await tester.tap(_byId(SemanticsIds.radioMute));
    await tester.pumpAndSettle();
    expect(engine.volume, 0);

    await container.read(radioPlaybackProvider.notifier).stop();
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.radioVolume), findsNothing);
  });

  testWidgets('above sidebar width the level belongs to the deck bar', (
    tester,
  ) async {
    // The out-of-place slider: the hub row was gated only on the
    // platform, so at sidebar widths it stacked a second control over
    // the deck bar's own cluster - and toggling device emulation left
    // the extra one behind. The gate reads the size class, so a resize
    // adds and removes the row with the class it changes.
    final engine = FakeEngine();
    final container = _container(
      _repo(),
      engine: engine,
      extra: [localVolumeAvailableProvider.overrideWithValue(true)],
    );
    await _pumpHub(tester, container, size: const Size(700, 900));

    await tester.tap(_byId(SemanticsIds.radio('rs-1')));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.radioVolume), findsOneWidget);

    // Device emulation off: the window is a desktop's again.
    tester.view.physicalSize = const Size(1200, 900);
    await tester.pumpAndSettle();
    expect(
      _byId(SemanticsIds.radioVolume),
      findsNothing,
      reason: 'the deck bar cluster carries the level at this width',
    );

    // And back on: the hub row returns with the width that needs it.
    tester.view.physicalSize = const Size(700, 900);
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.radioVolume), findsOneWidget);

    await container.read(radioPlaybackProvider.notifier).stop();
    await tester.pumpAndSettle();
  });

  testWidgets('removing a station drops the pin that named it', (tester) async {
    final repo = _repoWithFavorites(<String>['rs-1', 'rs-2']);
    final container = _container(repo);
    await _pumpHub(tester, container);
    expect(container.read(radioDialProvider), hasLength(2));

    await _openStationMenu(tester, 'rs-1');
    await tester.tap(find.text('Remove station').last);
    await tester.pumpAndSettle();

    expect(repo.radioStationsByPid.containsKey('rs-1'), isFalse);
    expect(container.read(radioDialProvider).map((s) => s.pid), ['rs-2']);
    // Not just resolved away: a pid left in storage would hold a slot of
    // the dial's cap for a station nobody can tune.
    expect(container.read(radioFavoritesProvider), ['rs-2']);
  });

  testWidgets('a station tile tunes in from its logo', (tester) async {
    final container = _container(_repoWithFavorites(<String>['rs-1']));
    await _pumpHub(tester, container);

    await hoverPlay(
      tester,
      _byId(SemanticsIds.radio('rs-1')),
      label: 'Tune in Coastal FM',
    );
    expect(container.read(radioPlaybackProvider).station?.pid, 'rs-1');
    // Its tap stops it now, so a play glyph over it would too.
    expect(
      tester
          .widget<MediaCard>(
            find.ancestor(
              of: _byId(SemanticsIds.radio('rs-1')),
              matching: find.byType(MediaCard),
            ),
          )
          .onPlay,
      isNull,
    );

    await container.read(radioPlaybackProvider.notifier).stop();
    await tester.pumpAndSettle();
  });

  testWidgets('a click on the top of a station logo tunes in rather than '
      'raising the menu', (tester) async {
    final container = _container(_repo());
    await _pumpHub(tester, container);

    final art = tester.getRect(
      find
          .descendant(
            of: find.ancestor(
              of: _byId(SemanticsIds.radio('rs-1')),
              matching: find.byType(MediaCard),
            ),
            matching: find.byType(ArtworkImage),
          )
          .first,
    );
    // The desktop grid's cells, where the two corner chips are widest
    // against the logo.
    expect(art.width, inInclusiveRange(100, 148));

    final mouse = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await mouse.addPointer(location: Offset.zero);
    addTearDown(mouse.removePointer);
    await mouse.moveTo(art.center);
    await tester.pumpAndSettle();

    final top = Offset(art.center.dx, art.top + 30);
    await mouse.moveTo(top);
    await mouse.down(top);
    await mouse.up();
    await tester.pumpAndSettle();

    expect(find.text('Edit station'), findsNothing);
    expect(container.read(radioPlaybackProvider).station?.pid, 'rs-1');

    await container.read(radioPlaybackProvider.notifier).stop();
    await tester.pumpAndSettle();
  });

  testWidgets('a right-click on the tile raises the same menu', (tester) async {
    // The menu was reachable only through a 16-pixel button in the
    // tile's corner. The tile is the surface somebody will try the
    // gesture on, and it now raises the menu the button raises - which
    // is also what gives touch a long press on it.
    final repo = _repoWithFavorites(<String>['rs-1', 'rs-2']);
    final container = _container(repo);
    await _pumpHub(tester, container);

    final tile = _byId(SemanticsIds.radio('rs-1'));
    final gesture = await tester.startGesture(
      tester.getCenter(tile),
      kind: PointerDeviceKind.mouse,
      buttons: kSecondaryButton,
    );
    await gesture.up();
    await tester.pumpAndSettle();

    await tester.tap(find.text('Remove station').last);
    await tester.pumpAndSettle();

    expect(repo.radioStationsByPid.containsKey('rs-1'), isFalse);
  });

  testWidgets('an empty library says how to fill it', (tester) async {
    final container = _container(FakeRepository(items: <ItemSummary>[]));
    await _pumpHub(tester, container);
    expect(find.text('No stations yet'), findsOneWidget);

    // The invitation carries its action, the same rule every hub's
    // empty state follows: the button opens the add dialog rather than
    // describing the plus somewhere else.
    await tester.tap(find.text('Add a station'));
    await tester.pumpAndSettle();
    expect(find.text('Add station'), findsOneWidget);
  });

  testWidgets('the add dialog searches the directory and adds a match', (
    tester,
  ) async {
    final repo = _repo()
      ..directoryEntries = const [
        RadioDirectoryEntry(
          name: 'Jazz24',
          streamUrl: 'https://jazz24.example/stream',
          country: 'United States',
          codec: 'MP3',
          bitrateKbps: 192,
          tags: 'jazz,smooth',
        ),
      ];
    final container = _container(repo);
    await _pumpHub(tester, container);

    await tester.tap(_byId(SemanticsIds.radioAdd));
    await tester.pumpAndSettle();
    await tester.enterText(_byId(SemanticsIds.radioSearchField), 'jazz');
    await tester.tap(_byId(SemanticsIds.radioSearchRun));
    await tester.pumpAndSettle();

    expect(find.text('Jazz24'), findsOneWidget);
    // What a listener picks between six results called "Jazz FM" with.
    expect(find.textContaining('United States · MP3 192 kbps'), findsOneWidget);

    await tester.tap(_byId(SemanticsIds.radioAddDirectory(0)));
    await tester.pumpAndSettle();

    expect(
      repo.radioStationsByPid.values.map((s) => s.name),
      contains('Jazz24'),
    );
  });

  testWidgets('a directory search that fails leaves no stations of the one '
      'before', (tester) async {
    final repo = _repo()
      ..directoryEntries = const [
        RadioDirectoryEntry(
          name: 'Jazz24',
          streamUrl: 'https://jazz24.example/stream',
        ),
      ];
    await _pumpHub(tester, _container(repo));

    await tester.tap(_byId(SemanticsIds.radioAdd));
    await tester.pumpAndSettle();
    await tester.enterText(_byId(SemanticsIds.radioSearchField), 'jazz');
    await tester.tap(_byId(SemanticsIds.radioSearchRun));
    await tester.pumpAndSettle();
    expect(find.text('Jazz24'), findsOneWidget);

    repo.directoryError = const WaxDeckApiException(
      code: 'directory-unavailable',
      message: 'The station directory could not be reached.',
    );
    await tester.enterText(_byId(SemanticsIds.radioSearchField), 'news');
    await tester.tap(_byId(SemanticsIds.radioSearchRun));
    await tester.pumpAndSettle();
    expect(find.text('Jazz24'), findsNothing);
    expect(find.byType(SheetNote), findsOneWidget);
  });

  testWidgets('a search still running does not spin the URL form\'s Add', (
    tester,
  ) async {
    final gate = Completer<void>();
    final repo = _repo()..directoryGate = gate;
    await _pumpHub(tester, _container(repo));

    await tester.tap(_byId(SemanticsIds.radioAdd));
    await tester.pumpAndSettle();
    await tester.enterText(_byId(SemanticsIds.radioSearchField), 'jazz');
    await tester.tap(_byId(SemanticsIds.radioSearchRun));
    await tester.pump();
    // Switched to the other way of adding while the search runs.
    await tester.tap(find.text('By URL'));
    await tester.pump();

    final add = tester.widget<WaxButton>(
      waxControl<WaxButton>(SemanticsIds.radioAddConfirm),
    );
    expect(add.busy, isFalse, reason: 'the search is not its work');
    gate.complete();
    await tester.pumpAndSettle();
  });

  testWidgets('an unreachable directory names the way round it', (
    tester,
  ) async {
    final repo = _repo()
      ..directoryError = const WaxDeckApiException(
        code: 'directory-unavailable',
        message: 'The station directory could not be reached.',
      );
    await _pumpHub(tester, _container(repo));

    await tester.tap(_byId(SemanticsIds.radioAdd));
    await tester.pumpAndSettle();
    await tester.enterText(_byId(SemanticsIds.radioSearchField), 'jazz');
    await tester.tap(_byId(SemanticsIds.radioSearchRun));
    await tester.pumpAndSettle();

    // The mapped message plus the door manual entry leaves open: adding a
    // station by URL needs no directory at all.
    expect(find.textContaining('Paste a stream URL instead'), findsOneWidget);
  });

  testWidgets('a refused save is readable inside the dialog', (tester) async {
    // The dialog stays open on a refusal, so a snackbar would render on the
    // scaffold behind it - and a duplicate stream URL is the refusal a
    // listener hits most, since the library rejects one outright.
    final repo = _repo()
      ..createStationError = const WaxDeckApiException(
        code: 'conflict',
        message: 'a station with this stream URL already exists',
      );
    await _pumpHub(tester, _container(repo));

    await tester.tap(_byId(SemanticsIds.radioAdd));
    await tester.pumpAndSettle();
    await tester.tap(find.text('By URL'));
    await tester.pumpAndSettle();
    await tester.enterText(
      _byId(SemanticsIds.radioUrlField),
      'https://stream.example/rs-1',
    );
    await tester.tap(_byId(SemanticsIds.radioAddConfirm));
    await tester.pumpAndSettle();

    // Still open, with the reason on it.
    expect(_byId(SemanticsIds.radioAddConfirm), findsOneWidget);
    expect(
      find.text('a station with this stream URL already exists'),
      findsOneWidget,
    );
  });

  testWidgets('By URL is one paste field, with the rest behind a disclosure', (
    tester,
  ) async {
    // What somebody has when they choose By URL is an address on the
    // clipboard. The name, website, and logo are answers nobody is
    // waiting on: the server discovers the last two, and the first
    // falls back to the stream's own host.
    final repo = _repo();
    await _pumpHub(tester, _container(repo));

    await tester.tap(_byId(SemanticsIds.radioAdd));
    await tester.pumpAndSettle();
    await tester.tap(find.text('By URL'));
    await tester.pumpAndSettle();

    expect(_byId(SemanticsIds.radioUrlField), findsOneWidget);
    expect(_byId(SemanticsIds.radioNameField), findsNothing);
    expect(_byId(SemanticsIds.radioHomepageField), findsNothing);
    expect(_byId(SemanticsIds.radioLogoField), findsNothing);

    await tester.enterText(
      _byId(SemanticsIds.radioUrlField),
      'http://www.somafm.com/groovesalad',
    );
    await tester.tap(_byId(SemanticsIds.radioAddConfirm));
    await tester.pumpAndSettle();

    final added = repo.radioStationsByPid.values.last;
    expect(added.streamUrl, 'http://www.somafm.com/groovesalad');
    // The host, minus a `www.` that says nothing about the station.
    expect(added.name, 'somafm.com');
  });

  // Answered while the dialog is on its way out, still mounted: the hub
  // under it stays.
  for (final directory in <bool>[false, true]) {
    testWidgets('a station ${directory ? 'from the directory' : 'by URL'} '
        'dismissed as it is added leaves the hub up', (tester) async {
      tester.view.physicalSize = const Size(1200, 900);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final gate = Completer<void>();
      final repo = _repo()
        ..createStationGate = gate
        ..directoryEntries = const [
          RadioDirectoryEntry(
            name: 'Jazz24',
            streamUrl: 'https://jazz24.example/stream',
          ),
        ];
      await pumpApp(
        tester,
        const RadioScreen(),
        container: _container(repo),
        pushed: true,
      );
      await tester.tap(_byId(SemanticsIds.radioAdd));
      await tester.pumpAndSettle();
      if (directory) {
        await tester.enterText(_byId(SemanticsIds.radioSearchField), 'jazz');
        await tester.tap(_byId(SemanticsIds.radioSearchRun));
        await tester.pumpAndSettle();
        await tester.tap(_byId(SemanticsIds.radioAddDirectory(0)));
      } else {
        await tester.tap(find.text('By URL'));
        await tester.pumpAndSettle();
        await tester.enterText(
          _byId(SemanticsIds.radioUrlField),
          'http://www.somafm.com/groovesalad',
        );
        await tester.tap(_byId(SemanticsIds.radioAddConfirm));
      }
      await tester.pump();

      await tester.tapAt(const Offset(4, 4));
      await tester.pump();
      gate.complete();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(find.byType(RadioScreen), findsOneWidget);
      expect(_byId(SemanticsIds.radioAddConfirm), findsNothing);
    });

    for (final gone in <bool>[false, true]) {
      testWidgets('a station ${directory ? 'from the directory' : 'by URL'} '
          'dismissed while it is added, then refused, is said in the shell '
          '${gone ? 'once the dialog has gone' : 'as it leaves'}', (
        tester,
      ) async {
        tester.view.physicalSize = const Size(1200, 900);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        final gate = Completer<void>();
        final repo = _repo()
          ..createStationGate = gate
          ..createStationError = const WaxDeckApiException(
            code: 'conflict',
            message: 'That stream is already saved as Groove Salad',
          )
          ..directoryEntries = const [
            RadioDirectoryEntry(
              name: 'Jazz24',
              streamUrl: 'https://jazz24.example/stream',
            ),
          ];
        await pumpApp(
          tester,
          const RadioScreen(),
          container: _container(repo),
          pushed: true,
        );
        await tester.tap(_byId(SemanticsIds.radioAdd));
        await tester.pumpAndSettle();
        if (directory) {
          await tester.enterText(_byId(SemanticsIds.radioSearchField), 'jazz');
          await tester.tap(_byId(SemanticsIds.radioSearchRun));
          await tester.pumpAndSettle();
          await tester.tap(_byId(SemanticsIds.radioAddDirectory(0)));
        } else {
          await tester.tap(find.text('By URL'));
          await tester.pumpAndSettle();
          await tester.enterText(
            _byId(SemanticsIds.radioUrlField),
            'http://www.somafm.com/groovesalad',
          );
          await tester.tap(_byId(SemanticsIds.radioAddConfirm));
        }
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
        expect(find.byType(RadioScreen), findsOneWidget);
        expect(_byId(SemanticsIds.radioSearchField), findsNothing);
        expect(
          shellMessageText(raisedMessage(tester)),
          'That stream is already saved as Groove Salad',
        );
        expect(repo.radioStationsByPid, hasLength(3), reason: 'none added');
      });
    }
  }

  testWidgets('the options disclosure points right closed and down open', (
    tester,
  ) async {
    final repo = _repo();
    await _pumpHub(tester, _container(repo));

    await tester.tap(_byId(SemanticsIds.radioAdd));
    await tester.pumpAndSettle();
    await tester.tap(find.text('By URL'));
    await tester.pumpAndSettle();
    final more = _byId(SemanticsIds.radioMoreOptions);

    expectDisclosure(tester, more, open: false);
    await tester.tap(more);
    await tester.pumpAndSettle();
    expectDisclosure(tester, more, open: true);
  });

  testWidgets('the disclosure brings back the optional fields', (tester) async {
    final repo = _repo();
    await _pumpHub(tester, _container(repo));

    await tester.tap(_byId(SemanticsIds.radioAdd));
    await tester.pumpAndSettle();
    await tester.tap(find.text('By URL'));
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.radioMoreOptions));
    await tester.pumpAndSettle();

    await tester.enterText(_byId(SemanticsIds.radioNameField), 'Groove Salad');
    await tester.enterText(
      _byId(SemanticsIds.radioUrlField),
      'https://ice.somafm.com/groovesalad',
    );
    await tester.enterText(
      _byId(SemanticsIds.radioHomepageField),
      'https://somafm.com',
    );
    await tester.tap(_byId(SemanticsIds.radioAddConfirm));
    await tester.pumpAndSettle();

    final added = repo.radioStationsByPid.values.last;
    expect(added.name, 'Groove Salad');
    expect(added.homepageUrl, 'https://somafm.com');
  });

  testWidgets('clearing a name while editing asks rather than renaming', (
    tester,
  ) async {
    // The host fallback belongs to adding, where there is no name to
    // fall back to. An edit opened with the name visible and filled in,
    // so blanking it is deliberate - and answering that by silently
    // renaming the station after its stream host is the edit doing
    // something nobody asked for.
    final repo = _repo();
    await _pumpHub(tester, _container(repo));

    await _openStationMenu(tester, 'rs-2');
    await tester.tap(find.text('Edit station').last);
    await tester.pumpAndSettle();

    await tester.enterText(_byId(SemanticsIds.radioNameField), '');
    await tester.tap(_byId(SemanticsIds.radioAddConfirm));
    await tester.pumpAndSettle();

    expect(find.text('A station needs a name.'), findsOneWidget);
    expect(repo.radioStationsByPid['rs-2']?.name, 'Deck Radio');
  });

  testWidgets('an edit carries both fields the visitor typed', (tester) async {
    // The regression guard for the report that the dialog dropped a
    // save: a new name and a new stream URL entered together, the
    // dialog closed, and the server left holding the old values. The
    // path reads sound - `_save` reads the controllers, awaits the PUT,
    // and pops only on success - so this pins that reading rather than
    // trusting it.
    final repo = _repo();
    await _pumpHub(tester, _container(repo));

    await _openStationMenu(tester, 'rs-2');
    await tester.tap(find.text('Edit station').last);
    await tester.pumpAndSettle();

    await tester.enterText(_byId(SemanticsIds.radioNameField), 'Night Signal');
    await tester.enterText(
      _byId(SemanticsIds.radioUrlField),
      'https://stream.example/night-signal',
    );
    await tester.tap(_byId(SemanticsIds.radioAddConfirm));
    await tester.pumpAndSettle();

    final saved = repo.radioStationsByPid['rs-2'];
    expect(saved?.name, 'Night Signal');
    expect(saved?.streamUrl, 'https://stream.example/night-signal');
    // Closed only because the PUT landed: a dialog that popped on a
    // refusal is the shape the report described.
    expect(_byId(SemanticsIds.radioUrlField), findsNothing);
  });

  testWidgets('a refused edit keeps the dialog and the typing', (tester) async {
    // The other half of the same report. A save that the server refused
    // has to leave the dialog standing with what was typed still in it,
    // or a listener sees a closed dialog and assumes it landed.
    final repo = _repo()
      // The code the server actually raises for this: `service/radio.go`
      // answers a duplicate stream URL with `KindConflict`, and
      // `conflict` is one of the two codes `explainRefusal` keeps the
      // server's own sentence for. An invented code would fall through
      // to the general explainer and exercise a path production never
      // takes.
      ..radioEditError = const WaxDeckApiException(
        code: 'conflict',
        message: 'Another station already uses that stream.',
        statusCode: 409,
      );
    await _pumpHub(tester, _container(repo));

    await _openStationMenu(tester, 'rs-2');
    await tester.tap(find.text('Edit station').last);
    await tester.pumpAndSettle();

    await tester.enterText(_byId(SemanticsIds.radioNameField), 'Night Signal');
    await tester.tap(_byId(SemanticsIds.radioAddConfirm));
    await tester.pumpAndSettle();

    expect(_byId(SemanticsIds.radioUrlField), findsOneWidget);
    expect(
      find.text('Another station already uses that stream.'),
      findsOneWidget,
    );
    expect(repo.radioStationsByPid['rs-2']?.name, 'Deck Radio');
  });

  testWidgets('editing a station keeps its pid and re-points its logo', (
    tester,
  ) async {
    final repo = _repo();
    final artwork = FakeArtworkStore();
    await _pumpHub(tester, _container(repo, artwork: artwork));

    await _openStationMenu(tester, 'rs-2');
    await tester.tap(find.text('Edit station').last);
    await tester.pumpAndSettle();

    // The form opens on the station rather than on a directory search:
    // there is nothing to look up about a station that already exists.
    expect(find.text('Edit station'), findsWidgets);
    await tester.enterText(
      _byId(SemanticsIds.radioNameField),
      'Deck Radio One',
    );
    await tester.tap(_byId(SemanticsIds.radioAddConfirm));
    await tester.pumpAndSettle();

    expect(repo.radioStationsByPid['rs-2']?.name, 'Deck Radio One');
    // The proxy URL is keyed by pid, which an edit does not change, so
    // without this the fix to a broken logo changes nothing visible.
    expect(artwork.evicted, contains(repo.radioLogoUrlFor('rs-2')));
  });

  group('per-station scrobbling', () {
    /// A repository whose account has a live scrobble connection, which
    /// is what the toggle is gated on.
    FakeRepository scrobbling() {
      final repo = _repo();
      repo.scrobblers = const [
        Scrobbler(service: 'lastfm', available: true, connected: false),
        Scrobbler(
          service: 'listenbrainz',
          available: true,
          connected: true,
          username: 'sam',
        ),
      ];
      return repo;
    }

    testWidgets('is offered only where there is something to scrobble to', (
      tester,
    ) async {
      // Two slots and neither linked: the endpoint answers a slot per
      // service whether or not it is connected, so a non-empty list is
      // not a connection.
      final repo = _repo();
      await _pumpHub(tester, _container(repo));
      await _openStationMenu(tester, 'rs-2');
      expect(_byId(SemanticsIds.radioScrobbleToggle('rs-2')), findsNothing);
    });

    testWidgets('is not offered while the whole dial is silenced', (
      tester,
    ) async {
      // The account-wide switch is read first on the server too, so a
      // per-station row here would name a setting with no effect.
      final repo = scrobbling()..prefs = const Prefs(radioScrobbleOptOut: true);
      await _pumpHub(tester, _container(repo));
      await _openStationMenu(tester, 'rs-2');
      expect(_byId(SemanticsIds.radioScrobbleToggle('rs-2')), findsNothing);
    });

    testWidgets('mutes the station it was raised from', (tester) async {
      final repo = scrobbling();
      await _pumpHub(tester, _container(repo));

      await _openStationMenu(tester, 'rs-2');
      expect(find.text('Do not scrobble this station'), findsOneWidget);
      await tester.tap(_byId(SemanticsIds.radioScrobbleToggle('rs-2')));
      await tester.pumpAndSettle();

      expect(repo.prefs.radioScrobbleMutedStations, ['rs-2']);
      expect(
        shellMessageText(raisedMessage(tester)),
        'Deck Radio will not be scrobbled',
      );
    });

    testWidgets('unmutes a muted station and clears the last entry', (
      tester,
    ) async {
      final repo = scrobbling()
        ..prefs = const Prefs(radioScrobbleMutedStations: ['rs-2']);
      await _pumpHub(tester, _container(repo));

      await _openStationMenu(tester, 'rs-2');
      expect(find.text('Scrobble this station'), findsOneWidget);
      await tester.tap(_byId(SemanticsIds.radioScrobbleToggle('rs-2')));
      await tester.pumpAndSettle();

      // Empty, not absent: the write has to carry the last unmute
      // through, and the server is what drops the field.
      expect(repo.putPrefsCalls.last.radioScrobbleMutedStations, isEmpty);
      expect(
        shellMessageText(raisedMessage(tester)),
        'Deck Radio will be scrobbled',
      );
    });
  });

  group("search's radio chip", () {
    Future<void> pumpSearch(
      WidgetTester tester,
      ProviderContainer container,
    ) async {
      await pumpApp(
        tester,
        _reducedMotion(const SearchScreen()),
        container: container,
        // At the location it publishes to, so typing keeps the chip:
        // hosted anywhere else, the settled query replaces the page and
        // a fresh screen resets the filter.
        at: WaxRoute.search,
      );
    }

    testWidgets('searches the directory and offers to add each result', (
      tester,
    ) async {
      final repo = _repo()
        ..directoryEntries = const [
          RadioDirectoryEntry(
            name: 'Jazz24',
            streamUrl: 'https://jazz24.example/stream',
            country: 'United States',
          ),
        ];
      final container = _container(repo);
      await pumpSearch(tester, container);

      await tester.tap(_byId(SemanticsIds.searchFilter('radio')));
      await tester.pumpAndSettle();
      await tester.enterText(_byId(SemanticsIds.searchField), 'jazz');
      await tester.pump(SearchQuery.debounce);
      await tester.pumpAndSettle();

      expect(find.text('Jazz24'), findsOneWidget);
      await tester.tap(_byId(SemanticsIds.radioSearchAdd(0)));
      await tester.pumpAndSettle();

      expect(
        repo.radioStationsByPid.values.map((s) => s.name),
        contains('Jazz24'),
      );
    });

    testWidgets('stations already here are listed above the directory', (
      tester,
    ) async {
      // Stations are not in the FTS index and never will be - they live
      // in their own table - so a station somebody added five minutes
      // ago was unfindable by the surface built for finding things.
      final repo = _repo()
        ..directoryEntries = const [
          RadioDirectoryEntry(
            name: 'Jazz24',
            streamUrl: 'https://jazz24.example/stream',
            country: 'United States',
          ),
        ];
      final container = _container(repo, engine: FakeEngine());
      await pumpSearch(tester, container);

      await tester.tap(_byId(SemanticsIds.searchFilter('radio')));
      await tester.pumpAndSettle();
      await tester.enterText(_byId(SemanticsIds.searchField), 'jazz');
      await tester.pump(SearchQuery.debounce);
      await tester.pumpAndSettle();

      // The library's own match and the directory's, both listed, with
      // the one already here first.
      expect(find.text('Night Jazz'), findsOneWidget);
      expect(find.text('Jazz24'), findsOneWidget);
      final local = tester.getTopLeft(find.text('Night Jazz'));
      final remote = tester.getTopLeft(find.text('Jazz24'));
      expect(local.dy, lessThan(remote.dy));

      // It plays rather than offering to be added: it is already here.
      await tester.tap(_byId(SemanticsIds.searchHit('station', 0)));
      await tester.pumpAndSettle();
      expect(container.read(radioPlaybackProvider).station?.name, 'Night Jazz');

      // A tuned station polls play-info for its in-stream title, so it
      // has to come off the air before the tree goes.
      await container.read(radioPlaybackProvider.notifier).stop();
      await tester.pumpAndSettle();
    });

    testWidgets('a station shows under All, with no directory call', (
      tester,
    ) async {
      // The bug is "added radio stations don't show when searching", and
      // somebody who adds a station and types its name has no reason to
      // have picked a chip first. Fixing it only under Radio would leave
      // the reported case failing. Free to include here because the
      // station list is already loaded - it is the *directory* call that
      // All must never fire.
      final repo = _repo();
      final container = _container(repo, engine: FakeEngine());
      await pumpSearch(tester, container);

      expect(container.read(searchScopeProvider), SearchScope.all);
      await tester.enterText(_byId(SemanticsIds.searchField), 'jazz');
      await tester.pump(SearchQuery.debounce);
      await tester.pumpAndSettle();

      expect(find.text('Night Jazz'), findsOneWidget);
      expect(repo.directoryQueries, isEmpty);
    });

    testWidgets('a matching station survives a silent directory', (
      tester,
    ) async {
      // The stations already here are not the directory's to lose.
      final repo = _repo()
        ..directoryError = const WaxDeckApiException(
          code: 'directory-unavailable',
          message: 'the station directory could not be reached',
        );
      await pumpSearch(tester, _container(repo, retryFailures: false));

      await tester.tap(_byId(SemanticsIds.searchFilter('radio')));
      await tester.pumpAndSettle();
      await tester.enterText(_byId(SemanticsIds.searchField), 'jazz');
      await tester.pump(SearchQuery.debounce);
      await tester.pumpAndSettle();

      expect(find.text('Night Jazz'), findsOneWidget);
      expect(
        find.text('Directory unreachable. Add a station by URL in Radio.'),
        findsOneWidget,
      );
      // The directory's own retry policy outranks the container's, and a
      // directory that is down is not a refusal: let its backoff run out.
      await tester.pump(const Duration(minutes: 1));
    });

    testWidgets('a silent directory\'s Retry is busy while it retries', (
      tester,
    ) async {
      final repo = _repo()
        ..directoryError = const WaxDeckApiException(
          code: 'directory-unavailable',
          message: 'the station directory could not be reached',
        );
      await pumpSearch(tester, _container(repo));

      await tester.tap(_byId(SemanticsIds.searchFilter('radio')));
      await tester.pumpAndSettle();
      await tester.enterText(_byId(SemanticsIds.searchField), 'jazz');
      await tester.pump(SearchQuery.debounce);
      await tester.pump();
      // Every retry from here on waits, as on a directory that is gone.
      repo.directoryGate = Completer<void>();
      await tester.pump(const Duration(seconds: 1));
      await tester.pump();

      final retry = find.descendant(
        of: find.byType(WaxBanner),
        matching: find.byType(WaxButton),
      );
      expect(retry, findsOneWidget);
      expect(tester.widget<WaxButton>(retry).busy, isTrue);
      await tester.pumpWidget(const SizedBox());
    });

    testWidgets('with nothing typed it says what typing will do', (
      tester,
    ) async {
      // The recent searches are queries put to the *library*, so offering
      // them under a chip that searches the station directory would put a
      // shortcut to the wrong surface behind them.
      final repo = _repo();
      final container = _container(repo);
      container.read(recentSearchesProvider.notifier).remember('nightjar');
      await pumpSearch(tester, container);

      await tester.tap(_byId(SemanticsIds.searchFilter('radio')));
      await tester.pumpAndSettle();

      expect(find.text('Search the station directory'), findsOneWidget);
      expect(find.text('nightjar'), findsNothing);
    });

    testWidgets('a directory query is not kept as a library recent', (
      tester,
    ) async {
      // An entry stored under this chip would sit among the library's
      // recents and, tapped, search the library for a station name.
      final repo = _repo();
      final container = _container(repo);
      await pumpSearch(tester, container);

      await tester.tap(_byId(SemanticsIds.searchFilter('radio')));
      await tester.pumpAndSettle();
      await tester.enterText(_byId(SemanticsIds.searchField), 'jazz24');
      await tester.testTextInput.receiveAction(TextInputAction.search);
      await tester.pumpAndSettle();

      expect(container.read(recentSearchesProvider), isEmpty);

      // A library query still is: the guard is the chip, not the submit.
      await tester.tap(_byId(SemanticsIds.searchFilter('all')));
      await tester.pumpAndSettle();
      await tester.enterText(_byId(SemanticsIds.searchField), 'nightjar');
      await tester.testTextInput.receiveAction(TextInputAction.search);
      await tester.pumpAndSettle();

      expect(container.read(recentSearchesProvider), ['nightjar']);
    });

    testWidgets('does not spend a library search it cannot show', (
      tester,
    ) async {
      // The chip asks a different surface a different question, so it is
      // deliberately not part of "All": a keystroke under it must not fire
      // a library search whose every group is hidden.
      final repo = _repo();
      final container = _container(repo);
      await pumpSearch(tester, container);

      await tester.tap(_byId(SemanticsIds.searchFilter('radio')));
      await tester.pumpAndSettle();
      await tester.enterText(_byId(SemanticsIds.searchField), 'jazz');
      await tester.pump(SearchQuery.debounce);
      await tester.pumpAndSettle();

      expect(repo.searchCalls, isEmpty);
      expect(repo.directoryQueries, ['jazz']);
    });
  });

  group('the add dialog, filled in,', () {
    FakeRepository found() => _repo()
      ..directoryEntries = <RadioDirectoryEntry>[
        for (var i = 0; i < 15; i++)
          RadioDirectoryEntry(
            name: 'Jazz $i',
            streamUrl: 'https://jazz$i.example/stream',
            country: 'United States',
            codec: 'MP3',
            bitrateKbps: 192,
            tags: 'jazz,smooth',
          ),
      ]
      ..createStationError = const WaxDeckApiException(
        code: 'conflict',
        message: 'a station with this stream URL already exists',
      );
    final refusal = find.text('a station with this stream URL already exists');

    Future<void> search(WidgetTester tester) async {
      await tester.enterText(_byId(SemanticsIds.radioSearchField), 'jazz');
      await tester.tap(_byId(SemanticsIds.radioSearchRun));
      await tester.pumpAndSettle();
    }

    testWidgets('results leave the search field still', (tester) async {
      await _pumpHub(tester, _container(found()), size: const Size(1280, 900));
      await tester.tap(_byId(SemanticsIds.radioAdd));
      await tester.pumpAndSettle();
      final ways = tester.getRect(find.byType(WaxSegmented).last);
      final field = tester.getTopLeft(_byId(SemanticsIds.radioSearchField));

      await search(tester);
      final first = tester.getRect(_byId(SemanticsIds.radioAddDirectory(0)));
      expect(tester.getTopLeft(_byId(SemanticsIds.radioSearchField)), field);
      expect(first.top, greaterThan(field.dy));

      // A refused row stays under the pointer that pressed it.
      await tester.tap(_byId(SemanticsIds.radioAddDirectory(0)));
      await tester.pumpAndSettle();
      expect(refusal, findsOneWidget);
      expect(tester.getRect(_byId(SemanticsIds.radioAddDirectory(0))), first);

      await tester.tap(find.text('By URL'));
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.radioMoreOptions));
      await tester.pumpAndSettle();
      expect(tester.getRect(find.byType(WaxSegmented).last), ways);
    });

    testWidgets('keeps out of the scrollbars', (tester) async {
      await tester.runAsync(loadBundledType);
      await _pumpHub(tester, _container(found()), size: const Size(1280, 600));
      await tester.tap(_byId(SemanticsIds.radioAdd));
      await tester.pumpAndSettle();
      await search(tester);
      await tester.tap(_byId(SemanticsIds.radioAddDirectory(0)));
      await tester.pumpAndSettle();
      expect(refusal.hitTestable(), findsOneWidget);
      expectScrollLanesClear(tester, 'the directory');
      await expectTallest(tester);

      setWindow(tester, const Size(1280, 600));
      await tester.pumpAndSettle();
      await tester.ensureVisible(find.text('By URL'));
      await tester.tap(find.text('By URL'));
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.radioMoreOptions));
      await tester.pumpAndSettle();
      expectScrollLanesClear(tester, 'the URL form');
    }, variant: TargetPlatformVariant.only(TargetPlatform.linux));
  });
}
