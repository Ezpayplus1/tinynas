// ใช้ปลั๊กอิน Docker ผ่านเบราว์เซอร์จริงขนาดมือถือ:  node docker_ui.js URL รหัส โฟลเดอร์ภาพ
const {chromium} = require('playwright'), path = require('path');
const [url, pw, shots] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch({args: ['--no-proxy-server']}), errors = [];
  const ctx = await b.newContext({viewport: {width: 390, height: 844}, deviceScaleFactor: 2, locale: 'th-TH', timezoneId: 'Asia/Bangkok', hasTouch: true, isMobile: true});
  const p = await ctx.newPage(); p.setDefaultTimeout(30000); p.on('pageerror', e => errors.push(String(e)));
  let page = p; const step = m => console.log('  ' + m), shot = (n, o = {}) => page.screenshot({path: path.join(shots, n + '.png'), ...o}), dlg = p.locator('dialog');
  const clean = async (pg, what) => { if (/(^|[\s:(])(null|undefined|NaN|\[object)([\s,)]|$)/.test(await pg.locator('body').innerText())) throw Error('มีค่าภายในหลุดขึ้นหน้า ' + what);
    if (await pg.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw Error('หน้าล้นจอมือถือ: ' + what); };
  try {
    await p.goto(url + '/admin'); await p.locator('input[type=password]').first().fill(pw); await p.locator('form button').last().click();
  await p.getByText('Docker', {exact: true}).first().scrollIntoViewIfNeeded(); await shot('d1-ปลั๊กอิน');
    await p.locator('.row, li, div', {has: p.getByText('Docker', {exact: true})}).last().locator('xpath=ancestor-or-self::*[.//button][1]').getByRole('button').first().click(); await dlg.waitFor();
    if (!/สิทธิ์สูงสุด/.test(await dlg.innerText())) throw Error('ไม่ได้เตือนเรื่องสิทธิ์'); await shot('d2-เปิดใช้'); await dlg.locator('input[type=password]').fill('wrong-password'); await dlg.locator('button').last().click(); await dlg.getByText(/รหัส.*ไม่ถูกต้อง/).waitFor();
    await dlg.locator('input[name=g_docs]').check(); await dlg.locator('input[type=password]').fill(pw); await dlg.locator('button').last().click(); await dlg.waitFor({state: 'hidden'}); step('เปิดใช้จากหน้าผู้ดูแล ใส่รหัสผิดไม่ผ่าน');

    const d = page = await ctx.newPage(); d.setDefaultTimeout(30000); d.on('pageerror', e => errors.push(String(e))); const box = d.locator('dialog'), port = new URL(url); port.port = 8200;
    for (let i = 0; i < 40; i++) { const r = await d.goto(port.href).catch(() => null); if (r && r.ok()) break; await d.waitForTimeout(1500); }
    await d.getByRole('button', {name: 'เพิ่มแอป'}).waitFor({timeout: 90000}); await clean(d, 'หน้าแรก'); await shot('d3-ว่าง');
    await d.getByRole('button', {name: 'เพิ่มแอป'}).click(); const pick = box.locator('select[name=sample]');
    for (let i = 1; i < await pick.locator('option').count(); i++) { await pick.selectOption({index: i}); if (!await box.locator('input[name=id]').inputValue() || !await box.locator('input[name=image]').inputValue()) throw Error('ตัวอย่างไม่ครบ'); await clean(d, 'ตัวอย่าง ' + i); }
    await pick.selectOption({index: 1}); await shot('d4-ตัวอย่าง'); await box.evaluate(e => e.scrollTo(0, 9999)); await shot('d5-ตัวอย่างต่อ');
    await pick.selectOption({index: 0}); await box.locator('input[name=id]').fill('my-web'); await box.locator('input[name=image]').fill('web:1');
    await box.getByRole('button', {name: '+ เพิ่มพอร์ต'}).click(); await box.getByLabel('พอร์ตของ NAS').fill('8096'); await box.getByLabel('พอร์ตในแอป').fill('80');
    await box.getByRole('button', {name: '+ เพิ่มโฟลเดอร์'}).click(); await box.getByLabel('โฟลเดอร์', {exact: true}).fill('config'); await box.getByLabel('ที่อยู่ในแอป').fill('/config');
    await box.getByRole('button', {name: '+ เพิ่มโฟลเดอร์'}).click(); await box.getByLabel('เก็บที่').nth(1).selectOption('docs'); await box.getByLabel('ที่อยู่ในแอป').nth(1).fill('/media'); await box.getByRole('button', {name: 'เอาออก'}).last().click();
    await box.getByText('ตัวเลือกเพิ่มเติม').click(); await box.getByRole('button', {name: '+ เพิ่มตัวแปร'}).click(); await box.getByLabel('ชื่อ', {exact: true}).fill('WORD'); await box.getByLabel('ค่า', {exact: true}).fill('$ไทย "x"'); await shot('d6-กรอกเอง');
    await box.getByRole('button', {name: 'สร้างแล้วเปิด'}).click(); await box.waitFor({state: 'hidden'}); await d.getByText('กำลังเปิด…').waitFor(); await d.getByRole('button', {name: 'ดูความคืบหน้า'}).click(); await box.locator('pre').waitFor(); await shot('d7-คืบหน้า');
    await box.getByRole('button', {name: 'ปิด'}).click(); await d.getByText('ทำงานอยู่').waitFor({timeout: 60000}); const link = await d.getByRole('link', {name: '8096'}).getAttribute('href'); await clean(d, 'มีแอป'); await shot('d8-แอป');
    const [w] = await Promise.all([ctx.waitForEvent('page'), d.getByRole('link', {name: '8096'}).click()]); await w.getByText('one').waitFor(); await w.close(); step('สร้างแอปจากแบบฟอร์ม แล้วเปิดจากลิงก์ ' + link);

    await d.getByRole('button', {name: 'จัดการ'}).click(); await shot('d9-จัดการ'); await box.getByRole('button', {name: 'รันคำสั่ง'}).click(); await box.locator('input[name=cmd]').fill('echo "[$WORD]"; exit 3'); await box.getByRole('button', {name: 'รัน'}).last().click(); await box.getByText('[$ไทย "x"]').waitFor(); await shot('d10-คำสั่ง');
    if (await box.locator('.warn').count()) throw Error('รันสำเร็จแล้วยังขึ้นข้อผิดพลาด'); await box.getByRole('button', {name: 'ยกเลิก'}).click(); step('ตัวแปรที่พิมพ์ถึงแอปตรงตัว รันคำสั่งเห็นผล');
    await d.getByRole('button', {name: 'จัดการ'}).click(); await box.getByRole('button', {name: 'บันทึก', exact: true}).click(); await box.getByText('เริ่มแล้ว').waitFor(); await box.getByRole('button', {name: 'ปิด'}).click();
    await d.getByRole('button', {name: 'จัดการ'}).click(); await box.getByRole('button', {name: 'แก้ไข'}).click(); const y = box.locator('textarea[name=compose]'); await y.waitFor(); const text = await y.inputValue(); await y.fill(text.replace('"./config"', '"/opt/x"')); await box.getByRole('button', {name: 'บันทึกแล้วเปิดใหม่'}).click();
    await box.getByText(/ไม่มีใน NAS/).waitFor(); await shot('d11-แก้ผิด'); await y.fill(text.replace('8096:80', '8097:80')); await box.getByRole('button', {name: 'บันทึกแล้วเปิดใหม่'}).click(); await box.waitFor({state: 'hidden'}); await d.getByRole('link', {name: '8097'}).waitFor({timeout: 60000}); step('แก้ compose ผิดบอกเหตุผล แก้ถูกแล้วใช้ได้');
    await d.getByRole('button', {name: 'หยุด'}).click(); await d.getByText('หยุดอยู่').waitFor({timeout: 60000}); await d.getByRole('button', {name: 'เปิด', exact: true}).click(); await d.getByText('ทำงานอยู่').waitFor({timeout: 60000});
    await d.getByRole('button', {name: 'จัดการ'}).click(); await box.getByRole('button', {name: 'ลบแอป'}).click(); await box.getByText('หายถาวร').waitFor(); await shot('d12-ลบ'); await box.getByRole('button', {name: 'ลบถาวร'}).click(); await d.getByText('ยังไม่มีแอป').waitFor({timeout: 60000});
    await d.getByRole('button', {name: 'ล้างอิมเมจ'}).click(); await box.getByRole('button', {name: 'ล้าง', exact: true}).click(); await box.getByText('ได้พื้นที่คืน').waitFor(); await box.getByRole('button', {name: 'ปิด'}).click(); step('หยุด เปิด ลบ และล้างอิมเมจ');
    page = p; await p.reload(); await p.getByText('คอนเทนเนอร์ทำงานอยู่ 0 ตัว').waitFor(); await clean(p, 'ผู้ดูแล');
    await d.emulateMedia({colorScheme: 'dark'}); page = d; await d.setViewportSize({width: 1000, height: 800}); await shot('d13-มืด');
    if (errors.length) throw Error(errors.join('\n')); await b.close();
  } catch (e) { await shot('d-ล้มเหลว', {fullPage: true}).catch(() => 0); console.error(errors.join('\n'), e); process.exit(1); }
})();
