import 'dart:async';

import 'package:flutter/semantics.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
// Override lives here rather than in the root library.
import 'package:flutter_riverpod/misc.dart' show Override;
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/connect/connect_bus.dart';
import 'package:waxdeck/src/connect/connect_providers.dart';
import 'package:waxdeck/src/connect/device_picker.dart';
import 'package:waxdeck/src/connect/remote_screen.dart';
import 'package:waxdeck/src/connect/remote_session.dart';
import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/music/music_controllers.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/radio/radio_controller.dart';
import 'package:waxdeck/src/queue/queue_item.dart';
import 'package:waxdeck/src/shell/adaptive_shell.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'left_page.dart';
import 'app_host.dart';
import 'fakes.dart';
import 'player_host.dart';
import 'wax_finders.dart';

const _endpoint = PlayerEndpoint(
  id: 'pe-speaker',
  kind: 'cast',
  name: 'Kitchen speaker',
  online: true,
  shared: true,
  mine: false,
  volumeControl: true,
  rateControl: false,
);

const _offline = PlayerEndpoint(
  id: 'pe-porch',
  kind: 'dlna',
  name: 'Porch radio',
  online: false,
  shared: true,
  mine: false,
  volumeControl: false,
  rateControl: false,
);

PlaybackSessionInfo _session({
  bool playing = true,
  String? endpointName = 'Kitchen speaker',
  String? artist,
  String pid = 'tr-x',
}) => PlaybackSessionInfo(
  id: 'ps-remote',
  endpointId: 'pe-speaker',
  endpointName: endpointName,
  mine: true,
  authority: 'remote',
  playing: playing,
  index: 0,
  positionMs: 1000,
  positionAt: DateTime.now().toUtc(),
  rate: 1,
  volume: 0.8,
  queueVersion: 1,
  entries: [
    PlaybackSessionEntry(
      pid: pid,
      title: 'Alpha',
      artist: artist,
      durationMs: 30000,
    ),
  ],
);

/// Somebody else's paused session whose current entry is outside this
/// account's grants, as the server sends it: the slot kept and emptied.
PlaybackSessionInfo _hiddenSlot() => PlaybackSessionInfo(
  id: 'ps-ana',
  endpointId: 'pe-speaker',
  endpointName: 'Kitchen speaker',
  mine: false,
  ownerName: 'ana',
  authority: 'remote',
  playing: false,
  index: 0,
  positionMs: 1000,
  positionAt: DateTime.now().toUtc(),
  rate: 1,
  queueVersion: 1,
  entries: const [
    PlaybackSessionEntry(pid: '', title: ''),
    PlaybackSessionEntry(pid: 'tr-x', title: 'Alpha', durationMs: 30000),
  ],
);

class _PickerHost extends ConsumerWidget {
  const _PickerHost({
    this.currentPid = 'tr-current',
    this.from = CastSource.here,
  });

  final String? currentPid;
  final CastSource from;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    return Scaffold(
      body: Center(
        child: ElevatedButton(
          onPressed: () => showDevicePicker(
            context,
            from: from,
            currentPid: currentPid,
            positionMs: 5000,
          ),
          child: const Text('open'),
        ),
      ),
    );
  }
}

/// The same container the player tests build, which is the one every
/// surface here needs: a repository and an engine.
ProviderContainer _container({
  required FakeRepository repo,
  List<Override> extra = const <Override>[],
}) => playbackContainer(repo: repo, engine: FakeEngine(), extra: extra);

void main() {
  group('a command a device refused', () {
    const verbs = ['toggle', 'next', 'previous', 'seek', 'stop', 'here'];
    void refuse(ProviderContainer container) => keepProblems(
      container,
      ShellChannel.remote,
      [for (final verb in verbs) '$verb:pe-speaker', 'toggle:pe-porch'],
    );
    final signedIn = [signedInAccountProvider.overrideWith((ref) => 'us-1')];

    testWidgets('is settled as a session starts there', (tester) async {
      final repo = FakeRepository(items: [testItem('tr-current')])
        ..playerEndpoints = [_endpoint];
      final container = _container(repo: repo, extra: signedIn);
      await mountApp(tester, const _PickerHost(), container: container);
      refuse(container);
      await tester.tap(find.text('open'));
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-speaker')),
      );
      await tester.pumpAndSettle();
      expect(bellWords(container), ['remote toggle:pe-porch']);
    });

    testWidgets('is settled as its session moves to another', (tester) async {
      final repo = FakeRepository(items: [testItem('tr-x')])
        ..playerEndpoints = [
          _endpoint,
          const PlayerEndpoint(
            id: 'pe-attic',
            kind: 'cast',
            name: 'Attic',
            online: true,
            shared: true,
            mine: false,
            volumeControl: true,
            rateControl: false,
          ),
        ];
      final container = _container(repo: repo, extra: signedIn);
      container.read(remoteSessionProvider.notifier).adopt(_session());
      await mountApp(
        tester,
        const _PickerHost(from: CastSource.elsewhere),
        container: container,
      );
      refuse(container);
      await tester.tap(find.text('open'));
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-attic')),
      );
      await tester.pumpAndSettle();
      expect(repo.transferPlaybackSessionCalls, hasLength(1));
      expect(bellWords(container), ['remote toggle:pe-porch']);
      container.read(remoteSessionProvider.notifier).release();
    });

    for (final (id, what) in const [
      (SemanticsIds.remoteStopThere, 'stopped'),
      (SemanticsIds.remotePlayHere, 'brought here'),
      (SemanticsIds.remoteLeave, 'left playing'),
    ]) {
      testWidgets('is settled as its session is $what', (tester) async {
        final repo = FakeRepository(items: [testItem('tr-x')]);
        final container = _container(repo: repo, extra: signedIn);
        container.read(remoteSessionProvider.notifier).adopt(_session());
        container.read(connectControllerProvider).endpointId.value = 'pe-me';
        await mountApp(
          tester,
          const RemoteControlScreen(),
          container: container,
          pushed: true,
        );
        await tester.pump();
        refuse(container);
        await tester.tap(find.bySemanticsIdentifier(id));
        await tester.pumpAndSettle();
        expect(bellWords(container), ['remote toggle:pe-porch']);
      });
    }

    testWidgets('is settled as its session is left playing from the picker', (
      tester,
    ) async {
      final repo = FakeRepository(items: [testItem('tr-current')])
        ..playerEndpoints = [_endpoint];
      final container = _container(repo: repo, extra: signedIn);
      container.read(remoteSessionProvider.notifier).adopt(_session());
      await mountApp(tester, const _PickerHost(), container: container);
      refuse(container);
      await tester.tap(find.text('open'));
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.pickerThisDevice),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.remoteLeave));
      await tester.pumpAndSettle();
      expect(bellWords(container), ['remote toggle:pe-porch']);
    });
  });

  testWidgets('the picker lists endpoints and starts playback there', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = [_endpoint];
    final container = _container(repo: repo);
    await mountApp(tester, const _PickerHost(), container: container);
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    expect(find.text('Kitchen speaker'), findsOneWidget);
    // Grouped by what an endpoint is, so a cast device sits under the
    // speakers heading rather than in one flat list.
    expect(find.text('Speakers and displays'), findsOneWidget);
    // The capability hint the picker promises, so "can I turn this down?"
    // is answered before the trip rather than after it.
    expect(find.text('Remote volume control'), findsOneWidget);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-speaker')),
    );
    await tester.pumpAndSettle();

    // No reported mirror session exists, so the tap creates a session
    // with the current item and position.
    expect(repo.createPlaybackSessionCalls, hasLength(1));
    final call = repo.createPlaybackSessionCalls.single;
    expect(call.endpointId, 'pe-speaker');
    expect(call.itemPids, ['tr-current']);
    expect(call.positionMs, 5000);
    expect(
      shellMessageText(raisedMessage(tester)),
      'Playing on Kitchen speaker',
    );

    // Starting playback elsewhere is what the shell now follows: the bar's
    // remote face and the remote screen both read this.
    expect(container.read(remoteSessionProvider)?.id, 'ps-created');
  });

  testWidgets('this device says it is playing only while it is', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = [_endpoint];
    final container = _container(repo: repo);
    await mountApp(
      tester,
      const _PickerHost(currentPid: null),
      container: container,
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    expect(find.text('This device'), findsOneWidget);
    expect(find.text('Playing here'), findsNothing);

    PlayerHarness(container).play([testItem('tr-current')]);
    await tester.pumpAndSettle();
    expect(find.text('Playing here'), findsOneWidget);
  });

  // Both faces can be live at once, so which session moves is the face's
  // answer: inferring it sent the observed session to the picked endpoint
  // and left the album playing here where it was.
  testWidgets('casting from here moves what is here, not what is elsewhere', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = [_endpoint];
    final container = _container(repo: repo);
    // A session in the kitchen while an album plays here.
    container.read(remoteSessionProvider.notifier).adopt(_session());

    await mountApp(tester, const _PickerHost(), container: container);
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-speaker')),
    );
    await tester.pumpAndSettle();

    // The local item went, and the kitchen session was left alone.
    expect(repo.transferPlaybackSessionCalls, isEmpty);
    expect(repo.createPlaybackSessionCalls, hasLength(1));
    expect(repo.createPlaybackSessionCalls.single.itemPids, ['tr-current']);
  });

  testWidgets('casting from a playing device hands the whole queue over, '
      'and silences it', (tester) async {
    // A device plays one thing. Casting from one that is playing is a
    // handoff: the queue, index, position, and modes move to the target
    // and this device goes quiet - it used to create a session for the
    // one item the row named, leave everything after it behind, and go
    // on playing the album into the room it had just left.
    final repo = FakeRepository(items: [testItem('tr-one'), testItem('tr-two')])
      ..playerEndpoints = [_endpoint];
    final sent = <Map<String, Object?>>[];
    final container = _container(
      repo: repo,
      extra: [
        connectSenderProvider.overrideWithValue(
          ConnectSender()
            ..impl = (frame) {
              sent.add(Map.of(frame));
              return true;
            },
        ),
      ],
    );
    final connect = container.read(connectControllerProvider);
    final started = connect.start();
    final register = sent.firstWhere((f) => f['type'] == 'register-endpoint');
    container.read(connectBusProvider).handleFrame({
      'type': 'ack',
      'id': register['id'],
      'endpointId': 'pe-me',
    });
    await started;

    final harness = PlayerHarness(container);
    harness.play([testItem('tr-one'), testItem('tr-two')], startIndex: 1);
    await mountApp(
      tester,
      const _PickerHost(currentPid: 'tr-two'),
      container: container,
    );
    await tester.pumpAndSettle();
    container.read(queueControllerProvider.notifier).setRepeat(QueueRepeat.all);
    await tester.pumpAndSettle();

    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-speaker')),
    );
    await tester.pumpAndSettle();

    final call = repo.createPlaybackSessionCalls.single;
    expect(call.itemPids, ['tr-one', 'tr-two']);
    expect(call.index, 1);
    expect(call.repeat, 'all');
    expect(call.shuffle, isFalse);
    expect(call.rate, 1.0);
    expect(call.source?.kind, 'single');
    // Named itself, so the server can end a mirror session this client
    // never learned the id of.
    expect(call.handoffFrom, 'pe-me');

    // And it stopped: the bar's precedence puts local playback over the
    // remote face, so a device still playing would go on naming its own
    // queue while the sound came out of another room.
    expect(container.read(queueControllerProvider).isEmpty, isTrue);
    expect(connect.mirrorSessionId, isNull);
    expect(container.read(remoteSessionProvider)?.id, 'ps-created');
  });

  testWidgets('a transfer of a session the server has lost falls through to '
      'a fresh one', (tester) async {
    // The id is the client's memory of an answer, and the server can
    // have moved on: a restart, a session ended from another controller.
    // That is not a refusal to report, it is the create path.
    final repo = FakeRepository(items: [testItem('tr-one')])
      ..playerEndpoints = [_endpoint]
      ..transferSessionError = const WaxDeckApiException(
        code: 'not-found',
        message: 'no such session',
        statusCode: 404,
      );
    final container = _container(repo: repo);
    container.read(connectControllerProvider).mirrorSessionId = 'ps-gone';

    final harness = PlayerHarness(container);
    harness.play([testItem('tr-one')]);
    await mountApp(
      tester,
      const _PickerHost(currentPid: 'tr-one'),
      container: container,
    );
    await tester.pumpAndSettle();

    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-speaker')),
    );
    await tester.pumpAndSettle();

    expect(repo.transferPlaybackSessionCalls, hasLength(1));
    expect(repo.createPlaybackSessionCalls, hasLength(1));
    expect(
      shellMessageText(raisedMessage(tester)),
      'Playing on Kitchen speaker',
    );
  });

  // Somebody else's session on a shared device can hold an item outside
  // this account's library grants: the server keeps its slot and empties
  // it, and a slot with nothing in it reads as playing, never as a blank.
  testWidgets('a hidden slot playing elsewhere is listed as playing', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = [_endpoint]
      ..playbackSessions = [_hiddenSlot()];
    final container = _container(repo: repo);

    await mountApp(tester, const _PickerHost(), container: container);
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    final row = tester.widget<WaxOptionRow>(
      find.ancestor(
        of: find.bySemanticsIdentifier(SemanticsIds.session('ps-ana')),
        matching: find.byType(WaxOptionRow),
      ),
    );
    expect(row.title, 'Playing');
  });

  testWidgets('a hidden slot under remote control reads as playing', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-x')])
      ..playerEndpoints = [_endpoint];
    final container = _container(repo: repo);
    container.read(remoteSessionProvider.notifier).adopt(_hiddenSlot());

    await mountApp(
      tester,
      const RemoteControlScreen(),
      container: container,
      pushed: true,
    );
    await tester.pump();

    expect(find.text('Playing'), findsOneWidget);
    expect(find.text(''), findsNothing);
  });

  testWidgets('taking the room back from the picker asks with house buttons', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = [_endpoint];
    final container = _container(repo: repo);
    container.read(remoteSessionProvider.notifier).adopt(_session());

    await mountApp(tester, const _PickerHost(), container: container);
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.pickerThisDevice));
    await tester.pumpAndSettle();

    expect(
      find.descendant(
        of: find.byType(AlertDialog),
        matching: find.byType(WaxButton),
      ),
      findsNWidgets(3),
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.remoteStopThere));
    await tester.pumpAndSettle();

    expect(repo.deletePlaybackSessionCalls, ['ps-remote']);
    expect(container.read(remoteSessionProvider), isNull);
  });

  testWidgets('the picker during live radio says where a station stays', (
    tester,
  ) async {
    // A station is not a session and does not travel. The sheet says so
    // once rather than offering a handoff that would hand over silence,
    // and the sessions running elsewhere stay controllable from here.
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = [_endpoint, _offline]
      ..playbackSessions = [_session()];
    final station = RadioStation(
      pid: 'rs-1',
      name: 'Nightjar FM',
      streamUrl: 'https://stream.example/rs-1',
      createdAt: DateTime.utc(2026, 7, 1),
    );
    repo.radioStationsByPid['rs-1'] = station;
    final container = _container(repo: repo);
    await container.read(radioPlaybackProvider.notifier).play(station);

    await mountApp(tester, const _PickerHost(), container: container);
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    expect(find.text('Playing radio here'), findsOneWidget);
    expect(
      find.text('Stations play on the device that tuned them'),
      findsOneWidget,
    );
    final row = tester.widget<WaxOptionRow>(
      find.ancestor(
        of: find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-speaker')),
        matching: find.byType(WaxOptionRow),
      ),
    );
    expect(row.onTap, isNull);
    expect(row.enabled, isFalse);
    // The sentence is said once at the sheet's top, not under each row,
    // and an online row nothing can be sent to draws no endpoint line.
    expect(row.subtitle, isNull);
    final offline = tester.widget<WaxOptionRow>(
      find.ancestor(
        of: find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-porch')),
        matching: find.byType(WaxOptionRow),
      ),
    );
    expect(offline.subtitle, isNotNull);

    // A session somewhere else is still somewhere else, and still
    // controllable from here.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.session('ps-remote')),
      findsOneWidget,
    );

    await container.read(radioPlaybackProvider.notifier).stop();
    await tester.pumpAndSettle();
  });

  testWidgets('a station here says nothing about a session over there', (
    tester,
  ) async {
    // The sheet opened over the kitchen's session is about the kitchen.
    // What is playing on this device is beside the point, and refusing
    // to move that session between two other endpoints - with a
    // sentence about stations under every row - takes a control away
    // for no reason and explains it with a non-sequitur.
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = [_endpoint];
    final station = RadioStation(
      pid: 'rs-1',
      name: 'Nightjar FM',
      streamUrl: 'https://stream.example/rs-1',
      createdAt: DateTime.utc(2026, 7, 1),
    );
    repo.radioStationsByPid['rs-1'] = station;
    final container = _container(repo: repo);
    await container.read(radioPlaybackProvider.notifier).play(station);
    container.read(remoteSessionProvider.notifier).adopt(_session());

    await mountApp(
      tester,
      const _PickerHost(from: CastSource.elsewhere),
      container: container,
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    expect(
      find.text('Stations play on the device that tuned them'),
      findsNothing,
    );
    expect(find.text('Take over, or leave it playing'), findsNothing);
    final row = tester.widget<WaxOptionRow>(
      find.ancestor(
        of: find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-speaker')),
        matching: find.byType(WaxOptionRow),
      ),
    );
    expect(row.enabled, isTrue);

    await container.read(radioPlaybackProvider.notifier).stop();
    await tester.pumpAndSettle();
  });

  // The server answers a transfer to the current endpoint with a 200
  // no-op, so a live row there is a control that does nothing.
  testWidgets('the endpoint a session is already on is not a control', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-x')])
      ..playerEndpoints = [_endpoint];
    final container = _container(repo: repo);
    container.read(remoteSessionProvider.notifier).adopt(_session());

    await mountApp(
      tester,
      const _PickerHost(currentPid: null, from: CastSource.elsewhere),
      container: container,
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    final row = find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-speaker'));
    expect(row, findsOneWidget);
    expect(
      tester
          .getSemantics(row)
          .getSemanticsData()
          .hasAction(SemanticsAction.tap),
      isFalse,
      reason: 'the endpoint the session is on offers no trip to itself',
    );
    // The row is inert, so the miss is the point: nothing may answer it.
    await tester.tap(row, warnIfMissed: false);
    await tester.pumpAndSettle();
    expect(repo.transferPlaybackSessionCalls, isEmpty);
  });

  // What a row says under a device's name, in the app's language: every
  // line, and none for a device nobody is on that takes no control.
  for (final (locale, lines) in const [
    (
      Locale('en'),
      [
        'Offline',
        'Remote volume control',
        'Remote speed control',
        'Remote volume and speed control',
        'In use',
        'In use, volume control',
        'In use, speed control',
        'In use, volume and speed control',
      ],
    ),
    (
      Locale('es'),
      [
        'Sin conexión',
        'Control remoto de volumen',
        'Control remoto de velocidad',
        'Control remoto de volumen y velocidad',
        'En uso',
        'En uso, control de volumen',
        'En uso, control de velocidad',
        'En uso, control de volumen y velocidad',
      ],
    ),
  ]) {
    testWidgets('a device row says what it can be told '
        '(${locale.languageCode})', (tester) async {
      tester.view.physicalSize = const Size(800, 3000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      PlayerEndpoint endpoint(
        int n, {
        bool online = true,
        bool volume = false,
        bool speed = false,
        bool inUse = false,
      }) => PlayerEndpoint(
        id: 'pe-$n',
        kind: 'cast',
        name: 'Speaker $n',
        online: online,
        shared: true,
        mine: false,
        volumeControl: volume,
        rateControl: speed,
        activeSessionId: inUse ? 'ps-$n' : null,
      );
      final repo = FakeRepository(items: [testItem('tr-current')])
        ..playerEndpoints = [
          endpoint(1, online: false),
          endpoint(2, volume: true),
          endpoint(3, speed: true),
          endpoint(4, volume: true, speed: true),
          endpoint(5, inUse: true),
          endpoint(6, volume: true, inUse: true),
          endpoint(7, speed: true, inUse: true),
          endpoint(8, volume: true, speed: true, inUse: true),
          endpoint(9),
        ];
      await mountApp(
        tester,
        const _PickerHost(),
        container: _container(repo: repo),
        locale: locale,
      );
      await tester.tap(find.text('open'));
      await tester.pumpAndSettle();

      Finder row(int n) =>
          find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-$n'));
      for (final (i, line) in lines.indexed) {
        expect(
          find.descendant(of: row(i + 1), matching: find.text(line)),
          findsOneWidget,
          reason: 'pe-${i + 1}',
        );
      }
      expect(
        tester
            .widget<WaxOptionRow>(
              find.ancestor(of: row(9), matching: find.byType(WaxOptionRow)),
            )
            .subtitle,
        isNull,
      );
    });
  }

  testWidgets('an offline endpoint says why rather than disappearing', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = [_offline];
    await mountApp(
      tester,
      const _PickerHost(),
      container: _container(repo: repo),
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    expect(find.text('Porch radio'), findsOneWidget);
    expect(find.text('Offline'), findsOneWidget);
    expect(
      tester
          .getSemantics(
            find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-porch')),
          )
          .getSemanticsData()
          .hasAction(SemanticsAction.tap),
      isFalse,
      reason: 'an offline endpoint offers no trip',
    );
    // An offline row is inert, so the miss is the point.
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-porch')),
      warnIfMissed: false,
    );
    await tester.pumpAndSettle();
    expect(repo.createPlaybackSessionCalls, isEmpty);
  });

  testWidgets('the picker holds its rows across a refresh', (tester) async {
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = [_endpoint];
    var listings = 0;
    final refetch = Completer<void>();
    final container = _container(
      repo: repo,
      extra: [
        // The second listing is held open, which is the window the
        // sheet has to survive. A real one is a round trip wide.
        playbackSessionsProvider.overrideWith((ref) async {
          if (listings++ > 0) await refetch.future;
          return [_session()];
        }),
      ],
    );
    await mountApp(tester, const _PickerHost(), container: container);
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    final row = find.bySemanticsIdentifier(SemanticsIds.session('ps-remote'));
    expect(row, findsOneWidget);

    // The player topic invalidates both lists whenever any session
    // anywhere starts, ends, or changes its queue, which on a busy
    // server is often. The rows stay put through it.
    container.read(connectBinderProvider).onPlayerInvalidate();
    await tester.pump();
    expect(listings, 2);
    expect(row, findsOneWidget);
    expect(find.text('Kitchen speaker'), findsWidgets);

    refetch.complete();
    await tester.pumpAndSettle();
    expect(row, findsOneWidget);
  });

  testWidgets('the remote screen sends commands and transfers here', (
    tester,
  ) async {
    // The endpoint list is where the volume capability comes from: the
    // session reports a level, and whether it can be *set* is the
    // endpoint's own claim, which the server enforces.
    final repo = FakeRepository(items: [testItem('tr-x')])
      ..playerEndpoints = [_endpoint];
    final sent = <Map<String, Object?>>[];
    final container = _container(
      repo: repo,
      extra: [
        connectBusProvider.overrideWith((ref) {
          final bus = ConnectBus(
            send: (f) {
              sent.add(Map.of(f));
              return true;
            },
          );
          ref.onDispose(bus.dispose);
          return bus;
        }),
      ],
    );
    // Adopting is what the picker does; the screen is a viewer of it.
    container.read(remoteSessionProvider.notifier).adopt(_session());

    await mountApp(
      tester,
      const RemoteControlScreen(),
      container: container,
      pushed: true,
    );
    await tester.pump();

    expect(find.text('Alpha'), findsOneWidget);
    expect(find.text('Kitchen speaker'), findsOneWidget);

    // The controller watched the session when it adopted it, which is what
    // makes the deck bar's face survive this screen being left.
    expect(sent.any((f) => f['type'] == 'watch'), isTrue);

    // Toggle sends pause for a playing session; answer the ack so the
    // future settles.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.remoteToggle));
    await tester.pump();
    final cmd = sent.lastWhere((f) => f['type'] == 'cmd');
    expect(cmd['verb'], 'pause');
    expect(cmd['sessionId'], 'ps-remote');
    container.read(connectBusProvider).handleFrame({
      'type': 'ack',
      'id': cmd['id'],
    });
    await tester.pump();

    // The endpoint reports volume control, so the screen offers its level
    // this is where a phone gets the slider 5.2 gives it, since the
    // compact deck bar has no right cluster to hold one.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.remoteVolume),
      findsOneWidget,
    );

    // Transfer here moves the session to this client's endpoint once
    // registered, and stops treating it as somewhere else.
    container.read(connectControllerProvider).endpointId.value = 'pe-me';
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.remotePlayHere));
    await tester.pumpAndSettle();
    expect(repo.transferPlaybackSessionCalls, hasLength(1));
    expect(repo.transferPlaybackSessionCalls.single, (
      sessionId: 'ps-remote',
      endpointId: 'pe-me',
    ));
    expect(container.read(remoteSessionProvider), isNull);
  });

  group('what the remote screen names', () {
    const album = 'al-01JZX5N8QW3F4V9T2B7KDALBUM1';
    const artist = 'ar-01JZX5N8QW3F4V9T2B7KDARTIST';

    // The whole app: the screen is an overlay beside its shell.
    Future<GoRouter> pumpOver(
      WidgetTester tester,
      List<ItemSummary> items, {
      Future<ItemSummary>? read,
      String pid = 'tr-x',
      void Function(FakeRepository repo)? seed,
    }) async {
      final repo = FakeRepository(
        sessionState: const SessionState(
          authenticated: true,
          user: WaxDeckUser(
            id: 'us-1',
            username: 'reader',
            roles: <String>['member'],
          ),
        ),
        items: items,
      )..playerEndpoints = [_endpoint];
      seed?.call(repo);
      final container = _container(
        repo: repo,
        extra: [
          connectBusProvider.overrideWith((ref) {
            final bus = ConnectBus(send: (_) => true);
            ref.onDispose(bus.dispose);
            return bus;
          }),
          if (read != null) queueItemProvider.overrideWith((ref, pid) => read),
        ],
      );
      await pumpWholeApp(tester, container: container, disableAnimations: true);
      container
          .read(remoteSessionProvider.notifier)
          .adopt(_session(artist: 'Nightjar', pid: pid));
      final router = container.read(routerProvider);
      unawaited(router.push<void>(WaxRoute.remote));
      await tester.pumpAndSettle();
      return router;
    }

    void leftTheScreen() {
      expect(
        find.byType(RemoteControlScreen, skipOffstage: false),
        findsNothing,
      );
      expect(find.byType(AdaptiveShell, skipOffstage: false), findsOneWidget);
    }

    const alpha = ItemSummary(
      pid: 'tr-x',
      mediaType: MediaType.music,
      title: 'Alpha',
      artist: 'Nightjar',
      artistPid: artist,
      albumPid: album,
      durationMs: 30000,
    );

    testWidgets('the remote screen opens the album', (tester) async {
      final router = await pumpOver(tester, [alpha]);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.remoteArtistLink),
        findsOneWidget,
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.remoteTitleLink),
      );
      await tester.pumpAndSettle();
      expect(
        router.topLocation,
        WaxRoute.musicBucket(MusicDimension.albums, album),
      );
      leftTheScreen();
    });

    testWidgets('More opens the item\'s menu', (tester) async {
      final router = await pumpOver(tester, [alpha]);
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.remoteMore));
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.itemMenuGoArtist),
      );
      await tester.pumpAndSettle();
      expect(
        router.topLocation,
        WaxRoute.musicBucket(MusicDimension.artists, artist),
      );
      leftTheScreen();
    });

    testWidgets("More has the deck's own rows too", (tester) async {
      await pumpOver(tester, [alpha]);
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.remoteMore));
      await tester.pumpAndSettle();
      expect(find.text('Add to playlist'), findsOneWidget);
      expect(find.text('Share link'), findsOneWidget);
    });

    testWidgets('an episode leads to its show, and shares from where it '
        'stands', (tester) async {
      const show = 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01';
      const episode = 'ep-01JZX5N8QW3F4V9T2B7KDEP0001';
      final router = await pumpOver(
        tester,
        // As the item read answers: with no show.
        const [
          ItemSummary(
            pid: episode,
            mediaType: MediaType.podcast,
            title: 'Alpha',
            artist: 'Nightjar',
            durationMs: 30000,
          ),
        ],
        pid: episode,
        seed: (repo) => repo
          ..addSubscription(testShow(show))
          ..episodesByShow[show] = [testEpisode(episode)],
      );
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.remoteMore));
      await tester.pumpAndSettle();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.itemMenuGoShow),
        findsOneWidget,
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.itemMenuShareItem),
      );
      await tester.pumpAndSettle();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.shareStartAt),
        findsOneWidget,
      );
      await tester.tap(find.text('Cancel'));
      await tester.pumpAndSettle();

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.remoteArtistLink),
      );
      await tester.pumpAndSettle();
      expect(router.topLocation, WaxRoute.show(show));
      leftTheScreen();
    });

    testWidgets('More keeps its place while a song is read', (tester) async {
      final read = Completer<ItemSummary>();
      await pumpOver(tester, [alpha], read: read.future);
      final more = find.bySemanticsIdentifier(SemanticsIds.remoteMore);
      final cast = find.bySemanticsIdentifier(SemanticsIds.deckCast);
      final before = (tester.getRect(more), tester.getRect(cast));
      await tester.tap(more);
      await tester.pumpAndSettle();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.itemMenuDetails),
        findsNothing,
      );

      read.complete(alpha);
      await tester.pumpAndSettle();
      expect((tester.getRect(more), tester.getRect(cast)), before);
      await tester.tap(more);
      await tester.pumpAndSettle();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.itemMenuDetails),
        findsOneWidget,
      );
    });

    testWidgets('an entry the library refuses stays text', (tester) async {
      await pumpOver(tester, const <ItemSummary>[]);
      for (final line in const <String>['Alpha', 'Nightjar']) {
        expect(
          find.descendant(
            of: find.byType(RemoteControlScreen),
            matching: find.text(line),
          ),
          findsOneWidget,
        );
      }
      expect(
        find.bySemanticsIdentifier(SemanticsIds.remoteTitleLink),
        findsNothing,
      );
      expect(find.bySemanticsIdentifier(SemanticsIds.remoteMore), findsNothing);
    });
  });

  group('the remote screen in the listener\'s language', () {
    Future<({ProviderContainer container, List<Map<String, Object?>> sent})>
    pumpRemote(WidgetTester tester, PlaybackSessionInfo session) async {
      final repo = FakeRepository(items: [testItem('tr-x')])
        ..playerEndpoints = [_endpoint];
      final sent = <Map<String, Object?>>[];
      final container = _container(
        repo: repo,
        extra: [
          signedInAccountProvider.overrideWith((ref) => 'us-1'),
          connectBusProvider.overrideWith((ref) {
            final bus = ConnectBus(
              send: (f) {
                sent.add(Map.of(f));
                return true;
              },
            );
            ref.onDispose(bus.dispose);
            return bus;
          }),
        ],
      );
      container.read(remoteSessionProvider.notifier).adopt(session);
      await mountApp(
        tester,
        const RemoteControlScreen(),
        container: container,
        pushed: true,
        locale: const Locale('es'),
      );
      await tester.pump();
      return (container: container, sent: sent);
    }

    testWidgets('names a device the server did not', (tester) async {
      await pumpRemote(tester, _session(endpointName: null));

      expect(find.text('otro dispositivo'), findsOneWidget);
      expect(find.textContaining('another device'), findsNothing);
    });

    testWidgets('says a device queue the server drives has nothing after '
        'its last entry', (tester) async {
      // A cast device's session: the server refuses the skip itself.
      final (:container, :sent) = await pumpRemote(tester, _session());

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.remoteNext));
      await tester.pump();
      final cmd = sent.lastWhere((f) => f['type'] == 'cmd');
      expect(cmd['verb'], 'next');
      container.read(connectBusProvider).handleFrame({
        'type': 'error',
        'id': cmd['id'],
        'code': 'queue-end',
        'message': 'already at the end of the queue',
      });
      await tester.pump();

      final es = lookupAppLocalizations(const Locale('es'));
      expect(
        raisedMessage(tester)?.resolve(es),
        'Kitchen speaker: Ese dispositivo ya está al final de su cola.',
      );
    });

    testWidgets('a command a device refused is on the bell until the same '
        'one goes through', (tester) async {
      final (:container, :sent) = await pumpRemote(tester, _session());
      Future<void> press(String id, {required bool taken}) async {
        await tester.tap(find.bySemanticsIdentifier(id));
        await tester.pump();
        final cmd = sent.lastWhere((f) => f['type'] == 'cmd');
        container.read(connectBusProvider).handleFrame({
          'type': taken ? 'ack' : 'error',
          'id': cmd['id'],
          if (!taken) 'code': 'endpoint-idle',
          if (!taken) 'message': 'nothing to play',
        });
        await tester.pump();
      }

      await press(SemanticsIds.remoteToggle, taken: false);
      final es = lookupAppLocalizations(const Locale('es'));
      expect(reportedOnBell(container), [
        '${es.errorEndpointIdle}\nKitchen speaker',
      ]);
      expect(
        raisedMessage(tester)?.resolve(es),
        'Kitchen speaker: ${es.errorEndpointIdle}',
      );
      expect(container.read(unseenNotificationsProvider), 1);
      await press(SemanticsIds.remoteNext, taken: true);
      expect(reportedOnBell(container), hasLength(1));
      await press(SemanticsIds.remoteToggle, taken: true);
      expect(reportedOnBell(container), isEmpty);
    });

    for (final (code, sentence) in <(String, String)>[
      ('endpoint-idle', 'Ese dispositivo no tiene nada que reproducir.'),
      ('no-session', 'Ese dispositivo ya no está reproduciendo esta sesión.'),
      ('queue-end', 'Ese dispositivo ya está al final de su cola.'),
      ('queue-start', 'Ese dispositivo ya está al principio de su cola.'),
    ]) {
      testWidgets('says why a device refused, by its code ($code)', (
        tester,
      ) async {
        final (:container, :sent) = await pumpRemote(tester, _session());

        await tester.tap(find.bySemanticsIdentifier(SemanticsIds.remoteToggle));
        await tester.pump();
        final cmd = sent.lastWhere((f) => f['type'] == 'cmd');
        // The device words its refusal for a log; the code is what this
        // device reads.
        container.read(connectBusProvider).handleFrame({
          'type': 'error',
          'id': cmd['id'],
          'code': code,
          'message': 'there is nothing to play on this device',
        });
        await tester.pump();

        final es = lookupAppLocalizations(const Locale('es'));
        expect(
          raisedMessage(tester)?.resolve(es),
          'Kitchen speaker: $sentence',
        );
      });
    }
  });

  testWidgets('routed volume is paced leading and trailing', (tester) async {
    // The slider reports a value per step crossed, and each one here is
    // a WS round trip another device has to apply: the first goes now -
    // that first response is how the user judges the control works -
    // then at most one per gap, always ending on the final value.
    final repo = FakeRepository(items: [testItem('tr-x')])
      ..playerEndpoints = [_endpoint];
    final sent = <Map<String, Object?>>[];
    late ConnectBus bus;
    final container = _container(
      repo: repo,
      extra: [
        connectBusProvider.overrideWith((ref) {
          bus = ConnectBus(
            send: (f) {
              sent.add(Map.of(f));
              // Self-acking, so no command future is left on the 10 s
              // timeout timer.
              if (f['type'] == 'cmd') {
                bus.handleFrame({'type': 'ack', 'id': f['id']});
              }
              return true;
            },
          );
          ref.onDispose(bus.dispose);
          return bus;
        }),
      ],
    );
    final controller = container.read(remoteSessionProvider.notifier);
    controller.adopt(_session());

    List<Object?> volumes() => sent
        .where((f) => f['type'] == 'cmd' && f['verb'] == 'set-volume')
        .map((f) => f['volume'])
        .toList();

    // A swipe: a burst of live step values.
    unawaited(controller.setVolume(0.6));
    unawaited(controller.setVolume(0.55));
    unawaited(controller.setVolume(0.5));
    expect(volumes(), [0.6], reason: 'the first change goes now');

    await tester.pump(const Duration(milliseconds: 200));
    expect(volumes(), [
      0.6,
      0.5,
    ], reason: 'the gap closes on the newest level, skipping the stale one');

    // Nothing pending: the follow-up gap closes silently.
    await tester.pump(const Duration(milliseconds: 200));
    expect(volumes(), [0.6, 0.5]);

    // A level still queued when the session is let go stays unsent.
    unawaited(controller.setVolume(0.4));
    unawaited(controller.setVolume(0.3));
    controller.release();
    await tester.pump(const Duration(milliseconds: 400));
    expect(volumes(), [
      0.6,
      0.5,
      0.4,
    ], reason: 'a released session gets no trailing level');
  });

  testWidgets('a slow ack holds the trailing level to one in flight', (
    tester,
  ) async {
    // The gap bounds the rate and the ack bounds the backlog: with the
    // leading send still un-acked past the gap, the trailing level waits
    // for the answer instead of stacking a second command against its
    // ten-second timeout.
    final repo = FakeRepository(items: [testItem('tr-x')])
      ..playerEndpoints = [_endpoint];
    final sent = <Map<String, Object?>>[];
    late ConnectBus bus;
    final container = _container(
      repo: repo,
      extra: [
        connectBusProvider.overrideWith((ref) {
          bus = ConnectBus(
            send: (f) {
              sent.add(Map.of(f));
              return true;
            },
          );
          ref.onDispose(bus.dispose);
          return bus;
        }),
      ],
    );
    final controller = container.read(remoteSessionProvider.notifier);
    controller.adopt(_session());

    List<Object?> volumes() => sent
        .where((f) => f['type'] == 'cmd' && f['verb'] == 'set-volume')
        .map((f) => f['volume'])
        .toList();

    void ackLastCmd() => bus.handleFrame({
      'type': 'ack',
      'id': sent.lastWhere((f) => f['type'] == 'cmd')['id'],
    });

    unawaited(controller.setVolume(0.6));
    unawaited(controller.setVolume(0.5));
    expect(volumes(), [0.6]);

    // The gap closes with the ack still outstanding: nothing new goes
    // out.
    await tester.pump(const Duration(milliseconds: 400));
    expect(volumes(), [0.6], reason: 'one command in flight at a time');

    // The ack lands; the trailing level follows at once.
    ackLastCmd();
    await tester.pump();
    expect(volumes(), [0.6, 0.5]);

    // Settle the trailing command too, so no future is left on its
    // timeout, and let the session go with its pacing timer.
    ackLastCmd();
    await tester.pump();
    controller.release();
    // One more advance for the provider disposal the release schedules.
    await tester.pump(const Duration(milliseconds: 1));
  });

  testWidgets('the routed level is optimistic and settles on frames', (
    tester,
  ) async {
    // Without the optimistic beat a released drag snapped to the previous
    // frame's level for the whole round trip. The sent level holds while
    // a send is out - a stale frame must not bounce the knob - and the
    // frames take over once every send has settled.
    final repo = FakeRepository(items: [testItem('tr-x')])
      ..playerEndpoints = [_endpoint];
    final sent = <Map<String, Object?>>[];
    late ConnectBus bus;
    final container = _container(
      repo: repo,
      extra: [
        connectBusProvider.overrideWith((ref) {
          bus = ConnectBus(
            send: (f) {
              sent.add(Map.of(f));
              return true;
            },
          );
          ref.onDispose(bus.dispose);
          return bus;
        }),
      ],
    );
    final controller = container.read(remoteSessionProvider.notifier);
    controller.adopt(_session());
    expect(container.read(remoteSessionProvider)?.volume, 0.8);

    void frameWithVolume(double volume) => bus.handleFrame({
      'type': 'session',
      'session': <String, dynamic>{
        'id': 'ps-remote',
        'endpointId': 'pe-speaker',
        'playing': true,
        'volume': volume,
        'positionAt': DateTime.now().toUtc().toIso8601String(),
      },
    });

    unawaited(controller.setVolume(0.5));
    expect(
      container.read(remoteSessionProvider)?.volume,
      0.5,
      reason: 'the knob holds the sent level through the round trip',
    );

    // A frame that predates the send carries the old level; the sent one
    // holds until the command settles.
    frameWithVolume(0.8);
    await tester.pump();
    expect(container.read(remoteSessionProvider)?.volume, 0.5);

    // The ack lands; the next frame is the endpoint's own answer and the
    // override lets go - including of a change somebody else made.
    bus.handleFrame({
      'type': 'ack',
      'id': sent.lastWhere((f) => f['type'] == 'cmd')['id'],
    });
    await tester.pump();
    frameWithVolume(0.7);
    await tester.pump();
    expect(container.read(remoteSessionProvider)?.volume, 0.7);

    controller.release();
    await tester.pump(const Duration(milliseconds: 200));
  });

  testWidgets('a new session is not gated behind the old one\'s ack', (
    tester,
  ) async {
    // A command can outlive the session it was sent for. Release, adopt,
    // and the first slider move on the new device must lead immediately
    // rather than queue behind a stale command's ten-second timeout - and
    // the stale ack, landing later, must not disturb the new pacing.
    final repo = FakeRepository(items: [testItem('tr-x')])
      ..playerEndpoints = [_endpoint];
    final sent = <Map<String, Object?>>[];
    late ConnectBus bus;
    final container = _container(
      repo: repo,
      extra: [
        connectBusProvider.overrideWith((ref) {
          bus = ConnectBus(
            send: (f) {
              sent.add(Map.of(f));
              return true;
            },
          );
          ref.onDispose(bus.dispose);
          return bus;
        }),
      ],
    );
    final controller = container.read(remoteSessionProvider.notifier);

    List<Object?> volumes() => sent
        .where((f) => f['type'] == 'cmd' && f['verb'] == 'set-volume')
        .map((f) => f['volume'])
        .toList();
    List<Object?> cmdIds() => sent
        .where((f) => f['type'] == 'cmd' && f['verb'] == 'set-volume')
        .map((f) => f['id'])
        .toList();

    controller.adopt(_session());
    unawaited(controller.setVolume(0.6));
    expect(volumes(), [0.6]);

    controller.release();
    await tester.pump(const Duration(milliseconds: 1));
    controller.adopt(_session());

    unawaited(controller.setVolume(0.4));
    expect(volumes(), [
      0.6,
      0.4,
    ], reason: 'the new session leads at once, not behind the stale ack');

    // The stale ack lands late: the new session's in-flight command must
    // keep its place (no double-send of a queued level).
    unawaited(controller.setVolume(0.3));
    bus.handleFrame({'type': 'ack', 'id': cmdIds().first});
    await tester.pump();
    expect(volumes(), [
      0.6,
      0.4,
    ], reason: 'the stale ack does not flush the new session\'s trailing');

    bus.handleFrame({'type': 'ack', 'id': cmdIds().last});
    await tester.pump(const Duration(milliseconds: 200));
    expect(volumes(), [0.6, 0.4, 0.3]);

    bus.handleFrame({'type': 'ack', 'id': cmdIds().last});
    await tester.pump();
    controller.release();
    await tester.pump(const Duration(milliseconds: 1));
  });

  testWidgets('leaving a session playing stops controlling and nothing else', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-x')]);
    final container = _container(repo: repo);
    container.read(remoteSessionProvider.notifier).adopt(_session());

    await mountApp(
      tester,
      const RemoteControlScreen(),
      container: container,
      pushed: true,
    );
    await tester.pump();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.remoteLeave));
    await tester.pumpAndSettle();

    expect(container.read(remoteSessionProvider), isNull);
    // The whole point of the choice: the room keeps playing.
    expect(repo.deletePlaybackSessionCalls, isEmpty);
  });

  testWidgets('stopping playback there ends the session', (tester) async {
    final repo = FakeRepository(items: [testItem('tr-x')]);
    final container = _container(repo: repo);
    container.read(remoteSessionProvider.notifier).adopt(_session());

    await mountApp(
      tester,
      const RemoteControlScreen(),
      container: container,
      pushed: true,
    );
    await tester.pump();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.remoteStopThere));
    await tester.pumpAndSettle();

    expect(repo.deletePlaybackSessionCalls, ['ps-remote']);
    expect(container.read(remoteSessionProvider), isNull);
  });

  testWidgets('a session ending elsewhere releases the controller', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-x')]);
    final container = _container(repo: repo);
    final controller = container.read(remoteSessionProvider.notifier);
    controller.adopt(_session());

    await mountApp(
      tester,
      const RemoteControlScreen(),
      container: container,
      pushed: true,
    );
    await tester.pump();
    expect(find.text('Alpha'), findsOneWidget);

    // Somebody stopped it in the kitchen. The screen has nothing left to
    // control and says so instead of drawing a dead transport.
    container.read(connectBusProvider).handleFrame({
      'type': 'session',
      'session': <String, dynamic>{
        'id': 'ps-remote',
        'endpointId': 'pe-speaker',
        'ended': true,
        'positionAt': DateTime.now().toUtc().toIso8601String(),
      },
    });
    await tester.pumpAndSettle();

    expect(container.read(remoteSessionProvider), isNull);
    expect(find.text('Nothing playing elsewhere'), findsOneWidget);
  });

  testWidgets('the connection check renders each base and its notes', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = [_endpoint]
      ..preflightBases = const [
        CastPreflightBase(
          base: 'https://waxdeck.example',
          source: 'configured',
          reachable: false,
          notes: ['The certificate is not publicly trusted.'],
        ),
        CastPreflightBase(
          base: 'http://192.168.1.20:4420',
          source: 'detected',
          reachable: true,
          notes: [],
        ),
      ];
    await mountApp(
      tester,
      const _PickerHost(),
      container: _container(repo: repo),
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.pickerOverflow));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.pickerCheck));
    await tester.pumpAndSettle();

    expect(find.text('https://waxdeck.example'), findsOneWidget);
    expect(find.text('Configured address, not reachable'), findsOneWidget);
    expect(
      find.text('The certificate is not publicly trusted.'),
      findsOneWidget,
    );
    expect(find.text('http://192.168.1.20:4420'), findsOneWidget);
    expect(find.text('Detected on this network, reachable'), findsOneWidget);
    expect(infoTipContaining('The server checked'), findsOneWidget);
    expect(
      find.textContaining('The server checked these itself'),
      findsNothing,
    );
    expect(infoTipContaining('second of silence'), findsOneWidget);
    expect(find.textContaining('this server reaching itself'), findsNothing);
  });

  testWidgets('the check tests on a device and renders both verdicts', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = [_endpoint]
      ..preflightBases = const [
        CastPreflightBase(
          base: 'http://192.168.1.20:4420',
          source: 'detected',
          reachable: true,
          notes: [],
        ),
      ]
      ..deviceProbes = const <String, CastDeviceProbe>{
        'pe-speaker': CastDeviceProbe(
          endpointId: 'pe-speaker',
          name: 'Kitchen speaker',
          kind: 'cast',
          bases: [
            CastPreflightBase(
              base: 'https://waxdeck.example',
              source: 'configured',
              reachable: true,
              notes: [],
              device: CastDeviceVerdict(
                verdict: 'failed',
                latencyMs: 120,
                detail: 'LOAD_FAILED',
              ),
            ),
            CastPreflightBase(
              base: 'http://192.168.1.20:4420',
              source: 'detected',
              reachable: true,
              notes: [],
              device: CastDeviceVerdict(verdict: 'played', latencyMs: 420),
            ),
          ],
        ),
      };
    await mountApp(
      tester,
      const _PickerHost(),
      container: _container(repo: repo),
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.pickerOverflow));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.pickerCheck));
    await tester.pumpAndSettle();

    // Nothing is driven until somebody asks: the sheet opens without
    // taking a speaker over.
    expect(repo.probedEndpoints, isEmpty);

    final row = find.bySemanticsIdentifier(
      SemanticsIds.preflightDevice('pe-speaker'),
    );
    await tester.ensureVisible(row);
    await tester.pumpAndSettle();
    await tester.tap(row);
    await tester.pumpAndSettle();
    expect(repo.probedEndpoints, ['pe-speaker']);

    // The device's answer per base, its own words included, beside the
    // server-side row the sheet already had.
    expect(find.text('The device refused this address'), findsOneWidget);
    expect(find.text('LOAD_FAILED'), findsOneWidget);
    expect(find.text('Played, after 420 ms'), findsOneWidget);
  });

  testWidgets('a device that is busy says so rather than being taken over', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = [_endpoint]
      ..preflightBases = const []
      ..deviceProbeError = const WaxDeckApiException(
        code: 'endpoint-busy',
        message: 'YouTube is running on this device',
        statusCode: 409,
      );
    await mountApp(
      tester,
      const _PickerHost(),
      container: _container(repo: repo),
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.pickerOverflow));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.pickerCheck));
    await tester.pumpAndSettle();
    final row = find.bySemanticsIdentifier(
      SemanticsIds.preflightDevice('pe-speaker'),
    );
    await tester.ensureVisible(row);
    await tester.pumpAndSettle();
    await tester.tap(row);
    await tester.pumpAndSettle();

    // The server's own sentence, because the code exists to name what
    // is playing and a listener has to know what to go and stop.
    expect(
      find.textContaining('YouTube is running on this device'),
      findsOneWidget,
    );
  });

  testWidgets('with no address to try the check names the setting that '
      'gives one', (tester) async {
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = [_endpoint]
      ..preflightBases = const [];
    await mountApp(
      tester,
      const _PickerHost(),
      container: _container(repo: repo),
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.pickerOverflow));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.pickerCheck));
    await tester.pumpAndSettle();

    // An environment variable, not a settings screen: there is no
    // address field in the server settings to send anyone to.
    expect(find.text('No addresses to try'), findsOneWidget);
    expect(
      find.text('Set WAXDECK_ADVERTISE_BASE on the server.'),
      findsOneWidget,
    );
  });

  testWidgets('with no device on the network the check says what is missing', (
    tester,
  ) async {
    final repo = FakeRepository(items: [testItem('tr-current')])
      ..playerEndpoints = const []
      ..preflightBases = const [];
    await mountApp(
      tester,
      const _PickerHost(),
      container: _container(repo: repo),
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.pickerOverflow));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.pickerCheck));
    await tester.pumpAndSettle();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.preflightDevices),
      findsOneWidget,
    );
    expect(find.text('No devices to test'), findsOneWidget);
  });

  testWidgets('a refusal from a device is worded as a way out', (tester) async {
    final repo = FakeRepository(items: [testItem('tr-1')])
      ..playerEndpoints = [_endpoint]
      ..createSessionError = const WaxDeckApiException(
        code: 'feature-unavailable',
        message:
            'this track is a window into a larger file and needs the '
            'streaming engine to cast: tr-1',
        params: <String, String>{'feature': 'windowed-track', 'pid': 'tr-1'},
      );
    await mountApp(
      tester,
      const _PickerHost(currentPid: 'tr-1'),
      container: _container(repo: repo),
    );
    await tester.tap(find.text('open'));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.endpoint('pe-speaker')),
    );
    await tester.pumpAndSettle();

    // The refusal's params, rendered as the thing to do about it rather
    // than as the sentence a server logs.
    expect(
      shellMessageText(raisedMessage(tester)),
      contains('Play it on this one instead'),
    );
  });
}
