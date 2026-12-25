// The door, and the chrome every screen hangs off.

import { expect, Locator } from '@playwright/test';
import { SemanticsIds, sem } from '../../semantics-ids';
import { Api } from '../api';
import { T } from '../budgets';
import {
  chooseFromMenu,
  clickThrough,
  clickToward,
  openMenu,
  rectAtRest,
  typeInto,
} from '../gestures';
import { Surface } from '../context';
import { loaded } from '../nav';

/// Signing in and out.
///
/// Almost nothing calls this: the suite plants the session as a cookie
/// before the first navigation (tests/fixtures.ts), so a spec opens the
/// app already signed in. What is left is for the specs whose subject IS
/// the door - first run, joining, identity, the accessibility walk.
export class Auth extends Surface {
  /// Drive the real login form, as a person does: open the app cold and
  /// sign in from wherever it puts you.
  async signInViaForm(who: { username: string; password: string } = this.ctx.account) {
    await this.ctx.page.goto('/');
    await loaded(this.ctx.page);
    await this.signInHere(who);
  }

  /// Sign in on the form that is already showing, for a spec that
  /// arrived by a route of its own and would lose the location under
  /// test by opening the app afresh. `lands` is what should follow.
  async signInHere(
    who: { username: string; password: string } = this.ctx.account,
    lands?: Locator,
  ) {
    const page = this.ctx.page;
    const username = page.locator(sem(SemanticsIds.loginUsername));
    await username.waitFor({ timeout: T.nav });
    await typeInto(page, username, who.username);
    await typeInto(page, page.locator(sem(SemanticsIds.loginPassword)), who.password);
    await page.locator(sem(SemanticsIds.loginSubmit)).click();
    await (lands ?? page.locator(sem(SemanticsIds.navRegion))).waitFor({ timeout: T.nav });
  }

  /// Sign out from the account menu, as a person does, and stop at the
  /// door.
  async signOut() {
    const page = this.ctx.page;
    await chooseFromMenu(
      page.locator(sem(SemanticsIds.navAccount)),
      page.locator(sem(SemanticsIds.navAccountAction('signOut'))),
      { settled: this.submit() },
    );
  }

  /// Open a link somebody was sent, an invite's or a request's. At this
  /// stack's address, since the server writes one under its public one.
  async openJoinLink(link: string, shows: Locator) {
    const { pathname, hash } = new URL(link, 'http://stack.invalid');
    await this.ctx.page.goto(pathname + hash);
    await shows.waitFor({ timeout: T.nav });
  }

  /// Fill in the form somebody joins or asks to join by, `note` being for
  /// whoever decides a request.
  async fillJoinForm(who: { username: string; password: string; note?: string }) {
    const page = this.ctx.page;
    await typeInto(page, this.control(SemanticsIds.joinUsername), who.username);
    await typeInto(page, this.control(SemanticsIds.joinPassword), who.password);
    await typeInto(page, this.control(SemanticsIds.joinConfirm), who.password);
    if (who.note !== undefined) {
      await typeInto(page, this.control(SemanticsIds.joinNote), who.note);
    }
  }

  /// Send it, and wait for what follows: the chrome for an invite, the
  /// request's status for a request.
  async submitJoinForm(lands: Locator) {
    await clickThrough(this.control(SemanticsIds.joinSubmit), lands);
  }

  /// The first-run wizard: name the administrator a server has none of
  /// yet. Lands signed in, so what it settles on is the chrome.
  async completeSetup(who: { username: string; password: string }) {
    const page = this.ctx.page;
    await page.goto('/');
    await loaded(page);
    const username = page.locator(sem(SemanticsIds.setupUsername));
    await username.waitFor({ timeout: T.nav });
    await typeInto(page, username, who.username);
    await typeInto(page, page.locator(sem(SemanticsIds.setupPassword)), who.password);
    await typeInto(page, page.locator(sem(SemanticsIds.setupConfirm)), who.password);
    await page.locator(sem(SemanticsIds.setupSubmit)).click();
    await page.locator(sem(SemanticsIds.navRegion)).waitFor({ timeout: T.nav });
  }

  /// The server as the BROWSER sees it: the page's own request context,
  /// so the `waxdeck_session` cookie authenticates and no bearer token
  /// rides along. A spec's own hand answers for the token it was handed
  /// and says nothing about what the app is signed in as.
  browserApi(): Api {
    return new Api(this.ctx.page.request, '');
  }

  /// What the server says about the session the browser is holding.
  async session() {
    return this.browserApi().get('/auth/session');
  }

  /// Open an event socket from the page on the browser's own session,
  /// beside the app's, and answer a wait for the status it closes with.
  /// The page must already be on the app's origin.
  async openSocketProbe(): Promise<() => Promise<number>> {
    type Probe = { waxdeckProbeClosed: Promise<number> };
    const page = this.ctx.page;
    await page.evaluate(
      () =>
        new Promise<void>((resolve, reject) => {
          const ws = new WebSocket(location.origin.replace(/^http/, 'ws') + '/api/v1/ws');
          (window as unknown as Probe).waxdeckProbeClosed = new Promise((done) => {
            ws.onclose = (e) => done(e.code);
          });
          ws.onopen = () => {
            ws.send('{}');
            resolve();
          };
          ws.onerror = () => reject(new Error('the probe socket did not open'));
        }),
    );
    return () => page.evaluate(() => (window as unknown as Probe).waxdeckProbeClosed);
  }

  /// The login screen's field, for a spec asserting what it says.
  field(which: 'username' | 'password'): Locator {
    return this.ctx.page.locator(
      sem(which === 'username' ? SemanticsIds.loginUsername : SemanticsIds.loginPassword),
    );
  }

  submit(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.loginSubmit));
  }

  async expectAtLogin() {
    await this.submit().waitFor({ timeout: T.nav });
  }

  /// Open the app cold and stop at the door, for the specs where what
  /// the address bar reads on arrival is part of the assertion.
  async enterLogin() {
    await this.ctx.page.goto('/');
    await loaded(this.ctx.page);
    await this.expectAtLogin();
  }
}

/// The shell itself: the chrome every screen hangs off.
export class Shell extends Surface {
  /// The nav rail, present exactly when the app is signed in and no
  /// pushed screen is over it.
  region(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.navRegion));
  }

  destination(name: string): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.navDestination(name)));
  }

  /// What the admin console draws for an account without the role. The
  /// location stays what it was and says why, rather than redirecting a
  /// pasted link somewhere else without a word.
  adminForbidden(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.adminForbidden));
  }

  /// The avatar that opens the account menu. Returned rather than
  /// clicked because where it sits is itself an assertion: below rail
  /// width it belongs to the app bar, and only geometry tells them apart.
  account(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.navAccount));
  }

  /// A verb the account menu offers. The destinations it also carries
  /// below rail width keep their own ids and come from `destination`.
  accountVerb(name: string): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.navAccountAction(name)));
  }

  /// Rests the pointer over [target]: what hover-driven state follows,
  /// the browser menu's for one. Once it is at rest, since a rebuild can
  /// replace its node and leave it no box for a moment.
  async pointAt(target: Locator): Promise<void> {
    const box = await rectAtRest(target);
    await this.ctx.page.mouse.move(box.x + Math.min(8, box.width / 2), box.y + box.height / 2, {
      steps: 4,
    });
  }

  /// Rests the pointer on the page's bottom-left corner, over nothing
  /// with a menu of its own.
  async pointAway(): Promise<void> {
    const height = this.ctx.page.viewportSize()?.height ?? 720;
    await this.ctx.page.mouse.move(4, height - 4, { steps: 4 });
  }

  /// Whether the app holds the browser's own context menu off just now,
  /// as it does while the pointer is over anything with a menu of its
  /// own: the engine then cancels a contextmenu event.
  async browserMenuHeld(): Promise<boolean> {
    return this.ctx.page.evaluate(() => {
      const view = document.querySelector('flutter-view') ?? document.body;
      return !view.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true }));
    });
  }

  /// Opened, not clicked through: a menu closes under a retried trigger
  /// click, which is what `clickThrough` does while it waits.
  async openAccountMenu(): Promise<void> {
    await openMenu(this.account(), this.accountVerb('signOut'));
  }

  /// The open account menu's head row, which names who is signed in. It
  /// carries no identifier and draws the name as its accessible name, so
  /// the spec supplies the name and the row is found by role.
  accountName(name: string): Locator {
    return this.ctx.page.getByRole('menuitem', { name, exact: true, disabled: true });
  }

  /// Escape rather than a click on the barrier, for the bell's reason: a
  /// stray click on a shell surface navigates.
  async closeAccountMenu(): Promise<void> {
    await this.ctx.page.keyboard.press('Escape');
    await expect(this.accountVerb('signOut')).toBeHidden({ timeout: T.step });
  }

  /// An action on the snack bar the app has just shown - an undo, a
  /// "show all". Snack actions publish no identifier, so the label is
  /// what finds them and the spec is what names it.
  snackAction(name: string): Locator {
    return this.ctx.page.getByRole('button', { name });
  }

  /// The bell in a tab's own app bar: Home, Music, Podcasts, Books and
  /// Radio, or Home alone on a phone. A page drilled into carries none, so
  /// open it from a tab or the click lands on nothing.
  notificationsBell(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.notificationsBell));
  }

  /// One row of the open bell, by what it is about: `kind` is the
  /// server's event name, `target` the pid the news names. Not by
  /// position (the catalog is shared) or by copy (that gets translated).
  notificationRow(kind: string, target?: string): Locator {
    return this.ctx.page.locator(
      sem(
        target === undefined
          ? SemanticsIds.notificationRowPlain(kind)
          : SemanticsIds.notificationRow(kind, target),
      ),
    );
  }

  notificationsClear(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.notificationsClear));
  }

  /// The bell's last row: reads everything rather than deleting it.
  /// Its own handle, so waiting for the menu cannot be answered by the
  /// notifications screen's own mark-all-read button behind it.
  notificationsPeekRead(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.notificationsPeekRead));
  }

  /// Waits until the bell has something unseen. A row does not arrive
  /// with the change that caused it: the socket says the stream moved,
  /// then the client walks it.
  async notificationsBadged(): Promise<void> {
    await expect(this.notificationsBell()).toHaveAccessibleName(/unread/, {
      timeout: T.fetch,
    });
  }

  /// What the bell's menu always draws, whatever is in it: the
  /// read-everything row where there are rows, the empty line where
  /// there are none.
  ///
  /// The witness for both opening and closing it. Waiting on that row
  /// alone reads an emptied bell as a closed menu, so a panel that
  /// never opened passes "the row is hidden" and a panel that never
  /// closed passes the dismissal - leaving the next click to land in a
  /// live modal barrier.
  private notificationsMenu(): Locator {
    return this.notificationsPeekRead().or(
      this.ctx.page.locator(sem(SemanticsIds.notificationsEmpty)),
    );
  }

  /// Opens the bell without waiting for any particular news, for the
  /// case where what is being asserted is that a row is *not* there.
  async openNotificationsPanel(): Promise<void> {
    await openMenu(this.notificationsBell(), this.notificationsMenu());
  }

  /// Dismisses the bell menu. Escape rather than a click on the
  /// barrier: a stray click on a shell surface navigates.
  async closeNotifications(): Promise<void> {
    await this.ctx.page.keyboard.press('Escape');
    await expect(this.notificationsMenu()).toBeHidden({ timeout: T.step });
  }

  /// Open the bell until it lists one particular piece of news, re-opening
  /// rather than waiting: the menu holds the rows it opened with.
  async openNotificationsUntil(kind: string, target?: string): Promise<Locator> {
    const row = this.notificationRow(kind, target);
    await expect(async () => {
      if (await row.isVisible()) return;
      // Closed first: `clickToward` reads an open menu as done.
      await this.closeNotifications();
      // One bounded click, not `openMenu`'s loop, so this loop is the only
      // deadline over it (see gestures.ts).
      await clickToward(this.notificationsBell(), { shows: this.notificationsMenu() });
      // The witness is the menu's last row, so every row it holds is up by
      // now, and an open menu never gains one: a miss reopens at once.
      expect(await row.isVisible(), `the bell should be listing ${kind} news`).toBe(true);
    }).toPass({ timeout: T.assert });
    return row;
  }
}

