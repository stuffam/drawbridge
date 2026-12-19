import { expect, test } from '@playwright/test';
import { admin, login } from './helpers';

// The tests share one daemon with app.spec.ts (playwright.config.ts: workers: 1), and run
// after its setup test, so the admin account already exists.
test.describe.configure({ mode: 'serial' });

// The (app) layout asks for the account before it shows any page, and a failure there used to end in
// SvelteKit's bare "500 Internal Error" page, which a single dropped request was enough to cause.

test('a dropped request for the account is asked again, so the page still opens', async ({
	page
}) => {
	let asked = 0;
	await page.route('**/api/auth/me', (route) =>
		++asked === 1 ? route.abort('connectionreset') : route.continue()
	);
	// Logging in ends by going to the dashboard, whose layout asks for the account.
	await login(page);
	expect(asked).toBe(2);
});

test('a lasting failure says what failed, and Try Again opens the page once it passes', async ({
	page
}) => {
	let down = true;
	await page.route('**/api/auth/me', (route) =>
		down
			? route.fulfill({ status: 500, json: { error: 'internal error; see the journal' } })
			: route.continue()
	);
	await page.goto('/login');
	await page.getByLabel('Username').fill(admin.username);
	await page.getByLabel('Password').fill(admin.password);
	await page.getByRole('button', { name: 'Log In' }).click();

	// It's asked again twice first, so this takes a moment.
	await expect(page.getByRole('heading', { name: "Can't Load This Page" })).toBeVisible();
	await expect(page.getByRole('alert')).toHaveText('internal error; see the journal');
	// The tab names the page too, instead of keeping the title of the page that was left.
	await expect(page).toHaveTitle("Can't Load the Page · Drawbridge");

	down = false;
	await page.getByRole('button', { name: 'Try Again' }).click();
	await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
});

test('a request that never gets an answer shows what the browser reported', async ({ page }) => {
	await page.route('**/api/auth/me', (route) => route.abort('connectionreset'));
	await page.goto('/login');
	await page.getByLabel('Username').fill(admin.username);
	await page.getByLabel('Password').fill(admin.password);
	await page.getByRole('button', { name: 'Log In' }).click();

	await expect(page.getByRole('alert')).toContainText("Can't reach the Drawbridge server");
	await expect(page.getByText('Failed to fetch')).toBeVisible();
});

test('a page that does not exist says so, and leads to the dashboard', async ({ page }) => {
	await page.goto('/no-such-page');
	await expect(page.getByRole('heading', { name: 'Page Not Found' })).toBeVisible();
	await expect(page).toHaveTitle('Not Found · Drawbridge');
	await login(page);
	await page.goto('/no-such-page');
	await page.getByRole('link', { name: 'Go to the Dashboard' }).click();
	await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
});
