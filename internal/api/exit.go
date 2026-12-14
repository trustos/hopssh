package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/trustos/hopssh/internal/auth"
	"github.com/trustos/hopssh/internal/db"
)

// Exit nodes: a node an admin offers carries other nodes' internet traffic
// (docs/wiki/decisions/exit-nodes.md).

// exitUnsafeNetworks are the networks an exit's cert lets it carry traffic
// for: the whole IPv4 internet. Peers drop a reply from an address the
// sender's cert does not cover.
var exitUnsafeNetworks = []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}

// unsafeString is how the unsafe networks of a cert are recorded
// (nodes.cert_unsafe): comma separated.
func unsafeString(p []netip.Prefix) string {
	s := make([]string, len(p))
	for i, n := range p {
		s[i] = n.String()
	}
	return strings.Join(s, ",")
}

// Exit states, of a node's use of an exit.
const (
	exitNone    = "none"    // uses none
	exitReady   = "ready"   // the exit forwards: send the traffic to it
	exitOffline = "offline" // offered, but it is not online or does not forward now
	exitGone    = "gone"    // deleted, or no longer offered
)

// exitReasons are the words an exit may give for not forwarding. Anything
// else is stored as "other".
var exitReasons = map[string]bool{
	"userspace":        true, // the agent runs Nebula in userspace: no kernel routes
	"windows":          true, // not in v1
	"no-nat-tool":      true, // neither iptables nor nft (Linux), no pfctl (macOS)
	"incoming-blocked": true, // the device's "Block incoming" switch is on
	"failed":           true, // setting up forwarding failed; the agent logs why
}

// exitReport is the exit part of a heartbeat.
type exitReport struct {
	// Serving: the node forwards for others: its cert carries 0.0.0.0/0,
	// forwarding and NAT are in place.
	Serving bool `json:"serving"`
	// Reason is why an offered node does not forward.
	Reason string `json:"reason,omitempty"`
	// Use is the device's own choice of exit, sent so a choice made on the
	// device reaches the server.
	Use *exitUseReport `json:"use,omitempty"`
	// Subnets: whether the node forwards for its subnet routes
	// (docs/wiki/decisions/subnet-routes.md); nil from an agent older
	// than them.
	Subnets *subnetsReport `json:"subnets,omitempty"`
}

type exitUseReport struct {
	Via   string `json:"via"`   // node ID; "" for none
	SetAt int64  `json:"setAt"` // unix milliseconds, of the device's clock
	// State is what the device applies: ready (traffic through the exit),
	// blocked (internet blocked, failing closed) or none.
	State string `json:"state,omitempty"`
}

// parseExitReport decodes the exit part of a heartbeat. A report that does
// not decode is no report: the beat is stored all the same.
func parseExitReport(raw json.RawMessage) *exitReport {
	if len(raw) == 0 {
		return nil
	}
	var r exitReport
	if json.Unmarshal(raw, &r) != nil {
		return nil
	}
	r.Reason = exitReason(r.Serving, r.Reason)
	if r.Subnets != nil {
		r.Subnets.Reason = exitReason(r.Subnets.Serving, r.Subnets.Reason)
	}
	if r.Use != nil {
		switch r.Use.State {
		case exitReady, "blocked", exitNone:
		default:
			r.Use.State = ""
		}
	}
	return &r
}

// exitReason is the reason stored for a node that does (not) forward: none
// when it does, a word of exitReasons, or "other".
func exitReason(serving bool, reason string) string {
	switch {
	case serving:
		return ""
	case reason != "" && !exitReasons[reason]:
		return "other"
	}
	return reason
}

// storedReport is the exit part of the node's last heartbeat; empty if none.
func storedReport(e *db.Exit) exitReport {
	var r exitReport
	if e != nil && e.Report != "" {
		_ = json.Unmarshal([]byte(e.Report), &r)
	}
	return r
}

// exitServing reports whether a stored report says the node forwards.
func exitServing(e *db.Exit) (bool, string) {
	r := storedReport(e)
	return r.Serving, r.Reason
}

// exitIsReady reports whether node n, with exit settings e, carries traffic
// now: offered, online, its cert lets it, and it says it forwards.
func exitIsReady(n *db.Node, e *db.Exit) bool {
	if n == nil || e == nil || !e.Offer {
		return false
	}
	if effectiveStatus(n.Status, n.LastSeenAt) != "online" {
		return false
	}
	if !certCovers(e.CertUnsafe, unsafeString(exitUnsafeNetworks)) {
		return false
	}
	serving, _ := exitServing(e)
	return serving
}

// exitState is the state of a node's use of the exit via, given the nodes of
// its network and their exit settings.
func exitState(via string, nodes map[string]*db.Node, exits map[string]*db.Exit) string {
	if via == "" {
		return exitNone
	}
	n, e := nodes[via], exits[via]
	if n == nil || e == nil || !e.Offer {
		return exitGone
	}
	if exitIsReady(n, e) {
		return exitReady
	}
	return exitOffline
}

// NodeExit is a node's exit-node settings in API responses.
type NodeExit struct {
	// Offer: an admin offered the node as an exit node.
	Offer bool `json:"offer,omitempty" example:"true"`
	// Ready: offered, and it forwards now.
	Ready bool `json:"ready,omitempty" example:"true"`
	// Reason an offered node does not forward: userspace, windows,
	// no-nat-tool, incoming-blocked, failed, other; "" if unknown.
	Reason string `json:"reason,omitempty" example:"userspace"`
	// Via is the exit node this node uses.
	Via string `json:"via,omitempty" example:"550e8400-e29b-41d4-a716-446655440000"`
	// State of that use: ready, offline, gone.
	State string `json:"state,omitempty" example:"ready"`
}

// nodeExit is the NodeExit of node n, or nil when it neither offers nor
// uses an exit.
func nodeExit(n *db.Node, nodes map[string]*db.Node, exits map[string]*db.Exit) *NodeExit {
	e := exits[n.ID]
	if e == nil || (!e.Offer && e.Via == "") {
		return nil
	}
	out := &NodeExit{Offer: e.Offer, Via: e.Via}
	if e.Offer {
		out.Ready = exitIsReady(n, e)
		if !out.Ready {
			_, out.Reason = exitServing(e)
		}
	}
	if e.Via != "" {
		out.State = exitState(e.Via, nodes, exits)
	}
	return out
}

func nodesByID(nodes []*db.Node) map[string]*db.Node {
	m := make(map[string]*db.Node, len(nodes))
	for _, n := range nodes {
		m[n.ID] = n
	}
	return m
}

// exitAnswer is the exit part of the heartbeat answer.
type exitAnswer struct {
	// Offer: forward for others. Absent from an answer (an older server, or
	// a failed read) means: keep what you do.
	Offer bool `json:"offer"`
	// Use is the exit this node sends its internet traffic through; nil
	// when it never chose one.
	Use *exitUseAnswer `json:"use,omitempty"`
}

type exitUseAnswer struct {
	Via   string `json:"via"`             // "" for none
	SetAt int64  `json:"setAt"`           // unix milliseconds; the device keeps the later of its own and this
	State string `json:"state"`           // none, ready, offline, gone
	VpnIP string `json:"vpnIp,omitempty"` // the exit's mesh address, when ready
	Name  string `json:"name,omitempty"`  // the exit's hostname
}

// heartbeatExit takes the exit part of node's heartbeat and adds the exit
// part of the answer, and renew when the node's cert does not carry what
// its offer needs. peers are the nodes of its network (nil on a failed read,
// and then the answer leaves the exit out).
func (h *RenewHandler) heartbeatExit(node *db.Node, raw json.RawMessage, peers []*db.Node, resp map[string]any) {
	report := parseExitReport(raw)
	if report != nil {
		b, _ := json.Marshal(exitReport{Serving: report.Serving, Reason: report.Reason, Subnets: report.Subnets})
		if err := h.Nodes.RecordExitReport(node.ID, b); err != nil {
			log.Printf("[heartbeat] node %s: exit report: %v", node.ID, err)
		}
	}
	if peers == nil {
		return
	}
	exits, err := h.Nodes.ExitsForNetwork(node.NetworkID)
	if err != nil {
		log.Printf("[heartbeat] node %s: exits: %v", node.ID, err)
		return
	}
	nodes := nodesByID(peers)
	self := exits[node.ID]
	if self == nil {
		return
	}

	// The device's own choice, kept if it is later than the stored one. A
	// clock ahead of the server's counts as now, or it would outvote every
	// later choice made in the dashboard.
	if report != nil && report.Use != nil && report.Use.SetAt > 0 {
		use := report.Use
		at := min(use.SetAt, time.Now().UnixMilli())
		if use.Via == "" || validExitChoice(node, use.Via, nodes, exits) == "" {
			prev := self.Via
			if applied, err := h.Nodes.SetExitUse(node.ID, use.Via, at); err != nil {
				log.Printf("[heartbeat] node %s: exit choice: %v", node.ID, err)
			} else if applied {
				self.Via, self.SetAt = use.Via, at
				if prev != use.Via {
					h.recordExitEvent(node, map[string]any{"via": use.Via, "by": "device"})
				}
			}
		}
	}

	answer := exitAnswer{Offer: self.Offer}
	if self.SetAt > 0 {
		u := &exitUseAnswer{Via: self.Via, SetAt: self.SetAt, State: exitState(self.Via, nodes, exits)}
		if n := nodes[self.Via]; n != nil {
			u.Name = n.Hostname
			if u.State == exitReady {
				u.VpnIP = strings.TrimSuffix(n.NebulaIP, "/24")
			}
		}
		answer.Use = u
	}
	resp["exit"] = answer
	resp["subnets"] = subnetsFor(node, nodes, exits)

	// A cert that does not carry what the offer and the routes need (an
	// offer just made or withdrawn, routes changed): renew now, so the
	// change takes effect in one heartbeat and not at the next renewal.
	if self.CertUnsafe != unsafeString(certUnsafe(self)) {
		resp["renew"] = true
	}

	// Which peers are exits, for the device's list to choose from.
	if info, ok := resp["peerInfo"].(map[string]peerInfoEntry); ok {
		for ip, entry := range info {
			if e := exits[entry.NodeID]; e != nil && e.Offer {
				if exitIsReady(nodes[entry.NodeID], e) {
					entry.Exit = exitReady
				} else {
					entry.Exit = exitOffline
				}
				info[ip] = entry
			}
		}
	}
}

// validExitChoice checks that node may use via as its exit; it returns why
// not, or "".
func validExitChoice(node *db.Node, via string, nodes map[string]*db.Node, exits map[string]*db.Exit) string {
	if via == node.ID {
		return "a node cannot be its own exit node"
	}
	if nodes[via] == nil {
		return "exit node not found in this network"
	}
	if e := exits[via]; e == nil || !e.Offer {
		return "that node is not offered as an exit node"
	}
	if e := exits[node.ID]; e != nil && e.Offer {
		return "a node offered as an exit node cannot use one"
	}
	return ""
}

func (h *RenewHandler) recordExitEvent(node *db.Node, details map[string]any) {
	details["nodeId"] = node.ID
	if h.EventHub != nil {
		h.EventHub.Publish(node.NetworkID, Event{Type: "node.exit", Data: details})
	}
	if h.Events != nil {
		targetID := node.ID
		h.Events.Record(node.NetworkID, "node.exit", &targetID, nil, jsonDetails(details))
	}
}

// SetExitOffer offers a node as an exit node, or withdraws the offer. Admin
// only.
// @Summary      Offer a node as an exit node
// @Description  An exit node carries the internet traffic of the nodes that choose it. The node gets a new certificate on its next heartbeat; it forwards once it reports it can (kernel TUN, Linux or macOS, "Block incoming" off).
// @Tags         nodes
// @Accept       json
// @Produce      json
// @Param        networkID  path  string           true  "Network ID"
// @Param        nodeID     path  string           true  "Node ID"
// @Param        body       body  ExitOfferRequest true  "Offer"
// @Success      200  {object}  NodeExit
// @Failure      400  {string}  string  "invalid request"
// @Failure      403  {string}  string  "admin access required"
// @Failure      404  {string}  string  "node not found"
// @Failure      409  {string}  string  "the node uses an exit node"
// @Router       /api/networks/{networkID}/nodes/{nodeID}/exit-node [put]
func (h *ProxyHandler) SetExitOffer(w http.ResponseWriter, r *http.Request) {
	_, node, err := h.requireAdmin(r)
	if err != nil {
		writeAdminError(w, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body ExitOfferRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if node.NodeType == "lighthouse" {
		http.Error(w, "the lighthouse cannot be an exit node", http.StatusBadRequest)
		return
	}
	self, err := h.Nodes.GetExit(node.ID)
	if err != nil {
		http.Error(w, "failed to read the node", http.StatusInternalServerError)
		return
	}
	if body.Offer && self.Via != "" {
		http.Error(w, "the node uses an exit node; a node cannot be one and use one", http.StatusConflict)
		return
	}
	if err := h.Nodes.SetExitOffer(node.ID, body.Offer); err != nil {
		http.Error(w, "failed to update the node", http.StatusInternalServerError)
		return
	}
	user := auth.UserFromContext(r.Context())
	h.audit(user.ID, "node.exit_offer", &node.NetworkID, &node.ID, jsonDetails(map[string]any{"offer": body.Offer}))
	h.publishExit(node, map[string]any{"offer": body.Offer})
	writeJSON(w, NodeExit{Offer: body.Offer})
}

// SetExitUse sets the exit node a node sends its internet traffic through.
// Admin only.
// @Summary      Choose a node's exit node
// @Description  The node sends its internet traffic through the exit node from its next heartbeat; while the exit node is offline the node's internet traffic is blocked. An empty via turns it off. The device can also choose for itself; the later choice wins.
// @Tags         nodes
// @Accept       json
// @Produce      json
// @Param        networkID  path  string          true  "Network ID"
// @Param        nodeID     path  string          true  "Node ID"
// @Param        body       body  ExitUseRequest  true  "Exit node"
// @Success      200  {object}  NodeExit
// @Failure      400  {string}  string  "invalid request"
// @Failure      403  {string}  string  "admin access required"
// @Failure      404  {string}  string  "node not found"
// @Router       /api/networks/{networkID}/nodes/{nodeID}/exit-node-use [put]
func (h *ProxyHandler) SetExitUse(w http.ResponseWriter, r *http.Request) {
	_, node, err := h.requireAdmin(r)
	if err != nil {
		writeAdminError(w, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body ExitUseRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	body.Via = strings.TrimSpace(body.Via)
	peers, err := h.Nodes.ListForNetwork(node.NetworkID)
	if err != nil {
		http.Error(w, "failed to read the network", http.StatusInternalServerError)
		return
	}
	exits, err := h.Nodes.ExitsForNetwork(node.NetworkID)
	if err != nil {
		http.Error(w, "failed to read the network", http.StatusInternalServerError)
		return
	}
	nodes := nodesByID(peers)
	if body.Via != "" {
		if why := validExitChoice(node, body.Via, nodes, exits); why != "" {
			http.Error(w, why, http.StatusBadRequest)
			return
		}
	}
	// The server's clock; a later choice made on the device still wins.
	at := time.Now().UnixMilli()
	if e := exits[node.ID]; e != nil && e.SetAt >= at {
		at = e.SetAt + 1
	}
	if _, err := h.Nodes.SetExitUse(node.ID, body.Via, at); errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "node not found", http.StatusNotFound)
		return
	} else if err != nil {
		http.Error(w, "failed to update the node", http.StatusInternalServerError)
		return
	}
	user := auth.UserFromContext(r.Context())
	h.audit(user.ID, "node.exit_use", &node.NetworkID, &node.ID, jsonDetails(map[string]any{"via": body.Via}))
	h.publishExit(node, map[string]any{"via": body.Via, "by": "admin"})
	out := NodeExit{Via: body.Via}
	if body.Via != "" {
		out.State = exitState(body.Via, nodes, exits)
	}
	writeJSON(w, out)
}

// ExitOfferRequest is the body of PUT .../exit-node.
type ExitOfferRequest struct {
	Offer bool `json:"offer" example:"true"`
}

// ExitUseRequest is the body of PUT .../exit-node-use.
type ExitUseRequest struct {
	// Via is the ID of the exit node; "" turns it off.
	Via string `json:"via" example:"550e8400-e29b-41d4-a716-446655440000"`
}

func (h *ProxyHandler) publishExit(node *db.Node, details map[string]any) {
	details["nodeId"] = node.ID
	if h.EventHub != nil {
		h.EventHub.Publish(node.NetworkID, Event{Type: "node.exit", Data: details})
	}
	if h.Events != nil {
		targetID := node.ID
		h.Events.Record(node.NetworkID, "node.exit", &targetID, nil, jsonDetails(details))
	}
}

// writeAdminError answers a failed requireAdmin.
func writeAdminError(w http.ResponseWriter, err error) {
	if err.Error() == "admin access required" {
		http.Error(w, err.Error(), http.StatusForbidden)
	} else {
		http.Error(w, err.Error(), http.StatusNotFound)
	}
}
