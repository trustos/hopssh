// What the window says about a network and its devices: the one line under a
// network's name, each device's dot, the words on its row and the text on
// hover, and the order of the list. Tested by frontend/tests/desktop-status.test.mjs.
//
// One status per network and three dots per device, the reason on hover
// (docs/wiki/decisions/desktop-status-and-device-list.md). No counts: the list
// says who is connected.

import { sortDevices, type DeviceSortKey, type SortDir } from './device-order';
import type { DeviceEntry, EnrollmentStatus, ExitNodeStatus, LocalStatus, PeersResponse } from './local-api';

/** good: green; warn: amber; wait: a dim pulse; off: grey. */
export type Tone = 'good' | 'warn' | 'wait' | 'off';

/** "4 min ago", "3 h ago", "2 d ago", "just now" within a minute. */
export function ago(ts: number, nowSec: number): string {
  const diff = nowSec - ts;
  if (diff < 60) return 'just now';
  if (diff < 3600) return `${Math.floor(diff / 60)} min ago`;
  if (diff < 86400) return `${Math.floor(diff / 3600)} h ago`;
  return `${Math.floor(diff / 86400)} d ago`;
}

function clock(ts: number, nowSec: number): string {
  const d = new Date(ts * 1000);
  return nowSec - ts < 86400
    ? d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
    : d.toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' });
}

/**
 * Whether the network runs on this device: what the Connect/Disconnect
 * button follows. `connected` alone is not it: a network that can't reach
 * its lighthouse still runs, and must be possible to disconnect.
 */
export function isRunning(e: EnrollmentStatus): boolean {
  return e.connected || e.lighthouse !== undefined;
}

/**
 * Whether the network should be connected: it runs, or it has an error and
 * the user did not switch it off. A network switched off a day ago reports
 * an expired certificate (nothing renews it while off); that is no fault.
 */
export function shouldRun(e: EnrollmentStatus): boolean {
  return !e.switchedOff && (isRunning(e) || !!e.lastError);
}

const NOT_CONNECTED = { text: 'Not connected', tone: 'off' as Tone, title: 'Click Connect to connect this device to the network.' };

/** The line under a network's name. */
export function networkLine(e: EnrollmentStatus, nowSec: number): { text: string; tone: Tone; title: string } {
  if (e.switchedOff && !isRunning(e)) return { ...NOT_CONNECTED };
  if (e.lastError?.startsWith('certificate expired')) {
    return { text: 'Certificate expired', tone: 'warn', title: e.lastError };
  }
  if (e.lastError) {
    return { text: 'Not connected', tone: 'warn', title: e.lastError };
  }
  if (e.connected) {
    return { text: 'Connected', tone: 'good', title: 'This device reaches the lighthouse.' };
  }
  switch (e.lighthouse?.state) {
    case 'unreachable': {
      const since = e.lighthouse.since;
      const when = since ? ` since ${clock(since, nowSec)} (${ago(since, nowSec)})` : '';
      return {
        text: "Can't reach the lighthouse",
        tone: 'warn',
        title: `This device can't reach the lighthouse${when}. Connections that are already up keep working; new ones wait until it's back.`,
      };
    }
    case 'reached':
      // Running, and this device reaches the lighthouse, but the connection
      // is not up yet (the network-change watcher is being restored). It is
      // not "Click Connect": the button offers Disconnect.
      return {
        text: 'Reconnecting…',
        tone: 'wait',
        title: 'This device reaches the lighthouse. The connection is being restored automatically.',
      };
    case 'connecting':
      return { text: 'Connecting…', tone: 'wait', title: '' };
    default:
      return { ...NOT_CONNECTED };
  }
}

/** Why exit nodes need the system network interface: app mode has none. */
export const EXIT_NEEDS_SYSTEM = 'needs the system network interface (it runs in app mode)';

/** Whether this device's internet is blocked by its exit node (fail closed). */
export function internetBlocked(e: EnrollmentStatus): boolean {
  const x = e.exitNode;
  return !!x?.via && (x.state === 'offline' || x.state === 'gone');
}

const sentence = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

/** The exit node in plain words, for the line under the picker and the banner. Null: no exit node to say anything about. */
export function exitStateLine(x: ExitNodeStatus | undefined): { text: string; tone: Tone } | null {
  // No exit in use: only why the last one chosen was turned off again.
  if (!x?.via) return x?.error ? { text: sentence(x.error), tone: 'warn' } : null;
  const name = x.viaName || 'the exit node';
  switch (x.state) {
    case 'ready':
      return { text: `Your internet traffic goes through ${name}`, tone: 'good' };
    case 'offline':
      return { text: `${name} is offline — internet is blocked until it's back or you turn this off`, tone: 'warn' };
    case 'gone':
      return {
        text: `${name} is no longer an exit node — internet is blocked until you turn this off or pick another`,
        tone: 'warn',
      };
    case 'failed':
      return {
        text: `${x.viaName ? `Could not use ${x.viaName} as the exit node` : 'Could not apply the exit node choice'}${x.error ? ` — ${x.error}` : ''}`,
        tone: 'warn',
      };
    default:
      return null;
  }
}

/** Why this device is not forwarding for an exit node, in plain words. */
export function exitReasonText(reason: string): string {
  switch (reason) {
    case 'userspace':
      return EXIT_NEEDS_SYSTEM;
    case 'windows':
      return 'not supported on Windows yet';
    case 'no-nat-tool':
      return 'needs iptables';
    case 'incoming-blocked':
      return 'the device blocks incoming connections';
    default:
      // failed, other, and "" (no reason reported)
      return 'could not start forwarding';
  }
}

/**
 * The picker's options, after "None": the network's exit nodes, and the one in
 * use when it is no longer among them, so the picker shows what the device
 * uses. Offline and gone ones are disabled.
 */
export function exitOptions(x: ExitNodeStatus): { value: string; label: string; disabled: boolean }[] {
  const choices = x.choices ?? [];
  const opts = choices.map((c) => ({
    value: c.nodeId,
    label: c.state === 'offline' ? `${c.name} (offline)` : c.name,
    disabled: c.state !== 'ready',
  }));
  if (x.via && !choices.some((c) => c.nodeId === x.via)) {
    const note = x.state === 'gone' ? ' (no longer an exit node)' : x.state === 'offline' ? ' (offline)' : '';
    opts.push({ value: x.via, label: `${x.viaName || 'Unknown device'}${note}`, disabled: x.state !== 'ready' });
  }
  return opts;
}

/** A device's dot, the words on its row (may be empty) and the text on hover. */
export function deviceView(d: DeviceEntry, nowSec: number): { tone: Tone; note: string; title: string } {
  switch (d.state) {
    case 'connected': {
      const relayed = d.path === 'relayed';
      const rtt = d.rttMs ? `, ${d.rttMs} ms` : '';
      return { tone: 'good', note: relayed ? 'via relay' : 'direct', title: `Connected, ${relayed ? 'through the relay' : 'direct'}${rtt}` };
    }
    case 'unreachable':
      if (d.reason === 'lost' && d.lastConnectedAt) {
        return { tone: 'warn', note: '', title: `Online, but not reachable. Last connected ${ago(d.lastConnectedAt, nowSec)}.` };
      }
      return {
        tone: 'warn',
        note: '',
        title: `Online, but not connected yet.${d.tries ? ` Tried ${d.tries === 1 ? 'once' : `${d.tries} times`}.` : ''}`,
      };
    case 'offline': {
      const seen = d.lastSeenAt ? `last seen ${ago(d.lastSeenAt, nowSec)}` : '';
      return { tone: 'off', note: seen, title: seen ? `Offline, ${seen}` : 'Offline' };
    }
    default:
      return { tone: 'wait', note: '', title: 'Online, connecting…' };
  }
}

/**
 * The devices of a /local/peers answer. An agent before v0.11.36 has no
 * `devices`: its tunnels are the list then, without the lighthouse.
 */
export function devicesOf(r: Pick<PeersResponse, 'peers' | 'devices'>): DeviceEntry[] {
  if (r.devices) return r.devices;
  return r.peers
    .filter((p) => !p.isLighthouse)
    .map((p) => ({ ...p, state: 'connected', path: p.direct ? 'direct' : 'relayed' }));
}

/**
 * The list in the order picked. Sorting by status ranks online and offline
 * only: a device whose dot changes keeps its place.
 */
export function sortedDevices(list: readonly DeviceEntry[], key: DeviceSortKey, dir: SortDir): DeviceEntry[] {
  return sortDevices(list, key, dir, (d) => ({
    name: d.name || d.vpnAddr,
    ip: d.vpnAddr,
    statusRank: d.state === 'offline' ? 1 : 0,
    physicalIp: d.physicalIp,
    os: d.os,
    arch: d.arch,
    version: d.version,
    lastSeen: d.lastSeenAt,
    joined: d.createdAt,
  }));
}

/**
 * The tray icon: "connected" when every network that runs reaches its
 * lighthouse, "disconnected" when none runs, and the partly connected icon
 * (named "relay" in lib.rs) otherwise. A network alone in it, with no other
 * device, is connected. A network with an error counts as not connected,
 * running or not: the window shows its error, so the icon must not say
 * connected beside it. A network the user switched off is left out, with
 * any old error it carries (shouldRun).
 */
export function trayState(s: Pick<LocalStatus, 'enrollments'> | null): 'connected' | 'relay' | 'disconnected' {
  const enrollments = s?.enrollments ?? [];
  if (!enrollments.some(isRunning)) return 'disconnected';
  return enrollments.filter(shouldRun).every((e) => e.connected && !e.lastError) ? 'connected' : 'relay';
}

/** The tray's tooltip: each network in the window's words. */
export function trayTooltip(s: Pick<LocalStatus, 'enrollments'> | null, nowSec = Math.floor(Date.now() / 1000)): string {
  if (!s) return 'hopssh — connecting…';
  if (s.enrollments.length === 0) return 'hopssh — no networks';
  return ['hopssh', ...trayMenuLines(s, nowSec)].join('\n');
}

/**
 * The status lines at the top of the tray menu: each network in the window's
 * words. Linux trays show no tooltip, so there this is the only place the
 * status shows without opening the window.
 */
export function trayMenuLines(s: Pick<LocalStatus, 'enrollments'> | null, nowSec = Math.floor(Date.now() / 1000)): string[] {
  if (!s) return ['Connecting…'];
  if (s.enrollments.length === 0) return ['No networks'];
  return s.enrollments.map((e) => `${e.name}: ${networkLine(e, nowSec).text}`);
}

/**
 * The agent unreachable this long: the window turns from "Connecting…" to
 * "hopssh isn't running" (CONNECTING_TIMEOUT_MS in Disconnected.svelte).
 */
export const AGENT_DOWN_MS = 10_000;

/**
 * Everything the tray shows: the icon, the tooltip and the menu's status
 * lines. agentDownSinceMs is when the agent stopped answering (null while it
 * answers): then the last report is stale, and the tray says what the window
 * says instead.
 */
export function trayView(
  s: Pick<LocalStatus, 'enrollments'> | null,
  agentDownSinceMs: number | null,
  nowMs: number,
): { state: 'connected' | 'relay' | 'disconnected'; tooltip: string; lines: string[] } {
  if (agentDownSinceMs !== null) {
    if (nowMs - agentDownSinceMs >= AGENT_DOWN_MS) {
      return { state: 'disconnected', tooltip: "hopssh isn't running", lines: ["hopssh isn't running"] };
    }
    s = null;
  }
  const nowSec = Math.floor(nowMs / 1000);
  return { state: trayState(s), tooltip: trayTooltip(s, nowSec), lines: trayMenuLines(s, nowSec) };
}

/** A network down this long, with reports all the while, is news. */
export const NOTIFY_DOWN_MS = 60_000;
/**
 * The agent reports every 5 s. A longer silence (the computer slept, the
 * agent restarted) is not time seen down: the minute starts again.
 */
export const NOTIFY_GAP_MS = 30_000;

/** What notificationsFor remembers between reports. */
export interface NotifyWatch {
  /** When the last report came, ms; null before the first. */
  lastMs: number | null;
  /**
   * The networks seen down, by name: since when, whether a note said so, and
   * since when it does not run (while it is being restarted).
   */
  down: Record<string, { since: number; told: boolean; stopped?: number }>;
}

export function newNotifyWatch(): NotifyWatch {
  // No prototype: a network may be named "constructor".
  return { lastMs: null, down: Object.create(null) };
}

/**
 * The OS notifications a status report calls for, in the window's terms. A
 * network that should be connected (shouldRun) whose line is amber or grey
 * ("Can't reach the lighthouse", "Certificate expired", "Not connected") for
 * a minute gets one note; when it is green again after that note, one more.
 * "Connecting…" and "Reconnecting…" are neither: they hold the count as it
 * is. So is a network that does not run, has no error and was not switched
 * off, for up to a minute: the agent is restarting it (a watchdog, a reload).
 * Longer, it is off: an agent before v0.11.36 does not say switchedOff, and
 * a network the user disconnected looks the same there. A network switched
 * off is not down, and its outage is forgotten. A drop shorter than a minute
 * is not news. A null status (no word from the agent) changes nothing.
 */
export function notificationsFor(
  watch: NotifyWatch,
  s: Pick<LocalStatus, 'enrollments'> | null,
  nowMs: number,
): { watch: NotifyWatch; notes: { title: string; body: string }[] } {
  if (!s) return { watch, notes: [] };
  const gap = watch.lastMs !== null && nowMs - watch.lastMs > NOTIFY_GAP_MS;
  const nowSec = Math.floor(nowMs / 1000);
  const down: NotifyWatch['down'] = Object.create(null);
  const notes: { title: string; body: string }[] = [];
  for (const e of s.enrollments) {
    if (e.switchedOff) continue; // switched off: forget it
    const prev = Object.prototype.hasOwnProperty.call(watch.down, e.name) ? watch.down[e.name] : undefined;
    if (!shouldRun(e)) {
      const stopped = prev?.stopped ?? nowMs;
      if (prev && nowMs - stopped < NOTIFY_DOWN_MS) {
        down[e.name] = { since: gap ? nowMs : prev.since, told: prev.told, stopped };
      }
      continue;
    }
    const line = networkLine(e, nowSec);
    if (line.tone === 'good') {
      if (prev?.told) notes.push({ title: `${e.name} is connected again`, body: line.title });
      continue;
    }
    if (line.tone === 'wait') {
      if (prev) down[e.name] = { since: gap ? nowMs : prev.since, told: prev.told };
      continue;
    }
    const since = prev && !gap ? prev.since : nowMs;
    let told = prev?.told ?? false;
    if (!told && nowMs - since >= NOTIFY_DOWN_MS) {
      notes.push({ title: `${e.name} is not connected`, body: line.title || line.text });
      told = true;
    }
    down[e.name] = { since, told };
  }
  return { watch: { lastMs: nowMs, down }, notes };
}
