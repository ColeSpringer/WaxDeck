import 'package:flutter_riverpod/flutter_riverpod.dart';
// Override lives here rather than in the root library.
import 'package:flutter_riverpod/misc.dart' show Override;
import 'package:waxdeck/src/settings/transitions.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

/// Music that runs on from track to track, for a test about the crossing
/// rather than the pause every account starts with.
const kGaplessMusic = Transitions(music: MusicTransition.gapless);

/// Playback under [transitions] rather than what the account's preferences
/// say, until [ChooseTransitions.choose] changes them.
Override transitionsAs(Transitions transitions) => transitionsProvider
    .overrideWith((ref) => ref.watch(_chosen) ?? transitions);

final _chosen = NotifierProvider<_Chosen, Transitions?>(_Chosen.new);

class _Chosen extends Notifier<Transitions?> {
  @override
  Transitions? build() => null;

  void set(Transitions transitions) => state = transitions;
}

extension ChooseTransitions on ProviderContainer {
  /// Another choice, made while something plays under [transitionsAs].
  void choose(Transitions transitions) =>
      read(_chosen.notifier).set(transitions);
}
