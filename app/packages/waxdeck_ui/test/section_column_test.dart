import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

class _Counter extends StatefulWidget {
  const _Counter({super.key});

  @override
  State<_Counter> createState() => _CounterState();
}

class _CounterState extends State<_Counter> {
  int taps = 0;

  @override
  Widget build(BuildContext context) => Text('taps $taps');
}

void main() {
  testWidgets('a keyed section keeps its state when a sibling is inserted '
      'before it', (tester) async {
    Widget column({required bool withFirst}) => Directionality(
      textDirection: TextDirection.ltr,
      child: SectionColumn(
        children: <Widget>[
          if (withFirst) const _Counter(key: ValueKey<String>('first')),
          const _Counter(key: ValueKey<String>('second')),
        ],
      ),
    );

    await tester.pumpWidget(column(withFirst: false));
    final state = tester.state<_CounterState>(find.byType(_Counter));
    state.taps = 7;
    await tester.pumpWidget(column(withFirst: true));

    expect(
      tester.state<_CounterState>(find.byKey(const ValueKey<String>('second'))),
      same(state),
    );
  });
}
