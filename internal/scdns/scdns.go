// Package scdns keeps one DNS entry of this process in macOS's dynamic
// store: a resolver for every name that is asked before the other ones.
//
// macOS asks, of the resolvers that claim no domain, the one with the lowest
// order. A VPN app's is at about 100600 and the network's own at 200000, so
// setting the servers of the network services (networksetup) is not enough
// beside a VPN app that answers DNS. A resolver for a domain of its own
// ("ts.net", /etc/resolver) is still asked first for that domain.
//
// The entry is a temporary value: it goes when the process ends, however it
// ends. scutil(8) can't be used for it: it writes the order as text, which
// configd ignores, and the entry goes with scutil itself.
package scdns

import (
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"time"
)

// Entry is a resolver for every name.
type Entry struct {
	// Service names the entry, as a network service of its own.
	Service string
	// Iface is the interface the questions leave by. mDNSResponder tells
	// resolvers apart by servers and interface, and keeps the order of one
	// it knows: without an interface this one is taken for the network
	// service that has the same server.
	Iface  string
	Server netip.Addr
	Order  int
}

// ErrUnsupported: the system has no dynamic store this package can write.
var ErrUnsupported = errors.New("not supported on this system")

// store is the system's part. Calls come one at a time.
type store interface {
	// has reports whether the entry put last is there unchanged.
	has() (bool, error)
	put(e Entry) error
	drop(service string) error
}

// keeper makes the store hold what is wanted. The store is another process
// (configd), which may hang or start anew: a call waits for a limited time,
// and one that comes back late finds what is wanted by then, not what was
// wanted when it began.
type keeper struct {
	store store
	limit time.Duration

	mu      sync.Mutex
	want    *Entry
	waiting []chan result
	running bool

	have *Entry // of the goroutine that runs (work)
}

type result struct {
	put bool
	err error
}

func (k *keeper) set(want *Entry) error {
	k.mu.Lock()
	k.want = want
	k.mu.Unlock()
	_, err := k.sync()
	return err
}

// sync reports whether it had to put the entry.
func (k *keeper) sync() (bool, error) {
	ch := make(chan result, 1)
	k.mu.Lock()
	k.waiting = append(k.waiting, ch)
	if !k.running {
		k.running = true
		go k.work()
	}
	k.mu.Unlock()
	t := time.NewTimer(k.limit)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.put, r.err
	case <-t.C:
		return false, fmt.Errorf("the system's configuration store did not answer within %s", k.limit)
	}
}

func (k *keeper) work() {
	for {
		k.mu.Lock()
		waiting, want := k.waiting, k.want
		k.waiting = nil
		if len(waiting) == 0 {
			k.running = false
			k.mu.Unlock()
			return
		}
		k.mu.Unlock()
		put, err := k.apply(want)
		for _, ch := range waiting {
			ch <- result{put, err}
		}
	}
}

func (k *keeper) apply(want *Entry) (put bool, err error) {
	if want == nil {
		if k.have == nil {
			return false, nil
		}
		if err := k.store.drop(k.have.Service); err != nil {
			return false, err
		}
		k.have = nil
		return false, nil
	}
	if k.have != nil && *k.have == *want {
		if ok, err := k.store.has(); err == nil && ok {
			return false, nil
		}
	}
	if k.have != nil {
		// What can't be dropped shows in put.
		_ = k.store.drop(k.have.Service)
		k.have = nil
	}
	if err := k.store.put(*want); err != nil {
		return false, err
	}
	e := *want
	k.have = &e
	return true, nil
}

var process = &keeper{store: systemStore(), limit: 5 * time.Second}

// Set puts e in place of the entry there was. When it fails, e stays wanted,
// and Sync tries again.
func Set(e Entry) error { return process.set(&e) }

// Clear takes the entry away. No entry is no error.
func Clear() error { return process.set(nil) }

// Sync puts the entry again if the system lost it, and reports whether it did.
func Sync() (bool, error) { return process.sync() }
