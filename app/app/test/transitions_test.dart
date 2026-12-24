import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/settings/prefs_controller.dart';
import 'package:waxdeck/src/settings/transitions.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

import 'app_host.dart';
import 'fakes.dart';

SessionState _signedIn(String id) => SessionState(
  authenticated: true,
  user: WaxDeckUser(id: id, username: id, roles: const ['user']),
);

const _outOfReach = WaxDeckApiException(
  code: 'transport',
  message: 'connection refused',
);

const _chosen = Prefs(
  musicTransition: MusicTransition.crossfade,
  crossfadeSeconds: 8,
  spokenTransition: SpokenTransition.gapless,
);

/// The transitions as playback reads them, followed the way it does.
ProviderContainer _device(
  FakeRepository repo, {
  required ClientSettingsStore settings,
}) {
  final container = appContainer(
    repo: repo,
    settings: settings,
    retry: (_, _) => null,
  );
  container.listen(transitionsProvider, (_, _) {});
  return container;
}

void main() {
  test('are the account\'s, standard until it says otherwise', () async {
    final repo = FakeRepository()..sessionState = _signedIn('us-1');
    final device = _device(repo, settings: MemoryClientSettingsStore());
    await pumpEventQueue();
    expect(device.read(transitionsProvider), const Transitions());

    await device
        .read(prefsControllerProvider.notifier)
        .setSpokenTransition(SpokenTransition.gapless);
    expect(
      device.read(transitionsProvider),
      const Transitions(spoken: SpokenTransition.gapless),
    );
  });

  test('a start with the server out of reach goes by what this device '
      'last read', () async {
    final settings = MemoryClientSettingsStore();
    final online = FakeRepository()
      ..sessionState = _signedIn('us-1')
      ..prefs = _chosen;
    _device(online, settings: settings);
    await pumpEventQueue();

    final offline = FakeRepository()
      ..sessionState = _signedIn('us-1')
      ..prefsReadError = _outOfReach;
    final later = _device(offline, settings: settings);
    await pumpEventQueue();
    expect(later.read(transitionsProvider), Transitions.of(_chosen));
  });

  test('one back at the standard is what this device keeps too', () async {
    final settings = MemoryClientSettingsStore();
    _device(
      FakeRepository()
        ..sessionState = _signedIn('us-1')
        ..prefs = _chosen,
      settings: settings,
    );
    await pumpEventQueue();

    // Read before anything plays, as an app opened on its home page does.
    final since = appContainer(
      repo: FakeRepository()..sessionState = _signedIn('us-1'),
      settings: settings,
    );
    await since.read(prefsControllerProvider.future);
    since.listen(transitionsProvider, (_, _) {});
    await pumpEventQueue();
    expect(since.read(transitionsProvider), const Transitions());

    final offline = _device(
      FakeRepository()
        ..sessionState = _signedIn('us-1')
        ..prefsReadError = _outOfReach,
      settings: settings,
    );
    await pumpEventQueue();
    expect(offline.read(transitionsProvider), const Transitions());
  });

  test('one account\'s are never another\'s', () async {
    final settings = MemoryClientSettingsStore();
    _device(
      FakeRepository()
        ..sessionState = _signedIn('us-1')
        ..prefs = _chosen,
      settings: settings,
    );
    await pumpEventQueue();

    final other = _device(
      FakeRepository()
        ..sessionState = _signedIn('us-2')
        ..prefsReadError = _outOfReach,
      settings: settings,
    );
    await pumpEventQueue();
    expect(other.read(transitionsProvider), const Transitions());
  });

  test('a crossfade chosen with no length stores the one it starts at, and '
      'keeps it when put away', () async {
    final repo = FakeRepository()..sessionState = _signedIn('us-1');
    final device = _device(repo, settings: MemoryClientSettingsStore());
    await pumpEventQueue();
    final prefs = device.read(prefsControllerProvider.notifier);

    await prefs.setMusicTransition(MusicTransition.crossfade);
    expect(repo.prefs.crossfadeSeconds, kDefaultCrossfadeSeconds);
    await prefs.setCrossfadeSeconds(12);
    await prefs.setMusicTransition(MusicTransition.gapless);
    expect(repo.prefs.musicTransition, MusicTransition.gapless);
    await prefs.setMusicTransition(MusicTransition.crossfade);
    expect(repo.prefs.crossfadeSeconds, 12);
    expect(
      device.read(transitionsProvider).crossfade,
      const Duration(seconds: 12),
    );
  });
}
