import 'package:waxdeck_api/waxdeck_api.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../shell/asked_from.dart';
import '../shell/shell_messages.dart';

/// Says [refusal] of an edit that was not saved for [error]. One of a value
/// just typed stands beside Save alone, through [inline]. Any other is kept
/// about [subject], by its [name], on [ShellChannel.metadata], beside Save as
/// well while the form is there. [clashes] is for a form whose `conflict` is
/// over a value.
void sayEditRefused(
  AskedFrom asked,
  String refusal,
  WaxDeckApiException error, {
  required String subject,
  required String? name,
  required String? location,
  required void Function(String refusal)? inline,
  bool clashes = false,
}) {
  final typed = refusesInput(error, clashes: clashes);
  if (!typed && asked.stillThere) inline?.call(refusal);
  asked.refused(
    refusal,
    about: NotificationKind.library,
    location: location,
    channel: ShellChannel.metadata,
    subject: subject,
    name: name,
    inline: typed ? inline : null,
  );
}
