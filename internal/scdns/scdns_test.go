package scdns

import (
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeStore is a configd: entries by service, and the one this session put.
type fakeStore struct {
	mu      sync.Mutex
	entries map[string]Entry
	last    Entry
	puts    int
	failPut error
	block   chan struct{} // put waits for it, when not nil
	blocked chan struct{} // a put waits
}

func (f *fakeStore) has() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.entries[f.last.Service]
	return ok && e == f.last, nil
}

func (f *fakeStore) put(e Entry) error {
	f.mu.Lock()
	block := f.block
	f.block = nil
	f.mu.Unlock()
	if block != nil {
		close(f.blocked)
		<-block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failPut != nil {
		return f.failPut
	}
	f.entries[e.Service], f.last = e, e
	f.puts++
	return nil
}

func (f *fakeStore) drop(service string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.entries, service)
	return nil
}

func (f *fakeStore) now() (Entry, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.entries["svc"]
	return e, ok
}

func newFake() (*keeper, *fakeStore) {
	f := &fakeStore{entries: map[string]Entry{}}
	return &keeper{store: f, limit: 5 * time.Second}, f
}

func entry(iface, server string) *Entry {
	return &Entry{Service: "svc", Iface: iface, Server: netip.MustParseAddr(server), Order: 1}
}

func TestKeeper(t *testing.T) {
	k, f := newFake()
	if put, err := k.sync(); put || err != nil {
		t.Fatalf("nothing wanted: %v, %v", put, err)
	}
	a, b := entry("utun4", "10.42.1.2"), entry("utun5", "10.42.1.2")
	for i := 0; i < 2; i++ { // the second changes nothing
		if err := k.set(a); err != nil {
			t.Fatal(err)
		}
	}
	if e, ok := f.now(); !ok || e != *a || f.puts != 1 {
		t.Fatalf("%+v %v after %d puts", e, ok, f.puts)
	}

	// Lost (configd started anew), then changed by someone else.
	for _, spoil := range []func(){
		func() { delete(f.entries, "svc") },
		func() { f.entries["svc"] = *b },
	} {
		spoil()
		if put, err := k.sync(); !put || err != nil {
			t.Fatalf("not put again: %v, %v", put, err)
		}
		if e, _ := f.now(); e != *a {
			t.Fatalf("%+v", e)
		}
		if put, _ := k.sync(); put {
			t.Fatal("put again with nothing lost")
		}
	}

	// Another interface.
	if err := k.set(b); err != nil {
		t.Fatal(err)
	}
	if e, _ := f.now(); e != *b {
		t.Fatalf("%+v", e)
	}

	if err := k.set(nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.now(); ok {
		t.Error("still there")
	}
	if put, _ := k.sync(); put {
		t.Error("put after it was taken away")
	}
}

func TestKeeper_FailedPutIsTriedAgain(t *testing.T) {
	k, f := newFake()
	f.failPut = errors.New("no")
	a := entry("utun4", "10.42.1.2")
	if err := k.set(a); err == nil {
		t.Fatal("no error")
	}
	f.failPut = nil
	if put, err := k.sync(); !put || err != nil {
		t.Fatalf("%v, %v", put, err)
	}
}

// A configd that hangs: the caller goes on, and when it answers, what is
// there is what is wanted by then.
func TestKeeper_HangingStore(t *testing.T) {
	k, f := newFake()
	k.limit = 20 * time.Millisecond
	release := make(chan struct{})
	f.block, f.blocked = release, make(chan struct{})
	start := time.Now()
	if err := k.set(entry("utun4", "10.42.1.2")); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("a store that hangs: %v", err)
	}
	if err := k.set(nil); err == nil {
		t.Fatal("the removal can't have been done")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("waited %s", d)
	}
	<-f.blocked
	close(release)
	k.limit = 5 * time.Second
	if _, err := k.sync(); err != nil {
		t.Fatal(err)
	}
	if e, ok := f.now(); ok {
		t.Errorf("the entry came back after its removal: %+v", e)
	}
}

func TestKeeper_Concurrent(t *testing.T) {
	k, f := newFake()
	a := entry("utun4", "10.42.1.2")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				switch (i + j) % 3 {
				case 0:
					_ = k.set(a)
				case 1:
					_ = k.set(nil)
				default:
					_, _ = k.sync()
				}
			}
		}()
	}
	wg.Wait()
	if err := k.set(nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.now(); ok {
		t.Error("left behind")
	}
}
