/// What the backups screen's tests share: how it is hosted and the
/// archives and libraries it is shown.
library;

import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/admin/backups_screen.dart';
import 'package:waxdeck/src/auth/oidc_flow.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/uploads/file_picker_port.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';

/// A picker resolving pickFile to one fixed archive.
class ZipPicker implements FilePickerPort {
  ZipPicker(this.archive);

  final PickedAudioFile? archive;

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
  }) async => archive;
}

/// Records every address the screen opens.
class RecordingOpener implements UrlOpenerPort {
  final opened = <String>[];

  @override
  Future<void> open(String url) async => opened.add(url);
}

/// A viewport tall enough to hold the card, the archives and the
/// retention fields, so no test scrolls through lazily built rows.
Future<ProviderContainer> pumpBackups(
  WidgetTester tester,
  FakeRepository repo, {
  FilePickerPort? picker,
  UrlOpenerPort? opener,
  Size size = const Size(1200, 4000),
  double textScale = 1,
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  tester.platformDispatcher.textScaleFactorTestValue = textScale;
  addTearDown(tester.view.reset);
  addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
  return pumpApp(
    tester,
    const BackupsScreen(),
    container: appContainer(
      repo: repo,
      extra: [
        filePickerProvider.overrideWithValue(picker),
        if (opener != null) urlOpenerProvider.overrideWithValue(opener),
      ],
    ),
    routed: false,
  );
}

/// The same host, with motion off: a running archive holds the create
/// button busy, and a busy ring only settles with motion off.
Future<ProviderContainer> pumpBackupsStill(
  WidgetTester tester,
  FakeRepository repo, {
  Size size = const Size(1200, 4000),
  double textScale = 1,
}) async {
  tester.platformDispatcher.accessibilityFeaturesTestValue =
      const FakeAccessibilityFeatures(disableAnimations: true);
  addTearDown(tester.platformDispatcher.clearAccessibilityFeaturesTestValue);
  return pumpBackups(tester, repo, size: size, textScale: textScale);
}

BackupPart databasesPart({
  String state = 'done',
  String fileName = 'waxdeck-ba-1.zip',
  int? sizeBytes = 3 * 1024 * 1024,
  String? reason,
  String? error,
}) => BackupPart(
  kind: 'databases',
  state: state,
  fileName: fileName,
  sizeBytes: sizeBytes,
  reason: reason,
  error: error,
);

BackupPart audioPart(
  String library, {
  String? media,
  String state = 'done',
  String? fileName,
  int? sizeBytes = 8 * 1024 * 1024,
  int? files = 1200,
  DateTime? writtenAt,
  String? reason,
  String? error,
  int? needBytes,
  int? freeBytes,
  int? lostFiles,
  DateTime? olderAt,
  bool olderKept = false,
  bool holdsLost = false,
  int? olderArchives,
  int? olderBytes,
  int olderDamaged = 0,
  bool damaged = false,
  int unreadFiles = 0,
  List<String> unread = const [],
}) => BackupPart(
  kind: 'audio',
  library: library,
  media: media ?? (library == 'Podcasts' ? 'podcast' : 'music'),
  state: state,
  fileName: fileName ?? 'waxdeck-ba-1-$library.zip',
  sizeBytes: sizeBytes,
  files: files,
  writtenAt: writtenAt ?? DateTime.utc(2026, 7, 1, 12),
  reason: reason,
  error: error,
  needBytes: needBytes,
  freeBytes: freeBytes,
  lostFiles: lostFiles,
  olderAt: olderAt,
  olderKept: olderKept,
  holdsLost: holdsLost,
  olderArchives: olderArchives,
  olderBytes: olderBytes,
  olderDamaged: olderDamaged,
  damaged: damaged,
  unreadFiles: unreadFiles,
  unread: unread,
);

Backup backupOf(
  String id, {
  String state = 'done',
  String trigger = 'manual',
  List<BackupPart>? parts,
  BackupProgress? progress,
  bool cancelRequested = false,
  String? error,
}) => Backup(
  id: id,
  state: state,
  trigger: trigger,
  fileName: 'waxdeck-$id.zip',
  sizeBytes: 3 * 1024 * 1024,
  createdAt: DateTime.utc(2026, 7, 18, 12),
  finishedAt: state == 'running' ? null : DateTime.utc(2026, 7, 18, 12, 5),
  parts: parts ?? [databasesPart(fileName: 'waxdeck-$id.zip')],
  progress: progress,
  cancelRequested: cancelRequested,
  error: error,
);

BackupLibrary libraryOf(
  String name, {
  String media = 'music',
  int? files = 1200,
  int? sizeBytes = 8 * 1024 * 1024 * 1024,
  int? needBytes = 8 * 1024 * 1024 * 1024,
  bool measuring = false,
  bool unchanged = false,
  DateTime? archivedAt,
  bool unreachable = false,
  String? unreachableReason,
  bool readOnly = false,
}) => BackupLibrary(
  name: name,
  path: '/srv/${name.toLowerCase()}',
  media: media,
  itemCount: files ?? 0,
  measuring: measuring,
  files: files,
  sizeBytes: sizeBytes,
  needBytes: needBytes,
  unchanged: unchanged,
  archivedAt: archivedAt,
  unreachable: unreachable,
  unreachableReason: unreachableReason,
  readOnly: readOnly,
);

BackupComponents componentsOf(
  List<BackupLibrary> libraries, {
  int? freeBytes = 100 * 1024 * 1024 * 1024,
  bool folderWritable = true,
  int databasesNeedBytes = 512 * 1024 * 1024,
  int maxUploadBytes = 16 * 1024 * 1024 * 1024,
}) => BackupComponents(
  folder: '/data/backups',
  folderWritable: folderWritable,
  freeBytes: freeBytes,
  databasesBytes: 200 * 1024 * 1024,
  databasesNeedBytes: databasesNeedBytes,
  libraries: libraries,
  maxUploadBytes: maxUploadBytes,
);

/// Records the body of every settings write, and holds each one until
/// [release] lets it go, so a test can act between the send and the
/// answer.
class SettingsWrites extends FakeRepository {
  SettingsWrites({this.hold = false});

  final bool hold;
  final bodies = <AdminSettingsChange>[];
  final _gates = <Completer<void>>[];
  var _released = 0;

  void release() => _gates[_released++].complete();

  /// Lets the oldest held write go as a refusal.
  void refuse(WaxDeckApiException error) =>
      _gates[_released++].completeError(error);

  @override
  Future<AdminSettings> putAdminSettings(AdminSettingsChange change) async {
    bodies.add(change);
    if (hold) {
      final gate = Completer<void>();
      _gates.add(gate);
      await gate.future;
    }
    return super.putAdminSettings(change);
  }
}
