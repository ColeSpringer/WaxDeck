import { test, expect, CDPSession, Page } from './fixtures';
import { T, J } from './driver/budgets';
import { holdSemantics } from './support/automation';
import { measureScrollPacing, reportScrollPacing, ScrollPacing } from './support/scroll-pacing';
import {
  arrive,
  centreOf,
  DomCounts,
  readCounts,
  recordAppFrames,
  timeNavigation,
} from './support/web-speed';
import { SemanticsIds, sem } from './semantics-ids';

// What the web build costs a visitor, in two halves.
//
// Gated, because the numbers are counts and do not move between runs: a
// visitor's page holds no semantics tree at all, and the track editor
// holds at most so many platform views and (for a screen reader, which
// turns the tree on) so many semantics nodes. A page that grows past a
// ceiling is a regression in what the engine has to keep alive, and the
// ceilings only go down.
//
// Reported, not gated, because they are timings: scroll pacing on the
// tracks index and the track editor, and the time of a push, a pop and a
// sidebar switch, in Chromium at full speed and at four times slower
// (CDP CPU throttling, Chromium only) and in Firefox at full speed.
// They land as test annotations and in the log, on unmarked contexts
// (what a visitor gets: no tree is needed to wheel at a fixed point or to
// click at a coordinate). The coordinates are read once per test from a
// context that is marked, walking the same clicks. A timing here is
// measured beside whatever else the machine is running, which on CI is
// the rest of the wave, so none of it may be an assertion until a run has
// shown its spread (docs/deferred-work.md). Safari stays on the
// JavaScript build and is outside this work.
test.skip(({ browserName }) => browserName === 'webkit', 'Safari runs the JavaScript build');

// Recorded from the fixture stack's "Bravo Song" editor in Chromium, in a
// marked context (the tree a screen reader turns on), on arrival and again
// after the editor has been scrolled end to end (the two agreed). They may
// only go down: lowering one is the point of a change that does, and a higher
// number is a regression to fix, not a ceiling to raise.
const EDITOR_CEILINGS = { platformViews: 1, semanticsNodes: 158 };

// A fixture track nothing else in the suite edits or sets art on.
const TRACK = 'Bravo Song';

const EDITOR_SCROLL_AT = { x: 500, y: 400 };

/// A form scrolled down and back: [legs] wheel events of [pixels] each way,
/// [cycles] times. The editor's scroll view is a little over a screen
/// tall, so nine steps of 200 reach its end.
const downAndUp = (legs: number, pixels: number, cycles: number): number[] =>
  Array.from({ length: cycles }, () => [
    ...Array<number>(legs).fill(pixels),
    ...Array<number>(legs).fill(-pixels),
  ]).flat();

const note = (info: { annotations: { type: string; description?: string }[] }, text: string) => {
  info.annotations.push({ type: 'perf', description: text });
  console.log(`  ${text}`);
};

const pacingText = (label: string, p: ScrollPacing) =>
  `${label}: mean ${p.meanMs.toFixed(1)}ms (${(1000 / p.meanMs).toFixed(0)}fps), ` +
  `p95 ${p.p95Ms.toFixed(1)}ms, >50ms share ${(p.longFrameShare * 100).toFixed(1)}%`;

test.describe('a visitor\'s page', () => {
  test.use({ semantics: 'reader' });

  test('an unmarked track editor holds no semantics node', async ({
    account,
    app,
    rawPage: page,
  }, testInfo) => {
    const { pid } = await app.seed.item(TRACK);
    await arrive(page, `/metadata/${pid}`);
    expect(new URL(page.url()).pathname, 'the signed-in editor, not the login form').toBe(
      `/metadata/${pid}`,
    );
    // The empty lyrics preview's prose view mounts a little after the network
    // goes quiet on a slow machine, so wait for the editor to have drawn
    // before reading.
    await expect
      .poll(async () => (await readCounts(page)).platformViews, {
        timeout: T.nav,
        message: 'the editor drew its lyrics preview',
      })
      .toBeGreaterThan(0);
    const counts = await readCounts(page);
    note(testInfo, `unmarked editor: ${JSON.stringify(counts)}`);
    expect(counts.semantics, 'semantics nodes on a visitor\'s page').toBe(0);
    expect(counts.semanticsHostChildren, 'children of the semantics host').toBe(0);
    expect(account.admin).toBe(true);
  });
});

test('the track editor holds at most its recorded platform views and semantics nodes', async ({
  account,
  app,
  rawPage: page,
}, testInfo) => {
  expect(account.admin).toBe(true);
  const { pid } = await app.seed.item(TRACK);
  await arrive(page, `/metadata/${pid}`);
  await page.locator(sem(SemanticsIds.metadataEditor)).waitFor({ timeout: T.nav });
  const arrival = await readCounts(page);

  // Scrolled end to end: platform views mount as their section comes into
  // reach, so the count after is the one that matters.
  await measureScrollPacing(page, {
    deltas: downAndUp(9, 200, 1),
    stepPauseMs: 40,
    at: EDITOR_SCROLL_AT,
  });
  await page.waitForTimeout(500);
  const scrolled = await readCounts(page);
  note(testInfo, `marked editor on arrival: ${JSON.stringify(arrival)}`);
  note(testInfo, `marked editor after scrolling: ${JSON.stringify(scrolled)}`);

  for (const [when, counts] of [
    ['arrival', arrival],
    ['after scrolling', scrolled],
  ] as [string, DomCounts][]) {
    expect(counts.platformViews, `platform views on ${when}`).toBeLessThanOrEqual(
      EDITOR_CEILINGS.platformViews,
    );
    expect(counts.semantics, `semantics nodes on ${when}`).toBeLessThanOrEqual(
      EDITOR_CEILINGS.semanticsNodes,
    );
  }
});

const RATES = [1, 4];

// The measuring loops stop taking further rounds once this share of the
// test's timeout is spent, so a slow runner reports fewer samples instead
// of failing on the clock. One round is always taken.
const MEASURE_SHARE = 0.5;

// One test at a time: two timing tests at once would report the
// contention between them rather than the app.
test.describe.configure({ mode: 'default' });

for (const rate of RATES) {
  const cpu = `CPU x${rate}`;

  /// Opens a context that is a visitor's (unmarked, signed in, motion on:
  /// the blocking projects reduce it, which would collapse the
  /// transitions being timed) and slows the browser to [rate] once its
  /// page has arrived.
  const visitor = async (
    browser: import('@playwright/test').Browser,
    storageState: Awaited<
      ReturnType<import('@playwright/test').APIRequestContext['storageState']>
    >,
  ) => {
    const context = await browser.newContext({ storageState, reducedMotion: 'no-preference' });
    await recordAppFrames(context);
    return context;
  };
  const sessions = new WeakMap<Page, CDPSession>();

  /// Sets the page's CPU rate: [rate] for the measured part, back to 1 for
  /// a page load, since the boot is not what is measured and must not fail
  /// a slow runner on a load budget.
  const throttle = async (page: Page, browserName: string, to: number) => {
    if (rate === 1) return;
    expect(browserName, 'CPU throttling is Chromium only').toBe('chromium');
    // One session per page, kept: an emulation lasts as long as its session.
    const cdp = (sessions.get(page) ?? (await page.context().newCDPSession(page)));
    sessions.set(page, cdp);
    await cdp.send('Emulation.setCPUThrottlingRate', { rate: to });
    await page.waitForTimeout(1500);
  };

  test.describe(`web speed, ${cpu}`, () => {
    test.skip(({ browserName }) => rate !== 1 && browserName !== 'chromium', 'Chromium only');
    test.setTimeout(J.long);

    test(`scroll pacing, tracks index and track editor, ${cpu}`, async ({
      browser,
      browserName,
      account,
      app,
    }, testInfo) => {
      expect(account.admin).toBe(true);
      const { pid } = await app.seed.item(TRACK);
      console.log(`perf-ui scroll pacing, ${browserName}, ${cpu}`);
      const context = await visitor(browser, account.storageState);
      try {
        const page = await context.newPage();
        await arrive(page, '/music/tracks');
        await throttle(page, browserName, rate);
        const tracks = await measureScrollPacing(page);
        reportScrollPacing('tracks index', tracks);
        note(testInfo, pacingText(`${browserName} ${cpu} tracks index`, tracks));

        await throttle(page, browserName, 1);
        await arrive(page, `/metadata/${pid}`);
        await throttle(page, browserName, rate);
        const editor = await measureScrollPacing(page, {
          deltas: downAndUp(9, 200, 4),
          stepPauseMs: 40,
          at: EDITOR_SCROLL_AT,
        });
        note(testInfo, pacingText(`${browserName} ${cpu} track editor`, editor));
      } finally {
        await context.close();
      }
    });

    test(`push, pop and sidebar switch times, ${cpu}`, async ({
      browser,
      browserName,
      account,
    }, testInfo) => {
      expect(account.admin).toBe(true);
      console.log(`perf-ui navigation, ${browserName}, ${cpu}`);
      const began = Date.now();
      const outOfTime = () => Date.now() - began > testInfo.timeout * MEASURE_SHARE;

      // The click points, read from a marked context by walking one round
      // of each plan exactly as the measured run will.
      const plans = {
        pushpop: {
          rounds: 3,
          steps: [
            { label: 'push', id: SemanticsIds.indexBucket(0) },
            { label: 'pop', id: SemanticsIds.navBack },
          ],
        },
        sidebar: {
          rounds: 2,
          steps: [
            { label: 'home', id: SemanticsIds.navDestination('home') },
            { label: 'settings', id: SemanticsIds.navDestination('settings') },
            { label: 'music', id: SemanticsIds.navDestination('music') },
          ],
        },
      };
      const start = '/music/albums';
      const places = (path: string) => path.replace(/\b(al|ar|tr)-[0-9A-Z]{26}\b/g, '$1-*');
      const walked: Record<string, { at: [number, number]; landed: string }[]> = {};
      const walker = await browser.newContext({
        storageState: account.storageState,
        reducedMotion: 'no-preference',
      });
      try {
        await holdSemantics(walker);
        for (const [name, plan] of Object.entries(plans)) {
          const page = await walker.newPage();
          await arrive(page, start);
          walked[name] = [];
          for (const step of plan.steps) {
            await page.locator(sem(step.id)).waitFor({ timeout: T.nav });
            const at = await centreOf(page, sem(step.id));
            expect(at, `${name}/${step.label}: ${step.id} is on screen`).not.toBeNull();
            const before = new URL(page.url()).pathname;
            await page.mouse.move(at![0], at![1]);
            await page.mouse.click(at![0], at![1]);
            await expect
              .poll(() => new URL(page.url()).pathname, { timeout: T.nav })
              .not.toBe(before);
            walked[name].push({ at: at!, landed: places(new URL(page.url()).pathname) });
            await page.waitForTimeout(1500);
          }
          await page.close();
        }
      } finally {
        await walker.close();
      }

      const context = await visitor(browser, account.storageState);
      try {
        const times: Record<string, Record<string, number[]>> = {};
        for (const [name, plan] of Object.entries(plans)) {
          const page = await context.newPage();
          await arrive(page, start);
          await throttle(page, browserName, rate);
          times[name] = {};
          for (let round = 1; round <= plan.rounds; round++) {
            if (round > 1 && outOfTime()) break;
            for (const [i, step] of plan.steps.entries()) {
              const timed = await timeNavigation(page, walked[name][i].at, 15_000 * rate);
              expect(
                places(timed.landed),
                `${name} round ${round}: ${step.label} landed where the walk did`,
              ).toBe(walked[name][i].landed);
              const key = name === 'sidebar' && round === 1 ? `${step.label} first` : step.label;
              (times[name][key] ??= []).push(timed.ms);
              // The next click waits for the app to go idle first.
              await page.waitForTimeout(500);
            }
          }
          await page.close();
        }
        const median = (xs: number[]) => [...xs].sort((a, b) => a - b)[Math.floor(xs.length / 2)];
        const line = (name: string) =>
          Object.entries(times[name])
            .map(([key, xs]) => `${key} ${median(xs).toFixed(0)}ms (n ${xs.length})`)
            .join(', ') + (outOfTime() ? ' (time bound reached, fewer rounds)' : '');
        note(testInfo, `${browserName} ${cpu} push and pop: ${line('pushpop')}`);
        note(testInfo, `${browserName} ${cpu} sidebar: ${line('sidebar')}`);
      } finally {
        await context.close();
      }
    });
  });
}
