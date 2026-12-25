import 'dart:async';

import 'package:waxdeck_api/waxdeck_api.dart';

import 'state.dart';

/// In-memory [UsersApi] for `FakeRepository`.
mixin FakeUsers on FakeRepositoryState implements UsersApi {
  @override
  Future<List<AppPassword>> listAppPasswords() async => List.of(appPasswords);

  /// App passwords created through the fake, served by the listing.
  final List<AppPassword> appPasswords = [];

  /// Holds [createAppPassword] until completed.
  Completer<void>? createAppPasswordGate;

  @override
  Future<AppPasswordCreated> createAppPassword(String label) async {
    await createAppPasswordGate?.future;
    final created = AppPasswordCreated(
      id: 'ap-FAKE${appPasswords.length}',
      label: label,
      createdAt: DateTime.now().toUtc(),
      secret: 'FAKESECRETFAKESECRETFAKESE',
    );
    appPasswords.add(created);
    return created;
  }

  @override
  Future<void> revokeAppPassword(String id) async {
    appPasswords.removeWhere((ap) => ap.id == id);
  }

  @override
  Future<Prefs> getPrefs() async {
    final gate = prefsReadGate;
    if (gate != null) await gate.future;
    final error = prefsReadError;
    if (error != null) throw error;
    return prefs;
  }

  /// Thrown by [getPrefs] when set: an account preference that cannot be read.
  WaxDeckApiException? prefsReadError;

  /// Holds [getPrefs] until completed (never, for a server that takes the
  /// socket and does not answer).
  Completer<void>? prefsReadGate;

  /// Thrown by [putPrefs] when set, to exercise validation feedback
  /// (a rejected timezone, for instance).
  WaxDeckApiException? putPrefsError;

  /// Every document written, in order. Its emptiness is the assertion a
  /// per-device setting wants: nothing about it reached the account.
  final List<Prefs> putPrefsCalls = [];

  /// Holds [putPrefs] until completed.
  Completer<void>? putPrefsGate;

  @override
  Future<Prefs> putPrefs(Prefs next) async {
    await putPrefsGate?.future;
    final error = putPrefsError;
    if (error != null) throw error;
    putPrefsCalls.add(next);
    return prefs = next;
  }

  @override
  Future<UserPage> listUsers({String? cursor, int? limit}) async {
    final error = listError;
    if (error != null) throw error;
    return UserPage(users: usersById.values.toList());
  }

  /// What each [createUser] asked for, in order.
  final List<
    ({
      String username,
      String password,
      String? displayName,
      List<String>? roles,
      LibraryAccess? libraryAccess,
      Permissions? permissions,
      bool? uploadEnabled,
      int? uploadQuotaBytes,
    })
  >
  createUserCalls = [];

  /// Thrown by [createUser] when set, and what holds it until completed.
  WaxDeckApiException? createUserError;
  Completer<void>? createUserGate;

  @override
  Future<UserAccount> createUser({
    required String username,
    required String password,
    String? displayName,
    List<String>? roles,
    LibraryAccess? libraryAccess,
    bool? uploadEnabled,
    int? uploadQuotaBytes,
    Permissions? permissions,
  }) async {
    createUserCalls.add((
      username: username,
      password: password,
      displayName: displayName,
      roles: roles,
      libraryAccess: libraryAccess,
      permissions: permissions,
      uploadEnabled: uploadEnabled,
      uploadQuotaBytes: uploadQuotaBytes,
    ));
    await createUserGate?.future;
    final error = createUserError;
    if (error != null) throw error;
    return _account(
      username: username,
      displayName: displayName,
      roles: roles,
      libraryAccess: libraryAccess,
      uploadEnabled: uploadEnabled,
      uploadQuotaBytes: uploadQuotaBytes,
      permissions: permissions,
    );
  }

  UserAccount _account({
    required String username,
    String? displayName,
    List<String>? roles,
    LibraryAccess? libraryAccess,
    bool? uploadEnabled,
    int? uploadQuotaBytes,
    Permissions? permissions,
  }) {
    final account = UserAccount(
      id: 'us-FAKE${userSeq++}',
      username: username,
      displayName: displayName,
      roles: roles ?? const ['user'],
      createdAt: DateTime.utc(2026, 7, 1),
      libraryAccess: libraryAccess ?? const LibraryAccess(mode: 'all'),
      uploadEnabled: uploadEnabled ?? false,
      uploadQuotaBytes: uploadQuotaBytes,
      permissions: permissions ?? const Permissions(),
    );
    usersById[account.id] = account;
    return account;
  }

  /// Holds [updateUser] until completed.
  Completer<void>? updateUserGate;

  @override
  Future<UserAccount> updateUser(
    String userId, {
    String? displayName,
    List<String>? roles,
    bool? disabled,
    LibraryAccess? libraryAccess,
    bool? uploadEnabled,
    int? uploadQuotaBytes,
    Permissions? permissions,
  }) async {
    await updateUserGate?.future;
    final current = usersById[userId];
    if (current == null) {
      throw const WaxDeckApiException(
        code: 'not-found',
        message: 'no such user',
        statusCode: 404,
      );
    }
    final updated = UserAccount(
      id: current.id,
      username: current.username,
      displayName: displayName ?? current.displayName,
      roles: roles ?? current.roles,
      createdAt: current.createdAt,
      identities: current.identities,
      libraryAccess: libraryAccess ?? current.libraryAccess,
      uploadEnabled: uploadEnabled ?? current.uploadEnabled,
      uploadQuotaBytes: uploadQuotaBytes ?? current.uploadQuotaBytes,
      disabled: disabled ?? current.disabled,
      hasPassword: current.hasPassword,
      permissions: permissions ?? current.permissions,
    );
    usersById[userId] = updated;
    return updated;
  }

  /// Holds every account read until completed, when set.
  Completer<void>? getUserGate;

  @override
  Future<UserAccount> getUser(String userId) async {
    await getUserGate?.future;
    final account = usersById[userId];
    if (account == null) {
      throw const WaxDeckApiException(
        code: 'not-found',
        message: 'no such user',
        statusCode: 404,
      );
    }
    return account;
  }

  /// Ids removed by [deleteUser], in order.
  final List<String> deletedUserIds = [];

  /// What each [deleteUser] asked to become of the playlists, in order.
  final List<String> deletedUserPlaylists = [];

  /// Holds a [deleteUser] until completed: a delete in flight.
  Completer<void>? deleteUserGate;

  @override
  Future<void> deleteUser(
    String userId, {
    String playlists = 'transfer',
  }) async {
    await deleteUserGate?.future;
    deletedUserIds.add(userId);
    deletedUserPlaylists.add(playlists);
    usersById.remove(userId);
  }

  /// Administrator password resets, in order.
  final List<({String userId, String newPassword})> setUserPasswordCalls = [];

  /// Holds [setUserPassword] until completed.
  Completer<void>? setUserPasswordGate;

  /// Thrown by [setUserPassword] when set.
  WaxDeckApiException? setUserPasswordError;

  @override
  Future<void> setUserPassword(
    String userId,
    String newPassword, {
    String? currentPassword,
  }) async {
    await setUserPasswordGate?.future;
    if (setUserPasswordError case final error?) throw error;
    // The server's own order, which is what makes the two refusals
    // reachable together: the new password's policy is checked before
    // the current one is verified, so a correct current password and a
    // short new one answers `invalid-request` and not `forbidden`.
    if (newPassword.length < 8) {
      throw const WaxDeckApiException(
        code: 'invalid-request',
        message: 'password must be at least 8 characters',
      );
    }
    // The self-service form always sends one and the administrator reset
    // never does, so a wrong value here is the refusal the form's error
    // line exists for.
    if (currentPassword != null && currentPassword != 'password123') {
      throw const WaxDeckApiException(
        code: 'forbidden',
        message: 'wrong current password',
      );
    }
    setUserPasswordCalls.add((userId: userId, newPassword: newPassword));
  }

  /// Ids whose sessions were revoked wholesale, in order.
  final List<String> revokeUserSessionsCalls = [];

  @override
  Future<void> revokeUserSessions(String userId) async {
    revokeUserSessionsCalls.add(userId);
  }

  @override
  Future<JoinRequestPage> listJoinRequests({
    String? state,
    String? cursor,
    int? limit,
  }) async {
    final error = listError;
    if (error != null) throw error;
    final asked = JoinRequestState.values.byName(state ?? 'waiting');
    Iterable<JoinRequest> of(JoinRequestState state) =>
        joinRequestsById.values.where((r) => r.state == state);
    return JoinRequestPage(
      requests: of(asked).toList(),
      waiting: of(JoinRequestState.waiting).length,
    );
  }

  /// What each [approveJoinRequest] asked for, in order.
  final List<
    ({
      String requestId,
      List<String>? roles,
      LibraryAccess? libraryAccess,
      Permissions? permissions,
      bool? uploadEnabled,
      int? uploadQuotaBytes,
    })
  >
  approveJoinCalls = [];

  /// Holds [approveJoinRequest] and [declineJoinRequest] until completed.
  Completer<void>? decideJoinGate;

  /// Thrown by [approveJoinRequest] and [declineJoinRequest] when set.
  WaxDeckApiException? decideJoinError;

  @override
  Future<UserAccount> approveJoinRequest(
    String requestId, {
    List<String>? roles,
    LibraryAccess? libraryAccess,
    Permissions? permissions,
    bool? uploadEnabled,
    int? uploadQuotaBytes,
  }) async {
    approveJoinCalls.add((
      requestId: requestId,
      roles: roles,
      libraryAccess: libraryAccess,
      permissions: permissions,
      uploadEnabled: uploadEnabled,
      uploadQuotaBytes: uploadQuotaBytes,
    ));
    final request = await _undecided(requestId);
    decideJoinRequest(request, JoinRequestState.approved);
    final gone = usersById.values.any((u) => u.username == request.username);
    return _account(
      // They never type it, so the server finds them another.
      username: gone && request.provider != null
          ? '${request.username}2'
          : request.username,
      displayName: request.displayName,
      roles: roles,
      libraryAccess: libraryAccess,
      uploadEnabled: uploadEnabled,
      uploadQuotaBytes: uploadQuotaBytes,
      permissions: permissions,
    );
  }

  /// What each [declineJoinRequest] said, in order.
  final List<({String requestId, String? reason})> declineJoinCalls = [];

  @override
  Future<void> declineJoinRequest(String requestId, {String? reason}) async {
    declineJoinCalls.add((requestId: requestId, reason: reason));
    final request = await _undecided(requestId);
    decideJoinRequest(request, JoinRequestState.declined, reason: reason);
  }

  Future<JoinRequest> _undecided(String requestId) async {
    await decideJoinGate?.future;
    final error = decideJoinError;
    if (error != null) throw error;
    final request = joinRequestsById[requestId];
    if (request == null || request.state == JoinRequestState.approved) {
      throw const WaxDeckApiException(
        code: 'conflict',
        message: 'somebody decided this request already',
        params: {'reason': 'request-decided'},
        statusCode: 409,
      );
    }
    return request;
  }

  int _tokenSeq = 0;

  @override
  Future<List<Invite>> listInvites() async {
    final error = listError;
    if (error != null) throw error;
    return invitesById.values.toList();
  }

  /// Holds [createInvite] until completed, and thrown by it when set.
  Completer<void>? createInviteGate;
  WaxDeckApiException? createInviteError;

  /// What each [createInvite] asked for its life, in order.
  final List<({int? maxUses, int? expiresInDays})> createInviteLives = [];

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
  }) async {
    await createInviteGate?.future;
    final error = createInviteError;
    if (error != null) throw error;
    createInviteLives.add((maxUses: maxUses, expiresInDays: expiresInDays));
    return _linked(
      Invite(
        id: 'iv-FAKE${invitesById.length}',
        note: note,
        roles: roles ?? const ['user'],
        libraryAccess: libraryAccess,
        permissions: permissions,
        uploadEnabled: uploadEnabled ?? false,
        uploadQuotaBytes: uploadQuotaBytes,
        maxUses: maxUses ?? 1,
        createdAt: DateTime.utc(2026, 7, 15),
        createdBy: 'admin',
        expiresAt: _expiry(expiresInDays ?? 7),
      ),
    );
  }

  static DateTime? _expiry(int days) =>
      days == 0 ? null : DateTime.now().toUtc().add(Duration(days: days));

  /// Stores [invite] under a new link, the only one it has then.
  InviteCreated _linked(Invite invite) {
    final token = 'wxi_fake-${_tokenSeq++}';
    invitesByToken
      ..removeWhere((_, id) => id == invite.id)
      ..[token] = invite.id;
    invitesById[invite.id] = invite;
    return InviteCreated(
      id: invite.id,
      note: invite.note,
      state: invite.state,
      roles: invite.roles,
      libraryAccess: invite.libraryAccess,
      permissions: invite.permissions,
      uploadEnabled: invite.uploadEnabled,
      uploadQuotaBytes: invite.uploadQuotaBytes,
      maxUses: invite.maxUses,
      usedCount: invite.usedCount,
      joined: invite.joined,
      expiresAt: invite.expiresAt,
      createdAt: invite.createdAt,
      createdBy: invite.createdBy,
      token: token,
      url: '/join#$token',
    );
  }

  /// Thrown by every change to an invite that exists when set, and held
  /// until [inviteGate] completes.
  WaxDeckApiException? inviteError;
  Completer<void>? inviteGate;

  Future<Invite> _invite(String inviteId) async {
    await inviteGate?.future;
    final error = inviteError;
    if (error != null) throw error;
    return invitesById[inviteId] ??
        (throw const WaxDeckApiException(
          code: 'not-found',
          message: 'no such invite',
          statusCode: 404,
        ));
  }

  /// What each [updateInvite] asked for, in order.
  final List<({String inviteId, int? maxUses, int? expiresInDays})>
  updateInviteCalls = [];

  @override
  Future<Invite> updateInvite(
    String inviteId, {
    int? maxUses,
    int? expiresInDays,
  }) async {
    updateInviteCalls.add((
      inviteId: inviteId,
      maxUses: maxUses,
      expiresInDays: expiresInDays,
    ));
    final invite = await _invite(inviteId);
    return changeInvite(
      invite,
      state: InviteState.live,
      maxUses: maxUses,
      expiresAt: expiresInDays == null ? null : _expiry(expiresInDays),
      forGood: expiresInDays == 0,
    );
  }

  /// Ids given a new link, in order.
  final List<String> reissueInviteCalls = [];

  @override
  Future<InviteCreated> reissueInvite(String inviteId) async {
    reissueInviteCalls.add(inviteId);
    final invite = await _invite(inviteId);
    return _linked(
      changeInvite(invite, state: InviteState.live, expiresAt: _expiry(7)),
    );
  }

  /// Ids revoked, in order.
  final List<String> revokeInviteCalls = [];

  @override
  Future<void> revokeInvite(String inviteId) async {
    revokeInviteCalls.add(inviteId);
    changeInvite(await _invite(inviteId), state: InviteState.revoked);
  }

  /// Ids deleted, in order.
  final List<String> deleteInviteCalls = [];

  @override
  Future<void> deleteInvite(String inviteId) async {
    deleteInviteCalls.add(inviteId);
    await _invite(inviteId);
    invitesById.remove(inviteId);
  }
}
