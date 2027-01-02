import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import '../sync/catalog_writes.dart';
import 'item_provenance.dart';

/// The lock beside a field: what a press does, and who holds it. A person's
/// is drawn filled and a match's in outline.
class FieldLockButton extends StatelessWidget {
  const FieldLockButton({
    required this.field,
    required this.label,
    required this.lock,
    required this.onPressed,
    this.detail,
    super.key,
  });

  /// The endpoint's name for the field.
  final String field;

  /// What the field is called.
  final String label;

  /// Who holds the lock, null while the field is not locked.
  final LockHolder? lock;

  /// What the lock does here besides keeping the value.
  final String? detail;

  final VoidCallback? onPressed;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final lock = this.lock;
    final lines = [
      if (lock != null)
        switch (lock.service) {
          _ when lock.person => l10n.metadataLockedByPerson,
          final service? => l10n.metadataLockedByMatch(service),
          null => l10n.metadataLockedByUnnamedMatch,
        },
      ?detail,
    ];
    return WaxIconButton(
      glyph: lock == null ? WaxIcons.lockOpen : WaxIcons.lock,
      label: lock == null
          ? l10n.metadataLockField(label)
          : l10n.metadataUnlockField(label),
      detail: lines.isEmpty ? null : lines.join('\n'),
      active: lock?.person ?? false,
      size: 16,
      color: lock == null ? null : WaxColors.of(context).accent,
      semanticsId: SemanticsIds.fieldLock(field),
      onPressed: onPressed,
    );
  }
}

/// The locks a form's visitor put beside what was typed and not saved yet.
/// They are meant for that, so its save passes them, and no lock of anybody
/// else's.
class LocksOverTyped {
  final _fields = <String>{};

  /// A press on the button beside [field] went through.
  void pressed(String field, {required bool locked, required bool typed}) {
    if (locked && typed) {
      _fields.add(field);
    } else {
      _fields.remove(field);
    }
  }

  /// Whether a save of [edited] meets these locks, and no other of a
  /// person's. A match's stops no save.
  bool passed(Iterable<String> edited, LockHolder? Function(String) lockOf) =>
      edited.any(_fields.contains) &&
      edited.every(
        (field) => _fields.contains(field) || !(lockOf(field)?.person ?? false),
      );

  /// Those of [edited] these hold. A save that locks nothing takes the locks
  /// of what it writes off, so it puts these on again.
  List<String> among(Iterable<String> edited) =>
      edited.where(_fields.contains).toList();

  /// [edited] are saved: what is typed next is a new edit.
  void saved(Iterable<String> edited) => _fields.removeAll(edited);
}

/// Locks the fields of an artist, an album or a release group, and unlocks
/// them. Made before whatever a form waits for, which may outlast the form.
class EntityLocks {
  EntityLocks.of(
    BuildContext context,
    WidgetRef ref, {
    required this.entityType,
    required this.pid,
    required this.title,
    this.inline,
  }) : _asked = AskedFrom.of(context),
       _l10n = context.l10n,
       _writes = ref.read(catalogWritesProvider),
       _repository = ref.read(repositoryProvider);

  final String entityType;
  final String pid;
  final String? title;

  /// Says a refusal in a sheet too, which hides the shell's bar.
  final void Function(String refusal)? inline;

  final AskedFrom _asked;
  final AppLocalizations _l10n;
  final CatalogWrites _writes;
  final WaxDeckRepository _repository;

  /// Locks [field], called [label], or unlocks it, and answers whether it
  /// did. The row shows how that went, once its form has read the entity
  /// again. A refusal is kept as the item form's is.
  Future<bool> set(String field, String label, {required bool locked}) async {
    final subject = 'lock-$field:$pid';
    try {
      await _repository.setEntityLocks(
        entityType,
        pid,
        fields: [field],
        locked: locked,
      );
      _writes.landed();
      _asked.settled(ShellChannel.metadata, subject);
      return true;
    } on WaxDeckApiException catch (e) {
      final refusal = explainError(_l10n, e);
      if (_asked.overPage && _asked.stillThere) inline?.call(refusal);
      _asked.failed(
        refusal,
        about: NotificationKind.library,
        location: WaxRoute.metadata(pid),
        channel: ShellChannel.metadata,
        subject: subject,
        name: switch (title) {
          null => null,
          final title => _l10n.bellNameOf(
            title,
            _l10n.metadataLockField(label),
          ),
        },
      );
      return false;
    }
  }
}
