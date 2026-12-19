import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from './api.js';
import { mayPass, retrying } from './retry.js';

beforeEach(() => {
	vi.spyOn(console, 'warn').mockImplementation(() => {});
});
afterEach(() => vi.restoreAllMocks());

describe('mayPass', () => {
	it('is true for a request that got no answer, and for a server that stumbled', () => {
		expect(mayPass(new TypeError('Failed to fetch'))).toBe(true);
		expect(mayPass(new SyntaxError('Unexpected end of JSON input'))).toBe(true);
		expect(mayPass(new ApiError(500, 'internal error'))).toBe(true);
		expect(mayPass(new ApiError(503, 'too many open streams'))).toBe(true);
	});

	it("is false for the server's answer", () => {
		expect(mayPass(new ApiError(401, 'not logged in'))).toBe(false);
		expect(mayPass(new ApiError(403, 'not from here'))).toBe(false);
		expect(mayPass(new ApiError(429, 'too many failed attempts', 4))).toBe(false);
	});
});

describe('retrying', () => {
	it('asks once when the first try works', async () => {
		const read = vi.fn(async () => 'me');
		const sleep = vi.fn(async () => {});
		expect(await retrying(read, [5, 10], sleep)).toBe('me');
		expect(read).toHaveBeenCalledTimes(1);
		expect(sleep).not.toHaveBeenCalled();
	});

	it('asks again after a dropped connection, waiting the delay between tries', async () => {
		const read = vi
			.fn<() => Promise<string>>()
			.mockRejectedValueOnce(new TypeError('Failed to fetch'))
			.mockRejectedValueOnce(new ApiError(500, 'internal error'))
			.mockResolvedValue('me');
		const sleep = vi.fn(async () => {});
		expect(await retrying(read, [5, 10], sleep)).toBe('me');
		expect(read).toHaveBeenCalledTimes(3);
		expect(sleep.mock.calls).toEqual([[5], [10]]);
	});

	it('throws the last failure when the delays run out', async () => {
		const last = new TypeError('Failed to fetch');
		const read = vi
			.fn<() => Promise<string>>()
			.mockRejectedValueOnce(new ApiError(502, 'bad gateway'))
			.mockRejectedValue(last);
		const sleep = vi.fn(async () => {});
		await expect(retrying(read, [5, 10], sleep)).rejects.toBe(last);
		expect(read).toHaveBeenCalledTimes(3);
	});

	it("doesn't ask again after an answer that asking again can't change", async () => {
		const read = vi.fn(async () => {
			throw new ApiError(401, 'not logged in');
		});
		const sleep = vi.fn(async () => {});
		await expect(retrying(read, [5, 10], sleep)).rejects.toThrow('not logged in');
		expect(read).toHaveBeenCalledTimes(1);
		expect(sleep).not.toHaveBeenCalled();
	});

	it('says in the console that it asked again', async () => {
		const read = vi
			.fn<() => Promise<string>>()
			.mockRejectedValueOnce(new TypeError('Failed to fetch'))
			.mockResolvedValue('me');
		await retrying(read, [1], async () => {});
		expect(console.warn).toHaveBeenCalledTimes(1);
	});
});
