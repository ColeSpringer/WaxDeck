import 'dart:async';
import 'dart:typed_data';

import 'package:flutter/gestures.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/artwork/artwork_precache.dart';
import 'package:waxdeck/src/books/book_bucket_screen.dart';
import 'package:waxdeck/src/books/book_dimension.dart';
import 'package:waxdeck/src/books/books_screen.dart';
import 'package:waxdeck/src/home/home_shelves.dart';
import 'package:waxdeck/src/home/pinned_controller.dart';
import 'package:waxdeck/src/library/list_order.dart';
import 'package:waxdeck/src/music/artist_screen.dart';
import 'package:waxdeck/src/music/index_screen.dart';
import 'package:waxdeck/src/music/listing_screen.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/music/music_hub_screen.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_drag.dart';
import 'package:waxdeck/src/settings/prefs_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/sync/catalog_reads.dart';
import 'package:waxdeck/src/uploads/file_picker_port.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'android_text_scale.dart';
import 'app_host.dart';
import 'bundled_type.dart';
import 'fakes.dart';
import 'routed_host.dart';

FacetBucket _artist(String name, {int count = 3, String? letter}) =>
    FacetBucket(
      key: '01JZX$name',
      label: name,
      count: count,
      entityPid: 'ar-01JZX$name',
      artUrl: '/api/v1/items/ar-01JZX$name/art?v=c0ffee',
      letter: letter,
    );

FacetBucket _album(String name, {int count = 9}) => FacetBucket(
  key: '01JZX$name',
  label: name,
  count: count,
  entityPid: 'al-01JZX$name',
  artUrl: '/api/v1/items/al-01JZX$name/art?v=c0ffee',
);

ItemSummary _track(
  String title, {
  String artist = 'Nightjar',
  String? artUrl,
}) => ItemSummary(
  pid: 'tr-$title',
  mediaType: MediaType.music,
  title: title,
  artist: artist,
  durationMs: 245000,
  artUrl: artUrl,
);

/// A picker whose folder is one album of two files.
class _FolderPicker implements FilePickerPort {
  static PickedAudioFile _file(String name) {
    final bytes = Uint8List.fromList(List<int>.filled(8, 7));
    return PickedAudioFile(
      name: name,
      relativeDir: 'Album',
      size: bytes.length,
      openRead: ([int? start, int? end]) => Stream.value(
        Uint8List.sublistView(bytes, start ?? 0, end ?? bytes.length),
      ),
    );
  }

  @override
  bool get canPickFolders => true;

  @override
  Future<List<PickedAudioFile>> pickAudioFiles({
    String audioLabel = '',
    String anyLabel = '',
    UploadFormatSets formats = const UploadFormatSets(),
  }) async => [_file('01.flac')];

  @override
  Future<FolderPick> pickAudioFolder({
    UploadFormatSets formats = const UploadFormatSets(),
  }) async => FolderPick(files: [_file('01.flac'), _file('02.flac')]);

  @override
  Future<PickedAudioFile?> pickFile({
    required Set<String> extensions,
    required String label,
    String anyLabel = '',
  }) async => null;
}

const _uploader = SessionState(
  authenticated: true,
  user: WaxDeckUser(
    id: 'us-01JZX5N8QW3F4V9T2B7KDUPLOAD',
    username: 'uploader',
    roles: <String>['member'],
    uploadEnabled: true,
  ),
);

/// Picks the album folder from the add sheet and confirms, answering that
/// the dialog never asked what the files are.
Future<void> _uploadFolderFromSheet(WidgetTester tester) async {
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.addUploadFolder));
  await tester.pumpAndSettle();
  expect(
    find.bySemanticsIdentifier(SemanticsIds.uploadMediaType),
    findsNothing,
    reason: 'the hub said what the files are',
  );
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.uploadMediaConfirm));
  await tester.pumpAndSettle();
}

/// Overridden rather than reached through the real controller, which
/// waits on a session a widget test's container has nobody signed in to.
class _StubPrefs extends PrefsController {
  _StubPrefs(this._prefs);

  final Prefs _prefs;

  @override
  Future<Prefs> build() async => _prefs;
}

Future<ProviderContainer> _pump(
  WidgetTester tester,
  Widget screen,
  FakeRepository repository, {
  Size size = const Size(900, 1200),
  Prefs? prefs,
  FakeArtworkStore? artwork,
  FilePickerPort? picker,
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return pumpApp(
    tester,
    screen,
    container: appContainer(
      repo: repository,
      artwork: artwork,
      extra: [
        if (prefs != null)
          prefsControllerProvider.overrideWith(() => _StubPrefs(prefs)),
        if (picker != null) filePickerProvider.overrideWithValue(picker),
      ],
    ),
  );
}

/// An account signed in on this server, for what the account keeps.
FakeRepository _signedIn({Map<String, String>? listOrders}) => FakeRepository()
  ..sessionState = const SessionState(
    authenticated: true,
    user: WaxDeckUser(id: 'us-1', username: 'alice', roles: <String>[]),
  )
  ..prefs = Prefs(listOrders: listOrders);

/// Puts [list] in [order] through its own control.
Future<void> _choose(WidgetTester tester, String list, String order) async {
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.listSort(list)));
  await tester.pumpAndSettle();
  await tester.tap(
    find.bySemanticsIdentifier(SemanticsIds.listSortOption(order)),
  );
  await tester.pumpAndSettle();
}

/// Each row's title and the line under it, as drawn.
List<(String, String?)> _rows(WidgetTester tester) => [
  for (final row in tester.widgetList<MediaListRow>(find.byType(MediaListRow)))
    (row.data.title, row.data.subtitle),
];

void main() {
  testWidgets('the artists index asks for the A-to-Z order and rails it', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[
        _artist('Zebra', count: 9),
        _artist('abba', count: 2),
        _artist('Mogwai', count: 5),
      ];
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
    );

    // Artists lead with an alphabet: the rail is only honest over one, so
    // the order it is drawn beside has to be the one the server sorted.
    expect(repository.facetSorts, contains(FacetSort.label));
    expect(find.byType(FastScrollRail), findsOneWidget);

    // Case folded, which byte order gets wrong: "abba" leads, not "Mogwai".
    final rows = tester.widgetList<MediaListRow>(find.byType(MediaListRow));
    expect(rows.map((row) => row.data.title).toList(), <String>[
      'abba',
      'Mogwai',
      'Zebra',
    ]);
  });

  testWidgets('the control stays at the end of its row as the order changes', (
    tester,
  ) async {
    final repository = _signedIn()
      ..facets['artist'] = <FacetBucket>[_artist('Mogwai'), _artist('Zebra')];
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
      size: const Size(700, 900),
    );
    final control = find.byType(ListOrderChoice);
    final before = tester.getRect(control);
    expect(find.byType(FastScrollRail), findsOneWidget);
    await _choose(tester, 'artists', 'count');
    expect(find.byType(FastScrollRail), findsNothing);
    expect(tester.getRect(control).topRight, before.topRight);
    expect(tester.getRect(control).bottom, before.bottom);
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

  testWidgets('genres and years offer no sort', (tester) async {
    final repository = FakeRepository()
      ..facets['genre'] = const <FacetBucket>[
        FacetBucket(key: '01JZXR', label: 'Rock', count: 9),
        FacetBucket(key: '01JZXA', label: 'Ambient', count: 6),
      ]
      ..facets['release-group'] = const <FacetBucket>[
        FacetBucket(key: '01JZXG', label: 'Kind of Blue', count: 5),
      ]
      ..facets['year'] = const <FacetBucket>[
        FacetBucket(key: '1959', label: '1959', count: 40),
        FacetBucket(key: '2024', label: '2024', count: 2),
      ];
    Future<Rect> open(
      IndexDimension dimension, {
      BrowseDomain domain = BrowseDomain.music,
    }) async {
      await _pump(
        tester,
        MusicIndexScreen(dimension: dimension, domain: domain),
        repository,
      );
      return tester.getRect(find.byType(ListHeaderRow));
    }

    final ordered = await open(MusicDimension.artists);
    expect(find.byType(ListOrderChoice), findsOneWidget);

    for (final (dimension, domain) in const <(IndexDimension, BrowseDomain)>[
      (MusicDimension.genres, BrowseDomain.music),
      (BookDimension.genres, BrowseDomain.books),
      (MusicDimension.releaseGroups, BrowseDomain.music),
    ]) {
      expect(await open(dimension, domain: domain), ordered);
      expect(repository.facetSorts.last, FacetSort.label);
      expect(find.byType(ListOrderChoice), findsNothing);
      expect(find.byType(FastScrollRail), findsOneWidget);
    }

    final years = await open(MusicDimension.years);
    expect(years, ordered, reason: 'the row keeps its place and height');
    expect(repository.facetSorts.last, FacetSort.released);
    expect(find.byType(ListOrderChoice), findsNothing);
    expect(find.byType(FastScrollRail), findsNothing);
    expect(_rows(tester).map((row) => row.$1), <String>['2024', '1959']);
  });

  testWidgets('a page that never has a rail keeps no room for one', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..facets['year'] = const <FacetBucket>[
        FacetBucket(key: '1959', label: '1959', count: 40),
      ];
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.years),
      repository,
      size: const Size(320, 700),
    );
    final padding = tester
        .widget<ListHeaderRow>(find.byType(ListHeaderRow))
        .padding
        .resolve(TextDirection.ltr);
    expect(padding.right, padding.left);
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

  testWidgets('an album row names its artist and year', (tester) async {
    final repository = FakeRepository()
      ..facets['album'] = const <FacetBucket>[
        FacetBucket(
          key: '01JZXA',
          label: 'Kind of Blue',
          count: 5,
          entityPid: 'al-01JZXA',
          artist: 'Miles Davis',
          year: 1959,
        ),
        FacetBucket(
          key: '01JZXB',
          label: 'Mixtape',
          count: 1,
          entityPid: 'al-01JZXB',
          year: 1998,
        ),
        FacetBucket(
          key: '01JZXC',
          label: 'Sessions',
          count: 2,
          entityPid: 'al-01JZXC',
          artist: 'Nightjar',
        ),
        FacetBucket(
          key: '01JZXD',
          label: 'Untitled',
          count: 3,
          entityPid: 'al-01JZXD',
        ),
      ];
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.albums),
      repository,
    );
    expect(_rows(tester), <(String, String?)>[
      ('Kind of Blue', 'Miles Davis · 1959 · 5 tracks'),
      ('Mixtape', '1998 · 1 track'),
      ('Sessions', 'Nightjar · 2 tracks'),
      ('Untitled', '3 tracks'),
    ]);
  });

  testWidgets('two albums of one title are told apart', (tester) async {
    FacetBucket hits(String key, String artist, int year) => FacetBucket(
      key: key,
      label: 'Greatest Hits',
      count: 17,
      entityPid: 'al-$key',
      artist: artist,
      year: year,
    );
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.albums),
      FakeRepository()
        ..facets['album'] = <FacetBucket>[
          hits('01JZXA', 'Queen', 1981),
          hits('01JZXB', 'ABBA', 1975),
        ],
    );
    expect(_rows(tester).map((row) => row.$2), <String>[
      'Queen · 1981 · 17 tracks',
      'ABBA · 1975 · 17 tracks',
    ]);
  });

  testWidgets('the rail stands inside the insets of the edge it is on, '
      'and the rows clear it there', (tester) async {
    const insets = FakeViewPadding(right: 40, bottom: 30);
    tester.view
      ..padding = insets
      ..viewPadding = insets;
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[_artist('Mogwai'), _artist('Zebra')];
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
    );

    final rail = tester.getRect(find.byType(FastScrollRail));
    expect(rail.right, 900 - 40, reason: 'the side inset');
    expect(rail.bottom, 1200 - 30 - WaxSpace.s8, reason: 'the bottom inset');
    expect(
      tester.getRect(find.byType(MediaListRow).first).right,
      rail.left,
      reason: 'the rows',
    );
    expect(
      tester.widget<ShellMessageMargin>(find.byType(ShellMessageMargin)).end,
      900 - rail.left,
      reason: "the page's messages keep clear of the rail where it stands",
    );
  });

  testWidgets(
    'on a desktop the rail stands inside the scrollbar',
    (tester) async {
      final repository = FakeRepository()
        ..facets['artist'] = <FacetBucket>[
          for (var i = 0; i < 60; i++) _artist('Artist $i'),
        ];
      await _pump(
        tester,
        const MusicIndexScreen(dimension: MusicDimension.artists),
        repository,
        size: const Size(900, 700),
      );

      final rail = tester.getRect(find.byType(FastScrollRail));
      expect(rail.right, 900 - WaxScrollLane.width);
      expect(tester.getRect(find.byType(MediaListRow).first).right, rail.left);
      expect(
        tester.getRect(find.byType(ListOrderChoice)).right,
        lessThanOrEqualTo(rail.left),
      );
      expect(
        tester.widget<ShellMessageMargin>(find.byType(ShellMessageMargin)).end,
        900 - rail.left,
      );

      // The thumb, dragged beside the letters: the list moves further than
      // the pointer, which a drag of the list itself does not.
      final position = tester
          .state<ScrollableState>(find.byType(Scrollable).first)
          .position;
      position.jumpTo(300);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 300));
      final before = position.pixels;
      final thumb = Offset(
        900 - 6,
        700 * (before + 350) / (position.maxScrollExtent + 700),
      );
      final drag = await tester.startGesture(
        thumb,
        kind: PointerDeviceKind.mouse,
      );
      await tester.pump(const Duration(milliseconds: 200));
      for (var i = 0; i < 6; i++) {
        await drag.moveBy(const Offset(0, 10));
        await tester.pump();
      }
      await drag.up();
      await tester.pumpAndSettle();
      expect(position.pixels, greaterThan(before + 60));
    },
    variant: const TargetPlatformVariant(<TargetPlatform>{
      TargetPlatform.linux,
    }),
  );

  for (final direction in TextDirection.values) {
    testWidgets('the rail, the rows and the scrollbar stand clear of a panel '
        'over the page (${direction.name})', (tester) async {
      const insets = FakeViewPadding(left: 20, right: 40);
      tester.view
        ..padding = insets
        ..viewPadding = insets;
      final rtl = direction == TextDirection.rtl;
      // As the frame says it, the inset the panel stands inside included.
      final cover = 360.0 + (rtl ? 20 : 40);
      final repository = FakeRepository()
        ..facets['artist'] = <FacetBucket>[
          for (var i = 0; i < 60; i++) _artist('Artist $i'),
        ];
      await _pump(
        tester,
        Directionality(
          textDirection: direction,
          child: WaxPanelCover(
            end: cover,
            child: const MusicIndexScreen(dimension: MusicDimension.artists),
          ),
        ),
        repository,
        size: const Size(1000, 700),
      );

      // How far in from the page's end [rect] stands, and its near edge.
      double from(Rect rect) => rtl ? rect.left : 1000 - rect.right;
      double inner(Rect rect) => rtl ? rect.right : 1000 - rect.left;
      final rail = tester.getRect(find.byType(FastScrollRail));
      expect(from(rail), cover + WaxScrollLane.width);
      expect(
        from(tester.getRect(find.byType(MediaListRow).first)),
        inner(rail),
      );
      expect(
        from(tester.getRect(find.byType(ListOrderChoice))),
        greaterThanOrEqualTo(inner(rail)),
      );
      expect(
        tester.widget<ShellMessageMargin>(find.byType(ShellMessageMargin)).end,
        inner(rail),
      );
      expect(
        from(tester.getRect(find.byType(Scrollbar).first)),
        cover,
        reason: 'the scrollbar',
      );
    }, variant: TargetPlatformVariant.only(TargetPlatform.linux));
  }

  testWidgets('a rail too short to draw takes no room', (tester) async {
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[_artist('Mogwai'), _artist('Zebra')];
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
      size: const Size(844, 302),
    );

    expect(find.byType(FastScrollRail), findsNothing);
    expect(tester.getRect(find.byType(MediaListRow).first).right, 844);
    expect(
      tester.widget<ShellMessageMargin>(find.byType(ShellMessageMargin)).end,
      0,
    );
  });

  testWidgets('artist and album rows ask for artwork, and a release-group '
      'row does not', (tester) async {
    // The server's artist-art walk writes artist-level artwork now, so
    // the artist index draws like the album one does. A release-group
    // bucket carries an entityPid and never a cover.
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[_artist('Nightjar')]
      ..facets['album'] = <FacetBucket>[_album('Gullwing')]
      ..facets['release-group'] = <FacetBucket>[
        const FacetBucket(
          key: '01JZXGull',
          label: 'Gullwing',
          count: 9,
          entityPid: 'rg-01JZXGull',
        ),
      ];

    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
    );
    expect(
      tester.widget<MediaListRow>(find.byType(MediaListRow)).data.artwork,
      isNotNull,
      reason: 'an artist bucket row asks for the swept portrait',
    );

    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.albums),
      repository,
    );
    expect(
      tester.widget<MediaListRow>(find.byType(MediaListRow)).data.artwork,
      isNotNull,
      reason: 'the album index keeps its covers',
    );

    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.releaseGroups),
      repository,
    );
    expect(
      tester.widget<MediaListRow>(find.byType(MediaListRow)).data.artwork,
      isNull,
      reason: 'a release-group row must not ask an endpoint with no rg- arm',
    );
  });

  testWidgets('the tracks index reads on past a run of hidden pages', (
    tester,
  ) async {
    // Pages of rows this caller is not shown, more than a probe would
    // read, are no proof the library holds no music.
    final hidden = <ItemSummary>[
      for (var i = 0; i < 6 * MusicItemsController.pageSize; i++)
        _track('Hidden $i'),
    ];
    final repository = FakeRepository(
      items: <ItemSummary>[...hidden, _track('Only Visible')],
    )..hiddenFromListings.addAll(hidden.map((track) => track.pid));
    await _pump(tester, const MusicListingScreen(), repository);

    expect(find.text('No music yet'), findsNothing);
    expect(find.text('Only Visible'), findsOneWidget);
  });

  testWidgets('a listing too short to scroll pages on by itself', (
    tester,
  ) async {
    // One row on the first page and its cursor still out: nothing scrolls,
    // so nothing but the screen itself asks for the next one.
    final hidden = <ItemSummary>[
      for (var i = 0; i < MusicItemsController.pageSize - 1; i++)
        _track('Hidden $i'),
    ];
    final repository = FakeRepository(
      items: <ItemSummary>[
        _track('First Visible'),
        ...hidden,
        _track('Second Visible'),
      ],
    )..hiddenFromListings.addAll(hidden.map((track) => track.pid));
    await _pump(tester, const MusicListingScreen(), repository);

    expect(find.text('First Visible'), findsOneWidget);
    expect(find.text('Second Visible'), findsOneWidget);
  });

  testWidgets('a scroll that stops warms the covers just past it', (
    tester,
  ) async {
    // The precacher was built and wired to nothing. What it needs is a
    // caller that knows where its viewport ends, which a list that
    // tracks its own builder does.
    final repository = FakeRepository(
      items: <ItemSummary>[
        for (var i = 0; i < 200; i++)
          _track('Track $i', artUrl: '/art/track-$i'),
      ],
    );
    final artwork = FakeArtworkStore();
    await _pump(
      tester,
      const MusicListingScreen(),
      repository,
      artwork: artwork,
    );

    // Nothing yet: a screen that has not scrolled has nothing past its
    // viewport it can name.
    expect(artwork.warmed, isEmpty);

    final drawn = artwork.requested.toSet();
    await tester.drag(find.byType(Scrollable).first, const Offset(0, -600));
    await tester.pumpAndSettle();
    await tester.pump(ArtworkPrecacher.settle);

    expect(artwork.warmed, isNotEmpty);
    // Only rows the list had not built when the scroll stopped: the ones
    // on screen are already being fetched by the rows themselves.
    expect(
      artwork.warmed.where((w) => drawn.contains(w.url)),
      isEmpty,
      reason: 'a warm of a row already drawn buys nothing',
    );
    // At the rung the row will paint at: a warm at another size would
    // put a second copy on the device and save the draw nothing.
    expect(artwork.warmed.map((w) => w.px).toSet(), <int>{
      MediaListRow.defaultArtSize.ceil(),
    });
  });

  testWidgets('a mouse wheel still turning warms nothing until it rests', (
    tester,
  ) async {
    // A wheel ends a scroll at every notch, so a fast wheel down a long
    // list is a stop every few dozen milliseconds: warming at each one
    // put thousands of fetches under the scroll.
    final repository = FakeRepository(
      items: <ItemSummary>[
        for (var i = 0; i < 200; i++)
          _track('Track $i', artUrl: '/art/track-$i'),
      ],
    );
    final artwork = FakeArtworkStore();
    await _pump(
      tester,
      const MusicListingScreen(),
      repository,
      artwork: artwork,
    );
    final wheel = TestPointer(1, PointerDeviceKind.mouse)
      ..hover(tester.getCenter(find.byType(Scrollable).first));
    for (var notch = 0; notch < 6; notch++) {
      await tester.sendEventToBinding(wheel.scroll(const Offset(0, 120)));
      await tester.pump(const Duration(milliseconds: 40));
    }
    expect(artwork.warmed, isEmpty);

    await tester.pump(ArtworkPrecacher.settle);
    expect(artwork.warmed, isNotEmpty);
    expect(
      artwork.warmed.length,
      artwork.warmed.map((w) => w.url).toSet().length,
      reason: 'one warm, from where the wheel came to rest',
    );
  });

  testWidgets('the index warms the entity art past its viewport', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..facets['album'] = <FacetBucket>[
        for (var i = 0; i < 200; i++) _album('Album $i'),
      ];
    final artwork = FakeArtworkStore();
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.albums),
      repository,
      artwork: artwork,
    );
    expect(artwork.warmed, isEmpty);

    await tester.drag(find.byType(Scrollable).first, const Offset(0, -600));
    await tester.pumpAndSettle();
    await tester.pump(ArtworkPrecacher.settle);

    expect(artwork.warmed, isNotEmpty);
    expect(
      artwork.warmed.every((w) => w.url.endsWith('/art?v=c0ffee')),
      isTrue,
      reason: 'a warm must ask the URL the row draws',
    );
  });

  testWidgets('another order restarts the listing in it', (tester) async {
    final repository = _signedIn()
      ..facets['artist'] = <FacetBucket>[
        _artist('Zebra', count: 9),
        _artist('abba', count: 2),
      ];
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
    );
    await _choose(tester, 'artists', 'count');
    expect(find.text('Most tracks'), findsOneWidget);

    // A separate listing with a cursor space of its own - the server
    // refuses a cursor carried across the two - so the request goes out
    // fresh rather than paging on what the alphabet had.
    expect(repository.facetSorts.last, FacetSort.count);
    // And the rail goes with it: in count order the letters are scattered
    // down the list, so a rail beside it would be lying.
    expect(find.byType(FastScrollRail), findsNothing);
  });

  testWidgets('A to Z chosen again starts at the top, and the rail says so', (
    tester,
  ) async {
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      _signedIn()
        ..facets['artist'] = <FacetBucket>[
          _artist('abba', count: 2),
          _artist('Zebra', count: 9),
        ],
    );
    String? marked() =>
        tester.widget<FastScrollRail>(find.byType(FastScrollRail)).selected;
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.indexRailLetter('Z')),
    );
    await tester.pumpAndSettle();
    expect(marked(), 'Z');

    await _choose(tester, 'artists', 'count');
    await _choose(tester, 'artists', 'label');
    expect(marked(), isNull);
  });

  testWidgets('a bucket opens its own location, entity pid and all', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[_artist('Nightjar')]
      ..facetItems['artist 01JZXNightjar'] = <ItemSummary>[_track('Gullwing')];
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
    );

    await tester.tap(find.text('Nightjar'));
    await tester.pumpAndSettle();

    // An artist bucket opens the artist, not a filtered list: same
    // location either way, because a bucket's key is its entity pid
    // without the type prefix, which is what lets one address name the
    // entity and still drill the listing behind it.
    //
    // `contains` rather than `.last`: the screen also drills
    // `credit-artist` for its "appears on" shelf, and which of the two
    // settles second is not what this is about.
    expect(find.byType(ArtistScreen), findsOneWidget);
    expect(repository.facetDrills, contains(('artist', '01JZXNightjar')));
  });

  testWidgets('shuffling a bucket draws a page rather than what scrolled by', (
    tester,
  ) async {
    // Sampling an accumulated list longer than the cap drops whatever it
    // did not sample: the queue cannot hold it and the cursor beside it
    // points past all of it. A page is one window's worth, and its
    // cursor is that window's frontier.
    final repository = FakeRepository()
      ..facetItems['genre ge-1'] = <ItemSummary>[
        for (var i = 0; i < 900; i++) _track('Track $i'),
      ];
    final container = await _pump(
      tester,
      const MusicListingScreen(
        dimension: MusicDimension.genres,
        segment: 'ge-1',
      ),
      repository,
    );

    // A playing row never settles (its bars repeat), so pump frames here.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.listingShuffle));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));

    final queue = container.read(queueControllerProvider);
    expect(queue.shuffled, isTrue);
    expect(queue.length, kQueueCap);
    // The cursor is the page's, so the refill continues where the
    // window ends rather than past everything the screen had loaded.
    expect(queue.source.rolling, isTrue);
    expect(queue.source.cursor, '$kQueueCap');
    // Drawn under the scope the listing pages, or its cursor names
    // another listing and the refill is refused.
    expect(repository.browseCalls.last.mediaType, MediaType.music);
    container.read(queueControllerProvider.notifier).clear();
    await tester.pumpAndSettle();
  });

  testWidgets('shuffling a bucket seeds a permutation over the whole bucket', (
    tester,
  ) async {
    // Without a seed on the source the refill pages the bucket's own
    // listing and shuffles each arriving page among itself.
    final repository = FakeRepository()
      ..facetItems['genre ge-1'] = <ItemSummary>[
        for (var i = 0; i < 900; i++) _track('Track $i'),
      ];
    final container = await _pump(
      tester,
      const MusicListingScreen(
        dimension: MusicDimension.genres,
        segment: 'ge-1',
      ),
      repository,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.listingShuffle));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));

    expect(repository.scopedBrowses.last.facet, 'genre');
    expect(repository.scopedBrowses.last.facetKey, 'ge-1');
    final source = container.read(queueControllerProvider).source;
    expect(
      source.seed,
      isNotNull,
      reason: 'without a seed the refill pages the listing, not the shuffle',
    );
    container.read(queueControllerProvider.notifier).clear();
    await tester.pumpAndSettle();
  });

  testWidgets('shuffling all music walks one seeded permutation', (
    tester,
  ) async {
    final repository = FakeRepository(
      items: <ItemSummary>[for (var i = 0; i < 900; i++) _track('Track $i')],
    );
    final container = await _pump(
      tester,
      const MusicListingScreen(),
      repository,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.listingShuffle));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));

    final source = container.read(queueControllerProvider).source;
    expect(source.kind, QueueSourceKind.library);
    // The seed the first page came back with, which is what keeps the
    // pages of a rolling shuffle from overlapping.
    expect(source.seed, repository.randomSeed);
    expect(source.rolling, isTrue);
    container.read(queueControllerProvider.notifier).clear();
    await tester.pumpAndSettle();
  });

  testWidgets('a shuffle the server refuses says so', (tester) async {
    final repository = FakeRepository()
      ..facetItems['genre ge-1'] = <ItemSummary>[_track('Track 0')];
    final container = await _pump(
      tester,
      const MusicListingScreen(
        dimension: MusicDimension.genres,
        segment: 'ge-1',
      ),
      repository,
    );
    // The listing loaded; it is the shuffle's own fetch that fails.
    repository.listError = const WaxDeckApiException(
      code: 'internal',
      message: 'the catalog is busy',
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.listingShuffle));
    await tester.pumpAndSettle();

    // The button is fire-and-forget, so a swallowed failure would be a
    // control that does nothing.
    expect(
      shellMessageText(raisedMessage(tester)),
      'The server ran into a problem it could not handle.',
    );
    expect(container.read(queueControllerProvider).isEmpty, isTrue);
  });

  testWidgets('a shuffle refused once the listing was left still says so', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..facetItems['genre ge-1'] = <ItemSummary>[_track('Track 0')];
    final container = await _pump(
      tester,
      const MusicListingScreen(
        dimension: MusicDimension.genres,
        segment: 'ge-1',
      ),
      repository,
    );
    final gate = repository.browseGate = Completer<void>();
    repository.listError = const WaxDeckApiException(
      code: 'internal',
      message: 'the catalog is busy',
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.listingShuffle));
    await tester.pump();
    await leaveScreen(tester, container);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'The server ran into a problem it could not handle.',
    );
  });

  testWidgets('the unknown bucket travels as a sentinel, not an empty path', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..facets['genre'] = <FacetBucket>[
        const FacetBucket(
          key: '',
          label: '[No Genre]',
          count: 4,
          unknown: true,
        ),
      ]
      ..facetItems['genre '] = <ItemSummary>[_track('Gullwing')];
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.genres),
      repository,
    );

    // The row reads in the reader's language too, as the page it opens
    // does: the sentinel is the server's, and no locale has it.
    expect(find.text('[No Genre]'), findsNothing);
    await tester.tap(find.text('No genre'));
    await tester.pumpAndSettle();

    expect(find.byType(MusicListingScreen), findsOneWidget);
    // An empty key is a real bucket and an empty path segment is not a
    // location, so the sentinel carries it there and back.
    expect(repository.facetDrills.last, ('genre', ''));
    // And the page is titled in the reader's own language, not in the
    // server's sentinel: that string has no translation and would file
    // into the queue's stored source label as well as onto the header.
    expect(find.text('[No Genre]'), findsNothing);
    expect(find.text('No genre'), findsOneWidget);
  });

  testWidgets('the unknown bucket goes where the preference says', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..facets['genre'] = <FacetBucket>[
        const FacetBucket(key: '01JZXA', label: 'Ambient', count: 6),
        const FacetBucket(
          key: '',
          label: '[No Genre]',
          count: 4,
          unknown: true,
        ),
      ];
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.genres),
      repository,
      prefs: const Prefs(browseShowUnknown: false),
    );

    expect(find.text('Ambient'), findsOneWidget);
    expect(
      find.text('No genre'),
      findsNothing,
      reason: 'hiding it is the index screen, not a server filter',
    );
  });

  testWidgets('a choice is stored and survives a new session', (tester) async {
    final repository = _signedIn()
      ..facets['album'] = <FacetBucket>[_album('Zebra'), _album('abba')];
    const albums = MusicIndexScreen(dimension: MusicDimension.albums);
    await _pump(tester, albums, repository);
    expect(repository.facetSorts.last, FacetSort.label);
    await _choose(tester, 'albums', 'added');
    expect(repository.prefs.listOrders, <String, String>{'albums': 'added'});

    // Another container: nothing but the account is left.
    await _pump(tester, albums, repository);
    expect(repository.facetSorts.last, FacetSort.added);
    expect(find.text('Recently added'), findsOneWidget);
    expect(find.byType(FastScrollRail), findsNothing);
  });

  testWidgets('choosing for authors leaves artists alone', (tester) async {
    final repository = _signedIn()
      ..facets['artist'] = <FacetBucket>[_artist('Zebra'), _artist('abba')]
      ..facets['narrator|kind|book'] = <FacetBucket>[_artist('Reader')]
      ..facets['author|kind|book'] = <FacetBucket>[_artist('Herbert')];
    MusicIndexScreen books(BookDimension dimension) =>
        MusicIndexScreen(dimension: dimension, domain: BrowseDomain.books);
    final container = await _pump(
      tester,
      books(BookDimension.authors),
      repository,
    );
    await _choose(tester, 'authors', 'count');
    expect(find.text('Most books'), findsOneWidget);
    expect(repository.facetSorts.last, FacetSort.count);

    await pumpApp(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      container: container,
    );
    expect(repository.facetSorts.last, FacetSort.label);
    expect(find.text('A to Z'), findsOneWidget);

    await pumpApp(tester, books(BookDimension.narrators), container: container);
    expect(repository.facetSorts.last, FacetSort.label);

    await pumpApp(tester, books(BookDimension.authors), container: container);
    expect(repository.facetSorts.last, FacetSort.count);
  });

  testWidgets('a listing opened cold names itself from what it loads', (
    tester,
  ) async {
    // No `extra`: a reload and a shared link both drop it, so the screen
    // has to be able to title itself from the URL and the answer alone.
    final repository = FakeRepository()
      ..facetItems['artist 01JZXNightjar'] = <ItemSummary>[
        _track('Gullwing', artist: 'Nightjar'),
      ];
    await _pump(
      tester,
      const MusicListingScreen(
        dimension: MusicDimension.artists,
        segment: 'ar-01JZXNightjar',
      ),
      repository,
    );

    expect(find.text('Nightjar'), findsWidgets);
    expect(find.text('Gullwing'), findsOneWidget);
  });

  testWidgets('the tracks index plays its page, not the row alone', (
    tester,
  ) async {
    final container = await _pump(
      tester,
      const MusicListingScreen(),
      FakeRepository()
        ..libraryItems.addAll(<ItemSummary>[
          _track('Alpha'),
          _track('Bravo'),
          _track('Charlie'),
        ]),
    );

    await tester.tap(find.text('Bravo'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));

    final queue = container.read(queueControllerProvider);
    // A queue of one is a next button that does nothing, which is what
    // this used to build.
    expect(queue.entries.map((e) => e.pid).toList(), <String>[
      'tr-Alpha',
      'tr-Bravo',
      'tr-Charlie',
    ]);
    expect(queue.currentPid, 'tr-Bravo');
    expect(queue.canAdvance, isTrue);
    expect(queue.source.kind, QueueSourceKind.library);

    container.read(queueControllerProvider.notifier).clear();
    await tester.pumpAndSettle();
  });

  testWidgets('a tracks index with more behind it queues a rolling window', (
    tester,
  ) async {
    // One past the page, so the listing hands back a cursor: the queue
    // carries it and the refiller draws the rest as this drains.
    final container = await _pump(
      tester,
      const MusicListingScreen(),
      FakeRepository()
        ..libraryItems.addAll(<ItemSummary>[
          for (var i = 0; i <= MusicItemsController.pageSize; i++)
            _track('T${i.toString().padLeft(4, '0')}'),
        ]),
    );

    await tester.tap(find.text('T0000'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));

    final queue = container.read(queueControllerProvider);
    expect(queue.length, MusicItemsController.pageSize);
    expect(queue.source.rolling, isTrue);
    expect(queue.source.cursor, '${MusicItemsController.pageSize}');

    container.read(queueControllerProvider.notifier).clear();
    await tester.pumpAndSettle();
  });

  testWidgets('a mixed bucket queues what plays in sequence', (tester) async {
    // A bucket counts whatever carries its artist, books included, and
    // the drill honours that so the count and the list agree. The queue
    // is a different question: a twelve-hour book dropped between two
    // tracks, captioned with the artist's name, is not what the tap
    // asked for.
    final container = await _pump(
      tester,
      const MusicListingScreen(
        dimension: MusicDimension.artists,
        segment: 'ar-01JZXAda',
      ),
      FakeRepository()
        ..facetItems['artist 01JZXAda'] = <ItemSummary>[
          const ItemSummary(
            pid: 'bk-1',
            mediaType: MediaType.audiobook,
            title: 'The Chaptered Fixture',
            artist: 'Ada Author',
            durationMs: 43200000,
          ),
          _track('Alpha', artist: 'Ada Author'),
          _track('Bravo', artist: 'Ada Author'),
        ],
    );

    await tester.tap(find.text('Bravo'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));

    final queue = container.read(queueControllerProvider);
    expect(queue.entries.map((e) => e.pid).toList(), <String>[
      'tr-Alpha',
      'tr-Bravo',
    ]);
    // And the row that was tapped is the one that plays, which the index
    // shift would otherwise get wrong.
    expect(queue.currentPid, 'tr-Bravo');

    // Stop the session before the tree comes down: a playing engine keeps
    // its position ticker, and a pending timer fails the test at
    // teardown rather than where it was started.
    container.read(queueControllerProvider.notifier).clear();
    await tester.pumpAndSettle();
  });

  /// The room between a hub tile's glyph and its label at [scaler], on a
  /// phone, the one width that draws tiles rather than chips: the cell's
  /// slack, so a short cell takes it before anything overflows.
  Future<double> hubTileGap(WidgetTester tester, TextScaler scaler) async {
    tester.view.physicalSize = const Size(360, 1400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    // Something in the library, or the hub draws an invitation instead.
    await mountHost(
      tester,
      MediaQuery(
        data: MediaQueryData(textScaler: scaler),
        child: routedHost(const MusicHubScreen()),
      ),
      container: appContainer(
        repo: FakeRepository()
          ..facets['artist'] = <FacetBucket>[_artist('Nightjar')],
      ),
    );
    await tester.pumpAndSettle();
    expect(tester.takeException(), isNull);
    final tile = find
        .byWidgetPredicate(
          (widget) =>
              widget is Semantics &&
              widget.properties.identifier == SemanticsIds.musicTile('artists'),
        )
        .first;
    final texts = find.descendant(of: tile, matching: find.byType(Text));
    expect(texts, findsNWidgets(2), reason: 'a label and a count');
    final glyph = tester.getRect(
      find.descendant(of: tile, matching: find.byType(WaxIcon)),
    );
    return tester.getRect(texts.first).top - glyph.bottom;
  }

  for (final scaler in <TextScaler>[
    const TextScaler.linear(2),
    for (final step in androidTextSteps) AndroidTextScaler(step),
  ]) {
    testWidgets('the hub tiles fit their labels at $scaler', (tester) async {
      // A fixed cell extent stopped fitting at about 1.25x: the glyph does
      // not grow and the two text lines do, and a grid cell too small for
      // its child overflows rather than reflowing. Android grows small
      // type more than large, so a line scaled as one size falls short.
      final gap = await hubTileGap(tester, TextScaler.noScaling);
      expect(
        await hubTileGap(tester, scaler),
        greaterThanOrEqualTo(gap - 0.01),
        reason: 'the gap the tile has at the default size',
      );
    });
  }

  testWidgets('a rail tap to a loaded letter costs no request', (tester) async {
    // Everything is loaded, so the tap is a scroll.
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[
        _artist('Abba'),
        _artist('Mogwai'),
        _artist('Zebra'),
      ];
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
    );
    final before = repository.facetStartsAt.length;

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.indexRailLetter('M')),
    );
    await tester.pumpAndSettle();

    expect(repository.facetStartsAt, hasLength(before));
  });

  testWidgets('a rail tap to an unloaded letter re-anchors on the server', (
    tester,
  ) async {
    // Larger than one page, so Z is genuinely not loaded - the whole
    // condition this branch turns on.
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[
        for (var i = 0; i <= MusicIndexController.pageSize; i++)
          _artist('Abba $i'),
        _artist('Zebra'),
      ];
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
    );
    expect(find.text('Zebra'), findsNothing);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.indexRailLetter('Z')),
    );
    await tester.pumpAndSettle();

    expect(repository.facetStartsAt.last, 'Z');
    expect(find.text('Zebra'), findsOneWidget);
  });

  testWidgets('an anchored window offers the way back to the start', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[_artist('Abba'), _artist('Zebra')];
    final container = await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
    );
    const key = (
      dimension: MusicDimension.artists,
      sort: FacetSort.label,
      domain: BrowseDomain.music,
    );

    // Directly: a rail tap only re-anchors an unloaded letter.
    await container.read(musicIndexProvider(key).notifier).anchorAt('z');
    await tester.pumpAndSettle();

    expect(repository.facetStartsAt.last, 'z');
    expect(find.text('Abba'), findsNothing);
    // The floor is not a dead end.
    final start = find.bySemanticsIdentifier(SemanticsIds.indexRailStart);
    expect(start, findsOneWidget);
    expect(
      find.ancestor(of: start, matching: find.byType(WaxInkTappable)),
      findsOneWidget,
    );

    await tester.tap(start);
    await tester.pumpAndSettle();

    expect(find.text('Abba'), findsOneWidget);
    expect(start, findsNothing);
  });

  testWidgets('a rail tap below the floor re-anchors backwards', (
    tester,
  ) async {
    // at-or-after means every loaded bucket matches a letter sorting
    // before the window, so a floored window would answer index 0 and
    // never ask for the A's.
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[_artist('Abba'), _artist('Zebra')];
    final container = await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
    );
    const key = (
      dimension: MusicDimension.artists,
      sort: FacetSort.label,
      domain: BrowseDomain.music,
    );
    await container.read(musicIndexProvider(key).notifier).anchorAt('z');
    await tester.pumpAndSettle();
    expect(find.text('Abba'), findsNothing);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.indexRailLetter('A')),
    );
    await tester.pumpAndSettle();

    expect(repository.facetStartsAt.last, 'A');
    expect(find.text('Abba'), findsOneWidget);
  });

  testWidgets('a seek past the last bucket keeps the listing', (tester) async {
    // The server answers an empty page, correctly. Committing it would
    // trade the whole index - and the rail, which needs a bucket to
    // draw - for nothing.
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[_artist('Abba'), _artist('Mogwai')];
    final container = await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
    );
    const key = (
      dimension: MusicDimension.artists,
      sort: FacetSort.label,
      domain: BrowseDomain.music,
    );

    final moved = await container
        .read(musicIndexProvider(key).notifier)
        .anchorAt('z');
    await tester.pumpAndSettle();

    expect(moved, isFalse);
    expect(find.text('Abba'), findsOneWidget);
    expect(find.byType(FastScrollRail), findsOneWidget);
  });

  testWidgets('a failed re-anchor leaves paging usable', (tester) async {
    // The generation bump abandons an in-flight loadMore without
    // clearing its guard, so a snapshot restored with it still set would
    // wedge every later page for the provider's life.
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[
        for (var i = 0; i <= MusicIndexController.pageSize; i++)
          _artist('Abba $i'),
      ];
    final container = await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
    );
    const key = (
      dimension: MusicDimension.artists,
      sort: FacetSort.label,
      domain: BrowseDomain.music,
    );
    final notifier = container.read(musicIndexProvider(key).notifier);

    // A page genuinely in flight, so the snapshot the failed anchor
    // restores is the one carrying loadingMore.
    final gate = Completer<void>();
    repository.facetGate = gate;
    final paging = notifier.loadMore();
    await tester.pump();

    repository.listError = const WaxDeckApiException(
      code: 'internal',
      message: 'the catalog is busy',
    );
    final anchored = notifier.anchorAt('m');
    gate.complete();
    repository.facetGate = null;
    expect(await paging, isFalse);
    expect(await anchored, isFalse);
    repository.listError = null;
    await tester.pumpAndSettle();

    expect(await notifier.loadMore(), isTrue);
  });

  testWidgets('an append keeps the floor', (tester) async {
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[
        for (var i = 0; i <= MusicIndexController.pageSize; i++)
          _artist('Mogwai $i'),
      ];
    final container = await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
    );
    const key = (
      dimension: MusicDimension.artists,
      sort: FacetSort.label,
      domain: BrowseDomain.music,
    );
    final notifier = container.read(musicIndexProvider(key).notifier);

    await notifier.anchorAt('m');
    await tester.pumpAndSettle();
    expect(container.read(musicIndexProvider(key)).value!.hasFloor, isTrue);

    await notifier.loadMore();
    await tester.pumpAndSettle();

    expect(container.read(musicIndexProvider(key)).value!.hasFloor, isTrue);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.indexRailStart),
      findsOneWidget,
    );
  });

  testWidgets(
    'a server letter names the rail row, the label only when absent',
    (tester) async {
      // The server owns the fold that ordered the list, so its letter is
      // the one the rail draws; the client derivation is the fallback for
      // a server too old to send one. Assertions are set-membership rather
      // than order because FakeRepository sorts with `toLowerCase`, which
      // mis-places an accented label -- the real order is the server's, and
      // teaching the fake to imitate the fold would be the client-authority
      // design this field exists to avoid.
      final repository = FakeRepository()
        ..facets['artist'] = <FacetBucket>[
          _artist('Abba', letter: 'A'),
          _artist('Edith Piaf', letter: 'E'),
          _artist('Olafur', letter: null),
        ];
      await _pump(
        tester,
        const MusicIndexScreen(dimension: MusicDimension.artists),
        repository,
      );

      Set<String> railLetters() =>
          tester.widget<FastScrollRail>(find.byType(FastScrollRail)).available;
      expect(railLetters(), containsAll(<String>['A', 'E', 'O']));

      // And an accented label files under its base letter because the
      // server said so, where the client derivation would answer `#`.
      repository.facets['artist'] = <FacetBucket>[
        _artist('Édith Piaf', letter: 'E'),
      ];
      await _pump(
        tester,
        const MusicIndexScreen(dimension: MusicDimension.artists),
        repository,
      );
      expect(fastScrollLetter('Édith Piaf'), '#');
      // Exactly {E}, not merely containing it: the first seed offers E
      // too, so a re-pump that failed to take would pass a weaker match.
      expect(railLetters(), <String>{'E'});
    },
  );

  testWidgets('the # row starts at the head rather than seeking', (
    tester,
  ) async {
    // `#` members sort both before A and after Z, so no prefix names
    // them and it never becomes a startsAt.
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[_artist('Abba'), _artist('Zebra')];
    final container = await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.artists),
      repository,
    );
    const key = (
      dimension: MusicDimension.artists,
      sort: FacetSort.label,
      domain: BrowseDomain.music,
    );
    await container.read(musicIndexProvider(key).notifier).anchorAt('z');
    await tester.pumpAndSettle();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.indexRailLetter('#')),
    );
    await tester.pumpAndSettle();

    expect(repository.facetStartsAt.last, isNull);
    expect(find.text('Abba'), findsOneWidget);
  });

  test('a bucket listing pages at the queue cap, not under it', () {
    // Playing a row plays the bucket from there, and the screen can only
    // hand over what it has loaded. A page under the cap would queue a
    // prefix of an artist and label it the artist; at the cap, every
    // bucket the queue could hold whole is loaded whole before the first
    // row can be tapped.
    expect(MusicItemsController.pageSize, kQueueCap);
  });

  testWidgets('the hub offers a way into each index', (tester) async {
    final repository = FakeRepository()
      ..facets['artist'] = <FacetBucket>[_artist('Nightjar')];
    await _pump(tester, const MusicHubScreen(), repository);

    for (final name in <String>[
      'artists',
      'albums',
      'tracks',
      'genres',
      'years',
      'playlists',
    ]) {
      expect(
        find.byWidgetPredicate(
          (widget) =>
              widget is Semantics &&
              widget.properties.identifier == SemanticsIds.musicTile(name),
        ),
        findsWidgets,
        reason: '$name has no tile',
      );
    }
    // Counted over tracks, as the indexes they open are: an author's books
    // are not their music.
    expect(repository.facetScopes, contains(('artist', 'kind', 'track')));
  });

  testWidgets('an uploader gets the add every other hub has, as music', (
    tester,
  ) async {
    final repository = FakeRepository(items: <ItemSummary>[_track('Coastal')])
      ..sessionState = _uploader;
    await _pump(
      tester,
      const MusicHubScreen(),
      repository,
      picker: _FolderPicker(),
    );

    // A library with something in it: the first-run invitation that used
    // to carry the only add is long gone by here.
    expect(find.bySemanticsIdentifier(SemanticsIds.musicAdd), findsOneWidget);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.musicAdd));
    await tester.pumpAndSettle();
    expect(find.bySemanticsIdentifier(SemanticsIds.addFromUrl), findsOneWidget);
    await _uploadFolderFromSheet(tester);
    expect(repository.batchesById.values.single.mediaType, MediaType.music);
  });

  testWidgets('the empty hub\'s invitation adds music too', (tester) async {
    final repository = FakeRepository()..sessionState = _uploader;
    await _pump(
      tester,
      const MusicHubScreen(),
      repository,
      picker: _FolderPicker(),
    );
    expect(find.text('No music yet'), findsOneWidget);

    await tester.tap(
      find.descendant(
        of: find.byType(EmptyState),
        matching: find.text('Add to library'),
      ),
    );
    await tester.pumpAndSettle();
    await _uploadFolderFromSheet(tester);
    expect(repository.batchesById.values.single.mediaType, MediaType.music);
  });

  testWidgets('a listener without the upload right gets no add', (
    tester,
  ) async {
    final repository = FakeRepository(items: <ItemSummary>[_track('Coastal')]);
    await _pump(tester, const MusicHubScreen(), repository);
    expect(find.bySemanticsIdentifier(SemanticsIds.musicAdd), findsNothing);
  });

  testWidgets('compact browses through tiles; wide gets the chip row', (
    tester,
  ) async {
    final repository = FakeRepository();
    await _pump(
      tester,
      const MusicHubScreen(),
      repository,
      size: const Size(500, 900),
    );
    expect(find.byType(SliverGrid), findsOneWidget);
  });

  testWidgets('the wide hub leads with content, not a wall of tiles', (
    tester,
  ) async {
    final repository = FakeRepository();
    await _pump(tester, const MusicHubScreen(), repository);
    // The index entries are a slim chip row, not the tile grid.
    expect(find.byType(SliverGrid), findsNothing);
    expect(
      find.byWidgetPredicate(
        (widget) =>
            widget is Semantics &&
            widget.properties.identifier == SemanticsIds.musicTile('artists'),
      ),
      findsWidgets,
    );
  });

  testWidgets('a loading shelf ghosts instead of vanishing', (tester) async {
    final repository = FakeRepository(items: [_track('Coastal')])
      ..browseGate = Completer<void>();
    await _pump(tester, const MusicHubScreen(), repository);

    // Before the delay: nothing, exactly like a warm cache would show.
    expect(find.text('Recently added'), findsNothing);

    // Past the delay the shelf's name and its ghost cards hold the
    // room, instead of the hub degrading to bare navigation.
    await tester.pump(const Duration(milliseconds: 250));
    expect(find.text('Recently added'), findsOneWidget);
    expect(find.byType(SkeletonShapes), findsWidgets);

    repository.browseGate!.complete();
    repository.browseGate = null;
    await tester.pumpAndSettle();
    expect(find.byType(SkeletonShapes), findsNothing);
    expect(find.text('Coastal'), findsWidgets);
  });

  testWidgets('a failed shelf keeps its name and offers a retry', (
    tester,
  ) async {
    final repository = FakeRepository(items: [_track('Coastal')])
      ..listError = const WaxDeckApiException(
        code: 'internal',
        message: 'the server did not answer',
      );
    await _pump(tester, const MusicHubScreen(), repository);

    expect(find.text('Recently added'), findsOneWidget);
    expect(find.text('Try again'), findsNWidgets(3));

    repository.listError = null;
    await tester.tap(find.text('Try again').first);
    await tester.pumpAndSettle();
    expect(find.text('Coastal'), findsWidgets);
  });

  testWidgets('a hub with nothing gets an invitation, not bare tiles', (
    tester,
  ) async {
    final repository = FakeRepository();
    final container = await _pump(tester, const MusicHubScreen(), repository);
    expect(find.text('No music yet'), findsOneWidget);

    // A sync fan-out refetch is loading WITH the old value; the
    // invitation must not blink out for the round trip and reappear.
    container.invalidate(mixCardsProvider);
    await tester.pump();
    expect(
      find.text('No music yet'),
      findsOneWidget,
      reason: 'a refresh is not an unanswered read',
    );
    await tester.pumpAndSettle();
    expect(find.text('No music yet'), findsOneWidget);
  });

  test('a bucket handle survives the round trip through a location', () {
    // The two halves of the same contract: what a location carries, and
    // what the listing behind it filters on.
    const bucket = FacetBucket(
      key: '01JZXABC',
      label: 'Nightjar',
      count: 3,
      entityPid: 'ar-01JZXABC',
    );
    final segment = musicBucketSegment(MusicDimension.artists, bucket);
    expect(segment, 'ar-01JZXABC');
    expect(musicFacetKey(MusicDimension.artists, segment), '01JZXABC');

    // A year is its own handle, and the unknown bucket is a sentinel that
    // drills back to the empty key it stands for.
    const year = FacetBucket(key: '1997', label: '1997', count: 8);
    expect(musicBucketSegment(MusicDimension.years, year), '1997');
    expect(musicFacetKey(MusicDimension.years, '1997'), '1997');
    const unknown = FacetBucket(
      key: '',
      label: '[Unknown Year]',
      count: 2,
      unknown: true,
    );
    expect(
      musicBucketSegment(MusicDimension.years, unknown),
      musicUnknownSegment,
    );
    expect(musicFacetKey(MusicDimension.years, musicUnknownSegment), isEmpty);

    // And the route builder puts it where the table expects it.
    expect(
      WaxRoute.musicBucket(MusicDimension.artists, segment),
      '/music/artists/ar-01JZXABC',
    );
  });

  testWidgets('an entity bucket pins from its overflow without opening', (
    tester,
  ) async {
    final repository = FakeRepository()
      ..facets['album'] = <FacetBucket>[_album('Gullwing')];
    final container = await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.albums),
      repository,
      prefs: const Prefs(),
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.indexBucketMore(0)),
    );
    await tester.pumpAndSettle();
    expect(find.text('Pin album to Home'), findsOneWidget);

    await tester.tap(
      find.bySemanticsIdentifier(
        SemanticsIds.pinSheetTarget('al-01JZXGullwing'),
      ),
    );
    await tester.pumpAndSettle();

    expect(
      container.read(pinnedEntitiesProvider),
      contains('al-01JZXGullwing'),
    );
    expect(repository.prefs.pinned, contains('al-01JZXGullwing'));
  });

  testWidgets('a genre bucket offers no overflow', (tester) async {
    // A genre is a filter, not a thing: there is no entity behind the
    // row, so there is nothing a pin could hold.
    final repository = FakeRepository()
      ..facets['genre'] = <FacetBucket>[
        const FacetBucket(key: 'rock', label: 'Rock', count: 4),
      ];
    await _pump(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.genres),
      repository,
    );

    expect(
      find.bySemanticsIdentifier(SemanticsIds.indexBucketMore(0)),
      findsNothing,
    );
  });

  testWidgets('a listing row pins the album or artist it belongs to', (
    tester,
  ) async {
    // The track itself cannot be pinned - a kept set of tracks is a
    // playlist - so the overflow offers the row's handles instead.
    final repository = FakeRepository()
      ..facetItems['genre ge-1'] = <ItemSummary>[
        ItemSummary(
          pid: 'tr-1',
          mediaType: MediaType.music,
          title: 'Wide Angle',
          artist: 'Field Notes',
          album: 'Long Exposure',
          albumPid: 'al-01JZXLONG',
          artistPid: 'ar-01JZXFIELD',
          durationMs: 245000,
        ),
        ItemSummary(
          pid: 'tr-2',
          mediaType: MediaType.music,
          title: 'Orphan Line',
          durationMs: 200000,
        ),
      ];
    final container = await _pump(
      tester,
      const MusicListingScreen(
        dimension: MusicDimension.genres,
        segment: 'ge-1',
      ),
      repository,
      prefs: const Prefs(),
    );

    // A row with no handles still has a menu - a mix needs no handle -
    // but its sheet draws no pin or navigation rows.
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.listingRowMore('tr-2')),
    );
    await tester.pumpAndSettle();
    expect(find.text('Pin album to Home'), findsNothing);
    expect(find.text('Go to album'), findsNothing);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuMix),
      findsOneWidget,
    );
    await tester.tapAt(const Offset(5, 5));
    await tester.pumpAndSettle();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.listingRowMore('tr-1')),
    );
    await tester.pumpAndSettle();
    expect(find.text('Pin album to Home'), findsOneWidget);
    expect(find.text('Pin artist to Home'), findsOneWidget);
    expect(find.text('Go to album'), findsOneWidget);
    expect(find.text('Go to artist'), findsOneWidget);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.pinSheetTarget('ar-01JZXFIELD')),
    );
    await tester.pumpAndSettle();

    expect(container.read(pinnedEntitiesProvider), contains('ar-01JZXFIELD'));
    expect(
      container.read(pinnedEntitiesProvider),
      isNot(contains('al-01JZXLONG')),
    );
  });

  group('browse domain', () {
    testWidgets('a music index and its hub count are counted over tracks', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..facets['artist'] = <FacetBucket>[_artist('Nightjar')];
      final container = await _pump(
        tester,
        const MusicIndexScreen(dimension: MusicDimension.artists),
        repository,
      );
      await container.read(
        musicIndexCountProvider((
          dimension: MusicDimension.genres,
          domain: BrowseDomain.music,
        )).future,
      );

      expect(repository.facetScopes, <(String, String, String)>[
        ('artist', 'kind', 'track'),
        ('genre', 'kind', 'track'),
      ]);
    });

    group('a read that lands after the index is left', () {
      const key = (
        dimension: MusicDimension.artists,
        sort: FacetSort.label,
        domain: BrowseDomain.music,
      );
      const refused = WaxDeckApiException(
        code: 'transport',
        message: 'network unreachable',
      );

      /// An index open over 600 artists, so its first page has a cursor.
      (ProviderContainer, FakeRepository) openIndex() {
        final repo = FakeRepository()
          ..facets['artist'] = <FacetBucket>[
            for (var i = 0; i < 600; i++)
              _artist('Artist ${i.toString().padLeft(3, '0')}'),
          ];
        return (appContainer(repo: repo), repo);
      }

      /// Starts a page read, closes the index under it, then lets the
      /// read land, failing with [error] when one is given.
      Future<bool> pageAfterLeaving([Object? error]) async {
        final (container, repo) = openIndex();
        final open = container.listen(musicIndexProvider(key), (_, _) {});
        await container.read(musicIndexProvider(key).future);
        final notifier = container.read(musicIndexProvider(key).notifier);
        repo.facetGate = Completer<void>();
        final more = notifier.loadMore();
        open.close();
        await container.pump();
        repo.facetErrorAfterGate = error;
        repo.facetGate!.complete();
        return more;
      }

      /// Starts a letter jump, flips the sort under it as the screen
      /// does (the other order's instance listened, this one closed),
      /// then lets the jump land, failing with [error] when one is given.
      Future<bool> jumpAfterFlipping([Object? error]) async {
        final (container, repo) = openIndex();
        final open = container.listen(musicIndexProvider(key), (_, _) {});
        await container.read(musicIndexProvider(key).future);
        final notifier = container.read(musicIndexProvider(key).notifier);
        repo.facetGate = Completer<void>();
        final jump = notifier.anchorAt('z');
        container.listen(
          musicIndexProvider((
            dimension: key.dimension,
            sort: FacetSort.count,
            domain: key.domain,
          )),
          (_, _) {},
        );
        open.close();
        await container.pump();
        repo.facetErrorAfterGate = error;
        repo.facetGate!.complete();
        return jump;
      }

      test('a page still loading when the index closes is dropped', () async {
        expect(await pageAfterLeaving(), isFalse);
      });

      test('so is one that fails', () async {
        expect(await pageAfterLeaving(refused), isFalse);
      });

      test('a defect still surfaces as itself', () async {
        await expectLater(
          pageAfterLeaving(StateError('a bad cast')),
          throwsStateError,
        );
      });

      test(
        'a letter jump still loading when the sort flips is dropped',
        () async {
          expect(await jumpAfterFlipping(), isFalse);
        },
      );

      test('so is a jump that fails', () async {
        expect(await jumpAfterFlipping(refused), isFalse);
      });

      test('and a defect in one surfaces as itself', () async {
        await expectLater(
          jumpAfterFlipping(StateError('a bad cast')),
          throwsStateError,
        );
      });
    });

    group('an index follows the library it lists', () {
      const screen = MusicIndexScreen(
        dimension: BookDimension.authors,
        domain: BrowseDomain.books,
      );
      FacetBucket author(String name, String pid) => FacetBucket(
        key: pid.substring(3),
        label: name,
        count: 1,
        entityPid: pid,
      );

      /// Leaves the index, as a back press or a sign-out does, and opens
      /// it again over the same container.
      Future<void> revisit(
        WidgetTester tester,
        ProviderContainer container,
      ) async {
        await leaveScreen(tester, container);
        await tester.pumpAndSettle();
        await pumpApp(tester, screen, container: container);
      }

      testWidgets('an index opened empty shows a book that arrives while '
          'it is open', (tester) async {
        final repository = FakeRepository()
          ..facets['author|kind|book'] = <FacetBucket>[];
        final container = await _pump(tester, screen, repository);
        expect(find.text('No authors yet'), findsOneWidget);

        repository.facets['author|kind|book'] = <FacetBucket>[
          author('F. Herbert', 'ar-1'),
        ];
        container.read(catalogFanOutProvider).sweep(CatalogRefresh.head);
        await tester.pumpAndSettle();
        expect(find.text('F. Herbert'), findsOneWidget);
        expect(find.text('No authors yet'), findsNothing);
      });

      testWidgets('an index left and opened again shows a book that arrived '
          'since', (tester) async {
        final repository = FakeRepository()
          ..facets['author|kind|book'] = <FacetBucket>[];
        final container = await _pump(tester, screen, repository);
        expect(find.text('No authors yet'), findsOneWidget);

        repository.facets['author|kind|book'] = <FacetBucket>[
          author('F. Herbert', 'ar-1'),
        ];
        await revisit(tester, container);
        expect(find.text('F. Herbert'), findsOneWidget);
        expect(find.text('No authors yet'), findsNothing);
      });

      testWidgets('another account never sees the previous one\'s buckets', (
        tester,
      ) async {
        final repository = FakeRepository()
          ..facets['author|kind|book'] = <FacetBucket>[
            author('F. Herbert', 'ar-1'),
          ];
        final container = await _pump(tester, screen, repository);
        expect(find.text('F. Herbert'), findsOneWidget);

        // The server answers for whoever signs in next.
        repository.facets['author|kind|book'] = <FacetBucket>[
          author('U. Le Guin', 'ar-2'),
        ];
        await revisit(tester, container);
        expect(find.text('U. Le Guin'), findsOneWidget);
        expect(find.text('F. Herbert'), findsNothing);
      });
    });

    testWidgets('a books index asks for books and opens the author page', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..facets['author|kind|book'] = <FacetBucket>[
          const FacetBucket(
            key: '1',
            label: 'F. Herbert',
            count: 2,
            entityPid: 'ar-1',
          ),
        ];
      await _pump(
        tester,
        const MusicIndexScreen(
          dimension: BookDimension.authors,
          domain: BrowseDomain.books,
        ),
        repository,
      );

      expect(repository.facetScopes, <(String, String, String)>[
        ('author', 'kind', 'book'),
      ]);
      expect(find.text('Authors'), findsOneWidget);
      expect(find.text('2 books'), findsOneWidget);
      // A book queues as itself, not as a bucket query, and an author's
      // pin would open the music artist page.
      expect(find.byType(QueueDraggable), findsNothing);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.indexBucketMore(0)),
        findsNothing,
      );

      await tester.tap(find.text('F. Herbert'));
      await tester.pumpAndSettle();

      expect(find.byType(BookBucketScreen), findsOneWidget);
      final router = GoRouter.of(tester.element(find.byType(BookBucketScreen)));
      expect(
        router.routerDelegate.currentConfiguration.uri.path,
        WaxRoute.bookBucket(BookDimension.authors, 'ar-1'),
      );
    });

    testWidgets('a music genre bucket drills tracks only', (tester) async {
      final repository = FakeRepository()
        ..facets['genre'] = <FacetBucket>[
          const FacetBucket(key: '01JZXA', label: 'Ambient', count: 1),
        ]
        ..facetItems['genre 01JZXA'] = <ItemSummary>[_track('Gullwing')];
      await _pump(
        tester,
        const MusicIndexScreen(dimension: MusicDimension.genres),
        repository,
      );

      await tester.tap(find.text('Ambient'));
      await tester.pumpAndSettle();

      expect(find.byType(MusicListingScreen), findsOneWidget);
      final drill = repository.listItemsCalls.singleWhere(
        (call) => call.facet == 'genre',
      );
      expect(drill.facetKey, '01JZXA');
      expect(drill.mediaType, MediaType.music);
    });

    testWidgets('the artist page reads music', (tester) async {
      // An author's books are on their Books page, never under a Music
      // title.
      final repository = FakeRepository()
        ..facetItems['artist 1'] = <ItemSummary>[_track('Gullwing')];
      await _pump(tester, const ArtistScreen(pid: 'ar-1'), repository);

      final drills = repository.listItemsCalls.where(
        (call) => call.facet == 'artist',
      );
      expect(drills, isNotEmpty);
      expect(
        drills.map((call) => call.mediaType),
        everyElement(MediaType.music),
      );
      expect(
        repository.facetScopes.where((scope) => scope.$2 == 'kind'),
        isEmpty,
      );
    });

    testWidgets('a scoped index pages and seeks under its scope', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..facets['author|kind|book'] = <FacetBucket>[
          for (var i = 0; i <= MusicIndexController.pageSize; i++)
            _artist('Author ${i.toString().padLeft(3, '0')}'),
        ];
      final container = await _pump(
        tester,
        const MusicIndexScreen(
          dimension: BookDimension.authors,
          domain: BrowseDomain.books,
        ),
        repository,
      );
      const key = (
        dimension: BookDimension.authors,
        sort: FacetSort.label,
        domain: BrowseDomain.books,
      );
      final notifier = container.read(musicIndexProvider(key).notifier);
      expect(await notifier.loadMore(), isTrue);
      expect(await notifier.anchorAt('a'), isTrue);

      expect(repository.facetScopes, hasLength(3));
      expect(repository.facetScopes, everyElement(('author', 'kind', 'book')));
    });

    testWidgets('a music row drops what its count counted', (tester) async {
      final repository = FakeRepository()
        ..facets['genre'] = <FacetBucket>[
          const FacetBucket(key: '01JZXA', label: 'Ambient', count: 1),
        ];
      await _pump(
        tester,
        const MusicIndexScreen(dimension: MusicDimension.genres),
        repository,
      );

      final drop = tester
          .widget<QueueDraggable>(find.byType(QueueDraggable))
          .drop;
      await drop.resolve();

      final drill = repository.listItemsCalls.last;
      expect(drill.facet, 'genre');
      expect(drill.mediaType, MediaType.music);
    });

    for (final (dimension, wire, title, unknown, empty, failed)
        in <(BookDimension, String, String, String, String, String)>[
          (
            BookDimension.authors,
            'author',
            'Authors',
            'Unknown author',
            'No authors yet',
            'Could not load authors',
          ),
          (
            BookDimension.narrators,
            'narrator',
            'Narrators',
            'No narrator',
            'No narrators yet',
            'Could not load narrators',
          ),
          (
            BookDimension.genres,
            'genre',
            'Genres',
            'No genre',
            'No genres yet',
            'Could not load genres',
          ),
        ]) {
      group('the books ${dimension.segment} index', () {
        final screen = MusicIndexScreen(
          dimension: dimension,
          domain: BrowseDomain.books,
        );
        Future<void> pumpAt(WidgetTester tester, FakeRepository repo) async {
          tester.view.physicalSize = const Size(900, 1200);
          tester.view.devicePixelRatio = 1;
          addTearDown(tester.view.reset);
          await pumpApp(
            tester,
            screen,
            at: WaxRoute.bookIndex(dimension),
            container: appContainer(repo: repo),
          );
        }

        FakeRepository seeded() =>
            FakeRepository()
              ..facets['$wire|kind|book'] = <FacetBucket>[
                const FacetBucket(
                  key: '01JZXK',
                  label: 'Named',
                  count: 1,
                  entityPid: 'ar-01JZXK',
                ),
                const FacetBucket(
                  key: '',
                  label: '[Unknown]',
                  count: 2,
                  unknown: true,
                ),
              ];

        testWidgets('is titled, counts books and names its unknown row', (
          tester,
        ) async {
          await pumpAt(tester, seeded());
          expect(find.text(title), findsWidgets);
          expect(find.text('1 book'), findsOneWidget);
          expect(find.text(unknown), findsOneWidget);
          expect(find.text('[Unknown]'), findsNothing);
        });

        testWidgets('a row opens its page under Books', (tester) async {
          await pumpAt(tester, seeded());
          await tester.tap(find.text('Named'));
          await tester.pumpAndSettle();
          final page = tester.widget<BookBucketScreen>(
            find.byType(BookBucketScreen),
          );
          expect(page.dimension, dimension);
          expect(find.text('Named'), findsWidgets);
        });

        testWidgets('back from a cold link is the books hub', (tester) async {
          await pumpAt(tester, seeded());
          await tester.tap(find.bySemanticsLabel('Back'));
          await tester.pumpAndSettle();
          expect(find.byType(BooksScreen), findsOneWidget);
        });

        testWidgets('empty, it says so in its title alone', (tester) async {
          await pumpAt(
            tester,
            FakeRepository()..facets['$wire|kind|book'] = <FacetBucket>[],
          );
          final state = tester.widget<EmptyState>(find.byType(EmptyState));
          expect(state.title, empty);
          expect(state.message, isNull);
        });

        testWidgets('a failed read says so in its own words', (tester) async {
          await pumpAt(
            tester,
            FakeRepository()
              ..listError = const WaxDeckApiException(
                code: 'transport',
                message: 'network unreachable',
              ),
          );
          expect(find.text(failed), findsOneWidget);
        });
      });
    }

    testWidgets('a books index names its unknown row in words', (tester) async {
      final repository = FakeRepository()
        ..facets['author|kind|book'] = <FacetBucket>[
          const FacetBucket(
            key: '',
            label: '[Unknown Author]',
            count: 1,
            unknown: true,
          ),
        ];
      await _pump(
        tester,
        const MusicIndexScreen(
          dimension: BookDimension.authors,
          domain: BrowseDomain.books,
        ),
        repository,
      );

      expect(find.text('[Unknown Author]'), findsNothing);
      expect(find.text('Unknown author'), findsOneWidget);
    });
  });

  // Last: the faces it loads stay loaded.
  testWidgets('the longest order fits a narrow phone in Spanish', (
    tester,
  ) async {
    await tester.runAsync(loadBundledType);
    tester.view.physicalSize = const Size(320, 700);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(
      tester,
      const MusicIndexScreen(dimension: MusicDimension.albums),
      locale: const Locale('es'),
      container: appContainer(
        repo: _signedIn(listOrders: const {'albums': 'released'})
          ..facets['album'] = <FacetBucket>[
            for (var i = 0; i < 501; i++)
              FacetBucket(
                key: '$i',
                label: 'Grandes éxitos $i',
                count: 17,
                entityPid: 'al-$i',
                artist: 'Orquesta Filarmónica de la Ciudad de México',
                year: 1981,
              ),
          ],
      ),
    );
    expect(tester.takeException(), isNull);
    expect(find.text('Lanzamiento más reciente'), findsOneWidget);
    final count = find.text('500+ álbumes');
    final paragraph = tester.renderObject<RenderParagraph>(
      find.descendant(of: count, matching: find.byType(RichText)),
    );
    expect(
      paragraph.size.width,
      greaterThanOrEqualTo(paragraph.getMaxIntrinsicWidth(double.infinity)),
      reason: 'the count is whole, on one line',
    );
    expect(
      tester.getRect(count).right,
      lessThan(tester.getRect(find.byType(WaxChoice<ListOrder>)).left),
    );
  });
}
