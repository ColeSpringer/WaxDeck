import 'dart:async';
import 'dart:convert';

import 'package:dio/dio.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/artwork/artwork_precache.dart';
import 'package:waxdeck/src/artwork/artwork_providers.dart';
import 'package:waxdeck/src/artwork/artwork_store.dart';
import 'package:waxdeck_data/waxdeck_data.dart' show OwedPin;
import 'package:waxdeck_ui/waxdeck_ui.dart';

const _base = 'http://deck.local:4420';
const _art = '$_base/api/v1/items/tr-01JZX5N8QW3F4V9T2B7KD3M9R6/art';
const _other = '$_base/api/v1/items/al-01JZX5N8QW3F4V9T2B7KD3M9R7/art';
const _station = 'https://logos.example.net/coastal-fm.png';

void main() {
  // PaintingBinding, for the eviction test: these are plain tests, so
  // nothing else brings a binding up.
  TestWidgetsFlutterBinding.ensureInitialized();

  group('size rungs', () {
    test('a draw takes the smallest rung that covers it', () {
      expect(artworkRung(1), 64);
      expect(artworkRung(64), 64);
      expect(artworkRung(65), 128);
      expect(artworkRung(336), 512);
      expect(artworkRung(512), 512);
    });

    test('anything past the ladder takes the top rung, never a smaller '
        'one', () {
      // Upscaled artwork is visibly soft, and artwork is the surface
      // people look at.
      expect(artworkRung(1025), 1024);
      expect(artworkRung(4000), 1024);
    });

    test('a draw is decoded at a stepped size, so near-equal draws share '
        'one copy', () {
      // Flutter's cache holds one decoded copy per size, and a hero
      // measured from the window is a different size every frame of a
      // resize. Rounded up, never down: a copy decoded smaller than the
      // box it fills is soft.
      expect(artworkDrawSize(1), 32);
      expect(artworkDrawSize(200), 224);
      expect(artworkDrawSize(206), 224);
      expect(artworkDrawSize(224), 224);
      expect(artworkDrawSize(336), 352);
    });

    test('no draw is decoded larger than the largest rung fetched', () {
      expect(artworkDrawSize(1024), 1024);
      expect(artworkDrawSize(4000), 1024);
      expect(kArtworkDrawSizes.last, 1024);
      expect(kArtworkDrawSizes.first, 32);
    });

    test('stepping a draw never changes what is fetched for it', () {
      // The rungs are multiples of the step, so rounding a draw up
      // cannot push it past the rung that covers it.
      for (var px = 1; px <= 1200; px++) {
        expect(
          artworkRung(artworkDrawSize(px)),
          artworkRung(px),
          reason: '$px px',
        );
      }
    });

    test('every size a decode can be keyed at is on the ladder', () {
      // What makes eviction exact without any bookkeeping.
      for (var px = 1; px <= 1200; px += 7) {
        expect(kArtworkDrawSizes, contains(artworkDrawSize(px)));
      }
    });

    test('a size parameter joins the query rather than replacing it', () {
      expect(sizedArtUrl('$_art?role=back', 256), '$_art?role=back&size=256');
      expect(sizedArtUrl(_art, 64), '$_art?size=64');
    });

    // A station logo has no stored original to scale from, so `size` there
    // is accepted and ignored. Asking for a rung anyway splits one
    // identical body across a URL per rung.
    test('an endpoint with one rendition is asked for without a size', () {
      const logo = '/api/v1/radio/stations/rs-01JZX5N8QW3F4V9T2B7KD3M9R6/logo';
      expect(isUnsizedArtUrl(logo), isTrue);
      expect(isUnsizedArtUrl('$logo?v=3'), isTrue);
      expect(isUnsizedArtUrl(_art), isFalse);
      expect(sizedArtUrl(logo, null), logo);
    });

    // The review picture endpoints return one 256 px picture whatever
    // `size` says, so a queue row and its entry pane share one URL.
    test('the review pictures are one rendition, asked for without a size', () {
      const entry = '/api/v1/review/queue/rv-01JZX5N8QW3F4V9T2B7KD3M9R6/art';
      const candidate =
          '/api/v1/review/queue/rv-01JZX5N8QW3F4V9T2B7KD3M9R6'
          '/candidates/8a6e1a5c-3f0b-4e2d-9c71-5b4d2e8f0a13/art';
      for (final url in [entry, candidate]) {
        expect(isUnsizedArtUrl(url), isTrue, reason: url);
        expect(isUnsizedArtUrl('$url?v=9f2c4e1ab07d'), isTrue, reason: url);
        expect(sizedArtUrl(url, null), url);
        // A new version is the same slot with a new picture.
        expect(
          artworkCoverName('$url?v=aaaa'),
          artworkCoverName('$url?v=bbbb'),
        );
      }
      expect(isUnsizedArtUrl(_art), isFalse);
      expect(sizedArtUrl(_art, 256), '$_art?size=256');
    });

    test('a URL keeps its own version beside the size', () {
      // The server mints a cover's version into its art URL, and a
      // station's now-playing cover is named by a key in the same
      // parameter: either names the bytes.
      const playing =
          '/api/v1/radio/stations/rs-01JZX5N8QW3F4V9T2B7KD3M9R6'
          '/now-playing-art?v=0123abcd';
      expect(sizedArtUrl(playing, null), playing);
      expect(sizedArtUrl('$_art?v=k', 64), '$_art?v=k&size=64');
      expect(
        sizedArtUrl('$_art?role=back&v=k', 256),
        '$_art?role=back&v=k&size=256',
      );
    });

    test('a cover is named without its version, so a new version keeps '
        'the picture drawn until its own lands', () {
      expect(
        artworkCoverName('$_art?v=aaaa'),
        artworkCoverName('$_art?v=bbbb'),
      );
      expect(artworkCoverName('$_art?v=aaaa'), _art);
      expect(
        artworkCoverName('$_art?role=back&v=k'),
        artworkCoverName('$_art?role=back&v=j'),
      );
      expect(
        artworkCoverName('$_art?role=back&v=k'),
        isNot(artworkCoverName('$_art?v=k')),
      );
      expect(
        artworkCoverName('$_other?v=k'),
        isNot(artworkCoverName('$_art?v=k')),
      );
    });

    test(
      'a station\'s now-playing art names its song where a cover names '
      'its version, so the next song never shows the last one\'s picture',
      () {
        const playing =
            '/api/v1/radio/stations/rs-01JZX5N8QW3F4V9T2B7KD3M9R6'
            '/now-playing-art';
        expect(
          artworkCoverName('$playing?v=first'),
          isNot(artworkCoverName('$playing?v=second')),
        );
        expect(artworkCoverName('$playing?v=first'), '$playing?v=first');
      },
    );

    test('an art URL names the item it belongs to, which is how a pin is '
        'found', () {
      expect(artworkPidOf(_art), 'tr-01JZX5N8QW3F4V9T2B7KD3M9R6');
      expect(artworkPidOf('$_art?size=256'), 'tr-01JZX5N8QW3F4V9T2B7KD3M9R6');
      expect(artworkPidOf(_station), isNull);
    });
  });

  group('whose URL it is', () {
    test('relative URLs are ours: the SPA is served by the server', () {
      expect(isWaxDeckUrl('/api/v1/items/tr-1/art', ''), isTrue);
      expect(isWaxDeckUrl('/api/v1/items/tr-1/art', _base), isTrue);
    });

    test('absolute URLs are ours only under the configured origin', () {
      expect(isWaxDeckUrl(_art, _base), isTrue);
      expect(isWaxDeckUrl(_art, '$_base/'), isTrue);
      expect(isWaxDeckUrl(_station, _base), isFalse);
      // A host whose name starts with ours is a different host.
      expect(isWaxDeckUrl('${_base}x/api/v1/items/tr-1/art', _base), isFalse);
      // On web, absolute means somebody else's.
      expect(isWaxDeckUrl(_station, ''), isFalse);
    });

    test('a protocol-relative URL is somebody else, not a path', () {
      // `//host/logo.png` starts with a slash and is not ours: it is a
      // foreign host with the scheme left to the caller, and station
      // logos come from feeds that are free to write one. Reading it as
      // same-origin would hand that host the bearer token.
      expect(isWaxDeckUrl('//cdn.example.net/logo.png', ''), isFalse);
      expect(isWaxDeckUrl('//cdn.example.net/logo.png', _base), isFalse);
      expect(
        authHeadersFor('//cdn.example.net/logo.png', _base, () => 'secret'),
        isEmpty,
      );
    });

    test('a station host is never handed the caller token', () {
      // Radio logos are fetched straight from the station until the
      // proxy lands, so this is a routine path, and a bearer token on it
      // would be handing an arbitrary host the session.
      String? token() => 'secret-token';
      expect(authHeadersFor(_art, _base, token), <String, String>{
        'Authorization': 'Bearer secret-token',
      });
      expect(authHeadersFor(_station, _base, token), isEmpty);
      expect(authHeadersFor(_art, _base, null), isEmpty);
      expect(authHeadersFor(_art, _base, () => null), isEmpty);
    });
  });

  group('the network store', () {
    late NetworkArtworkStore store;
    late _FakeAdapter server;

    setUp(() {
      server = _FakeAdapter(const <String, _Reply>{});
      store = NetworkArtworkStore(
        baseUrl: _base,
        client: Dio()..httpClientAdapter = server,
      );
    });
    tearDown(() => store.dispose());

    test('no URL is no artwork, which is a state and not a failure', () {
      expect(store.imageFor(null, 128), isNull);
      expect(store.imageFor('', 128), isNull);
      expect(store.source(null), isNull);
      expect(store.source(''), isNull);
    });

    test('the artwork handed to a cover names it without its version', () {
      expect(store.source('$_art?v=aaaa')!.cover, _art);
      expect(
        store.source('$_art?v=aaaa')!.cover,
        store.source('$_art?v=bbbb')!.cover,
      );
    });

    test('a draw asks the server for the rung and decodes to the draw', () {
      final image = store.imageFor(_art, 336)! as ResizeImage;
      expect((image.imageProvider as NetworkImage).url, '$_art?size=512');
      // Decoded to what will be painted, not to what was fetched: the
      // rung above holds four times the pixels the screen shows.
      expect(image.width, 352);
      expect(image.height, 352);
      expect(image.policy, ResizeImagePolicy.fit);
      expect(image.allowUpscaling, isFalse);
    });

    test('two draws of the same cover at the same size are one cache '
        'entry', () {
      expect(store.imageFor(_art, 128), store.imageFor(_art, 128));
      expect(store.imageFor(_art, 128), isNot(store.imageFor(_art, 256)));
    });

    test('two draws a few pixels apart are one cache entry too', () {
      // A fractional grid extent, a window mid-resize: the same cover at
      // 200 and 206 is one decoded copy, not two.
      expect(store.imageFor(_art, 200), store.imageFor(_art, 206));
    });

    test('evicting a URL drops it at every size it could be held '
        'at', () async {
      // A station's logo keeps its URL across an edit, so nothing else
      // would notice. Nothing is remembered to make this work: the keys
      // are made of a ladder, and this walks it.
      final drawn = <ImageProvider>[
        store.imageFor(_art, 48)!,
        store.imageFor(_art, 200)!,
        store.imageFor(_art, 336)!,
      ];
      final cache = PaintingBinding.instance.imageCache;
      final keys = <Object>[
        for (final image in drawn)
          await image.obtainKey(ImageConfiguration.empty),
      ];
      for (final key in keys) {
        // A load that never lands: the cache holds it as pending, which
        // is a cache entry as far as eviction is concerned and needs no
        // decoded bitmap to stand up.
        cache.putIfAbsent(
          key,
          () => OneFrameImageStreamCompleter(Completer<ImageInfo>().future),
        );
        expect(cache.containsKey(key), isTrue);
      }

      await store.evict(_art);

      for (final key in keys) {
        expect(cache.containsKey(key), isFalse);
      }
    });

    // The logo endpoint keeps a day of freshness, and its URL does not
    // move with an edit: the browser's copy is asked about again before
    // the cover on screen asks for it.
    test('evicting a URL asks the browser\'s copy again, then hands the '
        'cover on screen a provider it has not drawn', () async {
      const logo =
          '$_base/api/v1/radio/stations/rs-01JZX5N8QW3F4V9T2B7KD3M9R6/logo';
      final before = store.imageFor(logo, 128);
      final told = <String>[];
      store.source(logo)!.replaced!.addListener(() => told.add('told'));

      await store.evict(logo);

      expect(server.asked, [(url: logo, cacheControl: 'no-cache')]);
      expect(told, ['told']);
      expect(store.imageFor(logo, 128), isNot(before));
      expect(store.imageFor(_art, 128), store.imageFor(_art, 128));
    });

    test('a credential rides the image request, not just the byte '
        'fetch', () {
      // Web hands this an empty map (the browser attaches a cookie), and
      // that is what keeps the browser-native decode path. Native is
      // never given this store - but if it were, it would authenticate
      // rather than paint monograms over a whole library.
      final authed = NetworkArtworkStore(
        baseUrl: _base,
        token: () => 'secret-token',
      );
      addTearDown(authed.dispose);
      final image = authed.imageFor(_art, 128)! as ResizeImage;
      expect((image.imageProvider as NetworkImage).headers, <String, String>{
        'Authorization': 'Bearer secret-token',
      });
      expect(
        ((authed.imageFor(_station, 96)! as ResizeImage).imageProvider
                as NetworkImage)
            .headers,
        isEmpty,
      );
    });

    test('a foreign logo is fetched as it was given', () {
      final image = store.imageFor(_station, 96)! as ResizeImage;
      // No size parameter: a station host owes us no thumbnail API.
      expect((image.imageProvider as NetworkImage).url, _station);
      expect(image.width, 96);
    });

    test('the source hands the design system a function of the size', () {
      final source = store.source(_art)!;
      final image = source(64)! as ResizeImage;
      expect((image.imageProvider as NetworkImage).url, '$_art?size=64');
    });

    test('there is nothing to pin where there is no offline mode', () async {
      await store.pinForOffline('tr-1', _art);
      await store.unpin('tr-1');
    });
  });

  group('covers on screen', () {
    test('are told of their own URL evicted, and of no other', () {
      final probe = _StoreProbe();
      final told = <String>[];
      void art() => told.add('art');
      void other() => told.add('other');
      probe.source(_art)!.replaced!.addListener(art);
      probe.source(_other)!.replaced!.addListener(other);

      probe.evicted(_art);
      expect(told, ['art']);

      // Another handle on the same cover takes the same listener away.
      probe.source(_art)!.replaced!.removeListener(art);
      probe.source(_other)!.replaced!.removeListener(other);
      expect(probe.listening, 0);
      probe.evicted(_art);
      expect(told, hasLength(1));
    });

    test('that leave while they are being told do not upset the telling', () {
      final probe = _StoreProbe();
      final told = <String>[];
      final replaced = probe.source(_art)!.replaced!;
      void last() => told.add('last');
      void first() {
        told.add('first');
        replaced.removeListener(first);
        replaced.removeListener(last);
      }

      replaced
        ..addListener(first)
        ..addListener(last);
      probe.evicted(_art);
      // Both were on screen when the telling began.
      expect(told, ['first', 'last']);
      expect(probe.listening, 0);
    });
  });

  group('warming a scroll ahead', () {
    test('warms what it is given, skipping the items with no art', () async {
      final store = _RecordingStore();
      ArtworkPrecacher().warmAhead(
        store: store,
        urls: <String?>['c', null, 'd'],
        px: 300,
      );
      await _settled();
      expect(store.warmed, <String>['c', 'd']);
      expect(store.pixels, <int>[300, 300]);
    });

    test(
      'a scroll still going warms nothing, and warms once it rests',
      () async {
        // A mouse wheel ends a scroll at every notch, so a fast wheel
        // reports a stop every few dozen milliseconds. Only where it came
        // to rest is worth fetching.
        final store = _RecordingStore();
        final precacher = ArtworkPrecacher();
        for (final notch in <String>['a', 'b', 'c']) {
          precacher.warmAhead(store: store, urls: <String?>[notch], px: 64);
          await pumpEventQueue();
        }
        expect(store.warmed, isEmpty);
        await _settled();
        expect(store.warmed, <String>['c']);
      },
    );

    test('a precacher disposed while a scroll rests warms nothing', () async {
      final store = _RecordingStore();
      ArtworkPrecacher()
        ..warmAhead(store: store, urls: <String?>['a'], px: 64)
        ..dispose();
      await _settled();
      expect(store.warmed, isEmpty);
    });

    test('a later scroll supersedes the run in flight', () async {
      final store = _RecordingStore(gate: true);
      final precacher = ArtworkPrecacher();
      precacher.warmAhead(
        store: store,
        urls: <String?>['a', 'b', 'c', 'd', 'e', 'f'],
        px: 64,
      );
      await _settled();
      precacher.warmAhead(store: store, urls: <String?>['x', 'y'], px: 64);
      store.release();
      await _settled();
      // The first run got no further than the batch it was blocked on:
      // where the scroll stopped last is the better guess, and the rest
      // of the old window is never asked for.
      expect(store.warmed, <String>['a', 'b', 'c', 'x', 'y']);
    });

    test('a disposed precacher stops warming', () async {
      final store = _RecordingStore(gate: true);
      final precacher = ArtworkPrecacher();
      precacher.warmAhead(
        store: store,
        urls: <String?>['a', 'b', 'c', 'd', 'e', 'f'],
        px: 64,
      );
      await _settled();
      precacher.dispose();
      store.release();
      await pumpEventQueue();
      expect(store.warmed, <String>['a', 'b', 'c']);
    });

    test('a store that throws does not take the warm loop with it', () async {
      // Nothing awaits the loop, so an escaping error is an unhandled
      // one.
      final store = _RecordingStore(throws: true);
      ArtworkPrecacher().warmAhead(
        store: store,
        urls: <String?>['a', 'b', 'c', 'd'],
        px: 64,
      );
      await _settled();
      expect(store.warmed, <String>['a', 'b', 'c', 'd']);
    });
  });

  group('image cache bounds', () {
    test('every platform gets an explicit bound, and a phone the '
        'tightest', () {
      final phone = artworkImageCacheBounds(
        web: false,
        platform: TargetPlatform.android,
      );
      final desktop = artworkImageCacheBounds(
        web: false,
        platform: TargetPlatform.linux,
      );
      final web = artworkImageCacheBounds(
        web: true,
        platform: TargetPlatform.linux,
      );
      expect(phone.$1, lessThan(desktop.$1));
      expect(web.$1, lessThan(desktop.$1));
      // The framework default is 100 MB for every platform alike, which
      // is the number this exists to stop being.
      expect(<int>[phone.$1, desktop.$1, web.$1], isNot(contains(100)));
    });
  });

  group('fetching', () {
    test('a 304 answers nothing: the caller already has these bytes', () async {
      final dio = _fakeDio(<String, _Reply>{
        '$_art?size=256': const _Reply(status: 304),
      });
      expect(await fetchArtwork(dio, '$_art?size=256'), isNull);
    });

    test(
      'a fetch answers the bytes and the validator to re-ask with',
      () async {
        final dio = _fakeDio(<String, _Reply>{
          '$_art?size=256': _Reply(
            status: 200,
            body: Uint8List.fromList(utf8.encode('cover')),
            etag: '"abc-256"',
          ),
        });
        final fetched = await fetchArtwork(dio, '$_art?size=256');
        expect(utf8.decode(fetched!.bytes), 'cover');
        expect(fetched.etag, '"abc-256"');
      },
    );

    test('an unreachable server is a monogram, not an exception', () async {
      final dio = _fakeDio(const <String, _Reply>{});
      expect(await fetchArtwork(dio, '$_art?size=256'), isNull);
    });
  });
}

/// Past the rest a scroll needs before its warm starts, and the warm's
/// own work done.
Future<void> _settled() async {
  await Future<void>.delayed(
    ArtworkPrecacher.settle + const Duration(milliseconds: 50),
  );
  await pumpEventQueue();
}

/// Reaches the base store's bookkeeping, which is protected because
/// only a store implementation has any business recording an eviction.
class _StoreProbe extends ArtworkStore {
  @override
  String get baseUrl => '';

  void evicted(String artUrl) => noteEvicted(artUrl);

  @override
  ImageProvider? imageFor(String? artUrl, int px) => null;

  @override
  Future<Uint8List?> bytesFor(String artUrl, int px) async => null;

  @override
  Future<void> warm(String artUrl, int px) async {}

  @override
  Future<void> pinForOffline(String pid, String? artUrl) async {}

  @override
  Future<void> unpin(String pid) async {}

  @override
  Future<void> unpinExact(String pid, List<OwedPin> owed) async {}

  @override
  Future<void> evict(String artUrl) async {}

  @override
  Future<void> forgetEverything() async {}

  @override
  void dispose() {}
}

/// A store that records what it was asked to warm, and can be made to
/// block on the first request so a second run can overtake it.
class _RecordingStore extends ArtworkStore {
  _RecordingStore({bool gate = false, this.throws = false})
    : _gate = gate ? Completer<void>() : null;

  final Completer<void>? _gate;
  final bool throws;
  final List<String> warmed = <String>[];
  final List<int> pixels = <int>[];

  @override
  String get baseUrl => '';

  void release() => _gate?.complete();

  @override
  Future<void> warm(String artUrl, int px) async {
    warmed.add(artUrl);
    pixels.add(px);
    if (_gate != null && !_gate.isCompleted) await _gate.future;
    if (throws) throw StateError('the cache is on fire');
  }

  @override
  ImageProvider? imageFor(String? artUrl, int px) => null;

  @override
  Future<Uint8List?> bytesFor(String artUrl, int px) async => null;

  @override
  Future<void> pinForOffline(String pid, String? artUrl) async {}

  @override
  Future<void> unpin(String pid) async {}

  @override
  Future<void> unpinExact(String pid, List<OwedPin> owed) async {}

  @override
  Future<void> evict(String artUrl) async {}

  @override
  Future<void> forgetEverything() async {}

  @override
  void dispose() {}
}

class _Reply {
  const _Reply({required this.status, this.body, this.etag});

  final int status;
  final Uint8List? body;
  final String? etag;
}

Dio _fakeDio(Map<String, _Reply> replies) =>
    Dio()..httpClientAdapter = _FakeAdapter(replies);

/// Answers the canned replies and refuses everything else, standing in
/// for a server that is not there, and records what it was asked.
class _FakeAdapter implements HttpClientAdapter {
  _FakeAdapter(this.replies);

  final Map<String, _Reply> replies;

  final asked = <({String url, String? cacheControl})>[];

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    asked.add((
      url: options.uri.toString(),
      cacheControl: options.headers['Cache-Control'] as String?,
    ));
    final reply = replies[options.uri.toString()];
    if (reply == null) {
      throw DioException.connectionError(
        requestOptions: options,
        reason: 'no route to host',
      );
    }
    return ResponseBody.fromBytes(
      reply.body ?? Uint8List(0),
      reply.status,
      headers: <String, List<String>>{
        if (reply.etag != null) 'etag': <String>[reply.etag!],
      },
    );
  }

  @override
  void close({bool force = false}) {}
}
