package connect

import (
	"context"
	"crypto/rand"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/colespringer/waxdeck/server/internal/db"
)

// Endpoint is the registry's public view of one controllable output.
type Endpoint struct {
	ID            string
	Kind          string
	Name          string
	OwnerUserID   string
	Shared        bool
	Online        bool
	VolumeControl bool
	RateControl   bool
}

// Endpoint kinds.
const (
	KindClient  = "client"
	KindCast    = "cast"
	KindDLNA    = "dlna"
	KindJukebox = "jukebox"
)

// clientEndpoint is one registered connection of a first-party client:
// controllable over its WebSocket, visible only to its owner. The
// endpoint is alive while any of its connections is.
type clientEndpoint struct {
	meta Endpoint
	link *ClientLink
}

// deviceEndpoint is a server-driven output. Discovery keeps metadata
// fresh; the session manager dials a driver on demand.
type deviceEndpoint struct {
	meta      Endpoint
	deviceKey string
	dial      DialFunc
	lastSeen  time.Time
}

// Registry tracks every endpoint. Device endpoints persist their
// identity through the db so a rediscovered device keeps its pid.
type Registry struct {
	store *db.DB
	now   func() time.Time

	mu sync.Mutex
	// clients holds each client endpoint's connections, the one it answers
	// to last: the tabs of a browser share an endpoint, and so do a phone's
	// new connection and the dead one not yet given up.
	clients map[string][]clientEndpoint
	devices map[string]*deviceEndpoint // endpoint id -> device
}

// NewRegistry builds an empty registry over the endpoint table.
func NewRegistry(store *db.DB, now func() time.Time) *Registry {
	if now == nil {
		now = time.Now
	}
	return &Registry{
		store:   store,
		now:     now,
		clients: make(map[string][]clientEndpoint),
		devices: make(map[string]*deviceEndpoint),
	}
}

// RestorePersisted loads known device endpoints from the store as
// offline entries, so a restart lists them immediately (offline,
// undialable) instead of hiding them until the next discovery sweep
// re-announces. Discovery upserts replace these with live entries.
func (r *Registry) RestorePersisted(ctx context.Context) error {
	rows, err := r.store.ListPlayerEndpoints(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, row := range rows {
		if _, live := r.devices[row.ID]; live {
			continue
		}
		r.devices[row.ID] = &deviceEndpoint{
			meta: Endpoint{
				ID:     row.ID,
				Kind:   row.Kind,
				Name:   row.Name,
				Shared: row.Shared,
				Online: false,
				// The capability flags every shipped device kind
				// carries; a live announce refreshes them.
				VolumeControl: true,
				RateControl:   false,
			},
			deviceKey: row.DeviceKey,
		}
	}
	return nil
}

// clientEndpointID derives a stable endpoint id from the device
// session id, so the same signed-in device keeps its endpoint identity
// across reconnects without another table.
func clientEndpointID(sessionID string) string {
	if rest, ok := strings.CutPrefix(sessionID, "se-"); ok {
		return "pe-" + rest
	}
	return "pe-" + sessionID
}

// newEndpointID mints a fresh endpoint pid for discovered devices.
func newEndpointID() string {
	return "pe-" + ulid.MustNew(ulid.Timestamp(time.Now()), rand.Reader).String()
}

// RegisterClient adds (or refreshes) the calling connection as a
// controllable client endpoint and returns its endpoint id. There is one
// endpoint per signed-in device, and it answers to the connection
// registered last, unless held says the one it answers to has playback of
// its own: then the new one waits behind it.
func (r *Registry) RegisterClient(link *ClientLink, name string, volumeControl, rateControl, held bool) Endpoint {
	id := clientEndpointID(link.SessionID)
	if name == "" {
		name = link.DeviceName
	}
	if name == "" {
		name = "Client"
	}
	meta := Endpoint{
		ID:            id,
		Kind:          KindClient,
		Name:          name,
		OwnerUserID:   link.UserID,
		Shared:        false,
		Online:        true,
		VolumeControl: volumeControl,
		RateControl:   rateControl,
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	conns := r.clients[id]
	if at := indexOfLink(conns, link); at >= 0 {
		conns[at].meta = meta
		return meta
	}
	at := len(conns)
	if held && at > 0 {
		at--
	}
	r.clients[id] = slices.Insert(conns, at, clientEndpoint{meta: meta, link: link})
	return meta
}

// AnswerThrough makes a registered connection the one its endpoint
// answers to.
func (r *Registry) AnswerThrough(link *ClientLink) {
	id := clientEndpointID(link.SessionID)
	r.mu.Lock()
	defer r.mu.Unlock()
	conns := r.clients[id]
	if at := indexOfLink(conns, link); at >= 0 && at < len(conns)-1 {
		c := conns[at]
		r.clients[id] = append(slices.Delete(conns, at, at+1), c)
	}
}

// UnregisterClient removes the connection from its endpoint, which goes
// with the last one.
func (r *Registry) UnregisterClient(link *ClientLink) {
	id := clientEndpointID(link.SessionID)
	r.mu.Lock()
	defer r.mu.Unlock()
	conns := r.clients[id]
	at := indexOfLink(conns, link)
	switch {
	case at < 0:
	case len(conns) == 1:
		delete(r.clients, id)
	default:
		r.clients[id] = slices.Delete(conns, at, at+1)
	}
}

// others are the connections that share link's endpoint.
func (r *Registry) others(link *ClientLink) []*ClientLink {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*ClientLink
	for _, c := range r.clients[clientEndpointID(link.SessionID)] {
		if c.link != link {
			out = append(out, c.link)
		}
	}
	return out
}

func indexOfLink(conns []clientEndpoint, link *ClientLink) int {
	return slices.IndexFunc(conns, func(c clientEndpoint) bool { return c.link == link })
}

// answering is the connection a client endpoint answers to. The caller
// holds r.mu.
func (r *Registry) answering(endpointID string) (clientEndpoint, bool) {
	conns := r.clients[endpointID]
	if len(conns) == 0 {
		return clientEndpoint{}, false
	}
	return conns[len(conns)-1], true
}

// UpsertDevice records a discovered device endpoint and returns its
// stable endpoint metadata. deviceKey is the device's own durable
// identity (cast device id, DLNA UDN, the jukebox output name).
func (r *Registry) UpsertDevice(ctx context.Context, kind, deviceKey, name, address string, volumeControl, rateControl bool, dial DialFunc) (Endpoint, error) {
	now := r.now()
	row, err := r.store.UpsertPlayerEndpoint(ctx, db.PlayerEndpointRow{
		ID:          newEndpointID(),
		Kind:        kind,
		DeviceKey:   deviceKey,
		Name:        name,
		Address:     address,
		Shared:      true,
		LastSeenNS:  now.UnixNano(),
		CreatedAtNS: now.UnixNano(),
	})
	if err != nil {
		return Endpoint{}, err
	}
	meta := Endpoint{
		ID:            row.ID,
		Kind:          kind,
		Name:          name,
		Shared:        true,
		Online:        true,
		VolumeControl: volumeControl,
		RateControl:   rateControl,
	}
	r.mu.Lock()
	r.devices[row.ID] = &deviceEndpoint{meta: meta, deviceKey: deviceKey, dial: dial, lastSeen: now}
	r.mu.Unlock()
	return meta, nil
}

// MarkDeviceOffline flips a device endpoint offline without forgetting
// it; the next discovery sweep brings it back.
func (r *Registry) MarkDeviceOffline(endpointID string) {
	r.mu.Lock()
	if d, ok := r.devices[endpointID]; ok {
		d.meta.Online = false
	}
	r.mu.Unlock()
}

// Visible returns the endpoints the user may see and control: their
// own client endpoints plus every shared device endpoint, devices
// first, then by name.
func (r *Registry) Visible(userID string) []Endpoint {
	r.mu.Lock()
	out := make([]Endpoint, 0, len(r.devices)+len(r.clients))
	for _, d := range r.devices {
		out = append(out, d.meta)
	}
	for id := range r.clients {
		if c, ok := r.answering(id); ok && c.meta.OwnerUserID == userID {
			out = append(out, c.meta)
		}
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		di, dj := out[i].Kind != KindClient, out[j].Kind != KindClient
		if di != dj {
			return di
		}
		if !strings.EqualFold(out[i].Name, out[j].Name) {
			return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Lookup returns endpoint metadata when the user may see it. The
// second result distinguishes "absent" from "not yours".
func (r *Registry) Lookup(userID, endpointID string) (Endpoint, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if d, ok := r.devices[endpointID]; ok {
		return d.meta, true
	}
	if c, ok := r.answering(endpointID); ok && c.meta.OwnerUserID == userID {
		return c.meta, true
	}
	return Endpoint{}, false
}

// link returns the connection a client endpoint answers to.
func (r *Registry) link(endpointID string) (*ClientLink, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.answering(endpointID)
	return c.link, ok
}

// dialer returns the DialFunc behind an online device endpoint. A
// restored-but-undiscovered endpoint has no dial yet and reads as
// offline.
func (r *Registry) dialer(endpointID string) (DialFunc, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.devices[endpointID]
	if !ok || !d.meta.Online || d.dial == nil {
		return nil, false
	}
	return d.dial, true
}
