import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/art_source_label.dart';
import '../artwork/artwork_providers.dart';
import '../discovery/discovery_actions.dart';
import '../home/pin_action.dart';
import '../l10n/l10n.dart';
import '../library/item_delete.dart';
import '../library/item_kind.dart';
import '../library/item_menu.dart';
import '../notifications/notifications_controller.dart';
import '../sharing/share_dialog.dart';
import '../player/entity_star_rating_row.dart';
import '../player/now_playing_controller.dart';
import '../player/play_progress.dart';
import '../presenters/media_tiles.dart';
import '../queue/queue_drag.dart';
import '../queue/queue_state.dart';
import '../search/search_chrome.dart';
import '../settings/client_prefs.dart';
import '../settings/settings_registry.dart';
import '../shell/async_sliver_face.dart';
import '../shell/commands.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'album_detail.dart';
import 'album_play.dart';
import 'entity_facts.dart';
import 'music_controllers.dart';

/// One album: its cover, what it is, and its tracks in the order they
/// were pressed.
///
/// The location is the album's own pid, so this screen is a link
/// somebody can send. It replaces the bucket listing that used to answer
/// here: the same items, but as a release rather than as a filtered
/// list.
class AlbumScreen extends ConsumerWidget {
  const AlbumScreen({required this.pid, this.label, super.key});

  /// The album entity's pid (`al-...`), which is also the bucket handle
  /// its listing drills by.
  final String pid;

  /// The title the caller had in hand. A hint, never a dependency: a
  /// reload or a shared link arrives without one and the screen names
  /// itself from what it loads.
  final String? label;

  MusicListing get _listing => (
    dimension: MusicDimension.albums,
    segment: pid,
    domain: BrowseDomain.wholeLibrary,
    order: null,
  );

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final listing = ref.watch(musicItemsProvider(_listing));
    final album = ref.watch(albumDetailProvider(pid));
    // The tracks wait for the album, asked for beside them: it says whose
    // they are and where the cover came from, and a page drawn without it
    // would say it late, moving everything under it.
    final state = album.hasValue || album.hasError || listing.hasError
        ? listing
        : const AsyncValue<MusicItemsState>.loading();
    final tracks = albumOrder(state.value?.items ?? const <ItemSummary>[]);
    final facts = AlbumFacts.of(
      context.l10n,
      context.waxL10n,
      tracks,
      album: album.value,
      fallbackTitle: label,
    );

    return CommandScope(
      // The header's two buttons, named after this album. The runs read
      // the listing rather than closing over it: a scope keeps the
      // closure it first registered while the offer is unchanged.
      commands: <WaxCommand>[
        if (tracks.isNotEmpty) ...<WaxCommand>[
          WaxCommand(
            id: 'album-play',
            label: context.l10n.musicCommandPlay(facts.title),
            section: WaxCommandSection.playback,
            glyph: WaxIcons.play,
            run: (context, ref) => _playLive(context, ref),
          ),
          WaxCommand(
            id: 'album-shuffle',
            label: context.l10n.musicCommandShuffle(facts.title),
            section: WaxCommandSection.playback,
            glyph: WaxIcons.shuffle,
            run: (context, ref) => _playLive(context, ref, shuffle: true),
          ),
        ],
      ],
      child: _screen(context, ref, state, tracks, facts),
    );
  }

  void _playLive(BuildContext context, WidgetRef ref, {bool shuffle = false}) {
    final items = ref.read(musicItemsProvider(_listing)).value?.items;
    final tracks = albumOrder(items ?? const <ItemSummary>[]);
    playAlbum(
      ref,
      pid: pid,
      title: AlbumFacts.of(
        context.l10n,
        context.waxL10n,
        tracks,
        fallbackTitle: label,
      ).title,
      tracks: tracks,
      shuffle: shuffle,
    );
  }

  Widget _screen(
    BuildContext context,
    WidgetRef ref,
    AsyncValue<MusicItemsState> state,
    List<ItemSummary> tracks,
    AlbumFacts facts,
  ) {
    // The listing answers an empty page for any key, so an empty one says
    // nothing about whether the album is there; the album's own read does,
    // and the page waits for it rather than drawing an empty album.
    final unproven = state.hasValue && !state.hasError && tracks.isEmpty
        ? unprovenEntityFace(
            context,
            ref.watch(albumDetailProvider(pid)),
            errorTitle: context.l10n.musicAlbumLoadError,
            onRetry: () => ref.invalidate(albumDetailProvider(pid)),
          )
        : null;
    return WaxScaffold(
      title: facts.title,
      largeTitle: false,
      // Back to where the visitor was, the index when nothing is
      // recorded: a cold link, a reload.
      onBack: () =>
          context.back(fallback: WaxRoute.musicIndex(MusicDimension.albums)),
      backSemanticsId: SemanticsIds.navBack,
      actions: const <Widget>[SearchAction()],
      slivers: <Widget>[
        if (unproven != null)
          unproven
        else ...<Widget>[
          // Drawn with the tracks, not before: until they are in it could
          // only say there are none.
          if (state.hasValue)
            SliverToBoxAdapter(
              child: _Header(pid: pid, facts: facts, tracks: tracks),
            ),
          AsyncSliverFace<MusicItemsState>(
            state: state,
            skeletonFills: true,
            errorTitle: context.l10n.musicAlbumLoadError,
            onRetry: () => ref.invalidate(musicItemsProvider(_listing)),
            isEmpty: (_) => tracks.isEmpty,
            empty: (context, _) => SliverFillRemaining(
              hasScrollBody: false,
              child: EmptyState(
                title: context.l10n.musicAlbumEmptyTitle,
                glyph: WaxIcons.albums,
              ),
            ),
            builder: (context, _) =>
                _TrackList(tracks: tracks, facts: facts, albumPid: pid),
          ),
          if (tracks.isNotEmpty)
            SliverToBoxAdapter(
              child: _ReleaseDetail(pid: pid, track: tracks.first),
            ),
          if (state.hasValue)
            SliverToBoxAdapter(child: _AlbumIdentity(pid: pid)),
        ],
      ],
    );
  }
}

/// The release's own identity: its type, barcode, label, catalog number,
/// media, country.
///
/// Deliberately not behind the technical-details switch that governs the
/// codec chip above. That switch draws the line between what the *file*
/// is and what the *release* is, and every one of these is the second: a
/// catalog number is printed on the sleeve.
///
/// Renders nothing at all when the album carries none of the six, which
/// is most of them - a header of six blank labels would be worse than
/// no block, and the absence is not something a listener can act on.
class _AlbumIdentity extends ConsumerWidget {
  const _AlbumIdentity({required this.pid});

  final String pid;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    // Silent while loading and silent on failure, like the "Appears on"
    // shelf: identity is an extra, and the screen is complete without it.
    final album = ref.watch(albumDetailProvider(pid)).value;
    if (album == null || !album.hasIdentity) return const SizedBox.shrink();
    final colors = WaxColors.of(context);
    final sizeClass = WaxSizeClass.of(context);
    final l10n = context.l10n;
    final facts = <(String, String)>[
      if (album.releaseType case final type?)
        (l10n.musicFieldReleaseGroupType, releaseGroupTypeLabel(l10n, type)),
      for (final field in AlbumIdentityField.values)
        if (albumIdentityValue(album, field) case final value
            when value.isNotEmpty)
          (field.labelOf(l10n), value),
    ];
    return Padding(
      padding: EdgeInsets.fromLTRB(
        sizeClass.gutter.horizontal / 2,
        0,
        sizeClass.gutter.horizontal / 2,
        WaxSpace.s32,
      ),
      child: Semantics(
        container: true,
        explicitChildNodes: true,
        identifier: SemanticsIds.albumIdentity,
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: <Widget>[
            SectionHeader(title: l10n.musicAlbumReleaseTitle),
            for (final (label, value) in facts)
              Padding(
                padding: const EdgeInsets.only(bottom: WaxSpace.s8),
                child: Row(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: <Widget>[
                    SizedBox(
                      width: 140,
                      child: Text(
                        label,
                        style: WaxType.caption.copyWith(
                          color: colors.textTertiary,
                        ),
                      ),
                    ),
                    Expanded(
                      child: Text(
                        value,
                        style: WaxType.body.copyWith(
                          color: colors.textSecondary,
                        ),
                      ),
                    ),
                  ],
                ),
              ),
          ],
        ),
      ),
    );
  }
}

class _Header extends ConsumerWidget {
  const _Header({required this.pid, required this.facts, required this.tracks});

  final String pid;
  final AlbumFacts facts;
  final List<ItemSummary> tracks;

  /// Names every track of the album or none: the listing is read on past
  /// the screen's page until it is whole or longer than one change may
  /// name, which the dialog then refuses rather than sending a part.
  Future<void> _toBook(BuildContext context, WidgetRef ref) async {
    final l10n = context.l10n;
    final messenger = ref.read(shellMessengerProvider);
    final List<ItemSummary> all;
    try {
      all = await ref
          .read(
            musicItemsProvider((
              dimension: MusicDimension.albums,
              segment: pid,
              domain: BrowseDomain.wholeLibrary,
              order: null,
            )).notifier,
          )
          .readThrough(atMost: kindChangeMaxItems);
    } on WaxDeckApiException catch (e) {
      messenger.problem(
        explainError(l10n, e),
        about: NotificationKind.library,
        location: WaxRoute.musicBucket(MusicDimension.albums, pid),
        channel: ShellChannel.itemKind,
        subject: pid,
        name: facts.title,
      );
      return;
    }
    messenger.withdraw(ShellChannel.itemKind, pid);
    if (!context.mounted) return;
    await confirmSetKind(
      context,
      pids: [for (final t in albumOrder(all)) t.pid],
      titles: {for (final t in all) t.pid: t.title},
      to: 'audiobook',
      // Every track of it goes to the book, its pages with them.
      pages: [
        WaxRoute.musicBucket(MusicDimension.albums, pid),
        WaxRoute.metadata(pid),
      ],
    );
  }

  /// Deletes every track of the album or none, as the kind change names
  /// them, and leaves the release once it is gone.
  Future<void> _delete(BuildContext context, WidgetRef ref) async {
    final l10n = context.l10n;
    final messenger = ref.read(shellMessengerProvider);
    final List<ItemSummary> all;
    try {
      all = await ref
          .read(
            musicItemsProvider((
              dimension: MusicDimension.albums,
              segment: pid,
              domain: BrowseDomain.wholeLibrary,
              order: null,
            )).notifier,
          )
          .readThrough(atMost: itemDeleteMaxItems);
    } on WaxDeckApiException catch (e) {
      messenger.problem(
        explainError(l10n, e),
        about: NotificationKind.library,
        location: WaxRoute.musicBucket(MusicDimension.albums, pid),
        channel: ShellChannel.itemDelete,
        subject: pid,
        name: facts.title,
      );
      return;
    }
    if (all.length > itemDeleteMaxItems) {
      messenger.problem(
        l10n.libraryDeleteAlbumTooLarge(itemDeleteMaxItems),
        about: NotificationKind.library,
        location: WaxRoute.musicBucket(MusicDimension.albums, pid),
        channel: ShellChannel.itemDelete,
        subject: pid,
        name: facts.title,
      );
      return;
    }
    messenger.withdraw(ShellChannel.itemDelete, pid);
    if (!context.mounted) return;
    await confirmDeleteItems(
      context,
      pids: [for (final t in albumOrder(all)) t.pid],
      titles: {for (final t in all) t.pid: t.title},
      // The release is gone for good with its tracks, its pages with it.
      pages: [
        WaxRoute.musicBucket(MusicDimension.albums, pid),
        WaxRoute.metadata(pid),
      ],
      release: pid,
      onDeleted: () {
        if (context.mounted) {
          context.leave(fallback: WaxRoute.musicIndex(MusicDimension.albums));
        }
      },
    );
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final album = ref.watch(albumDetailProvider(pid)).value;
    // An administrator may whatever the read says, one that failed too.
    final mayCurate = ref.watch(isAdminProvider) || (album?.mayCurate ?? false);
    void play({bool shuffle = false}) => playAlbum(
      ref,
      pid: pid,
      title: facts.title,
      tracks: tracks,
      shuffle: shuffle,
    );

    return EntityHeader(
      title: facts.title,
      subtitle: facts.artist,
      metadata: facts.caption,
      // Rides the identity read the header already makes, so the mark
      // costs no request of its own. Silent on failure, like the identity
      // block below: a caption is not worth an error.
      artworkCaption: artSourceLabelWithBorrow(context.l10n, album?.artSource),
      artwork: ref.watch(artworkStoreProvider).source(album?.artUrl),
      actions: <WaxAction>[
        WaxAction(
          label: context.l10n.musicPlay,
          glyph: WaxIcons.play,
          emphasis: WaxActionEmphasis.primary,
          onPressed: tracks.isEmpty ? null : play,
          semanticsId: SemanticsIds.entityPlay,
        ),
        WaxAction(
          label: context.l10n.musicShuffle,
          glyph: WaxIcons.shuffle,
          onPressed: tracks.isEmpty ? null : () => play(shuffle: true),
          semanticsId: SemanticsIds.entityShuffle,
        ),
      ],
      trailing: <Widget>[
        EntityStarRatingRow(
          pid: pid,
          title: facts.title,
          label: context.l10n.libraryKindAlbum,
        ),
      ],
      overflow: WaxMenuButton<String>(
        semanticsId: SemanticsIds.entityOverflow,
        items: <WaxMenuItem<String>>[
          pinMenuItem<String>(
            context,
            ref,
            pid,
            value: 'pin',
            semanticsId: SemanticsIds.entityPin,
          ),
          WaxMenuItem<String>(
            value: 'mix',
            label: context.l10n.playerInstantMix,
            glyph: WaxIcons.waveform,
            semanticsId: SemanticsIds.entityInstantMix,
          ),
          WaxMenuItem<String>(
            value: 'share',
            label: context.l10n.libraryMenuShareAlbum,
            glyph: WaxIcons.share,
            semanticsId: SemanticsIds.entityShare,
          ),
          // Only for who may save what it opens: the edit answers 403 to
          // anyone else.
          if (mayCurate)
            WaxMenuItem<String>(
              value: 'edit',
              label: context.l10n.musicAlbumEditDetails,
              glyph: WaxIcons.edit,
              semanticsId: SemanticsIds.albumEditDetails,
            ),
          // Each track is gated per item on the server, so the door is
          // the item editor's: an uploader may turn an album of their
          // own uploads into one book.
          if (tracks.isNotEmpty && mayOfferItemEdit(ref))
            WaxMenuItem<String>(
              value: 'kind',
              label: context.l10n.libraryKindAlbumToBook,
              glyph: WaxIcons.audiobooks,
              semanticsId: SemanticsIds.itemMenuKindAlbum,
            ),
          if (tracks.isNotEmpty && canDeleteItems(ref))
            WaxMenuItem<String>(
              value: 'delete',
              label: context.l10n.libraryDeleteFilesMenu,
              glyph: WaxIcons.delete,
              semanticsId: SemanticsIds.itemMenuDelete,
            ),
        ],
        // Every value named, none inferred: the last arm used to be
        // "anything else opens the editor", which would hand the
        // admin-gated door to whatever value drifts in next.
        onSelected: (choice) {
          switch (choice) {
            case 'pin':
              unawaited(togglePin(context, ref, pid, label: facts.title));
            case 'mix':
              unawaited(
                showInstantMixSheet(context, (pid: pid, title: facts.title)),
              );
            case 'share':
              unawaited(
                showShareLinkDialog(context, pid: pid, title: facts.title),
              );
            case 'edit':
              unawaited(context.push(WaxRoute.metadata(pid)));
            case 'kind':
              unawaited(_toBook(context, ref));
            case 'delete':
              unawaited(_delete(context, ref));
          }
        },
      ),
    );
  }
}

/// The tracks, numbered, with a separator where a multi-disc release
/// changes disc.
class _TrackList extends ConsumerWidget {
  const _TrackList({
    required this.tracks,
    required this.albumPid,
    required this.facts,
  });

  final List<ItemSummary> tracks;

  /// The release this list belongs to, which is what a queue built from
  /// it is playing from - not whatever the tapped row happens to carry,
  /// which on a row with no album handle would lose the entity a refill
  /// needs and caption the queue differently from the header above it.
  final String albumPid;

  /// The header's own, so a row names an artist only where the header does
  /// not. While whose album it is is not known, every row says its own.
  final AlbumFacts facts;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final colors = WaxColors.of(context);
    final sizeClass = WaxSizeClass.of(context);
    // An untagged disc is disc one, the same reading the sort uses: a
    // release with disc two tagged and disc one not is the common
    // half-tagged shape, and calling its first side "disc 0" would be a
    // number that appears nowhere on the record.
    int discOf(ItemSummary track) => track.discNumber ?? 1;
    final multiDisc = tracks.any((t) => discOf(t) > 1);
    // One batch read per window of the release that has a row built,
    // rather than one per row, so an ordinary release is a single read. A
    // pid the server holds no state for counts zero, so an unplayed
    // release simply shows nothing.
    final windows = PlayWindows.ofItems(tracks);
    return SliverList.builder(
      itemCount: tracks.length,
      itemBuilder: (context, index) {
        final track = tracks[index];
        final disc = discOf(track);
        final startsDisc =
            multiDisc && (index == 0 || discOf(tracks[index - 1]) != disc);
        final row = Padding(
          padding: EdgeInsets.symmetric(
            horizontal: sizeClass.gutter.horizontal / 2,
          ),
          child: QueueDraggable(
            drop: QueueDrop.item(track),
            child: PlayCountBuilder(
              windows: windows,
              index: index,
              pid: track.pid,
              builder: (context, plays) => MediaListRow(
                data: trackRowTile(
                  track,
                  l10n: context.l10n,
                  byAlbumArtist: facts.isByArtist(track),
                  playCount: plays,
                  playCountSemanticsId: SemanticsIds.trackPlays(index),
                  semanticsId: SemanticsIds.indexItem(index),
                ),
                leadingIndex: track.trackNumber ?? index + 1,
                onTap: () => _play(ref, index),
                // "Go to album" would open the screen the row is on, so
                // the menu keeps only what leads somewhere else. The
                // album handle is the list's own, not the row's, for the
                // reason the class doc gives: a row with no handle of its
                // own would lose the release the screen stands on.
                onMore: () => showItemMenuSheet(
                  context,
                  ref,
                  pid: track.pid,
                  title: track.title,
                  mediaType: track.mediaType,
                  artist: track.artist,
                  artistPid: track.artistPid,
                  album: facts.title,
                  albumPid: albumPid,
                  withGoToAlbum: false,
                ),
                moreSemanticsId: SemanticsIds.albumTrackMore(index),
              ),
            ),
          ),
        );
        if (!startsDisc) return row;
        return Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: <Widget>[
            Padding(
              padding: EdgeInsets.fromLTRB(
                sizeClass.gutter.horizontal / 2,
                WaxSpace.s16,
                sizeClass.gutter.horizontal / 2,
                WaxSpace.s4,
              ),
              child: Text(
                context.l10n.musicAlbumDiscHeading(disc),
                style: WaxType.overline.copyWith(color: colors.textTertiary),
              ),
            ),
            row,
          ],
        );
      },
    );
  }

  void _play(WidgetRef ref, int index) {
    ref
        .read(nowPlayingProvider.notifier)
        .play(
          tracks,
          startIndex: index,
          source: QueueSource(
            kind: QueueSourceKind.album,
            label: facts.title,
            pid: albumPid,
          ),
        );
  }
}

/// The technical line at the end of the list: what this release is, in
/// mono, where somebody looking for it will find it and nobody else has
/// to meet it.
///
/// The codec is one track's, for all of them. The year and the genres are the
/// album's own, since a first track can lack a genre the others hold.
class _ReleaseDetail extends ConsumerWidget {
  const _ReleaseDetail({required this.pid, required this.track});

  final String pid;
  final ItemSummary track;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final sizeClass = WaxSizeClass.of(context);
    final detail = ref.watch(itemDetailProvider(track.pid)).value;
    final album = ref.watch(albumDetailProvider(pid)).value;
    // Asked for rather than guarded on the codec: a release with a
    // sample rate and no codec still has something to say, and one with
    // neither answers empty and draws no chip at all.
    //
    // The codec is the only chip here the technical-details switch
    // governs. A year and a genre are what a release is about; the
    // format is what the file is, which is the distinction the switch
    // draws.
    final codec = ref.watch(technicalDetailsProvider) && detail != null
        ? codecChipLabel(context.l10n, detail)
        : '';
    final chips = <String>[
      if (codec.isNotEmpty) codec,
      if (album?.year case final year?) '$year',
      for (final genre in album?.genres ?? const <AlbumGenre>[]) genre.name,
    ];
    if (chips.isEmpty) return const SizedBox(height: WaxSpace.s32);
    return Padding(
      padding: EdgeInsets.fromLTRB(
        sizeClass.gutter.horizontal / 2,
        WaxSpace.s24,
        sizeClass.gutter.horizontal / 2,
        WaxSpace.s32,
      ),
      child: Wrap(
        spacing: WaxSpace.s8,
        runSpacing: WaxSpace.s8,
        children: <Widget>[
          for (var i = 0; i < chips.length; i++)
            CodecChip(chips[i], emphasis: i == 0),
        ],
      ),
    );
  }
}
