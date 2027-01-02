import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../metadata/tags_owed.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../settings/settings_registry.dart';
import '../shell/asked_from.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import '../sync/catalog_writes.dart';

const _healthRule = 'write-unsynced';

/// Confirms and performs a per-member detach: the track leaves the
/// release a MusicBrainz id pins it to and lands on the album its own
/// tags imply, an only track taking its album along.
///
/// Write-back is a switch, defaulted on. On it is what makes the detach
/// durable - the file still names the release otherwise, so the next
/// re-resolve adopts the track back - but a read-only library refuses
/// the whole call with it on, and the catalog-only detach the API
/// supports is the only way to fix a mis-scan there. A switch says
/// which one is happening; pinning it hid the choice and the failure.
/// A catalog-only detach whose file still names the release, or still has
/// what enrichment wrote there from it, says so and offers the same detach
/// again with write-back, which strips it. Where the track's library or the
/// server is read-only that repeat is refused, so the message points at the
/// health rule that keeps listing the file, with a way there for an
/// administrator only.
///
/// Takes no `ref`, like [confirmDeleteItem] beside it: the sheet that
/// offered this is popped before the server answers, so the listings
/// showing the track are told through the container.
Future<void> confirmDetachItem(
  BuildContext context, {
  required String pid,
  String? title,
}) async {
  final l10n = context.l10n;
  // Taken now: the sheet this came from is gone when the answer arrives.
  final router = GoRouter.of(context);
  final container = ProviderScope.containerOf(context, listen: false);
  final asked = AskedFrom.of(context);
  final writes = container.read(catalogWritesProvider);
  var writeBack = true;
  final confirmed = await showDialog<bool>(
    context: context,
    builder: (dialogContext) => StatefulBuilder(
      builder: (dialogContext, setDialogState) => WaxFormDialog(
        title: Text(l10n.libraryMenuDetachConfirmTitle),
        actions: <Widget>[
          WaxButton(
            label: l10n.commonCancel,
            kind: WaxButtonKind.text,
            onPressed: () => Navigator.of(dialogContext).pop(false),
          ),
          WaxButton(
            label: l10n.libraryMenuDetach,
            semanticsId: SemanticsIds.itemMenuDetachConfirm,
            onPressed: () => Navigator.of(dialogContext).pop(true),
          ),
        ],
        children: <Widget>[
          WaxProse(l10n.libraryMenuDetachConfirmBody),
          const SizedBox(height: WaxSpace.s12),
          WaxSettingRow(
            title: l10n.metadataWriteBackTitle,
            info: l10n.libraryMenuDetachWriteBackHelp,
            control: WaxSwitch(
              label: l10n.metadataWriteBackTitle,
              value: writeBack,
              semanticsId: SemanticsIds.itemMenuDetachWriteBack,
              onChanged: (v) => setDialogState(() => writeBack = v),
            ),
          ),
        ],
      ),
    ),
  );
  if (!(confirmed ?? false)) return;
  // What its file still owes is apart from a detach that was refused, so a
  // write that fails leaves both said.
  final owes = tagsOwedOf(pid, 'release');
  Future<void> detach({required bool strip, bool repeat = false}) async {
    // The repeat is asked for on the first one's bar, wherever that is.
    final from = repeat ? asked.again() : asked;
    try {
      final result = await container
          .read(repositoryProvider)
          .detachItem(pid, writeBack: strip);
      // Both albums, the one the track left and the one it landed on, and
      // the index that now lists one more. The server's hint is on its way
      // too; this is what makes the move show now.
      writes.landed();
      final named = result.stripsOwed != null;
      final owed = named || result.valuesOwed != null;
      final stuck = owed && result.readOnly;
      from.settled(ShellChannel.itemDetach, pid);
      final rule = l10n.healthWriteUnsynced;
      // A file that names the release is put back by a scan, which is the
      // more to say of one that has its label too.
      final text = switch ((owed, named)) {
        (false, _) => l10n.libraryMenuDetached,
        (_, true) when stuck => l10n.libraryMenuDetachedReadOnly(rule),
        (_, true) => l10n.libraryMenuDetachedStripsOwed,
        _ when stuck => l10n.libraryMenuDetachedValuesReadOnly(rule),
        _ => l10n.libraryMenuDetachedValuesOwed,
      };
      if (!owed && result.writeBackFailures.isEmpty) {
        from.messenger.answer(
          text,
          channel: ShellChannel.tagsOwed,
          subject: owes,
        );
        return;
      }
      // Without write-back the strip is one tap away, or the health
      // rule when the file cannot be written. With it the write was refused
      // or failed, and the lines under it say so.
      final admin = container.read(isAdminProvider);
      final health = WaxRoute.healthRule(_healthRule);
      final offersWrite = owed && !strip && !stuck;
      // Health is an administrator's page, so an uploader gets the message
      // alone.
      final offersHealth = stuck && !strip && admin;
      from.failed(
        <String>[
          text,
          if (result.writeBackFailures.isNotEmpty)
            l10n.metadataWriteBackWarning,
        ].join('\n'),
        about: NotificationKind.library,
        // The row has no Write to files: the rule that lists the file has
        // a fix, for who may open it.
        location: owed && !strip && admin ? health : from.location,
        details: [
          for (final failure in result.writeBackFailures)
            writeBackLine(l10n, failure),
        ],
        channel: ShellChannel.tagsOwed,
        subject: owes,
        name: title,
        actionLabel: offersWrite
            ? l10n.libraryMenuDetachWrite
            : offersHealth
            ? l10n.commonOpen
            : null,
        onAction: offersWrite
            ? () => unawaited(detach(strip: true, repeat: true))
            : offersHealth
            ? () => router.go(health)
            : null,
        actionReads: offersHealth && !offersWrite,
        actionSemanticsId: offersWrite
            ? SemanticsIds.itemMenuDetachWrite
            : offersHealth
            ? SemanticsIds.itemMenuDetachOpen
            : null,
        persist: owed && !strip,
      );
    } on WaxDeckApiException catch (e) {
      // A reason this build has no words for keeps the server's. The repeat
      // is a fixed request: the table's.
      from.failed(
        repeat ? explainError(l10n, e) : explainRefusal(l10n, e),
        about: NotificationKind.library,
        location: from.location,
        channel: ShellChannel.itemDetach,
        subject: pid,
        name: title,
      );
    }
  }

  await detach(strip: writeBack);
}
