import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart' show Backoff;
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import '../sharing/share_dialog.dart' show shareUrlOn;
import 'auth_controller.dart';
import 'join_link_provider.dart';
import 'join_nav.dart';
import 'join_parts.dart';
import 'login_screen.dart';
import 'own_join_request.dart';

/// Where a request to join stands, by its status secret. Not retried: the
/// page asks again at a pace of its own.
final joinStatusProvider = FutureProvider.autoDispose
    .family<JoinStatus, String>((ref, secret) {
      // Another server's answer is not this one's.
      ref.watch(serverBaseUrlProvider);
      return ref.watch(apiClientProvider).joinStatus(secret);
    }, retry: (_, _) => null);

/// The status of one request to join, asked again by itself while it waits:
/// after ten seconds, then less often up to once a minute, and at once when
/// the app comes back to the front. Only while the page is on top and the
/// app in front.
class JoinRequestView extends ConsumerStatefulWidget {
  const JoinRequestView({
    required this.secret,
    required this.onGone,
    required this.onLeft,
    this.signedInAs,
    super.key,
  });

  final String secret;

  /// The username signed in here, or null where nobody is: somebody signed
  /// in is shown the status and offered no way to sign in or ask.
  final String? signedInAs;

  /// The server no longer has the request.
  final VoidCallback onGone;

  /// The visitor asks for another account, or again.
  final VoidCallback onLeft;

  @override
  ConsumerState<JoinRequestView> createState() => _JoinRequestViewState();
}

class _JoinRequestViewState extends ConsumerState<JoinRequestView> {
  final _wait = Backoff(
    first: const Duration(seconds: 10),
    last: const Duration(minutes: 1),
  );
  Timer? _next;
  late final AppLifecycleListener _lifecycle;
  var _front = true;
  var _onTop = true;
  var _signingIn = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    _front = _inFront(WidgetsBinding.instance.lifecycleState);
    _lifecycle = AppLifecycleListener(
      onStateChange: (state) {
        final front = _inFront(state);
        if (front == _front) return;
        _front = front;
        // At once: an app out of sight draws no frame to stop it in.
        if (!front) {
          _stop();
          return;
        }
        _wait.reset();
        _ask();
      },
    );
  }

  static bool _inFront(AppLifecycleState? state) => switch (state) {
    null || AppLifecycleState.resumed || AppLifecycleState.inactive => true,
    _ => false,
  };

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _onTop = ModalRoute.isCurrentOf(context) ?? true;
  }

  @override
  void dispose() {
    _stop();
    _lifecycle.dispose();
    super.dispose();
  }

  void _stop() {
    _next?.cancel();
    _next = null;
  }

  void _ask() {
    _stop();
    if (!_front || !_onTop) return;
    final read = joinStatusProvider(widget.secret);
    if (!ref.read(read).isLoading) ref.invalidate(read);
  }

  /// Arms the next ask while there is something to wait for and somebody to
  /// see it.
  void _pace(AsyncValue<JoinStatus> read) {
    if (read.isLoading) return;
    // One the server no longer has never gets an answer.
    final undecided = read.hasError
        ? !_isGone(read.error)
        : read.value?.state == JoinRequestState.waiting;
    if (undecided && _front && _onTop) {
      _next ??= Timer(_wait.take(), _ask);
    } else {
      _stop();
      if (!_onTop) _wait.reset();
    }
  }

  /// Keeps a request shown by its link for this device, unless the account
  /// signed in is the one it asked for.
  void _keep(JoinStatus status) {
    if (status.username.toLowerCase() == widget.signedInAs?.toLowerCase()) {
      return;
    }
    final request = OwnJoinRequest(
      username: status.username,
      secret: widget.secret,
    );
    if (ref.read(ownJoinRequestProvider).value == request) return;
    unawaited(
      ref
          .read(ownJoinRequestProvider.notifier)
          .keep(ref.read(serverBaseUrlProvider), request),
    );
  }

  static bool _isGone(Object? error) =>
      error is WaxDeckApiException && error.code == 'not-found';

  /// Leaves for sign-in, then lets the link go: a link moving under the
  /// router while a pop is on its way would put the page back.
  Future<void> _toSignIn() async {
    final links = ref.read(joinLinkProvider.notifier);
    await leaveJoin(context);
    links.drop();
  }

  void _stay() {
    final links = ref.read(joinLinkProvider.notifier);
    context.go(WaxRoute.home);
    links.drop();
  }

  void _another() {
    unawaited(
      ref.read(ownJoinRequestProvider.notifier).forget(secret: widget.secret),
    );
    widget.onLeft();
  }

  Future<void> _copy() async {
    final l10n = context.l10n;
    final messenger = ShellMessenger.of(context);
    await Clipboard.setData(
      ClipboardData(
        text: shareUrlOn(
          ref.read(serverBaseUrlProvider),
          '${WaxRoute.join}#${widget.secret}',
        ),
      ),
    );
    messenger.answer(l10n.authJoinCopied);
  }

  Future<void> _bySso(OidcProvider provider) async {
    final l10n = context.l10n;
    final from = AskedFrom.of(context);
    final auth = ref.read(authControllerProvider.notifier);
    setState(() {
      _signingIn = true;
      _error = null;
    });
    ref.read(joinLinkProvider.notifier).drop();
    void refused(String refusal) => from.refused(
      refusal,
      inline: (refusal) => setState(() {
        _signingIn = false;
        _error = refusal;
      }),
      about: null,
      channel: ShellChannel.signIn,
      subject: 'sign-in',
    );
    try {
      // On the web the browser is leaving; natively the session shows.
      final shown = await auth.loginWithOidc(provider);
      if (!shown && mounted) setState(() => _signingIn = false);
    } on WaxDeckApiException catch (e) {
      refused(signInError(l10n, e, l10n.authSsoFailed));
    } on TimeoutException {
      refused(l10n.authTimedOut);
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final provider = joinStatusProvider(widget.secret);
    final read = ref.watch(provider);
    ref.listen(provider, (_, next) {
      if (next.isLoading) return;
      if (_isGone(next.error)) {
        widget.onGone();
      } else if (next.value case final status?) {
        _keep(status);
      }
    });
    _pace(read);
    final signedIn = widget.signedInAs != null;
    final leave = WaxButton(
      semanticsId: signedIn ? SemanticsIds.joinStay : SemanticsIds.joinBack,
      label: signedIn ? l10n.authJoinStay : l10n.authBackToSignIn,
      kind: WaxButtonKind.text,
      expand: true,
      onPressed: signedIn ? _stay : _toSignIn,
    );
    if (_isGone(read.error)) {
      // Somebody signed out is moved off this as it is heard.
      return Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: <Widget>[
          JoinHeading(l10n.authJoinGone),
          const SizedBox(height: WaxSpace.s24),
          leave,
        ],
      );
    }
    final status = read.value;
    if (status == null) {
      final error = read.error;
      if (error == null) return const JoinWait();
      return JoinFailed(
        message: explainError(l10n, error),
        retry: l10n.commonRetry,
        retryId: SemanticsIds.joinRetry,
        onRetry: _ask,
      );
    }
    final requests = ref.watch(joinRequestsEnabledProvider).value ?? false;
    return JoinFace(
      id: SemanticsIds.joinStatus(status.state.name),
      children: switch (status.state) {
        JoinRequestState.waiting => <Widget>[
          const Center(child: WaxIcon(WaxIcons.hourglass, size: 48)),
          const SizedBox(height: WaxSpace.s16),
          JoinHeading(l10n.authJoinWaitingTitle),
          const SizedBox(height: WaxSpace.s8),
          JoinLine(
            l10n.authJoinWaiting(
              status.username,
              l10n.relativeSpaced(status.requestedAt),
            ),
          ),
          const SizedBox(height: WaxSpace.s24),
          WaxButton(
            semanticsId: SemanticsIds.joinCopyLink,
            label: l10n.authJoinCopyLink,
            kind: WaxButtonKind.tonal,
            expand: true,
            onPressed: _copy,
          ),
          const SizedBox(height: WaxSpace.s4),
          JoinLine(l10n.authJoinCopyHelp, quiet: true),
          const SizedBox(height: WaxSpace.s16),
          leave,
          if (!signedIn)
            WaxButton(
              semanticsId: SemanticsIds.joinAgain,
              label: l10n.authJoinAnother,
              kind: WaxButtonKind.text,
              expand: true,
              onPressed: _another,
            ),
        ],
        JoinRequestState.approved => <Widget>[
          JoinHeading(l10n.authJoinApprovedTitle),
          if (!signedIn) ..._signInBy(context, status),
          const SizedBox(height: WaxSpace.s16),
          if (signedIn) leave,
        ],
        JoinRequestState.declined => <Widget>[
          JoinHeading(l10n.authJoinDeclinedTitle),
          // The administrator's own words, as plain text.
          if (status.reason case final words? when words.isNotEmpty) ...[
            const SizedBox(height: WaxSpace.s8),
            WaxProse(
              l10n.authJoinWords(words),
              textAlign: TextAlign.center,
              style: WaxType.body.copyWith(
                color: WaxColors.of(context).textPrimary,
              ),
            ),
          ],
          const SizedBox(height: WaxSpace.s24),
          if (!signedIn && requests) ...<Widget>[
            WaxButton(
              semanticsId: SemanticsIds.joinAgain,
              label: l10n.authJoinAskAgain,
              expand: true,
              onPressed: _another,
            ),
            const SizedBox(height: WaxSpace.s8),
          ],
          leave,
        ],
      },
    );
  }

  /// What an approved request signs in by: the provider it was made
  /// through, else the password it was made with, at the sign-in form.
  List<Widget> _signInBy(BuildContext context, JoinStatus status) {
    final l10n = context.l10n;
    final sso = status.provider == null
        ? null
        : ref
              .watch(oidcProvidersProvider)
              .value
              ?.where((provider) => provider.id == status.provider)
              .firstOrNull;
    return <Widget>[
      const SizedBox(height: WaxSpace.s8),
      JoinLine(switch ((sso, status.provider)) {
        (final sso?, _) => l10n.authJoinApprovedBy(
          status.username,
          sso.displayName,
        ),
        // Theirs is not among the ways to sign in, or not known to be yet:
        // they chose no password.
        (null, _?) => l10n.authJoinApprovedName(status.username),
        (null, null) => l10n.authJoinApproved(status.username),
      }),
      const SizedBox(height: WaxSpace.s24),
      if (_error case final error?) ...<Widget>[
        Text(
          error,
          style: WaxType.body.copyWith(color: WaxColors.of(context).error),
          textAlign: TextAlign.center,
        ),
        const SizedBox(height: WaxSpace.s16),
      ],
      WaxButton(
        semanticsId: SemanticsIds.joinSignIn,
        label: sso == null
            ? l10n.authJoinSignIn
            : l10n.authContinueWith(sso.displayName),
        icon: sso == null ? null : WaxIcons.signIn,
        expand: true,
        busy: _signingIn,
        onPressed: _signingIn
            ? null
            : sso == null
            ? () {
                ref.read(loginPrefillProvider.notifier).fill(status.username);
                _toSignIn();
              }
            : () => _bySso(sso),
      ),
      const SizedBox(height: WaxSpace.s8),
      WaxButton(
        semanticsId: SemanticsIds.joinBack,
        label: l10n.authBackToSignIn,
        kind: WaxButtonKind.text,
        expand: true,
        onPressed: _toSignIn,
      ),
    ];
  }
}
