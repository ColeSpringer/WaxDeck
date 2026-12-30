// The review queue: the keyboard-first curation surface.

import { Locator, Request } from '@playwright/test';
import {
  SEMANTICS_ATTRIBUTE,
  SemanticsIds,
  SemanticsIdPrefixes,
  sem,
  semPrefix,
} from '../../semantics-ids';
import { Surface } from '../context';
import { T } from '../budgets';
import { clickThrough, clickUntilRequested, typeInto } from '../gestures';

/// A request the page sends about one entry: `decide` or `revert`.
const entryCall = (entryId: string, verb: 'decide' | 'revert') => (req: Request) =>
  req.method() === 'POST' && new URL(req.url()).pathname.endsWith(`/review/queue/${entryId}/${verb}`);

export class Review extends Surface {
  row(entryId: string): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.reviewRow(entryId)));
  }

  /// The entry ids of the queue's rows on screen, top to bottom.
  async rowIds(): Promise<string[]> {
    const rows = this.ctx.page.locator(semPrefix(SemanticsIdPrefixes.reviewRow));
    await rows.first().waitFor({ timeout: T.nav });
    const found = (await rows.evaluateAll(
      (els, attribute) =>
        els.map((e) => ({
          id: e.getAttribute(attribute) ?? '',
          top: e.getBoundingClientRect().top,
        })),
      SEMANTICS_ATTRIBUTE,
    )) as { id: string; top: number }[];
    return found
      .sort((a, b) => a.top - b.top)
      .map((row) => row.id.slice(SemanticsIdPrefixes.reviewRow.length));
  }

  /// The entry pane beside the queue, on a window wide enough for two.
  pane(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.reviewPane));
  }

  /// The open entry's Approve. On the entry pane rather than the queue,
  /// so what tells the two apart.
  approveButton(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.reviewApprove));
  }

  /// The warning on an entry whose files the library already holds.
  duplicate(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.reviewDuplicate));
  }

  /// The as-is decision of an entry whose every file the library holds,
  /// worded as what it does: add another copy.
  addCopy(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.reviewAddCopy));
  }

  /// Decide the open entry as another copy of what the library holds.
  async decideAsCopy(): Promise<void> {
    await this.addCopy().click({ force: true });
  }

  /// A catalogue release's row among the open entry's answers, by its
  /// MusicBrainz id.
  candidate(mbid: string): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.candidate(mbid)));
  }

  /// The answer that files the entry under its suggested name.
  suggestedAnswer(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.reviewAnswerSuggested));
  }

  /// The answer that files the entry with the tags it was delivered with.
  deliveredAnswer(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.reviewAnswerDelivered));
  }

  /// The switch under the answers that marks an unofficial release.
  unofficialSwitch(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.reviewUnofficialSwitch));
  }

  /// Turn that switch on and wait for it to read on. One already on is
  /// left alone.
  async markUnofficial(): Promise<void> {
    const control = this.unofficialSwitch();
    await clickThrough(control, control.and(this.ctx.page.locator('[aria-checked="true"]')));
  }

  /// The mark beside the track table's Proposed heading while that switch
  /// is on.
  unofficialTag(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.reviewUnofficialTag));
  }

  /// Pick one of the open entry's answers and wait for it to read picked.
  /// A row already picked is left alone.
  async pick(answer: Locator): Promise<void> {
    await clickThrough(answer, answer.and(this.ctx.page.getByRole('radio', { checked: true })));
  }

  /// The open entry's track table row for its file at `index`, current
  /// values beside what the picked answer proposes.
  trackRow(index: number): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.diffRow(index)));
  }

  /// Approve the open entry, `entryId`, with the answer it has picked.
  /// Pressed until the decision is sent and no more: the pane moves to the
  /// next entry once it is, so a second press would decide that one.
  async approve(entryId: string): Promise<void> {
    await clickUntilRequested(
      this.ctx.page,
      this.approveButton(),
      entryCall(entryId, 'decide'),
    );
  }

  /// Skip the open entry, `entryId`, pressed as Approve is.
  async skip(entryId: string): Promise<void> {
    await clickUntilRequested(
      this.ctx.page,
      this.ctx.page.locator(sem(SemanticsIds.reviewSkip)),
      entryCall(entryId, 'decide'),
    );
  }

  /// Take back the decision just made on `entryId` from its confirmation.
  /// Snack actions carry no identifier, so the spec hands over the action
  /// it names (`shell.snackAction`), pressed until the revert is sent.
  async undo(entryId: string, action: Locator): Promise<void> {
    await clickUntilRequested(this.ctx.page, action, entryCall(entryId, 'revert'));
  }

  /// The line on an applied entry whose cover is still to come.
  coverOwed(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.reviewCoverOwed));
  }

  /// What an undone import's own page says of it, under Decided.
  undoneNote(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.reviewUndone));
  }

  /// Match an undone import's songs again from its own page, which opens
  /// the entry it makes.
  async rematchUndone(): Promise<void> {
    await clickUntilRequested(
      this.ctx.page,
      this.ctx.page.locator(sem(SemanticsIds.reviewRematch)),
      (req) => req.method() === 'POST' && /\/items\/[^/]+\/rematch$/.test(new URL(req.url()).pathname),
    );
  }

  /// Type what to search for instead of what an entry's files claim,
  /// and run the search. Blank values clear a stored override.
  async identifyAs(values: {
    artist?: string;
    album?: string;
    title?: string;
  }): Promise<void> {
    const page = this.ctx.page;
    const group = page.locator(sem(SemanticsIds.reviewIdentifyGroup));
    await group.waitFor({ timeout: T.nav });
    // Already open when an override is stored, so the disclosure is
    // only pressed when it has to be.
    const artist = page.locator(sem(SemanticsIds.reviewIdentifyField('artist')));
    if (!(await artist.isVisible())) {
      await clickThrough(page.locator(sem(SemanticsIds.reviewIdentifyToggle)), artist);
    }
    // typeInto, not fill: the editable hangs off the identified node
    // and binds asynchronously - see gestures.ts.
    for (const [name, value] of Object.entries(values)) {
      await typeInto(page, page.locator(sem(SemanticsIds.reviewIdentifyField(name))), value ?? '');
    }
    await page.locator(sem(SemanticsIds.reviewIdentifySubmit)).click({ force: true });
  }

  /// Open one entry and wait for its pane's decision bar.
  async open(entryId: string): Promise<void> {
    await this.row(entryId).click({ force: true });
    await this.approveButton().waitFor({ timeout: T.assert });
  }

  /// A key the queue binds. Escape closes the pane, `e` reopens the
  /// entry the cursor is on.
  async press(key: string): Promise<void> {
    await this.ctx.page.keyboard.press(key);
  }
}
