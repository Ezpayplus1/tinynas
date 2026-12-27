// เปิดปิดเว็บสาธารณะผ่านหน้าผู้ดูแลด้วยเบราว์เซอร์จริง:  node funnel_ui.js URL รหัส ลิงก์สาธารณะ โฟลเดอร์ภาพ
const {chromium} = require('playwright'), path = require('path');
const [url, pw, link, shots] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch(), errors = [], ctx = await b.newContext({viewport: {width: 420, height: 900}, deviceScaleFactor: 2, locale: 'th-TH'});
  const p = await ctx.newPage(); p.setDefaultTimeout(30000); p.on('pageerror', e => errors.push(String(e)));
  const step = m => console.log('  ' + m), box = p.locator('section', {has: p.getByRole('heading', {name: 'ปลั๊กอิน', exact: true})}), dlg = p.locator('dialog');
  const tick = dlg.locator('[name=public]'), warn = dlg.getByText('ทุกคนที่มีลิงก์จะเปิดดูไฟล์ทุกไฟล์');
  try {
    await p.goto(url + '/admin'); await p.getByLabel('รหัสผ่านผู้ดูแล').fill(pw); await p.getByRole('button', {name: 'เข้าสู่ระบบ'}).click();
    await box.getByRole('link', {name: link}).waitFor(); await box.screenshot({path: path.join(shots, 'funnel-on.png')}); step('แถวปลั๊กอินแสดงลิงก์สาธารณะ');
    await box.getByRole('button', {name: 'ตั้งค่า'}).click(); if (!await tick.isChecked() || !await warn.isVisible()) throw Error('ฟอร์มต้องแสดงว่าเปิดอยู่พร้อมคำเตือน');
    await dlg.screenshot({path: path.join(shots, 'funnel-form.png')}); await tick.uncheck(); if (await warn.isVisible()) throw Error('ไม่ได้เปิดแล้วไม่ต้องเตือน');
    await dlg.getByRole('button', {name: 'บันทึก'}).click(); await box.getByText('คนนอกเปิดได้ที่').waitFor({state: 'detached'}); step('ปิดจากหน้าผู้ดูแลได้');
    await box.getByRole('button', {name: 'ตั้งค่า'}).click(); await tick.check(); if (!await warn.isVisible()) throw Error('ก่อนเปิดต้องเห็นคำเตือน');
    await dlg.getByRole('button', {name: 'บันทึก'}).click(); await box.getByText('คนนอกเปิดได้ที่').waitFor({timeout: 60000}); step('เปิดจากหน้าผู้ดูแลได้');
    for (const s of [{state: 'vpn'}, {state: 'unsupported'}, {state: 'enable', link: 'https://login.tailscale.com/f/funnel'}, {state: 'enable'}, {state: 'opening', detail: 'ชื่อนี้ยังไม่ขึ้นใน DNS ปกติใช้เวลาไม่เกิน 10 นาที'}, {state: 'error', url: link, detail: 'เข้าจากอินเทอร์เน็ตไม่ได้: timeout'}]) {
      await p.evaluate(s => {clearTimeout(timer); S.plugins.find(p => p.id === 'web').site = s; draw()}, s); await box.screenshot({path: path.join(shots, `funnel-${s.state}${s.link ? '-link' : ''}.png`)});
      if (/undefined|null|\[object/.test(await box.innerText())) throw Error('ข้อความผิดในสถานะ ' + s.state);
    }
    if (await p.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw Error('ล้นจอ');
    if (errors.length) throw Error(errors.join('\n')); step('ทุกสถานะแสดงถูกต้อง ไม่ล้นจอ');
  } catch (e) { await p.screenshot({path: path.join(shots, 'funnel-fail.png')}).catch(() => {}); console.error(e.message); process.exitCode = 1; }
  await b.close();
})();
