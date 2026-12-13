import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart' show ClientSettingKeys;
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../health/health_controller.dart';
import '../l10n/l10n.dart';
import '../settings/client_prefs.dart';
import '../settings/settings_registry.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import 'admin_providers.dart';
import 'dashboard_screen.dart';

/// The three things a new server needs, in the order it needs them.
enum FirstRunStep {
  /// Nothing to scan yet: point at the libraries screen.
  addLibrary('add-library'),

  /// A root is declared and nothing has read it.
  scan('scan'),

  /// A scan is running or the first health sweep has not landed. The
  /// step with something to do while waiting.
  warming('warming');

  const FirstRunStep(this.id);

  /// The step's own name in an identifier, so a test names the step
  /// rather than a position.
  final String id;
}

/// How far the tour has got, as the one durable fact behind it.
///
/// Ordered, and compared by that order: progress only ever moves
/// forward, so a stale rebuild cannot walk it back a step.
enum FirstRunStage { none, addLibrary, scan, warming, done }

/// The furthest stage this device reached, remembered across launches.
class FirstRunProgress extends EnumSetting<FirstRunStage> {
  @override
  String get settingKey => ClientSettingKeys.firstRunProgress;

  @override
  FirstRunStage get defaultValue => FirstRunStage.none;

  @override
  List<FirstRunStage> get options => FirstRunStage.values;

  /// Records a stage the tour has reached. Never backwards: the wizard
  /// re-derives on every rebuild, and an answer computed before the
  /// stored value landed would otherwise undo real progress.
  void reach(FirstRunStage stage) {
    if (stage.index <= state.index) return;
    set(stage);
  }
}

final firstRunProgressProvider =
    NotifierProvider<FirstRunProgress, FirstRunStage>(FirstRunProgress.new);

/// Whether the guided first run is on, and which step it is showing.
///
/// Only entry is derived - an administrator on a server with no added
/// libraries. Steps two and three are reached by continuing, because
/// both require libraries to exist, so a gate wide enough to re-derive
/// them would put the wizard back on every healthy idle server.
///
/// So continuing is written down in [FirstRunProgress], per device: held
/// in memory it lasted one reload, after which the tour could neither
/// continue nor stay skipped.
///
/// That stored value arrives a beat after the first build, and every
/// step is derived from it and live server state together, so the answer
/// corrects itself rather than waiting. A frame of dashboard before a
/// resumed tour is the right way round; a frame of wizard on a healthy
/// server would not be.
class FirstRunWizard extends Notifier<FirstRunStep?> {
  FirstRunStep? _last;

  @override
  FirstRunStep? build() {
    if (!ref.watch(isAdminProvider)) return null;
    final reached = ref.watch(firstRunProgressProvider);
    if (reached == FirstRunStage.done) return null;

    final libraries = ref.watch(librariesProvider);
    // Nothing is decided while the answer is unknown.
    if (!libraries.hasValue) return _last;
    // The podcast library is the server's own, there from first boot.
    final roots = [
      ...?libraries.value?.where((library) => library.media != 'podcast'),
    ];

    // Never entered and nothing to guide: a server that already has a
    // library was not started here.
    if (reached == FirstRunStage.none && roots.isNotEmpty) return _last = null;
    if (roots.isEmpty) {
      return _at(FirstRunStep.addLibrary, FirstRunStage.addLibrary);
    }

    // A scan job existing at all, not one caught mid-flight: a small
    // library finishes between two reads of this list, and a step
    // needing the running state would strand exactly those. Not
    // `warmingUp` either, which is true from a server's first boot and
    // would skip the step that starts the scan.
    final jobs = ref.watch(adminJobsProvider).value ?? const <Job>[];
    final scanning = jobs.any(
      (job) => job.kind == 'scan' && job.state == 'running',
    );
    if (reached.index < FirstRunStage.warming.index &&
        !jobs.any((job) => job.kind == 'scan')) {
      // A scan cleared from Tasks leaves no job to find, so items already
      // in the catalog count as scanned too. The count is the costly
      // read, asked only when nothing cheaper answers, and undecided
      // while it is out so the step is not drawn over a library that
      // turns out to hold items.
      final counts = ref.watch(libraryCountsProvider);
      if (counts.isLoading) return _last;
      final held =
          counts.value?.any((library) => (library.itemCount ?? 0) > 0) ?? false;
      if (!held) return _at(FirstRunStep.scan, FirstRunStage.scan);
    }

    // No answer reads as still warming, since `done` is written down and
    // assuming a finish would end the tour for good. That covers a
    // failed read as well as a pending one, neither carrying a value.
    final warming = ref.watch(healthProvider).value?.warmingUp ?? true;
    if (scanning || warming) {
      return _at(FirstRunStep.warming, FirstRunStage.warming);
    }
    // Warm-up finished, which is the end of the tour and the end of the
    // wizard: there is nothing left to guide somebody through.
    _remember(FirstRunStage.done);
    return _last = null;
  }

  FirstRunStep? _at(FirstRunStep step, FirstRunStage stage) {
    _remember(stage);
    return _last = step;
  }

  /// Writes down the stage this build reached, after the build settles:
  /// a provider may not change another mid-build. Cheap to repeat, since
  /// [reach] ignores anything not further along.
  void _remember(FirstRunStage stage) {
    unawaited(
      Future<void>.microtask(() {
        if (!ref.mounted) return;
        ref.read(firstRunProgressProvider.notifier).reach(stage);
      }),
    );
  }

  /// Ends the tour on request. Same door as finishing it, and written
  /// down the same way: a skip a reload undid would not be one.
  void skip() {
    ref.read(firstRunProgressProvider.notifier).reach(FirstRunStage.done);
    state = _last = null;
  }
}

final firstRunWizardProvider = NotifierProvider<FirstRunWizard, FirstRunStep?>(
  FirstRunWizard.new,
);

/// The guided first run: one card at a time over the dashboard.
///
/// Capability zero. Every door here opens a surface that already exists
/// - the console's libraries screen, its own Scan action, the review
/// queue - because what a new administrator is missing is not a feature
/// but an order to do things in.
class FirstRunCard extends ConsumerWidget {
  const FirstRunCard({required this.step, super.key});

  final FirstRunStep step;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final number = step.index + 1;
    return Semantics(
      identifier: SemanticsIds.adminWizard,
      child: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: 560),
        child: Container(
          padding: const EdgeInsets.all(WaxSpace.s24),
          decoration: BoxDecoration(
            color: colors.surface1,
            borderRadius: WaxRadius.card,
            border: Border.all(color: colors.hairline),
          ),
          child: Semantics(
            identifier: SemanticsIds.adminWizardStep(step.id),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: <Widget>[
                Text(
                  l10n.adminWizardStepOf(number),
                  style: WaxType.overline.copyWith(color: colors.accent),
                ),
                const SizedBox(height: WaxSpace.s8),
                Text(_title(l10n, step), style: WaxType.headline),
                const SizedBox(height: WaxSpace.s8),
                Text(
                  _blurb(l10n, step),
                  style: WaxType.body.copyWith(color: colors.textSecondary),
                ),
                const SizedBox(height: WaxSpace.s20),
                Wrap(
                  spacing: WaxSpace.s12,
                  runSpacing: WaxSpace.s12,
                  children: <Widget>[
                    ..._actions(context, ref),
                    WaxButton(
                      label: l10n.adminWizardSkip,
                      kind: WaxButtonKind.text,
                      semanticsId: SemanticsIds.adminWizardSkip,
                      onPressed: () =>
                          ref.read(firstRunWizardProvider.notifier).skip(),
                    ),
                  ],
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }

  static String _title(AppLocalizations l10n, FirstRunStep step) =>
      switch (step) {
        FirstRunStep.addLibrary => l10n.adminWizardAddLibraryTitle,
        FirstRunStep.scan => l10n.adminWizardScanTitle,
        FirstRunStep.warming => l10n.adminWizardWarmingTitle,
      };

  static String _blurb(AppLocalizations l10n, FirstRunStep step) =>
      switch (step) {
        FirstRunStep.addLibrary => l10n.adminWizardAddLibraryBlurb,
        FirstRunStep.scan => l10n.adminWizardScanBlurb,
        FirstRunStep.warming => l10n.adminWizardWarmingBlurb,
      };

  List<Widget> _actions(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    return switch (step) {
      FirstRunStep.addLibrary => <Widget>[
        WaxButton(
          label: l10n.adminWizardAddLibraryAction,
          icon: WaxIcons.albums,
          semanticsId: SemanticsIds.adminAction('add-library'),
          onPressed: () => context.go(WaxRoute.libraries),
        ),
      ],
      FirstRunStep.scan => <Widget>[
        WaxButton(
          label: l10n.adminScanLibrary,
          icon: WaxIcons.refresh,
          semanticsId: SemanticsIds.adminAction('scan'),
          onPressed: () => startLibraryScan(ref),
        ),
      ],
      FirstRunStep.warming => <Widget>[
        WaxButton(
          label: l10n.adminWizardInvite,
          icon: WaxIcons.artists,
          kind: WaxButtonKind.tonal,
          semanticsId: SemanticsIds.adminAction('users'),
          onPressed: () => context.go(WaxRoute.userInvites),
        ),
        WaxButton(
          label: l10n.adminSectionReview,
          icon: WaxIcons.check,
          kind: WaxButtonKind.tonal,
          semanticsId: SemanticsIds.adminAction('review'),
          onPressed: () => context.go(WaxRoute.review),
        ),
      ],
    };
  }
}
