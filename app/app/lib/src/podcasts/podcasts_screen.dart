import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/artwork_providers.dart';
import '../diagnostics/defect_log.dart';
import '../home/item_shelf.dart' show FailedShelf;
import '../l10n/l10n.dart';
import '../library/item_menu.dart';
import '../library/list_order.dart';
import '../notifications/notifications_controller.dart';
import '../presenters/media_tiles.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/async_sliver_face.dart';
import '../settings/client_prefs.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/server_health.dart';
import '../shell/shell_messages.dart';
import '../shell/tab_root_actions.dart';
import '../sync/streamed_play_states.dart';
import '../uploads/file_picker_port.dart';
import 'add_podcast.dart';
import 'episode_actions.dart';
import 'episode_row.dart';
import 'podcast_shelves.dart';
import 'podcasts_controller.dart';
import 'show_actions.dart';

/// The podcast domain's front door: what is half-listened-to, what is
/// new, and every show being followed.
class PodcastsScreen extends ConsumerWidget {
  const PodcastsScreen({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final subscriptions = ref.watch(subscriptionsProvider);
    final order = ref.watch(listOrderProvider(OrderedList.podcasts));
    // A server whose podcasts are off refuses every subscribe, so none of
    // the doors to one is offered.
    final podcastsOn = ref.watch(podcastsOnProvider);
    final l10n = context.l10n;

    return WaxScaffold(
      title: l10n.podcastsTitle,
      actions: <Widget>[
        if (podcastsOn)
          WaxIconButton(
            glyph: WaxIcons.add,
            label: l10n.podcastAddSubscription,
            semanticsId: SemanticsIds.podcastAdd,
            onPressed: () => showDialog<void>(
              context: context,
              builder: (_) => const SubscribeDialog(),
            ),
          ),
        const _HubOverflow(),
        ...tabRootActions,
      ],
      slivers: <Widget>[
        const SliverToBoxAdapter(child: _UpNextShelf()),
        AsyncSliverFace<List<Subscription>>(
          state: ref.watch(listOrdersKnownProvider)
              ? subscriptions
              : const AsyncLoading<List<Subscription>>(),
          skeleton: SkeletonShape.grid,
          errorTitle: l10n.podcastsLoadError,
          onRetry: () => ref.invalidate(subscriptionsProvider),
          isEmpty: (value) => value.isEmpty,
          empty: (context, _) => SliverFillRemaining(
            hasScrollBody: false,
            child: EmptyState(
              title: l10n.podcastsEmptyTitle,
              glyph: WaxIcons.podcasts,
              actionLabel: podcastsOn ? l10n.podcastsEmptyAction : null,
              onAction: podcastsOn
                  ? () => showDialog<void>(
                      context: context,
                      builder: (_) => const SubscribeDialog(),
                    )
                  : null,
            ),
          ),
          builder: (context, value) =>
              _Subscriptions(subscriptions: sortSubscriptions(value, order)),
        ),
        const SliverToBoxAdapter(child: _LatestEpisodes()),
      ],
    );
  }
}

/// The OPML doors. In an overflow rather than on the bar: they are the
/// things a listener reaches for twice a year, and the bar's room belongs to
/// adding a show and to search.
class _HubOverflow extends ConsumerWidget {
  const _HubOverflow();

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final picker = ref.watch(filePickerProvider);
    final podcastsOn = ref.watch(podcastsOnProvider);
    final l10n = context.l10n;
    return WaxMenuButton<String>(
      glyph: WaxIcons.more,
      label: l10n.podcastMore,
      semanticsId: SemanticsIds.podcastOverflow,
      items: <WaxMenuItem<String>>[
        WaxMenuItem<String>(
          value: 'export',
          label: l10n.podcastOpmlExport,
          semanticsId: SemanticsIds.podcastOpmlExport,
        ),
        // Hidden without a picker, the contract every pick affordance in
        // this app follows: a platform with no file dialog would
        // otherwise offer an import that cannot open one. Nor on a server
        // with podcasts off, which refuses every subscribe it would make.
        if (picker != null && podcastsOn)
          WaxMenuItem<String>(
            value: 'import',
            label: l10n.podcastOpmlImport,
            semanticsId: SemanticsIds.podcastOpmlImport,
          ),
      ],
      onSelected: (choice) {
        switch (choice) {
          case 'export':
            unawaited(_exportOpml(context, ref));
          case 'import':
            unawaited(_importOpml(context, ref));
        }
      },
    );
  }

  /// Fetches the OPML and offers it for copying.
  ///
  /// The same answer the playlist export gives, for the same reason: the
  /// web build has no file-save surface, and an OPML document on the
  /// clipboard pastes into every other podcast client's import box.
  static Future<void> _exportOpml(BuildContext context, WidgetRef ref) async {
    final messenger = ref.read(shellMessengerProvider);
    final l10n = context.l10n;
    final String opml;
    try {
      opml = await ref.read(repositoryProvider).exportOpml();
      messenger.withdraw(_opml, 'export');
    } on WaxDeckApiException catch (e) {
      messenger.problem(
        explainError(l10n, e),
        about: NotificationKind.podcasts,
        channel: _opml,
        subject: 'export',
        name: l10n.podcastOpmlExport,
      );
      return;
    }
    if (!context.mounted) return;
    await showDocumentDialog(
      context,
      title: l10n.podcastOpmlExport,
      document: opml,
      documentKey: const Key('opml-export-content'),
      closeLabel: l10n.commonClose,
      copyLabel: l10n.podcastOpmlCopy,
      onCopied: () => messenger.answer(l10n.podcastOpmlCopied, channel: _opml),
    );
  }

  static const _opmlExtensions = {'opml', 'xml'};

  static const _opml = ShellChannel.opml;

  /// Why one feed of an import did not land: this client's sentence for
  /// a host's failure, else the server's, which names what was wrong
  /// with the address.
  static String _whyNotAdded(AppLocalizations l10n, OpmlImportOutcome o) =>
      explainFeedReason(l10n, o.reason) ?? o.error ?? l10n.errorUnexpected;

  static Future<void> _importOpml(BuildContext context, WidgetRef ref) async {
    final picker = ref.read(filePickerProvider);
    if (picker == null) return;
    final asked = AskedFrom.of(context);
    // Read before the file is, as the hub can be left while it is.
    final subscriptions = ref.read(subscriptionsProvider.notifier);
    final l10n = context.l10n;
    final defects = ref.read(defectLogProvider.notifier);
    void notRead(String text) => asked.failed(
      text,
      about: NotificationKind.podcasts,
      channel: _opml,
      subject: 'import',
      name: l10n.podcastOpmlImport,
    );
    try {
      final file = await picker.pickFile(
        extensions: _opmlExtensions,
        label: l10n.podcastOpmlPickerLabel,
        anyLabel: l10n.uploadsFileTypeAny,
      );
      final openRead = file?.openRead;
      if (file == null || openRead == null) return;
      final bytes = BytesBuilder(copy: false);
      await for (final chunk in openRead()) {
        bytes.add(chunk);
      }
      final outcomes = await subscriptions.importOpml(
        utf8.decode(bytes.takeBytes(), allowMalformed: true),
      );
      if (outcomes.isEmpty) {
        notRead(l10n.podcastOpmlNoFeeds);
        return;
      }
      asked.settled(_opml, 'import');
      final notAdded = <OpmlImportOutcome>[];
      for (final outcome in outcomes) {
        if (outcome.failed) {
          notAdded.add(outcome);
        } else {
          settleFollowed(asked, outcome.feedUrl, outcome.pid);
        }
      }
      if (notAdded.isEmpty) {
        asked.say(
          l10n.podcastOpmlImported,
          about: NotificationKind.podcasts,
          channel: _opml,
        );
        return;
      }
      // One reason is said only when it is every failure's: a list that
      // failed for several would otherwise read as all failing for one.
      final reasons = {for (final o in notAdded) _whyNotAdded(l10n, o)};
      // The address too, which is what adding one by hand takes.
      String feedOf(OpmlImportOutcome o) => switch (o.title) {
        final title? => l10n.bellNameOf(title, o.feedUrl),
        null => o.feedUrl,
      };
      asked.failed(
        reasons.length == 1
            ? l10n.podcastOpmlNotAdded(notAdded.length, reasons.single)
            : l10n.podcastOpmlNotAddedMixed(notAdded.length),
        about: NotificationKind.podcasts,
        channel: _opml,
        // By its feed, so each one followed later takes itself out.
        subject: notAdded.first.feedUrl,
        alsoSubjects: <String>[for (final o in notAdded.skip(1)) o.feedUrl],
        names: <String, String>{
          for (final o in notAdded)
            o.feedUrl: reasons.length == 1
                ? feedOf(o)
                : l10n.bellNameOf(feedOf(o), _whyNotAdded(l10n, o)),
        },
      );
    } on WaxDeckApiException catch (e) {
      // What was pasted in is what was refused, so the server's words.
      notRead(explainRefusal(l10n, e));
    } on Exception catch (e, stack) {
      defects.record(source: 'opml', error: e, stack: stack);
      notRead(l10n.podcastFileUnreadable);
    }
  }
}

/// What the caller started and has not finished. Hidden when there is
/// nothing half-heard, so the hub leads with shows on a fresh account.
class _UpNextShelf extends ConsumerWidget {
  const _UpNextShelf();

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final read = ref.watch(upNextEpisodesProvider);
    if (!read.hasValue && read.hasError) {
      return FailedShelf(
        shelf: 'podcasts-up-next',
        title: context.l10n.podcastUpNextTitle,
        onRetry: () => ref.invalidate(upNextEpisodesProvider),
      );
    }
    // A position the stream reported after the shelf was read: a
    // checkpoint moves the ring without the shelf being read again. This
    // shelf's own episodes only, since the reports are replaced whole on
    // every report, for any item.
    final rows = <ShelfEpisode>[
      for (final row in read.value ?? const <ShelfEpisode>[])
        ShelfEpisode(
          episode: row.episode,
          progress: newerProgress(
            row.progress,
            ref.watch(
              streamedPlayStatesProvider.select((all) => all[row.episode.pid]),
            ),
          ),
        ),
    ];
    if (rows.isEmpty) return const SizedBox.shrink();
    final store = ref.watch(artworkStoreProvider);
    final l10n = context.l10n;
    final tiles = <MediaTileData>[
      for (final row in rows)
        episodeContinueTile(
          row,
          l10n: l10n,
          store: store,
          // Its own handle, not the row identifier the Latest list and
          // the show's own list use. The same episode can be drawn by
          // more than one shelf on this screen, and one handle on two
          // controls makes a click a strict-mode violation rather than
          // a tap. (Unplayed and in-progress themselves are disjoint
          // now - unplayed means never started - but Latest still
          // overlaps both.)
          semanticsId: SemanticsIds.episodeContinue(row.episode.pid),
        ),
    ];
    return Padding(
      padding: const EdgeInsets.only(top: WaxSpace.s8, bottom: WaxSpace.s16),
      child: ShelfRow(
        title: l10n.podcastUpNextTitle,
        items: tiles,
        // By position, not by title: two shows can publish an episode
        // under one name, and a tile carries no value equality, so this
        // is identity.
        onTapItem: (tile) {
          final at = tiles.indexOf(tile);
          if (at < 0) return;
          _resume(context, ref, rows[at]);
        },
        onMoreItem: (tile) {
          final at = tiles.indexOf(tile);
          if (at < 0) return;
          unawaited(
            showItemMenuForSummary(
              context,
              ref,
              rows[at].episode,
              withOpen: true,
            ),
          );
        },
      ),
    );
  }

  /// Resumes where the listener stopped, through the same verb every
  /// other surface plays an episode with, so an episode whose feed
  /// stopped naming audio between then and now says so rather than
  /// failing inside the player.
  static void _resume(BuildContext context, WidgetRef ref, ShelfEpisode row) {
    unawaited(
      EpisodeActions(
        ref: ref,
        showPid: row.episode.showPid,
      ).play(context, row.episode, positionMs: row.progress.positionMs),
    );
  }
}

/// The shows being followed, grouped by folder when any subscription
/// declares one.
class _Subscriptions extends ConsumerWidget {
  const _Subscriptions({required this.subscriptions});

  final List<Subscription> subscriptions;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final sizeClass = WaxSizeClass.of(context);
    final groups = groupByFolder(subscriptions);
    final folders = groups.keys.where((name) => name.isNotEmpty).toList()
      ..sort((a, b) => foldForSearch(a).compareTo(foldForSearch(b)));
    final loose = groups[''] ?? const <Subscription>[];

    return SliverMainAxisGroup(
      slivers: <Widget>[
        SliverToBoxAdapter(
          child: ListHeaderRow(
            padding: sizeClass.gutter.copyWith(bottom: WaxSpace.s8),
            leading: Text(
              context.l10n.podcastsCount(subscriptions.length),
              style: WaxType.caption.copyWith(
                color: WaxColors.of(context).textTertiary,
              ),
            ),
            sort: const ListOrderChoice(OrderedList.podcasts),
          ),
        ),
        // No folders: one grid, and no section header over it either. The
        // screen's own title already says what these are.
        if (folders.isEmpty)
          SliverPadding(
            padding: sizeClass.gutter,
            sliver: _ShowGrid(subscriptions: loose),
          )
        else
          SliverList.list(
            children: <Widget>[
              for (final folder in folders)
                _FolderGroup(name: folder, subscriptions: groups[folder]!),
              if (loose.isNotEmpty)
                _FolderGroup(name: '', subscriptions: loose, expandable: false),
            ],
          ),
      ],
    );
  }
}

/// One folder of shows, collapsible.
class _FolderGroup extends StatefulWidget {
  const _FolderGroup({
    required this.name,
    required this.subscriptions,
    this.expandable = true,
  });

  final String name;
  final List<Subscription> subscriptions;
  final bool expandable;

  @override
  State<_FolderGroup> createState() => _FolderGroupState();
}

class _FolderGroupState extends State<_FolderGroup> {
  var _open = true;

  @override
  Widget build(BuildContext context) {
    final sizeClass = WaxSizeClass.of(context);
    final count = widget.subscriptions.length;
    return Padding(
      padding: sizeClass.gutter,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: <Widget>[
          if (widget.expandable)
            WaxInkTappable(
              semanticsId: SemanticsIds.podcastFolder(widget.name),
              label: context.l10n.podcastFolderSpoken(widget.name, count),
              expanded: _open,
              onPressed: () => setState(() => _open = !_open),
              child: Padding(
                padding: const EdgeInsets.symmetric(vertical: WaxSpace.s8),
                child: Row(
                  children: <Widget>[
                    WaxIcon(
                      _open ? WaxIcons.collapse : WaxIcons.forward,
                      size: 16,
                      color: WaxColors.of(context).textSecondary,
                    ),
                    const SizedBox(width: WaxSpace.s8),
                    Expanded(
                      child: Text(
                        widget.name,
                        style: WaxType.headline.copyWith(
                          color: WaxColors.of(context).textPrimary,
                        ),
                      ),
                    ),
                    Text(
                      '$count',
                      style: WaxType.monoData.copyWith(
                        color: WaxColors.of(context).textTertiary,
                      ),
                    ),
                  ],
                ),
              ),
            )
          else
            SectionHeader(title: context.l10n.podcastOtherShows),
          if (_open || !widget.expandable)
            _ShowGridBox(subscriptions: widget.subscriptions),
        ],
      ),
    );
  }
}

/// The widest a show tile is allowed to be.
const double kShowTileExtent = 180;

class _ShowGrid extends ConsumerWidget {
  const _ShowGrid({required this.subscriptions});

  final List<Subscription> subscriptions;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    return SliverLayoutBuilder(
      builder: (context, constraints) {
        final grid = MediaCard.gridFor(
          constraints.crossAxisExtent,
          extent: kShowTileExtent * ref.watch(gridScaleProvider),
        );
        return SliverGrid.builder(
          gridDelegate: SliverGridDelegateWithFixedCrossAxisCount(
            crossAxisCount: grid.columns,
            mainAxisSpacing: WaxShellMetrics.gridGap,
            crossAxisSpacing: WaxShellMetrics.gridGap,
            mainAxisExtent: MediaCard.heightFor(context, width: grid.width),
          ),
          itemCount: subscriptions.length,
          findChildIndexCallback: indexByKey(subscriptions, _showKey),
          itemBuilder: (context, index) => _ShowTile(
            key: _showKey(subscriptions[index]),
            subscription: subscriptions[index],
            width: grid.width,
          ),
        );
      },
    );
  }
}

/// The same grid inside a box, for the folder groups, which are list
/// children rather than slivers.
class _ShowGridBox extends ConsumerWidget {
  const _ShowGridBox({required this.subscriptions});

  final List<Subscription> subscriptions;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    return LayoutBuilder(
      builder: (context, constraints) {
        final grid = MediaCard.gridFor(
          constraints.maxWidth,
          extent: kShowTileExtent * ref.watch(gridScaleProvider),
        );
        return GridView.builder(
          shrinkWrap: true,
          // Inside the page's own scroll view: a folder holds a handful
          // of shows, so building them all costs less than a nested
          // scroller that eats the drag.
          physics: const NeverScrollableScrollPhysics(),
          padding: const EdgeInsets.only(bottom: WaxSpace.s16),
          gridDelegate: SliverGridDelegateWithFixedCrossAxisCount(
            crossAxisCount: grid.columns,
            mainAxisSpacing: WaxShellMetrics.gridGap,
            crossAxisSpacing: WaxShellMetrics.gridGap,
            mainAxisExtent: MediaCard.heightFor(context, width: grid.width),
          ),
          itemCount: subscriptions.length,
          findChildIndexCallback: indexByKey(subscriptions, _showKey),
          itemBuilder: (context, index) => _ShowTile(
            key: _showKey(subscriptions[index]),
            subscription: subscriptions[index],
            width: grid.width,
          ),
        );
      },
    );
  }
}

/// A tile's key, so the tile moves with its show (see [indexByKey]).
Key _showKey(Subscription subscription) =>
    ValueKey(SemanticsIds.podcast(subscription.show.pid));

class _ShowTile extends ConsumerWidget {
  const _ShowTile({super.key, required this.subscription, required this.width});

  final Subscription subscription;

  /// The cell's own width, so the artwork the card draws and the height
  /// the grid reserved for it are the same measurement.
  final double width;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final show = subscription.show;
    return MediaCard(
      data: showTile(
        subscription,
        l10n: context.l10n,
        store: ref.watch(artworkStoreProvider),
        semanticsId: SemanticsIds.podcast(show.pid),
      ),
      width: width,
      // A show is declared under this hub, so it is where it says it is
      // and the address bar follows.
      onTap: () => context.go(WaxRoute.show(show.pid)),
      onPlay: () => unawaited(playShowLatest(context, ref, show)),
      playLabel: context.l10n.podcastPlayLatest(show.title),
      onMore: () =>
          unawaited(showShowMenuSheet(context, ref, show, subscribed: true)),
      moreSemanticsId: SemanticsIds.showMore(show.pid),
    );
  }
}

/// The newest episodes across every show being followed.
class _LatestEpisodes extends ConsumerWidget {
  const _LatestEpisodes();

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final read = ref.watch(latestEpisodesProvider);
    if (!read.hasValue && read.hasError) {
      return FailedShelf(
        shelf: 'podcasts-latest',
        title: context.l10n.podcastLatestTitle,
        onRetry: () => ref.invalidate(latestEpisodesProvider),
      );
    }
    final latest = read.value ?? const <ShelfEpisode>[];
    if (latest.isEmpty) return const SizedBox(height: WaxSpace.s32);
    final sizeClass = WaxSizeClass.of(context);
    final store = ref.watch(artworkStoreProvider);
    final l10n = context.l10n;
    return Padding(
      padding: sizeClass.gutter,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: <Widget>[
          const SizedBox(height: WaxSpace.s16),
          SectionHeader(title: l10n.podcastLatestTitle),
          for (final row in latest)
            EpisodeRow(
              key: episodeRowKey(row.episode),
              episode: row.episode,
              subtitle: row.showTitle ?? '',
              artwork: store.source(row.episode.artUrl),
            ),
          const SizedBox(height: WaxSpace.s32),
        ],
      ),
    );
  }
}
