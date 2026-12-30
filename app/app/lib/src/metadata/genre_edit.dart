import 'package:flutter/foundation.dart' show mergeSort;
import 'package:waxdeck_api/waxdeck_api.dart';

import '../l10n/l10n.dart' show foldForSearch;

/// Tells genre names apart as the server does: "Hip-Hop" is "Hip Hop", and
/// so is its alias "Rap" where [tree], the server's vocabulary, is at hand.
/// Empty for somebody who may not read it.
class GenreNames {
  GenreNames([this.tree = const []]) {
    for (final node in tree) {
      final spellings = [node.name, ...node.aliases].map(_fold).toList();
      _spellings[_fold(node.name)] = spellings;
      for (final spelling in spellings) {
        _canonical[spelling] = node.name;
      }
    }
  }

  final List<GenreNode> tree;
  final _canonical = <String, String>{};
  final _spellings = <String, List<String>>{};
  final _keys = <String, String>{};

  static final _marks = RegExp(r'\p{M}', unicode: true);
  static final _between = RegExp(r'[^\p{L}\p{N}]+', unicode: true);

  static String _fold(String name) =>
      foldForSearch(name)
          .replaceAll(_marks, '')
          .replaceAll(_between, ' ')
          .trim();

  /// The name [raw] is written under.
  String nameOf(String raw) => _canonical[_fold(raw)] ?? raw.trim();

  /// What two names of one genre share. Empty for a name of no letter or
  /// digit, which the catalog drops.
  String key(String raw) => _keys[raw] ??= _fold(nameOf(raw));

  /// Whether [query] is part of a name [genre] goes by.
  bool matches(String genre, String query) {
    final part = _fold(query);
    return (_spellings[_fold(genre)] ?? [_fold(genre)]).any(
      (spelling) => spelling.contains(part),
    );
  }
}

/// A genre and how many of the tracks hold it.
typedef GenreCount = ({String name, int tracks});

/// Genres added to and taken off tracks by name: what the tracks hold, and
/// the change [staged] on them.
class GenreEdit {
  const GenreEdit({
    required this.names,
    required this.held,
    required this.total,
    this.staged = const GenreChange(),
  });

  /// Over the genres of each of [tracks].
  factory GenreEdit.ofTracks(
    List<List<String>> tracks, {
    required GenreNames names,
    GenreChange staged = const GenreChange(),
  }) {
    final counts = <String, GenreCount>{};
    for (final track in tracks) {
      final byKey = {for (final name in track) names.key(name): name}
        ..remove('');
      for (final MapEntry(:key, value: name) in byKey.entries) {
        final (name: first, :tracks) =
            counts[key] ?? (name: names.nameOf(name), tracks: 0);
        counts[key] = (name: first, tracks: tracks + 1);
      }
    }
    return GenreEdit(
      names: names,
      held: _mostFirst(counts.values),
      total: tracks.length,
      staged: staged,
    );
  }

  final GenreNames names;
  final List<GenreCount> held;
  final int total;
  final GenreChange staged;

  /// Those most tracks hold first, a tie left as it was, as the server has
  /// them.
  static List<GenreCount> _mostFirst(Iterable<GenreCount> genres) {
    final sorted = genres.toList();
    mergeSort(sorted, compare: (a, b) => b.tracks.compareTo(a.tracks));
    return sorted;
  }

  int _tracksWith(String name) {
    final key = names.key(name);
    return held
            .where((genre) => names.key(genre.name) == key)
            .firstOrNull
            ?.tracks ??
        0;
  }

  bool _has(List<String> genres, String name) {
    final key = names.key(name);
    return genres.any((genre) => names.key(genre) == key);
  }

  List<String> _without(List<String> genres, String name) {
    final key = names.key(name);
    return [
      for (final genre in genres)
        if (names.key(genre) != key) genre,
    ];
  }

  /// What of [staged] changes a track, as the tracks are by now.
  GenreChange get change => GenreChange(
    add: [
      for (final name in staged.add)
        if (_tracksWith(name) < total) name,
    ],
    remove: [
      for (final name in staged.remove)
        if (_tracksWith(name) > 0) name,
    ],
  );

  bool get isEmpty => lines.isEmpty;

  /// The genres the tracks have once this is saved, each with how many
  /// where that is only some of them.
  List<({String name, int? onSome})> get chips {
    final GenreChange(:add, :remove) = change;
    return [
      for (final (:name, :tracks) in held)
        if (!_has(remove, name))
          (
            name: name,
            onSome: tracks < total && !_has(add, name) ? tracks : null,
          ),
      for (final name in add)
        if (_tracksWith(name) == 0) (name: name, onSome: null),
    ];
  }

  /// Whether [change] is one to a track that holds [genres].
  bool alters(List<String> genres) {
    final GenreChange(:add, :remove) = change;
    return add.any((name) => !_has(genres, name)) ||
        remove.any((name) => _has(genres, name));
  }

  /// Each change and how many tracks it reaches.
  List<({String name, bool adds, int tracks})> get lines {
    final GenreChange(:add, :remove) = change;
    return [
      for (final name in add)
        (name: name, adds: true, tracks: total - _tracksWith(name)),
      for (final name in remove)
        (name: name, adds: false, tracks: _tracksWith(name)),
    ];
  }

  /// [lines] as what a form holds unsaved.
  Map<String, String> get unsaved => {
    for (final line in lines)
      'genre.${names.key(line.name)}': line.adds ? 'add' : 'remove',
  };

  /// [staged] with [name] off every track.
  GenreChange removing(String name) => GenreChange(
    add: _without(staged.add, name),
    remove: [..._without(staged.remove, name), if (_tracksWith(name) > 0) name],
  );

  /// [staged] with [name] left as it is.
  GenreChange undoing(String name) => GenreChange(
    add: _without(staged.add, name),
    remove: _without(staged.remove, name),
  );

  /// The genres every track has once this is saved: those the picker opens
  /// ticked.
  List<String> get onAll => [
    for (final chip in chips)
      if (chip.onSome == null) chip.name,
  ];

  /// [staged] once the picker that opened on [onAll] answered [ticked].
  GenreChange picked(List<String> ticked) {
    final before = onAll;
    return GenreChange(
      add: [
        for (final name in staged.add)
          if (_has(ticked, name)) name,
        for (final name in ticked)
          if (!_has(before, name) && _tracksWith(name) < total) name,
      ],
      remove: [
        for (final name in staged.remove)
          if (!_has(ticked, name)) name,
        for (final name in before)
          if (!_has(ticked, name) && _tracksWith(name) == total) name,
      ],
    );
  }

  /// What the tracks hold once [change] is saved on all of them.
  List<GenreCount> get saved => _mostFirst([
    for (final chip in chips) (name: chip.name, tracks: chip.onSome ?? total),
  ]);

  /// The genres of a track that holds [genres] once [change] is saved on it.
  List<String> savedOn(List<String> genres) {
    final GenreChange(:add, :remove) = change;
    return [
      for (final name in genres)
        if (!_has(remove, name)) name,
      for (final name in add)
        if (!_has(genres, name)) name,
    ];
  }
}
