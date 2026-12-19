<script lang="ts">
	import { page } from '$app/state';
	import { resolve } from '$app/paths';

	let notFound = $derived(page.status === 404);
</script>

<svelte:head>
	<title>{notFound ? 'Not Found' : "Can't Load the Page"} · Drawbridge</title>
</svelte:head>

<main class="mx-auto flex min-h-screen max-w-md flex-col justify-center gap-6 p-6">
	<div class="card flex flex-col gap-4">
		{#if notFound}
			<h1 class="text-lg font-semibold">Page Not Found</h1>
			<p class="text-sm text-neutral-600 dark:text-neutral-300">There's nothing at this address.</p>
			<a class="btn btn-primary" href={resolve('/(app)')}>Go to the Dashboard</a>
		{:else}
			<h1 class="text-lg font-semibold">Can't Load This Page</h1>
			<p class="alert-error" role="alert">{page.error?.message}</p>
			{#if page.error?.detail}
				<p class="hint mono">{page.error.detail}</p>
			{/if}
			<!-- A full reload starts everything over, which also cures a page left stale by an upgrade. -->
			<button class="btn btn-primary" type="button" onclick={() => location.reload()}>
				Try Again
			</button>
		{/if}
	</div>
</main>
