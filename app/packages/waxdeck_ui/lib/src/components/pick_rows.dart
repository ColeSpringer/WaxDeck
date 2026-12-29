import 'dart:math' as math;

import 'package:material_ui/material_ui.dart';

import '../icons/wax_icon.dart';
import '../tokens/colors.dart';
import '../tokens/motion.dart';
import '../tokens/radii.dart';
import '../tokens/spacing.dart';
import '../tokens/typography.dart';
import 'artwork.dart';
import 'controls/focus_ring.dart';
import 'view_data.dart';

/// A list of picture-led answers of which one is picked: a cover, a
/// score, a name and what tells it from its neighbours.
///
/// Built on [RadioGroup], so the group is one tab stop (the picked row,
/// else the first), arrows move the pick, Space picks the focused row,
/// and a screen reader hears a radio group of checked and unchecked
/// rows. [children] are [WaxPickRow]s with any spacing between them,
/// as direct children.
class WaxPickGroup<T> extends StatelessWidget {
  const WaxPickGroup({
    required this.value,
    required this.onChanged,
    required this.children,
    this.label,
    this.semanticsId,
    super.key,
  });

  /// The picked row's value. Null picks nothing.
  final T? value;

  /// Null makes the group read-only: every row is drawn, none takes a
  /// press, a key or the focus, and none reports itself enabled.
  final ValueChanged<T>? onChanged;

  final List<Widget> children;

  /// What a screen reader calls the group.
  final String? label;

  final String? semanticsId;

  @override
  Widget build(BuildContext context) {
    final rows = children.whereType<WaxPickRow<T>>();
    // The tab stop follows a pick only a key could reach: a picked row
    // that cannot be picked again would leave the group no stop at all.
    final reachable = rows.any((row) => row.enabled && row.value == value);
    // An identifier makes a node of its own, so it wraps the radio
    // group's rather than landing on it.
    return Semantics(
      identifier: semanticsId,
      child: RadioGroup<T>(
        groupValue: reachable ? value : null,
        onChanged: (picked) {
          if (picked != null) onChanged?.call(picked);
        },
        child: _PickScope<T>(
          value: value,
          readOnly: onChanged == null,
          figureWidth: _figureWidth(context, rows),
          // Not a container: the name lands on the radio group's own
          // node.
          child: Semantics(
            label: label,
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: children,
            ),
          ),
        ),
      ),
    );
  }

  /// The widest figure among the rows, so every name starts in one
  /// column: a 100% beside a 96% would otherwise push its name along,
  /// and a row without a figure leaves its room empty.
  static double? _figureWidth(
    BuildContext context,
    Iterable<WaxPickRow<Object?>> rows,
  ) {
    final figures = <String>[for (final row in rows) ?row.figure];
    if (figures.isEmpty) return null;
    // Measured as the row draws it: on no inherited style, bold where the
    // platform asks for it, at the reader's text scale.
    var style = WaxType.monoData;
    if (MediaQuery.boldTextOf(context)) {
      style = style.merge(const TextStyle(fontWeight: FontWeight.bold));
    }
    var widest = 0.0;
    for (final figure in figures) {
      final painter = TextPainter(
        text: TextSpan(text: figure, style: style),
        textDirection: Directionality.of(context),
        textScaler: MediaQuery.textScalerOf(context),
        locale: Localizations.maybeLocaleOf(context),
        maxLines: 1,
      )..layout();
      widest = math.max(widest, painter.width);
      painter.dispose();
    }
    return widest.ceilToDouble();
  }
}

class _PickScope<T> extends InheritedWidget {
  const _PickScope({
    required this.value,
    required this.readOnly,
    required this.figureWidth,
    required super.child,
  });

  final T? value;
  final bool readOnly;
  final double? figureWidth;

  static _PickScope<T> of<T>(BuildContext context) {
    final scope = context.dependOnInheritedWidgetOfExactType<_PickScope<T>>();
    assert(scope != null, 'A WaxPickRow<$T> sits in a WaxPickGroup<$T>');
    return scope!;
  }

  @override
  bool updateShouldNotify(_PickScope<T> old) =>
      old.value != value ||
      old.readOnly != readOnly ||
      old.figureWidth != figureWidth;
}

/// One answer in a [WaxPickGroup].
///
/// A row that can be picked and is not draws an empty ring where the
/// picked one draws its check, so a list with nothing picked says so.
///
/// Picking a row moves no row: a [footer] is laid out whether its row is
/// picked or not, and only painted, hit and spoken while it is, and the
/// mark has its room on every row.
class WaxPickRow<T> extends StatefulWidget {
  const WaxPickRow({
    required this.value,
    required this.leading,
    required this.name,
    required this.semanticLabel,
    this.figure,
    this.badge,
    this.detail,
    this.note,
    this.footer,
    this.enabled = true,
    this.live = false,
    this.semanticsId,
    super.key,
  });

  final T value;

  /// The picture, at a fixed size every row of the group shares, so the
  /// rows line up. Outlined at its corner, so a placeholder tile keeps
  /// its edge on the picked fill.
  final Widget leading;

  /// Up to two lines, then cut.
  final String name;

  /// Everything a screen reader hears for the row. The drawn text is not
  /// read, the footer included.
  final String semanticLabel;

  /// A score that leads the name line, such as a percentage.
  final String? figure;

  /// What the library already has of this answer, on a line of its own
  /// under the name beside a small library mark. It wraps and is never cut.
  /// No control: a press on it picks the row.
  final String? badge;

  /// Up to two lines under the name and any [badge], then cut.
  final String? detail;

  /// Trails [detail], and wraps under it rather than being cut, for
  /// counts such as how many tracks are missing.
  final String? note;

  /// Drawn under the detail line while the row is picked.
  final Widget? footer;

  /// False draws the row but it cannot be picked, and arrow keys pass
  /// over it.
  final bool enabled;

  /// Whether [semanticLabel] is read out as it changes, for a row picked by
  /// nobody while the list is on screen.
  final bool live;

  final String? semanticsId;

  @override
  State<WaxPickRow<T>> createState() => _WaxPickRowState<T>();
}

class _WaxPickRowState<T> extends State<WaxPickRow<T>> with RadioClient<T> {
  final FocusNode _focus = FocusNode(debugLabel: 'wax-pick-row');
  bool _focused = false;

  @override
  FocusNode get focusNode => _focus;

  @override
  T get radioValue => widget.value;

  @override
  bool get tristate => false;

  /// Read in key handlers too, which is no time to look one up.
  late _PickScope<T> _scope;

  @override
  bool get enabled => widget.enabled && !_scope.readOnly;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _scope = _PickScope.of<T>(context);
    registry = RadioGroup.maybeOf<T>(context);
  }

  @override
  void dispose() {
    registry = null;
    _focus.dispose();
    super.dispose();
  }

  /// The arrows move the focus without scrolling (Tab scrolls through
  /// its traversal), so a focused row brings itself into view. Each
  /// policy is a no-op while the row is already in view.
  void _reveal(bool focused) {
    if (!focused) return;
    final duration = WaxMotion.of(context).quick;
    for (final policy in const <ScrollPositionAlignmentPolicy>[
      ScrollPositionAlignmentPolicy.keepVisibleAtEnd,
      ScrollPositionAlignmentPolicy.keepVisibleAtStart,
    ]) {
      Scrollable.ensureVisible(
        context,
        alignmentPolicy: policy,
        duration: duration,
        curve: WaxMotion.emphasized,
      );
    }
  }

  /// A press on the picked row changes nothing, as on a radio.
  void _pick() {
    if (!enabled || _scope.value == widget.value) return;
    registry?.onChanged(widget.value);
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final scope = _scope;
    final picked = scope.value == widget.value;
    final interactive = enabled;
    // One callback for the node and the ink: on web a click on the node
    // is the node's tap, so the two must be the same press.
    final VoidCallback? pick = interactive ? _pick : null;
    // Picked reads as chosen whether or not it can be picked again.
    // Read-only keeps its colours, and only a row the group could pick
    // but this one cannot is dimmed.
    final dimmed = !picked && !widget.enabled && !scope.readOnly;
    final (strong, weak, figure) = picked
        ? (
            colors.onAccentContainer,
            colors.onAccentContainer,
            colors.onAccentContainer,
          )
        : dimmed
        ? (colors.textDisabled, colors.textDisabled, colors.textDisabled)
        : (colors.textPrimary, colors.textTertiary, colors.accent);

    final border = picked ? colors.accent : colors.hairline;
    final leading = widget.leading;

    final scaler = MediaQuery.textScalerOf(context);
    final nameStyle = WaxType.titleItem.copyWith(color: strong);
    // The mark centred on the name's first line at any text scale, and the
    // badge's on its own.
    double lineOf(TextStyle style) =>
        scaler.scale(style.fontSize!) * style.height!;
    final nameLine = lineOf(nameStyle);
    const markSize = 16.0;
    final badgeStyle = WaxType.captionStrong.copyWith(
      color: picked || dimmed ? weak : colors.textPrimary,
    );
    const badgeMark = 14.0;

    final body = Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        Text(
          widget.name,
          style: nameStyle,
          maxLines: 2,
          overflow: TextOverflow.ellipsis,
        ),
        if (widget.badge case final badge?)
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              Padding(
                padding: EdgeInsets.only(
                  top: math.max(0, (lineOf(badgeStyle) - badgeMark) / 2),
                ),
                child: WaxIcon(
                  WaxIcons.library,
                  size: badgeMark,
                  color: badgeStyle.color,
                ),
              ),
              const SizedBox(width: WaxSpace.s4),
              Expanded(child: Text(badge, style: badgeStyle)),
            ],
          ),
        if (widget.detail != null || widget.note != null)
          Wrap(
            spacing: WaxSpace.s8,
            children: <Widget>[
              if (widget.detail case final detail?)
                Text(
                  detail,
                  style: WaxType.caption.copyWith(color: weak),
                  maxLines: 2,
                  overflow: TextOverflow.ellipsis,
                ),
              if (widget.note case final note?)
                Text(
                  note,
                  style: WaxType.caption.copyWith(
                    color: picked || dimmed ? weak : colors.textSecondary,
                  ),
                ),
            ],
          ),
        if (widget.footer case final footer?)
          Padding(
            padding: const EdgeInsets.only(top: WaxSpace.s8),
            child: Visibility(
              visible: picked,
              maintainState: true,
              maintainAnimation: true,
              maintainSize: true,
              child: DefaultTextStyle.merge(
                style: WaxType.caption.copyWith(color: strong),
                child: footer,
              ),
            ),
          ),
      ],
    );

    final content = Row(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        CustomPaint(
          foregroundPainter: _SlotEdge(
            color: border,
            shape: leading is ArtworkImage
                ? leading.shape
                : ArtworkShape.square,
          ),
          child: leading,
        ),
        const SizedBox(width: WaxSpace.s12),
        Expanded(
          child: Row(
            crossAxisAlignment: CrossAxisAlignment.baseline,
            textBaseline: TextBaseline.alphabetic,
            children: <Widget>[
              // Held empty on a row without one, so its name starts in
              // the figured rows' column.
              if (scope.figureWidth case final width?) ...<Widget>[
                SizedBox(
                  width: width,
                  child: switch (widget.figure) {
                    final value? => DefaultTextStyle(
                      // Nothing inherited, as the group measured it.
                      style: const TextStyle(),
                      child: Text(
                        value,
                        style: WaxType.monoData.copyWith(color: figure),
                        textAlign: TextAlign.end,
                        maxLines: 1,
                        softWrap: false,
                      ),
                    ),
                    null => null,
                  },
                ),
                const SizedBox(width: WaxSpace.s8),
              ],
              Expanded(child: body),
            ],
          ),
        ),
        const SizedBox(width: WaxSpace.s8),
        Padding(
          padding: EdgeInsets.only(top: math.max(0, (nameLine - markSize) / 2)),
          child: SizedBox.square(
            dimension: markSize,
            child: picked
                ? WaxIcon(WaxIcons.check, size: markSize, color: strong)
                : interactive
                ? DecoratedBox(
                    decoration: BoxDecoration(
                      shape: BoxShape.circle,
                      border: Border.all(color: weak, width: 1.5),
                    ),
                  )
                : null,
          ),
        ),
      ],
    );

    return Semantics(
      identifier: widget.semanticsId,
      container: true,
      inMutuallyExclusiveGroup: true,
      liveRegion: widget.live,
      checked: picked,
      enabled: interactive,
      label: widget.semanticLabel,
      excludeSemantics: true,
      onTap: pick,
      focusable: interactive,
      focused: interactive ? _focused : null,
      // A focus action makes a node focusable whatever the flag says.
      onFocus: interactive ? _focus.requestFocus : null,
      child: FocusableActionDetector(
        enabled: interactive,
        focusNode: _focus,
        descendantsAreFocusable: false,
        descendantsAreTraversable: false,
        mouseCursor: interactive
            ? SystemMouseCursors.click
            : SystemMouseCursors.basic,
        onShowFocusHighlight: (value) => setState(() => _focused = value),
        onFocusChange: _reveal,
        // Space is the group's. Enter picks, as on a radio.
        actions: <Type, Action<Intent>>{
          ActivateIntent: CallbackAction<ActivateIntent>(
            onInvoke: (_) {
              _pick();
              return null;
            },
          ),
        },
        child: WaxFocusRing(
          focused: _focused,
          borderRadius: WaxRadius.card,
          surface: colors.canvas,
          child: Material(
            color: picked ? colors.accentContainer : colors.surface1,
            borderRadius: WaxRadius.card,
            animationDuration: Duration.zero,
            child: InkWell(
              onTap: pick,
              borderRadius: WaxRadius.card,
              canRequestFocus: false,
              excludeFromSemantics: true,
              child: Container(
                padding: const EdgeInsets.all(WaxSpace.s12),
                // One width picked or not: a thicker border would move
                // what it holds.
                decoration: BoxDecoration(
                  borderRadius: WaxRadius.card,
                  border: Border.all(color: border),
                ),
                child: content,
              ),
            ),
          ),
        ),
      ),
    );
  }
}

/// A hairline on the picture's own corner. A placeholder tile is drawn
/// in the picked fill's colour and would read as no tile at all.
class _SlotEdge extends CustomPainter {
  const _SlotEdge({required this.color, required this.shape});

  final Color color;
  final ArtworkShape shape;

  @override
  void paint(Canvas canvas, Size size) {
    final radius = ArtworkImage.cornerRadius(shape, size.shortestSide);
    // Inside the slot, so the outline adds nothing to its extent.
    canvas.drawRRect(
      RRect.fromRectAndRadius(
        (Offset.zero & size).deflate(0.5),
        Radius.circular(math.max(0, radius - 0.5)),
      ),
      Paint()
        ..color = color
        ..style = PaintingStyle.stroke
        ..strokeWidth = 1,
    );
  }

  @override
  bool shouldRepaint(_SlotEdge old) => old.color != color || old.shape != shape;
}
