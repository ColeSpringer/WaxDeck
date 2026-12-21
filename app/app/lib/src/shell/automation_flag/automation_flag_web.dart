import 'dart:js_interop';
import 'dart:js_interop_unsafe';

/// Whether the page carries `window.waxdeckAutomation = true`, which
/// `e2e/tests/support/automation.ts` sets before the app boots. The name
/// is typed there too.
bool get automationRequested =>
    globalContext.getProperty<JSAny?>('waxdeckAutomation'.toJS)?.dartify() ==
    true;
