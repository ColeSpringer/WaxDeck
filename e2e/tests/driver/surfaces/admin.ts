// The admin console: its section list, and the surfaces behind it.

import { expect, Locator } from '@playwright/test';
import { SemanticsIds, sem } from '../../semantics-ids';
import { Surface } from '../context';
import { T } from '../budgets';
import { DEST, loaded } from '../nav';
import {
  chooseFromMenu,
  clickOnceForAnswer,
  clickThrough,
  clickUntilGone,
  clickUntilRequested,
  rectAtRest,
  typeInto,
  typeOnce,
  wheelIntoReach,
  wheelIntoView,
} from '../gestures';

export class Admin extends Surface {
  /// Wheel a control of the console to where a click lands on it. A row
  /// below the fold publishes no node until it is wheeled into being.
  async intoView(target: Locator): Promise<void> {
    if (!(await target.isVisible())) await wheelIntoView(this.ctx.page, target);
    await wheelIntoReach(this.ctx.page, target);
  }

  /// Make an invite noted `note` from People, everything else as offered,
  /// and answer the link the dialog shows this once.
  async makeInvite(note: string): Promise<string> {
    const page = this.ctx.page;
    const field = this.control(SemanticsIds.inviteNote);
    const make = this.control(SemanticsIds.inviteCreate);
    const link = this.control(SemanticsIds.inviteLink);
    await clickThrough(this.control(SemanticsIds.personAdd), field);
    await typeInto(page, field, note);
    await this.intoView(make);
    await clickThrough(make, link);
    const said = await link.evaluate((el) =>
      [el.getAttribute('aria-label'), el.textContent].join(' '),
    );
    await clickUntilGone(this.control(SemanticsIds.inviteLinkDone));
    return /https?:\/\/\S+/.exec(said)?.[0] ?? said;
  }

  /// Import an archive through the backups screen's own control. The
  /// chooser event is armed before the click: a native dialog is not a
  /// page element, and there is no second chance once it is up.
  async importBackup(zipPath: string): Promise<void> {
    const page = this.ctx.page;
    const control = page.locator(sem(SemanticsIds.backupImport));
    // Armed and awaited together, so a click that throws cannot leave
    // the chooser promise rejecting later with nobody attached.
    const [chooser] = await Promise.all([
      page.waitForEvent('filechooser'),
      control.click({ force: true }),
    ]);
    await chooser.setFiles(zipPath);
  }

  /// Have the backups take a library's files, as the saved plan. By what
  /// the server holds, since a press on a switch that landed twice undoes
  /// itself.
  async backUpFilesOf(library: string): Promise<void> {
    const page = this.ctx.page;
    const toggle = this.control(SemanticsIds.backupLibrary(library));
    const planned = async () =>
      (await this.ctx.api.get('/admin/settings')).backupPlan?.libraries?.includes(library) ?? false;
    await this.intoView(toggle);
    await expect(async () => {
      if (await planned()) return;
      await wheelIntoReach(page, toggle);
      await clickOnceForAnswer(
        page,
        toggle,
        (r) => r.url().endsWith('/admin/settings') && r.request().method() !== 'GET',
      );
      expect(await planned()).toBe(true);
    }).toPass({ timeout: T.fetch });
  }

  /// Press Back up now and answer the backup it started.
  async backUpNow(): Promise<string> {
    const page = this.ctx.page;
    const press = this.control(SemanticsIds.backupCreate);
    let id = '';
    await this.intoView(press);
    await expect(async () => {
      await wheelIntoReach(page, press);
      const started = await clickOnceForAnswer(
        page,
        press,
        (r) => r.url().endsWith('/admin/backups') && r.request().method() === 'POST',
      );
      expect(started?.status()).toBe(202);
      id = ((await started!.json()) as { id: string }).id;
    }).toPass({ timeout: T.fetch });
    return id;
  }

  /// Put a library's files back from a backup, through its row's menu.
  async restoreFiles(backupId: string): Promise<void> {
    const row = this.control(SemanticsIds.backupMenu(backupId));
    const confirm = this.control(SemanticsIds.restoreFilesConfirm);
    await this.intoView(row);
    await chooseFromMenu(row, this.control(SemanticsIds.backupMenuAction('restore-files', backupId)), {
      settled: confirm,
    });
    await clickUntilRequested(
      this.ctx.page,
      confirm,
      (r) => r.url().endsWith(`/admin/backups/${backupId}/restore-files`) && r.method() === 'POST',
    );
  }

  /// Cancel the backup that is running, from its row.
  async cancelBackup(backupId: string): Promise<void> {
    const cancel = this.control(SemanticsIds.backupCancel(backupId));
    await this.intoView(cancel);
    await clickUntilRequested(
      this.ctx.page,
      cancel,
      (r) => r.url().endsWith(`/admin/backups/${backupId}/cancel`) && r.method() === 'POST',
    );
  }

  /// Leave the first-run wizard: Skip, retried until the console is a
  /// console.
  ///
  /// Skip shares its card with the step's own doors, and the card
  /// rebuilds as the scan behind it advances - title, blurb and actions
  /// all change together - so the rect resolved for Skip is stale by
  /// the dispatch and the press lands on whatever door is drawn there
  /// now. One of those doors opens the review queue, which navigates -
  /// so a missed press is recovered through the console's own location,
  /// where the wizard, still unskipped, comes back with a Skip that can
  /// be pressed again. The at-rest read closes most of the rebuild
  /// window; the settled guard means a press that landed never fires
  /// twice.
  async skipWizard(): Promise<void> {
    const page = this.ctx.page;
    const skip = this.control(SemanticsIds.adminWizardSkip);
    const settled = this.control(SemanticsIds.adminTile('health'));
    await expect(async () => {
      if (await settled.isVisible()) return;
      if (!(await skip.isVisible())) {
        await page.goto(DEST.admin.path);
        await loaded(page);
        await DEST.admin.arrival(page).waitFor({ timeout: T.nav });
        if (await settled.isVisible()) return;
        await skip.waitFor({ timeout: T.step });
      }
      await rectAtRest(skip);
      await skip.click({ timeout: 2_000, force: true }).catch(() => {});
      await settled.waitFor({ timeout: T.step });
    }).toPass({ timeout: T.fetch });
  }

  /// Fills the libraries screen's add form and submits it, retried against
  /// the POST since the table above can move the button. A duplicate name
  /// answers 409, which counts as created. `typeOnce`: one deadline only.
  async addLibrary(who: { name: string; path: string }): Promise<void> {
    const page = this.ctx.page;
    const submit = page.locator(sem(SemanticsIds.librarySubmit));
    await expect(async () => {
      await typeOnce(page, page.locator(sem(SemanticsIds.libraryName)), who.name);
      await typeOnce(page, page.locator(sem(SemanticsIds.libraryPath)), who.path);
      await wheelIntoReach(page, submit);
      // Armed and awaited together, so a click that throws orphans no wait.
      const [answered] = await Promise.all([
        page.waitForResponse(
          (r) => r.url().includes('/libraries') && r.request().method() === 'POST',
          { timeout: T.step },
        ),
        submit.click({ timeout: T.step }),
      ]);
      expect(answered.ok() || answered.status() === 409).toBe(true);
    }).toPass({ timeout: T.fetch });
  }
}
