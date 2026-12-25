// ใช้ terminal ผ่านหน้าผู้ดูแลด้วยเบราว์เซอร์จริง:  node term_ui.js URL รหัส โฟลเดอร์ภาพ
const {chromium, devices} = require('playwright'), path = require('path');
const [url, pw, shots] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch(), errors = [], step = m => console.log('  ' + m);
  const open = async o => {
    const ctx = await b.newContext({locale: 'th-TH', timezoneId: 'Asia/Bangkok', ...o}), p = await ctx.newPage(); p.setDefaultTimeout(20000);
    p.on('pageerror', e => errors.push(String(e))); p.on('console', m => m.type() === 'error' && !/401|400/.test(m.text()) && errors.push(m.text()));
    await p.goto(url + '/admin'); await p.getByLabel('รหัสผ่านผู้ดูแล').fill(pw); await p.getByRole('button', {name: 'เข้าสู่ระบบ'}).click();
    await p.getByRole('button', {name: 'Terminal', exact: true}).click(); await p.getByRole('heading', {name: 'Terminal'}).waitFor(); return p;
  };
  const shot = (p, n) => p.screenshot({path: path.join(shots, n + '.png')}), screen = p => p.locator('.xterm-rows').innerText();
  const sees = async (p, re) => { for (let i = 0; i < 100; i++) { if (re.test((await screen(p)).replace(/\u00a0/g, ' '))) return; await p.waitForTimeout(200); } throw Error('ไม่เห็น ' + re + ' ใน:\n' + await screen(p)); };
  const enter = async (p, w = pw) => { await p.getByLabel('รหัสผ่านผู้ดูแล').fill(w); await p.getByRole('button', {name: 'เปิด terminal'}).click(); };
  let p;
  try {
    p = await open({viewport: {width: 1000, height: 640}, deviceScaleFactor: 2});
    let go; await p.route('**/admin/xterm.js', async r => { await new Promise(f => go = f); await r.continue(); }); // เน็ตช้า: กดก่อนโหลดเสร็จต้องไม่หายเงียบ
    p.reload().catch(() => {}); await p.waitForTimeout(1500); if (!go || !await p.getByRole('button', {name: 'เปิด terminal'}).isDisabled()) throw Error('ปุ่มต้องยังกดไม่ได้'); go(); await p.locator('#open:enabled').waitFor(); await p.unroute('**/admin/xterm.js'); step('ปุ่มกดได้เมื่อหน้าพร้อมแล้วเท่านั้น');
    await p.route('**/admin/xterm.js', r => r.abort()); await p.reload(); await p.getByText('โหลดหน้านี้ไม่ครบ').waitFor(); await p.unroute('**/admin/xterm.js'); await p.reload(); errors.length = 0; step('โหลดไม่ครบแล้วบอก');
    await enter(p, 'wrong-pass'); await p.getByText('รหัสผ่านไม่ถูกต้อง').waitFor(); await shot(p, 't1-ใส่รหัส'); step('รหัสผิดเข้าไม่ได้');
    await enter(p); await sees(p, /nas:\/data# *$/m);
    await p.keyboard.type('mkdir docs/รูปครอบครัว && touch "docs/ใบเสร็จ ที่ผ่านมา.pdf" && ls -l docs\n'); await sees(p, /ใบเสร็จ ที่ผ่านมา\.pdf/); step('พิมพ์คำสั่งและชื่อไทยได้');
    await p.keyboard.type('btrfs filesystem df /data; df -h /data\n'); await sees(p, /Metadata/); await shot(p, 't2-คอม');
    await p.keyboard.type('vi docs/note.txt\n'); await sees(p, /note\.txt/); await p.keyboard.type('iสวัสดี NAS'); await p.keyboard.press('Escape'); await shot(p, 't3-vi');
    await p.keyboard.type(':wq\n'); await sees(p, /nas:\/data# *$/m); await p.keyboard.type('clear; cat docs/note.txt\n'); await sees(p, /^สวัสดี NAS/m); step('แก้ไฟล์ด้วย vi ได้');
    const w = await p.evaluate(() => document.querySelector('.xterm-rows').childElementCount); await p.setViewportSize({width: 1000, height: 420}); await p.waitForTimeout(600);
    if (await p.evaluate(() => document.querySelector('.xterm-rows').childElementCount) >= w) throw Error('ไม่ปรับขนาดตามหน้าต่าง');
    await p.keyboard.type('clear; stty size\n'); await sees(p, new RegExp('^' + await p.evaluate(() => document.querySelector('.xterm-rows').childElementCount) + ' ', 'm')); step('ขนาดตรงกับหน้าต่าง');
    await p.keyboard.type('clear; echo พิมพ์'); await p.setViewportSize({width: 900, height: 600}); await p.waitForTimeout(600); await p.keyboard.type('ค้างไว้\n'); await sees(p, /^พิมพ์ค้างไว้/m); step('ปรับขนาดระหว่างพิมพ์ ข้อความไม่หาย');

    // เน็ตหลุดแล้วกลับมา: คำสั่งที่รันอยู่ต้องไม่หาย และห้ามมีตัวอักษรเกินมาในบรรทัดคำสั่ง
    await p.keyboard.type('clear; sleep 4; echo เสร็จระหว่างหลุด\n'); await p.context().setOffline(true); await p.evaluate(() => window.dispatchEvent(new Event('offline')));
    await p.waitForTimeout(500); await p.context().setOffline(false); await sees(p, /^เสร็จระหว่างหลุด[\s\S]*nas:\/data# *$/m); step('คำสั่งยังอยู่หลังเน็ตสะดุด');
    p.on('dialog', d => d.accept()); await p.getByRole('button', {name: 'ปิด terminal'}).click(); await p.getByText('Terminal ปิดแล้ว').waitFor(); step('ปุ่มปิด terminal');

    p = await open(devices['Pixel 7']); await enter(p); await sees(p, /nas:\/data# *$/m);
    await p.getByRole('button', {name: 'พิมพ์หรือวาง'}).tap(); await p.locator('#text').fill('ls -l docs'); await p.getByRole('button', {name: 'ส่งและรัน'}).tap(); await sees(p, /note\.txt/); step('มือถือ: ส่งคำสั่งจากกล่องข้อความ');
    await p.keyboard.type('sleep 50'); await p.keyboard.press('Enter'); await p.waitForTimeout(500); await p.getByRole('button', {name: 'หยุดคำสั่ง'}).tap(); await sees(p, /\^C/);
    await p.getByRole('button', {name: 'ขึ้น'}).tap(); await sees(p, /# sleep 50 *$/m); await p.getByRole('button', {name: 'Ctrl', exact: true}).tap(); await p.keyboard.type('u'); await sees(p, /\^C[\s\S]*nas:\/data# *$/m); step('มือถือ: ปุ่มลูกศร Ctrl และหยุดคำสั่ง');
    await shot(p, 't4-มือถือ');
    const over = await p.evaluate(() => document.documentElement.scrollWidth - innerWidth); if (over > 0) throw Error('หน้าล้นจอ ' + over);
    await p.reload(); await p.getByRole('heading', {name: 'Terminal'}).waitFor(); if (!await p.locator('#term').isHidden()) throw Error('โหลดใหม่ต้องถามรหัส'); step('โหลดหน้าใหม่ต้องใส่รหัสอีกครั้ง');
    if (errors.length) throw Error(errors.join('\n'));
  } catch (e) { if (p) await shot(p, 'ล้มเหลว-terminal').catch(() => {}); console.error(e, errors); process.exitCode = 1; }
  await b.close();
})();
