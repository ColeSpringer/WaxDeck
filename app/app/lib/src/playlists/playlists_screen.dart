import 'dart:async';

import 'package:flutter/foundation.dart' show mergeSort;
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/artwork_providers.dart';
import '../l10n/l10n.dart';
import '../library/list_order.dart';
import '../presenters/media_tiles.dart';
import '../search/search_chrome.dart';
import '../settings/client_prefs.dart';
import '../shell/async_sliver_face.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import 'playlist_actions.dart';
import 'playlist_create.dart';
import 'playlist_import.dart';
import 'playlist_play.dart';
import 'playlists_controller.dart';

/// The caller's playlists and every shared one, as covers. The section
/// headers only appear where both exist: one over the whole screen names
/// nothing.
class PlaylistsScreen extends ConsumerWidget {
  const PlaylistsScreen({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final state = ref.watch(playlistsProvider);
    final all = <Playlist>[...?state.value];
    // The server answers by name, so that order takes no sort here.
    if (ref.watch(listOrderProvider(OrderedList.playlists)) ==
        ListOrder.updated) {
      mergeSort(all, compare: (a, b) => b.updatedAt.compareTo(a.updatedAt));
    }
    final mine = <Playlist>[
      for (final pl in all)
        if (pl.isOwner) pl,
    ];
    final shared = <Playlist>[
      for (final pl in all)
        if (!pl.isOwner) pl,
    ];
    final split = mine.isNotEmpty && shared.isNotEmpty;
    final l10n = context.l10n;

    return WaxScaffold(
      title: l10n.playlistsTitle,
      actions: <Widget>[
        WaxIconButton(
          glyph: WaxIcons.add,
          label: l10n.playlistsNew,
          semanticsId: SemanticsIds.playlistAdd,
          onPressed: () => unawaited(showCreatePlaylistDialog(context)),
        ),
        const PlaylistImportMenu(),
        const SearchAction(),
      ],
      slivers: <Widget>[
        AsyncSliverFace<List<Playlist>>(
          state: ref.watch(listOrdersKnownProvider)
              ? state
              : const AsyncLoading<List<Playlist>>(),
          skeleton: SkeletonShape.grid,
          errorTitle: l10n.playlistsLoadError,
          onRetry: () => ref.invalidate(playlistsProvider),
          isEmpty: (value) => value.isEmpty,
          empty: (context, _) => SliverFillRemaining(
            hasScrollBody: false,
            child: EmptyState(
              title: l10n.playlistsEmptyTitle,
              glyph: WaxIcons.playlists,
              actionLabel: l10n.playlistsNew,
              onAction: () => unawaited(showCreatePlaylistDialog(context)),
            ),
          ),
          builder: (context, _) =>
              _Sections(mine: mine, shared: shared, split: split),
        ),
        const SliverToBoxAdapter(child: SizedBox(height: WaxSpace.s32)),
      ],
    );
  }
}

/// Yours, then the server's, as one sliver.
class _Sections extends StatelessWidget {
  const _Sections({
    required this.mine,
    required this.shared,
    required this.split,
  });

  final List<Playlist> mine;
  final List<Playlist> shared;

  /// Whether headers are drawn at all.
  final bool split;

  @override
  Widget build(BuildContext context) {
    final sizeClass = WaxSizeClass.of(context);
    final l10n = context.l10n;
    return SliverPadding(
      padding: sizeClass.gutter,
      sliver: SliverMainAxisGroup(
        slivers: <Widget>[
          SliverToBoxAdapter(
            child: ListHeaderRow(
              padding: const EdgeInsets.only(bottom: WaxSpace.s8),
              leading: Text(
                l10n.playlistsCount(mine.length + shared.length),
                style: WaxType.caption.copyWith(
                  color: WaxColors.of(context).textTertiary,
                ),
              ),
              sort: const ListOrderChoice(OrderedList.playlists),
            ),
          ),
          if (split)
            SliverToBoxAdapter(
              child: SectionHeader(title: l10n.playlistsSectionYours),
            ),
          if (mine.isNotEmpty) _PlaylistGrid(playlists: mine),
          if (split)
            SliverToBoxAdapter(
              child: Padding(
                padding: const EdgeInsets.only(top: WaxSpace.s24),
                child: SectionHeader(title: l10n.playlistsSectionShared),
              ),
            ),
          if (shared.isNotEmpty) _PlaylistGrid(playlists: shared),
        ],
      ),
    );
  }
}

/// A card's key, so the card moves with its playlist (see [indexByKey]).
Key _playlistKey(Playlist playlist) =>
    ValueKey(SemanticsIds.playlist(playlist.pid));

class _PlaylistGrid extends ConsumerWidget {
  const _PlaylistGrid({required this.playlists});

  final List<Playlist> playlists;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final sizeClass = WaxSizeClass.of(context);
    final store = ref.watch(artworkStoreProvider);
    final l10n = context.l10n;
    return SliverLayoutBuilder(
      builder: (context, constraints) {
        final grid = MediaCard.gridFor(
          constraints.crossAxisExtent,
          extent: sizeClass.gridExtent * ref.watch(gridScaleProvider),
        );
        return SliverGrid.builder(
          gridDelegate: SliverGridDelegateWithFixedCrossAxisCount(
            crossAxisCount: grid.columns,
            mainAxisSpacing: WaxShellMetrics.gridGap,
            crossAxisSpacing: WaxShellMetrics.gridGap,
            mainAxisExtent: MediaCard.heightFor(context, width: grid.width),
          ),
          itemCount: playlists.length,
          findChildIndexCallback: indexByKey(playlists, _playlistKey),
          itemBuilder: (context, index) {
            final playlist = playlists[index];
            return MediaCard(
              key: _playlistKey(playlist),
              data: playlistTile(
                playlist,
                l10n: l10n,
                store: store,
                semanticsId: SemanticsIds.playlist(playlist.pid),
              ),
              width: grid.width,
              // Gone to: a playlist is a link, declared under here.
              onTap: () => context.go(WaxRoute.playlist(playlist.pid)),
              onPlay: () => unawaited(
                playPlaylistPid(ref, playlist.pid, name: playlist.name),
              ),
              onMore: () =>
                  unawaited(showPlaylistMenuSheet(context, ref, playlist)),
              moreSemanticsId: SemanticsIds.playlistMore(playlist.pid),
            );
          },
        );
      },
    );
  }
}
