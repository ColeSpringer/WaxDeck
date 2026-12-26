/// Where just_audio's `<audio>` elements stand, split by platform as
/// `web_gapless.dart` is.
library;

export 'element_clock_stub.dart'
    if (dart.library.js_interop) 'element_clock_web.dart';
