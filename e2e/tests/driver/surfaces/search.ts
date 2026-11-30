// Search: one field throughout, wherever the layout puts it.

import { Locator, expect } from '@playwright/test';
import { SemanticsIds, sem } from '../../semantics-ids';
import { Surface } from '../context';
import { T } from '../budgets';
import { clickThrough, submitThrough, typeOnce } from '../gestures';

export class Search extends Surface {
  /// The field itself. At sidebar width it lives in the chrome header
  /// and the search screen draws none of its own while it is showing,
  /// which is what makes clicking it keep the caret.
  field(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.searchField));
  }

  filter(name: string): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.searchFilter(name)));
  }

  hit(group: string, nth: number): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.searchHit(group, nth)));
  }

  /// Open the search screen from wherever the app is.
  ///
  /// Enter, not a click: focusing the field leaves the visitor where they
  /// were, which is the whole of that fix. An empty submit is the way in
  /// with nothing typed, which is how the Radio chip is reached.
  async open(): Promise<void> {
    await submitThrough(this.ctx.page, this.field(), this.filter('all'));
  }

  /// Type a query and wait for the group that should answer it.
  async run(query: string, expecting: string): Promise<void> {
    await this.refine(query);
    await this.hit(expecting, 0).waitFor({ timeout: T.nav });
  }

  /// Type a query and wait for the screen to put it in the address bar,
  /// which it does in place of the location it had once the query settles.
  async refine(query: string): Promise<void> {
    const page = this.ctx.page;
    const field = this.field();
    await field.waitFor({ timeout: T.nav });
    // WebKit can retain typed text in the DOM even when Flutter misses
    // the edit. The address bar follows Flutter's query.
    const expected = query.trim();
    await expect(async () => {
      await typeOnce(page, field, query);
      await page.waitForURL((url) => (url.searchParams.get('q') ?? '') === expected, {
        timeout: T.step,
        waitUntil: 'commit',
      });
    }).toPass({ timeout: T.action });
  }

  /// Narrow to one group. A chip that covers nothing says so rather than
  /// showing an empty page with the other groups' hits behind it - what
  /// it says is the spec's assertion.
  async narrowTo(name: string): Promise<void> {
    await this.filter(name).click();
  }

  /// What the screen shows for a filter that matches nothing. By its
  /// copy, because the empty state publishes no identifier - and the
  /// copy is the point: the difference between a screen that explains
  /// itself and a blank pane is invisible to a count of hits.
  emptyState(): Locator {
    return this.ctx.page.getByText(/Nothing for/);
  }

  /// Open a hit. Retried as a unit, because Flutter web swallows a click
  /// while its handlers are still attaching and a swallowed one here
  /// means playback never starts at all. Settles on the deck bar, so
  /// with something already playing the click is skipped.
  async play(group: string, nth: number): Promise<void> {
    await clickThrough(
      this.hit(group, nth),
      this.ctx.page.locator(sem(SemanticsIds.deckBar)),
    );
  }
}
