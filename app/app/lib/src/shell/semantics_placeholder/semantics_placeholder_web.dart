import 'dart:ui_web' as ui_web;

import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../l10n/off_tree.dart';

/// Labels the placeholder in the app's language now, before the first
/// frame (a reader can reach it during the boot screen), and again
/// whenever the language changes. The engine relabels a placeholder that
/// is already in the page.
void labelSemanticsPlaceholder(ProviderContainer container) {
  container.listen(
    offTreeL10nProvider,
    (_, copy) =>
        ui_web.accessibilityPlaceholderMessage = copy.shellSemanticsPlaceholder,
    fireImmediately: true,
  );
}
