// WebKit can lose a navigation. The app's Cross-Origin-Opener-Policy has
// it change web processes as the answer arrives, and about one time in
// three hundred the page never commits: the answer is whole on the wire,
// no error is said, and the old document stays (docs/deferred-work.md).

import { errors, Page, Response } from '@playwright/test';

/// Has [page] ask once more for a document WebKit has not committed
/// [within] ms. One that committed is never asked for again, however
/// slowly it loads, and a second loss fails like any other.
export function askAgainWhenLost(page: Page, within: number): void {
  const goto = page.goto.bind(page);
  page.goto = async (url, options = {}): Promise<Response | null> => {
    const { waitUntil = 'load', timeout } = options;
    const commit = { ...options, waitUntil: 'commit' as const };
    let served: Response | null;
    try {
      served = await goto(url, { ...commit, timeout: within });
    } catch (error) {
      if (!(error instanceof errors.TimeoutError)) throw error;
      console.log(`[webkit] ${url} never committed in ${within} ms, asking again`);
      served = await goto(url, commit);
    }
    if (waitUntil !== 'commit') await page.waitForLoadState(waitUntil, { timeout });
    return served;
  };
}
