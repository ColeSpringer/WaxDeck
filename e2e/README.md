# WaxDeck e2e

Playwright tests against a real server binary with the embedded web UI.

```sh
make e2e         # rebuilds the UI and the binary if stale, then runs
```

This file is how to work in the suite.

## Writing a spec

A spec says what should happen. It does not know where controls are, how
to get to a screen, or what a URL looks like.

```ts
import { test, expect } from './fixtures';

test('a bucket is its own location', async ({ app }) => {
  await app.nav.enter('artists');       // cold load of /music/artists
  await app.music.openBucket(0);
  expect(app.nav.location()).toMatch(/\/music\/artists\/ar-/);
});
```

The `page` a spec receives is a **narrowed type**. It has no `locator`,
no `getBy*`, no `click`, no `goto` - reaching for one is a compile error,
not a convention. What it does have is the handful of members no driver
can own on a spec's behalf: `setViewportSize`, the `waitFor*` network
waits, `on`/`off`, `evaluate`, and `request`.

Everything else is `app`:

| | |
| --- | --- |
| `app.nav` | `enter(dest)` (by URL), `to(dest)` (through the chrome), `expectAt`, `back`, `reload`, `open(url)`, `location()` |
| `app.api` | the server, typed against `api/openapi.yaml` (`tests/api-types.ts`, minted by `npm run typecheck`, not committed); `as(token)` for another credential |
| `app.seed` | preconditions, set through the API rather than driven |
| `app.<area>` | one surface per area of the app: the other surface fields of `App` in `tests/driver/index.ts` |

`nav.enter` is the default way to start. `nav.to` walks the sidebar and
belongs to the specs where navigation itself is under test;
`driver-smoke.spec.ts` walks the whole table so the other specs do not
have to.

Three more fixtures, all lazy - ask and you pay, otherwise you do not:

- `otherAccount(suffix?)` mints a second listener off this test's title.
  Talk to them with `app.api.as(their.token)`.
- `device(options?)` opens a second browser as this account, with a
  session of its own, and hands back its own `App`. That second login is
  load-bearing: a client endpoint's id comes from the session it
  registered over, so two browsers on one cookie are one device and the
  picker will not show them each other. `device({ signedOut: true })` is
  a stranger's browser instead, with no session in it.
- `tab()` opens a second tab in this test's own browser, on the same
  cookie, so a sign-out or a sign-in there is one here too, set up as
  the `page` fixture's page is. For the scenarios about that shared
  cookie; `app.network()`, asked before the tab's first navigation, puts
  one tab's network in the test's hand: `off()` fails its requests,
  refuses its upgrades and drops the sockets it holds, which network
  emulation alone leaves open, without touching the other tab.

**No numbers.** Timeouts are the tiers in `driver/budgets.ts` - `T.step`,
`T.action`, `T.nav`, `T.assert`, `T.fetch`, `T.analyze`, and `J.long` /
`J.journey` for a whole test. `expect` already defaults to the assert
tier, so most waits need nothing at all.

**Copy is yours.** The driver finds a control and hands back a locator;
whether it says the right thing is the spec's assertion.

**And that copy is English.** The specs assert English sentences and
look controls up by role and accessible name, both of which the app
draws from whichever locale it resolved. `playwright.config.ts` pins
`locale: 'en-US'`, so the runner's own desktop language decides nothing
and a Spanish machine runs the same suite as a green one. The
consequence is worth stating in both directions: a translation cannot
red this suite, and this suite does not gate a translation. What checks
the tables is `app/app/test/l10n_arb_test.dart`, and what proves a
second locale draws at all is the Spanish pump in
`app/app/test/settings_screen_test.dart`.

## Accounts

Every test mints its own account, named after the test, through the
production `POST /users`. Nothing is shared with the other three workers
except the server itself.

That splits assertions in two, and it is the one thing to keep in mind:

- **Your account's state is yours.** Queues, stars, positions,
  subscriptions, preferences, playlists, shares. Assert exact counts.
  Assert absence. Take snapshots.
- **The catalog is not.** A reused stack carries previous runs' uploads,
  and three other workers are writing right now. Assert that what you
  made is *present*; never that something is missing, and never a total.
  Wrap anything that takes the file-mutation lease in
  `retryCatalogBusy`.

The bootstrap `admin` account has two jobs: it is the subject of
`first-run.spec.ts` and it mints the others. Nothing else may log in as
it. An account that needs the admin role declares it in `accountShapes`
(`tests/accounts.ts`) *and* in the pinned list in
`lint/conformance.mjs` - two files, so it shows up in review.

The session is planted as a cookie, so a spec opens signed in. The few
whose subject is the door say so per file (or per `describe`):

```ts
test.use({ session: 'signed-out' });   // the app lands on the form
test.use({ session: 'virgin' });       // no account, no bootstrap - first-run only
```

Anything else created by name - a playlist, a station, a share, an app
password - gets a deterministic per-spec name with create-or-reuse
semantics, or a `finally` that cleans up. There is no reset endpoint and
there will not be one.

## Motion

Every blocking project runs the browser with `prefers-reduced-motion`,
which Flutter reads as `disableAnimations`: transitions collapse to 5% of
their duration and the rect-still-moving class of flake stops existing.
The `motion-smoke` project re-runs `ui.spec.ts` with motion on, last, so
animated paths stay covered.

Each project declares its mode once (the `motion()` helper in the
config), and the first test in each worker asserts the browser really is
in it.

## Semantics

The web app builds no semantics tree for a visitor; a screen reader turns
it on through the engine's placeholder. The driver finds everything
through that tree, so the fixtures mark every context they open
(`holdSemantics` in `tests/support/automation.ts`) and the app holds the
tree from the first frame. A context a spec opens itself calls
`holdSemantics` too, or every locator times out.

`test.use({ semantics: 'reader' })` leaves the context unmarked: a
visitor's page until `turnOnSemantics` fires the click a screen reader
fires at the placeholder. The driver does that after every document it
loads, so a test under it is a screen-reader user who turned the tree on
late. A spec on `rawPage` turns it on itself, or never.

## Gates

```sh
npm run typecheck    # the two biggest rules, as compile errors
npm run conform      # the rest, as a ratchet
npx playwright test
```

`make e2e` runs all three; `make lint` runs `conform`.

`lint/allowlist.json` is **empty**, and every rule is a hard zero
suite-wide: hand-typed identifiers, `force: true`, hand-aimed secondary
taps (`button: 'right'`), numeric timeouts, bare sleeps, `/api/v1/`
literals, a retry loop that acts inside another, and any use of the
bootstrap administrator.
It fails when a count goes **up or down** - "ratchet: lower it to N" is
as loud as a new violation - so the file stays as the seam for the next
rule rather than as a tolerance. `--write-baseline` re-seeds it, and is
only for the commit that adds a rule.

Six spec files are exempt, each with its reason stated in
`lint/conformance.mjs`, and they are exactly the six that step outside
the driver's page: the accessibility walk (`rawPage`; roles and names
only, by contract), the visitor's login (`rawPage`; no semantics tree, so
it types by keyboard and reads the engine's autofill form), the desktop
loopback (`rawPage`; it drives the IdP's own HTML form), the web speed
spec (`rawPage`; a visitor's page has no tree to wait on, so only the bare
sleep is waived), and the two perf specs, which open contexts of their
own: the web perf gate against its corpus stack, and the theme switch
probe on the fixture stack, waived only the forced click and the
numeric timeout. If you need the real `Page`, the question to answer
first is whether your subject is really the app.

## Projects

```
setup -> wave -> mutators-playlist-sync -> mutators-uploads -> mutators-admin
  -> mutators-jobs -> mutators-readonly -> mutators-engine -> motion-smoke -> focus-a11y
```

`wave` is everything that owns its own state, four workers wide. The
mutator projects hold what per-test accounts cannot divide - the files on
disk, the trash, the library table, the admin settings row - and uploads
runs before the console because the read-only switch refuses every upload
while it is on. `mutators-admin` runs parallel except three groups that
are serial by declaration: the backups, the catalog check and repair,
and the requests to join. `mutators-readonly` holds the read-only window
alone, so nothing else ever meets a refusing server. `mutators-engine`
stops the streaming sidecar under the whole stack and continues it, so it
runs alone too: nothing else may be streaming through the engine while it
is away. It signals only the pid `run-stack.sh` wrote to
`.run/sidecar.pid`, and only while that pid is a live sidecar; the script
removes the file when the stack exits (Playwright stops it with SIGTERM,
which the script traps), and the spec skips against any other stack. motion-smoke sits
before the focus projects on purpose - they fight the OS for focus and
are the flake-prone tail, and a late failure there must not cost the one
unreduced-motion pass. `feishin` and `sso-dex` join only when their
containers are up (`FEISHIN_BASE_URL`, `WAXDECK_DEX_SSO`).

`webkit` and `firefox` run the journeys that say whether an engine runs
WaxDeck at all, on the build `index.html` hands each: Firefox the wasm
build, as Chromium, and Safari the JavaScript one it is kept on:
`engines.spec.ts` (which build was loaded), `ui`, `driver-smoke`,
`fonts`, `url-strategy`, `music-search`, `prose`, `visitor-login` and
`perf-ui` (which skips itself in WebKit). They join when `WAXDECK_E2E_ENGINES=webkit,firefox` names them,
which CI's `e2e-engines` job and the soak set, and need the browsers and
their system libraries first (`npx playwright install --with-deps webkit
firefox`).

WebKit loses a page load now and then to a bug of its own, so its pages
ask once more for a document that has not committed in thirty seconds and
print `never committed` when they do
(`tests/support/webkit-navigation.ts`, `docs/deferred-work.md`).

Neither engine has a mute switch, and neither plays without an audio
output: they send audio to the PulseAudio server
`WAXDECK_E2E_PULSE_SERVER` names, and to none when it is unset, which
keeps a desktop silent and fails the playback journeys.
`tools/ci/null-audio-sink.sh` starts a PulseAudio daemon of its own on a
private socket, whose one output is a null sink, and prints the address
for that variable: CI sets it so, and on a desktop it leaves the
session's sound alone. Headless Firefox
has no WebGL without a GPU, and skwasm needs it, so
`WAXDECK_E2E_FIREFOX_HEADED=1` runs Firefox headed on a display the
caller provides: CI runs it under `xvfb-run`. Never set it where that
display is your desktop's.

A machine without the libraries can point the engines at a `playwright
run-server` that has them with `WAXDECK_E2E_BROWSER_SERVER=ws://host:port/`;
the browsers there reach the local stack through the connection. Such a
server keeps its own environment (and drops Firefox's volume preference
unless started with `--unsafe`), so it needs its own null sink, and a
virtual display for headed Firefox.

## Web speed

`perf-ui.spec.ts` gates what is a count and reports what is a time. A
visitor's page (unmarked) must hold no `flt-semantics` node, and the track
editor in a marked context holds at most its recorded platform views and
semantics nodes (`EDITOR_CEILINGS`, which only go down). Scroll pacing on
the tracks index and the track editor and the time of a push, a pop and a
sidebar switch are reported as test annotations on unmarked contexts, in
Chromium at 1x and 4x CPU throttling and in Firefox at 1x, and gate
nothing: the wave runs beside them. The click points are read once per test
from a marked context.

## Running

`make e2e` brings the thing under test up to date itself: the Flutter web
build when anything it reads is newer than the embedded bundle (Dart,
l10n bundles and config, declared fonts and assets, pubspecs and the
lockfile, the licenses, `app/app/web/`), and the server binary always,
since it embeds that bundle at link time.
Forgetting used to mean driving the *previous* build, which reads exactly
like a missing feature.

The config's `webServer` starts `server/waxdeck` and waits on
`/api/v1/health`; set `WAXDECK_BASE_URL` to target an already-running
instance instead, in which case `make e2e` rebuilds nothing. The server
answers that before its streaming engine connects (the sidecar starts by
waiting for the catalog the server creates), so `globalSetup`
(`tests/support/engine-ready.ts`) then waits, up to 120 s, for `/health`
to say the engine connected before the first test runs. A second,
rootless server (`run-wizard-stack.sh`, port 4430, no sidecar) backs
the `wizard` project alone: the first-run wizard's entry condition - an
administrator whose server has no libraries - can never hold on the
main stack, whose fixture root is configured at boot. External runs
skip the wizard project, since one URL names one server.

A third, `run-matching-stack.sh` (port 4432, no sidecar), backs the
`matching` project alone, for the review journeys that need candidates:
the main stack runs with matching off, so no entry there ever has one.
Its own `sourceserv` on 4433 is the acquisition source, MusicBrainz and
the Cover Art Archive at once, answering a fixed table of releases
(`fixtures/cmd/sourceserv/matching.go`); the archive counts every request
it is sent, which `tests/support/matching-stub.ts` reads. Like the
wizard's, it is built fresh every run and never reused, so the counts
start at zero, and external runs skip it.

Specs run against the full Chromium in its new headless mode
(`channel: 'chromium'`), not the `chrome-headless-shell` Playwright
reaches for by default. The web build is wasm, and skwasm rasterizes in a
dedicated worker behind SharedArrayBuffer; the shell segfaults on that
under load, which arrives as an unexplained "Page crashed".

The stack includes a small test identity provider
(`fixtures/cmd/testidp`) so the single sign-on journey runs against a
real HTTP IdP, and a feed host for the podcast specs.

| | |
| --- | --- |
| `E2E_RETRIES=0` | no retries. What the soak uses, and what to use when hunting a flake |
| `E2E_QUARANTINE=include` | run `@quarantine`-tagged tests too |

A `@quarantine` tag takes a test out of the blocking run and leaves it to
the soak. Every one owes an entry in `docs/deferred-work.md` in the same
commit.

**About one run of `admin-ops` per fifteen minutes, locally.** Asking to
join is held to five attempts in a quarter hour per source address,
requests that are made included, and that file spends three: one while
nobody may ask, one it declines and one it approves. Past five the next
is refused with `rate-limited`, which on the join page reads like a
broken form. Joining by an invite is not held to it. The limiter lives in
memory, so restarting the stack clears it. The soak survives because the
lockout starts at thirty seconds and the attempts are spread out; a tight
local edit loop will not.

## Soak

`.github/workflows/e2e-soak.yaml` runs weekly and on demand: the whole
suite three times over with `E2E_RETRIES=0`, quarantined tests and the
WebKit and Firefox projects included. Not `--repeat-each`, which repeats
only the projects asked for, not the ones they depend on. CI's own e2e
job annotates any test that only passed on a retry and keeps
`test-results/` - traces and hang evidence - for a flaky run as well as
a failed one.
