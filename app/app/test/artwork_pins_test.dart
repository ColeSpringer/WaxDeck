import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:dio/dio.dart';
import 'package:flutter_cache_manager/flutter_cache_manager.dart'
    show CacheManager, HttpExceptionWithStatus;
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:path/path.dart' as p;
import 'package:waxdeck/src/artwork/artwork_providers.dart'
    show pinRefreshGate, serverReachable;
import 'package:waxdeck/src/artwork/artwork_store.dart'
    show kOfflineArtworkRungs;
import 'package:waxdeck/src/artwork/artwork_store_io.dart';
import 'package:waxdeck/src/connectivity/connectivity_port.dart';
import 'package:waxdeck/src/providers.dart' show connectivityProvider;
import 'package:waxdeck/src/settings/client_prefs.dart'
    show downloadsOnWifiOnlyProvider;
import 'package:waxdeck/src/sync/sync_binder.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'artwork_fixtures.dart';
import 'fakes.dart';

const _base = 'http://deck.local:4420';
const _pid = 'tr-01JZX5N8QW3F4V9T2B7KD3M9R6';
const _art = '$_base/api/v1/items/$_pid/art';
const _station = 'https://logos.example.net/coastal-fm.png';

/// The reach the app hands its store.
final _reach = Provider<bool Function()>(serverReachable);

/// The gate the app hands its store.
final _appGate = Provider<TransferGate>(pinRefreshGate);

/// The native store, in a directory of its own.
///
/// The disk cache is stubbed and nothing else is: files are really
/// written, the pin rows are a real database, and the fetches the server
/// does not answer fail the way an unreachable server fails. The cache
/// is stubbed because what these tests are about is the layers under it
/// what draws when it cannot answer - and because the real one opens
/// its own store asynchronously, which races a temporary directory being
/// taken away at the end of a test.
void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  late Directory temp;
  late MirrorDatabase db;
  late DriftArtworkPinStore pins;
  late FakeArtServer server;
  late CachedArtworkStore store;

  setUp(() async {
    temp = await Directory.systemTemp.createTemp('waxdeck-artwork');
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(
          const MethodChannel('plugins.flutter.io/path_provider'),
          (MethodCall call) async => temp.path,
        );
    db = inMemoryMirrorDatabase();
    // A cover is only pinned for an item the device has downloaded.
    await db
        .into(db.downloadRecords)
        .insert(
          DownloadRecordsCompanion.insert(
            pid: _pid,
            fileIndex: 0,
            essenceHash: 'essence',
            etag: '1-1',
            fileName: 'track.flac',
            localPath: '/downloads/track.flac',
            sizeBytes: 1024,
            state: 'complete',
          ),
        );
    pins = DriftArtworkPinStore(db);
    server = FakeArtServer();
    store = CachedArtworkStore(
      baseUrl: _base,
      pins: pins,
      token: () => 'secret-token',
      client: Dio()..httpClientAdapter = server,
      pinDirectory: temp,
      cache: FakeArtCache(),
      reachable: () => true,
    );
  });

  tearDown(() async {
    store.dispose();
    await db.close();
    await temp.delete(recursive: true);
  });

  test('downloading an item keeps a cover big enough for a player and one '
      'for a grid', () async {
    server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
    server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');

    await store.pinForOffline(_pid, _art);

    final held = await pins.pinsFor(_pid);
    expect(held.map((p) => p.sizePx), <int>[1024, 256]);
    expect(held.first.etag, '"cover-1024"');
    expect(held.first.artUrl, _art);
    expect(File(held.first.localPath).readAsStringSync(), 'hero bytes');
    expect(File(held.last.localPath).readAsStringSync(), 'cell bytes');
    // Written through a temporary and renamed, so nothing is left half
    // written under a name a pin row points at.
    expect(
      temp
          .listSync()
          .map((e) => p.basename(e.path))
          .where((name) => name.endsWith('.part')),
      isEmpty,
    );
    // The credential goes with the request. A native build that fetched
    // artwork without one is the bug this store exists to fix.
    expect(server.headersFor('$_art?size=1024')['Authorization'], [
      'Bearer secret-token',
    ]);
  });

  test(
    're-pinning presents the validator and keeps the bytes it has',
    () async {
      server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
      server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');
      await store.pinForOffline(_pid, _art);

      server.serveNotModified('$_art?size=1024');
      server.serveNotModified('$_art?size=256');
      await store.pinForOffline(_pid, _art);

      expect(server.headersFor('$_art?size=1024')['If-None-Match'], [
        '"cover-1024"',
      ]);
      final held = await pins.pinsFor(_pid);
      expect(held, hasLength(2));
      expect(held.first.etag, '"cover-1024"');
      expect(File(held.first.localPath).readAsStringSync(), 'hero bytes');
    },
  );

  test(
    'a pin whose file is gone is fetched again rather than revalidated',
    () async {
      server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
      server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');
      await store.pinForOffline(_pid, _art);
      File((await pins.pinsFor(_pid)).first.localPath).deleteSync();

      server.serve('$_art?size=1024', 'hero again', etag: '"cover-1024b"');
      await store.pinForOffline(_pid, _art);

      // No validator: presenting one against bytes that are gone would
      // answer 304 and leave the row pointing at nothing.
      expect(
        server.headersFor('$_art?size=1024').containsKey('If-None-Match'),
        isFalse,
      );
      final held = await pins.pinsFor(_pid);
      expect(File(held.first.localPath).readAsStringSync(), 'hero again');
    },
  );

  test('with the server unreachable, a pinned cover is what draws', () async {
    server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
    server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');
    await store.pinForOffline(_pid, _art);

    // Nothing answers now: the cache has never seen this item, and the
    // fetch behind it fails. The pin is the only copy there is.
    final drawn = await store.bytesFor(_art, 300);
    expect(utf8.decode(drawn!), 'hero bytes');

    // A small draw takes the small pin: the point of keeping two.
    expect(utf8.decode((await store.bytesFor(_art, 100))!), 'cell bytes');
    // A draw bigger than anything pinned takes the biggest there is.
    expect(utf8.decode((await store.bytesFor(_art, 2000))!), 'hero bytes');
  });

  group('out of reach', () {
    var reach = false;
    late FakeArtCache cache;
    late CachedArtworkStore away;

    setUp(() async {
      server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
      server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');
      await store.pinForOffline(_pid, _art);
      server.requested.clear();
      reach = false;
      cache = FakeArtCache();
      away = CachedArtworkStore(
        baseUrl: _base,
        pins: pins,
        token: () => 'secret-token',
        client: Dio()..httpClientAdapter = server,
        pinDirectory: temp,
        cache: cache,
        reachable: () => reach,
      );
    });
    tearDown(() => away.dispose());

    test('a pinned cover is read from its pin and nothing is asked', () async {
      expect(utf8.decode((await away.bytesFor(_art, 300))!), 'hero bytes');
      expect(utf8.decode((await away.bytesFor(_art, 100))!), 'cell bytes');
      // A fetch nobody can answer only holds the row on its placeholder
      // for as long as the connect hangs.
      expect(cache.asked, isEmpty, reason: "not even the disk cache's fetch");
      expect(server.requested, isEmpty);
    });

    test('a cached copy of the size asked for is what draws, ahead of the '
        'pin, and nothing is asked', () async {
      // Fetched since the pin was last refreshed, so the newer of the two.
      await cache.hold('$_art?size=512', utf8.encode('fetched since'));

      expect(utf8.decode((await away.bytesFor(_art, 300))!), 'fetched since');
      // No copy at this rung: the pin.
      expect(utf8.decode((await away.bytesFor(_art, 100))!), 'cell bytes');
      expect(cache.asked, isEmpty);
      expect(server.requested, isEmpty);
    });

    test('a pin that cannot be read leaves the draw to the fetch', () async {
      final unread = CachedArtworkStore(
        baseUrl: _base,
        pins: _UnreadablePinStore(pins),
        client: Dio()..httpClientAdapter = server,
        pinDirectory: temp,
        cache: cache,
        reachable: () => reach,
      );
      addTearDown(unread.dispose);
      cache.serve('$_art?size=512', utf8.encode('fetched'));

      expect(utf8.decode((await unread.bytesFor(_art, 300))!), 'fetched');
      expect(cache.asked, ['$_art?size=512']);
    });

    test('the native factory hands the store its reach', () async {
      final made = createArtworkStore(
        baseUrl: _base,
        pins: pins,
        reachable: () => reach,
        cache: cache,
      );
      addTearDown(made.dispose);

      expect(made, isA<CachedArtworkStore>());
      expect(utf8.decode((await made.bytesFor(_art, 300))!), 'hero bytes');
      expect(cache.asked, isEmpty);
      reach = true;
      await made.bytesFor(_art, 300);
      expect(cache.asked, ['$_art?size=512']);
    });

    test('a summary hydrated after the server moved address names this '
        'one: its pin draws, and in reach this server is asked', () async {
      await db
          .into(db.mirrorItems)
          .insert(
            MirrorItemsCompanion.insert(
              pid: _pid,
              ulid: _pid.substring(3),
              mediaType: 'music',
              title: 'Salt Harbour',
              durationMs: 60000,
              sortKey: 'salt harbour',
            ),
          );
      // Pinned while the server was at another address.
      for (final pin in await pins.pinsFor(_pid)) {
        await pins.put(
          ArtworkPinRecord(
            pid: pin.pid,
            sizePx: pin.sizePx,
            artUrl: 'http://old.local:4420/api/v1/items/$_pid/art',
            etag: pin.etag,
            localPath: pin.localPath,
            sizeBytes: pin.sizeBytes,
            pinnedAt: pin.pinnedAt,
          ),
        );
      }

      final item = await mirrorItemByPid(
        db,
        _pid,
        artUrlFor: (pid) => '$_base/api/v1/items/$pid/art',
      );
      expect(item!.artUrl, _art);
      expect(
        utf8.decode((await away.bytesFor(item.artUrl!, 300))!),
        'hero bytes',
      );
      expect(cache.asked, isEmpty);
      reach = true;
      await away.bytesFor(item.artUrl!, 300);
      expect(cache.asked, ['$_art?size=512']);
      expect(server.requested, isEmpty, reason: 'nothing of the old address');
    });

    test('a warm ahead of a scroll asks nothing either', () async {
      // The disk cache fetches a few at a time, so warms hung on a server
      // nobody can reach would hold up the draws behind them.
      await away.warm(_art, 300);
      await away.warm(
        '$_base/api/v1/items/tr-01JZX5N8QW3F4V9T2B7KDOTHER1/art',
        300,
      );
      expect(cache.asked, isEmpty);
    });

    test('in reach, the network is asked first and the pin is what is left '
        'when it cannot answer', () async {
      reach = true;
      expect(utf8.decode((await away.bytesFor(_art, 300))!), 'hero bytes');
      expect(cache.asked, ['$_art?size=512']);
    });

    test('an item with nothing pinned is asked for as before', () async {
      const other = '$_base/api/v1/items/tr-01JZX5N8QW3F4V9T2B7KDOTHER1/art';
      expect(await away.bytesFor(other, 300), isNull);
      expect(cache.asked, ['$other?size=512']);
    });

    test('a cold start, before the first connect has answered, is out of '
        'reach', () async {
      final sync = SyncEngine(
        db: db,
        repository: FakeRepository(),
        channelFactory: _UnansweredChannel.new,
      );
      addTearDown(sync.dispose);
      final container = appContainer(sync: sync, mirror: db);
      addTearDown(container.dispose);
      final reachable = container.read(_reach);
      final cold = CachedArtworkStore(
        baseUrl: _base,
        pins: pins,
        client: Dio()..httpClientAdapter = server,
        pinDirectory: temp,
        cache: cache,
        reachable: reachable,
      );
      addTearDown(cold.dispose);

      expect(reachable(), isFalse, reason: 'the engine has not started');
      await sync.start();
      expect(sync.current.connection, SyncConnection.connecting);
      expect(reachable(), isFalse);
      expect(utf8.decode((await cold.bytesFor(_art, 300))!), 'hero bytes');
      expect(cache.asked, isEmpty);
      expect(server.requested, isEmpty);
    });
  });

  test('an unpinned item offline has nothing to draw, and says so', () async {
    expect(await store.bytesFor(_art, 300), isNull);
  });

  test('unpinning takes the files with the rows', () async {
    server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
    server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');
    await store.pinForOffline(_pid, _art);
    final paths = (await pins.pinsFor(_pid)).map((p) => p.localPath).toList();

    await store.unpin(_pid);

    expect(await pins.pinsFor(_pid), isEmpty);
    for (final path in paths) {
      expect(File(path).existsSync(), isFalse, reason: path);
    }
  });

  test('an unpin cut short leaves its rows for the next to finish', () async {
    final killed = _KilledPinStore(pins);
    final cut = CachedArtworkStore(
      baseUrl: _base,
      pins: killed,
      token: () => 'secret-token',
      client: Dio()..httpClientAdapter = server,
      pinDirectory: temp,
      cache: FakeArtCache(),
      reachable: () => true,
    );
    addTearDown(cut.dispose);
    server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
    server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');
    await cut.pinForOffline(_pid, _art);
    final held = await pins.pinsFor(_pid);

    killed.killNext = true;
    await expectLater(cut.unpin(_pid), throwsStateError);

    // The files went first, so what is left is a row the next unpin can
    // finish, not a file nothing names: an unpin is retried (the free a
    // commit promised is finished at the next start), and a retry can only
    // find what the rows still say.
    for (final pin in held) {
      expect(File(pin.localPath).existsSync(), isFalse, reason: pin.localPath);
    }
    expect(await pins.pinsFor(_pid), hasLength(held.length));

    await cut.unpin(_pid);
    expect(await pins.pinsFor(_pid), isEmpty);
  });

  test('an unpin leaves a cover pinned while it ran, row and file', () async {
    final racing = _PinsBeforeRemoval(pins);
    final cut = CachedArtworkStore(
      baseUrl: _base,
      pins: racing,
      token: () => 'secret-token',
      client: Dio()..httpClientAdapter = server,
      pinDirectory: temp,
      cache: FakeArtCache(),
      reachable: () => true,
    );
    addTearDown(cut.dispose);
    server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
    server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');
    await cut.pinForOffline(_pid, _art);
    final [hero, cell] = await pins.pinsFor(_pid);
    final larger = File('${temp.path}/larger.img');
    // After the unpin read the pins: the hero is pinned again (fresh bytes
    // under its file name, a later instant) and a size it never held lands.
    racing.before = () async {
      File(hero.localPath).writeAsStringSync('fresh hero');
      larger.writeAsStringSync('larger');
      for (final (size, path) in [(1024, hero.localPath), (512, larger.path)]) {
        await pins.put(
          ArtworkPinRecord(
            pid: _pid,
            sizePx: size,
            artUrl: _art,
            etag: 'since',
            localPath: path,
            sizeBytes: 6,
            pinnedAt: DateTime.utc(2030),
          ),
        );
      }
    };

    await cut.unpin(_pid);

    final held = await pins.pinsFor(_pid);
    expect(held.map((p) => (p.sizePx, p.etag)), [
      (1024, 'since'),
      (512, 'since'),
    ]);
    expect(File(hero.localPath).readAsStringSync(), 'fresh hero');
    expect(larger.readAsStringSync(), 'larger');
    expect(File(cell.localPath).existsSync(), isFalse, reason: 'it was read');
  });

  group('a cover is for an item the device holds and is not freeing', () {
    void serveBoth() {
      server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
      server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');
    }

    List<File> files() => temp.listSync().whereType<File>().toList();

    test(
      'none is pinned for an item the device holds no download of',
      () async {
        serveBoth();
        await db.delete(db.downloadRecords).go();

        await store.pinForOffline(_pid, _art);

        expect(server.requested, isEmpty, reason: 'nothing is even asked for');
        expect(await pins.pinsFor(_pid), isEmpty);
        expect(files(), isEmpty);
      },
    );

    test('none for an item a commit has promised to free, which is where '
        'a download that landed after the commit pins', () async {
      serveBoth();
      await db.transaction(() => PendingFrees(db).condemn(_pid));

      await store.pinForOffline(_pid, _art);

      expect(server.requested, isEmpty);
      expect(await pins.pinsFor(_pid), isEmpty);
      expect(files(), isEmpty);
      // So the free it was owed still comes, and takes the audio too.
      expect(await PendingFrees(db).due(), [_pid]);
    });

    test('a cover on its way when the item is freed does not land', () async {
      serveBoth();
      server.hold = Completer<void>();
      final pinning = store.pinForOffline(_pid, _art);
      await pumpEventQueue();
      expect(server.requested, isNotEmpty, reason: 'the fetch is out');

      // The free runs and settles while the cover is still coming.
      await db.delete(db.downloadRecords).go();
      server.hold!.complete();
      await pinning;

      expect(await pins.pinsFor(_pid), isEmpty);
      expect(files(), isEmpty);
    });

    test('a cover on its way when a commit promises the free takes itself '
        'back', () async {
      serveBoth();
      server.hold = Completer<void>();
      final pinning = store.pinForOffline(_pid, _art);
      await pumpEventQueue();

      await db.transaction(() => PendingFrees(db).condemn(_pid));
      server.hold!.complete();
      await pinning;

      expect(await pins.pinsFor(_pid), isEmpty);
      expect(files(), isEmpty);
      expect(await PendingFrees(db).due(), [_pid], reason: 'still owed');
    });

    test('a download that finishes after the commit pins nothing, and the '
        'free then leaves nothing behind', () async {
      // Still going when the commit promised the free.
      await (db.update(
        db.downloadRecords,
      )..where((t) => t.pid.equals(_pid))).write(
        const DownloadRecordsCompanion(
          state: Value('pending'),
          localPath: Value(''),
        ),
      );
      await db.transaction(() => PendingFrees(db).condemn(_pid));
      // It lands, and the action that waited on it asks for the cover.
      await (db.update(
        db.downloadRecords,
      )..where((t) => t.pid.equals(_pid))).write(
        const DownloadRecordsCompanion(
          state: Value('complete'),
          localPath: Value('/downloads/track.flac'),
        ),
      );
      serveBoth();

      await store.pinForOffline(_pid, _art);

      expect(server.requested, isEmpty);
      expect(await pins.pinsFor(_pid), isEmpty);
      // The cover being no take-up, the free still comes, and takes the
      // audio; there is no cover of this download for it to leave.
      final owed = (await PendingFrees(db).owed(_pid))!;
      expect(owed.files.map((f) => f.index), [0]);
      await db.delete(db.downloadRecords).go();
      await store.unpinExact(_pid, owed.pins);
      expect(await PendingFrees(db).settle(_pid), isTrue);
      expect(await PendingFrees(db).due(), isEmpty);
      expect(files(), isEmpty);
    });

    test('a cover on its way for an item the device keeps lands', () async {
      serveBoth();
      server.hold = Completer<void>();
      final pinning = store.pinForOffline(_pid, _art);
      await pumpEventQueue();

      server.hold!.complete();
      await pinning;

      expect(await pins.pinsFor(_pid), hasLength(2));
    });
  });

  group('unpinning exactly', () {
    test('takes the covers listed and leaves one pinned since', () async {
      server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
      server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');
      await store.pinForOffline(_pid, _art);
      final listed = [
        for (final pin in await pins.pinsFor(_pid))
          (sizePx: pin.sizePx, pinnedAt: pin.pinnedAt),
      ];
      // After the list was made, a cover lands for the same item.
      final late = File('${temp.path}/late.img')..writeAsStringSync('late');
      await pins.put(
        ArtworkPinRecord(
          pid: _pid,
          sizePx: 512,
          artUrl: _art,
          etag: 'late',
          localPath: late.path,
          sizeBytes: 4,
          pinnedAt: DateTime.utc(2030),
        ),
      );
      final paths = (await pins.pinsFor(_pid))
          .where((p) => p.sizePx != 512)
          .map((p) => p.localPath)
          .toList();

      await store.unpinExact(_pid, listed);

      expect((await pins.pinsFor(_pid)).map((p) => p.sizePx), [512]);
      expect(late.existsSync(), isTrue);
      for (final path in paths) {
        expect(File(path).existsSync(), isFalse, reason: path);
      }
    });

    test('leaves a size pinned again since, row and file', () async {
      server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
      server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');
      await store.pinForOffline(_pid, _art);
      final listed = [
        for (final pin in await pins.pinsFor(_pid))
          (sizePx: pin.sizePx, pinnedAt: pin.pinnedAt),
      ];
      // The 1024 cover is pinned again at a later instant: same file name,
      // fresh bytes, and not the cover that was listed.
      final again = (await pins.pinsFor(_pid)).first;
      File(again.localPath).writeAsStringSync('fresh hero');
      await pins.put(
        ArtworkPinRecord(
          pid: _pid,
          sizePx: again.sizePx,
          artUrl: again.artUrl,
          etag: 'fresh',
          localPath: again.localPath,
          sizeBytes: 10,
          pinnedAt: DateTime.utc(2030),
        ),
      );

      await store.unpinExact(_pid, listed);

      final held = await pins.pinsFor(_pid);
      expect(held.map((p) => p.sizePx), [1024]);
      expect(File(held.single.localPath).readAsStringSync(), 'fresh hero');
    });

    test('cut short, leaves its rows for the next to finish', () async {
      final killed = _KilledPinStore(pins);
      final cut = CachedArtworkStore(
        baseUrl: _base,
        pins: killed,
        token: () => 'secret-token',
        client: Dio()..httpClientAdapter = server,
        pinDirectory: temp,
        cache: FakeArtCache(),
        reachable: () => true,
      );
      addTearDown(cut.dispose);
      server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
      server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');
      await cut.pinForOffline(_pid, _art);
      final held = await pins.pinsFor(_pid);
      final listed = [
        for (final pin in held) (sizePx: pin.sizePx, pinnedAt: pin.pinnedAt),
      ];

      killed.killNext = true;
      await expectLater(cut.unpinExact(_pid, listed), throwsStateError);

      for (final pin in held) {
        expect(
          File(pin.localPath).existsSync(),
          isFalse,
          reason: pin.localPath,
        );
      }
      expect(await pins.pinsFor(_pid), hasLength(held.length));

      await cut.unpinExact(_pid, listed);
      expect(await pins.pinsFor(_pid), isEmpty);
    });
  });

  test('signing out leaves the next account nothing', () async {
    server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
    server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');
    await store.pinForOffline(_pid, _art);

    await store.forgetEverything();

    expect(await pins.pinsFor(_pid), isEmpty);
    expect(temp.listSync().whereType<File>(), isEmpty);
  });

  test('a cover that cannot be written is not a failed download', () async {
    // This runs beside a download that has already succeeded. A full
    // disk is a monogram, not an exception thrown out of a button.
    final unwritable = CachedArtworkStore(
      baseUrl: _base,
      pins: pins,
      client: Dio()..httpClientAdapter = server,
      pinDirectory: Directory(p.join(temp.path, 'not-there')),
      cache: FakeArtCache(),
      reachable: () => true,
    );
    addTearDown(unwritable.dispose);
    server.serve('$_art?size=1024', 'hero bytes', etag: '"cover-1024"');
    server.serve('$_art?size=256', 'cell bytes', etag: '"cover-256"');

    await unwritable.pinForOffline(_pid, _art);

    expect(await pins.pinsFor(_pid), isEmpty);
  });

  test('a station logo is never pinned and never carries the token', () async {
    server.serve('$_station?size=1024', 'logo');
    await store.pinForOffline('st-1', _station);
    expect(await pins.pinsFor('st-1'), isEmpty);
    expect(server.requested, isEmpty);
  });

  test('a draw is one image-cache entry per URL and painted size', () {
    expect(store.imageFor(_art, 128), store.imageFor(_art, 128));
    expect(store.imageFor(_art, 128), isNot(store.imageFor(_art, 256)));
    expect(store.imageFor(null, 128), isNull);
  });

  test('an evicted URL is another image, so a row holding the old one '
      'draws again', () async {
    // An Image resolves again only when it is handed a provider unequal
    // to the one it holds, and a station's logo keeps its URL across an
    // edit.
    final before = store.imageFor(_art, 128);

    await store.evict(_art);
    final after = store.imageFor(_art, 128);
    expect(after, isNot(before));
    expect(store.imageFor(_art, 128), after);

    store.catalogChanged();
    expect(store.imageFor(_art, 128), after, reason: 'a frame moves no URL');
  });

  test('a pinned cover is decoded to the size it is painted at', () async {
    // Through the pin, which is the only layer this harness can put
    // bytes into: the disk cache fetches with its own HTTP client, and
    // under `flutter test` that client is refused. The pinned copy is a
    // player-sized 640 by 480 and this paints a grid cell, so the
    // decode has real downscaling to do.
    server.serveBytes('$_art?size=1024', await artPng(640, 480));
    server.serveBytes('$_art?size=256', await artPng(160, 120));
    await store.pinForOffline(_pid, _art);

    final hero = store.imageFor(_art, 300)!;
    addTearDown(() => hero.evict());
    final large = await _resolve(hero);
    // 300 steps up to 320, and the 1024 pin is what covers it. Bounded
    // on the longest edge, so a cover that is not square keeps its shape
    // rather than being squashed into the box.
    expect(large.image.width, 320);
    expect(large.image.height, 240);

    final cell = store.imageFor(_art, 128)!;
    addTearDown(() => cell.evict());
    final small = await _resolve(cell);
    // The 256 pin covers this one, and 160 by 120 is already inside a
    // 128 bound on one edge only, so it still comes down.
    expect(small.image.width, 128);
    expect(small.image.height, 96);
  });

  test('an item the server says has no artwork asks nothing further', () async {
    // Every item carries an art URL whether or not it has art, so a
    // library that has not been enriched answers 404 for most of its
    // grid. A stale copy or a pin would draw a cover the server has
    // stopped serving, and looking for one is a database query per
    // paint of every art-less cell.
    server.serveBytes('$_art?size=1024', await artPng(64, 64));
    server.serveBytes('$_art?size=256', await artPng(64, 64));
    await store.pinForOffline(_pid, _art);
    final counting = _CountingPinStore(pins);
    final store404 = CachedArtworkStore(
      baseUrl: _base,
      pins: counting,
      client: Dio()..httpClientAdapter = server,
      pinDirectory: temp,
      cache: _NotFoundCache(),
      reachable: () => true,
    );
    addTearDown(store404.dispose);

    expect(await store404.bytesFor(_art, 128), isNull);
    expect(counting.lookups, 0);
  });

  group('a catalog move compares each pin with the version the server '
      'serves', () {
    const second = 'tr-01JZX5N8QW3F4V9T2B7KD3M9R7';
    String at(String pid, String version) =>
        '$_base/api/v1/items/$pid/art?v=$version';
    String asked(String pid, String version, int rung) =>
        '${at(pid, version)}&size=$rung';

    File marker() => File(p.join(temp.path, CachedArtworkStore.owedFile));

    /// The art URL of each item's cover on the server, null for none; an
    /// item left out is not answered for.
    late Map<String, String?> covers;
    late List<List<String>> looked;

    setUp(() {
      covers = <String, String?>{};
      looked = <List<String>>[];
    });

    CachedArtworkStore over({
      TransferGate? gate,
      CacheManager? cache,
      bool Function()? reachable,
    }) {
      final made = CachedArtworkStore(
        baseUrl: _base,
        pins: pins,
        token: () => 'secret-token',
        client: Dio()..httpClientAdapter = server,
        pinDirectory: temp,
        cache: cache ?? FakeArtCache(),
        pinGate: gate ?? const OpenGate(),
        coverVersions: (pids) async {
          looked.add(pids);
          return {
            for (final pid in pids)
              if (covers.containsKey(pid)) pid: covers[pid],
          };
        },
        pinPace: Duration.zero,
        pinRetry: const Duration(hours: 1),
        reachable: reachable ?? () => true,
      );
      addTearDown(made.dispose);
      return made;
    }

    Future<void> hold(String pid) async {
      if (pid == _pid) return;
      await db
          .into(db.downloadRecords)
          .insert(
            DownloadRecordsCompanion.insert(
              pid: pid,
              fileIndex: 0,
              essenceHash: 'essence-$pid',
              etag: '1-1',
              fileName: 'track.flac',
              localPath: '/downloads/$pid.flac',
              sizeBytes: 1024,
              state: 'complete',
            ),
          );
    }

    void serve(String pid, String version) {
      for (final rung in kOfflineArtworkRungs) {
        server.serve(
          asked(pid, version, rung),
          '$version $rung',
          etag: '"$version-$rung"',
        );
      }
    }

    /// Pins [pid]'s cover at both rungs under [version], as a download of
    /// it does.
    Future<void> pin(String pid, String version) async {
      await hold(pid);
      serve(pid, version);
      await store.pinForOffline(pid, at(pid, version));
      server.requested.clear();
    }

    test('only a pin whose version moved is fetched again, under the new '
        'URL', () async {
      await pin(_pid, 'a');
      await pin(second, 'a');
      serve(_pid, 'b');
      covers.addAll({_pid: at(_pid, 'b'), second: at(second, 'a')});

      final all = over();
      all.catalogChanged();
      await all.settled;

      expect(looked, [
        [_pid, second],
      ]);
      expect(server.requested, [asked(_pid, 'b', 1024), asked(_pid, 'b', 256)]);
      final moved = await pins.pinsFor(_pid);
      expect(moved.map((pin) => pin.artUrl).toSet(), {at(_pid, 'b')});
      expect(File(moved.first.localPath).readAsStringSync(), 'b 1024');
      expect(File(moved.last.localPath).readAsStringSync(), 'b 256');
      final kept = await pins.pinsFor(second);
      expect(kept.map((pin) => pin.artUrl).toSet(), {at(second, 'a')});
      expect(marker().existsSync(), isFalse);
    });

    test('an item with no cover now loses its pins, files and all', () async {
      await pin(_pid, 'a');
      final files = [for (final pin in await pins.pinsFor(_pid)) pin.localPath];
      covers[_pid] = null;

      final all = over();
      all.catalogChanged();
      await all.settled;

      expect(server.requested, isEmpty);
      expect(await pins.pinsFor(_pid), isEmpty);
      expect(files.where((path) => File(path).existsSync()), isEmpty);
    });

    test('a compare cut short is owed to the next session', () async {
      await pin(_pid, 'a');
      covers[_pid] = at(_pid, 'b');
      server.cut(asked(_pid, 'b', 1024));

      final first = over();
      first.catalogChanged();
      await first.settled;
      expect(server.requested, [asked(_pid, 'b', 1024)]);
      expect(marker().existsSync(), isTrue);
      first.dispose();

      server.requested.clear();
      serve(_pid, 'b');
      final next = over();
      await next.settled;
      expect(server.requested, [asked(_pid, 'b', 1024), asked(_pid, 'b', 256)]);
      expect((await pins.pinsFor(_pid)).map((pin) => pin.artUrl).toSet(), {
        at(_pid, 'b'),
      });
      expect(marker().existsSync(), isFalse);
    });

    test('a compare owed while the catalog moves is made at the next start, '
        'though the session ends before it goes quiet', () async {
      await pin(_pid, 'a');
      covers[_pid] = at(_pid, 'b');
      serve(_pid, 'b');

      final first = over();
      first.catalogMoving();
      for (var i = 0; i < 200 && !marker().existsSync(); i++) {
        await Future<void>.delayed(const Duration(milliseconds: 5));
      }
      expect(marker().existsSync(), isTrue);
      expect(looked, isEmpty, reason: 'compared only once it goes quiet');
      first.dispose();

      final next = over();
      await next.settled;
      expect(looked, [
        [_pid],
      ]);
      expect((await pins.pinsFor(_pid)).map((pin) => pin.artUrl).toSet(), {
        at(_pid, 'b'),
      });
      expect(marker().existsSync(), isFalse);
    });

    test('a file an earlier build left owes a compare', () async {
      await pin(_pid, 'a');
      covers[_pid] = at(_pid, 'a');
      marker().writeAsStringSync('{"pins":{"after":["tr-x",256]}}');

      final next = over();
      await next.settled;

      expect(looked, [
        [_pid],
      ]);
      expect(server.requested, isEmpty);
      expect(marker().existsSync(), isFalse);
    });

    test('a sign-out drops a compare owed, and the next start owes '
        'nothing', () async {
      await pin(_pid, 'a');
      covers[_pid] = at(_pid, 'b');
      final gate = _Gate()..open = false;
      final all = over(gate: gate);
      all.catalogChanged();
      await all.settled;
      expect(marker().existsSync(), isTrue, reason: 'the fetch is held');

      await all.forgetEverything();
      await all.settled;
      expect(await pins.pinsAfter(null, limit: 1), isEmpty);
      expect(marker().existsSync(), isFalse);
      gate.set(true);
      await all.settled;
      expect(looked, hasLength(1));
      expect(server.requested, isEmpty);
      all.dispose();

      final next = over();
      await next.settled;
      expect(looked, hasLength(1));
    });

    test('a server that does not answer stops the fetches, the compare '
        'stays owed, and it goes on once the server answers', () async {
      await pin(_pid, 'a');
      await pin(second, 'a');
      serve(_pid, 'b');
      serve(second, 'b');
      covers.addAll({_pid: at(_pid, 'b'), second: at(second, 'b')});
      // A proxy with the server restarting behind it, one rate-limiting,
      // and a session the server will not hear.
      for (final status in <int>[502, 503, 504, 429, 401]) {
        server
          ..refuseAll = status
          ..requested.clear();
        final all = over();
        all.catalogChanged();
        await all.settled;
        expect(server.requested, [asked(_pid, 'b', 1024)], reason: '$status');
        expect(marker().existsSync(), isTrue, reason: '$status');
        all.dispose();
      }
      expect((await pins.pinsFor(_pid)).map((pin) => pin.artUrl).toSet(), {
        at(_pid, 'a'),
      });

      server
        ..refuseAll = null
        ..requested.clear();
      final next = over();
      await next.settled;
      expect(server.requested, [
        asked(_pid, 'b', 1024),
        asked(_pid, 'b', 256),
        asked(second, 'b', 1024),
        asked(second, 'b', 256),
      ]);
      expect(marker().existsSync(), isFalse);
    });

    test('a store that was disposed writes nothing more', () async {
      // A server address change builds another store over the same
      // directory.
      final gone = over();
      gone.catalogChanged();
      gone.dispose();
      await gone.settled;
      expect(marker().existsSync(), isFalse);
    });

    test('a sign-out while a cover is being fetched leaves no pin of '
        'it', () async {
      await pin(_pid, 'a');
      covers[_pid] = at(_pid, 'b');
      serve(_pid, 'b');
      server.hold = Completer<void>();
      final all = over();

      all.catalogChanged();
      for (var i = 0; i < 200 && server.requested.isEmpty; i++) {
        await Future<void>.delayed(const Duration(milliseconds: 5));
      }
      expect(server.requested, hasLength(1));
      await all.forgetEverything();
      // The answer lands after the pins were cleared.
      server.hold!.complete();
      await all.settled;

      expect(await pins.pinsAfter(null, limit: 8), isEmpty);
      expect(
        temp.listSync().where((entry) => entry.path.endsWith('.img')),
        isEmpty,
      );
      expect(marker().existsSync(), isFalse);
    });

    test('on a network the wifi-only setting refuses, a replaced cover is '
        'served ahead of its pin, whose fetch waits for wifi', () async {
      await pin(_pid, 'a');
      serve(_pid, 'b');
      covers[_pid] = at(_pid, 'b');
      final net = _Net();
      final sync = SyncEngine(
        db: db,
        repository: FakeRepository(),
        channelFactory: FakeLink().factory,
      );
      addTearDown(sync.dispose);
      final downloads = FakeDownloads();
      addTearDown(downloads.dispose);
      final container = appContainer(
        downloads: downloads,
        sync: sync,
        mirror: db,
        settings: MemoryClientSettingsStore(),
        extra: [connectivityProvider.overrideWithValue(net)],
      );
      await sync.start();
      await pumpEventQueue();
      expect(container.read(downloadsOnWifiOnlyProvider), isTrue);
      final all = over(gate: container.read(_appGate));
      final landed = <String>[];
      all.pinHeld(const <String>{}, landed: landed.add);

      all.catalogChanged();
      await all.settled;

      expect(looked, [
        [_pid],
      ]);
      expect(all.servedCoverVersion(_pid), 'b');
      expect(landed, [_pid], reason: 'what draws it reads the new version');
      expect(server.requested, isEmpty);
      expect((await pins.pinsFor(_pid)).map((pin) => pin.artUrl).toSet(), {
        at(_pid, 'a'),
      });

      net.move(ConnectionCost.unmetered);
      var urls = <String>{};
      bool moved() => urls.length == 1 && urls.contains(at(_pid, 'b'));
      for (var i = 0; i < 400 && !moved(); i++) {
        await Future<void>.delayed(const Duration(milliseconds: 5));
        urls = {for (final pin in await pins.pinsFor(_pid)) pin.artUrl};
      }
      expect(urls, {at(_pid, 'b')});
      expect(looked, hasLength(1), reason: 'nothing moved since the lookup');
    });

    // As a sign-out leaves them: the audio kept, every pin dropped.
    group('a download held with no cover pinned', () {
      setUp(() => hold(second));

      test('gets its cover under the versioned URL, which draws with the '
          'server out of reach', () async {
        serve(second, 'a');
        covers[second] = at(second, 'a');
        final landed = <String>[];
        final held = over();

        held.pinHeld({second}, landed: landed.add);
        await held.settled;

        expect(landed, [second]);
        final kept = await pins.pinsFor(second);
        expect(kept.map((pin) => pin.sizePx), kOfflineArtworkRungs);
        expect(kept.map((pin) => pin.artUrl).toSet(), {at(second, 'a')});
        final away = CachedArtworkStore(
          baseUrl: _base,
          pins: pins,
          client: Dio()..httpClientAdapter = server,
          pinDirectory: temp,
          cache: FakeArtCache(),
          reachable: () => false,
        );
        addTearDown(away.dispose);
        server.requested.clear();
        expect(
          utf8.decode((await away.bytesFor(at(second, 'a'), 300))!),
          'a 1024',
        );
        expect(server.requested, isEmpty);
      });

      test('with the server out of reach, it is not looked up', () async {
        serve(second, 'a');
        covers[second] = at(second, 'a');
        final held = over(reachable: () => false);

        held.pinHeld({second});
        await held.settled;

        expect(looked, isEmpty);
        expect(server.requested, isEmpty);
      });

      test('one with no cover asks for no art, at this reach or the '
          'next', () async {
        covers[second] = null;
        final held = over();

        held.pinHeld({second});
        await held.settled;
        held.pinHeld({second});
        await held.settled;

        expect(looked, [
          [second],
        ]);
        expect(server.requested, isEmpty);
      });

      test('the wifi-only setting holds them back, through the gate the app '
          'builds', () async {
        serve(second, 'a');
        covers[second] = at(second, 'a');
        final net = _Net();
        final sync = SyncEngine(
          db: db,
          repository: FakeRepository(),
          channelFactory: FakeLink().factory,
        );
        addTearDown(sync.dispose);
        final downloads = FakeDownloads();
        addTearDown(downloads.dispose);
        final container = appContainer(
          downloads: downloads,
          sync: sync,
          mirror: db,
          settings: MemoryClientSettingsStore(),
          extra: [connectivityProvider.overrideWithValue(net)],
        );
        await sync.start();
        await pumpEventQueue();
        expect(sync.current.online, isTrue);
        expect(container.read(downloadsOnWifiOnlyProvider), isTrue);
        final held = over(gate: container.read(_appGate));

        held.pinHeld({second});
        await held.settled;
        await Future<void>.delayed(const Duration(milliseconds: 40));
        await held.settled;
        // A lookup is no download: only the fetch waits.
        expect(looked, [
          [second],
        ]);
        expect(await pins.pinsFor(second), isEmpty);

        net.move(ConnectionCost.unmetered);
        var sizes = const <int>[];
        for (var i = 0; i < 400 && sizes.length < 2; i++) {
          await Future<void>.delayed(const Duration(milliseconds: 5));
          sizes = [for (final pin in await pins.pinsFor(second)) pin.sizePx];
        }
        expect(sizes, kOfflineArtworkRungs);
      });
    });
  });

  test('an eviction drops what the disk cache holds of the URL at every '
      'rung, and nothing of another URL', () async {
    final cache = FakeArtCache();
    final logos = CachedArtworkStore(
      baseUrl: _base,
      pins: pins,
      client: Dio()..httpClientAdapter = server,
      pinDirectory: temp,
      cache: cache,
      reachable: () => true,
    );
    addTearDown(logos.dispose);

    await logos.evict(_art);

    expect(
      cache.removed,
      unorderedEquals(<String>[
        for (final rung in <int>[64, 128, 256, 512, 1024]) '$_art?size=$rung',
      ]),
    );
  });

  group('a mounted cover', () {
    // Mounted once: nothing builds what holds it again.
    Future<void> mount(WidgetTester tester, [CachedArtworkStore? over]) =>
        tester.pumpWidget(
          MaterialApp(
            theme: buildWaxTheme(),
            home: Scaffold(
              body: ArtworkImage(
                size: 48,
                monogram: 'Salt Harbour',
                artwork: (over ?? store).source(_art),
              ),
            ),
          ),
        );

    Future<void> serves(WidgetTester tester, int width) async {
      final picture = (await tester.runAsync(() => artPng(width, width)))!;
      for (final rung in <int>[1024, 256]) {
        server.serveBytes('$_art?size=$rung', picture, etag: '"$width-$rung"');
      }
    }

    testWidgets('evicted, draws the new picture, and the old one until it '
        'is ready', (tester) async {
      await serves(tester, 40);
      await tester.runAsync(() => store.pinForOffline(_pid, _art));
      await mount(tester);
      await coverDraws(tester, 40);

      // The cover draws from its pin here (the cache is unreachable): the
      // bytes change under the same URL, as a station logo's do.
      await serves(tester, 24);
      await tester.runAsync(() async {
        await store.pinForOffline(_pid, _art);
        await store.evict(_art);
      });
      await tester.pump();
      expect(coverDrawn(tester), 40);
      expect(find.text('SH'), findsNothing);
      await coverDraws(tester, 24);
    });
  });

  test('each time the socket comes up the store is handed every complete '
      'download', () async {
    const other = 'bk-01JZX5N8QW3F4V9T2B7KD3M9R7';
    const fetching = 'tr-01JZX5N8QW3F4V9T2B7KD3M9R8';
    final repo = ArtUnderBase(_base);
    final sync = SyncEngine(
      db: db,
      repository: repo,
      channelFactory: FakeLink().factory,
    );
    addTearDown(sync.dispose);
    final downloads = FakeDownloads()
      ..setStored(const <DownloadedItem>[
        DownloadedItem(pid: _pid, sizeBytes: 1024, files: 1, complete: true),
        DownloadedItem(pid: other, sizeBytes: 1024, files: 2, complete: true),
        DownloadedItem(
          pid: fetching,
          sizeBytes: 1024,
          files: 1,
          complete: false,
        ),
      ]);
    addTearDown(downloads.dispose);
    final told = _HeldTold();
    final container = appContainer(
      repo: repo,
      mirror: db,
      downloads: downloads,
      sync: sync,
      artwork: told,
    );
    final bound = container.listen(syncBinderProvider, (_, _) {});
    addTearDown(bound.close);

    await pumpEventQueue();
    expect(sync.current.online, isTrue);
    expect(told.held, [
      {_pid, other},
    ]);

    await sync.stop();
    await pumpEventQueue();
    expect(told.held, hasLength(1));
    await sync.start();
    await pumpEventQueue();
    expect(told.held, hasLength(2));
  });
}

/// Records the downloads it is handed to pin covers for.
class _HeldTold extends FakeArtworkStore {
  final List<Set<String>> held = <Set<String>>[];

  @override
  void pinHeld(Set<String> held, {void Function(String pid)? landed}) =>
      this.held.add(held);
}

/// A pin store that cannot say what is pinned for a draw: a database
/// that has closed under it.
class _UnreadablePinStore implements ArtworkPinStore {
  _UnreadablePinStore(this.inner);

  final ArtworkPinStore inner;

  @override
  Future<List<ArtworkPinRecord>> pinsFor(String pid) => inner.pinsFor(pid);

  @override
  Future<List<ArtworkPinRecord>> pinsToDraw(String pid) =>
      throw StateError('closed');

  @override
  Future<List<ArtworkPinRecord>> pinsAfter(
    PinCursor? after, {
    required int limit,
  }) => inner.pinsAfter(after, limit: limit);

  @override
  Future<void> put(ArtworkPinRecord pin) => inner.put(pin);

  @override
  Future<void> removeExactly(String pid, List<OwedPin> pins) =>
      inner.removeExactly(pid, pins);

  @override
  Future<bool> mayPin(String pid) => inner.mayPin(pid);

  @override
  Future<List<ArtworkPinRecord>> clear() => inner.clear();
}

/// A socket whose connect never answers: a cold start, with the server
/// out of reach behind a network that drops what it is sent.
class _UnansweredChannel extends EventsChannel {
  _UnansweredChannel({
    required super.onFrame,
    required super.onDone,
    required super.subscribe,
  }) : super(url: 'ws://deck.local:4420', authToken: null);

  @override
  Future<void> connect() => Completer<void>().future;

  @override
  bool send(String frame) => false;

  @override
  Future<void> close() async {}
}

/// A connection on mobile data until the test moves it.
class _Net implements ConnectivityPort {
  ConnectionCost now = ConnectionCost.metered;
  final StreamController<ConnectionCost> _costs =
      StreamController<ConnectionCost>.broadcast();

  /// How many times the platform was asked.
  int asked = 0;

  @override
  Future<ConnectionCost> cost() async {
    asked++;
    return now;
  }

  @override
  Stream<ConnectionCost> get costs => _costs.stream;

  @override
  Stream<void> get returns => const Stream<void>.empty();

  void move(ConnectionCost cost) {
    now = cost;
    _costs.add(cost);
  }
}

/// A gate the test moves.
class _Gate implements TransferGate {
  bool open = true;
  final StreamController<bool> _changes = StreamController<bool>.broadcast(
    sync: true,
  );

  void set(bool value) {
    open = value;
    _changes.add(value);
  }

  /// How often it was asked in full.
  int asks = 0;

  @override
  Future<bool> isOpen() async {
    asks++;
    return open;
  }

  /// Like the gate the app builds, it tells each new listener where it
  /// stands, a moment after it listens.
  @override
  Stream<bool> get changes => Stream<bool>.multi((listener) {
    final heard = _changes.stream.listen(listener.add);
    scheduleMicrotask(() {
      if (!listener.isClosed) listener.add(open);
    });
    listener.onCancel = heard.cancel;
  });
}

/// A cache that answers every request the way the server answers a
/// request for an item with no artwork.
class _NotFoundCache implements CacheManager {
  /// How many times the server was actually asked, which is the whole
  /// point of the negative cache.
  int fetches = 0;

  // Through noSuchMethod rather than an override: the manager's files
  // are package:file's, which this package has no business naming.
  // Anything but the fetch is a call these tests say must not happen -
  // bar the two an invalidation makes.
  @override
  dynamic noSuchMethod(Invocation invocation) {
    if (invocation.memberName == #getSingleFile) {
      fetches++;
      throw const HttpExceptionWithStatus(404, 'no artwork');
    }
    if (invocation.memberName == #removeFile ||
        invocation.memberName == #emptyCache ||
        invocation.memberName == #dispose) {
      return Future<void>.value();
    }
    return super.noSuchMethod(invocation);
  }
}

/// A pin store whose next removal of rows dies, as a process does between one
/// step and the next.
class _KilledPinStore implements ArtworkPinStore {
  _KilledPinStore(this.inner);

  final ArtworkPinStore inner;
  bool killNext = false;

  @override
  Future<List<ArtworkPinRecord>> pinsFor(String pid) => inner.pinsFor(pid);

  @override
  Future<List<ArtworkPinRecord>> pinsToDraw(String pid) =>
      inner.pinsToDraw(pid);

  @override
  Future<List<ArtworkPinRecord>> pinsAfter(
    PinCursor? after, {
    required int limit,
  }) => inner.pinsAfter(after, limit: limit);

  @override
  Future<void> put(ArtworkPinRecord pin) => inner.put(pin);

  @override
  Future<void> removeExactly(String pid, List<OwedPin> pins) async {
    if (killNext) {
      killNext = false;
      throw StateError('killed');
    }
    return inner.removeExactly(pid, pins);
  }

  @override
  Future<bool> mayPin(String pid) => inner.mayPin(pid);

  @override
  Future<List<ArtworkPinRecord>> clear() => inner.clear();
}

/// A pin store that runs [before] once, just ahead of its next removal of
/// rows: a cover pinned while an unpin is part-way.
class _PinsBeforeRemoval implements ArtworkPinStore {
  _PinsBeforeRemoval(this.inner);

  final ArtworkPinStore inner;
  Future<void> Function()? before;

  Future<void> _landBefore() async {
    final land = before;
    before = null;
    await land?.call();
  }

  @override
  Future<List<ArtworkPinRecord>> pinsFor(String pid) => inner.pinsFor(pid);

  @override
  Future<List<ArtworkPinRecord>> pinsToDraw(String pid) =>
      inner.pinsToDraw(pid);

  @override
  Future<List<ArtworkPinRecord>> pinsAfter(
    PinCursor? after, {
    required int limit,
  }) => inner.pinsAfter(after, limit: limit);

  @override
  Future<void> put(ArtworkPinRecord pin) => inner.put(pin);

  @override
  Future<void> removeExactly(String pid, List<OwedPin> pins) async {
    await _landBefore();
    return inner.removeExactly(pid, pins);
  }

  @override
  Future<bool> mayPin(String pid) => inner.mayPin(pid);

  @override
  Future<List<ArtworkPinRecord>> clear() => inner.clear();
}

/// Counts pin lookups, to prove the ones that should not happen do not.
class _CountingPinStore implements ArtworkPinStore {
  _CountingPinStore(this.inner);

  final ArtworkPinStore inner;
  int lookups = 0;

  /// Every read of the pins: the lookups, and the pages of them all.
  int reads = 0;

  @override
  Future<List<ArtworkPinRecord>> pinsFor(String pid) {
    lookups++;
    reads++;
    return inner.pinsFor(pid);
  }

  @override
  Future<List<ArtworkPinRecord>> pinsToDraw(String pid) {
    lookups++;
    reads++;
    return inner.pinsToDraw(pid);
  }

  @override
  Future<List<ArtworkPinRecord>> pinsAfter(
    PinCursor? after, {
    required int limit,
  }) {
    reads++;
    return inner.pinsAfter(after, limit: limit);
  }

  @override
  Future<void> put(ArtworkPinRecord pin) => inner.put(pin);

  @override
  Future<void> removeExactly(String pid, List<OwedPin> pins) =>
      inner.removeExactly(pid, pins);

  @override
  Future<bool> mayPin(String pid) => inner.mayPin(pid);

  @override
  Future<List<ArtworkPinRecord>> clear() => inner.clear();
}

Future<ImageInfo> _resolve(ImageProvider provider) {
  final completer = Completer<ImageInfo>();
  provider
      .resolve(ImageConfiguration.empty)
      .addListener(
        ImageStreamListener(
          (ImageInfo info, bool _) {
            if (!completer.isCompleted) completer.complete(info);
          },
          onError: (Object error, StackTrace? stack) {
            if (!completer.isCompleted) completer.completeError(error, stack);
          },
        ),
      );
  return completer.future;
}
