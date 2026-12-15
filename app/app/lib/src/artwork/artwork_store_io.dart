/// The native artwork store: a disk cache that authenticates, and pins
/// that survive going offline.
library;

import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:math' as math;
import 'dart:ui' as ui;

import 'package:dio/dio.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter_cache_manager/flutter_cache_manager.dart';
import 'package:path/path.dart' as p;
import 'package:path_provider/path_provider.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../sync/test_env/test_env.dart';
import 'artwork_store.dart';
import 'pin_refresh.dart';

/// The native store. Web and tests get [NetworkArtworkStore] instead; a
/// test that hands in a disk [cache] of its own gets the native one.
ArtworkStore createArtworkStore({
  required String baseUrl,
  required ArtworkPinStore pins,
  String? Function()? token,
  TransferGate pinGate = const OpenGate(),
  CoverVersions? coverVersions,
  required bool Function() reachable,
  @visibleForTesting CacheManager? cache,
}) {
  // A widget test has no application-support directory to cache into and
  // no server to fetch from; the plain network store draws monograms
  // there, which is what a test that does not stub artwork wants.
  if (inFlutterTest && cache == null) {
    return NetworkArtworkStore(baseUrl: baseUrl, token: token);
  }
  return CachedArtworkStore(
    baseUrl: baseUrl,
    pins: pins,
    token: token,
    pinGate: pinGate,
    coverVersions: coverVersions,
    reachable: reachable,
    cache: cache,
  );
}

/// Artwork on a device that owns its own cache.
///
/// Three layers, tried in order, and the reason there are three:
///
/// 1. A disk cache ([flutter_cache_manager], kept behind this port per
///    the plugin-wrapping rule) holding whatever was looked at recently,
///    revalidated by ETag. Every request carries the bearer token - the
///    bug this store was built to fix is that native builds fetched
///    artwork with no credential at all and silently painted monograms
///    over a library full of covers.
/// 2. Whatever of that cache is stale but still on disk, for when the
///    revalidation cannot be made.
/// 3. The pins: copies promised when the listener downloaded the item,
///    which the cache may not evict and being offline may not lose.
///
/// With the server not known to be reachable, what the device holds is
/// drawn and nothing is asked: the cache's copy of the size asked for,
/// then the pin.
///
/// A versioned art URL names its bytes, so the disk cache keeps it; any
/// other the server answers `no-cache`, and the cache asks about it again
/// by its ETag each time it is fetched. A pin keeps the versioned URL it
/// was fetched under: when the catalog moves, [coverVersions] says which
/// pins name another version than the server's now, and only those are
/// fetched again, in the background and no faster than [PinRefresh]
/// allows. A compare still owed is marked by [owedFile], so a session
/// that ends first leaves it to the next start.
///
/// A download found with no pin, as a sign-out leaves every one, has its
/// pins made the same way when [pinHeld] names it.
class CachedArtworkStore extends ArtworkStore {
  CachedArtworkStore({
    required this.baseUrl,
    required this.pins,
    this.token,
    Dio? client,
    CacheManager? cache,
    Directory? pinDirectory,
    TransferGate pinGate = const OpenGate(),
    CoverVersions? coverVersions,
    Duration pinPace = const Duration(milliseconds: 250),
    Duration pinRetry = const Duration(minutes: 2),
    required this._reachable,
  }) : _dio = client ?? artworkTransport(),
       _pinDir = pinDirectory == null
           ? null
           : Future<Directory>.value(pinDirectory),
       _cache =
           cache ??
           CacheManager(
             Config(
               'waxdeck_art',
               stalePeriod: const Duration(days: 30),
               // Roughly a large library's worth of grid cells at one
               // rung; the pins are what must survive, not this.
               maxNrOfCacheObjects: 1200,
             ),
           ) {
    _refresh = PinRefresh(
      pins: pins,
      gate: pinGate,
      reachable: () => _reachable(),
      versions: coverVersions ?? _answersNothing,
      fetch: _fetchPin,
      drop: _dropPins,
      remember: (owed) {
        _owed.compare = owed;
        return _owed.save();
      },
      landed: (pid) => _landed?.call(pid),
      rungs: kOfflineArtworkRungs,
      pace: pinPace,
      retryAfter: pinRetry,
    );
    _ready = _start();
  }

  /// The file in the pin directory that says a compare is still owed.
  static const String owedFile = 'owed.json';

  /// Where nothing says what version a cover is: no pin is looked up.
  static Future<Map<String, String?>> _answersNothing(List<String> _) async =>
      const <String, String?>{};

  @override
  final String baseUrl;

  final ArtworkPinStore pins;
  final String? Function()? token;

  /// Whether the server is known to be reachable now.
  final bool Function() _reachable;

  /// Done once nothing this store set going in the background is still
  /// running: its start, a promise being written, a pass over the pins.
  @visibleForTesting
  Future<void> get settled async {
    await _ready;
    await _wanting;
    await _refresh.settled;
    await _owed.save();
  }

  late final PinRefresh _refresh;

  /// The last [pinHeld] being taken up.
  Future<void> _wanting = Future<void>.value();

  /// Hears each pid whose pins were made, fetched again or dropped, as
  /// [pinHeld] last named it.
  void Function(String pid)? _landed;

  /// What is still owed, as [owedFile] holds it.
  late final _Owed _owed = _Owed(_pinDirectory);

  /// Done once what an earlier session owed is known. Every read of the
  /// cache waits on it.
  late final Future<void> _ready;

  /// Moves at each sign-out: a cover fetched from before one is not
  /// kept.
  int _forgot = 0;

  final Dio _dio;
  final CacheManager _cache;

  /// Where pinned covers are written. Resolved once, and supplied
  /// directly by tests, which have no application-support directory.
  Future<Directory>? _pinDir;

  @override
  ImageProvider? imageFor(String? artUrl, int px) {
    if (artUrl == null || artUrl.isEmpty) return null;
    final draw = artworkDrawSize(px);
    return _StoredArtwork(
      store: this,
      artUrl: artUrl,
      px: draw,
      asked: requestUrl(artUrl, draw),
      eviction: evictionOf(artUrl),
    );
  }

  Future<void> _start() async {
    try {
      if (await _owed.load()) _refresh.request();
    } catch (_) {
      // No directory to read: what is owed stays owed.
    }
  }

  @override
  Future<Uint8List?> bytesFor(String artUrl, int px) async {
    // Out of reach, what the device holds is drawn and nothing is asked:
    // a fetch nobody can answer holds the row on its placeholder for as
    // long as the connect hangs. Only a draw with nothing held goes on to
    // ask.
    final away = !_reachable();
    await _ready;
    if (away) {
      try {
        final held = await _fallbackBytes(artUrl, requestUrl(artUrl, px), px);
        if (held != null) return held;
      } catch (_) {
        // A pin that cannot be read: the fetch is what is left.
      }
    }
    final url = requestUrl(artUrl, px);
    try {
      final file = await _cache.getSingleFile(
        url,
        headers: authHeadersFor(artUrl, baseUrl, token),
      );
      return await file.readAsBytes();
    } on HttpExceptionWithStatus catch (e) {
      // The server answered, and the answer was that there is no
      // artwork here. It must not walk the fallbacks: a stale copy or a
      // pin would draw a cover the server has stopped serving.
      if (e.statusCode == 404) return null;
      return away ? null : _fallbackBytes(artUrl, url, px);
    } catch (_) {
      // Offline, server down, or a credential the server refused. Out of
      // reach, what is held was read before the asking.
      return away ? null : _fallbackBytes(artUrl, url, px);
    }
  }

  /// What can be drawn when the server could not be asked. A stale copy
  /// of exactly this size beats a pin of another size, and either beats
  /// an empty tile.
  Future<Uint8List?> _fallbackBytes(String artUrl, String url, int px) async {
    try {
      final stale = await _cache.getFileFromCache(url);
      if (stale != null && stale.file.existsSync()) {
        // Awaited inside the try on purpose: a read that fails after the
        // existsSync - a file swept between the two - is exactly what
        // the catch below is here to fall back from.
        return await stale.file.readAsBytes();
      }
    } catch (_) {
      // The cache itself is unavailable (no storage to open, a corrupt
      // index). The pin is the layer that does not depend on it.
    }
    return _pinnedBytes(artUrl, px);
  }

  @override
  Future<void> warm(String artUrl, int px) async {
    // Out of reach there is nothing to warm from, and the disk cache
    // fetches a few at a time: warms hung on the connect would hold up
    // the draws queued behind them.
    if (!_reachable()) return;
    await _ready;
    try {
      // Into the disk cache, and no further: reading the file back would
      // be work for a cover nobody has asked to paint yet.
      await _cache.getSingleFile(
        requestUrl(artUrl, px),
        headers: authHeadersFor(artUrl, baseUrl, token),
      );
    } catch (_) {
      // Warming is a nicety; failing at it is not worth reporting.
    }
  }

  @override
  Future<void> pinForOffline(String pid, String? artUrl) async {
    if (artUrl == null || artUrl.isEmpty) return;
    if (!isWaxDeckUrl(artUrl, baseUrl)) return;
    // Only for an item the device holds and is not freeing: the caller
    // checked that the audio is on disk, and this is where that is still
    // true. See [ArtworkPinStore.mayPin].
    final forgot = _forgot;
    if (!await pins.mayPin(pid)) return;
    final dir = await _pinDirectory();
    final held = <int, ArtworkPinRecord>{
      for (final pin in await pins.pinsFor(pid)) pin.sizePx: pin,
    };
    for (final rung in kOfflineArtworkRungs) {
      final existing = held[rung];
      // A validator is only worth presenting when the file it validates
      // is still there; a 304 against a deleted pin would leave the row
      // pointing at nothing.
      final have =
          existing != null &&
          existing.artUrl == artUrl &&
          File(existing.localPath).existsSync();
      final fetched = await fetchArtwork(
        _dio,
        sizedArtUrl(artUrl, rung),
        headers: authHeadersFor(artUrl, baseUrl, token),
        ifNoneMatch: have ? existing.etag : null,
      );
      if (fetched == null) {
        // Absent, unchanged, or unreachable; the next rung asks its
        // own question either way.
        continue;
      }
      try {
        if (!await _keep(dir, pid, artUrl, rung, fetched, forgot)) return;
      } catch (_) {
        // A full disk, a revoked directory. This runs beside a download
        // that has already succeeded, and a cover that could not be kept
        // is not a failed download - the next one tries again, and until
        // then the item plays offline under a monogram.
      }
    }
  }

  @override
  void pinHeld(Set<String> held, {void Function(String pid)? landed}) {
    _landed = landed;
    final forgot = _forgot;
    final wanting = _wanting = _wanting.then((_) async {
      // After the start has taken up what an earlier session left.
      await _ready;
      // Signed out since: the next account's reach names its own.
      if (forgot == _forgot) _refresh.want(held);
    });
    unawaited(wanting);
  }

  /// Fetches one size of a cover for [PinRefresh] and pins it.
  Future<PinAnswer> _fetchPin(PinCursor at, String artUrl) async {
    final (:pid, sizePx: rung) = at;
    if (!isWaxDeckUrl(artUrl, baseUrl)) return PinAnswer.skipped;
    final forgot = _forgot;
    // Only for an item the device holds and is not freeing, as in
    // [pinForOffline].
    if (!await pins.mayPin(pid)) return PinAnswer.skipped;
    final answer = await askArtwork(
      _dio,
      sizedArtUrl(artUrl, rung),
      headers: authHeadersFor(artUrl, baseUrl, token),
    );
    // Signed out meanwhile: the answer was for the last account.
    if (forgot != _forgot) return PinAnswer.skipped;
    switch (answer) {
      case ArtworkAbsent():
        return PinAnswer.gone;
      case ArtworkUnanswered():
        return PinAnswer.unanswered;
      case ArtworkRefused(:final ofTheServer):
        return ofTheServer ? PinAnswer.unanswered : PinAnswer.refused;
      case ArtworkUnchanged():
        // No validator went with it: nothing to keep.
        return PinAnswer.refused;
      case ArtworkFetched(:final art):
        try {
          final dir = await _pinDirectory();
          // Recorded under the pid it is held under, whatever pid a kind
          // change has given the URL.
          if (!await _keep(dir, pid, artUrl, rung, art, forgot)) {
            return PinAnswer.skipped;
          }
        } catch (_) {
          // A full disk, a revoked directory: the copy it had stays, and
          // the next pass asks again.
          return PinAnswer.refused;
        }
        return PinAnswer.pinned;
    }
  }

  /// Drops [held], the pins of an item the server says has no cover now:
  /// a pin draws what the item shows offline.
  Future<void> _dropPins(String pid, List<ArtworkPinRecord> held) async {
    await _delete(held);
    await pins.removeExactly(pid, [
      for (final pin in held) (sizePx: pin.sizePx, pinnedAt: pin.pinnedAt),
    ]);
  }

  /// Writes one fetched rung of [pid]'s cover and records it. False
  /// where the item was freed meanwhile, or the pins cleared since
  /// [forgot], the cover taken back.
  Future<bool> _keep(
    Directory dir,
    String pid,
    String artUrl,
    int rung,
    ArtworkBytes fetched,
    int forgot,
  ) async {
    final file = File(p.join(dir.path, '${_fileSafe(pid)}-$rung.img'));
    await writeFileDurably(file, fetched.bytes);
    final record = ArtworkPinRecord(
      pid: pid,
      sizePx: rung,
      artUrl: artUrl,
      etag: fetched.etag,
      localPath: file.path,
      sizeBytes: fetched.bytes.length,
      pinnedAt: DateTime.now().toUtc(),
    );
    await pins.put(record);
    // The cover took its time coming, and the item may have been freed,
    // or promised to the free, meanwhile. Asked after the row is
    // written: a commit that lands later finds the pin and lists it,
    // and one that landed first is seen here, so the cover takes
    // itself back rather than be stranded for an item that is gone.
    if (forgot == _forgot && await pins.mayPin(pid)) return true;
    await _delete([record]);
    await pins.removeExactly(pid, [(sizePx: rung, pinnedAt: record.pinnedAt)]);
    return false;
  }

  @override
  Future<void> unpinExact(String pid, List<OwedPin> owed) async {
    // The files before the rows, as in [unpin], and only the covers that
    // match what was listed, by size and by the instant they were pinned.
    final listed = {
      for (final o in owed) (o.sizePx, o.pinnedAt.millisecondsSinceEpoch),
    };
    await _delete([
      for (final pin in await pins.pinsFor(pid))
        if (listed.contains((pin.sizePx, pin.pinnedAt.millisecondsSinceEpoch)))
          pin,
    ]);
    await pins.removeExactly(pid, owed);
  }

  @override
  Future<void> unpin(String pid) async {
    // The files before the rows: an unpin is retried (the free a commit
    // promised is finished at the next start), and a retry can only find
    // what the rows still say, so one cut short must leave a row and not a
    // file nothing names. Only the rows it read: a cover pinned meanwhile
    // keeps its row and its file.
    final held = await pins.pinsFor(pid);
    await _delete(held);
    await pins.removeExactly(pid, [
      for (final pin in held) (sizePx: pin.sizePx, pinnedAt: pin.pinnedAt),
    ]);
  }

  @override
  Future<void> evict(String artUrl) async {
    await _ready;
    // Every file the URL can be held under, then every decoded copy,
    // before the cover on screen is told to ask again.
    for (final url in <String>{
      for (final rung in kArtworkRungs) requestUrl(artUrl, rung),
    }) {
      await _cache.removeFile(url);
    }
    for (final draw in kArtworkDrawSizes) {
      await imageFor(artUrl, draw)?.evict();
    }
    noteEvicted(artUrl);
  }

  @override
  void catalogChanged() => _refresh.request();

  @override
  void catalogMoving() => _refresh.owe();

  @override
  String? servedCoverVersion(String pid) => _refresh.servedVersion(pid);

  @override
  Future<void> forgetEverything() async {
    _forgot++;
    // Nothing is asked for from here on: the next account's reach names
    // its own.
    _refresh.forget();
    _landed = null;
    dropDecodedArtwork();
    await _ready;
    // Again, for a compare the start set going meanwhile.
    _refresh.forget();
    await _delete(await pins.clear());
    await _cache.emptyCache();
    // With no pin there is no compare left to owe.
    _owed.compare = false;
    await _owed.save();
  }

  @override
  void dispose() {
    _refresh.dispose();
    // Another store may stand over the same directory from here on.
    _owed.close();
    _dio.close(force: true);
    // The manager owns a cache-info store (a file or a database) and a
    // cleanup timer; this store built it, so this store closes it.
    // Closing one that never opened throws from inside the manager (an
    // install that drew no artwork, a test), and a teardown is no place
    // to report that.
    unawaited(_cache.dispose().catchError((Object _) {}));
  }

  /// The smallest pinned copy that still covers [px], or the largest
  /// there is when none does. Pins come back largest first, so the last
  /// one big enough is the tightest fit.
  Future<Uint8List?> _pinnedBytes(String artUrl, int px) async {
    final pid = artworkPidOf(artUrl);
    if (pid == null) return null;
    final held = await pins.pinsToDraw(pid);
    if (held.isEmpty) return null;
    var chosen = held.first;
    for (final pin in held) {
      if (pin.sizePx >= px) chosen = pin;
    }
    final file = File(chosen.localPath);
    if (!file.existsSync()) return null;
    return file.readAsBytes();
  }

  Future<Directory> _pinDirectory() {
    return _pinDir ??= () async {
      final support = await getApplicationSupportDirectory();
      final dir = Directory(p.join(support.path, 'waxdeck', 'art'));
      await dir.create(recursive: true);
      return dir;
    }();
  }

  Future<void> _delete(List<ArtworkPinRecord> gone) async {
    for (final pin in gone) {
      final file = File(pin.localPath);
      if (file.existsSync()) {
        await file.delete();
      }
    }
  }
}

/// Whether the native store owes its pins a compare: one small file
/// beside the pins, there only while one is owed. What it holds is not
/// read, so one that cannot be read still says a compare is owed.
class _Owed {
  _Owed(this._directory);

  final Future<Directory> Function() _directory;

  /// A compare of the pins is owed or under way.
  bool compare = false;

  /// Whether the file is there, null before it was looked at.
  bool? _written;

  Future<void> _last = Future<void>.value();

  bool _closed = false;

  /// Nothing is written from here on, a write still queued included.
  void close() => _closed = true;

  Future<File> _file() async =>
      File(p.join((await _directory()).path, CachedArtworkStore.owedFile));

  /// Whether an earlier session left a compare owed. Read ahead of any
  /// write queued after it.
  Future<bool> load() {
    final read = _last.then((_) async {
      final left = (await _file()).existsSync();
      _written = left;
      return left;
    });
    _last = read.then((_) {}, onError: (Object _) {});
    return read;
  }

  /// Writes what is owed now, after any write still under way. Never
  /// throws: a promise that cannot be kept on disk holds for the session.
  Future<void> save() => _last = _last.then((_) => _write()).catchError((_) {});

  Future<void> _write() async {
    if (_closed) return;
    final owed = compare;
    if (owed == _written) return;
    final file = await _file();
    if (owed) {
      await writeFileDurably(file, utf8.encode('{"compare":true}'));
    } else if (file.existsSync()) {
      await file.delete();
    }
    _written = owed;
  }
}

/// A PID as a file name. PIDs are ULIDs with a type prefix, so this
/// changes nothing in practice; it is here because the name is built
/// from a string the server chose, and a path is not the place to trust
/// one.
String _fileSafe(String pid) => pid.replaceAll(RegExp(r'[^A-Za-z0-9_-]'), '_');

/// Bytes on disk, in one piece or not at all: written to a temporary
/// beside the target so the rename cannot cross a filesystem, flushed
/// before it is named, and only then moved into place. A pin row that
/// points at a half-written file is worse than no pin.
Future<void> writeFileDurably(File target, Uint8List bytes) async {
  final temp = File('${target.path}.part');
  final handle = await temp.open(mode: FileMode.writeOnly);
  try {
    await handle.writeFrom(bytes);
    await handle.flush();
  } finally {
    await handle.close();
  }
  if (await temp.length() != bytes.length) {
    await temp.delete();
    throw FileSystemException('short write', temp.path);
  }
  await temp.rename(target.path);
}

/// Artwork drawn from the store rather than straight off the network.
///
/// Its identity is the URL and the size it will paint at, which is what
/// makes the two caches agree: Flutter's image cache holds one decoded
/// copy per (URL, size), and the store holds one file per (URL, rung)
/// under it. The eviction its URL is drawn under is part of it too, so an
/// evicted cover is another image: an `Image` handed an equal provider
/// keeps the picture it has.
@immutable
class _StoredArtwork extends ImageProvider<_StoredArtwork> {
  const _StoredArtwork({
    required this.store,
    required this.artUrl,
    required this.px,
    required this.asked,
    required this.eviction,
  });

  final CachedArtworkStore store;
  final String artUrl;

  /// The sized request this stands for.
  final String asked;

  /// The eviction of [artUrl] this was handed out under.
  final int eviction;

  /// The size this will be decoded at, already rounded to the draw
  /// ladder: it is half the cache key, so two nearby draws that round to
  /// the same step share one decoded copy.
  final int px;

  @override
  Future<_StoredArtwork> obtainKey(ImageConfiguration configuration) =>
      SynchronousFuture<_StoredArtwork>(this);

  @override
  ImageStreamCompleter loadImage(
    _StoredArtwork key,
    ImageDecoderCallback decode,
  ) {
    return MultiFrameImageStreamCompleter(
      codec: key._decode(decode),
      scale: 1,
      debugLabel: key.artUrl,
      informationCollector: () => <DiagnosticsNode>[
        DiagnosticsProperty<String>('Artwork', key.artUrl),
        DiagnosticsProperty<int>('Painted at', key.px),
      ],
    );
  }

  Future<ui.Codec> _decode(ImageDecoderCallback decode) async {
    final bytes = await store.bytesFor(artUrl, px);
    if (bytes == null || bytes.isEmpty) {
      throw StateError('no artwork bytes for $artUrl');
    }
    final buffer = await ui.ImmutableBuffer.fromUint8List(bytes);
    // The fetched rung is the next size up from what will be painted, so
    // decoding it whole would hold up to four times the pixels the
    // screen shows. Bounded on the longest edge, so a portrait cover
    // keeps its shape.
    return decode(
      buffer,
      getTargetSize: (int width, int height) {
        final longest = math.max(width, height);
        if (longest <= px) {
          return ui.TargetImageSize(width: width, height: height);
        }
        final scale = px / longest;
        return ui.TargetImageSize(
          width: math.max(1, (width * scale).round()),
          height: math.max(1, (height * scale).round()),
        );
      },
    );
  }

  @override
  bool operator ==(Object other) =>
      other is _StoredArtwork &&
      other.asked == asked &&
      other.px == px &&
      other.eviction == eviction &&
      identical(other.store, store);

  @override
  int get hashCode => Object.hash(asked, px, eviction, identityHashCode(store));

  @override
  String toString() => 'Artwork($artUrl at ${px}px)';
}
