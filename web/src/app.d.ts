// See https://svelte.dev/docs/kit/types#app.d.ts
// for information about these interfaces
declare global {
	namespace App {
		interface Error {
			/** What the browser reported, for a failure that has no answer from the server to read. */
			detail?: string;
		}
		// interface Locals {}
		// interface PageData {}
		interface PageState {
			/** Set when navigating to a client that was just added, to show its QR code. */
			justAdded?: boolean;
		}
		// interface Platform {}
	}
}

export {};
