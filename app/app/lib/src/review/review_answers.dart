import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/artwork_providers.dart';
import '../l10n/l10n.dart';
import '../shell/semantics_ids.dart';
import 'review_controller.dart';

/// What an entry is called, as rows to pick from: each candidate, the
/// suggested name and the tags delivered, in [reviewAnswersOf]'s order,
/// over the switch that marks it an unofficial release. Drawn read-only
/// once the entry is decided, with the answer it took picked, and where
/// every file is a copy, with none and no switch.
class ReviewAnswers extends ConsumerWidget {
  const ReviewAnswers({
    required this.detail,
    required this.candidates,
    required this.medium,
    required this.pick,
    required this.live,
    required this.onPick,
    required this.onUnofficial,
    required this.mark,
    super.key,
  });

  final ReviewEntryDetail detail;

  /// [detail]'s candidates, in the order to draw them.
  final List<ReviewCandidate> candidates;

  /// The medium the entry is to be imported as, which decides the rows.
  final MediaType medium;

  /// The row drawn picked and the switch's value, as [resolveReviewPick]
  /// answers them.
  final ReviewPick pick;

  /// Whether the picked release is read out, having taken another's place by
  /// itself.
  final bool live;

  final ValueChanged<ReviewAnswer> onPick;
  final ValueChanged<bool> onUnofficial;

  /// What stands, taking no room, where each candidate's row starts, by its
  /// release's id, and with null where the first that is none does.
  final Widget Function(String? mbid) mark;

  static const double _picture = 48;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final store = ref.watch(artworkStoreProvider);
    final answers = reviewAnswersOf(detail, medium, candidates: candidates);
    final byId = {for (final c in candidates) c.mbid: c};
    // The entry's own picture: what the item keeps when no release is
    // taken.
    final own = ArtworkImage(
      size: _picture,
      artwork: store.source(detail.artUrl),
      domain: medium == MediaType.audiobook
          ? WaxDomain.audiobooks
          : WaxDomain.music,
    );
    final suggested = detail.suggestedName;
    // Beside a suggested name, which is a track's, the track's own: the
    // entry's title is its album where the file has one.
    final track = suggested == null ? null : detail.tracks.firstOrNull;
    final delivered = track == null
        ? (title: detail.title, artist: detail.artist)
        : (title: track.title, artist: track.artist);

    final rows = <Widget>[];
    var apart = false;
    for (final a in answers) {
      final catalogue = a is ReviewCatalogAnswer;
      if (rows.isNotEmpty) {
        // A wider gap before the first row no catalogue lists.
        rows.add(
          SizedBox(height: !catalogue && !apart ? WaxSpace.s16 : WaxSpace.s8),
        );
      }
      if (!catalogue && !apart) {
        rows.add(mark(null));
        apart = true;
      }
      if (a case ReviewCatalogAnswer(:final mbid)) rows.add(mark(mbid));
      final enabled = reviewAnswerPickable(detail, a, medium);
      rows.add(switch (a) {
        ReviewCatalogAnswer(:final mbid) => _candidateRow(
          context,
          byId[mbid]!,
          art: store.source,
          picked: pick.answer == a,
          enabled: enabled,
        ),
        ReviewSuggestedAnswer() => _row(
          a,
          leading: own,
          semanticsId: SemanticsIds.reviewAnswerSuggested,
          name: _nameLine(l10n, suggested?.title, suggested?.artist),
          spokenName: _spokenName(l10n, suggested?.title, suggested?.artist),
          detail: _searched(detail.identifyOverride)
              ? l10n.reviewAnswerSuggestedFromSearch
              : l10n.reviewAnswerSuggestedFromSource,
          enabled: enabled,
        ),
        ReviewDeliveredAnswer() => _row(
          a,
          leading: own,
          semanticsId: SemanticsIds.reviewAnswerDelivered,
          name: _nameLine(l10n, delivered.title, delivered.artist),
          spokenName: _spokenName(l10n, delivered.title, delivered.artist),
          detail: l10n.reviewAnswerAsDelivered,
          enabled: enabled,
        ),
      });
    }

    final open = detail.status == 'pending' && !reviewAllCopies(detail);
    final group = WaxPickGroup<ReviewAnswer>(
      value: pick.answer,
      onChanged: open ? onPick : null,
      label: l10n.reviewCandidatesTitle,
      semanticsId: SemanticsIds.reviewAnswers,
      children: rows,
    );
    if (!reviewUnofficialShown(detail)) return group;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        group,
        const SizedBox(height: WaxSpace.s4),
        // Its own node: the title and the info mark would else merge into
        // the one around the rows, which then reads as a button.
        Semantics(
          container: true,
          explicitChildNodes: true,
          child: WaxSettingRow(
            title: l10n.reviewUnofficialSwitch,
            // The examples are of music.
            info: medium == MediaType.music
                ? l10n.reviewUnofficialSwitchHelp
                : null,
            control: WaxSwitch(
              label: l10n.reviewUnofficialSwitch,
              value: pick.unofficial,
              semanticsId: SemanticsIds.reviewUnofficialSwitch,
              onChanged: open ? onUnofficial : null,
            ),
          ),
        ),
      ],
    );
  }

  WaxPickRow<ReviewAnswer> _row(
    ReviewAnswer answer, {
    required Widget leading,
    required String semanticsId,
    required String name,
    required String spokenName,
    required String detail,
    required bool enabled,
  }) => WaxPickRow<ReviewAnswer>(
    key: ValueKey<ReviewAnswer>(answer),
    value: answer,
    leading: leading,
    name: name,
    detail: detail,
    semanticLabel: '$spokenName, $detail',
    enabled: enabled,
    semanticsId: semanticsId,
  );

  /// A catalogue release: its cover, its score, what the library has of it,
  /// the edition facts that tell it from the others, its note, and on the
  /// picked one the similarities the score is made of.
  WaxPickRow<ReviewAnswer> _candidateRow(
    BuildContext context,
    ReviewCandidate c, {
    required WaxArtwork? Function(String? artUrl) art,
    required bool picked,
    required bool enabled,
  }) {
    final l10n = context.l10n;
    final percent = context.waxL10n.percentOf(reviewPercent(c.similarityPct));
    final badge = reviewInLibrarySaid(l10n, c.inLibrary);
    final edition = _edition(l10n, c);
    final note = _note(l10n, c);
    final bars = _bars(l10n, c, detail.trackCount);
    final answer = ReviewCatalogAnswer(c.mbid);
    return WaxPickRow<ReviewAnswer>(
      key: ValueKey<ReviewAnswer>(answer),
      value: answer,
      leading: ArtworkImage(size: _picture, artwork: art(c.artUrl)),
      live: picked && live,
      figure: percent,
      name: _nameLine(l10n, c.title, c.artist),
      badge: badge,
      detail: edition,
      note: note,
      footer: bars.isEmpty
          ? null
          : Wrap(
              spacing: WaxSpace.s16,
              runSpacing: WaxSpace.s4,
              children: <Widget>[
                for (final (label, closeness) in bars)
                  Row(
                    mainAxisSize: MainAxisSize.min,
                    children: <Widget>[
                      Text(label),
                      const SizedBox(width: WaxSpace.s4),
                      SizedBox(
                        width: 48,
                        child: WaxProgressBar(value: closeness),
                      ),
                    ],
                  ),
              ],
            ),
      // The bars draw no figure, so a reader hears each with its own.
      semanticLabel: <String>[
        percent,
        _spokenName(l10n, c.title, c.artist),
        ?badge,
        ?edition,
        ?note,
        if (picked)
          for (final (label, closeness) in bars)
            '$label ${context.waxL10n.percentOf(reviewPercent(closeness * 100))}',
      ].join(', '),
      enabled: enabled,
      semanticsId: SemanticsIds.candidate(c.mbid),
    );
  }
}

/// The edition facts, joined: what the release is where it is not an
/// official one, then the year where known, MusicBrainz's own comment, the
/// label, the catalog number, the country, the format and the track count.
String? _edition(AppLocalizations l10n, ReviewCandidate c) {
  final facts = <String>[
    // First: a long line is cut after two lines, and this is the fact
    // not to miss before an approval. The comment is up here for the same
    // reason, as a label and its catalog numbers can take a phone's two.
    ?switch (c.status) {
      'Bootleg' => l10n.reviewCandidateBootleg,
      'Promotion' => l10n.reviewCandidatePromotional,
      _ => null,
    },
    if (c.year case final year? when year > 0)
      c.groupYear ? l10n.reviewCandidateFirstReleased('$year') : '$year',
    ?_present(c.disambiguation),
    ?_present(c.label),
    ?_present(c.catalogNumber),
    ?_present(c.country),
    ?_present(c.format),
    if (c.trackCount case final count? when count > 0)
      l10n.reviewCandidateTrackCount(count),
  ];
  return facts.isEmpty ? null : facts.join(', ');
}

/// What is drawn after the edition facts and never cut: how many of the
/// files the library's album has already, how many of the release's tracks
/// no file matched, only where the score counted them against it (for one
/// file the rest of a release is context), how many files the release has
/// no track for, and the barcode, which tells nothing once it is cut and
/// would cost the edition facts a line.
String? _note(AppLocalizations l10n, ReviewCandidate c) {
  final note = <String>[
    ?reviewHeldTracksSaid(l10n, c.inLibrary),
    if (c.missingTitles.isNotEmpty &&
        c.components.any((component) => component.name == 'missing'))
      l10n.reviewCandidateMissing(c.missingTitles.length),
    if (c.extraTrackIndexes.isNotEmpty)
      l10n.reviewCandidateExtra(c.extraTrackIndexes.length),
    if (_present(c.barcode) case final barcode?)
      l10n.reviewCandidateBarcode(barcode),
  ];
  return note.isEmpty ? null : note.join(', ');
}

/// The similarities the score is made of, labelled, each as how close it
/// is. The counts are words, never bars, and a component this client
/// does not know is not drawn.
List<(String, double)> _bars(
  AppLocalizations l10n,
  ReviewCandidate c,
  int files,
) => <(String, double)>[
  for (final (name, label) in <(String, String)>[
    ('artist', l10n.reviewScoreArtist),
    ('album', l10n.reviewScoreAlbum),
    ('year', l10n.reviewScoreYear),
    ('tracks', l10n.reviewScoreTracks(files)),
  ])
    if (c.components.where((k) => k.name == name).firstOrNull
        case final component?)
      (label, (1 - component.distance).clamp(0.0, 1.0)),
];

/// Whether the stored search names an artist or a title: an album
/// searched for is no part of the suggested name.
bool _searched(ReviewOverride? search) =>
    _present(search?.artist) != null || _present(search?.title) != null;

/// A name line as a candidate's reads, the title alone where there is no
/// artist.
String _nameLine(AppLocalizations l10n, String? title, String? artist) {
  final named = _present(title) ?? l10n.reviewUntitled;
  return switch (_present(artist)) {
    final by? => l10n.reviewCandidateTitleLine(named, by),
    null => named,
  };
}

String _spokenName(AppLocalizations l10n, String? title, String? artist) {
  final named = _present(title) ?? l10n.reviewUntitled;
  return switch (_present(artist)) {
    final by? => l10n.reviewCandidateSpoken(named, by),
    null => named,
  };
}

String? _present(String? value) =>
    value == null || value.trim().isEmpty ? null : value;
