import 'dart:async';

import 'package:flutter/foundation.dart' show SynchronousFuture;
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../books/book_dimension.dart';
import '../library/list_order.dart' show ListOrder;
import '../music/music_controllers.dart';
import '../settings/settings_registry.dart';
import 'navigation_history.dart';

/// Every canonical location in the app, in one place.
///
/// Screens never type a path literal: they call these constants and
/// builders, so renaming a route is a single edit and the compiler finds
/// the callers. Paths follow the route map in the UI plan, and the web
/// build puts them in the path rather than the fragment
/// (`useWaxUrlStrategy`), so a location reads as
/// `/podcasts/pc-...` in the address bar and is the same string a
/// stranger can open.
abstract final class WaxRoute {
  /// The signed-in landing surface (the library grid today).
  static const home = '/';

  static const login = '/login';
  static const setup = '/setup';

  /// Where somebody new comes in, by invite or request. An invite's link
  /// and a request's status link are this location with the secret in the
  /// fragment, which the page takes out of the address as it loads.
  static const join = '/join';

  /// The pre-login server-address screen, native only: the web build
  /// talks to its own origin and never sees it.
  static const serverConnect = '/connect';

  /// The screens outside a session. The auth redirect bounces a signed-in
  /// session away from all of them, but [join] while it has a link in hand.
  static const authLocations = {login, setup, join, serverConnect};

  /// Query parameter carrying the location a signed-out visitor asked
  /// for, so the deep link survives the trip through the login form.
  static const fromParam = 'from';

  /// [page], one of [authLocations], for a visitor headed for [from].
  static String outside(String page, {String? from}) => Uri(
    path: page,
    queryParameters: from == null ? null : {fromParam: from},
  ).toString();

  /// One search over everything the caller can see. The query is in the
  /// URL, so a result set is a link.
  static const search = '/search';
  static const searchParam = 'q';

  static String searchFor(String query) => Uri(
    path: search,
    queryParameters: query.isEmpty ? null : {searchParam: query},
  ).toString();

  /// The music domain: a hub, an index per dimension, and a listing per
  /// bucket. Every one of them is a place a stranger can open.
  static const music = '/music';
  static const musicTracks = '$music/tracks';

  /// [musicTracks] in [order] whatever the account keeps for the list,
  /// which opening it leaves alone. The same page under a query, so it is
  /// gone to like the bare one.
  static String musicTracksIn(ListOrder order) =>
      '$musicTracks?$sortParam=${order.name}';

  /// The query parameter [musicTracksIn] carries the order in.
  static const sortParam = 'sort';

  /// What the library took in last, audiobooks among it: what stands behind
  /// Home's shelf of that, where [musicTracksIn] stands behind Music's.
  static const recentlyAdded =
      '$musicTracks?$sortParam=added&$scopeParam=$wholeLibraryScope';

  static String musicIndex(MusicDimension dimension) =>
      '$music/${dimension.segment}';

  /// One bucket's listing. [segment] is the handle
  /// [musicBucketSegment] mints: an `ar-`/`al-` pid where the bucket is
  /// an entity, the bucket key otherwise, and [musicUnknownSegment] for
  /// the bucket a dimension is absent from.
  /// Encoded, though the four shipped dimensions never need it: their
  /// handles are prefixed ULIDs, digits, and the unknown sentinel. The
  /// endpoint enumerates `kind` and `tag.<KEY>` too, whose keys are free
  /// text, and a helper that is safe only for its current callers is a
  /// trap for the next one.
  ///
  /// A `/music` listing lists music. [wholeLibrary] is for a link whose
  /// medium is unknown (a health fold, the editor's door for an item that
  /// is not a track): the location says so, so a stranger opening it gets
  /// the same list.
  static String musicBucket(
    MusicDimension dimension,
    String segment, {
    bool wholeLibrary = false,
  }) {
    final path = '${musicIndex(dimension)}/${Uri.encodeComponent(segment)}';
    return wholeLibrary ? '$path?$scopeParam=$wholeLibraryScope' : path;
  }

  /// The query a listing's location states its scope in, and the value
  /// that names the whole library.
  static const scopeParam = 'in';
  static const wholeLibraryScope = 'library';

  /// Everything one artist plays on, as a list rather than as a screen
  /// about them. Its own location beneath the artist, because the
  /// artist's own is their screen: a stranger opening this gets the
  /// list, which is what the "Show all" above it promises.
  static String artistTracks(String pid) =>
      '${musicBucket(MusicDimension.artists, pid)}/tracks';

  static const playlists = '/playlists';

  /// Rule editor in create mode. Declared ahead of [playlist] so the
  /// literal wins over the `:pid` pattern.
  static const playlistRules = '$playlists/rules';
  static String playlist(String pid) => '$playlists/$pid';
  static String playlistEdit(String pid) => '$playlists/$pid/edit';

  static const podcasts = '/podcasts';
  static String show(String pid) => '$podcasts/$pid';

  /// One episode, beneath the show it belongs to.
  ///
  /// The show is in the path because an episode's ancestry is real: a
  /// stranger opening this gets the episode with its show underneath, so
  /// back lands on the show from a shared link exactly as it does from a
  /// tap, and the address bar follows the hop. The flat location this
  /// replaced could only be pushed, because `go` would have built the
  /// hub beneath it and leaving an episode landed on a list of shows.
  static String showEpisode(String showPid, String pid) =>
      '${show(showPid)}/episodes/$pid';

  /// The same episode for a caller with no show in hand.
  ///
  /// Search hits carry a pid, a kind, and display text and nothing else,
  /// so this is the location they can build; it also keeps the links the
  /// flat route minted before the show moved into the path working. A
  /// screen opened here has no ancestry, so it is pushed and leaves to
  /// the hub. [showEpisode] is what every caller that knows the show
  /// uses.
  static const episodePrefix = '/episodes/';
  static String episode(String pid) => '$episodePrefix$pid';

  /// The audiobook domain: a hub, and one book beneath it. The book's
  /// declared parent is the hub, so it is gone to from there and pushed
  /// from anywhere else (a search hit, a home shelf).
  static const books = '/books';

  /// Where an item's kind is listed, told by its pid: for news of an item
  /// whose own page is gone.
  static String hubOf(String pid) => switch (pid.split('-').first) {
    'bk' => books,
    'ep' || 'pc' => podcasts,
    _ => music,
  };

  static String book(String pid) => '$books/$pid';

  /// The series index, and one series beneath it. Both are locations a
  /// stranger can open, gone to from their declared parents (the hub for
  /// the index, the index for a series) and pushed from anywhere else, as
  /// a book is.
  static const bookSeriesIndex = '$books/series';
  static String bookSeries(String pid) => '$bookSeriesIndex/$pid';

  /// The authors or genres index, and one bucket beneath it, routed as
  /// the series ones are: gone to from the declared parent (the hub for
  /// an index, the index for a bucket) and pushed from anywhere else.
  /// [segment] is the handle [musicBucketSegment] mints for the
  /// dimension behind it.
  static String bookIndex(BookDimension dimension) =>
      '$books/${dimension.segment}';
  static String bookBucket(BookDimension dimension, String segment) =>
      '${bookIndex(dimension)}/${Uri.encodeComponent(segment)}';

  static const radio = '/radio';

  /// Songs kept off the air. A location a stranger can open and get
  /// their own list, like `/queue`, so it is gone to rather than pushed,
  /// and its declared parent is the hub it is reached from.
  static const radioSaved = '$radio/saved';

  /// What this device holds offline. Native only: the web build has no
  /// download manager, so the destination is not offered there.
  static const downloads = '/downloads';

  static const stats = '/stats';
  static const listenLog = '$stats/log';
  static const yearInReview = '$stats/year';

  /// A computed list of tracks (an instant mix, a similar-tracks answer).
  static const tracks = '/tracks';

  /// The full player: a view of whatever is playing, so it needs no
  /// payload and a reload lands back on it. Modal over whatever is
  /// underneath.
  static const nowPlaying = '/now-playing';

  /// The queue, full screen. A view of live state like the player, and
  /// modal for the same reason: below sidebar width there is no panel to
  /// put it in, and back closes it onto what was underneath.
  static const queue = '/queue';

  /// The track drawn large, and the player at arm's length. Views of
  /// what is playing like [nowPlaying], and declared for the same
  /// reason: each is a whole surface with a way out, reachable from a
  /// menu today and from the command palette next, and neither is a
  /// place a stranger's link can put somebody.
  static const visualizer = '/visualizer';
  static const carMode = '/car';

  /// Controlling a Connect session on another endpoint.
  static const remote = '/remote';

  /// Settings, and one location per section. A section is a place a
  /// stranger can open, so "it is under Playback" is a link rather than
  /// a set of directions.
  static const settings = '/settings';

  /// A section, optionally naming the setting inside it the reader is
  /// being taken to.
  ///
  /// The setting rides as a query parameter rather than a second path
  /// segment: the `:section` route keeps its shape, and the location
  /// stays something a stranger can open - which is why a search result
  /// still `go`es rather than pushing. An id no section draws lands at
  /// the top of the section and says nothing, the way an anchor nobody
  /// declared does on the web.
  static String settingsSection(SettingsSection section, {String? setting}) {
    final at = '$settings/${section.segment}';
    return setting == null || setting.isEmpty
        ? at
        : '$at?$settingParam=${Uri.encodeQueryComponent(setting)}';
  }

  /// The query parameter [settingsSection] carries a setting id in.
  static const settingParam = 'setting';

  /// What this build is and what it is talking to. A location like any
  /// other section: a stranger opening it gets the page. Declared ahead
  /// of the `:section` pattern in the table so the literal wins over it.
  static const settingsAbout = '$settings/about';

  /// What the app caught and nobody saw. Beneath About because that is
  /// where a bug report is assembled, and a location rather than a push
  /// for the same reason About is one: somebody being asked for it can
  /// be sent straight here.
  static const settingsDefects = '$settingsAbout/defects';

  /// The caller's public links, beneath settings.
  ///
  /// Its ancestry is real: it is opened from the Account section's own
  /// row and nowhere else, so a stranger arriving here gets the page with
  /// settings underneath and back lands where the tap came from. It was
  /// declared beside settings before that, which is why it could only be
  /// pushed. Declared ahead of the `:section` pattern so the literal wins
  /// over it, the same way [settingsAbout] is.
  static const shares = '$settings/shares';

  /// The upload sessions list. No longer a nav destination: adding audio
  /// is the + control on the screen somebody is already on, and this is
  /// the oversight surface behind it - reached from a notification about
  /// an upload and from a review entry's own origin line. Still a
  /// location a stranger can open, which is what keeps both links
  /// working.
  static const uploads = '/uploads';

  /// Background tool tasks. Not under [admin]: whoever starts a task is
  /// offered this list by the snackbar that starts it, and uploading
  /// and acquiring are not administrator-only.
  static const tasks = '/tasks';

  /// What happened, and how this account is told about it. The bell is
  /// the quick peek at the first half; this is the surface that holds
  /// both, so "turn that off" is somewhere to go rather than a setting
  /// to hunt for.
  static const notifications = '/notifications';

  /// The queue of imports waiting on a decision. Its own location rather
  /// than a console section: an uploader sees their own entries here,
  /// which is not administration, and the screen an administrator opens
  /// daily should not be a level deeper than the ones they open monthly.
  static const review = '/review';
  static String reviewEntry(String entryId) => '$review/$entryId';

  /// Where the queue was declared while it was a console section. Kept
  /// because every console location is shareable and the web build puts
  /// it in the URL, so links minted then are somebody's bookmarks; the
  /// router answers both with a redirect onto [review]. Nothing builds
  /// one - it is here rather than in the table for the same reason
  /// [episodePrefix] is: a location this app used to mint is still a
  /// location, and they live in one place.
  static const legacyReview = '/admin/review';

  /// Preserved deep link into the metadata editor.
  static const metadataPrefix = '/metadata/';
  static String metadata(String pid) => '$metadataPrefix$pid';

  /// Administration: the admin console, and one location per section.
  /// Still no role redirect on these paths - a redirect would answer a
  /// pasted link by silently landing somebody somewhere else, which
  /// reads as a broken link rather than as a refusal. The console frame
  /// refuses in its own build instead, with an `EmptyState` that says so
  /// and a way back, so the location keeps its meaning for the account
  /// that shares it and stops offering panels that all 403 to the one
  /// that follows it.
  ///
  /// Every one of these is a place a stranger can open, which is what
  /// makes "it is under Backups" a link rather than a set of directions;
  /// the console frame wraps them all, so a section opened cold arrives
  /// with its own navigation around it.
  static const admin = '/admin';
  static const libraries = '$admin/libraries';
  static const genres = '$admin/genres';
  static const health = '$admin/health';
  static String healthRule(String rule) => '$health/$rule';
  static const diagnostics = '$admin/diagnostics';
  static const organize = '$admin/organize';

  /// [organize] with a dry run of each library's own profile under way as
  /// it opens: where the path rule's fix sends an administrator. A query
  /// rather than a path segment, so the one route answers both.
  static const organizePreviewOwn =
      '$organize?$organizePreviewParam=$organizeOwnProfiles';

  /// The query parameter [organizePreviewOwn] carries, and its value.
  static const organizePreviewParam = 'preview';
  static const organizeOwnProfiles = 'own';
  static const people = '$admin/people';

  /// [people] showing one of its sections alone, each a location of its
  /// own, so a reload or a copied link opens what is on screen. A query
  /// rather than a path segment, so the one route answers them all and
  /// `edit` keeps its place under it.
  static const peopleRequests = '$people?$peopleShowParam=requests';
  static const peopleInvites = '$people?$peopleShowParam=invites';
  static const peopleAccounts = '$people?$peopleShowParam=accounts';

  /// The query parameter the sections ride in.
  static const peopleShowParam = 'show';
  static const personEdit = '$people/edit';
  static const audit = '$admin/audit';

  /// Every account's share links, distinct from [shares], which is the
  /// caller's own: one is oversight, the other is a listener auditing
  /// what they published.
  static const adminShares = '$admin/shares';

  /// The server's own switches. Distinct from [settings], which is the
  /// listener's: one is what this instance does, the other is what this
  /// account prefers, and only administrators see the first.
  static const adminSettings = '$admin/settings';

  /// The server's notification destinations, distinct from the
  /// listener's own on the Integrations screen: one is where this
  /// instance reports operations events, the other is where an account
  /// asks to be told about its own.
  static const adminNotifications = '$admin/notifications';

  /// Where artwork, lyrics and details come from, and passes over the
  /// library that fill them.
  static const adminEnrichment = '$admin/enrichment';
  static const schedules = '$admin/schedules';
  static const backups = '$admin/backups';
  static const trash = '$admin/trash';
  static const migrate = '$admin/migrate';
}

/// Where an artist's card opens: the Books author page for an author
/// ([isAuthorOnly]), the music artist page otherwise.
String artistLocation(EntityCard card) => isAuthorOnly(card)
    ? WaxRoute.bookBucket(BookDimension.authors, card.pid)
    : WaxRoute.musicBucket(MusicDimension.artists, card.pid);

/// A computed track list, held in memory because the server does not
/// mint an id for it: a mix is an answer, not an entity.
class TrackListArgs {
  const TrackListArgs({
    required this.title,
    required this.basis,
    required this.items,
    required this.idPrefix,
    this.sourceLabel = '',
  });

  final String title;
  final MixBasis basis;
  final List<ItemSummary> items;
  final String idPrefix;

  /// What the queue records this list as: its own name, not [title],
  /// since a stored label outlives the language it was built in. Empty
  /// where the answer is not the thing it was computed from.
  final String sourceLabel;
}

/// The account an admin opened.
class PersonEditArgs {
  const PersonEditArgs({required this.user});

  final UserAccount user;
}

/// The name and visibility a smart playlist is about to be created with;
/// the rule editor owns creation because a smart playlist cannot exist
/// without a rule.
class RuleDraftArgs {
  const RuleDraftArgs({
    required this.name,
    this.description = '',
    required this.shared,
  });

  final String name;
  final String description;
  final bool shared;
}

/// Opening a pushed destination without stacking a second copy of it.
extension WaxPushOnce on GoRouter {
  /// Pushes [location] unless it is already the top of the stack.
  ///
  /// The deck bar's expand is one `onTap`, and a double click fires it
  /// twice: without this the second click pushes a second player over
  /// the first, and backing out once looks like nothing happened. An
  /// `onDoubleTap` recognizer is not the fix - it would introduce the
  /// disambiguation delay and swallow the first tap, trading a
  /// hit-testing bug for a latency one. Two taps firing the action twice
  /// is correct behaviour once the action is idempotent.
  ///
  /// The check reads the match stack rather than the reported URL,
  /// because go_router deliberately keeps imperative pushes out of that
  /// URL and `optionURLReflectsImperativeAPIs` is not the way
  /// back. The stack does carry them, and its top is the deepest match:
  /// a push merges into the signed-in shell's match, which keeps the
  /// location the shell was first opened at.
  void pushOnce(String location) {
    if (topLocation == location) return;
    unawaited(push<void>(location));
  }
}

/// The same on a context, for call sites that do not outlive it.
extension WaxPushOnceContext on BuildContext {
  void pushOnce(String location) => GoRouter.of(this).pushOnce(location);
}

/// The app's router, whose `go` asks a page it would take away with something
/// unsaved first, whoever goes: `context.go` lands here too. Where none holds
/// anything it goes in the same turn.
class WaxRouter extends GoRouter {
  WaxRouter({
    required List<RouteBase> routes,
    required GoRouterRedirect redirect,
    super.initialLocation,
    super.observers,
    super.refreshListenable,
    super.errorBuilder,
  }) : super.routingConfig(
         routingConfig: ValueNotifier(
           RoutingConfig(routes: routes, redirect: redirect),
         ),
       );

  @override
  void go(String location, {Object? extra}) {
    void move() => goUnasked(location, extra: extra);
    final history = WaxHistory.of(this);
    if (history == null || history.moving) return move();
    unawaited(history.whenLetGo(history.guardsOfGo(location), move));
  }
}

/// A `go` that asks no page, for a page leaving what is gone and for one
/// asked already.
extension WaxGoUnasked on GoRouter {
  /// Whether a `go` to [location] may be made: at once where it takes nothing
  /// unsaved away, else as the person says.
  Future<bool> mayGo(String location) async {
    final history = WaxHistory.of(this);
    return history == null ||
        await history.whenLetGo(history.guardsOfGo(location), () {});
  }

  void goUnasked(String location, {Object? extra}) =>
      routeInformationProvider.go(location, extra: extra);
}

/// Leaving a screen that can be arrived at directly.
extension WaxLeave on GoRouter {
  /// Pops when something is underneath, and goes to [fallback] when
  /// nothing is.
  ///
  /// A screen that finishes by removing itself (a deleted playlist, a
  /// remote session that ended) can be the only page on the stack when a
  /// visitor opened its link directly. Popping then throws, and leaving
  /// them staring at what they just deleted is not an answer either.
  ///
  /// [result] reaches a caller awaiting the push only through the pop
  /// branch, which is the only branch that can have one: a push always
  /// leaves a page underneath, so a pending push future implies this
  /// pops. The fallback branch runs exactly when nobody pushed.
  ///
  /// Done once the pop has landed, natively at once. On web a pop is the
  /// browser's back, which lands later, so a caller that moves on
  /// afterwards waits for it, or the landing undoes the move. Asked while
  /// a step is landing, it is read once that one has: the page it would
  /// pop may have gone with it (see [WaxHistory.popTurn]).
  Future<void> leave({String fallback = WaxRoute.home, Object? result}) {
    if (WaxHistory.of(this)?.popTurn(result) case final turn?) {
      return turn.then(
        (go) => go ? leave(fallback: fallback, result: result) : null,
      );
    }
    if (canPop()) return popPage(result);
    goUnasked(fallback);
    return SynchronousFuture<void>(null);
  }

  /// Pops the page on top, answering whoever awaits it with [result],
  /// and completes once the pop has landed. Through the history where
  /// there is one: on web a push's pop is the browser's back, so the
  /// browser keeps no entry for the page closed (see [WaxHistory.pop]).
  Future<void> popPage([Object? result]) {
    if (WaxHistory.of(this) case final history?) return history.pop(result);
    pop(result);
    return SynchronousFuture<void>(null);
  }
}

/// The same on a context, for call sites that do not outlive it.
extension WaxLeaveContext on BuildContext {
  Future<void> leave({String fallback = WaxRoute.home, Object? result}) =>
      GoRouter.of(this).leave(fallback: fallback, result: result);
}

/// What a leading arrow does: back to where the visitor was, and where
/// nothing is recorded, [WaxLeave.leave]: a pop when a page is under the
/// one on screen, else up to [fallback] (then the branch root, then home).
/// Under a router built without a history, a widget test's host, it is
/// [WaxLeave.leave] itself.
extension WaxBack on BuildContext {
  void back({String? fallback}) {
    final router = GoRouter.of(this);
    final history = WaxHistory.of(router);
    if (history != null) {
      history.back(fallback: fallback);
      return;
    }
    router.leave(fallback: fallback ?? WaxRoute.home);
  }

  /// Drops every visit at or beneath [location] from the history of the
  /// router in scope, for a screen about to leave an entity it deleted.
  void forget(String location) =>
      WaxHistory.of(GoRouter.of(this))?.forget(location);

  /// Puts [location] in place of the page on top: the same visit with
  /// another location, as a search refined, and on web the same browser
  /// entry. go_router reports a bare `replace` as a new entry, so browser
  /// back would walk every one; a report made under `Router.neglect`
  /// replaces the entry instead.
  void swap(String location) => Router.neglect(
    this,
    () => unawaited(GoRouter.of(this).replace<void>(location)),
  );

  /// The same for a page declared beneath another, which go_router reports a
  /// `replace` of at the other's address: a `go` that takes the place of the
  /// visit on screen, so back passes neither. The page is not asked.
  void goOver(String location) => Router.neglect(this, () {
    final router = GoRouter.of(this);
    final history = WaxHistory.of(router);
    history == null ? router.goUnasked(location) : history.goOver(location);
  });
}

/// Where a location sits in the route table.
extension WaxDeclaredParent on GoRouter {
  /// The page [location] is declared beneath: the match before its own.
  /// Null at the top of the table and for a location off it. Matched
  /// without the redirects, which say who may open a page, not where it
  /// is declared.
  String? declaredParentOf(String location) {
    final match = configuration.findMatch(Uri.parse(location));
    if (match.isError) return null;
    final pages = <RouteMatch>[];
    void walk(List<RouteMatchBase> matches) {
      for (final m in matches) {
        switch (m) {
          case ShellRouteMatch():
            walk(m.matches);
          case RouteMatch():
            pages.add(m);
        }
      }
    }

    walk(match.matches);
    return pages.length < 2 ? null : pages[pages.length - 2].matchedLocation;
  }
}

/// Opening a destination in the shell from under an overlay.
extension WaxPushInShell on GoRouter {
  /// Pushes [location], which lives in the shell, once no overlay stands
  /// over the shell.
  ///
  /// The player, the queue and the other overlays are pushed beside the
  /// shell rather than into it, and a push from under one stacks a second
  /// shell whose navigator keys the first still holds. Read at the push,
  /// so a caller that awaited something first clears whatever is up by
  /// then rather than what was up when it asked. Each overlay's pop lands
  /// before the push, so on web the browser keeps no entry for it.
  ///
  /// With [once], a page that is then on top already is left as it is, as
  /// [WaxPushOnce.pushOnce] leaves one.
  Future<T?> pushInShell<T extends Object?>(
    String location, {
    Object? extra,
    bool once = false,
  }) {
    if (_overlayOnTop && canPop()) {
      return popPage().then(
        (_) => pushInShell<T>(location, extra: extra, once: once),
      );
    }
    // An overlay opened by its own link has nothing under it to pop to.
    if (_overlayOnTop) goUnasked(WaxRoute.home);
    if (once && topLocation == location) return Future<T?>.value();
    return push<T>(location, extra: extra);
  }

  /// Opens [location] as a door on the page [from] does. Where the table
  /// declares it directly beneath that page it is gone to, as the page's
  /// own taps go: the address bar follows and back is the page. Anything
  /// else is pushed, leaving the page beneath for the way back.
  void openDoor(String location, {String? from, bool once = false}) {
    if (from != null && from == declaredParentOf(location)) {
      go(location);
    } else {
      unawaited(pushInShell<void>(location, once: once));
    }
  }

  /// The location of the page on top, pushed or gone to.
  String? get topLocation =>
      routerDelegate.currentConfiguration.lastOrNull?.matchedLocation;

  /// The signed-in scope is a shell route whose children are the shell
  /// and the overlays beside it, so its last child says which is on top.
  bool get _overlayOnTop {
    final top = routerDelegate.currentConfiguration.matches.lastOrNull;
    return top is ShellRouteMatch && top.matches.lastOrNull is! ShellRouteMatch;
  }
}
