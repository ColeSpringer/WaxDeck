import 'dart:typed_data';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/art_slot.dart';
import '../artwork/art_source_label.dart';
import '../artwork/artwork_providers.dart';
import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/in_flight.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/sheet_note.dart';
import '../shell/shell_messages.dart';
import '../sync/catalog_writes.dart';
import '../uploads/audio_drop_area.dart';
import '../uploads/file_picker_port.dart';
import 'item_provenance.dart';
import 'tags_owed.dart';

/// The image formats the artwork endpoints accept: the six the catalog
/// decodes, plus the two exotic containers it recognizes by their magic
/// and stores without decoding. This set decides what the picker offers
/// and what a drop is allowed to be; a file picked through "any" still
/// reaches the server, which refuses anything it cannot recognize.
const kArtworkExtensions = {
  'jpg',
  'jpeg',
  'png',
  'webp',
  'gif',
  'bmp',
  'tif',
  'tiff',
  'avif',
  'heic',
};

/// The endpoint's own ceiling. Checked here so a picked 40 MB scan is
/// refused with a sentence rather than with a 400 after the upload.
const kArtworkMaxBytes = 16 * 1024 * 1024;

/// The source whose cover of a release is the release's own.
const _coverArtArchive = 'coverartarchive';

/// What an [ArtworkManager] manages: every slot a release or a book has,
/// or the front alone, under the name the thing's picture goes by.
enum ArtworkForm {
  /// The grid of five slots.
  slots,

  /// An artist's picture, drawn round.
  picture,

  /// A podcast show's or an episode's cover.
  cover,
}

/// Every artwork role, what is in it, and the verbs that fill or empty
/// it. Own-versus-inherited is what the grid exists to answer: a front
/// cover drawn here may belong to the album.
class ArtworkManager extends ConsumerStatefulWidget {
  const ArtworkManager({
    super.key,
    required this.pid,
    required this.hasArtwork,
    this.title,
    this.entityType,
    this.writeBack = false,
    this.form = ArtworkForm.slots,
    this.editable = true,
    this.domain = WaxDomain.music,
    this.releaseCover = false,
    this.releaseCoverWaits,
  }) : assert(
         form == ArtworkForm.slots || !editable || entityType != null,
         'a picture or a cover is written through its entity',
       );

  final String pid;

  /// What the pictures are of, which a failure here is named by; null while
  /// the caller does not know it.
  final String? title;

  /// Whose glyph an empty slot draws.
  final WaxDomain domain;

  /// Whether the item resolves a front cover at all, own or inherited.
  /// The read that answers this rides the metadata the editor already
  /// has; the slot listing answers only what the item holds itself.
  final bool hasArtwork;

  /// The browse-entity type (`album`, `artist`, ...) when this manages
  /// an entity's artwork rather than a catalog item's; null for an
  /// item.
  ///
  /// The reads are the same either way: both the slot listing and the
  /// art endpoint are addressed by pid, and an entity pid resolves
  /// straight to its own art level. Only the writes differ - an item's
  /// slots go through the item endpoints, an entity's through the
  /// entity ones, which additionally carry the cover pin.
  final String? entityType;

  /// Whether setting a front cover also embeds it in the files: an
  /// item's own, or an album's member files (the endpoint ignores it for
  /// other entities). The other slots are the catalog's alone.
  final bool writeBack;

  final ArtworkForm form;

  /// Whether the grid offers the cover of an album's MusicBrainz release.
  final bool releaseCover;

  /// Why that cover cannot be asked for yet; null when it can.
  final String? releaseCoverWaits;

  /// Whether a picture or a cover can be changed here. An episode's is the
  /// feed's and the catalog refuses every art write on it, so it is shown
  /// with nothing to press. The grid ignores this.
  final bool editable;

  @override
  ConsumerState<ArtworkManager> createState() => _ArtworkManagerState();
}

/// Whether a catalog entity's front cover is pinned against enrichment
/// and scan re-derives.
///
/// Its own read rather than a field on the slot listing: the pin
/// survives the cover being cleared, which is the state it exists to
/// explain, and a slot listing with nothing in it has no row to hang it
/// on. Refused for playlists by construction, so this is only ever
/// asked for a catalog entity.
final entityArtLockProvider = FutureProvider.autoDispose
    .family<bool, ({String type, String pid})>(
      (ref, key) =>
          ref.watch(repositoryProvider).getEntityArtworkLock(key.type, key.pid),
      retry: retryUnlessRefused,
    );

/// What a slot's request in flight is doing, so the control that
/// started it draws busy.
enum _ArtAction { set, clear, pin, automatic, look }

/// One request at a time, keyed by its slot and what it does: that
/// control draws busy, its slot dims, and every other control waits.
class _ArtworkManagerState extends ConsumerState<ArtworkManager>
    with InFlight<ArtworkManager, ({String role, _ArtAction action})> {
  /// What [slot]'s request in flight is doing, or null.
  _ArtAction? _workOn(ArtSlot slot) => _ArtAction.values
      .where((action) => busyBy((role: slot.role, action: action)))
      .firstOrNull;

  /// What the last request came to, said here while this grid is in a
  /// sheet: under the slot it was asked on, or under the cover pin's
  /// switch for no slot.
  ({ArtSlot? at, SheetLine line})? _note;

  /// Says [text] in the grid, if it stands in a sheet that is still up:
  /// the sheet hides the bar of the page under it. False leaves it to the
  /// shell.
  bool _saidHere(
    AskedFrom asked,
    ArtSlot? at,
    String text, {
    bool failed = true,
  }) {
    if (!asked.overPage || !asked.stillThere) return false;
    setState(() => _note = (at: at, line: (text: text, failed: failed)));
    return true;
  }

  /// What [verb] on [slot] is about: doing it again settles its failure.
  String _subject(String verb, ArtSlot slot) =>
      '$verb-${slot.role}:${widget.pid}';

  /// The line of a failure on [slot]: the record's own for a picture or a
  /// cover alone.
  String? _name(AppLocalizations l10n, ArtSlot slot) => switch (widget.title) {
    final title? when widget.form == ArtworkForm.slots => l10n.bellNameOf(
      title,
      slot.labelOf(l10n),
    ),
    final title => title,
  };

  /// Says that something here failed, in the grid too where that stands in
  /// a sheet: no field is in front of the person for it to stand beside, so
  /// it is kept either way.
  void _failed(
    AskedFrom asked,
    ArtSlot? at,
    String text, {
    required String subject,
    required String? name,
    required (NotificationKind, String) leadsTo,
    String? lead,
  }) {
    _saidHere(asked, at, lead == null ? text : '$lead\n$text');
    final (about, location) = leadsTo;
    asked.failed(
      text,
      about: about,
      location: location,
      channel: ShellChannel.artwork,
      subject: subject,
      name: name,
    );
  }

  /// Says that the picture put in [slot] is in the catalog and not in
  /// [failures], the files that did not take it, which are still owed it once
  /// a sheet has closed. A picture its files take settles [subject].
  void _unwritten(
    AskedFrom asked,
    AppLocalizations l10n,
    ArtSlot slot,
    List<WriteBackFailure> failures, {
    required String subject,
    required String? title,
    required (NotificationKind, String) leadsTo,
    String? lead,
  }) {
    final text = l10n.artworkReplacedTagsFailed(slot.labelOf(l10n));
    _saidHere(asked, slot, lead == null ? text : '$lead\n$text');
    final (about, location) = leadsTo;
    sayTagsOwed(
      asked,
      l10n,
      subject: subject,
      names: {subject: ?title},
      text: text,
      failures: failures,
      about: about,
      location: location,
    );
  }

  /// Where a failure here is about, and leads. A show's cover is managed
  /// from the show, which has no editor.
  (NotificationKind, String) get _leadsTo => widget.entityType == 'podcast'
      ? (NotificationKind.podcasts, WaxRoute.show(widget.pid))
      : (NotificationKind.library, WaxRoute.metadata(widget.pid));

  /// Whether this is an artist's picture, as against a cover.
  bool get _round => widget.form == ArtworkForm.picture;

  Widget? _noteAt(ArtSlot? at) => switch (_note) {
    final note? when note.at == at => SheetNote(
      note.line.text,
      failed: note.line.failed,
    ),
    _ => null,
  };

  Future<void> _pick(ArtSlot slot) async {
    final picker = ref.read(filePickerProvider);
    if (picker == null) return;
    final file = await picker.pickFile(
      extensions: kArtworkExtensions,
      label: context.l10n.artworkPickLabel,
      anyLabel: context.l10n.uploadsFileTypeAny,
    );
    if (file == null) return;
    await _upload(slot, file);
  }

  /// A slot holds one image, so a multi-image drop takes the first and
  /// says so rather than dropping the rest without a word.
  Future<void> _uploadDropped(ArtSlot slot, List<PickedAudioFile> files) async {
    if (files.isEmpty) return;
    final l10n = context.l10n;
    String? lead;
    if (files.length > 1) {
      final asked = AskedFrom.of(context);
      final one = widget.form == ArtworkForm.slots
          ? l10n.artworkOneImageOnly(slot.labelOf(l10n), files.first.name)
          : l10n.artworkOneImageFront(files.first.name);
      if (asked.overPage) {
        lead = one;
      } else {
        asked.messenger.answer(one);
      }
    }
    await _upload(slot, files.first, lead: lead);
  }

  /// [lead] is a line said in a sheet ahead of how the upload comes out.
  Future<void> _upload(
    ArtSlot slot,
    PickedAudioFile file, {
    String? lead,
  }) async {
    // Reached from `_pick` after the OS file picker has been awaited,
    // so the screen may be gone: reading an ancestor through a dead
    // element throws rather than doing nothing.
    if (!mounted) return;
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final messenger = asked.messenger;
    setState(
      () => _note = lead == null
          ? null
          : (at: slot, line: (text: lead, failed: false)),
    );
    final pid = widget.pid;
    final leadsTo = _leadsTo;
    final subject = _subject('set', slot);
    final inFile = tagsOwedOf(pid, 'cover');
    final title = widget.title;
    final name = _name(l10n, slot);
    void failed(String text) => _failed(
      asked,
      slot,
      text,
      subject: subject,
      name: name,
      leadsTo: leadsTo,
      lead: lead,
    );
    if (file.size > kArtworkMaxBytes) {
      failed(l10n.artworkTooLarge(file.name));
      return;
    }
    final openRead = file.openRead;
    if (openRead == null) {
      failed(l10n.artworkUnreadable(file.name));
      return;
    }
    final repository = ref.read(repositoryProvider);
    final writes = ref.read(catalogWritesProvider);
    final redraw = _redrawer();
    final form = widget.form;
    final entity = widget.entityType;
    final writeBack = widget.writeBack && slot == ArtSlot.front;

    await runAs((role: slot.role, action: _ArtAction.set), () async {
      final Uint8List bytes;
      try {
        // Whole in memory, unlike an upload: the endpoint takes one body.
        final builder = BytesBuilder(copy: false);
        await for (final chunk in openRead()) {
          builder.add(chunk);
        }
        bytes = builder.takeBytes();
      } on Exception {
        // A file the account may not read, or one gone since it was
        // picked: the platform throws that, not the API.
        failed(l10n.artworkUnreadable(file.name));
        return;
      }
      try {
        final result = entity == null
            ? await repository.setItemArtwork(
                pid,
                bytes: bytes,
                role: slot.role,
                writeBack: writeBack,
              )
            : await repository.setEntityArtwork(
                entity,
                pid,
                bytes: bytes,
                role: slot.role,
                writeBack: writeBack,
              );
        writes.landed();
        redraw();
        asked.settled(ShellChannel.artwork, subject);
        final unwritten = result.writeBackFailures;
        if (unwritten.isNotEmpty) {
          _unwritten(
            asked,
            l10n,
            slot,
            unwritten,
            subject: inFile,
            title: title,
            leadsTo: leadsTo,
            lead: lead,
          );
          return;
        }
        final text = switch (form) {
          ArtworkForm.slots => l10n.artworkReplaced(slot.labelOf(l10n)),
          ArtworkForm.picture => l10n.artworkPictureReplaced,
          ArtworkForm.cover => l10n.artworkCoverReplaced,
        };
        final here = _saidHere(
          asked,
          slot,
          lead == null ? text : '$lead\n$text',
          failed: false,
        );
        if (writeBack) asked.settled(ShellChannel.tagsOwed, inFile);
        if (!here) messenger.answer(text);
      } on WaxDeckApiException catch (e) {
        failed(explainError(l10n, e));
      }
    });
  }

  /// Empties [slot]. A picture or a cover alone is removed in its own
  /// words and pinned with it, so nothing automatic brings it back.
  Future<void> _clear(ArtSlot slot) async {
    final l10n = context.l10n;
    final form = widget.form;
    final alone = form != ArtworkForm.slots;
    final confirmed = await showTypedConfirm(
      context,
      title: switch (form) {
        ArtworkForm.slots => l10n.artworkClearTitle(slot.inlineOf(l10n)),
        ArtworkForm.picture => l10n.artworkPictureRemoveTitle,
        ArtworkForm.cover => l10n.artworkCoverRemoveTitle,
      },
      message: switch (form) {
        ArtworkForm.slots =>
          slot == ArtSlot.front ? l10n.artworkClearFrontBody : null,
        ArtworkForm.picture => l10n.artworkPictureRemoveBody,
        ArtworkForm.cover => l10n.artworkCoverRemoveBody,
      },
      confirmWord: alone ? l10n.artworkRemoveWord : l10n.artworkClearWord,
      confirmLabel: alone ? l10n.artworkRemoveAction : l10n.artworkClearAction,
      fieldSemanticsId: SemanticsIds.confirmField,
      confirmSemanticsId: SemanticsIds.confirmAccept,
      cancelSemanticsId: SemanticsIds.confirmCancel,
    );
    if (!confirmed || !mounted) return;
    final asked = AskedFrom.of(context);
    final leadsTo = _leadsTo;
    final subject = _subject('clear', slot);
    final name = _name(l10n, slot);
    final repository = ref.read(repositoryProvider);
    final writes = ref.read(catalogWritesProvider);
    final redraw = _redrawer();
    final pid = widget.pid;
    final entity = widget.entityType;
    setState(() => _note = null);
    await runAs((role: slot.role, action: _ArtAction.clear), () async {
      try {
        if (entity == null) {
          await repository.clearItemArtwork(pid, role: slot.role);
        } else {
          await repository.clearEntityArtwork(
            entity,
            pid,
            role: slot.role,
            lock: alone,
          );
        }
        writes.landed();
        redraw();
        asked.settled(ShellChannel.artwork, subject);
        final text = switch (form) {
          ArtworkForm.slots => l10n.artworkCleared(slot.labelOf(l10n)),
          ArtworkForm.picture => l10n.artworkPictureRemoved,
          ArtworkForm.cover => l10n.artworkCoverRemoved,
        };
        if (!_saidHere(asked, slot, text, failed: false)) {
          asked.messenger.answer(text);
        }
      } on WaxDeckApiException catch (e) {
        _failed(
          asked,
          slot,
          explainError(l10n, e),
          subject: subject,
          name: name,
          leadsTo: leadsTo,
        );
      }
    });
  }

  /// Asks for the automatic picture, an album's the cover of its release: in
  /// place of the one there with [replace], else into an empty slot. [held]
  /// is whether one is there.
  Future<void> _refresh({required bool replace, required bool held}) async {
    final entity = widget.entityType!;
    final pid = widget.pid;
    final picture = _round;
    final release = widget.form == ArtworkForm.slots;
    final writeBack = widget.writeBack;
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final leadsTo = _leadsTo;
    final subject = _subject('find', ArtSlot.front);
    final name = _name(l10n, ArtSlot.front);
    final inFile = tagsOwedOf(pid, 'cover');
    final title = widget.title;
    final repository = ref.read(repositoryProvider);
    final writes = ref.read(catalogWritesProvider);
    final redraw = _redrawer();
    void failed(String text) => _failed(
      asked,
      ArtSlot.front,
      text,
      subject: subject,
      name: name,
      leadsTo: leadsTo,
    );

    setState(() => _note = null);
    final action = replace ? _ArtAction.automatic : _ArtAction.look;
    await runAs((role: ArtSlot.front.role, action: action), () async {
      try {
        final result = await repository.refreshEntityArtwork(
          entity,
          pid,
          replace: replace,
          writeBack: writeBack,
        );
        writes.landed();
        redraw();
        if (result.outcome == 'unanswered') {
          failed(switch (result.providerName) {
            final source? when release => l10n.artworkReleaseCoverUnanswered(
              source,
            ),
            _ when picture || release => l10n.artworkPictureUnanswered,
            _ => l10n.artworkCoverUnanswered,
          });
          return;
        }
        asked.settled(ShellChannel.artwork, subject);
        if (result.writeBackFailures case final failures
            when failures.isNotEmpty) {
          _unwritten(
            asked,
            l10n,
            ArtSlot.front,
            failures,
            subject: inFile,
            title: title,
            leadsTo: leadsTo,
          );
          return;
        }
        if (writeBack && result.outcome == 'found') {
          asked.settled(ShellChannel.tagsOwed, inFile);
        }
        // Any word but these two reads as none.
        final text = switch (result.outcome) {
          'found' when release => switch (result.providerName) {
            final source? when result.provider != _coverArtArchive =>
              l10n.artworkReleaseCoverFrom(source),
            _ => l10n.artworkReleaseCoverFound,
          },
          _ when release => l10n.artworkReleaseCoverNone,
          'found' =>
            picture ? l10n.artworkPictureFound : l10n.artworkCoverFound,
          _ when !picture => l10n.artworkCoverNotFound,
          _ when replace && held => l10n.artworkPictureNotFoundKept,
          _ => l10n.artworkPictureNotFound,
        };
        if (!_saidHere(asked, ArtSlot.front, text, failed: false)) {
          asked.messenger.answer(text);
        }
      } on WaxDeckApiException catch (e) {
        // Somebody may have pinned it since the pin was read.
        redraw();
        failed(switch (e.code) {
          'source-unavailable' when picture => l10n.artworkPictureNoSource,
          _ => explainError(l10n, e),
        });
      }
    });
  }

  /// What this grid redraws of its own once a write to a slot lands,
  /// read before the write is sent: it may land once the grid has gone.
  /// The rest is the write path's: the slot listing is one of the
  /// catalog's reads, and read again it names each slot's new version, so
  /// every surface that draws the cover draws it under a new URL.
  VoidCallback _redrawer() {
    final container = ProviderScope.containerOf(context, listen: false);
    final pid = widget.pid;
    final entity = widget.entityType;
    return () {
      // Setting an entity's front cover pins it and clearing one leaves
      // the pin as it stood, so the switch below is stale either way.
      if (entity != null) {
        container.invalidate(entityArtLockProvider((type: entity, pid: pid)));
      }
      if (mounted) setState(() {});
    };
  }

  /// Pins or unpins the front cover, which is the one way out of a
  /// cover cleared and left pinned: setting artwork cannot express
  /// "stop refusing", and clearing it again does nothing. An entity's
  /// pin is its own endpoint; an item's rides the field-lock surface
  /// under the `art` name. Either spelling is the whole-artwork pin,
  /// which gates the auxiliary slots' automatic fills as well.
  Future<void> _setLock(bool locked) => _writeLock(ArtSlot.front, locked);

  /// Pins or unpins one auxiliary slot's own lock. The whole-artwork
  /// pin above gates every role's automatic fill as well, so a slot can
  /// be held with nothing set here; the read says which pin holds it,
  /// and the tile captions that state rather than hiding the toggle -
  /// a slot the cover pin holds can still take a pin of its own, which
  /// outlives the cover pin coming off.
  Future<void> _setSlotLock(ArtSlot slot, bool locked) =>
      _writeLock(slot, locked);

  /// The one lock writer, keyed by slot. The front takes the
  /// whole-artwork spelling on both branches (`art`, or the entity
  /// endpoint's default role); every other slot takes its own.
  Future<void> _writeLock(ArtSlot slot, bool locked) async {
    final front = slot == ArtSlot.front;
    final entity = widget.entityType;
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final leadsTo = _leadsTo;
    final subject = _subject('pin', slot);
    final name = _name(l10n, slot);
    final repository = ref.read(repositoryProvider);
    final writes = ref.read(catalogWritesProvider);
    final container = ProviderScope.containerOf(context, listen: false);
    final pid = widget.pid;
    final alone = widget.form != ArtworkForm.slots;
    // The front cover's pin is the switch under the grid.
    final at = front ? null : slot;
    setState(() => _note = null);
    await runAs((role: slot.role, action: _ArtAction.pin), () async {
      try {
        if (entity == null) {
          await repository.setItemLocks(
            widget.pid,
            fields: <String>[front ? 'art' : 'art.${slot.role}'],
            locked: locked,
          );
        } else {
          await repository.setEntityArtworkLock(
            entity,
            widget.pid,
            role: slot.role,
            locked: locked,
          );
        }
        // Through what was read before the await: the pin may have been
        // written while this screen was being left, and a disposed ref
        // throws, escaping into the future the switch discards. The slot
        // listing, which says which pin holds a slot, is swept.
        writes.landed();
        if (entity != null) {
          container.invalidate(entityArtLockProvider((type: entity, pid: pid)));
        }
        asked.settled(ShellChannel.artwork, subject);
        // The switch under a picture or a cover shows its state.
        if (alone) return;
        final text = switch ((front, locked)) {
          (true, true) => l10n.artworkLockPinned,
          (true, false) => l10n.artworkLockUnpinned,
          (false, true) => l10n.artworkSlotPinned(slot.labelOf(l10n)),
          (false, false) => l10n.artworkSlotUnpinned(slot.labelOf(l10n)),
        };
        if (!_saidHere(asked, at, text, failed: false)) {
          asked.messenger.answer(text);
        }
      } on WaxDeckApiException catch (e) {
        _failed(
          asked,
          at,
          explainError(l10n, e),
          subject: subject,
          name: name,
          leadsTo: leadsTo,
        );
      }
    });
  }

  @override
  Widget build(BuildContext context) =>
      widget.form == ArtworkForm.slots ? _grid(context) : _alone(context);

  Widget _grid(BuildContext context) {
    final roles = ref.watch(itemArtRolesProvider(widget.pid));
    final own = <String, ArtRoleInfo>{
      for (final role in roles.value?.roles ?? const <ArtRoleInfo>[])
        role.role: role,
    };
    final picker = ref.watch(filePickerProvider);
    final l10n = context.l10n;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: l10n.artworkTitle),
        if (roles.hasError)
          WaxBanner(
            message: l10n.artworkSlotsUnreadable,
            tone: WaxBannerTone.caution,
          ),
        Wrap(
          spacing: WaxSpace.s12,
          runSpacing: WaxSpace.s12,
          children: <Widget>[
            for (final slot in ArtSlot.values)
              _SlotTile(
                slot: slot,
                read: roles.hasValue,
                info: own[slot.role],
                // A front cover with nothing of its own still draws:
                // what appears is the album's or the artist's, and the
                // caption is what says so. A pin with nothing behind it
                // is nothing of its own: the catalog synthesizes a row
                // for it, but the read endpoint still answers the
                // album's cover, so treating that row as an image would
                // blank a tile whose picture the header is showing.
                inherited:
                    slot == ArtSlot.front &&
                    (own[ArtSlot.front.role]?.pinnedEmpty ?? true) &&
                    widget.hasArtwork,
                // The resolved cover's provenance belongs to the front
                // tile alone: it is the only slot that inherits, and the
                // only one an inherited picture can appear in.
                resolved: slot == ArtSlot.front ? roles.value?.artSource : null,
                // The front draws what a cover read answers, its own or
                // inherited; every other slot its own picture.
                artUrl: slot == ArtSlot.front
                    ? roles.value?.artUrl
                    : own[slot.role]?.url,
                working: _workOn(slot),
                waiting: busy,
                canPick: picker != null,
                domain: widget.domain,
                note: _noteAt(slot),
                // Null on the front, whose pin is the whole-artwork one
                // and gets its own switch under the grid; drawing it
                // twice would offer the same write in two places.
                //
                // The role's own pin, not the effective lock: the
                // toggle writes this slot's own lock, so drawing the
                // effective one would show a slot the cover pin holds
                // as pinned and then not move when it was released.
                locked: slot == ArtSlot.front
                    ? null
                    : own[slot.role]?.ownPin ?? false,
                // The same fallback the server's own lock read applies:
                // a slot with no row of its own has no pin of its own,
                // so the only thing that can hold it is the front row's
                // pin, which is the whole-artwork one. The catalog
                // synthesizes a row only for a pin that is actually set,
                // so a held-but-imageless auxiliary slot has no row at
                // all and would otherwise draw no caption.
                heldByCoverPin:
                    slot != ArtSlot.front &&
                    (own[slot.role]?.heldByCoverPin ??
                        (own[ArtSlot.front.role]?.roleLocked ?? false)),
                onTogglePin: (locked) => _setSlotLock(slot, locked),
                onPick: () => _pick(slot),
                onClear: () => _clear(slot),
                onDropped: (files) => _uploadDropped(slot, files),
              ),
          ],
        ),
        if (widget.releaseCover) ...<Widget>[
          const SizedBox(height: WaxSpace.s12),
          _releaseCover(l10n, held: own[ArtSlot.front.role] != null),
        ],
        const SizedBox(height: WaxSpace.s12),
        Builder(
          builder: (context) {
            // The pin state's read differs by branch: an entity's pin
            // survives its cover being cleared, so it has an endpoint
            // of its own, while an item's rides the front row of the
            // slot listing this grid already holds (the catalog
            // synthesizes that row for a pinned empty slot, so the
            // state this switch exists for is never rowless).
            final bool value;
            final bool known;
            if (widget.entityType case final entity?) {
              final lock = ref.watch(
                entityArtLockProvider((type: entity, pid: widget.pid)),
              );
              value = lock.value ?? false;
              known = lock.hasValue;
            } else {
              value = own[ArtSlot.front.role]?.locked ?? false;
              known = roles.hasValue;
            }
            return WaxSettingRow(
              title: l10n.artworkLockTitle,
              info: _withHolder(
                l10n.artworkLockHelp,
                _pinnedBy(l10n, own[ArtSlot.front.role]?.pin),
              ),
              control: WaxSwitch(
                label: l10n.artworkLockTitle,
                value: value,
                semanticsId: SemanticsIds.artLock,
                // Dead until the pin is known. Off is what an unread
                // lock draws as, so a pinned cover reads as unpinned
                // while the read is in flight or after it failed -
                // and a tap in that window would write the state the
                // switch is only guessing at.
                onChanged: busy || !known ? null : _setLock,
              ),
            );
          },
        ),
        // Under the switch, which stays where it was pressed.
        ?_noteAt(null),
      ],
    );
  }

  Widget _releaseCover(AppLocalizations l10n, {required bool held}) {
    final working = _workOn(ArtSlot.front) == _ArtAction.automatic;
    final waits = widget.releaseCoverWaits;
    return WaxButton(
      label: l10n.artworkReleaseCover,
      icon: WaxIcons.refresh,
      kind: WaxButtonKind.tonal,
      detail: waits,
      semanticsId: SemanticsIds.artReleaseCover,
      busy: working,
      onPressed: waits == null && (!busy || working)
          ? () => _refresh(replace: true, held: held)
          : null,
    );
  }

  /// A picture or a cover alone: the image, what it is beside it, what can
  /// be done with it, and whether anything automatic may change it.
  Widget _alone(BuildContext context) {
    final roles = ref.watch(itemArtRolesProvider(widget.pid));
    final info = roles.value?.roles
        .where((r) => r.role == ArtSlot.front.role)
        .firstOrNull;
    final read = roles.hasValue;
    final held = info != null && !info.pinnedEmpty;
    final inherited = !held && widget.hasArtwork;
    final entity = widget.entityType;
    final lock = widget.editable && entity != null
        ? ref.watch(entityArtLockProvider((type: entity, pid: widget.pid)))
        : null;
    // Null until it is read.
    final kept = lock?.value;
    final picker = ref.watch(filePickerProvider);
    final store = ref.watch(artworkStoreProvider);
    final l10n = context.l10n;
    final colors = WaxColors.of(context);
    final round = _round;
    final title = round ? l10n.artworkPictureTitle : l10n.artworkCoverTitle;
    final state = !read
        ? null
        : held
        ? _heldState(l10n, info)
        : inherited
        ? l10n.artworkStateInherited
        : round
        ? l10n.artworkPictureNone
        : l10n.artworkCoverNone;
    final source = read
        ? _sourceLine(l10n, info, inherited, roles.value?.artSource)
        : null;
    final pinnedBy = widget.editable ? _pinnedBy(l10n, info?.pin) : null;
    final working = _workOn(ArtSlot.front);
    bool live(_ArtAction action) => !busy || working == action;
    // Which of the automatic two applies turns on what is held and on the
    // pin, so neither is offered until both are read.
    final automatic = switch (kept) {
      final kept? when read => kept || (held && info.source == 'user'),
      _ => false,
    };
    final look = read && !held && kept == false;
    final keepLabel = !(read ? held : widget.hasArtwork)
        ? l10n.artworkKeepEmpty
        : round
        ? l10n.artworkPictureKeep
        : l10n.artworkCoverKeep;
    final buttons = <Widget>[
      WaxButton(
        label: round ? l10n.artworkPictureChoose : l10n.artworkCoverChoose,
        icon: WaxIcons.edit,
        kind: WaxButtonKind.tonal,
        semanticsId: SemanticsIds.artSlotSet(ArtSlot.front.role),
        busy: working == _ArtAction.set,
        onPressed: live(_ArtAction.set) && picker != null
            ? () => _pick(ArtSlot.front)
            : null,
      ),
      if (held)
        WaxButton(
          label: round ? l10n.artworkPictureRemove : l10n.artworkCoverRemove,
          icon: WaxIcons.delete,
          kind: WaxButtonKind.text,
          semanticsId: SemanticsIds.artSlotClear(ArtSlot.front.role),
          busy: working == _ArtAction.clear,
          onPressed: live(_ArtAction.clear)
              ? () => _clear(ArtSlot.front)
              : null,
        ),
      if (automatic)
        WaxButton(
          label: round
              ? l10n.artworkPictureAutomatic
              : l10n.artworkCoverFromFeed,
          icon: WaxIcons.refresh,
          kind: WaxButtonKind.text,
          semanticsId: SemanticsIds.artAutomatic,
          busy: working == _ArtAction.automatic,
          onPressed: live(_ArtAction.automatic)
              ? () => _refresh(replace: true, held: held)
              : null,
        ),
      if (look)
        WaxButton(
          label: l10n.artworkLookAgain,
          icon: WaxIcons.refresh,
          kind: WaxButtonKind.text,
          semanticsId: SemanticsIds.artLookAgain,
          busy: working == _ArtAction.look,
          onPressed: live(_ArtAction.look)
              ? () => _refresh(replace: false, held: false)
              : null,
        ),
    ];
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: title),
        if (roles.hasError)
          WaxBanner(
            message: round
                ? l10n.artworkPictureUnreadable
                : l10n.artworkCoverUnreadable,
            tone: WaxBannerTone.caution,
          ),
        Semantics(
          identifier: SemanticsIds.artSlot(ArtSlot.front.role),
          container: true,
          child: AudioDropArea(
            enabled: widget.editable && !busy,
            formats: () async =>
                const UploadFormatSets.only(kArtworkExtensions),
            hint: l10n.artworkDropHere,
            semanticsId: SemanticsIds.artSlotDrop(ArtSlot.front.role),
            onDropped: (files) => _uploadDropped(ArtSlot.front, files),
            child: LayoutBuilder(
              builder: (context, pane) {
                final size = pane.maxWidth < 400 ? 128.0 : 160.0;
                // Beside the lines only where there is room for them both:
                // not on a phone, nor in a sheet.
                final beside = pane.maxWidth >= 640;
                final shape = round ? ArtworkShape.circle : ArtworkShape.square;
                final image = Stack(
                  children: <Widget>[
                    ArtworkImage(
                      size: size,
                      shape: shape,
                      artwork: held || inherited
                          ? store.source(roles.value?.artUrl)
                          : null,
                      domain: widget.domain,
                      semanticLabel: state == null
                          ? title
                          : l10n.artworkSlotSpoken(
                              title,
                              [state, ?source, ?pinnedBy].join(', '),
                            ),
                    ),
                    if (working != null)
                      Positioned.fill(
                        child: DecoratedBox(
                          decoration: BoxDecoration(
                            color: colors.scrim.withValues(alpha: 0.6),
                            borderRadius: BorderRadius.circular(
                              ArtworkImage.cornerRadius(shape, size),
                            ),
                          ),
                        ),
                      ),
                  ],
                );
                // The image's own label says all of them.
                final lines = ExcludeSemantics(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: <Widget>[
                      if (state != null)
                        ArtworkCaption(state, emphasis: held, maxLines: 3),
                      if (source != null) ArtworkCaption(source, maxLines: 3),
                      if (pinnedBy != null)
                        ArtworkCaption(pinnedBy, maxLines: 3),
                    ],
                  ),
                );
                final controls = <Widget>[
                  if (widget.editable)
                    // Held, in their place, until the read answers: the
                    // lines it brings land above them on a wide pane,
                    // and would move them out from under a press.
                    Visibility(
                      visible: read || roles.hasError,
                      maintainSize: true,
                      maintainAnimation: true,
                      maintainState: true,
                      child: Wrap(
                        spacing: WaxSpace.s8,
                        runSpacing: WaxSpace.s8,
                        children: buttons,
                      ),
                    ),
                  ?_noteAt(ArtSlot.front),
                ];
                return Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: <Widget>[
                    Row(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: <Widget>[
                        image,
                        const SizedBox(width: WaxSpace.s16),
                        Expanded(
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: <Widget>[
                              lines,
                              if (beside) ...<Widget>[
                                const SizedBox(height: WaxSpace.s12),
                                ...controls,
                              ],
                            ],
                          ),
                        ),
                      ],
                    ),
                    if (!beside) ...<Widget>[
                      const SizedBox(height: WaxSpace.s12),
                      ...controls,
                    ],
                  ],
                );
              },
            ),
          ),
        ),
        if (widget.editable) ...<Widget>[
          const SizedBox(height: WaxSpace.s12),
          WaxSettingRow(
            title: keepLabel,
            info: _withHolder(
              round ? l10n.artworkPictureKeepHelp : l10n.artworkCoverKeepHelp,
              pinnedBy,
            ),
            control: WaxSwitch(
              label: keepLabel,
              value: kept ?? false,
              semanticsId: SemanticsIds.artLock,
              // Dead until both are read: the pin it would write, and
              // what its own name says it keeps.
              onChanged: busy || kept == null || !read ? null : _setLock,
            ),
          ),
          ?_noteAt(null),
        ],
      ],
    );
  }
}

/// What a held picture is: its format and size.
String _heldState(AppLocalizations l10n, ArtRoleInfo held) {
  // Zero is the catalog saying it never measured this picture, not
  // that it is nothing wide. Saying so is the point: a bare "tiff"
  // reads as though nobody asked, and the two are different states -
  // one is a cover the server cannot decode, the other is one it
  // decoded and whose numbers this row simply left out.
  final size = (held.width ?? 0) > 0 && (held.height ?? 0) > 0
      ? l10n.artworkStateSize(held.width!, held.height!)
      : l10n.artworkStateSizeUnknown;
  return <String>[held.format ?? l10n.artworkStateImage, size].join(', ');
}

/// Who holds [pin], in the words of a picture, or null while it is off.
String? _pinnedBy(AppLocalizations l10n, LockHolder? pin) => pin == null
    ? null
    : switch (pin.service) {
        _ when pin.person => l10n.artworkPinnedByPerson,
        final service? => l10n.artworkPinnedByMatch(service),
        null => l10n.artworkPinnedByUnnamedMatch,
      };

/// A pin switch's [help], and who holds the pin while it is on.
String _withHolder(String help, String? pinnedBy) =>
    [help, ?pinnedBy].join('. ');

/// Where a picture drawn for a slot came from. A slot held carries its own
/// attribution; a front showing an inherited cover reports the rung that
/// answered instead.
String? _sourceLine(
  AppLocalizations l10n,
  ArtRoleInfo? held,
  bool inherited,
  ArtSource? resolved,
) {
  if (held != null && !held.pinnedEmpty) {
    return artRoleSourceLabel(l10n, held);
  }
  // The borrow note rides along here and nowhere else: a slot the item
  // owns cannot be borrowed, and the inherited case is the one where the
  // picture may be twice removed from this item.
  return inherited ? artSourceLabelWithBorrow(l10n, resolved) : null;
}

class _SlotTile extends ConsumerWidget {
  const _SlotTile({
    required this.slot,
    required this.read,
    required this.info,
    required this.inherited,
    required this.resolved,
    required this.artUrl,
    required this.working,
    required this.waiting,
    required this.canPick,
    required this.domain,
    required this.note,
    required this.locked,
    required this.heldByCoverPin,
    required this.onTogglePin,
    required this.onPick,
    required this.onClear,
    required this.onDropped,
  });

  static const _size = 132.0;

  final ArtSlot slot;

  /// Whether the slot listing has answered. Until it has, [info] is null
  /// for a slot that holds a picture too, so the tile says nothing of
  /// what it holds.
  final bool read;

  /// What the entity holds in this slot itself; null when it holds
  /// nothing.
  final ArtRoleInfo? info;

  final bool inherited;

  /// Where the picture this tile actually draws came from, for the
  /// front slot: the entity's own attribution where it holds one, the
  /// rung it inherits from where it does not. Null on every other slot,
  /// which never inherits and carries its own row instead.
  final ArtSource? resolved;

  final String? artUrl;

  /// What this slot's request in flight is doing: that control draws
  /// busy and the tile dims under the scrim.
  final _ArtAction? working;

  /// A request is in flight somewhere on the grid, so no control here
  /// takes a press but the one that started it.
  final bool waiting;

  final bool canPick;
  final WaxDomain domain;

  /// What this slot's last request came to, where the grid says it.
  final Widget? note;

  /// Whether this slot's **own** pin is set, or null where no pin is
  /// offered on this slot at all: the front cover, whose pin is the
  /// entity's whole one and gets its own switch under the grid, and
  /// every slot on an item whose kind the catalog does not curate art
  /// for.
  ///
  /// The slot's own pin rather than the effective lock, because that is
  /// what the toggle writes - falling back to the effective lock on a
  /// server that reports no role pin, which is what that server's own
  /// reading meant and is what keeps its slots releasable. The toggle
  /// stays live either way: a slot the whole-artwork pin holds can
  /// still take a pin of its own, and disabling it there was the
  /// earlier bug - it disabled the control on exactly the
  /// cleared-and-pinned slot it exists to release.
  final bool? locked;

  /// Held by the entity's whole-artwork pin while carrying no pin of
  /// its own, which is why the tile says so: unpinning here would leave
  /// the slot just as held, and nothing else on the grid explains that.
  final bool heldByCoverPin;

  final ValueChanged<bool> onTogglePin;
  final VoidCallback onPick;
  final VoidCallback onClear;
  final Future<void> Function(List<PickedAudioFile> files) onDropped;

  String? _stateOf(AppLocalizations l10n) {
    if (!read) return null;
    final held = info;
    // A pin with nothing behind it is not an empty slot: it refuses
    // every later write and shows nothing, and saying "Empty" here is
    // exactly the confusion the upstream lock report exists to end.
    if (held != null && held.pinnedEmpty) return l10n.artworkStatePinned;
    if (held != null) return _heldState(l10n, held);
    return inherited ? l10n.artworkStateInherited : l10n.artworkStateEmpty;
  }

  /// Whether [action]'s control is live: nothing in flight, or this is
  /// the control whose work it is, which keeps its press (and focus)
  /// while it draws busy.
  bool _live(_ArtAction action) => !waiting || working == action;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final state = _stateOf(l10n);
    final source = state == null
        ? null
        : _sourceLine(l10n, info, inherited, resolved);
    // The whole-artwork pin, whose switch is under the grid: a slot's own is
    // the button below.
    final pinnedBy = locked == null ? _pinnedBy(l10n, info?.pin) : null;
    final store = ref.watch(artworkStoreProvider);
    // Whether this slot holds a picture of its own, which is the one
    // question the three controls below each used to answer for
    // themselves. A pin with nothing behind it holds nothing.
    final holdsImage = info != null && !info!.pinnedEmpty;
    // The tile draws this slot's picture, which for `front` may be the
    // album's. An empty slot has no URL and draws the placeholder.
    final artwork = holdsImage || inherited ? store.source(artUrl) : null;
    return Semantics(
      identifier: SemanticsIds.artSlot(slot.role),
      container: true,
      child: AudioDropArea(
        enabled: !waiting,
        formats: () async => const UploadFormatSets.only(kArtworkExtensions),
        hint: l10n.artworkDropHint(slot.inlineOf(l10n)),
        semanticsId: SemanticsIds.artSlotDrop(slot.role),
        onDropped: onDropped,
        child: SizedBox(
          width: _size,
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              Stack(
                children: <Widget>[
                  ArtworkImage(
                    size: _size,
                    artwork: artwork,
                    // No title, so an empty slot draws the domain glyph:
                    // a title's initials there read as a picture.
                    domain: domain,
                    semanticLabel: state == null
                        ? slot.labelOf(l10n)
                        : l10n.artworkSlotSpoken(
                            slot.labelOf(l10n),
                            [state, ?source, ?pinnedBy].join(', '),
                          ),
                  ),
                  if (working != null)
                    Positioned.fill(
                      child: ColoredBox(
                        color: colors.scrim.withValues(alpha: 0.6),
                      ),
                    ),
                ],
              ),
              const SizedBox(height: WaxSpace.s8),
              // The image's own label says all of them.
              ExcludeSemantics(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: <Widget>[
                    Text(
                      slot.labelOf(l10n),
                      style: WaxType.label.copyWith(color: colors.textPrimary),
                    ),
                    // Unread, the line keeps its place, so what is under
                    // it does not move when the state lands. A space, as
                    // an empty line is not as tall as a worded one.
                    ArtworkCaption(state ?? '\u00A0', emphasis: info != null),
                    if (source != null) ArtworkCaption(source, maxLines: 3),
                    if (pinnedBy != null) ArtworkCaption(pinnedBy, maxLines: 3),
                  ],
                ),
              ),
              if (heldByCoverPin)
                ArtworkCaption(l10n.artworkHeldByCoverPin, maxLines: 2),
              const SizedBox(height: WaxSpace.s4),
              Row(
                children: <Widget>[
                  WaxIconButton(
                    glyph: WaxIcons.edit,
                    label: holdsImage
                        ? l10n.artworkReplaceSlot(slot.inlineOf(l10n))
                        : l10n.artworkSetSlot(slot.inlineOf(l10n)),
                    size: 16,
                    semanticsId: SemanticsIds.artSlotSet(slot.role),
                    busy: working == _ArtAction.set,
                    onPressed: _live(_ArtAction.set) && canPick ? onPick : null,
                  ),
                  WaxIconButton(
                    glyph: WaxIcons.delete,
                    label: l10n.artworkClearSlot(slot.inlineOf(l10n)),
                    size: 16,
                    semanticsId: SemanticsIds.artSlotClear(slot.role),
                    // Nothing of its own is nothing to clear: an
                    // inherited cover belongs to the album, and this
                    // screen is not where an album is edited. A pinned
                    // empty slot holds nothing either - clearing it
                    // again would do nothing at all, and the pin comes
                    // off through the field's own lock, not here.
                    busy: working == _ArtAction.clear,
                    onPressed: _live(_ArtAction.clear) && holdsImage
                        ? onClear
                        : null,
                  ),
                  if (locked case final pinned?)
                    WaxIconButton(
                      glyph: pinned ? WaxIcons.lock : WaxIcons.lockOpen,
                      label: pinned
                          ? l10n.artworkUnpinSlot(slot.inlineOf(l10n))
                          : l10n.artworkPinSlot(slot.inlineOf(l10n)),
                      detail: pinned ? _pinnedBy(l10n, info?.pin) : null,
                      active: pinned && (info?.pin?.person ?? false),
                      color: pinned ? colors.accent : null,
                      size: 16,
                      semanticsId: SemanticsIds.artLockRole(slot.role),
                      busy: working == _ArtAction.pin,
                      onPressed: _live(_ArtAction.pin)
                          ? () => onTogglePin(!pinned)
                          : null,
                    ),
                ],
              ),
              ?note,
            ],
          ),
        ),
      ),
    );
  }
}
