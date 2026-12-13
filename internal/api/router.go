package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	httpSwagger "github.com/swaggo/http-swagger/v2"
	"github.com/swaggo/swag/v2"
	"github.com/trustos/hopssh/internal/auth"
	"github.com/trustos/hopssh/internal/db"
	"github.com/trustos/hopssh/internal/frontend"
)

// AllowedOrigins controls CORS. Empty = same-origin only (no Access-Control-Allow-Origin header).
// Set via --allowed-origins flag (comma-separated).
var AllowedOrigins []string

// writeTimeout wraps a handler with a write deadline for non-streaming endpoints.
func writeTimeout(timeout time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.TimeoutHandler(next, timeout, "request timeout")
	}
}

// cors handles CORS preflight and response headers.
func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			next.ServeHTTP(w, r)
			return
		}

		allowed := false
		for _, o := range AllowedOrigins {
			if o == "*" || o == origin {
				allowed = true
				break
			}
		}
		if !allowed {
			// Same-origin check: Origin must match Host.
			host := r.Host
			if origin == "http://"+host || origin == "https://"+host {
				allowed = true
			}
		}

		if !allowed {
			next.ServeHTTP(w, r)
			return
		}

		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Set("Vary", "Origin")

		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// ParseOriginsFlag splits a comma-separated origin string.
func ParseOriginsFlag(s string) []string {
	if s == "" {
		return nil
	}
	var origins []string
	for _, o := range strings.Split(s, ",") {
		o = strings.TrimSpace(o)
		if o != "" {
			origins = append(origins, o)
		}
	}
	return origins
}

func NewRouter(
	users *db.UserStore,
	sessions *db.SessionStore,
	authH *AuthHandler,
	oauthH *OAuthHandler,
	networkH *NetworkHandler,
	enrollH *EnrollHandler,
	proxyH *ProxyHandler,
	deviceH *DeviceHandler,
	bundleH *BundleHandler,
	renewH *RenewHandler,
	dnsH *DNSHandler,
	auditH *AuditHandler,
	distH *DistributionHandler,
	memberH *MemberHandler,
	inviteH *InviteHandler,
	eventsH *EventsHandler,
	netEventsH *NetworkEventsHandler,
	clipboardH *ClipboardHandler,
	firewallH *FirewallHandler,
) chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(cors)

	// Swagger UI. http-swagger reads the spec from swag v1's registry, and the
	// swagger package registers it with swag v2, so doc.json is served here
	// (it answered 500 from April to 2026-11-28; TestE2E_APIDocs).
	r.Get("/swagger/doc.json", func(w http.ResponseWriter, _ *http.Request) {
		doc, err := swag.ReadDoc()
		if err != nil {
			http.Error(w, "no API docs in this build", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Write([]byte(doc))
	})
	r.Get("/swagger/*", httpSwagger.WrapHandler)

	// Rate limiter for public auth endpoints: 10 requests/minute burst 20.
	publicRL := auth.NewRateLimiter(10, 20, time.Minute, TrustedProxy)
	wt := writeTimeout(30 * time.Second)

	// Public endpoints (rate limited + write timeout).
	r.With(publicRL.Limit, wt).Get("/api/auth/status", authH.Status)
	r.With(publicRL.Limit, wt).Post("/api/auth/register", authH.Register)
	r.With(publicRL.Limit, wt).Post("/api/auth/login", authH.Login)
	// GitHub OAuth (Phase 2A #3, roadmap). Status is always-on; the
	// start/callback hops short-circuit with 503 when GitHub credentials
	// aren't configured. Frontend uses /status to gate the "Continue
	// with GitHub" button so users never see a confusing 503.
	r.With(publicRL.Limit, wt).Get("/api/auth/oauth/status", oauthH.Status)
	r.With(publicRL.Limit, wt).Get("/api/auth/github/start", oauthH.StartGitHub)
	r.With(publicRL.Limit, wt).Get("/api/auth/github/callback", oauthH.CallbackGitHub)
	r.With(publicRL.Limit, wt).Post("/api/enroll", enrollH.Enroll)

	// Device flow (public — agent-initiated).
	// /api/device/code stays on the strict publicRL (abuse vector: cheap to
	// generate codes, expensive to clean up). /api/device/poll gets its own
	// generous limiter — RFC 8628 §3.5 mandates a poll interval (we return
	// 5s) which translates to 12 polls/min/agent. The strict 10/min publicRL
	// would 429 every onboarding flow ~100s in (when the burst-20 bucket
	// runs out). The deviceCode itself is single-use + 10min TTL + server-
	// controlled cadence, so per-IP limiting adds no real anti-abuse value.
	// 60/min is generous enough for shared-NAT homes with multiple agents
	// onboarding in parallel.
	devicePollRL := auth.NewRateLimiter(60, 120, time.Minute, TrustedProxy)
	r.With(publicRL.Limit, wt).Post("/api/device/code", deviceH.RequestCode)
	r.With(devicePollRL.Limit, wt).Post("/api/device/poll", deviceH.Poll)

	// Cert renewal + heartbeat (public — agent authenticates via bearer token).
	//
	// Phase HH: these MUST NOT share publicRL. Every enrollment on every
	// agent behind one NAT is in the same 10/min per-IP bucket, and a 429 on
	// /api/renew costs the network its certificate (incident 2026-11-18).
	// Both endpoints are bearer-token authenticated with a constant-time
	// compare, so a strict anonymous limit buys no anti-abuse value — this
	// limiter only caps runaway clients. 600/min ≈ 300 enrollments at the
	// 60s heartbeat cadence plus renewals. Tripwire:
	// TestRouter_AgentEndpointsNotOnPublicLimiter.
	agentRL := auth.NewRateLimiter(600, 1200, time.Minute, TrustedProxy)
	r.With(agentRL.Limit, wt).Post("/api/renew", renewH.Renew)
	r.With(agentRL.Limit, wt).Post("/api/heartbeat", renewH.Heartbeat)

	// Clipboard relay (public — agent authenticates via bearer token).
	// announce is rate-limited to a burst of 60/min per IP — clipboard
	// changes can fire faster than heartbeats during a copy storm.
	clipboardRL := auth.NewRateLimiter(60, 120, time.Minute, TrustedProxy)
	if clipboardH != nil {
		r.With(clipboardRL.Limit, wt).Post("/api/clipboard/announce", clipboardH.Announce)
		r.With(clipboardRL.Limit, wt).Get("/api/clipboard/poll", clipboardH.Poll)
		r.With(clipboardRL.Limit, wt).Get("/api/clipboard/{clipId}", clipboardH.Content)
	}

	// Bundle download (public — token is the auth).
	r.With(wt).Get("/api/bundles/{token}", bundleH.DownloadBundle)

	// Invite details (public — for accept page).
	r.With(publicRL.Limit, wt).Get("/api/invites/{code}", inviteH.GetInviteByCode)

	// Enrollment tokens, bundle links and joins a user makes: 30 a minute per
	// account, from any address. With db.MaxOpenTokens per network this
	// bounds what one account can open into a network.
	enrollRL := auth.NewRateLimiter(30, 30, time.Minute, TrustedProxy)

	// Authenticated endpoints.
	r.Group(func(r chi.Router) {
		r.Use(auth.RequireAuth(sessions, users))

		r.With(wt).Post("/api/auth/logout", authH.Logout)
		r.With(wt).Get("/api/auth/me", authH.Me)

		// Audit log.
		r.With(wt).Get("/api/audit", auditH.ListAuditLog)
		r.With(wt).Get("/api/networks/{networkID}/audit", auditH.ListNetworkAuditLog)

		// Networks.
		r.With(wt).Post("/api/networks", networkH.CreateNetwork)
		r.With(wt).Get("/api/networks", networkH.ListNetworks)
		r.With(wt).Get("/api/networks/{networkID}", networkH.GetNetwork)
		r.With(wt).Delete("/api/networks/{networkID}", networkH.DeleteNetwork)

		// Nodes. Add Node, a bundle and a join are limited per user: each
		// is a way into the network, and a node takes an address.
		r.With(enrollRL.LimitByUser, wt).Post("/api/networks/{networkID}/nodes", enrollH.CreateNode)
		r.With(wt).Get("/api/networks/{networkID}/enrollment-tokens", enrollH.ListEnrollmentTokens)
		r.With(wt).Delete("/api/networks/{networkID}/enrollment-tokens/{tokenID}", enrollH.RevokeEnrollmentToken)
		r.With(wt).Get("/api/networks/{networkID}/nodes", proxyH.ListNodes)

		// Node management.
		r.With(wt).Patch("/api/networks/{networkID}/nodes/{nodeID}", proxyH.RenameNode)
		r.With(wt).Put("/api/networks/{networkID}/nodes/{nodeID}/capabilities", proxyH.UpdateCapabilities)
		// Roadmap #5 — Subnet routing. Owner-only PUT replaces the full
		// route list for the named node; empty list clears the routes.
		// Routes are pushed to the agent in the next heartbeat response.
		r.With(wt).Put("/api/networks/{networkID}/nodes/{nodeID}/routes", proxyH.UpdateRoutes)
		// Exit nodes (docs/wiki/decisions/exit-nodes.md): offer a node as
		// one, and choose the one a node sends its internet traffic through.
		r.With(wt).Put("/api/networks/{networkID}/nodes/{nodeID}/exit-node", proxyH.SetExitOffer)
		r.With(wt).Put("/api/networks/{networkID}/nodes/{nodeID}/exit-node-use", proxyH.SetExitUse)
		r.With(wt).Delete("/api/networks/{networkID}/nodes/{nodeID}", proxyH.DeleteNode)
		r.With(wt).Post("/api/networks/{networkID}/nodes/prune", proxyH.PruneOfflineNodes)

		// Node proxy (health has timeout; shell + exec are streaming — no timeout).
		r.With(wt).Get("/api/networks/{networkID}/nodes/{nodeID}/health", proxyH.NodeHealth)
		r.Get("/api/networks/{networkID}/nodes/{nodeID}/shell", proxyH.NodeShell)
		r.Post("/api/networks/{networkID}/nodes/{nodeID}/exec", proxyH.NodeExec)

		// Port forwards.
		r.With(wt).Post("/api/networks/{networkID}/nodes/{nodeID}/port-forwards", proxyH.StartPortForward)
		r.With(wt).Delete("/api/networks/{networkID}/port-forwards/{fwdID}", proxyH.StopPortForward)
		r.With(wt).Get("/api/networks/{networkID}/port-forwards", proxyH.ListPortForwards)

		// HTTP proxy to node-local services (streaming — no timeout).
		r.HandleFunc("/api/networks/{networkID}/nodes/{nodeID}/proxy/{port}/*", proxyH.NodeProxy)

		// Device flow (browser-side authorization).
		r.With(wt).Post("/api/device/authorize", deviceH.Authorize)
		r.With(wt).Get("/api/device/verify/{code}", deviceH.VerifyCode)

		// Client join (issue "user" cert for laptops/phones).
		r.With(enrollRL.LimitByUser, wt).Post("/api/networks/{networkID}/join", enrollH.JoinNetwork)

		// DNS records.
		r.With(wt).Get("/api/networks/{networkID}/dns", dnsH.ListDNSRecords)
		r.With(wt).Post("/api/networks/{networkID}/dns", dnsH.CreateDNSRecord)
		r.With(wt).Delete("/api/networks/{networkID}/dns/{recordID}", dnsH.DeleteDNSRecord)

		// Enrollment bundles.
		r.With(enrollRL.LimitByUser, wt).Post("/api/networks/{networkID}/bundles", bundleH.CreateBundle)

		// Members.
		r.With(wt).Get("/api/networks/{networkID}/members", memberH.ListMembers)
		r.With(wt).Delete("/api/networks/{networkID}/members/{memberID}", memberH.RemoveMember)

		// Real-time events (WebSocket — no timeout, streaming).
		r.Get("/api/networks/{networkID}/events", eventsH.Connect)

		// Persistent activity log (history of events that already fired
		// through the WebSocket). Supports since/type/limit query params.
		r.With(wt).Get("/api/networks/{networkID}/events/history", netEventsH.ListHistory)

		// Invites.
		r.With(wt).Post("/api/networks/{networkID}/invites", inviteH.CreateInvite)
		r.With(wt).Get("/api/networks/{networkID}/invites", inviteH.ListInvites)
		r.With(wt).Delete("/api/networks/{networkID}/invites/{inviteID}", inviteH.DeleteInvite)
		r.With(wt).Post("/api/invites/{code}/accept", inviteH.AcceptInvite)

		// Firewall rules of a network, and the rule sets its owner shares
		// between networks (docs/wiki/decisions/firewall-rule-sets.md).
		r.With(wt).Get("/api/networks/{networkID}/firewall", firewallH.GetNetworkFirewall)
		r.With(wt).Get("/api/networks/{networkID}/nodes/{nodeID}/firewall", firewallH.GetNodeFirewall)
		r.With(wt).Put("/api/networks/{networkID}/firewall", firewallH.UpdateNetworkFirewall)
		r.With(wt).Put("/api/networks/{networkID}/firewall/sets/{setID}", firewallH.AttachFirewallSet)
		r.With(wt).Delete("/api/networks/{networkID}/firewall/sets/{setID}", firewallH.DetachFirewallSet)
		r.With(wt).Get("/api/firewall/sets", firewallH.ListFirewallSets)
		r.With(wt).Post("/api/firewall/sets", firewallH.CreateFirewallSet)
		r.With(wt).Put("/api/firewall/sets/{setID}", firewallH.UpdateFirewallSet)
		r.With(wt).Delete("/api/firewall/sets/{setID}", firewallH.DeleteFirewallSet)
	})

	// Health check for container orchestrators (no auth, no rate limit).
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("ok"))
	})

	// Distribution: install script, binary downloads, version (public, no auth).
	r.Get("/install.sh", distH.InstallScript)
	r.Get("/install.ps1", distH.InstallWindowsScript)
	r.Get("/version", distH.Version)
	r.Get("/download/SHA256SUMS", distH.DownloadChecksums)
	r.Get("/download/SHA256SUMS.minisig", distH.DownloadSignature)
	r.Get("/download/desktop/{asset}", distH.DownloadDesktop)
	r.Get("/desktop/update", distH.DesktopUpdate)
	r.Get("/install-mac.sh", distH.InstallDesktopScript)
	r.Get("/download/{binary}", distH.Download)

	// Serve frontend SPA (catch-all — must be last).
	r.NotFound(frontend.Handler().ServeHTTP)

	return r
}
