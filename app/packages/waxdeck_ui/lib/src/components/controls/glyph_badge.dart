import 'package:flutter/widgets.dart';

import '../../tokens/colors.dart';
import '../../tokens/radii.dart';
import '../../tokens/typography.dart';

/// A count on an accent pill: a glyph's badge, or a menu row's.
class BadgePill extends StatelessWidget {
  /// Small enough to sit on a glyph's corner.
  const BadgePill(this.text, {super.key}) : onRow = false;

  /// At the type size of the row it ends, which has room for it.
  const BadgePill.onRow(this.text, {super.key}) : onRow = true;

  final String text;
  final bool onRow;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return DecoratedBox(
      decoration: BoxDecoration(
        color: colors.accent,
        borderRadius: WaxRadius.pill,
      ),
      child: Padding(
        padding: EdgeInsets.symmetric(horizontal: onRow ? 6 : 4, vertical: 1),
        child: Text(
          text,
          style: WaxType.caption.copyWith(
            color: colors.onAccent,
            fontSize: onRow ? null : 9,
          ),
        ),
      ),
    );
  }
}

/// An accent dot: a control whose menu holds something waiting, drawn where
/// its count has no room.
class BadgeDot extends StatelessWidget {
  const BadgeDot({super.key});

  static const double size = 8;

  @override
  Widget build(BuildContext context) => SizedBox.square(
    dimension: size,
    child: DecoratedBox(
      decoration: BoxDecoration(
        color: WaxColors.of(context).accent,
        shape: BoxShape.circle,
      ),
    ),
  );
}

/// [glyph] with a [badge] pill or a [dot] on its top corner, or [glyph]
/// alone with neither. The count wins when both are asked for.
Widget badgedGlyph(Widget glyph, {String? badge, bool dot = false}) {
  if (badge == null && !dot) return glyph;
  return Stack(
    clipBehavior: Clip.none,
    children: <Widget>[
      glyph,
      if (badge != null)
        Positioned(right: -6, top: -6, child: BadgePill(badge))
      else
        const Positioned(right: -2, top: -2, child: BadgeDot()),
    ],
  );
}
