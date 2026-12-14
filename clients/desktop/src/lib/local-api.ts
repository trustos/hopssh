/**
 * TypeScript client for the hop-agent local HTTP API (loopback only,
 * bearer-token auth). Mirrors cmd/agent/local_api.go endpoints exactly.
 *
 * The Tauri Rust shell scrapes the HOPSSH_LOCAL_API:<host:port>:<token>
 * line from the agent's stdout when it spawns it as a sidecar; the shell
 * exposes that endpoint+token to the WebView via Tauri commands. In dev
 * (vite-only mode without Tauri), set VITE_HOPSSH_API + VITE_HOPSSH_TOKEN
 * env vars to talk to a manually-launched agent.
 */

import { invoke } from '@tauri-apps/api/core';
import { EVENT_SILENCE_MS, silenceTimer } from './event-silence';

let cached: { base: string; token: string } | null = null;

async function readEnvFromTauri(): Promise<{ base: string; token: string } | null> {
  // We treat the absence of __TAURI__ on window as "browser dev mode".
  if (!('__TAURI_INTERNALS__' in window)) return null;
  try {
    const ep = await invoke<{ host: string; token: string }>('local_api_endpoint');
    return { base: `http://${ep.host}`, token: ep.token };
  } catch (e) {
    console.error('local_api_endpoint Tauri command failed:', e);
    return null;
  }
}

function readEnvFromVite(): { base: string; token: string } | null {
  const base = (import.meta.env.VITE_HOPSSH_API as string | undefined)?.trim();
  const token = (import.meta.env.VITE_HOPSSH_TOKEN as string | undefined)?.trim();
  if (base && token) return { base, token };
  return null;
}

async function endpoint(): Promise<{ base: string; token: string }> {
  if (cached) return cached;
  const fromTauri = await readEnvFromTauri();
  if (fromTauri) {
    cached = fromTauri;
    return cached;
  }
  const fromVite = readEnvFromVite();
  if (fromVite) {
    cached = fromVite;
    return cached;
  }
  throw new Error(
    'No agent endpoint configured. Set VITE_HOPSSH_API + VITE_HOPSSH_TOKEN in .env.local for browser dev, or run via `npm run tauri:dev`.'
  );
}

/**
 * resetCachedEndpoint clears the module-level endpoint cache so the
 * next request() / subscribeEvents call re-runs the Tauri command
 * and picks up a freshly-published endpoint.
 *
 * Must be called whenever the underlying agent process changes — the
 * Settings → "Keep connected in the background" toggle invokes
 * `convert_to_system_service` / `revert_to_bundled` which SIGKILL the
 * old hop-agent and bring up a new one at a different loopback port.
 * Without this, the JS layer keeps fetching the dead port and the UI
 * shows "agent unreachable" even though a healthy agent is running
 * on the new port.
 *
 * Wired in stores.svelte.ts via a Tauri event listener for
 * `agent-ready` (emitted by the Rust shell whenever it transitions
 * to a new endpoint).
 */
export function resetCachedEndpoint(): void {
  cached = null;
}

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message);
    this.name = 'ApiError';
  }
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const { base, token } = await endpoint();
  const headers: Record<string, string> = {
    Authorization: `Bearer ${token}`
  };
  if (body !== undefined) headers['Content-Type'] = 'application/json';

  let res: Response;
  try {
    res = await fetch(`${base}${path}`, {
      method,
      headers,
      body: body !== undefined ? JSON.stringify(body) : undefined
    });
  } catch (e) {
    // Network-level fetch failure (TypeError "Failed to fetch") usually
    // means the cached endpoint points at a dead loopback port — e.g.
    // the bundled child got SIGKILLed by convert_to_system_service and
    // the agent-ready event is in flight but hasn't been processed yet.
    // Clear the cache so the next request() re-runs the Tauri command
    // and picks up the new endpoint. Caller-visible behavior is the
    // same (this throws), but the NEXT call self-heals.
    cached = null;
    throw e;
  }

  if (!res.ok) {
    let msg = res.statusText;
    try {
      const text = await res.text();
      try {
        msg = JSON.parse(text).error || text || msg;
      } catch {
        msg = text.trim() || msg;
      }
    } catch {
      // ignore
    }
    throw new ApiError(res.status, msg);
  }

  if (res.status === 204) return undefined as T;
  if (res.headers.get('Content-Type')?.includes('application/json')) {
    return (await res.json()) as T;
  }
  return undefined as T;
}

// --- Types (must match Go cmd/agent/local_api.go) ---

export interface EnrollmentStatus {
  name: string;
  endpoint: string;
  nodeId: string;
  // networkId is the server-side UUID for this enrollment's network.
  // Phase II.3 (v0.11.3): populated lazily from the heartbeat
  // response. The Terminal button uses this to build the dashboard's
  // /terminal/{networkId}/{nodeId} URL.
  networkId?: string;
  dnsDomain?: string;
  tunMode?: string;
  listenPort?: number;
  meshIp?: string;
  nebulaIp?: string;
  certExpiresIn?: string;
  certNotAfter?: string;
  // True when the certificate is valid and this device reaches the
  // lighthouse. The peer counts leave the lighthouse out.
  connected: boolean;
  peersDirect: number;
  peersRelayed: number;
  lastError?: string;
  // The user switched this network off (Disconnect); nothing starts it again
  // before a Connect. Its lastError, if any, is no fault (an agent before
  // this field never sends it).
  switchedOff?: boolean;
  // Whether this device reaches the lighthouse, while the network runs
  // (agents from v0.11.36): since and lastHeard are unix seconds.
  lighthouse?: { state: 'reached' | 'connecting' | 'unreachable'; since?: number; lastHeard?: number };
  // Phase L: per-(device, network) opt-in for clipboard sync. Off
  // by default; flipped via local.setClipboardSync(). Toggle takes
  // effect on the next agent restart in v1.
  clipboardSync?: boolean;
  // The switch "Block incoming from other devices": while on, other
  // devices of the network can't open connections to this one, whatever
  // the network's rules say; hopssh's own connection and ping still get
  // in. Flipped via local.setBlockIncoming(), applied at once.
  blockIncoming?: boolean;
  // This device's exit node on this network (agents with exit nodes; absent
  // before). See ExitNodeStatus. Set via local.setExitNode().
  exitNode?: ExitNodeStatus;
}

// One exit node of a network, as this device may pick it.
export interface ExitChoice {
  nodeId: string;
  name: string;
  state: 'ready' | 'offline';
}

// The exit nodes of one network, from this device's side. offered / serving:
// an admin offers this device as an exit node / it forwards now; reason says
// why not. via: the exit this device uses ("" for none). State "offline" or
// "gone" blocks the device's internet: until the exit is back (offline), or
// until the user turns it off or picks another (gone). "failed": the choice
// could not be applied on this device; error says why.
export interface ExitNodeStatus {
  offered: boolean;
  serving: boolean;
  reason: 'userspace' | 'windows' | 'no-nat-tool' | 'incoming-blocked' | 'failed' | 'other' | '';
  via: string;
  viaName: string;
  state: 'ready' | 'offline' | 'gone' | 'failed' | '';
  error?: string;
  choices?: ExitChoice[] | null;
}

export interface ParallelInstall {
  launchDaemon: boolean;
  legacyConfigDir: boolean;
}

export interface LocalStatus {
  version: string;
  commit: string;
  os: string;
  arch: string;
  configDir: string;
  serviceStatus?: string;
  // hostname is the device's os.Hostname(). Phase EE F2: surfaced so
  // the UI can render the device-identity affordance ("device: X ·
  // endpoint: Y").
  hostname?: string;
  // runMode is "bundled" (.app spawns its own child) or "system"
  // (talks to a launchd LaunchDaemon agent). Drives the "Run in the
  // background" toggle in Settings.
  runMode?: 'bundled' | 'system';
  enrollments: EnrollmentStatus[];
  parallelInstall?: ParallelInstall;
}

export interface PeerDetail {
  vpnAddr: string;
  direct: boolean;
  remoteAddr?: string;
  rttMs?: number;
  // Human-readable identifiers populated from the server's heartbeat
  // peerInfo field. Optional (older agents/servers omit). Connected.svelte
  // shows `name` as the primary label and surfaces dnsHostname /
  // customDnsNames only in kernel-tun (system) mode where the OS
  // resolver can actually resolve them.
  name?: string;
  dnsHostname?: string;
  customDnsNames?: string[];
  // os is the peer's runtime.GOOS ("darwin", "linux", "windows", etc.).
  // Phase II.2 (v0.11.2): drives the per-peer OS label in Connected.svelte
  // (text-only, matches the dashboard's network-detail OS column).
  os?: string;
  // nodeId is the peer's server-side UUID. Phase II.3 (v0.11.3):
  // used by the Terminal button to construct the dashboard's
  // /terminal/{networkId}/{nodeId} URL.
  nodeId?: string;
  // isLighthouse marks a peer as a lighthouse for this network.
  // Lighthouses are control-plane infrastructure — the UI labels the
  // row "Lighthouse" instead of the bare IP and hides the Terminal
  // button.
  isLighthouse?: boolean;
}

// A device of the network, as the agent lists it in /local/peers
// (deviceEntry in internal/client/local_api.go): every device the server
// named, plus any address with a tunnel the server has not named yet.
export interface DeviceEntry {
  vpnAddr: string;
  name?: string;
  dnsHostname?: string;
  customDnsNames?: string[];
  os?: string;
  arch?: string;
  version?: string;
  nodeId?: string;
  // The server's word: "online" or "offline".
  status?: string;
  // Unix seconds on this device's clock: the agent converts the server's
  // times before it lists them, so "last seen N ago" needs no conversion here.
  lastSeenAt?: number;
  createdAt?: number;
  // The address the device last checked in from with the server (its
  // internet or LAN address). Omitted when the server has none.
  physicalIp?: string;
  // This device's tunnel to it.
  path: 'direct' | 'relayed' | 'none';
  remoteAddr?: string;
  rttMs?: number;
  // "connected" (a tunnel), "connecting", "unreachable" (online at the
  // server, tried, no tunnel: reason "never" or "lost"), "offline".
  state: 'connected' | 'connecting' | 'unreachable' | 'offline';
  reason?: 'never' | 'lost';
  tries?: number;
  lastConnectedAt?: number;
}

export interface PeersResponse {
  enrollment: string;
  connected: boolean;
  direct: number;
  relayed: number;
  // The tunnels (the lighthouse's included, marked isLighthouse).
  peers: PeerDetail[];
  // Every device; agents before v0.11.36 leave it out.
  devices?: DeviceEntry[];
}

export interface DeviceFlowStartResp {
  deviceCode: string;
  userCode: string;
  verificationUrl: string;
  expiresIn: number;
  interval: number;
}

export interface DeviceFlowPollResp {
  status: 'pending' | 'expired' | 'complete' | 'error';
  message?: string;
  enrollment?: string;
  // v0.10.85+: when status === 'complete', `connected` reflects whether
  // the agent's auto-connect (bring the mesh up immediately) actually
  // succeeded. False means the cert is on disk and the registry has the
  // entry, but the mesh did NOT come up — the UI should surface a Retry
  // CTA rather than reporting "Connected". `connectError` is the
  // underlying error message, suitable for display to the user.
  connected?: boolean;
  connectError?: string;
}

export interface LocalEvent {
  time: string;
  type: string;
  data: Record<string, unknown>;
}

// --- Endpoints ---

export const local = {
  health: () => request<{ ok: boolean; version: string; commit: string }>('GET', '/local/health'),
  status: () => request<LocalStatus>('GET', '/local/status'),
  peers: (enrollment?: string) =>
    request<PeersResponse>(
      'GET',
      `/local/peers${enrollment ? `?enrollment=${encodeURIComponent(enrollment)}` : ''}`
    ),
  enrollDeviceFlowStart: (opts: { endpoint?: string; name?: string; tunMode?: string }) =>
    request<DeviceFlowStartResp>('POST', '/local/enroll/device-flow/start', opts),
  enrollDeviceFlowPoll: (deviceCode: string) =>
    request<DeviceFlowPollResp>('POST', '/local/enroll/device-flow/poll', { deviceCode }),
  enrollToken: (opts: { token: string; endpoint?: string; name?: string; tunMode?: string }) =>
    request<{ enrollment: string }>('POST', '/local/enroll/token', opts),
  leave: (enrollmentName: string) =>
    request<{ removed: string; restartRequired: boolean }>(
      'POST',
      '/local/leave',
      { enrollment: enrollmentName }
    ),
  connect: (enrollmentName: string) =>
    request<{ status: string }>(
      'POST',
      `/local/connect?enrollment=${encodeURIComponent(enrollmentName)}`
    ),
  disconnect: (enrollmentName: string) =>
    request<void>(
      'POST',
      `/local/disconnect?enrollment=${encodeURIComponent(enrollmentName)}`
    ),
  setClipboardSync: (enrollmentName: string, enabled: boolean) =>
    request<{ enrollment: string; clipboardSync: boolean; restartRequired: boolean }>(
      'POST',
      '/local/clipboard-sync',
      { enrollment: enrollmentName, enabled }
    ),
  // applied is false when the network is not running (its next start
  // has it) or could not take it now; error then says why.
  setBlockIncoming: (enrollmentName: string, enabled: boolean) =>
    request<{ enrollment: string; blockIncoming: boolean; applied: boolean; error?: string }>(
      'POST',
      '/local/block-incoming',
      { enrollment: enrollmentName, enabled }
    ),
  // via "" turns the choice off. applied is false when the choice is not in
  // effect yet; error then says why. 409: this device is itself an exit node,
  // so it cannot use one (an ApiError with that status).
  setExitNode: (enrollmentName: string, via: string) =>
    request<{ enrollment: string; via: string; applied: boolean; error?: string }>(
      'POST',
      '/local/exit-node',
      { enrollment: enrollmentName, via }
    )
  // NOTE: a `local.forceRenew(name)` method existed briefly in
  // v0.10.80 (Phase P4) and was removed in v0.10.81. Renewal is fully
  // automatic — timer-driven loop + Phase P2 watchdog (auto-recover
  // from silent goroutine deaths) + Phase Q FS watcher (auto-re-attach
  // when daemon respawns). The agent-side POST /local/renew endpoint
  // stays for future debug/support tooling but has no JS surface in
  // the default UI.
};

/**
 * Subscribe to the agent's SSE event stream. Calls onEvent for every
 * frame. Returns a cancel function. Auto-reconnects on transport errors
 * with exponential backoff.
 */
export async function subscribeEvents(
  onEvent: (ev: LocalEvent) => void,
  onStatus?: (online: boolean) => void
): Promise<() => void> {
  let cancelled = false;
  let aborter: AbortController | null = null;
  let backoff = 500;

  async function loop() {
    while (!cancelled) {
      try {
        const { base, token } = await endpoint();
        const ac = new AbortController();
        aborter = ac;
        // A frozen agent can accept the connection and never answer, so the
        // wait for the headers is bounded too: silence aborts the request, and
        // the catch below reconnects.
        const silence = silenceTimer(EVENT_SILENCE_MS, () => ac.abort());
        try {
          const res = await fetch(`${base}/local/events`, {
            headers: { Authorization: `Bearer ${token}` },
            signal: ac.signal
          });
          if (!res.ok || !res.body) {
            throw new Error(`SSE HTTP ${res.status}`);
          }
          onStatus?.(true);
          backoff = 500;

          const reader = res.body.getReader();
          const decoder = new TextDecoder();
          let buf = '';
          for (;;) {
            const { done, value } = await reader.read();
            if (done) break;
            silence.touch();
            buf += decoder.decode(value, { stream: true });
            // SSE frames are separated by \n\n.
            let idx;
            while ((idx = buf.indexOf('\n\n')) >= 0) {
              const frame = buf.slice(0, idx);
              buf = buf.slice(idx + 2);
              const line = frame.split('\n').find((l) => l.startsWith('data:'));
              if (!line) continue;
              try {
                const ev = JSON.parse(line.slice(5).trim()) as LocalEvent;
                onEvent(ev);
              } catch {
                // ignore malformed frame
              }
            }
          }
        } finally {
          silence.stop();
        }
      } catch (e) {
        if (cancelled) return;
        // Same defensive cache-reset as request(): if the cached
        // endpoint is stale (e.g. the agent we were talking to just
        // got replaced by Run-in-the-background's convert), clear it
        // so the next loop iteration re-runs the Tauri command.
        cached = null;
        onStatus?.(false);
        // v0.10.89 (Phase X): proactively kick the Rust shell to
        // re-probe the system-agent endpoint. Without this, when the
        // LaunchDaemon restarts (dev-deploy, kickstart, daemon flap)
        // and rotates its loopback port, the Rust shell's
        // state.endpoint stays pointed at the dead OLD port — the
        // file-change watcher in agent.rs SHOULD catch the rewrite
        // but in practice misses some atomic-rename writes on macOS
        // kqueue, leaving the .app stuck. retry_attach_system_agent
        // (now endpoint-alive aware) detects the stale endpoint and
        // re-attaches, then emits agent-ready which resets THIS
        // loop's stale cached endpoint and re-subscribes SSE on the
        // NEW port. End-to-end recovery in ~5s without user action.
        // Tauri-only — no-op in browser dev mode.
        if (typeof window !== 'undefined' && '__TAURI_INTERNALS__' in window) {
          try {
            await invoke('retry_attach_system_agent');
          } catch {
            // benign — bundled mode (no system mirror), or daemon
            // really is down. The exponential backoff keeps trying.
          }
        }
        await new Promise((r) => setTimeout(r, backoff));
        backoff = Math.min(backoff * 2, 10_000);
      }
    }
  }

  loop();

  return () => {
    cancelled = true;
    aborter?.abort();
  };
}
