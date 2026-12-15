import 'dart:async';
import 'dart:convert';

import 'package:flutter/foundation.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart'
    show ClientSettingKeys, ClientSettingsStore;

import '../auth/auth_controller.dart';
import '../l10n/l10n.dart';
import '../providers.dart';
import '../radio/radio_controller.dart';
import '../settings/client_settings_providers.dart';

/// Where a scope's answers come from.
///
/// This started life as a boolean on the radio chip, which worked for
/// exactly as long as one chip asked a directory. Two do now, and they
/// want different things: radio has no library answer at all, while
/// podcasts has both - the library's own episodes, and shows this
/// server has never seen. A boolean cannot say which, and the one that
/// wants both is the one a boolean would get wrong.
enum SearchSource {
  /// `GET /library/search` and nothing else.
  library,

  /// A directory and nothing else: the library has no answer to give.
  directory,

  /// Both, library hits first.
  libraryAndDirectory;

  /// Whether a directory call is made under this source at all.
  bool get asksDirectory => this != SearchSource.library;

  /// Whether the library search is worth making. False for [directory],
  /// where every group is hidden and the round trip buys nothing.
  bool get asksLibrary => this != SearchSource.directory;
}

/// Which kinds of result the filter chips narrow to.
enum SearchScope {
  all('all'),
  music('music'),

  /// The library's followed shows and their episodes, plus shows from
  /// the public podcast directory that this server has never seen. Both,
  /// because a listener typing a show name means the show whether or not
  /// they are already subscribed to it, and answering only one of those
  /// is the bug.
  podcasts('podcasts', SearchSource.libraryAndDirectory),
  books('books'),

  /// The one chip that does not narrow the library search: it asks a
  /// different question of a different surface. Everything else here
  /// filters the answer `GET /library/search` already gave; radio searches
  /// the public station directory for stations this server does not have
  /// yet, and offers to add them. So it is not in [all] - a query typed
  /// with no chip chosen must not fire a directory call over the internet
  /// on every keystroke, and a station that is not in the library is not a
  /// search result in the sense the other groups are.
  radio('radio', SearchSource.directory);

  const SearchScope(this.name, [this.source = SearchSource.library]);

  /// Stable: the chip's handle and what the filter is read back as.
  final String name;

  /// The chip's own word. A method rather than a field for the reason
  /// every other enum here keeps one: a name is a handle and a label is
  /// copy, and only one of the two is the same in every language.
  String labelOf(AppLocalizations l10n) => switch (this) {
    SearchScope.all => l10n.searchScopeAll,
    SearchScope.music => l10n.searchScopeMusic,
    SearchScope.podcasts => l10n.searchScopePodcasts,
    SearchScope.books => l10n.searchScopeBooks,
    SearchScope.radio => l10n.searchScopeRadio,
  };

  /// Where this scope's answers come from.
  final SearchSource source;

  /// The result groups this scope shows. Artists, albums, and tracks are
  /// all music; a scope that hid two of the three would be a filter on
  /// the shape of a hit rather than on what it is. Authors, narrators and
  /// series are what books are filed under, so they travel with the
  /// books, as shows travel with their episodes.
  bool covers(SearchHitKind kind) => switch (this) {
    SearchScope.all => true,
    SearchScope.music =>
      kind == SearchHitKind.artists ||
          kind == SearchHitKind.albums ||
          kind == SearchHitKind.tracks,
    SearchScope.podcasts =>
      kind == SearchHitKind.podcasts || kind == SearchHitKind.episodes,
    SearchScope.books =>
      kind == SearchHitKind.books ||
          kind == SearchHitKind.authors ||
          kind == SearchHitKind.narrators ||
          kind == SearchHitKind.series,
    SearchScope.radio => false,
  };

  static SearchScope byName(String name) =>
      SearchScope.values.firstWhere((s) => s.name == name);
}

/// One group of results, in the order the screen lists them.
enum SearchHitKind {
  artists('artists'),
  authors('authors'),
  narrators('narrators'),
  series('series'),
  albums('albums'),
  tracks('tracks'),
  books('books'),
  podcasts('podcasts'),
  episodes('episodes');

  const SearchHitKind(this.name);

  /// Stable: the group's handle.
  final String name;

  /// The heading over this group's hits.
  String labelOf(AppLocalizations l10n) => switch (this) {
    SearchHitKind.artists => l10n.searchKindArtists,
    SearchHitKind.authors => l10n.searchKindAuthors,
    SearchHitKind.narrators => l10n.searchKindNarrators,
    SearchHitKind.series => l10n.searchKindSeries,
    SearchHitKind.albums => l10n.searchKindAlbums,
    SearchHitKind.tracks => l10n.searchKindTracks,
    SearchHitKind.books => l10n.searchKindBooks,
    SearchHitKind.podcasts => l10n.searchKindPodcasts,
    SearchHitKind.episodes => l10n.searchKindEpisodes,
  };

  List<SearchHit> from(SearchResults results) => switch (this) {
    SearchHitKind.artists => results.artists,
    SearchHitKind.authors => results.authors,
    SearchHitKind.narrators => results.narrators,
    SearchHitKind.series => results.series,
    SearchHitKind.albums => results.albums,
    SearchHitKind.tracks => results.tracks,
    SearchHitKind.books => results.books,
    SearchHitKind.podcasts => results.podcasts,
    SearchHitKind.episodes => results.episodes,
  };

  /// Whether the group holds entities, whose own name the server can
  /// mark as the query, rather than items.
  bool get isEntity => switch (this) {
    SearchHitKind.tracks ||
    SearchHitKind.books ||
    SearchHitKind.episodes => false,
    _ => true,
  };

  /// The group a hit of the wire kind [kind] is listed in.
  static SearchHitKind? ofHit(String kind) => switch (kind) {
    'artist' => SearchHitKind.artists,
    'author' => SearchHitKind.authors,
    'narrator' => SearchHitKind.narrators,
    'series' => SearchHitKind.series,
    'album' => SearchHitKind.albums,
    'track' => SearchHitKind.tracks,
    'book' => SearchHitKind.books,
    'podcast' => SearchHitKind.podcasts,
    'episode' => SearchHitKind.episodes,
    _ => null,
  };
}

/// How many hits a group shows before "Show all" expands it in place.
const searchGroupPreview = 5;

/// The hit a search leads with: the first entity, in group order, whose own
/// name is the query as the server marks them, among the kinds [scope]
/// shows. Null when the answer names none.
SearchHit? topSearchHit(
  SearchResults results, [
  SearchScope scope = SearchScope.all,
]) {
  for (final kind in SearchHitKind.values) {
    if (!kind.isEntity || !scope.covers(kind)) continue;
    for (final hit in kind.from(results)) {
      if (hit.exact) return hit;
    }
  }
  return null;
}

/// The typed query, debounced.
///
/// The field reports every keystroke and this holds the last one back
/// until the typing stops: a search over a large catalog is a real query,
/// and firing one per character spends the server's time answering
/// prefixes nobody asked about.
class SearchQuery extends Notifier<String> {
  static const debounce = Duration(milliseconds: 250);

  Timer? _timer;

  @override
  String build() {
    ref.onDispose(() => _timer?.cancel());
    return '';
  }

  /// Sets the query after [debounce] of quiet.
  void type(String value) {
    _timer?.cancel();
    final trimmed = value.trim();
    // Clearing is not a query: it takes effect at once, because waiting a
    // quarter second to empty a list reads as a stuck screen.
    if (trimmed.isEmpty) {
      state = '';
      return;
    }
    _timer = Timer(debounce, () => state = trimmed);
  }

  /// Sets the query now: a submit, a recent search, an arriving URL.
  void submit(String value) {
    _timer?.cancel();
    state = value.trim();
  }
}

final searchQueryProvider = NotifierProvider<SearchQuery, String>(
  SearchQuery.new,
);

/// Which filter chip is chosen.
class SearchScopeController extends Notifier<SearchScope> {
  @override
  SearchScope build() => SearchScope.all;

  void select(SearchScope scope) => state = scope;
}

final searchScopeProvider =
    NotifierProvider<SearchScopeController, SearchScope>(
      SearchScopeController.new,
    );

/// The results for the current query. An empty query answers null rather
/// than an empty result set: "nothing typed yet" and "nothing matched"
/// are different screens.
///
/// Not asked at all under the radio chip: that scope answers from the
/// station directory, and a library search whose every group is hidden is
/// a round trip spent on nothing. The podcasts chip does ask, because
/// its directory results sit under library episodes rather than instead
/// of them.
/// Selected down to the one thing about the scope this reads: the library
/// chips filter an answer already in hand, so watching the whole chip
/// refires the identical query, behind a skeleton, on every tap.
final searchResultsProvider = FutureProvider<SearchResults?>((ref) async {
  ref.watch(signedInAccountProvider);
  final query = ref.watch(searchQueryProvider);
  if (query.isEmpty) return null;
  final asks = ref.watch(
    searchScopeProvider.select((s) => s.source.asksLibrary),
  );
  if (!asks) return null;
  return ref.watch(repositoryProvider).search(query);
}, retry: retryUnlessRefused);

/// Station directory matches for the current query, under the radio chip.
///
/// The directory is a public service over the internet, reached through the
/// server: it is slower than a library search, it is rate-limited, and it
/// can be unreachable while everything else works. So it is asked only
/// while its own chip is chosen, and the query it uses is the settled one
/// the debounce already produced. Two characters is the endpoint's own
/// minimum.
final radioDirectoryResultsProvider =
    FutureProvider<List<RadioDirectoryEntry>?>((ref) async {
      if (ref.watch(searchScopeProvider) != SearchScope.radio) return null;
      final query = ref.watch(searchQueryProvider);
      if (query.length < 2) return null;
      return ref.watch(repositoryProvider).searchRadioDirectory(query);
    }, retry: retryUnlessRefused);

/// Stations already in this library whose names match, under the radio
/// chip.
///
/// Matched here rather than by the server, and that is by construction
/// rather than by preference: `GET /library/search` answers artists,
/// albums, tracks, books, and episodes, and stations live in their own
/// table that is never fed to FTS. A station group in that response
/// would be a spec change against a store the catalog does not own, so
/// the match happens where the station list already is - the same shape
/// the command palette settled on, for the same reason.
///
/// Substring rather than prefix, because a station's name is routinely
/// not what someone calls it ("Groove Salad" under "soma").
///
/// Answered under All as well as Radio, which is what actually closes
/// "added radio stations don't show when searching": somebody who adds a
/// station and then types its name means that station, and they have no
/// reason to have chosen a chip first. All is safe to include because
/// this costs no round trip - the list is already loaded, and it is the
/// *directory* call that All must not fire. The type chips (Music,
/// Podcasts, Audiobooks) are excluded because they name a medium a
/// station is not.
final localRadioMatchesProvider = Provider<List<RadioStation>>((ref) {
  final scope = ref.watch(searchScopeProvider);
  if (scope != SearchScope.radio && scope != SearchScope.all) {
    return const <RadioStation>[];
  }
  final query = ref.watch(searchQueryProvider).trim().toLowerCase();
  if (query.isEmpty) return const <RadioStation>[];
  // A list that has not loaded answers empty rather than making the
  // directory results wait behind it.
  final stations = ref.watch(radioStationsProvider).value;
  if (stations == null) return const <RadioStation>[];
  return <RadioStation>[
    for (final station in stations)
      if (station.name.toLowerCase().contains(query)) station,
  ];
});

/// Podcast directory matches for the current query, under the podcasts
/// chip. Same posture as the station directory above: a public service
/// over the internet, asked only under its own chip and only for the
/// settled query.
///
/// A failure here is not a failed search. The library half answered, and
/// it is the half that holds what the listener already has; the screen
/// draws that and reports the directory's silence beside it rather than
/// replacing everything with an error.
final podcastDirectoryResultsProvider =
    FutureProvider<List<PodcastDirectoryEntry>?>((ref) async {
      if (ref.watch(searchScopeProvider) != SearchScope.podcasts) return null;
      final query = ref.watch(searchQueryProvider);
      if (query.length < 2) return null;
      return ref.watch(repositoryProvider).searchPodcastDirectory(query);
    }, retry: retryUnlessRefused);

/// The last few queries, newest first.
///
/// Kept on this machine with the per-device preferences, since what
/// someone typed here is a shortcut back to it rather than a fact about
/// their library, but filed under the signed-in account: the strings
/// name things in that account's library, and another account on this
/// browser or device never reads them, however the last session ended.
/// JSON is the encoding because the value is a list and a query may hold
/// anything a keyboard emits - a separator would eventually appear
/// inside one.
class RecentSearches extends Notifier<List<String>>
    with StoredSetting<List<String>> {
  static const limit = 10;

  /// Whose list this is: the signed-in account, or nobody.
  String? _account;

  @override
  String? get settingKey => switch (_account) {
    final account? => ClientSettingKeys.recentSearchesOf(account),
    null => null,
  };

  @override
  List<String> get defaultValue => const <String>[];

  /// The one rule about what this list may hold: newest first, no two
  /// casings of the same query, never longer than [limit]. Everything
  /// that builds a list goes through it, so a value that arrived from
  /// storage obeys it as surely as one just typed - an older build with
  /// a larger cap, or a hand-edited entry, cannot leave the list in a
  /// shape the rest of the class does not expect.
  static List<String> _capped(Iterable<String> queries) {
    final seen = <String>{};
    final kept = <String>[];
    for (final query in queries) {
      final trimmed = query.trim();
      if (trimmed.isEmpty) continue;
      if (!seen.add(trimmed.toLowerCase())) continue;
      kept.add(trimmed);
      if (kept.length == limit) break;
    }
    return kept;
  }

  /// Anything that is not a list of strings reads as nothing stored. The
  /// alternative is a search screen that throws at launch over a value
  /// nobody would miss.
  @override
  List<String>? decode(String raw) {
    try {
      final decoded = jsonDecode(raw);
      if (decoded is! List) return null;
      return _capped(<String>[
        for (final entry in decoded)
          if (entry is String) entry,
      ]);
    } on FormatException {
      return null;
    }
  }

  /// A search remembered before the stored list arrived does not throw
  /// that list away - it goes on the front of it. The base behavior
  /// would be right for a preference naming one thing and is a permanent
  /// data loss for one that accumulates: the write that followed the
  /// first search would have persisted a one-entry history over
  /// everything that was there.
  @override
  List<String> merge(List<String> mine, List<String> stored) =>
      _capped([...mine, ...stored]);

  @override
  String encode(List<String> value) => jsonEncode(value);

  @override
  List<String> build() {
    _account = ref.watch(signedInAccountProvider);
    unawaited(_dropUnkeyed(ref.read(clientSettingsStoreProvider)));
    return hydrate();
  }

  /// Older builds kept one list for every account. Whose searches it held
  /// is not known, so it is dropped rather than adopted.
  static Future<void> _dropUnkeyed(ClientSettingsStore store) async {
    try {
      await store.remove(ClientSettingKeys.unkeyedRecentSearches);
    } on Object catch (error) {
      debugPrint('recent searches: the unkeyed list did not clear: $error');
    }
  }

  void remember(String query) {
    if (query.trim().isEmpty) return;
    put(_capped([query, ...state]));
  }

  /// Matched the way [remember] deduplicates, because those two have to
  /// agree on what counts as the same query: the list can only ever hold
  /// one casing of a query, so forgetting another casing of it has to
  /// mean that one. Today every caller passes a string it read off the
  /// list, so this costs nothing; a search-history screen that forgets
  /// what was typed rather than what was drawn is where it would have.
  void forget(String query) {
    final target = query.trim().toLowerCase();
    put(<String>[
      for (final previous in state)
        if (previous.toLowerCase() != target) previous,
    ]);
  }
}

final recentSearchesProvider = NotifierProvider<RecentSearches, List<String>>(
  RecentSearches.new,
);

/// What search leaves behind when [account]'s session ends: nothing.
///
/// The list is filed under the account, so no other account reads it
/// however the session ended. A session that ends here forgets it too:
/// the strings name things in that account's library, and like the queue
/// and the cached artwork they go with it, so the account itself comes
/// back to none. The slot goes whether or not this session ever read it.
///
/// Never throws. A history that will not clear is not a reason to leave
/// the session standing, and a session left standing is a dead
/// credential the UI keeps using.
Future<void> forgetSearchesOnSignOut(Ref ref, String account) async {
  // Through the container: the list watches the signed-in account, so a
  // read through the auth controller's own ref is a cycle to Riverpod.
  final container = ref.container;
  // The list in memory too, and a read still in flight cannot put it back.
  if (container.exists(recentSearchesProvider)) {
    await container.read(recentSearchesProvider.notifier).clearStored();
  }
  try {
    await container
        .read(clientSettingsStoreProvider)
        .remove(ClientSettingKeys.recentSearchesOf(account));
  } on Object catch (error) {
    debugPrint('recent searches: the list did not clear: $error');
  }
}
