import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/artwork/artwork_providers.dart';
import 'package:waxdeck/src/artwork/pin_refresh.dart' show CoverVersions;
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

import 'app_host.dart';
import 'fakes.dart';

final _gate = Provider<TransferGate>(pinRefreshGate);

final _versions = Provider<CoverVersions>(coverVersions);

DownloadedItem _item({required bool complete, bool active = false}) =>
    DownloadedItem(
      pid: 'tr-1',
      sizeBytes: 1,
      files: 1,
      complete: complete,
      active: active,
    );

void main() {
  test('the gate the app builds is shut until the sync engine is connected, '
      'while a download is moving, and while the player waits on the '
      'network', () async {
    final db = inMemoryMirrorDatabase();
    addTearDown(db.close);
    final downloads = FakeDownloads();
    addTearDown(downloads.dispose);
    final audio = FakeEngine();
    final sync = SyncEngine(
      db: db,
      repository: FakeRepository(),
      channelFactory: FakeLink().factory,
    );
    addTearDown(sync.dispose);
    final container = appContainer(
      downloads: downloads,
      sync: sync,
      mirror: db,
      engine: audio,
    );
    addTearDown(container.dispose);
    final gate = container.read(_gate);

    expect(await gate.isOpen(), isFalse, reason: 'the engine has not started');
    await sync.start();
    await pumpEventQueue();
    expect(sync.current.online, isTrue);
    expect(await gate.isOpen(), isTrue);

    // Held or finished, a download is not one in flight.
    downloads.setStored([_item(complete: true, active: true)]);
    expect(await gate.isOpen(), isTrue);
    downloads.setStored([_item(complete: false)]);
    expect(await gate.isOpen(), isTrue);
    downloads.setStored([_item(complete: false, active: true)]);
    expect(await gate.isOpen(), isFalse);
    downloads.setStored(const []);

    await audio.load('http://deck.local/stream');
    expect(
      await gate.isOpen(),
      isTrue,
      reason: 'steady playback holds nothing',
    );
    audio.buffer();
    expect(await gate.isOpen(), isFalse);
    audio.buffer(on: false);
    expect(await gate.isOpen(), isTrue);
  });

  test('the cover versions the app reads name each pid asked, one whose '
      'kind changed since included, and leave out one not answered '
      'for', () async {
    const ulid = '01JZX5N8QW3F4V9T2B7KD3M9R6';
    final repo = FakeRepository()
      ..libraryItems.addAll(const [
        ItemSummary(
          pid: 'bk-$ulid',
          mediaType: MediaType.audiobook,
          title: 'Moved',
          durationMs: 1000,
          artUrl: '/api/v1/items/bk-$ulid/art?v=b',
        ),
        ItemSummary(
          pid: 'tr-01JZX5N8QW3F4V9T2B7KD3M9R7',
          mediaType: MediaType.music,
          title: 'Bare',
          durationMs: 1000,
        ),
      ]);
    final container = appContainer(repo: repo);
    addTearDown(container.dispose);

    expect(
      await container.read(_versions)([
        'tr-$ulid',
        'tr-01JZX5N8QW3F4V9T2B7KD3M9R7',
        'tr-01JZX5N8QW3F4V9T2B7KD3M9R8',
      ]),
      {
        'tr-$ulid': '/api/v1/items/bk-$ulid/art?v=b',
        'tr-01JZX5N8QW3F4V9T2B7KD3M9R7': null,
      },
    );
  });
}
