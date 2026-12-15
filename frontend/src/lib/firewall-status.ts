// What a device of a network runs, from its last report, for the Firewall tab
// (docs/wiki/concepts/firewall-rules.md, "Delivery and apply", point 8). Tested
// in tests/firewall-status.test.mjs.
import type { FirewallDevice } from './types/api';

export interface DeviceStatus {
	label: string;
	tone: 'ok' | 'wait' | 'bad';
	detail: string;
}

// A device that runs the rules it should is applied, whatever it refused
// before. One whose own switch "Block incoming" is on keeps these rules for
// when it is switched off. A failed reload of its config is shown whatever the
// rules say: the device then runs the config it had before that reload.
export function deviceStatus(d: FirewallDevice): DeviceStatus {
	const runs = d.fingerprint ? 'an earlier version of the rules' : 'the rules it got when it joined';
	const blocked = (then: string): DeviceStatus => ({
		label: 'Blocks incoming',
		tone: 'wait',
		detail: `Switched on at the device: only what hopssh needs gets in. ${then}`
	});
	const reloadFailed = (): DeviceStatus => ({
		label: 'Reload failed',
		tone: 'bad',
		detail: `${d.reloadError}. It keeps running the config it had before that reload.${d.blocked ? ' It also blocks incoming.' : ''}`
	});
	if (!d.reportedAt)
		return {
			label: 'No report',
			tone: 'wait',
			detail:
				'An agent of v0.11.31 or older sends none, and keeps the rules it got when it joined. A newer one reports at its next heartbeat.'
		};
	if (d.fingerprint === d.expected) {
		if (d.reloadError) return reloadFailed();
		return d.blocked
			? blocked('It has these rules, and runs them once it is switched off.')
			: { label: 'Applied', tone: 'ok', detail: '' };
	}
	if (d.error)
		return {
			label: 'Refused',
			tone: 'bad',
			detail: `${d.error}. It runs ${runs}.${d.blocked ? ' It also blocks incoming.' : ''}${d.reloadError ? ` Its last reload failed too: ${d.reloadError}.` : ''}`
		};
	if (d.reloadError) return reloadFailed();
	if (d.blocked) return blocked('It takes these at its next heartbeat, and runs them once it is switched off.');
	return { label: 'Pending', tone: 'wait', detail: `It runs ${runs}, and takes these at its next heartbeat.` };
}
