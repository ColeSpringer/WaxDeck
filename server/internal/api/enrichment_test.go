package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// Every counter the service carries goes out under its own camelCase name,
// including one a later WaxBin adds.
func TestEnrichmentLastRunNamesEveryCounter(t *testing.T) {
	t.Parallel()
	var dto service.EnrichmentLastRunDTO
	dv := reflect.ValueOf(&dto).Elem()
	want := map[string]float64{}
	for i := range dv.NumField() {
		if f := dv.Field(i); f.Kind() == reflect.Int {
			f.SetInt(int64(i + 1))
			name := dv.Type().Field(i).Name
			want[lowerCamel(name)] = float64(i + 1)
		}
	}
	dto.Stalled = []string{"lyrics"}
	raw, err := json.Marshal(enrichmentLastRun(&dto))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if stalled, _ := got["stalled"].([]any); len(stalled) != 1 || stalled[0] != "lyrics" {
		t.Errorf("stalled = %v, want [lyrics]", got["stalled"])
	}
	if len(got) != len(want)+1 {
		t.Errorf("last run carries %d keys, want %d: %s", len(got), len(want)+1, raw)
	}
	for key, n := range want {
		if got[key] != n {
			t.Errorf("%s = %v, want %v", key, got[key], n)
		}
	}
}

// lowerCamel is a Go field name's JSON spelling: its leading initialism
// lowered whole, a plural's s with it (IDsHeld is idsHeld).
func lowerCamel(name string) string {
	n := 1
	for n < len(name) && name[n] >= 'A' && name[n] <= 'Z' {
		n++
	}
	if n > 1 && n < len(name) && name[n] != 's' {
		n--
	}
	return strings.ToLower(name[:n]) + name[n:]
}
