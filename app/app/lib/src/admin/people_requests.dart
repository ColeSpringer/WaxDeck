import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../auth/login_screen.dart' show oidcProvidersProvider;
import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/in_flight.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/sheet_note.dart';
import '../shell/shell_messages.dart';
import 'account_shape.dart';
import 'people_providers.dart';
import 'people_sheet.dart';

/// Who [username] is, their display name first where they gave one.
String personName(
  AppLocalizations l10n,
  String username,
  String? displayName,
) => displayName == null || displayName.isEmpty
    ? username
    : l10n.adminUsersNamedAccount(displayName, username);

/// Somebody who asked to join: who they are, how they came, what they
/// wrote, and the two answers.
class WaitingRow extends ConsumerWidget {
  const WaitingRow({required this.request, super.key});

  final JoinRequest request;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final line = <String>[
      l10n.adminRequestAsked(l10n.relativeSpaced(request.requestedAt)),
      if (request.provider case final provider?)
        l10n.adminRequestBy(_providerName(ref, provider)),
      ?request.email,
    ].join(', ');
    return PeopleCard(
      semanticsId: SemanticsIds.requestRow(request.id),
      children: <Widget>[
        _Name(personName(l10n, request.username, request.displayName)),
        const SizedBox(height: WaxSpace.s4),
        Text(
          line,
          style: WaxType.bodySmall.copyWith(color: colors.textSecondary),
        ),
        if (request.note case final note? when note.isNotEmpty) ...<Widget>[
          const SizedBox(height: WaxSpace.s8),
          _Quote(note),
        ],
        const SizedBox(height: WaxSpace.s8),
        Wrap(
          spacing: WaxSpace.s8,
          runSpacing: WaxSpace.s4,
          children: <Widget>[
            WaxButton(
              label: l10n.adminRequestApprove,
              spokenLabel: l10n.adminRequestApproveTitle(request.username),
              kind: WaxButtonKind.tonal,
              semanticsId: SemanticsIds.requestApprove(request.id),
              onPressed: () => showApproveSheet(context, request),
            ),
            WaxButton(
              label: l10n.adminRequestDecline,
              spokenLabel: l10n.adminRequestDeclineTitle(request.username),
              kind: WaxButtonKind.text,
              semanticsId: SemanticsIds.requestDecline(request.id),
              onPressed: () => unawaited(
                showDialog<void>(
                  context: context,
                  builder: (_) => _DeclineDialog(request: request),
                ),
              ),
            ),
          ],
        ),
      ],
    );
  }

  /// The provider [id] is of as its sign-in button names it, the id where
  /// the server no longer has it.
  static String _providerName(WidgetRef ref, String id) =>
      ref
          .watch(oidcProvidersProvider)
          .value
          ?.where((provider) => provider.id == id)
          .firstOrNull
          ?.displayName ??
      id;
}

/// Somebody who was declined: by whom, when, what they were told, and the
/// way back.
class DeclinedRow extends StatelessWidget {
  const DeclinedRow({required this.request, super.key});

  final JoinRequest request;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final when = l10n.relativeSpaced(request.decidedAt ?? request.requestedAt);
    return PeopleCard(
      semanticsId: SemanticsIds.requestRow(request.id),
      children: <Widget>[
        _Name(personName(l10n, request.username, request.displayName)),
        const SizedBox(height: WaxSpace.s4),
        Text(switch (request.decidedBy) {
          final by? => l10n.adminRequestDeclinedBy(when, by),
          null => l10n.adminRequestDeclined(when),
        }, style: WaxType.bodySmall.copyWith(color: colors.textSecondary)),
        if (request.reason case final reason?
            when reason.isNotEmpty) ...<Widget>[
          const SizedBox(height: WaxSpace.s8),
          _Quote(reason),
        ],
        const SizedBox(height: WaxSpace.s8),
        WaxButton(
          label: l10n.adminRequestApprove,
          spokenLabel: l10n.adminRequestApproveTitle(request.username),
          kind: WaxButtonKind.tonal,
          semanticsId: SemanticsIds.requestApprove(request.id),
          onPressed: () => showApproveSheet(context, request),
        ),
      ],
    );
  }
}

class _Name extends StatelessWidget {
  const _Name(this.name);

  final String name;

  @override
  Widget build(BuildContext context) => Text(
    name,
    style: WaxType.titleItem.copyWith(color: WaxColors.of(context).textPrimary),
  );
}

/// What somebody wrote, whole and as plain text: it can be a stranger's.
class _Quote extends StatelessWidget {
  const _Quote(this.words);

  final String words;

  @override
  Widget build(BuildContext context) => WaxProse(
    context.l10n.adminRequestNote(words),
    style: WaxType.body.copyWith(color: WaxColors.of(context).textPrimary),
  );
}

/// Whether [error] says the request is no longer there to answer.
bool _gone(WaxDeckApiException error) =>
    error.isNotFound || error.params?['reason'] == 'request-decided';

/// Asks what [request] may do and lets them in.
Future<void> showApproveSheet(BuildContext context, JoinRequest request) =>
    showWaxSheet<void>(
      context: context,
      isScrollControlled: true,
      builder: (_) => _ApproveSheet(request: request),
    );

class _ApproveSheet extends StatefulWidget {
  const _ApproveSheet({required this.request});

  final JoinRequest request;

  @override
  State<_ApproveSheet> createState() => _ApproveSheetState();
}

class _ApproveSheetState extends State<_ApproveSheet>
    with InFlight<_ApproveSheet, bool> {
  final _shape = AccountShape();
  final _fields = GlobalKey<AccountShapeFieldsState>();
  String? _refusal;

  Future<void> _approve() async {
    if (busy || !_fields.currentState!.check()) return;
    final request = widget.request;
    final l10n = context.l10n;
    // The sheet can be gone before the answer; the container outlives it.
    final container = ProviderScope.containerOf(context, listen: false);
    final asked = AskedFrom.of(context);
    await runAs(true, () async {
      setState(() => _refusal = null);
      try {
        final account = await container
            .read(repositoryProvider)
            .approveJoinRequest(
              request.id,
              roles: _shape.rolesAsked,
              libraryAccess: _shape.accessAsked,
              permissions: _shape.permissionsAsked,
              uploadEnabled: _shape.uploadsAsked,
              uploadQuotaBytes: _shape.quotaAsked,
            );
        requestDecided(container, request);
        asked
          // As the account is called: the server finds another name for
          // somebody from single sign-on whose own went.
          ..messenger.answer(
            l10n.adminRequestApproved(account.username),
            channel: ShellChannel.people,
            subject: request.id,
          )
          ..closeFinished();
      } on WaxDeckApiException catch (error) {
        _refused(asked, container, l10n, request, error, (refusal) {
          setState(() => _refusal = refusal);
        });
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return PeopleSheet(
      title: l10n.adminRequestApproveTitle(widget.request.username),
      refusal: _refusal,
      action: WaxButton(
        label: l10n.adminRequestApprove,
        expand: true,
        busy: busy,
        semanticsId: SemanticsIds.requestApproveConfirm,
        onPressed: _approve,
      ),
      children: <Widget>[AccountShapeFields(key: _fields, shape: _shape)],
    );
  }
}

/// Says a refused decision: [inline] where the person is still deciding,
/// and on the page once somebody else has decided, as there is nothing
/// left to answer here.
void _refused(
  AskedFrom asked,
  ProviderContainer container,
  AppLocalizations l10n,
  JoinRequest request,
  WaxDeckApiException error,
  void Function(String refusal) inline,
) {
  // The table tells whoever types a name to choose another, which here is
  // the person's to do.
  final refusal = error.params?['reason'] == 'username-taken'
      ? l10n.adminRequestNameGone
      : explainRefusal(l10n, error);
  if (_gone(error)) {
    requestDecided(container, request);
    asked
      ..closeFinished()
      ..failed(
        refusal,
        about: NotificationKind.administration,
        location: WaxRoute.peopleRequests,
        channel: ShellChannel.people,
        subject: request.id,
        name: request.username,
      );
    return;
  }
  asked.refused(
    refusal,
    inline: inline,
    about: NotificationKind.administration,
    location: WaxRoute.peopleRequests,
    channel: ShellChannel.people,
    subject: request.id,
    name: request.username,
  );
}

class _DeclineDialog extends StatefulWidget {
  const _DeclineDialog({required this.request});

  final JoinRequest request;

  @override
  State<_DeclineDialog> createState() => _DeclineDialogState();
}

class _DeclineDialogState extends State<_DeclineDialog>
    with InFlight<_DeclineDialog, bool> {
  final _reason = TextEditingController();
  String? _refusal;

  /// The most the server takes.
  static const _reasonLimit = 500;

  @override
  void dispose() {
    _reason.dispose();
    super.dispose();
  }

  Future<void> _decline() async {
    final request = widget.request;
    final l10n = context.l10n;
    final container = ProviderScope.containerOf(context, listen: false);
    final asked = AskedFrom.of(context);
    final reason = _reason.text.trim();
    await runAs(true, () async {
      setState(() => _refusal = null);
      try {
        await container
            .read(repositoryProvider)
            .declineJoinRequest(
              request.id,
              reason: reason.isEmpty ? null : reason,
            );
        requestDecided(container, request);
        asked
          ..messenger.answer(
            l10n.adminRequestDeclinedNow(request.username),
            channel: ShellChannel.people,
            subject: request.id,
          )
          ..closeFinished();
      } on WaxDeckApiException catch (error) {
        _refused(asked, container, l10n, request, error, (refusal) {
          setState(() => _refusal = refusal);
        });
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return AlertDialog(
      scrollable: true,
      title: Text(l10n.adminRequestDeclineTitle(widget.request.username)),
      content: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: <Widget>[
          WaxTextField(
            controller: _reason,
            label: l10n.adminRequestDeclineReasonLabel,
            helperText: l10n.adminRequestDeclineReasonHelp,
            maxLines: 3,
            maxCharacters: _reasonLimit,
            semanticsId: SemanticsIds.requestDeclineReason,
          ),
          if (_refusal case final refusal?) ...<Widget>[
            const SizedBox(height: WaxSpace.s12),
            SheetNote(refusal),
          ],
        ],
      ),
      actions: <Widget>[
        WaxButton(
          label: l10n.commonCancel,
          kind: WaxButtonKind.text,
          onPressed: () => Navigator.of(context).pop(),
        ),
        WaxButton(
          label: l10n.adminRequestDecline,
          kind: WaxButtonKind.destructive,
          busy: busy,
          semanticsId: SemanticsIds.requestDeclineConfirm,
          onPressed: _decline,
        ),
      ],
    );
  }
}
