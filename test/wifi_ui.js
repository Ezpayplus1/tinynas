// Chooses Wi-Fi on the admin page in a real browser:  node wifi_ui.js URL ADMIN_PASSWORD WIFI_PASSWORD SHOTS_FOLDER
const {chromium} = require('playwright'), path = require('path');
const [url, pw, key, shots] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch(), errors = [];
  const ctx = await b.newContext({viewport: {width: 390, height: 844}, deviceScaleFactor: 2, locale: 'th-TH', timezoneId: 'Asia/Bangkok'});
  const p = await ctx.newPage(); p.setDefaultTimeout(40000); p.on('pageerror', e => errors.push(String(e)));
  const step = m => console.log('  ' + m), shot = (n, o = {}) => p.screenshot({path: path.join(shots, n + '.png'), ...o}), dlg = p.locator('dialog');
  try {
    await p.goto(url + '/admin'); await p.locator('input[type=password]').fill(pw); await p.keyboard.press('Enter'); await p.getByText('No network chosen').waitFor();
    await p.getByRole('button', {name: 'Choose Wi-Fi'}).click(); const net = dlg.locator('select[name=net]'); await net.waitFor();
    await net.selectOption({label: (await net.locator('option').allTextContents()).find(t => t.startsWith('บ้าน Test'))}); await shot('w1-choose-network');
    if (await dlg.locator('input[name=ssid]').isVisible() || !await dlg.locator('input[name=pw]').isVisible()) throw Error('the fields shown don\'t match the chosen network');
    await dlg.locator('input[name=pw]').fill('wrong password'); await dlg.getByRole('button', {name: 'Connect'}).click(); await dlg.getByText('Wrong Wi-Fi password').waitFor(); await shot('w2-wrong-password'); step('a wrong password is reported in the same dialog');
    await net.selectOption({label: (await net.locator('option').allTextContents()).find(t => t.startsWith('cafe open'))}); if (await dlg.locator('input[name=pw]').isVisible()) throw Error('an open network shouldn\'t ask for a password');
    await net.selectOption(''); await dlg.locator('input[name=ssid]').waitFor(); await dlg.locator('input[name=open]').check(); if (await dlg.locator('input[name=pw]').isVisible()) throw Error('it still asks after no password is ticked'); await dlg.locator('input[name=open]').uncheck(); await shot('w3-hidden-name');
    await dlg.locator('input[name=ssid]').fill('บ้าน Test'); await dlg.locator('input[name=pw]').fill(key); await dlg.getByRole('button', {name: 'Connect'}).click(); await dlg.waitFor({state: 'hidden'});
    await p.getByText('Connected · ').first().waitFor(); await p.getByText('Paused, because the cable').waitFor(); step('a typed name connects, and it says it is paused for the cable'); await p.getByRole('heading', {name: 'Network'}).scrollIntoViewIfNeeded(); await shot('w4-connected');
    if (await p.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw Error('the page is wider than a phone screen');
    if (/(^|\n)(false|null|undefined)(\n|$)/.test(await p.locator('body').innerText())) throw Error('an internal value leaked onto the page');
    if (errors.length) throw Error(errors.join('\n')); await b.close();
  } catch (e) { await shot('w-failed', {fullPage: true}).catch(() => 0); console.error(errors.join('\n'), e); process.exit(1); }
})();
