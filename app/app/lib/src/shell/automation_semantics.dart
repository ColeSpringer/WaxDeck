import 'package:flutter/foundation.dart';
import 'package:flutter/semantics.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

/// Keeps the semantics tree live from the first frame on the web, where
/// browser automation drives the app through it. Elsewhere the platform
/// turns semantics on and off, which a held handle would mask: Android
/// relaunches the activity on some display changes and attaches a fresh
/// view, with an empty accessibility bridge, to the running engine, and
/// only the platform's off-then-on makes the framework send it a whole
/// tree instead of diffs.
///
/// While it is held, accessible navigation no longer tells a screen
/// reader apart (see [WaxScreenReader]): the web engine reports it to
/// every visitor once the tree is on.
AutomationHold? holdSemanticsForAutomation({bool web = kIsWeb}) =>
    web ? AutomationHold._(SemanticsBinding.instance.ensureSemantics()) : null;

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
