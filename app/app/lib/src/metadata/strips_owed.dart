import 'dart:async';

import 'package:flutter/widgets.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import '../auth/auth_controller.dart';
import '../l10n/l10n.dart';
import '../providers.dart';
import '../settings/settings_registry.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import '../sync/catalog_writes.dart';

/// What an album's or release group's edit says when member files still
/// name a MusicBrainz ID it cleared, taken before the write is sent so
/// the words and the follow-up outlive the pane that asked.
///
/// A clear sent with write-back off leaves the old ID in the files, and
/// the same clear sent again with write-back (and force, as the first
/// one locked the field) strips it. That is offered only where the files
/// can take it: when write-back was already on they refused it, and when
/// the clear merged or moved albums the files sit under another entity,
/// so those point at the health rule whose fix strips them. A read-only
/// server refuses the write every time, so it points there too.
class StripsOwed {
  StripsOwed.of(
    BuildContext context, {
    required this.entityType,
    required this.pid,
    required this.writeBack,
    required this.lock,
  }) : _container = ProviderScope.containerOf(context, listen: false),
       _router = GoRouter.of(context),
       _l10n = context.l10n {
    _messenger = _container.read(shellMessengerProvider);
  }

  static const _rule = 'write-unsynced';

  final String entityType;
  final String pid;

  /// What the first save sent for write-back and lock.
  final bool writeBack;
  final bool lock;
  final ProviderContainer _container;
  final GoRouter _router;
  final AppLocalizations _l10n;
  late final ShellMessenger _messenger;

  /// Says what [result] leaves owed and returns true, or returns false
  /// when no file does.
  bool say(MetadataEditResult result) {
    final count = result.stripsOwed;
    if (count == null) return false;
    if (!writeBack &&
        result.mergedInto == null &&
        result.movedAlbums.isEmpty &&
        !_container.read(serverReadOnlyProvider)) {
      _messenger.show(
        _l10n.musicEntityStripsOwedCount(count),
        actionLabel: _l10n.musicEntityStripsOwedWrite,
        onAction: () => unawaited(_write()),
        actionSemanticsId: SemanticsIds.entityStripsWrite,
        persist: true,
      );
    } else {
      _pointAtHealth(count);
    }
    return true;
  }

  /// Health is an administrator's page, so anyone else gets the words alone.
  void _pointAtHealth(int count) {
    final text = _l10n.musicEntityStripsOwedHealth(
      count,
      _l10n.healthWriteUnsynced,
    );
    if (!_container.read(isAdminProvider)) {
      _messenger.show(text, persist: true);
      return;
    }
    _messenger.show(
      text,
      actionLabel: _l10n.commonOpen,
      onAction: () => _router.go(WaxRoute.healthRule(_rule)),
      actionSemanticsId: SemanticsIds.entityStripsOpen,
      persist: true,
    );
  }

  /// The clear again, with write-back and force, and the lock the form
  /// sent the first time. The first save's other fields are not repeated.
  Future<void> _write() async {
    final writes = _container.read(catalogWritesProvider);
    try {
      final result = await _container
          .read(repositoryProvider)
          .editEntity(
            entityType,
            pid,
            edits: const {'mbid': ''},
            writeBack: true,
            lock: lock,
            force: true,
          );
      writes.landed();
      final count = result.stripsOwed;
      if (count == null) {
        _messenger.show(_l10n.musicAlbumEditorSaved);
      } else {
        _pointAtHealth(count);
      }
    } on WaxDeckApiException catch (e) {
      // A fixed repeat of the clear, nothing typed: the table's words.
      _messenger.show(explainError(_l10n, e));
    }
  }
}
