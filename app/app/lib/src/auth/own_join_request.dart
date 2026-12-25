import 'dart:async';
import 'dart:convert';

import 'package:flutter/foundation.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

import '../providers.dart';
import '../settings/client_settings_providers.dart';

/// A request to join this device made, or was shown by its link: the name
/// asked for and the secret its status is read by.
class OwnJoinRequest {
  const OwnJoinRequest({required this.username, required this.secret});

  final String username;
  final String secret;

  @override
  bool operator ==(Object other) =>
      other is OwnJoinRequest &&
      other.username == username &&
      other.secret == secret;

  @override
  int get hashCode => Object.hash(username, secret);
}

/// The request this device follows on the server in front of it, one a
/// server, kept across launches. It is forgotten when the server no longer
/// has it, when the person asks for another account, and when somebody
/// signs in under its name.
final ownJoinRequestProvider =
    AsyncNotifierProvider<OwnJoinRequestController, OwnJoinRequest?>(
      OwnJoinRequestController.new,
    );

class OwnJoinRequestController extends AsyncNotifier<OwnJoinRequest?> {
  /// Moves at every write, so a read out meanwhile answers with the write.
  var _written = 0;

  @override
  FutureOr<OwnJoinRequest?> build() {
    final store = ref.watch(clientSettingsStoreProvider);
    final key = _key(ref.watch(serverBaseUrlProvider));
    // Answered at once where the store can, so a page opening on a kept
    // request draws nothing else first.
    try {
      if (store.peek(key) case (:final value)) return _decode(value);
    } catch (error) {
      _failed('reading', error);
      return null;
    }
    return _read(store, key);
  }

  Future<OwnJoinRequest?> _read(ClientSettingsStore store, String key) async {
    final written = _written;
    String? stored;
    try {
      stored = await store.read(key);
    } catch (error) {
      _failed('reading', error);
    }
    return written == _written ? _decode(stored) : state.value;
  }

  /// A store promises never to throw, and these reads and writes are made
  /// on the way into a session, so the promise is held to here.
  static void _failed(String verb, Object error) =>
      debugPrint('join request: $verb failed: $error');

  /// Keeps [request] for [server], the one it was made to.
  Future<void> keep(String server, OwnJoinRequest request) async {
    if (server == ref.read(serverBaseUrlProvider)) {
      _written++;
      state = AsyncData(request);
    }
    try {
      await ref
          .read(clientSettingsStoreProvider)
          .write(
            _key(server),
            jsonEncode(<String, String>{
              'username': request.username,
              'secret': request.secret,
            }),
          );
    } catch (error) {
      _failed('writing', error);
    }
  }

  /// Forgets this server's request: any one, or only that [secret]'s.
  Future<void> forget({String? secret}) async {
    final server = ref.read(serverBaseUrlProvider);
    final store = ref.read(clientSettingsStoreProvider);
    final held = await future;
    if (!ref.mounted || held == null) return;
    if (secret != null && held.secret != secret) return;
    _written++;
    state = const AsyncData(null);
    try {
      await store.remove(_key(server));
    } catch (error) {
      _failed('clearing', error);
    }
  }

  /// [username] signed in: a request under that name is answered. A name is
  /// one whatever its case.
  Future<void> signedIn(String username) async {
    final held = await future;
    if (!ref.mounted || held == null) return;
    if (held.username.toLowerCase() != username.toLowerCase()) return;
    await forget(secret: held.secret);
  }

  static String _key(String server) => ClientSettingKeys.joinRequestOf(server);

  static OwnJoinRequest? _decode(String? stored) {
    if (stored == null) return null;
    try {
      if (jsonDecode(stored) case {
        'username': final String username,
        'secret': final String secret,
      }) {
        return OwnJoinRequest(username: username, secret: secret);
      }
    } on FormatException {
      // Not one this build wrote.
    }
    return null;
  }
}
