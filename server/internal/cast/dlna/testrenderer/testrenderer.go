// Package testrenderer is an in-process fake DLNA MediaRenderer for
// tests, honest at the SOAP wire: real envelopes in, real envelopes and
// faults out, modeled on a plain AVTransport:1 renderer. Playback time
// is a mock clock stepped by the test, so item ends happen exactly when
// a test says so.
package testrenderer

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	svcAVTransport       = "urn:schemas-upnp-org:service:AVTransport:1"
	svcRenderingControl  = "urn:schemas-upnp-org:service:RenderingControl:1"
	svcConnectionManager = "urn:schemas-upnp-org:service:ConnectionManager:1"
)

// Action is one recorded SOAP call.
type Action struct {
	Service string
	Name    string
	Args    map[string]string
}

// Renderer is the fake device. All state sits behind one mutex; the
// httptest server calls in from its own goroutines.
type Renderer struct {
	srv       *httptest.Server
	closeOnce sync.Once

	mu           sync.Mutex
	state        string
	currentURI   string
	currentMeta  string
	nextURI      string
	nextMeta     string
	relMS        int64
	track        int
	volume       int
	gapless      bool
	durations    map[string]int64
	defaultDurMS int64
	// uriFault makes the next SetAVTransportURI answer a UPnP fault,
	// the way a renderer refusing a URL does.
	uriFaultCode int
	uriFaultDesc string
	// slowStart keeps a Play in TRANSITIONING until this many seeks were
	// refused, as a renderer still buffering refuses them.
	slowStart int
	// fetch makes the renderer pull each URI it is handed, which a real
	// one does before it can play anything. Off by default: most suites
	// set URIs that resolve nowhere, and the wait would be theirs to
	// pay for a byte nothing asserts on.
	fetch   bool
	sink    []string
	posHold *posHold
	// nameURI is how GetPositionInfo spells the URI that plays.
	nameURI func(string) string
	// noPosition makes GetPositionInfo answer NOT_IMPLEMENTED for the time.
	noPosition bool
	// playTakes is how long a Play holds the renderer in STOPPED.
	playTakes time.Duration
	// stopTakes is how long a Stop's answer comes after it.
	stopTakes time.Duration
	actions   []Action
	uris      []string
	metaByURI map[string]string
}

// Start serves a renderer for the test's lifetime.
func Start(t *testing.T) *Renderer {
	t.Helper()
	r := &Renderer{
		state:        "NO_MEDIA_PRESENT",
		volume:       50,
		defaultDurMS: 30_000,
		durations:    make(map[string]int64),
		metaByURI:    make(map[string]string),
		sink:         []string{"http-get:*:audio/mpeg:*", "http-get:*:audio/wav:*"},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/description.xml", r.serveDescription)
	mux.HandleFunc("/control/AVTransport", func(w http.ResponseWriter, req *http.Request) {
		r.serveControl(w, req, "AVTransport", svcAVTransport)
	})
	mux.HandleFunc("/control/RenderingControl", func(w http.ResponseWriter, req *http.Request) {
		r.serveControl(w, req, "RenderingControl", svcRenderingControl)
	})
	mux.HandleFunc("/control/ConnectionManager", func(w http.ResponseWriter, req *http.Request) {
		r.serveControl(w, req, "ConnectionManager", svcConnectionManager)
	})
	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.Kill)
	return r
}

// Location is the device description URL, what discovery would learn
// from an SSDP response.
func (r *Renderer) Location() string { return r.srv.URL + "/description.xml" }

// Kill shuts the HTTP server down, simulating the device vanishing.
// Safe to call more than once; Start registers it as cleanup.
func (r *Renderer) Kill() { r.closeOnce.Do(r.srv.Close) }

// EnableGaplessNext makes the renderer honor SetNextAVTransportURI by
// promoting the next URI itself when the current item ends, like the
// better renderers do.
func (r *Renderer) EnableGaplessNext() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gapless = true
}

// SetDuration overrides the playback length for one URI (default 30s).
func (r *Renderer) SetDuration(uri string, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.durations[uri] = d.Milliseconds()
}

// FetchMedia makes the renderer pull each URI it is set to, the way a
// device has to before it can play one. Tests that assert on what
// reached the server through a given address need it; the rest would
// only be waiting on hosts that do not exist.
func (r *Renderer) FetchMedia() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fetch = true
}

// ForceState puts the renderer in a transport state directly, for the
// tests that need a device already busy with something nothing here
// started.
func (r *Renderer) ForceState(state string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state = state
}

// PlayFromElsewhere has another control point load uri and start it at
// rel, over whatever the renderer held.
func (r *Renderer) PlayFromElsewhere(uri string, rel time.Duration) {
	r.PutFromElsewhere(uri, rel, "PLAYING")
}

// PutFromElsewhere is PlayFromElsewhere leaving the renderer in state.
func (r *Renderer) PutFromElsewhere(uri string, rel time.Duration, state string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.currentURI, r.currentMeta = uri, ""
	r.nextURI, r.nextMeta = "", ""
	r.relMS = rel.Milliseconds()
	r.state = state
}

// NameURIs changes how GetPositionInfo spells the URI that plays: some
// renderers answer an address of their own, and some nothing.
func (r *Renderer) NameURIs(spell func(uri string) string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nameURI = spell
}

// HidePosition makes the renderer answer no position, as the ones that do
// not implement it.
func (r *Renderer) HidePosition() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.noPosition = true
}

// PlayTakes has each Play answer after d, the renderer stopped meanwhile.
func (r *Renderer) PlayTakes(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.playTakes = d
}

// StopTakes has each Stop answer d after the renderer stopped.
func (r *Renderer) StopTakes(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopTakes = d
}

// FaultNextSetURI makes the next SetAVTransportURI answer a UPnP
// fault, which is how a renderer refuses a URL it cannot fetch.
func (r *Renderer) FaultNextSetURI(code int, desc string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.uriFaultCode, r.uriFaultDesc = code, desc
}

// StartSlowly makes each Play answer from TRANSITIONING until refusals
// seeks were refused there, which is how a renderer still opening its
// stream treats them.
func (r *Renderer) StartSlowly(refusals int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.slowStart = refusals
}

// posHold is one GetPositionInfo answer held back: reached closes once
// the position is read, and the answer goes out when release closes.
type posHold struct {
	reached chan struct{}
	release chan struct{}
}

// HoldNextPositionRead makes the next GetPositionInfo read the position
// and then wait for release before it answers: a poll that read the
// renderer before a command and reports after it. Release is safe to
// call more than once; a test registers it as cleanup, since Kill waits
// for the held answer.
func (r *Renderer) HoldNextPositionRead() (reached <-chan struct{}, release func()) {
	h := &posHold{reached: make(chan struct{}), release: make(chan struct{})}
	r.mu.Lock()
	r.posHold = h
	r.mu.Unlock()
	var once sync.Once
	return h.reached, func() { once.Do(func() { close(h.release) }) }
}

// SetSink replaces the protocolInfo entries GetProtocolInfo reports.
func (r *Renderer) SetSink(entries ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sink = append([]string(nil), entries...)
}

// Advance steps the mock playback clock. Position only moves through
// this call, and only while playing; reaching the item's duration
// stops the renderer, or promotes the next URI when gapless is on.
func (r *Renderer) Advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != "PLAYING" {
		return
	}
	r.relMS += d.Milliseconds()
	for {
		dur := r.durationLocked(r.currentURI)
		if r.relMS < dur {
			return
		}
		if r.gapless && r.nextURI != "" {
			r.relMS -= dur
			r.currentURI, r.currentMeta = r.nextURI, r.nextMeta
			r.nextURI, r.nextMeta = "", ""
			r.track++
			continue
		}
		r.state = "STOPPED"
		r.relMS = 0
		return
	}
}

// Actions returns every SOAP call received so far, in order.
func (r *Renderer) Actions() []Action {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Action(nil), r.actions...)
}

// URIsSet returns every CurrentURI from SetAVTransportURI, in order.
func (r *Renderer) URIsSet() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.uris...)
}

// MetadataFor returns the DIDL-Lite metadata last supplied for uri,
// through either the current or the next slot.
func (r *Renderer) MetadataFor(uri string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.metaByURI[uri]
}

// Position reports the playhead in the current item.
func (r *Renderer) Position() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Duration(r.relMS) * time.Millisecond
}

// TransportState reports the current transport state.
func (r *Renderer) TransportState() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

// Volume reports the current volume.
func (r *Renderer) Volume() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.volume
}

func (r *Renderer) durationLocked(uri string) int64 {
	if d, ok := r.durations[uri]; ok {
		return d
	}
	return r.defaultDurMS
}

// serveDescription answers with a real MediaRenderer device document:
// relative control URLs, three services, the shape a driver must
// resolve against the description URL.
func (r *Renderer) serveDescription(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", `text/xml; charset="utf-8"`)
	fmt.Fprint(w, `<?xml version="1.0" encoding="utf-8"?>
<root xmlns="urn:schemas-upnp-org:device-1-0">
<specVersion><major>1</major><minor>0</minor></specVersion>
<device>
<deviceType>urn:schemas-upnp-org:device:MediaRenderer:1</deviceType>
<friendlyName>Test Renderer</friendlyName>
<manufacturer>WaxDeck</manufacturer>
<modelName>testrenderer</modelName>
<UDN>uuid:waxdeck-test-renderer</UDN>
<serviceList>
<service>
<serviceType>urn:schemas-upnp-org:service:AVTransport:1</serviceType>
<serviceId>urn:upnp-org:serviceId:AVTransport</serviceId>
<controlURL>/control/AVTransport</controlURL>
<eventSubURL>/event/AVTransport</eventSubURL>
<SCPDURL>/scpd/AVTransport.xml</SCPDURL>
</service>
<service>
<serviceType>urn:schemas-upnp-org:service:RenderingControl:1</serviceType>
<serviceId>urn:upnp-org:serviceId:RenderingControl</serviceId>
<controlURL>/control/RenderingControl</controlURL>
<eventSubURL>/event/RenderingControl</eventSubURL>
<SCPDURL>/scpd/RenderingControl.xml</SCPDURL>
</service>
<service>
<serviceType>urn:schemas-upnp-org:service:ConnectionManager:1</serviceType>
<serviceId>urn:upnp-org:serviceId:ConnectionManager</serviceId>
<controlURL>/control/ConnectionManager</controlURL>
<eventSubURL>/event/ConnectionManager</eventSubURL>
<SCPDURL>/scpd/ConnectionManager.xml</SCPDURL>
</service>
</serviceList>
</device>
</root>`)
}

// serveControl handles one SOAP request for a service: parse the
// envelope, record the action, dispatch, answer with a response or
// fault envelope like a real device would.
func (r *Renderer) serveControl(w http.ResponseWriter, req *http.Request, service, serviceType string) {
	body, err := io.ReadAll(io.LimitReader(req.Body, 1<<20))
	if err != nil {
		http.Error(w, "read failed", http.StatusBadRequest)
		return
	}
	action := actionFromHeader(req.Header.Get("SOAPACTION"))
	args, err := parseActionArgs(body, action)
	if err != nil || action == "" {
		writeFault(w, 402, "Invalid Args")
		return
	}
	r.mu.Lock()
	r.actions = append(r.actions, Action{Service: service, Name: action, Args: args})
	r.mu.Unlock()

	if action == "Play" {
		r.mu.Lock()
		wait := r.playTakes
		r.mu.Unlock()
		time.Sleep(wait)
	}
	out, code, desc := r.dispatch(service, action, args)
	if action == "Stop" {
		r.mu.Lock()
		wait := r.stopTakes
		r.mu.Unlock()
		time.Sleep(wait)
	}
	if action == "GetPositionInfo" {
		r.mu.Lock()
		h := r.posHold
		r.posHold = nil
		r.mu.Unlock()
		if h != nil {
			close(h.reached)
			<-h.release
		}
	}
	if code != 0 {
		writeFault(w, code, desc)
		return
	}
	// After the state change and before the answer, which is the order
	// a renderer works in: it opens the URI it was handed, and only
	// then has anything to say about playing it.
	if action == "SetAVTransportURI" {
		r.mu.Lock()
		fetch, uri := r.fetch, r.currentURI
		r.mu.Unlock()
		if fetch && uri != "" {
			client := &http.Client{Timeout: 2 * time.Second}
			if resp, err := client.Get(uri); err == nil {
				resp.Body.Close()
			}
		}
	}
	writeResponse(w, serviceType, action, out)
}

// dispatch runs one action against renderer state. A nonzero code is a
// UPnP fault.
func (r *Renderer) dispatch(service, action string, args map[string]string) (out [][2]string, code int, desc string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch service + "#" + action {
	case "AVTransport#SetAVTransportURI":
		if r.uriFaultCode != 0 {
			code, desc := r.uriFaultCode, r.uriFaultDesc
			r.uriFaultCode, r.uriFaultDesc = 0, ""
			return nil, code, desc
		}
		uri := args["CurrentURI"]
		r.currentURI, r.currentMeta = uri, args["CurrentURIMetaData"]
		r.nextURI, r.nextMeta = "", ""
		r.relMS = 0
		r.track = 1
		r.state = "STOPPED"
		r.uris = append(r.uris, uri)
		r.metaByURI[uri] = args["CurrentURIMetaData"]
		return nil, 0, ""
	case "AVTransport#SetNextAVTransportURI":
		r.nextURI, r.nextMeta = args["NextURI"], args["NextURIMetaData"]
		r.metaByURI[r.nextURI] = r.nextMeta
		return nil, 0, ""
	case "AVTransport#Play":
		if r.currentURI == "" {
			return nil, 701, "Transition not available"
		}
		r.state = "PLAYING"
		if r.slowStart > 0 {
			r.state = "TRANSITIONING"
		}
		return nil, 0, ""
	case "AVTransport#Pause":
		if r.state == "PLAYING" {
			r.state = "PAUSED_PLAYBACK"
		}
		return nil, 0, ""
	case "AVTransport#Stop":
		r.state = "STOPPED"
		r.relMS = 0
		return nil, 0, ""
	case "AVTransport#Seek":
		if args["Unit"] != "REL_TIME" {
			return nil, 710, "Seek mode not supported"
		}
		ms, ok := parseHMS(args["Target"])
		if !ok {
			return nil, 711, "Illegal seek target"
		}
		switch r.state {
		case "STOPPED", "NO_MEDIA_PRESENT":
			return nil, 701, "Transition not available"
		case "TRANSITIONING":
			if r.slowStart--; r.slowStart <= 0 {
				r.state = "PLAYING"
			}
			return nil, 701, "Transition not available"
		}
		r.relMS = ms
		return nil, 0, ""
	case "AVTransport#GetPositionInfo":
		named := r.currentURI
		if r.nameURI != nil {
			named = r.nameURI(named)
		}
		rel := formatHMS(r.relMS)
		if r.noPosition {
			rel = "NOT_IMPLEMENTED"
		}
		return [][2]string{
			{"Track", strconv.Itoa(r.track)},
			{"TrackDuration", formatHMS(r.durationLocked(r.currentURI))},
			{"TrackMetaData", r.currentMeta},
			{"TrackURI", named},
			{"RelTime", rel},
			{"AbsTime", "NOT_IMPLEMENTED"},
			{"RelCount", "2147483647"},
			{"AbsCount", "2147483647"},
		}, 0, ""
	case "AVTransport#GetTransportInfo":
		return [][2]string{
			{"CurrentTransportState", r.state},
			{"CurrentTransportStatus", "OK"},
			{"CurrentSpeed", "1"},
		}, 0, ""
	case "RenderingControl#SetVolume":
		v, err := strconv.Atoi(args["DesiredVolume"])
		if err != nil || v < 0 || v > 100 {
			return nil, 402, "Invalid Args"
		}
		r.volume = v
		return nil, 0, ""
	case "RenderingControl#GetVolume":
		return [][2]string{{"CurrentVolume", strconv.Itoa(r.volume)}}, 0, ""
	case "ConnectionManager#GetProtocolInfo":
		return [][2]string{
			{"Source", ""},
			{"Sink", strings.Join(r.sink, ",")},
		}, 0, ""
	}
	return nil, 401, "Invalid Action"
}

// actionFromHeader extracts the action name from a SOAPACTION header,
// quoted urn#Action per spec.
func actionFromHeader(h string) string {
	h = strings.Trim(strings.TrimSpace(h), `"`)
	if i := strings.LastIndexByte(h, '#'); i >= 0 {
		return h[i+1:]
	}
	return ""
}

// parseActionArgs walks the request envelope to the element named
// action and collects its child elements as name to text pairs.
func parseActionArgs(body []byte, action string) (map[string]string, error) {
	dec := xml.NewDecoder(strings.NewReader(string(body)))
	args := make(map[string]string)
	inAction := false
	var name string
	var text strings.Builder
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return args, nil
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == action {
				inAction = true
				continue
			}
			if inAction {
				name = t.Name.Local
				text.Reset()
			}
		case xml.CharData:
			if inAction && name != "" {
				text.Write(t)
			}
		case xml.EndElement:
			if t.Name.Local == action {
				inAction = false
				continue
			}
			if inAction && t.Name.Local == name {
				args[name] = text.String()
				name = ""
			}
		}
	}
}

func writeResponse(w http.ResponseWriter, serviceType, action string, args [][2]string) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>`)
	b.WriteString(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body>`)
	fmt.Fprintf(&b, `<u:%sResponse xmlns:u="%s">`, action, serviceType)
	for _, a := range args {
		fmt.Fprintf(&b, "<%s>%s</%s>", a[0], escape(a[1]), a[0])
	}
	fmt.Fprintf(&b, `</u:%sResponse></s:Body></s:Envelope>`, action)
	w.Header().Set("Content-Type", `text/xml; charset="utf-8"`)
	fmt.Fprint(w, b.String())
}

// writeFault answers like a real device: HTTP 500 with a SOAP fault
// wrapping a UPnPError detail.
func writeFault(w http.ResponseWriter, code int, desc string) {
	w.Header().Set("Content-Type", `text/xml; charset="utf-8"`)
	w.WriteHeader(http.StatusInternalServerError)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body>
<s:Fault><faultcode>s:Client</faultcode><faultstring>UPnPError</faultstring>
<detail><UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>%d</errorCode><errorDescription>%s</errorDescription></UPnPError></detail>
</s:Fault></s:Body></s:Envelope>`, code, escape(desc))
}

func escape(s string) string {
	var b strings.Builder
	if err := xml.EscapeText(&b, []byte(s)); err != nil {
		return ""
	}
	return b.String()
}

// formatHMS renders milliseconds in the UPnP H+:MM:SS form.
func formatHMS(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	s := ms / 1000
	return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
}

// parseHMS parses the UPnP H+:MM:SS form into milliseconds.
func parseHMS(v string) (int64, bool) {
	parts := strings.Split(strings.TrimSpace(v), ":")
	if len(parts) != 3 {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	sec := parts[2]
	var fracMS int64
	if i := strings.IndexByte(sec, '.'); i >= 0 {
		frac := sec[i+1:] + "000"
		f, err := strconv.Atoi(frac[:3])
		if err != nil {
			return 0, false
		}
		fracMS = int64(f)
		sec = sec[:i]
	}
	s, err3 := strconv.Atoi(sec)
	if err1 != nil || err2 != nil || err3 != nil || h < 0 || m < 0 || s < 0 {
		return 0, false
	}
	return (int64(h)*3600+int64(m)*60+int64(s))*1000 + fracMS, true
}
