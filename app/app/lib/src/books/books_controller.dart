import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import '../auth/auth_controller.dart';
import '../home/home_shelves.dart';
import '../l10n/l10n.dart';
import '../library/list_order.dart';
import '../library/page_walk.dart';
import '../player/play_progress.dart';
import '../providers.dart';

/// One audiobook's detail. A refusal is final: a pid that is no longer
/// a book (turned into tracks) answers 404, and retrying that would hold
/// the screen on its skeleton for the whole backoff.
final bookDetailProvider = FutureProvider.autoDispose
    .family<BookDetail, String>(
      (ref, pid) => ref.watch(repositoryProvider).getBook(pid),
      retry: retryUnlessRefused,
    );

/// Which books the grid shows.
enum BookFilter {
  all,
  unfinished,
  finished;

  static BookFilter byName(String name) => values.asNameMap()[name] ?? all;

  String labelOf(AppLocalizations l10n) => switch (this) {
    BookFilter.all => l10n.booksFilterAll,
    BookFilter.unfinished => l10n.booksFilterUnfinished,
    BookFilter.finished => l10n.booksFilterFinished,
  };
}

/// Which books the hub is showing. For the session: a narrowed shelf found
/// again tomorrow would read as books gone missing.
class BookFilterController extends Notifier<BookFilter> {
  @override
  BookFilter build() => BookFilter.all;

  void select(BookFilter filter) => state = filter;
}

final bookFilterProvider = NotifierProvider<BookFilterController, BookFilter>(
  BookFilterController.new,
);

/// Accumulated pages of the audiobook listing, in [order].
class BooksState {
  const BooksState({
    required this.books,
    required this.order,
    this.nextCursor,
    this.loadingMore = false,
  });

  final List<ItemSummary> books;
  final ListOrder order;
  final String? nextCursor;
  final bool loadingMore;

  bool get hasMore => nextCursor != null;

  BooksState copyWith({bool? loadingMore}) => BooksState(
    books: books,
    order: order,
    nextCursor: nextCursor,
    loadingMore: loadingMore ?? this.loadingMore,
  );
}

/// Pages every audiobook the caller can see, in the order the account
/// keeps for the shelf. Each order is a listing of the server's own, so
/// another one is read from its head.
///
/// The finished chips narrow what is held: no listing offers a finished
/// predicate.
class BooksController extends AsyncNotifier<BooksState> {
  /// The queue cap, for the same reason the music listings use it:
  /// playing from the grid plays what the screen has.
  static const pageSize = 500;

  var _generation = 0;

  /// Whether the walk [generation] started has lost its reader: the hub
  /// was rebuilt under it, or is gone.
  bool _gone(int generation) => !ref.mounted || generation != _generation;

  /// A page reader over the repository as it is now, so a walk reads its
  /// pages through one repository rather than through the ref each time.
  Future<ItemPage> Function(String? cursor) _pages(ListOrder order) {
    final repository = ref.read(repositoryProvider);
    if (order == ListOrder.label) {
      return (cursor) => repository.listItems(
        mediaType: MediaType.audiobook,
        cursor: cursor,
        limit: pageSize,
      );
    }
    final list = order == ListOrder.author
        ? DiscoveryList.byAuthor
        : DiscoveryList.recentlyAdded;
    return (cursor) => repository.browse(
      list,
      mediaType: MediaType.audiobook,
      cursor: cursor,
      limit: pageSize,
    );
  }

  @override
  Future<BooksState> build() async {
    final generation = ++_generation;
    // Watched rather than read so a sign-in swap rebuilds the listing.
    ref.watch(repositoryProvider);
    ref.watch(signedInAccountProvider);
    final order = ref.watch(listOrderProvider(OrderedList.books));
    // To the first page with books on it, past pages the listing emptied,
    // which the contract allows with books behind them: never "no
    // audiobooks" over books a page further on. No further, so a later
    // page that fails takes nothing this read showed and a run of short
    // pages is not walked to fill a quota; the hub asks for more as it
    // needs it, a grid too short to scroll included.
    final walk = await readPages(
      _pages(order),
      want: 1,
      stop: () => _gone(generation),
    );
    return BooksState(
      books: walk.items,
      order: order,
      nextCursor: walk.nextCursor,
    );
  }

  Future<void> loadMore() async {
    // Being read again, or failed at it, it holds the rows from before:
    // their next page would stand in for the new ones.
    if (state.isLoading || state.hasError) return;
    final current = state.value;
    if (current == null || !current.hasMore || current.loadingMore) return;
    final generation = _generation;
    state = AsyncData(current.copyWith(loadingMore: true));
    try {
      // To the next page with books on it, past pages the listing
      // emptied: one that adds nothing to the grid gives the hub nothing
      // to ask again from.
      final walk = await readPages(
        _pages(current.order),
        from: current.nextCursor,
        want: 1,
        stop: () => _gone(generation),
      );
      if (_gone(generation)) return;
      state = AsyncData(
        BooksState(
          books: <ItemSummary>[...current.books, ...walk.items],
          order: current.order,
          nextCursor: walk.nextCursor,
        ),
      );
    } on WaxDeckApiException {
      if (_gone(generation)) return;
      state = AsyncData(current.copyWith(loadingMore: false));
    } catch (_) {
      // The same split the music controllers make: release the paging
      // guard for every failure, surface the ones that are defects.
      if (!_gone(generation)) {
        state = AsyncData(current.copyWith(loadingMore: false));
      }
      rethrow;
    }
  }
}

final booksProvider = AsyncNotifierProvider<BooksController, BooksState>(
  BooksController.new,
  retry: retryUnlessRefused,
);

/// [books] narrowed to [filter], in the order they came.
///
/// [progress] answers the finished filter, so a hub whose play states
/// have not landed yet shows everything rather than guessing.
List<ItemSummary> arrangeBooks(
  List<ItemSummary> books,
  BookFilter filter,
  PlayProgressView progress,
) => <ItemSummary>[
  for (final book in books)
    if (switch (filter) {
      BookFilter.all => true,
      BookFilter.finished => progress[book.pid].finished,
      BookFilter.unfinished => !progress[book.pid].finished,
    })
      book,
];

/// The books the caller is part way through, most recently progressed
/// first, with how far: the continue-listening shelf. A listing of its
/// own, so it holds whatever the grid's order and pages are.
final booksContinueProvider = FutureProvider.autoDispose<HomeShelfItems>(
  (ref) => readShelf(
    ref,
    DiscoveryList.inProgress,
    mediaType: MediaType.audiobook,
    withProgress: true,
  ),
);
