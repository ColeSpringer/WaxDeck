import type { Page, Response } from '@playwright/test';

import { test, expect } from './fixtures';
import { App, T, clickThrough, clickUntil } from './driver';
import { clickOnceThrough } from './driver/gestures';
import { MediaMoment, MediaTraffic, phoneLevels } from './support/media';

// What is heard between one item and the next in a browser, read off the
// elements that play them: which one ended, which one started, and when. A
// rendered queue crossing inside its own stream is web-gapless.spec.ts's.
//
// The bounds are loose, and one-sided where a slow machine only ever adds
// to them.

/// Two MP3 tracks of five and six seconds on an album of their own: long
/// enough for the second to be ready before the first ends, and for a fade
/// of two seconds that leaves the first one three of its own.
const FIRST = 'First Lecture';
const SECOND = 'Second Lecture';

const RENDERS_NOTHING = {
  code: 'feature-unavailable',
  message: 'queue timelines need the streaming engine',
};

/// One item passing into the next, in milliseconds on the page's clock.
interface Passing {
  /// From the end of the one to the start of the other.
  readonly gap: number;
  readonly from: MediaMoment;
  readonly into: MediaMoment;
  /// When the other's stream was asked for.
  readonly asked: number;
}

/// How the media holding `from` passed into the media holding `into`, once
/// it has.
async function passing(
  traffic: MediaTraffic,
  from: (m: MediaMoment) => boolean,
  into: (m: MediaMoment) => boolean,
): Promise<Passing> {
  let found: Passing | undefined;
  await expect
    .poll(
      async () => {
        const all = await traffic.moments();
        const ended = all.find((m) => m.type === 'ended' && from(m));
        const playing = all.find((m) => m.type === 'playing' && into(m));
        const asked = all.find((m) => m.type === 'loadstart' && into(m));
        if (ended === undefined || playing === undefined || asked === undefined) return false;
        found = { gap: playing.at - ended.at, from: ended, into: playing, asked: asked.at };
        return true;
      },
      { timeout: T.nav, message: 'one item should play out and the next one start' },
    )
    .toBe(true);
  return found!;
}

const holds = (pid: string) => (m: MediaMoment) =>
  m.src !== '' && new URL(m.src).searchParams.get('pid') === pid;

/// Expects a hand-over: another element, whose stream was asked for before
/// the first one ended.
function expectHandedOver(seam: Passing): void {
  expect(seam.into.element, 'the next item should wait on an element of its own').not.toBe(
    seam.from.element,
  );
  expect(seam.asked, 'its stream should be asked for before the end').toBeLessThan(seam.from.at);
}

async function lectures(app: App): Promise<{ first: string; second: string }> {
  const first = await app.seed.item(FIRST);
  const second = await app.seed.item(SECOND);
  return { first: first.pid, second: second.pid };
}

test('Standard leaves a second of silence between two tracks', async ({ app }) => {
  const traffic = await MediaTraffic.watch(app.page);
  const { first, second } = await lectures(app);
  await app.seed.prefs({ musicTransition: 'standard' });
  await app.music.playAlbumOf(first);

  const seam = await passing(traffic, holds(first), holds(second));
  expectHandedOver(seam);
  expect(seam.gap).toBeGreaterThan(900);
  expect(seam.gap).toBeLessThan(3000);

  // The track waiting is silent, and comes up to its level as the one before
  // it ends rather than after the silence: Safari lets it play only for that.
  const levels = (await traffic.moments(second)).filter((m) => m.element === seam.into.element);
  expect(levels.find((m) => m.type === 'loadstart')?.volume, 'it should wait silent').toBe(0);
  const raised = levels.find((m) => m.type === 'volumechange' && m.volume > 0);
  expect(raised?.at, 'its level should not come before the end').toBeGreaterThanOrEqual(
    seam.from.at,
  );
  expect(raised!.at - seam.from.at, 'its level should come at the end').toBeLessThan(500);
  await expect(app.queue.deckBar()).toHaveAccessibleName(new RegExp(SECOND));
});

/// Has the server measure a queue it is to render, so that the app's own
/// rendering is there at once. Skips where this stack renders none.
async function measured(app: App, itemPids: string[], crossfadeSeconds: number): Promise<void> {
  let probed = 0;
  await expect
    .poll(
      async () => {
        const probe = await app.api.raw.post('/player/timeline', {
          data: { itemPids, crossfadeSeconds },
        });
        probed = probe.status();
        return probed !== 202;
      },
      { timeout: T.analyze, message: 'the server should measure the tracks' },
    )
    .toBe(true);
  test.skip(probed === 501, 'this stack renders no queue timelines');
  expect(probed).toBe(201);
}

/// The renderings the app asks the server for from here on.
function mintsOf(page: Page): Response[] {
  const mints: Response[] = [];
  page.on('response', (response) => {
    const request = response.request();
    if (request.method() === 'POST' && new URL(request.url()).pathname.endsWith('/player/timeline')) {
      mints.push(response);
    }
  });
  return mints;
}

/// What a rendering was asked for, and for how long each of its tracks fades
/// into the next, in seconds.
async function minted(
  mint: Response,
): Promise<{ itemPids: string[]; crossfadeSeconds: number; fades: number[] }> {
  expect(mint.status()).toBe(201);
  const { envelopeRate, boundaries } = (await mint.json()) as {
    envelopeRate: number;
    boundaries: { offsetSamples: number; durationSamples: number }[];
  };
  const fades = boundaries
    .slice(1)
    .map(
      (next, i) =>
        (boundaries[i].offsetSamples + boundaries[i].durationSamples - next.offsetSamples) /
        envelopeRate,
    );
  return { ...mint.request().postDataJSON(), fades };
}

test('Crossfade plays the queue as one stream, an album joined in it and another song faded into', async ({
  app,
}) => {
  const traffic = await MediaTraffic.watch(app.page);
  const { first, second } = await lectures(app);
  const other = await app.seed.item('Long Division');
  const queue = [first, second, other.pid];
  const fade = 1.5;
  await measured(app, queue, fade);

  const mints = mintsOf(app.page);
  await app.seed.prefs({ musicTransition: 'crossfade', crossfadeSeconds: fade });
  const list = await app.seed.createPlaylist('An album and another song', queue);
  await app.nav.enter('playlists');
  await app.playlists.openShowing(list, app.playlists.entry(0));
  await clickThrough(app.playlists.entry(0), app.queue.deckBar());

  // The deck names each in turn, inside one stream.
  for (const title of [FIRST, SECOND, 'Long Division']) {
    await expect(app.queue.deckBar()).toHaveAccessibleName(new RegExp(title), { timeout: T.nav });
  }
  const asked = await minted(mints[0]);
  expect(asked.itemPids.slice(0, 3)).toEqual(queue);
  expect(asked.crossfadeSeconds).toBe(fade);
  expect(asked.fades.slice(0, 2)).toEqual([0, fade]);
  expect(
    traffic.fetches().filter((f) => f.pid !== undefined && queue.includes(f.pid)),
    'no track should be fetched on its own',
  ).toEqual([]);
});

test('Gapless hands over at once where the server renders nothing', async ({ app }) => {
  const traffic = await MediaTraffic.watch(app.page);
  const { first, second } = await lectures(app);
  await app.seed.prefs({ musicTransition: 'gapless' });
  await app.page.route(/\/player\/timeline$/, (route) =>
    route.fulfill({
      status: 501,
      contentType: 'application/json',
      body: JSON.stringify(RENDERS_NOTHING),
    }),
  );
  await app.music.playAlbumOf(first);

  const seam = await passing(traffic, holds(first), holds(second));
  expectHandedOver(seam);
  expect(seam.gap).toBeLessThan(500);
});

test('the parts of a book join whatever is chosen', async ({ app }) => {
  const traffic = await MediaTraffic.watch(app.page);
  const book = await app.seed.book('The Fixture Book');
  const { parts } = await app.api.get('/books/{pid}', { path: { pid: book.pid } });
  await app.seed.setPosition(book.pid, 0);
  await app.seed.prefs({ spokenTransition: 'standard' });
  await app.nav.enter('books');
  await app.books.open(book.pid);
  await app.books.play();

  // One stream a part, in the order they were asked for.
  const streams = async () => [
    ...new Set((await traffic.moments(book.pid)).map((m) => m.src)),
  ];
  for (const part of [1, 2]) {
    await expect
      .poll(async () => (await streams()).length, {
        timeout: T.nav,
        message: `part ${part + 1} should be asked for`,
      })
      .toBeGreaterThan(part);
    const all = await streams();
    const seam = await passing(
      traffic,
      (m) => m.src === all[part - 1],
      (m) => m.src === all[part],
    );
    expectHandedOver(seam);
    expect(seam.gap, `into part ${part + 1}`).toBeLessThan(500);
  }

  // And its place is the book's, not the part's.
  await app.player.pause();
  await expect
    .poll(
      async () =>
        (await app.api.tryGet('/items/{pid}/play-state', { path: { pid: book.pid } }))
          ?.positionMs ?? 0,
      { timeout: T.fetch, message: 'the place should be in the last part' },
    )
    .toBeGreaterThan(parts[2].startMs);
});

test('Standard on an iPhone loads the next track as the first ends', async ({ app }) => {
  // Safari refuses there what waited through the silence. Loaded within the
  // second it allows after an end, the next track may play when it is over.
  await phoneLevels(app.page);
  const traffic = await MediaTraffic.watch(app.page);
  const { first, second } = await lectures(app);
  await app.seed.prefs({ musicTransition: 'standard' });
  await app.music.playAlbumOf(first);

  const seam = await passing(traffic, holds(first), holds(second));
  expect(seam.asked, 'nothing should wait ahead of the end').toBeGreaterThanOrEqual(seam.from.at);
  expect(seam.gap).toBeGreaterThan(900);
  expect(seam.gap).toBeLessThan(4000);
});

test('a skip cuts to the next track without the silence', async ({ app, page }) => {
  const traffic = await MediaTraffic.watch(app.page);
  // Ten seconds, so that the press lands while it plays.
  const long = await app.seed.item('Long Division');
  const { second } = await lectures(app);
  const list = await app.seed.createPlaylist('A skip', [long.pid, second]);
  await app.seed.prefs({ musicTransition: 'standard' });
  let asked = 0;
  page.on('request', (request) => {
    if (request.url().includes(`/items/${second}/play-info`)) asked++;
  });
  await app.nav.enter('playlists');
  await app.playlists.openShowing(list, app.playlists.entry(0));
  await clickThrough(app.playlists.entry(0), app.queue.deckBar());

  // Once the next track waits, what asks for it again is the press.
  await expect
    .poll(async () => (await traffic.moments(second)).some((m) => m.type === 'loadedmetadata'), {
      timeout: T.nav,
      message: 'the next track should be ready behind the first',
    })
    .toBe(true);
  const before = asked;
  await clickUntil(app.player.deckNext(), () => asked > before);

  // Measured from the moment the next track could play, since how long it
  // took to load is the machine's.
  let waited = Infinity;
  await expect
    .poll(
      async () => {
        const moments = await traffic.moments(second);
        const play = moments.find((m) => m.type === 'play');
        const ready = moments.findLast(
          (m) =>
            m.type === 'loadedmetadata' &&
            play !== undefined &&
            m.element === play.element &&
            m.at <= play.at,
        );
        if (play === undefined || ready === undefined) return false;
        waited = play.at - ready.at;
        return true;
      },
      { timeout: T.nav, message: 'the next track should start' },
    )
    .toBe(true);
  expect(waited).toBeLessThan(700);
  expect((await traffic.moments(long.pid)).some((m) => m.type === 'ended')).toBe(false);
});

test('a track on repeat is played to its end under Crossfade', async ({ app }) => {
  // The one stream begins the next two seconds before that. The track's own,
  // which it moves to first, ends with it and is played again.
  const traffic = await MediaTraffic.watch(app.page);
  const long = await app.seed.item('Long Division');
  const { second } = await lectures(app);
  const list = await app.seed.createPlaylist('On repeat', [long.pid, second]);
  await measured(app, [long.pid, second], 2);
  await app.seed.prefs({ musicTransition: 'crossfade', crossfadeSeconds: 2 });
  await app.nav.enter('playlists');
  await app.playlists.openShowing(list, app.playlists.entry(0));
  await clickThrough(app.playlists.entry(0), app.queue.deckBar());

  const repeat = app.player.deckRepeat();
  for (const mode of ['Repeat all', 'Repeat one']) {
    await clickOnceThrough(
      repeat,
      repeat.and(app.page.getByRole('button', { name: mode, exact: true })),
    );
  }

  await expect
    .poll(
      async () => {
        const own = await traffic.moments(long.pid);
        const ended = own.find((m) => m.type === 'ended');
        return ended !== undefined && own.some((m) => m.type === 'playing' && m.at > ended.at);
      },
      { timeout: T.nav, message: 'the track should end and play again' },
    )
    .toBe(true);
  expect(await traffic.moments(second), 'the next should not be heard').toEqual([]);
  await expect(app.queue.deckBar()).toHaveAccessibleName(/Long Division/);
});

/// Plays a list of a ten-second track and a six-second one from its first, and
/// answers that one's pid.
async function playPair(
  app: App,
  name: string,
  prefs: { musicTransition: 'standard' | 'gapless' | 'crossfade'; crossfadeSeconds: number },
): Promise<string> {
  const long = await app.seed.item('Long Division');
  const { second } = await lectures(app);
  const list = await app.seed.createPlaylist(name, [long.pid, second]);
  await measured(app, [long.pid, second], prefs.crossfadeSeconds);
  await app.seed.prefs(prefs);
  await app.nav.enter('playlists');
  await app.playlists.openShowing(list, app.playlists.entry(0));
  await clickThrough(app.playlists.entry(0), app.queue.deckBar());
  return long.pid;
}

/// The same as the one stream the choice asks for, once it is heard.
async function playRendered(
  app: App,
  traffic: MediaTraffic,
  ...pair: [string, Parameters<typeof playPair>[2]]
): Promise<void> {
  await playPair(app, ...pair);
  await expect
    .poll(async () => (await traffic.rendered()).at(-1)?.to ?? 0, {
      timeout: T.nav,
      message: 'the queue should play as one stream',
    })
    .toBeGreaterThan(1);
}

for (const [musicTransition, streams, from] of [
  ['gapless', 1, 10],
  ['crossfade', 2, 0],
] as const) {
  test(`a skip in a rendered queue plays the next track, ${musicTransition}`, async ({ app }) => {
    const traffic = await MediaTraffic.watch(app.page);
    await playRendered(app, traffic, `Skipped ${musicTransition}`, {
      musicTransition,
      crossfadeSeconds: 2,
    });
    const before = (await traffic.rendered()).length;
    await clickThrough(
      app.player.deckNext(),
      app.queue.deckBar().and(app.page.getByLabel(new RegExp(SECOND))),
    );

    // Heard, not only named: the element moves on from the track's start, in
    // a stream of its own where the one before would fade out under it.
    await expect
      .poll(
        async () => {
          const spans = await traffic.rendered();
          return streams > 1 && spans.length === before ? 0 : (spans.at(-1)?.to ?? 0);
        },
        { timeout: T.nav, message: 'the next track should sound' },
      )
      .toBeGreaterThan(from + 1.5);
    expect(traffic.renderings, 'the streams it took').toBe(streams);
  });
}

/// Chooses another music transition with playback paused, where the track has
/// no clock running out on it, and plays on once `rendered` says a stream that
/// has it was opened.
async function chooseWhilePaused(
  app: App,
  musicTransition: 'gapless' | 'crossfade',
  rendered: () => boolean,
): Promise<void> {
  await app.player.pauseDocked();
  await app.seed.prefs({ musicTransition });
  await expect
    .poll(rendered, {
      timeout: T.nav,
      message: 'a stream with the seams now asked for should take over',
    })
    .toBe(true);
  await clickThrough(
    app.player.deckToggle(),
    app.player.deckToggle().and(app.page.getByRole('button', { name: 'Pause' })),
  );
}

for (const [from, to] of [
  ['gapless', 'crossfade'],
  ['crossfade', 'gapless'],
] as const) {
  test(`a choice made as a queue plays is the next seam's, ${from} to ${to}`, async ({ app }) => {
    const traffic = await MediaTraffic.watch(app.page);
    await playRendered(app, traffic, `Changed to ${to}`, {
      musicTransition: from,
      crossfadeSeconds: 2,
    });
    await chooseWhilePaused(app, to, () => traffic.renderings === 2);
    await expect(app.queue.deckBar()).toHaveAccessibleName(new RegExp(SECOND), { timeout: T.nav });
    await expect
      .poll(async () => (await traffic.sounding()) ?? 0, { timeout: T.nav })
      .toBeGreaterThan(to === 'gapless' ? 11 : 9);
    // The track playing goes on where it stood: none of it twice, and none
    // of it left out. Each stream from where the one before it ended, one
    // that a browser gave up on among them (see [rendered]).
    const spans = await traffic.rendered();
    spans.slice(1).forEach((span, i) => {
      expect(Math.abs(span.from - spans[i].to), JSON.stringify(spans)).toBeLessThan(1);
    });
    expect(spans[0].to, 'before the seam').toBeLessThan(8);
    expect(traffic.renderings).toBe(2);
  });
}

for (const joins of [false, true]) {
  test(`a track taken out of the queue under Crossfade leaves the one before it to ${
    joins ? 'join the next of its album' : 'its end, and another song to begin'
  }`, async ({ app }) => {
    const traffic = await MediaTraffic.watch(app.page);
    const { first, second } = await lectures(app);
    const other = await app.seed.item('Long Division');
    const queue = joins ? [first, other.pid, second] : [first, second, other.pid];
    const fade = 1.5;
    await measured(app, queue, fade);
    await app.seed.prefs({ musicTransition: 'crossfade', crossfadeSeconds: fade });
    const mints = mintsOf(app.page);
    const list = await app.seed.createPlaylist(`Edited ${joins}`, queue);
    await app.nav.enter('playlists');
    await app.playlists.openShowing(list, app.playlists.entry(0));
    await clickThrough(app.playlists.entry(0), app.queue.deckBar());
    await app.player.pauseDocked();
    expect((await minted(mints[0])).fades[0], 'as the queue stood').toBe(joins ? fade : 0);

    await app.queue.openPanel();
    const middle = await app.queue.firstUpNextId();
    await app.queue.pick(middle);
    await app.queue.selectionRemove().click();
    await expect(app.queue.entry(middle)).toHaveCount(0);
    await expect
      .poll(() => mints.length, { timeout: T.nav, message: 'the queue should be rendered anew' })
      .toBe(2);
    const anew = await minted(mints[1]);
    // What joined is played to its end where it is. What was to fade out goes on
    // in a stream that ends it otherwise.
    expect(anew.itemPids.slice(0, 2)).toEqual(joins ? [first, second] : [other.pid]);
    if (joins) {
      expect(anew.fades[0]).toBe(0);
      await expect.poll(() => traffic.renderings, { timeout: T.nav }).toBe(2);
    }
    await clickThrough(
      app.player.deckToggle(),
      app.player.deckToggle().and(app.page.getByRole('button', { name: 'Pause' })),
    );

    await expect(app.queue.deckBar()).toHaveAccessibleName(
      new RegExp(joins ? SECOND : 'Long Division'),
      { timeout: T.nav },
    );
    await expect
      .poll(async () => (await traffic.sounding()) ?? 0, { timeout: T.nav })
      .toBeGreaterThan(joins ? 6 : 1);
    expect(traffic.renderings).toBe(2);
    const spans = await traffic.rendered();
    // Where the first stream was left, which the pause can have come before.
    const left = spans.at(-2)?.to ?? 0;
    const from = spans.at(-1)!.from;
    if (joins) {
      // None of the track twice, and none of it left out.
      expect(Math.abs(from - left), JSON.stringify(spans)).toBeLessThan(1);
    } else {
      expect(left, 'the first is heard to its end').toBeGreaterThan(4.7);
      expect(left, 'and the one taken out is not').toBeLessThan(6);
      expect(from, 'the next is heard from its head').toBeLessThan(0.3);
    }
  });
}

test('a crossfade chosen from Standard is the seam\'s the track comes to', async ({ app }) => {
  const traffic = await MediaTraffic.watch(app.page);
  const long = await playPair(app, 'From Standard', {
    musicTransition: 'standard',
    crossfadeSeconds: 2,
  });
  await expect
    .poll(async () => (await traffic.played(long))?.to ?? 0, { timeout: T.nav })
    .toBeGreaterThan(1);
  await chooseWhilePaused(app, 'crossfade', () => traffic.renderings === 1);
  await expect
    .poll(async () => (await traffic.sounding()) ?? 0, {
      timeout: T.nav,
      message: 'the next track should fade in',
    })
    .toBeGreaterThan(9);
  await expect(app.queue.deckBar()).toHaveAccessibleName(new RegExp(SECOND));
  const own = await traffic.played(long);
  expect(traffic.renderings, 'one stream, with the fade in it').toBe(1);
  for (const span of await traffic.rendered()) {
    expect(Math.abs(span.from - own!.to), JSON.stringify([own, span])).toBeLessThan(1);
  }
});

test('a finished queue is taken up again where it is moved to', async ({ app }) => {
  const traffic = await MediaTraffic.watch(app.page);
  // Or similar music follows, and nothing ends.
  await app.page.addInitScript(() =>
    localStorage.setItem('waxdeck.playback.keepPlayingSimilar', 'false'),
  );
  const { second } = await lectures(app);
  await measured(app, [second], 0);
  await app.seed.prefs({ musicTransition: 'gapless' });
  const list = await app.seed.createPlaylist('Heard out', [second]);
  await app.nav.enter('playlists');
  await app.playlists.openShowing(list, app.playlists.entry(0));
  await clickThrough(app.playlists.entry(0), app.queue.deckBar());
  const ends = async () => (await traffic.moments()).filter((m) => m.type === 'ended').length;
  await expect.poll(ends, { timeout: T.nav, message: 'the queue should end' }).toBe(1);

  await app.player.ready();
  await app.player.seekTo(0.5, async () => {
    const at = (await traffic.renderedAt()) ?? 0;
    return at > 2 && at < 4;
  });
  await clickThrough(
    app.player.toggle(),
    app.player.toggle().and(app.page.getByRole('button', { name: 'Pause' })),
  );
  const last = (await traffic.moments()).findLast((m) => m.type === 'playing');
  expect(last?.position, 'from the place it was moved to').toBeGreaterThan(2);
});

for (const refused of [false, true]) {
  test(`Next pressed while a rendered queue loads plays the next track${
    refused ? ', on its own where that is refused' : ''
  }`, async ({ app }) => {
    const traffic = await MediaTraffic.watch(app.page);
    const { second } = await lectures(app);
    // A server a moment away, or with the queue still to render.
    let asked = 0;
    let release = () => {};
    const held = new Promise<void>((resolve) => (release = resolve));
    await app.page.route(/\/media\/hls\//, async (route) => {
      asked++;
      await held;
      if (!refused) return route.continue();
      await route.fulfill({
        status: 429,
        json: { code: 'transcode-limited', message: 'busy' },
      });
    });
    await playPair(app, `Hurried ${refused}`, { musicTransition: 'gapless', crossfadeSeconds: 2 });
    await expect
      .poll(() => asked, { timeout: T.nav, message: 'the stream should load' })
      .toBeGreaterThan(0);
    await app.player.deckNext().click();
    await expect(app.queue.deckBar()).toHaveAccessibleName(new RegExp(SECOND));
    release();

    const heard = async () =>
      refused ? (await traffic.played(second))?.to : await traffic.sounding();
    await expect
      .poll(async () => (await heard()) ?? 0, {
        timeout: T.nav,
        message: 'the next track should sound',
      })
      .toBeGreaterThan(refused ? 1 : 11);
    for (const span of await traffic.rendered()) {
      expect(span.from, 'the first track should not be heard').toBeGreaterThan(9.5);
    }
  });
}
