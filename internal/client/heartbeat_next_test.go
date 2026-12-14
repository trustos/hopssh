package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// The server declares the beat's interval in each heartbeat answer, as "next"
// in seconds. Its clamp is [5 s, 75 s]: the top is the largest the server may
// declare (its MaxHeartbeatNext says why: two beats of it, with the jitter and
// the server's flush lag, stay inside the stale threshold).

// TestHeartbeatNextOf: what each value of "next" becomes, one by one.
func TestHeartbeatNextOf(t *testing.T) {
	cases := []struct {
		name string
		raw  string // the JSON of "next"; "" when the answer leaves it out
		want time.Duration
	}{
		{"absent", "", 60 * time.Second},
		{"null", "null", 60 * time.Second},
		{"not a number", `"soon"`, 60 * time.Second},
		{"a bool", `true`, 60 * time.Second},
		{"zero is raised to the floor", "0", 5 * time.Second},
		{"one is raised to the floor", "1", 5 * time.Second},
		{"four is raised to the floor", "4", 5 * time.Second},
		{"a negative value is the floor", "-3", 5 * time.Second},
		{"five", "5", 5 * time.Second},
		{"sixty", "60", 60 * time.Second},
		{"seventy-five", "75", 75 * time.Second},
		{"eighty is lowered to the ceiling", "80", 75 * time.Second},
		{"eighty-one is lowered to the ceiling", "81", 75 * time.Second},
		{"an hour is lowered to the ceiling", "3600", 75 * time.Second},
		{"a fraction", "7.5", 7500 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var raw json.RawMessage
			if tc.raw != "" {
				raw = json.RawMessage(tc.raw)
			}
			if got := heartbeatNextOf(raw); got != tc.want {
				t.Errorf("heartbeatNextOf(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

// TestHeartbeatNext_FromTheAnswer: sendHeartbeat sets the interval from the
// answer, and a value that is not a number costs nothing else in that answer.
func TestHeartbeatNext_FromTheAnswer(t *testing.T) {
	cases := []struct {
		name string
		next string // the "next" member of the answer; "" leaves it out
		want time.Duration
	}{
		{"absent", "", 60 * time.Second},
		{"not a number", `"next":"soon"`, 60 * time.Second},
		{"zero", `"next":0`, 5 * time.Second},
		{"one", `"next":1`, 5 * time.Second},
		{"four", `"next":4`, 5 * time.Second},
		{"five", `"next":5`, 5 * time.Second},
		{"eighty-one", `"next":81`, 75 * time.Second},
		{"an hour", `"next":3600`, 75 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// peerInfo sits in the same answer: it must still be applied.
			answer := `"peerInfo":{"10.42.1.5":{"name":"nas","status":"online"}}`
			if tc.next != "" {
				answer += "," + tc.next
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("{" + answer + "}"))
			}))
			defer srv.Close()
			inst := newHTTPTestInstance(t, srv.URL)
			if err := sendHeartbeat(inst); err != nil {
				t.Fatal(err)
			}
			if got := inst.heartbeatInterval(); got != tc.want {
				t.Errorf("interval %v, want %v", got, tc.want)
			}
			if _, ok := inst.peerInfoCache.Load("10.42.1.5"); !ok {
				t.Errorf("the answer's peerInfo was not applied")
			}
		})
	}
}

// TestHeartbeatNext_EachAnswerSetsIt: the interval follows the latest answer,
// so an answer without "next" brings the default back.
func TestHeartbeatNext_EachAnswerSetsIt(t *testing.T) {
	var mu sync.Mutex
	answer := `{"next":5}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	inst := newHTTPTestInstance(t, srv.URL)

	if err := sendHeartbeat(inst); err != nil {
		t.Fatal(err)
	}
	if got := inst.heartbeatInterval(); got != 5*time.Second {
		t.Fatalf("after next 5: interval %v, want 5s", got)
	}
	mu.Lock()
	answer = `{}`
	mu.Unlock()
	if err := sendHeartbeat(inst); err != nil {
		t.Fatal(err)
	}
	if got := inst.heartbeatInterval(); got != 60*time.Second {
		t.Errorf("after an answer without next: interval %v, want 60s", got)
	}
}

// TestHeartbeatNext_SecondBeatComesWhenTheAnswerSaysSo: the loop itself. A
// control plane that answers next 5 gets its second beat about 5 s after the
// first, not after the default 60 s. It fails on the old loop at the 15 s
// bound, and it does not wait the 60 s the old loop would.
func TestHeartbeatNext_SecondBeatComesWhenTheAnswerSaysSo(t *testing.T) {
	var mu sync.Mutex
	var beats []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		beats = append(beats, time.Now())
		mu.Unlock()
		_, _ = w.Write([]byte(`{"next":5}`))
	}))
	defer srv.Close()
	inst := newHTTPTestInstance(t, srv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runHeartbeat(ctx, inst)
	}()
	// The loop must stop before the instance directory and the server go away.
	defer func() {
		cancel()
		<-done
	}()

	deadline := time.Now().Add(15 * time.Second)
	for {
		mu.Lock()
		n := len(beats)
		var gap time.Duration
		if n >= 2 {
			gap = beats[1].Sub(beats[0])
		}
		mu.Unlock()
		if n >= 2 {
			// 5 s with the ±10 % jitter is at most 5.5 s; the rest is the POST.
			if gap > 7*time.Second {
				t.Fatalf("the second beat came %v after the first; the answer said next 5", gap)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no second beat within 15 s; the answer said next 5")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
