// Exercises actual all/reset click callbacks and the shared JSON-error path.
const {readFileSync}=require('node:fs');
const {join}=require('node:path');
const vm=require('node:vm');
const assert=require('node:assert/strict');
const path=join(__dirname,'../assets/js');
function slice(src,a,b){
 const i=src.indexOf(a),j=src.indexOf(b,i+a.length);
 assert.ok(i>=0&&j>i);return src.slice(i,j);
}
const core=readFileSync(join(path,'01-core.js'),'utf8');
const usage=readFileSync(join(path,'08-usage.js'),'utf8');
const api=slice(core,'function api(','function toast(');
const result=slice(usage,'var cnDesktopSyncPending =','function loadUsage(');
const clicks=slice(usage,'var btnResetCurated =','var btnSyncNow =');
async function check(action,status,data){
 const handlers={};const notices=[];let calls=0,renders=0;
 const world={TOKEN:'fixture',selectedCNModels:['before'],batchActions:{appendChild(){}},renderUsage(){renders++},
  toast(m,k){notices.push([m,k])},
  el(tag,attrs){return {addEventListener(_,f){handlers[attrs.text.includes('精选')?'reset':'all']=f}}},
  fetch:async(p,o)=>{
   assert.equal(p,'/api/custom-models/cn-selection');
   assert.deepEqual(JSON.parse(o.body),{action});
   calls++;
   return {ok:status<300,status,json:async()=>data};
  }};
 vm.runInNewContext(api+'\n'+result+'\n'+clicks,world);
 handlers[action]();
 await new Promise(resolve=>setImmediate(resolve));
 assert.equal(calls,1);assert.equal(notices.length,1);
 const changed=status===200||data.saved;
 assert.equal(JSON.stringify(world.selectedCNModels),JSON.stringify(changed?(data.selected||[]):['before']));
 assert.equal(world.cnDesktopSyncPending,!!(status!==200&&data.saved));
 assert.equal(renders,changed?1:0);
 assert.equal(notices[0][1],status===200?'ok':'bad');
 if(data.saved&&status!==200)assert.equal(notices[0][0],data.error);
}
(async()=>{
 for(const action of ['all','reset']){
  await check(action,200,{ok:true,saved:true,selected:['m']});
  await check(action,500,{ok:false,saved:true,selected:['m'],error:'勾选已保存，但未同步到国际端'});
  await check(action,503,{error:'国内模型清单暂不可用，未改变原勾选'});
 }
 console.log('PASS CN model UI all/reset: 6 cases, 1 POST each');
})().catch(e=>{console.error(e);process.exitCode=1});
