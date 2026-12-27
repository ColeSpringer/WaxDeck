import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/artwork_providers.dart';
import '../discovery/discovery_actions.dart';
import '../l10n/l10n.dart';
import '../music/genre_open.dart';
import '../music/music_controllers.dart';
import '../notifications/notifications_controller.dart';
import '../player/now_playing_controller.dart';
import '../presenters/media_tiles.dart';
import '../providers.dart';
import '../queue/queue_state.dart';
import '../shell/asked_from.dart';
import '../shell/navigation_history.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'home_shelves.dart';
import 'item_shelf.dart';

/// The "Made for you" shelf: one card per mix seed the caller's own
/// listening suggests. Shared by home and the music hub - the cards are
/// music by construction (top genres and top artists are music stats),
/// so the hub mounts the same shelf rather than growing a scoped twin.
class MixShelf extends ConsumerWidget {
  const MixShelf({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final state = ref.watch(mixCardsProvider);
    if (!state.hasValue) {
      // The same rule ItemShelf follows: loading shows the shelf's
      // ghost after the shared delay rather than collapsing. A failed
      // read hides, though - mixes are an extra, and a listener with no
      // history is indistinguishable from one on purpose.
      if (state.hasError) {
        return const SliverToBoxAdapter(child: SizedBox.shrink());
      }
      return SliverToBoxAdapter(
        child: DelayedShelfSkeleton(title: l10n.homeMixesTitle),
      );
    }
    final cards = state.value ?? const <MixCard>[];
    if (cards.isEmpty) {
      return const SliverToBoxAdapter(child: SizedBox.shrink());
    }
    final store = ref.watch(artworkStoreProvider);
    final tiles = <MediaTileData>[
      for (var i = 0; i < cards.length; i++)
        mixCardTile(
          cards[i],
          l10n: l10n,
          store: store,
          semanticsId: SemanticsIds.homeMix(i),
        ),
    ];
    return SliverToBoxAdapter(
      child: Semantics(
        // A region rather than a node that swallows its subtree; see
        // `ItemShelf` for why.
        container: true,
        explicitChildNodes: true,
        identifier: SemanticsIds.shelf('mixes'),
        child: Padding(
          padding: const EdgeInsets.only(bottom: WaxSpace.s24),
          child: ShelfRow(
            title: l10n.homeMixesTitle,
            items: tiles,
            onTapItem: (tile) {
              final at = tiles.indexOf(tile);
              if (at < 0) return;
              unawaited(playMixCard(context, ref, cards[at]));
            },
            onMoreItem: (tile) {
              final at = tiles.indexOf(tile);
              if (at < 0) return;
              unawaited(showMixMenuSheet(context, ref, cards[at]));
            },
            moreSemanticsIdAt: SemanticsIds.homeMixMore,
          ),
        ),
      ),
    );
  }
}

/// Mints a mix from a card's seed and plays it.
///
/// The same landing the instant-mix sheet uses: the track list is pushed
/// so the running order is on screen, and playback starts in the dock.
/// The mix's own `basis` rides the list, which is what tells the truth
/// about whether this was sonic or metadata - no copy here may imply
/// otherwise.
Future<void> playMixCard(
  BuildContext context,
  WidgetRef ref,
  MixCard card, {
  bool shuffle = false,
}) async {
  final router = GoRouter.of(context);
  final from = pageOnTop(router);
  final asked = AskedFrom.of(context);
  final l10n = context.l10n;
  final title = card.titleOf(l10n);
  final subject = card.seedPid ?? 'mix:${card.genre ?? card.name}';
  final playback = ref.read(nowPlayingProvider.notifier);
  try {
    final mix = await ref
        .read(repositoryProvider)
        .createInstantMix(
          seedPid: card.seedPid,
          genre: card.genre,
          adventurousness: ref.read(mixAdventurousnessProvider),
          size: instantMixSize,
        );
    if (mix.items.isEmpty) {
      asked.failed(
        l10n.homeMixEmpty(title),
        about: NotificationKind.library,
        location: WaxRoute.home,
        channel: ShellChannel.mixes,
        subject: subject,
      );
      return;
    }
    // A mix takes a moment to build, and the tap that asked for it is a
    // play command: it is honoured whether or not the card is still on
    // screen, and the deck bar is where it shows up. What is conditional
    // is the navigation - the router outlives this widget, so pushing
    // unguarded would slam a track list over whichever destination the
    // visitor walked to meanwhile, or a sheet they opened: there the list
    // is offered instead.
    playback.play(
      mix.items,
      shuffle: shuffle,
      // A stored name or none at all, never the card's sentence: the
      // label is stored with the queue and outlives the language it was
      // built in, and a seeded mix has no name to store.
      source: QueueSource(kind: QueueSourceKind.mix, label: card.queueLabel),
    );
    final list = TrackListArgs(
      title: title,
      sourceLabel: card.queueLabel,
      basis: mix.basis,
      items: mix.items,
      idPrefix: 'mix',
    );
    void open() =>
        unawaited(router.pushInShell<void>(WaxRoute.tracks, extra: list));
    if (await stillShowing(router, from)) {
      asked.settled(ShellChannel.mixes, subject);
      open();
    } else {
      asked.messenger.report(
        l10n.homeMixReady(title),
        about: NotificationKind.library,
        open: open,
        channel: ShellChannel.mixes,
        subject: subject,
      );
    }
  } on WaxDeckApiException catch (e) {
    asked.failed(
      explainError(l10n, e),
      about: NotificationKind.library,
      location: WaxRoute.home,
      channel: ShellChannel.mixes,
      subject: subject,
      name: title,
    );
  }
}

enum _MixChoice { play, shuffle, basis }

/// A mix card's sheet: play or shuffle the mix, or open what it is drawn
/// from.
Future<void> showMixMenuSheet(
  BuildContext context,
  WidgetRef ref,
  MixCard card,
) async {
  final l10n = context.l10n;
  final artist = card.seedPid != null;
  final choice = await showWaxOptionSheet<_MixChoice>(
    context,
    builder: (sheetContext) {
      void choose(_MixChoice choice) => Navigator.of(sheetContext).pop(choice);

      return Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          WaxOptionRow(
            title: l10n.homeMixPlay,
            glyph: WaxIcons.play,
            onTap: () => choose(_MixChoice.play),
          ),
          WaxOptionRow(
            title: l10n.homeMixShuffle,
            glyph: WaxIcons.shuffle,
            onTap: () => choose(_MixChoice.shuffle),
          ),
          WaxOptionRow(
            title: artist ? l10n.libraryMenuGoToArtist : l10n.homeMixGoToGenre,
            subtitle: card.name,
            glyph: artist ? WaxIcons.artists : WaxIcons.filter,
            onTap: () => choose(_MixChoice.basis),
          ),
        ],
      );
    },
  );
  if (choice == null || !context.mounted) return;
  switch (choice) {
    case _MixChoice.play:
      await playMixCard(context, ref, card);
    case _MixChoice.shuffle:
      await playMixCard(context, ref, card, shuffle: true);
    case _MixChoice.basis:
      await _openBasis(context, ref, card);
  }
}

/// A bucket is pushed, as home's pinned cards are: it is declared under
/// the music hub, so `go` would throw home away.
Future<void> _openBasis(
  BuildContext context,
  WidgetRef ref,
  MixCard card,
) async {
  final router = GoRouter.of(context);
  if (card.seedPid case final seed?) {
    unawaited(router.push(WaxRoute.musicBucket(MusicDimension.artists, seed)));
    return;
  }
  await openGenreByLabel(
    context,
    ref,
    card.genre ?? card.name,
    channel: ShellChannel.mixes,
  );
}
