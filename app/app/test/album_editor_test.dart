import 'dart:async';
import 'dart:ui' show Tristate;

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/l10n/explain_error.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/metadata/release_workbench.dart';
import 'package:waxdeck/src/music/album_screen.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/sync/catalog_reads.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'left_page.dart';
import 'wax_finders.dart';

const _album = 'al-01JZX5N8QW3F4V9T2B7KDALBUM';

Finder _byId(String id) => find.bySemanticsIdentifier(id);

FakeRepository _repo({
  AlbumDetail? album,
  List<EntityCuratedField> curation = const <EntityCuratedField>[],
  List<ItemSummary> items = const [],
}) {
  // Signed in as an administrator: the entity-edit endpoint is
  // administrators-only and the screen says so, so every test about the
  // form itself needs the role that can reach it.
  final repo = FakeRepository(
    items: items,
    sessionState: const SessionState(
      authenticated: true,
      user: WaxDeckUser(
        id: 'us-1',
        username: 'admin',
        roles: <String>['admin'],
      ),
    ),
  );
  repo.albums[_album] =
      album ??
      const AlbumDetail(
        pid: _album,
        title: 'Long Exposure',
        barcode: '036000291452',
        label: 'Meridian Sound',
        country: 'US & Europe',
      );
  repo.entityCurationByKey['album/$_album'] = curation;
  return repo;
}

/// Somebody who may upload and is no administrator.
const _uploader = SessionState(
  authenticated: true,
  user: WaxDeckUser(
    id: 'us-2',
    username: 'wren',
    roles: <String>['member'],
    uploadEnabled: true,
  ),
);

/// The cover pin's read refused, counted.
class _PinRefused extends FakeRepository {
  _PinRefused()
    : super(
        sessionState: const SessionState(
          authenticated: true,
          user: WaxDeckUser(
            id: 'us-1',
            username: 'admin',
            roles: <String>['admin'],
          ),
        ),
      );

  var asked = 0;

  @override
  Future<bool> getEntityArtworkLock(
    String entityType,
    String entityPid, {
    String role = 'front',
  }) async {
    asked++;
    throw const WaxDeckApiException(
      code: 'forbidden',
      message: 'not an administrator',
      statusCode: 403,
    );
  }
}

/// The curation's read held until [answer] completes.
class _CurationWaits extends FakeRepository {
  _CurationWaits() : super(sessionState: _repo().sessionState);

  final answer = Completer<void>();

  @override
  Future<EntityCuration> getEntityCuration(
    String entityType,
    String entityPid,
  ) async {
    await answer.future;
    return super.getEntityCuration(entityType, entityPid);
  }
}

/// Wide enough for two panes, so the album pane the tests are about is
/// on screen from the first frame.
Future<void> _pump(WidgetTester tester, FakeRepository repo) async {
  tester.view.physicalSize = const Size(1200, 2000);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await pumpApp(
    tester,
    const ReleaseWorkbench(pid: _album),
    container: appContainer(repo: repo),
  );
}

void main() {
  testWidgets('the stored identity is what the fields open on', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);

    expect(_byId(SemanticsIds.albumEditor), findsOneWidget);
    // The workbench and its album pane read the release whole-library,
    // the key the bulk pane's save invalidates.
    final reads = repo.listItemsCalls.where((call) => call.facet == 'album');
    expect(reads, isNotEmpty);
    expect(reads.map((call) => call.mediaType), everyElement(isNull));
    expect(find.text('036000291452'), findsOneWidget);
    expect(find.text('Meridian Sound'), findsOneWidget);
    // Shown as stored, never client-validated: a scan keeps the tag
    // verbatim and an edit normalizes, so the two disagree by policy and
    // this is a value the write path would refuse.
    expect(find.text('US & Europe'), findsOneWidget);
  });

  testWidgets('a curated field names its source, not the wire token', (
    tester,
  ) async {
    final repo = _repo(
      curation: const [
        EntityCuratedField(
          field: 'label',
          value: 'Meridian Sound',
          source: 'user',
          locked: false,
        ),
      ],
    );
    await _pump(tester, repo);

    expect(find.text('a hand edit'), findsOneWidget);
    expect(find.text('user'), findsNothing);
    expect(find.text('tag'), findsNothing);
    expect(
      tester.getSemantics(find.text('a hand edit')),
      isSemantics(label: 'Label, a hand edit'),
    );
    // Barcode and country hold values read from the files.
    expect(find.text('the file\'s tags'), findsNWidgets(2));
    // The catalog number holds nothing, so its row draws no chip.
    expect(
      find.descendant(
        of: _byId(SemanticsIds.metadataField('catalog_number')),
        matching: find.byType(CodecChip),
      ),
      findsNothing,
    );
  });

  testWidgets('a field a provider filled names the provider', (tester) async {
    await _pump(
      tester,
      _repo(
        curation: const [
          EntityCuratedField(
            field: 'label',
            value: 'Meridian Sound',
            source: 'enrichment',
            provider: 'discogs',
            providerName: 'Discogs',
            locked: false,
          ),
        ],
      ),
    );

    expect(find.text('Discogs'), findsOneWidget);
  });

  testWidgets('a value the files put back after a clearing is not a hand '
      'edit', (tester) async {
    // Cleared with the lock off, then a track that states it was added.
    await _pump(
      tester,
      _repo(
        curation: const [
          EntityCuratedField(field: 'barcode', source: 'user', locked: false),
        ],
      ),
    );

    final chip = find.descendant(
      of: find.ancestor(
        of: _byId(SemanticsIds.metadataField('barcode')),
        matching: find.byType(WaxTextField),
      ),
      matching: find.byType(CodecChip),
    );
    expect(tester.widget<CodecChip>(chip).label, 'the file\'s tags');
  });

  group('the lock beside a field', () {
    Future<void> press(WidgetTester tester, String field) async {
      final lock = _byId(SemanticsIds.fieldLock(field));
      await tester.ensureVisible(lock);
      await tester.pumpAndSettle();
      await tester.tap(lock);
      await tester.pumpAndSettle();
    }

    String held(WidgetTester tester, String field) => tester
        .widget<EditableText>(
          find.descendant(
            of: _byId(SemanticsIds.metadataField(field)),
            matching: find.byType(EditableText),
          ),
        )
        .controller
        .text;

    testWidgets('says whose it is', (tester) async {
      await _pump(
        tester,
        _repo(
          curation: const [
            EntityCuratedField(
              field: 'label',
              value: 'Meridian Sound',
              source: 'enrichment',
              locked: true,
              lockSource: 'enrichment',
              lockProvider: 'musicbrainz',
              lockProviderName: 'MusicBrainz',
            ),
            EntityCuratedField(
              field: 'country',
              value: 'US & Europe',
              source: 'user',
              locked: true,
              lockSource: 'user',
            ),
          ],
        ),
      );

      final label = lockAt(tester, SemanticsIds.fieldLock('label'));
      expect(label.name, 'Unlock Label');
      expect(label.who, 'Locked by a match from MusicBrainz');
      expect((label.closed, label.filled), (true, false));
      final country = lockAt(tester, SemanticsIds.fieldLock('country'));
      expect(country.who, 'Locked by a person');
      expect((country.closed, country.filled), (true, true));
    });

    testWidgets('locks at once and lets go, an empty field too, and keeps '
        'what is typed', (tester) async {
      final repo = _repo();
      await _pump(tester, repo);
      final label = _byId(SemanticsIds.metadataField('label'));
      await tester.ensureVisible(label);
      await tester.enterText(label, 'half-typed');
      await tester.pump();

      await press(tester, 'label');
      await press(tester, 'catalog_number');
      expect(
        [
          for (final call in repo.setEntityLocksCalls)
            (call.entityType, call.entityPid, call.fields.single, call.locked),
        ],
        [
          ('album', _album, 'label', true),
          ('album', _album, 'catalog_number', true),
        ],
      );
      expect(repo.entityEdits, isEmpty);
      expect(held(tester, 'label'), 'half-typed');
      for (final field in ['label', 'catalog_number']) {
        final lock = lockAt(tester, SemanticsIds.fieldLock(field));
        expect((lock.closed, lock.who), (true, 'Locked by a person'));
      }

      await press(tester, 'label');
      expect(repo.setEntityLocksCalls.last.locked, isFalse);
      expect(lockAt(tester, SemanticsIds.fieldLock('label')).closed, isFalse);
      expect(held(tester, 'label'), 'half-typed');
    });

    for (final (why, other, force) in [
      ('and its save passes that lock', null, true),
      ("but no lock of somebody else's", 'country', false),
    ]) {
      testWidgets('is for what is typed already, $why', (tester) async {
        final repo = _repo(
          curation: [
            if (other != null)
              EntityCuratedField(
                field: other,
                value: 'XE',
                source: 'user',
                locked: true,
                lockSource: 'user',
              ),
          ],
        );
        await _pump(tester, repo);
        for (final field in ['label', ?other]) {
          final input = _byId(SemanticsIds.metadataField(field));
          await tester.ensureVisible(input);
          await tester.enterText(input, 'DE');
          await tester.pump();
        }
        await press(tester, 'label');

        final save = _byId(SemanticsIds.metadataSave);
        await tester.ensureVisible(save);
        await tester.pumpAndSettle();
        await tester.tap(save);
        await tester.pumpAndSettle();
        expect(repo.entityEdits.single.edits.keys, ['label', ?other]);
        expect(repo.entityEdits.single.force, force);
      });
    }

    testWidgets('stays through a save that locks nothing', (tester) async {
      final repo = _repo();
      await _pump(tester, repo);
      for (final field in ['label', 'country']) {
        final input = _byId(SemanticsIds.metadataField(field));
        await tester.ensureVisible(input);
        await tester.enterText(input, 'DE');
        await tester.pump();
      }
      await press(tester, 'label');
      for (final control in [
        SemanticsIds.metadataLock,
        SemanticsIds.metadataSave,
      ]) {
        await tester.ensureVisible(_byId(control));
        await tester.pumpAndSettle();
        await tester.tap(_byId(control));
        await tester.pumpAndSettle();
      }

      final edit = repo.entityEdits.single;
      expect((edit.force, edit.lock), (true, false));
      final call = repo.setEntityLocksCalls.last;
      expect(repo.setEntityLocksCalls, hasLength(2));
      expect((call.fields.single, call.locked), ('label', true));
      expect(lockAt(tester, SemanticsIds.fieldLock('label')).closed, isTrue);
      expect(lockAt(tester, SemanticsIds.fieldLock('country')).closed, isFalse);
    });

    testWidgets('takes no press until the locks are read', (tester) async {
      final repo = _CurationWaits()
        ..albums[_album] = const AlbumDetail(
          pid: _album,
          title: 'Long Exposure',
        );
      await _pump(tester, repo);
      VoidCallback? label() => tester
          .widget<WaxIconButton>(
            waxControl<WaxIconButton>(SemanticsIds.fieldLock('label')),
          )
          .onPressed;
      expect(label(), isNull);
      repo.answer.complete();
      await tester.pumpAndSettle();
      expect(label(), isNotNull);
    });

    testWidgets('let go, shows the value the files give the field', (
      tester,
    ) async {
      final repo = _repo(
        curation: const [
          EntityCuratedField(
            field: 'label',
            value: 'Meridian Sound',
            source: 'tag',
            locked: true,
            lockSource: 'user',
          ),
        ],
      );
      await _pump(tester, repo);
      repo.albums[_album] = const AlbumDetail(
        pid: _album,
        title: 'Long Exposure',
        label: 'The File Label',
      );
      await press(tester, 'label');
      expect(held(tester, 'label'), 'The File Label');
    });

    testWidgets('on the release ID says it holds the tracks', (tester) async {
      await _pump(tester, _repo());
      const holds =
          'Locked, it keeps its tracks whatever release their files name';
      expect(lockAt(tester, SemanticsIds.fieldLock('mbid')).who, holds);
      await press(tester, 'mbid');
      expect(
        lockAt(tester, SemanticsIds.fieldLock('mbid')).who,
        'Locked by a person\n$holds',
      );
      expect(lockAt(tester, SemanticsIds.fieldLock('sort')).who, isEmpty);
    });

    testWidgets('refused, is kept as a problem of the album and the field', (
      tester,
    ) async {
      final repo = _repo()
        ..metadataError = const WaxDeckApiException(
          code: 'catalog-maintenance',
          message: 'boom',
          statusCode: 503,
        );
      await _pump(tester, repo);
      await press(tester, 'label');

      final said = ProviderScope.containerOf(
        tester.element(find.byType(ReleaseWorkbench)),
      ).read(shellMessagesProvider)!;
      expect(said.problem, isTrue);
      expect(
        shellMessageText(said),
        explainError(AppLocalizationsEn(), repo.metadataError!),
      );
      expect(said.channel, ShellChannel.metadata);
      expect(said.subject, 'lock-label:$_album');
      expect(lockAt(tester, SemanticsIds.fieldLock('label')).closed, isFalse);
    });
  });

  testWidgets('only the fields that changed are sent, and they lock', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);

    await tester.enterText(
      _byId(SemanticsIds.metadataField('catalog_number')),
      'MER-114',
    );
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.metadataSave));
    await tester.pumpAndSettle();

    final edit = repo.entityEdits.single;
    expect(edit.entityType, 'album');
    expect(edit.entityPid, _album);
    // Sparse, because the endpoint locks what it is sent: the untouched
    // four must not be locked by a one-word change.
    expect(edit.edits, <String, String>{'catalog_number': 'MER-114'});
    expect(edit.lock, isTrue);
    expect(edit.force, isFalse);
    expect(edit.writeBack, isFalse);
  });

  testWidgets('nothing typed leaves Save with nothing to do', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);

    final save = tester.widget<WaxButton>(
      find.ancestor(
        of: _byId(SemanticsIds.metadataSave),
        matching: find.byType(WaxButton),
      ),
    );
    expect(save.onPressed, isNull);
  });

  testWidgets('the write-back and force switches reach the call', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);

    await tester.enterText(_byId(SemanticsIds.metadataField('label')), 'Nine');
    await tester.tap(_byId(SemanticsIds.metadataWriteback));
    await tester.tap(_byId(SemanticsIds.metadataForce));
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.metadataSave));
    await tester.pumpAndSettle();

    final edit = repo.entityEdits.single;
    expect(edit.writeBack, isTrue);
    expect(edit.force, isTrue);
  });

  // The refetch a save triggers can bring back a value somebody else
  // changed, and adopting it writes a controller - which notifies, which
  // rebuilds. Done while building, that is `setState` called during
  // build; the fields have to take the new value from outside the build
  // phase, the way the item editor's do.
  testWidgets('a field nobody typed in takes a value changed elsewhere', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);

    // Another administrator edits the barcode while this screen is open.
    repo.albums[_album] = const AlbumDetail(
      pid: _album,
      title: 'Long Exposure',
      barcode: '999999999999',
      label: 'Meridian Sound',
      country: 'US & Europe',
    );

    // Saving an unrelated field is what refetches, so this is the screen's
    // own path rather than a poke at the provider.
    await tester.enterText(_byId(SemanticsIds.metadataField('label')), 'Nine');
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.metadataSave));
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(find.text('999999999999'), findsOneWidget);
    // And the field the listener was typing in keeps what they typed.
    expect(find.text('Nine'), findsOneWidget);
  });

  testWidgets('a typed field outranks a value that changed under it', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);

    await tester.enterText(
      _byId(SemanticsIds.metadataField('barcode')),
      'typed-by-hand',
    );
    await tester.pumpAndSettle();
    repo.albums[_album] = const AlbumDetail(
      pid: _album,
      title: 'Long Exposure',
      barcode: '999999999999',
      label: 'Meridian Sound',
    );
    await tester.enterText(_byId(SemanticsIds.metadataField('label')), 'Nine');
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.metadataSave));
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(find.text('typed-by-hand'), findsOneWidget);
    expect(find.text('999999999999'), findsNothing);
  });

  testWidgets('a catalog refresh keeps what is being typed and takes what '
      'changed elsewhere', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);
    expect(find.text('a hand edit'), findsNothing);

    await tester.enterText(
      _byId(SemanticsIds.metadataField('barcode')),
      'typed-by-hand',
    );
    await tester.pumpAndSettle();
    // Another administrator sets the barcode and the label, and the
    // catalog says so.
    repo.albums[_album] = const AlbumDetail(
      pid: _album,
      title: 'Long Exposure',
      barcode: '999999999999',
      label: 'Elsewhere Sound',
      country: 'US & Europe',
    );
    repo.entityCurationByKey['album/$_album'] = const [
      EntityCuratedField(
        field: 'label',
        value: 'Elsewhere Sound',
        source: 'user',
        locked: true,
      ),
    ];
    ProviderScope.containerOf(
      tester.element(find.byType(ReleaseWorkbench)),
      listen: false,
    ).read(catalogFanOutProvider).sweep(CatalogRefresh.head);
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(find.text('typed-by-hand'), findsOneWidget);
    expect(find.text('999999999999'), findsNothing);
    expect(find.text('Elsewhere Sound'), findsOneWidget);
    // The label's source is the curation read, which the sweep reached too.
    expect(find.text('a hand edit'), findsOneWidget);
  });

  // The server normalizes barcode and country on the way in, so what
  // comes back is not what was typed. Without re-seeding what was sent,
  // the field reads as an edit in flight for ever: Save stays lit and
  // re-sends the same un-normalized string on every press.
  testWidgets('a normalized value comes back and the field settles', (
    tester,
  ) async {
    final repo = _repo();
    // Standing in for the server's own normalizer, which strips the
    // separators a listener types.
    repo.normalizeEntityEdit = (field, value) =>
        field == 'barcode' ? value.replaceAll('-', '') : value;
    await _pump(tester, repo);

    await tester.enterText(
      _byId(SemanticsIds.metadataField('barcode')),
      '0-36000-29145-3',
    );
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.metadataSave));
    await tester.pumpAndSettle();

    expect(find.text('036000291453'), findsOneWidget);
    final save = tester.widget<WaxButton>(
      find.ancestor(
        of: _byId(SemanticsIds.metadataSave),
        matching: find.byType(WaxButton),
      ),
    );
    expect(
      save.onPressed,
      isNull,
      reason: 'the field took the stored value, so nothing is left to save',
    );
  });

  testWidgets('the album says what it is before it offers to change it', (
    tester,
  ) async {
    // The complaint the rebuild answers: five text fields and a Save,
    // with no cover, no title, and no sign of what an edit reaches.
    final repo = _repo(
      album: const AlbumDetail(
        pid: _album,
        title: 'Long Exposure',
        year: 1975,
        itemCount: 2,
        totalDurationMs: 2460000,
      ),
    );
    repo.facetItems['album ${_album.substring(3)}'] = <ItemSummary>[
      testItem('tr-A', title: 'Salt Harbour'),
      testItem('tr-B', title: 'Nightjar'),
    ];
    await _pump(tester, repo);

    expect(find.text('Long Exposure'), findsWidgets);
    final summary = _byId(SemanticsIds.albumEditorTracks);
    expect(summary, findsOneWidget);
    // Scoped to the pane's summary: the workbench list beside it draws
    // the year and the track titles too.
    expect(
      find.descendant(of: summary, matching: find.textContaining('1975')),
      findsOneWidget,
    );
    expect(
      find.descendant(of: summary, matching: find.text('Salt Harbour')),
      findsOneWidget,
    );
    expect(
      find.descendant(of: summary, matching: find.text('Nightjar')),
      findsOneWidget,
    );
    expect(
      tester.getSemantics(
        find.descendant(of: summary, matching: find.text('Long Exposure')),
      ),
      isSemantics(label: 'Long Exposure\n1975 · 2 tracks · 41 min'),
    );
    // The cover grid, in entity mode: the front slot is what an album
    // holds, and the pin is what explains one refusing every cover.
    expect(_byId(SemanticsIds.artSlot('front')), findsOneWidget);
    expect(_byId(SemanticsIds.artLock), findsOneWidget);
    // Each heading names its section; no kicker repeats it.
    expect(find.text('Release identity'), findsOneWidget);
    expect(find.text('On this release'), findsOneWidget);
    for (final kicker in <String>[
      'What this edition is',
      'What a write-back reaches',
      'On the tracks',
    ]) {
      expect(find.text(kicker.toUpperCase()), findsNothing, reason: kicker);
    }
  });

  testWidgets('total tracks is a derived number, not a field', (tester) async {
    // The album bug asked to edit it; nothing stores it. The row says
    // the count, and its Derived chip why there is no input, so the
    // answer is on the screen rather than silently missing from the form.
    final repo = _repo(
      album: const AlbumDetail(
        pid: _album,
        title: 'Long Exposure',
        itemCount: 9,
      ),
    );
    await _pump(tester, repo);

    final row = _byId(SemanticsIds.albumEditorTotalTracks);
    expect(row, findsOneWidget);
    expect(find.descendant(of: row, matching: find.text('9')), findsOneWidget);
    expect(
      find.descendant(of: row, matching: find.text('Derived')),
      findsOneWidget,
    );
    expect(
      tester.getSemantics(find.descendant(of: row, matching: find.text('9'))),
      isSemantics(label: 'Total tracks\n9\nDerived'),
    );
    // Read-only: no text box to type a different count into.
    expect(
      find.descendant(of: row, matching: find.byType(TextField)),
      findsNothing,
    );
  });

  testWidgets('the sort name and MusicBrainz id are editable', (tester) async {
    // Two fields the endpoint has always taken and the screen never
    // offered, so the only way to set them was another client.
    final repo = _repo(
      album: const AlbumDetail(
        pid: _album,
        title: 'Long Exposure',
        sortKey: 'Long Exposure',
      ),
    );
    await _pump(tester, repo);

    expect(_byId(SemanticsIds.albumEditorNames), findsOneWidget);
    expect(_byId(SemanticsIds.metadataField('sort')), findsOneWidget);
    expect(_byId(SemanticsIds.metadataField('mbid')), findsOneWidget);

    await tester.enterText(
      _byId(SemanticsIds.metadataField('mbid')),
      '1f3a9d2e-0000-4000-8000-abcdefabcdef',
    );
    await tester.pumpAndSettle();
    await tester.tap(_byId(SemanticsIds.metadataSave));
    await tester.pumpAndSettle();

    expect(repo.entityEdits, hasLength(1));
    expect(repo.entityEdits.single.edits, <String, String>{
      'mbid': '1f3a9d2e-0000-4000-8000-abcdefabcdef',
    });
  });

  testWidgets('a format example sits inside its field, with no help under it', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);

    // Media is empty on this release, so its example is what shows.
    final media = tester.widget<WaxTextField>(
      waxControl<WaxTextField>(SemanticsIds.metadataField('media')),
    );
    expect(media.hint, 'CD, Vinyl, Digital Media');
    expect(media.helperText, isNull);
    expect(find.textContaining('A-to-Z'), findsNothing);
    expect(find.textContaining('Counted from the tracks'), findsNothing);
    // The write-back consequence rides an info tip beside its switch.
    expect(
      infoTipHolding(
        'Also rewrites the matching tags in every track. '
        'Each track has its own Media.',
      ),
      findsOneWidget,
    );
  });

  testWidgets('the cover pin is written through the entity endpoint', (
    tester,
  ) async {
    // The one way out of a cover cleared and left pinned: setting
    // artwork cannot say "stop refusing", and clearing it again does
    // nothing at all.
    final repo = _repo();
    await _pump(tester, repo);

    await tester.tap(_byId(SemanticsIds.artLock));
    await tester.pumpAndSettle();

    expect(repo.entityArtworkLocks['album/$_album/front'], isTrue);
  });

  testWidgets('a cover pin the server refuses to read is asked once', (
    tester,
  ) async {
    final repo = _PinRefused()
      ..albums[_album] = const AlbumDetail(pid: _album, title: 'Long Exposure');
    await _pump(tester, repo);
    await tester.pump(const Duration(seconds: 2));
    await tester.pump();
    expect(repo.asked, 1);
  });

  testWidgets('a member gets the refusal rather than an editable form', (
    tester,
  ) async {
    final repo = _repo()..sessionState = _uploader;
    await _pump(tester, repo);

    expect(_byId(SemanticsIds.albumEditor), findsNothing);
    expect(
      find.text(
        'Only administrators and whoever uploaded all of its tracks can edit '
        'a release',
      ),
      findsOneWidget,
    );
  });

  group('filled in from its release', () {
    const release = AlbumDetail(
      pid: _album,
      title: 'Long Exposure',
      mbid: 'cc197bad-dc9c-440d-a5b5-d52ba2e14234',
      country: 'GB',
      mayCurate: true,
      mayFill: true,
    );
    Finder fill() => _byId(SemanticsIds.albumFill);

    String? said(WidgetTester tester) => shellMessageText(
      ProviderScope.containerOf(tester.element(find.byType(ReleaseWorkbench)))
          .read(shellMessagesProvider)!,
    );

    TextEditingController typed(WidgetTester tester, String field) => tester
        .widget<EditableText>(
          find.descendant(
            of: _byId(SemanticsIds.metadataField(field)),
            matching: find.byType(EditableText),
          ),
        )
        .controller;

    testWidgets('is offered only where the server has something to ask', (
      tester,
    ) async {
      // One that looks nothing up says so of an album with an ID too.
      const unasked = AlbumDetail(
        pid: _album,
        title: 'Long Exposure',
        mbid: 'cc197bad-dc9c-440d-a5b5-d52ba2e14234',
        mayCurate: true,
      );
      await _pump(tester, _repo(album: unasked));
      expect(_byId(SemanticsIds.albumEditor), findsOneWidget);
      expect(fill(), findsNothing);
    });

    testWidgets('shows what it filled in the fields, beside what is being '
        'typed, and names it', (tester) async {
      final repo = _repo(album: release)
        ..albumFillValues = const {
          'label': 'Meridian Sound',
          'barcode': '036000291452',
        }
        ..albumFillResult = const AlbumFill(
          filled: [
            'label',
            'barcode',
            'track_total',
            'media',
            'genre',
            'credits',
          ],
          unanswered: false,
        );
      await _pump(tester, repo);
      await tester.enterText(
        _byId(SemanticsIds.metadataField('media')),
        '2xVinyl',
      );
      await tester.pumpAndSettle();

      final gate = repo.albumFillGate = Completer<void>();
      await tester.ensureVisible(fill());
      await tester.tap(fill());
      await tester.pump();
      // Busy as for a save: neither this nor Save takes a press.
      await tester.tap(fill(), warnIfMissed: false);
      await tester.tap(_byId(SemanticsIds.metadataSave), warnIfMissed: false);
      await tester.pump();
      expect(repo.albumFillCalls, [(pid: _album, writeBack: false)]);
      expect(repo.entityEdits, isEmpty);

      gate.complete();
      await tester.pumpAndSettle();
      expect(typed(tester, 'label').text, 'Meridian Sound');
      expect(typed(tester, 'barcode').text, '036000291452');
      expect(typed(tester, 'media').text, '2xVinyl');
      expect(find.text('Save 1 change'), findsOneWidget);
      expect(
        said(tester),
        'Filled in: Label, Barcode, Track total, Media, Genre, Credits',
      );
    });

    testWidgets('waits for a typed release ID to be saved, and says so', (
      tester,
    ) async {
      const why = 'Save the release ID first';
      final repo = _repo(album: release);
      await _pump(tester, repo);
      node() => tester.getSemantics(fill()).getSemanticsData();
      expect(node().flagsCollection.isEnabled, Tristate.isTrue);
      expect(find.text(why), findsNothing);

      await tester.enterText(
        _byId(SemanticsIds.metadataField('mbid')),
        '11111111-dc9c-440d-a5b5-d52ba2e14234',
      );
      await tester.pumpAndSettle();
      await tester.ensureVisible(fill());
      await tester.pumpAndSettle();
      await tester.tap(fill(), warnIfMissed: false);
      await tester.pumpAndSettle();
      expect(repo.albumFillCalls, isEmpty, reason: 'it looks up the stored ID');
      expect(node().flagsCollection.isEnabled, Tristate.isFalse);
      expect(node().hint, why);
      expect(find.text(why), findsOneWidget);

      final save = _byId(SemanticsIds.metadataSave);
      await tester.ensureVisible(save);
      await tester.pumpAndSettle();
      await tester.tap(save);
      await tester.pumpAndSettle();
      expect(find.text(why), findsNothing);
      await tester.ensureVisible(fill());
      await tester.pumpAndSettle();
      await tester.tap(fill());
      await tester.pumpAndSettle();
      expect(repo.albumFillCalls, hasLength(1));
    });

    testWidgets('takes the write-back switch along', (tester) async {
      final repo = _repo(album: release);
      await _pump(tester, repo);
      final writeBack = _byId(SemanticsIds.metadataWriteback);
      await tester.ensureVisible(writeBack);
      await tester.pumpAndSettle();
      await tester.tap(writeBack);
      await tester.pumpAndSettle();
      await tester.ensureVisible(fill());
      await tester.pumpAndSettle();
      await tester.tap(fill());
      await tester.pumpAndSettle();

      expect(repo.albumFillCalls, [(pid: _album, writeBack: true)]);
      expect(said(tester), 'MusicBrainz had nothing to add');
    });
  });

  group("the release's cover", () {
    const release = AlbumDetail(
      pid: _album,
      title: 'Long Exposure',
      mbid: 'cc197bad-dc9c-440d-a5b5-d52ba2e14234',
      mayCurate: true,
      mayFill: true,
    );
    const group = 'rg-01JZX5N8QW3F4V9T2B7KDGROUP0';
    const grouped = AlbumDetail(
      pid: _album,
      title: 'Long Exposure',
      releaseGroupPid: group,
      mayCurate: true,
    );
    Finder cover() => _byId(SemanticsIds.artReleaseCover);

    WaxButton button(WidgetTester tester) => tester.widget<WaxButton>(
      waxControl<WaxButton>(SemanticsIds.artReleaseCover),
    );

    List<String?> heard(WidgetTester tester) {
      final said = <String?>[];
      final sub =
          ProviderScope.containerOf(
            tester.element(find.byType(ReleaseWorkbench)),
          ).listen(shellMessagesProvider, (_, next) {
            if (next != null) said.add(shellMessageText(next));
          });
      addTearDown(sub.close);
      return said;
    }

    Future<void> ask(WidgetTester tester) async {
      await tester.ensureVisible(cover());
      await tester.pumpAndSettle();
      await tester.tap(cover());
    }

    testWidgets('is offered for an album with a release or a group ID', (
      tester,
    ) async {
      for (final (what, album, groupId, offered) in [
        ('a release ID', release, '', true),
        ('a group ID', grouped, 'e6b7a1c0-1f0e-4d9e-8f39-1a2b3c4d5e6f', true),
        ('a group without one', grouped, '', false),
        (
          'neither',
          const AlbumDetail(pid: _album, title: 'Long Exposure'),
          '',
          false,
        ),
      ]) {
        final repo = _repo(album: album)
          ..entityValuesByKey['release-group/$group'] = {'mbid': groupId};
        await tester.pumpWidget(const SizedBox());
        await _pump(tester, repo);
        expect(cover(), offered ? findsOneWidget : findsNothing, reason: what);
      }
    });

    testWidgets('replaces the one there, with the write-back switch, and is '
        'busy while it is looked for', (tester) async {
      final repo = _repo(album: release)
        ..artworkRefreshGate = Completer<void>();
      await _pump(tester, repo);
      final said = heard(tester);
      final writeBack = _byId(SemanticsIds.metadataWriteback);
      await tester.ensureVisible(writeBack);
      await tester.pumpAndSettle();
      await tester.tap(writeBack);
      await tester.pumpAndSettle();
      expect(button(tester).label, "Use the release's cover");

      await ask(tester);
      await tester.pump(const Duration(milliseconds: 100));
      expect(button(tester).busy, isTrue);
      expect(repo.refreshEntityArtworkCalls, [
        (
          entityType: 'album',
          entityPid: _album,
          replace: true,
          writeBack: true,
        ),
      ]);
      expect(said, isEmpty);

      repo.artworkRefreshGate!.complete();
      await tester.pumpAndSettle();
      expect(button(tester).busy, isFalse);
      expect(said, ["The release's cover is in place"]);
    });

    testWidgets('that another source gave is said to be of that one', (
      tester,
    ) async {
      final repo = _repo(album: release)
        ..artworkRefreshSource = (id: 'deezer', name: 'Deezer');
      await _pump(tester, repo);
      final said = heard(tester);
      await ask(tester);
      await tester.pumpAndSettle();
      expect(said, ['A cover from Deezer is in place']);
    });

    testWidgets('that no source has, or that a source did not answer for, is '
        'said, the last as a problem', (tester) async {
      final repo = _repo(album: release)..artworkRefreshOutcome = 'none';
      await _pump(tester, repo);
      final said = heard(tester);
      final container = ProviderScope.containerOf(
        tester.element(find.byType(ReleaseWorkbench)),
      );
      await ask(tester);
      await tester.pumpAndSettle();
      expect(said.removeLast(), 'No source has a cover for this release.');
      expect(bellRows(container), isEmpty);

      repo
        ..artworkRefreshOutcome = 'unanswered'
        ..artworkRefreshSource = (
          id: 'coverartarchive',
          name: 'Cover Art Archive',
        );
      await ask(tester);
      await tester.pumpAndSettle();
      const why =
          'Cover Art Archive did not answer. Nothing changed. Try again in a '
          'while.';
      expect(said.removeLast(), why);
      expect(bellRows(container), hasLength(1));

      repo.artworkRefreshOutcome = 'found';
      await ask(tester);
      await tester.pumpAndSettle();
      expect(bellRows(container), isEmpty, reason: 'done again, it is settled');
    });

    testWidgets('waits for a typed release ID to be saved', (tester) async {
      final repo = _repo(album: release);
      await _pump(tester, repo);
      await tester.enterText(
        _byId(SemanticsIds.metadataField('mbid')),
        '11111111-dc9c-440d-a5b5-d52ba2e14234',
      );
      await tester.pumpAndSettle();
      expect(button(tester).onPressed, isNull);
      expect(button(tester).detail, 'Save the release ID first');
      expect(repo.refreshEntityArtworkCalls, isEmpty);
    });
  });

  testWidgets("the album page shows the album's genres", (tester) async {
    // The first track holds none of them.
    final tracks = [testItem('tr-A', title: 'Salt Harbour')];
    final repo =
        _repo(
            items: tracks,
            album: const AlbumDetail(
              pid: _album,
              title: 'Long Exposure',
              year: 1981,
              genres: [
                AlbumGenre(name: 'Rock', trackCount: 11),
                AlbumGenre(name: 'Dub', trackCount: 1),
              ],
              trackCount: 12,
            ),
          )
          ..itemDetailYear = 1975
          ..itemDetailGenres = const ['Blues']
          ..facetItems['album ${_album.substring(3)}'] = tracks;
    tester.view.physicalSize = const Size(1200, 2000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(
      tester,
      const AlbumScreen(pid: _album),
      container: appContainer(repo: repo),
    );
    await tester.pumpAndSettle();

    final chips = tester
        .widgetList<CodecChip>(find.byType(CodecChip))
        .map((chip) => chip.label);
    expect(chips, containsAllInOrder(['1981', 'Rock', 'Dub']));
    expect(chips, isNot(contains('Blues')));
    expect(chips, isNot(contains('1975')));
  });

  testWidgets('an album that will not load says so and offers a retry', (
    tester,
  ) async {
    final repo = _repo()..albums.clear();
    await _pump(tester, repo);

    expect(find.text('Could not load this album'), findsOneWidget);
    expect(_byId(SemanticsIds.albumEditor), findsNothing);
  });
}
