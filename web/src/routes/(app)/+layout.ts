import { redirect } from '@sveltejs/kit';
import { resolve } from '$app/paths';
import { api, ApiError } from '#lib/api.js';
import { retrying } from '#lib/retry.js';
import type { LayoutLoad } from './$types';

// Every page in this group needs a session. Without one, go to first-run setup if the
// admin account doesn't exist yet, and to the login otherwise. A load that throws shows the
// error page instead of the app, so a request that merely got dropped is asked again first.
export const load: LayoutLoad = async ({ url }) => {
	try {
		return { me: await retrying(api.me) };
	} catch (err) {
		if (err instanceof ApiError && err.status === 401) {
			const { needed } = await retrying(api.setupStatus);
			if (needed) redirect(307, resolve('/(auth)/setup'));
			redirect(307, resolve('/(auth)/login') + '?next=' + encodeURIComponent(url.pathname));
		}
		throw err;
	}
};
