import 'dart:async';
import 'dart:typed_data';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/l10n/explain_error.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/library/item_delete.dart';
import 'package:waxdeck/src/library/item_detach.dart';
import 'package:waxdeck/src/library/item_kind.dart';
import 'package:waxdeck/src/metadata/album_pane.dart';
import 'package:waxdeck/src/metadata/artwork_manager.dart';
import 'package:waxdeck/src/metadata/bulk_pane.dart';
import 'package:waxdeck/src/metadata/entity_editor_screen.dart';
import 'package:waxdeck/src/metadata/metadata_screen.dart';
import 'package:waxdeck/src/notifications/notifications_binder.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/shell/sheet_note.dart';
import 'package:waxdeck/src/sync/server_event_bus.dart';
import 'package:waxdeck/src/sync/sync_providers.dart';
import 'package:waxdeck/src/uploads/add_to_library.dart';
import 'package:waxdeck/src/uploads/file_picker_port.dart';
import 'package:waxdeck/src/uploads/uploads_controller.dart';
import 'package:waxdeck/src/uploads/uploads_screen.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'fakes.dart';
import 'left_page.dart';

/// Every failure and warning the editors, the uploads and the library's
/// actions have is an unread row on the bell while the page that asked is
/// still open, and the same work done again takes it away.
final _en = AppLocalizationsEn();

const _refusal = WaxDeckApiException(
  code: 'unavailable',
  message: 'the server is restarting',
);
final _said = explainError(_en, _refusal);

const _admin = SessionState(
  authenticated: true,
  user: WaxDeckUser(
    id: 'us-1',
    username: 'ada',
    roles: ['admin'],
    uploadEnabled: true,
  ),
);

const _unwritten = [
  WriteBackFailure(filePid: 'fl-1', path: 'a.flac', reason: 'denied'),
  WriteBackFailure(filePid: 'fl-2', path: 'b.flac', reason: 'denied'),
];
const _lines = ['a.flac: denied', 'b.flac: denied'];

const _album = 'al-01JZX5N8QW3F4V9T2B7KDEXAMPLE';
const _artist = 'ar-01JZX5N8QW3F4V9T2B7KD3M9R6';
const _survivor = 'ar-01JZX5N8QW3F4V9T2B7KDEVENS';

FakeRepository _repo() =>
    FakeRepository(
        sessionState: _admin,
        items: [
          testItem('tr-1', title: 'Salt Harbour'),
          testItem('tr-2', title: 'Nightjar'),
        ],
      )
      ..itemFieldsByPid.addAll({
        'tr-1': {'title': 'Salt Harbour'},
        'tr-2': {'title': 'Nightjar'},
      });

/// A picker for one image, or for [files] of audio.
class _Picker implements FilePickerPort {
  _Picker([this.files = const []]);

  final List<PickedAudioFile> files;
  Exception? unreadable;

  @override
  bool get canPickFolders => true;

  @override
  Future<List<PickedAudioFile>> pickAudioFiles({
    String audioLabel = '',
    String anyLabel = '',
    UploadFormatSets formats = const UploadFormatSets(),
  }) async => files;

  @override
  Future<FolderPick> pickAudioFolder({
    UploadFormatSets formats = const UploadFormatSets(),
  }) async => FolderPick(files: files);

  @override
  Future<PickedAudioFile?> pickFile({
    required Set<String> extensions,
    required String label,
    String anyLabel = '',
  }) async => PickedAudioFile(
    name: 'cover.png',
    size: 64,
    openRead: ([int? start, int? end]) => switch (unreadable) {
      final error? => Stream<List<int>>.error(error),
      null => Stream<List<int>>.value(Uint8List(64)),
    },
  );
}

PickedAudioFile _audio(String name, {int size = 64, String dir = ''}) =>
    PickedAudioFile(
      name: name,
      size: size,
      relativeDir: dir,
      openRead: ([int? start, int? end]) =>
          Stream<List<int>>.value(Uint8List((end ?? size) - (start ?? 0))),
    );

/// Answers a save of the lyrics with [said].
class _Lyrics extends FakeRepository {
  _Lyrics()
    : super(
        sessionState: _admin,
        items: [testItem('tr-1', title: 'Salt Harbour')],
      );

  List<String> said = const [];

  @override
  Future<MetadataEditResult> setItemLyrics(
    String pid, {
    String? lrc,
    String? plain,
    bool writeBack = false,
    bool lock = true,
    bool force = false,
  }) async {
    await super.setItemLyrics(pid, lrc: lrc, plain: plain);
    return MetadataEditResult(applied: true, warnings: said);
  }
}

/// The bell's problems, each its words, the lines of what is still open, then
/// the rest, and every one unread.
List<List<String>> _kept(ProviderContainer container) {
  final rows = bellRows(container).where((row) => row.problem);
  for (final row in rows) {
    expect(row.read, isFalse, reason: row.text);
  }
  return [
    for (final row in rows) [row.text!, ...row.openNames, ...row.details],
  ];
}

List<ShellMessage> _raised(ProviderContainer container) {
  final raised = <ShellMessage>[];
  container.listen(shellMessagesProvider, (_, next) {
    if (next != null) raised.add(next);
  });
  return raised;
}

Future<ProviderContainer> _open(
  WidgetTester tester,
  Widget screen,
  FakeRepository repo, {
  FilePickerPort? picker,
  ServerEventBus? bus,
}) {
  tester.view.physicalSize = const Size(900, 3000);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return openPushed(
    tester,
    screen,
    repo,
    extra: [
      filePickerProvider.overrideWithValue(picker),
      if (bus != null) ...[
        serverEventBusProvider.overrideWithValue(bus),
        syncEngineProvider.overrideWithValue(null),
      ],
    ],
  );
}

Future<void> _press(WidgetTester tester, String id) async {
  final target = find.bySemanticsIdentifier(id);
  await tester.ensureVisible(target);
  await tester.pumpAndSettle();
  await tester.tap(target);
  await tester.pumpAndSettle();
}

Future<void> _type(WidgetTester tester, String field, String text) async {
  final target = find.bySemanticsIdentifier(SemanticsIds.metadataField(field));
  await tester.ensureVisible(target);
  await tester.enterText(target, text);
  await tester.pumpAndSettle();
}

/// A page with one button, which runs [ask].
Widget _asking(Future<void> Function(BuildContext, WidgetRef) ask) => Scaffold(
  body: Center(
    child: Consumer(
      builder: (context, ref, _) => WaxButton(
        label: 'Ask',
        onPressed: () => unawaited(ask(context, ref)),
      ),
    ),
  ),
);

Future<void> _ask(WidgetTester tester) async {
  await tester.tap(find.text('Ask'));
  await tester.pumpAndSettle();
}

void main() {
  testWidgets('an item deleted takes what was said of it with it', (
    tester,
  ) async {
    final container = await _open(
      tester,
      _asking((context, ref) => confirmDeleteItem(context, pid: 'tr-1')),
      _repo(),
    );
    for (final pid in const ['tr-1', 'tr-2']) {
      for (final (channel, subject) in [
        (ShellChannel.startRetry, pid),
        (ShellChannel.skippedUnplayable, pid),
        (ShellChannel.playback, 'move:$pid'),
        (ShellChannel.queue, 'gone:$pid'),
        (ShellChannel.queue, 'drop:$pid'),
        (ShellChannel.rating, 'star:$pid'),
        (ShellChannel.rating, 'rating:$pid'),
        (ShellChannel.itemKind, 'kind:${ulidOf(pid)}'),
        (ShellChannel.itemDetach, pid),
        (ShellChannel.pins, pid),
        (ShellChannel.shares, pid),
        (ShellChannel.instantMix, pid),
        (ShellChannel.similarTracks, pid),
        (ShellChannel.spokenEffects, pid),
        (ShellChannel.episodes, 'fetch:$pid'),
        (ShellChannel.episodes, 'played:$pid'),
        (ShellChannel.bookTools, 'merge:$pid'),
        (ShellChannel.bookTools, 'split:$pid'),
        (ShellChannel.bookPosition, 'finish:$pid'),
        (ShellChannel.bookSettings, pid),
        (ShellChannel.bookmarks, 'add:$pid'),
      ]) {
        keepProblems(container, channel, [subject]);
      }
    }
    final other = bellWords(container).take(21).toList();
    await _ask(tester);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.itemDeleteConfirm),
    );
    await tester.pumpAndSettle();
    expect(bellWords(container), other);
  });

  group('the item editor', () {
    testWidgets('keeps the files a save could not write, each named, until a '
        'save writes them', (tester) async {
      final repo = _repo()..itemWriteBackFailures = _unwritten;
      final container = await _open(
        tester,
        const MetadataScreen(pid: 'tr-1'),
        repo,
      );
      await _press(tester, SemanticsIds.metadataWriteback);
      await _type(tester, 'title', 'Salt Harbor');
      await _press(tester, SemanticsIds.metadataSave);
      expect(_kept(container), [
        [_en.metadataWriteBackWarning, 'Salt Harbor: Title', ..._lines],
      ]);
      expect(find.text('a.flac: denied'), findsOneWidget, reason: 'the form');

      repo
        ..itemWriteBackFailures = const []
        ..lockedFieldsByPid.clear();
      await _type(tester, 'title', 'Salt Harbors');
      await _press(tester, SemanticsIds.metadataSave);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('keeps the title a file still lacks through a save of '
        'another field', (tester) async {
      final repo = _repo()..itemWriteBackFailures = _unwritten;
      final container = await _open(
        tester,
        const MetadataScreen(pid: 'tr-1'),
        repo,
      );
      await _press(tester, SemanticsIds.metadataWriteback);
      await _type(tester, 'title', 'Salt Harbor');
      await _press(tester, SemanticsIds.metadataSave);
      repo
        ..itemWriteBackFailures = const []
        ..lockedFieldsByPid.clear();
      await _type(tester, 'year', '1999');
      await _press(tester, SemanticsIds.metadataSave);
      expect(_kept(container).single, [
        _en.metadataWriteBackWarning,
        'Salt Harbor: Title',
        ..._lines,
      ], reason: 'the title is not there');

      await _type(tester, 'title', 'Salt Harbors');
      await _press(tester, SemanticsIds.metadataSave);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('keeps what the lyrics were warned of until they are saved '
        'again, beside the files that kept their tags', (tester) async {
      const warned = 'lrc line 2: no timed lyric, skipped';
      final repo = _Lyrics()..itemWriteBackFailures = _unwritten;
      final container = await _open(
        tester,
        const MetadataScreen(pid: 'tr-1'),
        repo,
      );
      Future<void> lyrics(String text) async {
        final field = find.bySemanticsIdentifier(SemanticsIds.lyricsField);
        await tester.ensureVisible(field);
        await tester.enterText(field, text);
        await tester.pumpAndSettle();
        await _press(tester, SemanticsIds.metadataSave);
      }

      await _press(tester, SemanticsIds.metadataWriteback);
      await _type(tester, 'title', 'Salt Harbor');
      await _press(tester, SemanticsIds.metadataSave);
      repo.said = const [warned];
      await lyrics('[00:01.00]one\nno time');
      expect(_kept(container), [
        [warned, 'Salt Harbor: Lyrics'],
        [_en.metadataWriteBackWarning, 'Salt Harbor: Title', ..._lines],
      ]);

      // Without write-back, which is how most lyrics are saved.
      repo.said = const [];
      await _press(tester, SemanticsIds.metadataWriteback);
      await lyrics('[00:01.00]one\n[00:02.00]two');
      expect(_kept(container), [
        [_en.metadataWriteBackWarning, 'Salt Harbor: Title', ..._lines],
      ]);
    });

    testWidgets('keeps a save the server never took, said beside Save too, '
        'until it lands', (tester) async {
      final repo = _repo()..commitError = _refusal;
      final container = await _open(
        tester,
        const MetadataScreen(pid: 'tr-1'),
        repo,
      );
      await _type(tester, 'title', 'Salt Harbor');
      await _press(tester, SemanticsIds.metadataSave);
      expect(_kept(container).single, [_said, 'Salt Harbour: Save']);
      expect(
        find.descendant(of: find.byType(SheetNote), matching: find.text(_said)),
        findsOneWidget,
      );

      repo.commitError = null;
      await _press(tester, SemanticsIds.metadataSave);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('says a refusal of what was typed beside Save alone', (
      tester,
    ) async {
      final repo = _repo();
      final container = await _open(
        tester,
        const MetadataScreen(pid: 'tr-1'),
        repo,
      );
      final raised = _raised(container);
      repo.commitError = const WaxDeckApiException(
        code: 'invalid-request',
        message: 'the year is no year',
        statusCode: 400,
      );
      await _type(tester, 'title', 'Salt Harbor');
      await _press(tester, SemanticsIds.metadataSave);
      expect(
        find.descendant(
          of: find.byType(SheetNote),
          matching: find.text('the year is no year'),
        ),
        findsOneWidget,
      );
      expect(raised, isEmpty);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('keeps a refused rematch, until one is queued', (tester) async {
      final repo = _repo();
      final container = await _open(
        tester,
        const MetadataScreen(pid: 'tr-1'),
        repo,
      );
      repo.metadataError = _refusal;
      await _press(tester, SemanticsIds.metadataRematch);
      expect(_kept(container).single, [_said, 'Salt Harbour: Rematch']);
      repo.metadataError = null;
      await _press(tester, SemanticsIds.metadataRematch);
      expect(bellRows(container), isEmpty);
    });
  });

  group('the artwork', () {
    /// The manager in a sheet over the page, its cover written to the file.
    Future<ProviderContainer> openSheet(
      WidgetTester tester,
      FakeRepository repo,
      _Picker picker, {
      Widget manager = const ArtworkManager(
        pid: 'tr-1',
        title: 'Salt Harbour',
        hasArtwork: false,
        writeBack: true,
      ),
    }) async {
      final container = await _open(
        tester,
        _asking(
          (context, ref) => showWaxSheet<void>(
            context: context,
            builder: (_) => SingleChildScrollView(child: manager),
          ),
        ),
        repo,
        picker: picker,
      );
      await _ask(tester);
      return container;
    }

    final set = SemanticsIds.artSlotSet('front');

    testWidgets('a cover its file would not take is said in the sheet and '
        'kept, until the file takes one', (tester) async {
      final repo = _repo()..setItemArtworkFailures = _unwritten;
      final container = await openSheet(tester, repo, _Picker());
      await _press(tester, set);
      const said =
          "Front cover replaced, but the file's tags could not be "
          'updated';
      expect(
        find.descendant(of: find.byType(SheetNote), matching: find.text(said)),
        findsOneWidget,
      );
      expect(_kept(container), [
        [said, 'Salt Harbour', ..._lines],
      ]);

      repo.setItemArtworkFailures = const [];
      await _press(tester, set);
      expect(bellRows(container), isEmpty);
    });

    testWidgets("a release's cover some files would not take is kept as an "
        "upload's is, until they take one", (tester) async {
      final repo = _repo()..artworkRefreshFailures = _unwritten;
      final container = await openSheet(
        tester,
        repo,
        _Picker(),
        manager: const ArtworkManager(
          pid: 'al-1',
          title: 'Long Exposure',
          hasArtwork: false,
          entityType: 'album',
          writeBack: true,
          releaseCover: true,
        ),
      );
      await _press(tester, SemanticsIds.artReleaseCover);
      expect(_kept(container), [
        [
          "Front cover replaced, but the file's tags could not be updated",
          'Long Exposure',
          ..._lines,
        ],
      ]);

      repo.artworkRefreshFailures = const [];
      await _press(tester, SemanticsIds.artReleaseCover);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('an image that could not be read is kept, until one is set', (
      tester,
    ) async {
      final picker = _Picker()..unreadable = Exception('denied');
      final container = await openSheet(tester, _repo(), picker);
      await _press(tester, set);
      expect(_kept(container).single, [
        'cover.png could not be read',
        'Salt Harbour: Front cover',
      ]);
      picker.unreadable = null;
      await _press(tester, set);
      expect(bellRows(container), isEmpty);
    });
  });

  group("a record's editor", () {
    FakeRepository entities() => _repo()
      ..entityCards[_artist] = const EntityCard(
        pid: _artist,
        kind: EntityCardKind.artist,
        title: 'The Bree Trio',
      )
      ..entityCards[_survivor] = const EntityCard(
        pid: _survivor,
        kind: EntityCardKind.artist,
        title: 'Bree Trio',
      );

    Future<ProviderContainer> openArtist(
      WidgetTester tester,
      FakeRepository repo,
    ) => _open(
      tester,
      const EntityEditorScreen(entity: EditableEntity.artist, pid: _artist),
      repo,
    );

    testWidgets("a merge says its good news, and what its files kept in a "
        'problem of its own', (tester) async {
      final repo = entities()
        ..entityEditResult = const MetadataEditResult(
          applied: true,
          mergedInto: _survivor,
          writeBackFailures: _unwritten,
        );
      final container = await openArtist(tester, repo);
      final raised = _raised(container);
      await _type(tester, 'sort', 'Bree Trio, The');
      await _press(tester, SemanticsIds.metadataSave);

      expect(
        [for (final m in raised) shellMessageText(m)],
        [_en.musicAlbumEditorSaved, _en.metadataWriteBackWarning],
      );
      expect(raised.first.problem, isFalse);
      expect(_kept(container), [
        [_en.metadataWriteBackWarning, 'The Bree Trio: Sort name', ..._lines],
      ]);
    });

    testWidgets('a merge takes what the record it took owed off, and leaves '
        'what the survivor owes', (tester) async {
      final repo = entities()
        ..entityEditResult = const MetadataEditResult(
          applied: true,
          writeBackFailures: _unwritten,
        );
      final container = await openArtist(tester, repo);
      await _press(tester, SemanticsIds.metadataWriteback);
      await _type(tester, 'sort', 'Bree Trio, The');
      await _press(tester, SemanticsIds.metadataSave);
      expect(
        [for (final row in bellRows(container)) row.location],
        [WaxRoute.metadata(_artist)],
      );

      repo.entityEditResult = const MetadataEditResult(
        applied: true,
        mergedInto: _survivor,
        writeBackFailures: _unwritten,
      );
      await _type(tester, 'sort', 'Bree Trio');
      await _press(tester, SemanticsIds.metadataSave);
      expect(
        [
          for (final row in bellRows(container))
            if (row.problem) row.location,
        ],
        [WaxRoute.metadata(_survivor)],
      );
    });

    testWidgets("what Health's fix has written leaves the bell and the bar, "
        'and what is owed still stays', (tester) async {
      final bus = ServerEventBus();
      addTearDown(bus.dispose);
      final repo = entities()
        ..entityEditResult = const MetadataEditResult(
          applied: true,
          writeBackFailures: _unwritten,
        );
      final container = await _open(
        tester,
        const ShellMessageHost(
          child: EntityEditorScreen(
            entity: EditableEntity.artist,
            pid: _artist,
          ),
        ),
        repo,
        bus: bus,
      );
      final alive = container.listen(notificationsBinderProvider, (_, _) {});
      addTearDown(alive.close);
      await tester.pump();
      keepProblems(container, ShellChannel.tagsOwed, ['title:tr-1']);
      await _press(tester, SemanticsIds.metadataWriteback);
      await _type(tester, 'sort', 'Bree Trio, The');
      await _press(tester, SemanticsIds.metadataSave);
      expect(bellRows(container), hasLength(2));
      final bar = find.text(_en.metadataWriteBackWarning);
      expect(bar, findsOneWidget);

      // The sweep as the save ended: nothing is written yet.
      repo.tagsOwedByPid.addAll({
        _artist: const TagsOwed(
          pid: _artist,
          keys: ['artist.sort'],
          unwritten: true,
        ),
        'tr-1': const TagsOwed(pid: 'tr-1', keys: ['title'], unwritten: false),
      });
      Future<void> tell() async {
        bus.add(const ServerSyncEvent(kind: 'health'));
        await tester.pump(const Duration(milliseconds: 400));
        await tester.pumpAndSettle();
      }

      await tell();
      expect(bellRows(container), hasLength(2));
      expect(bar, findsOneWidget);

      repo.tagsOwedByPid.remove(_artist);
      await tell();
      expect(bellWords(container), ['tagsOwed title:tr-1']);
      expect(bar, findsNothing);
    });

    testWidgets('an ID its files still name is kept, until it is written', (
      tester,
    ) async {
      final repo = entities()
        ..entityEditResult = const MetadataEditResult(
          applied: true,
          stripsOwed: 2,
        );
      final container = await openArtist(tester, repo);
      final raised = _raised(container);
      await _type(tester, 'sort', 'Bree Trio, The');
      await _press(tester, SemanticsIds.metadataSave);
      expect(_kept(container).single.skip(1), ['The Bree Trio']);

      // The write refused leaves both said: what is owed, and why not yet.
      repo.metadataError = _refusal;
      final write = raised.single.onAction!;
      write();
      await tester.pumpAndSettle();
      expect(bellRows(container).map((row) => row.text), contains(_said));
      expect(_kept(container), hasLength(2));
      expect(
        _kept(container),
        contains(equals([_said, 'The Bree Trio: Write to files'])),
      );

      repo
        ..metadataError = null
        ..entityEditResult = const MetadataEditResult(applied: true);
      write();
      await tester.pumpAndSettle();
      expect(bellRows(container), isEmpty);
    });

    testWidgets('a save the server never took is kept while the form is '
        'there, and so is a rename, each until it lands', (tester) async {
      final repo = entities()..metadataError = _refusal;
      final container = await openArtist(tester, repo);
      await _type(tester, 'sort', 'Bree Trio, The');
      await _press(tester, SemanticsIds.metadataSave);
      expect(_kept(container).single.first, _said);

      final name = find.bySemanticsIdentifier(
        SemanticsIds.entityRenameField('name'),
      );
      await tester.ensureVisible(name);
      await tester.enterText(name, 'Bree Quartet');
      await tester.pumpAndSettle();
      Future<void> rename() async {
        await _press(tester, SemanticsIds.entityRenameApply);
        await _press(tester, SemanticsIds.entityRenameConfirm);
      }

      await rename();
      expect(
        find.descendant(of: find.byType(SheetNote), matching: find.text(_said)),
        findsNWidgets(2),
        reason: 'each form says its own',
      );
      expect(bellRows(container).single.count, 2);
      expect(_kept(container).single, [
        _said,
        'The Bree Trio: Name',
        'The Bree Trio: Save',
      ]);

      repo.metadataError = null;
      await _press(tester, SemanticsIds.metadataSave);
      expect(_kept(container), hasLength(1), reason: 'not renamed yet');
      await rename();
      expect(bellRows(container), isEmpty);
    });

    testWidgets('a value the server will not take is said beside Save '
        'alone, and so is a name', (tester) async {
      final repo = entities()
        ..metadataError = const WaxDeckApiException(
          code: 'conflict',
          message: 'the name is taken',
          statusCode: 409,
        );
      final container = await openArtist(tester, repo);
      await _type(tester, 'sort', 'Bree Trio, The');
      await _press(tester, SemanticsIds.metadataSave);
      expect(find.text('the name is taken'), findsOneWidget);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('an ID and a sort name no file took stay until each is '
        'written', (tester) async {
      final repo = entities()
        ..entityEditResult = const MetadataEditResult(
          applied: true,
          stripsOwed: 2,
          writeBackFailures: _unwritten,
        );
      final container = await openArtist(tester, repo);
      await _press(tester, SemanticsIds.metadataWriteback);
      await _type(tester, 'sort', 'Bree Trio, The');
      await _press(tester, SemanticsIds.metadataSave);
      expect(_kept(container).single.skip(1), [
        'The Bree Trio',
        'The Bree Trio: Sort name',
        ..._lines,
      ]);

      repo.entityEditResult = const MetadataEditResult(applied: true);
      const id = 'cc197bad-dc9c-440d-a5b5-d52ba2e14234';
      await _type(tester, 'mbid', id);
      await _press(tester, SemanticsIds.metadataSave);
      expect(_kept(container), hasLength(1), reason: 'no sort name there');
      await _type(tester, 'sort', 'Bree Trio');
      await _press(tester, SemanticsIds.metadataSave);
      expect(bellRows(container), isEmpty);
    });

    testWidgets("keeps a label an album's files lack through a save of "
        'another field', (tester) async {
      final repo = _repo()
        ..albums[_album] = const AlbumDetail(
          pid: _album,
          title: 'Long Exposure',
          itemCount: 2,
        )
        ..entityEditResult = const MetadataEditResult(
          applied: true,
          writeBackFailures: _unwritten,
        );
      final container = await _open(
        tester,
        Scaffold(
          body: AlbumPane(
            pid: _album,
            onDirtyChanged: (_) {},
            follow: () => null,
          ),
        ),
        repo,
      );
      await _press(tester, SemanticsIds.metadataWriteback);
      await _type(tester, 'label', 'Harbour');
      await _press(tester, SemanticsIds.metadataSave);
      expect(_kept(container), hasLength(1));

      repo.entityEditResult = const MetadataEditResult(applied: true);
      await _type(tester, 'barcode', '036000291452');
      await _press(tester, SemanticsIds.metadataSave);
      expect(_kept(container).single.skip(1), [
        'Long Exposure: Label',
        ..._lines,
      ], reason: 'the label is not there');
      await _type(tester, 'label', 'Harbour Records');
      await _press(tester, SemanticsIds.metadataSave);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('an album that could not be filled in is kept under its own '
        'name, until a fill works', (tester) async {
      final repo = _repo()
        ..albums[_album] = const AlbumDetail(
          pid: _album,
          title: 'Long Exposure',
          mbid: 'cc197bad-dc9c-440d-a5b5-d52ba2e14234',
          mayFill: true,
          itemCount: 2,
        );
      final container = await _open(
        tester,
        Scaffold(
          body: AlbumPane(
            pid: _album,
            onDirtyChanged: (_) {},
            follow: () => null,
          ),
        ),
        repo,
      );
      const named = 'Long Exposure: Fill in from the release';
      Future<void> fill() => _press(tester, SemanticsIds.albumFill);
      Future<void> works() async {
        repo.albumFillResult = const AlbumFill(filled: [], unanswered: false);
        await fill();
        expect(bellRows(container), isEmpty);
      }

      repo.albumFillResult = const AlbumFill(filled: [], unanswered: true);
      await fill();
      expect(_kept(container), [
        [_en.musicAlbumFillUnanswered, named],
      ]);
      await works();

      repo.albumFillResult = const AlbumFill(
        filled: [],
        unanswered: false,
        unknownRelease: true,
      );
      await fill();
      expect(_kept(container), [
        [_en.musicAlbumFillUnknownAdmin, named],
      ]);
      await works();

      repo.metadataError = _refusal;
      await fill();
      expect(_kept(container), [
        [_said, named],
      ]);
      repo.metadataError = null;
      await works();
    });

    for (final (name, id) in [
      ('put right', '11111111-dc9c-440d-a5b5-d52ba2e14234'),
      ('cleared', ''),
    ]) {
      testWidgets('a release ID MusicBrainz does not know is told of until it '
          'is $name', (tester) async {
        final repo = _repo()
          ..albums[_album] = const AlbumDetail(
            pid: _album,
            title: 'Long Exposure',
            mbid: 'cc197bad-dc9c-440d-a5b5-d52ba2e14234',
            mayFill: true,
            itemCount: 2,
          )
          ..albumFillResult = const AlbumFill(
            filled: [],
            unanswered: false,
            unknownRelease: true,
          );
        final container = await _open(
          tester,
          Scaffold(
            body: AlbumPane(
              pid: _album,
              onDirtyChanged: (_) {},
              follow: () => null,
            ),
          ),
          repo,
        );
        await _press(tester, SemanticsIds.albumFill);
        await _type(tester, 'label', 'Harbour');
        await _press(tester, SemanticsIds.metadataSave);
        expect(_kept(container), hasLength(1), reason: 'the ID is the same');

        await _type(tester, 'mbid', id);
        await _press(tester, SemanticsIds.metadataSave);
        expect(bellRows(container), isEmpty);
      });
    }

    testWidgets("an album's media is on no list of what its files lack", (
      tester,
    ) async {
      final repo = _repo()
        ..albums[_album] = const AlbumDetail(
          pid: _album,
          title: 'Long Exposure',
          mbid: 'cc197bad-dc9c-440d-a5b5-d52ba2e14234',
          mayFill: true,
          itemCount: 2,
        );
      final container = await _open(
        tester,
        Scaffold(
          body: AlbumPane(
            pid: _album,
            onDirtyChanged: (_) {},
            follow: () => null,
          ),
        ),
        repo,
      );
      await _press(tester, SemanticsIds.metadataWriteback);
      Future<void> save(MetadataEditResult result, String label) async {
        repo.entityEditResult = result;
        await _type(tester, 'media', '$label CD');
        await _type(tester, 'label', label);
        await _press(tester, SemanticsIds.metadataSave);
      }

      await save(
        const MetadataEditResult(applied: true, writeBackFailures: _unwritten),
        'Harbour',
      );
      expect(_kept(container).single.skip(1), [
        'Long Exposure: Label',
        ..._lines,
      ]);
      await save(const MetadataEditResult(applied: true), 'Meridian');
      expect(bellRows(container), isEmpty);

      await save(
        const MetadataEditResult(
          applied: true,
          stripsOwed: 2,
          writeBackFailures: _unwritten,
        ),
        'Harbour',
      );
      expect(_kept(container).single.skip(1), [
        'Long Exposure',
        'Long Exposure: Label',
        ..._lines,
      ]);
    });

    testWidgets('files a fill could not write are kept by what they lack, '
        'which a fill that writes nothing leaves', (tester) async {
      final repo = _repo()
        ..albums[_album] = const AlbumDetail(
          pid: _album,
          title: 'Long Exposure',
          mbid: 'cc197bad-dc9c-440d-a5b5-d52ba2e14234',
          mayFill: true,
          itemCount: 2,
        )
        ..albumFillResult = const AlbumFill(
          filled: ['label'],
          unanswered: false,
          writeBackFailures: _unwritten,
        );
      final container = await _open(
        tester,
        Scaffold(
          body: AlbumPane(
            pid: _album,
            onDirtyChanged: (_) {},
            follow: () => null,
          ),
        ),
        repo,
      );
      await _press(tester, SemanticsIds.metadataWriteback);
      await _press(tester, SemanticsIds.albumFill);
      final owed = [
        [_en.metadataWriteBackWarning, 'Long Exposure: Label', ..._lines],
      ];
      expect(_kept(container), owed);

      repo.albumFillResult = const AlbumFill(filled: [], unanswered: false);
      await _press(tester, SemanticsIds.albumFill);
      expect(_kept(container), owed, reason: 'the label is not there');
      await _type(tester, 'label', 'Harbour Records');
      await _press(tester, SemanticsIds.metadataSave);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('a save refused once its sheet was closed is kept, until the '
        'album is saved', (tester) async {
      final repo = _repo()
        ..albums[_album] = const AlbumDetail(
          pid: _album,
          title: 'Long Exposure',
          itemCount: 2,
        );
      final container = await _open(
        tester,
        _asking(
          (context, ref) => showWaxSheet<void>(
            context: context,
            builder: (_) => AlbumPane(
              pid: _album,
              onDirtyChanged: (_) {},
              follow: () => null,
            ),
          ),
        ),
        repo,
      );
      Future<void> save() async {
        await _ask(tester);
        await _type(tester, 'label', 'Harbour');
        await _press(tester, SemanticsIds.metadataSave);
      }

      final gate = repo.editEntityGate = Completer<void>();
      repo.metadataError = _refusal;
      await save();
      Navigator.of(tester.element(find.byType(AlbumPane))).pop();
      await tester.pumpAndSettle();
      await answer(tester, gate);
      expect(_kept(container).single, [_said, 'Long Exposure: Save']);

      repo
        ..editEntityGate = null
        ..metadataError = null;
      await save();
      expect(bellRows(container), isEmpty);
    });
  });

  testWidgets('a bulk edit names the files that kept their tags and takes '
      'them off once written, a refusal in its closed sheet too', (
    tester,
  ) async {
    final repo = _repo();
    final container = await _open(
      tester,
      _asking(
        (context, ref) => showWaxSheet<void>(
          context: context,
          builder: (_) => WorkbenchBulkPane(
            pids: const ['tr-1', 'tr-2'],
            albumPid: _album,
            onDirtyChanged: (_) {},
            follow: () => null,
          ),
        ),
      ),
      repo,
    );
    Future<void> stage(String artist) async {
      final field = find.bySemanticsIdentifier(
        SemanticsIds.workbenchBulkField('artist'),
      );
      await tester.ensureVisible(field);
      await tester.enterText(field, artist);
      await tester.pumpAndSettle();
    }

    Future<void> save(String artist) async {
      await stage(artist);
      await _press(tester, SemanticsIds.workbenchBulkSave);
    }

    // Refused once the sheet has gone.
    final gate = repo.bulkEditGate = Completer<void>();
    await _ask(tester);
    repo.metadataError = _refusal;
    await stage('Bree Trio');
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.workbenchBulkSave),
    );
    await frames(tester);
    Navigator.of(tester.element(find.byType(WorkbenchBulkPane))).pop();
    await frames(tester);
    await answer(tester, gate);
    expect(_kept(container).single.first, _said);

    repo
      ..bulkEditGate = null
      ..metadataError = null
      ..bulkWriteBackFailures = _unwritten;
    await _ask(tester);
    await _press(tester, SemanticsIds.metadataWriteback);
    await save('Bree Trio');
    expect(_kept(container), [
      [
        _en.metadataWriteBackWarning,
        'Salt Harbour: Artist',
        'Nightjar: Artist',
        ..._lines,
      ],
    ]);

    repo
      ..bulkWriteBackFailures = const []
      // What the save before it locked.
      ..lockedFieldsByPid.clear();
    await save('Breeland Trio');
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a bulk edit stops naming a track whose files took it, and '
      'names none where one file of several failed', (tester) async {
    final repo = _repo()..bulkWriteBackFailures = _unwritten;
    var pids = const ['tr-1', 'tr-2'];
    final container = await _open(
      tester,
      _asking(
        (context, ref) => showWaxSheet<void>(
          context: context,
          builder: (_) => WorkbenchBulkPane(
            pids: pids,
            albumPid: _album,
            onDirtyChanged: (_) {},
            follow: () => null,
          ),
        ),
      ),
      repo,
    );
    Future<void> save(String artist) async {
      await _ask(tester);
      await _press(tester, SemanticsIds.metadataWriteback);
      final field = find.bySemanticsIdentifier(
        SemanticsIds.workbenchBulkField('artist'),
      );
      await tester.ensureVisible(field);
      await tester.enterText(field, artist);
      await tester.pumpAndSettle();
      await _press(tester, SemanticsIds.workbenchBulkSave);
      Navigator.of(tester.element(find.byType(WorkbenchBulkPane))).pop();
      await tester.pumpAndSettle();
      repo.lockedFieldsByPid.clear();
    }

    await save('Bree Trio');
    repo.bulkWriteBackFailures = const [];
    pids = const ['tr-1'];
    await save('Breeland Trio');
    expect(_kept(container).single, [
      _en.metadataWriteBackWarning,
      'Nightjar: Artist',
      ..._lines,
    ]);
    pids = const ['tr-2'];
    await save('Breeland Trio');
    expect(bellRows(container), isEmpty);

    // Which track the one file is of the answer does not say.
    repo.bulkWriteBackFailures = [_unwritten.first];
    pids = const ['tr-1', 'tr-2'];
    await save('Bree Quartet');
    expect(_kept(container).single, [
      _en.metadataWriteBackWarning,
      _lines.first,
    ]);
  });

  testWidgets('a bulk edit the server never took is kept while its form is '
      'there, and one of another field leaves what the files lack', (
    tester,
  ) async {
    final repo = _repo();
    final container = await _open(
      tester,
      Scaffold(
        body: WorkbenchBulkPane(
          pids: const ['tr-1', 'tr-2'],
          albumPid: _album,
          onDirtyChanged: (_) {},
          follow: () => null,
        ),
      ),
      repo,
    );
    Future<void> save(String field, String value) async {
      final target = find.bySemanticsIdentifier(
        SemanticsIds.workbenchBulkField(field),
      );
      await tester.ensureVisible(target);
      await tester.enterText(target, value);
      await tester.pumpAndSettle();
      await _press(tester, SemanticsIds.workbenchBulkSave);
    }

    repo.metadataError = _refusal;
    await save('artist', 'Bree Trio');
    expect(_kept(container).single.first, _said);

    repo
      ..metadataError = null
      ..bulkWriteBackFailures = _unwritten;
    await _press(tester, SemanticsIds.metadataWriteback);
    await _press(tester, SemanticsIds.workbenchBulkSave);
    expect(_kept(container), [
      [
        _en.metadataWriteBackWarning,
        'Salt Harbour: Artist',
        'Nightjar: Artist',
        ..._lines,
      ],
    ]);

    repo.bulkWriteBackFailures = const [];
    await save('album', 'Long Exposures');
    expect(_kept(container), hasLength(1), reason: 'the artist is not there');
    repo.lockedFieldsByPid.clear();
    await save('artist', 'Breeland Trio');
    expect(bellRows(container), isEmpty);
  });

  group('the library actions', () {
    Future<void> delete(WidgetTester tester) async {
      await _ask(tester);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.itemDeleteConfirm),
      );
      await tester.pumpAndSettle();
    }

    testWidgets('a delete that left files behind names the items that stayed, '
        'until they go', (tester) async {
      final repo = _repo()
        ..deleteItemsFailed = 1
        ..deletePlansByPid['tr-2'] = const DeletePlanEntry(
          pid: 'tr-2',
          name: 'Nightjar',
          files: 1,
          bytes: 1,
          failed: 1,
          error: 'permission denied',
        );
      final container = await _open(
        tester,
        _asking(
          (context, ref) =>
              confirmDeleteItems(context, pids: const ['tr-1', 'tr-2']),
        ),
        repo,
      );
      final raised = _raised(container);
      await delete(tester);
      expect(raised, hasLength(1), reason: 'one sentence, one row');
      expect(_kept(container), [
        [
          'Moved 1 file to the trash\n'
              '1 of 2 files could not be moved to the trash',
          'Nightjar: permission denied',
        ],
      ]);

      repo
        ..deleteItemsFailed = 0
        ..deletePlansByPid.clear();
      await delete(tester);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('a delete stops naming an item once it has gone, its own '
        'lines with it', (tester) async {
      DeletePlanEntry left(String pid, String name) =>
          DeletePlanEntry(pid: pid, name: name, files: 1, bytes: 1, failed: 1);
      final repo = _repo()
        ..deleteItemsFailed = 2
        ..deletePlansByPid['tr-1'] = left('tr-1', 'Salt Harbour')
        ..deletePlansByPid['tr-2'] = left('tr-2', 'Nightjar')
        ..deleteItemsWarnings = const [
          'Salt Harbour: a.flac: permission denied',
          'Nightjar: b.flac: permission denied',
        ];
      var pids = const ['tr-1', 'tr-2'];
      final container = await _open(
        tester,
        _asking((context, ref) => confirmDeleteItems(context, pids: pids)),
        repo,
      );
      await delete(tester);
      expect(_kept(container).single.skip(1), repo.deleteItemsWarnings);

      repo
        ..deleteItemsFailed = 0
        ..deleteItemsWarnings = const []
        ..deletePlansByPid.clear();
      pids = const ['tr-1'];
      await delete(tester);
      expect(_kept(container).single.skip(1), [
        'Nightjar: b.flac: permission denied',
      ]);
    });

    testWidgets('a refused delete is kept, until it goes', (tester) async {
      final repo = _repo()..deleteItemsError = _refusal;
      final container = await _open(
        tester,
        _asking(
          (context, ref) =>
              confirmDeleteItem(context, pid: 'tr-1', title: 'Salt Harbour'),
        ),
        repo,
      );
      await _ask(tester);
      expect(_kept(container).single, [_said, 'Salt Harbour']);
      repo.deleteItemsError = null;
      await delete(tester);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('a detach its file does not know of is kept, until it is '
        'written', (tester) async {
      final repo = _repo()..detachStripsOwed = 1;
      final container = await _open(
        tester,
        _asking(
          (context, ref) =>
              confirmDetachItem(context, pid: 'tr-1', title: 'Salt Harbour'),
        ),
        repo,
      );
      final raised = _raised(container);
      await _ask(tester);
      await _press(tester, SemanticsIds.itemMenuDetachWriteBack);
      await _press(tester, SemanticsIds.itemMenuDetachConfirm);
      expect(_kept(container).single, [
        _en.libraryMenuDetachedStripsOwed,
        'Salt Harbour',
      ]);

      raised.single.onAction!();
      await tester.pumpAndSettle();
      expect(repo.detachCalls.last.writeBack, isTrue);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('a kind change that failed is kept, until one is done', (
      tester,
    ) async {
      final repo = _repo()
        ..jobs = const [
          Job(
            pid: 'jb-01JZX5N8QW3F4V9T2B7KDKIND00',
            kind: 'set-kind',
            state: 'failed',
            error: 'b.mp3 is gone',
          ),
        ];
      final container = await _open(
        tester,
        _asking(
          (context, ref) => confirmSetKind(
            context,
            titles: const {'tr-1': 'Salt Harbour'},
            pids: const ['tr-1'],
            to: 'audiobook',
          ),
        ),
        repo,
      );
      Future<void> change() async {
        await _ask(tester);
        await tester.tap(find.bySemanticsIdentifier(SemanticsIds.kindConfirm));
        await tester.pump();
        await tester.pump(kindChangePoll);
        await tester.pumpAndSettle();
      }

      await change();
      expect(_kept(container).single, [
        'The change could not be made: b.mp3 is gone',
        'Salt Harbour',
      ]);
      repo.jobs = [];
      await change();
      expect(bellRows(container), isEmpty);
    });
  });

  testWidgets('what the files owe of a change of kind goes as one is written, '
      'not as one is made without them', (tester) async {
    const job = 'jb-01JZX5N8QW3F4V9T2B7KDKIND00';
    final repo = _repo()
      ..jobs = const [
        Job(
          pid: job,
          kind: 'set-kind',
          state: 'done',
          result: {
            'converted': ['bk-1'],
            'writeBackFailures': [
              {'path': 'a.flac', 'reason': 'denied'},
            ],
          },
        ),
      ];
    var (pid, to) = ('tr-1', 'audiobook');
    final container = await _open(tester, const Scaffold(), repo);
    Future<void> change({required bool write}) async {
      // From whichever page the change before it went to.
      unawaited(
        confirmSetKind(
          tester.element(find.byType(Overlay).first),
          titles: {pid: 'Salt Harbour'},
          pids: [pid],
          to: to,
        ),
      );
      await tester.pumpAndSettle();
      if (write) await _press(tester, SemanticsIds.kindWriteBack);
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.kindConfirm));
      await tester.pump();
      await tester.pump(kindChangePoll);
      await tester.pumpAndSettle();
    }

    List<List<String>> owed() => [
      for (final lines in _kept(container))
        if (lines.first == _en.metadataWriteBackWarning) lines,
    ];

    await change(write: true);
    expect(owed(), [
      [_en.metadataWriteBackWarning, 'Salt Harbour', _lines.first],
    ]);

    (pid, to) = ('bk-1', 'music');
    repo.jobs = [];
    await change(write: false);
    expect(owed(), hasLength(1));
    repo.jobs = [];
    await change(write: true);
    expect(owed(), isEmpty);
  });

  group('uploads', () {
    Future<void> upload(WidgetTester tester) async {
      await _ask(tester);
      final go = find.bySemanticsIdentifier(SemanticsIds.uploadMediaConfirm);
      if (go.evaluate().isNotEmpty) {
        await tester.tap(go);
        await tester.pumpAndSettle();
      }
    }

    Widget picking(_Picker picker) => _asking(
      (context, ref) =>
          pickAndUpload(context, ref, picker, fixed: MediaType.music),
    );

    testWidgets('files that did not go are one row that names every one, and '
        'each goes as it is uploaded', (tester) async {
      final repo = _repo()
        ..createUploadRefusal = const WaxDeckApiException(
          code: 'unsupported-format',
          message: 'no',
        );
      final names = [for (var i = 1; i <= 12; i++) '$i.flac'];
      final container = await _open(
        tester,
        picking(_Picker([for (final name in names) _audio(name)])),
        repo,
      );
      await upload(tester);
      final [text, ...details] = _kept(container).single;
      expect(text, '12 files were not uploaded');
      expect(details, hasLength(12));
      expect(details.last, startsWith('12.flac: '));

      repo.createUploadRefusal = null;
      await upload(tester);
      expect(repo.uploadsById, hasLength(12));
      expect(bellRows(container), isEmpty);
    });

    testWidgets('an upload run stops naming a file once it is uploaded', (
      tester,
    ) async {
      final repo = _repo()
        ..createUploadRefusal = const WaxDeckApiException(
          code: 'unsupported-format',
          message: 'no',
        );
      final files = [_audio('one.flac'), _audio('two.flac')];
      final container = await _open(tester, picking(_Picker(files)), repo);
      await upload(tester);
      final [_, ...both] = _kept(container).single;
      expect(both, [startsWith('one.flac: '), startsWith('two.flac: ')]);

      repo.createUploadRefusal = null;
      files.removeLast();
      await upload(tester);
      expect(_kept(container).single.skip(1), [both.last]);
    });

    testWidgets('Audible files left out are kept', (tester) async {
      final container = await _open(
        tester,
        picking(_Picker([_audio('one.aax'), _audio('two.aax')])),
        _repo(),
      );
      await _ask(tester);
      expect(_kept(container), [
        [_en.uploadsSkippedDrm(2), 'one.aax', 'two.aax'],
      ]);
    });

    testWidgets('two Audible books picked one after the other are both '
        'named, and one picked again is counted', (tester) async {
      final files = [_audio('one.aax')];
      final container = await _open(tester, picking(_Picker(files)), _repo());
      await _ask(tester);
      files[0] = _audio('two.aax');
      await _ask(tester);
      await _ask(tester);
      expect(_kept(container), [
        [_en.uploadsSkippedDrm(1), 'two.aax'],
        [_en.uploadsSkippedDrm(1), 'one.aax'],
      ]);
      expect(bellRows(container).first.count, 2);
    });

    testWidgets('a file of the same name and another size leaves a failure', (
      tester,
    ) async {
      final repo = _repo()
        ..createUploadRefusal = const WaxDeckApiException(
          code: 'unsupported-format',
          message: 'no',
        );
      final files = [_audio('01.mp3', size: 100)];
      final container = await _open(tester, picking(_Picker(files)), repo);
      await upload(tester);
      expect(_kept(container), hasLength(1));

      repo.createUploadRefusal = null;
      files[0] = _audio('01.mp3');
      await upload(tester);
      expect(repo.uploadsById, hasLength(1));
      expect(_kept(container), hasLength(1), reason: 'the first never went');

      files[0] = _audio('01.mp3', size: 100);
      await upload(tester);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('a failed upload goes as it is discarded', (tester) async {
      final repo = _repo()
        ..onPutUploadData = () => throw const WaxDeckApiException(
          code: 'unsupported-format',
          message: 'no',
          statusCode: 415,
        );
      final container = await _open(
        tester,
        const UploadsScreen(),
        repo,
        picker: _Picker([_audio('half.flac', size: 100, dir: 'Album')]),
      );
      await _press(tester, SemanticsIds.uploadPick);
      await _press(tester, SemanticsIds.uploadMediaConfirm);
      expect(_kept(container), hasLength(1));

      await _press(
        tester,
        SemanticsIds.uploadDelete(repo.uploadsById.keys.single),
      );
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.confirmField),
        _en.uploadsDiscardWord,
      );
      await tester.pumpAndSettle();
      await _press(tester, SemanticsIds.confirmAccept);
      expect(repo.uploadsById, isEmpty);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('a batch the server would not open is kept, until its files '
        'go', (tester) async {
      final repo = _repo()..uploadError = _refusal;
      final container = await _open(
        tester,
        picking(_Picker([_audio('one.flac'), _audio('two.flac')])),
        repo,
      );
      await upload(tester);
      expect(_kept(container), [
        [_said, 'one.flac', 'two.flac'],
      ]);
      repo.uploadError = null;
      await upload(tester);
      expect(bellRows(container), isEmpty);
    });

    testWidgets('a discard refused is kept, until it is discarded, and more '
        'rows not loaded are, until they are', (tester) async {
      final repo = _repo()
        ..uploadsById['up-1'] = testUpload('up-1', fileName: 'noise.mp3')
        ..deleteUploadError = _refusal;
      final container = await _open(tester, const UploadsScreen(), repo);
      Future<void> discard() async {
        await _press(tester, SemanticsIds.uploadDelete('up-1'));
        await tester.enterText(
          find.bySemanticsIdentifier(SemanticsIds.confirmField),
          _en.uploadsDiscardWord,
        );
        await tester.pumpAndSettle();
        await _press(tester, SemanticsIds.confirmAccept);
      }

      await discard();
      expect(_kept(container).single, [_said, 'noise.mp3: Discard']);
      repo.deleteUploadError = null;
      await discard();
      expect(bellRows(container), isEmpty);

      repo
        ..uploadsById['up-2'] = testUpload('up-2', fileName: 'more.mp3')
        ..uploadsNextCursor = 'c2';
      container.invalidate(uploadsProvider);
      await tester.pumpAndSettle();
      repo.uploadError = _refusal;
      await _press(tester, SemanticsIds.uploadsMore);
      expect(_kept(container).single.first, _en.uploadsLoadMoreFailed);
      repo.uploadError = null;
      await _press(tester, SemanticsIds.uploadsMore);
      expect(bellRows(container), isEmpty);
    });
  });
}
