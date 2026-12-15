package client

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"
)

// serverSet tracks the HTTP servers serving the agent API — one per
// mesh instance (bound to that mesh's Nebula listener) plus an
// optional unscoped OS-stack listener for enrollment-less debug runs.
//
// Each instance entry owns its own *http.Server so cert-renewal
// restarts (which shut down and replace the listener) don't affect
// other instances.
type serverSet struct {
	mu      sync.Mutex
	servers map[string]*instanceServer // keyed by enrollment name
	bare    *http.Server               // un-scoped debug listener (rare)
}

// instanceServer holds per-instance HTTP state. mu protects srv for
// replace-on-Nebula-restart.
type instanceServer struct {
	mu  sync.Mutex
	srv *http.Server
}

func newServerSet() *serverSet {
	return &serverSet{servers: make(map[string]*instanceServer)}
}

// agentReadHeaderTimeout bounds how long a client may take to send a request's
// headers, which blocks Slowloris. A var so the tests need not wait for it.
var agentReadHeaderTimeout = 10 * time.Second

// agentBodyIdle bounds the wait between two reads of a request body, not the
// body's whole length: an upload that keeps sending is never cut, one that
// stops for this long is. A var so the tests need not wait for it.
var agentBodyIdle = 30 * time.Second

// newHTTPServer builds a *http.Server for the agent API. The headers are timed
// (ReadHeaderTimeout), and each read of a request body is bounded by
// agentBodyIdle. A ReadTimeout would cap the whole request, so an upload
// through /proxy longer than it was cut mid-stream; without any bound, a body
// that stops was held for ever. WriteTimeout stays 0 for /exec and /shell.
func newHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           withIdleBody(handler),
		ReadHeaderTimeout: agentReadHeaderTimeout,
		WriteTimeout:      0,
	}
}

// withIdleBody gives every request body a read deadline of agentBodyIdle before
// each read (idleBody). A connection that takes no deadline (HTTP/2) keeps its
// body unbounded.
func withIdleBody(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = &idleBody{ReadCloser: r.Body, rc: http.NewResponseController(w), idle: agentBodyIdle}
		}
		h.ServeHTTP(w, r)
	})
}

// idleBody is a request body whose reads each have a deadline of idle. The
// server clears the deadline before the connection's next request, so none
// outlives its request.
type idleBody struct {
	io.ReadCloser
	rc   *http.ResponseController
	idle time.Duration
}

func (b *idleBody) Read(p []byte) (int, error) {
	_ = b.rc.SetReadDeadline(time.Now().Add(b.idle))
	return b.ReadCloser.Read(p)
}

// startMeshListener starts an instance-scoped HTTP server bound to the
// given mesh service's listener. Blocking errors log + exit.
func (s *serverSet) startMeshListener(inst *meshInstance, handler http.Handler, svc meshService, address string) error {
	ln, err := svc.Listen("tcp", address)
	if err != nil {
		return err
	}
	srv := newHTTPServer(handler)
	s.mu.Lock()
	s.servers[inst.name()] = &instanceServer{srv: srv}
	s.mu.Unlock()
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[agent %s] Serve: %v", inst.name(), err)
		}
	}()
	return nil
}

// There is no OS-stack listener for a network whose Nebula is down. One
// served the whole agent API on :41820 of every interface, outside the mesh
// and its firewall, and nothing needed it: renewal and heartbeats are
// outbound. rebindMesh starts the mesh listener once Nebula is up.

// startUnscopedOSListener starts a single OS-stack server not tied to
// any instance. Used when the agent has zero enrollments.
func (s *serverSet) startUnscopedOSListener(handler http.Handler, address string) error {
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen %s: %w", address, err)
	}
	log.Printf("hop-agent listening on %s (OS stack, no enrollment)", ln.Addr())
	srv := newHTTPServer(handler)
	s.mu.Lock()
	s.bare = srv
	s.mu.Unlock()
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Serve: %v", err)
		}
	}()
	return nil
}

// rebindMesh shuts down the instance's current HTTP server and starts
// a new one bound to a freshly-restarted Nebula listener. Invoked from
// the onRestart callback in reloadNebula.
func (s *serverSet) rebindMesh(inst *meshInstance, handler http.Handler, svc meshService) error {
	s.mu.Lock()
	entry := s.servers[inst.name()]
	s.mu.Unlock()
	if entry == nil {
		// No prior server → fall through to a fresh startMeshListener.
		return s.startMeshListener(inst, handler, svc, fmt.Sprintf(":%d", agentAPIPort))
	}
	entry.mu.Lock()
	oldSrv := entry.srv
	entry.mu.Unlock()
	if oldSrv == nil {
		return fmt.Errorf("network %q is shutting down", inst.name()) // lost the race with shutdownInstance
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = oldSrv.Shutdown(shutCtx)
	cancel()

	newLn, err := svc.Listen("tcp", fmt.Sprintf(":%d", agentAPIPort))
	if err != nil {
		return err
	}
	newSrv := newHTTPServer(handler)
	entry.mu.Lock()
	entry.srv = newSrv
	entry.mu.Unlock()
	go func() {
		if err := newSrv.Serve(newLn); err != nil && err != http.ErrServerClosed {
			log.Printf("[agent %s] Serve after Nebula restart: %v", inst.name(), err)
		}
	}()
	log.Printf("[agent %s] HTTP server restarted on new Nebula mesh listener", inst.name())
	return nil
}

// shutdownInstance stops the per-instance HTTP server (if any) and drops
// it from the set. Used by the local API's disconnect path so the
// instance's listener is released alongside its meshService. Idempotent.
func (s *serverSet) shutdownInstance(name string) {
	s.mu.Lock()
	entry, ok := s.servers[name]
	if ok {
		delete(s.servers, name)
	}
	s.mu.Unlock()
	if entry == nil {
		return
	}
	entry.mu.Lock()
	srv := entry.srv
	entry.srv = nil
	entry.mu.Unlock()
	if srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

// shutdownAll stops every tracked HTTP server gracefully. Each server
// gets its own 5 s timeout so a hung connection on one instance can't
// starve the remaining instances out of their shutdown budget.
func (s *serverSet) shutdownAll() {
	s.mu.Lock()
	entries := make([]*instanceServer, 0, len(s.servers))
	for _, e := range s.servers {
		entries = append(entries, e)
	}
	s.servers = make(map[string]*instanceServer)
	bare := s.bare
	s.bare = nil
	s.mu.Unlock()

	shutdown := func(srv *http.Server) {
		if srv == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
	for _, e := range entries {
		e.mu.Lock()
		srv := e.srv
		e.srv = nil
		e.mu.Unlock()
		shutdown(srv)
	}
	shutdown(bare)
}
