package service

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"

	"github.com/colespringer/waxdeck/server/internal/auth"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

const (
	settingJoinRequests     = "join:requests"
	settingJoinRequestLimit = "join:request-limit"
	settingSSOApproval      = "join:sso-approval"

	// defaultJoinRequestLimit is how many requests may wait on a server
	// that was not told: more than a household has friends, and few enough
	// to clear by hand once a bot found the form.
	defaultJoinRequestLimit = 20

	// maxJoinCount bounds how many may wait and how many an invite lets in:
	// far past any server, and 0 is any number of either.
	maxJoinCount = 1_000_000

	// joinRequestKept is how long a decided request can be read back.
	joinRequestKept = 30 * 24 * time.Hour

	// DefaultInviteDays is how long an invite works unless it is told.
	DefaultInviteDays = 7
	maxInviteDays     = 3650

	maxJoinNoteRunes    = 500
	maxDisplayNameRunes = 128

	// What starts an invite's token and a request's status secret, which
	// tells the two apart in the one link they share.
	inviteTokenPrefix   = "wxi_"
	requestSecretPrefix = "wxr_"
)

// Why the server does not let somebody in, the `reason` of join-refused.
// The last two are also why an invite cannot be brought back, under
// conflict.
const (
	JoinRequestsOff   = "requests-off"
	JoinRequestsFull  = "requests-full"
	JoinInviteUnknown = "invite-unknown"
	JoinInviteExpired = "invite-expired"
	JoinInviteRevoked = "invite-revoked"
	JoinInviteUsed    = "invite-used"
)

var joinRefusals = map[string]string{
	JoinRequestsOff:   "this server takes nobody without an invite",
	JoinRequestsFull:  "as many people wait to join as this server takes; try again later",
	JoinInviteUnknown: "this server made no such invite",
	JoinInviteRevoked: "this invite was revoked",
	JoinInviteExpired: "this invite has expired",
	JoinInviteUsed:    "this invite was used already",
}

func errJoinRefused(reason string) error {
	return &Error{Kind: KindJoinRefused, Msg: joinRefusals[reason], Params: map[string]string{"reason": reason}}
}

func errUsernameTaken() error {
	return &Error{Kind: KindConflict, Msg: "username is taken", Params: map[string]string{"reason": "username-taken"}}
}

// nameAskedFor is the reason of a name refused because somebody waiting to
// join has asked for it.
const nameAskedFor = "username-asked-for"

// NameAskedFor reports whether err refuses a name because somebody waiting
// to join has asked for it.
func NameAskedFor(err error) bool { return RefusalParams(err)["reason"] == nameAskedFor }

func errUsernameAskedFor() error {
	return &Error{Kind: KindConflict, Msg: "somebody waiting to join has asked for that name",
		Params: map[string]string{"reason": nameAskedFor}}
}

// JoinSubmission is what somebody joins with.
type JoinSubmission struct {
	Username    string
	Password    string
	DisplayName string
	// Note is for the administrator who decides a request.
	Note string
	// RequestID is the request waiting under Username, once the password
	// has proved it theirs. Only the caller can ask that of somebody who
	// may be guessing.
	RequestID string
}

// InviteDTO is one invite for the admin surface; Token and URL are set
// only on the answer that made the link.
type InviteDTO struct {
	ID               string
	Token            string
	URL              string
	Note             string
	State            string
	Roles            []string
	AccessMode       string
	LibraryPIDs      []string
	Permissions      *Permissions
	UploadEnabled    bool
	UploadQuotaBytes int64
	MaxUses          int
	UsedCount        int
	Joined           []InviteJoin
	ExpiresAtNS      int64
	CreatedBy        string
	CreatedAtNS      int64
}

// InviteJoin is somebody who joined by an invite. UserID is empty once
// their account is gone.
type InviteJoin struct {
	Username   string
	UserID     string
	JoinedAtNS int64
}

// Invite states, as the API says them.
const (
	InviteLive    = "live"
	InviteUsedUp  = "used-up"
	InviteExpired = "expired"
	InviteRevoked = "revoked"
)

// AccountShape is what a new account may do; nil and empty fields are the
// defaults (the user role, every library, default permissions).
type AccountShape struct {
	Roles            []string
	AccessMode       string
	LibraryPIDs      []string
	Permissions      *Permissions
	UploadEnabled    bool
	UploadQuotaBytes int64
}

// account is the shape as an account to create.
func (s AccountShape) account(username, displayName string) AccountCreate {
	return AccountCreate{
		Username: username, DisplayName: displayName, Roles: s.Roles, AccessMode: s.AccessMode,
		LibraryPIDs: s.LibraryPIDs, Permissions: s.Permissions,
		UploadEnabled: s.UploadEnabled, UploadQuotaBytes: s.UploadQuotaBytes,
	}
}

// InviteCreate is a new invite. ExpiresInDays 0 never expires, MaxUses 0
// is unlimited.
type InviteCreate struct {
	AccountShape
	Note          string
	MaxUses       int
	ExpiresInDays int
}

// InviteUpdate changes how often and how long an invite works; nil fields
// are unchanged.
type InviteUpdate struct {
	MaxUses       *int
	ExpiresInDays *int
}

// InvitePreview is what joining with an invite would make. Libraries is
// nil for every one.
type InvitePreview struct {
	InvitedBy     string
	Roles         []string
	Libraries     []string
	UploadEnabled bool
	ExpiresAtNS   int64
}

// JoinStanding is where a request to join stands, for the person who made
// it.
type JoinStanding struct {
	State         string
	Username      string
	Provider      string
	Reason        string
	RequestedAtNS int64
	DecidedAtNS   int64
	// UserID is the account it became, once approved.
	UserID    string
	requestID string
}

// RequestID names the request, for a one-time code to stand for it.
func (s *JoinStanding) RequestID() string { return s.requestID }

// Refusal is what signing in with the request's credentials answers.
func (s *JoinStanding) Refusal() error {
	if s.State != wdb.JoinDeclined {
		return &Error{Kind: KindAccountPending, Msg: "your request to join is waiting for an administrator"}
	}
	e := &Error{Kind: KindRequestDeclined, Msg: "your request to join was declined"}
	if s.Reason != "" {
		e.Params = map[string]string{"words": s.Reason}
	}
	return e
}

func standingOf(r wdb.JoinRequest) *JoinStanding {
	return &JoinStanding{
		State: r.State, Username: r.Username, Provider: r.Provider, Reason: r.Reason,
		RequestedAtNS: r.CreatedAtNS, DecidedAtNS: r.DecidedAtNS, UserID: r.UserID, requestID: r.ID,
	}
}

// JoinRequest is somebody who asked to join, for the admin surface.
type JoinRequest struct {
	ID            string
	Username      string
	DisplayName   string
	Note          string
	State         string
	Provider      string
	Email         string
	Reason        string
	DecidedBy     string
	RequestedAtNS int64
	DecidedAtNS   int64
}

// JoinRequestPage is one keyset page of requests, and how many wait
// altogether.
type JoinRequestPage struct {
	Requests []JoinRequest
	Next     string
	Waiting  int
}

// JoinRequestsEnabled reports whether somebody without an invite can ask
// to join.
func (l *Identity) JoinRequestsEnabled(ctx context.Context) bool {
	v, err := l.db.SettingGet(ctx, settingJoinRequests)
	return err == nil && v == "true"
}

// JoinRequestLimit is how many requests may wait, 0 for any number.
func (l *Identity) JoinRequestLimit(ctx context.Context) int {
	v, err := l.db.SettingGet(ctx, settingJoinRequestLimit)
	if err != nil {
		return defaultJoinRequestLimit
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return defaultJoinRequestLimit
	}
	return n
}

// SSOApproval reports whether somebody new to single sign-on waits for an
// administrator.
func (l *Identity) SSOApproval(ctx context.Context) bool {
	v, err := l.db.SettingGet(ctx, settingSSOApproval)
	return err == nil && v == "true"
}

// newJoinSecret mints an unguessable link part and its storage hash: the
// prefix and 32 characters, which is how the app tells a pasted link from
// the words run into it.
func newJoinSecret(prefix string) (string, []byte, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, &Error{Kind: KindInternal, Err: err}
	}
	secret := prefix + base64.RawURLEncoding.EncodeToString(raw)
	return secret, joinSecretHash(secret), nil
}

// joinSecretHash is the storage form of a token or secret as somebody
// presents it. Pasted ones routinely arrive with a stray newline or space.
func joinSecretHash(secret string) []byte {
	sum := sha256.Sum256([]byte(strings.TrimSpace(secret)))
	return sum[:]
}

// usableInvite is the invite a token is of, or the refusal that says why
// nobody can join by it. Nobody guesses a token, so saying which costs
// nothing and tells an invitee what to ask for.
func (l *Identity) usableInvite(ctx context.Context, token string) (wdb.Invite, error) {
	iv, err := l.db.InviteByToken(ctx, joinSecretHash(token))
	if errors.Is(err, wdb.ErrNotFound) {
		return wdb.Invite{}, errJoinRefused(JoinInviteUnknown)
	}
	if err != nil {
		return wdb.Invite{}, &Error{Kind: KindInternal, Err: err}
	}
	switch inviteState(iv) {
	case InviteRevoked:
		return wdb.Invite{}, errJoinRefused(JoinInviteRevoked)
	case InviteUsedUp:
		return wdb.Invite{}, errJoinRefused(JoinInviteUsed)
	case InviteExpired:
		return wdb.Invite{}, errJoinRefused(JoinInviteExpired)
	}
	return iv, nil
}

func inviteState(iv wdb.Invite) string {
	switch {
	case iv.Revoked, iv.MakerGone:
		return InviteRevoked
	case iv.UsedUp():
		return InviteUsedUp
	case iv.Expired(time.Now()):
		return InviteExpired
	}
	return InviteLive
}

// PreviewInvite says what joining by an invite would make.
func (l *Identity) PreviewInvite(ctx context.Context, token string) (InvitePreview, error) {
	iv, err := l.usableInvite(ctx, token)
	if err != nil {
		return InvitePreview{}, err
	}
	maker, err := l.db.UserByID(ctx, iv.CreatedByID)
	if err != nil {
		return InvitePreview{}, &Error{Kind: KindInternal, Err: err}
	}
	shape := inviteShape(iv)
	out := InvitePreview{
		InvitedBy: cmp.Or(maker.DisplayName, maker.Username), Roles: iv.Roles,
		UploadEnabled: iv.UploadEnabled, ExpiresAtNS: iv.ExpiresAtNS,
	}
	if shape.AccessMode == "granted" && !hasRole(iv.Roles, "admin") {
		libs, err := l.Roots.Libraries(ctx)
		if err != nil {
			return InvitePreview{}, err
		}
		out.Libraries = []string{}
		for _, lib := range libs {
			if slices.Contains(shape.LibraryPIDs, lib.PID) {
				out.Libraries = append(out.Libraries, lib.Name)
			}
		}
	}
	return out, nil
}

// JoinByInvite makes the account an invite lets somebody have. The invite
// is looked at before the name, so a server that takes nobody without one
// tells a stranger nothing about its accounts. The account and the use of
// the invite are stored together, so a name that turns out taken costs no
// use, and of two people with the last use one gets in. A name somebody
// waits with is refused (NameAskedFor) unless in says their request is
// theirs, which this then settles.
func (l *Identity) JoinByInvite(ctx context.Context, token string, in JoinSubmission) (*Account, error) {
	iv, err := l.usableInvite(ctx, token)
	if err != nil {
		return nil, err
	}
	if in.RequestID != "" && strings.TrimSpace(in.DisplayName) == "" {
		// Left out this time, as AskAgain has it: what they asked with stands.
		r, err := l.db.JoinRequestByID(ctx, in.RequestID)
		if err != nil && !errors.Is(err, wdb.ErrNotFound) {
			return nil, &Error{Kind: KindInternal, Err: err}
		}
		in.DisplayName = r.DisplayName
	}
	create := inviteShape(iv).account(in.Username, in.DisplayName)
	create.Password = in.Password
	acct, err := l.createAccount(ctx, create, wdb.NewUser{InviteID: iv.ID, RequestID: in.RequestID, DecidedBy: iv.CreatedBy})
	if errors.Is(err, wdb.ErrInviteSpent) {
		// Somebody took the last use, or it was revoked, since the look.
		if _, gone := l.usableInvite(ctx, token); gone != nil {
			return nil, gone
		}
	}
	if err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx)
	l.Audit.Record(ctx, &UserCtx{ID: acct.User.ID}, "user.join", AuditTarget{Kind: "user", PID: acct.User.ID, Name: acct.User.Username},
		map[string]any{"invite": iv.ID, "inviteNote": iv.Note, "invitedBy": iv.CreatedBy})
	l.tellInviter(ctx, iv, acct.User)
	return acct, nil
}

// JoinedByInvite reports whether the account under username was made by the
// invite a token is of: whoever joins again with their password is the same
// person, whose answer was lost on the way.
func (l *Identity) JoinedByInvite(ctx context.Context, token, username string) bool {
	did, err := l.db.JoinedByInvite(ctx, joinSecretHash(token), username)
	if err != nil {
		l.log.Warn("reading who joined by an invite", "err", err)
	}
	return did
}

// ToStranger words a name refusal for somebody without an account or an
// invite, who is told that a name is not free and not why.
func ToStranger(err error) error {
	if NameAskedFor(err) {
		return errUsernameTaken()
	}
	return err
}

// tellInviter files the news of a used invite with whoever made it.
func (l *Identity) tellInviter(ctx context.Context, iv wdb.Invite, joined *User) {
	body := joined.Username + " joined with your invite."
	if iv.Note != "" {
		body = fmt.Sprintf("%s joined with your invite %q.", joined.Username, iv.Note)
	}
	l.Integrations.EmitNotificationFor(ctx, "invite-used", "Somebody joined", body, joined.ID, []string{iv.CreatedByID})
}

// AskToJoin files a request for an administrator to decide and answers the
// secret its status is read by. There is no account until it is approved.
// A name somebody waits with is refused as asked for (NameAskedFor): it can
// be the same person, who then asks again.
func (l *Identity) AskToJoin(ctx context.Context, in JoinSubmission) (string, error) {
	if !l.JoinRequestsEnabled(ctx) {
		return "", errJoinRefused(JoinRequestsOff)
	}
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > maxJoinNoteRunes {
		return "", errInvalid(fmt.Sprintf("note must be at most %d characters", maxJoinNoteRunes))
	}
	if err := l.checkNewName(ctx, in.Username, in.DisplayName, ""); err != nil {
		return "", err
	}
	limit := l.JoinRequestLimit(ctx)
	if waiting, err := l.db.CountWaitingJoinRequests(ctx); err != nil {
		return "", &Error{Kind: KindInternal, Err: err}
	} else if limit > 0 && waiting >= limit {
		// Asked before the password is hashed, which is the costly part.
		return "", errJoinRefused(JoinRequestsFull)
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		return "", &Error{Kind: KindInternal, Err: err}
	}
	secret, secretHash, err := newJoinSecret(requestSecretPrefix)
	if err != nil {
		return "", err
	}
	if _, err := l.fileRequest(ctx, wdb.JoinRequest{
		Username: in.Username, DisplayName: strings.TrimSpace(in.DisplayName), PasswordHash: hash, Note: note,
	}, secretHash, limit); err != nil {
		return "", err
	}
	return secret, nil
}

// AskAgain is AskToJoin for somebody whose request waits already: it adds
// what they said this time and answers one more secret.
func (l *Identity) AskAgain(ctx context.Context, in JoinSubmission) (string, error) {
	displayName, note := strings.TrimSpace(in.DisplayName), strings.TrimSpace(in.Note)
	if displayName != "" || note != "" {
		if err := l.db.AddToJoinRequest(ctx, in.RequestID, displayName, note); err != nil {
			return "", &Error{Kind: KindInternal, Err: err}
		}
		l.peopleMoved(ctx)
	}
	return l.FollowJoinRequest(ctx, in.RequestID)
}

// fileRequest stores a request, with the secret it is first followed by if
// it has one yet, and tells the administrators.
func (l *Identity) fileRequest(ctx context.Context, r wdb.JoinRequest, secretHash []byte, limit int) (wdb.JoinRequest, error) {
	r.ID = PrefixJoinRequest + "-" + ulid.Make().String()
	r.State = wdb.JoinWaiting
	r.CreatedAtNS = time.Now().UnixNano()
	switch err := l.db.InsertJoinRequest(ctx, r, secretHash, limit); {
	case errors.Is(err, wdb.ErrConflict):
		// Gone since the look at it. Another look says to whom, which can
		// be the same person pressing twice.
		if err := l.checkNewName(ctx, r.Username, r.DisplayName, ""); err != nil {
			return r, err
		}
		return r, errUsernameTaken()
	case errors.Is(err, wdb.ErrJoinRequestsFull):
		return r, errJoinRefused(JoinRequestsFull)
	case err != nil:
		return r, &Error{Kind: KindInternal, Err: err}
	}
	// It is filed: a caller gone now must not leave nobody told.
	ctx = context.WithoutCancel(ctx)
	detail := map[string]any{}
	if r.Provider != "" {
		detail["provider"] = r.Provider
	}
	l.Audit.recordBy(ctx, "", r.Username, "join.request", requestTarget(r), detail)
	l.Integrations.EmitServerNotification(ctx, "join-requested", "New request to join",
		r.Username+" asked to join and is waiting for approval.", notifyOutbound())
	l.syncJoinInbox(ctx, true, "")
	l.peopleMoved(ctx)
	return r, nil
}

func requestTarget(r wdb.JoinRequest) AuditTarget {
	return AuditTarget{Kind: "join-request", PID: r.ID, Name: r.Username}
}

// JoinStatus is where the request a secret was given for stands.
func (l *Identity) JoinStatus(ctx context.Context, secret string) (*JoinStanding, error) {
	r, err := l.db.JoinRequestBySecret(ctx, joinSecretHash(secret))
	if errors.Is(err, wdb.ErrNotFound) {
		return nil, errNotFound("no request to join has that secret, or no longer")
	}
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	return standingOf(r), nil
}

// FollowJoinRequest makes one more secret a request's status is read by,
// for another page that follows it. The ones before it still work.
func (l *Identity) FollowJoinRequest(ctx context.Context, id string) (string, error) {
	secret, secretHash, err := newJoinSecret(requestSecretPrefix)
	if err != nil {
		return "", err
	}
	if err := l.db.AddJoinRequestSecret(ctx, id, secretHash); err != nil {
		return "", &Error{Kind: KindInternal, Err: err}
	}
	return secret, nil
}

// JoinStandingByID is where the request a one-time code stood for stands.
func (l *Identity) JoinStandingByID(ctx context.Context, id string) (*JoinStanding, error) {
	r, err := l.joinRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	return standingOf(r), nil
}

// JoinRequests pages the requests in a state: waiting ones oldest first,
// declined ones the last decided first.
func (l *Identity) JoinRequests(ctx context.Context, state, cursor string, limit int) (JoinRequestPage, error) {
	var ns int64
	var id string
	if cursor != "" {
		at, from, ok := strings.Cut(cursor, "|")
		parsed, err := strconv.ParseInt(at, 10, 64)
		if !ok || err != nil || from == "" {
			return JoinRequestPage{}, errInvalid("bad cursor")
		}
		ns, id = parsed, from
	}
	var rows []wdb.JoinRequest
	var err error
	at := func(r wdb.JoinRequest) int64 { return r.CreatedAtNS }
	switch state {
	case "", wdb.JoinWaiting:
		rows, err = l.db.WaitingJoinRequests(ctx, ns, id, limit+1)
	case wdb.JoinDeclined:
		at = func(r wdb.JoinRequest) int64 { return r.DecidedAtNS }
		rows, err = l.db.DeclinedJoinRequests(ctx, ns, id, limit+1)
	default:
		return JoinRequestPage{}, errInvalid("state must be waiting or declined")
	}
	if err != nil {
		return JoinRequestPage{}, &Error{Kind: KindInternal, Err: err}
	}
	waiting, err := l.db.CountWaitingJoinRequests(ctx)
	if err != nil {
		return JoinRequestPage{}, &Error{Kind: KindInternal, Err: err}
	}
	page := JoinRequestPage{Waiting: waiting}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		page.Next = strconv.FormatInt(at(last), 10) + "|" + last.ID
	}
	for _, r := range rows {
		page.Requests = append(page.Requests, JoinRequest{
			ID: r.ID, Username: r.Username, DisplayName: r.DisplayName, Note: r.Note, State: r.State,
			Provider: r.Provider, Email: r.Email, Reason: r.Reason, DecidedBy: r.DecidedBy,
			RequestedAtNS: r.CreatedAtNS, DecidedAtNS: r.DecidedAtNS,
		})
	}
	return page, nil
}

// joinRequest reads a request an administrator names.
func (l *Identity) joinRequest(ctx context.Context, id string) (wdb.JoinRequest, error) {
	r, err := l.db.JoinRequestByID(ctx, id)
	if errors.Is(err, wdb.ErrNotFound) {
		return wdb.JoinRequest{}, errNotFound("no request to join with id " + id)
	}
	if err != nil {
		return wdb.JoinRequest{}, &Error{Kind: KindInternal, Err: err}
	}
	return r, nil
}

// ApproveJoinRequest makes the account a request asked for. A declined one
// can still be approved while it is kept.
func (l *Identity) ApproveJoinRequest(ctx context.Context, actor *UserCtx, id string, shape AccountShape) (*Account, error) {
	r, err := l.joinRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.State == wdb.JoinApproved {
		return nil, errRequestDecided()
	}
	acct, err := l.admit(ctx, r, shape, l.Audit.usernameOf(ctx, actorName(actor)))
	if errors.Is(err, wdb.ErrRequestDecided) || errors.Is(err, wdb.ErrIdentityLinked) {
		return nil, errRequestDecided()
	}
	if err != nil {
		return nil, err
	}
	l.Audit.Record(ctx, actor, "user.approve", AuditTarget{Kind: "user", PID: acct.User.ID, Name: acct.User.Username}, AccountGrants(acct))
	return acct, nil
}

// admit makes the account a request asked for, which settles the request.
// Whoever came by single sign-on gets another name where theirs has gone:
// they never type it, and cannot ask for one.
func (l *Identity) admit(ctx context.Context, r wdb.JoinRequest, shape AccountShape, by string) (acct *Account, err error) {
	create := shape.account(r.Username, r.DisplayName)
	with := wdb.NewUser{RequestID: r.ID, DecidedBy: by}
	if r.Provider == "" {
		create.passwordHash = r.PasswordHash
		return l.createAccount(ctx, create, with)
	}
	with.Identity = &wdb.Identity{Provider: r.Provider, Subject: r.Subject, Email: r.Email}
	err = underFreeName(r.Username, func(name string) error {
		create.Username = name
		acct, err = l.createAccount(ctx, create, with)
		return err
	})
	return acct, err
}

func errRequestDecided() error {
	return &Error{Kind: KindConflict, Msg: "somebody decided this request already", Params: map[string]string{"reason": "request-decided"}}
}

// DeclineJoinRequest turns a waiting request down, with what to tell the
// person, and frees its name.
func (l *Identity) DeclineJoinRequest(ctx context.Context, actor *UserCtx, id, reason string) error {
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > maxJoinNoteRunes {
		return errInvalid(fmt.Sprintf("reason must be at most %d characters", maxJoinNoteRunes))
	}
	r, err := l.joinRequest(ctx, id)
	if err != nil {
		return err
	}
	if err := l.db.DeclineJoinRequest(ctx, id, l.Audit.usernameOf(ctx, actorName(actor)), reason); err != nil {
		if errors.Is(err, wdb.ErrRequestDecided) {
			return errRequestDecided()
		}
		return &Error{Kind: KindInternal, Err: err}
	}
	ctx = context.WithoutCancel(ctx)
	detail := map[string]any{}
	if reason != "" {
		detail["reason"] = reason
	}
	l.Audit.Record(ctx, actor, "join.decline", requestTarget(r), detail)
	l.syncJoinInbox(ctx, false, "")
	l.peopleMoved(ctx)
	return nil
}

// SweepJoinRequests drops the requests decided longer ago than they are
// kept.
func (l *Identity) SweepJoinRequests(ctx context.Context) {
	n, err := l.db.PruneJoinRequests(ctx, time.Now().Add(-joinRequestKept).UnixNano())
	if err != nil {
		l.log.Warn("pruning join requests", "err", err)
	} else if n > 0 {
		l.log.Info("pruned join requests", "rows", n)
		l.peopleMoved(ctx)
	}
}

// joinInboxKey keys the one join-requested row each administrator's inbox
// holds.
const joinInboxKey = "join-requested"

// joinInboxNames is how many of the people who wait the row's line names.
const joinInboxNames = 3

// syncJoinInbox sets every administrator's join-requested row to how many
// wait, recomputed from the requests, and resolves it when none do, and for
// whoever is no administrator any more. An administrator who deleted the
// row gets another only when joined, a request having come in; changed, an
// account that may just have become one, gets its first. Serialized, so the
// last sync to run reads the last change.
func (l *Identity) syncJoinInbox(ctx context.Context, joined bool, changed string) {
	// The change is committed; a caller gone now must not leave the count
	// behind it.
	ctx = context.WithoutCancel(ctx)
	l.joinInboxMu.Lock()
	defer l.joinInboxMu.Unlock()
	waiting, err := l.db.CountWaitingJoinRequests(ctx)
	if err != nil {
		l.log.Warn("counting join requests for the inbox", "err", err)
		return
	}
	first, err := l.db.WaitingJoinRequests(ctx, 0, "", joinInboxNames)
	if err != nil {
		l.log.Warn("listing join requests for the inbox", "err", err)
		return
	}
	admins, err := l.db.EnabledAdminIDs(ctx)
	if err != nil {
		l.log.Warn("listing admins for the join inbox", "err", err)
		return
	}
	holders, err := l.db.UnresolvedKeyHolders(ctx, joinInboxKey)
	if err != nil {
		l.log.Warn("listing the join inbox rows", "err", err)
		return
	}
	title, body := joinInboxWords(waiting, first)
	for _, uid := range admins {
		l.Integrations.recountNotification(ctx, uid, "join-requested", joinInboxKey, title, body, waiting, !joined && uid != changed)
	}
	for _, uid := range holders {
		// No administrator any more: none of theirs to answer.
		if !slices.Contains(admins, uid) {
			l.Integrations.resolveNotifications(ctx, wdb.NotificationResolve{UserIDs: []string{uid}, Key: joinInboxKey})
		}
	}
}

// joinInboxWords is the row's heading and its line, which names the first
// of who waits.
func joinInboxWords(waiting int, first []wdb.JoinRequest) (title, body string) {
	names := make([]string, len(first))
	for i, r := range first {
		names[i] = r.Username
	}
	title = fmt.Sprintf("%d waiting to join", waiting)
	switch more := waiting - len(names); {
	case len(names) == 0:
		return title, ""
	case waiting == 1:
		return title, names[0] + " asked to join."
	case more > 0:
		return title, fmt.Sprintf("%s and %d more asked to join.", strings.Join(names, ", "), more)
	default:
		return title, strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + " asked to join."
	}
}

// peopleMoved marks every administrator's stream: the accounts, invites or
// requests of the People screen changed.
func (l *Identity) peopleMoved(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	admins, err := l.db.EnabledAdminIDs(ctx)
	if err != nil {
		l.log.Warn("listing admins for the people marker", "err", err)
		return
	}
	for _, uid := range admins {
		l.emitUserEvent(ctx, uid, eventPeople, "")
	}
}

// inviteExpiry is when a link made now for days stops working; 0 is never.
func inviteExpiry(days int) int64 {
	if days == 0 {
		return 0
	}
	return time.Now().Add(time.Duration(days) * 24 * time.Hour).UnixNano()
}

func checkInviteLife(maxUses, days int) error {
	if maxUses < 0 || maxUses > maxJoinCount {
		return errInvalid(fmt.Sprintf("maxUses must be between 0 and %d", maxJoinCount))
	}
	if days < 0 || days > maxInviteDays {
		return errInvalid(fmt.Sprintf("expiresInDays must be between 0 and %d", maxInviteDays))
	}
	return nil
}

// CreateInvite makes an invite. Its token appears only in the answer; the
// row stores its hash.
func (l *Identity) CreateInvite(ctx context.Context, actor *UserCtx, in InviteCreate) (InviteDTO, error) {
	roles, err := normalizeRoles(in.Roles)
	if err != nil {
		return InviteDTO{}, err
	}
	mode, grants, err := normalizeAccess(in.AccessMode, in.LibraryPIDs)
	if err != nil {
		return InviteDTO{}, err
	}
	if err := checkInviteLife(in.MaxUses, in.ExpiresInDays); err != nil {
		return InviteDTO{}, err
	}
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > maxDisplayNameRunes {
		return InviteDTO{}, errInvalid(fmt.Sprintf("note must be at most %d characters", maxDisplayNameRunes))
	}
	if in.UploadQuotaBytes < 0 {
		return InviteDTO{}, errInvalid("uploadQuotaBytes must not be negative")
	}
	perms := ""
	if in.Permissions != nil {
		if err := validatePermissions(*in.Permissions); err != nil {
			return InviteDTO{}, err
		}
		perms = marshalJSON(in.Permissions)
	}
	if grants == nil {
		grants = []string{}
	}
	token, tokenHash, err := newJoinSecret(inviteTokenPrefix)
	if err != nil {
		return InviteDTO{}, err
	}
	iv := wdb.Invite{
		ID:               PrefixInvite + "-" + ulid.Make().String(),
		TokenHash:        tokenHash,
		Note:             note,
		Roles:            roles,
		LibraryAccess:    mode,
		LibraryGrants:    marshalJSON(grants),
		Perms:            perms,
		UploadEnabled:    in.UploadEnabled,
		UploadQuotaBytes: in.UploadQuotaBytes,
		MaxUses:          in.MaxUses,
		LifetimeDays:     in.ExpiresInDays,
		ExpiresAtNS:      inviteExpiry(in.ExpiresInDays),
		CreatedByID:      actorName(actor),
		CreatedBy:        l.Audit.usernameOf(ctx, actorName(actor)),
		CreatedAtNS:      time.Now().UnixNano(),
	}
	if err := l.db.InsertInvite(ctx, iv); err != nil {
		return InviteDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	l.Audit.Record(ctx, actor, "invite.create", inviteTarget(iv),
		map[string]any{"roles": roles, "maxUses": in.MaxUses, "expiresInDays": in.ExpiresInDays})
	l.peopleMoved(ctx)
	return l.withLink(inviteDTO(iv), token), nil
}

func inviteTarget(iv wdb.Invite) AuditTarget {
	return AuditTarget{Kind: "invite", PID: iv.ID, Name: iv.Note}
}

// withLink adds the link just made for an invite: under the address the
// server is reached at from outside, where it knows one.
func (l *Identity) withLink(iv InviteDTO, token string) InviteDTO {
	iv.Token = token
	iv.URL = l.Integrations.publicBase + "/join#" + token
	return iv
}

// Invites lists every invite, newest first, without links.
func (l *Identity) Invites(ctx context.Context) ([]InviteDTO, error) {
	rows, err := l.db.ListInvites(ctx)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	out := make([]InviteDTO, 0, len(rows))
	for _, iv := range rows {
		out = append(out, inviteDTO(iv))
	}
	return out, nil
}

// invite reads an invite an administrator names.
func (l *Identity) invite(ctx context.Context, id string) (wdb.Invite, error) {
	iv, err := l.db.InviteByID(ctx, id)
	if err != nil {
		return wdb.Invite{}, inviteError(id, err)
	}
	return iv, nil
}

// inviteError is a store's refusal to change an invite, as the caller
// reads it.
func inviteError(id string, err error) error {
	if errors.Is(err, wdb.ErrNotFound) {
		return errNotFound("no invite with id " + id)
	}
	return &Error{Kind: KindInternal, Err: err}
}

// errInviteOver refuses to bring an invite back that is past it: revoked, by
// itself or with its maker's rights, or used up.
func (l *Identity) errInviteOver(ctx context.Context, id string) error {
	reason, msg := JoinInviteRevoked, "this invite was revoked; make another"
	if iv, err := l.db.InviteByID(ctx, id); err == nil && inviteState(iv) == InviteUsedUp {
		reason, msg = JoinInviteUsed, "this invite is used up; let more people use it, or make another"
	}
	return &Error{Kind: KindConflict, Msg: msg, Params: map[string]string{"reason": reason}}
}

// UpdateInvite changes how often an invite may be used and how long, from
// now, its link works. The link stays the same, so one that expired or was
// used up works again.
func (l *Identity) UpdateInvite(ctx context.Context, actor *UserCtx, id string, upd InviteUpdate) (InviteDTO, error) {
	iv, err := l.invite(ctx, id)
	if err != nil {
		return InviteDTO{}, err
	}
	detail := map[string]any{}
	if upd.MaxUses != nil {
		iv.MaxUses, detail["maxUses"] = *upd.MaxUses, *upd.MaxUses
	}
	if upd.ExpiresInDays != nil {
		iv.LifetimeDays, detail["expiresInDays"] = *upd.ExpiresInDays, *upd.ExpiresInDays
		iv.ExpiresAtNS = inviteExpiry(*upd.ExpiresInDays)
	}
	if err := checkInviteLife(iv.MaxUses, iv.LifetimeDays); err != nil {
		return InviteDTO{}, err
	}
	if iv.MaxUses > 0 && iv.MaxUses < iv.UsedCount {
		return InviteDTO{}, errInvalid(fmt.Sprintf("the invite made %d accounts already", iv.UsedCount))
	}
	if err := l.db.SetInviteLife(ctx, id, iv.MaxUses, iv.LifetimeDays, iv.ExpiresAtNS); err != nil {
		if errors.Is(err, wdb.ErrConflict) {
			return InviteDTO{}, l.errInviteOver(ctx, id)
		}
		return InviteDTO{}, inviteError(id, err)
	}
	l.Audit.Record(ctx, actor, "invite.update", inviteTarget(iv), detail)
	l.peopleMoved(ctx)
	return inviteDTO(iv), nil
}

// ReissueInvite gives an invite another link, which works for as long as
// the invite was made to. The old one stops.
func (l *Identity) ReissueInvite(ctx context.Context, actor *UserCtx, id string) (InviteDTO, error) {
	iv, err := l.invite(ctx, id)
	if err != nil {
		return InviteDTO{}, err
	}
	token, tokenHash, err := newJoinSecret(inviteTokenPrefix)
	if err != nil {
		return InviteDTO{}, err
	}
	iv.ExpiresAtNS = inviteExpiry(iv.LifetimeDays)
	if err := l.db.ReissueInvite(ctx, id, tokenHash, iv.ExpiresAtNS); err != nil {
		if errors.Is(err, wdb.ErrConflict) {
			return InviteDTO{}, l.errInviteOver(ctx, id)
		}
		return InviteDTO{}, inviteError(id, err)
	}
	l.Audit.Record(ctx, actor, "invite.reissue", inviteTarget(iv), nil)
	l.peopleMoved(ctx)
	return l.withLink(inviteDTO(iv), token), nil
}

// RevokeInvite stops an invite's link for good; the accounts it made are
// unaffected.
func (l *Identity) RevokeInvite(ctx context.Context, actor *UserCtx, id string) error {
	return l.endInvite(ctx, actor, id, "invite.revoke", l.db.RevokeInvite)
}

// DeleteInvite takes an invite and the record of who joined by it away.
func (l *Identity) DeleteInvite(ctx context.Context, actor *UserCtx, id string) error {
	return l.endInvite(ctx, actor, id, "invite.delete", l.db.DeleteInvite)
}

func (l *Identity) endInvite(ctx context.Context, actor *UserCtx, id, action string, end func(context.Context, string) error) error {
	// Read first, so the entry can name the invite by its note.
	iv, err := l.invite(ctx, id)
	if err != nil {
		return err
	}
	if err := end(ctx, id); err != nil {
		return inviteError(id, err)
	}
	l.Audit.Record(ctx, actor, action, inviteTarget(iv), nil)
	l.peopleMoved(ctx)
	return nil
}

// inviteShape is what the accounts an invite makes may do.
func inviteShape(iv wdb.Invite) AccountShape {
	shape := AccountShape{
		Roles: iv.Roles, AccessMode: iv.LibraryAccess,
		UploadEnabled: iv.UploadEnabled, UploadQuotaBytes: iv.UploadQuotaBytes,
	}
	if iv.LibraryAccess == "granted" {
		var grants []string
		if err := json.Unmarshal([]byte(iv.LibraryGrants), &grants); err == nil {
			for _, g := range grants {
				shape.LibraryPIDs = append(shape.LibraryPIDs, PrefixLibrary+"-"+g)
			}
		}
	}
	if iv.Perms != "" {
		var p Permissions
		if err := json.Unmarshal([]byte(iv.Perms), &p); err == nil {
			shape.Permissions = &p
		}
	}
	return shape
}

func inviteDTO(iv wdb.Invite) InviteDTO {
	shape := inviteShape(iv)
	out := InviteDTO{
		ID:               iv.ID,
		Note:             iv.Note,
		State:            inviteState(iv),
		Roles:            iv.Roles,
		AccessMode:       iv.LibraryAccess,
		LibraryPIDs:      shape.LibraryPIDs,
		Permissions:      shape.Permissions,
		UploadEnabled:    iv.UploadEnabled,
		UploadQuotaBytes: iv.UploadQuotaBytes,
		MaxUses:          iv.MaxUses,
		UsedCount:        iv.UsedCount,
		ExpiresAtNS:      iv.ExpiresAtNS,
		CreatedBy:        iv.CreatedBy,
		CreatedAtNS:      iv.CreatedAtNS,
	}
	for _, j := range iv.Joined {
		out.Joined = append(out.Joined, InviteJoin(j))
	}
	return out
}
