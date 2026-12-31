import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/uploads/file_picker_io.dart';
import 'package:waxdeck/src/uploads/file_picker_port.dart';

// The litter rules every folder walk shares, mirroring WaxBin's
// fsx.IsJunk: the walks' own tests cover that each one applies them.
void main() {
  test('names are litter by prefix and by list, compared case-folded', () {
    for (final name in [
      '._Track.mp3',
      '._',
      '.DS_Store',
      '.ds_store',
      'Thumbs.db',
      'THUMBS.DB',
      'desktop.ini',
      'Desktop.INI',
      'Icon\r',
      '@eaDir',
      '@EADIR',
      '@__thumb',
      '.@__thumb',
      '.AppleDouble',
      '.appledouble',
    ]) {
      expect(isLitterName(name), isTrue, reason: name);
    }
    for (final name in [
      'Track.mp3',
      '.hidden',
      '_Track.mp3',
      'Icon',
      'a._b.mp3',
      '@eaDir2',
      'thumbs.db.mp3',
    ]) {
      expect(isLitterName(name), isFalse, reason: name);
    }
  });

  test('folders pass over system folders too, files only litter', () {
    for (final name in [
      '#recycle',
      '@Recycle',
      r'$RECYCLE.BIN',
      '.Trashes',
      '.Trash',
      '.Trash-1000',
      '.trash-0',
      '#snapshot',
      '@Recently-Snapshot',
      '.zfs',
      '.snapshot',
      '.Snapshots',
      '.stversions',
      'Lost+Found',
      'System Volume Information',
      '.Spotlight-V100',
      '@eaDir',
      '._x',
    ]) {
      expect(isPassedOverFolder(name), isTrue, reason: name);
    }
    for (final name in [
      'Trash',
      '.Trash-',
      '.Trash-10a',
      'recycle',
      '#recycle.mp3',
      'CD1',
    ]) {
      expect(isPassedOverFolder(name), isFalse, reason: name);
    }
    expect(isLitterName('#recycle.mp3'), isFalse);
    expect(isLitterName('#recycle'), isFalse);
  });

  test('a path is under litter when any folder in it is', () {
    expect(underPassedOverFolder(''), isFalse);
    expect(underPassedOverFolder('CD1/Bonus'), isFalse);
    expect(underPassedOverFolder('@eaDir'), isTrue);
    expect(underPassedOverFolder('CD1/.AppleDouble/x'), isTrue);
    expect(underPassedOverFolder('CD1/._hidden'), isTrue);
    expect(underPassedOverFolder(r'$RECYCLE.BIN/x'), isTrue);
    expect(underPassedOverFolder('Music/.Trash-1000/Album'), isTrue);
    expect(underPassedOverFolder('Trash/Album'), isFalse);
  });

  test('keep passes litter over without counting it', () {
    final builder = FolderPickBuilder(const UploadFormatSets());
    expect(builder.keep('._Track.mp3'), isFalse);
    expect(builder.keep('.DS_Store'), isFalse);
    expect(builder.keep('a.mp3', folders: '@eaDir'), isFalse);
    expect(builder.keep('a.mp3', folders: 'CD1'), isTrue);
    expect(builder.keep('a.mp3', folders: '#recycle/CD1'), isFalse);
    expect(builder.keep('a.mp3', folders: '@Recently-Snapshot'), isFalse);
    expect(builder.keep('#recycle.mp3'), isTrue);
    expect(builder.keep('a.mp3', folders: 'Trash'), isTrue);
    expect(builder.keep('cover.jpg'), isFalse);
    final pick = builder.build();
    expect(pick.skippedUnsupported, 1, reason: 'only the cover is a skip');
    expect(pick.skippedDrm, 0);
  });

  test("a library's own trash is passed over, uncounted", () async {
    final root = await Directory.systemTemp.createTemp('waxdeck-trash-test');
    addTearDown(() => root.delete(recursive: true));
    for (final path in ['Album/01.mp3', '.waxbin-trash/x.mp3']) {
      final file = File('${root.path}/$path');
      await file.parent.create(recursive: true);
      await file.writeAsBytes(List.filled(4, 1));
    }
    final walked = await expandDroppedDirectory(
      root.path,
      const UploadFormatSets(),
    );
    expect(walked.files.map((f) => f.name), ['01.mp3']);
    expect(walked.skippedUnsupported, 0);

    final builder = FolderPickBuilder(const UploadFormatSets());
    expect(builder.keep('x.mp3', folders: '.waxbin-trash'), isFalse);
    expect(builder.keep('x.mp3', folders: 'Music/.WaxBin-Trash/a'), isFalse);
    expect(builder.build().skippedUnsupported, 0);
  });
}
