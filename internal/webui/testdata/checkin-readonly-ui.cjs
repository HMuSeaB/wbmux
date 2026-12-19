const {readFileSync}=require('node:fs');
const {join}=require('node:path');
const vm=require('node:vm');
const assert=require('node:assert/strict');
const j=join(__dirname,'../assets/js');
const src=readFileSync(join(j,'05-tools.js'),'utf8');
const init=readFileSync(join(j,'09-app.js'),'utf8');
assert.ok(init.includes('loadCheckin(true)'));
assert.doesNotMatch(src+init,/\/api\/checkin\/(?:accounts\/)?auto/);
function part(a,b){
 const i=src.indexOf('function '+a+'('),z=src.indexOf('function '+b+'(',i+3);
 assert.ok(i>=0&&z>i);return src.slice(i,z);
}
const observed=[];
const world={checkinAsked:false,multiCheckinBusyFlag:false,multiCheckinData:null,
 document:{getElementById:()=>({appendChild(){},childNodes:[]})},el(){return{}},clear(){},
 setMultiCheckinBusy(flag){this.multiCheckinBusyFlag=flag},renderMultiCheckin(){},
 api:async (path,opts)=>{observed.push([path.split('?')[0],opts?.method||'GET']);return {accounts:[]}},
 loadCheckinStatus(){return world.api('/api/checkin')}
};
vm.runInNewContext(part('loadCheckin','renderClientUpdateState')+'\n'+part('loadMultiCheckin','refreshMultiCheckin')+'\nloadCheckin(true)',world);
setImmediate(()=>{
 assert.deepEqual(observed,[['/api/checkin/accounts','GET'],['/api/checkin','GET']]);
 console.log('PASS check-in startup: two reads, no writes');
});
