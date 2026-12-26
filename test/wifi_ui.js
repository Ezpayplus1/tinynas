// เลือก Wi-Fi ผ่านหน้าผู้ดูแลด้วยเบราว์เซอร์จริง:  node wifi_ui.js URL รหัสผู้ดูแล รหัสWiFi โฟลเดอร์รูป
const {chromium} = require('playwright'), path = require('path');
const [url, pw, key, shots] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch(), errors = [];
  const ctx = await b.newContext({viewport: {width: 390, height: 844}, deviceScaleFactor: 2, locale: 'th-TH', timezoneId: 'Asia/Bangkok'});
  const p = await ctx.newPage(); p.setDefaultTimeout(40000); p.on('pageerror', e => errors.push(String(e)));
  const step = m => console.log('  ' + m), shot = (n, o = {}) => p.screenshot({path: path.join(shots, n + '.png'), ...o}), dlg = p.locator('dialog');
  try {
    await p.goto(url + '/admin'); await p.locator('input[type=password]').fill(pw); await p.keyboard.press('Enter'); await p.getByText('ยังไม่ได้เลือกเครือข่าย').waitFor();
    await p.getByRole('button', {name: 'เลือก Wi-Fi'}).click(); const net = dlg.locator('select[name=net]'); await net.waitFor();
    await net.selectOption({label: (await net.locator('option').allTextContents()).find(t => t.startsWith('บ้าน Test'))}); await shot('w1-เลือกเครือข่าย');
    if (await dlg.locator('input[name=ssid]').isVisible() || !await dlg.locator('input[name=pw]').isVisible()) throw Error('ช่องที่แสดงไม่ตรงกับเครือข่ายที่เลือก');
    await dlg.locator('input[name=pw]').fill('wrong password'); await dlg.getByRole('button', {name: 'เชื่อมต่อ'}).click(); await dlg.getByText('รหัส Wi-Fi ไม่ถูกต้อง').waitFor(); await shot('w2-รหัสผิด'); step('รหัสผิด บอกในหน้าต่างเดิม');
    await net.selectOption({label: (await net.locator('option').allTextContents()).find(t => t.startsWith('cafe open'))}); if (await dlg.locator('input[name=pw]').isVisible()) throw Error('เครือข่ายเปิดไม่ควรถามรหัส');
    await net.selectOption(''); await dlg.locator('input[name=ssid]').waitFor(); await dlg.locator('input[name=open]').check(); if (await dlg.locator('input[name=pw]').isVisible()) throw Error('ติ๊กไม่มีรหัสแล้วยังถาม'); await dlg.locator('input[name=open]').uncheck(); await shot('w3-ชื่อที่ซ่อน');
    await dlg.locator('input[name=ssid]').fill('บ้าน Test'); await dlg.locator('input[name=pw]').fill(key); await dlg.getByRole('button', {name: 'เชื่อมต่อ'}).click(); await dlg.waitFor({state: 'hidden'});
    await p.getByText('ต่ออยู่ · สัญญาณ').waitFor(); await p.getByText('พักไว้ เพราะสายแลน').waitFor(); step('พิมพ์ชื่อเองแล้วต่อได้ และบอกว่าพักให้สายแลน'); await p.getByRole('heading', {name: 'เครือข่าย'}).scrollIntoViewIfNeeded(); await shot('w4-ต่อแล้ว');
    if (await p.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw Error('หน้าล้นจอมือถือ');
    if (/(^|\n)(false|null|undefined)(\n|$)/.test(await p.locator('body').innerText())) throw Error('มีค่าภายในหลุดขึ้นหน้าเว็บ');
    if (errors.length) throw Error(errors.join('\n')); await b.close();
  } catch (e) { await shot('w-ล้มเหลว', {fullPage: true}).catch(() => 0); console.error(errors.join('\n'), e); process.exit(1); }
})();
