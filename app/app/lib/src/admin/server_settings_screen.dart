import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../auth/login_screen.dart' show oidcProvidersProvider;
import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/in_flight.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'admin_console.dart';
import 'admin_providers.dart';
import 'number_box.dart';

/// What this instance does: who may ask to join, whether it accepts writes,
/// what it analyzes, what it transcodes, how fast it transfers, and how long
/// it keeps things.
///
/// The listener's settings screen keeps a Server section, but it is a
/// door rather than a control panel now: these are decisions about the
/// server, they belong beside the other server decisions, and mixing
/// them into a list of personal preferences made "read-only mode" a
/// sibling of "reduce motion".
class ServerSettingsScreen extends ConsumerWidget {
  const ServerSettingsScreen({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final sizeClass = WaxSizeClass.of(context);
    final settings = ref.watch(adminSettingsProvider);
    final l10n = context.l10n;
    return WaxScaffold(
      title: l10n.adminServerTitle,
      largeTitle: false,
      semanticsId: SemanticsIds.adminSettingsSection,
      onBack: adminBack(context),
      backSemanticsId: SemanticsIds.navBack,
      body: Padding(
        padding: sizeClass.gutter.add(
          const EdgeInsets.only(bottom: WaxSpace.s32),
        ),
        child: ReadingColumn(
          // The same cap the listener-facing settings take, for the same
          // reason: these are `WaxSettingRow`s, and past the reading
          // width the help sentence and the switch it belongs to drift
          // so far apart that the pair stops reading as one row.
          child: switch (settings) {
            AsyncValue(hasError: true) => AsyncFailureCard.from(
              settings,
              title: l10n.adminServerLoadError,
              onRetry: () => ref.invalidate(adminSettingsProvider),
            ),
            AsyncData(:final value) => Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: <Widget>[
                _Switches(settings: value),
                SizedBox(height: WaxLayout.of(context).sectionGap),
                const _TranscodingGroup(),
                SizedBox(height: WaxLayout.of(context).sectionGap),
                const _TransfersGroup(),
                SizedBox(height: WaxLayout.of(context).sectionGap),
                _RetentionGroup(settings: value),
              ],
            ),
            _ => const SkeletonShapes(shape: SkeletonShape.list),
          },
        ),
      ),
    );
  }
}

class _Switches extends ConsumerWidget {
  const _Switches({required this.settings});

  final AdminSettings settings;

  Future<void> _save(
    BuildContext context,
    WidgetRef ref,
    String setting,
    String name,
    AdminSettingsChange change,
  ) async {
    // Taken before the write: a refusal has to be sayable even when the
    // section has been left, and `ref` past its widget throws.
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    try {
      await ref.read(adminSettingsProvider.notifier).edit(change);
      asked.settled(ShellChannel.serverSettings, setting);
    } on WaxDeckApiException catch (error) {
      asked.failed(
        explainError(l10n, error),
        about: NotificationKind.administration,
        location: asked.location,
        channel: ShellChannel.serverSettings,
        subject: setting,
        name: name,
      );
    }
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final sectionGap = WaxLayout.of(context).sectionGap;
    final l10n = context.l10n;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: l10n.adminServerAccessGroup),
        WaxSettingRow(
          title: l10n.adminServerJoinTitle,
          help: l10n.adminServerJoinHelp,
          control: WaxSwitch(
            label: l10n.adminServerJoinTitle,
            value: settings.joinRequestsEnabled,
            semanticsId: SemanticsIds.settingJoinRequests,
            onChanged: (value) => _save(
              context,
              ref,
              'join-requests',
              l10n.adminServerJoinTitle,
              AdminSettingsChange(joinRequestsEnabled: value),
            ),
          ),
        ),
        if (settings.joinRequestsEnabled)
          _JoinLimitField(
            stored: settings.joinRequestLimit,
            onSave: (limit) => _save(
              context,
              ref,
              'join-limit',
              l10n.adminServerJoinLimitLabel,
              AdminSettingsChange(joinRequestLimit: limit),
            ),
          ),
        // Nothing to decide where nobody can come by a provider.
        if (ref.watch(oidcProvidersProvider).value?.isNotEmpty ?? false)
          WaxSettingRow(
            title: l10n.adminServerSsoApprovalTitle,
            help: l10n.adminServerSsoApprovalHelp,
            control: WaxSwitch(
              label: l10n.adminServerSsoApprovalTitle,
              value: settings.ssoApproval,
              semanticsId: SemanticsIds.settingSsoApproval,
              onChanged: (value) => _save(
                context,
                ref,
                'sso-approval',
                l10n.adminServerSsoApprovalTitle,
                AdminSettingsChange(ssoApproval: value),
              ),
            ),
          ),
        WaxSettingRow(
          title: l10n.adminServerReadOnlyTitle,
          help: l10n.adminServerReadOnlyHelp,
          control: WaxSwitch(
            label: l10n.adminServerReadOnlyTitle,
            value: settings.readOnly,
            semanticsId: SemanticsIds.settingReadOnly,
            onChanged: (value) => _save(
              context,
              ref,
              'read-only',
              l10n.adminServerReadOnlyTitle,
              AdminSettingsChange(readOnly: value),
            ),
          ),
        ),
        SizedBox(height: sectionGap),
        SectionHeader(title: l10n.adminServerAnalysisGroup),
        WaxSettingRow(
          title: l10n.adminServerSonicTitle,
          control: WaxSwitch(
            label: l10n.adminServerSonicTitle,
            value: settings.sonicAnalysis,
            semanticsId: SemanticsIds.settingSonicAnalysis,
            onChanged: (value) => _save(
              context,
              ref,
              'sonic-analysis',
              l10n.adminServerSonicTitle,
              AdminSettingsChange(sonicAnalysis: value),
            ),
          ),
        ),
        SizedBox(height: sectionGap),
        SectionHeader(title: l10n.adminServerRadioGroup),
        WaxSettingRow(
          title: l10n.adminServerRadioArtTitle,
          help: l10n.adminServerRadioArtHelp,
          control: WaxSwitch(
            label: l10n.adminServerRadioArtTitle,
            value: settings.radioExternalArt,
            semanticsId: SemanticsIds.settingRadioExternalArt,
            onChanged: (value) => _save(
              context,
              ref,
              'radio-art',
              l10n.adminServerRadioArtTitle,
              AdminSettingsChange(radioExternalArt: value),
            ),
          ),
        ),
      ],
    );
  }
}

/// How many requests to join may wait at once, saved on its own button once
/// it is another number than the one stored.
class _JoinLimitField extends StatefulWidget {
  const _JoinLimitField({required this.stored, required this.onSave});

  final int stored;
  final Future<void> Function(int limit) onSave;

  @override
  State<_JoinLimitField> createState() => _JoinLimitFieldState();
}

class _JoinLimitFieldState extends State<_JoinLimitField>
    with InFlight<_JoinLimitField, bool> {
  final TextEditingController _limit = TextEditingController();
  var _refused = false;

  @override
  void initState() {
    super.initState();
    _limit.text = '${widget.stored}';
  }

  @override
  void didUpdateWidget(_JoinLimitField old) {
    super.didUpdateWidget(old);
    _movedTo(_limit, old.stored, widget.stored);
  }

  @override
  void dispose() {
    _limit.dispose();
    super.dispose();
  }

  Future<void> _save() async {
    final limit = int.tryParse(_limit.text.trim());
    setState(() => _refused = limit == null);
    if (limit != null) await runAs(true, () => widget.onSave(limit));
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return Padding(
      padding: const EdgeInsets.fromLTRB(
        WaxSpace.s4,
        0,
        WaxSpace.s4,
        WaxSpace.s12,
      ),
      child: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: 420),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: <Widget>[
            WaxTextField(
              label: l10n.adminServerJoinLimitLabel,
              helperText: l10n.adminServerJoinLimitHelp,
              errorText: _refused ? l10n.adminServerJoinLimitInvalid : null,
              digitsOnly: true,
              maxCharacters: 6,
              controller: _limit,
              semanticsId: SemanticsIds.settingJoinRequestLimit,
              onChanged: (_) => setState(() => _refused = false),
              onSubmitted: (_) => _save(),
            ),
            if (_limit.text.trim() != '${widget.stored}') ...<Widget>[
              const SizedBox(height: WaxSpace.s8),
              WaxButton(
                label: l10n.commonSave,
                kind: WaxButtonKind.tonal,
                busy: busy,
                semanticsId: SemanticsIds.settingJoinRequestLimitSave,
                onPressed: _save,
              ),
            ],
          ],
        ),
      ),
    );
  }
}

/// Takes [now] as the stored value behind [box]: a box still showing the
/// previous one moves with it, one the administrator typed in keeps that.
int _movedTo(TextEditingController box, int? stored, int now) {
  if (now != stored &&
      (stored == null || int.tryParse(box.text.trim()) == stored)) {
    box.text = '$now';
  }
  return now;
}

/// The three transcoding ceilings, each with what it actually bounds.
class _TranscodingGroup extends ConsumerStatefulWidget {
  const _TranscodingGroup();

  @override
  ConsumerState<_TranscodingGroup> createState() => _TranscodingGroupState();
}

class _TranscodingGroupState extends ConsumerState<_TranscodingGroup> {
  final TextEditingController _maxConcurrent = TextEditingController();
  final TextEditingController _maxPerUser = TextEditingController();
  final TextEditingController _defaultKbps = TextEditingController();
  bool _seeded = false;
  bool _busy = false;

  @override
  void dispose() {
    _maxConcurrent.dispose();
    _maxPerUser.dispose();
    _defaultKbps.dispose();
    super.dispose();
  }

  void _seed(TranscodingLimits limits) {
    if (_seeded) return;
    _seeded = true;
    _maxConcurrent.text = '${limits.maxConcurrent}';
    _maxPerUser.text = '${limits.maxConcurrentPerUser}';
    _defaultKbps.text = '${limits.defaultMaxBitrateKbps}';
  }

  /// The boxes the last save refused, for holding no whole number.
  final _refused = <TextEditingController>{};

  Future<void> _save() async {
    if (_busy) return;
    // Refused outright rather than falling back to the stored value and
    // still reporting success, each under its own field.
    int? read(TextEditingController box) =>
        switch (int.tryParse(box.text.trim())) {
          final limit? when limit >= 0 => limit,
          _ => null,
        };
    final most = read(_maxConcurrent);
    final perUser = read(_maxPerUser);
    final kbps = read(_defaultKbps);
    setState(() {
      _refused
        ..clear()
        ..addAll([
          if (most == null) _maxConcurrent,
          if (perUser == null) _maxPerUser,
          if (kbps == null) _defaultKbps,
        ]);
    });
    if (most == null || perUser == null || kbps == null) return;
    setState(() => _busy = true);
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    try {
      await ref
          .read(transcodingLimitsProvider.notifier)
          .save(
            TranscodingLimits(
              maxConcurrent: most,
              maxConcurrentPerUser: perUser,
              defaultMaxBitrateKbps: kbps,
            ),
          );
      asked.messenger.answer(
        l10n.adminServerTranscodingSaved,
        channel: ShellChannel.serverSettings,
        subject: 'transcoding',
      );
    } on WaxDeckApiException catch (error) {
      asked.failed(
        explainRefusal(l10n, error),
        about: NotificationKind.administration,
        location: asked.location,
        channel: ShellChannel.serverSettings,
        subject: 'transcoding',
        name: l10n.adminServerTranscodingGroup,
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final read = ref.watch(transcodingLimitsProvider);
    final limits = read.value;
    if (limits == null) {
      if (!read.hasError) return const SizedBox.shrink();
      return Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          SectionHeader(title: l10n.adminServerTranscodingGroup),
          AsyncFailureCard.from(
            read,
            title: l10n.adminServerTranscodingLoadError,
            onRetry: () => ref.invalidate(transcodingLimitsProvider),
          ),
        ],
      );
    }
    _seed(limits);
    String? refusalOf(TextEditingController box) =>
        _refused.contains(box) ? l10n.adminServerJoinLimitInvalid : null;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: l10n.adminServerTranscodingGroup),
        const _TranscodingActivityLine(),
        const SizedBox(height: WaxSpace.s16),
        ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 420),
          child: Column(
            children: <Widget>[
              // These three are what made the label the default: all
              // are seeded from the server, so a hint is never on
              // screen, and three identical boxes reading "0" is a good
              // way to throttle everybody by putting the per-listener
              // number in the server-wide field. What the third one has
              // to say about zero is a helper line for the same reason:
              // a placeholder on a field that always arrives filled is
              // a sentence nobody ever reads.
              WaxTextField(
                label: l10n.adminServerTranscodesMaxLabel,
                keyboardType: TextInputType.number,
                controller: _maxConcurrent,
                errorText: refusalOf(_maxConcurrent),
                onChanged: (_) =>
                    setState(() => _refused.remove(_maxConcurrent)),
                semanticsId: SemanticsIds.transcodingMaxConcurrent,
              ),
              const SizedBox(height: WaxSpace.s12),
              WaxTextField(
                label: l10n.adminServerTranscodesPerUserLabel,
                keyboardType: TextInputType.number,
                controller: _maxPerUser,
                errorText: refusalOf(_maxPerUser),
                onChanged: (_) => setState(() => _refused.remove(_maxPerUser)),
                semanticsId: SemanticsIds.transcodingMaxPerUser,
              ),
              const SizedBox(height: WaxSpace.s12),
              WaxTextField(
                label: l10n.adminServerDefaultKbpsLabel,
                helperText: l10n.adminServerDefaultKbpsHelp,
                keyboardType: TextInputType.number,
                controller: _defaultKbps,
                errorText: refusalOf(_defaultKbps),
                onChanged: (_) => setState(() => _refused.remove(_defaultKbps)),
                semanticsId: SemanticsIds.transcodingDefaultKbps,
              ),
              const SizedBox(height: WaxSpace.s16),
              Align(
                alignment: AlignmentDirectional.centerStart,
                child: WaxButton(
                  label: l10n.adminServerSaveTranscoding,
                  kind: WaxButtonKind.tonal,
                  semanticsId: SemanticsIds.transcodingSave,
                  busy: _busy,
                  onPressed: _save,
                ),
              ),
            ],
          ),
        ),
      ],
    );
  }
}

/// What the caps are bounding right now, above the caps themselves.
///
/// The number over-counts what a person means by "transcoding": a
/// client that pins the source's own format is charged a session though
/// nothing is re-encoded, and a gapless queue is charged one however
/// many renderings it holds. The info tip beside the count says so, and
/// the count says how many of its sessions are gapless queues.
class _TranscodingActivityLine extends ConsumerWidget {
  const _TranscodingActivityLine();

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final activity = ref.watch(transcodingActivityProvider);
    final count = activity.value?.activeSessions;
    final timelines = activity.value?.activeTimelines ?? 0;
    final headline = switch (activity) {
      AsyncValue(hasError: true) => l10n.adminServerActivityUnknown,
      _ when count == null => l10n.adminServerActivityReading,
      _ => l10n.adminServerActivityCount(count, timelines),
    };
    final caveat = l10n.adminServerActivityHelp;
    return Row(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        // The identifier rides the count's text alone, so the refresh button
        // and the tip stay their own nodes: a tip under a merging or
        // excluding node never opens.
        Expanded(
          child: titleWithInfo(
            Semantics(
              identifier: SemanticsIds.transcodingActivity,
              container: true,
              child: Text(headline, style: WaxType.titleItem),
            ),
            count == null ? null : caveat,
            semanticsId: SemanticsIds.transcodingActivityInfo,
          ),
        ),
        WaxIconButton(
          glyph: WaxIcons.refresh,
          label: l10n.adminServerActivityRefresh,
          semanticsId: SemanticsIds.transcodingActivityRefresh,
          onPressed: () => ref.invalidate(transcodingActivityProvider),
        ),
      ],
    );
  }
}

/// How fast the server sends downloads and fetches its own, asked in Mbit/s.
class _TransfersGroup extends ConsumerStatefulWidget {
  const _TransfersGroup();

  @override
  ConsumerState<_TransfersGroup> createState() => _TransfersGroupState();
}

class _TransfersGroupState extends ConsumerState<_TransfersGroup> {
  final NumberBox _serve = NumberBox.speed();
  final NumberBox _perUser = NumberBox.speed();
  final NumberBox _fetch = NumberBox.speed();
  bool _seeded = false;
  bool _busy = false;

  @override
  void dispose() {
    _serve.dispose();
    _perUser.dispose();
    _fetch.dispose();
    super.dispose();
  }

  void _show(TransferLimits limits) {
    final l10n = context.l10n;
    _serve.show(l10n, limits.maxServeKbps);
    _perUser.show(l10n, limits.maxServePerUserKbps);
    _fetch.show(l10n, limits.maxFetchKbps);
  }

  Future<void> _save() async {
    if (_busy) return;
    final l10n = context.l10n;
    // Each read before any is judged, so every bad field says so at once.
    final serve = _serve.read(l10n);
    final perUser = _perUser.read(l10n);
    final fetch = _fetch.read(l10n);
    if (serve == null || perUser == null || fetch == null) return;
    setState(() => _busy = true);
    final asked = AskedFrom.of(context);
    try {
      await ref
          .read(transferLimitsProvider.notifier)
          .save(
            TransferLimits(
              maxServeKbps: serve,
              maxServePerUserKbps: perUser,
              maxFetchKbps: fetch,
            ),
          );
      // Reflect what was stored, so "2,50" reads back as it is kept.
      final stored = mounted ? ref.read(transferLimitsProvider).value : null;
      if (stored != null) _show(stored);
      asked.messenger.answer(
        l10n.adminServerTransfersSaved,
        channel: ShellChannel.serverSettings,
        subject: 'transfers',
      );
    } on WaxDeckApiException catch (error) {
      asked.failed(
        explainRefusal(l10n, error),
        about: NotificationKind.administration,
        location: asked.location,
        channel: ShellChannel.serverSettings,
        subject: 'transfers',
        name: l10n.adminServerTransfersGroup,
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final read = ref.watch(transferLimitsProvider);
    final limits = read.value;
    if (limits == null) {
      if (!read.hasError) return const SizedBox.shrink();
      return Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          SectionHeader(title: l10n.adminServerTransfersGroup),
          AsyncFailureCard.from(
            read,
            title: l10n.adminServerTransfersLoadError,
            onRetry: () => ref.invalidate(transferLimitsProvider),
          ),
        ],
      );
    }
    if (!_seeded) {
      _seeded = true;
      _show(limits);
    }
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: l10n.adminServerTransfersGroup),
        ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 420),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              NumberField(
                box: _serve,
                label: l10n.adminServerServeLabel,
                hint: l10n.adminServerTransfersHint,
                info: l10n.adminServerServeHelp,
                semanticsId: SemanticsIds.transfersServe,
              ),
              const SizedBox(height: WaxSpace.s12),
              NumberField(
                box: _perUser,
                label: l10n.adminServerServePerUserLabel,
                hint: l10n.adminServerTransfersHint,
                info: l10n.adminServerServePerUserHelp,
                semanticsId: SemanticsIds.transfersServePerUser,
              ),
              const SizedBox(height: WaxSpace.s12),
              NumberField(
                box: _fetch,
                label: l10n.adminServerFetchLabel,
                hint: l10n.adminServerTransfersHint,
                info: l10n.adminServerFetchHelp,
                semanticsId: SemanticsIds.transfersFetch,
              ),
              const SizedBox(height: WaxSpace.s16),
              WaxButton(
                label: l10n.adminServerSaveTransfers,
                kind: WaxButtonKind.tonal,
                semanticsId: SemanticsIds.transfersSave,
                busy: _busy,
                onPressed: _save,
              ),
            ],
          ),
        ),
      ],
    );
  }
}

/// How long the server keeps what it has stopped needing.
class _RetentionGroup extends ConsumerStatefulWidget {
  const _RetentionGroup({required this.settings});

  final AdminSettings settings;

  @override
  ConsumerState<_RetentionGroup> createState() => _RetentionGroupState();
}

class _RetentionGroupState extends ConsumerState<_RetentionGroup> {
  final TextEditingController _days = TextEditingController();
  final TextEditingController _taskDays = TextEditingController();
  bool _busy = false;

  /// What is stored, as the boxes last took it: a save sends the windows
  /// that differ from it, so it never rewrites one another administrator
  /// changed, and a box still showing it follows when it moves.
  int? _storedDays;
  int? _storedTaskDays;

  /// What was wrong with each box, until it is typed in again.
  String? _daysRefused;
  String? _taskDaysRefused;

  @override
  void initState() {
    super.initState();
    _follow(widget.settings);
  }

  @override
  void didUpdateWidget(_RetentionGroup oldWidget) {
    super.didUpdateWidget(oldWidget);
    _follow(widget.settings);
  }

  @override
  void dispose() {
    _days.dispose();
    _taskDays.dispose();
    super.dispose();
  }

  void _follow(AdminSettings settings) {
    _storedDays = _movedTo(_days, _storedDays, settings.trashRetentionDays);
    _storedTaskDays = _movedTo(
      _taskDays,
      _storedTaskDays,
      settings.taskRetentionDays,
    );
  }

  Future<void> _save() async {
    if (_busy) return;
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    // Refused outright rather than falling back to the stored value and
    // still reporting success, each under its own field.
    int? read(TextEditingController box) =>
        switch (int.tryParse(box.text.trim())) {
          final days? when days >= 0 => days,
          _ => null,
        };
    final parsed = read(_days);
    final parsedTasks = read(_taskDays);
    setState(() {
      _daysRefused = parsed == null ? l10n.adminServerTrashDaysInvalid : null;
      _taskDaysRefused = parsedTasks == null
          ? l10n.adminServerTaskDaysInvalid
          : null;
    });
    if (parsed == null || parsedTasks == null) return;
    setState(() => _busy = true);
    try {
      await ref
          .read(adminSettingsProvider.notifier)
          .edit(
            AdminSettingsChange(
              trashRetentionDays: parsed == _storedDays ? null : parsed,
              taskRetentionDays: parsedTasks == _storedTaskDays
                  ? null
                  : parsedTasks,
            ),
          );
      // Reflect what was stored, so a padded "007" reads back as 7 and a
      // window not sent shows the one another administrator stored.
      final stored = mounted ? ref.read(adminSettingsProvider).value : null;
      if (stored != null) {
        _storedDays = stored.trashRetentionDays;
        _storedTaskDays = stored.taskRetentionDays;
        _days.text = '$_storedDays';
        _taskDays.text = '$_storedTaskDays';
      }
      asked.messenger.answer(
        l10n.adminServerRetentionSaved,
        channel: ShellChannel.serverSettings,
        subject: 'retention',
      );
    } on WaxDeckApiException catch (error) {
      asked.failed(
        explainRefusal(l10n, error),
        about: NotificationKind.administration,
        location: asked.location,
        channel: ShellChannel.serverSettings,
        subject: 'retention',
        name: l10n.bellNameOf(l10n.adminServerTitle, l10n.adminServerRetention),
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: l10n.adminServerRetention),
        ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 420),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              // Each box shows the stored number and follows it until the
              // admin types, so both say what zero means under the box
              // rather than inside it - two boxes reading 30 and 7 under
              // one header is how the task window gets typed into the
              // trash purge.
              WaxTextField(
                label: l10n.adminServerTrashDaysLabel,
                helperText: l10n.adminServerTrashDaysHelp,
                keyboardType: TextInputType.number,
                controller: _days,
                errorText: _daysRefused,
                onChanged: (_) => setState(() => _daysRefused = null),
                semanticsId: SemanticsIds.trashRetentionDays,
              ),
              const SizedBox(height: WaxSpace.s16),
              // Beside the trash rather than on the tasks screen: both
              // are the operator's policy on how long a record outlives
              // its use.
              WaxTextField(
                label: l10n.adminServerTaskDaysLabel,
                helperText: l10n.adminServerTaskDaysHelp,
                keyboardType: TextInputType.number,
                controller: _taskDays,
                errorText: _taskDaysRefused,
                onChanged: (_) => setState(() => _taskDaysRefused = null),
                semanticsId: SemanticsIds.taskRetentionDays,
              ),
              const SizedBox(height: WaxSpace.s16),
              WaxButton(
                label: l10n.adminServerSaveRetention,
                kind: WaxButtonKind.tonal,
                semanticsId: SemanticsIds.trashRetentionSave,
                busy: _busy,
                onPressed: _save,
              ),
            ],
          ),
        ),
      ],
    );
  }
}
