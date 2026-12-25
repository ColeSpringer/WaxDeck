import 'join_link_port.dart';

/// A native build is opened by no page, so it keeps nothing.
class _NoJoinLink implements JoinLinkStore {
  const _NoJoinLink();

  @override
  String? read() => null;

  @override
  void write(String secret) {}

  @override
  void clear() {}
}

JoinLinkStore createJoinLinkStore() => const _NoJoinLink();
