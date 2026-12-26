import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:just_audio/just_audio.dart';
import 'package:just_audio_platform_interface/just_audio_platform_interface.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import 'scripted_platform.dart';

/// A track of a single-file album in a browser: a stretch of the file, which
/// just_audio_web's own player of one starts and ends in ways of its own.
void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  const start = Duration(seconds: 60);
  const length = Duration(seconds: 20);

  late ScriptedPlatform platform;
  late JustAudioEngine engine;
  late int ends;
  late int refused;

  Future<void> load({bool clip = true, bool isWeb = true}) async {
    JustAudioPlatform.instance = platform = ScriptedPlatform();
    engine = scriptedEngine(isWeb: isWeb);
    ends = 0;
    refused = 0;
    engine.completed.listen((_) => ends++);
    engine.playbackRefused.listen((_) => refused++);
    await engine.load(
      'http://x/album.flac',
      clipStart: clip ? start : null,
      clipEnd: clip ? start + length : null,
    );
    platform.player.emit(duration: length);
    await settle();
  }

  for (final clip in [true, false]) {
    test('one refused a start plays at the next, clip $clip', () async {
      await load(clip: clip);
      platform.player.emit(
        position: const Duration(seconds: 7),
        duration: length,
      );
      await settle();
      final loads = platform.player.loads;
      platform.player.refuseNextPlay = true;
      await engine.play();
      await settle();
      expect(refused, 1);
      expect(engine.playing, isFalse);

      await engine.play();
      await settle();
      expect(engine.playing, isTrue);
      expect(platform.player.transport, contains('play'));
      expect(
        platform.players.fold(0, (sum, p) => sum + p.loads),
        loads + (clip ? 1 : 0),
        reason: 'only a clip has to be opened again',
      );
      if (clip) {
        expect(platform.player.loadStarts.last?.inSeconds, 7);
      }
    });
  }

  /// Plays from [left] before the end, as the player says it.
  Future<void> nearTheEnd(Duration left) async {
    await engine.play();
    platform.player.emit(position: length - left, duration: length);
    await settle();
  }

  test('ends on time rather than at the next look at the clock', () async {
    await load();
    await nearTheEnd(const Duration(milliseconds: 200));
    expect(ends, 0);
    await Future<void>.delayed(const Duration(milliseconds: 250));
    expect(ends, 1);
    expect(platform.player.transport.last, 'pause');
    expect(engine.processingState, EngineProcessingState.completed);
    expect(engine.position, length);
    expect(engine.playing, isFalse);
  });

  test('is not ended while paused, nor twice', () async {
    await load();
    await nearTheEnd(const Duration(milliseconds: 200));
    await engine.pause();
    await Future<void>.delayed(const Duration(milliseconds: 300));
    expect(ends, 0);

    await engine.play();
    platform.player.emit(
      state: ProcessingStateMessage.completed,
      position: length,
      duration: length,
    );
    await Future<void>.delayed(const Duration(milliseconds: 300));
    expect(ends, 1);
  });

  test('ends by its speed', () async {
    await load();
    await engine.setSpeed(2);
    await nearTheEnd(const Duration(milliseconds: 400));
    await Future<void>.delayed(const Duration(milliseconds: 270));
    expect(ends, 1);
    await load();
    await engine.setSpeed(0.5);
    await nearTheEnd(const Duration(milliseconds: 200));
    await Future<void>.delayed(const Duration(milliseconds: 270));
    expect(ends, 0);
    await Future<void>.delayed(const Duration(milliseconds: 200));
    expect(ends, 1);
  });

  test('is ended by where the player last said it stood', () async {
    await load();
    await nearTheEnd(const Duration(milliseconds: 400));
    await Future<void>.delayed(const Duration(milliseconds: 200));
    // It waited for data a while: more is left than was reckoned.
    platform.player.emit(
      position: length - const Duration(milliseconds: 500),
      duration: length,
    );
    await Future<void>.delayed(const Duration(milliseconds: 350));
    expect(ends, 0);
    await Future<void>.delayed(const Duration(milliseconds: 250));
    expect(ends, 1);
  });

  test('is timed without a look at its element', () async {
    JustAudioPlatform.instance = platform = ScriptedPlatform();
    final looking = _Looking();
    addTearDown(looking.dispose);
    await looking.load(
      'http://x/album.flac',
      clipStart: start,
      clipEnd: start + length,
    );
    await looking.play();
    await settle();
    // It is timed inside just_audio's events, a move's own among them, and
    // inside one of those just_audio takes no other.
    looking.looks = 0;
    platform.player.emit(position: const Duration(seconds: 3));
    await looking.setSpeed(2);
    await settle();
    expect(looking.looks, 0);
  });

  for (final (what, act) in <(String, Future<void> Function())>[
    ('stopped', () => engine.stop()),
    ('let go of', () => engine.dispose()),
    ('giving way to another item', () => engine.load('http://x/next.flac')),
  ]) {
    // The browser takes its time to let go of an element still waiting for
    // data.
    test('is not ended once $what', () async {
      await load();
      await nearTheEnd(const Duration(milliseconds: 200));
      final held = platform.releaseGate = Completer<void>();
      final gone = act();
      await Future<void>.delayed(const Duration(milliseconds: 300));
      held.complete();
      await gone;
      expect(ends, 0);
    });
  }

  test('one loaded after a refusal is not opened twice', () async {
    await load();
    platform.player.refuseNextPlay = true;
    await engine.play();
    await settle();
    expect(refused, 1);
    await engine.load(
      'http://x/album.flac',
      clipStart: Duration.zero,
      clipEnd: length,
    );
    await settle();
    int loads() => platform.players.fold(0, (sum, p) => sum + p.loads);
    final before = loads();
    await engine.play();
    await settle();
    expect(engine.playing, isTrue);
    expect(loads(), before);
  });

  for (final (what, clip, isWeb) in [
    ('a whole file', false, true),
    ('a clip on a native player', true, false),
  ]) {
    test('is left to the player for $what', () async {
      await load(clip: clip, isWeb: isWeb);
      await nearTheEnd(const Duration(milliseconds: 200));
      await Future<void>.delayed(const Duration(milliseconds: 300));
      expect(ends, 0);
    });
  }
}

/// Counts how often it is asked where it stands: in a browser each time has
/// just_audio told where the element does, if that is somewhere else.
class _Looking extends JustAudioEngine {
  _Looking()
    : super.withPlayer(
        AudioPlayer(handleAudioSessionActivation: false),
        ask: answering(ProbeAnswer.unreachable),
        isWeb: true,
      );

  int looks = 0;

  @override
  Duration get position {
    looks++;
    return super.position;
  }
}
