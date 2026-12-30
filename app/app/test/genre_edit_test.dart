import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/metadata/genre_edit.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

final _known = GenreNames(const [
  GenreNode(name: 'Hip Hop', aliases: ['Rap', 'hiphop']),
  GenreNode(name: 'Rock'),
]);

/// Twelve tracks of Rock, one of which is also Dub.
GenreEdit _twelve([GenreChange staged = const GenreChange()]) =>
    GenreEdit.ofTracks(
      [
        ['Rock', 'Dub'],
        for (var i = 0; i < 11; i++) ['Rock'],
      ],
      names: GenreNames(),
      staged: staged,
    );

extension on GenreEdit {
  GenreEdit on(GenreChange staged) =>
      GenreEdit(names: names, held: held, total: total, staged: staged);

  List<String> get drawn => [
    for (final (:name, :onSome) in chips)
      onSome == null ? name : '$name $onSome of $total',
  ];

  List<String> get said => [
    for (final (:name, :adds, :tracks) in lines)
      '${adds ? '+' : '-'}$name $tracks',
  ];
}

void main() {
  test('names go by letters and digits, and by the tree where it is known', () {
    final plain = GenreNames();
    expect(plain.key('Hip-Hop'), plain.key(' hip  hop'));
    expect(plain.key('Rap'), isNot(plain.key('Hip Hop')));
    expect(plain.key('ロック'), isNotEmpty);
    expect(_known.key('rap'), _known.key('Hip-Hop'));
    expect(_known.nameOf('HipHop'), 'Hip Hop');
    expect(_known.nameOf(' Zeuhl '), 'Zeuhl');
    expect(_known.matches('Hip Hop', 'ra'), isTrue);
    expect(_known.matches('Rock', 'ra'), isFalse);
  });

  test('tracks are counted by genre, one that says it twice once', () {
    final edit = GenreEdit.ofTracks([
      ['Rap', 'Hip-Hop'],
      ['Hip Hop', 'Rock'],
      [],
    ], names: _known);
    expect(edit.drawn, ['Hip Hop 2 of 3', 'Rock 1 of 3']);
    expect(edit.isEmpty, isTrue);
  });

  test('a genre with and without its accents is one, as the server has it', () {
    final names = GenreNames();
    for (final (one, other) in [
      ('Música Mexicana', 'Musica mexicana'),
      ('Halk Müziği', 'Halk Muzigi'),
      ('Nhạc Việt', 'Nhac Viet'),
      ('Forro\u0301', 'Forró'),
    ]) {
      expect(names.key(one), names.key(other), reason: '$one, $other');
    }
    expect(names.matches('Música Mexicana', 'musica'), isTrue);
    final edit = GenreEdit.ofTracks([
      for (var i = 0; i < 11; i++) ['Música Mexicana'],
      ['Musica Mexicana'],
    ], names: names);
    expect(edit.held, [(name: 'Música Mexicana', tracks: 12)]);
  });

  test('an added genre goes to the tracks that lack it', () {
    expect(_twelve().drawn, ['Rock', 'Dub 1 of 12']);
    final ska = _twelve(const GenreChange(add: ['Ska']));
    expect(ska.drawn, ['Rock', 'Dub 1 of 12', 'Ska']);
    expect(ska.said, ['+Ska 12']);
    final dub = _twelve(const GenreChange(add: ['dub']));
    expect(dub.drawn, ['Rock', 'Dub']);
    expect(dub.said, ['+dub 11']);
  });

  test('a removed chip comes off the tracks that hold it, and one only staged '
      'is unstaged', () {
    final edit = _twelve(const GenreChange(add: ['Ska']));
    final less = edit.on(edit.removing('Ska'));
    expect(less.isEmpty, isTrue);
    final off = less.on(less.removing('Dub'));
    expect(off.drawn, ['Rock']);
    expect(off.said, ['-Dub 1']);
    expect(off.on(off.undoing('Dub')).drawn, ['Rock', 'Dub 1 of 12']);
    // Staged for every track, and held by one: gone from that one too.
    final all = _twelve(const GenreChange(add: ['Dub']));
    expect(all.on(all.removing('Dub')).said, ['-Dub 1']);
  });

  test('the picker stages what was ticked or unticked in it alone', () {
    final edit = _twelve();
    expect(edit.onAll, ['Rock']);
    expect(edit.on(edit.picked(['Rock'])).isEmpty, isTrue);
    expect(edit.on(edit.picked(['Rock', 'Dub'])).said, ['+Dub 11']);
    expect(edit.on(edit.picked(['Ska'])).said, ['+Ska 12', '-Rock 12']);

    // What was staged before it stays, unless it is what was pressed.
    final staged = edit.on(const GenreChange(add: ['Ska'], remove: ['Dub']));
    expect(staged.on(staged.picked(staged.onAll)).said, ['+Ska 12', '-Dub 1']);
    expect(staged.on(staged.picked(['Rock'])).said, ['-Dub 1']);
    final off = edit.on(const GenreChange(remove: ['Rock']));
    expect(off.on(off.picked(['rock'])).isEmpty, isTrue);
  });

  test('a change is counted again over what the tracks hold by now', () {
    const staged = GenreChange(add: ['Ska'], remove: ['Dub']);
    GenreEdit now(List<GenreCount> held, int total) => GenreEdit(
      names: GenreNames(),
      held: held,
      total: total,
      staged: staged,
    );
    expect(now([(name: 'Ska', tracks: 5)], 13).said, ['+Ska 8']);
    expect(now([(name: 'Ska', tracks: 13)], 13).isEmpty, isTrue);
    expect(now([(name: 'Rock', tracks: 12)], 13).drawn, [
      'Rock 12 of 13',
      'Ska',
    ]);
  });

  test('a saved change is on every track, beside its others', () {
    final edit = _twelve(const GenreChange(add: ['Ska'], remove: ['Dub']));
    expect(edit.saved, [(name: 'Rock', tracks: 12), (name: 'Ska', tracks: 12)]);
    expect(edit.savedOn(['Dub', 'Rock']), ['Rock', 'Ska']);
  });

  test('a save leaves the genres in the order the album is read in', () {
    final edit = GenreEdit(
      names: GenreNames(),
      held: const [
        (name: 'Rock', tracks: 12),
        (name: 'Dub', tracks: 12),
        (name: 'Ambient', tracks: 3),
      ],
      total: 12,
      staged: const GenreChange(add: ['Ska', 'Ambient']),
    );
    expect(
      [for (final genre in edit.saved) genre.name],
      ['Rock', 'Dub', 'Ambient', 'Ska'],
    );
  });
}
