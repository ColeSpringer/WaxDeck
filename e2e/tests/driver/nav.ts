// Where the app's screens are, and how you know you arrived.
//
// This table is the reason a shell rebuild stops breaking a dozen
// unrelated specs. It used to be that every spec that wanted the
// playlists screen knew the way there - open the Music disclosure, click
// the row - so moving playlists under a section, or renaming a
// destination, edited eleven files. Now the route is written once and a
// spec says where it wants to be.
//
// **Arriving by URL is the default.** `enter(dest)` is a cold load of
// the destination's own path, which the server's SPA fallback answers
// since locations moved into the path. With the session planted as a
// cookie, that costs one app boot - less than a boot plus a login plus
// a walk through the chrome, which is what every spec used to pay. What
// it also does is stop nine specs from asserting the sidebar's structure
// by accident.
//
// `to(dest)` is the walk through the chrome, for the specs where
// navigation itself is the subject, and `driver-smoke.spec.ts` walks
// every entry that way - so the chrome coverage the enter-default takes
// out of the other specs is concentrated in one test whose failure says
// "dest playlists is unreachable" instead of nine specs failing nine
// different ways.

import { expect, Locator, Page } from '@playwright/test';
import { SemanticsIds, sem } from '../semantics-ids';
import { isReader, turnOnSemantics } from '../support/automation';
import { T } from './budgets';
import {
  clickOnceThrough,
  clickThrough,
  openMenu,
  pressTwice,
  submitThrough,
} from './gestures';

/// After every document the driver loads. A screen reader's page
/// (`semantics: 'reader'`) holds no tree until its reader turns it on,
/// so that happens here, before anything looks for a control.
export async function loaded(page: Page): Promise<void> {
  if (isReader(page)) await turnOnSemantics(page);
}

/// A destination: the location a stranger can open, the control that
/// proves the screen is up, and - when the chrome can reach it - the
/// walk that gets there.
///
/// `arrival` must be something ONLY this screen draws. The hazard is
/// real and has bitten: episode rows appear on the podcasts hub's
/// shelves as well as on a show screen, so gating arrival on a row let a
/// navigation step "succeed" without navigating.
export interface Dest {
  readonly path: string;
  readonly arrival: (page: Page) => Locator;
  /// The chrome walk. Absent for a location with no way in from the nav
  /// rail - a pushed screen, or one reached from another screen's own
  /// control.
  readonly walk?: (page: Page) => Promise<void>;
  /// Why the chrome walk needs more than a signed-in account. A row the
  /// sidebar hides until the account has something behind it cannot be
  /// walked to by a test with a fresh account, and driver-smoke says so
  /// out loud rather than quietly covering one destination less.
  readonly walkNeeds?: string;
}

const at = (id: string) => (page: Page) => page.locator(sem(id));

/// Clicks a nav-rail destination and waits for the screen behind it.
const railTo = (destination: string, arrival: (page: Page) => Locator) =>
  async (page: Page) => {
    await clickThrough(
      page.locator(sem(SemanticsIds.navDestination(destination))),
      arrival(page),
    );
  };

/// A section of the admin console, reached the way a person reaches it:
/// the console first, then its own section list. The console is a rail
/// row like any other now - it was behind a Curation disclosure, and
/// this walk opened it first.
const adminSection = (name: string, path: string, marker: string): Dest => ({
  path,
  arrival: at(marker),
  walk: async (page: Page) => {
    await clickThrough(
      page.locator(sem(SemanticsIds.navDestination('admin'))),
      page.locator(sem(SemanticsIds.adminSection(name))),
    );
    await clickThrough(
      page.locator(sem(SemanticsIds.adminSection(name))),
      page.locator(sem(marker)),
    );
  },
});

export const DEST = {
  home: {
    path: '/',
    arrival: at(SemanticsIds.homeScreen),
    walk: railTo('home', at(SemanticsIds.homeScreen)),
  },
  search: {
    path: '/search',
    arrival: (page) => page.locator(sem(SemanticsIds.searchFilter('all'))),
    walk: async (page) => {
      // Search is a field in the sidebar header at this width, not a
      // rail destination, and Enter is what opens the screen: the caret
      // landing in it leaves you where you are, which is the whole
      // reason it is a field and not a launcher.
      await submitThrough(
        page,
        page.locator(sem(SemanticsIds.searchField)),
        page.locator(sem(SemanticsIds.searchFilter('all'))),
      );
    },
  },
  music: {
    path: '/music',
    arrival: (page) => page.locator(sem(SemanticsIds.musicTile('artists'))),
    walk: railTo('music', (page) => page.locator(sem(SemanticsIds.musicTile('artists')))),
  },
  tracks: {
    path: '/music/tracks',
    arrival: at(SemanticsIds.listingShuffle),
    walk: async (page) => {
      await clickThrough(
        page.locator(sem(SemanticsIds.navDestination('music'))),
        page.locator(sem(SemanticsIds.musicTile('tracks'))),
      );
      await clickThrough(
        page.locator(sem(SemanticsIds.musicTile('tracks'))),
        page.locator(sem(SemanticsIds.listingShuffle)),
      );
    },
  },
  artists: {
    path: '/music/artists',
    arrival: at(SemanticsIds.listSort('artists')),
    walk: async (page) => {
      await clickThrough(
        page.locator(sem(SemanticsIds.navDestination('music'))),
        page.locator(sem(SemanticsIds.musicTile('artists'))),
      );
      await clickThrough(
        page.locator(sem(SemanticsIds.musicTile('artists'))),
        page.locator(sem(SemanticsIds.listSort('artists'))),
      );
    },
  },
  albums: {
    path: '/music/albums',
    arrival: at(SemanticsIds.listSort('albums')),
    walk: async (page) => {
      await clickThrough(
        page.locator(sem(SemanticsIds.navDestination('music'))),
        page.locator(sem(SemanticsIds.musicTile('albums'))),
      );
      await clickThrough(
        page.locator(sem(SemanticsIds.musicTile('albums'))),
        page.locator(sem(SemanticsIds.listSort('albums'))),
      );
    },
  },
  playlists: {
    path: '/playlists',
    arrival: at(SemanticsIds.playlistAdd),
    walk: async (page) => {
      // Playlists lives under the Music hub in a section that stays
      // closed until it holds where you are, so the disclosure comes
      // first. clickThrough makes that idempotent.
      await clickThrough(
        page.locator(sem(SemanticsIds.navDisclose('music'))),
        page.locator(sem(SemanticsIds.navDestination('playlists'))),
      );
      await clickThrough(
        page.locator(sem(SemanticsIds.navDestination('playlists'))),
        page.locator(sem(SemanticsIds.playlistAdd)),
      );
    },
  },
  podcasts: {
    path: '/podcasts',
    arrival: at(SemanticsIds.podcastAdd),
    walk: railTo('podcasts', at(SemanticsIds.podcastAdd)),
  },
  books: {
    path: '/books',
    arrival: at(SemanticsIds.booksHub),
    walk: railTo('books', at(SemanticsIds.booksHub)),
  },
  radio: {
    path: '/radio',
    arrival: at(SemanticsIds.radioHub),
    walk: railTo('radio', at(SemanticsIds.radioHub)),
  },
  // Declared under the hub, so a stranger opening the link gets the dial
  // underneath it. Its walk is the hub's own row rather than the rail.
  radioSaved: {
    path: '/radio/saved',
    arrival: at(SemanticsIds.radioSaved),
    walk: async (page) => {
      await page.goto('/radio');
      await loaded(page);
      await at(SemanticsIds.radioHub)(page).waitFor({ timeout: T.nav });
      await page.locator(sem(SemanticsIds.radioSavedOpen)).click();
      await at(SemanticsIds.radioSaved)(page).waitFor({ timeout: T.nav });
    },
  },
  downloads: {
    path: '/downloads',
    arrival: at(SemanticsIds.downloadsScreen),
    walk: railTo('downloads', at(SemanticsIds.downloadsScreen)),
    walkNeeds: 'the sidebar hides Downloads until the account has one',
  },
  stats: {
    path: '/stats',
    // The range chips, at the top of the screen. Not the listen-log door
    // further down: Flutter publishes a semantics node for what is laid
    // out, so a control below the fold is not there to wait for.
    arrival: (page) => page.locator(sem(SemanticsIds.statsRange('30d'))),
    walk: railTo('stats', (page) => page.locator(sem(SemanticsIds.statsRange('30d')))),
  },
  queue: {
    path: '/queue',
    arrival: at(SemanticsIds.queueScreen),
  },
  settings: {
    path: '/settings',
    arrival: at(SemanticsIds.settingsScreen),
    walk: railTo('settings', at(SemanticsIds.settingsScreen)),
  },
  notifications: {
    path: '/notifications',
    arrival: at(SemanticsIds.notificationsScreen),
    walk: railTo('notifications', at(SemanticsIds.notificationsScreen)),
  },
  // Where background work is followed. A rail row for any account that
  // may upload, which the specs' administrator may.
  tasks: {
    path: '/tasks',
    arrival: at(SemanticsIds.tasksScreen),
    walk: railTo('tasks', at(SemanticsIds.tasksScreen)),
  },
  uploads: {
    path: '/uploads',
    arrival: at(SemanticsIds.uploadsScreen),
    // No rail row any more: adding audio is the + control on the screen
    // you are already on, and the sessions list behind it is reached
    // from a notification about an upload and from a review entry's
    // origin line. notifications.spec.ts walks the first of those.
    walkNeeds: 'no chrome row; reached from a notification row or a review entry',
  },
  admin: {
    path: '/admin',
    arrival: at(SemanticsIds.adminConsole),
    walk: railTo('admin', at(SemanticsIds.adminConsole)),
  },
  // Its own destination rather than a console section: it is the surface
  // an administrator opens daily, and an uploader has their own half of
  // it. One door now, so this is the whole of its coverage.
  review: {
    path: '/review',
    arrival: at(SemanticsIds.adminReview),
    walk: railTo('review', at(SemanticsIds.adminReview)),
  },
  // The console's own sections. Their walk is the console's section
  // list rather than the nav rail, so it goes through /admin first -
  // which is also what a person does.
  adminPeople: adminSection('people', '/admin/people', SemanticsIds.adminPeople),
  adminShares: adminSection('shares', '/admin/shares', SemanticsIds.adminShares),
  adminLibraries: adminSection('libraries', '/admin/libraries', SemanticsIds.adminLibraries),
  adminSettings: adminSection('settings', '/admin/settings', SemanticsIds.adminSettingsSection),
  adminAudit: adminSection('audit', '/admin/audit', SemanticsIds.adminAudit),
  adminTrash: adminSection('trash', '/admin/trash', SemanticsIds.adminTrash),
  adminBackups: adminSection('backups', '/admin/backups', SemanticsIds.adminBackups),
  adminSchedules: adminSection('schedules', '/admin/schedules', SemanticsIds.adminSchedules),
  adminGenres: adminSection('genres', '/admin/genres', SemanticsIds.adminGenres),
  adminOrganize: adminSection('organize', '/admin/organize', SemanticsIds.adminOrganize),
  health: adminSection('health', '/admin/health', SemanticsIds.adminHealth),
} satisfies Record<string, Dest>;

export type Destination = keyof typeof DEST;

export class Nav {
  constructor(private readonly page: Page) {}

  /// Open a destination cold, by its own location. The default way into
  /// a spec: one boot, no assumptions about the chrome.
  ///
  /// `within` budgets the screen once the app is up, not the boot: a cold
  /// load is a wasm boot, which a busy machine stretches past the step
  /// tier on its own, so the boot keeps the nav tier. Up is the engine's
  /// semantics host holding a node, which every drawn frame publishes
  /// whatever page it drew, the router's not-found page included. A
  /// location the server refuses never boots the app at all, so it fails
  /// here by name instead of being waited out on the nav tier.
  async enter(dest: Destination, options: { within?: number } = {}): Promise<void> {
    const entry: Dest = DEST[dest];
    const served = await this.page.goto(entry.path);
    if (served !== null && served.status() >= 400) {
      throw new Error(`${entry.path} answered ${served.status()}, not the app`);
    }
    await loaded(this.page);
    const arrival = entry.arrival(this.page);
    if (options.within !== undefined) {
      await this.page
        .locator('flt-semantics-host flt-semantics')
        .first()
        .waitFor({ state: 'attached', timeout: T.nav });
    }
    await arrival.waitFor({ timeout: options.within ?? T.nav });
  }

  /// Walk there through the app's own chrome. For the specs where
  /// getting there IS the assertion - and for driver-smoke, which walks
  /// the whole table.
  async to(dest: Destination, options: { within?: number } = {}): Promise<void> {
    const entry: Dest = DEST[dest];
    if (entry.walk === undefined) {
      throw new Error(
        `dest ${dest} has no chrome walk; it is reached from a screen, ` +
          `not from the nav - use enter('${dest}') or the surface that opens it`,
      );
    }
    await this.ensureChrome();
    await entry.walk(this.page);
    await entry.arrival(this.page).waitFor({ timeout: options.within ?? T.nav });
  }

  /// The player, the queue, the visualizer and car mode are pushed over
  /// the shell, and while one is up the chrome's handles are gone from
  /// the semantics tree entirely - so a walk from there spends its whole
  /// budget finding nothing. Leaves whatever is on top, if anything is.
  ///
  /// Also boots the app when nothing has opened it yet. A test whose
  /// first action is a walk has a page still sitting on about:blank,
  /// where there is no chrome to leave and no destination to click, and
  /// the failure it produces - a nav row that never appears - reads as a
  /// missing control rather than as a missing page.
  async ensureChrome(): Promise<void> {
    // Anything that is not an http(s) document is a page nothing has
    // opened yet - about:blank, in practice. Matched on the prefix
    // rather than on `protocol === 'http:'`, because WAXDECK_BASE_URL
    // may well be https (a local TLS proxy, a staging box) and that
    // spelling would send every walk back to home.
    if (!this.page.url().startsWith('http')) {
      await this.enter('home');
      return;
    }
    const back = this.page.locator(sem(SemanticsIds.playerBack));
    if (await back.isVisible().catch(() => false)) {
      await clickThrough(back, this.page.locator(sem(SemanticsIds.navRegion)));
      return;
    }
    const close = this.page.locator(sem(SemanticsIds.panelClose));
    if (await close.isVisible().catch(() => false)) {
      await clickThrough(close, this.page.locator(sem(SemanticsIds.navRegion)));
    }
  }

  /// Open the account menu in the chrome.
  ///
  /// Settled on the sign-out verb, which is the one entry the menu
  /// always carries. What else is in it depends on the width: below rail
  /// width the menu is the only route to the destinations that are not
  /// domains, so Settings and the listening stats appear in it - under
  /// their own destination identifiers, not under an account-action one.
  /// Waiting for `nav-account-settings` would be waiting for a node the
  /// app has never published.
  /// `chooseFromMenu` with no row to choose: opening is all this does,
  /// and the caller picks. `clickThrough` is wrong for a menu - it
  /// re-clicks its trigger while it waits, and on a retry that click
  /// lands on the modal barrier and closes what the last attempt opened.
  async accountMenu(): Promise<void> {
    await this.ensureChrome();
    await openMenu(
      this.page.locator(sem(SemanticsIds.navAccount)),
      this.page.locator(sem(SemanticsIds.navAccountAction('signOut'))),
    );
  }

  /// Assert where the app says it is. The `page` a spec holds is
  /// narrowed and cannot satisfy `expect(page).toHaveURL`, which is
  /// deliberate: a URL assertion belongs to the route table, so that a
  /// path that moves is one edit here.
  async expectAt(dest: Destination): Promise<void> {
    const { path } = DEST[dest];
    await expect
      .poll(() => new URL(this.page.url()).pathname, {
        timeout: T.assert,
        message: `the address bar should read ${path}`,
      })
      .toBe(path);
  }

  /// The location the app is showing, for a spec that captures a
  /// shareable link and opens it again.
  location(): string {
    return this.page.url();
  }

  /// The browser's own Back button, and what should be behind it.
  ///
  /// Worth driving rather than approximating with another `enter`: what
  /// it tests is that the app put an entry on the history stack at all.
  /// A router that pushed where it should have gone leaves Back landing
  /// on the page before the app - which unloads the SPA, and which a
  /// re-entry can never notice.
  async back(
    arriveAt: Destination | Locator,
    options: { within?: number } = {},
  ): Promise<void> {
    await this.page.goBack();
    await this.arrival(arriveAt).waitFor({ timeout: options.within ?? T.nav });
  }

  /// The browser's own Back button where it should leave the app: done
  /// once the tab shows a page of another origin than [origin].
  async backOutOf(origin: string): Promise<void> {
    await this.page.goBack();
    await expect
      .poll(() => new URL(this.page.url()).origin, {
        timeout: T.nav,
        message: 'the page before the app',
      })
      .not.toBe(origin);
  }

  /// The browser's own Forward button, and what should be ahead of it.
  async forward(
    arriveAt: Destination | Locator,
    options: { within?: number } = {},
  ): Promise<void> {
    await this.page.goForward();
    await this.arrival(arriveAt).waitFor({ timeout: options.within ?? T.nav });
  }

  /// The leading arrow of the screen on top, pressed once, and where it
  /// should return. Never pressed again: an arrow dead on its first press
  /// is what the navigation specs look for, and a second would hide it.
  async arrow(arriveAt: Destination | Locator): Promise<void> {
    await clickOnceThrough(
      this.page.locator(sem(SemanticsIds.navBack)).first(),
      this.arrival(arriveAt),
    );
  }

  /// A nav-rail destination tapped from wherever the app is, for a tap
  /// that lands somewhere other than the destination's own arrival: a
  /// domain's tab restores the place it was left at.
  async tab(destination: string, arriveAt: Destination | Locator): Promise<void> {
    await clickThrough(
      this.page.locator(sem(SemanticsIds.navDestination(destination))),
      this.arrival(arriveAt),
    );
  }

  /// The leading arrow pressed twice, [apartMs] apart, by raw presses
  /// that neither retry nor wait in between.
  async arrowTwice(apartMs: number): Promise<void> {
    await pressTwice(this.page, this.page.locator(sem(SemanticsIds.navBack)).first(), apartMs);
  }

  /// Marks the document on screen, so [sameDocument] can tell a step out
  /// of the app, or a reload, from a move inside it.
  async markDocument(): Promise<void> {
    await this.page.evaluate(() => {
      (window as unknown as { waxMarked?: boolean }).waxMarked = true;
    });
  }

  /// Whether the document [markDocument] marked is still the one showing.
  async sameDocument(): Promise<boolean> {
    return this.page
      .evaluate(() => (window as unknown as { waxMarked?: boolean }).waxMarked === true)
      .catch(() => false);
  }

  /// Where the address bar comes to rest: read until it has held one
  /// location for a second.
  async settled(): Promise<URL> {
    let last = '';
    let since = Date.now();
    await expect
      .poll(
        () => {
          const now = this.page.url();
          if (now !== last) {
            last = now;
            since = Date.now();
          }
          return Date.now() - since >= 1_000;
        },
        { timeout: T.nav, intervals: [50], message: 'the address bar should come to rest' },
      )
      .toBe(true);
    return new URL(last);
  }

  /// [settled], asserted with the screen. For a move whose fault would be
  /// a second step after the first has landed, which an [expectAt]
  /// polled in between would pass.
  async settledAt(dest: Destination): Promise<void> {
    const { path } = DEST[dest];
    expect((await this.settled()).pathname, `the address bar should rest at ${path}`).toBe(path);
    await this.arrival(dest).waitFor({ timeout: T.step });
  }

  private arrival(arriveAt: Destination | Locator): Locator {
    return typeof arriveAt === 'string' ? DEST[arriveAt].arrival(this.page) : arriveAt;
  }

  /// Re-open the current location cold. A real page load since
  /// locations moved into the path, which is exactly what makes it a
  /// test of whether the location is self-sufficient.
  ///
  /// Waits for the chrome unless told what else to wait for, because a
  /// reload that returns the moment `page.reload()` resolves hands the
  /// caller a page that has not booted Flutter yet - and the assertion
  /// after it then spends the assert tier covering a wasm boot that
  /// wants the nav tier.
  async reload(arriveAt?: Destination | Locator): Promise<void> {
    await this.page.reload();
    await loaded(this.page);
    const arrival =
      arriveAt === undefined
        ? this.page.locator(sem(SemanticsIds.navRegion))
        : typeof arriveAt === 'string'
          ? DEST[arriveAt].arrival(this.page)
          : arriveAt;
    await arrival.waitFor({ timeout: T.nav });
  }

  /// Open an arbitrary location the app itself minted - a shared link, a
  /// deep link into an entity. `arrival` is what proves it landed.
  async open(location: string, arrival: Locator): Promise<void> {
    await this.page.goto(location);
    await loaded(this.page);
    await arrival.waitFor({ timeout: T.nav });
  }
}
