import 'dart:math' as math;

import 'package:flutter/foundation.dart' show precisionErrorTolerance;
import 'package:flutter/rendering.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

/// The parts of an entry's page, first to last.
enum HeldPart {
  /// The candidates' header.
  header,

  /// One candidate, by its release's id.
  candidate,

  /// The first answer that is no candidate.
  own,

  /// The search under them.
  search,

  /// The tracks' header.
  tracks,

  /// One file in the table of tracks, by its index.
  file,
}

/// The boxes of the parts on the page, kept by each [HeldMark] itself: a
/// key would still name one the frame being laid out has taken away.
class HeldMarks {
  final _boxes = <(HeldPart, Object), RenderBox>{};
}

/// Marks where [part] starts, for the [HeldSliver] around it.
class HeldMark extends SingleChildRenderObjectWidget {
  HeldMark({required this.marks, required this.part, this.id = 0, super.child})
    // Its own, so no mark is ever another's come to its place.
    : super(key: ValueKey<(HeldPart, Object)>((part, id)));

  final HeldMarks marks;
  final HeldPart part;
  final Object id;

  @override
  RenderObject createRenderObject(BuildContext context) =>
      _RenderHeldMark(marks, (part, id));
}

class _RenderHeldMark extends RenderProxyBox {
  _RenderHeldMark(this.marks, this.part);

  final HeldMarks marks;
  final (HeldPart, Object) part;

  @override
  void attach(PipelineOwner owner) {
    super.attach(owner);
    marks._boxes[part] = this;
  }

  @override
  void detach() {
    if (marks._boxes[part] == this) marks._boxes.remove(part);
    super.detach();
  }
}

/// An entry's page, whose candidates come and go while it is read: what
/// somebody looks at or types in stays in place as what is above it changes
/// height, the scroll moving with it in the same frame.
///
/// That is the search while somebody types in it, else the first part the
/// view draws whole: the candidates' header while it is in view, so what
/// comes under it comes into view. At the very top of the page nothing but
/// the search is held.
class HeldSliver extends SingleChildRenderObjectWidget {
  const HeldSliver({
    required this.marks,
    required this.typing,
    required Widget super.child,
    super.key,
  });

  final HeldMarks marks;

  /// Whether somebody is typing in the search, asked as the page is laid
  /// out.
  final bool Function() typing;

  @override
  RenderObject createRenderObject(BuildContext context) =>
      _RenderHeldSliver(marks, typing);

  @override
  void updateRenderObject(BuildContext context, RenderObject renderObject) =>
      (renderObject as _RenderHeldSliver)
        ..marks = marks
        ..typing = typing;
}

/// Where each part drawn starts, from the top of the page.
typedef _Places = Map<(HeldPart, Object), double>;

class _RenderHeldSliver extends RenderSliverToBoxAdapter {
  _RenderHeldSliver(this.marks, this.typing);

  HeldMarks marks;
  bool Function() typing;

  /// As last laid out.
  _Places? _places;

  @override
  void performLayout() {
    super.performLayout();
    final was = _places;
    final now = _places = {
      for (final MapEntry(key: part, value: box) in marks._boxes.entries)
        part: box.localToGlobal(Offset.zero, ancestor: child).dy,
    };
    if (was == null) return;
    final held = _held(was, now);
    if (held == null) return;
    final moved = now[held]! - was[held]!;
    if (moved.abs() < precisionErrorTolerance) return;
    // No further than the page's own end, nor than its top.
    final top = constraints.scrollOffset;
    final end = child!.size.height - constraints.viewportMainAxisExtent;
    final shift = math.max(math.min(moved, end - top), -top);
    if (shift.abs() < precisionErrorTolerance) return;
    geometry = SliverGeometry(scrollOffsetCorrection: shift);
  }

  /// The part of the page that stays where it is as it goes from [was] to
  /// [now], one both of them have.
  (HeldPart, Object)? _held(_Places was, _Places now) {
    // A part's words are whole inside its padding.
    final top = constraints.scrollOffset - WaxSpace.s4;
    final bottom = top + constraints.viewportMainAxisExtent;

    /// The first of [part] the view draws whole.
    (HeldPart, Object)? whole(HeldPart part) {
      (HeldPart, Object)? first;
      for (final MapEntry(key: mark, value: at) in was.entries) {
        if (mark.$1 != part || !now.containsKey(mark)) continue;
        if (at < top || at >= bottom) continue;
        if (first == null || at < was[first]!) first = mark;
      }
      return first;
    }

    /// [part] where it starts above the view.
    (HeldPart, Object)? begun(HeldPart part) {
      final mark = (part, 0);
      final at = was[mark];
      return at != null && at < top && now.containsKey(mark) ? mark : null;
    }

    final search = begun(HeldPart.search) ?? whole(HeldPart.search);
    if (search != null && begun(HeldPart.tracks) == null && typing()) {
      return search;
    }
    if (constraints.scrollOffset <= 0) return null;
    for (final part in HeldPart.values) {
      if (whole(part) case final mark?) return mark;
    }
    return begun(HeldPart.tracks) ?? search ?? begun(HeldPart.header);
  }
}
