import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../admin/admin_console.dart';
import '../admin/admin_shares_screen.dart';
import '../admin/audit_screen.dart';
import '../admin/backups_screen.dart';
import '../admin/dashboard_screen.dart';
import '../admin/enrichment_screen.dart';
import '../admin/genres_screen.dart';
import '../admin/libraries_screen.dart';
import '../admin/migrate_screen.dart';
import '../admin/notifications_screen.dart';
import '../admin/schedules_screen.dart';
import '../admin/server_settings_screen.dart';
import '../admin/trash_screen.dart';
import '../admin/people_screen.dart';
import '../admin/person_edit_screen.dart';
import '../auth/account_binder.dart';
import '../auth/auth_controller.dart';
import '../auto/media_session_feed.dart';
import '../desktop/discord_binder.dart';
import '../diagnostics/defect_log_screen.dart';
import '../desktop/tray_binder.dart';
import '../auth/connect_server_screen.dart';
import '../auth/join_link_provider.dart';
import '../auth/join_screen.dart';
import '../auth/login_screen.dart';
import '../auth/setup_screen.dart';
import '../books/book_bucket_screen.dart';
import '../books/book_dimension.dart';
import '../books/book_screen.dart';
import '../books/books_screen.dart';
import '../books/series_index_screen.dart';
import '../books/series_screen.dart';
import '../connect/remote_screen.dart';
import '../connect/remote_session.dart';
import '../discovery/track_list_screen.dart';
import '../downloads/download_notices.dart';
import '../downloads/downloads_controller.dart';
import '../downloads/downloads_screen.dart';
import '../health/diagnostics_screen.dart';
import '../health/health_screen.dart';
import '../home/home_screen.dart';
import '../l10n/l10n.dart';
import '../library/list_order.dart' show ListOrder, OrderedList;
import '../metadata/entity_editor_screen.dart';
import '../metadata/metadata_screen.dart';
import '../metadata/release_workbench.dart';
import '../music/album_screen.dart';
import '../music/artist_screen.dart';
import '../music/index_screen.dart';
import '../music/listing_screen.dart';
import '../music/music_controllers.dart';
import '../music/music_hub_screen.dart';
import '../notifications/notifications_binder.dart';
import '../notifications/notifications_controller.dart';
import '../notifications/notifications_screen.dart';
import '../organize/organize_screen.dart';
import '../player/autoplay_gate.dart';
import '../player/car_mode_screen.dart';
import '../player/idle_visualizer.dart';
import '../player/now_playing_controller.dart';
import '../player/page_exit_binder.dart';
import '../player/player_screen.dart';
import '../player/visualizer_screen.dart';
import '../providers.dart';
import '../playlists/playlist_screen.dart';
import '../playlists/playlists_screen.dart';
import '../playlists/rule_editor_screen.dart';
import '../podcasts/episode_screen.dart';
import '../podcasts/podcasts_screen.dart';
import '../podcasts/show_screen.dart';
import '../queue/queue_continuation.dart';
import '../queue/queue_persistence.dart';
import '../queue/queue_refiller.dart';
import '../queue/queue_screen.dart';
import '../radio/radio_saved_screen.dart';
import '../radio/radio_screen.dart';
import '../review/review_screen.dart';
import '../search/search_screen.dart';
import '../settings/about_screen.dart';
import '../settings/settings_registry.dart';
import '../settings/settings_screen.dart';
import '../settings/settings_section_screen.dart';
import '../sharing/shares_screen.dart';
import '../stats/listen_log_screen.dart';
import '../stats/stats_screen.dart';
import '../stats/year_in_review_screen.dart';
import '../sync/sync_binder.dart';
import '../tools/tasks_screen.dart';
import '../uploads/share_intake_gate.dart';
import '../uploads/uploads_screen.dart';
import 'adaptive_shell.dart';
import 'browser_history/browser_history.dart';
import 'commands.dart';
import 'navigation_history.dart';
import 'routes.dart';
import 'semantics_ids.dart';
import 'shell_messages.dart';
import 'window_title_binder.dart';

/// The app's router, built once per provider container.
///
/// A [WaxRouter] holds navigation state, so this provider must never
/// rebuild: it reads its inputs instead of watching them, and the auth
/// redirect re-runs through [_SessionRefresh] rather than through a new
/// router.
final routerProvider = Provider<GoRouter>((ref) {
  final refresh = _SessionRefresh(ref);
  final router = WaxRouter(
    initialLocation: WaxRoute.home,
    observers: <NavigatorObserver>[PageRoutes()],
    refreshListenable: refresh,
    redirect: (context, state) => _redirect(ref, state),
    errorBuilder: (context, state) => const _NotFoundScreen(),
    routes: [
      ...publicRoutes,
      // Built here rather than in a shared list: a ShellRoute given no
      // key mints its own navigator GlobalKey, and a list held in a
      // top-level final would hand that one key to every router in the
      // process.
      ShellRoute(
        navigatorKey: GlobalKey<NavigatorState>(debugLabel: 'signed-in'),
        observers: <NavigatorObserver>[PageRoutes()],
        builder: (context, state, child) => _SignedInScope(child: child),
        routes: shellRoutes(),
      ),
    ],
  );
  // A notification is dealt with by visiting what it points at, and the
  // router is the one thing that sees every arrival: a row in the bell,
  // a row on the notifications screen, a link, the sidebar, a search
  // result. Off a microtask, because a delegate notifies its listeners
  // in the middle of resolving a route and provider state may not
  // change under a build. The query rides along: a row can point at one
  // view of a screen (who waits to join).
  void dismissArrivedNews() {
    if (router.routerDelegate.currentConfiguration.isEmpty) return;
    final location = router.state.uri.toString();
    scheduleMicrotask(
      () => ref.read(notificationsProvider.notifier).dismissUnder(location),
    );
  }

  // The same arrivals are where back returns to.
  final history = WaxHistory(
    router,
    branchRoots: <String>[
      for (final target in waxShellBranches) target.location,
    ],
    browser: ref.read(browserHistoryProvider),
  );
  // A read of the history before this router existed answered null.
  ref.invalidate(waxHistoryProvider);
  void arrived() {
    history.record();
    dismissArrivedNews();
  }

  router.routerDelegate.addListener(arrived);
  // Where one account went is not where back takes the next. On the
  // container, because a provider nobody watches pauses its own listens.
  final account = ref.container.listen<String?>(signedInAccountProvider, (
    previous,
    next,
  ) {
    if (previous != null && previous != next) history.clear();
  });
  ref.onDispose(() {
    account.close();
    router.routerDelegate.removeListener(arrived);
    history.dispose();
    router.dispose();
    refresh.dispose();
  });
  return router;
});

/// Where the visitor has been, kept beside [routerProvider]'s router, for
/// code off the element tree. A screen goes through its context
/// (`context.back`, `context.forget`), which finds the router in scope.
/// Null where that router was never built (a host with a router of its
/// own), and never builds it; the router's own build refreshes it, so a
/// read before the router existed does not keep answering null.
final Provider<WaxHistory?> waxHistoryProvider = Provider<WaxHistory?>(
  (ref) => ref.exists(routerProvider)
      ? WaxHistory.of(ref.watch(routerProvider))
      : null,
);

/// The browser's session history the navigation history walks on web;
/// null on a native build, which has none.
final browserHistoryProvider = Provider<BrowserHistoryPort?>(
  (ref) => createBrowserHistory(),
);

/// Re-runs the router's redirect when the answers it depends on change.
///
/// Signing in and out moves a visitor between two different sets of
/// reachable locations; the first-run probe decides which of `/setup`
/// and `/login` a signed-out one lands on, and it is resolved fresh
/// after a sign-out, so the redirect has to be told when it settles.
/// Listening costs one cheap `bootstrapStatus` call on a signed-in
/// launch that would otherwise not make it.
class _SessionRefresh extends ChangeNotifier {
  _SessionRefresh(Ref ref) {
    _subscriptions = [
      ref.listen(authControllerProvider, (_, _) => notifyListeners()),
      // The answer alone: the Join page has it read again as it opens, and
      // running the redirect for the same one would have a browser read
      // its entry again, which loses whoever awaits the page on top.
      ref.listen(
        bootstrapRequiredProvider.select((read) => read.value),
        (_, _) => notifyListeners(),
      ),
      // Adopting a server address is what moves an unconfigured build
      // off the connect screen; the redirect has to re-run to see it.
      ref.listen(serverAddressProvider, (_, _) => notifyListeners()),
      // A link dropped ends what keeps a signed-in visitor on `/join`.
      ref.listen(joinLinkProvider, (_, _) => notifyListeners()),
    ];
  }

  // Closed before the notifier is, so a late answer cannot notify a
  // disposed listener at all rather than being caught doing it.
  late final List<ProviderSubscription<Object?>> _subscriptions;

  @override
  void dispose() {
    for (final subscription in _subscriptions) {
      subscription.close();
    }
    super.dispose();
  }
}

/// The entry id in a review location, or null on the queue itself.
String? _reviewEntryOf(String location) {
  const prefix = '${WaxRoute.review}/';
  return location.startsWith(prefix) ? location.substring(prefix.length) : null;
}

/// A review location's page in the review shell's own navigator, which
/// draws nothing (the surface draws it).
Page<void> _reviewPlace(BuildContext context, GoRouterState state) =>
    _ReviewPlace(key: state.pageKey);

/// Changed at once, with no transition to run out of sight, and taking no
/// focus as it comes: a route that does gives the scope around its
/// navigator, the surface's, a focused child of its own, which keeps the
/// surface's keys from taking focus.
class _ReviewPlace extends Page<void> {
  const _ReviewPlace({super.key});

  @override
  Route<void> createRoute(BuildContext context) => PageRouteBuilder<void>(
    settings: this,
    requestFocus: false,
    transitionDuration: Duration.zero,
    reverseTransitionDuration: Duration.zero,
    pageBuilder: (context, animation, secondaryAnimation) =>
        const SizedBox.shrink(),
  );
}

/// Whether [location] is somewhere this app can send a visitor. A `from`
/// parameter arrives in the URL, so it is treated as input: only in-app
/// absolute paths pass, never a scheme, and never a second leading
/// slash or backslash.
///
/// Three things get a location past a naive check. Browsers read
/// `/\host` the way they read `//host` for http(s), so the backslash
/// form is the usual way around a `//`-only test; and they strip tab,
/// newline, and carriage return from a URL wherever those appear, so
/// `/<tab>/host` becomes `//host` on arrival. A real WaxDeck location
/// contains none of them, so all three are refused rather than
/// normalized. Nothing today would follow such a value off-origin (the
/// hash strategy keeps it in the fragment, and `pushState` refuses a
/// cross-origin URL), but it is user input on its way into a location,
/// and the path-URL flip is coming.
bool _isInAppLocation(String location) =>
    location.startsWith('/') &&
    !location.startsWith('//') &&
    !location.startsWith(r'/\') &&
    !location.contains(RegExp(r'[\t\n\r]'));

/// The session gate, as a redirect.
///
/// Signed out lands on setup (no accounts yet) or login, remembering
/// where the visitor was headed; signing in returns them there. Signed
/// in, the auth screens are unreachable, but `/join` with a link in hand.
///
/// Synchronous, and the navigation history relies on it: a move the router
/// does not answer within the call is read as no change, so an async
/// redirect (or a route's `onExit`) needs `WaxHistory` revisited.
String? _redirect(Ref ref, GoRouterState state) {
  final location = state.matchedLocation;
  // Before the session is even asked about: a native build with no
  // adopted server address has nothing to probe, so everything lands on
  // the connect screen. The web build talks to its own origin and can
  // never be unconfigured.
  if (!ref.read(serverConfiguredProvider)) {
    return location == WaxRoute.serverConnect ? null : WaxRoute.serverConnect;
  }

  final signedIn =
      ref.read(authControllerProvider).value?.authenticated ?? false;
  if (signedIn) {
    // Somebody signed in who opened a link is told so there, not sent off.
    if (location == WaxRoute.join && ref.read(joinLinkProvider) != null) {
      return null;
    }
    if (WaxRoute.authLocations.contains(location)) {
      final from = state.uri.queryParameters[WaxRoute.fromParam];
      return from != null && _isInAppLocation(from) ? from : WaxRoute.home;
    }
    // The remote screen is a view of the session this client drives
    // elsewhere, and that is provider state rather than route `extra`, so
    // [_requires] cannot ask about it. This is the same rule from the one
    // redirect that can read a provider: arriving with nothing to control
    // a reload, a restored history entry, a guessed URL - lands home
    // rather than on an empty transport.
    if (location == WaxRoute.remote &&
        ref.read(remoteSessionProvider) == null) {
      return WaxRoute.home;
    }
    return null;
  }

  // A server with no accounts has exactly one thing to offer. An
  // unresolved probe reads as "has accounts" and lands on login;
  // _SessionRefresh brings the redirect back when it answers. The
  // connect screen stays reachable on native even here: an adopted
  // address that turns out to be somebody's un-set-up server needs a
  // way back out that is not creating an admin account on it.
  final needsSetup = ref.read(bootstrapRequiredProvider).value ?? false;
  if (needsSetup) {
    if (location == WaxRoute.serverConnect && !kIsWeb) return null;
    return location == WaxRoute.setup ? null : WaxRoute.setup;
  }

  if (location == WaxRoute.login || location == WaxRoute.join) return null;
  // A server adopted by an invite link is not the set-up screen's, which the
  // last server's answer may have sent them to while this one was asked.
  if (location == WaxRoute.setup && ref.read(joinLinkProvider) != null) {
    return WaxRoute.join;
  }
  // Signed out and configured, the connect screen stays reachable on
  // native ("Change server" on the login screen); the web build always
  // has its origin and is sent to sign in instead.
  if (location == WaxRoute.serverConnect && !kIsWeb) return null;
  return WaxRoute.outside(
    WaxRoute.login,
    from: location == WaxRoute.home ? null : state.uri.toString(),
  );
}

/// Sends a route that needs an in-memory payload back to a real screen
/// when it has none: a reload or a restored history entry drops [extra],
/// and rendering half a screen is worse than landing one level up.
///
/// This is a redirect, so it replaces the location on a `go` or a
/// restore, which is where a payload actually goes missing. A `push`
/// with no payload would instead stack the fallback on top of what is
/// already there; nothing does that, because every one of these routes
/// is pushed from a call site holding the payload, and the redirect is
/// what makes arriving any other way land somewhere real.
GoRouterRedirect _requires<T>(String fallback) =>
    (context, state) => state.extra is T ? null : fallback;

// The screens that read a payload out of the route. Named rather than
// inlined so the table below reads as a table: each of these is three or
// four lines of unpacking that would otherwise sit in the middle of the
// branch it belongs to.

/// One dimension's index, and beneath it whatever one of its buckets
/// opens onto.
///
/// Built rather than typed out four times: the four dimensions differ in
/// their wire name and their label and in nothing the router cares about,
/// and a table with four near-identical branches is where the fifth one
/// gets subtly wrong.
///
/// The two entity dimensions open onto the entity itself rather than
/// onto its filtered listing. Same location either way - the contract
/// makes a bucket's key its entity pid behind a type prefix, so one
/// address names the artist and filters the list - but an artist is a
/// screen about an artist, not a list of their tracks, and the list
/// still has a location one level down.
GoRoute _musicIndexRoute(MusicDimension dimension) => GoRoute(
  path: dimension.segment,
  builder: (context, state) => MusicIndexScreen(dimension: dimension),
  routes: <RouteBase>[
    GoRoute(
      path: ':key',
      builder: (context, state) => _bucketScreen(dimension, state),
      routes: <RouteBase>[
        if (dimension == MusicDimension.artists)
          GoRoute(
            path: 'tracks',
            // Music, as the artist page above it is, whatever `in` says.
            builder: (context, state) => MusicListingScreen(
              dimension: dimension,
              segment: state.pathParameters['key']!,
              label: state.extra is String ? state.extra! as String : null,
            ),
          ),
      ],
    ),
  ],
);

/// What one bucket of [dimension] opens onto. `extra` carries the label
/// the caller had: a hint, never a dependency, since a reload and a
/// shared link both drop it and every one of these screens names itself
/// from what it loads.
Widget _bucketScreen(MusicDimension dimension, GoRouterState state) {
  final segment = state.pathParameters['key']!;
  final label = state.extra is String ? state.extra! as String : null;
  // An entity screen wants an entity pid, and the handle in the location
  // is only one when the bucket carried an `entityPid`: a bucket without
  // one travels as its bare key, and the bucket a dimension is absent
  // from travels as a sentinel. The prefix is the test, and it is the
  // same one `musicFacetKey` keys on to turn a handle back into a facet
  // key - so the two cannot disagree about what the segment is.
  final prefix = dimension.entityPrefix;
  if (prefix != null && segment.startsWith(prefix)) {
    switch (dimension) {
      case MusicDimension.artists:
        return ArtistScreen(pid: segment, label: label);
      case MusicDimension.albums:
        return AlbumScreen(pid: segment, label: label);
      // A release group is an entity and travels as its pid, but there is
      // no release-group screen: the work's own page would be an album
      // page with the editions folded together, which is its own design.
      // So it opens the listing, like the dimensions that are not
      // entities at all.
      case MusicDimension.releaseGroups:
      case MusicDimension.genres:
      case MusicDimension.years:
        break;
    }
  }
  return MusicListingScreen(
    dimension: dimension,
    segment: segment,
    label: label,
    domain: _listingDomain(state),
  );
}

/// The tracks index in the order its location names, or in the one kept.
/// Over the whole library it is what came in last, and nothing else.
Widget _tracksScreen(BuildContext context, GoRouterState state) {
  final order = OrderedList.tracks.orderNamed(
    state.uri.queryParameters[WaxRoute.sortParam],
  );
  return MusicListingScreen(
    order: order,
    domain: order == ListOrder.added
        ? _listingDomain(state)
        : BrowseDomain.music,
  );
}

/// The scope a `/music` listing's location states: music, unless it says
/// the whole library.
BrowseDomain _listingDomain(GoRouterState state) =>
    state.uri.queryParameters[WaxRoute.scopeParam] == WaxRoute.wholeLibraryScope
    ? BrowseDomain.wholeLibrary
    : BrowseDomain.music;

/// One books index, and a bucket beneath it. Declared ahead of the
/// book's `:pid` so the literal wins the match.
GoRoute _bookIndexRoute(BookDimension dimension) => GoRoute(
  path: dimension.segment,
  builder: (context, state) =>
      MusicIndexScreen(dimension: dimension, domain: BrowseDomain.books),
  routes: <RouteBase>[
    GoRoute(
      path: ':key',
      builder: (context, state) => BookBucketScreen(
        dimension: dimension,
        segment: state.pathParameters['key']!,
        label: state.extra is String ? state.extra! as String : null,
      ),
    ),
  ],
);

Widget _trackList(BuildContext context, GoRouterState state) =>
    switch (state.extra) {
      final TrackListArgs args => TrackListScreen(
        title: args.title,
        sourceLabel: args.sourceLabel,
        basis: args.basis,
        items: args.items,
        idPrefix: args.idPrefix,
      ),
      _ => _Unpaid(at: state.matchedLocation),
    };

Widget _ruleDraft(BuildContext context, GoRouterState state) =>
    switch (state.extra) {
      final RuleDraftArgs args => RuleEditorScreen(
        createName: args.name,
        createDescription: args.description,
        createShared: args.shared,
      ),
      _ => _Unpaid(at: state.matchedLocation),
    };

Widget _ruleEdit(BuildContext context, GoRouterState state) =>
    switch (state.extra) {
      final Playlist playlist => RuleEditorScreen(editing: playlist),
      _ => _Unpaid(at: state.matchedLocation),
    };

Widget _personEdit(BuildContext context, GoRouterState state) =>
    switch (state.extra) {
      final PersonEditArgs args => PersonEditScreen(user: args.user),
      _ => _Unpaid(at: state.matchedLocation),
    };

/// A page pushed with a payload, built without it: a reload or a browser
/// entry keeps the push but not a payload that is not plain data, and a
/// restore runs no redirect of a push's. It draws nothing and leaves at
/// once, for what is under it, else for where [at] is declared. A browser
/// step back passing it moves on by itself, so it waits that out.
class _Unpaid extends StatefulWidget {
  const _Unpaid({required this.at});

  final String at;

  @override
  State<_Unpaid> createState() => _UnpaidState();
}

class _UnpaidState extends State<_Unpaid> {
  var _left = false;

  @override
  Widget build(BuildContext context) {
    if (!_left && ModalRoute.isCurrentOf(context) != false) {
      WidgetsBinding.instance.addPostFrameCallback((_) => _leave());
    }
    return const SizedBox.shrink();
  }

  void _leave() {
    if (_left || !mounted || ModalRoute.isCurrentOf(context) == false) return;
    final router = GoRouter.of(context);
    if (WaxHistory.of(router)?.stepping ?? false) return;
    _left = true;
    router.leave(fallback: router.declaredParentOf(widget.at) ?? WaxRoute.home);
  }
}

/// A form typed for one connection is not the next one's. The connect
/// screen is pushed over sign-in and setup, so they outlive an adopted
/// address; each adoption, of the same address too, builds [child] afresh.
class _PerServer extends ConsumerWidget {
  const _PerServer({required this.child});

  final Widget child;

  @override
  Widget build(BuildContext context, WidgetRef ref) => KeyedSubtree(
    key: ValueKey(ref.watch(serverAdoptionsProvider)),
    child: child,
  );
}

/// Locations that do not need a session: the auth surfaces themselves.
final publicRoutes = <RouteBase>[
  GoRoute(
    path: WaxRoute.serverConnect,
    builder: (context, state) => const ConnectServerScreen(),
  ),
  GoRoute(
    path: WaxRoute.login,
    builder: (context, state) => const _PerServer(child: LoginScreen()),
  ),
  GoRoute(
    path: WaxRoute.setup,
    builder: (context, state) => const _PerServer(child: SetupScreen()),
  ),
  GoRoute(
    path: WaxRoute.join,
    builder: (context, state) => const _PerServer(child: JoinScreen()),
  ),
];

/// Everything behind the session, listed apart from the shell route that
/// wraps it so widget tests can mount one screen over the same table.
///
/// A function rather than a list: every branch mints a navigator key and
/// the shell route holds state of its own, so a value held in a top-level
/// final would hand one router's navigation state to the next.
///
/// The shape is what makes the address bar follow a destination. Each
/// domain gets a branch, so its stack survives a trip to another one, and
/// everything that is not a domain shares the last branch: a settings
/// visit must not become what the Home tab restores. Locations that only
/// make sense on top of what is already there - the player, a computed
/// track list, a remote session - are declared outside the shell, on the
/// signed-in navigator, so they cover the chrome and back closes them.
///
/// Every branch is declared whether or not its tab is drawn: the branch
/// index is `goBranch`'s contract, so a branch that came and went with a
/// count would renumber the ones after it. A destination whose tab is not
/// drawn (podcasts, on a server that turns them off) keeps its routes,
/// which is also what keeps a shared link into one working.
List<RouteBase> shellRoutes() => <RouteBase>[
  StatefulShellRoute(
    navigatorContainerBuilder: _branchStack,
    builder: (context, state, navigationShell) =>
        AdaptiveShell(shell: navigationShell, location: state.uri.path),
    branches: <StatefulShellBranch>[
      StatefulShellBranch(
        observers: <NavigatorObserver>[PageRoutes()],
        routes: <RouteBase>[
          GoRoute(
            path: WaxRoute.home,
            builder: (context, state) => const HomeScreen(),
          ),
        ],
      ),
      // Music: the hub, an index per dimension, and a listing per bucket.
      // Every segment is a literal, so nothing here is ambiguous with
      // `/music/tracks` and no route has to be declared before another to
      // win a match.
      StatefulShellBranch(
        observers: <NavigatorObserver>[PageRoutes()],
        routes: <RouteBase>[
          GoRoute(
            path: WaxRoute.music,
            builder: (context, state) => const MusicHubScreen(),
            routes: <RouteBase>[
              GoRoute(path: 'tracks', builder: _tracksScreen),
              for (final dimension in MusicDimension.values)
                _musicIndexRoute(dimension),
            ],
          ),
        ],
      ),
      StatefulShellBranch(
        observers: <NavigatorObserver>[PageRoutes()],
        routes: <RouteBase>[
          GoRoute(
            path: WaxRoute.podcasts,
            builder: (context, state) => const PodcastsScreen(),
            routes: <RouteBase>[
              GoRoute(
                path: ':pid',
                builder: (context, state) =>
                    ShowScreen(pid: state.pathParameters['pid']!),
                routes: <RouteBase>[
                  GoRoute(
                    path: 'episodes/:episodePid',
                    builder: (context, state) => EpisodeScreen(
                      pid: state.pathParameters['episodePid']!,
                      showPid: state.pathParameters['pid']!,
                    ),
                  ),
                ],
              ),
            ],
          ),
          // The same episode with no show around it, for a caller that
          // has only a pid: a search hit, and a link minted before the
          // show moved into the path. It resolves to the screen and
          // leaves to the hub, which is the honest answer when nothing
          // names an ancestor.
          GoRoute(
            path: '${WaxRoute.episodePrefix}:pid',
            builder: (context, state) =>
                EpisodeScreen(pid: state.pathParameters['pid']!),
          ),
        ],
      ),
      // Audiobooks: the hub, its indexes, and one book beneath it. Its
      // own branch now that there is a hub to send anyone to; before this
      // the book hung off home, so opening one from the library grid lit
      // Home.
      StatefulShellBranch(
        observers: <NavigatorObserver>[PageRoutes()],
        routes: <RouteBase>[
          GoRoute(
            path: WaxRoute.books,
            builder: (context, state) => const BooksScreen(),
            routes: <RouteBase>[
              // Declared ahead of ':pid' so the literal wins the match.
              GoRoute(
                path: 'series',
                builder: (context, state) => const BookSeriesIndexScreen(),
                routes: <RouteBase>[
                  GoRoute(
                    path: ':pid',
                    builder: (context, state) =>
                        BookSeriesScreen(pid: state.pathParameters['pid']!),
                  ),
                ],
              ),
              for (final dimension in BookDimension.values)
                _bookIndexRoute(dimension),
              GoRoute(
                path: ':pid',
                builder: (context, state) =>
                    BookScreen(pid: state.pathParameters['pid']!),
              ),
            ],
          ),
        ],
      ),
      StatefulShellBranch(
        observers: <NavigatorObserver>[PageRoutes()],
        routes: <RouteBase>[
          GoRoute(
            path: WaxRoute.radio,
            builder: (context, state) => const RadioScreen(),
            routes: <RouteBase>[
              GoRoute(
                path: 'saved',
                builder: (context, state) => const RadioSavedScreen(),
              ),
            ],
          ),
        ],
      ),
      // Everything that is not a domain. Nothing calls `goBranch` on this
      // one - its destinations are reached by location - so it needs no
      // root of its own.
      StatefulShellBranch(
        observers: <NavigatorObserver>[PageRoutes()],
        routes: <RouteBase>[
          // Search is here rather than in a domain because it is over all
          // of them: leaving it must not rewrite the stack of whichever
          // one the visitor came from.
          GoRoute(
            path: WaxRoute.search,
            builder: (context, state) => SearchScreen(
              initialQuery:
                  state.uri.queryParameters[WaxRoute.searchParam] ?? '',
            ),
          ),
          GoRoute(
            path: WaxRoute.playlists,
            builder: (context, state) => const PlaylistsScreen(),
            routes: <RouteBase>[
              // Declared ahead of ':pid' so the literal wins the match.
              GoRoute(
                path: 'rules',
                redirect: _requires<RuleDraftArgs>(WaxRoute.playlists),
                builder: _ruleDraft,
              ),
              GoRoute(
                path: ':pid',
                builder: (context, state) =>
                    PlaylistScreen(pid: state.pathParameters['pid']!),
                routes: <RouteBase>[
                  GoRoute(
                    path: 'edit',
                    redirect: (context, state) => state.extra is Playlist
                        ? null
                        : WaxRoute.playlist(state.pathParameters['pid']!),
                    builder: _ruleEdit,
                  ),
                ],
              ),
            ],
          ),
          GoRoute(
            path: WaxRoute.stats,
            builder: (context, state) => const StatsScreen(),
            routes: <RouteBase>[
              GoRoute(
                path: 'log',
                builder: (context, state) => const ListenLogScreen(),
              ),
              GoRoute(
                path: 'year',
                builder: (context, state) => const YearInReviewScreen(),
              ),
            ],
          ),
          // Native only in the chrome, but declared here regardless:
          // the screen reports an empty store on the web build rather
          // than 404ing a link somebody pasted from their phone.
          GoRoute(
            path: WaxRoute.downloads,
            builder: (context, state) => const DownloadsScreen(),
          ),
          GoRoute(
            path: WaxRoute.settings,
            builder: (context, state) => const SettingsScreen(),
            routes: <RouteBase>[
              // Ahead of the pattern below, which would otherwise match
              // "about" as a section segment and redirect it away.
              GoRoute(
                path: 'about',
                builder: (context, state) => const AboutScreen(),
                routes: <RouteBase>[
                  GoRoute(
                    path: 'defects',
                    builder: (context, state) => const DefectLogScreen(),
                  ),
                ],
              ),
              // Also ahead of the pattern: "shares" is a literal segment,
              // not a section name.
              GoRoute(
                path: 'shares',
                builder: (context, state) => const SharesScreen(),
              ),
              GoRoute(
                path: ':section',
                // An unknown segment lands on the settings home rather
                // than on a blank section: the segments are a closed set,
                // so anything else is a typo or a link from a build that
                // named its sections differently.
                redirect: (context, state) =>
                    SettingsSection.bySegment(
                          state.pathParameters['section'] ?? '',
                        ) ==
                        null
                    ? WaxRoute.settings
                    : null,
                builder: (context, state) => SettingsSectionScreen(
                  section: SettingsSection.bySegment(
                    state.pathParameters['section']!,
                  )!,
                  // A settings search result names the row it found, so
                  // arriving lands on it rather than at the top of a long
                  // section. User input in a URL: an id no section draws
                  // is ignored rather than refused or redirected.
                  setting: state.uri.queryParameters[WaxRoute.settingParam],
                ),
              ),
            ],
          ),
          GoRoute(
            path: WaxRoute.uploads,
            builder: (context, state) => const UploadsScreen(),
          ),
          GoRoute(
            path: WaxRoute.tasks,
            builder: (context, state) => const TasksScreen(),
          ),
          GoRoute(
            path: WaxRoute.notifications,
            builder: (context, state) => const NotificationsScreen(),
          ),
          // A shell, so one ReviewSurface spans both locations and the
          // queue keeps its rows, its scroll, and its cursor when an
          // entry opens beside it, and comes back to them where the entry
          // took its place. Nested routes would stack a second surface
          // over the first.
          //
          // The surface draws both locations, so the shell's own navigator
          // holds empty pages, but it is mounted: go_router's back walks
          // the navigator of every shell in the location, and one never
          // built throws there, which Flutter answers by leaving the app
          // (a back press with a menu open over the surface). Out of
          // sight, and out of focus: a navigator asks for focus as it
          // mounts, which would leave the surface's own keys none.
          ShellRoute(
            observers: <NavigatorObserver>[PageRoutes()],
            builder: (context, state, child) => Stack(
              fit: StackFit.passthrough,
              children: <Widget>[
                ReviewSurface(openEntryId: _reviewEntryOf(state.uri.path)),
                Offstage(child: ExcludeFocus(child: child)),
              ],
            ),
            routes: <RouteBase>[
              GoRoute(path: WaxRoute.review, pageBuilder: _reviewPlace),
              GoRoute(
                path: '${WaxRoute.review}/:entryId',
                pageBuilder: _reviewPlace,
              ),
            ],
          ),
          // Where the queue used to live. Redirects rather than 404s:
          // the web build puts locations in the URL, so every link
          // minted while it was a console section is somebody's
          // bookmark, and an entry's own location is what the console
          // and the bell both handed out.
          GoRoute(
            path: WaxRoute.legacyReview,
            redirect: (context, state) => WaxRoute.review,
          ),
          GoRoute(
            path: '${WaxRoute.legacyReview}/:entryId',
            redirect: (context, state) =>
                WaxRoute.reviewEntry(state.pathParameters['entryId']!),
          ),
          // A computed track list (an instant mix, a similar-tracks
          // answer). In the shell, not an overlay: play starts in the
          // dock now, so the surface a mix lands on has to keep the
          // deck bar - an over-chrome list would leave audio running
          // with no transport in sight. Still pushed with its payload;
          // arriving bare is sent home by the redirect.
          GoRoute(
            path: WaxRoute.tracks,
            redirect: _requires<TrackListArgs>(WaxRoute.home),
            builder: _trackList,
          ),
          // One location, one editor per pid kind. An album opens the
          // release workbench - its identity is entity-scoped and its
          // members are what a bulk edit reaches - an artist or
          // release-group pid opens its entity editor, and an item
          // opens its own; sharing the location keeps "edit this" one
          // link rather than four a caller has to know how to pick
          // between. Any other prefix is nothing this location can
          // edit.
          GoRoute(
            path: '/metadata/:pid',
            builder: (context, state) {
              final pid = state.pathParameters['pid']!;
              const itemPrefixes = ['tr-', 'ep-', 'bk-'];
              // Keyed by pid: go_router keys the page by the route
              // pattern, so a `go` from one item's editor to another's
              // (the player's Edit metadata does exactly this) reuses
              // the page - and without the key, the State under it,
              // carrying the first item's staged draft onto the second.
              if (pid.startsWith('al-')) {
                return ReleaseWorkbench(key: ValueKey(pid), pid: pid);
              }
              if (pid.startsWith('ar-')) {
                return EntityEditorScreen(
                  key: ValueKey(pid),
                  entity: EditableEntity.artist,
                  pid: pid,
                );
              }
              if (pid.startsWith('rg-')) {
                return EntityEditorScreen(
                  key: ValueKey(pid),
                  entity: EditableEntity.releaseGroup,
                  pid: pid,
                );
              }
              if (itemPrefixes.any(pid.startsWith)) {
                return MetadataScreen(key: ValueKey(pid), pid: pid);
              }
              return const _NotFoundScreen();
            },
          ),
          // The admin console. One nested shell around every `/admin`
          // location, so the section list keeps its place across a move
          // between sections and each screen only has to be a page.
          // Nested rather than a branch of its own: the console is not a
          // domain, and everything that is not a domain shares the last
          // branch so a visit here never rewrites the stack a tab
          // restores.
          ShellRoute(
            observers: <NavigatorObserver>[PageRoutes()],
            pageBuilder: (context, state, child) => _NestedShellPage<void>(
              key: state.pageKey,
              name: state.name ?? state.path,
              arguments: <String, String>{
                ...state.pathParameters,
                ...state.uri.queryParameters,
              },
              restorationId: state.pageKey.value,
              child: AdminConsole(
                location: state.uri.path,
                query: state.uri.query,
                child: ShellMessageNest(child: child),
              ),
            ),
            routes: <RouteBase>[
              GoRoute(
                path: WaxRoute.admin,
                builder: (context, state) => const AdminDashboardScreen(),
              ),
              GoRoute(
                path: WaxRoute.libraries,
                builder: (context, state) => const LibrariesScreen(),
              ),
              GoRoute(
                path: WaxRoute.genres,
                builder: (context, state) => const GenreTreeScreen(),
              ),
              GoRoute(
                path: WaxRoute.health,
                builder: (context, state) => const HealthScreen(),
                routes: <RouteBase>[
                  GoRoute(
                    path: ':rule',
                    builder: (context, state) =>
                        HealthIssuesScreen(rule: state.pathParameters['rule']!),
                  ),
                ],
              ),
              GoRoute(
                path: WaxRoute.diagnostics,
                builder: (context, state) => const DiagnosticsScreen(),
              ),
              GoRoute(
                path: WaxRoute.organize,
                // User input in a URL: a value it does not name opens the
                // screen without a dry run.
                builder: (context, state) => OrganizeScreen(
                  previewOnOpen:
                      state.uri.queryParameters[WaxRoute
                          .organizePreviewParam] ==
                      WaxRoute.organizeOwnProfiles,
                ),
              ),
              GoRoute(
                path: WaxRoute.adminEnrichment,
                builder: (context, state) => const EnrichmentScreen(),
              ),
              GoRoute(
                path: WaxRoute.people,
                // User input in a URL: a section it does not name opens
                // them all.
                builder: (context, state) => PeopleScreen(
                  show: PeopleShow.fromQuery(
                    state.uri.queryParameters[WaxRoute.peopleShowParam],
                  ),
                ),
                routes: <RouteBase>[
                  GoRoute(
                    path: 'edit',
                    redirect: _requires<PersonEditArgs>(WaxRoute.people),
                    builder: _personEdit,
                  ),
                ],
              ),
              GoRoute(
                path: WaxRoute.adminShares,
                builder: (context, state) => const AdminSharesScreen(),
              ),
              GoRoute(
                path: WaxRoute.adminSettings,
                builder: (context, state) => const ServerSettingsScreen(),
              ),
              GoRoute(
                path: WaxRoute.adminNotifications,
                builder: (context, state) => const AdminNotificationsScreen(),
              ),
              GoRoute(
                path: WaxRoute.schedules,
                builder: (context, state) => const SchedulesScreen(),
              ),
              GoRoute(
                path: WaxRoute.audit,
                builder: (context, state) => const AuditScreen(),
              ),
              GoRoute(
                path: WaxRoute.backups,
                builder: (context, state) => const BackupsScreen(),
              ),
              GoRoute(
                path: WaxRoute.trash,
                builder: (context, state) => const TrashScreen(),
              ),
              GoRoute(
                path: WaxRoute.migrate,
                builder: (context, state) => const MigrateScreen(),
              ),
            ],
          ),
        ],
      ),
    ],
  ),
  // Overlays. Pushed onto the signed-in navigator, so they sit over the
  // chrome and over whichever branch is showing; each carries a payload
  // or is a view of what is playing, so none of them belongs in the
  // address bar and every one resolves to something real when typed.
  GoRoute(
    path: WaxRoute.nowPlaying,
    builder: (context, state) => const PlayerScreen(),
  ),
  GoRoute(
    path: WaxRoute.queue,
    builder: (context, state) => const QueueScreen(),
  ),
  GoRoute(
    path: WaxRoute.visualizer,
    builder: (context, state) => const VisualizerScreen(),
  ),
  GoRoute(
    path: WaxRoute.carMode,
    builder: (context, state) => const CarModeScreen(),
  ),
  // A view of the session this client is driving elsewhere, so it carries
  // no payload: which session that is lives in the controller the deck bar
  // reads too, which is what lets the bar keep following a session after
  // this screen is left. Arriving with none is sent home by the session
  // redirect, which is the one that can read a provider. Still pushed
  // rather than gone to: nothing about "the session I am controlling" is
  // in a URL a stranger could open.
  GoRoute(
    path: WaxRoute.remote,
    builder: (context, state) => const RemoteControlScreen(),
  ),
];

/// go_router's indexed stack of branches, with the hidden ones kept out
/// of hero flights: each branch's top screen draws the shell's message
/// bar, a hero, and two of one hero in a route is an error. A nest, so a
/// branch's screen is in front only while the shell's page is.
Widget _branchStack(
  BuildContext context,
  StatefulNavigationShell shell,
  List<Widget> branches,
) => ShellMessageNest(
  child: IndexedStack(
    index: shell.currentIndex,
    children: <Widget>[
      for (final (index, branch) in branches.indexed)
        Offstage(
          offstage: index != shell.currentIndex,
          child: TickerMode(
            enabled: index == shell.currentIndex,
            child: HeroMode(
              enabled: index == shell.currentIndex,
              child: branch,
            ),
          ),
        ),
    ],
  ),
);

/// The page of a shell nested in a branch, the admin console's.
///
/// Flutter counts the top screen of a nested navigator in every flight
/// that passes over it, even while a screen covers the shell's page, and
/// two copies of the message bar in one flight are an error. So while
/// covered the page is out of the flights of the navigators around it.
/// Its own navigator's flights start inside the page, past the guard, so
/// a screen pushed over the console takes the bar with it and gives it
/// back as it is popped.
class _NestedShellPage<T> extends MaterialPage<T> {
  const _NestedShellPage({
    required super.child,
    super.key,
    super.name,
    super.arguments,
    super.restorationId,
  });

  @override
  Route<T> createRoute(BuildContext context) => _NestedShellRoute<T>(this);
}

class _NestedShellRoute<T> extends PageRoute<T>
    with MaterialRouteTransitionMixin<T> {
  _NestedShellRoute(_NestedShellPage<T> page)
    : super(settings: page, allowSnapshotting: page.allowSnapshotting);

  _NestedShellPage<T> get _page => settings as _NestedShellPage<T>;

  @override
  Widget buildContent(BuildContext context) => _page.child;

  @override
  bool get maintainState => _page.maintainState;

  @override
  bool get fullscreenDialog => _page.fullscreenDialog;

  @override
  bool get includeRouteSemantics => _page.includeRouteSemantics;

  @override
  String get debugLabel => '${super.debugLabel}(${_page.name})';

  @override
  Widget buildTransitions(
    BuildContext context,
    Animation<double> animation,
    Animation<double> secondaryAnimation,
    Widget child,
  ) => HeroMode(
    enabled: ModalRoute.isCurrentOf(context) ?? true,
    child: super.buildTransitions(
      context,
      animation,
      secondaryAnimation,
      child,
    ),
  );
}

/// Wraps every signed-in screen, so the machinery that belongs to a
/// session lives exactly as long as the session does.
///
/// The sync engine (or the web invalidation listener) starts when this
/// mounts and stops when the auth redirect replaces it with the login
/// screen; share-sheet payloads and queue persistence land here for the
/// same reason.
class _SignedInScope extends ConsumerWidget {
  const _SignedInScope({required this.child});

  final Widget child;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    // What the next session waits on before it shows.
    ref.watch(signedInScreensProvider);
    ref.watch(syncBinderProvider);
    ref.watch(queuePersistenceProvider);
    ref.watch(queueRefillProvider);
    // The notifier rather than its state: this scope is the whole signed
    // -in tree, and rebuilding it every time a continuation appends
    // would be a rebuild of the app per mix.
    ref.watch(queueContinuationProvider.notifier);
    // What the lock screen, the head unit, MPRIS, and the Windows
    // transport controls all say. Here rather than
    // beside the deck bar: those surfaces are what somebody looks at
    // with the app minimized, which is exactly when no bar is built.
    // Not where registration failed: the feed would build a queue per
    // track change for a holder nothing can read.
    if (ref.watch(mediaSessionProvider).live) {
      ref.watch(mediaSessionFeedProvider);
    }
    // The desktop tray and the Discord status, for the same reason.
    // Mounted rather than merely guarded inside: off the desktops
    // neither has anything to talk to, and leaving them there is a set
    // of listeners that exist to read three providers and return. The
    // window title is the same, wherever a window has one to set: the
    // desktops and a browser tab.
    final desktop = ref.watch(desktopProvider);
    if (kIsWeb || desktop) ref.watch(windowTitleBinderProvider);
    if (desktop) {
      ref.watch(trayBinderProvider);
      ref.watch(discordPresenceProvider);
    }
    // The bell promises what this client saw while it was running, so it
    // collects for as long as the session does. Watched from the bell
    // instead it would collect only once a tab had been built, which a
    // cold arrival on a deep link never does - and which of the two you
    // got would be decided by a rendering detail.
    ref.watch(notificationsBinderProvider);
    // Same session scope, same reason: a role granted while somebody is
    // looking at the app has to reach the gates that hide Server
    // settings, and a screen that mounted the listener would only hear
    // about it once somebody happened to open that screen.
    ref.watch(accountBinderProvider);
    // Same reasoning: whoever asked for finished episodes to clear
    // themselves did it to stop visiting the downloads screen.
    ref.watch(downloadsTidyBinderProvider);
    // The notifier, not its state: playback has to be listening to the
    // queue for the whole session, but what it is playing changes
    // constantly and nothing under here should rebuild for that. The
    // autoplay gate is here for the other half of that reason: it has to
    // be listening before the refusal it exists to catch, and the deck
    // bar it feeds is mounted only once there is something to show.
    ref.watch(nowPlayingProvider.notifier);
    ref.watch(autoplayBlockedProvider.notifier);
    // What the web build says on its way out. A no-op everywhere else,
    // where a closing window and a swiped-away task both get to run
    // ordinary code; a browser tab gets none, so the last checkpoint
    // and the listen report have to leave as beacons instead.
    ref.watch(pageExitBinderProvider);
    // Around everything signed in, including the pushed overlays: being
    // left alone on the queue screen is being left alone.
    //
    // Desktop only, and mounted rather than merely guarded inside: on a
    // phone or a browser tab the watcher can never fire, and leaving it
    // there is a five-minute timer, a pointer listener over every screen
    // and a global keyboard handler, all to read three providers and
    // return. The platform does not change under a running app; the
    // setting does, and that one is checked when the timer fires.
    // A nest: a dialog opens on the root navigator and leaves every route
    // here current, so this is what tells a screen it is covered.
    final gated = ShareIntakeGate(
      child: DownloadNoticeRationale(child: ShellMessageNest(child: child)),
    );
    final watched = ref.watch(desktopProvider)
        ? IdleVisualizer(child: gated)
        : gated;
    // Here rather than in the shell: the overlays are pushed onto this
    // navigator, so a map inside the shell would be their sibling and
    // dead on the player, the queue, and car mode.
    return CommandShortcuts(
      child: ShellMessageHost(
        // No flight crosses the session's edge: the root navigator's
        // would count the copy of a message on an overlay and on the
        // covered page under it as two.
        child: HeroMode(enabled: false, child: watched),
      ),
    );
  }
}

/// A location the app has no screen for: a stale bookmark, a typo in
/// the fragment, a link from a newer build.
class _NotFoundScreen extends StatelessWidget {
  const _NotFoundScreen();

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return WaxScaffold(
      title: l10n.shellNotFoundTitle,
      largeTitle: false,
      onBack: () => context.back(),
      backSemanticsId: SemanticsIds.navBack,
      slivers: <Widget>[
        SliverFillRemaining(
          hasScrollBody: false,
          child: EmptyState(
            title: l10n.shellNotFoundBody,
            actionLabel: l10n.shellNotFoundAction,
            onAction: () => context.go(WaxRoute.home),
          ),
        ),
      ],
    );
  }
}
