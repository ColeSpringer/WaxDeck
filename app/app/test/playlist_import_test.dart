import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/playlists/playlist_actions.dart';
import 'package:waxdeck/src/playlists/playlist_import.dart';
import 'package:waxdeck/src/playlists/playlist_screen.dart';
import 'package:waxdeck/src/playlists/playlists_screen.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'bundled_type.dart';
import 'dialog_surface.dart';
import 'fakes.dart';
import 'scroll_lane.dart';
import 'wax_finders.dart';

const _track = ItemSummary(
  pid: 'tr-01JZX5N8QW3F4V9T2B7KD3M9R6',
  mediaType: MediaType.music,
  title: 'Prancing Pony Blues',
  artist: 'The Bree Trio',
  durationMs: 214000,
);

/// Mounts [screen] pushed over [repo] and settles.
Future<void> _pump(WidgetTester tester, FakeRepository repo, Widget screen) =>
    pumpApp(tester, screen, container: appContainer(repo: repo), pushed: true);

/// Opens the import menu and picks [source].
Future<void> _openImport(
  WidgetTester tester,
  PlaylistImportSource source,
) async {
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistImport));
  await tester.pumpAndSettle();
  // By its label: the centre of a row's identifier node is not always on
  // the widget that takes the tap.
  await tester.tap(find.text(source.labelOf(AppLocalizationsEn())));
  await tester.pumpAndSettle();
}

void main() {
  testWidgets('imports a Spotify CSV and shows the missing report', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track])
      ..playlistImportResult = const PlaylistImportResult(
        playlistPid: 'pl-01JZX5N8QW3F4V9T2B7KDNEW01',
        name: 'Roadtrip',
        requested: 3,
        resolved: 2,
        missing: [
          PlaylistImportMiss(artist: 'The Cardinal Waves', title: 'Neon'),
        ],
        rungs: ResolveRungCounts(
          essence: 0,
          strongId: 1,
          fingerprint: 0,
          descriptive: 1,
        ),
      );
    await _pump(tester, repo, const PlaylistsScreen());

    await _openImport(tester, PlaylistImportSource.spotify);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportName),
      'Roadtrip',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      'Track Name,Artist Name\nNeon,The Cardinal Waves\n',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
    );
    await tester.pumpAndSettle();

    expect(repo.importPlaylistCalls, hasLength(1));
    final call = repo.importPlaylistCalls.single;
    expect(call.source, 'spotify');
    expect(call.name, 'Roadtrip');
    expect(call.payload, contains('Neon,The Cardinal Waves'));

    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportReport),
      findsOneWidget,
    );
    expect(
      find.text('Created "Roadtrip" with 2 of 3 entries.'),
      findsOneWidget,
    );
    expect(find.text('The Cardinal Waves - Neon'), findsOneWidget);
    // Kept beside the report too, which takes the entry with no match with
    // it as it closes.
    expect(
      shellMessageText(raisedMessage(tester)),
      'Import finished: 2 of 3 entries matched',
    );
  });

  testWidgets('imports with no name are kept apart, each under the playlist '
      'it made', (tester) async {
    PlaylistImportResult made(String pid, String name, {bool whole = false}) =>
        PlaylistImportResult(
          playlistPid: pid,
          name: name,
          requested: 2,
          resolved: whole ? 2 : 1,
          missing: [
            if (!whole)
              const PlaylistImportMiss(artist: 'The Bree Trio', title: 'Gone'),
          ],
          rungs: const ResolveRungCounts(
            essence: 0,
            strongId: 0,
            fingerprint: 0,
            descriptive: 1,
          ),
        );
    final repo = FakeRepository(items: const [_track]);
    final container = appContainer(
      repo: repo,
      extra: [signedInAccountProvider.overrideWith((ref) => 'us-1')],
    );
    await pumpApp(
      tester,
      const PlaylistsScreen(),
      container: container,
      pushed: true,
    );
    Future<void> import(PlaylistImportResult result, String payload) async {
      repo.playlistImportResult = result;
      await _openImport(tester, PlaylistImportSource.spotify);
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
        payload,
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text('Close'));
      await tester.pumpAndSettle();
    }

    const said = 'Import finished: 1 of 2 entries matched';
    await import(made('pl-1', 'Spotify import'), 'Track Name\nGone\n');
    expect(reportedOnBell(container), [
      '$said\nSpotify import\nThe Bree Trio - Gone',
    ]);
    await import(
      made('pl-2', 'Another import', whole: true),
      'Track Name\nKept\n',
    );
    expect(reportedOnBell(container), hasLength(1), reason: 'the first one');
    await import(made('pl-3', 'A third'), 'Track Name\nOther\n');
    expect(reportedOnBell(container), hasLength(2));
  });

  /// The text import run on [repo] with the server holding it, the
  /// dialog still up: two of its three entries will have matched.
  Future<void> importHeld(WidgetTester tester, FakeRepository repo) async {
    repo.playlistImportResult = const PlaylistImportResult(
      playlistPid: 'pl-01JZX5N8QW3F4V9T2B7KDNEW01',
      name: 'Roadtrip',
      requested: 3,
      resolved: 2,
      missing: [
        PlaylistImportMiss(artist: 'The Cardinal Waves', title: 'Neon'),
      ],
      rungs: ResolveRungCounts(
        essence: 0,
        strongId: 1,
        fingerprint: 0,
        descriptive: 1,
      ),
    );
    await _pump(tester, repo, const PlaylistsScreen());
    await _openImport(tester, PlaylistImportSource.text);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      'Nobody - Nothing\n',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
    );
    await tester.pump();
  }

  /// The report is not up, and the shell offers it; taken, it opens.
  Future<void> offeredThenOpened(WidgetTester tester) async {
    final report = find.bySemanticsIdentifier(
      SemanticsIds.playlistImportReport,
    );
    expect(report, findsNothing, reason: 'not opened over where they went');
    final offer = raisedMessage(tester);
    expect(shellMessageText(offer), 'Import finished: 2 of 3 entries matched');
    expect(offer?.actionLabelIn(AppLocalizationsEn()), 'Open');
    await pressRaisedAction(tester);
    expect(report, findsOneWidget);
    expect(
      find.text('Created "Roadtrip" with 2 of 3 entries.'),
      findsOneWidget,
    );
  }

  testWidgets('an import dismissed as it lands leaves the screen underneath, '
      'and its report is offered there', (tester) async {
    // Answered while the dialog is on its way out, still mounted: the
    // visitor has left it, so the report waits on them.
    final gate = Completer<void>();
    final repo = FakeRepository(items: const [_track])
      ..importPlaylistGate = gate;
    await importHeld(tester, repo);
    await tester.tapAt(const Offset(4, 4));
    await tester.pump();
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(find.byType(PlaylistsScreen), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      findsNothing,
    );
    expect(repo.importPlaylistCalls, hasLength(1));
    await offeredThenOpened(tester);
    expect(find.byType(PlaylistsScreen), findsOneWidget);
  });

  for (final gone in <bool>[false, true]) {
    testWidgets('an import dismissed while it runs, then refused, is said in '
        'the shell ${gone ? 'once the dialog has gone' : 'as it leaves'}', (
      tester,
    ) async {
      final gate = Completer<void>();
      final repo = FakeRepository(items: const [_track])
        ..importPlaylistGate = gate
        ..importPlaylistError = const WaxDeckApiException(
          code: 'invalid-request',
          message: 'line 1 is not "Artist - Title"',
        );
      await importHeld(tester, repo);
      await tester.tapAt(const Offset(4, 4));
      if (gone) {
        await tester.pumpAndSettle();
      } else {
        await tester.pump();
      }
      gate.complete();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(find.byType(PlaylistsScreen), findsOneWidget);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
        findsNothing,
      );
      expect(
        shellMessageText(raisedMessage(tester)),
        'line 1 is not "Artist - Title"',
      );
    });
  }

  testWidgets('an import that lands once the visitor has left its screen '
      'offers its report where they are, and opens it there', (tester) async {
    final gate = Completer<void>();
    final repo = FakeRepository(items: const [_track])
      ..importPlaylistGate = gate;
    await importHeld(tester, repo);
    await tester.tapAt(const Offset(4, 4));
    await tester.pumpAndSettle();
    Navigator.of(tester.element(find.byType(PlaylistsScreen))).pop();
    await tester.pumpAndSettle();
    expect(find.byType(PlaylistsScreen), findsNothing);

    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.importPlaylistCalls, hasLength(1));
    await offeredThenOpened(tester);
    expect(find.byType(PlaylistsScreen), findsNothing);
  });

  testWidgets('an import that lands once something was opened over its '
      'dialog leaves that up, and offers its report', (tester) async {
    final gate = Completer<void>();
    final repo = FakeRepository(items: const [_track])
      ..importPlaylistGate = gate;
    await importHeld(tester, repo);
    unawaited(
      showDialog<void>(
        context: tester.element(find.byType(PlaylistsScreen)),
        builder: (_) => const Text('Over it'),
      ),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 500));

    gate.complete();
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 500));

    expect(tester.takeException(), isNull);
    expect(find.text('Over it'), findsOneWidget, reason: 'it stays');
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      findsNothing,
      reason: 'done with, taken out from under it',
    );
    Navigator.of(tester.element(find.text('Over it'))).pop();
    await tester.pumpAndSettle();
    await offeredThenOpened(tester);
  });

  testWidgets('a fully unmatched import reports no playlist', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    // The fake derives an empty result: nothing resolved, no playlist.
    await _pump(tester, repo, const PlaylistsScreen());

    await _openImport(tester, PlaylistImportSource.text);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      'Nobody - Nothing\n',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
    );
    await tester.pumpAndSettle();

    expect(repo.importPlaylistCalls.single.source, 'text');
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportReport),
      findsOneWidget,
    );
    expect(find.textContaining('no playlist'), findsOneWidget);
  });

  testWidgets('the M3U source still rides the M3U endpoint', (tester) async {
    final repo = FakeRepository(items: const [_track])
      ..importMatched = 1
      ..importUnmatched = 0;
    await _pump(tester, repo, const PlaylistsScreen());

    await _openImport(tester, PlaylistImportSource.m3u);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportName),
      'From M3U',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      '#EXTM3U\n/music/pony.flac\n',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistM3uCheck));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistM3uImport),
    );
    await tester.pumpAndSettle();

    expect(repo.importedM3uContents, hasLength(1));
    expect(repo.importPlaylistCalls, isEmpty);
  });

  testWidgets('an M3U import without a name says so and asks again', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    await _pump(tester, repo, const PlaylistsScreen());

    await _openImport(tester, PlaylistImportSource.m3u);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      '#EXTM3U\n/music/pony.flac\n',
    );
    // The check needs no name; the import it leads to does.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistM3uCheck));
    await tester.pumpAndSettle();
    expect(repo.previewedM3uContents, hasLength(1));
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistM3uImport),
    );
    await tester.pumpAndSettle();

    // Said inside the dialog, which stays open: a snackbar would render
    // on the scaffold behind the modal route.
    expect(
      find.text('An M3U import needs a name for the playlist.'),
      findsOneWidget,
    );
    expect(repo.importedM3uContents, isEmpty);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistM3uPreview),
      findsOneWidget,
    );
  });

  testWidgets('export portable copies the refs JSON', (tester) async {
    final repo = FakeRepository(items: const [_track])
      ..portableExport = const PortablePlaylist(
        name: 'Road Trip',
        refs: [
          PortableRef(
            kind: 'track',
            title: 'Prancing Pony Blues',
            artist: 'The Bree Trio',
            durationMs: 214000,
          ),
        ],
      );
    final created = await repo.createPlaylist(
      name: 'Road Trip',
      kind: 'static',
      itemPids: [_track.pid],
    );
    final copied = <String>[];
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async {
        if (call.method == 'Clipboard.setData') {
          copied.add(
            (call.arguments as Map<Object?, Object?>)['text']! as String,
          );
        }
        return null;
      },
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportPortable),
    );
    await tester.pumpAndSettle();

    expect(repo.exportedPortablePids, [created.pid]);
    expect(copied.single, contains('"name":"Road Trip"'));
    expect(copied.single, contains('"title":"Prancing Pony Blues"'));
    expect(copied.single, contains('"kind":"track"'));
    expect(shellMessageText(raisedMessage(tester)), 'Portable playlist copied');
  });

  testWidgets('imports a portable JSON export through the refs source', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track])
      ..playlistImportResult = const PlaylistImportResult(
        playlistPid: 'pl-01JZX5N8QW3F4V9T2B7KDNEW02',
        name: 'From Elsewhere',
        requested: 1,
        resolved: 1,
        missing: [],
        rungs: ResolveRungCounts(
          essence: 1,
          strongId: 0,
          fingerprint: 0,
          descriptive: 0,
        ),
      );
    await _pump(tester, repo, const PlaylistsScreen());

    await _openImport(tester, PlaylistImportSource.portable);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      '{"name":"From Elsewhere","refs":[{"kind":"track","essence":"abc",'
      '"title":"Neon","artist":"The Cardinal Waves","durationMs":180000}]}',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
    );
    await tester.pumpAndSettle();

    // The pasted JSON became structured refs, never a payload, and the
    // export's own name rode along.
    expect(repo.importPlaylistCalls, hasLength(1));
    final call = repo.importPlaylistCalls.single;
    expect(call.source, 'portable');
    expect(call.name, 'From Elsewhere');
    expect(call.payload, isNull);
    expect(call.refs, hasLength(1));
    expect(call.refs!.single.title, 'Neon');
    expect(call.refs!.single.essence, 'abc');
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportReport),
      findsOneWidget,
    );
  });

  testWidgets('rejects garbage in the portable source with a message', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    await _pump(tester, repo, const PlaylistsScreen());

    await _openImport(tester, PlaylistImportSource.portable);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      'not json at all',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
    );
    await tester.pumpAndSettle();

    expect(repo.importPlaylistCalls, isEmpty);
    expect(find.text('This is not the copied portable JSON'), findsOneWidget);
  });

  testWidgets('the keep-matched switch is offered for every bindable source', (
    tester,
  ) async {
    final l10n = await AppLocalizations.delegate.load(const Locale('en'));
    final repo = FakeRepository(items: const [_track]);
    await _pump(tester, repo, const PlaylistsScreen());

    // M3U is not in the binding's source enum, so there is nothing to
    // keep it matched to.
    await _openImport(tester, PlaylistImportSource.m3u);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportKeepMatched),
      findsNothing,
    );
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();

    // Spelled out rather than read back off `canBind`, which is the
    // predicate the widget itself branches on: derived, this test
    // would pass a wrong answer as readily as the right one. It is
    // the binding's own source enum, minus m3u.
    for (final source in const [
      PlaylistImportSource.spotify,
      PlaylistImportSource.applemusic,
      PlaylistImportSource.ytmusic,
      PlaylistImportSource.csv,
      PlaylistImportSource.text,
      PlaylistImportSource.portable,
    ]) {
      await _openImport(tester, source);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportKeepMatched),
        findsOneWidget,
        reason: '${source.wire} can be bound',
      );
      // The dialog is the source's own, so the switch found above
      // belongs to this one and not to a stale one left open.
      expect(find.text('Import from ${source.labelOf(l10n)}'), findsOneWidget);
      // A data loss the label hides: printed under it, not a tip.
      expect(
        find.text('Tracks added by hand are removed on re-match'),
        findsOneWidget,
      );
      expect(infoTipHolding(l10n.playlistImportKeepMatchedHelp), findsNothing);
      await tester.tap(find.text('Cancel'));
      await tester.pumpAndSettle();
    }
  });

  testWidgets('keeping it matched binds the export it just imported', (
    tester,
  ) async {
    const payload = 'Track Name,Artist Name\nNeon,The Cardinal Waves\n';
    final repo = FakeRepository(items: const [_track])
      ..playlistImportResult = const PlaylistImportResult(
        playlistPid: 'pl-01JZX5N8QW3F4V9T2B7KDNEW03',
        name: 'Roadtrip',
        requested: 1,
        resolved: 1,
        missing: [],
        rungs: ResolveRungCounts(
          essence: 0,
          strongId: 1,
          fingerprint: 0,
          descriptive: 0,
        ),
      );
    await _pump(tester, repo, const PlaylistsScreen());

    await _openImport(tester, PlaylistImportSource.spotify);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      payload,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportKeepMatched),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
    );
    await tester.pumpAndSettle();

    // The binding is the export, byte for byte, against the pid the
    // import just minted - and mirror, because the playlist is that
    // export rather than a copy of it.
    expect(repo.setPlaylistSourceCalls, hasLength(1));
    final bind = repo.setPlaylistSourceCalls.single;
    expect(bind.pid, 'pl-01JZX5N8QW3F4V9T2B7KDNEW03');
    expect(bind.mode, 'mirror');
    expect(bind.source, 'spotify');
    expect(bind.payload, payload);
    expect(bind.refs, isNull);
    expect(bind.url, isNull);
    expect(bind.intervalHours, isNull);
    expect(find.text('Kept matched to this export.'), findsOneWidget);
  });

  testWidgets('a portable import binds the refs it parsed, not the paste', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track])
      ..playlistImportResult = const PlaylistImportResult(
        playlistPid: 'pl-01JZX5N8QW3F4V9T2B7KDNEW04',
        name: 'From Elsewhere',
        requested: 1,
        resolved: 1,
        missing: [],
        rungs: ResolveRungCounts(
          essence: 1,
          strongId: 0,
          fingerprint: 0,
          descriptive: 0,
        ),
      );
    await _pump(tester, repo, const PlaylistsScreen());

    await _openImport(tester, PlaylistImportSource.portable);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      '{"name":"From Elsewhere","refs":[{"kind":"track","essence":"abc",'
      '"title":"Neon","artist":"The Cardinal Waves"}]}',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportKeepMatched),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
    );
    await tester.pumpAndSettle();

    final bind = repo.setPlaylistSourceCalls.single;
    expect(bind.source, 'portable');
    expect(bind.payload, isNull);
    expect(bind.refs, hasLength(1));
    expect(bind.refs!.single.essence, 'abc');
    // The same ref object the import was given, which is the only
    // assertion that can tell the parse apart from a second parse of
    // the same paste: PortableRef carries no value equality, so
    // identity here is identity.
    expect(
      identical(
        bind.refs!.single,
        repo.importPlaylistCalls.single.refs!.single,
      ),
      isTrue,
    );
  });

  testWidgets('a refused binding is reported and the import still lands', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track])
      ..playlistImportResult = const PlaylistImportResult(
        playlistPid: 'pl-01JZX5N8QW3F4V9T2B7KDNEW05',
        name: 'Roadtrip',
        requested: 1,
        resolved: 1,
        missing: [],
        rungs: ResolveRungCounts(
          essence: 0,
          strongId: 1,
          fingerprint: 0,
          descriptive: 0,
        ),
      )
      ..playlistSourceError = const WaxDeckApiException(
        statusCode: 400,
        code: 'invalid-request',
        message: 'a matched source takes append or mirror',
      );
    await _pump(tester, repo, const PlaylistsScreen());

    await _openImport(tester, PlaylistImportSource.text);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      'The Bree Trio - Prancing Pony Blues\n',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportKeepMatched),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
    );
    await tester.pumpAndSettle();

    // The paste box is gone and the report is up: the playlist was made,
    // and only the binding failed - in the server's own words.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportReport),
      findsOneWidget,
    );
    expect(
      find.text(
        'The playlist was created, but keeping it matched to the export '
        'failed: a matched source takes append or mirror',
      ),
      findsOneWidget,
    );
  });

  testWidgets('an unmatched import with the switch on binds nothing', (
    tester,
  ) async {
    // Nothing resolved means no playlist, so there is no pid to bind.
    final repo = FakeRepository(items: const [_track]);
    await _pump(tester, repo, const PlaylistsScreen());

    await _openImport(tester, PlaylistImportSource.text);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
      'Nobody - Nothing\n',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportKeepMatched),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
    );
    await tester.pumpAndSettle();

    expect(repo.setPlaylistSourceCalls, isEmpty);
    expect(find.textContaining('Kept matched'), findsNothing);
  });

  group('an NSP document', () {
    const document =
        '{"name": "Loved and long", "all": ['
        '{"is": {"loved": true}}, {"gt": {"duration": 180}}]}';

    Future<void> check(WidgetTester tester, FakeRepository repo) async {
      await _pump(tester, repo, const PlaylistsScreen());
      await _openImport(tester, PlaylistImportSource.nsp);
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
        document,
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
      );
      await tester.pumpAndSettle();
    }

    testWidgets('that carries over is checked, imported and opened', (
      tester,
    ) async {
      final repo = FakeRepository(items: const [_track]);
      await check(tester, repo);

      expect(repo.nspImportChecks.single['name'], 'Loved and long');
      expect(repo.nspImports, isEmpty);
      expect(
        find.text('Everything in this document carries over.'),
        findsOneWidget,
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportKeepMatched),
        findsNothing,
      );

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
      );
      await tester.pumpAndSettle();

      expect(repo.nspImports.single.partial, isFalse);
      expect(find.byType(PlaylistScreen), findsOneWidget);
    });

    testWidgets('an import in flight spins on the button that started it', (
      tester,
    ) async {
      final repo = FakeRepository(items: const [_track]);
      await check(tester, repo);
      final gate = repo.nspImportGate = Completer<void>();
      final confirm = waxControl<WaxButton>(SemanticsIds.nspImportConfirm);
      await tester.tap(confirm);
      await tester.pump();

      expect(tester.widget<WaxButton>(confirm).busy, isTrue);
      gate.complete();
      await tester.pumpAndSettle();
    });

    testWidgets('dismissed as it lands opens nothing, and leaves the screen '
        'underneath', (tester) async {
      // Answered while the dialog is on its way out, still mounted.
      final repo = FakeRepository(items: const [_track]);
      await check(tester, repo);
      final gate = repo.nspImportGate = Completer<void>();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
      );
      await tester.pump();
      await tester.tapAt(const Offset(4, 4));
      await tester.pump();
      gate.complete();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(find.byType(PlaylistsScreen), findsOneWidget);
      expect(find.byType(PlaylistScreen), findsNothing);
      expect(repo.nspImports, hasLength(1));
    });

    for (final gone in <bool>[false, true]) {
      testWidgets('dismissed while it imports, then refused, is said in the '
          'shell ${gone ? 'once the dialog has gone' : 'as it leaves'}', (
        tester,
      ) async {
        final repo = FakeRepository(items: const [_track]);
        await check(tester, repo);
        final gate = repo.nspImportGate = Completer<void>();
        repo.nspImportError = const WaxDeckApiException(
          code: 'invalid-request',
          message: 'a playlist named "Loved and long" already exists',
        );
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
        );
        await tester.pump();
        await tester.tapAt(const Offset(4, 4));
        if (gone) {
          await tester.pumpAndSettle();
        } else {
          await tester.pump();
        }
        gate.complete();
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        expect(find.byType(PlaylistsScreen), findsOneWidget);
        expect(
          find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
          findsNothing,
        );
        expect(
          shellMessageText(raisedMessage(tester)),
          'a playlist named "Loved and long" already exists',
        );
      });
    }

    testWidgets('with parts WaxDeck cannot read offers to drop them', (
      tester,
    ) async {
      final repo = FakeRepository(items: const [_track])
        ..nspImportReport = const NspReport(
          direction: 'import',
          gaps: [
            NspGap(
              kind: 'field',
              code: 'unsupported_field',
              path: '/all/0',
              reason: 'nsp: unsupported field: starred',
              field: 'starred',
            ),
          ],
          rule: SmartRule(
            root: RuleNode.all([
              RuleNode.condition(field: 'genre', op: 'contains', value: 'Rock'),
            ]),
          ),
        );
      await check(tester, repo);

      expect(
        find.text('"starred" is not an NSP field. NSP calls the star "loved".'),
        findsOneWidget,
      );
      expect(
        find.descendant(
          of: find.bySemanticsIdentifier(SemanticsIds.nspImportKeeps),
          matching: find.text('Genre contains Rock'),
        ),
        findsOneWidget,
      );
      expect(
        find.text('One part of this document cannot be read.'),
        findsOneWidget,
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.nspImportLossRow(0)),
        findsOneWidget,
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
        findsNothing,
      );

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.nspImportPartial),
      );
      await tester.pumpAndSettle();

      expect(repo.nspImports.single.partial, isTrue);
      expect(find.byType(PlaylistScreen), findsOneWidget);
    });

    testWidgets('that is damaged is refused with nothing to import', (
      tester,
    ) async {
      final repo = FakeRepository(items: const [_track])
        ..nspImportReport = const NspReport(
          direction: 'import',
          gaps: [
            NspGap(
              kind: 'field',
              code: 'unsupported_field',
              path: '/all/0',
              reason: 'nsp: unsupported field: bitrate',
              field: 'bitrate',
            ),
            NspGap(
              kind: 'malformed',
              code: 'rule_shape',
              path: '/all/1',
              reason: 'nsp: each rule needs exactly one operator or group',
            ),
          ],
        );
      await check(tester, repo);

      expect(
        find.text('A rule has to hold exactly one operator or one group.'),
        findsOneWidget,
      );
      expect(
        find.text(
          'The document is damaged, so it cannot be imported until it is '
          'fixed.',
        ),
        findsOneWidget,
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
        findsNothing,
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.nspImportPartial),
        findsNothing,
      );
      expect(repo.nspImports, isEmpty);
    });

    testWidgets('where nothing survives offers nothing to import', (
      tester,
    ) async {
      final repo = FakeRepository(items: const [_track])
        ..nspImportReport = const NspReport(
          direction: 'import',
          gaps: [
            NspGap(
              kind: 'field',
              code: 'unsupported_field',
              path: '/all/0',
              reason: 'nsp: unsupported field: bitrate',
              field: 'bitrate',
            ),
            NspGap(
              kind: 'shape',
              code: 'group_emptied',
              path: '/all',
              reason: 'nsp: every rule in this group has no WaxBin form',
            ),
          ],
        );
      await check(tester, repo);

      expect(
        find.text(
          'Nothing in this document can be read, so there is nothing to '
          'import.',
        ),
        findsOneWidget,
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.nspImportPartial),
        findsNothing,
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
        findsNothing,
      );
    });

    testWidgets('refused by the server keeps the sheet and its sentence', (
      tester,
    ) async {
      final repo = FakeRepository(items: const [_track])
        ..nspImportError = const WaxDeckApiException(
          code: 'invalid-request',
          message: 'a rule holds at most 200 conditions',
          statusCode: 400,
        );
      await check(tester, repo);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
      );
      await tester.pumpAndSettle();

      expect(find.text('a rule holds at most 200 conditions'), findsOneWidget);
      expect(find.byType(PlaylistScreen), findsNothing);
      final confirm = tester.widget<WaxButton>(
        find.ancestor(
          of: find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
          matching: find.byType(WaxButton),
        ),
      );
      expect(confirm.onPressed, isNotNull);
    });

    testWidgets('edited while being checked drops the late answer', (
      tester,
    ) async {
      final gate = Completer<void>();
      final repo = FakeRepository(items: const [_track])
        ..nspImportCheckGate = gate;
      await _pump(tester, repo, const PlaylistsScreen());
      await _openImport(tester, PlaylistImportSource.nsp);
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
        document,
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
      );
      await tester.pump();
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
        '{"name": "Other", "all": []}',
      );
      gate.complete();
      await tester.pumpAndSettle();

      expect(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
        findsNothing,
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
        findsOneWidget,
      );
    });

    Future<void> checkText(
      WidgetTester tester,
      FakeRepository repo,
      String text,
    ) async {
      await _pump(tester, repo, const PlaylistsScreen());
      await _openImport(tester, PlaylistImportSource.nsp);
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
        text,
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
      );
      await tester.pumpAndSettle();
    }

    WaxSwitch sharedSwitch(WidgetTester tester) => tester.widget<WaxSwitch>(
      find.ancestor(
        of: find.bySemanticsIdentifier(SemanticsIds.nspImportShared),
        matching: find.byType(WaxSwitch),
      ),
    );

    testWidgets('marked public is shared only while the switch says so', (
      tester,
    ) async {
      final repo = FakeRepository(items: const [_track]);
      await checkText(
        tester,
        repo,
        '{"name": "Ours", "public": true, "all": []}',
      );

      expect(sharedSwitch(tester).value, isTrue);
      await tester.ensureVisible(
        find.bySemanticsIdentifier(SemanticsIds.nspImportShared),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.nspImportShared),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
      );
      await tester.pumpAndSettle();

      expect(repo.nspImports.single.document['public'], isFalse);
    });

    testWidgets('not marked public is private unless switched', (tester) async {
      final repo = FakeRepository(items: const [_track]);
      await checkText(tester, repo, document);

      expect(sharedSwitch(tester).value, isFalse);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
      );
      await tester.pumpAndSettle();

      expect(repo.nspImports.single.document['public'], isFalse);
    });

    testWidgets('edited after a refusal drops what was said about it', (
      tester,
    ) async {
      final repo = FakeRepository(items: const [_track])
        ..nspImportError = const WaxDeckApiException(
          code: 'invalid-request',
          message: 'a rule holds at most 200 conditions',
          statusCode: 400,
        );
      await check(tester, repo);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
      );
      await tester.pumpAndSettle();
      expect(find.text('a rule holds at most 200 conditions'), findsOneWidget);

      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
        '{"name": "Other", "all": []}',
      );
      await tester.pump();

      expect(find.text('a rule holds at most 200 conditions'), findsNothing);
    });

    testWidgets('past the cap says there is more than it lists', (
      tester,
    ) async {
      final repo = FakeRepository(items: const [_track])
        ..nspImportReport = NspReport(
          direction: 'import',
          truncated: true,
          gaps: [
            for (var i = 0; i < 12; i++)
              NspGap(
                kind: 'field',
                code: 'unsupported_field',
                path: '/all/$i',
                reason: 'nsp: unsupported field: field$i',
                field: 'field$i',
              ),
          ],
          rule: const SmartRule(
            root: RuleNode.all([
              RuleNode.condition(field: 'genre', op: 'is', value: 'Rock'),
            ]),
          ),
        );
      await check(tester, repo);

      expect(
        find.text('More than 12 parts of this document cannot be read.'),
        findsOneWidget,
      );
    });

    testWidgets('that is not JSON is refused before the server is asked', (
      tester,
    ) async {
      final repo = FakeRepository(items: const [_track]);
      await _pump(tester, repo, const PlaylistsScreen());
      await _openImport(tester, PlaylistImportSource.nsp);
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
        '[1, 2]',
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
      );
      await tester.pumpAndSettle();

      expect(
        find.text('This is not an NSP document (expected a JSON object)'),
        findsOneWidget,
      );
      expect(repo.nspImportChecks, isEmpty);
    });

    testWidgets('edited after its check is checked again', (tester) async {
      final repo = FakeRepository(items: const [_track]);
      await check(tester, repo);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
        findsOneWidget,
      );

      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
        '{"name": "Other", "all": []}',
      );
      await tester.pump();

      expect(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
        findsNothing,
      );
      expect(
        find.text('Everything in this document carries over.'),
        findsNothing,
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
        findsOneWidget,
      );
    });

    testWidgets('with no name asks for one before importing', (tester) async {
      final repo = FakeRepository(items: const [_track]);
      await _pump(tester, repo, const PlaylistsScreen());
      await _openImport(tester, PlaylistImportSource.nsp);
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
        '{"all": [{"contains": {"genre": "Rock"}}]}',
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
      );
      await tester.pumpAndSettle();

      expect(
        find.text('This document has no name, so give the playlist one.'),
        findsOneWidget,
      );
      expect(repo.nspImports, isEmpty);

      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportName),
        'Rock',
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.nspImportConfirm),
      );
      await tester.pumpAndSettle();

      expect(repo.nspImports.single.name, 'Rock');
    });
  });

  group('the portable parser', () {
    // The table comes in as an argument: what it refuses with is copy,
    // and this is not widget code.
    late AppLocalizations l10n;

    setUpAll(() async {
      l10n = await AppLocalizations.delegate.load(const Locale('en'));
    });

    test('keeps every ref the export carried', () {
      final (:name, :description, :refs) = parsePortablePlaylistJson(
        l10n,
        '{"name":"Mix","description":"For the drive","refs":['
        '{"kind":"track","title":"One"},'
        '{"kind":"track","title":"Two","isrc":"X"}]}',
      );
      expect(name, 'Mix');
      expect(description, 'For the drive');
      expect(refs.map((r) => r.title), ['One', 'Two']);
      expect(refs.last.isrc, 'X');
    });

    test('a copied export keeps where each fingerprint was stored', () {
      final (:refs, :description, name: _) = parsePortablePlaylistJson(
        l10n,
        portableJson(
          const PortablePlaylist(
            name: 'Mix',
            description: 'Carried over',
            refs: [
              PortableRef(
                kind: 'track',
                title: 'One',
                fingerprint: 'AAEC',
                fingerprintAlgo: 1,
                fingerprintBucket: 4,
                durationMs: 4000,
              ),
            ],
          ),
        ),
      );
      expect(refs.single.fingerprintBucket, 4);
      expect(description, 'Carried over');
    });

    test('a number no int holds reads as absent rather than throwing', () {
      final (:refs, name: _, description: _) = parsePortablePlaylistJson(
        l10n,
        '{"refs":[{"kind":"track","title":"One",'
        '"fingerprintBucket":1e400,"durationMs":1e300}]}',
      );
      expect(refs.single.fingerprintBucket, isNull);
      expect(refs.single.durationMs, isNull);
    });

    test('refuses an export with nothing in it', () {
      expect(
        () => parsePortablePlaylistJson(l10n, '{"name":"Empty","refs":[]}'),
        throwsA(isA<FormatException>()),
      );
    });
  });

  group('in a short desktop window', () {
    const linux = TargetPlatformVariant({TargetPlatform.linux});

    testWidgets('a refused export and its refusal keep out of the scrollbar', (
      tester,
    ) async {
      await tester.runAsync(loadBundledType);
      setWindow(tester, const Size(1280, 600));
      await _pump(
        tester,
        FakeRepository(items: const [_track]),
        const PlaylistsScreen(),
      );
      await _openImport(tester, PlaylistImportSource.portable);
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
        'not json',
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
      );
      await tester.pumpAndSettle();
      expect(
        find.text(AppLocalizationsEn().playlistImportNotJson).hitTestable(),
        findsOneWidget,
      );
      expectScrollLanesClear(tester, 'the export form');
      await expectTallest(tester);
    }, variant: linux);

    testWidgets('a checked NSP document keeps out of the scrollbar', (
      tester,
    ) async {
      setWindow(tester, const Size(1280, 600));
      final repo = FakeRepository(items: const [_track])
        ..nspImportReport = NspReport(
          direction: 'import',
          gaps: [
            for (var i = 0; i < 12; i++)
              NspGap(
                kind: 'field',
                code: 'unsupported_field',
                path: '/all/$i',
                reason: 'nsp: unsupported field: starred',
                field: 'starred',
              ),
          ],
          rule: const SmartRule(
            root: RuleNode.all([
              RuleNode.condition(field: 'genre', op: 'contains', value: 'Rock'),
            ]),
          ),
        );
      await _pump(tester, repo, const PlaylistsScreen());
      await _openImport(tester, PlaylistImportSource.nsp);
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
        '{"name": "Loved"}',
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
      );
      await tester.pumpAndSettle();
      expectScrollLanesClear(tester, 'the top of the form');
      await tester.ensureVisible(
        find.bySemanticsIdentifier(SemanticsIds.nspImportShared),
      );
      await tester.pumpAndSettle();
      expectScrollLanesClear(tester, 'the end of the form');
    }, variant: linux);

    testWidgets('the report keeps its missing entries out of the scrollbar', (
      tester,
    ) async {
      setWindow(tester, const Size(1280, 600));
      final repo = FakeRepository(items: const [_track])
        ..playlistImportResult = PlaylistImportResult(
          playlistPid: 'pl-01JZX5N8QW3F4V9T2B7KDNEW01',
          name: 'Roadtrip',
          requested: 42,
          resolved: 2,
          missing: [
            for (var i = 0; i < 40; i++)
              PlaylistImportMiss(
                artist: 'The Cardinal Waves',
                title: 'Neon and the many other lights of the city, part $i',
              ),
          ],
          rungs: const ResolveRungCounts(
            essence: 0,
            strongId: 1,
            fingerprint: 0,
            descriptive: 1,
          ),
        );
      await _pump(tester, repo, const PlaylistsScreen());
      await _openImport(tester, PlaylistImportSource.spotify);
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportPayload),
        'Track Name,Artist Name\nNeon,The Cardinal Waves\n',
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportRun),
      );
      await tester.pumpAndSettle();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playlistImportReport),
        findsOneWidget,
      );
      expectScrollLanesClear(tester, 'the report');
    }, variant: linux);
  });
}
