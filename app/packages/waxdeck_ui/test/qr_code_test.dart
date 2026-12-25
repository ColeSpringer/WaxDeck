import 'dart:math' as math;
import 'dart:ui' as ui;

import 'package:flutter/rendering.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

/// A made-up symbol: what matters is that each cell lands where it is said.
const int _side = 25;
final List<bool> _dark = <bool>[
  for (var i = 0; i < _side * _side; i++) math.Random(i).nextBool(),
];

const _picture = Key('picture');

Future<void> _pump(
  WidgetTester tester, {
  required double ratio,
  double size = 200,
  double? room,
  WaxThemeVariant variant = WaxThemeVariant.light,
}) async {
  tester.view.devicePixelRatio = ratio;
  addTearDown(tester.view.reset);
  await tester.pumpWidget(
    MaterialApp(
      theme: buildWaxTheme(variant: variant),
      home: Scaffold(
        body: Align(
          alignment: Alignment.topLeft,
          child: SizedBox(
            width: room,
            child: RepaintBoundary(
              key: _picture,
              child: WaxQrCode(
                side: _side,
                dark: _dark,
                label: 'QR code of the link',
                size: size,
              ),
            ),
          ),
        ),
      ),
    ),
  );
}

/// The drawn picture, in device pixels, as whether each one is dark, null
/// where nothing is drawn. Fails on any that is neither black nor white.
Future<({int width, List<bool?> dark})> _pixels(
  WidgetTester tester,
  double ratio,
) async {
  final boundary = tester.renderObject<RenderRepaintBoundary>(
    find.byKey(_picture),
  );
  final (width, bytes) = (await tester.runAsync(() async {
    final image = await boundary.toImage(pixelRatio: ratio);
    final data = await image.toByteData(format: ui.ImageByteFormat.rawRgba);
    final read = (image.width, data!.buffer.asUint8List());
    image.dispose();
    return read;
  }))!;
  final dark = <bool?>[
    for (var at = 0; at < bytes.length; at += 4)
      switch ((bytes[at], bytes[at + 1], bytes[at + 2], bytes[at + 3])) {
        (0, 0, 0, 255) => true,
        (255, 255, 255, 255) => false,
        (0, 0, 0, 0) => null,
        final blend => fail('pixel ${at ~/ 4} is a blend: $blend'),
      },
  ];
  return (width: width, dark: dark);
}

void main() {
  for (final ratio in const <double>[1, 2, 2.625, 3]) {
    testWidgets('at a pixel ratio of $ratio every module is the same whole '
        'number of pixels, in a quiet zone of four', (tester) async {
      await _pump(tester, ratio: ratio);
      final drawn = tester.getSize(find.byType(WaxQrCode));
      expect(drawn.width, lessThanOrEqualTo(200));
      expect(drawn.height, drawn.width);

      final (width: image, :dark) = await _pixels(tester, ratio);
      const across = _side + 8;
      // An image rounds a size a hair past a whole pixel up.
      final width = (drawn.width * ratio).round();
      expect(width % across, 0, reason: '$width pixels over $across modules');
      final module = width ~/ across;
      for (var y = 0; y < width; y++) {
        for (var x = 0; x < width; x++) {
          final column = x ~/ module - 4;
          final row = y ~/ module - 4;
          final inside =
              column >= 0 && row >= 0 && column < _side && row < _side;
          if (dark[y * image + x] != (inside && _dark[row * _side + column])) {
            fail('the pixel at $x, $y is not its module, $column, $row');
          }
        }
      }
    });
  }

  testWidgets('stays dark on white in the dark theme', (tester) async {
    await _pump(tester, ratio: 2, variant: WaxThemeVariant.dark);
    final (width: _, :dark) = await _pixels(tester, 2);
    expect(dark.first, isFalse, reason: 'the quiet zone is white');
    expect(dark, contains(true));
  });

  testWidgets('draws inside a narrower room', (tester) async {
    await _pump(tester, ratio: 2, room: 120);
    expect(tester.takeException(), isNull);
    expect(tester.getSize(find.byType(WaxQrCode)).width, 120);
    final (width: _, :dark) = await _pixels(tester, 2);
    // 33 modules of 7 pixels are what fits in 240.
    expect(dark.nonNulls, hasLength(231 * 231));
    expect(dark, contains(true));
  });

  testWidgets('is one picture to a screen reader', (tester) async {
    final semantics = tester.ensureSemantics();
    await _pump(tester, ratio: 1);
    final data = tester
        .getSemantics(find.bySemanticsLabel('QR code of the link'))
        .getSemanticsData();
    expect(data.flagsCollection.isImage, isTrue);
    semantics.dispose();
  });
}
