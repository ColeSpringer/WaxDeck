import 'package:waxdeck_api/waxdeck_api.dart';

/// The length a piece of music keeps its place from.
const kLongTrack = Duration(minutes: 30);

/// Whether an item is a long piece of music, a mix or a live set, which
/// keeps its place as an episode does. The server draws the same line.
bool isLongTrack(MediaType type, int durationMs) =>
    type == MediaType.music && durationMs >= kLongTrack.inMilliseconds;
