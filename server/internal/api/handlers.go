package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/colespringer/waxdeck/server/internal/auth"
	"github.com/colespringer/waxdeck/server/internal/bridge/flow"
	"github.com/colespringer/waxdeck/server/internal/connect"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/httpcache"
	"github.com/colespringer/waxdeck/server/internal/pace"
	"github.com/colespringer/waxdeck/server/internal/pagetext"
	"github.com/colespringer/waxdeck/server/internal/respwriter"
	"github.com/colespringer/waxdeck/server/internal/service"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

// Server implements StrictServerInterface over the library service,
// the WaxFlow bridge, and the session manager.
type Server struct {
	Version string

	svc      *service.Library
	bridge   *flow.Bridge
	sessions *auth.Sessions
	oidc     *auth.OIDC
	limiter  *auth.RateLimiter
	// media mints and verifies the query-string tokens the offline
	// download endpoint uses (the streaming bridge holds its own
	// reference to the same instance).
	media *auth.MediaTokens
	// sources is what the download route looks its files up through: the
	// service, save in a test that counts the lookups.
	sources downloadSources
	log     logger
	// connect is the multi-device control core; nil only in tests
	// that exercise surfaces away from the player.
	connect *connect.Service
	// group supervises per-connection WebSocket writers.
	group *supervise.Group
	// bases are the advertise bases cast preflight reports.
	bases connect.Bases
	// probes records which addresses a device probe's target actually
	// fetched through, which is what its verdicts are built on.
	probes *probeFetches
	// cookieSecure marks session cookies Secure; set whenever the
	// deployed origin is HTTPS, never on the plain-HTTP LAN default.
	cookieSecure bool
	// publicBase is the externally reachable base URL; the OIDC
	// callback redirect URI derives from it.
	publicBase string
	// shares mints and verifies the public share capability tokens; the
	// database stores no share secrets.
	shares *auth.ShareTokens
	// workerTokens authenticate external similarity workers on the
	// worker endpoints and the analysis audio route. Empty disables the
	// worker API.
	workerTokens []string
	// shareStreams caps concurrent anonymous streams per share so a
	// public link never becomes a bandwidth faucet.
	shareStreams relayGate
	// relayStreams caps concurrent third-party relays per account, so
	// no one caller can pin goroutines and upstream sockets against
	// remote files this server does not control.
	relayStreams relayGate
	// shareRelays caps the relays an owner's public links draw on the
	// owner's relayStreams, all links together.
	shareRelays relayGate
	// enclosures remembers where each episode's redirect chain ends,
	// so a scrub does not walk an ad-tech prefix chain again.
	enclosures enclosureRoutes
	// procCtx outlives any one request and ends with the process. Work
	// spawned on it survives the request that asked for it without
	// holding a shutdown open.
	procCtx context.Context
	// uploads paces the upload surface per account, so a client that
	// has stopped waiting for its own answers cannot loop the server
	// through work the byte ceilings never see.
	uploads uploadGate
	// trusted is the reverse-proxy hop list the client-IP walk begins
	// from. Empty is today's behaviour exactly: the socket address, and
	// no header believed.
	trusted TrustedProxies
	// wsPingEvery is the socket keepalive, which is also when a socket
	// re-checks that its session is alive; tests shorten it.
	wsPingEvery time.Duration
	// wsAnswerWait is how long a socket asked whether its client is still
	// there may take to answer; tests shorten it.
	wsAnswerWait time.Duration
	// streamRecheckEvery is how often a long-lived stream re-reads its
	// caller's session and rights; tests shorten it.
	streamRecheckEvery time.Duration
	// relayWriteStall is how long one write of a share's stream or
	// download may wait on its visitor; tests shorten it.
	relayWriteStall time.Duration
	// relayWriteStallNoRange is the same wait for a stream the player
	// cannot resume by range.
	relayWriteStallNoRange time.Duration
	// chunkReadIdle is how long an upload chunk's body may go without a
	// byte; tests shorten it.
	chunkReadIdle time.Duration
	// enclosureBounds are the limits one relayed episode is held to;
	// tests tighten them.
	enclosureBounds relayLimits
	// shareTransfers are the share streams and downloads running now.
	shareTransfers shareTransfers
	// pacer holds downloads to the transfer limits, the service's own.
	pacer *pace.Pacer
}

// logger is the slice of slog the API layer uses (a seam tests can
// leave nil-safe via discard).
type logger interface {
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
}

// Options carries the server's collaborators.
type Options struct {
	Service      *service.Library
	Bridge       *flow.Bridge
	Sessions     *auth.Sessions
	OIDC         *auth.OIDC
	Limiter      *auth.RateLimiter
	Media        *auth.MediaTokens
	Connect      *connect.Service
	Group        *supervise.Group
	Bases        connect.Bases
	Logger       logger
	CookieSecure bool
	PublicBase   string
	Shares       *auth.ShareTokens
	WorkerTokens []string
	// TrustedProxies is the parsed WAXDECK_TRUSTED_PROXIES list. Empty
	// keeps the socket address authoritative.
	TrustedProxies TrustedProxies
	// ProcCtx lives for the process rather than for a request: work
	// that has to outlive the request that started it, and still end
	// when the process is asked to stop, is spawned on this. Nil
	// defaults to Background, which is right for a test and wrong for a
	// deployment - Group.Wait would have nothing to cut short.
	ProcCtx context.Context
}

// NewServer builds the API server. Bridge may be nil when streaming is
// not configured; play-info then reports streaming unavailable while
// every catalog surface keeps working. OIDC may be nil when no provider
// is configured.
func NewServer(version string, opts Options) *Server {
	if opts.Limiter == nil {
		opts.Limiter = auth.NewRateLimiter()
	}
	if opts.Logger == nil {
		opts.Logger = discardLogger{}
	} else if l, ok := opts.Logger.(*slog.Logger); ok && l != nil {
		opts.Logger = service.HostOnlyLogger(l)
	}
	if opts.Group == nil {
		opts.Group = supervise.NewGroup(nil)
	}
	if opts.ProcCtx == nil {
		opts.ProcCtx = context.Background()
	}
	var sources downloadSources
	var pacer *pace.Pacer
	if opts.Service != nil {
		sources, pacer = opts.Service.Playback, opts.Service.Settings.Pacer()
	}
	return &Server{
		Version:      version,
		svc:          opts.Service,
		bridge:       opts.Bridge,
		sessions:     opts.Sessions,
		oidc:         opts.OIDC,
		limiter:      opts.Limiter,
		media:        opts.Media,
		sources:      sources,
		pacer:        pacer,
		connect:      opts.Connect,
		group:        opts.Group,
		bases:        opts.Bases,
		probes:       newProbeFetches(),
		log:          opts.Logger,
		cookieSecure: opts.CookieSecure,
		publicBase:   opts.PublicBase,
		shares:       opts.Shares,
		workerTokens: opts.WorkerTokens,
		trusted:      opts.TrustedProxies,
		procCtx:      opts.ProcCtx,
		wsPingEvery:  wsPingInterval,
		wsAnswerWait: wsAnswerDeadline,
		// A task's progress is polled each second; the account behind
		// the stream is re-read every few polls.
		streamRecheckEvery: 5 * time.Second,
		relayWriteStall:    relayWriteStallLimit,
		shareRelays:        relayGate{limit: maxOwnerShareRelays},
		shareStreams:       relayGate{limit: maxShareStreams},

		relayWriteStallNoRange: relayWriteStallNoRangeLimit,
		chunkReadIdle:          chunkReadIdleLimit,
		enclosureBounds: relayLimits{
			idle: enclosureIdle, maxBytes: enclosureMaxBytes,
			minRate: enclosureMinRate, rateGrace: enclosureRateGrace,
		},
	}
}

// apiBaseURL is the path Handler serves the contract under.
const apiBaseURL = "/api/v1"

// Handler is the REST API under /api/v1: AuthMiddleware in front, the
// caller resolved ahead of every secured operation, and failures in the
// spec's Error schema. main and the tests mount this one.
func (s *Server) Handler() http.Handler {
	// Loads the contract now rather than on the first request.
	contractAccess()
	routes := HandlerWithOptions(
		NewStrictHandlerWithOptions(s, []StrictMiddlewareFunc{s.userContextMiddleware}, StrictHTTPServerOptions{
			RequestErrorHandlerFunc:  RequestErrorHandler,
			ResponseErrorHandlerFunc: s.ResponseErrorHandler,
		}),
		StdHTTPServerOptions{
			BaseURL:          apiBaseURL,
			Middlewares:      []MiddlewareFunc{s.AuthMiddleware},
			ErrorHandlerFunc: RequestErrorHandler,
		},
	)
	// Every answer goes out through a writer that notes it starting,
	// which ResponseErrorHandler asks of it.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes.ServeHTTP(&respwriter.Writer{ResponseWriter: w}, r)
	})
}

type discardLogger struct{}

func (discardLogger) Info(string, ...any) {}
func (discardLogger) Warn(string, ...any) {}

// --- system ------------------------------------------------------------------

func (s *Server) GetHealth(ctx context.Context, _ GetHealthRequestObject) (GetHealthResponseObject, error) {
	// Read off the bridge rather than the service's record of it: a
	// request that found the engine gone has taken it down already, and
	// the probe's verdict reaches the service a moment later.
	engine := s.bridge.Status()
	return GetHealth200JSONResponse{
		Status:          "ok",
		Version:         s.Version,
		ApiVersion:      1,
		UploadFormats:   new(s.svc.Ingest.UploadFormats()),
		RejectedFormats: new(s.svc.Ingest.RejectedFormats()),
		Streaming: &StreamingEngineState{
			Configured: s.bridge != nil,
			Connected:  engine.Connected,
			Timelines:  engine.Timelines,
			VoiceBoost: engine.VoiceBoost,
			FileTools:  engine.FileTools,
		},
		Podcasts: new(s.svc.Podcasts.On()),
	}, nil
}

// --- auth ------------------------------------------------------------------------

const (
	sessionCookie = "waxdeck_session"
	csrfHeader    = "X-Csrf-Token"
)

// authFailureLog is the stable single-line auth-failure format the
// fail2ban recipe matches on; changing it breaks deployed jails.
const authFailureLog = "auth failure"

func (s *Server) Login(ctx context.Context, req LoginRequestObject) (LoginResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody()
	}
	if req.Body.Username == "" || req.Body.Password == "" {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "username and password are required")
	}
	user, asked, err := s.byPassword(ctx, req.Body.Username, req.Body.Password)
	if err != nil {
		return nil, err
	}
	if asked != nil {
		return nil, asked.Refusal()
	}
	if user == nil {
		return nil, refuse(http.StatusUnauthorized, "unauthenticated", "invalid credentials")
	}
	signedIn, setCookie, err := s.signIn(ctx, user, deref(req.Body.DeviceName))
	if err != nil {
		return nil, err
	}
	return Login200JSONResponse{Body: signedIn, Headers: Login200ResponseHeaders{SetCookie: &setCookie}}, nil
}

// byPassword is the account a name and a password are of, or the request to
// join they were given with, nil for neither. Every check of a password
// somebody could be guessing is made here, within what the address and the
// name may try, or in ownPassword, and a wrong one is logged for fail2ban.
func (s *Server) byPassword(ctx context.Context, username, password string) (*service.User, *service.JoinStanding, error) {
	ip := remoteIPFromContext(ctx)
	ipKey, nameKey := "login-ip:"+ip, "login-acct:"+strings.ToLower(username)
	if !s.limiter.Take(ipKey, nameKey) {
		return nil, nil, refuse(http.StatusTooManyRequests, "rate-limited", "too many login attempts; retry later")
	}
	user, asked, err := s.svc.Identity.VerifyLogin(ctx, username, password)
	switch {
	case err != nil:
		s.limiter.GiveBack(ipKey, nameKey)
	case user != nil:
		s.limiter.Success(ipKey, nameKey)
	case asked != nil:
		// The credentials are right. The address pays all the same, or a
		// stranger who asked to join could have the server hash passwords
		// for as long as they like, and its budget is not cleared, or they
		// could clear it between guesses at others.
		s.limiter.GiveBack(nameKey)
	default:
		s.log.Warn(authFailureLog, "user", username, "ip", ip)
	}
	return user, asked, err
}

// signIn opens a session for an account that proved itself, and answers it
// with the cookie that carries it.
func (s *Server) signIn(ctx context.Context, user *service.User, deviceName string) (LoginResponse, string, error) {
	// The kind keys on whether the client sent a label at all, not on
	// whether one survives the trim: a native client that pads or blanks
	// its name is still a device, and letting the trim decide would
	// quietly move it onto the web session's much shorter expiry.
	// Trimmed and capped rather than refused for storage, because a
	// sign-in must never fail over a label.
	kind := "web"
	if deviceName != "" {
		kind = "device"
	}
	created, err := s.sessions.Create(ctx, user.ID, kind, truncatedDeviceName(deviceName), clientFromContext(ctx))
	if err != nil {
		return LoginResponse{}, "", err
	}
	return LoginResponse{
		User: userJSON(user), Token: created.Token, CsrfToken: created.CSRFToken,
		SessionId: created.Session.ID,
	}, s.newSessionCookie(created.Token), nil
}

func (s *Server) Logout(ctx context.Context, _ LogoutRequestObject) (LogoutResponseObject, error) {
	if p, ok := principalFromContext(ctx); ok {
		if err := s.endSessions(ctx, p.User.ID, p.Session.ID, ""); err != nil {
			s.log.Warn("revoking session at logout", "session", p.Session.ID, "err", err)
		}
	}
	setCookie := s.expiredSessionCookie()
	return Logout204Response{Headers: Logout204ResponseHeaders{SetCookie: &setCookie}}, nil
}

func (s *Server) GetSession(ctx context.Context, _ GetSessionRequestObject) (GetSessionResponseObject, error) {
	if p, ok := principalFromContext(ctx); ok {
		u := principalJSON(p.User)
		return GetSession200JSONResponse{
			Authenticated: true, User: &u, CsrfToken: &p.Session.CSRFToken,
			SessionId: &p.Session.ID,
			Server:    &SessionServer{ReadOnly: s.svc.Settings.ServerReadOnly()},
		}, nil
	}
	return GetSession200JSONResponse{Authenticated: false}, nil
}

// sessionCookie renders the Set-Cookie value for a fresh session. The
// CSRF token is deliberately NOT a cookie: it lives in the session row
// server-side and reaches the SPA only through login and session
// bodies, which cross-origin pages cannot read. Mutating requests
// echo it in the X-CSRF-Token header (a synchronizer token, strictly
// stronger than cookie double-submit).
func (s *Server) newSessionCookie(token string) string {
	return (&http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cookieSecure,
	}).String()
}

func (s *Server) expiredSessionCookie() string {
	return (&http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: s.cookieSecure, MaxAge: -1,
	}).String()
}

// userJSON renders the self view of an account. uploadEnabled,
// managePodcasts, and delete are the effective rights (administrators
// always hold them), so every client surface gates its affordances off
// these fields.
func userJSON(u *service.User) User {
	return selfView{id: u.ID, username: u.Username, displayName: u.DisplayName, roles: u.Roles,
		uploadEnabled: u.UploadEnabled, perms: u.Permissions()}.json()
}

// principalJSON is userJSON for the signed-in principal, which carries its
// account row.
func principalJSON(u *wdb.User) User {
	return selfView{id: u.ID, username: u.Username, displayName: u.DisplayName, roles: u.Roles,
		uploadEnabled: u.UploadEnabled, perms: service.PermissionsOf(u)}.json()
}

// selfView is what the self view is rendered from, whichever holds it.
type selfView struct {
	id, username, displayName string
	roles                     []string
	uploadEnabled             bool
	perms                     service.Permissions
}

func (v selfView) json() User {
	out := User{Id: v.id, Username: v.username, Roles: v.roles}
	if v.displayName != "" {
		out.DisplayName = new(v.displayName)
	}
	out.UploadEnabled = v.uploadEnabled
	manage := v.perms.ManagePodcasts
	del := v.perms.Delete
	for _, r := range v.roles {
		if r == "admin" {
			out.UploadEnabled = true
			manage = true
			del = true
		}
	}
	out.ManagePodcasts = new(manage)
	out.Delete = new(del)
	return out
}

// --- library ---------------------------------------------------------------------

func (s *Server) ListItems(ctx context.Context, req ListItemsRequestObject) (ListItemsResponseObject, error) {
	// The generated binding enforces neither enum membership nor the
	// spec's limit bounds on query params, so both are checked here.
	if req.Params.MediaType != nil && !req.Params.MediaType.Valid() {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "unknown mediaType")
	}
	limit, err := pageLimit(req.Params.Limit, 100, 500)
	if err != nil {
		return nil, err
	}
	uc := userCtx(ctx)
	filter := itemFilterOf(req.Params.MediaType, req.Params.Facet, req.Params.FacetKey)
	page, err := s.svc.Reads.Items(ctx, uc, filter, deref(req.Params.Cursor), limit)
	if err != nil {
		return nil, err
	}
	return ListItems200JSONResponse(pageJSON(page)), nil
}

func (s *Server) ListFacets(ctx context.Context, req ListFacetsRequestObject) (ListFacetsResponseObject, error) {
	limit, err := pageLimit(req.Params.Limit, 100, 500)
	if err != nil {
		return nil, err
	}
	uc := userCtx(ctx)
	sort := ""
	if req.Params.Sort != nil {
		sort = string(*req.Params.Sort)
	}
	order, err := service.ParseFacetSort(sort)
	if err != nil {
		return nil, refuse(http.StatusBadRequest, "invalid-request", serviceMessage(err))
	}
	facet := ""
	if req.Params.Facet != nil {
		facet = string(*req.Params.Facet)
	}
	page, err := s.svc.Reads.Facets(ctx, uc, service.FacetQuery{
		Dimension: string(req.Params.Dimension),
		Order:     order,
		Cursor:    deref(req.Params.Cursor),
		StartsAt:  deref(req.Params.StartsAt),
		Facet:     facet,
		FacetKey:  deref(req.Params.FacetKey),
		Limit:     limit,
	})
	if err != nil {
		return nil, err
	}
	out := FacetPage{
		Dimension: BrowseDimension(page.Dimension),
		Buckets:   make([]FacetBucket, 0, len(page.Buckets)),
	}
	for _, b := range page.Buckets {
		bucket := FacetBucket{Key: b.Key, Label: b.Label, Count: b.Count}
		if b.EntityPID != "" {
			bucket.EntityPid = &b.EntityPID
			bucket.ArtUrl = artURL(b.EntityPID, b.ArtHash)
		}
		if b.Unknown {
			unknown := true
			bucket.Unknown = &unknown
		}
		if b.Artist != "" {
			bucket.Artist = &b.Artist
		}
		if b.Year != 0 {
			bucket.Year = &b.Year
		}
		// Empty only on the unknown bucket, which has no rail row.
		if b.Letter != "" {
			bucket.Letter = &b.Letter
		}
		out.Buckets = append(out.Buckets, bucket)
	}
	if page.Next != "" {
		out.NextCursor = &page.Next
	}
	return ListFacets200JSONResponse(out), nil
}

// maxBrowseSeed is the largest integer a JavaScript number holds
// exactly (2^53 - 1): a minted shuffle seed never exceeds it.
const maxBrowseSeed = 1<<53 - 1

func (s *Server) BrowseList(ctx context.Context, req BrowseListRequestObject) (BrowseListResponseObject, error) {
	if !req.Params.List.Valid() {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "unknown list")
	}
	limit, err := pageLimit(req.Params.Limit, 100, 500)
	if err != nil {
		return nil, err
	}
	// An omitted seed on the random list gets a fresh one, returned on
	// the page so later pages keep the same shuffled order. Seed zero
	// would otherwise be a fixed order silently posing as a shuffle.
	// Not when a cursor came with it: minting one there would refuse the
	// cursor for a difference the caller never made, and the contract
	// says to send back the seed the first page answered with. The seed
	// stays within a JavaScript number's exact integers, which a web
	// client would otherwise round before sending it back.
	seed := derefInt64(req.Params.Seed)
	if req.Params.List == DiscoveryListRandom && req.Params.Seed == nil && req.Params.Cursor == nil {
		seed = 1 + rand.Int64N(maxBrowseSeed)
	}
	uc := userCtx(ctx)
	filter := itemFilterOf(req.Params.MediaType, req.Params.Facet, req.Params.FacetKey)
	page, err := s.svc.Reads.Browse(ctx, uc, string(req.Params.List), filter, seed, deref(req.Params.Cursor), limit)
	if err != nil {
		return nil, err
	}
	out := pageJSON(page)
	if req.Params.List == DiscoveryListRandom {
		out.Seed = &seed
	}
	return BrowseList200JSONResponse(out), nil
}

func (s *Server) Search(ctx context.Context, req SearchRequestObject) (SearchResponseObject, error) {
	if strings.TrimSpace(req.Params.Q) == "" {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "q is required")
	}
	limit, err := pageLimit(req.Params.Limit, 20, 100)
	if err != nil {
		return nil, err
	}
	uc := userCtx(ctx)
	res, err := s.svc.Reads.Search(ctx, uc, req.Params.Q, limit)
	if err != nil {
		return nil, err
	}
	return Search200JSONResponse{
		Query:     res.Query,
		Artists:   searchHitsJSON(res.Artists),
		Authors:   searchHitsJSON(res.Authors),
		Narrators: searchHitsJSON(res.Narrators),
		Series:    searchHitsJSON(res.Series),
		Albums:    searchHitsJSON(res.Albums),
		Tracks:    searchHitsJSON(res.Tracks),
		Books:     searchHitsJSON(res.Books),
		Podcasts:  searchHitsJSON(res.Podcasts),
		Episodes:  searchHitsJSON(res.Episodes),
		Truncated: new(res.Truncated),
	}, nil
}

func (s *Server) ResolveEntities(ctx context.Context, req ResolveEntitiesRequestObject) (ResolveEntitiesResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	cards, departed, err := s.svc.Reads.EntityCards(ctx, uc, req.Body.Pids)
	if err != nil {
		return nil, err
	}
	out := EntityCardList{Entities: make([]EntityCard, 0, len(cards))}
	if len(departed) > 0 {
		out.Departed = &departed
	}
	for _, c := range cards {
		card := EntityCard{
			Pid:    c.PID,
			Kind:   EntityCardKind(c.Kind),
			Title:  c.Title,
			ArtUrl: artURL(c.PID, c.ArtHash),
		}
		if c.Artist != "" {
			card.Artist = new(c.Artist)
		}
		if c.Year != 0 {
			card.Year = new(c.Year)
		}
		card.ItemCount = c.ItemCount
		if c.MediaTypes != nil {
			media := make([]MediaType, 0, len(c.MediaTypes))
			for _, m := range c.MediaTypes {
				media = append(media, MediaType(m))
			}
			card.MediaTypes = &media
		}
		out.Entities = append(out.Entities, card)
	}
	return ResolveEntities200JSONResponse(out), nil
}

func (s *Server) ResolveItems(ctx context.Context, req ResolveItemsRequestObject) (ResolveItemsResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	items, departed, err := s.svc.Reads.ResolveItems(ctx, uc, req.Body.Pids)
	if err != nil {
		return nil, err
	}
	out := ItemResolution{Items: make([]ItemSummary, 0, len(items))}
	if len(departed) > 0 {
		out.Departed = &departed
	}
	for _, it := range items {
		out.Items = append(out.Items, summaryJSON(it))
	}
	return ResolveItems200JSONResponse(out), nil
}

func (s *Server) GetAlbum(ctx context.Context, req GetAlbumRequestObject) (GetAlbumResponseObject, error) {
	uc := userCtx(ctx)
	d, err := s.svc.Reads.Album(ctx, uc, req.Pid)
	if err != nil {
		return nil, err
	}
	return GetAlbum200JSONResponse(s.albumJSON(d)), nil
}

// albumJSON omits every empty identity field. Most releases carry none of
// the five, and a header that draws a row per absent value would be
// mostly blank labels.
func (s *Server) albumJSON(d service.AlbumDetail) AlbumDetail {
	out := AlbumDetail{Pid: d.PID, Title: d.Title, ArtUrl: artURL(d.PID, d.ArtHash)}
	for _, f := range []struct {
		value string
		into  **string
	}{
		{d.Artist, &out.Artist},
		{d.ArtistPID, &out.ArtistPid},
		{d.ArtistKey, &out.ArtistKey},
		{d.SortKey, &out.SortKey},
		{d.MBID, &out.Mbid},
		{d.ReleaseGroupPID, &out.ReleaseGroupPid},
		{d.Barcode, &out.Barcode},
		{d.Label, &out.Label},
		{d.CatalogNumber, &out.CatalogNumber},
		{d.Media, &out.Media},
		{d.Country, &out.Country},
		{d.ReleaseType, &out.ReleaseType},
	} {
		if f.value != "" {
			*f.into = new(f.value)
		}
	}
	if d.Year != 0 {
		out.Year = new(d.Year)
	}
	if d.MayCurate {
		out.MayCurate = new(true)
	}
	if d.MayFill {
		out.MayFill = new(true)
	}
	if d.ItemCount != 0 {
		out.ItemCount = new(d.ItemCount)
	}
	if d.TotalDurationMS != 0 {
		out.TotalDurationMs = new(d.TotalDurationMS)
	}
	if len(d.ArtistAliasKeys) > 0 {
		out.ArtistAliasKeys = &d.ArtistAliasKeys
	}
	if d.TrackCount != 0 {
		out.TrackCount = new(d.TrackCount)
	}
	if len(d.Genres) > 0 {
		genres := make([]AlbumGenre, len(d.Genres))
		for i, g := range d.Genres {
			genres[i] = AlbumGenre{Name: g.Name, TrackCount: g.TrackCount}
		}
		out.Genres = &genres
	}
	out.ArtSource = s.artSourceJSON(d.ArtSource)
	return out
}

func (s *Server) GetItem(ctx context.Context, req GetItemRequestObject) (GetItemResponseObject, error) {
	uc := userCtx(ctx)
	d, err := s.svc.Reads.Item(ctx, uc, req.Pid)
	if err != nil {
		return nil, err
	}
	return GetItem200JSONResponse(s.itemJSON(d)), nil
}

// Every art URL the server mints carries the cover's version in `v`, so
// a response whose `v` names the picture it serves never changes and is
// cached for good: a warm grid of two hundred covers costs no request.
// Anything else (no `v`, or one a replaced cover left behind) revalidates
// through the ETag on every use. Both stay private and vary by the
// credential presented because artwork follows the item's visibility.
const (
	artImmutable  = service.ArtImmutable
	artRevalidate = service.ArtRevalidate
	artVary       = "Cookie, Authorization"
	// dayCacheControl is the freshness of a picture whose URL carries no
	// version and seldom changes (a station logo): a day fresh, a week
	// stale while revalidating.
	dayCacheControl = "private, max-age=86400, stale-while-revalidate=604800"
	// maxArtHeaderURL bounds the fetch URL echoed as a response header.
	// Generous for a real cover address, well under where an
	// intermediary's own header limits begin.
	maxArtHeaderURL = 2048
	// minArtSize is the smallest box a client may name. Below the
	// ladder's bottom rung rather than on it - a size in here rounds up
	// to that rung - so it is a number of its own rather than one of the
	// service's art sizes, and it is the spec's `minimum` for the same
	// parameter.
	minArtSize = 16
)

// maxUnscaledArtBytes bounds what a request that asked for a thumbnail
// may be answered with when the picture could not be scaled.
//
// The resolver answers a sized request with the original whenever it
// could not measure the source - after BMP and TIFF became first-class,
// that means AVIF, HEIC, and bytes nothing could read. A source it did
// measure never lands here: one larger than the rung comes back scaled,
// and one already inside the rung is the picture the caller asked for,
// however many bytes it is. For an unmeasurable cover a little over the
// bound the original is the right answer; for a large one it is not,
// because a caller asking for a 64-pixel tile is asking for something
// small and nothing here can paint these bytes anyway. Well above any
// real thumbnail at the 2048-pixel ceiling and far below the 16 MiB an
// upload may be.
//
// The rung and not the raw request is what the picture is measured
// against, because the rung is what the resolver answered at: a request
// for 600 is served the 768 derivative, and reading a 700-pixel answer
// against the 600 that was typed would refuse bytes that are exactly
// what was asked for.
//
// Applied on this endpoint alone. `Art` also answers the Subsonic
// adapter, whose clients have no designed placeholder to fall back to,
// and the radio snapshot, which already applies a cap of its own; the
// tokenized cast endpoint stamps a size into every URL it mints, so
// refusing there would leave a renderer no way to ask for the picture at
// all.
const maxUnscaledArtBytes = 2 << 20

// artTooBigForSize reports whether a sized request was answered with an
// original bigger than a thumbnail slot has any business holding: one
// never measured, or one the thumbnailer failed on and the resolver fell
// back to whole. A request that asked for no size is never refused (the
// resolver leaves Box zero for one), and neither is a source already
// within the rung that answered.
//
// It reads the size off the blob rather than taking the request, so a
// caller cannot hand it a number the resolve did not round to.
func artTooBigForSize(blob service.ArtBlob) bool {
	return blob.Box > 0 && len(blob.Bytes) > maxUnscaledArtBytes &&
		(blob.Width == 0 && blob.Height == 0 ||
			blob.Width > blob.Box || blob.Height > blob.Box)
}

// artHeaderValues renders one resolved cover's provenance as the four
// response headers, for the 200 and the 304 alike.
func artHeaderValues(src service.ArtSourceDTO) (source, provider, sourceURL, level *string) {
	source = new(src.Source)
	if src.Provider != "" {
		provider = new(src.Provider)
	}
	// The one header value that came off somebody else's network.
	// net/http neutralizes the newlines, so this is the length: a
	// multi-kilobyte header is where proxies start dropping the
	// response, and losing the cover to caption it would be a poor
	// trade. Omitted rather than truncated, because half a URL is not a
	// shorter URL.
	if url := src.SourceURL; url != "" && len(url) <= maxArtHeaderURL {
		sourceURL = new(url)
	}
	if src.Level != "" {
		level = new(src.Level)
	}
	return source, provider, sourceURL, level
}

func (s *Server) GetItemArt(ctx context.Context, req GetItemArtRequestObject) (GetItemArtResponseObject, error) {
	size := 0
	if req.Params.Size != nil {
		size = *req.Params.Size
		// The ceiling is the ladder's top rung: past it a request is
		// asking for an enlargement. The floor sits below the bottom
		// rung and rounds up onto it, which is why it is a number of its
		// own. The spec carries the same pair as schema bounds; this is
		// what a client that ignores them meets.
		if size < minArtSize || size > service.ArtSizeMax {
			return nil, refuse(http.StatusBadRequest, "invalid-request", fmt.Sprintf("size must be between %d and %d", minArtSize, service.ArtSizeMax))
		}
	}
	uc := userCtx(ctx)
	blob, err := s.svc.Reads.Art(ctx, uc, req.Pid, enumStr(req.Params.Role), size)
	if err != nil {
		return nil, err
	}
	// A thumbnail slot is not where an unscaled original belongs; see
	// maxUnscaledArtBytes. Before the validator, so a caller cannot
	// revalidate its way into the bytes this refuses.
	if artTooBigForSize(blob) {
		return nil, refuse(http.StatusNotFound, "not-found", "no thumbnail of that size for pid "+req.Pid)
	}
	// The validator is the source image hash scoped by the rung that
	// answered: same source, different rungs, different bytes. Scoping
	// it by the raw request instead would survive a change to the
	// ladder - the same URL would answer new bytes under the validator
	// the old ones were cached with, and a browser holding the old copy
	// would revalidate into a 304 and keep it indefinitely.
	etag := fmt.Sprintf("%q", fmt.Sprintf("%s-%d", blob.SourceHash, blob.Box))
	cacheControl, vary := artRevalidate, artVary
	if req.Params.V != nil && *req.Params.V != "" && *req.Params.V == blob.SourceHash {
		cacheControl = artImmutable
	}
	if req.Params.IfNoneMatch != nil && httpcache.ETagMatches(*req.Params.IfNoneMatch, etag) {
		// A 304 repeats the validator and the freshness the body would
		// have carried; without them the cached copy stays as stale as
		// it was and revalidates again on the next paint. It repeats the
		// provenance too: the validator addresses the bytes, and a cover
		// can be re-attributed without them changing, so a bare 304
		// would pin a caller to the old origin for as long as it held
		// the picture.
		h := GetItemArt304ResponseHeaders{
			ETag:         &etag,
			CacheControl: &cacheControl,
			Vary:         &vary,
		}
		if src := blob.Source; src.Attributed() {
			h.XArtSource, h.XArtProvider, h.XArtSourceUrl, h.XArtLevel = artHeaderValues(src)
		}
		return GetItemArt304Response{Headers: h}, nil
	}
	body := bytes.NewReader(blob.Bytes)
	length := int64(len(blob.Bytes))
	noSniff, csp := service.ArtNoSniff, service.ArtCSP
	headers := GetItemArt200ResponseHeaders{
		ETag:                  &etag,
		CacheControl:          &cacheControl,
		Vary:                  &vary,
		XContentTypeOptions:   &noSniff,
		ContentSecurityPolicy: &csp,
	}
	// The provenance of the bytes being served, for a consumer that has
	// only this response to read. WaxDeck's own clients take the same
	// four values off the JSON reads: a browser hands an `<img>` caller
	// no access to response headers, so this form cannot reach the web.
	if src := blob.Source; src.Attributed() {
		headers.XArtSource, headers.XArtProvider, headers.XArtSourceUrl, headers.XArtLevel = artHeaderValues(src)
	}
	// One variant per type the response declares; a stored format outside
	// the set (a provider-named oddball) falls to jpeg, which the
	// response documents.
	switch blob.MimeType {
	case "image/png":
		return GetItemArt200ImagepngResponse{Body: body, ContentLength: length, Headers: headers}, nil
	case "image/webp":
		return GetItemArt200ImagewebpResponse{Body: body, ContentLength: length, Headers: headers}, nil
	case "image/gif":
		return GetItemArt200ImagegifResponse{Body: body, ContentLength: length, Headers: headers}, nil
	case "image/bmp":
		return GetItemArt200ImagebmpResponse{Body: body, ContentLength: length, Headers: headers}, nil
	case "image/tiff":
		return GetItemArt200ImagetiffResponse{Body: body, ContentLength: length, Headers: headers}, nil
	case "image/avif":
		return GetItemArt200ImageavifResponse{Body: body, ContentLength: length, Headers: headers}, nil
	case "image/heic":
		return GetItemArt200ImageheicResponse{Body: body, ContentLength: length, Headers: headers}, nil
	default:
		return GetItemArt200ImagejpegResponse{Body: body, ContentLength: length, Headers: headers}, nil
	}
}

func (s *Server) GetItemArtRoles(ctx context.Context, req GetItemArtRolesRequestObject) (GetItemArtRolesResponseObject, error) {
	uc := userCtx(ctx)
	infos, err := s.svc.Reads.ItemArtRoles(ctx, uc, req.Pid)
	if err != nil {
		return nil, err
	}
	out := ArtRoles{
		Roles:     make([]ArtRoleInfo, 0, len(infos.Roles)),
		ArtSource: s.artSourceJSON(infos.ArtSource),
		ArtUrl:    artURL(req.Pid, infos.ArtHash),
	}
	for _, i := range infos.Roles {
		info := ArtRoleInfo{
			Role:       ArtRole(i.Role),
			Url:        roleArtURL(req.Pid, i.Role, i.SourceHash),
			Width:      new(i.Width),
			Height:     new(i.Height),
			Locked:     new(i.Locked),
			RoleLocked: new(i.RoleLocked),
		}
		info.LockSource, info.LockProvider, info.LockProviderName = s.lockHolderJSON(i.LockSource, i.LockProvider)
		if i.Format != "" {
			info.Format = new(i.Format)
		}
		if i.Source != "" {
			info.Source = new(i.Source)
		}
		info.Provider, info.ProviderName = s.providerJSON(i.Provider)
		if i.SourceURL != "" {
			info.SourceUrl = new(i.SourceURL)
		}
		if !i.UpdatedAt.IsZero() {
			info.UpdatedAt = new(i.UpdatedAt)
		}
		out.Roles = append(out.Roles, info)
	}
	return GetItemArtRoles200JSONResponse(out), nil
}

// providerJSON is a provider's id beside its name as a person reads it,
// both absent for none.
func (s *Server) providerJSON(id string) (provider, name *string) {
	if id == "" {
		return nil, nil
	}
	return new(id), new(s.svc.Enrichment.ProviderName(id))
}

// lockHolderJSON renders whose lock a field or a picture is under, nothing for
// one that is not locked.
func (s *Server) lockHolderJSON(source, provider string) (by, id, name *string) {
	if source == "" {
		return nil, nil, nil
	}
	id, name = s.providerJSON(provider)
	return new(source), id, name
}

// artSourceJSON renders a picture's provenance, or nothing when the
// store holds none. Absent is the signal a surface reads as "draw no
// mark"; an object with an empty source would ask every caller to make
// the same emptiness check twice.
func (s *Server) artSourceJSON(a service.ArtSourceDTO) *ArtSource {
	if !a.Attributed() {
		return nil
	}
	out := &ArtSource{Source: a.Source}
	out.Provider, out.ProviderName = s.providerJSON(a.Provider)
	if a.SourceURL != "" {
		out.SourceUrl = new(a.SourceURL)
	}
	if a.Level != "" {
		out.Level = new(a.Level)
	}
	if a.Derived {
		out.Derived = new(true)
	}
	if !a.UpdatedAt.IsZero() {
		out.UpdatedAt = new(a.UpdatedAt)
	}
	return out
}

func (s *Server) GetItemLyrics(ctx context.Context, req GetItemLyricsRequestObject) (GetItemLyricsResponseObject, error) {
	uc := userCtx(ctx)
	ly, err := s.svc.Reads.ItemLyrics(ctx, uc, req.Pid)
	if err != nil {
		return nil, err
	}
	out := Lyrics{Pid: ly.PID, Source: ly.Source}
	if ly.Provider != "" {
		out.Provider = new(ly.Provider)
	}
	if len(ly.Synced) > 0 {
		lines := make([]SyncedLine, 0, len(ly.Synced))
		for _, l := range ly.Synced {
			lines = append(lines, SyncedLine{TimeMs: l.TimeMS, Text: l.Text})
		}
		out.Synced = &lines
	}
	if ly.Unsynced != "" {
		out.Unsynced = new(ly.Unsynced)
	}
	return GetItemLyrics200JSONResponse(out), nil
}

// --- admin -----------------------------------------------------------------------

func (s *Server) RescanLibrary(ctx context.Context, req RescanLibraryRequestObject) (RescanLibraryResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	force := req.Body != nil && req.Body.Force != nil && *req.Body.Force
	job, err := s.svc.RescanFor(ctx, uc, force)
	if err != nil {
		if service.KindOf(err) == service.KindConflict {
			return nil, refuse(http.StatusConflict, "conflict", "a conflicting catalog job is already running")
		}
		return nil, err
	}
	return RescanLibrary202JSONResponse(jobJSON(job)), nil
}

func (s *Server) AnalyzeLibrary(ctx context.Context, _ AnalyzeLibraryRequestObject) (AnalyzeLibraryResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	job, err := s.svc.AnalyzeFor(ctx, uc)
	if err != nil {
		if service.KindOf(err) == service.KindConflict {
			// Narrower prose than the rescan twin's: analysis takes its
			// own scope lease, so the only thing it can collide with is
			// another analyze pass. Telling an administrator that some
			// unnamed catalog job is in the way would send them looking
			// at the scan.
			return nil, refuse(http.StatusConflict, "conflict", "the analyze pass is already running")
		}
		return nil, err
	}
	return AnalyzeLibrary202JSONResponse(jobJSON(job)), nil
}

func (s *Server) GetJob(ctx context.Context, req GetJobRequestObject) (GetJobResponseObject, error) {
	uc := userCtx(ctx)
	p, _ := principalFromContext(ctx)
	// Timeline-measurement jobs live in the bridge, not the catalog;
	// they answer here so one job surface covers both, and only to the
	// account whose queue they measure.
	if s.bridge != nil {
		if state, ok := s.bridge.TimelineJob(ctx, p.User.ID, req.Pid); ok {
			return GetJob200JSONResponse(Job{Pid: req.Pid, Kind: "timeline", State: state}), nil
		}
	}
	job, err := s.svc.Jobs.StatusFor(ctx, uc, req.Pid)
	if err != nil {
		return nil, err
	}
	return GetJob200JSONResponse(jobJSON(job)), nil
}

// CancelJob asks a catalog job to stop and answers it as it then stands;
// a refusal (another's, a job that runs to its end) is the service's. A
// timeline measurement answers its owner as getJob does, and runs to its
// end.
func (s *Server) CancelJob(ctx context.Context, req CancelJobRequestObject) (CancelJobResponseObject, error) {
	uc := userCtx(ctx)
	p, _ := principalFromContext(ctx)
	if s.bridge != nil {
		if state, ok := s.bridge.TimelineJob(ctx, p.User.ID, req.Pid); ok {
			if state == "queued" || state == "running" {
				return nil, refuseParams(http.StatusConflict, "conflict", "a timeline measurement runs to its end",
					map[string]string{"reason": "job-runs-to-end"})
			}
			return CancelJob200JSONResponse(Job{Pid: req.Pid, Kind: "timeline", State: state}), nil
		}
	}
	job, err := s.svc.Jobs.CancelFor(ctx, uc, req.Pid)
	if err != nil {
		return nil, err
	}
	return CancelJob200JSONResponse(jobJSON(job)), nil
}

// --- playback --------------------------------------------------------------------

func (s *Server) GetPlayInfo(ctx context.Context, req GetPlayInfoRequestObject) (GetPlayInfoResponseObject, error) {
	uc := userCtx(ctx)
	p, _ := principalFromContext(ctx)
	// Visibility gates the mint: an item outside the caller's libraries
	// must not yield a stream URL. The same read says whether the item is
	// a book, the one kind that can lay out in parts.
	book, err := s.svc.Grants.VisibleBook(ctx, uc, req.Pid)
	if err != nil {
		return nil, err
	}

	// A trim not saved yet: refused before anything else, and its source
	// stands in for the item's own on either path below.
	var preview *flow.Source
	if start, end := req.Params.TrimStartMs, req.Params.TrimEndMs; start != nil || end != nil {
		src, err := s.svc.Playback.SourceTrimmedTo(ctx, uc, req.Pid, service.TrimDTO{StartMS: derefInt64(start), EndMS: derefInt64(end)})
		if err != nil {
			return nil, err
		}
		preview = &src
	}

	// Multi-file books resolve one part per call, selected by the
	// book-timeline position.
	var positionMS int64
	if req.Params.PositionMs != nil {
		positionMS = *req.Params.PositionMs
	}
	var part service.PlayPart
	if book {
		if part, err = s.svc.Playback.ResolvePlayPart(ctx, uc, req.Pid, positionMS); err != nil {
			return nil, err
		}
	}

	maxKbps := 0
	if req.Params.MaxBitrateKbps != nil {
		maxKbps = *req.Params.MaxBitrateKbps
		if maxKbps < flow.MinStreamBitrateKbps || maxKbps > flow.MaxStreamBitrateKbps {
			return nil, refuse(http.StatusBadRequest, "invalid-request", fmt.Sprintf("maxBitrateKbps must be between %d and %d", flow.MinStreamBitrateKbps, flow.MaxStreamBitrateKbps))
		}
	}

	if !s.bridge.Up() {
		return s.directPlayInfo(ctx, uc, p, req.Pid, part, preview)
	}

	// Resolved at mint time: an explicit parameter, else the caller's
	// stored setting for the show or book, else the caller's default.
	boost := s.svc.Playback.EffectiveVoiceBoost(ctx, uc, req.Pid, req.Params.VoiceBoost, derefBool(req.Params.VoiceBoostDefault))

	// The position also cuts a stream that cannot be range-seeked, from
	// inside the resolved part; the bridge clamps it to the part's end. A
	// caller that plays HLS is handed such a stream as a presentation it
	// seeks itself instead, where the engine renders one.
	opts := flow.PlayOptions{
		Cred:           sessionCred(p),
		FilePID:        part.FilePID,
		VoiceBoost:     boost,
		MaxBitrateKbps: maxKbps,
		StartMS:        max(positionMS-part.StartMS, 0),
		HLS:            derefBool(req.Params.Hls),
		PlaysSpan:      true,
	}
	var info flow.PlayInfo
	if preview != nil {
		info, err = s.bridge.PlayInfoForSource(ctx, uc.ID, req.Pid, *preview, opts)
	} else {
		info, err = s.bridge.PlayInfoFor(ctx, uc.ID, req.Pid, opts)
	}
	if errors.Is(err, flow.ErrEngineDown) {
		return s.directPlayInfo(ctx, uc, p, req.Pid, part, preview)
	}
	if err != nil {
		if out, ok := s.enclosurePlayInfo(ctx, uc.ID, sessionCred(p), req.Pid, err); ok {
			return out, nil
		}
		return nil, err
	}
	out := GetPlayInfo200JSONResponse{
		Pid:        req.Pid,
		Url:        info.URL,
		MimeType:   info.MimeType,
		DurationMs: info.DurationMS,
		Seekable:   info.Seekable,
		ExpiresAt:  info.ExpiresAt,
	}
	if info.VoiceBoost {
		vb := true
		out.VoiceBoost = &vb
	}
	if info.AppliedBitrateKbps > 0 {
		out.AppliedBitrateKbps = &info.AppliedBitrateKbps
	}
	if info.StartOffsetMS > 0 {
		out.StartOffsetMs = &info.StartOffsetMS
	}
	if info.HasSpan {
		out.SpanStartMs, out.SpanEndMs = &info.SpanStartMS, &info.SpanEndMS
	}
	if part.MultiPart {
		out.PartIndex = &part.Index
		out.PartCount = &part.Count
		out.PartStartMs = &part.StartMS
	}
	return out, nil
}

// directPlayInfo mints the original bytes, ranged and untranscoded,
// through the same token-authenticated endpoint downloads use: what a
// server without the streaming engine always serves, and one whose
// engine is away serves until it answers. Span items ride whole with the
// window in the response, preview's where there is one; DSP (voice boost)
// is simply unavailable.
func (s *Server) directPlayInfo(ctx context.Context, uc *service.UserCtx, p *auth.Principal, pid string, part service.PlayPart, preview *flow.Source) (GetPlayInfoResponseObject, error) {
	if s.media == nil {
		return nil, errStreamingUnavailable
	}
	res, err := s.svc.Playback.DirectPlayInfo(ctx, uc, pid, part.FilePID)
	if err != nil {
		if out, ok := s.enclosurePlayInfo(ctx, uc.ID, sessionCred(p), pid, err); ok {
			return out, nil
		}
		return nil, err
	}
	if preview != nil {
		res.DurationMS, res.HasSpan = preview.DurationMS, preview.Trimmed
		res.SpanStartMS, res.SpanEndMS = preview.StartMS, preview.EndMS
	}
	token, exp := s.media.MintFor(auth.MediaClaims{
		User: p.User.ID, Cred: sessionCred(p), Purpose: auth.PurposeStream, PID: pid,
	}, 0)
	u := "/media/download?pid=" + url.QueryEscape(pid) +
		"&mt=" + url.QueryEscape(token) + "&id=" + url.QueryEscape(res.File.ETag)
	if part.FilePID != "" {
		u += "&f=" + url.QueryEscape(part.FilePID)
	}
	out := GetPlayInfo200JSONResponse{
		Pid:        pid,
		Url:        u,
		MimeType:   res.File.MimeType,
		DurationMs: res.DurationMS,
		Seekable:   true,
		ExpiresAt:  exp,
	}
	if res.HasSpan {
		out.SpanStartMs = &res.SpanStartMS
		out.SpanEndMs = &res.SpanEndMS
	}
	if part.MultiPart {
		out.PartIndex = &part.Index
		out.PartCount = &part.Count
		out.PartStartMs = &part.StartMS
	}
	return out, nil
}

func (s *Server) GetPlayState(ctx context.Context, req GetPlayStateRequestObject) (GetPlayStateResponseObject, error) {
	uc := userCtx(ctx)
	st, err := s.svc.Playback.PlayState(ctx, uc, req.Pid)
	if err != nil {
		return nil, err
	}
	return GetPlayState200JSONResponse(playStateJSON(st)), nil
}

// searchHitsJSON projects service search hits onto the wire shape, the
// entity summary every hit-shaped surface shares.
func searchHitsJSON(hits []service.SearchHit) []SearchHit {
	out := make([]SearchHit, 0, len(hits))
	for _, h := range hits {
		hit := SearchHit{Pid: h.PID, Kind: h.Kind, Title: h.Title, ArtUrl: artURL(h.PID, h.ArtHash)}
		if h.Subtitle != "" {
			hit.Subtitle = new(h.Subtitle)
		}
		if h.Exact {
			hit.Exact = new(true)
		}
		out = append(out, hit)
	}
	return out
}

func playStateJSON(st service.PlayState) PlayState {
	out := PlayState{
		Pid:        st.PID,
		PositionMs: st.PositionMS,
		Played:     st.Played,
		Finished:   st.Finished,
		PlayCount:  st.PlayCount,
		Starred:    st.Starred,
		Rating:     st.Rating,
	}
	if !st.LastPlayedAt.IsZero() {
		out.LastPlayedAt = &st.LastPlayedAt
	}
	if !st.UpdatedAt.IsZero() {
		out.UpdatedAt = &st.UpdatedAt
	}
	return out
}

func (s *Server) PutPlayState(ctx context.Context, req PutPlayStateRequestObject) (PutPlayStateResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody()
	}
	uc := userCtx(ctx)
	// A skipped replay is still a 204: the winning state is already in
	// the caller's event stream, so there is nothing to report.
	if _, err := s.svc.Playback.Checkpoint(ctx, uc, req.Pid, req.Body.PositionMs, req.Body.RecordedAt); err != nil {
		return nil, err
	}
	return PutPlayState204Response{}, nil
}

func (s *Server) ReportListens(ctx context.Context, req ReportListensRequestObject) (ReportListensResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody()
	}
	if len(req.Body.Sessions) == 0 {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "sessions must not be empty")
	}
	if len(req.Body.Sessions) > 500 {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "at most 500 sessions per report")
	}
	uc := userCtx(ctx)
	sessions := make([]service.ListenSession, 0, len(req.Body.Sessions))
	for _, in := range req.Body.Sessions {
		s := service.ListenSession{
			SessionID: in.SessionId,
			PID:       in.Pid,
			StartedAt: in.StartedAt,
			MsPlayed:  in.MsPlayed,
			SkippedMs: derefInt64(in.SkippedMs),
			Finished:  derefBool(in.Finished),
			Client:    deref(in.Client),
		}
		if in.Source != nil {
			s.Source = string(*in.Source)
		}
		sessions = append(sessions, s)
	}
	res, err := s.svc.Playback.IngestListens(ctx, uc, sessions)
	if err != nil {
		return nil, err
	}
	out := ListenIngestResult{Accepted: res.Accepted, Duplicates: res.Duplicates}
	if len(res.Rejected) > 0 {
		rej := make([]RejectedListen, 0, len(res.Rejected))
		for _, r := range res.Rejected {
			rej = append(rej, RejectedListen{SessionId: r.SessionID, Code: r.Code, Message: r.Message})
		}
		out.Rejected = &rej
	}
	return ReportListens200JSONResponse(out), nil
}

// --- DTO conversion ---------------------------------------------------------------

func pageJSON(p service.Page) ItemPage {
	out := ItemPage{Items: make([]ItemSummary, 0, len(p.Items))}
	for _, it := range p.Items {
		out.Items = append(out.Items, summaryJSON(it))
	}
	if p.Next != "" {
		out.NextCursor = new(p.Next)
	}
	return out
}

// artURL is the versioned URL of a pid's cover, nil when it has none.
func artURL(pid, hash string) *string {
	return roleArtURL(pid, "", hash)
}

// reviewCandidateArtURL is the versioned URL of the cover a review
// entry's candidate shows, nil when none is held.
func reviewCandidateArtURL(entryID, mbid, hash string) *string {
	if hash == "" {
		return nil
	}
	return new("/api/v1/review/queue/" + url.PathEscape(entryID) + "/candidates/" + url.PathEscape(mbid) +
		"/art?" + url.Values{"v": {hash}}.Encode())
}

// reviewEntryArtURL is the versioned URL of the picture a review entry's
// staged files carry, nil when none is held.
func reviewEntryArtURL(entryID, hash string) *string {
	if hash == "" {
		return nil
	}
	return new("/api/v1/review/queue/" + url.PathEscape(entryID) + "/art?" + url.Values{"v": {hash}}.Encode())
}

// roleArtURL is artURL for one artwork slot; the front is the default
// and goes unnamed.
func roleArtURL(pid, role, hash string) *string {
	if hash == "" {
		return nil
	}
	q := url.Values{"v": {hash}}
	if role != "" && role != string(Front) {
		q.Set("role", role)
	}
	return new("/api/v1/items/" + url.PathEscape(pid) + "/art?" + q.Encode())
}

func summaryJSON(it service.ItemSummary) ItemSummary {
	s := ItemSummary{
		Pid:        it.PID,
		MediaType:  MediaType(it.MediaType),
		Title:      it.Title,
		DurationMs: it.DurationMS,
		ArtUrl:     artURL(it.PID, it.ArtHash),
	}
	if it.Virtual || it.Trimmed {
		s.SpanStartMs, s.SpanEndMs = new(it.SpanStartMS), new(it.SpanEndMS)
	}
	if it.Artist != "" {
		s.Artist = new(it.Artist)
	}
	if it.Album != "" {
		s.Album = new(it.Album)
	}
	if it.ArtistPID != "" {
		s.ArtistPid = new(it.ArtistPID)
	}
	if it.AlbumPID != "" {
		s.AlbumPid = new(it.AlbumPID)
	}
	setOpt(&s.ShowPid, it.ShowPID)
	if it.AlbumArtist != "" {
		s.AlbumArtist = new(it.AlbumArtist)
	}
	if it.AlbumArtistPID != "" {
		s.AlbumArtistPid = new(it.AlbumArtistPID)
	}
	setOpt(&s.ArtistKey, it.ArtistKey)
	setOpt(&s.AlbumArtistKey, it.AlbumArtistKey)
	if it.TrackNo > 0 {
		s.TrackNumber = new(it.TrackNo)
	}
	if it.DiscNo > 0 {
		s.DiscNumber = new(it.DiscNo)
	}
	if it.SortKey != "" {
		s.SortKey = new(it.SortKey)
	}
	if it.ArtistSort != "" {
		s.ArtistSort = new(it.ArtistSort)
	}
	if it.ArtistSortKey != "" {
		s.ArtistSortKey = new(it.ArtistSortKey)
	}
	return s
}

func (s *Server) itemJSON(d service.ItemDetail) Item {
	it := Item{
		Pid:        d.PID,
		MediaType:  MediaType(d.MediaType),
		Title:      d.Title,
		DurationMs: d.DurationMS,
		ArtUrl:     artURL(d.PID, d.ArtHash),
	}
	if d.Virtual || d.Trimmed {
		it.SpanStartMs, it.SpanEndMs = new(d.SpanStartMS), new(d.SpanEndMS)
	}
	if d.Artist != "" {
		it.Artist = new(d.Artist)
	}
	if d.Album != "" {
		it.Album = new(d.Album)
	}
	if d.ArtistPID != "" {
		it.ArtistPid = new(d.ArtistPID)
	}
	if d.AlbumPID != "" {
		it.AlbumPid = new(d.AlbumPID)
	}
	setOpt(&it.ShowPid, d.ShowPID)
	if d.AlbumArtist != "" {
		it.AlbumArtist = new(d.AlbumArtist)
	}
	if d.AlbumArtistPID != "" {
		it.AlbumArtistPid = new(d.AlbumArtistPID)
	}
	setOpt(&it.ArtistKey, d.ArtistKey)
	setOpt(&it.AlbumArtistKey, d.AlbumArtistKey)
	if len(d.Genres) > 0 {
		it.Genres = &d.Genres
	}
	if d.Year != 0 {
		it.Year = new(d.Year)
	}
	if d.TrackNo != 0 {
		it.TrackNumber = new(d.TrackNo)
	}
	if d.DiscNo != 0 {
		it.DiscNumber = new(d.DiscNo)
	}
	if d.SortKey != "" {
		it.SortKey = new(d.SortKey)
	}
	if d.ArtistSort != "" {
		it.ArtistSort = new(d.ArtistSort)
	}
	if d.ArtistSortKey != "" {
		it.ArtistSortKey = new(d.ArtistSortKey)
	}
	if d.TrackTotal != 0 {
		it.TrackTotal = new(d.TrackTotal)
	}
	if d.DiscTotal != 0 {
		it.DiscTotal = new(d.DiscTotal)
	}
	if d.PartTotal != 0 {
		it.PartTotal = new(d.PartTotal)
	}
	if d.BPM != 0 {
		it.Bpm = new(d.BPM)
	}
	if d.Codec != "" {
		it.Codec = new(d.Codec)
	}
	if d.Container != "" {
		it.Container = new(d.Container)
	}
	if d.SampleRate != 0 {
		it.SampleRate = new(d.SampleRate)
	}
	if d.Bitrate != 0 {
		it.Bitrate = new(d.Bitrate)
	}
	if !d.AddedAt.IsZero() {
		it.AddedAt = &d.AddedAt
	}
	if d.Copies > 0 {
		it.Copies = new(d.Copies)
	}
	if d.MBID != "" {
		it.Mbid = new(d.MBID)
	}
	if d.ISRC != "" {
		it.Isrc = new(d.ISRC)
	}
	if d.Advisory != "" {
		it.Advisory = new(ItemAdvisory(d.Advisory))
	}
	it.ArtSource = s.artSourceJSON(d.ArtSource)
	return it
}

func jobJSON(j service.Job) Job {
	out := Job{Pid: j.PID, Kind: j.Kind, State: j.State, Cancelable: j.Cancelable, CancelRequested: j.CancelRequested}
	if j.Progress > 0 {
		out.Progress = new(j.Progress)
	}
	if j.Message != "" {
		out.Message = new(j.Message)
	}
	if j.Error != "" {
		out.Error = new(j.Error)
	}
	if !j.StartedAt.IsZero() {
		out.StartedAt = new(j.StartedAt)
	}
	if !j.FinishedAt.IsZero() {
		out.FinishedAt = new(j.FinishedAt)
	}
	if r := jobResultJSON(j); r != nil {
		out.Result = &r
	}
	if t := j.Target; t != nil {
		out.Target = &JobTarget{Type: t.Type, Pid: t.PID}
		if t.Name != "" {
			out.Target.Name = new(t.Name)
		}
	}
	return out
}

// jobResultJSON is a finished job's summary in the spec's words: an
// enrichment pass's is the status surface's last run, less its date.
func jobResultJSON(j service.Job) map[string]any {
	switch {
	case j.Scan != nil:
		out := scanTallyJSON(*j.Scan)
		if len(j.Scan.Runs) > 0 {
			runs := make([]map[string]any, 0, len(j.Scan.Runs))
			for _, r := range j.Scan.Runs {
				run := scanTallyJSON(r.ScanTallyDTO)
				run["libraryPid"] = r.LibraryPID
				if r.Library != "" {
					run["library"] = r.Library
				}
				runs = append(runs, run)
			}
			out["runs"] = runs
		}
		if len(j.Scan.RootsUnreachable) > 0 {
			out["rootsUnreachable"] = j.Scan.RootsUnreachable
		}
		return out
	case j.Analyze != nil:
		r := j.Analyze
		return map[string]any{
			"analyzed": r.Analyzed, "loudnessMeasured": r.LoudnessMeasured,
			"measureFailed": r.MeasureFailed, "skipped": r.Skipped, "errored": r.Errored,
			"fingerprintFallbacks": r.FingerprintFallbacks, "fingerprintPartialReads": r.FingerprintPartialReads,
		}
	case j.Organize != nil:
		r := j.Organize
		out := map[string]any{
			"moved": r.Moved, "skipped": r.Skipped, "held": r.Held,
			"errored": r.Errored, "sidecarsMoved": r.SidecarsMoved, "dirsPruned": r.DirsPruned,
		}
		// An undo lays out by no profile, nor a run over several libraries
		// each laid out by its own.
		if r.Profile != "" {
			out["profile"] = r.Profile
		}
		return out
	case j.Enrich != nil:
		raw, err := json.Marshal(enrichmentLastRun(j.Enrich))
		if err != nil {
			return nil
		}
		var out map[string]any
		if json.Unmarshal(raw, &out) != nil {
			return nil
		}
		return out
	case j.SetKind != nil:
		r := j.SetKind
		return map[string]any{
			"converted": nonNil(r.Converted), "absorbed": nonNilMap(r.Absorbed),
			"created": nonNil(r.Created), "writeBackFailures": narrowedWriteBackFailuresJSON(r.WriteBackFailures),
		}
	case j.RemoveRoot != nil:
		r := j.RemoveRoot
		return map[string]any{
			"filesDetached": r.FilesDetached, "itemsArchived": r.ItemsArchived, "trashRowsDropped": r.TrashRowsDropped,
		}
	case j.Unfold != nil:
		r := j.Unfold
		return map[string]any{"folds": r.Folds, "reread": r.Reread, "skipped": r.Skipped}
	}
	return nil
}

// nonNil is a list that encodes as [] rather than null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// nonNilMap is a map that encodes as {} rather than null.
func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// scanTallyJSON is a scan's counts in the spec's words, a whole scan's
// or one library's run.
func scanTallyJSON(r service.ScanTallyDTO) map[string]any {
	out := map[string]any{
		"filesSeen": r.FilesSeen, "audioFiles": r.AudioFiles, "created": r.Created,
		"updated": r.Updated, "sidecarsUpdated": r.SidecarsUpdated, "copies": r.Copies,
		"unchanged": r.Unchanged, "errored": r.Errored, "relinked": r.Relinked,
		"reread": r.Reread, "missing": r.Missing, "promoted": r.Promoted, "dropped": r.Dropped,
		"skipped": r.Skipped, "walkErrors": r.WalkErrors, "links": r.Links,
		"rootUnreachable": r.RootUnreachable, "subPathGone": r.SubPathGone,
		"missingHeld": r.MissingHeld,
	}
	if r.RootReason != "" {
		out["rootReason"] = r.RootReason
	}
	return out
}

// --- small helpers ----------------------------------------------------------------

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func derefBool(p *bool) bool { return p != nil && *p }

func derefFloat(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func derefInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// pageLimit validates an optional limit param against [1, max],
// defaulting when absent; the refusal states the bound it checked.
func pageLimit(p *int, def, max int) (int, error) {
	if p == nil {
		return def, nil
	}
	if *p < 1 || *p > max {
		return 0, refuse(http.StatusBadRequest, "invalid-request", fmt.Sprintf("limit must be between 1 and %d", max))
	}
	return *p, nil
}

// errStreamingUnavailable reports play-info without a configured
// WaxFlow bridge. It reaches clients as a structured 500.
var errStreamingUnavailable = &service.Error{
	Kind: service.KindInternal,
	Msg:  "streaming is not configured on this server",
}

// --- auth middleware ------------------------------------------------------------

type ctxKey int

const (
	ctxPrincipal ctxKey = iota
	ctxRemoteIP
	ctxClient
	// The raw header, unparsed: only the handful of handlers that
	// render HTML negotiate it, and they are strict-server methods with
	// no *http.Request to read it from themselves.
	ctxAcceptLanguage
	// What the request declared its body to be, for the one handler
	// that has to refuse an over-large one before reading it. Same
	// reason as the header above: a strict-server method is handed a
	// reader, never the request that carried it.
	ctxContentLength
)

// pageVaryPaths answer HTML whose words follow Accept-Language. Set
// here because their generated response types expose no header hook,
// and needed because not every answer is single-use: a server with no
// OIDC configured renders the same 200 for the same bare URL, with no
// Cache-Control to stop a shared cache handing it to the next reader in
// the wrong language. The share page sets its own.
var pageVaryPaths = map[string]bool{
	"/api/v1/auth/oidc/callback":       true,
	"/api/v1/scrobble/lastfm/callback": true,
}

// AuthMiddleware resolves the session (cookie or bearer) into the
// request context, rejects unauthenticated calls to secured
// operations, and demands CSRF proof for cookie-authenticated
// mutations. Whom a request's operation admits is the contract's, read
// by the pattern the request was routed by; a pattern the contract does
// not name is secured. Request metadata (source IP, user agent) rides
// the context for the login and device paths.
func (s *Server) AuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), ctxRemoteIP, s.trusted.clientIP(r))
		ctx = context.WithValue(ctx, ctxClient, clientHint(r))
		ctx = context.WithValue(ctx, ctxAcceptLanguage, r.Header.Get("Accept-Language"))
		ctx = context.WithValue(ctx, ctxContentLength, r.ContentLength)
		if pageVaryPaths[r.URL.Path] {
			w.Header().Set("Vary", "Accept-Language")
		}
		access := routeAccess()[r.Pattern]

		// Worker endpoints take the worker token and nothing else: they
		// ignore library visibility, so a user session must never open
		// them, and the worker token opens nothing else.
		if access == opWorker {
			if !s.workerAuthorized(r) {
				writeError(w, http.StatusUnauthorized, "unauthenticated", "a worker token is required")
				return
			}
			if !capRequestBody(w, r) {
				return
			}
			ctx = context.WithValue(ctx, ctxWorkerKey{}, true)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		// Try each presented credential in precedence order; a stale or
		// invalid bearer must not shadow a valid session cookie.
		var principal *auth.Principal
		for _, cand := range authCandidates(r) {
			p, err := s.sessions.Lookup(ctx, cand.token)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "internal", "session lookup failed")
				return
			}
			if p != nil {
				p.FromCookie = cand.fromCookie
				principal = p
				break
			}
		}
		if principal != nil {
			ctx = context.WithValue(ctx, ctxPrincipal, principal)
		} else if access != opPublic {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "no valid session or token was presented")
			return
		}

		// Cookie-borne credentials ride on every browser request, so a
		// mutation needs proof the SPA itself sent it: the session's CSRF
		// token echoed in a header, which a cross-site page cannot set.
		// Public operations are exempt.
		if principal != nil && principal.FromCookie && mutatingMethod(r.Method) && access != opPublic {
			if r.Header.Get(csrfHeader) != principal.Session.CSRFToken {
				writeError(w, http.StatusForbidden, "forbidden", "missing or wrong CSRF token")
				return
			}
		}
		if !capRequestBody(w, r) {
			return
		}
		boundChunkRead(w, r, s.chunkReadIdle)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func mutatingMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

type credential struct {
	token      string
	fromCookie bool
}

// authCandidates returns the credentials to try, in precedence order:
// the bearer token (native clients) first, then the session cookie
// (web). Returning both lets the caller fall through a stale bearer to
// a good cookie.
func authCandidates(r *http.Request) []credential {
	var out []credential
	// The Authorization scheme name is case-insensitive (RFC 7235 section 2.1),
	// so accept "Bearer", "bearer", "BEARER", and other casings.
	if h := r.Header.Get("Authorization"); len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		out = append(out, credential{token: h[7:]})
	}
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		out = append(out, credential{token: c.Value, fromCookie: true})
	}
	return out
}

// remoteIP is the connection's source address, and nothing else. What
// the limiter actually counts goes through TrustedProxies.clientIP,
// which starts here and only believes a forwarded header when this
// address is a hop the operator configured.
func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// clientHint is the compact client label stored with a session; see
// summarizeClient for what it does with a browser's user agent and why.
func clientHint(r *http.Request) string {
	return summarizeClient(r.Header.Get("User-Agent"))
}

func principalFromContext(ctx context.Context) (*auth.Principal, bool) {
	p, ok := ctx.Value(ctxPrincipal).(*auth.Principal)
	return p, ok
}

func remoteIPFromContext(ctx context.Context) string {
	ip, _ := ctx.Value(ctxRemoteIP).(string)
	return ip
}

// declaredBodyBytes is what the request said it was sending, or -1
// when it said nothing (a chunked body).
func declaredBodyBytes(ctx context.Context) int64 {
	n, ok := ctx.Value(ctxContentLength).(int64)
	if !ok {
		return -1
	}
	return n
}

func clientFromContext(ctx context.Context) string {
	c, _ := ctx.Value(ctxClient).(string)
	return c
}

// pageStringsFromContext is the words for a rendered HTML page, in the
// reader's language where the server has them. Only the page handlers
// call it: the JSON API answers developer English whatever the browser
// asked for, which is what keeps the backend out of translation.
func pageStringsFromContext(ctx context.Context) *pagetext.Strings {
	header, _ := ctx.Value(ctxAcceptLanguage).(string)
	return pagetext.For(pagetext.Negotiate(header))
}

// writeError writes the spec's Error schema; used by the API middleware and by
// the strict handler's request/response error hooks.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeErrorParams(w, status, code, message, nil)
}

// RequestErrorHandler adapts strict-server binding failures (bad params, bad
// bodies) to the structured Error schema.
func RequestErrorHandler(w http.ResponseWriter, _ *http.Request, err error) {
	writeError(w, http.StatusBadRequest, "invalid-request", requestFailure(err))
}

// requestFailure says what was wrong with a request the binder refused,
// by the field it was in: the binder's own text names Go types and the
// decoder, which nobody sending the request can act on.
func requestFailure(err error) string {
	var (
		format   *InvalidParamFormatError
		unmarsh  *UnmarshalingParamError
		required *RequiredParamError
		header   *RequiredHeaderError
		many     *TooManyValuesForParamError
		typ      *json.UnmarshalTypeError
		syntax   *json.SyntaxError
		tooBig   *http.MaxBytesError
	)
	switch {
	case errors.As(err, &format):
		return format.ParamName + " is not a valid value"
	case errors.As(err, &unmarsh):
		return unmarsh.ParamName + " is not a valid value"
	case errors.As(err, &required):
		return required.ParamName + " is required"
	case errors.As(err, &header):
		return "the " + header.ParamName + " header is required"
	case errors.As(err, &many):
		return many.ParamName + " may be given only once"
	case errors.As(err, &typ) && typ.Field != "":
		return typ.Field + " has the wrong type"
	case errors.As(err, &typ):
		return "the request body has the wrong shape"
	case errors.As(err, &tooBig):
		return bodyTooLarge(tooBig.Limit)
	case errors.As(err, &syntax), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "the request body is not valid JSON"
	}
	return "the request could not be read"
}

// ResponseErrorHandler reports handler-returned errors through
// responseError, a failure during a catalog hand-off as the hand-off (see
// handedOff), logged.
//
// An error that strikes once the answer is under way has no answer left
// to give: net/http refuses a second status, and the error's body would
// land inside the first one. That is a listener gone mid-body, or a
// streamed body that broke; a value that will not encode never gets this
// far, since the generated writers encode before they write. The
// connection is cut instead, so what arrived reads as broken rather than
// whole, and the failure is logged unless the request itself is over: its
// listener left, or the server is stopping. A handler that failed because
// its own request ended has nobody to answer either, and is no fault:
// torn down the same way, unlogged.
func (s *Server) ResponseErrorHandler(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil && errors.Is(err, context.Canceled) {
		panic(http.ErrAbortHandler)
	}
	if respwriter.Started(w) {
		if r.Context().Err() == nil {
			s.log.Warn("a response failed after it started", "path", r.URL.Path, "err", err)
		}
		panic(http.ErrAbortHandler)
	}
	if s.handedOff(err) {
		s.log.Warn("a request failed during catalog maintenance", "path", r.URL.Path, "err", err)
		err = maintenanceAnswer()
	}
	responseError(w, err)
}

// handedOff reports a failure the service could not class while the CLI
// holds the catalog: it is the hand-off too, answered as the maintenance by
// the strict handlers' writer, the socket's command frame, a bulk edit's
// part refusal and, through kindOf, the raw routes. A refusal is classed,
// so it keeps its answer.
func (s *Server) handedOff(err error) bool {
	var refusal *wireError
	return !errors.As(err, &refusal) && service.KindOf(err) == service.KindInternal && s.svc != nil && s.svc.Maintenance()
}

// kindOf is err's kind as a raw route answers it: handedOff's failures are
// the maintenance.
func (s *Server) kindOf(err error) service.ErrorKind {
	if s.handedOff(err) {
		return service.KindMaintenance
	}
	return service.KindOf(err)
}

func writeMaintenance(w http.ResponseWriter) {
	responseError(w, maintenanceAnswer())
}

// responseError writes err as answerTo answers it, Retry-After included.
func responseError(w http.ResponseWriter, err error) {
	answer := answerTo(err)
	if answer.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(answer.RetryAfter))
	}
	writeErrorParams(w, answer.Status, answer.Code, answer.Message, answer.Params)
}

// kindMessage returns the service error's own message when it carries
// one, else fallback. Only the service's Msg is surfaced, never a
// wrapped error's raw text, which may name internals: a catalog refusal's
// Msg is its own words with operation names and directories cut.
func kindMessage(err error, fallback string) string {
	var se *service.Error
	if errors.As(err, &se) && se.Msg != "" {
		return se.Msg
	}
	return fallback
}

// --- helpers ----------------------------------------------------------------------

// itemFilterOf maps the media-type and facet parameters the item listing
// and the discovery lists both take. Keyed on facet alone: an absent
// facetKey drills the dimension's unknown bucket rather than reading as
// no filter.
func itemFilterOf(mediaType *MediaType, facet *BrowseDimension, facetKey *string) service.ItemFilter {
	out := service.ItemFilter{}
	if mediaType != nil {
		out.MediaType = string(*mediaType)
	}
	if facet != nil {
		out.Facet, out.FacetKey = string(*facet), deref(facetKey)
	}
	return out
}
