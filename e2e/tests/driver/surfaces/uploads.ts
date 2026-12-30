// Uploads: the add sheet, the grouping dialog, and the uploads screen.

import { expect, Locator, Request, Response } from '@playwright/test';
import { SemanticsIds, sem } from '../../semantics-ids';
import { Surface } from '../context';
import { T } from '../budgets';
import {
  clickThrough,
  clickUntilRequested,
  rectAtRest,
  requestSeen,
  typeInto,
  wheelIntoReach,
  wheelIntoView,
} from '../gestures';

export class Uploads extends Surface {
  /// The shell's add control, which an account with no upload right is
  /// never offered.
  add(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.homeAdd));
  }

  /// The file row inside the add sheet.
  fromFile(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.addUploadFile));
  }

  /// The folder row beside it, which the web build only draws because
  /// the picker port answers `canPickFolders` there.
  fromFolder(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.addUploadFolder));
  }

  /// The quota header the uploads screen draws.
  quota(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.uploadQuota));
  }

  /// The dialog that asks what the picked files are.
  mediaConfirm(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.uploadMediaConfirm));
  }

  /// Open the medium chooser on that same dialog, the click and the menu
  /// it opens as one retried unit: the dialog has only just opened.
  async openMediaType(): Promise<void> {
    const chooser = this.ctx.page.locator(sem(SemanticsIds.uploadMediaType));
    await chooser.waitFor({ timeout: T.nav });
    await clickThrough(chooser, this.mediaTypeOption('music'));
  }

  /// Answer the medium question a folder of several files opens with
  /// nothing chosen: open the chooser and take [type]'s row.
  async chooseMedia(type: string): Promise<void> {
    await this.openMediaType();
    // The menu has opened, but may still be growing into place.
    await rectAtRest(this.mediaTypeOption(type));
    await this.mediaTypeOption(type).click({ force: true });
    await this.settled();
  }

  /// The dialog after a choice that reshapes it: a medium brings the
  /// target, grouping and identify rows in, and a forced click at
  /// coordinates read while it grows lands on the barrier or Cancel. At
  /// rest once the confirm takes a press and holds one rect.
  private async settled(): Promise<void> {
    await expect(this.mediaConfirm(), 'the dialog confirms once a medium is chosen').toBeEnabled({
      timeout: T.nav,
    });
    await rectAtRest(this.mediaConfirm());
  }

  /// One row of the medium chooser, once it is open.
  mediaTypeOption(type: string): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.uploadMediaTypeOption(type)));
  }

  /// The per-submission identification switch on that same dialog.
  identify(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.uploadIdentify));
  }

  /// What the identification switch currently reads, or undefined when
  /// the engine exposes no state to read. Flutter web puts the toggled
  /// state on the semantics node's aria-checked (or an input child,
  /// depending on engine version).
  private async identifyState(): Promise<boolean | undefined> {
    const own = await this.identify().getAttribute('aria-checked');
    if (own !== null) return own === 'true';
    const input = this.identify().locator('input').first();
    if ((await input.count()) > 0) return input.isChecked();
    return undefined;
  }

  /// Confirm one picked file with identification turned off, so the
  /// entry it opens is never searched.
  async confirmWithoutIdentifying(): Promise<void> {
    await this.identify().waitFor({ timeout: T.nav });
    if ((await this.identifyState()) === undefined) {
      // No readable state on this engine: the blind toggle it always
      // was.
      await this.identify().click({ force: true });
    } else {
      // Toggled and read back rather than fired blind: under a loaded
      // run the tap can land while the dialog is still settling and
      // leave the switch on, which quietly turns "goes straight in"
      // into a queued entry. The poll retries the assertion, and the
      // click fires only on a read that confirmed the switch is still
      // on - an undefined read (the node re-creating mid-settle) just
      // polls again rather than counting as "already off".
      await expect
        .poll(
          async () => {
            const state = await this.identifyState();
            if (state === true) {
              await this.identify().click({ force: true });
            }
            return state;
          },
          {
            timeout: T.nav,
            message: 'the identification switch should read off',
          },
        )
        .toBe(false);
    }
    await this.mediaConfirm().click({ force: true });
  }

  /// Pick files through the real chooser.
  ///
  /// The chooser event is armed before the click that opens it: a native
  /// dialog is not a page element and there is no second chance to catch
  /// it once it has opened.
  async pickFiles(files: readonly string[]): Promise<void> {
    const page = this.ctx.page;
    await clickThrough(this.add(), this.fromFile());
    // Armed and awaited together. The click can throw on the node churn
    // every gesture here retries around, and a `waitForEvent` left with
    // nobody attached rejects half a minute later with no handler -
    // which support/hangprobe.ts records as taking the runner down
    // rather than failing the test.
    const [chooser] = await Promise.all([
      page.waitForEvent('filechooser'),
      this.fromFile().click({ force: true }),
    ]);
    await chooser.setFiles([...files]);
  }

  /// Pick files from the uploads screen's own add control, armed the
  /// same way as [pickFiles].
  async pickOnScreen(files: readonly string[]): Promise<void> {
    const page = this.ctx.page;
    const pick = page.locator(sem(SemanticsIds.uploadPick));
    await pick.waitFor({ timeout: T.nav });
    const [chooser] = await Promise.all([
      page.waitForEvent('filechooser'),
      pick.click({ force: true }),
    ]);
    await chooser.setFiles([...files]);
  }

  /// An upload row's status line, which says what phase it is in.
  phase(uploadId: string): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.uploadPhase(uploadId)));
  }

  /// Bring an upload row's status line fully inside the window. Rows run
  /// newest first, so sessions other workers open on the shared account
  /// push an older one down, and a refresh can carry it either way past
  /// the window, out of the semantics tree. Lost: wheel to the top, then
  /// down a step per attempt until it is built; built: wheel toward it.
  async revealPhase(uploadId: string): Promise<void> {
    const page = this.ctx.page;
    const phase = this.phase(uploadId);
    const view = page.viewportSize();
    expect(view, 'the run declares a viewport to wheel in').toBeTruthy();
    const height = view!.height;
    await page.mouse.move(view!.width / 2, height / 2);
    let searching = false;
    await expect(async () => {
      if (!(await phase.isVisible())) {
        await page.mouse.wheel(0, searching ? 600 : -1_000_000);
        searching = true;
        expect(await phase.isVisible(), 'the row is built').toBe(true);
      }
      searching = false;
      const box = await phase.boundingBox();
      expect(box, 'the row reports a box').toBeTruthy();
      if (box!.y >= 0 && box!.y + box!.height <= height) return;
      await page.mouse.wheel(0, box!.y < 0 ? -120 : 120);
      expect(false, 'the row is inside the window').toBe(true);
    }).toPass({ timeout: T.nav });
  }

  /// How many Retry controls an upload row draws, read once while its
  /// status line sits inside the window: polled, a row pushed out of the
  /// window meanwhile would read as drawing none.
  async retryCountInView(uploadId: string): Promise<number> {
    const box = await this.phase(uploadId).boundingBox();
    const height = this.ctx.page.viewportSize()?.height ?? 0;
    expect(
      box !== null && box.y >= 0 && box.y + box.height <= height,
      'the row is on screen while its Retry is counted',
    ).toBe(true);
    return this.retry(uploadId).count();
  }

  /// An upload row's Retry, offered only once its transfer gave up.
  retry(uploadId: string): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.uploadRetry(uploadId)));
  }

  /// The batch ids the account already has. An upload row is kept for a
  /// week and the account outlives the run, so what is this run's is the
  /// batch that was not here before and holds its files.
  async batchIds(): Promise<Set<string | undefined>> {
    return new Set((await this.rows()).map((r) => r.batchId));
  }

  /// Wait for the batch a pick of [files] opened (one not in [before])
  /// to stage every member under one review entry, and answer that
  /// entry's id. Other journeys open batches beside it, so rows are read
  /// back by file name.
  async stagedEntry(
    files: readonly string[],
    before: ReadonlySet<string | undefined>,
  ): Promise<string> {
    let entryId = '';
    await expect(async () => {
      const fresh = (await this.rows()).filter(
        (r) =>
          r.batchId !== undefined &&
          !before.has(r.batchId) &&
          files.includes(r.fileName),
      );
      const batchId = fresh[0]?.batchId;
      expect(batchId, 'the pick should stage under a batch of its own').toBeTruthy();
      const members = fresh.filter((r) => r.batchId === batchId && r.state === 'staged');
      expect(members.map((r) => r.fileName).sort()).toEqual([...files].sort());
      expect(members[0].reviewEntryId, 'finalize linked the entry').toBeTruthy();
      for (const m of members) expect(m.reviewEntryId).toBe(members[0].reviewEntryId);
      entryId = members[0].reviewEntryId!;
    }).toPass({ timeout: T.fetch });
    return entryId;
  }

  private async rows() {
    return (await this.ctx.api.get('/uploads', { query: { limit: 100 } })).uploads ?? [];
  }

  /// Pick a whole folder through the real chooser, armed the same way
  /// as [pickFiles], from the add control with semantics id [addId]
  /// (home's by default). Chromium answers a `webkitdirectory` chooser
  /// with one directory path and hands the page every file beneath it.
  async pickFolder(dir: string, addId?: string): Promise<void> {
    const page = this.ctx.page;
    const add = addId === undefined ? this.add() : page.locator(sem(addId));
    await clickThrough(add, this.fromFolder());
    const [chooser] = await Promise.all([
      page.waitForEvent('filechooser'),
      this.fromFolder().click({ force: true }),
    ]);
    await chooser.setFiles(dir);
  }

  /// Declare what several picked files are to each other. Only asked
  /// when there is more than one.
  async groupAs(kind: string): Promise<void> {
    const page = this.ctx.page;
    await page.locator(sem(SemanticsIds.uploadGrouping)).waitFor({ timeout: T.nav });
    await this.settled();
    const option = page.locator(sem(SemanticsIds.uploadGroupingOption(kind)));
    // The current option is left alone, and a press is retried until the
    // option reads current, as a click that landed on nothing leaves no
    // trace to wait for.
    await expect(async () => {
      if ((await option.getAttribute('aria-current', { timeout: T.step })) !== 'true') {
        await rectAtRest(option);
        await option.click({ force: true, timeout: T.step });
      }
      await expect(option).toHaveAttribute('aria-current', 'true', { timeout: T.step });
    }).toPass({ timeout: T.nav });
    await this.mediaConfirm().click({ force: true });
  }

  /// Confirm a single file, where the dialog asks only the media type.
  async confirmMedia(): Promise<void> {
    await this.mediaConfirm().click({ force: true });
  }

  /// Drop a real file onto the canvas.
  ///
  /// Through CDP, so the browser builds the drag store from the host
  /// path and the web plugin's entry traversal sees a genuine file entry
  /// - a synthetic DataTransfer hands it null. Dispatched as a retried
  /// unit, like clickThrough: the canvas can swallow a drop while the
  /// engine is mid-frame, and a missed drop leaves no state behind, so
  /// dropping again is safe.
  async dropFile(file: string): Promise<void> {
    const page = this.ctx.page;
    const client = await page.context().newCDPSession(page);
    const size = page.viewportSize();
    expect(size, 'the run declares a viewport to drop into').toBeTruthy();
    const x = size!.width / 2;
    const y = size!.height / 2;
    const data = { items: [], files: [file], dragOperationsMask: 1 };
    const dialog = this.mediaConfirm();
    await expect(async () => {
      if (!(await dialog.isVisible())) {
        await client.send('Input.dispatchDragEvent', { type: 'dragEnter', x, y, data });
        await client.send('Input.dispatchDragEvent', { type: 'dragOver', x, y, data });
        await client.send('Input.dispatchDragEvent', { type: 'drop', x, y, data });
      }
      await dialog.waitFor({ timeout: T.step });
    }).toPass({ timeout: T.fetch });
  }

  /// Open the Add from URL dialog from the Music screen.
  async openAddFromUrl(): Promise<void> {
    await clickThrough(this.control(SemanticsIds.musicAdd), this.control(SemanticsIds.addFromUrl));
    await clickThrough(this.control(SemanticsIds.addFromUrl), this.control(SemanticsIds.acquireUrl));
  }

  /// The link field of that dialog.
  acquireUrl(): Locator {
    return this.control(SemanticsIds.acquireUrl);
  }

  /// The input inside it, the node that carries the field's error as its
  /// description.
  acquireUrlInput(): Locator {
    return this.acquireUrl().locator('input');
  }

  /// Type [url] into the open dialog and send it, answering the server's
  /// reply to the acquisition.
  async sendUrl(url: string): Promise<Response> {
    await typeInto(this.ctx.page, this.acquireUrl(), url);
    return this.download();
  }

  /// Send what the open dialog holds, answering the server's reply.
  async download(): Promise<Response> {
    const page = this.ctx.page;
    const isAcquire = (r: Request) => r.url().endsWith('/acquisitions') && r.method() === 'POST';
    const answered = page.waitForResponse((r) => isAcquire(r.request()), { timeout: T.fetch });
    await clickUntilRequested(page, this.control(SemanticsIds.acquireSubmit), isAcquire);
    return answered;
  }

  /// The switch that makes a playlist from the link's, which the dialog
  /// offers for a music playlist, and what that switch being on adds: the
  /// name's field and whether the playlist is kept in sync.
  playlistCopy(): Locator {
    return this.control(SemanticsIds.acquirePlaylistCopy);
  }

  private playlistNameInput(): Locator {
    return this.control(SemanticsIds.acquirePlaylistName).locator('input');
  }

  playlistSync(): Locator {
    return this.control(SemanticsIds.acquirePlaylistSync);
  }

  /// A queued message that offers somewhere to go: with its action under
  /// it, its words are a group's name rather than a text of their own.
  queuedMessage(words: RegExp): Locator {
    return this.ctx.page.getByRole('group', { name: words });
  }

  /// The queued message's way to the playlist made with the download.
  madePlaylistOpen(): Locator {
    return this.control(SemanticsIds.acquirePlaylistOpen);
  }

  /// Type a list's link into the open dialog and wait for it to offer a
  /// playlist, which it does once the server has said what the link names.
  /// A send before that asks for none.
  async offerPlaylist(url: string): Promise<void> {
    await typeInto(this.ctx.page, this.acquireUrl(), url);
    await this.playlistCopy().waitFor({ timeout: T.nav });
  }

  /// Turn the playlist switch on. What a link offers stands at the foot of
  /// the dialog, which a short window scrolls, so it is wheeled into reach
  /// first, as are the name and the sync switch it brings.
  async makePlaylist(): Promise<void> {
    await wheelIntoReach(this.ctx.page, this.playlistCopy());
    await clickThrough(this.playlistCopy(), this.playlistNameInput());
  }

  /// The name field, focused so that it can be read: the web engine fills
  /// a field's element only while it is edited, so one the app filled in
  /// reads empty until then.
  async focusPlaylistName(): Promise<Locator> {
    const input = this.playlistNameInput();
    await wheelIntoReach(this.ctx.page, input);
    await input.click({ timeout: T.step });
    await expect(input).toBeFocused({ timeout: T.step });
    return input;
  }

  async renamePlaylist(name: string): Promise<void> {
    await typeInto(this.ctx.page, this.control(SemanticsIds.acquirePlaylistName), name);
  }

  /// Turn the sync switch on, pressed again only once a press has had its
  /// time to show.
  async keepInSync(): Promise<void> {
    const toggle = this.playlistSync();
    await wheelIntoReach(this.ctx.page, toggle);
    await clickThrough(toggle, toggle.and(this.ctx.page.locator('[aria-checked="true"]')));
  }

  /// One task's row on the Tasks screen.
  taskRow(id: string): Locator {
    return this.control(SemanticsIds.taskRow(id));
  }

  /// Ask a running task to stop from its row. A task with review entries
  /// staged asks first, and the dialog is confirmed; one with nothing
  /// staged stops without asking.
  async cancelTask(id: string): Promise<void> {
    const cancel = this.control(SemanticsIds.taskCancel(id));
    const confirmation = this.control(SemanticsIds.taskCancelConfirm);
    // Library jobs listed above can land after the row and push it off the
    // screen, where its controls have no node: wheel the control into view,
    // then into reach for the click.
    await wheelIntoView(this.ctx.page, cancel, { by: 300 });
    await wheelIntoReach(this.ctx.page, cancel);
    // Only the server's answer ends this. The confirmation's modal drops the
    // covered route's nodes before its own button is visible, so the row's
    // control being gone says nothing about whether anything was asked.
    const page = this.ctx.page;
    const isCancel = (r: Request) =>
      r.method() === 'POST' && r.url().endsWith(`/tools/tasks/${id}/cancel`);
    const answered = page.waitForResponse((r) => isCancel(r.request()), { timeout: 0 }).catch(() => null);
    const sent = requestSeen(page, isCancel);
    let finished: string | undefined;
    // A click loop, so never inside another `toPass`. The press is repeated
    // while nothing has asked and no dialog is up; one with nothing staged
    // sends the request itself.
    await expect(async () => {
      if (sent() || (await confirmation.isVisible())) return;
      if ((await cancel.count()) > 0) {
        await cancel.click({ timeout: 2_000, force: true }).catch(() => {});
      }
      await expect
        .poll(async () => sent() || (await confirmation.isVisible()) || (await cancel.count()) === 0, {
          timeout: T.step,
          message: 'the press should ask to confirm or send the cancel',
        })
        .toBe(true);
      if (sent() || (await confirmation.isVisible())) return;
      // The control is gone with no dialog yet: either the modal is still
      // coming up, or the task ended before the press landed.
      const task = await this.ctx.api.get('/tools/tasks/{taskId}', { path: { taskId: id } });
      if (['done', 'failed', 'canceled', 'parked'].includes(task.state)) {
        finished = task.state;
        return;
      }
      throw new Error('the cancel control is gone and no dialog is up yet');
    }).toPass({ timeout: T.nav });
    if (finished !== undefined) {
      throw new Error(
        `task ${id} was already ${finished} when the cancel press landed: it did not stop part way`,
      );
    }
    if (!sent()) {
      await clickUntilRequested(page, confirmation, isCancel);
    }
    let timer: ReturnType<typeof setTimeout> | undefined;
    const silent = new Promise<null>((resolve) => {
      timer = setTimeout(() => resolve(null), T.fetch);
    });
    const response = await Promise.race([answered, silent]).finally(() => clearTimeout(timer));
    expect(response, `the cancel of task ${id} should be answered`).not.toBeNull();
    expect(response!.status(), `the cancel of task ${id} is accepted`).toBe(200);
  }
}
