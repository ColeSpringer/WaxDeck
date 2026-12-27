import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import '../l10n/l10n.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'auth_controller.dart';
import 'credential_autofill.dart';
import 'join_nav.dart';
import 'own_join_request.dart';
import 'reach_again.dart';

/// Configured single-sign-on providers, for rendering login buttons. An
/// unreachable server hides the buttons rather than erroring the form.
final oidcProvidersProvider = FutureProvider<List<OidcProvider>>(
  (ref) => ref.watch(apiClientProvider).oidcProviders(),
);

/// The name the sign-in form opens filled with, where a page that knows it
/// sends somebody there; taken by the form as it fills.
final loginPrefillProvider = NotifierProvider<LoginPrefill, String?>(
  LoginPrefill.new,
);

class LoginPrefill extends Notifier<String?> {
  @override
  String? build() => null;

  void fill(String username) => state = username;

  void take() => state = null;
}

/// `explainRefusal`, except for `unauthenticated`: the table tells a reader
/// to sign in again, which is what just failed, and the server answers a
/// log line. [rejected] is what this half of the form says.
String signInError(AppLocalizations l10n, Object error, String rejected) {
  if (error is WaxDeckApiException && error.code == 'unauthenticated') {
    return rejected;
  }
  return explainRefusal(l10n, error);
}

/// Username and password form, plus one button per configured SSO
/// provider. On success the auth controller flips to authenticated and
/// the root gate swaps this screen for the library.
class LoginScreen extends ConsumerStatefulWidget {
  const LoginScreen({super.key});

  @override
  ConsumerState<LoginScreen> createState() => _LoginScreenState();
}

class _LoginScreenState extends ConsumerState<LoginScreen> {
  final _formKey = GlobalKey<FormState>();
  final _autofill = CredentialAutofillController();
  final _username = TextEditingController();
  final _password = TextEditingController();
  bool _submitting = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    ref.listenManual(loginPrefillProvider, fireImmediately: true, (_, name) {
      if (name == null) return;
      _username.text = name;
      _password.clear();
      // Not while the tree is being built, where no provider may move.
      final prefill = ref.read(loginPrefillProvider.notifier);
      scheduleMicrotask(prefill.take);
    });
  }

  @override
  void dispose() {
    _username.dispose();
    _password.dispose();
    super.dispose();
  }

  Future<void> _submit() async {
    if (!(_formKey.currentState?.validate() ?? false)) return;
    final l10n = context.l10n;
    final from = AskedFrom.of(context);
    setState(() {
      _submitting = true;
      _error = null;
    });
    try {
      final shown = await ref
          .read(authControllerProvider.notifier)
          .login(username: _username.text, password: _password.text);
      // On success the root gate unmounts this screen, and a password
      // manager may keep the credentials it took.
      if (shown) {
        _autofill.finish(accepted: true);
      } else {
        _overtaken();
      }
    } on WaxDeckApiException catch (e) {
      _refused(from, signInError(l10n, e, l10n.authSignInRejected));
    }
  }

  /// A sign-in overtaken before it showed leaves the form as it was before
  /// the press: whatever came instead may have left nobody signed in.
  void _overtaken() {
    if (mounted) setState(() => _submitting = false);
  }

  /// Says [error] under the form while this page is still there, else
  /// through the shell, so a refusal is never lost with a page left.
  void _refused(AskedFrom from, String error) => from.refused(
    error,
    inline: (error) => setState(() {
      _submitting = false;
      _error = error;
    }),
    about: null,
    channel: ShellChannel.signIn,
    subject: 'sign-in',
  );

  Future<void> _oidcSubmit(OidcProvider provider) async {
    final l10n = context.l10n;
    final from = AskedFrom.of(context);
    setState(() {
      _submitting = true;
      _error = null;
    });
    try {
      final shown = await ref
          .read(authControllerProvider.notifier)
          .loginWithOidc(provider);
      // Web: the browser is navigating away, keep the spinner. Native: on
      // success the root gate unmounts this screen.
      if (!shown) _overtaken();
    } on WaxDeckApiException catch (e) {
      _refused(from, signInError(l10n, e, l10n.authSsoFailed));
    } on TimeoutException {
      _refused(from, l10n.authTimedOut);
    }
  }

  @override
  Widget build(BuildContext context) {
    ref.watch(reachAgainProvider);
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final oidcProviders =
        ref.watch(oidcProvidersProvider).value ?? const <OidcProvider>[];
    final asking = ref.watch(joinRequestsEnabledProvider).value ?? false;
    final asked = ref.watch(ownJoinRequestProvider).value != null;
    // The form's own refusal, else that the last session read did not
    // reach the server, until one does. Not over a sign-in in flight,
    // whose answer is the newer word.
    final said =
        _error ??
        switch (ref.watch(authControllerProvider).error) {
          final WaxDeckApiException lost
              when lost.unreachable && !_submitting =>
            explainError(l10n, lost),
          _ => null,
        };
    return ShellMessageArea(
      child: Scaffold(
        body: WaxPlainTextStyle(
          child: Center(
            child: SingleChildScrollView(
              padding: const EdgeInsets.all(WaxSpace.s24),
              child: ConstrainedBox(
                constraints: const BoxConstraints(maxWidth: 360),
                child: CredentialAutofill(
                  controller: _autofill,
                  child: Form(
                    key: _formKey,
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: [
                        // The mark, not the name set as a heading: this is the
                        // first screen an account ever sees, and the one place
                        // the identity is the whole content.
                        WaxBrandBlock(tagline: l10n.authTagline),
                        const SizedBox(height: WaxSpace.s32),
                        WaxTextField(
                          semanticsId: SemanticsIds.loginUsername,
                          controller: _username,
                          label: l10n.authUsername,
                          autofillHints: const [AutofillHints.username],
                          validator: (value) =>
                              (value == null || value.trim().isEmpty)
                              ? l10n.authEnterUsername
                              : null,
                        ),
                        const SizedBox(height: WaxSpace.s16),
                        WaxTextField(
                          semanticsId: SemanticsIds.loginPassword,
                          controller: _password,
                          label: l10n.authPassword,
                          obscureText: true,
                          autofillHints: const [AutofillHints.password],
                          validator: (value) => (value == null || value.isEmpty)
                              ? l10n.authEnterPassword
                              : null,
                          onSubmitted: (_) => _submit(),
                        ),
                        const SizedBox(height: WaxSpace.s24),
                        if (said != null) ...[
                          Semantics(
                            identifier: SemanticsIds.loginError,
                            child: Text(
                              said,
                              key: const Key(SemanticsIds.loginError),
                              style: WaxType.body.copyWith(color: colors.error),
                              textAlign: TextAlign.center,
                            ),
                          ),
                          const SizedBox(height: WaxSpace.s16),
                        ],
                        WaxButton(
                          semanticsId: SemanticsIds.loginSubmit,
                          label: l10n.authLogIn,
                          expand: true,
                          busy: _submitting,
                          onPressed: _submitting ? null : _submit,
                        ),
                        const SizedBox(height: WaxSpace.s12),
                        WaxButton(
                          semanticsId: SemanticsIds.joinOpen,
                          label: asked
                              ? l10n.authJoinSeeRequest
                              : asking
                              ? l10n.authJoinAskOpen
                              : l10n.authHaveInvite,
                          kind: WaxButtonKind.text,
                          expand: true,
                          onPressed: _submitting
                              ? null
                              : () => openJoin(context),
                        ),
                        if (oidcProviders.isNotEmpty) ...[
                          const SizedBox(height: WaxSpace.s24),
                          Row(
                            children: [
                              const Expanded(child: WaxHairline()),
                              Padding(
                                padding: const EdgeInsets.symmetric(
                                  horizontal: WaxSpace.s12,
                                ),
                                child: Text(
                                  l10n.authOr,
                                  style: WaxType.bodySmall.copyWith(
                                    color: colors.textSecondary,
                                  ),
                                ),
                              ),
                              const Expanded(child: WaxHairline()),
                            ],
                          ),
                          for (final provider in oidcProviders) ...[
                            const SizedBox(height: WaxSpace.s16),
                            WaxButton(
                              key: ValueKey(provider.id),
                              semanticsId: SemanticsIds.oidcLogin(provider.id),
                              label: l10n.authContinueWith(
                                provider.displayName,
                              ),
                              icon: WaxIcons.signIn,
                              kind: WaxButtonKind.tonal,
                              expand: true,
                              onPressed: _submitting
                                  ? null
                                  : () => _oidcSubmit(provider),
                            ),
                          ],
                        ],
                        // Which server this form signs into, native only: the
                        // web build is served by its own server and has no
                        // other one to name.
                        if (!kIsWeb) ...[
                          const SizedBox(height: WaxSpace.s24),
                          Text(
                            ref.watch(serverAddressProvider) ?? '',
                            style: WaxType.bodySmall.copyWith(
                              color: colors.textSecondary,
                            ),
                            textAlign: TextAlign.center,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                          ),
                          WaxButton(
                            semanticsId: SemanticsIds.connectServerOpen,
                            label: l10n.authChangeServer,
                            kind: WaxButtonKind.text,
                            expand: true,
                            onPressed: _submitting
                                ? null
                                : () =>
                                      context.pushOnce(WaxRoute.serverConnect),
                          ),
                        ],
                      ],
                    ),
                  ),
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}
