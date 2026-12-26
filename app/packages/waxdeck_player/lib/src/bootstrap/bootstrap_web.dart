import 'package:just_audio_platform_interface/just_audio_platform_interface.dart';

import '../release_bound.dart';
import '../web/element_clock_web.dart';

/// Web variant: just_audio ships its own web backend, taken here with players
/// that can be looked at (see [lookAtElements]) and wrapped so a player it
/// cannot let go holds nothing behind it (see [ReleaseBoundedPlatform]).
/// Keeping media_kit out of this compilation unit keeps ffi out of WasmGC
/// builds.
void ensureAudioEngineInitialized() {
  if (JustAudioPlatform.instance is ReleaseBoundedPlatform) return;
  JustAudioPlatform.instance = ReleaseBoundedPlatform(ElementClockPlatform());
}
