// Run with node. Exercise the actual modal click handler and API error decoder;
// a minimal DOM and in-memory fetch substitute keep the test completely offline.
const {readFileSync}=require('node:fs');
const {join}=require('node:path');
const vm=require('node:vm');
const assert=require('node:assert/strict');
const assets=join(__dirname,'../assets/js');
const delay=()=>new Promise(resolve=>setImmediate(resolve));
function fragment(file,start,end){
 const src=readFileSync(join(assets,file),'utf8');
 const a=src.indexOf(start),b=src.indexOf(end,a+start.length);
 assert.ok(a>=0&&b>a);return src.slice(a,b);
}
const api=fragment('01-core.js','function api(','function toast(');
const modal=fragment('08-usage.js','function showAccountsManagerModal(','// showCredentialExportModal');
async function check(status,data){
 let list=0, usage=0, models=0, calls=0, button;
 const notices=[];
 function el(tag,attrs={}){
  if(tag==='button' && attrs.text==='删除')button=attrs;
  return {appendChild(){},classList:{add(){},remove(){}}};
 }
 const world={
  document:{getElementById:()=>null,body:el('body')},el,clear(){},TOKEN:'fixture',
  confirm:()=>true,toast:(m,k)=>notices.push([m,k]),
  loadUsage:()=>{usage++},loadAccountModels:()=>{models++},
  fetch:async(path,options)=>{
   if(path==='/api/accounts/list?side=cn')return {ok:true,json:async()=>({accounts:++list===1?[{id:'row',nickname:'test',active:true}]:[]})};
   assert.equal(path,'/api/accounts/delete');assert.deepEqual(JSON.parse(options.body),{side:'cn',id:'row'});calls++;
   return {ok:status<300,status,json:async()=>data};
  }
 };
 vm.runInNewContext(api+'\n'+modal+'\nshowAccountsManagerModal("cn")',world);
 await delay();assert.ok(button);button.onclick();await delay();await delay();
 assert.equal(calls,1);assert.equal(notices.length,1);
 if(status===200){assert.equal(notices[0][1],'ok');assert.equal(list,2)}
 else if(data.deleted){assert.deepEqual(notices[0],[data.error,'bad']);assert.equal(list,2)}
 else {assert.match(notices[0][0],/删除失败/);assert.equal(list,1)}
 assert.equal(usage,status===200||data.deleted?1:0);
 assert.equal(models,status===200||data.deleted?1:0);
}
(async()=>{
 await check(200,{ok:true,deleted:true});await check(404,{error:'找不到账号'});
 await check(500,{ok:false,deleted:true,error:'账号已删除，但桌面模型同步失败'});
 console.log('PASS modal deletion: success, not found, partial cleanup; one POST each');
})().catch(e=>{console.error(e);process.exitCode=1});
