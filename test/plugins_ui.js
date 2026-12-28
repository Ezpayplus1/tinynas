// Uses plugins on the admin page in a real browser:  node plugins_ui.js URL PASSWORD PLUGINS_FOLDER SHOTS_FOLDER RESTIC_ADDRESS
const {chromium} = require('playwright'), fs = require('fs'), path = require('path');
const [url, pw, dir, shots, vault] = process.argv.slice(2);
const tnp = id => path.join(dir, `${id}-${JSON.parse(fs.readFileSync(path.join(__dirname, '../plugins', id, 'plugin.json'))).version}.tnp`);  // the build folder can hold older versions too
(async () => {
  const b = await chromium.launch(), errors = [];
  const ctx = await b.newContext({viewport: {width: 900, height: 1000}, deviceScaleFactor: 2, locale: 'th-TH', timezoneId: 'Asia/Bangkok'});
  const p = await ctx.newPage(); p.setDefaultTimeout(30000);
  p.on('pageerror', e => errors.push(String(e)));
  const step = m => console.log('  ' + m), shot = async (pg, n, o = {}) => pg.screenshot({path: path.join(shots, n + '.png'), ...o});
  const box = p.locator('section', {has: p.getByRole('heading', {name: 'Plugins', exact: true})}), dlg = p.locator('dialog');
  const row = n => box.locator('.row', {hasText: n});
  const add = async id => { await box.getByRole('button', {name: 'Install plugins'}).click(); await dlg.getByRole('button', {name: 'Install from a .tnp file instead'}).click(); await dlg.locator('input[type=file]').setInputFiles(tnp(id)); await dlg.getByRole('button', {name: 'Send file'}).click(); await dlg.getByText('This plugin will only be able to').waitFor(); };

  try {
  await p.goto(url + '/admin'); await p.getByLabel('Admin password').fill(pw); await p.getByRole('button', {name: 'Sign in'}).click(); await box.waitFor();
  await add('web'); await shot(p, '1-install-web');
  await dlg.getByRole('button', {name: 'Turn on'}).click(); if (!await dlg.isVisible()) throw Error('it turned on with no share chosen');
  await dlg.locator('[name=s_site]').selectOption('เว็บ'); await dlg.getByRole('button', {name: 'Turn on'}).click();
  await row('Web hosting').getByText(/· Running$/).waitFor(); step('install and turn on the web plugin');
  const [web] = await Promise.all([ctx.waitForEvent('page'), row('Web hosting').getByRole('link', {name: 'Open website'}).click()]);
  await web.getByText('The website is ready').waitFor(); await web.close(); step('the button that opens the website goes to the right place');

  await add('webdav'); await dlg.locator('[name=g_docs]').check(); await dlg.getByRole('button', {name: 'Turn on'}).click();
  await row('WebDAV').getByText('1 share ready').waitFor(); await row('WebDAV').getByText(':8081').waitFor(); step('turn on WebDAV and see its address');

  await add('backup'); await shot(p, '2-backup-settings');
  if (await dlg.locator('[name=s_at]').inputValue() !== '02:00') throw Error('the default time must be converted to local time');
  await dlg.locator('[name=g_docs]').check(); await dlg.locator('[name=s_kind]').selectOption('rest'); await dlg.locator('[name=s_url]').fill('http://127.0.0.1:9/');
  await dlg.locator('[name=s_password]').fill('my-vault-password'); await dlg.locator('[name=s_at]').fill('03:30'); await dlg.locator('[name=s_restore]').selectOption('docs');
  await dlg.getByRole('button', {name: 'Turn on'}).click(); await row('Offsite backup').getByText(/· Running$/).waitFor();
  await row('Offsite backup').getByRole('button', {name: 'Settings'}).click(); if (await dlg.locator('[name=s_at]').inputValue() !== '03:30' || await dlg.locator('[name=s_password]').inputValue()) throw Error('the saved values are different, or the password was sent back');
  await dlg.getByRole('button', {name: 'Save'}).click(); await dlg.waitFor({state: 'hidden'}); step('backup settings, with the right local time and password');
  const [bk] = await Promise.all([ctx.waitForEvent('page'), row('Offsite backup').getByRole('link', {name: 'Open the backup page'}).click()]);
  bk.on('pageerror', e => errors.push('backup: ' + e)); await bk.waitForLoadState();
  for (let i = 0; i < 20 && !await bk.getByText('every day at 03:30').count(); i++) { await bk.waitForTimeout(1000); await bk.reload(); }
  await bk.getByText('The last try failed').waitFor({timeout: 90000}); await shot(bk, '3-backup-page', {fullPage: true}); step('the backup page says the destination can\'t be reached');
  await row('Offsite backup').getByRole('button', {name: 'Settings'}).click(); await dlg.locator('[name=s_url]').fill(vault); await dlg.getByRole('button', {name: 'Save'}).click(); await dlg.waitFor({state: 'hidden'});
  for (let i = 0; i < 20 && !await bk.getByText(vault).count(); i++) { await bk.waitForTimeout(1000); await bk.reload(); }
  await bk.getByRole('button', {name: 'Back up now'}).click(); await bk.getByText('Last good backup').waitFor({timeout: 90000}); await shot(bk, '3-backup-page', {fullPage: true}); await bk.close(); step('after fixing the address a backup starts right away');

  await add('sync'); await dlg.locator('[name=g_docs]').check(); await dlg.getByRole('button', {name: 'Turn on'}).click(); await row('File sync').getByText(/· Running$/).waitFor();
  const [st] = await Promise.all([ctx.waitForEvent('page'), row('File sync').getByRole('link', {name: 'Open the Syncthing page'}).click()]);
  for (let i = 0; i < 40 && !await st.locator('text=/This Device/').first().isVisible().catch(() => 0); i++) { await st.waitForTimeout(1500); if (i % 5 === 4) await st.reload().catch(() => 0); }
  await st.waitForTimeout(3000); await shot(st, '4-syncthing'); if (!await st.locator('.identicon').first().isVisible()) throw Error('the Syncthing page doesn\'t show');
  if (await st.getByText('Set User and Password').count() && await st.getByText('Set User and Password').first().isVisible()) throw Error('it still asks to set another password');
  await st.getByRole('button', {name: /Add Folder/}).click(); await st.locator('#folderLabel').fill('งาน'); await st.waitForTimeout(500);
  const fp = await st.locator('#folderPath').inputValue(); if (!fp.startsWith('/shares/docs')) throw Error('the new folder isn\'t in a share: ' + fp);
  await st.close(); step('the Syncthing page works without another password');

  await p.waitForTimeout(1500); await box.screenshot({path: path.join(shots, '5-plugin-list.png')});
  await p.setViewportSize({width: 390, height: 844}); await box.screenshot({path: path.join(shots, '6-phone.png')});
  if (await p.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw Error('the page is wider than a phone screen');
  await row('Web hosting').getByRole('button', {name: 'Log'}).click(); await dlg.getByText('Log of Web hosting').waitFor(); await dlg.getByRole('button', {name: 'Close'}).click();
  await row('Web hosting').getByRole('button', {name: 'Turn off'}).click(); await dlg.getByRole('button', {name: 'Turn off', exact: true}).click(); await row('Web hosting').getByText(/· Off$/).waitFor();
  await row('Web hosting').getByRole('button', {name: 'Settings'}).click(); if (await dlg.locator('[name=s_site]').inputValue() !== 'เว็บ') throw Error('the settings are gone after turning it off'); await dlg.getByRole('button', {name: 'Cancel'}).click();
  await row('Web hosting').getByRole('button', {name: 'Delete'}).click(); await dlg.getByRole('button', {name: 'Delete', exact: true}).click(); await row('Web hosting').waitFor({state: 'detached'}); step('turn it off, the settings are still there, and delete it');
  if (errors.length) throw Error(errors.join('\n')); await b.close();
  } catch (e) { await shot(p, 'failed').catch(() => 0); console.error(errors.join('\n'), e); process.exit(1); }
})();
