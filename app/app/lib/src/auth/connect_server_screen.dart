import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'forget_server.dart';
import 'join_link_provider.dart';
import 'reach_again.dart';
import 'server_address.dart';

/// The pre-login server-address screen, native only: the web build is
/// served by the server it talks to and never sees it. Its own screen
/// rather than a login field, because the login screen fires pre-auth
/// probes the moment it mounts, which would race the typing here.
class ConnectServerScreen extends ConsumerStatefulWidget {
  const ConnectServerScreen({super.key});

  @override
  ConsumerState<ConnectServerScreen> createState() =>
      _ConnectServerScreenState();
}

class _ConnectServerScreenState extends ConsumerState<ConnectServerScreen> {
  final _address = TextEditingController();
  bool _probing = false;
  bool _forgetting = false;
  String? _error;

  /// Whether another screen is under this one, read as it is first built
  /// and kept: a dialog opened over it, or its own exit after a connect,
  /// must not change what it looks like.
  late final bool _overAnother = Navigator.canPop(context);

  @override
  void initState() {
    super.initState();
    _address.text = ref.read(serverAddressProvider) ?? '';
  }

  @override
  void dispose() {
    _address.dispose();
    super.dispose();
  }

  Future<void> _connect() async {
    // The button disables itself, but the text field's submit does not:
    // a second ladder racing the first would adopt whichever candidate
    // answered last.
    if (_probing || _forgetting) return;
    final l10n = context.l10n;
    // An invite link names its server, and that address alone is tried. A
    // token with no address names none.
    final invite = readJoinLink(_address.text);
    final candidates = switch (invite) {
      (base: final base?, link: _) => [base],
      null => serverAddressCandidates(_address.text),
      _ => const <String>[],
    };
    if (candidates.isEmpty) {
      setState(() => _error = l10n.authServerInvalid);
      return;
    }
    setState(() {
      _probing = true;
      _error = null;
    });
    final probe = ref.read(serverProbeProvider);
    final links = ref.read(joinLinkProvider.notifier);
    try {
      for (final candidate in candidates) {
        try {
          await probe(candidate);
        } on Exception {
          // Any failure reads as "not this candidate": the transport
          // wraps what it recognizes into WaxDeckApiException, and
          // whatever escapes the wrapping is the same answer. Narrower
          // than this and an odd throw leaves the screen spinning with
          // the whole app pinned behind it.
          continue;
        }
        if (!mounted) return;
        await ref.read(serverAddressProvider.notifier).adopt(candidate);
        if (!mounted) return;
        // Adopting clears any stored token, so sign-in is what comes next,
        // or joining by the invite. One in hand was for the last server.
        if (invite == null) {
          links.drop();
          context.go(WaxRoute.login);
        } else {
          links.hold(invite.link);
          context.go(WaxRoute.join);
        }
        return;
      }
      if (!mounted) return;
      setState(() => _error = l10n.authServerUnreachable);
    } finally {
      // On every path, success included: a failed adopt or an escape
      // from above must not leave the one affordance on this screen
      // disabled forever.
      if (mounted) setState(() => _probing = false);
    }
  }

  Future<void> _forget(String address) async {
    final l10n = context.l10n;
    final forget = ref.read(forgetServerProvider);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: Text(l10n.authServerForgetTitle(address)),
        content: WaxProse(l10n.authServerForgetBody),
        actions: <Widget>[
          WaxButton(
            label: l10n.authServerForgetKeep,
            kind: WaxButtonKind.text,
            onPressed: () => Navigator.of(context).pop(false),
          ),
          WaxButton(
            key: const Key(SemanticsIds.connectServerForgetConfirm),
            semanticsId: SemanticsIds.connectServerForgetConfirm,
            label: l10n.authServerForgetConfirm,
            kind: WaxButtonKind.destructive,
            onPressed: () => Navigator.of(context).pop(true),
          ),
        ],
      ),
    );
    if (confirmed != true || !mounted) return;
    final from = AskedFrom.of(context);
    setState(() {
      _forgetting = true;
      _error = null;
    });
    try {
      await forget();
      if (mounted) _address.clear();
    } on Object catch (error) {
      // Under the form while this page is still there, else through the
      // shell, so a refusal is never lost with a page left.
      from.refused(
        explainError(l10n, error),
        inline: (refusal) => setState(() => _error = refusal),
        about: null,
        channel: ShellChannel.signIn,
        subject: 'forget-server',
      );
    } finally {
      if (mounted) setState(() => _forgetting = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    ref.watch(reachAgainProvider);
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final stored = ref.watch(serverAddressProvider);
    final form = ConstrainedBox(
      constraints: const BoxConstraints(maxWidth: 360),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          WaxBrandBlock(tagline: l10n.authServerConnectTagline),
          const SizedBox(height: WaxSpace.s32),
          WaxTextField(
            semanticsId: SemanticsIds.connectServerAddress,
            controller: _address,
            label: l10n.authServerAddressLabel,
            hint: l10n.authServerAddressHint,
            autofocus: true,
            keyboardType: TextInputType.url,
            autocorrect: false,
            onSubmitted: (_) => _connect(),
          ),
          const SizedBox(height: WaxSpace.s24),
          if (_error != null) ...[
            Semantics(
              identifier: SemanticsIds.connectServerError,
              child: Text(
                _error!,
                key: const Key(SemanticsIds.connectServerError),
                style: WaxType.body.copyWith(color: colors.error),
                textAlign: TextAlign.center,
              ),
            ),
            const SizedBox(height: WaxSpace.s16),
          ],
          WaxButton(
            semanticsId: SemanticsIds.connectServerSubmit,
            label: l10n.authServerConnect,
            expand: true,
            busy: _probing,
            onPressed: _probing || _forgetting ? null : _connect,
          ),
          if (stored != null) ...[
            const SizedBox(height: WaxSpace.s8),
            WaxButton(
              key: const Key(SemanticsIds.connectServerForget),
              semanticsId: SemanticsIds.connectServerForget,
              label: l10n.authServerForget,
              kind: WaxButtonKind.destructive,
              onPressed: _probing || _forgetting ? null : () => _forget(stored),
            ),
          ],
        ],
      ),
    );
    // A cold start has nothing under it and nothing to go back to. Opened
    // over sign-in or setup it draws the arrow they draw, because the
    // focused address field keeps the keyboard's back to itself.
    if (!_overAnother) {
      return ShellMessageArea(
        child: Scaffold(
          body: WaxPlainTextStyle(
            child: Center(
              child: SingleChildScrollView(
                padding: const EdgeInsets.all(WaxSpace.s24),
                child: form,
              ),
            ),
          ),
        ),
      );
    }
    return WaxScaffold(
      title: l10n.authChangeServer,
      largeTitle: false,
      onBack: () => context.back(fallback: WaxRoute.login),
      backSemanticsId: SemanticsIds.navBack,
      slivers: <Widget>[
        SliverLayoutBuilder(
          builder: (context, constraints) => SliverToBoxAdapter(
            child: ConstrainedBox(
              constraints: BoxConstraints(
                minHeight:
                    constraints.viewportMainAxisExtent -
                    constraints.precedingScrollExtent,
              ),
              child: Center(
                child: Padding(
                  padding: const EdgeInsets.all(WaxSpace.s24),
                  child: form,
                ),
              ),
            ),
          ),
        ),
      ],
    );
  }
}
