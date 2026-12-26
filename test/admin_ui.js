// เลือก RAID (ถ้าส่ง raid) แล้วอัปเดตและย้อนรุ่นผ่านหน้าผู้ดูแลด้วยเบราว์เซอร์จริง:  node admin_ui.js URL รหัส ไฟล์อัปเดต โฟลเดอร์ภาพ [raid]
const {chromium} = require('playwright'), path = require('path');
const [url, pw, file, shots, raid] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch(), errors = [];
  const ctx = await b.newContext({viewport: {width: 390, height: 844}, deviceScaleFactor: 2, locale: 'th-TH', timezoneId: 'Asia/Bangkok'});
  const p = await ctx.newPage(); p.setDefaultTimeout(60000); p.on('pageerror', e => errors.push(String(e)));
  const step = m => console.log('  ' + m), shot = (n, o = {}) => p.screenshot({path: path.join(shots, n + '.png'), ...o}), dlg = p.locator('dialog'), go = () => dlg.locator('button').last().click(), closed = () => dlg.waitFor({state: 'hidden'});
  const login = async () => { const i = p.locator('input[type=password]').first(); await i.waitFor({timeout: 240000}); await i.fill(pw); await p.keyboard.press('Enter'); await p.getByRole('heading', {name: 'รุ่นของระบบ'}).waitFor(); };
  const wide = async () => { if (await p.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw Error('หน้าล้นจอมือถือ'); };
  const sel = dlg.locator('select[name=raid]'), off = async v => sel.locator(`option[value=${v}]`).evaluate(o => o.disabled), info = () => dlg.locator('p[role=status]').innerText();
  const want = (a, b, m) => { if (a !== b) throw Error(m + ': ได้ ' + JSON.stringify(a)); };
  try {
    await p.goto(url + '/admin'); await login();
    if (raid) {
      await p.getByRole('button', {name: 'สร้างที่เก็บข้อมูล'}).click(); const pick = dlg.locator('input[type=checkbox]'); want(await pick.count(), 4, 'ดิสก์ที่เลือกได้');
      await pick.nth(0).check(); want(await sel.inputValue(), 'single', 'ลูกเดียว'); want(await off('raid1'), true, 'RAID 1 ต้องเลือกไม่ได้เมื่อมีลูกเดียว'); await pick.nth(1).check(); want(await sel.inputValue(), 'raid1', 'สองลูกแนะนำ RAID 1'); want(await off('raid10'), true, 'RAID 10 เมื่อมีสองลูก');
      if (!(await info()).includes('พังได้หนึ่งลูก')) throw Error(await info()); await shot('a1-สร้าง'); await wide();
      const need = await dlg.locator('code').innerText(); await dlg.locator('input[name=c]').fill(need.split(' ')[0]); await go(); await dlg.getByRole('alert').waitFor(); await dlg.locator('input[name=c]').fill(need); await go(); await closed();
      await p.getByText('MB · RAID 1 (สองสำเนา)').waitFor(); step('สร้าง RAID 1 ต้องพิมพ์ยืนยันครบทุกลูก');
      await p.getByRole('button', {name: 'เพิ่มดิสก์หรือเปลี่ยน RAID'}).click(); want(await sel.inputValue(), 'raid1', 'แบบที่ใช้อยู่'); want(await dlg.locator('input[name=c]').isVisible(), false, 'ไม่เพิ่มดิสก์ไม่ต้องยืนยันล้าง');
      await pick.nth(0).check(); await pick.nth(1).check(); want(await off('raid10'), false, 'RAID 10 เมื่อมีสี่ลูก'); await sel.selectOption('raid10'); await shot('a2-เปลี่ยน'); await dlg.locator('input[name=c]').fill(await dlg.locator('code').innerText()); await go(); await closed();
      await p.getByText('MB · RAID 10').or(p.getByText('GB · RAID 10')).waitFor(); await p.getByText('กำลังจัดข้อมูลตาม').waitFor({state: 'detached'}); await shot('a3-เสร็จ', {fullPage: true}); step('เพิ่มสองลูกแล้วเปลี่ยนเป็น RAID 10');
    }
    const box = p.locator('section', {has: p.getByRole('heading', {name: 'รุ่นของระบบ'})}), now = () => box.locator('b').first().innerText(), was = await now();
    const change = async () => { if (await dlg.locator('input[type=password]').count()) { await dlg.locator('input[type=password]').fill('wrong-password'); await go(); await dlg.getByRole('alert').waitFor(); await dlg.locator('input[type=password]').fill(pw); } await go(); await p.getByText('หน้านี้จะกลับมาเอง').waitFor(); await login(); await p.getByText('กำลังตรวจว่ารุ่นนี้ทำงานครบ').waitFor({state: 'detached', timeout: 120000}); };
    await p.getByRole('button', {name: 'อัปเดตจากไฟล์'}).click(); await shot('a4-เลือกไฟล์'); await dlg.locator('input[type=file]').setInputFiles(file); await go(); await dlg.getByText('เปลี่ยนเป็นรุ่น').first().waitFor({timeout: 240000}); await shot('a5-เปลี่ยนรุ่น'); await wide(); await change();
    want(await now(), was + '-good', 'รุ่นหลังอัปเดต'); await box.scrollIntoViewIfNeeded(); await shot('a6-รุ่นใหม่'); step('ส่งไฟล์แล้วเปลี่ยนเป็น ' + was + '-good');
    await p.getByRole('button', {name: 'เปลี่ยนไปรุ่นนี้'}).click(); await change(); want(await now(), was, 'รุ่นหลังย้อน'); step('ย้อนกลับ ' + was);
    if (/(^|\n)(false|null|undefined)(\n|$)/.test(await p.locator('body').innerText())) throw Error('มีค่าภายในหลุดขึ้นหน้าเว็บ');
    if (errors.length) throw Error(errors.join('\n')); await b.close();
  } catch (e) { await shot('a-ล้มเหลว', {fullPage: true}).catch(() => 0); console.error(errors.join('\n'), e); process.exit(1); }
})();
