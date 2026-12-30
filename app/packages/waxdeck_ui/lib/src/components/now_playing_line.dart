import 'package:material_ui/material_ui.dart';

import 'controls/tappable.dart';
import 'marquee.dart';
import 'view_data.dart';

/// A line naming what is playing: text, or with a [link] a button named by
/// that text, underlined under a pointer.
class NowPlayingLine extends StatelessWidget {
  const NowPlayingLine(
    this.text, {
    required this.style,
    this.link,
    this.textAlign,
    this.maxLines,
    this.travels = false,
    this.room = EdgeInsets.zero,
    super.key,
  });

  final String text;
  final TextStyle style;

  /// Null draws plain text in the same place.
  final NowPlayingLink? link;

  final TextAlign? textAlign;

  /// The most lines drawn before an ellipsis; null draws them all.
  final int? maxLines;

  /// One line, which moves along where it does not fit, as the deck bar's
  /// do: for a place with no height for a second.
  final bool travels;

  /// The space around the words that is the line's own: a link's target
  /// takes it in, so it is a full one without moving the words.
  final EdgeInsets room;

  Widget _words(TextStyle style) => Padding(
    padding: room,
    child: travels
        ? WaxMarqueeText(text, style: style)
        : Text(
            text,
            textAlign: textAlign,
            maxLines: maxLines,
            overflow: maxLines == null ? null : TextOverflow.ellipsis,
            style: style,
          ),
  );

  @override
  Widget build(BuildContext context) => switch (link) {
    final link? => _Link(
      text: text,
      link: link,
      room: room,
      builder: (hovered) => _words(
        hovered
            ? style.copyWith(
                decoration: TextDecoration.underline,
                decorationColor: style.color,
              )
            : style,
      ),
    ),
    null => _words(style),
  };
}

class _Link extends StatefulWidget {
  const _Link({
    required this.text,
    required this.link,
    required this.room,
    required this.builder,
  });

  final String text;
  final NowPlayingLink link;

  /// What of the target is not the words, and outside its focus ring.
  final EdgeInsets room;
  final Widget Function(bool hovered) builder;

  @override
  State<_Link> createState() => _LinkState();
}

class _LinkState extends State<_Link> {
  bool _hovered = false;

  @override
  Widget build(BuildContext context) => WaxTappable(
    label: widget.text,
    hint: widget.link.hint,
    semanticsId: widget.link.semanticsId,
    onPressed: widget.link.onPressed,
    ringInset: widget.room,
    child: MouseRegion(
      onEnter: (_) => setState(() => _hovered = true),
      onExit: (_) => setState(() => _hovered = false),
      // A tap and no drag, so a pull that starts here is still the
      // surface's.
      child: GestureDetector(
        behavior: HitTestBehavior.opaque,
        excludeFromSemantics: true,
        onTap: widget.link.onPressed,
        child: widget.builder(_hovered),
      ),
    ),
  );
}
