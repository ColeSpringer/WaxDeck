import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/player/autoplay_gate.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'transitions_host.dart';

const _a = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';
const _b = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKB';

/// A browser's two elements pass one track into the next, and the browser
/// refuses the second one's start.
void main() {
  test('a hand-over the browser refuses waits for a tap on the next '
      'track', () async {
    const length = Duration(milliseconds: 214000);
    final decks = [
      for (var i = 0; i < 2; i++)
        FakeEngine(mediaDuration: length)..seams = const {},
    ];
    final engine = DeckedEngine.withDecks(
      decks.first,
      decks.last,
      focus: _Granted(),
      isWeb: true,
    );
    addTearDown(engine.dispose);
    final repo = FakeRepository(items: [testItem(_a), testItem(_b)]);
    final container = appContainer(
      repo: repo,
      engine: engine,
      extra: [transitionsAs(kGaplessMusic)],
    );
    // Listening before the refusal, as the app's is.
    expect(container.read(autoplayBlockedProvider), isFalse);

    final playback = container.read(nowPlayingProvider.notifier);
    playback.play(
      [testItem(_a), testItem(_b)],
      source: const QueueSource(
        kind: QueueSourceKind.playlist,
        label: 'Mixed',
        pid: 'pl-1',
      ),
    );
    await pumpEventQueue();
    expect(engine.playing, isTrue);
    decks.first.advance(const Duration(seconds: 200));
    await pumpEventQueue();
    expect(decks.last.loadedUrl, contains(_b), reason: 'it waits');

    decks.last.refuseNextPlay = true;
    decks.first.advance(const Duration(seconds: 15));
    await pumpEventQueue();
    expect(container.read(queueControllerProvider).currentPid, _b);
    expect(container.read(nowPlayingProvider).item?.pid, _b);
    expect(container.read(autoplayBlockedProvider), isTrue);
    expect(engine.playing, isFalse);

    playback.togglePlayback();
    await pumpEventQueue();
    expect(engine.playing, isTrue, reason: 'the tap is the gesture');
    expect(container.read(autoplayBlockedProvider), isFalse);
    expect(decks.last.loadedUrls, hasLength(1), reason: 'loaded once');
    expect(container.read(queueControllerProvider).currentPid, _b);
    container.read(queueControllerProvider.notifier).clear();
    await pumpEventQueue();
  });
}

/// An audio session nothing takes the output from, as a browser's is.
class _Granted implements AudioFocus {
  @override
  Future<bool> activate() async => true;

  @override
  Stream<AudioFocusChange> get changes => const Stream.empty();

  @override
  Future<void> dispose() async {}
}
