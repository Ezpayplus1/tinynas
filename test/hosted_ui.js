// ตั้งค่า TinyNAS บน Linux ครั้งแรกผ่านหน้าผู้ดูแลด้วยเบราว์เซอร์จริง:  node hosted_ui.js URL รหัส โฟลเดอร์ภาพ
const {chromium} = require('playwright'), path = require('path');
const [url, pw, shots] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch(), errors = [];
  const ctx = await b.newContext({viewport: {width: 900, height: 1000}, deviceScaleFactor: 2, locale: 'th-TH', timezoneId: 'Asia/Bangkok'});
  const p = await ctx.newPage(); p.setDefaultTimeout(30000); p.on('pageerror', e => errors.push(String(e)));
  const step = m => console.log('  ' + m), shot = (n, o = {}) => p.screenshot({path: path.join(shots, n + '.png'), ...o}), dlg = p.locator('dialog');
  const has = async (t, want = true) => { if ((await p.getByText(t).count() > 0) !== want) throw Error((want ? 'ไม่พบ ' : 'ไม่ควรมี ') + t); };
  try {
    await p.goto(url + '/admin'); await p.locator('input[type=password]').nth(1).waitFor(); for (const f of await p.locator('input[type=password]').all()) await f.fill(pw); await shot('h1-ตั้งรหัส'); await p.locator('form button').last().click();
    await p.getByRole('heading', {name: 'พื้นที่เก็บข้อมูล'}).waitFor(); await shot('h2-เริ่มต้น', {fullPage: true});
    if (/(^|\n)(false|null|undefined)(\n|$)/.test(await p.locator('body').innerText())) throw Error('มีค่าภายในหลุดขึ้นหน้าเว็บ'); await has('ปิดเครื่อง', false); await has('ที่อยู่ IP', false); step('ไม่มีปุ่มที่ไปยุ่งกับเครื่อง');
    await p.getByRole('button', {name: 'ใช้พื้นที่ว่างในเครื่องนี้'}).click(); await dlg.locator('input[name=gb]').fill('3'); await shot('h3-ใช้พื้นที่ว่าง');
    await dlg.locator('button').last().click(); await dlg.waitFor({state: 'hidden'}); await p.getByText('อยู่ในไฟล์ /var/lib/tinynas/pool.img').waitFor(); step('สร้างที่เก็บข้อมูลจากพื้นที่ว่าง');
    await p.getByRole('button', {name: 'เพิ่มผู้ใช้'}).click(); await dlg.locator('input').first().fill('ann'); for (const f of await dlg.locator('input[type=password]').all()) await f.fill('user-pass-1'); await dlg.locator('button').last().click(); await dlg.waitFor({state: 'hidden'});
    await p.getByRole('button', {name: 'เพิ่มแชร์'}).click(); await dlg.locator('input').first().fill('docs'); await dlg.locator('button').last().click(); await dlg.waitFor({state: 'hidden'});
    await p.getByText('smb://localhost').waitFor(); await p.getByText('/srv/tinynas').first().waitFor(); step('เพิ่มผู้ใช้และแชร์ เห็นที่อยู่บนเครื่องนี้');
    await p.getByRole('button', {name: 'ขยายพื้นที่'}).click(); await dlg.getByText('ตอนนี้ 3 GB').waitFor(); await dlg.locator('input[name=gb]').fill('4'); await shot('h4-ขยาย'); await dlg.locator('button').last().click(); await dlg.waitFor({state: 'hidden'});
    await p.getByText(/จาก (4(\.0)?|3\.[789]) GB/).waitFor(); step('ขยายพื้นที่');
    await p.waitForTimeout(1500); await shot('h5-พร้อมใช้', {fullPage: true}); await p.setViewportSize({width: 390, height: 844}); await shot('h6-มือถือ', {fullPage: true});
    if (await p.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw Error('หน้าล้นจอมือถือ');
    if (errors.length) throw Error(errors.join('\n')); await b.close();
  } catch (e) { await shot('h-ล้มเหลว', {fullPage: true}).catch(() => 0); console.error(errors.join('\n'), e); process.exit(1); }
})();
