import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/auth/own_join_request.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

import 'app_host.dart';
import 'fakes.dart';

const _here = 'http://home.test';
const _there = 'http://work.test';
const _sams = OwnJoinRequest(username: 'sam', secret: 'wxr_sam');

WaxDeckUser _user(String username) =>
    WaxDeckUser(id: 'us-$username', username: username, roles: const ['user']);

/// A device on [server] over [settings], as one launch of the app finds it.
ProviderContainer _launch(
  ClientSettingsStore settings, {
  String server = _here,
  FakeRepository? repo,
}) => appContainer(
  repo: repo,
  settings: settings,
  extra: [bootServerAddressProvider.overrideWithValue(server)],
);

Future<OwnJoinRequest?> _kept(ProviderContainer container) =>
    container.read(ownJoinRequestProvider.future);

void main() {
  late MemoryClientSettingsStore settings;
  setUp(() => settings = MemoryClientSettingsStore());

  test('a device that never asked holds none', () async {
    expect(await _kept(_launch(settings)), isNull);
  });

  test('a request is kept across a restart', () async {
    final first = _launch(settings);
    await first.read(ownJoinRequestProvider.notifier).keep(_here, _sams);
    expect(await _kept(first), _sams);

    expect(await _kept(_launch(settings)), _sams);
  });

  test('a request is its own server\'s, one a server', () async {
    final first = _launch(settings);
    await first.read(ownJoinRequestProvider.notifier).keep(_here, _sams);
    expect(await _kept(_launch(settings, server: _there)), isNull);

    const other = OwnJoinRequest(username: 'samwise', secret: 'wxr_work');
    final work = _launch(settings, server: _there);
    await work.read(ownJoinRequestProvider.notifier).keep(_there, other);
    expect(await _kept(_launch(settings)), _sams);
    expect(await _kept(_launch(settings, server: _there)), other);
  });

  test('moving to another server shows that server\'s request', () async {
    final container = _launch(settings);
    final own = container.read(ownJoinRequestProvider.notifier);
    await own.keep(_here, _sams);
    await container.read(serverAddressProvider.notifier).adopt(_there);
    expect(await _kept(container), isNull);
    await container.read(serverAddressProvider.notifier).adopt(_here);
    expect(await _kept(container), _sams);
  });

  test('one sent to a server since left is kept for that server', () async {
    final container = _launch(settings);
    final own = container.read(ownJoinRequestProvider.notifier);
    await container.read(serverAddressProvider.notifier).adopt(_there);
    await own.keep(_here, _sams);
    expect(await _kept(container), isNull);
    expect(await _kept(_launch(settings)), _sams);
  });

  test('forgetting names the one to forget', () async {
    final container = _launch(settings);
    final own = container.read(ownJoinRequestProvider.notifier);
    await own.keep(_here, _sams);
    await own.forget(secret: 'wxr_another');
    expect(await _kept(container), _sams);
    await own.forget(secret: _sams.secret);
    expect(await _kept(container), isNull);
    expect(await _kept(_launch(settings)), isNull);
  });

  test('signing in under its name forgets it, whatever the case', () async {
    final repo = FakeRepository()..signsIn = _user('Sam');
    final container = _launch(settings, repo: repo);
    await container.read(ownJoinRequestProvider.notifier).keep(_here, _sams);
    await container.read(authControllerProvider.future);
    await container
        .read(authControllerProvider.notifier)
        .login(username: 'Sam', password: 'po-ta-toes');
    await pumpEventQueue();
    expect(await _kept(container), isNull);
    expect(await _kept(_launch(settings)), isNull);
  });

  test('somebody else signing in keeps it', () async {
    final repo = FakeRepository()..signsIn = _user('frodo');
    final container = _launch(settings, repo: repo);
    await container.read(ownJoinRequestProvider.notifier).keep(_here, _sams);
    await container.read(authControllerProvider.future);
    await container
        .read(authControllerProvider.notifier)
        .login(username: 'frodo', password: 'po-ta-toes');
    await pumpEventQueue();
    expect(await _kept(container), _sams);
  });

  // A browser comes back from single sign-on signed in already.
  test('a session found under its name forgets it', () async {
    await _launch(settings)
        .read(ownJoinRequestProvider.notifier)
        .keep(_here, _sams);
    final container = _launch(
      settings,
      repo: FakeRepository(
        sessionState: SessionState(authenticated: true, user: _user('sam')),
      ),
    );
    await container.read(authControllerProvider.future);
    await pumpEventQueue();
    expect(await _kept(container), isNull);
  });
}
