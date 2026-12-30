import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

WaxColors _colorsOf(ThemeData theme) => theme.extension<WaxColors>()!;

void main() {
  _pageTransitionTests();
  testWidgets('the scroll lane is where Flutter draws a scrollbar', (
    tester,
  ) async {
    late double lane;
    await tester.pumpWidget(
      MaterialApp(
        theme: buildWaxTheme(),
        home: Builder(
          builder: (context) {
            lane = WaxScrollLane.of(context);
            return ListView(children: const <Widget>[SizedBox(height: 4000)]);
          },
        ),
      ),
    );
    final bar = find.byType(Scrollbar);
    if (lane == 0) {
      expect(bar, findsNothing);
      return;
    }
    await tester.drag(find.byType(ListView), const Offset(0, -40));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 400));
    late RRect thumb;
    expect(
      bar,
      paints..something((method, arguments) {
        if (method != #drawRRect) return false;
        thumb = arguments.first as RRect;
        return true;
      }),
    );
    final edge = tester.getSize(find.byType(ListView)).width;
    expect(thumb.left, edge - lane + WaxScrollLane.margin);
    expect(thumb.right, edge - WaxScrollLane.margin);
  }, variant: TargetPlatformVariant.all());
  group('the system bars', () {
    test('every theme says what the platform should draw them in', () {
      // Android forces edge-to-edge, so an app that says nothing gets
      // whatever the framework last decided - which under a dark app on
      // a light-themed phone is dark glyphs on a dark band.
      for (final variant in WaxThemeVariant.values) {
        final style = buildWaxTheme(variant: variant)
            .appBarTheme
            .systemOverlayStyle;
        expect(style, isNotNull, reason: '${variant.name} declares nothing');
        expect(style!.statusBarColor, Colors.transparent);
        final light = variant == WaxThemeVariant.light;
        // iOS is told the background's brightness, Android the glyphs':
        // opposites, and swapping them is the whole bug.
        expect(
          style.statusBarBrightness,
          light ? Brightness.light : Brightness.dark,
          reason: '${variant.name} misreports its background',
        );
        expect(
          style.statusBarIconBrightness,
          light ? Brightness.dark : Brightness.light,
          reason: '${variant.name} draws its glyphs into its own band',
        );
      }
    });
  });

  group('the artwork glow', () {
    test('is on by default, at each dark theme\'s own strength', () {
      // The two dark themes carry different strengths on purpose - OLED
      // is half - so a default that flattened them would be a silent
      // change to the house look rather than a setting nobody set.
      expect(_colorsOf(buildWaxTheme()).glowOpacity, 0.24);
      expect(
        _colorsOf(buildWaxTheme(variant: WaxThemeVariant.oled)).glowOpacity,
        0.12,
      );
    });

    test('is already zero in light, which is what the off state renders', () {
      expect(
        _colorsOf(buildWaxTheme(variant: WaxThemeVariant.light)).glowOpacity,
        0,
      );
    });

    test('turned off zeroes the token in every variant', () {
      for (final variant in WaxThemeVariant.values) {
        expect(
          _colorsOf(buildWaxTheme(variant: variant, artworkGlow: false))
              .glowOpacity,
          0,
          reason: '${variant.name} still glows',
        );
      }
    });

    test('turning it off leaves the rest of the palette alone', () {
      final on = _colorsOf(buildWaxTheme());
      final off = _colorsOf(buildWaxTheme(artworkGlow: false));
      // The wash and the grain are the light theme's material and the
      // backdrop's anti-banding noise; neither is the glow, and a
      // copyWith that dropped one would take them with it.
      expect(off.washOpacity, on.washOpacity);
      expect(off.grainOpacity, on.grainOpacity);
      expect(off.canvas, on.canvas);
      expect(off.accent, on.accent);
      expect(off.textPrimary, on.textPrimary);
    });

    test('the two themes do not compare equal, so the theme rebuilds', () {
      expect(
        _colorsOf(buildWaxTheme()) ==
            _colorsOf(buildWaxTheme(artworkGlow: false)),
        isFalse,
      );
    });
  });

  group('a modal sheet on a wide window', () {
    // Written after a review claimed the app's eighteen sheets run edge
    // to edge on a desktop and a first reading of `bottomSheetTheme`
    // agreed - it sets a colour and a shape and no `constraints`. Both
    // were wrong: the resolution order is call site, then theme, then
    // Material 3's own defaults, and M3's default is a 640-wide centred
    // column. So the cap is already there, and what is worth holding is
    // that this theme keeps letting it through: a `constraints:` added
    // to `BottomSheetThemeData` for some other reason would silently
    // un-cap every sheet in the app.
    Future<Size> sheetSize(
      WidgetTester tester, {
      required bool scrolled,
    }) async {
      await tester.binding.setSurfaceSize(const Size(1600, 900));
      addTearDown(() => tester.binding.setSurfaceSize(null));
      final key = GlobalKey();
      late BuildContext ctx;
      await tester.pumpWidget(
        MaterialApp(
          theme: buildWaxTheme(),
          home: Builder(
            builder: (context) {
              ctx = context;
              return const Scaffold(body: SizedBox.expand());
            },
          ),
        ),
      );
      unawaited(
        showModalBottomSheet<void>(
          context: ctx,
          isScrollControlled: scrolled,
          builder: (_) =>
              SizedBox(key: key, width: double.infinity, height: 200),
        ),
      );
      await tester.pumpAndSettle();
      return tester.getSize(find.byKey(key));
    }

    testWidgets('stays a column rather than stretching', (tester) async {
      expect((await sheetSize(tester, scrolled: false)).width, 640);
    });

    testWidgets('stays a column when it is scroll-controlled too', (
      tester,
    ) async {
      // Ten of the eighteen pass `isScrollControlled`, which moves the
      // height ceiling and not the width.
      expect((await sheetSize(tester, scrolled: true)).width, 640);
    });
  });
}

Matcher _named(String type) =>
    predicate((Object? o) => o.runtimeType.toString() == type, type);

class _Pages extends StatelessWidget {
  const _Pages({required this.theme, required this.navKey});
  final ThemeData theme;
  final GlobalKey<NavigatorState> navKey;

  @override
  Widget build(BuildContext context) => MaterialApp(
    theme: theme,
    navigatorKey: navKey,
    home: const Text('outgoing'),
  );
}

void _pageTransitionTests() {
  group('page transitions', () {
    testWidgets('on the web only the incoming page is under opacity', (
      tester,
    ) async {
      final key = GlobalKey<NavigatorState>();
      final theme = buildWaxTheme(web: true)
          .copyWith(platform: TargetPlatform.linux);
      await tester.pumpWidget(_Pages(theme: theme, navKey: key));
      unawaited(
        key.currentState!.push(
          MaterialPageRoute<void>(builder: (_) => const Text('incoming')),
        ),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 60));

      final incoming = find.ancestor(
        of: find.text('incoming'),
        matching: find.byWidgetPredicate(
          (w) => w is FadeTransition && w.opacity.value < 1,
        ),
      );
      expect(incoming, findsOneWidget);
      expect(
        find.ancestor(
          of: find.text('outgoing'),
          matching: find.byWidgetPredicate(
            (w) => w is FadeTransition && w.opacity.value < 1,
          ),
        ),
        findsNothing,
      );
      expect(
        find.ancestor(
          of: find.text('outgoing'),
          matching: find.byType(SlideTransition),
        ),
        findsNothing,
      );
      await tester.pumpAndSettle();
    });

    test('the web uses one short fade on every platform but iOS', () {
      final builders = buildWaxTheme(web: true).pageTransitionsTheme.builders;
      expect(
        builders[TargetPlatform.iOS],
        _named('CupertinoPageTransitionsBuilder'),
      );
      final fades = <TargetPlatform, PageTransitionsBuilder>{
        for (final e in builders.entries)
          if (e.key != TargetPlatform.iOS) e.key: e.value,
      };
      expect(fades.keys.toSet(), <TargetPlatform>{
        TargetPlatform.android,
        TargetPlatform.linux,
        TargetPlatform.macOS,
        TargetPlatform.windows,
      });
      expect(fades.values.map((b) => b.runtimeType).toSet(), hasLength(1));
      for (final b in fades.values) {
        expect(b.transitionDuration, const Duration(milliseconds: 150));
        expect(b.reverseTransitionDuration, const Duration(milliseconds: 150));
      }
    });

    test('native keeps FadeForwards and Cupertino', () {
      final builders = buildWaxTheme(web: false).pageTransitionsTheme.builders;
      expect(
        builders[TargetPlatform.android],
        _named('FadeForwardsPageTransitionsBuilder'),
      );
      expect(
        builders[TargetPlatform.linux],
        _named('FadeForwardsPageTransitionsBuilder'),
      );
      expect(
        builders[TargetPlatform.windows],
        _named('FadeForwardsPageTransitionsBuilder'),
      );
      expect(
        builders[TargetPlatform.iOS],
        _named('CupertinoPageTransitionsBuilder'),
      );
      expect(
        builders[TargetPlatform.macOS],
        _named('CupertinoPageTransitionsBuilder'),
      );
    });
  });
}
