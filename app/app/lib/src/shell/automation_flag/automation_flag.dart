/// Platform switch for whether browser automation marked this page.
///
/// The e2e harness sets `window.waxdeckAutomation` before any page script
/// runs (`e2e/tests/support/automation.ts`), so the app can hold its
/// semantics tree for the harness alone. Native builds are never marked.
library;

export 'automation_flag_stub.dart'
    if (dart.library.js_interop) 'automation_flag_web.dart';
