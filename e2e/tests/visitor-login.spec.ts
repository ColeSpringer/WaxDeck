import { test, expect, Page } from './fixtures';
import { T } from './driver';

// What an ordinary visitor's browser gets: the app holds no semantics
// tree, so the field being typed in is the engine's own input inside a
// hidden form, and that form is what a password manager reads and
// fills. Each engine edits text its own way with the tree off, which is
// why this runs in all three. On `rawPage` because there is no tree for
// the driver to find anything by: this page stays a visitor's
// throughout, and nothing here turns the tree on.
test.use({ session: 'signed-out', semantics: 'reader' });

type Stop = 'placeholder' | 'view' | 'username' | 'current-password';

/// Where the keyboard is: the engine's placeholder, a text field by its
/// autocomplete, or the view itself (any other control of the app).
const keyboardAt = (page: Page) =>
  page.evaluate(() => {
    const active = document.activeElement;
    if (active?.tagName === 'INPUT') return active.getAttribute('autocomplete');
    return active?.tagName === 'FLT-SEMANTICS-PLACEHOLDER'
      ? 'placeholder'
      : active?.tagName === 'FLUTTER-VIEW'
        ? 'view'
        : (active?.tagName ?? 'nothing');
  });

const treeNodes = (page: Page) =>
  page.evaluate(() => document.querySelector('flt-semantics-host')?.childElementCount ?? 0);

/// One Tab per stop, each asserted where it lands.
async function tabThrough(page: Page, stops: Stop[]) {
  for (const [i, stop] of stops.entries()) {
    await page.keyboard.press('Tab');
    await expect
      .poll(() => keyboardAt(page), { timeout: T.step, message: `Tab ${i + 1} lands on ${stop}` })
      .toBe(stop);
  }
}

/// Types into the focused field and asserts every key reached it, with
/// the tree still off.
async function typeIntoField(page: Page, text: string) {
  await page.keyboard.type(text);
  await expect
    .poll(() => page.evaluate(() => (document.activeElement as HTMLInputElement | null)?.value), {
      timeout: T.step,
      message: 'every key typed reaches the field',
    })
    .toBe(text);
  expect(await treeNodes(page), 'typing leaves the tree off').toBe(0);
}

test('a visitor signs in by keyboard, and a password manager filling the form reaches the app', async ({
  account,
  browserName,
  rawPage: page,
  libraryReady,
}) => {
  const consoleMessages: string[] = [];
  page.on('console', (m) => consoleMessages.push(m.text()));
  await libraryReady();
  await page.goto('/');
  await expect(page.locator('flt-semantics-placeholder')).toHaveCount(1, { timeout: T.nav });
  // The boot skeleton leaves after the first frame: the app has drawn.
  await page.locator('#wax-boot').waitFor({ state: 'detached', timeout: T.nav });
  expect(await treeNodes(page), 'a visitor gets no semantics tree').toBe(0);
  expect(new URL(page.url()).pathname).toBe('/login');

  // The app takes the keyboard into its view as it boots, and Tab moves
  // through its controls: a field with text draws its clear control,
  // which the view holds. The engine cancels Tab's own move in a
  // microtask after keydown. A real keyboard runs that in time in every
  // engine, but Playwright's Firefox sends keys from a script, so the
  // move happens first and each Tab there also stops on the
  // placeholder, first in the page. Tab never turns the tree on, another
  // key pressed on the placeholder would, so keys are typed only once a
  // field holds the keyboard.
  const firefox = browserName === 'firefox';
  await tabThrough(page, firefox ? ['placeholder', 'username'] : ['username']);
  // One letter short: the manager's fill below writes the name whole,
  // so the login only succeeds if that fill reached the app.
  await typeIntoField(page, account.username.slice(0, -1));
  await tabThrough(
    page,
    firefox
      ? ['placeholder', 'view', 'placeholder', 'current-password']
      : ['view', 'current-password'],
  );
  // The username's real input stays in the form after focus leaves it,
  // holding what was typed: only the field the keyboard is in may be
  // visible to a screen reader.
  await expect
    .poll(
      () =>
        page.evaluate(() =>
          Array.from(document.querySelectorAll('flt-text-editing-host form input'))
            .filter(
              (input) =>
                input !== document.activeElement && input.getAttribute('aria-hidden') !== 'true',
            )
            .map((input) => input.getAttribute('autocomplete') ?? input.getAttribute('type')),
        ),
      { timeout: T.step, message: 'every input but the focused one is hidden from screen readers' },
    )
    .toEqual([]);
  await typeIntoField(page, account.password);

  // The form a password manager reads: both fields with their hints,
  // and the field being typed in is the engine's real input, which no
  // hiding of the form's copies reaches.
  expect(
    await page.evaluate(() => {
      const form = document.querySelector('flt-text-editing-host form');
      const active = document.activeElement;
      return {
        username: form?.querySelector('input[autocomplete="username"]') != null,
        password:
          form?.querySelector('input[type="password"][autocomplete="current-password"]') != null,
        typingInEngineInput: active?.classList.contains('flt-text-editing') ?? false,
        inForm: active != null && (form?.contains(active) ?? false),
        underAriaHidden: active?.closest('[aria-hidden="true"]') != null,
      };
    }),
  ).toEqual({
    username: true,
    password: true,
    typingInEngineInput: true,
    inForm: true,
    underAriaHidden: false,
  });

  // A manager fills the other field as browser autofill and the
  // extensions do: its value set, an input event fired.
  await page.evaluate((username) => {
    const field = document.querySelector<HTMLInputElement>(
      'flt-text-editing-host form input[autocomplete="username"]',
    );
    if (field === null) throw new Error('the form has no username field');
    field.value = username;
    field.dispatchEvent(new Event('input', { bubbles: true }));
  }, account.username);

  const login = page.waitForResponse(
    (r) => r.url().endsWith('/auth/login') && r.request().method() === 'POST',
    { timeout: T.nav },
  );
  await page.keyboard.press('Enter');
  expect((await login).status(), 'the filled name and the typed password sign in').toBe(200);
  await expect
    .poll(() => new URL(page.url()).pathname, { timeout: T.nav, message: 'the app leaves the login' })
    .not.toBe('/login');
  expect(await treeNodes(page), 'still a visitor, with no tree').toBe(0);
  expect(
    consoleMessages.filter((m) => m.includes('Blocked aria-hidden')),
    'aria-hidden never lands on the focused field',
  ).toEqual([]);
});
