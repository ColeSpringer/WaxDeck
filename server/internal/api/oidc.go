package api

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/pagetext"
	"github.com/colespringer/waxdeck/server/internal/service"
)

func (s *Server) ListOidcProviders(ctx context.Context, _ ListOidcProvidersRequestObject) (ListOidcProvidersResponseObject, error) {
	out := OidcProviders{Providers: []OidcProvider{}}
	if s.oidc != nil {
		cfg := s.oidc.Config()
		out.Providers = append(out.Providers, OidcProvider{
			Id:          cfg.ID,
			DisplayName: cfg.DisplayName,
			StartUrl:    "/api/v1/auth/oidc/start?provider=" + url.QueryEscape(cfg.ID),
		})
	}
	return ListOidcProviders200JSONResponse(out), nil
}

func (s *Server) StartOidc(ctx context.Context, req StartOidcRequestObject) (StartOidcResponseObject, error) {
	if s.oidc == nil || req.Params.Provider != s.oidc.Config().ID {
		return nil, refuse(http.StatusNotFound, "not-found", "no such provider")
	}
	mode := "web"
	if req.Params.Mode != nil {
		mode = string(*req.Params.Mode)
	}
	redirectTo := "/"
	loopbackPort := 0
	switch mode {
	case "web":
		if req.Params.Redirect != nil {
			p := *req.Params.Redirect
			if !safeRedirectPath(p) {
				return nil, refuse(http.StatusBadRequest, "invalid-request", "redirect must be a rooted path on this origin")
			}
			redirectTo = p
		}
	case "app", "code":
		// Nothing extra to validate.
	case "loopback":
		if req.Params.Port == nil || *req.Params.Port < 1024 || *req.Params.Port > 65535 {
			return nil, refuse(http.StatusBadRequest, "invalid-request", "loopback mode requires port between 1024 and 65535")
		}
		loopbackPort = *req.Params.Port
	default:
		return nil, refuse(http.StatusBadRequest, "invalid-request", "unknown mode")
	}
	authURL, err := s.oidc.StartFlow(ctx, mode, s.oidcRedirectURI(), redirectTo, deref(req.Params.Challenge), loopbackPort)
	if err != nil {
		return nil, err
	}
	return StartOidc302Response{Headers: StartOidc302ResponseHeaders{Location: &authURL}}, nil
}

func (s *Server) OidcCallback(ctx context.Context, req OidcCallbackRequestObject) (OidcCallbackResponseObject, error) {
	loc := pageStringsFromContext(ctx)
	if s.oidc == nil {
		return oidcErrorPage(loc, loc.OidcNotConfigured), nil
	}
	if e := deref(req.Params.Error); e != "" {
		return oidcErrorPage(loc, fmt.Sprintf(loc.OidcProviderReported, e, deref(req.Params.ErrorDescription))), nil
	}
	state := deref(req.Params.State)
	code := deref(req.Params.Code)
	if state == "" || code == "" {
		return oidcErrorPage(loc, loc.OidcIncompleteCallback), nil
	}
	done, err := s.oidc.HandleCallback(ctx, state, code)
	if err != nil {
		s.log.Warn("oidc callback failed", "err", err)
		// The Go error stays English on purpose: it is a diagnostic a
		// reader pastes into a bug report, and a translated one is a
		// string nobody can grep for.
		return oidcErrorPage(loc, loc.OidcCouldNotComplete+": "+ownWords(err)), nil
	}
	acct, asked, err := s.svc.Identity.ResolveOidcAccount(ctx, service.OidcIdentity{
		Provider: done.Identity.Provider,
		Subject:  done.Identity.Subject,
		Email:    done.Identity.Email,
		Username: done.Identity.Username,
		Name:     done.Identity.Name,
		Roles:    done.Identity.Roles,
	})
	if err != nil {
		s.log.Warn("oidc account resolution failed", "err", err)
		return oidcErrorPage(loc, loc.OidcCouldNotComplete+": "+serviceMessage(err)), nil
	}
	// What a code from any other mode stands for: the account, or, for
	// somebody an administrator has yet to let in, their request, which the
	// exchange then says.
	stands := wdb.OidcCode{Challenge: done.Challenge}
	if asked != nil {
		if done.Mode == "web" {
			// The app reads where the request stands by the secret, which
			// the fragment keeps out of every log on the way.
			secret, err := s.svc.Identity.FollowJoinRequest(ctx, asked.RequestID())
			if err != nil {
				return nil, err
			}
			location := "/join#" + secret
			return OidcCallback302Response{Headers: OidcCallback302ResponseHeaders{Location: &location}}, nil
		}
		stands.RequestID = asked.RequestID()
	} else {
		stands.UserID = acct.User.ID
	}
	switch done.Mode {
	case "web":
		created, err := s.sessions.Create(ctx, acct.User.ID, "web", "", clientFromContext(ctx))
		if err != nil {
			return nil, err
		}
		setCookie := s.newSessionCookie(created.Token)
		location := done.RedirectTo
		if !safeRedirectPath(location) {
			location = "/"
		}
		return OidcCallback302Response{Headers: OidcCallback302ResponseHeaders{
			Location:  &location,
			SetCookie: &setCookie,
		}}, nil
	case "app":
		otc, err := s.oidc.MintCode(ctx, stands)
		if err != nil {
			return nil, err
		}
		location := "waxdeck://auth?code=" + url.QueryEscape(otc)
		return OidcCallback302Response{Headers: OidcCallback302ResponseHeaders{Location: &location}}, nil
	case "loopback":
		otc, err := s.oidc.MintCode(ctx, stands)
		if err != nil {
			return nil, err
		}
		location := fmt.Sprintf("http://127.0.0.1:%d/callback?code=%s", done.LoopbackPort, url.QueryEscape(otc))
		return OidcCallback302Response{Headers: OidcCallback302ResponseHeaders{Location: &location}}, nil
	case "code":
		otc, err := s.oidc.MintCode(ctx, stands)
		if err != nil {
			return nil, err
		}
		return oidcCodePage(loc, otc), nil
	default:
		return oidcErrorPage(loc, loc.OidcUnknownMode), nil
	}
}

func (s *Server) ExchangeOidcCode(ctx context.Context, req ExchangeOidcCodeRequestObject) (ExchangeOidcCodeResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody()
	}
	if req.Body.Code == "" {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "code is required")
	}
	ip := remoteIPFromContext(ctx)
	key := "oidc-exchange:" + ip
	if s.oidc == nil {
		return nil, refuse(http.StatusUnauthorized, "unauthenticated", "single sign-on is not configured")
	}
	if !s.limiter.Take(key) {
		return nil, refuse(http.StatusTooManyRequests, "rate-limited", "too many attempts; retry later")
	}
	redeemed, err := s.oidc.RedeemCode(ctx, req.Body.Code, deref(req.Body.Verifier))
	if err != nil {
		s.log.Warn(authFailureLog, "user", "oidc-exchange", "ip", ip)
		return nil, refuse(http.StatusUnauthorized, "unauthenticated", "invalid code")
	}
	s.limiter.Success(key)
	if redeemed.RequestID != "" {
		asked, err := s.svc.Identity.JoinStandingByID(ctx, redeemed.RequestID)
		if err != nil {
			return nil, err
		}
		if asked.UserID == "" {
			return nil, asked.Refusal()
		}
		// Approved while they typed the code in.
		redeemed.UserID = asked.UserID
	}
	acct, err := s.svc.Identity.Account(ctx, redeemed.UserID)
	if err != nil {
		return nil, err
	}
	kind := "device"
	created, err := s.sessions.Create(ctx, acct.User.ID, kind,
		truncatedDeviceName(deref(req.Body.DeviceName)), clientFromContext(ctx))
	if err != nil {
		return nil, err
	}
	return ExchangeOidcCode200JSONResponse(LoginResponse{
		User: userJSON(acct.User), Token: created.Token, CsrfToken: created.CSRFToken,
		SessionId: created.Session.ID,
	}), nil
}

// oidcRedirectURI is the provider-registered callback URL, derived from
// the configured public base.
func (s *Server) oidcRedirectURI() string {
	return strings.TrimSuffix(s.publicBase, "/") + "/api/v1/auth/oidc/callback"
}

// safeRedirectPath admits only single-slash-rooted same-origin paths.
// This redirect fires after the session cookie is set, so anything
// looser is a post-auth open redirect. Browsers strip ASCII tab and
// newline anywhere in a URL and treat backslash as a slash, so
// "/\t/evil.com" and "/\evil.com" both render as scheme-relative
// "//evil.com" after the redirect: every shaping character (controls,
// backslash) is rejected outright rather than modeled, and a parse
// with no scheme and no authority backstops the rest.
func safeRedirectPath(p string) bool {
	if p == "" || p[0] != '/' {
		return false
	}
	if len(p) > 1 && p[1] == '/' {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f || p[i] == '\\' {
			return false
		}
	}
	u, err := url.Parse(p)
	return err == nil && !u.IsAbs() && u.Host == ""
}

// Everything the completion pages interpolate is escaped by
// html/template, the provider's own `error` and `error_description`
// among it: those reach us through the user agent. The charset meta is
// load-bearing rather than decorative: the strict server answers plain
// `text/html` with no charset parameter, so a page whose words carry
// accents needs the document to declare its own encoding.
//
// `Vary: Accept-Language` rides on these too, from AuthMiddleware
// (pageVaryPaths) since the response types take no headers: the
// callback is mostly a single-use capability URL, but not every answer
// is one.
var (
	codePageTmpl = template.Must(template.New("code").Parse(`<!doctype html>
<html lang="{{.T.Lang}}">
<meta charset="utf-8">
<title>{{.T.OidcTitle}}</title>
<style>body{font-family:system-ui;margin:3rem auto;max-width:30rem;text-align:center}code{font-size:1.4rem;background:#eee;padding:.4rem .8rem;border-radius:.4rem;display:inline-block;margin:1rem}</style>
<h1>{{.T.OidcCodeHeading}}</h1>
<p>{{.T.OidcCodeBody}}</p>
<code>{{.Code}}</code>`))

	errorPageTmpl = template.Must(template.New("error").Parse(`<!doctype html>
<html lang="{{.T.Lang}}">
<meta charset="utf-8">
<title>{{.T.OidcTitle}}</title>
<style>body{font-family:system-ui;margin:3rem auto;max-width:30rem;text-align:center}</style>
<h1>{{.T.OidcErrorHeading}}</h1>
<p>{{.Message}}</p>
<p><a href="/">{{.T.OidcBackLink}}</a></p>`))
)

func oidcCodePage(loc *pagetext.Strings, code string) OidcCallbackResponseObject {
	var b strings.Builder
	_ = codePageTmpl.Execute(&b, struct {
		T    *pagetext.Strings
		Code string
	}{loc, code})
	return OidcCallback200TexthtmlResponse{Body: strings.NewReader(b.String()), ContentLength: int64(b.Len())}
}

func oidcErrorPage(loc *pagetext.Strings, msg string) OidcCallbackResponseObject {
	var b strings.Builder
	_ = errorPageTmpl.Execute(&b, struct {
		T       *pagetext.Strings
		Message string
	}{loc, msg})
	return OidcCallback200TexthtmlResponse{Body: strings.NewReader(b.String()), ContentLength: int64(b.Len())}
}
