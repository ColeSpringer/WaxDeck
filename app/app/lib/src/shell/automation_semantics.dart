import 'package:flutter/foundation.dart';
import 'package:flutter/semantics.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'automation_flag/automation_flag.dart';

/// Keeps the semantics tree live from the first frame on a web page that
/// browser automation marked ([requested], read from the page by
/// default): the e2e harness drives the app through the tree. A visitor
/// gets no tree until a screen reader turns it on through the engine's
/// placeholder button, as on any Flutter web app.
///
/// Never held natively, where the platform turns semantics on and off and
/// a held handle would mask it: Android relaunches the activity on some
/// display changes and attaches a fresh view, with an empty accessibility
/// bridge, to the running engine, and only the platform's off-then-on
/// makes the framework send it a whole tree instead of diffs.
///
/// While it is held, accessible navigation no longer tells a screen
/// reader apart (see [WaxScreenReader]): the web engine reports it once
/// the tree is on.
AutomationHold? holdSemanticsForAutomation({
  bool web = kIsWeb,
  bool? requested,
}) => web && (requested ?? automationRequested)
    ? AutomationHold._(SemanticsBinding.instance.ensureSemantics())
    : null;

/// The semantics tree held on for automation, until [dispose].
class AutomationHold {
  AutomationHold._(this._semantics) {
    WaxScreenReader.heldForAutomation = true;
  }

  final SemanticsHandle _semantics;

  void dispose() {
    _semantics.dispose();
    WaxScreenReader.heldForAutomation = false;
  }
}
