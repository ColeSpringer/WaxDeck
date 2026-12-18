import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/artwork_providers.dart';
import '../l10n/l10n.dart';
import '../shell/semantics_ids.dart';
import 'review_controller.dart';

/// What an entry is, as rows to pick from: each candidate, the suggested
/// name and an unofficial release, in [reviewAnswersOf]'s order. Drawn
/// read-only once the entry is decided, with the answer it took picked,
/// and where every file is a copy, with none.
class ReviewAnswers extends ConsumerWidget {
  const ReviewAnswers({
    required this.detail,
    required this.medium,
    required this.answer,
    required this.onPick,
    super.key,
  });

  final ReviewEntryDetail detail;

  /// The medium the entry is to be imported as, which decides the rows.
  final MediaType medium;

  /// The row drawn picked, as [resolveReviewAnswer] answers it.
  final ReviewAnswer? answer;

  final ValueChanged<ReviewAnswer> onPick;

  static const double _picture = 48;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final store = ref.watch(artworkStoreProvider);
    final answers = reviewAnswersOf(detail, medium);
    final candidates = {for (final c in detail.candidates) c.mbid: c};
    // The entry's own picture: what the item keeps when no release is
    // taken.
    final own = ArtworkImage(
      size: _picture,
      artwork: store.source(detail.artUrl),
      domain: medium == MediaType.audiobook
          ? WaxDomain.audiobooks
          : WaxDomain.music,
    );
    // The name a decision taking the suggestion files the track under,
    // where the entry offers one.
    final suggested = answers.contains(const ReviewSuggestedAnswer())
        ? detail.suggestedName
        : null;
    final filedAs = (
      title: suggested?.title ?? detail.title,
      artist: suggested == null ? detail.artist : suggested.artist,
    );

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
      apart = apart || !catalogue;
      final enabled = reviewAnswerPickable(detail, a, medium);
      rows.add(switch (a) {
        ReviewCatalogAnswer(:final mbid) => _candidateRow(
          context,
          candidates[mbid]!,
          art: store.source,
          picked: answer == a,
          enabled: enabled,
        ),
        ReviewSuggestedAnswer() => _row(
          a,
          leading: own,
          semanticsId: SemanticsIds.reviewAnswerSuggested,
          name: _nameLine(l10n, filedAs.title, filedAs.artist),
          spokenName: _spokenName(l10n, filedAs.title, filedAs.artist),
          detail: _searched(detail.identifyOverride)
              ? l10n.reviewAnswerSuggestedFromSearch
              : l10n.reviewAnswerSuggestedFromSource,
          enabled: enabled,
        ),
        ReviewUnofficialAnswer() => _row(
          a,
          leading: own,
          semanticsId: SemanticsIds.reviewAnswerUnofficial,
          name: _nameLine(l10n, filedAs.title, filedAs.artist),
          spokenName: _spokenName(l10n, filedAs.title, filedAs.artist),
          detail: medium == MediaType.music
              ? l10n.reviewAnswerUnofficialDetail
              : l10n.reviewAnswerUnofficialPlain,
          enabled: enabled,
        ),
      });
    }

    return WaxPickGroup<ReviewAnswer>(
      value: answer,
      onChanged: detail.status != 'pending' || reviewAllCopies(detail)
          ? null
          : onPick,
      label: l10n.reviewCandidatesTitle,
      semanticsId: SemanticsIds.reviewAnswers,
      children: rows,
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

  /// A catalogue release: its cover, its score, the edition facts that
  /// tell it from the others, its counts, and on the picked one the
  /// similarities the score is made of.
  WaxPickRow<ReviewAnswer> _candidateRow(
    BuildContext context,
    ReviewCandidate c, {
    required WaxArtwork? Function(String? artUrl) art,
    required bool picked,
    required bool enabled,
  }) {
    final l10n = context.l10n;
    final percent = context.waxL10n.percentOf(reviewPercent(c.similarityPct));
    final edition = _edition(l10n, c);
    final counts = _counts(l10n, c);
    final bars = _bars(l10n, c, detail.trackCount);
    final answer = ReviewCatalogAnswer(c.mbid);
    return WaxPickRow<ReviewAnswer>(
      key: ValueKey<ReviewAnswer>(answer),
      value: answer,
      leading: ArtworkImage(size: _picture, artwork: art(c.artUrl)),
      figure: percent,
      name: _nameLine(l10n, c.title, c.artist),
      detail: edition,
      note: counts,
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
        ?edition,
        ?counts,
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
/// official one, then the year where known, the label, the country, the
/// format, the track count and MusicBrainz's own comment.
String? _edition(AppLocalizations l10n, ReviewCandidate c) {
  final facts = <String>[
    // First: a long line is cut after two lines, and this is the fact
    // not to miss before an approval.
    ?switch (c.status) {
      'Bootleg' => l10n.reviewCandidateUnofficial,
      'Promotion' => l10n.reviewCandidatePromotional,
      _ => null,
    },
    if (c.year case final year? when year > 0) '$year',
    ?_present(c.label),
    ?_present(c.country),
    ?_present(c.format),
    if (c.trackCount case final count? when count > 0)
      l10n.reviewCandidateTrackCount(count),
    ?_present(c.disambiguation),
  ];
  return facts.isEmpty ? null : facts.join(', ');
}

/// How many of the release's tracks no file matched, only where the
/// score counted them against it (for one file the rest of a release is
/// context), and how many files the release has no track for.
String? _counts(AppLocalizations l10n, ReviewCandidate c) {
  final counts = <String>[
    if (c.missingTitles.isNotEmpty &&
        c.components.any((component) => component.name == 'missing'))
      l10n.reviewCandidateMissing(c.missingTitles.length),
    if (c.extraTrackIndexes.isNotEmpty)
      l10n.reviewCandidateExtra(c.extraTrackIndexes.length),
  ];
  return counts.isEmpty ? null : counts.join(', ');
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
