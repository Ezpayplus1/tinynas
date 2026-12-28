// Called by the lang suites: opens every page and dialog in English and Thai, and switches the language like a person would
const {chromium}=require('playwright'),path=require('path'),a=JSON.parse(require('fs').readFileSync(0,'utf8'));
const ok=(c,t)=>{if(!c)throw Error(t);console.log('ok '+t)},thai=/[\u0e00-\u0e7f]/;
// Words that are the same in both languages, and data from the test itself
const same=/^(TinyNAS.*|English|Terminal.*|Docker.*|WebDAV|Samba|Syncthing|Wi-Fi|VPN|UPS|IP.*|SSD|HDD|RAID.*|docs|ann|web|page|Tailscale.*|SHA-?\d+.*|compose\.yaml|(Ctrl|Esc|Tab|Alt|Enter).*|[A-Z]{2,5}|big\.txt)$/;
let b,p,name='page';
(async()=>{b=await chromium.launch();const errors=[],seen={en:new Set,th:new Set};
const open=async(locale)=>{const c=await b.newContext({viewport:{width:390,height:844},locale,timezoneId:'Asia/Bangkok'}),q=await c.newPage();q.setDefaultTimeout(20000);q.on('pageerror',e=>errors.push(e.message));q.on('dialog',d=>{const t=d.message();d.dismiss();errors.push('alert: '+t)});return q};
// Every text a person can see or a screen reader can read
const texts=q=>q.evaluate(()=>{const out=[],w=document.createTreeWalker(document.body,NodeFilter.SHOW_TEXT);let n;while(n=w.nextNode()){const e=n.parentElement;if(['SCRIPT','STYLE','CODE','PRE','TEXTAREA'].includes(e.tagName)||e.closest('.lang,.xterm,code,pre'))continue;if(e.tagName!=='OPTION'&&!e.checkVisibility())continue;if(n.data.trim())out.push(n.data.trim())}
 for(const e of document.querySelectorAll('[placeholder],[title],[aria-label],[alt]'))if(e.checkVisibility()&&!e.closest('.lang,.xterm'))for(const k of['placeholder','title','aria-label','alt'])if(e.getAttribute(k))out.push(e.getAttribute(k));out.push(document.title);return[...new Set(out)]});
const look=async(q,lang,where)=>{const t=await texts(q);for(const x of t)seen[lang].add(x);
 if(await q.evaluate(()=>document.documentElement.lang)!==lang)throw Error(where+': the page says it is in '+await q.evaluate(()=>document.documentElement.lang));
 const bad=lang==='en'?t.filter(x=>thai.test(x)):t.filter(x=>!thai.test(x)&&/[a-z]{3,}/i.test(x)&&!same.test(x)&&!a.data.some(d=>x.includes(d))&&!/[\\/@:]|\d+\.\d+/.test(x)&&!/^[a-z0-9_.…-]+$/.test(x));
 if(bad.length)throw Error(`${where} in ${lang} has text in the wrong language: ${JSON.stringify(bad)}`);
 const odd=t.filter(x=>/undefined|\[object|\{\d\}|\{\{|NaN|\(s\)/.test(x)||/ (,|\.(?!\w))/.test(x));if(odd.length)throw Error(`${where} in ${lang}: ${JSON.stringify(odd)}`);
 if(await q.evaluate(()=>document.documentElement.scrollWidth>innerWidth||[...document.querySelectorAll('dialog[open]')].some(d=>d.scrollWidth>d.clientWidth+1)))throw Error(`${where} in ${lang} is wider than the screen`)};
const shot=async(q,lang,n)=>q.screenshot({path:path.join(a.shots,`${lang}-${n}.png`),fullPage:!await q.locator('dialog[open]').count()});
const close=async q=>{for(let i=0;i<4&&await q.locator('dialog[open]').count();i++){await q.keyboard.press('Escape');await q.waitForTimeout(80)}await q.waitForSelector('dialog[open]',{state:'detached',timeout:3000}).catch(()=>{})};
// Presses every button in turn. A dialog that opens is read, unfolded, sent empty and closed again
const walk=async(q,lang,where,skip,deep)=>{let n=await q.locator('button:visible:enabled').count(),opened=0;
 for(let i=0;i<n;i++){const l=q.locator('button:visible:enabled').nth(i),t=((await l.textContent().catch(()=>''))||await l.getAttribute('aria-label').catch(()=>'')||'').trim();if(!t||skip.test(t))continue;
  await l.click({timeout:5000}).catch(e=>{throw Error(`${where}: ${t}: ${e.message}`)});await q.waitForTimeout(250);await look(q,lang,where+' › '+t);
  if(await q.locator('dialog[open]').count()){opened++;await q.waitForTimeout(150);for(const d of await q.locator('dialog[open] details:not([open])').all())await d.evaluate(e=>e.open=true);
   for(const s of await q.locator('dialog[open] select').all()){if(!await s.isVisible()||await s.evaluate(e=>!!e.closest('.lang')))continue;const v=await s.inputValue(),os=await s.evaluate(e=>[...e.options].filter(o=>!o.disabled).map(o=>[o.value,o.textContent]));for(const[o,x]of os){await s.selectOption(o,{timeout:5000}).catch(e=>{throw Error(`${where} › ${t} › ${x}: ${e.message}`)});await look(q,lang,`${where} › ${t} › ${x}`)}await s.selectOption(v)}
   await look(q,lang,where+' › '+t);await shot(q,lang,`${where}-${String(i).padStart(2,'0')}`);
   if(deep)for(const u of (await q.locator('dialog[open] button:visible:enabled').allTextContents()).map(x=>x.trim()).filter(x=>x&&x!==t&&!skip.test(x))){await close(q);await l.click();await q.waitForTimeout(150);
    const m=q.locator('dialog[open] button:visible:enabled').filter({hasText:u}).first();if(!await m.count())continue;await m.click();await q.waitForTimeout(400);await look(q,lang,`${where} › ${t} › ${u}`);await shot(q,lang,`${where}-${String(i).padStart(2,'0')}-${u.replace(/[^a-z\u0e00-\u0e7f]/gi,'')}`)}}
  await close(q);const m=await q.locator('button:visible:enabled').count();if(m<n)n=m}
 return opened};
const signIn=async(q)=>{await q.goto(a.url+'/admin');await q.locator('input[type=password]').first().waitFor();return async()=>{await q.locator('input[type=password]').first().fill(a.pw);await q.keyboard.press('Enter');await q.locator('section .lang').waitFor()}};
const files=async(q)=>{await q.goto(a.url+'/');await q.locator('[name=user]').waitFor();return async()=>{await q.fill('[name=user]',a.user);await q.fill('[name=pw]',a.upw);await q.keyboard.press('Enter');await q.locator('.top').waitFor()}};
// Buttons that leave the page, change the machine, or have their own suite
const leave={en:/^(Sign out|Terminal|Download|Make one now|Check now|Check all data|Check disks|Send)$/,th:null};leave.th=new RegExp('^('+a.skip.join('|')+')$');
const tour=async(lang,locale)=>{
 p=await open(locale);name=lang+'-admin';let go=await signIn(p);await look(p,lang,'sign-in');await p.locator('input[type=password]').first().fill('wrong-pass');await p.keyboard.press('Enter');await p.getByRole('alert').getByText(/./).first().waitFor();await look(p,lang,'wrong password');await go();await p.waitForTimeout(600);await look(p,lang,'admin');await shot(p,lang,'admin');
 const n=await walk(p,lang,'admin',leave[lang]);ok(n>=a.dialogs,`admin page in ${lang}: ${n} dialogs`);
 await p.goto(a.url+'/admin/terminal');await p.waitForSelector('#open:enabled');await look(p,lang,'terminal');
 for(const u of a.plugins){await p.goto(u);await p.locator('button:visible').first().waitFor();await p.waitForTimeout(500);await look(p,lang,'plugin '+u);await shot(p,lang,'plugin-'+new URL(u).port);await walk(p,lang,'plugin-'+new URL(u).port,/^$/)}
 const f=p=await open(locale);name=lang+'-files';go=await files(f);await look(f,lang,'files sign-in');await go();await f.waitForTimeout(500);if(!await f.locator('.tools').count())await f.locator('main li').first().click();await f.locator('.tools').waitFor();await look(f,lang,'files');await shot(f,lang,'files');
 await walk(f,lang,'files',lang==='en'?/^(pics|big\.txt|Upload|Back|Sign out|Close|Download|Turn off|Turn on|Cancel$)/:/^(pics|big\.txt|อัปโหลด|ย้อนกลับ|ออกจากระบบ|ปิด$|ดาวน์โหลด|ปิดแจ้ง|เปิดแจ้ง|ยกเลิก$)/,true);ok(true,`file page in ${lang}`);
 const g=p=await open(locale);await g.goto(a.link);await look(g,lang,'share link');await shot(g,lang,'link');const r=await g.goto(a.url+'/_s/'+'a'.repeat(26));await look(g,lang,'expired link');ok(r.status()===404,`share link page in ${lang}`);
 return f};
let f;
if(a.lang==='en'){f=await tour('en','th-TH');ok(true,'English is the default, even in a Thai browser')}
else{
 // the person at the file page changes only their own language
 f=p=await open('en-GB');name='switch';let go=await files(f);await f.locator('.lang select').selectOption('th');await f.getByRole('button',{name:'เข้าสู่ระบบ'}).waitFor();await go();await look(f,'th','files');ok(await f.locator('h1').count()>0,'Thai on the file page, chosen before signing in');
 const x=p=await open('en-GB');await files(x);await look(x,'en','another visitor');ok(true,'another visitor still sees English');
 // the admin changes it for the NAS
 go=await signIn(p);await go();await p.locator('section .lang select').selectOption('th');await p.getByRole('heading',{name:'ผู้ใช้'}).first().waitFor();await p.waitForTimeout(500);await look(p,'th','admin');ok(true,'the admin changes the language');
 const y=p=await open('en-GB');await files(y);await look(y,'th','new visitor');ok(true,'a new visitor now gets Thai');
 await tour('th','en-GB');
 // back to English for one person only
 p=f;await f.locator('.top button').last().click();await f.locator('dialog .lang select').selectOption('en');await f.getByRole('heading',{level:1}).first().waitFor();await f.waitForTimeout(400);await look(f,'en','files');ok(true,'one person goes back to English on their own')}
if(errors.length)throw Error(errors.join('\n'));require('fs').writeFileSync(path.join(a.shots,`texts-${a.lang}.txt`),[...seen[a.lang]].sort().join('\n'));await b.close()})().catch(async e=>{console.error(e.message);if(p)await p.screenshot({path:path.join(a.shots,name+'-failed.png')}).catch(()=>0);process.exit(1)});
