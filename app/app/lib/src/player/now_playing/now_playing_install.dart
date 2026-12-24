part of '../now_playing_controller.dart';

/// Starting an entry, adopting a crossing, and letting a session go.
mixin _NowPlayingInstall
    on
        _NowPlayingCore,
        _NowPlayingPark,
        _NowPlayingTransport,
        _NowPlayingFailure,
        _NowPlayingPreload {
  /// Starts [entry].
  ///
  /// [useSavedPosition] is where the "music never resumes mid-track"
  /// policy lives, and it lives here rather than in [PlaybackSession]:
  /// the session's job is to honour the position it is handed, and six
  /// other callers rely on it reading the checkpoint when it is handed
  /// none. A parameter rather than a pending flag, deliberately -
  /// `build` defers its first start to a microtask, and a flag set
  /// before that microtask would be consumed by whatever started in
  /// between and resume the wrong item mid-track.
  ///
  /// Spoken word is untouched whatever the flag says: a book and a
  /// podcast come back to their checkpoints, which is what a checkpoint
  /// is for. Music starts at the head, a track of any length: the flag is
  /// how a queue put back, and a card for a longer track part way through
  /// ([_NowPlayingQueue.play]), ask for its place.
  ///
  /// Precedence: `_pendingPositionMs` still wins over both.
  /// `undoReplace`, `playPids(positionMs:)` and resume-after-error all
  /// set it and all mean it.
  @override
  Future<void> _start(
    QueueEntry entry, {
    bool useSavedPosition = false,
    bool ordinary = false,
  }) async {
    final token = ++_startToken;
    _starting = token;
    _endWait();
    _unplayable = null;
    final owed = _pendingRest;
    _pendingRest = null;
    _setPark(null);
    if (entry.queueId != _sessionEntryId) _sessionEntryLoaded = false;
    _sessionEntryId = entry.queueId;
    if (_letGo?.entry.pid != entry.pid) _letGo = null;
    var positionMs = _pendingPositionMs;
    final useSaved = useSavedPosition || _pendingUseSaved;
    _entryUseSaved = useSaved;
    // A seek held for a start this one replaces did not land there.
    _settleStartSeek(null);
    _startPlays = !_pendingPaused;
    _startInstalled = false;
    _republishOpening();
    _entryPositionMs = positionMs;
    _pendingPositionMs = null;
    _pendingPaused = false;
    state = NowPlaying(entry: entry, item: _known[entry.pid], loading: true);
    TimelineSlot? slot;
    var installed = false;
    try {
      // Live radio bypasses sessions; loading an item takes the engine
      // back, so the radio surface must stop claiming it - and stop its
      // sound. Awaited, and inside the try, because the interrupt is the
      // start's first act on the engine: a station audibly playing
      // through the round trips below is the seam showing, and a start
      // that dies before its session exists has no other teardown that
      // would ever silence it. The ordering is total from here: engine
      // idle, then resolve, then session start, then load.
      await ref.read(radioPlaybackProvider.notifier).interrupt();
      if (_superseded(token)) return;
      // The load drops whatever was prepared behind the outgoing item. Let
      // go of now rather than then: the outgoing item can end while this one
      // resolves, and what it would run into is not what is to be heard.
      // Above the resolve, so a resolve that throws cannot leave a stale
      // record suppressing the next legitimate arm.
      unawaited(_dropPreload());
      final item = await _resolve(entry.pid);
      if (_superseded(token)) return;
      if (owed != null && !pausesBetween(owed.after, item, _transitions)) {
        owed.rest.end();
      }
      // Named as soon as it resolves rather than once it loads.
      if (state.item == null) {
        state = NowPlaying(entry: entry, item: item, loading: true);
      }
      // Music starts at the head. Skipping away from a track and back is
      // a fresh play rather than a resume, and so is tapping a track in
      // a listing you had heard half of; the exceptions all say so
      // through [useSavedPosition]. Told to the session as an explicit
      // zero rather than by leaving it null, which is what asks the
      // session to go and read the checkpoint. Spoken word passes null
      // and keeps resuming.
      if (positionMs == null &&
          !useSaved &&
          item.mediaType == MediaType.music) {
        positionMs = 0;
      }
      final before = _before(entry);
      final sameEntry = before?.entry.queueId == entry.queueId;
      final marked = before != null && before.session.marked;
      // The mark's own write is what the store would say.
      if (marked && sameEntry) positionMs ??= before.atMs;
      // The head, not "unspecified": a retry after a failed start would
      // otherwise read the checkpoint and resume music mid-track.
      _entryPositionMs = positionMs;
      // Minted here rather than inside the session: the queue is what
      // gets rendered, and the queue is this layer's. Null everywhere
      // the ordinary per-item path applies, which is everywhere but a
      // browser playing music gaplessly or crossfaded.
      slot = ordinary
          ? null
          : await _feeder.slotFor(
              entry,
              item,
              ref.read(queueControllerProvider),
            );
      if (_superseded(token)) return;
      final farewell = _farewellFor(entry, positionMs: positionMs);
      final session = _build(
        item,
        initialPositionMs: positionMs,
        // The same item taken up again or started over: a read would find
        // what the session before this one wrote. A new entry resuming at
        // the stored place takes its earlier place from there too.
        placeBeforeMs: sameEntry || positionMs != null
            ? (marked ? 0 : before?.placeMs)
            : null,
        marked: marked && sameEntry && positionMs != null,
        timeline: slot,
        entry: entry,
      );
      // The engine's owner changes as start() begins, so the outgoing
      // session flushes its final checkpoint and listen report without
      // stopping media it no longer owns. A press from outside before
      // this point changed how the start lands; one after it reaches the
      // session, which folds it into its own load.
      final starting = session.start(
        autoplay: _startPlays ?? true,
        after: owed?.rest,
      );
      _install(session, entry, farewell);
      _startInstalled = installed = true;
      _settleStartSeek(session);
      await starting;
      if (_superseded(token)) return;
      // The stream this start asked for is loaded and fetching, which
      // is when a rendering the feeder handed off to make room for it
      // is safe to let go of.
      _feeder.started();
      _skipRun = 0;
      // A row read again while this loaded is the one to draw.
      final named = switch (_known[entry.pid]) {
        final held? when held.mediaType == item.mediaType => held,
        _ => item,
      };
      state = NowPlaying(entry: entry, item: named, session: session);
      _sessionEntryLoaded = true;
      // The place it read for itself is known now, and one that landed
      // paused has nothing else to report it by.
      if (positionMs == null) _connect.onPlaybackChanged();
      await _syncPreload();
    } on Object catch (error) {
      if (_superseded(token)) return;
      // The pane stays terse; the console carries the real failure so
      // field reports and browser tests can see it.
      debugPrint('playback start failed: $error');
      // Installed before it was known to work, so that the outgoing
      // session could let go while this one loaded: it has to let go
      // too, or Connect keeps reporting an endpoint playing an item that
      // never loaded, and anything reaching for the live session finds
      // one that cannot drive the engine. One that failed before that lets
      // go of the entry it took the place of.
      unawaited(
        _release(
          _session,
          installed
              ? _Farewell.stop
              : _farewellFor(entry, positionMs: positionMs),
        ),
      );
      _setSession(null);
      _settleStartSeek(null);
      if (slot != null) {
        // The rendering is what would not load, a stream every member of
        // the queue shares, not this item: it is let go of and the item
        // starts the ordinary way, where a skip would spend the queue and
        // a retry would be handed the same rendering back.
        _feeder.clear();
        if (error case MediaTrouble(:final refusal?)) {
          _feeder.onLoadRefused(refusal);
        }
        _pendingPositionMs = _entryPositionMs;
        _pendingPaused = !(_startPlays ?? true);
        await (_inFlight = _start(
          entry,
          useSavedPosition: useSaved,
          ordinary: true,
        ));
        return;
      }
      _startFailed(
        entry,
        _known[entry.pid],
        error,
        meantToPlay: _startPlays ?? true,
      );
    } finally {
      // Only if it is still this start's window: a newer one that
      // superseded this has its own to close.
      if (_starting == token) {
        _starting = null;
        _startPlays = null;
        _republishOpening();
      }
    }
  }

  /// Takes over the media the engine is already playing, after it crossed
  /// out of the previous item and into this one ([armed]: a stream, or a
  /// device copy).
  @override
  Future<void> _adopt(QueueEntry entry, _Armed armed) async {
    // The same bail every other start-class entry point has: radio took
    // the engine between the crossing and the queue catching up, so the
    // stream is the station's and there is nothing of this item's to
    // adopt. A session built here would run its checkpoint timer
    // against the radio stream and write this item's pid at the
    // station's position.
    if (_radioOwnsEngine) return _letGoOf(armed);
    final token = ++_startToken;
    _starting = token;
    _dropStartIntent();
    _setPark(null);
    if (entry.queueId != _sessionEntryId) _sessionEntryLoaded = false;
    _sessionEntryId = entry.queueId;
    _entryPositionMs = null;
    _entryUseSaved = false;
    var installed = false;
    try {
      final item = _known[entry.pid] ?? armed.item;
      // A replacement timeline minted while the outgoing one played is
      // swapped in here, at the seam that is happening now, before the
      // session that will own the media exists. Nothing to do in the
      // ordinary case, where the crossing was inside the timeline
      // already loaded.
      final swapped = await _feeder.settleSwap(entry);
      if (_superseded(token)) return;
      if (!swapped) {
        // A replacement always carries a new URL, so the swap tore the
        // outgoing stream down before it failed. There is nothing left
        // to adopt: this is a start.
        await _start(entry);
        return;
      }
      final session =
          armed.session ??
          _build(item, timeline: _feeder.slotAt(entry), entry: entry);
      final adopting = switch (armed) {
        _Armed(session: _?) => Future<void>.sync(() => session.takeOver()),
        _Armed(:final copy?) => session.adoptCopy(copy),
        _ => session.adopt(armed.info!),
      };
      _install(session, entry, _farewellFor(entry, positionMs: 0));
      installed = true;
      // Published as soon as the session exists rather than once it
      // settles: the item is already playing and this session speaks
      // for it from here, so a crossing with the summary in hand
      // publishes exactly once, whole, with no frame in between where
      // the transport has nothing to bind to.
      _skipRun = 0;
      state = NowPlaying(entry: entry, item: item, session: session);
      _sessionEntryLoaded = true;
      await adopting;
      if (_superseded(token)) return;
      await _leaveRendering();
      if (_superseded(token)) return;
      await _syncPreload();
    } on Object catch (error) {
      if (_superseded(token)) return;
      debugPrint('playback rollover failed: $error');
      unawaited(
        _release(
          _session,
          installed ? _Farewell.stop : _farewellFor(entry, positionMs: 0),
        ),
      );
      _setSession(null);
      // A roll-over is playback already running.
      _startFailed(entry, _known[entry.pid], error, meantToPlay: true);
    } finally {
      if (!installed) _letGoOf(armed);
      if (_starting == token) _starting = null;
    }
  }

  /// Radio has taken the engine. The item playing lets go now, while
  /// the position is still its own: leaving it subscribed would count
  /// the station's stream as time listened to the item, checkpoint the
  /// item's pid at the station's position, and report it finished when
  /// the stream dropped. The queue keeps its entry, parked: no surface
  /// names it as playing, and nothing restarts it, because that would
  /// load over the radio the listener just chose.
  ///
  /// The token bump is unconditional, session or none: a start still
  /// resolving has no session installed yet, and guarding the bump on
  /// one let exactly that start wake up unsuperseded and load its item
  /// over the station that had just won the engine. Only the farewell
  /// is session-shaped, so only it stays behind the guard.
  void _handOverToRadio() {
    _startToken++;
    _dropStartIntent();
    // A failed start waiting for the server must not take the engine back
    // from the station when it returns.
    _endWait();
    _dropAdopting();
    // The park is the entry's state now: a queue edit under the station
    // skips nothing past it, and the press that takes it back plays.
    _unplayable = null;
    _pendingPaused = false;
    _feeder.clear();
    unawaited(_dropPreload());
    // [_sessionEntryId] is kept, so a queue edit under radio does not
    // restart the entry. One that had loaded was in playback and comes
    // back where it let go. One whose start never loaded, or failed,
    // keeps the place that start asked for, and comes back as that start
    // meant: to its checkpoint, to a place it was given (an undo, a
    // handoff, a bookmark), or from its own beginning with neither. A park
    // an earlier station left stays as it was made.
    if (_parkedEntryId != _sessionEntryId) {
      final loaded = _sessionEntryLoaded;
      final place = loaded ? null : _entryPositionMs;
      // Fresh is a park with nowhere to come back to. A position the start
      // was given decides it (the head is none); with none given, the
      // checkpoint it meant to resume does.
      final fresh = !loaded && (place == null ? !_entryUseSaved : place <= 0);
      _setPark(_sessionEntryId, fresh: fresh, positionMs: place);
    }
    final session = _session;
    if (session != null) {
      unawaited(_release(session, _Farewell.handOver));
      _setSession(null);
    }
    // Session or none: a start radio overtook is retired too.
    state = NowPlaying.nothing;
  }

  void _dropAdopting() {
    _letGoOf(_adopting);
    _adopting = null;
  }

  /// The queue ran out from under playback: let the item go and say so.
  void _stop() {
    _startToken++;
    _dropStartIntent();
    _endWait();
    _dropAdopting();
    _sessionEntryId = null;
    _setPark(null);
    _feeder.clear();
    unawaited(_dropPreload());
    unawaited(_release(_session, _Farewell.stop));
    _letGo = null;
    _setSession(null);
    state = NowPlaying.nothing;
  }

  /// This client is going away: stop, and wait for the state a stop
  /// finalizes to actually land.
  ///
  /// The one verb here that is worth awaiting. Everywhere else a
  /// release is fired and forgotten, because the app is still running
  /// and the writes it makes will land in their own time; here the
  /// process is about to end, and a checkpoint still in flight when it
  /// does is a listener who comes back to a book at the position it
  /// stood at the last time they closed it properly.
  ///
  /// Deliberately not what backgrounding does. Closing the window is
  /// the gesture that means "stop"; minimizing, switching apps, and
  /// losing focus all keep playing, which is what a music player is
  /// for. A remote session is left alone for the same reason - the
  /// speaker in the other room is not this window.
  Future<void> goingAway() async {
    if (_radioOwnsEngine) {
      await ref.read(radioPlaybackProvider.notifier).interrupt();
      return;
    }
    final session = _session;
    _startToken++;
    _dropStartIntent();
    _dropAdopting();
    _sessionEntryId = null;
    _feeder.clear();
    unawaited(_dropPreload());
    if (session == null) return;
    // The one release that is awaited, and awaited through the release
    // itself: a second `handOver` beside it would meet the disposed
    // guard and return on the next microtask having waited for neither
    // the checkpoint nor the listen report, which is the whole of what
    // this call is for. `handOver` rather than `dispose` because it
    // finalizes without touching the engine, and the engine is going
    // with the process anyway.
    final farewell = _release(session, _Farewell.handOver);
    _setSession(null);
    state = NowPlaying(entry: state.entry, item: state.item);
    await farewell;
  }

  /// How the live session lets go for a start of [entry] at [positionMs]
  /// (null reads the item's stored place): left behind for another item,
  /// or for its own started afresh. A start that reads the place this
  /// session writes (a lost timeline, a queue put back over itself, an
  /// episode tapped again) carries it on instead, and has to find it.
  _Farewell _farewellFor(QueueEntry entry, {required int? positionMs}) =>
      positionMs == null && _liveEntry?.pid == entry.pid
      ? _Farewell.stop
      : _Farewell.leave;

  /// What the session before a start of [entry] leaves it: the live one, or
  /// the one last let go. Null for another item.
  _LetGo? _before(QueueEntry entry) {
    final live = _session;
    final before = live == null ? _letGo : _leaving(live);
    return before?.entry.pid == entry.pid ? before : null;
  }

  _LetGo _leaving(PlaybackSession session) => (
    entry: _liveEntry!,
    session: session,
    placeMs: session.placeToHandOn,
    atMs: session.standsAtMs,
  );

  @override
  PlaybackSession _build(
    ItemSummary item, {
    int? initialPositionMs,
    int? placeBeforeMs,
    bool marked = false,
    TimelineSlot? timeline,
    QueueEntry? entry,
  }) => PlaybackSession(
    repository: ref.read(repositoryProvider),
    engine: _engine,
    item: item,
    clientId: listenClientId,
    sync: ref.read(syncEngineProvider),
    downloads: ref.read(downloadManagerProvider),
    initialPositionMs: initialPositionMs,
    placeBeforeMs: placeBeforeMs,
    marked: marked,
    // Read at build, so a default changed mid-book does not re-rate
    // what is playing. The two domains keep separate defaults
    // because they are listened to differently: 1.5x is ordinary for
    // a podcast and unusual for a novel.
    defaultSpeed: item.mediaType == MediaType.audiobook
        ? ref.read(bookSpeedProvider)
        : ref.read(podcastSpeedProvider),
    defaultTrimSilence: ref.read(trimSilenceDefaultProvider),
    defaultVoiceBoost: ref.read(voiceBoostDefaultProvider),
    smartRewind: ref.read(smartRewindProvider),
    maxBitrateKbps: ref.read(streamMaxBitrateKbpsProvider),
    timeline: timeline,
    renderFrom: entry == null ? null : (load) => _renderFrom(entry, item, load),
    // Only where nothing durable queues a listen that could not be sent.
    listenOutbox: ref.read(syncEngineProvider) == null
        ? ref.read(listenOutboxProvider)
        : null,
  );

  /// A rendering that begins with [entry], given to [load] for its session
  /// (see [PlaybackSession.renderFrom]). One that will not load is let go of,
  /// as a start's is.
  Future<bool> _renderFrom(
    QueueEntry entry,
    ItemSummary item,
    Future<void> Function(TimelineSlot slot) load,
  ) async {
    final slot = await _feeder.slotFor(
      entry,
      item,
      ref.read(queueControllerProvider),
    );
    if (slot == null) return false;
    try {
      await load(slot);
    } on MediaLoadException catch (error) {
      debugPrint('rendering would not load: $error');
      _feeder.clear();
      if (error.refusal case final refusal?) _feeder.onLoadRefused(refusal);
      return false;
    }
    _feeder.started();
    return true;
  }

  /// Makes [session] the live one: the previous session lets go as
  /// [farewell] says, Connect and the session registry are pointed here,
  /// and the feeds this layer runs on hang off it.
  void _install(PlaybackSession session, QueueEntry entry, _Farewell farewell) {
    unawaited(_release(_session, farewell));
    _letGo = null;
    _liveEntry = entry;
    _sessionEntryId = entry.queueId;
    _registry.register(session);
    _setSession(session);
    _completedSub = session.sessionCompleted.listen(_onCompleted);
    _failedSub = session.sessionFailed.listen(_onSessionFailed);
    _moveFailedSub = session.moveFailed.listen(_onMoveFailed);
    // A load of the session's own drops whatever the engine had prepared
    // behind the item: forgotten here too, and prepared again when it is
    // time to.
    _loadedSub = session.mediaLoaded.listen((_) {
      _forgetPreload();
      unawaited(_syncPreload());
    });
    // Another episode of the show, prepared by the settings before these.
    _settingsSub = session.settingsStored.listen((_) {
      if (_preload?.session == null) return;
      _spoiled = _preload;
      unawaited(_syncPreload());
    });
    _seekedSub = session.seekLanded.listen((_) {
      _connect.onSeeked();
      _sought = true;
      unawaited(_syncPreload());
    });
    session.reopening.addListener(_republishOpening);
    final sleepTimer = ref.read(sleepTimerProvider.notifier)
      // The chapter boundary belonged to the item that armed it: another
      // item drops it, and the same item starting again (a retry, the
      // resume when the server comes back) keeps it. A countdown is the
      // listener's and stays.
      ..clearEndOfChapter(keepFor: session.item.pid);
    // End-of-chapter sleep is the session's to carry out. On the
    // container, because nothing need be watching the timer: the player
    // that armed it can be closed long before the chapter ends.
    _chapterEnd = ref.container.listen<int?>(
      sleepTimerProvider.select((s) => s.endOfChapterEndMs),
      (_, endMs) {
        session.stopAt(endMs);
        // Nothing follows an end playback is to rest at.
        unawaited(_syncPreload());
      },
      fireImmediately: true,
    );
    _stopReachedSub = session.stopReached.listen(
      (_) => sleepTimer.chapterReached(),
    );
    // When to prepare the next item is a question about how much of this
    // one is left, so the preload rides the position ticks.
    _positionFeed = session.displayPositionStream.listen(
      (_) => unawaited(_syncPreload()),
    );
  }

  /// Lets go of [session]: the feeds stop, the registry forgets it, and
  /// it finalizes out of band so the last checkpoint and listen report
  /// still ride while the next item loads.
  ///
  /// The caller names the session that replaces it (or none) through
  /// [_setSession], which is the one place Connect hears about it: what
  /// the endpoint mirrors is whichever session owns the engine, and
  /// between these two calls that is nothing.
  ///
  /// Returns the farewell rather than swallowing it. The other callers
  /// ignore it, which is the design; [goingAway] is the one
  /// that has to know the checkpoint and the listen report landed
  /// before the process goes, and a session finalizes once - a second
  /// `handOver` beside this one returns on the disposed guard without
  /// waiting for anything.
  ///
  /// Everything before the farewell runs synchronously, so a caller
  /// that drops the future still has the feeds cancelled and the
  /// registry cleared by the time it returns.
  @override
  Future<void> _release(PlaybackSession? session, _Farewell farewell) {
    unawaited(_completedSub?.cancel());
    unawaited(_failedSub?.cancel());
    unawaited(_moveFailedSub?.cancel());
    unawaited(_loadedSub?.cancel());
    unawaited(_settingsSub?.cancel());
    unawaited(_seekedSub?.cancel());
    unawaited(_positionFeed?.cancel());
    unawaited(_stopReachedSub?.cancel());
    _chapterEnd?.close();
    _completedSub = null;
    _failedSub = null;
    _moveFailedSub = null;
    _loadedSub = null;
    _settingsSub = null;
    _seekedSub = null;
    _positionFeed = null;
    _stopReachedSub = null;
    _chapterEnd = null;
    if (session == null) return Future<void>.value();
    session.reopening.removeListener(_republishOpening);
    _registry.unregister(session);
    _letGo = switch (farewell) {
      _Farewell.stop || _Farewell.handOver => _leaving(session),
      _Farewell.leave || _Farewell.boundary => null,
    };
    return switch (farewell) {
      _Farewell.stop => session.dispose(),
      _Farewell.leave => session.leave(),
      _Farewell.boundary => session.finishAtBoundary(),
      _Farewell.handOver => session.handOver(),
    };
  }
}
