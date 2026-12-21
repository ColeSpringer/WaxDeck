// Whether the app holds its semantics tree, and how a screen reader
// turns it on.
//
// The web app builds no semantics tree for a visitor: a screen reader
// turns it on through the engine's placeholder. The suite finds every
// control through that tree, so it marks its pages before the app boots
// and the app holds the tree from the first frame. The Dart reader is
// app/app/lib/src/shell/automation_flag/, which types the same name.

import { BrowserContext, Page } from '@playwright/test';
import { T } from '../driver/budgets';

/// What a page sets for the app to hold its tree.
export const AUTOMATION_GLOBAL = 'waxdeckAutomation';

/// Marks every document [context] loads, before any page script runs.
export async function holdSemantics(context: BrowserContext): Promise<void> {
  await context.addInitScript((name) => {
    (window as unknown as Record<string, unknown>)[name] = true;
  }, AUTOMATION_GLOBAL);
}

const readers = new WeakSet<BrowserContext>();

/// Leaves [context] unmarked as a screen-reader user's: the driver turns
/// the tree on in each document it loads there, as the reader would.
export function asReader(context: BrowserContext): void {
  readers.add(context);
}

/// Whether [page] belongs to a context [asReader] took.
export const isReader = (page: Page): boolean => readers.has(page.context());

/// Turns the tree on as a screen reader does: it activates the engine's
/// placeholder button by firing click at it. A pointer click misses, the
/// placeholder sits off screen. Waits for the placeholder (it comes with
/// the engine, during boot) and then for the first semantics node.
export async function turnOnSemantics(page: Page): Promise<void> {
  const placeholder = page.locator('flt-semantics-placeholder');
  await placeholder.waitFor({ state: 'attached', timeout: T.nav });
  await placeholder.dispatchEvent('click');
  await page
    .locator('flt-semantics-host flt-semantics')
    .first()
    .waitFor({ state: 'attached', timeout: T.nav });
}
