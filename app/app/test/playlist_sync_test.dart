import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/playlists/playlist_screen.dart';
import 'package:waxdeck/src/playlists/playlist_sync_controller.dart';
import 'package:waxdeck/src/playlists/playlist_sync_sheet.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/uploads/file_picker_port.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'left_page.dart';
import 'app_host.dart';
import 'fakes.dart';
import 'scroll_lane.dart';
import 'sheet_notes.dart';

const _admin = WaxDeckUser(
  id: 'us-01JZX5N8QW3F4V9T2B7KDEXAMPLE',
  username: 'admin',
  roles: ['admin'],
  canDelete: true,
);

const _plain = WaxDeckUser(
  id: 'us-01JZX5N8QW3F4V9T2B7KDPLAINER',
  username: 'sam',
  roles: ['user'],
);

final _bound = PlaylistSource(
  source: 'youtube',
  url: 'https://tube.example/playlist?list=PLbound',
  title: 'Road Tapes',
  live: true,
  mode: 'mirror',
  intervalHours: 6,
  disabled: false,
  consecutiveFailures: 0,
  lastSyncedAt: DateTime.utc(2026, 8, 20),
);

ProviderContainer _container(FakeRepository repo) => appContainer(
  repo: repo,
  extra: [
    filePickerProvider.overrideWithValue(null),
    signedInAccountProvider.overrideWith((ref) => 'us-1'),
  ],
);

/// The screen of the playlist [pid] over [container], settled.
Future<void> _pump(
  WidgetTester tester,
  String pid,
  ProviderContainer container,
) async {
  await pumpApp(
    tester,
    PlaylistScreen(pid: pid),
    container: container,
    pushed: true,
  );
}

Future<Playlist> _manualPlaylist(FakeRepository repo) =>
    repo.createPlaylist(name: 'Road Trip', kind: 'static');

Future<void> _openSheet(WidgetTester tester) async {
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
  await tester.pumpAndSettle();
  await tester.tap(
    find.bySemanticsIdentifier(SemanticsIds.playlistSyncSettings),
  );
  await tester.pumpAndSettle();
}

void main() {
  testWidgets('a playlist no longer synced has no failed sync on the bell', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    repo.playlistSources[pl.pid] = _bound;
    final container = _container(repo);
    await _pump(tester, pl.pid, container);
    keepProblems(container, ShellChannel.playlistSync, [
      '${SemanticsIds.playlistSyncSave}:${pl.pid}',
      '${SemanticsIds.playlistSyncNow}:${pl.pid}',
      '${SemanticsIds.playlistSyncPreview}:${pl.pid}',
      'past-cap:${pl.pid}',
    ]);
    await _openSheet(tester);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncUnbind),
    );
    await tester.pumpAndSettle();
    expect(repo.unbindPlaylistSourceCalls, [pl.pid]);
    expect(bellRows(container), isEmpty);
  });

  testWidgets('the sync entry is offered on an owned manual playlist only', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final manual = await _manualPlaylist(repo);
    final container = _container(repo);
    await _pump(tester, manual.pid, container);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncSettings),
      findsOneWidget,
    );
    await tester.tapAt(Offset.zero);
    await tester.pumpAndSettle();

    final smart = await repo.createPlaylist(
      name: 'Smart',
      kind: 'smart',
      rule: const SmartRule(root: RuleNode.all([])),
    );
    await _pump(tester, smart.pid, container);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncSettings),
      findsNothing,
      reason: 'a smart playlist has no membership to bind',
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportM3u),
      findsOneWidget,
      reason: 'the neighbouring rows are unchanged',
    );
  });

  testWidgets('the sheet waits for its read within a short window', (
    tester,
  ) async {
    final gate = Completer<void>();
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    )..playlistSourceGate = gate;
    await pumpApp(
      tester,
      Scaffold(
        body: Builder(
          builder: (context) => WaxButton(
            label: 'open',
            onPressed: () => unawaited(
              showPlaylistSyncSheet(context, 'pl-1', name: 'Morning'),
            ),
          ),
        ),
      ),
      container: _container(repo),
      pushed: true,
    );
    tester.view.physicalSize = const Size(360, 200);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.tap(find.text('open'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 400));

    expect(find.byType(SkeletonShapes), findsOneWidget);
    expect(tester.takeException(), isNull);
    // The form that follows is the full height of its content.
    tester.view.resetPhysicalSize();
    gate.complete();
    await tester.pumpAndSettle();
  });

  testWidgets('the sheet binds a URL with the picked mode and interval', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncSheet),
      findsOneWidget,
    );
    // Unbound: nothing to sync or unbind yet.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncNow),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncUnbind),
      findsNothing,
    );

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncUrl),
      'https://tube.example/playlist?list=PLnew',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncMode));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncModeOption('append')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncInterval),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncIntervalOption(12)),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncSave));
    await tester.pumpAndSettle();

    final call = repo.setPlaylistSourceCalls.single;
    expect(call.pid, pl.pid);
    expect(call.url, 'https://tube.example/playlist?list=PLnew');
    expect(call.mode, 'append');
    expect(call.intervalHours, 12);
    // In the sheet, which stays up over the bar.
    expectSaidIn(tester, find.byType(BottomSheet), 'Sync settings saved');
    expect(raisedMessage(tester), isNull);
    // The binding landed, so the running verbs appear.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncNow),
      findsOneWidget,
    );
  });

  testWidgets('a bind past the sync cap warns in the sheet, below it not', (
    tester,
  ) async {
    for (final (count, mode, warned) in [
      (3000, 'mirror', true),
      (3000, 'append', true),
      (1000, 'mirror', false),
    ]) {
      final repo = FakeRepository(
        sessionState: const SessionState(authenticated: true, user: _admin),
      )..statedVideoCount = count;
      final pl = await _manualPlaylist(repo);
      final container = _container(repo);
      await _pump(tester, pl.pid, container);
      await _openSheet(tester);
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistSyncUrl),
        'https://tube.example/playlist?list=PLlong',
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistSyncMode),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistSyncModeOption(mode)),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistSyncSave),
      );
      await tester.pumpAndSettle();

      final warning = AppLocalizationsEn().playlistSyncPastCap(
        mode,
        count,
        1000,
      );
      expect(
        find.text(warning),
        warned ? findsOneWidget : findsNothing,
        reason: '$count videos, $mode',
      );
      // It holds of every sync, so it outlives the sheet.
      expect(
        reportedOnBell(container),
        warned ? ['$warning\nRoad Trip: Sync from source'] : isEmpty,
      );
      expectSaidIn(tester, find.byType(BottomSheet), 'Sync settings saved');
    }
  });

  testWidgets('mirror-trash is offered only with the delete right', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _plain),
    );
    final pl = await _manualPlaylist(repo);
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncMode));
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(
        SemanticsIds.playlistSyncModeOption('mirror-trash'),
      ),
      findsNothing,
      reason: 'hidden, never disabled: the house rule for gated affordances',
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncModeOption('mirror')),
      findsOneWidget,
    );
  });

  testWidgets('the arm takes no press while a preview is running', (
    tester,
  ) async {
    final gate = Completer<void>();
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    )..previewPlaylistSyncGate = gate;
    final pl = await _manualPlaylist(repo);
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncUrl),
      'https://tube.example/playlist?list=PLx',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncPreview),
    );
    await tester.pump();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncArmOption('matched')),
    );
    await tester.pump();
    // Still the live arm: the press was refused, not just ignored.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncUrl),
      findsOneWidget,
    );
    expect(
      tester.getSemantics(
        find.bySemanticsIdentifier(
          SemanticsIds.playlistSyncArmOption('matched'),
        ),
      ),
      isSemantics(hasEnabledState: true, isEnabled: false),
    );

    gate.complete();
    await tester.pumpAndSettle();
  });

  testWidgets('preview dry-runs and reports what a sync would do', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    repo.playlistSyncPreview = const PlaylistSyncPreview(
      entries: 5,
      wouldAdd: 2,
      wouldDownload: 3,
      wouldRemove: 0,
      wouldTrash: 0,
      pending: 0,
      unavailable: 1,
      missing: 0,
    );
    final pl = await _manualPlaylist(repo);
    repo.playlistSources[pl.pid] = _bound;
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncPreview),
    );
    await tester.pumpAndSettle();

    expect(repo.previewPlaylistSyncCalls.single.mode, 'mirror');
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncPreviewDialog),
      findsOneWidget,
    );
    expect(find.text('2 tracks would join the list'), findsOneWidget);
    expect(find.text('3 new entries would be downloaded'), findsOneWidget);
    expect(find.text('1 entry is unavailable at the source'), findsOneWidget);
    // Nothing was stored by a dry run.
    expect(repo.setPlaylistSourceCalls, isEmpty);
  });

  testWidgets('sync now queues a run and unbind removes the binding', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    repo.playlistSources[pl.pid] = _bound;
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncNow));
    await tester.pumpAndSettle();
    expect(repo.syncPlaylistSourceCalls, [pl.pid]);
    expectSaidIn(tester, find.byType(BottomSheet), 'Sync started');

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncUnbind),
    );
    await tester.pumpAndSettle();
    expect(repo.unbindPlaylistSourceCalls, [pl.pid]);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncSheet),
      findsNothing,
      reason: 'unbinding closes the sheet',
    );
  });

  // A toast would sit under the sheet, which stays open.
  testWidgets('a refused sync is said inside the sheet', (tester) async {
    final repo =
        FakeRepository(
            sessionState: const SessionState(authenticated: true, user: _admin),
          )
          ..playlistSyncError = const WaxDeckApiException(
            code: 'not-found',
            message: 'no binding',
            statusCode: 404,
          );
    final pl = await _manualPlaylist(repo);
    repo.playlistSources[pl.pid] = _bound;
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncNow));
    await tester.pumpAndSettle();
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.playlistSyncSheet),
        matching: find.text('That is not here any more.'),
      ),
      findsOneWidget,
    );
  });

  testWidgets('a sync refused once its sheet is dismissed is said in the '
      'shell', (tester) async {
    final gate = Completer<void>();
    final repo =
        FakeRepository(
            sessionState: const SessionState(authenticated: true, user: _admin),
          )
          ..playlistSyncError = const WaxDeckApiException(
            code: 'not-found',
            message: 'no binding',
            statusCode: 404,
          )
          ..syncPlaylistSourceGate = gate;
    final pl = await _manualPlaylist(repo);
    repo.playlistSources[pl.pid] = _bound;
    final container = _container(repo);
    await _pump(tester, pl.pid, container);
    await _openSheet(tester);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncNow));
    await tester.pump();

    // Answered while the sheet is on its way out, still mounted.
    await tester.tapAt(const Offset(4, 4));
    await tester.pump();
    gate.complete();
    await tester.pumpAndSettle();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncSheet),
      findsNothing,
    );
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'That is not here any more.',
    );
  });

  testWidgets('a bound playlist wears a sync chip; an unbound one does not', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    repo.playlistSources[pl.pid] = _bound;
    final container = _container(repo);
    await _pump(tester, pl.pid, container);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncChip),
      findsOneWidget,
    );
    expect(find.text('Synced'), findsOneWidget);

    final other = await repo.createPlaylist(name: 'Plain', kind: 'static');
    await _pump(tester, other.pid, container);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncChip),
      findsNothing,
    );
  });

  testWidgets('a never-run binding says scheduled, not synced', (tester) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    repo.playlistSources[pl.pid] = const PlaylistSource(
      source: 'youtube',
      url: 'https://tube.example/playlist?list=PLbound',
      live: true,
      mode: 'mirror',
      intervalHours: 6,
      disabled: false,
      consecutiveFailures: 0,
    );
    await _pump(tester, pl.pid, _container(repo));
    expect(find.text('Sync scheduled'), findsOneWidget);
    expect(
      find.text('Synced'),
      findsNothing,
      reason: 'synced is a claim about a run that never happened',
    );
  });

  testWidgets('a never-run matched binding says matched, not scheduled', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    // What the import dialog's keep-matched switch stores: an export,
    // no URL, no interval - and so no schedule for anyone to wait on.
    repo.playlistSources[pl.pid] = const PlaylistSource(
      source: 'spotify',
      live: false,
      mode: 'mirror',
      refCount: 12,
      disabled: false,
      consecutiveFailures: 0,
    );
    await _pump(tester, pl.pid, _container(repo));
    expect(find.text('Matched'), findsOneWidget);
    expect(
      find.text('Sync scheduled'),
      findsNothing,
      reason: 'a matched export has no schedule to be waiting for',
    );
  });

  testWidgets('the sheet frames the failure and reads out the last run', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    repo.playlistSources[pl.pid] = PlaylistSource(
      source: 'youtube',
      url: 'https://tube.example/playlist?list=PLbound',
      live: true,
      mode: 'mirror',
      intervalHours: 6,
      disabled: false,
      consecutiveFailures: 1,
      lastError: 'the tube is down',
      lastSyncedAt: DateTime.utc(2026, 8, 20),
      lastRun: const PlaylistSyncCounts(
        added: 3,
        removed: 1,
        trashed: 0,
        queued: 0,
        unavailable: 0,
        missing: 0,
      ),
    );
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);
    expect(find.text('The last sync failed: the tube is down'), findsOneWidget);
    expect(find.text('Last sync: 3 added, 1 removed'), findsOneWidget);
  });

  testWidgets('saving an empty URL is refused, not bound', (tester) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncSave));
    await tester.pumpAndSettle();
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.playlistSyncSheet),
        matching: find.text('bind a url or a source export'),
      ),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncNow),
      findsNothing,
      reason: 'the refusal must not leave a bound-looking sheet',
    );
  });

  testWidgets('a failing binding says so on the chip', (tester) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    repo.playlistSources[pl.pid] = const PlaylistSource(
      source: 'youtube',
      url: 'https://tube.example/playlist?list=PLbound',
      live: true,
      mode: 'mirror',
      intervalHours: 6,
      disabled: false,
      consecutiveFailures: 2,
      lastError: 'the tube is down',
    );
    await _pump(tester, pl.pid, _container(repo));
    expect(find.text('Sync failing'), findsOneWidget);
  });

  testWidgets('an unbound sheet offers both arms and binds an export', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);

    // The live arm is the default, so the URL field is what is drawn.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncUrl),
      findsOneWidget,
    );
    expect(find.byType(WaxSegmented), findsOneWidget);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncArmOption('matched')),
    );
    await tester.pumpAndSettle();

    // The matched arm swaps the URL for a source and a paste box, and
    // takes no interval.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncUrl),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncInterval),
      findsNothing,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncSource),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncSourceOption('text')),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncPayload),
      'Salt Harbour - The Bree Trio',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncSave));
    await tester.pumpAndSettle();

    final call = repo.setPlaylistSourceCalls.single;
    expect(call.source, 'text');
    expect(call.payload, 'Salt Harbour - The Bree Trio');
    expect(call.url, isNull);
    expect(call.intervalHours, isNull);
  });

  /// An unbound playlist's sheet, opened in a window of [size].
  Future<FakeRepository> openUnbound(
    WidgetTester tester, {
    required Size size,
  }) async {
    tester.view.physicalSize = size;
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);
    return repo;
  }

  Finder arm(String name) =>
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncArmOption(name));

  testWidgets('changing arm does not move the toggle', (tester) async {
    await openUnbound(tester, size: const Size(1280, 900));
    final toggle = find.byType(WaxSegmented);
    final at = tester.getRect(toggle);
    for (final name in ['matched', 'live']) {
      await tester.tap(arm(name));
      await tester.pumpAndSettle();
      expect(tester.getRect(toggle), at, reason: name);
    }
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

  testWidgets('matched fits over a keyboard', (tester) async {
    await openUnbound(tester, size: const Size(390, 700));
    await tester.tap(arm('matched'));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncSource),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(
        SemanticsIds.playlistSyncSourceOption('portable'),
      ),
    );
    await tester.pumpAndSettle();
    tester.view.viewInsets = const FakeViewPadding(bottom: 336);
    await tester.pumpAndSettle();
    expect(tester.takeException(), isNull);

    final payload = find.bySemanticsIdentifier(
      SemanticsIds.playlistSyncPayload,
    );
    await tester.ensureVisible(payload);
    await tester.pumpAndSettle();
    expect(payload.hitTestable(), findsOneWidget);
    expect(tester.getRect(payload).bottom, lessThanOrEqualTo(700 - 336));
    await tester.enterText(payload, 'not a playlist');

    // What was refused is said at the top, and read there.
    final save = find.bySemanticsIdentifier(SemanticsIds.playlistSyncSave);
    await tester.ensureVisible(save);
    await tester.pumpAndSettle();
    await tester.tap(save);
    await tester.pumpAndSettle();
    expect(
      find.text(AppLocalizationsEn().playlistImportNotJson).hitTestable(),
      findsOneWidget,
    );
  });

  testWidgets('the sheet and its preview keep clear of the scrollbar', (
    tester,
  ) async {
    final repo = await openUnbound(tester, size: const Size(1280, 600));
    expectScrollLanesClear(tester, 'live');
    await tester.tap(arm('matched'));
    await tester.pumpAndSettle();
    expectScrollLanesClear(tester, 'matched');

    repo.playlistSyncPreview = PlaylistSyncPreview(
      entries: 30,
      wouldAdd: 2,
      wouldDownload: 3,
      wouldRemove: 1,
      wouldTrash: 1,
      pending: 1,
      unavailable: 1,
      missing: 8,
      misses: [
        for (var i = 0; i < 8; i++)
          PlaylistImportMiss(title: 'Lost Song $i', artist: 'The Bree Trio'),
      ],
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncPreview),
    );
    await tester.pumpAndSettle();
    expectScrollLanesClear(tester, 'the preview');

    // As many lines as it has, on a phone on its side.
    tester.view.physicalSize = const Size(844, 390);
    await tester.pumpAndSettle();
    expect(tester.takeException(), isNull);
    await tester.ensureVisible(find.text('The Bree Trio - Lost Song 7'));
    await tester.pumpAndSettle();
    expect(
      find.text('The Bree Trio - Lost Song 7').hitTestable(),
      findsOneWidget,
    );
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

  testWidgets('a matched binding offers no mirror-trash and no interval', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    repo.playlistSources[pl.pid] = const PlaylistSource(
      source: 'text',
      live: false,
      mode: 'append',
      refCount: 12,
      disabled: false,
      consecutiveFailures: 0,
    );
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);

    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncInterval),
      findsNothing,
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncMode));
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(
        SemanticsIds.playlistSyncModeOption('mirror-trash'),
      ),
      findsNothing,
      reason: 'a matched binding downloads nothing, so it trashes nothing',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncModeOption('mirror')),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncSave));
    await tester.pumpAndSettle();

    // Settings only: the export is not resent, because the sheet was
    // never handed one - and the refs survive on the server because of
    // it. No interval either: the fake refuses one on a matched
    // binding, as the endpoint does.
    final call = repo.setPlaylistSourceCalls.single;
    expect(call.mode, 'mirror');
    expect(call.source, isNull);
    expect(call.payload, isNull);
    expect(call.url, isNull);
    expect(call.intervalHours, isNull);
    expect(repo.playlistSources[pl.pid]?.refCount, 12);
  });

  testWidgets('a binding that lands under an open sheet is what Save sends', (
    tester,
  ) async {
    // The sheet opened unbound, so its arm is the choice above the
    // form; the binding arrives underneath from somewhere else (the
    // import dialog's keep-matched switch, another device). A sheet
    // that kept believing its own arm would go on sending an interval
    // and stay refused until it was closed and reopened.
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    final container = _container(repo);
    await _pump(tester, pl.pid, container);
    await _openSheet(tester);

    repo.playlistSources[pl.pid] = const PlaylistSource(
      source: 'text',
      live: false,
      mode: 'append',
      refCount: 4,
      disabled: false,
      consecutiveFailures: 0,
    );
    container.invalidate(playlistSyncProvider(pl.pid));
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncSave));
    await tester.pumpAndSettle();

    final call = repo.setPlaylistSourceCalls.single;
    expect(call.url, isNull);
    expect(call.intervalHours, isNull, reason: 'a matched binding takes none');
    expectSaidIn(tester, find.byType(BottomSheet), 'Sync settings saved');
  });

  testWidgets('clearing the URL is a refused rebind, not a settings save', (
    tester,
  ) async {
    // The trap the wire's absent-versus-empty rule closes: a blank URL
    // reads as "names no source" if the server looks at the value, so
    // the binding somebody was replacing would survive under a 200.
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    repo.playlistSources[pl.pid] = _bound;
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncUrl),
      '',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncSave));
    await tester.pumpAndSettle();

    // Sent as a bind with a blank url, and refused as one.
    expect(repo.setPlaylistSourceCalls.single.url, '');
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.playlistSyncSheet),
        matching: find.text('bind a url or a source export'),
      ),
      findsOneWidget,
    );
    // The stored binding is untouched.
    expect(repo.playlistSources[pl.pid]?.url, _bound.url);
  });

  testWidgets('a failed binding read offers a retry rather than a form', (
    tester,
  ) async {
    // The provider does not retry, so a non-404 read failure is final.
    // Drawing the unbound form over it would put a Save in front of a
    // binding this sheet never saw, and settings-only is exactly the
    // body that would rewrite it.
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    repo.playlistSourceReadError = const WaxDeckApiException(
      statusCode: 503,
      code: 'catalog-maintenance',
      message: 'the catalog is busy',
    );
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);

    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncSave),
      findsNothing,
    );
    expect(find.text('Try again'), findsOneWidget);
    expect(repo.setPlaylistSourceCalls, isEmpty);
  });

  testWidgets('a bound live sheet saves settings until the URL is edited', (
    tester,
  ) async {
    final repo = FakeRepository(
      sessionState: const SessionState(authenticated: true, user: _admin),
    );
    final pl = await _manualPlaylist(repo);
    repo.playlistSources[pl.pid] = _bound;
    await _pump(tester, pl.pid, _container(repo));
    await _openSheet(tester);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncInterval),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncIntervalOption(12)),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncSave));
    await tester.pumpAndSettle();

    // The URL still reads what it was seeded with, so this is a
    // settings-only save and the server is spared the probe.
    expect(repo.setPlaylistSourceCalls.single.url, isNull);
    expect(repo.setPlaylistSourceCalls.single.intervalHours, 12);

    // Typing a different URL makes the next save a rebind.
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistSyncUrl),
      'https://tube.example/playlist?list=PLother',
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSyncSave));
    await tester.pumpAndSettle();

    expect(
      repo.setPlaylistSourceCalls.last.url,
      'https://tube.example/playlist?list=PLother',
    );
  });
}
