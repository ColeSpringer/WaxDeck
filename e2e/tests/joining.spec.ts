import { test, expect } from './fixtures';
import { J, T, clickThrough } from './driver';
import { SemanticsIds } from './semantics-ids';

// Joining by an invite: as the person who was sent the link meets it, and
// as the administrator who makes one. The account a test mints is the
// administrator, and the one it creates is the visitor, fresh every run,
// since the server must never have seen them. Asking to join without an
// invite needs a switch that is the whole server's, so that journey is in
// admin-ops.spec.ts.
const visitorNamed = (what: string) => ({
  username: `${what}-${Date.now().toString(36)}`,
  password: 'walkup-pass-123',
});

test('an invite link makes an account and signs it in, its token in no address', async ({
  app,
  device,
}) => {
  test.setTimeout(J.long);
  const revoked = await app.api.post('/invites', { data: { note: 'taken back' } });
  await app.api.post('/invites/{inviteId}/revoke', { path: { inviteId: revoked.id } });
  const invite = await app.api.post('/invites', { data: { note: 'ui walk-up' } });

  // What each request tells whoever is on the way: the address, without
  // the fragment no browser sends, and the page it came from.
  const told: string[] = [];
  const visitor = await device({ signedOut: true });
  visitor.page.on('request', (r) =>
    told.push(r.url().split('#')[0], r.headers()['referer'] ?? ''),
  );

  // A link that no longer works says so, and the next one opens in the
  // same tab, where only the fragment changes, copied with the full stop
  // of its sentence.
  await visitor.auth.openJoinLink(revoked.url, visitor.auth.control(SemanticsIds.joinRefused));
  await visitor.auth.openJoinLink(`${invite.url}.`, visitor.auth.control(SemanticsIds.joinPreview));
  expect(await visitor.page.evaluate(() => location.pathname + location.hash)).toBe('/join');

  const who = visitorNamed('walkup');
  await visitor.auth.fillJoinForm(who);
  await visitor.auth.submitJoinForm(visitor.shell.region());
  expect((await visitor.auth.session()).user?.username).toBe(who.username);

  const used = (await app.api.get('/invites')).invites.find((iv) => iv.id === invite.id);
  expect(used).toMatchObject({ state: 'used-up', joined: [{ username: who.username }] });
  for (const { token } of [revoked, invite]) {
    expect(token).toMatch(/^wxi_/);
    expect(
      told.filter((address) => address.includes(token)),
      'no address names a token',
    ).toEqual([]);
  }
});

test('a link made under People lets somebody in, and the invite says who came', async ({
  app,
  device,
}) => {
  test.setTimeout(J.long);
  const note = `for the neighbours ${Date.now().toString(36)}`;
  await app.nav.enter('adminPeople');
  const link = await app.admin.makeInvite(note);
  expect(link).toMatch(/^https?:\/\/\S+\/join#wxi_[\w-]+$/);

  const visitor = await device({ signedOut: true });
  const who = visitorNamed('neighbour');
  await visitor.auth.openJoinLink(link, visitor.auth.control(SemanticsIds.joinPreview));
  await visitor.auth.fillJoinForm(who);
  await visitor.auth.submitJoinForm(visitor.shell.region());

  // Used up by now, so it moved to the past ones, on a screen nobody
  // reloaded.
  const invite = (await app.api.get('/invites')).invites.find((iv) => iv.note === note);
  const { userId } = invite!.joined[0];
  const past = app.admin.control(SemanticsIds.invitesPast);
  const came = app.admin.control(SemanticsIds.inviteJoined(invite!.id, userId!));
  await app.admin.intoView(past);
  await clickThrough(past, app.admin.control(SemanticsIds.inviteRow(invite!.id)));
  await expect(came).toHaveAccessibleName(new RegExp(who.username), { timeout: T.fetch });
});
