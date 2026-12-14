// How long the desktop app waits on the agent's event stream (/local/events)
// without a frame before it takes the agent for frozen. The agent publishes
// its status every 5 s (internal/client/local_api.go), so 15 s of silence means
// it has stopped answering (a stuck lock, a hung process), not that nothing
// changed. Without a bound the window and the tray kept the last report for
// as long as the agent stayed frozen (docs/wiki/open-questions.md).
export const EVENT_SILENCE_MS = 15_000;

/** A timer that calls onSilence once ms pass without a touch(). stop() cancels
 * it for good: a touch() after stop() does not arm it again. */
export function silenceTimer(ms: number, onSilence: () => void): { touch: () => void; stop: () => void } {
	let timer: ReturnType<typeof setTimeout> | undefined;
	let stopped = false;
	const clear = () => {
		if (timer !== undefined) {
			clearTimeout(timer);
			timer = undefined;
		}
	};
	const arm = () => {
		clear();
		if (!stopped) {
			timer = setTimeout(() => {
				timer = undefined;
				onSilence();
			}, ms);
		}
	};
	arm();
	return {
		touch: arm,
		stop: () => {
			stopped = true;
			clear();
		}
	};
}
