import 'dart:ui' show CheckedState, Tristate;

import 'package:flutter/rendering.dart' show RenderParagraph;
import 'package:flutter/semantics.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/src/components/controls/glyph_badge.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

Widget _host(Widget child, {double height = 200}) => MaterialApp(
  theme: buildWaxTheme(variant: WaxThemeVariant.dark),
  home: Scaffold(
    body: Center(
      child: SizedBox(width: 420, height: height, child: child),
    ),
  ),
);

/// Fires the semantics tap action on the node carrying [identifier], the
/// way a screen reader activates a control - a different path from a
/// pointer tap, and worth checking separately. The owner comes off the
/// node, since reaching through the binding means picking one.
void activateBySemantics(WidgetTester tester, String identifier) {
  final node = tester.getSemantics(find.bySemanticsIdentifier(identifier));
  node.owner!.performAction(node.id, SemanticsAction.tap);
}

/// Whether the primary focus is the control drawing [label], or above it.
bool _focusHolds(String label) {
  final context = FocusManager.instance.primaryFocus?.context;
  return context != null &&
      find
          .ancestor(
            of: find.text(label),
            matching: find.byElementPredicate((e) => e == context),
          )
          .evaluate()
          .isNotEmpty;
}

void main() {
  group('WaxTappable', () {
    testWidgets('is one tab stop, whatever ink it draws with', (tester) async {
      // A pill's and an icon button's own InkWell was a second, unnamed
      // stop: two presses per control, the second with nothing focused.
      await tester.pumpWidget(
        _host(
          Column(
            mainAxisSize: MainAxisSize.min,
            children: <Widget>[
              WaxButton(label: 'Before', onPressed: () {}),
              WaxPill(label: 'Speed', text: '1x', onPressed: () {}),
              WaxIconButton(
                glyph: WaxIcons.more,
                label: 'More',
                onPressed: () {},
              ),
              WaxButton(label: 'After', onPressed: () {}),
            ],
          ),
        ),
      );
      for (var press = 0; press < 4; press++) {
        await tester.sendKeyEvent(LogicalKeyboardKey.tab);
        await tester.pump();
      }
      expect(_focusHolds('After'), isTrue);
    });
  });

  group('WaxSettingRow', () {
    testWidgets('a setting row with no help draws no help line', (
      tester,
    ) async {
      await tester.pumpWidget(
        _host(
          const WaxSettingRow(
            title: 'Crossfade',
            control: SizedBox.square(dimension: 24),
          ),
        ),
      );

      expect(
        find.descendant(
          of: find.byType(WaxSettingRow),
          matching: find.byType(Text),
        ),
        findsOne,
      );
      expect(find.text('Crossfade'), findsOne);
    });

    testWidgets('a setting row with help still draws it under the title', (
      tester,
    ) async {
      await tester.pumpWidget(
        _host(
          const WaxSettingRow(
            title: 'Crossfade',
            help: 'Overlaps the end of one track with the next',
            control: SizedBox.square(dimension: 24),
          ),
        ),
      );

      expect(
        find.text('Overlaps the end of one track with the next'),
        findsOne,
      );
    });

    testWidgets('a setting row draws what it holds under the title, and the '
        'title stands over it', (tester) async {
      await tester.pumpWidget(
        _host(
          const WaxSettingRow(
            title: 'Music',
            detail: '/srv/music. 1200 files, 8.0 GB',
            control: SizedBox.square(dimension: 24),
          ),
        ),
      );

      final title = find.text('Music');
      final detail = find.text('/srv/music. 1200 files, 8.0 GB');
      expect(
        tester.getTopLeft(detail).dy,
        greaterThanOrEqualTo(tester.getBottomLeft(title).dy),
      );
      // Hung from the title's line, as with help, not centred on the pair.
      expect(
        tester.getTopLeft(find.byType(SizedBox).last).dy,
        lessThan(tester.getTopLeft(detail).dy),
      );
    });
  });

  testWidgets("an option row's words start where it says they do", (
    tester,
  ) async {
    await tester.pumpWidget(
      _host(const WaxOptionRow(title: 'Kitchen', glyph: WaxIcons.archive)),
    );

    expect(
      tester.getTopLeft(find.text('Kitchen')).dx -
          tester.getTopLeft(find.byType(WaxOptionRow)).dx,
      WaxOptionRow.textInset,
    );
  });

  testWidgets('an option row with no line cap draws every line', (
    tester,
  ) async {
    final lines = List.generate(30, (i) => 'line $i').join('\n');
    await tester.pumpWidget(
      _host(
        SingleChildScrollView(
          child: WaxOptionRow(
            title: 'Kitchen',
            subtitle: lines,
            subtitleMaxLines: null,
          ),
        ),
      ),
    );

    final drawn = tester.renderObject<RenderParagraph>(find.text(lines));
    expect(drawn.didExceedMaxLines, isFalse);
    // Every line, not the one an ellipsis without a cap would leave.
    expect(
      drawn.size.height,
      greaterThan(tester.getSize(find.text('Kitchen')).height * 15),
    );
  });

  group('WaxSwitch', () {
    testWidgets('reports the setting as its name and the state as toggled', (
      tester,
    ) async {
      final handle = tester.ensureSemantics();
      await tester.pumpWidget(
        _host(
          WaxSwitch(
            value: true,
            label: 'Scrobble radio',
            semanticsId: 'setting-radio',
            onChanged: (_) {},
          ),
        ),
      );

      // A switch announces its state; a button announces neither "on"
      // nor a way to hear it change. Flag by flag, because the node also
      // carries the focus action the ring needs.
      expect(
        tester.getSemantics(find.bySemanticsIdentifier('setting-radio')),
        matchesSemantics(
          identifier: 'setting-radio',
          label: 'Scrobble radio',
          hasToggledState: true,
          isToggled: true,
          hasEnabledState: true,
          isEnabled: true,
          isFocusable: true,
          hasTapAction: true,
          // The ring needs it; naming it here is what keeps this
          // matcher exhaustive about everything else.
          hasFocusAction: true,
        ),
      );
      handle.dispose();
    });

    testWidgets('a tap and a screen reader each toggle it exactly once', (
      tester,
    ) async {
      final handle = tester.ensureSemantics();
      final changes = <bool>[];
      await tester.pumpWidget(
        _host(
          WaxSwitch(
            value: false,
            label: 'Scrobble radio',
            semanticsId: 'setting-radio',
            onChanged: changes.add,
          ),
        ),
      );

      await tester.tap(find.bySemanticsIdentifier('setting-radio'));
      await tester.pumpAndSettle();
      expect(changes, <bool>[true], reason: 'a pointer tap fired twice');

      activateBySemantics(tester, 'setting-radio');
      await tester.pumpAndSettle();
      expect(changes, <bool>[
        true,
        true,
      ], reason: 'a semantics activation fired twice');
      handle.dispose();
    });

    testWidgets('a null handler is drawn and announced as disabled', (
      tester,
    ) async {
      final handle = tester.ensureSemantics();
      await tester.pumpWidget(
        _host(
          const WaxSwitch(
            value: false,
            label: 'Scrobble radio',
            semanticsId: 'setting-radio',
            onChanged: null,
          ),
        ),
      );

      // Asserted on what a screen reader acts on rather than on the
      // whole flag set: no way to activate it, and it says why.
      final data = tester
          .getSemantics(find.bySemanticsIdentifier('setting-radio'))
          .getSemanticsData();
      expect(data.hasAction(SemanticsAction.tap), isFalse);
      expect(data.hasAction(SemanticsAction.focus), isFalse);
      expect(data.flagsCollection.isEnabled, Tristate.isFalse);
      handle.dispose();
    });
  });

  group('WaxChoice', () {
    testWidgets('a null option can be gone back to, and a dismissal picks '
        'nothing', (tester) async {
      final chosen = <String?>[];
      await tester.pumpWidget(
        _host(
          WaxChoice<String?>(
            value: 'sam',
            options: const [null, 'sam'],
            labelFor: (who) => who ?? 'Me',
            label: 'Account',
            onChanged: chosen.add,
          ),
        ),
      );
      await tester.tap(find.text('sam'));
      await tester.pumpAndSettle();
      await tester.tapAt(const Offset(790, 590));
      await tester.pumpAndSettle();
      expect(chosen, isEmpty);

      await tester.tap(find.text('sam'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Me'));
      await tester.pumpAndSettle();
      expect(chosen, [null]);
    });

    Widget choice(List<String> opened, {ValueChanged<int>? onChanged}) =>
        WaxChoice<int>(
          value: 15,
          options: const <int>[15, 30, 45],
          labelFor: (value) => '$value seconds',
          label: 'Skip back by',
          semanticsId: 'setting-skip-back',
          onChanged: onChanged ?? (value) => opened.add('$value'),
        );

    testWidgets('draws its current value and announces it after the name', (
      tester,
    ) async {
      final handle = tester.ensureSemantics();
      await tester.pumpWidget(_host(choice(<String>[])));

      // The value is on the control, not hidden behind it: that is the
      // whole difference from WaxMenuButton.
      expect(find.text('15 seconds'), findsOneWidget);
      expect(
        tester
            .getSemantics(find.bySemanticsIdentifier('setting-skip-back'))
            .label,
        'Skip back by, 15 seconds',
      );
      handle.dispose();
    });

    testWidgets('a tap opens exactly one menu, not one per gesture path', (
      tester,
    ) async {
      // WaxTappable adds no gesture, so the child carries the pointer
      // handler - two ways in. Both firing would stack two menus.
      await tester.pumpWidget(_host(choice(<String>[])));

      await tester.tap(find.bySemanticsIdentifier('setting-skip-back'));
      await tester.pumpAndSettle();

      expect(find.text('30 seconds'), findsOneWidget);
      expect(find.text('45 seconds'), findsOneWidget);
      // Two: the closed control behind the menu, and the menu's own row.
      expect(find.text('15 seconds'), findsNWidgets(2));
    });

    testWidgets('a screen reader opens one menu too, and choosing reports '
        'once', (tester) async {
      final handle = tester.ensureSemantics();
      final chosen = <int>[];
      await tester.pumpWidget(_host(choice(<String>[], onChanged: chosen.add)));

      activateBySemantics(tester, 'setting-skip-back');
      await tester.pumpAndSettle();
      expect(find.text('45 seconds'), findsOneWidget);

      await tester.tap(find.text('45 seconds'));
      await tester.pumpAndSettle();
      expect(chosen, <int>[45]);
      handle.dispose();
    });

    testWidgets('an open menu identifies its rows by value, not by label', (
      tester,
    ) async {
      // The e2e suite drives menus by this, so translating a label must
      // not move it.
      final handle = tester.ensureSemantics();
      await tester.pumpWidget(
        _host(
          WaxChoice<int>(
            value: 15,
            options: const <int>[15, 30, 45],
            labelFor: (value) => '$value seconds',
            label: 'Skip back by',
            semanticsId: 'setting-skip-back',
            optionSemanticsIdFor: (value) => 'setting-option-skip-back-$value',
            onChanged: (_) {},
          ),
        ),
      );

      await tester.tap(find.bySemanticsIdentifier('setting-skip-back'));
      await tester.pumpAndSettle();

      expect(
        find.bySemanticsIdentifier('setting-option-skip-back-45'),
        findsOneWidget,
      );
      expect(
        find.bySemanticsIdentifier('setting-option-skip-back-30'),
        findsOneWidget,
      );
      handle.dispose();
    });

    testWidgets('a null handler opens nothing and announces disabled', (
      tester,
    ) async {
      final handle = tester.ensureSemantics();
      await tester.pumpWidget(
        _host(
          WaxChoice<int>(
            value: 15,
            options: const <int>[15, 30],
            labelFor: (value) => '$value seconds',
            label: 'Skip back by',
            semanticsId: 'setting-skip-back',
            onChanged: null,
          ),
        ),
      );

      final data = tester
          .getSemantics(find.bySemanticsIdentifier('setting-skip-back'))
          .getSemanticsData();
      expect(data.hasAction(SemanticsAction.tap), isFalse);
      expect(data.hasAction(SemanticsAction.focus), isFalse);
      expect(data.flagsCollection.isEnabled, Tristate.isFalse);

      await tester.tap(find.bySemanticsIdentifier('setting-skip-back'));
      await tester.pumpAndSettle();
      expect(find.text('30 seconds'), findsNothing);
      handle.dispose();
    });
  });

  group('WaxMenuButton', () {
    Widget menu(VoidCallback onShown, {ValueChanged<String>? onSelected}) =>
        WaxMenuButton<String>(
          items: const <WaxMenuItem<String>>[
            WaxMenuItem<String>(value: 'a', label: 'An option'),
          ],
          onSelected: onSelected ?? (_) {},
          onShown: onShown,
        );

    testWidgets('onShown runs once the menu has finished appearing', (
      tester,
    ) async {
      var shown = 0;
      await tester.pumpWidget(_host(menu(() => shown++)));

      await tester.tap(find.byType(WaxMenuButton<String>));
      await tester.pump();
      expect(shown, 0, reason: 'still appearing');
      // Reported from inside a row: a row of its own would shift every
      // row's fade.
      expect(
        find.byWidgetPredicate((widget) => widget is PopupMenuEntry),
        findsOneWidget,
      );
      await tester.pumpAndSettle();
      expect(shown, 1);

      await tester.tapAt(const Offset(5, 5));
      await tester.pumpAndSettle();
      expect(shown, 1);
    });

    testWidgets('choosing a row reads a menu that is still appearing', (
      tester,
    ) async {
      var shown = 0;
      String? chosen;
      await tester.pumpWidget(
        _host(menu(() => shown++, onSelected: (value) => chosen = value)),
      );

      await tester.tap(find.byType(WaxMenuButton<String>));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 150));
      await tester.tap(find.text('An option'));
      await tester.pumpAndSettle();

      expect(chosen, 'a');
      expect(shown, 1);
    });

    testWidgets('a row cuts a long label where it is told to, still spoken '
        'whole, and any other draws all of its own', (tester) async {
      final handle = tester.ensureSemantics();
      final long = 'word ' * 200;
      await tester.pumpWidget(
        _host(
          WaxMenuButton<String>(
            items: <WaxMenuItem<String>>[
              WaxMenuItem<String>(
                value: 'cut',
                label: 'Cut $long',
                labelMaxLines: 3,
                semanticsId: 'cut',
              ),
              WaxMenuItem<String>(value: 'whole', label: 'Whole $long'),
            ],
            onSelected: (_) {},
          ),
        ),
      );
      await tester.tap(find.byType(WaxMenuButton<String>));
      await tester.pumpAndSettle();

      RenderParagraph drawn(String label) =>
          tester.renderObject<RenderParagraph>(find.text(label));
      expect(drawn('Cut $long').didExceedMaxLines, isTrue);
      expect(drawn('Cut $long').maxLines, 3);
      expect(drawn('Whole $long').didExceedMaxLines, isFalse);
      expect(
        tester
            .getSemantics(find.bySemanticsIdentifier('cut'))
            .getSemanticsData()
            .label,
        'Cut $long',
      );
      handle.dispose();
    });

    testWidgets('a dot sits on the trigger and its value is spoken', (
      tester,
    ) async {
      final handle = tester.ensureSemantics();
      await tester.pumpWidget(
        _host(
          WaxMenuButton<String>(
            items: const <WaxMenuItem<String>>[],
            onSelected: (_) {},
            semanticsId: 'menu',
            dot: true,
            value: 'Two waiting',
          ),
        ),
      );

      expect(find.byType(BadgeDot), findsOneWidget);
      expect(
        tester.getSemantics(find.bySemanticsIdentifier('menu')).value,
        'Two waiting',
      );
      handle.dispose();
    });

    testWidgets('a menu dismissed while still appearing was never shown', (
      tester,
    ) async {
      var shown = 0;
      await tester.pumpWidget(_host(menu(() => shown++)));

      await tester.tap(find.byType(WaxMenuButton<String>));
      await tester.pump();
      await tester.tapAt(const Offset(5, 5));
      await tester.pumpAndSettle();

      expect(find.text('An option'), findsNothing);
      expect(shown, 0);
    });

    testWidgets('with animations off, a menu is read only once it has stood '
        'as long as its entrance would take', (tester) async {
      var shown = 0;
      await tester.pumpWidget(_host(menu(() => shown++)));

      debugSemanticsDisableAnimations = true;
      try {
        await tester.tap(find.byType(WaxMenuButton<String>));
        await tester.pump();
        await tester.pump(const Duration(milliseconds: 16));
        expect(shown, 0, reason: 'drawn, but only for a frame');
        await tester.pump(const Duration(milliseconds: 300));
        expect(shown, 1);
      } finally {
        debugSemanticsDisableAnimations = null;
      }
    });

    group('whose trigger leaves the tree', () {
      late ValueNotifier<bool> present;
      var shown = 0;
      String? chosen;

      setUp(() {
        present = ValueNotifier<bool>(true);
        shown = 0;
        chosen = null;
      });
      tearDown(() => present.dispose());

      Future<void> open(WidgetTester tester) async {
        await tester.pumpWidget(
          _host(
            ValueListenableBuilder<bool>(
              valueListenable: present,
              builder: (context, on, _) => on
                  ? menu(() => shown++, onSelected: (value) => chosen = value)
                  : const SizedBox(),
            ),
          ),
        );
        await tester.tap(find.byType(WaxMenuButton<String>));
        await tester.pump();
      }

      testWidgets('is still told the menu was read', (tester) async {
        await open(tester);
        present.value = false;
        await tester.pumpAndSettle();

        expect(find.text('An option'), findsOneWidget);
        expect(shown, 1);
      });

      testWidgets('is not handed a choice it can no longer act on', (
        tester,
      ) async {
        await open(tester);
        await tester.pumpAndSettle();
        present.value = false;
        await tester.pump();
        await tester.tap(find.text('An option'));
        await tester.pumpAndSettle();

        expect(find.text('An option'), findsNothing);
        expect(chosen, isNull);
      });
    });
  });

  group('WaxRadioGroup', () {
    const options = <WaxRadioOption<String>>[
      WaxRadioOption<String>(
        value: 'trash',
        label: 'Move to trash',
        help: 'Restorable from the trash screen',
        semanticsId: 'delete-mode-trash',
      ),
      WaxRadioOption<String>(
        value: 'permanent',
        label: 'Delete permanently',
        help: 'Gone for good',
        semanticsId: 'delete-mode-permanent',
      ),
    ];

    testWidgets('every option and its consequence is on screen', (
      tester,
    ) async {
      // The whole reason this exists beside WaxChoice: in a destructive
      // dialog the second answer cannot be behind a tap.
      await tester.pumpWidget(
        _host(
          WaxRadioGroup<String>(
            value: 'trash',
            options: options,
            onChanged: (_) {},
          ),
        ),
      );
      expect(find.text('Move to trash'), findsOneWidget);
      expect(find.text('Delete permanently'), findsOneWidget);
      expect(find.text('Gone for good'), findsOneWidget);
    });

    testWidgets('announces as a group, and which one is checked', (
      tester,
    ) async {
      final handle = tester.ensureSemantics();
      await tester.pumpWidget(
        _host(
          WaxRadioGroup<String>(
            value: 'trash',
            options: options,
            onChanged: (_) {},
          ),
        ),
      );

      expect(
        tester.getSemantics(find.bySemanticsIdentifier('delete-mode-trash')),
        matchesSemantics(
          label: 'Move to trash, Restorable from the trash screen',
          identifier: 'delete-mode-trash',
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
      // The other one is in the same group and not checked, which is
      // the half that says choosing this un-chooses that.
      expect(
        tester
            .getSemantics(find.bySemanticsIdentifier('delete-mode-permanent'))
            .getSemanticsData()
            .flagsCollection
            .isChecked,
        CheckedState.isFalse,
      );
      handle.dispose();
    });

    testWidgets('a tap anywhere on the row reports its value', (tester) async {
      final chosen = <String>[];
      await tester.pumpWidget(
        _host(
          WaxRadioGroup<String>(
            value: 'trash',
            options: options,
            onChanged: chosen.add,
          ),
        ),
      );

      // The label, not the mark: a 20-pixel circle is not the target.
      await tester.tap(find.text('Delete permanently'));
      expect(chosen, <String>['permanent']);
    });

    testWidgets('a null callback disables every option, and reports it', (
      tester,
    ) async {
      final handle = tester.ensureSemantics();
      await tester.pumpWidget(
        _host(
          const WaxRadioGroup<String>(
            value: 'trash',
            options: options,
            onChanged: null,
          ),
        ),
      );

      // Reported disabled as well as drawn so, with no tap to offer: a
      // control that looks dead and answers anyway is the worse half.
      final data = tester
          .getSemantics(find.bySemanticsIdentifier('delete-mode-permanent'))
          .getSemanticsData();
      expect(data.hasAction(SemanticsAction.tap), isFalse);
      expect(data.hasAction(SemanticsAction.focus), isFalse);
      expect(data.flagsCollection.isEnabled, Tristate.isFalse);
      handle.dispose();
    });
  });
}
