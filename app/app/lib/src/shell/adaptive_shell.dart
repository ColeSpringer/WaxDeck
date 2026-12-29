import 'dart:async';

import 'package:flutter/services.dart' show SystemNavigator;
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart' show ClientSettingKeys;
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../admin/people_providers.dart';
import '../auth/auth_controller.dart';
import '../books/book_dimension.dart';
import '../l10n/l10n.dart';
import '../music/music_controllers.dart';
import '../notifications/notifications_controller.dart';
import '../player/deck_bar_host.dart';
import '../review/review_controller.dart';
import '../search/search_controller.dart';
import '../settings/client_settings_providers.dart';
import '../sync/sync_providers.dart';
import '../tools/tool_tasks_provider.dart';
import 'lifecycle_banners.dart';
import 'navigation_history.dart';
import 'routes.dart';
import 'semantics_ids.dart';
import 'server_health.dart';
import 'side_panel.dart';
import 'system_back_signal.dart';

/// Where a target sits in the navigation chrome.
enum WaxNavSection {
  /// A domain: a tab at every width.
  primary,

  /// A way into a domain the sidebar lists beneath its hub. Not a tab and
  /// not in the overflow: the hub itself offers every one of them, so
  /// narrower chrome spends its room on destinations that are reachable
  /// nowhere else.
  domainIndex,

  /// Not a tab. Listed in the sidebar under a rule, and behind the icon
  /// rail's overflow.
  secondary,
}

/// Every place the shell's chrome can send a visitor.
///
/// One list, so the chrome, the role gating, and the active-destination
/// highlight all read the same declaration. The five primaries are the
/// domains. Each is offered whether or not the library holds any of its
/// medium, except podcasts on a server that turns them off.
///
/// Which of these draw no leading arrow: the five tab roots (Home, Music,
/// Radio, Podcasts, Books) and the Stats, Settings, Playlists and admin
/// dashboard hubs. Tasks, Notifications, Review, Downloads and the console
/// pages draw one (`context.back()`, the console's through `adminBack`),
/// as does every screen reached from somewhere else.
enum WaxNavTarget {
  home(WaxIcons.home, WaxRoute.home, WaxNavSection.primary),

  music(WaxIcons.music, WaxRoute.music, WaxNavSection.primary),

  // The ways into music, in the order the hub's tiles list them. They sit
  // under Music in the sidebar; everywhere else the hub is the way to
  // them, which is why they are not tabs and not in the rail's overflow.
  artists(
    WaxIcons.artists,
    null,
    WaxNavSection.domainIndex,
    parent: WaxNavTarget.music,
    musicIndex: MusicDimension.artists,
  ),
  albums(
    WaxIcons.albums,
    null,
    WaxNavSection.domainIndex,
    parent: WaxNavTarget.music,
    musicIndex: MusicDimension.albums,
  ),
  tracks(
    WaxIcons.music,
    WaxRoute.musicTracks,
    WaxNavSection.domainIndex,
    parent: WaxNavTarget.music,
  ),
  genres(
    WaxIcons.filter,
    null,
    WaxNavSection.domainIndex,
    parent: WaxNavTarget.music,
    musicIndex: MusicDimension.genres,
  ),
  years(
    WaxIcons.recent,
    null,
    WaxNavSection.domainIndex,
    parent: WaxNavTarget.music,
    musicIndex: MusicDimension.years,
  ),
  // Playlists moves under Music now that there is a group to hold it. It
  // is a way into the collection like the others, and the hub lists it
  // beside them.
  playlists(
    WaxIcons.playlists,
    WaxRoute.playlists,
    WaxNavSection.domainIndex,
    parent: WaxNavTarget.music,
  ),

  podcasts(
    WaxIcons.podcasts,
    WaxRoute.podcasts,
    WaxNavSection.primary,
    needsPodcasts: true,
  ),
  // "Books" rather than "Audiobooks" on the chrome, which is what the
  // layout system's own tab row says: five labels share a phone's width,
  // and the hub's own title is where the long name belongs.
  books(WaxIcons.audiobooks, WaxRoute.books, WaxNavSection.primary),
  // The ways into books, in the order the hub's tiles list them.
  authors(
    WaxIcons.artists,
    null,
    WaxNavSection.domainIndex,
    parent: WaxNavTarget.books,
    bookIndex: BookDimension.authors,
  ),
  narrators(
    WaxIcons.chat,
    null,
    WaxNavSection.domainIndex,
    parent: WaxNavTarget.books,
    bookIndex: BookDimension.narrators,
  ),
  bookGenres(
    WaxIcons.filter,
    null,
    WaxNavSection.domainIndex,
    parent: WaxNavTarget.books,
    bookIndex: BookDimension.genres,
  ),
  series(
    WaxIcons.library,
    WaxRoute.bookSeriesIndex,
    WaxNavSection.domainIndex,
    parent: WaxNavTarget.books,
  ),
  radio(WaxIcons.radio, WaxRoute.radio, WaxNavSection.primary),

  settings(WaxIcons.settings, WaxRoute.settings, WaxNavSection.secondary),
  // What happened and how this account hears about it. The bell in the
  // top app bar is the peek; this is the topic, and the only place that
  // answers the second half.
  notifications(WaxIcons.bell, WaxRoute.notifications, WaxNavSection.secondary),
  // Native only: the web build keeps nothing offline, so there is no
  // manager to reach and the destination is not offered.
  downloads(
    WaxIcons.downloads,
    WaxRoute.downloads,
    WaxNavSection.secondary,
    needsDownloads: true,
  ),

  // Review, tasks and the console are the ones that maintain the library
  // rather than listen to it, and sit together below the listener's own
  // pages, with Listening stats closing the list below them. They were a
  // Curation group, which was a label over a set nothing but the label held
  // together - the console alone carries accounts, backups and the audit
  // log, none of which is curation - and a disclosure to open before any of
  // them could be clicked. They are rows now, in the order somebody meets
  // them, and the account that cannot use one is still not offered it.
  //
  // The review queue keeps an entry of its own rather than living in the
  // console: it is the surface an administrator opens daily, and it is
  // the one of the three an uploader has their own half of. Gated on the
  // upload right rather than the role for exactly that reason - the
  // endpoint scopes the queue rather than refusing it
  // (`service/review.go` hands a non-admin the entries their own uploads
  // opened), and the one control on the screen that is administration
  // hides itself. It was admin-only while it lived in the console, which
  // made "an uploader sees their own entries there" false wherever it
  // was written down.
  review(
    WaxIcons.check,
    WaxRoute.review,
    WaxNavSection.secondary,
    needsUpload: true,
  ),
  // The same gate, for the same reason: the endpoint serves
  // administrators every task and everyone else their own, and starting
  // one (an upload, an acquisition) is what needs the right. A listener
  // who can start none is the only account with nothing to see here.
  tasks(
    WaxIcons.refresh,
    WaxRoute.tasks,
    WaxNavSection.secondary,
    needsUpload: true,
  ),
  // One entry for the console, which is where the other nine
  // administrative surfaces live. They were nine sidebar rows that told
  // nobody how they related; the console's own section list groups them
  // and says what each is for.
  admin(
    WaxIcons.admin,
    WaxRoute.admin,
    WaxNavSection.secondary,
    adminOnly: true,
  ),

  // Closes the list: a page to look at, not one to manage anything with.
  stats(WaxIcons.stats, WaxRoute.stats, WaxNavSection.secondary);

  const WaxNavTarget(
    this.glyph,
    this._location,
    this.section, {
    this.parent,
    this.musicIndex,
    this.bookIndex,
    this.adminOnly = false,
    this.needsUpload = false,
    this.needsDownloads = false,
    this.needsPodcasts = false,
  });

  final WaxGlyph glyph;
  final String? _location;
  final WaxNavSection section;

  /// The index a [WaxNavSection.domainIndex] target opens, by dimension,
  /// so its location has one source: [WaxRoute].
  final MusicDimension? musicIndex;
  final BookDimension? bookIndex;

  String get location => switch ((musicIndex, bookIndex)) {
    (final music?, _) => WaxRoute.musicIndex(music),
    (_, final book?) => WaxRoute.bookIndex(book),
    _ => _location!,
  };

  /// The hub a [WaxNavSection.domainIndex] target is listed beneath.
  final WaxNavTarget? parent;

  final bool adminOnly;

  /// Hidden without the effective upload right, which the server reports
  /// and administrators always hold. Without it the uploads screen is an
  /// empty list nothing can be done on.
  final bool needsUpload;

  /// Hidden where this build keeps nothing offline (web). Not a
  /// permission: it is a platform capability, and the screen behind it
  /// has no data source at all there.
  final bool needsDownloads;

  /// Hidden on a server whose podcasts are turned off: it refuses every
  /// subscribe, so the domain could only ever be empty.
  final bool needsPodcasts;

  /// Whether [user] may be offered this target at all. The server refuses
  /// the calls behind it regardless; this keeps the chrome honest.
  bool visibleTo(
    WaxDeckUser? user, {
    bool hasDownloads = false,
    bool podcastsOn = true,
  }) {
    final isAdmin = user?.roles.contains('admin') ?? false;
    if (adminOnly && !isAdmin) return false;
    if (needsUpload && !(user?.uploadEnabled ?? false)) return false;
    if (needsDownloads && !hasDownloads) return false;
    if (needsPodcasts && !podcastsOn) return false;
    return true;
  }

  /// The indexes the sidebar lists beneath this target, for the domains
  /// that have any. Computed once: it is a property of the declaration
  /// and every sidebar build walked the whole enum for it.
  List<WaxNavTarget> get indexes => _indexes[this] ?? const <WaxNavTarget>[];

  static final Map<WaxNavTarget, List<WaxNavTarget>> _indexes =
      <WaxNavTarget, List<WaxNavTarget>>{
        for (final hub in WaxNavTarget.values)
          hub: List<WaxNavTarget>.unmodifiable(
            WaxNavTarget.values.where((t) => t.parent == hub),
          ),
      };

  /// What the chrome calls this destination. The enum keeps its `name`,
  /// which is the handle every spec and every semantics identifier uses
  /// and is the same in every language.
  String labelOf(AppLocalizations l10n) => switch (this) {
    WaxNavTarget.home => l10n.shellNavHome,
    WaxNavTarget.music => l10n.shellNavMusic,
    WaxNavTarget.artists => l10n.shellNavArtists,
    WaxNavTarget.albums => l10n.shellNavAlbums,
    WaxNavTarget.tracks => l10n.shellNavTracks,
    WaxNavTarget.genres => l10n.shellNavGenres,
    WaxNavTarget.years => l10n.shellNavYears,
    WaxNavTarget.playlists => l10n.shellNavPlaylists,
    WaxNavTarget.podcasts => l10n.shellNavPodcasts,
    WaxNavTarget.books => l10n.shellNavBooks,
    WaxNavTarget.authors => l10n.shellNavAuthors,
    WaxNavTarget.narrators => l10n.shellNavNarrators,
    WaxNavTarget.bookGenres => l10n.shellNavBookGenres,
    WaxNavTarget.series => l10n.shellNavSeries,
    WaxNavTarget.radio => l10n.shellNavRadio,
    WaxNavTarget.stats => l10n.shellNavStats,
    WaxNavTarget.downloads => l10n.shellNavDownloads,
    WaxNavTarget.notifications => l10n.shellNavNotifications,
    WaxNavTarget.settings => l10n.shellNavSettings,
    WaxNavTarget.review => l10n.shellNavReview,
    WaxNavTarget.tasks => l10n.shellNavTasks,
    WaxNavTarget.admin => l10n.shellNavAdmin,
  };

  /// This target as the chrome draws it, with [counted] on its badge
  /// when that is above zero.
  WaxDestination destinationOf(AppLocalizations l10n, {int? counted}) {
    final count = (counted ?? 0) > 0 ? counted : null;
    return WaxDestination(
      name: name,
      label: labelOf(l10n),
      glyph: glyph,
      badge: count == null ? null : l10n.formatBadgeCount(count),
      badgeLabel: count == null ? null : _spokenCount(l10n, count),
      // Tasks counts what is running, which is nobody's to answer.
      badgeWaits: this != WaxNavTarget.tasks,
      semanticsId: SemanticsIds.navDestination(name),
      discloseSemanticsId: SemanticsIds.navDisclose(name),
      children: <WaxDestination>[
        for (final index in indexes) index.destinationOf(l10n),
      ],
    );
  }

  /// What this target's count stands for, spoken after its name, for the
  /// targets the chrome counts. Null reads a badge as drawn.
  String? _spokenCount(AppLocalizations l10n, int count) => switch (this) {
    WaxNavTarget.review => l10n.shellNavReviewWaiting(count),
    WaxNavTarget.tasks => l10n.shellNavTasksActive(count),
    WaxNavTarget.admin => l10n.shellNavAdminWaiting(count),
    WaxNavTarget.notifications => l10n.shellNavNotificationsUnread(count),
    _ => null,
  };
}

/// The shell's branches, in the order the router declares them.
///
/// The index is the contract: `goBranch` takes a number, so this list and
/// the router's branch list are one declaration split in two, and
/// `route_table_test.dart` pins them together. Everything that is not a
/// domain shares the last branch, so switching to settings never rewrites
/// the stack a domain tab would restore.
const List<WaxNavTarget> waxShellBranches = <WaxNavTarget>[
  WaxNavTarget.home,
  WaxNavTarget.music,
  WaxNavTarget.podcasts,
  WaxNavTarget.books,
  WaxNavTarget.radio,
];

/// Whether [location] is [base] or something declared beneath it.
bool _isUnder(String location, String base) =>
    base == WaxRoute.home || location == base || location.startsWith('$base/');

/// Which target the chrome shows as active: the longest declared location
/// this one sits under, with the branch on screen breaking the tie.
///
/// `/podcasts/pc-1` is Podcasts and `/books/bk-1` is Books, each claimed
/// by prefix. A location that is not a domain lights its own row rather
/// than the tab whose branch happens to declare it.
///
/// Home is the only target that claims a location by being home; every
/// other match is a prefix, which is the stronger signal. So a location
/// only home would claim goes to whichever branch [branchIndex] names -
/// the show-less `/episodes/:pid`, which a search hit opens because it
/// has no show to name, is a podcasts location whose path cannot sit
/// under `/podcasts`, and lighting Home while the podcasts branch is on
/// screen would have the chrome contradict the router. The shared branch
/// names no destination, so a location nothing there claims lights
/// nothing, which is honest: Home would be a lie about where the visitor
/// is.
WaxNavTarget? activeNavTarget(
  String location,
  Iterable<WaxNavTarget> targets, {
  int? branchIndex,
}) {
  WaxNavTarget? best;
  for (final target in targets) {
    if (!_isUnder(location, target.location)) continue;
    if (best == null || target.location.length > best.location.length) {
      best = target;
    }
  }
  if (best != WaxNavTarget.home || branchIndex == null) return best;
  return waxShellBranches.elementAtOrNull(branchIndex);
}

/// Whether [path], on screen in [tab]'s [branch], belongs to [tab]: a page
/// a tab's branch declares is that tab's (a show-less episode is Podcasts'
/// wherever it was opened), and one the shared branch declares is [tab]'s
/// where it lights it as [activeNavTarget] does, the tab itself or one of
/// its indexes.
bool _belongsToTab(
  GoRouter router,
  WaxNavTarget tab,
  String path,
  Iterable<WaxNavTarget> visible,
  int branch,
) {
  final declared = _declaringBranch(router, path);
  if (declared != null && declared < waxShellBranches.length) {
    return declared == branch;
  }
  final lit = activeNavTarget(path, visible, branchIndex: branch);
  return lit == tab || lit?.parent == tab;
}

/// The index of the shell branch whose routes declare [path], or null
/// where the table matches it outside the shell or not at all.
int? _declaringBranch(GoRouter router, String path) {
  final list = router.configuration.findMatch(Uri.parse(path));
  if (list.isError) return null;
  int? within(List<RouteMatchBase> matches) {
    for (final match in matches.whereType<ShellRouteMatch>()) {
      if (match.route case final StatefulShellRoute shell) {
        return shell.branches.indexWhere(
          (candidate) => candidate.navigatorKey == match.navigatorKey,
        );
      }
      if (within(match.matches) case final found?) return found;
    }
    return null;
  }

  return within(list.matches);
}

/// Whether the sidebar is collapsed to an icon rail.
///
/// A per-device preference: a rail is a choice about this screen and
/// this pointer, not something to carry to a listener's phone. Stored
/// where those go, so the first frame is drawn expanded and
/// collapses once the read lands - a launch does not wait on a disk to
/// lay itself out.
class SidebarCollapsed extends Notifier<bool> with StoredSetting<bool> {
  @override
  String get settingKey => ClientSettingKeys.sidebarCollapsed;

  @override
  bool get defaultValue => false;

  @override
  bool? decode(String raw) => switch (raw) {
    'true' => true,
    'false' => false,
    _ => null,
  };

  @override
  String encode(bool value) => '$value';

  @override
  bool build() => hydrate();

  void toggle() => put(!state);
}

final sidebarCollapsedProvider = NotifierProvider<SidebarCollapsed, bool>(
  SidebarCollapsed.new,
);

/// What the account menu can do, as opposed to where it can send you.
///
/// One entry today. It is an enum rather than a string so the shell's
/// switch stays exhaustive as the menu grows.
enum WaxAccountVerb {
  signOut(WaxIcons.close);

  const WaxAccountVerb(this.glyph);

  final WaxGlyph glyph;

  String labelOf(AppLocalizations l10n) => switch (this) {
    WaxAccountVerb.signOut => l10n.shellSignOut,
  };

  WaxAccountAction actionOf(AppLocalizations l10n) => WaxAccountAction(
    name: name,
    label: labelOf(l10n),
    glyph: glyph,
    semanticsId: SemanticsIds.navAccountAction(name),
  );

  /// The verb the menu reported, or null if it named one this build does
  /// not have.
  ///
  /// The menu can only report a name this enum minted - the design
  /// system carries the actions it is handed and invents none - so a
  /// miss is a programming error rather than input. It is looked up
  /// rather than resolved by `byName` because the callback that runs it
  /// is fired and forgotten from a menu, where a throw has no handler at
  /// all; the assert is what makes it loud in development.
  static WaxAccountVerb? named(String name) {
    final verb = values.asNameMap()[name];
    assert(verb != null, 'the account menu reported an unknown verb: $name');
    return verb;
  }
}

/// What the chrome offers this session, in one declaration.
///
/// The shell frame is not the only thing that draws it: the account menu
/// lives in each tab root's own top app bar below rail width, and
/// there it is the only route to the destinations that are not domains.
/// Two places computing "which targets is this account allowed, and what
/// does its menu carry" would be two places to get role gating wrong, so
/// they read this.
class ShellChrome {
  ShellChrome({
    required this.visible,
    required this.byName,
    required this.accountName,
    this.counts = const <WaxNavTarget, int>{},
  });

  /// Every target this account may be offered, in declaration order.
  final List<WaxNavTarget> visible;

  final Map<String, WaxNavTarget> byName;

  /// Who is signed in. A username rather than copy.
  final String accountName;

  /// What a target counts, for its badge: what waits behind it, or on
  /// Tasks what is running. Part of what this chrome is rather than of
  /// the cache below: the provider makes a new chrome when a count moves.
  final Map<WaxNavTarget, int> counts;

  /// The words the three below were built from, and the whole cache
  /// key. Held, because the shell rebuilds on every navigation and the
  /// account menu asks again in the same frame.
  AppLocalizations? _worded;
  List<WaxDestination>? _destinations;
  List<WaxNavEntry>? _secondary;
  WaxAccount? _account;

  void _reword(AppLocalizations l10n) {
    if (identical(_worded, l10n)) return;
    _worded = l10n;
    _destinations = null;
    _secondary = null;
    _account = null;
  }

  /// The domains, as the tabs, rail, and sidebar draw them. Worded here
  /// rather than taken as a constructor argument, because this is a
  /// provider: it decides what may be offered, the widget names it.
  List<WaxDestination> destinationsOf(AppLocalizations l10n) {
    _reword(l10n);
    return _destinations ??= <WaxDestination>[
      for (final target in visible)
        if (target.section == WaxNavSection.primary)
          target.destinationOf(l10n, counted: counts[target]),
    ];
  }

  /// Everything that is not a domain, as menu entries.
  ///
  /// Flat, in declaration order. The administrative half used to sit
  /// under a Curation disclosure, which cost a click to reach the queue
  /// somebody opens every morning and put one label over a set that had
  /// no single name - and wore the console's own glyph while it did it.
  List<WaxNavEntry> secondaryOf(AppLocalizations l10n) {
    _reword(l10n);
    return _secondary ??= <WaxNavEntry>[
      for (final target in visible)
        if (target.section == WaxNavSection.secondary)
          WaxNavLink(target.destinationOf(l10n, counted: counts[target])),
    ];
  }

  WaxAccount accountOf(AppLocalizations l10n) {
    _reword(l10n);
    return _account ??= WaxAccount(
      name: accountName,
      actions: <WaxAccountAction>[
        for (final verb in WaxAccountVerb.values) verb.actionOf(l10n),
      ],
      semanticsId: SemanticsIds.navAccount,
    );
  }
}

/// The chrome for the signed-in account.
///
/// Never withholds the account menu for want of a name. `SessionInfo`
/// requires only `authenticated`, so a session with no user payload is a
/// legal answer, and the redirect that decides what is reachable gates on
/// that flag alone. Hiding the menu there would leave a phone with no
/// route to settings and no way to sign out, which is a worse answer than
/// a disc with no initial on it.
final shellChromeProvider = Provider.autoDispose<ShellChrome>((ref) {
  final user = ref.watch(authControllerProvider).value?.user;
  final hasDownloads = ref.watch(downloadManagerProvider) != null;
  final podcastsOn = ref.watch(podcastsOnProvider);
  final visible = WaxNavTarget.values
      .where(
        (target) => target.visibleTo(
          user,
          hasDownloads: hasDownloads,
          podcastsOn: podcastsOn,
        ),
      )
      .toList();
  // Each count is read only where its row is offered, so an account that
  // cannot see the row never asks. Selected down to the settled count, so
  // a refresh in flight keeps the chrome it has and only a new number
  // makes a new one.
  final reviewWaiting = visible.contains(WaxNavTarget.review)
      ? ref.watch(pendingReviewCountProvider.select(_settledCount))
      : null;
  final tasksActive = visible.contains(WaxNavTarget.tasks)
      ? ref.watch(activeTasksCountProvider.select(_settledCount))
      : null;
  final peopleWaiting = visible.contains(WaxNavTarget.admin)
      ? ref.watch(waitingPeopleProvider.select(_settledCount))
      : null;
  // Offered to every account.
  final unread = ref.watch(unseenNotificationsProvider);
  return ShellChrome(
    visible: visible,
    byName: <String, WaxNavTarget>{
      for (final target in visible) target.name: target,
    },
    accountName: user?.username ?? '',
    counts: <WaxNavTarget, int>{
      WaxNavTarget.review: ?reviewWaiting,
      WaxNavTarget.tasks: ?tasksActive,
      WaxNavTarget.admin: ?peopleWaiting,
      WaxNavTarget.notifications: unread,
    },
  );
});

/// A count to draw: one that was read, kept while it is read again.
/// Nothing before the first read lands, after a read fails, or while a
/// new account's is read, so a badge never shows a stale account's count
/// or one the server refused.
int? _settledCount(AsyncValue<int> count) =>
    count is AsyncData<int> && !count.hasError ? count.value : null;

/// Runs an account verb, from whichever chrome reported it.
void runAccountVerb(WidgetRef ref, WaxAccountVerb verb) {
  switch (verb) {
    // Nothing to unwind by hand: dropping the session moves the auth
    // redirect, which replaces the whole signed-in stack with login.
    case WaxAccountVerb.signOut:
      ref.read(authControllerProvider.notifier).logout();
  }
}

/// Goes to a target the account menu named.
///
/// A plain `go`, never `goBranch`: the menu only ever carries what is not
/// a domain, and everything that is not a domain shares one branch, so
/// the domain the visitor came from keeps the stack it had.
void goToNavTarget(BuildContext context, WaxNavTarget? target) {
  if (target != null) context.go(target.location);
}

/// The shell: navigation chrome around the branch navigator that renders
/// the active screen.
///
/// It owns where a visitor can go and what is highlighted; the screens
/// still own their own app bars, because the bar is contextual per screen.
/// The deck bar and the side panel take their slots in the frame.
class AdaptiveShell extends ConsumerStatefulWidget {
  const AdaptiveShell({required this.shell, required this.location, super.key});

  final StatefulNavigationShell shell;

  /// The matched location, from the router rather than from a listener, so
  /// the highlight can never disagree with what is on screen.
  ///
  /// The path alone. Every comparison here asks "is this a different
  /// screen", and a query that changes under a screen that does not - a
  /// search refining itself a keystroke at a time - is not one.
  final String location;

  @override
  ConsumerState<AdaptiveShell> createState() => _AdaptiveShellState();
}

class _AdaptiveShellState extends ConsumerState<AdaptiveShell> {
  /// The sidebar header's search field, owned here and nowhere else.
  ///
  /// They belong to the shell frame, above the routed navigator, and that
  /// is the whole reason the live field works: results swap in underneath
  /// while the field keeps its focus and its cursor. Owned by anything
  /// the router rebuilds and every keystroke would drop focus, which is
  /// worse than the launcher this replaces.
  final TextEditingController _searchField = TextEditingController();
  final FocusNode _searchFocus = FocusNode(debugLabel: 'shell-search');

  late final GoRouter _router;

  /// Hands Android's back signal back to the navigators.
  VoidCallback? _releaseBackSignal;

  @override
  void initState() {
    super.initState();
    // Seeded, not left empty: `_listenForQuery` below only fires on a
    // change, so a shell built over a query that was already set - a deep
    // link the router resolved before this State existed - would draw an
    // empty header field over somebody's results.
    _searchField.text = ref.read(searchQueryProvider);
    _router = GoRouter.of(context);
    _releaseBackSignal = ref
        .read(systemBackSignalProvider)
        ?.attach(_router, _systemBackAnswer);
  }

  @override
  void dispose() {
    _releaseBackSignal?.call();
    _searchField.dispose();
    _searchFocus.dispose();
    super.dispose();
  }

  @override
  void didUpdateWidget(AdaptiveShell old) {
    super.didUpdateWidget(old);
    // Arriving at search puts the caret in the field, which is what the
    // screen's own autofocus used to do before the header took the field
    // over. On the transition only: this rebuilds on every navigation,
    // and asking for focus on each one would pull it out of whatever a
    // visitor already had it in.
    if (old.location.startsWith(WaxRoute.search)) return;
    if (!widget.location.startsWith(WaxRoute.search)) return;
    if (!_headerFieldShowing) return;
    unawaited(_focusHeaderField());
  }

  /// Puts the caret in the header field once the arriving route has
  /// settled, which is what the search screen's own autofocus used to do
  /// before the header took the field over.
  ///
  /// Two frames rather than one, and the reason is worth writing down:
  /// navigating installs the arriving page's focus scope on the frame
  /// after this shell rebuilds, and a scope that finds nothing focused
  /// inside itself claims the focus. Asking any earlier is asking and
  /// then losing it a frame later.
  /// The location is re-checked with the other two: two frames is long
  /// enough to tap a nav-rail destination, and asking for the caret after
  /// that pulls it out of wherever the arriving screen put it.
  Future<void> _focusHeaderField() async {
    await WidgetsBinding.instance.endOfFrame;
    await WidgetsBinding.instance.endOfFrame;
    if (!mounted || !_headerFieldShowing) return;
    if (!widget.location.startsWith(WaxRoute.search)) return;
    _searchFocus.requestFocus();
  }

  /// Whether the sidebar header (and so the live field) is on screen.
  /// Below sidebar width there is no header, and a collapsed sidebar
  /// drops it too; the search screen draws its own field in both cases.
  bool get _headerFieldShowing =>
      WaxSizeClass.of(context).hasSidebar &&
      !ref.read(sidebarCollapsedProvider);

  /// Keeps the header field in step with the query, whoever set it.
  ///
  /// A recent search, a command-palette hit, and a link all write the
  /// provider, and the field has to follow them. Typing writes it too, so
  /// the guard is what stops that from feeding back: the text is already
  /// what the query says, and assigning it anyway would move the caret to
  /// the end mid-word.
  void _listenForQuery() {
    ref.listen<String>(searchQueryProvider, (previous, next) {
      if (_searchField.text.trim() == next) return;
      _searchField.text = next;
    });
  }

  /// Takes a keystroke from the header field.
  ///
  /// Feeds the shared query and navigates nowhere. Navigating is what it
  /// used to do - from here on the first character, and from a focus
  /// listener before that - so a caret landing in the field carried a
  /// visitor off whatever they were reading; the report this answers is
  /// somebody clicking the field on Radio and losing the dial.
  ///
  /// The query is still written from everywhere, and that is what keeps
  /// the two in step: the field follows the provider through
  /// `_listenForQuery`, and a provider that stopped hearing about
  /// keystrokes off the search screen would leave text in the field that
  /// nothing could clear - arriving at a bare `/search` submits the empty
  /// query it already holds, which is no change, so no listener fires and
  /// the field keeps a word the screen is not answering.
  ///
  /// On the search screen it is also the live path, and the only one at
  /// sidebar width: the screen draws no field there, watches the query,
  /// and puts the settled one in the address bar with its own debounced
  /// `replace`. Going per keystroke would mint a browser history entry
  /// per character on web, which turns "nightjar" into eight back
  /// presses.
  void _onSearchChanged(String value) {
    ref.read(searchQueryProvider.notifier).type(value);
  }

  /// Takes a submit from the header field: the one gesture that moves.
  ///
  /// Empty submits too, and deliberately - it is the way to reach the
  /// screen with nothing typed, which the Radio chip needs and which
  /// focusing the field used to be. The query travels in the location
  /// rather than only in the provider, because the arriving screen adopts
  /// what the location says: handed a bare `/search` it would submit an
  /// empty query, and the listener below would write that emptiness
  /// straight back into the field under the caret.
  ///
  /// Then the same two steps the search screen's own field takes, because
  /// at sidebar width the screen draws no field and this is the only one
  /// there is: without them a desktop session never accumulates a recent
  /// search and the surface that offers them back stays empty forever.
  /// Library queries only, matching the screen: recents are offered under
  /// the library chips and not the Radio one, so an entry stored here
  /// would be a shortcut that runs a library search for a station name.
  void _onSearchSubmitted(String value) {
    final query = value.trim();
    if (!widget.location.startsWith(WaxRoute.search)) {
      // The scope with it. The screen puts every arrival back to All in
      // a post-frame callback, which is a frame later than the submit
      // below: without this the query is published under whichever chip
      // the last search ended on, so a library query typed on Home after
      // a station search asks the station directory and is never
      // remembered as a recent.
      ref.read(searchScopeProvider.notifier).select(SearchScope.all);
      context.go(WaxRoute.searchFor(query));
    }
    ref.read(searchQueryProvider.notifier).submit(query);
    if (query.isEmpty) return;
    if (ref.read(searchScopeProvider).source.asksLibrary) {
      ref.read(recentSearchesProvider.notifier).remember(query);
    }
  }

  /// Takes the chrome's own choice of [target], where [lit] is the
  /// destination it is showing as active. A hub counts as lit for its
  /// indexes: the tabs, the rail and a collapsed sidebar draw the hub and
  /// not the index that is on screen.
  ///
  /// The visit it makes is the chrome's: the arrow walks back through it,
  /// while Android's system back climbs out of it instead of undoing it,
  /// so a run of taps is not as many presses on the way out of the app.
  ///
  /// A page it takes away with something unsaved is asked first.
  void _select(WaxNavTarget target, {required WaxNavTarget? lit}) {
    final branch = waxShellBranches.indexOf(target);
    final elsewhere = branch >= 0 && branch != widget.shell.currentIndex;
    final drawnLit = lit == target || lit?.parent == target;
    void navigate() =>
        _navigateTo(target, branch, elsewhere: elsewhere, drawnLit: drawnLit);
    final history = WaxHistory.of(_router);
    if (history == null) return navigate();
    unawaited(
      history.whenLetGo(
        history.guardsOfGo(target.location, brought: elsewhere && !drawnLit),
        () {
          if (mounted) history.tabTap(navigate);
        },
      ),
    );
  }

  void _navigateTo(
    WaxNavTarget target,
    int branch, {
    required bool elsewhere,
    required bool drawnLit,
  }) {
    if (branch < 0) {
      // Everything else shares one branch, so a plain `go` puts it there
      // and the domain a visitor came from keeps the stack it had.
      context.go(target.location);
      return;
    }
    // A tab that is lit while another branch is on screen is lit by an
    // excursion pushed over that branch (a book opened from Music lights
    // Books, an artist opened from Home lights Music). It is the tab the
    // visitor is on as far as they can tell, so it goes to its root;
    // restoring the branch it names would swap the page they are looking
    // at for one they left.
    if (drawnLit && elsewhere) {
      context.go(target.location);
      return;
    }
    // Another tab comes back as the history last saw it, without a page
    // deleted since (go_router's own copy can still hold one) and without
    // a page that belongs to another tab (an album opened from Home and
    // left by the sidebar) or anything opened from it, which would show
    // under this tab's name.
    if (elsewhere) {
      final visible = ref.read(shellChromeProvider).visible;
      final shown = WaxHistory.of(_router)?.showBranch(
        branch,
        keeps: (path) => _belongsToTab(_router, target, path, visible, branch),
      );
      if (shown ?? false) return;
    }
    // Tapping the tab you are already on returns to its root, which is
    // the convention every tabbed app shares.
    widget.shell.goBranch(branch, initialLocation: !elsewhere);
  }

  /// What a system back press does from here: the one answer the handler
  /// in [build] acts on and Android is told about, so a press the shell
  /// would answer always reaches it.
  ///
  /// Android convention: back returns to where the visitor was, except
  /// from a visit the chrome made: there, and wherever nothing is
  /// recorded, it climbs out instead - up the drill-in, to Home once,
  /// then out of the app - so a run of tab taps is not as many presses.
  /// A dialog, sheet or menu closes first, without moving what is under
  /// it.
  SystemBackAnswer _systemBackAnswer() {
    final history = WaxHistory.of(_router);
    if (history != null) {
      if (history.pagelessOnTop) return SystemBackAnswer.closeOverlay;
      if (!history.atTabTap && history.canGoBack) {
        return SystemBackAnswer.historyStep;
      }
    }
    if (_router.canPop()) return SystemBackAnswer.routerPop;
    if (widget.shell.currentIndex == 0) return SystemBackAnswer.leave;
    return SystemBackAnswer.ladder;
  }

  /// Acts on a system back press, or says false where the router is to. A
  /// page that holds something unsaved is asked first, unless it was [asked]
  /// already.
  bool _systemBack({bool asked = false}) {
    final history = WaxHistory.of(_router);
    final answer = _systemBackAnswer();
    final guards = switch (answer) {
      // The step asks for itself.
      SystemBackAnswer.closeOverlay || SystemBackAnswer.historyStep => null,
      _ => history?.popGuards,
    };
    if (guards != null && guards.isNotEmpty && !asked) {
      unawaited(
        history!.whenLetGo(guards, () {
          if (mounted) _systemBack(asked: true);
        }),
      );
      return true;
    }
    switch (answer) {
      case SystemBackAnswer.closeOverlay:
        return false;
      case SystemBackAnswer.routerPop:
        if (!asked) return false;
        unawaited(_router.popPage());
      case SystemBackAnswer.historyStep:
        history?.back();
      case SystemBackAnswer.leave:
        // Out of the app ourselves wherever a press still arrives (an
        // Android without predictive back): the router would answer
        // it, because go_router wraps every branch navigator in a
        // PopScope that refuses while its branch is drilled in,
        // mounted or not. A refusal is reported as the binding
        // reports its own.
        unawaited(
          SystemNavigator.pop().catchError((Object error, StackTrace stack) {
            FlutterError.reportError(
              FlutterErrorDetails(
                exception: error,
                stack: stack,
                library: 'waxdeck shell',
              ),
            );
          }),
        );
      case SystemBackAnswer.ladder:
        // Home as a tab tap shows it, without a page deleted since or
        // one that belongs to another tab and what was opened from it.
        void home() {
          final visible = ref.read(shellChromeProvider).visible;
          final shown = history?.showBranch(
            0,
            keeps: (path) =>
                _belongsToTab(_router, WaxNavTarget.home, path, visible, 0),
          );
          if (!(shown ?? false)) {
            widget.shell.goBranch(0);
          }
        }

        // A climb, not a visit: recorded as one, the next press would
        // return to the tab it climbed from, and back would alternate
        // between two tabs and never reach the platform.
        if (history == null) {
          home();
        } else {
          history.climb(home, outward: true);
        }
    }
    return true;
  }

  @override
  Widget build(BuildContext context) {
    final chrome = ref.watch(shellChromeProvider);
    _listenForQuery();

    final l10n = context.l10n;
    final lit = activeNavTarget(
      widget.location,
      chrome.visible,
      // The branch on screen, so a location no destination claims by
      // prefix still lights the domain that is showing it.
      branchIndex: widget.shell.currentIndex,
    );
    final frame = WaxShellFrame(
      destinations: chrome.destinationsOf(l10n),
      secondary: chrome.secondaryOf(l10n),
      selected: lit?.name,
      onSelect: (name) {
        final target = chrome.byName[name];
        if (target != null) _select(target, lit: lit);
      },
      // Who is signed in, for the rail's footer and the sidebar's. The
      // frame draws none at compact: below rail width the avatar is in
      // the screen's own top app bar (`AccountAction`), where the layout
      // system puts it and where it carries the secondary destinations.
      account: chrome.accountOf(l10n),
      onAccountAction: (name) {
        final verb = WaxAccountVerb.named(name);
        if (verb != null) runAccountVerb(ref, verb);
      },
      // The search field, where the layout system puts it, and a real one:
      // it was a launcher that only opened the screen, so the field
      // somebody had just clicked went dead under the cursor and the
      // typing started somewhere else. It stays where the caret lands
      // now - Enter is what opens the screen - and the screen draws no
      // field of its own while this one is showing, so there is still
      // exactly one field holding the query.
      sidebarHeader: SearchField(
        controller: _searchField,
        focusNode: _searchFocus,
        // Its own short key, not the search screen's: this field has a
        // sidebar's width, and the descriptive sentence truncated in it.
        hint: l10n.searchSidebarHint,
        semanticsId: SemanticsIds.searchField,
        clearSemanticsId: SemanticsIds.searchClear,
        onChanged: _onSearchChanged,
        onSubmitted: _onSearchSubmitted,
      ),
      collapsed: ref.watch(sidebarCollapsedProvider),
      onToggleCollapsed: ref.read(sidebarCollapsedProvider.notifier).toggle,
      navSemanticsId: SemanticsIds.navRegion,
      collapseSemanticsId: SemanticsIds.navSidebarCollapse,
      overflowSemanticsId: SemanticsIds.navOverflow,
      skipSemanticsId: SemanticsIds.skipToContent,
      // Playback's one home on every screen, outside the branch
      // navigators so it survives every navigation, and the panel it
      // opens beside the content where there is room for one.
      bottom: ref.watch(deckBarDrawsProvider) ? const DeckBarHost() : null,
      panel: shellSidePanel(ref),
      banners: lifecycleBanners(context, ref),
      content: widget.shell,
    );

    // System back acts on `_systemBackAnswer`.
    //
    // Through the router's back-button dispatcher rather than a
    // `PopScope`. A PopScope here registers with the shell page's route,
    // and `popRoute` walks the navigator chain from the root down, halting
    // at a shell navigator whose enclosing route is not current - which is
    // the state a branch lands in after it has been drilled into and
    // stepped back out of, so the scope is simply never consulted and the
    // press reaches the platform from a domain root. The dispatcher is
    // consulted before any of that walk, and `canPop` is read when the
    // press happens rather than during a build that may not run again.
    return BackButtonListener(
      onBackButtonPressed: () async => _systemBack(),
      child: frame,
    );
  }
}
