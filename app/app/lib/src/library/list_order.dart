import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../auth/auth_controller.dart';
import '../l10n/l10n.dart';
import '../settings/prefs_controller.dart';
import '../settings/save_setting.dart';
import '../shell/semantics_ids.dart';

/// An order a list can be put in, by the name the account keeps it under.
enum ListOrder {
  label,
  count,
  added,
  released,
  author,
  published,
  followed,
  updated,
}

/// A list that offers a choice of order, by the name the account keeps the
/// choice under, with its orders: the first is the one it opens in. The
/// contract's `x-list-orders`, which a test holds this to. A list with one
/// sensible order is not here and draws no control.
enum OrderedList {
  artists([ListOrder.label, ListOrder.count]),
  albums([ListOrder.label, ListOrder.added, ListOrder.released]),
  tracks([ListOrder.label, ListOrder.added]),
  authors([ListOrder.label, ListOrder.count]),
  narrators([ListOrder.label, ListOrder.count]),
  books([ListOrder.added, ListOrder.label, ListOrder.author]),
  podcasts([ListOrder.published, ListOrder.label, ListOrder.followed]),
  playlists([ListOrder.label, ListOrder.updated]);

  const OrderedList(this.orders);

  final List<ListOrder> orders;

  /// The order called [name], null for one this list does not offer.
  ListOrder? orderNamed(String? name) =>
      orders.where((order) => order.name == name).firstOrNull;

  /// What an order is called on this list.
  String wordFor(AppLocalizations l10n, ListOrder order) => switch ((
    this,
    order,
  )) {
    (authors || narrators, ListOrder.count) => l10n.libraryListOrderMostBooks,
    _ => l10n.libraryListOrderWord(order.name),
  };

  /// What a choice made here is saved as, which is also what a problem with
  /// it is about.
  String get setting => 'list-order-$name';
}

/// The order a list is in: the account's choice, else the one it opens in.
final listOrderProvider = Provider.family<ListOrder, OrderedList>((ref, list) {
  final stored = ref.watch(
    prefsControllerProvider.select(
      (prefs) => prefs.value?.listOrders?[list.name],
    ),
  );
  return list.orderNamed(stored) ?? list.orders.first;
});

/// Whether the account's choices of order are in hand, or cannot be had. A
/// list waits for it, or it is read and drawn in an order it then leaves.
/// Not while they are only read again, which blanks no list.
final listOrdersKnownProvider = Provider<bool>((ref) {
  final account = ref.watch(signedInAccountProvider);
  final prefs = ref.watch(prefsControllerProvider);
  return !prefs.isLoading ||
      prefs.hasError ||
      ref.read(prefsControllerProvider.notifier).holdsOwn(account);
});

/// The control that names the order a list is in and changes it, for the
/// account. It goes at the end of the list's header row ([ListHeaderRow]).
class ListOrderChoice extends ConsumerWidget {
  const ListOrderChoice(this.list, {this.named, this.onChosen, super.key});

  final OrderedList list;

  /// The order the page's location names, which it is in whatever the
  /// account keeps. Null where it names none.
  final ListOrder? named;

  /// Run as a choice made here is sent to be kept, for a page whose
  /// location has to stop naming another.
  final VoidCallback? onChosen;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    // It names no order before the one kept is known.
    if (named == null && !ref.watch(listOrdersKnownProvider)) {
      return const SizedBox.shrink();
    }
    final l10n = context.l10n;
    return SortChoice<ListOrder>(
      list: list.name,
      value: named ?? ref.watch(listOrderProvider(list)),
      options: list.orders,
      nameOf: (order) => order.name,
      wordFor: (order) => list.wordFor(l10n, order),
      onChanged: (order) {
        saveSetting(
          context,
          ref.read(prefsControllerProvider.notifier).setListOrder(list, order),
          setting: list.setting,
        );
        onChosen?.call();
      },
    );
  }
}

/// A [WaxChoice] for an order, tall enough for a finger. [ListOrderChoice]
/// for a list the account keeps the order of.
class SortChoice<T> extends StatelessWidget {
  const SortChoice({
    required this.list,
    required this.value,
    required this.options,
    required this.nameOf,
    required this.wordFor,
    required this.onChanged,
    super.key,
  });

  /// What the control's identifier calls the list.
  final String list;
  final T value;
  final List<T> options;
  final String Function(T value) nameOf;
  final String Function(T value) wordFor;
  final ValueChanged<T>? onChanged;

  @override
  Widget build(BuildContext context) => ConstrainedBox(
    constraints: const BoxConstraints(minHeight: WaxSpace.touchTarget),
    child: WaxChoice<T>(
      value: value,
      options: options,
      labelFor: wordFor,
      label: context.l10n.libraryListOrderLabel,
      semanticsId: SemanticsIds.listSort(list),
      optionSemanticsIdFor: (value) =>
          SemanticsIds.listSortOption(nameOf(value)),
      onChanged: onChanged,
    ),
  );
}

/// The row above a list: how many it holds or what it is called, then its
/// order at the end where it offers a choice.
class ListHeaderRow extends StatelessWidget {
  const ListHeaderRow({
    this.leading,
    this.sort,
    this.padding = EdgeInsets.zero,
    super.key,
  });

  final Widget? leading;

  /// A [ListOrderChoice], or null for a list with one order. The row keeps
  /// its height without one.
  final Widget? sort;

  final EdgeInsetsGeometry padding;

  @override
  Widget build(BuildContext context) {
    final sort = this.sort;
    final leading = this.leading ?? const SizedBox.shrink();
    return Padding(
      padding: padding,
      child: ConstrainedBox(
        constraints: const BoxConstraints(minHeight: WaxSpace.touchTarget),
        child: sort == null
            ? Align(
                alignment: AlignmentDirectional.centerStart,
                heightFactor: 1,
                child: leading,
              )
            : LayoutBuilder(
                builder: (context, constraints) => Row(
                  children: <Widget>[
                    // As wide as its words, and half the row at most, so
                    // large text leaves the control its place.
                    ConstrainedBox(
                      constraints: BoxConstraints(
                        maxWidth: constraints.maxWidth / 2,
                      ),
                      child: IntrinsicWidth(child: leading),
                    ),
                    const SizedBox(width: WaxSpace.s12),
                    Expanded(
                      child: Align(
                        alignment: AlignmentDirectional.centerEnd,
                        heightFactor: 1,
                        child: sort,
                      ),
                    ),
                  ],
                ),
              ),
      ),
    );
  }
}
