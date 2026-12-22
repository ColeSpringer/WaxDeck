import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/player/long_track.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

void main() {
  test('music is long from thirty minutes, and nothing else is', () {
    const bound = 30 * 60 * 1000;

    expect(isLongTrack(MediaType.music, bound - 1), isFalse);
    expect(isLongTrack(MediaType.music, bound), isTrue);
    expect(isLongTrack(MediaType.podcast, bound), isFalse);
    expect(isLongTrack(MediaType.audiobook, bound), isFalse);
  });
}
