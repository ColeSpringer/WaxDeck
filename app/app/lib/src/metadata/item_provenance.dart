import 'package:waxdeck_api/waxdeck_api.dart';

/// The fields that are also a credit role. The catalog keeps one value and
/// one row for the two, under whichever was written last.
const _alsoCredits = {'artist', 'composer', 'author', 'narrator'};

List<String> _spellingsOf(String field) {
  const prefix = 'credit.';
  final role = field.startsWith(prefix)
      ? field.substring(prefix.length)
      : field;
  if (!_alsoCredits.contains(role)) return [field];
  return [field, field == role ? '$prefix$role' : role];
}

extension ItemProvenance on ItemMetadata {
  /// The row saying who set [field], its own before its credit's. A lock
  /// taken on one spelling writes a row that names the file whoever set the
  /// value, so the other's comes before such a row.
  FieldProvenance? provenanceOf(String field) {
    final rows = [
      for (final spelling in _spellingsOf(field))
        ?provenance.where((row) => row.field == spelling).firstOrNull,
    ];
    return rows.where((row) => row.source != 'tag').firstOrNull ??
        rows.firstOrNull;
  }

  /// Whether [field] is locked. A lock on either spelling holds both, and
  /// unlocking one clears both.
  bool isLocked(String field) => _spellingsOf(field).any(lockedFields.contains);
}

/// The row that answers for [stored], what an entity's field holds: none
/// where [row] records a clearing and the files or a provider have filled the
/// field since, which leaves the row as it was.
EntityCuratedField? curatedSource(EntityCuratedField? row, String stored) =>
    (row?.value ?? '').isEmpty && stored.isNotEmpty ? null : row;
