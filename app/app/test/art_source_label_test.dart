import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/artwork/art_source_label.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_es.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

ItemMetadata _holding(
  String pid,
  String value, {
  FieldProvenance? row,
  MediaType mediaType = MediaType.music,
}) => ItemMetadata(
  pid: pid,
  mediaType: mediaType,
  fields: {'genre': value},
  provenance: [?row],
);

FieldProvenance _row(String source, {String? provider, String? name}) =>
    FieldProvenance(
      field: 'genre',
      source: source,
      provider: provider,
      providerName: name,
      locked: true,
    );

void main() {
  final l10n = AppLocalizationsEn();

  group('sharedFieldSourceName', () {
    test('a value every item had set by hand reads as a hand edit', () {
      expect(
        sharedFieldSourceName(l10n, [
          _holding('tr-1', 'Jazz', row: _row('user')),
          _holding('tr-2', 'Jazz', row: _row('user')),
        ], 'genre'),
        'a hand edit',
      );
    });

    test('a value every item took from its file reads as the tags', () {
      expect(
        sharedFieldSourceName(l10n, [
          _holding('tr-1', 'Jazz'),
          _holding('tr-2', 'Jazz'),
        ], 'genre'),
        'the file\'s tags',
      );
    });

    test('episodes with no row read as the feed', () {
      expect(
        sharedFieldSourceName(l10n, [
          _holding('ep-1', 'News', mediaType: MediaType.podcast),
          _holding('ep-2', 'News', mediaType: MediaType.podcast),
        ], 'genre'),
        'the feed',
      );
    });

    test('one provider for every item is named', () {
      expect(
        sharedFieldSourceName(l10n, [
          _holding(
            'tr-1',
            'Jazz',
            row: _row(
              'enrichment',
              provider: 'musicbrainz',
              name: 'MusicBrainz',
            ),
          ),
          _holding(
            'tr-2',
            'Jazz',
            row: _row(
              'enrichment',
              provider: 'musicbrainz',
              name: 'MusicBrainz',
            ),
          ),
        ], 'genre'),
        'MusicBrainz',
      );
    });

    test('a value written through its credit is named by the credit', () {
      ItemMetadata approved(String pid) => ItemMetadata(
        pid: pid,
        mediaType: MediaType.music,
        fields: const {'artist': 'Ann Rivers & Bo Lane'},
        provenance: const [
          FieldProvenance(
            field: 'credit.artist',
            source: 'enrichment',
            provider: 'musicbrainz',
            providerName: 'MusicBrainz',
            locked: true,
          ),
        ],
      );
      expect(
        sharedFieldSourceName(l10n, [
          approved('tr-1'),
          approved('tr-2'),
        ], 'artist'),
        'MusicBrainz',
      );
    });

    test('a lock taken on the field since does not hide the credit', () {
      ItemMetadata relocked(String pid) => ItemMetadata(
        pid: pid,
        mediaType: MediaType.music,
        fields: const {'artist': 'Ann Rivers & Bo Lane'},
        provenance: const [
          // What the lock writes: a row of its own, naming the file.
          FieldProvenance(field: 'artist', source: 'tag', locked: true),
          FieldProvenance(
            field: 'credit.artist',
            source: 'enrichment',
            provider: 'musicbrainz',
            providerName: 'MusicBrainz',
            locked: false,
          ),
        ],
      );
      expect(
        sharedFieldSourceName(l10n, [relocked('tr-1')], 'artist'),
        'MusicBrainz',
      );
    });

    test('sources that differ credit no one', () {
      expect(
        sharedFieldSourceName(l10n, [
          _holding('tr-1', 'Jazz', row: _row('user')),
          _holding('tr-2', 'Jazz'),
        ], 'genre'),
        isNull,
      );
      expect(
        sharedFieldSourceName(l10n, [
          _holding(
            'tr-1',
            'Jazz',
            row: _row(
              'enrichment',
              provider: 'musicbrainz',
              name: 'MusicBrainz',
            ),
          ),
          _holding(
            'tr-2',
            'Jazz',
            row: _row('enrichment', provider: 'discogs', name: 'Discogs'),
          ),
        ], 'genre'),
        isNull,
      );
    });

    test('an empty shared value with no row has nothing to credit', () {
      expect(
        sharedFieldSourceName(l10n, [
          _holding('tr-1', ''),
          _holding('tr-2', ''),
        ], 'genre'),
        isNull,
      );
    });
  });

  group('a picture', () {
    final es = AppLocalizationsEs();

    /// Every source the server's gate for a picture accepts, by whether it
    /// names a provider.
    const sources = {
      'tag': false,
      'sidecar': false,
      'feed': false,
      'user': false,
      'generated': false,
      'enrichment': true,
      'acquisition': true,
    };

    ArtSource art(
      String source, {
      String? provider,
      String? name,
      bool derived = false,
    }) => ArtSource(
      source: source,
      provider: provider,
      providerName: name,
      derived: derived,
    );

    test('every known source, own and borrowed, says it is art', () {
      for (final MapEntry(key: source, value: provided) in sources.entries) {
        for (final derived in [false, true]) {
          for (final provider in [null, if (provided) 'deezer']) {
            final from = art(source, provider: provider, derived: derived);
            final reason = '$source, $provider, derived: $derived';
            expect(
              artSourceLabelWithBorrow(l10n, from),
              startsWith('Art '),
              reason: reason,
            );
            expect(
              artSourceLabelWithBorrow(es, from),
              startsWith('Ilustración '),
              reason: reason,
            );
          }
        }
      }
    });

    test('a provider this build has never heard of reads by the name the '
        'server sent', () {
      for (final source in ['enrichment', 'acquisition']) {
        final from = art(source, provider: 'attic', name: 'The Attic Scans');
        expect(artSourceLabel(l10n, from), 'Art from The Attic Scans');
        expect(artSourceLabel(es, from), 'Ilustración de The Attic Scans');
        final borrowed = art(
          source,
          provider: 'attic',
          name: 'The Attic Scans',
          derived: true,
        );
        expect(
          artSourceLabelWithBorrow(l10n, borrowed),
          'Art from The Attic Scans, for a track',
        );
        expect(
          artSourceLabelWithBorrow(es, borrowed),
          'Ilustración de The Attic Scans, para una pista',
        );
      }
    });

    test('a slot names its provider as the picture itself does', () {
      expect(
        artRoleSourceLabel(
          l10n,
          const ArtRoleInfo(
            role: 'back',
            source: 'enrichment',
            provider: 'attic',
            providerName: 'The Attic Scans',
          ),
        ),
        'Art from The Attic Scans',
      );
    });

    test('with no name sent it falls back to the id', () {
      expect(
        artSourceLabel(l10n, art('acquisition', provider: 'vimeo')),
        'Art from vimeo',
      );
    });

    test('with no provider a download says only that', () {
      expect(artSourceLabel(l10n, art('acquisition')), 'Art from a download');
      expect(
        artSourceLabelWithBorrow(l10n, art('acquisition', derived: true)),
        'Art from a download, for a track',
      );
    });

    test('a source this build does not know draws nothing', () {
      expect(artSourceLabel(l10n, art('telepathy')), isNull);
    });
  });

  group('fieldSourceName', () {
    String? chip(
      String? source, {
      String? name,
      bool hasValue = true,
      bool fromFeed = false,
    }) => fieldSourceName(
      l10n,
      source: source,
      providerName: name,
      hasValue: hasValue,
      fromFeed: fromFeed,
    );

    test('no row on a field with a value is the scan\'s own', () {
      expect(chip(null), 'the file\'s tags');
    });

    test('no row on an empty field has nothing to attribute', () {
      expect(chip(null, hasValue: false), isNull);
    });

    test('an episode with no row reads as the feed', () {
      expect(chip(null, fromFeed: true), 'the feed');
    });

    test('a row names its producer, and the provider wins over the source', () {
      expect(chip('user'), 'a hand edit');
      expect(chip('enrichment', name: 'MusicBrainz'), 'MusicBrainz');
      expect(chip('enrichment'), 'an unnamed provider');
    });

    test('a row stands even when the field holds no value', () {
      expect(chip('user', hasValue: false), 'a hand edit');
    });
  });

  test('lyrics have a sentence of their own for every source', () {
    final es = AppLocalizationsEs();
    for (final (row, inEnglish, inSpanish) in [
      (
        _row('enrichment', provider: 'lrclib', name: 'LRCLIB'),
        'Lyrics from LRCLIB',
        'Letra de LRCLIB',
      ),
      (_row('tag'), 'Lyrics from the file', 'Letra del archivo'),
      (_row('sidecar'), 'Lyrics from an .lrc file', 'Letra de un archivo .lrc'),
      (_row('user'), 'Lyrics set by hand', 'Letra puesta a mano'),
    ]) {
      expect(lyricsSourceLabel(l10n, row), inEnglish);
      expect(lyricsSourceLabel(es, row), inSpanish);
    }
  });
}
