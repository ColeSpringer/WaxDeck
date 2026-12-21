import { test, expect } from './fixtures';
import { T } from './driver';

// Prose rebuilt across the browser-menu switch. The app turns the
// browser's own context menu off while the pointer is over anything with
// a menu of its own, prose included, and a selection area builds a
// different subtree while that menu is on. Until Flutter 3.50 an area
// rebuilt across the switch lost its selection state and threw on the
// next one, blanking what it was in. A VM test cannot see any of this:
// the switch exists only in a browser.
const NAME = 'Prose rebuild';
const RENAMED = 'Prose rebuild, renamed';
const EMPTY = 'Nothing in here';

test('prose rebuilt while the browser menu switches neither throws nor blanks', async ({
  app,
  page,
}) => {
  const problems: string[] = [];
  page.on('console', (message) => {
    // A plain playlist answers 404 for the mirror source it does not have;
    // a failed request is not a throw.
    if (message.type() === 'error' && !message.text().startsWith('Failed to load resource')) {
      problems.push(message.text().slice(0, 300));
    }
  });
  page.on('pageerror', (error) => problems.push(`pageerror: ${error.message.slice(0, 300)}`));

  // An empty playlist's state is prose; one-line help is plain text and
  // holds no menu. The rename below runs an even number of times, so a
  // reused stack finds the playlist under its name again.
  const pid = await app.seed.playlistNamed(NAME);
  await app.nav.enter('playlists');
  const prose = app.playlists.text(EMPTY, { exact: true });
  await app.playlists.openShowing(pid, prose);
  await expect(prose).toBeVisible();

  // A rename made elsewhere rebuilds the screen the prose is on, wherever
  // the pointer rests: the change reaches this page over the live stream.
  let renamed = false;
  const rebuild = async () => {
    renamed = !renamed;
    const name = renamed ? RENAMED : NAME;
    await app.api.patch('/playlists/{pid}', { path: { pid }, data: { name } });
    await expect(app.playlists.text(name, { exact: true })).toBeVisible({ timeout: T.assert });
  };
  const menuHeld = (held: boolean) =>
    expect.poll(() => app.shell.browserMenuHeld(), { timeout: T.step }).toBe(held);

  for (let round = 0; round < 3; round++) {
    await app.shell.pointAt(prose);
    await menuHeld(true);
    await rebuild();
    await app.shell.pointAway();
    await menuHeld(false);
    await rebuild();
  }
  // And a switch each way after the last rebuild.
  await app.shell.pointAt(prose);
  await menuHeld(true);
  await app.shell.pointAway();
  await menuHeld(false);

  await expect(prose, 'the prose is still drawn').toBeVisible();
  expect(problems, 'nothing threw').toEqual([]);
});
