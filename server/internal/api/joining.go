package api

import (
	"context"
	"net/http"
	"time"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// maxJoinSecretBytes is the contract's length for a token or secret. A
// longer one is none of this server's.
const maxJoinSecretBytes = 256

func (s *Server) Join(ctx context.Context, req JoinRequestObject) (JoinResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody()
	}
	if req.Body.Username == "" || req.Body.Password == "" {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "username and password are required")
	}
	if msg := passwordPolicy(req.Body.Password); msg != "" {
		return nil, refuse(http.StatusBadRequest, "invalid-request", msg)
	}
	in := service.JoinSubmission{
		Username: req.Body.Username, Password: req.Body.Password,
		DisplayName: deref(req.Body.DisplayName), Note: deref(req.Body.Note),
	}
	if token := deref(req.Body.InviteToken); token != "" {
		if len(token) > maxJoinSecretBytes {
			return nil, refuse(http.StatusBadRequest, "invalid-request", "inviteToken is too long")
		}
		user, err := s.joinByInvite(ctx, token, in)
		if err != nil {
			return nil, err
		}
		signedIn, setCookie, err := s.signIn(ctx, user, deref(req.Body.DeviceName))
		if err != nil {
			return nil, err
		}
		return Join201JSONResponse{
			Body:    JoinResult{State: JoinResultStateJoined, Session: &signedIn},
			Headers: Join201ResponseHeaders{SetCookie: &setCookie},
		}, nil
	}
	key := "join-ip:" + remoteIPFromContext(ctx)
	if !s.limiter.Take(key) {
		return nil, refuse(http.StatusTooManyRequests, "rate-limited", "too many attempts; retry later")
	}
	secret, err := s.askToJoin(ctx, in)
	if !askCosts(ctx, err) {
		s.limiter.GiveBack(key)
	}
	if err != nil {
		return nil, err
	}
	return Join201JSONResponse{Body: JoinResult{State: JoinResultStateWaiting, StatusSecret: &secret}}, nil
}

// askCosts reports whether a request to join that ended in err counts
// against its address, as every outcome the caller controls does: a closed
// door, a name that is not free, hanging up while the server works, and a
// request made, which is what a script would fill the queue with. A
// malformed one and a fault of the server's cost nothing.
func askCosts(ctx context.Context, err error) bool {
	switch service.KindOf(err) {
	case service.KindInvalid:
		return false
	case service.KindInternal:
		return ctx.Err() != nil
	}
	return true
}

// joinByInvite is the account an invite makes, or the one it made: the
// answer can be lost on the way, and whoever presses again must not hear
// that their own invite was used.
func (s *Server) joinByInvite(ctx context.Context, token string, in service.JoinSubmission) (*service.User, error) {
	acct, err := s.svc.Identity.JoinByInvite(ctx, token, in)
	if service.NameAskedFor(err) {
		// Somebody who asked first and was then sent a link.
		var denied error
		if in.RequestID, denied = s.ownRequest(ctx, in); denied != nil {
			return nil, denied
		}
		if in.RequestID != "" {
			acct, err = s.svc.Identity.JoinByInvite(ctx, token, in)
		}
	}
	if err == nil {
		return acct.User, nil
	}
	if s.svc.Identity.JoinedByInvite(ctx, token, in.Username) {
		if user, _, _ := s.byPassword(ctx, in.Username, in.Password); user != nil {
			return user, nil
		}
	}
	return nil, err
}

// askToJoin files a request to join and answers the secret it is followed
// by: another one for the same request where somebody asks again.
func (s *Server) askToJoin(ctx context.Context, in service.JoinSubmission) (string, error) {
	secret, err := s.svc.Identity.AskToJoin(ctx, in)
	if !service.NameAskedFor(err) {
		return secret, err
	}
	var denied error
	if in.RequestID, denied = s.ownRequest(ctx, in); denied != nil {
		return "", denied
	}
	if in.RequestID == "" {
		return "", service.ToStranger(err)
	}
	return s.svc.Identity.AskAgain(ctx, in)
}

// ownRequest is the request waiting under the name somebody joins with,
// empty unless their password is the one it was made with.
func (s *Server) ownRequest(ctx context.Context, in service.JoinSubmission) (string, error) {
	_, asked, err := s.byPassword(ctx, in.Username, in.Password)
	if err != nil || asked == nil || asked.State != wdb.JoinWaiting {
		return "", err
	}
	return asked.RequestID(), nil
}

func (s *Server) PreviewInvite(ctx context.Context, req PreviewInviteRequestObject) (PreviewInviteResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody()
	}
	if n := len(req.Body.Token); n == 0 || n > maxJoinSecretBytes {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "token must be 1 to 256 characters")
	}
	p, err := s.svc.Identity.PreviewInvite(ctx, req.Body.Token)
	if err != nil {
		return nil, err
	}
	out := InvitePreview{InvitedBy: p.InvitedBy, Roles: rolesJSON(p.Roles), UploadEnabled: p.UploadEnabled}
	if p.Libraries != nil {
		out.Libraries = &p.Libraries
	}
	out.ExpiresAt = wireTime(p.ExpiresAtNS)
	return PreviewInvite200JSONResponse(out), nil
}

func (s *Server) GetJoinStatus(ctx context.Context, req GetJoinStatusRequestObject) (GetJoinStatusResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody()
	}
	if n := len(req.Body.Secret); n == 0 || n > maxJoinSecretBytes {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "secret must be 1 to 256 characters")
	}
	st, err := s.svc.Identity.JoinStatus(ctx, req.Body.Secret)
	if err != nil {
		return nil, err
	}
	out := JoinStatus{
		State: JoinRequestState(st.State), Username: st.Username,
		RequestedAt: time.Unix(0, st.RequestedAtNS).UTC(), DecidedAt: wireTime(st.DecidedAtNS),
	}
	if st.Provider != "" {
		out.Provider = &st.Provider
	}
	if st.Reason != "" {
		out.Reason = &st.Reason
	}
	return GetJoinStatus200JSONResponse(out), nil
}

// wireTime is a stored time as an optional one, nil for none.
func wireTime(ns int64) *time.Time {
	if ns == 0 {
		return nil
	}
	return new(time.Unix(0, ns).UTC())
}

func (s *Server) ListJoinRequests(ctx context.Context, req ListJoinRequestsRequestObject) (ListJoinRequestsResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	limit, err := pageLimit(req.Params.Limit, 100, 500)
	if err != nil {
		return nil, err
	}
	state := wdb.JoinWaiting
	if req.Params.State != nil {
		state = string(*req.Params.State)
	}
	page, err := s.svc.Identity.JoinRequests(ctx, state, deref(req.Params.Cursor), limit)
	if err != nil {
		return nil, err
	}
	out := JoinRequestPage{Requests: make([]JoinRequest, 0, len(page.Requests)), Waiting: page.Waiting}
	for _, r := range page.Requests {
		out.Requests = append(out.Requests, joinRequestJSON(r))
	}
	if page.Next != "" {
		out.NextCursor = &page.Next
	}
	return ListJoinRequests200JSONResponse(out), nil
}

func joinRequestJSON(r service.JoinRequest) JoinRequest {
	out := JoinRequest{
		Id: r.ID, Username: r.Username, State: JoinRequestState(r.State),
		RequestedAt: time.Unix(0, r.RequestedAtNS).UTC(), DecidedAt: wireTime(r.DecidedAtNS),
	}
	for _, f := range []struct {
		to   **string
		from string
	}{
		{&out.DisplayName, r.DisplayName}, {&out.Note, r.Note}, {&out.Provider, r.Provider},
		{&out.Email, r.Email}, {&out.DecidedBy, r.DecidedBy}, {&out.Reason, r.Reason},
	} {
		if f.from != "" {
			*f.to = new(f.from)
		}
	}
	return out
}

func (s *Server) ApproveJoinRequest(ctx context.Context, req ApproveJoinRequestRequestObject) (ApproveJoinRequestResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	shape := service.AccountShape{}
	if b := req.Body; b != nil {
		shape = shapeFromGen(b.Roles, b.LibraryAccess, b.Permissions, b.UploadEnabled, b.UploadQuotaBytes)
	}
	acct, err := s.svc.Identity.ApproveJoinRequest(ctx, userCtx(ctx), req.RequestId, shape)
	if err != nil {
		return nil, err
	}
	return ApproveJoinRequest200JSONResponse(userAccountJSON(*acct)), nil
}

func (s *Server) DeclineJoinRequest(ctx context.Context, req DeclineJoinRequestRequestObject) (DeclineJoinRequestResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	reason := ""
	if req.Body != nil {
		reason = deref(req.Body.Reason)
	}
	if err := s.svc.Identity.DeclineJoinRequest(ctx, userCtx(ctx), req.RequestId, reason); err != nil {
		return nil, err
	}
	return DeclineJoinRequest204Response{}, nil
}

func (s *Server) ListInvites(ctx context.Context, _ ListInvitesRequestObject) (ListInvitesResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	invites, err := s.svc.Identity.Invites(ctx)
	if err != nil {
		return nil, err
	}
	out := InviteList{Invites: make([]Invite, 0, len(invites))}
	for _, iv := range invites {
		out.Invites = append(out.Invites, inviteJSON(iv))
	}
	return ListInvites200JSONResponse(out), nil
}

func (s *Server) CreateInvite(ctx context.Context, req CreateInviteRequestObject) (CreateInviteResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	in := service.InviteCreate{MaxUses: 1, ExpiresInDays: service.DefaultInviteDays}
	if b := req.Body; b != nil {
		in.AccountShape = shapeFromGen(b.Roles, b.LibraryAccess, b.Permissions, b.UploadEnabled, b.UploadQuotaBytes)
		in.Note = deref(b.Note)
		if b.MaxUses != nil {
			in.MaxUses = *b.MaxUses
		}
		if b.ExpiresInDays != nil {
			in.ExpiresInDays = *b.ExpiresInDays
		}
	}
	iv, err := s.svc.Identity.CreateInvite(ctx, userCtx(ctx), in)
	if err != nil {
		return nil, err
	}
	return CreateInvite201JSONResponse(inviteCreatedJSON(iv)), nil
}

func (s *Server) UpdateInvite(ctx context.Context, req UpdateInviteRequestObject) (UpdateInviteResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	iv, err := s.svc.Identity.UpdateInvite(ctx, userCtx(ctx), req.InviteId, service.InviteUpdate{
		MaxUses: req.Body.MaxUses, ExpiresInDays: req.Body.ExpiresInDays,
	})
	if err != nil {
		return nil, err
	}
	return UpdateInvite200JSONResponse(inviteJSON(iv)), nil
}

func (s *Server) ReissueInvite(ctx context.Context, req ReissueInviteRequestObject) (ReissueInviteResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	iv, err := s.svc.Identity.ReissueInvite(ctx, userCtx(ctx), req.InviteId)
	if err != nil {
		return nil, err
	}
	return ReissueInvite200JSONResponse(inviteCreatedJSON(iv)), nil
}

func (s *Server) RevokeInvite(ctx context.Context, req RevokeInviteRequestObject) (RevokeInviteResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if err := s.svc.Identity.RevokeInvite(ctx, userCtx(ctx), req.InviteId); err != nil {
		return nil, err
	}
	return RevokeInvite204Response{}, nil
}

func (s *Server) DeleteInvite(ctx context.Context, req DeleteInviteRequestObject) (DeleteInviteResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if err := s.svc.Identity.DeleteInvite(ctx, userCtx(ctx), req.InviteId); err != nil {
		return nil, err
	}
	return DeleteInvite204Response{}, nil
}

// shapeFromGen is what a new account may do, from the fields the invite
// and the approval bodies share.
func shapeFromGen(roles *[]Role, access *LibraryAccess, perms *Permissions, upload *bool, quota *int64) service.AccountShape {
	shape := service.AccountShape{Roles: roleStrings(roles), UploadEnabled: derefBool(upload)}
	if access != nil {
		shape.AccessMode = string(access.Mode)
		if access.LibraryPids != nil {
			shape.LibraryPIDs = *access.LibraryPids
		}
	}
	if perms != nil {
		shape.Permissions = new(permissionsFromGen(*perms))
	}
	if quota != nil {
		shape.UploadQuotaBytes = *quota
	}
	return shape
}

// permissionsFromGen maps the wire permission object to the service's.
func permissionsFromGen(p Permissions) service.Permissions {
	out := service.Permissions{
		Download:       p.Download,
		Delete:         p.Delete,
		Explicit:       p.ExplicitContent,
		SharedOutputs:  p.SharedOutputs,
		ManagePodcasts: p.ManagePodcasts,
	}
	if p.MaxTranscodeKbps != nil {
		out.MaxTranscodeKbps = int64(*p.MaxTranscodeKbps)
	}
	if p.MaxServeKbps != nil {
		out.MaxServeKbps = int64(*p.MaxServeKbps)
	}
	if p.TagAllow != nil {
		for _, r := range *p.TagAllow {
			out.TagAllow = append(out.TagAllow, service.TagRule{Key: r.Key, Value: deref(r.Value)})
		}
	}
	if p.TagDeny != nil {
		for _, r := range *p.TagDeny {
			out.TagDeny = append(out.TagDeny, service.TagRule{Key: r.Key, Value: deref(r.Value)})
		}
	}
	return out
}

// permissionsJSON maps the service permission set to the wire object.
func permissionsJSON(p service.Permissions) Permissions {
	out := Permissions{
		Download:        p.Download,
		Delete:          p.Delete,
		ExplicitContent: p.Explicit,
		SharedOutputs:   p.SharedOutputs,
		ManagePodcasts:  p.ManagePodcasts,
	}
	if p.MaxTranscodeKbps > 0 {
		out.MaxTranscodeKbps = new(int(p.MaxTranscodeKbps))
	}
	if p.MaxServeKbps > 0 {
		out.MaxServeKbps = new(int(p.MaxServeKbps))
	}
	if len(p.TagAllow) > 0 {
		rules := tagRulesJSON(p.TagAllow)
		out.TagAllow = &rules
	}
	if len(p.TagDeny) > 0 {
		rules := tagRulesJSON(p.TagDeny)
		out.TagDeny = &rules
	}
	return out
}

func tagRulesJSON(rules []service.TagRule) []TagRule {
	out := make([]TagRule, 0, len(rules))
	for _, r := range rules {
		tr := TagRule{Key: r.Key}
		if r.Value != "" {
			tr.Value = new(r.Value)
		}
		out = append(out, tr)
	}
	return out
}

func rolesJSON(roles []string) []Role {
	out := make([]Role, 0, len(roles))
	for _, r := range roles {
		out = append(out, Role(r))
	}
	return out
}

func inviteJSON(iv service.InviteDTO) Invite {
	out := Invite{
		Id:            iv.ID,
		State:         InviteState(iv.State),
		Roles:         rolesJSON(iv.Roles),
		UploadEnabled: iv.UploadEnabled,
		MaxUses:       iv.MaxUses,
		UsedCount:     iv.UsedCount,
		Joined:        make([]InviteJoin, 0, len(iv.Joined)),
		CreatedAt:     time.Unix(0, iv.CreatedAtNS).UTC(),
		ExpiresAt:     wireTime(iv.ExpiresAtNS),
	}
	for _, j := range iv.Joined {
		join := InviteJoin{Username: j.Username, JoinedAt: time.Unix(0, j.JoinedAtNS).UTC()}
		if j.UserID != "" {
			join.UserId = new(j.UserID)
		}
		out.Joined = append(out.Joined, join)
	}
	if iv.Note != "" {
		out.Note = new(iv.Note)
	}
	if iv.CreatedBy != "" {
		out.CreatedBy = new(iv.CreatedBy)
	}
	if iv.UploadQuotaBytes > 0 {
		out.UploadQuotaBytes = new(iv.UploadQuotaBytes)
	}
	if iv.AccessMode != "" {
		la := LibraryAccess{Mode: LibraryAccessMode(iv.AccessMode)}
		if iv.AccessMode == "granted" {
			pids := iv.LibraryPIDs
			if pids == nil {
				pids = []string{}
			}
			la.LibraryPids = &pids
		}
		out.LibraryAccess = &la
	}
	if iv.Permissions != nil {
		out.Permissions = new(permissionsJSON(*iv.Permissions))
	}
	return out
}

func inviteCreatedJSON(iv service.InviteDTO) InviteCreated {
	base := inviteJSON(iv)
	return InviteCreated{
		Id: base.Id, State: InviteCreatedState(base.State), Note: base.Note, Roles: base.Roles,
		LibraryAccess: base.LibraryAccess, Permissions: base.Permissions,
		UploadEnabled: base.UploadEnabled, UploadQuotaBytes: base.UploadQuotaBytes,
		MaxUses: base.MaxUses, UsedCount: base.UsedCount, Joined: base.Joined,
		ExpiresAt: base.ExpiresAt, CreatedAt: base.CreatedAt, CreatedBy: base.CreatedBy,
		Token: iv.Token, Url: iv.URL,
	}
}
