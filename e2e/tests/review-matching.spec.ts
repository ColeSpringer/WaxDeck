import { test, expect, Response } from './fixtures';
import { App, J, T } from './driver';
import {
  archiveAnswers,
  archiveHits,
  matchingDownload,
  matchingReleases,
} from './support/matching-stub';

// The review entry with a catalogue behind it. The matching stack
// (run-matching-stack.sh) identifies downloads against a stub MusicBrainz
// and fetches candidates' covers from a stub Cover Art Archive, so the
// rows, the covers and the decisions the main stack never offers run end
// to end. Each test downloads audio of its own and holds its entry by id:
// the queue is shared with the scan's entries and the other test. A retry
// on the same stack clears what its first attempt left and downloads
// another take of the same video, so it starts where the first attempt
// did, and the archive is read per release, so the other test's fetches
// never move these numbers.

/// The entry once identification has settled, undefined while it runs.
async function settled(app: App, entryId: string) {
  const entry = await app.api.tryGet('/review/queue/{entryId}', { path: { entryId } });
  return entry === undefined || entry.identifying ? undefined : entry;
}

/// Open one entry from the queue. A row that slides under the click as
/// an entry arrives opens its neighbour, so the round repeats until the
/// location names this one.
async function openEntry(app: App, entryId: string) {
  await expect(async () => {
    await app.review.open(entryId);
    expect(app.nav.location(), 'this row is what opened').toContain(entryId);
  }).toPass({ timeout: T.fetch });
}

/// The songs the library lists on an album, by pid.
async function listed(app: App, albumPid: string) {
  const page = await app.api.get('/library/items', {
    query: { facet: 'album', facetKey: albumPid.slice(3), limit: 100 },
  });
  return (page.items ?? []).map((item) => item.pid);
}

/// A response to the origin-relative art URL the server handed out,
/// whatever the query.
const servesArt = (artUrl: string) => {
  const path = new URL(artUrl, 'http://localhost').pathname;
  return (res: Response) => URL.parse(res.url())?.pathname === path;
};

test('a download is offered its releases with covers, comes back from a skip, and approves with the cover it was shown, then its full size', async ({
  app,
  page,
}) => {
  test.setTimeout(J.journey);
  await app.seed.clearOwnDownloads();
  const entryId = await app.seed.downloadForReview(matchingDownload('longDive', test.info().retry));

  // Both releases carrying the recording are offered, and the cover
  // worker fetches each one's front on its own.
  const offered = [matchingReleases.longDive.release, matchingReleases.longDiveRemixes.release].sort();
  await expect
    .poll(
      async () => {
        const entry = await settled(app, entryId);
        if (entry === undefined) return 'identifying';
        return {
          status: entry.status,
          candidates: entry.candidates.map((c) => c.mbid).sort(),
          covered: entry.candidates.filter((c) => c.artUrl !== undefined).map((c) => c.mbid).sort(),
        };
      },
      { timeout: T.fetch, message: 'the download should wait with both releases, each with its cover' },
    )
    .toEqual({ status: 'pending', candidates: offered, covered: offered });
  const detail = await app.api.get('/review/queue/{entryId}', { path: { entryId } });

  // Every answer is a row, and each release's row draws the cover the
  // server holds.
  const drawn = detail.candidates.map((c) =>
    page.waitForResponse(servesArt(c.artUrl!), { timeout: T.nav }),
  );
  await app.nav.enter('review');
  await openEntry(app, entryId);
  for (const c of detail.candidates) {
    await expect(app.review.candidate(c.mbid)).toBeVisible();
  }
  await expect(app.review.suggestedAnswer()).toBeVisible();
  await expect(app.review.deliveredAnswer()).toBeVisible();
  await expect(app.review.unofficialSwitch()).toBeVisible();
  for (const res of await Promise.all(drawn)) {
    expect(res.status(), `the cover at ${res.url()}`).toBe(200);
  }

  // A skip is taken back from its confirmation: the entry waits again
  // and its row is back in the queue.
  await app.review.skip(entryId);
  await expect
    .poll(async () => (await settled(app, entryId))?.status, { message: 'the entry should be skipped' })
    .toBe('skipped');
  await app.review.undo(entryId, app.shell.snackAction('Undo'));
  await expect
    .poll(async () => (await settled(app, entryId))?.status, { message: 'the undo should reopen the entry' })
    .toBe('pending');
  await expect(app.review.row(entryId), 'the entry is back in the queue').toBeVisible();

  // Approving the release ranked second, which takes a tap on its row
  // (the pane picks the first by default), files it with the cover the
  // worker fetched, and the archive is asked once more, for the full size.
  await openEntry(app, entryId);
  const picked = detail.candidates[1];
  await app.review.pick(app.review.candidate(picked.mbid));
  const before = await archiveHits();
  expect(before.release(picked.mbid), 'the worker fetched the front itself').toBeGreaterThan(0);
  await app.review.approve(entryId);
  await expect
    .poll(
      async () => {
        const entry = await settled(app, entryId);
        return entry === undefined ? undefined : { status: entry.status, appliedMbid: entry.appliedMbid };
      },
      { timeout: T.fetch, message: 'the entry should be applied as the release picked' },
    )
    .toEqual({ status: 'applied', appliedMbid: picked.mbid });
  // The track shows the release's cover, attributed to the archive, and in
  // the end the large one.
  const filed = (await app.api.get('/review/queue/{entryId}', { path: { entryId } })).tracks[0].pid;
  expect(filed, 'the file is in the library').toMatch(/^tr-/);
  await expect
    .poll(
      async () =>
        (await app.api.tryGet('/items/{pid}/art-roles', { path: { pid: filed! } }))?.artSource?.sourceUrl,
      { timeout: T.fetch, message: "the track should show the release's cover, full size" },
    )
    .toContain(`/release/${picked.mbid}/front-1200`);
  const after = await archiveHits();
  expect(after.release(picked.mbid), 'one request more, for the full size').toBe(
    before.release(picked.mbid) + 1,
  );
  expect(after.group(picked.releaseGroupMbid!), "and none for the group's").toBe(
    before.group(picked.releaseGroupMbid!),
  );
  // And its album says which pressing it is, as the row did.
  const item = await app.api.get('/items/{pid}', { path: { pid: filed! } });
  const album = await app.api.get('/albums/{pid}', { path: { pid: item.albumPid! } });
  expect(picked.barcode, 'the stub gives every release a barcode').toBeTruthy();
  expect({
    mbid: album.mbid,
    barcode: album.barcode,
    label: album.label,
    catalogNumber: album.catalogNumber,
    country: album.country,
    media: album.media,
    type: album.releaseType,
  }).toEqual({
    mbid: picked.mbid,
    barcode: picked.barcode,
    label: picked.label,
    catalogNumber: picked.catalogNumber,
    country: picked.country,
    media: picked.format,
    type: picked.releaseGroupType,
  });
  expect(item.trackTotal, "its disc's tracks").toBe(picked.pairings[0].trackTotal);
});

test("an unofficial release files a download under its suggested name until undone, which takes it out of the library, and a release with no front shows its group's cover", async ({
  app,
  page,
}) => {
  test.setTimeout(J.journey);
  await app.seed.clearOwnDownloads();
  const entryId = await app.seed.downloadForReview(matchingDownload('undertow', test.info().retry));
  const undertow = matchingReleases.undertow;

  // The one release offered has no front, so its row's cover is its
  // group's, and the release's own was never asked for.
  await expect
    .poll(
      async () => {
        const entry = await settled(app, entryId);
        if (entry === undefined) return 'identifying';
        return {
          status: entry.status,
          covered: entry.candidates.filter((c) => c.artUrl !== undefined).map((c) => c.mbid),
        };
      },
      { timeout: T.fetch, message: 'the download should wait with its release and a cover for it' },
    )
    .toEqual({ status: 'pending', covered: [undertow.release] });
  const hits = await archiveHits();
  expect(hits.release(undertow.release), 'a release with no front is never asked for').toBe(0);
  expect(hits.group(undertow.group), "the group's front is").toBeGreaterThan(0);

  // What the file reads as delivered, and what the server says it reads
  // filed under the suggested name.
  const detail = await app.api.get('/review/queue/{entryId}', { path: { entryId } });
  const suggested = detail.suggestedName;
  expect(suggested, 'a download offers a suggested name').toBeDefined();
  const delivered = { title: detail.tracks[0].title, artist: detail.tracks[0].artist };
  // The track table's proposed line, "{title} ({artist})": what no other
  // answer and nothing the file reads draws.
  const filedLine = `${suggested!.title} (${suggested!.artist})`;

  const drawn = page.waitForResponse(servesArt(detail.candidates[0].artUrl!), { timeout: T.nav });
  await app.nav.enter('review');
  await openEntry(app, entryId);
  await expect(app.review.candidate(undertow.release)).toBeVisible();
  expect((await drawn).status(), "the group's cover is drawn").toBe(200);

  // Picking the suggested name and marking it unofficial shows what the
  // track will read, and the mark, before anything is pressed.
  await expect(app.review.trackRow(0)).not.toContainText(filedLine);
  await app.review.pick(app.review.suggestedAnswer());
  await expect(app.review.unofficialTag()).toBeHidden();
  await app.review.markUnofficial();
  await expect(app.review.unofficialTag()).toHaveText('Unofficial');
  await expect(app.review.trackRow(0)).toContainText(filedLine);

  await app.review.approve(entryId);
  await expect
    .poll(
      async () => {
        const entry = await settled(app, entryId);
        return entry === undefined ? undefined : { status: entry.status, filedName: entry.filedName };
      },
      { timeout: T.fetch, message: 'the entry should be filed as an unofficial release under the suggested name' },
    )
    .toEqual({ status: 'unofficial', filedName: suggested });
  const pid = (await app.api.get('/review/queue/{entryId}', { path: { entryId } })).tracks[0].pid;
  expect(pid, 'the file is in the library').toMatch(/^tr-/);
  const reads = async () => {
    const item = await app.api.tryGet('/items/{pid}', { path: { pid: pid! } });
    return item === undefined ? undefined : { title: item.title, artist: item.artist };
  };
  // Read at once: the confirmation holds its Undo for ten seconds.
  await expect
    .poll(reads, { timeout: T.step, message: 'the track should read the suggested name' })
    .toEqual(suggested);

  const album = (await app.api.get('/items/{pid}', { path: { pid: pid! } })).albumPid;
  expect(await listed(app, album!), 'its album lists it').toContain(pid);

  // The confirmation's Undo takes the song out of the library, and its
  // entry waits again, its file reading as delivered.
  await app.review.undo(entryId, app.shell.snackAction('Undo'));
  const waits = async () => {
    const entry = await settled(app, entryId);
    if (entry === undefined) return undefined;
    const [track] = entry.tracks;
    return { status: entry.status, pid: track.pid, title: track.title, artist: track.artist };
  };
  await expect
    .poll(waits, { timeout: T.fetch, message: 'the undo should send the entry back to the queue' })
    .toEqual({ status: 'pending', pid: undefined, ...delivered });
  expect(await listed(app, album!), 'the song is out of the library').not.toContain(pid);
});

test('a song joins the album its release was approved to, leaves the library when undone, and is the same song there approved again', async ({
  app,
}) => {
  test.setTimeout(J.journey);
  await app.seed.clearOwnDownloads();
  const retry = test.info().retry;
  const first = await app.seed.downloadForReview(matchingDownload('signalFire', retry));
  const second = await app.seed.downloadForReview(matchingDownload('slackWater', retry));
  const pressings = [matchingReleases.harbourLights.release, matchingReleases.harbourLightsUs.release].sort();
  for (const entryId of [first, second]) {
    await expect
      .poll(async () => (await settled(app, entryId))?.candidates.map((c) => c.mbid).sort(), {
        timeout: T.fetch,
        message: 'both pressings of the album should be offered',
      })
      .toEqual(pressings);
  }
  const entry = (entryId: string) => app.api.get('/review/queue/{entryId}', { path: { entryId } });
  const status = async (entryId: string) => (await settled(app, entryId))?.status;
  const song = async (entryId: string) => {
    const pid = (await entry(entryId)).tracks[0].pid!;
    return app.api.get('/items/{pid}', { path: { pid } });
  };

  // The first is approved as the pressing ranked second, so the other song
  // comes to it by what the library holds and not by the ranking.
  const held = (await entry(first)).candidates[1].mbid;
  const approveFirst = () =>
    app.api.post('/review/queue/{entryId}/decide', {
      path: { entryId: first },
      data: { action: 'approve', candidateMbid: held },
    });
  const reads = async (entryId: string) => {
    const { title, artist, album, albumArtist, year } = await song(entryId);
    return { title, artist, album, albumArtist, year };
  };
  await approveFirst();
  // Alone on its album, it reads the same once it was taken back and
  // approved again.
  const once = await reads(first);
  await app.api.post('/review/queue/{entryId}/revert', { path: { entryId: first } });
  await approveFirst();
  expect(await reads(first), 'approved again it reads as it did').toEqual(once);
  const album = (await song(first)).albumPid!;

  // The other's entry marks that pressing alone, and has it picked.
  await expect
    .poll(async () => {
      const e = await entry(second);
      return { best: e.best?.mbid, marks: e.candidates.map((c) => [c.mbid, c.inLibrary?.match]).sort() };
    })
    .toEqual({ best: held, marks: pressings.map((mbid) => [mbid, mbid === held ? 'release' : undefined]) });
  await app.nav.enter('review');
  await openEntry(app, second);
  await expect(app.review.candidate(held)).toHaveAccessibleName(/In your library/);
  await expect(app.review.candidate(held)).toBeChecked();

  // Approved as it stands, it is on the first one's album.
  await app.review.approve(second);
  await expect.poll(() => status(second), { timeout: T.fetch }).toBe('applied');
  const pid = (await entry(second)).tracks[0].pid!;
  expect(await listed(app, album), 'one album holds both songs').toContain(pid);
  const approved = await reads(second);

  // Undone, it is out of the library and its entry waits with the same
  // candidates. The first song stays where it was.
  await app.review.undo(second, app.shell.snackAction('Undo'));
  await expect.poll(() => status(second), { timeout: T.fetch }).toBe('pending');
  const waiting = await entry(second);
  expect(waiting.candidates.map((c) => c.mbid).sort()).toEqual(pressings);
  expect(waiting.tracks[0].pid, 'its file is in no library').toBeUndefined();
  const left = await listed(app, album);
  expect(left).not.toContain(pid);
  expect(left).toContain((await entry(first)).tracks[0].pid);

  // Approved again from the queue, it is the song it was, on that album.
  await app.nav.enter('review');
  await expect(app.review.row(second), 'the entry is back in the queue').toBeVisible();
  await openEntry(app, second);
  await expect(app.review.candidate(held)).toBeChecked();
  await app.review.approve(second);
  await expect.poll(() => status(second), { timeout: T.fetch }).toBe('applied');
  expect((await entry(second)).tracks[0].pid, 'the same song').toBe(pid);
  expect(await listed(app, album)).toContain(pid);
  expect(await reads(second), 'it reads as it did').toEqual(approved);
});

test('an approval waits for no cover: the entry says who did not answer, and the cover, the genre and the credits come after', async ({
  app,
}) => {
  test.setTimeout(J.journey);
  await app.seed.clearOwnDownloads();
  const { release, group } = matchingReleases.nightFerry;
  // From before the download, so nothing of the release is in hand. Its
  // group answers: three failures in a row would have the server leave the
  // archive alone, under the other tests too.
  await archiveAnswers(release, 'fail');
  try {
    const entryId = await app.seed.downloadForReview(matchingDownload('nightFerry', test.info().retry));
    await expect
      .poll(async () => (await settled(app, entryId))?.candidates.map((c) => c.mbid), {
        timeout: T.fetch,
        message: 'the one release should be offered',
      })
      .toEqual([release]);
    await app.nav.enter('review');
    await openEntry(app, entryId);
    await app.review.approve(entryId);
    const entry = () => app.api.get('/review/queue/{entryId}', { path: { entryId } });
    await expect.poll(async () => (await entry()).status, { timeout: T.fetch }).toBe('applied');
    const pid = (await entry()).tracks[0].pid!;
    const source = async () =>
      (await app.api.tryGet('/items/{pid}/art-roles', { path: { pid } }))?.artSource;

    // Its group's cover stands in, and its page says why.
    await expect
      .poll(async () => (await entry()).coverOwed?.providerName, { timeout: T.fetch })
      .toBe('Cover Art Archive');
    await expect
      .poll(async () => (await source())?.sourceUrl, { timeout: T.fetch })
      .toContain(`/release-group/${group}/front-1200`);
    await app.nav.open(`/review/${entryId}`, app.review.coverOwed());
    await expect(app.review.coverOwed()).toContainText('The cover is still on its way.');
    await expect(app.review.coverOwed()).toContainText('Cover Art Archive did not answer.');

    // The genre and the people wait for no cover.
    const item = () => app.api.get('/items/{pid}', { path: { pid } });
    await expect.poll(async () => (await item()).genres, { timeout: T.fetch }).toEqual(['Dream Pop']);
    const credits = (await app.api.get('/items/{pid}/metadata', { path: { pid } })).credits ?? [];
    expect(
      Object.fromEntries(credits.map((c) => [c.role, c.names])),
      'who wrote and produced it',
    ).toMatchObject({ composer: ['Tomas Reyes'], producer: ['Ines Vale'] });

    // The archive is back. The album's editor asks at once, and what the
    // approval still owed comes with it.
    await archiveAnswers(release, 'well');
    await app.metadata.openWorkbench((await item()).albumPid!);
    await app.artwork.useReleaseCover();
    await expect
      .poll(async () => (await source())?.sourceUrl, { timeout: T.fetch })
      .toContain(`/release/${release}/front-1200`);
    await expect.poll(async () => (await entry()).coverOwed, { timeout: T.fetch }).toBeUndefined();
  } finally {
    await archiveAnswers(release, 'well');
  }
});
