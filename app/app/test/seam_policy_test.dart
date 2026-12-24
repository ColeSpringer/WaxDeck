import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/player/seam_policy.dart';
import 'package:waxdeck/src/settings/transitions.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import 'fakes.dart';

const _pause = Seam.pause(kStandardPause);
const _gapless = Seam.gapless();
const _fade = Seam.crossfade(Duration(seconds: 6));

const _standard = Transitions();
const _joined = Transitions(music: MusicTransition.gapless);
const _faded = Transitions(music: MusicTransition.crossfade);

ItemSummary _track(int? number, {String? album = 'al-1', int? disc}) =>
    ItemSummary(
      pid: 'tr-$album-$disc-$number',
      mediaType: MediaType.music,
      title: 'Track $number',
      durationMs: 214000,
      albumPid: album,
      trackNumber: number,
      discNumber: disc,
    );

final _episode = testEpisode('ep-1');
final _book = testItem('bk-1', mediaType: MediaType.audiobook);
final _single = _track(null, album: null);

Seam? _between(
  ItemSummary from,
  ItemSummary into,
  Transitions transitions, {
  bool stopArmed = false,
  Set<SeamKind> supports = const {...SeamKind.values},
}) => seamBetween(
  from,
  into,
  transitions: transitions,
  stopArmed: stopArmed,
  supports: supports.contains,
);

void main() {
  test('two tracks go by the music setting', () {
    final (a, b) = (_track(1), _track(5));
    expect(_between(a, b, _standard), _pause);
    expect(_between(a, b, _joined), _gapless);
    expect(_between(a, b, _faded), _fade);
    expect(
      _between(
        a,
        b,
        const Transitions(
          music: MusicTransition.crossfade,
          crossfadeSeconds: 12,
        ),
      ),
      const Seam.crossfade(Duration(seconds: 12)),
    );
  });

  test('standard leaves its pause between album neighbours too', () {
    expect(_between(_track(1), _track(2), _standard), _pause);
  });

  final joins = <(String, ItemSummary, ItemSummary, bool)>[
    ('the next track of the album', _track(3), _track(4), true),
    ('the same on a later disc', _track(3, disc: 2), _track(4, disc: 2), true),
    ('disc two after a disc unnumbered', _track(9), _track(1, disc: 2), true),
    ('disc one named on one side', _track(3), _track(4, disc: 1), true),
    ('the next disc from its second', _track(9), _track(2, disc: 2), false),
    ('two discs on', _track(9, disc: 1), _track(1, disc: 3), false),
    ('a track further on', _track(3), _track(5), false),
    ('the track before', _track(4), _track(3), false),
    ('the first again, the album over', _track(9), _track(1), false),
    (
      'the same number of another album',
      _track(3),
      _track(4, album: 'al-2'),
      false,
    ),
    ('a track with no number', _track(3), _track(null), false),
    ('one after a track with no number', _track(null), _track(1), false),
    (
      'two tracks of no album',
      _track(1, album: null),
      _track(2, album: null),
      false,
    ),
  ];
  for (final (name, from, into, joined) in joins) {
    test('a crossfade ${joined ? 'joins' : 'fades into'} $name', () {
      expect(_between(from, into, _faded), joined ? _gapless : _fade);
    });
  }

  test('spoken word on either side goes by its own setting, never a fade', () {
    for (final (from, into) in [
      (_episode, _episode),
      (_book, _episode),
      (_episode, _single),
      (_single, _book),
    ]) {
      expect(_between(from, into, _standard), _pause);
      expect(_between(from, into, _faded), _pause);
      expect(
        _between(
          from,
          into,
          const Transitions(
            music: MusicTransition.crossfade,
            spoken: SpokenTransition.gapless,
          ),
        ),
        _gapless,
      );
    }
  });

  test('a stop at the end prepares nothing', () {
    for (final transitions in [_standard, _joined, _faded]) {
      expect(_between(_single, _single, transitions, stopArmed: true), isNull);
    }
  });

  test('a seam the engine cannot pass by falls to the next closest', () {
    final (a, b) = (_track(1), _track(5));
    const noFade = {SeamKind.gapless, SeamKind.pause};
    const pauseOnly = {SeamKind.pause};
    expect(_between(a, b, _faded, supports: noFade), _gapless);
    expect(_between(a, b, _faded, supports: pauseOnly), _pause);
    expect(_between(a, b, _joined, supports: pauseOnly), _pause);
    // Silence asked for is never dropped for a join.
    expect(
      _between(a, b, _standard, supports: const {SeamKind.gapless}),
      isNull,
    );
    expect(_between(a, b, _joined, supports: const {}), isNull);
  });

  test('a start after a load is held where silence is wanted', () {
    expect(pausesBetween(_track(1), _track(2), _standard), isTrue);
    expect(pausesBetween(_track(1), _track(5), _faded), isFalse);
    expect(pausesBetween(_single, _episode, _joined), isTrue);
    expect(
      pausesBetween(
        _episode,
        _single,
        const Transitions(spoken: SpokenTransition.gapless),
      ),
      isFalse,
    );
  });
}
