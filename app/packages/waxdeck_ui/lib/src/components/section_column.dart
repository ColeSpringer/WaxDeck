import 'package:flutter/widgets.dart';

/// A form's or a settings page's sections, stacked against the leading
/// edge, each painting on a layer of its own.
///
/// A column scrolled as one box repaints all of itself on every scroll
/// tick, offscreen rows included, and a focused field's caret blink does
/// the same. A [RepaintBoundary] per section turns a scroll into moving
/// layers and keeps a blink to its own section. Every child is a section
/// and gets one, except a bare [SizedBox] spacer, which paints nothing.
/// A boundary costs a layer, so a child here is a block under one
/// heading, not a single row.
///
/// The boundary carries its child's key, so a section that can come and go
/// while the column is mounted needs a key, or its siblings are matched by
/// position and take its state.
class SectionColumn extends StatelessWidget {
  const SectionColumn({required this.children, super.key});

  final List<Widget> children;

  @override
  Widget build(BuildContext context) => Column(
    crossAxisAlignment: CrossAxisAlignment.start,
    children: <Widget>[
      for (final child in children)
        if (child is SizedBox && child.child == null)
          child
        else
          RepaintBoundary(
            key: child.key == null ? null : ValueKey<Key>(child.key!),
            child: child,
          ),
    ],
  );
}
