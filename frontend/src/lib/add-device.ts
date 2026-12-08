// What the dashboard tells someone who adds a device: which system, which
// kind of install (the desktop app or the command-line agent), and the steps.
// One source for the Join tab, the Add Node dialog, the login page and
// /download, so they cannot drift apart again. No DOM access: tested by
// tests/add-device.test.mjs.

export type Platform = 'macos' | 'linux' | 'windows';
export type Kind = 'desktop' | 'cli';

export const platforms: { id: Platform; label: string }[] = [
	{ id: 'macos', label: 'macOS' },
	{ id: 'linux', label: 'Linux' },
	{ id: 'windows', label: 'Windows' }
];

// The system of the browser, as a first guess for the device being added.
// "darwin" and "mac" are checked before "win": "darwin" contains "win".
// Unknown systems get Linux, whose command-line steps are the general ones;
// so do phones and tablets, which say "like Mac OS X" (iPhone) or "Linux"
// (Android) and can run neither kind.
export function detectPlatform(userAgent: string): Platform {
	const ua = userAgent.toLowerCase();
	if (/iphone|ipad|ipod|android/.test(ua)) return 'linux';
	if (ua.includes('mac') || ua.includes('darwin')) return 'macos';
	if (ua.includes('windows') || ua.includes('win64') || ua.includes('win32')) return 'windows';
	return 'linux';
}

// The desktop app is a release artifact that must build only for macOS
// (Apple Silicon). The Windows and Linux builds may be missing from a
// release and have had little use: "preview".
export function desktopStatus(platform: Platform): 'ready' | 'preview' {
	return platform === 'macos' ? 'ready' : 'preview';
}

// A token joins through the command-line agent only: the desktop app has no
// place to enter one.
export function kindsFor(hasToken: boolean): Kind[] {
	return hasToken ? ['cli'] : ['desktop', 'cli'];
}

export function recommendedKind(platform: Platform, hasToken = false): Kind {
	if (hasToken) return 'cli';
	return desktopStatus(platform) === 'ready' ? 'desktop' : 'cli';
}

export const kindLabel: Record<Kind, string> = {
	desktop: 'Desktop app',
	cli: 'Command line only'
};

export function kindHint(kind: Kind, platform: Platform): string {
	if (kind === 'cli') return 'For servers and machines without a screen. No window, no menu bar icon.';
	if (platform === 'macos') return 'For a Mac you sit at: menu bar icon, window, the same agent inside.';
	return 'Preview: new on this system and less tested than the command-line agent.';
}

export const macDesktopInstall = (origin: string) => `curl -fsSL ${origin}/install-mac.sh | bash`;
// bash, not sh: the script is a bash script, and where sh is dash (Debian,
// Ubuntu) it stops at its first line.
export const cliInstall = (origin: string) => `curl -fsSL ${origin}/install.sh | bash`;

// The desktop app joins the hosted service unless it is told otherwise.
export const hostedOrigin = 'https://hopssh.com';

// install.ps1 picks the build for the machine (a browser may run emulated
// and say x64 on an ARM64 machine), checks it, puts it in Program Files and
// on the PATH of the machine and of the window it runs in.
export const windowsCliInstall = (origin: string) => `irm ${origin}/install.ps1 | iex`;

export type Step = {
	title: string;
	// Where the command is typed. Absent: the step has no command.
	shell?: string;
	command?: string;
	note?: string;
	link?: { href: string; label: string };
};

export type StepsInput = {
	platform: Platform;
	kind: Kind;
	// The control plane as the browser sees it.
	origin: string;
	networkName: string;
	// A one-time enrollment token and the endpoint the server issued it for.
	token?: string;
	tokenEndpoint?: string;
};

export function steps(i: StepsInput): Step[] {
	return i.kind === 'desktop' ? desktopSteps(i) : cliSteps(i);
}

function desktopSteps(i: StepsInput): Step[] {
	const server =
		i.origin === hostedOrigin
			? ''
			: ` Under "Where do you want to connect?" choose "Self-hosted" and enter ${i.origin}.`;
	const join: Step = {
		title: `Join ${i.networkName}`,
		note: `Open hopssh and click "Add network".${server} Then click "Continue with browser". On the page that opens, choose ${i.networkName} and approve.`
	};
	if (i.platform !== 'macos') {
		return [
			{
				title: 'Install the hopssh app (preview)',
				note:
					i.platform === 'windows'
						? 'An installer for Windows, x64 or ARM64.'
						: '.deb or .rpm; on x86_64 also an AppImage.',
				link: { href: '/download', label: 'Open the download page' }
			},
			join
		];
	}
	return [
		{
			title: 'Install the hopssh app',
			shell: 'In Terminal',
			command: macDesktopInstall(i.origin),
			note: 'For Apple Silicon Macs (M1 or newer); on an Intel Mac choose "Command line only". Asks for your Mac password once, then opens the app.',
			link: { href: '/download', label: 'Or download the DMG' }
		},
		join,
		{
			title: 'Turn on "Keep connected in the background"',
			note: 'After you join, the app asks "Keep connected in the background?": choose Turn on. Later it is the switch Settings → Keep connected in the background. Until it is on, only the hopssh app itself can use the network: Terminal, ssh and browsers on this Mac cannot reach it.'
		}
	];
}

function cliSteps(i: StepsInput): Step[] {
	const win = i.platform === 'windows';
	const exe = win ? 'hop-agent' : 'sudo hop-agent';
	const install: Step = win
		? {
				title: 'Install hop-agent',
				shell: 'In PowerShell, opened as Administrator',
				command: windowsCliInstall(i.origin),
				note: 'Picks the build for x64 or ARM64 by itself.'
			}
		: {
				title: 'Install hop-agent',
				shell: 'In Terminal',
				command: cliInstall(i.origin),
				note:
					i.platform === 'macos'
						? 'Picks the build for Intel or Apple Silicon by itself.'
						: 'Picks the build for x86_64 or ARM64 by itself.'
			};
	const shell = win ? 'In the same PowerShell window' : 'In Terminal';
	const after = 'hop-agent then keeps running as a service and starts with the machine.';
	if (i.token) {
		const stdin = win ? `'${i.token}' |` : `echo '${i.token}' |`;
		return [
			install,
			{
				title: `Join ${i.networkName}`,
				shell,
				command: `${stdin} ${exe} enroll --token-stdin --endpoint ${i.tokenEndpoint ?? i.origin}`,
				note: `Joins ${i.networkName} at once, with no browser. ${after}`
			}
		];
	}
	return [
		install,
		{
			title: `Join ${i.networkName}`,
			shell,
			command: `${exe} enroll --endpoint ${i.origin}`,
			note: `It prints a link and a code. Open the link, choose ${i.networkName} and approve. ${after}`
		}
	];
}

// Seconds an enrollment token lives (internal/api: 10 minutes).
export const tokenTTL = 600;

export function tokenExpiry(createdAt: number, now: number): { left: number; state: 'ok' | 'soon' | 'expired' } {
	const left = tokenTTL - (now - createdAt);
	if (left <= 0) return { left: 0, state: 'expired' };
	return { left, state: left <= 120 ? 'soon' : 'ok' };
}
