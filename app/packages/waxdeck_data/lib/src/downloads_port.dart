import 'dart:async';

import 'pending_frees.dart';

/// One downloaded backing file of an item: a track's only file, or one
/// part of a multi-file audiobook.
class LocalPart {
  const LocalPart({required this.path, this.durationMs});

  final String path;

  /// This file's own duration, as download-info reported it. Null when
  /// the catalog did not know it, and on records written before the
  /// field existed.
  final int? durationMs;
}

/// Everything offline playback needs for one item: its local files in
/// playback order, and the window for items carved out of a larger file.
class LocalPlayback {
  const LocalPlayback({required this.parts, this.spanStartMs, this.spanEndMs})
    : assert(parts.length > 0, 'an item with no local files is not playable');

  final List<LocalPart> parts;
  final int? spanStartMs;
  final int? spanEndMs;

  /// Whether these parts can be placed on the item's own timeline.
  ///
  /// A multi-part book plays as one timeline and a part's offset in it is
  /// the sum of the durations before it, so a single missing duration
  /// puts every later part somewhere wrong. Better to say the item cannot
  /// be sequenced - which plays its first file, the behaviour before
  /// durations were stored at all - than to resume a listener two hours
  /// from where they were.
  bool get sequenced =>
      parts.length > 1 && parts.every((p) => (p.durationMs ?? 0) > 0);

  /// The part containing [ms] on the item's own timeline, and the offset
  /// that part begins at.
  ///
  /// The first part for an item that is one file or cannot be sequenced,
  /// and the last for a position past the end - which is where a
  /// checkpoint written against a longer edition of the same book lands.
  LocalPartAt partAt(int ms) {
    if (!sequenced) {
      return LocalPartAt(index: 0, startMs: 0, part: parts.first);
    }
    var offset = 0;
    for (var i = 0; i < parts.length; i++) {
      final duration = parts[i].durationMs!;
      if (ms < offset + duration || i == parts.length - 1) {
        return LocalPartAt(index: i, startMs: offset, part: parts[i]);
      }
      offset += duration;
    }
    // Unreachable: the loop above returns on its last iteration, and
    // `sequenced` guarantees there is one.
    throw StateError('no part for position $ms');
  }
}

/// Where one part sits on its item's timeline.
class LocalPartAt {
  const LocalPartAt({
    required this.index,
    required this.startMs,
    required this.part,
  });

  final int index;
  final int startMs;
  final LocalPart part;
}

/// Why an item's download gave up.
enum DownloadFailure {
  /// The server no longer has it (not found, or gone).
  gone,

  /// The server refused it: forbidden, or a URL still refused once
  /// renewed.
  refused,

  /// This device could not keep it: no room left, or no leave to write.
  device,

  /// Anything else cut it short. A connection lost does not end it.
  interrupted,
}

/// What an item stands for until its server is asked again.
enum DownloadWait {
  /// For an answer: the server gave none, or not the file.
  server,

  /// For leave: the server says that the account may not download.
  leave,
}

/// What an app is to be woken for that its platform puts to sleep in the
/// background, timers and all, as soon as none of its transfers run.
enum WakeFor {
  /// A wait to be over before a server is asked again.
  retry,

  /// Wifi, or another connection nobody pays for by the byte.
  wifi,

  /// A charger.
  charger,

  /// A read to come to its end, which is all it is woken for.
  reading,
}

/// Progress of one item's download, 0..1 across all its files.
class DownloadProgress {
  const DownloadProgress({
    required this.pid,
    required this.fraction,
    required this.complete,
    this.failure,
    this.stopped = false,
    this.paused = false,
    this.waiting,
  });

  final String pid;
  final double fraction;
  final bool complete;

  /// Why the item gave up, when it did; waiting for [complete] alone
  /// would wait forever.
  final DownloadFailure? failure;

  bool get failed => failure != null;

  /// Its transfers ended with nothing kept, by a cancel or a removal, or
  /// there was nothing to fetch: neither complete nor a failure.
  final bool stopped;

  /// Held by [DownloadManagerPort.pause], its bytes kept. The event a
  /// resume sends carries the same [fraction] with this false.
  final bool paused;

  /// What it waits for before the server is asked again. Said once, with the
  /// same [fraction], and again with this null as it goes on.
  final DownloadWait? waiting;
}

/// What one downloaded or downloading item looks like to the manager
/// screen: what it holds on disk and how far along it is.
///
/// Deliberately per item rather than per file. The manager offers
/// removal, and removal is per item - a book's parts come and go
/// together - so a row is an item and its files are its bytes.
class DownloadedItem {
  const DownloadedItem({
    required this.pid,
    required this.sizeBytes,
    required this.files,
    required this.complete,
    this.title,
    this.paused = false,
    this.active = false,
    this.waiting,
  });

  final String pid;

  /// What the item was called as it was downloaded, which names one the
  /// library no longer lists.
  final String? title;

  /// Bytes this item's files occupy, as download-info declared them.
  /// Reported for pending files too, which is what makes the storage
  /// header add up to what the transfers are about to cost.
  final int sizeBytes;

  final int files;

  /// Every file is on disk.
  final bool complete;

  /// Held by [DownloadManagerPort.pause], which outlives a restart.
  final bool paused;

  /// The manager is moving it, or will on its own: queued, running,
  /// waiting out a retry or held by the transfer gate. False for rows
  /// nothing will move (a pause, a not-found that parked it, rows left
  /// with no transfer), which only a new [DownloadManagerPort.download]
  /// takes up again.
  final bool active;

  /// What it waits for while [active], as [DownloadProgress.waiting] says.
  final DownloadWait? waiting;
}

/// The WaxDeck-owned downloads interface (the community plugin stays
/// behind it, per repo policy). Downloads fetch original bytes through
/// media-token URLs, so no auth header plumbing reaches the plugin.
abstract interface class DownloadManagerPort {
  Future<void> download(String pid);

  /// Drops the item's local audio and the records pointing at it.
  ///
  /// Not the whole of un-downloading: the artwork store pins the item's
  /// cover when it is downloaded, and that pin is kept by PID in a table
  /// this package owns but this port knows nothing about. A caller that
  /// removes the audio and leaves the cover behind leaves files nothing
  /// short of a sign-out will reclaim, so remove them together
  /// (`ArtworkStore.unpin`).
  Future<void> remove(String pid);

  /// Frees what a commit promised to free for [pid] (see [PendingFrees]),
  /// and only that. Whether the promise still holds is decided here, in
  /// the manager's own chain and against what the device holds when this
  /// runs, so a request queued ahead of it has written its rows by then
  /// and takes the pid out of the promise: every byte kept. What is freed
  /// is the files the promise lists and no others.
  ///
  /// Answers null when nothing was owed, else the pinned covers the
  /// promise lists, which are the artwork store's to take
  /// (`ArtworkStore.unpinExact`) for the reason [remove] leaves them.
  Future<List<OwedPin>?> freeOwed(String pid);

  Future<LocalPlayback?> localFor(String pid);
  Future<bool> isComplete(String pid);
  Stream<DownloadProgress> get progress;

  /// Everything this device holds or is fetching, in no promised order.
  ///
  /// No free-space figure beside it: nothing in Dart answers how much room
  /// a volume has left. Recorded in deferred work.
  Future<List<DownloadedItem>> stored();

  /// [pid]'s entry in [stored], or null where the device holds none of it.
  Future<DownloadedItem?> storedItem(String pid);

  /// Stops an item's transfers and drops what of it landed, records
  /// included: a half-downloaded item is not a downloaded item.
  Future<void> cancel(String pid);

  /// Holds an item until [resume]: its running file pauses, keeping the
  /// bytes fetched so far, and nothing more of it starts. Answers false
  /// for an item with nothing left to fetch.
  Future<bool> pause(String pid);

  /// Lifts [pause], this run's or an earlier one's.
  Future<void> resume(String pid);

  /// Fires, at most once a run, when the platform lets the app say why it
  /// wants notifications before it asks a second time.
  Stream<void> get notificationRationale;

  /// Asks the platform for notifications, once the app has said why.
  Future<void> requestNotificationPermission();
}
