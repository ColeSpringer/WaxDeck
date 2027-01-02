import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../metadata/tags_owed.dart';
import '../settings/integrations_sections.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'notifications_controller.dart';
import 'open_notification.dart';

/// Asks what files still owe as the screen opens, as opening the bell does.
final _openedProvider = Provider.autoDispose<void>(
  (ref) => unawaited(settleWrittenTags(ref.container)),
);

/// Notifications as a topic: what happened, and how this account is told
/// about it.
///
/// The bell in the top app bar is the peek at the first half; this is
/// the destination, and the reason it is one is the second half: the
/// delivery targets were a row inside a settings section nobody looking
/// for "stop telling me about this" would think to open. Both halves on
/// one screen answer the whole question.
///
/// The list is the account's own inbox, which the server keeps and
/// prunes, merged with what this device had to say: its finished transfer
/// and each report nobody had just asked for, while the app is open, and
/// each problem, which outlives a relaunch here. None of the device's own
/// reaches another, because there was never anything for the server to
/// keep.
///
/// Read is a state here rather than a disappearance: unread rows are
/// emphasized and say so, and dealing with one leaves it in place,
/// greyed. Delete is what removes one, and it is per row.
class NotificationsScreen extends ConsumerWidget {
  const NotificationsScreen({super.key});

  /// The row's detail line, or null where it has none to add.
  ///
  /// Null rather than an empty string, so the subtitle is built with one
  /// join instead of a conditional at every use.
  static String? _detailOrNull(WaxNotification row, AppLocalizations l10n) {
    final detail = row.detailOf(l10n);
    return detail.isEmpty ? null : detail;
  }

  static Future<void> _copy(BuildContext context, WaxNotification row) async {
    final copied = context.l10n.bellCopied;
    final messenger = ShellMessenger.of(context);
    await Clipboard.setData(ClipboardData(text: row.wholeText));
    messenger.answer(copied, channel: ShellChannel.notifications);
  }

  Future<void> _confirmClear(
    BuildContext context,
    NotificationsController notifier,
  ) async {
    final l10n = context.l10n;
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        key: const Key('notifications-clear-dialog'),
        title: Text(l10n.bellClearTitle),
        content: WaxProse(l10n.bellClearConfirm),
        actions: <Widget>[
          WaxButton(
            label: l10n.commonCancel,
            kind: WaxButtonKind.text,
            onPressed: () => Navigator.of(context).pop(),
          ),
          WaxButton(
            label: l10n.bellClear,
            semanticsId: SemanticsIds.notificationsClearConfirm,
            onPressed: () => Navigator.of(context).pop(true),
          ),
        ],
      ),
    );
    if (confirmed ?? false) await notifier.clear();
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final colors = WaxColors.of(context);
    ref.watch(_openedProvider);
    final view = ref.watch(notificationsViewProvider);
    final rows = view.rows;
    final notifier = ref.read(notificationsProvider.notifier);
    return WaxScaffold(
      title: l10n.bellTitle,
      largeTitle: false,
      semanticsId: SemanticsIds.notificationsScreen,
      onBack: () => context.back(),
      backSemanticsId: SemanticsIds.navBack,
      actions: <Widget>[
        if (view.badge > 0)
          WaxIconButton(
            glyph: WaxIcons.check,
            label: l10n.bellMarkAllRead,
            semanticsId: SemanticsIds.notificationsMarkAllRead,
            onPressed: () => unawaited(notifier.markAllRead()),
          ),
        if (rows.any((row) => row.resolved))
          WaxIconButton(
            glyph: WaxIcons.archive,
            label: l10n.bellClearCompleted,
            semanticsId: SemanticsIds.notificationsClearCompleted,
            // No confirm: a resolved row says what was done and carries
            // nothing anybody has yet to act on.
            onPressed: () => unawaited(notifier.clearCompleted()),
          ),
        if (rows.isNotEmpty)
          WaxIconButton(
            glyph: WaxIcons.close,
            label: l10n.bellClear,
            semanticsId: SemanticsIds.notificationsClear,
            // Asked first, because this one is not a tidy-up: the inbox
            // is ninety days of history shared by every device on the
            // account, read rows included, and nothing brings it back.
            onPressed: () => unawaited(_confirmClear(context, notifier)),
          ),
      ],
      body: Padding(
        padding: WaxSizeClass.of(context).gutter
            .add(const EdgeInsets.only(bottom: WaxSpace.s32)),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: <Widget>[
            SectionHeader(title: l10n.bellActivityTitle),
            Text(
              l10n.bellActivityBlurb,
              style: WaxType.bodySmall.copyWith(color: colors.textSecondary),
            ),
            const SizedBox(height: WaxSpace.s8),
            if (rows.isEmpty)
              EmptyState(
                glyph: WaxIcons.bell,
                title: l10n.bellEmptyTitle,
                message: l10n.bellEmptyMessage,
              )
            else
              for (final row in rows)
                WaxOptionRow(
                  // The row's own identity, not what it is about: the
                  // inbox keeps ninety days, so two nightly backups are
                  // two rows saying the same thing, and a key drawn
                  // from the event alone would be the same key twice.
                  key: ValueKey(row.semanticsId),
                  glyph: row.glyph,
                  title: row.messageOf(l10n),
                  // What happened, then whether it has been dealt with
                  // and when. The detail is the server's own wording,
                  // which is the only place the particular episode,
                  // show or playlist is named.
                  subtitle: <String>[
                    ?_detailOrNull(row, l10n),
                    l10n.bellRowWhen(
                      row.read
                          ? l10n.bellReadOverline
                          : l10n.bellUnreadOverline,
                      l10n.relativeSpaced(row.at),
                    ),
                  ].join('\n'),
                  // A report's sentence is the whole of its news, and can
                  // name several files, as a download's can its videos. A
                  // problem is said nowhere else.
                  subtitleMaxLines: row.problem
                      ? null
                      : row.isReport ||
                            row.kind == NotificationKind.downloadIncomplete
                      ? 40
                      : 4,
                  semanticsId: row.semanticsId,
                  // Unread rows are emphasized and say so: the overline
                  // carries the state in words, because colour alone
                  // reaches neither a screen reader nor everybody
                  // looking at it.
                  active: !row.read,
                  // The subtitle already says Unread; the house word for
                  // an active row is Playing.
                  activeLabel: null,
                  trailing: switch (row.rowId) {
                    final id? => Row(
                      mainAxisSize: MainAxisSize.min,
                      children: <Widget>[
                        if (row.problem)
                          WaxIconButton(
                            glyph: WaxIcons.share,
                            label: l10n.bellCopy,
                            semanticsId: SemanticsIds.notificationCopy(id),
                            onPressed: () => unawaited(_copy(context, row)),
                          ),
                        WaxIconButton(
                          glyph: WaxIcons.close,
                          label: l10n.bellDelete,
                          semanticsId: SemanticsIds.notificationDelete(id),
                          onPressed: () => row.fromInbox
                              ? unawaited(notifier.delete(id))
                              : ref
                                    .read(localNotificationsProvider.notifier)
                                    .delete(row),
                        ),
                      ],
                    ),
                    null => const WaxIcon(WaxIcons.forward, size: 16),
                  },
                  // A resolved row has nowhere left to go: what it
                  // pointed at is done, or gone.
                  onTap: row.resolved
                      ? null
                      : () => openNotification(context, row),
                ),
            const SizedBox(height: WaxSpace.s24),
            const PersonalNotificationTargetsSection(),
          ],
        ),
      ),
    );
  }
}
