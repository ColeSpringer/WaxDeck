import 'package:flutter/services.dart' show LogicalKeyboardKey;
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

/// A form that grows as a person works it: a field, a switch, and rows
/// that come and go under the switch.
class _Form extends StatefulWidget {
  const _Form({this.rows = 0, this.tallest = 600, this.title = 'A form'});

  final int rows;
  final double? tallest;
  final String title;

  @override
  State<_Form> createState() => _FormState();
}

class _FormState extends State<_Form> {
  late int _rows = widget.rows;

  @override
  Widget build(BuildContext context) => WaxFormDialog(
    title: Text(widget.title),
    width: 420,
    tallest: widget.tallest,
    actions: <Widget>[WaxButton(label: 'Save', onPressed: () {})],
    children: <Widget>[
      const WaxTextField(label: 'Name'),
      WaxButton(
        label: 'More',
        kind: WaxButtonKind.text,
        onPressed: () => setState(() => _rows += 3),
      ),
      for (var i = 0; i < _rows; i++)
        SizedBox(height: 64, child: Text('Row $i')),
    ],
  );
}

Future<void> _open(
  WidgetTester tester,
  Widget form, {
  Size size = const Size(1280, 900),
  double textScale = 1,
}) async {
  tester.view.devicePixelRatio = 1;
  tester.view.physicalSize = size;
  tester.platformDispatcher.textScaleFactorTestValue = textScale;
  addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
  addTearDown(tester.view.reset);
  await tester.pumpWidget(
    MaterialApp(
      theme: buildWaxTheme(),
      home: Scaffold(
        body: Builder(
          builder: (context) => WaxButton(
            label: 'Open',
            onPressed: () =>
                showDialog<void>(context: context, builder: (_) => form),
          ),
        ),
      ),
    ),
  );
  await tester.tap(find.text('Open'));
  await tester.pumpAndSettle();
}

Rect _surface(WidgetTester tester) => tester.getRect(
  find
      .descendant(of: find.byType(Dialog), matching: find.byType(Material))
      .first,
);

Finder get _thumb =>
    find.descendant(of: find.byType(Dialog), matching: find.byType(Scrollbar));

void main() {
  testWidgets('grows downward alone', (tester) async {
    await _open(tester, const _Form());
    final title = tester.getRect(find.text('A form'));
    final field = tester.getRect(find.byType(WaxTextField));
    final surface = _surface(tester);
    expect(surface.top, 150, reason: '(900 - 600) / 2');

    await tester.tap(find.text('More'));
    await tester.pumpAndSettle();
    expect(tester.getRect(find.text('A form')), title);
    expect(tester.getRect(find.byType(WaxTextField)), field);
    expect(_surface(tester).height, surface.height + 3 * 64);
  });

  testWidgets('one with no height given opens in the middle, and what then '
      'appears moves nothing above it', (tester) async {
    await _open(tester, const _Form(tallest: null));
    final surface = _surface(tester);
    expect(surface.center.dy, 450);
    final field = tester.getRect(find.byType(WaxTextField));

    await tester.tap(find.text('More'));
    await tester.pump();
    expect(_surface(tester).top, surface.top);
    expect(tester.getRect(find.byType(WaxTextField)), field);

    // Until it meets the window's foot.
    for (var i = 0; i < 2; i++) {
      await tester.tap(find.text('More'));
      await tester.pumpAndSettle();
    }
    expect(_surface(tester).bottom, 900 - 24);

    // Another window is another middle.
    tester.view.physicalSize = const Size(1280, 1400);
    await tester.pumpAndSettle();
    expect(_surface(tester).center.dy, 700);
  });

  testWidgets('one told its tallest height late takes its place at once', (
    tester,
  ) async {
    final tallest = ValueNotifier<double?>(null);
    addTearDown(tallest.dispose);
    await _open(
      tester,
      ValueListenableBuilder<double?>(
        valueListenable: tallest,
        builder: (context, value, _) => _Form(tallest: value),
      ),
    );
    tallest.value = 600;
    await tester.pump();
    expect(_surface(tester).top, 150);
    await tester.pumpAndSettle();
    expect(_surface(tester).top, 150);
  });

  testWidgets('keeps one width, whatever its title and fields hold', (
    tester,
  ) async {
    await _open(tester, _Form(title: 'A title of many words ' * 6));
    expect(_surface(tester).width, 420 + 2 * 24);
    await tester.enterText(find.byType(WaxTextField), 'long ' * 60);
    await tester.pumpAndSettle();
    expect(_surface(tester).width, 420 + 2 * 24);
  });

  testWidgets('scrolls between a title and buttons that stay', (tester) async {
    await _open(tester, const _Form(rows: 20), size: const Size(1280, 600));
    final title = tester.getRect(find.text('A form'));
    final save = tester.getRect(find.text('Save'));
    expect(_surface(tester).bottom, lessThanOrEqualTo(600 - 24));

    await tester.ensureVisible(find.text('Row 19'));
    await tester.pumpAndSettle();
    expect(find.text('Row 19').hitTestable(), findsOneWidget);
    expect(tester.getRect(find.text('A form')), title);
    expect(tester.getRect(find.text('Save')), save);
  });

  testWidgets('draws its thumb beside the fields while there is more', (
    tester,
  ) async {
    await _open(tester, const _Form(rows: 20), size: const Size(1280, 600));
    final bar = tester.getRect(_thumb);
    expect(bar.right, _surface(tester).right);
    expect(
      tester.getRect(find.byType(WaxTextField)).right,
      lessThanOrEqualTo(bar.right - WaxScrollLane.width),
    );
    // Drawn with nothing scrolled and nothing hovered.
    expect(_thumb, paints..rrect());
  }, variant: TargetPlatformVariant.all());

  testWidgets('a phone on its side with its keyboard up leaves the field '
      'room, and what was typed', (tester) async {
    await _open(tester, const _Form(), size: const Size(844, 390));
    await tester.enterText(find.byType(WaxTextField), 'Ferry');
    tester.view.viewInsets = const FakeViewPadding(bottom: 210);
    await tester.pumpAndSettle();
    expect(tester.takeException(), isNull);
    expect(find.text('Ferry').hitTestable(), findsOneWidget);
    expect(find.text('Save').hitTestable(), findsOneWidget);
  });

  testWidgets('the field being typed in stays in sight as the keyboard comes '
      'up', (tester) async {
    await _open(
      tester,
      WaxFormDialog(
        title: const Text('A form'),
        actions: <Widget>[WaxButton(label: 'Save', onPressed: () {})],
        children: <Widget>[
          for (var i = 0; i < 6; i++) ...<Widget>[
            WaxTextField(label: 'Field $i'),
            const SizedBox(height: 40),
          ],
        ],
      ),
      size: const Size(390, 844),
    );
    final last = find.byType(WaxTextField).last;
    await tester.tap(last);
    for (var inset = 60.0; inset <= 300; inset += 60) {
      tester.view.viewInsets = FakeViewPadding(bottom: inset);
      await tester.pump(const Duration(milliseconds: 30));
    }
    await tester.pumpAndSettle();
    expect(last.hitTestable(), findsOneWidget);
    expect(
      tester.getRect(last).bottom,
      lessThan(tester.getRect(find.widgetWithText(WaxButton, 'Save')).top),
    );
  });

  testWidgets('large type takes room from the sides, down to the thumb\'s '
      'own, with the title in line', (tester) async {
    for (final (scale, side) in <(double, double)>[
      (1, 24),
      (1.5, 16),
      (2, 12),
    ]) {
      await _open(
        tester,
        const _Form(),
        size: const Size(390, 844),
        textScale: scale,
      );
      final surface = _surface(tester);
      final field = tester.getRect(find.byType(WaxTextField));
      expect(field.left - surface.left, moreOrLessEquals(side));
      expect(surface.right - field.right, moreOrLessEquals(side));
      expect(
        tester.getRect(find.text('A form')).left,
        moreOrLessEquals(field.left),
      );
      await tester.sendKeyEvent(LogicalKeyboardKey.escape);
      await tester.pumpAndSettle();
    }
  });

  testWidgets('a list inside keeps a scrollbar of its own', (tester) async {
    await _open(
      tester,
      WaxFormDialog(
        title: const Text('A form'),
        actions: const <Widget>[],
        children: <Widget>[
          SizedBox(
            height: 200,
            child: ListView(
              children: <Widget>[for (var i = 0; i < 40; i++) Text('Line $i')],
            ),
          ),
        ],
      ),
    );
    expect(_thumb, findsNWidgets(2));
  }, variant: TargetPlatformVariant.desktop());

  testWidgets('Escape closes it', (tester) async {
    await _open(tester, const _Form());
    await tester.sendKeyEvent(LogicalKeyboardKey.escape);
    await tester.pumpAndSettle();
    expect(find.byType(WaxFormDialog), findsNothing);
  });
}
