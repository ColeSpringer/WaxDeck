import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/music/album_play.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/playlists/playlist_play.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_refiller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'player_host.dart';

const _album = 'al-01JZX5N8QW3F4V9T2B7KDALBUM1';

ItemSummary _track(String pid, int number) => ItemSummary(
  pid: pid,
  mediaType: MediaType.music,
  title: 'Side $number',
  artist: 'Nightjar',
  album: 'Salt Harbour',
  albumPid: _album,
  trackNumber: number,
  durationMs: 200000,
);

/// A ref to call the verbs with, the way a tile's build hands one over.
Future<WidgetRef> _ref(WidgetTester tester, ProviderContainer container) async {
  late WidgetRef ref;
  await mountHost(
    tester,
    Consumer(
      builder: (_, r, _) {
        ref = r;
        return const SizedBox();
      },
    ),
    container: container,
  );
  return ref;
}

void main() {
  testWidgets('an album plays in pressing order, drilled by its bare key', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..facetItems['album ${_album.substring(3)}'] = <ItemSummary>[
        _track('tr-01JZX5N8QW3F4V9T2B7KDTRACK2', 2),
        _track('tr-01JZX5N8QW3F4V9T2B7KDTRACK1', 1),
      ];
    final container = playbackContainer(repo: repo, engine: FakeEngine());
    final ref = await _ref(tester, container);

    await playAlbumPid(ref, _album, label: 'Salt Harbour');
    await tester.pumpAndSettle();

    expect(repo.facetDrills.last, ('album', _album.substring(3)));
    final queue = container.read(queueControllerProvider);
    expect(
      <String>[for (final e in queue.entries) e.pid],
      <String>[
        'tr-01JZX5N8QW3F4V9T2B7KDTRACK1',
        'tr-01JZX5N8QW3F4V9T2B7KDTRACK2',
      ],
    );
    expect(queue.source.kind, QueueSourceKind.album);
    expect(queue.source.pid, _album);
    expect(queue.source.label, 'Salt Harbour');
  });

  testWidgets('a box set plays from its first track, not from the first its '
      'listing gives', (tester) async {
    // Longer than one page of the listing, which starts with the last disc.
    const count = kQueueCap + 120;
    final repo = FakeRepository()
      ..facetItems['album ${_album.substring(3)}'] = <ItemSummary>[
        for (var i = count; i > 0; i--) _track('tr-$i', i),
      ];
    final container = playbackContainer(repo: repo, engine: FakeEngine());
    final ref = await _ref(tester, container);

    await playAlbumPid(ref, _album, label: 'Salt Harbour');
    await tester.pumpAndSettle();

    final queue = container.read(queueControllerProvider);
    expect(queue.pids, [for (var i = 1; i <= kQueueCap; i++) 'tr-$i']);
    expect(queue.source.rolling, isTrue, reason: 'the rest is still to come');
  });

  testWidgets('an album plays under the name its card showed', (tester) async {
    final repo = FakeRepository()
      ..facetItems['album ${_album.substring(3)}'] = <ItemSummary>[
        _track('tr-01JZX5N8QW3F4V9T2B7KDTRACK1', 1),
      ];
    final container = playbackContainer(repo: repo, engine: FakeEngine());
    final ref = await _ref(tester, container);

    await playAlbumPid(ref, _album, label: 'Salt Harbour Deluxe');
    await tester.pumpAndSettle();

    expect(
      container.read(queueControllerProvider).source.label,
      'Salt Harbour Deluxe',
    );
  });

  testWidgets('an album with nothing in it leaves the queue alone', (
    tester,
  ) async {
    final repo = FakeRepository();
    final container = playbackContainer(repo: repo, engine: FakeEngine());
    final ref = await _ref(tester, container);

    await playAlbumPid(ref, _album, label: 'Salt Harbour');
    await tester.pumpAndSettle();
    expect(container.read(queueControllerProvider).isEmpty, isTrue);
  });

  testWidgets('an album that could not be read is on the bell until it '
      'plays', (tester) async {
    final repo = FakeRepository()
      ..facetItems['album ${_album.substring(3)}'] = <ItemSummary>[
        _track('tr-01JZX5N8QW3F4V9T2B7KDTRACK1', 1),
      ]
      ..listError = const WaxDeckApiException(
        code: 'unavailable',
        message: 'the server is restarting',
        statusCode: 503,
      );
    final container = playbackContainer(
      repo: repo,
      engine: FakeEngine(),
      extra: [signedInAccountProvider.overrideWith((ref) => 'us-1')],
    );
    final ref = await _ref(tester, container);

    // Twice, which one row says.
    await playAlbumPid(ref, _album, label: 'Salt Harbour');
    await playAlbumPid(ref, _album, label: 'Salt Harbour');
    await tester.pumpAndSettle();
    final row = container.read(localNotificationsProvider).single;
    expect(row.count, 2);
    expect(row.location, WaxRoute.musicBucket(MusicDimension.albums, _album));
    expect(container.read(unseenNotificationsProvider), 1);

    repo.listError = null;
    await playAlbumPid(ref, _album, label: 'Salt Harbour');
    await tester.pumpAndSettle();
    expect(container.read(localNotificationsProvider), isEmpty);
  });

  testWidgets('a playlist plays its members as the playlist, shuffled too', (
    tester,
  ) async {
    final first = testItem('tr-01JZX5N8QW3F4V9T2B7KDTRACK1', title: 'One');
    final second = testItem('tr-01JZX5N8QW3F4V9T2B7KDTRACK2', title: 'Two');
    final repo = FakeRepository(items: <ItemSummary>[first, second]);
    final playlist = await repo.createPlaylist(
      name: 'Road',
      kind: 'static',
      itemPids: <String>[first.pid, second.pid],
    );
    final container = playbackContainer(repo: repo, engine: FakeEngine());
    final ref = await _ref(tester, container);

    await playPlaylistPid(ref, playlist.pid, shuffle: true);
    await tester.pumpAndSettle();

    final queue = container.read(queueControllerProvider);
    expect(
      <String>{for (final e in queue.entries) e.pid},
      <String>{first.pid, second.pid},
    );
    expect(queue.shuffled, isTrue);
    expect(queue.source.kind, QueueSourceKind.playlist);
    expect(queue.source.pid, playlist.pid);
    expect(queue.source.label, 'Road');
  });

  testWidgets('a long playlist starts from its first page', (tester) async {
    final members = <ItemSummary>[
      for (var i = 0; i < 600; i++)
        testItem('tr-LONG${i.toString().padLeft(4, '0')}', title: 'Track $i'),
    ];
    final repo = FakeRepository(items: members);
    final playlist = await repo.createPlaylist(
      name: 'Long Road',
      kind: 'static',
      itemPids: <String>[for (final item in members) item.pid],
    );
    final container = playbackContainer(repo: repo, engine: FakeEngine());
    final ref = await _ref(tester, container);

    // In order the queue keeps only the first 500, so one page starts it,
    // and the queue draws the rest as it plays.
    container.listen(queueRefillProvider, (_, _) {});
    await playPlaylistPid(ref, playlist.pid);
    await tester.pumpAndSettle();
    expect(repo.playlistItemPageCalls, <String>[playlist.pid]);
    expect(container.read(queueControllerProvider).entries, hasLength(500));

    container.read(queueControllerProvider.notifier).jumpTo(499);
    await tester.pumpAndSettle();
    expect(container.read(queueControllerProvider).pids.last, 'tr-LONG0599');

    // A shuffle draws from the whole list.
    repo.playlistItemPageCalls.clear();
    await playPlaylistPid(ref, playlist.pid, shuffle: true);
    await tester.pumpAndSettle();
    expect(repo.playlistItemPageCalls, hasLength(2));
  });

  testWidgets('a playlist that will not load says so at once', (tester) async {
    final repo = FakeRepository()
      ..getPlaylistError = const WaxDeckApiException(
        code: 'unavailable',
        message: 'the server is restarting',
        statusCode: 503,
      );
    final container = playbackContainer(repo: repo, engine: FakeEngine());
    final ref = await _ref(tester, container);

    unawaited(playPlaylistPid(ref, 'pl-1'));
    await tester.pump(const Duration(seconds: 1));
    expect(container.read(shellMessagesProvider), isNotNull);
    expect(container.read(queueControllerProvider).isEmpty, isTrue);
  });
}
