import 'package:waxdeck_data/waxdeck_data.dart';

/// The slice of a browser's key/value storage this store uses.
///
/// Declared here rather than taken as `web.Storage` so the store is a
/// plain Dart object: the probe, the degradation, and the key semantics
/// are then exercised on the VM with a fake - a throwing one included -
/// and the only thing left unexercised is the handful of lines that hand
/// over the real `localStorage`.
abstract interface class BrowserStorage {
  String? getItem(String key);
  void setItem(String key, String value);
  void removeItem(String key);
}

/// Per-device settings in browser storage.
///
/// `localStorage` is not a guarantee. Private and incognito contexts
/// have thrown on write, a partitioned third-party context can refuse it
/// outright, and a visitor can turn it off. So the store probes once at
/// construction and guards every call after that, and a browser that
/// will not hold a value gets an in-memory one instead: a preference set
/// in a private window then lasts the session rather than taking down
/// the shell that reads it at startup. Same house rule the credential
/// store follows for the same reason.
///
/// A change storage refused, a removal as much as a write, is answered
/// from memory for the session. Anything else is what the browser holds
/// now, which another tab may have changed since: what adds to a value
/// adds to that one.
class BrowserClientSettingsStore implements ClientSettingsStore {
  /// Probes [storage] and falls back to memory if it will not hold a
  /// value. The probe is a full round trip: some contexts accept a write
  /// and then answer null, which a write-only probe would call success.
  BrowserClientSettingsStore(BrowserStorage storage)
    : _storage = _probe(storage) ? storage : null;

  static const _probeKey = 'waxdeck.storageProbe';

  final BrowserStorage? _storage;

  /// What this session last made of each key it touched, null for one it
  /// removed: the answer where storage has none to give.
  final Map<String, String?> _shadow = {};

  /// The keys whose last change storage did not take, so that what it holds
  /// is not what this session is told.
  final Set<String> _refused = {};

  /// True when the store is answering out of memory alone.
  bool get degraded => _storage == null;

  static bool _probe(BrowserStorage storage) {
    try {
      storage.setItem(_probeKey, '1');
      final read = storage.getItem(_probeKey);
      storage.removeItem(_probeKey);
      return read == '1';
    } catch (_) {
      return false;
    }
  }

  @override
  Future<String?> read(String key) async => peek(key).value;

  /// Always an answer: the browser's storage is at hand.
  @override
  ({String? value}) peek(String key) {
    final storage = _storage;
    if (storage == null || _refused.contains(key)) {
      return (value: _shadow[key]);
    }
    try {
      return (value: storage.getItem(key));
    } catch (_) {
      return (value: _shadow[key]);
    }
  }

  void _change(String key, String? value, void Function() made) {
    _shadow[key] = value;
    try {
      made();
      _refused.remove(key);
    } catch (_) {
      // Out of quota, or a context that refuses to hold anything. A removal
      // refused comes back at the next launch, a stale preference.
      _refused.add(key);
    }
  }

  @override
  Future<void> write(String key, String value) async =>
      _change(key, value, () => _storage?.setItem(key, value));

  @override
  Future<void> remove(String key) async =>
      _change(key, null, () => _storage?.removeItem(key));
}
