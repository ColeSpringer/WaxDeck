/// Platform switch for the web engine's "turn on accessibility" button.
///
/// With no semantics tree held, a screen reader turns the web build's tree
/// on through a placeholder button the engine puts first in the page. Its
/// label is English unless the app sets it. Native builds have none.
library;

export 'semantics_placeholder_stub.dart'
    if (dart.library.js_interop) 'semantics_placeholder_web.dart';
