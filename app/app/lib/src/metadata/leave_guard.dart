import 'dart:async';

import 'package:go_router/go_router.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../shell/adaptive_shell.dart' show waxShellBranches;
import '../shell/navigation_history.dart';
import '../shell/semantics_ids.dart';

/// The question on screen, by the navigator it is over.
final _asking = Expando<({GuardPlace place, Future<bool> answer})>();

/// Asks whether unsaved edits may be dropped, for a move that would drop
/// them; true once the person says discard. Of an editor not on top it says
/// where that is. Asked again while it is up, the one question answers
/// both; of another place, it takes its turn.
Future<bool> confirmDiscardEdits(
  BuildContext context, {
  GuardPlace place = onTop,
}) async {
  final navigator = Navigator.of(context, rootNavigator: true);
  for (var up = _asking[navigator]; up != null; up = _asking[navigator]) {
    final answer = await up.answer;
    if (up.place == place) return answer;
    if (!context.mounted) return false;
  }
  final answer = _confirmDiscardEdits(
    context,
    place,
  ).whenComplete(() => _asking[navigator] = null);
  _asking[navigator] = (place: place, answer: answer);
  return answer;
}

Future<bool> _confirmDiscardEdits(
  BuildContext context,
  GuardPlace place,
) async {
  final l10n = context.l10n;
  final discard = await showDialog<bool>(
    context: context,
    builder: (context) => AlertDialog(
      title: Text(l10n.metadataDiscardTitle),
      content: WaxProse(switch (place) {
        (tab: final tab?, behind: _) => l10n.metadataDiscardTabBody(
          waxShellBranches[tab].labelOf(l10n),
        ),
        (tab: _, behind: true) => l10n.metadataDiscardBehindBody,
        _ => l10n.metadataDiscardBody,
      }),
      actions: <Widget>[
        WaxButton(
          label: l10n.commonCancel,
          kind: WaxButtonKind.text,
          onPressed: () => Navigator.of(context).pop(false),
        ),
        WaxButton(
          label: l10n.metadataDiscardConfirm,
          semanticsId: SemanticsIds.workbenchDiscardConfirm,
          onPressed: () => Navigator.of(context).pop(true),
        ),
      ],
    ),
  );
  return discard ?? false;
}

/// What a form holds that the server has not answered for: nothing, only
/// what a save sent as it stands, or typing no save has.
enum Unsaved {
  nothing,
  sent,
  typed;

  /// What [changed] is once a save was sent [sent].
  static Unsaved of(Map<String, String> changed, Map<String, String> sent) =>
      changed.isEmpty
      ? nothing
      : changed.entries.every((entry) => sent[entry.key] == entry.value)
      ? Unsaved.sent
      : typed;

  /// This and [other], two forms of one page, as one.
  Unsaved and(Unsaved other) => index > other.index ? this : other;
}

/// Asks before a move takes [child]'s page or sheet away with what [holds]
/// says it has unsaved. The moves of the page go through [WaxHistory], which
/// asks this. A sheet's back is the navigator's own, as is a page's edge
/// swipe, which is off while something is held.
class LeaveGuard extends StatefulWidget {
  const LeaveGuard({super.key, required this.holds, required this.child})
    : stepBack = null;

  /// One that has a step back [stepBack] in place of the page, while [holds]
  /// says so. Any other move is not its to ask of.
  const LeaveGuard.step({
    super.key,
    required this.holds,
    required Future<void> Function() this.stepBack,
    required this.child,
  });

  /// Read at each build, so whoever changes it rebuilds this, and at the
  /// move itself.
  final bool Function() holds;

  final Future<void> Function()? stepBack;

  final Widget child;

  @override
  State<LeaveGuard> createState() => _LeaveGuardState();
}

class _LeaveGuardState extends State<LeaveGuard> {
  late final _guard = PageGuard(
    holds: () => (_sheet?.isActive ?? true) && widget.holds(),
    mayLeave: _mayLeave,
    stepOnly: widget.stepBack != null,
  );
  WaxHistory? _history;

  /// The sheet this is in, if not in a page.
  Route<Object?>? _sheet;

  Future<bool> _mayLeave([GuardPlace place = onTop]) async {
    if (widget.stepBack case final stepBack?) {
      await stepBack();
      return false;
    }
    return confirmDiscardEdits(context, place: place);
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final route = ModalRoute.of(context);
    final router = route == null ? null : GoRouter.maybeOf(context);
    final history = router == null ? null : WaxHistory.of(router);
    if (route?.settings is Page<Object?>) {
      if (history != null) _guard.page = pageIn(context);
    } else {
      _sheet = route;
      // The page it opened over, which goes with it.
      _guard.page ??= history?.topPage;
    }
    if (identical(history, _history)) return;
    _history?.unguard(_guard);
    _history = history?..guard(_guard);
  }

  @override
  void dispose() {
    _history?.unguard(_guard);
    super.dispose();
  }

  Future<void> _refused() async {
    final route = ModalRoute.of(context);
    if (widget.holds() && !await _mayLeave()) return;
    closeFinished(route);
  }

  @override
  Widget build(BuildContext context) => PopScope(
    canPop: !widget.holds(),
    onPopInvokedWithResult: (popped, _) {
      if (!popped) unawaited(_refused());
    },
    child: widget.child,
  );
}
