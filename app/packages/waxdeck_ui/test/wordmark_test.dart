import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'support/material_host.dart';

void main() {
  // The narrowest phone, inside a page's padding, with the largest text.
  testWidgets('the brand block fits 360 wide at twice the text size', (
    tester,
  ) async {
    await tester.pumpWidget(
      materialHost(
        buildWaxTheme(variant: WaxThemeVariant.light),
        const Directionality(
          textDirection: TextDirection.ltr,
          child: MediaQuery(
            data: MediaQueryData(textScaler: TextScaler.linear(2)),
            child: Center(
              child: SizedBox(
                width: 312,
                child: WaxBrandBlock(tagline: 'Music, podcasts, audiobooks'),
              ),
            ),
          ),
        ),
      ),
    );
    expect(tester.takeException(), isNull);
    expect(
      tester.getSize(find.byType(WaxWordmark)).width,
      lessThanOrEqualTo(312),
    );
  });
}
