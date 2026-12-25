import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/auth/credential_store.dart';
import 'package:waxdeck/src/auth/join_link/join_link_store.dart';
import 'package:waxdeck/src/auth/join_link_provider.dart';
import 'package:waxdeck/src/auth/join_screen.dart';
import 'package:waxdeck/src/auth/login_screen.dart';
import 'package:waxdeck/src/auth/oidc_flow.dart';
import 'package:waxdeck/src/auth/own_join_request.dart';
import 'package:waxdeck/src/auth/server_address.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'join_support.dart';
import 'wax_finders.dart';

/// The server a test's app is on.
const _server = 'http://server.test';

Finder _id(String id) => find.bySemanticsIdentifier(id);

WaxTextField _field(WidgetTester tester, String id) =>
    tester.widget<WaxTextField>(waxControl<WaxTextField>(id));

String _typed(WidgetTester tester, String id) =>
    _field(tester, id).controller!.text;

/// The request page's state, by its identifier.
Finder _status(String state) => _id(SemanticsIds.joinStatus(state));

FakeRepository _open({bool requests = false}) {
  final repo = FakeRepository();
  repo.adminSettings = repo.adminSettings.copyWith(
    joinRequestsEnabled: requests,
  );
  return repo;
}

FakeRepository _signedIn({bool requests = false}) {
  final repo = FakeRepository(
    sessionState: const SessionState(
      authenticated: true,
      user: WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']),
    ),
  );
  repo.adminSettings = repo.adminSettings.copyWith(
    joinRequestsEnabled: requests,
  );
  return repo;
}

/// An invite on [repo], answering its token.
Future<String> _invite(
  FakeRepository repo, {
  List<String>? roles,
  LibraryAccess? libraries,
  bool? upload,
  int? maxUses,
}) async => (await repo.createInvite(
  roles: roles,
  libraryAccess: libraries,
  uploadEnabled: upload,
  maxUses: maxUses,
)).token;

/// A request filed with [repo], answering its status secret.
String _asked(FakeRepository repo, {String? provider, Duration? ago}) =>
    repo.fileJoinRequest(
      'sam',
      provider: provider,
      requestedAt: DateTime.now().toUtc().subtract(
        ago ?? const Duration(hours: 2),
      ),
    );

void _decide(FakeRepository repo, JoinRequestState state, {String? reason}) =>
    repo.decideJoinRequest(
      repo.joinRequestsById.values.single,
      state,
      reason: reason,
    );

/// The whole app on `/join`, over [repo], with [link] in hand.
Future<ProviderContainer> _join(
  WidgetTester tester, {
  FakeRepository? repo,
  String? link,
  JoinLinkStore? links,
  ClientSettingsStore? settings,
  ProviderContainer? container,
}) async {
  final over =
      container ??
      appContainer(
        repo: repo ?? _open(),
        settings: settings,
        extra: [
          joinLinkStoreProvider.overrideWithValue(
            links ?? FakeJoinLinkStore(link),
          ),
        ],
      );
  _tall(tester);
  await pumpWholeApp(tester, container: over, disableAnimations: true);
  over.read(routerProvider).go(WaxRoute.join);
  await tester.pumpAndSettle();
  // The sign-in form the app started on ended its own autofill context.
  tester.testTextInput.log.clear();
  return over;
}

/// Tall enough for every face of the page, where a test has not chosen a
/// size of its own.
void _tall(WidgetTester tester) {
  if (tester.view.physicalSize != const Size(2400, 1800)) return;
  tester.view.physicalSize = const Size(800, 1600);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
}

/// The app goes out of sight, as when another is brought to the front.
void _away(WidgetTester tester) => _through(tester, const [
  AppLifecycleState.inactive,
  AppLifecycleState.hidden,
  AppLifecycleState.paused,
]);

/// And comes back.
void _back(WidgetTester tester) => _through(tester, const [
  AppLifecycleState.hidden,
  AppLifecycleState.inactive,
  AppLifecycleState.resumed,
]);

void _through(WidgetTester tester, List<AppLifecycleState> states) =>
    states.forEach(tester.binding.handleAppLifecycleStateChanged);

String _location(ProviderContainer container) =>
    container.read(routerProvider).state.uri.toString();

Future<void> _fill(
  WidgetTester tester, {
  String username = 'sam',
  String password = 'po-ta-toes',
  String? confirm,
}) async {
  await tester.enterText(_id(SemanticsIds.joinUsername), username);
  await tester.enterText(_id(SemanticsIds.joinPassword), password);
  await tester.enterText(_id(SemanticsIds.joinConfirm), confirm ?? password);
}

Future<void> _press(WidgetTester tester, String id) async {
  await tester.ensureVisible(_id(id));
  await tester.pump();
  await tester.tap(_id(id));
  await tester.pumpAndSettle();
}

/// What the clipboard is given from here on.
List<String> _clipboard(WidgetTester tester) {
  final copied = <String>[];
  tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
    SystemChannels.platform,
    (call) async {
      if (call.method == 'Clipboard.setData') {
        copied.add((call.arguments as Map)['text'] as String);
      }
      return null;
    },
  );
  addTearDown(
    () => tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      null,
    ),
  );
  return copied;
}

void main() {
  group('an invite that works', () {
    testWidgets('says who sent it and what it gives, and joins', (
      tester,
    ) async {
      final repo = _open();
      final token = await _invite(repo);
      final links = FakeJoinLinkStore(token);
      final container = await _join(tester, repo: repo, links: links);

      expect(find.text('Join'), findsWidgets);
      expect(find.text('admin invited you to server.test.'), findsOneWidget);
      expect(find.text('You get every library.'), findsOneWidget);
      expect(find.text('You can add music.'), findsNothing);
      expect(_id(SemanticsIds.joinNote), findsNothing);
      expect(
        _field(tester, SemanticsIds.joinUsername).autofillHints,
        contains(AutofillHints.newUsername),
      );
      expect(
        _field(tester, SemanticsIds.joinPassword).autofillHints,
        contains(AutofillHints.newPassword),
      );

      await _fill(tester);
      await tester.enterText(_id(SemanticsIds.joinDisplayName), ' Sam G ');
      await _press(tester, SemanticsIds.joinSubmit);

      final call = repo.joinCalls.single;
      expect(call.username, 'sam');
      expect(call.password, 'po-ta-toes');
      expect(call.displayName, 'Sam G');
      expect(call.inviteToken, token);
      expect(call.deviceName, isNotEmpty);
      expect(call.note, isNull);
      expect(_location(container), WaxRoute.home);
      expect(container.read(joinLinkProvider), isNull);
      expect(links.kept, isNull);
    });

    testWidgets('names what it grants', (tester) async {
      final repo = _open();
      final token = await _invite(
        repo,
        libraries: const LibraryAccess(
          mode: 'granted',
          libraryPids: ['Music', 'Films', 'Audiobooks'],
        ),
        upload: true,
        roles: const ['admin'],
      );
      await _join(tester, repo: repo, link: token);

      expect(find.text('You get Music, Films and Audiobooks.'), findsOneWidget);
      expect(find.text('You can add music.'), findsOneWidget);
      expect(find.text('You will be an administrator.'), findsOneWidget);
    });

    testWidgets('of two libraries and of none', (tester) async {
      for (final (pids, said) in <(List<String>, String)>[
        (['Music', 'Audiobooks'], 'You get Music and Audiobooks.'),
        (['Music'], 'You get Music.'),
        (const [], 'You get no library yet.'),
      ]) {
        final repo = _open();
        final token = await _invite(
          repo,
          libraries: LibraryAccess(mode: 'granted', libraryPids: pids),
        );
        await _join(tester, repo: repo, link: token);
        expect(find.text(said), findsOneWidget, reason: '$pids');
        await tester.pumpWidget(const SizedBox());
      }
    });

    testWidgets('says the server unreachable, with a retry', (tester) async {
      final repo = _open()
        ..previewError = const WaxDeckApiException(
          code: 'transport',
          message: 'refused',
        );
      final token = await _invite(repo);
      final container = appContainer(
        repo: repo,
        retry: (_, _) => null,
        extra: [
          joinLinkStoreProvider.overrideWithValue(FakeJoinLinkStore(token)),
        ],
      );
      await _join(tester, container: container);
      expect(_id(SemanticsIds.joinRetry), findsOneWidget);
      expect(_id(SemanticsIds.joinSubmit), findsNothing);
      expect(container.read(joinLinkProvider), InviteLink(token));

      repo.previewError = null;
      await _press(tester, SemanticsIds.joinRetry);
      expect(_id(SemanticsIds.joinSubmit), findsOneWidget);
    });
  });

  group('an invite that does not work', () {
    const reasons = <String, String>{
      'invite-unknown':
          'This server does not know that invite. Check that the link is '
          'whole, or ask whoever sent it for a new one.',
      'invite-expired':
          'This invite has expired. Ask whoever sent it for a new one.',
      'invite-revoked':
          'This invite was withdrawn. Ask whoever sent it for a new one.',
      'invite-used':
          'This invite was used already. If that was you, sign in. '
          'Otherwise ask whoever sent it for a new one.',
    };
    for (final MapEntry(key: reason, value: said) in reasons.entries) {
      testWidgets('$reason says why and takes another', (tester) async {
        final repo = _open()
          ..previewError = WaxDeckApiException(
            code: 'join-refused',
            message: reason,
            params: {'reason': reason},
            statusCode: 403,
          );
        final links = FakeJoinLinkStore('wxi_dead');
        final container = await _join(tester, repo: repo, links: links);

        expect(find.text(said), findsOneWidget);
        expect(_id(SemanticsIds.joinRefused), findsOneWidget);
        expect(_id(SemanticsIds.joinBack), findsOneWidget);
        expect(_id(SemanticsIds.joinLink), findsOneWidget);
        expect(_id(SemanticsIds.joinSubmit), findsNothing);
        expect(_id(SemanticsIds.joinAsk), findsNothing);
        // Only an invite the server does not know is let go.
        expect(
          container.read(joinLinkProvider),
          reason == 'invite-unknown' ? isNull : isNotNull,
        );
        expect(links.kept, reason == 'invite-unknown' ? isNull : 'wxi_dead');
      });
    }

    testWidgets('offers asking instead where requests are taken', (
      tester,
    ) async {
      final repo = _open(requests: true);
      final links = FakeJoinLinkStore('wxi_dead');
      final container = await _join(tester, repo: repo, links: links);
      await _press(tester, SemanticsIds.joinAsk);
      expect(find.text('Ask to join server.test.'), findsOneWidget);
      expect(_id(SemanticsIds.joinNote), findsOneWidget);
      expect(container.read(joinLinkProvider), isNull);
      expect(links.kept, isNull);
    });

    testWidgets('another pasted over it is looked at', (tester) async {
      final repo = _open();
      final token = await _invite(repo);
      await _join(tester, repo: repo, link: 'wxi_dead');
      await tester.enterText(_id(SemanticsIds.joinLink), '  $token  ');
      await _press(tester, SemanticsIds.joinLinkSubmit);
      expect(find.text('admin invited you to server.test.'), findsOneWidget);
    });
  });

  group('without a link, on a server that takes requests', () {
    testWidgets('asks, and follows the request', (tester) async {
      final repo = _open(requests: true);
      final container = await _join(tester, repo: repo);

      expect(find.text('Ask to join server.test.'), findsOneWidget);
      expect(
        find.text('An administrator decides. The answer shows here.'),
        findsOneWidget,
      );
      expect(find.text('Tell the administrator who you are'), findsOneWidget);
      final note = _field(tester, SemanticsIds.joinNote);
      expect(note.maxLines, greaterThan(1));
      expect(note.maxCharacters, 500);

      await _fill(tester, username: ' pippin ');
      await tester.enterText(_id(SemanticsIds.joinNote), ' Frodo\'s cousin ');
      await _press(tester, SemanticsIds.joinSubmit);

      final call = repo.joinCalls.single;
      expect(call.username, 'pippin');
      expect(call.inviteToken, isNull);
      expect(call.note, "Frodo's cousin");
      expect(call.displayName, isNull);
      expect(_status('waiting'), findsOneWidget);
      expect(find.text('Waiting for an administrator'), findsOneWidget);
      expect(
        find.textContaining('You asked to join as pippin '),
        findsOneWidget,
      );
      expect(
        await container.read(ownJoinRequestProvider.future),
        const OwnJoinRequest(username: 'pippin', secret: 'wxr_fake-jr-FAKE0'),
      );
      expect(_location(container), WaxRoute.join);
    });

    testWidgets('and opens a field for an invite held after all', (
      tester,
    ) async {
      final repo = _open(requests: true);
      final token = await _invite(repo);
      await _join(tester, repo: repo);
      expect(_id(SemanticsIds.joinLink), findsNothing);
      await tester.enterText(_id(SemanticsIds.joinUsername), 'sam');
      await _press(tester, SemanticsIds.joinHaveInvite);
      expect(_typed(tester, SemanticsIds.joinUsername), 'sam');
      await tester.enterText(_id(SemanticsIds.joinLink), token);
      await _press(tester, SemanticsIds.joinLinkSubmit);
      expect(_id(SemanticsIds.joinNote), findsNothing);
      expect(find.text('admin invited you to server.test.'), findsOneWidget);
    });
  });

  group('without a link, on a server that takes none', () {
    testWidgets('says so and takes a link', (tester) async {
      await _join(tester);
      expect(
        find.text('server.test takes new people by invite only.'),
        findsOneWidget,
      );
      expect(
        find.text('Open the link you were sent, or paste it here.'),
        findsOneWidget,
      );
      expect(_id(SemanticsIds.joinClosed), findsOneWidget);
      expect(_id(SemanticsIds.joinSubmit), findsNothing);
      expect(_id(SemanticsIds.joinAsk), findsNothing);
    });

    // Somebody finds the door closed, tells the owner, who opens it, and
    // looks again in an app that never stopped running.
    testWidgets('that takes them since is asked again, as the page opens and '
        'as the app comes back', (tester) async {
      final repo = _open();
      final container = await _join(tester, repo: repo);
      expect(_id(SemanticsIds.joinClosed), findsOneWidget);
      void takes(bool requests) => repo.adminSettings = repo.adminSettings
          .copyWith(joinRequestsEnabled: requests);

      takes(true);
      container.read(routerProvider).go(WaxRoute.login);
      await tester.pumpAndSettle();
      container.read(routerProvider).go(WaxRoute.join);
      await tester.pumpAndSettle();
      expect(_id(SemanticsIds.joinClosed), findsNothing);
      expect(_id(SemanticsIds.joinUsername), findsOneWidget);

      takes(false);
      _away(tester);
      _back(tester);
      await tester.pumpAndSettle();
      expect(_id(SemanticsIds.joinClosed), findsOneWidget);
    });

    // Off the home network, say. The app asks again by itself for forty
    // seconds, and what is wrong is said from the first failure on.
    testWidgets('that is out of reach says so while it is asked again', (
      tester,
    ) async {
      final repo = _Away();
      final container = appContainer(
        repo: repo,
        extra: [joinLinkStoreProvider.overrideWithValue(FakeJoinLinkStore())],
      );
      _tall(tester);
      await pumpWholeApp(tester, container: container, disableAnimations: true);
      container.read(routerProvider).go(WaxRoute.join);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 300));
      expect(_id(SemanticsIds.joinRetry), findsOneWidget);
      expect(find.byType(WaxSpinner), findsNothing);

      repo.away = false;
      await _press(tester, SemanticsIds.joinRetry);
      expect(_id(SemanticsIds.joinClosed), findsOneWidget);
    });

    testWidgets('a whole link pasted opens its invite', (tester) async {
      final repo = _open();
      final token = await _invite(repo);
      await _join(tester, repo: repo);
      await tester.enterText(
        _id(SemanticsIds.joinLink),
        '\n $_server/join#$token \n',
      );
      await _press(tester, SemanticsIds.joinLinkSubmit);
      expect(find.text('admin invited you to server.test.'), findsOneWidget);
    });

    testWidgets('a message with a line under its link opens it too', (
      tester,
    ) async {
      // As the server makes one: the field drops the line break, which runs
      // the next line into it.
      const token = 'wxi_T4hVn6Zr1sWk9yQeBxMcJ0uGdLfPa3oR';
      final repo = _open();
      await _join(tester, repo: repo);
      await tester.enterText(
        _id(SemanticsIds.joinLink),
        '$_server/join#$token\nIt works for a week.',
      );
      await _press(tester, SemanticsIds.joinLinkSubmit);
      expect(repo.previewCalls.last, token);
    });

    testWidgets('what is no link is said under the field, and kept', (
      tester,
    ) async {
      await _join(tester);
      await tester.enterText(_id(SemanticsIds.joinLink), 'hello');
      await _press(tester, SemanticsIds.joinLinkSubmit);
      expect(find.text('That is not an invite link.'), findsOneWidget);
      expect(_typed(tester, SemanticsIds.joinLink), 'hello');
    });

    // One server has several addresses, so this one is asked first.
    testWidgets('a link naming another host is tried here first', (
      tester,
    ) async {
      final repo = _open();
      final token = await _invite(repo);
      await _join(tester, repo: repo);
      await tester.enterText(
        _id(SemanticsIds.joinLink),
        'https://music.example.com/join#$token',
      );
      await _press(tester, SemanticsIds.joinLinkSubmit);
      expect(find.text('admin invited you to server.test.'), findsOneWidget);
      expect(find.textContaining('This invite is for'), findsNothing);
    });

    testWidgets('one this server does not know names its host, and offers to '
        'connect there', (tester) async {
      final repo = _open();
      final other = await _invite(repo);
      repo.invitesByToken.remove(other);
      final probed = <String>[];
      final credentials = InMemoryCredentialStore();
      final container = appContainer(
        repo: repo,
        credentials: credentials,
        extra: [
          joinLinkStoreProvider.overrideWithValue(FakeJoinLinkStore()),
          serverProbeProvider.overrideWithValue((base) async {
            probed.add(base);
            // The invite is known there.
            repo.invitesByToken[other] = repo.invitesById.keys.single;
            return const ServerHealth(
              status: 'ok',
              version: 'test',
              apiVersion: 1,
            );
          }),
        ],
      );
      await _join(tester, container: container);
      await tester.enterText(
        _id(SemanticsIds.joinLink),
        'https://music.example.com/join#$other',
      );
      await _press(tester, SemanticsIds.joinLinkSubmit);

      expect(
        find.text('This invite is for music.example.com.'),
        findsOneWidget,
      );
      expect(find.text('Connect to music.example.com'), findsOneWidget);
      await _press(tester, SemanticsIds.joinConnect);

      expect(probed, ['https://music.example.com']);
      expect(credentials.serverAddress, 'https://music.example.com');
      expect(_location(container), WaxRoute.join);
      expect(
        find.text('admin invited you to music.example.com.'),
        findsOneWidget,
      );
    });

    testWidgets('a server that does not answer there is said so', (
      tester,
    ) async {
      final repo = _open();
      final container = appContainer(
        repo: repo,
        extra: [
          joinLinkStoreProvider.overrideWithValue(FakeJoinLinkStore()),
          serverProbeProvider.overrideWithValue(
            (_) async => throw const WaxDeckApiException(
              code: 'transport',
              message: 'no route',
            ),
          ),
        ],
      );
      await _join(tester, container: container);
      await tester.enterText(
        _id(SemanticsIds.joinLink),
        'https://music.example.com/join#wxi_nowhere',
      );
      await _press(tester, SemanticsIds.joinLinkSubmit);
      await _press(tester, SemanticsIds.joinConnect);
      expect(
        find.text('No WaxDeck server answered at that address'),
        findsOneWidget,
      );
      expect(container.read(serverAddressProvider), _server);
    });

    testWidgets('a status link pasted shows the request', (tester) async {
      final repo = _open();
      final secret = _asked(repo);
      await _join(tester, repo: repo);
      await tester.enterText(_id(SemanticsIds.joinLink), secret);
      await _press(tester, SemanticsIds.joinLinkSubmit);
      expect(_status('waiting'), findsOneWidget);
    });
  });

  group('the form', () {
    Future<FakeRepository> invited(WidgetTester tester) async {
      final repo = _open();
      await _join(tester, repo: repo, link: await _invite(repo));
      return repo;
    }

    testWidgets('flags each bad field on the field itself', (tester) async {
      final repo = await invited(tester);
      await _press(tester, SemanticsIds.joinSubmit);
      expect(find.text('Choose a username'), findsOneWidget);
      expect(find.text('Choose a password'), findsOneWidget);
      await _fill(tester, password: 'short', confirm: 'other');
      await _press(tester, SemanticsIds.joinSubmit);
      expect(find.text('Use at least 8 characters'), findsOneWidget);
      expect(find.text('Passwords do not match'), findsOneWidget);
      expect(repo.joinCalls, isEmpty);
    });

    testWidgets('a taken name keeps what was typed and takes the focus', (
      tester,
    ) async {
      final repo = await invited(tester);
      repo.joinError = const WaxDeckApiException(
        code: 'conflict',
        message: 'username is taken',
        params: {'reason': 'username-taken'},
        statusCode: 409,
      );
      await _fill(tester);
      await _press(tester, SemanticsIds.joinSubmit);
      // On the field, which a phone's keyboard leaves in sight: it covers
      // what is under the form.
      expect(
        _field(tester, SemanticsIds.joinUsername).errorText,
        'That name is taken. Choose another.',
      );
      expect(find.byKey(const Key(SemanticsIds.joinError)), findsNothing);
      expect(_typed(tester, SemanticsIds.joinUsername), 'sam');
      expect(_typed(tester, SemanticsIds.joinPassword), 'po-ta-toes');
      expect(
        _field(tester, SemanticsIds.joinUsername).focusNode!.hasFocus,
        isTrue,
      );
      await tester.enterText(_id(SemanticsIds.joinUsername), 'samwise');
      await tester.pump();
      expect(_field(tester, SemanticsIds.joinUsername).errorText, isNull);
    });

    testWidgets('a name somebody asked for is said so', (tester) async {
      final repo = _open(requests: true);
      final token = await _invite(repo);
      await repo.join(username: 'sam', password: 'another-one');
      await _join(tester, repo: repo, link: token);
      await _fill(tester);
      await _press(tester, SemanticsIds.joinSubmit);
      expect(
        find.text(
          'Somebody who asked to join has that name. If that was you, use the '
          'password you chose then.',
        ),
        findsOneWidget,
      );
      expect(_typed(tester, SemanticsIds.joinUsername), 'sam');
      expect(
        _field(tester, SemanticsIds.joinUsername).focusNode!.hasFocus,
        isTrue,
      );
    });

    // The request this device made is answered by the account.
    testWidgets('an invite under the name asked for settles the request', (
      tester,
    ) async {
      final repo = _open(requests: true);
      final token = await _invite(repo);
      final asked = await repo.join(username: 'sam', password: 'po-ta-toes');
      final settings = MemoryClientSettingsStore();
      await settings.write(
        ClientSettingKeys.joinRequestOf(_server),
        '{"username":"sam","secret":"${asked.statusSecret}"}',
      );
      final container = await _join(
        tester,
        repo: repo,
        link: token,
        settings: settings,
      );
      await _fill(tester);
      await _press(tester, SemanticsIds.joinSubmit);
      expect(_location(container), WaxRoute.home);
      expect(await container.read(ownJoinRequestProvider.future), isNull);
    });

    testWidgets('a press while one is out does nothing', (tester) async {
      final repo = await invited(tester);
      repo.joinGate = Completer<void>();
      await _fill(tester);
      await tester.ensureVisible(_id(SemanticsIds.joinSubmit));
      await tester.tap(_id(SemanticsIds.joinSubmit));
      await tester.pump();
      await tester.tap(_id(SemanticsIds.joinSubmit));
      await tester.testTextInput.receiveAction(TextInputAction.done);
      await tester.pump();
      expect(repo.joinCalls, hasLength(1));
      repo.joinGate!.complete();
      await tester.pumpAndSettle();
    });

    List<bool> ended(WidgetTester tester) => [
      for (final call in tester.testTextInput.log)
        if (call.method == 'TextInput.finishAutofillContext')
          call.arguments as bool,
    ];

    testWidgets('a join that lands offers its credentials for saving', (
      tester,
    ) async {
      await invited(tester);
      await _fill(tester);
      await _press(tester, SemanticsIds.joinSubmit);
      expect(ended(tester).first, isTrue);
    });

    testWidgets('a request sent offers its credentials for saving', (
      tester,
    ) async {
      await _join(tester, repo: _open(requests: true));
      await _fill(tester);
      await _press(tester, SemanticsIds.joinSubmit);
      expect(ended(tester), <bool>[true]);
    });

    testWidgets('a refused one keeps its context open', (tester) async {
      final repo = await invited(tester);
      repo.joinError = const WaxDeckApiException(
        code: 'rate-limited',
        message: 'slow down',
        statusCode: 429,
      );
      await _fill(tester);
      await _press(tester, SemanticsIds.joinSubmit);
      expect(ended(tester), isEmpty);
    });

    testWidgets('backing out drops what was typed, unsaved', (tester) async {
      final repo = _open(requests: true);
      final container = await _join(tester, repo: repo);
      await _fill(tester);
      await _press(tester, SemanticsIds.navBack);
      expect(find.byType(JoinScreen), findsNothing);
      expect(_location(container), WaxRoute.login);
      expect(ended(tester), <bool>[false]);
    });

    testWidgets('a username field has no keyboard forced up on a phone', (
      tester,
    ) async {
      await invited(tester);
      expect(_field(tester, SemanticsIds.joinUsername).autofocus, isFalse);
    }, variant: TargetPlatformVariant.only(TargetPlatform.android));

    testWidgets('and has the focus at a desk', (tester) async {
      await invited(tester);
      expect(_field(tester, SemanticsIds.joinUsername).autofocus, isTrue);
    }, variant: TargetPlatformVariant.only(TargetPlatform.linux));
  });

  group('a page left while the answer is out', () {
    for (final gone in <bool>[false, true]) {
      for (final invited in <bool>[false, true]) {
        testWidgets('${invited ? 'an account made' : 'a request sent'}, '
            '${gone ? 'once its page has gone' : 'as its page leaves'}', (
          tester,
        ) async {
          final repo = _open(requests: true)..joinGate = Completer<void>();
          final container = appContainer(
            repo: repo,
            extra: [
              joinLinkStoreProvider.overrideWithValue(
                FakeJoinLinkStore(invited ? await _invite(repo) : null),
              ),
            ],
          );
          _tall(tester);
          await pumpWholeApp(tester, container: container);
          unawaited(container.read(routerProvider).push<void>(WaxRoute.join));
          await tester.pumpAndSettle();
          await _fill(tester);
          await tester.ensureVisible(_id(SemanticsIds.joinSubmit));
          await tester.tap(_id(SemanticsIds.joinSubmit));
          await tester.pump();

          GoRouter.of(tester.element(find.byType(JoinScreen))).pop();
          if (gone) {
            await tester.pumpAndSettle();
          } else {
            await tester.pump(const Duration(milliseconds: 100));
            expect(find.byType(JoinScreen), findsOneWidget, reason: 'leaving');
          }
          repo.joinGate!.complete();
          // Signed in, the shell's own animations may not settle.
          for (var i = 0; i < 20; i++) {
            await tester.pump(const Duration(milliseconds: 50));
          }

          expect(tester.takeException(), isNull);
          expect(find.byType(JoinScreen), findsNothing);
          if (invited) {
            expect(_location(container), WaxRoute.home);
            expect(container.read(joinLinkProvider), isNull);
          } else {
            expect(find.byType(LoginScreen), findsOneWidget);
            expect(find.text('Your request was sent.'), findsOneWidget);
            expect(
              (await container.read(ownJoinRequestProvider.future))?.username,
              'sam',
            );
          }
        });
      }
    }

    testWidgets('a refusal is said where they are', (tester) async {
      final repo = _open(requests: true)
        ..joinGate = Completer<void>()
        ..joinError = const WaxDeckApiException(
          code: 'join-refused',
          message: 'full',
          params: {'reason': 'requests-full'},
          statusCode: 403,
        );
      await _join(tester, repo: repo);
      await _fill(tester);
      await tester.ensureVisible(_id(SemanticsIds.joinSubmit));
      await tester.tap(_id(SemanticsIds.joinSubmit));
      await tester.pump();
      await _press(tester, SemanticsIds.navBack);
      repo.joinGate!.complete();
      await tester.pumpAndSettle();
      expect(
        find.text(
          'As many people are waiting as this server takes. Try again later.',
        ),
        findsOneWidget,
      );
    });
  });

  group('a request that waits', () {
    testWidgets('says who asked and when, and copies its link', (tester) async {
      final repo = _open(requests: true);
      final secret = _asked(repo);
      final copied = _clipboard(tester);
      await _join(tester, repo: repo, link: secret);

      expect(
        find.text(
          'You asked to join as sam 2 h ago. The answer shows here, and when '
          'you sign in.',
        ),
        findsOneWidget,
      );
      expect(find.text('To look from another device.'), findsOneWidget);
      await _press(tester, SemanticsIds.joinCopyLink);
      expect(copied, ['$_server/join#$secret']);
    });

    testWidgets('shown by its link is kept on this device', (tester) async {
      final settings = MemoryClientSettingsStore();
      final repo = _open(requests: true);
      final secret = _asked(repo);
      await _join(tester, repo: repo, link: secret, settings: settings);
      await tester.pumpWidget(const SizedBox());

      // The app again, at the bare address.
      await _join(tester, repo: repo, settings: settings);
      expect(_status('waiting'), findsOneWidget);
    });

    testWidgets('goes back to sign-in, which offers to see it', (tester) async {
      final repo = _open(requests: true);
      final links = FakeJoinLinkStore(_asked(repo));
      final container = await _join(tester, repo: repo, links: links);
      await _press(tester, SemanticsIds.joinBack);
      expect(_location(container), WaxRoute.login);
      expect(links.kept, isNull);
      expect(find.text('See your request'), findsOneWidget);
      await _press(tester, SemanticsIds.joinOpen);
      expect(_status('waiting'), findsOneWidget);
    });

    testWidgets('is forgotten for another account', (tester) async {
      final repo = _open(requests: true);
      final links = FakeJoinLinkStore(_asked(repo));
      final container = await _join(tester, repo: repo, links: links);
      await _press(tester, SemanticsIds.joinAgain);
      expect(find.text('Ask to join server.test.'), findsOneWidget);
      expect(links.kept, isNull);
      expect(await container.read(ownJoinRequestProvider.future), isNull);
    });

    testWidgets('asks again by itself, less often up to once a minute', (
      tester,
    ) async {
      final repo = _open(requests: true);
      await _join(tester, repo: repo, link: _asked(repo));
      var asked = repo.joinStatusCalls.length;
      for (final wait in <int>[10, 20, 40, 60, 60]) {
        await tester.pump(Duration(seconds: wait - 1));
        expect(repo.joinStatusCalls.length, asked, reason: 'not before $wait');
        await tester.pump(const Duration(seconds: 1));
        await tester.pumpAndSettle();
        expect(repo.joinStatusCalls.length, ++asked, reason: 'at $wait');
        expect(_status('waiting'), findsOneWidget);
        expect(find.byType(WaxSpinner), findsNothing);
      }
    });

    testWidgets('stops behind another page, and takes it up again', (
      tester,
    ) async {
      final repo = _open(requests: true);
      final container = await _join(tester, repo: repo, link: _asked(repo));
      final asked = repo.joinStatusCalls.length;
      unawaited(
        container.read(routerProvider).push<void>(WaxRoute.serverConnect),
      );
      await tester.pumpAndSettle();
      await tester.pump(const Duration(minutes: 5));
      expect(repo.joinStatusCalls.length, asked);

      container.read(routerProvider).pop();
      await tester.pumpAndSettle();
      await tester.pump(const Duration(seconds: 10));
      await tester.pumpAndSettle();
      expect(repo.joinStatusCalls.length, asked + 1);
    });

    testWidgets('stops with the app in the background, and asks at once on '
        'the way back', (tester) async {
      final repo = _open(requests: true);
      await _join(tester, repo: repo, link: _asked(repo));
      var asked = repo.joinStatusCalls.length;
      _away(tester);
      await tester.pump(const Duration(minutes: 5));
      expect(repo.joinStatusCalls.length, asked);

      _back(tester);
      await tester.pumpAndSettle();
      expect(repo.joinStatusCalls.length, ++asked);
      // And the pace starts over.
      await tester.pump(const Duration(seconds: 10));
      await tester.pumpAndSettle();
      expect(repo.joinStatusCalls.length, ++asked);
    });

    testWidgets('a read that fails is asked again at the same pace', (
      tester,
    ) async {
      final repo = _open(requests: true)
        ..joinStatusError = const WaxDeckApiException(
          code: 'transport',
          message: 'refused',
        );
      final secret = _asked(repo);
      await _join(tester, repo: repo, link: secret);
      expect(_id(SemanticsIds.joinRetry), findsOneWidget);
      repo.joinStatusError = null;
      await tester.pump(const Duration(seconds: 10));
      await tester.pumpAndSettle();
      expect(_status('waiting'), findsOneWidget);
    });
  });

  group('a request decided', () {
    testWidgets('approved, signs in with the name filled', (tester) async {
      final repo = _open(requests: true);
      final links = FakeJoinLinkStore(_asked(repo));
      final container = await _join(tester, repo: repo, links: links);
      _decide(repo, JoinRequestState.approved);
      await tester.pump(const Duration(seconds: 10));
      await tester.pumpAndSettle();

      expect(find.text('You are in'), findsOneWidget);
      expect(
        find.text('Sign in as sam with the password you chose.'),
        findsOneWidget,
      );
      final asked = repo.joinStatusCalls.length;
      await tester.pump(const Duration(minutes: 5));
      expect(repo.joinStatusCalls.length, asked, reason: 'decided');

      await _press(tester, SemanticsIds.joinSignIn);
      expect(_location(container), WaxRoute.login);
      expect(_typed(tester, SemanticsIds.loginUsername), 'sam');
      expect(links.kept, isNull);
    });

    testWidgets('approved, from a form opened over sign-in', (tester) async {
      final repo = _open(requests: true);
      final secret = _asked(repo);
      final container = appContainer(
        repo: repo,
        extra: [
          joinLinkStoreProvider.overrideWithValue(FakeJoinLinkStore(secret)),
        ],
      );
      _tall(tester);
      await pumpWholeApp(tester, container: container);
      _decide(repo, JoinRequestState.approved);
      await _press(tester, SemanticsIds.joinOpen);
      await _press(tester, SemanticsIds.joinSignIn);
      expect(find.byType(JoinScreen), findsNothing);
      expect(_typed(tester, SemanticsIds.loginUsername), 'sam');
    });

    testWidgets('approved by single sign-on, signs in by it', (tester) async {
      final repo = _open(requests: true)
        ..ssoProviders = const [
          OidcProvider(
            id: 'dex',
            displayName: 'Dex',
            startUrl: '$_server/api/v1/auth/oidc/start?provider=dex',
          ),
        ];
      final secret = _asked(repo, provider: 'dex');
      _decide(repo, JoinRequestState.approved);
      final browser = _Browser();
      final container = appContainer(
        repo: repo,
        extra: [
          joinLinkStoreProvider.overrideWithValue(FakeJoinLinkStore(secret)),
          urlOpenerProvider.overrideWithValue(browser),
          deepLinkProvider.overrideWithValue(browser),
        ],
      );
      await _join(tester, container: container);

      expect(find.text('Sign in as sam with Dex.'), findsOneWidget);
      expect(find.text('Continue with Dex'), findsOneWidget);
      await tester.tap(_id(SemanticsIds.joinSignIn));
      await tester.pump();
      browser.comeBack();
      for (var i = 0; i < 20; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }
      expect(browser.opened, 1);
      expect(repo.oidcExchangeCalls, hasLength(1));
      expect(_location(container), WaxRoute.home);
    });

    testWidgets('approved by single sign-on that is not there to sign in by '
        'names no password', (tester) async {
      final repo = _open();
      final secret = _asked(repo, provider: 'gone');
      _decide(repo, JoinRequestState.approved);
      await _join(tester, repo: repo, link: secret);
      expect(_status('approved'), findsOneWidget);
      expect(find.textContaining('password'), findsNothing);
      expect(find.text('Sign in as sam.'), findsOneWidget);
    });

    testWidgets('declined, quotes why and takes another', (tester) async {
      final repo = _open(requests: true);
      final links = FakeJoinLinkStore(_asked(repo));
      _decide(repo, JoinRequestState.declined, reason: '<b>Ask me.</b>');
      final container = await _join(tester, repo: repo, links: links);

      expect(find.text('Your request was declined'), findsOneWidget);
      expect(find.text('"<b>Ask me.</b>"'), findsOneWidget);
      expect(_status('declined'), findsOneWidget);
      expect(_id(SemanticsIds.joinBack), findsOneWidget);
      await _press(tester, SemanticsIds.joinAgain);
      expect(find.text('Ask to join server.test.'), findsOneWidget);
      expect(await container.read(ownJoinRequestProvider.future), isNull);
      expect(links.kept, isNull);
    });

    testWidgets('declined where no more are taken offers no asking', (
      tester,
    ) async {
      final repo = _open();
      final secret = _asked(repo);
      _decide(repo, JoinRequestState.declined);
      await _join(tester, repo: repo, link: secret);
      expect(find.text('Your request was declined'), findsOneWidget);
      expect(find.textContaining('"'), findsNothing);
      expect(_id(SemanticsIds.joinAgain), findsNothing);
    });

    testWidgets('gone, says so over the page without a link', (tester) async {
      final repo = _open(requests: true);
      final settings = MemoryClientSettingsStore();
      final links = FakeJoinLinkStore(_asked(repo));
      final container = await _join(
        tester,
        repo: repo,
        links: links,
        settings: settings,
      );
      repo.joinRequestsById.clear();
      await tester.pump(const Duration(seconds: 10));
      await tester.pumpAndSettle();

      expect(find.text('There is no request here any more'), findsOneWidget);
      expect(find.text('Ask to join server.test.'), findsOneWidget);
      expect(links.kept, isNull);
      expect(await container.read(ownJoinRequestProvider.future), isNull);
    });
  });

  group('signed in already', () {
    testWidgets('an invite asks to sign out first, and survives it', (
      tester,
    ) async {
      final repo = _signedIn();
      final token = await _invite(repo);
      final links = FakeJoinLinkStore(token);
      final container = appContainer(
        repo: repo,
        extra: [joinLinkStoreProvider.overrideWithValue(links)],
      );
      await _join(tester, container: container);

      expect(find.text('You are signed in as admin.'), findsOneWidget);
      expect(
        find.text('This link makes a new account. Sign out to use it.'),
        findsOneWidget,
      );
      expect(_id(SemanticsIds.joinUsername), findsNothing);
      await _press(tester, SemanticsIds.joinSignOut);
      expect(_location(container), WaxRoute.join);
      expect(find.text('admin invited you to server.test.'), findsOneWidget);
      expect(links.kept, token);
    });

    // The link in the chat is where they know the address from.
    testWidgets('an invite that no longer works offers no signing out', (
      tester,
    ) async {
      final repo = _signedIn();
      final token = await _invite(repo);
      repo.changeInvite(
        repo.invitesById.values.single,
        state: InviteState.usedUp,
      );
      final container = await _join(tester, repo: repo, link: token);
      expect(find.text('You are signed in as admin.'), findsOneWidget);
      expect(
        find.text('This link was for a new account, and no longer works.'),
        findsOneWidget,
      );
      expect(_id(SemanticsIds.joinSignOut), findsNothing);
      await _press(tester, SemanticsIds.joinStay);
      expect(_location(container), WaxRoute.home);
    });

    testWidgets('or to stay, which drops the link and goes home', (
      tester,
    ) async {
      final repo = _signedIn();
      final links = FakeJoinLinkStore(await _invite(repo));
      final container = await _join(tester, repo: repo, links: links);
      await tester.tap(_id(SemanticsIds.joinStay));
      for (var i = 0; i < 20; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }
      expect(_location(container), WaxRoute.home);
      expect(links.kept, isNull);
    });

    testWidgets('a status link shows the status, with no way to sign in', (
      tester,
    ) async {
      final repo = _signedIn(requests: true);
      final secret = _asked(repo);
      _decide(repo, JoinRequestState.approved);
      await _join(tester, repo: repo, link: secret);
      expect(find.text('You are signed in as admin.'), findsOneWidget);
      expect(find.text('You are in'), findsOneWidget);
      expect(_id(SemanticsIds.joinSignIn), findsNothing);
      expect(_id(SemanticsIds.joinBack), findsNothing);
      expect(_id(SemanticsIds.joinStay), findsOneWidget);
    });

    testWidgets('a status link the server no longer knows is asked once', (
      tester,
    ) async {
      final repo = _signedIn();
      await _join(tester, repo: repo, link: 'wxr_long-gone');
      expect(find.text('There is no request here any more'), findsOneWidget);
      final asked = repo.joinStatusCalls.length;
      await tester.pump(const Duration(minutes: 5));
      expect(repo.joinStatusCalls.length, asked);
    });

    testWidgets('and with no link, goes home', (tester) async {
      final container = appContainer(
        repo: _signedIn(),
        extra: [joinLinkStoreProvider.overrideWithValue(FakeJoinLinkStore())],
      );
      await pumpWholeApp(tester, container: container);
      container.read(routerProvider).go(WaxRoute.join);
      for (var i = 0; i < 20; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }
      expect(_location(container), WaxRoute.home);
      expect(find.byType(JoinScreen), findsNothing);
    });
  });

  group('the way in from sign-in', () {
    Future<ProviderContainer> signIn(
      WidgetTester tester,
      FakeRepository repo, {
      ClientSettingsStore? settings,
    }) => pumpApp(
      tester,
      const LoginScreen(),
      container: appContainer(repo: repo, settings: settings),
    );

    testWidgets('offers asking where requests are taken', (tester) async {
      await signIn(tester, _open(requests: true));
      expect(find.text('Ask to join'), findsOneWidget);
    });

    testWidgets('else an invite', (tester) async {
      await signIn(tester, _open());
      expect(find.text('I have an invite'), findsOneWidget);
    });

    testWidgets('and the request this device has', (tester) async {
      final settings = MemoryClientSettingsStore();
      await settings.write(
        ClientSettingKeys.joinRequestOf(_server),
        '{"username":"sam","secret":"wxr_x"}',
      );
      await signIn(tester, _open(requests: true), settings: settings);
      expect(find.text('See your request'), findsOneWidget);
    });

    for (final (code, params, said) in <(String, Map<String, String>?, String)>[
      (
        'account-pending',
        null,
        'Your request to join is waiting for an administrator. You can sign '
            'in once it is approved.',
      ),
      (
        'request-declined',
        {'words': 'Not yet.'},
        'Your request to join was declined: Not yet.',
      ),
    ]) {
      final refusal = WaxDeckApiException(
        code: code,
        message: 'no',
        params: params,
        statusCode: 403,
      );

      testWidgets('$code is said as itself', (tester) async {
        final repo = _open()..loginError = refusal;
        await signIn(tester, repo);
        await tester.enterText(_id(SemanticsIds.loginUsername), 'sam');
        await tester.enterText(_id(SemanticsIds.loginPassword), 'po-ta-toes');
        await _press(tester, SemanticsIds.loginSubmit);
        expect(find.text(said), findsOneWidget);
      });

      testWidgets('$code is said as itself after single sign-on', (
        tester,
      ) async {
        final repo = _open()
          ..ssoProviders = const [
            OidcProvider(
              id: 'dex',
              displayName: 'Dex',
              startUrl: '$_server/api/v1/auth/oidc/start?provider=dex',
            ),
          ]
          ..oidcExchangeError = refusal;
        final browser = _Browser();
        await pumpApp(
          tester,
          const LoginScreen(),
          container: appContainer(
            repo: repo,
            extra: [
              urlOpenerProvider.overrideWithValue(browser),
              deepLinkProvider.overrideWithValue(browser),
            ],
          ),
        );
        await tester.tap(_id(SemanticsIds.oidcLogin('dex')));
        await tester.pump();
        browser.comeBack();
        await tester.pumpAndSettle();
        expect(find.text(said), findsOneWidget);
      });
    }
  });

  testWidgets('the request form is the app\'s own page, and back is sign-in', (
    tester,
  ) async {
    await pumpApp(
      tester,
      const LoginScreen(),
      container: appContainer(repo: _open(requests: true)),
    );
    await _press(tester, SemanticsIds.joinOpen);
    expect(find.byType(WaxScaffold), findsOneWidget);
    expect(_id(SemanticsIds.joinUsername), findsOneWidget);
    await tester.tap(find.bySemanticsLabel('Back'));
    await tester.pumpAndSettle();
    expect(_id(SemanticsIds.loginSubmit), findsOneWidget);
  });

  for (final (name, size) in <(String, Size)>[
    ('sits centred under the bar where there is room', const Size(800, 1600)),
    ('scrolls where there is not', const Size(800, 500)),
  ]) {
    testWidgets('the request form $name', (tester) async {
      tester.view.physicalSize = size;
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await pumpApp(
        tester,
        const JoinScreen(),
        container: appContainer(repo: _open(requests: true)),
      );
      final form = tester.getRect(find.byType(Form));
      final bar = tester.getRect(find.byType(AppBar)).bottom;
      if (size.height > 1000) {
        // As the sign-in form is: in the middle of what the bar leaves.
        final page = tester.getRect(
          find.ancestor(of: find.byType(Form), matching: find.byType(Center)),
        );
        expect(page.top, closeTo(bar, 1));
        expect(page.bottom, closeTo(size.height, 1));
        expect(form.top - bar, greaterThan(WaxSpace.s48));
      } else {
        final submit = _id(SemanticsIds.joinSubmit);
        // Scrolling lays the page out again, and must not build the form
        // again with it.
        final built = tester.widget<Form>(find.byType(Form));
        await tester.ensureVisible(find.byType(WaxButton).first);
        await tester.pumpAndSettle();
        expect(tester.widget<Form>(find.byType(Form)), same(built));
        expect(tester.getRect(submit).bottom, lessThanOrEqualTo(size.height));
      }
    });
  }

  group('at 360 wide and twice the text size', () {
    Future<void> narrow(WidgetTester tester) async {
      tester.view.physicalSize = const Size(360, 740);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      tester.platformDispatcher.textScaleFactorTestValue = 2;
      addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
    }

    testWidgets('an invite, its form and a refusal', (tester) async {
      await narrow(tester);
      final repo = _open();
      final token = await _invite(
        repo,
        libraries: const LibraryAccess(
          mode: 'granted',
          libraryPids: ['Music', 'Audiobooks of the household'],
        ),
        upload: true,
        roles: const ['admin'],
      );
      await _join(tester, repo: repo, link: token);
      repo.joinError = const WaxDeckApiException(
        code: 'rate-limited',
        message: 'slow',
      );
      await _fill(tester);
      await _press(tester, SemanticsIds.joinSubmit);
      expect(tester.takeException(), isNull);
    });

    testWidgets('a request form with its paste field', (tester) async {
      await narrow(tester);
      await _join(tester, repo: _open(requests: true));
      await _press(tester, SemanticsIds.joinHaveInvite);
      expect(tester.takeException(), isNull);
    });

    testWidgets('each state of a request', (tester) async {
      await narrow(tester);
      for (final state in JoinRequestState.values) {
        final repo = _open(requests: true);
        final secret = _asked(repo);
        if (state != JoinRequestState.waiting) {
          _decide(repo, state, reason: 'Ask me in person first, please.');
        }
        await _join(tester, repo: repo, link: secret);
        expect(tester.takeException(), isNull, reason: '$state');
        await tester.pumpWidget(const SizedBox());
      }
    });

    testWidgets('signed in with a link', (tester) async {
      await narrow(tester);
      final repo = _signedIn();
      await _join(tester, repo: repo, link: await _invite(repo));
      expect(tester.takeException(), isNull);
    });

    testWidgets('invite only, and a link for another server', (tester) async {
      await narrow(tester);
      await _join(tester);
      await tester.enterText(
        _id(SemanticsIds.joinLink),
        'https://music.household.example.com/join#wxi_elsewhere',
      );
      await _press(tester, SemanticsIds.joinLinkSubmit);
      expect(tester.takeException(), isNull);
    });
  });
}

/// An identity provider that comes back with the one-time code only when
/// told to.
class _Browser implements UrlOpenerPort, DeepLinkPort {
  final _links = StreamController<Uri>.broadcast();
  var opened = 0;

  void comeBack() => _links.add(Uri.parse('waxdeck://auth?code=one-time'));

  @override
  Future<void> open(String url) async => opened++;

  @override
  Stream<Uri> get uriLinkStream => _links.stream;
}

/// A server that does not answer what the page asks first.
class _Away extends FakeRepository {
  var away = true;

  @override
  Future<BootstrapStatus> bootstrapStatus() async => away
      ? throw const WaxDeckApiException(code: 'transport', message: 'no route')
      : await super.bootstrapStatus();
}
