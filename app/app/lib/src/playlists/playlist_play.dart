import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../player/now_playing_controller.dart';
import '../providers.dart';
import '../queue/queue_state.dart';
import '../shell/routes.dart';
import '../shell/shell_messages.dart';
import 'playlists_controller.dart';

/// Plays a playlist's members into the dock, as the playlist. The
/// playlist screen's buttons and a card's play affordance both end here.
void playPlaylist(WidgetRef ref, PlaylistView view, {bool shuffle = false}) =>
    _playPlaylist(ref.read(nowPlayingProvider.notifier), view, shuffle);

/// Plays playlist [pid], called [name], from its card alone, through the
/// read its own screen makes. Straight from the repository: the provider's
/// backoff would hold a failure for seconds with nothing said.
Future<void> playPlaylistPid(
  WidgetRef ref,
  String pid, {
  String? name,
  bool shuffle = false,
}) async {
  // Read before the await, for the reason [playAlbumPid] does.
  final repository = ref.read(repositoryProvider);
  final playback = ref.read(nowPlayingProvider.notifier);
  final messenger = ref.read(shellMessengerProvider);
  void failed(String Function(AppLocalizations l10n) why, {String? name}) =>
      messenger.problemLocalized(
        why,
        about: NotificationKind.playlists,
        location: WaxRoute.playlist(pid),
        channel: ShellChannel.playback,
        subject: pid,
        name: name,
      );
  void nothing(Playlist playlist) =>
      failed((l10n) => l10n.playerNothingToPlay(playlist.name));
  try {
    if (shuffle) {
      // Drawn from the whole list.
      final view = await fetchPlaylistView(repository, pid);
      if (!_playPlaylist(playback, view, true)) nothing(view.playlist);
      return;
    }
    // In order the queue keeps only its first [kQueueCap], so one page
    // starts it, and the queue draws on from the page's end.
    final playlist = await repository.getPlaylist(pid);
    final page = await repository.listPlaylistItems(pid, limit: kQueueCap);
    final plays = _playPlaylist(
      playback,
      PlaylistView(playlist: playlist, entries: page.entries),
      false,
      nextCursor: page.nextCursor,
    );
    if (!plays) nothing(playlist);
  } on WaxDeckApiException catch (error) {
    failed((l10n) => explainError(l10n, error), name: name);
  }
}

/// Whether [view] plays, which an empty one does not.
bool _playPlaylist(
  NowPlayingController playback,
  PlaylistView view,
  bool shuffle, {
  String? nextCursor,
}) {
  return playback.play(
    <ItemSummary>[for (final entry in view.entries) entry.item],
    shuffle: shuffle,
    source: QueueSource(
      kind: QueueSourceKind.playlist,
      label: view.playlist.name,
      pid: view.playlist.pid,
      rolling: nextCursor != null,
      cursor: nextCursor ?? '',
    ),
  );
}
