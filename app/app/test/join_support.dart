import 'package:waxdeck/src/auth/join_link/join_link_store.dart';

/// What a page keeps of the link it was opened by, in memory.
class FakeJoinLinkStore implements JoinLinkStore {
  FakeJoinLinkStore([this.kept]);

  String? kept;

  @override
  String? read() => kept;

  @override
  void write(String secret) => kept = secret;

  @override
  void clear() => kept = null;
}
