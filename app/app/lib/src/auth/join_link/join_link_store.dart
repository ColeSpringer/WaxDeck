/// Where the link to `/join` somebody arrived by is kept, so a page loaded
/// again still has it. `web/index.html` takes it out of the address as the
/// page loads and keeps it in the tab's session storage; a native build has
/// no page and keeps nothing.
library;

export 'join_link_port.dart';
export 'join_link_stub.dart' if (dart.library.js_interop) 'join_link_web.dart';
