// Choose a RAID type (if raid is given), then update and go back a version on the admin page in a real browser:  node admin_ui.js URL PASSWORD UPDATE_FILE SHOTS_FOLDER [raid]
const {chromium} = require('playwright'), path = require('path');
const [url, pw, file, shots, raid] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch(), errors = [];
  const ctx = await b.newContext({viewport: {width: 390, height: 844}, deviceScaleFactor: 2, locale: 'th-TH', timezoneId: 'Asia/Bangkok'});
  const p = await ctx.newPage(); p.setDefaultTimeout(60000); p.on('pageerror', e => errors.push(String(e)));
  const step = m => console.log('  ' + m), shot = (n, o = {}) => p.screenshot({path: path.join(shots, n + '.png'), ...o}), dlg = p.locator('dialog'), go = () => dlg.locator('button').last().click(), closed = () => dlg.waitFor({state: 'hidden'});
  const login = async () => { const i = p.locator('input[type=password]').first(); await i.waitFor({timeout: 240000}); await i.fill(pw); await p.keyboard.press('Enter'); await p.getByRole('heading', {name: 'System version'}).waitFor(); };
  const wide = async () => { if (await p.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw Error('the page is wider than a phone screen'); };
  const sel = dlg.locator('select[name=raid]'), off = async v => sel.locator(`option[value=${v}]`).evaluate(o => o.disabled), info = () => dlg.locator('p[role=status]').innerText();
  const want = (a, b, m) => { if (a !== b) throw Error(m + ': got ' + JSON.stringify(a)); };
  try {
    await p.goto(url + '/admin'); await login();
    if (raid) {
      await p.getByRole('button', {name: 'Create storage'}).click(); const pick = dlg.locator('input[type=checkbox]'); want(await pick.count(), 4, 'disks to choose from');
      await pick.nth(0).check(); want(await sel.inputValue(), 'single', 'one disk'); want(await off('raid1'), true, 'RAID 1 can\'t be chosen with one disk'); await pick.nth(1).check(); want(await sel.inputValue(), 'raid1', 'two disks suggest RAID 1'); want(await off('raid10'), true, 'RAID 10 with two disks');
      if (!(await info()).includes('One disk can fail')) throw Error(await info()); await shot('a1-create'); await wide();
      const need = await dlg.locator('code').innerText(); await dlg.locator('input[name=c]').fill(need.split(' ')[0]); await go(); await dlg.getByRole('alert').waitFor(); await dlg.locator('input[name=c]').fill(need); await go(); await closed();
      await p.getByText('MB · RAID 1 (two copies)').waitFor(); step('creating RAID 1 needs every disk typed in to confirm');
      await p.getByRole('button', {name: 'Add disks or change RAID'}).click(); want(await sel.inputValue(), 'raid1', 'type in use'); want(await dlg.locator('input[name=c]').isVisible(), false, 'no confirmation needed when no disk is added');
      await pick.nth(0).check(); await pick.nth(1).check(); want(await off('raid10'), false, 'RAID 10 with four disks'); await sel.selectOption('raid10'); await shot('a2-change'); await dlg.locator('input[name=c]').fill(await dlg.locator('code').innerText()); await go(); await closed();
      await p.getByText('MB · RAID 10').or(p.getByText('GB · RAID 10')).waitFor(); await p.getByText('Rearranging data for').waitFor({state: 'detached'}); await shot('a3-done', {fullPage: true}); step('add two disks and change to RAID 10');
    }
    const box = p.locator('section', {has: p.getByRole('heading', {name: 'System version'})}), now = () => box.locator('b').first().innerText(), was = await now();
    const change = async () => { if (await dlg.locator('input[type=password]').count()) { await dlg.locator('input[type=password]').fill('wrong-password'); await go(); await dlg.getByRole('alert').waitFor(); await dlg.locator('input[type=password]').fill(pw); } await go(); await p.getByText('This page comes back by itself').waitFor(); await login(); await p.getByText('Checking that this version works fully').waitFor({state: 'detached', timeout: 120000}); };
    await p.getByRole('button', {name: 'Update from file'}).click(); await shot('a4-choose-file'); await dlg.locator('input[type=file]').setInputFiles(file); await go(); await dlg.getByText('Switch to version').first().waitFor({timeout: 240000}); await shot('a5-switch'); await wide(); await change();
    want(await now(), was + '-good', 'version after the update'); await box.scrollIntoViewIfNeeded(); await shot('a6-new-version'); step('send the file and switch to ' + was + '-good');
    await p.getByRole('button', {name: 'Switch to this version'}).click(); await change(); want(await now(), was, 'version after going back'); step('went back to ' + was);
    if (/(^|\n)(false|null|undefined)(\n|$)/.test(await p.locator('body').innerText())) throw Error('an internal value leaked onto the page');
    if (errors.length) throw Error(errors.join('\n')); await b.close();
  } catch (e) { await shot('a-failed', {fullPage: true}).catch(() => 0); console.error(errors.join('\n'), e); process.exit(1); }
})();
