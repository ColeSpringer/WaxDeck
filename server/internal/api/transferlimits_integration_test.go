package api

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// These tests hold a transfer to 8 kbit/s, at which their file would take
// most of an hour, and then lift the limit. What was held is seen to stand
// still and what was not to arrive, however slow the machine.
const crawl = 8

// transfer is one answer being read as fast as it comes.
type transfer struct {
	got  atomic.Int64
	size int64
	done chan error
}

func startTransfer(t *testing.T, address, token string) *transfer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d", address, resp.StatusCode)
	}
	tr := &transfer{size: resp.ContentLength, done: make(chan error, 1)}
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := resp.Body.Read(buf)
			tr.got.Add(int64(n))
			if err != nil {
				if err == io.EOF {
					err = nil
				}
				tr.done <- err
				return
			}
		}
	}()
	return tr
}

// held fails unless the transfer is standing still, a few pieces in.
func (tr *transfer) held(t *testing.T, what string) {
	t.Helper()
	time.Sleep(400 * time.Millisecond)
	if got := tr.got.Load(); got > 16<<10 {
		t.Fatalf("%s: %d of %d bytes arrived at once, want it held", what, got, tr.size)
	}
}

// finishes fails unless the whole of it arrives.
func (tr *transfer) finishes(t *testing.T, what string) {
	t.Helper()
	select {
	case err := <-tr.done:
		if err != nil || tr.size >= 0 && tr.got.Load() != tr.size {
			t.Fatalf("%s: %d of %d bytes, then %v", what, tr.got.Load(), tr.size, err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("%s: still running after 30s, %d of %d bytes in", what, tr.got.Load(), tr.size)
	}
}

func (h *harness) limitTransfers(t *testing.T, serve, perUser, fetch int) {
	t.Helper()
	wantStatus(t, h.putJSON(t, "/api/v1/admin/transfer-limits", map[string]any{
		"maxServeKbps": serve, "maxServePerUserKbps": perUser, "maxFetchKbps": fetch,
	}), 200, "putting the transfer limits")
}

// downloadURL is a fresh address of pid's one file for token's session.
func (h *harness) downloadURL(t *testing.T, pid, token, query string) string {
	t.Helper()
	info := decode[DownloadInfo](t, get(t, h.ts, "/api/v1/items/"+pid+"/download-info"+query, token))
	return h.ts.URL + info.Files[0].Url
}

// allRights is a listener's permissions with a transfer limit of its own.
func allRights(maxServeKbps int) map[string]any {
	return map[string]any{"download": true, "delete": false, "explicitContent": true, "sharedOutputs": true,
		"managePodcasts": true, "maxServeKbps": maxServeKbps}
}

func TestTransferLimitsAreAnAdministratorsAndStored(t *testing.T) {
	t.Parallel()
	h := newHarnessDirect(t)
	const path = "/api/v1/admin/transfer-limits"
	if got := decode[TransferLimits](t, get(t, h.ts, path, h.token)); got != (TransferLimits{}) {
		t.Errorf("a new server's limits = %+v, want none", got)
	}
	want := TransferLimits{MaxServeKbps: 20000, MaxServePerUserKbps: 5500, MaxFetchKbps: 8000}
	if got := decodeStatus[TransferLimits](t, h.putJSON(t, path, want), 200, "the PUT"); got != want {
		t.Errorf("the PUT answered %+v, want %+v", got, want)
	}
	for _, field := range []string{"maxServeKbps", "maxServePerUserKbps", "maxFetchKbps"} {
		body := map[string]any{"maxServeKbps": 1, "maxServePerUserKbps": 1, "maxFetchKbps": 1}
		body[field] = -1
		wantStatus(t, h.putJSON(t, path, body), 400, "a negative "+field)
	}
	if got := decode[TransferLimits](t, get(t, h.ts, path, h.token)); got != want {
		t.Errorf("the stored limits = %+v, want %+v", got, want)
	}
	_, listener, _ := mediaListener(t, h, "ana", allRights(0))
	wantStatus(t, get(t, h.ts, path, listener), 403, "a listener reading the limits")
	wantStatus(t, reqAs(t, h, "PUT", path, listener, want), 403, "a listener setting them")
}

func TestDownloadsKeepToTheLimitsOverThem(t *testing.T) {
	t.Parallel()
	h := newHarnessDirect(t)
	pid, _ := longTrack(t, h)
	_, listener, _ := mediaListener(t, h, "ana", allRights(0))
	_, ownToken, _ := mediaListener(t, h, "ben", allRights(8_000_000))
	shareAs := func(token string) string {
		t.Helper()
		share := decodeStatus[Share](t, reqAs(t, h, "POST", "/api/v1/shares", token, map[string]any{"pid": pid, "allowDownload": true}), 201, "sharing")
		return h.ts.URL + share.Url + "/download?i=0"
	}
	backup, err := h.svc.Backups.Create(context.Background(), nil, "manual", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Backups.Run(context.Background(), backup.ID); err != nil {
		t.Fatal(err)
	}
	archive := h.ts.URL + "/api/v1/admin/backups/" + backup.ID + "/archive"

	for _, c := range []struct {
		name, address, token string
		// What holds it: the server's limit, each listener's, or both.
		byServer, byEach bool
	}{
		{name: "a listener's download", address: h.downloadURL(t, pid, listener, ""), byServer: true, byEach: true},
		{name: "a share's download, for its owner", address: shareAs(listener), byServer: true, byEach: true},
		{name: "the download of one with a higher limit of their own", address: h.downloadURL(t, pid, ownToken, ""), byServer: true},
		{name: "an administrator's download", address: h.downloadURL(t, pid, h.token, ""), byServer: true},
		{name: "a download off an administrator's share", address: shareAs(h.token), byServer: true},
		{name: "a backup", address: archive, token: h.token, byServer: true},
	} {
		h.limitTransfers(t, crawl, 0, 0)
		tr := startTransfer(t, c.address, c.token)
		if c.byServer {
			tr.held(t, c.name+" under the server's limit")
			h.limitTransfers(t, 0, 0, 0)
		}
		tr.finishes(t, c.name+" once the server's limit is off")

		h.limitTransfers(t, 0, crawl, 1)
		tr = startTransfer(t, c.address, c.token)
		if c.byEach {
			tr.held(t, c.name+" under each listener's limit")
			h.limitTransfers(t, 0, 0, 0)
		}
		tr.finishes(t, c.name+" with each listener's limit no matter")
	}
}

func TestSubsonicDownloadsKeepToTheLimit(t *testing.T) {
	t.Parallel()
	h := newHarnessDirect(t)
	pid, _ := longTrack(t, h)
	_, listener, _ := mediaListener(t, h, "ana", allRights(0))
	key := decode[AppPasswordCreated](t, reqAs(t, h, "POST", "/api/v1/users/me/app-passwords", listener, map[string]any{"label": "client"})).Secret
	h.limitTransfers(t, 0, crawl, 0)
	tr := startTransfer(t, h.ts.URL+"/rest/download?apiKey="+url.QueryEscape(key)+"&v=1.16.1&c=test&id="+url.QueryEscape(pid), "")
	tr.held(t, "a Subsonic client's download")
	h.limitTransfers(t, 0, 0, 0)
	tr.finishes(t, "it")
}

// An account's own limit reaches a download it has running, as does being
// made an administrator.
func TestAnAccountsOwnLimitReachesItsRunningDownloads(t *testing.T) {
	t.Parallel()
	h := newHarnessDirect(t)
	pid, _ := longTrack(t, h)
	id, listener, _ := mediaListener(t, h, "ana", allRights(crawl))
	for name, lift := range map[string]map[string]any{
		"a higher limit":     {"permissions": allRights(8_000_000)},
		"the server's again": {"permissions": allRights(0)},
		"an administrator":   {"roles": []string{"admin"}},
	} {
		wantStatus(t, h.patchJSON(t, "/api/v1/users/"+id, map[string]any{"roles": []string{"user"}, "permissions": allRights(crawl)}), 200, "limiting the account")
		tr := startTransfer(t, h.downloadURL(t, pid, listener, ""), "")
		tr.held(t, "under its own limit")
		wantStatus(t, h.patchJSON(t, "/api/v1/users/"+id, lift), 200, name)
		tr.finishes(t, "given "+name)
	}
}

// A limit can stretch one file over hours, and a connection lost on the way
// goes on from where it stopped only while the URL still opens.
func TestADownloadURLOutlastsASlowDownload(t *testing.T) {
	t.Parallel()
	h := newHarnessDirect(t)
	pid, _ := longTrack(t, h)
	info := decode[DownloadInfo](t, get(t, h.ts, "/api/v1/items/"+pid+"/download-info", h.token))
	if left := time.Until(info.ExpiresAt); left < 23*time.Hour {
		t.Errorf("a download URL opens for %v, want a day", left)
	}
}

// A device's downloads share the speed it asks for, whatever its account's
// other devices do.
func TestADeviceHoldsItsOwnDownloads(t *testing.T) {
	t.Parallel()
	h := newHarnessDirect(t)
	pid, _ := longTrack(t, h)
	_, phone, _ := mediaListener(t, h, "ana", allRights(0))
	laptop := loginAs(t, h.ts, "ana", testPassword).Token
	for _, none := range []string{"", "?maxKbps=0", "?maxKbps=-5"} {
		if address := h.downloadURL(t, pid, phone, none); strings.Contains(address, "rl=") {
			t.Errorf("download-info%s minted %s, want no speed on it", none, address)
		}
	}
	slow := startTransfer(t, h.downloadURL(t, pid, phone, "?maxKbps=8"), "")
	slow.held(t, "the phone's download")
	startTransfer(t, h.downloadURL(t, pid, laptop, ""), "").finishes(t, "the laptop's beside it")
	// A faster speed is taken up by the next file, and by all the phone runs.
	fast := startTransfer(t, h.downloadURL(t, pid, phone, "?maxKbps=8000000"), "")
	fast.finishes(t, "the phone's next file at a higher speed")
	slow.finishes(t, "its first one with it")
}

// Playback goes out whole whatever the limits, and downloads wait for what it
// sent.
func TestPlaybackIsNotHeldAndDownloadsWaitForIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		harness func(*testing.T) *harness
		address func(t *testing.T, h *harness, pid string) string
	}{
		"the original, with no engine": {newHarnessDirect, func(t *testing.T, h *harness, pid string) string {
			return h.ts.URL + decode[PlayInfo](t, get(t, h.ts, "/api/v1/items/"+pid+"/play-info", h.token)).Url
		}},
		"through the engine": {func(t *testing.T) *harness { return newHarness(t) }, func(t *testing.T, h *harness, pid string) string {
			return h.ts.URL + decode[PlayInfo](t, get(t, h.ts, "/api/v1/items/"+pid+"/play-info", h.token)).Url
		}},
		"a share's": {newHarnessDirect, func(t *testing.T, h *harness, pid string) string {
			return h.ts.URL + shareOf(t, h, pid, nil).Url + "/stream?i=0"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := c.harness(t)
			pid, _ := longTrack(t, h)
			address, download := c.address(t, h, pid), h.downloadURL(t, pid, h.token, "")
			h.limitTransfers(t, crawl, crawl, crawl)
			startTransfer(t, address, "").finishes(t, "playback under every limit")
			after := startTransfer(t, download, "")
			time.Sleep(400 * time.Millisecond)
			if got := after.got.Load(); got != 0 {
				t.Errorf("a download right after sent %d bytes, want it to wait for what the playback took", got)
			}
		})
	}
}
