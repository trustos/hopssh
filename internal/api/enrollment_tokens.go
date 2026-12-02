package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/trustos/hopssh/internal/auth"
	"github.com/trustos/hopssh/internal/authz"
	"github.com/trustos/hopssh/internal/db"
)

// tokenAccess is the caller's role in the network of the request; false,
// after a 404, when they may not see it.
func (h *EnrollHandler) tokenAccess(w http.ResponseWriter, r *http.Request) (*db.UserProfile, authz.Access, bool) {
	user := auth.UserFromContext(r.Context())
	networkID := chi.URLParam(r, "networkID")
	network, err := h.Networks.Get(networkID)
	if err != nil || network == nil {
		http.Error(w, "network not found", http.StatusNotFound)
		return nil, authz.Access{}, false
	}
	var membership *db.NetworkMember
	if h.Members != nil {
		membership, _ = h.Members.GetMembership(networkID, user.ID)
	}
	access := authz.CheckAccess(user, network, membership)
	if !access.CanView() {
		http.Error(w, "network not found", http.StatusNotFound)
		return nil, authz.Access{}, false
	}
	return user, access, true
}

// ListEnrollmentTokens lists the network's unused enrollment tokens and
// bundle links: all of them for the owner and admins, their own for a member.
// The secrets are never listed.
// @Summary      List unused enrollment tokens
// @Description  Tokens and bundle links no device has used yet, newest first. The owner and admins see all of them; a member sees their own.
// @Tags         nodes
// @Security     BearerAuth
// @Produce      json
// @Param        networkID path string true "Network ID"
// @Success      200 {array} EnrollmentTokenResponse
// @Failure      404 {object} ErrorResponse "Network not found"
// @Router       /api/networks/{networkID}/enrollment-tokens [get]
func (h *EnrollHandler) ListEnrollmentTokens(w http.ResponseWriter, r *http.Request) {
	user, access, ok := h.tokenAccess(w, r)
	if !ok {
		return
	}
	tokens, err := h.Tokens.ListForNetwork(chi.URLParam(r, "networkID"))
	if err != nil {
		http.Error(w, "failed to list enrollment tokens", http.StatusInternalServerError)
		return
	}
	resp := []EnrollmentTokenResponse{}
	for _, t := range tokens {
		mine := t.CreatedBy == user.ID
		if !mine && !access.CanAdmin() {
			continue
		}
		resp = append(resp, EnrollmentTokenResponse{
			ID: t.ID, Kind: t.Kind, CreatedBy: t.CreatedBy,
			CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, Mine: mine,
		})
	}
	writeJSON(w, resp)
}

// RevokeEnrollmentToken deletes an unused enrollment token or bundle link:
// any of the network's for the owner and admins, their own for a member.
// @Summary      Revoke an enrollment token
// @Description  The token or bundle link can no longer be used. One that is not there (any more) is a 204.
// @Tags         nodes
// @Security     BearerAuth
// @Param        networkID path string true "Network ID"
// @Param        tokenID path string true "Token ID"
// @Success      204
// @Failure      403 {object} ErrorResponse "Another member's token"
// @Failure      404 {object} ErrorResponse "Network not found"
// @Router       /api/networks/{networkID}/enrollment-tokens/{tokenID} [delete]
func (h *EnrollHandler) RevokeEnrollmentToken(w http.ResponseWriter, r *http.Request) {
	user, access, ok := h.tokenAccess(w, r)
	if !ok {
		return
	}
	networkID := chi.URLParam(r, "networkID")
	tokenID := chi.URLParam(r, "tokenID")
	tok, err := h.Tokens.Get(tokenID)
	if err != nil {
		http.Error(w, "failed to read the token", http.StatusInternalServerError)
		return
	}
	if tok == nil || tok.NetworkID != networkID {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if tok.CreatedBy != user.ID && !access.CanAdmin() {
		http.Error(w, "only its maker or an admin can revoke this token", http.StatusForbidden)
		return
	}
	deleted, err := h.Tokens.Revoke(networkID, tokenID)
	if err != nil {
		http.Error(w, "failed to revoke the token", http.StatusInternalServerError)
		return
	}
	if deleted {
		logAudit(h.Audit, user.ID, "enrollment_token.revoke", networkID, "",
			map[string]any{"tokenId": tokenID, "kind": tok.Kind, "createdBy": tok.CreatedBy})
	}
	w.WriteHeader(http.StatusNoContent)
}
