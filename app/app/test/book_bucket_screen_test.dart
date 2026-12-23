import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/books/book_bucket_screen.dart';
import 'package:waxdeck/src/books/book_dimension.dart';
import 'package:waxdeck/src/books/book_screen.dart';
import 'package:waxdeck/src/metadata/entity_editor_screen.dart';
import 'package:waxdeck/src/music/index_screen.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/shell/navigation_history.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';

const _dune = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK01';
const _messiah = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK02';

ItemSummary _book(String pid, String title) => ItemSummary(
  pid: pid,
  mediaType: MediaType.audiobook,
  title: title,
  artist: 'F. Herbert',
  durationMs: 3600000,
);

Future<void> _pump(
  WidgetTester tester,
  FakeRepository repository,
  BookBucketScreen screen,
) async {
  tester.view.physicalSize = const Size(900, 1200);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await pumpApp(tester, screen, container: appContainer(repo: repository));
}

/// A library whose card read fails, and counts how often it was asked.
class _CardReadFails extends FakeRepository {
  var asked = 0;

  @override
  Future<EntityResolution> resolveEntities(List<String> pids) async {
    asked++;
    throw const WaxDeckApiException(
      code: 'internal',
      message: 'boom',
      statusCode: 500,
    );
  }
}

/// A library whose card read does not answer until [answer] completes.
class _CardReadWaits extends FakeRepository {
  final answer = Completer<void>();

  @override
  Future<EntityResolution> resolveEntities(List<String> pids) async {
    await answer.future;
    return super.resolveEntities(pids);
  }
}

const _notHere = 'That is not here any more.';

List<String> _covers(WidgetTester tester) => <String>[
  for (final card in tester.widgetList<MediaCard>(find.byType(MediaCard)))
    card.data.title,
];

const _person = 'ar-01JZXG5N8QW3F4V9T2B7KDPERS1';
const _survivor = 'ar-01JZXG5N8QW3F4V9T2B7KDPERS2';
const _oldName = 'Frank Herbert';
const _newName = 'Franklin Herbert';

SessionState _session({required bool admin}) => SessionState(
  authenticated: true,
  user: WaxDeckUser(
    id: 'us-1',
    username: admin ? 'admin' : 'listener',
    roles: <String>[admin ? 'admin' : 'member'],
  ),
);

EntityCard _card(String pid, String title) =>
    EntityCard(pid: pid, kind: EntityCardKind.artist, title: title);

/// A library with one person, [_person], behind one book of [dimension].
FakeRepository _people(BookDimension dimension, {bool admin = true}) =>
    FakeRepository(sessionState: _session(admin: admin))
      ..facetItems['${dimension.wireName} ${_person.substring(3)}'] =
          <ItemSummary>[_book(_dune, 'Dune')]
      ..entityCards[_person] = _card(_person, _oldName);

final _overflow = find.bySemanticsIdentifier(SemanticsIds.entityOverflow);
final _edit = find.bySemanticsIdentifier(SemanticsIds.entityEditMetadata);

/// The whole app on [_person]'s page of [dimension], their editor opened
/// from its overflow.
Future<GoRouter> _openEditor(
  WidgetTester tester,
  FakeRepository repo,
  BookDimension dimension,
) async {
  tester.view.physicalSize = const Size(1600, 2400);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final container = appContainer(repo: repo);
  await pumpWholeApp(tester, container: container);
  final router = container.read(routerProvider)
    ..go(WaxRoute.bookBucket(dimension, _person));
  await tester.pumpAndSettle();
  await tester.tap(_overflow);
  await tester.pumpAndSettle();
  await tester.tap(_edit);
  await tester.pumpAndSettle();
  return router;
}

/// Renames them to [_newName] in the editor on top.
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

Future<void> _back(WidgetTester tester) async {
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.navBack).last);
  await tester.pumpAndSettle();
}

void main() {
  group('an author page', () {
    testWidgets('lists the author\'s books, named from their card', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..facetItems['author 1'] = <ItemSummary>[
          _book(_dune, 'Dune'),
          _book(_messiah, 'Dune Messiah'),
        ]
        ..entityCards['ar-1'] = const EntityCard(
          pid: 'ar-1',
          kind: EntityCardKind.artist,
          title: 'Frank Herbert',
        );
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.authors,
          segment: 'ar-1',
        ),
      );

      final drill = repository.listItemsCalls.single;
      expect(drill.mediaType, MediaType.audiobook);
      expect(drill.facet, 'author');
      expect(drill.facetKey, '1');
      // A cold link carries no label, so the author's own card names
      // the page rather than a book's credit line.
      expect(repository.resolvedEntityPids, <List<String>>[
        <String>['ar-1'],
      ]);
      expect(find.text('Frank Herbert'), findsWidgets);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.bookAuthorScreen('ar-1')),
        findsOneWidget,
      );
      expect(_covers(tester), <String>['Dune', 'Dune Messiah']);
    });

    testWidgets('is a narrator\'s page too, over the narrator dimension', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..facetItems['narrator 9'] = <ItemSummary>[_book(_dune, 'Dune')]
        ..entityCards['ar-9'] = const EntityCard(
          pid: 'ar-9',
          kind: EntityCardKind.artist,
          title: 'Scott Brick',
        );
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.narrators,
          segment: 'ar-9',
        ),
      );

      final drill = repository.listItemsCalls.single;
      expect(drill.mediaType, MediaType.audiobook);
      expect((drill.facet, drill.facetKey), ('narrator', '9'));
      expect(find.text('Scott Brick'), findsWidgets);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.bookNarratorScreen('ar-9')),
        findsOneWidget,
      );
      expect(_covers(tester), <String>['Dune']);
    });

    testWidgets('takes the caller\'s label and opens a book by push', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..facetItems['author 1'] = <ItemSummary>[_book(_dune, 'Dune')];
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.authors,
          segment: 'ar-1',
          label: 'F. Herbert',
        ),
      );
      expect(find.text('F. Herbert'), findsWidgets);

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.book(_dune)));
      await tester.pumpAndSettle();

      expect(find.byType(BookScreen), findsOneWidget);
      // Pushed: a book's declared parent is the hub, so going there
      // would throw the author page away beneath it.
      final router = GoRouter.of(tester.element(find.byType(BookScreen)));
      router.pop();
      await tester.pumpAndSettle();
      expect(find.byType(BookBucketScreen), findsOneWidget);
    });

    testWidgets('is named from the card over the caller\'s label', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..facetItems['author 1'] = <ItemSummary>[_book(_dune, 'Dune')]
        ..entityCards['ar-1'] = const EntityCard(
          pid: 'ar-1',
          kind: EntityCardKind.artist,
          title: 'Frank Herbert',
        );
      tester.view.physicalSize = const Size(900, 1200);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await mountApp(
        tester,
        const BookBucketScreen(
          dimension: BookDimension.authors,
          segment: 'ar-1',
          label: 'Herbert, Frank',
        ),
        container: appContainer(repo: repository),
      );
      // The label holds the title until the card answers.
      expect(find.text('Herbert, Frank'), findsWidgets);

      await tester.pumpAndSettle();
      expect(find.text('Herbert, Frank'), findsNothing);
      expect(find.text('Frank Herbert'), findsWidgets);
    });

    testWidgets("keeps the caller's label where the card resolves nothing", (
      tester,
    ) async {
      final repository = FakeRepository()
        ..facetItems['author 1'] = <ItemSummary>[_book(_dune, 'Dune')];
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.authors,
          segment: 'ar-1',
          label: 'Herbert, Frank',
        ),
      );

      expect(repository.resolvedEntityPids, <List<String>>[
        <String>['ar-1'],
      ], reason: 'the card was asked for, and answered with nothing');
      expect(find.text('Herbert, Frank'), findsWidgets);
      expect(_covers(tester), <String>['Dune']);
    });

    testWidgets("keeps the caller's label where the card read fails, and "
        'asks once', (tester) async {
      final repository = _CardReadFails()
        ..facetItems['author 1'] = <ItemSummary>[_book(_dune, 'Dune')];
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.authors,
          segment: 'ar-1',
          label: 'Herbert, Frank',
        ),
      );

      expect(tester.takeException(), isNull);
      expect(repository.asked, 1, reason: 'a decoration is not retried');
      expect(find.text('Herbert, Frank'), findsWidgets);
      expect(_covers(tester), <String>['Dune']);
    });

    testWidgets('a cold link to an author with no card reads in the singular', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..facetItems['author 1'] = <ItemSummary>[_book(_dune, 'Dune')];
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.authors,
          segment: 'ar-1',
        ),
      );

      // The index's plural names the list of authors, not this one.
      expect(find.text('Authors'), findsNothing);
      expect(find.text('Author'), findsWidgets);
    });

    testWidgets('an empty author page with no card says it is not found', (
      tester,
    ) async {
      final repository = FakeRepository();
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.authors,
          segment: 'ar-1',
        ),
      );

      expect(find.byType(MediaCard), findsNothing);
      expect(find.text('No books here'), findsNothing);
      expect(find.byType(ErrorState), findsOneWidget);
      // The page's own sentence, not the hub's.
      expect(find.text('Could not load this author'), findsOneWidget);
      expect(find.text('Could not load your books'), findsNothing);
    });

    testWidgets('an author that is gone is not here whatever label the page '
        'was opened with', (tester) async {
      await _pump(
        tester,
        FakeRepository(),
        const BookBucketScreen(
          dimension: BookDimension.authors,
          segment: 'ar-1',
          label: 'Herbert, Frank',
        ),
      );

      expect(find.text('No books here'), findsNothing);
      expect(find.text('Could not load this author'), findsOneWidget);
      expect(find.text(_notHere), findsOneWidget);
      expect(find.text('Try again'), findsNothing);
      expect(find.text('Herbert, Frank'), findsOneWidget);
    });

    testWidgets('an author with nothing listed waits for the card, neither '
        'empty nor gone, and is not here once it answers nothing', (
      tester,
    ) async {
      final repository = _CardReadWaits();
      tester.view.physicalSize = const Size(900, 1200);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await mountApp(
        tester,
        const BookBucketScreen(
          dimension: BookDimension.authors,
          segment: 'ar-1',
          label: 'Herbert, Frank',
        ),
        container: appContainer(repo: repository),
      );
      for (var i = 0; i < 3; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }

      expect(find.text('No books here'), findsNothing);
      expect(find.text(_notHere), findsNothing);
      expect(find.byType(SkeletonShapes), findsOneWidget);

      repository.answer.complete();
      await tester.pumpAndSettle();
      expect(find.text(_notHere), findsOneWidget);
    });

    testWidgets('an author with nothing listed whose card read fails keeps '
        'the label, and offers the read again rather than saying it is gone', (
      tester,
    ) async {
      await _pump(
        tester,
        _CardReadFails(),
        const BookBucketScreen(
          dimension: BookDimension.authors,
          segment: 'ar-1',
          label: 'Herbert, Frank',
        ),
      );

      expect(tester.takeException(), isNull);
      expect(find.text('Herbert, Frank'), findsOneWidget);
      expect(find.text(_notHere), findsNothing);
      expect(find.text('Could not load this author'), findsOneWidget);
      expect(find.text('Try again'), findsOneWidget);
    });

    testWidgets('the unknown bucket is titled in the reader\'s language', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..facetItems['author '] = <ItemSummary>[_book(_dune, 'Dune')];
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.authors,
          segment: musicUnknownSegment,
        ),
      );

      expect(repository.listItemsCalls.single.facetKey, '');
      expect(find.text('Unknown author'), findsWidgets);
      // The sentinel is no pid, so there is no card to ask for.
      expect(repository.resolvedEntityPids, isEmpty);
    });
  });

  group('editing from a person\'s page', () {
    for (final (dimension, label) in [
      (BookDimension.authors, 'Edit author'),
      (BookDimension.narrators, 'Edit narrator'),
    ]) {
      testWidgets('an administrator opens the editor of one of the '
          '${dimension.wireName}s', (tester) async {
        final repo = _people(dimension);
        await _openEditor(tester, repo, dimension);

        expect(find.byType(EntityEditorScreen), findsOneWidget);
        expect(
          tester
              .widget<EntityEditorScreen>(find.byType(EntityEditorScreen))
              .pid,
          _person,
        );
        // Pushed, so back is the page it was opened from.
        await _back(tester);
        expect(find.byType(EntityEditorScreen), findsNothing);
        expect(find.byType(BookBucketScreen), findsOneWidget);

        await tester.tap(_overflow);
        await tester.pumpAndSettle();
        expect(find.text(label), findsOneWidget);
      });

      testWidgets('one of the ${dimension.wireName}s has no menu for anybody '
          'else', (tester) async {
        await _pump(
          tester,
          _people(dimension, admin: false),
          BookBucketScreen(dimension: dimension, segment: _person),
        );

        expect(_covers(tester), <String>['Dune']);
        expect(_overflow, findsNothing);
      });

      testWidgets('one of the ${dimension.wireName}s renamed from there is '
          'under the new name on the way back', (tester) async {
        final repo = _people(dimension);
        await _openEditor(tester, repo, dimension);

        await _rename(
          tester,
          repo,
          after: () => repo.entityCards[_person] = _card(_person, _newName),
        );
        await _back(tester);

        expect(find.byType(BookBucketScreen), findsOneWidget);
        expect(find.text(_newName), findsWidgets);
        expect(find.text(_oldName), findsNothing);
      });

      testWidgets('one of the ${dimension.wireName}s a rename merged away '
          'leaves no page of them behind', (tester) async {
        final repo = _people(dimension)
          ..renameEntityResult = const EntityRenameResult(
            entityPid: _person,
            outcome: EntityRenameOutcome.merged,
            members: 1,
            credits: 1,
            mergedInto: _survivor,
          );
        final router = await _openEditor(tester, repo, dimension);

        await _rename(
          tester,
          repo,
          after: () {
            repo.facetItems
              ..remove('${dimension.wireName} ${_person.substring(3)}')
              ..['${dimension.wireName} ${_survivor.substring(3)}'] = [
                _book(_dune, 'Dune'),
              ];
            repo.entityCards
              ..remove(_person)
              ..[_survivor] = _card(_survivor, _newName);
            repo.departedEntityPids.add(_person);
          },
        );
        expect(tester.takeException(), isNull);
        expect(pageOnTop(router)!.location, WaxRoute.metadata(_survivor));

        await _back(tester);
        expect(
          pageOnTop(router)!.location,
          WaxRoute.bookBucket(dimension, _survivor),
        );
        expect(find.text(_newName), findsWidgets);
        expect(find.text(_oldName), findsNothing);
        expect(find.text(_notHere), findsNothing);
      });
    }

    testWidgets('neither a genre nor the unknown bucket has a menu', (
      tester,
    ) async {
      for (final (dimension, segment) in [
        (BookDimension.genres, '01JZXG'),
        (BookDimension.authors, musicUnknownSegment),
      ]) {
        final repo = FakeRepository(sessionState: _session(admin: true))
          ..facetItems['genre 01JZXG'] = <ItemSummary>[_book(_dune, 'Dune')]
          ..facetItems['author '] = <ItemSummary>[_book(_dune, 'Dune')];
        await _pump(
          tester,
          repo,
          BookBucketScreen(dimension: dimension, segment: segment),
        );

        expect(_covers(tester), <String>['Dune'], reason: segment);
        expect(_overflow, findsNothing, reason: segment);
      }
    });
  });

  group('a genre page', () {
    testWidgets('lists the genre\'s books under its label', (tester) async {
      final repository = FakeRepository()
        ..facetItems['genre 01JZXG'] = <ItemSummary>[_book(_dune, 'Dune')];
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.genres,
          segment: '01JZXG',
          label: 'Science Fiction',
        ),
      );

      final drill = repository.listItemsCalls.single;
      expect(drill.mediaType, MediaType.audiobook);
      expect(drill.facet, 'genre');
      expect(drill.facetKey, '01JZXG');
      expect(find.text('Science Fiction'), findsWidgets);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.bookGenreScreen('01JZXG')),
        findsOneWidget,
      );
      expect(_covers(tester), <String>['Dune']);
    });

    testWidgets('pages past its first 500 books, and counts them once whole', (
      tester,
    ) async {
      final books = <ItemSummary>[
        for (var i = 1; i <= 501; i++)
          _book(
            'bk-01JZX5N8QW3F4V9T2B7K${i.toString().padLeft(4, '0')}',
            'Book ${i.toString().padLeft(4, '0')}',
          ),
      ];
      final repository = FakeRepository()..facetItems['genre 01JZXG'] = books;
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.genres,
          segment: '01JZXG',
          label: 'Science Fiction',
        ),
      );
      expect(repository.listItemsCalls, hasLength(1));
      // No total while pages are unread: a keyset listing knows none.
      expect(find.textContaining(' books'), findsNothing);

      final scroll = tester.state<ScrollableState>(
        find.byType(Scrollable).first,
      );
      scroll.position.jumpTo(scroll.position.maxScrollExtent);
      await tester.pumpAndSettle();
      expect(repository.listItemsCalls, hasLength(2));
      expect(repository.listItemsCalls.last.cursor, isNotNull);
      scroll.position.jumpTo(scroll.position.maxScrollExtent);
      await tester.pumpAndSettle();
      expect(find.text('Book 0501'), findsOneWidget);

      scroll.position.jumpTo(0);
      await tester.pumpAndSettle();
      expect(find.text('501 books'), findsOneWidget);
    });

    testWidgets('an emptied genre says there is nothing here', (tester) async {
      final repository = FakeRepository()
        ..facetItems['genre 01JZXG'] = const <ItemSummary>[];
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.genres,
          segment: '01JZXG',
          label: 'Science Fiction',
        ),
      );
      expect(find.text('No books here'), findsOneWidget);
      expect(find.byType(MediaCard), findsNothing);
    });

    testWidgets('back from a cold link lands on its index', (tester) async {
      tester.view.physicalSize = const Size(900, 1200);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final location = WaxRoute.bookBucket(BookDimension.genres, '01JZXG');
      await pumpApp(
        tester,
        const BookBucketScreen(
          dimension: BookDimension.genres,
          segment: '01JZXG',
          label: 'Science Fiction',
        ),
        container: appContainer(
          repo: FakeRepository()
            ..facetItems['genre 01JZXG'] = <ItemSummary>[_book(_dune, 'Dune')],
        ),
        at: location,
      );

      await tester.tap(find.bySemanticsLabel('Back'));
      await tester.pumpAndSettle();
      final index = tester.widget<MusicIndexScreen>(
        find.byType(MusicIndexScreen),
      );
      expect(index.domain, BrowseDomain.books);
      expect(index.dimension, BookDimension.genres);
      expect(
        GoRouter.of(tester.element(find.byType(MusicIndexScreen)))
            .routerDelegate
            .currentConfiguration
            .uri
            .path,
        WaxRoute.bookIndex(BookDimension.genres),
      );
    });

    testWidgets('a genre that cannot be read says so in its own words', (
      tester,
    ) async {
      final repository = FakeRepository()
        ..listError = const WaxDeckApiException(
          code: 'not-found',
          message: 'no such genre',
          statusCode: 404,
        );
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.genres,
          segment: '01JZXG',
          label: 'Science Fiction',
        ),
      );

      expect(find.text('Could not load this genre'), findsOneWidget);
      expect(find.text('Could not load your books'), findsNothing);
    });

    testWidgets('a cold link is titled in words, never by its key', (
      tester,
    ) async {
      // A genre key is a catalog id, which names nothing to a reader.
      final repository = FakeRepository()
        ..facetItems['genre 01JZXG'] = <ItemSummary>[_book(_dune, 'Dune')];
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.genres,
          segment: '01JZXG',
        ),
      );

      expect(find.text('01JZXG'), findsNothing);
      expect(find.text('Genre'), findsWidgets);
    });

    testWidgets('the unknown bucket is titled in the reader\'s language', (
      tester,
    ) async {
      final repository = FakeRepository();
      await _pump(
        tester,
        repository,
        const BookBucketScreen(
          dimension: BookDimension.genres,
          segment: musicUnknownSegment,
        ),
      );

      expect(find.text('No genre'), findsWidgets);
    });
  });
}
