import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/downloads/downloads_controller.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

void main() {
  group('downloads sorted on the client', () {
    DownloadEntry entry(String pid, String title, {String? sortKey}) =>
        DownloadEntry(
          record: DownloadedItem(
            pid: pid,
            sizeBytes: 1,
            files: 1,
            complete: true,
          ),
          item: ItemSummary(
            pid: pid,
            mediaType: MediaType.music,
            title: title,
            sortKey: sortKey,
            durationMs: 1000,
          ),
        );

    test('list a medium in the order the catalog files its titles', () {
      final state = DownloadsState(
        entries: <DownloadEntry>[
          entry('tr-1', 'The Zebra Song', sortKey: 'zebra song'),
          entry('tr-2', 'Track 10', sortKey: 'track 0000000010'),
          entry('tr-3', 'apple tune', sortKey: 'apple tune'),
          entry('tr-4', 'Track 2', sortKey: 'track 0000000002'),
        ],
      );
      expect(state.groups.single.entries.map((e) => e.title), [
        'apple tune',
        'Track 2',
        'Track 10',
        'The Zebra Song',
      ]);
    });

    test('fall back to the lowercase title for a row with no key', () {
      final state = DownloadsState(
        entries: <DownloadEntry>[
          entry('tr-1', 'Zeta'),
          entry('tr-2', 'alpha'),
          entry('tr-3', 'Mid', sortKey: 'mid'),
        ],
      );
      expect(state.groups.single.entries.map((e) => e.title), [
        'alpha',
        'Mid',
        'Zeta',
      ]);
    });

    test('put rows of one key in pid order, as they were read', () {
      final entries = <DownloadEntry>[
        for (var i = 0; i < 40; i++)
          entry(
            'tr-${i.toString().padLeft(2, '0')}',
            'Hobbit $i',
            sortKey: 'hobbit',
          ),
      ];
      final ascending = [for (final e in entries) e.pid];
      List<String> pids(List<DownloadEntry> read) => [
        for (final e in DownloadsState(entries: read).groups.single.entries)
          e.pid,
      ];
      expect(pids(entries), ascending);
      expect(pids(entries.reversed.toList()), ascending);
    });
  });
}
