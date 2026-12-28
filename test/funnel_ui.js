// Turns the public website on and off on the admin page in a real browser:  node funnel_ui.js URL PASSWORD PUBLIC_LINK SHOTS_FOLDER
const {chromium} = require('playwright'), path = require('path');
const [url, pw, link, shots] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch(), errors = [], ctx = await b.newContext({viewport: {width: 420, height: 900}, deviceScaleFactor: 2, locale: 'th-TH'});
  const p = await ctx.newPage(); p.setDefaultTimeout(30000); p.on('pageerror', e => errors.push(String(e)));
  const step = m => console.log('  ' + m), box = p.locator('section', {has: p.getByRole('heading', {name: 'Plugins', exact: true})}), dlg = p.locator('dialog');
  const tick = dlg.locator('[name=public]'), warn = dlg.getByText('Anyone with the link can view every file');
  try {
    await p.goto(url + '/admin'); await p.getByLabel('Admin password').fill(pw); await p.getByRole('button', {name: 'Sign in'}).click();
    await box.getByRole('link', {name: link}).waitFor(); await box.screenshot({path: path.join(shots, 'funnel-on.png')}); step('the plugin row shows the public link');
    await box.getByRole('button', {name: 'Settings'}).click(); if (!await tick.isChecked() || !await warn.isVisible()) throw Error('the form must show that it is on, with the warning');
    await dlg.screenshot({path: path.join(shots, 'funnel-form.png')}); await tick.uncheck(); if (await warn.isVisible()) throw Error('no warning needed when it isn\'t on');
    await dlg.getByRole('button', {name: 'Save'}).click(); await box.getByText('Outsiders can open it at').waitFor({state: 'detached'}); step('can be turned off on the admin page');
    await box.getByRole('button', {name: 'Settings'}).click(); await tick.check(); if (!await warn.isVisible()) throw Error('the warning must show before turning it on');
    await dlg.getByRole('button', {name: 'Save'}).click(); await box.getByText('Outsiders can open it at').waitFor({timeout: 60000}); step('can be turned on from the admin page');
    for (const s of [{state: 'vpn'}, {state: 'unsupported'}, {state: 'enable', link: 'https://login.tailscale.com/f/funnel'}, {state: 'enable'}, {state: 'opening', detail: 'This name isn\'t in DNS yet. It usually takes up to 10 minutes'}, {state: 'error', url: link, detail: 'Can\'t be reached from the internet: timeout'}]) {
      await p.evaluate(s => {clearTimeout(timer); S.plugins.find(p => p.id === 'web').site = s; draw()}, s); await box.screenshot({path: path.join(shots, `funnel-${s.state}${s.link ? '-link' : ''}.png`)});
      if (/undefined|null|\[object/.test(await box.innerText())) throw Error('wrong text in state ' + s.state);
    }
    if (await p.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw Error('wider than the screen');
    if (errors.length) throw Error(errors.join('\n')); step('every state shows correctly and fits the screen');
  } catch (e) { await p.screenshot({path: path.join(shots, 'funnel-fail.png')}).catch(() => {}); console.error(e.message); process.exitCode = 1; }
  await b.close();
})();
