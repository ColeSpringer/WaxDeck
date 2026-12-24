import 'dart:async';

import 'package:flutter_riverpod/misc.dart' show Override;
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/admin/admin_providers.dart';
import 'package:waxdeck/src/admin/users_screen.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'wax_finders.dart';

/// The editor is a console location, and the console refuses an account
/// without the role, so the fake has to hold an administrator's session
/// for a row to open into anything.
Future<void> _mount(
  WidgetTester tester,
  FakeRepository repo, {
  List<Override> overrides = const [],
}) {
  repo.sessionState = const SessionState(
    authenticated: true,
    user: WaxDeckUser(id: 'us-0', username: 'admin', roles: ['admin']),
  );
  return mountApp(
    tester,
    const UsersScreen(),
    container: appContainer(repo: repo, extra: overrides),
  );
}

UserAccount _account(
  String id, {
  String username = 'barliman',
  List<String> roles = const ['user'],
  bool disabled = false,
  bool pending = false,
  Permissions permissions = const Permissions(),
}) => UserAccount(
  id: id,
  username: username,
  roles: roles,
  createdAt: DateTime.utc(2026, 7, 1),
  libraryAccess: const LibraryAccess(mode: 'all'),
  disabled: disabled,
  pending: pending,
  permissions: permissions,
);

void main() {
  testWidgets('lists accounts with role chips and state badges', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.usersById['us-1'] = _account(
      'us-1',
      username: 'gandalf',
      roles: const ['admin'],
    );
    repo.usersById['us-2'] = _account(
      'us-2',
      username: 'lotho',
      disabled: true,
    );
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    final adminRow = find.bySemanticsIdentifier(SemanticsIds.userRow('us-1'));
    expect(adminRow, findsOneWidget);
    expect(
      find.descendant(of: adminRow, matching: find.text('admin')),
      findsOneWidget,
    );
    // The state is a column of its own now rather than a chip beside
    // the name: a table row says active, pending, or disabled once.
    final disabledRow = find.bySemanticsIdentifier(
      SemanticsIds.userRow('us-2'),
    );
    expect(
      find.descendant(of: disabledRow, matching: find.text('Disabled')),
      findsOneWidget,
    );
  });

  testWidgets('approving a request rides the editor choices along', (
    tester,
  ) async {
    // Tall viewport: the editor's save button must be built, not lazy.
    tester.view.physicalSize = const Size(1200, 4000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository();
    repo.usersById['us-9'] = _account(
      'us-9',
      username: 'pippin',
      pending: true,
    );
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await tester.tap(find.text('Requests'));
    await tester.pumpAndSettle();
    expect(find.byKey(const ValueKey('request-row-us-9')), findsOneWidget);
    expect(
      waxControl<WaxButton>(SemanticsIds.requestApprove('us-9')),
      findsOneWidget,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.requestApprove('us-9')),
    );
    await tester.pumpAndSettle();

    // Grant the admin role and uploads in the prefilled editor.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.userAdminRole));
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.userUploadEnabled),
    );
    await tester.pumpAndSettle();
    await tester.ensureVisible(
      find.bySemanticsIdentifier(SemanticsIds.userSave),
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.userSave));
    await tester.pumpAndSettle();

    final call = repo.approveSignupCalls.single;
    expect(call.userId, 'us-9');
    expect(call.roles, ['admin']);
    expect(call.uploadEnabled, isTrue);
    expect(repo.usersById['us-9']!.pending, isFalse);
    // Back on the requests tab, the request is gone.
    expect(find.byKey(const ValueKey('request-row-us-9')), findsNothing);
  });

  testWidgets('rejecting a request removes it after the confirm', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.usersById['us-9'] = _account(
      'us-9',
      username: 'wormtongue',
      pending: true,
    );
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await tester.tap(find.text('Requests'));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.requestReject('us-9')),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('request-reject-confirm')));
    await tester.pumpAndSettle();

    expect(repo.rejectSignupCalls, ['us-9']);
    expect(find.byKey(const ValueKey('request-row-us-9')), findsNothing);
  });

  testWidgets('creating an invite shows the one-time token', (tester) async {
    final repo = FakeRepository();
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await tester.tap(find.text('Invites'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.inviteCreate));
    await tester.pumpAndSettle();
    await tester.enterText(find.byKey(const Key('invite-note')), 'For Samwise');
    await tester.tap(find.byKey(const Key('invite-create-confirm')));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key(SemanticsIds.inviteToken)), findsOneWidget);
    expect(find.text('invite-token-0'), findsOneWidget);
    expect(repo.invitesById.values.single.note, 'For Samwise');
  });

  testWidgets('an invite created once its tab was left still shows its '
      'token', (tester) async {
    final gate = Completer<void>();
    final repo = FakeRepository()
      ..createInviteGate = gate
      ..sessionState = const SessionState(
        authenticated: true,
        user: WaxDeckUser(id: 'us-0', username: 'admin', roles: ['admin']),
      );
    await mountApp(
      tester,
      const UsersScreen(),
      container: appContainer(repo: repo),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('Invites'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.inviteCreate));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('invite-create-confirm')));
    await tester.pumpAndSettle();

    // Each tab is a location of its own: going to another leaves it.
    GoRouter.of(tester.element(find.byType(UsersScreen))).go(WaxRoute.users);
    await tester.pumpAndSettle();
    expect(find.bySemanticsIdentifier(SemanticsIds.inviteCreate), findsNothing);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(find.text('invite-token-0'), findsOneWidget);
  });

  testWidgets('revoking an invite flags the row', (tester) async {
    final repo = FakeRepository();
    repo.invitesById['iv-1'] = Invite(
      id: 'iv-1',
      note: 'Old invite',
      roles: const ['user'],
      maxUses: 5,
      usedCount: 2,
      createdAt: DateTime.utc(2026, 7, 1),
    );
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await tester.tap(find.text('Invites'));
    await tester.pumpAndSettle();
    final row = find.byKey(const ValueKey('invite-row-iv-1'));
    expect(
      find.descendant(of: row, matching: find.text('user, uses 2/5')),
      findsOneWidget,
    );

    await tester.tap(find.byKey(const Key('invite-revoke-iv-1')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('invite-revoke-confirm')));
    await tester.pumpAndSettle();

    expect(repo.revokeInviteCalls, ['iv-1']);
    // The state leads the row's own line rather than riding a coloured
    // chip, and at full reading contrast: this is the word an
    // administrator scans the list for.
    expect(
      find.descendant(of: row, matching: find.text('revoked, user, uses 2/5')),
      findsOneWidget,
    );
  });
  // Kids mode is admin-configured in v1 by decision: there is no
  // kid-facing UI, so the preset is the whole of it. One press, and
  // everything it set stays editable.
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

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.userChildPreset));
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

  testWidgets('the explicit switch says it hides podcasts only', (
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

    // The flag is the feeds'; music carries none, so off hides no music.
    expect(
      infoTipHolding('Podcasts only. Music needs a content deny rule.'),
      findsOneWidget,
    );
  });

  testWidgets('the requests and invites tabs wait as the list they become', (
    tester,
  ) async {
    final never = Completer<List<Object>>();
    addTearDown(() => never.complete(const []));
    await _mount(
      tester,
      FakeRepository(),
      overrides: [
        signupRequestsProvider.overrideWith(
          (ref) => never.future.then((_) => <UserAccount>[]),
        ),
        invitesProvider.overrideWith(
          (ref) => never.future.then((_) => <Invite>[]),
        ),
      ],
    );
    await tester.pump(const Duration(milliseconds: 500));

    await tester.tap(find.text('Requests'));
    await tester.pump(const Duration(milliseconds: 500));
    await tester.pump(const Duration(milliseconds: 500));
    expect(find.byType(SkeletonShapes), findsWidgets);
    expect(find.byType(WaxSpinner), findsNothing);

    await tester.tap(find.text('Invites'));
    await tester.pump(const Duration(milliseconds: 500));
    await tester.pump(const Duration(milliseconds: 500));
    expect(find.byType(SkeletonShapes), findsWidgets);
    expect(find.byType(WaxSpinner), findsNothing);
  });

  testWidgets('a tab wait fits a short window without overflowing', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(800, 420);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final never = Completer<void>();
    addTearDown(() => never.complete());
    await _mount(
      tester,
      FakeRepository(),
      overrides: [
        signupRequestsProvider.overrideWith(
          (ref) => never.future.then((_) => <UserAccount>[]),
        ),
      ],
    );
    await tester.pump(const Duration(milliseconds: 500));
    await tester.tap(find.text('Requests'));
    await tester.pump(const Duration(milliseconds: 500));
    await tester.pump(const Duration(milliseconds: 500));

    expect(find.byType(SkeletonShapes), findsWidgets);
    expect(tester.takeException(), isNull);
  });

  // With the app's own retry left on: while an attempt runs a failing
  // read is AsyncLoading carrying the last error, and a face that only
  // matched AsyncError drew the skeleton for as long as the server took.
  for (final (tab, title) in const <(String?, String)>[
    (null, 'Could not load the accounts'),
    ('Requests', 'Could not load the signup requests'),
    ('Invites', 'Could not load the invites'),
  ]) {
    testWidgets('a failed load on ${tab ?? 'Users'} says so at once, '
        'while it retries', (tester) async {
      await _mount(tester, _DownRepository());
      await tester.pump();
      if (tab != null) {
        await tester.tap(find.text(tab));
        await tester.pump();
        await tester.pump(const Duration(milliseconds: 500));
      }
      // Past the first retry's delay: the read is loading again.
      await tester.pump(const Duration(seconds: 1));
      await tester.pump();

      expect(find.byType(ErrorState), findsOneWidget);
      expect(find.text(title), findsOneWidget);
      expect(find.text('down'), findsNothing, reason: 'explained, not raw');
      expect(find.widgetWithText(WaxButton, 'Try again'), findsOneWidget);
      // Unmounted inside the test, so no retry timer outlives it.
      await tester.pumpWidget(const SizedBox());
    });
  }

  testWidgets('a short tab fits its error face', (tester) async {
    tester.view.physicalSize = const Size(900, 220);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await _mount(tester, _DownRepository());
    // Past the first retry's delay: the read asks again behind the face,
    // whose Try again spins meanwhile.
    await tester.pump();
    await tester.pump(const Duration(seconds: 1));
    await tester.pump();

    expect(tester.takeException(), isNull);
    expect(find.byType(ErrorState), findsOneWidget);
    // Unmounted inside the test, so no retry timer outlives it.
    await tester.pumpWidget(const SizedBox());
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
}

/// A server that refuses every account read: each read fails at once the
/// first time and waits on every retry, as on a server that has gone away.
class _DownRepository extends FakeRepository {
  final _reads = <String>{};

  Future<Never> _down(String read) async {
    if (!_reads.add(read)) await Completer<void>().future;
    throw const WaxDeckApiException(
      code: 'internal',
      message: 'down',
      statusCode: 500,
    );
  }

  @override
  Future<UserPage> listUsers({String? cursor, int? limit}) => _down('users');

  @override
  Future<UserPage> listSignupRequests({String? cursor, int? limit}) =>
      _down('requests');

  @override
  Future<List<Invite>> listInvites() => _down('invites');
}
