import 'package:waxdeck_api/waxdeck_api.dart';

import '../l10n/l10n.dart';
import '../music/album_detail.dart';
import '../notifications/notifications_controller.dart';
import '../shell/asked_from.dart';
import '../shell/shell_messages.dart';
import 'metadata_form.dart';

/// The file [failure] is of and why it kept its old tags.
String writeBackLine(AppLocalizations l10n, WriteBackFailure failure) {
  final file = failure.path ?? failure.filePid;
  return switch (failure.key) {
    final key? => l10n.metadataWriteBackKeyFailure(file, key, failure.reason),
    null => l10n.metadataWriteBackFailure(file, failure.reason),
  };
}

/// What the files of [pid] lack once a write of [part] did not reach them,
/// a subject on [ShellChannel.tagsOwed]: a field, a credit's role, the cover.
String tagsOwedOf(String pid, String part) => '$part:$pid';

/// [tagsOwedOf] each of [parts].
List<String> tagsOwedOfAll(String pid, Iterable<String> parts) => [
  for (final part in parts) tagsOwedOf(pid, part),
];

/// The parts of an album's [edits] its files take: its media goes to none.
Iterable<String> albumPartsInFiles(Iterable<String> edits) =>
    edits.where((part) => part != AlbumIdentityField.media.wire);

/// Takes off what the files of [pid] owe, a merge having taken it: what they
/// lack from then on is the survivor's.
void settleMerged(AskedFrom asked, String pid) =>
    asked.settledAllOf(pid, on: const [ShellChannel.tagsOwed]);

/// The lyrics' part, written to a file beside the audio.
const _lyrics = 'lyrics';

/// The parts of [changes] a write-back puts in the files. The chapters go to
/// no file.
List<String> writtenParts(MetadataChanges changes) => [
  ...changes.fields.keys,
  for (final role in changes.credits.keys) 'credit.$role',
  if (changes.lyrics != null || changes.clearLyrics) _lyrics,
  for (final key in changes.tagSets.keys) 'tag.$key',
  for (final key in changes.tagRemoves) 'tag.$key',
  if (changes.unofficial != null) 'unofficial',
];

/// What [part] of a record is called.
String partLabel(AppLocalizations l10n, String part) => switch (part) {
  _lyrics => l10n.metadataLyricsTitle,
  'unofficial' => l10n.metadataUnofficialTitle,
  'origin' => l10n.metadataOriginEditTitle,
  'credits' => l10n.metadataCreditsTitle,
  'name' => l10n.musicFieldArtistName,
  'sort' => l10n.musicFieldSort,
  _ when part.startsWith('credit.') => metadataRoleLabel(
    l10n,
    part.substring('credit.'.length),
  ),
  _ when part.startsWith('tag.') => part.substring('tag.'.length),
  _ =>
    AlbumIdentityField.values
            .where((field) => field.wire == part)
            .firstOrNull
            ?.labelOf(l10n) ??
        metadataFieldLabel(l10n, part),
};

/// The line of each of [parts], a [tagsOwedOf] each: what [titleOf] calls the
/// record, and the part. None for a record it has no title of.
Map<String, String> tagsOwedNames(
  AppLocalizations l10n,
  Iterable<String> parts,
  String? Function(String pid) titleOf,
) => {
  for (final subject in parts)
    if (subject.lastIndexOf(':') case final at)
      if (titleOf(subject.substring(at + 1)) case final title?)
        subject: l10n.bellNameOf(
          title,
          partLabel(l10n, subject.substring(0, at)),
        ),
};

/// Keeps that [subject] was saved but files of it kept their old tags, each
/// of [failures] named under the sentence: [text], or the plain one. A save
/// that writes the same part settles it on [ShellChannel.tagsOwed]. [names]
/// are the subjects' lines.
void sayTagsOwed(
  AskedFrom asked,
  AppLocalizations l10n, {
  required String subject,
  required List<WriteBackFailure> failures,
  required String? location,
  List<String> alsoSubjects = const <String>[],
  Map<String, String> names = const <String, String>{},
  NotificationKind about = NotificationKind.library,
  String? text,
}) => asked.failed(
  text ?? l10n.metadataWriteBackWarning,
  about: about,
  location: location,
  channel: ShellChannel.tagsOwed,
  subject: subject,
  alsoSubjects: alsoSubjects,
  names: names,
  details: [for (final failure in failures) writeBackLine(l10n, failure)],
);

/// Tells how a write-back of [parts], a [tagsOwedOf] each, went: keeps
/// [failures] as [sayTagsOwed] does and answers true, or settles the parts
/// and answers false, as it does with no parts. [titleOf] names a record by
/// its pid.
bool sayWriteBack(
  AskedFrom asked,
  AppLocalizations l10n, {
  required List<String> parts,
  required List<WriteBackFailure> failures,
  required String? Function(String pid) titleOf,
  required String? location,
}) {
  if (failures.isEmpty || parts.isEmpty) {
    asked.settledAll(ShellChannel.tagsOwed, parts);
    return false;
  }
  sayTagsOwed(
    asked,
    l10n,
    subject: parts.first,
    alsoSubjects: parts.skip(1).toList(),
    names: tagsOwedNames(l10n, parts, titleOf),
    failures: failures,
    location: location,
  );
  return true;
}

/// [sayWriteBack] of what was written of several [tracks], each track's
/// [fields]: the answer names the
/// files, not whose they are, so which track a file is of is known only
/// where every one failed. Else the files are named alone, and no track that
/// took it. [titles] are the tracks' own, by pid.
void sayTracksWriteBack(
  AskedFrom asked,
  AppLocalizations l10n, {
  required List<String> tracks,
  required Iterable<String> Function(String pid) fields,
  required List<WriteBackFailure> failures,
  required Map<String, String?> titles,
  required String? location,
}) {
  final files = {for (final failure in failures) failure.filePid};
  sayWriteBack(
    asked,
    l10n,
    parts: [for (final pid in tracks) ...tagsOwedOfAll(pid, fields(pid))],
    failures: failures,
    titleOf: (pid) => files.length < tracks.length ? null : titles[pid],
    location: location,
  );
}

/// The parts the warnings of a save of [changes] are about. The answer does
/// not say which part each is of: the lyrics' and the credits' where any were
/// sent, else a field's.
List<String> _warnedOf(MetadataChanges changes) {
  final own = [
    for (final role in changes.credits.keys) 'credit.$role',
    if (changes.lyrics != null || changes.clearLyrics) _lyrics,
  ];
  return own.isEmpty ? writtenParts(changes) : own;
}

/// Keeps the server's [warnings] of a save of [changes] that landed, until
/// what they are of is saved again: the line of the lyrics that had no time.
/// [whole] says that all of it was saved, [title] what the record is called.
void sayEditWarnings(
  AskedFrom asked,
  AppLocalizations l10n, {
  required String pid,
  required String? title,
  required MetadataChanges changes,
  required List<String> warnings,
  required bool whole,
  required String? location,
}) {
  final lines = <String, String?>{
    for (final part in _warnedOf(changes))
      'warned.$part:$pid': title == null
          ? null
          : l10n.bellNameOf(title, partLabel(l10n, part)),
  };
  // One of the chapters alone has no part.
  if (lines.isEmpty) lines['warned:$pid'] = title;
  final subjects = lines.keys;
  if (warnings.isEmpty) {
    if (whole) asked.settledAll(ShellChannel.metadata, subjects);
    return;
  }
  asked.failed(
    warnings.join('\n'),
    about: NotificationKind.library,
    location: location,
    channel: ShellChannel.metadata,
    subject: subjects.first,
    alsoSubjects: subjects.skip(1).toList(),
    names: {for (final MapEntry(:key, :value) in lines.entries) key: ?value},
  );
}
