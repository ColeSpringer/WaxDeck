import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_riverpod/misc.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/admin/admin_providers.dart';
import 'package:waxdeck/src/admin/trash_screen.dart';
import 'package:waxdeck/src/music/entity_facts.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'wax_finders.dart';

/// Holds each restore until [release], counting them.
class _HeldRestore extends FakeRepository {
  final release = Completer<void>();
  var asked = 0;

  @override
  Future<void> restoreTrashEntry(String trashId) async {
    asked++;
    await release.future;
    return super.restoreTrashEntry(trashId);
  }
}

final class _Invalidations extends ProviderObserver {
  final seen = <ProviderBase<Object?>>{};

  @override
  void didDisposeProvider(ProviderObserverContext context) {
    seen.add(context.provider);
  }
}

Future<void> _pump(WidgetTester tester, ProviderContainer container) =>
    pumpApp(tester, const TrashScreen(), container: container, routed: false);

TrashEntry _entry(
  String id, {
  DateTime? restoredAt,
  String libraryPid = 'lb-1',
  String libraryName = 'music',
  String reason = 'delete',
}) => TrashEntry(
  id: id,
  itemPid: 'tr-1',
  name: 'Music/Bree Trio/pony.flac',
  reason: reason,
  sizeBytes: 2 * 1024 * 1024,
  trashedAt: DateTime.utc(2026, 7, 10),
  restoredAt: restoredAt,
  libraryPid: libraryPid,
  libraryName: libraryName,
);

void main() {
  testWidgets('lists entries and hides restored ones by default', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.trashEntries.addAll([
      _entry('ts-1'),
      _entry('ts-2', restoredAt: DateTime.utc(2026, 7, 11)),
    ]);
    await _pump(tester, appContainer(repo: repo));

    expect(
      find.bySemanticsIdentifier(SemanticsIds.trashRow('ts-1')),
      findsOneWidget,
    );
    expect(find.text('2.0 MB'), findsWidgets);
    expect(find.text('delete'), findsWidgets);
    expect(find.text('music'), findsWidgets, reason: 'the library column');
    expect(
      find.bySemanticsIdentifier(SemanticsIds.trashRow('ts-2')),
      findsNothing,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.trashIncludeRestored),
    );
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.trashRow('ts-2')),
      findsOneWidget,
    );
    expect(find.text('restored'), findsOneWidget);
  });

  testWidgets('what a merge or a split moved says so, in the app\'s words', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.trashEntries.addAll([
      _entry('ts-1', reason: 'book-merge'),
      _entry('ts-2', reason: 'book-split'),
      _entry('ts-3', reason: 'cue-split'),
    ]);
    await _pump(tester, appContainer(repo: repo));

    expect(find.text('book merge'), findsOneWidget);
    expect(find.text('book split'), findsOneWidget);
    expect(find.text('CUE split'), findsOneWidget);
    expect(find.text('book-merge'), findsNothing);
  });

  testWidgets('restoring an entry drops it from the default view', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.trashEntries.add(_entry('ts-1'));
    final container = appContainer(repo: repo);
    await _pump(tester, container);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.trashRestore('ts-1')),
    );
    await tester.pumpAndSettle();

    expect(repo.restoreTrashCalls, ['ts-1']);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.trashRow('ts-1')),
      findsNothing,
    );
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      startsWith('Restored Music/'),
    );
  });

  testWidgets('a restore takes one press while it runs, drawn busy', (
    tester,
  ) async {
    final repo = _HeldRestore()..trashEntries.add(_entry('ts-1'));
    await _pump(tester, appContainer(repo: repo));
    final id = SemanticsIds.trashRestore('ts-1');
    WaxIconButton button() =>
        tester.widget<WaxIconButton>(waxControl<WaxIconButton>(id));

    await tester.tap(find.bySemanticsIdentifier(id));
    await tester.pump();
    expect(button().busy, isTrue);
    await tester.tap(find.bySemanticsIdentifier(id), warnIfMissed: false);
    await tester.pump();
    expect(repo.asked, 1);

    repo.release.complete();
    await tester.pumpAndSettle();
    expect(repo.restoreTrashCalls, ['ts-1']);
  });

  testWidgets('purging one entry confirms and drops it from the view', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.trashEntries.addAll([_entry('ts-1'), _entry('ts-2')]);
    final container = appContainer(repo: repo);
    await _pump(tester, container);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.trashPurge('ts-1')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.trashPurgeConfirm),
    );
    await tester.pumpAndSettle();

    expect(repo.purgeTrashCalls, ['ts-1']);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.trashRow('ts-1')),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.trashRow('ts-2')),
      findsOneWidget,
    );
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      contains('reclaimed 2.0 MB'),
    );
  });

  testWidgets('emptying the trash confirms and reports reclaimed bytes', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.trashEntries.addAll([_entry('ts-1'), _entry('ts-2')]);
    final container = appContainer(repo: repo);
    await _pump(tester, container);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.trashEmpty));
    await tester.pumpAndSettle();

    // Emptying takes the typed word now: the confirm stays disabled
    // until it matches, so a muscle-memory double tap is not a purge.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmAccept));
    await tester.pumpAndSettle();
    expect(repo.emptyTrashCalls, 0);
    expect(repo.trashEntries, isNotEmpty);

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.confirmField),
      'EMPTY',
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmAccept));
    await tester.pumpAndSettle();

    expect(repo.emptyTrashCalls, 1);
    expect(repo.trashEntries, isEmpty);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Purged 2 files, reclaimed 4.0 MB',
    );
  });

  testWidgets('emptying says what read-only libraries kept', (tester) async {
    final repo = FakeRepository()..readOnlyTrashLibraries.add('lb-2');
    repo.trashEntries.addAll([
      _entry('ts-1'),
      _entry('ts-2', libraryPid: 'lb-2', libraryName: 'vinyl'),
    ]);
    final container = appContainer(repo: repo);
    await _pump(tester, container);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.trashEmpty));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.confirmField),
      'EMPTY',
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmAccept));
    await tester.pumpAndSettle();

    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Purged 1 file, reclaimed 2.0 MB. 1 file stays in read-only libraries.',
    );
    expect(repo.trashEntries.map((e) => e.id), ['ts-2']);
  });

  testWidgets('the artwork cache card reports the census and clears it', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.thumbnailCache = ThumbnailCacheReport(
      rows: 12,
      bytes: 3 * 1024 * 1024,
      sources: 4,
      artSources: 6,
      artSourceBytes: 30 * 1024 * 1024,
      oldestAt: DateTime.utc(2026, 7, 1),
      newestAt: DateTime.utc(2026, 8, 1),
      rungs: const <ThumbnailRung>[
        ThumbnailRung(size: 1024, rows: 4, bytes: 2 * 1024 * 1024),
        ThumbnailRung(size: 256, rows: 8, bytes: 1024 * 1024),
      ],
    );
    final container = appContainer(repo: repo);
    await _pump(tester, container);

    expect(find.text('3.0 MB in 12 copies'), findsOneWidget);
    expect(find.text('From 4 of 6 covers, which hold 30.0 MB'), findsOneWidget);
    // The ladder is reported largest first, and the rung is what a row
    // is keyed by - so a breakdown naming the box is the point of it.
    expect(find.text('1024 px: 4'), findsOneWidget);
    expect(find.text('256 px: 8'), findsOneWidget);

    final clear = find.bySemanticsIdentifier(SemanticsIds.thumbsClear);
    await tester.ensureVisible(clear);
    await tester.pumpAndSettle();
    await tester.tap(clear);
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.thumbsClearConfirm),
    );
    await tester.pumpAndSettle();

    // A budget of zero, not an absent bound: the server refuses a
    // policy with neither axis set, so "clear everything" has to be
    // spelled as a real zero.
    expect(repo.thumbnailPrunes, [(null, 0)]);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Cleared 12 copies, freeing 3.0 MB',
    );
    // And the card re-reads: an emptied cache has no clear button left
    // to press.
    expect(find.text('Nothing generated yet'), findsOneWidget);
    expect(find.bySemanticsIdentifier(SemanticsIds.thumbsClear), findsNothing);
  });

  testWidgets('emptying is busy until the purge answers', (tester) async {
    tester.platformDispatcher.accessibilityFeaturesTestValue =
        const FakeAccessibilityFeatures(disableAnimations: true);
    addTearDown(tester.platformDispatcher.clearAccessibilityFeaturesTestValue);
    final repo = FakeRepository()..emptyTrashGate = Completer<void>();
    repo.trashEntries.add(_entry('ts-1'));
    await _pump(tester, appContainer(repo: repo));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.trashEmpty));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.confirmField),
      'EMPTY',
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmAccept));
    await tester.pumpAndSettle();
    WaxButton empty() => tester.widget<WaxButton>(
      waxControl<WaxButton>(SemanticsIds.trashEmpty),
    );
    expect(empty().busy, isTrue);

    repo.emptyTrashGate!.complete();
    await tester.pumpAndSettle();
    expect(empty().busy, isFalse);
  });

  // What leaves the trash for good is a catalog write: a read held open
  // elsewhere, the files an item lists among them, follows it.
  for (final (what, purge) in [
    ('emptying the trash', false),
    ('purging one entry', true),
  ]) {
    testWidgets('$what has every open read of the catalog read again', (
      tester,
    ) async {
      final repo = FakeRepository();
      repo.trashEntries.addAll([_entry('ts-1'), _entry('ts-2')]);
      final swept = _Invalidations();
      final container = appContainer(repo: repo, observers: [swept]);
      final files = itemFilesProvider('tr-1');
      container
        ..listen(trashProvider, (_, _) {})
        ..listen(files, (_, _) {});
      await tester.pump();
      swept.seen.clear();

      final trash = container.read(trashProvider.notifier);
      if (purge) {
        await trash.purge('ts-1');
      } else {
        await trash.empty();
      }

      expect(swept.seen, containsAll([trashProvider, files]));
      // The reads the sweep prompted.
      await tester.pump(const Duration(milliseconds: 1));
    });
  }
}
