/// WaxDeck-owned audio engine facade.
///
/// App code imports this package only; community audio plugins are an
/// implementation detail behind [AudioEnginePort].
library;

export 'src/audio_engine_port.dart';
export 'src/audio_focus.dart';
export 'src/timeline/timeline_media.dart';
export 'src/bootstrap/bootstrap.dart';
export 'src/stream_probe/stream_probe.dart';
export 'src/decked_engine.dart';
export 'src/just_audio_engine.dart';
export 'src/release_bound.dart';
export 'src/audio_service_handler.dart';
export 'src/media_session_port.dart';
export 'src/web/hls_error_policy.dart';
export 'src/web/web_gapless.dart';
