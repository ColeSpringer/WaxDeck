/// Browser variant, and just_audio's web backend with it.
library;

import 'package:just_audio_platform_interface/just_audio_platform_interface.dart';
import 'package:just_audio_web/just_audio_web.dart';

/// Puts just_audio right about where the elements playing stand.
///
/// just_audio counts a position on by the wall clock from the last event it
/// was told of, and just_audio_web tells of none as an element plays. But an
/// element stands still while the sound output opens, up to half a second as a
/// rule and longer for headphones that have to wake up, and while the computer
/// sleeps. Unlooked at, the place shown, saved and gone on from is that much
/// too far for the rest of the track, so the engine looks before it reads one.
void lookAtElements() {
  for (final player in [..._playing]) {
    player._look();
  }
}

final _playing = <_ElementPlayer>{};

/// just_audio_web, with players that can be looked at.
class ElementClockPlatform extends JustAudioPlugin {
  @override
  Future<AudioPlayerPlatform> init(InitRequest request) async =>
      players[request.id] = _ElementPlayer(id: request.id);
}

class _ElementPlayer extends Html5AudioPlayer {
  _ElementPlayer({required super.id});

  /// How far out the count may be, which is as finely as the engine tells
  /// positions. A browser's own clock wavers by less than half of it.
  static const _slack = Duration(milliseconds: 100);

  /// What just_audio counts on from. It counts only in the ready state.
  Duration _told = Duration.zero;
  DateTime _toldAt = DateTime.now();
  bool _ready = false;
  double _speed = 1;

  void _look() {
    if (!_ready) return;
    final counted = _told + DateTime.now().difference(_toldAt) * _speed;
    if ((getCurrentPosition() - counted).abs() > _slack) {
      broadcastPlaybackEvent();
    }
  }

  @override
  void transition(ProcessingStateMessage processingState) {
    _ready = processingState == ProcessingStateMessage.ready;
    super.transition(processingState);
  }

  @override
  void broadcastPlaybackEvent() {
    _told = getCurrentPosition();
    _toldAt = DateTime.now();
    super.broadcastPlaybackEvent();
  }

  @override
  Future<PlayResponse> play(PlayRequest request) {
    _playing.add(this);
    return super.play(request);
  }

  @override
  Future<PauseResponse> pause(PauseRequest request) {
    final paused = super.pause(request);
    if (_playing.remove(this)) broadcastPlaybackEvent();
    return paused;
  }

  @override
  Future<SetSpeedResponse> setSpeed(SetSpeedRequest request) {
    _speed = request.speed;
    final set = super.setSpeed(request);
    // just_audio counts at this speed from here on, not from where it was
    // last told, and the engine times a clip's end by what it is told.
    if (_playing.contains(this)) broadcastPlaybackEvent();
    return set;
  }

  @override
  Future<void> release() {
    _playing.remove(this);
    return super.release();
  }
}
