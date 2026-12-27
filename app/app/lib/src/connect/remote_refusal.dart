import 'package:waxdeck_api/waxdeck_api.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../shell/routes.dart';
import '../shell/shell_messages.dart';

/// What a device playing elsewhere is told, or done with.
enum RemoteVerb { toggle, next, previous, seek, stop, here }

/// Takes back every command [endpointId] refused, for a session that starts
/// there or leaves it.
void settleRemote(ShellMessenger messenger, String endpointId) =>
    messenger.withdrawAllOf(endpointId, on: const [ShellChannel.remote]);

/// Runs [work], [verb] on [endpointId], called [name], saying why it did
/// nothing when it fails. True when it succeeded, which takes back what was
/// said of the same verb there, from whichever surface.
Future<bool> sayRefusedCommand(
  ShellMessenger messenger,
  AppLocalizations l10n,
  String endpointId,
  String name,
  RemoteVerb verb,
  Future<void> work,
) async {
  final subject = '${verb.name}:$endpointId';
  try {
    await work;
    messenger.withdraw(ShellChannel.remote, subject);
    // Its session ended, and what was asked of it with it.
    if (verb == RemoteVerb.stop || verb == RemoteVerb.here) {
      settleRemote(messenger, endpointId);
    }
    return true;
  } on WaxDeckApiException catch (e) {
    messenger.problem(
      explainRefusal(l10n, e),
      about: NotificationKind.playback,
      location: WaxRoute.remote,
      channel: ShellChannel.remote,
      subject: subject,
      name: name,
      nameOnBar: true,
    );
    return false;
  }
}
