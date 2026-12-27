import 'dart:async';
import 'dart:convert';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'nsp_gap_copy.dart';
import 'playlist_create.dart';
import 'playlist_sync_sheet.dart';
import 'playlists_controller.dart';
import 'rule_chip_row.dart';
import 'rule_vocabulary.dart';

/// Where a pasted playlist comes from. M3U and NSP ride their own
/// endpoints; the others go through the export-import endpoint and its
/// resolve ladder.
enum PlaylistImportSource {
  m3u('m3u'),
  nsp('nsp'),
  spotify('spotify'),
  applemusic('applemusic'),
  ytmusic('ytmusic'),
  csv('csv'),
  text('text'),
  portable('portable');

  const PlaylistImportSource(this.wire);

  /// The menu row's id, and the `source` the export-import endpoint takes.
  final String wire;

  String labelOf(AppLocalizations l10n) => switch (this) {
    PlaylistImportSource.m3u => l10n.playlistImportSourceM3u,
    PlaylistImportSource.nsp => l10n.playlistImportSourceNsp,
    PlaylistImportSource.spotify => l10n.playlistImportSourceSpotify,
    PlaylistImportSource.applemusic => l10n.playlistImportSourceAppleMusic,
    PlaylistImportSource.ytmusic => l10n.playlistImportSourceYtMusic,
    PlaylistImportSource.csv => l10n.playlistImportSourceCsv,
    PlaylistImportSource.text => l10n.playlistImportSourceText,
    PlaylistImportSource.portable => l10n.playlistImportSourcePortable,
  };

  /// What the paste box says it wants; the shapes differ too much for
  /// one sentence to cover them. The four service exports share one,
  /// because for those it is the same sentence.
  String hintOf(AppLocalizations l10n) => switch (this) {
    PlaylistImportSource.m3u => l10n.playlistImportHintM3u,
    PlaylistImportSource.nsp => l10n.playlistImportHintNsp,
    PlaylistImportSource.spotify ||
    PlaylistImportSource.applemusic ||
    PlaylistImportSource.ytmusic ||
    PlaylistImportSource.csv => l10n.playlistImportHintExport,
    PlaylistImportSource.text => l10n.playlistImportHintText,
    PlaylistImportSource.portable => l10n.playlistImportHintPortable,
  };

  /// Only M3U asks for a name up front; a nameless NSP document is asked
  /// for one when it is imported.
  bool get needsName => this == PlaylistImportSource.m3u;

  /// Whether the paste is checked before anything is imported: an NSP
  /// document for what it would lose, an M3U file for what each of its
  /// lines matches.
  bool get checksFirst =>
      this == PlaylistImportSource.m3u || this == PlaylistImportSource.nsp;

  /// Whether the created playlist can be bound to what was pasted. Not
  /// M3U, a file of paths, nor NSP, whose playlist is a rule.
  bool get canBind =>
      this != PlaylistImportSource.m3u && this != PlaylistImportSource.nsp;
}

/// One menu, one entry per source, each opening its own paste box.
/// Choosing the source decides what the box wants, so it is the first
/// question rather than a control beside the answer.
class PlaylistImportMenu extends StatelessWidget {
  const PlaylistImportMenu({super.key});

  @override
  Widget build(BuildContext context) => WaxMenuButton<PlaylistImportSource>(
    glyph: WaxIcons.downloads,
    label: context.l10n.playlistImportMenu,
    semanticsId: SemanticsIds.playlistImport,
    items: <WaxMenuItem<PlaylistImportSource>>[
      for (final source in PlaylistImportSource.values)
        WaxMenuItem<PlaylistImportSource>(
          value: source,
          label: source.labelOf(context.l10n),
          semanticsId: SemanticsIds.playlistImportSource(source.wire),
        ),
    ],
    onSelected: (source) => unawaited(
      showDialog<void>(
        context: context,
        builder: (_) => _ImportDialog(source: source),
      ),
    ),
  );
}

/// Parses the JSON that "Export portable" copied on another server back
/// into its name, description and refs. Anything else throws
/// [FormatException] for the dialog to show, which is why the table comes
/// in as an argument.
({String? name, String? description, List<PortableRef> refs})
parsePortablePlaylistJson(AppLocalizations l10n, String text) {
  final Object? decoded;
  try {
    decoded = jsonDecode(text);
  } on FormatException {
    throw FormatException(l10n.playlistImportNotJson);
  }
  if (decoded is! Map<String, Object?> || decoded['refs'] is! List) {
    throw FormatException(l10n.playlistImportNotPortable);
  }
  final refs = <PortableRef>[];
  for (final entry in decoded['refs'] as List) {
    if (entry is! Map<String, Object?>) continue;
    final title = entry['title'];
    if (title is! String || title.isEmpty) continue;
    // Read for the type rather than cast to it: this JSON is pasted, so
    // a cast that throws escapes as an unhandled async error.
    String? text(String key) {
      final value = entry[key];
      return value is String && value.isNotEmpty ? value : null;
    }

    // Past an exact int (1e400 parses as infinity) a number reads as absent.
    int? number(String key) {
      final value = entry[key];
      return value is num && value.isFinite && value.abs() <= _maxExactInt
          ? value.toInt()
          : null;
    }

    final kind = text('kind') ?? 'track';
    refs.add(
      PortableRef(
        // The wire enum is closed; a name outside it throws from the
        // serialiser rather than answering a refusal.
        kind: _portableKinds.contains(kind) ? kind : 'track',
        essence: text('essence'),
        fingerprint: text('fingerprint'),
        fingerprintAlgo: number('fingerprintAlgo'),
        fingerprintBucket: number('fingerprintBucket'),
        mbid: text('mbid'),
        asin: text('asin'),
        isbn: text('isbn'),
        isrc: text('isrc'),
        artist: text('artist'),
        title: title,
        album: text('album'),
        durationMs: number('durationMs'),
      ),
    );
  }
  if (refs.isEmpty) {
    throw FormatException(l10n.playlistImportNoEntries);
  }
  final document = decoded;
  String? field(String key) => switch (document[key]) {
    final String value when value.isNotEmpty => value,
    _ => null,
  };
  return (name: field('name'), description: field('description'), refs: refs);
}

/// What a portable ref may be; the wire enum accepts nothing else.
const _portableKinds = <String>{'track', 'book', 'episode'};

/// The largest integer a double holds exactly, which is every int on the web.
const _maxExactInt = 9007199254740991;

/// The paste box for one source: an optional name, the export itself, and
/// the message the server sent back when it refused.
class _ImportDialog extends ConsumerStatefulWidget {
  const _ImportDialog({required this.source});

  final PlaylistImportSource source;

  @override
  ConsumerState<_ImportDialog> createState() => _ImportDialogState();
}

class _ImportDialogState extends ConsumerState<_ImportDialog> {
  final _name = TextEditingController();
  final _payload = TextEditingController();
  var _busy = false;

  /// Whether the created playlist is bound to what was pasted. Off by
  /// default: an import is a copy until somebody says otherwise.
  var _keepMatched = false;

  /// Inside the dialog, not a snackbar: this stays open on a refusal and
  /// a snackbar renders on the scaffold behind the modal.
  String? _error;

  /// What checking an NSP document found and the document it read; an
  /// edit to the paste drops both, and what was said about it.
  NspReport? _nspReport;
  Map<String, Object?>? _nspDocument;

  /// Whether the imported playlist is shared, from the document's
  /// `public` until somebody says otherwise.
  var _nspShared = false;

  /// What checking an M3U file found for the paste as it stands; an edit
  /// to the paste drops it.
  M3uPreview? _m3uPreview;

  /// What this dialog is waiting on the server for, if anything: a long
  /// file's check or import takes tens of seconds, and says so meanwhile.
  _M3uStep? _step;

  /// The paste as last seen, so a moved caret is not an edit.
  var _lastPaste = '';

  PlaylistImportSource get _source => widget.source;

  @override
  void initState() {
    super.initState();
    _payload.addListener(_pasteEdited);
  }

  @override
  void dispose() {
    _name.dispose();
    _payload.dispose();
    super.dispose();
  }

  void _pasteEdited() {
    if (_payload.text == _lastPaste) return;
    _lastPaste = _payload.text;
    if (_nspReport == null && _m3uPreview == null && _error == null) return;
    setState(() {
      _nspReport = null;
      _nspDocument = null;
      _m3uPreview = null;
      _error = null;
    });
  }

  Future<void> _import() async {
    if (_busy) return;
    final name = _name.text.trim();
    final payload = _payload.text;
    final l10n = context.l10n;
    if (payload.trim().isEmpty) {
      setState(() => _error = l10n.playlistImportPasteFirst);
      return;
    }
    if (_source == PlaylistImportSource.nsp) return _checkNsp(payload);
    if (_source == PlaylistImportSource.m3u) return _checkM3u(payload);
    setState(() {
      _busy = true;
      _error = null;
    });
    final navigator = Navigator.of(context);
    final from = AskedFrom.of(context);
    // Read here, beside the navigator and for the same reason: the bind
    // happens after an await, and `ref` is only good while this dialog
    // is mounted - which a dismissal ends. The import already ran, so the
    // binding somebody asked for should not depend on the dialog still
    // being up.
    final repository = ref.read(repositoryProvider);
    // By what was pasted where it has no name, so two such imports are two.
    final subject = _subject(name.isEmpty ? '${payload.hashCode}' : name);
    try {
      // The portable source carries refs, not export text.
      String? exportedName;
      String? description;
      List<PortableRef>? refs;
      if (_source == PlaylistImportSource.portable) {
        try {
          (name: exportedName, :description, :refs) = parsePortablePlaylistJson(
            l10n,
            payload,
          );
        } on FormatException catch (e) {
          setState(() {
            _error = e.message;
            _busy = false;
          });
          return;
        }
      }
      // Decided once: the binding's whole meaning is that it is what
      // was imported, so both calls send the same body.
      final exportPayload = refs == null ? payload : null;
      final result = await ref
          .read(playlistsProvider.notifier)
          .importExport(
            source: _source.wire,
            name: name.isEmpty ? exportedName : name,
            description: description,
            payload: exportPayload,
            refs: refs,
          );
      // Bound here, before the pop, because this is where the parsed
      // export and the created pid are both still in hand; only the
      // outcome crosses into the report.
      final binding = await _bind(
        repository,
        l10n,
        result.playlistPid,
        payload: exportPayload,
        refs: refs,
      );
      // Shown only where the visitor still is, on this dialog: with it
      // dismissed while the import ran, or something opened over it, they
      // have moved on, and the report is offered where they are.
      final here = from.route?.isCurrent ?? false;
      from.closeFinished();
      // This dialog's own context died with the pop; the navigator's
      // context hosts the report.
      Future<void> report() async {
        if (!navigator.mounted) return;
        await showDialog<void>(
          context: navigator.context,
          builder: (_) => _ImportReportDialog(result: result, binding: binding),
        );
      }

      final location = switch (result.playlistPid) {
        final pid? => WaxRoute.playlist(pid),
        null => null,
      };
      // Kept beside the report, which takes what is still owed with it as
      // it closes.
      if (result.playlistPid case final pid? when binding?.refused ?? false) {
        from.failed(
          binding!.lineOf(l10n),
          about: NotificationKind.playlists,
          location: location,
          channel: ShellChannel.playlistSync,
          subject: playlistSyncSubject(pid),
          name: result.name,
        );
      }
      final words = l10n.playlistImportReady(result.resolved, result.requested);
      // It landed, so what is said from here is of the playlist it made.
      final made = switch (result.playlistPid) {
        final pid? => _subject(pid),
        null => subject,
      };
      from.settled(ShellChannel.playlists, subject);
      if (result.missing.isNotEmpty || result.playlistPid == null) {
        from.failed(
          words,
          about: NotificationKind.playlists,
          details: <String>[
            for (final miss in result.missing) _missingLine(l10n, miss),
          ],
          location: location,
          open: here ? null : () => unawaited(report()),
          channel: ShellChannel.playlists,
          subject: made,
          name: result.name,
        );
      } else if (!here) {
        from.messenger.report(
          words,
          about: NotificationKind.playlists,
          location: location,
          open: () => unawaited(report()),
          channel: ShellChannel.playlists,
          subject: made,
        );
      }
      if (here) await report();
    } on WaxDeckApiException catch (e) {
      // What was pasted is what was refused, so the server's own words.
      _refused(
        from,
        subject,
        name.isEmpty ? null : name,
        explainRefusal(l10n, e),
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  /// Shows an import's refusal in the dialog while it is still there,
  /// and in the shell once it was dismissed while the import was out.
  void _refused(AskedFrom from, String subject, String? name, String refusal) =>
      from.refused(
        refusal,
        inline: (refusal) => setState(() => _error = refusal),
        about: NotificationKind.playlists,
        channel: ShellChannel.playlists,
        subject: subject,
        name: name,
      );

  /// What a message about an import is about: [of] is the name it was given
  /// or what was pasted, and once it landed the playlist it made.
  static String _subject(String of) => 'import:$of';

  /// Asks what importing the pasted NSP document would lose, and shows
  /// it before anything is imported.
  Future<void> _checkNsp(String payload) async {
    final l10n = context.l10n;
    Object? decoded;
    try {
      decoded = jsonDecode(payload);
    } on FormatException {
      decoded = null;
    }
    if (decoded is! Map<String, Object?>) {
      setState(() => _error = l10n.playlistImportNotNsp);
      return;
    }
    final document = decoded;
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final report = await ref
          .read(repositoryProvider)
          .checkNspImport(document);
      // An edit made while asking makes this answer another text's.
      if (!mounted || _payload.text != payload) return;
      setState(() {
        _nspReport = report;
        _nspDocument = document;
        _nspShared = document['public'] == true;
      });
    } on WaxDeckApiException catch (e) {
      if (mounted) setState(() => _error = explainRefusal(l10n, e));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  /// Imports the checked document, dropping what it cannot read when
  /// [partial], and opens the playlist it made.
  Future<void> _importNsp({required bool partial}) async {
    final document = _nspDocument;
    if (_busy || document == null) return;
    final l10n = context.l10n;
    final name = _name.text.trim();
    final named = document['name'];
    if (name.isEmpty && (named is! String || named.trim().isEmpty)) {
      setState(() => _error = l10n.playlistImportNspNeedsName);
      return;
    }
    setState(() {
      _busy = true;
      _error = null;
    });
    final from = AskedFrom.of(context);
    final router = GoRouter.of(context);
    final title = name.isEmpty ? '$named' : name;
    final subject = _subject(title);
    try {
      final created = await ref
          .read(playlistsProvider.notifier)
          .importNsp(
            <String, Object?>{...document, 'public': _nspShared},
            partial: partial,
            name: name.isEmpty ? null : name,
          );
      // Nothing if the dialog was dismissed mid-request, or is on its way
      // out: popping would take the screen underneath. The playlist
      // exists either way.
      from.settled(ShellChannel.playlists, subject);
      final here = from.route?.isCurrent ?? false;
      from.closeFinished();
      if (here) router.go(WaxRoute.playlist(created.pid));
    } on WaxDeckApiException catch (e) {
      _refused(from, subject, title, explainRefusal(l10n, e));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  /// Asks how each line of the pasted M3U file would import, and shows it
  /// before anything is created. The check needs no name; the import does.
  Future<void> _checkM3u(String payload) async {
    final l10n = context.l10n;
    setState(() {
      _busy = true;
      _step = _M3uStep.checking;
      _error = null;
    });
    try {
      final preview = await ref
          .read(repositoryProvider)
          .previewPlaylistM3u(payload);
      // An edit made while asking makes this answer another text's.
      if (!mounted || _payload.text != payload) return;
      setState(() => _m3uPreview = preview);
    } on WaxDeckApiException catch (e) {
      if (mounted && _payload.text == payload) {
        setState(() => _error = explainRefusal(l10n, e));
      }
    } finally {
      if (mounted) {
        setState(() {
          _busy = false;
          _step = null;
        });
      }
    }
  }

  /// Imports the checked M3U file as a static playlist and closes on a
  /// toast: the endpoint answers counts, which the check already listed.
  Future<void> _importM3u() async {
    if (_busy || _m3uPreview == null) return;
    final l10n = context.l10n;
    final name = _name.text.trim();
    if (name.isEmpty) {
      setState(() => _error = l10n.playlistImportNeedsName);
      return;
    }
    // Claimed for the whole import, past this dialog's dismissal, so the
    // next dialog holds off the same file until it is done.
    final content = _payload.text;
    final running = ref.read(m3uImportsRunningProvider.notifier);
    if (!running.claim(content)) return;
    setState(() {
      _busy = true;
      _step = _M3uStep.importing;
      _error = null;
    });
    final from = AskedFrom.of(context);
    final subject = _subject(name);
    final unmatched = <String>[
      for (final line in _m3uPreview!.lines)
        if (line.outcome == M3uLineOutcome.unmatched) line.path,
    ];
    try {
      final result = await ref
          .read(playlistsProvider.notifier)
          .importM3u(name: name, content: content);
      // Only while this dialog is still there: an import outlives a
      // dialog somebody dismissed, and popping then takes the screen
      // underneath with it.
      from.closeFinished();
      final location = WaxRoute.playlist(result.playlist.pid);
      if (result.unmatched == 0) {
        from.say(
          l10n.playlistImportedAll(result.playlist.name, result.matched),
          about: NotificationKind.playlists,
          location: location,
          channel: ShellChannel.playlists,
          subject: subject,
        );
      } else {
        from.failed(
          l10n.playlistImportedPartial(
            result.playlist.name,
            result.matched,
            result.unmatched,
          ),
          about: NotificationKind.playlists,
          details: unmatched,
          location: location,
          channel: ShellChannel.playlists,
          subject: subject,
        );
      }
    } on WaxDeckApiException catch (e) {
      _refused(from, subject, name, explainRefusal(l10n, e));
    } finally {
      running.release(content);
      if (mounted) {
        setState(() {
          _busy = false;
          _step = null;
        });
      }
    }
  }

  /// Binds the created playlist to what was just pasted, and answers
  /// what the report should say about it - null when nobody asked, or
  /// when nothing was created to bind.
  ///
  /// Mode `mirror`, because the binding's meaning is "this playlist is
  /// that export": membership converges on the export and a later
  /// re-match fills what this pass missed. A failure is reported rather
  /// than raised - the playlist exists either way, and the import is
  /// what the dialog is closing on.
  Future<_BindOutcome?> _bind(
    WaxDeckRepository repository,
    AppLocalizations l10n,
    String? playlistPid, {
    String? payload,
    List<PortableRef>? refs,
  }) async {
    if (!_keepMatched || playlistPid == null) return null;
    try {
      // The repository rather than the playlist's sync notifier: this
      // pid is seconds old, so writing through one would start a
      // binding read whose not-found can land after the write and cache
      // a bound playlist as unbound.
      await repository.setPlaylistSource(
        playlistPid,
        mode: 'mirror',
        source: _source.wire,
        payload: payload,
        refs: refs,
      );
      return const _BindOutcome.kept();
    } on Object catch (e) {
      return _BindOutcome.refused(explainRefusal(l10n, e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final source = _source.labelOf(l10n);
    final report = _nspReport;
    final preview = _m3uPreview;
    final runningImports = ref.watch(m3uImportsRunningProvider);
    // Another dialog's import of this file, still going.
    final importedElsewhere =
        preview != null &&
        _step != _M3uStep.importing &&
        runningImports.contains(_payload.text);
    return AlertDialog(
      title: Text(l10n.playlistImportTitle(source)),
      content: SizedBox(
        width: 480,
        child: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: <Widget>[
              WaxTextField(
                label: _source.needsName
                    ? l10n.playlistNameLabel
                    : l10n.playlistNameOptional,
                controller: _name,
                maxCharacters: playlistNameMaxLength,
                autofocus: _source.needsName,
                semanticsId: SemanticsIds.playlistImportName,
              ),
              const SizedBox(height: WaxSpace.s12),
              WaxTextField(
                label: l10n.playlistImportPayloadLabel(source),
                hint: _source.hintOf(l10n),
                controller: _payload,
                autofocus: !_source.needsName,
                maxLines: 8,
                semanticsId: SemanticsIds.playlistImportPayload,
              ),
              if (_source.canBind)
                WaxSettingRow(
                  title: l10n.playlistImportKeepMatched,
                  // Printed, not a tip: a re-match drops hand-added tracks.
                  help: l10n.playlistImportKeepMatchedHelp,
                  control: WaxSwitch(
                    value: _keepMatched,
                    label: l10n.playlistImportKeepMatched,
                    semanticsId: SemanticsIds.playlistImportKeepMatched,
                    onChanged: _busy
                        ? null
                        : (value) => setState(() => _keepMatched = value),
                  ),
                ),
              if (report != null) _NspCheck(report: report),
              if (preview != null) _M3uCheck(preview: preview),
              if (_step == _M3uStep.checking)
                _M3uWorking(label: l10n.playlistM3uPreviewChecking)
              else if (_step == _M3uStep.importing)
                // The check's lines are already on screen; the button
                // carries the wait.
                Padding(
                  padding: const EdgeInsets.only(top: WaxSpace.s12),
                  child: Text(
                    l10n.playlistM3uPreviewImporting,
                    style: WaxType.bodySmall.copyWith(
                      color: colors.textSecondary,
                    ),
                  ),
                )
              else if (importedElsewhere)
                Padding(
                  padding: const EdgeInsets.only(top: WaxSpace.s12),
                  child: Text(
                    l10n.playlistM3uPreviewStillImporting,
                    style: WaxType.bodySmall.copyWith(
                      color: colors.textSecondary,
                    ),
                  ),
                ),
              if (report != null &&
                  (report.gaps.isEmpty || report.rule != null))
                WaxSettingRow(
                  title: l10n.playlistSharedWithEveryone,
                  control: WaxSwitch(
                    value: _nspShared,
                    label: l10n.playlistSharedWithEveryone,
                    semanticsId: SemanticsIds.nspImportShared,
                    onChanged: _busy
                        ? null
                        : (value) => setState(() => _nspShared = value),
                  ),
                ),
              if (_error != null)
                Padding(
                  padding: const EdgeInsets.only(top: WaxSpace.s8),
                  child: WaxProse(
                    _error!,
                    style: WaxType.caption.copyWith(color: colors.error),
                  ),
                ),
            ],
          ),
        ),
      ),
      actions: <Widget>[
        WaxButton(
          label: l10n.commonCancel,
          kind: WaxButtonKind.text,
          onPressed: () => Navigator.of(context).pop(),
        ),
        if (preview != null)
          WaxButton(
            label: l10n.playlistImportRun,
            semanticsId: SemanticsIds.playlistM3uImport,
            busy: _step == _M3uStep.importing,
            onPressed: _busy || importedElsewhere
                ? null
                : () => unawaited(_importM3u()),
          )
        else if (report == null)
          WaxButton(
            label: _source.checksFirst
                ? l10n.playlistImportCheck
                : l10n.playlistImportRun,
            semanticsId: _source == PlaylistImportSource.m3u
                ? SemanticsIds.playlistM3uCheck
                : SemanticsIds.playlistImportRun,
            busy: _busy,
            onPressed: () => unawaited(_import()),
          )
        else if (report.gaps.isEmpty)
          WaxButton(
            label: l10n.playlistImportRun,
            semanticsId: SemanticsIds.nspImportConfirm,
            busy: _busy,
            onPressed: () => unawaited(_importNsp(partial: false)),
          )
        else if (report.rule != null)
          WaxButton(
            label: l10n.playlistImportNspPartial,
            semanticsId: SemanticsIds.nspImportPartial,
            busy: _busy,
            onPressed: () => unawaited(_importNsp(partial: true)),
          ),
      ],
    );
  }
}

extension on NspReport {
  /// A damaged document, which even a partial import refuses.
  bool get isBroken => gaps.any((gap) => gap.kind == 'malformed');
}

/// What checking an NSP document found: that it carries over, or each
/// part it cannot and what a partial import keeps, if anything.
class _NspCheck extends StatelessWidget {
  const _NspCheck({required this.report});

  final NspReport report;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final body = WaxType.bodySmall.copyWith(color: colors.textSecondary);
    return Padding(
      padding: const EdgeInsets.only(top: WaxSpace.s12),
      child: Semantics(
        identifier: SemanticsIds.nspImportLoss,
        container: true,
        child: WaxProse.block(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              Text(switch (report) {
                NspReport(gaps: []) => l10n.playlistImportNspClean,
                NspReport(truncated: true) =>
                  l10n.playlistImportNspLossCountMore(report.gaps.length),
                _ => l10n.playlistImportNspLossCount(report.gaps.length),
              }, style: WaxType.body.copyWith(color: colors.textPrimary)),
              for (final (index, gap) in report.all.indexed)
                Padding(
                  padding: const EdgeInsets.only(top: WaxSpace.s8),
                  child: Semantics(
                    identifier: SemanticsIds.nspImportLossRow(index),
                    container: true,
                    child: Text(
                      nspGapSentence(l10n, gap, export: false),
                      style: body,
                    ),
                  ),
                ),
              if (report.rule case final kept? when report.gaps.isNotEmpty)
                Semantics(
                  identifier: SemanticsIds.nspImportKeeps,
                  container: true,
                  child: Padding(
                    padding: const EdgeInsets.only(top: WaxSpace.s12),
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: <Widget>[
                        Text(
                          l10n.playlistImportNspKeeps,
                          style: WaxType.label.copyWith(
                            color: colors.textPrimary,
                          ),
                        ),
                        const SizedBox(height: WaxSpace.s8),
                        RuleChipRow(describeRule(l10n, kept)),
                      ],
                    ),
                  ),
                )
              else if (report.gaps.isNotEmpty)
                Padding(
                  padding: const EdgeInsets.only(top: WaxSpace.s8),
                  child: Text(
                    report.isBroken
                        ? l10n.playlistImportNspBroken
                        : l10n.playlistImportNspNothing,
                    style: WaxType.bodySmall.copyWith(color: colors.error),
                  ),
                ),
            ],
          ),
        ),
      ),
    );
  }
}

/// What a dialog can be waiting on the server for with an M3U file.
enum _M3uStep { checking, importing }

/// A check under way, said in words over a ghost of the lines to come.
class _M3uWorking extends StatelessWidget {
  const _M3uWorking({required this.label});

  final String label;

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.only(top: WaxSpace.s12),
    child: Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        Text(
          label,
          style: WaxType.bodySmall.copyWith(
            color: WaxColors.of(context).textSecondary,
          ),
        ),
        const SizedBox(height: WaxSpace.s4),
        const SkeletonShapes(shape: SkeletonShape.list, count: 3),
      ],
    ),
  );
}

/// What checking an M3U file found: the counts, then every line in the
/// file's order with what it matched, or its path where it matched
/// nothing. Rows go by line index, since a path can be given twice.
class _M3uCheck extends StatelessWidget {
  const _M3uCheck({required this.preview});

  final M3uPreview preview;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    return Padding(
      padding: const EdgeInsets.only(top: WaxSpace.s12),
      child: WaxProse.block(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: <Widget>[
            Semantics(
              identifier: SemanticsIds.playlistM3uPreview,
              container: true,
              child: Text(
                l10n.playlistM3uPreviewCounts(
                  preview.matched,
                  preview.merged,
                  preview.unmatched,
                ),
                style: WaxType.body.copyWith(color: colors.textPrimary),
              ),
            ),
            const SizedBox(height: WaxSpace.s4),
            // Built as they scroll in: a file can run to thousands of
            // lines, and the window shows a handful.
            ConstrainedBox(
              constraints: const BoxConstraints(maxHeight: 240),
              child: ListView.builder(
                shrinkWrap: true,
                itemCount: preview.lines.length,
                itemBuilder: (context, index) => _M3uLineRow(
                  key: ValueKey<int>(index),
                  index: index,
                  line: preview.lines[index],
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// One line of a checked M3U file: what it reads as, then its match or,
/// where it matched nothing, its path.
class _M3uLineRow extends StatelessWidget {
  const _M3uLineRow({super.key, required this.index, required this.line});

  final int index;
  final M3uPreviewLine line;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    return Semantics(
      identifier: SemanticsIds.playlistM3uPreviewRow(index),
      container: true,
      child: Padding(
        padding: const EdgeInsets.symmetric(vertical: WaxSpace.s4),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: <Widget>[
            Text(
              switch (line.outcome) {
                M3uLineOutcome.matched => l10n.playlistM3uPreviewMatched,
                M3uLineOutcome.merged => l10n.playlistM3uPreviewMerged,
                M3uLineOutcome.unmatched => l10n.playlistM3uPreviewUnmatched,
              },
              style: WaxType.caption.copyWith(
                color: line.outcome == M3uLineOutcome.unmatched
                    ? colors.error
                    : colors.textTertiary,
              ),
            ),
            switch (line.item) {
              final item? => Text(
                switch (item.artist) {
                  final artist? => l10n.playlistM3uPreviewItem(
                    artist,
                    item.title,
                  ),
                  null => item.title,
                },
                style: WaxType.bodySmall.copyWith(color: colors.textSecondary),
              ),
              null => Text(
                line.path,
                style: WaxType.monoData.copyWith(color: colors.textSecondary),
              ),
            },
          ],
        ),
      ),
    );
  }
}

/// What binding the created playlist to the pasted export did, worded
/// for the report. The dialog carries the outcome, not the request, so
/// nothing about the bind has to be re-derived there.
class _BindOutcome {
  const _BindOutcome.kept() : message = null, refused = false;
  const _BindOutcome.refused(String this.message) : refused = true;

  /// The server's own sentence for a refusal; null when it worked, and
  /// the report says so in the table's words.
  final String? message;

  final bool refused;

  String lineOf(AppLocalizations l10n) => refused
      ? l10n.playlistImportBindFailed(message!)
      : l10n.playlistImportBound;
}

/// An export's entry with no library match, as a line.
String _missingLine(AppLocalizations l10n, PlaylistImportMiss miss) =>
    miss.artist == null
    ? miss.title
    : l10n.playlistImportMissingRow(miss.artist!, miss.title);

/// The import report: what was created, how much resolved, whether it
/// stayed matched to the export, and the entries with no library match.
class _ImportReportDialog extends StatelessWidget {
  const _ImportReportDialog({required this.result, this.binding});

  final PlaylistImportResult result;

  /// What the keep-matched switch did, or null when it was off.
  final _BindOutcome? binding;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final made = result.playlistPid != null;
    return AlertDialog(
      title: Semantics(
        identifier: SemanticsIds.playlistImportReport,
        child: Text(
          made ? l10n.playlistImportComplete : l10n.playlistImportNothing,
        ),
      ),
      content: SizedBox(
        width: 480,
        child: WaxProse.block(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              Text(
                made
                    ? l10n.playlistImportCreated(
                        result.name,
                        result.resolved,
                        result.requested,
                      )
                    : l10n.playlistImportNoMatches,
                style: WaxType.body.copyWith(color: colors.textPrimary),
              ),
              if (binding != null) ...<Widget>[
                const SizedBox(height: WaxSpace.s8),
                Text(
                  binding!.lineOf(l10n),
                  style: WaxType.bodySmall.copyWith(
                    color: binding!.refused
                        ? colors.error
                        : colors.textSecondary,
                  ),
                ),
              ],
              if (result.missing.isNotEmpty) ...<Widget>[
                const SizedBox(height: WaxSpace.s12),
                Text(
                  l10n.playlistImportMissingHeading,
                  style: WaxType.overline.copyWith(color: colors.textTertiary),
                ),
                const SizedBox(height: WaxSpace.s4),
                ConstrainedBox(
                  constraints: const BoxConstraints(maxHeight: 240),
                  child: SingleChildScrollView(
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: <Widget>[
                        for (final miss in result.missing)
                          Padding(
                            padding: const EdgeInsets.symmetric(
                              vertical: WaxSpace.s4,
                            ),
                            child: Text(
                              _missingLine(l10n, miss),
                              style: WaxType.bodySmall.copyWith(
                                color: colors.textSecondary,
                              ),
                            ),
                          ),
                      ],
                    ),
                  ),
                ),
              ],
            ],
          ),
        ),
      ),
      actions: <Widget>[
        WaxButton(
          label: l10n.commonClose,
          onPressed: () => Navigator.of(context).pop(),
        ),
      ],
    );
  }
}
