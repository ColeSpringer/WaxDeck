import 'dart:async';
import 'dart:math' as math;
import 'dart:typed_data';

import 'package:flutter/rendering.dart'
    show RenderParagraph, RenderRepaintBoundary;
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/artwork/art_slot.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/books/book_bucket_screen.dart';
import 'package:waxdeck/src/books/book_dimension.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/library/item_kind.dart';
import 'package:waxdeck/src/metadata/artwork_manager.dart';
import 'package:waxdeck/src/metadata/metadata_controller.dart';
import 'package:waxdeck/src/metadata/metadata_form.dart';
import 'package:waxdeck/src/metadata/metadata_screen.dart';
import 'package:waxdeck/src/music/artist_screen.dart';
import 'package:waxdeck/src/music/listing_screen.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/shell/sheet_note.dart';
import 'package:waxdeck/src/uploads/audio_drop_area.dart';
import 'package:waxdeck/src/uploads/file_picker_port.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'scroll_lane.dart';
import 'wax_finders.dart';

/// Hands back one in-memory image whatever is asked for.
class _ImagePicker implements FilePickerPort {
  _ImagePicker(this.image);

  final PickedAudioFile? image;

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
  }) async => image;
}

PickedAudioFile _png({int size = 64}) => PickedAudioFile(
  name: 'cover.png',
  size: size,
  openRead: ([int? start, int? end]) =>
      Stream<List<int>>.value(Uint8List(size)),
);

ProviderContainer _container(FakeRepository repo, {FilePickerPort? picker}) =>
    appContainer(
      repo: repo,
      extra: [filePickerProvider.overrideWithValue(picker)],
    );

/// The metadata screen of [pid] over [container], settled. Unrouted by
/// default, the inverse of [mountApp]; pass `routed: true` for a door the
/// screen takes.
///
/// Tall and narrow: the single-column arrangement puts every section on
/// one scroll, which is what the sections tests reach into.
Future<void> _pump(
  WidgetTester tester,
  ProviderContainer container, {
  String pid = 'tr-1',
  bool routed = false,
}) async {
  tester.view.physicalSize = const Size(800, 3000);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await pumpApp(
    tester,
    MetadataScreen(pid: pid),
    container: container,
    routed: routed,
  );
}

FakeRepository _repo({bool admin = false}) {
  final repo = FakeRepository(
    sessionState: admin
        ? const SessionState(
            authenticated: true,
            user: WaxDeckUser(
              id: 'us-1',
              username: 'admin',
              roles: <String>['admin'],
            ),
          )
        : null,
    items: [testItem('tr-1', title: 'Old Title')],
  );
  repo.itemFieldsByPid['tr-1'] = {
    'title': 'Old Title',
    'artist': 'The Bree Trio',
    'album': 'Prancing Pony Blues',
    'year': '2011',
  };
  return repo;
}

/// A music vocabulary of exactly [fields], for the typed-row tests the
/// default six-field fake does not cover.
MetadataFields _vocabulary(List<String> fields) => MetadataFields(
  kinds: [
    KindFields(
      kind: MediaType.music,
      fields: [
        for (final field in fields) EditableField(name: field, writeBack: true),
      ],
      creditRoles: const [EditableField(name: 'composer', writeBack: true)],
    ),
  ],
  entityTypes: const [],
);

Finder _field(String name) =>
    find.bySemanticsIdentifier(SemanticsIds.metadataField(name));

/// Every message raised to the shell over [container] from here on.
List<ShellMessage> _raised(ProviderContainer container) {
  final raised = <ShellMessage>[];
  final heard = container.listen(shellMessagesProvider, (_, next) {
    if (next != null) raised.add(next);
  });
  addTearDown(heard.close);
  return raised;
}

/// The nearest repaint boundary above [node].
RenderObject _boundaryAbove(RenderObject node) {
  var above = node.parent;
  while (above != null && !above.isRepaintBoundary) {
    above = above.parent;
  }
  return above!;
}

/// Presses the save bar's button and settles.
Future<void> _saveNow(WidgetTester tester) async {
  final save = find.bySemanticsIdentifier(SemanticsIds.metadataSave);
  await tester.ensureVisible(save);
  await tester.pumpAndSettle();
  await tester.tap(save);
  await tester.pumpAndSettle();
}

void main() {
  test('a track or disc total is a named count', () {
    final l10n = AppLocalizationsEn();
    for (final (field, label) in [
      ('track_total', 'Track total'),
      ('disc_total', 'Disc total'),
    ]) {
      expect(
        metadataFieldType(field, MediaType.music),
        MetadataFieldType.count,
      );
      expect(metadataFieldLabel(l10n, field), label);
    }
  });

  testWidgets('the slot grid names every role and what fills it', (
    tester,
  ) async {
    final repo = _repo()
      ..ownArtworkPids.add('tr-1')
      ..artRoles.add(
        const ArtRoleInfo(
          role: 'front',
          format: 'jpeg',
          width: 600,
          height: 600,
        ),
      );
    await _pump(tester, _container(repo));

    for (final slot in ArtSlot.values) {
      expect(
        find.bySemanticsIdentifier(SemanticsIds.artSlot(slot.role)),
        findsOneWidget,
      );
    }
    expect(find.text('jpeg, 600 x 600'), findsOneWidget);
    // The four slots with nothing in them read as empty, not inherited:
    // only the front cover walks the chain.
    expect(find.text('Empty'), findsNWidgets(4));
  });

  group("the save bar on the page's foot", () {
    final bar = find.byType(WaxFootBar);
    Finder contents() =>
        find.bySemanticsIdentifier(SemanticsIds.metadataSaveBar);
    final form = find.descendant(
      of: find.byType(MetadataPane),
      matching: find.byType(SingleChildScrollView),
    );

    /// The window's insets as the engine reports them: the view padding,
    /// a keyboard [keyboard] high, and what it leaves of the padding.
    void engine(
      WidgetTester tester, {
      double left = 0,
      double right = 0,
      double bottom = 0,
      double keyboard = 0,
    }) {
      tester.view
        ..viewPadding = FakeViewPadding(
          left: left,
          right: right,
          bottom: bottom,
        )
        ..viewInsets = FakeViewPadding(bottom: keyboard)
        ..padding = FakeViewPadding(
          left: left,
          right: right,
          bottom: math.max(0, bottom - keyboard),
        );
    }

    testWidgets("its surface reaches the window's edges, its controls and "
        'the form above it clear of the insets', (tester) async {
      engine(tester, left: 40, right: 30, bottom: 20);
      await _pump(tester, _container(_repo()));
      await tester.pumpAndSettle();

      final box = tester.getRect(bar);
      expect((box.left, box.right, box.bottom), (0.0, 800.0, 3000.0));
      final inner = tester.getRect(contents());
      expect((inner.left, inner.right, inner.bottom), (40.0, 770.0, 2980.0));
      final above = tester.getRect(form);
      expect((above.left, above.right, above.bottom), (40.0, 770.0, box.top));
    });

    testWidgets('a keyboard opening and closing through the gesture bar '
        'leaves it on the foot the frame after each step', (tester) async {
      const inset = 30.0;
      engine(tester, bottom: inset);
      await _pump(tester, _container(_repo()));
      await tester.pumpAndSettle();

      for (final keyboard in const <double>[
        2, 18, 40, 120, 300, 120, 40, 18, 7, 2, 0, //
      ]) {
        engine(tester, bottom: inset, keyboard: keyboard);
        await tester.pump();
        expect(
          tester.getRect(bar).bottom,
          3000 - keyboard,
          reason: 'its surface, keyboard $keyboard',
        );
        expect(
          tester.getRect(contents()).bottom,
          3000 - math.max(keyboard, inset),
          reason: 'its controls, keyboard $keyboard',
        );
      }
    });

    testWidgets('a cutout moving to the other side at the same size moves '
        'its controls clear of the new one the frame after', (tester) async {
      engine(tester, left: 40, bottom: 20);
      await _pump(tester, _container(_repo()));
      await tester.pumpAndSettle();
      engine(tester, right: 40, bottom: 20);
      await tester.pump();

      final box = tester.getRect(bar);
      expect((box.left, box.right), (0.0, 800.0));
      final inner = tester.getRect(contents());
      expect((inner.left, inner.right), (0.0, 760.0));
    });
  });

  testWidgets('the origin row is one ink press that opens the sheet', (
    tester,
  ) async {
    await _pump(tester, _container(_repo()));

    final row = find.ancestor(
      of: find.textContaining('Origin: '),
      matching: find.byType(WaxInkTappable),
    );
    expect(row, findsOneWidget);
    await tester.tap(row);
    await tester.pumpAndSettle();
    expect(find.text('Where this came from'), findsOneWidget);
  });

  testWidgets('every slot says where its picture came from', (tester) async {
    // The mark is always on and nothing gates it: a cover a third party
    // supplied names the third party.
    final repo = _repo()
      ..ownArtworkPids.add('tr-1')
      ..artRoles.addAll(const <ArtRoleInfo>[
        ArtRoleInfo(
          role: 'front',
          format: 'jpeg',
          width: 600,
          height: 600,
          source: 'enrichment',
          provider: 'coverartarchive',
          providerName: 'Cover Art Archive',
        ),
        ArtRoleInfo(
          role: 'back',
          format: 'png',
          width: 600,
          height: 600,
          source: 'tag',
        ),
      ]);
    await _pump(tester, _container(repo));

    final source = find.text('Art from Cover Art Archive');
    expect(source, findsOneWidget);
    expect(
      tester.renderObject<RenderParagraph>(source).didExceedMaxLines,
      isFalse,
      reason: 'the slot is narrower than the name',
    );
    expect(find.text('Art from the file'), findsOneWidget);
  });

  testWidgets('each slot draws the picture its read hands out', (tester) async {
    // The front draws the cover a front read answers, inherited here;
    // the back its own slot's picture.
    final repo = _repo()
      ..artworkPids.add('tr-1')
      ..artSource = const ArtSource(source: 'tag', level: 'album')
      ..artRoles.add(
        const ArtRoleInfo(
          role: 'back',
          format: 'png',
          url: '/api/v1/items/tr-1/art?role=back&v=c0ffee',
        ),
      );
    final store = FakeArtworkStore();
    await _pump(
      tester,
      appContainer(
        repo: repo,
        artwork: store,
        extra: [filePickerProvider.overrideWithValue(null)],
      ),
    );

    expect(
      store.requested,
      containsAll(<String>[
        '/api/v1/items/tr-1/art',
        '/api/v1/items/tr-1/art?role=back&v=c0ffee',
      ]),
    );
  });

  testWidgets('an inherited front cover names the rung that answered', (
    tester,
  ) async {
    // The item holds nothing, so the caption describes the picture the
    // chain answered with rather than a slot this item owns.
    final repo = _repo()
      ..artworkPids.add('tr-1')
      ..artSource = const ArtSource(
        source: 'tag',
        level: 'album',
        derived: true,
      );
    await _pump(tester, _container(repo));

    expect(find.text('Inherited'), findsOneWidget);
    // One borrowed-form sentence, not two glued with a separator.
    expect(find.text("Art from a track's file"), findsOneWidget);
  });

  testWidgets('a pinned empty cover is not an empty one', (tester) async {
    // A cover cleared and left pinned refuses every later write and
    // shows nothing. Reading "Empty" there is exactly the confusion the
    // upstream lock report exists to end.
    final repo = _repo()
      ..artRoles.add(const ArtRoleInfo(role: 'front', locked: true));
    await _pump(tester, _container(repo));

    expect(find.text('Pinned, no image'), findsOneWidget);
    expect(find.text('Empty'), findsNWidgets(4));
  });

  testWidgets('an empty slot draws the domain glyph, not initials', (
    tester,
  ) async {
    // Every empty slot drew the item's initials, which for a track
    // called "2morrow (Remix)" was a grid of "2(".
    final repo = _repo();
    repo.itemFieldsByPid['tr-1']!['title'] = '2morrow (Remix)';
    await _pump(tester, _container(repo));

    for (final slot in ArtSlot.values) {
      final tile = find.bySemanticsIdentifier(SemanticsIds.artSlot(slot.role));
      final art = find.descendant(
        of: tile,
        matching: find.byType(ArtworkImage),
      );
      expect(
        find.descendant(of: art, matching: find.byType(WaxIcon)),
        findsOneWidget,
        reason: slot.role,
      );
      expect(
        find.descendant(of: art, matching: find.byType(Text)),
        findsNothing,
        reason: slot.role,
      );
    }
  });

  testWidgets("a book's empty slots draw the book glyph", (tester) async {
    final container = _container(_bookRepo());
    await _pump(tester, container, pid: 'bk-1');

    for (final slot in ArtSlot.values) {
      final art = find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.artSlot(slot.role)),
        matching: find.byType(ArtworkImage),
      );
      expect(
        tester.widget<ArtworkImage>(art).domain,
        WaxDomain.audiobooks,
        reason: slot.role,
      );
    }
  });

  testWidgets('the header names lyrics only; artwork lives on the slots', (
    tester,
  ) async {
    // Upstream overlays an art row on every item holding a cover; the
    // slot tiles already say where each picture came from.
    final repo = _repo()
      ..ownArtworkPids.add('tr-1')
      ..artRoles.add(
        const ArtRoleInfo(
          role: 'front',
          format: 'jpeg',
          width: 600,
          height: 600,
          source: 'tag',
        ),
      )
      ..lyricsByPid['tr-1'] = const LyricsState(
        synced: false,
        source: 'sidecar',
      )
      ..itemProvenance['tr-1'] = const <FieldProvenance>[
        FieldProvenance(field: 'title', source: 'user', locked: true),
        FieldProvenance(field: 'art', source: 'tag', locked: false),
        FieldProvenance(field: 'lyrics', source: 'sidecar', locked: false),
      ];
    await _pump(tester, _container(repo));

    // The slot's own line, and no second one in the header.
    expect(find.text('Art from the file'), findsOneWidget);
    // A cover's sidecar is a folder image; lyrics arrive as an .lrc, and
    // one wording cannot honestly describe both files.
    expect(find.text('Lyrics from an .lrc file'), findsOneWidget);
    // The header tallies nothing.
    expect(find.textContaining(RegExp(r'^\d+ from ')), findsNothing);
    expect(find.text('No recorded sources'), findsNothing);
  });

  testWidgets('the header says how long the item is', (tester) async {
    for (final (pid, mediaType, durationMs, length) in [
      ('tr-1', MediaType.music, 214000, '3:34'),
      ('bk-1', MediaType.audiobook, 36610000, '10:10:10'),
      ('ep-1', MediaType.podcast, 3000000, '50:00'),
      ('tr-1', MediaType.music, 0, null),
    ]) {
      final repo = FakeRepository(
        items: [testItem(pid, mediaType: mediaType, durationMs: durationMs)],
      );
      repo.itemFieldsByPid[pid] = {'title': 'A Title'};
      await _pump(tester, _container(repo), pid: pid);

      expect(
        find.textContaining('Length'),
        length == null ? findsNothing : findsOneWidget,
        reason: '$pid at $durationMs',
      );
      if (length != null) expect(find.text('Length · $length'), findsOneWidget);
    }
  });

  testWidgets('a screen reader hears what the item is in one stop', (
    tester,
  ) async {
    for (final (pid, mediaType, by) in [
      ('tr-1', MediaType.music, 'artist'),
      ('bk-1', MediaType.audiobook, 'author'),
    ]) {
      final repo = FakeRepository(
        items: [testItem(pid, mediaType: mediaType, durationMs: 214000)],
      );
      repo.itemFieldsByPid[pid] = {'title': 'A Title', by: 'Its Maker'};
      await _pump(tester, _container(repo), pid: pid);

      expect(
        tester.getSemantics(find.text('Length · 3:34')),
        isSemantics(label: 'A Title\nIts Maker\nLength · 3:34'),
        reason: pid,
      );
    }
  });

  testWidgets('a header with nothing more to say leaves no gap for it', (
    tester,
  ) async {
    await _pump(tester, _container(_repo(admin: true)));
    final length = tester.getRect(find.textContaining('Length'));
    final origin = tester.getRect(find.textContaining('Origin:'));
    expect(origin.top - length.bottom, lessThan(WaxSpace.s16));
  });

  testWidgets('a source chip says its field, and that it is unsaved', (
    tester,
  ) async {
    await _pump(tester, _container(_repo()));
    final chip = find.descendant(
      of: find.byWidgetPredicate(
        (w) => w is MetadataFieldRow && w.field.name == 'title',
      ),
      matching: find.byType(CodecChip),
    );
    expect(
      tester.getSemantics(chip),
      isSemantics(label: 'Title, the file\'s tags'),
    );
    await tester.enterText(_field('title'), 'New Title');
    await tester.pump();
    expect(
      tester.getSemantics(chip),
      isSemantics(label: 'Title, the file\'s tags, Unsaved'),
    );
  });

  testWidgets('a field read from the file says so', (tester) async {
    // No provenance row is the scan's own value: title, artist, album and
    // year are all filled and untouched.
    await _pump(tester, _container(_repo()));

    expect(find.text('Source unknown'), findsNothing);
    expect(find.text('the file\'s tags'), findsNWidgets(4));
  });

  testWidgets('a phone keeps room to type beside the longest source', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(360, 3000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(
      tester,
      const MetadataScreen(pid: 'tr-1'),
      container: _container(_repo()),
      locale: const Locale('es'),
    );

    expect(find.text('las etiquetas del archivo'), findsNWidgets(4));
    final box = find.ancestor(
      of: _field('title'),
      matching: find.byType(WaxTextField),
    );
    expect(tester.getSize(box).width, greaterThan(120));
  });

  testWidgets('an edited field read from the file marks its chip', (
    tester,
  ) async {
    await _pump(tester, _container(_repo()));
    final tags = find.widgetWithText(CodecChip, 'the file\'s tags');
    expect(
      tester.widgetList<CodecChip>(tags).where((c) => c.emphasis),
      isEmpty,
    );

    await tester.enterText(_field('title'), 'New Title');
    await tester.pump();

    expect(
      tester.widgetList<CodecChip>(tags).where((c) => c.emphasis),
      hasLength(1),
    );
  });

  testWidgets('an empty field says nothing', (tester) async {
    final repo = _repo()..metadataFields = _vocabulary(['title', 'genre']);
    await _pump(tester, _container(repo));

    expect(find.text('the file\'s tags'), findsOneWidget);
    expect(find.text('Source unknown'), findsNothing);
  });

  testWidgets('typing into an empty field shows no chip until it is saved', (
    tester,
  ) async {
    final repo = _repo()..metadataFields = _vocabulary(['title', 'album']);
    repo.itemFieldsByPid['tr-1']!.remove('album');
    await _pump(tester, _container(repo));
    expect(find.text('the file\'s tags'), findsOneWidget);

    await tester.enterText(_field('album'), 'Prancing Pony Blues');
    await tester.pump();

    // The save button's count is the pending cue, not a chip.
    expect(find.text('Save 1 change'), findsOneWidget);
    expect(find.text('the file\'s tags'), findsOneWidget);
  });

  testWidgets("an episode's untouched field names the feed", (tester) async {
    final repo = FakeRepository(
      items: [testItem('ep-1', mediaType: MediaType.podcast)],
    );
    repo.metadataFields = const MetadataFields(
      kinds: [
        KindFields(
          kind: MediaType.podcast,
          fields: [EditableField(name: 'title', writeBack: false)],
        ),
      ],
      entityTypes: [],
    );
    repo.itemFieldsByPid['ep-1'] = {'title': 'An Episode'};
    final container = _container(repo);
    await _pump(tester, container, pid: 'ep-1');

    expect(find.text('the feed'), findsOneWidget);
    expect(find.text('the file\'s tags'), findsNothing);
  });

  testWidgets('a value the clean-up pass rewrote is credited to it', (
    tester,
  ) async {
    final repo = _repo()
      ..metadataFields = _vocabulary(['title', 'genre'])
      ..itemProvenance['tr-1'] = const <FieldProvenance>[
        FieldProvenance(field: 'genre', source: 'normalize', locked: false),
      ];
    repo.itemFieldsByPid['tr-1']!['genre'] = 'Rock';
    await _pump(tester, _container(repo));

    expect(find.text('the clean-up pass'), findsOneWidget);
    expect(find.textContaining(RegExp(r'\d+ from ')), findsNothing);
  });

  testWidgets('switches and identify buttons carry their sentences in tips', (
    tester,
  ) async {
    final l10n = AppLocalizationsEn();
    await _pump(tester, _container(_repo()));

    expect(infoTipHolding(l10n.metadataLockHelp), findsOneWidget);
    // An approval's own locks give way without it.
    expect(infoTipHolding('Overwrites fields somebody locked'), findsOneWidget);
    expect(infoTipHolding(l10n.metadataWriteBackHelp), findsOneWidget);
    expect(infoTipHolding(l10n.artworkLockHelp), findsOneWidget);
    for (final (id, detail) in [
      (SemanticsIds.metadataRematch, l10n.metadataRematchHelp),
      (SemanticsIds.metadataEnrich, l10n.metadataFetchHelp),
    ]) {
      expect(
        tester.widget<WaxButton>(waxControl<WaxButton>(id)).detail,
        detail,
      );
    }
    expect(find.textContaining('Rematch reopens'), findsNothing);
    expect(find.textContaining('Leave empty to remove'), findsNothing);
  });

  testWidgets('a pinned kind is a line of its own, not an edit', (
    tester,
  ) async {
    // An upload imported under a media type its file would not get on
    // its own pins the kind; nobody edited anything.
    final repo = _repo()
      ..itemProvenance['tr-1'] = const <FieldProvenance>[
        FieldProvenance(field: 'kind', source: 'user', locked: true),
        FieldProvenance(field: 'title', source: 'tag', locked: false),
        FieldProvenance(field: 'album', source: 'tag', locked: false),
      ];
    await _pump(tester, _container(repo));

    expect(find.textContaining('hand edit'), findsNothing);
    expect(find.text('Music, pinned'), findsOneWidget);
  });

  testWidgets('a field chip names its producer rather than the wire word', (
    tester,
  ) async {
    // The chip used to print the server's own tokens - `enrichment`,
    // `musicbrainz` - at the reader. The provider is the answer when
    // one supplied the value.
    final repo = _repo()
      ..itemProvenance['tr-1'] = const <FieldProvenance>[
        FieldProvenance(
          field: 'title',
          source: 'enrichment',
          provider: 'musicbrainz',
          providerName: 'MusicBrainz',
          locked: false,
        ),
        FieldProvenance(field: 'artist', source: 'tag', locked: false),
      ];
    await _pump(tester, _container(repo));

    expect(find.text('MusicBrainz'), findsOneWidget);
    // The artist row, and album and year, which no row covers.
    expect(find.text('the file\'s tags'), findsNWidgets(3));
    expect(find.text('enrichment'), findsNothing);
    expect(find.text('musicbrainz'), findsNothing);
  });

  testWidgets('the header states a recorded origin and offers to correct it', (
    tester,
  ) async {
    final repo = _repo()
      ..itemAcquisition['tr-1'] = ItemAcquisition(
        sourceType: 'manual',
        sourceUrl: 'https://feeds.example.test/show/ep-12.mp3',
        acquiredAt: DateTime.utc(2026, 8, 25),
      );
    await _pump(tester, _container(repo));

    expect(
      find.text(
        'Origin: an unnamed source - https://feeds.example.test/show/ep-12.mp3',
      ),
      findsOneWidget,
    );
    expect(find.textContaining('Recorded evidence'), findsNothing);
    // An edit glyph marks the line as correctable, with no sentence.
    final glyph = find.descendant(
      of: find.ancestor(
        of: find.textContaining('Origin: '),
        matching: find.byType(WaxInkTappable),
      ),
      matching: find.byWidgetPredicate(
        (w) => w is WaxIcon && w.glyph == WaxIcons.edit,
      ),
    );
    expect(glyph, findsOneWidget);
    // The glyph says nothing to a screen reader: the row is named by what
    // it does and valued by the line it corrects.
    final node = tester.getSemantics(
      find.bySemanticsIdentifier(SemanticsIds.originEdit),
    );
    expect(node.label, 'Correct the origin');
    expect(
      node.value,
      'Origin: an unnamed source - https://feeds.example.test/show/ep-12.mp3',
    );
  });

  testWidgets('the origin glyph grows with the text it marks', (tester) async {
    tester.platformDispatcher.textScaleFactorTestValue = 2;
    addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
    final repo = _repo()
      ..itemAcquisition['tr-1'] = ItemAcquisition(sourceType: 'rss');
    await _pump(tester, _container(repo));

    final glyph = find.descendant(
      of: find.ancestor(
        of: find.text('Origin: a podcast feed'),
        matching: find.byType(WaxInkTappable),
      ),
      matching: find.byWidgetPredicate(
        (w) => w is WaxIcon && w.glyph == WaxIcons.edit,
      ),
    );
    expect(tester.getSize(glyph), Size.square(WaxType.caption.fontSize! * 2));
  });

  testWidgets('an unconfirmed permission draws the origin as read-only', (
    tester,
  ) async {
    // The server omits mayCurate when the lookup behind it failed, and
    // the pane still renders (only an explicit false forbids). The
    // header must not offer a correction it cannot promise, so it falls
    // back to the read-only wording.
    final repo = _repo()
      ..mayCurateItems = null
      ..itemAcquisition['tr-1'] = ItemAcquisition(sourceType: 'rss');
    await _pump(tester, _container(repo));

    expect(find.text('Origin: a podcast feed'), findsOneWidget);
    expect(find.textContaining('Recorded evidence'), findsNothing);
    expect(
      find.descendant(
        of: find.ancestor(
          of: find.text('Origin: a podcast feed'),
          matching: find.byType(Row),
        ),
        matching: find.byWidgetPredicate(
          (w) => w is WaxIcon && w.glyph == WaxIcons.edit,
        ),
      ),
      findsNothing,
    );
    expect(
      find.ancestor(
        of: find.text('Origin: a podcast feed'),
        matching: find.byType(WaxInkTappable),
      ),
      findsNothing,
    );
    expect(find.bySemanticsIdentifier(SemanticsIds.originEdit), findsNothing);
    // One line, so plain text: a selectable area costs every web frame.
    expect(
      find.ancestor(
        of: find.text('Origin: a podcast feed'),
        matching: find.byType(SelectableRegion),
      ),
      findsNothing,
    );
  });

  testWidgets('an origin with no shareable address still names its kind', (
    tester,
  ) async {
    // The server drops a URL it cannot redact into something safe for
    // everyone who can see the item, so the kind is all that is left.
    final repo = _repo()
      ..itemAcquisition['tr-1'] = ItemAcquisition(
        sourceType: 'rss',
        acquiredAt: DateTime.utc(2026, 8, 25),
      );
    await _pump(tester, _container(repo));

    expect(find.text('Origin: a podcast feed'), findsOneWidget);
  });

  testWidgets('an item with no recorded origin still offers a curator one', (
    tester,
  ) async {
    // Stating an origin is the same write as correcting one, and there
    // is nowhere else to say where a file came from - so the row is
    // drawn, reading as the local file the absent row means.
    await _pump(tester, _container(_repo()));

    expect(find.text('Origin: a local file'), findsOneWidget);
  });

  for (final (type, said) in [
    ('rss', 'a podcast feed'),
    ('youtube', 'YouTube'),
  ]) {
    testWidgets('an episode with no recorded origin came as its show does '
        '($type)', (tester) async {
      final repo = FakeRepository(
        items: [testItem('ep-1', mediaType: MediaType.podcast)],
      );
      repo.itemFieldsByPid['ep-1'] = {'title': 'An Episode'};
      repo.itemSourceTypes['ep-1'] = type;
      await _pump(tester, _container(repo), pid: 'ep-1');

      expect(find.text('Origin: $said'), findsOneWidget);
    });
  }

  testWidgets('no origin and no curate permission draws no origin line', (
    tester,
  ) async {
    await _pump(tester, _container(_repo()..mayCurateItems = null));

    expect(find.textContaining('Origin: '), findsNothing);
  });

  testWidgets('the origin sheet states under the address that it is redacted', (
    tester,
  ) async {
    final repo = _repo()
      ..itemAcquisition['tr-1'] = ItemAcquisition(
        sourceType: 'manual',
        sourceUrl: 'https://feeds.example.test/ep-1.mp3',
      );
    await _pump(tester, _container(repo));

    await tester.tap(find.textContaining('Origin: '));
    await tester.pumpAndSettle();

    expect(
      find.text(AppLocalizationsEn().metadataOriginUrlHelp),
      findsOneWidget,
    );
  });

  testWidgets(
    'nothing on the origin sheet lies under its scrollbar in a '
    'short window',
    (tester) async {
      final repo = _repo()
        ..itemAcquisition['tr-1'] = ItemAcquisition(sourceType: 'manual');
      await _pump(tester, _container(repo));
      await tester.tap(find.textContaining('Origin: '));
      await tester.pumpAndSettle();
      tester.view.physicalSize = const Size(1280, 400);
      await tester.pumpAndSettle();

      expect(find.bySemanticsIdentifier(SemanticsIds.originSheet), findsOne);
      expectScrollLanesClear(tester, 'the origin sheet');
    },
    variant: const TargetPlatformVariant(<TargetPlatform>{
      TargetPlatform.linux,
    }),
  );

  testWidgets('correcting the origin sends every column as it stands', (
    tester,
  ) async {
    final repo = _repo()
      ..itemAcquisition['tr-1'] = ItemAcquisition(
        sourceType: 'manual',
        sourceUrl: 'https://wrong.example.test/ep-99.mp3',
        sourceId: 'ep-99',
      );
    final container = _container(repo);
    await _pump(tester, container);

    await tester.tap(
      find.text(
        'Origin: an unnamed source - https://wrong.example.test/ep-99.mp3',
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('Where this came from'), findsOneWidget);

    // Retype the address and empty the identifier: an absent column is
    // cleared, which is what makes lowering a wrong value possible.
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.originUrl),
      'https://right.example.test/ep-1.mp3',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.originId),
      '',
    );
    await tester.tap(find.text('Podcast feed'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.originSave));
    await tester.pumpAndSettle();

    expect(repo.setItemAcquisitionCalls, hasLength(1));
    final sent = repo.setItemAcquisitionCalls.single;
    expect(sent.sourceType, 'rss');
    expect(sent.sourceUrl, 'https://right.example.test/ep-1.mp3');
    expect(sent.sourceId, isNull);
    expect(sent.writeBack, isFalse);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Origin updated',
    );
  });

  testWidgets('an untouched address is left alone rather than resent', (
    tester,
  ) async {
    // The read redacts, so the box holds what the server was willing to
    // show and not what it stored. Resending that would replace a
    // ?v=XYZ with the truncated form - and with write-back on, in the
    // file's tags too. Only a typed change is authoritative.
    final repo = _repo()
      ..itemAcquisition['tr-1'] = ItemAcquisition(
        sourceType: 'youtube',
        sourceUrl: 'https://www.youtube.test/watch',
        sourceId: 'XYZ',
      );
    await _pump(tester, _container(repo));

    await tester.tap(
      find.text('Origin: YouTube - https://www.youtube.test/watch'),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.originProvider),
      'waxtap',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.originSave));
    await tester.pumpAndSettle();

    expect(repo.setItemAcquisitionCalls.single.sourceUrl, isNull);
    expect(repo.setItemAcquisitionCalls.single.provider, 'waxtap');
  });

  testWidgets('emptying the address box is how it comes off', (tester) async {
    final repo = _repo()
      ..itemAcquisition['tr-1'] = ItemAcquisition(
        sourceType: 'rss',
        sourceUrl: 'https://feeds.example.test/ep.mp3',
      );
    await _pump(tester, _container(repo));

    await tester.tap(
      find.text('Origin: a podcast feed - https://feeds.example.test/ep.mp3'),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.originUrl),
      '',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.originSave));
    await tester.pumpAndSettle();

    expect(repo.setItemAcquisitionCalls.single.sourceUrl, '');
  });

  testWidgets('the origin sheet can take the row off entirely', (tester) async {
    final repo = _repo()
      ..itemAcquisition['tr-1'] = ItemAcquisition(sourceType: 'rss');
    final container = _container(repo);
    await _pump(tester, container);

    await tester.tap(find.text('Origin: a podcast feed'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.originClear));
    await tester.pumpAndSettle();

    expect(repo.clearItemAcquisitionCalls, hasLength(1));
    expect(repo.setItemAcquisitionCalls, isEmpty);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Origin removed',
    );
  });

  testWidgets('an origin removed from the catalog alone keeps the file on '
      'the bell until the tags are written', (tester) async {
    final repo = _repo(admin: true)
      ..itemAcquisition['tr-1'] = ItemAcquisition(sourceType: 'rss')
      ..clearItemAcquisitionFailures = const [
        WriteBackFailure(
          filePid: 'f-1',
          path: 'a.flac',
          reason: 'permission denied',
        ),
      ];
    final container = _container(repo);
    await container.read(authControllerProvider.future);
    await _pump(tester, container);
    final raised = _raised(container);
    Future<void> clear(String origin) async {
      await tester.tap(find.text(origin));
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.originWriteBack),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.originClear));
      await tester.pumpAndSettle();
    }

    await clear('Origin: a podcast feed');
    expect(raised.map(shellMessageText), [
      'Origin removed',
      'Saved, but some files kept their old tags.',
    ]);
    expect(reportedOnBell(container), [
      'Saved, but some files kept their old tags.\n'
          'Old Title: Where this came from\n'
          'a.flac: permission denied',
    ]);

    // The catalog holds no origin any more, and the file still does.
    repo.clearItemAcquisitionFailures = const [];
    await clear('Origin: a local file');
    expect(repo.clearItemAcquisitionCalls.map((c) => c.writeBack), [
      true,
      true,
    ]);
    expect(reportedOnBell(container), isEmpty);
  });

  testWidgets('an embedded lyric is not called art', (tester) async {
    // The art mark for `tag` says "Art from the file"; a lyric that
    // arrived the same way needs its own sentence, not that one.
    final repo = _repo()
      ..lyricsByPid['tr-1'] = const LyricsState(synced: false, source: 'tag')
      ..itemProvenance['tr-1'] = const <FieldProvenance>[
        FieldProvenance(field: 'lyrics', source: 'tag', locked: false),
      ];
    await _pump(tester, _container(repo));

    expect(find.text('Lyrics from the file'), findsOneWidget);
    expect(find.text('Art from the file'), findsNothing);
  });

  testWidgets('lyrics a provider supplied name it', (tester) async {
    final repo = _repo()
      ..lyricsByPid['tr-1'] = const LyricsState(
        synced: true,
        source: 'enrichment',
      )
      ..itemProvenance['tr-1'] = const <FieldProvenance>[
        FieldProvenance(
          field: 'lyrics',
          source: 'enrichment',
          provider: 'lrclib',
          providerName: 'LRCLIB',
          locked: false,
        ),
      ];
    await _pump(tester, _container(repo));

    expect(find.text('Lyrics from LRCLIB'), findsOneWidget);
  });

  testWidgets('a lock-only artifact row states no source', (tester) async {
    // Upstream keeps a row for an art or lyrics field locked with
    // nothing behind it, and the lock writers invent a source: the
    // curation paths stamp "user", `waxbin lock <pid> art` stamps
    // "tag". Neither knows where anything came from, and there is no
    // artwork here to have come from anywhere.
    final repo = _repo()
      ..itemProvenance['tr-1'] = const <FieldProvenance>[
        FieldProvenance(field: 'art', source: 'tag', locked: true),
        FieldProvenance(field: 'lyrics', source: 'user', locked: true),
      ];
    await _pump(tester, _container(repo));

    expect(find.text('Art from the file'), findsNothing);
    expect(find.text('Lyrics set by hand'), findsNothing);
  });

  testWidgets('a front cover the item does not own reads as inherited', (
    tester,
  ) async {
    final repo = _repo()..artworkPids.add('tr-1');
    await _pump(tester, _container(repo));

    expect(find.text('Inherited'), findsOneWidget);
    // And there is nothing of its own to clear: an inherited cover
    // belongs to the album, which is not edited from here.
    expect(
      tester
          .widgetList<WaxIconButton>(find.byType(WaxIconButton))
          .firstWhere((b) => b.label == 'Clear the front cover')
          .onPressed,
      isNull,
    );
  });

  testWidgets('picking an image writes the slot it was picked for', (
    tester,
  ) async {
    final repo = _repo();
    final container = _container(repo, picker: _ImagePicker(_png()));
    // Routed, as the app pumps it: an unrouted screen reads as a sheet.
    await _pump(tester, container, routed: true);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.artSlotSet('booklet')),
    );
    await tester.pumpAndSettle();

    expect(repo.setItemArtworkCalls, hasLength(1));
    expect(repo.setItemArtworkCalls.single.role, 'booklet');
    expect(repo.setItemArtworkCalls.single.bytes, 64);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Booklet replaced',
    );
  });

  testWidgets('a cover picked with Write tags to files on is embedded', (
    tester,
  ) async {
    final repo = _repo();
    final container = _container(repo, picker: _ImagePicker(_png()));
    await _pump(tester, container);

    final writeBack = find.bySemanticsIdentifier(
      SemanticsIds.metadataWriteback,
    );
    await tester.ensureVisible(writeBack);
    await tester.pumpAndSettle();
    await tester.tap(writeBack);
    await tester.pumpAndSettle();
    for (final role in ['front', 'booklet']) {
      final set = find.bySemanticsIdentifier(SemanticsIds.artSlotSet(role));
      await tester.ensureVisible(set);
      await tester.pumpAndSettle();
      await tester.tap(set);
      await tester.pumpAndSettle();
    }

    // The front cover is what a file embeds; the other slots are the
    // catalog's alone.
    expect(repo.setItemArtworkCalls.map((c) => (c.role, c.writeBack)), [
      ('front', true),
      ('booklet', false),
    ]);
  });

  testWidgets('the save bar names the tag a file would not take', (
    tester,
  ) async {
    await pumpApp(
      tester,
      MetadataSaveBar(
        count: 0,
        busy: false,
        onSave: () {},
        writeBackFailures: const [
          WriteBackFailure(
            filePid: 'fl-1',
            path: 'b.mp3',
            key: 'TCMP',
            reason: 'not a custom tag',
          ),
          WriteBackFailure(filePid: 'fl-2', path: 'c.flac', reason: 'denied'),
        ],
      ),
      routed: false,
    );

    expect(find.text('b.mp3 (TCMP): not a custom tag'), findsOneWidget);
    expect(find.text('c.flac: denied'), findsOneWidget);
  });

  testWidgets('a cover the file would not take says so', (tester) async {
    final repo = _repo()
      ..setItemArtworkFailures = const [
        WriteBackFailure(filePid: 'f-1', reason: 'read-only file'),
      ];
    final container = _container(repo, picker: _ImagePicker(_png()));
    // Routed, as the app pumps it: an unrouted screen reads as a sheet.
    await _pump(tester, container, routed: true);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.artSlotSet('booklet')),
    );
    await tester.pumpAndSettle();

    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      "Booklet replaced, but the file's tags could not be updated",
    );
  });

  testWidgets('a cover nothing could measure says so rather than nothing', (
    tester,
  ) async {
    // Zero is the catalog saying it never measured this picture - an
    // exotic container it has no decoder for. A row that just reads
    // "tiff" cannot be told from one whose numbers were left out.
    final repo = _repo()
      ..ownArtworkPids.add('tr-1')
      ..artRoles.add(const ArtRoleInfo(role: 'front', format: 'tiff'));
    await _pump(tester, _container(repo));

    expect(find.text('tiff, Size unknown'), findsOneWidget);
  });

  testWidgets('an image over the endpoint ceiling is refused before upload', (
    tester,
  ) async {
    final repo = _repo();
    final container = _container(
      repo,
      picker: _ImagePicker(
        PickedAudioFile(
          name: 'huge.png',
          size: kArtworkMaxBytes + 1,
          openRead: ([int? start, int? end]) => const Stream<List<int>>.empty(),
        ),
      ),
    );
    // Routed, as the app pumps it: an unrouted screen reads as a sheet.
    await _pump(tester, container, routed: true);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.artSlotSet('front')),
    );
    await tester.pumpAndSettle();

    expect(repo.setItemArtworkCalls, isEmpty);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'huge.png is larger than the 16 MB an image may be',
    );
  });

  testWidgets('a picked image that cannot be read says so, and the slot '
      'takes a press again', (tester) async {
    final repo = _repo();
    final container = _container(
      repo,
      picker: _ImagePicker(
        PickedAudioFile(
          name: 'cover.png',
          size: 64,
          // As the platform refuses a file the account may not read, or
          // one on a share that went away.
          openRead: ([int? start, int? end]) =>
              Stream<List<int>>.error(Exception('denied')),
        ),
      ),
    );
    // Routed, as the app pumps it: an unrouted screen reads as a sheet.
    await _pump(tester, container, routed: true);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.artSlotSet('front')),
    );
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.setItemArtworkCalls, isEmpty);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'cover.png could not be read',
    );
    expect(
      tester
          .widget<WaxIconButton>(
            waxControl<WaxIconButton>(SemanticsIds.artSlotSet('front')),
          )
          .onPressed,
      isNotNull,
    );
  });

  testWidgets('a slot says nothing of what it holds until that is read, and '
      'its buttons stay where they were', (tester) async {
    final held = Completer<void>();
    final repo = _repo()
      ..artRoles.add(
        const ArtRoleInfo(
          role: 'back',
          format: 'jpeg',
          width: 600,
          height: 600,
        ),
      )
      ..artRolesGates['tr-1'] = held;
    await _pump(tester, _container(repo));
    final set = find.bySemanticsIdentifier(SemanticsIds.artSlotSet('disc'));
    final art = find.descendant(
      of: find.bySemanticsIdentifier(SemanticsIds.artSlot('back')),
      matching: find.byType(ArtworkImage),
    );

    expect(find.text('Empty'), findsNothing);
    expect(tester.widget<ArtworkImage>(art).semanticLabel, 'Back cover');
    final before = tester.getRect(set);

    held.complete();
    await tester.pumpAndSettle();
    expect(find.text('jpeg, 600 x 600'), findsOneWidget);
    expect(find.text('Empty'), findsNWidgets(4));
    expect(
      tester.widget<ArtworkImage>(art).semanticLabel,
      'Back cover: jpeg, 600 x 600',
    );
    expect(tester.getRect(set), before);
  });

  testWidgets('slots that could not be read say nothing of what they hold', (
    tester,
  ) async {
    final repo = _repo()
      ..artRoles.add(
        const ArtRoleInfo(
          role: 'back',
          format: 'jpeg',
          width: 600,
          height: 600,
        ),
      )
      ..artRolesErrors['tr-1'] = const WaxDeckApiException(
        code: 'forbidden',
        message: 'no',
        statusCode: 403,
      );
    await _pump(tester, _container(repo));

    expect(find.text(AppLocalizationsEn().artworkSlotsUnreadable), findsOne);
    expect(find.text('Empty'), findsNothing);
  });

  testWidgets('clearing a slot confirms first', (tester) async {
    final repo = _repo()
      ..artRoles.add(const ArtRoleInfo(role: 'disc', format: 'png'));
    await _pump(tester, _container(repo));

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.artSlotClear('disc')),
    );
    await tester.pumpAndSettle();
    // A misclick through the dialog is not a delete.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmAccept));
    await tester.pumpAndSettle();
    expect(repo.clearItemArtworkCalls, isEmpty);

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.confirmField),
      'clear',
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmAccept));
    await tester.pumpAndSettle();

    expect(repo.clearItemArtworkCalls, hasLength(1));
    expect(repo.clearItemArtworkCalls.single.role, 'disc');
  });

  testWidgets('entity links open the three entities behind an item', (
    tester,
  ) async {
    final repo = _repo();
    repo.metadataEntityPids['tr-1'] = (
      artistPid: 'ar-01JZX5N8QW3F4V9T2B7KDBREE1',
      albumPid: 'al-01JZX5N8QW3F4V9T2B7KDBLUES',
      releaseGroupPid: 'rg-01JZX5N8QW3F4V9T2B7KDBWORK',
    );
    await _pump(tester, _container(repo), routed: true);

    expect(find.text('Open artist'), findsOneWidget);
    expect(find.text('Open album'), findsOneWidget);
    expect(find.text('Open release group'), findsOneWidget);

    // Pushed like a search hit's entity door, so the editor stays
    // underneath to come back to.
    await tester.tap(find.text('Open artist'));
    await tester.pumpAndSettle();
    expect(find.byType(MetadataScreen), findsNothing);
  });

  testWidgets('the release-group door opens its bucket listing', (
    tester,
  ) async {
    final repo = _repo();
    repo.metadataEntityPids['tr-1'] = (
      artistPid: null,
      albumPid: null,
      releaseGroupPid: 'rg-01JZX5N8QW3F4V9T2B7KDBWORK',
    );
    await _pump(tester, _container(repo), routed: true);

    // Alone: the outer gate opens on any one of the three.
    expect(find.text('Open artist'), findsNothing);
    final door = find.bySemanticsIdentifier(
      SemanticsIds.metadataOpenReleaseGroup,
    );
    expect(door, findsOneWidget);

    await tester.tap(door);
    await tester.pumpAndSettle();
    expect(find.byType(MetadataScreen), findsNothing);
  });

  for (final (mediaType, domain) in <(MediaType, BrowseDomain)>[
    (MediaType.music, BrowseDomain.music),
    (MediaType.audiobook, BrowseDomain.wholeLibrary),
  ]) {
    testWidgets('the release-group door of an item opens the listing its '
        'medium allows (${mediaType.wireName})', (tester) async {
      final repo = _repo();
      repo.libraryItems
        ..clear()
        ..add(testItem('tr-1', title: 'Old Title', mediaType: mediaType));
      repo.metadataEntityPids['tr-1'] = (
        artistPid: null,
        albumPid: null,
        releaseGroupPid: 'rg-01JZX5N8QW3F4V9T2B7KDBWORK',
      );
      await _pump(tester, _container(repo), routed: true);

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.metadataOpenReleaseGroup),
      );
      await tester.pumpAndSettle();
      expect(
        tester
            .widget<MusicListingScreen>(find.byType(MusicListingScreen))
            .domain,
        domain,
      );
    });
  }

  testWidgets('the artist door of a book opens its author in Books', (
    tester,
  ) async {
    const author = 'ar-01JZX5N8QW3F4V9T2B7KDAUTHR';
    final repo = _repo();
    repo.libraryItems
      ..clear()
      ..add(
        testItem('tr-1', title: 'Old Title', mediaType: MediaType.audiobook),
      );
    repo.metadataEntityPids['tr-1'] = (
      artistPid: author,
      albumPid: null,
      releaseGroupPid: null,
    );
    await _pump(tester, _container(repo), routed: true);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.metadataOpenArtist),
    );
    await tester.pumpAndSettle();
    final bucket = tester.widget<BookBucketScreen>(
      find.byType(BookBucketScreen),
    );
    expect(bucket.dimension, BookDimension.authors);
    expect(bucket.segment, author);
    expect(find.byType(ArtistScreen), findsNothing);
  });

  testWidgets('the artist door of a track opens the artist page', (
    tester,
  ) async {
    const artist = 'ar-01JZX5N8QW3F4V9T2B7KDBREE1';
    final repo = _repo();
    repo.metadataEntityPids['tr-1'] = (
      artistPid: artist,
      albumPid: null,
      releaseGroupPid: null,
    );
    await _pump(tester, _container(repo), routed: true);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.metadataOpenArtist),
    );
    await tester.pumpAndSettle();
    expect(tester.widget<ArtistScreen>(find.byType(ArtistScreen)).pid, artist);
    expect(find.byType(BookBucketScreen), findsNothing);
  });

  testWidgets('no entity doors without pids to open', (tester) async {
    await _pump(tester, _container(_repo()), routed: true);
    expect(find.text('Open artist'), findsNothing);
    expect(find.text('Open album'), findsNothing);
    expect(find.text('Open release group'), findsNothing);
  });

  testWidgets('a scroll repaints none of the form sections', (tester) async {
    // Short enough that the form scrolls.
    tester.view.physicalSize = const Size(800, 900);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(
      tester,
      const MetadataScreen(pid: 'tr-1'),
      container: _container(_repo()),
    );
    final pane = find.byType(MetadataPane);
    final headers = find
        .descendant(of: pane, matching: find.byType(SectionHeader))
        .evaluate()
        .toList();
    final sections = {
      for (final header in headers) _boundaryAbove(header.renderObject!),
    };
    expect(sections, everyElement(isA<RenderRepaintBoundary>()));
    // One boundary per section, not one around the whole form.
    expect(sections, hasLength(headers.length));
    final boundaries = sections.cast<RenderRepaintBoundary>();
    final together = [for (final b in boundaries) b.debugSymmetricPaintCount];
    final apart = [for (final b in boundaries) b.debugAsymmetricPaintCount];

    final position = tester
        .state<ScrollableState>(
          find.descendant(of: pane, matching: find.byType(Scrollable)).first,
        )
        .position;
    expect(position.maxScrollExtent, greaterThan(200));
    position.jumpTo(200);
    await tester.pump();

    // The scroll painted the viewport, which reused every section's
    // layer; a section painted with it would count as painted together.
    expect(position.pixels, 200);
    expect([for (final b in boundaries) b.debugSymmetricPaintCount], together);
    final after = [for (final b in boundaries) b.debugAsymmetricPaintCount];
    for (var i = 0; i < after.length; i++) {
      expect(after[i], greaterThan(apart[i]));
    }
  });

  group('typing in a field', () {
    Future<Finder> focused(WidgetTester tester) async {
      await _pump(tester, _container(_repo()));
      final title = find.descendant(
        of: _field('title'),
        matching: find.byType(EditableText),
      );
      // Focus first, so the recorded edit is the keystroke alone.
      await tester.showKeyboard(title);
      await tester.pump();
      return title;
    }

    /// The widgets rebuilt by [edit] and the frame that follows it.
    Future<List<Widget>> rebuiltBy(
      WidgetTester tester,
      Future<void> Function() edit,
    ) async {
      final rebuilt = <Widget>[];
      debugOnRebuildDirtyWidget = (element, _) => rebuilt.add(element.widget);
      addTearDown(() => debugOnRebuildDirtyWidget = null);
      await edit();
      await tester.pump();
      debugOnRebuildDirtyWidget = null;
      return rebuilt;
    }

    testWidgets('a keystroke rebuilds one row', (tester) async {
      final title = await focused(tester);
      final rebuilt = await rebuiltBy(
        tester,
        () => tester.enterText(title, 'Old Titles'),
      );

      // Its own row and the save bar, whose count moved.
      expect(rebuilt.whereType<MetadataSaveBar>(), isNotEmpty);
      expect(
        {
          for (final field in rebuilt.whereType<WaxTextField>())
            field.semanticsId,
        },
        {SemanticsIds.metadataField('title')},
      );
      // Nothing around the row: not the pane, its sections, or the
      // other rows.
      expect(rebuilt.whereType<MetadataPane>(), isEmpty);
      expect(rebuilt.whereType<MetadataCreditsSection>(), isEmpty);
      expect(rebuilt.whereType<MetadataTagsSection>(), isEmpty);
      expect(rebuilt.whereType<ArtworkManager>(), isEmpty);
      expect(rebuilt.whereType<SectionHeader>(), isEmpty);
    });

    testWidgets('a caret move rebuilds nothing', (tester) async {
      await focused(tester);
      final rebuilt = await rebuiltBy(
        tester,
        () async => tester.testTextInput.updateEditingValue(
          const TextEditingValue(
            text: 'Old Title',
            selection: TextSelection.collapsed(offset: 3),
          ),
        ),
      );

      expect(rebuilt.whereType<MetadataSaveBar>(), isEmpty);
      expect(rebuilt.whereType<WaxTextField>(), isEmpty);
      expect(rebuilt.whereType<MetadataPane>(), isEmpty);
    });
  });

  testWidgets('builds the field form from the kind vocabulary', (tester) async {
    await _pump(tester, _container(_repo()));

    // The fake vocabulary defines exactly these music fields.
    for (final field in [
      'title',
      'artist',
      'album',
      'year',
      'album_artist',
      'track_no',
    ]) {
      expect(_field(field), findsOneWidget);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.fieldLock(field)),
        findsOneWidget,
      );
    }
    expect(
      tester
          .widget<TextField>(
            find.descendant(
              of: _field('title'),
              matching: find.byType(TextField),
            ),
          )
          .controller
          ?.text,
      'Old Title',
    );
  });

  testWidgets('save sends only the dirty fields', (tester) async {
    final repo = _repo();
    await _pump(tester, _container(repo));

    await tester.enterText(_field('title'), 'Neon Meridian');
    await tester.pump();
    final save = find.bySemanticsIdentifier(SemanticsIds.metadataSave);
    await tester.ensureVisible(save);
    await tester.pumpAndSettle();
    await tester.tap(save);
    await tester.pumpAndSettle();

    expect(repo.editItemMetadataCalls, hasLength(1));
    expect(repo.editItemMetadataCalls.single.fields, {
      'title': 'Neon Meridian',
    });
    expect(repo.editItemMetadataCalls.single.writeBack, isFalse);
  });

  testWidgets('the lock toggle calls setItemLocks', (tester) async {
    final repo = _repo();
    await _pump(tester, _container(repo));

    final lock = find.bySemanticsIdentifier(SemanticsIds.fieldLock('album'));
    await tester.ensureVisible(lock);
    await tester.pumpAndSettle();
    await tester.tap(lock);
    await tester.pumpAndSettle();

    expect(repo.setItemLocksCalls, hasLength(1));
    expect(repo.setItemLocksCalls.single.fields, ['album']);
    expect(repo.setItemLocksCalls.single.locked, isTrue);
    expect(repo.lockedFieldsByPid['tr-1'], contains('album'));
  });

  for (final (first, saved) in [('typed', true), ('locked', false)]) {
    testWidgets('a field $first first and ${saved ? 'locked' : 'typed'} after '
        '${saved ? 'saves' : 'is refused'}', (tester) async {
      final repo = _repo();
      await _pump(tester, _container(repo));
      final lock = find.bySemanticsIdentifier(SemanticsIds.fieldLock('title'));
      Future<void> type() async {
        await tester.enterText(_field('title'), 'Neon Meridian');
        await tester.pump();
      }

      if (saved) await type();
      await tester.ensureVisible(lock);
      await tester.pumpAndSettle();
      await tester.tap(lock);
      await tester.pumpAndSettle();
      if (!saved) await type();
      final save = find.bySemanticsIdentifier(SemanticsIds.metadataSave);
      await tester.ensureVisible(save);
      await tester.pumpAndSettle();
      await tester.tap(save);
      await tester.pumpAndSettle();

      expect(repo.commitCalls.single.commit.force, saved);
      expect(
        repo.itemFieldsByPid['tr-1']?['title'],
        saved ? 'Neon Meridian' : 'Old Title',
      );
    });
  }

  testWidgets("a lock put beside what is typed stays through a save that "
      'locks nothing', (tester) async {
    final repo = _repo();
    await _pump(tester, _container(repo));
    await tester.enterText(_field('title'), 'Neon Meridian');
    await tester.enterText(_field('album'), 'Meridian');
    await tester.pump();
    for (final control in [
      SemanticsIds.fieldLock('title'),
      SemanticsIds.metadataLock,
      SemanticsIds.metadataSave,
    ]) {
      final at = find.bySemanticsIdentifier(control);
      await tester.ensureVisible(at);
      await tester.pumpAndSettle();
      await tester.tap(at);
      await tester.pumpAndSettle();
    }

    final sent = repo.commitCalls.single.commit;
    expect((sent.force, sent.lock), (true, false));
    expect(repo.itemFieldsByPid['tr-1']?['title'], 'Neon Meridian');
    expect(repo.lockedFieldsByPid['tr-1'], {'title'});
  });

  testWidgets('the unofficial switch stages; the save commits', (tester) async {
    final repo = _repo();
    await _pump(tester, _container(repo));

    final unofficial = find.bySemanticsIdentifier(
      SemanticsIds.unofficialSwitch,
    );
    await tester.ensureVisible(unofficial);
    await tester.pumpAndSettle();
    await tester.tap(unofficial);
    await tester.pumpAndSettle();

    // Staged, not sent: the save bar is the only thing that writes.
    expect(repo.setReleaseStatusCalls, isEmpty);

    final save = find.bySemanticsIdentifier(SemanticsIds.metadataSave);
    await tester.ensureVisible(save);
    await tester.pumpAndSettle();
    await tester.tap(save);
    await tester.pumpAndSettle();

    expect(repo.setReleaseStatusCalls, hasLength(1));
    expect(repo.setReleaseStatusCalls.single.unofficial, isTrue);
    expect(repo.unofficialPids, contains('tr-1'));
  });

  testWidgets('a locked-field rejection hints at force', (tester) async {
    final repo = _repo();
    repo.lockedFieldsByPid['tr-1'] = {'title'};
    final container = _container(repo);
    await _pump(tester, container);

    await tester.enterText(_field('title'), 'Neon Meridian');
    await tester.pump();
    final save = find.bySemanticsIdentifier(SemanticsIds.metadataSave);
    await tester.ensureVisible(save);
    await tester.pumpAndSettle();
    await tester.tap(save);
    await tester.pumpAndSettle();

    // The server's own sentence names the field that refused; the app
    // adds the switch that overrides it.
    expect(
      find.descendant(
        of: find.byType(SheetNote),
        matching: find.text(
          'field locked. Check "Force" to overwrite locked fields.',
        ),
      ),
      findsOneWidget,
    );
    expect(container.read(shellMessagesProvider), isNull);
  });

  testWidgets('a save refused once the editor has gone says so where the '
      'visitor is', (tester) async {
    final repo = _repo()..editItemMetadataGate = Completer<void>();
    repo.lockedFieldsByPid['tr-1'] = {'title'};
    final container = _container(repo);
    await _pump(tester, container);
    await tester.enterText(_field('title'), 'Neon Meridian');
    await tester.pump();
    final save = find.bySemanticsIdentifier(SemanticsIds.metadataSave);
    await tester.ensureVisible(save);
    await tester.pumpAndSettle();
    await tester.tap(save);
    await tester.pump();
    final raised = _raised(container);

    await leaveScreen(tester, container);
    repo.editItemMetadataGate!.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(raised.map(shellMessageText), [
      'field locked. Check "Force" to overwrite locked fields.',
    ]);
  });

  for (final (what, failures, said, reported)
      in <(String, List<WriteBackFailure>, String, bool)>[
        ('replaced', const [], 'Booklet replaced', false),
        (
          'its file would not take',
          const [WriteBackFailure(filePid: 'f-1', reason: 'read-only file')],
          "Booklet replaced, but the file's tags could not be updated",
          true,
        ),
      ]) {
    testWidgets('an image $what once the editor was left is '
        '${reported ? 'on the bell' : 'an answer'}', (tester) async {
      final repo = _repo(admin: true)
        ..setItemArtworkFailures = failures
        ..setItemArtworkGate = Completer<void>();
      final container = _container(repo, picker: _ImagePicker(_png()));
      await container.read(authControllerProvider.future);
      await _pump(tester, container);
      final raised = _raised(container);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.artSlotSet('booklet')),
      );
      await tester.pump();
      await tester.pump();

      await leaveScreen(tester, container);
      repo.setItemArtworkGate!.complete();
      await tester.pumpAndSettle();

      expect(raised.map(shellMessageText), [said]);
      expect(
        reportedOnBell(container),
        reported ? ['$said\nOld Title\nf-1: read-only file'] : isEmpty,
      );
    });
  }

  for (final (result, said, reported) in [
    (const EnrichItemResult(), 'Nothing to fetch', false),
    (
      const EnrichItemResult(skipped: ['lyrics: no provider']),
      'Skipped: lyrics: no provider',
      true,
    ),
  ]) {
    testWidgets('a fetch that ends in "$said" once the editor was left is '
        '${reported ? 'on the bell' : 'an answer'}', (tester) async {
      final repo = _repo(admin: true)
        ..enrichPreview = const EnrichPreview(
          fields: [
            EnrichFieldProposal(
              name: 'genre',
              proposed: 'Jazz',
              provider: 'listenfake',
            ),
          ],
        )
        ..enrichItemResult = result
        ..enrichItemGate = Completer<void>();
      final container = _container(repo);
      await container.read(authControllerProvider.future);
      await _pump(tester, container);
      final raised = _raised(container);
      final enrich = find.bySemanticsIdentifier(SemanticsIds.metadataEnrich);
      await tester.ensureVisible(enrich);
      await tester.pumpAndSettle();
      await tester.tap(enrich);
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.enrichPreviewApply),
      );
      for (var i = 0; i < 10; i++) {
        await tester.pump(const Duration(milliseconds: 100));
      }

      await leaveScreen(tester, container);
      repo.enrichItemGate!.complete();
      await tester.pumpAndSettle();

      expect(raised.map(shellMessageText), [said]);
      expect(reportedOnBell(container), reported ? [said] : isEmpty);
    });
  }

  testWidgets('what a fetch failed at is on the bell until the next one '
      'does it, and a file it did not reach apart', (tester) async {
    final repo = _repo(admin: true)
      ..enrichPreview = const EnrichPreview(
        skipped: ['cover: already present'],
        warnings: ['genres: Deezer did not answer'],
      )
      ..enrichItemResult = const EnrichItemResult(
        applied: ['cover: Deezer'],
        skipped: ['fields: nothing new to fill'],
        warnings: ['genres: could not be stored'],
        writeBackFailures: [
          WriteBackFailure(filePid: 'f-1', reason: 'read-only file'),
        ],
      );
    final container = _container(repo);
    await container.read(authControllerProvider.future);
    await _pump(tester, container);
    Future<void> fetch() async {
      final enrich = find.bySemanticsIdentifier(SemanticsIds.metadataEnrich);
      await tester.ensureVisible(enrich);
      await tester.pumpAndSettle();
      await tester.tap(enrich);
      await tester.pumpAndSettle();
      expect(find.text('Failed: genres: Deezer did not answer'), findsOne);
      expect(find.text('Skipped: cover: already present'), findsOne);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.enrichPreviewApply),
      );
      await tester.pumpAndSettle();
    }

    await fetch();
    const owed =
        "Front cover replaced, but the file's tags could not be updated\n"
        'Old Title\nf-1: read-only file';
    expect(
      reportedOnBell(container),
      unorderedEquals([
        'Applied: cover: Deezer. Failed: genres: could not be stored. '
            'Skipped: fields: nothing new to fill\n'
            'Old Title: Fetch metadata',
        owed,
      ]),
    );

    // Done now, and the file is still owed its cover.
    repo.enrichItemResult = const EnrichItemResult(applied: ['genres: Deezer']);
    await fetch();
    expect(reportedOnBell(container), [owed]);
  });

  testWidgets('what a preview failed at stays on the bell once the rest of '
      'it is applied, but for what the apply answered', (tester) async {
    final repo = _repo(admin: true)
      ..enrichPreview = const EnrichPreview(
        fields: [
          EnrichFieldProposal(name: 'bpm', proposed: '120', provider: 'facts'),
        ],
        warnings: [
          'cover: Deezer did not answer',
          'genres: Deezer did not answer',
          'fields: Deezer did not answer',
        ],
      )
      // The catalog's own sources had the cover, and asked again for genres.
      ..enrichItemResult = const EnrichItemResult(
        applied: ['fields: facts', 'cover: Cover Art Archive'],
        skipped: ['genres: no provider hit'],
      );
    final container = _container(repo);
    await container.read(authControllerProvider.future);
    await _pump(tester, container);
    final enrich = find.bySemanticsIdentifier(SemanticsIds.metadataEnrich);
    Future<void> fetch(String button) async {
      await tester.ensureVisible(enrich);
      await tester.pumpAndSettle();
      await tester.tap(enrich);
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(button));
      await tester.pumpAndSettle();
    }

    await fetch(SemanticsIds.enrichPreviewCancel);
    expect(reportedOnBell(container), isEmpty);
    await fetch(SemanticsIds.enrichPreviewApply);
    expect(reportedOnBell(container), [
      'Applied: fields: facts, cover: Cover Art Archive. '
          'Failed: fields: Deezer did not answer. '
          'Skipped: genres: no provider hit\n'
          'Old Title: Fetch metadata',
    ]);
  });

  testWidgets('an origin corrected once the editor has gone says so where '
      'the visitor is, and the item is read again', (tester) async {
    final repo = _repo(admin: true)
      ..itemAcquisition['tr-1'] = ItemAcquisition(
        sourceType: 'manual',
        sourceUrl: 'https://wrong.example.test/ep-99.mp3',
        sourceId: 'ep-99',
      )
      ..setItemAcquisitionGate = Completer<void>();
    final container = _container(repo);
    await container.read(authControllerProvider.future);
    await _pump(tester, container);
    container.listen(metadataControllerProvider('tr-1'), (_, _) {});
    await tester.tap(
      find.text(
        'Origin: an unnamed source - https://wrong.example.test/ep-99.mp3',
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('Podcast feed'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.originSave));
    await tester.pumpAndSettle();
    final raised = _raised(container);

    await leaveScreen(tester, container);
    repo.setItemAcquisitionGate!.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.setItemAcquisitionCalls.single.sourceType, 'rss');
    expect(raised.map(shellMessageText), ['Origin updated']);
    expect(reportedOnBell(container), isEmpty);
    expect(
      container
          .read(metadataControllerProvider('tr-1'))
          .value
          ?.metadata
          .acquisition
          ?.sourceType,
      'rss',
    );
  });

  testWidgets('a cover pin written once the editor has gone says so where '
      'the visitor is', (tester) async {
    final repo = _repo()
      ..ownArtworkPids.add('tr-1')
      ..artRoles.add(
        const ArtRoleInfo(
          role: 'front',
          format: 'jpeg',
          width: 600,
          height: 600,
          locked: true,
        ),
      )
      ..setItemLocksGate = Completer<void>();
    final container = _container(repo);
    await _pump(tester, container);
    final lock = find.bySemanticsIdentifier(SemanticsIds.artLock);
    await tester.ensureVisible(lock);
    await tester.pumpAndSettle();
    await tester.tap(lock);
    await tester.pump();
    final raised = _raised(container);

    await leaveScreen(tester, container);
    repo.setItemLocksGate!.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.setItemLocksCalls.single.locked, isFalse);
    expect(raised.map(shellMessageText), ['Cover unpinned']);
  });

  testWidgets('a slot cleared once the editor has gone says so where the '
      'visitor is', (tester) async {
    final repo = _repo()
      ..artRoles.add(const ArtRoleInfo(role: 'disc', format: 'png'))
      ..clearItemArtworkGate = Completer<void>();
    final container = _container(repo);
    await _pump(tester, container);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.artSlotClear('disc')),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.confirmField),
      'clear',
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmAccept));
    await tester.pump();
    final raised = _raised(container);

    await leaveScreen(tester, container);
    repo.clearItemArtworkGate!.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.clearItemArtworkCalls.single.role, 'disc');
    final l10n = AppLocalizationsEn();
    expect(raised.map(shellMessageText), [
      l10n.artworkCleared(ArtSlot.disc.labelOf(l10n)),
    ]);
  });

  testWidgets('a fetched field lands in the form and is not offered back', (
    tester,
  ) async {
    final repo = _repo();
    // Enrichment rewrites the stored title under the open form.
    repo.onEnrich = () =>
        repo.itemFieldsByPid['tr-1']!['title'] = 'Neon Meridian';
    final container = _container(repo);
    await _pump(tester, container);

    final enrich = find.bySemanticsIdentifier(SemanticsIds.metadataEnrich);
    await tester.ensureVisible(enrich);
    await tester.pumpAndSettle();
    await tester.tap(enrich);
    await tester.pumpAndSettle();
    // The fetch previews first; applying the (empty) preview is what
    // runs it.
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.enrichPreviewApply),
    );
    await tester.pumpAndSettle();

    // The form shows what was fetched...
    expect(
      tester
          .widget<TextField>(
            find.descendant(
              of: _field('title'),
              matching: find.byType(TextField),
            ),
          )
          .controller
          ?.text,
      'Neon Meridian',
    );
    // ...and Save is not offering to write the old title back over it.
    final save = tester.widget<WaxButton>(
      find.ancestor(of: find.text('Save'), matching: find.byType(WaxButton)),
    );
    expect(save.onPressed, isNull);
  });

  testWidgets('a field being edited keeps its text through a refetch', (
    tester,
  ) async {
    final repo = _repo();
    repo.onEnrich = () =>
        repo.itemFieldsByPid['tr-1']!['title'] = 'Fetched Title';
    final container = _container(repo);
    await _pump(tester, container);

    await tester.enterText(_field('title'), 'Mine');
    await tester.pump();
    final enrich = find.bySemanticsIdentifier(SemanticsIds.metadataEnrich);
    await tester.ensureVisible(enrich);
    await tester.pumpAndSettle();
    await tester.tap(enrich);
    await tester.pumpAndSettle();

    // The edit outranks the refetch: nothing types over somebody.
    expect(
      tester
          .widget<TextField>(
            find.descendant(
              of: _field('title'),
              matching: find.byType(TextField),
            ),
          )
          .controller
          ?.text,
      'Mine',
    );
  });

  testWidgets('the lyrics preview counts what is timed', (tester) async {
    await _pump(tester, _container(_repo()));

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.lyricsField),
      '[00:12.00] First line\nsecond line, untimed',
    );
    await tester.pumpAndSettle();

    expect(find.text('2 lines, 1 timed'), findsOneWidget);
    expect(find.text('00:12'), findsOneWidget);
    expect(find.text('First line'), findsOneWidget);
  });

  testWidgets('rematch reports the queued review entry', (tester) async {
    final repo = _repo();
    final container = _container(repo);
    // Routed: the message offers a jump to the entry, which needs the
    // router the app always has.
    await _pump(tester, container, routed: true);

    final rematch = find.bySemanticsIdentifier(SemanticsIds.metadataRematch);
    await tester.ensureVisible(rematch);
    await tester.pumpAndSettle();
    await tester.tap(rematch);
    await tester.pumpAndSettle();

    expect(repo.rematchCalls, ['tr-1']);
    final message = container.read(shellMessagesProvider);
    expect(shellMessageText(message), 'Queued for identification');
    expect(message?.actionLabel, 'Open review');
  });

  group("the rematch message's door to the review entry", () {
    /// The editor of tr-1, opened by its link in the whole app and
    /// rematched, and the message's Open review.
    Future<(GoRouter, VoidCallback)> rematched(WidgetTester tester) async {
      tester.view.physicalSize = const Size(800, 3000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final container = _container(_repo(admin: true));
      await pumpWholeApp(tester, container: container);
      container.read(routerProvider).go(WaxRoute.metadata('tr-1'));
      await tester.pumpAndSettle();
      final rematch = find.bySemanticsIdentifier(SemanticsIds.metadataRematch);
      await tester.ensureVisible(rematch);
      await tester.pumpAndSettle();
      // The host takes it off the provider as it draws it.
      ShellMessage? raised;
      container.listen(shellMessagesProvider, (_, next) => raised ??= next);
      await tester.tap(rematch);
      await tester.pumpAndSettle();
      return (container.read(routerProvider), raised!.onAction!);
    }

    String location(GoRouter router) =>
        router.routerDelegate.currentConfiguration.uri.path;

    const discard = 'Discard unsaved edits?';

    /// Frames rather than settling: the entry it opens is still being
    /// identified, and its spinner never stops.
    Future<void> frames(WidgetTester tester) async {
      for (var i = 0; i < 10; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }
    }

    testWidgets('goes at once from a draft with nothing unsaved', (
      tester,
    ) async {
      final (router, open) = await rematched(tester);

      open();
      await frames(tester);

      expect(find.text(discard), findsNothing);
      expect(location(router), WaxRoute.reviewEntry('re-FAKE0'));
    });

    testWidgets('asks before it drops unsaved edits, and goes on a discard', (
      tester,
    ) async {
      final (router, open) = await rematched(tester);
      final at = location(router);
      await tester.enterText(_field('title'), 'Retitled');
      await tester.pumpAndSettle();

      open();
      await frames(tester);
      expect(find.text(discard), findsOneWidget);
      expect(
        find.text('The edits you have not saved here will be lost.'),
        findsOneWidget,
      );
      expect(location(router), at);

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.workbenchDiscardConfirm),
      );
      await frames(tester);
      expect(location(router), WaxRoute.reviewEntry('re-FAKE0'));
    });

    testWidgets('keeps the edits and the editor when the question is '
        'cancelled', (tester) async {
      final (router, open) = await rematched(tester);
      final at = location(router);
      await tester.enterText(_field('title'), 'Retitled');
      await tester.pumpAndSettle();

      open();
      await frames(tester);
      await tester.tap(find.text('Cancel'));
      await tester.pumpAndSettle();

      expect(find.text(discard), findsNothing);
      expect(location(router), at);
      expect(find.byType(MetadataScreen), findsOneWidget);
      expect(
        tester
            .widget<EditableText>(
              find.descendant(
                of: _field('title'),
                matching: find.byType(EditableText),
              ),
            )
            .controller
            .text,
        'Retitled',
      );
    });
  });

  testWidgets("a track's editor turns it into an audiobook", (tester) async {
    final repo = _repo();
    await _pump(tester, _container(repo), routed: true);

    final kind = find.bySemanticsIdentifier(SemanticsIds.itemMenuKindBook);
    await tester.ensureVisible(kind);
    await tester.pumpAndSettle();
    await tester.tap(kind);
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.kindConfirm));
    await tester.pump();
    await tester.pump(kindChangePoll);
    await tester.pumpAndSettle();

    expect(repo.setKindCalls.single.pids, ['tr-1']);
    expect(repo.setKindCalls.single.mediaType, 'audiobook');
    expect(repo.setKindCalls.single.writeBack, isFalse);
    expect(
      GoRouter.of(tester.element(find.byType(Navigator).first))
          .routerDelegate
          .currentConfiguration
          .uri
          .path,
      WaxRoute.book('bk-1'),
    );
  });

  testWidgets('the kind change waits for a draft to be saved', (tester) async {
    final repo = _repo();
    await _pump(tester, _container(repo), routed: true);

    await tester.enterText(_field('title'), 'Retitled');
    await tester.pumpAndSettle();
    final kind = find.ancestor(
      of: find.bySemanticsIdentifier(SemanticsIds.itemMenuKindBook),
      matching: find.byType(WaxButton),
    );
    expect(tester.widget<WaxButton>(kind).onPressed, isNull);
  });

  testWidgets('a caller who may not curate gets the refusal, not the form', (
    tester,
  ) async {
    final repo = _repo()..mayCurateItems = false;
    await _pump(tester, _container(repo), routed: true);

    expect(
      find.bySemanticsIdentifier(SemanticsIds.metadataForbidden),
      findsOneWidget,
    );
    // A title naming who may, and nothing restating it under it.
    expect(
      find.text('Only administrators and the uploader can edit this track'),
      findsOneWidget,
    );
    expect(find.textContaining('Editing a track'), findsNothing);
    // Its own handle, not the editor's: a refusal wearing the surface
    // it refuses is how a test passes on the wrong page.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.metadataEditor),
      findsNothing,
    );
    // Not merely a disabled Save: the whole form is withheld, because
    // this location is shareable and a form nothing can save is worse
    // than a sentence saying why.
    expect(_field('title'), findsNothing);
    expect(find.bySemanticsIdentifier(SemanticsIds.metadataSave), findsNothing);
  });

  // The same editor opens for a book and an episode; an episode is what
  // its feed says it is, so no upload made it and only an administrator
  // may edit it.
  for (final (kind, refusal) in const [
    (
      MediaType.audiobook,
      'Only administrators and the uploader can edit '
          'this book',
    ),
    (MediaType.podcast, 'Only administrators can edit this episode'),
  ]) {
    testWidgets('the refusal names the ${kind.wireName} it refuses', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-1', mediaType: kind)])
        ..mayCurateItems = false;
      final container = _container(repo);
      await _pump(tester, container, routed: true);
      expect(find.text(refusal), findsOneWidget);

      // The pane's own refusal, for a host that mounts it beside a list.
      await pumpApp(
        tester,
        const Scaffold(body: MetadataPane(pid: 'tr-1', embedded: true)),
        container: container,
        routed: false,
      );
      expect(find.text(refusal), findsOneWidget);
    });
  }

  testWidgets('a server that says nothing gets the form, not the refusal', (
    tester,
  ) async {
    // One too old to carry the field, or one whose ownership lookup
    // failed. Treating that silence as a no would hand an administrator
    // a "not yours" page for an item that server would save, and there
    // is nothing to retry: the read answered 200.
    final repo = _repo()..mayCurateItems = null;
    await _pump(tester, _container(repo), routed: true);

    expect(
      find.bySemanticsIdentifier(SemanticsIds.metadataForbidden),
      findsNothing,
    );
    expect(_field('title'), findsOneWidget);
  });

  testWidgets('field names are drawn in words rather than in wire keys', (
    tester,
  ) async {
    await _pump(tester, _container(_repo()));

    // The vocabulary arrives as wire keys, which were only ever an
    // accessible name until the label started being drawn.
    expect(find.text('Album artist'), findsOneWidget);
    expect(find.text('album_artist'), findsNothing);
    expect(find.text('Track number'), findsOneWidget);
  });

  testWidgets('a count field refuses everything but digits', (tester) async {
    await _pump(tester, _container(_repo()));

    await tester.enterText(_field('year'), '19x9');
    await tester.pump();

    expect(
      tester
          .widget<TextField>(
            find.descendant(
              of: _field('year'),
              matching: find.byType(TextField),
            ),
          )
          .controller
          ?.text,
      '199',
    );
  });

  testWidgets('a track takes the medium it is on, which its file can owe', (
    tester,
  ) async {
    final repo = _repo()
      ..metadataFields = _vocabulary(['title', 'media'])
      ..itemWriteBackFailures = const [
        WriteBackFailure(filePid: 'f-1', reason: 'read-only file'),
      ];
    final container = _container(repo);
    final raised = _raised(container);
    await _pump(tester, container);

    final l10n = AppLocalizationsEn();
    expect(find.text(l10n.metadataFieldMedia), findsOneWidget);
    await tester.enterText(_field('media'), 'DVD');
    await tester.pumpAndSettle();
    final writeBack = find.bySemanticsIdentifier(
      SemanticsIds.metadataWriteback,
    );
    await tester.ensureVisible(writeBack);
    await tester.pumpAndSettle();
    await tester.tap(writeBack);
    await tester.pumpAndSettle();
    await _saveNow(tester);

    expect(repo.editItemMetadataCalls.single.fields, {'media': 'DVD'});
    expect(raised.map(shellMessageText), [l10n.metadataWriteBackWarning]);
  });

  testWidgets('compilation is a switch and saves the wire word', (
    tester,
  ) async {
    final repo = _repo()
      ..metadataFields = _vocabulary(['title', 'compilation']);
    await _pump(tester, _container(repo));

    final toggle = _field('compilation');
    await tester.ensureVisible(toggle);
    await tester.pumpAndSettle();
    await tester.tap(toggle);
    await tester.pumpAndSettle();
    expect(repo.editItemMetadataCalls, isEmpty);
    await _saveNow(tester);

    expect(repo.editItemMetadataCalls.single.fields, {'compilation': 'true'});
  });

  testWidgets('a song is explicit, clean or not marked', (tester) async {
    final repo = _repo()..metadataFields = _vocabulary(['title', 'explicit']);
    await _pump(tester, _container(repo));

    final field = _field('explicit');
    // Named on screen, where the closed menu reads its value alone.
    expect(find.text('Explicit'), findsOneWidget);
    Future<void> choose(String from, String to) async {
      await tester.ensureVisible(field);
      await tester.pumpAndSettle();
      expect(
        find.descendant(of: field, matching: find.text(from)),
        findsOneWidget,
      );
      await tester.tap(field);
      await tester.pumpAndSettle();
      await tester.tap(find.text(to).last);
      await tester.pumpAndSettle();
      await _saveNow(tester);
    }

    await choose('Not marked', 'Clean');
    await choose('Clean', 'Explicit');
    await choose('Explicit', 'Not marked');
    expect(repo.editItemMetadataCalls.map((c) => c.fields), [
      {'explicit': 'clean'},
      {'explicit': 'explicit'},
      {'explicit': ''},
    ]);
  });

  testWidgets("an episode's explicit flag is a switch", (tester) async {
    final repo =
        FakeRepository(items: [testItem('ep-1', mediaType: MediaType.podcast)])
          ..metadataFields = const MetadataFields(
            kinds: [
              KindFields(
                kind: MediaType.podcast,
                fields: [EditableField(name: 'explicit', writeBack: false)],
              ),
            ],
            entityTypes: [],
          );
    repo.itemFieldsByPid['ep-1'] = {};
    await _pump(tester, _container(repo), pid: 'ep-1');

    final field = _field('explicit');
    await tester.ensureVisible(field);
    await tester.pumpAndSettle();
    await tester.tap(field);
    await tester.pumpAndSettle();
    await _saveNow(tester);
    expect(repo.editItemMetadataCalls.single.fields, {'explicit': 'true'});
  });

  testWidgets('genres are chips; removing one stages the shorter set', (
    tester,
  ) async {
    final repo = _repo()..metadataFields = _vocabulary(['title', 'genre']);
    repo.itemFieldsByPid['tr-1']!['genre'] = 'Rock; Jazz';
    await _pump(tester, _container(repo));

    final chip = find.bySemanticsIdentifier(
      SemanticsIds.metadataGenreRemove('Jazz'),
    );
    await tester.ensureVisible(chip);
    await tester.pumpAndSettle();
    await tester.tap(chip);
    await tester.pumpAndSettle();
    await _saveNow(tester);

    expect(repo.editItemMetadataCalls.single.fields, {'genre': 'Rock'});
  });

  testWidgets('an administrator picks genres over the canonical tree', (
    tester,
  ) async {
    final repo = _repo(admin: true)
      ..metadataFields = _vocabulary(['title', 'genre']);
    repo.itemFieldsByPid['tr-1']!['genre'] = 'Rock';
    repo.genreTree = const [
      GenreNode(name: 'Electronic'),
      GenreNode(name: 'House', parent: 'Electronic'),
    ];
    await _pump(tester, _container(repo));

    final add = find.bySemanticsIdentifier(SemanticsIds.metadataGenreAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenrePicker),
      findsOneWidget,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenreOption('House')),
    );
    await tester.pump();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenrePickerApply),
    );
    await tester.pumpAndSettle();

    // Staged as a chip, then saved joined onto what was already there.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenreRemove('House')),
      findsOneWidget,
    );
    await _saveNow(tester);
    expect(repo.editItemMetadataCalls.single.fields, {'genre': 'Rock; House'});
  });

  testWidgets('Rap offers Hip Hop', (tester) async {
    final repo = _repo(admin: true)
      ..metadataFields = _vocabulary(['title', 'genre']);
    repo.itemFieldsByPid['tr-1']!['genre'] = 'Rock';
    repo.genreTree = const [
      GenreNode(name: 'Hip Hop', aliases: ['Rap']),
      GenreNode(name: 'Rock'),
    ];
    await _pump(tester, _container(repo));

    final add = find.bySemanticsIdentifier(SemanticsIds.metadataGenreAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenrePickerSearch),
      'Rap',
    );
    await tester.pumpAndSettle();
    // The server writes it as Hip Hop, so no Rap of its own is offered.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenrePickerCustom),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenreOption('Rock')),
      findsNothing,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenreOption('Hip Hop')),
    );
    await tester.pump();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenrePickerApply),
    );
    await tester.pumpAndSettle();
    await _saveNow(tester);
    expect(repo.editItemMetadataCalls.single.fields, {
      'genre': 'Rock; Hip Hop',
    });
  });

  testWidgets('without the tree the picker takes genres as typed', (
    tester,
  ) async {
    // Not an administrator: the canonical vocabulary read is refused,
    // so the sheet has no list - and typing still works, because typing
    // is what every session may store.
    final repo = _repo()..metadataFields = _vocabulary(['title', 'genre']);
    repo.itemFieldsByPid['tr-1']!['genre'] = 'Rock';
    await _pump(tester, _container(repo));

    final add = find.bySemanticsIdentifier(SemanticsIds.metadataGenreAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenrePickerSearch),
      'Zeuhl',
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenrePickerCustom),
    );
    await tester.pump();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenrePickerApply),
    );
    await tester.pumpAndSettle();
    await _saveNow(tester);

    expect(repo.editItemMetadataCalls.single.fields, {'genre': 'Rock; Zeuhl'});
  });

  testWidgets('on a phone on its side the picker keeps clear of the keyboard', (
    tester,
  ) async {
    final repo = _repo()..metadataFields = _vocabulary(['title', 'genre']);
    repo.itemFieldsByPid['tr-1']!['genre'] = 'Rock';
    await _pump(tester, _container(repo));
    addTearDown(tester.view.reset);
    tester.view
      ..devicePixelRatio = 1
      ..physicalSize = const Size(800, 360);
    await tester.pumpAndSettle();

    final add = find.bySemanticsIdentifier(SemanticsIds.metadataGenreAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();
    final search = find.bySemanticsIdentifier(
      SemanticsIds.metadataGenrePickerSearch,
    );
    await tester.showKeyboard(search);
    tester.view.viewInsets = const FakeViewPadding(bottom: 200);
    await tester.pumpAndSettle();
    // The field keeps the keyboard through the change of layout.
    tester.testTextInput.enterText('Zeuhl');
    await tester.pumpAndSettle();
    final done = find.bySemanticsIdentifier(
      SemanticsIds.metadataGenrePickerApply,
    );
    expect(tester.getRect(done).bottom, lessThanOrEqualTo(160));
    expect(
      tester.getRect(search).bottom,
      lessThanOrEqualTo(tester.getRect(done).top),
    );
    final custom = find.bySemanticsIdentifier(
      SemanticsIds.metadataGenrePickerCustom,
    );
    await tester.ensureVisible(custom);
    await tester.pumpAndSettle();
    expect(
      tester.getRect(custom).bottom,
      lessThanOrEqualTo(tester.getRect(done).top),
    );
    await tester.tap(custom);
    await tester.pump();
    await tester.tap(done);
    await tester.pumpAndSettle();
    await _saveNow(tester);
    expect(repo.editItemMetadataCalls.single.fields, {'genre': 'Rock; Zeuhl'});
  });

  group('a credit names its source', () {
    const vocabulary = MetadataFields(
      kinds: [
        KindFields(
          kind: MediaType.music,
          fields: [],
          creditRoles: [
            EditableField(name: 'composer', writeBack: true),
            EditableField(name: 'producer', writeBack: true),
            EditableField(name: 'mixer', writeBack: true),
          ],
        ),
      ],
      entityTypes: [],
    );

    Future<FakeRepository> pumpCredits(
      WidgetTester tester, {
      double width = 800,
    }) async {
      final repo = _repo()
        ..metadataFields = vocabulary
        ..creditsByPid['tr-1'] = const [
          Credit(role: 'artist', names: ['The Bree Trio']),
          Credit(role: 'composer', names: ['Barliman Butterbur']),
          Credit(role: 'producer', names: ['Bill Ferny']),
        ]
        ..itemProvenance['tr-1'] = const <FieldProvenance>[
          // The artist list was written through the field it shares.
          FieldProvenance(field: 'artist', source: 'user', locked: true),
          FieldProvenance(
            field: 'credit.producer',
            source: 'enrichment',
            provider: 'musicbrainz',
            providerName: 'MusicBrainz',
            locked: false,
          ),
        ];
      await _pump(tester, _container(repo));
      if (width != 800) {
        tester.view.physicalSize = Size(width, 3000);
        await tester.pumpAndSettle();
      }
      return repo;
    }

    List<String> chips(WidgetTester tester) => [
      for (final chip in tester.widgetList<CodecChip>(
        find.descendant(
          of: find.byType(MetadataCreditsSection),
          matching: find.byType(CodecChip),
        ),
      ))
        chip.label,
    ];

    testWidgets('one chip per role that holds names', (tester) async {
      await pumpCredits(tester);
      expect(chips(tester), ['a hand edit', 'the file\'s tags', 'MusicBrainz']);
    });

    testWidgets('and the chip for an unsaved change stays beside it', (
      tester,
    ) async {
      await pumpCredits(tester);
      await tester.tap(
        find.bySemanticsIdentifier(
          SemanticsIds.creditRemove('producer', 'Bill Ferny'),
        ),
      );
      await tester.pump();
      expect(chips(tester).skip(2), ['MusicBrainz', 'Unsaved']);
    });

    testWidgets('and a screen reader hears it with its role', (tester) async {
      await pumpCredits(tester);
      Finder chip(String label) => find.descendant(
        of: find.byType(MetadataCreditsSection),
        matching: find.text(label),
      );
      // A role the kind does not edit is one line, names and all.
      expect(
        tester.getSemantics(chip('a hand edit')),
        isSemantics(label: 'Artist\nThe Bree Trio\na hand edit'),
      );
      expect(
        tester.getSemantics(chip('MusicBrainz')),
        isSemantics(label: 'Producer\nMusicBrainz'),
      );
    });

    testWidgets('a phone draws them on the roles it edits', (tester) async {
      await pumpCredits(tester, width: 360);
      expect(tester.takeException(), isNull);
      expect(chips(tester), ['the file\'s tags', 'MusicBrainz']);
    });
  });

  testWidgets('an empty field that is only locked names no source', (
    tester,
  ) async {
    // A lock on a field nobody set writes a row that names the file.
    final repo = _repo()
      ..itemProvenance['tr-1'] = const <FieldProvenance>[
        FieldProvenance(field: 'year', source: 'tag', locked: true),
        FieldProvenance(field: 'title', source: 'tag', locked: true),
      ]
      ..lockedFieldsByPid['tr-1'] = {'year', 'title'};
    repo.itemFieldsByPid['tr-1']!.remove('year');
    await _pump(tester, _container(repo));

    Finder chip(String field) => find.descendant(
      of: find.byWidgetPredicate(
        (w) => w is MetadataFieldRow && w.field.name == field,
      ),
      matching: find.byType(CodecChip),
    );
    expect(chip('year'), findsNothing);
    expect(tester.widget<CodecChip>(chip('title')).label, 'the file\'s tags');
  });

  testWidgets('a field written through its credit names the source and holds '
      'the lock', (tester) async {
    // What approving a release by "A & B" leaves: one row, under the credit.
    final repo = _repo()
      ..itemProvenance['tr-1'] = const <FieldProvenance>[
        FieldProvenance(
          field: 'credit.artist',
          source: 'enrichment',
          provider: 'musicbrainz',
          providerName: 'MusicBrainz',
          locked: true,
        ),
      ]
      ..lockedFieldsByPid['tr-1'] = {'credit.artist'};
    await _pump(tester, _container(repo));

    final row = find.byWidgetPredicate(
      (w) => w is MetadataFieldRow && w.field.name == 'artist',
    );
    expect(
      tester
          .widget<CodecChip>(
            find.descendant(of: row, matching: find.byType(CodecChip)),
          )
          .label,
      'MusicBrainz',
    );
    final lock = find.bySemanticsIdentifier(SemanticsIds.fieldLock('artist'));
    expect(tester.getSemantics(lock).label, contains('Unlock'));

    await tester.ensureVisible(lock);
    await tester.pumpAndSettle();
    await tester.tap(lock);
    await tester.pumpAndSettle();
    expect(repo.setItemLocksCalls.single.fields, ['artist']);
    expect(repo.setItemLocksCalls.single.locked, isFalse);
  });

  group('a lock says who holds it', () {
    FieldProvenance row(
      String field, {
      String? by,
      String? provider,
      String? name,
    }) => FieldProvenance(
      field: field,
      source: 'tag',
      locked: true,
      lockSource: by,
      lockProvider: provider,
      lockProviderName: name,
    );
    const musicBrainz = ('musicbrainz', 'MusicBrainz');

    Future<FakeRepository> open(
      WidgetTester tester,
      List<FieldProvenance> rows, {
      Locale locale = const Locale('en'),
      Size size = const Size(800, 3000),
    }) async {
      final repo = _repo()
        ..itemProvenance['tr-1'] = rows
        ..lockedFieldsByPid['tr-1'] = {for (final row in rows) row.field};
      tester.view.physicalSize = size;
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await pumpApp(
        tester,
        const MetadataScreen(pid: 'tr-1'),
        container: _container(repo),
        locale: locale,
      );
      return repo;
    }

    for (final (locale, unlock, person, match, unnamed) in [
      (
        'en',
        'Unlock',
        'Locked by a person',
        'Locked by a match from MusicBrainz',
        'Locked by a match',
      ),
      (
        'es',
        'Desbloquear',
        'Bloqueado por una persona',
        'Bloqueado por una coincidencia de MusicBrainz',
        'Bloqueado por una coincidencia',
      ),
    ]) {
      testWidgets('$locale: a person, or a match by its service', (
        tester,
      ) async {
        await open(tester, [
          row('title', by: 'user'),
          row(
            'album',
            by: 'enrichment',
            provider: musicBrainz.$1,
            name: musicBrainz.$2,
          ),
          // A match's credit, under the credit's own name.
          row('credit.artist', by: 'enrichment'),
        ], locale: Locale(locale));

        final title = lockAt(tester, SemanticsIds.fieldLock('title'));
        expect(title.name, startsWith(unlock));
        expect((title.who, title.closed, title.filled), (person, true, true));
        final album = lockAt(tester, SemanticsIds.fieldLock('album'));
        expect((album.who, album.closed, album.filled), (match, true, false));
        final artist = lockAt(tester, SemanticsIds.fieldLock('artist'));
        expect(artist.name, startsWith(unlock));
        expect(
          (artist.who, artist.closed, artist.filled),
          (unnamed, true, false),
        );
        final year = lockAt(tester, SemanticsIds.fieldLock('year'));
        expect((year.who, year.closed, year.filled), ('', false, false));
      });
    }

    testWidgets('a person over a match on a field and its credit, and for a '
        'holder this build does not know', (tester) async {
      await open(tester, [
        row(
          'artist',
          by: 'enrichment',
          provider: musicBrainz.$1,
          name: musicBrainz.$2,
        ),
        row('credit.artist', by: 'user'),
        row('title', by: 'committee'),
        row('year'),
      ]);
      for (final field in ['artist', 'title', 'year']) {
        final lock = lockAt(tester, SemanticsIds.fieldLock(field));
        expect((lock.who, lock.filled), ('Locked by a person', true));
      }
    });

    testWidgets('on a phone, by a long press', (tester) async {
      await open(tester, [
        row(
          'title',
          by: 'enrichment',
          provider: musicBrainz.$1,
          name: musicBrainz.$2,
        ),
      ], size: const Size(360, 3000));
      expect(find.textContaining('Locked by a match'), findsNothing);
      await tester.longPress(
        find.bySemanticsIdentifier(SemanticsIds.fieldLock('title')),
      );
      await tester.pumpAndSettle();
      expect(
        find.text('Unlock Title\nLocked by a match from MusicBrainz'),
        findsOneWidget,
      );
    });

    testWidgets("a book's chapters", (tester) async {
      final repo = _bookRepo()
        ..lockedFieldsByPid['bk-1'] = {'chapters'}
        ..itemProvenance['bk-1'] = [row('chapters', by: 'user')];
      await _pump(tester, _container(repo), pid: 'bk-1');
      final lock = lockAt(tester, SemanticsIds.fieldLock('chapters'));
      expect((lock.who, lock.filled), ('Locked by a person', true));
    });

    for (final (locale, person, match) in [
      ('en', 'Pinned by a person', 'Pinned by a match from MusicBrainz'),
      (
        'es',
        'Fijada por una persona',
        'Fijada por una coincidencia de MusicBrainz',
      ),
    ]) {
      testWidgets("$locale: a picture's pin", (tester) async {
        ArtRoleInfo slot(String role, {bool match = false}) => ArtRoleInfo(
          role: role,
          format: 'jpeg',
          width: 600,
          height: 600,
          source: 'tag',
          locked: true,
          roleLocked: true,
          lockSource: match ? 'enrichment' : 'user',
          lockProvider: match ? musicBrainz.$1 : null,
          lockProviderName: match ? musicBrainz.$2 : null,
        );
        final repo = _repo()
          ..artRoles.addAll([
            slot('front', match: true),
            slot('back'),
            slot('disc', match: true),
          ]);
        tester.view.physicalSize = const Size(800, 3000);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        await pumpApp(
          tester,
          const MetadataScreen(pid: 'tr-1'),
          container: _container(repo),
          locale: Locale(locale),
        );

        final back = lockAt(tester, SemanticsIds.artLockRole('back'));
        expect((back.who, back.closed, back.filled), (person, true, true));
        final disc = lockAt(tester, SemanticsIds.artLockRole('disc'));
        expect((disc.who, disc.closed, disc.filled), (match, true, false));
        // The front's pin is the switch under the grid: said under its
        // picture, with the picture, and in the switch's own tip.
        final front = find.bySemanticsIdentifier(SemanticsIds.artSlot('front'));
        expect(
          find.descendant(of: front, matching: find.text(match)),
          findsOneWidget,
        );
        expect(
          find.bySemanticsLabel(RegExp('600.*, ${RegExp.escape(match)}\$')),
          findsOneWidget,
        );
        expect(infoTipContaining('. $match'), findsOneWidget);
      });
    }
  });

  testWidgets('credits are chips per role; edits save the changed role', (
    tester,
  ) async {
    final repo = _repo();
    repo.creditsByPid['tr-1'] = const [
      Credit(role: 'artist', names: ['The Bree Trio']),
      Credit(role: 'composer', names: ['Ann Lee', 'Bob Ray']),
    ];
    await _pump(tester, _container(repo));

    // The vocabulary's role is chips; the artist credit is not - its
    // sanctioned edit path is the artist field that resolves it.
    expect(
      find.bySemanticsIdentifier(
        SemanticsIds.creditRemove('composer', 'Bob Ray'),
      ),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(
        SemanticsIds.creditRemove('artist', 'The Bree Trio'),
      ),
      findsNothing,
    );

    final remove = find.bySemanticsIdentifier(
      SemanticsIds.creditRemove('composer', 'Bob Ray'),
    );
    await tester.ensureVisible(remove);
    await tester.pumpAndSettle();
    await tester.tap(remove);
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.creditsNames),
      'Cara Dune',
    );
    final add = find.bySemanticsIdentifier(SemanticsIds.creditAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();
    await _saveNow(tester);

    final composer = repo.creditsByPid['tr-1']!
        .where((c) => c.role == 'composer')
        .single;
    expect(composer.names, ['Ann Lee', 'Cara Dune']);
    // The untouched role was not rewritten alongside it.
    final artist = repo.creditsByPid['tr-1']!
        .where((c) => c.role == 'artist')
        .single;
    expect(artist.names, ['The Bree Trio']);
  });

  testWidgets('a typed credit keeps its comma; semicolons part names', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, _container(repo));

    final names = find.bySemanticsIdentifier(SemanticsIds.creditsNames);
    await tester.ensureVisible(names);
    await tester.pumpAndSettle();
    await tester.enterText(names, 'Tyler, The Creator; Ann Lee');
    final add = find.bySemanticsIdentifier(SemanticsIds.creditAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();
    await _saveNow(tester);

    expect(repo.creditsByPid['tr-1']!.single.names, [
      'Tyler, The Creator',
      'Ann Lee',
    ]);
  });

  testWidgets('a typed tag value keeps its comma; semicolons part values', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, _container(repo));

    await tester.ensureVisible(
      find.bySemanticsIdentifier(SemanticsIds.tagValues),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagKey),
      'OWNER',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagValues),
      '2011 Sony Music, Inc.; Legacy',
    );
    final add = find.bySemanticsIdentifier(SemanticsIds.tagAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();
    await _saveNow(tester);

    expect(repo.tagsByPid['tr-1']!['OWNER'], [
      '2011 Sony Music, Inc.',
      'Legacy',
    ]);
  });

  testWidgets('tag edits stage, and one save commits them all', (tester) async {
    final repo = _repo();
    repo.tagsByPid['tr-1'] = {
      'MOOD': ['calm'],
    };
    await _pump(tester, _container(repo));

    final remove = find.bySemanticsIdentifier(SemanticsIds.tagRemove('MOOD'));
    await tester.ensureVisible(remove);
    await tester.pumpAndSettle();
    await tester.tap(remove);
    await tester.pumpAndSettle();
    // Staged, not deleted - and reversible before the save.
    expect(repo.tagsByPid['tr-1'], containsPair('MOOD', ['calm']));
    expect(
      tester.getSemantics(find.text('calm')),
      isSemantics(label: 'MOOD\ncalm\nRemoved when you save'),
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.tagRestore('MOOD')),
      findsOneWidget,
    );

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagKey),
      'ENERGY',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagValues),
      'high',
    );
    final add = find.bySemanticsIdentifier(SemanticsIds.tagAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();
    expect(repo.tagsByPid['tr-1'], isNot(contains('ENERGY')));

    await tester.enterText(_field('title'), 'Neon Meridian');
    await tester.pump();
    await _saveNow(tester);

    // One save, three write paths.
    expect(repo.editItemMetadataCalls.single.fields, {
      'title': 'Neon Meridian',
    });
    expect(repo.tagsByPid['tr-1'], isNot(contains('MOOD')));
    expect(repo.tagsByPid['tr-1'], containsPair('ENERGY', ['high']));
  });

  testWidgets('a reserved key is refused at the tag field', (tester) async {
    final repo = _repo();
    await _pump(tester, _container(repo));

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagKey),
      'bpm',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagValues),
      '128',
    );
    final add = find.bySemanticsIdentifier(SemanticsIds.tagAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();

    // Refused where it was typed, with the reason, rather than staged
    // and taking the whole draft's save down with it. Case-folded: the
    // server states the canonical key.
    expect(
      find.text('BPM is stored as its own field, not as a custom tag.'),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.tagRemove('BPM')),
      findsNothing,
    );

    // Typing again clears the refusal, so the field is not stuck red.
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagKey),
      'ENERGY',
    );
    await tester.pumpAndSettle();
    expect(
      find.text('BPM is stored as its own field, not as a custom tag.'),
      findsNothing,
    );
  });

  testWidgets('a narrator tag is refused with the way to a book', (
    tester,
  ) async {
    await _pump(tester, _container(_repo()));
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagKey),
      'narrator',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagValues),
      'Ann Reader',
    );
    final add = find.bySemanticsIdentifier(SemanticsIds.tagAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();

    expect(
      find.text(
        'NARRATOR is stored as its own field, not as a custom tag. A tag '
        'cannot make an item an audiobook. Change its kind instead.',
      ),
      findsOneWidget,
    );
  });

  // What the item already is decides where the refusal points: a book
  // has a narrator of its own to edit, and an episode is no kind change
  // away from anything.
  for (final (pid, mediaType, typed, sentence)
      in <(String, MediaType, String, String)>[
        (
          'bk-1',
          MediaType.audiobook,
          'narrator',
          'NARRATOR is stored as its own field, not as a custom tag. Edit the '
              'narrator credits instead.',
        ),
        (
          'bk-1',
          MediaType.audiobook,
          'mediatype',
          'MEDIATYPE is stored as its own field, not as a custom tag. A tag '
              'cannot change what an item is. Change its kind instead.',
        ),
        (
          'ep-1',
          MediaType.podcast,
          'narrator',
          'NARRATOR is stored as its own field, not as a custom tag. A tag '
              'cannot change what an episode is.',
        ),
      ]) {
    testWidgets('$typed on a ${mediaType.wireName} is refused with its own '
        'way', (tester) async {
      final repo = FakeRepository(items: [testItem(pid, mediaType: mediaType)]);
      await _pump(tester, _container(repo), pid: pid);
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.tagKey),
        typed,
      );
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.tagValues),
        'Ann Reader',
      );
      final add = find.bySemanticsIdentifier(SemanticsIds.tagAdd);
      await tester.ensureVisible(add);
      await tester.pumpAndSettle();
      await tester.tap(add);
      await tester.pumpAndSettle();

      expect(find.text(sentence), findsOneWidget);
    });
  }

  testWidgets('a staged tag removal can be taken back', (tester) async {
    final repo = _repo();
    repo.tagsByPid['tr-1'] = {
      'MOOD': ['calm'],
    };
    await _pump(tester, _container(repo));

    final remove = find.bySemanticsIdentifier(SemanticsIds.tagRemove('MOOD'));
    await tester.ensureVisible(remove);
    await tester.pumpAndSettle();
    await tester.tap(remove);
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.tagRestore('MOOD')),
    );
    await tester.pumpAndSettle();

    // Nothing staged: the save bar has nothing to do.
    final save = tester.widget<WaxButton>(
      find.ancestor(
        of: find.bySemanticsIdentifier(SemanticsIds.metadataSave),
        matching: find.byType(WaxButton),
      ),
    );
    expect(save.onPressed, isNull);
  });

  testWidgets('emptying the lyrics stages their removal', (tester) async {
    final repo = _repo();
    repo.lyricsByPid['tr-1'] = const LyricsState(
      synced: false,
      source: 'user',
      lrc: 'la la la',
    );
    await _pump(tester, _container(repo));

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.lyricsField),
      '',
    );
    await tester.pump();
    expect(repo.lyricsByPid, contains('tr-1'));
    await _saveNow(tester);

    expect(repo.lyricsByPid, isNot(contains('tr-1')));
  });

  testWidgets('the save bar counts everything staged', (tester) async {
    final repo = _repo();
    await _pump(tester, _container(repo));

    await tester.enterText(_field('title'), 'Neon Meridian');
    await tester.pump();
    final unofficial = find.bySemanticsIdentifier(
      SemanticsIds.unofficialSwitch,
    );
    await tester.ensureVisible(unofficial);
    await tester.pumpAndSettle();
    await tester.tap(unofficial);
    await tester.pumpAndSettle();

    expect(find.text('Save 2 changes'), findsOneWidget);
  });

  testWidgets('a staged draft does not follow a go to another item', (
    tester,
  ) async {
    // The player's Edit metadata rows `go` between /metadata/<pid>
    // locations, and go_router keys the page by the route pattern - so
    // without the pid key on the screen, the same State (and the whole
    // staged draft) would carry from one item onto the next.
    final repo = _repo();
    repo.libraryItems.add(testItem('tr-2', title: 'Second Title'));
    repo.itemFieldsByPid['tr-2'] = {'title': 'Second Title'};
    await _pump(tester, _container(repo), routed: true);

    final router = GoRouter.of(tester.element(find.byType(MetadataScreen)));
    router.go(WaxRoute.metadata('tr-2'));
    await tester.pumpAndSettle();
    await tester.enterText(_field('title'), 'Staged On Two');
    await tester.pump();
    expect(find.text('Save 1 change'), findsOneWidget);

    router.go(WaxRoute.metadata('tr-1'));
    await tester.pumpAndSettle();

    expect(
      tester
          .widget<TextField>(
            find.descendant(
              of: _field('title'),
              matching: find.byType(TextField),
            ),
          )
          .controller
          ?.text,
      'Old Title',
    );
    expect(find.text('Save 1 change'), findsNothing);
  });

  testWidgets('a stray space in the lyrics box does not delete a fetch', (
    tester,
  ) async {
    final repo = _repo();
    repo.onEnrich = () => repo.lyricsByPid['tr-1'] = const LyricsState(
      synced: false,
      source: 'enrichment',
      lrc: 'la la la',
    );
    await _pump(tester, _container(repo));

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.lyricsField),
      ' ',
    );
    await tester.pump();
    final enrich = find.bySemanticsIdentifier(SemanticsIds.metadataEnrich);
    await tester.ensureVisible(enrich);
    await tester.pumpAndSettle();
    await tester.tap(enrich);
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.enrichPreviewApply),
    );
    await tester.pumpAndSettle();

    // The fetched lyrics land in the box - whitespace is not an edit
    // that outranks them - and nothing offers to save their removal.
    expect(
      tester
          .widget<TextField>(
            find.descendant(
              of: find.bySemanticsIdentifier(SemanticsIds.lyricsField),
              matching: find.byType(TextField),
            ),
          )
          .controller
          ?.text,
      'la la la',
    );
    final save = tester.widget<WaxButton>(
      find.ancestor(
        of: find.bySemanticsIdentifier(SemanticsIds.metadataSave),
        matching: find.byType(WaxButton),
      ),
    );
    expect(save.onPressed, isNull);
  });

  testWidgets('typed genres split on the separators the catalog splits on', (
    tester,
  ) async {
    // `Singer/Songwriter` is two genres to the store; staged as one it
    // would come back split and read as dirty for ever.
    final repo = _repo()..metadataFields = _vocabulary(['title', 'genre']);
    repo.itemFieldsByPid['tr-1']!['genre'] = 'Rock';
    await _pump(tester, _container(repo));

    final add = find.bySemanticsIdentifier(SemanticsIds.metadataGenreAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenrePickerSearch),
      'Singer/Songwriter',
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenrePickerCustom),
    );
    await tester.pump();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.metadataGenrePickerApply),
    );
    await tester.pumpAndSettle();
    await _saveNow(tester);

    expect(repo.editItemMetadataCalls.single.fields, {
      'genre': 'Rock; Singer; Songwriter',
    });
    // And the echo reads as saved, not as one more change to make.
    final save = tester.widget<WaxButton>(
      find.ancestor(
        of: find.bySemanticsIdentifier(SemanticsIds.metadataSave),
        matching: find.byType(WaxButton),
      ),
    );
    expect(save.onPressed, isNull);
  });

  testWidgets('a tag key stages canonical, so its echo reads as saved', (
    tester,
  ) async {
    // The server uppercases tag keys on store; a key staged as typed
    // would never match the row it comes back as, and the draft would
    // offer the identical write for ever.
    final repo = _repo();
    await _pump(tester, _container(repo));

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagKey),
      'mood',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagValues),
      'calm',
    );
    final add = find.bySemanticsIdentifier(SemanticsIds.tagAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();
    await _saveNow(tester);

    expect(repo.tagsByPid['tr-1'], containsPair('MOOD', ['calm']));
    final save = tester.widget<WaxButton>(
      find.ancestor(
        of: find.bySemanticsIdentifier(SemanticsIds.metadataSave),
        matching: find.byType(WaxButton),
      ),
    );
    expect(save.onPressed, isNull);
  });

  testWidgets('a tag with no values does not stage', (tester) async {
    // Staged, it would be a row the change count cannot see: an
    // "Unsaved" chip over a save bar that stays off.
    final repo = _repo();
    await _pump(tester, _container(repo));

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagKey),
      'MOOD',
    );
    final add = find.bySemanticsIdentifier(SemanticsIds.tagAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.tagRemove('MOOD')),
      findsNothing,
    );
    final save = tester.widget<WaxButton>(
      find.ancestor(
        of: find.bySemanticsIdentifier(SemanticsIds.metadataSave),
        matching: find.byType(WaxButton),
      ),
    );
    expect(save.onPressed, isNull);
  });

  testWidgets('a refusal keeps the later staged parts staged', (tester) async {
    // The fields write refuses on a lock; the tag staged behind it must
    // neither be written nor lost.
    final repo = _repo();
    repo.lockedFieldsByPid['tr-1'] = {'title'};
    final container = _container(repo);
    await _pump(tester, container);

    await tester.enterText(_field('title'), 'Neon Meridian');
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagKey),
      'MOOD',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagValues),
      'calm',
    );
    final add = find.bySemanticsIdentifier(SemanticsIds.tagAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();
    await _saveNow(tester);

    expect(
      find.descendant(
        of: find.byType(SheetNote),
        matching: find.text(
          'field locked. Check "Force" to overwrite locked fields.',
        ),
      ),
      findsOneWidget,
    );
    expect(container.read(shellMessagesProvider), isNull);
    // Not written, still staged: the count and the chip both stand.
    expect(repo.tagsByPid['tr-1'], isNot(contains('MOOD')));
    expect(find.text('Save 2 changes'), findsOneWidget);
  });

  testWidgets('one save is one request where the server has the route', (
    tester,
  ) async {
    // The point of the compound endpoint: a phone reaching a home
    // server through a proxy pays one round trip for a Save rather than
    // one per staged part.
    final repo = _repo();
    final container = _container(repo);
    await _pump(tester, container);

    await tester.enterText(_field('title'), 'Neon Meridian');
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagKey),
      'MOOD',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.tagValues),
      'calm',
    );
    final add = find.bySemanticsIdentifier(SemanticsIds.tagAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pumpAndSettle();
    await _saveNow(tester);

    expect(repo.commitCalls, hasLength(1));
    expect(repo.commitCalls.single.commit.fields, {'title': 'Neon Meridian'});
    expect(repo.commitCalls.single.commit.tagSets, {
      'MOOD': ['calm'],
    });
    expect(repo.itemFieldsByPid['tr-1']?['title'], 'Neon Meridian');
    expect(repo.tagsByPid['tr-1']?['MOOD'], ['calm']);
  });

  testWidgets('an older server takes the sequential path, once asked', (
    tester,
  ) async {
    // A server without the route answers the router's unmatched-path
    // 404 as plain text, which the transport reports as `transport`
    // rather than `not-found`. The answer is remembered: the next save
    // does not ask again.
    final repo = _repo()
      ..commitError = const WaxDeckApiException(
        code: 'transport',
        message: '404 page not found',
        statusCode: 404,
      );
    final container = _container(repo);
    await _pump(tester, container);

    await tester.enterText(_field('title'), 'Neon Meridian');
    await _saveNow(tester);

    expect(repo.commitCalls, hasLength(1), reason: 'asked once');
    expect(repo.editItemMetadataCalls.single.fields, {
      'title': 'Neon Meridian',
    });
    expect(repo.itemFieldsByPid['tr-1']?['title'], 'Neon Meridian');
    expect(container.read(compoundSaveProvider), isFalse);

    await tester.enterText(_field('artist'), 'The Bree Trio Redux');
    await _saveNow(tester);

    expect(
      repo.editItemMetadataCalls,
      hasLength(2),
      reason: 'the second save runs sequentially',
    );
    expect(
      repo.commitCalls,
      hasLength(1),
      reason: 'and does not ask the missing route again',
    );
  });

  testWidgets(
    'an item that is gone does not put the session on the slow path',
    (tester) async {
      // A genuine item-404 carries the server's own `not-found`, and is a
      // refusal of this save rather than a verdict on the server. Reading
      // the status code alone would let one bad pid cost every later save
      // a round trip per part.
      final repo = _repo()
        ..commitError = const WaxDeckApiException(
          code: 'not-found',
          message: 'no item with pid tr-1',
          statusCode: 404,
        );
      final container = _container(repo);
      await _pump(tester, container);

      await tester.enterText(_field('title'), 'Neon Meridian');
      await _saveNow(tester);

      expect(repo.editItemMetadataCalls, isEmpty);
      expect(container.read(compoundSaveProvider), isTrue);
    },
  );

  // Parity between the two save paths is what lets the sequential one
  // stand in as the fallback, so the same refusal is driven through both
  // and both are held to this one sentence.
  const lockedTitleRefusal =
      'field locked. Check "Force" to overwrite locked fields.';

  Future<void> saveOverALockedTitle(
    WidgetTester tester, {
    required bool compound,
  }) async {
    final repo = _repo()..lockedFieldsByPid['tr-1'] = {'title'};
    if (!compound) {
      repo.commitError = const WaxDeckApiException(
        code: 'transport',
        message: '404 page not found',
        statusCode: 404,
      );
    }
    final container = _container(repo);
    await _pump(tester, container);
    await tester.enterText(_field('title'), 'Neon Meridian');
    await _saveNow(tester);
    expect(
      find.descendant(
        of: find.byType(SheetNote),
        matching: find.text(lockedTitleRefusal),
      ),
      findsOneWidget,
    );
    expect(container.read(shellMessagesProvider), isNull);
    expect(repo.itemFieldsByPid['tr-1']?['title'], isNot('Neon Meridian'));
  }

  testWidgets('the compound path words a refused part like the server does', (
    tester,
  ) async {
    await saveOverALockedTitle(tester, compound: true);
  });

  testWidgets('the sequential fallback words the same refusal the same way', (
    tester,
  ) async {
    await saveOverALockedTitle(tester, compound: false);
  });

  // The same draft with Write tags to files on, through either path:
  // the fallback only stands in if it writes the files the compound
  // save writes and reports the file that would not take it.
  for (final compound in [true, false]) {
    test('write-back reaches tags, lyrics and the release status '
        '(${compound ? 'compound' : 'sequential'})', () async {
      final repo = _repo()
        ..tagsByPid['tr-1'] = {
          'OLD': ['x'],
        }
        ..lyricsByPid['tr-1'] = const LyricsState(
          synced: false,
          source: 'user',
          lrc: 'la la',
        )
        ..tagWriteBackFailures = const [
          WriteBackFailure(filePid: 'fl-1', path: 'a.flac', reason: 'denied'),
        ];
      if (!compound) {
        repo.commitError = const WaxDeckApiException(
          code: 'transport',
          message: '404 page not found',
          statusCode: 404,
        );
      }
      final container = _container(repo);
      await container.read(metadataControllerProvider('tr-1').future);

      final outcome = await container
          .read(metadataControllerProvider('tr-1').notifier)
          .saveAll(
            const MetadataChanges(
              clearLyrics: true,
              tagSets: {
                'MOOD': ['calm'],
              },
              tagRemoves: ['OLD'],
              unofficial: true,
            ),
            writeBack: true,
            lock: true,
            force: false,
          );

      expect(repo.partWriteBacks, [
        (part: 'lyrics clear', writeBack: true),
        (part: 'tag MOOD', writeBack: true),
        (part: 'untag OLD', writeBack: true),
        (part: 'release status', writeBack: true),
      ]);
      expect(outcome.refusal, isNull);
      expect(outcome.writeBackFailures.map((f) => (f.path, f.reason)), [
        ('a.flac', 'denied'),
      ]);
    });
  }

  testWidgets('plain lyrics go to the server as plain text', (tester) async {
    // The LRC parser drops unstamped lines and refuses the empty
    // result, so text with no stamps must say what it is.
    final repo = _repo();
    await _pump(tester, _container(repo));

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.lyricsField),
      'just some words',
    );
    await tester.pump();
    await _saveNow(tester);

    final stored = repo.lyricsByPid['tr-1']!;
    expect(stored.synced, isFalse);
    expect(stored.lrc, 'just some words');
  });

  testWidgets('no save bar over the load error page', (tester) async {
    final repo = _repo()
      ..metadataError = const WaxDeckApiException(
        code: 'internal',
        message: 'boom',
        statusCode: 500,
      );
    await _pump(tester, _container(repo));

    expect(find.text('Could not load the metadata'), findsOneWidget);
    expect(find.bySemanticsIdentifier(SemanticsIds.metadataSave), findsNothing);
  });

  testWidgets('episode type is a closed choice, not a text box', (
    tester,
  ) async {
    // The server refuses anything outside full|trailer|bonus, and a
    // typo there would take the whole unified save down with it.
    final repo = FakeRepository(
      items: [testItem('ep-1', mediaType: MediaType.podcast)],
    );
    repo.metadataFields = const MetadataFields(
      kinds: [
        KindFields(
          kind: MediaType.podcast,
          fields: [
            EditableField(name: 'title', writeBack: false),
            EditableField(name: 'episode_type', writeBack: false),
          ],
        ),
      ],
      entityTypes: [],
    );
    repo.itemFieldsByPid['ep-1'] = {'title': 'An Episode'};
    final container = _container(repo);
    await _pump(tester, container, pid: 'ep-1');

    final choice = _field('episode_type');
    await tester.ensureVisible(choice);
    await tester.pumpAndSettle();
    expect(
      find.descendant(of: choice, matching: find.byType(TextField)),
      findsNothing,
    );
    await tester.tap(choice);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Trailer').last);
    await tester.pumpAndSettle();
    await _saveNow(tester);

    expect(repo.editItemMetadataCalls.single.fields, {
      'episode_type': 'trailer',
    });
    // Episodes never write back, so the switch is not even offered.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.metadataWriteback),
      findsNothing,
    );
  });

  testWidgets('a picture says what it is once, in the grid and alone', (
    tester,
  ) async {
    final handle = tester.ensureSemantics();
    for (final (pid, mediaType, name) in <(String, MediaType, String)>[
      ('tr-1', MediaType.music, 'Front cover'),
      ('ep-1', MediaType.podcast, 'Cover'),
    ]) {
      final repo = FakeRepository(items: [testItem(pid, mediaType: mediaType)])
        ..artRoles.add(
          const ArtRoleInfo(
            role: 'front',
            format: 'jpeg',
            width: 600,
            height: 600,
            source: 'user',
          ),
        );
      repo.itemFieldsByPid[pid] = {'title': 'A Title'};
      await _pump(tester, _container(repo), pid: pid);

      expect(
        find.bySemanticsLabel('$name: jpeg, 600 x 600, Art set by hand'),
        findsOneWidget,
        reason: name,
      );
      expect(
        find.bySemanticsLabel(RegExp('600 x 600')),
        findsOneWidget,
        reason: name,
      );
    }
    handle.dispose();
  });

  testWidgets('an episode\'s picture is shown with nothing to change it', (
    tester,
  ) async {
    // The catalog refuses every art write on an episode, whose picture is
    // the feed's, so a control here would only ever fail.
    final en = AppLocalizationsEn();
    final repo =
        FakeRepository(items: [testItem('ep-1', mediaType: MediaType.podcast)])
          ..artSource = const ArtSource(source: 'feed')
          ..artRoles.add(
            const ArtRoleInfo(
              role: 'front',
              format: 'jpeg',
              width: 600,
              height: 600,
              source: 'feed',
            ),
          );
    repo.itemFieldsByPid['ep-1'] = {'title': 'An Episode'};
    await _pump(
      tester,
      _container(repo, picker: _ImagePicker(_png())),
      pid: 'ep-1',
    );

    final picture = find.bySemanticsIdentifier(SemanticsIds.artSlot('front'));
    expect(picture, findsOneWidget);
    for (final role in <String>['back', 'disc', 'booklet', 'background']) {
      expect(
        find.bySemanticsIdentifier(SemanticsIds.artSlot(role)),
        findsNothing,
        reason: role,
      );
    }
    expect(find.text(en.artworkCoverTitle), findsOneWidget);
    expect(find.text('jpeg, 600 x 600'), findsOneWidget);
    expect(find.text(en.artSourceFeed), findsOneWidget);
    expect(
      tester
          .widget<ArtworkImage>(
            find.descendant(of: picture, matching: find.byType(ArtworkImage)),
          )
          .shape,
      ArtworkShape.square,
    );
    for (final id in <String>[
      SemanticsIds.artSlotSet('front'),
      SemanticsIds.artSlotClear('front'),
      SemanticsIds.artAutomatic,
      SemanticsIds.artLookAgain,
      SemanticsIds.artLock,
    ]) {
      expect(find.bySemanticsIdentifier(id), findsNothing, reason: id);
    }
    expect(
      tester
          .widget<AudioDropArea>(
            find.ancestor(
              of: find.byType(ArtworkImage),
              matching: find.byType(AudioDropArea),
            ),
          )
          .enabled,
      isFalse,
    );
  });

  testWidgets('an auxiliary pin stays offered on a slot the cover pin holds', (
    tester,
  ) async {
    // A slot the whole-artwork pin holds carries no pin of its own, so
    // the toggle offers to give it one - which outlives the cover pin
    // coming off. Disabling it here was the earlier bug: it disabled
    // the control on exactly the cleared-and-pinned slot it exists to
    // release. The caption is what explains the state instead.
    final repo = _repo()
      ..artRoles.add(
        const ArtRoleInfo(role: 'back', locked: true, roleLocked: false),
      );
    await _pump(tester, _container(repo));

    expect(find.text('Held by the cover pin'), findsOneWidget);

    final pin = find.bySemanticsIdentifier(SemanticsIds.artLockRole('back'));
    await tester.ensureVisible(pin);
    await tester.pumpAndSettle();
    await tester.tap(pin);
    await tester.pumpAndSettle();

    expect(repo.setItemLocksCalls, isNotEmpty);
    expect(repo.setItemLocksCalls.last.fields, const <String>[
      'art.back',
    ], reason: 'the pin wrote a different field');
    expect(
      repo.setItemLocksCalls.last.locked,
      isTrue,
      reason: 'the slot has no pin of its own, so the toggle sets one',
    );
  });

  testWidgets('a whole-artwork pin captions the slots it holds', (
    tester,
  ) async {
    // A pin with no image anywhere synthesizes a front row and nothing
    // else, so an auxiliary slot it holds carries no row of its own -
    // the caption has to come from the front row's pin, the way the
    // server's own lock read answers for the same slot.
    final repo = _repo()
      ..artRoles.add(
        const ArtRoleInfo(role: 'front', locked: true, roleLocked: true),
      );
    await _pump(tester, _container(repo));

    // One per auxiliary slot; the front's own pin is not "held by" it.
    expect(find.text('Held by the cover pin'), findsNWidgets(4));
  });

  testWidgets('a server with no role pin still releases a slot', (
    tester,
  ) async {
    // The field is absent from a server predating it, and absent is not
    // false: reading it as false would draw an own-pinned slot as open
    // and turn its toggle into a re-pin, with no way to release the
    // slot at all. The fallback is the effective lock, which is what
    // that server's reading meant.
    final repo = _repo()
      ..artRoles.add(const ArtRoleInfo(role: 'back', locked: true));
    await _pump(tester, _container(repo));

    expect(find.text('Held by the cover pin'), findsNothing);

    final pin = find.bySemanticsIdentifier(SemanticsIds.artLockRole('back'));
    await tester.ensureVisible(pin);
    await tester.pumpAndSettle();
    await tester.tap(pin);
    await tester.pumpAndSettle();

    expect(repo.setItemLocksCalls.last.fields, const <String>['art.back']);
    expect(
      repo.setItemLocksCalls.last.locked,
      isFalse,
      reason: 'the toggle re-pinned a slot instead of releasing it',
    );
  });

  testWidgets("a slot holding its own pin offers to release it", (
    tester,
  ) async {
    // Its own pin set: the toggle reads pinned and unpinning it is what
    // opens the slot, so no caption about the cover pin appears.
    final repo = _repo()
      ..artRoles.add(
        const ArtRoleInfo(role: 'back', locked: true, roleLocked: true),
      );
    await _pump(tester, _container(repo));

    expect(find.text('Held by the cover pin'), findsNothing);

    final pin = find.bySemanticsIdentifier(SemanticsIds.artLockRole('back'));
    await tester.ensureVisible(pin);
    await tester.pumpAndSettle();
    await tester.tap(pin);
    await tester.pumpAndSettle();

    expect(repo.setItemLocksCalls.last.fields, const <String>['art.back']);
    expect(repo.setItemLocksCalls.last.locked, isFalse);
  });

  test('a saved value settles onto its normalized echo', () {
    // The server trims what it stores: send `Neon `, get `Neon` back.
    // Re-seeded to what was sent, the field counts as untouched and
    // adopts the echo instead of offering the same write for ever.
    final draft = MetadataDraft();
    addTearDown(draft.dispose);
    MetadataEditorState stateWith(String title) => MetadataEditorState(
      metadata: ItemMetadata(
        pid: 'tr-1',
        mediaType: MediaType.music,
        fields: {'title': title},
      ),
      kindFields: const KindFields(
        kind: MediaType.music,
        fields: [EditableField(name: 'title', writeBack: true)],
      ),
    );

    draft.controllerFor('title', 'Old').text = 'Neon ';
    final before = stateWith('Old');
    expect(draft.changes(before).fields, {'title': 'Neon '});

    draft.markSaved(before, draft.changes(before));
    final after = stateWith('Neon');
    draft.adopt(after);

    expect(draft.controllerFor('title', 'Neon').text, 'Neon');
    expect(draft.changes(after).isEmpty, isTrue);
  });

  testWidgets('the fetch previews first, and applying commits the proposal', (
    tester,
  ) async {
    final repo = _repo();
    repo.enrichPreview = EnrichPreview(
      fields: const [
        EnrichFieldProposal(
          name: 'genre',
          proposed: 'Jazz',
          provider: 'listenbrainz',
          providerName: 'ListenBrainz',
        ),
      ],
      cover: EnrichCoverProposal(
        provider: 'coverartarchive',
        providerName: 'Cover Art Archive',
        data: _onePixelPng,
      ),
      skipped: const ['lyrics: no provider'],
    );
    await _pump(tester, _container(repo));

    final enrich = find.bySemanticsIdentifier(SemanticsIds.metadataEnrich);
    await tester.ensureVisible(enrich);
    await tester.pumpAndSettle();
    await tester.tap(enrich);
    await tester.pumpAndSettle();

    // The sheet shows the diff before anything is written.
    expect(repo.previewEnrichItemCalls, hasLength(1));
    expect(repo.enrichItemCalls, isEmpty);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.enrichPreviewRow('genre')),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.enrichPreviewCover),
      findsOneWidget,
    );
    expect(find.text('Art from Cover Art Archive'), findsOneWidget);
    expect(find.text('From ListenBrainz'), findsOneWidget);
    expect(find.textContaining('coverartarchive'), findsNothing);
    expect(find.textContaining('lyrics: no provider'), findsOneWidget);
    // The built-ins note rides the title's info slot, its own semantics
    // node.
    final note = infoTipHolding(
      AppLocalizationsEn().metadataPreviewBuiltinsHelp,
    );
    expect(
      find.descendant(of: find.byType(SectionHeader), matching: note),
      findsOneWidget,
    );
    expect(hasOwnSemanticsNode(tester, note), isTrue);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.enrichPreviewApply),
    );
    await tester.pumpAndSettle();

    // What was approved is what was sent back, cover bytes included.
    final call = repo.enrichItemCalls.single;
    expect(call.proposal?.fields.single.proposed, 'Jazz');
    expect(call.proposal?.cover?.provider, 'coverartarchive');
    expect(call.proposal?.cover?.data, _onePixelPng);
  });

  testWidgets(
    'nothing on the preview lies under its scrollbar in a short '
    'window',
    (tester) async {
      final repo = _repo()
        ..enrichPreview = EnrichPreview(
          fields: [
            for (final name in const ['genre', 'album', 'title', 'artist'])
              EnrichFieldProposal(
                name: name,
                proposed: 'A long night on the harbour wall, ' * 6,
                provider: 'listenbrainz',
              ),
          ],
        );
      await _pump(tester, _container(repo));
      final enrich = find.bySemanticsIdentifier(SemanticsIds.metadataEnrich);
      await tester.ensureVisible(enrich);
      await tester.pumpAndSettle();
      await tester.tap(enrich);
      await tester.pumpAndSettle();
      tester.view.physicalSize = const Size(1280, 500);
      await tester.pumpAndSettle();

      expect(find.bySemanticsIdentifier(SemanticsIds.enrichPreview), findsOne);
      expectScrollLanesClear(tester, 'the preview');
    },
    variant: const TargetPlatformVariant(<TargetPlatform>{
      TargetPlatform.linux,
    }),
  );

  testWidgets(
    'the files a write-back missed end before their scrollbar',
    (tester) async {
      tester.view.physicalSize = const Size(700, 500);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await pumpApp(
        tester,
        Scaffold(
          body: MetadataSaveBar(
            count: 1,
            busy: false,
            onSave: () {},
            writeBackFailures: [
              for (var i = 0; i < 20; i++)
                WriteBackFailure(
                  filePid: 'fl-$i',
                  path: 'The Bree Trio/Prancing Pony Blues/' * 4,
                  reason: 'denied',
                ),
            ],
          ),
        ),
        container: _container(_repo()),
      );

      expectScrollLanesClear(tester, 'the files a write-back missed');
    },
    variant: const TargetPlatformVariant(<TargetPlatform>{
      TargetPlatform.linux,
    }),
  );

  testWidgets('cancelling the preview fetches nothing', (tester) async {
    final repo = _repo();
    await _pump(tester, _container(repo));

    final enrich = find.bySemanticsIdentifier(SemanticsIds.metadataEnrich);
    await tester.ensureVisible(enrich);
    await tester.pumpAndSettle();
    await tester.tap(enrich);
    await tester.pumpAndSettle();

    // The default preview is a server with no providers: nothing
    // proposed, and the confirm reads as the blind fetch it would be.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.enrichPreview),
      findsOneWidget,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.enrichPreviewCancel),
    );
    await tester.pumpAndSettle();

    expect(repo.enrichItemCalls, isEmpty);
  });

  testWidgets('an item cover pin shows on the switch and comes off there', (
    tester,
  ) async {
    final repo = _repo()
      ..ownArtworkPids.add('tr-1')
      ..artRoles.add(
        const ArtRoleInfo(
          role: 'front',
          format: 'jpeg',
          width: 600,
          height: 600,
          locked: true,
        ),
      );
    await _pump(tester, _container(repo));

    final lock = find.bySemanticsIdentifier(SemanticsIds.artLock);
    await tester.ensureVisible(lock);
    await tester.pumpAndSettle();
    expect(
      tester
          .widget<WaxSwitch>(
            find.ancestor(of: lock, matching: find.byType(WaxSwitch)),
          )
          .value,
      isTrue,
    );

    // Unpinning rides the field-lock surface under the `art` name -
    // the one way out of a pinned empty front on an item.
    await tester.tap(lock);
    await tester.pumpAndSettle();
    final call = repo.setItemLocksCalls.single;
    expect(call.pid, 'tr-1');
    expect(call.fields, ['art']);
    expect(call.locked, isFalse);
  });

  testWidgets('the chapter rules ride an info tip, not a drawn line', (
    tester,
  ) async {
    final l10n = AppLocalizationsEn();
    await _pump(tester, _container(_bookRepo()), pid: 'bk-1');

    expect(find.text(l10n.bookChapterEditorHelp), findsNothing);
    expect(infoTipHolding(l10n.bookChapterEditorHelp), findsOneWidget);
  });

  testWidgets('a single-file book stages its chapters into the one save', (
    tester,
  ) async {
    final repo = _bookRepo();
    await _pump(tester, _container(repo), pid: 'bk-1');

    expect(
      find.bySemanticsIdentifier(SemanticsIds.bookChapterEditor),
      findsOneWidget,
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.bookChapterEditorTitle(0)),
      'Prologue',
    );
    await tester.pump();
    await _saveNow(tester);

    // Ends derive contiguous: each chapter runs to the next one's
    // start, and the last is open-ended.
    final sent = repo.chapterEditsByPid['bk-1']!;
    expect(sent, hasLength(2));
    expect(sent[0].index, 0);
    expect(sent[0].title, 'Prologue');
    expect(sent[0].startMs, 0);
    expect(sent[0].endMs, 61500);
    expect(sent[1].startMs, 61500);
    expect(sent[1].endMs, isNull);
  });

  testWidgets('restoring hands the marks back to the file', (tester) async {
    final repo = _bookRepo();
    await _pump(tester, _container(repo), pid: 'bk-1');

    final restore = find.bySemanticsIdentifier(
      SemanticsIds.bookChapterEditorRestore,
    );
    await tester.ensureVisible(restore);
    await tester.pumpAndSettle();
    await tester.tap(restore);
    await tester.pumpAndSettle();
    await _saveNow(tester);

    // The empty list is the endpoint's "restore the embedded chapters".
    expect(repo.chapterEditsByPid['bk-1'], isEmpty);
  });

  testWidgets('a start that does not parse keeps chapters out of the save', (
    tester,
  ) async {
    final repo = _bookRepo();
    await _pump(tester, _container(repo), pid: 'bk-1');

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.bookChapterEditorStart(1)),
      'later',
    );
    await tester.pump();
    expect(find.textContaining('Use distinct stamps'), findsOneWidget);

    // Another staged part keeps the save alive; the chapters stay out.
    await tester.enterText(_field('title'), 'A Better Title');
    await tester.pump();
    await _saveNow(tester);
    expect(repo.chapterEditsByPid.containsKey('bk-1'), isFalse);
    expect(repo.editItemMetadataCalls, hasLength(1));
  });

  testWidgets('a multi-file book shows no chapter editor', (tester) async {
    final repo = _bookRepo(
      parts: const [
        BookPart(index: 0, startMs: 0, durationMs: 100000),
        BookPart(index: 1, startMs: 100000, durationMs: 100000),
      ],
    );
    await _pump(tester, _container(repo), pid: 'bk-1');

    expect(
      find.bySemanticsIdentifier(SemanticsIds.bookChapterEditor),
      findsNothing,
    );
  });

  testWidgets('an added chapter files where it plays, not where it was typed', (
    tester,
  ) async {
    final repo = _bookRepo();
    await _pump(tester, _container(repo), pid: 'bk-1');

    final add = find.bySemanticsIdentifier(SemanticsIds.bookChapterEditorAdd);
    await tester.ensureVisible(add);
    await tester.pumpAndSettle();
    await tester.tap(add);
    await tester.pump();
    // A mid-book start on the appended row: the save files it between
    // the stored chapters rather than refusing the row order.
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.bookChapterEditorStart(2)),
      '0:30',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.bookChapterEditorTitle(2)),
      'Interlude',
    );
    await tester.pump();
    await _saveNow(tester);

    final sent = repo.chapterEditsByPid['bk-1']!;
    expect(sent.map((c) => c.title).toList(), ['One', 'Interlude', 'Two']);
    expect(sent.map((c) => c.startMs).toList(), [0, 30000, 61500]);
    // The first chapter's stored end (61500) no longer fits before the
    // insert, so it re-derives; the tail stays open-ended.
    expect(sent.map((c) => c.endMs).toList(), [30000, 61500, null]);
  });

  testWidgets(
    'a chapter save with no typing during it leaves nothing to save',
    (tester) async {
      final repo = _bookRepo();
      await _pump(tester, _container(repo), pid: 'bk-1');
      final chapterTitle = find.bySemanticsIdentifier(
        SemanticsIds.bookChapterEditorTitle(0),
      );
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.metadataField('title')),
        'The Longer Walk',
      );
      await tester.enterText(chapterTitle, 'Prologue');
      await tester.pump();
      final gate = repo.editItemMetadataGate = Completer<void>();
      final button = waxControl<WaxButton>(SemanticsIds.metadataSave);
      await tester.ensureVisible(button);
      await tester.pumpAndSettle();
      await tester.tap(button);
      await tester.pump();
      gate.complete();
      await tester.pumpAndSettle();

      // The save committed the chapters and dropped the staged rows, so
      // nothing is left to save and nothing blocks a kind change.
      final bar = tester.widget<WaxButton>(button);
      expect(bar.label, AppLocalizationsEn().commonSave);
      expect(bar.onPressed, isNull);
      expect(
        tester
            .widget<WaxButton>(
              waxControl<WaxButton>(SemanticsIds.itemMenuKindMusic),
            )
            .onPressed,
        isNotNull,
      );
    },
  );

  testWidgets('a chapter title typed while its save runs stays unsaved', (
    tester,
  ) async {
    final repo = _bookRepo();
    await _pump(tester, _container(repo), pid: 'bk-1');
    final chapterTitle = find.bySemanticsIdentifier(
      SemanticsIds.bookChapterEditorTitle(0),
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.metadataField('title')),
      'The Longer Walk',
    );
    await tester.enterText(chapterTitle, 'Prologue');
    await tester.pump();
    final gate = repo.editItemMetadataGate = Completer<void>();
    final button = waxControl<WaxButton>(SemanticsIds.metadataSave);
    await tester.ensureVisible(button);
    await tester.pumpAndSettle();
    await tester.tap(button);
    await tester.pump();

    // The chapter fields stay open while the save runs.
    await tester.enterText(chapterTitle, 'Prologue again');
    await tester.pump();
    gate.complete();
    await tester.pumpAndSettle();

    // Only the later text is a change: it stays in the row, the bar
    // offers it, and the kind buttons stay blocked as for any edit.
    expect(find.text('Prologue again'), findsOneWidget);
    final bar = tester.widget<WaxButton>(button);
    expect(bar.label, 'Save 1 change');
    expect(bar.onPressed, isNotNull);
    expect(
      tester
          .widget<WaxButton>(
            waxControl<WaxButton>(SemanticsIds.itemMenuKindMusic),
          )
          .onPressed,
      isNull,
    );

    repo.editItemMetadataGate = null;
    await _saveNow(tester);
    expect(repo.chapterEditsByPid['bk-1']!.first.title, 'Prologue again');
  });

  testWidgets('removing a chapter drops it from the save', (tester) async {
    final repo = _bookRepo();
    await _pump(tester, _container(repo), pid: 'bk-1');

    final remove = find.bySemanticsIdentifier(
      SemanticsIds.bookChapterEditorRemove(0),
    );
    await tester.ensureVisible(remove);
    await tester.pumpAndSettle();
    await tester.tap(remove);
    await tester.pump();
    await _saveNow(tester);

    final sent = repo.chapterEditsByPid['bk-1']!;
    expect(sent.single.title, 'Two');
    expect(sent.single.index, 0);
  });

  testWidgets('the chapters lock has its own toggle', (tester) async {
    // Saved chapters lock by default, so without this the second edit's
    // only door is the global Force switch.
    final repo = _bookRepo();
    repo.lockedFieldsByPid['bk-1'] = {'chapters'};
    await _pump(tester, _container(repo), pid: 'bk-1');

    final lock = find.bySemanticsIdentifier(SemanticsIds.fieldLock('chapters'));
    await tester.ensureVisible(lock);
    await tester.pumpAndSettle();
    await tester.tap(lock);
    await tester.pumpAndSettle();

    final call = repo.setItemLocksCalls.single;
    expect(call.fields, ['chapters']);
    expect(call.locked, isFalse);
  });

  testWidgets('the chapters lock is grey while its save is in flight', (
    tester,
  ) async {
    final repo = _bookRepo();
    repo.lockedFieldsByPid['bk-1'] = {'chapters'};
    final gate = Completer<void>();
    repo.setItemLocksGate = gate;
    await _pump(tester, _container(repo), pid: 'bk-1');

    final lock = find.bySemanticsIdentifier(SemanticsIds.fieldLock('chapters'));
    await tester.ensureVisible(lock);
    await tester.pumpAndSettle();
    final colors = WaxColors.of(tester.element(lock));
    Color? tint() => tester
        .widget<WaxIcon>(
          find.descendant(of: lock, matching: find.byType(WaxIcon)),
        )
        .color;
    expect(tint(), colors.accent, reason: 'locked, and pressable');

    await tester.tap(lock);
    await tester.pump();
    expect(tint(), colors.textDisabled, reason: 'unavailable mid-save');

    gate.complete();
    await tester.pumpAndSettle();
    expect(repo.setItemLocksCalls.single.locked, isFalse);
  });

  testWidgets('a busy cover slot draws its running action busy, under the '
      'scrim', (tester) async {
    final repo = _repo()
      ..artRoles.add(
        const ArtRoleInfo(role: 'back', locked: true, roleLocked: false),
      );
    final gate = Completer<void>();
    repo.setItemLocksGate = gate;
    await _pump(tester, _container(repo, picker: _ImagePicker(_png())));

    final slot = find.bySemanticsIdentifier(SemanticsIds.artSlot('back'));
    final pin = find.bySemanticsIdentifier(SemanticsIds.artLockRole('back'));
    final set = find.bySemanticsIdentifier(SemanticsIds.artSlotSet('back'));
    final clear = find.bySemanticsIdentifier(SemanticsIds.artSlotClear('back'));
    await tester.ensureVisible(pin);
    await tester.pumpAndSettle();
    final scrim = WaxColors.of(tester.element(slot)).scrim;
    bool dimmed() => tester
        .widgetList<ColoredBox>(
          find.descendant(of: slot, matching: find.byType(ColoredBox)),
        )
        .any((box) => box.color == scrim.withValues(alpha: 0.6));
    Finder spinnerIn(Finder control) =>
        find.descendant(of: control, matching: find.byType(WaxSpinner));
    expect(dimmed(), isFalse);

    await tester.tap(pin);
    await tester.pump();
    expect(dimmed(), isTrue);
    expect(spinnerIn(pin), findsOneWidget);
    expect(spinnerIn(set), findsNothing);
    expect(spinnerIn(clear), findsNothing);
    // The front tile's set waits for it rather than starting beside it.
    final front = waxControl<WaxIconButton>(SemanticsIds.artSlotSet('front'));
    expect(tester.widget<WaxIconButton>(front).onPressed, isNull);

    gate.complete();
    await tester.pumpAndSettle();
    expect(dimmed(), isFalse);
    expect(spinnerIn(pin), findsNothing);
    expect(tester.widget<WaxIconButton>(front).onPressed, isNotNull);
  });

  testWidgets('an empty preview applies as the blind fetch', (tester) async {
    // "Fetch anyway" promises the one-shot: an empty-but-present
    // proposal would commit nothing and swallow the skip reasons.
    final repo = _repo();
    await _pump(tester, _container(repo));

    final enrich = find.bySemanticsIdentifier(SemanticsIds.metadataEnrich);
    await tester.ensureVisible(enrich);
    await tester.pumpAndSettle();
    await tester.tap(enrich);
    await tester.pumpAndSettle();
    // The one line says why fetching can still help; no tip repeats it.
    expect(
      find.text('Nothing new. Built-in sources may still fill gaps.'),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.enrichPreview),
        matching: find.byType(WaxInfoTip),
      ),
      findsNothing,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.enrichPreviewApply),
    );
    await tester.pumpAndSettle();

    expect(repo.enrichItemCalls.single.proposal, isNull);
  });

  test('parseTimecodeMs reads garbage as unparsed, never throws', () {
    // Both shapes threw before they were tryParsed: a 400-digit number
    // parses to infinity and round() throws on it, and a 20-digit
    // minute overflows the int parse.
    expect(parseTimecodeMs('9' * 400), isNull);
    expect(parseTimecodeMs('${'9' * 20}:00'), isNull);
    expect(parseTimecodeMs('1:02:03'), 3723000);
    expect(parseTimecodeMs('90'), 90000);
  });

  test('untouched chapter rows adopt refetched marks', () {
    TestWidgetsFlutterBinding.ensureInitialized();
    final draft = MetadataDraft();
    addTearDown(draft.dispose);
    ItemMetadata metadataWith(List<ChapterMark> chapters) => ItemMetadata(
      pid: 'bk-1',
      mediaType: MediaType.audiobook,
      fields: const {},
      chapters: chapters,
    );
    MetadataEditorState stateWith(List<ChapterMark> chapters) =>
        MetadataEditorState(
          metadata: metadataWith(chapters),
          kindFields: const KindFields(kind: MediaType.audiobook, fields: []),
        );

    const before = [ChapterMark(index: 0, title: 'One', startMs: 0)];
    const after = [ChapterMark(index: 0, title: 'Renamed', startMs: 0)];
    draft.chapterRows(before);

    // Untouched rows reseed from the moved marks: without this the next
    // save would write the stale list back over them.
    draft.adopt(stateWith(after));
    expect(draft.chapterRows(after).single.titleController.text, 'Renamed');
    expect(draft.changes(stateWith(after)).chapters, isNull);

    // A typed row is the user's and outranks the refetch.
    draft.chapterRows(after).single.titleController.text = 'Mine';
    draft.adopt(stateWith(before));
    expect(draft.chapterRows(before).single.titleController.text, 'Mine');
  });

  test('a millisecond start survives an untouched round trip', () {
    // The visible stamp is whole seconds, so an untouched row must
    // answer its stored precision rather than the floor of its text.
    final draft = MetadataDraft();
    addTearDown(draft.dispose);
    final rows = draft.chapterRows(const [
      ChapterMark(index: 0, title: 'One', startMs: 12500),
      ChapterMark(index: 1, title: 'Two', startMs: 61500),
    ]);
    expect(rows[0].startMs, 12500);

    // A typed stamp is the user's, at the second granularity they see.
    rows[0].startController.text = '0:11';
    expect(rows[0].startMs, 11000);
  });

  group('the save bar while a write runs', () {
    Future<FakeRepository> edited(WidgetTester tester) async {
      final repo = _repo();
      await _pump(tester, _container(repo));
      final title = find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.metadataField('title')),
        matching: find.byType(EditableText),
      );
      await tester.enterText(title.first, 'New Title');
      await tester.pumpAndSettle();
      return repo;
    }

    WaxButton save(WidgetTester tester) => tester.widget<WaxButton>(
      waxControl<WaxButton>(SemanticsIds.metadataSave),
    );

    testWidgets('another write leaves Save unavailable, not live', (
      tester,
    ) async {
      final repo = await edited(tester);
      final gate = repo.setItemLocksGate = Completer<void>();
      final lock = find.bySemanticsIdentifier(SemanticsIds.fieldLock('artist'));
      await tester.ensureVisible(lock);
      await tester.pumpAndSettle();
      await tester.tap(lock);
      await tester.pump();

      expect(
        save(tester).onPressed,
        isNull,
        reason: 'a press would be dropped',
      );
      expect(save(tester).busy, isFalse, reason: 'the lock is not its work');
      gate.complete();
      await tester.pumpAndSettle();
      expect(save(tester).onPressed, isNotNull);
    });

    testWidgets('its own save draws busy', (tester) async {
      final repo = await edited(tester);
      final gate = repo.editItemMetadataGate = Completer<void>();
      final button = waxControl<WaxButton>(SemanticsIds.metadataSave);
      await tester.ensureVisible(button);
      await tester.pumpAndSettle();
      await tester.tap(button);
      await tester.pump();

      expect(save(tester).busy, isTrue);
      gate.complete();
      await tester.pumpAndSettle();
    });
  });

  // The banner beside Save is on the form, so a save that lands without it
  // on screen has to say the files kept their old tags.
  for (final left in <bool>[false, true]) {
    testWidgets('files a save could not write are on the bell'
        '${left ? ', the editor left' : ' and in the banner'}', (tester) async {
      final repo = _repo(admin: true)
        ..itemWriteBackFailures = const [
          WriteBackFailure(filePid: 'fl-1', path: 'a.flac', reason: 'denied'),
        ]
        ..editItemMetadataGate = Completer<void>();
      final container = _container(repo);
      await container.read(authControllerProvider.future);
      await _pump(tester, container);
      final raised = _raised(container);
      final writeBack = find.bySemanticsIdentifier(
        SemanticsIds.metadataWriteback,
      );
      await tester.ensureVisible(writeBack);
      await tester.pumpAndSettle();
      await tester.tap(writeBack);
      await tester.pumpAndSettle();
      await tester.enterText(_field('title'), 'New Title');
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.metadataSave));
      await tester.pump();

      if (left) await leaveScreen(tester, container);
      repo.editItemMetadataGate!.complete();
      await tester.pumpAndSettle();

      final warning = AppLocalizationsEn().metadataWriteBackWarning;
      expect(raised.map(shellMessageText), [warning]);
      expect(reportedOnBell(container), [
        '$warning\nNew Title: Title\na.flac: denied',
      ]);
      expect(find.text(warning), left ? findsNothing : findsOneWidget);
    });
  }
}

/// A one-file audiobook with two stored chapters, for the chapter
/// editor tests. The second start is deliberately not a whole second,
/// and the default is one part - the server synthesizes a part for a
/// partless book, so zero is a shape it can never return and a fixture
/// holding it would green-light a parts.isNotEmpty guard that hides
/// the editor from every real book.
FakeRepository _bookRepo({
  List<BookPart> parts = const [
    BookPart(index: 0, startMs: 0, durationMs: 200000),
  ],
}) {
  final repo = FakeRepository(
    items: [
      testItem('bk-1', mediaType: MediaType.audiobook, title: 'The Long Walk'),
    ],
  );
  repo.metadataFields = const MetadataFields(
    kinds: [
      KindFields(
        kind: MediaType.audiobook,
        fields: [EditableField(name: 'title', writeBack: true)],
      ),
    ],
    entityTypes: [],
  );
  repo.itemFieldsByPid['bk-1'] = {'title': 'The Long Walk'};
  repo.chaptersByPid['bk-1'] = const [
    ChapterMark(index: 0, title: 'One', startMs: 0, endMs: 61500),
    ChapterMark(index: 1, title: 'Two', startMs: 61500),
  ];
  repo.books['bk-1'] = BookDetail(
    pid: 'bk-1',
    title: 'The Long Walk',
    durationMs: 200000,
    chapters: repo.chaptersByPid['bk-1']!,
    parts: parts,
  );
  return repo;
}

/// The canonical 1x1 transparent PNG, so the preview's cover thumbnail
/// decodes rather than exercising the error builder.
final _onePixelPng = Uint8List.fromList(const [
  0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D, //
  0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, //
  0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4, 0x89, 0x00, 0x00, 0x00, //
  0x0D, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9C, 0x62, 0x00, 0x01, 0x00, 0x00, //
  0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00, 0x00, 0x00, 0x00, 0x49, //
  0x45, 0x4E, 0x44, 0xAE, 0x42, 0x60, 0x82, //
]);
