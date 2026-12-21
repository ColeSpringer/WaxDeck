import { BrowserContext, Page } from '@playwright/test';
import { T } from '../driver/budgets';

// What the web-speed spec reads off a page without the semantics tree:
// element counts, arrival by network quiet, the app's own frame work, and
// navigation timed from a coordinate click. A visitor's page has no tree
// to find controls or screens by, so none of this goes through the driver.

export interface DomCounts {
  /// `flt-semantics` nodes.
  semantics: number;
  /// Children of `flt-semantics-host`, the top of the tree.
  semanticsHostChildren: number;
  platformViews: number;
  inputs: number;
}

/// Counts through every shadow root.
export const readCounts = (page: Page): Promise<DomCounts> =>
  page.evaluate(() => {
    const all: Element[] = [];
    const walk = (root: Document | ShadowRoot) => {
      for (const el of Array.from(root.querySelectorAll('*'))) {
        all.push(el);
        if (el.shadowRoot) walk(el.shadowRoot);
      }
    };
    walk(document);
    const tag = (name: string) => all.filter((e) => e.localName === name).length;
    const host = all.find((e) => e.localName === 'flt-semantics-host');
    return {
      semantics: tag('flt-semantics'),
      semanticsHostChildren: host?.childElementCount ?? 0,
      platformViews: tag('flt-platform-view'),
      inputs: tag('input'),
    };
  });

/// The centre of the node a `sem()` selector names, read from a context
/// that holds the tree. Null when there is none.
export const centreOf = (page: Page, selector: string): Promise<[number, number] | null> =>
  page.evaluate((selector) => {
    const find = (root: Document | ShadowRoot): Element | null => {
      const hit = root.querySelector(selector);
      if (hit) return hit;
      for (const el of Array.from(root.querySelectorAll('*'))) {
        const inner = el.shadowRoot ? find(el.shadowRoot) : null;
        if (inner) return inner;
      }
      return null;
    };
    const node = find(document);
    if (!node) return null;
    const b = node.getBoundingClientRect();
    return [Math.round(b.x + b.width / 2), Math.round(b.y + b.height / 2)];
  }, selector);

/// Wraps requestAnimationFrame so each frame callback the app registers is
/// recorded as a start and a duration. Installed before the app boots.
const FRAME_HOOK = () => {
  const w = window as unknown as {
    __rafOrig?: typeof requestAnimationFrame;
    __appFrames: number[];
  };
  if (w.__rafOrig) return;
  const orig = window.requestAnimationFrame.bind(window);
  w.__rafOrig = orig;
  w.__appFrames = [];
  window.requestAnimationFrame = (cb) =>
    orig((ts) => {
      const t0 = performance.now();
      try {
        cb(ts);
      } finally {
        const a = w.__appFrames;
        a.push(t0, performance.now() - t0);
        if (a.length > 200000) a.splice(0, 100000);
      }
    });
};

export async function recordAppFrames(context: BrowserContext): Promise<void> {
  await context.addInitScript(FRAME_HOOK);
}

/// Resolves once an app API answer has come back and no request has
/// started or ended for [quietMs]; sockets and event sources, and any
/// request open longer than ten seconds, are not waited on.
export function watchNetwork(page: Page) {
  const inflight = new Map<unknown, number>();
  const seen = { last: Date.now(), apiDone: 0 };
  const stream = (resourceType: string) => ['websocket', 'eventsource'].includes(resourceType);
  const started = (req: { resourceType(): string }) => {
    if (stream(req.resourceType())) return;
    inflight.set(req, Date.now());
    seen.last = Date.now();
  };
  page.on('request', started);
  const done = (req: { url(): string }) => {
    if (!inflight.delete(req)) return;
    seen.last = Date.now();
    const url = req.url();
    if (url.includes('/api/v1/') && !url.includes('/api/v1/auth/')) seen.apiDone++;
  };
  page.on('requestfinished', done);
  page.on('requestfailed', done);
  return {
    off() {
      page.off('request', started);
      page.off('requestfinished', done);
      page.off('requestfailed', done);
    },
    async quiet(quietMs = 1000): Promise<void> {
      const t0 = Date.now();
      for (;;) {
        const now = Date.now();
        const open = [...inflight.values()].filter((t) => now - t < 10_000).length;
        if (seen.apiDone > 0 && open === 0 && now - seen.last >= quietMs) return;
        if (now - t0 > T.fetch) {
          throw new Error(`the network never went quiet (open ${open}, api answers ${seen.apiDone})`);
        }
        await new Promise((r) => setTimeout(r, 100));
      }
    },
  };
}

/// How long the app takes, after load and its first answers, before a
/// page can be measured: boot skeleton gone, network quiet, then a fixed
/// settle. Never the semantics tree, so a marked and an unmarked page
/// arrive alike.
export async function arrive(page: Page, url: string, settleMs = 3000): Promise<void> {
  const net = watchNetwork(page);
  try {
    await page.goto(url, { waitUntil: 'load', timeout: T.nav });
    await page.locator('#wax-boot').waitFor({ state: 'detached', timeout: T.nav });
    await net.quiet();
  } finally {
    net.off();
  }
  await page.waitForTimeout(settleMs);
}

export interface NavTiming {
  /// Click to the end of the last app frame of the burst it caused.
  ms: number;
  /// App frames in the burst.
  frames: number;
  landed: string;
}

const IDLE_MS = 300;

/// Clicks at [point] and times the app's frame burst: the pointer moves
/// there and the app sits idle first (so hover frames are not counted),
/// then the time runs from the click to the end of the last app frame
/// before [IDLE_MS] of none. Needs [recordAppFrames].
export async function timeNavigation(
  page: Page,
  point: [number, number],
  capMs: number,
): Promise<NavTiming> {
  await page.mouse.move(point[0], point[1]);
  await page.evaluate(
    (idle) =>
      new Promise<void>((resolve) => {
        const frames = (window as unknown as { __appFrames: number[] }).__appFrames;
        const begun = performance.now();
        const check = () => {
          const end = frames.length ? frames[frames.length - 2] + frames[frames.length - 1] : 0;
          const now = performance.now();
          if (now - end >= idle || now - begun > 5000) resolve();
          else setTimeout(check, 20);
        };
        setTimeout(check, 50);
      }),
    IDLE_MS,
  );
  const mark = await page.evaluate(() => {
    const w = window as unknown as { __appFrames: number[]; __navMark: number };
    w.__navMark = w.__appFrames.length;
    return performance.now();
  });
  await page.mouse.click(point[0], point[1]);
  const burst = await page.evaluate(
    ({ mark, idle, cap }) =>
      new Promise<{ ms: number | null; frames: number }>((resolve) => {
        const w = window as unknown as { __appFrames: number[]; __navMark: number };
        const check = () => {
          const a = w.__appFrames;
          const now = performance.now();
          let lastEnd: number | null = null;
          let frames = 0;
          for (let i = w.__navMark; i + 1 < a.length; i += 2) {
            if (a[i] < mark) continue;
            frames++;
            lastEnd = a[i] + a[i + 1];
          }
          if ((lastEnd !== null && now - lastEnd >= idle) || now - mark > cap) {
            resolve({ ms: lastEnd === null ? null : lastEnd - mark, frames });
            return;
          }
          setTimeout(check, 20);
        };
        setTimeout(check, 20);
      }),
    { mark, idle: IDLE_MS, cap: capMs },
  );
  if (burst.ms === null) throw new Error('the click drew no app frame');
  return { ms: burst.ms, frames: burst.frames, landed: new URL(page.url()).pathname };
}
