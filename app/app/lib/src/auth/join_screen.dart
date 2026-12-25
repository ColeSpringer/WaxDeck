import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../providers.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import 'auth_controller.dart';
import 'credential_autofill.dart';
import 'join_form.dart';
import 'join_link_provider.dart';
import 'join_nav.dart';
import 'join_parts.dart';
import 'join_status.dart';
import 'own_join_request.dart';
import 'reach_again.dart';
import 'server_address.dart';

/// What the invite whose token this is would give, or why it does not work.
final invitePreviewProvider = FutureProvider.autoDispose
    .family<InvitePreview, String>((ref, token) {
      // Another server's answer is not this one's.
      ref.watch(serverBaseUrlProvider);
      return ref.watch(apiClientProvider).previewInvite(token);
    }, retry: retryUnlessRefused);

/// What the page says, one thing at a time.
sealed class _Face {
  const _Face();

  /// What tells one face from another: the same key keeps what it holds.
  String get key;
}

class _Waiting extends _Face {
  const _Waiting();

  @override
  String get key => 'wait';
}

class _Unreachable extends _Face {
  const _Unreachable(this.error);

  final Object error;

  @override
  String get key => 'unreachable';
}

class _SignedIn extends _Face {
  const _SignedIn(this.name, this.token);

  final String name;

  /// The invite in hand.
  final String token;

  @override
  String get key => 'signed-in';
}

class _Invite extends _Face {
  const _Invite(this.token);

  final String token;

  @override
  String get key => 'invite-$token';
}

class _Request extends _Face {
  const _Request(this.secret, {this.signedInAs});

  final String secret;
  final WaxDeckUser? signedInAs;

  @override
  String get key => 'request-$secret';
}

class _NoLink extends _Face {
  const _NoLink({required this.requests});

  final bool requests;

  @override
  String get key => requests ? 'ask' : 'closed';
}

/// Where somebody new comes in: by the invite they were sent, or by asking.
/// It also shows where a request stands, on the device that made it and on
/// one its link was opened on.
class JoinScreen extends ConsumerStatefulWidget {
  const JoinScreen({super.key});

  @override
  ConsumerState<JoinScreen> createState() => _JoinScreenState();
}

class _JoinScreenState extends ConsumerState<JoinScreen> {
  final _autofill = CredentialAutofillController();
  final _pasted = TextEditingController();

  /// An invite let go as the server does not know it, still spoken of.
  InviteLink? _unknown;

  /// The server a pasted link named.
  String? _pastedBase;

  /// A request the server no longer has.
  String? _gone;

  /// The face kept while the form's answer is out: the session it brings
  /// shows a moment before the page is left.
  _Face? _held;
  _Face _drawn = const _Waiting();

  var _haveInvite = false;
  var _connecting = false;
  var _signingOut = false;
  String? _pasteError;

  late final AppLifecycleListener _lifecycle;

  @override
  void initState() {
    super.initState();
    _lifecycle = AppLifecycleListener(onShow: _askWhetherItTakesRequests);
    // Not while the tree is being built, where no provider may move.
    scheduleMicrotask(_askWhetherItTakesRequests);
  }

  /// Whether the server takes requests can change while the app runs:
  /// somebody who found it closed tells the owner and looks again. Asked
  /// as the page opens and as the app comes back to the front, the last
  /// answer standing meanwhile.
  void _askWhetherItTakesRequests() {
    if (mounted && ref.read(bootstrapStatusProvider).hasValue) {
      ref.invalidate(bootstrapStatusProvider);
    }
  }

  @override
  void dispose() {
    _lifecycle.dispose();
    _pasted.dispose();
    super.dispose();
  }

  _Face _face() {
    final auth = ref.watch(authControllerProvider);
    final link = ref.watch(joinLinkProvider) ?? _unknown;
    // Nothing is said before the session is: a link opened as it is read
    // would show a form to somebody signed in.
    if (auth.isLoading && !auth.hasValue) return const _Waiting();
    final session = auth.value;
    if (session != null && session.authenticated) {
      final user = session.user!;
      return switch (link) {
        RequestLink(:final secret) => _Request(secret, signedInAs: user),
        InviteLink(:final secret) => _SignedIn(
          user.displayName ?? user.username,
          secret,
        ),
        // The redirect takes them home.
        null => const _Waiting(),
      };
    }
    switch (link) {
      case InviteLink(:final secret):
        return _Invite(secret);
      case RequestLink(:final secret):
        return _Request(secret);
      case null:
    }
    final own = ref.watch(ownJoinRequestProvider);
    if (own.isLoading && !own.hasValue) return const _Waiting();
    if (own.value case final mine? when mine.secret != _gone) {
      return _Request(mine.secret);
    }
    // The probe itself: what awaits it stays plainly loading, its failure
    // unsaid, until Riverpod has stopped asking.
    final probe = ref.watch(bootstrapStatusProvider);
    if (probe.value case final server?) {
      return _NoLink(requests: server.joinRequestsEnabled);
    }
    if (probe.error case final error?) return _Unreachable(error);
    return const _Waiting();
  }

  /// The server this page is on: the native build's address, or the page's
  /// own origin.
  Uri _server() {
    final base = ref.watch(serverBaseUrlProvider);
    return base.isEmpty ? Uri.base : Uri.parse(base);
  }

  void _paste() {
    final read = readJoinLink(_pasted.text);
    if (read == null) {
      setState(() => _pasteError = context.l10n.authJoinNotALink);
      return;
    }
    setState(() {
      _pasteError = null;
      _unknown = null;
      _gone = null;
      _haveInvite = false;
      _pastedBase = read.base;
    });
    // The same one pasted again is looked at again.
    ref.invalidate(invitePreviewProvider(read.link.secret));
    ref.read(joinLinkProvider.notifier).hold(read.link);
  }

  /// Drops the invite in hand, one the server does not know included.
  void _moveOn() {
    setState(() {
      _unknown = null;
      _pasteError = null;
    });
    ref.read(joinLinkProvider.notifier).drop();
  }

  void _lost(String token) {
    final link = InviteLink(token);
    if (ref.read(joinLinkProvider) != link) return;
    setState(() => _unknown = link);
    ref.read(joinLinkProvider.notifier).drop(link);
  }

  void _requestGone(String secret, {required bool signedIn}) {
    unawaited(ref.read(ownJoinRequestProvider.notifier).forget(secret: secret));
    // Somebody signed in is told where they are, with the way out.
    if (signedIn) return;
    setState(() => _gone = secret);
    ref.read(joinLinkProvider.notifier).drop(RequestLink(secret));
  }

  /// Switches to the server a pasted invite names, that address alone, and
  /// keeps the invite in hand for it.
  Future<void> _connectThere(String base, JoinLink link) async {
    if (_connecting) return;
    final l10n = context.l10n;
    final probe = ref.read(serverProbeProvider);
    final address = ref.read(serverAddressProvider.notifier);
    final links = ref.read(joinLinkProvider.notifier);
    setState(() {
      _connecting = true;
      _pasteError = null;
    });
    try {
      await probe(base);
    } on Exception {
      if (!mounted) return;
      setState(() {
        _connecting = false;
        _pasteError = l10n.authServerUnreachable;
      });
      return;
    }
    if (!mounted) return;
    await address.adopt(base);
    links.hold(link);
  }

  Future<void> _signOut() async {
    setState(() => _signingOut = true);
    try {
      await ref.read(authControllerProvider.notifier).logout();
    } finally {
      if (mounted) setState(() => _signingOut = false);
    }
  }

  void _stay() {
    final links = ref.read(joinLinkProvider.notifier);
    context.go(WaxRoute.home);
    links.drop();
  }

  /// Whether [error] says that an invite does not work, and not that the
  /// server could not say.
  static bool _isRefused(Object? error) =>
      error is WaxDeckApiException && error.code == 'join-refused';

  /// Leaves an invite that does not work for the sign-in form.
  Future<void> _toSignIn() async {
    final links = ref.read(joinLinkProvider.notifier);
    await leaveJoin(context);
    links.drop();
  }

  @override
  Widget build(BuildContext context) {
    ref.watch(reachAgainProvider);
    final l10n = context.l10n;
    final face = _drawn = _held ?? _face();
    final signedIn =
        ref.watch(authControllerProvider).value?.authenticated ?? false;
    final said = <Widget>[
      if (_gone != null && face is _NoLink) ...<Widget>[
        JoinHeading(key: const ValueKey('gone'), l10n.authJoinGone),
        const SizedBox(height: WaxSpace.s32),
      ],
      if (face is _Request && face.signedInAs != null) ...<Widget>[
        JoinLine(
          l10n.authJoinSignedIn(
            face.signedInAs!.displayName ?? face.signedInAs!.username,
          ),
        ),
        const SizedBox(height: WaxSpace.s24),
      ],
      KeyedSubtree(key: ValueKey(face.key), child: _draw(context, face)),
    ];
    // Built here, once a build, and handed to the layout builder below,
    // which runs on every scroll frame: a widget it is handed whole is
    // not built again.
    final body = Padding(
      padding: const EdgeInsets.all(WaxSpace.s24),
      child: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: 360),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: said,
        ),
      ),
    );
    return WaxScaffold(
      title: l10n.authJoinTitle,
      largeTitle: false,
      onBack: () {
        _autofill.finish(accepted: false);
        if (signedIn) {
          context.back(fallback: WaxRoute.home);
        } else {
          unawaited(leaveJoin(context));
        }
      },
      backSemanticsId: SemanticsIds.navBack,
      // Centred in what the bar leaves, as the sign-in form is, and
      // scrolling once a short window cannot hold it. Measured off the
      // viewport rather than SliverFillRemaining's intrinsic height, which
      // asks the form at the page's width, not its own narrower one, and
      // so comes up short where a line wraps.
      slivers: <Widget>[
        SliverLayoutBuilder(
          builder: (context, constraints) => SliverToBoxAdapter(
            child: ConstrainedBox(
              constraints: BoxConstraints(
                minHeight:
                    constraints.viewportMainAxisExtent -
                    constraints.precedingScrollExtent,
              ),
              child: Center(child: body),
            ),
          ),
        ),
      ],
    );
  }

  Widget _draw(BuildContext context, _Face face) {
    final l10n = context.l10n;
    switch (face) {
      case _Waiting():
        return const JoinWait();
      case _Unreachable(:final error):
        return JoinFailed(
          message: explainError(l10n, error),
          retry: l10n.commonRetry,
          retryId: SemanticsIds.joinRetry,
          onRetry: () => ref.invalidate(bootstrapStatusProvider),
        );
      case _SignedIn(:final name, :final token):
        final preview = ref.watch(invitePreviewProvider(token));
        if (preview.isLoading && !preview.hasValue && !preview.hasError) {
          return const JoinWait();
        }
        // Their own old one, opened to get here: nothing to sign out for.
        final works = !_isRefused(preview.error);
        return JoinFace(
          id: SemanticsIds.joinSignedIn,
          children: <Widget>[
            JoinHeading(l10n.authJoinSignedIn(name)),
            const SizedBox(height: WaxSpace.s8),
            JoinLine(works ? l10n.authJoinSignOutLead : l10n.authJoinDead),
            const SizedBox(height: WaxSpace.s24),
            if (works) ...<Widget>[
              WaxButton(
                semanticsId: SemanticsIds.joinSignOut,
                label: l10n.authJoinSignOut,
                expand: true,
                busy: _signingOut,
                onPressed: _signingOut ? null : _signOut,
              ),
              const SizedBox(height: WaxSpace.s8),
            ],
            WaxButton(
              semanticsId: SemanticsIds.joinStay,
              label: l10n.authJoinStay,
              kind: WaxButtonKind.text,
              expand: true,
              onPressed: _signingOut ? null : _stay,
            ),
          ],
        );
      case _Invite(:final token):
        return _invite(context, token);
      case _Request(:final secret, :final signedInAs):
        return JoinRequestView(
          secret: secret,
          signedInAs: signedInAs?.username,
          onGone: () => _requestGone(secret, signedIn: signedInAs != null),
          onLeft: _moveOn,
        );
      case _NoLink(requests: true):
        return _ask(context);
      case _NoLink(requests: false):
        return JoinFace(
          id: SemanticsIds.joinClosed,
          children: <Widget>[
            JoinHeading(l10n.authJoinClosed(_server().host)),
            const SizedBox(height: WaxSpace.s8),
            JoinLine(l10n.authJoinClosedLead),
            const SizedBox(height: WaxSpace.s24),
            ..._pasteField(context),
          ],
        );
    }
  }

  List<Widget> _pasteField(BuildContext context) {
    final l10n = context.l10n;
    return <Widget>[
      WaxTextField(
        semanticsId: SemanticsIds.joinLink,
        controller: _pasted,
        label: l10n.authJoinLink,
        errorText: _pasteError,
        keyboardType: TextInputType.url,
        autocorrect: false,
        onChanged: (_) {
          if (_pasteError != null) setState(() => _pasteError = null);
        },
        onSubmitted: (_) => _paste(),
      ),
      const SizedBox(height: WaxSpace.s12),
      WaxButton(
        semanticsId: SemanticsIds.joinLinkSubmit,
        label: l10n.authJoinContinue,
        kind: WaxButtonKind.tonal,
        expand: true,
        onPressed: _paste,
      ),
    ];
  }

  Widget _ask(BuildContext context) {
    final l10n = context.l10n;
    return Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        JoinHeading(l10n.authJoinAskTitle(_server().host)),
        const SizedBox(height: WaxSpace.s8),
        JoinLine(l10n.authJoinAskLead),
        const SizedBox(height: WaxSpace.s24),
        JoinForm(autofill: _autofill, onBusy: _hold),
        const SizedBox(height: WaxSpace.s12),
        // Set apart, or it reads as one more field of the request.
        if (_haveInvite) ...<Widget>[
          const SizedBox(height: WaxSpace.s12),
          const WaxHairline(),
          const SizedBox(height: WaxSpace.s24),
          ..._pasteField(context),
        ] else
          WaxButton(
            semanticsId: SemanticsIds.joinHaveInvite,
            label: l10n.authHaveInvite,
            kind: WaxButtonKind.text,
            expand: true,
            onPressed: () => setState(() => _haveInvite = true),
          ),
      ],
    );
  }

  void _hold(bool busy) {
    if (!mounted) return;
    setState(() => _held = busy ? _drawn : null);
  }

  Widget _invite(BuildContext context, String token) {
    final l10n = context.l10n;
    final provider = invitePreviewProvider(token);
    final preview = ref.watch(provider);
    ref.listen(provider, (_, next) {
      // A read on its way still carries the last one's error.
      if (next.isLoading) return;
      if (next.error case WaxDeckApiException(
        params: {'reason': 'invite-unknown'},
      )) {
        _lost(token);
      }
    });
    if (preview.value case final gives?) {
      return _welcome(context, token, gives);
    }
    final error = preview.error;
    // A refusal is being read again, as for a server just moved to.
    if (error == null ||
        preview.isLoading && error is WaxDeckApiException && error.isRefusal) {
      return const JoinWait();
    }
    if (error is! WaxDeckApiException || !_isRefused(error)) {
      return JoinFailed(
        message: explainError(l10n, error),
        retry: l10n.commonRetry,
        retryId: SemanticsIds.joinRetry,
        onRetry: () => ref.invalidate(provider),
      );
    }
    final server = _server();
    // Not known here, and the link said another server.
    final elsewhere = switch (_pastedBase) {
      final base?
          when error.params?['reason'] == 'invite-unknown' &&
              Uri.parse(base).authority != server.authority =>
        base,
      _ => null,
    };
    final requests = ref.watch(joinRequestsEnabledProvider).value ?? false;
    return JoinFace(
      id: SemanticsIds.joinRefused,
      children: <Widget>[
        if (elsewhere == null)
          JoinHeading(explainRefusal(l10n, error))
        else ...<Widget>[
          JoinHeading(l10n.authJoinElsewhere(Uri.parse(elsewhere).authority)),
          const SizedBox(height: WaxSpace.s12),
          if (kIsWeb)
            JoinLine(l10n.authJoinOpenLink)
          else
            WaxButton(
              semanticsId: SemanticsIds.joinConnect,
              label: l10n.authJoinConnect(Uri.parse(elsewhere).authority),
              expand: true,
              busy: _connecting,
              onPressed: _connecting
                  ? null
                  : () => _connectThere(elsewhere, InviteLink(token)),
            ),
        ],
        const SizedBox(height: WaxSpace.s24),
        ..._pasteField(context),
        if (requests) ...<Widget>[
          const SizedBox(height: WaxSpace.s8),
          WaxButton(
            semanticsId: SemanticsIds.joinAsk,
            label: l10n.authJoinAskInstead,
            kind: WaxButtonKind.text,
            expand: true,
            onPressed: _moveOn,
          ),
        ],
        const SizedBox(height: WaxSpace.s8),
        WaxButton(
          semanticsId: SemanticsIds.joinBack,
          label: l10n.authBackToSignIn,
          kind: WaxButtonKind.text,
          expand: true,
          onPressed: _toSignIn,
        ),
      ],
    );
  }

  /// An invite that works: who sent it, what it gives, and the form.
  Widget _welcome(BuildContext context, String token, InvitePreview gives) {
    final l10n = context.l10n;
    final host = _server().host;
    return Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        JoinFace(
          id: SemanticsIds.joinPreview,
          children: <Widget>[
            JoinHeading(l10n.authJoinInvitedBy(gives.invitedBy, host)),
            const SizedBox(height: WaxSpace.s12),
            JoinLine(switch (gives.libraries) {
              null => l10n.authJoinEveryLibrary,
              [] => l10n.authJoinNoLibrary,
              final names => l10n.authJoinLibraries(_listed(l10n, names)),
            }),
            if (gives.uploadEnabled) JoinLine(l10n.authJoinCanAdd),
            if (gives.roles.contains('admin')) JoinLine(l10n.authJoinAdmin),
          ],
        ),
        const SizedBox(height: WaxSpace.s24),
        JoinForm(
          autofill: _autofill,
          inviteToken: token,
          onBusy: _hold,
          onUnknownInvite: () => _lost(token),
        ),
      ],
    );
  }

  static String _listed(AppLocalizations l10n, List<String> names) =>
      names.length == 1
      ? names.single
      : l10n.authJoinNames(
          names.sublist(0, names.length - 1).join(', '),
          names.last,
        );
}
