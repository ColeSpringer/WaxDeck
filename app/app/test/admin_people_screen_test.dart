import 'dart:async';

import 'package:clock/clock.dart';
import 'package:flutter/rendering.dart' show RenderParagraph;
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_riverpod/misc.dart' show Override;
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/admin/invite_link.dart';
import 'package:waxdeck/src/admin/people_add.dart';
import 'package:waxdeck/src/admin/people_providers.dart';
import 'package:waxdeck/src/admin/people_screen.dart';
import 'package:waxdeck/src/admin/people_sheet.dart';
import 'package:waxdeck/src/admin/person_edit_screen.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_es.dart';
import 'package:waxdeck/src/providers.dart';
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

const _admin = SessionState(
  authenticated: true,
  user: WaxDeckUser(id: 'us-0', username: 'admin', roles: ['admin']),
);

/// The editor is a console location, and the console refuses an account
/// without the role, so the fake has to hold an administrator's session
/// for a row to open into anything.
Future<ProviderContainer> _mount(
  WidgetTester tester,
  FakeRepository repo, {
  PeopleShow show = PeopleShow.all,
  List<Override> overrides = const [],
  Size size = const Size(1000, 2400),
  Locale locale = const Locale('en'),
  bool settles = true,
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  repo.sessionState = _admin;
  final container = appContainer(repo: repo, extra: overrides);
  await mountApp(
    tester,
    PeopleScreen(show: show),
    container: container,
    locale: locale,
  );
  if (settles) await tester.pumpAndSettle();
  return container;
}

UserAccount _account(
  String id, {
  String username = 'barliman',
  List<String> roles = const ['user'],
  bool disabled = false,
  Permissions permissions = const Permissions(),
}) => UserAccount(
  id: id,
  username: username,
  roles: roles,
  createdAt: DateTime.utc(2026, 7, 1),
  libraryAccess: const LibraryAccess(mode: 'all'),
  disabled: disabled,
  permissions: permissions,
);

/// An invite, live unless [state] says otherwise.
Invite _invite(
  String id, {
  String? note,
  InviteState state = InviteState.live,
  List<String> roles = const ['user'],
  LibraryAccess? access,
  Permissions? permissions,
  bool uploads = false,
  int maxUses = 1,
  int usedCount = 0,
  List<InviteJoin> joined = const [],
  DateTime? expiresAt,
  String createdBy = 'admin',
}) => Invite(
  id: id,
  note: note,
  state: state,
  roles: roles,
  libraryAccess: access,
  permissions: permissions,
  uploadEnabled: uploads,
  maxUses: maxUses,
  usedCount: usedCount,
  joined: joined,
  expiresAt: expiresAt,
  createdAt: DateTime.utc(2026, 7, 1),
  createdBy: createdBy,
);

Finder _id(String id) => find.bySemanticsIdentifier(id);

Finder _in(String id, Finder what) =>
    find.descendant(of: _id(id), matching: what);

Future<void> _press(WidgetTester tester, String id) async {
  final control = _id(id);
  await tester.ensureVisible(control);
  await tester.pumpAndSettle();
  await tester.tap(control);
  await tester.pumpAndSettle();
}

/// Opens the invite [id]'s menu and answers its rows, by what they do.
Future<List<String>> _menu(WidgetTester tester, String id) async {
  await _press(tester, SemanticsIds.inviteMenu(id));
  return <String>[
    for (final action in ['new-link', 'change', 'revoke', 'delete'])
      if (_id(SemanticsIds.inviteMenuAction(action, id)).evaluate().isNotEmpty)
        action,
  ];
}

Future<void> _act(WidgetTester tester, String action, String id) async {
  await _menu(tester, id);
  await tester.tap(_id(SemanticsIds.inviteMenuAction(action, id)));
  await tester.pumpAndSettle();
}

/// What is copied from here on.
List<String> _clipboard(WidgetTester tester) {
  final copied = <String>[];
  final messenger = tester.binding.defaultBinaryMessenger;
  messenger.setMockMethodCallHandler(SystemChannels.platform, (call) async {
    if (call.method == 'Clipboard.setData') {
      copied.add((call.arguments as Map)['text'] as String);
    }
    return null;
  });
  addTearDown(
    () => messenger.setMockMethodCallHandler(SystemChannels.platform, null),
  );
  return copied;
}

String _location(WidgetTester tester) =>
    GoRouter.of(tester.element(find.byType(PeopleScreen).first))
        .routerDelegate
        .currentConfiguration
        .uri
        .toString();

const _taken = WaxDeckApiException(
  code: 'conflict',
  message: 'that username is taken',
  params: {'reason': 'username-taken'},
  statusCode: 409,
);

const _decided = WaxDeckApiException(
  code: 'conflict',
  message: 'somebody decided this request already',
  params: {'reason': 'request-decided'},
  statusCode: 409,
);

/// An invite that ended since the list was read, refused for [reason].
WaxDeckApiException _over(String reason) => WaxDeckApiException(
  code: 'conflict',
  message: 'the sentence of the server',
  params: {'reason': reason},
  statusCode: 409,
);

void main() {
  group('the page', () {
    testWidgets('who waits, who is invited, then the accounts, and only the '
        'accounts with nobody else', (tester) async {
      final repo = FakeRepository()
        ..usersById['us-1'] = _account('us-1')
        ..invitesById['iv-1'] = _invite('iv-1', note: 'For Sam')
        ..fileJoinRequest('pippin')
        ..fileJoinRequest('merry');
      final container = await _mount(tester, repo);
      double top(String id) => tester.getTopLeft(_id(id)).dy;
      final order = [
        top(SemanticsIds.requestRow('jr-FAKE0')),
        top(SemanticsIds.requestRow('jr-FAKE1')),
        top(SemanticsIds.inviteRow('iv-1')),
        top(SemanticsIds.userRow('us-1')),
      ];
      expect(order, orderedEquals([...order]..sort()));

      repo.joinRequestsById.clear();
      repo.invitesById.clear();
      peopleMoved(container);
      await tester.pumpAndSettle();
      expect(_id(SemanticsIds.peopleWaiting), findsNothing);
      expect(_id(SemanticsIds.peopleInvited), findsNothing);
      expect(_id(SemanticsIds.userRow('us-1')), findsOneWidget);
      expect(find.text('Nobody is waiting to join'), findsNothing);
    });

    testWidgets('lists accounts with their role and state', (tester) async {
      await _mount(
        tester,
        FakeRepository()
          ..usersById['us-1'] = _account(
            'us-1',
            username: 'gandalf',
            // Both, as a provider's administrator group gives them.
            roles: const ['admin', 'user'],
          )
          ..usersById['us-2'] = _account(
            'us-2',
            username: 'lotho',
            disabled: true,
          ),
      );
      expect(
        _in(SemanticsIds.userRow('us-1'), find.text('Administrator')),
        findsOneWidget,
      );
      expect(
        _in(SemanticsIds.userRow('us-2'), find.text('Member')),
        findsOneWidget,
      );
      expect(
        _in(SemanticsIds.userRow('us-2'), find.text('Disabled')),
        findsOneWidget,
      );
    });

    testWidgets('each section alone is a location, and says so when nobody '
        'is in it', (tester) async {
      final repo = FakeRepository()
        ..usersById['us-1'] = _account('us-1')
        ..invitesById['iv-1'] = _invite('iv-1')
        ..fileJoinRequest('pippin');
      await _mount(tester, repo);
      expect(
        _in(SemanticsIds.peopleShow('requests'), find.text('Waiting (1)')),
        findsOneWidget,
      );

      await _press(tester, SemanticsIds.peopleShow('requests'));
      expect(_location(tester), WaxRoute.peopleRequests);
      // Its own page now: the one the app declares there.
      expect(_id(SemanticsIds.requestRow('jr-FAKE0')), findsOneWidget);
      expect(_id(SemanticsIds.inviteRow('iv-1')), findsNothing);
      expect(_id(SemanticsIds.userRow('us-1')), findsNothing);

      await _press(tester, SemanticsIds.peopleShow('accounts'));
      expect(_location(tester), WaxRoute.peopleAccounts);
      expect(_id(SemanticsIds.requestRow('jr-FAKE0')), findsNothing);
      expect(_id(SemanticsIds.userRow('us-1')), findsOneWidget);

      repo.joinRequestsById.clear();
      repo.invitesById.clear();
      peopleMoved(
        ProviderScope.containerOf(tester.element(find.byType(PeopleScreen))),
      );
      await _press(tester, SemanticsIds.peopleShow('requests'));
      expect(find.text('Nobody is waiting to join'), findsOneWidget);
      expect(find.text('Waiting'), findsOneWidget, reason: 'no count of none');

      await _press(tester, SemanticsIds.peopleShow('invites'));
      expect(find.text('No invites yet'), findsOneWidget);
      expect(_id(SemanticsIds.invitesPast), findsNothing);
    });

    testWidgets('waits as the list it becomes, in a short window too', (
      tester,
    ) async {
      final never = Completer<List<Invite>>();
      addTearDown(() => never.complete(const []));
      await _mount(
        tester,
        FakeRepository()
          ..usersById['us-1'] = _account('us-1')
          ..fileJoinRequest('pippin'),
        overrides: [invitesProvider.overrideWith((ref) => never.future)],
        size: const Size(800, 420),
        settles: false,
      );
      await tester.pump(const Duration(milliseconds: 500));
      await tester.pump(const Duration(milliseconds: 500));

      expect(_id(SemanticsIds.requestRow('jr-FAKE0')), findsOneWidget);
      expect(find.byType(SkeletonShapes), findsOneWidget);
      expect(find.byType(WaxSpinner), findsNothing);
      // Not drawn yet: what lands above it would push it away.
      expect(_id(SemanticsIds.userRow('us-1')), findsNothing);
      expect(tester.takeException(), isNull);
      await tester.pumpWidget(const SizedBox());
    });

    // With the app's own retry left on: while an attempt runs a failing
    // read is AsyncLoading carrying the last error.
    for (final (down, title, others) in <(String, String, List<String>)>[
      (
        'requests',
        'Could not load who is waiting to join',
        [SemanticsIds.inviteRow('iv-1'), SemanticsIds.userRow('us-1')],
      ),
      (
        'invites',
        'Could not load the invites',
        [SemanticsIds.requestRow('jr-FAKE0'), SemanticsIds.userRow('us-1')],
      ),
      (
        'users',
        'Could not load the accounts',
        [SemanticsIds.requestRow('jr-FAKE0'), SemanticsIds.inviteRow('iv-1')],
      ),
    ]) {
      testWidgets('$down that do not load say so in their place while they '
          'are asked again, and the others stand', (tester) async {
        final repo = _DownRepository(down)
          ..usersById['us-1'] = _account('us-1')
          ..invitesById['iv-1'] = _invite('iv-1')
          ..fileJoinRequest('pippin');
        await _mount(tester, repo, settles: false);
        await tester.pump();
        // Past the first retry's delay: the read is loading again.
        await tester.pump(const Duration(seconds: 1));
        await tester.pump();

        expect(find.byType(ErrorState), findsOneWidget);
        expect(find.text(title), findsOneWidget);
        expect(find.text('down'), findsNothing, reason: 'explained, not raw');
        expect(find.widgetWithText(WaxButton, 'Try again'), findsOneWidget);
        for (final row in others) {
          expect(_id(row), findsOneWidget);
        }
        // Unmounted inside the test, so no retry timer outlives it.
        await tester.pumpWidget(const SizedBox());
      });
    }

    testWidgets('a short page fits its error face', (tester) async {
      await _mount(
        tester,
        _DownRepository('users'),
        show: PeopleShow.accounts,
        size: const Size(900, 220),
        settles: false,
      );
      await tester.pump();
      await tester.pump(const Duration(seconds: 1));
      await tester.pump();
      expect(tester.takeException(), isNull);
      expect(find.byType(ErrorState), findsOneWidget);
      await tester.pumpWidget(const SizedBox());
    });

    testWidgets('pages the accounts at the end of the scroll', (tester) async {
      final repo = _PagedAccounts();
      await _mount(tester, repo, size: const Size(1000, 700));
      expect(repo.cursors, everyElement(isNull));
      repo.cursors.clear();
      await tester.drag(find.byType(CustomScrollView), const Offset(0, -5000));
      await tester.pumpAndSettle();
      expect(repo.cursors, ['50']);
      expect(_id(SemanticsIds.userRow('us-59')), findsOneWidget);
    });
  });

  group('somebody waiting', () {
    testWidgets('says who, when, how they came and what they wrote, a '
        "stranger's words as plain text", (tester) async {
      const wrote = 'Hi <b>there</b>\n[click](https://evil.example) & co';
      final repo = FakeRepository()
        ..ssoProviders.add(
          const OidcProvider(
            id: 'authentik',
            displayName: 'Family login',
            startUrl: '/auth/oidc/start',
          ),
        )
        ..fileJoinRequest(
          'pippin',
          displayName: 'Peregrin Took',
          note: wrote,
          requestedAt: DateTime.now().subtract(const Duration(hours: 3)),
        )
        ..fileJoinRequest(
          'merry',
          provider: 'authentik',
          email: 'merry@example.com',
          requestedAt: DateTime.now(),
        )
        ..fileJoinRequest('sam', provider: 'gone', requestedAt: DateTime.now());
      await _mount(tester, repo);
      final first = SemanticsIds.requestRow('jr-FAKE0');
      expect(_in(first, find.text('Peregrin Took (pippin)')), findsOneWidget);
      expect(_in(first, find.text('Asked 3 h ago')), findsOneWidget);
      expect(_in(first, find.text('"$wrote"')), findsOneWidget);
      expect(
        find.ancestor(
          of: find.text('"$wrote"'),
          matching: find.byType(SelectableRegion),
        ),
        findsOneWidget,
      );
      expect(
        _in(
          SemanticsIds.requestRow('jr-FAKE1'),
          find.text('Asked just now, by Family login, merry@example.com'),
        ),
        findsOneWidget,
      );
      expect(
        _in(
          SemanticsIds.requestRow('jr-FAKE2'),
          find.text('Asked just now, by gone'),
        ),
        findsOneWidget,
      );
    });

    testWidgets('a plain yes is two taps, and asks for nothing but the '
        'default', (tester) async {
      final repo = FakeRepository()..fileJoinRequest('pippin');
      final container = await _mount(tester, repo);
      expect(await container.read(waitingPeopleProvider.future), 1);
      await tester.tap(_id(SemanticsIds.requestApprove('jr-FAKE0')));
      await tester.pumpAndSettle();
      expect(find.text('Approve pippin'), findsOneWidget);
      await tester.tap(_id(SemanticsIds.requestApproveConfirm));
      await tester.pumpAndSettle();

      expect(repo.approveJoinCalls, [
        (
          requestId: 'jr-FAKE0',
          roles: null,
          libraryAccess: null,
          permissions: null,
          uploadEnabled: null,
          uploadQuotaBytes: null,
        ),
      ]);
      expect(
        container.read(shellMessagesProvider)?.build(AppLocalizationsEn()),
        'pippin can sign in now.',
      );
      expect(find.byType(PeopleSheet), findsNothing);
      expect(_id(SemanticsIds.requestRow('jr-FAKE0')), findsNothing);
      expect(_id(SemanticsIds.userRow('us-FAKE0')), findsOneWidget);
      expect(container.read(waitingPeopleProvider).value, 0);
    });

    testWidgets('somebody from single sign-on whose name went is said by the '
        'name they got', (tester) async {
      final repo = FakeRepository()
        ..usersById['us-1'] = _account('us-1', username: 'pippin')
        ..fileJoinRequest('pippin', provider: 'dex');
      final container = await _mount(tester, repo);
      await _press(tester, SemanticsIds.requestApprove('jr-FAKE0'));
      await _press(tester, SemanticsIds.requestApproveConfirm);
      expect(
        container.read(shellMessagesProvider)?.build(AppLocalizationsEn()),
        'pippin2 can sign in now.',
      );
    });

    testWidgets('a child, and an administrator, ask for what they are', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..fileJoinRequest('pippin')
        ..fileJoinRequest('gandalf');
      await _mount(tester, repo);
      await _press(tester, SemanticsIds.requestApprove('jr-FAKE0'));
      await _press(tester, SemanticsIds.accountPreset('child'));
      await _press(tester, SemanticsIds.requestApproveConfirm);
      await _press(tester, SemanticsIds.requestApprove('jr-FAKE1'));
      await _press(tester, SemanticsIds.accountPreset('administrator'));
      await _press(tester, SemanticsIds.requestApproveConfirm);

      final [child, admin] = repo.approveJoinCalls;
      expect(child.roles, isNull);
      expect(child.permissions!.download, isFalse);
      expect(child.permissions!.tagDeny.single.key, 'ITUNESADVISORY');
      expect(admin.roles, ['admin']);
      expect(admin.permissions, isNull);
    });

    testWidgets('a name gone since is said in the sheet, which stays as it '
        'was filled in', (tester) async {
      final repo = FakeRepository()
        ..fileJoinRequest('pippin')
        ..decideJoinError = _taken;
      await _mount(tester, repo);
      await _press(tester, SemanticsIds.requestApprove('jr-FAKE0'));
      await _press(tester, SemanticsIds.userUploadEnabled);
      await _press(tester, SemanticsIds.requestApproveConfirm);
      expect(
        find.descendant(
          of: find.byType(PeopleSheet),
          // Not to choose another: that is not the administrator's to do.
          matching: find.text(
            'An account has that name by now. They can ask again under '
            'another one.',
          ),
        ),
        findsOneWidget,
      );
      repo.decideJoinError = null;
      await _press(tester, SemanticsIds.requestApproveConfirm);
      expect(repo.approveJoinCalls.last.uploadEnabled, isTrue);
      expect(find.byType(PeopleSheet), findsNothing);
    });

    testWidgets('decided by somebody else meanwhile, the page says so and '
        'reads again', (tester) async {
      for (final confirm in ['approve', 'decline']) {
        final repo = FakeRepository()
          ..fileJoinRequest('pippin')
          ..decideJoinError = _decided;
        final container = await _mount(tester, repo);
        repo.joinRequestsById.clear();
        if (confirm == 'approve') {
          await _press(tester, SemanticsIds.requestApprove('jr-FAKE0'));
          await _press(tester, SemanticsIds.requestApproveConfirm);
        } else {
          await _press(tester, SemanticsIds.requestDecline('jr-FAKE0'));
          await _press(tester, SemanticsIds.requestDeclineConfirm);
        }
        expect(find.byType(PeopleSheet), findsNothing);
        expect(find.byType(AlertDialog), findsNothing);
        expect(
          container.read(shellMessagesProvider)?.build(AppLocalizationsEn()),
          'Somebody already decided this request.',
        );
        expect(_id(SemanticsIds.requestRow('jr-FAKE0')), findsNothing);
        await tester.pumpWidget(const SizedBox());
      }
    });

    testWidgets('a second press while one is out does nothing', (tester) async {
      final gate = Completer<void>();
      final repo = FakeRepository()
        ..fileJoinRequest('pippin')
        ..decideJoinGate = gate;
      await _mount(tester, repo);
      await _press(tester, SemanticsIds.requestApprove('jr-FAKE0'));
      for (var i = 0; i < 2; i++) {
        await tester.tap(
          _id(SemanticsIds.requestApproveConfirm),
          warnIfMissed: false,
        );
        await tester.pump(const Duration(milliseconds: 100));
      }
      expect(repo.approveJoinCalls, hasLength(1));
      gate.complete();
      await tester.pumpAndSettle();
    });

    testWidgets('a decline tells them why, or nothing, and says where the '
        'request is now', (tester) async {
      final repo = FakeRepository()
        ..fileJoinRequest('wormtongue')
        ..fileJoinRequest('lotho');
      final container = await _mount(tester, repo);
      await _press(tester, SemanticsIds.requestDecline('jr-FAKE0'));
      await tester.enterText(
        _id(SemanticsIds.requestDeclineReason),
        ' Ask me in person ',
      );
      await _press(tester, SemanticsIds.requestDeclineConfirm);
      await _press(tester, SemanticsIds.requestDecline('jr-FAKE1'));
      await _press(tester, SemanticsIds.requestDeclineConfirm);
      expect(repo.declineJoinCalls, [
        (requestId: 'jr-FAKE0', reason: 'Ask me in person'),
        (requestId: 'jr-FAKE1', reason: null),
      ]);
      expect(_id(SemanticsIds.peopleWaiting), findsNothing);
      expect(
        container.read(shellMessagesProvider)?.build(AppLocalizationsEn()),
        'lotho was declined. You can still approve them under Declined '
        'requests.',
      );
      // Which is there, on a server nobody was ever invited to.
      expect(_id(SemanticsIds.requestRow('jr-FAKE1')), findsNothing);
      await _press(tester, SemanticsIds.requestsDeclined);
      expect(_id(SemanticsIds.requestRow('jr-FAKE1')), findsOneWidget);
    });

    testWidgets('a decline that is refused keeps the words', (tester) async {
      final repo = FakeRepository()
        ..fileJoinRequest('lotho')
        ..decideJoinError = const WaxDeckApiException(
          code: 'internal',
          message: 'boom',
          statusCode: 500,
        );
      await _mount(tester, repo);
      await _press(tester, SemanticsIds.requestDecline('jr-FAKE0'));
      await tester.enterText(_id(SemanticsIds.requestDeclineReason), 'No room');
      await _press(tester, SemanticsIds.requestDeclineConfirm);
      expect(find.byType(AlertDialog), findsOneWidget);
      expect(find.text('No room'), findsOneWidget);
      repo.decideJoinError = null;
      await _press(tester, SemanticsIds.requestDeclineConfirm);
      expect(repo.declineJoinCalls.last.reason, 'No room');
      expect(find.byType(AlertDialog), findsNothing);
    });

    testWidgets('the declined ones are under a heading of their own, and '
        'can still be approved', (tester) async {
      final repo = FakeRepository()..invitesById['iv-1'] = _invite('iv-1');
      repo.fileJoinRequest('wormtongue');
      repo.decideJoinRequest(
        repo.joinRequestsById['jr-FAKE0']!,
        JoinRequestState.declined,
        reason: 'Not now',
      );
      await _mount(tester, repo);
      final row = SemanticsIds.requestRow('jr-FAKE0');
      expect(find.text('Declined requests'), findsOneWidget);
      expect(_id(row), findsNothing);
      await _press(tester, SemanticsIds.requestsDeclined);
      expect(_in(row, find.textContaining('by admin')), findsOneWidget);
      expect(_in(row, find.text('"Not now"')), findsOneWidget);
      expect(_id(SemanticsIds.requestDecline('jr-FAKE0')), findsNothing);

      await _press(tester, SemanticsIds.requestApprove('jr-FAKE0'));
      await _press(tester, SemanticsIds.requestApproveConfirm);
      expect(repo.approveJoinCalls.single.requestId, 'jr-FAKE0');
      expect(_id(row), findsNothing);
      expect(find.text('Declined requests'), findsNothing);
    });
  });

  group('an invite', () {
    testWidgets('says who it is for, what it gives, how long and how often', (
      tester,
    ) async {
      final year = DateTime.now().year;
      final repo = FakeRepository();
      for (final invite in [
        _invite('iv-1', expiresAt: DateTime(year, 12, 31, 12)),
        _invite('iv-2', note: 'For Gandalf', roles: const ['admin']),
        _invite(
          'iv-3',
          note: 'The cousins',
          access: const LibraryAccess(
            mode: 'granted',
            libraryPids: ['lb-1', 'lb-2'],
          ),
          uploads: true,
          maxUses: 5,
          usedCount: 2,
          expiresAt: DateTime(year + 2, 1, 3, 12),
        ),
        _invite(
          'iv-4',
          note: 'The kid',
          permissions: const Permissions(
            download: false,
            explicitContent: false,
            sharedOutputs: false,
            managePodcasts: false,
            tagDeny: [TagRule(key: 'ITUNESADVISORY', value: '1')],
          ),
          maxUses: 0,
          usedCount: 3,
        ),
        // None of the three, which must not read as the plainest of them.
        _invite(
          'iv-5',
          note: 'The archivist',
          permissions: const Permissions(delete: true),
          createdBy: 'gandalf',
        ),
      ]) {
        repo.invitesById[invite.id] = invite;
      }
      await _mount(tester, repo);
      void says(String id, List<String> lines) {
        for (final line in lines) {
          expect(
            _in(SemanticsIds.inviteRow(id), find.text(line)),
            findsOneWidget,
            reason: '$id: $line',
          );
        }
      }

      says('iv-1', [
        'Invite with no note',
        'Member, every library',
        'until Dec 31',
      ]);
      says('iv-2', ['For Gandalf', 'Administrator', 'for good']);
      says('iv-3', [
        'Member, 2 libraries, uploads',
        'until Jan 3, ${year + 2}, 2 of 5 used',
      ]);
      says('iv-4', ['Child, every library', 'for good, 3 used, no limit']);
      // Whose it is, where it is not one's own: it ends with their rights.
      says('iv-5', [
        'Own settings, every library',
        'for good, made by gandalf',
      ]);
    });

    testWidgets('offers what the server takes in each state, the past ones '
        'behind their heading', (tester) async {
      final repo = FakeRepository();
      for (final state in InviteState.values) {
        repo.invitesById['iv-${state.name}'] = _invite(
          'iv-${state.name}',
          state: state,
        );
      }
      await _mount(tester, repo);
      expect(_id(SemanticsIds.inviteRow('iv-live')), findsOneWidget);
      expect(_id(SemanticsIds.inviteRow('iv-expired')), findsNothing);
      await _press(tester, SemanticsIds.invitesPast);
      const offered = {
        'live': ['new-link', 'change', 'revoke'],
        'usedUp': ['change', 'delete'],
        'expired': ['new-link', 'change', 'delete'],
        'revoked': ['delete'],
      };
      const says = {
        'usedUp': 'used up',
        'expired': 'expired',
        'revoked': 'revoked',
      };
      for (final MapEntry(key: state, value: actions) in offered.entries) {
        expect(await _menu(tester, 'iv-$state'), actions, reason: state);
        await tester.tapAt(Offset.zero);
        await tester.pumpAndSettle();
        if (says[state] case final word?) {
          expect(
            _in(SemanticsIds.inviteRow('iv-$state'), find.text(word)),
            findsOneWidget,
          );
        }
      }
    });

    testWidgets('a new link asks first only where the old one works, and is '
        'shown once', (tester) async {
      final repo = FakeRepository()
        ..invitesById['iv-1'] = _invite('iv-1', note: 'For Sam')
        ..invitesById['iv-2'] = _invite('iv-2', state: InviteState.expired);
      await _mount(tester, repo);
      await _act(tester, 'new-link', 'iv-1');
      expect(find.text('The link you sent stops working.'), findsOneWidget);
      expect(repo.reissueInviteCalls, isEmpty);
      await tester.tap(find.text('Cancel'));
      await tester.pumpAndSettle();
      expect(repo.reissueInviteCalls, isEmpty);
      await _act(tester, 'new-link', 'iv-1');
      await _press(tester, SemanticsIds.inviteConfirm);
      expect(repo.reissueInviteCalls, ['iv-1']);
      expect(find.byType(InviteLinkDialog), findsOneWidget);
      await _press(tester, SemanticsIds.inviteLinkDone);

      await _press(tester, SemanticsIds.invitesPast);
      await _act(tester, 'new-link', 'iv-2');
      expect(repo.reissueInviteCalls, ['iv-1', 'iv-2']);
      expect(find.byType(InviteLinkDialog), findsOneWidget);
    });

    testWidgets('a new link of one that is over is refused in the language '
        'of the app', (tester) async {
      for (final (reason, sentence) in [
        ('invite-revoked', 'Esta invitación se ha revocado. Crea otra.'),
        (
          'invite-used',
          'Esta invitación está agotada. Cámbiala para que entre más gente o '
              'crea otra.',
        ),
      ]) {
        final repo = _Asked()
          ..invitesById['iv-1'] = _invite('iv-1')
          ..inviteError = _over(reason);
        final container = await _mount(
          tester,
          repo,
          locale: const Locale('es'),
        );
        final reads = repo.inviteReads;
        await _act(tester, 'new-link', 'iv-1');
        await _press(tester, SemanticsIds.inviteConfirm);
        expect(
          container.read(shellMessagesProvider)?.build(AppLocalizationsEs()),
          sentence,
        );
        expect(find.byType(InviteLinkDialog), findsNothing);
        expect(repo.inviteReads, reads + 1);
        await tester.pumpWidget(const SizedBox());
      }
    });

    testWidgets('a revoke asks, is for good, and moves it to the past; a '
        'delete takes it away', (tester) async {
      final repo = FakeRepository()..invitesById['iv-1'] = _invite('iv-1');
      await _mount(tester, repo);
      await _act(tester, 'revoke', 'iv-1');
      expect(
        find.text(
          'Its link stops working for good. Accounts made with it stay.',
        ),
        findsOneWidget,
      );
      await _press(tester, SemanticsIds.inviteConfirm);
      expect(repo.revokeInviteCalls, ['iv-1']);
      expect(_id(SemanticsIds.inviteRow('iv-1')), findsNothing);

      await _press(tester, SemanticsIds.invitesPast);
      expect(
        _in(SemanticsIds.inviteRow('iv-1'), find.text('revoked')),
        findsOneWidget,
      );
      // It sits beside Change, and who joined goes with it.
      await _act(tester, 'delete', 'iv-1');
      expect(repo.deleteInviteCalls, isEmpty);
      expect(
        find.text(
          'The record of who joined by it goes too. Their accounts stay.',
        ),
        findsOneWidget,
      );
      await _press(tester, SemanticsIds.inviteConfirm);
      expect(repo.deleteInviteCalls, ['iv-1']);
      expect(_id(SemanticsIds.inviteRow('iv-1')), findsNothing);
    });

    testWidgets('a change asks for what moved alone', (tester) async {
      final repo = FakeRepository()
        ..invitesById['iv-1'] = _invite(
          'iv-1',
          maxUses: 3,
          usedCount: 2,
          expiresAt: clock.now().add(const Duration(days: 2)),
        );
      await _mount(tester, repo);
      Future<void> life(String name) async {
        await _press(tester, SemanticsIds.inviteLife);
        await tester.tap(_id(SemanticsIds.inviteLifeOption(name)));
        await tester.pumpAndSettle();
      }

      // Opened to look.
      await _act(tester, 'change', 'iv-1');
      await _press(tester, SemanticsIds.inviteChange);
      expect(find.byType(AlertDialog), findsNothing);
      expect(repo.updateInviteCalls, isEmpty);

      await _act(tester, 'change', 'iv-1');
      await tester.enterText(_id(SemanticsIds.inviteUses), '1');
      await _press(tester, SemanticsIds.inviteChange);
      expect(
        find.text('2 people joined already. Enter 2 or more.'),
        findsOneWidget,
      );
      await tester.enterText(_id(SemanticsIds.inviteUses), '');
      await _press(tester, SemanticsIds.inviteChange);
      expect(
        find.text('Enter a whole number, or 0 for any number of people'),
        findsOneWidget,
      );
      expect(repo.updateInviteCalls, isEmpty);
      await tester.enterText(_id(SemanticsIds.inviteUses), '5');
      await _press(tester, SemanticsIds.inviteChange);
      expect(repo.updateInviteCalls.last, (
        inviteId: 'iv-1',
        maxUses: 5,
        expiresInDays: null,
      ));
      expect(find.byType(AlertDialog), findsNothing);

      await _act(tester, 'change', 'iv-1');
      await life('forGood');
      // And back to its own end, and off again.
      await life('keep');
      await life('month');
      await _press(tester, SemanticsIds.inviteChange);
      expect(repo.updateInviteCalls.last, (
        inviteId: 'iv-1',
        maxUses: null,
        expiresInDays: 30,
      ));
    });

    testWidgets('changing a used-up one starts at one more, an expired one '
        'at a week', (tester) async {
      final repo = FakeRepository()
        ..invitesById['iv-1'] = _invite(
          'iv-1',
          state: InviteState.usedUp,
          usedCount: 1,
          expiresAt: clock.now().add(const Duration(days: 2)),
        )
        ..invitesById['iv-2'] = _invite(
          'iv-2',
          state: InviteState.expired,
          expiresAt: clock.now().subtract(const Duration(days: 2)),
        );
      await _mount(tester, repo);
      await _press(tester, SemanticsIds.invitesPast);
      await _act(tester, 'change', 'iv-1');
      await _press(tester, SemanticsIds.inviteChange);
      expect(repo.updateInviteCalls.last, (
        inviteId: 'iv-1',
        maxUses: 2,
        expiresInDays: null,
      ));
      await _act(tester, 'change', 'iv-2');
      await _press(tester, SemanticsIds.inviteChange);
      expect(repo.updateInviteCalls.last, (
        inviteId: 'iv-2',
        maxUses: null,
        expiresInDays: 7,
      ));
      // Both work again.
      expect(_id(SemanticsIds.inviteRow('iv-1')), findsOneWidget);
      expect(_id(SemanticsIds.inviteRow('iv-2')), findsOneWidget);
    });

    testWidgets('a refused change is said where it was asked, and the list '
        'read again', (tester) async {
      final repo = _Asked()
        ..invitesById['iv-1'] = _invite('iv-1')
        ..inviteError = _over('invite-revoked');
      await _mount(tester, repo);
      final reads = repo.inviteReads;
      await _act(tester, 'change', 'iv-1');
      await tester.enterText(_id(SemanticsIds.inviteUses), '5');
      await _press(tester, SemanticsIds.inviteChange);
      expect(
        find.descendant(
          of: find.byType(AlertDialog),
          matching: find.text('This invite was revoked. Make another one.'),
        ),
        findsOneWidget,
      );
      expect(repo.inviteReads, reads + 1);
    });

    testWidgets('names who joined by it, each leading to their account while '
        'it is there', (tester) async {
      final repo = FakeRepository()
        ..usersById['us-1'] = _account('us-1', username: 'sam')
        ..invitesById['iv-1'] = _invite(
          'iv-1',
          maxUses: 5,
          usedCount: 2,
          joined: [
            InviteJoin(
              username: 'sam',
              userId: 'us-1',
              joinedAt: DateTime.utc(2026, 7, 2),
            ),
            InviteJoin(username: 'ted', joinedAt: DateTime.utc(2026, 7, 3)),
          ],
        );
      await _mount(tester, repo);
      final row = SemanticsIds.inviteRow('iv-1');
      expect(_in(row, find.text('ted')), findsOneWidget);
      expect(_in(row, find.widgetWithText(WaxButton, 'ted')), findsNothing);
      await _press(tester, SemanticsIds.inviteJoined('iv-1', 'us-1'));
      expect(
        tester
            .widget<PersonEditScreen>(find.byType(PersonEditScreen))
            .user
            .username,
        'sam',
      );
    });
  });

  group("an invite's link", () {
    Future<void> show(
      WidgetTester tester, {
      String url = 'https://music.example.com/join#wxi_abc',
      DateTime? expiresAt,
      int maxUses = 1,
      int usedCount = 0,
      Locale locale = const Locale('en'),
    }) async {
      tester.view.physicalSize = const Size(800, 1000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await pumpApp(
        tester,
        InviteLinkDialog(
          url: url,
          invite: _invite(
            'iv-1',
            expiresAt: expiresAt,
            maxUses: maxUses,
            usedCount: usedCount,
          ),
        ),
        routed: false,
        locale: locale,
      );
    }

    testWidgets('is there to select, to copy and to scan, with how long and '
        'for how many it works', (tester) async {
      final copied = _clipboard(tester);
      await show(tester, expiresAt: DateTime(2027, 1, 1, 12));
      expect(
        find.ancestor(
          of: find.text('https://music.example.com/join#wxi_abc'),
          matching: find.byType(SelectableRegion),
        ),
        findsOneWidget,
      );
      expect(find.byType(WaxQrCode), findsOneWidget);
      expect(
        find.text(
          'Works until Friday, January 1, for one person. '
          'It is not shown again.',
        ),
        findsOneWidget,
      );
      expect(_id(SemanticsIds.inviteLinkLocal), findsNothing);
      await _press(tester, SemanticsIds.inviteLinkCopy);
      expect(copied, ['https://music.example.com/join#wxi_abc']);
      expect(find.text('Copied'), findsOneWidget);
    });

    testWidgets('says for how many more, and for good', (tester) async {
      await show(tester, maxUses: 5, usedCount: 2);
      expect(
        find.text('Works for good, for 3 people. It is not shown again.'),
        findsOneWidget,
      );
      await show(tester, maxUses: 0, usedCount: 2);
      expect(
        find.text(
          'Works for good, for any number of people. It is not shown again.',
        ),
        findsOneWidget,
      );
      await show(
        tester,
        expiresAt: DateTime(2027, 1, 1, 12),
        locale: const Locale('es'),
      );
      expect(
        find.text(
          'Funciona hasta el viernes, 1 de enero, para una persona. '
          'No se vuelve a mostrar.',
        ),
        findsOneWidget,
      );
    });

    testWidgets('warns of an address only the home network has', (
      tester,
    ) async {
      await show(tester, url: 'http://192.168.1.20:4420/join#wxi_abc');
      expect(
        find.text('This address only works on your own network.'),
        findsOneWidget,
      );
    });

    test('which addresses those are', () {
      for (final host in [
        '192.168.1.20',
        '10.0.0.4',
        '172.16.0.9',
        '172.31.255.1',
        '169.254.3.4',
        '100.101.102.103',
        '127.0.0.1',
        'localhost',
        'nas',
        'NAS.local',
        'nas.lan',
        'nas.home.arpa',
        '[::1]',
        '[fd12:3456::1]',
        '[fe80::1]',
      ]) {
        expect(
          onlyOnOwnNetwork('http://$host:4420/join#x'),
          isTrue,
          reason: host,
        );
      }
      for (final host in [
        'music.example.com',
        'local.example.com',
        '172.32.0.1',
        '100.128.0.1',
        '8.8.8.8',
        '[2001:db8::1]',
        'box.tail1234.ts.net',
      ]) {
        expect(onlyOnOwnNetwork('https://$host/join#x'), isFalse, reason: host);
      }
    });

    test('a QR code grows with what it holds and has its three corners', () {
      for (final link in [
        'https://a.example/join#wxi_abc',
        'https://music.example.com/join#wxi_${'x' * 43}',
      ]) {
        final (:side, :dark) = qrModules(link);
        expect(dark, hasLength(side * side));
        bool at(int row, int column) => dark[row * side + column];
        // A finder's ring, its gap and its heart, in three corners.
        for (final (row, column) in [(0, 0), (0, side - 7), (side - 7, 0)]) {
          expect(at(row, column), isTrue);
          expect(at(row + 1, column + 1), isFalse);
          expect(at(row + 3, column + 3), isTrue);
        }
        // And none in the fourth.
        expect([
          for (var i = 0; i < 7; i++) at(side - 7, side - 7 + i),
        ], contains(false));
      }
      expect(qrModules('x' * 200).side, greaterThan(qrModules('x' * 20).side));
    });
  });

  group('adding somebody', () {
    testWidgets('by a link: a member, a week, one person, unless said', (
      tester,
    ) async {
      final repo = _Asked();
      await _mount(
        tester,
        repo,
        overrides: [
          serverBaseUrlProvider.overrideWithValue('https://wax.example.com'),
        ],
      );
      await _press(tester, SemanticsIds.personAdd);
      await tester.enterText(_id(SemanticsIds.inviteNote), 'For Samwise');
      await _press(tester, SemanticsIds.inviteCreate);
      expect(repo.inviteAsked, (
        note: 'For Samwise',
        roles: null,
        permissions: null,
        uploadEnabled: null,
        maxUses: 1,
        expiresInDays: 7,
      ));
      expect(find.byType(PeopleSheet), findsNothing);
      // Whole: the server knew no address of its own.
      expect(
        find.text('https://wax.example.com/join#wxi_fake-0'),
        findsOneWidget,
      );
      await _press(tester, SemanticsIds.inviteLinkDone);
      expect(_id(SemanticsIds.inviteRow('iv-FAKE0')), findsOneWidget);

      await _press(tester, SemanticsIds.personAdd);
      await _press(tester, SemanticsIds.accountPreset('child'));
      await _press(tester, SemanticsIds.inviteLife);
      await tester.tap(_id(SemanticsIds.inviteLifeOption('forGood')));
      await tester.pumpAndSettle();
      await tester.enterText(_id(SemanticsIds.inviteUses), '');
      await _press(tester, SemanticsIds.inviteCreate);
      expect(
        find.text('Enter a whole number, or 0 for any number of people'),
        findsOneWidget,
      );
      await tester.enterText(_id(SemanticsIds.inviteUses), '0');
      await _press(tester, SemanticsIds.inviteCreate);
      expect(repo.inviteAsked!.permissions!.download, isFalse);
      expect(repo.inviteAsked!.maxUses, 0);
      expect(repo.inviteAsked!.expiresInDays, 0);
      expect(repo.inviteAsked!.note, isNull);
    });

    testWidgets('a link made once the page was left is still shown', (
      tester,
    ) async {
      final gate = Completer<void>();
      final repo = FakeRepository()..createInviteGate = gate;
      await _mount(tester, repo);
      await _press(tester, SemanticsIds.personAdd);
      await tester.tap(_id(SemanticsIds.inviteCreate));
      await tester.pump(const Duration(milliseconds: 100));
      Navigator.of(tester.element(find.byType(PeopleSheet))).pop();
      await tester.pumpAndSettle();
      GoRouter.of(tester.element(find.byType(PeopleScreen))).go(WaxRoute.audit);
      await tester.pumpAndSettle();
      expect(find.byType(PeopleScreen), findsNothing);
      gate.complete();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(find.byType(InviteLinkDialog), findsOneWidget);
      expect(find.textContaining('/join#wxi_fake-0'), findsOneWidget);
    });

    testWidgets('a refused link keeps the sheet and what is in it', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..createInviteError = const WaxDeckApiException(
          code: 'read-only',
          message: 'read only',
          statusCode: 409,
        );
      await _mount(tester, repo);
      await _press(tester, SemanticsIds.personAdd);
      await tester.enterText(_id(SemanticsIds.inviteNote), 'For Samwise');
      await _press(tester, SemanticsIds.inviteCreate);
      expect(find.byType(PeopleSheet), findsOneWidget);
      expect(find.text('For Samwise'), findsOneWidget);
      expect(find.textContaining('read-only'), findsOneWidget);
    });

    testWidgets('by their account: checked before it is sent, then name and '
        'password to hand over once', (tester) async {
      final copied = _clipboard(tester);
      final repo = FakeRepository();
      await _mount(tester, repo);
      await _press(tester, SemanticsIds.personAdd);
      await _press(tester, SemanticsIds.personWay('account'));
      await _press(tester, SemanticsIds.personCreate);
      expect(find.text('Enter a username'), findsOneWidget);
      await tester.enterText(_id(SemanticsIds.personName), ' sam ');
      await tester.enterText(_id(SemanticsIds.personPassword), 'short');
      await _press(tester, SemanticsIds.personCreate);
      expect(repo.createUserCalls, isEmpty);
      final password = waxControl<WaxTextField>(SemanticsIds.personPassword);
      expect(
        tester.widget<WaxTextField>(password).errorText,
        'At least 8 characters',
      );
      await tester.enterText(_id(SemanticsIds.personPassword), 'po-ta-toes');
      await tester.enterText(
        _id(SemanticsIds.personDisplayName),
        'Samwise Gamgee',
      );
      await _press(tester, SemanticsIds.personCreate);
      expect(repo.createUserCalls, [
        (
          username: 'sam',
          password: 'po-ta-toes',
          displayName: 'Samwise Gamgee',
          roles: null,
          libraryAccess: null,
          permissions: null,
          uploadEnabled: null,
          uploadQuotaBytes: null,
        ),
      ]);
      expect(find.byType(PeopleSheet), findsNothing);
      expect(find.text('Username: sam\nPassword: po-ta-toes'), findsOneWidget);
      await _press(tester, SemanticsIds.personHandoverCopy);
      expect(copied, ['Username: sam\nPassword: po-ta-toes']);
      await _press(tester, SemanticsIds.personHandoverDone);
      expect(find.text('Samwise Gamgee (sam)'), findsOneWidget);
    });

    testWidgets('a made-up password is sixteen clear characters nobody '
        'confuses', (tester) async {
      await _mount(tester, FakeRepository());
      await _press(tester, SemanticsIds.personAdd);
      await _press(tester, SemanticsIds.personWay('account'));
      await _press(tester, SemanticsIds.personPasswordGenerate);
      final field = tester.widget<WaxTextField>(
        waxControl<WaxTextField>(SemanticsIds.personPassword),
      );
      expect(field.obscureText, isFalse);
      expect(field.controller!.text, hasLength(16));
      final made = {for (var i = 0; i < 200; i++) makePassword()};
      expect(made, hasLength(200));
      expect(made.join(), matches(r'^[a-zA-Z2-9]+$'));
      expect(made.join(), isNot(matches('[iloIO01]')));
    });

    testWidgets('a name somebody asked for leads to who asked, and one that '
        'is taken does not', (tester) async {
      final repo = FakeRepository()
        ..fileJoinRequest('sam')
        ..createUserError = const WaxDeckApiException(
          code: 'conflict',
          message: 'somebody asked to join with that username',
          params: {'reason': 'username-asked-for'},
          statusCode: 409,
        );
      await _mount(tester, repo);
      await _press(tester, SemanticsIds.personAdd);
      await _press(tester, SemanticsIds.personWay('account'));
      await tester.enterText(_id(SemanticsIds.personName), 'sam');
      await _press(tester, SemanticsIds.personPasswordGenerate);
      await _press(tester, SemanticsIds.personCreate);
      expect(_id(SemanticsIds.personSeeRequest), findsOneWidget);
      repo.createUserError = _taken;
      await _press(tester, SemanticsIds.personCreate);
      expect(_id(SemanticsIds.personSeeRequest), findsNothing);
      expect(find.text('sam'), findsWidgets, reason: 'the name stands');

      repo.createUserError = const WaxDeckApiException(
        code: 'conflict',
        message: 'somebody asked to join with that username',
        params: {'reason': 'username-asked-for'},
        statusCode: 409,
      );
      await _press(tester, SemanticsIds.personCreate);
      await _press(tester, SemanticsIds.personSeeRequest);
      expect(find.byType(PeopleSheet), findsNothing);
      expect(_location(tester), WaxRoute.peopleRequests);
      expect(_id(SemanticsIds.requestRow('jr-FAKE0')), findsOneWidget);
    });

    testWidgets('a link or an account leaves the choice where it is', (
      tester,
    ) async {
      await _mount(tester, FakeRepository());
      await _press(tester, SemanticsIds.personAdd);
      final choice = find.descendant(
        of: find.byType(PeopleSheet),
        matching: find.ancestor(
          of: _id(SemanticsIds.personWay('invite')),
          matching: find.byType(WaxSegmented),
        ),
      );
      final at = tester.getRect(choice);
      for (final way in ['account', 'invite']) {
        await _press(tester, SemanticsIds.personWay(way));
        expect(tester.getRect(choice), at, reason: way);
      }
    });

    testWidgets('adding somebody keeps clear of the scrollbar', (tester) async {
      await _mount(tester, FakeRepository(), size: const Size(1280, 600));
      await _press(tester, SemanticsIds.personAdd);
      for (final way in ['account', 'invite']) {
        await _press(tester, SemanticsIds.personWay(way));
        expectScrollLanesClear(tester, way);
      }
    }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

    testWidgets('a change of mind keeps what was typed and what they may do', (
      tester,
    ) async {
      final repo = _Asked();
      await _mount(tester, repo);
      await _press(tester, SemanticsIds.personAdd);
      await tester.enterText(_id(SemanticsIds.inviteNote), 'For Samwise');
      await _press(tester, SemanticsIds.accountPreset('administrator'));
      await _press(tester, SemanticsIds.personWay('account'));
      await _press(tester, SemanticsIds.personWay('invite'));
      await _press(tester, SemanticsIds.inviteCreate);
      expect(repo.inviteAsked!.note, 'For Samwise');
      expect(repo.inviteAsked!.roles, ['admin']);
    });
  });

  // A phone at twice the text, in the faces a listener sees.
  for (final locale in const [Locale('en'), Locale('es')]) {
    testWidgets('fits 360 wide at twice the text, sheets and dialogs too, '
        'in ${locale.languageCode}', (tester) async {
      await tester.runAsync(loadBundledType);
      tester.platformDispatcher.textScaleFactorTestValue = 2;
      addTearDown(tester.platformDispatcher.clearAllTestValues);
      final repo = FakeRepository()
        ..libraries.addAll(const [
          LibraryInfo(pid: 'lb-1', name: 'Music and field recordings'),
        ])
        ..usersById['us-1'] = _account('us-1', username: 'barliman-butterbur')
        ..invitesById['iv-1'] = _invite(
          'iv-1',
          note: 'For the whole Gamgee family',
          maxUses: 5,
          usedCount: 1,
          uploads: true,
          joined: [
            InviteJoin(
              username: 'hamfast-gamgee',
              userId: 'us-1',
              joinedAt: DateTime.utc(2026, 7, 2),
            ),
          ],
        )
        ..fileJoinRequest(
          'peregrin-took',
          displayName: 'Peregrin Took',
          note: 'It is me, from the birthday party',
          provider: 'authentik',
          email: 'peregrin.took@example.com',
        );
      await _mount(tester, repo, size: const Size(360, 640), locale: locale);
      void fits(String what) => expect(
        tester.takeException(),
        isNull,
        reason: '$what in ${locale.languageCode}',
      );
      fits('the page');
      Future<void> close() async {
        Navigator.of(
          tester.element(
            find.byType(PeopleSheet).evaluate().isEmpty
                ? find.byType(AlertDialog)
                : find.byType(PeopleSheet),
          ),
        ).pop();
        await tester.pumpAndSettle();
      }

      await _press(tester, SemanticsIds.requestApprove('jr-FAKE0'));
      fits('the approve sheet');
      // The button is in sight without a scroll.
      expect(
        tester.getRect(_id(SemanticsIds.requestApproveConfirm)).bottom,
        lessThanOrEqualTo(640),
      );
      await _press(tester, SemanticsIds.userAccessAll);
      await _press(tester, SemanticsIds.accountMore);
      fits('the approve sheet opened');
      await close();
      await _press(tester, SemanticsIds.requestDecline('jr-FAKE0'));
      fits('the decline dialog');
      await close();
      await _act(tester, 'change', 'iv-1');
      fits('the change dialog');
      // Words whole: the label is no taller than its lines at this width.
      expect(
        tester
            .renderObject<RenderParagraph>(
              find.text(
                locale.languageCode == 'en' ? 'Works for' : 'Funciona durante',
              ),
            )
            .size
            .height,
        lessThanOrEqualTo(2 * 40),
      );
      await close();
      await tester.tap(_id(SemanticsIds.personAdd));
      await tester.pumpAndSettle();
      fits('the invite form');
      await _press(tester, SemanticsIds.personWay('account'));
      fits('the account form');
      await _press(tester, SemanticsIds.personWay('invite'));
      await _press(tester, SemanticsIds.inviteCreate);
      expect(find.byType(InviteLinkDialog), findsOneWidget);
      fits('the link');
    });
  }

  testWidgets('the child preset locks the account down in one press', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(1200, 4000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository();
    repo.usersById['us-3'] = _account('us-3', username: 'merry');
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.userRow('us-3')));
    await tester.pumpAndSettle();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.accountPreset('child')),
    );
    await tester.pumpAndSettle();
    await tester.ensureVisible(
      find.bySemanticsIdentifier(SemanticsIds.userSave),
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.userSave));
    await tester.pumpAndSettle();

    final stored = repo.usersById['us-3']!;
    expect(stored.roles, ['user']);
    expect(stored.uploadEnabled, isFalse);
    expect(stored.permissions.download, isFalse);
    expect(stored.permissions.delete, isFalse);
    expect(stored.permissions.explicitContent, isFalse);
    // A deny rule for what files actually carry: there is no canonical
    // explicit flag in music metadata, so the advisory tag is what the
    // rules act on.
    expect(
      stored.permissions.tagDeny.map((r) => '${r.key}=${r.value}'),
      contains('ITUNESADVISORY=1'),
    );
  });

  testWidgets('a password set from the editor reaches the server', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(1200, 4000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository();
    repo.usersById['us-3'] = _account('us-3', username: 'merry');
    await _mount(tester, repo);
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.userRow('us-3')));
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.userSetPassword));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.descendant(
        of: find.byKey(const Key('user-new-password')),
        matching: find.byType(EditableText),
      ),
      'second-breakfast',
    );
    await tester.tap(find.byKey(const Key('user-set-password-confirm')));
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.setUserPasswordCalls, [
      (userId: 'us-3', newPassword: 'second-breakfast'),
    ]);
    expect(find.byKey(const Key('user-new-password')), findsNothing);
  });

  testWidgets('the account editor confirms its actions in Wax dialogs', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(1200, 4000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository();
    repo.usersById['us-3'] = _account('us-3', username: 'merry');
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.userRow('us-3')));
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.userSetPassword));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('user-new-password')), findsOneWidget);
    expect(
      find.byWidgetPredicate(
        (w) => w is WaxTextField && w.key == const Key('user-new-password'),
      ),
      findsOneWidget,
    );
    expect(find.byKey(const Key('user-set-password-confirm')), findsOneWidget);
    expect(
      find.byWidgetPredicate(
        (w) =>
            w is WaxButton && w.key == const Key('user-set-password-confirm'),
      ),
      findsOneWidget,
    );
    await tester.tap(find.widgetWithText(WaxButton, 'Cancel'));
    await tester.pumpAndSettle();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.userRevokeSessions),
    );
    await tester.pumpAndSettle();
    final confirm = tester.widget<WaxButton>(
      find.byKey(const Key('user-confirm')),
    );
    expect(confirm.kind, WaxButtonKind.destructive);
  });

  group('download speed limit', () {
    Finder box() => find.bySemanticsIdentifier(SemanticsIds.permMaxServe);
    Finder save() => find.bySemanticsIdentifier(SemanticsIds.userSave);

    String text(WidgetTester tester) => tester
        .widget<WaxTextField>(
          waxControl<WaxTextField>(SemanticsIds.permMaxServe),
        )
        .controller!
        .text;

    Future<void> open(WidgetTester tester) async {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.userRow('us-3')),
      );
      await tester.pumpAndSettle();
    }

    Future<FakeRepository> editor(
      WidgetTester tester,
      int? limit, {
      List<TagRule> deny = const [],
    }) async {
      tester.view.physicalSize = const Size(1200, 4000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final repo = FakeRepository();
      repo.usersById['us-3'] = _account(
        'us-3',
        username: 'merry',
        permissions: Permissions(maxServeKbps: limit, tagDeny: deny),
      );
      await _mount(tester, repo);
      await tester.pumpAndSettle();
      await open(tester);
      return repo;
    }

    Future<void> saveIt(WidgetTester tester) async {
      // A focused field scrolls itself back into view.
      FocusManager.instance.primaryFocus?.unfocus();
      await tester.pumpAndSettle();
      await tester.ensureVisible(save());
      await tester.pumpAndSettle();
      await tester.tap(save());
      await tester.pumpAndSettle();
    }

    int? stored(FakeRepository repo) =>
        repo.usersById['us-3']!.permissions.maxServeKbps;

    testWidgets('is shown and saved in Mbit/s', (tester) async {
      final repo = await editor(tester, null);
      expect(text(tester), '');
      expect(
        find.descendant(
          of: box(),
          matching: find.text('Empty keeps the server default'),
        ),
        findsOneWidget,
      );
      // A 0 lifts the server's own limits, and not an account's.
      expect(
        find.byWidgetPredicate(
          (widget) =>
              widget is WaxInfoTip &&
              widget.message == 'For no limit, enter a high number, not 0.',
        ),
        findsOneWidget,
      );

      await tester.enterText(box(), '2,5');
      await tester.pump();
      await saveIt(tester);
      expect(stored(repo), 2500);

      await open(tester);
      expect(text(tester), '2.5');
    });

    testWidgets('is kept by a save that does not touch it', (tester) async {
      final repo = await editor(tester, 1536);
      expect(text(tester), '1.536');

      await saveIt(tester);

      expect(stored(repo), 1536);
    });

    testWidgets('is lifted by an emptied field or a 0', (tester) async {
      for (final typed in ['', '0']) {
        final repo = await editor(tester, 1536);
        await tester.enterText(box(), typed);
        await saveIt(tester);
        expect(stored(repo), isNull, reason: '"$typed"');
        await tester.pumpWidget(const SizedBox.shrink());
      }
    });

    testWidgets('text that is no number saves nothing and is shown', (
      tester,
    ) async {
      // Rules enough to put the button well below the field, in a window
      // that cannot hold both.
      final repo = await editor(
        tester,
        1536,
        deny: [for (var i = 0; i < 60; i++) TagRule(key: 'ADVISORYTAG$i')],
      );
      tester.view.physicalSize = const Size(1200, 600);
      await tester.pumpAndSettle();
      await tester.ensureVisible(box());
      await tester.pumpAndSettle();
      await tester.enterText(box(), 'fast');
      await saveIt(tester);

      expect(stored(repo), 1536);
      expect(save(), findsOneWidget, reason: 'the editor stays');
      final error = find.text('Enter a number, such as 2.5');
      expect(error, findsOneWidget);
      // Brought back into view, not left above the fold.
      expect(tester.getRect(error).top, greaterThanOrEqualTo(0));
      expect(tester.getRect(error).bottom, lessThanOrEqualTo(600));
    });
  });

  testWidgets('the password editor keeps clear of its scrollbar', (
    tester,
  ) async {
    tester.view.devicePixelRatio = 1;
    tester.view.physicalSize = const Size(1280, 600);
    addTearDown(tester.view.reset);
    final repo = FakeRepository();
    repo.usersById['us-3'] = _account('us-3', username: 'merry');
    await _mount(tester, repo);
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.userRow('us-3')));
    await tester.pumpAndSettle();
    final set = find.bySemanticsIdentifier(SemanticsIds.userSetPassword);
    await tester.ensureVisible(set);
    await tester.pumpAndSettle();
    await tester.tap(set);
    await tester.pumpAndSettle();
    expectScrollLanesClear(tester, 'the field');
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));
}

/// A server on which one list cannot be read: it fails at once the first
/// time and waits on every retry, as on a server that has gone away.
class _DownRepository extends FakeRepository {
  _DownRepository(this.down);

  final String down;
  var _asked = false;

  Future<T> _read<T>(String list, Future<T> Function() read) async {
    if (list != down) return read();
    if (_asked) await Completer<void>().future;
    _asked = true;
    throw const WaxDeckApiException(
      code: 'internal',
      message: 'down',
      statusCode: 500,
    );
  }

  @override
  Future<UserPage> listUsers({String? cursor, int? limit}) =>
      _read('users', () => super.listUsers(cursor: cursor, limit: limit));

  @override
  Future<JoinRequestPage> listJoinRequests({
    String? state,
    String? cursor,
    int? limit,
  }) => limit == 1
      ? super.listJoinRequests(state: state, cursor: cursor, limit: limit)
      : _read(
          'requests',
          () => super.listJoinRequests(
            state: state,
            cursor: cursor,
            limit: limit,
          ),
        );

  @override
  Future<List<Invite>> listInvites() => _read('invites', super.listInvites);
}

/// Sixty accounts, fifty to a page.
class _PagedAccounts extends FakeRepository {
  final cursors = <String?>[];

  @override
  Future<UserPage> listUsers({String? cursor, int? limit}) async {
    cursors.add(cursor);
    final from = int.parse(cursor ?? '0');
    return UserPage(
      users: [
        for (var i = from; i < 60 && i < from + 50; i++) _account('us-$i'),
      ],
      nextCursor: from == 0 ? '50' : null,
    );
  }
}

/// Records what is asked for that the fake does not keep.
class _Asked extends FakeRepository {
  final states = <String?>[];
  var inviteReads = 0;
  ({
    String? note,
    List<String>? roles,
    Permissions? permissions,
    bool? uploadEnabled,
    int? maxUses,
    int? expiresInDays,
  })?
  inviteAsked;

  @override
  Future<JoinRequestPage> listJoinRequests({
    String? state,
    String? cursor,
    int? limit,
  }) {
    states.add(state);
    return super.listJoinRequests(state: state, cursor: cursor, limit: limit);
  }

  @override
  Future<List<Invite>> listInvites() {
    inviteReads++;
    return super.listInvites();
  }

  @override
  Future<InviteCreated> createInvite({
    String? note,
    List<String>? roles,
    LibraryAccess? libraryAccess,
    Permissions? permissions,
    bool? uploadEnabled,
    int? uploadQuotaBytes,
    int? maxUses,
    int? expiresInDays,
  }) {
    inviteAsked = (
      note: note,
      roles: roles,
      permissions: permissions,
      uploadEnabled: uploadEnabled,
      maxUses: maxUses,
      expiresInDays: expiresInDays,
    );
    return super.createInvite(
      note: note,
      roles: roles,
      libraryAccess: libraryAccess,
      permissions: permissions,
      uploadEnabled: uploadEnabled,
      uploadQuotaBytes: uploadQuotaBytes,
      maxUses: maxUses,
      expiresInDays: expiresInDays,
    );
  }
}
