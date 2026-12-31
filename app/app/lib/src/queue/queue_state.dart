import 'package:waxdeck_api/waxdeck_api.dart'
    show ItemSummary, MediaType, PlaybackQueueSource;
import 'package:waxdeck_data/waxdeck_data.dart';

import '../library/list_order.dart' show ListOrder;

/// The most items a local queue holds, mirroring the server's Connect
/// session cap so a queue can always be handed to an endpoint whole.
const int kQueueCap = 500;

/// What happens at the end of an item.
enum QueueRepeat {
  off('off'),
  all('all'),
  one('one');

  const QueueRepeat(this.wireName);

  /// The vocabulary the Connect command bus speaks (`set-repeat`).
  final String wireName;

  static QueueRepeat fromWire(String value) {
    for (final r in QueueRepeat.values) {
      if (r.wireName == value) return r;
    }
    return QueueRepeat.off;
  }
}

/// What a queue was built from, for the "Playing from" line, the queue
/// screen's header, and the restore offer.
enum QueueSourceKind {
  album('album'),

  /// A release group: the work rather than the edition, so the queue is
  /// every pressing's tracks. Not [album], which is one edition and is
  /// what a queue captioned with an album title should mean.
  releaseGroup('releaseGroup'),
  artist('artist'),
  playlist('playlist'),
  genre('genre'),

  /// One year's worth of the library. Not [library]: a queue built from
  /// the 1997 bucket captioned as the whole collection is a wrong answer
  /// on the queue screen and a wrong scope for anything that refills
  /// against the source.
  year('year'),
  mix('mix'),
  shelf('shelf'),
  search('search'),
  library('library'),
  show('show'),
  book('book'),

  /// One item tapped with no context around it: an episode, a track
  /// played from a grid or a search result row. A book started from its
  /// own screen is [book] rather than this, since the entity it came
  /// from is exactly what the queue surface should name.
  single('single'),

  /// A restored queue whose provenance predates this field, or one
  /// assembled by something that did not say.
  unknown('unknown');

  const QueueSourceKind(this.wireName);

  final String wireName;

  /// Whether a queue from this source is a listing the app cut, which
  /// plays one kind ([continuesKind]), rather than a list somebody built
  /// or one item.
  bool get isListing => switch (this) {
    library ||
    artist ||
    album ||
    releaseGroup ||
    genre ||
    year ||
    mix ||
    search ||
    shelf => true,
    playlist || book || show || single || unknown => false,
  };

  static QueueSourceKind fromWire(String value) {
    for (final k in QueueSourceKind.values) {
      if (k.wireName == value) return k;
    }
    return QueueSourceKind.unknown;
  }
}

/// Where the queue came from. [label] is the display name as the source
/// screen knows it ("Kind of Blue"); rendering it into a sentence is the
/// UI's job, not this layer's.
class QueueSource {
  const QueueSource({
    required this.kind,
    required this.label,
    this.pid,
    this.rolling = false,
    this.cursor = '',
    this.seed,
    this.order = ListOrder.label,
    this.mediaType,
    this.listedThrough,
  });

  static const QueueSource none = QueueSource(
    kind: QueueSourceKind.unknown,
    label: '',
  );

  /// A source another device or an earlier session named, [none] for a
  /// queue without one. Never [rolling]: where its listing stood is not
  /// among what the wire carries.
  factory QueueSource.fromWire(PlaybackQueueSource? source) => source == null
      ? none
      : QueueSource(
          kind: QueueSourceKind.fromWire(source.kind),
          label: source.label ?? '',
          pid: source.pid,
        );

  /// What the server and other devices are told, null for a queue that
  /// came from nothing it can name.
  PlaybackQueueSource? get wire => kind == QueueSourceKind.unknown
      ? null
      : PlaybackQueueSource(
          kind: kind.wireName,
          label: label.isEmpty ? null : label,
          pid: pid,
        );

  /// Whether [other] names the same thing, wherever each stands in its
  /// listing.
  bool sameAs(QueueSource other) =>
      kind == other.kind && label == other.label && pid == other.pid;

  final QueueSourceKind kind;
  final String label;

  /// The entity the queue was built from, when there is one.
  final String? pid;

  /// True when the queue is a window over a scope larger than it holds,
  /// drawn from again as it drains; it goes false when the scope runs
  /// out.
  final bool rolling;

  /// Where the source's own listing stands at the queue's tail, so a
  /// draw resumes rather than restarts. Opaque: the server shapes its
  /// cursors and this only carries them.
  ///
  /// Empty means the cursor was dropped - an ordered window cut short of
  /// what its caller had loaded, a listing played under another scope
  /// than it was paged in - or never written. A draw against an empty
  /// cursor finds its place from [listedThrough] instead (the queue's last
  /// entry for a source stored before that existed), which costs a page
  /// per cap's worth of scope passed and is exact where a stale cursor
  /// would not be.
  final String cursor;

  /// The seed a random draw pages under, so later pages walk the same
  /// permutation. Null for an ordered draw, and for the sources whose
  /// listings have no random order to ask for.
  final int? seed;

  /// The order the source's listing was in as [cursor] was minted, which a
  /// draw asks for again: a cursor and a place are one order's. A seed is
  /// its own order, so this says nothing beside one.
  final ListOrder order;

  /// The media type the source's listing was paged under, stamped by
  /// whoever minted [cursor]: the server binds a cursor to its scope, so a
  /// draw has to ask under the same one. Null is unscoped, which is also
  /// what a queue stored before sources named their scope reads as.
  final MediaType? mediaType;

  /// The last item of the source's listing the queue took, in the
  /// listing's order: where a draw with no cursor places itself. Not the
  /// queue's tail, which a hand add moves. Null for a source stored before
  /// it was kept, which places itself by the queue's last entry.
  final String? listedThrough;

  QueueSource copyWith({
    bool? rolling,
    String? cursor,
    int? seed,
    bool clearSeed = false,
    MediaType? mediaType,
    String? listedThrough,
  }) => QueueSource(
    kind: kind,
    label: label,
    pid: pid,
    rolling: rolling ?? this.rolling,
    cursor: cursor ?? this.cursor,
    seed: clearSeed ? null : (seed ?? this.seed),
    order: order,
    mediaType: mediaType ?? this.mediaType,
    listedThrough: listedThrough ?? this.listedThrough,
  );

  @override
  bool operator ==(Object other) =>
      other is QueueSource &&
      other.kind == kind &&
      other.label == label &&
      other.pid == pid &&
      other.rolling == rolling &&
      other.cursor == cursor &&
      other.seed == seed &&
      other.order == order &&
      other.mediaType == mediaType &&
      other.listedThrough == listedThrough;

  @override
  int get hashCode => Object.hash(
    kind,
    label,
    pid,
    rolling,
    cursor,
    seed,
    order,
    mediaType,
    listedThrough,
  );

  @override
  String toString() => 'QueueSource(${kind.wireName}, $label, $pid)';
}

/// Whether [item] may join a queue of [anchor]'s kind by anything other
/// than the listener picking it: a listing played from a row, a shuffle,
/// a draw, a bucket, a mix appended at the end. What the listener adds by
/// hand is theirs and is not asked.
bool continuesKind(MediaType anchor, ItemSummary item) =>
    item.mediaType == anchor;

/// The separators in the one stored string a source's continuation
/// travels in: its order, then its scope, then its seed, then its cursor,
/// then the last listing item the queue took.
///
/// All five are the same fact - where the source's listing stands - and
/// a cursor issued under one order, seed or scope is invalid under
/// another, so they are stored together or not at all, and stored beside
/// the cursor rather than in a column of their own. Safe as separators
/// because a cursor is base64url, a seed is digits, an order and a scope
/// are plain names and a pid a prefix and a ULID, none of which contains
/// any of them.
const String _seedSeparator = '|';
const String _scopeSeparator = '@';
const String _listedSeparator = '~';
const String _orderSeparator = ':';

/// The stored form of a source's continuation: the cursor, with the seed
/// in front of it when the draw has one, the scope in front of both when
/// the source names one, the order in front of all where it is not A to Z,
/// and the last listing item taken behind it when the source holds one.
String encodeQueueCursor(QueueSource source) {
  final seed = source.seed;
  final scope = source.mediaType;
  final listed = source.listedThrough;
  final seeded = seed == null
      ? source.cursor
      : '$seed$_seedSeparator${source.cursor}';
  final placed = listed == null ? seeded : '$seeded$_listedSeparator$listed';
  final scoped = scope == null
      ? placed
      : '${scope.wireName}$_scopeSeparator$placed';
  return source.order == ListOrder.label
      ? scoped
      : '${source.order.name}$_orderSeparator$scoped';
}

/// The reverse. A value with no order reads back as A to Z, one with no
/// scope unscoped, one with no seed as a plain cursor and one with no last
/// item taken without one, which is what everything written before each
/// existed looks like.
({
  String cursor,
  int? seed,
  ListOrder order,
  MediaType? mediaType,
  String? listedThrough,
})
decodeQueueCursor(String stored) {
  var order = ListOrder.label;
  var rest = stored;
  final orderAt = rest.indexOf(_orderSeparator);
  if (orderAt >= 0) {
    final name = rest.substring(0, orderAt);
    if (ListOrder.values.where((o) => o.name == name).firstOrNull
        case final named?) {
      order = named;
      rest = rest.substring(orderAt + 1);
    }
  }
  MediaType? mediaType;
  final scopeAt = rest.indexOf(_scopeSeparator);
  if (scopeAt >= 0) {
    final wire = rest.substring(0, scopeAt);
    mediaType = MediaType.values.where((t) => t.wireName == wire).firstOrNull;
    if (mediaType != null) rest = rest.substring(scopeAt + 1);
  }
  String? listedThrough;
  final listedAt = rest.lastIndexOf(_listedSeparator);
  if (listedAt >= 0) {
    listedThrough = rest.substring(listedAt + 1);
    rest = rest.substring(0, listedAt);
  }
  final at = rest.indexOf(_seedSeparator);
  final seed = at < 0 ? null : int.tryParse(rest.substring(0, at));
  return (
    cursor: seed == null ? rest : rest.substring(at + 1),
    seed: seed,
    order: order,
    mediaType: mediaType,
    listedThrough: listedThrough,
  );
}

/// One place in the queue. [queueId] is stable for the entry's life, so
/// a reorder moves an entry rather than replacing it, and the same pid
/// may sit in the queue more than once.
class QueueEntry {
  const QueueEntry({required this.queueId, required this.pid});

  final String queueId;
  final String pid;

  @override
  String toString() => 'QueueEntry($queueId, $pid)';
}

/// The queue that [QueueController.undoReplace] would put back: what was
/// playing before a tap replaced it, and where it stood.
class QueueUndo {
  const QueueUndo({required this.queue, required this.positionMs});

  final QueueState queue;
  final int positionMs;
}

/// The queue, as one immutable value.
///
/// [entries] is play order: what the queue screen renders top to bottom
/// and what a Connect load serializes to. [sourceOrder] is the same
/// entries by their queue ids in the order the queue was built in, which
/// is what un-shuffling restores; while shuffle is off the two agree.
///
/// Deliberately no value equality: the lists would have to be compared
/// element by element on every notification, and the controller only
/// ever assigns a new state when something actually changed. Tests
/// assert on fields rather than on whole states.
class QueueState {
  const QueueState({
    required this.entries,
    required this.sourceOrder,
    required this.currentIndex,
    required this.shuffled,
    required this.repeat,
    required this.source,
    required this.nextQueueId,
    this.undo,
  });

  static const QueueState empty = QueueState(
    entries: [],
    sourceOrder: [],
    currentIndex: 0,
    shuffled: false,
    repeat: QueueRepeat.off,
    source: QueueSource.none,
    nextQueueId: 0,
  );

  final List<QueueEntry> entries;
  final List<String> sourceOrder;
  final int currentIndex;
  final bool shuffled;
  final QueueRepeat repeat;
  final QueueSource source;

  /// The next queue id to mint. Persisted, so a restored queue cannot
  /// hand a live id to a new entry.
  final int nextQueueId;

  /// The queue a replacement displaced, for the Undo on the "Playing
  /// from" toast. Never persisted: a relaunch is not an accident to
  /// take back.
  final QueueUndo? undo;

  bool get isEmpty => entries.isEmpty;
  bool get isNotEmpty => entries.isNotEmpty;
  int get length => entries.length;

  QueueEntry? get currentEntry =>
      entries.isEmpty ? null : entries[currentIndex];

  String? get currentPid => currentEntry?.pid;

  /// Ordered pids, which is what `POST /player/sessions`, `set-queue`,
  /// and a timeline mint all consume.
  List<String> get pids => [for (final e in entries) e.pid];

  /// The current entry and everything still to come, which is what an
  /// instant mix must not repeat. Played history is deliberately not
  /// here: what the listener has finished with is mixable again.
  List<String> get upcomingPids => [
    for (var i = currentIndex; i < entries.length; i++) entries[i].pid,
  ];

  /// How many entries have not played yet, which is what decides when a
  /// rolling window draws again.
  int get unplayed => entries.isEmpty ? 0 : entries.length - 1 - currentIndex;

  /// The entry standing at the source's frontier: the last one taken
  /// from the scope, in the order the scope handed them over rather
  /// than the order they play in. A draw with no cursor finds its place
  /// in the source by this only when the source keeps no
  /// [QueueSource.listedThrough] (one stored before it was kept): a hand
  /// add lands here too.
  String? get frontierPid {
    if (sourceOrder.isEmpty) return null;
    final id = sourceOrder.last;
    for (final e in entries) {
      if (e.queueId == id) return e.pid;
    }
    return null;
  }

  /// The entry an advance would land on, or null when it would end the
  /// queue or repeat the current item. This is what the engine may
  /// preload, so it must answer without changing anything, and it must
  /// never name the item already playing: a lone entry on repeat-all
  /// wraps onto itself, which is a repeat and not something to preload.
  QueueEntry? get nextEntry {
    if (entries.isEmpty || repeat == QueueRepeat.one) return null;
    if (currentIndex + 1 < entries.length) return entries[currentIndex + 1];
    if (repeat == QueueRepeat.all && entries.length > 1) return entries.first;
    return null;
  }

  /// Whether a skip would do anything, which is what a next button is
  /// enabled by. Not [nextEntry], which answers for the preload and so
  /// holds repeat one in place; a skip is the other verb.
  ///
  /// Deliberately blind to [QueueSource.rolling]. A window draws again
  /// ten entries out, so a healthy one is never standing on its last
  /// entry - only a sealed window and a refill that failed are, and
  /// trusting the flag there is a lit button that does nothing, which
  /// is what this exists to remove.
  bool get canAdvance {
    if (entries.isEmpty) return false;
    if (currentIndex + 1 < entries.length) return true;
    return repeat == QueueRepeat.all;
  }

  QueueState copyWith({
    List<QueueEntry>? entries,
    List<String>? sourceOrder,
    int? currentIndex,
    bool? shuffled,
    QueueRepeat? repeat,
    QueueSource? source,
    int? nextQueueId,
    QueueUndo? undo,
    bool clearUndo = false,
  }) {
    return QueueState(
      entries: entries ?? this.entries,
      sourceOrder: sourceOrder ?? this.sourceOrder,
      currentIndex: currentIndex ?? this.currentIndex,
      shuffled: shuffled ?? this.shuffled,
      repeat: repeat ?? this.repeat,
      source: source ?? this.source,
      nextQueueId: nextQueueId ?? this.nextQueueId,
      undo: clearUndo ? null : (undo ?? this.undo),
    );
  }

  /// The persistable shape: ordered pids, where they stand, and what
  /// they came from. [sourceOrder] rides as a rank per entry.
  StoredQueue toStored({required DateTime updatedAt}) {
    final ranks = {
      for (var i = 0; i < sourceOrder.length; i++) sourceOrder[i]: i,
    };
    return StoredQueue(
      entries: [
        // An entry missing from the source order should be impossible
        // (every edit writes both lists), so it falls back to its own
        // play position rather than collapsing every orphan onto one
        // rank, where they would come back in whatever order a sort
        // happened to leave them.
        for (var i = 0; i < entries.length; i++)
          StoredQueueEntry(
            queueId: entries[i].queueId,
            pid: entries[i].pid,
            sourceRank: ranks[entries[i].queueId] ?? sourceOrder.length + i,
          ),
      ],
      currentIndex: currentIndex,
      shuffled: shuffled,
      repeat: repeat.wireName,
      sourceKind: source.kind.wireName,
      sourceLabel: source.label,
      sourcePid: source.pid,
      sourceRolling: source.rolling,
      sourceCursor: encodeQueueCursor(source),
      nextQueueId: nextQueueId,
      updatedAt: updatedAt,
    );
  }

  /// Rebuilds a queue from what was persisted. Entry ids and ranks come
  /// back as written; a rank that repeats (an older build, a torn
  /// write) breaks the tie on play position rather than on whatever
  /// order an unstable sort leaves behind, which is what makes the
  /// degradation to play order real rather than nominal.
  factory QueueState.fromStored(StoredQueue stored) {
    final continuation = decodeQueueCursor(stored.sourceCursor);
    final byRank = [for (var i = 0; i < stored.entries.length; i++) i]
      ..sort((a, b) {
        final rank = stored.entries[a].sourceRank.compareTo(
          stored.entries[b].sourceRank,
        );
        return rank != 0 ? rank : a.compareTo(b);
      });
    // The counter is written with the entries, but a torn write could
    // leave it behind them; minting from it must still never collide
    // with an id already in the queue.
    var next = stored.nextQueueId;
    for (final e in stored.entries) {
      final n = queueIdOrdinal(e.queueId);
      if (n != null && n >= next) next = n + 1;
    }
    return QueueState(
      entries: [
        for (final e in stored.entries)
          QueueEntry(queueId: e.queueId, pid: e.pid),
      ],
      sourceOrder: [for (final i in byRank) stored.entries[i].queueId],
      currentIndex: stored.entries.isEmpty
          ? 0
          : stored.currentIndex.clamp(0, stored.entries.length - 1),
      shuffled: stored.shuffled,
      repeat: QueueRepeat.fromWire(stored.repeat),
      source: QueueSource(
        kind: QueueSourceKind.fromWire(stored.sourceKind),
        label: stored.sourceLabel,
        pid: stored.sourcePid,
        rolling: stored.sourceRolling,
        cursor: continuation.cursor,
        seed: continuation.seed,
        order: continuation.order,
        mediaType: continuation.mediaType,
        listedThrough: continuation.listedThrough,
      ),
      nextQueueId: next,
    );
  }
}

/// The counter value behind a minted queue id, or null when the id came
/// from somewhere else.
int? queueIdOrdinal(String queueId) {
  if (!queueId.startsWith(kQueueIdPrefix)) return null;
  return int.tryParse(queueId.substring(kQueueIdPrefix.length));
}

/// Queue ids are local and disposable; the prefix only keeps them from
/// reading like pids in a log line.
const String kQueueIdPrefix = 'q';
