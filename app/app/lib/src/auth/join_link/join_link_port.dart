/// The one link a page keeps.
abstract interface class JoinLinkStore {
  /// The secret kept, or null with none.
  String? read();

  void write(String secret);

  void clear();
}
