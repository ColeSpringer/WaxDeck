import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../diagnostics/defect_log.dart';
import '../home/pin_action.dart';
import '../l10n/l10n.dart';
import '../metadata/artwork_manager.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../sharing/share_dialog.dart';
import '../shell/asked_from.dart';
import '../shell/navigation_history.dart';
import '../shell/router.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import '../uploads/file_picker_port.dart';
import 'nsp_gap_copy.dart';
import 'playlist_create.dart';
import 'playlist_play.dart';
import 'playlist_sync_sheet.dart';
import 'playlists_controller.dart';
import 'rule_chip_row.dart';
import 'rule_vocabulary.dart';

/// What a playlist's menus can do. The screen's overflow offers all but
/// play and shuffle, which are its header's buttons.
enum PlaylistAction {
  play,
  shuffle,
  pin,
  editDetails,
  visibility,
  shareLink,
  setCover,
  resetCover,
  syncSettings,
  exportM3u,
  exportNsp,
  exportPortable,
  delete,
}

/// How an action reads in either menu. Null for the pin, whose words
/// follow its state, so each menu draws that row itself.
({String label, WaxGlyph glyph, String? semanticsId})? _describe(
  AppLocalizations l10n,
  Playlist playlist,
  PlaylistAction action,
) => switch (action) {
  PlaylistAction.pin => null,
  PlaylistAction.play => (
    label: l10n.playlistPlay,
    glyph: WaxIcons.play,
    semanticsId: null,
  ),
  PlaylistAction.shuffle => (
    label: l10n.playlistShuffle,
    glyph: WaxIcons.shuffle,
    semanticsId: null,
  ),
  PlaylistAction.editDetails => (
    label: l10n.playlistEditDetails,
    glyph: WaxIcons.edit,
    semanticsId: SemanticsIds.playlistEditDetails,
  ),
  PlaylistAction.visibility => (
    label: playlist.isShared
        ? l10n.playlistMakePrivate
        : l10n.playlistShareWithEveryone,
    glyph: WaxIcons.share,
    semanticsId: SemanticsIds.playlistVisibility,
  ),
  PlaylistAction.shareLink => (
    label: l10n.playlistShareLink,
    glyph: WaxIcons.share,
    semanticsId: SemanticsIds.playlistShareLink,
  ),
  PlaylistAction.setCover => (
    label: l10n.playlistSetCover,
    glyph: WaxIcons.albums,
    semanticsId: SemanticsIds.playlistSetCover,
  ),
  PlaylistAction.resetCover => (
    label: l10n.playlistResetCover,
    glyph: WaxIcons.refresh,
    semanticsId: SemanticsIds.playlistResetCover,
  ),
  PlaylistAction.syncSettings => (
    label: l10n.playlistSyncSettings,
    glyph: WaxIcons.refresh,
    semanticsId: SemanticsIds.playlistSyncSettings,
  ),
  PlaylistAction.exportM3u => (
    label: l10n.playlistExportM3u,
    glyph: WaxIcons.downloads,
    semanticsId: SemanticsIds.playlistExportM3u,
  ),
  PlaylistAction.exportNsp => (
    label: l10n.playlistExportNsp,
    glyph: WaxIcons.downloads,
    semanticsId: SemanticsIds.playlistExportNsp,
  ),
  PlaylistAction.exportPortable => (
    label: l10n.playlistExportPortable,
    glyph: WaxIcons.share,
    semanticsId: SemanticsIds.playlistExportPortable,
  ),
  PlaylistAction.delete => (
    label: l10n.playlistDelete,
    glyph: WaxIcons.delete,
    semanticsId: SemanticsIds.playlistDelete,
  ),
};

/// The playlist screen's overflow, gated by who owns the list and what
/// the platform can pick.
List<WaxMenuItem<PlaylistAction>> playlistMenuItems(
  BuildContext context,
  WidgetRef ref,
  Playlist playlist,
) {
  final isOwner = playlist.isOwner;
  final hasPicker = ref.watch(filePickerProvider) != null;
  final l10n = context.l10n;
  return <WaxMenuItem<PlaylistAction>>[
    for (final action in <PlaylistAction>[
      PlaylistAction.pin,
      if (isOwner) ...<PlaylistAction>[
        PlaylistAction.editDetails,
        PlaylistAction.visibility,
      ],
      PlaylistAction.shareLink,
      // Hidden where the platform has no picker, which is the port
      // answering null.
      if (isOwner && hasPicker) PlaylistAction.setCover,
      // Offered whenever a cover shows: the wire does not say whether
      // it was uploaded, and resetting a generated one rebuilds it.
      if (isOwner && playlist.artUrl != null) PlaylistAction.resetCover,
      // Manual lists only: a smart playlist's membership is its rule,
      // so there is nothing for a source to reconcile.
      if (isOwner && !playlist.isSmart) PlaylistAction.syncSettings,
      PlaylistAction.exportM3u,
      // Smart only, but not owner only: neither export beside it is,
      // and the server gates none of the three.
      if (playlist.isSmart) PlaylistAction.exportNsp,
      PlaylistAction.exportPortable,
      if (isOwner) PlaylistAction.delete,
    ])
      if (_describe(l10n, playlist, action) case final entry?)
        WaxMenuItem<PlaylistAction>(
          value: action,
          label: entry.label,
          glyph: entry.glyph,
          destructive: action == PlaylistAction.delete,
          semanticsId: entry.semanticsId,
        )
      else
        pinMenuItem<PlaylistAction>(
          context,
          ref,
          playlist.pid,
          value: action,
          semanticsId: SemanticsIds.playlistPin,
        ),
  ];
}

/// A playlist card's sheet: play, shuffle, pin and the share link, plus
/// edit details and delete for its owner. Covers, sync and exports stay on the
/// playlist's own screen, where their dialogs live.
Future<void> showPlaylistMenuSheet(
  BuildContext context,
  WidgetRef ref,
  Playlist playlist,
) async {
  final l10n = context.l10n;
  final action = await showWaxOptionSheet<PlaylistAction>(
    context,
    builder: (sheetContext) => Consumer(
      builder: (_, sheetRef, _) {
        void choose(PlaylistAction action) =>
            Navigator.of(sheetContext).pop(action);
        return Semantics(
          container: true,
          explicitChildNodes: true,
          identifier: SemanticsIds.itemMenuSheet(playlist.pid),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              for (final action in <PlaylistAction>[
                PlaylistAction.play,
                PlaylistAction.shuffle,
                PlaylistAction.pin,
                PlaylistAction.shareLink,
                if (playlist.isOwner) ...<PlaylistAction>[
                  PlaylistAction.editDetails,
                  PlaylistAction.delete,
                ],
              ])
                if (_describe(l10n, playlist, action) case final entry?)
                  WaxOptionRow(
                    title: entry.label,
                    glyph: entry.glyph,
                    semanticsId: entry.semanticsId,
                    onTap: () => choose(action),
                  )
                else
                  pinSheetRow(sheetContext, sheetRef, (
                    pid: playlist.pid,
                    what: 'playlist',
                    name: playlist.name,
                  ), onTap: () => choose(action)),
            ],
          ),
        );
      },
    ),
  );
  if (action == null || !context.mounted) return;
  await runPlaylistAction(context, ref, playlist, action);
}

/// Runs [action] on [playlist]. [onDeleted] runs once a confirmed delete
/// has landed, and only where the page on top is then the playlist's own,
/// told by its location: the screen leaves, a card stays. A visitor who
/// went elsewhere while the server answered keeps their screen.
Future<void> runPlaylistAction(
  BuildContext context,
  WidgetRef ref,
  Playlist playlist,
  PlaylistAction action, {
  VoidCallback? onDeleted,
}) async {
  switch (action) {
    case PlaylistAction.play:
      await playPlaylistPid(ref, playlist.pid, name: playlist.name);
    case PlaylistAction.shuffle:
      await playPlaylistPid(
        ref,
        playlist.pid,
        name: playlist.name,
        shuffle: true,
      );
    case PlaylistAction.pin:
      await togglePin(context, ref, playlist.pid, label: playlist.name);
    case PlaylistAction.editDetails:
      await _editDetails(context, playlist);
    case PlaylistAction.visibility:
      await _setVisibility(context, playlist);
    case PlaylistAction.shareLink:
      await showShareLinkDialog(
        context,
        pid: playlist.pid,
        title: playlist.name,
      );
    case PlaylistAction.setCover:
      await _setCover(context, ref, playlist);
    case PlaylistAction.resetCover:
      await _resetCover(context, ref, playlist);
    case PlaylistAction.syncSettings:
      await showPlaylistSyncSheet(context, playlist.pid, name: playlist.name);
    case PlaylistAction.exportM3u:
      await _exportM3u(context, ref, playlist);
    case PlaylistAction.exportNsp:
      await _exportNsp(context, ref, playlist);
    case PlaylistAction.exportPortable:
      await _exportPortable(context, ref, playlist);
    case PlaylistAction.delete:
      await _delete(context, playlist, onDeleted);
  }
}

Future<void> _editDetails(BuildContext context, Playlist playlist) async {
  // Captured before the prompt: reading one off this context after it
  // is a use across the gap.
  final l10n = context.l10n;
  final container = ProviderScope.containerOf(context, listen: false);
  final asked = AskedFrom.of(context);
  final details = await promptPlaylistDetails(context, playlist);
  if (details == null || details.name.isEmpty) return;
  // Only what changed is sent, so an untouched field is never re-checked.
  final name = details.name == playlist.name ? null : details.name;
  final description = details.description == (playlist.description ?? '')
      ? null
      : details.description;
  if (name == null && description == null) return;
  await _guard(
    asked,
    playlist,
    'edit',
    l10n,
    () => _edit(container, playlist.pid, name: name, description: description),
    // A name somebody just typed: the server's refusal names what was
    // wrong with it, and the table's sentence would not.
    refusal: true,
  );
}

Future<void> _setVisibility(BuildContext context, Playlist playlist) {
  final container = ProviderScope.containerOf(context, listen: false);
  return _guard(
    AskedFrom.of(context),
    playlist,
    'visibility',
    context.l10n,
    () => _edit(
      container,
      playlist.pid,
      visibility: playlist.isShared ? 'private' : 'shared',
    ),
  );
}

/// Edits or re-shares [pid] through the container rather than a widget's
/// ref, which a card's sheet can outlive.
Future<void> _edit(
  ProviderContainer container,
  String pid, {
  String? name,
  String? description,
  String? visibility,
}) async {
  await container
      .read(repositoryProvider)
      .updatePlaylist(
        pid,
        name: name,
        description: description,
        visibility: visibility,
      );
  container
    ..invalidate(playlistDetailProvider(pid))
    ..invalidate(playlistsProvider);
}

Future<void> _delete(
  BuildContext context,
  Playlist playlist,
  VoidCallback? onDeleted,
) async {
  final container = ProviderScope.containerOf(context, listen: false);
  final asked = AskedFrom.of(context);
  final l10n = context.l10n;
  // The router outlives the screen; the page the delete is asked from is
  // the caller's own, told by where it is, whatever is on top by then.
  final router = GoRouter.maybeOf(context);
  final from = router == null || onDeleted == null ? null : pageIn(context);
  final confirmed = await showDialog<bool>(
    context: context,
    builder: (context) => AlertDialog(
      title: Text(l10n.playlistDeleteTitle),
      content: WaxProse(l10n.playlistDeleteBody),
      actions: <Widget>[
        WaxButton(
          label: l10n.commonCancel,
          kind: WaxButtonKind.text,
          onPressed: () => Navigator.of(context).pop(false),
        ),
        WaxButton(
          label: l10n.playlistDelete,
          semanticsId: SemanticsIds.playlistDeleteConfirm,
          onPressed: () => Navigator.of(context).pop(true),
        ),
      ],
    ),
  );
  if (!(confirmed ?? false)) return;
  var deleted = false;
  await _guard(asked, playlist, 'delete', l10n, () async {
    await container.read(repositoryProvider).deletePlaylist(playlist.pid);
    asked.settledAllOf(playlist.pid);
    container.invalidate(playlistsProvider);
    deleted = true;
  });
  if (!deleted) return;
  final history = container.read(waxHistoryProvider);
  final page = WaxRoute.playlist(playlist.pid);
  bool own(String location) {
    final path = Uri.parse(location).path;
    return path == page || path.startsWith('$page/');
  }

  // Left only from the playlist's own page: one the visitor moved to while
  // the server answered is theirs. Without a router, while the asker is up.
  final onScreen =
      onDeleted != null &&
      (router == null
          ? context.mounted
          : await stillOnTop(
              router,
              (top) => top == from || own(top.location),
            ));
  if (onScreen) {
    onDeleted();
  } else {
    // Waiting under what the visitor opened over it, it is taken out, so
    // closing that shows what lay under it.
    history?.takeOutFromUnder((location, _) => own(location));
  }
  // Wherever it was deleted from: back must not return to it, and a later
  // visit reads it afresh and is told it is gone. After the leave, which
  // is read off the visit on screen.
  history?.forget(page);
  container.invalidate(playlistDetailProvider(playlist.pid));
  if (onScreen && history != null && router != null) {
    unawaited(_stepOffDeleted(history, router, own));
  }
}

/// Steps off the page on screen too where it is still one of the deleted
/// playlist's own ([own]), as a leave from its rule editor lands on the
/// playlist itself: back to what was beneath it, as the arrow goes.
Future<void> _stepOffDeleted(
  WaxHistory history,
  GoRouter router,
  bool Function(String location) own,
) async {
  // Through the browser the leave lands later.
  if (history.landing case final landing?) await landing;
  if (pageOnTop(router) case final top? when own(top.location)) {
    history.back();
  }
}

/// Offers the playlist as M3U for copying: the web build has no
/// file-save surface and the clipboard reaches every M3U player.
Future<void> _exportM3u(
  BuildContext context,
  WidgetRef ref,
  Playlist playlist,
) async {
  final asked = AskedFrom.of(context);
  final l10n = context.l10n;
  final String content;
  try {
    content = await ref
        .read(repositoryProvider)
        .exportPlaylistM3u(playlist.pid);
    asked.settled(_channel, 'm3u:${playlist.pid}');
  } on WaxDeckApiException catch (e) {
    _failed(asked, l10n, playlist, 'm3u', explainError(l10n, e));
    return;
  }
  if (!context.mounted) return;
  await _showDocument(
    context,
    messenger: asked.messenger,
    title: l10n.playlistExportM3u,
    document: content,
    copied: l10n.playlistCopiedM3u,
  );
}

/// Offers a smart playlist's rule as a Navidrome document. A lossy
/// conversion is reported first, so only somebody who has seen what
/// would go asks for the export that drops it.
Future<void> _exportNsp(
  BuildContext context,
  WidgetRef ref,
  Playlist playlist,
) async {
  final asked = AskedFrom.of(context);
  final l10n = context.l10n;
  final repository = ref.read(repositoryProvider);
  final pid = playlist.pid;
  void failed(String why) => _failed(asked, l10n, playlist, 'nsp', why);
  Map<String, Object?>? document;
  // A rule edited after its report was read refuses the export as a
  // `conflict`; the new rule is reported and asked about once more.
  for (var attempt = 0; document == null; attempt++) {
    final NspReport report;
    try {
      report = await repository.reportPlaylistNspExport(pid);
    } on WaxDeckApiException catch (e) {
      failed(explainError(l10n, e));
      return;
    }
    var partial = false;
    if (!report.isLossless) {
      if (!context.mounted) return;
      final proceed = await _confirmNspLoss(context, report);
      if (proceed != true) return;
      // Only the gaps need it: notes alone are a loss the strict export
      // makes anyway.
      partial = report.gaps.isNotEmpty;
    }
    try {
      document = await repository.exportPlaylistNsp(
        pid,
        partial: partial,
        ruleHash: report.ruleHash,
      );
    } on WaxDeckApiException catch (e) {
      if (e.code == 'conflict' && attempt == 0) continue;
      // The server's sentence: this endpoint's 501 is about the rule,
      // and the table's general wording would blame the server.
      failed(
        e.code == 'conflict' ? explainError(l10n, e) : explainRefusal(l10n, e),
      );
      return;
    }
  }
  asked.settled(_channel, 'nsp:$pid');
  if (!context.mounted) return;
  await _showDocument(
    context,
    messenger: asked.messenger,
    title: l10n.playlistExportNsp,
    // Indented, because this one is read before it is pasted: the
    // dialog above said what the document loses, and a single line
    // would make checking what it kept impossible.
    document: const JsonEncoder.withIndent('  ').convert(document),
    copied: l10n.playlistCopiedNsp,
  );
}

/// Lists what the export would drop, each gap under the rule editor's
/// name for its field, then what a partial export keeps. Notes alone drop
/// nothing, so they are offered as a difference.
Future<bool?> _confirmNspLoss(BuildContext context, NspReport report) {
  final l10n = context.l10n;
  final gaps = report.all;
  final kept = report.rule;
  final dropsNothing = report.gaps.isEmpty;
  // A partial export that would keep nothing refuses, so it is not offered.
  final keepsNothing = !dropsNothing && kept == null;
  return showDialog<bool>(
    context: context,
    builder: (context) {
      // The dialog's own context: it is a route of its own, so the
      // theme it draws under is the one below it rather than the
      // screen's.
      final colors = WaxColors.of(context);
      return AlertDialog(
        title: Text(
          dropsNothing
              ? l10n.playlistExportNspNotesTitle
              : l10n.playlistExportNspLossTitle,
        ),
        content: SizedBox(
          width: 480,
          child: SingleChildScrollView(
            child: WaxProse.block(
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.start,
                children: <Widget>[
                  // Its own container, so the rows a spec counts under
                  // it stay the only children it has.
                  Semantics(
                    identifier: SemanticsIds.playlistExportNspLoss,
                    container: true,
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: <Widget>[
                        if (!dropsNothing) ...<Widget>[
                          Text(
                            report.truncated
                                ? l10n.playlistExportNspLossCountMore(
                                    gaps.length,
                                  )
                                : l10n.playlistExportNspLossCount(gaps.length),
                            style: WaxType.body.copyWith(
                              color: colors.textSecondary,
                            ),
                          ),
                          const SizedBox(height: WaxSpace.s12),
                        ],
                        for (final (index, gap) in gaps.indexed)
                          Padding(
                            padding: const EdgeInsets.only(
                              bottom: WaxSpace.s12,
                            ),
                            child: Semantics(
                              identifier: SemanticsIds.playlistExportNspLossRow(
                                index,
                              ),
                              container: true,
                              child: Column(
                                mainAxisSize: MainAxisSize.min,
                                crossAxisAlignment: CrossAxisAlignment.start,
                                children: <Widget>[
                                  if (gap.field != null &&
                                      gap.field!.isNotEmpty)
                                    Text(
                                      ruleFieldLabel(l10n, gap.field!),
                                      style: WaxType.label.copyWith(
                                        color: colors.textPrimary,
                                      ),
                                    ),
                                  Text(
                                    nspGapSentence(l10n, gap, export: true),
                                    style: WaxType.body.copyWith(
                                      color: colors.textSecondary,
                                    ),
                                  ),
                                ],
                              ),
                            ),
                          ),
                      ],
                    ),
                  ),
                  if (kept != null)
                    Semantics(
                      identifier: SemanticsIds.playlistExportNspKeeps,
                      container: true,
                      child: Column(
                        mainAxisSize: MainAxisSize.min,
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: <Widget>[
                          const SizedBox(height: WaxSpace.s4),
                          Text(
                            l10n.playlistExportNspKeeps,
                            style: WaxType.label.copyWith(
                              color: colors.textPrimary,
                            ),
                          ),
                          const SizedBox(height: WaxSpace.s8),
                          // No playlist condition survives an NSP export, so
                          // there is no playlist name to look up here.
                          RuleChipRow(describeRule(l10n, kept)),
                        ],
                      ),
                    )
                  else if (keepsNothing)
                    Text(
                      l10n.playlistExportNspNothing,
                      style: WaxType.body.copyWith(color: colors.error),
                    ),
                ],
              ),
            ),
          ),
        ),
        actions: <Widget>[
          WaxButton(
            label: l10n.commonCancel,
            kind: WaxButtonKind.text,
            onPressed: () => Navigator.of(context).pop(false),
          ),
          if (!keepsNothing)
            WaxButton(
              label: dropsNothing
                  ? l10n.playlistExportNspAnyway
                  : l10n.playlistExportNspProceed,
              semanticsId: SemanticsIds.playlistExportNspProceed,
              onPressed: () => Navigator.of(context).pop(true),
            ),
        ],
      );
    },
  );
}

/// Both text exports land in the design system's one document dialog.
Future<void> _showDocument(
  BuildContext context, {
  required ShellMessenger messenger,
  required String title,
  required String document,
  required String copied,
}) => showDocumentDialog(
  context,
  title: title,
  document: document,
  closeLabel: context.l10n.commonClose,
  copyLabel: context.l10n.playlistExportCopy,
  copySemanticsId: SemanticsIds.playlistExportCopy,
  onCopied: () => messenger.answer(copied, channel: _channel),
);

/// Copies the portable refs, for importing on another server.
Future<void> _exportPortable(
  BuildContext context,
  WidgetRef ref,
  Playlist playlist,
) async {
  final asked = AskedFrom.of(context);
  final l10n = context.l10n;
  final PortablePlaylist portable;
  try {
    portable = await ref
        .read(repositoryProvider)
        .exportPlaylistPortable(playlist.pid);
    asked.settled(_channel, 'portable:${playlist.pid}');
  } on WaxDeckApiException catch (e) {
    _failed(asked, l10n, playlist, 'portable', explainError(l10n, e));
    return;
  }
  await Clipboard.setData(ClipboardData(text: portableJson(portable)));
  asked.messenger.answer(l10n.playlistCopiedPortable, channel: _channel);
}

/// What the picker offers; the server decides what it accepts.
const _coverExtensions = kArtworkExtensions;

/// Uploads a picked image as the cover. Read whole rather than
/// streamed: covers are small and the server caps the body.
Future<void> _setCover(
  BuildContext context,
  WidgetRef ref,
  Playlist playlist,
) async {
  final picker = ref.read(filePickerProvider);
  if (picker == null) return;
  final pid = playlist.pid;
  final asked = AskedFrom.of(context);
  final l10n = context.l10n;
  final defects = ref.read(defectLogProvider.notifier);
  void failed(String why) => _failed(asked, l10n, playlist, 'cover', why);
  // Picking and reading are inside the guard: a permission error or a
  // file that vanished throws from the platform, not from the API.
  try {
    final file = await picker.pickFile(
      extensions: _coverExtensions,
      label: l10n.playlistCoverImage,
      anyLabel: l10n.uploadsFileTypeAny,
    );
    final openRead = file?.openRead;
    if (file == null || openRead == null) return;
    final bytes = BytesBuilder(copy: false);
    await for (final chunk in openRead()) {
      bytes.add(chunk);
    }
    await ref
        .read(playlistDetailProvider(pid).notifier)
        .setCover(bytes.takeBytes());
    asked.settled(_channel, 'cover:$pid');
  } on WaxDeckApiException catch (e) {
    failed(explainError(l10n, e));
  } on Exception catch (e, stack) {
    defects.record(source: 'playlist-cover', error: e, stack: stack);
    failed(l10n.playlistCoverUnreadable);
  }
}

/// Drops an uploaded cover. The playlist does not go bare: the server
/// rebuilds the one it makes from the member covers.
Future<void> _resetCover(
  BuildContext context,
  WidgetRef ref,
  Playlist playlist,
) async {
  final pid = playlist.pid;
  final asked = AskedFrom.of(context);
  final l10n = context.l10n;
  try {
    await ref.read(playlistDetailProvider(pid).notifier).resetCover();
    asked.messenger.answer(
      l10n.playlistCoverReset,
      channel: _channel,
      subject: 'cover-reset:$pid',
    );
  } on WaxDeckApiException catch (e) {
    _failed(asked, l10n, playlist, 'cover-reset', explainError(l10n, e));
  }
}

/// Says why [verb] of [playlist] failed, which the same verb going through
/// takes back.
void _failed(
  AskedFrom asked,
  AppLocalizations l10n,
  Playlist playlist,
  String verb,
  String why,
) => asked.failed(
  why,
  about: NotificationKind.playlists,
  location: WaxRoute.playlist(playlist.pid),
  channel: _channel,
  subject: '$verb:${playlist.pid}',
  name: l10n.bellNameOf(playlist.name, switch (verb) {
    'edit' => l10n.playlistEditDetails,
    'visibility' =>
      playlist.isShared
          ? l10n.playlistMakePrivate
          : l10n.playlistShareWithEveryone,
    'delete' => l10n.playlistDelete,
    'm3u' => l10n.playlistExportM3u,
    'nsp' => l10n.playlistExportNsp,
    'portable' => l10n.playlistExportPortable,
    'cover' => l10n.playlistSetCover,
    _ => l10n.playlistResetCover,
  }),
);

/// Runs an edit and says why it failed. [refusal] for a write
/// carrying something just typed, where the server's own sentence
/// names the value it would not take.
Future<void> _guard(
  AskedFrom asked,
  Playlist playlist,
  String verb,
  AppLocalizations l10n,
  Future<void> Function() edit, {
  bool refusal = false,
}) async {
  try {
    await edit();
    asked.settled(_channel, '$verb:${playlist.pid}');
  } on WaxDeckApiException catch (e) {
    _failed(
      asked,
      l10n,
      playlist,
      verb,
      refusal ? explainRefusal(l10n, e) : explainError(l10n, e),
    );
  }
}

/// A playlist's verbs are one run: the latest answer replaces the last.
const _channel = ShellChannel.playlists;

/// The portable export, as the JSON the importer on another server reads.
String portableJson(PortablePlaylist portable) => jsonEncode(<String, Object?>{
  'name': portable.name,
  'description': ?portable.description,
  'refs': <Object?>[
    for (final ref in portable.refs)
      <String, Object?>{
        'kind': ref.kind,
        if (ref.essence != null) 'essence': ref.essence,
        if (ref.fingerprint != null) 'fingerprint': ref.fingerprint,
        if (ref.fingerprintAlgo != null) 'fingerprintAlgo': ref.fingerprintAlgo,
        if (ref.fingerprintBucket != null)
          'fingerprintBucket': ref.fingerprintBucket,
        if (ref.mbid != null) 'mbid': ref.mbid,
        if (ref.asin != null) 'asin': ref.asin,
        if (ref.isbn != null) 'isbn': ref.isbn,
        if (ref.isrc != null) 'isrc': ref.isrc,
        if (ref.artist != null) 'artist': ref.artist,
        'title': ref.title,
        if (ref.album != null) 'album': ref.album,
        if (ref.durationMs != null) 'durationMs': ref.durationMs,
      },
  ],
});
