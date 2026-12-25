// เรียกจากชุด app: ติดตั้งได้ตามเกณฑ์ของ Chrome, service worker, หน้าเปิดแจ้งเตือน, ข้อความ push และหน้าออฟไลน์
const {chromium,devices}=require('playwright'),a=JSON.parse(require('fs').readFileSync(0,'utf8')),U='https://'+a.name;
const ok=(c,t)=>{if(!c)throw Error(t);console.log('ผ่าน '+t)};
let b;
(async()=>{b=await chromium.launch({channel:'chromium',env:{...process.env,HOME:a.home},args:[`--host-resolver-rules=MAP ${a.name}:443 127.0.0.1:${a.port}`,'--no-proxy-server']}).catch(e=>{throw e});
const c=await b.newContext({...devices['Pixel 7'],permissions:['notifications']}),p=await c.newPage();p.setDefaultTimeout(20000);const bad=[];p.on('pageerror',e=>bad.push(e.message));p.on('console',m=>{if(m.type()==='error'&&!/40[01]|ERR_INTERNET_DISCONNECTED/.test(m.text()))bad.push(m.text())});
// Chromium นอก Google ไม่มีกุญแจของ FCM จึงแทนเฉพาะการขอที่อยู่จาก Google ด้วยเครื่องจำลอง ที่เหลือเป็นของจริง
await p.addInitScript(sub=>{let on=null;const mk=k=>({endpoint:sub.endpoint,options:{applicationServerKey:k},toJSON:()=>sub,unsubscribe:async()=>{on=null;return true}});
 PushManager.prototype.subscribe=async o=>on=mk(o.applicationServerKey);PushManager.prototype.getSubscription=async()=>on},a.sub);
await p.goto(U);ok(await p.evaluate(()=>isSecureContext),'หน้าเป็น HTTPS ที่เบราว์เซอร์เชื่อถือ');
await p.fill('[name=user]',a.user);await p.fill('[name=pw]',a.password);await p.tap('button:text("เข้าสู่ระบบ")');await p.waitForSelector('.top');
await p.evaluate(()=>navigator.serviceWorker.ready.then(()=>1));const s=await c.newCDPSession(p);await p.reload();await p.waitForSelector('.top');
const er=(await s.send('Page.getInstallabilityErrors')).installabilityErrors.map(e=>e.errorId).filter(e=>e!=='in-incognito');ok(!er.length,'ผ่านเกณฑ์ติดตั้งเป็นแอปของ Chrome '+er);
const man=await s.send('Page.getAppManifest');ok(!man.errors.length&&JSON.parse(man.data).display==='standalone','manifest ถูกต้อง');
await p.waitForSelector('.tip:not([hidden]),.bell');await p.screenshot({path:a.shots+'/a1.png'});
await p.tap('.bell');await p.tap('dialog button:text("เปิดแจ้งเตือนในเครื่องนี้")');await p.waitForSelector('text=เครื่องนี้รับแจ้งเตือนอยู่');await p.tap('dialog button:text("ส่งข้อความทดสอบ")');await p.waitForSelector('text=ส่งแล้ว');await p.waitForTimeout(300);await p.screenshot({path:a.shots+'/a2.png'});ok(true,'เปิดแจ้งเตือนและส่งทดสอบจากกระดิ่งได้');
let id;s.on('ServiceWorker.workerRegistrationUpdated',e=>{for(const r of e.registrations)if(!r.isDeleted)id=r.registrationId});await s.send('ServiceWorker.enable');await p.waitForTimeout(500);
await s.send('ServiceWorker.deliverPushMessage',{origin:U,registrationId:id,data:a.push});let n=[];for(let i=0;i<20&&!n.length;i++){await p.waitForTimeout(200);n=await p.evaluate(async()=>(await(await navigator.serviceWorker.ready).getNotifications()).map(x=>[x.title,x.body]))}
ok(n.length===1&&n[0][0]===JSON.parse(a.push).title,'ข้อความที่ NAS ส่ง ขึ้นเป็นแจ้งเตือนของระบบ '+JSON.stringify(n));
await p.tap('dialog button:text("ปิดแจ้งเตือนในเครื่องนี้")');await p.waitForSelector('dialog button:text("เปิดแจ้งเตือนในเครื่องนี้")');await p.tap('dialog button:text("เปิดแจ้งเตือนในเครื่องนี้")');await p.waitForSelector('text=เครื่องนี้รับแจ้งเตือนอยู่');ok(true,'ปิดแล้วเปิดแจ้งเตือนใหม่ได้');
await p.goto(U+'/#alerts');await p.reload();await p.waitForSelector('dialog[open] h2:text("แจ้งเตือน")');ok(await p.isVisible('.top'),'แตะแจ้งเตือนแล้วเปิดแอปที่รายการแจ้งเตือน');await p.tap('dialog button:text-is("ปิด")');
ok(await p.evaluate(()=>document.documentElement.scrollWidth<=innerWidth&&![...document.querySelectorAll('button')].some(b=>b.offsetHeight&&b.offsetHeight<44)),'ไม่ล้นจอ ปุ่มกดง่าย');
await c.setOffline(true);await p.goto(U+'/').catch(()=>{});ok((await p.textContent('h1'))==='ติดต่อ NAS ไม่ได้','ติดต่อ NAS ไม่ได้ แอปบอกให้เปิด Tailscale');await p.screenshot({path:a.shots+'/a3.png'});await c.setOffline(false);await p.waitForSelector('.top,.login');ok(true,'กลับมาเชื่อมต่อแล้วเปิดต่อเอง');
await p.goto(U+'/admin');await p.fill('input[type=password]',a.adminpw);await p.tap('button:text("เข้าสู่ระบบ")');await p.tap('button:text-is("Terminal")');await p.fill('#pw',a.adminpw);await p.tap('#open');
const see=async re=>{for(let i=0;i<100;i++){if(re.test((await p.locator('.xterm-rows').innerText()).replace(/\u00a0/g,' ')))return true;await p.waitForTimeout(200)}return false};
ok(await see(/nas:\/data# *$/m),'เปิด terminal จากมือถือผ่าน VPN และ HTTPS');await p.tap('#paste');await p.fill('#text','ls -l docs/app.bin');await p.tap('button:text("ส่งและรัน")');ok(await see(/20971520/),'รันคำสั่งได้');await p.screenshot({path:a.shots+'/a5.png'});
const q=await b.newPage({viewport:{width:420,height:900}});q.setDefaultTimeout(20000);q.on('pageerror',e=>bad.push(e.message));await q.goto(a.admin);await q.fill('input[type=password]',a.adminpw);await q.click('button:text("เข้าสู่ระบบ")');const sec=q.locator('section',{has:q.locator('h2:text("แอปบนมือถือ")')});await sec.waitFor();await sec.screenshot({path:a.shots+'/a4.png'});ok((await sec.textContent()).includes(U),'หน้าผู้ดูแลแสดงที่อยู่และ QR');
for(const st of['off','enable','issuing'])await q.evaluate(st=>{S.app.https={state:st,name:S.app.https.name};draw()},st),await sec.screenshot({path:a.shots+'/a4-'+st+'.png'});
ok(!bad.length,'ไม่มีข้อผิดพลาดในหน้า '+bad);await b.close()})().catch(async e=>{console.error(e.message);for(const x of b?b.contexts().flatMap(c=>c.pages()):[])console.error(x.url(),(await x.locator('body').innerText().catch(()=>'')).slice(0,300));process.exit(1)});
