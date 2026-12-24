@TestOn('browser')
library;

import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/settings/settings_registry.dart';
import 'package:waxdeck/src/settings/settings_section_screen.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';

/// The web half of the music transition row: a browser plays Gapless and
/// Crossfade through the server's rendered stream, and the row says so
/// where it cannot. `settings_screen_test.dart` and
/// `settings_engine_test.dart` cover the rest on the VM, where `kIsWeb`
/// is false.
void main() {
  final en = AppLocalizationsEn();

  Future<void> pumpPlayback(
    WidgetTester tester,
    MusicTransition music,
    ServerStreaming streaming,
  ) async {
    tester.view.physicalSize = const Size(1000, 4000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo =
        FakeRepository(
            sessionState: const SessionState(
              authenticated: true,
              user: WaxDeckUser(
                id: 'us-01JZX5N8QW3F4V9T2B7KDEXAMPLE',
                username: 'listener',
                roles: ['user'],
              ),
            ),
          )
          ..prefs = Prefs(musicTransition: music)
          ..serverStreaming = streaming;
    await pumpApp(
      tester,
      const SettingsSectionScreen(section: SettingsSection.playback),
      container: appContainer(repo: repo),
    );
  }

  Object? change(WidgetTester tester) => tester
      .widget<WaxChoice<MusicTransition>>(
        find.byType(WaxChoice<MusicTransition>),
      )
      .onChanged;

  const none = ServerStreaming(configured: false, connected: false);
  const up = ServerStreaming(
    configured: true,
    connected: true,
    timelines: true,
  );

  testWidgets('the row stays live without an engine and says what this '
      'browser loses', (tester) async {
    for (final music in [MusicTransition.gapless, MusicTransition.crossfade]) {
      await pumpPlayback(tester, music, none);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.setting('music-transition')),
        findsOneWidget,
      );
      expect(change(tester), isNotNull, reason: music.wireName);
      expect(
        find.text(en.settingsWebTransitionNoEngineHelp(music.wireName)),
        findsOneWidget,
      );
    }
  });

  testWidgets('Standard says nothing of the engine', (tester) async {
    await pumpPlayback(tester, MusicTransition.standard, none);
    expect(find.text(en.settingsMusicStandardHelp), findsOneWidget);
  });

  testWidgets('with the engine up the row reads as the choice, fading every '
      'seam', (tester) async {
    await pumpPlayback(tester, MusicTransition.crossfade, up);
    expect(find.text(en.settingsMusicCrossfadeHelp), findsOneWidget);
    expect(find.text(en.settingsMusicCrossfadeAlbumsHelp), findsNothing);
  });
}
