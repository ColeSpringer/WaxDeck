import 'package:waxdeck_ui/waxdeck_ui.dart';

/// A [SheetNote] a surface holds until its next attempt starts.
typedef SheetLine = ({String text, bool failed});

/// What a sheet has to say, said in the sheet: the shell's bar lies on the
/// page under it, where nobody reads it. Read out as it appears, and
/// brought into view where the sheet scrolls, with the button under it.
class SheetNote extends StatefulWidget {
  const SheetNote(this.text, {this.failed = true, super.key});

  final String text;

  /// Whether it is a refusal or a failure, drawn in the error colour.
  final bool failed;

  @override
  State<SheetNote> createState() => _SheetNoteState();
}

class _SheetNoteState extends State<SheetNote> {
  @override
  void initState() {
    super.initState();
    _reveal();
  }

  @override
  void didUpdateWidget(SheetNote old) {
    super.didUpdateWidget(old);
    if (old.text != widget.text) _reveal();
  }

  /// Room for the button a line stands over, and the gap between them.
  static const double _button = 64;

  /// Scrolls no further than it takes to have the line in view with the
  /// button under it, which is what is pressed next.
  void _reveal() => WidgetsBinding.instance.addPostFrameCallback((_) {
    if (!mounted) return;
    final line = context.findRenderObject()! as RenderBox;
    line.showOnScreen(
      rect: Offset.zero & (line.size + const Offset(0, _button)),
    );
  });

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return Semantics(
      container: true,
      liveRegion: true,
      child: Text(
        widget.text,
        style: WaxType.bodySmall.copyWith(
          color: widget.failed ? colors.error : colors.textSecondary,
        ),
      ),
    );
  }
}
