/// Where artwork comes from: the sizes it is fetched at, the rules for
/// whose URLs may carry the caller's credentials, and the store every
/// screen asks.
///
/// Artwork is the one request the app makes hundreds of at a time, and
/// the three things that decide what that costs - how big a copy is
/// asked for, whether it comes off the network at all, and how many
/// pixels it decodes to - are all decided here rather than at each of
/// the fifty places that draw a cover.
library;

import 'dart:typed_data';

import 'package:dio/dio.dart';
import 'package:waxdeck_data/waxdeck_data.dart' show OwedPin;
import 'package:waxdeck_ui/waxdeck_ui.dart';

/// The sizes artwork is ever requested at.
///
/// Buckets, not exact extents: the server renders and caches a thumbnail
/// per distinct size, and a client that asked for 337 pixels here and
/// 341 there would make it render one per screen width in the house. Five
/// rungs cover every surface from a queue row to a tablet player hero.
///
/// Every entry is also a rung of the catalog's own ladder
/// (`waxbin/art.Rungs()`, 32 through 2048), which is the authoritative
/// list: the server rounds a requested box up to the next one of those
/// and answers there, so asking off-ladder buys nothing but a taller
/// picture than was asked for. A size added here picks from that list.
const List<int> kArtworkRungs = <int>[64, 128, 256, 512, 1024];

/// The rungs kept on disk for an item downloaded for offline: one big
/// enough for a player hero, one for a grid cell. A phone's whole
/// offline library at these two sizes is a few megabytes.
const List<int> kOfflineArtworkRungs = <int>[1024, 256];

/// The rung a draw of [px] physical pixels asks for: the smallest one
/// that covers it, or the largest rung when nothing does. Fetching a
/// smaller copy than will be painted is the one failure worth avoiding -
/// upscaled artwork is visibly soft, and artwork is the surface people
/// look at.
int artworkRung(int px) {
  for (final rung in kArtworkRungs) {
    if (rung >= px) return rung;
  }
  return kArtworkRungs.last;
}

/// The step a painted size is rounded up to before it becomes a decode.
///
/// Flutter's image cache holds one decoded copy per key, and the key
/// includes the size it was decoded at, so a cover painted at 200 pixels
/// in one place and 206 in another would be decoded and held twice for
/// no visible difference. Rounding up to a step collapses those into
/// one. It matters most where the size is continuous rather than chosen:
/// a player hero is measured from the window, so a drag-resize would
/// otherwise mint a decode per frame.
///
/// Rounded up, never down - a copy decoded smaller than the box it fills
/// is visibly soft - and never past the largest rung, since nothing
/// bigger is ever fetched.
const int kArtworkDrawStep = 32;

/// Every size a decode can be keyed at. Rungs are multiples of the step,
/// so rounding up never crosses a rung: what is fetched is decided by
/// [artworkRung] either way.
final List<int> kArtworkDrawSizes = <int>[
  for (
    var size = kArtworkDrawStep;
    size <= kArtworkRungs.last;
    size += kArtworkDrawStep
  )
    size,
];

/// The size a draw of [px] physical pixels is decoded and cached at.
int artworkDrawSize(int px) {
  if (px <= kArtworkDrawStep) return kArtworkDrawStep;
  final stepped =
      ((px + kArtworkDrawStep - 1) ~/ kArtworkDrawStep) * kArtworkDrawStep;
  return stepped < kArtworkRungs.last ? stepped : kArtworkRungs.last;
}

/// The same art URL asking for one size rung.
///
/// Built through [Uri] rather than string concatenation because art URLs
/// already carry a `role` for anything but a front cover and a `v` for
/// the cover's version, and a naive `?size=` would strip them.
/// A null [rung] asks for whatever the endpoint has, for the endpoints
/// that hold one rendition (see [isUnsizedArtUrl]).
String sizedArtUrl(String artUrl, int? rung) {
  if (rung == null) return artUrl;
  final uri = Uri.parse(artUrl);
  return uri
      .replace(
        queryParameters: <String, String>{
          ...uri.queryParameters,
          'size': '$rung',
        },
      )
      .toString();
}

/// The name [artUrl]'s cover goes by whatever its version: the URL
/// without its `v` parameter. A new version is the same cover with new
/// bytes, so a picture on screen stays drawn until the new one lands.
/// A station's now-playing art names its song in `v`, and another song
/// is another cover, never drawn under the last one's picture.
String artworkCoverName(String artUrl) {
  final uri = Uri.parse(artUrl);
  if (!uri.queryParameters.containsKey('v') ||
      _nowPlayingArt.hasMatch(uri.path)) {
    return artUrl;
  }
  final rest = <String, String>{...uri.queryParameters}..remove('v');
  final path = artUrl.substring(0, artUrl.indexOf('?'));
  return rest.isEmpty ? path : '$path?${Uri(queryParameters: rest).query}';
}

/// Whether [artUrl] answers one rendition however it is asked.
///
/// Neither radio endpoint has a stored original to scale from, so the
/// contract says `size` on both is accepted and ignored, and the review
/// queue's entry and candidate pictures are one stored rendition too.
/// Asking for a rung anyway splits one identical body across a URL per
/// rung: the dial and the grid draw at different sizes, so that is two
/// fetches of the same bytes, and two decoded copies of them.
bool isUnsizedArtUrl(String artUrl) =>
    _unsizedArt.hasMatch(Uri.parse(artUrl).path);

final RegExp _nowPlayingArt = RegExp(r'/radio/stations/[^/]+/now-playing-art$');

final RegExp _unsizedArt = RegExp(
  r'/radio/stations/[^/]+/(logo|now-playing-art)$'
  r'|/review/queue/[^/]+(/candidates/[^/]+)?/art$',
);

/// The PID an art URL belongs to, or null for a URL that names none.
///
/// Pins are keyed by PID (that is what a download is), while the drawing
/// side only ever has a URL, so this is the bridge between them.
String? artworkPidOf(String artUrl) {
  final match = RegExp(r'/items/([^/?#]+)/art').firstMatch(artUrl);
  return match?.group(1);
}

/// Whether [artUrl] is served by the WaxDeck server this app is signed
/// in to.
///
/// This gates two things that must never happen to a stranger's host: a
/// `size` parameter it does not understand, and the caller's bearer
/// token. Radio station logos are fetched straight from the station
/// (recorded behaviour until the logo proxy lands), so foreign URLs are
/// a real, routine case rather than a defensive one.
bool isWaxDeckUrl(String artUrl, String baseUrl) {
  // A path is same-origin by construction: the web SPA is served by the
  // WaxDeck server itself. Two slashes is not a path - `//host/logo.png`
  // is somebody else's host with the scheme left to the caller, and
  // station logos come from feeds that are free to write one.
  if (artUrl.startsWith('//')) return false;
  if (artUrl.startsWith('/')) return true;
  if (baseUrl.isEmpty) return false;
  final base = baseUrl.replaceAll(RegExp(r'/+$'), '');
  return artUrl == base || artUrl.startsWith('$base/');
}

/// What one artwork fetch answered.
class ArtworkBytes {
  const ArtworkBytes({required this.bytes, required this.etag});

  final Uint8List bytes;

  /// The validator, so the next fetch of the same variant can present it
  /// and be told nothing changed. Empty when the server sent none.
  final String etag;
}

/// Where artwork comes from, for everything that draws it.
///
/// Native and web are genuinely different problems: native must attach a
/// credential the browser attaches for itself, has a disk cache of its
/// own to keep, and has an offline mode to answer; web has a browser
/// cache that is better than anything reimplementable and no offline
/// mode at all. The port is what the screens see either way.
abstract class ArtworkStore {
  /// The server origin, empty on web where art URLs are relative.
  String get baseUrl;

  /// Where to fetch [artUrl] for a draw of [px] physical pixels: a
  /// stranger's is asked for exactly as it was given, ours asks for the
  /// rung that covers it.
  @protected
  String requestUrl(String artUrl, int px) {
    if (!isWaxDeckUrl(artUrl, baseUrl)) return artUrl;
    return sizedArtUrl(
      artUrl,
      isUnsizedArtUrl(artUrl) ? null : artworkRung(px),
    );
  }

  /// How often each URL was evicted: part of the identity of what it is
  /// drawn from, so a cover on screen asks again for the bytes behind a
  /// URL that stayed the same.
  final Map<String, int> _evictions = <String, int>{};

  /// The eviction [artUrl] is drawn under now.
  @protected
  int evictionOf(String artUrl) => _evictions[artUrl] ?? 0;

  /// Draws [artUrl] under a new eviction, and tells a cover of it on
  /// screen to ask again.
  @protected
  void noteEvicted(String artUrl) {
    _evictions[artUrl] = evictionOf(artUrl) + 1;
    _tell([...?_listeners[artUrl]]);
  }

  /// The artwork at [artUrl] ready to paint at [px] physical pixels, or
  /// null when there is no artwork. Null is a real state (fresh imports,
  /// feeds without art), and the design system draws a monogram for it.
  ImageProvider? imageFor(String? artUrl, int px);

  /// What is listening for each cover, by art URL: the covers on
  /// screen, and nothing else. An entry goes with its last listener.
  final Map<String, List<VoidCallback>> _listeners =
      <String, List<VoidCallback>>{};

  /// How many covers something on screen is listening for.
  @visibleForTesting
  int get listening => _listeners.length;

  void _tell(Iterable<VoidCallback> listeners) {
    // A copy: a listener that leaves while it is told changes the list.
    for (final listener in listeners.toList()) {
      listener();
    }
  }

  /// [artUrl] as the design system takes it: a function from the size a
  /// component decides to draw at to a provider for exactly that size.
  WaxArtwork? source(String? artUrl) {
    if (artUrl == null || artUrl.isEmpty) return null;
    return WaxArtwork(
      (int px) => imageFor(artUrl, px),
      cover: artworkCoverName(artUrl),
      replaced: _CoverReplaced(this, artUrl),
    );
  }

  /// The bytes behind [artUrl] at the rung covering [px]. For everything
  /// that needs the image rather than a way to paint it: palette
  /// extraction, a cast device's copy, a share card.
  Future<Uint8List?> bytesFor(String artUrl, int px);

  /// Fetches [artUrl] at the rung covering [px] into whatever cache this
  /// platform has, and decodes nothing. For warming a scroll ahead of
  /// itself: see [ArtworkPrecacher] for why the size is allowed to be a
  /// guess and the decode is not warmed with it.
  Future<void> warm(String artUrl, int px);

  /// Keeps [artUrl] on disk for [pid] until it is unpinned, so a
  /// downloaded item has a cover with the server unreachable. Only while
  /// the device holds a download for [pid] and is not freeing it: a cover
  /// that arrives after that takes itself back. A no-op where there is no
  /// offline mode.
  Future<void> pinForOffline(String pid, String? artUrl);

  /// Drops the pins for [pid] and the files behind them.
  Future<void> unpin(String pid);

  /// Drops exactly the pins listed, each by its size and the instant it
  /// was pinned, with the files behind them, and no others: a cover the
  /// device pinned since is not what was listed and stays. Required of
  /// every store, with no default, so one that keeps pins cannot forget it
  /// and strand covers; one with no offline mode says so with a body that
  /// does nothing.
  Future<void> unpinExact(String pid, List<OwedPin> owed);

  /// Forgets what is held for [artUrl] at every size, for a URL whose
  /// bytes changed under it: a station's logo, which keeps its URL across
  /// an edit. A versioned art URL never needs this: a new cover is a new
  /// URL. A cover on screen drawn from [source] is told once the new
  /// bytes can be asked for, and asks again by itself.
  Future<void> evict(String artUrl);

  /// The catalog moved: where covers are pinned for offline, the pins
  /// whose version moved are fetched again in the background. Nothing
  /// where there are no pins.
  void catalogChanged() {}

  /// The catalog is moving: where covers are pinned for offline, a compare
  /// is owed from now, so a session that ends before [catalogChanged]
  /// leaves it to the next start. Nothing is asked here.
  void catalogMoving() {}

  /// The version of [pid]'s cover the server last named to the pins'
  /// compare, which can run ahead of the pinned bytes while their fetch
  /// waits for the network the download setting allows. Null where none
  /// is known.
  String? servedCoverVersion(String pid) => null;

  /// Pins the cover of each download in [held] at every offline size it
  /// has no pin at: a download pins its cover only as it lands, and a
  /// sign-out drops every pin and keeps the audio. [held] is every
  /// download there is.
  ///
  /// In the background, at the pins' pace, its fetches behind their gate:
  /// each is looked up for the versioned URL of its cover; one with none
  /// costs no fetch, nor another look until the catalog moves. [landed] hears
  /// each pid whose pins were made, fetched again or dropped. Nothing
  /// where there are no pins.
  void pinHeld(Set<String> held, {void Function(String pid)? landed}) {}

  /// Drops every cached and pinned byte. Sign-out: the next account has
  /// no business reading the last one's covers.
  Future<void> forgetEverything();

  void dispose();
}

/// Says when its store evicts one cover.
///
/// Handed out with every [ArtworkStore.source] and costing nothing until
/// something listens: the store keeps a listener, not this. Equal for
/// one cover of one store, so a widget handed another of them on each
/// build does not listen afresh each time.
@immutable
class _CoverReplaced implements Listenable {
  const _CoverReplaced(this._store, this._artUrl);

  final ArtworkStore _store;
  final String _artUrl;

  @override
  void addListener(VoidCallback listener) =>
      (_store._listeners[_artUrl] ??= <VoidCallback>[]).add(listener);

  @override
  void removeListener(VoidCallback listener) {
    final listening = _store._listeners[_artUrl];
    if (listening == null) return;
    listening.remove(listener);
    if (listening.isEmpty) _store._listeners.remove(_artUrl);
  }

  @override
  bool operator ==(Object other) =>
      other is _CoverReplaced &&
      identical(other._store, _store) &&
      other._artUrl == _artUrl;

  @override
  int get hashCode => Object.hash(identityHashCode(_store), _artUrl);
}

/// The store that leans on the platform: sized requests, and the HTTP
/// cache underneath does the rest.
///
/// This is the web build, where the session cookie rides every
/// same-origin request, the browser's own cache is honest about ETag and
/// `Cache-Control` (a versioned art URL is kept for good, any other
/// revalidates), and there is no offline mode to pin for. Native tests
/// use it too: it reaches the network only when something actually
/// paints, which under `flutter test` is a refused request and a
/// monogram.
///
/// Not a native build, ever: `NetworkImage` carries no credential, which
/// is the bug the whole pipeline was built to fix. Native gets
/// `CachedArtworkStore`.
class NetworkArtworkStore extends ArtworkStore {
  NetworkArtworkStore({required this.baseUrl, this.token, Dio? client})
    : _dio = client ?? artworkTransport();

  @override
  final String baseUrl;

  /// The bearer token, read at request time because it rotates. Null on
  /// web, where the credential is an HttpOnly cookie the browser
  /// attaches itself.
  final String? Function()? token;

  final Dio _dio;

  @override
  ImageProvider? imageFor(String? artUrl, int px) {
    if (artUrl == null || artUrl.isEmpty) return null;
    final draw = artworkDrawSize(px);
    return _EvictableArtwork(
      NetworkImage(
        requestUrl(artUrl, draw),
        // Empty wherever the browser is attaching a cookie for us, which
        // is where this store belongs and is what keeps the fast
        // browser-native decode path. Carried anyway, so this class is
        // not one condition away from being the unauthenticated fetch
        // the whole pipeline exists to have got rid of.
        headers: authHeadersFor(artUrl, baseUrl, token),
      ),
      eviction: evictionOf(artUrl),
      width: draw,
      height: draw,
      // Fit, not exact: a portrait book cover bounded on its width alone
      // decodes taller than the box that will hold it.
      policy: ResizeImagePolicy.fit,
      allowUpscaling: false,
    );
  }

  @override
  Future<Uint8List?> bytesFor(String artUrl, int px) async {
    final fetched = await fetchArtwork(
      _dio,
      requestUrl(artUrl, px),
      headers: authHeadersFor(artUrl, baseUrl, token),
    );
    return fetched?.bytes;
  }

  @override
  Future<void> warm(String artUrl, int px) async {
    // The bytes land in the browser's HTTP cache on the way past; there
    // is nothing to hold on to here.
    await bytesFor(artUrl, px);
  }

  @override
  Future<void> pinForOffline(String pid, String? artUrl) async {}

  @override
  Future<void> unpin(String pid) async {}

  @override
  Future<void> unpinExact(String pid, List<OwedPin> owed) async {}

  @override
  Future<void> evict(String artUrl) async {
    // The browser's copy is asked about again first, so the cover told
    // below is answered the new bytes and not the cached ones.
    for (final url in <String>{
      for (final rung in kArtworkRungs) requestUrl(artUrl, rung),
    }) {
      await askArtwork(
        _dio,
        url,
        headers: <String, String>{
          ...authHeadersFor(artUrl, baseUrl, token),
          'Cache-Control': 'no-cache',
        },
      );
    }
    // The whole ladder of decoded copies, every key the URL can be held
    // under, before the cover on screen is told to ask again.
    for (final draw in kArtworkDrawSizes) {
      await imageFor(artUrl, draw)?.evict();
    }
    noteEvicted(artUrl);
  }

  @override
  Future<void> forgetEverything() async {
    dropDecodedArtwork();
  }

  @override
  void dispose() {
    _dio.close(force: true);
  }
}

/// A sized cover that tells apart the evictions of its URL, so an
/// `Image` handed the one after an eviction asks again.
class _EvictableArtwork extends ResizeImage {
  const _EvictableArtwork(
    super.imageProvider, {
    required this.eviction,
    super.width,
    super.height,
    super.policy,
    super.allowUpscaling,
  });

  final int eviction;

  @override
  bool operator ==(Object other) =>
      other is _EvictableArtwork &&
      super == other &&
      other.eviction == eviction;

  @override
  int get hashCode => Object.hash(super.hashCode, eviction);
}

/// Drops every decoded copy from Flutter's own image cache.
///
/// Guarded because sign-out is reachable from a provider-level test,
/// which runs with no painting binding at all - and with nothing
/// decoded to drop.
void dropDecodedArtwork() {
  try {
    PaintingBinding.instance.imageCache.clear();
  } on Error {
    // No binding in this isolate; there is no image cache to clear.
  }
}

/// The bearer header for a WaxDeck URL, and nothing at all for anyone
/// else's: a station logo host must never be handed the caller's token.
Map<String, String> authHeadersFor(
  String artUrl,
  String baseUrl,
  String? Function()? token,
) {
  if (token == null || !isWaxDeckUrl(artUrl, baseUrl)) {
    return const <String, String>{};
  }
  final value = token();
  if (value == null || value.isEmpty) return const <String, String>{};
  return <String, String>{'Authorization': 'Bearer $value'};
}

/// The transport an artwork store fetches over.
///
/// Its own deadlines, tighter than the API client's: a cover is one
/// small image among a screenful, and a request that hangs holds a
/// connection out of a pool the rest of the grid is queueing for. A
/// failure here is a monogram, so a short budget costs nothing.
Dio artworkTransport() => Dio(
  BaseOptions(
    connectTimeout: const Duration(seconds: 10),
    receiveTimeout: const Duration(seconds: 15),
  ),
);

/// What one artwork GET came to.
sealed class ArtworkAnswer {
  const ArtworkAnswer();
}

/// The bytes, and the validator to ask with next time.
final class ArtworkFetched extends ArtworkAnswer {
  const ArtworkFetched(this.art);

  final ArtworkBytes art;
}

/// A 304: the caller's validator still names the server's bytes.
final class ArtworkUnchanged extends ArtworkAnswer {
  const ArtworkUnchanged();
}

/// A 404: the server saying there is nothing here.
final class ArtworkAbsent extends ArtworkAnswer {
  const ArtworkAbsent();
}

/// The server answered with a [status] that gives no cover: a refusal,
/// a failure of its own, or a 200 with nothing in it.
final class ArtworkRefused extends ArtworkAnswer {
  const ArtworkRefused(this.status);

  final int status;

  /// Whether the status is about the session or the server as a whole
  /// and says nothing of this cover: a credential it will not hear, a
  /// request it has no time for, a gateway with nothing behind it.
  bool get ofTheServer =>
      const <int>{401, 408, 429, 502, 503, 504}.contains(status);
}

/// No answer at all: unreachable, cut off, or one that cannot be read.
final class ArtworkUnanswered extends ArtworkAnswer {
  const ArtworkUnanswered();
}

/// One artwork GET, for a caller that tells the answers apart: a pin's
/// fetch keeps the pin it has past a 404 or a cover the server will not
/// give, and stops its pass for a server that did not answer.
Future<ArtworkAnswer> askArtwork(
  Dio dio,
  String url, {
  Map<String, String> headers = const <String, String>{},
  String? ifNoneMatch,
}) async {
  try {
    final response = await dio.get<List<int>>(
      url,
      options: Options(
        responseType: ResponseType.bytes,
        headers: <String, String>{
          ...headers,
          if (ifNoneMatch != null && ifNoneMatch.isNotEmpty)
            'If-None-Match': ifNoneMatch,
        },
        // Every status is an answer: which one is the caller's to read.
        validateStatus: (int? status) => true,
      ),
    );
    final status = response.statusCode;
    if (status == null) return const ArtworkUnanswered();
    if (status == 404) return const ArtworkAbsent();
    if (status == 304) return const ArtworkUnchanged();
    final body = response.data;
    if (status != 200 || body == null || body.isEmpty) {
      return ArtworkRefused(status);
    }
    return ArtworkFetched(
      ArtworkBytes(
        bytes: Uint8List.fromList(body),
        etag: response.headers.value('etag') ?? '',
      ),
    );
  } catch (_) {
    // Everything, not just DioException: dio casts the response body
    // outside its own error wrapping, so a body that is not what was
    // asked for arrives as a plain TypeError. This is called from
    // background work nobody is awaiting - a warm-ahead, a pin beside a
    // download - where an escaping error is an unhandled one, and the
    // answer to every failure here is the same anyway: no bytes, and the
    // monogram that is already the drawn state for a cover there is none
    // of.
    return const ArtworkUnanswered();
  }
}

/// One artwork GET. Answers null for a 304 (the caller already has these
/// bytes) and for any failure, which is always drawable: a missing cover
/// is a monogram, not an error dialog.
Future<ArtworkBytes?> fetchArtwork(
  Dio dio,
  String url, {
  Map<String, String> headers = const <String, String>{},
  String? ifNoneMatch,
}) async {
  final answer = await askArtwork(
    dio,
    url,
    headers: headers,
    ifNoneMatch: ifNoneMatch,
  );
  return answer is ArtworkFetched ? answer.art : null;
}
