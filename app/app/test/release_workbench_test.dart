import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/artwork/artwork_providers.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/explain_error.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_es.dart';
import 'package:waxdeck/src/metadata/album_pane.dart';
import 'package:waxdeck/src/metadata/release_workbench.dart';
import 'package:waxdeck/src/music/album_detail.dart';
import 'package:waxdeck/src/music/album_screen.dart';
import 'package:waxdeck/src/music/listing_screen.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/shell/navigation_history.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/sheet_note.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/uploads/file_picker_port.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fake_browser.dart';
import 'fakes.dart';
import 'left_page.dart';
import 'router_stack.dart';
import 'row_finders.dart';
import 'sheet_notes.dart';

const _album = 'al-01JZX5N8QW3F4V9T2B7KDALBUM';
const _regrouped = 'al-01JZX5N8QW3F4V9T2B7KDNEWER';

Finder _byId(String id) => find.bySemanticsIdentifier(id);

Finder _trackRow(String pid) =>
    rowWithIdentifier(SemanticsIds.workbenchRow(pid));

const _admin = SessionState(
  authenticated: true,
  user: WaxDeckUser(id: 'us-1', username: 'admin', roles: <String>['admin']),
);

const _refusedHeading =
    'Only administrators and whoever uploaded all of its tracks can edit a '
    'release';

/// The release as somebody who uploaded all of it finds it, or, without
/// [mayCurate], part of it.
FakeRepository _uploaders({bool mayCurate = true}) {
  final repo = _seeded(
    FakeRepository(
      sessionState: const SessionState(
        authenticated: true,
        user: WaxDeckUser(
          id: 'us-2',
          username: 'wren',
          roles: <String>['member'],
          uploadEnabled: true,
        ),
      ),
      items: [
        testItem('tr-A', title: 'Salt Harbour'),
        testItem('tr-B', title: 'Nightjar'),
      ],
    ),
  );
  repo.albums[_album] = AlbumDetail(
    pid: _album,
    title: 'Long Exposure',
    year: 1975,
    itemCount: 2,
    mbid: 'cc197bad-dc9c-440d-a5b5-d52ba2e14234',
    releaseGroupPid: 'rg-01JZX5N8QW3F4V9T2B7KDGROUP0',
    mayCurate: mayCurate,
    mayFill: mayCurate,
  );
  return repo;
}

/// One member's metadata refused while it is named in [refused], with
/// every read counted by pid.
class _MetadataRefused extends FakeRepository {
  _MetadataRefused(this.refused)
    : super(
        sessionState: _admin,
        items: [
          testItem('tr-A', title: 'Salt Harbour'),
          testItem('tr-B', title: 'Nightjar'),
        ],
      );

  final Set<String> refused;
  final asked = <String, int>{};

  @override
  Future<ItemMetadata> getItemMetadata(String pid) async {
    asked[pid] = (asked[pid] ?? 0) + 1;
    if (refused.contains(pid)) {
      throw const WaxDeckApiException(
        code: 'forbidden',
        message: 'not an administrator',
        statusCode: 403,
      );
    }
    return super.getItemMetadata(pid);
  }
}

/// Every member's metadata read waiting on [held], once there is one.
class _HeldMetadata extends FakeRepository {
  _HeldMetadata()
    : super(
        sessionState: _admin,
        items: [
          testItem('tr-A', title: 'Salt Harbour'),
          testItem('tr-B', title: 'Nightjar'),
        ],
      );

  Completer<void>? held;

  @override
  Future<ItemMetadata> getItemMetadata(String pid) async {
    await held?.future;
    return super.getItemMetadata(pid);
  }
}

FakeRepository _repo() => _seeded(
  FakeRepository(
    sessionState: _admin,
    items: [
      testItem('tr-A', title: 'Salt Harbour'),
      testItem('tr-B', title: 'Nightjar'),
    ],
  ),
);

/// Whose genre vocabulary waits for [tree], and is refused where that fails.
class _HeldTree extends FakeRepository {
  _HeldTree()
    : super(
        sessionState: _admin,
        items: [
          testItem('tr-A', title: 'Salt Harbour'),
          testItem('tr-B', title: 'Nightjar'),
        ],
      );

  var tree = Completer<void>();

  @override
  Future<GenreTree> getGenreTree() async {
    await tree.future;
    return super.getGenreTree();
  }
}

/// The album and its two members' tags, on [repo].
FakeRepository _seeded(FakeRepository repo) {
  repo.albums[_album] = const AlbumDetail(
    pid: _album,
    title: 'Long Exposure',
    year: 1975,
    itemCount: 2,
  );
  repo.facetItems['album ${_album.substring(3)}'] = <ItemSummary>[
    testItem('tr-A', title: 'Salt Harbour'),
    testItem('tr-B', title: 'Nightjar'),
  ];
  // The bulk form reads each member to say which values the selection
  // agrees on: artist is common, year is mixed.
  repo.itemFieldsByPid['tr-A'] = {
    'title': 'Salt Harbour',
    'artist': 'The Casket Girls',
    'album': 'Long Exposure',
    'year': '1975',
  };
  repo.itemFieldsByPid['tr-B'] = {
    'title': 'Nightjar',
    'artist': 'The Casket Girls',
    'album': 'Long Exposure',
    'year': '1976',
  };
  return repo;
}

/// The release, whose rewrite onto another release's name merges it into
/// [_regrouped].
FakeRepository _merging() {
  final repo = _repo();
  repo.renameEntityResult = const EntityRenameResult(
    entityPid: _album,
    outcome: EntityRenameOutcome.merged,
    members: 2,
    credits: 0,
    mergedInto: _regrouped,
  );
  repo.albums[_regrouped] = const AlbumDetail(
    pid: _regrouped,
    title: 'Renamed Harbour',
    itemCount: 2,
  );
  repo.facetItems['album ${_regrouped.substring(3)}'] =
      repo.facetItems['album ${_album.substring(3)}']!;
  return repo;
}

Future<void> _pump(
  WidgetTester tester,
  FakeRepository repo, {
  Size size = const Size(1200, 2000),
  bool pushed = false,
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await _mount(tester, repo, pushed: pushed);
  await tester.pumpAndSettle();
}

Future<void> _mount(
  WidgetTester tester,
  FakeRepository repo, {
  bool pushed = false,
}) => mountApp(
  tester,
  const ReleaseWorkbench(pid: _album),
  container: appContainer(repo: repo),
  pushed: pushed,
);

/// Hands back one small image whatever is asked for.
class _OneImage implements FilePickerPort {
  @override
  bool get canPickFolders => false;

  @override
  Future<List<PickedAudioFile>> pickAudioFiles({
    String audioLabel = '',
    String anyLabel = '',
    UploadFormatSets formats = const UploadFormatSets(),
  }) async => const [];

  @override
  Future<FolderPick> pickAudioFolder({
    UploadFormatSets formats = const UploadFormatSets(),
  }) async => const FolderPick();

  @override
  Future<PickedAudioFile?> pickFile({
    required Set<String> extensions,
    required String label,
    String anyLabel = '',
  }) async => PickedAudioFile(
    name: 'cover.png',
    size: 64,
    openRead: ([int? start, int? end]) =>
        Stream<List<int>>.value(Uint8List(64)),
  );
}

/// The album's own page, which an album's overflow opens the workbench
/// from.
final _albumPage = WaxRoute.musicBucket(MusicDimension.albums, _album);

/// The whole app at a desktop window, or [size], the workbench pushed over
/// [from] (Music) as an album's overflow opens it; in [browser]'s tab
/// where one is given.
Future<GoRouter> _openInApp(
  WidgetTester tester,
  FakeRepository repo, {
  Size size = const Size(1600, 1200),
  String from = WaxRoute.music,
  FilePickerPort? picker,
  FakeBrowser? browser,
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final container = appContainer(
    repo: repo,
    extra: [
      if (picker != null) filePickerProvider.overrideWithValue(picker),
      if (browser != null) browserHistoryProvider.overrideWithValue(browser),
    ],
  );
  await pumpWholeApp(tester, container: container);
  final router = container.read(routerProvider)..go(from);
  await tester.pumpAndSettle();
  unawaited(router.push<void>(WaxRoute.metadata(_album)));
  await tester.pumpAndSettle();
  return router;
}

/// The whole app at a desktop window opened cold on the workbench's link,
/// in [browser]'s tab, or in a fresh one unless [native].
Future<GoRouter> _linkedInApp(
  WidgetTester tester,
  FakeRepository repo, {
  bool native = false,
  FakeBrowser? browser,
}) async {
  tester.view.physicalSize = const Size(1600, 1200);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  tester.platformDispatcher.defaultRouteNameTestValue = WaxRoute.metadata(
    _album,
  );
  addTearDown(tester.platformDispatcher.clearDefaultRouteNameTestValue);
  final tab = browser ?? (native ? null : FakeBrowser());
  final container = appContainer(
    repo: repo,
    extra: [if (tab != null) browserHistoryProvider.overrideWithValue(tab)],
  );
  await pumpWholeApp(tester, container: container);
  final router = container.read(routerProvider);
  expect(_top(router), WaxRoute.metadata(_album));
  return router;
}

/// Every location [router] arrives with from here on, its root's and each
/// push's: one it never arrived with was never built.
List<String> _arrivedWith(GoRouter router) {
  final delegate = router.routerDelegate;
  final seen = <String>[];
  void walk(List<RouteMatchBase> matches) {
    for (final match in matches) {
      switch (match) {
        case ShellRouteMatch():
          walk(match.matches);
        case ImperativeRouteMatch():
          seen.add(match.matches.uri.path);
        case _:
      }
    }
  }

  void heard() {
    seen.add(delegate.currentConfiguration.uri.path);
    walk(delegate.currentConfiguration.matches);
  }

  delegate.addListener(heard);
  addTearDown(() => delegate.removeListener(heard));
  return seen;
}

/// Whether a page of the release [pid] is anywhere in the tree, offstage
/// too: its workbench or its album page.
bool _anyPageOf(String pid) => find
    .byWidgetPredicate(
      (widget) =>
          (widget is ReleaseWorkbench && widget.pid == pid) ||
          (widget is AlbumScreen && widget.pid == pid),
      skipOffstage: false,
    )
    .evaluate()
    .isNotEmpty;

/// The page on top of [router]'s screen: a push keeps the location it
/// was made from.
String _top(GoRouter router) => pageOnTop(router)!.location;

/// Every message raised to the shell from here on, in order.
List<ShellMessage> _raised(WidgetTester tester) {
  final raised = <ShellMessage>[];
  final heard =
      ProviderScope.containerOf(
        tester.element(find.byType(Navigator).first),
        listen: false,
      ).listen(shellMessagesProvider, (_, next) {
        if (next != null) raised.add(next);
      });
  addTearDown(heard.close);
  return raised;
}

/// The container [tester]'s screen runs over.
ProviderContainer _containerOf(WidgetTester tester) =>
    ProviderScope.containerOf(
      tester.element(find.byType(Navigator).first),
      listen: false,
    );

/// The release as a screen still watching it reads it, kept read while
/// the workbench is gone: the album page Back lands on draws it.
AlbumDetail? Function() _watchedAlbum(WidgetTester tester) {
  final container = _containerOf(tester);
  container.listen(albumDetailProvider(_album), (_, _) {});
  return () => container.read(albumDetailProvider(_album)).value;
}

/// Closes the album or bulk sheet on top, as a swipe down does.
Future<void> _dismissSheet(WidgetTester tester, String inside) async {
  Navigator.of(tester.element(_byId(inside))).pop();
  await tester.pumpAndSettle();
  expect(_byId(inside), findsNothing);
}

void main() {
  testWidgets("the members list pads none of the window's insets: the page "
      'and its bar have taken them', (tester) async {
    const insets = FakeViewPadding(top: 24, bottom: 34);
    tester.view
      ..padding = insets
      ..viewPadding = insets;
    await _pump(tester, _repo());

    final list = find.descendant(
      of: _byId(SemanticsIds.workbenchList),
      matching: find.byType(ListView),
    );
    expect(
      tester
          .widget<SliverPadding>(
            find.descendant(of: list, matching: find.byType(SliverPadding)),
          )
          .padding,
      EdgeInsets.zero,
    );
    expect(tester.getRect(list).bottom, 2000 - 34, reason: 'its foot');
  });

  group("the foot bars stand on the window's foot", () {
    const insets = FakeViewPadding(left: 40, right: 30, bottom: 20);

    Future<void> pumpInset(WidgetTester tester, {Size? size}) async {
      tester.view
        ..padding = insets
        ..viewPadding = insets;
      await _pump(tester, _repo(), size: size ?? const Size(1200, 2000));
    }

    /// The save bar in the pane: its surface from the pane's start to the
    /// window's end and foot, its contents inside the insets.
    void expectPaneBar(WidgetTester tester) {
      final pane = tester.getRect(_byId(SemanticsIds.workbenchPane));
      final bar = tester.getRect(find.byType(WaxFootBar));
      expect((bar.left, bar.right, bar.bottom), (pane.left, 1200.0, 2000.0));
      final inner = tester.getRect(_byId(SemanticsIds.metadataSaveBar));
      expect(
        (inner.left, inner.right, inner.bottom),
        (pane.left, 1200 - 30.0, 2000 - 20.0),
      );
      final list = tester.getRect(_byId(SemanticsIds.workbenchList));
      expect((list.left, list.bottom), (40.0, 2000 - 20.0), reason: 'the list');
    }

    testWidgets("two panes: a track's save bar", (tester) async {
      await pumpInset(tester);
      await tester.tap(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      expectPaneBar(tester);
    });

    testWidgets("two panes: the bulk form's save bar", (tester) async {
      await pumpInset(tester);
      await tester.longPress(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      await tester.tap(_trackRow('tr-B'));
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.workbenchBulkPane), findsOneWidget);
      expectPaneBar(tester);
    });

    testWidgets('one pane: the bulk sheet takes a side cutout only for what '
        'of it reaches past the gap beside the sheet', (tester) async {
      tester.view
        ..padding = const FakeViewPadding(left: 44, bottom: 20)
        ..viewPadding = const FakeViewPadding(left: 44, bottom: 20);
      await _pump(tester, _repo(), size: const Size(650, 900));
      await tester.longPress(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.workbenchBulkEdit));
      await tester.pumpAndSettle();

      final pane = _byId(SemanticsIds.workbenchBulkPane);
      final sheet = tester.getRect(pane);
      expect((sheet.left, sheet.right), (5.0, 645.0), reason: 'the sheet');
      final form = tester.getRect(
        find.descendant(of: pane, matching: find.byType(SingleChildScrollView)),
      );
      expect(form.left, 44.0, reason: 'the form, at the cutout line');
      final bar = tester.getRect(find.byType(WaxFootBar));
      expect((bar.left, bar.right, bar.bottom), (5.0, 645.0, 900.0));
      expect(tester.getRect(_byId(SemanticsIds.metadataSaveBar)).left, 44.0);
    });

    testWidgets("one pane: the bulk bar's surface reaches the window's edges "
        'at the foot, its controls and the list above it clear of the '
        'insets', (tester) async {
      await pumpInset(tester, size: const Size(500, 900));
      await tester.longPress(_trackRow('tr-A'));
      await tester.pumpAndSettle();

      final bar = tester.getRect(_byId(SemanticsIds.workbenchBulkBar));
      expect((bar.left, bar.right, bar.bottom), (0.0, 500.0, 900.0));
      final edit = tester.getRect(_byId(SemanticsIds.workbenchBulkEdit));
      expect(edit.right, 500 - 30 - 16.0, reason: 'its controls, the end');
      expect(edit.bottom, lessThanOrEqualTo(900 - 20.0));
      final list = tester.getRect(_byId(SemanticsIds.workbenchList));
      expect((list.left, list.right, list.bottom), (40.0, 470.0, bar.top));
    });
  });

  group('the two panes hold their floors inside the side insets', () {
    const insets = FakeViewPadding(left: 44, right: 30);

    /// The narrowest window that holds both once the list and the pane
    /// have taken the cutouts beside them.
    const fits = ReleaseWorkbench.twoPaneMinWidth + 44 + 30;

    Future<void> pumpAt(WidgetTester tester, double width) async {
      tester.view
        ..padding = insets
        ..viewPadding = insets;
      await _pump(tester, _repo(), size: Size(width, 900));
    }

    double list(WidgetTester tester) =>
        tester.getSize(_byId(SemanticsIds.workbenchList)).width;
    double pane(WidgetTester tester) =>
        tester.getSize(find.byType(AlbumPane)).width;

    testWidgets('one pane until the room inside the cutouts holds both', (
      tester,
    ) async {
      await pumpAt(tester, fits - 1);
      expect(find.byType(WaxSplitter), findsNothing);

      await pumpAt(tester, fits);
      expect(find.byType(WaxSplitter), findsOneWidget);
      expect(list(tester), ReleaseWorkbench.listMin, reason: 'the list');
      expect(pane(tester), ReleaseWorkbench.paneMin, reason: 'the pane');
    });

    testWidgets('the seam dragged to either end leaves each part its floor '
        'inside the cutout beside it', (tester) async {
      await pumpAt(tester, 1200);
      Future<void> drag(double dx) async {
        final gesture = await tester.startGesture(
          tester.getCenter(find.byType(WaxSplitter)),
        );
        await gesture.moveBy(Offset(dx.sign * 40, 0));
        await gesture.moveBy(Offset(dx, 0));
        await gesture.up();
        await tester.pumpAndSettle();
      }

      await drag(2000);
      expect(pane(tester), ReleaseWorkbench.paneMin, reason: 'the pane');
      await drag(-2000);
      expect(list(tester), ReleaseWorkbench.listMin, reason: 'the list');
    });
  });

  group("the workbench's sheets", () {
    /// The window's insets as the engine reports them under a keyboard
    /// [keyboard] tall: a gesture bar of 34 and a cutout each side.
    void engine(WidgetTester tester, {double keyboard = 0}) {
      tester.view
        ..viewPadding = const FakeViewPadding(left: 44, right: 30, bottom: 34)
        ..viewInsets = FakeViewPadding(bottom: keyboard)
        ..padding = FakeViewPadding(
          left: 44,
          right: 30,
          bottom: math.max(0, 34 - keyboard),
        );
    }

    /// One pane, the sheet as wide as the window, so it reaches both
    /// cutouts.
    Future<void> pump(WidgetTester tester) async {
      engine(tester);
      await _pump(tester, _repo(), size: const Size(600, 900));
    }

    Future<void> openAlbum(WidgetTester tester) async {
      await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
      await tester.pumpAndSettle();
    }

    Future<void> openBulk(WidgetTester tester) async {
      await tester.longPress(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.workbenchBulkEdit));
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.workbenchBulkPane), findsOneWidget);
    }

    testWidgets("the album sheet's form keeps inside the cutouts and above "
        'the gesture bar', (tester) async {
      await pump(tester);
      await openAlbum(tester);
      final form = tester.getRect(find.byType(AlbumPane));
      expect((form.left, form.right, form.bottom), (44.0, 570.0, 900 - 34.0));
    });

    for (final keyboard in <double>[17, 300]) {
      testWidgets('the album sheet rises over a keyboard $keyboard tall', (
        tester,
      ) async {
        await pump(tester);
        await openAlbum(tester);
        engine(tester, keyboard: keyboard);
        await tester.pumpAndSettle();
        // The keyboard's top, or the gesture bar's where it is taller.
        final foot = 900 - math.max(keyboard, 34);
        expect(tester.getRect(find.byType(AlbumPane)).bottom, foot);
      });

      testWidgets('the bulk sheet and its save bar rise over a keyboard '
          '$keyboard tall', (tester) async {
        await pump(tester);
        await openBulk(tester);
        engine(tester, keyboard: keyboard);
        await tester.pumpAndSettle();
        final bar = tester.getRect(find.byType(WaxFootBar));
        expect(bar.bottom, 900 - keyboard, reason: "the bar's surface");
        expect(
          tester.getRect(_byId(SemanticsIds.metadataSaveBar)).bottom,
          900 - math.max(keyboard, 34),
          reason: 'its controls',
        );
        final form = tester.getRect(
          find.descendant(
            of: _byId(SemanticsIds.workbenchBulkPane),
            matching: find.byType(SingleChildScrollView),
          ),
        );
        expect(form.bottom, bar.top, reason: 'the form');
      });
    }
  });

  for (final height in <double>[390, 300]) {
    for (final width in <double>[1200, 420]) {
      testWidgets('lays out without overflow at ${width}x$height', (
        tester,
      ) async {
        tester.view.physicalSize = Size(width, height);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        await _mount(tester, _repo());
        expect(tester.takeException(), isNull, reason: 'first frame');
        await tester.pumpAndSettle();
        expect(tester.takeException(), isNull, reason: 'settled');
      });
    }
  }

  testWidgets('waits for the session before it refuses anyone', (tester) async {
    tester.view.physicalSize = const Size(1200, 2000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = _repo()..getSessionGate = Completer<void>();
    await _mount(tester, repo);
    await tester.pump();

    expect(find.text(_refusedHeading), findsNothing);
    expect(find.byType(SkeletonShapes), findsOneWidget);

    repo.getSessionGate!.complete();
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.metadataWorkbench), findsOneWidget);
  });

  group('somebody who is no administrator', () {
    testWidgets('waits for the album before they are refused it', (
      tester,
    ) async {
      tester.view.physicalSize = const Size(1200, 2000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final repo = _uploaders(mayCurate: false)
        ..getAlbumGate = Completer<void>();
      await _mount(tester, repo);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 400));
      expect(find.text(_refusedHeading), findsNothing);
      expect(find.byType(SkeletonShapes), findsOneWidget);
      expect(_byId(SemanticsIds.metadataWorkbench), findsNothing);

      repo.getAlbumGate!.complete();
      await tester.pumpAndSettle();
      expect(find.text(_refusedHeading), findsOneWidget);
      expect(_byId(SemanticsIds.metadataWorkbench), findsNothing);
    });

    testWidgets('reads a failed album read as one, with its retry', (
      tester,
    ) async {
      final repo = _uploaders()
        ..getAlbumError = const WaxDeckApiException(
          code: 'forbidden',
          message: 'not now',
          statusCode: 403,
        );
      await _pump(tester, repo);
      expect(find.text(_refusedHeading), findsNothing);
      expect(find.text('Could not load this album'), findsOneWidget);

      repo.getAlbumError = null;
      await tester.tap(find.text('Try again'));
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.metadataWorkbench), findsOneWidget);
    });

    testWidgets('gets the edition of an album they uploaded and nothing of '
        "an administrator's", (tester) async {
      final repo = _uploaders();
      await _pump(tester, repo);

      for (final field in [
        'barcode',
        'label',
        'catalog_number',
        'media',
        'country',
      ]) {
        expect(_byId(SemanticsIds.metadataField(field)), findsOneWidget);
        expect(_byId(SemanticsIds.fieldLock(field)), findsOneWidget);
      }
      for (final id in [
        SemanticsIds.metadataWriteback,
        SemanticsIds.metadataLock,
        SemanticsIds.metadataForce,
        SemanticsIds.metadataSave,
        SemanticsIds.albumFill,
        SemanticsIds.albumEditorTracks,
      ]) {
        expect(_byId(id), findsOneWidget, reason: id);
      }
      for (final id in [
        SemanticsIds.artSlot('front'),
        SemanticsIds.artLock,
        SemanticsIds.albumEditorNames,
        SemanticsIds.metadataField('sort'),
        SemanticsIds.metadataField('mbid'),
        SemanticsIds.fieldLock('sort'),
        SemanticsIds.fieldLock('mbid'),
        SemanticsIds.albumEditReleaseGroup,
        SemanticsIds.albumRewrite,
        SemanticsIds.workbenchSelectToggle,
      ]) {
        expect(_byId(id), findsNothing, reason: id);
      }

      final label = _byId(SemanticsIds.metadataField('label'));
      await tester.enterText(label, 'Harbour');
      await tester.pumpAndSettle();
      final save = _byId(SemanticsIds.metadataSave);
      await tester.ensureVisible(save);
      await tester.pumpAndSettle();
      await tester.tap(save);
      await tester.pumpAndSettle();
      expect(repo.entityEdits.single.edits, {'label': 'Harbour'});
      expect(_byId(SemanticsIds.metadataWorkbench), findsOneWidget);
    });

    // Somebody else's track joined the album, so it is no longer theirs.
    Future<void> joined(WidgetTester tester, FakeRepository repo) async {
      final container = ProviderScope.containerOf(
        tester.element(find.byType(ReleaseWorkbench)),
      );
      repo.albums[_album] = _uploaders(mayCurate: false).albums[_album]!;
      container.invalidate(albumDetailProvider(_album));
      await tester.pumpAndSettle();
    }

    Future<void> save(WidgetTester tester) async {
      await tester.ensureVisible(_byId(SemanticsIds.metadataSave));
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.metadataSave));
      await tester.pumpAndSettle();
    }

    testWidgets('keeps what they typed on a track of theirs once the album is '
        'not theirs alone, and is refused after the save', (tester) async {
      final repo = _uploaders();
      await _pump(tester, repo);
      await tester.tap(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      await tester.enterText(
        _byId(SemanticsIds.metadataField('title')),
        'Salt Harbor',
      );
      await tester.pumpAndSettle();

      await joined(tester, repo);
      expect(find.text(_refusedHeading), findsNothing);
      expect(find.text('Salt Harbor'), findsOneWidget);
      await save(tester);
      expect(repo.itemFieldsByPid['tr-A']!['title'], 'Salt Harbor');
      expect(find.text(_refusedHeading), findsOneWidget);
    });

    testWidgets('keeps an edition they typed, whose save says why not, and is '
        'refused once it is taken back', (tester) async {
      final repo = _uploaders();
      await _pump(tester, repo);
      final label = _byId(SemanticsIds.metadataField('label'));
      await tester.enterText(label, 'Harbour');
      await tester.pumpAndSettle();

      await joined(tester, repo);
      expect(find.text(_refusedHeading), findsNothing);
      repo.metadataError = const WaxDeckApiException(
        code: 'forbidden',
        message: 'no',
        statusCode: 403,
      );
      await save(tester);
      expect(find.text('Harbour'), findsOneWidget);
      expect(
        find.descendant(
          of: find.byType(SheetNote),
          matching: find.textContaining('not allowed'),
        ),
        findsOneWidget,
      );

      await tester.enterText(label, '');
      await tester.pumpAndSettle();
      expect(find.text(_refusedHeading), findsOneWidget);
    });

    testWidgets('is refused at once with nothing typed, an edition saved '
        'before included', (tester) async {
      final repo = _uploaders();
      await _pump(tester, repo);
      await tester.enterText(
        _byId(SemanticsIds.metadataField('label')),
        'Harbour',
      );
      await tester.pumpAndSettle();
      await save(tester);
      expect(find.text(_refusedHeading), findsNothing);

      await joined(tester, repo);
      expect(find.text(_refusedHeading), findsOneWidget);
    });

    testWidgets('opens their tracks one at a time, and selects none', (
      tester,
    ) async {
      await _pump(tester, _uploaders());

      await tester.longPress(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      // With nothing of its own to do, a long press is a press.
      expect(_byId(SemanticsIds.workbenchBulkPane), findsNothing);
      expect(_byId(SemanticsIds.metadataField('title')), findsOneWidget);
      await tester.sendKeyEvent(LogicalKeyboardKey.escape);
      await tester.pumpAndSettle();

      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.sendKeyEvent(LogicalKeyboardKey.space);
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.workbenchBulkPane), findsNothing);
      expect(_byId(SemanticsIds.albumEditor), findsOneWidget);

      await tester.sendKeyEvent(LogicalKeyboardKey.keyE);
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.metadataField('title')), findsOneWidget);
      await tester.tap(_trackRow('tr-B'));
      await tester.pumpAndSettle();
      expect(find.text('Nightjar'), findsWidgets);
      expect(_byId(SemanticsIds.metadataField('title')), findsOneWidget);
    });
  });

  testWidgets('an administrator has the workbench before the album is read', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(1200, 2000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = _repo()..getAlbumGate = Completer<void>();
    await _mount(tester, repo);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 400));
    expect(_byId(SemanticsIds.metadataWorkbench), findsOneWidget);
    expect(_byId(SemanticsIds.workbenchSelectToggle), findsOneWidget);
    repo.getAlbumGate!.complete();
    await tester.pumpAndSettle();
  });

  testWidgets(
    'the member list on its way is a ghost that fits a short window',
    (tester) async {
      tester.view.physicalSize = const Size(1200, 440);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final repo = _repo()..listItemsGate = Completer<void>();
      await _mount(tester, repo);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 400));

      expect(find.byType(SkeletonShapes), findsWidgets);
      expect(tester.takeException(), isNull);
      repo.listItemsGate!.complete();
      repo.listItemsGate = null;
      await tester.pumpAndSettle();
    },
  );

  testWidgets('a release longer than a page lists every member', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(1200, 2000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = _repo();
    repo.facetItems['album ${_album.substring(3)}'] = <ItemSummary>[
      for (var i = 1; i <= kQueueCap + 20; i++)
        testItem('tr-$i', title: 'Track $i', trackNumber: i),
    ];
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    final list = tester.state<ScrollableState>(
      find.descendant(
        of: find.byType(ListView),
        matching: find.byType(Scrollable),
      ),
    );
    list.position.jumpTo(list.position.maxScrollExtent);
    await tester.pumpAndSettle();

    expect(find.text('Track ${kQueueCap + 20}'), findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  testWidgets('the album pane opens first and a track tap swaps its editor '
      'in', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);

    // The default selection is the release itself.
    expect(_byId(SemanticsIds.albumEditor), findsOneWidget);
    expect(_byId(SemanticsIds.workbenchRow('tr-A')), findsOneWidget);

    await tester.tap(_trackRow('tr-A'));
    await tester.pumpAndSettle();

    // The item editor for the tapped member, in place of the album form.
    expect(_byId(SemanticsIds.metadataField('title')), findsOneWidget);
    expect(_byId(SemanticsIds.albumEditor), findsNothing);

    await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.albumEditor), findsOneWidget);
  });

  testWidgets('checked tracks open the bulk form; common values seed and '
      'mixed ones say so', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);

    await tester.longPress(_trackRow('tr-A'));
    await tester.pumpAndSettle();
    await tester.tap(_trackRow('tr-B'));
    await tester.pumpAndSettle();

    expect(_byId(SemanticsIds.workbenchBulkPane), findsOneWidget);
    // An approval's own locks give way without being asked about.
    expect(find.text('Fields somebody locked'), findsOneWidget);
    // The selection agrees on the artist, so the field opens on it.
    expect(find.text('The Casket Girls'), findsOneWidget);
    // It disagrees on the title and the year, so those fields open
    // empty under the sentinel: an untouched mixed field is never sent.
    expect(find.text('Mixed'), findsNWidgets(2));
    // Artist and album are common values read from the files; the fields
    // neither track holds draw no chip.
    expect(find.text('the file\'s tags'), findsNWidgets(2));
    expect(find.byType(CodecChip), findsNWidgets(4));

    await tester.enterText(
      _byId(SemanticsIds.workbenchBulkField('artist')),
      'The Harbour Lights',
    );
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.workbenchBulkSave));
    await tester.pumpAndSettle();

    final call = repo.bulkEditCalls.single;
    expect(call.itemPids, ['tr-A', 'tr-B']);
    // Only the edited field rides the batch - not the mixed year, not
    // the agreed-but-untouched title or album.
    expect(call.fields, {'artist': 'The Harbour Lights'});
    expect(call.skipLocked, isFalse);
    expect(call.force, isFalse);

    // The toggle is the pointer's way out of selection, and it lives in
    // the list header rather than in a virtualised row, so a scroll
    // down a long release can never dispose it.
    expect(_byId(SemanticsIds.workbenchSelectToggle), findsOneWidget);
    await tester.tap(_byId(SemanticsIds.workbenchSelectToggle));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.workbenchBulkPane), findsNothing);
  });

  testWidgets('the bulk form says which medium the checked tracks are on', (
    tester,
  ) async {
    final repo = _repo()
      ..metadataFields = const MetadataFields(
        kinds: [
          KindFields(
            kind: MediaType.music,
            fields: [EditableField(name: 'media', writeBack: true)],
          ),
        ],
        entityTypes: [],
        reservedTagKeys: [],
      );
    await _pump(tester, repo);
    await tester.longPress(_trackRow('tr-A'));
    await tester.pumpAndSettle();
    await tester.tap(_trackRow('tr-B'));
    await tester.pumpAndSettle();

    final field = _byId(SemanticsIds.workbenchBulkField('media'));
    expect(
      find.descendant(
        of: _byId(SemanticsIds.workbenchBulkPane),
        matching: find.text(AppLocalizationsEn().metadataFieldMedia),
      ),
      findsOneWidget,
    );
    await tester.enterText(field, 'DVD');
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.workbenchBulkSave));
    await tester.pumpAndSettle();
    expect(repo.bulkEditCalls.single.fields, {'media': 'DVD'});
  });

  testWidgets('a bulk seed the server refuses says so at once and is asked '
      'once', (tester) async {
    final repo = _MetadataRefused({'tr-B'});
    _seeded(repo);
    await _pump(tester, repo);
    await tester.longPress(_trackRow('tr-A'));
    await tester.pumpAndSettle();
    await tester.tap(_trackRow('tr-B'));
    await tester.pumpAndSettle();
    await tester.pump(const Duration(seconds: 2));
    await tester.pump();

    expect(repo.asked['tr-B'], 1);
    final retry = find.widgetWithText(WaxButton, 'Try again');
    expect(tester.widget<WaxButton>(retry).busy, isFalse);
  });

  testWidgets('a rename seed the server refuses is asked once', (tester) async {
    final repo = _MetadataRefused({'tr-A', 'tr-B'});
    _seeded(repo);
    tester.view.physicalSize = const Size(1200, 2000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    // Not settled: a retrying card's busy Try again keeps frames coming
    // for the whole backoff, so settling would sit through it.
    await _mount(tester, repo);
    await tester.pump();
    await tester.pump(const Duration(seconds: 2));
    await tester.pump();

    // The album pane's seed reads the first member and nothing else.
    expect(repo.asked, {'tr-A': 1});
    final retry = find.widgetWithText(WaxButton, 'Try again');
    expect(tester.widget<WaxButton>(retry).busy, isFalse);
  });

  testWidgets('a shared value credits whoever set it on every track, and '
      'sources that differ credit no one', (tester) async {
    final repo = _repo();
    // Both tracks' artist was set by hand, and their album read from the
    // files. Their album artist agrees, but one track's was set by hand.
    repo.itemProvenance['tr-A'] = const [
      FieldProvenance(field: 'artist', source: 'user', locked: true),
      FieldProvenance(field: 'album_artist', source: 'user', locked: true),
    ];
    repo.itemProvenance['tr-B'] = const [
      FieldProvenance(field: 'artist', source: 'user', locked: true),
    ];
    repo.itemFieldsByPid['tr-A']!['album_artist'] = 'The Casket Girls';
    repo.itemFieldsByPid['tr-B']!['album_artist'] = 'The Casket Girls';
    await _pump(tester, repo);

    await tester.longPress(_trackRow('tr-A'));
    await tester.pumpAndSettle();
    await tester.tap(_trackRow('tr-B'));
    await tester.pumpAndSettle();

    /// The chip drawn level with [field]'s box, if any.
    String? chipBeside(String field) {
      final box = tester.getRect(_byId(SemanticsIds.workbenchBulkField(field)));
      for (final chip in find.byType(CodecChip).evaluate()) {
        final at = tester.getCenter(find.byWidget(chip.widget));
        if (at.dy >= box.top && at.dy <= box.bottom) {
          return (chip.widget as CodecChip).label;
        }
      }
      return null;
    }

    expect(chipBeside('artist'), 'a hand edit');
    expect(chipBeside('album'), 'the file\'s tags');
    expect(chipBeside('album_artist'), isNull);
    expect(chipBeside('title'), 'Mixed');
  });

  // The rewrite goes through the entity rename, not a bulk edit over a
  // drained member list: the server enumerates the members, so a page
  // that scrolled only part of the way cannot split the release.
  Future<void> rewriteAlbum(WidgetTester tester, String title) async {
    await tester.ensureVisible(_byId(SemanticsIds.albumRewriteField('album')));
    await tester.pumpAndSettle();
    await tester.enterText(
      _byId(SemanticsIds.albumRewriteField('album')),
      title,
    );
    await tester.pumpAndSettle();
    await tester.ensureVisible(_byId(SemanticsIds.albumRewriteApply));
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.albumRewriteApply));
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.albumRewriteConfirm));
    await tester.pumpAndSettle();
  }

  testWidgets('the rewrite section renames the release in place', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);
    final raised = _raised(tester);
    await rewriteAlbum(tester, 'Renamed Harbour');
    expect(raised.map(shellMessageText), ['Rewrote 2 tracks']);

    // Force, because the rewrite itself locks these fields: without it
    // the second rename would refuse on the first one's locks.
    final call = repo.renameEntityCalls.single;
    expect(call.entityType, 'album');
    expect(call.entityPid, _album);
    expect(call.fields, {'album': 'Renamed Harbour'});
    expect(call.force, isTrue);
    expect(repo.bulkEditCalls, isEmpty);

    // The release kept its pid, so the workbench stays where it is and
    // shows the new title.
    expect(find.text('Renamed Harbour'), findsWidgets);
    expect(find.text('Long Exposure'), findsNothing);
  });

  Future<void> press(WidgetTester tester, String control) async {
    await tester.ensureVisible(_byId(control));
    await tester.pumpAndSettle();
    await tester.tap(_byId(control));
    await tester.pumpAndSettle();
  }

  // Which files those are is the server's to know, so the pane sends no name,
  // and nothing of the release changes, so it asks nothing first.
  testWidgets('names the files lack go into them as they stand', (
    tester,
  ) async {
    final repo = _repo()..namesOwedByPid[_album] = 1;
    repo.renameEntityResult = const EntityRenameResult(
      entityPid: _album,
      outcome: EntityRenameOutcome.refreshed,
      members: 1,
      credits: 0,
    );
    await _pump(tester, repo);
    expect(find.text('Rewrite 2 tracks'), findsOneWidget);
    await press(tester, SemanticsIds.albumRewriteWriteBack);
    expect(find.text('Rewrite 1 track'), findsOneWidget);
    await press(tester, SemanticsIds.albumRewriteApply);

    expect(_byId(SemanticsIds.albumRewriteConfirm), findsNothing);
    final call = repo.renameEntityCalls.single;
    expect(call.fields, isEmpty);
    expect(call.writeBack, isTrue);
    expect(shellMessageText(raisedMessage(tester)), 'Rewrote 1 track');
  });

  testWidgets('a name typed is sent whatever the files lack', (tester) async {
    final repo = _repo()..namesOwedByPid[_album] = 1;
    await _pump(tester, repo);
    await press(tester, SemanticsIds.albumRewriteWriteBack);
    await tester.enterText(
      _byId(SemanticsIds.albumRewriteField('album')),
      'Longer Exposure',
    );
    await tester.pumpAndSettle();
    expect(find.text('Rewrite 2 tracks'), findsOneWidget);
    await press(tester, SemanticsIds.albumRewriteApply);
    await press(tester, SemanticsIds.albumRewriteConfirm);
    expect(repo.renameEntityCalls.single.fields, {'album': 'Longer Exposure'});
  });

  testWidgets('a release whose files have its names has nothing to send them', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);
    await press(tester, SemanticsIds.albumRewriteWriteBack);
    await press(tester, SemanticsIds.albumRewriteApply);
    expect(_byId(SemanticsIds.albumRewriteConfirm), findsNothing);
    expect(repo.renameEntityCalls, isEmpty);
  });

  group('the rewrite section\'s fields', () {
    String shown(WidgetTester tester, String field) => tester
        .widget<EditableText>(
          find.descendant(
            of: _byId(SemanticsIds.albumRewriteField(field)),
            matching: find.byType(EditableText),
          ),
        )
        .controller
        .text;

    Future<void> type(WidgetTester tester, String field, String text) async {
      final box = _byId(SemanticsIds.albumRewriteField(field));
      await tester.ensureVisible(box);
      await tester.enterText(box, text);
      await tester.pumpAndSettle();
    }

    // The pane can stay open for as long as it likes while another device
    // renames the release.
    testWidgets('take a rename made elsewhere, but for one typed in', (
      tester,
    ) async {
      final repo = _repo();
      repo.itemFieldsByPid['tr-A']!['album_artist'] = 'The Casket Girls';
      await _pump(tester, repo);
      await type(tester, 'album_artist', 'Typed Here');

      repo.itemFieldsByPid['tr-A']!
        ..['album'] = 'Named Elsewhere'
        ..['album_artist'] = 'Credited Elsewhere';
      ProviderScope.containerOf(tester.element(find.byType(AlbumPane)))
          .invalidate(musicItemsProvider);
      await tester.pumpAndSettle();

      expect(shown(tester, 'album'), 'Named Elsewhere');
      expect(shown(tester, 'album_artist'), 'Typed Here');
      await press(tester, SemanticsIds.albumRewriteApply);
      await press(tester, SemanticsIds.albumRewriteConfirm);
      expect(repo.renameEntityCalls.single.fields, {
        'album_artist': 'Typed Here',
      });
    });

    testWidgets('keep a name just sent until it is read back', (tester) async {
      final repo = _HeldMetadata();
      await _pump(tester, _seeded(repo));
      await type(tester, 'album', 'Sent From Here');
      final read = repo.held = Completer<void>();
      await press(tester, SemanticsIds.albumRewriteApply);
      await press(tester, SemanticsIds.albumRewriteConfirm);
      expect(repo.renameEntityCalls, hasLength(1));
      expect(shown(tester, 'album'), 'Sent From Here');
      read.complete();
      await tester.pumpAndSettle();
      expect(shown(tester, 'album'), 'Sent From Here');
    });
  });

  // An album's year follows its tracks rather than keying the release,
  // and the server refuses one in a rename, so the section offers the
  // two fields that key it and nothing it would only refuse.
  testWidgets('the rewrite section offers the keying fields alone', (
    tester,
  ) async {
    await _pump(tester, _repo());
    await tester.ensureVisible(_byId(SemanticsIds.albumRewriteField('album')));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.albumRewriteField('album')), findsOneWidget);
    expect(
      _byId(SemanticsIds.albumRewriteField('album_artist')),
      findsOneWidget,
    );
    expect(_byId(SemanticsIds.albumRewriteField('year')), findsNothing);
    expect(find.text('Album and album artist'), findsOneWidget);
  });

  /// Clears the release's MusicBrainz id in the album pane and saves.
  Future<void> clearMbid(WidgetTester tester) async {
    final mbid = _byId(SemanticsIds.metadataField('mbid'));
    await tester.ensureVisible(mbid);
    await tester.pumpAndSettle();
    await tester.enterText(mbid, '');
    await tester.pumpAndSettle();
    final save = _byId(SemanticsIds.metadataSave);
    await tester.ensureVisible(save);
    await tester.pumpAndSettle();
    await tester.tap(save);
    await tester.pump();
  }

  testWidgets('a rewrite onto a taken name merges, and the workbench '
      'follows the survivor', (tester) async {
    final repo = _merging();
    await _pump(tester, repo);
    final raised = _raised(tester);
    await rewriteAlbum(tester, 'Renamed Harbour');

    // The named release is gone, so the surface moved to the one that
    // absorbed it rather than sitting on a dead pid.
    expect(find.text('Renamed Harbour'), findsWidgets);
    expect(find.text('Long Exposure'), findsNothing);
    expect(raised.map(shellMessageText), ['Merged into the existing release.']);
    expect(raised.single.onAction, isNull);
    expect(
      raised.single.resolve(AppLocalizationsEs()),
      AppLocalizationsEs().musicAlbumRewriteMerged,
      reason: 'worded in the locale that draws it',
    );
  });

  testWidgets('a rewrite that merges once a page was opened over the '
      'workbench leaves that page up, offers the survivor in one message, '
      "and back returns to the survivor's workbench, not the release merged "
      'away', (tester) async {
    final repo = _merging();
    final router = await _openInApp(tester, repo);
    final gate = repo.renameEntityGate = Completer<void>();
    await rewriteAlbum(tester, 'Renamed Harbour');
    final raised = _raised(tester);

    unawaited(router.push<void>(WaxRoute.settings));
    await tester.pumpAndSettle();
    gate.complete();
    await tester.pump();

    expect(tester.takeException(), isNull);
    expect(_top(router), WaxRoute.settings, reason: 'where the visitor went');
    final offer = raised.single;
    expect(shellMessageText(offer), AppLocalizationsEn().metadataMergedReady);
    expect(offer.actionLabelIn(AppLocalizationsEn()), 'Open');
    final es = AppLocalizationsEs();
    expect(
      offer.resolve(es),
      es.metadataMergedReady,
      reason: 'worded at the draw',
    );
    expect(offer.actionLabelIn(es), es.commonOpen);
    await tester.pumpAndSettle();
    expect(find.text(AppLocalizationsEn().metadataMergedReady), findsOneWidget);

    // The workbench under that page is the survivor's now.
    tester.element(find.byType(WaxScaffold).last).back();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.metadata(_regrouped));
    expect(_anyPageOf(_album), isFalse);
    expect(find.text('Renamed Harbour'), findsWidgets);

    // Offered where the visitor was; here it is up already.
    offer.onAction!();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.metadata(_regrouped));
    expect(
      find.byType(ReleaseWorkbench, skipOffstage: false),
      findsOneWidget,
      reason: 'no second copy over itself',
    );

    tester.element(find.byType(ReleaseWorkbench)).back();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.music);
    expect(find.byType(ReleaseWorkbench, skipOffstage: false), findsNothing);
  });

  testWidgets('a rewrite that merges as its sheet is dismissed still takes '
      'the workbench to the survivor, and says so', (tester) async {
    final repo = _merging();
    await _pump(tester, repo, size: const Size(500, 900));
    await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
    await tester.pumpAndSettle();
    final gate = repo.renameEntityGate = Completer<void>();
    await rewriteAlbum(tester, 'Renamed Harbour');
    final raised = _raised(tester);

    await _dismissSheet(tester, SemanticsIds.albumEditor);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(
      tester.widget<ReleaseWorkbench>(find.byType(ReleaseWorkbench)).pid,
      _regrouped,
    );
    expect(find.text('Renamed Harbour'), findsWidgets);
    expect(raised.map(shellMessageText), ['Merged into the existing release.']);
    expect(raised.single.onAction, isNull);
  });

  testWidgets('an mbid cleared that merges as its sheet is dismissed still '
      'takes the workbench to the survivor, and says so', (tester) async {
    final repo = _merging()..entityEditMergesInto = _regrouped;
    repo.albums[_album] = const AlbumDetail(
      pid: _album,
      title: 'Long Exposure',
      mbid: 'b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d',
      itemCount: 2,
    );
    await _pump(tester, repo, size: const Size(500, 900));
    await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
    await tester.pumpAndSettle();
    final gate = repo.editEntityGate = Completer<void>();
    await clearMbid(tester);
    final raised = _raised(tester);

    await _dismissSheet(tester, SemanticsIds.albumEditor);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.entityEdits.single.edits, {'mbid': ''});
    expect(
      tester.widget<ReleaseWorkbench>(find.byType(ReleaseWorkbench)).pid,
      _regrouped,
    );
    expect(raised.map(shellMessageText), ['Merged into the existing release.']);
    expect(raised.single.onAction, isNull);
  });

  group('files still naming a cleared MusicBrainz ID', () {
    const twoOwed = MetadataEditResult(applied: true, stripsOwed: 2);

    FakeRepository holding(MetadataEditResult? result) {
      final repo = _repo()..entityEditResult = result;
      repo.albums[_album] = const AlbumDetail(
        pid: _album,
        title: 'Long Exposure',
        mbid: 'b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d',
        itemCount: 2,
      );
      return repo;
    }

    Future<void> flip(WidgetTester tester, String id) async {
      final control = _byId(id);
      await tester.ensureVisible(control);
      await tester.pumpAndSettle();
      await tester.tap(control);
      await tester.pump();
    }

    testWidgets('a clear that left write-back off counts them and offers to '
        'write, repeating only the clear with the first lock', (tester) async {
      final repo = holding(twoOwed);
      await _pump(tester, repo);
      final raised = _raised(tester);
      await flip(tester, SemanticsIds.metadataLock);
      await clearMbid(tester);
      await tester.pumpAndSettle();

      final offer = raised.single;
      expect(
        shellMessageText(offer),
        '2 files still name the old MusicBrainz ID',
      );
      expect(offer.actionLabel, 'Write to files');
      expect(offer.actionSemanticsId, SemanticsIds.entityStripsWrite);
      expect(offer.persist, isTrue);

      repo.entityEditResult = const MetadataEditResult(applied: true);
      offer.onAction!();
      await tester.pumpAndSettle();

      expect(repo.entityEdits, hasLength(2));
      expect(repo.entityEdits.first.writeBack, isFalse);
      expect(repo.entityEdits.first.lock, isFalse);
      final repeat = repo.entityEdits.last;
      expect(repeat.entityType, 'album');
      expect(repeat.entityPid, _album);
      expect(repeat.edits, {'mbid': ''});
      expect(repeat.writeBack, isTrue);
      expect(repeat.force, isTrue);
      expect(repeat.lock, isFalse);
      expect(raised.map(shellMessageText).last, 'Saved');
    });

    testWidgets('a first save with the lock on repeats with the lock on, and '
        'the repeat sweeps the catalog reads', (tester) async {
      final repo = holding(twoOwed);
      await _pump(tester, repo);
      final album = _watchedAlbum(tester);
      final raised = _raised(tester);
      await clearMbid(tester);
      await tester.pumpAndSettle();
      expect(album(), isNotNull);
      final before = repo.albumDetailReads[_album];
      repo.entityEditResult = const MetadataEditResult(applied: true);

      raised.single.onAction!();
      await tester.pumpAndSettle();

      expect(repo.entityEdits.first.lock, isTrue);
      expect(repo.entityEdits.last.lock, isTrue);
      expect(repo.albumDetailReads[_album], greaterThan(before!));
    });

    testWidgets('the write still reaches the server once the workbench was '
        'left', (tester) async {
      final repo = holding(twoOwed);
      await _pump(tester, repo, pushed: true);
      final router = GoRouter.of(tester.element(find.byType(ReleaseWorkbench)));
      final raised = _raised(tester);
      await clearMbid(tester);
      await tester.pumpAndSettle();
      final offer = raised.single;

      router.pop();
      await tester.pumpAndSettle();
      repo.entityEditResult = const MetadataEditResult(applied: true);
      offer.onAction!();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(repo.entityEdits.last.writeBack, isTrue);
      expect(raised.map(shellMessageText).last, 'Saved');
    });

    testWidgets('a write that leaves some owed points at Health, which '
        'opens the rule', (tester) async {
      final repo = holding(twoOwed);
      final router = await _openInApp(tester, repo);
      final raised = _raised(tester);
      await clearMbid(tester);
      await tester.pumpAndSettle();

      raised.single.onAction!();
      await tester.pumpAndSettle();

      final health = raised.last;
      expect(raised, hasLength(2));
      expect(
        shellMessageText(health),
        '2 files still name the old MusicBrainz ID. Library health lists '
        'them under "File tags out of sync with the catalog"',
      );
      expect(health.actionLabel, 'Open');
      expect(health.actionSemanticsId, SemanticsIds.entityStripsOpen);
      expect(health.persist, isTrue);
      health.onAction!();
      await tester.pumpAndSettle();
      expect(_top(router), WaxRoute.healthRule('write-unsynced'));
    });

    testWidgets('a refused write says why', (tester) async {
      final repo = holding(twoOwed);
      await _pump(tester, repo);
      final raised = _raised(tester);
      await clearMbid(tester);
      await tester.pumpAndSettle();
      const refusal = WaxDeckApiException(
        code: 'conflict',
        message: 'the album changed while the write waited',
        statusCode: 409,
      );
      repo.metadataError = refusal;

      raised.single.onAction!();
      await tester.pumpAndSettle();

      expect(shellMessageText(raised.last), AppLocalizationsEn().errorConflict);
    });

    testWidgets('a clear that wrote back and was refused by files points at '
        'Health, not at another write', (tester) async {
      final repo = holding(twoOwed);
      await _pump(tester, repo);
      final raised = _raised(tester);
      await flip(tester, SemanticsIds.metadataWriteback);
      await clearMbid(tester);
      await tester.pumpAndSettle();

      final health = raised.single;
      expect(shellMessageText(health), contains('Library health lists them'));
      expect(health.actionLabel, 'Open');
      expect(health.actionSemanticsId, SemanticsIds.entityStripsOpen);
      expect(repo.entityEdits, hasLength(1));
    });

    const rightId = 'cc197bad-dc9c-440d-a5b5-d52ba2e14234';

    /// Puts [rightId] in place of the album's, with a sort name beside it.
    Future<void> correct(WidgetTester tester) async {
      for (final (field, text) in [
        ('sort', 'Long Exposure, The'),
        ('mbid', rightId),
      ]) {
        final input = _byId(SemanticsIds.metadataField(field));
        await tester.ensureVisible(input);
        await tester.pumpAndSettle();
        await tester.enterText(input, text);
        await tester.pumpAndSettle();
      }
      final save = _byId(SemanticsIds.metadataSave);
      await tester.ensureVisible(save);
      await tester.pumpAndSettle();
      await tester.tap(save);
      await tester.pumpAndSettle();
    }

    testWidgets('a wrong ID put right with write-back off counts the files '
        'with what its release gave, and the write sends the ID again', (
      tester,
    ) async {
      final repo = holding(
        const MetadataEditResult(applied: true, valuesOwed: 3),
      );
      await _pump(tester, repo);
      final raised = _raised(tester);
      await flip(tester, SemanticsIds.metadataLock);
      await correct(tester);

      final offer = raised.single;
      expect(
        shellMessageText(offer),
        '3 files still have the label and other details of the old release',
      );
      expect(offer.actionLabel, 'Write to files');
      expect(offer.actionSemanticsId, SemanticsIds.entityStripsWrite);
      expect(repo.entityEdits.single.edits, {
        'sort': 'Long Exposure, The',
        'mbid': rightId,
      });

      repo.entityEditResult = const MetadataEditResult(applied: true);
      offer.onAction!();
      await tester.pumpAndSettle();

      final repeat = repo.entityEdits.last;
      expect(repo.entityEdits, hasLength(2));
      expect(repeat.edits, {'mbid': rightId});
      expect(repeat.writeBack, isTrue);
      expect(repeat.force, isTrue);
      expect(repeat.lock, isFalse);
      expect(raised.map(shellMessageText).last, 'Saved');
      expect(bellRows(_containerOf(tester)), isEmpty);
    });

    testWidgets('a corrected ID one file would not take is kept with the '
        'file', (tester) async {
      final repo = holding(
        const MetadataEditResult(applied: true, valuesOwed: 1),
      );
      await _pump(tester, repo);
      final container = _containerOf(tester);
      await container.read(authControllerProvider.future);
      final raised = _raised(tester);
      await correct(tester);
      repo.entityEditResult = const MetadataEditResult(
        applied: true,
        writeBackFailures: [
          WriteBackFailure(filePid: 'fl-2', path: 'b.flac', reason: 'denied'),
        ],
      );
      raised.single.onAction!();
      await tester.pumpAndSettle();

      final row = bellRows(container).single;
      expect(row.text, AppLocalizationsEn().metadataWriteBackWarning);
      expect(row.openNames, ['Long Exposure: MusicBrainz ID']);
      expect(row.details, ['b.flac: denied']);
    });

    testWidgets('a clear says both what names the ID and what its release '
        'gave, each with its own count', (tester) async {
      final repo = holding(
        const MetadataEditResult(applied: true, stripsOwed: 2, valuesOwed: 3),
      );
      await _pump(tester, repo);
      final raised = _raised(tester);
      await clearMbid(tester);
      await tester.pumpAndSettle();
      expect(
        shellMessageText(raised.single),
        '2 files still name the old MusicBrainz ID. 3 files still have the '
        'label and other details of the old release',
      );

      // Some refused the write.
      repo.entityEditResult = const MetadataEditResult(
        applied: true,
        stripsOwed: 1,
        valuesOwed: 1,
      );
      raised.single.onAction!();
      await tester.pumpAndSettle();
      expect(repo.entityEdits.last.edits, {'mbid': ''});
      expect(
        shellMessageText(raised.last),
        '1 file still names the old MusicBrainz ID. 1 file still has the '
        'label and other details of the old release. Library health lists '
        'it under "File tags out of sync with the catalog"',
      );
    });

    testWidgets('a corrected ID the files refused points at Health', (
      tester,
    ) async {
      final repo = holding(
        const MetadataEditResult(applied: true, valuesOwed: 2),
      );
      await _pump(tester, repo);
      final raised = _raised(tester);
      await flip(tester, SemanticsIds.metadataWriteback);
      await correct(tester);

      expect(
        shellMessageText(raised.single),
        '2 files still have the label and other details of the old release. '
        'Library health lists them under "File tags out of sync with the '
        'catalog"',
      );
      expect(raised.single.actionSemanticsId, SemanticsIds.entityStripsOpen);
    });

    testWidgets('a merge says so, then points at Health', (tester) async {
      final repo = _merging()
        ..entityEditResult = const MetadataEditResult(
          applied: true,
          mergedInto: _regrouped,
          stripsOwed: 3,
        );
      repo.albums[_album] = const AlbumDetail(
        pid: _album,
        title: 'Long Exposure',
        mbid: 'b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d',
        itemCount: 2,
      );
      await _pump(tester, repo);
      final raised = _raised(tester);
      await clearMbid(tester);
      await tester.pumpAndSettle();

      expect(raised.map(shellMessageText), [
        'Merged into the existing release.',
        '3 files still name the old MusicBrainz ID. Library health lists '
            'them under "File tags out of sync with the catalog"',
      ]);
      expect(raised.last.actionSemanticsId, SemanticsIds.entityStripsOpen);
      // The merge moved the page, not the curator: what is owed is all the
      // bell has of it.
      expect(reportedOnBell(_containerOf(tester)), [
        '${shellMessageText(raised.last)}\nLong Exposure',
      ]);
    });

    testWidgets('an album saved once its workbench was left is no news', (
      tester,
    ) async {
      final repo = holding(null);
      await _pump(tester, repo);
      final raised = _raised(tester);
      final container = _containerOf(tester);
      await container.read(authControllerProvider.future);
      final gate = repo.editEntityGate = Completer<void>();
      await clearMbid(tester);
      routerOf(tester).go(WaxRoute.notifications);
      await tester.pump(const Duration(seconds: 1));
      gate.complete();
      await tester.pumpAndSettle();

      expect(raised.map(shellMessageText), ['Saved']);
      expect(reportedOnBell(container), isEmpty);
    });

    testWidgets('a clear that left nothing owed just says Saved', (
      tester,
    ) async {
      final repo = holding(null);
      await _pump(tester, repo);
      final raised = _raised(tester);
      await clearMbid(tester);
      await tester.pumpAndSettle();

      expect(raised.map(shellMessageText), ['Saved']);
      expect(raised.single.onAction, isNull);
    });
  });

  /// The whole app at a phone's width on the workbench gone to as a link
  /// is (the player's Edit metadata goes there the same way).
  Future<GoRouter> goneToAtPhoneWidth(
    WidgetTester tester,
    FakeRepository repo,
  ) async {
    tester.view.physicalSize = const Size(500, 900);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final container = appContainer(repo: repo);
    await pumpWholeApp(tester, container: container);
    final router = container.read(routerProvider)
      ..go(WaxRoute.metadata(_album));
    await tester.pumpAndSettle();
    return router;
  }

  testWidgets('the album sheet goes with its workbench when a go to another '
      "release takes the workbench's page", (tester) async {
    final router = await goneToAtPhoneWidth(tester, _merging());
    await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.albumEditor), findsOneWidget);

    router.go(WaxRoute.metadata(_regrouped));
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(_top(router), WaxRoute.metadata(_regrouped));
    expect(_byId(SemanticsIds.albumEditor), findsNothing);
    expect(
      tester.widget<ReleaseWorkbench>(find.byType(ReleaseWorkbench)).pid,
      _regrouped,
    );
  });

  testWidgets('the bulk sheet goes with its workbench when a go to another '
      "release takes the workbench's page", (tester) async {
    final router = await goneToAtPhoneWidth(tester, _merging());
    await tester.longPress(_trackRow('tr-A'));
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.workbenchBulkEdit));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.workbenchBulkPane), findsOneWidget);

    router.go(WaxRoute.metadata(_regrouped));
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(_top(router), WaxRoute.metadata(_regrouped));
    expect(_byId(SemanticsIds.workbenchBulkPane), findsNothing);
  });

  testWidgets('a save from the album sheet as a go to another release takes '
      'its workbench still goes out, and says so', (tester) async {
    final repo = _merging();
    final router = await goneToAtPhoneWidth(tester, repo);
    await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
    await tester.pumpAndSettle();
    final label = _byId(SemanticsIds.metadataField('label'));
    await tester.ensureVisible(label);
    await tester.pumpAndSettle();
    await tester.enterText(label, 'Harbour Lights Records');
    await tester.pumpAndSettle();
    final raised = _raised(tester);

    router.go(WaxRoute.metadata(_regrouped));
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.workbenchDiscardConfirm));
    await tester.pump();
    // The sheet, still drawn, answers its Save as the workbench that
    // opened it has gone.
    tester
        .widgetList<WaxButton>(find.byType(WaxButton))
        .firstWhere((button) => button.semanticsId == SemanticsIds.metadataSave)
        .onPressed!();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.entityEdits.single.edits, {'label': 'Harbour Lights Records'});
    expect(raised.map(shellMessageText), ['Saved']);
    expect(_byId(SemanticsIds.albumEditor), findsNothing);
  });

  testWidgets('a rewrite that merges while its sheet is up closes the sheet '
      'and puts the survivor in place of the workbench', (tester) async {
    final repo = _merging();
    final router = await _openInApp(tester, repo, size: const Size(500, 900));
    await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
    await tester.pumpAndSettle();
    final raised = _raised(tester);
    await rewriteAlbum(tester, 'Renamed Harbour');

    expect(tester.takeException(), isNull);
    expect(_byId(SemanticsIds.albumEditor), findsNothing);
    expect(_top(router), WaxRoute.metadata(_regrouped));
    expect(find.text('Renamed Harbour'), findsWidgets);
    expect(raised.map(shellMessageText), ['Merged into the existing release.']);

    tester.element(find.byType(ReleaseWorkbench)).back();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.music);
    expect(find.byType(ReleaseWorkbench, skipOffstage: false), findsNothing);
  });

  testWidgets('a rewrite that merges once its sheet and the workbench were '
      'left offers the survivor where the visitor is, in one message', (
    tester,
  ) async {
    final repo = _merging();
    await _pump(tester, repo, size: const Size(500, 900), pushed: true);
    final router = GoRouter.of(tester.element(find.byType(ReleaseWorkbench)));
    await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
    await tester.pumpAndSettle();
    final gate = repo.renameEntityGate = Completer<void>();
    await rewriteAlbum(tester, 'Renamed Harbour');
    final raised = _raised(tester);

    await _dismissSheet(tester, SemanticsIds.albumEditor);
    router.pop();
    await tester.pumpAndSettle();
    expect(find.byType(ReleaseWorkbench), findsNothing);
    final left = _top(router);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(_top(router), left, reason: 'where the visitor went');
    expect(find.byType(ReleaseWorkbench, skipOffstage: false), findsNothing);
    final offer = raised.single;
    expect(shellMessageText(offer), AppLocalizationsEn().metadataMergedReady);
    expect(offer.actionLabelIn(AppLocalizationsEn()), 'Open');

    offer.onAction!();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.metadata(_regrouped));
    expect(find.text('Renamed Harbour'), findsWidgets);
  });

  testWidgets('an mbid cleared that merges once back left the workbench '
      'offers the survivor in one message, and the release is not shown '
      'again', (tester) async {
    final repo = _merging()..entityEditMergesInto = _regrouped;
    repo.albums[_album] = const AlbumDetail(
      pid: _album,
      title: 'Long Exposure',
      mbid: 'b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d',
      itemCount: 2,
    );
    final router = await _openInApp(tester, repo);
    final gate = repo.editEntityGate = Completer<void>();
    await clearMbid(tester);
    final raised = _raised(tester);

    tester.element(find.byType(ReleaseWorkbench)).back();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.music);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.entityEdits.single.edits, {'mbid': ''});
    expect(_top(router), WaxRoute.music, reason: 'where the visitor went');
    expect(find.byType(ReleaseWorkbench, skipOffstage: false), findsNothing);
    final offer = raised.single;
    expect(shellMessageText(offer), AppLocalizationsEn().metadataMergedReady);
    expect(offer.actionLabelIn(AppLocalizationsEn()), 'Open');
    expect(find.text(AppLocalizationsEn().metadataMergedReady), findsOneWidget);

    offer.onAction!();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.metadata(_regrouped));
    expect(
      tester.widget<ReleaseWorkbench>(find.byType(ReleaseWorkbench)).pid,
      _regrouped,
    );
  });

  /// Checks both tracks and moves them onto another album's name, which
  /// the server answers with the release they landed on; settled unless
  /// the server is held, which keeps the save busy.
  Future<void> regroup(
    WidgetTester tester,
    FakeRepository repo, {
    bool held = false,
  }) async {
    repo.bulkEditRegroupsTo = _regrouped;
    await tester.longPress(_trackRow('tr-A'));
    await tester.pumpAndSettle();
    await tester.tap(_trackRow('tr-B'));
    await tester.pumpAndSettle();
    await tester.enterText(
      _byId(SemanticsIds.workbenchBulkField('album')),
      'Renamed Harbour',
    );
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.workbenchBulkSave));
    if (held) {
      await tester.pump();
    } else {
      await tester.pumpAndSettle();
    }
  }

  testWidgets("a regroup's door opens the release the tracks moved to in "
      'place of the workbench', (tester) async {
    final repo = _merging();
    await _pump(tester, repo, pushed: true);
    final router = GoRouter.of(tester.element(find.byType(ReleaseWorkbench)));
    await regroup(tester, repo);

    final door = raisedMessage(tester)!;
    expect(door.actionLabel, 'Open it');
    await pressRaisedAction(tester);

    expect(tester.takeException(), isNull);
    expect(_top(router), WaxRoute.metadata(_regrouped));
    expect(
      tester.widget<ReleaseWorkbench>(find.byType(ReleaseWorkbench)).pid,
      _regrouped,
    );
  });

  testWidgets("a regroup's door taken once the workbench was left opens the "
      'release the tracks moved to where the visitor is', (tester) async {
    final repo = _merging();
    await _pump(tester, repo, pushed: true);
    final router = GoRouter.of(tester.element(find.byType(ReleaseWorkbench)));
    await regroup(tester, repo);
    expect(raisedMessage(tester)!.actionLabel, 'Open it');

    router.pop();
    await tester.pumpAndSettle();
    expect(find.byType(ReleaseWorkbench), findsNothing);
    await pressRaisedAction(tester);

    expect(tester.takeException(), isNull);
    expect(_top(router), WaxRoute.metadata(_regrouped));
    expect(
      tester.widget<ReleaseWorkbench>(find.byType(ReleaseWorkbench)).pid,
      _regrouped,
    );
  });

  testWidgets('a rename that lands once the workbench was left says so '
      'where the visitor is, and the release is read again', (tester) async {
    final repo = _repo();
    await _pump(tester, repo, pushed: true);
    final router = GoRouter.of(tester.element(find.byType(ReleaseWorkbench)));
    final album = _watchedAlbum(tester);
    final gate = repo.renameEntityGate = Completer<void>();
    await rewriteAlbum(tester, 'Renamed Harbour');
    final raised = _raised(tester);

    router.pop();
    await tester.pumpAndSettle();
    expect(find.byType(ReleaseWorkbench), findsNothing);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(raised.map(shellMessageText), [
      AppLocalizationsEn().musicAlbumRewriteRenamed(2),
    ]);
    expect(album()?.title, 'Renamed Harbour');
  });

  testWidgets('a rename refused once the workbench was left says so where '
      'the visitor is', (tester) async {
    final repo = _repo();
    await _pump(tester, repo, pushed: true);
    final router = GoRouter.of(tester.element(find.byType(ReleaseWorkbench)));
    final gate = repo.renameEntityGate = Completer<void>();
    await rewriteAlbum(tester, 'Renamed Harbour');
    final raised = _raised(tester);

    router.pop();
    await tester.pumpAndSettle();
    const refusal = WaxDeckApiException(
      code: 'conflict',
      message: 'that name is reserved',
      statusCode: 409,
    );
    repo.metadataError = refusal;
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(raised.map(shellMessageText), [
      explainRefusal(AppLocalizationsEn(), refusal),
    ]);
  });

  testWidgets('an album saved once the workbench was left says so where the '
      'visitor is, and the release is read again', (tester) async {
    final repo = _repo();
    await _pump(tester, repo, pushed: true);
    final router = GoRouter.of(tester.element(find.byType(ReleaseWorkbench)));
    final album = _watchedAlbum(tester);
    final gate = repo.editEntityGate = Completer<void>();
    final label = _byId(SemanticsIds.metadataField('label'));
    await tester.ensureVisible(label);
    await tester.pumpAndSettle();
    await tester.enterText(label, 'Harbour Lights Records');
    await tester.pumpAndSettle();
    final save = _byId(SemanticsIds.metadataSave);
    await tester.ensureVisible(save);
    await tester.pumpAndSettle();
    await tester.tap(save);
    await tester.pump();
    final raised = _raised(tester);

    router.pop();
    await tester.pumpAndSettle();
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.entityEdits.single.edits, {'label': 'Harbour Lights Records'});
    expect(raised.map(shellMessageText), ['Saved']);
    expect(album()?.label, 'Harbour Lights Records');
  });

  testWidgets('a bulk edit that lands once the workbench was left says so '
      'where the visitor is, and its door opens the release the tracks '
      'moved to', (tester) async {
    final repo = _merging();
    await _pump(tester, repo, pushed: true);
    final router = GoRouter.of(tester.element(find.byType(ReleaseWorkbench)));
    final container = _containerOf(tester);
    final listing = (
      dimension: MusicDimension.albums,
      segment: _album,
      domain: BrowseDomain.wholeLibrary,
      order: null,
    );
    container.listen(musicItemsProvider(listing), (_, _) {});
    final gate = repo.bulkEditGate = Completer<void>();
    await regroup(tester, repo, held: true);
    final raised = _raised(tester);

    router.pop();
    await tester.pumpAndSettle();
    repo.facetItems['album ${_album.substring(3)}'] = <ItemSummary>[
      testItem('tr-A', title: 'Fresh Name'),
    ];
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(raised.map(shellMessageText), [
      'Edited 2 tracks\nThe edited tracks moved to a new album entry.',
    ]);
    expect(raised.single.actionLabelIn(AppLocalizationsEn()), 'Open it');
    // On the bell too, leading to the album the tracks moved to.
    expect(
      container.read(notificationsViewProvider).rows.single.location,
      WaxRoute.metadata(_regrouped),
    );
    expect(
      container
          .read(musicItemsProvider(listing))
          .value
          ?.items
          .map((item) => item.title),
      ['Fresh Name'],
    );

    raised.single.onAction!();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.metadata(_regrouped));
  });

  testWidgets("a member's save that lands once the workbench was left has the "
      "release's members read again", (tester) async {
    final repo = _repo()..editItemMetadataGate = Completer<void>();
    await _pump(tester, repo, pushed: true);
    final router = GoRouter.of(tester.element(find.byType(ReleaseWorkbench)));
    final container = _containerOf(tester);
    final listing = (
      dimension: MusicDimension.albums,
      segment: _album,
      domain: BrowseDomain.wholeLibrary,
      order: null,
    );
    container.listen(musicItemsProvider(listing), (_, _) {});
    await tester.tap(_trackRow('tr-A'));
    await tester.pumpAndSettle();
    await tester.enterText(
      _byId(SemanticsIds.metadataField('title')),
      'Fresh Name',
    );
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.metadataSave));
    await tester.pump();

    router.pop();
    await tester.pumpAndSettle();
    repo.facetItems['album ${_album.substring(3)}'] = <ItemSummary>[
      testItem('tr-A', title: 'Fresh Name'),
      testItem('tr-B', title: 'Nightjar'),
    ];
    repo.editItemMetadataGate!.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(
      container
          .read(musicItemsProvider(listing))
          .value
          ?.items
          .map((item) => item.title),
      ['Fresh Name', 'Nightjar'],
    );
  });

  /// The release attributed its cover to [from], as the album page draws
  /// it, and its front slot filled.
  FakeRepository coverFrom(String from) {
    final repo = _repo()
      ..artRoles.add(const ArtRoleInfo(role: 'front', format: 'jpeg'))
      ..entityArtworkGate = Completer<void>();
    repo.albums[_album] = AlbumDetail(
      pid: _album,
      title: 'Long Exposure',
      itemCount: 2,
      artSource: ArtSource(source: from),
    );
    return repo;
  }

  /// Back from the workbench to the album page while the cover write is
  /// held, the release then attributing its cover to [now] as the write
  /// lands.
  Future<void> leaveThenLand(
    WidgetTester tester,
    GoRouter router,
    FakeRepository repo,
    String now,
  ) async {
    // Frames rather than settling: the slot draws busy while it writes.
    await tester.pump(const Duration(milliseconds: 500));
    tester.element(find.byType(ReleaseWorkbench)).back();
    await tester.pumpAndSettle();
    expect(_top(router), _albumPage);
    final album = repo.albums[_album]!;
    repo.albums[_album] = AlbumDetail(
      pid: _album,
      title: album.title,
      itemCount: album.itemCount,
      artSource: ArtSource(source: now),
    );
    repo.entityArtworkGate!.complete();
    await tester.pumpAndSettle();
  }

  testWidgets('a cover set once the workbench was left has the album page '
      'say where its cover now comes from', (tester) async {
    final repo = coverFrom('tag');
    final router = await _openInApp(
      tester,
      repo,
      from: _albumPage,
      picker: _OneImage(),
    );
    final set = _byId(SemanticsIds.artSlotSet('front'));
    await tester.ensureVisible(set);
    await tester.pumpAndSettle();
    await tester.tap(set);
    await tester.pump();

    await leaveThenLand(tester, router, repo, 'user');

    expect(tester.takeException(), isNull);
    expect(repo.entityArtworkCalls.single.entityPid, _album);
    expect(find.text('Art set by hand'), findsOneWidget);
    expect(find.text('Art from the file'), findsNothing);
  });

  testWidgets('a cover set in the workbench reaches the albums index under '
      'it under its new version', (tester) async {
    final repo = coverFrom('tag');
    final art = repo.artUrlFor(_album);
    FacetBucket covered(String version) => FacetBucket(
      key: _album.substring(3),
      label: 'Long Exposure',
      count: 2,
      entityPid: _album,
      artUrl: '$art?v=$version',
    );
    repo.facets['album'] = [covered('1')];
    final albums = WaxRoute.musicIndex(MusicDimension.albums);
    final router = await _openInApp(
      tester,
      repo,
      from: albums,
      picker: _OneImage(),
    );
    final container = ProviderScope.containerOf(
      tester.element(find.byType(ReleaseWorkbench)),
      listen: false,
    );
    final store = container.read(artworkStoreProvider) as FakeArtworkStore;
    expect(store.requested, contains('$art?v=1'));
    int indexReads() =>
        repo.facetReads.where((read) => read.dimension == 'album').length;
    final before = indexReads();
    final set = _byId(SemanticsIds.artSlotSet('front'));
    await tester.ensureVisible(set);
    await tester.pumpAndSettle();
    await tester.tap(set);
    await tester.pump();
    // The server mints the new cover's version into what it lists.
    repo.facets['album'] = [covered('2')];
    repo.entityArtworkGate!.complete();
    await tester.pumpAndSettle();

    expect(repo.entityArtworkCalls.single.entityPid, _album);
    expect(indexReads(), before, reason: 'a covered index reads nothing');

    store.requested.clear();
    tester.element(find.byType(ReleaseWorkbench)).back();
    await tester.pumpAndSettle();
    expect(_top(router), albums);
    expect(indexReads(), before + 1);
    // The old picture stands until the read answers.
    expect(store.requested.last, '$art?v=2');
  });

  testWidgets('a cover cleared once the workbench was left has the album page '
      'say where its cover now comes from', (tester) async {
    final repo = coverFrom('user');
    final router = await _openInApp(tester, repo, from: _albumPage);
    final clear = _byId(SemanticsIds.artSlotClear('front'));
    await tester.ensureVisible(clear);
    await tester.pumpAndSettle();
    await tester.tap(clear);
    await tester.pumpAndSettle();
    await tester.enterText(_byId(SemanticsIds.confirmField), 'clear');
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.confirmAccept));
    await tester.pump();

    await leaveThenLand(tester, router, repo, 'tag');

    expect(tester.takeException(), isNull);
    expect(repo.clearEntityArtworkCalls.single.entityPid, _album);
    expect(find.text('Art from the file'), findsOneWidget);
    expect(find.text('Art set by hand'), findsNothing);
  });

  testWidgets('keys act on the list, and never while a form field has '
      'focus', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);

    // Cursor onto the first track, then space checks it: the selection
    // starts from the keyboard alone.
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.sendKeyEvent(LogicalKeyboardKey.space);
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.workbenchBulkPane), findsOneWidget);

    // Escape leaves the selection.
    await tester.sendKeyEvent(LogicalKeyboardKey.escape);
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.workbenchBulkPane), findsNothing);
    expect(_byId(SemanticsIds.albumEditor), findsOneWidget);

    // With a text field focused, the same keys are typing, not
    // commands: nothing may steal a space mid-word.
    await tester.tap(_byId(SemanticsIds.metadataField('sort')));
    await tester.pumpAndSettle();
    await tester.sendKeyEvent(LogicalKeyboardKey.space);
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.workbenchBulkPane), findsNothing);
  });

  testWidgets('compact is the list alone, and a track pushes its own '
      'editor', (tester) async {
    final repo = _repo();
    await _pump(tester, repo, size: const Size(500, 900));

    // No pane below the two-pane width: the list is the screen.
    expect(_byId(SemanticsIds.workbenchPane), findsNothing);
    expect(_byId(SemanticsIds.albumEditor), findsNothing);

    await tester.tap(_trackRow('tr-A'));
    await tester.pumpAndSettle();

    // The member's canonical location, through the real route table.
    expect(_byId(SemanticsIds.metadataEditor), findsOneWidget);
  });

  testWidgets('compact opens the album form as a sheet', (tester) async {
    final repo = _repo();
    await _pump(tester, repo, size: const Size(500, 900));

    await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
    await tester.pumpAndSettle();

    expect(_byId(SemanticsIds.albumEditor), findsOneWidget);
  });

  testWidgets('compact bulk bar opens the bulk form as a sheet', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo, size: const Size(500, 900));

    await tester.longPress(_trackRow('tr-A'));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.workbenchBulkBar), findsOneWidget);

    await tester.tap(_byId(SemanticsIds.workbenchBulkEdit));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.workbenchBulkPane), findsOneWidget);
  });

  testWidgets('a dirty pane asks before a selection change discards it', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);

    await tester.tap(_trackRow('tr-A'));
    await tester.pumpAndSettle();
    await tester.enterText(
      _byId(SemanticsIds.metadataField('title')),
      'Half-typed rename',
    );
    await tester.pumpAndSettle();

    // Swapping to the album row would re-key the pane and drop the
    // draft, so the workbench asks first; Cancel keeps everything.
    await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.workbenchDiscardConfirm), findsOneWidget);
    expect(
      find.text('The edits you have not saved here will be lost.'),
      findsOneWidget,
    );
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(find.text('Half-typed rename'), findsOneWidget);
    expect(_byId(SemanticsIds.albumEditor), findsNothing);

    // Confirming really discards and swaps.
    await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.workbenchDiscardConfirm));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.albumEditor), findsOneWidget);

    // A clean pane swaps without asking.
    await tester.tap(_trackRow('tr-B'));
    await tester.pumpAndSettle();
    expect(_byId(SemanticsIds.workbenchDiscardConfirm), findsNothing);
    expect(_byId(SemanticsIds.metadataField('title')), findsOneWidget);
  });

  group('a window made too narrow for the pane', () {
    Future<void> resize(WidgetTester tester, double width) async {
      tester.view.physicalSize = Size(width, 1200);
      await tester.pumpAndSettle();
    }

    Future<void> typeInTrack(WidgetTester tester) async {
      await tester.tap(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      await tester.enterText(
        _byId(SemanticsIds.metadataField('title')),
        'Salt Harbor',
      );
      await tester.pumpAndSettle();
    }

    Future<void> back(WidgetTester tester) async {
      await tester.tap(_byId(SemanticsIds.navBack));
      await tester.pumpAndSettle();
    }

    Future<void> discard(WidgetTester tester) async {
      await back(tester);
      await tester.tap(_byId(SemanticsIds.workbenchDiscardConfirm));
      await tester.pumpAndSettle();
    }

    Future<void> save(WidgetTester tester) async {
      await tester.ensureVisible(_byId(SemanticsIds.metadataSave));
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.metadataSave));
      await tester.pumpAndSettle();
    }

    // Somebody else's track joins the album, so it is no longer theirs.
    Future<void> joined(WidgetTester tester, FakeRepository repo) async {
      repo.albums[_album] = _uploaders(mayCurate: false).albums[_album]!;
      _containerOf(tester).invalidate(albumDetailProvider(_album));
      await tester.pumpAndSettle();
    }

    for (final width in [360.0, 700.0]) {
      testWidgets("shows a track's unsaved typing alone at $width, and beside "
          'the list once wide again', (tester) async {
        final repo = _repo();
        await _openInApp(tester, repo);
        await typeInTrack(tester);

        await resize(tester, width);
        expect(find.text('Salt Harbor'), findsOneWidget);
        expect(_byId(SemanticsIds.workbenchList), findsNothing);

        await resize(tester, 1600);
        expect(find.text('Salt Harbor'), findsOneWidget);
        expect(_byId(SemanticsIds.workbenchList), findsOneWidget);
        await save(tester);
        expect(repo.itemFieldsByPid['tr-A']!['title'], 'Salt Harbor');
      });
    }

    testWidgets("shows an edition's unsaved typing alone, and the list's keys "
        'wait', (tester) async {
      await _openInApp(tester, _repo());
      await tester.enterText(
        _byId(SemanticsIds.metadataField('label')),
        'Harbour',
      );
      await tester.pumpAndSettle();

      await resize(tester, 360);
      expect(find.text('Harbour'), findsOneWidget);
      // Off the field, onto a control under the page's keys.
      for (var i = 0; i < 12; i++) {
        final on = FocusManager.instance.primaryFocus!.context!;
        if (on.findAncestorWidgetOfExactType<WaxSwitch>() != null) break;
        await tester.sendKeyEvent(LogicalKeyboardKey.tab);
        await tester.pump();
      }
      expect(
        FocusManager.instance.primaryFocus!.context!
            .findAncestorWidgetOfExactType<WaxSwitch>(),
        isNotNull,
      );
      await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
      await tester.sendKeyEvent(LogicalKeyboardKey.keyE);
      await tester.pumpAndSettle();
      expect(find.byType(BottomSheet), findsNothing);
    });

    testWidgets("shows the bulk form's unsaved typing alone, and the "
        'selection once it is dropped', (tester) async {
      await _openInApp(tester, _repo());
      await tester.longPress(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      await tester.enterText(
        _byId(SemanticsIds.workbenchBulkField('artist')),
        'Wren',
      );
      await tester.pumpAndSettle();

      await resize(tester, 500);
      expect(find.text('Wren'), findsOneWidget);
      expect(_byId(SemanticsIds.workbenchBulkBar), findsNothing);
      await discard(tester);
      expect(_byId(SemanticsIds.workbenchBulkPane), findsNothing);
      expect(_byId(SemanticsIds.workbenchBulkBar), findsOneWidget);
    });

    testWidgets('asks before back drops the typing for the list', (
      tester,
    ) async {
      final router = await _openInApp(tester, _repo());
      await typeInTrack(tester);
      await resize(tester, 700);

      await back(tester);
      await tester.tap(find.text('Cancel'));
      await tester.pumpAndSettle();
      expect(find.text('Salt Harbor'), findsOneWidget);

      await discard(tester);
      expect(_byId(SemanticsIds.workbenchPane), findsNothing);
      expect(_byId(SemanticsIds.workbenchList), findsOneWidget);
      await resize(tester, 1600);
      expect(find.text('Salt Harbor'), findsNothing);

      await resize(tester, 700);
      expect(_byId(SemanticsIds.workbenchList), findsOneWidget);
      await back(tester);
      expect(_top(router), WaxRoute.music);
    });

    testWidgets('keeps the form up once saved, and back is the list unasked', (
      tester,
    ) async {
      final repo = _repo();
      await _openInApp(tester, repo);
      await typeInTrack(tester);
      await resize(tester, 700);
      await save(tester);
      expect(repo.itemFieldsByPid['tr-A']!['title'], 'Salt Harbor');
      expect(_byId(SemanticsIds.workbenchPane), findsOneWidget);

      await back(tester);
      expect(_byId(SemanticsIds.workbenchDiscardConfirm), findsNothing);
      expect(_byId(SemanticsIds.workbenchPane), findsNothing);
      expect(_byId(SemanticsIds.workbenchList), findsOneWidget);
    });

    testWidgets('turned upright over the question, drops the typing for the '
        'list', (tester) async {
      await _openInApp(tester, _repo());
      await typeInTrack(tester);
      await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
      await tester.pumpAndSettle();
      await resize(tester, 700);
      await tester.tap(_byId(SemanticsIds.workbenchDiscardConfirm));
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.workbenchPane), findsNothing);
      expect(_byId(SemanticsIds.workbenchList), findsOneWidget);
    });

    testWidgets('widened over the question, drops the typing and asks about '
        'what is typed next', (tester) async {
      await _openInApp(tester, _repo());
      await typeInTrack(tester);
      await resize(tester, 700);
      await back(tester);
      await resize(tester, 1600);
      await tester.tap(_byId(SemanticsIds.workbenchDiscardConfirm));
      await tester.pumpAndSettle();
      expect(find.text('Salt Harbor'), findsNothing);
      expect(_byId(SemanticsIds.workbenchList), findsOneWidget);

      await tester.enterText(
        _byId(SemanticsIds.metadataField('title')),
        'Salt Harbors',
      );
      await tester.pumpAndSettle();
      await tester.tap(_trackRow('tr-B'));
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.workbenchDiscardConfirm), findsOneWidget);
    });

    testWidgets('is the list again once a bulk save has moved its tracks off '
        'the album', (tester) async {
      final repo = _repo();
      await _openInApp(tester, repo);
      await tester.longPress(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      await tester.enterText(
        _byId(SemanticsIds.workbenchBulkField('album')),
        'Elsewhere',
      );
      await tester.pumpAndSettle();
      await resize(tester, 500);
      repo.facetItems['album ${_album.substring(3)}'] = [
        testItem('tr-B', title: 'Nightjar'),
      ];
      await tester.tap(_byId(SemanticsIds.workbenchBulkSave));
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.workbenchPane), findsNothing);
      expect(_byId(SemanticsIds.workbenchList), findsOneWidget);
    });

    testWidgets('is the list alone with nothing typed', (tester) async {
      await _openInApp(tester, _repo());
      await tester.tap(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      await resize(tester, 700);
      expect(_byId(SemanticsIds.workbenchPane), findsNothing);
      expect(_byId(SemanticsIds.workbenchList), findsOneWidget);
    });

    for (final saves in [true, false]) {
      testWidgets('refuses whoever the album is no longer theirs alone for as '
          'soon as the typing is ${saves ? 'saved' : 'dropped'}', (
        tester,
      ) async {
        final repo = _uploaders();
        await _openInApp(tester, repo);
        await typeInTrack(tester);
        await joined(tester, repo);

        await resize(tester, 700);
        expect(find.text(_refusedHeading), findsNothing);
        expect(find.text('Salt Harbor'), findsOneWidget);
        await (saves ? save(tester) : discard(tester));
        expect(
          repo.itemFieldsByPid['tr-A']!['title'],
          saves ? 'Salt Harbor' : 'Salt Harbour',
        );
        expect(find.text(_refusedHeading), findsOneWidget);
      });
    }
  });

  testWidgets("a rematch message's door asks about the edits of the pane on "
      'screen, not of the pane that offered it', (tester) async {
    final router = await _linkedInApp(tester, _repo());
    String location() => router.routerDelegate.currentConfiguration.uri.path;
    final at = location();

    // Rematched from tr-A's pane, whose message then outlives it.
    await tester.tap(_trackRow('tr-A'));
    await tester.pumpAndSettle();
    final rematch = _byId(SemanticsIds.metadataRematch);
    await tester.ensureVisible(rematch);
    await tester.pumpAndSettle();
    final raised = _raised(tester);
    await tester.tap(rematch);
    await tester.pumpAndSettle();
    final open = raised.single.onAction!;
    await tester.tap(_trackRow('tr-B'));
    await tester.pumpAndSettle();
    await tester.enterText(
      _byId(SemanticsIds.metadataField('title')),
      'Half-typed rename',
    );
    await tester.pumpAndSettle();

    // Frames rather than settling: a door gone at once opens the entry,
    // still being identified, whose spinner never stops.
    Future<void> frames() async {
      for (var i = 0; i < 10; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }
    }

    open();
    await frames();
    expect(location(), at);
    expect(_byId(SemanticsIds.workbenchDiscardConfirm), findsOneWidget);
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(location(), at);
    expect(find.text('Half-typed rename'), findsOneWidget);

    open();
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.workbenchDiscardConfirm));
    await frames();
    expect(location(), WaxRoute.reviewEntry('re-FAKE0'));
  });

  testWidgets('clearing a mixed bulk field stages a wipe; untouched mixed '
      'fields stay out of the batch', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);

    await tester.longPress(_trackRow('tr-A'));
    await tester.pumpAndSettle();
    await tester.tap(_trackRow('tr-B'));
    await tester.pumpAndSettle();

    // The year disagrees across the pair, so it opens empty; typing
    // and clearing it back to empty is the one gesture that means
    // "wipe it on every track", and it must survive the value compare.
    await tester.enterText(
      _byId(SemanticsIds.workbenchBulkField('year')),
      '1999',
    );
    await tester.pumpAndSettle();
    await tester.enterText(_byId(SemanticsIds.workbenchBulkField('year')), '');
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.workbenchBulkSave));
    await tester.pumpAndSettle();

    final call = repo.bulkEditCalls.single;
    expect(call.itemPids, ['tr-A', 'tr-B']);
    // The wiped year rides the batch; the equally mixed but untouched
    // title does not.
    expect(call.fields, {'year': ''});
  });

  testWidgets('several songs are marked explicit, or their mark taken off, at '
      'once', (tester) async {
    final repo = _repo()
      ..metadataFields = const MetadataFields(
        kinds: [
          KindFields(
            kind: MediaType.music,
            fields: [
              EditableField(name: 'title', writeBack: true),
              EditableField(name: 'compilation', writeBack: true),
              EditableField(name: 'explicit', writeBack: true),
            ],
          ),
        ],
        entityTypes: [],
      );
    await _pump(tester, repo);

    await tester.longPress(_trackRow('tr-A'));
    await tester.pumpAndSettle();
    await tester.tap(_trackRow('tr-B'));
    await tester.pumpAndSettle();

    // Two menus that both read "Leave as is" are told apart by their names.
    expect(find.text('Compilation'), findsOneWidget);
    expect(find.text('Explicit'), findsOneWidget);

    final field = _byId(SemanticsIds.workbenchBulkField('explicit'));
    Future<void> choose(String to) async {
      await tester.ensureVisible(field);
      await tester.pumpAndSettle();
      expect(
        find.descendant(of: field, matching: find.text('Leave as is')),
        findsOneWidget,
      );
      await tester.tap(field);
      await tester.pumpAndSettle();
      await tester.tap(find.text(to).last);
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.workbenchBulkSave));
      await tester.pumpAndSettle();
    }

    await choose('Explicit');
    await choose('Not marked');
    expect(repo.bulkEditCalls.map((c) => c.fields), [
      {'explicit': 'explicit'},
      {'explicit': ''},
    ]);
  });

  testWidgets('a member saved in the pane refreshes the list beside it', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);

    await tester.tap(_trackRow('tr-A'));
    await tester.pumpAndSettle();

    // What the next fetch will say; without the pane's save
    // invalidating the members, nothing ever asks for it.
    repo.facetItems['album ${_album.substring(3)}'] = <ItemSummary>[
      testItem('tr-A', title: 'Fresh Name'),
      testItem('tr-B', title: 'Nightjar'),
    ];
    await tester.enterText(
      _byId(SemanticsIds.metadataField('title')),
      'Fresh Name',
    );
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.metadataSave));
    await tester.pumpAndSettle();

    expect(
      find.descendant(
        of: _byId(SemanticsIds.workbenchList),
        matching: _byId(SemanticsIds.workbenchRow('tr-A')),
      ),
      findsOneWidget,
    );
    expect(find.text('Salt Harbour'), findsNothing);
  });

  /// The rows the members list draws by title, for a refresh assertion.
  Finder listed(String title) => find.descendant(
    of: _byId(SemanticsIds.workbenchList),
    matching: find.text(title),
  );

  /// What the next members read answers, so a list that never asks
  /// again keeps the old titles.
  void freshMembers(FakeRepository repo) =>
      repo.facetItems['album ${_album.substring(3)}'] = <ItemSummary>[
        testItem('tr-A', title: 'Fresh Name'),
        testItem('tr-B', title: 'Nightjar'),
      ];

  testWidgets('a bulk save refreshes the members list', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);
    await tester.longPress(_trackRow('tr-A'));
    await tester.pumpAndSettle();
    await tester.tap(_trackRow('tr-B'));
    await tester.pumpAndSettle();

    freshMembers(repo);
    await tester.enterText(
      _byId(SemanticsIds.workbenchBulkField('artist')),
      'The Harbour Lights',
    );
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.workbenchBulkSave));
    await tester.pumpAndSettle();

    expect(listed('Fresh Name'), findsOneWidget);
    expect(listed('Salt Harbour'), findsNothing);
  });

  testWidgets('a rewrite refreshes the members list', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);
    freshMembers(repo);
    await rewriteAlbum(tester, 'Renamed Harbour');

    expect(listed('Fresh Name'), findsOneWidget);
    expect(listed('Salt Harbour'), findsNothing);
  });

  group('a release merged away', () {
    final merged = WaxRoute.metadata(_album);
    final survivor = WaxRoute.metadata(_regrouped);
    final survivorPage = WaxRoute.musicBucket(
      MusicDimension.albums,
      _regrouped,
    );

    testWidgets('once a page was opened over the workbench, is reached by '
        "neither back nor forward in a browser tab: each shows the survivor's "
        'workbench on its entry', (tester) async {
      final repo = _merging();
      final browser = FakeBrowser();
      final router = await _openInApp(tester, repo, browser: browser);
      final gate = repo.renameEntityGate = Completer<void>();
      await rewriteAlbum(tester, 'Renamed Harbour');
      unawaited(router.push<void>(WaxRoute.settings));
      await tester.pumpAndSettle();
      gate.complete();
      await tester.pumpAndSettle();
      final arrived = _arrivedWith(router);
      final (at, entries) = (browser.index, browser.entries.length);

      tester.element(find.byType(WaxScaffold).last).back();
      await tester.pumpAndSettle();
      expect(_top(router), survivor);
      expect(browser.index, at - 1);
      expect(browser.pushes, [survivor], reason: 'written over its entry');
      tester.element(find.byType(WaxScaffold).last).back();
      await tester.pumpAndSettle();
      expect(_top(router), WaxRoute.music);
      expect(browser.index, at - 2);
      browser.goForward();
      await tester.pumpAndSettle();
      expect(_top(router), survivor);
      expect(browser.index, at - 1);
      browser.goForward();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(_top(router), WaxRoute.settings);
      expect(browser.index, at);
      expect(browser.entries, hasLength(entries), reason: 'none minted');
      expect(arrived, isNot(contains(merged)));
      expect(_anyPageOf(_album), isFalse);
      expect(browser.pushes, isNot(contains(merged)));
    });

    testWidgets("gone to by its link as the app's first entry, gives way to "
        'the survivor when browser back reaches it', (tester) async {
      final repo = _merging();
      // The tab opens on the link, which its first entry is.
      tester.platformDispatcher.defaultRouteNameTestValue = merged;
      final browser = FakeBrowser();
      final router = await _linkedInApp(tester, repo, browser: browser);
      final gate = repo.renameEntityGate = Completer<void>();
      await rewriteAlbum(tester, 'Renamed Harbour');
      router.go(WaxRoute.music);
      await tester.pumpAndSettle();
      gate.complete();
      await tester.pumpAndSettle();
      expect(_top(router), WaxRoute.music, reason: 'where the visitor went');
      final arrived = _arrivedWith(router);

      browser.goBack();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(arrived, isNot(contains(merged)));
      expect(_anyPageOf(_album), isFalse);
      expect(_top(router), survivor);
      expect(browser.index, 0);
      expect(browser.location, survivor, reason: 'written over its entry');
    });

    for (final native in <bool>[false, true]) {
      final how = native ? 'natively' : 'in a browser tab';

      testWidgets('on a workbench gone to by its link, once a page was opened '
          'over it, is not shown again by back $how', (tester) async {
        final repo = _merging();
        final router = await _linkedInApp(tester, repo, native: native);
        final gate = repo.renameEntityGate = Completer<void>();
        await rewriteAlbum(tester, 'Renamed Harbour');
        final raised = _raised(tester);
        unawaited(router.push<void>(WaxRoute.settings));
        await tester.pumpAndSettle();
        gate.complete();
        await tester.pumpAndSettle();
        expect(
          _top(router),
          WaxRoute.settings,
          reason: 'where the visitor went',
        );
        expect(
          shellMessageText(raised.single),
          AppLocalizationsEn().metadataMergedReady,
        );
        final arrived = _arrivedWith(router);

        tester.element(find.byType(WaxScaffold).last).back();
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        expect(arrived, isNot(contains(merged)));
        expect(_anyPageOf(_album), isFalse);
        // What the release went on as takes its place.
        expect(_top(router), survivor);
        expect(
          tester.widget<ReleaseWorkbench>(find.byType(ReleaseWorkbench)).pid,
          _regrouped,
        );
      });

      testWidgets('with a second visit opened before the answer, swaps the '
          'visit the visitor is on, and no visit keeps it $how', (
        tester,
      ) async {
        final repo = _merging();
        final router = await _openInApp(
          tester,
          repo,
          from: _albumPage,
          browser: native ? null : FakeBrowser(),
        );
        final gate = repo.renameEntityGate = Completer<void>();
        await rewriteAlbum(tester, 'Renamed Harbour');
        final raised = _raised(tester);
        tester.element(find.byType(ReleaseWorkbench)).back();
        await tester.pumpAndSettle();
        expect(_top(router), _albumPage);
        // The album's overflow again.
        unawaited(router.push<void>(merged));
        await tester.pumpAndSettle();

        gate.complete();
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        expect(_top(router), survivor);
        expect(
          tester.widget<ReleaseWorkbench>(find.byType(ReleaseWorkbench)).pid,
          _regrouped,
        );
        expect(raised.map(shellMessageText), [
          'Merged into the existing release.',
        ]);
        expect(raised.single.onAction, isNull);
        expect(_anyPageOf(_album), isFalse);
        final arrived = _arrivedWith(router);
        tester.element(find.byType(ReleaseWorkbench)).back();
        await tester.pumpAndSettle();
        expect(arrived, isNot(contains(merged)));
        expect(arrived, isNot(contains(_albumPage)));
        expect(_anyPageOf(_album), isFalse);
      });

      testWidgets('with the visitor back on its album page as it lands, puts '
          "the survivor's album page in its place $how", (tester) async {
        final repo = _merging();
        final router = await _openInApp(
          tester,
          repo,
          from: _albumPage,
          browser: native ? null : FakeBrowser(),
        );
        final gate = repo.renameEntityGate = Completer<void>();
        await rewriteAlbum(tester, 'Renamed Harbour');
        final raised = _raised(tester);
        tester.element(find.byType(ReleaseWorkbench)).back();
        await tester.pumpAndSettle();
        expect(_top(router), _albumPage);

        gate.complete();
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        expect(
          _top(router),
          WaxRoute.musicBucket(MusicDimension.albums, _regrouped),
        );
        expect(_anyPageOf(_album), isFalse);
        expect(raised.map(shellMessageText), [
          'Merged into the existing release.',
        ]);
        expect(raised.single.onAction, isNull);
      });

      testWidgets("puts the survivor's album page under the survivor it was "
          'swapped for, which back reaches $how', (tester) async {
        final repo = _merging();
        final router = await _openInApp(
          tester,
          repo,
          from: _albumPage,
          browser: native ? null : FakeBrowser(),
        );
        await rewriteAlbum(tester, 'Renamed Harbour');
        expect(_top(router), survivor);
        final arrived = _arrivedWith(router);

        tester.element(find.byType(ReleaseWorkbench)).back();
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        expect(arrived, isNot(contains(_albumPage)));
        expect(_anyPageOf(_album), isFalse);
        expect(_top(router), survivorPage);
        expect(
          tester.widget<AlbumScreen>(find.byType(AlbumScreen)).pid,
          _regrouped,
        );
      });

      testWidgets('once a page was opened over the workbench, puts the '
          "survivor's workbench and album page under that page, which back "
          'reaches in turn $how', (tester) async {
        final repo = _merging();
        final router = await _openInApp(
          tester,
          repo,
          from: _albumPage,
          browser: native ? null : FakeBrowser(),
        );
        final gate = repo.renameEntityGate = Completer<void>();
        await rewriteAlbum(tester, 'Renamed Harbour');
        unawaited(router.push<void>(WaxRoute.settings));
        await tester.pumpAndSettle();
        gate.complete();
        await tester.pumpAndSettle();
        expect(_top(router), WaxRoute.settings);
        expect(_anyPageOf(_album), isFalse);
        final arrived = _arrivedWith(router);

        tester.element(find.byType(WaxScaffold).last).back();
        await tester.pumpAndSettle();
        expect(_top(router), survivor);
        expect(
          tester.widget<ReleaseWorkbench>(find.byType(ReleaseWorkbench)).pid,
          _regrouped,
        );
        tester.element(find.byType(ReleaseWorkbench)).back();
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        expect(_top(router), survivorPage);
        expect(
          tester.widget<AlbumScreen>(find.byType(AlbumScreen)).pid,
          _regrouped,
        );
        expect(arrived, isNot(contains(merged)));
        expect(arrived, isNot(contains(_albumPage)));
        expect(_anyPageOf(_album), isFalse);
      });
    }
  });

  // A write that keeps the release can still dissolve its group: a retitle
  // onto a title the artist already has moves the album into that group,
  // and the group it left is gone. The answer names the pair with no
  // survivor of the release's own, and the group's page goes the way a
  // merged record's does.
  group('a release group the write folded', () {
    const goneGroup = 'rg-01JZX5N8QW3F4V9T2B7KDGONEG';
    const keptGroup = 'rg-01JZX5N8QW3F4V9T2B7KDKEPTG';
    final gonePage = WaxRoute.musicBucket(
      MusicDimension.releaseGroups,
      goneGroup,
    );
    final keptPage = WaxRoute.musicBucket(
      MusicDimension.releaseGroups,
      keptGroup,
    );
    const folded = [FoldedEntity(pid: goneGroup, into: keptGroup)];

    /// Both groups listed, the release under each.
    FakeRepository grouped(FakeRepository repo) {
      for (final group in [goneGroup, keptGroup]) {
        repo.facetItems['release-group ${group.substring(3)}'] = [
          testItem('tr-A', title: 'Salt Harbour'),
        ];
      }
      return repo;
    }

    bool anyPageOfGone() => find
        .byWidgetPredicate(
          (widget) =>
              widget is MusicListingScreen && widget.segment == goneGroup,
          skipOffstage: false,
        )
        .evaluate()
        .isNotEmpty;

    /// Back from the workbench, opened over the group's page, reaches the
    /// group it became; in a tab, on the entry the group's page had, and
    /// forward and back again walk the two entries with it.
    Future<void> backReachesTheKeptGroup(
      WidgetTester tester,
      GoRouter router,
      FakeBrowser? browser,
      List<String> arrived, {
      required String release,
    }) async {
      expect(tester.takeException(), isNull);
      expect(_top(router), WaxRoute.metadata(release));
      tester.element(find.byType(ReleaseWorkbench)).back();
      await tester.pumpAndSettle();
      expect(_top(router), keptPage);
      expect(anyPageOfGone(), isFalse);
      if (browser != null) {
        expect(browser.location, keptPage, reason: 'written over its entry');
        browser.goForward();
        await tester.pumpAndSettle();
        expect(_top(router), WaxRoute.metadata(release));
        browser.goBack();
        await tester.pumpAndSettle();
        expect(_top(router), keptPage);
      }
      expect(arrived, isNot(contains(gonePage)));
      expect(anyPageOfGone(), isFalse);
    }

    for (final (native, merged) in <(bool, bool)>[
      (false, false),
      (true, false),
      (false, true),
    ]) {
      final how =
          '${merged ? 'merging the release' : 'keeping the release'}, '
          '${native ? 'natively' : 'in a browser tab'}';
      final release = merged ? _regrouped : _album;

      testWidgets('by a rewrite: back reaches the group it became, $how', (
        tester,
      ) async {
        final repo = grouped(merged ? _merging() : _repo())
          ..renameEntityResult = EntityRenameResult(
            entityPid: _album,
            outcome: merged
                ? EntityRenameOutcome.merged
                : EntityRenameOutcome.renamed,
            members: 2,
            credits: 0,
            mergedInto: merged ? _regrouped : null,
            movedAlbums: merged ? const [] : const [_album],
            folded: folded,
          );
        final browser = native ? null : FakeBrowser();
        final router = await _openInApp(
          tester,
          repo,
          from: gonePage,
          browser: browser,
        );
        await rewriteAlbum(tester, 'Renamed Harbour');
        // From the answer on: what the walk lands on.
        final arrived = _arrivedWith(router);

        await backReachesTheKeptGroup(
          tester,
          router,
          browser,
          arrived,
          release: release,
        );
      });

      testWidgets('by an mbid cleared: back reaches the group it became, '
          '$how', (tester) async {
        final repo = grouped(merged ? _merging() : _repo())
          ..entityEditResult = MetadataEditResult(
            applied: true,
            mergedInto: merged ? _regrouped : null,
            movedAlbums: merged ? const [] : const [_album],
            folded: folded,
          );
        repo.albums[_album] = const AlbumDetail(
          pid: _album,
          title: 'Long Exposure',
          mbid: 'b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d',
          itemCount: 2,
        );
        final browser = native ? null : FakeBrowser();
        final router = await _openInApp(
          tester,
          repo,
          from: gonePage,
          browser: browser,
        );
        await clearMbid(tester);
        await tester.pumpAndSettle();
        final arrived = _arrivedWith(router);

        expect(repo.entityEdits.single.edits, {'mbid': ''});
        await backReachesTheKeptGroup(
          tester,
          router,
          browser,
          arrived,
          release: release,
        );
      });
    }
  });

  // A sheet lies over the page the shell draws its bar on, so what it has
  // to say it says itself.
  group('what the album and bulk sheets say for themselves', () {
    final en = AppLocalizationsEn();
    const refusal = WaxDeckApiException(
      code: 'invalid-request',
      message: 'a barcode takes digits',
      statusCode: 400,
    );
    const unwritten = <WriteBackFailure>[
      WriteBackFailure(filePid: 'fl-1', path: 'a.flac', reason: 'denied'),
    ];
    Finder albumSheet() => _byId(SemanticsIds.albumEditor);
    Finder bulkSheet() => _byId(SemanticsIds.workbenchBulkPane);

    Future<FakeRepository> openAlbum(
      WidgetTester tester, {
      Size size = const Size(500, 900),
    }) async {
      final repo = _seeded(_repo());
      await _pump(tester, repo, size: size);
      if (size.width < 700) {
        await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
        await tester.pumpAndSettle();
      }
      return repo;
    }

    Future<void> type(WidgetTester tester, Finder field, String value) async {
      await tester.ensureVisible(field);
      await tester.pumpAndSettle();
      await tester.enterText(field, value);
      await tester.pumpAndSettle();
    }

    Future<void> press(WidgetTester tester, String id) async {
      await tester.ensureVisible(_byId(id));
      await tester.pumpAndSettle();
      await tester.tap(_byId(id));
      await tester.pump();
    }

    Future<void> saveLabel(WidgetTester tester, String value) async {
      await type(tester, _byId(SemanticsIds.metadataField('label')), value);
      await press(tester, SemanticsIds.metadataSave);
    }

    testWidgets('an album save refused is said in the sheet until the next '
        'try', (tester) async {
      final repo = await openAlbum(tester);
      final raised = _raised(tester);

      repo.metadataError = refusal;
      await saveLabel(tester, 'Harbour');
      await tester.pumpAndSettle();
      final said = explainRefusal(en, refusal);
      expectSaidIn(tester, albumSheet(), said);
      expect(raised, isEmpty);

      repo.metadataError = null;
      final gate = repo.editEntityGate = Completer<void>();
      await press(tester, SemanticsIds.metadataSave);
      expect(find.text(said), findsNothing);
      gate.complete();
      await tester.pumpAndSettle();
      expectSaidIn(tester, albumSheet(), 'Saved');
      expect(raised, isEmpty);
    });

    testWidgets('a refused lock is said in the sheet, and kept', (
      tester,
    ) async {
      final repo = await openAlbum(tester);
      final raised = _raised(tester);
      repo.metadataError = refusal;
      await press(tester, SemanticsIds.fieldLock('label'));
      await tester.pumpAndSettle();
      final said = explainError(en, refusal);
      expectSaidIn(tester, albumSheet(), said);
      expect(raised.map(shellMessageText), [said]);
      expect(raised.single.subject, 'lock-label:$_album');
    });

    testWidgets('a refused album save leaves Save in view under the line, on '
        'a phone', (tester) async {
      final repo = _seeded(_repo());
      await _openInApp(tester, repo, size: const Size(390, 844));
      await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
      await tester.pumpAndSettle();
      await type(tester, _byId(SemanticsIds.metadataField('label')), 'Harbour');
      // Scrolled until Save stands at the foot of the sheet, as a thumb
      // stops at it.
      final save = _byId(SemanticsIds.metadataSave);
      unawaited(Scrollable.ensureVisible(tester.element(save), alignment: 1));
      await tester.pumpAndSettle();
      final foot = tester.getRect(save).bottom;
      repo.metadataError = refusal;
      await tester.tap(save);
      await tester.pumpAndSettle();

      expectSaidIn(tester, albumSheet(), explainRefusal(en, refusal));
      expect(tester.getRect(save).bottom, lessThanOrEqualTo(foot + 1));
    });

    testWidgets('an album save refused once its sheet was dismissed is on '
        'the bell', (tester) async {
      final repo = await openAlbum(tester);
      final gate = repo.editEntityGate = Completer<void>();
      await saveLabel(tester, 'Harbour');

      await _dismissSheet(tester, SemanticsIds.albumEditor);
      repo.metadataError = refusal;
      gate.complete();
      await tester.pumpAndSettle();

      expect(reportedOnBell(_containerOf(tester)), [
        '${explainRefusal(en, refusal)}\nLong Exposure: Save',
      ]);
    });

    testWidgets('an album save refused beside its list is said by Save too', (
      tester,
    ) async {
      final repo = await openAlbum(tester, size: const Size(1200, 2000));
      final raised = _raised(tester);
      repo.metadataError = refusal;
      await saveLabel(tester, 'Harbour');
      await tester.pumpAndSettle();

      expectSaidIn(tester, albumSheet(), explainRefusal(en, refusal));
      expect(raised, isEmpty, reason: 'its field is in front of the person');
    });

    for (final wide in <bool>[false, true]) {
      testWidgets('files an album save could not write are said '
          '${wide ? 'on the bar' : 'in the sheet, and kept'}', (tester) async {
        final repo = await openAlbum(
          tester,
          size: wide ? const Size(1200, 2000) : const Size(500, 900),
        );
        repo.entityEditResult = const MetadataEditResult(
          applied: true,
          writeBackFailures: unwritten,
        );
        final raised = _raised(tester);
        await saveLabel(tester, 'Harbour');
        await tester.pumpAndSettle();

        if (!wide) {
          expectSaidIn(tester, albumSheet(), en.metadataWriteBackWarning);
        }
        expect(raised.map(shellMessageText), [en.metadataWriteBackWarning]);
      });
    }

    for (final (admin, unknown) in [
      (
        true,
        "MusicBrainz knows no release by this album's ID. Check the "
            'MusicBrainz release ID.',
      ),
      (
        false,
        "MusicBrainz knows no release by this album's ID. An administrator "
            'can correct it.',
      ),
    ]) {
      testWidgets('what filling the album in came to is said in the sheet to '
          '${admin ? 'an administrator' : 'its uploader'}', (tester) async {
        final repo = _uploaders();
        if (admin) repo.sessionState = _admin;
        await _pump(tester, repo, size: const Size(500, 900));
        await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
        await tester.pumpAndSettle();
        final raised = _raised(tester);

        Future<void> fill(AlbumFill answer) async {
          repo.albumFillResult = answer;
          await press(tester, SemanticsIds.albumFill);
          await tester.pumpAndSettle();
        }

        await fill(
          const AlbumFill(filled: [], unanswered: false, unknownRelease: true),
        );
        expectSaidIn(tester, albumSheet(), unknown);
        await fill(const AlbumFill(filled: [], unanswered: true));
        expectSaidIn(
          tester,
          albumSheet(),
          'MusicBrainz did not answer, so nothing was filled in. Try again '
          'later.',
        );
        expect(raised, hasLength(2));

        await fill(const AlbumFill(filled: [], unanswered: false));
        expectSaidIn(tester, albumSheet(), 'MusicBrainz had nothing to add');
        await fill(const AlbumFill(filled: ['label'], unanswered: false));
        expectSaidIn(tester, albumSheet(), 'Filled in: Label');
        expect(raised, hasLength(2), reason: 'good news stays in the sheet');

        await fill(
          const AlbumFill(
            filled: ['label'],
            unanswered: false,
            writeBackFailures: unwritten,
          ),
        );
        expectSaidIn(tester, albumSheet(), en.metadataWriteBackWarning);
        expect(raised, hasLength(3));

        // Asked for apart, the tracks' genres and people can be missing alone.
        const missed =
            "MusicBrainz did not answer for the tracks' genres and credits. "
            'Try again later.';
        await fill(
          const AlbumFill(
            filled: ['label'],
            unanswered: false,
            creditsUnanswered: true,
          ),
        );
        expectSaidIn(tester, albumSheet(), 'Filled in: Label\n$missed');
        await fill(
          const AlbumFill(
            filled: [],
            unanswered: false,
            creditsUnanswered: true,
          ),
        );
        expectSaidIn(tester, albumSheet(), missed);
        expect(raised.skip(3).map(shellMessageText), [missed, missed]);
      });
    }

    testWidgets('a fill that lands once its workbench was left says what it '
        'filled where the visitor is', (tester) async {
      final repo = _uploaders();
      await _pump(tester, repo, pushed: true);
      final router = GoRouter.of(tester.element(find.byType(ReleaseWorkbench)));
      final album = _watchedAlbum(tester);
      final gate = repo.albumFillGate = Completer<void>();
      repo.albumFillValues = const {'label': 'Harbour'};
      await press(tester, SemanticsIds.albumFill);
      final raised = _raised(tester);

      router.pop();
      await tester.pumpAndSettle();
      gate.complete();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(raised.map(shellMessageText), ['Filled in: Label']);
      expect(album()?.label, 'Harbour');
    });

    testWidgets("the release's cover is said in the sheet, and where the "
        'visitor is once the workbench was left', (tester) async {
      FakeRepository repo() => _repo()
        ..albums[_album] = const AlbumDetail(
          pid: _album,
          title: 'Long Exposure',
          mbid: 'cc197bad-dc9c-440d-a5b5-d52ba2e14234',
          itemCount: 2,
        );
      const found = "The release's cover is in place";
      await _pump(tester, repo(), size: const Size(500, 900));
      await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
      await tester.pumpAndSettle();
      await press(tester, SemanticsIds.artReleaseCover);
      await tester.pumpAndSettle();
      expectSaidIn(tester, albumSheet(), found);

      await tester.pumpWidget(const SizedBox());
      final slow = repo()..artworkRefreshGate = Completer<void>();
      await _pump(tester, slow, pushed: true);
      final router = GoRouter.of(tester.element(find.byType(ReleaseWorkbench)));
      await press(tester, SemanticsIds.artReleaseCover);
      final raised = _raised(tester);
      router.pop();
      await tester.pumpAndSettle();
      slow.artworkRefreshGate!.complete();
      await tester.pumpAndSettle();
      expect(tester.takeException(), isNull);
      expect(raised.map(shellMessageText), [found]);
    });

    testWidgets('a rewrite refused or landed is said in the sheet', (
      tester,
    ) async {
      final repo = await openAlbum(tester);
      final raised = _raised(tester);
      repo.metadataError = refusal;
      await rewriteAlbum(tester, 'Renamed Harbour');
      expectSaidIn(tester, albumSheet(), explainRefusal(en, refusal));
      expect(raised, isEmpty);

      repo
        ..metadataError = null
        ..renameEntityResult = const EntityRenameResult(
          entityPid: _album,
          outcome: EntityRenameOutcome.renamed,
          members: 2,
          credits: 0,
          writeBackFailures: unwritten,
        );
      await press(tester, SemanticsIds.albumRewriteApply);
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.albumRewriteConfirm));
      await tester.pumpAndSettle();

      expect(find.text(explainRefusal(en, refusal)), findsNothing);
      expectSaidIn(
        tester,
        albumSheet(),
        'Rewrote 2 tracks\n${en.metadataWriteBackWarning}',
      );
      // Still owed once the sheet has closed.
      expect(raised.map(shellMessageText), [en.metadataWriteBackWarning]);
    });

    /// [words] on the shell's bar with [action], once the sheet over it is
    /// closed: it waited there. The bell has a row of it where it is [kept].
    Future<void> expectWaitingOnBar(
      WidgetTester tester, {
      required String inside,
      required String words,
      required String action,
      bool kept = false,
    }) async {
      final rows = kept ? ['$words\nLong Exposure'] : isEmpty;
      expect(reportedOnBell(_containerOf(tester)), rows);
      // Longer than a covered bar with nothing to offer is kept.
      await tester.pump(const Duration(seconds: 6));
      await _dismissSheet(tester, inside);

      final bar = find.byType(WaxMessageBar);
      expect(
        find.descendant(of: bar, matching: find.text(words)),
        findsOneWidget,
      );
      expect(
        find.descendant(of: bar, matching: find.text(action)),
        findsOneWidget,
      );
      expect(reportedOnBell(_containerOf(tester)), rows);
    }

    for (final writeBack in [false, true]) {
      testWidgets(
        'what an album save leaves owed${writeBack ? ' after a write' : ''} '
        'is said in the sheet, its offer waiting on the bar',
        (tester) async {
          final repo = _seeded(_repo())
            ..entityEditResult = const MetadataEditResult(
              applied: true,
              stripsOwed: 2,
            );
          await _openInApp(tester, repo, size: const Size(500, 900));
          await tester.tap(_byId(SemanticsIds.workbenchAlbumRow));
          await tester.pumpAndSettle();
          if (writeBack) {
            await press(tester, SemanticsIds.metadataWriteback);
            await tester.pumpAndSettle();
          }
          await saveLabel(tester, 'Harbour');
          await tester.pumpAndSettle();

          final owed = writeBack
              ? en.musicEntityStripsOwedHealth(2, en.healthWriteUnsynced)
              : en.musicEntityStripsOwedCount(2);
          expectSaidIn(tester, albumSheet(), owed);
          final line = tester.widget<SheetNote>(
            find.widgetWithText(SheetNote, owed),
          );
          await expectWaitingOnBar(
            tester,
            inside: SemanticsIds.albumEditor,
            words: owed,
            action: writeBack ? en.commonOpen : en.musicEntityStripsOwedWrite,
            kept: true,
          );
          // The save landed: this is what is left to do, not a failure.
          expect(line.failed, isFalse);
        },
      );
    }

    testWidgets('a bulk save that moves its tracks is said in the sheet, its '
        'door waiting on the bar', (tester) async {
      final repo = _seeded(_repo())..bulkEditRegroupsTo = _regrouped;
      await _openInApp(tester, repo, size: const Size(500, 900));
      await tester.longPress(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      await tester.tap(_byId(SemanticsIds.workbenchBulkEdit));
      await tester.pumpAndSettle();
      await type(
        tester,
        _byId(SemanticsIds.workbenchBulkField('album')),
        'Renamed Harbour',
      );
      await tester.tap(_byId(SemanticsIds.workbenchBulkSave));
      await tester.pumpAndSettle();

      final said = '${en.metadataBulkEdited(1)}\n${en.metadataBulkRegrouped}';
      expectSaidIn(tester, bulkSheet(), said);
      await expectWaitingOnBar(
        tester,
        inside: SemanticsIds.workbenchBulkPane,
        words: said,
        action: en.metadataBulkOpenNewAlbum,
      );
    });

    /// The two tracks checked and, at [size]'s narrow end, the bulk sheet
    /// opened over them.
    Future<FakeRepository> openBulk(
      WidgetTester tester, {
      Size size = const Size(500, 900),
    }) async {
      final repo = _seeded(_repo());
      await _pump(tester, repo, size: size);
      await tester.longPress(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      if (size.width < 700) {
        await tester.tap(_byId(SemanticsIds.workbenchBulkEdit));
      } else {
        await tester.tap(_trackRow('tr-B'));
      }
      await tester.pumpAndSettle();
      return repo;
    }

    Future<void> saveArtist(WidgetTester tester) async {
      await type(
        tester,
        _byId(SemanticsIds.workbenchBulkField('artist')),
        'The Harbour Lights',
      );
      await tester.tap(_byId(SemanticsIds.workbenchBulkSave));
      await tester.pump();
    }

    testWidgets('a bulk save refused is said in the sheet until the next try, '
        'and so is what it came to', (tester) async {
      final repo = await openBulk(tester);
      final raised = _raised(tester);
      repo.metadataError = refusal;
      await saveArtist(tester);
      await tester.pumpAndSettle();
      final said = explainRefusal(en, refusal);
      expectSaidIn(tester, bulkSheet(), said);
      expect(raised, isEmpty);

      repo.metadataError = null;
      final gate = repo.bulkEditGate = Completer<void>();
      await tester.tap(_byId(SemanticsIds.workbenchBulkSave));
      await tester.pump();
      expect(find.text(said), findsNothing);
      gate.complete();
      await tester.pumpAndSettle();

      expectSaidIn(tester, bulkSheet(), en.metadataBulkEdited(1));
      expect(raised, isEmpty);
    });

    testWidgets('files a bulk save could not write are the banner\'s while '
        'the sheet is up', (tester) async {
      final repo = await openBulk(tester);
      repo.bulkWriteBackFailures = unwritten;
      await press(tester, SemanticsIds.metadataWriteback);
      await tester.pumpAndSettle();
      await saveArtist(tester);
      await tester.pumpAndSettle();

      expect(find.text(en.metadataWriteBackWarning), findsOneWidget);
      expectSaidIn(tester, bulkSheet(), en.metadataBulkEdited(1));
    });

    testWidgets('a bulk save that lands once its sheet was dismissed says '
        'which files kept their old tags', (tester) async {
      final repo = await openBulk(tester);
      repo.bulkWriteBackFailures = unwritten;
      await press(tester, SemanticsIds.metadataWriteback);
      await tester.pumpAndSettle();
      final gate = repo.bulkEditGate = Completer<void>();
      await saveArtist(tester);

      await _dismissSheet(tester, SemanticsIds.workbenchBulkPane);
      gate.complete();
      await tester.pumpAndSettle();

      expect(reportedOnBell(_containerOf(tester)), [
        '${en.metadataWriteBackWarning}\nSalt Harbour: Artist\na.flac: denied',
        en.metadataBulkEdited(1),
      ]);
    });

    testWidgets('a bulk save that lands once its form has gone says which '
        'files kept their old tags', (tester) async {
      final repo = await openBulk(tester, size: const Size(1200, 2000));
      repo.bulkWriteBackFailures = unwritten;
      await press(tester, SemanticsIds.metadataWriteback);
      await tester.pumpAndSettle();
      final gate = repo.bulkEditGate = Completer<void>();
      final raised = _raised(tester);
      await saveArtist(tester);

      // The save bar spins until the gate opens, so nothing settles.
      await tester.ensureVisible(_byId(SemanticsIds.workbenchSelectToggle));
      await tester.pump(const Duration(milliseconds: 500));
      await tester.tap(_byId(SemanticsIds.workbenchSelectToggle));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 500));
      // What is typed was sent, so nothing is asked.
      expect(_byId(SemanticsIds.workbenchDiscardConfirm), findsNothing);
      expect(_byId(SemanticsIds.workbenchBulkPane), findsNothing);
      gate.complete();
      await tester.pumpAndSettle();

      expect(raised.map(shellMessageText), [
        en.metadataBulkEdited(2),
        en.metadataWriteBackWarning,
      ]);
    });

    // The tracks leave the release, and the form over them goes with them.
    testWidgets('a bulk save that moves its tracks beside the list says which '
        'files kept their old tags', (tester) async {
      final repo = await openBulk(tester, size: const Size(1200, 2000));
      repo
        ..bulkWriteBackFailures = unwritten
        ..bulkEditRegroupsTo = _regrouped;
      await press(tester, SemanticsIds.metadataWriteback);
      await tester.pumpAndSettle();
      final raised = _raised(tester);
      await type(
        tester,
        _byId(SemanticsIds.workbenchBulkField('album')),
        'Renamed Harbour',
      );
      await tester.tap(_byId(SemanticsIds.workbenchBulkSave));
      await tester.pumpAndSettle();

      expect(raised, hasLength(2));
      expect(shellMessageText(raised.last), en.metadataWriteBackWarning);
    });
  });

  group('genres', () {
    final en = AppLocalizationsEn();
    Finder chip(String name) => _byId(SemanticsIds.metadataGenreRemove(name));
    Finder option(String name) => _byId(SemanticsIds.metadataGenreOption(name));

    /// Two tracks of Rock, the second also Dub.
    FakeRepository genred(FakeRepository repo) {
      repo.itemFieldsByPid['tr-A'] = {'title': 'Salt Harbour', 'genre': 'Rock'};
      repo.itemFieldsByPid['tr-B'] = {
        'title': 'Nightjar',
        'genre': 'Rock; Dub',
      };
      repo.metadataFields = const MetadataFields(
        kinds: [
          KindFields(
            kind: MediaType.music,
            fields: [
              EditableField(name: 'artist', writeBack: true),
              EditableField(name: 'genre', writeBack: true),
            ],
          ),
        ],
        entityTypes: [],
        reservedTagKeys: [],
      );
      return repo..countAlbumGenres(_album);
    }

    Future<void> press(WidgetTester tester, String id) async {
      await tester.ensureVisible(_byId(id));
      await tester.pumpAndSettle();
      await tester.tap(_byId(id));
      await tester.pumpAndSettle();
    }

    /// Types [name] into the open picker and takes it as typed.
    Future<void> add(WidgetTester tester, String name) async {
      await press(tester, SemanticsIds.metadataGenreAdd);
      await tester.enterText(
        _byId(SemanticsIds.metadataGenrePickerSearch),
        name,
      );
      await tester.pumpAndSettle();
      await press(tester, SemanticsIds.metadataGenrePickerCustom);
      await press(tester, SemanticsIds.metadataGenrePickerApply);
    }

    Future<FakeRepository> openBulk(
      WidgetTester tester, [
      FakeRepository? on,
    ]) async {
      final repo = genred(on ?? _repo());
      await _pump(tester, repo);
      await tester.longPress(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      await tester.tap(_trackRow('tr-B'));
      await tester.pumpAndSettle();
      return repo;
    }

    bool offersSave(WidgetTester tester, String id) =>
        tester
            .widget<WaxButton>(
              find.ancestor(of: _byId(id), matching: find.byType(WaxButton)),
            )
            .onPressed !=
        null;

    testWidgets('album genres show partial counts and preview the save', (
      tester,
    ) async {
      final repo = genred(_repo());
      await _pump(tester, repo);

      expect(find.text('Rock'), findsOneWidget);
      expect(find.text('Dub · 1 of 2'), findsOneWidget);
      expect(offersSave(tester, SemanticsIds.albumGenresApply), isFalse);

      await add(tester, 'Ska');
      expect(find.text('Ska'), findsOneWidget);
      expect(find.text('Adds Ska to 2 tracks'), findsOneWidget);
      await press(tester, SemanticsIds.metadataGenreRemove('Dub'));
      expect(chip('Dub'), findsNothing);
      expect(find.text('Takes Dub off 1 track'), findsOneWidget);
      await press(tester, SemanticsIds.metadataGenreRemove('Rock'));
      expect(find.text('Takes Rock off 2 tracks'), findsOneWidget);
      await press(tester, SemanticsIds.metadataGenreUndo('Rock'));
      expect(chip('Rock'), findsOneWidget);

      await press(tester, SemanticsIds.albumGenresWriteBack);
      await press(tester, SemanticsIds.albumGenresApply);
      final call = repo.albumGenresCalls.single;
      expect(call.pid, _album);
      expect(call.add, ['Ska']);
      expect(call.remove, ['Dub']);
      expect((call.writeBack, call.lock, call.force), (true, true, true));
      expect(repo.itemFieldsByPid['tr-A']!['genre'], 'Rock; Ska');
      expect(shellMessageText(raisedMessage(tester)), 'Updated 2 tracks');

      // Saved, and read back: each on both, with nothing left to save.
      expect(find.text('Ska'), findsOneWidget);
      expect(find.textContaining('Adds'), findsNothing);
      expect(offersSave(tester, SemanticsIds.albumGenresApply), isFalse);
    });

    testWidgets('Done on an untouched mixed genre stages nothing', (
      tester,
    ) async {
      final repo = await openBulk(tester);
      expect(find.text('Dub · 1 of 2'), findsOneWidget);
      // The counts say it.
      expect(find.text('Mixed'), findsNothing);

      await press(tester, SemanticsIds.metadataGenreAdd);
      expect(
        find.descendant(of: option('Dub'), matching: find.text('Dub · 1 of 2')),
        findsOneWidget,
      );
      expect(
        find.descendant(of: option('Dub'), matching: find.byType(WaxIcon)),
        findsNothing,
      );
      expect(
        find.descendant(of: option('Rock'), matching: find.byType(WaxIcon)),
        findsOneWidget,
      );
      await press(tester, SemanticsIds.metadataGenrePickerApply);

      expect(chip('Dub'), findsOneWidget);
      expect(offersSave(tester, SemanticsIds.workbenchBulkSave), isFalse);
      expect(repo.bulkEditCalls, isEmpty);
    });

    testWidgets('a bulk save is drawn until the tracks are read again', (
      tester,
    ) async {
      final repo = _HeldMetadata();
      await openBulk(tester, _seeded(repo));
      await press(tester, SemanticsIds.metadataGenreRemove('Dub'));

      final read = repo.held = Completer<void>();
      await press(tester, SemanticsIds.workbenchBulkSave);
      expect(repo.bulkEditCalls, hasLength(1));
      expect(chip('Dub'), findsNothing);
      expect(find.text('Dub · 1 of 2'), findsNothing);
      expect(find.textContaining('Takes Dub'), findsNothing);
      read.complete();
      await tester.pumpAndSettle();
      expect(find.text('Dub · 1 of 2'), findsNothing);
      expect(chip('Rock'), findsOneWidget);
    });

    testWidgets('the bulk form waits for the vocabulary, by which two names '
        'can be one genre', (tester) async {
      final repo = _HeldTree()
        ..genreTree = const [
          GenreNode(name: 'Hip Hop', aliases: ['Rap']),
        ];
      genred(_seeded(repo));
      await _pump(tester, repo);
      // The form is a skeleton meanwhile, which never settles, though its
      // tracks are read.
      await tester.longPress(_trackRow('tr-A'));
      await tester.pump(const Duration(seconds: 1));
      await tester.tap(_trackRow('tr-B'));
      await tester.pump(const Duration(seconds: 1));
      await tester.pump(const Duration(seconds: 1));
      expect(_byId(SemanticsIds.workbenchBulkPane), findsOneWidget);
      expect(chip('Rock'), findsNothing);

      repo.tree.completeError(
        const WaxDeckApiException(code: 'internal', message: 'No vocabulary'),
      );
      await tester.pumpAndSettle();
      expect(chip('Rock'), findsNothing);
      expect(find.text(en.metadataLoadError), findsOneWidget);

      repo.tree = Completer<void>()..complete();
      await tester.tap(find.text('Try again'));
      await tester.pumpAndSettle();
      expect(chip('Rock'), findsOneWidget);
    });

    testWidgets("a bulk save says nothing of a genre a track's file still "
        'lacks', (tester) async {
      final repo = await openBulk(tester);
      repo.bulkWriteBackFailures = const [
        WriteBackFailure(filePid: 'fl-1', path: 'a.flac', reason: 'denied'),
        WriteBackFailure(filePid: 'fl-2', path: 'b.flac', reason: 'denied'),
      ];
      await press(tester, SemanticsIds.metadataWriteback);
      await add(tester, 'Ska');
      await press(tester, SemanticsIds.workbenchBulkSave);
      Iterable<String> owed() =>
          reportedOnBell(_containerOf(tester))
              .where((words) => words.contains('Genre'));
      expect(owed().single, contains('Salt Harbour: Genre'));
      expect(owed().single, contains('Nightjar: Genre'));

      // The files take tags again. Both tracks get the artist, and only the
      // second one's genres change.
      repo.bulkWriteBackFailures = const [];
      await tester.enterText(
        _byId(SemanticsIds.workbenchBulkField('artist')),
        'Somebody',
      );
      await tester.pumpAndSettle();
      await press(tester, SemanticsIds.metadataGenreRemove('Dub'));
      await tester.tap(_byId(SemanticsIds.workbenchBulkLockedPolicy));
      await tester.pumpAndSettle();
      await tester.tap(find.text(en.metadataBulkLockedForce).last);
      await tester.pumpAndSettle();
      await press(tester, SemanticsIds.workbenchBulkSave);
      expect(repo.bulkEditCalls, hasLength(2));
      expect(owed().single, contains('Salt Harbour: Genre'));
      expect(owed().single, isNot(contains('Nightjar')));
    });

    testWidgets('a bulk genre change leaves each track its others', (
      tester,
    ) async {
      final repo = await openBulk(tester);
      await add(tester, 'Ska');
      expect(find.text('Adds Ska to 2 tracks'), findsOneWidget);
      await press(tester, SemanticsIds.workbenchBulkSave);

      final call = repo.bulkEditCalls.single;
      expect(call.fields, isNull);
      expect(call.genres!.add, ['Ska']);
      expect(call.genres!.remove, isEmpty);
      expect(repo.itemFieldsByPid['tr-A']!['genre'], 'Rock; Ska');
      expect(repo.itemFieldsByPid['tr-B']!['genre'], 'Rock; Dub; Ska');
      expect(chip('Ska'), findsOneWidget);
      expect(find.text('Dub · 1 of 2'), findsOneWidget);
      expect(offersSave(tester, SemanticsIds.workbenchBulkSave), isFalse);
    });

    testWidgets("an uploader edits an album's genres", (tester) async {
      final repo = _uploaders();
      genred(repo);
      await _pump(tester, repo);

      // They have no vocabulary to read: what the album holds is offered.
      await press(tester, SemanticsIds.metadataGenreAdd);
      await press(tester, SemanticsIds.metadataGenreOption('Dub'));
      await press(tester, SemanticsIds.metadataGenrePickerApply);
      expect(find.text('Adds Dub to 1 track'), findsOneWidget);
      await press(tester, SemanticsIds.albumGenresApply);

      expect(repo.albumGenresCalls.single.add, ['Dub']);
      expect(repo.albumGenresCalls.single.remove, isEmpty);
      expect(find.text('Dub'), findsOneWidget);
    });

    testWidgets('a save is drawn until the album is read again', (
      tester,
    ) async {
      final repo = genred(_repo());
      await _pump(tester, repo);
      await press(tester, SemanticsIds.metadataGenreRemove('Dub'));

      final read = repo.getAlbumGate = Completer<void>();
      await press(tester, SemanticsIds.albumGenresApply);
      expect(repo.albumGenresCalls, hasLength(1));
      expect(chip('Dub'), findsNothing);
      expect(find.textContaining('Takes Dub'), findsNothing);
      read.complete();
      await tester.pumpAndSettle();
      expect(chip('Dub'), findsNothing);
      expect(chip('Rock'), findsOneWidget);
    });

    testWidgets('a change staged is kept and counted again as the album is '
        'read again', (tester) async {
      final repo = genred(_repo());
      await _pump(tester, repo);
      await add(tester, 'Ska');

      // Another track joined, with none of it.
      final tracks = repo.facetItems['album ${_album.substring(3)}']!;
      repo.facetItems['album ${_album.substring(3)}'] = [
        ...tracks,
        testItem('tr-C', title: 'Third'),
      ];
      repo.countAlbumGenres(_album);
      _containerOf(tester).invalidate(albumDetailProvider(_album));
      await tester.pumpAndSettle();
      expect(find.text('Rock · 2 of 3'), findsOneWidget);
      expect(find.text('Adds Ska to 3 tracks'), findsOneWidget);
    });

    testWidgets('a refused save of the genres is said by its button and on '
        'the bell, until one works', (tester) async {
      final repo = genred(_repo());
      await _pump(tester, repo);
      await add(tester, 'Ska');
      const refusal = WaxDeckApiException(
        code: 'unavailable',
        message: 'the server is restarting',
      );
      repo.metadataError = refusal;
      await press(tester, SemanticsIds.albumGenresApply);

      final said = explainError(en, refusal);
      expectSaidIn(tester, _byId(SemanticsIds.albumGenres), said);
      expect(reportedOnBell(_containerOf(tester)), [
        '$said\nLong Exposure: Genres',
      ]);
      expect(find.text('Adds Ska to 2 tracks'), findsOneWidget);

      repo.metadataError = null;
      await press(tester, SemanticsIds.albumGenresApply);
      expect(find.text(said), findsNothing);
      expect(reportedOnBell(_containerOf(tester)), isEmpty);
    });

    testWidgets('files a save of the genres could not write are named by '
        'track, in the sheet too', (tester) async {
      final repo = genred(_repo());
      repo.bulkWriteBackFailures = const [
        WriteBackFailure(filePid: 'fl-1', path: 'b.flac', reason: 'denied'),
      ];
      await _pump(tester, repo, size: const Size(500, 900));
      await press(tester, SemanticsIds.workbenchAlbumRow);
      await press(tester, SemanticsIds.metadataGenreRemove('Dub'));
      await press(tester, SemanticsIds.albumGenresWriteBack);
      await press(tester, SemanticsIds.albumGenresApply);

      expectSaidIn(
        tester,
        _byId(SemanticsIds.albumGenres),
        'Updated 1 track\n${en.metadataWriteBackWarning}',
      );
      final kept = reportedOnBell(_containerOf(tester)).single;
      expect(kept, contains('Nightjar: Genre'));
      expect(kept, contains('b.flac'));
    });

    testWidgets('a save that changes no track says so', (tester) async {
      final repo = genred(_repo());
      await _pump(tester, repo);
      await add(tester, 'Ska');
      // Put on them elsewhere since.
      for (final pid in ['tr-A', 'tr-B']) {
        repo.itemFieldsByPid[pid]!['genre'] = 'Rock; Ska';
      }
      await press(tester, SemanticsIds.albumGenresApply);
      expect(
        shellMessageText(raisedMessage(tester)),
        'Every track already had it that way',
      );
    });

    testWidgets('leaving with a genre staged asks first', (tester) async {
      final repo = genred(_repo());
      await _pump(tester, repo);
      await press(tester, SemanticsIds.metadataGenreRemove('Dub'));
      await tester.tap(_trackRow('tr-A'));
      await tester.pumpAndSettle();
      expect(_byId(SemanticsIds.workbenchDiscardConfirm), findsOneWidget);
    });
  });
}
