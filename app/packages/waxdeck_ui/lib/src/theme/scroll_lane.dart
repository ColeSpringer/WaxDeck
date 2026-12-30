import 'package:material_ui/material_ui.dart';

/// The strip down a list's end edge that its scrollbar is drawn in and
/// takes presses in, on the platforms that draw one. What stands over a
/// list, and what a list draws to its very edge, keeps clear of it.
abstract final class WaxScrollLane {
  /// How thick the thumb is.
  static const double thickness = 8;

  /// The gap on either side of the thumb.
  static const double margin = 2;

  static const double width = margin + thickness + margin;

  /// [width] where the platform draws scrollbars by itself, else 0.
  static double of(BuildContext context) => switch (Theme.of(context)
      .platform) {
    TargetPlatform.linux ||
    TargetPlatform.macOS ||
    TargetPlatform.windows => width,
    TargetPlatform.android || TargetPlatform.fuchsia || TargetPlatform.iOS => 0,
  };
}
