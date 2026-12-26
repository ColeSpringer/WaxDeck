package flow

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// What a stand-in for the engine shares with the engine: neither passes over
// what it has no name for.

// masterParams are the parameters the engine signs an HLS master by.
var masterParams = map[string]bool{
	"src": true, "tl": true, "format": true, "bitrate": true, "bitrates": true,
	"hev2": true, "bits": true, "rate": true, "ch": true, "gain": true,
	"dynamics": true, "segDur": true, "from": true, "to": true,
}

// readKnown reads a request into v, and answers one that says more than v has
// fields for as the engine does.
func readKnown(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		refuseUnknown(w, err.Error())
		return false
	}
	return true
}

// readSign reads a signing of an HLS master.
func readSign(w http.ResponseWriter, r *http.Request, req *itemSign) bool {
	if !readKnown(w, r, req) {
		return false
	}
	for name := range req.Params {
		if !masterParams[name] {
			refuseUnknown(w, "unknown parameter "+name)
			return false
		}
	}
	return true
}

func refuseUnknown(w http.ResponseWriter, what string) {
	w.WriteHeader(http.StatusBadRequest)
	fmt.Fprintf(w, `{"schemaVersion":1,"code":"invalid-request","error":%q}`, what)
}
