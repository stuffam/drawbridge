import { ApiError } from './api.js';

/** How long to wait before each new try, so a read gets as many more tries as there are delays. */
export const retryDelaysMs = [300, 1000];

/**
 * Whether asking again could end differently: the request got no answer (the connection broke, or
 * the response was cut off), or the server stumbled (a 5xx). A 4xx is the server's answer, and the
 * same request gets it again.
 */
export function mayPass(err: unknown): boolean {
	return err instanceof ApiError ? err.status >= 500 : true;
}

const wait = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

/**
 * Runs a read, and again after each failure that may pass, as many times as there are delays. It's
 * for the reads a page can't be shown without, which are safe to repeat (never a change): one
 * dropped connection would otherwise end in the error page. The last failure is thrown.
 */
export async function retrying<T>(
	read: () => Promise<T>,
	delays: number[] = retryDelaysMs,
	sleep: (ms: number) => Promise<void> = wait
): Promise<T> {
	for (let tries = 0; ; tries++) {
		try {
			return await read();
		} catch (err) {
			if (tries >= delays.length || !mayPass(err)) throw err;
			// The console says what went wrong, and that it was asked again.
			console.warn('A read failed; asking again.', err);
			await sleep(delays[tries]);
		}
	}
}
