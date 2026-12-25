import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../shell/async_box_face.dart' show AsyncFailureCard;
import '../shell/async_face.dart';
import '../shell/paged_scroll.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import 'account_shape.dart';
import 'admin_console.dart';
import 'people_add.dart';
import 'people_invites.dart';
import 'people_providers.dart';
import 'people_requests.dart';

/// What the People screen shows: every section, or one of them, each a
/// location of its own.
enum PeopleShow {
  all(WaxRoute.people),
  requests(WaxRoute.peopleRequests),
  invites(WaxRoute.peopleInvites),
  accounts(WaxRoute.peopleAccounts);

  const PeopleShow(this.location);

  final String location;

  /// What a location's query names (`WaxRoute.peopleShowParam`), all of it
  /// where it names nothing this screen has.
  static PeopleShow fromQuery(String? value) =>
      values.where((show) => show.name == value).firstOrNull ?? all;
}

/// Everybody of this server in one list: who waits to join, who is invited,
/// and the accounts.
class PeopleScreen extends ConsumerStatefulWidget {
  const PeopleScreen({this.show = PeopleShow.all, super.key});

  /// What is on screen, which is the location's: a chip goes to its
  /// location, so a reload or a copied link opens the same one.
  final PeopleShow show;

  @override
  ConsumerState<PeopleScreen> createState() => _PeopleScreenState();
}

class _PeopleScreenState extends ConsumerState<PeopleScreen> with PagedScroll {
  bool _shows(PeopleShow section) =>
      widget.show == PeopleShow.all || widget.show == section;

  @override
  void loadMore() {
    // The accounts are the last section, so the page's end is theirs.
    if (_shows(PeopleShow.accounts) && ref.exists(accountsProvider)) {
      ref.read(accountsProvider.notifier).loadMore();
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final waiting = ref.watch(waitingPeopleProvider).value ?? 0;
    String labelOf(PeopleShow show) => switch (show) {
      PeopleShow.all => l10n.adminPeopleShowAll,
      PeopleShow.requests => l10n.adminPeopleShowWaiting(waiting),
      PeopleShow.invites => l10n.adminPeopleShowInvited,
      PeopleShow.accounts => l10n.adminPeopleShowAccounts,
    };
    return WaxScaffold(
      title: l10n.adminPeopleTitle,
      largeTitle: false,
      semanticsId: SemanticsIds.adminPeople,
      controller: pagedScroll,
      onBack: adminBack(context),
      backSemanticsId: SemanticsIds.navBack,
      floating: WaxFab(
        glyph: WaxIcons.addPerson,
        label: l10n.adminPeopleAdd,
        semanticsId: SemanticsIds.personAdd,
        onPressed: () => showAddPersonSheet(context),
      ),
      slivers: <Widget>[
        SliverToBoxAdapter(
          child: Padding(
            padding: const EdgeInsets.symmetric(vertical: WaxSpace.s8),
            child: FilterChipRow(
              padding: WaxSizeClass.of(context).gutter,
              selected: widget.show.name,
              // Staying put on its own chip: a `go` would write a second
              // browser entry of what is already showing.
              onSelect: (name) => name == widget.show.name
                  ? null
                  : context.go(PeopleShow.values.byName(name).location),
              chips: <WaxFilterChip>[
                for (final show in PeopleShow.values)
                  WaxFilterChip(
                    name: show.name,
                    label: labelOf(show),
                    semanticsId: SemanticsIds.peopleShow(show.name),
                  ),
              ],
            ),
          ),
        ),
        SliverPadding(
          padding: WaxSizeClass.of(context).gutter.add(
            // Clear of the button over the last row.
            const EdgeInsets.only(
              top: WaxSpace.s8,
              bottom: WaxFab.size + 2 * WaxSpace.s16,
            ),
          ),
          sliver: SliverMainAxisGroup(slivers: _sections(l10n)),
        ),
      ],
    );
  }

  /// The sections there are, down to the first still being read for the
  /// first time, which stands for the ones under it: a section that turned
  /// up over one already on screen would push it away from under a finger.
  List<Widget> _sections(AppLocalizations l10n) {
    final alone = widget.show != PeopleShow.all;
    final sections = <Widget>[];
    const wait = SliverToBoxAdapter(
      child: SkeletonShapes(shape: SkeletonShape.list),
    );
    // All asked for before any is waited on.
    final requests = _shows(PeopleShow.requests)
        ? ref.watch(joinRequestsProvider)
        : null;
    final declined = _shows(PeopleShow.requests)
        ? ref.watch(declinedRequestsProvider)
        : null;
    final invites = _shows(PeopleShow.invites)
        ? ref.watch(invitesProvider)
        : null;
    final accounts = _shows(PeopleShow.accounts)
        ? ref.watch(accountsProvider)
        : null;

    var requestsFailed = false;
    if (requests != null) {
      switch (resolveAsyncFace(requests, isEmpty: (v) => v.rows.isEmpty)) {
        case AsyncFaceWaiting():
          return <Widget>[wait];
        case AsyncFaceEmpty():
          if (alone) sections.add(_Nobody(l10n.adminPeopleWaitingEmpty));
        case final AsyncFaceFailed<PeopleRows<JoinRequest>> failed:
          requestsFailed = true;
          sections.add(
            _Failed(
              failed: failed,
              title: l10n.adminPeopleWaitingLoadError,
              onRetry: () => ref
                ..invalidate(joinRequestsProvider)
                ..invalidate(declinedRequestsProvider),
            ),
          );
        case AsyncFaceLoaded(:final value):
          sections.add(_Waiting(value));
      }
    }

    // Under one card where who waits did not load either.
    if (declined != null && !requestsFailed) {
      switch (resolveAsyncFace(declined, isEmpty: (v) => v.rows.isEmpty)) {
        case AsyncFaceWaiting():
          return <Widget>[...sections, wait];
        case AsyncFaceEmpty():
          break;
        case final AsyncFaceFailed<PeopleRows<JoinRequest>> failed:
          sections.add(
            _Failed(
              failed: failed,
              title: l10n.adminRequestsDeclinedLoadError,
              onRetry: () => ref.invalidate(declinedRequestsProvider),
            ),
          );
        case AsyncFaceLoaded(:final value):
          sections.add(_Declined(value));
      }
    }

    if (invites != null) {
      switch (resolveAsyncFace(invites, isEmpty: (v) => v.isEmpty)) {
        case AsyncFaceWaiting():
          return <Widget>[...sections, wait];
        case AsyncFaceEmpty():
          if (alone) sections.add(_Nobody(l10n.adminInvitesEmpty));
        case final AsyncFaceFailed<List<Invite>> failed:
          sections.add(
            _Failed(
              failed: failed,
              title: l10n.adminInvitesLoadError,
              onRetry: () => ref.invalidate(invitesProvider),
            ),
          );
        case AsyncFaceLoaded(:final value):
          sections.add(_Invited(value));
      }
    }

    if (accounts != null) {
      switch (resolveAsyncFace(accounts)) {
        case AsyncFaceWaiting() || AsyncFaceEmpty():
          return <Widget>[...sections, wait];
        case final AsyncFaceFailed<PeopleRows<UserAccount>> failed:
          sections.add(
            _Failed(
              failed: failed,
              title: l10n.adminUsersLoadError,
              onRetry: () => ref.invalidate(accountsProvider),
            ),
          );
        case AsyncFaceLoaded(:final value):
          fillViewportWhile(
            value.hasMore && !value.loadingMore,
            at: value.rows,
          );
          sections.add(_Accounts(value));
      }
    }
    return sections;
  }
}

/// A section that did not load, in its own place.
class _Failed extends StatelessWidget {
  const _Failed({
    required this.failed,
    required this.title,
    required this.onRetry,
  });

  final AsyncFaceFailed<Object?> failed;
  final String title;
  final VoidCallback onRetry;

  @override
  Widget build(BuildContext context) => SliverToBoxAdapter(
    child: Padding(
      padding: const EdgeInsets.only(bottom: WaxSpace.s24),
      child: AsyncFailureCard(failed: failed, title: title, onRetry: onRetry),
    ),
  );
}

/// What a section on its own says with nothing in it.
class _Nobody extends StatelessWidget {
  const _Nobody(this.words);

  final String words;

  @override
  Widget build(BuildContext context) => SliverToBoxAdapter(child: _Line(words));
}

class _Line extends StatelessWidget {
  const _Line(this.words);

  final String words;

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.symmetric(vertical: WaxSpace.s12),
    child: Text(
      words,
      style: WaxType.body.copyWith(color: WaxColors.of(context).textSecondary),
    ),
  );
}

class _Waiting extends ConsumerWidget {
  const _Waiting(this.requests);

  final PeopleRows<JoinRequest> requests;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    return SliverToBoxAdapter(
      child: Semantics(
        identifier: SemanticsIds.peopleWaiting,
        container: true,
        explicitChildNodes: true,
        child: Padding(
          padding: const EdgeInsets.only(bottom: WaxSpace.s24),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: <Widget>[
              SectionHeader(title: l10n.adminPeopleShowWaiting(0)),
              for (final request in requests.rows)
                WaitingRow(key: ValueKey<String>(request.id), request: request),
              if (requests.hasMore)
                _More(
                  rows: requests,
                  onLoadMore: () =>
                      ref.read(joinRequestsProvider.notifier).loadMore(),
                ),
            ],
          ),
        ),
      ),
    );
  }
}

class _More extends StatelessWidget {
  const _More({required this.rows, required this.onLoadMore});

  final PeopleRows<JoinRequest> rows;
  final VoidCallback onLoadMore;

  @override
  Widget build(BuildContext context) => LoadMoreFooter(
    label: context.l10n.adminPeopleLoadMore,
    loading: rows.loadingMore,
    semanticsId: SemanticsIds.peopleLoadMore,
    onLoadMore: onLoadMore,
  );
}

/// The invites that work, and behind a heading of their own the ones that
/// no longer do.
class _Invited extends StatelessWidget {
  const _Invited(this.invites);

  final List<Invite> invites;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final live = <Widget>[];
    final past = <Widget>[];
    for (final invite in invites) {
      (invite.state == InviteState.live ? live : past).add(
        InviteRow(key: ValueKey<String>(invite.id), invite: invite),
      );
    }
    return SliverToBoxAdapter(
      child: Semantics(
        identifier: SemanticsIds.peopleInvited,
        container: true,
        explicitChildNodes: true,
        child: Padding(
          padding: const EdgeInsets.only(bottom: WaxSpace.s24),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: <Widget>[
              SectionHeader(title: l10n.adminPeopleShowInvited),
              ...live,
              if (past.isNotEmpty)
                WaxDisclosure(
                  title: l10n.adminInvitesPast,
                  semanticsId: SemanticsIds.invitesPast,
                  children: past,
                ),
            ],
          ),
        ),
      ),
    );
  }
}

/// The requests that were declined, for as long as the server keeps them,
/// closed until somebody looks for one.
class _Declined extends ConsumerWidget {
  const _Declined(this.requests);

  final PeopleRows<JoinRequest> requests;

  @override
  Widget build(BuildContext context, WidgetRef ref) => SliverToBoxAdapter(
    child: Padding(
      padding: const EdgeInsets.only(bottom: WaxSpace.s24),
      child: WaxDisclosure(
        title: context.l10n.adminRequestsDeclinedTitle,
        semanticsId: SemanticsIds.requestsDeclined,
        children: <Widget>[
          for (final request in requests.rows)
            DeclinedRow(key: ValueKey<String>(request.id), request: request),
          if (requests.hasMore)
            _More(
              rows: requests,
              onLoadMore: () =>
                  ref.read(declinedRequestsProvider.notifier).loadMore(),
            ),
        ],
      ),
    ),
  );
}

class _Accounts extends StatelessWidget {
  const _Accounts(this.accounts);

  final PeopleRows<UserAccount> accounts;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final facts = WaxType.bodySmall.copyWith(color: colors.textSecondary);
    return SliverToBoxAdapter(
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: <Widget>[
          SectionHeader(title: l10n.adminPeopleShowAccounts),
          WaxTable<UserAccount>(
            rows: accounts.rows,
            rowId: (user) => user.id,
            rowSemanticsId: SemanticsIds.userRow,
            rowDetailSemanticsId: SemanticsIds.userDetail,
            onRowTap: (user) => openAccount(context, user),
            empty: _Line(l10n.adminUsersEmptyTitle),
            columns: <WaxColumn<UserAccount>>[
              WaxColumn<UserAccount>(
                label: l10n.adminUsersColumnAccount,
                priority: WaxColumnPriority.primary,
                text: (user) => user.username,
                cell: (context, user) => Text(
                  personName(l10n, user.username, user.displayName),
                  style: WaxType.titleItem.copyWith(color: colors.textPrimary),
                  overflow: TextOverflow.ellipsis,
                ),
              ),
              WaxColumn<UserAccount>(
                label: l10n.adminUsersColumnRoles,
                width: 140,
                text: (user) => _roles(l10n, user),
                cell: (context, user) => Text(
                  _roles(l10n, user),
                  style: facts,
                  overflow: TextOverflow.ellipsis,
                ),
              ),
              WaxColumn<UserAccount>(
                label: l10n.adminUsersColumnState,
                width: 116,
                text: (user) => _state(l10n, user),
                cell: (context, user) => Text(
                  _state(l10n, user),
                  style: user.disabled
                      ? facts.copyWith(color: colors.error)
                      : facts,
                ),
              ),
              WaxColumn<UserAccount>(
                label: l10n.adminUsersColumnUploads,
                width: 128,
                priority: WaxColumnPriority.detail,
                text: (user) => _uploads(l10n, user),
                cell: (context, user) => Text(
                  _uploads(l10n, user),
                  style: WaxType.monoData.copyWith(color: colors.textSecondary),
                ),
              ),
            ],
          ),
          if (accounts.loadingMore)
            const SkeletonShapes(shape: SkeletonShape.list, count: 1),
        ],
      ),
    );
  }

  /// The roles of an account as words. One this build has never heard of
  /// shows as its own token, and an account with none at all is an
  /// ordinary one, which is what the server means by an empty list. An
  /// administrator can hold the ordinary one too, which adds nothing.
  static String _roles(AppLocalizations l10n, UserAccount user) {
    if (user.roles.contains('admin')) {
      return AccountPreset.administrator.labelOf(l10n);
    }
    return (user.roles.isEmpty ? const ['user'] : user.roles)
        .map(
          (role) => role == 'user' ? AccountPreset.member.labelOf(l10n) : role,
        )
        .join(', ');
  }

  static String _state(AppLocalizations l10n, UserAccount user) =>
      user.disabled ? l10n.adminUsersStateDisabled : l10n.adminUsersStateActive;

  /// The account's pending-upload allowance, as the console reads it:
  /// what may wait in staging, not what has been contributed.
  /// Megabytes, not the byte formatter's own choice of unit: the field
  /// that sets this is labelled in megabytes, and a column answering a
  /// 2048 with "2.0 GB" is the two halves of one setting disagreeing.
  static String _uploads(AppLocalizations l10n, UserAccount user) {
    if (!user.uploadEnabled) return l10n.adminUsersUploadsNone;
    final quota = user.uploadQuotaBytes;
    if (quota == null || quota == 0) return l10n.adminUsersUploadsUnlimited;
    return l10n.adminUsersUploadsMb(quota ~/ (1024 * 1024));
  }
}
