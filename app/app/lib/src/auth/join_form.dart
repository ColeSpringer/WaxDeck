import 'package:flutter/foundation.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/navigation_history.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'auth_controller.dart';
import 'credential_autofill.dart';
import 'own_join_request.dart';

/// The server's own bounds, so a value is held where it is typed.
const _noteLimit = 500;
const _displayNameLimit = 128;
const _passwordMin = 8;

/// The credential form of the Join page: an account by the invite in
/// [inviteToken], or a request for one without it.
class JoinForm extends ConsumerStatefulWidget {
  const JoinForm({
    required this.autofill,
    required this.onBusy,
    this.onUnknownInvite,
    this.inviteToken,
    super.key,
  });

  final CredentialAutofillController autofill;
  final String? inviteToken;

  /// True while an answer is out, when the page holds what it shows.
  final ValueChanged<bool> onBusy;

  /// The server says it made no such invite.
  final VoidCallback? onUnknownInvite;

  @override
  ConsumerState<JoinForm> createState() => _JoinFormState();
}

class _JoinFormState extends ConsumerState<JoinForm> {
  final _formKey = GlobalKey<FormState>();
  final _username = TextEditingController();
  final _usernameFocus = FocusNode(debugLabel: 'join-username');
  final _password = TextEditingController();
  final _confirm = TextEditingController();
  final _displayName = TextEditingController();
  final _note = TextEditingController();
  var _submitting = false;
  String? _error;

  /// Why the name was refused, said on its field: a phone's keyboard, up
  /// for another try, covers what is under the form.
  String? _nameRefused;

  @override
  void dispose() {
    _username.dispose();
    _usernameFocus.dispose();
    _password.dispose();
    _confirm.dispose();
    _displayName.dispose();
    _note.dispose();
    super.dispose();
  }

  Future<void> _submit() async {
    // A keyboard's submit comes whether or not the button takes a press.
    if (_submitting || !(_formKey.currentState?.validate() ?? false)) return;
    final l10n = context.l10n;
    final router = GoRouter.of(context);
    final from = pageIn(context);
    final extra = GoRouterState.of(context).extra;
    final asked = AskedFrom.of(context);
    // Read before the answer: it can land after the page was left.
    final auth = ref.read(authControllerProvider.notifier);
    final own = ref.read(ownJoinRequestProvider.notifier);
    final api = ref.read(apiClientProvider);
    final server = ref.read(serverBaseUrlProvider);
    final username = _username.text.trim();
    final displayName = _displayName.text.trim();
    final note = _note.text.trim();
    final token = widget.inviteToken;
    setState(() {
      _submitting = true;
      _error = null;
      _nameRefused = null;
    });
    widget.onBusy(true);
    try {
      if (token != null) {
        final shown = await auth.join(
          username: username,
          password: _password.text,
          displayName: displayName.isEmpty ? null : displayName,
          inviteToken: token,
        );
        // Signed in wherever they are. Overtaken before it showed, the
        // form is as it was before the press.
        if (shown) {
          widget.autofill.finish(accepted: true);
        } else {
          _settle();
        }
        return;
      }
      final result = await api.join(
        username: username,
        password: _password.text,
        displayName: displayName.isEmpty ? null : displayName,
        note: note.isEmpty ? null : note,
      );
      final here = await stillOnTop(router, (page) => page == from) && mounted;
      // The request is the visitor's: a password manager may keep it.
      if (here) widget.autofill.finish(accepted: true);
      await own.keep(
        server,
        OwnJoinRequest(username: username, secret: result.statusSecret!),
      );
      if (here) {
        _settle();
        return;
      }
      // Done with while the visitor was elsewhere: the form is never shown
      // again, and what it would have said is said where they are.
      forgetFinished(router, from.location, extra);
      asked.messenger.answer(l10n.authJoinSent);
    } on WaxDeckApiException catch (e) {
      // A refusal of what was just typed keeps the server's words: with
      // the form while this page is still there, else through the shell.
      final reason = e.params?['reason'];
      final ofName =
          reason == 'username-taken' || reason == 'username-asked-for';
      asked.refused(
        // The table words this one for the administrator who can decide it.
        reason == 'username-asked-for'
            ? l10n.authJoinNameAsked
            : explainRefusal(l10n, e),
        inline: (refusal) => setState(() {
          _submitting = false;
          ofName ? _nameRefused = refusal : _error = refusal;
        }),
        about: null,
        channel: ShellChannel.signIn,
        subject: 'join',
      );
      if (!mounted) return;
      if (reason == 'invite-unknown') widget.onUnknownInvite?.call();
      if (ofName) _usernameFocus.requestFocus();
      widget.onBusy(false);
    }
  }

  void _settle() {
    if (!mounted) return;
    setState(() => _submitting = false);
    widget.onBusy(false);
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final asking = widget.inviteToken == null;
    // Focused where no keyboard comes up over the page for it.
    final desk = switch (defaultTargetPlatform) {
      TargetPlatform.android || TargetPlatform.iOS => false,
      _ => true,
    };
    return CredentialAutofill(
      controller: widget.autofill,
      child: Form(
        key: _formKey,
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: <Widget>[
            WaxTextField(
              semanticsId: SemanticsIds.joinUsername,
              controller: _username,
              focusNode: _usernameFocus,
              autofocus: desk,
              label: l10n.authUsername,
              errorText: _nameRefused,
              onChanged: (_) {
                if (_nameRefused != null) setState(() => _nameRefused = null);
              },
              autofillHints: const [AutofillHints.newUsername],
              autocorrect: false,
              textInputAction: TextInputAction.next,
              validator: (value) => (value == null || value.trim().isEmpty)
                  ? l10n.authChooseUsername
                  : null,
            ),
            const SizedBox(height: WaxSpace.s16),
            WaxTextField(
              semanticsId: SemanticsIds.joinPassword,
              controller: _password,
              label: l10n.authPassword,
              obscureText: true,
              autofillHints: const [AutofillHints.newPassword],
              textInputAction: TextInputAction.next,
              validator: (value) => switch (value) {
                null || '' => l10n.authChoosePassword,
                final typed when typed.length < _passwordMin =>
                  l10n.authPasswordTooShort,
                _ => null,
              },
            ),
            const SizedBox(height: WaxSpace.s16),
            WaxTextField(
              semanticsId: SemanticsIds.joinConfirm,
              controller: _confirm,
              label: l10n.authConfirmPassword,
              obscureText: true,
              autofillHints: const [AutofillHints.newPassword],
              textInputAction: TextInputAction.next,
              validator: (value) =>
                  value != _password.text ? l10n.authPasswordsDiffer : null,
            ),
            const SizedBox(height: WaxSpace.s16),
            WaxTextField(
              semanticsId: SemanticsIds.joinDisplayName,
              controller: _displayName,
              label: l10n.authDisplayName,
              maxCharacters: _displayNameLimit,
              onSubmitted: (_) => _submit(),
            ),
            if (asking) ...<Widget>[
              const SizedBox(height: WaxSpace.s16),
              WaxTextField(
                semanticsId: SemanticsIds.joinNote,
                controller: _note,
                label: l10n.authJoinNote,
                maxLines: 4,
                maxCharacters: _noteLimit,
              ),
            ],
            const SizedBox(height: WaxSpace.s24),
            if (_error case final error?) ...<Widget>[
              Semantics(
                identifier: SemanticsIds.joinError,
                child: Text(
                  error,
                  key: const Key(SemanticsIds.joinError),
                  style: WaxType.body.copyWith(color: colors.error),
                  textAlign: TextAlign.center,
                ),
              ),
              const SizedBox(height: WaxSpace.s16),
            ],
            WaxButton(
              semanticsId: SemanticsIds.joinSubmit,
              label: asking ? l10n.authJoinSend : l10n.authJoinSubmit,
              expand: true,
              busy: _submitting,
              onPressed: _submitting ? null : _submit,
            ),
          ],
        ),
      ),
    );
  }
}
