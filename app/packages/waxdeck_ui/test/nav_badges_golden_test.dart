/// Goldens for the counts the navigation draws: a badge on a sidebar row
/// (capped, "99+"), the dot on the rail's overflow and on the account
/// control when their menu holds a count, and the count on the menu row.
///
/// An open menu is a route, so each menu scenario mounts a navigator of
/// its own the menu opens in, sized to the scenario, and the trigger is
/// tapped once the harness has laid the scene out.
library;

import 'package:alchemist/alchemist.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'support/material_host.dart';

Widget _themed(WaxThemeVariant variant, Widget child) => materialHost(
  buildWaxTheme(variant: variant),
  ColoredBox(
    color: variant.colors.canvas,
    child: Padding(padding: const EdgeInsets.all(12), child: child),
  ),
);

const _lightAndDark = <WaxThemeVariant>[
  WaxThemeVariant.dark,
  WaxThemeVariant.light,
];

const _destinations = <WaxDestination>[
  WaxDestination(name: 'home', label: 'Home', glyph: WaxIcons.home),
  WaxDestination(name: 'music', label: 'Music', glyph: WaxIcons.music),
  WaxDestination(name: 'podcasts', label: 'Podcasts', glyph: WaxIcons.podcasts),
  WaxDestination(name: 'radio', label: 'Radio', glyph: WaxIcons.radio),
];

/// The secondary destinations as the app lists them, with [badge] on the
/// review queue.
List<WaxNavEntry> _secondary(String badge) => <WaxNavEntry>[
  const WaxNavLink(
    WaxDestination(
      name: 'settings',
      label: 'App settings',
      glyph: WaxIcons.settings,
    ),
  ),
  WaxNavLink(
    WaxDestination(
      name: 'review',
      label: 'Review queue',
      glyph: WaxIcons.check,
      badge: badge,
      badgeLabel: '$badge waiting',
    ),
  ),
  const WaxNavLink(
    WaxDestination(name: 'tasks', label: 'Tasks', glyph: WaxIcons.refresh),
  ),
];

const _account = WaxAccount(
  name: 'sam',
  actions: <WaxAccountAction>[
    WaxAccountAction(name: 'signOut', label: 'Sign out', glyph: WaxIcons.close),
  ],
);

Widget _frame(WaxSizeClass sizeClass, double width, String badge) => SizedBox(
  width: width,
  height: 420,
  child: WaxShellFrame(
    sizeClass: sizeClass,
    destinations: _destinations,
    secondary: _secondary(badge),
    selected: 'podcasts',
    onSelect: (_) {},
    onToggleCollapsed: () {},
    account: _account,
    onAccountAction: (_) {},
    content: const Center(child: Text('content pane')),
  ),
);

/// [trigger] at the top of a navigator of its own, so the menu it opens
/// is drawn inside the scenario.
Widget _menuHost(Widget trigger) => SizedBox(
  width: 280,
  height: 300,
  child: Navigator(
    onGenerateRoute: (_) => PageRouteBuilder<void>(
      pageBuilder: (_, _, _) =>
          Align(alignment: Alignment.topLeft, child: trigger),
    ),
  ),
);

void main() {
  group('navigation counts', () {
    goldenTest(
      'a count on a sidebar row, a dot on the controls that hide one',
      fileName: 'nav_badges',
      builder: () => GoldenTestGroup(
        columns: 3,
        children: <Widget>[
          for (final variant in _lightAndDark) ...<Widget>[
            GoldenTestScenario(
              name: '${variant.name} sidebar, past 99',
              child: _themed(
                variant,
                _frame(WaxSizeClass.expanded, 760, '99+'),
              ),
            ),
            GoldenTestScenario(
              name: '${variant.name} rail overflow',
              child: _themed(variant, _frame(WaxSizeClass.medium, 640, '3')),
            ),
            GoldenTestScenario(
              name: '${variant.name} compact account control',
              // Where the app puts it below rail width: in a screen's
              // top app bar, carrying the secondary destinations.
              child: _themed(
                variant,
                SizedBox(
                  width: 120,
                  height: 56,
                  child: Center(
                    child: WaxAccountButton(
                      account: _account,
                      onAction: (_) {},
                      entries: _secondary('3'),
                      onSelect: (_) {},
                    ),
                  ),
                ),
              ),
            ),
          ],
        ],
      ),
    );

    goldenTest(
      'a menu row carries its count after the label',
      fileName: 'nav_badge_menus',
      // After the harness has sized the scene, which would close them.
      whilePerforming: (tester) async {
        for (final trigger in <Type>[WaxNavOverflowButton, WaxAccountButton]) {
          final found = find.byType(trigger);
          for (var i = 0; i < found.evaluate().length; i++) {
            await tester.tap(found.at(i));
          }
        }
        await tester.pumpAndSettle();
        return null;
      },
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in _lightAndDark) ...<Widget>[
            GoldenTestScenario(
              name: '${variant.name} rail overflow menu',
              child: _themed(
                variant,
                _menuHost(
                  WaxNavOverflowButton(
                    entries: _secondary('3'),
                    onSelect: (_) {},
                  ),
                ),
              ),
            ),
            GoldenTestScenario(
              name: '${variant.name} account menu',
              child: _themed(
                variant,
                _menuHost(
                  WaxAccountButton(
                    account: _account,
                    onAction: (_) {},
                    entries: _secondary('3'),
                    onSelect: (_) {},
                    selected: 'settings',
                  ),
                ),
              ),
            ),
          ],
        ],
      ),
    );
  });
}
