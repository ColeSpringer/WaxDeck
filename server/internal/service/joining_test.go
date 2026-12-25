package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/auth"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

// testSealer is the sealer a fixture that needs one configures.
func testSealer(t *testing.T) *auth.Sealer {
	t.Helper()
	sealer, err := auth.NewSealer([]byte("0123456789abcdef0123456789abcdef"), "waxdeck-app-password-v1")
	if err != nil {
		t.Fatal(err)
	}
	return sealer
}

// newAdminFixture is a Library over an empty catalog plus an admin
// context: enough for the account, joining, settings, and schedule
// surfaces, which never touch media.
func newAdminFixture(t *testing.T) (context.Context, *Library, *UserCtx) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := wdb.Open(ctx, filepath.Join(t.TempDir(), "waxdeck.db"))
	if err != nil {
		t.Fatal(err)
	}
	group := supervise.NewGroup(log)
	svc, err := Open(ctx, Config{
		DataDir: t.TempDir(),
		Roots:   []Root{{Name: "lib", Path: t.TempDir()}},
		Sealer:  testSealer(t),
		Logger:  log,
	}, store, group)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		group.Wait()
		svc.Close()
		store.Close()
	})
	acct, err := svc.Identity.CreateAccount(ctx, AccountCreate{
		Username: "admin", Password: "correct-horse", Roles: []string{"admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	uc, err := svc.Grants.UserCtxFor(ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, svc, uc
}

// takeRequests has the server take requests to join.
func takeRequests(t *testing.T, ctx context.Context, svc *Library, admin *UserCtx) {
	t.Helper()
	on := true
	if _, err := svc.Settings.AdminSettingsPut(ctx, admin, AdminSettingsChange{JoinRequestsEnabled: &on}); err != nil {
		t.Fatal(err)
	}
}

// joinPassword is what everybody in these tests signs in with.
const joinPassword = "password123"

// asked is a request to join as its two sides hold it.
type asked struct {
	JoinRequest
	Secret string
}

// askToJoin files a request under name.
func askToJoin(t *testing.T, ctx context.Context, svc *Library, name string) asked {
	t.Helper()
	secret, err := svc.Identity.AskToJoin(ctx, JoinSubmission{Username: name, Password: joinPassword, Note: "it is " + name})
	if err != nil {
		t.Fatalf("asking to join as %s: %v", name, err)
	}
	page, err := svc.Identity.JoinRequests(ctx, "", "", 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range page.Requests {
		if r.Username == name {
			return asked{r, secret}
		}
	}
	t.Fatalf("%s is not among the %d who wait", name, len(page.Requests))
	return asked{}
}

// refusedFor fails the test unless err is a refusal of kind for reason.
func refusedFor(t *testing.T, what string, err error, kind ErrorKind, reason string) {
	t.Helper()
	if KindOf(err) != kind || RefusalParams(err)["reason"] != reason {
		t.Errorf("%s = %v (%s, %v), want %s for %s", what, err, KindOf(err), RefusalParams(err), kind, reason)
	}
}

// standsAt fails the test unless the request secret is of stands at state.
func standsAt(t *testing.T, ctx context.Context, svc *Library, secret, state string) *JoinStanding {
	t.Helper()
	st, err := svc.Identity.JoinStatus(ctx, secret)
	if err != nil {
		t.Fatalf("reading a request that should be %s: %v", state, err)
	}
	if st.State != state {
		t.Fatalf("the request stands at %s, want %s", st.State, state)
	}
	return st
}

// markerOf reports whether the account's stream carries a marker of kind
// after the event id.
func markerOf(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, after int64, kind string) bool {
	t.Helper()
	for _, e := range eventsAfter(t, ctx, svc, uc, after) {
		if e.Kind == kind {
			return true
		}
	}
	return false
}

func accountNamed(t *testing.T, ctx context.Context, svc *Library, name string) *wdb.User {
	t.Helper()
	u, err := svc.db.UserByUsername(ctx, name)
	if errors.Is(err, wdb.ErrNotFound) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestARequestIsNoAccountUntilItIsApproved(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	_, err := svc.Identity.AskToJoin(ctx, JoinSubmission{Username: "sam", Password: joinPassword})
	refusedFor(t, "asking a server that takes no requests", err, KindJoinRefused, JoinRequestsOff)

	takeRequests(t, ctx, svc, admin)
	sam := askToJoin(t, ctx, svc, "sam")
	if sam.Note != "it is sam" || sam.State != wdb.JoinWaiting {
		t.Errorf("the request reads %+v", sam.JoinRequest)
	}
	if u := accountNamed(t, ctx, svc, "sam"); u != nil {
		t.Fatalf("asking made the account %s", u.ID)
	}
	standsAt(t, ctx, svc, sam.Secret, wdb.JoinWaiting)

	// The right password learns that it waits, a wrong one nothing.
	u, st, err := svc.Identity.VerifyLogin(ctx, "Sam", joinPassword)
	if err != nil || u != nil || st == nil || KindOf(st.Refusal()) != KindAccountPending {
		t.Errorf("signing in while waiting = %v, %+v, %v", u, st, err)
	}
	if u, st, err := svc.Identity.VerifyLogin(ctx, "sam", "not-the-password"); u != nil || st != nil || err != nil {
		t.Errorf("a wrong password while waiting = %v, %+v, %v, want nothing", u, st, err)
	}

	perms := DefaultPermissions()
	perms.Delete = true
	acct, err := svc.Identity.ApproveJoinRequest(ctx, admin, sam.ID, AccountShape{Permissions: &perms, UploadEnabled: true, UploadQuotaBytes: 5 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if !acct.User.Permissions().Delete || !acct.User.UploadEnabled || acct.User.UploadQuotaBytes != 5<<20 {
		t.Errorf("the approved account may do %+v", acct.User)
	}
	if u, st, err := svc.Identity.VerifyLogin(ctx, "sam", joinPassword); err != nil || st != nil || u == nil || u.ID != acct.User.ID {
		t.Errorf("signing in once approved = %v, %+v, %v", u, st, err)
	}
	standsAt(t, ctx, svc, sam.Secret, wdb.JoinApproved)
	if r, err := svc.db.JoinRequestByID(ctx, sam.ID); err != nil || r.PasswordHash != "" {
		t.Errorf("the approved request still holds a password hash (%v)", err)
	}
	_, err = svc.Identity.ApproveJoinRequest(ctx, admin, sam.ID, AccountShape{})
	refusedFor(t, "approving twice", err, KindConflict, "request-decided")
	refusedFor(t, "declining an approved request", svc.Identity.DeclineJoinRequest(ctx, admin, sam.ID, ""), KindConflict, "request-decided")

	// The account gone, so is what the request said of it.
	if _, err := svc.Identity.DeleteAccount(ctx, admin, acct.User.ID, AccountDeletion{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Identity.JoinStatus(ctx, sam.Secret); KindOf(err) != KindNotFound {
		t.Errorf("a deleted account's request = %v, want not found", err)
	}
}

func TestADeclinedRequestSaysWhyAndFreesItsName(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	takeRequests(t, ctx, svc, admin)
	sam := askToJoin(t, ctx, svc, "sam")
	if err := svc.Identity.DeclineJoinRequest(ctx, admin, sam.ID, " Who are you? "); err != nil {
		t.Fatal(err)
	}
	if st := standsAt(t, ctx, svc, sam.Secret, wdb.JoinDeclined); st.Reason != "Who are you?" || st.DecidedAtNS == 0 {
		t.Errorf("the status reads %+v", st)
	}
	_, st, err := svc.Identity.VerifyLogin(ctx, "sam", joinPassword)
	if err != nil || st == nil || KindOf(st.Refusal()) != KindRequestDeclined || RefusalParams(st.Refusal())["words"] != "Who are you?" {
		t.Errorf("signing in once declined = %+v, %v", st, err)
	}
	page, err := svc.Identity.JoinRequests(ctx, wdb.JoinDeclined, "", 10)
	if err != nil || len(page.Requests) != 1 || page.Requests[0].DecidedBy != "admin" || page.Waiting != 0 {
		t.Errorf("the declined list = %+v (%v)", page, err)
	}

	// Somebody else takes the name: from then on it is theirs to sign in by.
	other, err := svc.Identity.CreateAccount(ctx, AccountCreate{Username: "SAM", Password: "another-pass"})
	if err != nil {
		t.Fatalf("the declined name is not free: %v", err)
	}
	if u, st, err := svc.Identity.VerifyLogin(ctx, "sam", "another-pass"); err != nil || st != nil || u == nil || u.ID != other.User.ID {
		t.Errorf("the name's new owner signing in = %v, %+v, %v", u, st, err)
	}
	if u, st, err := svc.Identity.VerifyLogin(ctx, "sam", joinPassword); u != nil || st != nil || err != nil {
		t.Errorf("the declined password on somebody else's account = %v, %+v, %v, want nothing", u, st, err)
	}
	_, err = svc.Identity.ApproveJoinRequest(ctx, admin, sam.ID, AccountShape{})
	refusedFor(t, "approving under a name that has gone", err, KindConflict, "username-taken")
}

// A decision taken back: the person signs in with what they chose.
func TestADeclinedRequestCanStillBeApproved(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	takeRequests(t, ctx, svc, admin)
	sam := askToJoin(t, ctx, svc, "sam")
	if err := svc.Identity.DeclineJoinRequest(ctx, admin, sam.ID, "Who are you?"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Identity.ApproveJoinRequest(ctx, admin, sam.ID, AccountShape{}); err != nil {
		t.Fatal(err)
	}
	if st := standsAt(t, ctx, svc, sam.Secret, wdb.JoinApproved); st.Reason != "" {
		t.Errorf("the approved request still says %q", st.Reason)
	}
	if u, _, err := svc.Identity.VerifyLogin(ctx, "sam", joinPassword); err != nil || u == nil {
		t.Errorf("signing in = %v, %v", u, err)
	}
}

// While somebody waits, no other way of making an account takes their
// name. A stranger is told it is taken, an administrator by whom.
func TestAWaitingRequestKeepsItsName(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	takeRequests(t, ctx, svc, admin)
	sam := askToJoin(t, ctx, svc, "sam")
	iv, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{MaxUses: 1})
	if err != nil {
		t.Fatal(err)
	}

	_, err = svc.Identity.CreateAccount(ctx, AccountCreate{Username: "Sam", Password: joinPassword})
	refusedFor(t, "creating an account under it", err, KindConflict, "username-asked-for")
	// Even with Sam's own password: the caller asks that, within a budget.
	_, err = svc.Identity.AskToJoin(ctx, JoinSubmission{Username: "SAM", Password: joinPassword})
	refusedFor(t, "asking for it too", err, KindConflict, "username-asked-for")
	refusedFor(t, "as a stranger hears it", ToStranger(err), KindConflict, "username-taken")
	_, err = svc.Identity.JoinByInvite(ctx, iv.Token, JoinSubmission{Username: "sam", Password: joinPassword})
	refusedFor(t, "joining under it", err, KindConflict, "username-asked-for")
	sso, st, err := svc.Identity.ResolveOidcAccount(ctx, OidcIdentity{Provider: "dex", Subject: "1", Username: "sam"})
	if err != nil || st != nil || sso.User.Username != "sam2" {
		t.Errorf("single sign-on under it = %+v, %+v, %v, want sam2", sso, st, err)
	}

	if _, err := svc.Identity.ApproveJoinRequest(ctx, admin, sam.ID, AccountShape{}); err != nil {
		t.Errorf("approving = %v", err)
	}
}

// Of the same ask sent twice at once, the second looks at the name before
// the first is filed. It is told who has it like one sent later, which is
// how the caller knows to ask whether they are the same person.
func TestAnAskOvertakenByAnotherIsToldWhoHasTheName(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	takeRequests(t, ctx, svc, admin)
	askToJoin(t, ctx, svc, "sam")
	file := func(name string) error {
		_, err := svc.Identity.fileRequest(ctx, wdb.JoinRequest{Username: name, PasswordHash: "x"}, nil, 0)
		return err
	}
	refusedFor(t, "a name somebody waits with", file("Sam"), KindConflict, nameAskedFor)
	refusedFor(t, "an account's name", file("admin"), KindConflict, "username-taken")
}

// Somebody asks, tells the administrator, and is sent a link. The caller
// has their password say that the waiting request is theirs.
func TestAnInviteSettlesTheRequestOfWhoeverUsesIt(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	takeRequests(t, ctx, svc, admin)
	sam := askToJoin(t, ctx, svc, "sam")
	iv, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{MaxUses: 1, AccountShape: AccountShape{UploadEnabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	acct, err := svc.Identity.JoinByInvite(ctx, iv.Token, JoinSubmission{Username: "Sam", Password: joinPassword, RequestID: sam.ID})
	if err != nil || acct.User.Username != "Sam" || !acct.User.UploadEnabled {
		t.Fatalf("joining under the name they asked for = %+v, %v", acct, err)
	}
	if u, st, err := svc.Identity.VerifyLogin(ctx, "sam", joinPassword); err != nil || st != nil || u == nil || u.ID != acct.User.ID {
		t.Errorf("signing in then = %+v, %+v, %v", u, st, err)
	}
	standsAt(t, ctx, svc, sam.Secret, wdb.JoinApproved)
	if page, err := svc.Identity.JoinRequests(ctx, "", "", 10); err != nil || page.Waiting != 0 {
		t.Errorf("who waits then = %+v (%v), want nobody", page, err)
	}
	if rows := eventRows(t, ctx, svc, admin, "join-requested"); len(rows) != 1 || rows[0].ResolvedAt.IsZero() {
		t.Errorf("the administrator's row = %+v, want it settled", rows)
	}
}

// What somebody asked to be called stands where they join without saying,
// and gives way to what they say.
func TestAnInviteKeepsTheDisplayNameAskedWith(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	takeRequests(t, ctx, svc, admin)
	iv, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{MaxUses: 0})
	if err != nil {
		t.Fatal(err)
	}
	for name, says := range map[string][2]string{"sam": {" ", "Samwise"}, "ros": {"Rosie", "Rosie"}} {
		if _, err := svc.Identity.AskToJoin(ctx, JoinSubmission{Username: name, Password: joinPassword, DisplayName: "Samwise"}); err != nil {
			t.Fatal(err)
		}
		r, err := svc.db.JoinRequestByUsername(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		acct, err := svc.Identity.JoinByInvite(ctx, iv.Token, JoinSubmission{
			Username: name, Password: joinPassword, DisplayName: says[0], RequestID: r.ID,
		})
		if err != nil || acct.User.DisplayName != says[1] {
			t.Errorf("%s, saying %q, joined as %+v (%v), want %q", name, says[0], acct, err, says[1])
		}
	}
}

func TestOnlySoManyRequestsWait(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	takeRequests(t, ctx, svc, admin)
	two := 2
	if _, err := svc.Settings.AdminSettingsPut(ctx, admin, AdminSettingsChange{JoinRequestLimit: &two}); err != nil {
		t.Fatal(err)
	}
	first := askToJoin(t, ctx, svc, "ann")
	askToJoin(t, ctx, svc, "bob")
	_, err := svc.Identity.AskToJoin(ctx, JoinSubmission{Username: "cat", Password: joinPassword})
	refusedFor(t, "the third", err, KindJoinRefused, JoinRequestsFull)
	// The provider vouched for this one, so the limit is not theirs.
	on := true
	if _, err := svc.Settings.AdminSettingsPut(ctx, admin, AdminSettingsChange{SSOApproval: &on}); err != nil {
		t.Fatal(err)
	}
	if _, st, err := svc.Identity.ResolveOidcAccount(ctx, OidcIdentity{Provider: "dex", Subject: "1", Username: "dee"}); err != nil || st == nil {
		t.Errorf("a single sign-on newcomer at the limit = %+v, %v", st, err)
	}
	if err := svc.Identity.DeclineJoinRequest(ctx, admin, first.ID, ""); err != nil {
		t.Fatal(err)
	}
	none := 0
	if _, err := svc.Settings.AdminSettingsPut(ctx, admin, AdminSettingsChange{JoinRequestLimit: &none}); err != nil {
		t.Fatal(err)
	}
	askToJoin(t, ctx, svc, "cat")
	page, err := svc.Identity.JoinRequests(ctx, "", "", 2)
	if err != nil || page.Waiting != 3 || len(page.Requests) != 2 || page.Requests[0].Username != "bob" || page.Next == "" {
		t.Fatalf("the first page = %+v (%v), want bob and dee of three", page, err)
	}
	rest, err := svc.Identity.JoinRequests(ctx, "", page.Next, 2)
	if err != nil || len(rest.Requests) != 1 || rest.Requests[0].Username != "cat" || rest.Next != "" {
		t.Fatalf("the second page = %+v (%v), want cat alone", rest, err)
	}
}

func TestDecidedRequestsGoAfterThirtyDays(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	takeRequests(t, ctx, svc, admin)
	old, fresh, waiting := askToJoin(t, ctx, svc, "old"), askToJoin(t, ctx, svc, "fresh"), askToJoin(t, ctx, svc, "waiting")
	for _, r := range []asked{old, fresh} {
		if err := svc.Identity.DeclineJoinRequest(ctx, admin, r.ID, ""); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-31 * 24 * time.Hour).UnixNano()
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE join_requests SET decided_at_ns = ? WHERE id = ?`, past, old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE join_requests SET created_at_ns = ? WHERE id = ?`, past, waiting.ID); err != nil {
		t.Fatal(err)
	}
	svc.Identity.SweepJoinRequests(ctx)
	if _, err := svc.Identity.JoinStatus(ctx, old.Secret); KindOf(err) != KindNotFound {
		t.Errorf("a request decided a month ago = %v, want it gone", err)
	}
	standsAt(t, ctx, svc, fresh.Secret, wdb.JoinDeclined)
	standsAt(t, ctx, svc, waiting.Secret, wdb.JoinWaiting)
}

func TestInviteLifecycle(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	iv, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{Note: "for grandma", MaxUses: 1, ExpiresInDays: 7,
		AccountShape: AccountShape{UploadEnabled: true, UploadQuotaBytes: 1 << 20}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(iv.Token, "wxi_") || iv.URL != "/join#"+iv.Token || iv.State != InviteLive {
		t.Fatalf("a new invite = %+v", iv)
	}
	if left := time.Until(time.Unix(0, iv.ExpiresAtNS)); left < 6*24*time.Hour || left > 7*24*time.Hour {
		t.Errorf("a week's invite works for %v", left)
	}
	svc.Integrations.publicBase = "https://wax.example.com"
	if again, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{}); err != nil || again.URL != "https://wax.example.com/join#"+again.Token {
		t.Errorf("a link of a server that knows its address = %q (%v)", again.URL, err)
	}

	acct, err := svc.Identity.JoinByInvite(ctx, " "+iv.Token+"\n", JoinSubmission{Username: "grandma", Password: joinPassword, DisplayName: "Gran"})
	if err != nil {
		t.Fatal(err)
	}
	if !acct.User.UploadEnabled || acct.User.UploadQuotaBytes != 1<<20 || acct.User.DisplayName != "Gran" {
		t.Errorf("the invited account = %+v", acct.User)
	}
	_, err = svc.Identity.JoinByInvite(ctx, iv.Token, JoinSubmission{Username: "grandpa", Password: joinPassword})
	refusedFor(t, "a second join by it", err, KindJoinRefused, JoinInviteUsed)

	list, err := svc.Identity.Invites(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("invites = %+v (%v)", list, err)
	}
	used := list[1]
	if used.Token != "" || used.URL != "" || used.State != InviteUsedUp || len(used.Joined) != 1 ||
		used.Joined[0].Username != "grandma" || used.Joined[0].UserID != acct.User.ID {
		t.Errorf("the used invite lists as %+v", used)
	}
	if _, err := svc.Identity.DeleteAccount(ctx, admin, acct.User.ID, AccountDeletion{}); err != nil {
		t.Fatal(err)
	}
	if list, err = svc.Identity.Invites(ctx); err != nil || list[1].Joined[0] != (InviteJoin{Username: "grandma", JoinedAtNS: used.Joined[0].JoinedAtNS}) {
		t.Errorf("who joined, once deleted, lists as %+v (%v)", list[1].Joined, err)
	}
}

// Nobody can guess a token, so each says why it does not work: the
// invitee has to tell the one who made it.
func TestAnInviteThatCannotBeUsedSaysWhy(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	mint := func() InviteDTO {
		t.Helper()
		iv, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{MaxUses: 1, ExpiresInDays: 1})
		if err != nil {
			t.Fatal(err)
		}
		return iv
	}
	revoked, expired, used := mint(), mint(), mint()
	if err := svc.Identity.RevokeInvite(ctx, admin, revoked.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE invites SET expires_at_ns = 1 WHERE id = ?`, expired.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Identity.JoinByInvite(ctx, used.Token, JoinSubmission{Username: "sam", Password: joinPassword}); err != nil {
		t.Fatal(err)
	}
	for token, reason := range map[string]string{
		"wxi_nonsense": JoinInviteUnknown, revoked.Token: JoinInviteRevoked, expired.Token: JoinInviteExpired, used.Token: JoinInviteUsed,
	} {
		_, err := svc.Identity.PreviewInvite(ctx, token)
		refusedFor(t, "a look at it", err, KindJoinRefused, reason)
		// Looked at before the name, so a name somebody has says nothing.
		_, err = svc.Identity.JoinByInvite(ctx, token, JoinSubmission{Username: "admin", Password: joinPassword})
		refusedFor(t, "joining as somebody who is there", err, KindJoinRefused, reason)
	}
}

// An invite is its maker's word, and an administrator let go must not come
// back by a link they kept.
func TestAnInviteEndsWithItsMakersRights(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	made, err := svc.Identity.CreateAccount(ctx, AccountCreate{Username: "saruman", Password: "correct-horse", Roles: []string{"admin"}})
	if err != nil {
		t.Fatal(err)
	}
	maker, err := svc.Grants.UserCtxFor(ctx, made.User)
	if err != nil {
		t.Fatal(err)
	}
	iv, err := svc.Identity.CreateInvite(ctx, maker, InviteCreate{AccountShape: AccountShape{Roles: []string{"admin"}}})
	if err != nil {
		t.Fatal(err)
	}
	state := func() string {
		t.Helper()
		all, err := svc.Identity.Invites(ctx)
		if err != nil || len(all) != 1 || all[0].CreatedBy != "saruman" {
			t.Fatalf("the invites = %+v, %v", all, err)
		}
		return all[0].State
	}
	joins := func(what string) {
		t.Helper()
		_, err := svc.Identity.PreviewInvite(ctx, iv.Token)
		refusedFor(t, "a look at it, the maker "+what, err, KindJoinRefused, JoinInviteRevoked)
		_, err = svc.Identity.JoinByInvite(ctx, iv.Token, JoinSubmission{Username: "grima", Password: joinPassword})
		refusedFor(t, "joining by it, the maker "+what, err, KindJoinRefused, JoinInviteRevoked)
		if got := state(); got != InviteRevoked {
			t.Errorf("the maker %s, it lists as %s", what, got)
		}
		_, err = svc.Identity.ReissueInvite(ctx, admin, iv.ID)
		refusedFor(t, "a new link, the maker "+what, err, KindConflict, JoinInviteRevoked)
		if u := accountNamed(t, ctx, svc, "grima"); u != nil {
			t.Fatalf("the maker %s, it made %+v", what, u)
		}
	}
	yes, no := true, false
	if _, err := svc.Identity.UpdateAccount(ctx, maker.ID, AccountUpdate{Disabled: &yes}); err != nil {
		t.Fatal(err)
	}
	joins("disabled")
	if _, err := svc.Identity.UpdateAccount(ctx, maker.ID, AccountUpdate{Disabled: &no, Roles: []string{"user"}}); err != nil {
		t.Fatal(err)
	}
	joins("a member")
	// Let back in, so is their word.
	if _, err := svc.Identity.UpdateAccount(ctx, maker.ID, AccountUpdate{Roles: []string{"admin"}}); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != InviteLive {
		t.Errorf("the maker an administrator again, it lists as %s", got)
	}
	if _, err := svc.Identity.DeleteAccount(ctx, admin, maker.ID, AccountDeletion{}); err != nil {
		t.Fatal(err)
	}
	joins("gone")
}

func TestATakenNameCostsAnInviteNothing(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	iv, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{MaxUses: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Identity.JoinByInvite(ctx, iv.Token, JoinSubmission{Username: "admin", Password: joinPassword})
	refusedFor(t, "joining as somebody who is there", err, KindConflict, "username-taken")
	if _, err := svc.Identity.JoinByInvite(ctx, iv.Token, JoinSubmission{Username: "auntie", Password: joinPassword}); err != nil {
		t.Errorf("joining after that = %v", err)
	}
}

func TestOneOfTwoGetsTheLastUse(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	iv, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{MaxUses: 1})
	if err != nil {
		t.Fatal(err)
	}
	errs := make([]error, 4)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = svc.Identity.JoinByInvite(ctx, iv.Token, JoinSubmission{Username: fmt.Sprintf("cousin%d", i), Password: joinPassword})
		})
	}
	wg.Wait()
	joined := 0
	for i, err := range errs {
		if err == nil {
			joined++
			continue
		}
		refusedFor(t, fmt.Sprintf("cousin%d", i), err, KindJoinRefused, JoinInviteUsed)
		if u := accountNamed(t, ctx, svc, fmt.Sprintf("cousin%d", i)); u != nil {
			t.Errorf("cousin%d was refused and has an account", i)
		}
	}
	if joined != 1 {
		t.Errorf("%d joined by an invite for one", joined)
	}
}

// A longer life or another use brings a link back as it is; a new link
// ends the old one and starts the invite's life again. Revoked is for
// good.
func TestAnInviteCanBeBroughtBack(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	iv, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{MaxUses: 1, ExpiresInDays: 3})
	if err != nil {
		t.Fatal(err)
	}
	join := func(token, name string) error {
		_, err := svc.Identity.JoinByInvite(ctx, token, JoinSubmission{Username: name, Password: joinPassword})
		return err
	}
	expire := func() {
		t.Helper()
		if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE invites SET expires_at_ns = 1 WHERE id = ?`, iv.ID); err != nil {
			t.Fatal(err)
		}
	}
	days, uses := 30, 2
	expire()
	if got, err := svc.Identity.UpdateInvite(ctx, admin, iv.ID, InviteUpdate{ExpiresInDays: &days}); err != nil || got.State != InviteLive || got.Token != "" {
		t.Fatalf("a longer life = %+v (%v)", got, err)
	}
	if err := join(iv.Token, "one"); err != nil {
		t.Errorf("the link after it = %v", err)
	}
	if got, err := svc.Identity.UpdateInvite(ctx, admin, iv.ID, InviteUpdate{MaxUses: &uses}); err != nil || got.State != InviteLive || len(got.Joined) != 1 {
		t.Fatalf("another use = %+v (%v)", got, err)
	}
	expire()
	again, err := svc.Identity.ReissueInvite(ctx, admin, iv.ID)
	if err != nil || again.Token == iv.Token || again.State != InviteLive {
		t.Fatalf("a new link = %+v (%v)", again, err)
	}
	if left := time.Until(time.Unix(0, again.ExpiresAtNS)); left < 29*24*time.Hour {
		t.Errorf("a new link of a month's invite works for %v", left)
	}
	refusedFor(t, "the old link", join(iv.Token, "two"), KindJoinRefused, JoinInviteUnknown)
	if err := join(again.Token, "two"); err != nil {
		t.Errorf("the new link = %v", err)
	}

	one := 1
	if _, err := svc.Identity.UpdateInvite(ctx, admin, iv.ID, InviteUpdate{MaxUses: &one}); KindOf(err) != KindInvalid {
		t.Errorf("fewer uses than it had = %v, want invalid", err)
	}
	_, err = svc.Identity.ReissueInvite(ctx, admin, iv.ID)
	refusedFor(t, "a new link of a used-up invite", err, KindConflict, JoinInviteUsed)
	if err := svc.Identity.RevokeInvite(ctx, admin, iv.ID); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Identity.UpdateInvite(ctx, admin, iv.ID, InviteUpdate{MaxUses: new(int)})
	refusedFor(t, "bringing a revoked one back", err, KindConflict, JoinInviteRevoked)
	_, err = svc.Identity.ReissueInvite(ctx, admin, iv.ID)
	refusedFor(t, "a new link of a revoked one", err, KindConflict, JoinInviteRevoked)
	if err := svc.Identity.DeleteInvite(ctx, admin, iv.ID); err != nil {
		t.Fatal(err)
	}
	if list, err := svc.Identity.Invites(ctx); err != nil || len(list) != 0 {
		t.Errorf("after the delete = %+v (%v)", list, err)
	}
	for what, err := range map[string]error{
		"revoking": svc.Identity.RevokeInvite(ctx, admin, iv.ID), "deleting": svc.Identity.DeleteInvite(ctx, admin, iv.ID),
	} {
		if KindOf(err) != KindNotFound {
			t.Errorf("%s one that is gone = %v, want not found", what, err)
		}
	}
}

func TestAPreviewSaysWhatAnInviteGives(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	libs, err := svc.Roots.Libraries(ctx)
	if err != nil || len(libs) != 1 {
		t.Fatalf("libraries = %+v (%v)", libs, err)
	}
	name := "Frodo"
	if _, err := svc.Identity.UpdateAccount(ctx, admin.ID, AccountUpdate{DisplayName: &name}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		shape AccountShape
		want  InvitePreview
	}{
		{AccountShape{}, InvitePreview{InvitedBy: "Frodo", Roles: []string{"user"}}},
		{AccountShape{AccessMode: "granted", LibraryPIDs: []string{libs[0].PID}, UploadEnabled: true},
			InvitePreview{InvitedBy: "Frodo", Roles: []string{"user"}, Libraries: []string{"lib"}, UploadEnabled: true}},
		{AccountShape{AccessMode: "granted"}, InvitePreview{InvitedBy: "Frodo", Roles: []string{"user"}, Libraries: []string{}}},
		// An administrator sees every library whatever was granted.
		{AccountShape{Roles: []string{"admin"}, AccessMode: "granted"}, InvitePreview{InvitedBy: "Frodo", Roles: []string{"admin"}}},
	} {
		iv, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{AccountShape: c.shape, Note: "for nobody to see"})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := svc.Identity.PreviewInvite(ctx, iv.Token); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v previews as %+v (%v), want %+v", c.shape, got, err, c.want)
		}
	}
}

func identityOf(subject, name string, roles ...string) OidcIdentity {
	return OidcIdentity{Provider: "dex", Subject: subject, Username: name, Name: name, Email: name + "@example.com", Roles: roles}
}

func approveNewcomers(t *testing.T, ctx context.Context, svc *Library, admin *UserCtx, on bool) {
	t.Helper()
	if _, err := svc.Settings.AdminSettingsPut(ctx, admin, AdminSettingsChange{SSOApproval: &on}); err != nil {
		t.Fatal(err)
	}
}

func TestASingleSignOnNewcomerWaitsWhenAsked(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	if acct, st, err := svc.Identity.ResolveOidcAccount(ctx, identityOf("0", "early")); err != nil || st != nil || acct == nil {
		t.Fatalf("a newcomer by default = %+v, %+v, %v, want an account", acct, st, err)
	}
	approveNewcomers(t, ctx, svc, admin, true)

	acct, st, err := svc.Identity.ResolveOidcAccount(ctx, identityOf("1", "sam"))
	if err != nil || acct != nil || st == nil || st.State != wdb.JoinWaiting || st.Provider != "dex" {
		t.Fatalf("a newcomer = %+v, %+v, %v, want them to wait", acct, st, err)
	}
	// Signing in again is asking how it stands. The page each sign-in lands
	// on follows it by a secret of its own, and the one left open on the
	// laptop still answers once they have looked from a phone.
	_, again, err := svc.Identity.ResolveOidcAccount(ctx, identityOf("1", "sam"))
	if err != nil || again == nil || again.requestID != st.requestID {
		t.Fatalf("the second time = %+v, %v", again, err)
	}
	var pages []string
	for range 2 {
		secret, err := svc.Identity.FollowJoinRequest(ctx, st.requestID)
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, secret)
	}
	for _, secret := range pages {
		standsAt(t, ctx, svc, secret, wdb.JoinWaiting)
	}
	page, err := svc.Identity.JoinRequests(ctx, "", "", 10)
	if err != nil || len(page.Requests) != 1 || page.Requests[0].Email != "sam@example.com" {
		t.Fatalf("who waits = %+v (%v)", page.Requests, err)
	}
	// There is no password, so none signs in.
	if u, st, err := svc.Identity.VerifyLogin(ctx, "sam", ""); u != nil || st != nil || err != nil {
		t.Errorf("a password for them = %v, %+v, %v, want nothing", u, st, err)
	}

	if _, err := svc.Identity.ApproveJoinRequest(ctx, admin, page.Requests[0].ID, AccountShape{}); err != nil {
		t.Fatal(err)
	}
	if acct, st, err := svc.Identity.ResolveOidcAccount(ctx, identityOf("1", "sam")); err != nil || st != nil || acct == nil || acct.User.Username != "sam" {
		t.Errorf("signing in once approved = %+v, %+v, %v", acct, st, err)
	}
	// Whoever was in before the switch stays in.
	if acct, st, err := svc.Identity.ResolveOidcAccount(ctx, identityOf("0", "early")); err != nil || st != nil || acct == nil {
		t.Errorf("somebody with an account = %+v, %+v, %v", acct, st, err)
	}
	// The operator's own administrators never wait.
	if acct, st, err := svc.Identity.ResolveOidcAccount(ctx, identityOf("2", "boss", "admin", "user")); err != nil || st != nil || !hasRole(acct.User.Roles, "admin") {
		t.Errorf("the provider's administrator = %+v, %+v, %v", acct, st, err)
	}
}

func TestADeclinedNewcomerStaysOutAndAWaitingOneGetsInOnceNobodyWaits(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	approveNewcomers(t, ctx, svc, admin, true)
	for _, who := range []string{"out", "in"} {
		if _, _, err := svc.Identity.ResolveOidcAccount(ctx, identityOf(who, who)); err != nil {
			t.Fatal(err)
		}
	}
	page, err := svc.Identity.JoinRequests(ctx, "", "", 10)
	if err != nil || len(page.Requests) != 2 {
		t.Fatalf("who waits = %+v (%v)", page, err)
	}
	if err := svc.Identity.DeclineJoinRequest(ctx, admin, page.Requests[0].ID, "no"); err != nil {
		t.Fatal(err)
	}
	approveNewcomers(t, ctx, svc, admin, false)
	if acct, st, err := svc.Identity.ResolveOidcAccount(ctx, identityOf("out", "out")); err != nil || acct != nil || st == nil || st.State != wdb.JoinDeclined || st.Reason != "no" {
		t.Errorf("the declined one = %+v, %+v, %v", acct, st, err)
	}
	acct, st, err := svc.Identity.ResolveOidcAccount(ctx, identityOf("in", "in"))
	if err != nil || st != nil || acct == nil || acct.User.Username != "in" {
		t.Fatalf("the waiting one = %+v, %+v, %v", acct, st, err)
	}
	if page, err := svc.Identity.JoinRequests(ctx, "", "", 10); err != nil || page.Waiting != 0 {
		t.Errorf("who waits then = %+v (%v), want nobody", page, err)
	}
}

// Two tabs, or a laptop and a phone, come back from the provider together.
func TestTwoSignInsOfOneNewcomerAreOnePerson(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	both := func(ident OidcIdentity) (accts [2]*Account, standings [2]*JoinStanding) {
		t.Helper()
		var wg sync.WaitGroup
		var errs [2]error
		for i := range 2 {
			wg.Go(func() { accts[i], standings[i], errs[i] = svc.Identity.ResolveOidcAccount(ctx, ident) })
		}
		wg.Wait()
		if err := errors.Join(errs[:]...); err != nil {
			t.Fatalf("%s signing in twice at once = %v", ident.Username, err)
		}
		return accts, standings
	}
	for i := range 12 {
		approveNewcomers(t, ctx, svc, admin, true)
		who := identityOf(fmt.Sprint(i), fmt.Sprintf("sam-%d", i))
		accts, st := both(who)
		if accts[0] != nil || accts[1] != nil || st[0] == nil || st[1] == nil || st[0].requestID != st[1].requestID {
			t.Fatalf("a newcomer who waits = %+v, %+v, want one request", accts, st)
		}
		// Nobody waits any more, so both let them in.
		approveNewcomers(t, ctx, svc, admin, false)
		accts, st = both(who)
		if st[0] != nil || st[1] != nil || accts[0] == nil || accts[1] == nil || accts[0].User.ID != accts[1].User.ID {
			t.Fatalf("the same one let in = %+v, %+v, want one account", accts, st)
		}
	}
}

// Their name can go to somebody else while they are declined, and there is
// no asking for another: the provider says who they are.
func TestADeclinedNewcomerWhoseNameIsGoneCanStillGetIn(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	approveNewcomers(t, ctx, svc, admin, true)
	declined := func(who string) string {
		t.Helper()
		_, st, err := svc.Identity.ResolveOidcAccount(ctx, identityOf(who, who))
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Identity.DeclineJoinRequest(ctx, admin, st.requestID, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Identity.CreateAccount(ctx, AccountCreate{Username: who, Password: joinPassword}); err != nil {
			t.Fatal(err)
		}
		return st.requestID
	}
	id := declined("sam")
	secret, err := svc.Identity.FollowJoinRequest(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := svc.Identity.ApproveJoinRequest(ctx, admin, id, AccountShape{})
	if err != nil || acct.User.Username != "sam2" {
		t.Fatalf("approving sam = %+v, %v, want sam2", acct, err)
	}
	if st := standsAt(t, ctx, svc, secret, wdb.JoinApproved); st.Username != "sam2" {
		t.Errorf("their page calls them %s", st.Username)
	}
	if in, _, err := svc.Identity.ResolveOidcAccount(ctx, identityOf("sam", "sam")); err != nil || in == nil || in.User.ID != acct.User.ID {
		t.Errorf("signing in then = %+v, %v", in, err)
	}
	declined("pip")
	if in, _, err := svc.Identity.ResolveOidcAccount(ctx, identityOf("pip", "pip", "admin", "user")); err != nil || in == nil || in.User.Username != "pip2" {
		t.Errorf("made the provider's administrator = %+v, %v, want pip2", in, err)
	}
}

// The administrator's phone loses its connection as the answer is made.
func TestADecisionWhoseCallerLeftIsFinished(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	takeRequests(t, ctx, svc, admin)
	// leaves is a context that ends as soon as done says so.
	leaves := func(done func() bool) context.Context {
		caller, cancel := context.WithCancel(ctx)
		go func() {
			defer cancel()
			for !done() && ctx.Err() == nil {
				time.Sleep(50 * time.Microsecond)
			}
		}()
		return caller
	}
	for i := range 5 {
		sam := askToJoin(t, ctx, svc, fmt.Sprintf("sam%d", i))
		caller := leaves(func() bool {
			r, err := svc.db.JoinRequestByID(ctx, sam.ID)
			return err == nil && r.State != wdb.JoinWaiting
		})
		if _, err := svc.Identity.ApproveJoinRequest(caller, admin, sam.ID, AccountShape{}); err != nil {
			t.Fatalf("approving with the caller gone after it = %v", err)
		}
		for _, row := range eventRows(t, ctx, svc, admin, "join-requested") {
			if row.ResolvedAt.IsZero() {
				t.Fatalf("with nobody waiting a row still says %q", row.Body)
			}
		}
		if n := auditCount(t, ctx, svc, "user.approve"); n != i+1 {
			t.Fatalf("%d approvals on record, want %d", n, i+1)
		}
	}
	caller := leaves(func() bool {
		n, err := svc.db.CountWaitingJoinRequests(ctx)
		return err == nil && n > 0
	})
	if _, err := svc.Identity.AskToJoin(caller, JoinSubmission{Username: "bill", Password: joinPassword}); err != nil {
		t.Fatal(err)
	}
	if n := auditCount(t, ctx, svc, "join.request"); n != 6 {
		t.Errorf("%d requests on record, want 6", n)
	}
}

func auditCount(t *testing.T, ctx context.Context, svc *Library, action string) int {
	t.Helper()
	var n int
	if err := svc.db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = ?`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestANewcomersClaimsMakeAUsableName(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newAdminFixture(t)
	acct, _, err := svc.Identity.ResolveOidcAccount(ctx, OidcIdentity{Provider: "dex", Subject: "1", Username: "sam\nwise", Name: strings.Repeat("n", 300)})
	if err != nil {
		t.Fatal(err)
	}
	if acct.User.Username != "sam wise" || len(acct.User.DisplayName) != 128 {
		t.Errorf("the account goes by %q, %q", acct.User.Username, acct.User.DisplayName)
	}
	for _, name := range []string{"", " sam", "a\nb", strings.Repeat("n", 65)} {
		if _, err := svc.Identity.CreateAccount(ctx, AccountCreate{Username: name, Password: joinPassword}); KindOf(err) != KindInvalid {
			t.Errorf("an account named %q = %v, want invalid", name, err)
		}
	}
	// Counted in characters, as the contract says.
	if _, err := svc.Identity.CreateAccount(ctx, AccountCreate{Username: strings.Repeat("\u044f", 64), Password: joinPassword}); err != nil {
		t.Errorf("64 letters of two bytes each = %v", err)
	}
}

// One row in each administrator's inbox counts who waits, named, up and
// down, and is settled once nobody does. A row an administrator deleted
// comes back with the next request and not with a decision.
func TestWhoWaitsIsOneRowInEveryAdministratorsInbox(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	acct, err := svc.Identity.CreateAccount(ctx, AccountCreate{Username: "second-admin", Password: "correct-horse", Roles: []string{"admin"}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Grants.UserCtxFor(ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	takeRequests(t, ctx, svc, admin)
	_, err = svc.Integrations.CreateServerNotificationTarget(ctx, NotificationTargetInput{
		Kind: "webhook", Label: "hook", Config: json.RawMessage(`{"url":"https://hooks.example.com/x"}`), EnabledEvents: []string{"join-requested"},
	})
	if err != nil {
		t.Fatal(err)
	}
	row := func(uc *UserCtx) *InboxNotification {
		t.Helper()
		rows := eventRows(t, ctx, svc, uc, "join-requested")
		if len(rows) > 1 {
			t.Fatalf("%d rows for %s: %+v", len(rows), uc.ID, rows)
		}
		if len(rows) == 0 {
			return nil
		}
		return &rows[0]
	}
	says := func(uc *UserCtx, count int, body string) {
		t.Helper()
		if r := row(uc); r == nil || r.Count != count || r.Body != body || !r.ResolvedAt.IsZero() {
			t.Errorf("the row of %s = %+v, want %d and %q", uc.ID, r, count, body)
		}
	}
	people := []asked{askToJoin(t, ctx, svc, "ann")}
	says(admin, 1, "ann asked to join.")
	for _, name := range []string{"bob", "cat", "dee"} {
		people = append(people, askToJoin(t, ctx, svc, name))
	}
	for _, uc := range []*UserCtx{admin, second} {
		says(uc, 4, "ann, bob, cat and 1 more asked to join.")
	}
	var pushes int
	if err := svc.db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM notify_outbox WHERE event = 'join-requested'`).Scan(&pushes); err != nil || pushes != 4 {
		t.Errorf("%d pushes for four requests (%v)", pushes, err)
	}

	if err := svc.Integrations.ClearNotifications(ctx, second); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Identity.ApproveJoinRequest(ctx, admin, people[0].ID, AccountShape{}); err != nil {
		t.Fatal(err)
	}
	says(admin, 3, "bob, cat and dee asked to join.")
	if r := row(second); r != nil {
		t.Errorf("a decision brought back a deleted row: %+v", r)
	}
	askToJoin(t, ctx, svc, "eve")
	says(second, 4, "bob, cat, dee and 1 more asked to join.")

	// No administrator any more, nothing of theirs to answer.
	if _, err := svc.Identity.UpdateAccount(ctx, second.ID, AccountUpdate{Roles: []string{"user"}}); err != nil {
		t.Fatal(err)
	}
	page, err := svc.Identity.JoinRequests(ctx, "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range page.Requests {
		if err := svc.Identity.DeclineJoinRequest(ctx, admin, r.ID, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, uc := range []*UserCtx{admin, second} {
		if r := row(uc); r == nil || r.ResolvedAt.IsZero() {
			t.Errorf("with nobody waiting the row of %s = %+v, want it settled", uc.ID, r)
		}
	}
}

// Whoever stops being an administrator has no row left open, and whoever
// becomes one while somebody waits gets one, however either came about.
// Nobody else's deleted row comes back for it.
func TestTheRowOfWhoWaitsFollowsTheAdministrators(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	takeRequests(t, ctx, svc, admin)
	askToJoin(t, ctx, svc, "ann")
	if err := svc.Integrations.ClearNotifications(ctx, admin); err != nil {
		t.Fatal(err)
	}
	stands := func(what, userID string, want bool) {
		t.Helper()
		open := 0
		for _, row := range eventRows(t, ctx, svc, &UserCtx{ID: userID}, "join-requested") {
			if row.ResolvedAt.IsZero() {
				open++
			}
		}
		if want && open != 1 || !want && open != 0 {
			t.Errorf("%s, they have %d open rows, want one: %v", what, open, want)
		}
	}
	yes, no := true, false
	second := otherAccount(t, ctx, svc, "second")
	for _, step := range []struct {
		what string
		upd  AccountUpdate
		want bool
	}{
		{"made an administrator", AccountUpdate{Roles: []string{"admin"}}, true},
		{"disabled", AccountUpdate{Disabled: &yes}, false},
		{"let back in", AccountUpdate{Disabled: &no}, true},
		{"a member", AccountUpdate{Roles: []string{"user"}}, false},
	} {
		if _, err := svc.Identity.UpdateAccount(ctx, second.ID, step.upd); err != nil {
			t.Fatal(err)
		}
		stands(step.what, second.ID, step.want)
	}
	for _, step := range []struct {
		role string
		want bool
	}{{"user", false}, {"admin", true}, {"user", false}} {
		acct, _, err := svc.Identity.ResolveOidcAccount(ctx, identityOf("1", "sso", step.role))
		if err != nil {
			t.Fatal(err)
		}
		stands("signed in as "+step.role+" by the provider's groups", acct.User.ID, step.want)
	}
	third, err := svc.Identity.CreateAccount(ctx, AccountCreate{Username: "third", Password: "correct-horse", Roles: []string{"admin"}})
	if err != nil {
		t.Fatal(err)
	}
	stands("added as an administrator", third.User.ID, true)
	stands("having deleted theirs", admin.ID, false)
}

func TestWhoeverMadeAnInviteHearsWhoUsedIt(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	iv, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{Note: "for grandma"})
	if err != nil {
		t.Fatal(err)
	}
	tail := eventTail(t, ctx, svc, admin)
	acct, err := svc.Identity.JoinByInvite(ctx, iv.Token, JoinSubmission{Username: "grandma", Password: joinPassword})
	if err != nil {
		t.Fatal(err)
	}
	rows := eventRows(t, ctx, svc, admin, "invite-used")
	if len(rows) != 1 || rows[0].TargetPID != acct.User.ID || rows[0].Body != `grandma joined with your invite "for grandma".` {
		t.Errorf("the inviter's row = %+v", rows)
	}
	if !markerOf(t, ctx, svc, admin, tail, eventPeople) {
		t.Error("nothing told the administrators' screens")
	}
	e := onlyAuditEntry(t, ctx, svc, "user.join")
	if e.ActorID != acct.User.ID || e.ActorName != "grandma" || e.TargetPID != acct.User.ID ||
		e.Detail["invite"] != iv.ID || e.Detail["inviteNote"] != "for grandma" || e.Detail["invitedBy"] != "admin" {
		t.Errorf("user.join = %+v, want grandma's own act by the invite", e)
	}
}

// Whoever asks to join has no account, so the log names them as they
// named themselves.
func TestARequestIsOnTheRecord(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	takeRequests(t, ctx, svc, admin)
	tail := eventTail(t, ctx, svc, admin)
	sam := askToJoin(t, ctx, svc, "sam")
	if !markerOf(t, ctx, svc, admin, tail, eventPeople) {
		t.Error("nothing told the administrators' screens")
	}
	if e := onlyAuditEntry(t, ctx, svc, "join.request"); e.ActorID != "" || e.ActorName != "sam" || e.TargetPID != sam.ID || e.TargetName != "sam" {
		t.Errorf("join.request = %+v", e)
	}
	if err := svc.Identity.DeclineJoinRequest(ctx, admin, sam.ID, "no"); err != nil {
		t.Fatal(err)
	}
	if e := onlyAuditEntry(t, ctx, svc, "join.decline"); e.ActorID != admin.ID || e.TargetName != "sam" || e.Detail["reason"] != "no" {
		t.Errorf("join.decline = %+v", e)
	}
}

// onlyAuditEntry is the one entry an action left in the log.
func onlyAuditEntry(t *testing.T, ctx context.Context, svc *Library, action string) AuditEventDTO {
	t.Helper()
	page, err := svc.Audit.Events(ctx, AuditFilter{Action: action}, "", 10)
	if err != nil || len(page.Events) != 1 {
		t.Fatalf("%s audit = %+v (%v), want one entry", action, page.Events, err)
	}
	return page.Events[0]
}

// A revoked invite is recorded under its note, the one name an
// administrator knows it by; one made without a note has none, and one
// that is not there is revoked by no one.
func TestAnInviteRevokeNamesItsInvite(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	noted, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{Note: "for grandma"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Identity.RevokeInvite(ctx, admin, noted.ID); err != nil {
		t.Fatal(err)
	}
	e := onlyAuditEntry(t, ctx, svc, "invite.revoke")
	if e.TargetPID != noted.ID || e.TargetName != "for grandma" || e.ActorID != admin.ID {
		t.Fatalf("invite.revoke = %+v, want %s named for grandma, revoked by %s", e, noted.ID, admin.ID)
	}

	bare, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Identity.RevokeInvite(ctx, admin, bare.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Identity.RevokeInvite(ctx, admin, PrefixInvite+"-nobody"); KindOf(err) != KindNotFound {
		t.Fatalf("revoking an absent invite: got %v, want not found", err)
	}
	page, err := svc.Audit.Events(ctx, AuditFilter{Action: "invite.revoke"}, "", 10)
	if err != nil || len(page.Events) != 2 || page.Events[0].TargetPID != bare.ID || page.Events[0].TargetName != "" {
		t.Fatalf("invite.revoke entries = %+v (%v), want the note-less invite's after the first, unnamed, and none for the absent one",
			page.Events, err)
	}
}

// An approval records everything it left the account holding, roles,
// library access, uploads and permissions alike, lists reading [] when
// empty, under the names an account edit lists them by.
func TestAnApprovalRecordsWhatItAssigned(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	takeRequests(t, ctx, svc, admin)
	libs, err := svc.Roots.Libraries(ctx)
	if err != nil || len(libs) != 1 {
		t.Fatalf("libraries = %+v (%v), want the fixture's one", libs, err)
	}
	for _, c := range []struct {
		name     string
		approval AccountShape
		want     map[string]string
	}{
		{"sam", AccountShape{Roles: []string{"admin"}, AccessMode: "granted", LibraryPIDs: []string{libs[0].PID},
			Permissions:   &Permissions{Download: true, MaxTranscodeKbps: 192},
			UploadEnabled: true, UploadQuotaBytes: 1 << 20}, map[string]string{
			"roles": "[admin]", "libraryAccess.mode": "granted", "libraryAccess.libraryPids": "[" + libs[0].PID + "]",
			"uploadEnabled": "true", "uploadQuotaBytes": "1.048576e+06",
			"permissions.download": "true", "permissions.delete": "false", "permissions.maxTranscodeKbps": "192",
			"permissions.tagDeny": "[]",
		}},
		{"kim", AccountShape{}, map[string]string{
			"roles": "[user]", "libraryAccess.mode": "all", "libraryAccess.libraryPids": "[]", "uploadEnabled": "false",
		}},
	} {
		acct, err := svc.Identity.ApproveJoinRequest(ctx, admin, askToJoin(t, ctx, svc, c.name).ID, c.approval)
		if err != nil {
			t.Fatal(err)
		}
		page, err := svc.Audit.Events(ctx, AuditFilter{Action: "user.approve", TargetPID: acct.User.ID}, "", 10)
		if err != nil || len(page.Events) != 1 {
			t.Fatalf("%s: user.approve entries = %+v (%v), want one", c.name, page.Events, err)
		}
		d := page.Events[0].Detail
		for k, want := range c.want {
			if got := fmt.Sprint(d[k]); got != want {
				t.Errorf("%s: user.approve %s = %s, want %s (detail %v)", c.name, k, got, want, d)
			}
		}
		for _, k := range []string{"permissions.explicitContent", "permissions.sharedOutputs", "permissions.managePodcasts", "permissions.tagAllow"} {
			if _, ok := d[k]; !ok {
				t.Errorf("%s: user.approve detail %v names no %s", c.name, d, k)
			}
		}
	}
}

// What was done is on the record though whoever asked for it has gone:
// the row is written after the change it is about.
func TestAnAuditRowOutlivesItsCaller(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	gone, cancel := context.WithCancel(ctx)
	cancel()
	svc.Audit.Record(gone, admin, "invite.create", AuditTarget{Kind: "invite", PID: "iv-1"}, nil)
	if e := onlyAuditEntry(t, ctx, svc, "invite.create"); e.ActorName != "admin" || e.TargetPID != "iv-1" {
		t.Errorf("the row = %+v, want the administrator's", e)
	}
}

func TestAuditRecordsAndFilters(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	takeRequests(t, ctx, svc, admin)
	if _, err := svc.Identity.CreateInvite(ctx, admin, InviteCreate{}); err != nil {
		t.Fatal(err)
	}
	page, err := svc.Audit.Events(ctx, AuditFilter{}, "", 10)
	if err != nil || len(page.Events) < 2 {
		t.Fatalf("audit list: %v (%d)", err, len(page.Events))
	}
	// Newest first, with the actor resolved.
	if page.Events[0].Action != "invite.create" || page.Events[0].ActorName != "admin" {
		t.Fatalf("head event: %+v", page.Events[0])
	}
	// Prefix filtering: `settings.` matches the settings write only.
	filtered, err := svc.Audit.Events(ctx, AuditFilter{Action: "settings."}, "", 10)
	if err != nil || len(filtered.Events) != 1 || filtered.Events[0].Action != "settings.update" {
		t.Fatalf("filtered: %v %+v", err, filtered.Events)
	}
}

func TestSchedulesAndReadOnlyToggles(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)

	rows := svc.Integrations.Schedules(ctx)
	if len(rows) != len(scheduleKinds) {
		t.Fatalf("schedule kinds: %d, want %d", len(rows), len(scheduleKinds))
	}
	enabled := map[string]bool{}
	for _, row := range rows {
		enabled[row.Kind] = row.Enabled
	}
	// Prune and enrich ship on: prune bounds tables that otherwise grow
	// without bound, and enrich is the only route to artwork and lyrics
	// nobody asked the server to skip. The rest cost enough that an
	// administrator opts in, analyze most of all.
	for kind, on := range enabled {
		if want := kind == "prune" || kind == "enrich"; on != want {
			t.Errorf("%s ships enabled=%v, want %v", kind, on, want)
		}
	}
	// The nightly enrichment lands after prune's window and the scan
	// slot, so a scan an administrator enabled feeds the same night.
	byKind := map[string]ScheduleDTO{}
	for _, row := range rows {
		byKind[row.Kind] = row
	}
	if got := byKind["enrich"].Cron; got != "45 3 * * *" {
		t.Errorf("enrich cron = %q, want the slot after prune and scan", got)
	}
	if _, err := svc.Integrations.PutSchedule(ctx, admin, "scan", "not a cron", true); KindOf(err) != KindInvalid {
		t.Fatalf("bad cron: got %v, want invalid", err)
	}
	row, err := svc.Integrations.PutSchedule(ctx, admin, "scan", "0 3 * * *", true)
	if err != nil || !row.Enabled || row.NextRunNS == 0 {
		t.Fatalf("put schedule: %+v %v", row, err)
	}

	// Global read-only refuses the write surfaces via CheckWritable.
	if _, err := svc.Settings.AdminSettingsPut(ctx, admin, everySetting(AdminSettings{ReadOnly: true})); err != nil {
		t.Fatal(err)
	}
	if err := svc.Settings.CheckWritable(ctx, ""); KindOf(err) != KindReadOnly {
		t.Fatalf("read-only check: got %v, want read-only", err)
	}
	if _, err := svc.Settings.AdminSettingsPut(ctx, admin, everySetting(AdminSettings{})); err != nil {
		t.Fatal(err)
	}
	if err := svc.Settings.CheckWritable(ctx, ""); err != nil {
		t.Fatalf("writable again: %v", err)
	}
}

func TestLastfmRuntimeCredentials(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)

	// Unconfigured: the slot is unavailable and the state says none.
	cfg := svc.Integrations.LastfmConfigGet(ctx)
	if cfg.Configured || cfg.Source != "none" {
		t.Fatalf("initial state: %+v", cfg)
	}
	slots, err := svc.Integrations.ListScrobblers(ctx, admin)
	if err != nil || slots[0].Available {
		t.Fatalf("lastfm should be unavailable: %v %+v", err, slots[0])
	}

	// Half-set pairs are refused.
	if _, err := svc.Integrations.LastfmConfigPut(ctx, admin, "key-only", ""); KindOf(err) != KindInvalid {
		t.Fatalf("half-set: got %v, want invalid", err)
	}

	// A stored pair takes effect immediately, without a restart.
	cfg, err = svc.Integrations.LastfmConfigPut(ctx, admin, "the-api-key", "the-shared-secret")
	if err != nil || !cfg.Configured || cfg.Source != "settings" || cfg.APIKey != "the-api-key" || !cfg.SecretSet {
		t.Fatalf("after put: %+v %v", cfg, err)
	}
	slots, _ = svc.Integrations.ListScrobblers(ctx, admin)
	if !slots[0].Available {
		t.Fatal("lastfm should be available after configuring")
	}

	// The secret never lands in settings as plaintext.
	raw, err := svc.db.SettingGet(ctx, "scrobble:lastfm-secret")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "the-shared-secret") {
		t.Fatal("secret stored unsealed")
	}

	// Clearing falls back to nothing here (no environment pair).
	cfg, err = svc.Integrations.LastfmConfigPut(ctx, admin, "", "")
	if err != nil || cfg.Configured {
		t.Fatalf("after clear: %+v %v", cfg, err)
	}
	slots, _ = svc.Integrations.ListScrobblers(ctx, admin)
	if slots[0].Available {
		t.Fatal("lastfm should be unavailable after clearing")
	}
}
