import 'dart:async';

import 'package:flutter/widgets.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import '../auth/auth_controller.dart';
import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../settings/settings_registry.dart';
import '../shell/asked_from.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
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
       _l10n = context.l10n,
       _asked = AskedFrom.of(context);

  static const _rule = 'write-unsynced';

  final String entityType;
  final String pid;

  /// What the first save sent for write-back and lock.
  final bool writeBack;
  final bool lock;
  final ProviderContainer _container;
  final GoRouter _router;
  final AppLocalizations _l10n;

  /// Where the save was asked from, and past it the follow-up.
  AskedFrom _asked;

  /// Says what [result] leaves owed and returns true, or returns false
  /// when no file does. [followed] is whether a merge took the visitor
  /// along to the survivor's page, which has not left them behind.
  /// [inline] takes the words while the surface is there, for one that
  /// hides the shell's bar.
  bool say(
    MetadataEditResult result, {
    bool? followed,
    void Function(String words)? inline,
  }) {
    if (followed != null) _asked.settle(left: !followed);
    final count = result.stripsOwed;
    if (count == null) return false;
    if (!writeBack &&
        result.mergedInto == null &&
        result.movedAlbums.isEmpty &&
        !_container.read(serverReadOnlyProvider)) {
      final words = _l10n.musicEntityStripsOwedCount(count);
      _raise(
        words,
        shown: _shown(words, inline),
        about: NotificationKind.library,
        // The row has no Write to files, and the editor holds no change to
        // save again: the rule that lists the files does more, for who may
        // open it.
        location: _container.read(isAdminProvider)
            ? WaxRoute.healthRule(_rule)
            : WaxRoute.metadata(pid),
        actionLabel: _l10n.musicEntityStripsOwedWrite,
        onAction: () => unawaited(_write()),
        actionSemanticsId: SemanticsIds.entityStripsWrite,
      );
    } else {
      _pointAtHealth(count, inline: inline);
    }
    return true;
  }

  /// Health is an administrator's page, so anyone else gets the words alone.
  void _pointAtHealth(int count, {void Function(String words)? inline}) {
    final text = _l10n.musicEntityStripsOwedHealth(
      count,
      _l10n.healthWriteUnsynced,
    );
    final shown = _shown(text, inline);
    if (!_container.read(isAdminProvider)) {
      _raise(text, shown: shown, about: NotificationKind.library);
      return;
    }
    _raise(
      text,
      shown: shown,
      about: NotificationKind.health,
      location: WaxRoute.healthRule(_rule),
      actionLabel: _l10n.commonOpen,
      onAction: () => _router.go(WaxRoute.healthRule(_rule)),
      actionSemanticsId: SemanticsIds.entityStripsOpen,
    );
  }

  /// Hands [words] to [inline] while the surface is there; whether it did.
  bool _shown(String words, void Function(String words)? inline) {
    if (inline == null || !_asked.stillThere) return false;
    inline(words);
    return true;
  }

  /// Raises [words] and what they offer, to stay until it is taken. Words
  /// [shown] in a sheet are no news to the bell: their offer alone is
  /// raised, as an answer, and waits on the bar for the sheet to close.
  void _raise(
    String words, {
    required bool shown,
    required NotificationKind about,
    String? location,
    String? actionLabel,
    VoidCallback? onAction,
    String? actionSemanticsId,
  }) {
    if (!shown) {
      _asked.say(
        words,
        about: about,
        location: location,
        actionLabel: actionLabel,
        onAction: onAction,
        actionSemanticsId: actionSemanticsId,
        persist: true,
      );
    } else if (onAction != null) {
      _asked.messenger.answer(
        words,
        actionLabel: actionLabel,
        onAction: onAction,
        actionSemanticsId: actionSemanticsId,
        persist: true,
      );
    }
  }

  /// The clear again, with write-back and force, and the lock the form
  /// sent the first time. The first save's other fields are not repeated.
  Future<void> _write() async {
    // Asked for on the first one's bar, wherever that is.
    _asked = _asked.again();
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
        _asked.messenger.answer(_l10n.musicAlbumEditorSaved);
      } else {
        _pointAtHealth(count);
      }
    } on WaxDeckApiException catch (e) {
      // A fixed repeat of the clear, nothing typed: the table's words.
      _asked.say(
        explainError(_l10n, e),
        about: NotificationKind.library,
        location: WaxRoute.metadata(pid),
      );
    }
  }
}
