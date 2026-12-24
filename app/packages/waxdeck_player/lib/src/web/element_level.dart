/// Whether a page can set how loud it plays, split by platform as
/// `web_gapless.dart` is.
library;

export 'element_level_stub.dart'
    if (dart.library.js_interop) 'element_level_web.dart';
