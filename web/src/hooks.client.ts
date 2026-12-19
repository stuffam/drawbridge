import type { HandleClientError } from '@sveltejs/kit/hooks';
import { ApiError } from '#lib/api.js';
import { errorMessage } from '#lib/errors.js';

// What the error page says when a page can't be loaded. SvelteKit's own answer is "Internal Error",
// which says nothing about whether the server, the connection, or the app failed.
export const handleError: HandleClientError = ({ kind, error }) => {
	// SvelteKit's own errors (a 404) and ones thrown with error() already say what they mean.
	if (kind !== 'unknown') return;
	console.error(error);
	return {
		message: errorMessage(error),
		// An answer from the server explains itself; anything else is shown as the browser put it.
		detail:
			error instanceof ApiError ? undefined : error instanceof Error ? error.message : String(error)
	};
};
