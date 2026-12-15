// One connection to the agent's event stream (/local/events), read under the
// silence bound of event-silence.ts. subscribeEvents (local-api.ts) calls it;
// tests/event-stream.test.mjs calls it against a real HTTP server, so what
// ships is what is tested. No Tauri import here: the module runs under node.
import { silenceTimer } from './event-silence';

export interface EventStreamOptions {
	/** Aborted by the caller to end the stream. Silence aborts it too. */
	ac: AbortController;
	/** Frames stop for this long: the stream is aborted (event-silence.ts). */
	silenceMs: number;
	/** The fetch to use; the global one by default. */
	fetchFn?: typeof fetch;
}

/**
 * Reads one connection to url until the server ends the stream. Resolves then.
 * Rejects when the request fails, the answer is not ok, or the stream is silent
 * for silenceMs (the request is aborted, so the reader ends with it). onOpen
 * runs once the headers are in; onData gets the data of each frame.
 */
export async function readEventStream(
	url: string,
	headers: Record<string, string>,
	opts: EventStreamOptions,
	onOpen: () => void,
	onData: (data: string) => void
): Promise<void> {
	const fetchFn = opts.fetchFn ?? fetch;
	// A frozen agent can accept the connection and never answer, so the wait for
	// the headers is bounded too, by the same timer.
	const silence = silenceTimer(opts.silenceMs, () => opts.ac.abort());
	try {
		const res = await fetchFn(url, { headers, signal: opts.ac.signal });
		if (!res.ok || !res.body) {
			throw new Error(`SSE HTTP ${res.status}`);
		}
		onOpen();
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
				if (line) onData(line.slice(5).trim());
			}
		}
	} finally {
		silence.stop();
	}
}
