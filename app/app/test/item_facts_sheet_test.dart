import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_es.dart';
import 'package:waxdeck/src/library/item_facts_sheet.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'scroll_lane.dart';

ItemSummary _item(String pid, MediaType mediaType) => ItemSummary(
  pid: pid,
  mediaType: mediaType,
  title: 'Harbour Lights',
  artist: 'Nightjar',
  durationMs: 258000,
);

Finder _row(String key) =>
    find.bySemanticsIdentifier(SemanticsIds.itemFactsRow(key));

/// The value half of one row, which is what the sheet is about: the
/// labels are l10n keys and the numbers are the answer.
String _value(WidgetTester tester, String key) => tester
    .widget<MonoDetailRow>(
      find.ancestor(of: _row(key), matching: find.byType(MonoDetailRow)),
    )
    .value;

Future<void> _pump(
  WidgetTester tester,
  FakeRepository repository, {
  String pid = 'tr-1',
  MediaType mediaType = MediaType.music,
}) async {
  // A scaffold for the ink a copy's delete draws, as the modal sheet
  // provides it.
  await pumpApp(
    tester,
    Scaffold(
      body: ItemFactsSheet(pid: pid, mediaType: mediaType),
    ),
    container: appContainer(repo: repository),
  );
}

void main() {
  testWidgets('a track lists its play record, its tempo, and its file', (
    tester,
  ) async {
    final repository = FakeRepository(items: [_item('tr-1', MediaType.music)])
      ..finishedPids.add('tr-1')
      ..playStateLastPlayedAt['tr-1'] = DateTime.now().subtract(
        const Duration(hours: 3),
      )
      ..itemDetailBpm['tr-1'] = 128
      ..itemDetailMbid['tr-1'] = 'b9b3d3f9-1e2b-4a1e-9a4a-1a2b3c4d5e6f'
      ..itemDetailIsrc['tr-1'] = 'USRC17607839';

    await _pump(tester, repository);

    expect(_value(tester, 'plays'), '1');
    expect(_value(tester, 'last-played'), '3h ago');
    expect(_value(tester, 'bpm'), '128 BPM');
    expect(_value(tester, 'duration'), '4:18');
    expect(_value(tester, 'year'), '1975');
    expect(_value(tester, 'genres'), 'Blues');
    expect(_value(tester, 'codec'), 'FLAC');
    expect(_value(tester, 'container'), 'FLAC');
    expect(_value(tester, 'sample-rate'), '44.1 kHz');
    expect(_value(tester, 'bitrate'), '986 kbps');
    expect(_value(tester, 'mbid'), 'b9b3d3f9-1e2b-4a1e-9a4a-1a2b3c4d5e6f');
    expect(_value(tester, 'isrc'), 'USRC17607839');
  });

  testWidgets('a song says whether it is explicit or clean', (tester) async {
    for (final (says, row) in [('explicit', 'Explicit'), ('clean', 'Clean')]) {
      final repository = FakeRepository(items: [_item('tr-1', MediaType.music)])
        ..itemDetailAdvisory['tr-1'] = says;
      await _pump(tester, repository);
      expect(_value(tester, 'advisory'), row);
      await tester.pumpWidget(const SizedBox());
    }
    await _pump(
      tester,
      FakeRepository(items: [_item('tr-1', MediaType.music)]),
    );
    expect(_row('advisory'), findsNothing);
  });

  testWidgets(
    'no value lies under the scrollbar in a short window',
    (tester) async {
      tester.view.physicalSize = const Size(1280, 500);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await pumpApp(
        tester,
        Scaffold(
          body: Builder(
            builder: (context) => TextButton(
              onPressed: () => showItemFactsSheet(
                context,
                pid: 'tr-1',
                mediaType: MediaType.music,
              ),
              child: const Text('Open'),
            ),
          ),
        ),
        container: appContainer(
          repo: FakeRepository(items: [_item('tr-1', MediaType.music)])
            ..itemDetailCopies['tr-1'] = 1
            ..itemFilesByPid['tr-1'] = [
              ItemFile(
                filePid: 'f-own',
                role: 'primary',
                name: '${'01 - Harbour Lights (live at the pier) ' * 4}.flac',
              ),
            ],
        ),
      );
      await tester.tap(find.text('Open'));
      await tester.pumpAndSettle();

      await tester.ensureVisible(find.textContaining('live at the pier'));
      await tester.pumpAndSettle();
      expectScrollLanesClear(tester, 'the details sheet');
    },
    variant: const TargetPlatformVariant(<TargetPlatform>{
      TargetPlatform.linux,
    }),
  );

  testWidgets('a track says where it sits on its release', (tester) async {
    final repository =
        FakeRepository(items: [testItem('tr-1', trackNumber: 3, discNumber: 1)])
          ..itemDetailTrackTotal['tr-1'] = 12
          ..itemDetailDiscTotal['tr-1'] = 2;

    await _pump(tester, repository);

    expect(_value(tester, 'track'), '3 of 12');
    expect(_value(tester, 'disc'), '1 of 2');
    expect(_row('parts'), findsNothing);
  });

  testWidgets('a number the file gives no total for is said alone', (
    tester,
  ) async {
    final repository = FakeRepository(
      items: [testItem('tr-1', trackNumber: 3)],
    );

    await _pump(tester, repository);

    expect(_value(tester, 'track'), '3');
    // No disc number, so no disc row to put a total on.
    expect(_row('disc'), findsNothing);
  });

  testWidgets('a total with no number beside it draws no row', (tester) async {
    final repository = FakeRepository(items: [testItem('tr-1')])
      ..itemDetailTrackTotal['tr-1'] = 12
      ..itemDetailDiscTotal['tr-1'] = 2;

    await _pump(tester, repository);

    expect(_row('track'), findsNothing);
    expect(_row('disc'), findsNothing);
  });

  testWidgets('a book says how many parts its file counts', (tester) async {
    final repository =
        FakeRepository(
            items: [testItem('bk-1', mediaType: MediaType.audiobook)],
          )
          ..itemDetailPartTotal['bk-1'] = 5
          // Whatever a book's file says of tracks is not drawn for it.
          ..itemDetailTrackTotal['bk-1'] = 9;

    await _pump(
      tester,
      repository,
      pid: 'bk-1',
      mediaType: MediaType.audiobook,
    );

    expect(_value(tester, 'parts'), '5');
    expect(_row('track'), findsNothing);
  });

  test('the position of a track reads the same in Spanish', () {
    expect(AppLocalizationsEs().libraryFactsNumberOf(3, 12), '3 de 12');
    expect(AppLocalizationsEn().libraryFactsNumberOf(3, 12), '3 of 12');
  });

  testWidgets('an item nobody has finished says never rather than a date', (
    tester,
  ) async {
    final repository = FakeRepository(items: [_item('tr-1', MediaType.music)]);

    await _pump(tester, repository);

    expect(_value(tester, 'plays'), '0');
    expect(_value(tester, 'last-played'), 'Never');
  });

  testWidgets('a play marked by hand reads as unknown, not as never', (
    tester,
  ) async {
    // What the played button leaves behind: the catalog raises the
    // count to one and deliberately stamps no time, because nobody
    // listened here. "Never" beside a count of one is a contradiction.
    final repository = FakeRepository(items: [_item('tr-1', MediaType.music)])
      ..finishedPids.add('tr-1');

    await _pump(tester, repository);

    expect(_value(tester, 'plays'), '1');
    expect(_value(tester, 'last-played'), 'Unknown');
  });

  testWidgets('a play from years back keeps a scale a reader can hold', (
    tester,
  ) async {
    final repository = FakeRepository(items: [_item('tr-1', MediaType.music)])
      ..finishedPids.add('tr-1')
      ..playStateLastPlayedAt['tr-1'] = DateTime.now().subtract(
        const Duration(days: 400),
      );

    await _pump(tester, repository);

    expect(_value(tester, 'last-played'), '13mo ago');
  });

  testWidgets('a sample rate keeps the digits it needs and no others', (
    tester,
  ) async {
    // 22.05 kHz is what half of CD rate actually is, and the rate a
    // spoken-word file is usually encoded at. Rounding it to one place
    // says 22.1, which is a rate nothing uses.
    final repository = FakeRepository(items: [_item('tr-1', MediaType.music)])
      ..itemDetailSampleRate = 22050;

    await _pump(tester, repository);

    expect(_value(tester, 'sample-rate'), '22.05 kHz');
  });

  testWidgets('a detail that will not load says so and offers a retry', (
    tester,
  ) async {
    // A pid the fake holds no item for, which is what a track deleted
    // under an open listing reads as. The play rows are the catalog's
    // own and still draw; the file's half is what is missing.
    final repository = FakeRepository(items: [_item('tr-1', MediaType.music)]);

    await _pump(tester, repository, pid: 'tr-gone');

    expect(_row('plays'), findsOneWidget);
    expect(_row('codec'), findsNothing);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemFactsError),
      findsOneWidget,
    );
  });

  testWidgets('a row whose value the catalog does not hold is not drawn', (
    tester,
  ) async {
    // The common shape: a library that was scanned and never matched
    // carries no tempo and no identifiers at all.
    final repository = FakeRepository(items: [_item('tr-1', MediaType.music)])
      ..itemDetailYear = null
      ..itemDetailGenres = const []
      ..itemDetailBitrate = null;

    await _pump(tester, repository);

    expect(_row('bpm'), findsNothing);
    expect(_row('mbid'), findsNothing);
    expect(_row('isrc'), findsNothing);
    expect(_row('year'), findsNothing);
    expect(_row('genres'), findsNothing);
    expect(_row('bitrate'), findsNothing);
    expect(_row('codec'), findsOneWidget);
  });

  testWidgets('a book carries the play and file rows, and no tempo', (
    tester,
  ) async {
    // Tempo is a music tag; a book that somehow carries one would be
    // answering a question nobody asked of an audiobook.
    final repository = FakeRepository(
      items: [_item('bk-1', MediaType.audiobook)],
    )..itemDetailBpm['bk-1'] = 128;

    await _pump(
      tester,
      repository,
      pid: 'bk-1',
      mediaType: MediaType.audiobook,
    );

    expect(_row('bpm'), findsNothing);
    expect(_row('plays'), findsOneWidget);
    expect(_row('codec'), findsOneWidget);
  });

  testWidgets('an item with a copy lists its files and deletes the copy', (
    tester,
  ) async {
    final repository =
        FakeRepository(
            sessionState: const SessionState(
              authenticated: true,
              user: WaxDeckUser(
                id: 'us-1',
                username: 'curator',
                canDelete: true,
              ),
            ),
            items: [_item('tr-1', MediaType.music)],
          )
          ..itemDetailCopies['tr-1'] = 1
          ..itemFilesByPid['tr-1'] = const [
            ItemFile(
              filePid: 'f-own',
              role: 'primary',
              name: '01 - Harbour Lights.flac',
              sizeBytes: 31457280,
            ),
            ItemFile(
              filePid: 'f-copy',
              role: 'alternate',
              name: '01 - Harbour Lights (1).flac',
              sizeBytes: 31457280,
              reason: 'same-audio',
            ),
          ];

    await _pump(tester, repository);

    expect(_value(tester, 'files'), '2 files');
    final copy = find.bySemanticsIdentifier(SemanticsIds.itemFileRow('f-copy'));
    expect(
      find.descendant(
        of: copy,
        matching: find.text('01 - Harbour Lights (1).flac'),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(of: copy, matching: find.text('Copy')),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemFileDelete('f-own')),
      findsNothing,
      reason: 'the item\'s own file goes through the item\'s delete',
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.itemFileDelete('f-copy')),
    );
    await tester.pumpAndSettle();
    expect(repository.deleteItemFilesCalls.single.dryRun, isTrue);
    expect(find.text('01 - Harbour Lights (1).flac'), findsWidgets);
    expect(
      find.text('The item stays in your library on its remaining files.'),
      findsOneWidget,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.itemDeleteConfirm),
    );
    await tester.pumpAndSettle();

    final applied = repository.deleteItemFilesCalls.last;
    expect(applied.dryRun, isFalse);
    expect(applied.filePids, ['f-copy']);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemFileRow('f-copy')),
      findsNothing,
    );
  });

  testWidgets('a copy says whether it is the same audio or another '
      'encoding', (tester) async {
    final repository = FakeRepository(items: [_item('tr-1', MediaType.music)])
      ..itemDetailCopies['tr-1'] = 2
      ..itemFilesByPid['tr-1'] = const [
        ItemFile(
          filePid: 'f-own',
          role: 'primary',
          name: '01 - Harbour Lights.flac',
        ),
        ItemFile(
          filePid: 'f-copy',
          role: 'alternate',
          name: '01 - Harbour Lights (1).flac',
          reason: 'same-audio',
        ),
        ItemFile(
          filePid: 'f-mp3',
          role: 'alternate',
          name: '01 - Harbour Lights.mp3',
          reason: 'other-encoding',
        ),
      ];

    await _pump(tester, repository);

    String? labelOf(String filePid) {
      final row = find.bySemanticsIdentifier(SemanticsIds.itemFileRow(filePid));
      for (final label in ['Primary', 'Copy', 'Other encoding']) {
        if (find
            .descendant(of: row, matching: find.text(label))
            .evaluate()
            .isNotEmpty) {
          return label;
        }
      }
      return null;
    }

    expect(labelOf('f-own'), 'Primary');
    expect(labelOf('f-copy'), 'Copy');
    expect(labelOf('f-mp3'), 'Other encoding');
  });

  testWidgets('a copy deleted elsewhere leaves the list once its delete is '
      'refused', (tester) async {
    const own = ItemFile(
      filePid: 'f-own',
      role: 'primary',
      name: '01 - Harbour Lights.flac',
      sizeBytes: 31457280,
    );
    final repository =
        FakeRepository(
            sessionState: const SessionState(
              authenticated: true,
              user: WaxDeckUser(
                id: 'us-1',
                username: 'curator',
                canDelete: true,
              ),
            ),
            items: [_item('tr-1', MediaType.music)],
          )
          ..itemDetailCopies['tr-1'] = 1
          ..itemFilesByPid['tr-1'] = const [
            own,
            ItemFile(
              filePid: 'f-copy',
              role: 'alternate',
              name: '01 - Harbour Lights (1).flac',
              sizeBytes: 31457280,
              reason: 'same-audio',
            ),
          ];
    await _pump(tester, repository);

    // Another session deleted the copy after this list was read.
    repository
      ..itemDetailCopies['tr-1'] = 0
      ..itemFilesByPid['tr-1'] = const [own]
      ..deleteItemsError = const WaxDeckApiException(
        code: 'not-found',
        message: 'no such file',
        statusCode: 404,
      );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.itemFileDelete('f-copy')),
    );
    await tester.pumpAndSettle();

    expect(
      shellMessageText(raisedMessage(tester)),
      'That is not here any more.',
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemFileRow('f-copy')),
      findsNothing,
    );
  });

  group('the other encodings of a book', () {
    const curator = SessionState(
      authenticated: true,
      user: WaxDeckUser(id: 'us-1', username: 'curator', canDelete: true),
    );
    const reader = SessionState(
      authenticated: true,
      user: WaxDeckUser(id: 'us-2', username: 'reader'),
    );
    Finder action() =>
        find.bySemanticsIdentifier(SemanticsIds.itemFilesDeleteOtherEncodings);

    ItemFile file(String pid, {String role = 'part', String? reason}) =>
        ItemFile(
          filePid: pid,
          role: role,
          name: '$pid.mp3',
          sizeBytes: 1048576,
          reason: reason,
        );

    FakeRepository book(List<ItemFile> files, {SessionState? session}) =>
        FakeRepository(
            sessionState: session ?? curator,
            items: [testItem('bk-1', mediaType: MediaType.audiobook)],
          )
          ..itemDetailCopies['bk-1'] = files.length
          ..itemFilesByPid['bk-1'] = files;

    Future<void> pumpBook(WidgetTester tester, FakeRepository repository) =>
        _pump(tester, repository, pid: 'bk-1', mediaType: MediaType.audiobook);

    testWidgets('go in one action naming every one of them', (tester) async {
      final repository = book([
        file('p-1'),
        file('p-2'),
        file('e-1', role: 'alternate', reason: 'other-encoding'),
        file('e-2', role: 'alternate', reason: 'other-encoding'),
        file('e-3', role: 'alternate', reason: 'other-encoding'),
        // A copy of another kind is not an encoding and stays.
        file('c-1', role: 'alternate', reason: 'same-audio'),
      ]);
      await pumpBook(tester, repository);

      expect(find.text('Delete other encodings'), findsOneWidget);
      await tester.tap(action());
      await tester.pumpAndSettle();
      expect(repository.deleteItemFilesCalls.single.dryRun, isTrue);
      expect(repository.deleteItemFilesCalls.single.filePids, [
        'e-1',
        'e-2',
        'e-3',
      ]);

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.itemDeleteConfirm),
      );
      await tester.pumpAndSettle();

      final applied = repository.deleteItemFilesCalls.last;
      expect(repository.deleteItemFilesCalls, hasLength(2));
      expect(applied.dryRun, isFalse);
      expect(applied.filePids, ['e-1', 'e-2', 'e-3']);
      expect(action(), findsNothing, reason: 'none are left to remove');
      expect(
        find.bySemanticsIdentifier(SemanticsIds.itemFileRow('c-1')),
        findsOneWidget,
      );
    });

    testWidgets('are named a hundred at a time, and the rest follow', (
      tester,
    ) async {
      final repository = book([
        file('p-1'),
        for (var i = 0; i < 101; i++)
          file(
            'e-${i.toString().padLeft(3, '0')}',
            role: 'alternate',
            reason: 'other-encoding',
          ),
      ]);
      await pumpBook(tester, repository);

      await tester.ensureVisible(action());
      await tester.tap(action());
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.itemDeleteConfirm),
      );
      await tester.pumpAndSettle();

      expect(repository.deleteItemFilesCalls.last.filePids, hasLength(100));
      // One is left, which the row's own button handles.
      expect(action(), findsNothing);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.itemFileDelete('e-100')),
        findsOneWidget,
      );
    });

    testWidgets('draw no action for one, or for plain copies', (tester) async {
      final repository = book([
        file('p-1'),
        file('e-1', role: 'alternate', reason: 'other-encoding'),
        file('c-1', role: 'alternate', reason: 'same-audio'),
        file('c-2', role: 'alternate', reason: 'same-audio'),
      ]);
      await pumpBook(tester, repository);

      expect(action(), findsNothing);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.itemFileDelete('e-1')),
        findsOneWidget,
        reason: 'a lone encoding keeps its own delete',
      );
    });

    testWidgets('draw no action for a caller without the delete right', (
      tester,
    ) async {
      final repository = book([
        file('p-1'),
        file('e-1', role: 'alternate', reason: 'other-encoding'),
        file('e-2', role: 'alternate', reason: 'other-encoding'),
      ], session: reader);
      await pumpBook(tester, repository);

      expect(find.text('Other encoding'), findsNWidgets(2));
      expect(action(), findsNothing);
    });

    test('read the same in Spanish', () {
      expect(
        AppLocalizationsEs().libraryFileDeleteOtherEncodings,
        'Eliminar otras codificaciones',
      );
    });
  });

  testWidgets('an item without copies asks for no file list', (tester) async {
    final repository = FakeRepository(items: [_item('tr-1', MediaType.music)])
      ..itemFilesError = WaxDeckApiException(
        statusCode: 500,
        code: 'internal',
        message: 'not asked',
      );

    await _pump(tester, repository);

    expect(_row('files'), findsNothing);
    expect(find.byType(ErrorState), findsNothing);
  });

  for (final (status, code, drawn) in [
    (403, 'forbidden', false),
    (500, 'internal', true),
  ]) {
    testWidgets('a file list answered $status draws '
        '${drawn ? 'its error' : 'nothing'}', (tester) async {
      final repository = FakeRepository(items: [_item('tr-1', MediaType.music)])
        ..itemDetailCopies['tr-1'] = 1
        ..itemFilesError = WaxDeckApiException(
          statusCode: status,
          code: code,
          message: 'no',
        );

      await _pump(tester, repository);
      // Through the retry ladder a failure that is not a refusal climbs,
      // about forty seconds of it.
      for (var i = 0; i < 30; i++) {
        await tester.pump(const Duration(seconds: 2));
      }

      expect(find.byType(ErrorState), drawn ? findsOneWidget : findsNothing);
      expect(_row('files'), findsNothing);
    });
  }

  testWidgets('the sheet is named for the item it was raised for', (
    tester,
  ) async {
    final repository = FakeRepository(items: [_item('tr-1', MediaType.music)]);

    await _pump(tester, repository);

    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemFactsSheet('tr-1')),
      findsOneWidget,
    );
  });

  group('the files of a book in parts', () {
    const curator = SessionState(
      authenticated: true,
      user: WaxDeckUser(id: 'us-1', username: 'curator', canDelete: true),
    );
    const reader = SessionState(
      authenticated: true,
      user: WaxDeckUser(id: 'us-2', username: 'reader'),
    );

    ItemFile mp3(
      String pid, {
      String role = 'part',
      int? part,
      int? disc,
      int? bitrate = 128,
    }) => ItemFile(
      filePid: pid,
      role: role,
      name: '$pid.mp3',
      sizeBytes: 1048576,
      part: part,
      disc: disc,
      codec: 'mp3',
      bitrate: bitrate,
    );

    /// A book with no copies at all: the files are the parts alone.
    FakeRepository book(List<ItemFile> files, {SessionState? session}) =>
        FakeRepository(
          sessionState: session ?? curator,
          items: [testItem('bk-1', mediaType: MediaType.audiobook)],
        )..itemFilesByPid['bk-1'] = files;

    Future<void> pumpBook(WidgetTester tester, FakeRepository repository) =>
        _pump(tester, repository, pid: 'bk-1', mediaType: MediaType.audiobook);

    Finder del(String pid) =>
        find.bySemanticsIdentifier(SemanticsIds.itemFileDelete(pid));

    Finder inRow(String pid, String text) => find.descendant(
      of: find.bySemanticsIdentifier(SemanticsIds.itemFileRow(pid)),
      matching: find.text(text),
    );

    testWidgets('each part says its place and encoding and can be deleted', (
      tester,
    ) async {
      final repository = book([
        mp3('p-1', role: 'primary', part: 1),
        mp3('p-2', part: 2, bitrate: 64),
        const ItemFile(
          filePid: 'p-3',
          role: 'part',
          name: 'p-3.flac',
          part: 3,
          codec: 'flac',
          bitDepth: 24,
          sampleRate: 44100,
        ),
      ]);
      await pumpBook(tester, repository);

      expect(inRow('p-1', 'Part 1'), findsOneWidget);
      expect(inRow('p-1', 'MP3, 128 kbps'), findsOneWidget);
      expect(inRow('p-2', 'Part 2'), findsOneWidget);
      expect(inRow('p-2', 'MP3, 64 kbps'), findsOneWidget);
      expect(inRow('p-3', 'FLAC, 24-bit, 44.1 kHz'), findsOneWidget);
      for (final pid in ['p-1', 'p-2', 'p-3']) {
        expect(del(pid), findsOneWidget, reason: pid);
      }

      await tester.tap(del('p-2'));
      await tester.pumpAndSettle();
      expect(repository.deleteItemFilesCalls.single.dryRun, isTrue);
      expect(repository.deleteItemFilesCalls.single.filePids, ['p-2']);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.itemDeleteConfirm),
      );
      await tester.pumpAndSettle();

      final applied = repository.deleteItemFilesCalls.last;
      expect(applied.dryRun, isFalse);
      expect(applied.filePids, ['p-2']);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.itemFileRow('p-2')),
        findsNothing,
      );
      expect(del('p-1'), findsOneWidget);
    });

    testWidgets('a part at no number beside part 1 can be deleted from '
        'either', (tester) async {
      final repository = book([
        mp3('p-a', role: 'primary'),
        mp3('p-b', part: 1, bitrate: 64),
      ]);
      await pumpBook(tester, repository);

      expect(inRow('p-a', 'MP3, 128 kbps'), findsOneWidget);
      expect(inRow('p-b', 'Part 1'), findsOneWidget);
      expect(inRow('p-b', 'MP3, 64 kbps'), findsOneWidget);
      expect(del('p-a'), findsOneWidget);
      expect(del('p-b'), findsOneWidget);
    });

    testWidgets('an M4B sent again at another bit rate tells its two files '
        'apart by rate', (tester) async {
      ItemFile aac(String pid, String role, int bitrate) => ItemFile(
        filePid: pid,
        role: role,
        name: '$pid.m4b',
        codec: 'aac',
        bitrate: bitrate,
        sampleRate: 44100,
      );
      final repository = book([
        aac('p-a', 'primary', 128),
        aac('p-b', 'alternate', 64),
      ]);
      await pumpBook(tester, repository);

      expect(inRow('p-a', 'AAC, 128 kbps'), findsOneWidget);
      expect(inRow('p-b', 'AAC, 64 kbps'), findsOneWidget);
    });

    testWidgets('a part on a disc says both', (tester) async {
      final repository = book([
        mp3('p-1', role: 'primary', part: 3, disc: 2),
        mp3('p-2', part: 1, disc: 2),
      ]);
      await pumpBook(tester, repository);

      expect(inRow('p-1', 'Disc 2, part 3'), findsOneWidget);
      expect(inRow('p-2', 'Disc 2, part 1'), findsOneWidget);
    });

    testWidgets('a copy beside its part keeps its own delete', (tester) async {
      final repository = book([
        mp3('p-1', role: 'primary', part: 1),
        mp3('p-2', part: 2),
        mp3('c-2', role: 'alternate', part: 2),
      ]);
      await pumpBook(tester, repository);

      expect(inRow('c-2', 'Part 2'), findsOneWidget);
      String labelOf(String pid) => tester
          .widget<WaxIconButton>(
            find.descendant(
              of: find.bySemanticsIdentifier(SemanticsIds.itemFileRow(pid)),
              matching: find.byType(WaxIconButton),
            ),
          )
          .label;
      expect(labelOf('c-2'), 'Delete this copy');
      expect(labelOf('p-2'), 'Delete this file');
    });

    testWidgets('a caller without the right sees no delete', (tester) async {
      final repository = book([
        mp3('p-1', role: 'primary', part: 1),
        mp3('p-2', part: 2),
      ], session: reader);
      await pumpBook(tester, repository);

      expect(inRow('p-2', 'Part 2'), findsOneWidget);
      expect(del('p-1'), findsNothing);
      expect(del('p-2'), findsNothing);
    });

    testWidgets('a book of one file keeps no delete on it', (tester) async {
      final repository = book([mp3('p-1', role: 'primary')]);
      await pumpBook(tester, repository);

      expect(
        find.bySemanticsIdentifier(SemanticsIds.itemFileRow('p-1')),
        findsOneWidget,
      );
      expect(del('p-1'), findsNothing);
    });

    testWidgets('a track and its copy keep the copy\'s delete alone', (
      tester,
    ) async {
      final repository =
          FakeRepository(
              sessionState: curator,
              items: [_item('tr-1', MediaType.music)],
            )
            ..itemDetailCopies['tr-1'] = 1
            ..itemFilesByPid['tr-1'] = [
              mp3('f-own', role: 'primary'),
              mp3('f-copy', role: 'alternate'),
            ];
      await _pump(tester, repository);

      expect(del('f-own'), findsNothing);
      expect(del('f-copy'), findsOneWidget);
      expect(inRow('f-own', 'MP3, 128 kbps'), findsOneWidget);
      expect(find.textContaining('Part'), findsNothing);
    });

    test('read the same in Spanish', () {
      final es = AppLocalizationsEs();
      expect(es.libraryFilePlace(3), 'Parte 3');
      expect(es.libraryFilePlaceOnDisc(2, 3), 'Disco 2, parte 3');
      expect(es.libraryFileDeleteFile, 'Eliminar este archivo');
    });
  });
}
