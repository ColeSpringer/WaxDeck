import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/artwork_providers.dart';
import '../l10n/l10n.dart';
import '../presenters/media_tiles.dart';
import '../shell/async_box_face.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import 'media_split.dart';
import 'stats_charts.dart';
import 'stats_controller.dart';
import 'top_entry_open.dart';

/// The caller's listening statistics, scoped to one medium: headline
/// totals with a range selector, the bucketed listening chart, the
/// calendar heatmap with streaks, ranked top lists, and doors into the
/// listen log and the year in review.
class StatsScreen extends ConsumerWidget {
  const StatsScreen({super.key});

  /// The client's word for a range, with the wire value as the last
  /// resort: a range a newer server offers draws as itself rather than
  /// as nothing.
  static String rangeLabel(AppLocalizations l10n, String range) =>
      switch (range) {
        'all' => l10n.statsRangeAll,
        '7d' => l10n.statsRange7d,
        '30d' => l10n.statsRange30d,
        '90d' => l10n.statsRange90d,
        '365d' => l10n.statsRange365d,
        _ => range,
      };

  static String bucketLabel(AppLocalizations l10n, String bucket) =>
      switch (bucket) {
        'day' => l10n.statsBucketDay,
        'week' => l10n.statsBucketWeek,
        'month' => l10n.statsBucketMonth,
        _ => bucket,
      };

  /// The same grouping named inside a sentence. Its own keys rather
  /// than [bucketLabel] lowercased, because `toLowerCase` is not a
  /// translation - German keeps its capitals, Turkish loses its I.
  static String bucketUnit(AppLocalizations l10n, String bucket) =>
      switch (bucket) {
        'day' => l10n.statsBucketDayInline,
        'week' => l10n.statsBucketWeekInline,
        'month' => l10n.statsBucketMonthInline,
        _ => bucket,
      };

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final sizeClass = WaxSizeClass.of(context);
    final l10n = context.l10n;
    final range = ref.watch(statsRangeProvider);
    final media = ref.watch(statsMediaProvider);

    return WaxScaffold(
      title: l10n.statsTitle,
      slivers: <Widget>[
        // The medium scopes everything beneath it, the range included,
        // so it is the first row under the title.
        SliverToBoxAdapter(
          child: FilterChipRow(
            padding: sizeClass.gutter,
            selected: media.wireName,
            chips: <WaxFilterChip>[
              for (final value in StatsMediaType.values)
                WaxFilterChip(
                  name: value.wireName,
                  label: statsMediaLabel(l10n, value),
                  semanticsId: SemanticsIds.statsMedia(value.wireName),
                ),
            ],
            onSelect: (value) => ref
                .read(statsMediaProvider.notifier)
                .select(StatsMediaType.fromWire(value) ?? StatsMediaType.music),
          ),
        ),
        const SliverToBoxAdapter(child: SizedBox(height: WaxSpace.s8)),
        SliverToBoxAdapter(
          child: FilterChipRow(
            padding: sizeClass.gutter,
            selected: range,
            chips: <WaxFilterChip>[
              for (final value in statsRanges)
                WaxFilterChip(
                  name: value,
                  label: rangeLabel(l10n, value),
                  semanticsId: SemanticsIds.statsRange(value),
                ),
            ],
            onSelect: (value) =>
                ref.read(statsRangeProvider.notifier).select(value),
          ),
        ),
        SliverPadding(
          padding: sizeClass.gutter,
          sliver: const SliverMainAxisGroup(
            slivers: <Widget>[
              SliverToBoxAdapter(child: SizedBox(height: WaxSpace.s16)),
              SliverToBoxAdapter(child: _ListeningSection()),
              SliverToBoxAdapter(child: SizedBox(height: WaxSpace.s32)),
              SliverToBoxAdapter(child: _HeatmapSection()),
              SliverToBoxAdapter(child: SizedBox(height: WaxSpace.s32)),
              SliverToBoxAdapter(child: _TopListsSection()),
              SliverToBoxAdapter(child: SizedBox(height: WaxSpace.s24)),
              SliverToBoxAdapter(child: _Doors()),
              SliverToBoxAdapter(child: SizedBox(height: WaxSpace.s32)),
            ],
          ),
        ),
      ],
    );
  }
}

/// Headline totals plus the bucketed listening chart for the selected
/// range.
class _ListeningSection extends ConsumerWidget {
  const _ListeningSection();

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final stats = ref.watch(listeningStatsProvider);
    final bucket = ref.watch(statsBucketProvider);
    return _SectionFace<MediaListening>(
      state: stats,
      skeleton: SkeletonShape.detail,
      onRetry: () => ref.invalidate(listeningStatsProvider),
      // The answer's medium, not the chip's: a switch in flight still
      // shows the last medium's numbers.
      builder: (context, value) =>
          _chart(context, ref, value.stats, bucket, value.media),
    );
  }

  Widget _chart(
    BuildContext context,
    WidgetRef ref,
    ListeningStats value,
    String bucket,
    StatsMediaType media,
  ) {
    final l10n = context.l10n;
    // Spaced in time, from the size the server bucketed by.
    final buckets = evenBuckets(value.buckets, value.bucket);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        Wrap(
          spacing: WaxSpace.s32,
          runSpacing: WaxSpace.s12,
          children: <Widget>[
            StatFigure(
              key: const Key('stats-total'),
              value: l10n.formatListenTime(value.totalMs),
              caption: l10n.statsListened,
            ),
            StatFigure(
              key: const Key('stats-sessions'),
              value: '${value.sessions}',
              caption: l10n.statsListensCaption(value.sessions),
            ),
            // The general claim, now that it is true: the client
            // counts what playing faster saved as well as what
            // trimming skipped, so the honest word is the plain one.
            StatFigure(
              key: const Key('stats-saved'),
              value: l10n.formatListenTime(value.timeSavedMs),
              caption: l10n.statsTimeSaved,
            ),
          ],
        ),
        const SizedBox(height: WaxSpace.s16),
        if (value.buckets.isEmpty)
          Padding(
            padding: const EdgeInsets.symmetric(vertical: WaxSpace.s24),
            child: EmptyState(
              // The medium is as likely the cause as the range.
              title: l10n.statsEmptyTitle(media.wireName),
              // All time leaves no longer range to suggest.
              message: value.range == statsRanges.last
                  ? l10n.statsAllTimeEmptyMessage(media.wireName)
                  : l10n.statsEmptyMessage,
              glyph: WaxIcons.stats,
            ),
          )
        else ...<Widget>[
          ListeningBarChart(
            key: const Key('stats-chart'),
            values: <int>[for (final b in buckets) b.ms],
            labels: _chartLabels(l10n, buckets),
            summary: _chartSummary(l10n, buckets, value.bucket),
          ),
          const SizedBox(height: WaxSpace.s8),
          Align(
            alignment: AlignmentDirectional.centerEnd,
            child: WaxChoice<String>(
              value: bucket,
              options: statsBuckets,
              labelFor: (value) => StatsScreen.bucketLabel(l10n, value),
              label: l10n.statsGroupBy,
              semanticsId: SemanticsIds.statsBucket,
              onChanged: (value) =>
                  ref.read(statsBucketProvider.notifier).select(value),
            ),
          ),
        ],
      ],
    );
  }

  /// First and last bucket dates only; a label on every bar would just
  /// collide.
  static Map<int, String> _chartLabels(
    AppLocalizations l10n,
    List<ListeningBucket> buckets,
  ) {
    if (buckets.isEmpty) return const <int, String>{};
    if (buckets.length == 1) {
      return <int, String>{
        0: l10n.formatMonthDayNumericOnDay(buckets.first.start),
      };
    }
    return <int, String>{
      0: l10n.formatMonthDayNumericOnDay(buckets.first.start),
      buckets.length - 1: l10n.formatMonthDayNumericOnDay(buckets.last.start),
    };
  }

  /// What the chart says out loud: the span it covers, and where the
  /// most listening landed. Not a reading of every bar, which for a
  /// year of days would be 365 numbers nobody can hold.
  static String _chartSummary(
    AppLocalizations l10n,
    List<ListeningBucket> buckets,
    String bucket,
  ) {
    if (buckets.isEmpty) return l10n.statsChartEmptySummary;
    var peak = buckets.first;
    for (final b in buckets) {
      if (b.ms > peak.ms) peak = b;
    }
    return l10n.statsChartSummary(
      StatsScreen.bucketUnit(l10n, bucket),
      buckets.length,
      l10n.formatMonthDayNumericOnDay(buckets.first.start),
      l10n.formatMonthDayNumericOnDay(buckets.last.start),
      l10n.formatListenTime(peak.ms),
      l10n.formatMonthDayNumericOnDay(peak.start),
    );
  }
}

class _HeatmapSection extends ConsumerWidget {
  const _HeatmapSection();

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final heatmap = ref.watch(listeningHeatmapProvider);
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    return _SectionFace<ListeningHeatmap>(
      state: heatmap,
      skeleton: SkeletonShape.detail,
      onRetry: () => ref.invalidate(listeningHeatmapProvider),
      builder: (context, value) => Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: <Widget>[
          SectionHeader(
            title: l10n.statsHeatmapTitle,
            overline: l10n.statsHeatmapOverline,
          ),
          const SizedBox(height: WaxSpace.s12),
          YearHeatmap(
            key: const Key('stats-heatmap'),
            heatmap: value,
            summary: _summary(l10n, value),
          ),
          const SizedBox(height: WaxSpace.s8),
          Text(
            l10n.statsStreaks(value.currentStreakDays, value.longestStreakDays),
            key: const Key('stats-streaks'),
            style: WaxType.caption.copyWith(color: colors.textSecondary),
          ),
        ],
      ),
    );
  }

  static String _summary(AppLocalizations l10n, ListeningHeatmap heatmap) {
    final days = heatmap.days.where((day) => day.ms > 0).length;
    return l10n.statsHeatmapSummary(
      heatmap.year,
      days,
      heatmap.currentStreakDays,
      heatmap.longestStreakDays,
    );
  }
}

class _TopListsSection extends ConsumerWidget {
  const _TopListsSection();

  static String kindLabel(AppLocalizations l10n, String kind) => switch (kind) {
    'artists' => l10n.statsKindArtists,
    'albums' => l10n.statsKindAlbums,
    'tracks' => l10n.statsKindTracks,
    'genres' => l10n.statsKindGenres,
    'shows' => l10n.statsKindShows,
    'episodes' => l10n.statsKindEpisodes,
    'books' => l10n.statsKindBooks,
    'authors' => l10n.statsKindAuthors,
    'stations' => l10n.statsKindStations,
    _ => kind,
  };

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final kinds = topListKindsFor(ref.watch(statsMediaProvider));
    final kind = ref.watch(topKindProvider);
    final top = ref.watch(topListProvider);
    final l10n = context.l10n;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        SectionHeader(
          title: l10n.statsTopTitle,
          overline: l10n.statsTopOverline,
        ),
        const SizedBox(height: WaxSpace.s8),
        FilterChipRow(
          padding: EdgeInsets.zero,
          selected: kind,
          chips: <WaxFilterChip>[
            for (final value in kinds)
              WaxFilterChip(
                name: value,
                label: kindLabel(l10n, value),
                semanticsId: SemanticsIds.top(value),
              ),
          ],
          onSelect: (value) => ref.read(topKindProvider.notifier).select(value),
        ),
        const SizedBox(height: WaxSpace.s8),
        _SectionFace<TopList>(
          state: top,
          skeleton: SkeletonShape.list,
          onRetry: () => ref.invalidate(topListProvider),
          builder: (context, value) => value.entries.isEmpty
              ? EmptyState(
                  title: l10n.statsTopEmptyTitle,
                  glyph: WaxIcons.stats,
                )
              : Column(
                  children: <Widget>[
                    for (var i = 0; i < value.entries.length; i++)
                      TopEntryRow(
                        index: i,
                        entry: value.entries[i],
                        kind: value.kind,
                      ),
                  ],
                ),
        ),
      ],
    );
  }
}

/// One ranked top-list row: rank, artwork, name, listens, and time; a
/// tap opens what it names.
class TopEntryRow extends ConsumerWidget {
  const TopEntryRow({
    super.key,
    required this.index,
    required this.entry,
    required this.kind,
    this.semanticsId,
  });

  final int index;
  final TopEntry entry;
  final String kind;

  /// The row's identifier; the stats page's own by its rank when absent.
  final String? semanticsId;

  @override
  Widget build(BuildContext context, WidgetRef ref) => MediaListRow(
    data: topEntryTile(
      entry,
      kind,
      l10n: context.l10n,
      store: ref.watch(artworkStoreProvider),
      semanticsId: semanticsId ?? SemanticsIds.topEntry(index),
    ),
    rank: index + 1,
    onTap: canOpenTopEntry(entry, kind)
        ? () => openTopEntry(context, ref, entry, kind)
        : null,
  );
}

/// The two surfaces stats is a door to.
class _Doors extends StatelessWidget {
  const _Doors();

  @override
  Widget build(BuildContext context) => Column(
    crossAxisAlignment: CrossAxisAlignment.stretch,
    children: <Widget>[
      WaxOptionRow(
        glyph: WaxIcons.recent,
        title: context.l10n.statsDoorListenLog,
        subtitle: context.l10n.statsDoorListenLogSubtitle,
        semanticsId: SemanticsIds.openListenLog,
        onTap: () => context.go(WaxRoute.listenLog),
      ),
      WaxOptionRow(
        glyph: WaxIcons.stats,
        title: context.l10n.statsDoorYearInReview,
        subtitle: context.l10n.statsDoorYearInReviewSubtitle,
        semanticsId: SemanticsIds.openYearInReview,
        onTap: () => context.go(WaxRoute.yearInReview),
      ),
    ],
  );
}

/// One section drawn from the last value it held, whatever the load
/// state, with the next one crossfading in when it lands.
///
/// Changing the range rebuilds the provider, and Riverpod hands that
/// rebuild an `AsyncLoading` still carrying the previous value - a
/// runtime type no `case AsyncData` matches, so a switch over the state
/// alone drops every section to a skeleton and reflows the page twice
/// per change. `search_screen.dart` writes this trap up at its directory
/// results; `review_screen.dart` answers it the way this does, by
/// reading `.value` first. A failure still displaces the numbers - the
/// chip was pressed and something has to say it did not take - but a
/// load in flight does not.
///
/// `hasError` rather than `case AsyncError` for the same reason the
/// directory results give: Riverpod retries a failed fetch on its own,
/// and a retry in flight is an `AsyncLoading` still carrying the failure
/// it is retrying.
class _SectionFace<T> extends StatelessWidget {
  const _SectionFace({
    required this.state,
    required this.skeleton,
    required this.onRetry,
    required this.builder,
  });

  final AsyncValue<T> state;
  final SkeletonShape skeleton;
  final VoidCallback onRetry;
  final Widget Function(BuildContext context, T value) builder;

  @override
  Widget build(BuildContext context) {
    final value = state.value;
    final Widget face;
    if (state case AsyncValue<T>(hasError: true)) {
      // A retry keeps this face rather than flashing the skeleton, so the
      // control has to be what says the press took. Riverpod's own retry
      // lands here too, which is right: the button cannot be pressed into
      // a fetch that is already running.
      face = AsyncFailureCard.from(
        state,
        key: const ValueKey<String>('failed'),
        title: context.l10n.statsLoadError,
        onRetry: onRetry,
      );
    } else if (value != null) {
      // Keyed on the value's identity: a fetch that lands is a new
      // object, which is what tells the switcher to cross rather than
      // to update the numbers in place.
      face = KeyedSubtree(
        key: ObjectKey(value),
        child: builder(context, value),
      );
    } else {
      face = SkeletonShapes(
        key: const ValueKey<String>('loading'),
        shape: skeleton,
      );
    }
    return AnimatedSwitcher(
      duration: WaxMotion.of(context).standard,
      switchInCurve: WaxMotion.easeOut,
      switchOutCurve: WaxMotion.easeOut,
      layoutBuilder: _newestSizes,
      child: face,
    );
  }

  /// The arriving face sizes the section; the leaving one fades out
  /// pinned to the top at its own height. The default builder sizes to
  /// the taller of the two, which would hold a section open for the
  /// length of the fade every time the numbers shortened.
  static Widget _newestSizes(Widget? current, List<Widget> previous) => Stack(
    alignment: AlignmentDirectional.topStart,
    children: <Widget>[
      // The leaving face is excluded from semantics for the length of
      // the fade. `FadeTransition` drops a subtree only at exactly zero
      // opacity, so without this every identified control in the section
      // exists twice while it crosses - two "Group by" controls to a
      // screen reader, and two matches to a spec locating one.
      for (final child in previous)
        Positioned(
          top: 0,
          left: 0,
          right: 0,
          child: ExcludeSemantics(child: child),
        ),
      ?current,
    ],
  );
}
