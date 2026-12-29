import 'package:flutter/widgets.dart';

/// A painter of [text] as a [Text] of [style] draws it at [context]: at the
/// reader's text size and in their bold. For its caller to lay out and
/// dispose.
TextPainter painterOf(
  BuildContext context,
  String text,
  TextStyle style, {
  int? maxLines,
}) => TextPainter(
  text: TextSpan(
    text: text,
    style: MediaQuery.boldTextOf(context)
        ? style.merge(const TextStyle(fontWeight: FontWeight.bold))
        : style,
  ),
  textDirection: Directionality.of(context),
  textScaler: MediaQuery.textScalerOf(context),
  locale: Localizations.maybeLocaleOf(context),
  maxLines: maxLines,
);

/// How wide [text] is drawn on one line of [style] at [context].
double drawnWidthOf(BuildContext context, String text, TextStyle style) {
  final painter = painterOf(context, text, style)..layout();
  final width = painter.width;
  painter.dispose();
  return width;
}
