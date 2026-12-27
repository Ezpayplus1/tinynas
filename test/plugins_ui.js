// ใช้งานปลั๊กอินผ่านหน้าผู้ดูแลด้วยเบราว์เซอร์จริง:  node plugins_ui.js URL รหัส โฟลเดอร์ปลั๊กอิน โฟลเดอร์ภาพ ที่อยู่restic
const {chromium} = require('playwright'), fs = require('fs'), path = require('path');
const [url, pw, dir, shots, vault] = process.argv.slice(2);
const tnp = id => path.join(dir, fs.readdirSync(dir).find(f => f.startsWith(id + '-') && f.endsWith('.tnp')));
(async () => {
  const b = await chromium.launch(), errors = [];
  const ctx = await b.newContext({viewport: {width: 900, height: 1000}, deviceScaleFactor: 2, locale: 'th-TH', timezoneId: 'Asia/Bangkok'});
  const p = await ctx.newPage(); p.setDefaultTimeout(30000);
  p.on('pageerror', e => errors.push(String(e)));
  const step = m => console.log('  ' + m), shot = async (pg, n, o = {}) => pg.screenshot({path: path.join(shots, n + '.png'), ...o});
  const box = p.locator('section', {has: p.getByRole('heading', {name: 'ปลั๊กอิน', exact: true})}), dlg = p.locator('dialog');
  const row = n => box.locator('.row', {hasText: n});
  const add = async id => { await box.getByRole('button', {name: 'ติดตั้งปลั๊กอิน'}).click(); await dlg.getByRole('button', {name: 'ติดตั้งจากไฟล์ .tnp แทน'}).click(); await dlg.locator('input[type=file]').setInputFiles(tnp(id)); await dlg.getByRole('button', {name: 'ส่งไฟล์'}).click(); await dlg.getByText('ปลั๊กอินนี้จะทำได้เพียง').waitFor(); };

  try {
  await p.goto(url + '/admin'); await p.getByLabel('รหัสผ่านผู้ดูแล').fill(pw); await p.getByRole('button', {name: 'เข้าสู่ระบบ'}).click(); await box.waitFor();
  await add('web'); await shot(p, '1-ติดตั้งเว็บ');
  await dlg.getByRole('button', {name: 'เปิดใช้'}).click(); if (!await dlg.isVisible()) throw Error('เปิดได้ทั้งที่ยังไม่เลือกแชร์');
  await dlg.locator('[name=s_site]').selectOption('เว็บ'); await dlg.getByRole('button', {name: 'เปิดใช้'}).click();
  await row('โฮสต์เว็บ').getByText('ทำงานอยู่').waitFor(); step('ติดตั้งและเปิดปลั๊กอินเว็บ');
  const [web] = await Promise.all([ctx.waitForEvent('page'), row('โฮสต์เว็บ').getByRole('link', {name: 'เปิดเว็บ'}).click()]);
  await web.getByText('เว็บพร้อมแล้ว').waitFor(); await web.close(); step('ปุ่มเปิดเว็บไปถูกที่');

  await add('webdav'); await dlg.locator('[name=g_docs]').check(); await dlg.getByRole('button', {name: 'เปิดใช้'}).click();
  await row('WebDAV').getByText('พร้อมใช้ 1 แชร์').waitFor(); await row('WebDAV').getByText(':8081').waitFor(); step('เปิด WebDAV และเห็นที่อยู่');

  await add('backup'); await shot(p, '2-ตั้งค่าสำรอง');
  if (await dlg.locator('[name=s_at]').inputValue() !== '02:00') throw Error('เวลาเริ่มต้นต้องแปลงเป็นเวลาไทย');
  await dlg.locator('[name=g_docs]').check(); await dlg.locator('[name=s_kind]').selectOption('rest'); await dlg.locator('[name=s_url]').fill('http://127.0.0.1:9/');
  await dlg.locator('[name=s_password]').fill('my-vault-password'); await dlg.locator('[name=s_at]').fill('03:30'); await dlg.locator('[name=s_restore]').selectOption('docs');
  await dlg.getByRole('button', {name: 'เปิดใช้'}).click(); await row('สำรองนอกบ้าน').getByText('ทำงานอยู่').waitFor();
  await row('สำรองนอกบ้าน').getByRole('button', {name: 'ตั้งค่า'}).click(); if (await dlg.locator('[name=s_at]').inputValue() !== '03:30' || await dlg.locator('[name=s_password]').inputValue()) throw Error('ค่าที่บันทึกไม่ตรง หรือรหัสถูกส่งกลับมา');
  await dlg.getByRole('button', {name: 'บันทึก'}).click(); await dlg.waitFor({state: 'hidden'}); step('ตั้งค่าสำรอง เวลาไทยและรหัสถูกต้อง');
  const [bk] = await Promise.all([ctx.waitForEvent('page'), row('สำรองนอกบ้าน').getByRole('link', {name: 'เปิดหน้าสำรองข้อมูล'}).click()]);
  bk.on('pageerror', e => errors.push('backup: ' + e)); await bk.waitForLoadState();
  for (let i = 0; i < 20 && !await bk.getByText('ทุกวันเวลา 03.30').count(); i++) { await bk.waitForTimeout(1000); await bk.reload(); }
  await bk.getByText('ครั้งล่าสุดไม่สำเร็จ').waitFor({timeout: 90000}); await shot(bk, '3-หน้าสำรอง', {fullPage: true}); step('หน้าสำรองบอกว่าปลายทางติดต่อไม่ได้');
  await row('สำรองนอกบ้าน').getByRole('button', {name: 'ตั้งค่า'}).click(); await dlg.locator('[name=s_url]').fill(vault); await dlg.getByRole('button', {name: 'บันทึก'}).click(); await dlg.waitFor({state: 'hidden'});
  for (let i = 0; i < 20 && !await bk.getByText(vault).count(); i++) { await bk.waitForTimeout(1000); await bk.reload(); }
  await bk.getByRole('button', {name: 'สำรองเดี๋ยวนี้'}).click(); await bk.getByText('สำรองสำเร็จล่าสุด').waitFor({timeout: 90000}); await shot(bk, '3-หน้าสำรอง', {fullPage: true}); await bk.close(); step('แก้ที่อยู่แล้วกดสำรองได้ทันที');

  await add('sync'); await dlg.locator('[name=g_docs]').check(); await dlg.getByRole('button', {name: 'เปิดใช้'}).click(); await row('ซิงก์ไฟล์').getByText('ทำงานอยู่').waitFor();
  const [st] = await Promise.all([ctx.waitForEvent('page'), row('ซิงก์ไฟล์').getByRole('link', {name: 'เปิดหน้า Syncthing'}).click()]);
  for (let i = 0; i < 40 && !await st.locator('text=/This Device|อุปกรณ์นี้/').first().isVisible().catch(() => 0); i++) { await st.waitForTimeout(1500); if (i % 5 === 4) await st.reload().catch(() => 0); }
  await st.waitForTimeout(3000); await shot(st, '4-syncthing'); if (!await st.locator('.identicon').first().isVisible()) throw Error('หน้า Syncthing ไม่ขึ้น');
  if (await st.getByText('Set User and Password').count() && await st.getByText('Set User and Password').first().isVisible()) throw Error('ยังเตือนให้ตั้งรหัสอีกชุด');
  await st.getByRole('button', {name: /Add Folder/}).click(); await st.locator('#folderLabel').fill('งาน'); await st.waitForTimeout(500);
  const fp = await st.locator('#folderPath').inputValue(); if (!fp.startsWith('/shares/docs')) throw Error('โฟลเดอร์ใหม่ไม่ได้อยู่ในแชร์: ' + fp);
  await st.close(); step('หน้า Syncthing ใช้ได้โดยไม่ต้องตั้งรหัสอีกชุด');

  await p.waitForTimeout(1500); await box.screenshot({path: path.join(shots, '5-รายการปลั๊กอิน.png')});
  await p.setViewportSize({width: 390, height: 844}); await box.screenshot({path: path.join(shots, '6-มือถือ.png')});
  if (await p.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw Error('หน้าล้นจอมือถือ');
  await row('โฮสต์เว็บ').getByRole('button', {name: 'บันทึก'}).click(); await dlg.getByText('บันทึกของ โฮสต์เว็บ').waitFor(); await dlg.getByRole('button', {name: 'ปิด'}).click();
  await row('โฮสต์เว็บ').getByRole('button', {name: 'ปิด'}).click(); await dlg.getByRole('button', {name: 'ปิด', exact: true}).click(); await row('โฮสต์เว็บ').getByText('ปิดอยู่').waitFor();
  await row('โฮสต์เว็บ').getByRole('button', {name: 'ตั้งค่า'}).click(); if (await dlg.locator('[name=s_site]').inputValue() !== 'เว็บ') throw Error('ปิดแล้วค่าหาย'); await dlg.getByRole('button', {name: 'ยกเลิก'}).click();
  await row('โฮสต์เว็บ').getByRole('button', {name: 'ลบ'}).click(); await dlg.getByRole('button', {name: 'ลบ', exact: true}).click(); await row('โฮสต์เว็บ').waitFor({state: 'detached'}); step('ปิด ตั้งค่าเดิมยังอยู่ และลบได้');
  if (errors.length) throw Error(errors.join('\n')); await b.close();
  } catch (e) { await shot(p, 'ล้มเหลว').catch(() => 0); console.error(errors.join('\n'), e); process.exit(1); }
})();
