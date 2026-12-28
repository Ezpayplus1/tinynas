// The app's service worker: shows notifications, and says what to do when the NAS can't be reached. It stores no files on the device
const OFFLINE=`<!doctype html><html lang="{{lang}}"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>TinyNAS</title>
<style>:root{color-scheme:light dark}body{font:16px/1.6 system-ui,"Noto Sans Thai",Thonburi,sans-serif;max-width:380px;margin:18vh auto 0;padding:0 20px;background:#f4f5f3;color:#1d2420}@media(prefers-color-scheme:dark){body{background:#141816;color:#e6ebe7}}h1{font-size:20px}button{font:inherit;font-weight:600;width:100%;min-height:48px;border:0;border-radius:9px;background:#1c6b4a;color:#fff}</style>
<h1>{{t:Can't reach the NAS}}</h1><p>{{t:Open the Tailscale app, turn on the connection, then try again}}</p><p>{{t:If you are already connected, check that the NAS is on and has internet}}</p><button onclick="location.reload()">{{t:Try again}}</button>
<script>setInterval(()=>fetch('/api/state',{cache:'no-store'}).then(r=>{if(r.ok)location.reload()}).catch(()=>{}),5000)</script></html>`;
addEventListener('install',()=>skipWaiting());
addEventListener('activate',e=>e.waitUntil(clients.claim()));
addEventListener('fetch',e=>{const p=new URL(e.request.url).pathname;if(e.request.mode!=='navigate'||p!=='/'&&p!=='/admin')return;
 e.respondWith(Promise.race([fetch(e.request),new Promise((_,no)=>setTimeout(()=>no(Error('timeout')),12000))]).catch(()=>new Response(OFFLINE,{headers:{'Content-Type':'text/html; charset=utf-8'}})))});
addEventListener('push',e=>{let a={};try{a=e.data.json()}catch{}
 e.waitUntil(Promise.all([registration.showNotification(a.title||'TinyNAS',{body:a.text||'',icon:'/icon-192.png',badge:'/badge-96.png',lang:'{{lang}}',requireInteraction:!!a.urgent,timestamp:(a.at||0)*1000||Date.now()}),
  clients.matchAll({type:'window'}).then(l=>l.forEach(c=>c.postMessage('alert'))),navigator.setAppBadge?.().catch(()=>{})]))});
addEventListener('notificationclick',e=>{e.notification.close();e.waitUntil((async()=>{for(const c of await clients.matchAll({type:'window'}))if(new URL(c.url).pathname==='/'){await c.focus();c.postMessage('open-alerts');return}await clients.openWindow('/#alerts')})())});
addEventListener('pushsubscriptionchange',e=>{const k=e.oldSubscription?.options.applicationServerKey;if(k)e.waitUntil(registration.pushManager.subscribe({userVisibleOnly:true,applicationServerKey:k}).then(s=>fetch('/api/app/subscribe',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({sub:s,label:'renewed automatically'})})))});
