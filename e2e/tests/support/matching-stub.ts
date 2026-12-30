// The matching stack's stub: the sourceserv run-matching-stack.sh starts on
// 4433, which is the acquisition source, MusicBrainz and the Cover Art
// Archive at once. Its table is fixtures/cmd/sourceserv/matching.go, and
// what a spec needs of it is here, so a spec names downloads and releases,
// never the stub's addresses.

const STUB = 'http://127.0.0.1:4433';

/// The downloads a spec acquires, each tagged as a music video arrives:
/// the uploader as the artist, "Artist - Song" as the title, the
/// thumbnail embedded.
const DOWNLOADS = {
  /// "Mono Tides - Long Dive" by TidesVEVO, on two releases.
  longDive: 'vid-match-1',
  /// "Mono Tides - Undertow (Slowed)" by Reverb Rooms, on one release.
  undertow: 'vid-match-2',
  /// "Mono Tides - Signal Fire" by TidesVEVO, on both pressings of one
  /// album.
  signalFire: 'vid-match-3',
  /// "Mono Tides - Slack Water" by Tidal Works Records, on the same two.
  slackWater: 'vid-match-4',
  /// "Mono Tides - Night Ferry" by TidesVEVO, on one release, which alone
  /// has a genre, a composer and a producer.
  nightFerry: 'vid-match-5',
} as const;

/// How many takes of each download the stub serves: tagged alike, each
/// with audio of its own.
const TAKES = 2;

/// The link a test's attempt downloads. The catalog brings a deleted item
/// back for the same audio, with the pid, plays and stars an earlier
/// attempt left it, so each attempt takes audio no earlier one filed and
/// meets a new item, as its first attempt did: a first attempt and CI's
/// one retry.
export function matchingDownload(song: keyof typeof DOWNLOADS, retry: number): string {
  if (retry >= TAKES) {
    throw new Error(`the stub serves ${TAKES} takes of each download, for an attempt and one retry`);
  }
  const take = retry === 0 ? '' : `-take-${retry + 1}`;
  return `${STUB}/audio/${DOWNLOADS[song]}${take}`;
}

/// The table's releases with their groups. Every one has a front but
/// Undertow, whose group's front is another edition's.
export const matchingReleases = {
  longDive: {
    release: '7d4c2a90-3b1e-4f6a-8c2d-5e9b1a0f4d21',
    group: '2a6f9c13-8e4d-4b7a-a5f0-3c1d7e9b6a42',
  },
  longDiveRemixes: {
    release: 'c3e8b5f1-9a2d-4e6c-b7f4-1d0a6c8e2b53',
    group: '9f1b4e7a-2c5d-4a8e-8b3f-6e2c9d1a7f64',
  },
  undertow: {
    release: 'e5a2d8c4-7f1b-4c9e-a3d6-8b4f2e1c9a75',
    group: '4b7e1c9d-5a3f-4e2b-9c8d-2f6a4e7b1d86',
  },
  harbourLights: {
    release: '1f6c8e2a-5d3b-4a7e-9c41-b8d2f0a6e351',
    group: '6e3b9f1d-8a2c-4d5e-b7f0-4c1a8d6e2b93',
  },
  harbourLightsUs: {
    release: 'b4a9d7e3-2c6f-4e1b-8a5d-7f3c1e9b0d62',
    group: '6e3b9f1d-8a2c-4d5e-b7f0-4c1a8d6e2b93',
  },
  nightFerry: {
    release: 'a8d3f6b1-4e9c-4b2d-9f7a-6c1e5b0d3a84',
    group: 'c7e1b9d4-3f5a-4c8e-8d2b-0a6f4e9c1b37',
  },
} as const;

/// How the archive answers for one release's or group's front from now on:
/// `fail` is a server error at once, `well` as the table says. A spec leaves
/// its own ids well again.
export async function archiveAnswers(mbid: string, as: 'fail' | 'well'): Promise<void> {
  const response = await fetch(`${STUB}/coverart/manner/${mbid}?as=${as}`, { method: 'POST' });
  if (!response.ok) throw new Error(`the archive stub answered ${response.status} to its manner`);
}

/// How many times the archive was asked for a release's front, or a
/// group's, by MusicBrainz id, any rendition, since the stack started.
export interface ArchiveHits {
  release(mbid: string): number;
  group(mbid: string): number;
}

/// The archive's request counts, as it reads them now. A spec reads only
/// its own releases': a sibling test's fetches run beside it.
export async function archiveHits(): Promise<ArchiveHits> {
  const response = await fetch(`${STUB}/coverart/hits`);
  if (!response.ok) throw new Error(`the archive stub answered ${response.status} for its counts`);
  const counts = (await response.json()) as Record<string, number>;
  const under = (prefix: string) =>
    Object.entries(counts)
      .filter(([path]) => path.startsWith(prefix))
      .reduce((sum, [, n]) => sum + n, 0);
  return {
    release: (mbid) => under(`/coverart/release/${mbid}/`),
    group: (mbid) => under(`/coverart/release-group/${mbid}/`),
  };
}
