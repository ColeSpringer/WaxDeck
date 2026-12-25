import 'dart:ui' show CheckedState;

import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/admin/account_shape.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'wax_finders.dart';

final _advisory = find.bySemanticsIdentifier(
  SemanticsIds.tagRule('tag-deny', 0),
);

Finder _id(String id) => find.bySemanticsIdentifier(id);

Future<GlobalKey<AccountShapeFieldsState>> _mount(
  WidgetTester tester,
  AccountShape shape, {
  bool editing = false,
  FakeRepository? repo,
  Size size = const Size(800, 3000),
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final key = GlobalKey<AccountShapeFieldsState>();
  await pumpApp(
    tester,
    Scaffold(
      body: SingleChildScrollView(
        child: Padding(
          padding: const EdgeInsets.all(16),
          child: AccountShapeFields(key: key, shape: shape, editing: editing),
        ),
      ),
    ),
    container: appContainer(repo: repo ?? _withLibraries()),
    routed: false,
  );
  return key;
}

FakeRepository _withLibraries() => FakeRepository()
  ..libraries.addAll(const [
    LibraryInfo(pid: 'lb-1', name: 'Music', media: 'music'),
    LibraryInfo(pid: 'lb-2', name: 'Books', media: 'audiobook'),
  ]);

bool _checked(WidgetTester tester, String preset) =>
    tester
        .getSemantics(_id(SemanticsIds.accountPreset(preset)))
        .getSemanticsData()
        .flagsCollection
        .isChecked ==
    CheckedState.isTrue;

void main() {
  group('the model', () {
    test('a new one is a member, and asks for nothing', () {
      final shape = AccountShape();
      expect(shape.preset, AccountPreset.member);
      expect(shape.rolesAsked, isNull);
      expect(shape.accessAsked, isNull);
      expect(shape.permissionsAsked, isNull);
      expect(shape.uploadsAsked, isNull);
      expect(shape.quotaAsked, isNull);
    });

    test('a child asks for its restrictions', () {
      final shape = AccountShape()..apply(AccountPreset.child);
      expect(shape.preset, AccountPreset.child);
      expect(shape.rolesAsked, isNull);
      final asked = shape.permissionsAsked!;
      expect(asked.download, isFalse);
      expect(asked.delete, isFalse);
      expect(asked.explicitContent, isFalse);
      expect(asked.sharedOutputs, isFalse);
      expect(asked.managePodcasts, isFalse);
      expect(asked.tagDeny.map((r) => '${r.key}=${r.value}'), [
        'ITUNESADVISORY=1',
      ]);
      // Twice adds the rule once.
      shape.apply(AccountPreset.child);
      expect(shape.tagDeny, hasLength(1));
      // And back to a member takes it off again.
      shape.apply(AccountPreset.member);
      expect(shape.permissionsAsked, isNull);
    });

    test('an administrator asks for the role alone', () {
      final shape = AccountShape()
        ..uploads = true
        ..everyLibrary = false
        ..delete = true
        ..apply(AccountPreset.administrator);
      expect(shape.rolesAsked, ['admin']);
      expect(shape.accessAsked, isNull);
      expect(shape.permissionsAsked, isNull);
      expect(shape.uploadsAsked, isNull);
    });

    test('a changed right reads as none of the three, a chosen library '
        'as the same', () {
      final shape = AccountShape()..delete = true;
      expect(shape.preset, isNull);
      shape
        ..delete = false
        ..maxServeKbps = 2500;
      expect(shape.preset, isNull);
      // Its switch is in sight right under them, as the libraries are.
      shape
        ..maxServeKbps = 0
        ..uploads = true;
      expect(shape.preset, AccountPreset.member);
      // Chosen already, so choosing it again takes nothing away.
      shape
        ..quotaBytes = 1 << 20
        ..apply(AccountPreset.member);
      expect(shape.uploads, isTrue);
      expect(shape.quotaBytes, 1 << 20);
      // A child's account adds nothing.
      shape.apply(AccountPreset.child);
      expect(shape.uploads, isFalse);
      shape.uploads = true;
      expect(shape.preset, isNull);
      shape
        ..apply(AccountPreset.member)
        ..everyLibrary = false
        ..libraries.add('lb-1');
      expect(shape.preset, AccountPreset.member);
      expect(shape.accessAsked!.mode, 'granted');
      expect(shape.accessAsked!.libraryPids, ['lb-1']);
    });
  });

  testWidgets('the three choices, then the libraries, uploads and the rest '
      'closed', (tester) async {
    await _mount(tester, AccountShape());
    expect(_checked(tester, 'member'), isTrue);
    expect(_checked(tester, 'child'), isFalse);
    expect(_checked(tester, 'administrator'), isFalse);
    expect(_id(SemanticsIds.userAccessAll), findsOneWidget);
    expect(_id(SemanticsIds.userLibrary('lb-1')), findsNothing);
    expect(_id(SemanticsIds.userUploadEnabled), findsOneWidget);
    expect(_id(SemanticsIds.userQuota), findsNothing);
    expect(_id(SemanticsIds.permDownload), findsNothing);

    await tester.tap(_id(SemanticsIds.accountMore));
    await tester.pumpAndSettle();
    expect(_id(SemanticsIds.permDownload), findsOneWidget);
    expect(_id(SemanticsIds.permMaxServe), findsOneWidget);
    // The flag is the feeds'; music carries none, so off hides no music.
    expect(
      infoTipHolding('Podcasts only. Music needs a content deny rule.'),
      findsOneWidget,
    );
  });

  testWidgets('a library each once not every one', (tester) async {
    final shape = AccountShape();
    await _mount(tester, shape);
    await tester.tap(_id(SemanticsIds.userAccessAll));
    await tester.pumpAndSettle();
    await tester.tap(_id(SemanticsIds.userLibrary('lb-2')));
    await tester.pumpAndSettle();
    expect(shape.everyLibrary, isFalse);
    expect(shape.libraries, {'lb-2'});
    expect(_checked(tester, 'member'), isTrue);
  });

  testWidgets('somebody new is given a library, or none is sent', (
    tester,
  ) async {
    final shape = AccountShape();
    final key = await _mount(tester, shape);
    await tester.tap(_id(SemanticsIds.userAccessAll));
    await tester.pumpAndSettle();
    expect(key.currentState!.check(), isFalse);
    await tester.pumpAndSettle();
    expect(find.text('Choose at least one library'), findsOneWidget);
    await tester.tap(_id(SemanticsIds.userLibrary('lb-1')));
    await tester.pumpAndSettle();
    expect(find.text('Choose at least one library'), findsNothing);
    expect(key.currentState!.check(), isTrue);
    // An administrator has every one whatever was chosen before.
    await tester.tap(_id(SemanticsIds.userLibrary('lb-1')));
    await tester.tap(_id(SemanticsIds.accountPreset('administrator')));
    await tester.pumpAndSettle();
    expect(key.currentState!.check(), isTrue);
  });

  testWidgets('an account that has no library is saved as it is', (
    tester,
  ) async {
    final shape = AccountShape()..everyLibrary = false;
    final key = await _mount(tester, shape, editing: true);
    expect(key.currentState!.check(), isTrue);
  });

  testWidgets('libraries that do not load say so', (tester) async {
    final shape = AccountShape();
    await _mount(tester, shape, repo: _NoLibraries());
    await tester.tap(_id(SemanticsIds.userAccessAll));
    await tester.pumpAndSettle();
    expect(find.byType(ErrorState), findsOneWidget);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('a child, then a right given back, reads as neither', (
    tester,
  ) async {
    final shape = AccountShape();
    await _mount(tester, shape, editing: true);
    await tester.tap(_id(SemanticsIds.accountPreset('child')));
    await tester.pumpAndSettle();
    expect(_checked(tester, 'child'), isTrue);
    expect(_advisory, findsOneWidget);
    await tester.tap(_id(SemanticsIds.permDownload));
    await tester.pumpAndSettle();
    expect(shape.download, isTrue);
    expect(_checked(tester, 'child'), isFalse);
    expect(_checked(tester, 'member'), isFalse);
  });

  testWidgets('an administrator is shown nothing else', (tester) async {
    await _mount(tester, AccountShape(), editing: true);
    await tester.tap(_id(SemanticsIds.accountPreset('administrator')));
    await tester.pumpAndSettle();
    expect(_id(SemanticsIds.userAccessAll), findsNothing);
    expect(_id(SemanticsIds.userUploadEnabled), findsNothing);
    expect(_id(SemanticsIds.accountMore), findsNothing);
    expect(_id(SemanticsIds.permDownload), findsNothing);
  });

  testWidgets('a limit on uploads reads in MB, and is nobody\'s without '
      'the right', (tester) async {
    final shape = AccountShape();
    final key = await _mount(tester, shape);
    await tester.tap(_id(SemanticsIds.userUploadEnabled));
    await tester.pumpAndSettle();
    await tester.enterText(_id(SemanticsIds.userQuota), '0,5');
    expect(key.currentState!.check(), isTrue);
    expect(shape.uploadsAsked, isTrue);
    expect(shape.quotaAsked, 512 * 1024);

    await tester.enterText(_id(SemanticsIds.userQuota), 'lots');
    expect(key.currentState!.check(), isFalse);
    await tester.pumpAndSettle();
    expect(find.text('Enter a number, such as 2.5'), findsOneWidget);
    expect(shape.quotaBytes, 512 * 1024, reason: 'what was read last stands');

    await tester.tap(_id(SemanticsIds.userUploadEnabled));
    await tester.pumpAndSettle();
    expect(key.currentState!.check(), isTrue);
    expect(shape.quotaAsked, isNull);
  });

  testWidgets('limits nobody touched are kept as they were stored', (
    tester,
  ) async {
    // Neither shows whole: 1.177 MB and 1.536 Mbit/s.
    final shape = AccountShape()
      ..uploads = true
      ..quotaBytes = 1234567
      ..maxServeKbps = 1536
      ..maxTranscodeKbps = 320;
    final key = await _mount(tester, shape, editing: true);
    // Nor by typing in the field between them.
    await tester.enterText(_id(SemanticsIds.permMaxKbps), '192');
    expect(key.currentState!.check(), isTrue);
    expect(shape.quotaBytes, 1234567);
    expect(shape.maxServeKbps, 1536);
    expect(shape.maxTranscodeKbps, 192);
  });

  testWidgets('text that is no number behind More opens it and is brought '
      'into view', (tester) async {
    final shape = AccountShape();
    final key = await _mount(tester, shape, size: const Size(400, 500));
    final more = _id(SemanticsIds.accountMore);
    await tester.ensureVisible(more);
    await tester.pumpAndSettle();
    await tester.tap(more);
    await tester.pumpAndSettle();
    await tester.enterText(_id(SemanticsIds.permMaxServe), 'fast');
    FocusManager.instance.primaryFocus?.unfocus();
    await tester.pumpAndSettle();
    await tester.ensureVisible(more);
    await tester.pumpAndSettle();
    await tester.tap(more);
    await tester.pumpAndSettle();
    expect(_id(SemanticsIds.permMaxServe), findsNothing);

    expect(key.currentState!.check(), isFalse);
    await tester.pumpAndSettle();
    final error = tester.getRect(find.text('Enter a number, such as 2.5'));
    expect(error.top, greaterThanOrEqualTo(0));
    expect(error.bottom, lessThanOrEqualTo(500));
  });
}

class _NoLibraries extends FakeRepository {
  @override
  Future<List<LibraryInfo>> listLibraries({bool counts = false}) async =>
      throw const WaxDeckApiException(
        code: 'forbidden',
        message: 'no',
        statusCode: 403,
      );
}
