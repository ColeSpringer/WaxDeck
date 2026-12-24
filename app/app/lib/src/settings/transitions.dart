import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart' show ClientSettingKeys;

import '../auth/auth_controller.dart';
import 'client_settings_providers.dart';
import 'prefs_controller.dart';

/// The silence the standard transition leaves after an item ends. One
/// length everywhere, and no setting: an app whose tracks sat closer
/// together on one device than another would sound broken on both.
const Duration kStandardPause = Duration(seconds: 1);

/// The crossfade lengths the picker offers, in seconds, and the one it
/// starts at, which is also the server's for a document that names none.
const List<double> kCrossfadeSeconds = <double>[2, 4, 6, 8, 12];
const double kDefaultCrossfadeSeconds = 6;

/// How an account's items pass into one another.
class Transitions {
  const Transitions({
    this.music = MusicTransition.standard,
    this.crossfadeSeconds = kDefaultCrossfadeSeconds,
    this.spoken = SpokenTransition.standard,
  });

  factory Transitions.of(Prefs prefs) {
    final fade = prefs.crossfadeSeconds ?? 0;
    return Transitions(
      music: prefs.musicTransition ?? MusicTransition.standard,
      crossfadeSeconds: fade > 0 ? fade : kDefaultCrossfadeSeconds,
      spoken: prefs.spokenTransition ?? SpokenTransition.standard,
    );
  }

  final MusicTransition music;

  /// How long a crossfade lasts, whether or not [music] is one.
  final double crossfadeSeconds;

  final SpokenTransition spoken;

  Duration get crossfade => Duration(
    milliseconds: (crossfadeSeconds * Duration.millisecondsPerSecond).round(),
  );

  @override
  bool operator ==(Object other) =>
      other is Transitions &&
      other.music == music &&
      other.crossfadeSeconds == crossfadeSeconds &&
      other.spoken == spoken;

  @override
  int get hashCode => Object.hash(music, crossfadeSeconds, spoken);

  @override
  String toString() =>
      'Transitions(${music.wireName}, $crossfadeSeconds s, ${spoken.wireName})';
}

/// The signed-in account's transitions: its document's where this session
/// has read one, else what this device last read of it.
///
/// Followed on the container by whatever plays, since nothing on screen
/// need be watching it and a provider nobody watches follows nothing.
final transitionsProvider = Provider<Transitions>((ref) {
  final remembered = ref.watch(_rememberedTransitionsProvider);
  final read = _read(ref.watch(prefsControllerProvider));
  return read ?? remembered;
});

/// The transitions a settled document names; null while one is on its way,
/// when what the state still holds can be the account before this one's.
Transitions? _read(AsyncValue<Prefs> prefs) =>
    prefs.hasValue && !prefs.isLoading && !prefs.hasError
    ? Transitions.of(prefs.requireValue)
    : null;

/// What this device last read of the account's transitions.
final _rememberedTransitionsProvider =
    NotifierProvider<_RememberedTransitions, Transitions>(
      _RememberedTransitions.new,
    );

class _RememberedTransitions extends Notifier<Transitions>
    with StoredSetting<Transitions> {
  String? _account;

  /// What was last kept for it. Not the state, which is the default until
  /// the store has answered with something else.
  Transitions? _kept;

  @override
  String? get settingKey => switch (_account) {
    final account? => ClientSettingKeys.transitionsOf(account),
    null => null,
  };

  @override
  Transitions get defaultValue => const Transitions();

  @override
  Transitions build() {
    _account = ref.watch(
      authControllerProvider.select((session) => session.value?.user?.id),
    );
    _kept = null;
    ref.listen(prefsControllerProvider, (_, next) => _keep(next));
    // A document already read is no change to hear of, and a notifier
    // cannot set its state from its own build.
    scheduleMicrotask(() {
      if (ref.mounted) _keep(ref.read(prefsControllerProvider));
    });
    return hydrate();
  }

  void _keep(AsyncValue<Prefs> prefs) {
    final read = _read(prefs);
    if (_account == null || read == null || read == _kept) return;
    put(_kept = read);
  }

  @override
  String encode(Transitions value) =>
      '${value.music.wireName}:${value.crossfadeSeconds}:'
      '${value.spoken.wireName}';

  @override
  Transitions? decode(String raw) {
    final [music, fade, spoken] = switch (raw.split(':')) {
      final parts when parts.length == 3 => parts,
      _ => const <String>['', '', ''],
    };
    final seconds = double.tryParse(fade);
    if (seconds == null || seconds <= 0) return null;
    return Transitions(
      music: MusicTransition.fromWire(music) ?? MusicTransition.standard,
      crossfadeSeconds: seconds,
      spoken: SpokenTransition.fromWire(spoken) ?? SpokenTransition.standard,
    );
  }
}
