package api

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/netip"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/trustos/hopssh/internal/auth"
	"github.com/trustos/hopssh/internal/authz"
	"github.com/trustos/hopssh/internal/mesh"
	"github.com/trustos/hopssh/internal/db"
	"github.com/trustos/hopssh/internal/pki"
)

const nodeCertDuration = 24 * time.Hour // short-lived, auto-renewed by agent

// EnrollHandler manages node enrollment.
type EnrollHandler struct {
	Networks       *db.NetworkStore
	Nodes          *db.NodeStore
	Members        *db.NetworkMemberStore
	NetworkManager *mesh.NetworkManager
	Endpoint       string // public URL of this server (e.g. "https://hopssh.com")
	LighthouseHost string // public IP/host for Nebula lighthouse UDP (separate from HTTP endpoint)
	EventHub       *EventHub
	Events         *db.NetworkEventStore
	Audit          *db.AuditStore
}

// CreateNode generates an enrollment token and returns the install command.
// @Summary      Add node to network
// @Description  Generates a one-time enrollment token for a new node. Returns the curl install command to run on the server.
// @Tags         nodes
// @Security     BearerAuth
// @Produce      json
// @Param        networkID path string true "Network ID"
// @Success      201 {object} CreateNodeResponse
// @Failure      404 {object} ErrorResponse "Network not found"
// @Router       /api/networks/{networkID}/nodes [post]
func (h *EnrollHandler) CreateNode(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	networkID := chi.URLParam(r, "networkID")

	network, err := h.Networks.Get(networkID)
	if err != nil || network == nil {
		http.Error(w, "network not found", http.StatusNotFound)
		return
	}
	// Permit owners AND members to generate enrollment tokens for this
	// network. v0.10.85 widened from owner-only to member-inclusive — see
	// CanEnrollNode rationale in internal/authz/authz.go.
	var membership *db.NetworkMember
	if h.Members != nil {
		membership, _ = h.Members.GetMembership(networkID, user.ID)
	}
	if !authz.CanEnrollNode(user, network, membership) {
		http.Error(w, "network not found", http.StatusNotFound)
		return
	}

	nextIP, ok := allocNodeIP(w, h.Nodes, network)
	if !ok {
		return
	}

	enrollToken := generateToken()
	agentToken := generateToken()
	enrollExpiry := time.Now().Add(10 * time.Minute).Unix()

	node := &db.Node{
		ID:                  uuid.New().String(),
		NetworkID:           networkID,
		NebulaIP:            nextIP.String(),
		AgentToken:          agentToken,
		EnrollmentToken:     &enrollToken,
		EnrollmentExpiresAt: &enrollExpiry,
		Status:              "pending",
		CreatedBy:           user.ID,
	}
	if err := h.Nodes.Create(node); err != nil {
		if db.IsUniqueViolation(err) {
			http.Error(w, "node IP conflict, please try again", http.StatusConflict)
			return
		}
		http.Error(w, "failed to create node: "+err.Error(), http.StatusInternalServerError)
		return
	}
	logAudit(h.Audit, user.ID, "node.create", networkID, node.ID, nil)

	writeJSONStatus(w, http.StatusCreated, map[string]interface{}{
		"nodeId":          node.ID,
		"enrollmentToken": enrollToken,
		"endpoint":        h.Endpoint,
		"nebulaIP":        node.NebulaIP,
	})
}

// Enroll is called by the agent during installation. Public endpoint (no auth).
// @Summary      Agent enrollment
// @Description  Called by the install script. Validates the one-time enrollment token, issues a Nebula certificate, and returns connection details. The enrollment token is consumed and cannot be reused.
// @Tags         enrollment
// @Accept       json
// @Produce      json
// @Param        body body EnrollRequest true "Enrollment token and system info"
// @Success      200 {object} EnrollResponse
// @Failure      400 {object} ErrorResponse "Missing token"
// @Failure      401 {object} ErrorResponse "Invalid enrollment token"
// @Router       /api/enroll [post]
func (h *EnrollHandler) Enroll(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body struct {
		Token    string `json:"token"`
		Hostname string `json:"hostname"`
		OS       string `json:"os"`
		Arch     string `json:"arch"`
		// ExistingNetworkCAs is an optional v0.10.85+ field — same
		// semantics as in DeviceHandler.Poll. If the network this
		// token targets has a CA fingerprint already in the agent's
		// registry, return 409 BEFORE updating the pending node row
		// to status=enrolled. The pending row from CreateNode auto-
		// expires after 10 minutes via EnrollmentExpiresAt.
		ExistingNetworkCAs []string `json:"existingNetworkCAs,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Token == "" {
		http.Error(w, "token is required", http.StatusBadRequest)
		return
	}

	node, err := h.Nodes.ClaimEnrollmentToken(body.Token)
	if err != nil || node == nil {
		http.Error(w, "invalid enrollment token", http.StatusUnauthorized)
		return
	}

	network, err := h.Networks.Get(node.NetworkID)
	if err != nil || network == nil {
		http.Error(w, "network not found", http.StatusInternalServerError)
		return
	}
	// A token is worth what its maker may do now: one from a member who has
	// been removed since is refused like a wrong one.
	creator, err := h.Nodes.CreatedBy(node.ID)
	if err != nil {
		http.Error(w, "failed to read the node", http.StatusInternalServerError)
		return
	}
	if ok, err := mayStillEnroll(h.Members, network, creator); err != nil {
		http.Error(w, "failed to read the network", http.StatusInternalServerError)
		return
	} else if !ok {
		http.Error(w, "invalid enrollment token", http.StatusUnauthorized)
		return
	}
	firewallPreset, err := h.Networks.FirewallPreset(network.ID)
	if err != nil {
		http.Error(w, "failed to read the network", http.StatusInternalServerError)
		return
	}

	// F2 conflict short-circuit (v0.10.85+): same logic as Poll. Note the
	// token has already been claimed by ClaimEnrollmentToken — it can't
	// be re-used. The pending node row from CreateNode survives but
	// auto-expires within 10 minutes via EnrollmentExpiresAt.
	if len(body.ExistingNetworkCAs) > 0 {
		networkCAFp := caFingerprint(network.NebulaCACert)
		for _, fp := range body.ExistingNetworkCAs {
			if fp == networkCAFp {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error":       "this device is already enrolled in this network",
					"networkName": network.Name,
					"networkId":   network.ID,
				})
				return
			}
		}
	}

	// Parse the node's pre-allocated Nebula IP directly.
	nodeIP, err := pki.ParsePrefix(node.NebulaIP)
	if err != nil {
		http.Error(w, "invalid node IP", http.StatusInternalServerError)
		return
	}

	// Issue node certificate.
	nodeCert, err := pki.IssueCert(network.NebulaCACert, network.NebulaCAKey,
		fmt.Sprintf("node-%s", node.ID[:8]), nodeIP, []string{"node"}, nodeCertDuration)
	if err != nil {
		http.Error(w, "failed to issue node cert: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Complete enrollment: store cert, consume token.
	if err := h.Nodes.CompleteEnrollment(node.ID, nodeCert.CertPEM, nodeCert.KeyPEM, body.Hostname, body.OS, body.Arch); err != nil {
		http.Error(w, "failed to complete enrollment: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Set DNS name from sanitized hostname.
	dnsName := sanitizeDNSName(body.Hostname)
	if err := h.Nodes.UpdateDNSName(node.ID, dnsName); err != nil {
		log.Printf("[enroll] failed to update DNS name for %s: %v", node.ID, err)
	}

	// Record the agent's real IP and refresh DNS.
	if err := h.Nodes.UpdateAgentRealIP(node.ID, captureAgentIP(r)); err != nil {
		log.Printf("[enroll] failed to update agent IP for %s: %v", node.ID, err)
	}
	if h.NetworkManager != nil {
		h.NetworkManager.RefreshDNS(node.NetworkID)
	}
	if h.EventHub != nil {
		h.EventHub.Publish(node.NetworkID, Event{Type: "node.enrolled", Data: map[string]string{"nodeId": node.ID, "hostname": body.Hostname}})
	}
	if h.Events != nil {
		targetID := node.ID
		details := jsonDetails(map[string]any{"hostname": body.Hostname})
		h.Events.Record(node.NetworkID, "node.enrolled", &targetID, nil, details)
	}
	// The machine has no session: the entry names who made the token.
	logAudit(h.Audit, creator, "node.enroll", node.NetworkID, node.ID,
		map[string]any{"hostname": body.Hostname, "via": "token", "ip": captureAgentIP(r)})

	// Compute lighthouse VPN IP and port for agent's static_host_map.
	serverIP, _ := pki.ServerAddress(network.NebulaSubnet)
	lighthousePort := 0
	if network.LighthousePort != nil {
		lighthousePort = int(*network.LighthousePort)
	}

	resp := map[string]interface{}{
		"nodeId":         node.ID,
		"caCert":         string(network.NebulaCACert),
		"nodeCert":       string(nodeCert.CertPEM),
		"nodeKey":        string(nodeCert.KeyPEM),
		"agentToken":     node.AgentToken,
		"serverIP":       serverIP.Addr().String(),
		"nebulaIP":       node.NebulaIP,
		"lighthousePort": lighthousePort,
		"dnsDomain":      network.DNSDomain,
		"firewall":       firewallPreset,
	}
	if h.LighthouseHost != "" {
		resp["lighthouseHost"] = h.LighthouseHost
	}
	writeJSON(w, resp)
}

// JoinNetwork allows a client device (laptop/phone) to join a mesh network.
// Authenticated endpoint — requires user session.
// @Summary      Join network as client
// @Description  Issues a "user" cert for a client device to join the mesh. Returns certs and lighthouse info.
// @Tags         enrollment
// @Security     BearerAuth
// @Accept       json
// @Produce      json
// @Param        networkID path string true "Network ID"
// @Success      200 {object} EnrollResponse
// @Router       /api/networks/{networkID}/join [post]
func (h *EnrollHandler) JoinNetwork(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	networkID := chi.URLParam(r, "networkID")

	network, err := h.Networks.Get(networkID)
	if err != nil || network == nil {
		http.Error(w, "network not found", http.StatusNotFound)
		return
	}
	// Permit owners AND members to join the network as a client device.
	// v0.10.85 widened from owner-only to member-inclusive — same rationale
	// as CreateNode/Authorize. See CanEnrollNode in internal/authz/authz.go.
	var membership *db.NetworkMember
	if h.Members != nil {
		membership, _ = h.Members.GetMembership(networkID, user.ID)
	}
	if !authz.CanEnrollNode(user, network, membership) {
		http.Error(w, "network not found", http.StatusNotFound)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body struct {
		Hostname string `json:"hostname"`
		OS       string `json:"os"`
		Arch     string `json:"arch"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}

	nextIP, ok := allocNodeIP(w, h.Nodes, network)
	if !ok {
		return
	}

	agentToken := generateToken()
	nodeID := uuid.New().String()

	node := &db.Node{
		ID:         nodeID,
		NetworkID:  networkID,
		Hostname:   body.Hostname,
		OS:         body.OS,
		Arch:       body.Arch,
		NebulaIP:   nextIP.String(),
		AgentToken: agentToken,
		NodeType:   "node",
		Status:     "enrolled",
		CreatedBy:  user.ID,
	}
	if err := h.Nodes.Create(node); err != nil {
		http.Error(w, "failed to create node: "+err.Error(), http.StatusInternalServerError)
		return
	}

	nodeCert, err := pki.IssueCert(network.NebulaCACert, network.NebulaCAKey,
		fmt.Sprintf("node-%s", nodeID[:8]), nextIP, []string{"node"}, nodeCertDuration)
	if err != nil {
		http.Error(w, "failed to issue cert: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if err := h.Nodes.CompleteEnrollment(nodeID, nodeCert.CertPEM, nodeCert.KeyPEM, body.Hostname, body.OS, body.Arch); err != nil {
		http.Error(w, "failed to complete enrollment: "+err.Error(), http.StatusInternalServerError)
		return
	}

	logAudit(h.Audit, user.ID, "node.join", networkID, nodeID, map[string]any{"hostname": body.Hostname})

	dnsName := sanitizeDNSName(body.Hostname)
	h.Nodes.UpdateDNSName(nodeID, dnsName)
	if err := h.Nodes.UpdateAgentRealIP(nodeID, captureAgentIP(r)); err != nil {
		log.Printf("[enroll] failed to update agent IP for %s: %v", nodeID, err)
	}
	if h.NetworkManager != nil {
		h.NetworkManager.RefreshDNS(networkID)
	}

	serverIP, _ := pki.ServerAddress(network.NebulaSubnet)
	lighthousePort := 0
	if network.LighthousePort != nil {
		lighthousePort = int(*network.LighthousePort)
	}

	resp := map[string]interface{}{
		"nodeId":         nodeID,
		"caCert":         string(network.NebulaCACert),
		"nodeCert":       string(nodeCert.CertPEM),
		"nodeKey":        string(nodeCert.KeyPEM),
		"agentToken":     agentToken, // needed for cert renewal
		"serverIP":       serverIP.Addr().String(),
		"nebulaIP":       node.NebulaIP,
		"lighthousePort": lighthousePort,
		"dnsDomain":      network.DNSDomain,
	}
	if h.LighthouseHost != "" {
		resp["lighthouseHost"] = h.LighthouseHost
	}
	writeJSON(w, resp)
}

func generateToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// allocNodeIP gives the next mesh address of a network, or answers the
// request itself. A full network is a 409 with a JSON "error": the shape
// agents already read for a 409 (internal/client/local_api.go), so the user
// sees this message and not a server error.
func allocNodeIP(w http.ResponseWriter, nodes *db.NodeStore, network *db.Network) (netip.Prefix, bool) {
	index, err := nodes.NextNodeIndex(network.ID)
	if errors.Is(err, db.ErrNetworkFull) {
		writeJSONStatus(w, http.StatusConflict, map[string]string{
			"error": fmt.Sprintf("network %q is full: %v", network.Name, err),
		})
		return netip.Prefix{}, false
	}
	if err != nil {
		http.Error(w, "failed to allocate node IP: "+err.Error(), http.StatusInternalServerError)
		return netip.Prefix{}, false
	}
	ip, err := pki.NodeAddress(network.NebulaSubnet, index)
	if err != nil {
		http.Error(w, "failed to allocate node IP: "+err.Error(), http.StatusInternalServerError)
		return netip.Prefix{}, false
	}
	return ip, true
}

// mayStillEnroll reports whether the user who made an enrollment credential (a
// token, a device code they approved, a bundle) may bring a node into the
// network now. The machine that presents the credential has no session, so
// this is the only check of who stands behind it. A credential without a
// known maker is refused.
func mayStillEnroll(members *db.NetworkMemberStore, network *db.Network, creator string) (bool, error) {
	if creator == "" {
		return false, nil
	}
	var membership *db.NetworkMember
	if members != nil && creator != network.UserID {
		m, err := members.GetMembership(network.ID, creator)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		membership = m
	}
	return authz.CanEnrollNode(&db.UserProfile{ID: creator}, network, membership), nil
}
