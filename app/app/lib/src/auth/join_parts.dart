import 'package:waxdeck_ui/waxdeck_ui.dart';

/// The heading of one face of the Join page.
class JoinHeading extends StatelessWidget {
  const JoinHeading(this.text, {super.key});

  final String text;

  @override
  Widget build(BuildContext context) => Semantics(
    header: true,
    child: Text(
      text,
      style: WaxType.titleEntity.copyWith(
        color: WaxColors.of(context).textPrimary,
      ),
      textAlign: TextAlign.center,
    ),
  );
}

/// A centred paragraph under a heading, [quiet] for an aside.
class JoinLine extends StatelessWidget {
  const JoinLine(this.text, {this.quiet = false, super.key});

  final String text;
  final bool quiet;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return Text(
      text,
      style: (quiet ? WaxType.bodySmall : WaxType.body).copyWith(
        color: quiet ? colors.textSecondary : colors.textPrimary,
      ),
      textAlign: TextAlign.center,
    );
  }
}

/// One face, as a node of its own with what is in it beside it rather than
/// folded into it.
class JoinFace extends StatelessWidget {
  const JoinFace({required this.id, required this.children, super.key});

  final String id;
  final List<Widget> children;

  @override
  Widget build(BuildContext context) => Semantics(
    identifier: id,
    container: true,
    explicitChildNodes: true,
    child: Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: children,
    ),
  );
}

/// The wait for an answer the page cannot say anything without.
class JoinWait extends StatelessWidget {
  const JoinWait({super.key});

  @override
  Widget build(BuildContext context) => const Center(child: WaxSpinner());
}

/// A read that failed for want of an answer, with the way to ask again.
class JoinFailed extends StatelessWidget {
  const JoinFailed({
    required this.message,
    required this.retry,
    required this.onRetry,
    required this.retryId,
    super.key,
  });

  final String message;
  final String retry;
  final VoidCallback onRetry;
  final String retryId;

  @override
  Widget build(BuildContext context) => Column(
    mainAxisSize: MainAxisSize.min,
    crossAxisAlignment: CrossAxisAlignment.stretch,
    children: <Widget>[
      JoinLine(message),
      const SizedBox(height: WaxSpace.s16),
      WaxButton(
        semanticsId: retryId,
        label: retry,
        kind: WaxButtonKind.tonal,
        onPressed: onRetry,
      ),
    ],
  );
}
