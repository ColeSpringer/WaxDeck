import 'package:waxdeck_ui/waxdeck_ui.dart';

/// A sheet with a list in it: [head], a title and a field say, over [list],
/// over [foot].
///
/// The list alone scrolls. In a short window (a phone on its side, its
/// keyboard up) the head goes along, or no row would have room, and what is
/// being typed in it stays through the change.
class SheetList extends StatefulWidget {
  const SheetList({
    required this.head,
    required this.list,
    this.rows,
    this.foot,
    this.vertical = 0,
    super.key,
  });

  final Widget head;

  /// A sliver.
  final Widget list;

  /// How many rows [list] has, which a screen reader says.
  final int? rows;

  final Widget? foot;

  /// The room over the head and under the foot, halved in a short window.
  final double vertical;

  @override
  State<SheetList> createState() => _SheetListState();
}

class _SheetListState extends State<SheetList> {
  /// The height a window is short under.
  static const double _short = 300;

  final _head = GlobalKey();

  @override
  Widget build(BuildContext context) => LayoutBuilder(
    builder: (context, constraints) {
      final short =
          constraints.maxHeight <
          MediaQuery.textScalerOf(context).scale(_short);
      final head = KeyedSubtree(key: _head, child: widget.head);
      return Padding(
        padding: EdgeInsets.symmetric(
          vertical: short ? widget.vertical / 2 : widget.vertical,
        ),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: <Widget>[
            if (!short) head,
            Flexible(
              child: CustomScrollView(
                shrinkWrap: true,
                semanticChildCount: widget.rows,
                slivers: <Widget>[
                  if (short) SliverToBoxAdapter(child: head),
                  widget.list,
                ],
              ),
            ),
            ?widget.foot,
          ],
        ),
      );
    },
  );
}
