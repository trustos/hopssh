package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/trustos/hopssh/internal/auth"
	"github.com/trustos/hopssh/internal/db"
)

// Subnet routes: an admin approves IPv4 ranges a node routes for the rest
// of its network, such as its LAN (docs/wiki/decisions/subnet-routes.md).
// They ride on the exit-node plumbing: the cert's unsafe networks, the
// renewal when they change, the exit part of the heartbeat.

// maxRoutes is how many subnet routes one node may have.
const maxRoutes = 32

// routesMu holds a check of the network's routes and the write that follows
// it together, so two admins cannot approve overlapping ranges at once.
var routesMu sync.Mutex

// certUnsafe returns the unsafe networks a node's cert should carry: the
// whole IPv4 internet when it is offered as an exit, and the subnet routes
// approved for it. Sorted, so what is recorded compares as a string.
func certUnsafe(e *db.Exit) []netip.Prefix {
	if e == nil {
		return nil
	}
	var out []netip.Prefix
	if e.Offer {
		out = append(out, exitUnsafeNetworks...)
	}
	for _, r := range e.Routes {
		if p, err := netip.ParsePrefix(r); err == nil {
			out = append(out, p.Masked())
		}
	}
	slices.SortFunc(out, func(a, b netip.Prefix) int {
		return cmp.Or(a.Addr().Compare(b.Addr()), a.Bits()-b.Bits())
	})
	return slices.Compact(out)
}

// certCovers reports whether a cert's recorded unsafe networks
// (nodes.cert_unsafe) carry the network n.
func certCovers(recorded, n string) bool {
	return recorded != "" && slices.Contains(strings.Split(recorded, ","), n)
}

// subnetsAnswer is the subnets part of the heartbeat answer. Absent from an
// answer (an older server, or a failed read) means: keep what you have.
type subnetsAnswer struct {
	// Serve are the node's own routes, as far as its cert carries them: it
	// lets the traffic for them in and forwards it.
	Serve []string `json:"serve"`
	// Routes are the other nodes' routes, as far as their certs carry them.
	Routes []subnetRoute `json:"routes"`
}

type subnetRoute struct {
	Route string `json:"route"`          // an IPv4 prefix
	Via   string `json:"via"`            // the gateway's mesh address
	Name  string `json:"name,omitempty"` // the gateway's hostname
}

// subnetsFor is the subnets part of the heartbeat answer to node.
func subnetsFor(node *db.Node, nodes map[string]*db.Node, exits map[string]*db.Exit) subnetsAnswer {
	out := subnetsAnswer{Serve: []string{}, Routes: []subnetRoute{}}
	for id, e := range exits {
		n := nodes[id]
		if n == nil || len(e.Routes) == 0 {
			continue
		}
		addr, err := netip.ParsePrefix(n.NebulaIP)
		if err != nil {
			continue
		}
		for _, r := range e.Routes {
			if !certCovers(e.CertUnsafe, r) {
				continue
			}
			if id == node.ID {
				out.Serve = append(out.Serve, r)
			} else {
				out.Routes = append(out.Routes, subnetRoute{Route: r, Via: addr.Addr().String(), Name: n.Hostname})
			}
		}
	}
	slices.Sort(out.Serve)
	slices.SortFunc(out.Routes, func(a, b subnetRoute) int { return strings.Compare(a.Route, b.Route) })
	return out
}

// subnetsReport is the subnets part of the exit report of a heartbeat.
type subnetsReport struct {
	// Serving: the node lets the traffic for its routes in and forwards it.
	Serving bool `json:"serving"`
	// Reason it does not; the words of exitReasons.
	Reason string `json:"reason,omitempty"`
}

// NodeSubnets is a node's subnet routes in API responses.
type NodeSubnets struct {
	// Routes an admin approved for the node.
	Routes []string `json:"routes" example:"192.168.1.0/24"`
	// Pending: approved routes the node's cert does not carry yet. The
	// other nodes get them once it has renewed, on its next heartbeat.
	Pending []string `json:"pending,omitempty" example:"192.168.1.0/24"`
	// Serving: the node reports that it forwards for its routes.
	Serving bool `json:"serving,omitempty" example:"true"`
	// Reason it does not: userspace, windows, no-nat-tool,
	// incoming-blocked, failed, other; "" if unknown.
	Reason string `json:"reason,omitempty" example:"userspace"`
}

// nodeSubnets is the NodeSubnets of a node, or nil when it has no routes.
func nodeSubnets(e *db.Exit) *NodeSubnets {
	if e == nil || len(e.Routes) == 0 {
		return nil
	}
	out := &NodeSubnets{Routes: e.Routes}
	for _, r := range e.Routes {
		if !certCovers(e.CertUnsafe, r) {
			out.Pending = append(out.Pending, r)
		}
	}
	if s := storedReport(e).Subnets; s != nil {
		out.Serving, out.Reason = s.Serving, s.Reason
	}
	return out
}

// RoutesRequest sets a node's subnet routes.
type RoutesRequest struct {
	Routes []string `json:"routes" example:"192.168.1.0/24"`
}

// cleanRoutes checks the routes an admin approves for node (decision 2 of
// the ADR) against the other nodes of its network, and returns them
// canonical and sorted. On a fault it returns why and the HTTP status.
func cleanRoutes(raw []string, node *db.Node, nodes map[string]*db.Node, exits map[string]*db.Exit) ([]string, string, int) {
	mesh, err := netip.ParsePrefix(node.NebulaIP)
	if err != nil {
		return nil, "the node has no mesh address", http.StatusInternalServerError
	}
	mesh = mesh.Masked()
	var routes []netip.Prefix
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, "invalid CIDR: " + s, http.StatusBadRequest
		}
		p = p.Masked()
		switch {
		case !p.Addr().Is4():
			return nil, "only IPv4 routes for now: " + s, http.StatusBadRequest
		case p.Bits() == 0:
			return nil, "a default route (0.0.0.0/0) is not a subnet route: offer the node as an exit node instead", http.StatusBadRequest
		case p.Addr().IsLoopback() || p.Addr().IsLinkLocalUnicast() || p.Addr().IsMulticast():
			return nil, "loopback / link-local / multicast routes are not allowed: " + s, http.StatusBadRequest
		case p.Overlaps(mesh):
			return nil, fmt.Sprintf("%s overlaps the network's own range %s", p, mesh), http.StatusBadRequest
		}
		if slices.Contains(routes, p) {
			continue
		}
		for _, q := range routes {
			if p.Overlaps(q) {
				return nil, fmt.Sprintf("%s overlaps %s", p, q), http.StatusBadRequest
			}
		}
		routes = append(routes, p)
	}
	if len(routes) > maxRoutes {
		return nil, fmt.Sprintf("at most %d routes a node", maxRoutes), http.StatusBadRequest
	}
	// One gateway per range: a peer never has to choose.
	for id, e := range exits {
		if id == node.ID {
			continue
		}
		for _, r := range e.Routes {
			q, err := netip.ParsePrefix(r)
			if err != nil {
				continue
			}
			for _, p := range routes {
				if p.Overlaps(q) {
					name := id
					if n := nodes[id]; n != nil {
						name = n.Hostname
					}
					return nil, fmt.Sprintf("%s overlaps %s, which %s routes", p, q, name), http.StatusConflict
				}
			}
		}
	}
	slices.SortFunc(routes, func(a, b netip.Prefix) int { return a.Addr().Compare(b.Addr()) })
	out := make([]string, len(routes))
	for i, p := range routes {
		out[i] = p.String()
	}
	return out, "", 0
}

// UpdateRoutes sets the subnet routes of a node. Admin only.
// @Summary      Set a node's subnet routes
// @Description  The node routes these IPv4 ranges for the other nodes of its network: it gets a new certificate on its next heartbeat, and the others route the ranges through it once it has. A range may not overlap the network's own range or another node's routes. An empty list removes them.
// @Tags         nodes
// @Accept       json
// @Produce      json
// @Param        networkID  path  string         true  "Network ID"
// @Param        nodeID     path  string         true  "Node ID"
// @Param        body       body  RoutesRequest  true  "Routes"
// @Success      200  {object}  NodeSubnets
// @Failure      400  {string}  string  "invalid route"
// @Failure      403  {string}  string  "admin access required"
// @Failure      404  {string}  string  "node not found"
// @Failure      409  {string}  string  "overlaps another node's routes"
// @Router       /api/networks/{networkID}/nodes/{nodeID}/routes [put]
func (h *ProxyHandler) UpdateRoutes(w http.ResponseWriter, r *http.Request) {
	_, node, err := h.requireAdmin(r)
	if err != nil {
		writeAdminError(w, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body RoutesRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if node.NodeType == "lighthouse" && len(body.Routes) > 0 {
		http.Error(w, "the lighthouse cannot route subnets", http.StatusBadRequest)
		return
	}

	routesMu.Lock()
	defer routesMu.Unlock()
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
	routes, why, status := cleanRoutes(body.Routes, node, nodesByID(peers), exits)
	if why != "" {
		http.Error(w, why, status)
		return
	}
	stored := make([]db.NodeRoute, len(routes))
	for i, r := range routes {
		stored[i] = db.NodeRoute{Route: r}
	}
	if err := h.Nodes.UpdateRoutes(node.ID, stored); err != nil {
		http.Error(w, "failed to update the node", http.StatusInternalServerError)
		return
	}
	h.InvalidateProxyCache(node.NetworkID, node.ID)

	user := auth.UserFromContext(r.Context())
	h.audit(user.ID, "node.routes", &node.NetworkID, &node.ID, jsonDetails(map[string]any{"routes": routes}))
	details := map[string]any{"nodeId": node.ID, "routes": routes}
	if h.EventHub != nil {
		h.EventHub.Publish(node.NetworkID, Event{Type: "node.routes", Data: details})
	}
	if h.Events != nil {
		targetID := node.ID
		h.Events.Record(node.NetworkID, "node.routes", &targetID, nil, jsonDetails(details))
	}
	out := NodeSubnets{Routes: routes}
	if e := exits[node.ID]; e != nil {
		e.Routes = routes
		if n := nodeSubnets(e); n != nil {
			out = *n
		}
	}
	if out.Routes == nil {
		out.Routes = []string{}
	}
	writeJSON(w, out)
}
