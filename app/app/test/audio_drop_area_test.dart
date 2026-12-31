import 'dart:io';
import 'dart:typed_data';

import 'package:desktop_drop/desktop_drop.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/uploads/audio_drop_area.dart';
import 'package:waxdeck/src/uploads/file_picker_port.dart';

void main() {
  test(
    'flattens web-style directory items, rebuilding relative dirs',
    () async {
      // The shape desktop_drop delivers for a web folder drop. On the
      // test VM the io XFile ignores the name it is handed and splits
      // one off the path, so the fakes join the host's way.
      final sep = Platform.pathSeparator;
      String fake(String name) => '${sep}drop-fake$sep$name';
      DropItemFile file(String name) => DropItemFile.fromData(
        Uint8List(4),
        name: name,
        length: 4,
        path: fake(name),
      );
      final items = <DropItem>[
        DropItemDirectory(fake('Boxset'), [
          DropItemDirectory(fake('CD1'), [file('one.flac')], name: 'CD1'),
          DropItemDirectory(fake('CD2'), [file('two.flac')], name: 'CD2'),
          file('cover.jpg'),
        ], name: 'Boxset'),
        file('loose.mp3'),
      ];

      final drop = await normalizeDrop(items, const UploadFormatSets());
      final picked = drop.files;
      expect(picked, hasLength(3));
      final byName = {for (final p in picked) p.name: p};
      expect(byName['one.flac']!.relativeDir, 'Boxset/CD1');
      expect(byName['two.flac']!.relativeDir, 'Boxset/CD2');
      expect(byName['loose.mp3']!.relativeDir, '');
      // The jpg fell to the extension filter, and was counted rather
      // than lost: the drop path reports skips the way a folder pick
      // does.
      expect(byName.containsKey('cover.jpg'), isFalse);
      expect(drop.skippedUnsupported, 1);
      expect(drop.skippedDrm, 0);
    },
  );

  test('expands an on-disk directory item recursively', () async {
    final root = await Directory.systemTemp.createTemp('waxdeck-drop-test');
    addTearDown(() => root.delete(recursive: true));
    final disc = Directory('${root.path}/CD1');
    await disc.create();
    await File('${root.path}/top.mp3').writeAsBytes(List.filled(8, 1));
    await File('${disc.path}/deep.flac').writeAsBytes(List.filled(8, 2));
    await File('${disc.path}/notes.txt').writeAsString('skip me');

    // Linux and Windows deliver a dropped folder as a plain path item.
    final drop = await normalizeDrop([
      DropItemFile(root.path),
    ], const UploadFormatSets());
    final picked = drop.files;
    expect(picked, hasLength(2));
    expect(drop.skippedUnsupported, 1, reason: 'notes.txt was counted');
    final byName = {for (final p in picked) p.name: p};
    final rootName = root.path.split(Platform.pathSeparator).last;
    expect(byName['top.mp3']!.relativeDir, rootName);
    expect(byName['deep.flac']!.relativeDir, '$rootName/CD1');
    expect(byName['deep.flac']!.path, isNotNull);
    expect(byName['deep.flac']!.size, 8);
  });

  test('filters loose files to the accepted extension set', () async {
    DropItemFile data(String name) => DropItemFile.fromData(
      Uint8List(2),
      name: name,
      length: 2,
      path: '/drop-fake/$name',
    );
    final drop = await normalizeDrop([
      data('keep.OPUS'),
      data('drop.pdf'),
      data('extensionless'),
      data('book.aax'),
    ], const UploadFormatSets());
    expect(drop.files.map((p) => p.name), ['keep.OPUS']);
    // The Audible file counts apart: its report is a refusal with a
    // reason, not a filter.
    expect(drop.skippedUnsupported, 2);
    expect(drop.skippedDrm, 1);
  });

  test('the zip set admits archives only', () async {
    DropItemFile data(String name) => DropItemFile.fromData(
      Uint8List(2),
      name: name,
      length: 2,
      path: '/drop-fake/$name',
    );
    final drop = await normalizeDrop([
      data('backup.zip'),
      data('song.mp3'),
    ], const UploadFormatSets.only({'zip'}));
    expect(drop.files.map((p) => p.name), ['backup.zip']);
  });

  group('system litter', () {
    Future<Directory> tree() async {
      final root = await Directory.systemTemp.createTemp('waxdeck-litter-test');
      addTearDown(() => root.delete(recursive: true));
      return root;
    }

    Future<void> write(Directory root, String path) async {
      final file = File('${root.path}/$path');
      await file.parent.create(recursive: true);
      await file.writeAsBytes(List.filled(4, 1));
    }

    test('a litter file is passed over, uncounted', () async {
      final root = await tree();
      await write(root, 'real.mp3');
      await write(root, '._real.mp3');
      await write(root, '.DS_Store');
      await write(root, 'THUMBS.DB');
      await write(root, 'Desktop.ini');
      await write(root, 'Icon\r');
      final drop = await normalizeDrop([
        DropItemFile(root.path),
      ], const UploadFormatSets());
      expect(drop.files.map((p) => p.name), ['real.mp3']);
      expect(drop.skippedUnsupported, 0, reason: 'litter is not a skip');
      expect(drop.skippedDrm, 0);
    });

    test('a litter folder is pruned with everything under it', () async {
      final root = await tree();
      await write(root, 'CD1/real.mp3');
      await write(root, '@eaDir/real.mp3/SYNOFILE_THUMB.mp3');
      await write(root, 'CD1/@__thumb/cover.mp3');
      await write(root, '.@__thumb/a.mp3');
      await write(root, '.APPLEDOUBLE/deep/b.flac');
      await write(root, 'CD1/._hidden/c.flac');
      final drop = await normalizeDrop([
        DropItemFile(root.path),
      ], const UploadFormatSets());
      expect(drop.files.map((p) => p.name), ['real.mp3']);
      expect(drop.files.single.relativeDir, endsWith('/CD1'));
      expect(drop.skippedUnsupported, 0);
      expect(drop.skippedDrm, 0);
    });

    test('a litter folder inside a web-style drop is pruned too', () async {
      DropItemFile file(String name) => DropItemFile.fromData(
        Uint8List(4),
        name: name,
        length: 4,
        path: '/drop-fake/$name',
      );
      final drop = await normalizeDrop([
        DropItemDirectory('/drop-fake/Boxset', [
          file('one.flac'),
          file('._one.flac'),
          DropItemDirectory('/drop-fake/@eaDir', [
            file('thumb.flac'),
          ], name: '@eaDir'),
        ], name: 'Boxset'),
      ], const UploadFormatSets());
      expect(drop.files.map((p) => p.name), ['one.flac']);
      expect(drop.skippedUnsupported, 0);
    });

    test("an old library's contents leave its trash behind", () async {
      final root = await tree();
      await write(root, 'Album/real.mp3');
      await write(root, '.waxbin-trash/deleted.mp3');
      await write(root, '#recycle/binned.mp3');
      // Everything in the folder, selected and dragged, not the folder.
      final drop = await normalizeDrop([
        for (final name in ['Album', '.waxbin-trash', '#recycle'])
          DropItemFile('${root.path}/$name'),
      ], const UploadFormatSets());
      expect(drop.files.map((p) => p.name), ['real.mp3']);
      expect(drop.skippedUnsupported, 0);

      final web = await normalizeDrop([
        for (final (dir, name) in [
          ('Album', 'real.mp3'),
          ('.waxbin-trash', 'deleted.mp3'),
        ])
          DropItemDirectory('/drop-fake/$dir', [
            DropItemFile.fromData(
              Uint8List(4),
              name: name,
              length: 4,
              path: '/drop-fake/$dir/$name',
            ),
          ], name: dir),
      ], const UploadFormatSets());
      expect(web.files.map((p) => p.name), ['real.mp3']);

      // Dropped alone, it is what somebody chose.
      final alone = await normalizeDrop([
        DropItemFile('${root.path}/.waxbin-trash'),
      ], const UploadFormatSets());
      expect(alone.files.map((p) => p.name), ['deleted.mp3']);
    });

    test('litter does not hide the real skips beside it', () async {
      final root = await tree();
      await write(root, 'real.mp3');
      await write(root, 'notes.txt');
      await write(root, 'book.aax');
      await write(root, '.DS_Store');
      await write(root, '@eaDir/x.txt');
      final drop = await normalizeDrop([
        DropItemFile(root.path),
      ], const UploadFormatSets());
      expect(drop.skippedUnsupported, 1);
      expect(drop.skippedDrm, 1);
    });
  });
}
