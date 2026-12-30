// The artwork manager: the slot grid on the metadata editor, the one
// picture or cover an artist or a show has, and setting one from a file the
// way a person does. And the other end of a cover write: what a page that
// was only looking asks for when the cover changes somewhere else.

import { Locator, Request, Response, expect } from '@playwright/test';
import { SemanticsIds, sem } from '../../semantics-ids';
import { Surface } from '../context';
import { T } from '../budgets';
import {
  clickThrough,
  clickUntil,
  clickUntilRequested,
  typeOnce,
  wheelIntoReach,
} from '../gestures';

/// The client's catalog window (`kCatalogRefreshWindow`): the least gap
/// between two of its refresh passes.
const catalogWindow = 5_000;

/// How long a page is given to draw a changed cover: a catalog change
/// wakes its listings at the next paced pass, the window that is running
/// and at most the one after it, on the tier a condition the client
/// reaches on its own gets.
const afresh = 2 * catalogWindow + T.assert;

/// The page's event socket, in the test's hand.
export interface LiveSocket {
  /// The page has said its first frame, its subscribe, which is what
  /// makes it a client the server tells about a change. A change made
  /// before that reaches the page as a catch-up on its next connect.
  subscribed(): Promise<void>;
}

/// The covers one entity's art URL was answered with on a page, from the
/// moment it was asked for.
export interface CoversAsked {
  /// The bytes the page was given under `version`, once it has asked:
  /// how a changed cover reaches a page, as a new URL. The request and
  /// not the canvas, which looks the same for a cover fetched again and
  /// one never dropped.
  under(version: string): Promise<Buffer>;
}

export class Artwork extends Surface {
  /// The metadata editor's own location for one item, which is where the
  /// slot grid lives. A deep link the app itself mints.
  editorLocation(pid: string): string {
    return `/metadata/${pid}`;
  }

  /// Ask for the cover of the album's release, from its editor.
  async useReleaseCover(): Promise<void> {
    const button = this.ctx.page.locator(sem(SemanticsIds.artReleaseCover));
    await wheelIntoReach(this.ctx.page, button);
    await clickUntilRequested(
      this.ctx.page,
      button,
      (req) => req.method() === 'POST' && new URL(req.url()).pathname.endsWith('/artwork/refresh'),
    );
  }

  /// One slot's tile. Its accessible name is what it holds - the format
  /// and pixel size the catalog stored - so a spec asserts that rather
  /// than reading it out of a control.
  slot(role: string): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.artSlot(role)));
  }

  /// The control that opens the file chooser for one slot.
  setSlot(role: string): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.artSlotSet(role)));
  }

  /// What a tile says it holds, by accessible name. A slot draws as one
  /// image with a spoken description rather than as text nodes.
  slotNamed(name: RegExp): Locator {
    return this.ctx.page.getByRole('img', { name });
  }

  /// Set a slot's cover through the real chooser.
  ///
  /// The chooser event is armed before the click that opens it, for the
  /// reason the uploads surface gives: a native dialog is not a page
  /// element and there is no second chance once it has opened.
  ///
  /// Pressed at rest, and again while no chooser is up: a tile draws its
  /// buttons before it has read what it holds, and a line that lands
  /// above them then moves them, so a press aimed by the earlier rect can
  /// open nothing.
  async setCoverFromFile(role: string, file: string): Promise<void> {
    const page = this.ctx.page;
    const control = this.setSlot(role);
    await control.waitFor({ timeout: T.nav });
    let opened = false;
    const chooser = page.waitForEvent('filechooser', { timeout: 0 });
    // Watched, so a press that never lands fails on the press alone.
    chooser.then(
      () => {
        opened = true;
      },
      () => {},
    );
    await clickUntil(control, () => opened);
    await (await chooser).setFiles([file]);
  }

  /// The switch that keeps what an artist or a show has as it is, the
  /// picture or its absence.
  keep(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.artLock));
  }

  /// Puts the automatic picture in place of the one there.
  automatic(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.artAutomatic));
  }

  /// Asks now for a picture to fill an empty slot.
  lookAgain(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.artLookAgain));
  }

  /// What the screen says in words matching `words`, whether drawn as text
  /// or spoken as a control's or a picture's name.
  shows(words: RegExp): Locator {
    const page = this.ctx.page;
    return page
      .getByText(words)
      .or(page.getByLabel(words))
      .or(page.getByRole('img', { name: words }))
      .first();
  }

  /// Press one of the two automatic buttons on `pid`'s picture and answer
  /// what the sources came to.
  async askAutomatic(control: Locator, pid: string): Promise<string> {
    const page = this.ctx.page;
    const asks = (req: Request) =>
      req.method() === 'POST' &&
      new URL(req.url()).pathname.endsWith(`/${pid}/artwork/refresh`);
    const answered = page.waitForResponse((res) => asks(res.request()), { timeout: 0 });
    // Watched, so a press that never lands fails on the press alone.
    answered.catch(() => {});
    await clickUntilRequested(page, control, asks);
    const res = await answered;
    expect(res.status(), await res.text()).toBe(200);
    return ((await res.json()) as { outcome: string }).outcome;
  }

  /// Remove what `role` holds, through the typed confirm; `word` is what
  /// the dialog asks for.
  async remove(role: string, word: string): Promise<void> {
    const page = this.ctx.page;
    const field = page.locator(sem(SemanticsIds.confirmField));
    await clickThrough(page.locator(sem(SemanticsIds.artSlotClear(role))), field);
    await typeOnce(page, field, word);
    await clickUntilRequested(
      page,
      page.locator(sem(SemanticsIds.confirmAccept)),
      (req) => req.method() === 'DELETE' && req.url().includes('/artwork'),
    );
  }

  /// Bring a row into the window, so the cover it draws is one the page
  /// holds.
  async intoView(row: Locator): Promise<void> {
    await wheelIntoReach(this.ctx.page, row);
  }

  /// The page's event socket through a route the handle holds. Asked for
  /// before the page loads: the socket opens during boot. A routed socket
  /// is still the browser's own, and what the server says on it reaches
  /// the page untouched.
  async liveSocket(): Promise<LiveSocket> {
    let spoke = false;
    await this.ctx.page.routeWebSocket(
      (url) => url.pathname === '/api/v1/ws',
      (ws) => {
        spoke = false;
        const server = ws.connectToServer();
        ws.onMessage((message) => {
          spoke = true;
          server.send(message);
        });
        server.onMessage((message) => ws.send(message));
      },
    );
    return {
      subscribed: () => expect.poll(() => spoke, { timeout: T.nav }).toBe(true),
    };
  }

  /// Starts hearing what the page is given for entity `pid`'s cover.
  /// Armed before the change, so a request made before the test learns
  /// the new version is still heard.
  coversAsked(pid: string): CoversAsked {
    const path = `/api/v1/items/${pid}/art`;
    const given = new Map<string, Promise<Buffer>>();
    this.ctx.page.on('response', (response: Response) => {
      const url = new URL(response.url());
      const v = url.searchParams.get('v');
      if (url.pathname !== path || v === null || response.status() !== 200 || given.has(v)) return;
      const body = response.body();
      // Read only by the version a test waits on.
      body.catch(() => {});
      given.set(v, body);
    });
    return {
      under: async (version) => {
        await expect
          .poll(() => given.has(version), {
            message: `the page should ask for the cover under version ${version}`,
            timeout: T.nav + afresh,
          })
          .toBe(true);
        return given.get(version)!;
      },
    };
  }

  /// Closes the page as a visitor closes the tab: the browser context,
  /// and what the page kept in its storage, stay.
  async leave(): Promise<void> {
    await this.ctx.page.close();
  }
}
