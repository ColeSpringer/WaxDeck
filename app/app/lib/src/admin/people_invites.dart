import 'dart:async';

import 'package:clock/clock.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../auth/auth_controller.dart';
import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../sharing/share_dialog.dart' show shareUrlOn;
import '../shell/asked_from.dart';
import '../shell/in_flight.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/sheet_note.dart';
import '../shell/shell_messages.dart';
import 'account_shape.dart';
import 'invite_link.dart';
import 'people_providers.dart';
import 'people_sheet.dart';

/// Shows [created]'s link this once, over whatever is on screen by now.
Future<void> showInviteLink(
  AskedFrom asked,
  ProviderContainer container,
  InviteCreated created,
) {
  final url = shareUrlOn(container.read(serverBaseUrlProvider), created.url);
  return asked.showDialogOnScreen<void>(
    builder: (_) => InviteLinkDialog(invite: created, url: url),
  );
}

/// How long an invite works from now, as it is offered.
enum InviteLife {
  /// Until when it does already.
  keep(null),
  day(1),
  week(7),
  month(30),
  forGood(0);

  const InviteLife(this.days);

  /// The days to ask the server for, 0 for good.
  final int? days;
}

/// The choice of an invite's life. [keeps] is an end that can be left as it
/// is.
class InviteLifeRow extends StatelessWidget {
  const InviteLifeRow({
    required this.life,
    required this.onChanged,
    this.keeps,
    super.key,
  });

  final InviteLife life;
  final ValueChanged<InviteLife> onChanged;
  final DateTime? keeps;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    // Not a setting row, whose words get what the control leaves: in a
    // phone's dialog that is a word broken over three lines.
    return Wrap(
      alignment: WrapAlignment.spaceBetween,
      crossAxisAlignment: WrapCrossAlignment.center,
      spacing: WaxSpace.s16,
      runSpacing: WaxSpace.s4,
      children: <Widget>[
        Text(
          l10n.adminInviteLifeLabel,
          style: WaxType.body.copyWith(
            color: WaxColors.of(context).textPrimary,
          ),
        ),
        WaxChoice<InviteLife>(
          label: l10n.adminInviteLifeLabel,
          value: life,
          options: <InviteLife>[
            for (final life in InviteLife.values)
              if (life != InviteLife.keep || keeps != null) life,
          ],
          labelFor: (life) => switch (life) {
            InviteLife.keep => l10n.adminInviteLifeKeep(l10n.formatDay(keeps!)),
            InviteLife.forGood => l10n.adminInviteLifeForGood,
            _ => l10n.durationDays(life.days!),
          },
          semanticsId: SemanticsIds.inviteLife,
          optionSemanticsIdFor: (life) =>
              SemanticsIds.inviteLifeOption(life.name),
          onChanged: onChanged,
        ),
      ],
    );
  }
}

/// The field for how many people an invite is for, over [controller].
/// [refused] is what is wrong with it.
class InviteUsesField extends StatelessWidget {
  const InviteUsesField({
    required this.controller,
    required this.refused,
    required this.onChanged,
    this.focusNode,
    super.key,
  });

  final TextEditingController controller;
  final FocusNode? focusNode;
  final String? refused;
  final VoidCallback onChanged;

  /// What [controller] says, or null for no number.
  static int? read(TextEditingController controller) =>
      int.tryParse(controller.text.trim());

  @override
  Widget build(BuildContext context) => WaxTextField(
    label: context.l10n.adminInviteUsesLabel,
    helperText: context.l10n.adminInviteUsesHelp,
    errorText: refused,
    digitsOnly: true,
    maxCharacters: 6,
    controller: controller,
    focusNode: focusNode,
    semanticsId: SemanticsIds.inviteUses,
    onChanged: (_) => onChanged(),
  );
}

/// What the server lets be done with an invite as it stands.
enum _InviteAction {
  newLink('new-link', WaxIcons.refresh),
  change('change', WaxIcons.edit),
  revoke('revoke', WaxIcons.close, destructive: true),
  delete('delete', WaxIcons.delete, destructive: true);

  const _InviteAction(this.token, this.glyph, {this.destructive = false});

  final String token;
  final WaxGlyph glyph;
  final bool destructive;

  String labelOf(AppLocalizations l10n) => switch (this) {
    newLink => l10n.adminInviteNewLink,
    change => l10n.adminInviteChange,
    revoke => l10n.adminInviteRevokeAction,
    delete => l10n.adminInviteDelete,
  };

  static List<_InviteAction> of(InviteState state) => switch (state) {
    InviteState.live => const [newLink, change, revoke],
    InviteState.usedUp => const [change, delete],
    InviteState.expired => const [newLink, change, delete],
    InviteState.revoked => const [delete],
  };
}

/// Who [invite] is for.
String _inviteName(AppLocalizations l10n, Invite invite) =>
    switch (invite.note) {
      final note? when note.isNotEmpty => note,
      _ => l10n.adminInviteNoNote,
    };

/// An invite: who it is for, what it gives, how long it works, who joined
/// by it, and what can be done with it.
class InviteRow extends ConsumerStatefulWidget {
  const InviteRow({required this.invite, super.key});

  final Invite invite;

  @override
  ConsumerState<InviteRow> createState() => _InviteRowState();
}

class _InviteRowState extends ConsumerState<InviteRow>
    with InFlight<InviteRow, bool> {
  Invite get _invite => widget.invite;

  Future<void> _run(_InviteAction action) => switch (action) {
    _InviteAction.newLink => _newLink(),
    _InviteAction.change => showDialog<void>(
      context: context,
      builder: (_) => _ChangeInviteDialog(invite: _invite),
    ),
    _InviteAction.revoke => _end(
      title: context.l10n.adminInviteRevokeTitle,
      body: context.l10n.adminInviteRevokeBody,
      action: action,
      (repository) => repository.revokeInvite(_invite.id),
    ),
    _InviteAction.delete => _end(
      title: context.l10n.adminInviteDeleteTitle,
      body: context.l10n.adminInviteDeleteBody,
      action: action,
      (repository) => repository.deleteInvite(_invite.id),
    ),
  };

  Future<void> _newLink() async {
    final l10n = context.l10n;
    if (_invite.state == InviteState.live) {
      final sure = await showPlainConfirm(
        context,
        title: l10n.adminInviteNewLinkTitle,
        message: l10n.adminInviteNewLinkBody,
        confirmLabel: l10n.adminInviteNewLink,
        confirmSemanticsId: SemanticsIds.inviteConfirm,
      );
      if (!sure || !mounted) return;
    }
    final container = ProviderScope.containerOf(context, listen: false);
    final asked = AskedFrom.of(context);
    final created = await _write(
      'link:${_invite.id}',
      (repository) => repository.reissueInvite(_invite.id),
      what: l10n.adminInviteNewLink,
    );
    if (created != null) {
      unawaited(showInviteLink(asked, container, created));
    }
  }

  /// Asks before [write], which nothing here undoes.
  Future<void> _end(
    Future<void> Function(WaxDeckRepository repository) write, {
    required String title,
    required String body,
    required _InviteAction action,
  }) async {
    final l10n = context.l10n;
    final sure = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(title),
        content: WaxProse(body),
        actions: <Widget>[
          WaxButton(
            label: l10n.commonCancel,
            kind: WaxButtonKind.text,
            onPressed: () => Navigator.of(dialogContext).pop(false),
          ),
          WaxButton(
            label: action.labelOf(l10n),
            kind: WaxButtonKind.destructive,
            semanticsId: SemanticsIds.inviteConfirm,
            onPressed: () => Navigator.of(dialogContext).pop(true),
          ),
        ],
      ),
    );
    if (sure != true || !mounted) return;
    final id = _invite.id;
    await _write(
      '${action.name}:$id',
      write,
      what: action.labelOf(l10n),
      // A deleted invite has nothing left to retry.
      alsoSettles: action == _InviteAction.delete
          ? ['revoke:$id', 'link:$id', id]
          : const [],
    );
  }

  /// Runs [write], which [what] says, and answers what it did, null where it
  /// was refused, which is said of [subject]; done, it settles that and [alsoSettles]. The lists
  /// are read again either way: a refusal is somebody else having been here
  /// first.
  Future<T?> _write<T>(
    String subject,
    Future<T> Function(WaxDeckRepository repository) write, {
    required String what,
    List<String> alsoSettles = const <String>[],
  }) async {
    final l10n = context.l10n;
    // The row can be gone before the answer; the container outlives it.
    final container = ProviderScope.containerOf(context, listen: false);
    final asked = AskedFrom.of(context);
    T? done;
    await runAs(true, () async {
      try {
        done = await write(container.read(repositoryProvider));
        for (final settled in [subject, ...alsoSettles]) {
          asked.settled(ShellChannel.people, settled);
        }
      } on WaxDeckApiException catch (error) {
        asked.failed(
          explainError(l10n, error),
          about: NotificationKind.administration,
          location: WaxRoute.peopleInvites,
          channel: ShellChannel.people,
          subject: subject,
          name: l10n.bellNameOf(_inviteName(l10n, _invite), what),
        );
      }
      peopleMoved(container);
    });
    return done;
  }

  /// Opens the account [userId], which only its editor's opener holds.
  Future<void> _open(String userId, String username) async {
    final l10n = context.l10n;
    final container = ProviderScope.containerOf(context, listen: false);
    final asked = AskedFrom.of(context);
    try {
      final user = await container.read(repositoryProvider).getUser(userId);
      asked.settled(ShellChannel.people, 'open:$userId');
      if (!mounted || asked.left) return;
      await openAccount(context, user);
    } on WaxDeckApiException catch (error) {
      if (error.isNotFound) peopleMoved(container);
      asked.failed(
        explainError(l10n, error),
        about: NotificationKind.administration,
        location: WaxRoute.peopleInvites,
        channel: ShellChannel.people,
        subject: 'open:$userId',
        name: username,
      );
    }
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final invite = _invite;
    final name = _inviteName(l10n, _invite);
    final facts = WaxType.bodySmall.copyWith(color: colors.textSecondary);
    final me = ref.watch(
      authControllerProvider.select((auth) => auth.value?.user?.username),
    );
    return PeopleCard(
      semanticsId: SemanticsIds.inviteRow(invite.id),
      trailing: WaxMenuButton<_InviteAction>(
        label: l10n.adminInviteMenuLabel(name),
        semanticsId: SemanticsIds.inviteMenu(invite.id),
        // None while one runs, which is what disables the button.
        items: <WaxMenuItem<_InviteAction>>[
          if (!busy)
            for (final action in _InviteAction.of(invite.state))
              WaxMenuItem<_InviteAction>(
                value: action,
                label: action.labelOf(l10n),
                glyph: action.glyph,
                destructive: action.destructive,
                semanticsId: SemanticsIds.inviteMenuAction(
                  action.token,
                  invite.id,
                ),
              ),
        ],
        onSelected: (action) => unawaited(_run(action)),
      ),
      children: <Widget>[
        Text(
          name,
          style: WaxType.titleItem.copyWith(color: colors.textPrimary),
        ),
        const SizedBox(height: WaxSpace.s4),
        Text(_gives(l10n, invite), style: facts),
        Text(_stands(l10n, invite, me), style: facts),
        if (invite.joined.isNotEmpty)
          Wrap(
            spacing: WaxSpace.s8,
            crossAxisAlignment: WrapCrossAlignment.center,
            children: <Widget>[
              Text(l10n.adminInviteJoined, style: facts),
              for (final join in invite.joined)
                if (join.userId case final userId?)
                  WaxButton(
                    label: join.username,
                    kind: WaxButtonKind.inline,
                    semanticsId: SemanticsIds.inviteJoined(invite.id, userId),
                    onPressed: () => unawaited(_open(userId, join.username)),
                  )
                else
                  Text(join.username, style: facts),
            ],
          ),
      ],
    );
  }
}

/// What an account [invite] makes may do, in a few words.
String _gives(AppLocalizations l10n, Invite invite) {
  final shape = AccountShape.ofInvite(invite);
  if (shape.admin) return AccountPreset.administrator.labelOf(l10n);
  return <String>[
    shape.preset?.labelOf(l10n) ?? l10n.adminAccountOwn,
    shape.everyLibrary
        ? l10n.adminInviteEveryLibrary
        : l10n.adminInviteLibraries(shape.libraries.length),
    if (shape.uploads) l10n.adminInviteUploads,
  ].join(', ');
}

/// Whether [invite] works, for how long, how often it was used where it is
/// for more than one person, and who made it where that is not [me]: it
/// works for as long as they are an administrator.
String _stands(AppLocalizations l10n, Invite invite, String? me) => <String>[
  switch (invite.state) {
    InviteState.live => switch (invite.expiresAt) {
      final at? => l10n.adminInviteUntil(l10n.formatDay(at)),
      null => l10n.adminInviteForGood,
    },
    InviteState.usedUp => l10n.adminInviteUsedUp,
    InviteState.expired => l10n.adminInviteExpired,
    InviteState.revoked => l10n.adminInviteRevoked,
  },
  if (invite.maxUses == 0)
    l10n.adminInviteUsedAny(invite.usedCount)
  else if (invite.maxUses > 1)
    l10n.adminInviteUsed(invite.usedCount, invite.maxUses),
  if (invite.createdBy case final maker? when maker != me)
    l10n.adminInviteBy(maker),
].join(', ');

/// Opens [user]'s editor, and reads the lists again once it changed
/// something.
Future<void> openAccount(BuildContext context, UserAccount user) async {
  // The container, not a `ref`, past the await: the page may be gone.
  final container = ProviderScope.containerOf(context, listen: false);
  final changed = await context.push<bool>(
    WaxRoute.personEdit,
    extra: PersonEditArgs(user: user),
  );
  if (changed ?? false) peopleMoved(container);
}

/// Changes how long and how often an invite works, under the same link.
class _ChangeInviteDialog extends StatefulWidget {
  const _ChangeInviteDialog({required this.invite});

  final Invite invite;

  @override
  State<_ChangeInviteDialog> createState() => _ChangeInviteDialogState();
}

class _ChangeInviteDialogState extends State<_ChangeInviteDialog>
    with InFlight<_ChangeInviteDialog, bool> {
  Invite get _invite => widget.invite;

  /// The end the invite has, where it is still to come.
  late final DateTime? _keeps = switch (_invite.expiresAt) {
    final at? when at.isAfter(clock.now()) => at,
    _ => null,
  };

  late InviteLife _life = switch (_invite.expiresAt) {
    null => InviteLife.forGood,
    _ when _keeps != null => InviteLife.keep,
    _ => InviteLife.week,
  };

  /// One more than it let in where it is used up, which is what changing it
  /// is for.
  late final TextEditingController _uses = TextEditingController(
    text:
        '${_invite.state == InviteState.usedUp ? _invite.usedCount + 1 : _invite.maxUses}',
  );

  String? _usesRefused;
  String? _refusal;

  @override
  void dispose() {
    _uses.dispose();
    super.dispose();
  }

  Future<void> _change() async {
    final l10n = context.l10n;
    final uses = InviteUsesField.read(_uses);
    final refused = switch (uses) {
      null => l10n.adminInviteUsesInvalid,
      > 0 when uses < _invite.usedCount => l10n.adminInviteUsesTooFewInvalid(
        _invite.usedCount,
      ),
      _ => null,
    };
    setState(() => _usesRefused = refused);
    if (refused != null) return;
    // For good already: nothing to ask for.
    final life = _life == InviteLife.forGood && _invite.expiresAt == null
        ? InviteLife.keep
        : _life;
    final maxUses = uses == _invite.maxUses ? null : uses;
    if (maxUses == null && life.days == null) {
      Navigator.of(context).pop();
      return;
    }
    final container = ProviderScope.containerOf(context, listen: false);
    final asked = AskedFrom.of(context);
    await runAs(true, () async {
      setState(() => _refusal = null);
      try {
        await container
            .read(repositoryProvider)
            .updateInvite(
              _invite.id,
              maxUses: maxUses,
              expiresInDays: life.days,
            );
        peopleMoved(container);
        asked
          ..settled(ShellChannel.people, _invite.id)
          ..closeFinished();
      } on WaxDeckApiException catch (error) {
        peopleMoved(container);
        asked.refused(
          explainRefusal(l10n, error),
          inline: (refusal) => setState(() => _refusal = refusal),
          about: NotificationKind.administration,
          location: WaxRoute.peopleInvites,
          channel: ShellChannel.people,
          subject: _invite.id,
          name: l10n.bellNameOf(
            _inviteName(l10n, _invite),
            l10n.adminInviteChange,
          ),
        );
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return AlertDialog(
      scrollable: true,
      title: Text(l10n.adminInviteChangeTitle),
      content: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: <Widget>[
          InviteLifeRow(
            life: _life,
            keeps: _keeps,
            onChanged: (life) => setState(() => _life = life),
          ),
          const SizedBox(height: WaxSpace.s8),
          InviteUsesField(
            controller: _uses,
            refused: _usesRefused,
            onChanged: () => setState(() => _usesRefused = null),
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
          label: l10n.adminInviteChange,
          busy: busy,
          semanticsId: SemanticsIds.inviteChange,
          onPressed: _change,
        ),
      ],
    );
  }
}
