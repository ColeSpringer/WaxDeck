import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:just_audio_platform_interface/just_audio_platform_interface.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import 'deck_rig.dart';
import 'scripted_platform.dart';

/// What the engine runs while nothing needs it: a phone in a pocket pays for
/// every tick. just_audio times a position stream from the moment somebody
/// listens until its player goes, sixty times a second where the media has no
/// length.
void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  /// How many periodic ticks fire in a second once [reach] has the engine
  /// where the question is.
  Future<int> ticks(
    Future<void> Function(DeckedEngine engine, ScriptedPlatform platform) reach,
  ) async {
    var fired = 0;
    await runZoned(
      () async {
        final platform = ScriptedPlatform();
        JustAudioPlatform.instance = platform;
        final engine = DeckedEngine.withDecks(
          JustAudioEngine.deck(),
          JustAudioEngine.deck(),
          focus: FakeAudioFocus(),
        );
        await reach(engine, platform);
        await settle();
        fired = 0;
        await Future<void>.delayed(const Duration(seconds: 1));
        await engine.dispose();
      },
      zoneSpecification: ZoneSpecification(
        createPeriodicTimer: (self, parent, zone, period, tick) =>
            parent.createPeriodicTimer(zone, period, (timer) {
              fired++;
              tick(timer);
            }),
      ),
    );
    return fired;
  }

  Future<void> station(DeckedEngine engine, ScriptedPlatform platform) async {
    platform.length = null;
    await engine.load('http://x/radio');
    await engine.play();
  }

  test('a station nobody asks the place of runs none', () async {
    expect(await ticks(station), 0);
  });

  test('a station after an evening of items runs few', () async {
    final fired = await ticks((engine, platform) async {
      for (var i = 0; i < 5; i++) {
        await engine.load('http://x/item$i');
        final listening = engine.positionStream.listen((_) {});
        await engine.play();
        await settle();
        await listening.cancel();
      }
      await station(engine, platform);
    });
    expect(fired, lessThanOrEqualTo(12));
  });

  test('paused in the silence, it runs none', () async {
    expect(
      await ticks((engine, platform) async {
        await engine.load('http://x/a.flac');
        engine.positionStream.listen((_) {});
        await engine.preloadNext(
          'http://x/b.flac',
          seam: const Seam.pause(Duration(seconds: 1)),
        );
        await engine.play();
        await settle();
        platform.players.first.emit(state: ProcessingStateMessage.completed);
        await settle();
        await engine.pause();
      }),
      0,
    );
  });
}
