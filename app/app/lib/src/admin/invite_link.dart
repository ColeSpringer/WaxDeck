import 'package:flutter/services.dart';
import 'package:qr/qr.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../shell/semantics_ids.dart';

/// The modules of a QR code that reads [text], for a [WaxQrCode].
({int side, List<bool> dark}) qrModules(String text) {
  final image = QrImage(
    QrCode(
      payload: QrPayload.fromString(text),
      // Readable off a screen with a glare on it, and no larger for it
      // than a link needs.
      errorCorrectLevel: QrErrorCorrectLevel.medium,
    ),
  );
  final side = image.moduleCount;
  return (
    side: side,
    dark: <bool>[
      for (var row = 0; row < side; row++)
        for (var column = 0; column < side; column++) image.isDark(row, column),
    ],
  );
}

/// Whether [url]'s address is one that only the network it is on can reach:
/// this machine's own, a private one, or a name no public server answers
/// for.
bool onlyOnOwnNetwork(String url) {
  final host = Uri.parse(url).host.toLowerCase();
  if (host.contains(':')) {
    final address = Uri.parseIPv6Address(host);
    return host == '::1' ||
        address[0] & 0xfe == 0xfc ||
        address[0] == 0xfe && address[1] & 0xc0 == 0x80;
  }
  if (RegExp(r'^[\d.]+$').hasMatch(host)) {
    return switch (Uri.parseIPv4Address(host)) {
      [127 || 10, ...] || [192, 168, ...] || [169, 254, ...] => true,
      [172, final second, ...] => second >= 16 && second < 32,
      // Behind a carrier's or a mesh VPN's own addressing.
      [100, final second, ...] => second >= 64 && second < 128,
      _ => false,
    };
  }
  return !host.contains('.') ||
      const [
        '.local',
        '.localhost',
        '.lan',
        '.home.arpa',
        '.internal',
      ].any(host.endsWith);
}

/// An invite's link, shown this once: as text, to copy, and as a picture
/// for a phone beside this one.
class InviteLinkDialog extends StatefulWidget {
  const InviteLinkDialog({required this.invite, required this.url, super.key});

  final Invite invite;

  /// The whole link.
  final String url;

  @override
  State<InviteLinkDialog> createState() => _InviteLinkDialogState();
}

class _InviteLinkDialogState extends State<InviteLinkDialog> {
  late final _code = qrModules(widget.url);
  var _copied = false;

  Future<void> _copy() async {
    await Clipboard.setData(ClipboardData(text: widget.url));
    if (mounted) setState(() => _copied = true);
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final invite = widget.invite;
    final expires = invite.expiresAt;
    final life = expires == null ? 'forever' : 'until';
    return AlertDialog(
      scrollable: true,
      title: Text(l10n.adminInviteLinkTitle),
      content: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          if (onlyOnOwnNetwork(widget.url)) ...<Widget>[
            WaxBanner(
              message: l10n.adminInviteLinkLocal,
              tone: WaxBannerTone.caution,
              semanticsId: SemanticsIds.inviteLinkLocal,
            ),
            const SizedBox(height: WaxSpace.s12),
          ],
          Semantics(
            identifier: SemanticsIds.inviteLink,
            container: true,
            child: WaxProse(
              widget.url,
              style: WaxType.monoData.copyWith(color: colors.textPrimary),
            ),
          ),
          const SizedBox(height: WaxSpace.s12),
          WaxButton(
            label: _copied ? l10n.adminCopied : l10n.adminInviteLinkCopy,
            icon: _copied ? WaxIcons.check : WaxIcons.share,
            semanticsId: SemanticsIds.inviteLinkCopy,
            onPressed: _copy,
          ),
          const SizedBox(height: WaxSpace.s16),
          Center(
            child: WaxQrCode(
              side: _code.side,
              dark: _code.dark,
              label: l10n.adminInviteLinkQr,
              semanticsId: SemanticsIds.inviteLinkQr,
            ),
          ),
          const SizedBox(height: WaxSpace.s16),
          Text(
            l10n.adminInviteLinkWorks(
              life,
              expires == null ? '' : l10n.formatWeekday(expires),
              // How many it still lets in.
              invite.maxUses == 0 ? 0 : invite.maxUses - invite.usedCount,
            ),
            style: WaxType.bodySmall.copyWith(color: colors.textSecondary),
          ),
        ],
      ),
      actions: <Widget>[
        WaxButton(
          label: l10n.commonDone,
          kind: WaxButtonKind.text,
          semanticsId: SemanticsIds.inviteLinkDone,
          onPressed: () => Navigator.of(context).pop(),
        ),
      ],
    );
  }
}
