import 'dart:async';
import 'dart:math';

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/in_flight.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'account_shape.dart';
import 'people_invites.dart';
import 'people_providers.dart';
import 'people_sheet.dart';

/// The two ways to add somebody: a link they join by, and their account
/// made for them.
enum _Way { invite, account }

/// Asks who to add and how.
Future<void> showAddPersonSheet(BuildContext context) => showWaxSheet<void>(
  context: context,
  isScrollControlled: true,
  builder: (_) => const _AddPersonSheet(),
);

/// Letters and digits nobody takes for one another when a password is read
/// out or typed off a screen.
const _passwordLetters =
    'abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789';

/// A password of 16 characters that nobody could guess.
String makePassword() {
  final random = Random.secure();
  return String.fromCharCodes(<int>[
    for (var i = 0; i < 16; i++)
      _passwordLetters.codeUnitAt(random.nextInt(_passwordLetters.length)),
  ]);
}

class _AddPersonSheet extends StatefulWidget {
  const _AddPersonSheet();

  @override
  State<_AddPersonSheet> createState() => _AddPersonSheetState();
}

class _AddPersonSheetState extends State<_AddPersonSheet>
    with InFlight<_AddPersonSheet, _Way> {
  var _way = _Way.invite;

  /// What they may do, either way: it stands across a change of mind.
  final _shape = AccountShape();
  final _fields = GlobalKey<AccountShapeFieldsState>();

  final _note = TextEditingController();
  var _life = InviteLife.week;
  final _uses = TextEditingController(text: '1');

  final _name = TextEditingController();
  final _displayName = TextEditingController();
  final _password = TextEditingController();

  /// Of the fields that can be refused before anything is sent: the first
  /// that is takes the focus, which brings it into view.
  final _usesFocus = FocusNode();
  final _nameFocus = FocusNode();
  final _passwordFocus = FocusNode();

  String? _usesRefused;
  String? _nameRefused;
  String? _passwordRefused;
  String? _refusal;

  /// Whether the name is one somebody asked to join with.
  var _askedFor = false;

  /// The server's own bounds.
  static const _noteLimit = 128;
  static const _nameLimit = 64;
  static const _passwordLeast = 8;

  @override
  void dispose() {
    for (final field in [_note, _uses, _name, _displayName, _password]) {
      field.dispose();
    }
    for (final focus in [_usesFocus, _nameFocus, _passwordFocus]) {
      focus.dispose();
    }
    super.dispose();
  }

  void _forgetRefusal() {
    _refusal = null;
    _askedFor = false;
  }

  Future<void> _createInvite() async {
    final l10n = context.l10n;
    final uses = InviteUsesField.read(_uses);
    setState(
      () => _usesRefused = uses == null ? l10n.adminInviteUsesInvalid : null,
    );
    if (!_fields.currentState!.check()) return;
    if (uses == null) return _usesFocus.requestFocus();
    final note = _note.text.trim();
    // By its note, which is all that tells two links apart.
    final subject = 'invite:$note';
    // Everything past the await is read before it: the sheet can be gone by
    // then, and the link is shown this once.
    final container = ProviderScope.containerOf(context, listen: false);
    final asked = AskedFrom.of(context);
    await runAs(_Way.invite, () async {
      setState(_forgetRefusal);
      try {
        final created = await container
            .read(repositoryProvider)
            .createInvite(
              note: note.isEmpty ? null : note,
              roles: _shape.rolesAsked,
              libraryAccess: _shape.accessAsked,
              permissions: _shape.permissionsAsked,
              uploadEnabled: _shape.uploadsAsked,
              uploadQuotaBytes: _shape.quotaAsked,
              maxUses: uses,
              expiresInDays: _life.days,
            );
        peopleMoved(container);
        asked
          ..settled(ShellChannel.people, subject)
          ..closeFinished();
        unawaited(showInviteLink(asked, container, created));
      } on WaxDeckApiException catch (error) {
        asked.refused(
          explainRefusal(l10n, error),
          inline: (refusal) => setState(() => _refusal = refusal),
          about: NotificationKind.administration,
          location: WaxRoute.peopleInvites,
          channel: ShellChannel.people,
          subject: subject,
          name: note.isEmpty
              ? l10n.adminInviteCreateLink
              : l10n.bellNameOf(note, l10n.adminInviteCreateLink),
        );
      }
    });
  }

  Future<void> _createAccount() async {
    final l10n = context.l10n;
    final username = _name.text.trim();
    final displayName = _displayName.text.trim();
    final password = _password.text;
    setState(() {
      _nameRefused = username.isEmpty ? l10n.adminPersonNameInvalid : null;
      _passwordRefused = password.runes.length < _passwordLeast
          ? l10n.adminPersonPasswordHelp
          : null;
    });
    if (_nameRefused != null) return _nameFocus.requestFocus();
    if (_passwordRefused != null) return _passwordFocus.requestFocus();
    if (!_fields.currentState!.check()) return;
    final container = ProviderScope.containerOf(context, listen: false);
    final asked = AskedFrom.of(context);
    await runAs(_Way.account, () async {
      setState(_forgetRefusal);
      try {
        await container
            .read(repositoryProvider)
            .createUser(
              username: username,
              password: password,
              displayName: displayName.isEmpty ? null : displayName,
              roles: _shape.rolesAsked,
              libraryAccess: _shape.accessAsked,
              permissions: _shape.permissionsAsked,
              uploadEnabled: _shape.uploadsAsked,
              uploadQuotaBytes: _shape.quotaAsked,
            );
        peopleMoved(container);
        asked
          ..settled(ShellChannel.people, 'account:$username')
          ..closeFinished();
        unawaited(
          asked.showDialogOnScreen<void>(
            builder: (_) =>
                _HandoverDialog(username: username, password: password),
          ),
        );
      } on WaxDeckApiException catch (error) {
        asked.refused(
          explainRefusal(l10n, error),
          inline: (refusal) => setState(() {
            _refusal = refusal;
            _askedFor = error.params?['reason'] == 'username-asked-for';
          }),
          about: NotificationKind.administration,
          location: WaxRoute.people,
          channel: ShellChannel.people,
          subject: 'account:$username',
          name: l10n.bellNameOf(username, l10n.adminPeopleAdd),
        );
      }
    });
  }

  void _seeRequest() {
    final router = GoRouter.of(context);
    Navigator.of(context).pop();
    router.go(WaxRoute.peopleRequests);
  }

  void _generate() => setState(() {
    _password.text = makePassword();
    _passwordRefused = null;
  });

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final inviting = _way == _Way.invite;
    return PeopleSheet(
      title: l10n.adminPeopleAdd,
      fills: true,
      refusal: _refusal,
      wayOut: _askedFor
          ? Align(
              alignment: AlignmentDirectional.centerStart,
              child: WaxButton(
                label: l10n.adminPersonSeeRequest,
                kind: WaxButtonKind.inline,
                semanticsId: SemanticsIds.personSeeRequest,
                onPressed: _seeRequest,
              ),
            )
          : null,
      action: WaxButton(
        label: inviting
            ? l10n.adminInviteCreateLink
            : l10n.adminPersonWayAccount,
        expand: true,
        busy: busy,
        semanticsId: inviting
            ? SemanticsIds.inviteCreate
            : SemanticsIds.personCreate,
        onPressed: inviting ? _createInvite : _createAccount,
      ),
      children: <Widget>[
        Align(
          alignment: AlignmentDirectional.centerStart,
          child: WaxSegmented(
            label: l10n.adminPersonWayLabel,
            selected: _way.name,
            // Work under way was asked for on the way it is on.
            onSelect: busy
                ? null
                : (name) => setState(() {
                    _way = _Way.values.byName(name);
                    _forgetRefusal();
                  }),
            segments: <WaxSegment>[
              WaxSegment(
                name: _Way.invite.name,
                label: l10n.adminPersonWayInvite,
                semanticsId: SemanticsIds.personWay(_Way.invite.name),
              ),
              WaxSegment(
                name: _Way.account.name,
                label: l10n.adminPersonWayAccount,
                semanticsId: SemanticsIds.personWay(_Way.account.name),
              ),
            ],
          ),
        ),
        const SizedBox(height: WaxSpace.s16),
        if (inviting) ..._inviteTop(l10n) else ..._accountTop(l10n),
        const SizedBox(height: WaxSpace.s20),
        AccountShapeFields(key: _fields, shape: _shape),
        if (inviting) ...<Widget>[
          const SizedBox(height: WaxSpace.s12),
          InviteLifeRow(
            life: _life,
            onChanged: (life) => setState(() => _life = life),
          ),
          const SizedBox(height: WaxSpace.s8),
          InviteUsesField(
            controller: _uses,
            focusNode: _usesFocus,
            refused: _usesRefused,
            onChanged: () => setState(() => _usesRefused = null),
          ),
        ],
      ],
    );
  }

  List<Widget> _inviteTop(AppLocalizations l10n) => <Widget>[
    WaxTextField(
      key: const ValueKey<String>('note'),
      controller: _note,
      label: l10n.adminInviteNoteLabel,
      helperText: l10n.adminInviteNoteHelp,
      maxCharacters: _noteLimit,
      semanticsId: SemanticsIds.inviteNote,
    ),
  ];

  List<Widget> _accountTop(AppLocalizations l10n) => <Widget>[
    WaxTextField(
      key: const ValueKey<String>('name'),
      controller: _name,
      focusNode: _nameFocus,
      label: l10n.adminPersonNameLabel,
      errorText: _nameRefused,
      autocorrect: false,
      maxCharacters: _nameLimit,
      semanticsId: SemanticsIds.personName,
      onChanged: (_) => setState(() {
        _nameRefused = null;
        _forgetRefusal();
      }),
    ),
    const SizedBox(height: WaxSpace.s12),
    WaxTextField(
      key: const ValueKey<String>('display-name'),
      controller: _displayName,
      label: l10n.adminPersonDisplayNameLabel,
      maxCharacters: _noteLimit,
      semanticsId: SemanticsIds.personDisplayName,
    ),
    const SizedBox(height: WaxSpace.s12),
    // In clear: whoever types it hands it over next.
    WaxTextField(
      key: const ValueKey<String>('password'),
      controller: _password,
      focusNode: _passwordFocus,
      label: l10n.adminPersonPasswordLabel,
      helperText: l10n.adminPersonPasswordHelp,
      errorText: _passwordRefused,
      autocorrect: false,
      semanticsId: SemanticsIds.personPassword,
      onChanged: (_) => setState(() => _passwordRefused = null),
    ),
    const SizedBox(height: WaxSpace.s8),
    Align(
      alignment: AlignmentDirectional.centerStart,
      child: WaxButton(
        label: l10n.adminPersonGenerate,
        kind: WaxButtonKind.tonal,
        icon: WaxIcons.key,
        semanticsId: SemanticsIds.personPasswordGenerate,
        onPressed: _generate,
      ),
    ),
  ];
}

/// A new account's name and password, shown this once: they are handed over
/// by hand.
class _HandoverDialog extends StatefulWidget {
  const _HandoverDialog({required this.username, required this.password});

  final String username;
  final String password;

  @override
  State<_HandoverDialog> createState() => _HandoverDialogState();
}

class _HandoverDialogState extends State<_HandoverDialog> {
  var _copied = false;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final both = l10n.adminPersonHandover(widget.username, widget.password);
    return AlertDialog(
      scrollable: true,
      title: Text(l10n.adminPersonCreatedTitle),
      content: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          Text(
            l10n.adminPersonCreatedBody,
            style: WaxType.body.copyWith(color: colors.textSecondary),
          ),
          const SizedBox(height: WaxSpace.s12),
          Semantics(
            identifier: SemanticsIds.personHandover,
            container: true,
            child: WaxProse(
              both,
              style: WaxType.monoData.copyWith(color: colors.textPrimary),
            ),
          ),
          const SizedBox(height: WaxSpace.s12),
          WaxButton(
            label: _copied ? l10n.adminCopied : l10n.adminPersonCopy,
            icon: _copied ? WaxIcons.check : null,
            semanticsId: SemanticsIds.personHandoverCopy,
            onPressed: () async {
              await Clipboard.setData(ClipboardData(text: both));
              if (mounted) setState(() => _copied = true);
            },
          ),
        ],
      ),
      actions: <Widget>[
        WaxButton(
          label: l10n.commonDone,
          kind: WaxButtonKind.text,
          semanticsId: SemanticsIds.personHandoverDone,
          onPressed: () => Navigator.of(context).pop(),
        ),
      ],
    );
  }
}
