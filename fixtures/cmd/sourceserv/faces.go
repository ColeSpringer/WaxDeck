package main

import (
	"cmp"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/colespringer/waxdeck/fixtures"
)

// Under /faces this source is a second custom enrichment provider, one that
// serves artist pictures and nothing else. It answers only artists named
// "Portrait ...", so no other artist on the stack reads any differently for
// it: a picture for most, nothing for a "Portrait Nobody" and a failure for a
// "Portrait Outage".
const (
	facesPrefix = "Portrait "
	facesNobody = "Portrait Nobody"
	facesOutage = "Portrait Outage"
)

// facesSeed picks the colours of the one picture it hands out.
const facesSeed = 11

func serveFaces(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/faces/capabilities":
		writeJSON(w, map[string]any{"name": "stubfaces", "capabilities": []string{"artist-front"}})
	case r.URL.Path == "/faces/enrich" && r.Method == http.MethodPost:
		var req struct {
			Type   string `json:"type"`
			Artist string `json:"artist"`
			Title  string `json:"title"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// The catalog names an artist target in `artist`.
		name := cmp.Or(req.Artist, req.Title)
		switch {
		case req.Type != "artist" || !strings.HasPrefix(name, facesPrefix),
			strings.HasPrefix(name, facesNobody):
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(name, facesOutage):
			http.Error(w, "the portrait source is out", http.StatusInternalServerError)
		default:
			png, err := fixtures.RasterCover(facesSeed)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			writeJSON(w, map[string]any{"art": map[string]any{
				"front": map[string]any{"data": png, "mediaType": "image/png"},
			}})
		}
	default:
		http.NotFound(w, r)
	}
}
