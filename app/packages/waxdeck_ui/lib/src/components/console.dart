import 'package:flutter/rendering.dart' show RenderParagraph, RenderProxyBox;
import 'package:material_ui/material_ui.dart';

import '../icons/wax_icon.dart';
import '../l10n/wax_l10n.dart';
import '../tokens/breakpoints.dart';
import '../tokens/colors.dart';
import '../tokens/radii.dart';
import '../tokens/spacing.dart';
import '../tokens/typography.dart';
import 'controls.dart';
import 'indicators.dart';
import 'inputs.dart';
import 'prose.dart';
import 'reserved_size.dart';
import 'sheet.dart';

/// How much a table column matters when there is not room for all of
/// them.
enum WaxColumnPriority {
  /// Always drawn. On a phone this is the card's headline.
  primary,

  /// Drawn wherever the table is a table, and in the card's caption
  /// line below that.
  secondary,

  /// The detail channel: paths, ids, timestamps. Below `expanded` it
  /// moves into the row's detail sheet rather than onto the card.
  detail,
}

/// One column of a [WaxTable].
///
/// The cell builder returns a widget rather than a string so a column can
/// hold a switch, a chip, or a menu - which admin tables are mostly made
/// of - while [text] is what the compact card and the detail sheet read
/// when they need the value as a line of prose.
class WaxColumn<T> {
  const WaxColumn({
    required this.label,
    required this.cell,
    this.text,
    this.priority = WaxColumnPriority.secondary,
    this.width,
    this.numeric = false,
  });

  final String label;
  final Widget Function(BuildContext context, T row) cell;

  /// The cell as a line of text, for the compact card and the detail
  /// sheet. Columns whose cell is a control leave it null and are simply
  /// absent from both.
  final String Function(T row)? text;

  final WaxColumnPriority priority;

  /// A fixed width, for the columns that would otherwise be squeezed by
  /// a long title beside them. Null shares the remaining room.
  final double? width;

  /// Right-aligned, for counts and sizes.
  final bool numeric;
}

/// The admin table: a sticky header over rows, and a card list where
/// there is no room for columns.
///
/// The compact behaviour belongs to the component rather than to each
/// screen, because every screen would otherwise decide differently what
/// a phone gets. Columns declare a priority; below `expanded`, or where
/// the columns cannot fit, each row becomes a card carrying its primary
/// and secondary fields, and the whole record is one tap away in a
/// detail sheet.
///
/// Truly tabular content that has to stay tabular (an audit detail, a
/// diff) is not this: it scrolls horizontally inside its own container.
///
/// It measures the width it is given, so nothing above it may ask for its
/// intrinsic size: not an IntrinsicWidth, nor an AlertDialog's content.
class WaxTable<T> extends StatelessWidget {
  const WaxTable({
    required this.columns,
    required this.rows,
    required this.rowId,
    this.rowSemanticsId,
    this.rowDetailSemanticsId,
    this.rowLabel,
    this.onRowTap,
    this.trailing,
    this.empty,
    this.caption,
    super.key,
  });

  final List<WaxColumn<T>> columns;
  final List<T> rows;

  /// A stable identity per row, for keys and for the row's own handle.
  /// Rows may share one (a file with two diagnostics), and then share the
  /// handle too.
  final String Function(T row) rowId;

  /// The e2e handle for one row, given its id.
  final String Function(String id)? rowSemanticsId;

  /// The handle for a row's detail control, given its id. Only the card
  /// layout draws one, and only where a detail column exists to show.
  final String Function(String id)? rowDetailSemanticsId;

  /// What a row is read out as, for a row whose primary fields do not say
  /// enough on their own; null reads out its primary fields.
  final String Function(T row)? rowLabel;

  /// Opening a row. A table whose rows do nothing passes null, and the
  /// rows announce as content rather than as buttons.
  final void Function(T row)? onRowTap;

  /// A trailing control column (a menu, a delete). Outside [columns] so
  /// it never moves into the card body or the detail sheet.
  final Widget Function(BuildContext context, T row)? trailing;

  /// What to draw with no rows. A table with none and no empty state
  /// draws its header alone, which reads as broken.
  final Widget? empty;

  /// A line under the table: "first 50 shown", a total, a caveat.
  final String? caption;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    if (rows.isEmpty && empty != null) return empty!;
    final cards = _cards(context, colors);
    final Widget body;
    if (WaxSizeClass.of(context).hasSidebar) {
      // Built once here, so a resize picks a tree rather than rebuilding
      // every row in it.
      final table = _table(context, colors);
      body = LayoutBuilder(
        builder: (context, constraints) =>
            _fits(constraints.maxWidth) ? table : cards,
      );
    } else {
      body = cards;
    }
    if (caption == null) return body;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        body,
        Padding(
          padding: const EdgeInsets.only(top: WaxSpace.s8),
          child: Text(
            caption!,
            style: WaxType.caption.copyWith(color: colors.textTertiary),
          ),
        ),
      ],
    );
  }

  /// The least a flexible column is drawn at before the rows become cards.
  static const double _flexibleFloor = WaxSpace.s64;

  /// Whether the columns, their gaps, the row padding, the border and the
  /// trailing control fit in [width].
  bool _fits(double width) {
    var need =
        2 * WaxSpace.s12 +
        2 +
        (trailing == null ? 0 : WaxSpace.s40) +
        _columnGap * (columns.length - 1);
    for (final column in columns) {
      need += column.width ?? _flexibleFloor;
    }
    return need <= width;
  }

  Widget _table(BuildContext context, WaxColors colors) {
    final shown = columns;
    return Container(
      decoration: BoxDecoration(
        borderRadius: WaxRadius.card,
        border: Border.all(color: colors.hairline),
      ),
      clipBehavior: Clip.antiAlias,
      child: Column(
        children: <Widget>[
          // Pinned by construction rather than by a scroll listener: the
          // page scrolls, not the table, so the header stays at the top
          // of its own box and the rows below it are ordinary children.
          // A table that scrolled inside the page would trap a wheel
          // gesture aimed at the page.
          Container(
            color: colors.surface2,
            padding: const EdgeInsets.symmetric(
              horizontal: WaxSpace.s12,
              vertical: WaxSpace.s8,
            ),
            child: Row(
              children: <Widget>[
                for (final (i, column) in shown.indexed) ...<Widget>[
                  if (i > 0) const SizedBox(width: _columnGap),
                  _headerCell(colors, column),
                ],
                if (trailing != null) const SizedBox(width: WaxSpace.s40),
              ],
            ),
          ),
          for (final (index, (key, id, row)) in _keyed().indexed)
            _TableRow<T>(
              key: key,
              columns: shown,
              row: row,
              name: _nameOf(row, id),
              semanticsId: rowSemanticsId?.call(id),
              onTap: onRowTap,
              trailing: trailing,
              striped: index.isOdd,
            ),
        ],
      ),
    );
  }

  /// Each row with its id and a key from it, numbered among the rows that
  /// share the id. A row moves with its record rather than handing its
  /// place, and its semantics node, to whatever lands there: Flutter
  /// resends a node only when something besides its identifier changed.
  Iterable<(Key, String, T)> _keyed() sync* {
    final seen = <String, int>{};
    for (final row in rows) {
      final id = rowId(row);
      final n = seen[id] = (seen[id] ?? -1) + 1;
      yield (ValueKey<(String, int)>((id, n)), id, row);
    }
  }

  /// What a row is read out as: its [rowLabel], else its primary fields,
  /// or its id where no primary column has text. A tappable row is one
  /// node over its cells, so this is all a screen reader says of it.
  String _nameOf(T row, String id) {
    if (rowLabel case final label?) return label(row);
    final fields = <String>[
      for (final column in columns)
        if (column.priority == WaxColumnPriority.primary)
          if (column.text case final text?) text(row),
    ];
    return fields.isEmpty ? id : fields.join(', ');
  }

  Widget _headerCell(WaxColors colors, WaxColumn<T> column) {
    final label = Text(
      column.label,
      style: WaxType.overline.copyWith(color: colors.textSecondary),
      textAlign: column.numeric ? TextAlign.end : TextAlign.start,
      overflow: TextOverflow.ellipsis,
    );
    if (column.width != null) {
      return SizedBox(width: column.width, child: label);
    }
    return Expanded(child: label);
  }

  Widget _cards(BuildContext context, WaxColors colors) {
    return Column(
      children: <Widget>[
        for (final (key, id, row) in _keyed())
          Padding(
            key: key,
            padding: const EdgeInsets.only(bottom: WaxSpace.s8),
            child: _RowCard<T>(
              columns: columns,
              row: row,
              name: _nameOf(row, id),
              semanticsId: rowSemanticsId?.call(id),
              detailSemanticsId: rowDetailSemanticsId?.call(id),
              onTap: onRowTap,
              trailing: trailing,
            ),
          ),
      ],
    );
  }
}

/// Between two cells, so a right-aligned number never meets the text of
/// the column after it. The header and the rows share it and stay aligned.
const double _columnGap = WaxSpace.s16;

class _TableRow<T> extends StatelessWidget {
  const _TableRow({
    required this.columns,
    required this.row,
    required this.name,
    required this.striped,
    this.semanticsId,
    this.onTap,
    this.trailing,
    super.key,
  });

  final List<WaxColumn<T>> columns;
  final T row;
  final String name;
  final bool striped;
  final String? semanticsId;
  final void Function(T row)? onTap;
  final Widget Function(BuildContext context, T row)? trailing;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final cells = Padding(
      padding: const EdgeInsets.symmetric(vertical: WaxSpace.s8),
      child: Row(
        children: <Widget>[
          for (final (i, column) in columns.indexed) ...<Widget>[
            if (i > 0) const SizedBox(width: _columnGap),
            _cell(context, column),
          ],
        ],
      ),
    );
    final Widget body;
    if (onTap == null) {
      body = Semantics(identifier: semanticsId, container: true, child: cells);
    } else {
      body = WaxInkTappable(
        label: name,
        semanticsId: semanticsId,
        surface: striped ? colors.surface1 : colors.canvas,
        onPressed: () => onTap!(row),
        child: cells,
      );
    }
    return Container(
      color: striped ? colors.surface1 : Colors.transparent,
      padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s12),
      constraints: const BoxConstraints(minHeight: 44),
      child: Row(
        children: <Widget>[
          Expanded(child: body),
          // Outside the row's control: a tappable row reports as one
          // button and excludes what is under it, so a control drawn
          // within would have no handle at all.
          if (trailing != null)
            SizedBox(width: WaxSpace.s40, child: trailing!(context, row)),
        ],
      ),
    );
  }

  Widget _cell(BuildContext context, WaxColumn<T> column) {
    final child = Align(
      alignment: column.numeric
          ? AlignmentDirectional.centerEnd
          : AlignmentDirectional.centerStart,
      child: column.cell(context, row),
    );
    if (column.width != null) {
      return SizedBox(width: column.width, child: child);
    }
    return Expanded(child: child);
  }
}

/// One row where the table cannot be a table: the primary field as a
/// headline, the secondary fields under it, and the whole record behind
/// a tap.
class _RowCard<T> extends StatelessWidget {
  const _RowCard({
    required this.columns,
    required this.row,
    required this.name,
    this.semanticsId,
    this.detailSemanticsId,
    this.onTap,
    this.trailing,
  });

  final List<WaxColumn<T>> columns;
  final T row;
  final String name;
  final String? semanticsId;
  final String? detailSemanticsId;
  final void Function(T row)? onTap;
  final Widget Function(BuildContext context, T row)? trailing;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final primary = columns.where(
      (c) => c.priority == WaxColumnPriority.primary,
    );
    final secondary = columns.where(
      (c) => c.priority == WaxColumnPriority.secondary,
    );
    // The detail channel, which has no room on a card. It is one tap
    // away rather than dropped: a column marked detail used to vanish
    // entirely below sidebar width, so a phone simply could not see it.
    final details = columns
        .where((c) => c.priority == WaxColumnPriority.detail)
        .toList();
    final fields = Padding(
      padding: const EdgeInsets.symmetric(vertical: WaxSpace.s12),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          for (final column in primary)
            DefaultTextStyle.merge(
              style: WaxType.titleItem.copyWith(color: colors.textPrimary),
              child: column.cell(context, row),
            ),
          for (final column in secondary)
            Padding(
              padding: const EdgeInsets.only(top: WaxSpace.s4),
              child: Row(
                children: <Widget>[
                  SizedBox(
                    width: 96,
                    child: Text(
                      column.label,
                      style: WaxType.caption.copyWith(
                        color: colors.textTertiary,
                      ),
                    ),
                  ),
                  Expanded(child: column.cell(context, row)),
                ],
              ),
            ),
        ],
      ),
    );
    final Widget body;
    if (onTap == null) {
      body = Semantics(identifier: semanticsId, container: true, child: fields);
    } else {
      body = WaxInkTappable(
        label: name,
        semanticsId: semanticsId,
        borderRadius: WaxRadius.card,
        surface: colors.canvas,
        onPressed: () => onTap!(row),
        child: fields,
      );
    }
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s12),
      decoration: BoxDecoration(
        color: colors.surface1,
        borderRadius: WaxRadius.card,
        border: Border.all(color: colors.hairline),
      ),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          Expanded(child: body),
          // Beside the card's control, never inside it, for the same
          // reason the table row keeps its trailing outside.
          if (details.isNotEmpty)
            Padding(
              padding: const EdgeInsets.only(top: WaxSpace.s12),
              child: WaxIconButton(
                glyph: WaxIcons.info,
                label: context.waxL10n.consoleDetailsFor(name),
                size: 16,
                semanticsId: detailSemanticsId,
                onPressed: () => _showDetails(context, colors),
              ),
            ),
          if (trailing != null)
            Padding(
              padding: const EdgeInsets.only(top: WaxSpace.s12),
              child: trailing!(context, row),
            ),
        ],
      ),
    );
  }
}

/// The whole record, for a card that cannot show it.
///
/// Every column, not only the detail ones: somebody who opened this
/// wants the row, and reading half of it here and half of it behind
/// them is worse than repeating four lines. [WaxColumn.text] is what
/// this reads, which is the field's whole purpose - a column whose cell
/// is a control has none and is simply absent, because a switch in a
/// read-only sheet is a control that lies.
extension _RowCardDetails<T> on _RowCard<T> {
  void _showDetails(BuildContext context, WaxColors colors) {
    showWaxSheet<void>(
      context: context,
      backgroundColor: colors.surface2,
      builder: (context) => SafeArea(
        child: Padding(
          padding: const EdgeInsets.fromLTRB(
            WaxSpace.s20,
            0,
            WaxSpace.s20,
            WaxSpace.s24,
          ),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              for (final column in columns)
                if (column.text != null)
                  MonoDetailRow(label: column.label, value: column.text!(row)),
            ],
          ),
        ),
      ),
    );
  }
}

/// A dashboard number: what it is, what it says, and where it goes.
///
/// The console's status row is made of these. Every line is a fixed slot,
/// one line each, and the label row is as tall as its glyph, so a tile is
/// as tall as any other at a given text scale whatever it holds; a
/// [WaxStatGrid] holds the caption slot open across a whole row of them.
class StatTile extends StatefulWidget {
  const StatTile({
    required this.label,
    required this.value,
    this.caption,
    this.glyph,
    this.tone,
    this.onTap,
    this.semanticsId,
    super.key,
  });

  final String label;

  /// Cut to one line, like [caption], and recovered the same way.
  final String value;

  /// A line under the number: what it means, or what to do about it.
  /// Cut to one line; the whole of it is in the tile's spoken label, and
  /// in a tooltip where it is cut, which keyboard focus shows.
  final String? caption;

  final WaxGlyph? glyph;

  /// The number's colour where it carries a verdict (a failing health
  /// score, a queue with work in it). Null draws it in the text colour,
  /// which is what most tiles want.
  final Color? tone;

  /// Where the tile doors into. A tile with nowhere to go is not
  /// tappable, and says so to a screen reader by not being a button; it
  /// is a tab stop only while its room cuts a line.
  final VoidCallback? onTap;

  final String? semanticsId;

  static const double _glyphSize = 14;

  @override
  State<StatTile> createState() => _StatTileState();
}

class _StatTileState extends State<StatTile> {
  /// Which of the tile's lines its room cuts. The tile carries their whole
  /// text as its own tooltip, so keyboard focus on it shows them as a
  /// pointer resting on them would.
  bool _valueCut = false;
  bool _captionCut = false;

  void _valueCutIs(bool cut) {
    if (cut != _valueCut) setState(() => _valueCut = cut);
  }

  void _captionCutIs(bool cut) {
    if (cut != _captionCut) setState(() => _captionCut = cut);
  }

  @override
  void didUpdateWidget(StatTile old) {
    super.didUpdateWidget(old);
    // Gone with its line; a caption that comes back is measured afresh.
    if (widget.caption == null) _captionCut = false;
  }

  @override
  Widget build(BuildContext context) {
    final StatTile(
      :label,
      :value,
      :caption,
      :glyph,
      :tone,
      :onTap,
      :semanticsId,
    ) = widget;
    final colors = WaxColors.of(context);
    final captionStyle = WaxType.caption.copyWith(color: colors.textTertiary);
    final reserve =
        context
            .dependOnInheritedWidgetOfExactType<_StatGridScope>()
            ?.reserveCaption ??
        false;
    final body = Container(
      padding: const EdgeInsets.all(WaxSpace.s16),
      decoration: BoxDecoration(
        color: colors.surface1,
        borderRadius: WaxRadius.card,
        border: Border.all(color: colors.hairline),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        mainAxisSize: MainAxisSize.min,
        children: <Widget>[
          // As tall as the glyph, drawn or not: the glyph does not scale
          // with text and a small text scale would otherwise set the
          // label row lower than it.
          ConstrainedBox(
            constraints: const BoxConstraints(minHeight: StatTile._glyphSize),
            child: Row(
              children: <Widget>[
                if (glyph != null) ...<Widget>[
                  WaxIcon(
                    glyph,
                    size: StatTile._glyphSize,
                    color: colors.textSecondary,
                  ),
                  const SizedBox(width: WaxSpace.s8),
                ],
                Expanded(
                  child: Text(
                    label,
                    style: WaxType.overline.copyWith(
                      color: colors.textSecondary,
                    ),
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
              ],
            ),
          ),
          const SizedBox(height: WaxSpace.s8),
          _OneLine(
            value,
            style: WaxType.titleEntity.copyWith(
              color: tone ?? colors.textPrimary,
            ),
            onCut: _valueCutIs,
          ),
          if (caption != null || reserve)
            Padding(
              padding: const EdgeInsets.only(top: WaxSpace.s4),
              child: ReservedSize(
                alignment: AlignmentDirectional.topStart,
                reserve: Text(' ', style: captionStyle, maxLines: 1),
                child: caption == null
                    ? const SizedBox.shrink()
                    : _OneLine(
                        caption,
                        style: captionStyle,
                        onCut: _captionCutIs,
                      ),
              ),
            ),
        ],
      ),
    );
    final spoken = caption == null
        ? context.waxL10n.consoleStat(label, value)
        : context.waxL10n.consoleStatWithCaption(label, value, caption);
    final cut = <String>[
      if (_valueCut) value,
      if (_captionCut && caption != null) caption,
    ];
    final tooltip = cut.isEmpty ? null : cut.join('\n');
    // The whole tile reads as one thing either way: as a button when it
    // goes somewhere, and as a labelled value when it does not. Either way
    // it carries what its room cut, which keyboard focus shows, so a tile
    // with nowhere to go is a stop only while it has that to show.
    if (onTap == null) {
      return WaxTappable(
        label: spoken,
        semanticsId: semanticsId,
        borderRadius: WaxRadius.card,
        onPressed: null,
        inert: true,
        tooltip: tooltip,
        tooltipOnLongPress: true,
        child: body,
      );
    }
    return WaxInkTappable(
      label: spoken,
      semanticsId: semanticsId,
      borderRadius: WaxRadius.card,
      onPressed: onTap,
      tooltip: tooltip,
      // The cut text has no other way onto a touch screen.
      tooltipOnLongPress: true,
      child: body,
    );
  }
}

/// A tile's line cut to one line, which tells the tile when its room cuts
/// it, so the tile can carry the whole of it.
///
/// The cut is read off the laid-out paragraph rather than measured from
/// the incoming width in a [LayoutBuilder], which cannot answer a dry
/// layout and so breaks any parent that asks for one.
class _OneLine extends StatefulWidget {
  const _OneLine(this.text, {required this.style, required this.onCut});

  final String text;
  final TextStyle style;

  /// Told when the room starts or stops cutting the line.
  final ValueChanged<bool> onCut;

  @override
  State<_OneLine> createState() => _OneLineState();
}

class _OneLineState extends State<_OneLine> {
  bool _cut = false;

  void _setCut(bool cut) {
    if (!mounted || cut == _cut) return;
    _cut = cut;
    widget.onCut(cut);
  }

  @override
  void initState() {
    super.initState();
    // Tells the tile where a line new to it stands, once it has been
    // measured, so the tile never keeps a cut from text it no longer shows.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) widget.onCut(_cut);
    });
  }

  @override
  Widget build(BuildContext context) => _CutProbe(
    onChanged: _setCut,
    child: Text(
      widget.text,
      style: widget.style,
      maxLines: 1,
      overflow: TextOverflow.ellipsis,
    ),
  );
}

class _CutProbe extends SingleChildRenderObjectWidget {
  const _CutProbe({required this.onChanged, required super.child});

  final ValueChanged<bool> onChanged;

  @override
  RenderObject createRenderObject(BuildContext context) =>
      _RenderCutProbe(onChanged);

  @override
  void updateRenderObject(BuildContext context, _RenderCutProbe renderObject) {
    renderObject.onChanged = onChanged;
  }
}

class _RenderCutProbe extends RenderProxyBox {
  _RenderCutProbe(this.onChanged);

  ValueChanged<bool> onChanged;
  bool _cut = false;

  @override
  void performLayout() {
    super.performLayout();
    final cut = _paragraph(child)?.didExceedMaxLines ?? false;
    if (cut == _cut) return;
    _cut = cut;
    WidgetsBinding.instance.addPostFrameCallback((_) => onChanged(cut));
  }

  RenderParagraph? _paragraph(RenderObject? node) {
    if (node is RenderParagraph) return node;
    RenderParagraph? found;
    node?.visitChildren((child) => found ??= _paragraph(child));
    return found;
  }
}

/// What a [WaxStatGrid] tells the tiles under it.
class _StatGridScope extends InheritedWidget {
  const _StatGridScope({required this.reserveCaption, required super.child});

  final bool reserveCaption;

  @override
  bool updateShouldNotify(_StatGridScope old) =>
      reserveCaption != old.reserveCaption;
}

/// A row of [StatTile]s that owns their width and spacing, and holds the
/// caption line open on all of them when any one has a caption.
class WaxStatGrid extends StatelessWidget {
  const WaxStatGrid({required this.tiles, super.key});

  /// The width every tile in a grid gets at a text scale of 1; its text
  /// part grows with the text, up to the grid's own width.
  static const double tileWidth = 220;

  final List<StatTile> tiles;

  @override
  Widget build(BuildContext context) {
    final reserve = tiles.any((tile) => tile.caption != null);
    // The text grows and the tile's padding does not, so a fixed width cut
    // the values at large text; large text takes fewer, wider columns. The
    // text part follows the caption's own growth, which is what binds a
    // tile and is not the size-1 point of a nonlinear scale. The wrap's own
    // width holds each tile to the grid.
    final captionSize = WaxType.caption.fontSize!;
    final growth =
        MediaQuery.textScalerOf(context).scale(captionSize) / captionSize;
    const padding = 2 * WaxSpace.s16;
    final width = padding + (tileWidth - padding) * growth;
    return _StatGridScope(
      reserveCaption: reserve,
      child: Wrap(
        spacing: _gap,
        runSpacing: _gap,
        children: <Widget>[
          for (final tile in tiles) _TileSlot(width: width, child: tile),
        ],
      ),
    );
  }

  static const double _gap = WaxSpace.s12;
}

/// A grid tile at [width], or across the whole row where two tiles do
/// not fit side by side (a phone): a lone tile at the grid's width would
/// leave the rest of its row empty. Decided in layout, against the row
/// the wrap hands it, and answered for intrinsic sizes too, which a
/// golden's table and a dialog ask for.
class _TileSlot extends SingleChildRenderObjectWidget {
  const _TileSlot({required this.width, required Widget super.child});

  final double width;

  @override
  RenderObject createRenderObject(BuildContext context) =>
      _RenderTileSlot(width);

  @override
  void updateRenderObject(BuildContext context, RenderObject renderObject) {
    (renderObject as _RenderTileSlot).width = width;
  }
}

class _RenderTileSlot extends RenderProxyBox {
  _RenderTileSlot(this._width);

  double _width;
  set width(double value) {
    if (value == _width) return;
    _width = value;
    markNeedsLayout();
  }

  /// The width a tile takes in a row [available] wide.
  double _within(double available) =>
      available.isFinite && available < 2 * _width + WaxStatGrid._gap
      ? available
      : _width;

  BoxConstraints _childConstraints(BoxConstraints constraints) =>
      BoxConstraints.tightFor(
        width: constraints.constrainWidth(_within(constraints.maxWidth)),
      );

  @override
  void performLayout() {
    final child = this.child;
    if (child == null) {
      size = constraints.smallest;
      return;
    }
    child.layout(_childConstraints(constraints), parentUsesSize: true);
    size = constraints.constrain(child.size);
  }

  @override
  Size computeDryLayout(BoxConstraints constraints) {
    final child = this.child;
    if (child == null) return constraints.smallest;
    return constraints.constrain(
      child.getDryLayout(_childConstraints(constraints)),
    );
  }

  @override
  double computeMinIntrinsicWidth(double height) => _width;

  @override
  double computeMaxIntrinsicWidth(double height) => _width;

  @override
  double computeMinIntrinsicHeight(double width) =>
      child?.getMinIntrinsicHeight(_within(width)) ?? 0;

  @override
  double computeMaxIntrinsicHeight(double width) =>
      child?.getMaxIntrinsicHeight(_within(width)) ?? 0;
}

/// One headline number with its caption underneath: the bare figure a
/// row of them is built from, where [StatTile] is a bordered card with a
/// glyph and somewhere to go.
class StatFigure extends StatelessWidget {
  const StatFigure({required this.value, required this.caption, super.key});

  final String value;

  /// The line under the value, as on a [StatTile].
  final String caption;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    // Merged, so the tile announces "2h 6m listened" as one thing. Left
    // unmerged, three tiles side by side merge by geometry instead -
    // every value on one line and every caption on the next, which reads
    // as "2h 6m 10 1m listened sessions time saved" and is three
    // numbers nobody can attach to anything.
    return MergeSemantics(
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          // Tabular figures, which keep a row of them from shifting
          // sideways as they tick over.
          Text(
            value,
            style: WaxType.titleEntity.copyWith(
              color: colors.textPrimary,
              fontFeatures: const <FontFeature>[FontFeature.tabularFigures()],
            ),
          ),
          Text(
            caption,
            style: WaxType.caption.copyWith(color: colors.textTertiary),
          ),
        ],
      ),
    );
  }
}

/// The typed destructive confirmation: an action whose consequence
/// cannot be undone asks for the word back before it runs.
///
/// One implementation, because three screens had grown three of them and
/// the fourth would have grown a fourth. The confirm control stays
/// disabled until the typed text matches, so a muscle-memory double tap
/// through the dialog is not a delete. Without a `message` it draws the
/// title and the word field alone.
Future<bool> showTypedConfirm(
  BuildContext context, {
  required String title,
  required String confirmWord,
  required String confirmLabel,
  String? message,
  String? fieldSemanticsId,
  String? confirmSemanticsId,
  String? cancelSemanticsId,
}) async {
  final confirmed = await showDialog<bool>(
    context: context,
    builder: (context) => _TypedConfirmDialog(
      title: title,
      message: message,
      confirmWord: confirmWord,
      confirmLabel: confirmLabel,
      fieldSemanticsId: fieldSemanticsId,
      confirmSemanticsId: confirmSemanticsId,
      cancelSemanticsId: cancelSemanticsId,
    ),
  );
  return confirmed ?? false;
}

/// The plain two-button confirmation, for an action the server can put
/// back: the title, what it does, Cancel, and the action.
Future<bool> showPlainConfirm(
  BuildContext context, {
  required String title,
  required String message,
  required String confirmLabel,
  String? confirmSemanticsId,
  String? cancelSemanticsId,
}) async {
  final confirmed = await showDialog<bool>(
    context: context,
    builder: (dialogContext) {
      final colors = WaxColors.of(dialogContext);
      return AlertDialog(
        backgroundColor: colors.surface2,
        title: Text(title),
        content: WaxProse(
          message,
          style: WaxType.body.copyWith(color: colors.textSecondary),
        ),
        actions: <Widget>[
          WaxButton(
            label: dialogContext.waxL10n.consoleCancel,
            kind: WaxButtonKind.text,
            semanticsId: cancelSemanticsId,
            onPressed: () => Navigator.of(dialogContext).pop(false),
          ),
          WaxButton(
            label: confirmLabel,
            semanticsId: confirmSemanticsId,
            onPressed: () => Navigator.of(dialogContext).pop(true),
          ),
        ],
      );
    },
  );
  return confirmed ?? false;
}

class _TypedConfirmDialog extends StatefulWidget {
  const _TypedConfirmDialog({
    required this.title,
    required this.confirmWord,
    required this.confirmLabel,
    this.message,
    this.fieldSemanticsId,
    this.confirmSemanticsId,
    this.cancelSemanticsId,
  });

  final String title;
  final String? message;
  final String confirmWord;
  final String confirmLabel;
  final String? fieldSemanticsId;
  final String? confirmSemanticsId;
  final String? cancelSemanticsId;

  @override
  State<_TypedConfirmDialog> createState() => _TypedConfirmDialogState();
}

class _TypedConfirmDialogState extends State<_TypedConfirmDialog> {
  final TextEditingController _controller = TextEditingController();
  bool _matches = false;

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return AlertDialog(
      backgroundColor: colors.surface2,
      title: Text(widget.title),
      content: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          // The message alone: the field below keeps out of the
          // selection area, which would take its focus on a held press.
          if (widget.message case final message?) ...<Widget>[
            WaxProse(
              message,
              style: WaxType.body.copyWith(color: colors.textSecondary),
            ),
            const SizedBox(height: WaxSpace.s16),
          ],
          WaxTextField(
            // Drawn, and this is the dialog that most needs it: the
            // label is the only place the word to type appears. The
            // body above, when there is one, is the caller's warning and
            // names the thing being destroyed rather than the word - so
            // without this the dialog is a title, a blank box, and a
            // destructive button that can never enable.
            label: context.waxL10n.consoleConfirmHint(widget.confirmWord),
            controller: _controller,
            semanticsId: widget.fieldSemanticsId,
            onChanged: (value) {
              final matches = value.trim() == widget.confirmWord;
              if (matches != _matches) setState(() => _matches = matches);
            },
          ),
        ],
      ),
      actions: <Widget>[
        WaxButton(
          label: context.waxL10n.consoleCancel,
          kind: WaxButtonKind.text,
          semanticsId: widget.cancelSemanticsId,
          onPressed: () => Navigator.of(context).pop(false),
        ),
        WaxButton(
          label: widget.confirmLabel,
          kind: WaxButtonKind.destructive,
          semanticsId: widget.confirmSemanticsId,
          onPressed: _matches ? () => Navigator.of(context).pop(true) : null,
        ),
      ],
    );
  }
}
