import 'package:flutter/foundation.dart' show ValueListenable, listEquals;
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/art_source_label.dart';
import '../l10n/l10n.dart';
import '../shell/semantics_ids.dart';
import '../shell/sheet_list.dart';
import 'field_lock_button.dart';
import 'field_source_chip.dart';
import 'genre_edit.dart';
import 'item_provenance.dart';
import 'metadata_controller.dart';
import 'tags_owed.dart';

/// The editor's shared form layer: the staged-edit model and the typed
/// rows drawn from it. The item editor owns one draft today; the
/// release workbench mounts the same layer over its selection when it
/// lands.
///
/// Everything here stages. The one save bar commits the whole draft,
/// so no section carries a write button of its own, and a change is
/// dirty state the bar counts rather than a request already sent.

/// The reserved tag keys that read as what an item is: their refusal
/// says what the item in the editor can do instead, which depends on
/// what it already is.
const _kindTagKeys = {'NARRATOR', 'MEDIATYPE'};

/// What one editable field is called in the reader's language.
///
/// The vocabulary arrives from the server as wire keys - `album_artist`,
/// `track_no` - which were only ever an accessible name until the field
/// began drawing its label. A lookup rather than an enum because the
/// server owns the list, and the key itself is the fallback: a field a
/// later server adds draws its own name rather than nothing, and
/// translating it is one line here.
String metadataFieldLabel(AppLocalizations l10n, String name) => switch (name) {
  'title' => l10n.metadataFieldTitle,
  'title_sort' => l10n.metadataFieldTitleSort,
  'artist' => l10n.metadataFieldArtist,
  'album_artist' => l10n.metadataFieldAlbumArtist,
  'album' => l10n.metadataFieldAlbum,
  'album_sort' => l10n.metadataFieldAlbumSort,
  'composer' => l10n.metadataFieldComposer,
  'composer_sort' => l10n.metadataFieldComposerSort,
  'comment' => l10n.metadataFieldComment,
  'genre' => l10n.metadataFieldGenre,
  'year' => l10n.metadataFieldYear,
  'track_no' => l10n.metadataFieldTrackNo,
  'track_total' => l10n.metadataFieldTrackTotal,
  'disc_no' => l10n.metadataFieldDiscNo,
  'disc_total' => l10n.metadataFieldDiscTotal,
  'media' => l10n.metadataFieldMedia,
  'bpm' => l10n.metadataFieldBpm,
  'isrc' => l10n.metadataFieldIsrc,
  'mbid' => l10n.metadataFieldMbid,
  'compilation' => l10n.metadataFieldCompilation,
  'author' => l10n.metadataFieldAuthor,
  'author_sort' => l10n.metadataFieldAuthorSort,
  'narrator' => l10n.metadataFieldNarrator,
  'series' => l10n.metadataFieldSeries,
  'subtitle' => l10n.metadataFieldSubtitle,
  'asin' => l10n.metadataFieldAsin,
  'isbn' => l10n.metadataFieldIsbn,
  'publisher' => l10n.metadataFieldPublisher,
  'edition' => l10n.metadataFieldEdition,
  'description' => l10n.metadataFieldDescription,
  'pinned' => l10n.metadataFieldPinned,
  'season' => l10n.metadataFieldSeason,
  'episode_no' => l10n.metadataFieldEpisodeNo,
  'episode_type' => l10n.metadataFieldEpisodeType,
  'explicit' => l10n.metadataFieldExplicit,
  'link' => l10n.metadataFieldLink,
  _ => name,
};

/// What one credit role is called, with the same fallback rule as
/// [metadataFieldLabel]: the server owns the vocabulary, and an unknown
/// role draws its wire name rather than nothing.
String metadataRoleLabel(AppLocalizations l10n, String role) => switch (role) {
  'artist' => l10n.metadataFieldArtist,
  'composer' => l10n.metadataRoleComposer,
  'lyricist' => l10n.metadataRoleLyricist,
  'conductor' => l10n.metadataRoleConductor,
  'performer' => l10n.metadataRolePerformer,
  'remixer' => l10n.metadataRoleRemixer,
  'producer' => l10n.metadataRoleProducer,
  'engineer' => l10n.metadataRoleEngineer,
  'mixer' => l10n.metadataRoleMixer,
  'arranger' => l10n.metadataRoleArranger,
  'writer' => l10n.metadataRoleWriter,
  'djmixer' => l10n.metadataRoleDjmixer,
  'author' => l10n.metadataRoleAuthor,
  'narrator' => l10n.metadataRoleNarrator,
  'translator' => l10n.metadataRoleTranslator,
  'editor' => l10n.metadataRoleEditor,
  _ => role,
};

/// The most items one `bulkEditMetadata` batch takes, mirroring the
/// server's own refusal; the copy that states it lives in
/// `metadataBulkLockNote`.
const metadataBulkEditCap = 1000;

/// The one field a genres control stages.
const _genresField = 'genre';

/// How one field is edited. The wire carries every value as a string;
/// the type says what control stands in front of that string.
enum MetadataFieldType { text, count, toggle, genres, choice }

/// The type of [name] on an item of [kind]: a song is explicit, clean or
/// neither, where an episode's feed says yes or no.
MetadataFieldType metadataFieldType(String name, MediaType kind) =>
    switch (name) {
      'year' ||
      'track_no' ||
      'track_total' ||
      'disc_no' ||
      'disc_total' ||
      'bpm' ||
      'season' ||
      'episode_no' => MetadataFieldType.count,
      'explicit' when kind != MediaType.podcast => MetadataFieldType.choice,
      'compilation' || 'explicit' || 'pinned' => MetadataFieldType.toggle,
      _genresField => MetadataFieldType.genres,
      'episode_type' => MetadataFieldType.choice,
      _ => MetadataFieldType.text,
    };

/// The closed vocabulary behind a choice field, with the value an empty
/// store means first. The server refuses anything else
/// (`episode_type must be full|trailer|bonus`), so a free text box here
/// was a refusal of the whole unified save waiting to be typed.
List<String> metadataChoiceOptions(String name) => switch (name) {
  'episode_type' => const ['full', 'trailer', 'bonus'],
  'explicit' => const ['', 'explicit', 'clean'],
  _ => const [],
};

/// What one choice value is called. The values are the server's own
/// vocabulary; unknowns draw themselves, like the field labels do.
String metadataChoiceLabel(AppLocalizations l10n, String value) =>
    switch (value) {
      'full' => l10n.metadataEpisodeTypeFull,
      'trailer' => l10n.metadataEpisodeTypeTrailer,
      'bonus' => l10n.metadataEpisodeTypeBonus,
      'explicit' => l10n.podcastExplicit,
      'clean' => l10n.metadataAdvisoryClean,
      '' => l10n.metadataAdvisoryUnmarked,
      _ => value,
    };

/// Reads a stored choice value, folding absence onto the default the
/// server folds an empty value onto.
String metadataWireChoice(String name, String? stored) {
  final value = (stored ?? '').trim();
  return value.isEmpty ? metadataChoiceOptions(name).first : value;
}

/// Reads a stored boolean field the way the catalog writes one. The
/// vocabulary mirrors the server's own parse; absent is false, which is
/// what the server means by omitting the field.
bool metadataWireBool(String? value) =>
    switch ((value ?? '').trim().toLowerCase()) {
      '1' || 'true' || 'yes' || 'on' || 'y' || 't' => true,
      _ => false,
    };

/// Splits a stored genre display string the way the catalog splits a
/// genre tag, dropping duplicates case-insensitively.
List<String> splitMetadataGenres(String raw) {
  final out = <String>[];
  final seen = <String>{};
  for (final part in raw.split(RegExp(r'[;/\\]'))) {
    final name = part.trim();
    if (name.isEmpty || !seen.add(name.toLowerCase())) continue;
    out.add(name);
  }
  return out;
}

/// Joins staged genres back into the wire's display string. The
/// semicolon is one of the separators the catalog splits on, so the
/// value round-trips.
String joinMetadataGenres(List<String> genres) => genres.join('; ');

/// The catalog canonicalizes tag keys (trimmed, ASCII uppercased)
/// before storing them, so the client stages the canonical form: a key
/// staged as typed would never match the stored row it comes back as,
/// and the draft would offer the same write for ever.
String canonicalMetadataTagKey(String key) => key.trim().toUpperCase();

/// One timed-lyrics stamp, as the preview and the wire split decide it.
final metadataLrcStamp = RegExp(r'^\s*\[(\d+):(\d+(?:\.\d+)?)\]\s*(.*)$');

/// Whether lyrics text carries any timed line. Timed text goes to the
/// server as LRC; plain text must go as plain, because the LRC parser
/// drops unstamped lines and then refuses the empty result.
bool metadataLyricsTimed(String text) =>
    text.split('\n').any(metadataLrcStamp.hasMatch);

bool _sameList(List<String> a, List<String> b) {
  if (a.length != b.length) return false;
  for (var i = 0; i < a.length; i++) {
    if (a[i] != b[i]) return false;
  }
  return true;
}

/// Everything the draft would write, measured against what is stored.
/// The save bar counts it and the controller commits it.
class MetadataChanges {
  const MetadataChanges({
    this.fields = const {},
    this.credits = const {},
    this.lyrics,
    this.clearLyrics = false,
    this.tagSets = const {},
    this.tagRemoves = const [],
    this.unofficial,
    this.chapters,
    this.trim,
  });

  /// Scalar fields, serialized for the wire (a toggle as `true`/`false`,
  /// the genres joined).
  final Map<String, String> fields;

  /// Credit roles whose name list changed; an empty list clears the role.
  final Map<String, List<String>> credits;

  /// Replacement lyrics, or null when they did not change.
  final String? lyrics;

  /// Whether the stored lyrics are removed (the field was emptied).
  final bool clearLyrics;

  final Map<String, List<String>> tagSets;
  final List<String> tagRemoves;

  /// The new release status, or null when it did not change.
  final bool? unofficial;

  /// The replacement chapter list, or null when it did not change. An
  /// empty list restores the file's own chapters - that is the
  /// endpoint's contract, not a quirk of this form.
  final List<ChapterMark>? chapters;

  /// The new start and end, or null when they did not change.
  final TrimRange? trim;

  int get count =>
      fields.length +
      credits.length +
      (lyrics != null || clearLyrics ? 1 : 0) +
      tagSets.length +
      tagRemoves.length +
      (unofficial != null ? 1 : 0) +
      (chapters != null ? 1 : 0) +
      (trim != null ? 1 : 0);

  bool get isEmpty => count == 0;

  /// The fields these write whose locks can refuse them. The unofficial mark
  /// and taking lyrics or a tag off pass a lock, and the start and end have
  /// none.
  List<String> get lockFields => [
    ...fields.keys,
    for (final role in credits.keys) 'credit.$role',
    if (lyrics != null) 'lyrics',
    for (final key in tagSets.keys) 'tag.$key',
    if (chapters != null) 'chapters',
  ];

  /// Whether [sent] holds every one of these as it is here.
  bool isWithin(MetadataChanges sent) {
    bool lists(Map<String, List<String>> mine, Map<String, List<String>> its) =>
        mine.entries.every((e) => listEquals(e.value, its[e.key]));
    bool same(ChapterMark a, ChapterMark b) =>
        a.title == b.title && a.startMs == b.startMs && a.endMs == b.endMs;
    final (mine, its) = (chapters, sent.chapters);
    return fields.entries.every((e) => sent.fields[e.key] == e.value) &&
        lists(credits, sent.credits) &&
        lists(tagSets, sent.tagSets) &&
        tagRemoves.every(sent.tagRemoves.contains) &&
        (lyrics == null || lyrics == sent.lyrics) &&
        (!clearLyrics || sent.clearLyrics) &&
        (unofficial == null || unofficial == sent.unofficial) &&
        (trim == null || trim == sent.trim) &&
        (mine == null ||
            its != null &&
                mine.length == its.length &&
                mine.indexed.every((e) => same(e.$2, its[e.$1])));
  }
}

/// Where in its file a track starts and ends, in milliseconds of the file.
/// An end of 0 is the file's, as the server takes one.
typedef TrimRange = ({int startMs, int endMs});

/// What keeps a typed start and end from being saved.
enum TrimFault {
  /// A time that does not parse.
  unread,

  /// An end that is not past the start.
  empty,

  /// A start or an end past the end of the file.
  outside,
}

/// Whether [metadata] is a track that takes a start and an end: music with a
/// file of its own, whose length is known.
bool takesTrim(ItemMetadata metadata) =>
    metadata.mediaType == MediaType.music &&
    !metadata.virtualTrack &&
    (metadata.fileDurationMs ?? 0) > 0;

/// The trim [metadata] holds, its end 0 where that is the file's.
TrimRange _storedTrim(ItemMetadata metadata) => switch (metadata.trim) {
  final trim? => (
    startMs: trim.startMs,
    endMs: trim.endMs == metadata.fileDurationMs ? 0 : trim.endMs,
  ),
  null => (startMs: 0, endMs: 0),
};

/// One staged chapter row: a title and a start on the book timeline.
///
/// [storedStartMs] keeps the seeded value at full precision: the
/// visible stamp is whole seconds, so re-parsing an untouched row
/// would floor a millisecond start and read as an edit nobody made.
/// [storedEndMs] rides along so an untouched row keeps its stored end -
/// a gap between chapters, or a closed final chapter - instead of
/// having the save re-derive it.
class MetadataChapterRow {
  MetadataChapterRow._({
    required this.id,
    required String title,
    required this.storedStartMs,
    required this.storedEndMs,
  }) : _seededTitle = title,
       _seededStartText = storedStartMs == null
           ? ''
           : formatTimecode(Duration(milliseconds: storedStartMs)),
       titleController = TextEditingController(text: title) {
    startController = TextEditingController(text: _seededStartText);
  }

  /// Stable identity across removes and rebuilds, for the row widgets'
  /// keys.
  final int id;

  final TextEditingController titleController;
  late final TextEditingController startController;
  int? storedStartMs;
  int? storedEndMs;
  String _seededTitle;
  String _seededStartText;

  /// The row's start in milliseconds, or null while the typed stamp
  /// does not parse.
  int? get startMs {
    if (storedStartMs != null && startController.text == _seededStartText) {
      return storedStartMs;
    }
    return parseTimecodeMs(startController.text);
  }

  /// Whether the row still holds exactly what it was seeded with, which
  /// is what lets a refetch reseed the list (the text fields' own
  /// untouched rule).
  bool get _untouched =>
      titleController.text == _seededTitle &&
      startController.text == _seededStartText;

  /// Re-seeds the row to a chapter a save sent, so only what is typed
  /// after the send differs from its baseline.
  void _seedTo(ChapterMark sent) {
    _seededTitle = sent.title ?? '';
    storedStartMs = sent.startMs;
    storedEndMs = sent.endMs;
    if (parseTimecodeMs(startController.text) != sent.startMs) {
      _seededStartText = formatTimecode(Duration(milliseconds: sent.startMs));
    } else {
      _seededStartText = startController.text;
    }
  }

  void _dispose() {
    titleController.dispose();
    startController.dispose();
  }
}

/// Hoisted like [metadataLrcStamp]: the parse runs per keystroke.
final _timecodeStamp = RegExp(r'^(?:(\d+):)?(?:(\d+):)?(\d+(?:\.\d+)?)$');

/// Parses a typed `h:mm:ss` / `m:ss` / plain-seconds stamp to
/// milliseconds; null when it does not parse. The seconds may carry a
/// fraction. Everything is tryParse-and-bounds: this runs from build,
/// where a held key or a pasted numeric id must read as "does not
/// parse", never throw (a 20-digit int overflows the parse, a 400-digit
/// double parses to infinity and round() throws on it).
int? parseTimecodeMs(String text) {
  final match = _timecodeStamp.firstMatch(text.trim());
  if (match == null) return null;
  final first = match.group(1);
  final second = match.group(2);
  var seconds = double.tryParse(match.group(3)!);
  if (seconds == null) return null;
  if (first != null && second != null) {
    final hours = int.tryParse(first);
    final minutes = int.tryParse(second);
    if (hours == null || minutes == null) return null;
    seconds += hours * 3600 + minutes * 60;
  } else if (first != null) {
    final minutes = int.tryParse(first);
    if (minutes == null) return null;
    seconds += minutes * 60;
  }
  if (!seconds.isFinite || seconds >= 1e12) return null;
  return (seconds * 1000).round();
}

/// [formatTimecode] of [ms] with the fraction of its second kept
/// ("0:12.34"), which [parseTimecodeMs] reads back to the millisecond.
String formatTimecodeMs(int ms) {
  final whole = formatTimecode(Duration(milliseconds: ms));
  final rest = ms % 1000;
  if (rest == 0) return whole;
  final digits = '$rest'.padLeft(3, '0').replaceFirst(RegExp(r'0+$'), '');
  return '$whole.$digits';
}

/// The draft's parts that are not one field: each announces its own
/// changes, so a section listens to its part rather than to the form.
enum MetadataPart { credits, tags, chapters, unofficial, trim }

/// A listenable the draft pings by hand.
class _Ping extends ChangeNotifier {
  void ping() => notifyListeners();
}

/// How many changes the draft holds, readable at build and announced
/// only when the number moves.
class _ChangeCount extends ChangeNotifier implements ValueListenable<int> {
  var _value = 0;

  @override
  int get value => _value;

  void update(int value, {required bool notify}) {
    if (value == _value) return;
    _value = value;
    if (notify) notifyListeners();
  }
}

/// The staged edits behind the form: what has been typed, toggled, and
/// picked but not yet saved.
///
/// Every part keeps the same three-way rule the text fields always had:
/// what is staged, what it was seeded with from the server, and what the
/// server holds now. Staged equal to seeded means nobody touched it, so
/// a refetch may adopt the fresh value; staged different from seeded is
/// the user's and outranks the refetch. After a save the refetch echoes
/// what was written, staged and stored agree again, and the draft reads
/// clean without anything being reset by hand.
///
/// A change reaches only what shows it. Each field row listens to its own
/// field ([fieldListenable]), the credits, tags, chapters, release status
/// and trim to their [MetadataPart], and the save bar to [changeCount], so a
/// keystroke rebuilds its row and the bar rather than the form.
class MetadataDraft {
  final _controllers = <String, TextEditingController>{};
  final _seeded = <String, String>{};
  final _toggles = <String, bool>{};
  final _seededToggles = <String, bool>{};
  final _choices = <String, String>{};
  final _seededChoices = <String, String>{};
  List<String>? _genres;
  List<String> _seededGenres = const [];
  final _credits = <String, List<String>>{};
  final _seededCredits = <String, List<String>>{};
  final lyrics = TextEditingController();
  var _lyricsSeeded = false;
  String _seededLyrics = '';
  bool? _unofficial;
  bool _seededUnofficial = false;
  final _tagSets = <String, List<String>>{};
  final _tagRemoves = <String>{};
  List<MetadataChapterRow>? _chapterRows;

  /// The typed start and end. An empty start is the file's, and so is an
  /// empty end.
  final trimStart = TextEditingController();
  final trimEnd = TextEditingController();

  /// What they were seeded with, null until [seedTrim].
  TrimRange? _seededTrim;

  /// Rows taken out of the staged list whose controllers may still be
  /// mounted this frame: disposing immediately would trip the field's
  /// own detach. They are disposed with the draft instead.
  final _retiredChapterRows = <MetadataChapterRow>[];
  var _nextChapterRowId = 0;

  final _topics = <Object, _Ping>{};
  final _count = _ChangeCount();
  final _edits = _Ping();
  MetadataEditorState? _state;

  /// Set while [adopt] rewrites controllers, so the count is measured
  /// once at its end rather than against a half-adopted draft.
  var _adopting = false;

  /// Whether a row was added or removed since the rows seeded - the
  /// structural half of the untouched rule, which the per-row text
  /// comparison cannot see.
  var _chapterStructureTouched = false;

  /// Fires when [field] changes: its text, toggle, choice or genres.
  Listenable fieldListenable(String field) => _topic(field);

  /// Fires when [part] changes.
  Listenable partListenable(MetadataPart part) => _topic(part);

  /// The number of staged changes against the state last attached or
  /// adopted. It moves only when the count does, so the save bar and the
  /// kind buttons are left alone by a keystroke that stays inside a
  /// field already counted.
  ValueListenable<int> get changeCount => _count;

  /// Fires at every edit, also one inside a field already counted.
  Listenable get edits => _edits;

  _Ping _topic(Object key) => _topics.putIfAbsent(key, _Ping.new);

  /// Measures the draft against [state] from build, where nothing may be
  /// notified: what listens is built after this and reads the new count.
  void attach(MetadataEditorState state) {
    _state = state;
    _refreshCount(notify: false);
  }

  void _refreshCount({bool notify = true}) {
    final state = _state;
    _count.update(state == null ? 0 : changes(state).count, notify: notify);
  }

  /// Tells whatever shows [topic] that it changed, and the save bar if
  /// the count moved.
  void _announce(Object? topic) {
    if (topic != null) _topics[topic]?.ping();
    if (_adopting) return;
    _refreshCount();
    _edits.ping();
  }

  /// A listener for [controller] that announces only a change of text:
  /// a controller also notifies for a caret move or a composing change,
  /// none of which alters what is staged.
  VoidCallback _onText(TextEditingController controller, Object? topic) {
    var last = controller.text;
    return () {
      if (controller.text == last) return;
      last = controller.text;
      _announce(topic);
    };
  }

  void dispose() {
    for (final controller in _controllers.values) {
      controller.dispose();
    }
    lyrics.dispose();
    trimStart.dispose();
    trimEnd.dispose();
    for (final row in <MetadataChapterRow>[
      ..._chapterRows ?? const [],
      ..._retiredChapterRows,
    ]) {
      row._dispose();
    }
    // Cleared so a drain still scheduled by _retireChapterRows finds
    // nothing to dispose twice.
    _retiredChapterRows.clear();
    _chapterRows = null;
    for (final topic in _topics.values) {
      topic.dispose();
    }
    _count.dispose();
  }

  /// The controller for a text or count field, seeded on first sight.
  TextEditingController controllerFor(String field, String initial) {
    return _controllers.putIfAbsent(field, () {
      _seeded[field] = initial;
      final controller = TextEditingController(text: initial);
      // Recompute the row's dirtiness (and the save bar) as the user types.
      controller.addListener(_onText(controller, field));
      return controller;
    });
  }

  bool toggleValue(String field, String? stored) {
    final value = metadataWireBool(stored);
    _seededToggles.putIfAbsent(field, () => value);
    return _toggles.putIfAbsent(field, () => value);
  }

  void setToggle(String field, {required bool value}) {
    _toggles[field] = value;
    _announce(field);
  }

  String choiceValue(String field, String? stored) {
    final value = metadataWireChoice(field, stored);
    _seededChoices.putIfAbsent(field, () => value);
    return _choices.putIfAbsent(field, () => value);
  }

  void setChoice(String field, String value) {
    _choices[field] = value;
    _announce(field);
  }

  List<String> genresValue(String? stored) {
    if (_genres == null) {
      _seededGenres = splitMetadataGenres(stored ?? '');
      _genres = List.of(_seededGenres);
    }
    return _genres!;
  }

  void setGenres(List<String> genres) {
    _genres = List.of(genres);
    _announce(_genresField);
  }

  void removeGenre(String name) {
    _genres?.remove(name);
    _announce(_genresField);
  }

  /// The staged names for one role, seeded from what is stored.
  List<String> creditNames(String role, List<String> stored) {
    _seededCredits.putIfAbsent(role, () => List.of(stored));
    return _credits.putIfAbsent(role, () => List.of(stored));
  }

  void addCredits(String role, List<String> stored, Iterable<String> names) {
    final list = creditNames(role, stored);
    for (final name in names) {
      if (name.isNotEmpty && !list.contains(name)) list.add(name);
    }
    _announce(MetadataPart.credits);
  }

  void removeCredit(String role, String name) {
    _credits[role]?.remove(name);
    _announce(MetadataPart.credits);
  }

  String lyricsValue(String stored) {
    if (!_lyricsSeeded) {
      _lyricsSeeded = true;
      _seededLyrics = stored;
      lyrics.text = stored;
      // The preview listens to the field itself; only the count follows.
      lyrics.addListener(_onText(lyrics, null));
    }
    return lyrics.text;
  }

  bool unofficialValue({required bool stored}) {
    // Seeded once here; only [adopt] re-seeds after that. Re-seeding on
    // every build read the not-yet-refreshed store during a save and
    // let the refetch overwrite a flip made while it was in flight.
    if (_unofficial == null) {
      _unofficial = stored;
      _seededUnofficial = stored;
    }
    return _unofficial!;
  }

  void setUnofficial({required bool value}) {
    _unofficial = value;
    _announce(MetadataPart.unofficial);
  }

  /// Fills the two times with what [stored] holds, on first sight.
  void seedTrim(ItemMetadata stored) {
    if (_seededTrim != null) return;
    _writeTrim(_storedTrim(stored));
    for (final controller in [trimStart, trimEnd]) {
      controller.addListener(_onText(controller, MetadataPart.trim));
    }
  }

  void _writeTrim(TrimRange trim) {
    _seededTrim = trim;
    trimStart.text = formatTimecodeMs(trim.startMs);
    trimEnd.text = trim.endMs == 0 ? '' : formatTimecodeMs(trim.endMs);
  }

  /// The typed start and end, or null while one does not parse.
  TrimRange? get _typedTrim {
    int? read(TextEditingController field) =>
        field.text.trim().isEmpty ? 0 : parseTimecodeMs(field.text);
    final (start, end) = (read(trimStart), read(trimEnd));
    return start == null || end == null ? null : (startMs: start, endMs: end);
  }

  /// What keeps the typed times from being saved to [stored]'s track, or
  /// null for a pair that can be.
  TrimFault? trimFault(ItemMetadata stored) {
    final typed = _typedTrim;
    final length = stored.fileDurationMs ?? 0;
    return switch (typed) {
      null => TrimFault.unread,
      _ when typed.startMs >= length || typed.endMs > length =>
        TrimFault.outside,
      // A typed 0 reads as an end and not as the file's.
      _ when typed.endMs == 0 && trimEnd.text.trim().isEmpty => null,
      _ when typed.endMs <= typed.startMs => TrimFault.empty,
      _ => null,
    };
  }

  /// The stretch of the file the typed times keep, for a pair that can be
  /// saved; both its ends are given.
  TrimRange? trimWindow(ItemMetadata stored) {
    if (trimFault(stored) != null) return null;
    final typed = _typedTrim!;
    return typed.endMs == 0
        ? (startMs: typed.startMs, endMs: stored.fileDurationMs!)
        : typed;
  }

  /// Stages a start, or an end, at [ms] of the file.
  void setTrimStart(int ms) => trimStart.text = formatTimecodeMs(ms);

  void setTrimEnd(ItemMetadata stored, int ms) => trimEnd.text =
      ms >= (stored.fileDurationMs ?? 0) ? '' : formatTimecodeMs(ms);

  /// Stages the whole file.
  void clearTrim() {
    trimStart.text = formatTimecodeMs(0);
    trimEnd.clear();
  }

  TrimRange? _trimChange(ItemMetadata stored) {
    if (_seededTrim == null) return null;
    final window = trimWindow(stored);
    if (window == null) return null;
    final staged = (
      startMs: window.startMs,
      endMs: window.endMs == stored.fileDurationMs ? 0 : window.endMs,
    );
    return staged == _storedTrim(stored) ? null : staged;
  }

  bool tagRemovalStaged(String key) => _tagRemoves.contains(key);

  List<String>? tagSetStaged(String key) => _tagSets[key];

  /// The staged-but-unstored tags, for the rows the stored list lacks.
  Iterable<MapEntry<String, List<String>>> newTags(
    Iterable<String> storedKeys,
  ) {
    final stored = storedKeys.toSet();
    return _tagSets.entries.where((e) => !stored.contains(e.key));
  }

  void stageTag(String key, List<String> values) {
    // Canonical from the start, so the staged entry matches the stored
    // row the server echoes it back as.
    final canonical = canonicalMetadataTagKey(key);
    _tagSets[canonical] = List.of(values);
    _tagRemoves.remove(canonical);
    _announce(MetadataPart.tags);
  }

  void stageTagRemove(String key, {required bool stored}) {
    _tagSets.remove(key);
    if (stored) _tagRemoves.add(key);
    _announce(MetadataPart.tags);
  }

  void unstageTagRemove(String key) {
    _tagRemoves.remove(key);
    _announce(MetadataPart.tags);
  }

  MetadataChapterRow _newChapterRow({
    String title = '',
    int? startMs,
    int? endMs,
  }) {
    final row = MetadataChapterRow._(
      id: _nextChapterRowId++,
      title: title,
      storedStartMs: startMs,
      storedEndMs: endMs,
    );
    row.titleController.addListener(
      _onText(row.titleController, MetadataPart.chapters),
    );
    row.startController.addListener(
      _onText(row.startController, MetadataPart.chapters),
    );
    return row;
  }

  /// The staged chapter rows, seeded from what is stored on first
  /// sight. Once touched they are the user's until a save commits them
  /// ([markSaved] drops them so the refetched echo re-seeds).
  List<MetadataChapterRow> chapterRows(List<ChapterMark> stored) =>
      _chapterRows ??= [
        for (final mark in stored)
          _newChapterRow(
            title: mark.title ?? '',
            startMs: mark.startMs,
            endMs: mark.endMs,
          ),
      ];

  /// Hands retired rows to a post-frame drain: their controllers may
  /// still be mounted this frame, so disposing immediately would trip
  /// the fields' own detach - and never draining strands two
  /// controllers per chapter for the screen's life.
  void _retireChapterRows(Iterable<MetadataChapterRow> rows) {
    _retiredChapterRows.addAll(rows);
    WidgetsBinding.instance.addPostFrameCallback((_) {
      final retired = List.of(_retiredChapterRows);
      _retiredChapterRows.clear();
      for (final row in retired) {
        row._dispose();
      }
    });
  }

  void addChapterRow() {
    (_chapterRows ??= []).add(_newChapterRow());
    _chapterStructureTouched = true;
    _announce(MetadataPart.chapters);
  }

  void removeChapterRow(MetadataChapterRow row) {
    if (_chapterRows?.remove(row) ?? false) {
      _retireChapterRows([row]);
      _chapterStructureTouched = true;
      _announce(MetadataPart.chapters);
    }
  }

  /// Stages the empty list, which the endpoint reads as "restore the
  /// file's own chapters".
  void restoreEmbeddedChapters() {
    _retireChapterRows(_chapterRows ?? const []);
    _chapterRows = [];
    _chapterStructureTouched = true;
    _announce(MetadataPart.chapters);
  }

  /// The staged rows in playing order, which is the order the wire
  /// model indexes: a chapter typed at the end with a mid-book start is
  /// filed where it plays, not refused for the row it was typed in.
  /// Null while any start does not parse.
  List<MetadataChapterRow>? _orderedChapterRows() {
    final rows = _chapterRows;
    if (rows == null) return null;
    for (final row in rows) {
      final ms = row.startMs;
      if (ms == null || ms < 0) return null;
    }
    return List.of(rows)..sort((a, b) => a.startMs!.compareTo(b.startMs!));
  }

  /// Whether the staged rows can be written: every start parses and no
  /// two chapters start on the same instant. The section says so while
  /// this is false; the save quietly leaves chapters out rather than
  /// sending a list the server would refuse whole.
  bool get chapterRowsValid {
    if (_chapterRows == null) return true;
    final ordered = _orderedChapterRows();
    if (ordered == null) return false;
    for (var i = 1; i < ordered.length; i++) {
      if (ordered[i].startMs == ordered[i - 1].startMs) return false;
    }
    return true;
  }

  List<ChapterMark>? _chapterChanges(List<ChapterMark> stored) {
    if (_chapterRows == null || !chapterRowsValid) return null;
    final rows = _orderedChapterRows()!;
    final parsed = <({String title, int startMs})>[
      for (final row in rows)
        (title: row.titleController.text.trim(), startMs: row.startMs!),
    ];
    final current = <({String title, int startMs})>[
      for (final mark in stored)
        (title: (mark.title ?? '').trim(), startMs: mark.startMs),
    ];
    if (parsed.length == current.length) {
      var same = true;
      for (var i = 0; i < parsed.length; i++) {
        if (parsed[i] != current[i]) {
          same = false;
          break;
        }
      }
      if (same) return null;
    }
    // A row keeps its stored end while it still fits - a gap between
    // chapters and a closed final chapter are real stored data - and
    // only a new, moved, or no-longer-fitting row derives one: to the
    // next chapter's start, or open-ended at the tail.
    return <ChapterMark>[
      for (var i = 0; i < rows.length; i++)
        ChapterMark(
          index: i,
          title: parsed[i].title.isEmpty ? null : parsed[i].title,
          startMs: parsed[i].startMs,
          endMs: _chapterEndFor(rows, parsed, i),
        ),
    ];
  }

  static int? _chapterEndFor(
    List<MetadataChapterRow> rows,
    List<({String title, int startMs})> parsed,
    int i,
  ) {
    final next = i + 1 < parsed.length ? parsed[i + 1].startMs : null;
    final stored = rows[i].storedEndMs;
    if (stored != null &&
        stored > parsed[i].startMs &&
        (next == null || stored <= next)) {
      return stored;
    }
    return next;
  }

  /// Takes server-side changes into the parts nobody is editing.
  /// Without it a fetched title is invisible and reads as a local edit,
  /// so Save offers to write the stale text back over it.
  void adopt(MetadataEditorState state) {
    _state = state;
    _adopting = true;
    try {
      _adopt(state);
    } finally {
      _adopting = false;
    }
    _refreshCount();
  }

  void _adopt(MetadataEditorState state) {
    for (final field in state.kindFields.fields) {
      final stored = state.metadata.fields[field.name];
      switch (metadataFieldType(field.name, state.kindFields.kind)) {
        case MetadataFieldType.text || MetadataFieldType.count:
          final controller = _controllers[field.name];
          if (controller == null) continue;
          final text = stored ?? '';
          // Already in agreement - the usual case after a save, which
          // echoes back what was written. Re-seed so the next genuine
          // change is still recognised as one.
          if (controller.text == text) {
            _seeded[field.name] = text;
            continue;
          }
          // Typed in since it was seeded: that edit is the user's and
          // outranks a refetch.
          if (controller.text != _seeded[field.name]) continue;
          _seeded[field.name] = text;
          controller.text = text;
        case MetadataFieldType.toggle:
          final value = metadataWireBool(stored);
          final staged = _toggles[field.name];
          if (staged == null || staged == value) {
            _toggles[field.name] = value;
            _seededToggles[field.name] = value;
            continue;
          }
          if (staged != _seededToggles[field.name]) continue;
          _toggles[field.name] = value;
          _seededToggles[field.name] = value;
        case MetadataFieldType.choice:
          final value = metadataWireChoice(field.name, stored);
          final staged = _choices[field.name];
          if (staged == null || staged == value) {
            _choices[field.name] = value;
            _seededChoices[field.name] = value;
            continue;
          }
          if (staged != _seededChoices[field.name]) continue;
          _choices[field.name] = value;
          _seededChoices[field.name] = value;
        case MetadataFieldType.genres:
          final value = splitMetadataGenres(stored ?? '');
          final staged = _genres;
          if (staged == null || _sameList(staged, value)) {
            _genres = List.of(value);
            _seededGenres = value;
            continue;
          }
          if (!_sameList(staged, _seededGenres)) continue;
          _genres = List.of(value);
          _seededGenres = value;
      }
    }

    final storedCredits = {
      for (final credit in state.metadata.credits) credit.role: credit.names,
    };
    for (final role in {..._credits.keys, ...storedCredits.keys}) {
      final stored = storedCredits[role] ?? const <String>[];
      final staged = _credits[role];
      if (staged == null || _sameList(staged, stored)) {
        _credits[role] = List.of(stored);
        _seededCredits[role] = List.of(stored);
        continue;
      }
      final seeded = _seededCredits[role];
      if (seeded == null || !_sameList(staged, seeded)) continue;
      _credits[role] = List.of(stored);
      _seededCredits[role] = List.of(stored);
    }

    final storedLrc = state.metadata.lyrics?.lrc ?? '';
    if (!_lyricsSeeded) {
      // Left for [lyricsValue]: seeding here would miss the listener.
    } else if (lyrics.text == storedLrc) {
      _seededLyrics = storedLrc;
    } else if (lyrics.text.trim() == storedLrc.trim() ||
        lyrics.text.trim() == _seededLyrics.trim()) {
      // Trim-equal counts as agreement and trim-equal-to-seeded as
      // untouched: a stray space in an empty box must not outrank
      // fetched lyrics (and then offer to delete them), and the trim
      // half is also what lets a saved value settle onto the server's
      // normalized echo.
      _seededLyrics = storedLrc;
      lyrics.text = storedLrc;
    }

    final storedUnofficial = state.metadata.unofficial;
    if (_unofficial == null ||
        _unofficial == storedUnofficial ||
        _unofficial == _seededUnofficial) {
      _unofficial = storedUnofficial;
      _seededUnofficial = storedUnofficial;
    }

    final trim = _storedTrim(state.metadata);
    if (_seededTrim case final seeded?) {
      final typed = _typedTrim;
      if (typed == trim) {
        _seededTrim = trim;
      } else if (typed == seeded) {
        _writeTrim(trim);
      }
    }

    // Tag staging is a delta, so anything the store now reflects is no
    // longer a change to make.
    final storedTags = {
      for (final tag in state.metadata.customTags) tag.key: tag.values,
    };
    _tagSets.removeWhere(
      (key, values) => _sameList(storedTags[key] ?? const <String>[], values),
    );
    _tagRemoves.removeWhere((key) => !storedTags.containsKey(key));

    // Untouched chapter rows adopt like untouched fields: when nothing
    // was typed, added, or removed and the stored marks moved (a
    // rescan, an unrelated save's refetch), the rows reseed from the
    // fresh marks instead of holding a stale list the next save would
    // write back over them. Rows still matching their marks are left
    // alone - reseeding them anyway would churn live controllers.
    final rows = _chapterRows;
    if (rows != null &&
        !_chapterStructureTouched &&
        rows.every((row) => row._untouched) &&
        !_chapterRowsMatch(rows, state.metadata.chapters)) {
      _retireChapterRows(rows);
      _chapterRows = null;
    }
  }

  static bool _chapterRowsMatch(
    List<MetadataChapterRow> rows,
    List<ChapterMark> stored,
  ) {
    if (rows.length != stored.length) return false;
    for (var i = 0; i < rows.length; i++) {
      if (rows[i]._seededTitle != (stored[i].title ?? '') ||
          rows[i].storedStartMs != stored[i].startMs ||
          rows[i].storedEndMs != stored[i].endMs) {
        return false;
      }
    }
    return true;
  }

  /// The wire value [field] would be written as, or null when it holds
  /// what [state] stores.
  String? _fieldChange(MetadataEditorState state, String field) {
    final stored = state.metadata.fields[field];
    switch (metadataFieldType(field, state.kindFields.kind)) {
      case MetadataFieldType.text || MetadataFieldType.count:
        final controller = _controllers[field];
        return controller != null && controller.text != (stored ?? '')
            ? controller.text
            : null;
      case MetadataFieldType.toggle:
        final staged = _toggles[field];
        return staged != null && staged != metadataWireBool(stored)
            ? (staged ? 'true' : 'false')
            : null;
      case MetadataFieldType.genres:
        final staged = _genres;
        return staged != null &&
                !_sameList(staged, splitMetadataGenres(stored ?? ''))
            ? joinMetadataGenres(staged)
            : null;
      case MetadataFieldType.choice:
        final staged = _choices[field];
        return staged != null && staged != metadataWireChoice(field, stored)
            ? staged
            : null;
    }
  }

  /// Whether [field] differs from what [state] stores.
  bool fieldChanged(MetadataEditorState state, String field) =>
      _fieldChange(state, field) != null;

  /// Everything staged that differs from what [state] holds.
  MetadataChanges changes(MetadataEditorState state) {
    final fields = <String, String>{};
    for (final field in state.kindFields.fields) {
      final value = _fieldChange(state, field.name);
      if (value != null) fields[field.name] = value;
    }

    final credits = <String, List<String>>{};
    final storedCredits = {
      for (final credit in state.metadata.credits) credit.role: credit.names,
    };
    for (final entry in _credits.entries) {
      final stored = storedCredits[entry.key] ?? const <String>[];
      if (!_sameList(entry.value, stored)) {
        credits[entry.key] = List.of(entry.value);
      }
    }

    String? newLyrics;
    var clearLyrics = false;
    final storedLrc = state.metadata.lyrics?.lrc ?? '';
    // Trim-compared, like adopt: whitespace-only differences are not a
    // change to write, and a bare space over an empty store must never
    // read as one.
    if (_lyricsSeeded && lyrics.text.trim() != storedLrc.trim()) {
      if (lyrics.text.trim().isEmpty) {
        clearLyrics = state.metadata.lyrics != null;
      } else {
        newLyrics = lyrics.text;
      }
    }

    final storedTags = {
      for (final tag in state.metadata.customTags) tag.key: tag.values,
    };
    final tagSets = <String, List<String>>{};
    for (final entry in _tagSets.entries) {
      if (!_sameList(storedTags[entry.key] ?? const <String>[], entry.value)) {
        tagSets[entry.key] = List.of(entry.value);
      }
    }
    final tagRemoves = _tagRemoves.where(storedTags.containsKey).toList();

    final unofficial =
        _unofficial != null && _unofficial != state.metadata.unofficial
        ? _unofficial
        : null;

    return MetadataChanges(
      fields: fields,
      credits: credits,
      lyrics: newLyrics,
      clearLyrics: clearLyrics,
      tagSets: tagSets,
      tagRemoves: tagRemoves,
      unofficial: unofficial,
      chapters: _chapterChanges(state.metadata.chapters),
      trim: _trimChange(state.metadata),
    );
  }

  /// Re-seeds every part a save committed with exactly what was sent.
  ///
  /// Load-bearing where the server normalizes: send `Title ` and the
  /// refetch echoes `Title`, so staged, stored, and the pre-save seed
  /// are three different strings - and the untouched rule reads that as
  /// an edit in flight and refuses to adopt. Seeded to what was sent,
  /// the field counts as untouched and settles onto the echo; the same
  /// discipline the album editor applies for the same reason. Called
  /// only on a save that fully committed - after a refusal, the parts
  /// that did not land must stay the user's.
  void markSaved(MetadataEditorState state, MetadataChanges changes) {
    for (final entry in changes.fields.entries) {
      switch (metadataFieldType(entry.key, state.kindFields.kind)) {
        case MetadataFieldType.text || MetadataFieldType.count:
          if (_controllers.containsKey(entry.key)) {
            _seeded[entry.key] = entry.value;
          }
        case MetadataFieldType.toggle:
          _seededToggles[entry.key] = entry.value == 'true';
        case MetadataFieldType.genres:
          _seededGenres = List.of(_genres ?? const []);
        case MetadataFieldType.choice:
          _seededChoices[entry.key] = entry.value;
      }
    }
    for (final entry in changes.credits.entries) {
      _seededCredits[entry.key] = List.of(entry.value);
    }
    if (changes.lyrics != null || changes.clearLyrics) {
      _seededLyrics = lyrics.text;
    }
    if (changes.unofficial case final sent?) {
      _seededUnofficial = sent;
    }
    if (changes.trim case final sent?) _seededTrim = sent;
    if (changes.chapters case final sent?) {
      // Committed whole, so the staging is spent: dropping it lets the
      // refetched echo re-seed the rows - which is also what makes a
      // restore settle onto the file's own chapters instead of keeping
      // an empty list staged against them for ever. Rows edited after
      // the send stay, seeded to what was sent like a field, so only
      // the later edits count as unsaved.
      final rows = _orderedChapterRows();
      final sameCount = rows != null && rows.length == sent.length;
      var typedSince = !sameCount;
      if (sameCount) {
        for (var i = 0; i < rows.length; i++) {
          if (rows[i].titleController.text.trim() != (sent[i].title ?? '') ||
              rows[i].startMs != sent[i].startMs) {
            typedSince = true;
            break;
          }
        }
      }
      if (!typedSince) {
        _retireChapterRows(_chapterRows ?? const []);
        _chapterRows = null;
        _chapterStructureTouched = false;
      } else if (sameCount) {
        for (var i = 0; i < rows.length; i++) {
          rows[i]._seedTo(sent[i]);
        }
        _chapterStructureTouched = false;
      }
    }
    // Tags need nothing: they stage as deltas, and adopt drops every
    // entry the refetched store reflects.

    // Dropping or re-seeding the staged chapters moves the count without
    // an edit.
    _refreshCount();
  }
}

/// One field row: the typed control for the value, the provenance chip,
/// and the lock toggle. The chip and the lock are the part of the old
/// form worth keeping, so every type keeps them.
class MetadataFieldRow extends StatelessWidget {
  const MetadataFieldRow({
    super.key,
    required this.field,
    required this.state,
    required this.draft,
    required this.busy,
    required this.onToggleLock,
    this.onAddGenre,
  });

  final EditableField field;
  final MetadataEditorState state;

  /// Where the row reads what is staged, and what it listens to: it
  /// rebuilds alone when its own field changes. A field that differs from
  /// what is stored is marked on its source chip rather than only counted
  /// on the save bar, so a long form says which line is about to be
  /// written; a field with no stored value and no row has no chip to
  /// carry it.
  final MetadataDraft draft;

  /// Whether a save is in flight. The staging controls disable for its
  /// duration: a toggle flipped back mid-save reads as untouched once
  /// the refetch lands, and the second decision would be discarded.
  final bool busy;

  final VoidCallback onToggleLock;

  /// Opens the genre picker; only the genres row uses it. The caller
  /// owns the sheet because the canonical tree is its read.
  final VoidCallback? onAddGenre;

  /// Who set this field, read through the producer vocabulary rather
  /// than shown as the wire word, or null for a field with no value.
  String? _provenanceText(AppLocalizations l10n) {
    final p = state.provenanceFor(field.name);
    return fieldSourceName(
      l10n,
      source: p?.source,
      providerName: p?.providerName ?? p?.provider,
      hasValue: (state.metadata.fields[field.name] ?? '').isNotEmpty,
      fromFeed: state.metadata.mediaType == MediaType.podcast,
    );
  }

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: draft.fieldListenable(field.name),
    builder: (context, _) => _row(context),
  );

  Widget _row(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final dirty = draft.fieldChanged(state, field.name);
    // Once: the lock's two names and every control arm below must all
    // say the same field.
    final fieldLabel = metadataFieldLabel(l10n, field.name);
    final source = _provenanceText(l10n);
    final marks = Padding(
      padding: const EdgeInsets.only(bottom: WaxSpace.s8),
      child: Row(
        children: <Widget>[
          if (source != null)
            FieldSourceChip(source, field: fieldLabel, dirty: dirty),
          FieldLockButton(
            field: field.name,
            label: fieldLabel,
            lock: state.metadata.lockOf(field.name),
            onPressed: onToggleLock,
          ),
        ],
      ),
    );
    final stored = state.metadata.fields[field.name];
    final control = switch (metadataFieldType(
      field.name,
      state.kindFields.kind,
    )) {
      MetadataFieldType.text => WaxTextField(
        label: fieldLabel,
        controller: draft.controllerFor(field.name, stored ?? ''),
        semanticsId: SemanticsIds.metadataField(field.name),
      ),
      MetadataFieldType.count => WaxTextField(
        label: fieldLabel,
        controller: draft.controllerFor(field.name, stored ?? ''),
        digitsOnly: true,
        semanticsId: SemanticsIds.metadataField(field.name),
      ),
      MetadataFieldType.toggle => Padding(
        padding: const EdgeInsetsDirectional.only(start: WaxSpace.s12),
        child: Row(
          children: <Widget>[
            Expanded(
              child: ExcludeSemantics(
                // The switch carries this exact string as its own name.
                child: Text(
                  fieldLabel,
                  style: WaxType.body.copyWith(color: colors.textPrimary),
                ),
              ),
            ),
            WaxSwitch(
              label: fieldLabel,
              value: draft.toggleValue(field.name, stored),
              semanticsId: SemanticsIds.metadataField(field.name),
              onChanged: busy
                  ? null
                  : (v) => draft.setToggle(field.name, value: v),
            ),
          ],
        ),
      ),
      MetadataFieldType.genres => _GenreChips(
        label: fieldLabel,
        genres: draft.genresValue(stored),
        onRemove: busy ? null : draft.removeGenre,
        onAdd: busy ? null : onAddGenre,
      ),
      MetadataFieldType.choice => MetadataFieldNamed(
        label: fieldLabel,
        child: WaxChoice<String>(
          label: fieldLabel,
          value: draft.choiceValue(field.name, stored),
          semanticsId: SemanticsIds.metadataField(field.name),
          options: metadataChoiceOptions(field.name),
          labelFor: (value) => metadataChoiceLabel(l10n, value),
          onChanged: busy ? null : (v) => draft.setChoice(field.name, v),
        ),
      ),
    };
    return Row(
      crossAxisAlignment: CrossAxisAlignment.end,
      children: <Widget>[
        Expanded(child: control),
        const SizedBox(width: WaxSpace.s8),
        marks,
      ],
    );
  }
}

/// A field's name over a control that draws none of its own, as a text field
/// has its. A screen reader hears it from the control.
class MetadataFieldNamed extends StatelessWidget {
  const MetadataFieldNamed({
    required this.label,
    required this.child,
    super.key,
  });

  final String label;
  final Widget child;

  @override
  Widget build(BuildContext context) => Column(
    crossAxisAlignment: CrossAxisAlignment.start,
    children: <Widget>[
      Padding(
        padding: const EdgeInsetsDirectional.only(
          bottom: WaxSpace.s4,
          start: WaxSpace.s12,
        ),
        child: ExcludeSemantics(
          child: Text(
            label,
            style: WaxType.label.copyWith(
              color: WaxColors.of(context).textSecondary,
            ),
          ),
        ),
      ),
      child,
    ],
  );
}

/// The staged genres as removable chips, with the picker behind Add.
class _GenreChips extends StatelessWidget {
  const _GenreChips({
    required this.label,
    required this.genres,
    required this.onRemove,
    required this.onAdd,
  });

  final String label;
  final List<String> genres;

  /// Null while a save is in flight, which disables every chip.
  final ValueChanged<String>? onRemove;
  final VoidCallback? onAdd;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return MetadataFieldNamed(
      label: label,
      child: Semantics(
        container: true,
        explicitChildNodes: true,
        identifier: SemanticsIds.metadataField('genre'),
        child: Wrap(
          spacing: WaxSpace.s8,
          runSpacing: WaxSpace.s8,
          children: <Widget>[
            for (final name in genres)
              RemovableChip(
                text: name,
                label: l10n.metadataRemoveGenre(name),
                semanticsId: SemanticsIds.metadataGenreRemove(name),
                onRemove: switch (onRemove) {
                  final remove? => () => remove(name),
                  null => null,
                },
              ),
            WaxPill(
              label: l10n.metadataAddGenre,
              semanticsId: SemanticsIds.metadataGenreAdd,
              onPressed: onAdd,
            ),
          ],
        ),
      ),
    );
  }
}

/// A staged value drawn as a chip whose press removes it. The close
/// glyph says what the tap does; the accessible name says it in words.
class RemovableChip extends StatelessWidget {
  const RemovableChip({
    super.key,
    required this.text,
    required this.label,
    required this.onRemove,
    this.semanticsId,
  });

  final String text;

  /// The accessible name, a sentence about the removal.
  final String label;

  final VoidCallback? onRemove;
  final String? semanticsId;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return WaxInkTappable(
      semanticsId: semanticsId,
      label: label,
      color: colors.surface2,
      borderRadius: WaxRadius.pill,
      onPressed: onRemove,
      child: DecoratedBox(
        decoration: BoxDecoration(
          borderRadius: WaxRadius.pill,
          border: Border.all(color: colors.hairline),
        ),
        child: Padding(
          padding: const EdgeInsets.symmetric(
            horizontal: WaxSpace.s12,
            vertical: WaxSpace.s8,
          ),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: <Widget>[
              Text(
                text,
                style: WaxType.caption.copyWith(color: colors.textPrimary),
              ),
              const SizedBox(width: WaxSpace.s4),
              WaxIcon(WaxIcons.close, size: 14, color: colors.textTertiary),
            ],
          ),
        ),
      ),
    );
  }
}

/// Picks genres over the vocabulary of [names]. That may be empty - its read
/// is administrators-only - and the sheet then offers what is [selected] or
/// [held] and takes others as typed, which every caller may do anyway.
/// [held] is listed whatever is selected, each under the words given for it.
Future<List<String>?> showMetadataGenrePicker(
  BuildContext context, {
  required GenreNames names,
  required List<String> selected,
  Map<String, String> held = const {},
}) => showWaxSheet<List<String>>(
  context: context,
  isScrollControlled: true,
  builder: (_) =>
      _GenrePickerSheet(names: names, selected: selected, held: held),
);

class _GenrePickerSheet extends StatefulWidget {
  const _GenrePickerSheet({
    required this.names,
    required this.selected,
    required this.held,
  });

  final GenreNames names;
  final List<String> selected;
  final Map<String, String> held;

  @override
  State<_GenrePickerSheet> createState() => _GenrePickerSheetState();
}

class _GenrePickerSheetState extends State<_GenrePickerSheet> {
  late final List<String> _selected = List.of(widget.selected);
  late final Set<String> _selectedKeys = _selected.map(_key).toSet();
  final _query = TextEditingController();

  /// The tree flattened once - it never changes while the sheet is up -
  /// in reading order: each top-level genre, then its children indented
  /// under it. The genres outside it follow, and stay once unticked.
  late final List<({String name, bool child})> _options = _flatten();
  late final Set<String> _optionKeys = {
    for (final option in _options) _key(option.name),
  };

  /// What a held genre's row says, by its key.
  late final Map<String, String> _words = {
    for (final MapEntry(:key, :value) in widget.held.entries) _key(key): value,
  };

  String _key(String name) => widget.names.key(name);

  @override
  void initState() {
    super.initState();
    widget.held.keys.followedBy(widget.selected).forEach(_list);
  }

  @override
  void dispose() {
    _query.dispose();
    super.dispose();
  }

  List<({String name, bool child})> _flatten() {
    final out = <({String name, bool child})>[];
    final children = <String, List<String>>{};
    final tops = <String>[];
    for (final node in widget.names.tree) {
      final parent = node.parent;
      if (parent == null || parent.isEmpty) {
        tops.add(node.name);
      } else {
        (children[parent] ??= []).add(node.name);
      }
    }
    for (final top in tops) {
      out.add((name: top, child: false));
      for (final name in children.remove(top) ?? const <String>[]) {
        out.add((name: name, child: true));
      }
    }
    // A parent that is not itself listed top-level; the server refuses
    // storing one, but drawing it flat beats dropping it.
    for (final orphans in children.values) {
      for (final name in orphans) {
        out.add((name: name, child: false));
      }
    }
    return out;
  }

  void _list(String name) {
    if (_optionKeys.add(_key(name))) _options.add((name: name, child: false));
  }

  void _toggle(String name) {
    setState(() {
      final key = _key(name);
      if (_selectedKeys.remove(key)) {
        _selected.removeWhere((g) => _key(g) == key);
      } else {
        _selected.add(name);
        _selectedKeys.add(key);
      }
    });
  }

  /// Stages typed text, split the way the catalog splits a genre tag:
  /// `Singer/Songwriter` is two genres to the store, and staging it as
  /// one would come back split and read as dirty for ever. An alias is
  /// staged as the genre it stands for, which is what the server writes.
  void _addTyped(String query) {
    setState(() {
      for (final typed in splitMetadataGenres(query)) {
        final name = widget.names.nameOf(typed);
        if (_selectedKeys.add(_key(name))) _selected.add(name);
        _list(name);
      }
    });
    _query.clear();
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final query = _query.text.trim();
    final options = query.isEmpty
        ? _options
        : [
            for (final option in _options)
              if (widget.names.matches(option.name, query)) option,
          ];
    final exact = _optionKeys.contains(_key(query));
    final head = Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        Padding(
          padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s16),
          child: Text(
            l10n.metadataGenrePickerTitle,
            style: WaxType.headline.copyWith(color: colors.textPrimary),
          ),
        ),
        const SizedBox(height: WaxSpace.s8),
        Padding(
          padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s16),
          child: WaxTextField(
            label: l10n.metadataGenreSearchHint,
            hint: l10n.metadataGenreSearchHint,
            showLabel: false,
            glyph: WaxIcons.search,
            controller: _query,
            onChanged: (_) => setState(() {}),
            semanticsId: SemanticsIds.metadataGenrePickerSearch,
          ),
        ),
        if (query.isNotEmpty && !exact)
          _OptionRow(
            text: l10n.metadataGenreAddCustom(query),
            child: false,
            selected: false,
            semanticsId: SemanticsIds.metadataGenrePickerCustom,
            onPressed: () => _addTyped(query),
          ),
      ],
    );
    final list = SliverList.builder(
      itemCount: options.length,
      itemBuilder: (context, index) {
        final option = options[index];
        final selected = _selectedKeys.contains(_key(option.name));
        return _OptionRow(
          // Ticked is all of the tracks, so no count then.
          text: selected
              ? option.name
              : _words[_key(option.name)] ?? option.name,
          child: option.child,
          selected: selected,
          semanticsId: SemanticsIds.metadataGenreOption(option.name),
          onPressed: () => _toggle(option.name),
        );
      },
    );
    return Padding(
      // Over the keyboard, which the entry field raises.
      padding: EdgeInsets.only(bottom: MediaQuery.viewInsetsOf(context).bottom),
      child: SafeArea(
        child: Semantics(
          container: true,
          explicitChildNodes: true,
          identifier: SemanticsIds.metadataGenrePicker,
          child: SheetList(
            vertical: WaxSpace.s16,
            head: head,
            list: list,
            rows: options.length,
            foot: Padding(
              padding: const EdgeInsets.fromLTRB(
                WaxSpace.s16,
                WaxSpace.s8,
                WaxSpace.s16,
                0,
              ),
              child: WaxButton(
                label: l10n.commonDone,
                semanticsId: SemanticsIds.metadataGenrePickerApply,
                onPressed: () => Navigator.of(context).pop(_selected),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

class _OptionRow extends StatelessWidget {
  const _OptionRow({
    required this.text,
    required this.child,
    required this.selected,
    required this.onPressed,
    this.semanticsId,
  });

  final String text;

  /// Whether this genre groups under the one above it, drawn as an
  /// indent.
  final bool child;

  final bool selected;
  final VoidCallback onPressed;
  final String? semanticsId;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return WaxInkTappable(
      semanticsId: semanticsId,
      label: text,
      selected: selected,
      onPressed: onPressed,
      child: Padding(
        padding: EdgeInsetsDirectional.only(
          start: child ? WaxSpace.s32 : WaxSpace.s16,
          end: WaxSpace.s16,
          top: WaxSpace.s8,
          bottom: WaxSpace.s8,
        ),
        child: Row(
          children: <Widget>[
            Expanded(
              child: Text(
                text,
                style: WaxType.body.copyWith(color: colors.textPrimary),
              ),
            ),
            if (selected)
              WaxIcon(
                WaxIcons.check,
                size: 16,
                color: colors.accent,
                active: true,
              ),
          ],
        ),
      ),
    );
  }
}

/// The credits, as chips per role. Only the vocabulary's roles take
/// edits here - a stored role outside it (a track's `artist` credit)
/// is drawn read-only, because its sanctioned edit path is the scalar
/// field that resolves it.
class MetadataCreditsSection extends StatefulWidget {
  const MetadataCreditsSection({
    super.key,
    required this.state,
    required this.draft,
    required this.busy,
  });

  final MetadataEditorState state;
  final MetadataDraft draft;
  final bool busy;

  @override
  State<MetadataCreditsSection> createState() => _MetadataCreditsSectionState();
}

class _MetadataCreditsSectionState extends State<MetadataCreditsSection> {
  final _names = TextEditingController();
  String? _role;

  @override
  void dispose() {
    _names.dispose();
    super.dispose();
  }

  void _add(String role, List<String> stored) {
    // A comma belongs to names ("Tyler, The Creator"), so it parts none.
    final names = _names.text
        .split(';')
        .map((n) => n.trim())
        .where((n) => n.isNotEmpty)
        .toList();
    if (names.isEmpty) return;
    widget.draft.addCredits(role, stored, names);
    _names.clear();
  }

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: widget.draft.partListenable(MetadataPart.credits),
    builder: (context, _) => _section(context),
  );

  Widget _section(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final state = widget.state;
    final draft = widget.draft;
    final roles = state.kindFields.creditRoles;
    final role = _role ?? (roles.isEmpty ? null : roles.first.name);
    final storedByRole = {
      for (final credit in state.metadata.credits) credit.role: credit.names,
    };
    final vocabulary = {for (final r in roles) r.name};
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: l10n.metadataCreditsTitle),
        for (final credit in state.metadata.credits)
          if (!vocabulary.contains(credit.role))
            Padding(
              padding: const EdgeInsets.only(bottom: WaxSpace.s4),
              child: _readOnlyRole(context, credit),
            ),
        for (final r in roles)
          _roleGroup(
            context,
            r.name,
            draft.creditNames(r.name, storedByRole[r.name] ?? const []),
            storedByRole[r.name] ?? const [],
          ),
        if (roles.isEmpty)
          WaxProse(
            l10n.metadataNoCreditRoles,
            style: WaxType.bodySmall.copyWith(color: colors.textTertiary),
          )
        else ...<Widget>[
          const SizedBox(height: WaxSpace.s8),
          WaxChoice<String>(
            label: l10n.metadataCreditRole,
            value: role!,
            semanticsId: SemanticsIds.creditsRole,
            options: <String>[for (final r in roles) r.name],
            labelFor: (name) => metadataRoleLabel(l10n, name),
            onChanged: (v) => setState(() => _role = v),
          ),
          const SizedBox(height: WaxSpace.s8),
          WaxTextField(
            label: l10n.metadataCreditNames,
            controller: _names,
            semanticsId: SemanticsIds.creditsNames,
            onSubmitted: (_) => _add(role, storedByRole[role] ?? const []),
          ),
          const SizedBox(height: WaxSpace.s8),
          WaxButton(
            label: l10n.metadataAddCredit,
            kind: WaxButtonKind.tonal,
            icon: WaxIcons.add,
            semanticsId: SemanticsIds.creditAdd,
            onPressed: widget.busy
                ? null
                : () => _add(role, storedByRole[role] ?? const []),
          ),
        ],
        const SizedBox(height: WaxSpace.s32),
      ],
    );
  }

  /// Where a role's names came from, the way a field's chip reads it.
  String? _sourceOf(AppLocalizations l10n, String role, List<String> stored) {
    final row = widget.state.provenanceFor('credit.$role');
    return fieldSourceName(
      l10n,
      source: row?.source,
      providerName: row?.providerName ?? row?.provider,
      hasValue: stored.isNotEmpty,
      fromFeed: widget.state.metadata.mediaType == MediaType.podcast,
    );
  }

  /// The narrowest row whose chip leaves the names room beside it.
  static const _chippedRowWidth = 480.0;

  Widget _readOnlyRole(BuildContext context, Credit credit) {
    final l10n = context.l10n;
    final row = MonoDetailRow(
      label: metadataRoleLabel(l10n, credit.role),
      value: credit.names.join(', '),
    );
    final source = _sourceOf(l10n, credit.role, credit.names);
    // Merged, so the source is heard with the names it is about.
    return MergeSemantics(
      child: source == null
          ? row
          : LayoutBuilder(
              builder: (context, box) => box.maxWidth < _chippedRowWidth
                  ? row
                  : Row(
                      children: <Widget>[
                        Expanded(child: row),
                        const SizedBox(width: WaxSpace.s8),
                        CodecChip(source),
                      ],
                    ),
            ),
    );
  }

  Widget _roleGroup(
    BuildContext context,
    String role,
    List<String> names,
    List<String> stored,
  ) {
    if (names.isEmpty && stored.isEmpty) return const SizedBox.shrink();
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final dirty = !_sameList(names, stored);
    final source = _sourceOf(l10n, role, stored);
    return Padding(
      padding: const EdgeInsets.only(bottom: WaxSpace.s8),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          MergeSemantics(
            child: Wrap(
              spacing: WaxSpace.s8,
              runSpacing: WaxSpace.s4,
              crossAxisAlignment: WrapCrossAlignment.center,
              children: <Widget>[
                Text(
                  metadataRoleLabel(l10n, role),
                  style: WaxType.label.copyWith(color: colors.textSecondary),
                ),
                if (source != null) CodecChip(source),
                if (dirty) CodecChip(l10n.metadataPendingChip, emphasis: true),
              ],
            ),
          ),
          const SizedBox(height: WaxSpace.s4),
          Wrap(
            spacing: WaxSpace.s8,
            runSpacing: WaxSpace.s8,
            children: <Widget>[
              for (final name in names)
                RemovableChip(
                  text: name,
                  label: l10n.metadataRemoveCredit(name),
                  semanticsId: SemanticsIds.creditRemove(role, name),
                  onRemove: widget.busy
                      ? null
                      : () => widget.draft.removeCredit(role, name),
                ),
            ],
          ),
        ],
      ),
    );
  }
}

/// The custom tags, staged like everything else: Add and the remove
/// buttons mark the draft, and the save bar is what writes.
class MetadataTagsSection extends StatefulWidget {
  const MetadataTagsSection({
    super.key,
    required this.state,
    required this.draft,
    required this.busy,
  });

  final MetadataEditorState state;
  final MetadataDraft draft;
  final bool busy;

  @override
  State<MetadataTagsSection> createState() => _MetadataTagsSectionState();
}

class _MetadataTagsSectionState extends State<MetadataTagsSection> {
  final _key = TextEditingController();
  final _values = TextEditingController();

  /// The reserved key the person just typed, held so the field can say
  /// why Add did nothing. Cleared when the key itself changes.
  String? _reserved;

  @override
  void initState() {
    super.initState();
    // On the text, not on every notification: a controller is a
    // ValueNotifier over the whole editing value, so it fires for a
    // caret move and a composing change too - and clearing there would
    // wipe the explanation the moment somebody tapped back in to read
    // it, leaving the rejected key in the box and Add silently doing
    // nothing.
    _key.addListener(() {
      final rejected = _reserved;
      if (rejected != null && _key.text.trim().toUpperCase() != rejected) {
        setState(() => _reserved = null);
      }
    });
  }

  @override
  void dispose() {
    _key.dispose();
    _values.dispose();
    super.dispose();
  }

  /// Why [key] was refused, pointed where this item can go instead: a
  /// track to a kind change, a book to its narrator credits or a kind
  /// change, and an episode, which changes kind to nothing, nowhere.
  static String _refusal(AppLocalizations l10n, String key, MediaType kind) {
    if (!_kindTagKeys.contains(key)) return l10n.metadataTagReserved(key);
    return switch (kind) {
      MediaType.music => l10n.metadataTagReservedKind(key),
      MediaType.audiobook when key == 'NARRATOR' =>
        l10n.metadataTagReservedNarrator(key),
      MediaType.audiobook => l10n.metadataTagReservedBookKind(key),
      MediaType.podcast => l10n.metadataTagReservedEpisode(key),
    };
  }

  void _add() {
    final key = _key.text.trim();
    // As in the credits, a comma belongs to a value ("Sony Music, Inc.").
    final values = _values.text
        .split(';')
        .map((v) => v.trim())
        .where((v) => v.isNotEmpty)
        .toList();
    // Both halves or nothing: a tag with no values stages as a row the
    // change count cannot see, which is a chip that says "Unsaved" over
    // a save bar that stays off.
    if (key.isEmpty || values.isEmpty) return;
    // A key the catalog owns through a field of its own - BPM through
    // bpm, ISRC through isrc - is refused here rather than staged and
    // refused on Save, which would take the whole draft's save with it.
    // The server refuses it either way; this is the sentence in front.
    if (widget.state.reservedTagKeys.contains(key.toUpperCase())) {
      setState(() => _reserved = key.toUpperCase());
      return;
    }
    widget.draft.stageTag(key, values);
    _key.clear();
    _values.clear();
  }

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: widget.draft.partListenable(MetadataPart.tags),
    builder: (context, _) => _section(context),
  );

  Widget _section(BuildContext context) {
    final l10n = context.l10n;
    final state = widget.state;
    final draft = widget.draft;
    final storedKeys = <String>[
      for (final tag in state.metadata.customTags) tag.key,
    ];
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: l10n.metadataTagsTitle),
        for (final tag in state.metadata.customTags)
          _tagRow(
            context,
            tag.key,
            draft.tagSetStaged(tag.key) ?? tag.values,
            staged: draft.tagSetStaged(tag.key) != null,
            removalStaged: draft.tagRemovalStaged(tag.key),
            stored: true,
          ),
        for (final entry in draft.newTags(storedKeys))
          _tagRow(
            context,
            entry.key,
            entry.value,
            staged: true,
            removalStaged: false,
            stored: false,
          ),
        const SizedBox(height: WaxSpace.s8),
        Row(
          crossAxisAlignment: CrossAxisAlignment.end,
          children: <Widget>[
            SizedBox(
              width: 140,
              child: WaxTextField(
                label: l10n.metadataTagKey,
                controller: _key,
                errorText: _reserved == null
                    ? null
                    : _refusal(l10n, _reserved!, state.metadata.mediaType),
                semanticsId: SemanticsIds.tagKey,
              ),
            ),
            const SizedBox(width: WaxSpace.s8),
            Expanded(
              child: WaxTextField(
                label: l10n.metadataTagValues,
                controller: _values,
                semanticsId: SemanticsIds.tagValues,
              ),
            ),
          ],
        ),
        const SizedBox(height: WaxSpace.s8),
        WaxButton(
          label: l10n.metadataAddTag,
          kind: WaxButtonKind.tonal,
          icon: WaxIcons.add,
          semanticsId: SemanticsIds.tagAdd,
          onPressed: widget.busy ? null : _add,
        ),
        const SizedBox(height: WaxSpace.s32),
      ],
    );
  }

  Widget _tagRow(
    BuildContext context,
    String key,
    List<String> values, {
    required bool staged,
    required bool removalStaged,
    required bool stored,
  }) {
    final l10n = context.l10n;
    return Padding(
      padding: const EdgeInsets.only(bottom: WaxSpace.s4),
      child: Row(
        children: <Widget>[
          Expanded(
            child: MergeSemantics(
              child: Row(
                children: <Widget>[
                  Expanded(
                    child: MonoDetailRow(label: key, value: values.join(', ')),
                  ),
                  if (removalStaged)
                    CodecChip(l10n.metadataTagStagedRemove, emphasis: true)
                  else if (staged)
                    CodecChip(l10n.metadataPendingChip, emphasis: true),
                ],
              ),
            ),
          ),
          if (removalStaged)
            WaxIconButton(
              glyph: WaxIcons.refresh,
              label: l10n.metadataRestoreTag(key),
              size: 16,
              semanticsId: SemanticsIds.tagRestore(key),
              onPressed: widget.busy
                  ? null
                  : () => widget.draft.unstageTagRemove(key),
            )
          else
            WaxIconButton(
              glyph: WaxIcons.close,
              label: l10n.metadataRemoveTag(key),
              size: 16,
              semanticsId: SemanticsIds.tagRemove(key),
              onPressed: widget.busy
                  ? null
                  : () => widget.draft.stageTagRemove(key, stored: stored),
            ),
        ],
      ),
    );
  }
}

/// The sticky save bar: what is staged, and the one button that commits
/// it. The write-back warning sits beside it rather than at the top of
/// the form, so a partial tag write is read where the next save is
/// decided.
class MetadataSaveBar extends StatelessWidget {
  const MetadataSaveBar({
    super.key,
    required this.count,
    required this.busy,
    required this.onSave,
    this.saving = false,
    this.writeBackFailures = const [],
    this.onDismissFailures,
    this.note,
    this.saveSemanticsId = SemanticsIds.metadataSave,
  });

  final int count;

  /// A write is in flight, the save or another: nothing more is sent.
  final bool busy;

  /// The write in flight is the save itself, which the button draws.
  final bool saving;

  final VoidCallback onSave;
  final List<WriteBackFailure> writeBackFailures;
  final VoidCallback? onDismissFailures;

  /// What the last save came to, where only the bar can say it (see
  /// `SheetNote`).
  final Widget? note;

  /// The save button's e2e handle. The item editor's by default; the
  /// bulk pane passes its own so a spec can say which save it means.
  final String saveSemanticsId;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    return WaxFootBar(
      child: Semantics(
        container: true,
        explicitChildNodes: true,
        identifier: SemanticsIds.metadataSaveBar,
        child: Padding(
          padding: const EdgeInsets.symmetric(
            horizontal: WaxSpace.s16,
            vertical: WaxSpace.s12,
          ),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: <Widget>[
              if (writeBackFailures.isNotEmpty) ...<Widget>[
                WaxBanner(
                  message: l10n.metadataWriteBackWarning,
                  tone: WaxBannerTone.caution,
                  semanticsId: SemanticsIds.metadataWritebackWarning,
                  onDismiss: onDismissFailures,
                ),
                const SizedBox(height: WaxSpace.s8),
                // Which file and why is the content of the warning, so
                // it stays on screen rather than passing as a message.
                // Bounded: this slot sits outside the page's scroll,
                // and a library box with forty unreachable files must
                // not push the form (and Save itself) off screen.
                ConstrainedBox(
                  constraints: const BoxConstraints(maxHeight: 160),
                  child: ListView.builder(
                    shrinkWrap: true,
                    padding: EdgeInsetsDirectional.only(
                      end: WaxScrollLane.of(context),
                    ),
                    itemCount: writeBackFailures.length,
                    itemBuilder: (context, index) {
                      return Text(
                        writeBackLine(l10n, writeBackFailures[index]),
                        style: WaxType.monoData.copyWith(
                          color: colors.textSecondary,
                        ),
                      );
                    },
                  ),
                ),
                const SizedBox(height: WaxSpace.s8),
              ],
              if (note case final note?) ...<Widget>[
                note,
                const SizedBox(height: WaxSpace.s8),
              ],
              Align(
                alignment: AlignmentDirectional.centerEnd,
                child: WaxButton(
                  label: count == 0
                      ? l10n.commonSave
                      : l10n.metadataSaveChanges(count),
                  icon: WaxIcons.check,
                  semanticsId: saveSemanticsId,
                  busy: saving,
                  onPressed: count == 0 || busy ? null : onSave,
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
