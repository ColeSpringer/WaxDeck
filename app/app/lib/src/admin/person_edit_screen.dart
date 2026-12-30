import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/navigation_history.dart';
import '../shell/router.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'account_shape.dart';
import 'people_providers.dart';

/// Editor for one account's roles, access, and permissions. Pops `true`
/// after any change so the caller can refresh.
class PersonEditScreen extends ConsumerStatefulWidget {
  const PersonEditScreen({super.key, required this.user});

  final UserAccount user;

  @override
  ConsumerState<PersonEditScreen> createState() => _PersonEditScreenState();
}

class _PersonEditScreenState extends ConsumerState<PersonEditScreen> {
  late final AccountShape _shape = AccountShape.of(widget.user);
  final _fields = GlobalKey<AccountShapeFieldsState>();
  late bool _disabled = widget.user.disabled;
  var _busy = false;

  Future<void> _save() async {
    if (_busy || !_fields.currentState!.check()) return;
    final l10n = context.l10n;
    setState(() => _busy = true);
    final router = GoRouter.of(context);
    final asked = AskedFrom.of(context);
    final repo = ref.read(repositoryProvider);
    // Read before the await: the work outlives this editor when the
    // visitor goes elsewhere while the server answers.
    final container = ProviderScope.containerOf(context, listen: false);
    final from = pageIn(context);
    final args = GoRouterState.of(context).extra;
    try {
      await repo.updateUser(
        widget.user.id,
        roles: _shape.roles,
        disabled: _disabled,
        libraryAccess: _shape.libraryAccess,
        permissions: _shape.permissions,
        uploadEnabled: _shape.uploads,
        // 0 removes the limit.
        uploadQuotaBytes: _shape.quotaBytes,
      );
      asked.settled(ShellChannel.people, 'save:${widget.user.id}');
      // Saved, Save stays off: the editor is done with. Left only while
      // it is still on top; a visitor who went elsewhere keeps their
      // screen, and the lists are told here, since no opener hears.
      if (await stillOnTop(router, (top) => top == from)) {
        unawaited(router.leave(fallback: WaxRoute.people, result: true));
        return;
      }
      peopleMoved(container);
      forgetFinished(router, WaxRoute.personEdit, args);
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainRefusal(l10n, e),
        about: NotificationKind.administration,
        location: WaxRoute.people,
        channel: ShellChannel.people,
        subject: 'save:${widget.user.id}',
        name: l10n.bellNameOf(widget.user.username, l10n.commonSave),
      );
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _setPassword() async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final password = await showDialog<String>(
      context: context,
      builder: (_) => const _SetPasswordDialog(),
    );
    if (password == null || password.isEmpty) return;
    final subject = 'password:${widget.user.id}';
    try {
      await ref
          .read(repositoryProvider)
          .setUserPassword(widget.user.id, password);
      asked.messenger.answer(
        l10n.adminUserPasswordSet,
        channel: ShellChannel.people,
        subject: subject,
      );
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainRefusal(l10n, e),
        about: NotificationKind.administration,
        location: WaxRoute.people,
        channel: ShellChannel.people,
        subject: subject,
        name: l10n.bellNameOf(widget.user.username, l10n.adminUserSetPassword),
      );
    }
  }

  Future<void> _revokeSessions() async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final confirmed = await _confirm(
      title: l10n.adminUserRevokeTitle,
      body: l10n.adminUserRevokeBody(widget.user.username),
      action: l10n.adminUserRevokeAction,
    );
    if (!confirmed) return;
    final subject = 'sessions:${widget.user.id}';
    try {
      await ref.read(repositoryProvider).revokeUserSessions(widget.user.id);
      asked.messenger.answer(
        l10n.adminUserSessionsRevoked,
        channel: ShellChannel.people,
        subject: subject,
      );
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.administration,
        location: WaxRoute.people,
        channel: ShellChannel.people,
        subject: subject,
        name: l10n.bellNameOf(widget.user.username, l10n.adminUserRevokeAll),
      );
    }
  }

  Future<void> _deleteUser() async {
    final l10n = context.l10n;
    // Read before the dialog: the work outlives this editor when the
    // visitor goes elsewhere while the server answers.
    final container = ProviderScope.containerOf(context, listen: false);
    final router = GoRouter.of(context);
    final history = ref.read(waxHistoryProvider);
    final asked = AskedFrom.of(context);
    final repo = ref.read(repositoryProvider);
    final id = widget.user.id;
    final from = pageIn(context);
    final playlists = await showDialog<String>(
      context: context,
      builder: (dialogContext) =>
          _DeleteAccountDialog(username: widget.user.username),
    );
    if (playlists == null) return;
    try {
      await repo.deleteUser(id, playlists: playlists);
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.administration,
        location: WaxRoute.people,
        channel: ShellChannel.people,
        subject: 'delete:$id',
        name: l10n.bellNameOf(
          widget.user.username,
          l10n.adminUserDeleteAccount,
        ),
      );
      return;
    }
    asked
      ..settled(ShellChannel.people, 'delete:$id')
      ..settledAllOf(id);
    // The list is told whether or not this editor is still up to answer.
    peopleMoved(container);
    // Left only from this account's editor: the editor's location names no
    // account, so the one it shows tells it apart. A visitor who went
    // elsewhere while the server answered keeps their screen.
    final onScreen = await stillOnTop(
      router,
      (top) =>
          top == from ||
          (Uri.parse(top.location).path == WaxRoute.personEdit &&
              switch (extraOnTop(router)) {
                PersonEditArgs(:final user) => user.id == id,
                _ => false,
              }),
    );
    if (onScreen) {
      unawaited(router.leave(fallback: WaxRoute.people, result: true));
    } else {
      // Waiting under what the visitor opened over it, it is taken out,
      // so closing that shows the list.
      history?.takeOutFromUnder(
        (location, extra) =>
            Uri.parse(location).path == WaxRoute.personEdit &&
            extra is PersonEditArgs &&
            extra.user.id == id,
      );
    }
    // The editor carries the account only in the extra it was opened
    // with, so an earlier visit to it is told by that.
    history?.forget(
      WaxRoute.personEdit,
      where: (extra) => extra is PersonEditArgs && extra.user.id == id,
    );
  }

  Future<bool> _confirm({
    required String title,
    required String body,
    required String action,
  }) async {
    final l10n = context.l10n;
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(title),
        content: WaxProse(body),
        actions: [
          WaxButton(
            label: l10n.commonCancel,
            kind: WaxButtonKind.text,
            onPressed: () => Navigator.of(dialogContext).pop(false),
          ),
          WaxButton(
            key: const Key('user-confirm'),
            label: action,
            kind: WaxButtonKind.destructive,
            onPressed: () => Navigator.of(dialogContext).pop(true),
          ),
        ],
      ),
    );
    return confirmed ?? false;
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final sizeClass = WaxSizeClass.of(context);
    return WaxScaffold(
      title: widget.user.username,
      largeTitle: false,
      onBack: () => context.back(fallback: WaxRoute.people),
      backSemanticsId: SemanticsIds.navBack,
      body: Padding(
        padding: sizeClass.gutter.add(
          const EdgeInsets.only(bottom: WaxSpace.s32),
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: <Widget>[
            AccountShapeFields(key: _fields, shape: _shape, editing: true),
            const SizedBox(height: WaxSpace.s16),
            WaxSettingRow(
              title: l10n.adminUserDisabledTitle,
              help: l10n.adminUserDisabledHelp,
              control: WaxSwitch(
                label: l10n.adminUserDisabledTitle,
                value: _disabled,
                semanticsId: SemanticsIds.userDisabled,
                onChanged: (value) => setState(() => _disabled = value),
              ),
            ),
            const SizedBox(height: WaxSpace.s24),
            WaxButton(
              label: l10n.commonSave,
              semanticsId: SemanticsIds.userSave,
              busy: _busy,
              onPressed: _save,
            ),
            const SizedBox(height: WaxSpace.s24),
            SectionHeader(title: l10n.adminUserActionsGroup),
            Wrap(
              spacing: WaxSpace.s8,
              runSpacing: WaxSpace.s8,
              children: <Widget>[
                WaxButton(
                  label: l10n.adminUserSetPassword,
                  kind: WaxButtonKind.tonal,
                  semanticsId: SemanticsIds.userSetPassword,
                  onPressed: _setPassword,
                ),
                WaxButton(
                  label: l10n.adminUserRevokeAll,
                  kind: WaxButtonKind.tonal,
                  semanticsId: SemanticsIds.userRevokeSessions,
                  onPressed: _revokeSessions,
                ),
                WaxButton(
                  label: l10n.adminUserDeleteAccount,
                  kind: WaxButtonKind.destructive,
                  semanticsId: SemanticsIds.userDelete,
                  onPressed: _deleteUser,
                ),
              ],
            ),
          ],
        ),
      ),
    );
  }
}

/// Asks before an account goes, and what becomes of its playlists. Pops
/// the answer as the wire says it - `transfer` or `delete` - and nothing
/// for a cancel.
///
/// The answer that keeps people's playlists is the one already chosen: a
/// shared playlist deleted by accident is gone for everyone it was shared
/// with, and one handed over can still be deleted from its new owner.
class _DeleteAccountDialog extends StatefulWidget {
  const _DeleteAccountDialog({required this.username});

  final String username;

  @override
  State<_DeleteAccountDialog> createState() => _DeleteAccountDialogState();
}

class _DeleteAccountDialogState extends State<_DeleteAccountDialog> {
  String _playlists = 'transfer';

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return AlertDialog(
      // Each answer carries a line of what it costs, which a short window
      // or larger text cannot show whole: the content scrolls, so the lower
      // answer stays reachable and is never under the actions.
      scrollable: true,
      title: Text(l10n.adminUserDeleteTitle),
      content: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          WaxProse(l10n.adminUserDeleteBody(widget.username)),
          const SizedBox(height: WaxSpace.s12),
          WaxRadioGroup<String>(
            value: _playlists,
            onChanged: (value) => setState(() => _playlists = value),
            options: <WaxRadioOption<String>>[
              WaxRadioOption<String>(
                value: 'transfer',
                label: l10n.adminUserDeletePlaylistsTransfer,
                help: l10n.adminUserDeletePlaylistsTransferHelp,
                semanticsId: SemanticsIds.userDeletePlaylists('transfer'),
              ),
              WaxRadioOption<String>(
                value: 'delete',
                label: l10n.adminUserDeletePlaylistsDelete,
                help: l10n.adminUserDeletePlaylistsDeleteHelp,
                semanticsId: SemanticsIds.userDeletePlaylists('delete'),
              ),
            ],
          ),
        ],
      ),
      actions: <Widget>[
        WaxButton(
          label: l10n.commonCancel,
          kind: WaxButtonKind.text,
          onPressed: () => Navigator.of(context).pop(),
        ),
        WaxButton(
          key: const Key('user-confirm'),
          label: l10n.adminUserDeleteAction,
          kind: WaxButtonKind.destructive,
          onPressed: () => Navigator.of(context).pop(_playlists),
        ),
      ],
    );
  }
}

/// The new-password prompt. It owns its controller: the route is still
/// drawing its exit when the caller gets the answer, so a controller the
/// caller disposed would be read after that.
class _SetPasswordDialog extends StatefulWidget {
  const _SetPasswordDialog();

  @override
  State<_SetPasswordDialog> createState() => _SetPasswordDialogState();
}

class _SetPasswordDialogState extends State<_SetPasswordDialog> {
  final _controller = TextEditingController();

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return WaxFormDialog(
      title: Text(l10n.adminUserSetPassword),
      width: WaxFormDialog.narrow,
      actions: [
        WaxButton(
          label: l10n.commonCancel,
          kind: WaxButtonKind.text,
          onPressed: () => Navigator.of(context).pop(),
        ),
        WaxButton(
          key: const Key('user-set-password-confirm'),
          label: l10n.adminUserSetPassword,
          onPressed: () => Navigator.of(context).pop(_controller.text),
        ),
      ],
      children: [
        WaxTextField(
          key: const Key('user-new-password'),
          controller: _controller,
          obscureText: true,
          autofocus: true,
          label: l10n.adminUserNewPasswordLabel,
        ),
      ],
    );
  }
}
