import 'package:waxdeck_api/waxdeck_api.dart';

import '../l10n/l10n.dart';

/// What a notification event is called, and what it is about.
///
/// The token is the boundary, the way the code is for errors and the rule
/// name is for health. The catalogue the server sends carries a
/// description in English and no title at all, which is why the rows drew
/// the raw wire token - `join-requested` - as their heading. An event
/// this client knows gets a title of its own; one it does not falls back
/// to the server's own words.
String notifyEventTitle(AppLocalizations l10n, NotifyEvent event) =>
    _title(l10n, event.name) ?? event.name;

/// The line under an event's switch: the events whose title leaves
/// something out draw one ([_help] marks them), a known event the title
/// says plainly draws none, and one this client does not know falls back
/// to the server's own words.
String? notifyEventHelp(AppLocalizations l10n, NotifyEvent event) =>
    _help(l10n, event.name)?.checklistLine ??
    (_title(l10n, event.name) == null ? event.description : null);

/// The same table by wire token, for a surface holding an event name
/// without the catalogue row it came from: an inbox row carries the
/// token and the server's own wording, and nothing else.
String notifyTokenTitle(AppLocalizations l10n, String token, String fallback) =>
    _title(l10n, token) ?? fallback;

/// The heading of an inbox row: its event's title, worded for how many
/// occurrences it folds and for a queue that has been answered. A count of
/// one reads as the singular, and an event that does not fold, or one this
/// build does not know, reads as [notifyTokenTitle] does.
String notifyRowTitle(
  AppLocalizations l10n,
  String token,
  String fallback, {
  int count = 1,
  bool resolved = false,
}) => switch (token) {
  'review-ready' =>
    resolved
        ? l10n.notifReviewReadyResolvedTitle
        : l10n.notifReviewReadyRowTitle(count),
  'join-requested' =>
    resolved
        ? l10n.notifJoinRequestedResolvedTitle
        : l10n.notifJoinRequestedRowTitle(count),
  'import-completed' => l10n.notifImportCompletedRowTitle(count),
  'cover-not-found' => l10n.notifCoverNotFoundRowTitle(count),
  'backup-completed' => l10n.notifBackupCompletedRowTitle(count),
  'playlist-synced' => l10n.notifPlaylistSyncedRowTitle(count),
  'episode-arrived' => l10n.notifEpisodeArrivedRowTitle(count),
  _ => notifyTokenTitle(l10n, token, fallback),
};

String notifyTokenHelp(AppLocalizations l10n, String token, String fallback) =>
    _help(l10n, token)?.text ?? fallback;

String? _title(AppLocalizations l, String token) => switch (token) {
  'backup-completed' => l.notifBackupCompletedTitle,
  'backup-failed' => l.notifBackupFailedTitle,
  'catalog-reset' => l.notifCatalogResetTitle,
  'cover-not-found' => l.notifCoverNotFoundTitle,
  'download-incomplete' => l.notifDownloadIncompleteTitle,
  'episode-arrived' => l.notifEpisodeArrivedTitle,
  'episode-downloaded' => l.notifEpisodeDownloadedTitle,
  'feed-disabled' => l.notifFeedDisabledTitle,
  'gpodder-device-removed' => l.notifGpodderDeviceRemovedTitle,
  'health-fix-finished' => l.notifHealthFixFinishedTitle,
  'import-completed' => l.notifImportCompletedTitle,
  'invite-used' => l.notifInviteUsedTitle,
  'job-failed' => l.notifJobFailedTitle,
  'job-finished' => l.notifJobFinishedTitle,
  'join-requested' => l.notifJoinRequestedTitle,
  'playlist-synced' => l.notifPlaylistSyncedTitle,
  'review-ready' => l.notifReviewReadyTitle,
  'subscription-failed' => l.notifSubscriptionFailedTitle,
  'tool-task-failed' => l.notifToolTaskFailedTitle,
  _ => null,
};

_Help? _help(AppLocalizations l, String token) => switch (token) {
  'backup-completed' => _Help(l.notifBackupCompletedHelp, drawn: false),
  'backup-failed' => _Help(l.notifBackupFailedHelp, drawn: false),
  'catalog-reset' => _Help(l.notifCatalogResetHelp, drawn: true),
  'cover-not-found' => _Help(l.notifCoverNotFoundHelp, drawn: true),
  'download-incomplete' => _Help(l.notifDownloadIncompleteHelp, drawn: false),
  'episode-arrived' => _Help(l.notifEpisodeArrivedHelp, drawn: false),
  'episode-downloaded' => _Help(l.notifEpisodeDownloadedHelp, drawn: false),
  'feed-disabled' => _Help(l.notifFeedDisabledHelp, drawn: false),
  'gpodder-device-removed' => _Help(
    l.notifGpodderDeviceRemovedHelp,
    drawn: true,
  ),
  'health-fix-finished' => _Help(l.notifHealthFixFinishedHelp, drawn: false),
  'import-completed' => _Help(l.notifImportCompletedHelp, drawn: true),
  'invite-used' => _Help(l.notifInviteUsedHelp, drawn: false),
  'job-failed' => _Help(l.notifJobFailedHelp, drawn: false),
  'job-finished' => _Help(l.notifJobFinishedHelp, drawn: true),
  'join-requested' => _Help(l.notifJoinRequestedHelp, drawn: false),
  'playlist-synced' => _Help(l.notifPlaylistSyncedHelp, drawn: true),
  'review-ready' => _Help(l.notifReviewReadyHelp, drawn: false),
  'subscription-failed' => _Help(l.notifSubscriptionFailedHelp, drawn: true),
  'tool-task-failed' => _Help(l.notifToolTaskFailedHelp, drawn: true),
  _ => null,
};

/// An event's sentence, and whether the checklist draws it under the
/// switch. The inbox uses the sentence either way, as the body of a row
/// the server sent none for.
class _Help {
  const _Help(this.text, {required this.drawn});

  final String text;
  final bool drawn;

  String? get checklistLine => drawn ? text : null;
}
