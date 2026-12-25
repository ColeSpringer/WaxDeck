import 'package:waxdeck_api/waxdeck_api.dart';

import '../l10n/l10n.dart';

/// What the backups screen and its dialogs read off a part and a library.
extension BackupPartReading on BackupPart {
  bool get isDatabases => kind == 'databases';

  bool get isAudio => kind == 'audio';

  /// Whether the files are the podcast downloads, whatever the server that
  /// archived them calls those.
  bool get isPodcasts => media == podcastMedia;

  /// Whether there is an archive to download, restore or delete: this
  /// backup wrote it, or points at an earlier one's.
  bool get held => state == 'done' || state == 'unchanged';

  /// Whether the backup lacks something of this part. A library that holds
  /// nothing was passed over, and lacks nothing. An archive that made room
  /// for a newer one is no lack either: one copy is what is kept by default.
  bool get lacking => !held && state != 'removed' && reason != 'no-files';

  /// Whether it is short of something it was to hold: it lacks the part
  /// altogether, or its archive cannot be read, or lacks files the server
  /// could not read or many an older archive still has. What an archive
  /// lacked goes with it.
  bool get short =>
      lacking || held && (damaged || unreadFiles > 0 || reason == 'shrunk');
}

/// What the backups screen and the dashboard read off a whole backup.
extension BackupReading on Backup {
  /// Whether it is short of something, and so never reads as a good one:
  /// it failed or was cut short, or a part of it is. A part a running
  /// backup has not reached is not.
  bool get short =>
      state == 'failed' ||
      parts.any(
        (p) => p.short && !(state == 'running' && p.state == 'pending'),
      );
}

/// The media the server names the podcast downloads with.
const podcastMedia = 'podcast';

/// The library a part is of, as this app says it.
String backupPartTitle(AppLocalizations l10n, BackupPart part) =>
    part.isPodcasts ? l10n.adminBackupPodcastDownloads : part.library ?? '';

/// A library's name as this app says it: the podcast downloads by what they
/// are, any other by its own. A name no library here has stays as it came.
String backupLibraryTitle(
  AppLocalizations l10n,
  BackupComponents? components,
  String name,
) {
  final podcast =
      components?.libraries.any(
        (l) => l.name == name && l.media == podcastMedia,
      ) ??
      false;
  return podcast ? l10n.adminBackupPodcastDownloads : name;
}

/// What to say after the files a part could not be read, where an older
/// archive holds some of them and is kept; null otherwise. A part that
/// lacks files says so of the older archive itself.
String? backupKeptForUnread(AppLocalizations l10n, BackupPart part) {
  final older = part.olderAt;
  if (!part.olderKept || part.reason == 'shrunk' || older == null) return null;
  final date = l10n.formatDate(older);
  final several = severalOlderArchives(part);
  return several == null
      ? l10n.adminBackupUnreadKept(date)
      : l10n.adminBackupUnreadKeptSeveral(
          several.archives,
          l10n.formatBytes(several.bytes),
          date,
        );
}

/// How many older archives are kept for [part] and their size together,
/// where there is more than one; null otherwise.
({int archives, int bytes})? severalOlderArchives(BackupPart part) {
  final archives = part.olderArchives;
  final bytes = part.olderBytes;
  return archives != null && archives > 1 && bytes != null
      ? (archives: archives, bytes: bytes)
      : null;
}

/// What one archive of a backup lacks, a line each, as the dialogs that
/// restore from it say it.
List<String> backupPartLacks(AppLocalizations l10n, BackupPart part) {
  final name = backupPartTitle(l10n, part);
  final lost = part.lostFiles;
  final older = part.olderAt;
  return [
    if (part.unreadFiles > 0) l10n.adminRestoreUnread(part.unreadFiles, name),
    if (part.unreadFiles > 0)
      if (backupKeptForUnread(l10n, part) case final kept?)
        l10n.sentences([
          kept,
          l10n.adminRestoreFromOlderToo(part.olderArchives ?? 1),
        ]),
    if (part.reason == 'shrunk' && lost != null && older != null)
      if (!part.olderKept)
        l10n.adminRestoreLacks(name, lost, l10n.formatDate(older))
      else if (severalOlderArchives(part) case final several?)
        l10n.adminRestoreLacksSeveral(name, lost, several.archives)
      else
        l10n.adminRestoreLacksKept(name, lost, l10n.formatDate(older)),
  ];
}
