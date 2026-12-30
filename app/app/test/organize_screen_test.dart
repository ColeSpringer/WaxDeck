import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_riverpod/misc.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/music/entity_facts.dart';
import 'package:waxdeck/src/organize/organize_screen.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'bundled_type.dart';
import 'fakes.dart';
import 'scroll_lane.dart';
import 'wax_finders.dart';

/// A history whose first page is refused while [firstPageError] is set.
class _HistoryDown extends FakeRepository {
  WaxDeckApiException? firstPageError;

  @override
  Future<OrganizeHistoryPage> listOrganizeHistory({
    String? cursor,
    int? limit,
  }) async {
    if (cursor == null) {
      if (firstPageError case final error?) throw error;
    }
    return super.listOrganizeHistory(cursor: cursor, limit: limit);
  }
}

final class _Invalidations extends ProviderObserver {
  final seen = <ProviderBase<Object?>>{};

  @override
  void didDisposeProvider(ProviderObserverContext context) {
    seen.add(context.provider);
  }
}

/// The screen as the route table builds it: its location's query asks
/// for the dry run, and a move to another query keeps the page.
class _Routed extends StatelessWidget {
  const _Routed();

  @override
  Widget build(BuildContext context) => OrganizeScreen(
    previewOnOpen:
        GoRouterState.of(context)
            .uri
            .queryParameters[WaxRoute.organizePreviewParam] ==
        WaxRoute.organizeOwnProfiles,
  );
}

/// Wide enough for the plan to be a table rather than a card list. The
/// container comes back so a test can leave the screen and return to it
/// with the providers it left behind. [routed] hosts [_Routed] at the
/// screen's own location instead of [screen].
Future<ProviderContainer> _pump(
  WidgetTester tester,
  FakeRepository repo, {
  Widget screen = const OrganizeScreen(),
  bool routed = false,
  Locale locale = const Locale('en'),
  List<ProviderObserver>? observers,
}) {
  tester.view.physicalSize = const Size(1200, 1600);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return pumpApp(
    tester,
    routed ? const _Routed() : screen,
    container: appContainer(repo: repo, observers: observers),
    routed: routed,
    at: routed ? WaxRoute.organize : null,
    locale: locale,
  );
}

/// The location the router in [tester]'s tree is at.
String _location(WidgetTester tester) =>
    GoRouter.of(tester.element(find.byType(OrganizeScreen)))
        .routerDelegate
        .currentConfiguration
        .uri
        .toString();

/// Moves the router in [tester]'s tree to [location], as the console does.
Future<void> _go(WidgetTester tester, String location) async {
  GoRouter.of(tester.element(find.byType(OrganizeScreen))).go(location);
  await tester.pumpAndSettle();
}

void main() {
  testWidgets('an empty profile list shows its title and no line', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.organizeProfiles = const [];
    await _pump(tester, repo);

    expect(find.text('No organize profiles'), findsOneWidget);
    // The title says it; no line repeats it.
    expect(
      tester
          .widget<EmptyState>(emptyStateTitled('No organize profiles'))
          .message,
      isNull,
    );
  });

  testWidgets('the picker offers each library\'s own and every profile', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizeProfiles = const [
        OrganizeProfile(
          name: 'waxbin-native',
          builtIn: true,
          sample: OrganizeSample(music: 'Artist/Album/01 - Title.flac'),
        ),
        OrganizeProfile(
          name: 'flat',
          sample: OrganizeSample(music: 'Title.flac'),
        ),
      ];
    await _pump(tester, repo);
    expect(find.text("Each library's own profile"), findsOneWidget);
    expect(find.text('waxbin-native (built in)'), findsOneWidget);
    expect(find.text('Artist/Album/01 - Title.flac'), findsOneWidget);
    expect(find.text('Title.flac'), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileEdit('flat')),
      findsNothing,
      reason: 'nothing to edit until a profile is chosen',
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileOption('flat')),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    expect(repo.previewOrganizeCalls.single.profile, 'flat');
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileEdit('flat')),
      findsOneWidget,
    );
  });

  testWidgets('a new profile is saved with its samples on show', (
    tester,
  ) async {
    final repo = FakeRepository();
    await _pump(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileNew),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileName),
      'flat',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileMusic),
      '{title}.{ext}',
    );
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();
    expect(find.text('Track: {title}.{ext}'), findsOneWidget);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileSave),
    );
    await tester.pumpAndSettle();
    expect(repo.putOrganizeProfileCalls.single.name, 'flat');
    expect(repo.putOrganizeProfileCalls.single.musicTemplate, '{title}.{ext}');
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileOption('flat')),
      findsOneWidget,
      reason: 'the listing is read again',
    );
  });

  testWidgets('a sample arriving keeps the name field still', (tester) async {
    await tester.runAsync(loadBundledType);
    await _pump(tester, FakeRepository());
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileNew),
    );
    await tester.pumpAndSettle();
    final name = find.bySemanticsIdentifier(SemanticsIds.organizeProfileName);
    await tester.enterText(name, 'flat');
    await tester.pump();
    expect(find.textContaining('Track: '), findsNothing);
    final at = tester.getTopLeft(name);
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();
    expect(find.textContaining('Track: '), findsOneWidget);
    expect(tester.getTopLeft(name), at);
  });

  testWidgets('the profile editor keeps clear of the scrollbar', (
    tester,
  ) async {
    await _pump(tester, FakeRepository());
    tester.view.physicalSize = const Size(1280, 600);
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileNew),
    );
    await tester.pumpAndSettle();
    expectScrollLanesClear(tester, 'the profile editor');
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

  testWidgets('a save still lands once its sheet is dismissed', (tester) async {
    final gate = Completer<void>();
    final repo = FakeRepository()..organizeProfileGate = gate;
    await _pump(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileNew),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileName),
      'flat',
    );
    await tester.pump();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileSave),
    );
    await tester.pump();
    await tester.tapAt(const Offset(20, 20));
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileSheet),
      findsNothing,
    );

    gate.complete();
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileOption('flat')),
      findsOneWidget,
      reason: 'the listing is read again',
    );
  });

  // Answered while the sheet is on its way out, still mounted: the screen
  // under it stays.
  for (final delete in <bool>[false, true]) {
    testWidgets('a profile ${delete ? 'deleted' : 'saved'} as its sheet is '
        'dismissed leaves the screen up', (tester) async {
      final gate = Completer<void>();
      final repo = FakeRepository()
        ..organizeProfiles = const [
          OrganizeProfile(name: 'default', builtIn: true),
          OrganizeProfile(name: 'flat'),
        ];
      tester.view.physicalSize = const Size(1200, 1600);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await pumpApp(
        tester,
        const OrganizeScreen(),
        container: appContainer(repo: repo),
        pushed: true,
      );
      if (delete) {
        await tester.tap(
          find.bySemanticsIdentifier(
            SemanticsIds.organizeProfileOption('flat'),
          ),
        );
        await tester.pumpAndSettle();
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.organizeProfileEdit('flat')),
        );
        await tester.pumpAndSettle();
        await tester.tap(
          find.bySemanticsIdentifier(
            SemanticsIds.organizeProfileDelete('flat'),
          ),
        );
        await tester.pumpAndSettle();
        repo.organizeProfileGate = gate;
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.organizeProfileDeleteConfirm),
        );
      } else {
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.organizeProfileNew),
        );
        await tester.pumpAndSettle();
        await tester.enterText(
          find.bySemanticsIdentifier(SemanticsIds.organizeProfileName),
          'tidy',
        );
        await tester.pump();
        repo.organizeProfileGate = gate;
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.organizeProfileSave),
        );
      }
      // Past the confirmation's own exit; the work spins meanwhile.
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 500));

      await tester.tapAt(const Offset(20, 20));
      await tester.pump();
      gate.complete();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(find.byType(OrganizeScreen), findsOneWidget);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.organizeProfileSheet),
        findsNothing,
      );
    });

    // Mounted until it has gone, with nobody left to read it.
    testWidgets('a profile ${delete ? 'delete' : 'save'} refused as its '
        'sheet is dismissed is said in the shell', (tester) async {
      final gate = Completer<void>();
      final repo = FakeRepository()
        ..organizeProfiles = const [
          OrganizeProfile(name: 'default', builtIn: true),
          OrganizeProfile(name: 'flat'),
        ];
      tester.view.physicalSize = const Size(1200, 1600);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await pumpApp(
        tester,
        const OrganizeScreen(),
        container: appContainer(repo: repo),
        pushed: true,
      );
      if (delete) {
        repo.deleteOrganizeProfileError = const WaxDeckApiException(
          code: 'conflict',
          message: 'the library "Music" is laid out by this profile',
        );
        await tester.tap(
          find.bySemanticsIdentifier(
            SemanticsIds.organizeProfileOption('flat'),
          ),
        );
        await tester.pumpAndSettle();
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.organizeProfileEdit('flat')),
        );
        await tester.pumpAndSettle();
        await tester.tap(
          find.bySemanticsIdentifier(
            SemanticsIds.organizeProfileDelete('flat'),
          ),
        );
        await tester.pumpAndSettle();
        repo.organizeProfileGate = gate;
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.organizeProfileDeleteConfirm),
        );
      } else {
        repo.putOrganizeProfileError = const WaxDeckApiException(
          code: 'invalid-request',
          message: 'the music template names no file',
        );
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.organizeProfileNew),
        );
        await tester.pumpAndSettle();
        await tester.enterText(
          find.bySemanticsIdentifier(SemanticsIds.organizeProfileName),
          'tidy',
        );
        await tester.pump();
        repo.organizeProfileGate = gate;
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.organizeProfileSave),
        );
      }
      // Past the confirmation's own exit; the work spins meanwhile.
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 500));

      await tester.tapAt(const Offset(20, 20));
      await tester.pump();
      gate.complete();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(find.byType(OrganizeScreen), findsOneWidget);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.organizeProfileSheet),
        findsNothing,
      );
      // A delete is no refusal of anything typed: its own sentence. A save
      // keeps the server's, which names what in the typing it refused.
      expect(
        shellMessageText(raisedMessage(tester)),
        delete
            ? AppLocalizationsEn().organizeProfileDeleteInUse
            : 'the music template names no file',
      );
    });
  }

  // What the contract says a delete's refusals mean, said in the sheet
  // while it is up and in the shell once it was dismissed.
  for (final (code, said) in <(String, String Function(AppLocalizationsEn))>[
    ('conflict', (l10n) => l10n.organizeProfileDeleteInUse),
    ('invalid-request', (l10n) => l10n.organizeProfileDeleteBuiltIn),
    ('forbidden', (l10n) => l10n.errorForbidden),
  ]) {
    for (final dismissed in <bool>[false, true]) {
      testWidgets('a profile delete refused $code '
          '${dismissed ? 'as its sheet is dismissed' : 'with its sheet up'} '
          'says what the refusal means', (tester) async {
        final gate = Completer<void>();
        final repo = FakeRepository()
          ..organizeProfiles = const [
            OrganizeProfile(name: 'default', builtIn: true),
            OrganizeProfile(name: 'flat'),
          ]
          ..deleteOrganizeProfileError = WaxDeckApiException(
            code: code,
            message: 'the server says $code',
          );
        tester.view.physicalSize = const Size(1200, 1600);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        await pumpApp(
          tester,
          const OrganizeScreen(),
          container: appContainer(repo: repo),
          pushed: true,
        );
        await tester.tap(
          find.bySemanticsIdentifier(
            SemanticsIds.organizeProfileOption('flat'),
          ),
        );
        await tester.pumpAndSettle();
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.organizeProfileEdit('flat')),
        );
        await tester.pumpAndSettle();
        await tester.tap(
          find.bySemanticsIdentifier(
            SemanticsIds.organizeProfileDelete('flat'),
          ),
        );
        await tester.pumpAndSettle();
        repo.organizeProfileGate = gate;
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.organizeProfileDeleteConfirm),
        );
        await tester.pump();
        await tester.pump(const Duration(milliseconds: 500));
        if (dismissed) {
          await tester.tapAt(const Offset(20, 20));
          await tester.pump();
        }
        gate.complete();
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        final sentence = said(AppLocalizationsEn());
        final sheet = find.bySemanticsIdentifier(
          SemanticsIds.organizeProfileSheet,
        );
        if (dismissed) {
          expect(sheet, findsNothing);
          expect(shellMessageText(raisedMessage(tester)), sentence);
        } else {
          expect(
            find.descendant(of: sheet, matching: find.text(sentence)),
            findsOneWidget,
          );
          expect(raisedMessage(tester), isNull);
        }
        expect(find.text('the server says $code'), findsNothing);
      });
    }
  }

  testWidgets('a profile is deleted behind a confirmation', (tester) async {
    final repo = FakeRepository()
      ..organizeProfiles = const [
        OrganizeProfile(name: 'default', builtIn: true),
        OrganizeProfile(name: 'flat'),
      ];
    await _pump(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileOption('flat')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileEdit('flat')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileDelete('flat')),
    );
    await tester.pumpAndSettle();
    expect(repo.deleteOrganizeProfileCalls, isEmpty);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileDeleteConfirm),
    );
    await tester.pumpAndSettle();
    expect(repo.deleteOrganizeProfileCalls, ['flat']);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileOption('flat')),
      findsNothing,
    );
  });

  testWidgets('a built-in profile offers no delete', (tester) async {
    final repo = FakeRepository()
      ..organizeProfiles = const [
        OrganizeProfile(name: 'default', builtIn: true),
      ];
    await _pump(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileOption('default')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileEdit('default')),
    );
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileDelete('default')),
      findsNothing,
    );
  });

  testWidgets('the hint says nothing moves until applied', (tester) async {
    await _pump(tester, FakeRepository());

    expect(
      find.textContaining('Nothing moves until you apply'),
      findsOneWidget,
    );
  });

  testWidgets('with no managed library it says where organizing works', (
    tester,
  ) async {
    final repo = FakeRepository()..organizeManagedLibraries = 0;
    await _pump(tester, repo);

    expect(find.text('No managed library'), findsOneWidget);
    expect(
      find.text('Organizing works only in managed libraries.'),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizePreview),
      findsNothing,
    );
  });

  testWidgets('a preview says what a read-only server holds back', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 0,
        held: 2,
        heldByCode: {'read-only': 2},
      );
    await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();

    expect(find.text('2 files held, server read-only'), findsOneWidget);
    expect(find.text('Everything is already in place'), findsNothing);
  });

  // The catalog holds moves back for its own reasons too - an item with
  // nothing to file it under, a destination another file wants - and a
  // writable server must not blame those on being read-only.
  testWidgets('a preview says moves held for other causes are held back', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 1,
        held: 2,
        heldByCode: {'untagged': 1, 'collision': 1},
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: '/old/a.flac', to: '/a.flac'),
        ],
      );
    await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();

    expect(find.text('2 files held back'), findsOneWidget);
    expect(find.textContaining('read-only'), findsNothing);
  });

  testWidgets('a preview and a run name the read-only libraries left out', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 1,
        readOnlyLibraries: 2,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: '/old/a.flac', to: '/a.flac'),
        ],
      )
      ..organizeReportResult = const OrganizeReport(
        moved: 1,
        skipped: 0,
        readOnlyLibraries: 2,
        failed: 0,
      );
    await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    const line = '2 read-only libraries left alone';
    expect(find.text(line), findsOneWidget);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizeApply));
    await tester.pumpAndSettle();
    await tester.pumpAndSettle();
    expect(find.text(line), findsOneWidget);
  });

  testWidgets('a run counts what a read-only server held back', (tester) async {
    final repo = FakeRepository()
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 1,
        held: 2,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: '/old/a.flac', to: '/a.flac'),
        ],
      )
      ..organizeReportResult = const OrganizeReport(
        moved: 1,
        skipped: 0,
        held: 2,
        failed: 0,
      );
    await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizeApply));
    await tester.pumpAndSettle();
    await tester.pumpAndSettle();

    final tile = find.ancestor(
      of: find.text('Held back'),
      matching: find.byType(StatTile),
    );
    expect(find.descendant(of: tile, matching: find.text('2')), findsOneWidget);

    // The report's tiles sit in a grid: one height, none stretched wide.
    final sizes = [
      for (final t in tester.widgetList<StatTile>(find.byType(StatTile)))
        tester.getSize(find.byWidget(t)),
    ];
    expect(sizes.length, greaterThan(1));
    expect(sizes.map((s) => s.height).toSet(), hasLength(1));
    expect(sizes.every((s) => s.width <= WaxStatGrid.tileWidth), isTrue);
  });

  testWidgets('a preview can be discarded', (tester) async {
    final repo = FakeRepository()
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 1,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: '/old/a.flac', to: '/a.flac'),
        ],
      );
    await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizePlan),
      findsOneWidget,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizeDiscard));
    await tester.pumpAndSettle();

    expect(find.bySemanticsIdentifier(SemanticsIds.organizePlan), findsNothing);
    expect(
      find.textContaining('Nothing moves until you apply'),
      findsOneWidget,
    );
    expect(
      tester
          .widget<WaxButton>(waxControl<WaxButton>(SemanticsIds.organizeApply))
          .onPressed,
      isNull,
      reason: 'no plan, no apply',
    );
    expect(repo.applyOrganizeCalls, isEmpty);
  });

  testWidgets('an edit or a deletion drops the preview laid out by it', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizeProfiles = const [
        OrganizeProfile(name: 'default', builtIn: true),
        OrganizeProfile(name: 'flat'),
      ]
      ..organizePlanResult = const OrganizePlan(
        profile: 'flat',
        totalActions: 1,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: '/old/a.flac', to: '/a.flac'),
        ],
      );
    await _pump(tester, repo);
    Future<void> previewFlat() async {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.organizeProfileOption('flat')),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.organizePreview),
      );
      await tester.pumpAndSettle();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.organizePlan),
        findsOneWidget,
      );
    }

    await previewFlat();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileEdit('flat')),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileMusic),
      '{title}.{ext}',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileSave),
    );
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizePlan),
      findsNothing,
      reason: 'the edit changed what Apply would do',
    );

    await previewFlat();
    repo.organizeProfiles = const [
      OrganizeProfile(name: 'default', builtIn: true),
    ];
    final element = tester.element(find.byType(OrganizeScreen));
    ProviderScope.containerOf(element).invalidate(organizeProfilesProvider);
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizePlan),
      findsNothing,
      reason: 'deleted elsewhere, the profile no longer lays anything out',
    );
  });

  testWidgets('a save landing after its sheet is gone drops the preview', (
    tester,
  ) async {
    final gate = Completer<void>();
    final repo = FakeRepository()
      ..organizeProfiles = const [
        OrganizeProfile(name: 'default', builtIn: true),
        OrganizeProfile(name: 'flat'),
      ]
      ..organizePlanResult = const OrganizePlan(
        profile: 'flat',
        totalActions: 1,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: '/old/a.flac', to: '/a.flac'),
        ],
      );
    await _pump(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileOption('flat')),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileEdit('flat')),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileMusic),
      '{title}.{ext}',
    );
    repo.organizeProfileGate = gate;
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileSave),
    );
    await tester.pump();
    await tester.tapAt(const Offset(20, 20));
    await tester.pumpAndSettle();

    gate.complete();
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizePlan),
      findsNothing,
      reason: 'Apply would lay out by the new templates',
    );
  });

  testWidgets('a new profile cannot take a name already used', (tester) async {
    final repo = FakeRepository()
      ..organizeProfiles = const [
        OrganizeProfile(name: 'default', builtIn: true),
        OrganizeProfile(name: 'flat'),
      ];
    await _pump(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileNew),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileName),
      'flat',
    );
    await tester.pump();
    expect(find.textContaining('Edit it instead'), findsOneWidget);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileSave),
    );
    await tester.pumpAndSettle();
    expect(repo.putOrganizeProfileCalls, isEmpty);
  });

  testWidgets('the editor starts from what the profile sets itself', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizeProfiles = const [
        OrganizeProfile(
          name: 'flat',
          musicTemplate: '{title}.{ext}',
          audiobookTemplate: 'Inherited/{title}.{ext}',
          saved: OrganizeTemplates(music: '{title}.{ext}'),
        ),
      ];
    await _pump(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileOption('flat')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileEdit('flat')),
    );
    await tester.pumpAndSettle();
    TextField field(String id) => tester.widget<TextField>(
      find.descendant(
        of: find.bySemanticsIdentifier(id),
        matching: find.byType(TextField),
      ),
    );
    expect(
      field(SemanticsIds.organizeProfileMusic).controller!.text,
      '{title}.{ext}',
    );
    expect(
      field(SemanticsIds.organizeProfileAudiobook).controller!.text,
      isEmpty,
    );
    expect(
      find.text('Inherited/{title}.{ext}'),
      findsOneWidget,
      reason: 'the inherited template as the hint',
    );
  });

  testWidgets('a sample the template cannot place says so', (tester) async {
    final repo = FakeRepository()
      ..organizeProfiles = const [
        OrganizeProfile(
          name: 'flat',
          sample: OrganizeSample(
            audiobook: 'a',
            podcast: 'b',
            compilation: 'c',
          ),
        ),
      ];
    await _pump(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileOption('flat')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileEdit('flat')),
    );
    await tester.pumpAndSettle();
    expect(find.textContaining('no path for this sample'), findsOneWidget);
  });

  testWidgets('an older sample answer never replaces a newer one', (
    tester,
  ) async {
    final first = Completer<OrganizeSample>();
    final repo = FakeRepository()
      ..organizeSampleAnswer = (music) => music == '{ti'
          ? first.future
          : Future.value(
              OrganizeSample(music: music, audiobook: 'a', podcast: 'b'),
            );
    await _pump(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileNew),
    );
    await tester.pumpAndSettle();
    final music = find.bySemanticsIdentifier(SemanticsIds.organizeProfileMusic);
    await tester.enterText(music, '{ti');
    await tester.pump(const Duration(milliseconds: 400));
    await tester.enterText(music, '{title}.{ext}');
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();
    first.completeError(
      const WaxDeckApiException(
        code: 'invalid-request',
        message: 'unterminated',
        statusCode: 400,
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('Track: {title}.{ext}'), findsOneWidget);
    expect(find.text('unterminated'), findsNothing);
  });

  testWidgets('a refused save is said inside the sheet', (tester) async {
    final repo = FakeRepository()
      ..putOrganizeProfileError = const WaxDeckApiException(
        code: 'invalid-request',
        message: 'a template is at most 1024 characters',
        statusCode: 400,
      );
    await _pump(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileNew),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileName),
      'long',
    );
    await tester.pump();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileSave),
    );
    await tester.pumpAndSettle();
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.organizeProfileSheet),
        matching: find.textContaining('at most 1024 characters'),
      ),
      findsOneWidget,
    );
  });

  testWidgets('the picker names its group', (tester) async {
    final repo = FakeRepository()
      ..organizeProfiles = const [OrganizeProfile(name: 'flat')];
    await _pump(tester, repo);
    expect(find.bySemanticsLabel('Organize profile'), findsOneWidget);
  });

  testWidgets('preview renders the plan', (tester) async {
    final repo = FakeRepository();
    repo.organizePlanResult = const OrganizePlan(
      profile: 'default',
      totalActions: 2,
      actions: [
        OrganizeAction(
          itemPid: 'tr-1',
          from: '/old/a.flac',
          to: '/library/waves/a.flac',
        ),
        OrganizeAction(
          itemPid: 'tr-2',
          from: '/old/b.flac',
          to: '/library/waves/b.flac',
        ),
      ],
    );
    await _pump(tester, repo);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();

    expect(repo.previewOrganizeCalls, hasLength(1));
    expect(
      repo.previewOrganizeCalls.single.profile,
      isNull,
      reason: "each library's own profile by default",
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizePlan),
      findsOneWidget,
    );
    expect(find.text('2 planned moves'), findsOneWidget);
    expect(find.text('/old/a.flac'), findsOneWidget);
    expect(find.text('/library/waves/b.flac'), findsOneWidget);
  });

  testWidgets('apply runs at once and asks nothing', (tester) async {
    final repo = FakeRepository();
    repo.organizePlanResult = const OrganizePlan(
      profile: 'default',
      totalActions: 1,
      actions: [
        OrganizeAction(itemPid: 'tr-1', from: '/old/a.flac', to: '/new/a.flac'),
      ],
    );
    repo.organizeReportResult = const OrganizeReport(
      jobPid: 'jb-9',
      moved: 1,
      skipped: 0,
      failed: 1,
      failures: [OrganizeFailure(path: '/old/b.flac', reason: 'target exists')],
    );
    await _pump(tester, repo);

    // Apply is refused until a plan says what would move.
    expect(
      tester
          .widget<WaxButton>(
            find.ancestor(
              of: find.text('Apply'),
              matching: find.byType(WaxButton),
            ),
          )
          .onPressed,
      isNull,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    final historyReads = repo.listOrganizeHistoryCalls;
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizeApply));
    await tester.pumpAndSettle();

    expect(find.byType(AlertDialog), findsNothing);
    expect(repo.applyOrganizeCalls, hasLength(1));
    expect(repo.applyOrganizeCalls.single.profile, isNull);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeReport),
      findsOneWidget,
    );
    expect(find.text('Moved'), findsOneWidget);
    expect(find.text('/old/b.flac'), findsOneWidget);
    expect(find.text('target exists'), findsOneWidget);
    expect(repo.listOrganizeHistoryCalls, greaterThan(historyReads));
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeUndo('jb-9')),
      findsOneWidget,
      reason: 'the history lists the run with its undo',
    );
  });

  testWidgets('a second tap on apply while it runs sends nothing', (
    tester,
  ) async {
    tester.platformDispatcher.accessibilityFeaturesTestValue =
        const FakeAccessibilityFeatures(disableAnimations: true);
    addTearDown(tester.platformDispatcher.clearAccessibilityFeaturesTestValue);
    final repo = FakeRepository()
      ..applyOrganizeGate = Completer<void>()
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 1,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: '/old/a.flac', to: '/a.flac'),
        ],
      );
    await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    final apply = find.bySemanticsIdentifier(SemanticsIds.organizeApply);
    await tester.tap(apply);
    await tester.pump();
    await tester.tap(apply, warnIfMissed: false);
    await tester.pump();

    expect(repo.applyOrganizeCalls, hasLength(1));

    repo.applyOrganizeGate!.complete();
    await tester.pumpAndSettle();
    expect(repo.applyOrganizeCalls, hasLength(1));
  });

  testWidgets('the result offers undo for a run that moved files', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 1,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: '/old/a.flac', to: '/a.flac'),
        ],
      )
      ..organizeReportResult = const OrganizeReport(
        jobPid: 'jb-9',
        moved: 1,
        skipped: 0,
        failed: 0,
      )
      ..undoOrganizeResult = const OrganizeReport(
        jobPid: 'jb-10',
        moved: 4,
        skipped: 0,
        failed: 0,
      );
    await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizeApply));
    await tester.pumpAndSettle();

    final undo = find.bySemanticsIdentifier(SemanticsIds.organizeReportUndo);
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.organizeReport),
        matching: undo,
      ),
      findsOneWidget,
    );
    final reads = repo.listOrganizeHistoryCalls;
    await tester.ensureVisible(undo);
    await tester.tap(undo);
    await tester.pumpAndSettle();

    expect(find.byType(AlertDialog), findsNothing);
    expect(repo.undoOrganizeCalls, ['jb-9']);
    expect(shellMessageText(raisedMessage(tester)), '4 files moved back');
    expect(repo.listOrganizeHistoryCalls, greaterThan(reads));
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeReport),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.organizeReport),
        matching: find.text('4'),
      ),
      findsOneWidget,
      reason: 'the undo moved four',
    );
    expect(
      undo,
      findsNothing,
      reason:
          "an undo's own result offers no undo, which would move the "
          'files back again',
    );
  });

  testWidgets('the result offers no undo for a run that moved nothing', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 1,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: '/old/a.flac', to: '/a.flac'),
        ],
      )
      ..organizeReportResult = const OrganizeReport(
        jobPid: 'jb-9',
        moved: 0,
        skipped: 1,
        failed: 0,
      );
    await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizeApply));
    await tester.pumpAndSettle();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeReport),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeReportUndo),
      findsNothing,
    );
  });

  testWidgets('apply is busy until the moves answer', (tester) async {
    tester.platformDispatcher.accessibilityFeaturesTestValue =
        const FakeAccessibilityFeatures(disableAnimations: true);
    addTearDown(tester.platformDispatcher.clearAccessibilityFeaturesTestValue);
    final repo = FakeRepository()..applyOrganizeGate = Completer<void>();
    repo.organizePlanResult = const OrganizePlan(
      profile: 'default',
      totalActions: 1,
      actions: [
        OrganizeAction(
          itemPid: 'tr-1',
          from: '/old/a.flac',
          to: '/library/waves/a.flac',
        ),
      ],
    );
    await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizeApply));
    await tester.pumpAndSettle();
    await tester.pumpAndSettle();
    WaxButton apply() => tester.widget<WaxButton>(
      waxControl<WaxButton>(SemanticsIds.organizeApply),
    );
    expect(apply().busy, isTrue);

    repo.applyOrganizeGate!.complete();
    await tester.pumpAndSettle();
    expect(apply().busy, isFalse);
  });

  testWidgets('an apply answered once the screen was left says what it '
      'moved', (tester) async {
    final repo = FakeRepository()
      ..applyOrganizeGate = Completer<void>()
      ..organizeReportResult = const OrganizeReport(
        moved: 3,
        skipped: 0,
        failed: 0,
      )
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 1,
        actions: [
          OrganizeAction(
            itemPid: 'tr-1',
            from: '/old/a.flac',
            to: '/library/waves/a.flac',
          ),
        ],
      );
    final container = await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizeApply));
    await tester.pump();

    await leaveScreen(tester, container);
    repo.applyOrganizeGate!.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      '3 files moved',
    );
  });

  testWidgets('preview is busy until its dry run answers', (tester) async {
    tester.platformDispatcher.accessibilityFeaturesTestValue =
        const FakeAccessibilityFeatures(disableAnimations: true);
    addTearDown(tester.platformDispatcher.clearAccessibilityFeaturesTestValue);
    final repo = FakeRepository()..previewOrganizeGate = Completer<void>();
    await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pump();
    WaxButton preview() => tester.widget<WaxButton>(
      waxControl<WaxButton>(SemanticsIds.organizePreview),
    );
    expect(preview().busy, isTrue);

    repo.previewOrganizeGate!.complete();
    await tester.pumpAndSettle();
    expect(preview().busy, isFalse);
  });

  testWidgets('opened to preview, it plans each library at once', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizePlanResult = const OrganizePlan(
        profile: 'waxbin-native',
        totalActions: 1,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: 'a.flac', to: 'A/a.flac'),
        ],
      );
    await _pump(
      tester,
      repo,
      screen: const OrganizeScreen(previewOnOpen: true),
    );
    expect(repo.previewOrganizeCalls, hasLength(1));
    expect(repo.previewOrganizeCalls.single.profile, isNull);
    expect(repo.previewOrganizeCalls.single.itemPids, isNull);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizePlan),
      findsOneWidget,
    );
  });

  testWidgets('a dry run asked for while the profiles fail to list keeps '
      'the ask, and the retry plans and spends it', (tester) async {
    final repo = FakeRepository()
      ..organizeProfilesError = const WaxDeckApiException(
        code: 'forbidden',
        message: 'not an administrator',
        statusCode: 403,
      )
      ..organizePlanResult = const OrganizePlan(
        profile: 'waxbin-native',
        totalActions: 1,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: 'a.flac', to: 'A/a.flac'),
        ],
      );
    await _pump(tester, repo, routed: true);
    await tester.pumpAndSettle();
    // The console keeps the page when its location asks for the dry run.
    await _go(tester, WaxRoute.organizePreviewOwn);
    expect(repo.previewOrganizeCalls, isEmpty);
    expect(
      _location(tester),
      WaxRoute.organizePreviewOwn,
      reason: 'nothing planned, so a reload still asks',
    );

    repo.organizeProfilesError = null;
    await tester.tap(find.widgetWithText(WaxButton, 'Try again'));
    await tester.pumpAndSettle();

    expect(repo.previewOrganizeCalls, hasLength(1));
    expect(repo.previewOrganizeCalls.single.profile, isNull);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizePlan),
      findsOneWidget,
    );
    expect(_location(tester), WaxRoute.organize);
  });

  testWidgets('a dry run asked for over a chosen profile selects its own', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizeProfiles = const [OrganizeProfile(name: 'flat')]
      ..organizePlanResult = const OrganizePlan(
        profile: 'waxbin-native',
        totalActions: 1,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: 'a.flac', to: 'A/a.flac'),
        ],
      );
    await _pump(tester, repo, routed: true);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileOption('flat')),
    );
    await tester.pumpAndSettle();
    // The console keeps the page when its location asks for the dry run,
    // and the ask is spent in place as the dry run starts.
    await _go(tester, WaxRoute.organizePreviewOwn);
    expect(_location(tester), WaxRoute.organize);
    expect(repo.previewOrganizeCalls.single.profile, isNull);
    expect(
      tester
          .widget<WaxRadioGroup<String>>(find.byType(WaxRadioGroup<String>))
          .value,
      '',
      reason: 'the plan shown is laid out by each library\'s own profile',
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizeApply));
    await tester.pumpAndSettle();
    expect(repo.applyOrganizeCalls.single.profile, isNull);
    expect(_location(tester), WaxRoute.organize);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeReport),
      findsOneWidget,
    );
    expect(repo.previewOrganizeCalls, hasLength(1));
  });

  testWidgets('a dry run that fails keeps the profile and plan shown', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizeProfiles = const [OrganizeProfile(name: 'flat')]
      ..organizePlanResult = const OrganizePlan(
        profile: 'flat',
        totalActions: 1,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: 'a.flac', to: 'A/a.flac'),
        ],
      );
    await _pump(tester, repo, routed: true);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeProfileOption('flat')),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    // The location asks for each library's own over the kept page, and
    // that dry run fails.
    repo.previewOrganizeError = const WaxDeckApiException(
      code: 'internal',
      message: 'the catalog is closed',
    );
    await _go(tester, WaxRoute.organizePreviewOwn);
    expect(repo.previewOrganizeCalls.map((c) => c.profile), ['flat', null]);
    expect(
      tester
          .widget<WaxRadioGroup<String>>(find.byType(WaxRadioGroup<String>))
          .value,
      'flat',
      reason: 'the plan still shown is laid out by flat',
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizePlan),
      findsOneWidget,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizeApply));
    await tester.pumpAndSettle();
    expect(repo.applyOrganizeCalls.single.profile, 'flat');
  });

  testWidgets('a preview lists held moves with their reasons', (tester) async {
    final repo = FakeRepository()
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 0,
        held: 4,
        heldByCode: {
          'untagged': 1,
          'collision': 1,
          'root-unreachable': 1,
          'linked-folder': 1,
        },
        holds: [
          OrganizeHold(
            itemPid: 'tr-2',
            from: 'nameless.flac',
            code: 'untagged',
            reason: 'no artist, album artist or album to file it under',
          ),
          OrganizeHold(
            itemPid: 'tr-3',
            from: 'twin-b.flac',
            to: 'Pair/Doubles/01 Twin.flac',
            code: 'collision',
            reason: 'twin-a.flac takes Pair/Doubles/01 Twin.flac first',
          ),
          OrganizeHold(
            itemPid: 'tr-4',
            from: 'away.flac',
            to: 'Share/Away/01 Away.flac',
            code: 'root-unreachable',
            reason: 'library root /share cannot be reached',
          ),
          OrganizeHold(
            itemPid: 'tr-5',
            from: 'linked.flac',
            to: 'Classical/Linked/01 Linked.flac',
            code: 'linked-folder',
            reason: 'destination folder is reached through a link',
          ),
        ],
      );
    await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();

    final holds = find.bySemanticsIdentifier(SemanticsIds.organizeHolds);
    expect(holds, findsOneWidget);
    expect(
      find.descendant(of: holds, matching: find.text('4 moves held back')),
      findsOneWidget,
    );
    expect(
      find.text('4 files held back'),
      findsNothing,
      reason: 'the table counts them once',
    );
    final untagged = find.bySemanticsIdentifier(
      SemanticsIds.organizeHold('nameless.flac'),
    );
    expect(
      find.descendant(
        of: untagged,
        matching: find.text('No artist or album to file it under'),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: untagged,
        matching: find.text(
          'no artist, album artist or album to file it under',
        ),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(
          SemanticsIds.organizeHold('twin-b.flac'),
        ),
        matching: find.text('Another file in this run takes the destination'),
      ),
      findsOneWidget,
    );
    for (final (from, words) in [
      ('away.flac', "The library's folder is out of reach"),
      (
        'linked.flac',
        'Its folder is reached through a link, which scans do not follow',
      ),
    ]) {
      expect(
        find.descendant(
          of: find.bySemanticsIdentifier(SemanticsIds.organizeHold(from)),
          matching: find.text(words),
        ),
        findsOneWidget,
        reason: from,
      );
    }
  });

  testWidgets(
    'a preview held by a read-only server names the server, and a run held by a library names it',
    (tester) async {
      // A plan leaves a read-only library out, so its read-only holds are
      // the server's; a run's are a library's, flagged since its plan.
      final repo = FakeRepository()
        ..organizePlanResult = const OrganizePlan(
          profile: 'default',
          totalActions: 0,
          held: 1,
          heldByCode: {'read-only': 1},
          holds: [
            OrganizeHold(
              itemPid: 'tr-1',
              from: 'stray.flac',
              to: 'Nomad/Wander/01 Stray.flac',
              code: 'read-only',
              reason: 'read-only server',
            ),
          ],
        )
        ..organizeHistory = [
          OrganizeBatch(
            jobPid: 'jb-2',
            kind: 'organize',
            state: 'done',
            startedAt: DateTime.utc(2026, 7, 2, 9),
            committed: 1,
            undoable: true,
          ),
        ]
        ..undoOrganizeResult = const OrganizeReport(
          jobPid: 'jb-3',
          moved: 0,
          skipped: 0,
          held: 1,
          failed: 0,
          holds: [
            OrganizeHold(
              from: 'Nomad/Wander/01 Stray.flac',
              to: 'stray.flac',
              code: 'read-only',
              reason: 'library is read-only',
            ),
          ],
        );
      await _pump(tester, repo);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.organizePreview),
      );
      await tester.pumpAndSettle();
      final planned = find.bySemanticsIdentifier(
        SemanticsIds.organizeHold('stray.flac'),
      );
      expect(
        find.descendant(
          of: planned,
          matching: find.text('The server is read-only'),
        ),
        findsOneWidget,
      );
      expect(
        find.descendant(
          of: planned,
          matching: find.text('The library is read-only'),
        ),
        findsNothing,
      );

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.organizeUndo('jb-2')),
      );
      await tester.pumpAndSettle();
      await tester.pumpAndSettle();
      expect(
        find.descendant(
          of: find.bySemanticsIdentifier(
            SemanticsIds.organizeHold('Nomad/Wander/01 Stray.flac'),
          ),
          matching: find.text('The library is read-only'),
        ),
        findsOneWidget,
      );
    },
  );

  testWidgets('history lists runs and undo runs at once', (tester) async {
    final repo = FakeRepository()
      ..organizeHistory = [
        OrganizeBatch(
          jobPid: 'jb-2',
          kind: 'organize',
          state: 'done',
          startedAt: DateTime.utc(2026, 7, 2, 9),
          profile: 'waxbin-native',
          committed: 3,
          undoable: true,
        ),
        OrganizeBatch(
          jobPid: 'jb-1',
          kind: 'organize-undo',
          state: 'running',
          startedAt: DateTime.utc(2026, 7, 1, 9),
        ),
      ]
      ..undoOrganizeResult = const OrganizeReport(
        jobPid: 'jb-3',
        moved: 3,
        skipped: 0,
        failed: 0,
      );
    await _pump(tester, repo);

    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeHistory),
      findsOneWidget,
    );
    final run = find.bySemanticsIdentifier(
      SemanticsIds.organizeHistoryRow('jb-2'),
    );
    expect(
      find.descendant(
        of: run,
        matching: find.textContaining('Organize - 3 moved - '),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.organizeHistoryRow('jb-1')),
        matching: find.textContaining('Undo - 0 moved back - '),
      ),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeUndo('jb-1')),
      findsNothing,
      reason: 'a run still going cannot be undone',
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeUndo('jb-2')),
    );
    await tester.pumpAndSettle();
    expect(find.byType(AlertDialog), findsNothing);
    expect(repo.undoOrganizeCalls, ['jb-2']);
    expect(shellMessageText(raisedMessage(tester)), '3 files moved back');
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeReport),
      findsOneWidget,
    );
    expect(
      repo.listOrganizeHistoryCalls,
      2,
      reason: 'the history is read again',
    );
  });

  testWidgets('an apply lists the run it made in the history', (tester) async {
    final repo = FakeRepository()
      ..organizeHistory = [
        OrganizeBatch(
          jobPid: 'jb-1',
          kind: 'organize',
          state: 'done',
          startedAt: DateTime.utc(2026, 6, 30, 9),
          committed: 7,
          undoable: true,
        ),
      ]
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 1,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: 'a.flac', to: 'A/a.flac'),
        ],
      )
      ..organizeReportResult = const OrganizeReport(
        jobPid: 'jb-9',
        moved: 1,
        skipped: 0,
        failed: 0,
        dirsPruned: 2,
      );
    await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizeApply));
    await tester.pumpAndSettle();
    await tester.pumpAndSettle();

    expect(find.text('2 emptied folders removed'), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeHistoryRow('jb-9')),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeUndo('jb-9')),
      findsOneWidget,
    );
    // The run already listed keeps its own row under the new one.
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.organizeHistoryRow('jb-1')),
        matching: find.textContaining('Organize - 7 moved - '),
      ),
      findsOneWidget,
    );
  });

  testWidgets('an undo lists the files it left where they were, and why', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizeHistory = [
        OrganizeBatch(
          jobPid: 'jb-2',
          kind: 'organize',
          state: 'done',
          startedAt: DateTime.utc(2026, 7, 2, 9),
          committed: 2,
          undoable: true,
        ),
      ]
      ..undoOrganizeResult = const OrganizeReport(
        jobPid: 'jb-3',
        moved: 1,
        skipped: 0,
        held: 1,
        failed: 0,
        holds: [
          OrganizeHold(
            from: '/music/Nomad/Wander/01 Stray.flac',
            to: '/music/stray.flac',
            code: 'moved-since',
            reason: 'moved again since the organize left it at /music/x.flac',
          ),
        ],
      );
    await _pump(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeUndo('jb-2')),
    );
    await tester.pumpAndSettle();
    await tester.pumpAndSettle();

    final report = find.bySemanticsIdentifier(SemanticsIds.organizeReport);
    final hold = find.bySemanticsIdentifier(
      SemanticsIds.organizeHold('/music/Nomad/Wander/01 Stray.flac'),
    );
    expect(
      find.descendant(
        of: report,
        matching: find.bySemanticsIdentifier(SemanticsIds.organizeHolds),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: hold,
        matching: find.text('Moved again since that run'),
      ),
      findsOneWidget,
    );
  });

  testWidgets('a one-file run reads in the singular in Spanish', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizeHistory = [
        OrganizeBatch(
          jobPid: 'jb-2',
          kind: 'organize-undo',
          state: 'done',
          startedAt: DateTime.utc(2026, 7, 2, 9),
          committed: 1,
        ),
        OrganizeBatch(
          jobPid: 'jb-1',
          kind: 'organize',
          state: 'done',
          startedAt: DateTime.utc(2026, 7, 1, 9),
          committed: 1,
        ),
      ];
    await _pump(tester, repo, locale: const Locale('es'));
    expect(find.textContaining('Organizar - 1 movido - '), findsOneWidget);
    expect(find.textContaining('Deshacer - 1 devuelto - '), findsOneWidget);
  });

  testWidgets('the history is read again each time the screen opens', (
    tester,
  ) async {
    OrganizeBatch run(String pid) => OrganizeBatch(
      jobPid: pid,
      kind: 'organize',
      state: 'done',
      startedAt: DateTime.utc(2026, 7, 1, 9),
      committed: 1,
      undoable: true,
    );
    final repo = FakeRepository()..organizeHistory = [run('jb-1')];
    final container = await _pump(tester, repo);
    await leaveScreen(tester, container);
    await tester.pumpAndSettle();
    // A run made elsewhere meanwhile: a fix from Health, another session.
    repo.organizeHistory = [run('jb-2'), run('jb-1')];
    await mountApp(
      tester,
      const OrganizeScreen(),
      container: container,
      routed: false,
    );
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeHistoryRow('jb-2')),
      findsOneWidget,
    );
  });

  testWidgets('a run that ends after the screen closed is listed on return', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..applyOrganizeGate = Completer<void>()
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 1,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: 'a.flac', to: 'A/a.flac'),
        ],
      )
      ..organizeReportResult = const OrganizeReport(
        jobPid: 'jb-7',
        moved: 1,
        skipped: 0,
        failed: 0,
      );
    final container = await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizeApply));
    await tester.pump();
    await leaveScreen(tester, container);
    await tester.pumpAndSettle();
    repo.applyOrganizeGate!.complete();
    await tester.pumpAndSettle();
    await mountApp(
      tester,
      const OrganizeScreen(),
      container: container,
      routed: false,
    );
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeHistoryRow('jb-7')),
      findsOneWidget,
    );
  });

  testWidgets('with no run yet there is no history', (tester) async {
    final repo = FakeRepository();
    await _pump(tester, repo);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeHistory),
      findsNothing,
    );
    expect(repo.organizeHistoryLimits, [organizeHistoryPageSize]);
  });

  testWidgets('older runs come a page at a time, until the oldest', (
    tester,
  ) async {
    OrganizeBatch run(String pid) => OrganizeBatch(
      jobPid: pid,
      kind: 'organize',
      state: 'done',
      startedAt: DateTime.utc(2026, 7, 1, 9),
      committed: 1,
      undoable: true,
    );
    final repo = FakeRepository()
      ..organizeHistory = [run('jb-3'), run('jb-2'), run('jb-1')]
      ..organizeHistoryPageCap = 2;
    await _pump(tester, repo);
    Finder row(String pid) =>
        find.bySemanticsIdentifier(SemanticsIds.organizeHistoryRow(pid));
    expect(row('jb-3'), findsOneWidget);
    expect(row('jb-2'), findsOneWidget);
    expect(row('jb-1'), findsNothing);

    final more = find.bySemanticsIdentifier(SemanticsIds.organizeHistoryMore);
    await tester.ensureVisible(more);
    await tester.pumpAndSettle();
    await tester.tap(more);
    await tester.pumpAndSettle();
    expect(row('jb-1'), findsOneWidget);
    expect(row('jb-3'), findsOneWidget);
    expect(more, findsNothing);
    expect(repo.organizeHistoryCursors, [null, '2']);
  });

  testWidgets('a history that fails to load says why and offers to ask '
      'again, which lists it', (tester) async {
    final repo = _HistoryDown()
      ..organizeHistory = [
        OrganizeBatch(
          jobPid: 'jb-1',
          kind: 'organize',
          state: 'done',
          startedAt: DateTime.utc(2026, 7, 1, 9),
          committed: 1,
          undoable: true,
        ),
      ]
      ..firstPageError = const WaxDeckApiException(
        code: 'forbidden',
        message: 'not an administrator',
        statusCode: 403,
      );
    await _pump(tester, repo);
    final retry = find.descendant(
      of: find.bySemanticsIdentifier(SemanticsIds.organizeHistory),
      matching: find.widgetWithText(WaxButton, 'Try again'),
    );
    await tester.ensureVisible(retry);
    await tester.pumpAndSettle();
    expect(
      find.text('Your account is not allowed to do that.'),
      findsOneWidget,
    );

    repo.firstPageError = null;
    await tester.tap(retry);
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.organizeHistoryRow('jb-1')),
      findsOneWidget,
    );
  });

  testWidgets('older runs that fail to come say why, and asking again '
      'lists them', (tester) async {
    OrganizeBatch run(String pid) => OrganizeBatch(
      jobPid: pid,
      kind: 'organize',
      state: 'done',
      startedAt: DateTime.utc(2026, 7, 1, 9),
      committed: 1,
      undoable: true,
    );
    final repo = FakeRepository()
      ..organizeHistory = [run('jb-3'), run('jb-2'), run('jb-1')]
      ..organizeHistoryPageCap = 2
      ..organizeHistoryOlderError = const WaxDeckApiException(
        code: 'transport',
        message: 'connection refused',
      );
    await _pump(tester, repo);
    Finder row(String pid) =>
        find.bySemanticsIdentifier(SemanticsIds.organizeHistoryRow(pid));
    final more = find.bySemanticsIdentifier(SemanticsIds.organizeHistoryMore);
    await tester.ensureVisible(more);
    await tester.pumpAndSettle();
    await tester.tap(more);
    await tester.pumpAndSettle();

    expect(
      shellMessageText(raisedMessage(tester)),
      'Could not reach the server. Check the connection and try again.',
    );
    expect(row('jb-1'), findsNothing);
    expect(row('jb-2'), findsOneWidget);
    expect(more, findsOneWidget);

    repo.organizeHistoryOlderError = null;
    await tester.tap(more);
    await tester.pumpAndSettle();
    expect(row('jb-1'), findsOneWidget);
    expect(more, findsNothing);
    expect(repo.organizeHistoryCursors, [null, '2', '2']);
  });

  // A run has moved files when it answers, and so has its undo: the
  // paths an open item lists are read again.
  testWidgets('a run that moved files has an open read of them read again', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 1,
        actions: [
          OrganizeAction(itemPid: 'tr-1', from: '/old/a.flac', to: '/a.flac'),
        ],
      )
      ..organizeReportResult = const OrganizeReport(
        moved: 1,
        skipped: 0,
        failed: 0,
      );
    final swept = _Invalidations();
    final container = await _pump(tester, repo, observers: [swept]);
    final files = itemFilesProvider('tr-1');
    container.listen(files, (_, _) {});
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizePreview));
    await tester.pumpAndSettle();
    swept.seen.clear();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.organizeApply));
    await tester.pumpAndSettle();

    expect(repo.applyOrganizeCalls, hasLength(1));
    expect(swept.seen, contains(files));
  });

  testWidgets('an undone run has an open read of its files read again', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizeHistory = [
        OrganizeBatch(
          jobPid: 'jb-2',
          kind: 'organize',
          state: 'done',
          startedAt: DateTime.utc(2026, 7, 1, 9),
          committed: 1,
          undoable: true,
        ),
      ]
      ..undoOrganizeResult = const OrganizeReport(
        moved: 1,
        skipped: 0,
        failed: 0,
      );
    final swept = _Invalidations();
    final container = await _pump(tester, repo, observers: [swept]);
    final files = itemFilesProvider('tr-1');
    container.listen(files, (_, _) {});
    swept.seen.clear();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.organizeUndo('jb-2')),
    );
    await tester.pumpAndSettle();

    expect(repo.undoOrganizeCalls, ['jb-2']);
    expect(swept.seen, contains(files));
  });
}
