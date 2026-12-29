import 'dart:ui' show CheckedState, SemanticsRole, Tristate;

import 'package:flutter/rendering.dart' show RenderParagraph;
import 'package:flutter/semantics.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

const _long =
    'Long Dive (Extended Remixes and Rarities from the Harbour Sessions), '
    'Mono Tides';

const _badge = 'Album in your library, edition unknown';

const _keys = <String>['a', 'b', 'c', 'd'];

Widget _host(Widget child, {double scale = 1}) => MaterialApp(
  theme: buildWaxTheme(variant: WaxThemeVariant.dark),
  home: Builder(
    builder: (context) => MediaQuery(
      data: MediaQuery.of(context)
          .copyWith(textScaler: TextScaler.linear(scale)),
      child: Scaffold(
        body: Align(
          alignment: Alignment.topCenter,
          // A phone's width.
          child: SizedBox(
            width: 360,
            child: SingleChildScrollView(child: child),
          ),
        ),
      ),
    ),
  ),
);

/// The entry screen's answers: two catalogue rows with scores and bars,
/// a wider gap, then two rows of the entry's own.
class _Picker extends StatefulWidget {
  const _Picker({
    this.initial,
    this.readOnly = false,
    this.disabled = const <String>{},
    this.footerTaps,
    this.painted,
  });

  final String? initial;
  final bool readOnly;
  final Set<String> disabled;
  final List<String>? footerTaps;
  final List<String>? painted;

  @override
  State<_Picker> createState() => _PickerState();
}

class _PickerState extends State<_Picker> {
  late String? _value = widget.initial;

  Widget _row(
    String key, {
    required String name,
    String? figure,
    String? badge,
    String? detail,
    String? note,
    bool footer = false,
  }) => WaxPickRow<String>(
    key: ValueKey<String>('row-$key'),
    value: key,
    leading: const ArtworkImage(size: 48, monogram: ''),
    figure: figure,
    name: name,
    badge: badge,
    detail: detail,
    note: note,
    footer: footer
        ? _Bars(id: key, taps: widget.footerTaps, painted: widget.painted)
        : null,
    enabled: !widget.disabled.contains(key),
    semanticLabel: 'Answer $key',
    semanticsId: 'pick-$key',
  );

  @override
  Widget build(BuildContext context) => WaxPickGroup<String>(
    value: _value,
    onChanged: widget.readOnly ? null : (v) => setState(() => _value = v),
    label: 'Answers',
    semanticsId: 'pick-group',
    children: <Widget>[
      _row(
        'a',
        figure: '96%',
        name: 'Long Dive, Mono Tides',
        badge: _badge,
        detail: '2019, Tidal Works, GB, CD, 1 track',
        note: '2 tracks missing',
        footer: true,
      ),
      const SizedBox(height: WaxSpace.s8),
      _row(
        'b',
        figure: '71%',
        name: _long,
        detail: '2020, Tidal Works, US, Digital Media, 6 tracks',
        footer: true,
      ),
      const SizedBox(height: WaxSpace.s16),
      _row('c', name: 'Long Dive, Mono Tides', detail: 'From the source title'),
      const SizedBox(height: WaxSpace.s8),
      _row('d', name: 'Long Dive, Mono Tides', detail: 'As delivered'),
    ],
  );
}

/// The picked catalogue row's bars, telling a test when they are hit
/// and when they are painted.
class _Bars extends StatelessWidget {
  const _Bars({required this.id, this.taps, this.painted});

  final String id;
  final List<String>? taps;
  final List<String>? painted;

  @override
  Widget build(BuildContext context) => GestureDetector(
    behavior: HitTestBehavior.opaque,
    onTap: () => taps?.add(id),
    child: CustomPaint(
      painter: _PaintRecorder(() => painted?.add(id)),
      child: Wrap(
        spacing: WaxSpace.s16,
        runSpacing: WaxSpace.s4,
        children: <Widget>[
          for (final label in const <String>['Artist', 'Album', 'Year'])
            Row(
              mainAxisSize: MainAxisSize.min,
              children: <Widget>[
                Text(label),
                const SizedBox(width: WaxSpace.s4),
                const SizedBox(width: 48, child: WaxProgressBar(value: 0.8)),
              ],
            ),
        ],
      ),
    ),
  );
}

class _PaintRecorder extends CustomPainter {
  _PaintRecorder(this.onPaint);

  final VoidCallback onPaint;

  @override
  void paint(Canvas canvas, Size size) => onPaint();

  @override
  bool shouldRepaint(_PaintRecorder old) => false;
}

Finder _row(String key) => find.byKey(ValueKey<String>('row-$key'));

/// On the picture, clear of anything the row draws inside its text.
Future<void> _tapRow(WidgetTester tester, String key) async {
  await tester.tapAt(tester.getRect(_row(key)).topLeft + const Offset(24, 24));
  await tester.pump();
}

List<Rect> _rects(WidgetTester tester) => <Rect>[
  for (final key in _keys) tester.getRect(_row(key)),
];

/// The row holding the primary focus, if one does.
String? _focusedRow() => FocusManager.instance.primaryFocus?.context
    ?.findAncestorWidgetOfExactType<WaxPickRow<String>>()
    ?.value;

CheckedState _checked(WidgetTester tester, String key) => tester
    .getSemantics(find.bySemanticsIdentifier('pick-$key'))
    .getSemanticsData()
    .flagsCollection
    .isChecked;

/// The group between two other stops, to tab into and out of.
Widget _between(FocusNode before, Widget group, FocusNode after) => Column(
  children: <Widget>[
    Focus(focusNode: before, child: const SizedBox(height: 10)),
    group,
    Focus(focusNode: after, child: const SizedBox(height: 10)),
  ],
);

void main() {
  group('the no-move rule', () {
    for (final scale in const <double>[1, 2]) {
      testWidgets('picking a row moves no row at 360 px, ${scale}x text', (
        tester,
      ) async {
        // Tall enough that every row is on screen at 2x.
        tester.view.physicalSize = const Size(800, 2000);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        await tester.pumpWidget(_host(const _Picker(), scale: scale));

        // The long name takes its two lines, which is what a pick could
        // otherwise rewrap.
        final line = WaxType.titleItem.height! * 15.5 * scale;
        expect(
          tester.getSize(find.text(_long)).height,
          moreOrLessEquals(2 * line, epsilon: 1),
        );

        final before = _rects(tester);
        for (final key in <String>['a', 'b', 'c', 'd', 'b', 'a']) {
          await _tapRow(tester, key);
          expect(_checked(tester, key), CheckedState.isTrue);
          expect(_rects(tester), before, reason: 'after picking $key');
        }
      });
    }
  });

  group('a badge', () {
    Finder icon(String key) => find.descendant(
      of: _row(key),
      matching: find.byWidgetPredicate(
        (w) => w is WaxIcon && w.glyph == WaxIcons.library,
      ),
    );

    for (final scale in const <double>[1, 2]) {
      testWidgets('wraps on a line of its own between the name and the facts, '
          'never cut, at ${scale}x text', (tester) async {
        tester.view.physicalSize = const Size(800, 2000);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        await tester.pumpWidget(_host(const _Picker(), scale: scale));
        expect(tester.takeException(), isNull);

        final badge = tester.getRect(find.text(_badge));
        expect(
          badge.top,
          greaterThanOrEqualTo(
            tester
                .getRect(
                  find.descendant(
                    of: _row('a'),
                    matching: find.text('Long Dive, Mono Tides'),
                  ),
                )
                .bottom,
          ),
        );
        expect(
          badge.bottom,
          lessThanOrEqualTo(
            tester.getRect(find.textContaining('2019, Tidal Works')).top,
          ),
        );
        final paragraph = tester.renderObject<RenderParagraph>(
          find.descendant(
            of: find.text(_badge),
            matching: find.byType(RichText),
          ),
        );
        expect(paragraph.didExceedMaxLines, isFalse);
        expect(paragraph.text.style!.fontWeight!.value, greaterThan(500));
        expect(tester.getRect(icon('a')).right, lessThan(badge.left));
      });
    }

    testWidgets('is none of a row without one', (tester) async {
      await tester.pumpWidget(_host(const _Picker()));
      expect(icon('a'), findsOneWidget);
      expect(icon('b'), findsNothing);
    });

    testWidgets('is no button: a tap on it picks the row', (tester) async {
      await tester.pumpWidget(_host(const _Picker(initial: 'b')));
      await tester.tap(find.text(_badge));
      await tester.pump();
      expect(_checked(tester, 'a'), CheckedState.isTrue);
    });
  });

  group('the keyboard', () {
    late FocusNode before;
    late FocusNode after;

    setUp(() {
      before = FocusNode(debugLabel: 'before');
      after = FocusNode(debugLabel: 'after');
    });

    tearDown(() {
      before.dispose();
      after.dispose();
    });

    testWidgets('the group is one tab stop: the picked row', (tester) async {
      await tester.pumpWidget(
        _host(_between(before, const _Picker(initial: 'c'), after)),
      );
      before.requestFocus();
      await tester.pump();

      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.pump();
      expect(_focusedRow(), 'c');

      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.pump();
      expect(after.hasPrimaryFocus, isTrue);

      await tester.sendKeyDownEvent(LogicalKeyboardKey.shiftLeft);
      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.sendKeyUpEvent(LogicalKeyboardKey.shiftLeft);
      await tester.pump();
      expect(_focusedRow(), 'c');
    });

    testWidgets('with nothing picked the stop is the first row, and Space '
        'picks it', (tester) async {
      await tester.pumpWidget(_host(_between(before, const _Picker(), after)));
      before.requestFocus();
      await tester.pump();

      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.pump();
      expect(_focusedRow(), 'a');
      expect(_checked(tester, 'a'), CheckedState.isFalse);

      await tester.sendKeyEvent(LogicalKeyboardKey.space);
      await tester.pump();
      expect(_checked(tester, 'a'), CheckedState.isTrue);

      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.pump();
      expect(after.hasPrimaryFocus, isTrue);
    });

    testWidgets('arrows move the pick and pass over a row that cannot be '
        'picked', (tester) async {
      await tester.pumpWidget(
        _host(
          _between(
            before,
            const _Picker(initial: 'a', disabled: <String>{'b'}),
            after,
          ),
        ),
      );
      before.requestFocus();
      await tester.pump();
      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.pump();
      expect(_focusedRow(), 'a');

      await tester.sendKeyEvent(LogicalKeyboardKey.arrowDown);
      await tester.pump();
      expect(_focusedRow(), 'c');
      expect(_checked(tester, 'c'), CheckedState.isTrue);
      expect(_checked(tester, 'b'), CheckedState.isFalse);

      await tester.sendKeyEvent(LogicalKeyboardKey.arrowUp);
      await tester.pump();
      expect(_focusedRow(), 'a');
      expect(_checked(tester, 'a'), CheckedState.isTrue);

      // Round from the first to the last.
      await tester.sendKeyEvent(LogicalKeyboardKey.arrowUp);
      await tester.pump();
      expect(_focusedRow(), 'd');
      expect(_checked(tester, 'd'), CheckedState.isTrue);
    });

    testWidgets('a picked row that cannot be picked leaves the stop on the '
        'first that can', (tester) async {
      // Stale candidates while a search runs: still drawn picked, out of
      // reach, and the group must not lose its stop with them.
      await tester.pumpWidget(
        _host(
          _between(
            before,
            const _Picker(initial: 'a', disabled: <String>{'a', 'b'}),
            after,
          ),
        ),
      );
      before.requestFocus();
      await tester.pump();

      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.pump();
      expect(_focusedRow(), 'c');
      expect(_checked(tester, 'a'), CheckedState.isTrue);
    });
  });

  testWidgets('an arrow brings the row it picks into view, and only when it '
      'is not', (tester) async {
    final before = FocusNode(debugLabel: 'before');
    addTearDown(before.dispose);
    final scroll = ScrollController();
    addTearDown(scroll.dispose);
    const fold = Key('fold');
    // The entry pane on a short window: the rows run past the fold.
    await tester.pumpWidget(
      _host(
        Column(
          children: <Widget>[
            Focus(focusNode: before, child: const SizedBox(height: 10)),
            SizedBox(
              key: fold,
              height: 200,
              child: SingleChildScrollView(
                controller: scroll,
                child: const _Picker(initial: 'a'),
              ),
            ),
          ],
        ),
      ),
    );
    before.requestFocus();
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    await tester.pumpAndSettle();
    expect(_focusedRow(), 'a');

    void expectInView(String key) {
      final view = tester.getRect(find.byKey(fold));
      final row = tester.getRect(_row(key));
      expect(
        row.top >= view.top - 0.5 && row.bottom <= view.bottom + 0.5,
        isTrue,
        reason: 'row $key at $row, the view at $view',
      );
    }

    // Down to the last row, then round to the first and back.
    for (final (key, picked) in const <(LogicalKeyboardKey, String)>[
      (LogicalKeyboardKey.arrowDown, 'b'),
      (LogicalKeyboardKey.arrowDown, 'c'),
      (LogicalKeyboardKey.arrowDown, 'd'),
      (LogicalKeyboardKey.arrowDown, 'a'),
      (LogicalKeyboardKey.arrowUp, 'd'),
    ]) {
      await tester.sendKeyEvent(key);
      await tester.pumpAndSettle();
      expect(_focusedRow(), picked);
      expect(_checked(tester, picked), CheckedState.isTrue);
      expectInView(picked);
    }

    // A row already in view scrolls nothing.
    final offset = scroll.offset;
    expect(offset, greaterThan(0));
    await tester.sendKeyEvent(LogicalKeyboardKey.arrowUp);
    await tester.pumpAndSettle();
    expect(_focusedRow(), 'c');
    expectInView('c');
    expect(scroll.offset, offset);
  });

  group('the empty ring', () {
    Finder ring(String key) => find.descendant(
      of: _row(key),
      matching: find.byWidgetPredicate(
        (w) =>
            w is DecoratedBox &&
            w.decoration is BoxDecoration &&
            (w.decoration as BoxDecoration).shape == BoxShape.circle,
      ),
    );

    List<String> rings(WidgetTester tester) => <String>[
      for (final key in _keys)
        if (ring(key).evaluate().isNotEmpty) key,
    ];

    testWidgets('on every row still to pick, in the slot of the check', (
      tester,
    ) async {
      await tester.pumpWidget(_host(const _Picker()));
      expect(rings(tester), _keys);

      await _tapRow(tester, 'b');
      expect(rings(tester), <String>['a', 'c', 'd']);
      final check = tester.getRect(
        find.descendant(of: _row('b'), matching: find.byType(WaxIcon)).last,
      );
      await _tapRow(tester, 'c');
      expect(tester.getRect(ring('b')), check);
    });

    testWidgets('on none that cannot be picked', (tester) async {
      await tester.pumpWidget(
        _host(const _Picker(disabled: <String>{'a', 'b'})),
      );
      expect(rings(tester), <String>['c', 'd']);
    });

    testWidgets('on none of a read-only group', (tester) async {
      await tester.pumpWidget(
        _host(const _Picker(initial: 'c', readOnly: true)),
      );
      expect(rings(tester), isEmpty);
    });
  });

  group('names line up', () {
    Offset nameOf(WidgetTester tester, String key) => tester.getTopLeft(
      find.descendant(
        of: _row(key),
        matching: find.text('Long Dive, Mono Tides'),
      ),
    );

    Offset detailOf(WidgetTester tester, String key, String detail) =>
        tester.getTopLeft(
          find.descendant(of: _row(key), matching: find.text(detail)),
        );

    testWidgets('a row without a figure starts its name where a row with '
        'one does', (tester) async {
      await tester.pumpWidget(_host(const _Picker()));
      final column = nameOf(tester, 'a').dx;
      expect(nameOf(tester, 'c').dx, column);
      expect(nameOf(tester, 'd').dx, column);
      expect(detailOf(tester, 'c', 'From the source title').dx, column);
      expect(
        detailOf(tester, 'a', '2019, Tidal Works, GB, CD, 1 track').dx,
        column,
      );
    });

    testWidgets('a group without figures reserves no room for one', (
      tester,
    ) async {
      await tester.pumpWidget(
        _host(
          WaxPickGroup<String>(
            value: 'c',
            onChanged: (_) {},
            children: const <Widget>[
              WaxPickRow<String>(
                key: ValueKey<String>('row-c'),
                value: 'c',
                leading: ArtworkImage(
                  key: ValueKey<String>('picture-c'),
                  size: 48,
                  monogram: '',
                ),
                name: 'Long Dive, Mono Tides',
                detail: 'From the source title',
                semanticLabel: 'Answer c',
              ),
            ],
          ),
        ),
      );
      final picture = tester.getRect(
        find.byKey(const ValueKey<String>('picture-c')),
      );
      expect(nameOf(tester, 'c').dx, picture.right + WaxSpace.s12);
    });
  });

  testWidgets('the picture slot keeps an edge on the picked fill', (
    tester,
  ) async {
    await tester.pumpWidget(_host(const _Picker(initial: 'c')));
    final colors = WaxColors.of(tester.element(_row('c')));
    final radius = ArtworkImage.cornerRadius(ArtworkShape.square, 48);
    // An outline of the slot's own corner, on the picked row and on one
    // that is not, so a pick moves nothing.
    for (final (key, edge) in <(String, Color)>[
      ('c', colors.accent),
      ('d', colors.hairline),
    ]) {
      final slot = find
          .ancestor(
            of: find.descendant(
              of: _row(key),
              matching: find.byType(ArtworkImage),
            ),
            matching: find.byType(CustomPaint),
          )
          .first;
      final edgePainter = tester.widget<CustomPaint>(slot).foregroundPainter;
      expect(edgePainter, isNotNull, reason: 'row $key');
      final size = tester.getSize(slot);
      expect(
        (Canvas canvas) => edgePainter!.paint(canvas, size),
        paints..rrect(
          rrect: RRect.fromRectAndRadius(
            const Rect.fromLTWH(0.5, 0.5, 47, 47),
            Radius.circular(radius - 0.5),
          ),
          color: edge,
          style: PaintingStyle.stroke,
        ),
        reason: 'row $key',
      );
    }
  });

  testWidgets('read-only: a tap, Space and arrows change nothing, and no row '
      'takes the focus', (tester) async {
    final before = FocusNode(debugLabel: 'before');
    final after = FocusNode(debugLabel: 'after');
    addTearDown(before.dispose);
    addTearDown(after.dispose);
    final handle = tester.ensureSemantics();
    await tester.pumpWidget(
      _host(
        _between(before, const _Picker(initial: 'b', readOnly: true), after),
      ),
    );

    await _tapRow(tester, 'a');
    expect(_checked(tester, 'a'), CheckedState.isFalse);
    expect(_checked(tester, 'b'), CheckedState.isTrue);

    before.requestFocus();
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.tab);
    await tester.pump();
    expect(after.hasPrimaryFocus, isTrue, reason: 'no row is a stop');

    for (final key in <LogicalKeyboardKey>[
      LogicalKeyboardKey.space,
      LogicalKeyboardKey.arrowDown,
      LogicalKeyboardKey.arrowUp,
    ]) {
      await tester.sendKeyEvent(key);
      await tester.pump();
    }
    expect(_checked(tester, 'b'), CheckedState.isTrue);

    for (final key in _keys) {
      final data = tester
          .getSemantics(find.bySemanticsIdentifier('pick-$key'))
          .getSemanticsData();
      expect(data.flagsCollection.isEnabled, Tristate.isFalse);
      // Not focusable: a focusable node reports focused true or false.
      expect(data.flagsCollection.isFocused, Tristate.none);
      expect(data.hasAction(SemanticsAction.tap), isFalse);
      expect(data.hasAction(SemanticsAction.focus), isFalse);
    }
    handle.dispose();
  });

  group('semantics', () {
    testWidgets('a radio group of rows, each checked or not and read by its '
        'label alone', (tester) async {
      final handle = tester.ensureSemantics();
      await tester.pumpWidget(_host(const _Picker(initial: 'a')));

      // The named radio group, inside the node its id makes.
      final group = tester.getSemantics(find.bySemanticsLabel('Answers'));
      expect(group.getSemanticsData().role, SemanticsRole.radioGroup);
      expect(group.parent?.identifier, 'pick-group');

      expect(
        tester.getSemantics(find.bySemanticsIdentifier('pick-a')),
        matchesSemantics(
          label: 'Answer a',
          identifier: 'pick-a',
          isInMutuallyExclusiveGroup: true,
          hasCheckedState: true,
          isChecked: true,
          hasEnabledState: true,
          isEnabled: true,
          isFocusable: true,
          hasTapAction: true,
          hasFocusAction: true,
        ),
      );
      expect(_checked(tester, 'b'), CheckedState.isFalse);
      // The drawn lines and the bars are not nodes of their own.
      expect(find.bySemanticsLabel('2 tracks missing'), findsNothing);
      expect(find.bySemanticsLabel(RegExp('Artist')), findsNothing);
      handle.dispose();
    });

    testWidgets('an unpicked row keeps its footer out of hit testing, and the '
        'room it holds picks the row', (tester) async {
      final taps = <String>[];
      await tester.pumpWidget(_host(_Picker(initial: 'a', footerTaps: taps)));

      final footer = find.descendant(
        of: _row('b'),
        matching: find.byType(_Bars),
      );
      await tester.tapAt(tester.getCenter(footer));
      await tester.pump();
      expect(taps, isEmpty);
      expect(_checked(tester, 'b'), CheckedState.isTrue);
    });
  });

  testWidgets('the footer paints on the picked row only', (tester) async {
    final painted = <String>[];
    await tester.pumpWidget(_host(_Picker(initial: 'a', painted: painted)));
    expect(painted, contains('a'));
    expect(painted, isNot(contains('b')));

    painted.clear();
    await _tapRow(tester, 'b');
    expect(painted, contains('b'));
    expect(painted, isNot(contains('a')));
  });
}
