import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import '../l10n/l10n.dart';
import '../providers.dart';

/// One album entity's identity, for the album header and the editor.
///
/// Auto-disposed and per-pid, like [itemDetailProvider] beside it: the
/// header is the only screen that reads it and holding every album a
/// listener passed through would be a cache nothing invalidates.
final albumDetailProvider = FutureProvider.autoDispose
    .family<AlbumDetail, String>(
      (ref, pid) => ref.watch(repositoryProvider).getAlbum(pid),
      retry: retryUnlessRefused,
    );

/// The curated overrides on one album entity, keyed by field name, and how
/// many of its tracks have a file without the names they hold.
typedef AlbumCuration = ({
  Map<String, EntityCuratedField> fields,
  int namesOwed,
});

/// One album's [AlbumCuration].
///
/// Read beside the album itself rather than folded into it: curation is
/// the editor's business (which fields a user set, which are locked) and
/// the header has no use for it.
final albumCurationProvider = FutureProvider.autoDispose
    .family<AlbumCuration, String>((ref, pid) async {
      final curation = await ref
          .watch(repositoryProvider)
          .getEntityCuration('album', pid);
      return (
        fields: {for (final row in curation.curated) row.field: row},
        namesOwed: curation.namesOwed ?? 0,
      );
    }, retry: retryUnlessRefused);

/// What the release-group type [type] is called: one this client does not
/// know as it came, none as not set.
String releaseGroupTypeLabel(AppLocalizations l10n, String type) =>
    switch (type) {
      '' => l10n.musicReleaseGroupTypeUnset,
      'album' => l10n.musicReleaseGroupTypeAlbum,
      'ep' => l10n.musicReleaseGroupTypeEp,
      'single' => l10n.musicReleaseGroupTypeSingle,
      'compilation' => l10n.musicReleaseGroupTypeCompilation,
      'audiobook' => l10n.musicReleaseGroupTypeAudiobook,
      _ => type,
    };

/// The five edition columns, in the order the editor and the header both
/// present them. One enumeration, because a field drawn on the header
/// and missing from the editor is a value nobody can correct.
enum AlbumIdentityField {
  barcode('barcode'),
  label('label'),
  catalogNumber('catalog_number'),
  media('media'),
  country('country');

  const AlbumIdentityField(this.wire);

  /// The field name the entity-edit endpoint takes.
  final String wire;

  String labelOf(AppLocalizations l10n) => switch (this) {
    AlbumIdentityField.barcode => l10n.musicFieldBarcode,
    AlbumIdentityField.label => l10n.musicFieldLabel,
    AlbumIdentityField.catalogNumber => l10n.musicFieldCatalogNumber,
    AlbumIdentityField.media => l10n.musicFieldMedia,
    AlbumIdentityField.country => l10n.musicFieldCountry,
  };

  /// The format or example the empty field shows, for the fields that
  /// have one.
  String? hintOf(AppLocalizations l10n) => switch (this) {
    AlbumIdentityField.barcode => l10n.musicFieldBarcodeHint,
    AlbumIdentityField.media => l10n.musicFieldMediaHint,
    AlbumIdentityField.country => l10n.musicFieldCountryHint,
    AlbumIdentityField.label || AlbumIdentityField.catalogNumber => null,
  };
}

/// The album's own name and handle, as against its edition.
///
/// Its own enumeration rather than two more [AlbumIdentityField] rows,
/// because the two lists answer to different surfaces: the album header
/// draws the edition columns and would be wrong to draw a sort key or a
/// MusicBrainz id, which are a filing decision and a match rather than
/// facts about the pressing. Both endpoints take them, and the editor
/// is where they belong.
enum AlbumNameField {
  sort('sort'),
  mbid('mbid');

  const AlbumNameField(this.wire);

  /// The field name the entity-edit endpoint takes.
  final String wire;

  String labelOf(AppLocalizations l10n) => switch (this) {
    AlbumNameField.sort => l10n.musicFieldSort,
    AlbumNameField.mbid => l10n.musicFieldMbid,
  };
}

/// This album's stored value for one name field.
String albumNameValue(AlbumDetail album, AlbumNameField field) =>
    switch (field) {
      AlbumNameField.sort => album.sortKey ?? '',
      AlbumNameField.mbid => album.mbid ?? '',
    };

/// This album's stored value for one identity field.
///
/// Displayed verbatim, never re-validated here: a scan stores the tag as
/// written and an edit normalizes, so the two disagree by policy and the
/// screen showing "US & Europe" is showing the truth.
String albumIdentityValue(AlbumDetail album, AlbumIdentityField field) =>
    switch (field) {
      AlbumIdentityField.barcode => album.barcode ?? '',
      AlbumIdentityField.label => album.label ?? '',
      AlbumIdentityField.catalogNumber => album.catalogNumber ?? '',
      AlbumIdentityField.media => album.media ?? '',
      AlbumIdentityField.country => album.country ?? '',
    };
