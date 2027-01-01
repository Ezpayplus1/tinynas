// Uses the terminal on the admin page in a real browser:  node term_ui.js URL PASSWORD SHOTS_FOLDER
const {chromium, devices} = require('playwright'), path = require('path');
const [url, pw, shots] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch(), errors = [], step = m => console.log('  ' + m);
  const open = async o => {
    const ctx = await b.newContext({locale: 'th-TH', timezoneId: 'Asia/Bangkok', ...o}), p = await ctx.newPage(); p.setDefaultTimeout(20000);
    p.on('pageerror', e => errors.push(String(e))); p.on('console', m => m.type() === 'error' && !/401|400/.test(m.text()) && errors.push(m.text()));
    await p.goto(url + '/admin'); await p.getByLabel('Admin password').fill(pw); await p.getByRole('button', {name: 'Sign in'}).click();
    await p.getByRole('button', {name: 'Terminal', exact: true}).click(); await p.getByRole('heading', {name: 'Terminal'}).waitFor(); return p;
  };
  const shot = (p, n) => p.screenshot({path: path.join(shots, n + '.png')}), screen = p => p.locator('.xterm-rows').innerText();
  const sees = async (p, re) => { for (let i = 0; i < 100; i++) { if (re.test((await screen(p)).replace(/\u00a0/g, ' '))) return; await p.waitForTimeout(200); } throw Error('not seen: ' + re + ' in:\n' + await screen(p)); };
  const enter = async (p, w = pw) => { await p.getByLabel('Admin password').fill(w); await p.getByRole('button', {name: 'Open terminal'}).click(); };
  let p;
  try {
    p = await open({viewport: {width: 1000, height: 640}, deviceScaleFactor: 2});
    let go; await p.route('**/admin/xterm.js', async r => { await new Promise(f => go = f); await r.continue(); }); // Slow connection: a press before loading is done must not vanish silently
    p.reload().catch(() => {}); await p.waitForTimeout(1500); if (!go || !await p.getByRole('button', {name: 'Open terminal'}).isDisabled()) throw Error('the button must not be ready yet'); go(); await p.locator('#open:enabled').waitFor(); await p.unroute('**/admin/xterm.js'); step('the button works only once the page is ready');
    await p.route('**/admin/xterm.js', r => r.abort()); await p.reload(); await p.getByText('The page did not load fully').waitFor(); await p.unroute('**/admin/xterm.js'); await p.reload(); errors.length = 0; step('says when the page did not load fully');
    await enter(p, 'wrong-pass'); await p.getByText('Wrong password').waitFor(); await shot(p, 't1-password'); step('a wrong password can\'t get in');
    await enter(p); await sees(p, /nas:\/data# *$/m);
    await p.keyboard.type('mkdir docs/รูปครอบครัว && touch "docs/ใบเสร็จ ที่ผ่านมา.pdf" && ls -l docs\n'); await sees(p, /ใบเสร็จ ที่ผ่านมา\.pdf/); step('can type commands and Thai names');
    await p.keyboard.type('btrfs filesystem df /data; df -h /data\n'); await sees(p, /Metadata/); await shot(p, 't2-computer');
    await p.keyboard.type('vi docs/note.txt\n'); await sees(p, /note\.txt/); await p.keyboard.type('iสวัสดี NAS'); await p.keyboard.press('Escape'); await sees(p, /^- docs\/note\.txt \[Modified\]/m); await shot(p, 't3-vi'); // vi drops what comes right after Esc, so wait for it
    await p.keyboard.type(':wq\n'); await sees(p, /nas:\/data# *$/m); await p.keyboard.type('clear; cat docs/note.txt\n'); await sees(p, /^สวัสดี NAS/m); step('can edit a file with vi');
    const w = await p.evaluate(() => document.querySelector('.xterm-rows').childElementCount); await p.setViewportSize({width: 1000, height: 420}); await p.waitForTimeout(600);
    if (await p.evaluate(() => document.querySelector('.xterm-rows').childElementCount) >= w) throw Error('doesn\'t resize with the window');
    await p.keyboard.type('clear; stty size\n'); await sees(p, new RegExp('^' + await p.evaluate(() => document.querySelector('.xterm-rows').childElementCount) + ' ', 'm')); step('the size matches the window');
    await p.keyboard.type('clear; echo พิมพ์'); await p.setViewportSize({width: 900, height: 600}); await p.waitForTimeout(600); await p.keyboard.type('ค้างไว้\n'); await sees(p, /^พิมพ์ค้างไว้/m); step('text isn\'t lost when resizing while typing');

    // The connection drops and comes back: the running command must not be lost, and no extra characters may appear on the command line
    await p.keyboard.type('clear; sleep 4; echo เสร็จระหว่างหลุด\n'); await p.context().setOffline(true); await p.evaluate(() => window.dispatchEvent(new Event('offline')));
    await p.waitForTimeout(500); await p.context().setOffline(false); await sees(p, /^เสร็จระหว่างหลุด[\s\S]*nas:\/data# *$/m); step('the command is still there after the connection hiccups');
    p.on('dialog', d => d.accept()); await p.getByRole('button', {name: 'Close terminal'}).click(); await p.getByText('Terminal closed').waitFor(); step('the button that closes the terminal');

    p = await open(devices['Pixel 7']); await enter(p); await sees(p, /nas:\/data# *$/m);
    await p.getByRole('button', {name: 'Type or paste'}).tap(); await p.locator('#text').fill('ls -l docs'); await p.getByRole('button', {name: 'Send and run'}).tap(); await sees(p, /note\.txt/); step('phone: send a command from the text box');
    await p.keyboard.type('sleep 50'); await p.keyboard.press('Enter'); await p.waitForTimeout(500); await p.getByRole('button', {name: 'Stop command'}).tap(); await sees(p, /\^C/);
    await p.getByRole('button', {name: 'Up'}).tap(); await sees(p, /# sleep 50 *$/m); await p.getByRole('button', {name: 'Ctrl', exact: true}).tap(); await p.keyboard.type('u'); await sees(p, /\^C[\s\S]*nas:\/data# *$/m); step('phone: arrow keys, Ctrl and stopping a command');
    await shot(p, 't4-phone');
    const over = await p.evaluate(() => document.documentElement.scrollWidth - innerWidth); if (over > 0) throw Error('the page is wider than the screen ' + over);
    await p.reload(); await p.getByRole('heading', {name: 'Terminal'}).waitFor(); if (!await p.locator('#term').isHidden()) throw Error('a reload must ask for the password'); step('reloading the page asks for the password again');
    if (errors.length) throw Error(errors.join('\n'));
  } catch (e) { if (p) await shot(p, 'failed-terminal').catch(() => {}); console.error(e, errors); process.exitCode = 1; }
  await b.close();
})();
