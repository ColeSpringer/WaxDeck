import { test, expect } from './fixtures';
import type { Request } from '@playwright/test';
import * as fs from 'node:fs';
import * as path from 'node:path';
import { isDeepStrictEqual } from 'node:util';
import type { components } from './api-types';
import { J, T, retryCatalogBusy } from './driver';
import type { App } from './driver';
import { clickThrough, clickToward, clickUntilRequested } from './driver/gestures';
import { SemanticsIds } from './semantics-ids';

type EntityFold = components['schemas']['EntityFold'];

// Four journeys over an album of this run's own, imported through the
// upload pipeline. Its genres: one added to both tracks, one of which has
// another of its own. The release workbench: open it, edit one member in
// the pane, bulk-write the pair, and rename the release in place. The
// artist: credit the pair to a name of the run's own, rename that artist
// from their page, and read the new name on the page and in the index
// behind it. A track: given a start and an end, and made whole again.
// Everything mutated here entered the library through this
// spec, so no shared fixture is renamed out from under a sibling worker.

// In order, in one worker: the later journeys take the pair the first
// imported. Not serial mode: each reads green or red on its own.
test.describe.configure({ mode: 'default' });

const uploadSrc = (name: string) =>
  path.join(__dirname, '..', '.run', 'upload-src', name);

/// Upload the meridian pair (this journey's own fixture album - the
/// lantern pair belongs to the manual-upload journey, whose import
/// would find this one already holding the destination) as one album
/// batch and import it as-is,
/// answering the member pids and the album entity they grouped onto.
/// The file names are stamped per run so a reused stack's earlier
/// copies never collide with this run's accounting.
async function importOwnAlbum(
  app: App,
  stamp: string,
): Promise<{ albumPid: string; trackPids: string[] }> {
  const batch = await app.api.post('/uploads/batches', {
    data: { grouping: 'album', mediaType: 'music' },
  });
  for (const src of ['meridian-one.mp3', 'meridian-two.mp3']) {
    const bytes = fs.readFileSync(uploadSrc(src));
    const up = await app.api.post('/uploads', {
      data: {
        fileName: `workbench-${stamp}-${src}`,
        sizeBytes: bytes.length,
        mediaType: 'music',
        batchId: batch.id,
      },
    });
    const put = await app.api.raw.put('/uploads/{uploadId}/data', {
      path: { uploadId: up.id },
      query: { offset: 0 },
      headers: { 'content-type': 'application/octet-stream' },
      // The generated types only model JSON bodies; this endpoint takes
      // raw bytes, which Playwright sends verbatim for a Buffer.
      data: bytes as never,
    });
    expect(put.ok(), 'the chunk should land').toBeTruthy();
    await app.api.post('/uploads/{uploadId}/complete', {
      path: { uploadId: up.id },
    });
  }
  const done = await app.api.post('/uploads/batches/{batchId}/complete', {
    path: { batchId: batch.id },
  });
  const entryId = done.reviewEntryIds?.[0];
  expect(entryId, 'the batch should open one album entry').toBeTruthy();

  await expect
    .poll(
      async () => {
        const entry = await app.api.tryGet('/review/queue/{entryId}', {
          path: { entryId: entryId! },
        });
        if (entry === undefined) return 'missing';
        return entry.identifying ? 'identifying' : entry.status;
      },
      { timeout: T.fetch, message: 'the entry should settle to pending' },
    )
    .toBe('pending');
  await retryCatalogBusy(() =>
    app.api.post('/review/queue/{entryId}/decide', {
      path: { entryId: entryId! },
      data: { action: 'as-is' },
    }),
  );

  // The import fills the entry's tracks with their catalog pids. A pair an
  // earlier worker imported is added no second time, and the entry names the
  // tracks it is a copy of: a failure restarts the worker, and the journeys
  // after it go on with the same pair.
  let trackPids: string[] = [];
  await expect
    .poll(
      async () => {
        const entry = await app.api.tryGet('/review/queue/{entryId}', {
          path: { entryId: entryId! },
        });
        trackPids = (entry?.tracks ?? [])
          .map((t) => t.pid ?? t.duplicate?.itemPid)
          .filter((p): p is string => p !== undefined);
        return trackPids.length;
      },
      { timeout: T.fetch, message: 'both members should enter the library' },
    )
    .toBe(2);

  let albumPid = '';
  await expect
    .poll(
      async () => {
        const item = await app.api.tryGet('/items/{pid}', {
          path: { pid: trackPids[0] },
        });
        albumPid = item?.albumPid ?? '';
        return albumPid;
      },
      { timeout: T.fetch, message: 'the members should group as a release' },
    )
    .toMatch(/^al-/);
  return { albumPid, trackPids };
}

/// The run's own pair, imported once a worker. A journey run alone imports
/// it itself.
let own: Promise<{ albumPid: string; trackPids: string[] }> | undefined;
const ownAlbum = (app: App, stamp: string) =>
  (own ??= importOwnAlbum(app, stamp));

/// Every folded name, all pages of it.
async function allFolds(app: App): Promise<EntityFold[]> {
  const folds: EntityFold[] = [];
  let cursor: string | undefined;
  do {
    const page = await app.api.get('/library/folds', {
      query: { cursor, limit: 500 },
    });
    folds.push(...page.folds);
    cursor = page.nextCursor;
  } while (cursor !== undefined);
  return folds;
}

test('an album takes a genre on every track, and each track keeps its own', async ({ app }) => {
  const { albumPid, trackPids } = await ownAlbum(app, Date.now().toString(36));
  const genres = async () => {
    const held: (string | undefined)[] = [];
    for (const pid of trackPids) {
      const item = await app.api.get('/items/{pid}/metadata', { path: { pid } });
      held.push(item.fields?.genre);
    }
    return held;
  };
  for (const [i, genre] of ['Rock; Dub', 'Rock'].entries()) {
    await app.api.patch('/items/{pid}/metadata', {
      path: { pid: trackPids[i] },
      data: { fields: { genre }, force: true },
    });
  }

  await app.metadata.openWorkbench(albumPid);
  await app.metadata.intoView(app.metadata.genresApply(), app.metadata.pane());
  const section = app.metadata.albumGenres();
  await expect(section).toContainText('Dub · 1 of 2', { timeout: T.fetch });
  // Under its other name.
  await app.metadata.addGenre('Hip Hop', 'rap');
  await expect(section).toContainText('Adds Hip Hop to 2 tracks');
  await app.metadata.intoView(app.metadata.genresApply(), app.metadata.pane());
  await app.metadata.genresApply().click({ timeout: T.step });
  await expect.poll(genres, { timeout: T.fetch }).toEqual(['Rock; Dub; Hip Hop', 'Rock; Hip Hop']);
  await expect(section).not.toContainText('Adds Hip Hop');
  await expect(section).toContainText('Dub · 1 of 2');
});

test('the workbench edits a member, bulk-writes the pair, and renames the release in place', async ({ app, page }) => {
  test.setTimeout(J.journey);
  const stamp = Date.now().toString(36);
  const { albumPid, trackPids } = await ownAlbum(app, stamp);
  // A try before this one locked what it wrote in bulk.
  for (const pid of trackPids) {
    await app.api.put('/items/{pid}/locks', {
      path: { pid },
      data: { fields: ['comment', 'track_total'], locked: false },
    });
  }

  await app.metadata.openWorkbench(albumPid);
  // The release opens on its own pane: the album entity form.
  await expect(app.metadata.albumEditor()).toBeVisible({ timeout: T.fetch });

  // A member's row swaps its editor into the pane.
  await clickThrough(
    app.metadata.trackRow(trackPids[0]),
    app.metadata.itemField('title'),
  );

  // Check both members and bulk-write a comment and a track total
  // through one batch. A long press starts the selection, the same
  // gesture as on touch; the second row joins by tap, and the pane's own
  // heading is the proof both are in.
  await app.metadata.hold(app.metadata.trackRow(trackPids[0]));
  await app.metadata.bulkPane().waitFor({ timeout: T.step });
  // One attempt, not a retried click: a second click would toggle the
  // check back off. The pane's heading proves both members are in.
  await clickToward(app.metadata.trackRow(trackPids[1]), {
    shows: app.metadata.bulkPane().getByText('Edit 2 tracks').first(),
  });
  const comment = `workbench pass ${stamp}`;
  await app.metadata.intoView(
    app.metadata.bulkField('comment'),
    app.metadata.bulkPane(),
  );
  await app.metadata.type(app.metadata.bulkField('comment'), comment);
  await app.metadata.intoView(
    app.metadata.bulkField('track_total'),
    app.metadata.bulkPane(),
  );
  await app.metadata.type(app.metadata.bulkField('track_total'), '2');
  // Goal first, then the click: a landed save disables the button, so
  // a retry that leads with the click would wait on a control that is
  // never coming back. The server's own record is the goal.
  const written = async (pid: string) => {
    const fields = (
      await app.api.tryGet('/items/{pid}/metadata', { path: { pid } })
    )?.fields;
    return [fields?.comment, fields?.track_total];
  };
  await expect(async () => {
    if ((await written(trackPids[0]))[0] === comment) return;
    await app.metadata.bulkSave().click({ timeout: T.step });
    expect((await written(trackPids[0]))[0]).toBe(comment);
  }).toPass({ timeout: T.fetch });
  for (const pid of trackPids) {
    await expect
      .poll(() => written(pid), {
        timeout: T.fetch,
        message: 'the bulk comment and total should reach both members',
      })
      .toEqual([comment, '2']);
  }

  // The album row leaves the selection and returns the release's own
  // form to the pane, in one move.
  await clickThrough(app.metadata.albumRow(), app.metadata.albumEditor());

  // The pane's fetch previews before it applies: on a server with no
  // injected providers the sheet opens on its empty state, and
  // cancelling it writes nothing. Driven on this spec's own member so
  // no shared fixture is enriched. A taller viewport instead of a
  // wheel: the lyrics box sits mid-pane and swallows wheel events that
  // pass over it, so scrolling to the button under the default height
  // stalls on exactly this editor.
  await clickThrough(
    app.metadata.trackRow(trackPids[1]),
    app.metadata.itemField('title'),
  );
  const view = page.viewportSize();
  await page.setViewportSize({ width: view!.width, height: 2400 });
  await clickThrough(app.metadata.enrichButton(), app.metadata.previewSheet());
  await clickToward(app.metadata.previewCancel(), {
    gone: app.metadata.previewSheet(),
  });
  await page.setViewportSize(view!);

  // The artist behind the release opens its own editor at the same
  // metadata location. Render only: the artist entity is keyed by
  // name, so a save here could cross another worker's assertions. The
  // pid is asserted, not gated on - inside an if this whole block
  // would silently no-op green.
  const member = await app.api.get('/items/{pid}', {
    path: { pid: trackPids[0] },
  });
  expect(member.artistPid, 'an imported member names its artist').toBeTruthy();
  await app.metadata.openEntityEditor(member.artistPid!);
  await app.metadata.itemField('sort').waitFor({ timeout: T.fetch });
  await app.metadata.openWorkbench(albumPid);
  // Back on the release's own form for the rename below, whichever
  // branch ran: a reload lands there, and the row click is one move
  // from the member's editor.
  await clickThrough(app.metadata.albumRow(), app.metadata.albumEditor());

  // Rename the release. The rewrite moves every member at once through
  // the entity rename, so the album keeps its pid and the workbench
  // stays where it is.
  const renamed = `Workbench Rename ${stamp}`;
  await app.metadata.intoView(
    app.metadata.rewriteField('album'),
    app.metadata.pane(),
  );
  await app.metadata.type(app.metadata.rewriteField('album'), renamed);
  await app.metadata.intoView(
    app.metadata.rewriteApply(),
    app.metadata.pane(),
  );
  await clickThrough(app.metadata.rewriteApply(), app.metadata.rewriteConfirm());
  await clickToward(app.metadata.rewriteConfirm(), {
    gone: app.metadata.rewriteConfirm(),
  });

  // The release took the new title without moving: the row survives a
  // rename that covers every member, which is what keeps its artwork,
  // pins and play history attached.
  await expect
    .poll(
      async () => {
        const fresh = await app.api.tryGet('/albums/{pid}', {
          path: { pid: albumPid },
        });
        return fresh?.title ?? '';
      },
      { timeout: T.fetch, message: 'the rewrite should rename the release' },
    )
    .toBe(renamed);
  const member0 = await app.api.get('/items/{pid}', {
    path: { pid: trackPids[0] },
  });
  expect(member0.albumPid, 'the members stayed on the album').toBe(albumPid);
  await expect
    .poll(() => app.nav.location(), {
      timeout: T.nav,
      message: 'the workbench should stay on the renamed release',
    })
    .toContain(`/metadata/${albumPid}`);

  // The rewrite locks what it writes, so the release's old name now
  // folds into it, and so does its group's. Health lists the release's
  // fold beside it and Unfold releases it. Found by this run's own pid
  // and title, so no fold another worker leaves is touched.
  const folds = await allFolds(app);
  const fold = folds.find(
    (f) => f.entityType === 'album' && f.entityPid === albumPid,
  );
  expect(fold, 'the locked rewrite should fold the old name').toBeTruthy();
  await app.nav.enter('health');
  const row = app.admin.control(SemanticsIds.foldRow('album', fold!.key));
  await app.admin.intoView(row);
  await expect(row).toContainText(fold!.spelling);
  await expect(row).toContainText(renamed);
  // The unfold takes the library's files: a sibling's import or edit can
  // hold them as Confirm lands, which refuses it as catalog-busy with the
  // dialog gone, so it is asked for again once the holder ends.
  const confirm = app.admin.control(SemanticsIds.foldUnfoldConfirm);
  const isUnfold = (r: Request) => r.url().endsWith('/library/folds/unfold') && r.method() === 'POST';
  for (let attempt = 1; ; attempt++) {
    await clickThrough(
      app.admin.control(SemanticsIds.foldUnfold('album', fold!.key)),
      confirm,
    );
    const answered = app.page.waitForResponse((r) => isUnfold(r.request()), { timeout: T.fetch });
    await clickUntilRequested(app.page, confirm, isUnfold);
    const response = await answered;
    if (response.status() === 409 && (await response.json()).code === 'catalog-busy' && attempt < 5) {
      await expect
        .poll(
          async () => {
            const list = await app.api.get('/jobs', { query: { limit: 50 } });
            return (list.jobs ?? []).filter((j) => j.state === 'running').length;
          },
          { timeout: T.fetch, message: 'the catalog job holding the files should end' },
        )
        .toBe(0);
      continue;
    }
    expect(response.status(), 'the unfold should start').toBe(202);
    break;
  }
  await expect
    .poll(
      async () =>
        (await allFolds(app)).some(
          (f) => f.entityType === 'album' && f.key === fold!.key,
        ),
      { timeout: T.fetch, message: 'the unfold should release the name' },
    )
    .toBe(false);
  await expect(row).toBeHidden();
});

test('a track given a start and an end is as long as its trim on its row, and whole again once they are taken off', async ({ app, page }) => {
  test.setTimeout(J.journey);
  const { trackPids } = await ownAlbum(app, Date.now().toString(36));
  const pid = trackPids[0];
  const trimOf = async () =>
    (await app.api.get('/items/{pid}/metadata', { path: { pid } })).trim;
  // Goal first, then the click, as for the bulk save.
  const save = async (wanted: Awaited<ReturnType<typeof trimOf>>) =>
    expect(async () => {
      if (!isDeepStrictEqual(await trimOf(), wanted)) {
        await app.metadata.save().click({ timeout: T.step });
      }
      expect(await trimOf()).toEqual(wanted);
    }).toPass({ timeout: T.fetch });

  // A try before this one may have left its trim on.
  if ((await trimOf()) !== undefined) {
    await app.api.put('/items/{pid}/trim', { path: { pid }, data: { startMs: 0, endMs: 0 } });
  }

  // Tall enough for the form to show whole: wheeling down it takes longer
  // than a wheel into view is given.
  await page.setViewportSize({ width: page.viewportSize()!.width, height: 2400 });
  await app.metadata.openEditor(pid);
  await app.metadata.intoView(app.metadata.trimOpen());
  await clickThrough(app.metadata.trimOpen(), app.metadata.trimStart());
  await app.metadata.type(app.metadata.trimStart(), '2.5');
  await app.metadata.type(app.metadata.trimEnd(), '6.5');
  await save({ startMs: 2500, endMs: 6500 });

  // The first of the pair, whose file runs seven seconds.
  await app.music.openAlbumOf(pid);
  await expect(app.music.entry(0)).toContainText('0:04', { timeout: T.fetch });

  await app.metadata.openEditor(pid);
  await app.metadata.intoView(app.metadata.trimClear());
  await app.metadata.trimClear().click({ timeout: T.step });
  await save(undefined);
  await app.music.openAlbumOf(pid);
  await expect(app.music.entry(0)).toContainText('0:07', { timeout: T.fetch });
});

const artistRename = async ({ app }: { app: App }) => {
  test.setTimeout(J.journey);
  const stamp = Date.now().toString(36);
  const { trackPids } = await ownAlbum(app, stamp);

  // An artist of this run's own, since an artist is keyed by name and
  // the fixture's is every run's: the pair is credited to a name only
  // this run has, which makes the artist the rename below is free to
  // move. Named to file at the top of the index. Forced, because the
  // pair may come from this journey's run before, whose rename locked
  // the artist.
  const artist = `A Workbench Artist ${stamp}`;
  const artistRenamed = `A Workbench Renamed ${stamp}`;
  for (const pid of trackPids) {
    await retryCatalogBusy(() =>
      app.api.patch('/items/{pid}/metadata', {
        path: { pid },
        data: { fields: { artist }, force: true },
      }),
    );
  }
  const creditOf = async (pid: string) =>
    (await app.api.tryGet('/items/{pid}', { path: { pid } }))?.artist ?? '';
  await expect
    .poll(() => creditOf(trackPids[0]), {
      timeout: T.fetch,
      message: 'the pair should be credited to the run\'s own artist',
    })
    .toBe(artist);

  // Index, the artist's page from its row, the editor from the page's
  // overflow: the page was opened with the row's label, and both it and
  // the index stay mounted under the editor.
  await app.nav.enter('artists');
  await app.music.openArtist(artist);
  await app.music.editEntity(app.metadata.entityEditor());
  const renameField = app.metadata.control(SemanticsIds.entityRenameField('name'));
  await app.metadata.intoView(renameField);
  await app.metadata.type(renameField, artistRenamed);
  const renameApply = app.metadata.control(SemanticsIds.entityRenameApply);
  const renameConfirm = app.metadata.control(SemanticsIds.entityRenameConfirm);
  await app.metadata.intoView(renameApply);
  await clickThrough(renameApply, renameConfirm);
  await clickToward(renameConfirm, { gone: renameConfirm });
  for (const pid of trackPids) {
    await expect
      .poll(() => creditOf(pid), {
        timeout: T.fetch,
        message: 'the rename should move every crediting track',
      })
      .toBe(artistRenamed);
  }

  // Back on the artist's page: titled by the artist as they are now,
  // not by the label the page was opened with.
  await app.nav.arrow(app.music.entityShuffle());
  await expect(app.music.text(artistRenamed)).toBeVisible({ timeout: T.assert });
  await expect(app.music.text(artist)).toHaveCount(0, { timeout: T.assert });

  // And the index behind it lists them under the new name.
  await app.nav.arrow(app.music.control(SemanticsIds.listSort('artists')));
  await expect(
    app.music.indexRow(artistRenamed),
    'the index row should take the new name',
  ).toHaveCount(1, { timeout: T.fetch });
  await expect(app.music.indexRow(artist)).toHaveCount(0, { timeout: T.assert });

  // The rename locks what it writes, so the old name folds into the
  // artist; released, as the release's was.
  const artistFolds = (await allFolds(app)).filter(
    (f) => f.entityType === 'artist' && f.entityName === artistRenamed,
  );
  if (artistFolds.length > 0) {
    await retryCatalogBusy(() =>
      app.api.post('/library/folds/unfold', {
        data: { entityType: 'artist', keys: artistFolds.map((f) => f.key) },
      }),
    );
  }
};

test('an artist renamed from their page reads under the new name on the page and in the index behind it', artistRename);

// The same rename typed and applied after the tree was turned on late, as
// a screen reader does on a page that booted without it.
test.describe('with the tree turned on late, as a screen reader does', () => {
  test.use({ semantics: 'reader' });

  test('an artist renamed from their page reads under the new name on the page and in the index behind it', artistRename);
});
