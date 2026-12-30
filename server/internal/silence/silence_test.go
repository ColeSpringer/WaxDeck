package silence

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A body that stops arriving is given up at the limit. One still arriving,
// and one nobody reads for longer than that, are not.
func TestOnlyASilentWaitIsCut(t *testing.T) {
	t.Parallel()
	const limit = 250 * time.Millisecond
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 10 {
			io.WriteString(w, "x")
			w.(http.Flusher).Flush()
			time.Sleep(limit / 5)
		}
		if r.URL.Path == "/stops" {
			<-release
		}
	}))
	defer srv.Close()
	defer close(release)
	errQuiet := errors.New("quiet")
	given := 0
	client := &http.Client{Transport: Transport{
		Base: http.DefaultTransport, Limit: func() time.Duration { return limit }, Err: errQuiet, OnRead: func() { given++ },
	}}
	for _, c := range []struct {
		path string
		want error
	}{{"/ends", nil}, {"/stops", errQuiet}} {
		resp, err := client.Get(srv.URL + c.path)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * limit)
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !errors.Is(err, c.want) || len(body) != 10 {
			t.Errorf("%s: %d bytes, %v; want all 10 and %v", c.path, len(body), err, c.want)
		}
	}
	if given != 1 {
		t.Errorf("OnRead ran %d times, want once", given)
	}
}
