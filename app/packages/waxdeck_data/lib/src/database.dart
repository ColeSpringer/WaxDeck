import 'package:drift/drift.dart';

part 'database.g.dart';

/// The catalog mirror: one row per item summary, the same shape the
/// sync endpoints deliver. The mirror mirrors the server's catalog
/// truth (missing items included); playability offline is a separate
/// question answered by the download records.
class MirrorItems extends Table {
  TextColumn get pid => text()();

  /// The bare ULID (the pid without its type prefix). Delete
  /// tombstones match on it, since a tombstone's prefix is not
  /// significant once the item is gone.
  TextColumn get ulid => text()();
  TextColumn get mediaType => text()();
  TextColumn get title => text()();
  TextColumn get artist => text().nullable()();
  TextColumn get album => text().nullable()();
  IntColumn get durationMs => integer()();

  /// The key the catalog sorts the title by, for ordered offline
  /// browsing; the lowercase title where the server sent none.
  TextColumn get sortKey => text()();

  /// Where the artist and the album lead, and an episode's show, so that
  /// an item read from here links and plays as the server's own row does.
  /// Null where the item has none.
  ///
  /// Last on purpose, for the reason [DownloadRecords.durationMs] gives.
  TextColumn get artistPid => text().nullable()();
  TextColumn get albumPid => text().nullable()();
  TextColumn get showPid => text().nullable()();

  /// The stretch of its file the item plays, as its summary states it, which
  /// the downloads of it take from here. Null for one that plays its file
  /// whole. Last, for [DownloadRecords.durationMs]'s reason.
  IntColumn get spanStartMs => integer().nullable()();
  IntColumn get spanEndMs => integer().nullable()();

  @override
  Set<Column> get primaryKey => {pid};

  @override
  List<Set<Column>> get uniqueKeys => [
    {ulid},
  ];
}

/// The caller's own play states, fed by the server sync stream and by
/// optimistic local writes while offline.
class MirrorPlayStates extends Table {
  TextColumn get pid => text()();
  IntColumn get positionMs => integer().withDefault(const Constant(0))();
  BoolColumn get played => boolean().withDefault(const Constant(false))();
  BoolColumn get finished => boolean().withDefault(const Constant(false))();
  IntColumn get playCount => integer().withDefault(const Constant(0))();
  BoolColumn get starred => boolean().withDefault(const Constant(false))();
  IntColumn get rating => integer().nullable()();
  DateTimeColumn get updatedAt => dateTime().nullable()();

  /// When the last counted play was, for the facts sheet read offline.
  /// Null on a state nobody has finished, and on one marked played by
  /// hand, which raises the count and stamps no time.
  ///
  /// Last on purpose, for the reason [DownloadRecords.durationMs] gives.
  DateTimeColumn get lastPlayedAt => dateTime().nullable()();

  @override
  Set<Column> get primaryKey => {pid};
}

/// The caller's audiobook bookmarks, keyed to the account that made
/// them: those the server holds (`synced`), those made while it could
/// not be reached (`pending`), and those it refused (`refused`).
class MirrorBookmarks extends Table {
  /// The bookmark's pid, minted by the server or, offline, by the client.
  TextColumn get id => text()();
  TextColumn get owner => text()();
  TextColumn get bookPid => text()();
  IntColumn get positionMs => integer()();
  TextColumn get note => text().nullable()();
  DateTimeColumn get createdAt => dateTime()();
  TextColumn get syncState => text()();

  /// The server's sentence and error code, on a refused mark.
  TextColumn get refusal => text().nullable()();
  TextColumn get refusalCode => text().nullable()();

  @override
  Set<Column> get primaryKey => {id};
}

/// The two opaque sync cursors; a single row.
class SyncCursors extends Table {
  IntColumn get id => integer().withDefault(const Constant(1))();
  TextColumn get catalogSince => text().nullable()();
  TextColumn get serverSince => text().nullable()();

  /// The account [serverSince] was walked for: another's walk skipped
  /// this account's events.
  TextColumn get serverAccount => text().nullable()();

  @override
  Set<Column> get primaryKey => {id};
}

/// Queued offline mutations, replayed in insertion order on reconnect.
/// recordedAt rides the replay so the server reconciles per medium
/// instead of applying stale state blindly.
class OutboxMutations extends Table {
  IntColumn get id => integer().autoIncrement()();

  /// `position`, `star`, `rating`, `entity-star`, `entity-rating`,
  /// `prefs`, `bookmark-create`, or `bookmark-delete`.
  TextColumn get kind => text()();
  TextColumn get pid => text()();
  IntColumn get positionMs => integer().nullable()();
  BoolColumn get starred => boolean().nullable()();

  /// The rating value for `rating` entries; null clears the rating.
  IntColumn get rating => integer().nullable()();
  DateTimeColumn get recordedAt => dateTime()();

  /// A mutation with no typed column of its own, as JSON: a `prefs` entry's
  /// patch, or a bookmark write. Last for [DownloadRecords.durationMs]'s reason.
  TextColumn get payload => text().nullable()();

  /// The account that queued it, sent only for that account; null on
  /// what an older build queued.
  TextColumn get owner => text().nullable()();
}

/// Queued listen sessions. The session id is the idempotency key, so a
/// flush that races a retry can never double-count server-side.
class OutboxListens extends Table {
  TextColumn get sessionId => text()();
  TextColumn get pid => text()();
  DateTimeColumn get startedAt => dateTime()();
  IntColumn get msPlayed => integer()();
  BoolColumn get finished => boolean().withDefault(const Constant(false))();
  TextColumn get client => text().withDefault(const Constant(''))();

  /// Time the listener did not sit through (silence trimming, speed
  /// above 1x). Null when neither applied, matching the wire field.
  IntColumn get skippedMs => integer().nullable()();

  /// As [OutboxMutations.owner].
  TextColumn get owner => text().nullable()();

  @override
  Set<Column> get primaryKey => {sessionId};
}

/// Downloaded originals, keyed by pid and file position. essenceHash is
/// the content key: a retag or move changes neither it nor the local
/// bytes, so neither forces a re-download.
class DownloadRecords extends Table {
  TextColumn get pid => text()();
  IntColumn get fileIndex => integer()();
  TextColumn get essenceHash => text()();
  TextColumn get etag => text()();
  TextColumn get fileName => text()();
  TextColumn get localPath => text()();
  IntColumn get sizeBytes => integer()();

  /// `pending` while the file waits or moves, `paused` while the
  /// listener holds its item, `complete` when the bytes are on disk.
  TextColumn get state => text()();

  /// The stretch of the file its item plays: as download-info gave it, and
  /// from then on as the sync brings the item.
  IntColumn get spanStartMs => integer().nullable()();
  IntColumn get spanEndMs => integer().nullable()();

  /// This file's own duration, as download-info reported it. Null when
  /// the catalog did not know it, and on records written before the
  /// field existed. It is what places a book-timeline position in one
  /// part of a multi-file book with the server unreachable: a part's
  /// offset is the sum of the durations before it, so one missing value
  /// makes the whole item unsequenceable rather than slightly wrong.
  ///
  /// Last on purpose, like every other column a migration added:
  /// `ALTER TABLE ADD COLUMN` appends, so a column declared in the
  /// middle here would sit in a different position on an upgraded
  /// database than on a fresh one. The equivalence test in
  /// `schema_migration_test.dart` catches exactly that, and did.
  IntColumn get durationMs => integer().nullable()();

  /// The address of the server the file came from: the one whose
  /// download-info it was fetched under (`WaxDeckRepository.baseUrl`), or
  /// one whose snapshot has listed its item since, under any prefix, since
  /// ULIDs never repeat across catalogs. A re-mirror asks only that server
  /// whether the item is gone for good, so no other catalog's answer can
  /// free it. Null on a row from before the field until a snapshot lists
  /// its item. Last, for [durationMs]'s reason.
  TextColumn get server => text().nullable()();

  /// What the item was called as it was downloaded, for a screen to name it
  /// by while the mirror has no row of it: in the trash, or back in review.
  /// Last, for [durationMs]'s reason.
  TextColumn get title => text().nullable()();

  @override
  Set<Column> get primaryKey => {pid, fileIndex};
}

/// The local play queue, one row per entry. Rows are the queue the
/// listener would see: [position] is the play order the queue screen
/// renders and the order a Connect load serializes to, [sourceRank] is
/// the order the queue was built in, which is what un-shuffling
/// restores. A pid may repeat (a playlist may name the same track
/// twice), so [queueId] is the identity; it is the in-memory queue's
/// own id, written through rather than minted here, and a save replaces
/// every row rather than working out which ones moved.
class QueueEntries extends Table {
  TextColumn get queueId => text()();
  TextColumn get pid => text()();
  IntColumn get position => integer()();
  IntColumn get sourceRank => integer()();

  @override
  Set<Column> get primaryKey => {queueId};
}

/// Everything about the persisted queue that is not an entry; a single
/// row. Positions are deliberately absent: the checkpointed play state
/// (server-side, mirrored locally) already answers where the current
/// item stands, and a second copy here could only disagree with it.
class QueueMeta extends Table {
  IntColumn get id => integer().withDefault(const Constant(1))();
  IntColumn get currentIndex => integer().withDefault(const Constant(0))();
  BoolColumn get shuffled => boolean().withDefault(const Constant(false))();

  /// `off`, `all`, or `one`, matching the Connect command vocabulary.
  TextColumn get repeat => text().withDefault(const Constant('off'))();

  /// Provenance: what the queue was built from, for the "Playing from
  /// [source]" line and the restore offer.
  TextColumn get sourceKind => text().withDefault(const Constant('unknown'))();
  TextColumn get sourceLabel => text().withDefault(const Constant(''))();
  TextColumn get sourcePid => text().nullable()();

  /// True for a window over a scope larger than the queue cap (shuffle
  /// all), which is refilled as it drains rather than being the whole
  /// truth.
  BoolColumn get sourceRolling =>
      boolean().withDefault(const Constant(false))();

  /// The next value the queue-id counter will mint, so a restored queue
  /// cannot hand an old id to a new entry.
  IntColumn get nextQueueId => integer().withDefault(const Constant(0))();
  DateTimeColumn get updatedAt => dateTime()();

  /// Where the source's own listing stood when the window was cut, so a
  /// restored rolling queue can draw the next page instead of ending at
  /// the cap. Opaque: keyset cursors are the server's to shape, and the
  /// empty string means "no more was ever asked for".
  ///
  /// Read and written by [StoredQueue] already; what does not fill it
  /// yet is `QueueState.toStored`, since nothing on the queue side pages
  /// a source. That is the one remaining step, and it is a queue-UI one.
  ///
  /// Out of reading order, and deliberately: `ALTER TABLE ADD COLUMN`
  /// appends, so a column added after a table shipped goes last here too
  /// or an upgraded database and a fresh one differ in column order.
  /// (`skippedMs` on the listen outbox is the same, for the same
  /// reason.)
  TextColumn get sourceCursor => text().withDefault(const Constant(''))();

  @override
  Set<Column> get primaryKey => {id};
}

/// Artwork kept on disk for offline use, one row per pid and size rung.
/// Written by the artwork store's pin path and read when the app is
/// offline; unpinned art is the HTTP cache's business, not this table's.
class ArtworkPins extends Table {
  TextColumn get pid => text()();
  IntColumn get sizePx => integer()();

  /// The art URL the bytes came from, so a revalidation asks for the
  /// same variant rather than whatever the item's front slot became.
  TextColumn get artUrl => text()();
  TextColumn get etag => text()();
  TextColumn get localPath => text()();
  IntColumn get sizeBytes => integer()();
  DateTimeColumn get pinnedAt => dateTime()();

  @override
  Set<Column> get primaryKey => {pid, sizePx};
}

/// Per-device preferences, as opaque key/value pairs.
///
/// Deliberately not typed columns. The settings surface names ten of
/// these already and every phase adds more, and a typed column means a
/// schema migration per preference; the controller that reads a key is
/// the one place that knows what its value means, so that is where the
/// typing lives. Nothing synced belongs here - the server-side
/// preference document is a different store with a different scope.
class ClientSettings extends Table {
  TextColumn get key => text()();
  TextColumn get value => text()();

  @override
  Set<Column> get primaryKey => {key};
}

/// The client-side database behind the sync engine and downloads.
@DriftDatabase(
  tables: [
    MirrorItems,
    MirrorPlayStates,
    MirrorBookmarks,
    SyncCursors,
    OutboxMutations,
    OutboxListens,
    DownloadRecords,
    QueueEntries,
    QueueMeta,
    ArtworkPins,
    ClientSettings,
  ],
)
class MirrorDatabase extends _$MirrorDatabase {
  MirrorDatabase(super.executor);

  /// True once [close] was called. The sync engine's outbox writes gate
  /// on this - a write racing teardown has nowhere to land once the
  /// mirror is gone - and it has to be this database's own state: the
  /// engine's lifetime is shorter (a server address change rebuilds it
  /// while the mirror stays open), so engine disposal is the wrong key.
  bool get closed => _closed;
  var _closed = false;

  @override
  Future<void> close() {
    // Set before the first await, so a teardown sweep's synchronous
    // close call is visible to any write that resumes after it.
    _closed = true;
    return super.close();
  }

  /// Forgets everything this device holds for its server, in one
  /// transaction. [ClientSettings] describe the device, which sign-out
  /// keeps, and stay - bar the `waxdeck.sync.` rows the sync keeps there
  /// about the server's items (what it still has to ask, and the frees it
  /// owes), which go with the rest of what the server gave. Downloaded
  /// files are the caller's to unlink first.
  Future<void> wipe() => transaction(() async {
    for (final table in <TableInfo<Table, Object?>>[
      mirrorItems,
      mirrorPlayStates,
      mirrorBookmarks,
      syncCursors,
      outboxMutations,
      outboxListens,
      downloadRecords,
      queueEntries,
      queueMeta,
      artworkPins,
    ]) {
      await delete(table).go();
    }
    await (delete(clientSettings)..where(
          (t) =>
              t.key.isBiggerOrEqualValue('waxdeck.sync.') &
              t.key.isSmallerThanValue('waxdeck.sync/'),
        ))
        .go();
  });

  @override
  int get schemaVersion => 13;

  @override
  MigrationStrategy get migration => MigrationStrategy(
    onUpgrade: (m, from, to) async {
      if (from < 2) {
        await m.addColumn(outboxListens, outboxListens.skippedMs);
        await m.createTable(queueEntries);
        await m.createTable(queueMeta);
        await m.createTable(artworkPins);
      }
      if (from < 3) {
        await m.createTable(clientSettings);
        // Only for a database that already had the table. Guards are
        // cumulative, and `createTable` above builds today's shape, not
        // the shape v2 shipped - so a v1 install has just been given a
        // queue_meta that carries this column already, and adding it
        // again is a duplicate-column error rather than a no-op. Every
        // later step that adds a column to a table an earlier step
        // creates has to say which versions it means; the fresh-install
        // equivalence test is what catches forgetting to.
        if (from >= 2) {
          await m.addColumn(queueMeta, queueMeta.sourceCursor);
        }
      }
      if (from < 4) {
        // No version guard needed here, unlike the step above:
        // download_records is a v1 table, so every upgrade path arrives
        // with it already built and missing this column.
        await m.addColumn(downloadRecords, downloadRecords.durationMs);
      }
      if (from < 5) {
        // mirror_play_states is a v1 table, so this needs no version
        // guard for the reason the step above gives.
        await m.addColumn(mirrorPlayStates, mirrorPlayStates.lastPlayedAt);
      }
      if (from < 6) {
        // outbox_mutations is a v1 table too.
        await m.addColumn(outboxMutations, outboxMutations.payload);
      }
      if (from < 7) {
        await m.createTable(mirrorBookmarks);
        // All three are v1 tables. A cursor with no account mints again,
        // which is what fills the marks already on the server.
        await m.addColumn(syncCursors, syncCursors.serverAccount);
        await m.addColumn(outboxMutations, outboxMutations.owner);
        await m.addColumn(outboxListens, outboxListens.owner);
      }
      if (from < 8) {
        // No table changed; what a mirror row's sort_key holds did, from a
        // bare lowercase title to the catalog's key, and one ordered
        // column must not hold both. The catalog cursor is the mirror's
        // only marker, so clearing it has the next sync snapshot every
        // row afresh in one transaction. Nothing else is touched: the
        // downloads, play states, outbox and queue are the user's.
        await customStatement('UPDATE sync_cursors SET catalog_since = NULL');
      }
      if (from < 9) {
        // download_records is a v1 table. A row from before names no
        // server, so no re-mirror asks after it until a snapshot lists it.
        await m.addColumn(downloadRecords, downloadRecords.server);
      }
      if (from < 10) {
        // mirror_items is a v1 table. The rows know no ids until the
        // server is asked for them again, so the catalog cursor goes, as
        // in the v8 step.
        await m.addColumn(mirrorItems, mirrorItems.artistPid);
        await m.addColumn(mirrorItems, mirrorItems.albumPid);
        await customStatement('UPDATE sync_cursors SET catalog_since = NULL');
      }
      if (from < 11) {
        // The same table and the same resnapshot, for an episode's show.
        await m.addColumn(mirrorItems, mirrorItems.showPid);
        await customStatement('UPDATE sync_cursors SET catalog_since = NULL');
      }
      if (from < 12) {
        // download_records is a v1 table.
        await m.addColumn(downloadRecords, downloadRecords.title);
        await customStatement(
          'UPDATE download_records SET title = (SELECT title FROM mirror_items '
          'WHERE mirror_items.pid = download_records.pid)',
        );
      }
      if (from < 13) {
        // As in the v10 step: the resnapshot fills the rows, and with them
        // the downloads of what was trimmed since.
        await m.addColumn(mirrorItems, mirrorItems.spanStartMs);
        await m.addColumn(mirrorItems, mirrorItems.spanEndMs);
        await customStatement('UPDATE sync_cursors SET catalog_since = NULL');
      }
    },
  );
}
