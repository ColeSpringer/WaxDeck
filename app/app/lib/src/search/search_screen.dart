import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../home/pin_action.dart';
import '../l10n/l10n.dart';
import '../library/item_menu.dart';
import '../notifications/notifications_controller.dart';
import '../player/play_progress.dart';
import '../podcasts/add_podcast.dart';
import '../presenters/media_tiles.dart';
import '../radio/add_station.dart';
import '../radio/radio_screen.dart';
import '../shell/adaptive_shell.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/in_flight.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/server_health.dart';
import '../shell/shell_messages.dart';
import 'search_controller.dart';
import 'search_open.dart';

/// One search over everything the caller can see.
///
/// The query is in the URL, so a result set is a link and a reload lands
/// back on it; the field, the chips, and the groups are all views of the
/// one query this screen owns.
class SearchScreen extends ConsumerStatefulWidget {
  const SearchScreen({this.initialQuery = '', super.key});

  /// The `q` the location arrived with.
  final String initialQuery;

  @override
  ConsumerState<SearchScreen> createState() => _SearchScreenState();
}

/// Keyed by the feed URL a directory match subscribes to, which a list
/// asked again keeps, unlike the entry objects it answers.
class _SearchScreenState extends ConsumerState<SearchScreen>
    with InFlight<SearchScreen, String> {
  late final TextEditingController _field = TextEditingController(
    text: widget.initialQuery,
  );
  final FocusNode _focus = FocusNode(debugLabel: 'search-field');

  /// Groups the visitor has expanded past the first few hits.
  final Set<SearchHitKind> _expanded = <SearchHitKind>{};

  @override
  void initState() {
    super.initState();
    _adopt(widget.initialQuery);
  }

  @override
  void didUpdateWidget(SearchScreen old) {
    super.didUpdateWidget(old);
    if (old.initialQuery == widget.initialQuery) return;
    // The location moved because *this screen* put the settled query in
    // the address bar, which happens on every keystroke: there is nothing
    // to adopt from a location this screen wrote, and treating it as an
    // arrival resets the filter chip on every character typed. Picking
    // Podcasts and typing put the chips back to All; picking Radio did it
    // too, and there it also fired a library search the screen had no
    // group to show.
    if (widget.initialQuery == ref.read(searchQueryProvider)) return;
    // Arriving at `/search` while already on `/search?q=night` is one
    // click - the sidebar launcher is on screen the whole time, and so
    // is every rebuilt screen's search control. go_router keys a page by
    // its path and its path parameters, and a query is neither, so the
    // same State is reused and `initState` never runs again. Without
    // this the field still reads "night", the results are still night's,
    // and the bar says the search is empty.
    _field.text = widget.initialQuery;
    _adopt(widget.initialQuery);
  }

  /// Takes the location's query as the one being answered.
  ///
  /// Unconditionally, including the empty case: the query, the scope, and
  /// the expanded groups all outlive this screen, so a bare `/search`
  /// after a previous search has to put every one of them back or the
  /// results, the filter, or the "Show all" belong to a search nobody can
  /// see. Posted rather than set inline because a provider cannot be
  /// written to during a build.
  void _adopt(String query) {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      ref.read(searchQueryProvider.notifier).submit(query);
      ref.read(searchScopeProvider.notifier).select(SearchScope.all);
      if (_expanded.isNotEmpty) setState(_expanded.clear);
    });
  }

  @override
  void dispose() {
    _field.dispose();
    _focus.dispose();
    super.dispose();
  }

  /// Puts the query that is being answered into the address bar.
  ///
  /// Driven by the settled query rather than by the keystroke, so what
  /// the URL says and what the screen shows are the same thing: a result
  /// set is only a link if it is in the bar without anyone pressing
  /// Enter for it.
  ///
  /// `swap`, not `go`. Search is one location whose query changes, so
  /// back should leave it rather than walk back through every prefix
  /// somebody typed - and on web a `go` or a bare `replace` mints a
  /// browser history entry per call, which is exactly that walk.
  void _publish(String query) {
    if (!mounted) return;
    final location = WaxRoute.searchFor(query);
    if (GoRouterState.of(context).uri.toString() == location) return;
    context.swap(location);
  }

  void _onChanged(String value) {
    ref.read(searchQueryProvider.notifier).type(value);
  }

  void _onSubmitted(String value) {
    final trimmed = value.trim();
    ref.read(searchQueryProvider.notifier).submit(trimmed);
    // Library queries only. Recents are offered under the library chips
    // and not the Radio one, so an entry stored here would be a shortcut
    // that runs a library search for a station name.
    if (ref.read(searchScopeProvider).source.asksLibrary) {
      ref.read(recentSearchesProvider.notifier).remember(trimmed);
    }
  }

  void _runRecent(String query) {
    _field.text = query;
    ref.read(searchQueryProvider.notifier).submit(query);
    ref.read(recentSearchesProvider.notifier).remember(query);
  }

  /// What a row opens, which the command palette's own hits share
  /// (`openSearchHit`): two surfaces answering one query must not
  /// disagree about where a result goes.
  void _open(SearchHit hit) => openSearchHit(context, ref, hit);

  @override
  Widget build(BuildContext context) {
    // The one place the address bar is written: every route into a query
    // typing, submitting, a recent search, arriving on a link - ends at
    // this provider, so following it is what keeps the two in step
    // without four call sites remembering to.
    ref.listen<String>(searchQueryProvider, (previous, next) {
      _publish(next);
      // The field follows the query whoever set it, which is what keeps
      // this screen's field and the shell header's from drifting apart.
      // Only one of the two is on screen at a time, so the one that was
      // hidden while the other was typed in has to catch up before it is
      // shown - and `didUpdateWidget` cannot do it: the location this
      // screen writes on every keystroke returns early there on purpose,
      // so the filter chip is not reset per character. The guard is the
      // same one the header uses: assigning text the field already holds
      // would move the caret to the end mid-word.
      if (_field.text.trim() != next) _field.text = next;
      // "Show all" belongs to the group it was pressed on, in the answer
      // it was pressed in; carrying it into the next query expands a
      // group nobody asked to see all of.
      if (_expanded.isNotEmpty) setState(_expanded.clear);
    });
    final scope = ref.watch(searchScopeProvider);
    final query = ref.watch(searchQueryProvider);
    final results = ref.watch(searchResultsProvider);
    // The shell's sidebar header is a live field wherever it is drawn, so
    // this screen draws one only where it is not: two fields holding one
    // query is the synchronisation problem the launcher used to avoid by
    // being dead. A collapsed sidebar drops the header, so the width
    // alone is not the question.
    final ownField =
        !WaxSizeClass.of(context).hasSidebar ||
        ref.watch(sidebarCollapsedProvider);
    final l10n = context.l10n;

    return WaxScaffold(
      title: l10n.searchTitle,
      largeTitle: false,
      // Back to whichever domain the visitor searched from, drill-in
      // and all; home only when nothing was recorded to go back to.
      onBack: () => context.back(fallback: WaxRoute.home),
      backSemanticsId: SemanticsIds.navBack,
      slivers: <Widget>[
        SliverToBoxAdapter(
          child: Padding(
            padding: WaxSizeClass.of(context).gutter
                .copyWith(bottom: WaxSpace.s12),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: <Widget>[
                if (ownField) ...<Widget>[
                  SearchField(
                    controller: _field,
                    focusNode: _focus,
                    autofocus: true,
                    hint: l10n.searchFieldHint,
                    onChanged: _onChanged,
                    onSubmitted: _onSubmitted,
                    semanticsId: SemanticsIds.searchField,
                    clearSemanticsId: SemanticsIds.searchClear,
                  ),
                  const SizedBox(height: WaxSpace.s12),
                ],
                FilterChipRow(
                  chips: <WaxFilterChip>[
                    for (final value in SearchScope.values)
                      WaxFilterChip(
                        name: value.name,
                        label: value.labelOf(l10n),
                        semanticsId: SemanticsIds.searchFilter(value.name),
                      ),
                  ],
                  selected: scope.name,
                  onSelect: (name) => ref
                      .read(searchScopeProvider.notifier)
                      .select(SearchScope.byName(name)),
                ),
              ],
            ),
          ),
        ),
        ..._body(query: query, scope: scope, results: results),
      ],
    );
  }

  List<Widget> _body({
    required String query,
    required SearchScope scope,
    required AsyncValue<SearchResults?> results,
  }) {
    // The directory scope answers first, including with nothing typed: the
    // recent searches are queries put to the *library*, and offering them
    // under a chip that searches the station directory would put a shortcut
    // to the wrong surface behind them. What an empty Radio chip owes is
    // "here is what typing will do".
    if (scope.source == SearchSource.directory) return _directory(query);
    if (query.isEmpty) return _recents();

    // Built here rather than inside the library results, and that is
    // what makes the two halves independent. Reading it only in the
    // AsyncData branch meant the directory was not even *watched* until
    // the library search had come back, so two calls that could have
    // gone out together went out one after the other - and a library
    // search that failed took the whole directory half down with it,
    // even though the two ask different servers different questions.
    final directory = scope.source.asksDirectory
        ? _podcastDirectory(query)
        : const <Widget>[];
    // Local stations cost no round trip at all: the list is already
    // loaded. They belong under any chip that shows library results.
    final stations = _localStations();

    // Matched on the settled state, and that is the difference between
    // this screen and a hub. A hub's provider reloads the same
    // question, so an AsyncLoading carrying the previous answer is
    // still an answer to what is on screen and AsyncSliverFace draws
    // it. These three providers watch the query itself
    // (search_controller.dart), so the value they carry across a
    // rebuild belongs to the *previous* query - drawing it would put
    // the results for "bbc" under the word "npr", and the empty state
    // below would name the new query while reporting the old one's
    // silence.
    return switch (results) {
      // Typed rather than the `:final error` shorthand: `hasError` is
      // `error != null`, so binding it as an Object is exact and the
      // sentence below needs no null check.
      AsyncValue(hasError: true) => <Widget>[
        ...stations,
        SliverToBoxAdapter(
          child: AsyncFailureCard.from(
            results,
            title: context.l10n.searchFailedTitle,
            onRetry: () => ref.invalidate(searchResultsProvider),
          ),
        ),
        ...directory,
      ],
      AsyncData(:final value) when value != null => _groups(
        value,
        scope,
        stations,
        directory,
      ),
      _ => <Widget>[
        ...stations,
        // Not SliverFillRemaining while there is a directory half to
        // draw: filling the viewport would push it past the fold, which
        // for a result set that has already arrived is the same as
        // hiding it.
        if (stations.isEmpty && directory.isEmpty)
          const SliverFillRemaining(
            hasScrollBody: false,
            child: SkeletonShapes(shape: SkeletonShape.list),
          )
        else
          const SliverToBoxAdapter(
            child: SkeletonShapes(shape: SkeletonShape.list, count: 3),
          ),
        ...directory,
      ],
    };
  }

  /// The station directory, under the Radio chip.
  ///
  /// A different question of a different surface: these are stations this
  /// server does not have, so every row's action is "add", not "play". The
  /// add flow is the radio hub's own - one directory, one way of adding
  /// from it, so a station added here is a station the dial will draw with
  /// its logo through the proxy.
  List<Widget> _directory(String query) {
    final l10n = context.l10n;
    if (query.length < 2) {
      return <Widget>[
        SliverFillRemaining(
          hasScrollBody: false,
          child: EmptyState(
            title: l10n.searchDirectoryPromptTitle,
            glyph: WaxIcons.radio,
          ),
        ),
      ];
    }
    // Stations already here come first, and they play rather than being
    // offered for adding: someone searching for a station they have has
    // asked to listen to it, and the directory's copy of the same
    // station is the wrong row to hand them.
    final local = _localStations();
    final entries = ref.watch(radioDirectoryResultsProvider);
    return switch (entries) {
      // The stations already here are not the directory's to lose. With
      // some listed, the failure is a line under them; with none, it is
      // the whole answer and gets the whole screen. A SliverFillRemaining
      // under a filled list would be pushed past the fold, which is the
      // same as not reporting it.
      //
      // Matched on hasError rather than on AsyncError, because a retry in
      // flight is an AsyncLoading still carrying the failure it is
      // retrying. Matching the settled state alone would replace the
      // reported problem with a skeleton for as long as the directory
      // keeps failing, which is exactly when it must not. The value arms
      // below match the settled state instead: this provider watches the
      // query, so what it carries across a rebuild is the previous
      // query's answer, and a skeleton is the honest face for a search
      // that has not come back yet.
      AsyncValue(hasError: true) when local.isNotEmpty => <Widget>[
        ...local,
        SliverPadding(
          padding: WaxSizeClass.of(context).gutter.copyWith(top: WaxSpace.s16),
          sliver: SliverToBoxAdapter(
            child: WaxBanner(
              message: l10n.searchDirectoryDegraded,
              tone: WaxBannerTone.caution,
              actionLabel: l10n.commonRetry,
              actionBusy: entries.isLoading,
              onAction: () => ref.invalidate(radioDirectoryResultsProvider),
            ),
          ),
        ),
      ],
      AsyncValue(hasError: true) => <Widget>[
        SliverFillRemaining(
          hasScrollBody: false,
          child: AsyncFailureCard.from(
            entries,
            title: l10n.searchDirectoryErrorTitle,
            // Retry is the card's one action, so a directory that will not
            // answer has its sentence say where else to go.
            message: explainStationDirectory(l10n, entries.error!),
            onRetry: () => ref.invalidate(radioDirectoryResultsProvider),
          ),
        ),
      ],
      AsyncData(:final value) when value == null || value.isEmpty => <Widget>[
        ...local,
        if (local.isEmpty)
          SliverFillRemaining(
            hasScrollBody: false,
            child: EmptyState(
              title: l10n.searchNoStationsTitle(query),
              glyph: WaxIcons.radio,
            ),
          ),
      ],
      AsyncData(:final value) => <Widget>[
        ...local,
        if (local.isNotEmpty)
          SliverPadding(
            padding: WaxSizeClass.of(context).gutter.copyWith(top: WaxSpace.s8),
            sliver: SliverToBoxAdapter(
              child: SectionHeader(
                overline: l10n.searchDirectoryOverline,
                title: l10n.searchStationsToAdd,
              ),
            ),
          ),
        SliverList.builder(
          itemCount: value!.length,
          itemBuilder: (context, index) => WaxOptionRow(
            title: value[index].name,
            subtitle: describeDirectoryEntry(context.l10n, value[index]),
            glyph: WaxIcons.radio,
            semanticsId: SemanticsIds.searchHit('radio', index),
            trailing: WaxButton(
              label: l10n.searchAddStation,
              kind: WaxButtonKind.tonal,
              icon: WaxIcons.add,
              semanticsId: SemanticsIds.radioSearchAdd(index),
              busy: busyBy(value[index].streamUrl),
              onPressed: busy
                  ? null
                  : () => unawaited(_addStation(value[index])),
            ),
          ),
        ),
      ],
      _ => <Widget>[
        ...local,
        const SliverFillRemaining(
          hasScrollBody: false,
          child: SkeletonShapes(shape: SkeletonShape.list),
        ),
      ],
    };
  }

  /// Stations this library already holds, matched by name.
  ///
  /// The bug this closes is that they appeared nowhere in search at all:
  /// stations are not in the FTS index, so a station somebody added five
  /// minutes ago was unfindable by the surface built for finding things.
  List<Widget> _localStations() {
    final stations = ref.watch(localRadioMatchesProvider);
    if (stations.isEmpty) return const <Widget>[];
    return <Widget>[
      SliverPadding(
        padding: WaxSizeClass.of(context).gutter.copyWith(top: WaxSpace.s8),
        sliver: SliverToBoxAdapter(
          child: SectionHeader(
            overline: context.l10n.searchLibraryOverline,
            title: context.l10n.searchYourStations,
          ),
        ),
      ),
      SliverList.builder(
        itemCount: stations.length,
        itemBuilder: (context, index) => WaxOptionRow(
          title: stations[index].name,
          subtitle: stations[index].homepageUrl,
          glyph: WaxIcons.radio,
          semanticsId: SemanticsIds.searchHit('station', index),
          // Playing, not adding: it is already here.
          onTap: () => unawaited(tuneStation(context, ref, stations[index])),
        ),
      ),
    ];
  }

  /// Adds a directory match, reporting a refusal in the shell: there is no
  /// modal to hide a snackbar behind, and search left meanwhile still
  /// hears it. Keyed by its stream, as a podcast row is by its feed.
  Future<void> _addStation(RadioDirectoryEntry entry) {
    final from = AskedFrom.of(context);
    return runAs(entry.streamUrl, () async {
      final refusal = await addDirectoryStation(context, ref, entry);
      if (refusal != null) {
        from.refused(
          refusal,
          about: NotificationKind.radio,
          channel: ShellChannel.radio,
          subject: entry.streamUrl,
          name: entry.name,
        );
      }
    });
  }

  List<Widget> _recents() {
    final recents = ref.watch(recentSearchesProvider);
    if (recents.isEmpty) {
      return <Widget>[
        SliverFillRemaining(
          hasScrollBody: false,
          child: EmptyState(
            title: context.l10n.searchEmptyTitle,
            glyph: WaxIcons.search,
          ),
        ),
      ];
    }
    return <Widget>[
      SliverPadding(
        padding: WaxSizeClass.of(context).gutter,
        sliver: SliverToBoxAdapter(
          child: SectionHeader(
            overline: context.l10n.searchRecentOverline,
            title: context.l10n.searchRecentTitle,
          ),
        ),
      ),
      SliverList.builder(
        itemCount: recents.length,
        itemBuilder: (context, index) => Row(
          children: <Widget>[
            Expanded(
              child: MediaListRow(
                data: recentSearchTile(
                  recents[index],
                  semanticsId: SemanticsIds.searchRecent(index),
                ),
                onTap: () => _runRecent(recents[index]),
              ),
            ),
            // Beside the row rather than as its overflow: a recent search
            // has exactly one thing to do to it, and a menu holding one
            // item is a menu nobody should have to open. Its own control,
            // so a screen reader finds two.
            WaxIconButton(
              glyph: WaxIcons.close,
              label: context.l10n.searchForget(recents[index]),
              size: 16,
              semanticsId: SemanticsIds.searchRecentRemove(index),
              onPressed: () => ref
                  .read(recentSearchesProvider.notifier)
                  .forget(recents[index]),
            ),
            SizedBox(width: WaxSizeClass.of(context).gutter.right),
          ],
        ),
      ),
    ];
  }

  List<Widget> _groups(
    SearchResults results,
    SearchScope scope,
    List<Widget> stations,
    List<Widget> directory,
  ) {
    // The person, album, series or show named as the query leads, above
    // everything. It stays in its group too, so the rows below keep their
    // places and ids.
    final top = topSearchHit(results, scope);
    // Over every track hit rather than the ones a capped group shows, so
    // opening the group reads nothing a drawn row has not.
    final trackWindows = PlayWindows(
      results.tracks.length,
      (index) => results.tracks[index].pid,
    );
    final slivers = <Widget>[...?_topResult(top), ...stations];
    var found = 0;
    for (final kind in SearchHitKind.values) {
      if (!scope.covers(kind)) continue;
      final hits = kind.from(results);
      if (hits.isEmpty) continue;
      found += hits.length;
      final expanded = _expanded.contains(kind);
      final shown = expanded ? hits : hits.take(searchGroupPreview).toList();
      slivers.add(
        SliverPadding(
          padding: WaxSizeClass.of(context).gutter.copyWith(top: WaxSpace.s8),
          sliver: SliverToBoxAdapter(
            child: SectionHeader(
              title: kind.labelOf(context.l10n),
              actionLabel: hits.length > searchGroupPreview && !expanded
                  ? context.l10n.searchShowAll
                  : null,
              semanticsId: SemanticsIds.searchShowAll(kind.name),
              onAction: () => setState(() => _expanded.add(kind)),
            ),
          ),
        ),
      );
      slivers.add(
        SliverList.builder(
          itemCount: shown.length,
          itemBuilder: (context, index) {
            Widget row({int? plays}) => _hitRow(
              shown[index],
              kind,
              semanticsId: SemanticsIds.searchHit(kind.name, index),
              moreSemanticsId: SemanticsIds.searchHitMore(kind.name, index),
              playCount: plays,
            );
            if (kind != SearchHitKind.tracks) return row();
            // The group is the head of the hits, so the row's index is
            // its place among them.
            return PlayCountBuilder(
              key: ValueKey(shown[index].pid),
              windows: trackWindows,
              index: index,
              pid: shown[index].pid,
              builder: (context, plays) => row(plays: plays),
            );
          },
        ),
      );
    }

    // A query that matched nothing in the library can still have matched
    // a station already here or a show in the directory, and "nothing for
    // that" over a list of results is the wrong screen.
    if (found == 0 && directory.isEmpty && stations.isEmpty) {
      return <Widget>[
        SliverFillRemaining(
          hasScrollBody: false,
          child: EmptyState(
            title: context.l10n.searchNothingTitle(
              ref.read(searchQueryProvider),
            ),
            glyph: WaxIcons.search,
          ),
        ),
      ];
    }
    if (results.truncated) {
      slivers.add(
        SliverPadding(
          padding: WaxSizeClass.of(context).gutter
              .copyWith(top: WaxSpace.s16, bottom: WaxSpace.s16),
          sliver: SliverToBoxAdapter(
            child: Semantics(
              identifier: SemanticsIds.searchTruncated,
              child: Text(
                context.l10n.searchTruncated,
                style: WaxType.caption.copyWith(
                  color: WaxColors.of(context).textTertiary,
                ),
              ),
            ),
          ),
        ),
      );
    }
    slivers.addAll(directory);
    return slivers;
  }

  /// The top result: its heading and its row, or nothing without one.
  List<Widget>? _topResult(SearchHit? hit) {
    if (hit == null) return null;
    final kind = SearchHitKind.ofHit(hit.kind) ?? SearchHitKind.albums;
    return <Widget>[
      SliverPadding(
        padding: WaxSizeClass.of(context).gutter.copyWith(top: WaxSpace.s8),
        sliver: SliverToBoxAdapter(
          child: SectionHeader(title: context.l10n.searchTopResult),
        ),
      ),
      SliverToBoxAdapter(
        child: _hitRow(
          hit,
          kind,
          semanticsId: SemanticsIds.searchTopResult,
          moreSemanticsId: SemanticsIds.searchTopResultMore,
        ),
      ),
    ];
  }

  /// One hit's row, which opens what the palette's own row for it opens.
  Widget _hitRow(
    SearchHit hit,
    SearchHitKind kind, {
    required String semanticsId,
    required String moreSemanticsId,
    int? playCount,
  }) {
    // What the row's overflow holds follows the kind. An album gets the
    // release menu (pin, mix, share); an artist, an author, a book or a
    // show pins, which is all their pid supports from here; a track and an
    // episode get the item menu, which always has something for a bare
    // pid - a hit carries no handle to its container, so there is nowhere
    // else for its row to go.
    final VoidCallback? onMore = switch (hit.kind) {
      'album' => () => showAlbumMenuSheet(
        context,
        ref,
        pid: hit.pid,
        title: hit.title,
      ),
      'artist' || 'author' || 'book' || 'podcast' => () => showPinSheet(
        context,
        ref,
        targets: <PinTarget>[(pid: hit.pid, what: hit.kind, name: hit.title)],
      ),
      'track' => () => showItemMenuSheet(
        context,
        ref,
        pid: hit.pid,
        title: hit.title,
        mediaType: MediaType.music,
      ),
      'episode' => () => showItemMenuSheet(
        context,
        ref,
        pid: hit.pid,
        title: hit.title,
        mediaType: MediaType.podcast,
      ),
      _ => null,
    };
    return MediaListRow(
      key: ValueKey(hit.pid),
      data: searchHitTile(
        hit,
        kind,
        l10n: context.l10n,
        semanticsId: semanticsId,
        playCount: playCount,
      ),
      onTap: () => _open(hit),
      onMore: onMore,
      moreSemanticsId: moreSemanticsId,
    );
  }

  /// The podcast directory, under the library's own episodes.
  ///
  /// Unlike the station directory this is never the whole answer, which
  /// decides every difference from [_directory]: it draws no full-screen
  /// empty state (the library above it is the answer), and a directory
  /// that will not answer is a line beside the results rather than an
  /// error page over them. Returning an empty list means "nothing to add
  /// here", which is what lets the caller fall through to its own empty
  /// state when the library found nothing either.
  List<Widget> _podcastDirectory(String query) {
    // Nothing in it can be followed on a server whose podcasts are off,
    // so the public directory is not asked at all.
    if (query.length < 2 || !ref.watch(podcastsOnProvider)) {
      return const <Widget>[];
    }
    final entries = ref.watch(podcastDirectoryResultsProvider);
    final header = SliverPadding(
      padding: WaxSizeClass.of(context).gutter.copyWith(top: WaxSpace.s8),
      sliver: SliverToBoxAdapter(
        child: SectionHeader(
          overline: context.l10n.searchDirectoryOverline,
          title: context.l10n.searchShowsToSubscribe,
        ),
      ),
    );
    return switch (entries) {
      // hasError rather than AsyncError: a retry in flight is an
      // AsyncLoading still carrying the failure it is retrying, and a
      // skeleton in place of the reported problem is the wrong answer
      // for as long as the directory keeps failing. The value arms stay
      // on the settled state, because this provider watches the query
      // and what it carries across a rebuild answers the previous one.
      AsyncValue(hasError: true) => <Widget>[
        SliverPadding(
          padding: WaxSizeClass.of(context).gutter.copyWith(top: WaxSpace.s16),
          sliver: SliverToBoxAdapter(
            child: WaxBanner(
              message: context.l10n.searchPodcastDirectoryDegraded,
              tone: WaxBannerTone.caution,
              actionLabel: context.l10n.commonRetry,
              actionBusy: entries.isLoading,
              onAction: () => ref.invalidate(podcastDirectoryResultsProvider),
            ),
          ),
        ),
      ],
      AsyncData(:final value) when value == null || value.isEmpty =>
        const <Widget>[],
      AsyncData(:final value) => <Widget>[
        header,
        SliverList.builder(
          itemCount: value!.length,
          itemBuilder: (context, index) => PodcastDirectoryRow(
            entry: value[index],
            index: index,
            rowSemanticsId: SemanticsIds.searchHit('podcastDirectory', index),
            subscribing: busyBy(value[index].feedUrl),
            onSubscribe: busy
                ? null
                : () => unawaited(_subscribeShow(value[index])),
          ),
        ),
      ],
      _ => <Widget>[
        header,
        const SliverToBoxAdapter(
          child: SkeletonShapes(shape: SkeletonShape.list, count: 2),
        ),
      ],
    };
  }

  /// Subscribes to a directory match, reporting the refusal in the shell,
  /// with search left meanwhile too. The shared call says so on success.
  Future<void> _subscribeShow(PodcastDirectoryEntry entry) {
    final from = AskedFrom.of(context);
    return runAs(entry.feedUrl, () async {
      final refusal = await subscribeToDirectoryEntry(context, ref, entry);
      if (refusal != null) {
        from.refused(
          refusal,
          about: NotificationKind.podcasts,
          channel: ShellChannel.podcasts,
          subject: entry.feedUrl,
          name: entry.name,
        );
      }
    });
  }
}
