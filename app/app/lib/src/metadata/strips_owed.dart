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
import '../shell/shell_messages.dart';
import '../sync/catalog_writes.dart';
import 'tags_owed.dart';

/// What an album's, release group's or artist's edit says when member files
/// still name a MusicBrainz ID it cleared, or still hold the label and the
/// like that an album's old ID brought them, which a change of the ID leaves
/// too. Taken before the write is sent so the words and the follow-up
/// outlive the pane that asked.
///
/// An edit of the ID sent with write-back off leaves both in the files, and
/// the same edit sent again with write-back (and force, as the first one
/// locked the field) strips them. That is offered only where the files
/// can take it: when write-back was already on they refused it, and when
/// the clear merged or moved albums the files sit under another entity,
/// so those point at the health rule whose fix strips them. A read-only
/// server refuses the write every time, so it points there too.
class StripsOwed {
  StripsOwed.of(
    BuildContext context, {
    required this.entityType,
    required this.pid,
    required this.title,
    required this.writeBack,
    required this.lock,
    required this.edits,
  }) : _container = ProviderScope.containerOf(context, listen: false),
       _router = GoRouter.of(context),
       _l10n = context.l10n,
       _asked = AskedFrom.of(context);

  static const _rule = 'write-unsynced';

  /// What the files owe and what a write that failed is about: the ID and
  /// what it brought, apart from the record's other tags.
  String get _subject => tagsOwedOf(_now, 'strips');

  final String entityType;
  final String pid;

  /// What the record is called, once known.
  final String? title;

  /// The record as the save left it: a merge makes it the survivor.
  late var _now = pid;

  /// What the first save sent for write-back and lock.
  final bool writeBack;
  final bool lock;

  /// The fields it sent.
  final Map<String, String> edits;
  final ProviderContainer _container;
  final GoRouter _router;
  final AppLocalizations _l10n;

  /// Where the save was asked from, and past it the follow-up.
  AskedFrom _asked;

  /// Keeps what [result] leaves owed and returns true, or returns false
  /// when no file does. The save's other fields are owed or written with it.
  /// [inline] takes the words too while the surface is there, for one that
  /// hides the shell's bar.
  bool say(MetadataEditResult result, {void Function(String words)? inline}) {
    _now = result.mergedInto ?? pid;
    final failures = result.writeBackFailures;
    if (!_owes(result)) {
      // The files have the ID they were sent.
      if (writeBack && edits.containsKey('mbid') && failures.isEmpty) {
        _asked.settled(ShellChannel.tagsOwed, _subject);
      }
      return false;
    }
    final others = tagsOwedOfAll(
      _now,
      albumPartsInFiles(edits.keys).where((field) => field != 'mbid'),
    );
    if (writeBack && failures.isEmpty) {
      _asked.settledAll(ShellChannel.tagsOwed, others);
    }
    if (!writeBack &&
        result.mergedInto == null &&
        result.movedAlbums.isEmpty &&
        !_container.read(serverReadOnlyProvider)) {
      _raise(
        _said(result),
        inline: inline,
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
      _pointAtHealth(
        result,
        inline: inline,
        failures: failures,
        others: failures.isEmpty ? const <String>[] : others,
      );
    }
    return true;
  }

  static bool _owes(MetadataEditResult result) =>
      result.stripsOwed != null || result.valuesOwed != null;

  /// How many files name the ID, and how many hold what it brought: mostly
  /// the same ones, so never added up. With [rule], where Health lists them.
  String _said(MetadataEditResult result, {String? rule}) => <String>[
    if (result.stripsOwed case final count?)
      rule == null || result.valuesOwed != null
          ? _l10n.musicEntityStripsOwedCount(count)
          : _l10n.musicEntityStripsOwedHealth(count, rule),
    if (result.valuesOwed case final count?)
      rule == null
          ? _l10n.musicEntityValuesOwedCount(count)
          : _l10n.musicEntityValuesOwedHealth(count, rule),
  ].join('. ');

  /// Health is an administrator's page, so anyone else gets the words alone.
  /// [failures] are why, and [others] what else the files lack for them.
  void _pointAtHealth(
    MetadataEditResult result, {
    void Function(String words)? inline,
    required List<WriteBackFailure> failures,
    List<String> others = const <String>[],
  }) {
    final details = [
      for (final failure in failures) writeBackLine(_l10n, failure),
    ];
    final text = _said(result, rule: _l10n.healthWriteUnsynced);
    if (!_container.read(isAdminProvider)) {
      _raise(
        text,
        inline: inline,
        about: NotificationKind.library,
        details: details,
        others: others,
      );
      return;
    }
    _raise(
      text,
      inline: inline,
      about: NotificationKind.health,
      details: details,
      others: others,
      location: WaxRoute.healthRule(_rule),
      actionLabel: _l10n.commonOpen,
      onAction: () => _router.go(WaxRoute.healthRule(_rule)),
      actionReads: true,
      actionSemanticsId: SemanticsIds.entityStripsOpen,
    );
  }

  /// Keeps [words], and what they offer on the bar until it is taken,
  /// having said them [inline] where the surface is still there.
  void _raise(
    String words, {
    required void Function(String words)? inline,
    required NotificationKind about,
    List<String> details = const <String>[],
    List<String> others = const <String>[],
    String? location,
    String? actionLabel,
    VoidCallback? onAction,
    bool actionReads = false,
    String? actionSemanticsId,
  }) {
    if (inline != null && _asked.stillThere) inline(words);
    _asked.failed(
      words,
      about: about,
      channel: ShellChannel.tagsOwed,
      subject: _subject,
      alsoSubjects: others,
      names: {
        // The sentence says what of it.
        _subject: ?title,
        ...tagsOwedNames(_l10n, others, (_) => title),
      },
      details: details,
      location: location,
      actionLabel: actionLabel,
      onAction: onAction,
      actionReads: actionReads,
      actionSemanticsId: actionSemanticsId,
      persist: true,
    );
  }

  /// The edit of the ID again, with write-back and force, and the lock the
  /// form sent the first time. The first save's other fields are not repeated.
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
            edits: {'mbid': edits['mbid'] ?? ''},
            writeBack: true,
            lock: lock,
            force: true,
          );
      writes.landed();
      _asked.settled(ShellChannel.metadata, _subject);
      final failures = result.writeBackFailures;
      if (_owes(result)) {
        _pointAtHealth(result, failures: failures);
        return;
      }
      // A file that held nothing of the old ID can still refuse the new one;
      // written, one an earlier save could not write is not owed now either.
      final kept = sayWriteBack(
        _asked,
        _l10n,
        parts: [tagsOwedOf(pid, 'mbid')],
        failures: failures,
        titleOf: (_) => title,
        location: WaxRoute.metadata(pid),
      );
      if (kept) {
        _asked.settled(ShellChannel.tagsOwed, _subject);
      } else {
        _asked.messenger.answer(
          _l10n.musicAlbumEditorSaved,
          channel: ShellChannel.tagsOwed,
          subject: _subject,
        );
      }
    } on WaxDeckApiException catch (e) {
      // A fixed repeat of the edit, nothing typed: the table's words. On
      // another channel than what is owed, which it leaves said.
      _asked.failed(
        explainError(_l10n, e),
        about: NotificationKind.library,
        location: WaxRoute.metadata(pid),
        channel: ShellChannel.metadata,
        subject: _subject,
        name: switch (title) {
          final title? => _l10n.bellNameOf(
            title,
            _l10n.musicEntityStripsOwedWrite,
          ),
          null => null,
        },
      );
    }
  }
}
