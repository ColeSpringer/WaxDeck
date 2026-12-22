import 'package:flutter_riverpod/flutter_riverpod.dart';
// Override lives here rather than in the root library.
import 'package:flutter_riverpod/misc.dart' show Override;
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/player/player_screen.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'localized_host.dart';

/// One item played the way a row tap plays it: on its own, with nothing
/// after it.
QueueSource playedAlone(ItemSummary item) =>
    QueueSource(kind: QueueSourceKind.single, label: item.title, pid: item.pid);

/// A container wired to the fakes, with nothing playing yet. Tests
/// needing more overrides build their own and hand it to [PlayerHarness].
ProviderContainer playbackContainer({
  required FakeRepository repo,
  required FakeEngine engine,
  List<Override> extra = const <Override>[],
}) => appContainer(repo: repo, engine: engine, extra: extra);

/// A playback controller that records what it was asked to play rather
/// than playing it: what this test is about is the position the card
/// handed over.
class RecordingNowPlaying extends NowPlayingController {
  RecordingNowPlaying(this.queue);

  final List<({String pid, int? positionMs})> queue;

  /// The queue indexes taken back through [playEntryAt].
  final List<int> takenBack = <int>[];

  @override
  Future<void> playEntryAt(int index) async => takenBack.add(index);

  @override
  bool play(
    List<ItemSummary> items, {
    required QueueSource source,
    int startIndex = 0,
    bool shuffle = false,
    int? positionMs,
    bool useSavedPosition = false,
  }) {
    for (final item in items) {
      queue.add((pid: item.pid, positionMs: positionMs));
    }
    return items.isNotEmpty;
  }
}

/// A test's grip on playback, which lives in the container rather than
/// in any screen: what is playing survives the player being mounted,
/// left ([leaveScreen]), or never mounted at all. A mounted player's tree
/// owns the container, so unmounting it ends playback with the container.
class PlayerHarness {
  PlayerHarness(this.container);

  final ProviderContainer container;

  NowPlayingController get playback =>
      container.read(nowPlayingProvider.notifier);

  /// Plays [items] from [startIndex], the way a tap on a row does.
  void play(
    List<ItemSummary> items, {
    QueueSource? source,
    int startIndex = 0,
    int? positionMs,
  }) => playback.play(
    items,
    source: source ?? playedAlone(items[startIndex]),
    startIndex: startIndex,
    positionMs: positionMs,
  );

  /// Ends playback the way "Clear queue" does: the queue empties, and
  /// the session lets go after flushing its last checkpoint and listen
  /// report.
  ///
  /// Playback belongs to the container, not to the player: leaving the
  /// player leaves the item playing, its checkpoint timer and Connect's
  /// heartbeat running. A container a tree owns stops them when the tree
  /// goes, at the end of the test at the latest; any other (never mounted,
  /// or under a scope mounted by hand) keeps them past it, and the test
  /// fails on the timers unless it ends playback here.
  Future<void> endPlayback(WidgetTester tester) async {
    container.read(queueControllerProvider.notifier).clear();
    await tester.pumpAndSettle();
  }
}

/// Starts [item] playing and mounts the player over it, the state a
/// listener reaches by expanding the dock: the queue gets the item,
/// playback follows it, and the screen shows what came of that.
///
/// [host] wraps the player for tests that need more around it than a
/// bare app: the discovery journeys mount it over the real route table
/// so the pushes their menus make land somewhere.
Future<PlayerHarness> pumpPlayer(
  WidgetTester tester, {
  required FakeRepository repo,
  required FakeEngine engine,
  required ItemSummary item,
  int? positionMs,
  ProviderContainer? container,
  Widget Function(Widget player)? host,
}) async {
  final harness = PlayerHarness(
    container ?? playbackContainer(repo: repo, engine: engine),
  );
  harness.play([item], positionMs: positionMs);
  await pumpPlayerInto(tester, harness, host: host);
  return harness;
}

/// Mounts the player over a queue a test built itself, through [mountHost]:
/// the tree owns the harness's container from then on.
///
/// For the cases where one item played on its own is the wrong setup: an
/// up-next peek needs something after the current entry, and a
/// provenance line needs a source that is not a single tap.
Future<void> pumpPlayerInto(
  WidgetTester tester,
  PlayerHarness harness, {
  Widget Function(Widget player)? host,
}) async {
  const player = PlayerScreen();
  await mountHost(
    tester,
    host?.call(player) ?? localizedHost(player),
    container: harness.container,
  );
  await tester.pumpAndSettle();
}
