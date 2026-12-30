import 'package:waxdeck_api/waxdeck_api.dart';

/// [pid]'s item, an episode with the show it is of.
///
/// `GET /items/{pid}` answers for an episode as a plain item, which names
/// no show, and an episode's speed, trim and skips and the way to its show
/// all hang off that. The episode's own read names it, a second round trip
/// for what is reached by pid alone: a queue handed over by another device,
/// a browse leaf on a head unit, what plays on a speaker. Where that is
/// refused the item stands: the show is a refinement.
Future<ItemSummary> readItemWithShow(
  WaxDeckRepository repository,
  String pid,
) async {
  final item = await repository.getItem(pid);
  if (item.mediaType != MediaType.podcast) return item;
  try {
    return await repository.getEpisode(pid);
  } on WaxDeckApiException {
    return item;
  }
}
