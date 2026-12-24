import 'dart:async';
import 'dart:math';

import 'package:flutter/foundation.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:just_audio_platform_interface/just_audio_platform_interface.dart';
import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

import 'deck_rig.dart';
import 'scripted_platform.dart';

/// The shared suite over a [DeckedEngine] of two fakes, on a clock the test
/// owns. [windows] says whether the decks have a gapless window of their
/// own, as the native players do; without one, every gapless seam is a
/// hand-over between the two.
class DeckedHarness extends AudioEngineHarness {
  DeckedHarness({
    required this.windows,
    this.isWeb = false,
    this.endsPaused = false,
  });

  final bool windows;
  final bool isWeb;
  final bool endsPaused;
  final _rigs = <AudioEnginePort, DeckRig>{};

  @override
  Future<AudioEnginePort> createEngine() async {
    final rig = DeckRig(mediaDuration: mediaDuration, isWeb: isWeb);
    for (final deck in rig.decks) {
      deck
        ..seams = {if (windows) SeamKind.gapless}
        ..endsPaused = endsPaused;
    }
    _rigs[rig.engine] = rig;
    return rig.engine;
  }

  @override
  String get mediaUrl => '/media/stream?pid=tr-test&mt=token';

  @override
  Duration get mediaDuration => const Duration(minutes: 2);

  @override
  Set<SeamKind> get seams => {
    SeamKind.gapless,
    SeamKind.pause,
    if (!isWeb) SeamKind.crossfade,
  };

  @override
  String? get opensAnything => 'the fake opens every URL';

  @override
  Future<void> advance(AudioEnginePort engine, Duration amount) =>
      _rigs[engine]!.elapse(amount);

  @override
  Future<void> elapse(AudioEnginePort engine, Duration wall) =>
      _rigs[engine]!.elapse(wall);

  @override
  bool get canFailPlayback => true;

  @override
  Future<void> failPlayback(AudioEnginePort engine) async =>
      _rigs[engine]!.decks.firstWhere((deck) => deck.playing).failPlayback();
}

const _length = Duration(minutes: 2);
const _one = '/one';
const _two = '/two';
const _three = '/three';

/// What the engine told its listeners, in order, and whether what it reads
/// at that moment agrees.
class _Heard {
  _Heard(this.engine) {
    _subs.addAll([
      engine.playingStream.skip(1).listen((v) => _add('playing $v')),
      engine.processingStateStream.skip(1).listen((v) => _add(v.name)),
      engine.durationStream.skip(1).listen((v) => _add('duration')),
      engine.speedStream.skip(1).listen((v) => _add('speed $v')),
      engine.itemBoundary.listen((_) => _add('boundary')),
      engine.completed.listen((_) => _add('ended')),
      engine.mediaFailed.listen((_) => _add('failed')),
      engine.playbackRefused.listen((_) => _add('refused')),
      engine.positionStream.skip(1).listen(positions.add),
    ]);
  }

  final AudioEnginePort engine;
  final _subs = <StreamSubscription<Object?>>[];
  final said = <String>[];
  final positions = <Duration>[];

  void _add(String what) => said.add(what);

  int count(String what) => said.where((s) => s == what).length;

  Future<void> cancel() async {
    for (final sub in _subs) {
      await sub.cancel();
    }
  }
}

void main() {
  runAudioEngineConformance(
    'DeckedEngine over players with a window',
    DeckedHarness(windows: true),
  );
  runAudioEngineConformance(
    'DeckedEngine over players without one',
    DeckedHarness(windows: false),
  );
  runAudioEngineConformance(
    'DeckedEngine in a browser',
    DeckedHarness(windows: false, isWeb: true),
  );
  for (final windows in [true, false]) {
    runAudioEngineConformance(
      'DeckedEngine over players that end paused, window $windows',
      DeckedHarness(windows: windows, endsPaused: true),
    );
  }

  late DeckRig rig;
  late DeckedEngine engine;

  void build({
    FakeEngine? first,
    FakeEngine? second,
    double Function(double gain)? curve,
  }) {
    rig = DeckRig(
      first: first,
      second: second,
      mediaDuration: _length,
      curve: curve,
    );
    engine = rig.engine;
    addTearDown(rig.dispose);
  }

  setUp(build);

  /// Plays [_one] from [before] its end, with [_two] behind it by [seam].
  Future<_Heard> approach(
    Seam seam, {
    Duration before = const Duration(seconds: 10),
    Duration? at,
    double? speed,
  }) async {
    await engine.load(_one, initialPosition: _length - before);
    await engine.preloadNext(
      _two,
      seam: seam,
      initialPosition: at,
      speed: speed,
    );
    await engine.play();
    await rig.elapse(Duration.zero);
    final heard = _Heard(engine);
    addTearDown(heard.cancel);
    await rig.elapse(Duration.zero);
    return heard;
  }

  const six = Seam.crossfade(Duration(seconds: 6));
  const second = Duration(seconds: 1);

  group('which deck', () {
    test('a gapless seam at the head stays on the deck playing', () async {
      await approach(const Seam.gapless());
      expect(rig.first.preloadedUrl, _two);
      expect(rig.second.loadedUrl, isNull);
      await rig.elapse(second * 11);
      expect(rig.first.loadedUrl, _two);
      expect(engine.position, second);
    });

    for (final (what, at, speed) in [
      ('its own place', const Duration(seconds: 30), null),
      ('its own speed', null, 1.5),
    ]) {
      test('a gapless one at $what is a hand-over', () async {
        final heard = await approach(
          const Seam.gapless(),
          at: at,
          speed: speed,
        );
        expect(rig.first.preloadedUrl, isNull);
        expect(rig.second.loadedUrl, _two);
        await rig.elapse(second * 11);
        expect(engine.position, (at ?? Duration.zero) + second * (speed ?? 1));
        expect(engine.speed, speed ?? 1);
        expect(heard.count('boundary'), 1);
        expect(rig.first.processingState, EngineProcessingState.idle);
      });
    }

    test(
      'so is one where the player has no window for what it holds',
      () async {
        rig.first.seams = {};
        await approach(const Seam.gapless());
        expect(rig.second.loadedUrl, _two);
        await rig.elapse(second * 11);
        expect(engine.position, second);
        expect(engine.playing, isTrue);
      },
    );

    test('an item in the window keeps the speed it was given', () async {
      await engine.load(_one, initialPosition: _length - second * 10);
      await engine.setSpeed(1.5);
      await engine.preloadNext(_two, speed: 1.5);
      expect(rig.first.preloadedUrl, _two, reason: 'at the speed playing');
      await engine.play();
      await engine.setSpeed(2);
      await rig.elapse(second * 6);
      expect(rig.first.loadedUrl, _two);
      expect(engine.speed, 1.5);
    });
  });

  group('a crossing', () {
    test('publishes the new item before it is announced', () async {
      final heard = await approach(
        const Seam.pause(second),
        at: second * 5,
        speed: 1.5,
      );
      final read = <Object?>[];
      final sub = engine.itemBoundary.listen(
        (_) => read.addAll([engine.position, engine.duration, engine.speed]),
      );
      rig.second.mediaDuration = _length;
      await rig.elapse(second * 11);
      await sub.cancel();
      expect(read, [second * 5, _length, 1.5]);
      expect(heard.said, ['duration', 'speed 1.5', 'boundary']);
    });

    // Every event of the decks reaches the engine a microtask after what it
    // tells of, and a lock screen or a checkpoint reads in between.
    for (final seam in const [
      Seam.gapless(),
      Seam.pause(Duration(seconds: 1)),
      Seam.crossfade(Duration(seconds: 6)),
    ]) {
      for (final windows in [true, false]) {
        test('by $seam ${windows ? 'in' : 'without'} a window never reads as '
            'a stop', () async {
          for (final deck in rig.decks) {
            deck.seams = {if (windows) SeamKind.gapless};
          }
          final heard = await approach(seam);
          final readings = <String>[];
          void read() =>
              readings.add('${engine.playing} ${engine.processingState.name}');
          for (final deck in rig.decks) {
            for (final stream in <Stream<Object?>>[
              deck.playingStream,
              deck.processingStateStream,
              deck.completed,
              deck.positionStream,
            ]) {
              addTearDown(stream.listen((_) => read()).cancel);
            }
          }
          for (var i = 0; i < 400; i++) {
            await rig.elapse(const Duration(milliseconds: 50));
            read();
          }
          expect(heard.count('boundary'), 1);
          expect(readings.toSet(), {'true ready'});
          expect(heard.said, ['duration', 'boundary']);
        });
      }
    }

    test('reads as the end of the item before it until it is made', () async {
      final heard = await approach(const Seam.pause(second));
      await rig.elapse(second * 10);
      final read = engine.position;
      expect(read, _length);
      expect(heard.positions.last, _length);
      expect(engine.duration, _length);
      expect(engine.bufferedPosition, _length);
    });
  });

  group('the level through a crossfade', () {
    /// Each deck's level, sampled through a fade of six seconds.
    Future<List<({double out, double into, double done})>> sampled() async {
      await rig.elapse(second * 4);
      final samples = <({double out, double into, double done})>[];
      for (var i = 0; i < 119; i++) {
        await rig.elapse(const Duration(milliseconds: 50));
        samples.add((
          out: rig.first.volume,
          into: rig.second.volume,
          done: (i + 1) / 120,
        ));
      }
      return samples;
    }

    test('is equal power throughout', () async {
      await approach(six);
      await rig.elapse(second * 4 - const Duration(milliseconds: 1));
      expect(rig.second.playing, isFalse);
      expect(rig.first.volume, 1);
      await rig.elapse(const Duration(milliseconds: 1));
      expect(rig.second.playing, isTrue);
      expect(rig.second.volume, 0);
      for (var i = 1; i < 120; i++) {
        await rig.elapse(const Duration(milliseconds: 50));
        final out = rig.first.volume;
        final into = rig.second.volume;
        expect(out * out + into * into, closeTo(1, 0.01), reason: 'step $i');
        expect(into, closeTo(sin(i / 120 * pi / 2), 0.01));
      }
      await rig.elapse(second);
      expect(rig.second.volume, 1);
      expect(rig.first.playing, isFalse);
      expect(rig.first.processingState, EngineProcessingState.idle);
    });

    test('carries the level the listener set, and their duck', () async {
      await engine.setVolume(0.5);
      await approach(six);
      rig.focus.say(AudioFocusChange.duckBegan);
      for (final s in await sampled()) {
        expect(s.out, closeTo(0.25 * cos(s.done * pi / 2), 0.005));
        expect(s.into, closeTo(0.25 * sin(s.done * pi / 2), 0.005));
      }
      expect(engine.volume, 0.5);
      rig.focus.say(AudioFocusChange.duckEnded);
      await rig.elapse(second);
      expect(rig.second.volume, 0.5);
    });

    test('goes through the curve of a player that cubes its volume', () async {
      double cubed(double v) => v * v * v;
      build(curve: (gain) => pow(gain, 1 / 3).toDouble());
      await engine.setVolume(0.5);
      await approach(six);
      expect(rig.first.volume, 0.5, reason: 'the listener\'s own, as it was');
      final whole = cubed(0.5);
      for (final s in await sampled()) {
        expect(cubed(s.out) / whole, closeTo(cos(s.done * pi / 2), 0.01));
        expect(cubed(s.into) / whole, closeTo(sin(s.done * pi / 2), 0.01));
      }
    });

    test('knows which players cube theirs', () {
      addTearDown(() => debugDefaultTargetPlatformOverride = null);
      for (final (platform, set) in [
        (TargetPlatform.linux, 0.5),
        (TargetPlatform.windows, 0.5),
        (TargetPlatform.android, 0.125),
      ]) {
        debugDefaultTargetPlatformOverride = platform;
        expect(platformVolumeFor(0.125), closeTo(set, 1e-9));
        expect(platformVolumeFor(1), 1);
        expect(platformVolumeFor(0), 0);
      }
    });

    test('follows the listener who turns it down meanwhile', () async {
      await approach(six);
      await rig.elapse(second * 7);
      final levels = <double>[];
      final sub = engine.volumeStream.listen(levels.add);
      await engine.setVolume(0.2);
      final (out, into) = (rig.first.volume, rig.second.volume);
      expect(out * out + into * into, closeTo(0.04, 0.001));
      await rig.elapse(second * 4);
      await sub.cancel();
      expect(rig.second.volume, 0.2);
      expect(levels, [1, 0.2]);
    });

    test('a level the player refuses leaves the one it had', () async {
      await engine.load(_one);
      await engine.setVolume(0.6);
      rig.first.failNextSetVolume = true;
      await expectLater(engine.setVolume(0.3), throwsA(isA<VolumeRefused>()));
      expect(engine.volume, 0.6);
      expect(await engine.volumeStream.first, 0.6);
      await engine.setVolume(0.3);
      expect(engine.volume, 0.3);
      expect(rig.first.volume, 0.3);
    });

    test('the deck left comes back to full only once it is stopped', () async {
      final first = _Watched(mediaDuration: _length);
      build(first: first);
      await approach(six);
      // Cut off by a seek, so there is a tail left to be heard.
      await rig.elapse(second * 7);
      await engine.seek(second * 40);
      await rig.elapse(second);
      expect(first.volume, 1);
      expect(first.writes.last, (1, false));
      expect([
        for (final (level, playing) in first.writes)
          if (playing) level,
      ], everyElement(lessThan(1)));
    });

    test('an item shorter than three fades shortens it', () async {
      rig.second.mediaDuration = second * 9;
      await approach(six);
      await rig.elapse(second * 7 - const Duration(milliseconds: 10));
      expect(rig.second.playing, isFalse);
      await rig.elapse(const Duration(milliseconds: 20));
      expect(rig.second.playing, isTrue);
      await rig.elapse(second * 3);
      expect(rig.second.volume, 1);
    });

    test('a seek into the overlap fades over what is left', () async {
      final heard = await approach(six, before: second * 60);
      await engine.seek(_length - second * 2);
      await rig.elapse(Duration.zero);
      expect(heard.count('boundary'), 1);
      await rig.elapse(second);
      expect(rig.first.volume, closeTo(sqrt1_2, 0.01));
      expect(rig.second.volume, closeTo(sqrt1_2, 0.01));
    });

    test('media of no known length joins at its end', () async {
      final first = _NoLength(mediaDuration: _length);
      build(first: first);
      final heard = await approach(six);
      await rig.elapse(second * 9);
      expect(heard.count('boundary'), 0);
      await rig.elapse(second * 2);
      expect(heard.count('boundary'), 1);
      expect(rig.second.volume, 1);
    });

    test('waits for a player that stood still without a word', () async {
      final first = _Stalls(mediaDuration: _length);
      build(first: first);
      final heard = await approach(six);
      first.stalled = true;
      await rig.elapse(second * 2);
      first.stalled = false;
      await rig.elapse(second * 3);
      expect(heard.count('boundary'), 0);
      await rig.elapse(second + const Duration(milliseconds: 20));
      expect(heard.count('boundary'), 1);
    });

    test('runs from where the item is, however it got there', () async {
      final heard = await approach(six, before: second * 20);
      await rig.elapse(second * 5);
      // Waiting for data: nothing passes, and the crossing moves with it.
      rig.first.buffer();
      await rig.elapse(second * 30);
      expect(heard.count('boundary'), 0);
      rig.first.buffer(on: false);
      await rig.elapse(second * 8);
      expect(heard.count('boundary'), 0);
      await engine.setSpeed(2);
      await rig.elapse(const Duration(milliseconds: 600));
      expect(
        heard.count('boundary'),
        1,
        reason: '7 s left, at twice the speed',
      );
    });
  });

  group('an end the player says early', () {
    // mpv says an item ended as its decoder runs dry, with its output still
    // to be heard.
    const drain = Duration(milliseconds: 320);

    test('has the silence start when the last of it is heard', () async {
      build(first: EarlyEnd(drain, mediaDuration: _length - drain));
      final heard = await approach(const Seam.pause(second));
      await rig.elapse(second * 10 - drain);
      expect(rig.first.processingState, EngineProcessingState.completed);
      expect(engine.playing, isTrue);
      expect(engine.position, _length);
      await rig.elapse(drain + second - const Duration(milliseconds: 10));
      expect(heard.count('boundary'), 0);
      await rig.elapse(const Duration(milliseconds: 20));
      expect(heard.count('boundary'), 1);
    });

    test('has a hand-over wait for it', () async {
      build(first: EarlyEnd(drain, mediaDuration: _length - drain));
      rig.first.seams = {};
      final heard = await approach(const Seam.gapless());
      await rig.elapse(second * 10 - const Duration(milliseconds: 10));
      expect(heard.count('boundary'), 0);
      await rig.elapse(const Duration(milliseconds: 20));
      expect(heard.count('boundary'), 1);
    });

    test('waits half a second at most for a length that was wrong', () async {
      build(first: EarlyEnd(second * 8, mediaDuration: _length - second * 8));
      rig.first.seams = {};
      final heard = await approach(const Seam.gapless());
      await rig.elapse(second * 2 + const Duration(milliseconds: 490));
      expect(heard.count('boundary'), 0);
      await rig.elapse(const Duration(milliseconds: 20));
      expect(heard.count('boundary'), 1);
    });

    test('does not count time spent paused before it', () async {
      build(first: EarlyEnd(drain, mediaDuration: _length - drain));
      final heard = await approach(const Seam.pause(second), before: second);
      await rig.elapse(const Duration(milliseconds: 500));
      await engine.pause();
      await rig.elapse(second * 30);
      await engine.play();
      await rig.elapse(
        const Duration(milliseconds: 500) +
            second -
            const Duration(milliseconds: 10),
      );
      expect(heard.count('boundary'), 0);
      await rig.elapse(const Duration(milliseconds: 20));
      expect(heard.count('boundary'), 1);
    });
  });

  group('what cannot follow', () {
    for (final seam in const [
      Seam.pause(Duration(seconds: 1)),
      Seam.crossfade(Duration(seconds: 6)),
    ]) {
      test('$seam: an item still opening at the end is let go', () async {
        await engine.load(_one, initialPosition: _length - second * 2);
        final gate = rig.second.loadGate = Completer<void>();
        final prepared = engine.preloadNext(_two, seam: seam);
        await engine.play();
        final heard = _Heard(engine);
        addTearDown(heard.cancel);
        await rig.elapse(second * 3);
        expect(heard.said, ['ended', 'playing false', 'completed']);
        await prepared;
        gate.complete();
        await rig.elapse(second * 3);
        expect(heard.count('boundary'), 0);
        expect(rig.second.processingState, EngineProcessingState.idle);
      });

      test('$seam: an item that will not open is let go', () async {
        await engine.load(_one, initialPosition: _length - second * 2);
        rig.second.failNextLoad = true;
        await engine.preloadNext(_two, seam: seam);
        await engine.play();
        final heard = _Heard(engine);
        addTearDown(heard.cancel);
        await rig.elapse(second * 3);
        expect(heard.count('ended'), 1);
        expect(heard.count('boundary'), 0);
        expect(heard.count('failed'), 0, reason: 'it is not the loaded item');
      });

      test('$seam: an item that fails while it waits is let go', () async {
        final heard = await approach(seam);
        rig.second.failPlayback();
        await rig.elapse(second * 11);
        expect(heard.count('failed'), 0);
        expect(heard.count('boundary'), 0);
        expect(heard.count('ended'), 1);
        expect(engine.playing, isFalse);
      });
    }

    test('one that fails in the silence leaves the end', () async {
      final heard = await approach(const Seam.pause(second));
      await rig.elapse(second * 10 + const Duration(milliseconds: 300));
      expect(engine.playing, isTrue);
      rig.second.failPlayback();
      await rig.elapse(second);
      expect(heard.said, ['ended', 'playing false', 'completed']);
    });

    test('the next can be prepared after one was let go', () async {
      await engine.load(_one, initialPosition: _length - second * 20);
      rig.second.failNextLoad = true;
      await engine.preloadNext(_two, seam: const Seam.pause(second));
      await engine.preloadNext(_three, seam: const Seam.pause(second));
      await engine.play();
      await rig.elapse(second * 22);
      expect(rig.second.loadedUrl, _three);
      expect(engine.playing, isTrue);
    });
  });

  test('nothing is prepared before there is an item to follow', () async {
    await engine.preloadNext(_two, seam: six);
    expect(rig.second.loadedUrls, isEmpty);
    rig.first.failNextLoad = true;
    await expectLater(engine.load(_one), throwsA(isA<MediaLoadException>()));
    await engine.preloadNext(_two, seam: six);
    expect(rig.second.loadedUrls, isEmpty);
  });

  group('a deck still busy', () {
    test('is waited for: a track shorter than the lead', () async {
      await approach(six);
      await rig.elapse(second * 5);
      expect(rig.second.playing && rig.first.playing, isTrue);
      var ready = false;
      final prepared = engine
          .preloadNext(_three, seam: six)
          .then((_) => ready = true);
      await rig.elapse(second * 4);
      expect(rig.first.loadedUrl, _one, reason: 'still fading out');
      expect(ready, isFalse);
      await rig.elapse(second * 2);
      await prepared;
      expect(rig.first.loadedUrl, _three);
      expect(rig.first.playing, isFalse);
      expect(rig.second.volume, 1);
      // And that one is crossed into in its turn.
      await engine.seek(_length - second * 7);
      await rig.elapse(second * 8);
      expect(engine.position, second * 7);
      expect(rig.first.volume, 1);
    });

    test('a newer item overtakes one waiting for it', () async {
      await approach(six);
      await rig.elapse(second * 5);
      final waiting = engine.preloadNext(_three, seam: six);
      await rig.elapse(Duration.zero);
      final newer = engine.preloadNext('/four', seam: six);
      await waiting;
      expect(rig.first.loadedUrl, _one, reason: 'let go at once');
      await rig.elapse(second * 6);
      await newer;
      expect(rig.first.loadedUrls, [_one, '/four']);
    });

    test('clearing does too, and lets the fade play out', () async {
      final heard = await approach(six);
      await rig.elapse(second * 5);
      final waiting = engine.preloadNext(_three, seam: six);
      await engine.clearPreload();
      await waiting;
      expect(rig.first.playing, isTrue);
      await rig.elapse(second * 6);
      expect(rig.first.loadedUrls, [_one]);
      expect(rig.first.playing, isFalse);
      expect(heard.count('ended'), 0);
    });

    test('a newer item overtakes one still opening', () async {
      await engine.load(_one, initialPosition: _length - second * 20);
      final gate = rig.second.loadGate = Completer<void>();
      final opening = engine.preloadNext(_two, seam: six);
      await rig.elapse(Duration.zero);
      final newer = engine.preloadNext(_three, seam: six);
      await opening;
      gate.complete();
      await newer;
      await engine.play();
      await rig.elapse(second * 15);
      expect(rig.second.loadedUrl, _three);
      expect(rig.second.playing, isTrue);
    });

    test('a player that never lets an item go is not waited for', () async {
      build(second: _Hangs(mediaDuration: _length));
      await engine.load(_one, initialPosition: _length - second * 20);
      await engine.preloadNext(_two, seam: six);
      (rig.second as _Hangs).hang = Completer<void>();
      final cleared = engine.clearPreload();
      await rig.elapse(second * 3);
      await cleared;
      await engine.preloadNext(_three, seam: six);
      expect(rig.second.loadedUrl, _three);
    });
  });

  // A player's end is on its way here as an event for a moment, and code
  // that runs in that moment acts on an item that has ended.
  group('before the end has been heard of', () {
    const moment = Duration(milliseconds: 10);

    /// Plays to the end of the item, and into the moment.
    Future<void> end() async {
      await rig.elapse(second * 10 - moment);
      rig.first.advance(moment);
      expect(rig.first.processingState, EngineProcessingState.completed);
    }

    test('a pause holds the silence', () async {
      final heard = await approach(const Seam.pause(second));
      await end();
      await engine.pause();
      expect(engine.playing, isFalse);
      await rig.elapse(second * 5);
      expect(heard.count('boundary'), 0);
      expect(heard.count('playing true'), 0);
      await engine.play();
      await rig.elapse(second + moment);
      expect(heard.count('boundary'), 1);
    });

    test('a seek takes the item up again', () async {
      final heard = await approach(const Seam.pause(second));
      await end();
      await engine.seek(second * 30);
      await rig.elapse(second);
      expect(engine.playing, isTrue);
      expect(engine.position, second * 31);
      expect(heard.said, isEmpty);
    });

    test('a clear leaves the end', () async {
      final heard = await approach(const Seam.pause(second));
      await end();
      await engine.clearPreload();
      await rig.elapse(second * 3);
      expect(heard.said, ['ended', 'playing false', 'completed']);
    });

    test('a play of the last item is a replay, its end told', () async {
      await engine.load(_one, initialPosition: _length - second * 10);
      await engine.play();
      final heard = _Heard(engine);
      addTearDown(heard.cancel);
      await rig.elapse(Duration.zero);
      await end();
      await engine.play();
      await rig.elapse(second);
      expect(heard.count('ended'), 1);
      expect(engine.playing, isTrue);
      expect(engine.position, second);
    });

    for (final act in ['load', 'stop']) {
      test('a $act leaves nothing of it', () async {
        final heard = await approach(const Seam.pause(second));
        await end();
        await (act == 'load' ? engine.load(_three) : engine.stop());
        await rig.elapse(second * 3);
        expect(heard.count('ended'), 0);
        expect(heard.count('boundary'), 0);
        expect(engine.playing, isFalse);
      });
    }
  });

  // Over just_audio itself, whose player the desktops leave in its ended
  // state through a seek.
  group('an end while paused', () {
    late ScriptedPlatform platform;
    late List<String> said;

    Future<void> playing(Seam seam) async {
      JustAudioPlatform.instance = platform = ScriptedPlatform();
      engine = DeckedEngine.withDecks(
        JustAudioEngine.deck(),
        JustAudioEngine.deck(),
        focus: FakeAudioFocus(),
      );
      addTearDown(engine.dispose);
      said = [];
      engine.itemBoundary.listen((_) => said.add('boundary'));
      engine.completed.listen((_) => said.add('completed'));
      await engine.load('http://x/a.flac');
      // Not at its head, so that a join is a hand-over too.
      await engine.preloadNext(
        'http://x/b.flac',
        seam: seam,
        initialPosition: second,
      );
      await engine.play();
      await settle();
    }

    Future<void> ended() async {
      platform.players.first.emit(state: ProcessingStateMessage.completed);
      await settle();
    }

    Future<void> passes() =>
        Future<void>.delayed(const Duration(milliseconds: 300));

    for (final seam in const [
      Seam.pause(Duration(milliseconds: 60)),
      Seam.gapless(),
      Seam.crossfade(Duration(seconds: 6)),
    ]) {
      test('waits for a play: $seam', () async {
        await playing(seam);
        await engine.pause();
        await ended();
        await passes();
        expect(said, isEmpty);
        expect(engine.playing, isFalse);
        expect(engine.processingState, EngineProcessingState.ready);

        await engine.play();
        expect(engine.playing, isTrue);
        await passes();
        expect(said, ['boundary']);
      });
    }

    test('is met again where a seek back and one to the end, both paused, '
        'left no word of it', () async {
      await playing(const Seam.pause(Duration(milliseconds: 60)));
      await ended();
      await engine.pause();
      await engine.seek(second * 60);
      await settle();
      await engine.seek(engine.duration!);
      await passes();
      expect(said, isEmpty);
      expect(engine.playing, isFalse);

      await engine.play();
      await passes();
      expect(said, ['boundary']);
    });

    test('and with nothing to follow, is the end of the queue again', () async {
      await playing(const Seam.gapless());
      await engine.clearPreload();
      await ended();
      expect(said, ['completed']);
      await engine.seek(second * 60);
      await settle();
      await engine.seek(engine.duration!);
      await settle();
      expect(said, ['completed', 'completed']);
    });
  });

  group('a paused item moved to its end, on a player that ends it there', () {
    setUp(() {
      rig.first.endsPaused = true;
      rig.second.endsPaused = true;
    });

    test('reads paused before that end has been heard of', () async {
      await approach(const Seam.pause(second));
      await engine.pause();
      final moving = engine.seek(_length);
      expect(rig.first.processingState, EngineProcessingState.completed);
      expect(engine.playing, isFalse);
      expect(engine.processingState, EngineProcessingState.ready);
      await moving;
    });

    test('asks for the output again, played before that too', () async {
      await approach(const Seam.pause(second));
      await engine.pause();
      final asked = rig.focus.activations;
      unawaited(engine.seek(_length));
      await engine.play();
      expect(rig.focus.activations, asked + 1);
      await rig.elapse(second + const Duration(milliseconds: 100));
      expect(rig.second.playing, isTrue);
    });

    test('starts nothing after a start the browser refused', () async {
      await approach(const Seam.pause(second));
      await engine.pause();
      rig.first.refuseNextPlay = true;
      await engine.play();
      await rig.elapse(Duration.zero);
      expect(engine.playing, isFalse);
      await engine.seek(_length);
      await rig.elapse(second * 3);
      expect(rig.second.playing, isFalse);
    });

    test('starts nothing where the queue had ended before it', () async {
      await engine.load(_one, initialPosition: _length - second);
      await engine.play();
      await rig.elapse(second * 2);
      expect(engine.processingState, EngineProcessingState.completed);

      await engine.seek(_length - second * 20);
      await engine.preloadNext(_two, seam: const Seam.pause(second));
      await engine.seek(_length);
      await rig.elapse(second * 3);
      expect(engine.playing, isFalse);
      expect(rig.second.playing, isFalse);
      await engine.play();
      await rig.elapse(second * 2);
      expect(rig.second.playing, isTrue);
    });

    for (final (how, refuse) in <(String, void Function())>[
      ('turned down', () => rig.focus.grant = false),
      (
        'failed',
        () =>
            rig.focus.gate = Completer<void>()..completeError(StateError('no')),
      ),
    ]) {
      test('starts nothing after a start that was $how', () async {
        await approach(const Seam.pause(second));
        await engine.pause();
        refuse();
        await engine.play();
        rig.focus.grant = true;
        expect(engine.playing, isFalse);

        await engine.seek(_length);
        await rig.elapse(second * 3);
        expect(engine.playing, isFalse);
        expect(rig.second.playing, isFalse);
      });
    }
  });

  group('the hand on the transport', () {
    test('a pause in a fade holds both decks, and a play goes on', () async {
      final heard = await approach(six);
      await rig.elapse(second * 7);
      await engine.pause();
      expect(rig.first.playing || rig.second.playing, isFalse);
      final levels = (rig.first.volume, rig.second.volume);
      await rig.elapse(second * 30);
      expect((rig.first.volume, rig.second.volume), levels);
      await engine.play();
      expect(rig.first.playing && rig.second.playing, isTrue);
      await rig.elapse(second * 3 - const Duration(milliseconds: 100));
      expect(rig.first.playing, isTrue);
      await rig.elapse(second);
      expect(rig.first.playing, isFalse);
      expect(rig.second.volume, 1);
      expect(engine.position, second * 6 + const Duration(milliseconds: 900));
      expect(heard.count('playing false'), 1);
      expect(heard.count('playing true'), 1);
    });

    test('a play does not bring back an item that ended in its fade', () async {
      // The player says the end early, so a pause can land between that and
      // the end of the fade.
      build(
        first: EarlyEnd(
          const Duration(milliseconds: 320),
          mediaDuration: _length - const Duration(milliseconds: 320),
        ),
      );
      await approach(six);
      await rig.elapse(second * 10 - const Duration(milliseconds: 200));
      expect(rig.first.processingState, EngineProcessingState.completed);
      await engine.pause();
      await engine.play();
      expect(rig.first.playing, isFalse);
      expect(rig.first.playCalls, 1);
    });

    test('a seek in a fade silences the item left at once', () async {
      await approach(six);
      await rig.elapse(second * 7);
      final seek = engine.seek(second * 40);
      expect(rig.first.playing, isFalse);
      await seek;
      expect(rig.second.position, second * 40);
      expect(rig.second.volume, 1);
      expect(rig.second.playing, isTrue);
      expect(rig.first.position, isNot(second * 40));
    });

    for (final (name, wall) in [
      ('a fade', const Duration(seconds: 7)),
      ('a silence', const Duration(milliseconds: 10300)),
    ]) {
      final seam = name == 'a fade' ? six : const Seam.pause(second);

      test(
        'a load in $name silences both before anything is awaited',
        () async {
          final heard = await approach(seam);
          await rig.elapse(wall);
          final load = engine.load(_three);
          expect(rig.first.playing || rig.second.playing, isFalse);
          expect(engine.playing, isFalse);
          await load;
          await engine.play();
          await rig.elapse(second * 10);
          final deck = rig.holding(_three);
          expect(deck.volume, 1);
          expect(engine.position, second * 10);
          expect(rig.decks.where((d) => d.playing), [deck]);
          expect(heard.count('ended'), 0);
          expect(rig.timersRunning, isEmpty);
        },
      );

      test('a stop in $name does, and a play brings back one item', () async {
        final heard = await approach(seam);
        await rig.elapse(wall);
        final loaded = seam == six ? rig.second : rig.first;
        final crossings = heard.count('boundary');
        final stop = engine.stop();
        expect(rig.first.playing || rig.second.playing, isFalse);
        await stop;
        expect(engine.processingState, EngineProcessingState.idle);
        await rig.elapse(second * 10);
        await engine.play();
        expect(rig.decks.where((d) => d.playing), [loaded]);
        expect(loaded.volume, 1);
        await rig.elapse(second);
        expect(heard.count('boundary'), crossings);
      });
    }

    test('a seek in a silence plays on from there without a stop', () async {
      final heard = await approach(const Seam.pause(second));
      await rig.elapse(const Duration(milliseconds: 10300));
      await engine.seek(second * 30);
      expect(engine.position, second * 30);
      await rig.elapse(second);
      expect(engine.position, second * 31);
      expect(heard.said, isEmpty);
      await rig.elapse(second * 90);
      expect(heard.said, ['duration', 'boundary'], reason: 'still behind it');
    });

    test('a seek in a paused silence starts nothing', () async {
      await approach(const Seam.pause(second));
      await rig.elapse(const Duration(milliseconds: 10300));
      await engine.pause();
      await engine.seek(second * 30);
      await rig.elapse(second * 3);
      expect(engine.position, second * 30);
      expect(engine.playing, isFalse);
      await engine.play();
      await rig.elapse(second);
      expect(engine.position, second * 31);
    });

    test('a seek to the end in a silence leaves it running', () async {
      final heard = await approach(const Seam.pause(second));
      await rig.elapse(const Duration(milliseconds: 10300));
      await engine.seek(_length);
      expect(engine.position, _length);
      expect(engine.playing, isTrue);
      await rig.elapse(const Duration(milliseconds: 710));
      expect(heard.count('boundary'), 1);
    });

    test('a pause while a replay opens the item stands', () async {
      final first = _SlowReplay(mediaDuration: _length);
      build(first: first);
      await engine.load(_one, initialPosition: _length - second);
      await engine.play();
      await rig.elapse(second * 2);
      final gate = first.opening = Completer<void>();
      final play = engine.play();
      await rig.elapse(Duration.zero);
      expect(engine.playing, isTrue);
      await engine.pause();
      gate.complete();
      await play;
      await rig.elapse(second);
      expect(engine.playing, isFalse);
      expect(first.playing, isFalse);
    });

    test('a pause as a seek takes the item up again stands', () async {
      await approach(const Seam.pause(second));
      await rig.elapse(const Duration(milliseconds: 10300));
      final seek = engine.seek(second * 30);
      await engine.pause();
      await seek;
      await rig.elapse(second * 3);
      expect(engine.playing, isFalse);
      expect(engine.position, second * 30);
    });

    test('a speed set carries to an item given none of its own', () async {
      await approach(const Seam.pause(second));
      await engine.setSpeed(2);
      expect(rig.second.speed, 2);
      await rig.elapse(second * 7);
      expect(engine.speed, 2);
      expect(engine.position, second * 2);
    });

    test('and not to one given its own', () async {
      await approach(const Seam.pause(second), speed: 1.25);
      await engine.setSpeed(2);
      expect(rig.second.speed, 1.25);
      await rig.elapse(second * 6);
      expect(engine.speed, 1.25);
    });

    test('nor to one on its way out', () async {
      await approach(six);
      await rig.elapse(second * 5);
      await engine.setSpeed(2);
      expect(rig.first.speed, 1);
      expect(rig.second.speed, 2);
    });

    test('nothing of a fade is told of the item left', () async {
      final heard = await approach(six);
      await rig.elapse(second * 5);
      rig.first.failPlayback();
      await rig.elapse(second * 10);
      expect(heard.said, ['duration', 'boundary']);
      expect(engine.playing, isTrue);
      expect(rig.second.volume, 1);
    });

    test('the loaded item failing in a fade stops both', () async {
      final heard = await approach(six);
      await rig.elapse(second * 5);
      rig.second.failPlayback();
      await rig.elapse(Duration.zero);
      expect(heard.count('failed'), 1);
      expect(engine.playing, isFalse);
      expect(rig.first.playing, isFalse);
    });
  });

  test('a silence held at an end is not left by a move into the last of it '
      'a player reads at once', () async {
    debugDefaultTargetPlatformOverride = TargetPlatform.linux;
    addTearDown(() => debugDefaultTargetPlatformOverride = null);
    final platform = JustAudioPlatform.instance = ScriptedPlatform();
    engine = DeckedEngine.withDecks(
      JustAudioEngine.deck(),
      JustAudioEngine.deck(),
      focus: FakeAudioFocus(),
    );
    addTearDown(engine.dispose);
    var crossings = 0;
    engine.itemBoundary.listen((_) => crossings++);
    await engine.load('http://x/a.flac');
    await engine.preloadNext(
      'http://x/b.flac',
      seam: const Seam.pause(Duration(milliseconds: 60)),
    );
    await engine.seek(engine.duration!);
    await settle();
    await engine.seek(engine.duration! - const Duration(milliseconds: 100));
    await settle();
    expect(engine.playing, isFalse);
    await engine.play();
    await Future<void>.delayed(const Duration(milliseconds: 200));
    expect(crossings, 1);
    expect(platform.players.first.transport, isNot(contains('play')));
  });

  group('the audio session', () {
    test('a call that ends after the queue has starts nothing again', () async {
      await approach(const Seam.pause(second));
      await rig.elapse(second * 10 + const Duration(milliseconds: 300));
      rig.focus.say(AudioFocusChange.interrupted);
      await rig.elapse(second * 5);
      expect(engine.playing, isFalse);
      await engine.clearPreload();
      await rig.elapse(Duration.zero);
      rig.focus.say(AudioFocusChange.interruptionEnded);
      await rig.elapse(second * 2);
      expect(engine.playing, isFalse);
    });

    test('is asked for before a start', () async {
      await engine.load(_one);
      final gate = rig.focus.gate = Completer<void>();
      final heard = _Heard(engine);
      addTearDown(heard.cancel);
      final play = engine.play();
      await rig.elapse(Duration.zero);
      expect(engine.playing, isTrue, reason: 'the start is taken');
      expect(rig.first.playing, isFalse, reason: 'and waits for the session');
      gate.complete();
      await play;
      expect(rig.first.playing, isTrue);
      expect(heard.said, ['playing true']);
    });

    test('refused, the start is taken back and nothing is said', () async {
      await engine.load(_one);
      rig.focus.grant = false;
      final heard = _Heard(engine);
      addTearDown(heard.cancel);
      await engine.play();
      await rig.elapse(Duration.zero);
      expect(engine.playing, isFalse);
      expect(rig.first.playCalls, 0);
      expect(heard.said, ['playing true', 'playing false']);
    });

    for (final act in ['pause', 'stop', 'load']) {
      test('a $act made while it is asked wins', () async {
        await engine.load(_one);
        final gate = rig.focus.gate = Completer<void>();
        final play = engine.play();
        await switch (act) {
          'pause' => engine.pause(),
          'stop' => engine.stop(),
          _ => engine.load(_two),
        };
        gate.complete();
        await play;
        await rig.elapse(second);
        expect(engine.playing, isFalse);
        expect(rig.first.playCalls, 0);
      });
    }

    Future<void> interrupt() async {
      rig.focus.say(AudioFocusChange.interrupted);
      await rig.elapse(Duration.zero);
    }

    Future<void> over({bool resume = true}) async {
      rig.focus.say(
        resume
            ? AudioFocusChange.interruptionEnded
            : AudioFocusChange.interruptionEndedForGood,
      );
      await rig.elapse(Duration.zero);
    }

    for (final (moment, wall, decks) in [
      ('before a fade', const Duration(seconds: 2), 1),
      ('in a fade', const Duration(seconds: 7), 2),
      ('just after a fade', const Duration(milliseconds: 10100), 1),
    ]) {
      test('an interruption $moment pauses what sounds and brings it '
          'back', () async {
        await approach(six);
        await rig.elapse(wall);
        final sounding = rig.decks.where((d) => d.playing).toList();
        expect(sounding, hasLength(decks));
        await interrupt();
        expect(engine.playing, isFalse);
        expect(rig.decks.where((d) => d.playing), isEmpty);
        await rig.elapse(second * 20);
        await over();
        expect(engine.playing, isTrue);
        expect(rig.decks.where((d) => d.playing), sounding);
      });
    }

    test('one in a silence holds what is left of it', () async {
      final heard = await approach(const Seam.pause(second));
      await rig.elapse(const Duration(milliseconds: 10300));
      await interrupt();
      expect(engine.playing, isFalse);
      await rig.elapse(second * 20);
      expect(heard.count('boundary'), 0);
      await over();
      expect(engine.playing, isTrue);
      await rig.elapse(const Duration(milliseconds: 690));
      expect(heard.count('boundary'), 0);
      await rig.elapse(const Duration(milliseconds: 20));
      expect(heard.count('boundary'), 1);
    });

    test('a pause pressed meanwhile stays', () async {
      await approach(six);
      await rig.elapse(second * 7);
      await interrupt();
      await engine.pause();
      await over();
      await rig.elapse(second);
      expect(engine.playing, isFalse);
    });

    test('so does a load, which nothing then starts', () async {
      await approach(six);
      await rig.elapse(second * 7);
      await interrupt();
      await engine.load(_three);
      await over();
      expect(engine.playing, isFalse);
    });

    test('one that ends for good brings nothing back', () async {
      await approach(six);
      await interrupt();
      await over(resume: false);
      await over();
      expect(engine.playing, isFalse);
    });

    test('one while nothing plays brings nothing back', () async {
      await engine.load(_one);
      await interrupt();
      await over();
      expect(engine.playing, isFalse);
    });

    test('headphones pulled out in a fade pause both', () async {
      await approach(six);
      await rig.elapse(second * 7);
      rig.focus.say(AudioFocusChange.becameNoisy);
      await rig.elapse(second);
      expect(engine.playing, isFalse);
      expect(rig.decks.where((d) => d.playing), isEmpty);
      await over();
      expect(engine.playing, isFalse, reason: 'it was no interruption');
    });

    test('a duck ends with the interruption that replaced it', () async {
      // Android then says only that the interruption is over.
      await engine.load(_one);
      await engine.setVolume(0.8);
      await engine.play();
      rig.focus.say(AudioFocusChange.duckBegan);
      await rig.elapse(Duration.zero);
      expect(rig.first.volume, 0.4);
      expect(engine.volume, 0.8);
      await interrupt();
      await over();
      expect(engine.playing, isTrue);
      expect(rig.first.volume, 0.8);
    });

    test('an end of a duck that never began raises nothing', () async {
      await engine.load(_one);
      await engine.setVolume(0.4);
      rig.focus.say(AudioFocusChange.duckEnded);
      await rig.elapse(Duration.zero);
      expect(rig.first.volume, 0.4);
    });
  });
}

/// A player that notes each volume it is set to and whether it was playing.
class _Watched extends FakeEngine {
  _Watched({required super.mediaDuration});

  final writes = <(double, bool)>[];

  @override
  Future<void> setVolume(double volume) {
    writes.add((volume, playing));
    return super.setVolume(volume);
  }
}

/// A player that takes its time to open an ended item again, as mpv does.
class _SlowReplay extends FakeEngine {
  _SlowReplay({required super.mediaDuration});

  Completer<void>? opening;

  @override
  Future<void> play() async {
    final held = opening;
    opening = null;
    await held?.future;
    await super.play();
  }
}

/// A player whose media can stand still with nothing said.
class _Stalls extends FakeEngine {
  _Stalls({required super.mediaDuration});

  bool stalled = false;

  @override
  void advance(Duration amount, {bool coarse = false}) {
    if (!stalled) super.advance(amount, coarse: coarse);
  }
}

/// Media whose length nobody knows.
class _NoLength extends FakeEngine {
  _NoLength({required super.mediaDuration});

  @override
  Duration? get duration => null;
}

/// A player whose stop can be held.
class _Hangs extends FakeEngine {
  _Hangs({required super.mediaDuration});

  Completer<void>? hang;

  @override
  Future<void> stop() async {
    await super.stop();
    final held = hang;
    hang = null;
    await held?.future;
  }
}
