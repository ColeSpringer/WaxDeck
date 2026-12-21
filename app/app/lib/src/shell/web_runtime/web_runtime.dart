/// Platform switch for what the web page's runtime can say about itself.
library;

export 'web_runtime_stub.dart'
    if (dart.library.js_interop) 'web_runtime_web.dart';
