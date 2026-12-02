package api

import (
	"archive/tar"
	"compress/gzip"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/trustos/hopssh/internal/auth"
	"github.com/trustos/hopssh/internal/authz"
	"github.com/trustos/hopssh/internal/db"
	"github.com/trustos/hopssh/internal/pki"
)

const (
	bundleCertDuration = 24 * time.Hour // short-lived, auto-renewed by agent
	bundleTokenTTL     = 15 * time.Minute
)

// BundleHandler manages enrollment bundle generation and download.
type BundleHandler struct {
	Networks       *db.NetworkStore
	Nodes          *db.NodeStore
	Tokens         *db.EnrollmentTokenStore
	Members        *db.NetworkMemberStore
	Endpoint       string
	LighthouseHost string
	Audit          *db.AuditStore
	EventHub       *EventHub             // optional: live events
	Events         *db.NetworkEventStore // optional: the activity log
}

// CreateBundle generates a single-use download link for a bundle. It writes
// no node and takes no address: the node is written when the link is fetched.
// Authenticated endpoint.
// @Summary      Create enrollment bundle
// @Description  Generates a single-use download URL, valid for 15 minutes, for a tarball containing all certs and config. The node, with the id answered here, is created when the tarball is downloaded.
// @Tags         enrollment
// @Security     BearerAuth
// @Produce      json
// @Param        networkID path string true "Network ID"
// @Success      201 {object} BundleResponse
// @Failure      404 {object} ErrorResponse
// @Failure      409 {object} ErrorResponse "No free address, or too many unused tokens"
// @Failure      429 {string} string "Too many tokens made in the last minute"
// @Router       /api/networks/{networkID}/bundles [post]
func (h *BundleHandler) CreateBundle(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	networkID := chi.URLParam(r, "networkID")

	network, err := h.Networks.Get(networkID)
	if err != nil || network == nil || !authz.CanAccessNetwork(user, network) {
		http.Error(w, "network not found", http.StatusNotFound)
		return
	}

	tok, secret, ok := newEnrollmentToken(w, h.Tokens, h.Nodes, network, user.ID, db.TokenKindBundle, bundleTokenTTL)
	if !ok {
		return
	}
	// The token's id is the id the node will have.
	logAudit(h.Audit, user.ID, "bundle.create", networkID, tok.ID, nil)

	writeJSONStatus(w, http.StatusCreated, map[string]interface{}{
		"bundleUrl": fmt.Sprintf("%s/api/bundles/%s", h.Endpoint, secret),
		"nodeId":    tok.ID,
		"expiresIn": int(time.Until(time.Unix(tok.ExpiresAt, 0)).Seconds()),
	})
}

// DownloadBundle serves the tarball for a given download token.
// Public endpoint — the token IS the auth.
// @Summary      Download enrollment bundle
// @Description  Downloads a pre-generated tarball containing agent certs and config. Single-use, expires after 15 minutes.
// @Tags         enrollment
// @Produce      application/gzip
// @Param        token path string true "Download token"
// @Success      200 {file} file "Tarball"
// @Failure      404 {object} ErrorResponse
// @Router       /api/bundles/{token} [get]
func (h *BundleHandler) DownloadBundle(w http.ResponseWriter, r *http.Request) {
	// Refuse to serve private key material over plain HTTP.
	if r.TLS == nil && !(TrustedProxy && r.Header.Get("X-Forwarded-Proto") == "https") {
		http.Error(w, "bundle download requires HTTPS", http.StatusForbidden)
		return
	}

	token := chi.URLParam(r, "token")

	const gone = "bundle not found, already downloaded, or expired"
	tok, err := h.Tokens.Lookup(token, db.TokenKindBundle)
	if err != nil {
		http.Error(w, "failed to read the bundle", http.StatusInternalServerError)
		return
	}
	if tok == nil {
		http.Error(w, gone, http.StatusNotFound)
		return
	}
	network, err := h.Networks.Get(tok.NetworkID)
	if err != nil || network == nil {
		http.Error(w, "network not found", http.StatusInternalServerError)
		return
	}
	// A bundle is worth what its maker may do now.
	creator := tok.CreatedBy
	if ok, err := mayStillEnroll(h.Members, network, creator); err != nil {
		http.Error(w, "failed to read the network", http.StatusInternalServerError)
		return
	} else if !ok {
		http.Error(w, gone, http.StatusNotFound)
		return
	}
	firewallPreset, err := h.Networks.FirewallPreset(network.ID)
	if err != nil {
		http.Error(w, "failed to read the network", http.StatusInternalServerError)
		return
	}
	// The node, its address and its cert are written in the transaction that
	// uses the link, and only then.
	node := &db.Node{
		ID:         tok.ID,
		NetworkID:  network.ID,
		AgentToken: generateToken(),
		CreatedBy:  creator,
	}
	if err := h.Nodes.CreateEnrolled(node, func(tx *sql.Tx) error { return h.Tokens.ConsumeIn(tx, tok.ID) },
		issueNodeCert(network, node.ID, bundleCertDuration)); err != nil {
		writeEnrollError(w, network, err, http.StatusNotFound, gone)
		return
	}
	// Whoever has the URL fetches it: the entry names who made the bundle.
	logAudit(h.Audit, creator, "bundle.download", node.NetworkID, node.ID, map[string]any{"ip": captureAgentIP(r)})
	// The node exists from now on; an open dashboard learns of it as of one
	// that joined with a token.
	if h.EventHub != nil {
		h.EventHub.Publish(node.NetworkID, Event{Type: "node.enrolled", Data: map[string]string{"nodeId": node.ID}})
	}
	if h.Events != nil {
		targetID := node.ID
		h.Events.Record(node.NetworkID, "node.enrolled", &targetID, nil, jsonDetails(map[string]any{"via": "bundle"}))
	}

	serverIP, _ := pki.ServerAddress(network.NebulaSubnet)
	lighthousePort := 0
	if network.LighthousePort != nil {
		lighthousePort = int(*network.LighthousePort)
	}

	// Build the config file content.
	lighthouseHostJSON := ""
	if h.LighthouseHost != "" {
		lighthouseHostJSON = fmt.Sprintf(",\n  \"lighthouseHost\": %q", h.LighthouseHost)
	}
	config := fmt.Sprintf(`{
  "nodeId": %q,
  "networkId": %q,
  "agentToken": %q,
  "serverIP": %q,
  "nebulaIP": %q,
  "lighthousePort": %d,
  "dnsDomain": %q,
  "firewall": %q,
  "endpoint": %q%s
}
`, node.ID, node.NetworkID, node.AgentToken, serverIP.Addr().String(), node.NebulaIP, lighthousePort, network.DNSDomain, firewallPreset, h.Endpoint, lighthouseHostJSON)

	// Write tarball.
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=hop-bundle-%s.tar.gz", node.ID[:8]))

	gz := gzip.NewWriter(w)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()

	addFile := func(name string, data []byte, mode int64) error {
		if err := tw.WriteHeader(&tar.Header{
			Name: name,
			Mode: mode,
			Size: int64(len(data)),
		}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}

	files := []struct {
		name string
		data []byte
		mode int64
	}{
		{"etc/hop-agent/ca.crt", network.NebulaCACert, 0644},
		{"etc/hop-agent/node.crt", node.NebulaCert, 0644},
		{"etc/hop-agent/node.key", node.NebulaKey, 0600},
		{"etc/hop-agent/token", []byte(node.AgentToken), 0600},
		{"etc/hop-agent/config.json", []byte(config), 0600},
	}
	for _, f := range files {
		if err := addFile(f.name, f.data, f.mode); err != nil {
			log.Printf("[bundles] tarball write error for %s: %v", f.name, err)
			return
		}
	}
}
