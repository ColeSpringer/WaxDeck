import 'package:flutter/widgets.dart';

/// Whether a screen reader is reading the app, as far as the app can tell.
///
/// [MediaQuery]'s accessible navigation says so, unless the app holds the
/// semantics tree on itself ([heldForAutomation]), which it does only on a
/// web page under browser automation: the web engine reports accessible
/// navigation once the tree is on, reader or not, so a reader cannot be
/// told apart there. What a reader needs (a message that waits for its
/// action, a bar there at once and gone at once, controls that never hide)
/// asks here rather than of the media query.
abstract final class WaxScreenReader {
  /// Whether the app holds semantics on for browser automation. Set by the
  /// app while it holds them, and nowhere else.
  static bool heldForAutomation = false;

  /// Whether [context] is read by a screen reader.
  static bool of(BuildContext context) =>
      MediaQuery.accessibleNavigationOf(context) && !heldForAutomation;
}
