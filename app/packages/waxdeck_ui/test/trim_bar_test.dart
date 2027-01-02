import 'package:flutter/gestures.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

/// The bar that sets where a track starts and ends inside its file, over a
/// hundred seconds drawn four pixels to the second.
const _length = Duration(seconds: 100);

class _Ends {
  Duration start;
  Duration end;
  _Ends(this.start, this.end);

  final List<Duration> starts = <Duration>[];
  final List<Duration> ends = <Duration>[];
}

Future<_Ends> _pump(
  WidgetTester tester, {
  Duration start = const Duration(seconds: 20),
  Duration end = const Duration(seconds: 80),
  bool enabled = true,
  TextDirection direction = TextDirection.ltr,
  ScrollController? scroll,
}) async {
  tester.view.physicalSize = const Size(448, 600);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final held = _Ends(start, end);
  final bar = StatefulBuilder(
    builder: (context, setState) => WaxTrimBar(
      length: _length,
      start: held.start,
      end: held.end,
      startLabel: 'Start',
      endLabel: 'End',
      startSemanticsId: 'start',
      endSemanticsId: 'end',
      onStart: !enabled
          ? null
          : (at) => setState(() {
              held.start = at;
              held.starts.add(at);
            }),
      onEnd: !enabled
          ? null
          : (at) => setState(() {
              held.end = at;
              held.ends.add(at);
            }),
    ),
  );
  await tester.pumpWidget(
    MaterialApp(
      theme: buildWaxTheme(),
      home: Directionality(
        textDirection: direction,
        child: Scaffold(
          body: scroll == null
              ? Center(child: bar)
              : ListView(
                  controller: scroll,
                  children: <Widget>[bar, const SizedBox(height: 2000)],
                ),
        ),
      ),
    ),
  );
  return held;
}

/// Where [at] is drawn.
Offset _at(WidgetTester tester, Duration at) {
  final bar = tester.getRect(find.byType(WaxTrimBar));
  return Offset(
    bar.left + 24 + 400 * (at.inMilliseconds / _length.inMilliseconds),
    bar.center.dy,
  );
}

const _slop = Offset(kTouchSlop + 2, 0);

void main() {
  testWidgets('a dragged start follows the finger and leaves the end', (
    tester,
  ) async {
    final held = await _pump(tester);
    final from = _at(tester, const Duration(seconds: 20));
    final gesture = await tester.startGesture(from);
    await gesture.moveBy(_slop);
    await gesture.moveTo(from + const Offset(40, 0));
    await tester.pump();

    expect(held.start, const Duration(seconds: 30), reason: 'before release');
    await gesture.moveTo(from + const Offset(80, 0));
    await gesture.up();
    await tester.pump();

    expect(held.start, const Duration(seconds: 40));
    expect(held.ends, isEmpty);
  });

  testWidgets('a handle dragged to the edge of the bar is at the edge of the '
      'file', (tester) async {
    final held = await _pump(tester);
    await tester.dragFrom(
      _at(tester, const Duration(seconds: 80)),
      const Offset(200, 0),
    );
    await tester.dragFrom(
      _at(tester, const Duration(seconds: 20)),
      const Offset(-200, 0),
    );
    await tester.pump();

    expect(held.end, _length);
    expect(held.start, Duration.zero);
  });

  testWidgets('the handles cannot cross', (tester) async {
    final held = await _pump(tester);
    await tester.dragFrom(
      _at(tester, const Duration(seconds: 20)),
      const Offset(390, 0),
    );
    await tester.pump();
    expect(held.start, lessThan(held.end));
    expect(held.start, greaterThan(const Duration(seconds: 79)));

    // Side by side each is still reached from its own side.
    await tester.dragFrom(
      _at(tester, held.end) + const Offset(10, 0),
      const Offset(-300, 0),
    );
    await tester.pump();
    expect(held.end, greaterThan(held.start));
    await tester.dragFrom(
      _at(tester, held.start) - const Offset(10, 0),
      const Offset(-200, 0),
    );
    await tester.pump();
    expect(held.start, lessThan(const Duration(seconds: 50)));
    expect(held.end, greaterThan(const Duration(seconds: 79)));
  });

  testWidgets('a press a thumb puts beside a handle does not move it', (
    tester,
  ) async {
    final held = await _pump(tester);
    await tester.tapAt(
      _at(tester, const Duration(seconds: 20)) + const Offset(20, 0),
    );
    await tester.pump();
    expect(held.starts, isEmpty);
    expect(held.ends, isEmpty);
    expect(tester.getSize(find.bySemanticsIdentifier('start')).width, 48);
    expect(
      tester.getSize(find.bySemanticsIdentifier('start')).height,
      greaterThanOrEqualTo(48),
    );
  });

  testWidgets('a click away from both brings the nearer one', (tester) async {
    final held = await _pump(tester);
    await tester.tapAt(_at(tester, const Duration(seconds: 65)));
    await tester.pump();
    expect(held.ends, <Duration>[const Duration(seconds: 65)]);
    expect(held.starts, isEmpty);
  });

  testWidgets('a scroll that begins on it moves nothing', (tester) async {
    final scroll = ScrollController();
    addTearDown(scroll.dispose);
    final held = await _pump(tester, scroll: scroll);
    await tester.dragFrom(
      _at(tester, const Duration(seconds: 50)),
      const Offset(0, -25),
    );
    await tester.pump();
    expect(held.starts, isEmpty);
    expect(held.ends, isEmpty);
  });

  testWidgets('Tab reaches each handle and the arrows step it a second', (
    tester,
  ) async {
    final held = await _pump(tester);
    await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.arrowRight);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.arrowUp);
    await tester.pump();
    expect(held.start, const Duration(seconds: 22));

    await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.arrowLeft);
    await tester.pump();
    expect(held.end, const Duration(seconds: 79));
    expect(held.start, const Duration(seconds: 22));
  });

  testWidgets('a reader hears the time of each handle and can step it', (
    tester,
  ) async {
    final semantics = tester.ensureSemantics();
    final held = await _pump(tester);
    final start = tester.getSemantics(find.bySemanticsIdentifier('start'));
    expect(
      start,
      matchesSemantics(
        identifier: 'start',
        label: 'Start',
        value: '20 seconds of 1 minute 40 seconds',
        increasedValue: '21 seconds of 1 minute 40 seconds',
        decreasedValue: '19 seconds of 1 minute 40 seconds',
        isSlider: true,
        isFocusable: true,
        hasFocusAction: true,
        hasEnabledState: true,
        isEnabled: true,
        hasIncreaseAction: true,
        hasDecreaseAction: true,
      ),
    );
    expect(
      tester.getSemantics(find.bySemanticsIdentifier('end')).value,
      '1 minute 20 seconds of 1 minute 40 seconds',
    );
    tester.semantics.increase(find.semantics.byLabel('End'));
    await tester.pump();
    expect(held.end, const Duration(seconds: 81));
    semantics.dispose();
  });

  testWidgets('time runs left to right in a right-to-left language too', (
    tester,
  ) async {
    final held = await _pump(tester, direction: TextDirection.rtl);
    await tester.dragFrom(
      _at(tester, const Duration(seconds: 20)),
      const Offset(40, 0),
    );
    await tester.pump();
    expect(held.start, const Duration(seconds: 30));
  });

  testWidgets('a bar that is off takes no drag and no keys', (tester) async {
    final held = await _pump(tester, enabled: false);
    await tester.dragFrom(
      _at(tester, const Duration(seconds: 20)),
      const Offset(40, 0),
    );
    await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    await tester.sendKeyEvent(LogicalKeyboardKey.arrowRight);
    await tester.pump();
    expect(held.starts, isEmpty);
    expect(held.ends, isEmpty);
  });
}
