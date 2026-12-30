import 'dart:math' as math;

import 'package:material_ui/material_ui.dart';

import '../theme/scroll_lane.dart';
import '../tokens/spacing.dart';

/// A dialog with a form in it. Its width is fixed, its title and buttons
/// stay where they are, and what is between them scrolls.
///
/// It opens in the middle and keeps its top edge there, so what appears
/// further down never moves what is above it. A form that grows a good
/// deal as it is filled in gives its [tallest], and is held where that
/// height would be in the middle.
class WaxFormDialog extends StatefulWidget {
  const WaxFormDialog({
    required this.title,
    required this.children,
    required this.actions,
    this.width = 400,
    this.tallest,
    super.key,
  });

  /// The [width] of a dialog that asks for a field or two.
  static const double narrow = 320;

  /// The [width] of one with paragraphs, paths or a document to read.
  static const double wide = 480;

  final Widget title;

  /// The form, top to bottom, each as wide as the dialog.
  final List<Widget> children;

  final List<Widget> actions;

  /// How wide the form is, inside the dialog's padding.
  final double width;

  /// How tall the whole dialog is with everything showing that it can
  /// show, at the default text size. Null for one that grows by a line at
  /// most.
  final double? tallest;

  @override
  State<WaxFormDialog> createState() => _WaxFormDialogState();
}

class _WaxFormDialogState extends State<WaxFormDialog> {
  /// Under this height (a phone on its side, its keyboard up) the title
  /// scrolls with the form and the margins shrink, or the field being
  /// typed in would have no room.
  static const double _short = 300;

  final _scroll = ScrollController();
  double _room = 0;

  /// Where the top edge is held, while the window and [tallest] stay as
  /// they are: null until the first layout with them.
  double? _top;
  _HeldTop? _held;
  (double, double?)? _heldFor;

  _HeldTop _holding(double room, double? tallest) {
    if (_heldFor != (room, tallest)) {
      _heldFor = (room, tallest);
      _top = null;
      _held = _HeldTop(
        (free) => _top ??= tallest == null ? free / 2 : (room - tallest) / 2,
      );
    }
    return _held!;
  }

  /// Keeps what has the keyboard's focus in sight as the form loses room.
  /// A field looks after itself as the keyboard comes up, but this dialog
  /// is still shrinking when it does.
  bool _resized(ScrollMetricsNotification notification) {
    if (notification.depth != 0) return false;
    final room = notification.metrics.viewportDimension;
    final less = room < _room;
    _room = room;
    if (!less) return false;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      final focused = FocusManager.instance.primaryFocus?.context;
      if (!mounted || focused == null || !focused.mounted) return;
      if (focused.findAncestorStateOfType<_WaxFormDialogState>() != this) {
        return;
      }
      final box = focused.findRenderObject()! as RenderBox;
      // With its frame, which stands outside what holds the focus.
      box.showOnScreen(rect: (Offset.zero & box.size).inflate(WaxSpace.s20));
    });
    return false;
  }

  @override
  void dispose() {
    _scroll.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => LayoutBuilder(
    builder: (context, constraints) {
      final keyboard = MediaQuery.viewInsetsOf(context);
      final height = constraints.maxHeight - keyboard.vertical;
      final scale = MediaQuery.textScalerOf(context).scale(14) / 14;
      final short = height < _short * scale;
      // Large type takes room from the sides, as in every other dialog, down
      // to what the thumb needs.
      final given = 1 - (scale.clamp(1, 2) - 1) * 2 / 3;
      final side = math.max(WaxSpace.s24 * given, WaxScrollLane.width);
      final tallest = widget.tallest;
      final margin = short ? WaxSpace.s8 : WaxSpace.s24;
      final dialog = AlertDialog(
        alignment: _holding(
          height - 2 * margin,
          tallest == null ? null : tallest * scale,
        ),
        insetPadding: EdgeInsets.symmetric(
          horizontal: WaxSpace.s40,
          vertical: margin,
        ),
        constraints: BoxConstraints.tightFor(width: widget.width + 2 * side),
        title: short ? null : widget.title,
        // Which the dialog narrows by itself, so that it lands on [side].
        titlePadding: EdgeInsets.fromLTRB(
          side / given,
          WaxSpace.s24,
          side / given,
          0,
        ),
        contentPadding: EdgeInsets.zero,
        content: _body(context, side: side, short: short),
        actions: widget.actions,
      );
      // The keyboard's room is taken here and at once. The dialog glides
      // after it, and would be placed in a window that is still shrinking.
      return Padding(
        padding: keyboard,
        child: MediaQuery.removeViewInsets(
          context: context,
          removeLeft: true,
          removeTop: true,
          removeRight: true,
          removeBottom: true,
          child: dialog,
        ),
      );
    },
  );

  Widget _body(
    BuildContext context, {
    required double side,
    required bool short,
  }) {
    final behavior = ScrollConfiguration.of(context);
    // The bar is drawn here on every platform, so the one a desktop adds
    // is left out, and put back for the lists inside.
    return ScrollConfiguration(
      behavior: behavior.copyWith(scrollbars: false),
      child: Scrollbar(
        controller: _scroll,
        thumbVisibility: true,
        child: NotificationListener<ScrollMetricsNotification>(
          onNotification: _resized,
          child: SingleChildScrollView(
            controller: _scroll,
            padding: EdgeInsets.fromLTRB(
              side,
              WaxSpace.s16,
              side,
              WaxSpace.s24,
            ),
            child: ScrollConfiguration(
              behavior: behavior,
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: <Widget>[
                  if (short) _scrolledTitle(context),
                  Column(
                    mainAxisSize: MainAxisSize.min,
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: widget.children,
                  ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }

  Widget _scrolledTitle(BuildContext context) => Padding(
    padding: const EdgeInsets.only(bottom: WaxSpace.s12),
    child: DefaultTextStyle.merge(
      style: DialogTheme.of(context).titleTextStyle,
      child: Semantics(container: true, child: widget.title),
    ),
  );
}

/// Across the middle, and as far down as [topOf] says for the free height,
/// or as far as there is room.
class _HeldTop extends Alignment {
  const _HeldTop(this.topOf) : super(0, 0);

  final double Function(double free) topOf;

  @override
  Offset alongOffset(Offset other) =>
      Offset(other.dx / 2, topOf(other.dy).clamp(0, math.max(0, other.dy)));

  // By identity: two of one place in two windows are not the same.
  @override
  bool operator ==(Object other) => identical(this, other);

  @override
  int get hashCode => identityHashCode(this);
}
