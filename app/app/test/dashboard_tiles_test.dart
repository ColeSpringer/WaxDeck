import 'dart:async';

import 'package:flutter/rendering.dart' show RenderParagraph;
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/admin/dashboard_screen.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'bundled_type.dart';
import 'fakes.dart';

/// Every read the status tiles draw, failing as a restarting server's do,
/// or held as an unanswered one's are.
class _Reads extends FakeRepository {
  _Reads({required this.fail});

  final bool fail;
  final _never = Completer<Never>();

  Future<Never> _read() async {
    if (fail) {
      throw const WaxDeckApiException(
        code: 'internal',
        message: 'restarting',
        statusCode: 500,
      );
    }
    return _never.future;
  }

  @override
  Future<HealthSummary> getLibraryHealth() => _read();

  @override
  Future<ReviewStats> getReviewStats() => _read();

  @override
  Future<List<Job>> listJobs() => _read();

  @override
  Future<List<Backup>> listBackups() => _read();

  @override
  Future<List<Schedule>> listSchedules() => _read();

  @override
  Future<SimilarityStatus> getSimilarityStatus() => _read();

  @override
  Future<List<PlaybackSessionInfo>> listPlaybackSessions() => _read();

  @override
  Future<ThumbnailCacheReport> getThumbnailCache() => _read();

  @override
  Future<ServerHealth> health() => _read();
}

/// A server whose every tile read answers at once, in one shape.
class _Server extends FakeRepository {
  _Server({this.identifying = 0});

  final int identifying;

  @override
  Future<ReviewStats> getReviewStats() async => ReviewStats(
    pending: 12,
    decided: 0,
    identifying: identifying,
    applied: 0,
    autoApplied: 0,
    reverted: 0,
    revertedAutoApplied: 0,
  );
}

/// Every tile read answers but the schedules.
class _SchedulesDown extends _Server {
  @override
  Future<List<Schedule>> listSchedules() async =>
      throw const WaxDeckApiException(
        code: 'internal',
        message: 'restarting',
        statusCode: 500,
      );
}

/// The tiles by their handles.
Map<String, StatTile> _tiles(WidgetTester tester) => {
  for (final tile in tester.widgetList<StatTile>(find.byType(StatTile)))
    tile.semanticsId!: tile,
};

const _every = <String>[
  'health',
  'review',
  'jobs',
  'backups',
  'similarity',
  'thumbnails',
  'sessions',
  'streaming',
];

void main() {
  final en = AppLocalizationsEn();

  Future<void> pump(
    WidgetTester tester,
    FakeRepository repo, {
    Locale locale = const Locale('en'),
    double width = 1280,
    double textScale = 1,
  }) async {
    tester.view.physicalSize = Size(width, 1600);
    tester.view.devicePixelRatio = 1;
    tester.platformDispatcher.textScaleFactorTestValue = textScale;
    addTearDown(tester.view.reset);
    addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
    // A fresh scope for each server.
    await tester.pumpWidget(const SizedBox());
    await mountApp(
      tester,
      const AdminDashboardScreen(),
      container: appContainer(repo: repo),
      locale: locale,
    );
    await tester.pump();
  }

  testWidgets('a read still out reads as a dash and Loading, never a zero', (
    tester,
  ) async {
    await pump(tester, _Reads(fail: false));
    await tester.pump(const Duration(seconds: 1));

    final drawn = _tiles(tester);
    expect(drawn.keys, containsAll(_every.map(SemanticsIds.adminTile)));
    for (final tile in drawn.values) {
      expect(tile.value, '--', reason: tile.label);
      expect(tile.caption, en.adminTileLoading, reason: tile.label);
      expect(tile.tone, isNull, reason: tile.label);
    }
  });

  testWidgets('a read that failed says so in the error colour, never as a '
      'wait or a zero', (tester) async {
    await pump(tester, _Reads(fail: true));
    // Past the first retries: the reads that retry are loading again,
    // still carrying the failure.
    await tester.pump(const Duration(seconds: 1));
    await tester.pump();

    final error = WaxColors.of(tester.element(find.byType(StatTile).first));
    final drawn = _tiles(tester);
    expect(drawn.keys, containsAll(_every.map(SemanticsIds.adminTile)));
    for (final tile in drawn.values) {
      expect(tile.value, '--', reason: tile.label);
      expect(tile.caption, en.adminTileCouldNotRead, reason: tile.label);
      expect(tile.tone, error.error, reason: tile.label);
    }
    // Unmounted inside the test, so no retry timer outlives it.
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('a backup on record with its schedules unread says so in the '
      'error colour, like the other tiles do', (tester) async {
    await pump(
      tester,
      _SchedulesDown()
        ..backupsById['ba-1'] = Backup(
          id: 'ba-1',
          state: 'done',
          trigger: 'manual',
          fileName: 'waxdeck.tar.zst',
          createdAt: DateTime.now().subtract(const Duration(hours: 5)),
        ),
    );
    await tester.pump(const Duration(seconds: 1));
    await tester.pump();

    final error = WaxColors.of(tester.element(find.byType(StatTile).first));
    final drawn = _tiles(tester);
    final backups = drawn[SemanticsIds.adminTile('backups')]!;
    expect(backups.value, isNot('--'), reason: 'the backup itself was read');
    expect(backups.caption, en.adminTileCouldNotRead);
    expect(backups.tone, error.error);
    // The read that did answer is not painted as a failure.
    expect(drawn[SemanticsIds.adminTile('review')]!.tone, isNull);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('a newest backup that lacks something says so under the tile, '
      'in the warning tone', (tester) async {
    Backup of(
      String id, {
      int days = 1,
      String state = 'done',
      String trigger = 'scheduled',
      String databases = 'done',
      String audio = 'done',
      String? reason,
      int unreadFiles = 0,
      int olderDamaged = 0,
    }) => Backup(
      id: id,
      state: state,
      trigger: trigger,
      fileName: 'waxdeck-$id.zip',
      createdAt: DateTime.now().subtract(Duration(days: days)),
      parts: [
        BackupPart(kind: 'databases', state: databases),
        BackupPart(
          kind: 'audio',
          library: 'Music',
          state: audio,
          reason: reason,
          unreadFiles: unreadFiles,
          olderDamaged: olderDamaged,
        ),
      ],
    );
    final whole = of('ba-1', days: 5);
    final short = of('ba-1', days: 5, audio: 'failed');
    for (final (what, backups, incomplete) in <(String, List<Backup>, bool)>[
      ('out of reach', [whole, of('b', audio: 'skipped')], true),
      // Archived, and holding far less than an older archive does.
      ('shrunk', [whole, of('b', reason: 'shrunk')], true),
      (
        'shrunk, unchanged',
        [whole, of('b', audio: 'unchanged', reason: 'shrunk')],
        true,
      ),
      (
        'library gone',
        [whole, of('b', audio: 'skipped', reason: 'no-library')],
        true,
      ),
      // A library with nothing in it was not asked for anything.
      (
        'no files',
        [whole, of('b', audio: 'skipped', reason: 'no-files')],
        false,
      ),
      ('a part failed', [whole, of('b', audio: 'failed')], true),
      ('unchanged', [whole, of('b', audio: 'unchanged')], false),
      ('made room', [whole, of('b', audio: 'removed')], false),
      ('cut short', [whole, of('b', state: 'failed', audio: 'canceled')], true),
      (
        'archives gone',
        [whole, of('b', databases: 'missing', audio: 'missing')],
        true,
      ),
      ('files unread', [whole, of('b', unreadFiles: 5000)], true),
      // An older archive nobody could read takes nothing from the newest.
      ('an older archive unread', [whole, of('b', olderDamaged: 1)], false),
      // What a removed archive lacked went with it.
      (
        'made room, once short',
        [whole, of('b', audio: 'removed', reason: 'shrunk', unreadFiles: 2)],
        false,
      ),
      // What a person canceled is passed over, as an imported one is.
      (
        'canceled, after a whole one',
        [whole, of('b', state: 'canceled', audio: 'canceled')],
        false,
      ),
      (
        'canceled, after a short one',
        [short, of('b', state: 'canceled', audio: 'canceled')],
        true,
      ),
      (
        'imported, after a short one',
        [short, of('b', trigger: 'imported')],
        true,
      ),
    ]) {
      // Listed newest first: the fake answers in reverse insertion order.
      final repo = _Server();
      for (final (i, backup) in backups.indexed) {
        repo.backupsById['ba-$i'] = backup;
      }
      await pump(tester, repo);
      await tester.pump(const Duration(seconds: 1));

      final tile = _tiles(tester)[SemanticsIds.adminTile('backups')]!;
      final error = WaxColors.of(tester.element(find.byType(StatTile).first));
      expect(
        tile.caption == 'Not everything was backed up',
        incomplete,
        reason: what,
      );
      expect(tile.tone, incomplete ? error.error : null, reason: what);
    }
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('an uploaded archive is no backup of this server', (
    tester,
  ) async {
    Backup of(String id, {required int days, String trigger = 'manual'}) =>
        Backup(
          id: id,
          state: 'done',
          trigger: trigger,
          fileName: '$id.zip',
          createdAt: DateTime.now().subtract(Duration(days: days)),
        );
    for (final (backups, value, caption) in [
      ([of('ba-1', days: 0, trigger: 'imported')], 'None', 'Not backed up yet'),
      (
        [of('ba-1', days: 5), of('ba-2', days: 0, trigger: 'imported')],
        '5 d ago',
        null,
      ),
    ]) {
      final repo = _Server();
      for (final backup in backups) {
        repo.backupsById[backup.id] = backup;
      }
      await pump(tester, repo);
      await tester.pump(const Duration(seconds: 1));
      final tile = _tiles(tester)[SemanticsIds.adminTile('backups')]!;
      expect(tile.value, value);
      if (caption != null) expect(tile.caption, caption);
      expect(tile.tone, isNull);
      await tester.pumpWidget(const SizedBox());
    }
  });

  testWidgets('opening the dashboard again reads the backups again', (
    tester,
  ) async {
    final repo = _Server();
    tester.view.physicalSize = const Size(1280, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final container = await pumpApp(
      tester,
      const AdminDashboardScreen(),
      container: appContainer(repo: repo),
    );
    expect(repo.backupReads, 1);

    await leaveScreen(tester, container);
    await pumpApp(tester, const AdminDashboardScreen(), container: container);

    expect(repo.backupReads, 2);
  });

  testWidgets('a backup refused because one is running reads the list again', (
    tester,
  ) async {
    final repo = _Server();
    await pump(tester, repo);
    await tester.pumpAndSettle();
    final reads = repo.backupReads;
    repo.adminError = const WaxDeckApiException(
      code: 'conflict',
      message: 'a backup is running',
      statusCode: 409,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.adminAction('backup')),
    );
    await tester.pumpAndSettle();

    expect(repo.backupReads, reads + 1);
    await tester.pumpWidget(const SizedBox());
  });

  group('in the bundled type', () {
    setUpAll(loadBundledType);

    final now = DateTime.now();
    // Between them, every caption a tile draws.
    FakeRepository busy() => _Server(identifying: 1234)
      ..unansweredSources = [
        SourceUnanswered(
          provider: 'coverartarchive',
          providerName: 'Cover Art Archive',
          since: now.subtract(const Duration(minutes: 40)),
          nextTryAt: now.add(const Duration(minutes: 29)),
          reason: 'timed out',
        ),
      ]
      ..healthSummary = const HealthSummary(
        score: 72,
        totalItems: 123456,
        evaluatedItems: 98765,
      )
      ..jobs = [
        Job(
          pid: 'jb-1',
          kind: 'scan',
          state: 'running',
          startedAt: DateTime.utc(2026),
        ),
      ]
      ..backupsById['ba-1'] = Backup(
        id: 'ba-1',
        state: 'done',
        trigger: 'manual',
        fileName: 'waxdeck.tar.zst',
        createdAt: now.subtract(const Duration(hours: 5)),
      )
      ..schedules['backup'] = Schedule(
        kind: 'backup',
        cron: '0 3 * * *',
        enabled: true,
        nextRunAt: now.add(const Duration(hours: 23, minutes: 30)),
      )
      ..similarityStatus = const SimilarityStatus(
        enabled: true,
        embeddedTracks: 98765,
        totalTracks: 123456,
        coveragePct: 80,
        queueDepth: 12345,
      )
      ..thumbnailCache = const ThumbnailCacheReport(
        rows: 5,
        bytes: 1000,
        sources: 5,
        artSources: 5,
        artSourceBytes: 1000,
        rungs: <ThumbnailRung>[],
      )
      ..serverStreaming = const ServerStreaming(
        configured: true,
        connected: false,
      );
    FakeRepository quiet() => _Server()
      ..healthSummary = const HealthSummary(
        score: 100,
        totalItems: 0,
        evaluatedItems: 0,
        warmingUp: true,
      )
      ..similarityStatus = const SimilarityStatus(
        enabled: true,
        embeddedTracks: 123456,
        totalTracks: 123456,
        coveragePct: 100,
        queueDepth: 0,
      )
      ..serverStreaming = const ServerStreaming(
        configured: true,
        connected: true,
      );
    // A backup on record with its schedule off.
    FakeRepository unscheduled() => quiet()
      ..backupsById['ba-1'] = Backup(
        id: 'ba-1',
        state: 'done',
        trigger: 'manual',
        fileName: 'waxdeck.tar.zst',
        createdAt: now.subtract(const Duration(days: 2)),
      );

    /// The captions on screen, each with whether its tile cuts it short in
    /// the bundled type.
    Map<String, bool> captions(WidgetTester tester) {
      final read = <String, bool>{};
      for (final tile in tester.widgetList<StatTile>(find.byType(StatTile))) {
        final caption = tile.caption;
        if (caption == null) continue;
        read[caption] = tester
            .renderObject<RenderParagraph>(
              find.descendant(
                of: find.byWidget(tile),
                matching: find.text(caption),
              ),
            )
            .didExceedMaxLines;
      }
      return read;
    }

    /// The values on screen that their tile cuts short in the bundled type.
    List<String> valuesCut(WidgetTester tester) => <String>[
      for (final tile in tester.widgetList<StatTile>(find.byType(StatTile)))
        if (tester
            .renderObject<RenderParagraph>(
              find.descendant(
                of: find.byWidget(tile),
                matching: find.text(tile.value),
              ),
            )
            .didExceedMaxLines)
          '${tile.label}: ${tile.value}',
    ];

    for (final locale in const [Locale('en'), Locale('es')]) {
      testWidgets('every tile caption fits its tile whole at 1.0 in '
          '${locale.languageCode}', (tester) async {
        final read = <String, bool>{};
        for (final repo in [busy(), quiet(), unscheduled()]) {
          await pump(tester, repo, locale: locale);
          // Not settled: a running scan's spinner never stops.
          await tester.pump(const Duration(milliseconds: 100));
          read.addAll(captions(tester));
        }
        await pump(tester, _Reads(fail: false), locale: locale);
        read.addAll(captions(tester));
        await pump(tester, _Reads(fail: true), locale: locale);
        await tester.pump(const Duration(seconds: 1));
        read.addAll(captions(tester));
        await tester.pumpWidget(const SizedBox());

        expect(
          [
            for (final MapEntry(key: caption, value: cut) in read.entries)
              if (cut) caption,
          ],
          isEmpty,
          reason: 'cut short at 1.0',
        );
        // Each of the eighteen captions the tiles can draw, read once.
        expect(read, hasLength(18), reason: '${read.keys}');
      });

      testWidgets('at 2.0 every tile reads whole and a row is one height in '
          '${locale.languageCode}', (tester) async {
        final cut = <String>[];
        // A content area beside the console's sidebars, then one wide enough
        // for two columns, where a row has more than one tile to compare.
        for (final width in const <double>[800, 1100]) {
          for (final repo in [busy(), quiet(), unscheduled()]) {
            await pump(
              tester,
              repo,
              locale: locale,
              width: width,
              textScale: 2,
            );
            await tester.pump(const Duration(milliseconds: 100));
            cut.addAll(valuesCut(tester));
            captions(tester).forEach((caption, isCut) {
              if (isCut) cut.add(caption);
            });
            final byTop = <double, Set<double>>{};
            final tiles = tester.widgetList<StatTile>(find.byType(StatTile));
            for (final tile in tiles) {
              final rect = tester.getRect(find.byWidget(tile));
              byTop.putIfAbsent(rect.top, () => <double>{}).add(rect.height);
            }
            expect(
              byTop.values.every((heights) => heights.length == 1),
              isTrue,
              reason: '$byTop',
            );
            if (width > 1000) expect(byTop.length, lessThan(tiles.length));
          }
        }
        await tester.pumpWidget(const SizedBox());
        expect(cut, isEmpty, reason: 'cut short at 2.0');
      });
    }
  });
}
