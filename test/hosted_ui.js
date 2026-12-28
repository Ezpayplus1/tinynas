// Sets up TinyNAS on Linux for the first time on the admin page in a real browser:  node hosted_ui.js URL PASSWORD SHOTS_FOLDER
const {chromium} = require('playwright'), path = require('path');
const [url, pw, shots] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch(), errors = [];
  const ctx = await b.newContext({viewport: {width: 900, height: 1000}, deviceScaleFactor: 2, locale: 'th-TH', timezoneId: 'Asia/Bangkok'});
  const p = await ctx.newPage(); p.setDefaultTimeout(30000); p.on('pageerror', e => errors.push(String(e)));
  const step = m => console.log('  ' + m), shot = (n, o = {}) => p.screenshot({path: path.join(shots, n + '.png'), ...o}), dlg = p.locator('dialog');
  const has = async (t, want = true) => { if ((await p.getByText(t).count() > 0) !== want) throw Error((want ? 'not found: ' : 'should not have ') + t); };
  try {
    await p.goto(url + '/admin'); await p.locator('input[type=password]').nth(1).waitFor(); for (const f of await p.locator('input[type=password]').all()) await f.fill(pw); await shot('h1-set-password'); await p.locator('form button').last().click();
    await p.getByRole('heading', {name: 'Storage'}).waitFor(); await shot('h2-start', {fullPage: true});
    if (/(^|\n)(false|null|undefined)(\n|$)/.test(await p.locator('body').innerText())) throw Error('an internal value leaked onto the page'); await has('Shut down', false); await has('IP address', false); step('no buttons that meddle with the machine');
    await p.getByRole('button', {name: 'Use free space on this machine'}).click(); await dlg.locator('input[name=gb]').fill('3'); await shot('h3-use-free-space');
    await dlg.locator('button').last().click(); await dlg.waitFor({state: 'hidden'}); await p.getByText('Inside the file /var/lib/tinynas/pool.img').waitFor(); step('create storage from free space');
    await p.getByRole('button', {name: 'Add user'}).click(); await dlg.locator('input').first().fill('ann'); for (const f of await dlg.locator('input[type=password]').all()) await f.fill('user-pass-1'); await dlg.locator('button').last().click(); await dlg.waitFor({state: 'hidden'});
    await p.getByRole('button', {name: 'Add share'}).click(); await dlg.locator('input').first().fill('docs'); await dlg.locator('button').last().click(); await dlg.waitFor({state: 'hidden'});
    await p.getByText('smb://localhost').waitFor(); await p.getByText('/srv/tinynas').first().waitFor(); step('add a user and a share, and see the address on this machine');
    await p.getByRole('button', {name: 'Add user'}).click(); await dlg.locator('input').first().fill('bob'); for (const f of await dlg.locator('input[type=password]').all()) await f.fill('user-pass-2'); await dlg.locator('button').last().click(); await dlg.waitFor({state: 'hidden'}); await p.locator('b', {hasText: /^bob$/}).waitFor(); await has('Everyone can edit');
    const open = () => p.getByRole('button', {name: 'Access', exact: true}).click(), save = () => dlg.locator('button').last().click(), who = u => dlg.locator('select[name=u_' + u + ']');
    await open(); if (await who('bob').isVisible()) throw Error('the everyone mode shouldn\'t list people'); await dlg.locator('select[name=mode]').selectOption('each'); if (await who('ann').inputValue() !== 'w') throw Error('must start from the access that is already set');
    await who('ann').selectOption(''); await who('bob').selectOption(''); await save(); await dlg.getByText('No one has access').waitFor(); await who('ann').selectOption('w'); await who('bob').selectOption('r'); await shot('h7-access'); await save(); await dlg.waitFor({state: 'hidden'}); await p.getByText('Can edit: ann · View only: bob').waitFor(); step('set access per person');
    await open(); if (await who('ann').inputValue() !== 'w' || await who('bob').inputValue() !== 'r') throw Error('the access is different when the form is opened again'); await dlg.locator('select[name=mode]').selectOption('all'); await save(); await dlg.waitFor({state: 'hidden'}); await p.getByText('Everyone can edit').first().waitFor(); step('back to everyone');
    await p.getByRole('button', {name: 'Add space'}).click(); await dlg.getByText('3 GB now').waitFor(); await dlg.locator('input[name=gb]').fill('4'); await shot('h4-grow'); await dlg.locator('button').last().click(); await dlg.waitFor({state: 'hidden'});
    await p.getByText(/of (4(\.0)?|3\.[789]) GB/).waitFor(); step('Add space');
    await p.waitForTimeout(1500); await shot('h5-ready', {fullPage: true}); await p.setViewportSize({width: 390, height: 844}); await shot('h6-phone', {fullPage: true});
    if (await p.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw Error('the page is wider than a phone screen');
    if (errors.length) throw Error(errors.join('\n')); await b.close();
  } catch (e) { await shot('h-failed', {fullPage: true}).catch(() => 0); console.error(errors.join('\n'), e); process.exit(1); }
})();
