import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'admin_providers.dart';

/// Reads the backup list again as a screen that shows it opens on one read
/// before, keeping that until the answer is there.
///
/// The list outlives the screen and is read again only while it holds a
/// running backup, or when one ends. A backup the schedule started hours
/// ago would not be on it. What watches the list sits under this, so a
/// first opening has not read it yet and reads it once.
class RereadBackups extends ConsumerStatefulWidget {
  const RereadBackups({required this.child, super.key});

  final Widget child;

  @override
  ConsumerState<RereadBackups> createState() => _RereadBackupsState();
}

class _RereadBackupsState extends ConsumerState<RereadBackups> {
  @override
  void initState() {
    super.initState();
    if (!ref.exists(backupsProvider)) return;
    // Once the frame is built: nothing may move a provider while it is.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) ref.invalidate(backupsProvider);
    });
  }

  @override
  Widget build(BuildContext context) => widget.child;
}
