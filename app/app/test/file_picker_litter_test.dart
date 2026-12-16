import 'package:flutter_test/flutter_test.dart';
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

  test('a path is under litter when any folder in it is', () {
    expect(underLitterFolder(''), isFalse);
    expect(underLitterFolder('CD1/Bonus'), isFalse);
    expect(underLitterFolder('@eaDir'), isTrue);
    expect(underLitterFolder('CD1/.AppleDouble/x'), isTrue);
    expect(underLitterFolder('CD1/._hidden'), isTrue);
  });

  test('keep passes litter over without counting it', () {
    final builder = FolderPickBuilder(const UploadFormatSets());
    expect(builder.keep('._Track.mp3'), isFalse);
    expect(builder.keep('.DS_Store'), isFalse);
    expect(builder.keep('a.mp3', folders: '@eaDir'), isFalse);
    expect(builder.keep('a.mp3', folders: 'CD1'), isTrue);
    expect(builder.keep('cover.jpg'), isFalse);
    final pick = builder.build();
    expect(pick.skippedUnsupported, 1, reason: 'only the cover is a skip');
    expect(pick.skippedDrm, 0);
  });
}
