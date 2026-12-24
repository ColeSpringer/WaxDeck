import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter/widgets.dart'
    show AppLifecycleListener, AppLifecycleState, WidgetsBinding;
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

import '../auth/auth_controller.dart';
import '../downloads/download_notices.dart';
import '../downloads/wake.dart';
import '../downloads/wifi_only_gate.dart';
import '../l10n/off_tree.dart';
import '../providers.dart';
import '../settings/client_prefs.dart';
import 'test_env/test_env.dart';

/// The local mirror database. Native only: the web SPA stays
/// server-backed and rides invalidations directly.
final mirrorDatabaseProvider = Provider<MirrorDatabase?>((ref) {
  if (kIsWeb || inFlutterTest) return null;
  final db = openMirrorDatabase();
  ref.onDispose(db.close);
  return db;
});

/// The delta-sync engine (native). Tests get null unless they override.
final syncEngineProvider = Provider<SyncEngine?>((ref) {
  final db = ref.watch(mirrorDatabaseProvider);
  if (db == null) return null;
  // The client, not an account's view: the engine holds every account's
  // queued writes, and sends each made for the account that queued it.
  final repository = ref.watch(apiClientProvider);
  final engine = SyncEngine(
    db: db,
    repository: repository,
    channelFactory: eventsChannelFactory(
      baseUrl: ref.watch(serverBaseUrlProvider),
      token: () => repository.authToken,
    ),
  );
  ref.onDispose(engine.dispose);
  return engine;
});

/// Downloads of original files for offline playback (native).
final downloadManagerProvider = Provider<DownloadManagerPort?>((ref) {
  final db = ref.watch(mirrorDatabaseProvider);
  if (db == null) return null;
  final manager = BackgroundDownloadManager(
    db: db,
    // Read rather than watched: this provider builds the engine that owns
    // every in-flight transfer, and rebuilding it because the address or
    // the setting moved would orphan them all.
    repository: () => ref.read(repositoryProvider),
    gate: ref.read(transferGateProvider),
    copy: () => downloadCopy(ref.read(offTreeL10nProvider)),
    maxKbps: () => downloadMaxKbps(ref),
    wake: wakeApp,
  );
  ref.onDispose(manager.dispose);
  tellOfServerChanges(ref, manager);
  tellOfReturns(ref, manager);
  followAppFront(ref, manager);
  onAppWoken(manager.woken);
  followDownloadSpeed(ref, manager);
  // What a previous run left, before anything new starts.
  unawaited(manager.recover());
  return manager;
});

/// Tells [manager] each time the app reaches another server, where an
/// item the last one did not know is read again. On the container: nothing
/// need watch the manager, and an unwatched provider's own listeners are
/// paused.
void tellOfServerChanges(Ref ref, BackgroundDownloadManager manager) {
  final address = ref.container.listen(
    apiClientProvider,
    (_, _) => manager.serverChanged(),
  );
  ref.onDispose(address.close);
}

/// Tells [manager] each time the device has a connection again or somebody
/// signs in, so what waits for a server or for its leave asks at once. On the
/// container, for the reason [tellOfServerChanges] is.
void tellOfReturns(Ref ref, BackgroundDownloadManager manager) {
  final returns = ref
      .read(connectivityProvider)
      .returns
      .listen((_) => manager.askAgain());
  ref.onDispose(returns.cancel);
  final account = ref.container.listen(signedInAccountProvider, (_, account) {
    if (account != null) manager.askAgain();
  });
  ref.onDispose(account.close);
}

/// Tells [manager] whether the app is in front, first and at each change.
void followAppFront(Ref ref, BackgroundDownloadManager manager) {
  bool front(AppLifecycleState? state) =>
      state == AppLifecycleState.resumed || state == AppLifecycleState.inactive;
  var now = front(WidgetsBinding.instance.lifecycleState);
  manager.inFront(now);
  final changes = AppLifecycleListener(
    onStateChange: (state) {
      if (front(state) == now) return;
      manager.inFront(now = !now);
    },
  );
  ref.onDispose(changes.dispose);
}

/// The speed this device downloads at, in the kbit/s the server takes;
/// null for no limit.
int? downloadMaxKbps(Ref ref) {
  final mbps = ref.read(downloadSpeedProvider);
  return mbps == 0 ? null : mbps * 1000;
}

/// Tells [manager] each time the device's download speed changes, the
/// stored one arriving a moment after launch included. On the container,
/// for the reason [tellOfServerChanges] is.
void followDownloadSpeed(Ref ref, BackgroundDownloadManager manager) {
  final speed = ref.container.listen(
    downloadSpeedProvider,
    (_, _) => manager.speedChanged(),
  );
  ref.onDispose(speed.close);
}

/// Engine status for the offline banner; empty stream when no engine.
final syncStatusProvider = StreamProvider.autoDispose<SyncStatus>((ref) {
  final engine = ref.watch(syncEngineProvider);
  if (engine == null) return const Stream.empty();
  return engine.status;
});

/// Whether the screens take the server for out of reach: they show the
/// offline affordances and reads flip to the mirror. The engine's word
/// alone: with the socket not up, it is past a failure, or was started on
/// a session opened from memory, and stays so through its retries until a
/// connect answers. A first connect still out is not offline. The artwork
/// store keeps a stricter reading of its own (`serverReachable`).
final offlineProvider = Provider.autoDispose<bool>((ref) {
  final engine = ref.watch(syncEngineProvider);
  if (engine == null) return false;
  final status = ref.watch(syncStatusProvider).value ?? engine.current;
  return engine.started && !status.online && status.retrying;
});
