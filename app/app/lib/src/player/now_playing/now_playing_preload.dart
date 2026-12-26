part of '../now_playing_controller.dart';

/// The preload of what comes next, timeline recovery, and the summaries.
mixin _NowPlayingPreload on _NowPlayingCore, _NowPlayingPark {
  /// Keeps what the engine has prepared in step with what the queue says
  /// comes next.
  ///
  /// A request that arrives while an arm is in flight is remembered and
  /// run after it, never dropped: resolving one takes three round trips,
  /// and a queue edited inside that window would otherwise leave the
  /// engine holding an item nobody wants next until the next position
  /// tick, or for good if playback is paused.
  @override
  Future<void> _syncPreload() async {
    if (_arming) {
      _armAgain = true;
      // One preparing itself reads several things first, and is waited for no
      // longer than it is wanted.
      final preparing = _preparing;
      if (preparing != null &&
          preparing.queueId !=
              ref.read(queueControllerProvider).nextEntry?.queueId) {
        _dropPreparing();
      }
      return;
    }
    _arming = true;
    try {
      do {
        _armAgain = false;
        try {
          await _reconcilePreload();
        } on Object catch (error) {
          // Preloading is best effort by contract: a failure here costs
          // the seam and nothing else, since the item loads
          // on advance the way it always did. Swallowed here rather than
          // around the loop, so a queue edit that arrived while this was
          // failing is still run: it is the edit that has no other way
          // of being noticed, since a paused queue emits no ticks.
          debugPrint('preload skipped: $error');
          if (ref.mounted) _askLater();
        }
      } while (_armAgain && ref.mounted);
    } finally {
      _arming = false;
      _armAgain = false;
    }
  }

  Future<void> _reconcilePreload() async {
    // The queue has moved off the item still on the engine, and the start
    // under way says what is next once it has loaded.
    if (_startOut) return;
    final queue = ref.read(queueControllerProvider);
    final session = _session;
    // A book passes into its own next part before the queue's next entry.
    final rolls = session != null && session.isLoaded && session.hasNextPart;
    final next = rolls ? null : queue.nextEntry;
    final armed = _preload;
    final spoiled = _spoiled;
    final moved = _sought;
    _spoiled = null;
    _sought = false;
    if (armed != null) {
      if (armed != spoiled && _stands(armed, session, next, moved: moved)) {
        return;
      }
      // Cleared first, forgotten second: a clear that throws leaves the
      // engine holding the item, and the record has to say so or a
      // crossing into it arrives with nothing to identify it by.
      await _engine.clearPreload();
      // Crossed into, or gone with a load, while it cleared.
      if (!identical(_preload, armed)) return;
      _forgetPreload();
    }
    if (_refusedNext != null && _refusedNext != next?.queueId) {
      _refusedNext = null;
    }
    // Until media reaches the engine, its position and duration are the
    // previous item's: measuring them would arm against the wrong item's
    // remaining time, and the load that follows drops the preload at the
    // engine while the record here goes on claiming it. The same while a
    // load of the session's own replaces the media.
    if (session == null || !session.isLoaded || session.isMoving) return;
    if (rolls) {
      await _armPart(session);
      return;
    }
    final failed = _failedNext;
    if (failed != null &&
        failed.queueId == next?.queueId &&
        _armedNow().isBefore(failed.until)) {
      return;
    }
    // A timeline holds the next member in the stream already playing,
    // so there is nothing to fetch and nothing to gate: no lead, since
    // the media is here, and no metered check, since arming spends no
    // bytes. Ahead of the window check because a timeline engine has no
    // window - crossing is the server's arrangement, not a caller's.
    if (_feeder.holds(session)) {
      final armed = session.stopsAtEnd ? null : await _feeder.armNext();
      if (!ref.mounted || !identical(_session, session)) return;
      if (armed == null) return _playOut(session);
      final item = _known[armed.entry.pid] ?? await _resolve(armed.entry.pid);
      if (!ref.mounted || !identical(_session, session)) return;
      _preload = _Armed(armed.entry, item, at: _armedNow(), info: armed.info);
      return;
    }
    if (next == null || _refusedNext == next.queueId) return;
    // An engine that passes into nothing drops whatever this prepares, and
    // preparing it is three round trips and a minted stream token per
    // track. It advances on `completed` instead, which is the same path
    // a queue's last item takes. So does an episode left at its outro,
    // which never plays to where the engine would pass on.
    if (!SeamKind.values.any(_engine.supportsSeam) || session.endsEarly) {
      return;
    }
    // Too early to arm (a minted stream URL would age), or no length to
    // measure against.
    final remaining = session.mediaDuration - session.displayPosition;
    if (remaining <= Duration.zero || remaining > kPreloadLead) return;

    final epoch = _preloadEpoch;
    bool overtaken() =>
        !ref.mounted ||
        epoch != _preloadEpoch ||
        !identical(_session, session) ||
        ref.read(queueControllerProvider).nextEntry?.queueId != next.queueId;
    final downloads = ref.read(downloadManagerProvider);
    LocalPlayback? copy;
    if (_uncopiedNext != next.queueId) {
      copy = await downloads?.localFor(next.pid);
      if (!ref.mounted) return;
      if (copy == null) {
        _uncopiedNext = next.queueId;
        if (downloads != null) _watchDownload(downloads, next);
      }
    }
    // Asked at the moment of arming rather than held as state, and not
    // recorded as a refusal: a listener who walks indoors mid-track gets
    // the seam, and one who walks out does not. Refusing by queue id
    // would stick to the entry for as long as it stayed next. Not for a
    // download, whose bytes are here.
    if (copy == null && await _keptToWifi()) return;
    if (overtaken()) return;

    final item = await _resolve(next.pid);
    if (overtaken()) return;
    final seam = _seamInto(session, item);
    // Not over a timeline the item would be the start of: in a browser that
    // stream is what plays music with no gap or a fade, and one handed over to
    // never asks for it.
    if (seam == null || _feeder.takes(item)) return;
    if (item.mediaType != MediaType.music) {
      // Its own place is where it stands now, which only its end settles.
      if (item.pid == session.item.pid) return;
      await _armSession(next, item, seam);
      return;
    }
    // A downloaded next track is armed from its file, where that is one file:
    // nothing minted, nothing asked of the server.
    if (copy != null && copy.parts.length == 1) {
      final end = copy.spanEndMs;
      await _engine.preloadNext(
        Uri.file(copy.parts.first.path).toString(),
        clipStart: copy.spanStartMs == null
            ? null
            : Duration(milliseconds: copy.spanStartMs!),
        // An open end plays to the file's end, as a start of the copy does.
        clipEnd: end == null || end <= 0 ? null : Duration(milliseconds: end),
        seam: seam,
        speed: 1,
      );
      if (epoch != _preloadEpoch || !ref.mounted) return _dropStray();
      _preload = _Armed(next, item, at: _armedNow(), seam: seam, copy: copy);
      _watchDownload(downloads!, next);
      return;
    }
    final info = await ref
        .read(repositoryProvider)
        .getPlayInfo(
          next.pid,
          maxBitrateKbps: ref.read(streamMaxBitrateKbpsProvider),
          hls: _engine.playsHls ? true : null,
        );
    if (overtaken()) return;
    // Whatever the engine can seek. Where it plays HLS that includes a capped
    // stream, a presentation of the item: one listener's share a transcode
    // slot on the server, so a second costs none. An encode made as it is
    // listened to does, and in a browser that is what a capped stream is.
    if (!info.seekable) {
      _refusedNext = next.queueId;
      return;
    }
    await _engine.preloadNext(
      info.url,
      mimeType: info.mimeType,
      clipStart: info.spanStartMs == null
          ? null
          : Duration(milliseconds: info.spanStartMs!),
      clipEnd: info.spanEndMs == null
          ? null
          : Duration(milliseconds: info.spanEndMs!),
      seam: seam,
      // Whatever rate spoken word before it played at.
      speed: 1,
    );
    if (epoch != _preloadEpoch || !ref.mounted) return _dropStray();
    // Recorded even if the queue moved while that landed, because this
    // is what the engine holds, not what the queue wants: an edit inside
    // the window re-runs the reconcile, which drops it, and a crossing
    // that beats the reconcile still knows by identity which entry it
    // walked into.
    _preload = _Armed(next, item, at: _armedNow(), seam: seam, info: info);
  }

  DateTime _armedNow() => ref.read(wallClockProvider)();

  /// Whether the listener wants nothing prepared on the link there is now.
  Future<bool> _keptToWifi() async =>
      ref.read(preloadOnWifiOnlyProvider) &&
      await ref.read(connectivityProvider).cost() == ConnectionCost.metered;

  /// Lets go of what the engine took while everything prepared was being
  /// forgotten ([_forgetPreload]), which did not know of it yet.
  Future<void> _dropStray() async {
    if (ref.mounted) await _engine.clearPreload();
  }

  void _askLater() => _failedNext = (
    queueId: ref.read(queueControllerProvider).nextEntry?.queueId,
    until: _armedNow().add(kPrepareAgain),
  );

  /// Plays [session]'s item to its end on its own, where the rendered queue
  /// is about to run on into what is not to be heard after it. Under a fade
  /// that begins before the end, a stop at the end is never come to, and on
  /// repeat one every round would let a moment of it be heard. The item that
  /// follows starts by loading. One that cannot be had so is cut where the
  /// stream goes on. A track of seconds waits for the one before it to be over.
  Future<void> _playOut(PlaybackSession session) async {
    final seam = _feeder.seamAhead;
    if (seam == null ||
        seam.left > kPlayOutLead ||
        _feeder.fadeLeft > Duration.zero) {
      return;
    }
    if (!seam.fades &&
        !session.stopsAtEnd &&
        ref.read(queueControllerProvider).repeat != QueueRepeat.one) {
      return;
    }
    await _leaveStream(session);
    if (session.timeline != null && ref.mounted) _askLater();
  }

  /// Whether [armed] is still what should follow: the entry [next] (null
  /// while the book playing has parts left), by the seam wanted now, and,
  /// where the listener [moved], near enough to the end for what was minted
  /// for it to hold. Not asked at every tick: the item crossed into can tell
  /// where it stands before the crossing is told, and that is no move. A
  /// member of the rendered queue stands for as long as the queue does, and
  /// playback is to go on past the end of the item playing.
  bool _stands(
    _Armed armed,
    PlaybackSession? session,
    QueueEntry? next, {
    required bool moved,
  }) {
    if (session == null || !session.isLoaded) {
      return armed.part || armed.entry.queueId == next?.queueId;
    }
    final fresh = _armedNow().difference(armed.at) < kPreparedKeeps;
    if (armed.part) {
      return fresh &&
          session.hasNextPart &&
          !session.stopsAtEnd &&
          (!moved || session.leftOfPart <= kPreloadLead);
    }
    if (armed.entry.queueId != next?.queueId) return false;
    final seam = armed.seam;
    if (seam == null) return !session.stopsAtEnd;
    return fresh &&
        seam == _seamInto(session, armed.item) &&
        !_feeder.takes(armed.item) &&
        (!moved ||
            session.mediaDuration - session.displayPosition <= kPreloadLead);
  }

  /// The seam from what [session] plays into [item], as the engine can pass
  /// it; null prepares nothing.
  Seam? _seamInto(PlaybackSession session, ItemSummary item) => seamBetween(
    session.item,
    item,
    transitions: _transitions,
    stopArmed: session.stopsAtEnd,
    supports: _engine.supportsSeam,
    // A second under is how far apart two right measures of a file can be.
    endKnown:
        session.mediaDuration.inMilliseconds + 1000 >= session.item.durationMs,
  );

  /// Has a spoken [next] prepare itself: its speed, its place and what it
  /// plays from are its own ([SessionAhead.prepare]).
  Future<void> _armSession(QueueEntry next, ItemSummary item, Seam seam) async {
    final session = _build(item);
    final dropped = Completer<bool>();
    _preparing = (queueId: next.queueId, session: session, dropped: dropped);
    // Its reads can hang on a server that does not answer, which must not
    // keep what is next now waiting.
    final prepared = await Future.any([session.prepare(seam), dropped.future]);
    // Let go of meanwhile, session and all, perhaps with the engine already
    // reading what it asked for.
    if (_preparing?.session != session) {
      if (ref.mounted) await _engine.clearPreload();
      return;
    }
    _preparing = null;
    if (!prepared) {
      _refusedNext = next.queueId;
      unawaited(session.dispose());
      return;
    }
    final copy = session.copyPlayed;
    _preload = _Armed(
      next,
      item,
      at: _armedNow(),
      seam: seam,
      copy: copy,
      session: session,
    );
    final downloads = ref.read(downloadManagerProvider);
    if (copy != null && downloads != null) _watchDownload(downloads, next);
  }

  /// Prepares the next part of the book [session] plays, near the end of the
  /// one loaded. Parts join with nothing between them whatever the account's
  /// transitions, and one that cannot be prepared loads as this one ends.
  Future<void> _armPart(PlaybackSession session) async {
    if (!_engine.supportsSeam(SeamKind.gapless) || session.stopsAtEnd) return;
    final left = session.leftOfPart;
    if (left <= Duration.zero || left > kPreloadLead) return;
    final epoch = _preloadEpoch;
    if (session.copyPlayed == null && await _keptToWifi()) return;
    if (epoch != _preloadEpoch || !ref.mounted) return;
    if (!await session.prepareNextPart()) return;
    if (epoch != _preloadEpoch || !identical(_session, session)) {
      return _dropStray();
    }
    _preload = _Armed.part(_liveEntry!, session.item, at: _armedNow());
  }

  /// Watches [next]'s download while it is next: a download that ends
  /// (complete, failed, or stopped) under the copy armed for it drops that
  /// and arms what the store then holds; a refresh in progress or a pause
  /// leaves the armed file, which stays in place until the refresh lands.
  /// A download completing for it, found without one, looks it up again.
  void _watchDownload(DownloadManagerPort downloads, QueueEntry next) {
    if (_watchedNext == next.queueId) return;
    _watchedNext = next.queueId;
    unawaited(_downloadWatch?.cancel());
    _downloadWatch = downloads.progress.where((p) => p.pid == next.pid).listen((
      progress,
    ) {
      if (!ref.mounted) return;
      final armed = _preload;
      final ended = progress.complete || progress.failed || progress.stopped;
      if (armed != null &&
          armed.copy != null &&
          armed.entry.queueId == next.queueId) {
        if (!ended) return;
        _spoiled = armed;
      } else if (progress.complete && _uncopiedNext == next.queueId) {
        _uncopiedNext = null;
      } else {
        return;
      }
      unawaited(_syncPreload());
    });
  }

  /// The account's transitions changed, [seams] those between tracks. What is
  /// prepared is armed again by the seam wanted now. A queue rendered as one
  /// stream has its seams in it: it is rendered anew and the item playing goes
  /// on in that where it stands, or, with nothing to render any more, on its
  /// own.
  Future<void> _transitionsChanged({required bool seams}) async {
    await settled;
    if (!ref.mounted || _radioOwnsEngine) return;
    if (seams && _session != null && _feeder.reshape()) _spoiled = _preload;
    await _leaveRendering();
    if (ref.mounted) unawaited(_syncPreload());
  }

  /// Plays a member of the rendered queue on its own from where it stands,
  /// for a listener whose tracks have their pause back. One that cannot be
  /// had so plays on in the rendering, and the track after it asks again as
  /// it is crossed into.
  @override
  Future<void> _leaveRendering() async {
    final session = _session;
    if (session == null || _transitions.music != MusicTransition.standard) {
      return;
    }
    // A load under way can be into a rendering chosen a moment before.
    if (session.isMoving) {
      await session.landed;
      if (!ref.mounted) return;
    }
    if (_transitions.music != MusicTransition.standard ||
        !identical(_session, session) ||
        !_feeder.holds(session)) {
      return;
    }
    await _leaveStream(session);
  }

  Future<void> _leaveStream(PlaybackSession session) async {
    await session.leaveTimeline();
    if (!ref.mounted || !identical(_session, session)) return;
    if (session.timeline == null) _feeder.clear();
  }

  /// The loaded timeline stopped being servable: its token aged out, or
  /// the server let the render go. Re-minted and reloaded where the
  /// listener stands, keeping the listen session, which is the one
  /// mid-track reload this path allows.
  void _onTimelineLost(bool wasPlaying) {
    if (_radioOwnsEngine) return;
    _inFlight = _recoverTimeline(wasPlaying);
  }

  /// Re-mints where the listener stands, and starts the item the
  /// ordinary way when nothing could be re-minted.
  ///
  /// The fallback is the point: the stream that was playing is gone
  /// whatever happens next, so a mint that a 409, a transport failure
  /// or the server's cap turned down leaves nothing playing, no error
  /// pane, and a queue that never advances - a deck that has simply
  /// stopped, with nothing on screen to say so.
  ///
  /// A timeline lost again before playback proved itself is not minted
  /// once more ([PlaybackSession.mayRecover]): that entry starts on the
  /// ordinary path, so a rendering that keeps failing costs a mint or two
  /// rather than one per loss.
  Future<void> _recoverTimeline(bool wasPlaying) async {
    final began = _startToken;
    final queue = ref.read(queueControllerProvider);
    final session = _session;
    final spent = session != null && !session.mayRecover;
    if (spent) _feeder.clear();
    final recovered =
        !spent && await _feeder.onLost(session, resume: wasPlaying);
    // A station took the engine, or something else started or stopped,
    // while the mint was out: that owns the engine now, park included.
    if (recovered || _superseded(began) || _radioOwnsEngine) return;
    final entry = queue.currentEntry;
    if (entry == null) return;
    await _start(entry, useSavedPosition: true, ordinary: spent);
  }

  /// Lets go of what follows the item playing, at the engine too. One that
  /// will not is overtaken by whatever loads next.
  @override
  Future<void> _dropPreload() async {
    final held = _preload != null;
    _forgetPreload();
    if (!held) return;
    try {
      await _engine.clearPreload();
    } on Object catch (error) {
      debugPrint('preload kept: $error');
    }
  }

  /// Forgets what follows the item playing, for an engine that no longer
  /// holds it.
  @override
  void _forgetPreload() {
    _preloadEpoch++;
    _letGoOf(_preload);
    _preload = null;
    _dropPreparing();
  }

  void _dropPreparing() {
    final preparing = _preparing;
    if (preparing == null) return;
    _preparing = null;
    unawaited(preparing.session.dispose());
    preparing.dropped.complete(false);
  }

  /// Lets go of the session [armed] holds, which will not take over.
  @override
  void _letGoOf(_Armed? armed) => unawaited(armed?.session?.dispose());

  Future<ItemSummary> _resolve(String pid) async {
    final known = _known[pid];
    if (known != null) return known;
    final repository = ref.read(repositoryProvider);
    final item = await repository.getItem(pid);
    if (item.mediaType != MediaType.podcast) {
      _remember(pid, item);
      return item;
    }
    // An episode reached by pid alone (a queue handed over by another
    // device, a browse leaf on a head unit, a restored queue the mirror
    // could not name) arrives from `GET /items/{pid}` as a plain item
    // detail, which carries no show pid, and the per-show speed, trim,
    // and skip settings all hang off that. The episode endpoint carries
    // one, so it is worth the second round trip on the rare path that
    // has no summary in hand.
    try {
      final episode = await repository.getEpisode(pid);
      _remember(pid, episode);
      return episode;
    } on WaxDeckApiException {
      // The show's settings are a refinement; the episode still plays.
      _remember(pid, item);
      return item;
    }
  }

  /// Holds [item] for [pid] from a read, which a start overtaken meanwhile
  /// may be past caring about: the park naming [pid] still follows. Not
  /// once the container has gone.
  void _remember(String pid, ItemSummary item) {
    if (!ref.mounted) return;
    _known[pid] = item;
    _parkFollowsKnown();
  }

  /// Forgets summaries no queue needs any more: neither the queue in hand
  /// nor the one an undo would bring back. The cache is a convenience for
  /// those, not a catalog.
  void _prune(QueueState queue) {
    final keep = {...queue.pids, ...?queue.undo?.queue.pids};
    final playing = _session?.item.pid;
    if (playing != null) keep.add(playing);
    _known.removeWhere((pid, _) => !keep.contains(pid));
    _parkFollowsKnown();
  }
}
