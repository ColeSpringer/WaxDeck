import 'dart:async';
import 'dart:io';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/artwork/artwork_store.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/auth/connect_server_screen.dart';
import 'package:waxdeck/src/auth/join_link_provider.dart';
import 'package:waxdeck/src/auth/join_screen.dart';
import 'package:waxdeck/src/auth/own_join_request.dart';
import 'package:waxdeck/src/auth/credential_store.dart';
import 'package:waxdeck/src/auth/server_address.dart';
import 'package:waxdeck/src/downloads/downloads_controller.dart';
import 'package:waxdeck/src/downloads/download_notices.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/l10n/off_tree.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/settings/client_settings_providers.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'join_support.dart';
import 'wax_finders.dart';

void main() {
  const health = ServerHealth(status: 'ok', version: 'test', apiVersion: 1);

  Future<void> mount(
    WidgetTester tester, {
    required CredentialStorePort store,
    required Future<ServerHealth> Function(String) probe,
  }) => mountApp(
    tester,
    const ConnectServerScreen(),
    container: appContainer(
      credentials: store,
      extra: [
        bootServerAddressProvider.overrideWithValue(null),
        serverProbeProvider.overrideWithValue(probe),
      ],
    ),
  );

  testWidgets('a reachable address is adopted and the token dropped', (
    tester,
  ) async {
    final store = InMemoryCredentialStore()..token = 'stale-token';
    final probed = <String>[];
    await mount(
      tester,
      store: store,
      probe: (base) async {
        probed.add(base);
        if (base == 'http://wax.example.com') return health;
        throw const WaxDeckApiException(code: 'transport', message: 'no route');
      },
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.connectServerAddress),
      'wax.example.com',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.connectServerSubmit),
    );
    await tester.pumpAndSettle();

    // https was tried first and refused; http answered and won.
    expect(probed, ['https://wax.example.com', 'http://wax.example.com']);
    expect(store.serverAddress, 'http://wax.example.com');
    expect(
      store.token,
      isNull,
      reason: 'a token minted elsewhere is never presented to this server',
    );
  });

  group('an invite link in the field', () {
    Future<ProviderContainer> paste(
      WidgetTester tester,
      String text, {
      required List<String> probed,
      FakeJoinLinkStore? links,
      FakeRepository? repo,
      bool answers = true,
    }) async {
      final container = appContainer(
        repo: repo,
        extra: [
          bootServerAddressProvider.overrideWithValue(null),
          joinLinkStoreProvider.overrideWithValue(links ?? FakeJoinLinkStore()),
          serverProbeProvider.overrideWithValue((base) async {
            probed.add(base);
            if (answers) return health;
            throw const WaxDeckApiException(
              code: 'transport',
              message: 'no route',
            );
          }),
        ],
      );
      await pumpWholeApp(tester, container: container);
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.connectServerAddress),
        text,
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.connectServerSubmit),
      );
      await tester.pumpAndSettle();
      return container;
    }

    testWidgets('connects to its address alone and joins', (tester) async {
      final probed = <String>[];
      final links = FakeJoinLinkStore();
      final repo = FakeRepository();
      final token = (await repo.createInvite()).token;
      final container = await paste(
        tester,
        ' https://example.com/wax/join#$token \n',
        probed: probed,
        links: links,
        repo: repo,
      );
      expect(probed, ['https://example.com/wax']);
      expect(container.read(serverAddressProvider), 'https://example.com/wax');
      expect(links.kept, token);
      expect(
        container.read(routerProvider).state.uri.toString(),
        WaxRoute.join,
      );
      expect(find.byType(JoinScreen), findsOneWidget);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.joinSubmit),
        findsOneWidget,
      );
    });

    testWidgets('one that answers nothing adopts and keeps nothing', (
      tester,
    ) async {
      final probed = <String>[];
      final links = FakeJoinLinkStore();
      final container = await paste(
        tester,
        'http://nas.local:4420/join#wxi_abc',
        probed: probed,
        links: links,
        answers: false,
      );
      expect(probed, ['http://nas.local:4420']);
      expect(container.read(serverAddressProvider), isNull);
      expect(links.kept, isNull);
      expect(
        find.text('No WaxDeck server answered at that address'),
        findsOneWidget,
      );
    });

    testWidgets('one in hand stays with the server it was for', (tester) async {
      final links = FakeJoinLinkStore('wxi_abc');
      final container = await paste(
        tester,
        'http://nas.local:4420',
        probed: [],
        links: links,
      );
      expect(container.read(joinLinkProvider), isNull);
      expect(links.kept, isNull);
    });

    testWidgets('a code with no address is no server', (tester) async {
      final probed = <String>[];
      await paste(tester, 'wxi_abc', probed: probed);
      expect(probed, isEmpty);
      expect(
        find.text('That does not look like a server address'),
        findsOneWidget,
      );
    });

    testWidgets('the field says it takes one', (tester) async {
      await paste(tester, '', probed: []);
      expect(find.text('Server address or invite link'), findsWidgets);
    });
  });

  testWidgets('an unreachable address reports and adopts nothing', (
    tester,
  ) async {
    final store = InMemoryCredentialStore();
    await mount(
      tester,
      store: store,
      probe: (_) async => throw const WaxDeckApiException(
        code: 'transport-timeout',
        message: 'timed out',
      ),
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.connectServerAddress),
      'wax.example.com',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.connectServerSubmit),
    );
    await tester.pumpAndSettle();

    expect(
      find.byKey(const Key(SemanticsIds.connectServerError)),
      findsOneWidget,
    );
    expect(store.serverAddress, isNull);
  });

  testWidgets('junk is refused before any probe fires', (tester) async {
    var probes = 0;
    await mount(
      tester,
      store: InMemoryCredentialStore(),
      probe: (_) async {
        probes++;
        return health;
      },
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.connectServerAddress),
      'not an address',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.connectServerSubmit),
    );
    await tester.pumpAndSettle();

    expect(probes, 0);
    expect(
      find.byKey(const Key(SemanticsIds.connectServerError)),
      findsOneWidget,
    );
  });
  testWidgets('forgetting is offered only for a stored address', (
    tester,
  ) async {
    await mount(
      tester,
      store: InMemoryCredentialStore(),
      probe: (_) async => health,
    );

    expect(
      find.byKey(const Key(SemanticsIds.connectServerForget)),
      findsNothing,
    );
  });

  testWidgets('forget wipes the mirror, downloads and artwork and drops the '
      'address', (tester) async {
    const address = 'http://wax.example.com';
    final store = InMemoryCredentialStore()
      ..token = 'token'
      ..serverAddress = address;
    final db = inMemoryMirrorDatabase();
    addTearDown(db.close);
    await db
        .into(db.mirrorItems)
        .insert(
          MirrorItemsCompanion.insert(
            pid: 'tr-A',
            ulid: 'A',
            mediaType: 'music',
            title: 'Alpha',
            durationMs: 1000,
            sortKey: 'alpha',
          ),
        );
    final dir = Directory.systemTemp.createTempSync('waxdeck-forget');
    addTearDown(() => dir.deleteSync(recursive: true));
    final file = File('${dir.path}/e.flac')..writeAsStringSync('bytes');
    await db
        .into(db.downloadRecords)
        .insert(
          DownloadRecordsCompanion.insert(
            pid: 'tr-A',
            fileIndex: 0,
            essenceHash: 'e',
            etag: '1',
            fileName: 'e.flac',
            localPath: file.path,
            sizeBytes: 1,
            state: 'complete',
          ),
        );
    final downloads = BackgroundDownloadManager(
      db: db,
      repository: FakeRepository.new,
      engine: _NoTransfers(),
      copy: () => downloadCopy(l10nFor(const [Locale('en')])),
    );
    addTearDown(downloads.dispose);
    final artwork = FakeArtworkStore();
    final links = FakeJoinLinkStore('wxi_abc');
    final container = appContainer(
      credentials: store,
      artwork: artwork,
      downloads: downloads,
      mirror: db,
      extra: [
        bootServerAddressProvider.overrideWithValue(address),
        serverProbeProvider.overrideWithValue((_) async => health),
        joinLinkStoreProvider.overrideWithValue(links),
      ],
    );
    await container
        .read(ownJoinRequestProvider.notifier)
        .keep(address, const OwnJoinRequest(username: 'sam', secret: 'wxr_a'));
    await mountApp(tester, const ConnectServerScreen(), container: container);
    // The app has read the session by the time this screen is reachable,
    // and the stored token is dead: its account's covers went then.
    await tester.runAsync(() => container.read(authControllerProvider.future));
    final forgottenAtLaunch = artwork.forgotten;
    expect(forgottenAtLaunch, 1);

    await tester.tap(find.byKey(const Key(SemanticsIds.connectServerForget)));
    await tester.pumpAndSettle();
    await tester.tap(
      find.byKey(const Key(SemanticsIds.connectServerForgetConfirm)),
    );
    // The unlink is real IO, which fake time does not wait for.
    for (var i = 0; i < 100 && store.serverAddress != null; i++) {
      await tester.runAsync(
        () => Future<void>.delayed(const Duration(milliseconds: 10)),
      );
      await tester.pump();
    }
    await tester.pumpAndSettle();

    expect(
      file.existsSync(),
      isFalse,
      reason: 'its bytes go before its record',
    );
    expect(artwork.unpinned, ['tr-A']);
    expect(artwork.forgotten, forgottenAtLaunch + 1);
    expect(await db.select(db.mirrorItems).get(), isEmpty);
    expect(store.serverAddress, isNull);
    expect(store.token, isNull);
    expect(
      find.byKey(const Key(SemanticsIds.connectServerForget)),
      findsNothing,
    );
    final field = tester.widget<WaxTextField>(
      waxControl<WaxTextField>(SemanticsIds.connectServerAddress),
    );
    expect(field.controller!.text, isEmpty);
    expect(links.kept, isNull);
    expect(
      await container
          .read(clientSettingsStoreProvider)
          .read(ClientSettingKeys.joinRequestOf(address)),
      isNull,
    );
  });
  group('forgetting', () {
    const address = 'http://wax.example.com';
    late InMemoryCredentialStore store;
    late MirrorDatabase db;
    late Directory dir;

    setUp(() {
      store = InMemoryCredentialStore()
        ..token = 'token'
        ..serverAddress = address;
      db = inMemoryMirrorDatabase();
      dir = Directory.systemTemp.createTempSync('waxdeck-forget');
    });

    tearDown(() async {
      await db.close();
      dir.deleteSync(recursive: true);
    });

    Future<File> held(String pid) async {
      final file = File('${dir.path}/$pid.flac')..writeAsStringSync('bytes');
      await db
          .into(db.downloadRecords)
          .insert(
            DownloadRecordsCompanion.insert(
              pid: pid,
              fileIndex: 0,
              essenceHash: pid,
              etag: '1',
              fileName: '$pid.flac',
              localPath: file.path,
              sizeBytes: 1,
              state: 'complete',
            ),
          );
      return file;
    }

    BackgroundDownloadManager manager() {
      final downloads = BackgroundDownloadManager(
        db: db,
        repository: FakeRepository.new,
        engine: _NoTransfers(),
        copy: () => downloadCopy(l10nFor(const [Locale('en')])),
      );
      addTearDown(downloads.dispose);
      return downloads;
    }

    var probes = 0;

    Future<ProviderContainer> pump(
      WidgetTester tester, {
      required DownloadManagerPort downloads,
      ArtworkStore? artwork,
    }) async {
      probes = 0;
      final container = appContainer(
        credentials: store,
        artwork: artwork,
        downloads: downloads,
        mirror: db,
        extra: [
          bootServerAddressProvider.overrideWithValue(address),
          serverProbeProvider.overrideWithValue((_) async {
            probes++;
            return health;
          }),
        ],
      );
      await mountApp(tester, const ConnectServerScreen(), container: container);
      return container;
    }

    /// Confirms a forget and lets its real file IO run out.
    Future<void> confirm(WidgetTester tester) async {
      await tester.tap(find.byKey(const Key(SemanticsIds.connectServerForget)));
      await tester.pumpAndSettle();
      await tester.tap(
        find.byKey(const Key(SemanticsIds.connectServerForgetConfirm)),
      );
      for (var i = 0; i < 100 && store.serverAddress != null; i++) {
        await tester.runAsync(
          () => Future<void>.delayed(const Duration(milliseconds: 10)),
        );
        await tester.pump();
      }
      await tester.pumpAndSettle();
    }

    testWidgets('reaches a download the listing had not seen', (tester) async {
      final first = await held('tr-A');
      final container = await pump(tester, downloads: manager());
      await tester.runAsync(() => container.read(downloadsProvider.future));
      final second = await held('tr-B');

      await confirm(tester);

      expect(first.existsSync(), isFalse);
      expect(second.existsSync(), isFalse);
    });

    testWidgets('clears pinned covers while their records remain', (
      tester,
    ) async {
      await held('tr-A');
      await db
          .into(db.artworkPins)
          .insert(
            ArtworkPinsCompanion.insert(
              pid: 'tr-A',
              sizePx: 256,
              artUrl: '/art',
              etag: '1',
              localPath: '${dir.path}/art',
              sizeBytes: 1,
              pinnedAt: DateTime.utc(2026, 9, 26),
            ),
          );
      final artwork = _PinCountingArtwork(db);
      await pump(tester, downloads: manager(), artwork: artwork);

      await confirm(tester);

      expect(artwork.pinsAtForget, 1);
    });

    testWidgets('nothing else can be asked while it runs', (tester) async {
      final downloads = FakeDownloads(
        items: const [
          DownloadedItem(pid: 'tr-A', sizeBytes: 1, files: 1, complete: true),
        ],
      )..removeGate = Completer<void>();
      addTearDown(downloads.dispose);
      await pump(tester, downloads: downloads);

      await tester.tap(find.byKey(const Key(SemanticsIds.connectServerForget)));
      await tester.pumpAndSettle();
      await tester.tap(
        find.byKey(const Key(SemanticsIds.connectServerForgetConfirm)),
      );
      await tester.pump();
      await tester.pump();

      final connect = tester.widget<WaxButton>(
        waxControl<WaxButton>(SemanticsIds.connectServerSubmit),
      );
      final forget = tester.widget<WaxButton>(
        find.byKey(const Key(SemanticsIds.connectServerForget)),
      );
      expect(connect.onPressed, isNull);
      expect(forget.onPressed, isNull);
      await tester.showKeyboard(
        find.bySemanticsIdentifier(SemanticsIds.connectServerAddress),
      );
      await tester.testTextInput.receiveAction(TextInputAction.done);
      await tester.pump();
      expect(probes, 0, reason: 'the field submits past the button');
      downloads.removeGate!.complete();
      await tester.pumpAndSettle();
    });

    testWidgets('a forget that fails once the screen has gone says so in the '
        'shell', (tester) async {
      const refusal = WaxDeckApiException(code: 'io', message: 'busy');
      final gate = Completer<void>();
      final downloads =
          FakeDownloads(
              items: const [
                DownloadedItem(
                  pid: 'tr-A',
                  sizeBytes: 1,
                  files: 1,
                  complete: true,
                ),
              ],
            )
            ..removeGate = gate
            ..removeError = refusal;
      addTearDown(downloads.dispose);
      final container = await pump(tester, downloads: downloads);

      await tester.tap(find.byKey(const Key(SemanticsIds.connectServerForget)));
      await tester.pumpAndSettle();
      await tester.tap(
        find.byKey(const Key(SemanticsIds.connectServerForgetConfirm)),
      );
      await tester.pump();
      await leaveScreen(tester, container);
      gate.complete();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(
        shellMessageText(container.read(shellMessagesProvider)),
        explainError(AppLocalizationsEn(), refusal),
      );
      expect(store.serverAddress, address);
    });

    testWidgets('a forget that fails says so and keeps the address', (
      tester,
    ) async {
      final downloads = FakeDownloads(
        items: const [
          DownloadedItem(pid: 'tr-A', sizeBytes: 1, files: 1, complete: true),
        ],
      )..removeError = const WaxDeckApiException(code: 'io', message: 'busy');
      addTearDown(downloads.dispose);
      await pump(tester, downloads: downloads);

      await tester.tap(find.byKey(const Key(SemanticsIds.connectServerForget)));
      await tester.pumpAndSettle();
      await tester.tap(
        find.byKey(const Key(SemanticsIds.connectServerForgetConfirm)),
      );
      await tester.pumpAndSettle();

      expect(
        find.byKey(const Key(SemanticsIds.connectServerError)),
        findsOneWidget,
      );
      expect(store.serverAddress, address);
    });
  });
}

/// Counts the pin records left when the covers are forgotten, which is
/// how the real store finds the files to delete.
class _PinCountingArtwork extends FakeArtworkStore {
  _PinCountingArtwork(this.db);

  final MirrorDatabase db;
  int? pinsAtForget;

  @override
  Future<void> forgetEverything() async {
    pinsAtForget = (await db.select(db.artworkPins).get()).length;
    await super.forgetEverything();
  }
}

/// An engine with nothing in flight, under the real manager.
class _NoTransfers implements TransferEnginePort {
  @override
  Stream<TransferEvent> get events => const Stream<TransferEvent>.empty();

  @override
  Future<List<TrackedTransfer>> trackedTransfers() async => const [];

  @override
  Future<String?> mediaDirectory() async => null;

  @override
  Future<void> recover() async {}

  @override
  Future<void> inFront(bool front) async {}

  @override
  Future<void> describe(TransferGroup group) async {}

  @override
  Future<String> start(TransferRequest request) async => 'task';

  @override
  Future<void> stopped(String taskId) async {}

  @override
  Future<void> pause(String taskId) async {}

  @override
  Future<bool> resume(
    String taskId, {
    required String url,
    int? maxKbps,
  }) async => true;

  @override
  Future<void> cancel(List<String> taskIds) async {}

  @override
  Future<NotificationPermission> notificationPermission() async =>
      NotificationPermission.granted;

  @override
  Future<NotificationPermission> requestNotificationPermission() async =>
      NotificationPermission.granted;

  @override
  void dispose() {}
}
