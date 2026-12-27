import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../providers.dart';

/// Full detail for one item, for the screens that want the technical
/// half of a release: the codec, the sample rate, the year.
///
/// Auto-disposing and per-pid: an album screen asks for exactly one of
/// these - the first track speaks for the release - and a listing that
/// asked per row would be a fetch per row for a caption.
///
/// A refusal is final, on [retryUnlessRefused]'s reasoning: the facts
/// sheet draws an error with a retry on it, and thirteen seconds of
/// invisible backoff before that error appears is a sheet that looks
/// broken while it works.
final itemDetailProvider = FutureProvider.autoDispose
    .family<ItemDetail, String>(
      (ref, pid) => ref.watch(repositoryProvider).getItem(pid),
      retry: retryUnlessRefused,
    );

/// The files behind one item, its own then its copies, which the Details
/// sheet lists for an item holding copies and for a book. A refusal is
/// final, on [retryUnlessRefused]'s reasoning: an account without the
/// download right is refused every time.
final itemFilesProvider = FutureProvider.autoDispose
    .family<List<ItemFile>, String>(
      (ref, pid) => ref.watch(repositoryProvider).getItemFiles(pid),
      retry: retryUnlessRefused,
    );

/// An album's items in the order it was pressed.
///
/// A listing arrives in the catalog's own stable order, which is not
/// track order; disc and track number are what put a release back
/// together. Items carrying neither keep their arrival order behind the
/// ones that do, so a release with half its tags missing still reads as
/// a list rather than as a shuffle.
List<ItemSummary> albumOrder(List<ItemSummary> items) {
  final ordered = [...items];
  final arrival = {for (var i = 0; i < items.length; i++) items[i].pid: i};
  ordered.sort((a, b) {
    final numbered = (b.trackNumber != null ? 1 : 0).compareTo(
      a.trackNumber != null ? 1 : 0,
    );
    if (numbered != 0) return numbered;
    final disc = (a.discNumber ?? 1).compareTo(b.discNumber ?? 1);
    if (disc != 0) return disc;
    final track = (a.trackNumber ?? 0).compareTo(b.trackNumber ?? 0);
    if (track != 0) return track;
    return (arrival[a.pid] ?? 0).compareTo(arrival[b.pid] ?? 0);
  });
  return ordered;
}

/// Whose album it is: the name to show, and how the catalog knows the artist.
typedef _AlbumArtist = ({
  String? name,
  String? key,
  String? pid,
  List<String> aliasKeys,
});

const _AlbumArtist _nobody = (name: null, key: null, pid: null, aliasKeys: []);

/// What an album screen's header says about a release.
class AlbumFacts {
  AlbumFacts._({
    required this.title,
    required this._artist,
    required this.caption,
  });

  /// Derives the header from the tracks. [album] is the album's own read,
  /// null where it failed, which settles the artist where the tracks state no
  /// album artist.
  factory AlbumFacts.of(
    AppLocalizations l10n,
    WaxLocalizations wax,
    List<ItemSummary> tracks, {
    AlbumDetail? album,
    String? fallbackTitle,
  }) {
    final title =
        tracks.firstOrNull?.album ?? fallbackTitle ?? l10n.musicAlbumTitle;
    final total = Duration(
      milliseconds: tracks.fold(0, (sum, t) => sum + t.durationMs),
    );
    return AlbumFacts._(
      title: title,
      artist: _artistOf(l10n, tracks, album),
      caption: [
        l10n.musicTrackCount(tracks.length),
        if (total > Duration.zero) formatRunningTime(wax, total),
      ].join(' · '),
    );
  }

  /// Whose album it is. An album artist the tracks state comes first. With
  /// none stated, the artist the album is filed under counts only when it is
  /// behind most of the tracks, since the catalog then files the album under
  /// whichever track it read last. Without that read it is what the tracks
  /// all say, and nobody where they differ.
  static _AlbumArtist _artistOf(
    AppLocalizations l10n,
    List<ItemSummary> tracks,
    AlbumDetail? album,
  ) {
    final filed = album?.artist == null
        ? _nobody
        : (
            name: album!.artist,
            key: album.artistKey,
            pid: album.artistPid,
            aliasKeys: album.artistAliasKeys,
          );
    final stated = _mostCommon(tracks.map((t) => t.albumArtist));
    if (stated != null) {
      final track = tracks.firstWhere((t) => t.albumArtist == stated);
      final (key, pid) = (track.albumArtistKey, track.albumArtistPid);
      return (
        name: stated,
        key: key,
        pid: pid,
        // The filed artist's other names are this one's only where the
        // stated name is that artist and nobody beside them.
        aliasKeys: pid != null && pid == filed.pid && _knows(filed, key)
            ? [?filed.key, ...filed.aliasKeys]
            : const [],
      );
    }
    final named = tracks.where((t) => t.artist != null);
    final common = _mostCommon(named.map((t) => t.artist));
    if (common == null) return _nobody;
    final first = named.firstWhere((t) => t.artist == common);
    final one = (
      name: common,
      key: first.artistKey,
      pid: first.artistPid,
      aliasKeys: const <String>[],
    );
    final behind = tracks.where((t) => t.artistPid == filed.pid);
    if (filed.name != null && behind.length * 2 > tracks.length) {
      // Spelled as the files spell it, where that is the same name.
      final own = tracks.where(
        (t) => filed.key != null && t.artistKey == filed.key,
      );
      return (
        name: _mostCommon(own.map((t) => t.artist)) ?? filed.name,
        key: filed.key,
        pid: filed.pid,
        aliasKeys: filed.aliasKeys,
      );
    }
    if (named.every((t) => t.artist == common)) return one;
    if (album == null) return _nobody;
    return first.artistPid != null &&
            tracks.every((t) => t.artistPid == first.artistPid)
        ? one
        : (
            name: l10n.musicVariousArtists,
            key: null,
            pid: null,
            aliasKeys: const [],
          );
  }

  static bool _knows(_AlbumArtist artist, String? key) =>
      key != null && (key == artist.key || artist.aliasKeys.contains(key));

  /// What most of [values] say, the earliest of those that tie. Null when
  /// none says anything.
  static String? _mostCommon(Iterable<String?> values) {
    final counts = <String, int>{};
    for (final value in values.nonNulls) {
      counts[value] = (counts[value] ?? 0) + 1;
    }
    String? most;
    for (final MapEntry(:key, :value) in counts.entries) {
      if (most == null || value > counts[most]!) most = key;
    }
    return most;
  }

  final String title;
  final String caption;
  final _AlbumArtist _artist;

  String? get artist => _artist.name;

  /// Whether [track] is by the album's artist and nobody beside them,
  /// whatever its file calls them.
  bool isByArtist(ItemSummary track) {
    if (track.artist == null || track.artist == artist) return true;
    final key = track.artistKey;
    if (key == null) return false;
    return key == _artist.key ||
        _artist.pid != null &&
            track.artistPid == _artist.pid &&
            _artist.aliasKeys.contains(key);
  }
}

/// A duration as a listener talks about an album's length. The design
/// system's span words, elided a sleeve's way rather than a control's:
/// `formatSpan` says "1 min" for nothing and collapses past ten hours.
String formatRunningTime(WaxLocalizations l10n, Duration d) {
  final hours = d.inHours;
  final minutes = d.inMinutes.remainder(60);
  if (hours == 0) return l10n.spanMinutes(minutes);
  if (minutes == 0) return l10n.spanHours(hours);
  return l10n.spanHoursMinutes(
    l10n.spanHours(hours),
    l10n.spanMinutes(minutes),
  );
}

/// "FLAC 44.1 kHz", the one line that says what this release actually
/// is. Uppercase codec because that is how the format is written
/// everywhere else it appears.
///
/// Either half can be missing, and the label is whatever is left rather
/// than a space where the other one would have been. Empty when both
/// are; the caller draws no chip for that.
String codecChipLabel(AppLocalizations l10n, ItemDetail detail) {
  final codec = (detail.codec ?? '').toUpperCase();
  final rate = detail.sampleRate;
  if (rate == null || rate <= 0) return codec;
  final khz = l10n.formatSampleRate(rate);
  return codec.isEmpty ? khz : '$codec $khz';
}
