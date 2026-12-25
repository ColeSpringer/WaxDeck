import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_riverpod/misc.dart' show ProviderBase;
import 'package:waxdeck_api/waxdeck_api.dart';

import '../auth/auth_controller.dart';
import '../providers.dart';
import '../sync/refresh_in_place.dart';

/// A list of the People screen, as far as it was read.
class PeopleRows<RowT> {
  const PeopleRows({
    required this.rows,
    this.nextCursor,
    this.loadingMore = false,
  });

  final List<RowT> rows;
  final String? nextCursor;
  final bool loadingMore;

  bool get hasMore => nextCursor != null;
}

/// Pages one of the People screen's lists with keyset cursors, and reads
/// it again in place: rows on screen stay while it does, and what a
/// refresh missed is asked again by itself.
abstract class PeopleListController<RowT>
    extends AsyncNotifier<PeopleRows<RowT>>
    with RefreshedInPlace<RowT, PeopleRows<RowT>> {
  static const pageSize = 50;

  Future<PagedRows<RowT>> readPage(
    WaxDeckRepository repository,
    String? cursor,
  );

  @override
  int get pageRows => pageSize;

  @override
  int? get walkLimit => 1;

  @override
  PeopleRows<RowT> shape(PagedRows<RowT> held, {required bool loadingMore}) =>
      PeopleRows<RowT>(
        rows: held.rows,
        nextCursor: held.nextCursor,
        loadingMore: loadingMore,
      );

  @override
  Future<PagedRows<RowT>> readRows({
    required int want,
    String? from,
    int? maxPages,
    bool Function()? stop,
  }) {
    final repository = ref.read(repositoryProvider);
    return walkRows(
      (cursor) => readPage(repository, cursor),
      want: want,
      from: from,
      maxPages: maxPages,
      stop: stop,
    );
  }

  @override
  Future<PeopleRows<RowT>> build() {
    final account = ref.watch(signedInAccountProvider);
    final repository = ref.watch(repositoryProvider);
    return buildInPlace(source: (account, repository));
  }

  Future<void> loadMore() => loadMoreInPlace();
}

/// The accounts, by name.
class AccountsController extends PeopleListController<UserAccount> {
  @override
  ProviderBase<Object?> get self => accountsProvider;

  @override
  Object rowKey(UserAccount row) => row.id;

  @override
  Future<PagedRows<UserAccount>> readPage(
    WaxDeckRepository repository,
    String? cursor,
  ) async {
    final page = await repository.listUsers(
      cursor: cursor,
      limit: PeopleListController.pageSize,
    );
    return (rows: page.users, nextCursor: page.nextCursor);
  }
}

final accountsProvider =
    AsyncNotifierProvider<AccountsController, PeopleRows<UserAccount>>(
      AccountsController.new,
      retry: retryUnlessRefused,
    );

/// Who waits to join, the first to ask first.
class JoinRequestsController extends PeopleListController<JoinRequest> {
  /// The state of the requests it lists.
  String get listed => 'waiting';

  @override
  ProviderBase<Object?> get self => joinRequestsProvider;

  @override
  Object rowKey(JoinRequest row) => row.id;

  @override
  Future<PagedRows<JoinRequest>> readPage(
    WaxDeckRepository repository,
    String? cursor,
  ) async {
    final page = await repository.listJoinRequests(
      state: listed,
      cursor: cursor,
      limit: PeopleListController.pageSize,
    );
    return (rows: page.requests, nextCursor: page.nextCursor);
  }

  /// Takes [id] off the list, decided, ahead of the read that says so.
  void decided(String id) => rewriteInPlace(
    (rows) => <JoinRequest>[
      for (final row in rows)
        if (row.id != id) row,
    ],
  );
}

final joinRequestsProvider =
    AsyncNotifierProvider<JoinRequestsController, PeopleRows<JoinRequest>>(
      JoinRequestsController.new,
      retry: retryUnlessRefused,
    );

/// Who was declined, the last one first, for as long as the server keeps
/// that.
class DeclinedRequestsController extends JoinRequestsController {
  @override
  String get listed => 'declined';

  @override
  ProviderBase<Object?> get self => declinedRequestsProvider;
}

final declinedRequestsProvider =
    AsyncNotifierProvider<DeclinedRequestsController, PeopleRows<JoinRequest>>(
      DeclinedRequestsController.new,
      retry: retryUnlessRefused,
    );

/// Every invite, live and past, the newest first.
final invitesProvider = FutureProvider<List<Invite>>((ref) {
  ref.watch(signedInAccountProvider);
  return ref.watch(repositoryProvider).listInvites();
}, retry: retryUnlessRefused);

/// How many people wait to join, for the count beside Admin and People. The
/// sidebar holds it for an administrator, so it is read again for the
/// `people` marker and for this session's own decisions. It draws as
/// nothing on failure, so it does not retry. Keyed on the account, as the
/// lists are.
final waitingPeopleProvider = FutureProvider<int>((ref) async {
  ref.watch(signedInAccountProvider);
  final page = await ref.watch(repositoryProvider).listJoinRequests(limit: 1);
  return page.waiting;
}, retry: (_, _) => null);

/// The People screen's lists that page, which refresh in place.
final peopleLists = <ProviderBase<Object?>>[
  joinRequestsProvider,
  declinedRequestsProvider,
  accountsProvider,
];

/// All that a request, an invite or an account moves: a request approved is
/// an account, an account deleted is a name an invite no longer leads to.
final peopleReads = <ProviderBase<Object?>>[
  ...peopleLists,
  invitesProvider,
  waitingPeopleProvider,
];

/// Reads again what a change made here moved, where it is on screen.
void peopleMoved(ProviderContainer container) =>
    peopleReads.forEach(container.invalidate);

/// [peopleMoved], [request] having been decided: it is nobody's to answer
/// any more, so its row goes at once.
void requestDecided(ProviderContainer container, JoinRequest request) {
  final list = request.state == JoinRequestState.declined
      ? declinedRequestsProvider
      : joinRequestsProvider;
  if (container.exists(list)) {
    container.read(list.notifier).decided(request.id);
  }
  peopleMoved(container);
}
