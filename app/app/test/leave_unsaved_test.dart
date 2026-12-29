import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/library/item_delete.dart';
import 'package:waxdeck/src/library/item_kind.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/player/player_screen.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/shell/navigation_history.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fake_browser.dart';
import 'fakes.dart';

// Leaving an editor with unsaved typing asks first, by every back.

const _album = 'al-01JZX5N8QW3F4V9T2B7KDALBUM';
const _artist = 'ar-01JZX5N8QW3F4V9T2B7KDARTIS';
const _group = 'rg-01JZX5N8QW3F4V9T2B7KDGROUP';
const _twin = 'ar-01JZX5N8QW3F4V9T2B7KDTWIN0';

/// Each editor by the pid it opens on, with a field to type in.
const _editors = {
  "a track's": ('tr-A', 'title'),
  "an album's": (_album, 'label'),
  "an artist's": (_artist, 'sort'),
  "a release group's": (_group, 'sort'),
};

enum _Back { arrow, system, browser }

Finder _byId(String id) => find.bySemanticsIdentifier(id);
Finder _field(String name) => _byId(SemanticsIds.metadataField(name));
final _question = _byId(SemanticsIds.workbenchDiscardConfirm);

FakeRepository _repo() {
  final tracks = [testItem('tr-A', title: 'Salt Harbour')];
  final repo = FakeRepository(
    sessionState: const SessionState(
      authenticated: true,
      user: WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']),
    ),
    items: tracks,
  );
  repo.albums[_album] = const AlbumDetail(
    pid: _album,
    title: 'Long Exposure',
    itemCount: 1,
  );
  repo.facetItems['album ${_album.substring(3)}'] = tracks;
  repo.facetItems['artist ${_artist.substring(3)}'] = tracks;
  repo.facetItems['release-group ${_group.substring(3)}'] = tracks;
  for (final (pid, kind) in [
    (_artist, EntityCardKind.artist),
    (_twin, EntityCardKind.artist),
    (_group, EntityCardKind.releaseGroup),
  ]) {
    repo.entityCards[pid] = EntityCard(pid: pid, title: 'Nightjar', kind: kind);
  }
  repo.itemFieldsByPid['tr-A'] = {'title': 'Salt Harbour'};
  return repo;
}

/// The whole app with [pid]'s editor pushed over Music, in a browser's tab
/// unless [native].
Future<(GoRouter, FakeBrowser?)> _open(
  WidgetTester tester,
  FakeRepository repo,
  String pid, {
  bool native = false,
  Size size = const Size(1600, 1200),
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final browser = native ? null : FakeBrowser();
  final container = appContainer(
    repo: repo,
    extra: [
      if (browser != null) browserHistoryProvider.overrideWithValue(browser),
    ],
  );
  await pumpWholeApp(tester, container: container);
  final router = container.read(routerProvider)..go(WaxRoute.music);
  await tester.pumpAndSettle();
  unawaited(router.push<void>(WaxRoute.metadata(pid)));
  await tester.pumpAndSettle();
  return (router, browser);
}

String _top(GoRouter router) => pageOnTop(router)!.location;

/// The locations [browser] has the tab on, bottom first.
List<String> _shown(FakeBrowser browser) => [
  browser.location,
  ...browser.pushes,
];

Future<void> _systemBack(WidgetTester tester) async {
  await tester.binding.defaultBinaryMessenger.handlePlatformMessage(
    'flutter/navigation',
    const JSONMethodCodec().encodeMethodCall(const MethodCall('popRoute')),
    (_) {},
  );
  await tester.pumpAndSettle();
}

Future<void> _press(
  WidgetTester tester,
  _Back way,
  FakeBrowser? browser,
) async {
  switch (way) {
    case _Back.arrow:
      await tester.tap(_byId(SemanticsIds.navBack));
    case _Back.system:
      await _systemBack(tester);
    case _Back.browser:
      browser!.goBack();
  }
  await tester.pumpAndSettle();
}

Future<void> _type(WidgetTester tester, String field, String text) async {
  await tester.enterText(_field(field), text);
  await tester.pumpAndSettle();
}

Future<void> _answer(WidgetTester tester, {required bool discard}) async {
  await tester.tap(discard ? _question : find.text('Cancel'));
  await tester.pumpAndSettle();
}

Future<void> _save(WidgetTester tester) async {
  await tester.ensureVisible(_byId(SemanticsIds.metadataSave));
  await tester.pumpAndSettle();
  await tester.tap(_byId(SemanticsIds.metadataSave));
}

Future<void> _tab(WidgetTester tester, String name) async {
  await tester.tap(_byId(SemanticsIds.navDestination(name)).first);
  await tester.pumpAndSettle();
}

/// A track's editor over Music, with pages of no tab before both, so every
/// back past the editor's own takes it away.
Future<(GoRouter, FakeBrowser)> _openDeep(WidgetTester tester) async {
  final (router, browser) = await _open(tester, _repo(), 'tr-A');
  for (final to in [
    WaxRoute.notifications,
    WaxRoute.uploads,
    WaxRoute.tasks,
    WaxRoute.notifications,
    WaxRoute.uploads,
    WaxRoute.tasks,
    WaxRoute.music,
  ]) {
    router.go(to);
    await tester.pumpAndSettle();
  }
  unawaited(router.push<void>(WaxRoute.metadata('tr-A')));
  await tester.pumpAndSettle();
  return (router, browser!);
}

/// Pumps [ms] of frames, for a tab's late steps no frame waits for.
Future<void> _run(WidgetTester tester, [int ms = 1200]) async {
  for (var i = 0; i < ms ~/ 20; i++) {
    await tester.pump(const Duration(milliseconds: 20));
  }
}

/// Goes to [place] by the command palette.
Future<void> _palette(WidgetTester tester, String place) async {
  await tester.sendKeyDownEvent(LogicalKeyboardKey.controlLeft);
  await tester.sendKeyEvent(LogicalKeyboardKey.keyK);
  await tester.sendKeyUpEvent(LogicalKeyboardKey.controlLeft);
  await tester.pumpAndSettle();
  await tester.enterText(
    find.descendant(
      of: _byId(SemanticsIds.commandPalette),
      matching: find.byType(EditableText),
    ),
    place,
  );
  await tester.pumpAndSettle();
  await tester.testTextInput.receiveAction(TextInputAction.search);
  await tester.pumpAndSettle();
}

BuildContext _anywhere(WidgetTester tester) =>
    tester.element(find.byType(WaxScaffold).first);

ShellMessenger _messenger(WidgetTester tester) =>
    ProviderScope.containerOf(_anywhere(tester)).read(shellMessengerProvider);

void main() {
  for (final MapEntry(key: whose, value: (pid, field)) in _editors.entries) {
    group('$whose editor', () {
      for (final way in _Back.values) {
        testWidgets("asks before the ${way.name}'s back drops typing", (
          tester,
        ) async {
          final (router, browser) = await _open(
            tester,
            _repo(),
            pid,
            native: way == _Back.system,
          );
          await _type(tester, field, 'Half typed');

          await _press(tester, way, browser);
          expect(_question, findsOneWidget);
          await _answer(tester, discard: false);
          expect(_top(router), WaxRoute.metadata(pid));
          expect(find.text('Half typed'), findsOneWidget);
          if (browser != null) {
            expect(_shown(browser), [WaxRoute.music, WaxRoute.metadata(pid)]);
          }

          await _press(tester, way, browser);
          await _answer(tester, discard: true);
          expect(_top(router), WaxRoute.music);
          expect(_question, findsNothing);
          if (browser != null) {
            expect(_shown(browser), [WaxRoute.music]);
            // The entry left lies ahead still.
            browser.goForward();
            await tester.pumpAndSettle();
            expect(_top(router), WaxRoute.metadata(pid));
            expect(find.text('Half typed'), findsNothing);
          }
        });

        testWidgets("lets the ${way.name}'s back go with nothing unsaved", (
          tester,
        ) async {
          final (router, browser) = await _open(
            tester,
            _repo(),
            pid,
            native: way == _Back.system,
          );
          await _type(tester, field, 'Half typed');
          await _save(tester);
          await tester.pumpAndSettle();

          await _press(tester, way, browser);
          expect(_question, findsNothing);
          expect(_top(router), WaxRoute.music);
        });
      }

      testWidgets(
        'lets back go while the save of what is typed is on its way',
        (tester) async {
          final repo = _repo();
          final gate = Completer<void>();
          repo
            ..editEntityGate = gate
            ..editItemMetadataGate = gate;
          final (router, browser) = await _open(tester, repo, pid);
          await _type(tester, field, 'Half typed');
          await _save(tester);
          await tester.pump();
          await tester.tap(_byId(SemanticsIds.navBack));
          await tester.pump();
          await tester.pump(const Duration(seconds: 1));
          expect(_question, findsNothing);
          expect(_top(router), WaxRoute.music);
          expect(_shown(browser!), [WaxRoute.music]);
          gate.complete();
          await tester.pumpAndSettle();
        },
      );
    });
  }

  testWidgets("a save that merges its artist takes the survivor's page "
      'unasked', (tester) async {
    final repo = _repo()
      ..entityEditResult = const MetadataEditResult(
        applied: true,
        mergedInto: _twin,
      );
    repo.facetItems['artist ${_twin.substring(3)}'] = [testItem('tr-A')];
    final (router, _) = await _open(tester, repo, _artist);
    await _type(tester, 'sort', 'Half typed');
    await _save(tester);
    await tester.pumpAndSettle();
    expect(_question, findsNothing);
    expect(_top(router), WaxRoute.metadata(_twin));
  });

  testWidgets("a name typed in an artist's rename section is asked about", (
    tester,
  ) async {
    final (router, browser) = await _open(tester, _repo(), _artist);
    final name = _byId(SemanticsIds.entityRenameField('name'));
    await tester.ensureVisible(name);
    await tester.enterText(name, 'Half typed');
    await tester.pumpAndSettle();
    await _press(tester, _Back.browser, browser);
    expect(_question, findsOneWidget);
    await _answer(tester, discard: true);
    expect(_top(router), WaxRoute.music);
  });

  testWidgets("a browser's jump back past the editor's own is held whole", (
    tester,
  ) async {
    final (router, browser) = await _open(tester, _repo(), _album);
    unawaited(router.push<void>(WaxRoute.metadata('tr-A')));
    await tester.pumpAndSettle();
    await _type(tester, 'title', 'Half typed');
    final entries = browser!.entries.length;
    final editors = [WaxRoute.metadata(_album), WaxRoute.metadata('tr-A')];

    browser.jump(-2);
    await tester.pumpAndSettle();
    await _answer(tester, discard: false);
    expect(find.text('Half typed'), findsOneWidget);
    expect(_shown(browser), [WaxRoute.music, ...editors]);

    browser.jump(-2);
    await tester.pumpAndSettle();
    await _answer(tester, discard: true);
    expect(_top(router), WaxRoute.music);
    expect(_shown(browser), [WaxRoute.music]);
    expect(browser.entries, hasLength(entries));
  });

  inEveryTab('late steps', () {
    testWidgets("asks where the browser's steps land late", (tester) async {
      final (router, browser) = await _open(tester, _repo(), 'tr-A');
      browser!.latency = const Duration(milliseconds: 80);
      await _type(tester, 'title', 'Half typed');
      for (final way in [_Back.browser, _Back.arrow]) {
        await _press(tester, way, browser);
        await tester.pump(const Duration(milliseconds: 100));
        await tester.pumpAndSettle();
        await _answer(tester, discard: false);
        expect(_shown(browser), [WaxRoute.music, WaxRoute.metadata('tr-A')]);
      }
      await _press(tester, _Back.browser, browser);
      await tester.pump(const Duration(milliseconds: 100));
      await tester.pumpAndSettle();
      await _answer(tester, discard: true);
      await tester.pump(const Duration(milliseconds: 100));
      await tester.pumpAndSettle();
      expect(_top(router), WaxRoute.music);
      expect(_shown(browser), [WaxRoute.music]);
    });
  });

  testWidgets("an editor opened by its link asks before the system's back", (
    tester,
  ) async {
    tester.platformDispatcher.defaultRouteNameTestValue = WaxRoute.metadata(
      _artist,
    );
    addTearDown(tester.platformDispatcher.clearDefaultRouteNameTestValue);
    final container = appContainer(repo: _repo());
    await pumpWholeApp(tester, container: container);
    final router = container.read(routerProvider);
    await tester.ensureVisible(_field('sort'));
    await _type(tester, 'sort', 'Half typed');
    await _systemBack(tester);
    await _answer(tester, discard: false);
    expect(_top(router), WaxRoute.metadata(_artist));
    await _systemBack(tester);
    await _answer(tester, discard: true);
    expect(_top(router), WaxRoute.home);
  });

  testWidgets("a phone's album sheet asks before its release group's editor "
      'takes its place', (tester) async {
    final repo = _repo();
    repo.albums[_album] = const AlbumDetail(
      pid: _album,
      title: 'Long Exposure',
      itemCount: 1,
      releaseGroupPid: _group,
    );
    final (router, _) = await _open(
      tester,
      repo,
      _album,
      size: const Size(400, 900),
    );
    await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
    await tester.pumpAndSettle();
    await tester.ensureVisible(_field('label'));
    await _type(tester, 'label', 'Half typed');
    Future<void> door() async {
      final group = _byId(SemanticsIds.albumEditReleaseGroup);
      await tester.ensureVisible(group);
      await tester.pumpAndSettle();
      await tester.tap(group);
      await tester.pumpAndSettle();
    }

    await door();
    await _answer(tester, discard: false);
    expect(find.text('Half typed'), findsOneWidget);
    await door();
    await _answer(tester, discard: true);
    expect(_top(router), WaxRoute.metadata(_group));
  });

  inEveryTab('several browser backs', () {
    for (final ahead in [0, 1, 2]) {
      for (final late in [0, 80]) {
        testWidgets('several browser backs at once are one question, $ahead '
            'entries ahead, landing after $late ms', (tester) async {
          final (router, browser) = await _open(tester, _repo(), 'tr-A');
          for (final to in [WaxRoute.books, WaxRoute.radio].take(ahead)) {
            router.go(to);
            await tester.pumpAndSettle();
          }
          if (ahead > 0) browser!.jump(-ahead);
          await tester.pumpAndSettle();
          await _type(tester, 'title', 'Half typed');
          if (late > 0) browser!.latency = Duration(milliseconds: late);
          final editor = [WaxRoute.music, WaxRoute.metadata('tr-A')];
          final steps = browser!.backs + browser.forwards;

          browser
            ..goBack()
            ..goBack();
          await _run(tester);
          expect(_question, findsOneWidget);
          expect(_shown(browser), editor);
          // Several more close it, as they close any dialog.
          browser
            ..goBack()
            ..goBack();
          await _run(tester);
          expect(_question, findsNothing);
          expect(_shown(browser), editor);
          expect(_top(router), WaxRoute.metadata('tr-A'));
          expect(find.text('Half typed'), findsOneWidget);
          expect(browser.backs + browser.forwards - steps, lessThan(7));

          browser.goBack();
          await _run(tester);
          await tester.tap(_question);
          await _run(tester);
          expect(_question, findsNothing);
          expect(_top(router), WaxRoute.music);
          expect(_shown(browser), [WaxRoute.music]);
        });
      }
    }

    testWidgets("the browser's back again closes the question alone, one the "
        'arrow brought up too', (tester) async {
      final (router, browser) = await _open(tester, _repo(), 'tr-A');
      router.go(WaxRoute.books);
      await tester.pumpAndSettle();
      browser!.goBack();
      await tester.pumpAndSettle();
      await _type(tester, 'title', 'Half typed');
      for (final way in [_Back.browser, _Back.arrow]) {
        await _press(tester, way, browser);
        expect(_question, findsOneWidget);
        browser
          ..goBack()
          ..goBack();
        await _run(tester);
        expect(_question, findsNothing);
        expect(_shown(browser), [WaxRoute.music, WaxRoute.metadata('tr-A')]);
        expect(find.text('Half typed'), findsOneWidget);
      }
      expect(_top(router), WaxRoute.metadata('tr-A'));
    });

    for (final (what, gap, presses) in [
      ('a double press', 80, 2),
      ('a held key', 33, 6),
    ]) {
      testWidgets('$what of back over typing drops none of it, and the page '
          'and its address stay', (tester) async {
        final (router, browser) = await _openDeep(tester);
        await _type(tester, 'title', 'Half typed');
        browser.latency = const Duration(milliseconds: 90);
        final editor = [WaxRoute.music, WaxRoute.metadata('tr-A')];
        for (var i = 0; i < presses; i++) {
          browser.goBack();
          await tester.pump(Duration(milliseconds: gap));
        }
        await _run(tester);
        expect(_top(router), WaxRoute.metadata('tr-A'));
        expect(find.text('Half typed'), findsOneWidget);
        expect(_shown(browser), editor);

        // Where the presses closed the question they brought up, one more
        // brings it up again.
        if (_question.evaluate().isEmpty) {
          browser.goBack();
          await _run(tester);
        }
        await tester.tap(_question);
        await _run(tester);
        expect(_top(router), WaxRoute.music);
        expect(_shown(browser), [WaxRoute.music]);
      });
    }
  });

  group('a tab that never comes back', () {
    testWidgets('leaves the page with its typing, asks once, and has its '
        'address written over the entry it is on', (tester) async {
      final (router, browser) = await _openDeep(tester);
      await _type(tester, 'title', 'Half typed');
      browser.deaf = true;
      final editor = [WaxRoute.music, WaxRoute.metadata('tr-A')];

      browser
        ..goBack()
        ..goBack();
      await _run(tester, 6000);
      expect(browser.forwards, 6, reason: 'asked, and five times again');
      expect(_question, findsOneWidget);
      expect(find.text('Half typed'), findsOneWidget);
      expect(_shown(browser), editor);

      // Another closes the question, and still nothing is dropped.
      browser.goBack();
      await _run(tester, 6000);
      expect(_question, findsNothing);
      expect(_top(router), WaxRoute.metadata('tr-A'));
      expect(find.text('Half typed'), findsOneWidget);
      expect(_shown(browser), editor);

      await _press(tester, _Back.arrow, browser);
      await tester.tap(_question);
      await _run(tester, 6000);
      expect(_top(router), WaxRoute.music);
      expect(_shown(browser), [WaxRoute.music]);
    });

    testWidgets('goes to the page before once the typing is let go', (
      tester,
    ) async {
      final (router, browser) = await _openDeep(tester);
      await _type(tester, 'title', 'Half typed');
      browser.deaf = true;
      browser.goBack();
      await _run(tester, 3000);
      await tester.tap(_question);
      await _run(tester, 3000);
      expect(_top(router), WaxRoute.music);
      expect(_shown(browser), [WaxRoute.music]);
    });

    testWidgets("keeps what a phone's album sheet holds, and asks once", (
      tester,
    ) async {
      final (router, browser) = await _open(
        tester,
        _repo(),
        _album,
        size: const Size(400, 900),
      );
      await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
      await tester.pumpAndSettle();
      await tester.ensureVisible(_field('label'));
      await _type(tester, 'label', 'Half typed');
      browser!.deaf = true;
      browser.goBack();
      await _run(tester, 3000);
      expect(_question, findsOneWidget);
      await _answer(tester, discard: false);
      await _run(tester, 6000);
      expect(_question, findsNothing);
      expect(find.text('Half typed'), findsOneWidget);
      expect(_top(router), WaxRoute.metadata(_album));
      expect(_shown(browser), [WaxRoute.music, WaxRoute.metadata(_album)]);
    });
  });

  group('the command palette', () {
    testWidgets("asks before it goes to the editor's own tab", (tester) async {
      final (router, _) = await _open(tester, _repo(), 'tr-A');
      await _type(tester, 'title', 'Half typed');
      await _palette(tester, 'Music');
      await _answer(tester, discard: false);
      expect(find.text('Half typed'), findsOneWidget);
      await _palette(tester, 'Music');
      await _answer(tester, discard: true);
      expect(_top(router), WaxRoute.music);
    });

    testWidgets('goes to another tab unasked, the typing kept', (tester) async {
      final (router, _) = await _open(tester, _repo(), 'tr-A');
      await _type(tester, 'title', 'Half typed');
      await _palette(tester, 'Books');
      expect(_question, findsNothing);
      expect(_top(router), WaxRoute.books);
      await _tab(tester, 'music');
      expect(find.text('Half typed'), findsOneWidget);
    });
  });

  for (final linked in [true, false]) {
    testWidgets("the player's Edit metadata for another track "
        '${linked ? 'asks before it takes the place of' : 'leaves alone'} '
        "${linked ? 'an editor' : "a tab's editor"}", (tester) async {
      final repo = _repo();
      final other = testItem('tr-B', title: 'Nightjar');
      repo.itemFieldsByPid['tr-B'] = {'title': 'Nightjar'};
      final (router, _) = await _open(tester, repo, 'tr-A');
      if (linked) {
        router.go(WaxRoute.metadata('tr-A'));
        await tester.pumpAndSettle();
      }
      await _type(tester, 'title', 'Half typed');
      ProviderScope.containerOf(tester.element(find.byType(WaxScaffold).first))
          .read(nowPlayingProvider.notifier)
          .play(
            [other],
            source: const QueueSource(kind: QueueSourceKind.single, label: 'x'),
          );
      await tester.pumpAndSettle();
      unawaited(router.push<void>(WaxRoute.nowPlaying));
      await tester.pumpAndSettle();
      Future<void> edit() async {
        await tester.tap(_byId(SemanticsIds.playerMore));
        await tester.pumpAndSettle();
        await tester.tap(find.text('Edit metadata').last);
        await tester.pumpAndSettle();
      }

      await edit();
      if (linked) {
        await _answer(tester, discard: false);
        expect(_top(router), WaxRoute.nowPlaying);
        await edit();
        await _answer(tester, discard: true);
      }
      expect(_question, findsNothing);
      expect(_top(router), WaxRoute.metadata('tr-B'));
    });
  }

  group('work that is not the save of what is typed', () {
    testWidgets('a fill of the album', (tester) async {
      final repo = _repo()..albumFillGate = Completer<void>();
      repo.albums[_album] = const AlbumDetail(
        pid: _album,
        title: 'Long Exposure',
        itemCount: 1,
        mbid: 'b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d',
        mayFill: true,
      );
      final (_, browser) = await _open(tester, repo, _album);
      await _type(tester, 'label', 'Half typed');
      await tester.ensureVisible(_byId(SemanticsIds.albumFill));
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.albumFill));
      await tester.pump();
      browser!.goBack();
      for (var i = 0; i < 20; i++) {
        await tester.pump(const Duration(milliseconds: 20));
      }
      expect(_question, findsOneWidget);
      repo.albumFillGate!.complete();
      await tester.pumpAndSettle();
    });

    testWidgets("a rename beside an artist's sort name, which its own save "
        'would have sent', (tester) async {
      final repo = _repo()..renameEntityGate = Completer<void>();
      await _open(tester, repo, _artist);
      final name = _byId(SemanticsIds.entityRenameField('name'));
      await tester.ensureVisible(name);
      await tester.enterText(name, 'Nightjars');
      await tester.pumpAndSettle();
      await _type(tester, 'sort', 'Half typed');
      final apply = _byId(SemanticsIds.entityRenameApply);
      await tester.ensureVisible(apply);
      await tester.pumpAndSettle();
      await tester.tap(apply);
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.entityRenameConfirm));
      await tester.pump();
      await tester.pump(const Duration(seconds: 1));
      await tester.tap(_byId(SemanticsIds.navBack));
      await tester.pump();
      await tester.pump(const Duration(seconds: 1));
      expect(_question, findsOneWidget);
      repo.renameEntityGate!.complete();
      await tester.pumpAndSettle();
    });

    for (final MapEntry(key: whose, value: (pid, field)) in _editors.entries) {
      testWidgets('$whose save, with more typed since', (tester) async {
        final gate = Completer<void>();
        final repo = _repo()
          ..editEntityGate = gate
          ..editItemMetadataGate = gate;
        await _open(tester, repo, pid);
        await _type(tester, field, 'Half typed');
        await _save(tester);
        await tester.pump();
        await tester.enterText(_field(field), 'Half typed more');
        await tester.pump();
        await tester.tap(_byId(SemanticsIds.navBack));
        await tester.pump();
        await tester.pump(const Duration(seconds: 1));
        expect(_question, findsOneWidget);
        gate.complete();
        await tester.pumpAndSettle();
      });

      testWidgets('$whose save, with more typed since, swiped back from the '
          "edge as in Safari's installed app", (tester) async {
        final gate = Completer<void>();
        final repo = _repo()
          ..editEntityGate = gate
          ..editItemMetadataGate = gate;
        final (router, _) = await _open(tester, repo, pid);
        await _type(tester, field, 'Half typed');
        await _save(tester);
        await tester.pump();
        await tester.enterText(_field(field), 'Half typed more');
        await tester.pump();
        Future<void> swipe() async {
          final page = tester.getRect(find.byType(Navigator).last);
          await tester.dragFrom(
            page.centerLeft + const Offset(4, 0),
            Offset(page.width * 0.9, 0),
          );
          await tester.pump();
          await tester.pump(const Duration(seconds: 1));
        }

        await swipe();
        expect(_top(router), WaxRoute.metadata(pid));
        expect(find.text('Half typed more'), findsOneWidget);
        gate.complete();
        await tester.pumpAndSettle();
        // Back to what was saved, there is nothing to hold it for.
        await _type(tester, field, 'Half typed');
        await swipe();
        expect(_top(router), WaxRoute.music);
      }, variant: TargetPlatformVariant.only(TargetPlatform.iOS));

      testWidgets('$whose save, refused', (tester) async {
        final repo = _repo();
        final (_, browser) = await _open(tester, repo, pid);
        await _type(tester, field, 'Half typed');
        repo.metadataError = const WaxDeckApiException(
          code: 'forbidden',
          message: 'no',
          statusCode: 403,
        );
        await _save(tester);
        await tester.pumpAndSettle();
        await _press(tester, _Back.browser, browser);
        expect(_question, findsOneWidget);
      });
    }
  });

  group('where the editor stays', () {
    for (final way in [_Back.arrow, _Back.browser]) {
      testWidgets("the ${way.name}'s back to another tab asks nothing, and "
          'the typing is there', (tester) async {
        final (router, browser) = await _open(
          tester,
          _repo(),
          'tr-A',
          native: way == _Back.arrow,
        );
        await _type(tester, 'title', 'Half typed');
        await _tab(tester, 'books');
        await _tab(tester, 'music');
        expect(find.text('Half typed'), findsOneWidget);
        await _press(tester, way, browser);
        expect(_question, findsNothing);
        expect(_top(router), WaxRoute.books);
        await _tab(tester, 'music');
        expect(find.text('Half typed'), findsOneWidget);
      });
    }

    testWidgets("the browser's forward to a page over it asks nothing", (
      tester,
    ) async {
      final (router, browser) = await _open(tester, _repo(), 'tr-A');
      await _type(tester, 'title', 'Half typed');
      unawaited(router.push<void>(WaxRoute.notifications));
      await tester.pumpAndSettle();
      browser!.goBack();
      await tester.pumpAndSettle();
      expect(find.text('Half typed'), findsOneWidget);
      browser.goForward();
      await tester.pumpAndSettle();
      expect(_question, findsNothing);
      expect(_top(router), WaxRoute.notifications);

      // Past both, the page under the one on screen goes too.
      browser.jump(-2);
      await tester.pumpAndSettle();
      expect(_question, findsOneWidget);
      await _answer(tester, discard: true);
      expect(_top(router), WaxRoute.music);
    });
  });

  testWidgets("the system's back on a tab come back to asks, then pops the "
      'editor', (tester) async {
    final (router, _) = await _open(tester, _repo(), 'tr-A', native: true);
    await _type(tester, 'title', 'Half typed');
    await _tab(tester, 'books');
    await _tab(tester, 'music');
    expect(find.text('Half typed'), findsOneWidget);
    await _systemBack(tester);
    await _answer(tester, discard: true);
    expect(_top(router), WaxRoute.music);
  });

  testWidgets('the lit tab asks before it drops the typing, and another tab '
      'does not', (tester) async {
    final (router, browser) = await _open(tester, _repo(), 'tr-A');
    await _tab(tester, 'music');
    expect(_question, findsNothing);
    expect(_top(router), WaxRoute.music);

    unawaited(router.push<void>(WaxRoute.metadata('tr-A')));
    await tester.pumpAndSettle();
    await _type(tester, 'title', 'Half typed');
    await _tab(tester, 'books');
    expect(_question, findsNothing);
    await _tab(tester, 'music');
    await _tab(tester, 'music');
    await _answer(tester, discard: false);
    expect(find.text('Half typed'), findsOneWidget);
    expect(_shown(browser!), [WaxRoute.music, WaxRoute.metadata('tr-A')]);
    await _tab(tester, 'music');
    await _answer(tester, discard: true);
    expect(_top(router), WaxRoute.music);
    expect(_shown(browser), [WaxRoute.music]);
  });

  testWidgets('a track deleted from the player over its own editor takes the '
      'editor with it unasked', (tester) async {
    final repo = _repo();
    final (router, _) = await _open(tester, repo, 'tr-A', native: true);
    await _type(tester, 'title', 'Half typed');
    ProviderScope.containerOf(tester.element(find.byType(WaxScaffold).first))
        .read(nowPlayingProvider.notifier)
        .play([
          testItem('tr-A', title: 'Salt Harbour'),
        ], source: const QueueSource(kind: QueueSourceKind.single, label: 'x'));
    await tester.pumpAndSettle();
    unawaited(router.push<void>(WaxRoute.nowPlaying));
    await tester.pumpAndSettle();
    unawaited(
      confirmDeleteItem(
        tester.element(find.byType(PlayerScreen)),
        pid: 'tr-A',
        title: 'Salt Harbour',
        onDeleted: () => leaveWith(router),
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.byType(WaxButton).last);
    await tester.pumpAndSettle();
    expect(repo.deleteItemsCalls.last.dryRun, isFalse);
    expect(_question, findsNothing);
    expect(_top(router), WaxRoute.music);
  });

  for (final way in _Back.values) {
    testWidgets("the ${way.name}'s back from a form that has the list's place "
        'is the list unasked while its save is on its way', (tester) async {
      final repo = _repo()..editEntityGate = Completer<void>();
      final (router, browser) = await _open(
        tester,
        repo,
        _album,
        native: way == _Back.system,
      );
      await _type(tester, 'label', 'Half typed');
      tester.view.physicalSize = const Size(700, 1200);
      await tester.pumpAndSettle();
      await _save(tester);
      await tester.pump();
      switch (way) {
        case _Back.arrow:
          await tester.tap(_byId(SemanticsIds.navBack));
        case _Back.system:
          unawaited(
            tester.binding.defaultBinaryMessenger.handlePlatformMessage(
              'flutter/navigation',
              const JSONMethodCodec().encodeMethodCall(
                const MethodCall('popRoute'),
              ),
              (_) {},
            ),
          );
        case _Back.browser:
          browser!.goBack();
      }
      for (var i = 0; i < 20; i++) {
        await tester.pump(const Duration(milliseconds: 20));
      }
      expect(_question, findsNothing);
      expect(_top(router), WaxRoute.metadata(_album));
      expect(_byId(SemanticsIds.workbenchPane), findsNothing);
      expect(_byId(SemanticsIds.workbenchList), findsOneWidget);
      repo.editEntityGate!.complete();
      await tester.pumpAndSettle();
      expect(repo.entityEdits, hasLength(1));
    });
  }

  for (final way in _Back.values.skip(1)) {
    testWidgets("the ${way.name}'s back from a workbench form that has the "
        "list's place asks, then is the list", (tester) async {
      final (router, browser) = await _open(
        tester,
        _repo(),
        _album,
        native: way == _Back.system,
      );
      await _type(tester, 'label', 'Half typed');
      tester.view.physicalSize = const Size(700, 1200);
      await tester.pumpAndSettle();
      await _press(tester, way, browser);
      await _answer(tester, discard: true);
      expect(_top(router), WaxRoute.metadata(_album));
      expect(_byId(SemanticsIds.workbenchList), findsOneWidget);
      await _press(tester, way, browser);
      expect(_top(router), WaxRoute.music);
    });

    testWidgets("the ${way.name}'s back from a phone's album sheet asks", (
      tester,
    ) async {
      final (router, browser) = await _open(
        tester,
        _repo(),
        _album,
        native: way == _Back.system,
        size: const Size(400, 900),
      );
      await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
      await tester.pumpAndSettle();
      await tester.ensureVisible(_field('label'));
      await _type(tester, 'label', 'Half typed');

      await _press(tester, way, browser);
      await _answer(tester, discard: false);
      expect(find.text('Half typed'), findsOneWidget);
      await _press(tester, way, browser);
      await _answer(tester, discard: true);
      expect(_byId(SemanticsIds.albumEditor), findsNothing);
      expect(_top(router), WaxRoute.metadata(_album));
    });
  }

  testWidgets("a tap beside a phone's album sheet asks, and closes it at once "
      'with nothing typed', (tester) async {
    await _open(tester, _repo(), _album, size: const Size(400, 900));
    Future<void> sheet() async {
      await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
      await tester.pumpAndSettle();
    }

    await sheet();
    await tester.tapAt(const Offset(200, 5));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.albumEditor), findsNothing);

    await sheet();
    await tester.ensureVisible(_field('label'));
    await _type(tester, 'label', 'Half typed');
    await tester.tapAt(const Offset(200, 5));
    await tester.pumpAndSettle();
    expect(_question, findsOneWidget);
    await _answer(tester, discard: true);
    expect(_byId(SemanticsIds.albumEditor), findsNothing);
  });

  group('a workbench form that has the list\'s place, left for', () {
    /// The album's form in the list's place over a track's editor, both over
    /// Music, with a label typed, or [saved] too.
    Future<(GoRouter, FakeBrowser)> narrowed(
      WidgetTester tester, {
      required bool saved,
    }) async {
      final (router, browser) = await _open(tester, _repo(), 'tr-A');
      unawaited(router.push<void>(WaxRoute.metadata(_album)));
      await tester.pumpAndSettle();
      await _type(tester, 'label', 'Half typed');
      tester.view.physicalSize = const Size(700, 1200);
      await tester.pumpAndSettle();
      if (saved) {
        await _save(tester);
        await tester.pumpAndSettle();
      }
      expect(_byId(SemanticsIds.workbenchList), findsNothing);
      return (router, browser!);
    }

    final ways =
        <String, Future<void> Function(WidgetTester, GoRouter, FakeBrowser)>{
          'the palette\'s Music': (tester, _, _) => _palette(tester, 'Music'),
          'the lit tab': (tester, _, _) => _tab(tester, 'music'),
          'an entry two back': (tester, _, browser) async {
            browser.jump(-2);
            await tester.pumpAndSettle();
          },
        };
    for (final MapEntry(key: what, value: leave) in ways.entries) {
      testWidgets('$what, asks and goes', (tester) async {
        final (router, browser) = await narrowed(tester, saved: false);
        await leave(tester, router, browser);
        await _answer(tester, discard: false);
        expect(find.text('Half typed'), findsOneWidget);
        expect(_top(router), WaxRoute.metadata(_album));
        await leave(tester, router, browser);
        await _answer(tester, discard: true);
        expect(_question, findsNothing);
        expect(_top(router), WaxRoute.music);
      });

      testWidgets('$what, goes unasked once saved', (tester) async {
        final (router, browser) = await narrowed(tester, saved: true);
        await leave(tester, router, browser);
        expect(_question, findsNothing);
        expect(_top(router), WaxRoute.music);
      });
    }
  });

  group('an editor opened by its link', () {
    /// [pid]'s editor in the branch no tab shows, with something typed where
    /// [dirty].
    Future<GoRouter> linked(WidgetTester tester, {required bool dirty}) async {
      final (router, _) = await _open(tester, _repo(), 'tr-A');
      router.go(WaxRoute.metadata('tr-A'));
      await tester.pumpAndSettle();
      if (dirty) await _type(tester, 'title', 'Half typed');
      return router;
    }

    final ways = <String, (String, Future<void> Function(WidgetTester))>{
      'a tab': (WaxRoute.books, (tester) => _tab(tester, 'books')),
      'another row of the sidebar': (
        WaxRoute.stats,
        (tester) => _tab(tester, 'stats'),
      ),
      "the sidebar's search": (
        WaxRoute.search,
        (tester) async {
          await tester.enterText(_byId(SemanticsIds.searchField), 'nightjar');
          await tester.testTextInput.receiveAction(TextInputAction.search);
          await tester.pumpAndSettle();
        },
      ),
      "a message's action": (
        WaxRoute.tasks,
        (tester) async {
          final router = GoRouter.of(_anywhere(tester));
          _messenger(tester).answer(
            'Under way.',
            actionLabel: 'View tasks',
            onAction: () => router.go(WaxRoute.tasks),
          );
          await tester.pumpAndSettle();
          await tester.tap(find.text('View tasks'));
          await tester.pumpAndSettle();
        },
      ),
      "a problem's Details": (
        WaxRoute.notifications,
        (tester) async {
          _messenger(tester).problem(
            'Two files kept their old tags.',
            about: NotificationKind.library,
            channel: ShellChannel.metadata,
            subject: 'x',
            details: ['one.flac', 'two.flac'],
          );
          await tester.pumpAndSettle();
          await tester.tap(find.text('Details'));
          await tester.pumpAndSettle();
        },
      ),
    };
    for (final MapEntry(key: what, value: (to, go)) in ways.entries) {
      testWidgets('asks before $what takes it away', (tester) async {
        final router = await linked(tester, dirty: true);
        await go(tester);
        await _answer(tester, discard: false);
        expect(_top(router), WaxRoute.metadata('tr-A'));
        expect(find.text('Half typed'), findsOneWidget);
        await go(tester);
        await _answer(tester, discard: true);
        expect(_question, findsNothing);
        expect(_top(router), to);
      });

      testWidgets('lets $what go with nothing typed', (tester) async {
        final router = await linked(tester, dirty: false);
        await go(tester);
        expect(_question, findsNothing);
        expect(_top(router), to);
      });
    }

    testWidgets("left by a tab once asked, is the chrome's visit", (
      tester,
    ) async {
      final router = await linked(tester, dirty: true);
      await _tab(tester, 'books');
      await _answer(tester, discard: true);
      expect(WaxHistory.of(router)!.atTabTap, isTrue);
    });

    testWidgets('goes on Discard where the last go asked for', (tester) async {
      final router = await linked(tester, dirty: true);
      router.go(WaxRoute.tasks);
      await tester.pumpAndSettle();
      router.go(WaxRoute.uploads, extra: 'last');
      await tester.pumpAndSettle();
      expect(_question, findsOneWidget);
      await _answer(tester, discard: true);
      expect(_question, findsNothing);
      expect(_top(router), WaxRoute.uploads);
      expect(extraOnTop(router), 'last');
    });

    testWidgets('and a go while its back asks: one question, and the go', (
      tester,
    ) async {
      for (final way in [_Back.arrow, _Back.browser]) {
        final (router, browser) = await _open(tester, _repo(), 'tr-A');
        router.go(WaxRoute.metadata('tr-A'));
        await tester.pumpAndSettle();
        await _type(tester, 'title', 'Half typed');
        await _press(tester, way, browser);
        router.go(WaxRoute.uploads);
        await tester.pumpAndSettle();
        expect(_question, findsOneWidget, reason: way.name);
        await _answer(tester, discard: true);
        expect(_question, findsNothing, reason: way.name);
        expect(_top(router), WaxRoute.uploads, reason: way.name);
        await tester.pumpWidget(const SizedBox());
      }
    });

    testWidgets('goes in the same turn with nothing typed, extra and all', (
      tester,
    ) async {
      final router = await linked(tester, dirty: false);
      const extra = Object();
      router.go(WaxRoute.uploads, extra: extra);
      expect(_top(router), WaxRoute.uploads);
      expect(extraOnTop(router), extra);
      await tester.pumpAndSettle();
    });

    testWidgets('of a track that became a book gives way to it unasked', (
      tester,
    ) async {
      final router = await linked(tester, dirty: true);
      unawaited(
        confirmSetKind(_anywhere(tester), pids: ['tr-A'], to: 'audiobook'),
      );
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.kindConfirm));
      await tester.pump(kindChangePoll);
      await tester.pumpAndSettle();
      expect(_question, findsNothing);
      expect(_top(router), WaxRoute.book('bk-A'));
    });

    testWidgets('goes with its session unasked', (tester) async {
      final router = await linked(tester, dirty: true);
      ProviderScope.containerOf(_anywhere(tester))
          .read(authControllerProvider.notifier)
          .logout();
      await tester.pumpAndSettle();
      expect(_question, findsNothing);
      expect(_top(router), WaxRoute.login);
    });
  });

  testWidgets("a go to a tab whose editor is out of sight asks, and a tap on "
      'the tab brings it back', (tester) async {
    final (router, _) = await _open(tester, _repo(), 'tr-A');
    await _type(tester, 'title', 'Half typed');
    await _tab(tester, 'home');
    final albums = WaxRoute.musicIndex(MusicDimension.albums);
    router.go(albums);
    await tester.pumpAndSettle();
    await _answer(tester, discard: false);
    expect(_top(router), WaxRoute.home);
    await _tab(tester, 'music');
    expect(_question, findsNothing);
    expect(find.text('Half typed'), findsOneWidget);
    await _tab(tester, 'home');
    router.go(albums);
    await tester.pumpAndSettle();
    await _answer(tester, discard: true);
    expect(_top(router), albums);
  });

  testWidgets("an editor over another tab's page is there on return while it "
      'holds typing', (tester) async {
    final (router, _) = await _open(tester, _repo(), 'tr-A');
    await _tab(tester, 'home');
    final album = WaxRoute.musicBucket(MusicDimension.albums, _album);
    for (final to in [album, WaxRoute.metadata('tr-A')]) {
      unawaited(router.push<void>(to));
      await tester.pumpAndSettle();
    }
    await _type(tester, 'title', 'Half typed');
    await _tab(tester, 'books');
    await _tab(tester, 'home');
    expect(find.text('Half typed'), findsOneWidget);
    await _tab(tester, 'home');
    await _answer(tester, discard: true);
    expect(_top(router), WaxRoute.home);
  });

  testWidgets(
    "a go under a phone's album sheet asks for what the sheet holds",
    (tester) async {
      final (router, _) = await _open(
        tester,
        _repo(),
        _album,
        size: const Size(400, 900),
      );
      await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
      await tester.pumpAndSettle();
      router.go(WaxRoute.music);
      await tester.pumpAndSettle();
      expect(_question, findsNothing);
      expect(_top(router), WaxRoute.music);

      unawaited(router.push<void>(WaxRoute.metadata(_album)));
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
      await tester.pumpAndSettle();
      await tester.ensureVisible(_field('label'));
      await _type(tester, 'label', 'Half typed');
      router.go(WaxRoute.music);
      await tester.pumpAndSettle();
      await _answer(tester, discard: false);
      expect(find.text('Half typed'), findsOneWidget);
      expect(_top(router), WaxRoute.metadata(_album));
      router.go(WaxRoute.music);
      await tester.pumpAndSettle();
      await _answer(tester, discard: true);
      expect(_question, findsNothing);
      expect(_top(router), WaxRoute.music);
      expect(_byId(SemanticsIds.albumEditor), findsNothing);
    },
  );

  group('typing in two editors', () {
    final albums = WaxRoute.musicIndex(MusicDimension.albums);
    const here = 'The edits you have not saved here will be lost.';
    const inMusic =
        'An editor open in Music has edits you have not saved. They will be '
        'lost.';

    /// tr-A's editor in Music, out of sight, under tr-B's, gone to: each with
    /// something typed.
    Future<(GoRouter, FakeBrowser)> both(WidgetTester tester) async {
      final repo = _repo();
      repo.itemFieldsByPid['tr-B'] = {'title': 'Nightjar'};
      final (router, browser) = await _open(tester, repo, 'tr-A');
      await _type(tester, 'title', 'First typed');
      router.go(WaxRoute.metadata('tr-B'));
      await tester.pumpAndSettle();
      await _type(tester, 'title', 'Then typed');
      return (router, browser!);
    }

    Finder kept(String text) => find.text(text, skipOffstage: false);

    final ways =
        <String, (String, Future<void> Function(GoRouter, FakeBrowser))>{
          'a go': (albums, (router, _) async => router.go(albums)),
          "a browser's jump": (
            WaxRoute.music,
            (_, browser) async => browser.jump(-2),
          ),
        };
    for (final MapEntry(key: what, value: (to, move)) in ways.entries) {
      testWidgets('is asked about one after the other by $what, and a Cancel '
          'at either drops nothing', (tester) async {
        final (router, browser) = await both(tester);
        for (final cancelled in [1, 2]) {
          await move(router, browser);
          await tester.pumpAndSettle();
          expect(find.text(here), findsOneWidget);
          await _answer(tester, discard: cancelled == 2);
          if (cancelled == 2) {
            expect(find.text(here), findsNothing);
            expect(find.text(inMusic), findsOneWidget);
            await _answer(tester, discard: false);
          }
          expect(_question, findsNothing);
          expect(_top(router), WaxRoute.metadata('tr-B'));
          expect(kept('First typed'), findsOneWidget);
          expect(kept('Then typed'), findsOneWidget);
        }

        await move(router, browser);
        await tester.pumpAndSettle();
        await _answer(tester, discard: true);
        await _answer(tester, discard: true);
        expect(_question, findsNothing);
        expect(_top(router), to);
        expect(kept('First typed'), findsNothing);
      });
    }

    const behind =
        'An editor behind this page has edits you have not saved. They will '
        'be lost.';

    testWidgets('in one tab is asked about from the top, each in its own '
        'words', (tester) async {
      final repo = _repo();
      repo.itemFieldsByPid['tr-B'] = {'title': 'Nightjar'};
      final (router, _) = await _open(tester, repo, 'tr-A');
      await _type(tester, 'title', 'First typed');
      unawaited(router.push(WaxRoute.metadata('tr-B')));
      await tester.pumpAndSettle();
      await _type(tester, 'title', 'Then typed');

      router.go(albums);
      await tester.pumpAndSettle();
      expect(find.text(here), findsOneWidget);
      await _answer(tester, discard: true);
      expect(find.text(here), findsNothing);
      expect(find.text(behind), findsOneWidget);
      await _answer(tester, discard: true);
      expect(_question, findsNothing);
      expect(_top(router), albums);
    });

    testWidgets('typing behind a page with none is said to be there', (
      tester,
    ) async {
      final (router, _) = await _open(tester, _repo(), 'tr-A');
      final over = WaxRoute.musicBucket(MusicDimension.albums, _album);
      await _type(tester, 'title', 'First typed');
      unawaited(router.push(over));
      await tester.pumpAndSettle();

      router.go(albums);
      await tester.pumpAndSettle();
      expect(find.text(here), findsNothing);
      expect(find.text(behind), findsOneWidget);
      await _answer(tester, discard: false);
      expect(_top(router), over);
      expect(kept('First typed'), findsOneWidget);
    });

    testWidgets('is asked about once each where another go comes at the '
        'second question', (tester) async {
      final (router, _) = await both(tester);
      router.go(albums);
      await tester.pumpAndSettle();
      await _answer(tester, discard: true);
      router.go(WaxRoute.tasks);
      await tester.pumpAndSettle();
      await _answer(tester, discard: true);
      expect(_question, findsNothing);
      expect(_top(router), WaxRoute.tasks);
      expect(kept('First typed'), findsOneWidget);
    });
  });

  testWidgets("a form in the list's place, saved, is no reason to keep a "
      "tab's stack", (tester) async {
    final (router, _) = await _open(tester, _repo(), 'tr-A');
    await _tab(tester, 'home');
    for (final to in [
      WaxRoute.musicBucket(MusicDimension.albums, _album),
      WaxRoute.metadata(_album),
    ]) {
      unawaited(router.push<void>(to));
      await tester.pumpAndSettle();
    }
    await _type(tester, 'label', 'Half typed');
    tester.view.physicalSize = const Size(700, 1200);
    await tester.pumpAndSettle();
    await _save(tester);
    await tester.pumpAndSettle();
    await _tab(tester, 'books');
    await _tab(tester, 'home');
    expect(_question, findsNothing);
    expect(_top(router), WaxRoute.home);
  });

  group("a kind change that lands in a tab with another editor's typing", () {
    for (final (to, tab, typedIn, lands, page) in [
      ('audiobook', 'music', 'books', WaxRoute.book('bk-A'), 'tr-A'),
      ('music', 'books', 'music', null, 'bk-C'),
    ]) {
      testWidgets('to $to asks for that alone, and a Cancel leaves the page '
          'that is gone', (tester) async {
        final repo = _repo();
        repo.itemFieldsByPid['tr-B'] = {'title': 'Nightjar'};
        repo.itemFieldsByPid['bk-C'] = {'title': 'The Long Watch'};
        final (router, _) = await _open(tester, repo, 'tr-A');
        await _tab(tester, 'music');
        final messages = <ShellMessage>[];
        ProviderScope.containerOf(
          _anywhere(tester),
        ).listen(shellMessagesProvider, (_, next) => messages.addAll([?next]));

        for (final discard in [false, true]) {
          repo.jobs = [];
          if (!discard) {
            await _tab(tester, typedIn);
            unawaited(router.push<void>(WaxRoute.metadata('tr-B')));
            await tester.pumpAndSettle();
            await _type(tester, 'title', 'Typed there');
          }
          await _tab(tester, tab);
          unawaited(router.push<void>(WaxRoute.metadata(page)));
          await tester.pumpAndSettle();
          await _type(tester, 'title', 'Gone with it');
          unawaited(confirmSetKind(_anywhere(tester), pids: [page], to: to));
          await tester.pumpAndSettle();
          await tester.tap(_byId(SemanticsIds.kindConfirm));
          await tester.pump(kindChangePoll);
          await tester.pumpAndSettle();
          expect(
            find.text(
              'An editor open in ${typedIn == 'books' ? 'Books' : 'Music'} '
              'has edits you have not saved. They will be lost.',
            ),
            findsOneWidget,
          );
          messages.clear();
          await _answer(tester, discard: discard);
          expect(_question, findsNothing);
          final typed = find.text('Typed there', skipOffstage: false);
          if (discard) {
            expect(typed, findsNothing);
            expect(_top(router), lands ?? startsWith(WaxRoute.music));
            expect(messages, isEmpty);
            continue;
          }
          expect(typed, findsOneWidget);
          expect(find.text('Gone with it', skipOffstage: false), findsNothing);
          expect(
            _top(router),
            tab == 'music' ? WaxRoute.music : WaxRoute.books,
          );
          expect(messages.map(shellMessageText), [
            to == 'audiobook'
                ? 'Now an audiobook, ready to open'
                : 'Now music, ready to open',
          ]);
        }
      });
    }
  });
}
