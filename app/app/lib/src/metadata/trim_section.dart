import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../player/now_playing_controller.dart';
import '../player/waveform.dart';
import '../shell/semantics_ids.dart';
import 'metadata_controller.dart';
import 'metadata_form.dart';
import 'trim_preview.dart';

/// Where a track starts and ends inside its file, for one that takes it
/// ([takesTrim]): the file's waveform with a handle on each end, the same
/// two as typed times, and a few seconds of either to hear. Staged like the
/// rest of the form and saved by its bar.
///
/// Folded to its heading until it is asked for, unless the track has a trim.
class MetadataTrimSection extends ConsumerStatefulWidget {
  const MetadataTrimSection({
    super.key,
    required this.pid,
    required this.state,
    required this.draft,
    required this.busy,
  });

  final String pid;
  final MetadataEditorState state;
  final MetadataDraft draft;
  final bool busy;

  @override
  ConsumerState<MetadataTrimSection> createState() =>
      _MetadataTrimSectionState();
}

class _MetadataTrimSectionState extends ConsumerState<MetadataTrimSection> {
  /// How much of either end a preview plays.
  static const _previewMs = 5000;

  late final _preview = TrimPreviewer(
    ref,
    pid: widget.pid,
    onFailed: (why) {
      if (mounted) setState(() => _failed = why);
    },
  );

  /// Open once, it stays open, also when what it held is cleared.
  late var _open = widget.state.metadata.trim != null;

  /// What the bar shows: the typed times, and while they make no pair the
  /// last that did.
  TrimRange? _shown;

  /// Why the last preview came to nothing.
  Object? _failed;

  /// Whether a time was filled in from a place the player only estimates, and
  /// neither end was heard since.
  bool _estimated = false;

  /// The shell keeps the page when another section is opened over it, and
  /// stops its tickers.
  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (!TickerMode.valuesOf(context).enabled) _preview.stop();
  }

  @override
  void dispose() {
    _preview.dispose();
    super.dispose();
  }

  void _play(TrimPreview which, TrimRange window) {
    final (:startMs, :endMs) = window;
    setState(() {
      _failed = null;
      _estimated = false;
    });
    _preview.play(which, switch (which) {
      TrimPreview.start => (
        startMs: startMs,
        endMs: endMs.clamp(startMs, startMs + _previewMs),
      ),
      TrimPreview.end => (
        startMs: (endMs - _previewMs).clamp(startMs, endMs),
        endMs: endMs,
      ),
    });
  }

  /// Hands [fill] where in its file the track stands as it plays here.
  void _takePlace(ValueChanged<int> fill) {
    final now = ref.read(nowPlayingProvider);
    final session = now.session;
    if (session == null || now.item?.pid != widget.pid) return;
    fill(
      (session.item.spanStartMs ?? 0) + session.displayPosition.inMilliseconds,
    );
    setState(() => _estimated = session.placeEstimated);
  }

  @override
  Widget build(BuildContext context) {
    widget.draft.seedTrim(widget.state.metadata);
    _open = _open || widget.state.metadata.trim != null;
    // Watched here and not in the builder below, which runs without this.
    final peaks = _open
        ? ref.watch(fileWaveformProvider(widget.pid)).value
        : null;
    final playsHere = ref.watch(
      nowPlayingProvider.select(
        (now) => now.session != null && now.item?.pid == widget.pid,
      ),
    );
    return ListenableBuilder(
      listenable: widget.draft.partListenable(MetadataPart.trim),
      builder: (context, _) => _section(context, peaks, playsHere: playsHere),
    );
  }

  Widget _section(
    BuildContext context,
    List<double>? peaks, {
    required bool playsHere,
  }) {
    final l10n = context.l10n;
    final colors = WaxColors.of(context);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        // One stop for a screen reader.
        MergeSemantics(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              SectionHeader(title: l10n.metadataTrimTitle),
              Text(
                l10n.metadataTrimIntro,
                style: WaxType.bodySmall.copyWith(color: colors.textSecondary),
              ),
            ],
          ),
        ),
        const SizedBox(height: WaxSpace.s12),
        if (_open)
          ..._editor(context, peaks, playsHere: playsHere)
        else
          WaxButton(
            label: l10n.metadataTrimOpen,
            kind: WaxButtonKind.tonal,
            icon: WaxIcons.waveform,
            semanticsId: SemanticsIds.metadataTrimOpen,
            onPressed: () => setState(() => _open = true),
          ),
        const SizedBox(height: WaxSpace.s32),
      ],
    );
  }

  List<Widget> _editor(
    BuildContext context,
    List<double>? peaks, {
    required bool playsHere,
  }) {
    final l10n = context.l10n;
    final draft = widget.draft;
    final metadata = widget.state.metadata;
    final lengthMs = metadata.fileDurationMs!;
    final fault = draft.trimFault(metadata);
    final window = draft.trimWindow(metadata);
    final shown = _shown = window ?? _shown ?? (startMs: 0, endMs: lengthMs);
    final whole = shown.startMs == 0 && shown.endMs == lengthMs;
    final busy = widget.busy;
    final length = Duration(milliseconds: lengthMs);
    return <Widget>[
      WaxTrimBar(
        length: length,
        start: Duration(milliseconds: shown.startMs),
        end: Duration(milliseconds: shown.endMs),
        peaks: peaks,
        startLabel: l10n.metadataTrimStart,
        endLabel: l10n.metadataTrimEnd,
        startSemanticsId: SemanticsIds.metadataTrimStartHandle,
        endSemanticsId: SemanticsIds.metadataTrimEndHandle,
        onStart: busy ? null : (at) => draft.setTrimStart(at.inMilliseconds),
        onEnd: busy
            ? null
            : (at) => draft.setTrimEnd(metadata, at.inMilliseconds),
      ),
      const SizedBox(height: WaxSpace.s12),
      Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          Expanded(
            child: _time(
              controller: draft.trimStart,
              label: l10n.metadataTrimStart,
              hint: formatTimecode(Duration.zero),
              semanticsId: SemanticsIds.metadataTrimStart,
              hereLabel: l10n.metadataTrimStartHere,
              hereId: SemanticsIds.metadataTrimStartHere,
              onHere: playsHere ? draft.setTrimStart : null,
            ),
          ),
          const SizedBox(width: WaxSpace.s16),
          Expanded(
            child: _time(
              controller: draft.trimEnd,
              label: l10n.metadataTrimEnd,
              // What an empty end is: the file's.
              hint: formatTimecodeMs(lengthMs),
              semanticsId: SemanticsIds.metadataTrimEnd,
              hereLabel: l10n.metadataTrimEndHere,
              hereId: SemanticsIds.metadataTrimEndHere,
              onHere: playsHere ? (ms) => draft.setTrimEnd(metadata, ms) : null,
            ),
          ),
        ],
      ),
      if (fault != null) ...<Widget>[
        const SizedBox(height: WaxSpace.s8),
        WaxBanner(
          message: switch (fault) {
            TrimFault.unread => l10n.metadataTrimUnreadInvalid,
            TrimFault.empty => l10n.metadataTrimEmptyInvalid,
            TrimFault.outside => l10n.metadataTrimOutsideInvalid(
              formatTimecodeMs(lengthMs),
            ),
          },
          tone: WaxBannerTone.caution,
        ),
      ],
      if (_estimated) ...<Widget>[
        const SizedBox(height: WaxSpace.s8),
        WaxBanner(
          message: l10n.metadataTrimEstimated,
          tone: WaxBannerTone.caution,
        ),
      ],
      const SizedBox(height: WaxSpace.s12),
      ValueListenableBuilder<TrimPreview?>(
        valueListenable: _preview,
        builder: (context, heard, _) => Wrap(
          spacing: WaxSpace.s8,
          runSpacing: WaxSpace.s8,
          children: <Widget>[
            for (final (which, label, id) in [
              (
                TrimPreview.start,
                l10n.metadataTrimPlayStart,
                SemanticsIds.metadataTrimPreviewStart,
              ),
              (
                TrimPreview.end,
                l10n.metadataTrimPlayEnd,
                SemanticsIds.metadataTrimPreviewEnd,
              ),
            ])
              WaxButton(
                label: heard == which ? l10n.metadataTrimStop : label,
                kind: WaxButtonKind.tonal,
                icon: heard == which ? WaxIcons.stop : WaxIcons.play,
                semanticsId: id,
                onPressed: heard == which
                    ? _preview.stop
                    : window == null
                    ? null
                    : () => _play(which, window),
              ),
            WaxButton(
              label: l10n.metadataTrimClear,
              kind: WaxButtonKind.text,
              semanticsId: SemanticsIds.metadataTrimClear,
              onPressed: busy || (whole && fault == null)
                  ? null
                  : () {
                      draft.clearTrim();
                      setState(() => _estimated = false);
                    },
            ),
          ],
        ),
      ),
      if (_failed case final why?) ...<Widget>[
        const SizedBox(height: WaxSpace.s8),
        WaxBanner(
          message: switch (previewRefusal(why)) {
            final refused? => explainRefusal(l10n, refused),
            null => l10n.metadataTrimPreviewFailed,
          },
          tone: WaxBannerTone.caution,
        ),
      ],
    ];
  }

  Widget _time({
    required TextEditingController controller,
    required String label,
    required String hint,
    required String semanticsId,
    required String hereLabel,
    required String hereId,
    required ValueChanged<int>? onHere,
  }) => Column(
    crossAxisAlignment: CrossAxisAlignment.start,
    children: <Widget>[
      WaxTextField(
        label: label,
        hint: hint,
        controller: controller,
        autocorrect: false,
        semanticsId: semanticsId,
      ),
      Padding(
        padding: const EdgeInsetsDirectional.only(start: WaxSpace.s12),
        child: WaxButton(
          label: context.l10n.metadataTrimUsePosition,
          spokenLabel: hereLabel,
          kind: WaxButtonKind.inline,
          semanticsId: hereId,
          onPressed: widget.busy || onHere == null
              ? null
              : () => _takePlace(onHere),
        ),
      ),
    ],
  );
}
