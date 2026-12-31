import { test, expect } from './fixtures';
import { T } from './driver';
import type { App } from './driver';
import { SemanticsIds } from './semantics-ids';

// The music domain over the real stack: the hub's ways in, an index in
// another order with the alphabet rail beside the A-to-Z one alone, a
// bucket opening its own shareable location, and the search screen
// answering a query typed into the real field.

test('the music hub opens an index, and a bucket is its own location', async ({ app }) => {
  await app.nav.to('music');
  await app.nav.expectAt('music');

  await app.music.openIndex('artists');
  await app.nav.expectAt('artists');

  // Artists lead A to Z, which is the only order the rail is honest
  // over, so it is drawn beside them.
  await expect(app.music.rail()).toBeVisible();

  // Opening a bucket puts it in the address bar as an entity pid: the
  // whole point of a location is that a stranger can open it.
  await app.music.openBucket(0);
  expect(app.nav.location()).toMatch(/\/music\/artists\/ar-/);
  const shared = app.nav.location();

  // And a reload lands back on the same list, which is what a shared
  // link has to do: nothing here rides an in-memory payload.
  await app.nav.open(shared, app.music.entry(0));
  expect(app.nav.location()).toBe(shared);
});

test('an order of its own swaps the index and drops the rail', async ({ app, page }) => {
  await app.nav.enter('artists');
  await expect(app.music.rail()).toBeVisible();

  const sorted: string[] = [];
  page.on('request', (r) => {
    if (r.url().includes('/library/facets')) sorted.push(r.url());
  });

  // Each order is a listing of its own with its own cursor space, and the
  // rail goes with A to Z: in any other the letters are scattered down the
  // list.
  await app.music.sortBy('artists', 'count');
  await expect(app.music.rail()).toHaveCount(0);
  await expect
    .poll(() => sorted.some((u) => u.includes('sort=count')), {
      message: 'the choice should ask the server for the other order',
    })
    .toBeTruthy();

  // The account keeps it, so the list opens in it from a cold start.
  await expect
    .poll(async () => (await app.api.get('/users/me/prefs')).listOrders?.artists, {
      message: 'the choice should be kept on the account',
      timeout: T.fetch,
    })
    .toBe('count');
  const order = app.music.control(SemanticsIds.listSort('artists'));
  await app.nav.open('/music/artists', order);
  await expect(order).toHaveAccessibleName(/Most tracks/);
  await expect(app.music.rail()).toHaveCount(0);
});

const searchJourney = async ({ app }: { app: App }) => {
  await app.nav.enter('home');

  // The sidebar header is where the layout system puts search at this
  // width, and it is a real field: Enter opens the screen and the caret
  // stays put, where the launcher it replaces opened a screen and
  // abandoned the field the cursor was already in - and where focusing
  // it, for a while after that, carried a visitor off whatever they were
  // reading. One field throughout, because the screen draws none of its
  // own while this one is showing.
  await app.search.open();
  await app.nav.expectAt('search');
  await expect(app.search.field()).toHaveCount(1);

  await app.search.run('Alpha', 'tracks');

  // A filter chip narrows to the groups it covers; audiobooks cover none
  // of a music-only fixture library, and the screen says so rather than
  // showing an empty page with hits behind it.
  await app.search.narrowTo('books');
  await expect(app.search.emptyState()).toBeVisible();
  await app.search.narrowTo('all');

  // A track hit is a thing to play, not a place to go.
  await app.search.play('tracks', 0);
};

test('search answers a typed query and opens what it finds', searchJourney);

// The same query typed after the tree was turned on late, as a screen
// reader does on a page that booted without it.
test.describe('with the tree turned on late, as a screen reader does', () => {
  test.use({ semantics: 'reader' });
  test.skip(({ browserName }) => browserName !== 'chromium', 'the late switch is covered in Chromium');

  test('search answers a typed query and opens what it finds', searchJourney);
});

test('playlists is reachable from the music section at sidebar width', async ({ app }) => {
  await app.nav.enter('home');

  // The section is closed until it holds where you are, so this is the
  // journey the move cost: one disclosure, then the row - which is what
  // nav.to('playlists') is.
  await app.nav.to('playlists');
  await app.nav.expectAt('playlists');
});
