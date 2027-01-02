import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import '../player/now_playing_controller.dart';
import '../providers.dart';
import '../radio/radio_controller.dart';

/// Which end of a trim is being heard.
enum TrimPreview { start, end }

/// Plays a few seconds of a track's file while its trim is being set, on a
/// player of its own; the value is the end being heard.
///
/// The app's player is paused first and not taken up again: the person is
/// editing. The sound goes as soon as that one plays again, another preview
/// starts, or this is disposed.
class TrimPreviewer extends ValueNotifier<TrimPreview?> {
  TrimPreviewer(this._ref, {required this.pid, required this.onFailed})
    : super(null);

  final WidgetRef _ref;
  final String pid;

  /// Told why a preview came to nothing.
  final ValueChanged<Object> onFailed;

  AudioEnginePort? _engine;
  final _subscriptions = <StreamSubscription<Object?>>[];

  /// Bumped by every start and stop, so that one still loading finds out it
  /// has been let go of.
  int _run = 0;

  /// Plays [window] of the file as [which].
  ///
  /// The server is asked for exactly those seconds and what it answers is
  /// played to its end: whether a span of the file can be placed by the
  /// player, or has to be cut first, is its call for the trim that is saved
  /// too.
  Future<void> play(
    TrimPreview which,
    ({int startMs, int endMs}) window,
  ) async {
    stop();
    final run = _run;
    value = which;
    final app = _ref.read(audioEngineProvider);
    final repository = _ref.read(repositoryProvider);
    final make = _ref.read(sideEngineProvider);
    try {
      await _quiet();
      if (run != _run) return;
      _subscriptions.add(
        app.playingStream.listen((playing) {
          if (playing) stop();
        }),
      );
      final info = await repository.getPlayInfo(
        pid,
        trimStartMs: window.startMs,
        trimEndMs: window.endMs,
      );
      if (run != _run) return;
      final engine = _engine = make();
      void failed(Object why) {
        stop();
        onFailed(why);
      }

      _subscriptions.addAll([
        engine.completed.listen((_) => stop()),
        engine.mediaFailed.listen(failed),
        engine.playbackRefused.listen(failed),
      ]);
      await engine.setVolume(app.volume);
      if (run != _run) return;
      await engine.load(
        info.url,
        mimeType: info.mimeType,
        clipStart: _at(info.spanStartMs),
        clipEnd: _at(info.spanEndMs),
      );
      if (run != _run) return;
      await engine.play();
    } on Object catch (error) {
      if (run != _run) return;
      stop();
      onFailed(error);
    }
  }

  static Duration? _at(int? ms) =>
      ms == null ? null : Duration(milliseconds: ms);

  /// Silences the app's own player: a station stops, as its own control
  /// stops it, and an item pauses where it is.
  Future<void> _quiet() async {
    if (_ref.read(radioPlaybackProvider).station != null) {
      await _ref.read(radioPlaybackProvider.notifier).stop();
      return;
    }
    final playback = _ref.read(nowPlayingProvider.notifier);
    if (playback.meansToPlay) await playback.transportPause();
  }

  void stop() {
    _run++;
    for (final subscription in _subscriptions) {
      unawaited(subscription.cancel());
    }
    _subscriptions.clear();
    final engine = _engine;
    _engine = null;
    if (engine != null) unawaited(engine.dispose());
    value = null;
  }

  @override
  void dispose() {
    stop();
    super.dispose();
  }
}

/// [error] as the API error it is where the server said why it refused the
/// sound, or null where nothing did.
WaxDeckApiException? previewRefusal(Object error) {
  if (error is WaxDeckApiException) return error;
  final refusal = error is MediaTrouble ? error.refusal : null;
  if (refusal == null) return null;
  final code = refusal.code ?? 'transport';
  return WaxDeckApiException(
    code: code,
    message: refusal.message ?? code,
    statusCode: refusal.status,
    params: refusal.params,
  );
}
