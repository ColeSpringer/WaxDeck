import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

import 'deck_rig.dart';

const _length = Duration(minutes: 2);
const _second = Duration(seconds: 1);
const _tick = Duration(milliseconds: 10);
const _one = '/one';
const _two = '/two';
const _three = '/three';

/// What a [DeckedEngine] does for the sake of a browser: which plays Safari
/// allows, and what a background tab's timers are good for.
void main() {
  late DeckRig rig;
  late DeckedEngine engine;
  late _Noted first;
  late _Noted second;
  late List<String> said;
  late int crossings;
  late int ends;

  void build({
    bool isWeb = true,
    FutureOr<bool> keepsLevel = true,
    Duration? early,
  }) {
    said = [];
    crossings = 0;
    ends = 0;
    first = _Noted('one', said, early: early ?? Duration.zero);
    second = _Noted('two', said);
    for (final deck in [first, second]) {
      deck.seams = {};
    }
    rig = DeckRig(
      first: first,
      second: second,
      isWeb: isWeb,
      keepsLevel: keepsLevel,
    );
    engine = rig.engine;
    engine.itemBoundary.listen((_) {
      crossings++;
      said.add('boundary');
    });
    engine.completed.listen((_) => ends++);
    engine.playbackRefused.listen((_) => said.add('refused'));
    addTearDown(rig.dispose);
  }

  setUp(build);

  /// Plays [_one] from ten seconds before its end, with [_two] behind it.
  Future<void> approach(Seam seam) async {
    await engine.load(_one, initialPosition: _length - _second * 10);
    await engine.preloadNext(_two, seam: seam);
    await engine.play();
    await rig.elapse(Duration.zero);
  }

  for (final isWeb in [true, false]) {
    final where = isWeb ? 'in a browser' : 'on a native player';

    test(
      'the item waiting is given its level before the silence, $where',
      () async {
        build(isWeb: isWeb);
        await engine.setVolume(0.6);
        await approach(const Seam.pause(_second));
        expect(second.volume, 0);
        // Nor does the listener's own hand on it raise what waits.
        await engine.setVolume(0.8);
        expect(second.volume, 0);
        said.clear();

        await rig.elapse(_second * 10 - _tick);
        expect(said, isEmpty);
        await rig.elapse(_tick * 2);
        expect(said, ['two at 0.8'], reason: 'as the one before it ends');
        await rig.elapse(_second);
        expect(said.take(2), ['two at 0.8', 'two plays']);
        expect(crossings, 1);
      },
    );
  }

  test('a hand-over is given its level and played as the item before it '
      'ends', () async {
    await approach(const Seam.gapless());
    expect(second.volume, 0);
    said.clear();
    await rig.elapse(_second * 10);
    expect(said, ['two at 1.0', 'two plays', 'one stops', 'boundary']);
  });

  test('a hand-over waits on no timer, whatever length was given', () async {
    build(early: const Duration(milliseconds: 300));
    await approach(const Seam.gapless());
    await rig.elapse(_second * 10 - const Duration(milliseconds: 301));
    expect(crossings, 0);
    await rig.elapse(const Duration(milliseconds: 2));
    expect(crossings, 1);
    expect(second.playing, isTrue);
  });

  test('every item after waits at zero too', () async {
    await approach(const Seam.pause(_second));
    await rig.elapse(_second * 12);
    expect(crossings, 1);
    await engine.preloadNext(_three, seam: const Seam.pause(_second));
    expect(rig.holding(_three).volume, 0);
    expect(rig.holding(_two).volume, 1);
    await engine.seek(_length - _second);
    await rig.elapse(_second);
    expect(rig.holding(_three).volume, 1);
    await rig.elapse(_second);
    expect(crossings, 2);
    expect(rig.holding(_three).playing, isTrue);
  });

  test('an item let go leaves its element at the listener\'s level', () async {
    await approach(const Seam.pause(_second));
    await engine.clearPreload();
    await rig.elapse(Duration.zero);
    expect(second.volume, 1);
  });

  test('where a page sets no level, a silence is left to the caller', () async {
    build(keepsLevel: false);
    await engine.load(_one);
    expect(engine.supportsSeam(SeamKind.pause), isFalse);
    expect(engine.supportsSeam(SeamKind.crossfade), isFalse);
    expect(engine.supportsSeam(SeamKind.gapless), isTrue);

    await approach(const Seam.pause(_second));
    expect(second.loadedUrl, isNull);
    await rig.elapse(_second * 11);
    expect(crossings, 0);
    expect(ends, 1);
  });

  test('nor is one passed by until the page has found out', () async {
    final found = Completer<bool>();
    build(keepsLevel: found.future);
    expect(engine.supportsSeam(SeamKind.pause), isFalse);
    found.complete(true);
    await rig.elapse(Duration.zero);
    expect(engine.supportsSeam(SeamKind.pause), isTrue);
  });

  test('on an iPhone the next track plays by itself', () async {
    final page = _Phone();
    rig = DeckRig(
      first: _PhoneElement(page),
      second: _PhoneElement(page),
      isWeb: true,
      keepsLevel: false,
    );
    addTearDown(rig.dispose);
    engine = rig.engine;
    var refused = 0;
    engine.playbackRefused.listen((_) => refused++);

    page.touched = true;
    await engine.load(_one, initialPosition: _length - _second * 5);
    await engine.play();
    page.touched = false;
    await engine.preloadNext(_two, seam: const Seam.pause(_second));
    // As the app goes on where nothing was prepared: the next one is loaded
    // as this one ends, and held for what is left of the second.
    engine.completed.listen((_) => engine.load(_two));
    for (var i = 0; i < 650; i++) {
      page.now += _tick;
      await rig.elapse(_tick);
    }
    await engine.play();
    await rig.elapse(_second);
    expect(refused, 0);
    expect(engine.playing, isTrue);
  });

  test('a stall while it waits does not keep an item back', () async {
    await approach(const Seam.pause(_second));
    second.buffer();
    await rig.elapse(_second * 11 + _tick);
    expect(crossings, 1);
    expect(ends, 0);
    expect(second.playing, isTrue);
  });

  for (final seam in const [Seam.gapless(), Seam.pause(_second)]) {
    test('$seam: a start the browser refuses leaves the next item loaded for '
        'a tap', () async {
      await approach(seam);
      second.refuseNextPlay = true;
      said.clear();
      await rig.elapse(_second * 12);

      expect(crossings, 1, reason: 'it is the loaded item all the same');
      expect(said.last, 'refused');
      expect(engine.playing, isFalse);
      expect(engine.processingState, EngineProcessingState.ready);
      expect(engine.position, Duration.zero);
      expect(ends, 0);

      said.clear();
      await engine.play();
      expect(engine.playing, isTrue);
      expect(said, ['two plays'], reason: 'nothing is loaded again');
    });
  }
}

/// A player that notes what it is told, once it has something loaded, and
/// that can say its item ended [early].
class _Noted extends EarlyEnd {
  _Noted(this.name, this.said, {Duration early = Duration.zero})
    : super(early, mediaDuration: _length - early);

  final String name;
  final List<String> said;

  @override
  Future<void> setVolume(double volume) {
    if (loadedUrl != null) said.add('$name at $volume');
    return super.setVolume(volume);
  }

  @override
  Future<void> play() {
    said.add('$name plays');
    return super.play();
  }

  @override
  Future<void> load(
    String url, {
    String? mimeType,
    Duration? initialPosition,
    Duration? clipStart,
    Duration? clipEnd,
  }) {
    said.add('$name loads');
    return super.load(
      url,
      mimeType: mimeType,
      initialPosition: initialPosition,
      clipStart: clipStart,
      clipEnd: clipEnd,
    );
  }

  @override
  Future<void> stop() {
    said.add('$name stops');
    return super.stop();
  }
}

/// A page as Safari rules it on an iPhone, by WebKit's source: an element
/// plays where the listener touched it, or within a second of the end of one
/// that was, and one loaded or played then may play from there on. A level
/// written to one is no touch.
class _Phone {
  Duration now = Duration.zero;
  Duration? ended;
  bool touched = false;

  bool get allows =>
      touched || (ended != null && now - ended! < const Duration(seconds: 1));
}

class _PhoneElement extends FakeEngine {
  _PhoneElement(this.page) : super(mediaDuration: _length) {
    seams = {};
    completed.listen((_) {
      if (_mayPlay) page.ended = page.now;
    });
  }

  final _Phone page;
  bool _mayPlay = false;

  @override
  Future<void> load(
    String url, {
    String? mimeType,
    Duration? initialPosition,
    Duration? clipStart,
    Duration? clipEnd,
  }) {
    // Every load is a new element.
    _mayPlay = page.allows;
    return super.load(url, initialPosition: initialPosition);
  }

  @override
  Future<void> play() {
    _mayPlay = _mayPlay || page.allows;
    refuseNextPlay = !_mayPlay;
    return super.play();
  }
}
