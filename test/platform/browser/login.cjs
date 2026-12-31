// Fixture-only real OIDC login; never inject a scheduler session cookie.
const { chromium } = require('playwright');
const fs = require('node:fs');
const assert = require('node:assert/strict');
const path = process.argv[2];
const fixture = JSON.parse(fs.readFileSync(path, 'utf8'));
if (!fixture.origin.includes('scheduler-check')) throw Error('Disposable scheduler-check origin required');
(async () => {
  const browser = await chromium.launch({headless: true,
    ...(process.env.CHROME_PATH ? {executablePath: process.env.CHROME_PATH} : {})});
  try {
    // Local CA trust is checked separately by Python's verifying TLS client.
    const context = await browser.newContext({ignoreHTTPSErrors: true});
    const page = await context.newPage();
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.goto(fixture.origin + '/api/auth/login');
    await page.locator('#username').fill(fixture.username);
    await page.locator('#password').fill(fixture.password);
    await page.locator('#kc-login').click();
    await page.waitForURL(url => url.origin === fixture.origin && !url.pathname.startsWith('/api/auth'), {timeout: 45000});
    const response = await context.request.get(fixture.origin + '/api/me');
    assert.equal(response.status(), 200);
    const me = await response.json();
    assert.equal(me.email, fixture.email);
    const cookie = (await context.cookies()).find(c => c.name.includes('scheduler_session'));
    assert(cookie && cookie.secure && cookie.httpOnly && cookie.sameSite === 'Lax');
    assert.deepEqual(errors, []);
    await page.screenshot({path: fixture.screenshot, fullPage: true});
    const logout = await context.request.post(fixture.origin + '/api/auth/logout', {
      headers: {Origin: fixture.origin, 'X-CSRF-Token': me.csrf_token}, maxRedirects: 0});
    assert([200,204,302,303].includes(logout.status()));
    assert.equal((await context.request.get(fixture.origin + '/api/me')).status(), 401);
    console.log('PASS Real OIDC redirect, login, secure session and logout through HTTPS ingress');
  } finally { await browser.close(); }
})().catch(error => {console.error(error); process.exitCode = 1;});
