// ---- the look. It is kept in this browser or installed app, so everyone has their own ----
// Go puts this file into the admin page and the file page. A Go test checks that every color is readable on light and dark
const ACCENTS={'':['#1c6b4a','#58b48a'],blue:['#1f5fa8','#7ab4f0'],teal:['#0f6a72','#57bcc4'],purple:['#6a46a8','#b99af0'],pink:['#a83268','#f08fb8'],orange:['#9a4a08','#f0a060'],gray:['#4a5560','#aab6c2']};
const LOOK={color:'',mode:'',wide:false,order:[],hidden:[],themes:[]},pageStyle=$('style'),pageCSS=pageStyle.textContent,darkDevice=matchMedia('(prefers-color-scheme:dark)');
function readLook(){try{Object.assign(LOOK,JSON.parse(localStorage.look||'{}'))}catch{}}
readLook();
function keepLook(){try{localStorage.look=JSON.stringify(LOOK)}catch{alert(T('This browser has no room to keep the look. Delete a theme and try again'))}}
function applyLook(){
 const fix=s=>LOOK.mode?s.replace(/\(\s*prefers-color-scheme\s*:\s*(light|dark)\s*\)/gi,(_,m)=>m.toLowerCase()===LOOK.mode?'(min-width:0)':'(max-width:0)').replace('color-scheme:light dark','color-scheme:'+LOOK.mode):s,[light,dark]=ACCENTS[LOOK.color]||ACCENTS[''];
 pageStyle.textContent=fix(pageCSS);document.querySelectorAll('style.mine').forEach(e=>e.remove());
 for(const css of[`:root{--go:${light}}@media(prefers-color-scheme:dark){:root{--go:${dark}}}`,...LOOK.themes.filter(t=>t.on).map(t=>t.css)])document.head.append(h('style',{class:'mine'},fix(css))); // one element each, so a mistake in one theme doesn't reach the next
 const bg=getComputedStyle(document.documentElement).getPropertyValue('--bg').trim();document.querySelectorAll('meta[name=theme-color]').forEach(m=>m.content=bg)}
// /?plain is the way out when a theme hides the page. Installed apps have it as a shortcut
if(new URLSearchParams(location.search).has('plain')){LOOK.themes.forEach(t=>t.on=false);keepLook();history.replaceState(null,'',location.pathname+location.hash)}
applyLook();darkDevice.addEventListener('change',applyLook);
// Another tab saved: take it over, or the next change here would undo it
addEventListener('storage',e=>{if(e.key!=='look')return;readLook();applyLook();if(dlg.open&&dlg.querySelector('.dots'))lookForm()});

// The question is the browser's own, so a theme can't hide it. Until the answer, what was saved stays as it was: a new theme off, an edited one with its old CSS
function tryTheme(t,css=t.css,name=t.name){
 keepLook();const old={...t};Object.assign(t,{css,name,on:true});applyLook();dlg.close();
 setTimeout(()=>{if(!confirm(T`Keep “${t.name}” on? Choose Cancel if the page is hard to read or something is missing`))Object.assign(t,old);keepLook();applyLook();lookForm();if(t.css!==css)editTheme(t,css)},400)}
const themeName=css=>(css.match(/@name\s+([^\n*]+)/)||[])[1]?.trim().slice(0,40);
function checkTheme(css){if(css.length>200000)throw Error(T('A theme can be at most 200 KB'));if(!css.includes('{'))throw Error(T('This isn\'t a CSS file'));return css}
const newTheme=()=>`/* @name ${T('My theme')} */
:root { --bg: #fdf6e3; --card: #fffbf0; --ink: #3b3a36; --dim: #6b6759; --line: #e4dcc4; --go: #8a5a00 }
@media (prefers-color-scheme: dark) {
  :root { --bg: #17191f; --card: #20232b; --ink: #e8e6df; --dim: #a5a29a; --line: #353945; --go: #e0b050 }
}
section, dialog, button, ul.grid li { border-radius: 2px }
`;
function editTheme(t,text=t?t.css:newTheme()){
 const css=h('textarea',{rows:14,spellcheck:false,'aria-label':T('Theme (CSS)'),value:text}),err=h('div',{role:'alert'});
 dlg.replaceChildren(h('h2',{},t?t.name:T('New theme')),css,err,h('div',{class:'end'},h('button',{type:'button',onclick:lookForm},T('Cancel')),h('button',{type:'button',class:'go',onclick:()=>{try{const v=checkTheme(css.value),name=themeName(v)||(t?t.name:T('My theme'));if(!LOOK.themes.includes(t))LOOK.themes.push(t={name,css:v,on:false});tryTheme(t,v,name)}catch(x){err.className='warn';err.textContent=x.message}}},T('Save and try'))))}
function lookForm(){
 const names={'':T('Green'),blue:T('Blue'),teal:T('Teal'),purple:T('Purple'),pink:T('Pink'),orange:T('Orange'),gray:T('Gray')},set=(k,v)=>{LOOK[k]=v;keepLook();applyLook()},err=h('div',{role:'alert'}),shade=(LOOK.mode||(darkDevice.matches?'dark':'light'))==='dark'?1:0;
 const row=t=>h('div',{class:'row theme'},h('label',{class:'pick'},h('input',{type:'checkbox',checked:t.on,onchange:e=>{if(e.target.checked)tryTheme(t);else{t.on=false;keepLook();applyLook()}}}),t.name),h('button',{type:'button','aria-label':T`Edit ${t.name}`,onclick:()=>editTheme(t)},T('Edit')),h('button',{type:'button',class:'bad','aria-label':T`Delete ${t.name}`,onclick:()=>{if(!confirm(T`Delete the theme “${t.name}”?`))return;set('themes',LOOK.themes.filter(x=>x!==t));lookForm()}},T('Delete')));
 const open=async e=>{const f=e.target.files[0];if(!f)return;try{const css=checkTheme(await f.text()),name=themeName(css)||f.name.replace(/\.css$/i,'').slice(0,40);let t=LOOK.themes.find(t=>t.name===name);if(!t)LOOK.themes.push(t={name,css,on:false});tryTheme(t,css)}catch(x){err.className='warn';err.textContent=x.message}};
 dlg.replaceChildren(h('div',{},h('h2',{},T('Look')),h('p',{class:'dim'},T('Only for you, on this device. Nobody else sees it')),
  h('fieldset',{class:'dots'},h('legend',{},T('Color')),Object.entries(names).map(([k,t])=>h('label',{class:'pick'},h('input',{type:'radio',name:'color',checked:k===LOOK.color,onchange:()=>set('color',k)}),h('i',{style:'background:'+ACCENTS[k][shade]}),t))),
  h('label',{},T('Background'),h('select',{name:'mode',onchange:e=>set('mode',e.target.value)},[['',T('Same as this device')],['light',T('Always light')],['dark',T('Always dark')]].map(([v,t])=>h('option',{value:v,selected:v===LOOK.mode},t)))),
  typeof lookExtra==='function'&&lookExtra(),
  h('h3',{},T('Themes')),LOOK.themes.length?LOOK.themes.map(row):h('p',{class:'dim'},T('None yet. A theme is a CSS file that changes how the pages look')),
  h('label',{},T('Add a theme (.css file)'),h('input',{type:'file',accept:'.css,text/css',onchange:open})),err,h('p',{class:'dim'},T('A theme can hide or cover anything on the page, so only use ones you trust')),
  h('div',{class:'end'},h('button',{type:'button',onclick:()=>editTheme()},T('Write a theme')),h('button',{type:'button',class:'go',onclick:()=>dlg.close()},T('Close')))));if(!dlg.open)dlg.showModal()}
