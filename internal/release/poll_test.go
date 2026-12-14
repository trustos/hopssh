package release

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

// transient is what a poll waits out. A look that answers 404 or 401 is not
// waited out: nothing changes for it.
func TestTransient(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"no answer", &netError{"GET", "x", errors.New("EOF")}, true},
		{"500", &statusError{"GET", "x", 500}, true},
		{"502", &statusError{"GET", "x", 502}, true},
		{"503", &statusError{"GET", "x", 503}, true},
		{"429", &statusError{"GET", "x", 429}, true},
		{"204 carries nothing", &statusError{"GET", "x", 204}, true},
		{"an offer of another release is asked again", &staleOffer{"hop-x", "v0.11.35", "v0.11.36"}, true},
		{"404", &statusError{"GET", "x", 404}, false},
		{"403", &statusError{"GET", "x", 403}, false},
		{"401", &statusError{"GET", "x", 401}, false},
		{"not a request error", errors.New("plain"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := transient(c.err); got != c.want {
				t.Errorf("transient = %v, want %v", got, c.want)
			}
		})
	}
}

// A look that fails with something that is not transient stops the step at
// once: pollRead asks once.
func TestPollStopsAtOnceOnAnAnswer(t *testing.T) {
	r := &releaser{cfg: Config{Poll: time.Millisecond, Out: io.Discard}, warned: map[string]bool{}}
	looks := 0
	_, err := pollRead(context.Background(), r, "the release v0.1.0", time.Now().Add(time.Minute), time.Minute,
		func(context.Context) (int, error) {
			looks++
			return 0, &statusError{"GET", "releases/tags/v0.1.0", 401}
		})
	if err == nil || looks != 1 {
		t.Fatalf("pollRead: %v after %d looks, want the answer at once", err, looks)
	}
}

// The client timeouts that a step's own deadline is set against: 60 s for the
// API and the JSON, 10 min for a download.
func TestClientTimeouts(t *testing.T) {
	if apiClient.Timeout != 60*time.Second {
		t.Errorf("the API client times out after %s, want 60s", apiClient.Timeout)
	}
	if downloadClient.Timeout != 10*time.Minute {
		t.Errorf("the download client times out after %s, want 10m", downloadClient.Timeout)
	}
}
