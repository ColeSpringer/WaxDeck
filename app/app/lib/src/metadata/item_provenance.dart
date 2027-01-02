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

  /// Who holds [field]'s lock, null while it is not locked. A person's hold
  /// on one spelling outranks a match's on the other.
  LockHolder? lockOf(String field) {
    if (!isLocked(field)) return null;
    final spellings = _spellingsOf(field);
    final holders = [
      for (final row in provenance)
        if (row.locked && spellings.contains(row.field))
          LockHolder(row.lockSource, row.lockProviderName ?? row.lockProvider),
    ];
    return holders.where((holder) => holder.person).firstOrNull ??
        holders.firstOrNull ??
        const LockHolder(null, null);
  }
}

/// Who holds a lock or a pin: an approved match, which an edit passes, or a
/// person, whom it takes Force to pass. A source this build does not know, or
/// none, is a person's, as the server judges it.
class LockHolder {
  const LockHolder(this._source, this.service);

  final String? _source;

  /// The service a match came from, where the server names it.
  final String? service;

  bool get person => _source != 'enrichment';
}

extension EntityFieldLock on EntityCuratedField {
  /// Who holds the field's lock, null while it is not locked.
  LockHolder? get lock =>
      locked ? LockHolder(lockSource, lockProviderName ?? lockProvider) : null;
}

extension ArtPin on ArtRoleInfo {
  /// Who holds the pin that keeps the slot, null while none does.
  LockHolder? get pin =>
      locked ? LockHolder(lockSource, lockProviderName ?? lockProvider) : null;
}

/// The row that answers for [stored], the sort name an album is filed by:
/// none where [row] records a clearing, which stays beside the name derived
/// since.
EntityCuratedField? curatedSource(EntityCuratedField? row, String stored) =>
    (row?.value ?? '').isEmpty && stored.isNotEmpty ? null : row;
