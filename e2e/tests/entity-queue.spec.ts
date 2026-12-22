import type { Request } from '@playwright/test';
import { test, expect } from './fixtures';
import { App, T, clickThrough, clickUntilRequested, wheelIntoReach, wheelIntoView } from './driver';
import { SemanticsIds } from './semantics-ids';
import { MediaTraffic } from './support/media';

// The entity screens and the queue surface over the real stack: an
// artist bucket opening the artist rather than a filtered list, an
// album playing from a row, and the queue answering the player's
// control with something that can be reordered and cleared.

test('an album is its own location, and playing a row queues the album', async ({
  app,
}) => {
  await app.nav.enter('albums');
  await app.music.openEntity(0);

  // The album's own pid in the address bar: an entity screen, not a
  // filtered listing, at the location the index already handed over.
  const shared = app.nav.location();
  expect(shared).toMatch(/\/music\/albums\/al-/);

  // And a reload lands back on it, which is what makes it a link.
  await app.nav.reload(app.music.entityPlay());
  expect(app.nav.location()).toBe(shared);

  // Shuffle is the first one in the app, and it starts playback rather
  // than only setting a toggle.
  await app.music.playEntity('shuffle');
});

test('an album row wears its play count, and the row menu opens the facts', async ({
  app,
}) => {
  await app.nav.enter('albums');
  await app.music.openEntity(0);

  // Every track on the release counted once, not just the one this
  // asserts: the screen orders by disc and track number while the
  // catalog answers in its own stable order, so seeding the whole
  // album is what makes the first row's number knowable from here.
  const albumPid = app.nav.location().split('/').pop() ?? '';
  const page = await app.api.get('/library/items', {
    query: { facet: 'album', facetKey: albumPid.slice(3), limit: 100 },
  });
  const tracks = page.items ?? [];
  expect(tracks.length).toBeGreaterThan(0);
  // And the track the artist's own page leads its tracks with, which is
  // the first one that is not a book in the artist's listing - the same
  // read the page makes - so the artist page's first row has a count
  // too. Catalog state: whichever track that is, it is there.
  const artistPid = tracks[0].artistPid;
  expect(artistPid, 'the album names its artist').toBeTruthy();
  const byArtist = await app.api.get('/library/items', {
    query: { facet: 'artist', facetKey: artistPid!.slice(3), limit: 100 },
  });
  const leading = (byArtist.items ?? []).find((item) => item.mediaType !== 'audiobook');
  expect(leading, 'the artist has a track').toBeTruthy();
  const heard = new Map([...tracks, leading!].map((track) => [track.pid, track.durationMs]));
  await app.api.post('/listens', {
    data: {
      // Keyed on the track's own pid, not on where it sat in this
      // listing: ingest dedupes on the session id, accounts outlive a
      // run, and an album whose stable order moved under a re-scan
      // would then have one row's listen dropped as a duplicate of
      // another row's.
      sessions: [...heard].map(([pid, durationMs]) => ({
        sessionId: `facts-${pid}`,
        pid,
        startedAt: new Date().toISOString(),
        msPlayed: durationMs,
        finished: true,
        source: 'live' as const,
      })),
    },
  });

  // The count rides the row beside the running time. What the node
  // carries is the spoken form rather than the drawn digit: a bare
  // number read aloud says nothing, so the count is a sentence to the
  // accessibility tree and the suite reads what a listener would hear.
  await app.nav.reload(app.music.entityShuffle());
  await expect(app.music.trackPlays(0)).toHaveText('played once');

  // And the same count again in the sheet the row's menu opens, which
  // is where the rest of what the catalog holds about a track lives.
  await app.music.openTrackFacts(0);
  await expect(app.music.control(SemanticsIds.itemFactsRow('plays'))).toContainText('1');

  // The artist's page draws the same count on its tracks: one treatment
  // wherever a track is listed. Its tracks sit under the releases, so a
  // short window may need a wheel to draw the first of them. The page
  // asks for their play states from the frame that builds their rows, so
  // once that read is answered a first row missing from the tree is one
  // below the fold, and a present one draws its count from the answer.
  const isTrackPlays = (r: Request) =>
    r.method() === 'POST' &&
    r.url().endsWith('/play-states') &&
    (r.postData() ?? '').includes(leading!.pid);
  const answered = app.page.waitForResponse((r) => isTrackPlays(r.request()), { timeout: T.nav });
  await app.nav.open(`/music/artists/${artistPid}`, app.music.entityShuffle());
  await answered;
  const artistPlays = app.music.trackPlays(0);
  if ((await app.music.entry(0).count()) === 0) await wheelIntoView(app.page, artistPlays);
  await expect(artistPlays).toHaveText('played once');
});

test('an artist bucket opens the artist, not a filtered list', async ({ app }) => {
  await app.nav.enter('artists');
  await app.music.openEntity(0);

  // The entity's own pid, and the entity's own screen behind it: the
  // header's verbs are what a listing at this location never had.
  expect(app.nav.location()).toMatch(/\/music\/artists\/ar-/);
  await expect(app.music.entityPlay()).toBeVisible();
  // A music artist's play is live; an author-only bucket in the first
  // slot would turn it off.
  await expect(app.music.entityPlay()).toBeEnabled();

  // The artist page is music, so an author with only books has nothing
  // on it: no books shelf under a Music title, and the verbs off. Exact,
  // because the empty state's door names their audiobooks.
  const book = await app.seed.book('The Fixture Book');
  const detail = await app.api.get('/books/{pid}', { path: { pid: book.pid } });
  const author = detail.authorPid;
  expect(author, 'the fixture book names its author').toBeTruthy();
  await app.nav.open(`/music/artists/${author}`, app.music.entityPlay());
  await expect(app.music.text('Nothing by this artist')).toBeVisible();
  await expect(app.music.text('Audiobooks', { exact: true })).toHaveCount(0);
  await expect(app.music.entityPlay()).toBeDisabled();

  // The empty state's door opens their books under Books.
  const door = app.music.control(SemanticsIds.entityAuthorBooks);
  await expect(door).toBeVisible();
  await clickThrough(door, app.books.authorPage(author!));
  await wheelIntoReach(app.page, app.books.card(book.pid));
  await expect(app.books.card(book.pid)).toBeVisible();
});

test('the queue is a place, and it reorders and clears', async ({ app }) => {
  // Something to queue: an album played from its first row, then
  // stopped. The fixture tracks are seconds long, so a clock left
  // running retires the up-next rows one by one and empties the running
  // order before the surface below has been read at all.
  await app.nav.enter('albums');
  await app.music.openBucket(0);
  await app.music.playEntry(0);
  await app.player.pause();

  await app.queue.openFromPlayer();

  // It names where the queue came from, and what follows the current
  // entry can be dragged.
  await expect(app.queue.text(/Playing from /)).toBeVisible();
  await expect(app.queue.dragHandles()).not.toHaveCount(0);

  // Clearing empties it, and the surface says so rather than going
  // blank. Exact, not "fewer than before": the queue belongs to this
  // test's own account and nothing else is writing to it.
  await app.queue.clear().click();
  await expect(app.queue.text('Nothing queued')).toBeVisible();

  // And the location resolves for anyone who types it. Cold, on the web
  // build, that is an empty queue: the queue persists to the local
  // mirror and the web build has none, so a launch there offers the
  // server's last session to resume rather than restoring a queue. The
  // surface says so instead of going blank, which is the assertion.
  await app.nav.enter('queue');
  await expect(app.queue.text('Nothing queued')).toBeVisible();
});

// The other half of the open pair: picking a row up on a
// listing and dropping it on the panel. Pointer only by decision, so
// this is a coordinate drag with no semantics node to click instead -
// quarantine-eligible if a synthetic drag turns out to flake, and
// covered by widget tests either way.
test('a listing row can be dragged into the queue panel', async ({ app }) => {
  // Something playing, so the panel has a queue in it and the drop is
  // an append rather than the start of a session - and then stopped,
  // because the count below is exact. The fixture tracks are seconds
  // long, so a running clock retires the up-next rows faster than a
  // drag can add one, and the snapshot this counts against goes stale
  // while the gesture is still moving.
  await app.nav.enter('albums');
  await app.music.openBucket(0);
  await app.music.playEntry(0);
  await app.player.pause();

  // Down from the player and across in-app, never by URL: a cold load
  // restarts the web app, which reduces live playback to the deck
  // bar's resume offer - and an offer has no queue control to open the
  // panel with. Collapsing restores the chrome the pushed player was
  // covering.
  await app.player.collapse(app.queue.deckBar());
  await app.nav.to('tracks');
  await app.queue.openPanel();

  const before = await app.queue.dragHandles().count();
  await app.queue.dragOntoPanel(app.music.anyItem());

  // One more row after the current entry, and the panel says what it
  // took. The queue is client-local, so this is this browser's own
  // count and needs no serialization against the shared server.
  await expect(app.queue.text(/Added .* to the queue/)).toBeVisible();
  await expect(app.queue.dragHandles()).toHaveCount(before + 1);
});

test('a set of up-next rows can be picked, moved, and dropped', async ({
  app,
}) => {
  // The queue is client-local, so this needs no serialization against
  // the shared server: what it picks belongs to this browser.
  await app.nav.enter('albums');
  await app.music.openBucket(0);
  await app.music.playEntry(0);
  // Paused before anything is counted: this is about what a selection
  // does to a queue, and the fixture tracks are seconds long, so a
  // running clock drains the up-next rows out from under the assertions
  // while they are being made.
  await app.player.pause();
  await app.queue.openFromPlayer();

  const handles = app.queue.dragHandles();
  await expect(handles).not.toHaveCount(0);
  const upNext = await handles.count();
  // Nothing picked means no mode: an empty set is not a selection.
  await expect(app.queue.selectBoxes()).toHaveCount(0);
  await expect(app.queue.selectionRemove()).toHaveCount(0);

  // A long press on an up-next row starts one, and every up-next row
  // joins in - the current entry and the history stay out of scope.
  const first = await app.queue.firstUpNextId();
  await app.queue.pick(first);
  await expect(app.queue.selectBoxes()).toHaveCount(upNext);
  await expect(app.queue.text('1 selected')).toBeVisible();

  // The set's verbs act on the whole of it in one go. Move to top is
  // the one worth driving here: it is the reorder a selection exists
  // for, and the row it moves is still there afterwards.
  await app.queue.selectionTop().click();
  await expect(app.queue.entry(first)).toBeVisible();
  await expect(app.queue.text('1 selected')).toBeVisible();

  // Removing takes the set and ends the mode.
  await app.queue.selectionRemove().click();
  await expect(app.queue.entry(first)).toHaveCount(0);
  await expect(app.queue.selectBoxes()).toHaveCount(0);

  // And Escape ends a selection without leaving the screen.
  const next = await app.queue.firstUpNextId();
  await app.queue.pick(next);
  await expect(app.queue.selectBoxes()).not.toHaveCount(0);
  await app.queue.escape();
  await expect(app.queue.selectBoxes()).toHaveCount(0);
  await expect(app.queue.screen()).toBeVisible();
});

/// The fixture album, by its own location, played from the top with its
/// first track held mid-fetch: Alpha loads and then waits on the rest of
/// its stream, so it never runs out on its own and the queue moves only
/// when a test moves it. From the top whatever a run before left: a
/// resume point would have the player seek into the held stream.
async function playAlbumHoldingAlpha(app: App, traffic: MediaTraffic): Promise<string> {
  const { pid } = await app.seed.item('Alpha Song');
  const held = await traffic.holdFromTop(app.seed, pid);
  await app.music.playAlbumOf(pid);
  await expect
    .poll(() => held() !== undefined, { message: 'Alpha should load and wait on its stream' })
    .toBe(true);
  return pid;
}

test('the browser media session names the track Next moved to', async ({ app, page }) => {
  const traffic = await MediaTraffic.watch(app.page);
  await playAlbumHoldingAlpha(app, traffic);
  const { pid: bravo } = await app.seed.item('Bravo Song');

  // What the OS's own controls show. The first track was always named;
  // it was every one after it that came up blank.
  const named = () => page.evaluate(() => navigator.mediaSession.metadata?.title ?? null);
  await expect.poll(named).toBe('Alpha Song');

  await clickUntilRequested(page, app.player.deckNext(), (req) =>
    req.url().includes(`/items/${bravo}/play-info`),
  );
  await expect
    .poll(named, { message: 'the media session should name the track Next moved to' })
    .toBe('Bravo Song');
});

test('the launch offer puts the queue back and plays it', async ({ app }) => {
  const traffic = await MediaTraffic.watch(app.page);
  const alpha = await playAlbumHoldingAlpha(app, traffic);
  await app.player.pauseDocked();

  // The paused queue is this account's live session on the server, and a
  // reload ends it into the history a web launch offers back.
  await expect
    .poll(async () => (await app.api.tryGet('/player/sessions'))?.sessions?.length ?? 0, {
      message: 'the server should hold the queue as a session',
    })
    .toBeGreaterThan(0);
  await app.nav.reload(app.player.offerResume());

  // Resume does what it says: the queue comes back playing. Measured from
  // where the restored element first stands, since its resume seek alone
  // puts it past the start.
  await app.player.acceptOffer();
  let restoredAt = 0;
  await expect
    .poll(
      async () => {
        const at = await traffic.position(alpha);
        if (at !== null) restoredAt = at;
        return at !== null;
      },
      { message: 'the restored queue should load Alpha' },
    )
    .toBe(true);
  await expect(app.player.deckToggle()).toHaveAccessibleName(/Pause/i);
  await expect
    .poll(() => traffic.furthest(alpha), { message: 'the restored queue should play' })
    .toBeGreaterThan(restoredAt + 0.25);
});
