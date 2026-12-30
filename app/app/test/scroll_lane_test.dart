import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'scroll_lane.dart';

/// The check itself: what it is there to catch, and what it lets be.
void main() {
  Future<List<String>> faults(WidgetTester tester, Widget body) async {
    await tester.pumpWidget(
      MaterialApp(
        theme: buildWaxTheme(),
        home: Scaffold(body: body),
      ),
    );
    await tester.pumpAndSettle();
    return scrollLaneFaults(tester);
  }

  Widget rows(Widget Function(int) row) =>
      ListView(children: <Widget>[for (var i = 0; i < 40; i++) row(i)]);

  const linux = TargetPlatformVariant(<TargetPlatform>{TargetPlatform.linux});

  testWidgets('sees what stands over a scrollbar', (tester) async {
    final found = await faults(
      tester,
      Stack(
        children: <Widget>[
          rows((i) => ListTile(title: Text('Row $i'))),
          Positioned(
            top: 60,
            bottom: 8,
            right: 0,
            child: FastScrollRail(letters: fastScrollLetters, onLetter: (_) {}),
          ),
        ],
      ),
    );
    expect(found, isNotEmpty);
    expect(found, everyElement(contains('is covered by')));
  }, variant: linux);

  testWidgets('sees a thumb over text and fields', (tester) async {
    final found = await faults(
      tester,
      SingleChildScrollView(
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: <Widget>[
            const WaxTextField(label: 'Name'),
            const Text('12:34', textAlign: TextAlign.end),
            const SizedBox(height: 900),
          ],
        ),
      ),
    );
    expect(found, contains(contains('is drawn over WaxTextField')));
    expect(found, contains(contains('is drawn over "12:34"')));
  }, variant: linux);

  testWidgets('sees two scrollbars in one place', (tester) async {
    final found = await faults(
      tester,
      SingleChildScrollView(
        child: Column(
          children: <Widget>[
            SizedBox(
              height: 300,
              child: rows((i) => const SizedBox(height: 40)),
            ),
            const SizedBox(height: 900),
          ],
        ),
      ),
    );
    expect(found, hasLength(1));
    expect(found.single, contains('shares'));
  }, variant: linux);

  Widget page(Widget fill) => CustomScrollView(
    slivers: <Widget>[
      const SliverAppBar(pinned: true, title: Text('Backups')),
      fill,
    ],
  );

  testWidgets('sees a page that scrolls a little under its own list', (
    tester,
  ) async {
    final list = rows((i) => ListTile(title: Text('Row $i')));
    final found = await faults(tester, page(SliverFillRemaining(child: list)));
    expect(found.single, contains('shares'));
  }, variant: linux);

  testWidgets('lets a list be that is all its page scrolls', (tester) async {
    final list = rows((i) => ListTile(title: Text('Row $i')));
    expect(await faults(tester, page(WaxSliverFill(child: list))), isEmpty);
  }, variant: linux);

  testWidgets('lets a row, its button and a sideways shelf be', (tester) async {
    final found = await faults(
      tester,
      rows(
        (i) => i == 1
            ? SizedBox(
                height: 80,
                child: ListView(
                  scrollDirection: Axis.horizontal,
                  children: <Widget>[
                    for (var card = 0; card < 20; card++)
                      SizedBox(width: 120, child: Text('Card number $card')),
                  ],
                ),
              )
            : ListTile(
                title: Text('Row $i'),
                trailing: const WaxIcon(WaxIcons.more),
                onTap: () {},
              ),
      ),
    );
    expect(found, isEmpty);
  }, variant: linux);
}
