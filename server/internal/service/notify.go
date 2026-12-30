package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/notify"
)

// Notification event scopes.
const (
	NotifyScopeServer = "server"
	NotifyScopeUser   = "user"
)

// NotifyEvent is one catalog entry: an event the server can emit.
type NotifyEvent struct {
	Name        string
	Scope       string
	Description string
}

// notifyEventCatalog is the server's event catalog, server scope
// first. The reserved "test" event never appears here: per-target
// tests bypass event selection by construction.
var notifyEventCatalog = []NotifyEvent{
	{Name: "join-requested", Scope: NotifyScopeServer,
		Description: "Somebody asked to join and is waiting for approval."},
	{Name: "backup-completed", Scope: NotifyScopeServer,
		Description: "A backup saved everything it was asked for."},
	{Name: "backup-failed", Scope: NotifyScopeServer,
		Description: "A backup failed, or could not take everything it was asked for."},
	{Name: "catalog-reset", Scope: NotifyScopeServer,
		Description: "An upgrade moved the catalog's schema and the server built a new catalog, so what only the catalog held is gone."},
	{Name: "episode-arrived", Scope: NotifyScopeUser,
		Description: "A subscribed show published a new episode."},
	{Name: "episode-downloaded", Scope: NotifyScopeUser,
		Description: "An episode you asked for finished downloading."},
	{Name: "feed-disabled", Scope: NotifyScopeUser,
		Description: "A subscribed feed kept failing and was disabled."},
	{Name: "subscription-failed", Scope: NotifyScopeUser,
		Description: "A podcast app syncing over gpodder asked for a feed that could not be subscribed."},
	{Name: "gpodder-device-removed", Scope: NotifyScopeUser,
		Description: "A podcast app's device was removed to make room for a new one; what it kept followed stays followed."},
	{Name: "review-ready", Scope: NotifyScopeUser,
		Description: "An upload or acquisition finished identification and waits in the review queue."},
	{Name: "import-completed", Scope: NotifyScopeUser,
		Description: "An upload or acquisition identified confidently enough to file itself, with no review."},
	{Name: "playlist-synced", Scope: NotifyScopeUser,
		Description: "A synced playlist pulled in changes from its source, or its syncing kept failing and was suspended."},
	{Name: "invite-used", Scope: NotifyScopeUser,
		Description: "Somebody joined with an invite you made."},
	{Name: "job-finished", Scope: NotifyScopeUser,
		Description: "A library job you started finished: a scan, an analysis, an enrichment or organize run, or emptying the trash."},
	{Name: "job-failed", Scope: NotifyScopeUser,
		Description: "A library job you started failed."},
	{Name: "tool-task-failed", Scope: NotifyScopeUser,
		Description: "A book merge or split, a CUE split, a URL download, a playlist sync or a file restore you started failed, or a merge or split stopped after its runs kept ending with the server."},
	{Name: "download-incomplete", Scope: NotifyScopeUser,
		Description: "A URL download you started finished without some of its videos."},
	{Name: "health-fix-finished", Scope: NotifyScopeUser,
		Description: "A health fix you started finished."},
	{Name: "cover-not-found", Scope: NotifyScopeUser,
		Description: "A match you approved got no cover: no source has one, or none answered in seven days."},
}

// NotifyEvents returns the event catalog.
func (l *Integrations) NotifyEvents() []NotifyEvent { return notifyEventCatalog }

func notifyEventByName(name string) (NotifyEvent, bool) {
	for _, e := range notifyEventCatalog {
		if e.Name == name {
			return e, true
		}
	}
	return NotifyEvent{}, false
}

func userScopeEventNames() []string {
	var out []string
	for _, e := range notifyEventCatalog {
		if e.Scope == NotifyScopeUser {
			out = append(out, e.Name)
		}
	}
	return out
}

// NotificationTarget is one delivery destination in the API shape.
// Config is the opened (plaintext) document, returned verbatim to the
// owner; it is sealed at rest.
type NotificationTarget struct {
	PID           string
	Kind          string
	Scope         string
	Label         string
	Config        json.RawMessage
	EnabledEvents []string
	// Muted pauses delivery without losing the configuration;
	// MinIntervalSeconds is the shortest gap between two deliveries, 0
	// pacing nothing. Per-target tests ignore both.
	Muted              bool
	MinIntervalSeconds int
	LastSuccessAt      time.Time
	LastError          string
	LastErrorAt        time.Time
	CreatedAt          time.Time
}

// NotificationTargetInput is the create and update shape.
type NotificationTargetInput struct {
	Kind          string
	Label         string
	Config        json.RawMessage
	EnabledEvents []string
	// Muted and MinIntervalSeconds are pointers because an update that
	// omits them keeps what the target holds. Label, config and events
	// are a documented whole-replace; these two are not, and a client
	// written before they existed would otherwise un-mute a destination
	// somebody silenced on purpose just by renaming it.
	Muted              *bool
	MinIntervalSeconds *int
}

// PushRegistration is one UnifiedPush endpoint in the legacy API
// shape: a compatibility view over a unifiedpush notification target.
type PushRegistration struct {
	PID       string
	Endpoint  string
	Label     string
	CreatedAt time.Time
}

// Notification delivery tuning.
const (
	notifyMaxAttempts   = 10
	notifyLeaseSeconds  = 60
	notifyHorizon       = 24 * time.Hour
	notifyBackoffCap    = 30 * time.Minute
	notifyLabelMax      = 100
	legacyNotifySetting = "notifications"
	// notifyTestEvent is the reserved per-target test. Never in the
	// catalog, never selectable, and exempt from mute and pacing: it is
	// how somebody checks a destination they have just silenced.
	notifyTestEvent = "test"
	// notifyMaxInterval caps a target's pacing at an hour. It bounds the
	// wait, not the backlog: a target fed faster than its interval still
	// queues faster than it drains, and the rows that cannot be reached
	// inside notifyHorizon are shed by the drain with a line in the log
	// rather than deleted quietly by the janitor.
	notifyMaxInterval = 3600
)

// notifyHTTP is the unguarded delivery client: server-scope targets
// (administrator-configured destinations), fixed-host and allowlisted
// kinds, and UnifiedPush endpoints (self-hosted LAN distributors are
// legitimate; delivery responses are never surfaced to any user).
var notifyHTTP = &http.Client{Timeout: 15 * time.Second}

// guardedNotifyKinds carry user-pointed URLs and ride the dial-guarded
// client for user-scope targets: ntfy, Gotify, generic webhooks, and
// Apprise. Pushover posts to its fixed host, Discord to an allowlist,
// and UnifiedPush is deliberately unguarded (the documented spec
// stance), so none of those appear here.
var guardedNotifyKinds = map[string]bool{
	notify.KindNtfy:    true,
	notify.KindGotify:  true,
	notify.KindWebhook: true,
	notify.KindApprise: true,
}

// guardedNotifyClient builds the dial-guarded delivery client once:
// private addresses refused unless the server allows LAN notification
// hosts.
func (l *Integrations) guardedNotifyClient() *http.Client {
	l.notifyGuardedOnce.Do(func() {
		l.notifyGuardedHTTP = &http.Client{Transport: guardedTransport(l.allowPrivateNotifyHosts), Timeout: 15 * time.Second}
	})
	return l.notifyGuardedHTTP
}

// notifyClientFor picks the delivery client for one target: user-scope
// targets of guarded kinds dial through the private-address guard,
// everything else through the plain client.
func (l *Integrations) notifyClientFor(t wdb.NotificationTarget) *http.Client {
	if t.Scope == NotifyScopeUser && guardedNotifyKinds[t.Kind] && !l.allowPrivateNotifyHosts {
		return l.guardedNotifyClient()
	}
	return notifyHTTP
}

// --- target CRUD ------------------------------------------------------------------

// ListServerNotificationTargets lists the server-scope targets.
func (l *Integrations) ListServerNotificationTargets(ctx context.Context) ([]NotificationTarget, error) {
	rows, err := l.db.ServerNotificationTargets(ctx)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	return l.notificationTargetDTOs(rows), nil
}

// ListMyNotificationTargets lists the caller's personal targets.
func (l *Integrations) ListMyNotificationTargets(ctx context.Context, uc *UserCtx) ([]NotificationTarget, error) {
	rows, err := l.db.UserNotificationTargets(ctx, uc.ID)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	return l.notificationTargetDTOs(rows), nil
}

// CreateServerNotificationTarget stores a server-scope target.
func (l *Integrations) CreateServerNotificationTarget(ctx context.Context, in NotificationTargetInput) (NotificationTarget, error) {
	row, err := l.buildNotificationTarget(ctx, in, NotifyScopeServer, "", false)
	if err != nil {
		return NotificationTarget{}, err
	}
	return l.insertNotificationTarget(ctx, row)
}

// CreateMyNotificationTarget stores a personal target for the caller.
func (l *Integrations) CreateMyNotificationTarget(ctx context.Context, uc *UserCtx, in NotificationTargetInput) (NotificationTarget, error) {
	row, err := l.buildNotificationTarget(ctx, in, NotifyScopeUser, uc.ID, uc.Admin)
	if err != nil {
		return NotificationTarget{}, err
	}
	return l.insertNotificationTarget(ctx, row)
}

func (l *Integrations) insertNotificationTarget(ctx context.Context, row wdb.NotificationTarget) (NotificationTarget, error) {
	if err := l.db.InsertNotificationTarget(ctx, row); err != nil {
		switch {
		case errors.Is(err, wdb.ErrConflict):
			return NotificationTarget{}, &Error{Kind: KindConflict, Msg: "notification target limit reached for this kind; remove one first"}
		case errors.Is(err, wdb.ErrExists):
			return NotificationTarget{}, &Error{Kind: KindConflict, Msg: "a target for this endpoint already exists"}
		}
		return NotificationTarget{}, &Error{Kind: KindInternal, Err: err}
	}
	return l.notificationTargetDTO(row), nil
}

// UpdateServerNotificationTarget replaces a server-scope target's
// label, config, and enabled events.
func (l *Integrations) UpdateServerNotificationTarget(ctx context.Context, apiPID string, in NotificationTargetInput) (NotificationTarget, error) {
	row, err := l.notificationTargetRow(ctx, apiPID)
	if err != nil {
		return NotificationTarget{}, err
	}
	if row.Scope != NotifyScopeServer {
		return NotificationTarget{}, errNotFound("no notification target " + apiPID)
	}
	return l.updateNotificationTarget(ctx, row, in, false)
}

// UpdateMyNotificationTarget replaces one of the caller's targets.
func (l *Integrations) UpdateMyNotificationTarget(ctx context.Context, uc *UserCtx, apiPID string, in NotificationTargetInput) (NotificationTarget, error) {
	row, err := l.notificationTargetRow(ctx, apiPID)
	if err != nil {
		return NotificationTarget{}, err
	}
	if row.Scope != NotifyScopeUser || row.UserID != uc.ID {
		return NotificationTarget{}, errNotFound("no notification target " + apiPID)
	}
	return l.updateNotificationTarget(ctx, row, in, uc.Admin)
}

func (l *Integrations) updateNotificationTarget(ctx context.Context, row wdb.NotificationTarget, in NotificationTargetInput, ownerIsAdmin bool) (NotificationTarget, error) {
	// The kind is fixed at creation; the input's kind rides along only
	// on create, so rebuild against the stored one.
	in.Kind = row.Kind
	built, err := l.buildNotificationTarget(ctx, in, row.Scope, row.UserID, ownerIsAdmin)
	if err != nil {
		return NotificationTarget{}, err
	}
	row.Label = built.Label
	row.SealedConfig = built.SealedConfig
	row.EnabledEvents = built.EnabledEvents
	row.DedupeKey = built.DedupeKey
	// Only where the request said so: an omitted field keeps the value
	// the target holds, so renaming a muted destination does not wake
	// it up.
	if in.Muted != nil {
		row.Muted = *in.Muted
	}
	if in.MinIntervalSeconds != nil {
		row.MinIntervalS = *in.MinIntervalSeconds
	}
	if err := l.db.UpdateNotificationTarget(ctx, row); err != nil {
		switch {
		case errors.Is(err, wdb.ErrExists):
			return NotificationTarget{}, &Error{Kind: KindConflict, Msg: "a target for this endpoint already exists"}
		case errors.Is(err, wdb.ErrNotFound):
			return NotificationTarget{}, errNotFound("no notification target " + PrefixNotifyTarget + "-" + row.ID)
		}
		return NotificationTarget{}, &Error{Kind: KindInternal, Err: err}
	}
	return l.notificationTargetDTO(row), nil
}

// DeleteServerNotificationTarget removes a server-scope target.
func (l *Integrations) DeleteServerNotificationTarget(ctx context.Context, apiPID string) error {
	row, err := l.notificationTargetRow(ctx, apiPID)
	if err != nil {
		return err
	}
	if row.Scope != NotifyScopeServer {
		return errNotFound("no notification target " + apiPID)
	}
	if err := l.db.DeleteServerNotificationTarget(ctx, row.ID); err != nil {
		if errors.Is(err, wdb.ErrNotFound) {
			return errNotFound("no notification target " + apiPID)
		}
		return &Error{Kind: KindInternal, Err: err}
	}
	return nil
}

// DeleteMyNotificationTarget removes one of the caller's targets.
func (l *Integrations) DeleteMyNotificationTarget(ctx context.Context, uc *UserCtx, apiPID string) error {
	prefix, pid, ok := parseAPIPID(apiPID)
	if !ok || prefix != PrefixNotifyTarget {
		return errNotFound("no notification target " + apiPID)
	}
	if err := l.db.DeleteUserNotificationTarget(ctx, uc.ID, string(pid)); err != nil {
		if errors.Is(err, wdb.ErrNotFound) {
			return errNotFound("no notification target " + apiPID)
		}
		return &Error{Kind: KindInternal, Err: err}
	}
	return nil
}

// TestServerNotificationTarget queues one test delivery to a
// server-scope target, bypassing event selection.
func (l *Integrations) TestServerNotificationTarget(ctx context.Context, apiPID string) error {
	row, err := l.notificationTargetRow(ctx, apiPID)
	if err != nil {
		return err
	}
	if row.Scope != NotifyScopeServer {
		return errNotFound("no notification target " + apiPID)
	}
	return l.enqueueNotifyTest(ctx, row.ID)
}

// TestMyNotificationTarget queues one test delivery to one of the
// caller's targets.
func (l *Integrations) TestMyNotificationTarget(ctx context.Context, uc *UserCtx, apiPID string) error {
	row, err := l.notificationTargetRow(ctx, apiPID)
	if err != nil {
		return err
	}
	if row.Scope != NotifyScopeUser || row.UserID != uc.ID {
		return errNotFound("no notification target " + apiPID)
	}
	return l.enqueueNotifyTest(ctx, row.ID)
}

func (l *Integrations) enqueueNotifyTest(ctx context.Context, targetID string) error {
	err := l.db.EnqueueNotify(ctx, wdb.NotifyRow{
		TargetID: targetID,
		Event:    notifyTestEvent,
		Title:    "WaxDeck test notification",
		Body:     "Delivery works. This is the per-target test.",
	}, time.Now().UnixNano())
	if err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	return nil
}

// notificationTargetRow resolves an API pid to its stored row.
func (l *Integrations) notificationTargetRow(ctx context.Context, apiPID string) (wdb.NotificationTarget, error) {
	prefix, pid, ok := parseAPIPID(apiPID)
	if !ok || prefix != PrefixNotifyTarget {
		return wdb.NotificationTarget{}, errNotFound("no notification target " + apiPID)
	}
	row, err := l.db.NotificationTargetByID(ctx, string(pid))
	if err != nil {
		if errors.Is(err, wdb.ErrNotFound) {
			return wdb.NotificationTarget{}, errNotFound("no notification target " + apiPID)
		}
		return wdb.NotificationTarget{}, &Error{Kind: KindInternal, Err: err}
	}
	return row, nil
}

// buildNotificationTarget validates and seals one target write. The
// scope rules: server targets take server-scope events; user targets
// take user-scope events, plus server-scope events when the owner is
// an administrator.
func (l *Integrations) buildNotificationTarget(ctx context.Context, in NotificationTargetInput, scope, ownerID string, ownerIsAdmin bool) (wdb.NotificationTarget, error) {
	provider, ok := notify.ByKind(in.Kind)
	if !ok {
		return wdb.NotificationTarget{}, errInvalid("unknown notification kind " + in.Kind)
	}
	if len(in.Label) > notifyLabelMax {
		return wdb.NotificationTarget{}, errInvalid("the label is too long")
	}
	if len(in.Config) == 0 {
		in.Config = json.RawMessage("{}")
	}
	normalized, userHost, err := provider.ValidateConfig(in.Config)
	if err != nil {
		return wdb.NotificationTarget{}, errInvalid(err.Error())
	}
	// Write-time courtesy check with the friendly message; the
	// dial-time guard on the delivery client is the boundary. Every
	// guarded kind names its host, so an empty one is a URL naming only
	// a port, which dials this machine.
	if scope == NotifyScopeUser && guardedNotifyKinds[in.Kind] &&
		!l.allowPrivateNotifyHosts && l.hostResolvesPrivate(ctx, userHost) {
		return wdb.NotificationTarget{}, errInvalid("the destination resolves to a private address; the server does not allow private notification hosts")
	}
	events, err := validateEnabledEvents(in.EnabledEvents, scope, ownerIsAdmin)
	if err != nil {
		return wdb.NotificationTarget{}, err
	}
	if in.MinIntervalSeconds != nil &&
		(*in.MinIntervalSeconds < 0 || *in.MinIntervalSeconds > notifyMaxInterval) {
		return wdb.NotificationTarget{}, errInvalid("minIntervalSeconds must be between 0 and 3600")
	}
	if l.sealer == nil {
		return wdb.NotificationTarget{}, &Error{Kind: KindInternal, Msg: "no sealing key is configured"}
	}
	sealed, err := l.sealer.Seal(normalized)
	if err != nil {
		return wdb.NotificationTarget{}, &Error{Kind: KindInternal, Err: err}
	}
	dedupe := ""
	if in.Kind == notify.KindUnifiedPush {
		endpoint, err := notify.UnifiedPushEndpoint(normalized)
		if err != nil {
			return wdb.NotificationTarget{}, &Error{Kind: KindInternal, Err: err}
		}
		dedupe = endpoint
	}
	eventsJSON, err := json.Marshal(events)
	if err != nil {
		return wdb.NotificationTarget{}, &Error{Kind: KindInternal, Err: err}
	}
	return wdb.NotificationTarget{
		ID:            ulid.Make().String(),
		Kind:          in.Kind,
		Scope:         scope,
		UserID:        ownerID,
		Label:         in.Label,
		SealedConfig:  sealed,
		EnabledEvents: string(eventsJSON),
		DedupeKey:     dedupe,
		Muted:         in.Muted != nil && *in.Muted,
		MinIntervalS:  intOr(in.MinIntervalSeconds, 0),
		CreatedAtNS:   time.Now().UnixNano(),
	}, nil
}

// validateEnabledEvents checks names against the catalog and the scope
// rules, deduplicating while preserving order.
func validateEnabledEvents(names []string, scope string, ownerIsAdmin bool) ([]string, error) {
	out := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		ev, ok := notifyEventByName(name)
		if !ok {
			return nil, errInvalid("unknown notification event " + name)
		}
		switch {
		case scope == NotifyScopeServer && ev.Scope != NotifyScopeServer:
			return nil, errInvalid(name + " is a user event; server-scope targets take server events only")
		case scope == NotifyScopeUser && ev.Scope == NotifyScopeServer && !ownerIsAdmin:
			return nil, errInvalid(name + " is a server event; only administrators may subscribe personal targets to it")
		}
		out = append(out, name)
	}
	return out, nil
}

func (l *Integrations) notificationTargetDTOs(rows []wdb.NotificationTarget) []NotificationTarget {
	out := make([]NotificationTarget, 0, len(rows))
	for _, r := range rows {
		out = append(out, l.notificationTargetDTO(r))
	}
	return out
}

// notificationTargetDTO opens the sealed config for the owner-facing
// shape. A config this server's key cannot open (a cross-host restore)
// renders as an empty document: the secret is genuinely lost, and
// saving the target again re-enters it.
func (l *Integrations) notificationTargetDTO(r wdb.NotificationTarget) NotificationTarget {
	config := json.RawMessage("{}")
	if l.sealer != nil {
		if pt, err := l.sealer.Open(r.SealedConfig); err == nil {
			config = json.RawMessage(pt)
		} else {
			l.log.Warn("notification target config cannot be opened with this key", "target", r.ID)
		}
	}
	var events []string
	if err := json.Unmarshal([]byte(r.EnabledEvents), &events); err != nil || events == nil {
		events = []string{}
	}
	out := NotificationTarget{
		PID:                PrefixNotifyTarget + "-" + r.ID,
		Kind:               r.Kind,
		Scope:              r.Scope,
		Label:              r.Label,
		Config:             config,
		EnabledEvents:      events,
		Muted:              r.Muted,
		MinIntervalSeconds: r.MinIntervalS,
		LastError:          r.LastError,
		CreatedAt:          time.Unix(0, r.CreatedAtNS).UTC(),
	}
	if r.LastSuccessNS > 0 {
		out.LastSuccessAt = time.Unix(0, r.LastSuccessNS).UTC()
	}
	if r.LastErrorNS > 0 {
		out.LastErrorAt = time.Unix(0, r.LastErrorNS).UTC()
	}
	return out
}

// --- emit paths -------------------------------------------------------------------

// NotifyOption adjusts one emit.
type NotifyOption func(*notifyOptions)

type notifyOptions struct {
	key       string
	targetPID string
	readFor   string
	once      bool
	outbound  bool
}

// NotifyKey folds the emit into each inbox's one unresolved row for key
// instead of adding a row.
func NotifyKey(key string) NotifyOption {
	return func(o *notifyOptions) { o.key = key }
}

// NotifyTarget names what a server-scope event is about.
func NotifyTarget(pid string) NotifyOption {
	return func(o *notifyOptions) { o.targetPID = pid }
}

// NotifyReadFor files the keyed row read for the account that did what
// the event reports, and leaves that account's standing row as read or
// unread as it is.
func NotifyReadFor(userID string) NotifyOption {
	return func(o *notifyOptions) { o.readFor = userID }
}

// notifyOnce files a user-scope emit only for an account whose inbox holds
// no row of the event naming its target yet, and delivers it only there:
// news of something that happens once, which a redone step may emit again.
func notifyOnce() NotifyOption {
	return func(o *notifyOptions) { o.once = true }
}

// notifyOutbound queues a server-scope emit to its targets and files no
// inbox row: for an event whose row is kept some other way.
func notifyOutbound() NotifyOption {
	return func(o *notifyOptions) { o.outbound = true }
}

func applyNotifyOptions(opts []NotifyOption) notifyOptions {
	var o notifyOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// EmitNotificationFor files one user-scope event in each named user's
// inbox and queues it to their targets, filtered per target by its
// enabled events. targetPID is what the event is about, when it names
// something. Failures log; emitting a notification never fails its
// caller.
//
// The inbox row is written whether or not the account has a target: a
// target is how news leaves the server, not where it is kept.
func (l *Integrations) EmitNotificationFor(ctx context.Context, event, title, body, targetPID string, userIDs []string, opts ...NotifyOption) {
	ev, ok := notifyEventByName(event)
	if !ok || ev.Scope != NotifyScopeUser {
		l.log.Warn("emit of unknown or non-user notification event", "event", event)
		return
	}
	o := applyNotifyOptions(opts)
	now := time.Now().UnixNano()
	for _, uid := range distinctIDs(userIDs) {
		if o.once && l.notificationFiled(ctx, uid, event, targetPID) {
			continue
		}
		l.recordNotification(ctx, uid, event, title, body, targetPID, now, o)
		l.deliverTo(ctx, uid, event, title, body, targetPID, now)
	}
}

// notificationFiled reports whether userID's inbox holds a row of event
// naming targetPID. A read that fails answers no, so the news is filed.
func (l *Integrations) notificationFiled(ctx context.Context, userID, event, targetPID string) bool {
	filed, err := l.db.NotificationFiled(ctx, userID, event, targetPID)
	if err != nil {
		l.log.Warn("reading whether a notification was filed", "event", event, "user", userID, "err", err)
	}
	return filed
}

// DeliverNotification queues one user-scope event to each named user's
// targets and nothing else: no inbox row, no sync marker. For an event
// whose inbox row is kept some other way.
func (l *Integrations) DeliverNotification(ctx context.Context, event, title, body, targetPID string, userIDs []string) {
	ev, ok := notifyEventByName(event)
	if !ok || ev.Scope != NotifyScopeUser {
		l.log.Warn("delivery of unknown or non-user notification event", "event", event)
		return
	}
	now := time.Now().UnixNano()
	for _, uid := range distinctIDs(userIDs) {
		l.deliverTo(ctx, uid, event, title, body, targetPID, now)
	}
}

func (l *Integrations) deliverTo(ctx context.Context, uid, event, title, body, targetPID string, now int64) {
	targets, err := l.db.UserNotificationTargets(ctx, uid)
	if err != nil {
		l.log.Warn("reading notification targets", "user", uid, "err", err)
		return
	}
	l.enqueueToEnabled(ctx, targets, event, title, body, targetPID, now)
}

// distinctIDs is ids in order, empties and repeats dropped.
func distinctIDs(ids []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// EmitServerNotification queues one server-scope event to the server
// targets plus admin-owned personal targets that opted in. The admin
// set is re-read at emit time, so a demoted administrator's targets
// deliver nothing.
func (l *Integrations) EmitServerNotification(ctx context.Context, event, title, body string, opts ...NotifyOption) {
	ev, ok := notifyEventByName(event)
	if !ok || ev.Scope != NotifyScopeServer {
		l.log.Warn("emit of unknown or non-server notification event", "event", event)
		return
	}
	o := applyNotifyOptions(opts)
	now := time.Now().UnixNano()
	if targets, err := l.db.ServerNotificationTargets(ctx); err != nil {
		l.log.Warn("reading server notification targets", "err", err)
	} else {
		l.enqueueToEnabled(ctx, targets, event, title, body, o.targetPID, now)
	}
	admins, err := l.db.EnabledAdminIDs(ctx)
	if err != nil {
		l.log.Warn("listing admins for server notification", "err", err)
		return
	}
	for _, uid := range admins {
		// The inbox is the administrator's own record of what the
		// server did, so it is written for every enabled admin whether
		// or not they configured a destination.
		if !o.outbound {
			l.recordNotification(ctx, uid, event, title, body, o.targetPID, now, o)
		}
		l.deliverTo(ctx, uid, event, title, body, o.targetPID, now)
	}
}

func (l *Integrations) enqueueToEnabled(ctx context.Context, targets []wdb.NotificationTarget, event, title, body, targetPID string, now int64) {
	for _, t := range targets {
		if !targetWantsEvent(t, event) {
			continue
		}
		if err := l.db.EnqueueNotify(ctx, wdb.NotifyRow{
			TargetID: t.ID, Event: event, Title: title, Body: body, TargetPID: targetPID,
		}, now); err != nil {
			l.log.Warn("queuing notification", "event", event, "target", t.ID, "err", err)
		}
	}
}

func intOr(v *int, fallback int) int {
	if v == nil {
		return fallback
	}
	return *v
}

func targetWantsEvent(t wdb.NotificationTarget, event string) bool {
	// Muted is a pause, not a deselection: the event list stays exactly
	// as it was, and the per-target test still goes through (it never
	// reaches here), which is how somebody checks a destination they
	// have just silenced.
	if t.Muted {
		return false
	}
	var events []string
	if err := json.Unmarshal([]byte(t.EnabledEvents), &events); err != nil {
		return false
	}
	return slices.Contains(events, event)
}

// notificationLink is where a delivery's news lives in the web app, or
// empty when the server has no public base or the event names nowhere.
//
// The paths are the client's own route table
// (`app/app/lib/src/shell/routes.dart`) written out a second time,
// because a Go server cannot read a Dart constant. A Dart test pins
// each one against WaxRoute, so a rename over there fails over here.
func (l *Integrations) notificationLink(event, targetPID string) string {
	if l.publicBase == "" {
		return ""
	}
	path := ""
	switch event {
	case "review-ready":
		path = "/review"
	case "join-requested", "invite-used":
		path = "/admin/people"
	case "backup-completed", "backup-failed":
		path = "/admin/backups"
	case "catalog-reset":
		path = "/admin/libraries"
	case "import-completed", "cover-not-found":
		if targetPID != "" {
			path = "/review/" + targetPID
		} else {
			path = "/review"
		}
	case "feed-disabled":
		if targetPID == "" {
			path = "/podcasts"
		} else {
			path = "/podcasts/" + targetPID
		}
	case "subscription-failed", "gpodder-device-removed":
		path = "/podcasts"
	case "episode-arrived":
		if targetPID == "" {
			path = "/podcasts"
		} else {
			path = "/podcasts/" + targetPID
		}
	case "episode-downloaded":
		if targetPID == "" {
			path = "/podcasts"
		} else {
			path = "/episodes/" + targetPID
		}
	case "playlist-synced":
		if targetPID == "" {
			path = "/playlists"
		} else {
			path = "/playlists/" + targetPID
		}
	case "job-finished", "job-failed", "tool-task-failed", "download-incomplete":
		path = "/tasks"
	case "health-fix-finished":
		path = "/admin/health"
	default:
		// Including the reserved test event: a test is about the
		// destination, not about anything in the library.
		return ""
	}
	return l.publicBase + path
}

// --- delivery ---------------------------------------------------------------------

// DrainNotifyOutbox delivers one queued notification; false when idle.
func (l *Integrations) DrainNotifyOutbox(ctx context.Context) bool {
	now := time.Now().UnixNano()
	row, err := l.db.LeaseNotify(ctx, now, int64(notifyLeaseSeconds)*int64(time.Second), notifyMaxAttempts)
	if err != nil {
		if !errors.Is(err, wdb.ErrNotFound) {
			l.log.Warn("leasing notification", "err", err)
		}
		return false
	}
	target, err := l.db.NotificationTargetByID(ctx, row.TargetID)
	if errors.Is(err, wdb.ErrNotFound) {
		// The target vanished since queuing; nothing to deliver to.
		if err := l.db.CompleteNotify(ctx, row.ID); err != nil {
			l.log.Warn("completing orphaned notification", "err", err)
		}
		return true
	}
	if err != nil {
		l.log.Warn("reading notification target", "err", err)
		return true
	}
	// Muted, re-checked here rather than trusted from enqueue time: a
	// destination backing off holds rows scheduled up to half an hour
	// out, and somebody who mutes it to make it stop must not have them
	// delivered anyway. The reserved test bypasses this, which is how a
	// silenced destination is checked.
	if target.Muted && row.Event != notifyTestEvent {
		if err := l.db.CompleteNotify(ctx, row.ID); err != nil {
			l.log.Warn("dropping notification for a muted target", "err", err)
		}
		return true
	}
	// Pacing, before anything is sent: a target inside its own minimum
	// interval has not failed at anything, so the row goes back on the
	// queue with a fresh lease rather than spending one of its ten
	// attempts on being patient. The reserved test event is exempt -
	// it is how somebody checks a destination they have just slowed
	// down. Still true, because the caller loops while there is work.
	if wait := pacingWait(target, row.Event, time.Now()); wait > 0 {
		ready := time.Now().Add(wait)
		// A row whose turn would come after the outbox horizon is shed
		// now and said so, rather than parked for the janitor to delete
		// without a word. Pacing is a delay, not a queue that grows
		// without bound: a target fed faster than its interval loses its
		// tail, and this is where that is decided and logged.
		if enqueued := time.Unix(0, row.EnqueuedAtNS); ready.After(enqueued.Add(notifyHorizon)) {
			l.log.Warn("shedding a notification a paced target cannot reach in time",
				"target", target.ID, "kind", target.Kind, "event", row.Event,
				"intervalSeconds", target.MinIntervalS)
			if err := l.db.DropNotify(ctx, row.ID); err != nil {
				l.log.Warn("dropping a shed notification", "err", err)
			}
			return true
		}
		if err := l.db.RequeueNotify(ctx, row.ID, ready.UnixNano()); err != nil {
			l.log.Warn("requeuing paced notification", "err", err)
		}
		return true
	}
	deliveryErr := l.deliverNotify(ctx, target, row)
	l.markNotifyHealth(ctx, target.ID, deliveryErr)
	switch {
	case deliveryErr == nil:
		if err := l.db.CompleteNotify(ctx, row.ID); err != nil {
			l.log.Warn("completing notification", "err", err)
		}
		// The pacing clock, which a test deliberately does not start: it
		// is exempt from the interval, so letting it stamp the clock
		// would park every real delivery for the length of one.
		if row.Event != notifyTestEvent {
			if err := l.db.MarkNotifyPaced(ctx, target.ID, time.Now().UnixNano()); err != nil {
				l.log.Warn("stamping the notification pacing clock", "err", err)
			}
		}
	case notify.IsPermanent(deliveryErr):
		// The destination said no; the same submission cannot succeed.
		l.log.Warn("notification rejected permanently", "target", target.ID, "kind", target.Kind, "err", deliveryErr)
		if err := l.db.DropNotify(ctx, row.ID); err != nil {
			l.log.Warn("dropping rejected notification", "err", err)
		}
	default:
		delay := queueRetryDelayCapped(row.Attempts, notifyBackoffCap)
		// A destination that named its own wait is obeyed when it asks
		// for longer than the ramp would have, and capped at the ramp's
		// own ceiling so a service asking for a day cannot park a row
		// past the outbox horizon that would prune it.
		if asked := notify.RetryAfterOf(deliveryErr); asked > delay {
			delay = min(asked, notifyBackoffCap)
		}
		retryAt := time.Now().Add(delay).UnixNano()
		if err := l.db.FailNotify(ctx, row.ID, deliveryErr.Error(), retryAt); err != nil {
			l.log.Warn("failing notification", "err", err)
		}
	}
	return true
}

// pacingWait is how long this delivery must hold off, or zero.
func pacingWait(t wdb.NotificationTarget, event string, now time.Time) time.Duration {
	if t.MinIntervalS <= 0 || event == notifyTestEvent || t.LastPacedNS == 0 {
		return 0
	}
	ready := time.Unix(0, t.LastPacedNS).Add(time.Duration(t.MinIntervalS) * time.Second)
	if wait := ready.Sub(now); wait > 0 {
		return wait
	}
	return 0
}

// deliverNotify opens the target's config and hands the message to its
// provider. The config is read at delivery time, so edits between
// enqueue and drain win.
func (l *Integrations) deliverNotify(ctx context.Context, target wdb.NotificationTarget, row wdb.NotifyRow) error {
	provider, ok := notify.ByKind(target.Kind)
	if !ok {
		return &notify.Permanent{Err: errors.New("unknown notification kind " + target.Kind)}
	}
	if l.sealer == nil {
		return &notify.Permanent{Err: errors.New("no sealing key is configured")}
	}
	config, err := l.sealer.Open(target.SealedConfig)
	if err != nil {
		return &notify.Permanent{Err: errors.New("sealed configuration cannot be opened with this server's key")}
	}
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return provider.Deliver(callCtx, l.notifyClientFor(target), config, notify.Message{
		Event:     row.Event,
		Title:     row.Title,
		Body:      row.Body,
		Timestamp: time.Now(),
		Link:      l.notificationLink(row.Event, row.TargetPID),
	})
}

// markNotifyHealth records a delivery outcome on the target so the
// settings surface can show why notifications are not arriving.
func (l *Integrations) markNotifyHealth(ctx context.Context, targetID string, deliveryErr error) {
	msg := ""
	if deliveryErr != nil {
		msg = clipHealthMessage(deliveryErr.Error())
	}
	if err := l.db.MarkNotifyTargetDelivery(ctx, targetID, deliveryErr == nil, msg, time.Now().UnixNano()); err != nil {
		l.log.Warn("marking notification delivery", "err", err)
	}
}

// clipHealthMessage bounds a delivery error for the health columns
// without splitting a multi-byte rune at the cut (a bare byte slice
// would store invalid UTF-8 that renders as a replacement character
// in the settings surface).
func clipHealthMessage(msg string) string {
	const max = 300
	if len(msg) <= max {
		return msg
	}
	msg = msg[:max]
	for i := 0; i < utf8.UTFMax-1 && len(msg) > 0; i++ {
		if r, size := utf8.DecodeLastRuneInString(msg); r != utf8.RuneError || size > 1 {
			break
		}
		msg = msg[:len(msg)-1]
	}
	return msg
}

// PruneNotifyOutbox drops stale or exhausted rows.
func (l *Integrations) PruneNotifyOutbox(ctx context.Context) {
	cutoff := time.Now().Add(-notifyHorizon).UnixNano()
	if n, err := l.db.PruneNotifyOutbox(ctx, cutoff, notifyMaxAttempts); err != nil {
		l.log.Warn("pruning notify outbox", "err", err)
	} else if n > 0 {
		l.log.Info("pruned notify outbox", "rows", n)
	}
}

// --- push-registration compatibility ----------------------------------------------

// PushRegistrations lists the caller's UnifiedPush registrations: the
// unifiedpush rows of the caller's targets, in the legacy shape.
func (l *Integrations) PushRegistrations(ctx context.Context, uc *UserCtx) ([]PushRegistration, error) {
	rows, err := l.db.UserNotificationTargets(ctx, uc.ID)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	out := make([]PushRegistration, 0, len(rows))
	for _, r := range rows {
		if r.Kind != notify.KindUnifiedPush {
			continue
		}
		out = append(out, PushRegistration{
			PID:       PrefixNotifyTarget + "-" + r.ID,
			Endpoint:  r.DedupeKey,
			Label:     r.Label,
			CreatedAt: time.Unix(0, r.CreatedAtNS).UTC(),
		})
	}
	return out, nil
}

// RegisterPushEndpoint stores a UnifiedPush endpoint for the caller as
// a unifiedpush target. A genuinely new endpoint starts enabled for
// every user-scope event (matching what unconditional push delivered
// before targets existed); a routine re-register refreshes endpoint
// and label only, preserving the event selection made in the targets
// surface.
func (l *Integrations) RegisterPushEndpoint(ctx context.Context, uc *UserCtx, endpoint, label string) (PushRegistration, bool, error) {
	raw, err := json.Marshal(map[string]string{"endpoint": endpoint})
	if err != nil {
		return PushRegistration{}, false, &Error{Kind: KindInternal, Err: err}
	}
	row, err := l.buildNotificationTarget(ctx, NotificationTargetInput{
		Kind:          notify.KindUnifiedPush,
		Label:         label,
		Config:        json.RawMessage(raw),
		EnabledEvents: userScopeEventNames(),
	}, NotifyScopeUser, uc.ID, uc.Admin)
	if err != nil {
		return PushRegistration{}, false, err
	}
	stored, created, err := l.db.UpsertUnifiedPushTarget(ctx, row)
	if err != nil {
		switch {
		case errors.Is(err, wdb.ErrConflict):
			return PushRegistration{}, false, &Error{Kind: KindConflict, Msg: "push registration limit reached; remove a stale registration first"}
		case errors.Is(err, wdb.ErrExists):
			// The upsert retries its update leg when a concurrent
			// registration wins the insert race, so this is nearly
			// unreachable; answer the honest conflict rather than a
			// 500 if it ever surfaces.
			return PushRegistration{}, false, &Error{Kind: KindConflict, Msg: "a registration for this endpoint already exists"}
		}
		return PushRegistration{}, false, &Error{Kind: KindInternal, Err: err}
	}
	return PushRegistration{
		PID:       PrefixNotifyTarget + "-" + stored.ID,
		Endpoint:  stored.DedupeKey,
		Label:     stored.Label,
		CreatedAt: time.Unix(0, stored.CreatedAtNS).UTC(),
	}, created, nil
}

// DeletePushRegistration removes one of the caller's registrations.
// The legacy surface reaches unifiedpush targets only.
func (l *Integrations) DeletePushRegistration(ctx context.Context, uc *UserCtx, apiRegPID string) error {
	row, err := l.notificationTargetRow(ctx, apiRegPID)
	if err != nil {
		// Keep the legacy surface's vocabulary.
		var e *Error
		if errors.As(err, &e) && e.Kind == KindNotFound {
			return errNotFound("no push registration " + apiRegPID)
		}
		return err
	}
	if row.Kind != notify.KindUnifiedPush || row.UserID != uc.ID {
		return errNotFound("no push registration " + apiRegPID)
	}
	if err := l.db.DeleteUserNotificationTarget(ctx, uc.ID, row.ID); err != nil {
		if errors.Is(err, wdb.ErrNotFound) {
			return errNotFound("no push registration " + apiRegPID)
		}
		return &Error{Kind: KindInternal, Err: err}
	}
	return nil
}

// DeleteAllPushRegistrations removes every UnifiedPush registration
// the caller holds (and only those; other target kinds are not part
// of the legacy surface).
func (l *Integrations) DeleteAllPushRegistrations(ctx context.Context, uc *UserCtx) error {
	if err := l.db.DeleteUserNotificationTargetsByKind(ctx, uc.ID, notify.KindUnifiedPush); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	return nil
}

// dropLegacyNotifySetting removes the retired settings-blob relay
// configuration; best-effort at open, harmless when absent.
func (l *Integrations) dropLegacyNotifySetting(ctx context.Context) {
	if err := l.db.SettingDelete(ctx, legacyNotifySetting); err != nil {
		l.log.Warn("dropping legacy notification setting", "err", err)
	}
}
