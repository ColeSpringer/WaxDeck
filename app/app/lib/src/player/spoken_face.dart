import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/foundation.dart' show ValueListenable;
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../podcasts/podcasts_controller.dart';
import '../podcasts/show_notes.dart';
import '../providers.dart';
import '../settings/client_prefs.dart';
import '../shell/asked_from.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'bookmarks.dart';
import 'chapters.dart';
import 'playback_session.dart';
import 'speed_sheet.dart';
import 'timeline_scope.dart';
import 'waveform.dart';

/// Rebuilds only when the live position crosses into a new [T].
///
/// The player's position ticks several times a second, and the lists
/// under it change on a chapter or a cue boundary. A plain
/// `ValueListenableBuilder` would rebuild them per tick for a highlight
/// that moves once every few minutes.
class WhenChanged<T> extends StatefulWidget {
  const WhenChanged({
    required this.listenable,
    required this.select,
    required this.builder,
    super.key,
  });

  final ValueListenable<Duration> listenable;
  final T Function(Duration at) select;
  final Widget Function(BuildContext context, T value) builder;

  @override
  State<WhenChanged<T>> createState() => _WhenChangedState<T>();
}

class _WhenChangedState<T> extends State<WhenChanged<T>> {
  late T _value = widget.select(widget.listenable.value);

  @override
  void initState() {
    super.initState();
    widget.listenable.addListener(_tick);
  }

  @override
  void didUpdateWidget(covariant WhenChanged<T> old) {
    super.didUpdateWidget(old);
    if (!identical(old.listenable, widget.listenable)) {
      old.listenable.removeListener(_tick);
      widget.listenable.addListener(_tick);
    }
    // The selector closes over what the caller drew from (a chapter
    // list, a set of cues), so a rebuild with a new one re-selects
    // rather than holding a value the old list produced.
    _value = widget.select(widget.listenable.value);
  }

  @override
  void dispose() {
    widget.listenable.removeListener(_tick);
    super.dispose();
  }

  void _tick() {
    final next = widget.select(widget.listenable.value);
    if (next == _value) return;
    setState(() => _value = next);
  }

  @override
  Widget build(BuildContext context) => widget.builder(context, _value);
}

/// A chapter's own name, or its number when the source named none.
String chapterTitle(AppLocalizations l10n, ChapterMark chapter) =>
    chapter.title ?? l10n.bookChapterFallback(chapter.index + 1);

/// The show an episode is from, above its title and tappable.
class ShowOverline extends ConsumerWidget {
  const ShowOverline({required this.episode, super.key});

  final EpisodeSummary episode;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    // The summary's own artist line is the show's name and arrives with
    // the item; the detail is watched only so a show renamed elsewhere
    // corrects itself without a reload.
    final name =
        ref.watch(podcastDetailProvider(episode.showPid)).value?.show.title ??
        episode.artist;
    if (name == null) return const SizedBox.shrink();
    // The episode screen's show link, drawn the same way: one look for
    // the one link, with the touch target a thumb needs. One line, so it
    // never outgrows the title under it.
    return WaxButton(
      label: name,
      spokenLabel: context.l10n.playerGoToName(name),
      kind: WaxButtonKind.inline,
      maxLines: 1,
      semanticsId: SemanticsIds.playerShow,
      onPressed: () => context.go(WaxRoute.show(episode.showPid)),
    );
  }
}

/// The chapter a book stands in, under its title.
class BookSubtitle extends StatelessWidget {
  const BookSubtitle({
    required this.chapters,
    required this.position,
    super.key,
  });

  final List<ChapterMark> chapters;
  final ValueListenable<Duration> position;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return WhenChanged<ChapterMark?>(
      listenable: position,
      select: (at) => chapterAt(chapters, at),
      builder: (context, chapter) {
        if (chapter == null) return const SizedBox.shrink();
        return Text(
          chapterTitle(context.l10n, chapter),
          maxLines: 1,
          overflow: TextOverflow.ellipsis,
          style: WaxType.body.copyWith(color: colors.textSecondary),
        );
      },
    );
  }
}

/// A book's seek cluster: the chapter by default, the whole book on
/// request.
///
/// The chapter is the unit a listener thinks in, and a nine-hour bar
/// moves a pixel a minute; the toggle is there because "how far through
/// the book am I" is a real question the chapter view cannot answer, and
/// the caption answers it either way.
///
/// Both views draw the same envelope. A book's waveform is the book's,
/// stitched server-side across its parts, because a part is a file
/// boundary and neither view is one: the chapter view is a slice of the
/// whole rather than a request of its own, so toggling costs nothing
/// and never rescales the shape under the listener.
class BookSeek extends ConsumerStatefulWidget {
  const BookSeek({
    required this.session,
    required this.position,
    required this.chapters,
    super.key,
  });

  final PlaybackSession session;
  final ValueListenable<Duration> position;
  final List<ChapterMark> chapters;

  @override
  ConsumerState<BookSeek> createState() => _BookSeekState();
}

class _BookSeekState extends ConsumerState<BookSeek> {
  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final total = widget.session.mediaDuration;
    // Shared with the deck and the mini window, and kept across opens.
    final scope = ref.watch(bookTimelineScopeProvider);
    // The whole book's envelope, whichever view is drawn. A book that
    // has not been analyzed, or one part of which cannot be, answers
    // null and the bar is the plain one it has always been.
    final book = ref.watch(bookWaveformProvider(widget.session.item.pid)).value;
    final spans = widget.chapters.isEmpty
        ? null
        : WaxSegmented(
            label: l10n.playerSeekSpans,
            selected: scope.name,
            segments: <WaxSegment>[
              WaxSegment(
                name: BookTimelineScope.chapter.name,
                label: l10n.playerSpanChapter,
                semanticsId: SemanticsIds.playerTimeline(
                  BookTimelineScope.chapter.name,
                ),
              ),
              WaxSegment(
                name: BookTimelineScope.book.name,
                label: l10n.playerSpanBook,
                semanticsId: SemanticsIds.playerTimeline(
                  BookTimelineScope.book.name,
                ),
              ),
            ],
            onSelect: (name) => ref
                .read(bookTimelineScopeProvider.notifier)
                .set(BookTimelineScope.values.byName(name)),
          );
    Widget cluster({required bool beside, bool spansBetween = false}) =>
        ValueListenableBuilder<Duration>(
          valueListenable: widget.position,
          builder: (context, at, _) {
            final window = bookWindow(
              chapters: widget.chapters,
              at: at,
              total: total,
              scope: scope,
            );
            final chapter = window.chapter;
            final start = window.start;
            final span = window.span;
            return Column(
              children: <Widget>[
                if (spans != null && !spansBetween)
                  Padding(
                    padding: const EdgeInsets.only(bottom: WaxSpace.s8),
                    child: spans,
                  ),
                SeekCluster(
                  now: NowPlayingData(
                    title: widget.session.item.title,
                    // Chapter-relative, so both timecodes read as the
                    // chapter's own rather than as book positions the bar
                    // is not drawing.
                    position: withinWindow(at, window),
                    duration: span,
                    playing: true,
                  ),
                  // The chapter view is a window on the same envelope, kept
                  // on the book's own scale: a quiet chapter has to stay
                  // quiet, or the toggle would change how the audio looks.
                  peaks: chapter == null
                      ? book
                      : _chapterPeaks(book, start, span, total),
                  // Chapter starts, on the whole-book bar only: inside one
                  // chapter the only division is the edge of the bar.
                  marks: chapter == null ? _chapterStarts() : null,
                  // Always the whole book, whichever bar is drawn: it is the
                  // answer the chapter view cannot give, and the reason the
                  // toggle is not needed most of the time.
                  remainingLabel: _bookProgress(
                    context.l10n,
                    context.waxL10n,
                    total,
                    at,
                  ),
                  remainingBetween: beside,
                  spans: spansBetween ? spans : null,
                  onSeek: (to) => unawaited(widget.session.seek(start + to)),
                  semanticsId: SemanticsIds.playerSeek,
                ),
              ],
            );
          },
        );
    if (!PlayerScaffold.sideBySide(context)) return cluster(beside: false);
    // Beside the artwork height is what is short, so the switch and the
    // book's progress go on the timecodes' line where it is wide enough.
    return LayoutBuilder(
      builder: (context, box) => cluster(
        beside: true,
        spansBetween:
            box.maxWidth >=
            MediaQuery.textScalerOf(context)
                    .extentOf(WaxType.caption, _oneLineText) +
                _oneLineRest,
      ),
    );
  }

  /// The words of two timecodes with hours, the switch in Spanish and the
  /// longest progress.
  static const double _oneLineText = 380;

  /// What is around them: the switch's own padding and the gaps.
  static const double _oneLineRest = 90;

  /// Where [at] falls in [total], as a fraction.
  static double _fractionOf(Duration at, Duration total) {
    final ms = total.inMilliseconds;
    if (ms <= 0) return 0;
    return (at.inMilliseconds / ms).clamp(0.0, 1.0);
  }

  /// The window of the book's envelope this chapter covers, held for
  /// the reason the starts below are: this is rebuilt on every position
  /// tick, and the slice depends on the chapter rather than on the
  /// position. A fresh list each tick would also defeat the seek bar's
  /// own identity guards, which exist so a thousand buckets - four
  /// thousand on a long book - are not reduced again every frame.
  List<double>? _slice;
  ({List<double>? book, Duration start, Duration span, Duration total})?
  _sliceOf;

  List<double>? _chapterPeaks(
    List<double>? book,
    Duration start,
    Duration span,
    Duration total,
  ) {
    final key = (book: book, start: start, span: span, total: total);
    if (_sliceOf != key) {
      _sliceOf = key;
      _slice = slicePeaks(
        book,
        _fractionOf(start, total),
        _fractionOf(start + span, total),
      );
    }
    return _slice;
  }

  /// The chapter starts, held so the seek bar can compare them by
  /// identity: the position moves several times a second and the
  /// chapters do not.
  List<Duration>? _starts;
  List<ChapterMark>? _startsFrom;

  List<Duration>? _chapterStarts() {
    final chapters = widget.chapters;
    if (chapters.isEmpty) return null;
    if (!identical(_startsFrom, chapters)) {
      _startsFrom = chapters;
      _starts = <Duration>[
        for (final chapter in chapters) Duration(milliseconds: chapter.startMs),
      ];
    }
    return _starts;
  }

  /// "42 percent, 6 hr 12 min left". Percent and a span, because
  /// each answers a question the other does not: how far in, and how
  /// much of the evening this is.
  String? _bookProgress(
    AppLocalizations l10n,
    WaxLocalizations wax,
    Duration total,
    Duration at,
  ) {
    final totalMs = total.inMilliseconds;
    if (totalMs <= 0) return null;
    final percent = ((at.inMilliseconds / totalMs) * 100).clamp(0, 100).round();
    final left = total - at;
    if (left <= Duration.zero) return l10n.bookPercent(percent);
    return l10n.playerBookProgress(percent, wax.formatSpan(left));
  }
}

/// The spoken-word verbs: rate, the two effects, bookmarks on a book.
///
/// A list rather than a row, because the player composes one wrapping
/// row out of these and the sleep timer: four labelled chips do not fit
/// a phone in one line, and the row they belong to has to be able to
/// take a second one.
///
/// The sleep timer is not here - it is on every face and the player owns
/// it, because falling asleep to a record is what the control is for.
List<Widget> spokenActionChips(PlaybackSession session) => <Widget>[
  SpeedChip(session: session),
  TrimChip(session: session),
  VoiceBoostChip(session: session),
  if (session.item.mediaType == MediaType.audiobook)
    BookmarkButton(session: session),
];

/// [spokenActionChips] at rest and unseen, for the frames before a
/// session resolves: the row keeps its room, so nothing moves under a
/// press when the chips land.
List<Widget> spokenChipStandIns(BuildContext context, {required bool book}) {
  final l10n = context.l10n;
  Widget unseen(Widget child) => Visibility(
    visible: false,
    maintainSize: true,
    maintainAnimation: true,
    maintainState: true,
    child: child,
  );
  return <Widget>[
    unseen(
      WaxPill(
        label: l10n.formatSpeed(1),
        text: l10n.formatSpeed(1),
        reserve: l10n.formatSpeed(speedWidest),
        mono: true,
        onPressed: null,
      ),
    ),
    unseen(
      WaxPill(
        label: l10n.playerTrimSilence,
        text: l10n.playerTrimSilence,
        onPressed: null,
      ),
    ),
    unseen(
      WaxPill(
        label: l10n.playerVoiceBoost,
        text: l10n.playerVoiceBoost,
        onPressed: null,
      ),
    ),
    if (book)
      unseen(
        WaxIconButton(
          glyph: WaxIcons.bookmark,
          label: l10n.playerBookmarks,
          onPressed: null,
        ),
      ),
  ];
}

/// The rate, as the door to the speed sheet.
class SpeedChip extends StatelessWidget {
  const SpeedChip({required this.session, super.key});

  final PlaybackSession session;

  @override
  Widget build(BuildContext context) {
    return StreamBuilder<double>(
      stream: session.engine.speedStream,
      initialData: session.engine.speed,
      builder: (context, snapshot) {
        final l10n = context.l10n;
        final speed = snapshot.data ?? 1.0;
        return WaxPill(
          semanticsId: SemanticsIds.playerSpeed,
          label: l10n.playerSpeedAt(l10n.formatSpeed(speed)),
          text: l10n.formatSpeed(speed),
          reserve: l10n.formatSpeed(speedWidest),
          mono: true,
          onPressed: () => unawaited(showSpeedSheet(context, session)),
        );
      },
    );
  }
}

/// Says once per device that voice boost reopens what is playing, on the
/// way on only: a sentence that appears every time is one nobody reads.
/// The flag is written before the message so a double press cannot say
/// it twice.
void explainVoiceBoostOnce(WidgetRef ref, String message) {
  if (ref.read(voiceBoostExplainedProvider)) return;
  ref.read(voiceBoostExplainedProvider.notifier).set(true);
  ref.read(shellMessengerProvider).answer(message, channel: _effects);
}

/// The effect chips' run: the last press is the one being explained.
const _effects = ShellChannel.spokenEffects;

/// Silence-trimming toggle with its own saved badge.
///
/// Trim jumps only, which is narrower than what the stats now report and
/// is deliberate: this is the trim control, and the number beside it is
/// the reason to leave the trim control on. Crediting it with what the
/// speed chip saved would be the wrong number under the wrong toggle.
class TrimChip extends StatelessWidget {
  const TrimChip({required this.session, super.key});

  final PlaybackSession session;

  /// What the trim has saved: a span from a minute on, and seconds below
  /// one, which a span would round up to a minute.
  static String savedLabel(
    AppLocalizations l10n,
    WaxLocalizations wax,
    int savedMs,
  ) {
    final saved = Duration(milliseconds: savedMs);
    if (saved.inMinutes > 0) return wax.formatSpan(saved);
    return l10n.playerTrimSavedSeconds(saved.inSeconds);
  }

  @override
  Widget build(BuildContext context) {
    return ValueListenableBuilder<bool>(
      valueListenable: session.trimEnabled,
      builder: (context, enabled, _) {
        return ValueListenableBuilder<int>(
          valueListenable: session.hoursSavedMs,
          builder: (context, savedMs, _) {
            final l10n = context.l10n;
            final label = savedMs > 0
                ? l10n.playerTrimSilenceSaved(
                    savedLabel(l10n, context.waxL10n, savedMs),
                  )
                : l10n.playerTrimSilence;
            // A chip with its readout drawn rather than an icon with the
            // readout only spoken: what the session has saved is the
            // reason to leave the toggle on, and a glyph says none of it.
            // Beside the artwork the row has one line and no room for the
            // readout, which is spoken still.
            return WaxPill(
              semanticsId: SemanticsIds.playerTrim,
              label: label,
              text: PlayerScaffold.sideBySide(context)
                  ? l10n.playerTrimSilence
                  : label,
              selected: enabled,
              onPressed: () => session.setTrimEnabled(!enabled),
            );
          },
        );
      },
    );
  }
}

/// Spoken-word loudness normalization, per show or per book.
///
/// The server applies it when it mints the stream, so pressing this
/// reopens what is playing. That is why it is a chip that can be busy: a
/// round trip and a reload stand between the press and the sound
/// changing, and a control that looked instant would read as broken on a
/// slow link.
class VoiceBoostChip extends ConsumerStatefulWidget {
  const VoiceBoostChip({required this.session, super.key});

  final PlaybackSession session;

  @override
  ConsumerState<VoiceBoostChip> createState() => _VoiceBoostChipState();
}

class _VoiceBoostChipState extends ConsumerState<VoiceBoostChip> {
  var _busy = false;

  Future<void> _toggle(bool to) async {
    if (_busy) return;
    final l10n = context.l10n;
    if (to) {
      explainVoiceBoostOnce(ref, l10n.playerVoiceBoostExplained);
    }
    final asked = AskedFrom.of(context);
    // The show's or the book's, which is what keeps the setting.
    final subject = switch (widget.session.item) {
      EpisodeSummary(:final showPid) => showPid,
      ItemSummary(:final pid) => pid,
    };
    setState(() => _busy = true);
    try {
      // The chip puts itself back when there was nothing to store the
      // choice on, so the refusal is visible; saying why is this
      // surface's half of it.
      if (await widget.session.setVoiceBoost(to)) {
        asked.settled(_effects, subject);
      } else {
        asked.failed(
          l10n.playerVoiceBoostFailed,
          about: NotificationKind.playback,
          location: asked.location,
          channel: _effects,
          subject: subject,
          name: switch (widget.session.item) {
            EpisodeSummary(:final artist, :final album) => artist ?? album,
            ItemSummary(:final title) => title,
          },
        );
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    return ValueListenableBuilder<bool>(
      valueListenable: widget.session.voiceBoost,
      builder: (context, enabled, _) => WaxPill(
        semanticsId: SemanticsIds.playerVoiceBoost,
        label: context.l10n.playerVoiceBoost,
        text: context.l10n.playerVoiceBoost,
        selected: enabled,
        busy: _busy,
        onPressed: () => unawaited(_toggle(!enabled)),
      ),
    );
  }
}

/// How tall the spoken-word panel is on this window: a fifth of it,
/// capped so the transport keeps its room. Null where it does not fit at
/// all, the same rule the hero follows.
double? spokenRegionExtent(BuildContext context) {
  final extent = math.min(200.0, MediaQuery.sizeOf(context).height * 0.22);
  return extent < 100 ? null : extent;
}

/// The panel's room, held while the session resolves.
class SpokenRegionReserve extends StatelessWidget {
  const SpokenRegionReserve({super.key});

  @override
  Widget build(BuildContext context) => SizedBox(
    width: double.infinity,
    height: spokenRegionExtent(context) ?? 0,
  );
}

/// The bottom region of a spoken-word player: what the episode or book
/// says about itself, under the transport, in [spokenRegionExtent]
/// whatever it holds, so nothing above moves as it loads.
class SpokenBottomRegion extends ConsumerStatefulWidget {
  const SpokenBottomRegion({
    required this.session,
    required this.position,
    super.key,
  });

  final PlaybackSession session;
  final ValueListenable<Duration> position;

  @override
  ConsumerState<SpokenBottomRegion> createState() => _SpokenBottomRegionState();
}

class _SpokenBottomRegionState extends ConsumerState<SpokenBottomRegion> {
  String? _region;

  ItemSummary get _item => widget.session.item;
  bool get _isBook => _item.mediaType == MediaType.audiobook;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    // Watched on a window too short for the panel as well: the sleep
    // sheet's chapter row reads the same detail, which would otherwise be
    // fetched again on every open.
    final detail = _isBook ? null : ref.watch(episodeDetailProvider(_item.pid));
    final extent = spokenRegionExtent(context);
    if (extent == null) return const SizedBox.shrink();
    // Held through the first read, so the column above does not jump
    // under a press when the episode lands.
    if (detail != null && !detail.hasValue && !detail.hasError) {
      return SizedBox(width: double.infinity, height: extent);
    }

    final regions = _regions();
    if (regions.isEmpty) return const SizedBox.shrink();
    final selected = regions.any((r) => r.name == _region)
        ? _region!
        : regions.first.name;

    return DecoratedBox(
      decoration: BoxDecoration(
        color: colors.veil,
        borderRadius: WaxRadius.sheetTop,
        border: Border(top: BorderSide(color: colors.hairline)),
      ),
      child: SizedBox(
        width: double.infinity,
        height: extent,
        child: Column(
          children: <Widget>[
            if (regions.length > 1)
              Padding(
                padding: const EdgeInsets.only(top: WaxSpace.s8),
                child: FilterChipRow(
                  padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s16),
                  chips: <WaxFilterChip>[
                    for (final region in regions)
                      WaxFilterChip(
                        name: region.name,
                        label: region.label,
                        semanticsId: SemanticsIds.playerRegion(region.name),
                      ),
                  ],
                  selected: selected,
                  onSelect: (name) => setState(() => _region = name),
                ),
              ),
            Expanded(
              child: regions
                  .firstWhere((r) => r.name == selected)
                  .build(context),
            ),
          ],
        ),
      ),
    );
  }

  List<_Region> _regions() {
    final l10n = context.l10n;
    if (_isBook) {
      final book = widget.session.book;
      if (book == null || book.chapters.isEmpty) return const <_Region>[];
      return <_Region>[
        _Region(
          'chapters',
          l10n.playerRegionChapters,
          (context) => _ChapterList(
            session: widget.session,
            position: widget.position,
            chapters: book.chapters,
            parts: book.parts,
            totalMs: book.durationMs,
          ),
        ),
      ];
    }
    final episode = ref.watch(episodeDetailProvider(_item.pid)).value;
    if (episode == null) return const <_Region>[];
    return <_Region>[
      if (episode.chapters.isNotEmpty)
        _Region(
          'chapters',
          l10n.playerRegionChapters,
          (context) => _ChapterList(
            session: widget.session,
            position: widget.position,
            chapters: episode.chapters,
            parts: const <BookPart>[],
            totalMs: episode.durationMs,
          ),
        ),
      if (episode.descriptionHtml?.isNotEmpty ?? false)
        _Region(
          'notes',
          l10n.playerRegionNotes,
          (context) => SingleChildScrollView(
            padding: const EdgeInsets.fromLTRB(
              WaxSpace.s16,
              WaxSpace.s8,
              WaxSpace.s16,
              WaxSpace.s16,
            ),
            child: ShowNotesView(
              html: episode.descriptionHtml!,
              onOpenLink: ref.read(urlOpenerProvider).open,
            ),
          ),
        ),
      if (episode.hasTranscript)
        _Region(
          'transcript',
          l10n.playerRegionTranscript,
          (context) => _TranscriptRegion(
            session: widget.session,
            position: widget.position,
          ),
        ),
    ];
  }
}

class _Region {
  const _Region(this.name, this.label, this.build);

  final String name;
  final String label;
  final Widget Function(BuildContext context) build;
}

/// Chapters on whatever timeline they belong to, with the one playing
/// marked and part boundaries drawn where a book has several files.
class _ChapterList extends StatelessWidget {
  const _ChapterList({
    required this.session,
    required this.position,
    required this.chapters,
    required this.parts,
    required this.totalMs,
  });

  final PlaybackSession session;
  final ValueListenable<Duration> position;
  final List<ChapterMark> chapters;
  final List<BookPart> parts;
  final int totalMs;

  /// Which parts each chapter opens, by chapter index.
  ///
  /// Chapters and file boundaries rarely line up to the millisecond -
  /// a book's chapters are as often derived as authored - so the
  /// chapter that opens a part is the first one at or after its start
  /// rather than one landing exactly on it. Part one opens the book and
  /// needs no line, and a single-file book has no boundaries at all.
  ///
  /// Built once per draw rather than asked per row: the row builder runs
  /// on every scroll, and a search over every part crossed with a search
  /// over every chapter is thousands of comparisons per row on a book
  /// with three hundred of them. A list per chapter rather than one
  /// part, because a part that contains no chapter start at all shares
  /// its opener with the part before it, and the header it would
  /// otherwise never get is the one that says a file boundary passed.
  Map<int, List<int>> _partHeaders() {
    final headers = <int, List<int>>{};
    if (parts.length < 2 || chapters.isEmpty) return headers;
    for (var i = 1; i < parts.length; i++) {
      final part = parts[i];
      var opener = -1;
      for (var c = 0; c < chapters.length; c++) {
        final start = chapters[c].startMs;
        if (start < part.startMs) continue;
        if (opener < 0 || start < chapters[opener].startMs) opener = c;
      }
      if (opener < 0) continue;
      (headers[opener] ??= <int>[]).add(part.index);
    }
    return headers;
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final headers = _partHeaders();
    return Semantics(
      identifier: SemanticsIds.playerChapters,
      container: true,
      explicitChildNodes: true,
      label: context.l10n.playerChapters,
      // On chapter changes, not on position ticks: the highlight moves
      // once every few minutes and the position moves several times a
      // second, and rebuilding a list for the second is the most
      // repeated frame work a book player could do.
      child: WhenChanged<ChapterMark?>(
        listenable: position,
        select: (at) => chapterAt(chapters, at),
        builder: (context, current) {
          return ListView.builder(
            padding: const EdgeInsets.only(bottom: WaxSpace.s8),
            itemCount: chapters.length,
            itemBuilder: (context, index) {
              final chapter = chapters[index];
              final playing = current?.index == chapter.index;
              final l10n = context.l10n;
              return Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: <Widget>[
                  for (final part in headers[index] ?? const <int>[])
                    Padding(
                      padding: const EdgeInsets.fromLTRB(
                        WaxSpace.s16,
                        WaxSpace.s8,
                        WaxSpace.s16,
                        WaxSpace.s4,
                      ),
                      child: Text(
                        context.l10n.playerPart(part + 1),
                        style: WaxType.overline.copyWith(
                          color: colors.textTertiary,
                        ),
                      ),
                    ),
                  WaxInkTappable(
                    semanticsId: SemanticsIds.playerChapter(chapter.index),
                    label: playing
                        ? l10n.playerChapterPlaying(chapterTitle(l10n, chapter))
                        : chapterTitle(l10n, chapter),
                    selected: playing,
                    onPressed: () => unawaited(
                      session.seek(Duration(milliseconds: chapter.startMs)),
                    ),
                    child: Padding(
                      padding: const EdgeInsets.symmetric(
                        horizontal: WaxSpace.s16,
                        vertical: WaxSpace.s8,
                      ),
                      child: Row(
                        children: <Widget>[
                          Text(
                            formatTimecode(
                              Duration(milliseconds: chapter.startMs),
                            ),
                            style: WaxType.monoTime.copyWith(
                              color: colors.textTertiary,
                            ),
                          ),
                          const SizedBox(width: WaxSpace.s12),
                          Expanded(
                            child: Text(
                              chapterTitle(l10n, chapter),
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: WaxType.body.copyWith(
                                color: playing
                                    ? colors.accent
                                    : colors.textPrimary,
                              ),
                            ),
                          ),
                        ],
                      ),
                    ),
                  ),
                ],
              );
            },
          );
        },
      ),
    );
  }
}

/// The transcript, following playback until somebody scrolls.
class _TranscriptRegion extends ConsumerStatefulWidget {
  const _TranscriptRegion({required this.session, required this.position});

  final PlaybackSession session;
  final ValueListenable<Duration> position;

  @override
  ConsumerState<_TranscriptRegion> createState() => _TranscriptRegionState();
}

class _TranscriptRegionState extends ConsumerState<_TranscriptRegion> {
  late final Future<List<LyricLine>> _loading = ref
      .read(repositoryProvider)
      .getEpisodeTranscript(widget.session.item.pid)
      .then(_asLines);

  /// The cues as the lyrics view draws them.
  ///
  /// A transcript and a lyric sheet are the same surface: timed lines
  /// that follow a playhead, tap to seek, following handed over on a
  /// scroll and offered back by a button. This region was a hand-written
  /// copy of that, and the two had already drifted - the lyrics view
  /// scrolls to the line when the button is pressed and this one only
  /// flipped the flag. One component draws both now, and the speaker is
  /// folded into the line, which is how it read before.
  ///
  /// Mapped once into a future rather than per build, because the view
  /// resets a reader's scroll when it is handed a different list.
  static List<LyricLine> _asLines(Transcript transcript) => <LyricLine>[
    for (final cue in transcript.cues)
      LyricLine(
        at: Duration(milliseconds: cue.startMs),
        text: cue.speaker == null ? cue.text : '${cue.speaker}: ${cue.text}',
      ),
  ];

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return FutureBuilder<List<LyricLine>>(
      future: _loading,
      builder: (context, snapshot) {
        if (snapshot.hasError) {
          final error = snapshot.error;
          return Padding(
            padding: const EdgeInsets.all(WaxSpace.s16),
            child: Text(
              error is WaxDeckApiException
                  ? explainError(context.l10n, error)
                  : context.l10n.playerTranscriptError,
              style: WaxType.caption.copyWith(color: colors.textTertiary),
            ),
          );
        }
        final lines = snapshot.data;
        if (lines == null) {
          return const SkeletonShapes(shape: SkeletonShape.list, count: 4);
        }
        return LyricsView(
          position: widget.position,
          lines: lines,
          onSeek: (at) => unawaited(widget.session.seek(at)),
          lineSemanticsId: SemanticsIds.transcriptCue,
          followSemanticsId: SemanticsIds.transcriptFollow,
        );
      },
    );
  }
}
