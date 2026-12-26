import { test, expect } from './fixtures';
import { T } from './driver';
import { MediaTraffic } from './support/media';

// Playback end to end over the real stack: the server scans a synthesized
// fixture library at startup and streams through the WaxFlow sidecar.
// These tests drive the API surface the clients use; the web-UI journey
// lives in ui.spec.ts.

test('scanned library browses, searches, and pages', async ({ app }) => {
  const items = await app.api.get('/library/items');
  const titles = (items.items ?? []).map((it) => it.title);
  expect(titles).toContain('Alpha Song');
  expect(titles).toContain('Delta Song');

  const search = await app.api.get('/library/search', { query: { q: 'Charlie' } });
  expect(search.tracks?.length).toBe(1);
  expect(search.tracks?.[0]?.title).toBe('Charlie Song');
});

for (const [title, file] of [
  ['Alpha Song', 'flac'],
  ['Bravo Song', 'mp3'],
  ['Charlie Song', 'opus'],
  ['Delta Song', 'vorbis'],
] as const) {
  test(`streams the ${file} fixture (${title})`, async ({ app }) => {
    const { pid } = await app.seed.item(title);

    const playInfo = await app.api.get('/items/{pid}/play-info', { path: { pid } });
    expect(playInfo.url).toContain('/media/stream?pid=');

    // The stream URL is media-token authenticated: playable with no
    // headers at all, the way audio elements and cast devices fetch it.
    // `minted` rather than a typed path, because the server built this
    // one and its query is not a contract this suite can hold.
    const stream = await app.api.raw.minted(playInfo.url);
    expect(stream.status()).toBe(200);
    expect((await stream.body()).byteLength).toBeGreaterThan(1000);
  });
}

test('resume position and listen dedupe survive a replay', async ({ app }) => {
  const { pid } = await app.seed.item('Alpha Song');

  // Checkpoint a resume position and read it back, as a killed and
  // relaunched client would. Through `raw` for the status: 204 with no
  // body is what the contract says a checkpoint answers, and a server
  // that started returning the document instead would still satisfy the
  // read below.
  const put = await app.api.raw.put('/items/{pid}/play-state', {
    path: { pid },
    data: { positionMs: 421 },
  });
  expect(put.status()).toBe(204);
  const state = await app.api.get('/items/{pid}/play-state', { path: { pid } });
  expect(state.positionMs).toBe(421);

  // A duplicated listen report never double-counts. The ID is fresh per
  // attempt so a retry - which lands on this same account by design -
  // does not collide with the earlier attempt's ingest.
  const report = {
    sessions: [
      {
        sessionId: `e2e-alpha-${Date.now().toString(36)}`,
        pid,
        startedAt: new Date().toISOString(),
        msPlayed: 900,
        finished: true,
        // Required by the contract, and absent from the hand-typed body
        // this replaced: the server was defaulting it, so the suite has
        // been reporting listens the app itself would not send.
        source: 'live' as const,
      },
    ],
  };
  const first = await app.api.post('/listens', { data: report });
  const second = await app.api.post('/listens', { data: report });
  expect(first.accepted + second.accepted).toBe(1);
  expect(second.duplicates).toBe(1);
});

// The tab names what the deck names, keeps it through a pause, and goes
// back to the app's own name once nothing is queued.
test('the browser tab follows what is playing', async ({ app }) => {
  const page = app.page;
  const { pid } = await app.seed.item('Alpha Song');
  await app.music.playAlbumOf(pid);
  await app.player.pause();

  // The track the browser's media session names is the one the deck is
  // on, whichever the album's first row is.
  const track = await app.player.nowPlaying();
  const artist = await app.player.nowPlayingArtist();
  expect(track, 'the media session names a track').not.toBe('');
  await expect(page).toHaveTitle(artist === '' ? track : `${track} · ${artist}`);

  await app.queue.openFromPlayer();
  await app.queue.clear().click();
  await expect(app.queue.text('Nothing queued')).toBeVisible();
  await expect(page).toHaveTitle('WaxDeck');
});

test('the place saved is the one heard, where the sound comes late', async ({ app }) => {
  const traffic = await MediaTraffic.watch(app.page);
  await traffic.soundLate(1_500);
  const { pid } = await app.seed.item('Long Division');
  await app.seed.setPosition(pid, 0);
  // How far past the element each place is that the app saves: one some
  // seconds in, as it plays, and one at the pause.
  const past: number[] = [];
  app.page.on('request', async (request) => {
    if (request.method() !== 'PUT' || !request.url().endsWith(`/items/${pid}/play-state`)) return;
    const { positionMs } = request.postDataJSON() as { positionMs: number };
    // One sent as the test ends finds the page gone.
    const stands = await traffic.position(pid).catch(() => null);
    if (stands !== null) past.push(positionMs / 1000 - stands);
  });
  await app.music.playAlbumOf(pid);
  await expect.poll(() => past.length, { timeout: T.nav }).toBeGreaterThan(0);
  await app.player.pauseDocked();
  await expect.poll(() => past.length, { timeout: T.nav }).toBeGreaterThan(1);
  expect(Math.max(...past), `past the element by ${past.join(' and ')} s`).toBeLessThan(0.5);
});

// A stream URL dies with the session that asked for it: after a sign-out
// it opens nothing, where it used to play out its fifteen minutes.
test('signing out ends new opens of a minted stream URL', async ({ app, anonApi }) => {
  const { pid } = await app.seed.item('Alpha Song');
  const phone = await app.api.as('').post('/auth/login', {
    data: { username: app.account.username, password: app.account.password, deviceName: 'Playwright Stream Phone' },
  });
  const asPhone = app.api.as(phone.token);
  const playInfo = await asPhone.get('/items/{pid}/play-info', { path: { pid } });
  expect((await anonApi.raw.minted(playInfo.url)).status()).toBe(200);
  await asPhone.post('/auth/logout');
  expect((await anonApi.raw.minted(playInfo.url)).status()).toBe(401);
});

// A stream the server re-encodes answers no range requests, so it is
// positioned where it is minted: play-info cuts it at the position asked
// for and says where the served audio begins. An original answers ranges
// and the client seeks it itself, so a cut on its URL is refused.
test('a capped stream is positioned through play-info, and an original refuses a cut', async ({
  app,
}) => {
  // A single-file book: long enough to start three seconds in, and lossy
  // at a rate the cap has to re-encode.
  const { pid } = await app.seed.book('The Chaptered Fixture');

  const capped = await app.api.get('/items/{pid}/play-info', {
    path: { pid },
    query: { maxBitrateKbps: 96, positionMs: 3000 },
  });
  expect(capped.seekable).toBe(false);
  expect(capped.startOffsetMs).toBe(3000);
  const cut = await app.api.raw.minted(capped.url);
  expect(cut.status()).toBe(200);
  const cutBytes = (await cut.body()).byteLength;
  expect(cutBytes).toBeGreaterThan(1000);

  // And the audio served really starts there: the same cap from the top
  // runs longer by about the three seconds the cut skipped (96 kbit/s is
  // some 12 KB a second; half that is margin enough).
  const whole = await app.api.get('/items/{pid}/play-info', {
    path: { pid },
    query: { maxBitrateKbps: 96 },
  });
  expect(whole.startOffsetMs ?? 0).toBe(0);
  const fromTop = await app.api.raw.minted(whole.url);
  expect(fromTop.status()).toBe(200);
  expect((await fromTop.body()).byteLength - cutBytes).toBeGreaterThan(18_000);

  const original = await app.api.get('/items/{pid}/play-info', { path: { pid } });
  expect(original.seekable).toBe(true);
  const refused = await app.api.raw.minted(`${original.url}&t=3`);
  expect(refused.status()).toBe(400);
  expect((await refused.json()).code).toBe('invalid-request');
});
