import { expect, test, type Page } from '@playwright/test';
import { cli, login, navigate, watchConsole } from './helpers';

// These share one daemon with app.spec.ts (playwright.config.ts: workers: 1), and run after its
// setup test, so the admin account already exists. They leave global IPv6 off, as they found it.
// The fake backend shares 2001:db8:1234:5600::/64.
test.describe.configure({ mode: 'serial' });

const name = 'Global Probe';
const address = /^2001:db8:1234:5600:/;

async function openClient(page: Page) {
	await navigate(page, 'Clients');
	await page.getByRole('link', { name }).click();
	await expect(page.getByRole('heading', { name })).toBeVisible();
}

/** Turns the setting on or off in Settings, and saves. */
async function setGlobal(page: Page, on: boolean) {
	await navigate(page, 'Server Settings');
	await page.getByRole('checkbox', { name: 'Global IPv6' }).setChecked(on);
	await page.getByRole('button', { name: 'Save Settings' }).click();
	await expect(page.getByText('Saved and applied. Clients need their new config')).toBeVisible();
}

test('global IPv6 gives a client a public address, and inbound connections can be allowed', async ({
	page
}) => {
	const problems = watchConsole(page);
	cli('client', 'add', name);
	await login(page);

	// Off: the client has no public address, and there's nothing to allow.
	await openClient(page);
	await expect(page.getByText('Public key')).toBeVisible();
	await expect(page.getByText('Global IPv6', { exact: true })).toHaveCount(0);
	await expect(page.getByRole('checkbox', { name: 'Allow Inbound Connections' })).toHaveCount(0);

	await navigate(page, 'Server Settings');
	const setting = page.getByRole('checkbox', { name: 'Global IPv6' });
	await expect(setting).not.toBeChecked();
	await expect(setting).toHaveAccessibleDescription(
		'Gives each client a public IPv6 address of its own, borrowed from your network. Clients need their new config to use it.'
	);
	await expect(page.getByText('Global IPv6 pool')).toHaveCount(0);
	await setGlobal(page, true);
	await expect(page.getByText(/^2001:db8:1234:5600:[0-9a-f:]*\/96$/)).toBeVisible();

	// The client's page shows its address, and the list finds it by that address.
	await openClient(page);
	const global = page.getByTestId('global-ipv6');
	await expect(global).toHaveText(address);
	const shown = (await global.textContent())!.trim();
	await navigate(page, 'Clients');
	await page.getByLabel('Search clients').fill(shown);
	await expect(page.getByRole('listitem').filter({ hasText: name })).toBeVisible();
	await page.getByRole('link', { name }).click();

	const inbound = page.getByRole('checkbox', { name: 'Allow Inbound Connections' });
	await expect(inbound).toHaveAccessibleDescription(
		"Lets devices on the internet and your network open connections to this client's public address. Your router's firewall may still block them."
	);
	await expect(inbound).not.toBeChecked();
	await inbound.click();
	await expect(inbound).toBeChecked();
	await page.reload();
	await expect(inbound).toBeChecked();

	// A paused client keeps both.
	await page.getByRole('button', { name: 'Pause' }).click();
	await expect(page.getByRole('button', { name: 'Resume' })).toBeVisible();
	await expect(global).toHaveText(address);
	await expect(inbound).toBeChecked();
	await page.getByRole('button', { name: 'Resume' }).click();
	await expect(page.getByRole('button', { name: 'Pause' })).toBeVisible();

	// Off, the permission is remembered, so it still shows and can be taken back.
	await setGlobal(page, false);
	await openClient(page);
	await expect(inbound).toBeChecked();
	await expect(global).toHaveCount(0);
	await expect(inbound).toHaveAccessibleDescription(
		'Global IPv6 is off, so this does nothing now. If you turn it on again, devices on the internet and your network can open connections to this client.'
	);
	await inbound.click();
	await expect(page.getByText('Inbound connections are blocked.')).toBeVisible();
	await expect(inbound).toHaveCount(0);
	await setGlobal(page, true);
	await openClient(page);
	await expect(inbound).not.toBeChecked();

	await navigate(page, 'Logs');
	const rows = page.locator('tbody tr');
	await expect(rows.filter({ hasText: `Allowed inbound connections: ${name}` })).toHaveCount(1);
	await expect(rows.filter({ hasText: `Blocked inbound connections: ${name}` })).toHaveCount(1);

	await setGlobal(page, false);
	await expect(page.getByText('Global IPv6 pool')).toHaveCount(0);
	await openClient(page);
	await expect(page.getByText('Public key')).toBeVisible();
	await expect(page.getByTestId('global-ipv6')).toHaveCount(0);
	await expect(inbound).toHaveCount(0);

	cli('client', 'delete', '--yes', name);
	expect(problems).toEqual([]);
});

test('a refused change leaves the inbound checkbox as the server has it', async ({ page }) => {
	const problems = watchConsole(page);
	cli('client', 'add', name);
	await login(page);
	await setGlobal(page, true);
	await openClient(page);

	let answer!: () => void;
	const held = new Promise<void>((resolve) => (answer = resolve));
	await page.route('**/api/clients/*', async (route) => {
		if (route.request().method() !== 'PATCH') return route.fallback();
		await held;
		await route.fulfill({
			status: 400,
			json: { error: 'the server said no' }
		});
	});
	const inbound = page.getByRole('checkbox', { name: 'Allow Inbound Connections' });
	await inbound.click();
	// Waiting for the server: nothing is shown as done yet.
	await expect(inbound).toBeDisabled();
	await expect(inbound).not.toBeChecked();
	answer();
	await expect(page.getByRole('alert').filter({ hasText: 'the server said no' })).toBeVisible();
	await expect(inbound).toBeEnabled();
	await expect(inbound).not.toBeChecked();
	await page.unroute('**/api/clients/*');

	await setGlobal(page, false);
	cli('client', 'delete', '--yes', name);
	expect(problems).toEqual([]);
});

test('a new prefix updates the pool in Settings without losing unsaved edits', async ({ page }) => {
	const problems = watchConsole(page);
	await login(page);
	let pool = '2001:db8:1234:5600:1:2::/96';
	let announce = false;
	await page.route('**/api/server', async (route) => {
		const settings = await (await route.fetch()).json();
		await route.fulfill({ json: { ...settings, global_ipv6: true, global_ipv6_pool: pool } });
	});
	const event = {
		id: 1_000_000,
		time: new Date().toISOString(),
		kind: 'server.global_prefix_changed',
		category: 'system',
		actor: 'drawbridge',
		via: 'system'
	};
	// Each answer ends the stream, so the browser asks again, and hears the event once it is due.
	await page.route('**/api/stream', (route) =>
		route.fulfill({
			contentType: 'text/event-stream',
			body: `retry: 200\n\n${announce ? `event: event\ndata: ${JSON.stringify(event)}\n\n` : ''}`
		})
	);
	// A full load, so the feed this page opens is the one above.
	await page.goto('/settings');
	await expect(page.getByText(pool)).toBeVisible();
	await page.getByLabel('MTU').fill('1350');

	pool = '2001:db8:1234:5700:1:2::/96';
	announce = true;
	await expect(page.getByText(pool)).toBeVisible();
	await expect(page.getByLabel('MTU')).toHaveValue('1350');
	expect(problems).toEqual([]);
});
