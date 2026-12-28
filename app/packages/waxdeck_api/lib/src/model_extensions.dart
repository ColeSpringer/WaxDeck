/// Members derived from a model's fields, kept off the model classes so each
/// class stays plain data.
library;

import 'models.dart';

extension WaxDeckUserX on WaxDeckUser {
  /// Name to show in UI chrome.
  String get label => displayName ?? username;
}

extension PlaylistX on Playlist {
  bool get isSmart => kind == 'smart';
  bool get isShared => visibility == 'shared';
}

extension DeviceSessionX on DeviceSession {
  /// Name to show in UI chrome.
  String get label => deviceName ?? client ?? kind.wireName;
}

extension PrefsX on Prefs {
  /// The stored order for one dimension, or null when there is none and
  /// when this build does not know the one stored.
  FacetSort? browseSortFor(String dimension) =>
      FacetSort.fromWire(browseSorts?[dimension]);

  /// Copy with individual fields replaced. Passing null keeps the current
  /// value; clearing a stored field is not something the UI needs yet.
  Prefs copyWith({
    String? timezone,
    String? locale,
    ThemePref? theme,
    bool? sharedStatsOptOut,
    List<String>? radioFavorites,
    List<String>? radioScrobbleMutedStations,
    List<String>? pinned,
    MusicTransition? musicTransition,
    double? crossfadeSeconds,
    SpokenTransition? spokenTransition,
    bool? replayGain,
    bool? radioScrobbleOptOut,
    bool? identifyOptOut,
    bool? acceptBestMatch,
    bool? browseShowUnknown,
    Map<String, String>? browseSorts,
    bool? autoplay,
  }) {
    return Prefs(
      timezone: timezone ?? this.timezone,
      locale: locale ?? this.locale,
      theme: theme ?? this.theme,
      sharedStatsOptOut: sharedStatsOptOut ?? this.sharedStatsOptOut,
      radioFavorites: radioFavorites ?? this.radioFavorites,
      radioScrobbleMutedStations:
          radioScrobbleMutedStations ?? this.radioScrobbleMutedStations,
      pinned: pinned ?? this.pinned,
      musicTransition: musicTransition ?? this.musicTransition,
      crossfadeSeconds: crossfadeSeconds ?? this.crossfadeSeconds,
      spokenTransition: spokenTransition ?? this.spokenTransition,
      replayGain: replayGain ?? this.replayGain,
      radioScrobbleOptOut: radioScrobbleOptOut ?? this.radioScrobbleOptOut,
      identifyOptOut: identifyOptOut ?? this.identifyOptOut,
      acceptBestMatch: acceptBestMatch ?? this.acceptBestMatch,
      browseShowUnknown: browseShowUnknown ?? this.browseShowUnknown,
      browseSorts: browseSorts ?? this.browseSorts,
      autoplay: autoplay ?? this.autoplay,
    );
  }
}

extension ItemSummaryX on ItemSummary {
  /// What a list orders [title] by: the catalog's [sortKey], or the
  /// lowercase title for a row that carries none.
  String get titleOrderKey {
    final key = sortKey;
    return key != null && key.isNotEmpty ? key : title.toLowerCase();
  }

  /// What a list orders [artist] by: the catalog's [artistSortKey], or for
  /// a row that carries none the sort spelling where one is stated, else
  /// the name as drawn, lowercase; empty with neither.
  String get artistOrderKey {
    final key = artistSortKey;
    if (key != null && key.isNotEmpty) return key;
    final spelling = artistSort;
    if (spelling != null && spelling.isNotEmpty) return spelling.toLowerCase();
    return (artist ?? '').toLowerCase();
  }
}

extension EpisodeSummaryX on EpisodeSummary {
  /// Copy with individual fields replaced. A nullable field takes a
  /// function, so that null can be what replaces it.
  EpisodeSummary copyWith({
    String? pid,
    MediaType? mediaType,
    String? title,
    int? durationMs,
    String? Function()? artist,
    String? Function()? album,
    String? Function()? artistPid,
    String? Function()? albumPid,
    String? Function()? artistKey,
    String? Function()? albumArtist,
    String? Function()? albumArtistPid,
    String? Function()? albumArtistKey,
    int? Function()? trackNumber,
    int? Function()? discNumber,
    String? Function()? sortKey,
    String? Function()? artistSort,
    String? Function()? artistSortKey,
    String? Function()? artUrl,
    String? showPid,
    DateTime? Function()? publishedAt,
    DatePrecision? Function()? publishedPrecision,
    bool? downloaded,
    int? Function()? season,
    int? Function()? episodeNumber,
    String? Function()? episodeType,
    String? Function()? fetchState,
    String? Function()? fetchError,
    bool? explicit,
    bool? hasTranscript,
    bool? hasEnclosure,
  }) => EpisodeSummary(
    pid: pid ?? this.pid,
    mediaType: mediaType ?? this.mediaType,
    title: title ?? this.title,
    durationMs: durationMs ?? this.durationMs,
    artist: artist == null ? this.artist : artist(),
    album: album == null ? this.album : album(),
    artistPid: artistPid == null ? this.artistPid : artistPid(),
    albumPid: albumPid == null ? this.albumPid : albumPid(),
    artistKey: artistKey == null ? this.artistKey : artistKey(),
    albumArtist: albumArtist == null ? this.albumArtist : albumArtist(),
    albumArtistKey: albumArtistKey == null
        ? this.albumArtistKey
        : albumArtistKey(),
    albumArtistPid: albumArtistPid == null
        ? this.albumArtistPid
        : albumArtistPid(),
    trackNumber: trackNumber == null ? this.trackNumber : trackNumber(),
    discNumber: discNumber == null ? this.discNumber : discNumber(),
    sortKey: sortKey == null ? this.sortKey : sortKey(),
    artistSort: artistSort == null ? this.artistSort : artistSort(),
    artistSortKey: artistSortKey == null ? this.artistSortKey : artistSortKey(),
    artUrl: artUrl == null ? this.artUrl : artUrl(),
    showPid: showPid ?? this.showPid,
    publishedAt: publishedAt == null ? this.publishedAt : publishedAt(),
    publishedPrecision: publishedPrecision == null
        ? this.publishedPrecision
        : publishedPrecision(),
    downloaded: downloaded ?? this.downloaded,
    season: season == null ? this.season : season(),
    episodeNumber: episodeNumber == null ? this.episodeNumber : episodeNumber(),
    episodeType: episodeType == null ? this.episodeType : episodeType(),
    fetchState: fetchState == null ? this.fetchState : fetchState(),
    fetchError: fetchError == null ? this.fetchError : fetchError(),
    explicit: explicit ?? this.explicit,
    hasTranscript: hasTranscript ?? this.hasTranscript,
    hasEnclosure: hasEnclosure ?? this.hasEnclosure,
  );
}

extension ItemFileX on ItemFile {
  bool get isCopy => role == 'alternate';
}

extension AlbumDetailX on AlbumDetail {
  /// Whether the release carries any identity at all. Most do not, and a
  /// header with six blank labels is worse than no block.
  bool get hasIdentity =>
      (releaseType ?? barcode ?? label ?? catalogNumber ?? media ?? country) !=
      null;
}

extension SubscriptionSettingsX on SubscriptionSettings {
  /// Field-wise replacement, the shape every writer lays its changes over a
  /// fresh read with, so a field the contract gains reaches all of them:
  /// the PUT replaces the object, and an omission resets that field. A
  /// nullable field takes a function, so that null can be what replaces
  /// it.
  SubscriptionSettings copyWith({
    int? Function()? retentionKeep,
    bool? autoDownload,
    EpisodeFilter? Function()? autoDownloadFilter,
    String? Function()? folder,
    bool? private,
    double? Function()? speed,
    bool? Function()? trimSilence,
    bool? Function()? voiceBoost,
    int? Function()? skipIntroSeconds,
    int? Function()? skipOutroSeconds,
  }) => SubscriptionSettings(
    retentionKeep: retentionKeep == null ? this.retentionKeep : retentionKeep(),
    autoDownload: autoDownload ?? this.autoDownload,
    autoDownloadFilter: autoDownloadFilter == null
        ? this.autoDownloadFilter
        : autoDownloadFilter(),
    folder: folder == null ? this.folder : folder(),
    private: private ?? this.private,
    speed: speed == null ? this.speed : speed(),
    trimSilence: trimSilence == null ? this.trimSilence : trimSilence(),
    voiceBoost: voiceBoost == null ? this.voiceBoost : voiceBoost(),
    skipIntroSeconds: skipIntroSeconds == null
        ? this.skipIntroSeconds
        : skipIntroSeconds(),
    skipOutroSeconds: skipOutroSeconds == null
        ? this.skipOutroSeconds
        : skipOutroSeconds(),
  );
}

extension BookSettingsX on BookSettings {
  /// Field-wise replacement, for the reason [SubscriptionSettingsX.copyWith]
  /// gives.
  BookSettings copyWith({
    double? Function()? speed,
    bool? Function()? voiceBoost,
    bool? Function()? trimSilence,
  }) => BookSettings(
    speed: speed == null ? this.speed : speed(),
    voiceBoost: voiceBoost == null ? this.voiceBoost : voiceBoost(),
    trimSilence: trimSilence == null ? this.trimSilence : trimSilence(),
  );
}

extension EpisodeFilterX on EpisodeFilter {
  /// True when the filter admits every episode, which is what an unset
  /// one does.
  bool get isEmpty => include.isEmpty && exclude.isEmpty;
}

extension SkipMapX on SkipMap {
  bool get ready => state == 'ready';
}

extension WaveformX on Waveform {
  bool get ready => state == 'ready';

  /// Whether asking again could ever answer differently.
  bool get pending => state == 'pending';
}

extension LyricsX on Lyrics {
  /// Whether these words can follow playback.
  bool get isSynced => synced.isNotEmpty;
}

extension OpmlImportOutcomeX on OpmlImportOutcome {
  bool get failed => error != null || pid == null;
}

extension ServerNotificationX on ServerNotification {
  bool get read => readAt != null;
}

extension PlaybackSessionHistoryEntryX on PlaybackSessionHistoryEntry {
  PlaybackSessionEntry? get currentEntry =>
      index >= 0 && index < entries.length ? entries[index] : null;
}

extension LibraryMatchingX on LibraryMatching {
  /// Field-wise replacement, the shape every setter goes through so a
  /// third field cannot be forgotten by one of them: an omission on a
  /// full-replace PUT silently resets that field on the server.
  LibraryMatching copyWith({String? mode, bool? singlesAutoApply}) =>
      LibraryMatching(
        mode: mode ?? this.mode,
        singlesAutoApply: singlesAutoApply ?? this.singlesAutoApply,
      );
}

extension FieldProvenanceX on FieldProvenance {
  /// Whether this row pins the item's kind (music or book): an upload
  /// imported under a media type its file would not get on its own takes
  /// it, so it says nothing about who edited what.
  bool get isKind => field == 'kind';
}

extension ArtRoleInfoX on ArtRoleInfo {
  /// The pin this slot's toggle draws and writes: its own where the
  /// server reports one, else the effective lock, which is all a server
  /// predating the field can say.
  bool get ownPin => roleLocked ?? locked;

  /// Held by the whole-artwork pin alone: releasing this slot's own pin
  /// would open nothing, so the control captions the state rather than
  /// offering a toggle that does not move. False where the server does
  /// not report the role's own pin, since then the two cannot be told
  /// apart.
  bool get heldByCoverPin => locked && roleLocked == false;

  /// A pin with nothing behind it: the cover was cleared and the pin
  /// left standing, which says "do not refill this" rather than "no
  /// cover yet". It is the one artwork state nothing else surfaces.
  bool get pinnedEmpty => locked && (format ?? '').isEmpty;
}

extension MetadataCommitResultX on MetadataCommitResult {
  /// The refusal that stopped the commit, or null when every part
  /// committed.
  WaxDeckApiException? get refusal => parts
      .where((p) => p.status == MetadataCommitStatus.refused)
      .map((p) => p.refusal)
      .whereType<WaxDeckApiException>()
      .firstOrNull;
}

extension EnrichPreviewX on EnrichPreview {
  bool get isEmpty => fields.isEmpty && cover == null;

  /// The half to pass back on apply.
  EnrichProposal get proposal => EnrichProposal(fields: fields, cover: cover);
}

extension GenreNodeX on GenreNode {
  GenreNode copyWith({
    String? name,
    String? parent,
    bool clearParent = false,
    List<String>? aliases,
  }) => GenreNode(
    name: name ?? this.name,
    parent: clearParent ? null : (parent ?? this.parent),
    aliases: aliases ?? this.aliases,
  );
}

extension GenreTreeX on GenreTree {
  bool get isDefault => source == 'default';
}

extension OrganizeBatchX on OrganizeBatch {
  bool get isUndo => kind == 'organize-undo';
}

extension ToolTaskX on ToolTask {
  /// Whether the task has ended: done, failed, canceled, or parked. A
  /// finished task is dismissed and swept like any other, and a parked one
  /// holds its book or rip from another merge or split until it is.
  bool get finished =>
      state == 'done' ||
      state == 'failed' ||
      state == 'canceled' ||
      state == 'parked';

  /// The task as asked to stop, all else as it is.
  ToolTask withCancelRequested() => ToolTask(
    id: id,
    type: type,
    state: state,
    createdAt: createdAt,
    cancelRequested: true,
    itemPid: itemPid,
    itemTitle: itemTitle,
    progressPct: progressPct,
    activity: activity,
    error: error,
    errorCode: errorCode,
    errorParams: errorParams,
    waitReason: waitReason,
    retryAt: retryAt,
    bookInTrash: bookInTrash,
    resultPids: resultPids,
    finishedAt: finishedAt,
    summary: summary,
  );
}

extension AdminSettingsX on AdminSettings {
  AdminSettings copyWith({
    bool? joinRequestsEnabled,
    int? joinRequestLimit,
    bool? ssoApproval,
    bool? readOnly,
    bool? sonicAnalysis,
    int? backupKeepCount,
    int? backupKeepBytes,
    int? backupAudioKeepCount,
    int? backupAudioKeepBytes,
    BackupPlan? backupPlan,
    int? trashRetentionDays,
    int? taskRetentionDays,
    bool? radioExternalArt,
  }) => AdminSettings(
    joinRequestsEnabled: joinRequestsEnabled ?? this.joinRequestsEnabled,
    joinRequestLimit: joinRequestLimit ?? this.joinRequestLimit,
    ssoApproval: ssoApproval ?? this.ssoApproval,
    readOnly: readOnly ?? this.readOnly,
    sonicAnalysis: sonicAnalysis ?? this.sonicAnalysis,
    backupKeepCount: backupKeepCount ?? this.backupKeepCount,
    backupKeepBytes: backupKeepBytes ?? this.backupKeepBytes,
    backupAudioKeepCount: backupAudioKeepCount ?? this.backupAudioKeepCount,
    backupAudioKeepBytes: backupAudioKeepBytes ?? this.backupAudioKeepBytes,
    backupPlan: backupPlan ?? this.backupPlan,
    trashRetentionDays: trashRetentionDays ?? this.trashRetentionDays,
    taskRetentionDays: taskRetentionDays ?? this.taskRetentionDays,
    radioExternalArt: radioExternalArt ?? this.radioExternalArt,
  );
}

extension JobX on Job {
  /// Whether the job has ended, one way or another. A state this build
  /// does not know reads as unfinished, as the contract has it.
  bool get ended => switch (state) {
    'done' || 'failed' || 'crashed' || 'canceled' => true,
    _ => false,
  };

  /// The job as asked to stop, all else as it is.
  Job withCancelRequested() => Job(
    pid: pid,
    kind: kind,
    state: state,
    cancelable: cancelable,
    cancelRequested: true,
    progress: progress,
    message: message,
    error: error,
    startedAt: startedAt,
    finishedAt: finishedAt,
    result: result,
    target: target,
  );
}

extension DeleteItemsResultX on DeleteItemsResult {
  int get totalFiles => entries.fold(0, (sum, e) => sum + e.files);

  int get totalBytes => entries.fold(0, (sum, e) => sum + e.bytes);
}

extension NspReportX on NspReport {
  /// Everything worth showing, in one list: the losses that refuse and
  /// the losses that do not. A person deciding whether to accept the
  /// loss is not helped by the distinction, only by the list.
  List<NspGap> get all => <NspGap>[...gaps, ...notes];

  bool get isLossless => gaps.isEmpty && notes.isEmpty;
}
