import 'dart:math' as math;

import 'package:flutter/rendering.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

/// Fails where something shares the strip a scrollbar is drawn in, for
/// every vertical scrollbar on screen, scrolled or not:
///
///  * something stacked over the strip, which hides the thumb and takes
///    its presses;
///  * text, a glyph, a field, a switch or a slider inside the list that
///    the thumb is drawn over;
///  * another scrollbar.
///
/// Run it on a platform that draws scrollbars. A row's ink and a button's
/// empty edge may lie in the strip.
void expectScrollLanesClear(WidgetTester tester, String reason) =>
    expect(scrollLaneFaults(tester), isEmpty, reason: reason);

/// What [expectScrollLanesClear] finds wrong, a line each.
List<String> scrollLaneFaults(WidgetTester tester) {
  final faults = <String>[];
  final lanes = <(Element, Rect)>[];
  for (final bar in find.byType(Scrollbar).evaluate()) {
    if (_inField(bar) || !_onTop(bar)) continue;
    final box = bar.renderObject! as RenderBox;
    final shown = _shown(box, _rectOf(box));
    if (shown.isEmpty) continue;
    final lane = Rect.fromLTRB(
      shown.right - WaxScrollLane.width,
      shown.top,
      shown.right,
      shown.bottom,
    );
    final name = 'the bar at $lane';
    for (final (other, at) in lanes) {
      if (_meets(at, lane) && !_filledBy(other, bar)) {
        faults.add('$name shares $at');
      }
    }
    lanes.add((bar, lane));
    _over(tester, bar, lane, name, faults);
    _under(bar, lane, name, faults);
  }
  return faults;
}

/// Whether [bar] is a multi-line field's own.
bool _inField(Element bar) =>
    bar.findAncestorWidgetOfExactType<EditableText>() != null;

/// Whether [inner] is a list in what fills the page [outer] scrolls, which
/// then never has anything to scroll and draws no thumb. A page that merely
/// has nothing to scroll today is not one.
bool _filledBy(Element outer, Element inner) {
  final fill = inner.findAncestorWidgetOfExactType<WaxSliverFill>();
  final positions = (outer.widget as Scrollbar).controller?.positions;
  return fill != null &&
      positions != null &&
      positions.every((p) => p.maxScrollExtent == 0);
}

/// Whether nothing is pushed over the page [bar] is on, in its navigator
/// or in one around it.
bool _onTop(Element bar) {
  BuildContext? at = bar;
  while (at != null) {
    final route = ModalRoute.of(at);
    if (route == null) return true;
    if (!route.isCurrent) return false;
    at = route.navigator?.context;
  }
  return true;
}

/// What is hit down the strip and is not the list [bar] belongs to.
void _over(
  WidgetTester tester,
  Element bar,
  Rect lane,
  String name,
  List<String> faults,
) {
  final own = bar.renderObject!;
  final met = <String>{};
  for (var y = lane.top + 2; y < lane.bottom; y += 6) {
    final path = tester.hitTestOnBinding(Offset(lane.center.dx, y)).path;
    if (path.any((entry) => entry.target == own)) continue;
    final target = path
        .map((entry) => entry.target)
        .whereType<RenderBox>()
        .firstOrNull;
    met.add(
      '${target?.debugCreator ?? target}'.split(' ← ').take(6).join(' < '),
    );
  }
  for (final target in met) {
    faults.add('$name is covered by $target');
  }
}

/// What the list under [bar] draws into the strip.
void _under(Element bar, Rect lane, String name, List<String> faults) {
  void check(RenderBox box, Rect rect, String what) {
    final seen = _shown(box, rect);
    if (!seen.isEmpty && _meets(seen, lane)) {
      faults.add('$name is drawn over $what at $seen');
    }
  }

  void visit(Element element) {
    // What a sideways list holds passes under the strip as it scrolls.
    if (element.widget case Scrollable(:final axisDirection)
        when axisDirectionToAxis(axisDirection) == Axis.horizontal) {
      return;
    }
    if (element.widget case Offstage(offstage: true)) return;
    final render = element is RenderObjectElement ? element.renderObject : null;
    if (render is RenderParagraph && render.hasSize) {
      final text = render.text.toPlainText();
      final boxes = render.getBoxesForSelection(
        TextSelection(baseOffset: 0, extentOffset: text.length),
      );
      for (final line in boxes) {
        // The space a line wraps at hangs past its end, drawn as nothing.
        final drawn = render.softWrap
            ? line.toRect().intersect(Offset.zero & render.size)
            : line.toRect();
        check(render, _globally(render, drawn), '"$text"');
      }
    }
    if (element.widget
        case WaxTextField() ||
            SearchField() ||
            TextField() ||
            WaxSwitch() ||
            WaxSegmented() ||
            WaxSlider() ||
            Slider()) {
      final box = element.renderObject! as RenderBox;
      check(box, _rectOf(box), '${element.widget.runtimeType}');
      return;
    }
    element.visitChildren(visit);
  }

  bar.visitChildren(visit);
}

/// More than a hairline of overlap.
bool _meets(Rect a, Rect b) {
  final both = a.intersect(b);
  return both.width > 0.5 && both.height > 0.5;
}

Rect _rectOf(RenderBox box) => _globally(box, Offset.zero & box.size);

Rect _globally(RenderBox box, Rect rect) =>
    MatrixUtils.transformRect(box.getTransformTo(null), rect);

/// The part of [rect] that the viewports and clips around [box] show.
Rect _shown(RenderBox box, Rect rect) {
  var shown = rect;
  for (RenderObject? at = box.parent; at != null; at = at.parent) {
    if (at is RenderView) {
      shown = shown.intersect(Offset.zero & at.size);
    } else if (at is RenderBox &&
        (at is RenderAbstractViewport || at is RenderClipRect)) {
      shown = shown.intersect(_rectOf(at));
    }
    if (shown.width <= 0 || shown.height <= 0) return Rect.zero;
  }
  return Rect.fromLTRB(
    math.max(0, shown.left),
    math.max(0, shown.top),
    shown.right,
    shown.bottom,
  );
}
