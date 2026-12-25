package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// wantError fails the test unless resp refuses with status and code, and
// answers the params it carries.
func wantError(t *testing.T, what string, resp *http.Response, status int, code string) map[string]string {
	t.Helper()
	body := decode[Error](t, resp)
	if resp.StatusCode != status || body.Code != code {
		t.Errorf("%s = %d %s (%s), want %d %s", what, resp.StatusCode, body.Code, body.Message, status, code)
	}
	if body.Params == nil {
		return nil
	}
	return *body.Params
}

// sessionOf is whose session a request carrying the cookie resp set is.
func sessionOf(t *testing.T, h *harness, resp *http.Response) SessionInfo {
	t.Helper()
	req, err := http.NewRequest("GET", h.ts.URL+"/api/v1/auth/session", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range resp.Cookies() {
		req.AddCookie(c)
	}
	got, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return decode[SessionInfo](t, got)
}

func (h *harness) invite(t *testing.T, body map[string]any) InviteCreated {
	t.Helper()
	resp := reqAs(t, h, "POST", "/api/v1/invites", h.token, body)
	if resp.StatusCode != 201 {
		t.Fatalf("creating an invite = %d", resp.StatusCode)
	}
	return decode[InviteCreated](t, resp)
}

func (h *harness) join(t *testing.T, name string, more map[string]any) *http.Response {
	t.Helper()
	body := map[string]any{"username": name, "password": testPassword}
	maps.Copy(body, more)
	return reqAs(t, h, "POST", "/api/v1/auth/join", "", body)
}

func (h *harness) takeRequests(t *testing.T, on bool) {
	t.Helper()
	wantStatus(t, h.putJSON(t, "/api/v1/admin/settings", map[string]any{"joinRequestsEnabled": on}), 200, "the request switch")
}

func TestJoiningByAnInviteSignsIn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	iv := h.invite(t, map[string]any{"note": "for the kids", "maxUses": 2, "uploadEnabled": true, "uploadQuotaBytes": 4096})
	if iv.State != InviteCreatedStateLive || iv.ExpiresAt == nil || iv.Url != "/join#"+iv.Token {
		t.Fatalf("the invite = %+v", iv)
	}
	preview := decode[InvitePreview](t, reqAs(t, h, "POST", "/api/v1/auth/join/preview", "", map[string]any{"token": iv.Token}))
	if preview.InvitedBy != "admin" || !preview.UploadEnabled || preview.Libraries != nil {
		t.Errorf("the preview = %+v", preview)
	}

	resp := h.join(t, "frodo", map[string]any{"inviteToken": iv.Token})
	if resp.StatusCode != 201 {
		t.Fatalf("joining = %d", resp.StatusCode)
	}
	if s := sessionOf(t, h, resp); !s.Authenticated || s.User.Username != "frodo" {
		t.Errorf("the cookie joining set is %+v", s)
	}
	got := decode[JoinResult](t, resp)
	if got.State != JoinResultStateJoined || got.StatusSecret != nil || got.Session == nil || got.Session.User.Username != "frodo" || !got.Session.User.UploadEnabled {
		t.Fatalf("joining answered %+v", got)
	}

	// A client that names itself is a device, as at login.
	resp = h.join(t, "sam", map[string]any{"inviteToken": iv.Token, "deviceName": "Sam's phone"})
	sam := decode[JoinResult](t, resp)
	if sam.Session == nil {
		t.Fatalf("joining from a device answered %+v", sam)
	}
	sessions := decode[SessionList](t, get(t, h.ts, "/api/v1/auth/sessions", sam.Session.Token))
	if len(sessions.Sessions) != 1 || sessions.Sessions[0].Kind != "device" || sessions.Sessions[0].DeviceName == nil || *sessions.Sessions[0].DeviceName != "Sam's phone" {
		t.Errorf("the device's session = %+v", sessions.Sessions)
	}

	params := wantError(t, "a third join by an invite for two", h.join(t, "pippin", map[string]any{"inviteToken": iv.Token}), 403, "join-refused")
	if params["reason"] != "invite-used" {
		t.Errorf("it says %v", params)
	}
	list := decode[InviteList](t, get(t, h.ts, "/api/v1/invites", h.token))
	if len(list.Invites) != 1 || list.Invites[0].State != InviteStateUsedUp || len(list.Invites[0].Joined) != 2 || *list.Invites[0].UploadQuotaBytes != 4096 {
		t.Errorf("the invite lists as %+v", list.Invites)
	}

	// Another use brings the same link back.
	resp = reqAs(t, h, "PATCH", "/api/v1/invites/"+iv.Id, h.token, map[string]any{"maxUses": 3})
	if got := decode[Invite](t, resp); resp.StatusCode != 200 || got.State != InviteStateLive {
		t.Errorf("another use = %d %+v", resp.StatusCode, got)
	}
	again := decode[InviteCreated](t, reqAs(t, h, "POST", "/api/v1/invites/"+iv.Id+"/reissue", h.token, nil))
	if again.Token == iv.Token || again.Url != "/join#"+again.Token {
		t.Errorf("a new link = %+v", again)
	}
	wantStatus(t, reqAs(t, h, "POST", "/api/v1/invites/"+iv.Id+"/revoke", h.token, nil), 204, "revoking")
	params = wantError(t, "a look at a revoked invite", reqAs(t, h, "POST", "/api/v1/auth/join/preview", "", map[string]any{"token": again.Token}), 403, "join-refused")
	if params["reason"] != "invite-revoked" {
		t.Errorf("it says %v", params)
	}
	wantStatus(t, reqAs(t, h, "DELETE", "/api/v1/invites/"+iv.Id, h.token, nil), 204, "deleting")
	if list := decode[InviteList](t, get(t, h.ts, "/api/v1/invites", h.token)); len(list.Invites) != 0 {
		t.Errorf("after the delete = %+v", list.Invites)
	}
}

// The answer can be lost on the way, a phone going from wifi to mobile data
// say, and the person presses again: the password says who they are.
func TestJoiningAgainIsTheSamePerson(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.takeRequests(t, true)
	by := func(iv InviteCreated, more map[string]any) map[string]any {
		out := map[string]any{"inviteToken": iv.Token}
		maps.Copy(out, more)
		return out
	}
	one, several := h.invite(t, nil), h.invite(t, map[string]any{"maxUses": 5})
	for _, c := range []struct {
		name   string
		iv     InviteCreated
		status int
		code   string
	}{{"sam", one, 403, "join-refused"}, {"ann", several, 409, "conflict"}} {
		first := decode[JoinResult](t, h.join(t, c.name, by(c.iv, nil)))
		again := h.join(t, strings.ToUpper(c.name), by(c.iv, nil))
		got := decode[JoinResult](t, again)
		if again.StatusCode != 201 || got.Session == nil || first.Session == nil || got.Session.User.Id != first.Session.User.Id {
			t.Fatalf("%s joining again = %d %+v, want them signed in", c.name, again.StatusCode, got)
		}
		wantError(t, "somebody else under "+c.name, h.join(t, c.name, by(c.iv, map[string]any{"password": "another-password"})), c.status, c.code)
	}
	for _, iv := range decode[InviteList](t, get(t, h.ts, "/api/v1/invites", h.token)).Invites {
		if iv.UsedCount != 1 || len(iv.Joined) != 1 {
			t.Errorf("joining twice used the invite %d times for %+v", iv.UsedCount, iv.Joined)
		}
	}
	// An account the invite did not make is signed in to at the sign-in form.
	wantError(t, "the administrator joining", h.join(t, "admin", by(several, nil)), 409, "conflict")

	// The second time with what they were told to say.
	secrets := []string{}
	for _, more := range []map[string]any{{"displayName": "Bill F."}, {"note": "It is Bill from work"}, nil} {
		got := decode[JoinResult](t, h.join(t, "bill", more))
		if got.State != JoinResultStateWaiting || got.StatusSecret == nil {
			t.Fatalf("bill asking = %+v", got)
		}
		secrets = append(secrets, *got.StatusSecret)
	}
	for _, secret := range secrets {
		wantStatus(t, reqAs(t, h, "POST", "/api/v1/auth/join/status", "", map[string]any{"secret": secret}), 200, "following it")
	}
	page := decode[JoinRequestPage](t, get(t, h.ts, "/api/v1/users/requests", h.token))
	if page.Waiting != 1 || page.Requests[0].Note == nil || *page.Requests[0].Note != "It is Bill from work" ||
		page.Requests[0].DisplayName == nil || *page.Requests[0].DisplayName != "Bill F." {
		t.Errorf("who waits = %+v, want bill once, with all he said", page)
	}
	if params := wantError(t, "somebody else asking for bill", h.join(t, "bill", map[string]any{"password": "another-password"}), 409, "conflict"); params["reason"] != "username-taken" {
		t.Errorf("it says %v", params)
	}
}

func TestAskingToJoin(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if params := wantError(t, "asking a closed server", h.join(t, "sam", nil), 403, "join-refused"); params["reason"] != "requests-off" {
		t.Errorf("it says %v", params)
	}
	h.takeRequests(t, true)
	if st := decode[BootstrapStatus](t, get(t, h.ts, "/api/v1/auth/bootstrap", "")); st.JoinRequestsEnabled == nil || !*st.JoinRequestsEnabled {
		t.Error("the login screen is not told that requests are taken")
	}
	ask := func(name string) string {
		t.Helper()
		resp := h.join(t, name, map[string]any{"note": "from work"})
		if len(resp.Cookies()) != 0 {
			t.Errorf("asking set %v", resp.Cookies())
		}
		got := decode[JoinResult](t, resp)
		if resp.StatusCode != 201 || got.State != JoinResultStateWaiting || got.Session != nil || got.StatusSecret == nil {
			t.Fatalf("asking = %d %+v", resp.StatusCode, got)
		}
		return *got.StatusSecret
	}
	status := func(secret string) JoinStatus {
		t.Helper()
		return decode[JoinStatus](t, reqAs(t, h, "POST", "/api/v1/auth/join/status", "", map[string]any{"secret": secret}))
	}
	signIn := func(name string) *http.Response {
		t.Helper()
		return reqAs(t, h, "POST", "/api/v1/auth/login", "", map[string]any{"username": name, "password": testPassword})
	}
	sam, bill := ask("sam"), ask("bill")
	if st := status(sam); st.State != JoinRequestStateWaiting || st.Username != "sam" {
		t.Errorf("sam's status = %+v", st)
	}
	wantError(t, "signing in while waiting", signIn("sam"), 403, "account-pending")

	page := decode[JoinRequestPage](t, get(t, h.ts, "/api/v1/users/requests", h.token))
	if page.Waiting != 2 || len(page.Requests) != 2 || page.Requests[0].Username != "sam" || *page.Requests[0].Note != "from work" {
		t.Fatalf("who waits = %+v", page)
	}
	if params := wantError(t, "creating an account under a name somebody waits with",
		reqAs(t, h, "POST", "/api/v1/users", h.token, map[string]any{"username": "sam", "password": testPassword}), 409, "conflict"); params["reason"] != "username-asked-for" {
		t.Errorf("it says %v", params)
	}
	resp := reqAs(t, h, "POST", "/api/v1/users/requests/"+page.Requests[0].Id+"/approve", h.token, map[string]any{"uploadEnabled": true})
	if acct := decode[UserAccount](t, resp); resp.StatusCode != 200 || acct.Username != "sam" || !acct.UploadEnabled {
		t.Errorf("approving = %d %+v", resp.StatusCode, acct)
	}
	if st := status(sam); st.State != JoinRequestStateApproved || st.DecidedAt == nil {
		t.Errorf("sam's status once approved = %+v", st)
	}
	wantStatus(t, signIn("sam"), 200, "signing in once approved")

	wantStatus(t, reqAs(t, h, "POST", "/api/v1/users/requests/"+page.Requests[1].Id+"/decline", h.token, map[string]any{"reason": "Do I know you?"}), 204, "declining")
	if st := status(bill); st.State != JoinRequestStateDeclined || st.Reason == nil || *st.Reason != "Do I know you?" {
		t.Errorf("bill's status = %+v", st)
	}
	if params := wantError(t, "signing in once declined", signIn("bill"), 403, "request-declined"); params["words"] != "Do I know you?" {
		t.Errorf("it says %v", params)
	}
	declined := decode[JoinRequestPage](t, get(t, h.ts, "/api/v1/users/requests?state=declined", h.token))
	if declined.Waiting != 0 || len(declined.Requests) != 1 || *declined.Requests[0].DecidedBy != "admin" || *declined.Requests[0].Reason != "Do I know you?" {
		t.Errorf("the declined = %+v", declined)
	}
	wantError(t, "a member asking who waits", get(t, h.ts, "/api/v1/users/requests", loginAs(t, h.ts, "sam", testPassword).Token), 403, "forbidden")
}

// Only asking costs an address anything: a link is too long to guess, and
// a family behind one address opens old ones, which must neither shut the
// form nor read as an attack to fail2ban.
func TestOnlyAskingIsHeldToAnAddress(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var logged bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&logged, nil))
	h.takeRequests(t, true)
	iv := h.invite(t, map[string]any{"maxUses": 0})
	preview := func(token string) *http.Response {
		return reqAs(t, h, "POST", "/api/v1/auth/join/preview", "", map[string]any{"token": token})
	}
	status := func(secret string) *http.Response {
		return reqAs(t, h, "POST", "/api/v1/auth/join/status", "", map[string]any{"secret": secret})
	}
	for range 6 {
		wantError(t, "a look at an old link", preview("wxi_yesterday"), 403, "join-refused")
		wantError(t, "a request that is gone", status("wxr_gone"), 404, "not-found")
		wantError(t, "joining by an old link", h.join(t, "eve", map[string]any{"inviteToken": "wxi_yesterday"}), 403, "join-refused")
	}
	if strings.Contains(logged.String(), authFailureLog) {
		t.Errorf("old links logged as auth failures: %s", logged.String())
	}

	mine := decode[JoinResult](t, h.join(t, "sam", nil))
	for i := range 4 {
		wantStatus(t, h.join(t, fmt.Sprintf("friend%d", i), nil), 201, "asking")
	}
	wantError(t, "asking a sixth time", h.join(t, "eve", nil), 429, "rate-limited")
	wantStatus(t, preview(iv.Token), 200, "a look at an invite")
	for i := range 6 {
		wantStatus(t, h.join(t, fmt.Sprintf("cousin%d", i), map[string]any{"inviteToken": iv.Token}), 201, "joining by it")
	}
	wantStatus(t, status(*mine.StatusSecret), 200, "reading a request")
}

// A script that sends its requests together gets no further than one that
// sends them one by one.
func TestABurstOfRequestsIsHeldToTheBudgetToo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.takeRequests(t, true)
	var wg sync.WaitGroup
	var made atomic.Int32
	for i := range 24 {
		wg.Go(func() {
			body := fmt.Sprintf(`{"username":"bot%d","password":%q}`, i, testPassword)
			resp, err := http.Post(h.ts.URL+"/api/v1/auth/join", "application/json", strings.NewReader(body))
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			if resp.StatusCode == 201 {
				made.Add(1)
			}
		})
	}
	wg.Wait()
	if made.Load() != 5 {
		t.Errorf("one address made %d requests at once, want the 5 it may", made.Load())
	}
}

// Hanging up before the answer costs what waiting for it does, or a
// stranger could have the server hash passwords for as long as they like.
func TestWhatAnAskCostsItsAddress(t *testing.T) {
	t.Parallel()
	gone, hangUp := context.WithCancel(t.Context())
	hangUp()
	fault := &service.Error{Kind: service.KindInternal, Err: errors.New("disk full")}
	for _, c := range []struct {
		what  string
		ctx   context.Context
		err   error
		costs bool
	}{
		{"a request made", t.Context(), nil, true},
		{"a closed door", t.Context(), &service.Error{Kind: service.KindJoinRefused}, true},
		{"a name that is not free", t.Context(), &service.Error{Kind: service.KindConflict}, true},
		{"a malformed one", t.Context(), &service.Error{Kind: service.KindInvalid}, false},
		{"a fault of the server's", t.Context(), fault, false},
		{"hanging up", gone, fault, true},
	} {
		if got := askCosts(c.ctx, c.err); got != c.costs {
			t.Errorf("%s costs its address: %v, want %v", c.what, got, c.costs)
		}
	}
}

// A name somebody waits with is theirs by their password, so every place
// that asks for it is a place to guess it: all of them are held to what
// signing in may try, by the address and by the name, and fail2ban reads of
// a wrong one.
func TestAWaitingPersonsPasswordIsNotThereToGuess(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var logged bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&logged, nil))
	h.takeRequests(t, true)
	wantStatus(t, h.join(t, "sam", nil), 201, "asking")
	iv := h.invite(t, map[string]any{"maxUses": 0})
	byInvite := func(password string) *http.Response {
		return h.join(t, "sam", map[string]any{"inviteToken": iv.Token, "password": password})
	}
	// Two of them asking to join, which costs the same.
	for i := range 2 {
		wantError(t, "a guess by asking", h.join(t, "sam", map[string]any{"password": fmt.Sprintf("guess-number-%d", i)}), 409, "conflict")
	}
	for i := range 3 {
		if params := wantError(t, "a guess by an invite", byInvite(fmt.Sprintf("guess-number-%d", i)), 409, "conflict"); params["reason"] != "username-asked-for" {
			t.Errorf("it says %v", params)
		}
	}
	wantError(t, "the sixth guess, though right", byInvite(testPassword), 429, "rate-limited")
	wantError(t, "and by asking", h.join(t, "sam", nil), 429, "rate-limited")
	if n := strings.Count(logged.String(), `msg="auth failure" user=sam ip=127.0.0.1`); n != 5 {
		t.Errorf("five wrong guesses logged %d auth failures: %s", n, logged.String())
	}
	if h.srv.limiter.Take("login-acct:sam") {
		t.Error("the name was not charged, so another address could go on")
	}
	// Whoever has no name to prove is not held up by it.
	wantStatus(t, h.join(t, "ann", map[string]any{"inviteToken": iv.Token}), 201, "somebody else joining by the invite")
}

// Whoever finds a browser signed in has the account and not its password,
// which a new one asks for: trying it there is held to a few tries, and
// logged for fail2ban, as at the sign-in form. They are tries of their own,
// or strangers hammering a name at the sign-in form would keep its owner
// from a new password.
func TestTheCurrentPasswordIsNotThereToGuess(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var logged bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&logged, nil))
	userID, tokens, _ := wsAccount(t, h, "frodo")
	const next = "a-new-long-password"
	change := func(current string) *http.Response {
		return reqAs(t, h, "PUT", "/api/v1/users/"+userID+"/password", tokens[0],
			map[string]any{"currentPassword": current, "newPassword": next})
	}
	signIn := func(password string) *http.Response {
		return reqAs(t, h, "POST", "/api/v1/auth/login", "", map[string]any{"username": "frodo", "password": password})
	}
	for i := range 5 {
		wantError(t, "a stranger's guess", signIn(fmt.Sprintf("guess-number-%d", i)), 401, "unauthenticated")
	}
	wantError(t, "signing in after them", signIn(testPassword), 429, "rate-limited")
	wantStatus(t, change(testPassword), 204, "the owner's new password all the same")

	logged.Reset()
	for range 6 {
		wantError(t, "a change that sends none", change(""), 403, "forbidden")
	}
	for i := range 5 {
		wantError(t, "a guess", change(fmt.Sprintf("guess-number-%d", i)), 403, "forbidden")
	}
	wantError(t, "the sixth guess, though right", change(next), 429, "rate-limited")
	if n := strings.Count(logged.String(), `msg="auth failure" user=frodo ip=127.0.0.1`); n != 5 {
		t.Errorf("five wrong guesses logged %d auth failures: %s", n, logged.String())
	}
	wantStatus(t, h.putJSON(t, "/api/v1/users/"+userID+"/password",
		map[string]any{"newPassword": "a-reset-long-password"}), 204, "an administrator's reset, which guesses nothing")
}

// An account that came by single sign-on has no password to prove: its
// first is set with the session alone, and the next asks for that one.
func TestTheFirstPasswordOfASingleSignOnAccount(t *testing.T) {
	t.Parallel()
	idp := newFakeIdP(t)
	idp.claims["preferred_username"] = "sam"
	ts := newOidcTestServer(t, idp)
	bootstrap(t, ts)
	resp := signInBySSO(t, ts.URL, "app")
	resp.Body.Close()
	code := mustQueryParam(t, resp.Header.Get("Location"), "code")
	sam := decode[LoginResponse](t, postJSON(t, ts.URL+"/api/v1/auth/oidc/exchange", "", `{"code":"`+code+`"}`))
	set := func(password string) *http.Response {
		return putJSON(t, ts, "/api/v1/users/"+sam.User.Id+"/password", sam.Token, map[string]any{"newPassword": password})
	}
	wantStatus(t, set(testPassword), 204, "the first password")
	loginAs(t, ts, "sam", testPassword)
	wantError(t, "the next without the current one", set("a-new-long-password"), 403, "forbidden")
}

// Attempts sent together are counted like ones sent in turn.
func TestABurstOfSignInsIsHeldToTheBudget(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var wg sync.WaitGroup
	var checked atomic.Int32
	for i := range 40 {
		wg.Go(func() {
			resp, err := http.Post(h.ts.URL+"/api/v1/auth/login", "application/json",
				strings.NewReader(fmt.Sprintf(`{"username":"admin","password":"guess-number-%d"}`, i)))
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			if resp.StatusCode == 401 {
				checked.Add(1)
			}
		})
	}
	wg.Wait()
	if checked.Load() != 5 {
		t.Errorf("one address had %d passwords checked at once, want the 5 it may", checked.Load())
	}
}

// A waiting person who tries the login form writes nothing fail2ban acts
// on, and pays like anybody guessing so that they cannot have the server
// hash passwords for free, nor clear the count between guesses at others.
func TestAWaitingPersonAtTheLoginForm(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var logged bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&logged, nil))
	h.takeRequests(t, true)
	wantStatus(t, h.join(t, "sam", nil), 201, "asking")
	signIn := func(name, password string) *http.Response {
		return reqAs(t, h, "POST", "/api/v1/auth/login", "", map[string]any{"username": name, "password": password})
	}
	for range 2 {
		wantError(t, "signing in while waiting", signIn("sam", testPassword), 403, "account-pending")
	}
	if strings.Contains(logged.String(), authFailureLog) {
		t.Errorf("a waiting person logged as an auth failure: %s", logged.String())
	}
	for range 2 {
		wantError(t, "a guess", signIn("admin", "guess-guess"), 401, "unauthenticated")
	}
	wantError(t, "signing in between guesses", signIn("sam", testPassword), 403, "account-pending")
	wantError(t, "the next one", signIn("admin", testPassword), 429, "rate-limited")
}

// signInBySSO runs one single sign-on in mode and answers the callback's
// answer.
func signInBySSO(t *testing.T, base, mode string) *http.Response {
	t.Helper()
	client := noRedirect()
	start := base + "/api/v1/auth/oidc/start?provider=dex&mode=" + mode
	if mode == "loopback" {
		start += "&port=54321"
	}
	resp, err := client.Get(start)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	state := mustQueryParam(t, resp.Header.Get("Location"), "state")
	resp, err = client.Get(base + "/api/v1/auth/oidc/callback?code=fake-code&state=" + url.QueryEscape(state))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestASingleSignOnNewcomerIsSentToTheirRequest(t *testing.T) {
	t.Parallel()
	idp := newFakeIdP(t)
	idp.claims["preferred_username"] = "sam"
	ts := newOidcTestServer(t, idp)
	admin := bootstrap(t, ts).Token
	wantStatus(t, putJSON(t, ts, "/api/v1/admin/settings", admin, map[string]any{"ssoApproval": true}), 200, "the approval switch")

	resp := signInBySSO(t, ts.URL, "web")
	resp.Body.Close()
	page, secret, ok := strings.Cut(resp.Header.Get("Location"), "#")
	if resp.StatusCode != 302 || page != "/join" || !ok || !strings.HasPrefix(secret, "wxr_") {
		t.Fatalf("a browser is sent to %q (%d), want the page that follows the request", resp.Header.Get("Location"), resp.StatusCode)
	}
	if len(resp.Cookies()) != 0 {
		t.Errorf("waiting set %v", resp.Cookies())
	}
	st := decode[JoinStatus](t, postJSON(t, ts.URL+"/api/v1/auth/join/status", "", `{"secret":"`+secret+`"}`))
	if st.State != JoinRequestStateWaiting || st.Username != "sam" || st.Provider == nil || *st.Provider != "dex" {
		t.Errorf("the request = %+v", st)
	}

	exchange := func() *http.Response {
		t.Helper()
		resp := signInBySSO(t, ts.URL, "app")
		resp.Body.Close()
		code := mustQueryParam(t, resp.Header.Get("Location"), "code")
		return postJSON(t, ts.URL+"/api/v1/auth/oidc/exchange", "", `{"code":"`+code+`"}`)
	}
	wantError(t, "a phone that waits", exchange(), 403, "account-pending")
	// The provider's page is done with, the code still to be typed in.
	resp = signInBySSO(t, ts.URL, "app")
	resp.Body.Close()
	early := mustQueryParam(t, resp.Header.Get("Location"), "code")

	waiting := decode[JoinRequestPage](t, get(t, ts, "/api/v1/users/requests", admin))
	if len(waiting.Requests) != 1 {
		t.Fatalf("who waits = %+v", waiting)
	}
	one := ts.URL + "/api/v1/users/requests/" + waiting.Requests[0].Id
	wantStatus(t, postJSON(t, one+"/decline", admin, `{"reason":"Who?"}`), 204, "declining")
	if params := wantError(t, "a phone that was declined", exchange(), 403, "request-declined"); params["words"] != "Who?" {
		t.Errorf("it says %v", params)
	}
	wantStatus(t, postJSON(t, one+"/approve", admin, `{}`), 200, "letting them in after all")
	if in := decode[LoginResponse](t, postJSON(t, ts.URL+"/api/v1/auth/oidc/exchange", "", `{"code":"`+early+`"}`)); in.User.Username != "sam" {
		t.Errorf("a code from before the approval = %+v, want sam signed in", in)
	}
	if in := decode[LoginResponse](t, exchange()); in.User.Username != "sam" {
		t.Errorf("a phone once approved = %+v", in)
	}
	resp = signInBySSO(t, ts.URL, "web")
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); loc != "/" || len(resp.Cookies()) == 0 {
		t.Errorf("a browser once approved is sent to %q with %v", loc, resp.Cookies())
	}
}

// Strangers can send these, so what they send is bounded.
func TestWhatJoiningTakesIsBounded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.takeRequests(t, true)
	for what, more := range map[string]map[string]any{
		"a note":         {"note": strings.Repeat("n", 501)},
		"a display name": {"displayName": strings.Repeat("n", 129)},
		"a token":        {"inviteToken": strings.Repeat("n", 257)},
		"a name":         {"username": strings.Repeat("n", 65)},
		"a password":     {"password": strings.Repeat("n", 1025)},
	} {
		wantError(t, what+" past its length", h.join(t, "sam", more), 400, "invalid-request")
	}
	for _, path := range []string{"/api/v1/auth/join/preview", "/api/v1/auth/join/status"} {
		for _, v := range []string{"", strings.Repeat("n", 257)} {
			raw, _ := json.Marshal(map[string]string{"token": v, "secret": v})
			wantError(t, path, postJSON(t, h.ts.URL+path, "", string(raw)), 400, "invalid-request")
		}
	}
	wantStatus(t, h.join(t, "sam", map[string]any{"note": strings.Repeat("\u044f", 500)}), 201, "a note of 500 letters")
}
