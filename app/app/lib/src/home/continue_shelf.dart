import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/artwork_providers.dart';
import '../connect/connect_providers.dart';
import '../l10n/l10n.dart';
import '../library/item_play.dart';
import '../media_view.dart';
import '../player/now_playing_controller.dart';
import '../player/play_progress.dart';
import '../presenters/media_tiles.dart';
import '../providers.dart';
import '../radio/radio_controller.dart';
import '../radio/radio_screen.dart' show tuneStation;
import '../shell/semantics_ids.dart';
import '../sync/streamed_play_states.dart';
import 'home_shelves.dart';
import 'item_shelf.dart';
import 'stopped_queues.dart';

const _shelf = 'continue';

/// What was left part way, whatever it was, most recent first: the items
/// that keep a place (a book, an episode, a long track), the queues that
/// stopped in the middle, and the last station if radio was the last thing
/// played.
///
/// A track alone is not here: music comes back as the queue it was heard
/// in, at the track and the position it stopped on.
///
/// The items decide whether the shelf is loading or failed. The queues and
/// the station join as they land, and a read of theirs that fails leaves
/// them out.
class ContinueShelf extends ConsumerWidget {
  const ContinueShelf({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final title = l10n.homeContinueTitle;
    final async = ref.watch(continueListeningShelfProvider);
    if (!async.hasValue) {
      return SliverToBoxAdapter(
        child: async.hasError
            ? FailedShelf(
                shelf: _shelf,
                title: title,
                onRetry: () => ref.invalidate(continueListeningShelfProvider),
              )
            : DelayedShelfSkeleton(title: title),
      );
    }
    final cards = mergedByAge(
      _itemCards(context, ref, async.requireValue),
      <_Card>[..._queueCards(context, ref), ?_stationCard(context, ref)],
      (card) => card.at,
    ).take(kHomeShelfCards).toList();
    if (cards.isEmpty) {
      return const SliverToBoxAdapter(child: SizedBox.shrink());
    }
    final tiles = <MediaTileData>[for (final card in cards) card.tile];
    void on(MediaTileData tile, void Function(_Card card) act) {
      final at = tiles.indexOf(tile);
      if (at >= 0) act(cards[at]);
    }

    return SliverToBoxAdapter(
      child: Semantics(
        // A region rather than a node that swallows its subtree; see
        // `ItemShelf` for why.
        container: true,
        explicitChildNodes: true,
        identifier: SemanticsIds.shelf(_shelf),
        child: Padding(
          padding: const EdgeInsets.only(bottom: WaxSpace.s24),
          child: ShelfRow(
            title: title,
            items: tiles,
            backSemanticsId: SemanticsIds.shelfBack(_shelf),
            forwardSemanticsId: SemanticsIds.shelfForward(_shelf),
            onTapItem: (tile) => on(tile, (card) => card.play()),
            onPlayItem: (tile) => on(tile, (card) => card.play()),
            playLabelAt: (at) => cards[at].playLabel,
            onMoreItem: (tile) => on(tile, (card) => card.menu?.call()),
            itemHasMenu: (tile) {
              final at = tiles.indexOf(tile);
              return at >= 0 && cards[at].menu != null;
            },
          ),
        ),
      ),
    );
  }

  /// The items the server lists, a position the stream reported since
  /// folded in, and those it moved in front.
  List<_Card> _itemCards(
    BuildContext context,
    WidgetRef ref,
    HomeShelfItems read,
  ) {
    // This shelf's own items only, since the reports are replaced whole on
    // every report, for any item.
    final streamed = <String, PlayState>{
      for (final item in read.items)
        item.pid: ?ref.watch(
          streamedPlayStatesProvider.select((all) => all[item.pid]),
        ),
    };
    final store = ref.watch(artworkStoreProvider);
    final l10n = context.l10n;
    final wax = context.waxL10n;
    return <_Card>[
      for (final item in _reportedFirst(read.items, read.progress, streamed))
        if (newerProgress(read.progress[item.pid], streamed[item.pid])
            case final progress)
          (
            at: progress.updatedAt,
            tile: itemCardTile(
              item,
              l10n: l10n,
              wax: wax,
              store: store,
              progress: progress,
              semanticsId: SemanticsIds.shelfCard(_shelf, item.pid),
            ),
            play: () => playOrResumeItem(ref, item, progress),
            playLabel: resumeLabel(l10n, item, progress),
            menu: () => unawaited(
              showItemCardMenu(
                context,
                ref,
                item,
                progress,
                // The tap carries it on, so the menu is the way in.
                withOpen: true,
              ),
            ),
          ),
    ];
  }

  /// [items] with the cards whose position the stream moved since [read]
  /// in front, newest report first, and the rest in the order read. One
  /// the stream took back to zero is gone: it was left from its start, or
  /// it ended, and the next read says which.
  ///
  /// A report newer than its card's read is progress made after the read,
  /// so newer than anything the read ordered by. A finished one keeps its
  /// place until the read that takes it off, and a report that moved no
  /// position (a star) leaves the order alone.
  static List<ItemSummary> _reportedFirst(
    List<ItemSummary> items,
    PlayProgressView read,
    Map<String, PlayState> streamed,
  ) {
    final moved = <(ItemSummary, DateTime)>[];
    final rest = <ItemSummary>[];
    for (final item in items) {
      final report = streamed[item.pid];
      final held = read[item.pid];
      if (report == null || identical(newerProgress(held, report), held)) {
        rest.add(item);
      } else if (report.positionMs == 0) {
        continue;
      } else if (report.finished || report.positionMs == held.positionMs) {
        rest.add(item);
      } else {
        moved.add((
          item,
          report.updatedAt ?? DateTime.fromMillisecondsSinceEpoch(0),
        ));
      }
    }
    moved.sort((a, b) => b.$2.compareTo(a.$2));
    return <ItemSummary>[for (final (item, _) in moved) item, ...rest];
  }

  List<_Card> _queueCards(BuildContext context, WidgetRef ref) {
    final sessions =
        ref.watch(sessionHistoryProvider).value ??
        const <PlaybackSessionHistoryEntry>[];
    final store = ref.watch(artworkStoreProvider);
    final l10n = context.l10n;
    return <_Card>[
      for (final queue in stoppedQueues(sessions, l10n))
        (
          at: queue.session.positionAt,
          tile: stoppedQueueTile(
            queue,
            l10n: l10n,
            store: store,
            semanticsId: SemanticsIds.shelfCard(_shelf, queue.session.id),
          ),
          play: () => resumeStoppedQueue(
            ref.read(nowPlayingProvider.notifier),
            queue.session,
          ),
          playLabel: l10n.libraryResumeItem(queue.title),
          menu: null,
        ),
    ];
  }

  _Card? _stationCard(BuildContext context, WidgetRef ref) {
    final listen = ref.watch(newestListenProvider).value;
    if (listen == null || listen.mediaType != StatsMediaType.radio) return null;
    final station = ref
        .watch(radioStationsProvider)
        .value
        ?.where((station) => station.pid == listen.pid)
        .firstOrNull;
    if (station == null) return null;
    return (
      at: listen.startedAt.add(Duration(milliseconds: listen.msPlayed)),
      tile: stationTile(
        station,
        subtitle: null,
        artwork: waxStationLogo(
          ref.watch(artworkStoreProvider),
          ref.watch(repositoryProvider),
          station,
        ),
        semanticsId: SemanticsIds.shelfCard(_shelf, station.pid),
      ),
      play: () {
        final radio = ref.read(radioPlaybackProvider);
        if (radio.station?.pid != station.pid) {
          unawaited(tuneStation(context, ref, station));
        } else if (!radio.starting && !ref.read(audioEngineProvider).playing) {
          // On the air but silenced where it stands (a lock screen's pause).
          unawaited(ref.read(radioPlaybackProvider.notifier).toggle());
        }
      },
      playLabel: context.l10n.radioTuneIn(station.name),
      menu: null,
    );
  }
}

/// One card, whatever it carries on. [at] is when it was left, null for an
/// item the server never stamped.
typedef _Card = ({
  DateTime? at,
  MediaTileData tile,
  void Function() play,
  String? playLabel,
  void Function()? menu,
});
