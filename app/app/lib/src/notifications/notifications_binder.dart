import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../metadata/tags_owed.dart';
import '../playlists/playlist_sync_controller.dart';
import '../playlists/playlists_controller.dart';
import '../sync/server_event_bus.dart';
import '../sync/sync_providers.dart';
import 'notifications_controller.dart';

/// Feeds the bell for as long as a session lasts.
///
/// A listener on the shared server-event bus rather than a walk of its
/// own: whichever transport this build has, the bell wants the same
/// events the account refresh and the mirror already read.
final notificationsBinderProvider = Provider.autoDispose<void>((ref) {
  final local = ref.read(localNotificationsProvider.notifier);

  // One refetch per burst, not one per row. Each inbox row is its own
  // marker with its own pid, so the delta coalesces none of them: a
  // podcast sweep filing forty episodes arrives as forty markers, and
  // a page read apiece would be forty requests for one answer.
  Timer? coalescing;
  ref.onDispose(() => coalescing?.cancel());

  // The rows about files that kept their old tags: those of the last session
  // now, and all of them once a fix or a sweep ends, one question a burst.
  void askTagsOwed() {
    if (ref.mounted) unawaited(settleWrittenTags(ref.container));
  }

  Timer? asking;
  ref.onDispose(() => asking?.cancel());
  unawaited(local.stored.then((_) => askTagsOwed()));

  // The refetches the markers call for: the sync chip and sheet watch
  // the binding, and nothing else would tell an open playlist screen that
  // a background run just moved it. The review, upload and task markers
  // mint no row; their surfaces refetch elsewhere.
  final subscription = ref.watch(serverEventBusProvider).events.listen((event) {
    // The inbox is where the announcements land, so its own marker is
    // the one that refetches it. Invalidated rather than appended to:
    // the row carries a read stamp and an id this client has not seen.
    if (event.kind == 'notification') {
      coalescing?.cancel();
      coalescing = Timer(const Duration(milliseconds: 300), () {
        if (ref.mounted) ref.invalidate(notificationsProvider);
      });
    }
    if (event.kind == 'health') {
      asking?.cancel();
      asking = Timer(const Duration(milliseconds: 300), askTagsOwed);
    }
    final pid = event.pid;
    if (event.kind == 'playlist-synced' && pid != null) {
      ref.invalidate(playlistSyncProvider(pid));
      ref.invalidate(playlistDetailProvider(pid));
    }
  });
  // Nothing to clear on the way out: the controller empties the list
  // on an account change, and a disposal callback may not touch it.
  ref.onDispose(subscription.cancel);

  // This device's own transfers, which no server event describes. Null
  // on web, which has no local download manager.
  final downloads = ref.watch(downloadManagerProvider);
  if (downloads != null) {
    final transfers = downloads.progress.listen((update) {
      if (update.complete) local.recordDownloadCompleted();
    });
    ref.onDispose(transfers.cancel);
  }
});
