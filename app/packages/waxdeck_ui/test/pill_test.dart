import 'dart:ui' as ui;

import 'package:flutter/rendering.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

void main() {
  // What scrolls repaints by itself, below the page's Material: a pill moved
  // by the chips before it takes its fill along.
  testWidgets('a pill that moves is drawn whole where it is', (tester) async {
    const page = Key('page');
    final colors = buildWaxTheme(variant: WaxThemeVariant.dark)
        .extension<WaxColors>()!;
    Widget host({required double before}) => MaterialApp(
      theme: buildWaxTheme(variant: WaxThemeVariant.dark),
      home: RepaintBoundary(
        key: page,
        child: Scaffold(
          body: SizedBox.expand(
            child: SingleChildScrollView(
              child: Wrap(
                children: <Widget>[
                  SizedBox(width: before, height: 20),
                  WaxPill(label: 'Add genre', onPressed: () {}),
                ],
              ),
            ),
          ),
        ),
      ),
    );
    await tester.pumpWidget(host(before: 20));
    await tester.pumpWidget(host(before: 220));

    final pill = tester.getRect(find.byType(WaxPill));
    final word = tester.getRect(find.text('Add genre'));
    final data = await tester.runAsync(() async {
      final image = await tester
          .renderObject<RenderRepaintBoundary>(find.byKey(page))
          .toImage();
      final bytes = await image.toByteData(format: ui.ImageByteFormat.rawRgba);
      final width = image.width;
      image.dispose();
      return (bytes: bytes!, width: width);
    });
    // Between the word and the pill's end, where only the fill is.
    final at = Offset((word.right + pill.right) / 2, pill.center.dy);
    final i = (at.dy.floor() * data!.width + at.dx.floor()) * 4;
    final drawn = Color.fromARGB(
      data.bytes.getUint8(i + 3),
      data.bytes.getUint8(i),
      data.bytes.getUint8(i + 1),
      data.bytes.getUint8(i + 2),
    );
    expect(drawn, isSameColorAs(colors.surface2));
  });
}
