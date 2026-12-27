import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../shell/asked_from.dart';
import '../shell/async_sliver_face.dart';
import '../shell/paged_scroll.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'share_dialog.dart';
import 'share_rows.dart';
import 'shares_controller.dart';

/// The caller's share links: what each one opens, how often it has been
/// played, and when it stops working, with copy and revoke per row.
///
/// A place beneath settings rather than beside it, so the Account
/// section's own row goes here rather than pushing: a stranger opening
/// this location gets the page with settings underneath, and back lands
/// where the tap came from.
class SharesScreen extends ConsumerStatefulWidget {
  const SharesScreen({super.key});

  @override
  ConsumerState<SharesScreen> createState() => _SharesScreenState();
}

class _SharesScreenState extends ConsumerState<SharesScreen> with PagedScroll {
  @override
  void loadMore() => ref.read(sharesProvider.notifier).loadMore();

  Future<void> _copy(Share share) async {
    final l10n = context.l10n;
    final from = AskedFrom.of(context);
    await Clipboard.setData(
      ClipboardData(text: shareAbsoluteUrl(ref, share.url)),
    );
    from.messenger.answer(l10n.sharingLinkCopied, channel: ShellChannel.shares);
  }

  Future<void> _revoke(Share share) async {
    final l10n = context.l10n;
    // Read now: the answer is said once the screen has gone too.
    final from = AskedFrom.of(context);
    try {
      await ref.read(sharesProvider.notifier).revoke(share.pid);
      from.messenger.answer(
        l10n.sharingLinkRevoked,
        channel: ShellChannel.shares,
        subject: share.pid,
      );
    } on WaxDeckApiException catch (e) {
      from.failed(
        explainError(l10n, e),
        about: NotificationKind.settings,
        location: WaxRoute.shares,
        channel: ShellChannel.shares,
        subject: share.pid,
        name: share.targetTitle,
      );
    }
  }

  @override
  Widget build(BuildContext context) {
    final shares = ref.watch(sharesProvider);
    fillViewportWhile(
      (shares.value?.hasMore ?? false) && !(shares.value?.loadingMore ?? true),
      at: shares.value?.shares,
    );

    return WaxScaffold(
      title: context.l10n.sharingTitle,
      largeTitle: false,
      controller: pagedScroll,
      onBack: () => context.back(fallback: WaxRoute.settings),
      backSemanticsId: SemanticsIds.navBack,
      slivers: <Widget>[
        AsyncSliverFace<SharesState>(
          state: shares,
          errorTitle: context.l10n.sharingLoadError,
          onRetry: () => ref.invalidate(sharesProvider),
          isEmpty: (value) => value.shares.isEmpty,
          empty: (context, _) => SliverFillRemaining(
            hasScrollBody: false,
            child: EmptyState(
              title: context.l10n.sharingEmptyTitle,
              message: context.l10n.sharingEmptyMessage,
              glyph: WaxIcons.share,
              semanticsId: SemanticsIds.sharesEmpty,
            ),
          ),
          builder: (context, value) =>
              ShareRows(rows: value.shares, onCopy: _copy, onRevoke: _revoke),
        ),
        if (shares.value?.loadingMore ?? false)
          const SliverToBoxAdapter(
            child: SkeletonShapes(shape: SkeletonShape.list, count: 1),
          ),
        const SliverToBoxAdapter(child: SizedBox(height: WaxSpace.s32)),
      ],
    );
  }
}
