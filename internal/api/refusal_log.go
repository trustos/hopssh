package api

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// A refused heartbeat or renewal is logged, so that the log says which device
// is turned away and why. Everything in the line but the reason comes from a
// caller who has not shown who they are.
const (
	// refusalEvery: at most one line for each node in this time.
	refusalEvery = 10 * time.Minute
	// refusalNodes is how many nodes are remembered. A line is written only
	// for a node there is room for, so it also bounds the lines written in
	// refusalEvery.
	refusalNodes = 100
	// refusalNodesPerAddr is the share of refusalNodes one address may take:
	// a caller who invents node IDs does not hide the others.
	refusalNodesPerAddr = 20

	refusedNoToken     = "no token"
	refusedUnknownNode = "unknown node"
	refusedWrongToken  = "wrong token"
	refusedNodeDeleted = "node deleted during the renewal"
)

// refusalLog remembers which refusals were logged. The zero value is ready.
type refusalLog struct {
	mu sync.Mutex
	// By the hash of the node ID as sent, which can be a megabyte long.
	nodes   map[[sha256.Size]byte]*loggedRefusal
	leftOut int // refusals not logged for want of room, since the last line
}

type loggedRefusal struct {
	at      time.Time
	addr    string
	repeats int // refusals of the node since its line
}

// refuse answers 401, the same for every reason, and logs the refusal.
func (h *RenewHandler) refuse(w http.ResponseWriter, r *http.Request, endpoint, nodeID, token, reason string) {
	if line := h.refusals.line(time.Now(), endpoint, nodeID, token, captureAgentIP(r), reason); line != "" {
		log.Print(line)
	}
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// refusedNodeID reads the node ID from the body of a request without a token,
// for the log only. Empty when there is none.
func refusedNodeID(body io.Reader) string {
	var b struct {
		NodeID string `json:"nodeId"`
	}
	if json.NewDecoder(body).Decode(&b) != nil {
		return ""
	}
	return b.NodeID
}

// line returns what to log for a refusal, or "" for nothing.
func (l *refusalLog) line(now time.Time, endpoint, nodeID, token, addr, reason string) string {
	key := sha256.Sum256([]byte(nodeID))
	addr = logSafe(addr, 45) // the longest IPv6 address

	l.mu.Lock()
	defer l.mu.Unlock()
	repeats := 0
	if e := l.nodes[key]; e != nil {
		if now.Sub(e.at) < refusalEvery {
			e.repeats++
			return ""
		}
		repeats = e.repeats
		delete(l.nodes, key)
	}
	fromAddr := 0
	for k, e := range l.nodes {
		if now.Sub(e.at) >= refusalEvery {
			// Kept until here for its count, given up when the room is needed.
			if len(l.nodes) >= refusalNodes {
				delete(l.nodes, k)
			}
		} else if e.addr == addr {
			fromAddr++
		}
	}
	if len(l.nodes) >= refusalNodes || fromAddr >= refusalNodesPerAddr {
		l.leftOut++
		return ""
	}
	if l.nodes == nil {
		l.nodes = map[[sha256.Size]byte]*loggedRefusal{}
	}
	l.nodes[key] = &loggedRefusal{at: now, addr: addr}

	node := logSafe(nodeID, 8)
	if node != "-" && strings.Contains(token, node) {
		node = "(its token)" // sent in the wrong field
	}
	s := fmt.Sprintf("[%s] refused: node %s from %s: %s", endpoint, node, addr, reason)
	if repeats > 0 {
		s += fmt.Sprintf(" (%d more since its last line)", repeats)
	}
	if l.leftOut > 0 {
		s += fmt.Sprintf(" (%d refusals of other nodes not logged, too many at once)", l.leftOut)
		l.leftOut = 0
	}
	return s
}

// logSafe returns the first max characters of s that an ID or an address is
// made of. All others are dropped, not only control characters: a space would
// let a caller write a line's other fields, and U+2028 or a broken UTF-8
// sequence ends a line in some viewers. "-" when nothing is left.
func logSafe(s string, max int) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < max; i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_.:%", c) >= 0 {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "-"
	}
	return b.String()
}
