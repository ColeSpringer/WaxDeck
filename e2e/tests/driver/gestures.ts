// The ways this suite touches a Flutter canvas. Each primitive is one
// retried unit around a refusal that arrives looking like something
// else.
//
// Also the only place `force: true` is allowed: over canvas an
// actionability wait is a guaranteed timeout rather than a safety net,
// so each forced click here sits behind a destination or rect-at-rest
// check instead.

import { expect, Locator, Page, Request, Response } from '@playwright/test';
import { SemanticsIds, sem } from '../semantics-ids';
import { T } from './budgets';

// No click, keystroke or scroll under a nested deadline: a `toPass` attempt
// abandoned at its deadline keeps running, so its input lands in the caller's
// next attempt. Only `rectAtRest` and `wheelIntoReach` may nest (see lint).

// Type into a flutter text field and verify the app took the text, as one
// retried unit, so never inside another `toPass`. Keys typed before flutter
// binds its editing session never reach the controller.
export async function typeInto(page: Page, field: Locator, text: string) {
  await enterInto(field, () => typeOnce(page, field, text));
}

// Paste a document into a flutter text field, as one retried unit like
// `typeInto`: the whole text arrives as one input, the way a paste does.
// Typed, each key is a round trip to a renderer that rebuilds the field,
// and on a busy machine a few hundred of them outlast T.action.
export async function pasteInto(page: Page, field: Locator, text: string) {
  await enterInto(field, () =>
    enterOnce(page, field, text, () => page.keyboard.insertText(text)),
  );
}

// The retried unit `typeInto` and `pasteInto` share.
async function enterInto(field: Locator, attempt: () => Promise<void>) {
  // Bounded, so an absent field fails here with a page snapshot.
  await field.waitFor({ timeout: T.nav });
  // T.action, not more: two of these have to fit a spec's 120s.
  await expect(attempt).toPass({ timeout: T.action });
}

// One attempt of `typeInto`, for a caller whose own loop retries it.
export async function typeOnce(page: Page, field: Locator, text: string) {
  await enterOnce(page, field, text, () => page.keyboard.type(text));
}

async function enterOnce(
  page: Page,
  field: Locator,
  text: string,
  enter: () => Promise<void>,
) {
  // Re-located and re-clicked each attempt: the click re-establishes a
  // lost editing session, and flutter may have rebuilt the node.
  const inner = field.locator('input, textarea');
  const input = (await inner.count()) > 0 ? inner.first() : field;
  // A field that does not show whole is wheeled into reach first: the
  // scroll Playwright makes before a click moves only the semantics
  // overlay, so the press lands on whatever the canvas still draws there
  // (on the review pane, an answer row, which the press then picks).
  // Short and best effort: a field the wheel cannot bring is pressed as
  // before.
  if (!(await showsWhole(input))) {
    await wheelIntoReach(page, input, { appear: T.step, within: T.step }).catch(() => {});
  }
  // Bounded, so a missing field fails the attempt by name.
  await input.click({ timeout: T.step });
  await expect(input).toBeFocused({ timeout: T.step });
  await page.keyboard.press('ControlOrMeta+a');
  await enter();
  await expect(input).toHaveValue(text, { timeout: 1_000 });
  // A value flutter never received is gone by the second read.
  await new Promise((resolve) => setTimeout(resolve, 400));
  expect(await input.inputValue()).toBe(text);
}

// Whether all of the target shows: inside the window and clipped by no
// scroller, which is when Playwright's click scrolls nothing first.
async function showsWhole(target: Locator): Promise<boolean> {
  return target.evaluate(
    (node) =>
      new Promise<boolean>((resolve) => {
        const observer = new IntersectionObserver(([entry]) => {
          observer.disconnect();
          resolve(entry.intersectionRatio >= 0.99);
        });
        observer.observe(node);
        requestAnimationFrame(() => {});
      }),
    undefined,
    { timeout: T.step },
  );
}

// Submit a flutter text field and wait for what Enter opens, as one
// retried unit.
//
// The shell's search field navigates on submit and not on focus - a
// caret landing in it used to carry a visitor off whatever they were
// reading - so clicking it is not a way in. Empty submits are legal and
// are how the screen is reached with nothing typed.
export async function submitThrough(
  page: Page,
  field: Locator,
  appears: Locator,
) {
  await field.waitFor({ timeout: T.nav });
  await expect(async () => {
    if (await appears.isVisible()) return;
    // The DOM input flutter parents under the node, when there is one:
    // keys go to whatever holds the editing session.
    const inner = field.locator('input, textarea');
    const input = (await inner.count()) > 0 ? inner.first() : field;
    await input.click();
    // Focus first, and let the attempt fail here if the click was
    // swallowed. A page-level Enter goes to whatever holds focus, which
    // in the smoke walk is the nav row clicked a moment ago - so a
    // refused click would navigate somewhere else and every retry after
    // it would run from the wrong screen. typeInto asserts the same
    // thing for the same reason.
    await expect(input).toBeFocused({ timeout: T.step });
    await page.keyboard.press('Enter');
    await appears.waitFor({ timeout: T.step });
  }).toPass({ timeout: T.nav });
}

/// Which button a gesture presses. The default is the primary one; a
/// surface that raises its menu from a secondary tap - a card, a listing
/// row - says so, and the option rides down to every gesture built on
/// [clickToward]. Getting this wrong is not a missed menu but a
/// different verb: a primary tap on a card plays it.
export interface Press {
  readonly button?: 'left' | 'right';
  /// Where on the trigger to press: its centre, or for a media card its
  /// caption band. A revealed card puts its play disc over the cover's
  /// centre, and on a card with a short caption block the card's own
  /// centre falls inside that disc, so a press aimed there plays the item
  /// instead of opening it.
  readonly aim?: 'centre' | 'caption';
}

// The point a press lands on: undefined is the trigger's centre.
async function pressPoint(trigger: Locator, aim: Press['aim']) {
  if (aim !== 'caption') return undefined;
  const box = await trigger.boundingBox();
  return box === null ? undefined : { x: box.width / 2, y: box.height - 6 };
}

// The retried-click attempt everything below shares: unless the goal is
// already met, fire a bounded forced click and hold to the goal.
//
// Both polarities guard on the goal not being met yet, because a prior
// click may have landed with the transition merely slow, and firing
// again double-triggers the control. `gone` waits for a count of zero:
// a flutter node that is gone is detached, and it may match many rows.
export async function clickToward(
  trigger: Locator,
  goal: { shows: Locator } | { gone: Locator },
  press: Press = {},
) {
  const { button = 'left', aim } = press;
  if ('shows' in goal) {
    if (!(await goal.shows.isVisible())) {
      const position = await pressPoint(trigger, aim);
      await trigger.click({ timeout: 2_000, force: true, button, position }).catch(() => {});
    }
    await goal.shows.waitFor({ timeout: T.step });
  } else {
    if (await goal.gone.first().isVisible()) {
      const position = await pressPoint(trigger, aim);
      await trigger.click({ timeout: 2_000, force: true, button, position }).catch(() => {});
    }
    await expect(goal.gone).toHaveCount(0, { timeout: T.step });
  }
}

// Click a canvas control until an out-of-band signal reports it landed,
// as one retried unit. For a click whose effect never shows in the DOM
// - a media request, a network write - where `clickToward` has nothing
// to hold to. Only for triggers a repeated click cannot damage: an
// attempt whose signal stays false through the grace window fires the
// click again. The polled wait is what `waitFor` is to `clickToward`:
// without it every toPass tick would re-click, and a re-click that
// restarts the control can cancel the very effect being polled for.
export async function clickUntil(
  trigger: Locator,
  landed: () => boolean,
  press: Press = {},
) {
  const { button = 'left', aim } = press;
  await expect(async () => {
    if (!landed()) {
      // A forced press lands where the rect was read, so never mid-move:
      // a re-press would reach whatever slid under it.
      await rectAtRest(trigger);
      const position = await pressPoint(trigger, aim);
      await trigger.click({ timeout: 2_000, force: true, button, position }).catch(() => {});
    }
    await expect
      .poll(landed, { timeout: T.step, message: 'the click should land' })
      .toBe(true);
  }).toPass({ timeout: T.nav });
}

// Arm a listener for the page's next matching request, answering
// whether it has been seen. Unbounded, so it cannot time out under the
// loop that polls it (a raced clock would strand the flag false while
// the loop kept clicking); armed before the first click, so a fast
// request is never missed.
export function requestSeen(
  page: Pick<Page, 'waitForRequest'>,
  matches: (req: Request) => boolean,
): () => boolean {
  let seen = false;
  page
    .waitForRequest(matches, { timeout: 0 })
    .then(() => {
      seen = true;
    })
    .catch(() => {});
  return () => seen;
}

// Click a canvas control until the page issues a matching request -
// `clickUntil` over `requestSeen`.
export async function clickUntilRequested(
  page: Pick<Page, 'waitForRequest'>,
  trigger: Locator,
  matches: (req: Request) => boolean,
  press: Press = {},
) {
  await clickUntil(trigger, requestSeen(page, matches), press);
}

// Click a control once and answer the response its request came back
// with; null when the press sent nothing within the step tier of landing.
// One attempt, for a caller whose own loop retries it. The wait is armed
// before the click, so an answer cannot slip past it, and counted from
// the click's landing, so a slow click does not spend it and a swallowed
// one costs the step tier and no more.
export async function clickOnceForAnswer(
  page: Pick<Page, 'waitForResponse'>,
  trigger: Locator,
  answers: (res: Response) => boolean,
): Promise<Response | null> {
  const answered = page.waitForResponse(answers, { timeout: 0 }).catch(() => null);
  await trigger.click({ timeout: T.step });
  let timer: ReturnType<typeof setTimeout> | undefined;
  const silent = new Promise<null>((resolve) => {
    timer = setTimeout(() => resolve(null), T.step);
  });
  try {
    return await Promise.race([answered, silent]);
  } finally {
    clearTimeout(timer);
  }
}

// Click a canvas control and wait for what it opens, as one retried unit:
// flutter web can swallow a click while its handlers are still attaching.
// A click loop, so never inside another `toPass`.
export async function clickThrough(
  trigger: Locator,
  appears: Locator,
  press: Press = {},
) {
  await expect(async () => {
    await clickToward(trigger, { shows: appears }, press);
  }).toPass({ timeout: T.nav });
}

// Click a canvas control until it is gone, as one retried unit: for a
// confirmation whose press closes it. A click loop, so never inside
// another `toPass`.
export async function clickUntilGone(trigger: Locator, press: Press = {}) {
  await expect(async () => {
    await clickToward(trigger, { gone: trigger }, press);
  }).toPass({ timeout: T.nav });
}

// Click a canvas control once and wait for what it opens, for a control
// whose first press is the thing under test: a retry would make good a
// press that did nothing. What it opens must be absent before the press,
// so the wait after it is this press's, and the press waits for the
// control to be at rest rather than for a second chance.
export async function clickOnceThrough(trigger: Locator, appears: Locator) {
  await trigger.waitFor({ timeout: T.nav });
  await expect(appears, 'not up before the press').toBeHidden({ timeout: T.step });
  await rectAtRest(trigger);
  await trigger.click({ timeout: T.step, force: true });
  await appears.waitFor({ timeout: T.nav });
}

// Press a canvas control once, at rest, with nothing to wait for after it:
// for a control that must not act, where the caller's own settle proves it
// did not. The press point is the middle of the part of the control inside
// the viewport (a part-scrolled node's rect is clipped but keeps being
// published, so its own centre can miss), and what the page has there must
// be the control: a press that lands on nothing proves nothing.
export async function pressOnce(trigger: Locator) {
  await trigger.waitFor({ timeout: T.nav });
  await rectAtRest(trigger);
  const at = await trigger.evaluate((el) => {
    const r = el.getBoundingClientRect();
    const left = Math.max(r.left, 0);
    const top = Math.max(r.top, 0);
    const right = Math.min(r.right, window.innerWidth);
    const bottom = Math.min(r.bottom, window.innerHeight);
    const x = (left + right) / 2;
    const y = (top + bottom) / 2;
    const hit = document.elementFromPoint(x, y);
    return {
      x,
      y,
      origin: { x: r.left, y: r.top },
      hit: hit !== null && (hit === el || el.contains(hit)),
      found: hit === null ? 'nothing' : `${hit.tagName.toLowerCase()} ${hit.id}`,
    };
  });
  expect(at.hit, `the press point is on the control, not on ${at.found}`).toBe(true);
  await trigger.click({
    timeout: T.step,
    force: true,
    position: { x: at.x - at.origin.x, y: at.y - at.origin.y },
  });
}

// Two presses of a canvas control [apartMs] apart, each a raw mouse down
// and up at the centre of its rect once at rest: no retry and no wait for
// what the first opens, for a control whose second press is the thing
// under test.
export async function pressTwice(page: Page, trigger: Locator, apartMs: number) {
  await trigger.waitFor({ timeout: T.nav });
  await rectAtRest(trigger);
  const box = await trigger.boundingBox();
  expect(box, 'the control reports a box').toBeTruthy();
  await page.mouse.move(box!.x + box!.width / 2, box!.y + box!.height / 2);
  await page.mouse.down();
  await page.mouse.up();
  await new Promise((resolve) => setTimeout(resolve, apartMs));
  await page.mouse.down();
  await page.mouse.up();
}

// Click a control the driver cannot reach on its own, as one retried
// unit.
//
// Two shapes of one refusal: a routed screen's nodes resolve while their
// rects are still off-screen, and a canvas list moves for a wheel and
// nothing else. Either way the click is refused as outside the viewport
// with the node resolved and the scroll reported done.
//
// `surface` is the list to wheel; `settled` proves the click took, and
// is checked first so a landed one is never fired twice. Give it
// something only this click can produce.
export async function clickInView(
  page: Page,
  target: Locator,
  options: { surface?: Locator; settled?: Locator } = {},
) {
  const { surface, settled } = options;
  const view = page.viewportSize();
  const height =
    view?.height ?? (await page.evaluate(() => window.innerHeight));
  const inside = (box: { y: number; height: number } | null) =>
    box !== null && box.y >= 0 && box.y + box.height <= height;
  await expect(async () => {
    if (settled !== undefined && (await settled.isVisible())) return;
    // A missing box fails the attempt rather than picking a direction
    // from nothing; the churn this exists for is when it comes back null.
    let box = await target.boundingBox();
    expect(box, 'the control reports a box').toBeTruthy();
    if (surface !== undefined && !inside(box)) {
      const over = await surface.boundingBox();
      expect(over, 'the surface reports a box to scroll').toBeTruthy();
      await page.mouse.move(
        over!.x + over!.width / 2,
        Math.min(over!.y + over!.height / 2, height - 2),
      );
      await page.mouse.wheel(0, box!.y < 0 ? -120 : 120);
      box = await target.boundingBox();
    }
    expect(inside(box), 'the control is in view').toBe(true);
    // No timeout of its own: one expiring after the press was dispatched
    // would let a retry fire the control twice.
    await target.click({ force: true });
    if (settled !== undefined) await settled.waitFor({ timeout: T.step });
  }).toPass({ timeout: T.action });
}

// Parks the cursor where a wheel should land: over the given scroller's
// centre clamped into the window - a pane partly off-screen otherwise
// parks it outside, where every wheel is a silent no-op - or the
// window's middle.
async function aimWheel(
  page: Page,
  over: Locator | undefined,
  width: number,
  height: number,
) {
  const box = over === undefined ? null : await over.boundingBox();
  const clamp = (v: number, edge: number) => Math.min(Math.max(v, 2), edge - 2);
  const x = box === null ? width / 2 : clamp(box.x + box.width / 2, width);
  const y = box === null ? height / 2 : clamp(box.y + box.height / 2, height);
  await page.mouse.move(x, y);
  return y;
}

// Where every semantics node stands: the same answer twice around a wheel
// means that wheel moved nothing.
function drawnAt(page: Page): Promise<string> {
  return page.evaluate(() =>
    Array.from(document.querySelectorAll('flt-semantics'), (node) => {
      const { x, y } = node.getBoundingClientRect();
      return `${node.id} ${Math.round(x)} ${Math.round(y)}`;
    }).join('\n'),
  );
}

// Wheel a Flutter list until the target enters the viewport. A row the
// sliver has not laid out publishes no semantics node to scroll to, so
// the wheel starts the way `by` points and turns round where the list
// ends: a row that was only late to be drawn is by then above.
// Supply `settled` to wait for a particular state on the visible row.
export async function wheelIntoView(
  page: Page,
  target: Locator,
  options: { over?: Locator; by?: number; settled?: Locator; within?: number } = {},
) {
  const { over, by = 600, settled = target, within = T.nav } = options;
  const view = page.viewportSize();
  const width = view?.width ?? (await page.evaluate(() => window.innerWidth));
  const height = view?.height ?? (await page.evaluate(() => window.innerHeight));
  const wheelY = await aimWheel(page, over, width, height);
  const step = Math.abs(by);
  const deadline = Date.now() + within;
  let delta = by;
  let before: string | null = null;
  await expect(async () => {
    // Use the same intersection signal as toBeInViewport so ancestor
    // clipping counts even when the box is inside the window.
    const position = await target.evaluateAll(([node]) => {
      if (node === undefined) return null;
      return new Promise<{ inView: boolean; centerY: number } | null>((resolve) => {
        const observer = new IntersectionObserver(([entry]) => {
          observer.disconnect();
          const { y, width, height } = entry.boundingClientRect;
          resolve(
            width > 0 && height > 0
              ? { inView: entry.intersectionRatio > 0, centerY: y + height / 2 }
              : null,
          );
        });
        observer.observe(node);
        requestAnimationFrame(() => {});
      });
    });
    if (!position?.inView) {
      // A refresh can move the row either way. Keep the observed
      // direction if Flutter culls the row on the next frame.
      const drawn = position === null ? await drawnAt(page) : null;
      if (position !== null) delta = position.centerY < wheelY ? -step : step;
      else if (drawn === before) delta = -delta;
      before = drawn;
      if (Date.now() >= deadline) throw new Error('out of time to wheel');
      await page.mouse.wheel(0, delta);
    }
    await expect(settled).toBeInViewport({ timeout: 1_000 });
  }).toPass({ timeout: within });
}

// Wheel a canvas surface until a click aimed at `target` lands on it:
// the rect at rest, fully inside the window, and its centre inside the
// window's middle half - or the best position its scroll can offer.
//
// `wheelIntoView` can stop at a partially visible row. Two refusals
// can still keep a click from landing on it.
// A node below the fold still reports a box, and Playwright's own
// scroll moves the semantics overlay while the canvas stays put -
// which is how choosing a crossfade value opened the rewind row's menu
// instead; fully-inside is what keeps that scroll a no-op at click
// time. And flutter clips a part-scrolled node's rect to what it
// paints, so a shelf card sliding under the app bar keeps publishing a
// box - a shorter one, pinned to the clip edge - which passes every
// inside-the-window test while a click at its centre stops reaching
// the card. Measured on the continue shelf: a right click at the
// reported centre raises the card's menu at 264, 236 and 176 px of
// reported height, and raises nothing at 116. In CI that click landed
// on the first Never played card two shelves down and opened its menu
// instead.
//
// The middle half rather than an inset: the band is wider than the
// wheel notch, so a rect just outside it cannot be stepped over and
// back forever. When a wheel moves nothing - confirmed through a rest,
// so a scroll frame landing late does not read as a spent scroll - the
// band is let go and fully-inside is enough. That cannot re-admit the
// clipped rect: the wheel fires toward the middle, which is the
// direction that uncovers a scroll-clipped target, so a wheel that
// moves nothing means the scroll holds nothing over it on that side.
// Horizontal reach is checked but not driven - no caller aims past a
// row's own width - so a sideways-clipped target fails loudly instead
// of taking a click that would miss it.
export async function wheelIntoReach(
  page: Page,
  target: Locator,
  options: { over?: Locator; appear?: number; within?: number } = {},
) {
  // `appear` bounds the wait for the target to exist: a caller whose own
  // loop wheels a target back into being gives a short one, or a target
  // pushed away after it was found spends that loop's whole budget here.
  // `within` bounds the wheeling, for a caller that presses anyway.
  const { over, appear = T.nav, within = T.action } = options;
  const view = page.viewportSize();
  const width = view?.width ?? (await page.evaluate(() => window.innerWidth));
  const height = view?.height ?? (await page.evaluate(() => window.innerHeight));
  type Box = { x: number; y: number; width: number; height: number };
  const middleOf = (box: Box) => box.y + box.height / 2;
  const inBand = (box: Box) =>
    middleOf(box) >= height / 4 && middleOf(box) <= (height * 3) / 4;
  const inWindow = (box: Box) =>
    box.x >= 0 &&
    box.x + box.width <= width &&
    box.y >= 0 &&
    box.y + box.height <= height;
  await target.waitFor({ timeout: appear });
  // The box the last wheel was fired from, kept across attempts: a
  // fresh read matching it means that wheel moved nothing.
  let spent: Box | null = null;
  let aimed = false;
  const deadline = Date.now() + within;
  await expect(async () => {
    const seen = await target.boundingBox();
    expect(seen, 'the target reports a box to scroll toward').toBeTruthy();
    const same = (box: Box) =>
      spent !== null &&
      box.x === spent.x &&
      box.y === spent.y &&
      box.width === spent.width &&
      box.height === spent.height;
    let box = seen!;
    if ((inBand(box) && inWindow(box)) || same(box)) {
      // At rest before the rect is handed to a click: content arriving
      // above the target moves it after this gesture returns, and a
      // stall read mid-glide is a scroll that has not landed yet, not
      // one that is spent.
      box = await rectAtRest(target);
      if (inBand(box) && inWindow(box)) return;
      if (same(box)) {
        expect(
          inWindow(box),
          'the target is as reachable as its scroll allows',
        ).toBe(true);
        return;
      }
      // The rest surfaced late movement; wheel again from where it is.
    }
    // A rest outlives the deadline, and an abandoned attempt that wheels
    // after it scrolls under the caller's retry.
    if (Date.now() >= deadline) throw new Error('out of time to wheel');
    if (!aimed) {
      aimed = true;
      await aimWheel(page, over, width, height);
    }
    spent = box;
    await page.mouse.wheel(0, middleOf(box) < height / 2 ? -120 : 120);
    const moved = await target.boundingBox();
    expect(
      moved !== null && inBand(moved) && inWindow(moved),
      'the target is where a click reaches it',
    ).toBe(true);
  }).toPass({ timeout: within });
}

// Press and hold, which is how a canvas list starts a multi-select.
//
// Coordinates and a real delay, not a synthesized event: flutter reads a
// long press off the pointer staying down past its own 500 ms, which a
// click helper releases far too soon for.
export async function longPressOn(page: Page, target: Locator, holdMs = 900) {
  const box = await target.boundingBox();
  expect(box, 'the row to press is on screen').toBeTruthy();
  await page.mouse.move(box!.x + box!.width / 2, box!.y + box!.height / 2);
  await page.mouse.down();
  await page.waitForTimeout(holdMs);
  await page.mouse.up();
}

// Drag one row of a canvas list onto another.
//
// Coordinates rather than a drop target: a reorderable list publishes no
// DOM element to drop onto. The travel is stepped because a single jump
// reads as a teleport and the recognizer never starts.
export async function dragOnto(page: Page, handle: Locator, onto: Locator) {
  const from = await handle.boundingBox();
  const to = await onto.boundingBox();
  expect(from && to, 'both drag handles are on screen').toBeTruthy();
  await page.mouse.move(from!.x + from!.width / 2, from!.y + from!.height / 2);
  await page.mouse.down();
  await page.mouse.move(to!.x + to!.width / 2, to!.y + to!.height / 2, { steps: 12 });
  await page.mouse.up();
}

// Return the box from two matching reads, 120 ms apart. A forced click
// dispatches at a rect read a frame earlier, so a surface that moves
// its controls while they stand - a menu repositioned as it grows, a
// wizard card rebuilt as the scan behind it advances - gets the press
// wherever the control used to be. Reduced motion shortens the moving
// window without closing it.
export async function rectAtRest(target: Locator) {
  let settled: Awaited<ReturnType<Locator['boundingBox']>>;
  await expect(async () => {
    const before = await target.boundingBox();
    await new Promise((resolve) => setTimeout(resolve, 120));
    const after = await target.boundingBox();
    expect(before).toBeTruthy();
    expect(after).toEqual(before);
    settled = after;
  }).toPass({ timeout: 4_000 });
  return settled!;
}

// Above the action tier because a menu may be re-opened from scratch
// several times over, each round paying the open again. One gesture's
// quirk rather than a kind of wait, so it is not in `T`; exported for
// the surfaces that build the same open-and-pick shape around their own
// trigger.
export const MENU_UNIT = 45_000;

/// What a menu choice needs beyond its two locators. A bag for the
/// reason `clickInView` has one: three optional tails are three
/// questions at the call site rather than positions to count.
export interface MenuChoice {
  /// Something only the chosen row can produce.
  readonly settled?: Locator;
  /// Puts the surface the trigger lives on back on screen. Called at the top
  /// of every attempt, so it is cheap, judges for itself whether anything is
  /// missing, and never loops over a click.
  readonly restore?: () => Promise<void>;
  /// Which button opens the menu.
  readonly press?: Press;
}

// Open a menu and choose a row from it, as one retried unit. Not
// `clickThrough`, whose retry would land on the barrier and close the menu
// the last attempt opened. A click loop, so never inside another `toPass`.
export async function chooseFromMenu(
  trigger: Locator,
  item: Locator,
  options: MenuChoice = {},
) {
  const { settled, restore, press } = options;
  await expect(async () => {
    if (settled && (await settled.isVisible())) return;
    if (restore) await restore();
    await chooseOnce(trigger, item, { settled, press });
  }).toPass({ timeout: MENU_UNIT });
}

// Put a list in another of its orders, through the control in its header row
// (`app/app/lib/src/library/list_order.dart`). The account keeps the choice.
export async function sortList(page: Page, list: string, order: string) {
  await chooseFromMenu(
    page.locator(sem(SemanticsIds.listSort(list))),
    page.locator(sem(SemanticsIds.listSortOption(order))),
  );
}

// One attempt of `chooseFromMenu`, for a caller whose own loop proves the
// choice some other way, such as a server read.
export async function chooseOnce(
  trigger: Locator,
  item: Locator,
  options: Omit<MenuChoice, 'restore'> = {},
) {
  const { settled, press } = options;
  await clickToward(trigger, { shows: item }, press);
  // At rest before the pick: near a screen edge the menu is
  // repositioned as it grows, which is how choosing "Off" once stored
  // the row beneath it.
  await rectAtRest(item);
  await item.click({ force: true });
  if (settled) {
    await settled.waitFor({ timeout: T.step });
  } else {
    await expect(item).toBeHidden({ timeout: T.step });
  }
}

// Open a menu and leave it standing, for callers that let somebody else
// pick from it: `clickThrough` under the name the call sites mean, and
// likewise never inside another `toPass`.
export async function openMenu(
  trigger: Locator,
  shows: Locator,
  press: Press = {},
) {
  await expect(async () => {
    await clickToward(trigger, { shows }, press);
  }).toPass({ timeout: T.nav });
}
