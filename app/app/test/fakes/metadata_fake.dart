import 'dart:async';
import 'dart:typed_data';

import 'package:waxdeck_api/waxdeck_api.dart';

import 'state.dart';

/// In-memory [MetadataApi] for `FakeRepository`.
mixin FakeMetadata on FakeRepositoryState implements MetadataApi {
  /// Stands in for the server's own normalizers, which run on the way in
  /// so a stored value can differ from what was typed (a barcode loses
  /// its separators, a country upper-cases). Identity by default.
  String Function(String field, String value)? normalizeEntityEdit;

  /// Thrown by the metadata endpoints when set.
  WaxDeckApiException? metadataError;

  /// Editor state by item pid.
  final Map<String, Map<String, String>> itemFieldsByPid = {};
  final Map<String, Set<String>> lockedFieldsByPid = {};
  final Map<String, List<Credit>> creditsByPid = {};
  final Map<String, LyricsState> lyricsByPid = {};
  final Map<String, Map<String, List<String>>> tagsByPid = {};
  final Map<String, List<ChapterMark>> chapterEditsByPid = {};
  final Map<String, List<ChapterMark>> chaptersByPid = {};
  final Set<String> artworkPids = {};
  final Set<String> ownArtworkPids = {};
  final Set<String> unofficialPids = {};

  /// What the metadata read answers for "may this caller edit it".
  /// True by default: the tests that mount the editor are standing in
  /// for somebody who may, and the one that checks the refusal says so.
  /// Null is a server that carries no such field - one older than it,
  /// or one whose ownership lookup failed.
  bool? mayCurateItems = true;

  /// Entity curation by `entityType/entityPid`.
  final Map<String, Map<String, String>> entityEditsByKey = {};
  final Map<String, List<EntityCuratedField>> entityCurationByKey = {};

  /// What an entity holds whoever set it, by `type/pid`. A curated id or
  /// type is held without being named here.
  final Map<String, Map<String, String>> entityValuesByKey = {};

  final List<({String pid, Map<String, String> fields, bool writeBack})>
  editItemMetadataCalls = [];

  /// Every entity edit, with the flags it carried. The map above records
  /// what an entity ends up holding; this records how each write asked
  /// for it, which is what a sparse-edit or a Force test is about.
  final List<
    ({
      String entityType,
      String entityPid,
      Map<String, String> edits,
      bool writeBack,
      bool lock,
      bool force,
    })
  >
  entityEdits = [];

  /// Every entity rename, with the flags it carried.
  final List<
    ({
      String entityType,
      String entityPid,
      Map<String, String> fields,
      bool writeBack,
      bool lock,
      bool force,
    })
  >
  renameEntityCalls = [];

  /// Every detach, in call order.
  final List<({String pid, bool writeBack})> detachCalls = [];

  /// What the next [detachItem] answers; the default reports a landing
  /// on a fresh album.
  DetachResult? detachResult;

  /// How many files a catalog-only [detachItem] reports still naming the
  /// release; a detach with write-back pays them and reports none.
  int? detachStripsOwed;

  /// How many of them it reports still holding what the release gave.
  int? detachValuesOwed;

  /// Whether a catalog-only [detachItem] that reports either also says
  /// the file cannot be written, as a read-only library or server does.
  bool detachReadOnly = false;

  /// Where an `mbid` clear re-keys the entity, when a test is about
  /// the merge branch: the survivor's pid, reported the way the server
  /// reports it so a screen following the caller's pid can move.
  String? entityEditMergesInto;

  /// What the next [renameEntity] answers. A test that cares about the
  /// merge branch sets one; the default is the plain rename that keeps
  /// the pid.
  EntityRenameResult? renameEntityResult;

  /// What the next [editEntity] answers, where a test sets it, in place of
  /// the answer [entityEditMergesInto] shapes.
  MetadataEditResult? entityEditResult;
  final List<({String entityType, String entityPid, int byteCount})>
  entityArtworkCalls = [];
  final List<({String entityType, String entityPid})> clearEntityArtworkCalls =
      [];
  final List<String> rematchCalls = [];
  final List<({String pid, List<String> want, EnrichProposal? proposal})>
  enrichItemCalls = [];
  final List<({String pid, List<String> want})> previewEnrichItemCalls = [];
  final List<({String pid, List<String> fields, bool locked})>
  setItemLocksCalls = [];
  final List<({String pid, bool unofficial})> setReleaseStatusCalls = [];

  /// The editor vocabulary served by [getMetadataFields].
  MetadataFields metadataFields = const MetadataFields(
    kinds: [
      KindFields(
        kind: MediaType.music,
        fields: [
          EditableField(name: 'title', writeBack: true),
          EditableField(name: 'artist', writeBack: true),
          EditableField(name: 'album', writeBack: true),
          EditableField(name: 'year', writeBack: true),
          // Two of the server's snake_case keys, because the editor
          // draws a field's name and half the real vocabulary is
          // spelled this way: a form served only single words cannot
          // tell a display name from a wire key.
          EditableField(name: 'album_artist', writeBack: true),
          EditableField(name: 'track_no', writeBack: true),
        ],
        creditRoles: [EditableField(name: 'composer', writeBack: true)],
      ),
    ],
    entityTypes: [
      EntityTypeFields(
        entityType: 'artist',
        fields: [EditableField(name: 'name', writeBack: false)],
      ),
    ],
    // One reserved key, because the tag editor's refusal is about the
    // set being consulted rather than about which keys are in it.
    reservedTagKeys: ['BPM', 'MEDIATYPE', 'NARRATOR'],
  );

  void _requireUnlocked(String pid, Iterable<String> fields, bool force) {
    if (force) return;
    final locked = lockedFieldsByPid[pid] ?? const {};
    if (fields.any(locked.contains)) {
      // The code the server sends for this, not the generic conflict:
      // the editor answers this one refusal itself.
      throw const WaxDeckApiException(
        code: 'field-locked',
        message: 'field locked',
        statusCode: 409,
      );
    }
  }

  @override
  Future<MetadataFields> getMetadataFields() async => metadataFields;

  /// Entity pids the metadata read carries, per item pid.
  final Map<
    String,
    ({String? artistPid, String? albumPid, String? releaseGroupPid})
  >
  metadataEntityPids = {};

  @override
  Future<ItemPermissions> getItemPermissions(String pid) async {
    final error = metadataError;
    if (error != null) throw error;
    // The null knob means "a server that does not say" - on the wire
    // that is a server too old for this route, which answers 404, not
    // a permissions document with the field missing.
    final may = mayCurateItems;
    if (may == null) {
      throw const WaxDeckApiException(
        code: 'not-found',
        message: 'no such route',
        statusCode: 404,
      );
    }
    return ItemPermissions(mayCurate: may);
  }

  @override
  Future<ItemMetadata> getItemMetadata(String pid) async {
    final error = metadataError;
    if (error != null) throw error;
    final item = libraryItems.where((i) => i.pid == pid).firstOrNull;
    final entities = metadataEntityPids[pid];
    return ItemMetadata(
      pid: pid,
      mediaType: item?.mediaType ?? MediaType.music,
      durationMs: switch (itemTrims[pid]) {
        final trim? => trim.endMs - trim.startMs,
        null => item?.durationMs ?? 0,
      },
      fileDurationMs: itemFileDurations[pid],
      trim: itemTrims[pid],
      virtualTrack: virtualTrackPids.contains(pid),
      fields: Map.of(itemFieldsByPid[pid] ?? const {}),
      lockedFields: (lockedFieldsByPid[pid] ?? const <String>{}).toList()
        ..sort(),
      provenance: itemProvenance[pid] ?? const [],
      credits: creditsByPid[pid] ?? const [],
      lyrics: lyricsByPid[pid],
      chapters: chaptersByPid[pid] ?? const [],
      customTags: [
        for (final entry in (tagsByPid[pid] ?? const {}).entries)
          CustomTag(key: entry.key, values: entry.value),
      ],
      unofficial: unofficialPids.contains(pid),
      hasArtwork: artworkPids.contains(pid) || ownArtworkPids.contains(pid),
      hasOwnArtwork: ownArtworkPids.contains(pid),
      artistPid: entities?.artistPid,
      albumPid: entities?.albumPid,
      releaseGroupPid: entities?.releaseGroupPid,
      mayCurate: mayCurateItems,
      sourceType: itemSourceTypes[pid] ?? 'local',
      acquisition: itemAcquisition[pid],
    );
  }

  /// Holds [editItemMetadata] until completed, with the call already
  /// recorded.
  Completer<void>? editItemMetadataGate;

  /// Hold [editEntity] and [renameEntity] until completed.
  Completer<void>? editEntityGate;
  Completer<void>? renameEntityGate;

  /// Files a write-back item edit answers it could not write.
  List<WriteBackFailure> itemWriteBackFailures = const [];

  @override
  Future<MetadataEditResult> editItemMetadata(
    String pid, {
    required Map<String, String> fields,
    bool writeBack = false,
    bool lock = true,
    bool force = false,
  }) async {
    final error = metadataError;
    if (error != null) throw error;
    editItemMetadataCalls.add((
      pid: pid,
      fields: Map.of(fields),
      writeBack: writeBack,
    ));
    if (editItemMetadataGate case final gate?) await gate.future;
    _requireUnlocked(pid, fields.keys, force);
    (itemFieldsByPid[pid] ??= {}).addAll(fields);
    // A write that does not lock takes the locks of what it wrote off.
    final locks = lockedFieldsByPid[pid] ??= {};
    lock ? locks.addAll(fields.keys) : locks.removeAll(fields.keys);
    return MetadataEditResult(
      applied: true,
      writeBackFailures: writeBack ? itemWriteBackFailures : const [],
    );
  }

  /// When set, the compound save answers with this instead of running,
  /// so a test can stand in an older server (404, no route) or a
  /// refusal of the whole request.
  WaxDeckApiException? commitError;

  /// Every compound commit, so a test can see that one request carried
  /// what N would have.
  final List<({String pid, MetadataCommit commit})> commitCalls = [];

  @override
  Future<MetadataCommitResult> commitItemMetadata(
    String pid,
    MetadataCommit commit,
  ) async {
    // Recorded before the refusal, not after: a test that asks whether
    // the client stopped trying the route needs the attempt to be
    // observable even when it fails.
    commitCalls.add((pid: pid, commit: commit));
    final error = commitError;
    if (error != null) throw error;
    // The parts run through the same fake writes the sequential path
    // uses, in the same order, so the two paths cannot drift here in a
    // way they would not on the server.
    final parts = <MetadataCommitPart>[];
    final failures = <WriteBackFailure>[];
    final warnings = <String>[];
    var refused = false;
    Future<void> part(
      MetadataCommitPartKind kind,
      String? detail,
      Future<MetadataEditResult?> Function() run,
    ) async {
      if (refused) {
        parts.add(
          MetadataCommitPart(
            part: kind,
            detail: detail,
            status: MetadataCommitStatus.skipped,
          ),
        );
        return;
      }
      try {
        final result = await run();
        parts.add(
          MetadataCommitPart(
            part: kind,
            detail: detail,
            status: MetadataCommitStatus.committed,
          ),
        );
        if (result != null) {
          failures.addAll(result.writeBackFailures);
          warnings.addAll(result.warnings);
        }
      } on WaxDeckApiException catch (e) {
        refused = true;
        parts.add(
          MetadataCommitPart(
            part: kind,
            detail: detail,
            status: MetadataCommitStatus.refused,
            // No status code: the response itself succeeded.
            refusal: WaxDeckApiException(
              code: e.code,
              message: e.message,
              params: e.params,
            ),
          ),
        );
      }
    }

    final fields = commit.fields;
    if (fields != null && fields.isNotEmpty) {
      await part(
        MetadataCommitPartKind.fields,
        null,
        () => editItemMetadata(
          pid,
          fields: fields,
          writeBack: commit.writeBack,
          lock: commit.lock,
          force: commit.force,
        ),
      );
    }
    for (final credit in commit.credits) {
      await part(
        MetadataCommitPartKind.credit,
        credit.role,
        () => setItemCredits(
          pid,
          role: credit.role,
          names: credit.names,
          writeBack: commit.writeBack,
          lock: commit.lock,
          force: commit.force,
        ),
      );
    }
    if (commit.lyrics case final lyrics?) {
      await part(
        MetadataCommitPartKind.lyrics,
        null,
        () => setItemLyrics(
          pid,
          lrc: lyrics.lrc,
          plain: lyrics.plain,
          writeBack: commit.writeBack,
          lock: commit.lock,
          force: commit.force,
        ),
      );
    } else if (commit.clearLyrics) {
      await part(MetadataCommitPartKind.lyrics, null, () async {
        await clearItemLyrics(pid, writeBack: commit.writeBack);
        return null;
      });
    }
    if (commit.chapters case final chapters?) {
      await part(
        MetadataCommitPartKind.chapters,
        null,
        () => setBookChapters(
          pid,
          chapters: chapters,
          lock: commit.lock,
          force: commit.force,
        ),
      );
    }
    // Sorted, as the server applies them: a JSON object carries no order.
    for (final key in commit.tagSets.keys.toList()..sort()) {
      await part(MetadataCommitPartKind.tagSet, key, () async {
        final result = await setItemTag(
          pid,
          key,
          values: commit.tagSets[key]!,
          writeBack: commit.writeBack,
          lock: commit.lock,
          force: commit.force,
        );
        return MetadataEditResult(
          applied: true,
          writeBackFailures: result.writeBackFailures,
        );
      });
    }
    for (final key in commit.tagRemoves) {
      await part(MetadataCommitPartKind.tagRemove, key, () async {
        await clearItemTag(pid, key, writeBack: commit.writeBack);
        return null;
      });
    }
    if (commit.unofficial case final unofficial?) {
      await part(
        MetadataCommitPartKind.releaseStatus,
        null,
        () => setReleaseStatus(
          pid,
          unofficial: unofficial,
          writeBack: commit.writeBack,
        ),
      );
    }
    if (commit.trim case final trim?) {
      await part(MetadataCommitPartKind.trim, null, () async {
        await setItemTrim(pid, startMs: trim.startMs, endMs: trim.endMs);
        return null;
      });
    }
    return MetadataCommitResult(
      parts: parts,
      writeBackFailures: failures,
      warnings: warnings,
    );
  }

  final List<
    ({
      List<String> itemPids,
      Map<String, String>? fields,
      GenreChange? genres,
      bool writeBack,
      bool skipLocked,
      bool force,
    })
  >
  bulkEditCalls = [];

  /// What a bulk edit of a release-keying field answers as
  /// `resultingAlbumPid` - the fake's stand-in for the regroup the real
  /// server performs. Null means the response carries none.
  String? bulkEditRegroupsTo;

  /// Holds [bulkEditMetadata] until completed.
  Completer<void>? bulkEditGate;

  /// Files a write-back bulk edit answers it could not write.
  List<WriteBackFailure> bulkWriteBackFailures = const [];

  @override
  Future<BulkEditResult> bulkEditMetadata({
    required List<String> itemPids,
    Map<String, String>? fields,
    GenreChange? genres,
    bool writeBack = false,
    bool skipLocked = false,
    bool force = false,
  }) async {
    await bulkEditGate?.future;
    final error = metadataError;
    if (error != null) throw error;
    bulkEditCalls.add((
      itemPids: List.of(itemPids),
      fields: fields == null ? null : Map.of(fields),
      genres: genres,
      writeBack: writeBack,
      skipLocked: skipLocked,
      force: force,
    ));
    final edited = <String>[];
    final skipped = <String>[];
    for (final pid in itemPids) {
      final locked = lockedFieldsByPid[pid] ?? const {};
      final values = {
        ...?fields,
        'genre': ?_genresChanged(
          pid,
          genres?.add ?? const [],
          genres?.remove ?? const [],
        ),
      };
      if (values.isEmpty) continue;
      if (!force && skipLocked && values.keys.any(locked.contains)) {
        skipped.add(pid);
        continue;
      }
      _requireUnlocked(pid, values.keys, force);
      (itemFieldsByPid[pid] ??= {}).addAll(values);
      // The real endpoint always locks what it writes (Lock: LockOn);
      // the fake keeps that so a repeat edit refuses the same way.
      (lockedFieldsByPid[pid] ??= {}).addAll(values.keys);
      edited.add(pid);
    }
    final keyed = const [
      'album',
      'album_artist',
      'year',
    ].any((fields ?? const {}).containsKey);
    return BulkEditResult(
      edited: edited,
      skipped: skipped,
      writeBackFailures: writeBack ? bulkWriteBackFailures : const [],
      resultingAlbumPid: keyed && edited.isNotEmpty ? bulkEditRegroupsTo : null,
    );
  }

  /// The `genre` of [pid] with [add] put on and [remove] taken off; null
  /// where that changes nothing. By name alone, with no vocabulary.
  String? _genresChanged(String pid, List<String> add, List<String> remove) {
    final held = [
      for (final name in (itemFieldsByPid[pid]?['genre'] ?? '').split(';'))
        if (name.trim() case final name when name.isNotEmpty) name,
    ];
    final now = [
      for (final name in held)
        if (!remove.contains(name)) name,
      for (final name in add)
        if (!held.contains(name)) name,
    ];
    return now.join('; ') == held.join('; ') ? null : now.join('; ');
  }

  /// Every edit of an album's genres, in call order.
  final List<
    ({
      String pid,
      List<String> add,
      List<String> remove,
      bool writeBack,
      bool lock,
      bool force,
    })
  >
  albumGenresCalls = [];

  /// Holds [editAlbumGenres] until completed, with the call already recorded.
  Completer<void>? albumGenresGate;

  /// Changes the genres of the tracks [facetItems] lists on the album, and
  /// counts the album's own again from them.
  @override
  Future<BulkEditResult> editAlbumGenres(
    String pid, {
    List<String> add = const [],
    List<String> remove = const [],
    bool writeBack = false,
    bool lock = true,
    bool force = false,
  }) async {
    albumGenresCalls.add((
      pid: pid,
      add: add,
      remove: remove,
      writeBack: writeBack,
      lock: lock,
      force: force,
    ));
    await albumGenresGate?.future;
    final error = metadataError;
    if (error != null) throw error;
    final edited = <String>[];
    for (final ItemSummary(pid: track) in _members(pid)) {
      final genre = _genresChanged(track, add, remove);
      if (genre == null) continue;
      _requireUnlocked(track, const ['genre'], force);
      (itemFieldsByPid[track] ??= {})['genre'] = genre;
      if (lock) (lockedFieldsByPid[track] ??= {}).add('genre');
      edited.add(track);
    }
    countAlbumGenres(pid);
    return BulkEditResult(
      edited: edited,
      writeBackFailures: writeBack ? bulkWriteBackFailures : const [],
    );
  }

  List<ItemSummary> _members(String albumPid) =>
      facetItems['album ${albumPid.substring(3)}'] ?? const <ItemSummary>[];

  /// The album's read answers the genres its tracks hold in
  /// [itemFieldsByPid], those on most of them first.
  void countAlbumGenres(String pid) {
    final album = albums[pid];
    if (album == null) return;
    final tracks = _members(pid);
    final counts = <String, int>{};
    for (final track in tracks) {
      for (final name in (itemFieldsByPid[track.pid]?['genre'] ?? '').split(
        ';',
      )) {
        if (name.trim().isEmpty) continue;
        counts.update(name.trim(), (n) => n + 1, ifAbsent: () => 1);
      }
    }
    final genres = [
      for (final MapEntry(:key, :value) in counts.entries)
        AlbumGenre(name: key, trackCount: value),
    ]..sort((a, b) => b.trackCount.compareTo(a.trackCount));
    albums[pid] = _albumWith(
      album,
      const {},
      genres: genres,
      trackCount: tracks.length,
    );
  }

  @override
  Future<MetadataEditResult> setItemCredits(
    String pid, {
    required String role,
    required List<String> names,
    bool writeBack = false,
    bool lock = true,
    bool force = false,
  }) async {
    final error = metadataError;
    if (error != null) throw error;
    final credits = creditsByPid[pid] ?? const <Credit>[];
    creditsByPid[pid] = [
      for (final c in credits)
        if (c.role != role) c,
      Credit(role: role, names: List.of(names)),
    ];
    return const MetadataEditResult(applied: true);
  }

  @override
  Future<MetadataEditResult> setItemLyrics(
    String pid, {
    String? lrc,
    String? plain,
    bool writeBack = false,
    bool lock = true,
    bool force = false,
  }) async {
    final error = metadataError;
    if (error != null) throw error;
    // The lrc field carries plain text too, exactly as the server's
    // read does: unsynced lyrics fill the same box the editor edits.
    lyricsByPid[pid] = LyricsState(
      synced: lrc != null,
      source: 'user',
      lrc: lrc ?? plain,
    );
    return const MetadataEditResult(applied: true);
  }

  @override
  Future<void> clearItemLyrics(String pid, {bool writeBack = false}) async {
    partWriteBacks.add((part: 'lyrics clear', writeBack: writeBack));
    lyricsByPid.remove(pid);
  }

  /// The write switch each tag, lyrics-clear and release-status write
  /// carried, in call order, so a test can see a save forward it.
  final List<({String part, bool writeBack})> partWriteBacks = [];

  /// Files [setItemTag] answers it could not write, the edit standing.
  List<WriteBackFailure> tagWriteBackFailures = const [];

  @override
  Future<MetadataEditResult> setBookChapters(
    String pid, {
    required List<ChapterMark> chapters,
    bool lock = true,
    bool force = false,
  }) async {
    final error = metadataError;
    if (error != null) throw error;
    chapterEditsByPid[pid] = List.of(chapters);
    return const MetadataEditResult(applied: true);
  }

  /// The editor's provenance rows per item: the scalar fields somebody
  /// set, plus an art or lyrics row wherever the item holds one.
  final Map<String, List<FieldProvenance>> itemProvenance = {};

  /// The recorded origin per item, for the editor's read-only origin
  /// caption. Absent is the ordinary state of a plainly ripped item.
  final Map<String, ItemAcquisition> itemAcquisition = {};

  /// How each item arrived, `local` when absent.
  final Map<String, String> itemSourceTypes = {};

  /// Every origin correction, so a test can assert what the sheet sent
  /// rather than only what it drew afterwards.
  final List<
    ({
      String pid,
      String sourceType,
      String? sourceUrl,
      String? sourceId,
      String? provider,
      bool writeBack,
    })
  >
  setItemAcquisitionCalls = [];

  /// Every origin clear, likewise.
  final List<({String pid, bool writeBack})> clearItemAcquisitionCalls = [];

  /// Entity artwork pins, by "entityType/entityPid/role". The fake
  /// keys each role separately, where the server reports an effective
  /// lock; a test that cares about that distinction drives the real one.
  final Map<String, bool> entityArtworkLocks = {};

  /// Every slot write, so a test can see which role got which bytes.
  final List<({String pid, String role, int bytes, bool writeBack})>
  setItemArtworkCalls = [];

  /// The files [setItemArtwork] reports it could not write.
  List<WriteBackFailure> setItemArtworkFailures = const [];
  final List<({String pid, String role})> clearItemArtworkCalls = [];

  /// Holds [setItemArtwork] until completed.
  Completer<void>? setItemArtworkGate;

  @override
  Future<MetadataEditResult> setItemArtwork(
    String pid, {
    required Uint8List bytes,
    String role = 'front',
    bool writeBack = false,
    bool lock = true,
  }) async {
    await setItemArtworkGate?.future;
    final error = metadataError;
    if (error != null) throw error;
    setItemArtworkCalls.add((
      pid: pid,
      role: role,
      bytes: bytes.length,
      writeBack: writeBack,
    ));
    artworkPids.add(pid);
    if (!artRoles.any((r) => r.role == role)) {
      artRoles.add(ArtRoleInfo(role: role, format: 'png', width: 8, height: 8));
    }
    return MetadataEditResult(
      applied: true,
      writeBackFailures: setItemArtworkFailures,
    );
  }

  /// Holds [clearItemArtwork] until completed.
  Completer<void>? clearItemArtworkGate;

  @override
  Future<void> clearItemArtwork(String pid, {String role = 'front'}) async {
    await clearItemArtworkGate?.future;
    clearItemArtworkCalls.add((pid: pid, role: role));
    artRoles.removeWhere((r) => r.role == role);
    if (role == 'front') artworkPids.remove(pid);
  }

  /// Holds [setEntityArtwork] and [clearEntityArtwork] until completed.
  Completer<void>? entityArtworkGate;

  @override
  Future<MetadataEditResult> setEntityArtwork(
    String entityType,
    String entityPid, {
    required Uint8List bytes,
    String role = 'front',
    bool writeBack = false,
  }) async {
    await entityArtworkGate?.future;
    final error = metadataError;
    if (error != null) throw error;
    entityArtworkCalls.add((
      entityType: entityType,
      entityPid: entityPid,
      byteCount: bytes.length,
    ));
    return const MetadataEditResult(applied: true);
  }

  @override
  Future<void> clearEntityArtwork(
    String entityType,
    String entityPid, {
    String role = 'front',
    bool lock = false,
  }) async {
    await entityArtworkGate?.future;
    final error = metadataError;
    if (error != null) throw error;
    clearEntityArtworkCalls.add((entityType: entityType, entityPid: entityPid));
    if (lock) entityArtworkLocks['$entityType/$entityPid/$role'] = true;
    artRoles.removeWhere((r) => r.role == role);
    // A pin with nothing behind it keeps a row, as the server answers it.
    if (entityArtworkLocks['$entityType/$entityPid/$role'] ?? false) {
      artRoles.add(ArtRoleInfo(role: role, locked: true));
    }
  }

  @override
  Future<bool> getEntityArtworkLock(
    String entityType,
    String entityPid, {
    String role = 'front',
  }) async => entityArtworkLocks['$entityType/$entityPid/$role'] ?? false;

  @override
  Future<bool> setEntityArtworkLock(
    String entityType,
    String entityPid, {
    required bool locked,
    String role = 'front',
  }) async {
    final error = metadataError;
    if (error != null) throw error;
    entityArtworkLocks['$entityType/$entityPid/$role'] = locked;
    return locked;
  }

  /// Every ask for an entity's automatic picture.
  final List<
    ({String entityType, String entityPid, bool replace, bool writeBack})
  >
  refreshEntityArtworkCalls = [];

  /// What [refreshEntityArtwork] answers, and what fills the front slot
  /// when that is `found`. A picture already there stays without `replace`,
  /// as the server leaves it.
  String artworkRefreshOutcome = 'found';
  ArtRoleInfo artworkRefreshPicture = const ArtRoleInfo(
    role: 'front',
    format: 'jpeg',
    width: 600,
    height: 600,
    source: 'enrichment',
    provider: 'deezer',
    providerName: 'Deezer',
  );

  /// Who [refreshEntityArtwork] names beside that outcome.
  ({String id, String name})? artworkRefreshSource;

  /// The files that do not take the picture it finds.
  List<WriteBackFailure> artworkRefreshFailures = const [];

  /// Refuses [refreshEntityArtwork], leaving everything as it was.
  WaxDeckApiException? artworkRefreshError;

  /// Holds [refreshEntityArtwork] until completed.
  Completer<void>? artworkRefreshGate;

  @override
  Future<ArtworkRefresh> refreshEntityArtwork(
    String entityType,
    String entityPid, {
    bool replace = false,
    bool writeBack = false,
  }) async {
    refreshEntityArtworkCalls.add((
      entityType: entityType,
      entityPid: entityPid,
      replace: replace,
      writeBack: writeBack,
    ));
    await artworkRefreshGate?.future;
    final error = artworkRefreshError;
    if (error != null) throw error;
    final held = artRoles.any((r) => r.role == 'front' && r.format != null);
    if (held && !replace) return const ArtworkRefresh(outcome: 'found');
    final pin = '$entityType/$entityPid/front';
    if (artworkRefreshOutcome == 'found') {
      artRoles
        ..removeWhere((r) => r.role == 'front')
        ..add(artworkRefreshPicture);
      entityArtworkLocks[pin] = false;
    } else if (!held && replace && artworkRefreshOutcome == 'none') {
      artRoles.removeWhere((r) => r.role == 'front');
      entityArtworkLocks[pin] = false;
    }
    return ArtworkRefresh(
      outcome: artworkRefreshOutcome,
      provider: artworkRefreshSource?.id,
      providerName: artworkRefreshSource?.name,
      writeBackFailures: artworkRefreshFailures,
    );
  }

  /// Holds [setItemAcquisition] until completed.
  Completer<void>? setItemAcquisitionGate;

  @override
  Future<MetadataEditResult> setItemAcquisition(
    String pid, {
    required String sourceType,
    String? sourceUrl,
    String? sourceId,
    String? provider,
    DateTime? acquiredAt,
    bool writeBack = false,
    bool lock = true,
    bool force = false,
  }) async {
    await setItemAcquisitionGate?.future;
    final error = metadataError;
    if (error != null) throw error;
    setItemAcquisitionCalls.add((
      pid: pid,
      sourceType: sourceType,
      sourceUrl: sourceUrl,
      sourceId: sourceId,
      provider: provider,
      writeBack: writeBack,
    ));
    // The server replaces every editable column as sent, so the fake
    // does too: a test asserting that an absent field cleared would
    // otherwise pass against a merge the real one does not do. The
    // address is the documented exception - absent keeps, because the
    // read redacts it and a client is never shown the stored string in
    // full - and the fake keeps it too, for the same reason in reverse.
    final standing = itemAcquisition[pid];
    itemAcquisition[pid] = ItemAcquisition(
      sourceType: sourceType,
      sourceUrl: sourceUrl ?? standing?.sourceUrl,
      sourceId: sourceId,
      provider: provider,
      acquiredAt: acquiredAt ?? standing?.acquiredAt,
      locked: lock,
    );
    return const MetadataEditResult(applied: true);
  }

  /// The files [clearItemAcquisition] reports it could not write.
  List<WriteBackFailure> clearItemAcquisitionFailures = const [];

  @override
  Future<MetadataEditResult> clearItemAcquisition(
    String pid, {
    bool writeBack = false,
    bool lock = true,
    bool force = false,
  }) async {
    final error = metadataError;
    if (error != null) throw error;
    clearItemAcquisitionCalls.add((pid: pid, writeBack: writeBack));
    itemAcquisition.remove(pid);
    if (lock) (lockedFieldsByPid[pid] ??= {}).add('acquisition');
    return MetadataEditResult(
      applied: true,
      writeBackFailures: clearItemAcquisitionFailures,
    );
  }

  /// How long the file of a track is, by pid. A track not in it takes no
  /// trim, as one whose length the server does not know.
  final Map<String, int> itemFileDurations = {};

  /// The trims [getItemMetadata] answers, by pid.
  final Map<String, ItemTrim> itemTrims = {};

  /// Tracks carved out of a larger file by a cue sheet.
  final Set<String> virtualTrackPids = {};

  /// Thrown by [setItemTrim] when set, once the call is recorded.
  WaxDeckApiException? setItemTrimError;

  /// Called as a trim lands, for what the server keeps by its clock.
  void Function()? onItemTrimmed;

  /// Every [setItemTrim] call, those a commit made included.
  final List<({String pid, int startMs, int endMs})> setItemTrimCalls = [];

  @override
  Future<void> setItemTrim(
    String pid, {
    required int startMs,
    required int endMs,
  }) async {
    final error = metadataError;
    if (error != null) throw error;
    setItemTrimCalls.add((pid: pid, startMs: startMs, endMs: endMs));
    final refusal = setItemTrimError;
    if (refusal != null) throw refusal;
    final end = endMs == 0 ? itemFileDurations[pid] ?? 0 : endMs;
    if (startMs == 0 && end == itemFileDurations[pid]) {
      itemTrims.remove(pid);
    } else {
      itemTrims[pid] = ItemTrim(startMs: startMs, endMs: end);
    }
    onItemTrimmed?.call();
  }

  @override
  Future<TagEditResult> setItemTag(
    String pid,
    String key, {
    required List<String> values,
    bool writeBack = false,
    bool lock = true,
    bool force = false,
  }) async {
    final error = metadataError;
    if (error != null) throw error;
    partWriteBacks.add((part: 'tag $key', writeBack: writeBack));
    (tagsByPid[pid] ??= {})[key] = List.of(values);
    return TagEditResult(
      key: key,
      stored: values.length,
      writeBackFailures: writeBack ? tagWriteBackFailures : const [],
    );
  }

  @override
  Future<void> clearItemTag(
    String pid,
    String key, {
    bool writeBack = false,
  }) async {
    partWriteBacks.add((part: 'untag $key', writeBack: writeBack));
    tagsByPid[pid]?.remove(key);
  }

  /// What [listTagsOwed] answers by pid. A pid with no entry owes nothing,
  /// and one mapped to null is left out, as one that is gone.
  final Map<String, TagsOwed?> tagsOwedByPid = {};
  final List<List<String>> listTagsOwedCalls = [];

  /// Thrown by [listTagsOwed] where set.
  WaxDeckApiException? listTagsOwedError;

  @override
  Future<List<TagsOwed>> listTagsOwed(List<String> pids) async {
    listTagsOwedCalls.add(List.of(pids));
    if (listTagsOwedError case final error?) throw error;
    return [
      for (final pid in pids)
        if (!tagsOwedByPid.containsKey(pid))
          TagsOwed(pid: pid, keys: const [], unwritten: false)
        else
          ?tagsOwedByPid[pid],
    ];
  }

  final List<
    ({String entityType, String entityPid, List<String> fields, bool locked})
  >
  setEntityLocksCalls = [];

  /// Locks as a person's, on the rows [entityCurationByKey] answers.
  @override
  Future<List<String>> setEntityLocks(
    String entityType,
    String entityPid, {
    required List<String> fields,
    required bool locked,
  }) async {
    final error = metadataError;
    if (error != null) throw error;
    setEntityLocksCalls.add((
      entityType: entityType,
      entityPid: entityPid,
      fields: List.of(fields),
      locked: locked,
    ));
    final key = '$entityType/$entityPid';
    final rows = [...?entityCurationByKey[key]];
    for (final field in fields) {
      final at = rows.indexWhere((row) => row.field == field);
      final was = at < 0 ? null : rows[at];
      final row = EntityCuratedField(
        field: field,
        value: was?.value,
        source: was?.source ?? 'tag',
        provider: was?.provider,
        providerName: was?.providerName,
        locked: locked,
        lockSource: locked ? 'user' : null,
        updatedAt: was?.updatedAt,
      );
      at < 0 ? rows.add(row) : rows[at] = row;
    }
    entityCurationByKey[key] = rows;
    return [
      for (final row in rows)
        if (row.locked) row.field,
    ]..sort();
  }

  /// Held open, a lock write waits on it: a save in flight.
  Completer<void>? setItemLocksGate;

  @override
  Future<List<String>> setItemLocks(
    String pid, {
    required List<String> fields,
    required bool locked,
  }) async {
    await setItemLocksGate?.future;
    setItemLocksCalls.add((pid: pid, fields: List.of(fields), locked: locked));
    final locks = lockedFieldsByPid[pid] ??= {};
    locked ? locks.addAll(fields) : locks.removeAll(fields);
    return locks.toList()..sort();
  }

  @override
  Future<MetadataEditResult> editEntity(
    String entityType,
    String entityPid, {
    required Map<String, String> edits,
    bool writeBack = false,
    bool lock = true,
    bool force = false,
  }) async {
    await editEntityGate?.future;
    final error = metadataError;
    if (error != null) throw error;
    entityEdits.add((
      entityType: entityType,
      entityPid: entityPid,
      edits: Map<String, String>.of(edits),
      writeBack: writeBack,
      lock: lock,
      force: force,
    ));
    final normalize = normalizeEntityEdit;
    final stored = <String, String>{
      for (final entry in edits.entries)
        entry.key: normalize == null
            ? entry.value
            : normalize(entry.key, entry.value),
    };
    (entityEditsByKey['$entityType/$entityPid'] ??= {}).addAll(stored);
    entityValuesByKey['$entityType/$entityPid']?.addAll(stored);
    // A write that does not lock takes the locks of what it wrote off.
    final rows = entityCurationByKey['$entityType/$entityPid'];
    if (rows != null && !lock) {
      entityCurationByKey['$entityType/$entityPid'] = [
        for (final row in rows)
          if (stored.containsKey(row.field))
            EntityCuratedField(
              field: row.field,
              value: stored[row.field],
              source: 'user',
              locked: false,
            )
          else
            row,
      ];
    }
    // The edit lands in the album the read surface answers, so a test can
    // save and then look at what a refetch brings back.
    if (entityType == 'album') {
      final album = albums[entityPid];
      if (album != null) {
        albums[entityPid] = _albumWith(album, stored);
      }
    }
    final canned = entityEditResult;
    if (canned != null) return canned;
    final survivor = entityEditMergesInto;
    if (survivor != null && edits['mbid'] == '') {
      return MetadataEditResult(applied: true, mergedInto: survivor);
    }
    return const MetadataEditResult(applied: true);
  }

  /// [album] as it reads once [stored] landed on it.
  static AlbumDetail _albumWith(
    AlbumDetail album,
    Map<String, String> stored, {
    List<AlbumGenre>? genres,
    int? trackCount,
  }) => AlbumDetail(
    pid: album.pid,
    title: album.title,
    sortKey: album.sortKey,
    mbid: stored['mbid'] ?? album.mbid,
    year: album.year,
    releaseGroupPid: album.releaseGroupPid,
    barcode: stored['barcode'] ?? album.barcode,
    label: stored['label'] ?? album.label,
    catalogNumber: stored['catalog_number'] ?? album.catalogNumber,
    media: stored['media'] ?? album.media,
    country: stored['country'] ?? album.country,
    releaseType: album.releaseType,
    genres: genres ?? album.genres,
    trackCount: trackCount ?? album.trackCount,
    mayCurate: album.mayCurate,
    mayFill: album.mayFill,
    itemCount: album.itemCount,
    totalDurationMs: album.totalDurationMs,
  );

  /// Every fill, in call order.
  final List<({String pid, bool writeBack})> albumFillCalls = [];

  /// The album fields the next [fillAlbumFromRelease] writes, which its
  /// default answer names.
  Map<String, String> albumFillValues = const {};

  /// What the next [fillAlbumFromRelease] answers in place of that.
  AlbumFill? albumFillResult;

  /// Holds [fillAlbumFromRelease] until completed, with the call already
  /// recorded.
  Completer<void>? albumFillGate;

  @override
  Future<AlbumFill> fillAlbumFromRelease(
    String pid, {
    bool writeBack = false,
  }) async {
    albumFillCalls.add((pid: pid, writeBack: writeBack));
    await albumFillGate?.future;
    final error = metadataError;
    if (error != null) throw error;
    final album = albums[pid];
    if (album != null) albums[pid] = _albumWith(album, albumFillValues);
    return albumFillResult ??
        AlbumFill(filled: [...albumFillValues.keys], unanswered: false);
  }

  final setKindCalls =
      <({List<String> pids, String mediaType, bool writeBack})>[];

  /// Starts a kind change: answers it running and lists it finished, the
  /// first item named under its new kind's prefix, unless a test put its
  /// own job in [jobs] first.
  @override
  Future<Job> setItemKind(
    List<String> pids, {
    required String mediaType,
    bool writeBack = false,
  }) async {
    final error = metadataError;
    if (error != null) throw error;
    setKindCalls.add((pids: pids, mediaType: mediaType, writeBack: writeBack));
    const pid = 'jb-01JZX5N8QW3F4V9T2B7KDKIND00';
    final first =
        '${mediaType == 'audiobook' ? 'bk' : 'tr'}-${pids.first.substring(3)}';
    if (!jobs.any((j) => j.pid == pid)) {
      jobs = [
        ...jobs,
        Job(
          pid: pid,
          kind: 'set-kind',
          state: 'done',
          result: {
            'converted': [first],
            'absorbed': {
              for (final p in pids.skip(1))
                '${mediaType == 'audiobook' ? 'tr' : 'bk'}-${p.substring(3)}':
                    first,
            },
            'created': const <String>[],
            'writeBackFailures': const <Object>[],
          },
        ),
      ];
    }
    return const Job(pid: pid, kind: 'set-kind', state: 'running');
  }

  /// Holds [detachItem] until completed.
  Completer<void>? detachGate;

  @override
  Future<DetachResult> detachItem(String pid, {bool writeBack = false}) async {
    await detachGate?.future;
    final error = metadataError;
    if (error != null) throw error;
    detachCalls.add((pid: pid, writeBack: writeBack));
    return detachResult ??
        DetachResult(
          itemPid: pid,
          oldAlbumPid: 'al-01JZX5N8QW3F4V9T2B7KDALBUM',
          newAlbumPid: 'al-01JZX5N8QW3F4V9T2B7KDLOOSE',
          stripsOwed: writeBack ? null : detachStripsOwed,
          valuesOwed: writeBack ? null : detachValuesOwed,
          readOnly:
              !writeBack &&
              (detachStripsOwed ?? detachValuesOwed) != null &&
              detachReadOnly,
        );
  }

  @override
  Future<EntityRenameResult> renameEntity(
    String entityType,
    String entityPid, {
    required Map<String, String> fields,
    bool writeBack = false,
    bool lock = true,
    bool force = false,
  }) async {
    await renameEntityGate?.future;
    final error = metadataError;
    if (error != null) throw error;
    renameEntityCalls.add((
      entityType: entityType,
      entityPid: entityPid,
      fields: Map<String, String>.of(fields),
      writeBack: writeBack,
      lock: lock,
      force: force,
    ));
    // The rename writes the keying fields onto every member and locks
    // them, exactly as the real one does, whichever branch it takes.
    for (final member
        in facetItems['$entityType ${entityPid.substring(3)}'] ??
            const <ItemSummary>[]) {
      (itemFieldsByPid[member.pid] ??= {}).addAll(fields);
      (lockedFieldsByPid[member.pid] ??= {}).addAll(fields.keys);
    }
    final canned = renameEntityResult;
    if (canned != null) return canned;
    // The default is the branch the row survives: the album read
    // answers the new title, so a test can rename and then refetch.
    if (entityType == 'album') {
      final album = albums[entityPid];
      if (album != null) {
        albums[entityPid] = AlbumDetail(
          pid: album.pid,
          title: fields['album'] ?? album.title,
          sortKey: album.sortKey,
          mbid: album.mbid,
          year: int.tryParse(fields['year'] ?? '') ?? album.year,
          releaseGroupPid: album.releaseGroupPid,
          barcode: album.barcode,
          label: album.label,
          catalogNumber: album.catalogNumber,
          media: album.media,
          country: album.country,
          genres: album.genres,
          trackCount: album.trackCount,
          mayCurate: album.mayCurate,
          mayFill: album.mayFill,
          itemCount: album.itemCount,
          totalDurationMs: album.totalDurationMs,
        );
      }
    }
    return EntityRenameResult(
      entityPid: entityPid,
      outcome: EntityRenameOutcome.renamed,
      members: albums[entityPid]?.itemCount ?? 0,
      credits: 0,
    );
  }

  /// How many times each entity's curation has been read, by
  /// `type/pid`.
  final Map<String, int> entityCurationReads = {};

  /// How many of an album's tracks have a file without its names, by pid.
  final Map<String, int> namesOwedByPid = {};

  @override
  Future<EntityCuration> getEntityCuration(
    String entityType,
    String entityPid,
  ) async {
    final key = '$entityType/$entityPid';
    entityCurationReads[key] = (entityCurationReads[key] ?? 0) + 1;
    final curated =
        entityCurationByKey[key] ??
        [
          for (final entry in (entityEditsByKey[key] ?? const {}).entries)
            EntityCuratedField(
              field: entry.key,
              value: entry.value,
              source: 'user',
              locked: true,
            ),
        ];
    final held = {
      for (final row in curated)
        if (row.field == 'mbid' || row.field == 'type')
          row.field: row.value ?? '',
      ...?entityValuesByKey[key],
    }..removeWhere((_, value) => value.isEmpty);
    return EntityCuration(
      values: held,
      curated: curated,
      namesOwed: namesOwedByPid[entityPid],
    );
  }

  @override
  Future<MetadataEditResult> setReleaseStatus(
    String pid, {
    required bool unofficial,
    bool writeBack = false,
  }) async {
    setReleaseStatusCalls.add((pid: pid, unofficial: unofficial));
    partWriteBacks.add((part: 'release status', writeBack: writeBack));
    unofficial ? unofficialPids.add(pid) : unofficialPids.remove(pid);
    return const MetadataEditResult(applied: true);
  }

  @override
  Future<String> rematchItem(String pid) async {
    final error = metadataError;
    if (error != null) throw error;
    rematchCalls.add(pid);
    final entry = ReviewEntry(
      id: 're-FAKE${reviewEntries.length}',
      kind: 'match',
      status: 'pending',
      mediaType: MediaType.music,
      origin: 'rematch',
      trackCount: 1,
      identifying: true,
      createdAt: DateTime.utc(2026, 7, 1),
    );
    reviewEntries = [...reviewEntries, entry];
    return entry.id;
  }

  /// Run as the enrichment lands, for a test that needs the stored
  /// fields to change under an open editor the way a real provider run
  /// changes them.
  void Function()? onEnrich;

  /// Holds [enrichItem] until completed.
  Completer<void>? enrichItemGate;

  /// Answered by [enrichItem] when set, instead of all it was asked for.
  EnrichItemResult? enrichItemResult;

  @override
  Future<EnrichItemResult> enrichItem(
    String pid, {
    required List<String> want,
    EnrichProposal? proposal,
  }) async {
    final error = metadataError;
    if (error != null) throw error;
    enrichItemCalls.add((pid: pid, want: List.of(want), proposal: proposal));
    onEnrich?.call();
    await enrichItemGate?.future;
    return enrichItemResult ?? EnrichItemResult(applied: List.of(want));
  }

  /// Served by [previewEnrichItem]; empty by default, the way a server
  /// with no injected providers answers.
  EnrichPreview enrichPreview = const EnrichPreview(
    skipped: ['cover: no provider'],
  );

  @override
  Future<EnrichPreview> previewEnrichItem(
    String pid, {
    required List<String> want,
  }) async {
    final error = metadataError;
    if (error != null) throw error;
    previewEnrichItemCalls.add((pid: pid, want: List.of(want)));
    return enrichPreview;
  }
}
