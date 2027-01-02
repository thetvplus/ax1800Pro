const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const {test} = require('node:test');
const source=readFileSync('files/www/luci-static/resources/view/axgate.js','utf8');
const setup=new Function('rpc','document','window','E','L',
	source.slice(0,source.indexOf('return view.extend('))+'\nreturn {wifiSignIn,wiredPanel,nodeSubscription,nodeDetails,priorityEditor,scheduleHint,hoursPreview,nextLAN,parseFeedPaste,onEnter,networkText,activeRoute,proxyStatus,subscriptions,feedIssue,feedSummary,normalizeWanMAC,autoHint,statusReads};');
function form(saved={},confirm=true) {
	const fields={}, actions={}, calls=[];
	const E=(tag,attrs,children)=>({
		tag,children,value:'',classList:{add(){}},
		setAttribute(name,v){if(name==='aria-label') fields[v]=this;},
		addEventListener(name,f){this['on'+name]=f;}
	});
	const api=setup({declare:()=>null},{createTextNode:String},{confirm:()=>confirm},(tag,attrs,children)=>{
		const f=E(tag,attrs,children);
		if(attrs['aria-label']) fields[attrs['aria-label']]=f;
		return f;
	});
	const run=(label,work)=>actions[label]={textContent:label,work};
	const view=api.nodeSubscription(run,async(op,args)=>{
		calls.push({op,args});
		return {nodes:['a','b'],skipped:0,enabled:false};
	});
	view.update({days:0,...saved},true);
	return {calls,view,api,actions,url:fields['Clash 订阅地址'],now:actions['立即刷新']};
}
test('Wi-Fi sign-in is explicit and bound to a managed uplink',async()=>{
	const calls=[];
	const make=ok=>form({},ok).api.wifiSignIn((label,work)=>({work}),async(...args)=>calls.push(args));
	const p=make(true),cancel=make(false);
	p.update({token:'a'},false);
	assert.ok(p.login.hidden);
	await p.login.work();
	cancel.update({token:'b'},true);
	await cancel.login.work();
	assert.deepEqual(calls,[]);
	p.update({token:'c'},true);
	await p.login.work();
	assert.ok(p.update({seconds:30},true));
	assert.ok(p.login.hidden&&!p.end.hidden);
	await p.end.work();
	assert.deepEqual(calls,[['wifi-login',{plan:'c'}],['wifi-end']]);
	p.update(null,true);
	assert.ok(p.login.hidden&&p.end.hidden);
});
test('wired guard confirms enrollment and binds login to the current link',async()=>{
	const actions={},calls=[];
	const make=confirm=>form({},confirm).api.wiredPanel((label,work)=>actions[label]={work},async(...args)=>calls.push(args));
	const external={mode:'isolated',token:'first'};
	make(false).update(external,true);
	await actions['记为家庭网络'].work();
	await actions['临时认证 10 分钟'].work();
	assert.deepEqual(calls,[]);
	const panel=make(true);
	panel.update({mode:'waiting'},false);
	assert.ok(Object.values(actions).every(a=>a.hidden));
	panel.update(external,true);
	assert.equal(actions['记为家庭网络'].hidden,false);
	await actions['记为家庭网络'].work();
	panel.update({mode:'home',saved:true},true);
	assert.ok(actions['临时认证 10 分钟'].hidden);
	assert.equal(actions['忘记家庭网络'].hidden,false);
	panel.update({...external,token:'second',saved:true},true);
	assert.ok(actions['记为家庭网络'].hidden);
	await actions['临时认证 10 分钟'].work();
	panel.update({mode:'login',saved:true,seconds:600},true);
	assert.equal(actions['结束认证'].hidden,false);
	await actions['结束认证'].work();
	assert.deepEqual(calls,[['wired-home',{plan:'first'}],['wired-login',{plan:'second'}],['wired-end']]);
});
test('automatic selection distinguishes coverage from the last round and the cap',()=>{
	const {autoHint}=form().api;
	assert.match(autoHint(69,5,{Covered:69,Slots:[2,3,4,5]}),/^累计已测 69\/69 · 上轮 4 个。每轮最多 5 个/);
	assert.match(autoHint(69,5,{Covered:69,Slots:[2,3,4,5],Delay:[0,810,0,525]}),/上轮 4 个，通过 2 个/);
	assert.match(autoHint(6,5,{Covered:5,Slots:[0,1,2,3,4],Delay:[0,0,0,0,0]}),/通过 0 个/);
	assert.match(autoHint(3,5,{}),/^每轮最多 3 个/);
	assert.match(autoHint(1,5),/不发起探测/);
});
test('late status reads cannot undo a save or a newer read',async()=>{
	const reads=form().api.statusReads();
	let state='old';
	const apply=async result=>{
		const current=reads.begin();
		const value=await result;
		if(current())state=value;
	};
	const stale=apply('before-save');
	reads.cancel();
	state='saved';
	await stale;
	assert.equal(state,'saved');
	let release;
	const slow=apply(new Promise(resolve=>{release=resolve;}));
	await apply('new');
	release('earlier');
	await slow;
	assert.equal(state,'new');
});
test('LAN shortcut checks active subnets including wider and narrower ranges',()=>{
	const {nextLAN}=form().api;
	const lan={interface:'lan',up:true};
	const wan=(address,mask)=>({interface:'wan',up:true,'ipv4-address':[{address,mask}]});
	assert.equal(nextLAN('33',[lan,wan('10.10.0.5',24)]),'192.168.33.1');
	for(const part of ['-1','256','1.2','3e1','','002','1\n2'])
		assert.throws(()=>nextLAN(part,[lan]));
	for(const link of [wan('192.168.32.1',23),wan('192.168.33.129',25),wan('192.168.0.8',16)])
		assert.throws(()=>nextLAN('33',[lan,link]),/重叠/);
	assert.throws(()=>nextLAN('33',[]));
});
test('one click saves a new URL before importing and clears the sensitive input',async()=>{
	const x=form();
	assert.equal(x.now.textContent,'保存并导入');
	x.url.value='https://example.com/list';
	assert.match(await x.now.work(),/2 个节点.*代理未启用/);
	assert.deepEqual(x.calls.map(c=>c.op),['nodes-save','nodes-now']);
	assert.equal(x.calls[0].args.url,'https://example.com/list');
	assert.equal(x.url.value,'');
});
test('refresh uses the saved URL and save-only never requests an import',async()=>{
	const x=form({enabled:true,host:'example.com'});
	assert.equal(x.now.textContent,'立即刷新');
	await x.now.work();
	assert.deepEqual(x.calls.map(c=>c.op),['nodes-now']);
	x.url.value='https://example.com/new';
	x.url.oninput();
	assert.equal(x.now.textContent,'保存并导入');
	await x.actions['仅保存设置'].work();
	assert.deepEqual(x.calls.map(c=>c.op),['nodes-now','nodes-save']);
});
test('invalid or cancelled subscriptions do not change nodes',async()=>{
	const x=form({enabled:true,host:'example.com'},false);
	x.url.value='http://example.com/list';
	await assert.rejects(x.now.work(),/HTTPS/);
	x.url.value='https://example.com/new';
	assert.equal(await x.now.work(),'已取消');
	assert.deepEqual(x.calls,[]);
});
test('schedule preview distinguishes disabled, unsynced and paused services',()=>{
	const hint=form().api.scheduleHint;
	const s={clock:{valid:true,ready:false,Proxy:{open:false,next:1800000000}},schedule:{Proxy:{Days:1}}};
	assert.match(hint('Proxy',s),/已停用/);
	s.enabled=true;
	assert.match(hint('Proxy',s),/校时/);
	s.clock.ready=true;
	assert.match(hint('Proxy',s),/下次开启/);
	s.clock.Proxy.open=true;
	assert.match(hint('Proxy',s),/下次关闭/);
});

test('hours explain overnight access, all day and manual control',()=>{
	const preview=form().api.hoursPreview;
	assert.match(preview('Drive','31','22:00','06:00'),/次日 06:00.*传输会中断/);
	assert.match(preview('Proxy','96','08:00','20:00'),/直接上网/);
	assert.match(preview('Hotspot','127','00:00','00:00'),/全天/);
	assert.match(preview('Hotspot','0','00:00','00:00'),/手动/);
});
test('batch paste is atomic, skips repeated addresses, and counts retained sources',()=>{
	const {parseFeedPaste:parse}=form().api;
	const a='https://example.com/a',b='https://example.com/b?x=42',c='https://example.com/c';
	assert.deepEqual(parse('  '+a+'\r\n'+b+'\t'+c+' '+b,[a],3),{urls:[b,c],duplicates:2});
	assert.deepEqual(parse('https://EXAMPLE.com:443/a HTTPS://example.com/ https://example.com?x https://example.com/?x',[a,'https://example.com'],3),
		{urls:['https://example.com?x'],duplicates:3});
	const distinct=['/A','/a/','/a%2Fb','/a/b','/a?token=Q','/a?token=q',':8443/a'].map(t=>'https://example.com'+t);
	assert.deepEqual(parse(distinct.join(' '),[a],8),{urls:distinct,duplicates:0});
	assert.throws(()=>parse(b+' '+c,[a],2),/最多/);
	for(const bad of ['http://example.com','https://name:password@example.com',a+'#secret',a+'\\bad','bad',a+'长'.repeat(1500)])
		assert.throws(()=>parse(b+'\n'+bad,[a],3),/HTTPS/);
});
test('Enter submits once, Shift+Enter and IME stay in the editor',()=>{
	const {onEnter}=form().api;
	let press,submits=0;
	const input={value:'abc',addEventListener:(name,fn)=>{press=fn;}};
	onEnter(input,()=>submits++);
	for(const args of [{shiftKey:true},{isComposing:true},{keyCode:229},{key:'x'},{repeat:true},{}])
		press({key:'Enter',preventDefault(){},...args});
	input.value=' ';
	press({key:'Enter',preventDefault(){}});
	assert.equal(submits,1);
});
test('only the live outlet and broadcast appear in the summaries',()=>{
	const {networkText,activeRoute}=form().api;
	const wan={interface:'wan',up:true,device:'wan',metric:5,'ipv4-address':[{address:'10.1.1.2',mask:24}],route:[{target:'0.0.0.0',mask:0}]};
	const wwan={interface:'wwan',available:false,errors:[{code:'NO_DEVICE'}]};
	const ports={wan:{link:{carrier:true,speed:100}}},list=[wan,wwan];
	const cfg={known:true,paired:true,wiredSSID:'local',sta:{ssid:'saved'}};
	const net={list,ports,aps:[{ssid:'local',frequency:5745,channel:149}],route:activeRoute(list,ports)};
	const view=networkText(net,cfg);
	assert.equal(view.upstream,'有线 WAN · 100 Mbps');
	assert.equal(view.broadcast,'local · 5 GHz · 信道 149');
	assert.equal(view.wifiState,'待机 · 有线优先');
	assert.equal(networkText(net,{...cfg,wiredSSID:'other'}).wifiState,'设备未就绪');
	wwan.errors=[{code:'OTHER'}];
	assert.equal(networkText(net,cfg).wifiState,'接口异常');
	ports.wan.link.carrier=false;
	assert.equal(activeRoute(list,ports).up,false);
	assert.equal(networkText({...net,aps:[],radioError:true},cfg).downstream,'状态未知');
});
test('node list includes all names regardless of TLS flags, and searches locally',()=>{
	const {api}=form(), v=api.nodeDetails();
	const [title,filter,list]=v.panel.children;
	const w={active:1,plan:{Order:[2,0],Ranks:[2,5]}};
	v.update(['north','<south>','east'],w);
	assert.equal(v.panel.hidden,false);
	assert.match(title.textContent,/3/);
	assert.match(list.textContent,/P5.*当前.*north/);
	assert.match(list.textContent,/P2.*east/);
	assert.match(list.textContent,/<south>/);
	filter.value='SouTH';filter.oninput();
	assert.doesNotMatch(list.textContent,/north|east/);
	assert.match(list.textContent,/<south>/);
	v.update([],{});assert.equal(v.panel.hidden,true);
});
test('manual reorder and clear change the draft only, with sparse ranks',()=>{
	const form=setup({declare:()=>null},{createTextNode:String},{},(tag,attrs,children)=>({
		tag,attrs,children,replaceChildren(...items){this.children=items;},addEventListener(name,f){this['on'+name]=f;}
	}));
	const editor=form.priorityEditor(()=>{});
	const w={active:4,plan:{Order:[0,1,2,3,4]}};
	const names=['A','B','C','D','E'];
	editor.reset(names,w);
	for(let i=4;i>0;i--) editor.move(i,i-1);
	editor.clear(4);
	assert.deepEqual(editor.get(),{Order:[4,0,1,2],Ranks:[]});
	editor.clear(1);
	assert.deepEqual(editor.get(),{Order:[4,1,2],Ranks:[1,3,4]});
	assert.deepEqual(w.plan.Order,[0,1,2,3,4]);
	editor.reset(names,{active:0,plan:editor.get()});
	assert.deepEqual(editor.get(),{Order:[4,1,2],Ranks:[1,3,4]});
	editor.reset(names,{active:4,plan:{...w.plan,Auto:true}});
	assert.deepEqual(editor.get(),{Order:[4],Ranks:[]});
	editor.clear(0);
	assert.deepEqual(editor.get(),{Order:[],Ranks:[]});
});
test('proxy startup gate and manual stop are distinct from scheduled direct mode',()=>{
	const status=form().api.proxyStatus;
	assert.equal(status({running:true,enabled:true}),'运行中');
	assert.equal(status({enabled:false}),'已关闭 · 直连');
	assert.equal(status({enabled:true,paused:true}),'定时关闭 · 直连');
	assert.equal(status({enabled:true,starting:true}),'等待网络就绪');
	assert.equal(status({enabled:true,dnsPending:true}),'DNS 待恢复');
});
function feedForm(agree){
	const actions={},calls=[],fields={};
	const E=(tag,attrs,children)=>{
		const f={
			value:'',classList:{add(){},remove(){}},replaceChildren(){},append(){},focus(){},select(){},
			addEventListener(k,fn){this['on'+k]=fn;},
			setAttribute(k,v){if(k==='aria-label')fields[v]=this;}
		};
		if(tag==='button')actions[children[0]]=f;
		if(attrs['aria-label'])fields[attrs['aria-label']]=f;
		return f;
	};
	const api=setup({declare:()=>null},{createTextNode:String},{confirm:()=>agree},E,{env:{}});
	const view=api.subscriptions((label,work)=>actions[label]={work},async(op,data)=>{
		calls.push([op,data?.payload?JSON.parse(await data.payload.text()):null]);
		return {feeds:{sources:['example.com']}};
	},null,null,null,null,null,{Sources:64});
	view.update({enabled:true,days:1,sources:['example.org'],version:'1'}, {Enabled:true,Count:100});
	return {actions,calls,fields,view,save:actions['保存更改']};
}
test('last feed removal uses the confirmed stop action without toggling filtering', async()=>{
	for(const agree of [false,true]){
		const {actions,calls,view,save}=feedForm(agree);
		actions['移除'].onclick();
		assert.equal(save.textContent,'确认移除全部订阅');
		assert.ok(view.dirty());
		assert.deepEqual(calls,[]);
		actions['移除'].onclick();
		assert.ok(!view.dirty());
		actions['移除'].onclick();
		await save.work();
		assert.deepEqual(calls,agree?[['feeds-stop',null]]:[]);
		assert.equal(view.dirty(),!agree);
	}
});
test('editing the only source replaces it in one request with validation', async()=>{
	const {actions,calls,fields,save}=feedForm(true);
	actions['编辑地址'].onclick();
	const edit=fields['来源 1 的新地址'];
	edit.value='http://invalid.example.com';edit.oninput();
	await assert.rejects(save.work(),/HTTPS/);
	assert.deepEqual(calls,[]);
	edit.value='https://example.com/list';edit.oninput();
	await save.work();
	assert.equal(calls.length,1);
	assert.equal(calls[0][0],'feeds-save');
	assert.deepEqual(calls[0][1].Retain,[]);
	assert.equal(calls[0][1].Replaced,1);
	assert.deepEqual(calls[0][1].URLs,[edit.value]);
	assert.deepEqual(calls[0][1].Disabled,[false]);
});
test('multiple feeds save in one action and report partial success',async()=>{
	const {fields,calls,save,view}=feedForm(true);
	const input=fields['新增订阅源'];
	input.value='https://a.example/list\nhttps://A.EXAMPLE:443/list';input.oninput();
	assert.equal(save.textContent,'保存订阅');
	await save.work();
	assert.equal(calls.length,1);
	assert.deepEqual(calls[0][1].URLs,['https://a.example/list']);
	assert.deepEqual(calls[0][1].Retain,[0]);
	assert.ok(calls[0][1].Deduplicate);
	assert.equal(input.value,'');
	assert.equal(view.dirty(),false);
	const {feedSummary}=form().api;
	const sample={enabled:true,last:100,sources:['one','two','three'],records:[{Added:5},{Problem:'HTTP 404'},{Problem:'paused'}],disabled:[false,false,true]};
	assert.match(feedSummary(sample),/成功 1\/2.*跳过 1/);
	assert.match(feedSummary({...sample,failed:1,failedIndex:2,records:[]}),/成功 1\/2.*跳过 1/);
	for(const state of [{busy:true},{last:0},{queued:true},{error:'failed'}])assert.equal(feedSummary({...sample,...state}),'');
});
test('missing Hosts files explain how to correct the user inputs without offering another list',()=>{
	const {feedIssue,subscriptions}=form().api;
	const f={sources:['example.org','example.net'],issues:['下载失败，HTTP 404','下载失败，HTTP 404'],error:'源 1 下载失败，HTTP 404'};
	assert.match(feedIssue(f,{Count:0}),/HTTP 404.*核对分支.*没有屏蔽/);
	assert.match(feedIssue({...f,disabled:[true,false]},{Count:3}),/核对分支.*保留/);
	assert.doesNotMatch(feedIssue({...f,issues:['HTTP 404','超时']},{}),/核对分支/);
	assert.doesNotMatch(feedIssue({...f,busy:true},{}),/核对分支/);
	assert.equal(feedIssue({},{}),'');
	assert.doesNotMatch(subscriptions.toString(),/https:\/\/[\w.-]+\//);
});
test('WAN MAC shortcut validates, rechecks the live config and changes only the physical WAN',async()=>{
	const {normalizeWanMAC}=form().api;
	for(const s of ['0011AABB22CC','00-11-aa-bb-22-cc',' 00:11:aa:BB:22:CC '])assert.equal(normalizeWanMAC(s),'00:11:AA:BB:22:CC');
	for(const s of ['','000000000000','ffffffffffff','031122334455','02-11:22:33:44:55','02:11:22:33:44'])assert.throws(()=>normalizeWanMAC(s));
	const network={wan:{'.name':'wan',device:'wan',proto:'dhcp'}};
	let pending={},applies=0;
	const uci={callLoad:async()=>network,changes:async()=>pending,
		add:(p,t,id)=>{network[id]={'.type':t,'.name':id};return id;},
		set:(p,id,k,v)=>{network[id][k]=v;},remove:(p,id)=>delete network[id],
		unset:(p,id,k)=>delete network[id][k],save:async()=>{}};
	const tools=new Function('rpc','window','uci','ui',source.slice(0,source.indexOf('return view.extend('))+'\nreturn {wanConfig,setWanMAC};')(
		{declare:()=>async()=>({wan:{mac:'00:11:22:33:44:55'},lan1:{mac:'00:11:22:33:44:56'}})},
		{confirm:()=>true},uci,{changes:{apply:ok=>{assert.ok(ok);applies++;}}});
	const snapshot=()=>tools.wanConfig(Object.values(network));
	const first=snapshot(),raw='021122334457';
	await assert.rejects(tools.setWanMAC(first,'001122334456',false),/相同/);
	pending={network:[]};
	await assert.rejects(tools.setWanMAC(first,raw,false),/待应用/);
	pending={};
	await tools.setWanMAC(first,raw,false);
	assert.equal(network.ax_wan.macaddr,'02:11:22:33:44:57');
	await assert.rejects(tools.setWanMAC(first,raw,false),/变化/);
	await tools.setWanMAC(snapshot(),'',true);
	assert.ok(!network.ax_wan);
	network.other={'.name':'other','.type':'device',name:'wan',mtu:'1400',macaddr:raw};
	await tools.setWanMAC(snapshot(),'',true);
	assert.equal(network.other.mtu,'1400');
	assert.equal(network.other.macaddr,undefined);
	assert.equal(applies,3);
	network.wan.device='wan.1';
	assert.equal(snapshot(),null);
});
test('clearing the table and removing addresses require independent actions',async()=>{
	for(const agree of [false,true]){
		const {actions,calls,fields}=feedForm(agree);
		await actions['清空规则'].work();
		assert.deepEqual(calls,agree?[['hosts-clear',null]]:[]);
		fields['新增订阅源'].value='https://example.org/second';
		fields['新增订阅源'].oninput();
		await assert.rejects(actions['清空规则'].work(),/先保存/);
	}
});

test('public Wi-Fi isolation only moves WWAN and refuses stale or edited zones',async()=>{
	const fw={
		local:{'.name':'local','.type':'zone',name:'lan',network:['lan']},
		out:{'.name':'out','.type':'zone',name:'wan',network:['wan','wan6','wwan'],input:'REJECT',forward:'DROP'},
		dns:{'.name':'dns','.type':'redirect',src:'lan',target:'DNAT',dest_port:'53'}
	};
	const original=structuredClone(fw);
	let pending={},applies=0,ok=true;
	const uci={callLoad:async()=>fw,changes:async()=>pending,
		add:(p,t,id)=>{assert.equal(p,'firewall');fw[id]={'.type':t,'.name':id};},
		set:(p,id,k,v)=>{fw[id][k]=structuredClone(v);},remove:(p,id)=>delete fw[id],save:async()=>{}};
	const {travelFirewall,toggleTravelFirewall:toggle}=new Function('rpc','window','uci','ui',
		source.slice(0,source.indexOf('return view.extend('))+'\nreturn {travelFirewall,toggleTravelFirewall};')(
		{declare:()=>null},{confirm:()=>ok},uci,{changes:{apply:rollback=>{assert.equal(rollback,true);applies++;}}});
	const current=()=>travelFirewall(Object.values(fw));
	const saved=current();
	assert.equal(saved.enabled,false);
	ok=false;
	assert.equal(await toggle(saved),'已取消');
	ok=true;
	pending={firewall:[]};
	await assert.rejects(toggle(saved),/已变化/);
	pending={};
	fw.out.network.push('extra');
	await assert.rejects(toggle(saved),/已变化/);
	fw.out.network.pop();
	fw.local.network.push('wwan');
	assert.equal(current(),null);
	fw.local.network.pop();
	assert.deepEqual(fw,original);
	await toggle(saved);
	assert.equal(applies,1);
	assert.deepEqual(fw.out.network,['wan','wan6']);
	assert.deepEqual(fw.ax_public.network,['wwan']);
	assert.equal(fw.ax_public.input,'DROP');
	assert.equal(fw.ax_public.forward,'DROP');
	assert.equal(fw.ax_renew.dest_port,'68');
	assert.equal(fw.ax_private.target,'REJECT');
	assert.ok(fw.ax_private.dest_ip.includes('192.168.0.0/16'));
	assert.equal(fw.ax_out.dest,'axpublic');
	const protectedState=current();
	assert.equal(protectedState.enabled,true);
	fw.ax_public.network='wwan';
	assert.deepEqual(current(),protectedState);
	fw.ax_private.enabled='0';
	assert.equal(current(),null);
	await assert.rejects(toggle(protectedState),/已变化/);
	delete fw.ax_private.enabled;
	fw.dns.src='axpublic';
	assert.equal(current(),null);
	fw.dns.src='lan';
	await toggle(current());
	assert.equal(applies,2);
	assert.deepEqual(fw,original);
});
