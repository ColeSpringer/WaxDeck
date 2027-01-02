import 'dart:async';
import 'dart:typed_data';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/artwork/artwork_store.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/explain_error.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_es.dart';
import 'package:waxdeck/src/metadata/entity_editor_screen.dart';
import 'package:waxdeck/src/music/artist_screen.dart';
import 'package:waxdeck/src/music/index_screen.dart';
import 'package:waxdeck/src/music/listing_screen.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/shell/navigation_history.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/sync/catalog_reads.dart';
import 'package:waxdeck/src/uploads/audio_drop_area.dart';
import 'package:waxdeck/src/uploads/file_picker_port.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'router_stack.dart';
import 'wax_finders.dart';

// The artist and release-group editors: curation-seeded fields, sparse
// saves through the entity endpoint, the write-back switch only where a
// value has files to reach, and the administrators-only refusal.

const _artist = 'ar-01HZX5N8QW3F4V9T2B7KD3M9R6';
const _group = 'rg-01HZX5N8QW3F4V9T2B7KD3M9R6';

SessionState _session({bool admin = true}) => SessionState(
  authenticated: true,
  user: WaxDeckUser(
    id: 'us-1',
    username: admin ? 'admin' : 'listener',
    roles: <String>[admin ? 'admin' : 'member'],
  ),
);

/// A library with nothing to say of any entity: no member lists under
/// one, and no card answers for one.
FakeRepository _bare({bool admin = true}) => FakeRepository(
  sessionState: _session(admin: admin),
  items: [testItem('tr-1')],
);

/// [_bare], with the entities these tests edit in it: each answers its
/// card, as one that is there does.
FakeRepository _repo({bool admin = true}) => _bare(admin: admin)
  ..entityCards[_artist] = _artistCard(_artist, _oldName)
  ..entityCards[_survivor] = _artistCard(_survivor, _newName)
  ..entityCards[_group] = const EntityCard(
    pid: _group,
    kind: EntityCardKind.releaseGroup,
    title: 'Long Exposure',
  );

/// A library whose card read fails.
class _CardReadFails extends FakeRepository {
  _CardReadFails() : super(sessionState: _session());

  @override
  Future<EntityResolution> resolveEntities(List<String> pids) async {
    throw const WaxDeckApiException(
      code: 'internal',
      message: 'boom',
      statusCode: 500,
    );
  }
}

/// A library whose card read fails while [failing].
class _CardReadTurns extends FakeRepository {
  _CardReadTurns() : super(sessionState: _session());

  bool failing = false;

  @override
  Future<EntityResolution> resolveEntities(List<String> pids) async {
    if (failing) {
      throw const WaxDeckApiException(
        code: 'internal',
        message: 'boom',
        statusCode: 500,
      );
    }
    return super.resolveEntities(pids);
  }
}

/// A library whose card read does not answer until [answer] completes.
class _CardReadWaits extends FakeRepository {
  _CardReadWaits() : super(sessionState: _session());

  final answer = Completer<void>();

  @override
  Future<EntityResolution> resolveEntities(List<String> pids) async {
    await answer.future;
    return super.resolveEntities(pids);
  }
}

const _notHere = 'That is not here any more.';

Future<void> _pump(
  WidgetTester tester,
  FakeRepository repo, {
  required EditableEntity entity,
  required String pid,
  Locale locale = const Locale('en'),
  double width = 800,
}) async {
  tester.view.physicalSize = Size(width, 2400);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await pumpApp(
    tester,
    EntityEditorScreen(entity: entity, pid: pid),
    container: appContainer(repo: repo),
    locale: locale,
  );
}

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

Finder _field(String name) =>
    find.bySemanticsIdentifier(SemanticsIds.metadataField(name));

Finder _id(String id) => find.bySemanticsIdentifier(id);

final _renameWriteBack = _id(SemanticsIds.entityRenameWriteBack);
final _renameApply = _id(SemanticsIds.entityRenameApply);
final _renameConfirm = _id(SemanticsIds.entityRenameConfirm);

final _choose = _id(SemanticsIds.artSlotSet('front'));
final _remove = _id(SemanticsIds.artSlotClear('front'));
final _automatic = _id(SemanticsIds.artAutomatic);
final _lookAgain = _id(SemanticsIds.artLookAgain);
final _keep = _id(SemanticsIds.artLock);
const _pin = 'artist/$_artist/front';

ArtRoleInfo _picture({String source = 'enrichment'}) => ArtRoleInfo(
  role: 'front',
  format: 'jpeg',
  width: 600,
  height: 600,
  source: source,
  provider: source == 'enrichment' ? 'deezer' : null,
  providerName: source == 'enrichment' ? 'Deezer' : null,
);

/// [_repo] with the artist's picture as given: [front] held, or nothing,
/// and the pin [kept].
FakeRepository _pictured({ArtRoleInfo? front, bool kept = false}) {
  final repo = _repo();
  if (front != null) {
    repo.artRoles.add(front);
    repo.artSource = ArtSource(source: front.source!, provider: front.provider);
  } else if (kept) {
    repo.artRoles.add(const ArtRoleInfo(role: 'front', locked: true));
  }
  if (kept) repo.entityArtworkLocks[_pin] = true;
  return repo;
}

/// What the switch under the picture says and how it stands.
(String, bool, bool) _switchOf(WidgetTester tester) {
  final control = tester.widget<WaxSwitch>(
    find.ancestor(of: _keep, matching: find.byType(WaxSwitch)),
  );
  return (control.label, control.value, control.onChanged != null);
}

/// A pin read that does not answer until [answer] completes.
class _PinReadWaits extends FakeRepository {
  _PinReadWaits() : super(sessionState: _session());

  final answer = Completer<void>();

  @override
  Future<bool> getEntityArtworkLock(
    String entityType,
    String entityPid, {
    String role = 'front',
  }) async {
    await answer.future;
    return super.getEntityArtworkLock(entityType, entityPid, role: role);
  }
}

Future<void> _press(WidgetTester tester, Finder control) async {
  await tester.ensureVisible(control);
  await tester.pumpAndSettle();
  await tester.tap(control);
  await tester.pumpAndSettle();
}

const _survivor = 'ar-01HZX5N8QW3F4V9T2B7KD3M9SUR';

/// An artist whose MusicBrainz id, cleared, re-keys it onto [_survivor].
FakeRepository _merging() {
  final repo = _repo()..entityEditMergesInto = _survivor;
  repo.entityCurationByKey['artist/$_artist'] = const [
    EntityCuratedField(
      field: 'mbid',
      value: 'b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d',
      source: 'user',
      locked: false,
    ),
  ];
  return repo;
}

const _oldName = 'The Bree Trio';
const _newName = 'The Bree Quartet';

EntityCard _artistCard(String pid, String title) =>
    EntityCard(pid: pid, kind: EntityCardKind.artist, title: title);

FacetBucket _artistBucket(String pid, String label) =>
    FacetBucket(key: pid.substring(3), label: label, count: 1, entityPid: pid);

/// A library whose artists index holds [_artist] under [_oldName].
FakeRepository _indexed() {
  final repo = _repo();
  repo.facets['artist'] = [_artistBucket(_artist, _oldName)];
  repo.facetItems['artist ${_artist.substring(3)}'] = [testItem('tr-1')];
  repo.entityCards[_artist] = _artistCard(_artist, _oldName);
  return repo;
}

/// The whole app on the artists index, the artist's page opened from its
/// row and the editor from that page's overflow.
Future<GoRouter> _openFromIndex(
  WidgetTester tester,
  FakeRepository repo, {
  ArtworkStore? artwork,
  FilePickerPort? picker,
}) async {
  tester.view.physicalSize = const Size(1600, 2400);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final container = appContainer(
    repo: repo,
    artwork: artwork,
    extra: [if (picker != null) filePickerProvider.overrideWithValue(picker)],
  );
  await pumpWholeApp(tester, container: container);
  final router = container.read(routerProvider)
    ..go(WaxRoute.musicIndex(MusicDimension.artists));
  await tester.pumpAndSettle();
  await tester.tap(find.text(_oldName));
  await tester.pumpAndSettle();
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.entityOverflow));
  await tester.pumpAndSettle();
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.entityEditMetadata));
  await tester.pumpAndSettle();
  return router;
}

/// The button the identifier [control] stands on.
Finder _buttonAt(Finder control) =>
    find.ancestor(of: control, matching: find.byType(WaxButton));

/// Types [_newName] into the rename box, applies and confirms; the
/// catalog becomes [after] while the server holds the answer.
Future<void> _rename(
  WidgetTester tester,
  FakeRepository repo, {
  required void Function() after,
}) async {
  final gate = repo.renameEntityGate = Completer<void>();
  final field = find.bySemanticsIdentifier(
    SemanticsIds.entityRenameField('name'),
  );
  await tester.ensureVisible(field);
  await tester.pumpAndSettle();
  await tester.enterText(field, _newName);
  await tester.pumpAndSettle();
  final apply = find.bySemanticsIdentifier(SemanticsIds.entityRenameApply);
  await tester.ensureVisible(apply);
  await tester.pumpAndSettle();
  await tester.tap(apply);
  await tester.pumpAndSettle();
  await tester.tap(
    find.bySemanticsIdentifier(SemanticsIds.entityRenameConfirm),
  );
  await tester.pumpAndSettle();
  after();
  gate.complete();
  await tester.pumpAndSettle();
}

/// The arrow of the page on top.
Future<void> _back(WidgetTester tester) async {
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.navBack).last);
  await tester.pumpAndSettle();
}

/// The credit of each row the artist page of [pid] holds.
List<String?> _credits(WidgetTester tester, String pid) {
  final container = ProviderScope.containerOf(
    tester.element(find.byType(ArtistScreen)),
    listen: false,
  );
  final listing = (
    dimension: MusicDimension.artists,
    segment: pid,
    domain: BrowseDomain.music,
    order: null,
  );
  return [
    for (final item in container.read(musicItemsProvider(listing)).value!.items)
      item.artist,
  ];
}

/// The whole app at a desktop window, the artist's editor pushed over
/// Music as the artist's overflow opens it.
Future<(GoRouter, ProviderContainer)> _openInApp(
  WidgetTester tester,
  FakeRepository repo, {
  String from = WaxRoute.music,
  String pid = _artist,
}) async {
  tester.view.physicalSize = const Size(1600, 1200);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final container = appContainer(repo: repo);
  await pumpWholeApp(tester, container: container);
  final router = container.read(routerProvider)..go(from);
  await tester.pumpAndSettle();
  unawaited(router.push<void>(WaxRoute.metadata(pid)));
  await tester.pumpAndSettle();
  return (router, container);
}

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

const _heldId = 'b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d';

/// What each source chip on screen says.
List<String> _chips(WidgetTester tester) => [
  for (final chip in tester.widgetList<CodecChip>(find.byType(CodecChip)))
    chip.label,
];

/// Clears the MusicBrainz id and saves.
Future<void> _clearMbid(WidgetTester tester) async {
  await tester.enterText(_field('mbid'), '');
  await tester.pump();
  await _save(tester);
}

Future<void> _save(WidgetTester tester) async {
  final save = find.bySemanticsIdentifier(SemanticsIds.metadataSave);
  await tester.ensureVisible(save);
  await tester.pumpAndSettle();
  await tester.tap(save);
  await tester.pumpAndSettle();
}

void main() {
  testWidgets('the artist editor seeds from curation and saves sparsely', (
    tester,
  ) async {
    final repo = _repo();
    repo.entityCurationByKey['artist/$_artist'] = const [
      EntityCuratedField(
        field: 'sort',
        value: 'Bree Trio, The',
        source: 'user',
        locked: true,
      ),
    ];
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);
    final raised = _raised(tester);

    // The curated override is what the input holds; the uncurated
    // field nothing fills is empty.
    expect(find.text('Bree Trio, The'), findsOneWidget);
    await tester.enterText(
      _field('mbid'),
      'b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d',
    );
    await tester.pump();
    await _save(tester);
    expect(raised.map(shellMessageText), ['Saved']);

    // Only the field that changed rides the write.
    final edit = repo.entityEdits.single;
    expect(edit.entityType, 'artist');
    expect(edit.entityPid, _artist);
    expect(edit.edits, {'mbid': 'b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d'});
    expect(edit.writeBack, isFalse);
  });

  testWidgets('a catalog refresh keeps what is being typed and takes what '
      'changed elsewhere', (tester) async {
    const elsewhere = 'c4d1a6e0-2f0b-4a53-9d8c-5d1f3e8a7b21';
    final repo = _repo();
    repo.entityCurationByKey['artist/$_artist'] = const [
      EntityCuratedField(
        field: 'sort',
        value: 'Bree Trio, The',
        source: 'user',
        locked: true,
      ),
    ];
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);
    await tester.enterText(_field('sort'), 'Half-typed');
    await tester.pump();

    // Another administrator changes both fields, and the catalog says so.
    repo.entityCurationByKey['artist/$_artist'] = const [
      EntityCuratedField(
        field: 'sort',
        value: 'Changed Elsewhere',
        source: 'user',
        locked: true,
      ),
      EntityCuratedField(
        field: 'mbid',
        value: elsewhere,
        source: 'user',
        locked: true,
      ),
    ];
    ProviderScope.containerOf(
      tester.element(find.byType(EntityEditorScreen)),
      listen: false,
    ).read(catalogFanOutProvider).sweep(CatalogRefresh.head);
    await tester.pumpAndSettle();

    expect(find.text('Half-typed'), findsOneWidget);
    expect(find.text('Changed Elsewhere'), findsNothing);
    expect(find.text(elsewhere), findsOneWidget);
  });

  testWidgets('an uncurated field has no source chip; a curated one names it', (
    tester,
  ) async {
    final repo = _repo();
    repo.entityCurationByKey['artist/$_artist'] = const [
      EntityCuratedField(
        field: 'sort',
        value: 'Bree Trio, The',
        source: 'user',
        locked: false,
      ),
    ];
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);

    expect(find.text('Source unknown'), findsNothing);
    expect(find.text('a hand edit'), findsOneWidget);
    // The curated row's chip is the only one: the other field is empty.
    expect(find.byType(CodecChip), findsOneWidget);
    expect(find.text('the file\'s tags'), findsNothing);
  });

  testWidgets('an id an approval set names the provider', (tester) async {
    final repo = _repo();
    repo.entityCurationByKey['artist/$_artist'] = const [
      EntityCuratedField(
        field: 'mbid',
        value: _heldId,
        source: 'enrichment',
        provider: 'musicbrainz',
        providerName: 'MusicBrainz',
        locked: false,
      ),
    ];
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);

    expect(_chips(tester), ['MusicBrainz']);
  });

  testWidgets('an artist\'s id with no row is the file\'s, and can be '
      'cleared', (tester) async {
    final repo = _repo()
      ..entityValuesByKey['artist/$_artist'] = {'mbid': _heldId};
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);

    expect(find.text(_heldId), findsOneWidget);
    expect(_chips(tester), ['the file\'s tags']);

    await _clearMbid(tester);
    expect(repo.entityEdits.single.edits, {'mbid': ''});
    expect(find.text(_heldId), findsNothing);
  });

  testWidgets('a release group\'s id with no row is the file\'s, and its type '
      'is the one held', (tester) async {
    final repo = _repo()
      ..entityValuesByKey['release-group/$_group'] = {
        'mbid': _heldId,
        'type': 'ep',
      };
    await _pump(tester, repo, entity: EditableEntity.releaseGroup, pid: _group);

    expect(find.text(_heldId), findsOneWidget);
    expect(_chips(tester), ['the file\'s tags']);
    expect(find.text('EP'), findsOneWidget);
    final save = tester.widget<WaxButton>(
      _buttonAt(_id(SemanticsIds.metadataSave)),
    );
    expect(save.onPressed, isNull);
  });

  for (final (entity, pid, field) in [
    (EditableEntity.artist, _artist, 'mbid'),
    (EditableEntity.artist, _artist, 'sort'),
    (EditableEntity.releaseGroup, _group, 'type'),
  ]) {
    testWidgets("the lock beside ${entity.wire}'s $field locks it at once and "
        'lets it go', (tester) async {
      final repo = _repo();
      await _pump(tester, repo, entity: entity, pid: pid);
      final lock = _id(SemanticsIds.fieldLock(field));
      expect(lockAt(tester, SemanticsIds.fieldLock(field)).closed, isFalse);

      await _press(tester, lock);
      final on = lockAt(tester, SemanticsIds.fieldLock(field));
      expect(
        (on.who, on.closed, on.filled),
        ('Locked by a person', true, true),
      );
      await _press(tester, lock);
      expect(lockAt(tester, SemanticsIds.fieldLock(field)).closed, isFalse);

      expect(
        [
          for (final call in repo.setEntityLocksCalls)
            (call.entityType, call.entityPid, call.fields.single, call.locked),
        ],
        [(entity.wire, pid, field, true), (entity.wire, pid, field, false)],
      );
      expect(repo.entityEdits, isEmpty);
    });
  }

  testWidgets('a lock put beside a typed sort name is for it, so its save '
      'passes, and the next edit does not', (tester) async {
    final repo = _repo();
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);
    await tester.enterText(_field('sort'), 'Trio, Bree');
    await tester.pump();
    await _press(tester, _id(SemanticsIds.fieldLock('sort')));
    await _press(tester, _id(SemanticsIds.metadataSave));
    expect(repo.entityEdits.single.force, isTrue);

    repo.entityEdits.clear();
    await tester.enterText(_field('sort'), 'Trio');
    await tester.pump();
    await _press(tester, _id(SemanticsIds.metadataSave));
    expect(repo.entityEdits.single.force, isFalse);
  });

  testWidgets('a sort name and a type that a lock alone holds are not said to '
      "be the files'", (tester) async {
    final repo = _repo()
      ..entityValuesByKey['release-group/$_group'] = {'type': 'album'};
    repo.entityCurationByKey['release-group/$_group'] = const [
      EntityCuratedField(
        field: 'sort',
        value: 'Night Drive',
        source: 'tag',
        locked: true,
        lockSource: 'user',
      ),
      EntityCuratedField(
        field: 'type',
        value: 'album',
        source: 'tag',
        locked: true,
        lockSource: 'user',
      ),
    ];
    await _pump(tester, repo, entity: EditableEntity.releaseGroup, pid: _group);
    expect(
      lockAt(tester, SemanticsIds.fieldLock('sort')).who,
      'Locked by a person',
    );
    expect(_chips(tester), isEmpty);
  });

  for (final width in [360.0, 1200.0]) {
    testWidgets("a group's type at $width says where it came from and who "
        'locked it, and a choice made stays through a lock', (tester) async {
      final repo = _repo()
        ..entityValuesByKey['release-group/$_group'] = {
          'mbid': _heldId,
          'type': 'ep',
        };
      repo.entityCurationByKey['release-group/$_group'] = const [
        EntityCuratedField(
          field: 'type',
          value: 'ep',
          source: 'enrichment',
          provider: 'musicbrainz',
          providerName: 'MusicBrainz',
          locked: true,
          lockSource: 'enrichment',
          lockProvider: 'musicbrainz',
          lockProviderName: 'MusicBrainz',
        ),
      ];
      await _pump(
        tester,
        repo,
        entity: EditableEntity.releaseGroup,
        pid: _group,
        locale: const Locale('es'),
        width: width,
      );
      expect(tester.takeException(), isNull);
      expect(_chips(tester), ['las etiquetas del archivo', 'MusicBrainz']);
      final lock = lockAt(tester, SemanticsIds.fieldLock('type'));
      expect(lock.who, 'Bloqueado por una coincidencia de MusicBrainz');
      expect((lock.closed, lock.filled), (true, false));

      await _press(tester, _field('type'));
      await tester.tap(find.text('Sencillo').last);
      await tester.pumpAndSettle();
      await _press(tester, _id(SemanticsIds.fieldLock('type')));
      expect(lockAt(tester, SemanticsIds.fieldLock('type')).closed, isFalse);
      expect(find.text('Sencillo'), findsOneWidget);
    });
  }

  testWidgets('a lock refused is kept as a problem of the artist and the '
      'field', (tester) async {
    final repo = _repo()
      ..metadataError = const WaxDeckApiException(
        code: 'catalog-maintenance',
        message: 'boom',
        statusCode: 503,
      );
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);
    final raised = _raised(tester);
    await _press(tester, _id(SemanticsIds.fieldLock('mbid')));

    final said = raised.single;
    expect(said.problem, isTrue);
    expect(
      shellMessageText(said),
      explainError(AppLocalizationsEn(), repo.metadataError!),
    );
    expect(said.subject, 'lock-mbid:$_artist');
  });

  testWidgets("an artist's kept picture says who keeps it", (tester) async {
    final repo = _repo()
      ..artRoles.add(
        const ArtRoleInfo(
          role: 'front',
          format: 'jpeg',
          width: 600,
          height: 600,
          source: 'user',
          locked: true,
          lockSource: 'user',
        ),
      )
      ..entityArtworkLocks[_pin] = true;
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);
    expect(find.text('Pinned by a person'), findsOneWidget);
  });

  testWidgets('a held id being edited keeps what is typed over a refetch', (
    tester,
  ) async {
    final repo = _repo()
      ..entityValuesByKey['release-group/$_group'] = {
        'mbid': _heldId,
        'type': 'ep',
      };
    await _pump(tester, repo, entity: EditableEntity.releaseGroup, pid: _group);
    await tester.enterText(_field('mbid'), 'half-typed');
    await tester.pump();

    repo.entityValuesByKey['release-group/$_group'] = {
      'mbid': 'c4d1a6e0-2f0b-4a53-9d8c-5d1f3e8a7b21',
      'type': 'single',
    };
    ProviderScope.containerOf(
      tester.element(find.byType(EntityEditorScreen)),
      listen: false,
    ).read(catalogFanOutProvider).sweep(CatalogRefresh.head);
    await tester.pumpAndSettle();

    expect(find.text('half-typed'), findsOneWidget);
    expect(find.text('Single'), findsOneWidget);
    await _save(tester);
    expect(repo.entityEdits.single.edits, {'mbid': 'half-typed'});
  });

  testWidgets('a field draws no help under it', (tester) async {
    final repo = _repo();
    repo.entityCurationByKey['artist/$_artist'] = const [
      EntityCuratedField(
        field: 'sort',
        value: 'Bree Trio, The',
        source: 'user',
        locked: false,
      ),
    ];
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);

    expect(find.textContaining('A-to-Z'), findsNothing);
    expect(find.textContaining('identifier this artist'), findsNothing);
    // Nor does the rename section's heading carry a kicker.
    expect(find.text('Name'), findsWidgets);
    expect(find.text('ON THE MEMBERS'), findsNothing);
  });

  testWidgets('the rename section says how far its write-back reaches', (
    tester,
  ) async {
    await _pump(tester, _repo(), entity: EditableEntity.artist, pid: _artist);

    // Two switches titled alike on one screen, each with its own scope.
    expect(find.text('Write tags to files'), findsNWidgets(2));
    expect(
      infoTipHolding('Also rewrites these tags inside each member\'s file'),
      findsOneWidget,
    );
  });

  testWidgets('an artist sort can fan out to the crediting files', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);

    // The label says "files"; the tip says whose.
    expect(
      infoTipHolding(
        "Writes the sort name to their songs, the ID wherever they're credited",
      ),
      findsOneWidget,
    );

    final writeBack = find.bySemanticsIdentifier(
      SemanticsIds.metadataWriteback,
    );
    await tester.ensureVisible(writeBack);
    await tester.pumpAndSettle();
    await tester.tap(writeBack);
    await tester.pump();
    await tester.enterText(_field('sort'), 'Bree Trio, The');
    await tester.pump();
    await _save(tester);

    expect(repo.entityEdits.single.writeBack, isTrue);
  });

  // The editor shows no list of the files a write-back missed, so the
  // message is all there is to say it.
  for (final merged in <bool>[false, true]) {
    testWidgets(
      'files a ${merged ? 'merging ' : ''}save could not write are said',
      (tester) async {
        final repo = _repo()
          ..entityEditResult = MetadataEditResult(
            applied: true,
            mergedInto: merged ? _survivor : null,
            writeBackFailures: const [
              WriteBackFailure(
                filePid: 'fl-1',
                path: 'a.flac',
                reason: 'denied',
              ),
            ],
          );
        await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);
        final raised = _raised(tester);
        final en = AppLocalizationsEn();

        await tester.enterText(_field('sort'), 'Bree Trio, The');
        await tester.pump();
        await _save(tester);

        expect(raised.map(shellMessageText), [
          if (merged) en.musicAlbumEditorSaved,
          en.metadataWriteBackWarning,
        ]);
      },
    );
  }

  testWidgets('a release-group id can reach the member files', (tester) async {
    final repo = _repo();
    await _pump(tester, repo, entity: EditableEntity.releaseGroup, pid: _group);

    expect(
      infoTipHolding('Also writes the ID into every file of its releases'),
      findsOneWidget,
    );

    final writeBack = find.bySemanticsIdentifier(
      SemanticsIds.metadataWriteback,
    );
    await tester.ensureVisible(writeBack);
    await tester.pumpAndSettle();
    await tester.tap(writeBack);
    await tester.pump();
    await tester.enterText(
      _field('mbid'),
      'c3d4e5f6-a7b8-4c9d-8e0f-1a2b3c4d5e6f',
    );
    await tester.pump();
    await _save(tester);

    final edit = repo.entityEdits.single;
    expect(edit.entityType, 'release-group');
    expect(edit.writeBack, isTrue);
  });

  testWidgets('the artist editor manages the entity artwork', (tester) async {
    final repo = _repo();
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);

    // The slot grid and the entity pin, exactly as the album pane
    // mounts them.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.artSlot('front')),
      findsOneWidget,
    );
    expect(find.bySemanticsIdentifier(SemanticsIds.artLock), findsOneWidget);
  });

  group('the artist picture', () {
    final en = AppLocalizationsEn();
    final es = AppLocalizationsEs();

    Future<List<ShellMessage>> open(
      WidgetTester tester,
      FakeRepository repo, {
      Locale locale = const Locale('en'),
      Size size = const Size(800, 2400),
    }) async {
      tester.view.physicalSize = size;
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await pumpApp(
        tester,
        const EntityEditorScreen(entity: EditableEntity.artist, pid: _artist),
        container: appContainer(
          repo: repo,
          extra: [filePickerProvider.overrideWithValue(_OneImage())],
        ),
        locale: locale,
      );
      return _raised(tester);
    }

    List<String> said(List<ShellMessage> raised) => [
      for (final message in raised) shellMessageText(message)!,
    ];

    testWidgets('is one round picture, in the picture\'s words, with none of '
        'the release slots', (tester) async {
      await open(tester, _pictured(front: _picture()));

      expect(_id(SemanticsIds.artSlot('front')), findsOneWidget);
      for (final role in ['back', 'disc', 'booklet', 'background']) {
        expect(_id(SemanticsIds.artSlot(role)), findsNothing, reason: role);
      }
      expect(find.text(en.artworkPictureTitle), findsOneWidget);
      expect(find.text(en.artworkTitle), findsNothing);
      expect(find.text(en.artSlotFront), findsNothing);
      expect(find.text('jpeg, 600 x 600'), findsOneWidget);
      expect(find.text(en.artSourceProvider('Deezer')), findsOneWidget);
      final art = tester.widget<ArtworkImage>(
        find.descendant(
          of: _id(SemanticsIds.artSlot('front')),
          matching: find.byType(ArtworkImage),
        ),
      );
      expect(art.shape, ArtworkShape.circle);
      expect(art.size, 160);
    });

    for (final (what, front, kept, buttons, label)
        in <(String, ArtRoleInfo?, bool, List<String>, String)>[
          (
            'held, automatic and not kept',
            _picture(),
            false,
            ['remove'],
            en.artworkPictureKeep,
          ),
          (
            'held and kept',
            _picture(),
            true,
            ['remove', 'automatic'],
            en.artworkPictureKeep,
          ),
          (
            'held and set by hand',
            _picture(source: 'user'),
            false,
            ['remove', 'automatic'],
            en.artworkPictureKeep,
          ),
          ('empty and kept', null, true, ['automatic'], en.artworkKeepEmpty),
          ('empty, not kept', null, false, ['look'], en.artworkKeepEmpty),
        ]) {
      testWidgets('$what offers ${buttons.join(', ')} beside Choose', (
        tester,
      ) async {
        await open(tester, _pictured(front: front, kept: kept));

        expect(_choose, findsOneWidget);
        expect(find.text(en.artworkPictureChoose), findsOneWidget);
        for (final (name, finder, text) in [
          ('remove', _remove, en.artworkPictureRemove),
          ('automatic', _automatic, en.artworkPictureAutomatic),
          ('look', _lookAgain, en.artworkLookAgain),
        ]) {
          final shown = buttons.contains(name) ? findsOneWidget : findsNothing;
          expect(finder, shown, reason: name);
          expect(find.text(text), shown, reason: name);
        }
        expect(_switchOf(tester), (label, kept, true));
        expect(
          find.text(en.artworkPictureNone),
          front == null ? findsOneWidget : findsNothing,
        );
      });
    }

    testWidgets('waits for the pin before it offers the switch or anything '
        'automatic', (tester) async {
      final repo = _PinReadWaits()
        ..entityCards[_artist] = _artistCard(_artist, _oldName)
        ..artRoles.add(_picture(source: 'user'));
      await open(tester, repo);

      expect(_choose, findsOneWidget);
      expect(_remove, findsOneWidget);
      expect(_automatic, findsNothing);
      expect(_lookAgain, findsNothing);
      expect(_switchOf(tester).$3, isFalse);

      repo.answer.complete();
      await tester.pumpAndSettle();
      expect(_automatic, findsOneWidget);
      expect(_switchOf(tester).$3, isTrue);
    });

    testWidgets('offers nothing to press until the picture is read, so Choose '
        'is drawn where it stays', (tester) async {
      final held = Completer<void>();
      final repo = _pictured(front: _picture())..artRolesGates[_artist] = held;
      await open(tester, repo);

      expect(_choose, findsNothing);
      expect(_remove, findsNothing);
      await tester.tap(find.text(en.artworkPictureChoose), warnIfMissed: false);
      await tester.pumpAndSettle();
      expect(repo.entityArtworkCalls, isEmpty);

      held.complete();
      await tester.pumpAndSettle();
      expect(find.text('jpeg, 600 x 600'), findsOneWidget);
      expect(_choose, findsOneWidget);
      expect(_remove, findsOneWidget);
    });

    testWidgets('a chosen picture goes to the artist and is said by name', (
      tester,
    ) async {
      final repo = _pictured();
      final raised = await open(tester, repo);

      await _press(tester, _choose);

      expect(repo.entityArtworkCalls.single.entityType, 'artist');
      expect(said(raised), [en.artworkPictureReplaced]);
    });

    testWidgets('the switch writes the pin and says nothing when it took', (
      tester,
    ) async {
      final repo = _pictured(front: _picture());
      final raised = await open(tester, repo);

      await _press(tester, _keep);

      expect(repo.entityArtworkLocks[_pin], isTrue);
      expect(_switchOf(tester), (en.artworkPictureKeep, true, true));
      expect(raised, isEmpty);

      const refusal = WaxDeckApiException(
        code: 'internal',
        message: 'boom',
        statusCode: 500,
      );
      repo.metadataError = refusal;
      await _press(tester, _keep);
      expect(said(raised), [explainError(en, refusal)]);
    });

    testWidgets('removing asks in the picture\'s words, and keeps the slot '
        'empty', (tester) async {
      final repo = _pictured(front: _picture())
        ..entityArtworkGate = Completer<void>();
      final raised = await open(tester, repo);

      await _press(tester, _remove);
      expect(find.text(en.artworkPictureRemoveTitle), findsOneWidget);
      expect(find.text(en.artworkPictureRemoveBody), findsOneWidget);
      await tester.enterText(
        _id(SemanticsIds.confirmField),
        en.artworkRemoveWord,
      );
      await tester.pumpAndSettle();
      await tester.tap(_id(SemanticsIds.confirmAccept));
      // Frames rather than settling: the button draws busy while it writes.
      await tester.pump(const Duration(milliseconds: 500));

      expect(tester.widget<WaxButton>(_buttonAt(_remove)).busy, isTrue);
      expect(tester.widget<WaxButton>(_buttonAt(_choose)).onPressed, isNull);

      repo.artSource = null;
      repo.entityArtworkGate!.complete();
      await tester.pumpAndSettle();

      expect(repo.clearEntityArtworkCalls.single.entityType, 'artist');
      expect(repo.entityArtworkLocks[_pin], isTrue);
      expect(said(raised), [en.artworkPictureRemoved]);
      expect(find.text(en.artworkPictureNone), findsOneWidget);
      expect(_switchOf(tester), (en.artworkKeepEmpty, true, true));
      expect(_remove, findsNothing);
      expect(_automatic, findsOneWidget);
    });

    testWidgets('a removal that is refused changes nothing', (tester) async {
      final repo = _pictured(front: _picture())
        ..entityArtworkGate = Completer<void>();
      final raised = await open(tester, repo);

      await _press(tester, _remove);
      await tester.enterText(
        _id(SemanticsIds.confirmField),
        en.artworkRemoveWord,
      );
      await tester.pumpAndSettle();
      await tester.tap(_id(SemanticsIds.confirmAccept));
      await tester.pump(const Duration(milliseconds: 500));
      const refusal = WaxDeckApiException(
        code: 'internal',
        message: 'boom',
        statusCode: 500,
      );
      repo.metadataError = refusal;
      repo.entityArtworkGate!.complete();
      await tester.pumpAndSettle();

      expect(said(raised), [explainError(en, refusal)]);
      expect(repo.entityArtworkLocks[_pin], isNot(isTrue));
      expect(_switchOf(tester), (en.artworkPictureKeep, false, true));
    });

    for (final (replace, kept) in [(true, true), (false, false)]) {
      testWidgets('${replace ? 'the automatic picture' : 'looking again'} '
          'asks ${replace ? 'to replace' : 'to fill'}, with no confirm, and '
          'reads the picture and the pin again', (tester) async {
        final repo = _pictured(kept: kept)
          ..artworkRefreshGate = Completer<void>();
        final raised = await open(tester, repo);
        final control = replace ? _automatic : _lookAgain;
        final read = repo.artRolesReads.length;

        await tester.tap(control);
        await tester.pump(const Duration(milliseconds: 100));
        expect(find.byType(Dialog), findsNothing);
        expect(tester.widget<WaxButton>(_buttonAt(control)).busy, isTrue);
        expect(tester.widget<WaxButton>(_buttonAt(_choose)).onPressed, isNull);
        expect(_switchOf(tester).$3, isFalse);

        repo.artSource = const ArtSource(
          source: 'enrichment',
          provider: 'deezer',
          providerName: 'Deezer',
        );
        repo.artworkRefreshGate!.complete();
        await tester.pumpAndSettle();

        expect(repo.refreshEntityArtworkCalls.single, (
          entityType: 'artist',
          entityPid: _artist,
          replace: replace,
          writeBack: false,
        ));
        expect(said(raised), [en.artworkPictureFound]);
        expect(repo.artRolesReads.length, greaterThan(read));
        expect(find.text('jpeg, 600 x 600'), findsOneWidget);
        expect(_switchOf(tester), (en.artworkPictureKeep, false, true));
      });
    }

    for (final (locale, l10n) in [
      (const Locale('en'), en as AppLocalizations),
      (const Locale('es'), es as AppLocalizations),
    ]) {
      for (final (what, front, kept, outcome, expected)
          in <(String, ArtRoleInfo?, bool, String, String)>[
            (
              'a look that finds one',
              null,
              false,
              'found',
              l10n.artworkPictureFound,
            ),
            (
              'a look that finds none',
              null,
              false,
              'none',
              l10n.artworkPictureNotFound,
            ),
            (
              'a source that does not answer',
              null,
              false,
              'unanswered',
              l10n.artworkPictureUnanswered,
            ),
            (
              'an outcome this build does not know',
              null,
              false,
              'later',
              l10n.artworkPictureNotFound,
            ),
            (
              'a replace that finds none keeps the picture',
              _picture(source: 'user'),
              true,
              'none',
              l10n.artworkPictureNotFoundKept,
            ),
            (
              'a replace a source did not answer',
              _picture(source: 'user'),
              true,
              'unanswered',
              l10n.artworkPictureUnanswered,
            ),
            (
              'a replace of nothing that finds none',
              null,
              true,
              'none',
              l10n.artworkPictureNotFound,
            ),
          ]) {
        testWidgets('${locale.languageCode}: $what is said', (tester) async {
          final repo = _pictured(front: front, kept: kept)
            ..artworkRefreshOutcome = outcome;
          final raised = await open(tester, repo, locale: locale);

          await _press(
            tester,
            front == null && !kept ? _lookAgain : _automatic,
          );

          expect(said(raised), [expected]);
        });
      }

      for (final (code, status, expected) in <(String, int, String)>[
        ('source-unavailable', 501, l10n.artworkPictureNoSource),
        ('field-locked', 409, l10n.errorFieldLocked),
        ('internal', 500, l10n.errorInternal),
      ]) {
        testWidgets('${locale.languageCode}: a refused look says why '
            '($code)', (tester) async {
          final repo = _pictured()
            ..artworkRefreshError = WaxDeckApiException(
              code: code,
              message: 'boom',
              statusCode: status,
            );
          final raised = await open(tester, repo, locale: locale);

          await _press(tester, _lookAgain);

          expect(said(raised), [expected]);
        });
      }
    }

    testWidgets('a look refused because the slot was pinned since shows the '
        'pin', (tester) async {
      final repo = _pictured()
        ..artworkRefreshError = const WaxDeckApiException(
          code: 'field-locked',
          message: 'boom',
          statusCode: 409,
        );
      await open(tester, repo);
      repo.entityArtworkLocks[_pin] = true;

      await _press(tester, _lookAgain);

      expect(_switchOf(tester), (en.artworkKeepEmpty, true, true));
      expect(_automatic, findsOneWidget);
    });

    testWidgets('takes a dropped image, the first of several', (tester) async {
      final repo = _pictured();
      final raised = await open(tester, repo);
      final area = tester.widget<AudioDropArea>(
        find.byWidgetPredicate(
          (w) =>
              w is AudioDropArea &&
              w.semanticsId == SemanticsIds.artSlotDrop('front'),
        ),
      );
      expect(area.enabled, isTrue);
      expect(area.hint, en.artworkDropHere);

      final file = (await _OneImage().pickFile(
        extensions: const {},
        label: '',
      ))!;
      await area.onDropped([file, file]);
      await tester.pumpAndSettle();

      expect(repo.entityArtworkCalls, hasLength(1));
      expect(said(raised), [
        en.artworkOneImageFront('cover.png'),
        en.artworkPictureReplaced,
      ]);
    });

    testWidgets('says it could not be read, and offers no removing', (
      tester,
    ) async {
      final repo = _pictured()
        ..artRolesErrors[_artist] = const WaxDeckApiException(
          code: 'forbidden',
          message: 'no',
          statusCode: 403,
        );
      await open(tester, repo);

      expect(find.text(en.artworkPictureUnreadable), findsOneWidget);
      expect(_choose, findsOneWidget);
      expect(_remove, findsNothing);
      expect(_automatic, findsNothing);
      expect(_lookAgain, findsNothing);
      expect(_switchOf(tester).$3, isFalse);
    });

    testWidgets('has its buttons beside it on a wide pane', (tester) async {
      await open(tester, _pictured(front: _picture(source: 'user')));

      final art = tester.getRect(
        find.descendant(
          of: _id(SemanticsIds.artSlot('front')),
          matching: find.byType(ArtworkImage),
        ),
      );
      expect(tester.getRect(_choose).left, greaterThan(art.right));
      expect(tester.getRect(_choose).top, lessThan(art.bottom));
    });

    for (final scale in [1.0, 2.0]) {
      testWidgets('fits a phone at ${scale}x text, buttons under it', (
        tester,
      ) async {
        tester.platformDispatcher.textScaleFactorTestValue = scale;
        addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
        await open(
          tester,
          _pictured(front: _picture(source: 'user')),
          size: const Size(390, 4000),
        );

        expect(tester.takeException(), isNull);
        final art = tester.getRect(
          find.descendant(
            of: _id(SemanticsIds.artSlot('front')),
            matching: find.byType(ArtworkImage),
          ),
        );
        expect(art.width, lessThan(160));
        for (final control in [_choose, _remove, _automatic]) {
          expect(tester.getRect(control).top, greaterThan(art.bottom));
          expect(tester.getRect(control).right, lessThanOrEqualTo(390));
        }
        await _press(tester, _remove);
        expect(tester.takeException(), isNull);
      });
    }
  });

  testWidgets('the editor is headed by the artist\'s own name, not a '
      'member\'s credit, which names two people', (tester) async {
    final repo = _repo()
      ..facetItems['artist ${_artist.substring(3)}'] = [
        testItem('tr-1', artist: 'The Bree Trio feat. Ada Vale'),
      ];
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);

    expect(
      tester.widget<WaxScaffold>(find.byType(WaxScaffold)).title,
      _oldName,
    );
    expect(find.textContaining('feat.'), findsNothing);
    // And the rename starts from that name.
    expect(
      tester
          .widget<EditableText>(
            find.descendant(
              of: _id(SemanticsIds.entityRenameField('name')),
              matching: find.byType(EditableText),
            ),
          )
          .controller
          .text,
      _oldName,
    );
  });

  testWidgets('the editor is headed Edit metadata while the card loads', (
    tester,
  ) async {
    final repo = _CardReadWaits()
      ..entityCards[_artist] = _artistCard(_artist, _oldName)
      ..facetItems['artist ${_artist.substring(3)}'] = [testItem('tr-1')];
    tester.view.physicalSize = const Size(800, 2400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await mountApp(
      tester,
      const EntityEditorScreen(entity: EditableEntity.artist, pid: _artist),
      container: appContainer(repo: repo),
    );
    for (var i = 0; i < 3; i++) {
      await tester.pump(const Duration(milliseconds: 50));
    }
    String title() =>
        tester.widget<WaxScaffold>(find.byType(WaxScaffold)).title;
    expect(title(), 'Edit metadata');

    repo.answer.complete();
    await tester.pumpAndSettle();
    expect(title(), _oldName);
  });

  for (final entity in EditableEntity.values) {
    testWidgets('${entity.name}: the names section is headed Details', (
      tester,
    ) async {
      await _pump(
        tester,
        _repo(),
        entity: entity,
        pid: entity == EditableEntity.artist ? _artist : _group,
      );

      expect(find.text('Details'), findsOneWidget);
      expect(find.text('Name and identifier'), findsNothing);
    });
  }

  testWidgets('the release-group editor writes its closed type choice', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo, entity: EditableEntity.releaseGroup, pid: _group);

    // No artwork manager: a release group draws its releases' art.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.artSlot('front')),
      findsNothing,
    );
    final choice = _field('type');
    await tester.ensureVisible(choice);
    await tester.pumpAndSettle();
    await tester.tap(choice);
    await tester.pumpAndSettle();
    await tester.tap(find.text('EP').last);
    await tester.pumpAndSettle();
    await _save(tester);

    final edit = repo.entityEdits.single;
    expect(edit.entityType, 'release-group');
    expect(edit.edits, {'type': 'ep'});
  });

  testWidgets('clearing an mbid that merges takes the screen to the '
      'survivor', (tester) async {
    final repo = _merging();
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);
    final raised = _raised(tester);
    await _clearMbid(tester);

    // The edited row is gone, so the editor moved onto the one that
    // absorbed it rather than sitting on a dead pid.
    expect(repo.entityEdits.single.edits, {'mbid': ''});
    expect(find.text(_survivor), findsNothing);
    expect(
      tester.widget<EntityEditorScreen>(find.byType(EntityEditorScreen)).pid,
      _survivor,
    );
    expect(raised.map(shellMessageText), ['Saved']);
    expect(raised.single.onAction, isNull);
    expect(
      raised.single.resolve(AppLocalizationsEs()),
      AppLocalizationsEs().musicAlbumEditorSaved,
      reason: 'worded in the locale that draws it',
    );
  });

  testWidgets('clearing an mbid that merges once a page was opened over the '
      'editor leaves that page up, offers the survivor in one message, and '
      "back returns to the survivor's editor, not the one merged away", (
    tester,
  ) async {
    final repo = _merging();
    final (router, _) = await _openInApp(tester, repo);
    repo.editEntityGate = Completer<void>();
    await _clearMbid(tester);
    final raised = _raised(tester);

    unawaited(router.push<void>(WaxRoute.settings));
    await tester.pumpAndSettle();
    repo.editEntityGate!.complete();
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

    // The editor under that page is the survivor's now.
    tester.element(find.byType(WaxScaffold).last).back();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.metadata(_survivor));
    EntityEditorScreen editor() => tester.widget<EntityEditorScreen>(
      find.byType(EntityEditorScreen, skipOffstage: false),
    );
    expect(editor().pid, _survivor);

    // Offered where the visitor was; here it is up already.
    offer.onAction!();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.metadata(_survivor));
    expect(editor().pid, _survivor, reason: 'no second copy over itself');

    tester.element(find.byType(EntityEditorScreen)).back();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.music);
    expect(find.byType(EntityEditorScreen, skipOffstage: false), findsNothing);
  });

  testWidgets('clearing an mbid that merges once back left the editor offers '
      'the survivor in one message, and the editor is not shown again', (
    tester,
  ) async {
    final repo = _merging();
    final (router, container) = await _openInApp(tester, repo);
    repo.editEntityGate = Completer<void>();
    await _clearMbid(tester);
    final raised = _raised(tester);

    tester.element(find.byType(EntityEditorScreen)).back();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.music);
    repo.editEntityGate!.complete();
    await tester.pump();

    expect(tester.takeException(), isNull);
    expect(repo.entityEdits.single.edits, {'mbid': ''});
    expect(raised, hasLength(1));
    final offer = raised.single;
    expect(shellMessageText(offer), AppLocalizationsEn().metadataMergedReady);
    expect(offer.actionLabelIn(AppLocalizationsEn()), 'Open');
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.music, reason: 'where the visitor went');
    expect(find.text(AppLocalizationsEn().metadataMergedReady), findsOneWidget);
    expect(find.byType(EntityEditorScreen, skipOffstage: false), findsNothing);
    expect(
      container.read(waxHistoryProvider)!.isBehind(WaxRoute.metadata(_artist)),
      isFalse,
    );

    offer.onAction!();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.metadata(_survivor));
    expect(
      tester.widget<EntityEditorScreen>(find.byType(EntityEditorScreen)).pid,
      _survivor,
    );
  });

  testWidgets('a rename that merges once back left the editor offers the '
      'survivor in one message', (tester) async {
    final repo = _repo()
      ..renameEntityResult = const EntityRenameResult(
        entityPid: _artist,
        outcome: EntityRenameOutcome.merged,
        members: 1,
        credits: 1,
        mergedInto: _survivor,
      );
    tester.view.physicalSize = const Size(800, 2400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(
      tester,
      const EntityEditorScreen(entity: EditableEntity.artist, pid: _artist),
      container: appContainer(repo: repo),
      pushed: true,
    );
    final router = GoRouter.of(tester.element(find.byType(EntityEditorScreen)));
    final gate = repo.renameEntityGate = Completer<void>();
    final field = find.bySemanticsIdentifier(
      SemanticsIds.entityRenameField('name'),
    );
    await tester.ensureVisible(field);
    await tester.pumpAndSettle();
    await tester.enterText(field, 'The Bree Quartet');
    await tester.pumpAndSettle();
    final apply = find.bySemanticsIdentifier(SemanticsIds.entityRenameApply);
    await tester.ensureVisible(apply);
    await tester.pumpAndSettle();
    await tester.tap(apply);
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.entityRenameConfirm),
    );
    await tester.pumpAndSettle();
    final raised = _raised(tester);

    router.pop();
    await tester.pumpAndSettle();
    final left = _top(router);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(_top(router), left, reason: 'where the visitor went');
    expect(find.byType(EntityEditorScreen, skipOffstage: false), findsNothing);
    final offer = raised.single;
    expect(shellMessageText(offer), AppLocalizationsEn().metadataMergedReady);
    expect(offer.actionLabelIn(AppLocalizationsEn()), 'Open');

    offer.onAction!();
    await tester.pumpAndSettle();
    expect(_top(router), WaxRoute.metadata(_survivor));
  });

  /// The artist's editor pushed over a blank page, its sort typed in and
  /// saved, the server holding the answer; the arrow then leaves it.
  Future<List<ShellMessage>> saveThenLeave(
    WidgetTester tester,
    FakeRepository repo,
  ) async {
    tester.view.physicalSize = const Size(800, 2400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(
      tester,
      const EntityEditorScreen(entity: EditableEntity.artist, pid: _artist),
      container: appContainer(repo: repo),
      pushed: true,
    );
    repo.editEntityGate = Completer<void>();
    await tester.enterText(_field('sort'), 'Bree Trio, The');
    await tester.pump();
    await _save(tester);
    final raised = _raised(tester);
    tester.element(find.byType(EntityEditorScreen)).back();
    await tester.pumpAndSettle();
    expect(find.byType(EntityEditorScreen), findsNothing);
    return raised;
  }

  testWidgets('a save that lands once back left the editor says so where '
      'the visitor is', (tester) async {
    final repo = _repo();
    final raised = await saveThenLeave(tester, repo);

    repo.editEntityGate!.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.entityEdits.single.edits, {'sort': 'Bree Trio, The'});
    expect(raised.map(shellMessageText), ['Saved']);
  });

  testWidgets('a save refused once back left the editor says so where the '
      'visitor is', (tester) async {
    final repo = _repo();
    final raised = await saveThenLeave(tester, repo);

    const refusal = WaxDeckApiException(
      code: 'bad-request',
      message: 'sort is too long',
      statusCode: 400,
    );
    repo.metadataError = refusal;
    repo.editEntityGate!.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(raised.map(shellMessageText), [
      explainRefusal(AppLocalizationsEn(), refusal),
    ]);
  });

  testWidgets('the artist rename moves every crediting track', (tester) async {
    final repo = _repo();
    repo.facetItems['artist ${_artist.substring(3)}'] = <ItemSummary>[
      testItem('tr-1', artist: '$_oldName feat. Ada Vale'),
    ];
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);

    // The box starts from the artist's own name, never the member's
    // credit: that string is the whole ARTIST tag, which on a
    // collaboration names people this entity is not, and the rename
    // applies with force.
    final field = find.bySemanticsIdentifier(
      SemanticsIds.entityRenameField('name'),
    );
    await tester.ensureVisible(field);
    await tester.pumpAndSettle();
    expect(
      tester
          .widget<EditableText>(
            find.descendant(of: field, matching: find.byType(EditableText)),
          )
          .controller
          .text,
      _oldName,
    );
    await tester.enterText(field, 'The Bree Quartet');
    await tester.pumpAndSettle();

    final apply = find.bySemanticsIdentifier(SemanticsIds.entityRenameApply);
    await tester.ensureVisible(apply);
    await tester.pumpAndSettle();
    await tester.tap(apply);
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.entityRenameConfirm),
    );
    await tester.pumpAndSettle();

    // Force, because the rename locks what it writes: a second one
    // would otherwise refuse on the first one's locks.
    final call = repo.renameEntityCalls.single;
    expect(call.entityType, 'artist');
    expect(call.entityPid, _artist);
    expect(call.fields, {'name': 'The Bree Quartet'});
    expect(call.force, isTrue);
    // The entity edit endpoint is untouched: the two forms write
    // through different verbs.
    expect(repo.entityEdits, isEmpty);
  });

  /// Opens [entity]'s editor and hears what it says.
  Future<List<ShellMessage>> openRename(
    WidgetTester tester,
    FakeRepository repo,
    EditableEntity entity,
    String pid,
  ) async {
    final raised = <ShellMessage>[];
    await _pump(tester, repo, entity: entity, pid: pid);
    ProviderScope.containerOf(tester.element(find.byType(EntityEditorScreen)))
        .listen(shellMessagesProvider, (_, next) {
          if (next != null) raised.add(next);
        });
    return raised;
  }

  Future<void> tapInView(WidgetTester tester, Finder control) async {
    await tester.ensureVisible(control);
    await tester.pumpAndSettle();
    await tester.tap(control);
    await tester.pumpAndSettle();
  }

  // A narrator's or an author's credits are not member tracks.
  testWidgets('a renamed narrator is not told of tracks', (tester) async {
    final repo = _repo()
      ..entityCards[_artist] = _artistCard(_artist, _oldName)
      ..renameEntityResult = const EntityRenameResult(
        entityPid: _artist,
        outcome: EntityRenameOutcome.renamed,
        members: 0,
        credits: 3,
      );
    final raised = await openRename(
      tester,
      repo,
      EditableEntity.artist,
      _artist,
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.entityRenameField('name')),
      _newName,
    );
    await tester.pumpAndSettle();
    await tapInView(tester, _renameApply);
    await tapInView(tester, _renameConfirm);

    expect(raised.map(shellMessageText), ['Name saved']);
  });

  // Sent as they stand they would respell the credits an artist shares, and
  // replace the titles a release group's releases have of their own.
  for (final (entity, pid, field) in const [
    (EditableEntity.artist, _artist, 'name'),
    (EditableEntity.releaseGroup, _group, 'album'),
  ]) {
    testWidgets('the ${entity.wire}\'s names are sent only once changed', (
      tester,
    ) async {
      final repo = _repo()
        ..entityCards[_artist] = _artistCard(_artist, _oldName);
      await openRename(tester, repo, entity, pid);
      WaxButton button() => tester.widget<WaxButton>(_buttonAt(_renameApply));

      await tapInView(tester, _renameWriteBack);
      expect(button().onPressed, isNull);

      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.entityRenameField(field)),
        _newName,
      );
      await tester.pumpAndSettle();
      expect(button().onPressed, isNotNull);
    });
  }

  testWidgets('a name being typed stays when the card fails to be read again', (
    tester,
  ) async {
    final repo = _CardReadTurns()
      ..entityCards[_artist] = _artistCard(_artist, _oldName);
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);
    final name = find.bySemanticsIdentifier(
      SemanticsIds.entityRenameField('name'),
    );
    await tester.ensureVisible(name);
    await tester.enterText(name, _newName);
    await tester.pump();

    repo.failing = true;
    ProviderScope.containerOf(tester.element(find.byType(EntityEditorScreen)))
        .invalidate(entityCardProvider(_artist));
    await tester.pumpAndSettle();

    expect(name, findsOneWidget);
    expect(find.text(_newName), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.entityRenameApply),
      findsOneWidget,
    );
  });

  testWidgets('an artist renamed from their page is under the new name on '
      'the page, on its rows and in the index behind it', (tester) async {
    final repo = _indexed();
    final router = await _openFromIndex(tester, repo);
    expect(_top(router), WaxRoute.metadata(_artist));

    await _rename(
      tester,
      repo,
      after: () {
        repo.facets['artist'] = [_artistBucket(_artist, _newName)];
        repo.facetItems['artist ${_artist.substring(3)}'] = [
          testItem('tr-1', artist: _newName),
        ];
        repo.entityCards[_artist] = _artistCard(_artist, _newName);
      },
    );
    expect(tester.takeException(), isNull);
    expect(_top(router), WaxRoute.metadata(_artist));

    await _back(tester);
    expect(_top(router), WaxRoute.musicBucket(MusicDimension.artists, _artist));
    final page = find.byType(ArtistScreen);
    expect(
      find.descendant(of: page, matching: find.text(_newName)),
      findsWidgets,
    );
    expect(find.text(_oldName), findsNothing);
    expect(_credits(tester, _artist), [_newName]);

    await _back(tester);
    expect(_top(router), WaxRoute.musicIndex(MusicDimension.artists));
    expect(find.byType(MusicIndexScreen), findsOneWidget);
    expect(find.text(_newName), findsOneWidget);
    expect(find.text(_oldName), findsNothing);
  });

  testWidgets('an artist cover set in the editor is asked for under its new '
      'version by the index row behind it', (tester) async {
    final repo = _indexed();
    final art = repo.artUrlFor(_artist);
    FacetBucket covered(String version) => FacetBucket(
      key: _artist.substring(3),
      label: _oldName,
      count: 1,
      entityPid: _artist,
      artUrl: '$art?v=$version',
    );
    repo.facets['artist'] = [covered('1')];
    final store = NetworkArtworkStore(baseUrl: '');
    addTearDown(store.dispose);

    /// What the index row asks the network for.
    String rowAsks() {
      final image = tester.widget<Image>(
        find.descendant(
          of: find.byType(MusicIndexScreen, skipOffstage: false),
          matching: find.byType(Image, skipOffstage: false),
          skipOffstage: false,
        ),
      );
      return ((image.image as ResizeImage).imageProvider as NetworkImage).url;
    }

    final router = await _openFromIndex(
      tester,
      repo,
      artwork: store,
      picker: _OneImage(),
    );
    expect(rowAsks(), '$art?v=1&size=64');

    final set = find.bySemanticsIdentifier(SemanticsIds.artSlotSet('front'));
    await tester.ensureVisible(set);
    await tester.pumpAndSettle();
    repo.entityArtworkGate = Completer<void>();
    await tester.tap(set);
    await tester.pump();
    // The server mints the new cover's version into what it lists.
    repo.facets['artist'] = [covered('2')];
    repo.entityArtworkGate!.complete();
    await tester.pumpAndSettle();
    expect(repo.entityArtworkCalls.single.entityPid, _artist);

    await _back(tester);
    await _back(tester);
    expect(_top(router), WaxRoute.musicIndex(MusicDimension.artists));
    expect(rowAsks(), '$art?v=2&size=64');
  });

  testWidgets('an artist a rename merged away leaves the visitor on the '
      'survivor: its editor, then its page under its own name, then the '
      'index', (tester) async {
    final repo = _indexed()
      ..renameEntityResult = const EntityRenameResult(
        entityPid: _artist,
        outcome: EntityRenameOutcome.merged,
        members: 1,
        credits: 1,
        mergedInto: _survivor,
      );
    final router = await _openFromIndex(tester, repo);

    await _rename(
      tester,
      repo,
      after: () {
        repo.facets['artist'] = [_artistBucket(_survivor, _newName)];
        repo.facetItems
          ..remove('artist ${_artist.substring(3)}')
          ..['artist ${_survivor.substring(3)}'] = [
            testItem('tr-1', artist: _newName),
          ];
        repo.entityCards
          ..remove(_artist)
          ..[_survivor] = _artistCard(_survivor, _newName);
        repo.departedEntityPids.add(_artist);
      },
    );
    expect(tester.takeException(), isNull);
    expect(_top(router), WaxRoute.metadata(_survivor));
    expect(
      tester.widget<EntityEditorScreen>(find.byType(EntityEditorScreen)).pid,
      _survivor,
    );

    await _back(tester);
    expect(
      _top(router),
      WaxRoute.musicBucket(MusicDimension.artists, _survivor),
    );
    final page = find.byType(ArtistScreen);
    expect(tester.widget<ArtistScreen>(page).pid, _survivor);
    expect(
      find.descendant(of: page, matching: find.text(_newName)),
      findsWidgets,
    );
    expect(find.text(_oldName), findsNothing);
    expect(_credits(tester, _survivor), [_newName]);

    await _back(tester);
    expect(_top(router), WaxRoute.musicIndex(MusicDimension.artists));
    expect(find.byType(MusicIndexScreen), findsOneWidget);
    expect(find.text(_newName), findsOneWidget);
    expect(find.text(_oldName), findsNothing);
  });

  testWidgets('the release-group rename takes both keying fields', (
    tester,
  ) async {
    final repo = _repo();
    repo.facetItems['release-group ${_group.substring(3)}'] = <ItemSummary>[
      testItem('tr-1'),
    ];
    repo.itemFieldsByPid['tr-1'] = {
      'album': 'Long Exposure',
      'album_artist': 'The Bree Trio',
    };
    await _pump(tester, repo, entity: EditableEntity.releaseGroup, pid: _group);

    final album = find.bySemanticsIdentifier(
      SemanticsIds.entityRenameField('album'),
    );
    await tester.ensureVisible(album);
    await tester.pumpAndSettle();
    await tester.enterText(album, 'Short Exposure');
    await tester.pumpAndSettle();

    final apply = find.bySemanticsIdentifier(SemanticsIds.entityRenameApply);
    await tester.ensureVisible(apply);
    await tester.pumpAndSettle();
    await tester.tap(apply);
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.entityRenameConfirm),
    );
    await tester.pumpAndSettle();

    // Only what changed: album_artist was left alone, so it stays out
    // of the write.
    expect(repo.renameEntityCalls.single.fields, {'album': 'Short Exposure'});
  });

  testWidgets('waits for the session before it refuses anyone', (tester) async {
    final repo = _repo()..getSessionGate = Completer<void>();
    tester.view.physicalSize = const Size(800, 2400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await mountApp(
      tester,
      const EntityEditorScreen(entity: EditableEntity.artist, pid: _artist),
      container: appContainer(repo: repo),
    );
    await tester.pump();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.metadataForbidden),
      findsNothing,
    );
    expect(find.byType(SkeletonShapes), findsOneWidget);

    repo.getSessionGate!.complete();
    await tester.pumpAndSettle();
    expect(find.bySemanticsIdentifier(SemanticsIds.entityEditor), findsOne);
  });

  testWidgets('a member gets the refusal, not a form', (tester) async {
    final repo = _repo(admin: false);
    await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);

    expect(
      find.bySemanticsIdentifier(SemanticsIds.metadataForbidden),
      findsOneWidget,
    );
    expect(find.bySemanticsIdentifier(SemanticsIds.entityEditor), findsNothing);
    // Who may edit an artist, said as the title; not the track editor's
    // account of who may edit a track.
    expect(find.text('Only administrators can edit an artist'), findsOneWidget);
    expect(find.textContaining('Editing a track'), findsNothing);
  });

  group('an entity that is gone', () {
    // No member lists under it and its card answers nothing: deleted, or
    // merged away, elsewhere.
    for (final (entity, pid) in <(EditableEntity, String)>[
      (EditableEntity.artist, _artist),
      (EditableEntity.releaseGroup, _group),
    ]) {
      testWidgets('${entity.name}: with no member and a card that resolves '
          'nothing the editor says it is not here, and draws no form', (
        tester,
      ) async {
        final repo = _bare();
        await _pump(tester, repo, entity: entity, pid: pid);

        expect(repo.resolvedEntityPids, contains(equals(<String>[pid])));
        expect(find.text('Could not load the metadata'), findsOneWidget);
        expect(find.text(_notHere), findsOneWidget);
        expect(find.text('Try again'), findsNothing);
        expect(_field('sort'), findsNothing);
        expect(
          find.bySemanticsIdentifier(SemanticsIds.metadataSave),
          findsNothing,
        );
      });
    }

    testWidgets('with no member, the editor waits for the card: neither a '
        'form nor gone, then the form once the card answers', (tester) async {
      final repo = _CardReadWaits()
        ..entityCards[_artist] = _artistCard(_artist, _oldName);
      tester.view.physicalSize = const Size(800, 2400);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await mountApp(
        tester,
        const EntityEditorScreen(entity: EditableEntity.artist, pid: _artist),
        container: appContainer(repo: repo),
      );
      for (var i = 0; i < 3; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }

      expect(find.text(_notHere), findsNothing);
      expect(_field('sort'), findsNothing);
      expect(find.byType(SkeletonShapes), findsOneWidget);

      repo.answer.complete();
      await tester.pumpAndSettle();
      expect(find.text(_notHere), findsNothing);
      expect(_field('sort'), findsOneWidget);
    });

    testWidgets('with no member, a card read that fails leaves the form: a '
        'failed read says nothing of whether it is there', (tester) async {
      await _pump(
        tester,
        _CardReadFails(),
        entity: EditableEntity.artist,
        pid: _artist,
      );

      expect(tester.takeException(), isNull);
      expect(find.text(_notHere), findsNothing);
      expect(_field('sort'), findsOneWidget);
    });

    testWidgets('a member lists under it though no card answers: the form, '
        'under no name of the member\'s', (tester) async {
      final repo = _bare()
        ..facetItems['artist ${_artist.substring(3)}'] = [testItem('tr-1')];
      await _pump(tester, repo, entity: EditableEntity.artist, pid: _artist);

      expect(find.text(_notHere), findsNothing);
      expect(_field('sort'), findsOneWidget);
      expect(find.text('The Bree Trio'), findsNothing);
    });
  });

  for (final merged in [false, true]) {
    testWidgets('an artist ${merged ? 'a rename merged away' : 'renamed'} is '
        'read again by the index under its editor', (tester) async {
      final repo = _repo();
      if (merged) {
        repo.renameEntityResult = const EntityRenameResult(
          entityPid: _artist,
          outcome: EntityRenameOutcome.merged,
          members: 1,
          credits: 1,
          mergedInto: _survivor,
        );
      }
      tester.view.physicalSize = const Size(800, 2400);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final container = await pumpApp(
        tester,
        const EntityEditorScreen(entity: EditableEntity.artist, pid: _artist),
        container: appContainer(repo: repo),
        pushed: true,
      );
      // The artists index, as the page under the editor holds it.
      final index = container.listen(
        musicIndexProvider((
          dimension: MusicDimension.artists,
          sort: FacetSort.label,
          domain: BrowseDomain.music,
        )),
        (_, _) {},
      );
      addTearDown(index.close);
      await tester.pumpAndSettle();
      int indexReads() =>
          repo.facetReads.where((read) => read.dimension == 'artist').length;
      final before = indexReads();

      final field = find.bySemanticsIdentifier(
        SemanticsIds.entityRenameField('name'),
      );
      await tester.ensureVisible(field);
      await tester.pumpAndSettle();
      await tester.enterText(field, 'The Bree Quartet');
      await tester.pumpAndSettle();
      final apply = find.bySemanticsIdentifier(SemanticsIds.entityRenameApply);
      await tester.ensureVisible(apply);
      await tester.pumpAndSettle();
      await tester.tap(apply);
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.entityRenameConfirm),
      );
      await tester.pumpAndSettle();

      expect(repo.renameEntityCalls, hasLength(1));
      expect(indexReads(), before + 1);
    });
  }

  group('files still naming a cleared MusicBrainz ID', () {
    const oldId = 'b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d';

    /// A release group holding [oldId], whose edit answers [result].
    FakeRepository grouped([MetadataEditResult? result]) {
      final repo = _repo()..entityEditResult = result;
      repo.entityCurationByKey['release-group/$_group'] = const [
        EntityCuratedField(
          field: 'mbid',
          value: oldId,
          source: 'user',
          locked: false,
        ),
      ];
      return repo;
    }

    Future<void> flip(WidgetTester tester, String id) async {
      final control = find.bySemanticsIdentifier(id);
      await tester.ensureVisible(control);
      await tester.pumpAndSettle();
      await tester.tap(control);
      await tester.pump();
    }

    const twoOwed = MetadataEditResult(applied: true, stripsOwed: 2);

    testWidgets('a clear that left write-back off counts them and offers to '
        'write, repeating only the clear with the first lock', (tester) async {
      final repo = grouped(twoOwed);
      await _pump(
        tester,
        repo,
        entity: EditableEntity.releaseGroup,
        pid: _group,
      );
      final raised = _raised(tester);
      await flip(tester, SemanticsIds.metadataLock);
      await _clearMbid(tester);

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
      final first = repo.entityEdits.first;
      expect(first.edits, {'mbid': ''});
      expect(first.writeBack, isFalse);
      expect(first.lock, isFalse);
      final repeat = repo.entityEdits.last;
      expect(repeat.entityType, 'release-group');
      expect(repeat.entityPid, _group);
      expect(repeat.edits, {'mbid': ''});
      expect(repeat.writeBack, isTrue);
      expect(repeat.force, isTrue);
      expect(repeat.lock, isFalse);
      expect(raised.map(shellMessageText).last, 'Saved');
    });

    testWidgets('a first save with the lock on repeats with the lock on, and '
        'the repeat sweeps the catalog reads', (tester) async {
      final repo = grouped(twoOwed);
      await _pump(
        tester,
        repo,
        entity: EditableEntity.releaseGroup,
        pid: _group,
      );
      final raised = _raised(tester);
      await _clearMbid(tester);
      final key = 'release-group/$_group';
      final before = repo.entityCurationReads[key];
      repo.entityEditResult = const MetadataEditResult(applied: true);

      raised.single.onAction!();
      await tester.pumpAndSettle();

      expect(repo.entityEdits.first.lock, isTrue);
      expect(repo.entityEdits.last.lock, isTrue);
      expect(repo.entityCurationReads[key], greaterThan(before!));
    });

    testWidgets('the write still reaches the server once the editor was '
        'left', (tester) async {
      final repo = grouped(twoOwed);
      final (router, _) = await _openInApp(tester, repo, pid: _group);
      final raised = _raised(tester);
      await _clearMbid(tester);
      final offer = raised.single;

      router.go(WaxRoute.music);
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
      final repo = grouped(twoOwed);
      final (router, _) = await _openInApp(tester, repo, pid: _group);
      final raised = _raised(tester);
      await _clearMbid(tester);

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

    // The write repeats a fixed request, nothing the person typed, so a
    // failure reads in the client's own words, in the locale it draws in.
    for (final (locale, l10n) in [
      (const Locale('en'), AppLocalizationsEn()),
      (const Locale('es'), AppLocalizationsEs()),
    ]) {
      testWidgets('a refused write says why in ${locale.languageCode}', (
        tester,
      ) async {
        final repo = grouped(twoOwed);
        await _pump(
          tester,
          repo,
          entity: EditableEntity.releaseGroup,
          pid: _group,
          locale: locale,
        );
        final raised = _raised(tester);
        await _clearMbid(tester);
        const refusal = WaxDeckApiException(
          code: 'conflict',
          message: 'the release group changed while the write waited',
          statusCode: 409,
        );
        repo.metadataError = refusal;

        raised.single.onAction!();
        await tester.pumpAndSettle();

        expect(shellMessageText(raised.last), l10n.errorConflict);
        expect(shellMessageText(raised.last), explainError(l10n, refusal));
      });
    }

    testWidgets('a clear that wrote back and was refused by files points at '
        'Health, not at another write', (tester) async {
      final repo = grouped(twoOwed);
      await _pump(
        tester,
        repo,
        entity: EditableEntity.releaseGroup,
        pid: _group,
      );
      final raised = _raised(tester);
      await flip(tester, SemanticsIds.metadataWriteback);
      await _clearMbid(tester);

      final health = raised.single;
      expect(shellMessageText(health), contains('Library health lists them'));
      expect(health.actionLabel, 'Open');
      expect(health.actionSemanticsId, SemanticsIds.entityStripsOpen);
      expect(repo.entityEdits, hasLength(1));
    });

    testWidgets('a read-only server points at Health in place of the write', (
      tester,
    ) async {
      final repo = grouped(twoOwed)
        ..sessionState = const SessionState(
          authenticated: true,
          user: WaxDeckUser(
            id: 'us-1',
            username: 'admin',
            roles: <String>['admin'],
          ),
          serverReadOnly: true,
        );
      await _pump(
        tester,
        repo,
        entity: EditableEntity.releaseGroup,
        pid: _group,
      );
      final raised = _raised(tester);
      await flip(tester, SemanticsIds.metadataLock);
      await _clearMbid(tester);

      final health = raised.single;
      expect(shellMessageText(health), contains('Library health lists them'));
      expect(health.actionLabel, 'Open');
      expect(health.actionSemanticsId, SemanticsIds.entityStripsOpen);
      expect(repo.entityEdits, hasLength(1));
    });

    testWidgets('albums that left the group point at Health', (tester) async {
      final repo = grouped(
        const MetadataEditResult(
          applied: true,
          stripsOwed: 1,
          movedAlbums: ['al-01HZX5N8QW3F4V9T2B7KDMOVED'],
        ),
      );
      await _pump(
        tester,
        repo,
        entity: EditableEntity.releaseGroup,
        pid: _group,
      );
      final raised = _raised(tester);
      await _clearMbid(tester);

      expect(
        shellMessageText(raised.single),
        '1 file still names the old MusicBrainz ID. Library health lists it '
        'under "File tags out of sync with the catalog"',
      );
      expect(raised.single.actionSemanticsId, SemanticsIds.entityStripsOpen);
    });

    testWidgets('a merge says so, then points at Health', (tester) async {
      const survivor = 'rg-01HZX5N8QW3F4V9T2B7KDSURVV';
      final repo = grouped(
        const MetadataEditResult(
          applied: true,
          mergedInto: survivor,
          stripsOwed: 3,
        ),
      );
      repo.entityCards[survivor] = const EntityCard(
        pid: survivor,
        kind: EntityCardKind.releaseGroup,
        title: 'Long Exposure',
      );
      await _pump(
        tester,
        repo,
        entity: EditableEntity.releaseGroup,
        pid: _group,
      );
      final raised = _raised(tester);
      await _clearMbid(tester);

      expect(raised.map(shellMessageText), [
        'Saved',
        '3 files still name the old MusicBrainz ID. Library health lists '
            'them under "File tags out of sync with the catalog"',
      ]);
      expect(raised.last.actionSemanticsId, SemanticsIds.entityStripsOpen);
    });

    for (final owed in [null, twoOwed]) {
      testWidgets(
        'a clear left before it answered, '
        '${owed == null ? 'with nothing owed, is no news' : 'with files owed, leads to Health'}',
        (tester) async {
          final repo = grouped(owed);
          await _pump(
            tester,
            repo,
            entity: EditableEntity.releaseGroup,
            pid: _group,
          );
          final raised = _raised(tester);
          final container = ProviderScope.containerOf(
            tester.element(find.byType(Navigator).first),
            listen: false,
          );
          await container.read(authControllerProvider.future);
          await tester.enterText(_field('mbid'), '');
          await tester.pump();
          final save = find.bySemanticsIdentifier(SemanticsIds.metadataSave);
          await tester.ensureVisible(save);
          await tester.pumpAndSettle();
          final gate = repo.editEntityGate = Completer<void>();
          await tester.tap(save);
          await tester.pump();
          routerOf(tester).go(WaxRoute.notifications);
          await tester.pump(const Duration(seconds: 1));
          gate.complete();
          await tester.pumpAndSettle();

          expect(raised, hasLength(1));
          if (owed == null) {
            expect(shellMessageText(raised.single), 'Saved');
          } else {
            expect(
              raised.single.actionLabelIn(AppLocalizationsEn()),
              'Write to files',
            );
          }
          expect(
            container
                .read(notificationsViewProvider)
                .rows
                .map((row) => row.location),
            [if (owed != null) WaxRoute.healthRule('write-unsynced')],
          );
        },
      );
    }

    testWidgets('the write offered, left before it answered, is no news', (
      tester,
    ) async {
      final repo = grouped(twoOwed);
      await _pump(
        tester,
        repo,
        entity: EditableEntity.releaseGroup,
        pid: _group,
      );
      final raised = _raised(tester);
      final container = ProviderScope.containerOf(
        tester.element(find.byType(Navigator).first),
        listen: false,
      );
      await container.read(authControllerProvider.future);
      await _clearMbid(tester);
      repo.entityEditResult = const MetadataEditResult(applied: true);
      final gate = repo.editEntityGate = Completer<void>();
      raised.single.onAction!();
      await tester.pump();
      routerOf(tester).go(WaxRoute.notifications);
      await tester.pump(const Duration(seconds: 1));
      gate.complete();
      await tester.pumpAndSettle();

      expect(raised.map(shellMessageText).last, 'Saved');
      expect(reportedOnBell(container), isEmpty);
    });

    testWidgets('a clear that left nothing owed just says Saved', (
      tester,
    ) async {
      final repo = grouped();
      await _pump(
        tester,
        repo,
        entity: EditableEntity.releaseGroup,
        pid: _group,
      );
      final raised = _raised(tester);
      await _clearMbid(tester);

      expect(raised.map(shellMessageText), ['Saved']);
      expect(raised.single.onAction, isNull);
    });
  });

  // A save can dissolve a release group whether or not it merged the
  // artist: the group's page goes the way a merged record's does.
  for (final merged in [true, false]) {
    testWidgets('clearing an mbid that ${merged ? 'merges' : 'keeps'} the '
        'artist and folds a release group: back from the editor reaches the '
        'group it became', (tester) async {
      const goneGroup = 'rg-01HZX5N8QW3F4V9T2B7KDGONEG';
      const keptGroup = 'rg-01HZX5N8QW3F4V9T2B7KDKEPTG';
      final gonePage = WaxRoute.musicBucket(
        MusicDimension.releaseGroups,
        goneGroup,
      );
      final keptPage = WaxRoute.musicBucket(
        MusicDimension.releaseGroups,
        keptGroup,
      );
      final repo = _merging()
        ..entityEditResult = MetadataEditResult(
          applied: true,
          mergedInto: merged ? _survivor : null,
          folded: const [FoldedEntity(pid: goneGroup, into: keptGroup)],
        );
      for (final group in [goneGroup, keptGroup]) {
        repo.facetItems['release-group ${group.substring(3)}'] = [
          testItem('tr-1'),
        ];
      }
      final (router, _) = await _openInApp(tester, repo, from: gonePage);

      await _clearMbid(tester);

      expect(tester.takeException(), isNull);
      expect(_top(router), WaxRoute.metadata(merged ? _survivor : _artist));
      tester.element(find.byType(EntityEditorScreen)).back();
      await tester.pumpAndSettle();
      expect(_top(router), keptPage);
      expect(
        find.byWidgetPredicate(
          (widget) =>
              widget is MusicListingScreen && widget.segment == goneGroup,
          skipOffstage: false,
        ),
        findsNothing,
      );
    });
  }
}
