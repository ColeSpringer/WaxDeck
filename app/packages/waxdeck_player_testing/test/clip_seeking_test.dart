import 'package:flutter/foundation.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:just_audio/just_audio.dart' show AndroidExtractorOptions;
import 'package:just_audio_platform_interface/just_audio_platform_interface.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import 'scripted_platform.dart';

/// Where ExoPlayer begins a stretch of an MP3: by estimate, which is seconds
/// out in a variable-rate one, or by an index it makes as it reads the file
/// up to there, which a file on the device can afford.
void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  const start = Duration(seconds: 12);
  const end = Duration(seconds: 200);

  for (final (platform, url, clipped, exact) in [
    (TargetPlatform.android, 'file:///media/a.mp3', true, true),
    (TargetPlatform.android, 'file:///media/A.MP3', true, true),
    (TargetPlatform.android, 'file:///media/a.mp3', false, false),
    (TargetPlatform.android, 'file:///media/a.flac', true, false),
    (TargetPlatform.android, 'http://host/media/a.mp3', true, false),
  ]) {
    test('${platform.name} begins ${clipped ? 'a stretch of ' : ''}$url '
        '${exact ? 'exactly' : 'as it does'}', () async {
      debugDefaultTargetPlatformOverride = platform;
      addTearDown(() => debugDefaultTargetPlatformOverride = null);
      final scripted = ScriptedPlatform();
      JustAudioPlatform.instance = scripted;
      final engine = scriptedEngine(
        ask: answering(const ProbeAnswer(StreamProbe.answered)),
      );
      final clipStart = clipped ? start : null;
      final clipEnd = clipped ? end : null;
      await engine.load(url, clipStart: clipStart, clipEnd: clipEnd);
      await engine.preloadNext(url, clipStart: clipStart, clipEnd: clipEnd);

      final loaded = scripted.player.loadedSources.last;
      final prepared = scripted.player.preparedSources.single;
      for (final source in [loaded, prepared]) {
        final options = (source as ProgressiveAudioSourceMessage)
            .options
            ?.androidExtractorOptions;
        expect(
          options?.mp3Flags,
          exact ? AndroidExtractorOptions.flagMp3EnableIndexSeeking : null,
        );
      }
    });
  }

  // mpv's bridge takes the place a load starts at as one of the file, where
  // the others count it from the clip's start as they do everywhere else.
  for (final (platform, clip, at, sent) in [
    (TargetPlatform.linux, start, 60, 72),
    (TargetPlatform.windows, start, 60, 72),
    (TargetPlatform.linux, null, 60, 60),
    (TargetPlatform.android, start, 60, 60),
  ]) {
    test('${platform.name} loads ${clip == null ? 'a file' : 'a clip'} part '
        'way in where the listener stood', () async {
      debugDefaultTargetPlatformOverride = platform;
      addTearDown(() => debugDefaultTargetPlatformOverride = null);
      final scripted = ScriptedPlatform();
      JustAudioPlatform.instance = scripted;
      final engine = scriptedEngine(
        ask: answering(const ProbeAnswer(StreamProbe.answered)),
      );
      await engine.load(
        'file:///media/a.flac',
        clipStart: clip,
        clipEnd: end,
        initialPosition: Duration(seconds: at),
      );
      expect(scripted.player.loadStarts.last, Duration(seconds: sent));
    });
  }

  test('a clip from the top of its file names no start, which mpv would seek '
      'to over the end of the song before', () async {
    final scripted = ScriptedPlatform();
    JustAudioPlatform.instance = scripted;
    final engine = scriptedEngine(
      ask: answering(const ProbeAnswer(StreamProbe.answered)),
    );
    await engine.load('file:///media/a.flac');
    await engine.preloadNext(
      'file:///media/b.flac',
      clipStart: Duration.zero,
      clipEnd: end,
    );
    expect(scripted.player.preparedClips.single, (start: null, end: end));
  });
}
