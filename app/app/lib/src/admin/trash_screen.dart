import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/pending_actions.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'admin_console.dart';
import 'admin_providers.dart';

/// The server-side trash: what deletions parked, restorable per entry,
/// purgeable one at a time or all at once.
class TrashScreen extends ConsumerWidget {
  const TrashScreen({super.key});

  Future<void> _restore(
    BuildContext context,
    WidgetRef ref,
    TrashEntry entry,
  ) async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final restoring = ref.read(trashProvider.notifier);
    // A second restore of one entry finds it gone and says so after the
    // first one's success.
    await ref.read(pendingActionsProvider.notifier).run(
      PendingAction.trashRestore(entry.id),
      () async {
        try {
          await restoring.restore(entry.id);
          asked.settled(ShellChannel.trash, 'purge:${entry.id}');
          asked.messenger.answer(
            l10n.adminTrashRestored(entry.name),
            channel: ShellChannel.trash,
            subject: 'restore:${entry.id}',
          );
        } on WaxDeckApiException catch (error) {
          asked.failed(
            explainError(l10n, error),
            about: NotificationKind.administration,
            location: asked.location,
            channel: ShellChannel.trash,
            subject: 'restore:${entry.id}',
            name: l10n.adminTrashRestoreAction(entry.name),
          );
        }
      },
    );
  }

  /// One file, behind a plain confirmation: it is one file, its name is
  /// on screen, and the typed word is for the action that takes every
  /// one of them at once.
  Future<void> _purge(
    BuildContext context,
    WidgetRef ref,
    TrashEntry entry,
  ) async {
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(l10n.adminTrashPurgeTitle),
        content: WaxProse(l10n.adminTrashPurgeBody(entry.name)),
        actions: <Widget>[
          WaxButton(
            label: l10n.commonCancel,
            kind: WaxButtonKind.text,
            onPressed: () => Navigator.of(dialogContext).pop(false),
          ),
          WaxButton(
            label: l10n.adminTrashPurgeAction,
            kind: WaxButtonKind.destructive,
            semanticsId: SemanticsIds.trashPurgeConfirm,
            onPressed: () => Navigator.of(dialogContext).pop(true),
          ),
        ],
      ),
    );
    if (confirmed != true) return;
    try {
      final reclaimed = await ref.read(trashProvider.notifier).purge(entry.id);
      asked.settled(ShellChannel.trash, 'restore:${entry.id}');
      asked.messenger.answer(
        l10n.adminTrashPurged(entry.name, l10n.formatBytes(reclaimed)),
        channel: ShellChannel.trash,
        subject: 'purge:${entry.id}',
      );
    } on WaxDeckApiException catch (error) {
      asked.failed(
        explainError(l10n, error),
        about: NotificationKind.administration,
        location: asked.location,
        channel: ShellChannel.trash,
        subject: 'purge:${entry.id}',
        name: l10n.adminTrashPurgeRowAction(entry.name),
      );
    }
  }

  /// Emptying takes the typed word: it deletes files the server was
  /// holding precisely because somebody might want them back, and it is
  /// one press away from the row that restores one.
  Future<void> _empty(BuildContext context, WidgetRef ref) async {
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    final confirmed = await showTypedConfirm(
      context,
      title: l10n.adminTrashEmptyTitle,
      message: l10n.adminTrashEmptyBody,
      confirmWord: l10n.adminTrashEmptyWord,
      confirmLabel: l10n.adminTrashEmptyAction,
      fieldSemanticsId: SemanticsIds.confirmField,
      confirmSemanticsId: SemanticsIds.confirmAccept,
      cancelSemanticsId: SemanticsIds.confirmCancel,
    );
    if (!confirmed || !context.mounted) return;
    final container = ProviderScope.containerOf(context, listen: false);
    await container.read(pendingActionsProvider.notifier).run(
      PendingAction.trashEmpty,
      () async {
        try {
          final listed =
              container.read(trashProvider).value?.entries ??
              const <TrashEntry>[];
          final result = await container.read(trashProvider.notifier).empty();
          final size = l10n.formatBytes(result.reclaimedBytes);
          if (result.skippedReadOnly > 0) {
            asked.failed(
              l10n.adminTrashEmptiedKept(
                result.purged,
                size,
                result.skippedReadOnly,
              ),
              about: NotificationKind.administration,
              location: WaxRoute.trash,
              channel: ShellChannel.trash,
              subject: 'empty',
            );
            return;
          }
          for (final entry in listed) {
            asked
              ..settled(ShellChannel.trash, 'restore:${entry.id}')
              ..settled(ShellChannel.trash, 'purge:${entry.id}');
          }
          asked.say(
            l10n.adminTrashEmptied(result.purged, size),
            about: NotificationKind.administration,
            location: WaxRoute.trash,
            channel: ShellChannel.trash,
            subject: 'empty',
          );
        } on WaxDeckApiException catch (error) {
          asked.failed(
            explainError(l10n, error),
            about: NotificationKind.administration,
            location: WaxRoute.trash,
            channel: ShellChannel.trash,
            subject: 'empty',
            name: l10n.adminTrashEmptyAction,
          );
        }
      },
    );
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final sizeClass = WaxSizeClass.of(context);
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final trash = ref.watch(trashProvider);
    final includeRestored = ref.watch(trashIncludeRestoredProvider);
    final pending = ref.watch(pendingActionsProvider);
    return WaxScaffold(
      title: l10n.adminTrashTitle,
      largeTitle: false,
      semanticsId: SemanticsIds.adminTrash,
      onBack: adminBack(context),
      backSemanticsId: SemanticsIds.navBack,
      actions: <Widget>[
        WaxButton(
          label: l10n.adminTrashEmptyAction,
          kind: WaxButtonKind.destructive,
          semanticsId: SemanticsIds.trashEmpty,
          busy: ref
              .watch(pendingActionsProvider)
              .contains(PendingAction.trashEmpty),
          onPressed: () => _empty(context, ref),
        ),
      ],
      body: Padding(
        padding: sizeClass.gutter.add(
          const EdgeInsets.only(bottom: WaxSpace.s32),
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: <Widget>[
            WaxSettingRow(
              title: l10n.adminTrashShowRestoredTitle,
              control: WaxSwitch(
                label: l10n.adminTrashShowRestoredTitle,
                value: includeRestored,
                semanticsId: SemanticsIds.trashIncludeRestored,
                onChanged: (value) => ref
                    .read(trashIncludeRestoredProvider.notifier)
                    .toggle(value),
              ),
            ),
            const SizedBox(height: WaxSpace.s16),
            switch (trash) {
              AsyncData(:final value) => WaxTable<TrashEntry>(
                rows: value.entries,
                rowId: (entry) => entry.id,
                rowSemanticsId: SemanticsIds.trashRow,
                rowDetailSemanticsId: SemanticsIds.trashDetail,
                empty: EmptyState(
                  glyph: WaxIcons.delete,
                  title: l10n.adminTrashEmptyStateTitle,
                ),
                columns: <WaxColumn<TrashEntry>>[
                  WaxColumn<TrashEntry>(
                    label: l10n.adminTrashColumnFile,
                    priority: WaxColumnPriority.primary,
                    text: (entry) => entry.name,
                    cell: (context, entry) => Text(
                      entry.name,
                      style: WaxType.titleItem.copyWith(
                        color: entry.restoredAt == null
                            ? colors.textPrimary
                            : colors.textTertiary,
                      ),
                      overflow: TextOverflow.ellipsis,
                    ),
                  ),
                  WaxColumn<TrashEntry>(
                    label: l10n.adminTrashColumnLibrary,
                    width: 120,
                    text: (entry) => entry.libraryName ?? '',
                    cell: (context, entry) => Text(
                      entry.libraryName ?? '',
                      style: WaxType.bodySmall.copyWith(
                        color: colors.textSecondary,
                      ),
                      overflow: TextOverflow.ellipsis,
                    ),
                  ),
                  WaxColumn<TrashEntry>(
                    label: l10n.adminTrashColumnReason,
                    width: 140,
                    text: (entry) => _reasonLabel(l10n, entry),
                    cell: (context, entry) => Text(
                      _reasonLabel(l10n, entry),
                      style: WaxType.bodySmall.copyWith(
                        color: colors.textSecondary,
                      ),
                      overflow: TextOverflow.ellipsis,
                    ),
                  ),
                  WaxColumn<TrashEntry>(
                    label: l10n.adminTrashColumnSize,
                    width: 92,
                    numeric: true,
                    text: (entry) => l10n.formatBytes(entry.sizeBytes),
                    cell: (context, entry) => Text(
                      l10n.formatBytes(entry.sizeBytes),
                      style: WaxType.monoData.copyWith(
                        color: colors.textSecondary,
                      ),
                    ),
                  ),
                  WaxColumn<TrashEntry>(
                    label: l10n.adminTrashColumnTrashed,
                    width: 108,
                    text: (entry) => l10n.formatDate(entry.trashedAt),
                    cell: (context, entry) => Text(
                      l10n.formatDate(entry.trashedAt),
                      style: WaxType.monoData.copyWith(
                        color: colors.textSecondary,
                      ),
                    ),
                  ),
                ],
                trailing: (context, entry) => entry.restoredAt != null
                    ? const SizedBox.shrink()
                    : _RowActions(
                        entry: entry,
                        restoring: pending.contains(
                          PendingAction.trashRestore(entry.id),
                        ),
                        onRestore: () => _restore(context, ref, entry),
                        onPurge: () => _purge(context, ref, entry),
                      ),
              ),
              AsyncValue(hasError: true) => AsyncFailureCard.from(
                trash,
                title: l10n.adminTrashLoadError,
                onRetry: () => ref.invalidate(trashProvider),
              ),
              _ => const SkeletonShapes(shape: SkeletonShape.list),
            },
            const SizedBox(height: WaxSpace.s32),
            const _ArtworkCacheCard(),
          ],
        ),
      ),
    );
  }
}

/// The generated-artwork cache, on the page that already answers "what
/// is this server holding that it does not have to".
///
/// It sits beside the trash and is the opposite of it in the one way
/// that matters: the trash holds the only copy of a file and this holds
/// copies of pictures the catalog still has. Clearing it cannot lose
/// anything, which is why the action is a plain confirm rather than the
/// typed word emptying the trash takes.
class _ArtworkCacheCard extends ConsumerWidget {
  const _ArtworkCacheCard();

  Future<void> _clear(BuildContext context, WidgetRef ref) async {
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(l10n.adminThumbsClearTitle),
        content: WaxProse(l10n.adminThumbsClearBody),
        actions: <Widget>[
          WaxButton(
            label: l10n.commonCancel,
            kind: WaxButtonKind.text,
            onPressed: () => Navigator.of(dialogContext).pop(false),
          ),
          WaxButton(
            label: l10n.adminThumbsClearAction,
            semanticsId: SemanticsIds.thumbsClearConfirm,
            onPressed: () => Navigator.of(dialogContext).pop(true),
          ),
        ],
      ),
    );
    if (confirmed != true) return;
    try {
      final result = await ref.read(thumbnailCacheProvider.notifier).clear();
      asked.say(
        l10n.adminThumbsCleared(
          result.removed,
          l10n.formatBytes(result.freedBytes),
        ),
        about: NotificationKind.administration,
        location: WaxRoute.trash,
        channel: ShellChannel.trash,
        subject: 'artwork-cache',
      );
    } on WaxDeckApiException catch (error) {
      asked.failed(
        explainError(l10n, error),
        about: NotificationKind.administration,
        location: WaxRoute.trash,
        channel: ShellChannel.trash,
        subject: 'artwork-cache',
        name: l10n.adminThumbsTitle,
      );
    }
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final cache = ref.watch(thumbnailCacheProvider);
    return Semantics(
      identifier: SemanticsIds.thumbsCard,
      explicitChildNodes: true,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          SectionHeader(title: l10n.adminThumbsTitle),
          switch (cache) {
            AsyncData(:final value) => _CacheFigures(report: value),
            AsyncValue(hasError: true) => AsyncFailureCard.from(
              cache,
              title: l10n.adminThumbsTitle,
              onRetry: () => ref.invalidate(thumbnailCacheProvider),
            ),
            _ => const SkeletonShapes(shape: SkeletonShape.list),
          },
          if (cache.value case final report? when report.rows > 0) ...<Widget>[
            const SizedBox(height: WaxSpace.s16),
            WaxButton(
              label: l10n.adminThumbsClearAction,
              semanticsId: SemanticsIds.thumbsClear,
              onPressed: () => _clear(context, ref),
            ),
          ],
        ],
      ),
    );
  }
}

/// What the census says, in the order an operator reads it: what the
/// cache costs, what it was derived from, how old it is, and where it
/// sits on the ladder.
class _CacheFigures extends StatelessWidget {
  const _CacheFigures({required this.report});

  final ThumbnailCacheReport report;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    if (report.rows == 0) {
      return Text(
        l10n.adminThumbsEmpty,
        style: WaxType.bodySmall.copyWith(color: colors.textSecondary),
      );
    }
    final secondary = WaxType.bodySmall.copyWith(color: colors.textSecondary);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        Text(
          l10n.adminThumbsSize(l10n.formatBytes(report.bytes), report.rows),
          style: WaxType.titleItem.copyWith(color: colors.textPrimary),
        ),
        const SizedBox(height: WaxSpace.s4),
        Text(
          l10n.adminThumbsSources(
            report.sources,
            report.artSources,
            l10n.formatBytes(report.artSourceBytes),
          ),
          style: secondary,
        ),
        if (report.oldestAt case final oldest?) ...<Widget>[
          const SizedBox(height: WaxSpace.s4),
          Text(
            l10n.adminThumbsOldest(l10n.relativeSpaced(oldest)),
            style: secondary,
          ),
        ],
        const SizedBox(height: WaxSpace.s12),
        // The breakdown is a reading, not a set of controls: a pill
        // here would be a row of buttons that do nothing.
        Wrap(
          spacing: WaxSpace.s12,
          runSpacing: WaxSpace.s4,
          children: <Widget>[
            for (final rung in report.rungs)
              Text(
                l10n.adminThumbsRung(rung.size, rung.rows),
                style: WaxType.monoData.copyWith(color: colors.textTertiary),
              ),
          ],
        ),
      ],
    );
  }
}

/// Why a file was trashed, as words - or that it is back, which is
/// what the row says instead once it has been restored.
///
/// The contract keeps the reason an open string, so one this build has
/// not heard of draws as the server wrote it.
String _reasonLabel(AppLocalizations l10n, TrashEntry entry) {
  if (entry.restoredAt != null) return l10n.adminTrashReasonRestored;
  return switch (entry.reason) {
    'user' => l10n.adminTrashReasonUser,
    'prune' => l10n.adminTrashReasonPrune,
    'permanent' => l10n.adminTrashReasonPermanent,
    'book-merge' => l10n.adminTrashReasonBookMerge,
    'book-split' => l10n.adminTrashReasonBookSplit,
    'cue-split' => l10n.adminTrashReasonCueSplit,
    _ => entry.reason,
  };
}

class _RowActions extends StatelessWidget {
  const _RowActions({
    required this.entry,
    required this.restoring,
    required this.onRestore,
    required this.onPurge,
  });

  final TrashEntry entry;
  final bool restoring;
  final VoidCallback onRestore;
  final VoidCallback onPurge;

  /// The API types a pid by its prefix; `TrashEntry` carries no kind
  /// field, so the prefix is the contract's way of saying "episode".
  static const _episodePidPrefix = 'ep-';

  @override
  Widget build(BuildContext context) {
    // Episodes only reach the trash from before the podcast tree owned
    // its own files, and the server refuses to restore one into it. The
    // way back is re-downloading; purge still applies, so the row keeps
    // its other action rather than drawing a button that always fails.
    final restorable = !(entry.itemPid?.startsWith(_episodePidPrefix) ?? false);
    final l10n = context.l10n;
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: <Widget>[
        if (restorable)
          WaxIconButton(
            glyph: WaxIcons.refresh,
            label: l10n.adminTrashRestoreAction(entry.name),
            semanticsId: SemanticsIds.trashRestore(entry.id),
            busy: restoring,
            onPressed: onRestore,
          ),
        WaxIconButton(
          glyph: WaxIcons.delete,
          label: l10n.adminTrashPurgeRowAction(entry.name),
          semanticsId: SemanticsIds.trashPurge(entry.id),
          onPressed: onPurge,
        ),
      ],
    );
  }
}
