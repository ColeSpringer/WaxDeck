import { readFileSync } from 'node:fs';
import path from 'node:path';
import { crc32, deflateSync } from 'node:zlib';
import { test, expect } from './fixtures';
import type { App } from './driver';
import { Api } from './driver/api';
import { J, T } from './driver/budgets';
import { clickThrough } from './driver/gestures';
import { SemanticsIds } from './semantics-ids';

// Setting a cover by hand, in the one format that separates the two
// recognizers.
//
// Go's image sniffing stops at BMP, so a TIFF gets past the artwork
// guard only because the guard asks the catalog's own recognizer
// instead. What the slot reports afterwards proves the rest of the
// chain: the store measured it, the resolver thumbnailed it, and the
// byte endpoint labelled it as itself rather than as jpeg.

// Synthesized by the fixtures module beside the upload sources, since
// this is a file a picker walks to rather than media under scan.
const coverSrc = path.join(__dirname, '..', '.run', 'upload-src', 'sleeve.tiff');

// Artwork is a catalog fact rather than an account's, so a cover set
// here is one every other spec's account sees on the same track until
// the teardown clears it. The least-contended fixture track, no other
// spec asserts its art, and the scan gave it none to restore.
const TRACK = 'Delta Song';

test('a cover the standard library cannot sniff is set, measured, and served as itself', async ({
  app,
}) => {
  const { pid } = await app.seed.item(TRACK);
  try {
    await app.nav.open(app.artwork.editorLocation(pid), app.artwork.slot('front'));

    await app.artwork.setCoverFromFile('front', coverSrc);

    // The tile says what it holds, in the words the app draws.
    await expect(
      app.artwork.slotNamed(/Front cover: tiff, 240 x 180/),
    ).toBeVisible();

    // The same three facts off the read the app draws that line from.
    const roles = await app.api.get('/items/{pid}/art-roles', { path: { pid } });
    expect(roles.roles.find((r) => r.role === 'front')).toMatchObject({
      format: 'tiff',
      width: 240,
      height: 180,
    });

    // The original is served as what it is. Before this it was labelled
    // jpeg, because the mime table fell back to jpeg for everything it
    // did not list.
    const whole = await app.api.raw.get('/items/{pid}/art', { path: { pid } });
    expect(whole.status()).toBe(200);
    expect(whole.headers()['content-type']).toContain('image/tiff');
    // And it is served as a picture and nothing else: these bytes came
    // from a file somebody picked, under a URL a browser can open.
    expect(whole.headers()['x-content-type-options']).toBe('nosniff');

    // A thumbnail is a re-encode rather than the source handed back
    // under a size it never had.
    const thumb = await app.api.raw.get('/items/{pid}/art', {
      path: { pid },
      query: { size: 128 },
    });
    expect(thumb.status()).toBe(200);
    expect(thumb.headers()['content-type']).not.toContain('image/tiff');
    expect((await thumb.body()).length).toBeLessThan((await whole.body()).length);

    // The picture is 240 across, so this box is one it already fits, and
    // "already fits" used to mean the stored bytes came back whole -
    // which handed a browser a TIFF under a request that meant "give me
    // something to draw". A sized resolve now re-encodes a format a
    // client cannot paint, at the source's own size, so the same
    // request answers a picture instead.
    const roomy = await app.api.raw.get('/items/{pid}/art', {
      path: { pid },
      query: { size: 512 },
    });
    expect(roomy.status()).toBe(200);
    expect(roomy.headers()['content-type']).not.toContain('image/tiff');

    // Which leaves omitting the parameter as the one way to ask for the
    // stored bytes - the request that means "the original", where the
    // format is the caller's problem by construction. Naming a size is
    // never that: the endpoint refuses anything under 16, so there is no
    // number that means "unsized".
    const zero = await app.api.raw.get('/items/{pid}/art', {
      path: { pid },
      query: { size: 0 },
    });
    expect(zero.status()).toBe(400);
  } finally {
    // Clears the cover; the pin the set created stays, by ClearItemArtwork
    // design ("there is no cover", not "refill this"). Inert here: the
    // suite runs with matching off, so nothing would refill it anyway.
    await app.api.delete('/items/{pid}/artwork', {
      path: { pid },
      query: { role: 'front' },
    });
  }
});

// Long Division's own front and back make a second picture on its
// full-screen player. Its ten seconds leave a pause at once ample room to
// land, before the player moves on to a track with no pictures. The
// covers are the catalog's alone, and no spec that plays it reads its art.
test('the full-screen artwork turns to the back cover', async ({ app }) => {
  const { pid } = await app.seed.item('Long Division');
  const set: ('front' | 'back')[] = [];
  try {
    for (const role of ['front', 'back'] as const) {
      const put = await app.api.raw.replace('/items/{pid}/artwork', readFileSync(coverSrc), {
        path: { pid },
        query: { role },
      });
      expect(put.status()).toBe(200);
      set.push(role);
    }

    await app.music.playAlbumOf(pid);
    await app.player.pause();
    await expect(app.player.artwork()).toHaveAccessibleName('Artwork 1 of 2');

    await clickThrough(app.player.artwork(), app.player.text('Back cover: Art set by hand'));
    await expect(app.player.artwork()).toHaveAccessibleName('Artwork 2 of 2');
  } finally {
    // Unpinned and cleared, the track is as the scan left it. Raw, so a
    // failure above stays the one the run reports.
    if (set.length > 0) {
      await app.api.raw.put('/items/{pid}/locks', {
        path: { pid },
        data: { fields: set.map((role) => (role === 'front' ? 'art' : `art.${role}`)), locked: false },
      });
      for (const role of set) {
        await app.api.raw.delete('/items/{pid}/artwork', { path: { pid }, query: { role } });
      }
    }
  }
});

// A cover set on another device, reaching an index that is already open.
//
// Slow Signal is Long Division's artist and nobody else's, and no spec
// reads that artist's picture; the scan gives it none, so clearing it
// puts it back. The track is the one the test above sets the covers of,
// in parallel: its writes count the track's own slots, which an artist's
// picture is not one of. The write is the test's API hand, which is
// another device as far as the page can tell. The server wakes the
// page's catalog, the index reads its rows again, and the artist's row
// carries its cover's new version: what the page then owes is a request
// for the artist's art URL under that version. In order, on one worker:
// each sets the same artist's picture.
const ARTIST = 'Slow Signal';

test.describe.serial('a cover set on another device reaches the artists index under its new version', () => {
  /// The version the artist's cover has now, as the server names it.
  const versionOf = async (api: Api, artistPid: string) => {
    const roles = await api.get('/items/{pid}/art-roles', { path: { pid: artistPid } });
    const v = roles.artUrl === undefined ? null : new URL(roles.artUrl, 'http://x').searchParams.get('v');
    expect(v, 'the artist should have a versioned cover').toBeTruthy();
    return v!;
  };

  test('on the open page', async ({ app, api }) => {
    const track = await app.seed.item('Long Division');
    const { artistPid } = await app.api.get('/items/{pid}', { path: { pid: track.pid } });
    expect(artistPid, 'Long Division should be credited to an artist').toMatch(/^ar-/);
    const artist = { entityType: 'artist', entityPid: artistPid! } as const;
    const socket = await app.artwork.liveSocket();
    try {
      const covers = app.artwork.coversAsked(artistPid!);
      await app.nav.enter('artists');
      await app.artwork.intoView(app.music.indexRow(ARTIST));
      await socket.subscribed();

      const put = await api.raw.replace(
        '/entities/{entityType}/{entityPid}/artwork',
        readFileSync(coverSrc),
        { path: artist, query: { role: 'front' } },
      );
      expect(put.status()).toBe(200);
      await covers.under(await versionOf(app.api, artistPid!));
    } finally {
      // Unpinned, then cleared: the artist as the scan left it. Raw, so a
      // failure above stays the one the run reports.
      await app.api.raw.put('/entities/{entityType}/{entityPid}/artwork/lock', {
        path: artist,
        data: { locked: false },
      });
      await app.api.raw.delete('/entities/{entityType}/{entityPid}/artwork', {
        path: artist,
        query: { role: 'front' },
      });
    }
  });

  // A cover replaced while no page was open, reaching the next one.
  //
  // The first page draws a cover set while it is open, under that
  // cover's version, which the browser keeps for good, and closes; the
  // cover is replaced; a new page in the same browser reads the index,
  // whose row names the new version, and asks for it. Under the old URL
  // the browser would draw the copy it kept.
  test('and by the next one the browser opens, when no page was open as it changed', async ({
    app,
    api,
    tab,
  }) => {
    const track = await app.seed.item('Long Division');
    const { artistPid } = await app.api.get('/items/{pid}', { path: { pid: track.pid } });
    expect(artistPid, 'Long Division should be credited to an artist').toMatch(/^ar-/);
    const artist = { entityType: 'artist', entityPid: artistPid! } as const;
    const setCover = async (bytes: Buffer) => {
      const put = await api.raw.replace('/entities/{entityType}/{entityPid}/artwork', bytes, {
        path: artist,
        query: { role: 'front' },
      });
      expect(put.status()).toBe(200);
      return versionOf(app.api, artistPid!);
    };
    try {
      const socket = await app.artwork.liveSocket();
      const covers = app.artwork.coversAsked(artistPid!);
      await app.nav.enter('artists');
      await app.artwork.intoView(app.music.indexRow(ARTIST));
      await socket.subscribed();
      const first = await covers.under(await setCover(solidPng([200, 40, 40])));
      await app.artwork.leave();

      const replaced = await setCover(readFileSync(coverSrc));
      const back = await tab();
      const asked = back.artwork.coversAsked(artistPid!);
      await back.nav.enter('artists');
      await back.artwork.intoView(back.music.indexRow(ARTIST));
      const again = await asked.under(replaced);
      expect(again.equals(first), 'the returning page was given the picture it had').toBe(false);
    } finally {
      await app.api.raw.put('/entities/{entityType}/{entityPid}/artwork/lock', {
        path: artist,
        data: { locked: false },
      });
      await app.api.raw.delete('/entities/{entityType}/{entityPid}/artwork', {
        path: artist,
        query: { role: 'front' },
      });
    }
  });
});

/// A square PNG of one colour, a cover unlike the TIFF one.
function solidPng([r, g, b]: [number, number, number], size = 64): Buffer {
  const chunk = (type: string, data: Buffer) => {
    const body = Buffer.concat([Buffer.from(type, 'ascii'), data]);
    const framed = Buffer.alloc(body.length + 8);
    framed.writeUInt32BE(data.length, 0);
    body.copy(framed, 4);
    framed.writeUInt32BE(crc32(body), body.length + 4);
    return framed;
  };
  const header = Buffer.alloc(13);
  header.writeUInt32BE(size, 0);
  header.writeUInt32BE(size, 4);
  header[8] = 8; // bits per channel
  header[9] = 2; // truecolour
  const row = Buffer.alloc(1 + 3 * size);
  for (let x = 0; x < size; x++) row.set([r, g, b], 1 + 3 * x);
  const pixels = Buffer.concat(Array.from({ length: size }, () => row));
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    chunk('IHDR', header),
    chunk('IDAT', deflateSync(pixels)),
    chunk('IEND', Buffer.alloc(0)),
  ]);
}

// An artist and a show have one picture each: a source's, a file's, or none.
const OTHER_SLOTS = ['back', 'disc', 'booklet', 'background'];

/// What the entity holds as its front, as the catalog has it; nothing for an
/// empty slot with no pin.
const frontOf = async (app: App, pid: string) => {
  const roles = await app.api.get('/items/{pid}/art-roles', { path: { pid } });
  return roles.roles.find((r) => r.role === 'front');
};

/// One picture in the manager, and none of a release's other slots.
const expectOnePicture = async (app: App) => {
  await expect(app.artwork.slot('front')).toBeVisible({ timeout: T.fetch });
  for (const role of OTHER_SLOTS) await expect(app.artwork.slot(role)).toHaveCount(0);
};

/// An artist of this run's own, with their editor open. The stack's stub
/// source (fixtures/cmd/sourceserv) answers artists named "Portrait ..."
/// alone, with a picture unless the name says otherwise.
const openPortrait = async (app: App, kind: string) => {
  const pid = await app.seed.artistOfOwn(`Portrait ${kind} ${Date.now().toString(36)}`);
  await app.metadata.openEntityEditor(pid);
  await expectOnePicture(app);
  return pid;
};

test('an artist has one picture, fetched, chosen by hand and handed back', async ({ app }) => {
  test.setTimeout(J.long);
  const pid = await openPortrait(app, 'Sitter');
  await expect(app.artwork.shows(/No picture/)).toBeVisible();
  await expect(app.artwork.keep()).toHaveAccessibleName(/Keep it empty/);
  await expect(app.artwork.keep()).toHaveAttribute('aria-checked', 'false');

  expect(await app.artwork.askAutomatic(app.artwork.lookAgain(), pid)).toBe('found');
  const fetched = { source: 'enrichment', provider: 'stubfaces', width: 500, height: 500 };
  await expect.poll(() => frontOf(app, pid)).toMatchObject(fetched);
  expect((await frontOf(app, pid))?.locked).toBeFalsy();
  await expect(app.artwork.shows(/png, 500 x 500/)).toBeVisible();
  await expect(app.artwork.shows(/Art from stubfaces/)).toBeVisible();

  // The artist's page draws it, under the version the server names.
  const roles = await app.api.get('/items/{pid}/art-roles', { path: { pid } });
  const version = new URL(roles.artUrl!, 'http://x').searchParams.get('v')!;
  const covers = app.artwork.coversAsked(pid);
  await app.nav.open(app.music.artistLocation(pid), app.music.entityShuffle());
  await covers.under(version);

  await app.metadata.openEntityEditor(pid);
  await app.artwork.setCoverFromFile('front', coverSrc);
  await expect
    .poll(() => frontOf(app, pid))
    .toMatchObject({ source: 'user', format: 'tiff', locked: true });
  await expect(app.artwork.shows(/tiff, 240 x 180/)).toBeVisible();
  await expect(app.artwork.shows(/Art set by hand/)).toBeVisible();
  await expect(app.artwork.keep()).toHaveAccessibleName(/Keep this picture/);
  await expect(app.artwork.keep()).toHaveAttribute('aria-checked', 'true');

  expect(await app.artwork.askAutomatic(app.artwork.automatic(), pid)).toBe('found');
  await expect.poll(() => frontOf(app, pid)).toMatchObject(fetched);
  expect((await frontOf(app, pid))?.locked).toBeFalsy();
  await expect(app.artwork.shows(/png, 500 x 500/)).toBeVisible();
  await expect(app.artwork.keep()).toHaveAttribute('aria-checked', 'false');
});

test('a chosen picture stays when no source has one, and removing it keeps the artist without', async ({
  app,
}) => {
  test.setTimeout(J.long);
  const pid = await openPortrait(app, 'Nobody');
  await app.artwork.setCoverFromFile('front', coverSrc);
  await expect.poll(() => frontOf(app, pid)).toMatchObject({ source: 'user', locked: true });

  expect(await app.artwork.askAutomatic(app.artwork.automatic(), pid)).toBe('none');
  await expect(app.artwork.shows(/No other picture found\. This one stays\./)).toBeVisible();
  expect(await frontOf(app, pid)).toMatchObject({ source: 'user', format: 'tiff', locked: true });

  await app.artwork.remove('front', 'remove');
  await expect.poll(async () => (await frontOf(app, pid))?.format ?? '').toBe('');
  expect((await frontOf(app, pid))?.locked).toBe(true);
  await expect(app.artwork.shows(/No picture/)).toBeVisible();
  await expect(app.artwork.keep()).toHaveAccessibleName(/Keep it empty/);
  await expect(app.artwork.keep()).toHaveAttribute('aria-checked', 'true');
});

test('a picture source that does not answer is said, and the artist stays without', async ({
  app,
}) => {
  test.setTimeout(J.long);
  const pid = await openPortrait(app, 'Outage');
  expect(await app.artwork.askAutomatic(app.artwork.lookAgain(), pid)).toBe('unanswered');
  await expect(app.artwork.shows(/A picture source did not answer/)).toBeVisible();
  expect(await frontOf(app, pid)).toBeUndefined();
});

// An author is an artist too, and their page is the way to their editor.
test('an administrator edits an author from the author page', async ({ app }) => {
  const book = await app.seed.book('The Fixture Book');
  const detail = await app.api.get('/books/{pid}', { path: { pid: book.pid } });
  const author = detail.authorPid!;
  await app.nav.open(app.books.authorLocation(author), app.books.authorPage(author));

  // Nothing is saved: the author is every account's.
  const asked = app.page.waitForRequest(
    (r) => r.url().endsWith(`/entities/artist/${author}/curation`),
    { timeout: T.fetch },
  );
  asked.catch(() => {});
  await app.books.editPerson(app.metadata.entityEditor());
  await asked;
  await expect(app.metadata.control(SemanticsIds.entityRenameField('name'))).toBeVisible();
});

// The one preset feed that names a channel image, which no other spec
// subscribes to: a show and its cover are catalog-wide, and the case ends
// on the feed's own.
const FEED_URL = 'http://127.0.0.1:4421/pictured/feed.xml';

test('a show has one cover, set from a file and handed back to the feed', async ({ app }) => {
  // Subscribing (idempotently for this account) is how the show's pid
  // is learned; the artwork account is an admin, who holds the
  // manage-podcasts right implicitly, which is what the menu gates on.
  const showPid = await app.seed.subscribePodcast(FEED_URL);
  await app.nav.open(app.podcasts.showLocation(showPid), app.podcasts.overflow());

  // The door: Set cover in the show's own menu, opening the cover on a
  // sheet.
  await app.podcasts.openCoverManager(app.artwork.slot('front'));
  await expectOnePicture(app);
  await app.artwork.setCoverFromFile('front', coverSrc);
  await expect(app.artwork.shows(/tiff, 240 x 180/)).toBeVisible();

  // The read the header's caption rides: a hand-set cover reports
  // itself as a person's choice, and the write pinned it - the pin is
  // what keeps the next feed sync from fetching the feed's image over
  // it.
  const roles = await app.api.get('/items/{pid}/art-roles', { path: { pid: showPid } });
  expect(roles.artSource?.source).toBe('user');
  expect(roles.roles.find((r) => r.role === 'front')?.locked).toBe(true);

  // The feed's image comes back, though the feed itself answers
  // Not-Modified by now.
  expect(await app.artwork.askAutomatic(app.artwork.automatic(), showPid)).toBe('found');
  await expect.poll(async () => (await frontOf(app, showPid))?.source).toBe('feed');
  expect((await frontOf(app, showPid))?.locked).toBeFalsy();
  await expect(app.artwork.shows(/Art from the feed/)).toBeVisible();
});
