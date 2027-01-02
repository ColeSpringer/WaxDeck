import 'package:flutter/widgets.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/notifications/notifications_binder.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/notifications/notifications_screen.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/sync/server_event_bus.dart';
import 'package:waxdeck/src/sync/sync_providers.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'left_page.dart';
import 'router_stack.dart';

const _session = SessionState(
  authenticated: true,
  user: WaxDeckUser(id: 'us-1', username: 'ada', roles: ['admin']),
);

const _health = ServerSyncEvent(kind: 'health');

TagsOwed _owes(String pid, List<String> keys, {bool unwritten = false}) =>
    TagsOwed(pid: pid, keys: keys, unwritten: unwritten);

/// Answers the question once [asked] has run.
class _Slow extends FakeRepository {
  _Slow() : super(sessionState: _session);

  void Function()? asked;

  @override
  Future<List<TagsOwed>> listTagsOwed(List<String> pids) async {
    final answer = await super.listTagsOwed(pids);
    asked?.call();
    return answer;
  }
}

/// Keeps one row, in words of its own, about the files of [subjects].
void _owe(ProviderContainer container, List<String> subjects) => container
    .read(shellMessengerProvider)
    .problem(
      subjects.join(' '),
      about: NotificationKind.library,
      channel: ShellChannel.tagsOwed,
      subject: subjects.first,
      alsoSubjects: subjects.skip(1).toList(),
    );

/// The subjects still open on the bell, by row.
List<Set<String>> _open(ProviderContainer container) => [
  for (final row in bellRows(container))
    {for (final saying in row.sayings) ...saying.open},
];

void main() {
  late ServerEventBus bus;

  setUp(() => bus = ServerEventBus());
  tearDown(() => bus.dispose());

  /// A session over [repo] whose bell hears [bus], its stored rows read.
  Future<ProviderContainer> session(
    WidgetTester tester,
    FakeRepository repo, {
    ClientSettingsStore? settings,
  }) async {
    final container = appContainer(
      repo: repo,
      settings: settings,
      extra: [
        serverEventBusProvider.overrideWithValue(bus),
        syncEngineProvider.overrideWithValue(null),
      ],
    );
    await container.read(authControllerProvider.future);
    final alive = container.listen(notificationsBinderProvider, (_, _) {});
    addTearDown(alive.close);
    await tester.pump();
    return container;
  }

  Future<void> tell(WidgetTester tester, {int times = 1}) async {
    for (var i = 0; i < times; i++) {
      bus.add(_health);
      await tester.pump(const Duration(milliseconds: 50));
    }
    await tester.pump(const Duration(seconds: 1));
  }

  FakeRepository signedIn() => FakeRepository(sessionState: _session);

  group('a row about files that kept their old tags', () {
    // What each part's row waits for, and something else its files may owe.
    for (final (subject, keys, other) in const [
      ('title:tr-1', ['title'], 'genre'),
      ('artist:tr-1', ['artist', 'credit.artist'], 'title'),
      ('album_artist:tr-1', ['album_artist', 'credit.album_artist'], 'album'),
      ('credit.composer:tr-1', ['credit.composer', 'composer'], 'artist'),
      ('credit.lyricist:tr-1', ['credit.lyricist'], 'credit.composer'),
      ('year:tr-1', ['year', 'date'], 'title'),
      ('tag.MOOD:tr-1', ['tag.MOOD'], 'tag.KEY'),
      ('unofficial:tr-1', ['tag.RELEASESTATUS'], 'tag.MOOD'),
      ('cover:tr-1', ['art'], 'album.art'),
      ('origin:bk-1', ['acquisition'], 'art'),
      (
        'release:tr-1',
        ['album.mbid', 'release_group.mbid', 'album.label', 'album.country'],
        'mbid',
      ),
      ('label:al-1', ['album.label'], 'album.barcode'),
      ('sort:al-1', ['album.sort'], 'album_sort'),
      ('cover:al-1', ['album.art'], 'art'),
      (
        'strips:al-1',
        ['album.mbid', 'album.label', 'album.barcode', 'album.catalog_number'],
        'release_group.mbid',
      ),
      ('album:al-1', ['album'], 'album.label'),
      ('genre:al-1', ['genre'], 'album'),
      ('media:al-1', ['media'], 'album.media'),
      ('credits:al-1', ['credit.composer', 'composer'], 'album'),
      ('mbid:rg-1', ['release_group.mbid'], 'album.mbid'),
      ('strips:rg-1', ['release_group.mbid'], 'album.label'),
      ('sort:ar-1', ['artist.sort'], 'artist.mbid'),
      ('mbid:ar-1', ['artist.mbid'], 'artist.sort'),
      ('strips:ar-1', ['artist.mbid'], 'artist.sort'),
      ('name:ar-1', ['artist', 'credit.performer', 'narrator'], 'title'),
    ]) {
      testWidgets('$subject goes with its own value', (tester) async {
        final repo = signedIn();
        final container = await session(tester, repo);
        final pid = subject.split(':').last;
        _owe(container, [subject]);
        for (final key in keys) {
          repo.tagsOwedByPid[pid] = _owes(pid, [key]);
          await tell(tester);
          expect(_open(container), hasLength(1), reason: key);
        }
        repo.tagsOwedByPid[pid] = _owes(pid, [other]);
        await tell(tester);
        expect(_open(container), isEmpty);
      });
    }

    testWidgets('goes with what its files were written, the rest of it and '
        'another staying', (tester) async {
      final repo = signedIn();
      final container = await session(tester, repo);
      _owe(container, ['label:al-1', 'country:al-1']);
      _owe(container, ['title:tr-1', 'title:tr-2']);
      repo.tagsOwedByPid['tr-2'] = _owes('tr-2', ['title']);
      await tell(tester);
      expect(_open(container), [
        {'title:tr-2'},
      ]);
      expect(container.read(unseenNotificationsProvider), 1);
      repo.tagsOwedByPid.clear();
      await tell(tester);
      expect(container.read(unseenNotificationsProvider), 0);
    });

    testWidgets('stays while a write there was refused', (tester) async {
      final repo = signedIn();
      final container = await session(tester, repo);
      _owe(container, ['title:tr-1']);
      repo.tagsOwedByPid['tr-1'] = _owes('tr-1', [], unwritten: true);
      await tell(tester);
      expect(_open(container), hasLength(1));
    });

    testWidgets('goes with a record that is gone, and the lyrics only then', (
      tester,
    ) async {
      final repo = signedIn();
      final container = await session(tester, repo);
      _owe(container, ['lyrics:tr-1']);
      await tell(tester);
      expect(_open(container), hasLength(1));
      repo.tagsOwedByPid['tr-1'] = null;
      await tell(tester);
      expect(_open(container), isEmpty);
    });

    testWidgets('of a change of kind is asked of nobody', (tester) async {
      final repo = signedIn();
      final container = await session(tester, repo);
      _owe(container, ['kind:01JZX5N8QW3F4V9T2B7KD3M9R6']);
      await tell(tester);
      expect(repo.listTagsOwedCalls, isEmpty);
      expect(_open(container), hasLength(1));
    });

    testWidgets('said again while the question was out stays', (tester) async {
      final repo = _Slow();
      final container = await session(tester, repo);
      _owe(container, ['title:tr-1']);
      _owe(container, ['genre:tr-1']);
      repo.asked = () => _owe(container, ['title:tr-1']);
      await tell(tester);
      expect(_open(container), [
        {'title:tr-1'},
      ]);
      repo.asked = null;
      await tell(tester);
      expect(_open(container), isEmpty);
    });

    testWidgets('stays, and nothing is said, where the server does not '
        'answer', (tester) async {
      final repo = signedIn()
        ..listTagsOwedError = const WaxDeckApiException(
          code: 'network',
          message: 'no route',
        );
      final container = await session(tester, repo);
      _owe(container, ['title:tr-1']);
      await tell(tester);
      expect(repo.listTagsOwedCalls, hasLength(1));
      expect(_open(container), hasLength(1));
    });
  });

  testWidgets('a burst asks once, and no rows ask nothing', (tester) async {
    final repo = signedIn();
    final container = await session(tester, repo);
    await tell(tester, times: 5);
    expect(repo.listTagsOwedCalls, isEmpty);
    _owe(container, ['title:tr-1', 'genre:tr-1', 'label:al-1']);
    await tell(tester, times: 5);
    expect(repo.listTagsOwedCalls.single, ['tr-1', 'al-1']);
  });

  testWidgets('more than a question holds goes in pieces', (tester) async {
    final repo = signedIn();
    final container = await session(tester, repo);
    _owe(container, [for (var i = 0; i < 230; i++) 'genre:tr-$i']);
    await tell(tester);
    expect(repo.listTagsOwedCalls.map((pids) => pids.length), [100, 100, 30]);
    expect(_open(container), isEmpty);
  });

  testWidgets('a row kept from the last session goes as the next starts', (
    tester,
  ) async {
    final store = MemoryClientSettingsStore();
    final repo = signedIn();
    final last = await session(tester, repo, settings: store);
    _owe(last, ['title:tr-1']);
    _owe(last, ['genre:tr-2']);
    await tester.pump();
    repo.tagsOwedByPid['tr-2'] = _owes('tr-2', ['genre']);
    expect(repo.listTagsOwedCalls, isEmpty);

    final next = await session(tester, repo, settings: store);
    await tester.pump();
    expect(repo.listTagsOwedCalls, hasLength(1));
    expect(_open(next), [
      {'genre:tr-2'},
    ]);
  });

  testWidgets('going to the Notifications screen asks', (tester) async {
    final repo = signedIn();
    final container = appContainer(repo: repo);
    await pumpApp(tester, const SizedBox(), container: container);
    await container.read(authControllerProvider.future);
    _owe(container, ['title:tr-1']);
    await tester.pumpAndSettle();
    expect(repo.listTagsOwedCalls, isEmpty);
    routerOf(tester).go(WaxRoute.notifications);
    await tester.pumpAndSettle();
    expect(find.byType(NotificationsScreen), findsOneWidget);
    expect(repo.listTagsOwedCalls, hasLength(1));
    expect(_open(container), isEmpty);
  });
}
