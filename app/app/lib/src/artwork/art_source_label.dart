import 'package:waxdeck_api/waxdeck_api.dart';

import '../l10n/l10n.dart';
import '../metadata/item_provenance.dart';

/// A provider's name as the server words it, or its id where the server
/// sent no name. Null when neither says anything.
String? _named(String? providerName, String? provider) => [
  providerName,
  provider,
].where((name) => name != null && name.isNotEmpty).firstOrNull;

/// How a picture's provenance reads under it.
///
/// One line, naming the producer - or the provider where a third party
/// supplied it, which is the case the mark exists for. An unrecognized
/// source draws nothing: the vocabulary is open, and inventing a
/// sentence for a word this build does not know would be worse than
/// saying nothing.
///
/// There is no `organize` case and there should not be: the organizer
/// moves files and never produces a picture, which is why the server's
/// own gate for an art attachment excludes it. Every other value the
/// gate accepts is here.
String? artSourceLabel(AppLocalizations l10n, ArtSource? source) {
  if (source == null) return null;
  final provider = _named(source.providerName, source.provider);
  return switch (source.source) {
    'tag' => l10n.artSourceTag,
    'sidecar' => l10n.artSourceSidecar,
    'feed' => l10n.artSourceFeed,
    'user' => l10n.artSourceUser,
    'generated' => l10n.artSourceGenerated,
    'enrichment' ||
    'acquisition' when provider != null => l10n.artSourceProvider(provider),
    'enrichment' => l10n.artSourceProviderUnnamed,
    'acquisition' => l10n.artSourceAcquisitionUnnamed,
    _ => null,
  };
}

/// The label in its borrowed form, for the cover an entity shows
/// without holding: a release with no durable cover of its own answers
/// with a member track's. One sentence naming both facts - where the
/// picture came from and that a track supplied it. Which track stays
/// unsaid: the wire carries no reference to it, only the mark.
String? artSourceLabelWithBorrow(AppLocalizations l10n, ArtSource? source) {
  if (source == null) return null;
  if (!source.derived) return artSourceLabel(l10n, source);
  final provider = _named(source.providerName, source.provider);
  return switch (source.source) {
    'tag' => l10n.artSourceBorrowedTag,
    'sidecar' => l10n.artSourceBorrowedSidecar,
    'user' => l10n.artSourceBorrowedUser,
    'enrichment' || 'acquisition' when provider != null =>
      l10n.artSourceBorrowedProvider(provider),
    'enrichment' => l10n.artSourceBorrowedProviderUnnamed,
    'acquisition' => l10n.artSourceBorrowedAcquisitionUnnamed,
    // A source with no borrowed form - or one this build does not
    // know - keeps its own sentence rather than inventing one.
    _ => artSourceLabel(l10n, source),
  };
}

/// A source token as it reads on a field's chip, which is a short noun
/// rather than the sentence the mark under a cover draws. An
/// unrecognized one falls through as itself: the vocabulary is open.
String _sourceNoun(AppLocalizations l10n, String source) => switch (source) {
  'tag' => l10n.metadataSourceTag,
  'sidecar' => l10n.metadataSourceSidecar,
  'user' => l10n.metadataSourceUser,
  'organize' => l10n.metadataSourceOrganize,
  'normalize' => l10n.metadataSourceNormalize,
  'enrichment' => l10n.metadataSourceEnrichment,
  'feed' => l10n.metadataSourceFeed,
  _ => source,
};

/// The chip beside a scalar field or a credit: who set its value, or null
/// when there is no value to attribute. [providerName] is the row's own,
/// or its `provider` where the server sent no name, and required so that
/// no caller leaves a provider unnamed. No row on a field with a value is
/// the scan's own, which reads as the file; [fromFeed] names the feed
/// instead, for an episode. A row that names the file on a field with no
/// value is only a lock, which writes one.
String? fieldSourceName(
  AppLocalizations l10n, {
  required String? source,
  required String? providerName,
  required bool hasValue,
  bool fromFeed = false,
}) {
  if (!hasValue && (source == null || source == 'tag')) return null;
  if (source == null) return _sourceNoun(l10n, fromFeed ? 'feed' : 'tag');
  return _named(providerName, null) ?? _sourceNoun(l10n, source);
}

/// The chip beside a field a whole selection holds one value in: whose it
/// is, worded as each item's own chip words it ([fieldSourceName]), when
/// every item names the same source (and provider) for [field], and null
/// when they differ, since no one set it for all of them.
String? sharedFieldSourceName(
  AppLocalizations l10n,
  List<ItemMetadata> items,
  String field,
) {
  String? shared;
  for (final (at, item) in items.indexed) {
    final row = item.provenanceOf(field);
    final name = fieldSourceName(
      l10n,
      source: row?.source,
      providerName: row?.providerName ?? row?.provider,
      hasValue: (item.fields[field] ?? '').isNotEmpty,
      fromFeed: item.mediaType == MediaType.podcast,
    );
    if (at == 0) {
      shared = name;
    } else if (name != shared) {
      return null;
    }
  }
  return shared;
}

/// The same for one artwork slot the entity holds itself, which carries
/// its own attribution rather than a resolve's.
String? artRoleSourceLabel(AppLocalizations l10n, ArtRoleInfo role) =>
    artSourceLabel(
      l10n,
      role.source == null
          ? null
          : ArtSource(
              source: role.source!,
              provider: role.provider,
              providerName: role.providerName,
            ),
    );

/// Where an item's lyrics came from, as a sentence of its own, or null
/// for a source this build does not know.
///
/// Callers must satisfy themselves that the item holds lyrics first. A
/// row can exist with nothing behind it - that is what locking the field
/// to stop a scan filling it looks like - and the source on such a row
/// was invented by whichever writer took the lock.
String? lyricsSourceLabel(AppLocalizations l10n, FieldProvenance row) =>
    switch (row.source) {
      'tag' => l10n.metadataLyricsFromFile,
      'sidecar' => l10n.metadataLyricsFromLrc,
      'user' => l10n.metadataLyricsByHand,
      'enrichment' => l10n.metadataLyricsFrom(
        _named(row.providerName, row.provider) ?? l10n.metadataSourceEnrichment,
      ),
      _ => null,
    };
