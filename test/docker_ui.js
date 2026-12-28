// Uses the Docker plugin in a real browser the size of a phone:  node docker_ui.js URL PASSWORD SHOTS_FOLDER
const {chromium} = require('playwright'), path = require('path');
const [url, pw, shots] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch({args: ['--no-proxy-server']}), errors = [];
  const ctx = await b.newContext({viewport: {width: 390, height: 844}, deviceScaleFactor: 2, locale: 'th-TH', timezoneId: 'Asia/Bangkok', hasTouch: true, isMobile: true});
  const p = await ctx.newPage(); p.setDefaultTimeout(30000); p.on('pageerror', e => errors.push(String(e)));
  let page = p; const step = m => console.log('  ' + m), shot = (n, o = {}) => page.screenshot({path: path.join(shots, n + '.png'), ...o}), dlg = p.locator('dialog');
  const clean = async (pg, what) => { if (/(^|[\s:(])(null|undefined|NaN|\[object)([\s,)]|$)/.test(await pg.locator('body').innerText())) throw Error('an internal value leaked onto the page ' + what);
    if (await pg.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw Error('the page is wider than a phone screen: ' + what); };
  try {
    await p.goto(url + '/admin'); await p.locator('input[type=password]').first().fill(pw); await p.locator('form button').last().click();
  await p.getByText('Docker', {exact: true}).first().scrollIntoViewIfNeeded(); await shot('d1-plugins');
    await p.locator('.row, li, div', {has: p.getByText('Docker', {exact: true})}).last().locator('xpath=ancestor-or-self::*[.//button][1]').getByRole('button').first().click(); await dlg.waitFor();
    if (!/full rights/.test(await dlg.innerText())) throw Error('no warning about the rights'); await shot('d2-turn-on'); await dlg.locator('input[type=password]').fill('wrong-password'); await dlg.locator('button').last().click(); await dlg.getByText(/Wrong .*password/).waitFor();
    await dlg.locator('input[name=g_docs]').check(); await dlg.locator('input[type=password]').fill(pw); await dlg.locator('button').last().click(); await dlg.waitFor({state: 'hidden'}); step('turn it on from the admin page, a wrong password is refused');

    const d = page = await ctx.newPage(); d.setDefaultTimeout(30000); d.on('pageerror', e => errors.push(String(e))); const box = d.locator('dialog'), port = new URL(url); port.port = 8200;
    for (let i = 0; i < 40; i++) { const r = await d.goto(port.href).catch(() => null); if (r && r.ok()) break; await d.waitForTimeout(1500); }
    await d.getByRole('button', {name: 'Add app'}).waitFor({timeout: 90000}); await clean(d, 'home'); await shot('d3-empty');
    await d.getByRole('button', {name: 'Add app'}).click(); const pick = box.locator('select[name=sample]');
    for (let i = 1; i < await pick.locator('option').count(); i++) { await pick.selectOption({index: i}); if (!await box.locator('input[name=id]').inputValue() || !await box.locator('input[name=image]').inputValue()) throw Error('the example is incomplete'); await clean(d, 'example ' + i); }
    await pick.selectOption({index: 1}); await shot('d4-example'); await box.evaluate(e => e.scrollTo(0, 9999)); await shot('d5-example-more');
    await pick.selectOption({index: 0}); await box.locator('input[name=id]').fill('my-web'); await box.locator('input[name=image]').fill('web:1');
    await box.getByRole('button', {name: '+ Add port'}).click(); await box.getByLabel('NAS port').fill('8096'); await box.getByLabel('App port').fill('80');
    await box.getByRole('button', {name: '+ Add folder'}).click(); await box.getByLabel('Folder', {exact: true}).fill('config'); await box.getByLabel('Path in the app').fill('/config');
    await box.getByRole('button', {name: '+ Add folder'}).click(); await box.getByLabel('Stored in').nth(1).selectOption('docs'); await box.getByLabel('Path in the app').nth(1).fill('/media'); await box.getByRole('button', {name: 'Remove'}).last().click();
    await box.getByText('More options').click(); await box.getByRole('button', {name: '+ Add variable'}).click(); await box.getByLabel('Name', {exact: true}).fill('WORD'); await box.getByLabel('Value', {exact: true}).fill('$ไทย "x"'); await shot('d6-by-hand');
    await box.getByRole('button', {name: 'Create and start'}).click(); await box.waitFor({state: 'hidden'}); await d.getByText('Starting…').waitFor(); await d.getByRole('button', {name: 'Show progress'}).click(); await box.locator('pre').waitFor(); await shot('d7-progress');
    await box.getByRole('button', {name: 'Close'}).click(); await d.getByText('Running', {exact: true}).waitFor({timeout: 60000}); const link = await d.getByRole('link', {name: '8096'}).getAttribute('href'); await clean(d, 'with an app'); await shot('d8-app');
    const [w] = await Promise.all([ctx.waitForEvent('page'), d.getByRole('link', {name: '8096'}).click()]); await w.getByText('one').waitFor(); await w.close(); step('create an app from the form, then open it from the link ' + link);

    await d.getByRole('button', {name: 'Manage'}).click(); await shot('d9-manage'); await box.getByRole('button', {name: 'Run command'}).click(); await box.locator('input[name=cmd]').fill('echo "[$WORD]"; exit 3'); await box.getByRole('button', {name: 'Run'}).last().click(); await box.getByText('[$ไทย "x"]').waitFor(); await shot('d10-command');
    if (await box.locator('.warn').count()) throw Error('it ran but an error still shows'); await box.getByRole('button', {name: 'Cancel'}).click(); step('variables reach the app exactly as typed, and commands show their output');
    await d.getByRole('button', {name: 'Manage'}).click(); await box.getByRole('button', {name: 'Logs', exact: true}).click(); await box.getByText('started').waitFor(); await box.getByRole('button', {name: 'Close'}).click();
    await d.getByRole('button', {name: 'Manage'}).click(); await box.getByRole('button', {name: 'Edit'}).click(); const y = box.locator('textarea[name=compose]'); await y.waitFor(); const text = await y.inputValue(); await y.fill(text.replace('"./config"', '"/opt/x"')); await box.getByRole('button', {name: 'Save and restart'}).click();
    await box.getByText(/isn't in the NAS/).waitFor(); await shot('d11-bad-edit'); await y.fill(text.replace('8096:80', '8097:80')); await box.getByRole('button', {name: 'Save and restart'}).click(); await box.waitFor({state: 'hidden'}); await d.getByRole('link', {name: '8097'}).waitFor({timeout: 60000}); step('a bad compose edit gives the reason, a good one works');
    await d.getByRole('button', {name: 'Stop'}).click(); await d.getByText('Stopped').waitFor({timeout: 60000}); await d.getByRole('button', {name: 'Start', exact: true}).click(); await d.getByText('Running', {exact: true}).waitFor({timeout: 60000});
    await d.getByRole('button', {name: 'Manage'}).click(); await box.getByRole('button', {name: 'Delete app'}).click(); await box.getByText('will be deleted for good').waitFor(); await shot('d12-delete'); await box.getByRole('button', {name: 'Delete for good'}).click(); await d.getByText('No apps yet').waitFor({timeout: 60000});
    await d.getByRole('button', {name: 'Remove unused images'}).click(); await box.getByRole('button', {name: 'Clean up', exact: true}).click(); await box.getByText('freed').waitFor(); await box.getByRole('button', {name: 'Close'}).click(); step('stop, start, delete and remove images');
    page = p; await p.reload(); await p.getByText('0 containers running').waitFor(); await clean(p, 'admin');
    await d.emulateMedia({colorScheme: 'dark'}); page = d; await d.setViewportSize({width: 1000, height: 800}); await shot('d13-dark');
    if (errors.length) throw Error(errors.join('\n')); await b.close();
  } catch (e) { await shot('d-failed', {fullPage: true}).catch(() => 0); console.error(errors.join('\n'), e); process.exit(1); }
})();
