import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:just_audio_platform_interface/just_audio_platform_interface.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import 'scripted_platform.dart';

/// Where an item stands once it has ended, and where a seek back from there
/// leaves it.
///
/// The mpv bridge zeroes its position as it completes and says the true end
/// a second later, and no seek takes it out of its completed state, so a
/// play after one started from the top. ExoPlayer keeps its position and
/// leaves the state with the seek, but just_audio's playing flag is still
/// raised over an ended item, so the seek alone started the sound.
void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  late ScriptedPlatform platform;
  setUp(() => JustAudioPlatform.instance = platform = ScriptedPlatform());

  // The ScriptedPlayer reports three minutes for whatever it loads.
  const length = Duration(minutes: 3);
  const back = Duration(seconds: 40);

  /// Plays an item to its end, [endPosition] being what the platform says
  /// its position is as it completes.
  Future<JustAudioEngine> ended({Duration endPosition = Duration.zero}) async {
    final engine = scriptedEngine();
    await engine.load('http://x/a.flac');
    await engine.play();
    await settle();
    platform.player.emit(position: length - const Duration(milliseconds: 320));
    await settle();
    platform.player.emit(
      state: ProcessingStateMessage.completed,
      position: endPosition,
    );
    return engine;
  }

  test('the end reads as the end where the platform zeroes it', () async {
    final engine = scriptedEngine();
    await engine.load('http://x/a.flac');
    await engine.play();
    await settle();
    platform.player.emit(position: length - const Duration(milliseconds: 320));
    await settle();
    final seen = <Duration>[];
    final sub = engine.positionStream.listen(seen.add);
    platform.player.emit(state: ProcessingStateMessage.completed);
    await settle();
    expect(engine.position, length);
    // The bridge's late word, and its repeats of the end.
    platform.player.emit(
      state: ProcessingStateMessage.completed,
      position: length - const Duration(milliseconds: 4),
    );
    await settle();
    platform.player.emit(state: ProcessingStateMessage.completed);
    await settle();
    await sub.cancel();
    expect(engine.position, length);
    expect(seen, isNot(contains(Duration.zero)));
    expect(seen.last, length);
  });

  test('an end the platform keeps a position for reads as that', () async {
    // A length that was an estimate: ExoPlayer says where it stopped.
    const stopped = Duration(minutes: 2, seconds: 58);
    final engine = await ended(endPosition: stopped);
    await settle();
    expect(engine.position, stopped);
  });

  test('a seek back from the end starts nothing', () async {
    final engine = await ended(endPosition: length);
    final player = platform.player
      ..onSeek = (player, to) => player.emit(position: to);
    await settle();
    player.transport.clear();
    final playing = <bool>[];
    final sub = engine.playingStream.listen(playing.add);
    await engine.seek(back);
    await settle();
    await sub.cancel();

    expect(player.transport, [
      'pause',
      'seek 40',
    ], reason: 'paused first, or ExoPlayer plays on from the seek');
    expect(engine.playing, isFalse);
    expect(playing, isNot(contains(true)));
    expect(engine.processingState, EngineProcessingState.ready);
    expect(engine.position, back);
  });

  test('a play after it goes on from there, with no load', () async {
    final engine = await ended(endPosition: length);
    final player = platform.player
      ..onSeek = (player, to) => player.emit(position: to);
    await settle();
    await engine.seek(back);
    await settle();
    player.transport.clear();
    await engine.play();
    await settle();

    expect(player.transport, ['play']);
    expect(player.loads, 1);
    expect(engine.playing, isTrue);
  });

  test('a platform that never leaves its end is opened there', () async {
    final engine = await ended();
    await settle();
    await engine.seek(back);
    await settle();
    expect(engine.playing, isFalse);
    expect(engine.processingState, EngineProcessingState.ready);
    expect(engine.position, back);
    // The bridge's late word about the end it left.
    platform.player.emit(
      state: ProcessingStateMessage.completed,
      position: length,
    );
    await settle();
    expect(engine.position, back);
    expect(engine.processingState, EngineProcessingState.ready);

    final read = <Duration>[];
    final reader = Timer.periodic(
      const Duration(milliseconds: 1),
      (_) => read.add(engine.position),
    );
    await engine.play();
    reader.cancel();
    await settle();

    expect(platform.player.loadStarts, [null, back]);
    expect(read.toSet(), {back}, reason: 'it never reads anywhere else');
    expect(engine.playing, isTrue);
  });

  test('a replay from the end still starts at the top', () async {
    final engine = await ended();
    await settle();
    await engine.play();
    expect(platform.player.loadStarts.last, Duration.zero);
    expect(engine.playing, isTrue);
  });

  test('a seek to the end leaves the item ended', () async {
    final engine = await ended();
    await settle();
    platform.player.transport.clear();
    await engine.seek(length);
    await settle();
    expect(engine.processingState, EngineProcessingState.completed);
    expect(engine.position, length);
    expect(platform.player.transport, isEmpty);

    // And one back from it, then to the end again.
    await engine.seek(back);
    await engine.seek(length);
    await settle();
    expect(engine.processingState, EngineProcessingState.completed);
    expect(engine.position, length);
  });

  test('a seek made while a replay opens the item is where it plays', () async {
    final engine = await ended();
    await settle();
    final play = engine.play();
    await settle();
    await engine.seek(back);
    expect(engine.position, back);
    await play;
    await settle();
    expect(platform.player.loadStarts.last, Duration.zero);
    expect(platform.player.seeks.last, back);
    expect(platform.player.seeks.where((at) => at == back), hasLength(2));
    expect(engine.playing, isTrue);
  });

  test('the last of two seeks back is where it stands', () async {
    final engine = await ended();
    await settle();
    final player = platform.player;
    final gate = player.pauseGate = Completer<void>();
    final first = engine.seek(back);
    final second = engine.seek(const Duration(seconds: 50));
    gate.complete();
    await first;
    await second;
    await settle();
    expect(player.seeks.last, const Duration(seconds: 50));
    expect(engine.position, const Duration(seconds: 50));
  });

  test('a load made during one is not moved by it', () async {
    final engine = await ended();
    await settle();
    final gate = platform.player.pauseGate = Completer<void>();
    final seek = engine.seek(back);
    await pumpEventQueue();
    final load = engine.load('http://x/b.flac');
    await load;
    gate.complete();
    await seek;
    await settle();
    expect(platform.players.expand((p) => p.seeks), isNot(contains(back)));
    expect(engine.position, Duration.zero);
  });

  test('a replay that cannot load leaves the item where it stood', () async {
    final engine = await ended();
    await settle();
    platform.refuseLoads = true;
    await expectLater(engine.play(), throwsA(isA<MediaLoadException>()));
    expect(engine.position, length);
  });

  test('and where a seek had put it', () async {
    final engine = await ended();
    await settle();
    await engine.seek(back);
    platform.refuseLoads = true;
    await expectLater(engine.play(), throwsA(isA<MediaLoadException>()));
    await settle();
    expect(engine.position, back);
    platform.refuseLoads = false;
    await engine.play();
    expect(
      platform.players.expand((p) => p.loadStarts).last,
      back,
      reason: 'the next try goes on from there too',
    );
  });

  // The bridge hears of no end while paused, and mpv, told to play there,
  // plays nothing and says nothing.
  group('a paused item moved to its end', () {
    late JustAudioEngine engine;
    late int ends;

    Future<void> moved({
      TargetPlatform on = TargetPlatform.linux,
      bool paused = true,
      bool followed = false,
      Duration to = length,
      double speed = 1,
    }) async {
      debugDefaultTargetPlatformOverride = on;
      addTearDown(() => debugDefaultTargetPlatformOverride = null);
      engine = scriptedEngine();
      ends = 0;
      engine.completed.listen((_) => ends++);
      await engine.load('http://x/a.flac');
      if (followed) await engine.preloadNext('http://x/b.flac');
      await engine.setSpeed(speed);
      await engine.play();
      await settle();
      if (paused) await engine.pause();
      platform.player.onSeek = (player, at) => player.emit(position: at);
      await engine.seek(to);
      await settle();
    }

    test('has ended there, or as near it as mpv reads ahead', () async {
      await moved(to: length - const Duration(milliseconds: 180));
      expect(ends, 1);
      expect(engine.position, length);
      await moved(to: length - const Duration(milliseconds: 220));
      expect(ends, 0);
      expect(engine.processingState, EngineProcessingState.ready);
    });

    test('says so once', () async {
      await moved();
      expect(ends, 1);
      expect(engine.processingState, EngineProcessingState.completed);
      expect(engine.position, length);
      expect(engine.playing, isFalse);

      await engine.seek(length);
      await settle();
      expect(ends, 1);
    });

    test('and moved back from there into the last of it, still has', () async {
      await moved();
      await engine.seek(length - const Duration(milliseconds: 100));
      await settle();
      expect(engine.processingState, EngineProcessingState.completed);
      expect(engine.position, length);
      expect(platform.player.seeks, isEmpty);
    });

    test('has ended further off the faster it plays', () async {
      const near = Duration(milliseconds: 380);
      await moved(to: length - near);
      expect(ends, 0);
      await moved(to: length - near, speed: 2);
      expect(ends, 1);
    });

    test('is played from its top', () async {
      await moved();
      await engine.play();
      await settle();
      expect(platform.player.seeks.last, Duration.zero);
      expect(engine.playing, isTrue);
      expect(engine.processingState, EngineProcessingState.ready);
      expect(engine.position, lessThan(const Duration(seconds: 1)));
    });

    test('and from where it is taken back to', () async {
      await moved();
      await engine.seek(back);
      await settle();
      expect(engine.processingState, EngineProcessingState.ready);
      expect(engine.playing, isFalse);
      expect(engine.position, back);
      await engine.play();
      await settle();
      expect(platform.player.seeks.last, back);
      expect(engine.playing, isTrue);
      expect(ends, 1);
    });

    for (final (what, move) in <(String, Future<void> Function())>[
      ('one playing', () => moved(paused: false)),
      ('one with another behind it', () => moved(followed: true)),
      ('Android', () => moved(on: TargetPlatform.android)),
    ]) {
      test('is left to the player for $what', () async {
        await move();
        expect(ends, 0);
        expect(platform.player.seeks.last, length);
      });
    }
  });
}
