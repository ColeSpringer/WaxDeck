import 'dart:async';

import 'package:flutter/widgets.dart' show AppLifecycleState;
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/connectivity/connectivity_port.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/settings/client_prefs.dart';
import 'package:waxdeck/src/sync/sync_providers.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

import 'app_host.dart';
import 'fakes.dart';

/// An engine with nothing to move.
class _Idle implements TransferEnginePort {
  @override
  Stream<TransferEvent> get events => const Stream<TransferEvent>.empty();

  @override
  void dispose() {}

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

/// The real manager, counting what it is told.
class _Told extends BackgroundDownloadManager {
  _Told({required super.db, super.maxKbps})
    : super(
        repository: FakeRepository.new,
        engine: _Idle(),
        copy: () => throw UnimplementedError(),
      );

  var changes = 0;

  @override
  void speedChanged() => changes++;

  var returns = 0;

  @override
  void askAgain() => returns++;

  final front = <bool>[];

  @override
  void inFront(bool front) => this.front.add(front);
}

/// A connection that comes back when told.
class _Returning implements ConnectivityPort {
  final back = StreamController<void>();

  @override
  Future<ConnectionCost> cost() async => ConnectionCost.unmetered;

  @override
  Stream<ConnectionCost> get costs => const Stream<ConnectionCost>.empty();

  @override
  Stream<void> get returns => back.stream;
}

/// Who is signed in, as the test says.
class _Who extends Notifier<String?> {
  @override
  String? build() => 'us-1';

  void set(String? account) => state = account;
}

final _whoProvider = NotifierProvider<_Who, String?>(_Who.new);

void main() {
  test('somebody signing in has what waits ask at once, and a sign-out does '
      'not', () async {
    final db = inMemoryMirrorDatabase();
    addTearDown(db.close);
    late _Told manager;
    final container = appContainer(
      extra: [
        signedInAccountProvider.overrideWith((ref) => ref.watch(_whoProvider)),
        connectivityProvider.overrideWithValue(_Returning()),
        downloadManagerProvider.overrideWith((ref) {
          manager = _Told(db: db);
          ref.onDispose(manager.dispose);
          tellOfReturns(ref, manager);
          return manager;
        }),
      ],
    );
    container.read(downloadManagerProvider);
    await pumpEventQueue();
    expect(manager.returns, 0);

    container.read(_whoProvider.notifier).set(null);
    await pumpEventQueue();
    expect(manager.returns, 0);
    container.read(_whoProvider.notifier).set('us-2');
    await pumpEventQueue();
    expect(manager.returns, 1);
  });

  test('the manager reads the device speed in kbit/s, and is told when it '
      'changes though nothing watches it', () async {
    final db = inMemoryMirrorDatabase();
    addTearDown(db.close);
    late _Told manager;
    final container = appContainer(
      settings: MemoryClientSettingsStore(),
      extra: [
        downloadManagerProvider.overrideWith((ref) {
          manager = _Told(db: db, maxKbps: () => downloadMaxKbps(ref));
          ref.onDispose(manager.dispose);
          followDownloadSpeed(ref, manager);
          return manager;
        }),
      ],
    );
    container.read(downloadManagerProvider);
    await pumpEventQueue();
    expect(manager.maxKbps(), isNull);
    expect(manager.changes, 0);

    container.read(downloadSpeedProvider.notifier).set(2);
    await pumpEventQueue();

    expect(manager.maxKbps(), 2000);
    expect(manager.changes, 1);
  });

  testWidgets('the manager is told where the app is, at first and as it '
      'changes', (tester) async {
    final db = inMemoryMirrorDatabase();
    addTearDown(db.close);
    late _Told manager;
    final container = appContainer(
      extra: [
        downloadManagerProvider.overrideWith((ref) {
          manager = _Told(db: db);
          ref.onDispose(manager.dispose);
          followAppFront(ref, manager);
          return manager;
        }),
      ],
    );
    void at(AppLifecycleState state) =>
        tester.binding.handleAppLifecycleStateChanged(state);
    at(AppLifecycleState.resumed);
    container.read(downloadManagerProvider);
    expect(manager.front, [true]);

    // The shade drawn over it, then home, and back.
    at(AppLifecycleState.inactive);
    expect(manager.front, [true]);
    at(AppLifecycleState.hidden);
    at(AppLifecycleState.paused);
    expect(manager.front, [true, false]);
    at(AppLifecycleState.hidden);
    at(AppLifecycleState.inactive);
    at(AppLifecycleState.resumed);
    expect(manager.front, [true, false, true]);
  });

  test('the manager is told when the connection comes back', () async {
    final db = inMemoryMirrorDatabase();
    addTearDown(db.close);
    final connection = _Returning();
    addTearDown(connection.back.close);
    late _Told manager;
    final container = appContainer(
      extra: [
        connectivityProvider.overrideWithValue(connection),
        downloadManagerProvider.overrideWith((ref) {
          manager = _Told(db: db);
          ref.onDispose(manager.dispose);
          tellOfReturns(ref, manager);
          return manager;
        }),
      ],
    );
    container.read(downloadManagerProvider);
    expect(manager.returns, 0);

    connection.back.add(null);
    await pumpEventQueue();

    expect(manager.returns, 1);
  });
}
