import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import '../home/stopped_queues.dart';
import '../l10n/l10n.dart';
import '../player/long_track.dart';

/// The Android Auto browse tree, fed from the local mirror so it works
/// offline: Continue for what was left part way, per-medium folders, and
/// Downloads for what is guaranteed playable with no connectivity. Only
/// the queues in Continue come from the server, and the folder goes
/// without them where it does not answer.
class MirrorBrowseSource implements BrowseSourcePort {
  MirrorBrowseSource(
    this.db, {
    required this.l10n,
    required this.history,
    this.historyWait = const Duration(seconds: 2),
  });

  final MirrorDatabase db;

  /// Reads the queues the account stopped, newest first.
  final Future<List<PlaybackSessionHistoryEntry>> Function() history;

  /// How long Continue waits for [history]: a head unit gives up on a
  /// folder that is slow to answer.
  final Duration historyWait;

  /// The queues Continue listed last, by session id, for the tap.
  Map<String, PlaybackSessionHistoryEntry> _listed = const {};

  /// The app's copy now, read at each browse so the folders follow a
  /// change of language the next time the car asks.
  final AppLocalizations Function() l10n;

  static const _continueId = 'continue';
  static const _musicId = 'music';
  static const _podcastsId = 'podcasts';
  static const _booksId = 'books';
  static const _downloadsId = 'downloads';

  /// What a leaf of Continue says beyond an item's pid: a queue's session,
  /// and a long track to start at its place, where every other folder's
  /// starts at its head.
  static const _queuePrefix = 'queue:';
  static const _resumePrefix = 'resume:';

  /// Head units render lists, not infinite scrolls; cap every folder.
  static const _folderCap = 300;

  @override
  Future<List<BrowseEntry>> children(String parentId) async {
    switch (parentId) {
      case browseRootId:
        final copy = l10n();
        return [
          BrowseEntry(id: _continueId, title: copy.autoFolderContinue),
          BrowseEntry(id: _musicId, title: copy.autoFolderMusic),
          BrowseEntry(id: _podcastsId, title: copy.autoFolderPodcasts),
          BrowseEntry(id: _booksId, title: copy.autoFolderAudiobooks),
          BrowseEntry(id: _downloadsId, title: copy.autoFolderDownloads),
        ];
      case _continueId:
        return _continueFolder();
      case _downloadsId:
        final pids = await mirrorDownloadedPids(db);
        return _hydrate(pids);
      case _musicId:
        return _mediumFolder(MediaType.music);
      case _podcastsId:
        return _mediumFolder(MediaType.podcast);
      case _booksId:
        return _mediumFolder(MediaType.audiobook);
      default:
        return const [];
    }
  }

  /// The items that keep a place, and Home's stopped queues among them by
  /// when each was left.
  Future<List<BrowseEntry>> _continueFolder() async {
    final (items, sessions) = await (
      mirrorInProgress(db, longTrack: kLongTrack),
      _history(),
    ).wait;
    final queues = stoppedQueues(sessions, l10n());
    _listed = {for (final queue in queues) queue.session.id: queue.session};
    return [
      for (final (:entry, at: _) in mergedByAge<_Dated>(
        [
          for (final (:item, :at) in items)
            (
              at: at,
              entry: BrowseEntry(
                id: item.mediaType == MediaType.music
                    ? '$_resumePrefix${item.pid}'
                    : item.pid,
                title: item.title,
                subtitle: item.artist,
                playable: true,
              ),
            ),
        ],
        [
          for (final queue in queues)
            (
              at: queue.session.positionAt,
              entry: BrowseEntry(
                id: '$_queuePrefix${queue.session.id}',
                title: queue.title,
                subtitle: queue.caption,
                playable: true,
              ),
            ),
        ],
        (dated) => dated.at,
      ))
        entry,
    ];
  }

  /// [history] in time, or none: offline, signed out, or slow.
  Future<List<PlaybackSessionHistoryEntry>> _history() async {
    try {
      return await history().timeout(historyWait);
    } on Object {
      return const <PlaybackSessionHistoryEntry>[];
    }
  }

  /// The pid of a leaf that starts at its item's place, null for any other.
  String? resumedPid(String id) =>
      id.startsWith(_resumePrefix) ? id.substring(_resumePrefix.length) : null;

  /// Whether a leaf is a queue, which [queueOf] reads.
  bool isQueue(String id) => id.startsWith(_queuePrefix);

  /// The queue a leaf puts back: as last listed, or read again where a head
  /// unit kept the leaf past this process. Null once the server has no such
  /// session, or does not answer.
  Future<PlaybackSessionHistoryEntry?> queueOf(String id) async {
    final sessionId = id.substring(_queuePrefix.length);
    return _listed[sessionId] ??
        (await _history())
            .where((session) => session.id == sessionId)
            .firstOrNull;
  }

  Future<List<BrowseEntry>> _mediumFolder(MediaType medium) async {
    final page = await mirrorItemsPage(
      db,
      mediaType: medium,
      limit: _folderCap,
    );
    return [
      for (final item in page.items)
        BrowseEntry(
          id: item.pid,
          title: item.title,
          subtitle: item.artist,
          playable: true,
        ),
    ];
  }

  Future<List<BrowseEntry>> _hydrate(List<String> pids) async {
    final out = <BrowseEntry>[];
    for (final pid in pids) {
      final item = await mirrorItemByPid(db, pid);
      if (item == null) continue;
      out.add(
        BrowseEntry(
          id: item.pid,
          title: item.title,
          subtitle: item.artist,
          playable: true,
        ),
      );
    }
    return out;
  }
}

typedef _Dated = ({DateTime? at, BrowseEntry entry});
