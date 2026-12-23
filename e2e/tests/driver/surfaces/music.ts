// The music domain: the hub, the indexes it opens, and a listing.

import { expect, Locator } from '@playwright/test';
import {
  SEMANTICS_ATTRIBUTE,
  SemanticsIds,
  SemanticsIdPrefixes,
  sem,
  semPrefix,
} from '../../semantics-ids';
import { Surface } from '../context';
import { DEST, loaded } from '../nav';
import { T } from '../budgets';
import { chooseFromMenu, chooseOnce, clickThrough, wheelIntoReach } from '../gestures';

/// The dimensions the hub offers, which are also the index locations.
export type MusicDimension = 'artists' | 'albums' | 'tracks' | 'genres' | 'years';

export class Music extends Surface {
  /// A tile on the music hub: the way into one dimension's index.
  tile(dimension: MusicDimension): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.musicTile(dimension)));
  }

  /// Open a dimension's index from the hub.
  async openIndex(dimension: MusicDimension): Promise<void> {
    await clickThrough(this.tile(dimension), this.bucket(0));
  }

  /// A row in an index: an artist, an album, a genre, a year.
  bucket(nth: number): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.indexBucket(nth)));
  }

  /// An index row by the name it shows. Rows are numbered by position,
  /// which other workers' imports shift, so a spec names the one it
  /// means. Anchored at the row's start.
  indexRow(label: string): Locator {
    const rows = `${semPrefix(SemanticsIdPrefixes.indexBucket)}:not(${semPrefix(SemanticsIdPrefixes.indexBucketMore)})`;
    const escaped = label.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    return this.ctx.page.locator(rows).filter({ hasText: new RegExp(`^${escaped}`) });
  }

  /// Where an artist's page lives.
  artistLocation(pid: string): string {
    return `${DEST.artists.path}/${encodeURIComponent(pid)}`;
  }

  /// Open an artist from the Artists index by name, settling on the
  /// header's verbs. Through the row, so the page opens with the row's
  /// label as the index had it.
  async openArtist(label: string): Promise<void> {
    const row = this.indexRow(label);
    await wheelIntoReach(this.ctx.page, row);
    await expect(row, `one Artists row reads ${label}`).toHaveCount(1);
    await clickThrough(row, this.entityShuffle());
  }

  /// The entity editor's door in the open artist page's overflow.
  async editEntity(settled: Locator): Promise<void> {
    await chooseFromMenu(
      this.entityOverflow(),
      this.ctx.page.locator(sem(SemanticsIds.entityEditMetadata)),
      { settled },
    );
  }

  /// A row inside an opened bucket.
  entry(nth: number): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.indexItem(nth)));
  }

  /// How many rows an opened bucket is showing.
  ///
  /// For a spec whose subject is what happens to the queue afterwards:
  /// playing a row queues the whole listing, so this is what a mix
  /// landing behind it has to be counted against rather than assumed.
  async entryCount(): Promise<number> {
    const rows = this.ctx.page.locator(semPrefix(SemanticsIdPrefixes.indexItem));
    await rows.first().waitFor({ timeout: T.nav });
    return rows.count();
  }

  /// Open a bucket, which is a location of its own - the point being
  /// that a stranger can be sent to it.
  async openBucket(nth = 0): Promise<void> {
    await clickThrough(this.bucket(nth), this.entry(0));
  }

  /// The verbs an entity screen's header carries, which a filtered
  /// listing at the same location never had.
  entityPlay(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.entityPlay));
  }

  entityShuffle(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.entityShuffle));
  }

  /// Open an index bucket as the entity it names, rather than as a list.
  /// Settles on the header's verbs, which is what tells the two apart.
  async openEntity(nth = 0): Promise<void> {
    await clickThrough(this.bucket(nth), this.entityShuffle());
  }

  /// Start an entity playing from its header. Play lands in the dock,
  /// so the deck bar is what proves the click took; a spec that needs
  /// the full player expands it with `player.ready()`.
  async playEntity(how: 'play' | 'shuffle' = 'shuffle'): Promise<void> {
    await clickThrough(
      how === 'shuffle' ? this.entityShuffle() : this.entityPlay(),
      this.ctx.page.locator(sem(SemanticsIds.deckBar)),
    );
  }

  /// Open the album a track belongs to by the album's own location, cold:
  /// where a listing sorts it is not a contract, and a page load is what
  /// a per-device setting has to survive. Settles on the header's verbs.
  async openAlbumOf(pid: string): Promise<void> {
    const { albumPid } = await this.ctx.api.get('/items/{pid}', { path: { pid } });
    expect(albumPid, `${pid} should belong to an album`).toBeTruthy();
    await this.ctx.page.goto(`/music/albums/${encodeURIComponent(albumPid!)}`);
    await loaded(this.ctx.page);
    await this.entityPlay().waitFor({ timeout: T.nav });
  }

  /// [openAlbumOf], played from the top: docked, as [playEntity] leaves it.
  async playAlbumOf(pid: string): Promise<void> {
    await this.openAlbumOf(pid);
    await this.playEntity('play');
  }

  /// Play one row of an opened bucket, which queues what it belongs to.
  /// Settles on the deck bar, so with something already playing the
  /// click is skipped - a repeat play needs its own signal.
  async playEntry(nth = 0): Promise<void> {
    await clickThrough(
      this.entry(nth),
      this.ctx.page.locator(sem(SemanticsIds.deckBar)),
    );
  }

  /// The play count before the running time of the nth track row on an
  /// album or an artist page, drawn only on a track the reading account
  /// has finished at least once.
  trackPlays(nth: number): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.trackPlays(nth)));
  }

  /// Open one album row's overflow and pick the facts sheet from it.
  /// Settles on the sheet's own play row, which nothing else draws.
  async openTrackFacts(nth: number): Promise<void> {
    await chooseFromMenu(
      this.ctx.page.locator(sem(SemanticsIds.albumTrackMore(nth))),
      this.ctx.page.locator(sem(SemanticsIds.itemMenuDetails)),
      { settled: this.ctx.page.locator(sem(SemanticsIds.itemFactsRow('plays'))) },
    );
  }

  /// The entity header's overflow, and the pin row inside it.
  entityOverflow(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.entityOverflow));
  }

  entityPin(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.entityPin));
  }

  /// Pin or unpin the open entity screen, named by pid, proved by the
  /// preference document (read first, so a landed toggle is never fired back).
  /// `chooseOnce`, so this loop is the only deadline over the press.
  async togglePin(pid: string): Promise<void> {
    const pinned = async () =>
      (((await this.ctx.api.get('/users/me/prefs')).pinned ?? []) as string[]).includes(pid);
    const want = !(await pinned());
    await expect(async () => {
      if ((await pinned()) === want) return;
      await chooseOnce(this.entityOverflow(), this.entityPin());
      await expect.poll(pinned, { timeout: T.assert }).toBe(want);
    }).toPass({ timeout: T.fetch });
  }

  /// The release identity block, drawn only where the album entity
  /// carries one of the five edition columns.
  albumIdentity(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.albumIdentity));
  }

  /// The A-to-Z rail, drawn only beside an index that is actually in
  /// alphabetical order.
  rail(): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.indexRail));
  }

  /// Switch the index to biggest-first, a listing of its own with its
  /// own cursor space.
  async sortByCount(): Promise<void> {
    await this.ctx.page.locator(sem(SemanticsIds.indexSortCount)).click();
  }

  /// Any item row on screen, for a spec that means "some track" rather
  /// than a particular one.
  anyItem(): Locator {
    return this.ctx.page.locator(semPrefix(SemanticsIdPrefixes.item)).first();
  }

  /// One item row by pid, on whatever listing is showing.
  item(pid: string): Locator {
    return this.ctx.page.locator(sem(SemanticsIds.item(pid)));
  }

  /// Open an item, which starts it playing in the dock. Settles on the
  /// deck bar, so a second play while something already plays needs its
  /// own signal - the bar is already up and the click would be skipped.
  async play(pid: string): Promise<void> {
    await clickThrough(
      this.item(pid),
      this.ctx.page.locator(sem(SemanticsIds.deckBar)),
    );
  }

  /// The pids the listing on screen is showing, in its own order.
  async visiblePids(type?: string): Promise<string[]> {
    const rows = this.ctx.page.locator(semPrefix(SemanticsIdPrefixes.item));
    await rows.first().waitFor({ timeout: T.nav });
    const ids = (await rows.evaluateAll(
      (els, attribute) => els.map((e) => e.getAttribute(attribute) ?? ''),
      SEMANTICS_ATTRIBUTE,
    )) as string[];
    const pids = ids.map((id) => id.slice(SemanticsIdPrefixes.item.length));
    // The prefix covers every item row, not only tracks, so a caller
    // that means one medium filters here rather than spelling `item-tr-`
    // into a selector the registry could not rename.
    return type === undefined ? pids : pids.filter((pid) => pid.startsWith(`${type}-`));
  }
}
