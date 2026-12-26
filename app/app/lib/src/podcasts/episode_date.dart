import 'package:waxdeck_api/waxdeck_api.dart';

import '../l10n/l10n.dart';

/// [at] said no closer than [precision], what a date is known to within: a
/// YouTube video may be dated only by the age its list states. [day] words a
/// date known to the day.
String dateWithin(
  AppLocalizations l10n,
  DateTime at,
  DatePrecision? precision,
  String Function(DateTime at) day,
) => switch (precision) {
  DatePrecision.year => l10n.formatYear(at),
  DatePrecision.month || DatePrecision.week => l10n.formatMonthYear(at),
  DatePrecision.day || null => day(at),
};

/// When [episode] came out, by [dateWithin]; null for one without a date.
String? episodeDate(
  AppLocalizations l10n,
  EpisodeSummary episode,
  String Function(DateTime at) day,
) => switch (episode.publishedAt) {
  final at? => dateWithin(l10n, at, episode.publishedPrecision, day),
  null => null,
};
