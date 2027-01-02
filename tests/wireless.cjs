// Exercise the LuCI view with a separate saved configuration and page cache.
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { test } = require('node:test');

function page(auto='0') {
	const source = readFileSync('files/www/luci-static/resources/view/axgate.js', 'utf8');
	const saved = {
		network: { wan:{ auto, proto:'dhcp' }, wwan:{ auto:'1', proto:'dhcp' } },
		wireless: {
			radio0:{ band:'5g' }, radio1:{ band:'2g' },
			default_radio0:{ device:'radio0', mode:'ap', ssid:'local', key:'test-local' },
			default_radio1:{ device:'radio1', mode:'sta', ssid:'uplink', key:'test-uplink' }
		}
	};
	for (const [id, section] of Object.entries(saved.wireless)) {
		section['.name'] = id;
		section['.type'] = section.band ? 'wifi-device' : 'wifi-iface';
	}
	const cache = structuredClone(saved);
	const state = { saved, writes:0, applies:0, pending:{} };
	const uci = {
		sections:(pkg,type)=>Object.values(cache[pkg]).filter(v=>v['.type']===type),
		get:(pkg,id,key)=>key ? cache[pkg][id]?.[key] : cache[pkg][id],
		changes:async()=>state.pending,
		callLoad:async pkg=>structuredClone(saved[pkg]),
		add(pkg,type,id){cache[pkg][id]={'.name':id,'.type':type};return id;},
		remove(pkg,id){delete cache[pkg][id];},
		set(pkg,id,k,v) { state.writes++; cache[pkg][id][k]=v; },
		save:async()=>Object.assign(saved,structuredClone(cache))
	};
	const E = (tag,attrs,children)=> {
		const field = { value:'', style:{}, children, addEventListener(k,fn){this['on'+k]=fn;},
			replaceChildren(...kids){this.children=kids;}, focus(){}, querySelector:()=>({}) };
		if (attrs['aria-label']==='上游频段') state.band=field;
		if (attrs['aria-label']==='空闲时优化信道') state.optimize=field;
		if (attrs['aria-label']==='发射功率') state.power=field;
		if (attrs['aria-label']==='启用 Wi-Fi') state.share=field;
		if (attrs['aria-label']==='上网策略') state.strategy=field;
		if (attrs.class==='ax-nearby') state.nearby=field;
		if (attrs.placeholder==='输入上游 Wi-Fi 名称') state.ssid=field;
		if (attrs.type==='password'&&!state.key) state.key=field;
		return field;
	};
	const wifi = new Function('uci','ui','E','document','window','rpc',
		source.slice(0,source.indexOf('return view.extend('))+'\nreturn {wifi,upstream,qualityText};')(
		uci,{ changes:{ apply:checked=>{ assert.equal(checked,true); state.applies++; } } },
		E,{ createTextNode:String },{ confirm:()=>state.keep!==false },{ declare:({method})=>async dev=>{
			if(method==='dump')return state.links;
			if(method==='scan')return state.found[dev];
		} });
	state.upstream=wifi.upstream;
	state.quality=wifi.qualityText;
	state.calls=[];
	const panel=wifi.wifi((label,apply)=>{
		if(label==='搜索附近 Wi-Fi')state.scan=apply;
		else if(label==='应用功率')state.savePower=apply;
		else state.apply=apply;
		return E('button',{});
	},async(op,{plan})=>state.calls.push([op,plan]),async()=>{state.reloaded=true;});
	panel.live({},'','auto',27);
	return state;
}

test('quality summary is passive and belongs to the current access point',()=>{
	const p=page(), aps=[{frequency:5785}], q={Freq:5785,Busy:0};
	assert.equal(p.quality(aps,q),'上次采样，信道忙碌 0%');
	assert.equal(p.quality(aps,{...q,Busy:62,Weak:true,Congested:true,Loss:true}),
		'上次采样，信道忙碌 62% · 持续繁忙 · 有设备信号偏弱 · 无线发送失败偏多');
	for(const stale of [null,{...q,Freq:2412},{...q,Busy:-1},{...q,Busy:101}])
		assert.equal(p.quality(aps,stale),'');
	assert.equal(p.quality([],q),'');
	assert.equal(p.quality(aps.concat(aps),q),'');
	assert.equal(p.writes,0);
});

test('power preview needs confirmation without applying a network reload',async()=>{
	for(const keep of [true,false]){
		const p=page();
		assert.equal(p.power.value,'auto');
		p.keep=keep;
		p.power.value='21';
		p.power.onchange();
		await p.savePower();
		assert.deepEqual(p.calls,[['wifi-power','21'],[keep?'wifi-power-keep':'wifi-power-cancel','21']]);
		assert.equal(p.applies+p.writes,0);
		if(!keep)assert.equal(p.power.value,'auto');
	}
	const p=page();
	p.power.value='dynamic';
	await p.savePower();
	assert.deepEqual(p.calls,[['wifi-power','dynamic']]);
	assert.ok(p.reloaded);
	p.pending={wireless:[['set','radio0','channel','36']]};
	await assert.rejects(p.savePower(),/UCI/);
	assert.equal(p.calls.length,1);
});

test('automatic mode keeps Wi-Fi associated and uses only a valid lower-metric route', async()=>{
	const p=page('1');
	assert.equal(p.band.value,'2g');
	assert.equal(p.strategy.value,'auto');
	await p.apply();
	assert.equal(p.saved.network.wan.auto,'1');
	assert.equal(p.saved.network.wwan.auto,'1');
	assert.equal(p.saved.network.wan.metric,'5');
	assert.equal(p.saved.network.wwan.metric,'10');
	const route={target:'0.0.0.0',mask:0};
	const wan={interface:'wan',up:true,metric:5,'ipv4-address':[{address:'192.168.1.50'}],route:[]};
	p.links=[wan,{...wan,interface:'wwan',metric:10,route:[route]}];
	assert.equal((await p.upstream()).interface,'wwan');
	wan.route=[route];
	assert.equal((await p.upstream()).interface,'wan');
	wan.up=false;
	assert.equal((await p.upstream()).interface,'wwan');
	p.links[1].up=false;
	assert.equal((await p.upstream()).up,false);
	p.links=null;
	assert.equal((await p.upstream()).link,'状态读取失败');
});

test('switching between wired preference and Wi-Fi only preserves the access point and both keys',async()=>{
	const p=page('1');
	p.strategy.value='wifi';
	p.strategy.onchange();
	await p.apply();
	assert.equal(p.saved.network.wan.auto,'0');
	assert.equal(p.saved.network.wwan.auto,'1');
	const saved=structuredClone(p.saved.wireless);
	p.strategy.value='auto';
	p.strategy.onchange();
	await p.apply();
	assert.equal(p.saved.network.wan.auto,'1');
	assert.deepEqual(p.saved.wireless,saved);
	p.strategy.value='wan';
	p.strategy.onchange();
	assert.equal(p.strategy.value,'wan');
	await p.apply();
	assert.equal(p.saved.network.wwan.auto,'0');
	assert.equal(p.saved.wireless.default_radio0.key,'test-local');
});

test('manual SSID changes do not inherit an existing key',async()=>{
	const p=page();
	p.key.value='typed-for-original';
	p.ssid.value='another network';
	p.ssid.oninput();
	assert.equal(p.key.value,'');
	await assert.rejects(p.apply(),/密码/);
	assert.equal(p.writes,0);
});

test('an unavailable band does not hide other scan results, including WPA3 personal',async()=>{
	const p=page('1');
	p.found={radio1:[{ssid:'WPA3',mode:'Master',signal:-56,encryption:{enabled:true,wpa:[3],authentication:['sae']}}]};
	await p.scan();
	assert.equal(p.nearby.children.length,1);
	p.nearby.children[0].onclick();
	p.key.value='new-sae-key';
	await p.apply();
	assert.equal(p.saved.wireless.default_radio1.encryption,'sae');
	assert.equal(p.saved.wireless.default_radio1.ieee80211w,'2');
	p.found={};
	await assert.rejects(p.scan(),/扫描未成功/);
});

test('scan deduplicates, excludes self/open/enterprise, selects band and never reuses a password on a new SSID',async()=>{
	const p=page('1');
	const ap={ssid:'<new>',mode:'Master',signal:-46,encryption:{enabled:true,wpa:[2],authentication:['psk']}};
	p.found={radio0:[ap,{...ap,signal:-80},{...ap,ssid:'local'},{...ap,ssid:'free',encryption:{enabled:false}},
		{...ap,ssid:'corp',encryption:{enabled:true,wpa:[2],authentication:['eap']}}],radio1:[]};
	p.key.value='wrong-key';
	await p.scan();
	assert.equal(p.nearby.children.length,1);
	p.nearby.children[0].onclick();
	assert.equal(p.ssid.value,ap.ssid);
	assert.equal(p.key.value,'');
	assert.equal(p.band.value,'5g');
	await assert.rejects(p.apply(),/密码/);
	assert.equal(p.writes,0);
	p.key.value='new-password';
	await p.apply();
	assert.equal(p.saved.wireless.default_radio0.key,'new-password');
	assert.equal(p.saved.wireless.default_radio1.key,'test-local');
});

test('radio selection follows band, credentials follow role, repeated save is a no-op', async()=>{
	const p=page();
	assert.equal(p.band.value,'2g');
	p.band.value='5g';
	await p.apply();
	assert.equal(p.saved.wireless.default_radio0.key,'test-uplink');
	assert.equal(p.saved.wireless.default_radio1.key,'test-local');
	const writes=p.writes;
	await p.apply();
	assert.equal(p.writes,writes);
	assert.equal(p.applies,1);
});

test('stale wireless and WAN pages never stage a partial topology', async()=>{
	for (const change of [
		p=>p.saved.wireless.default_radio0.key='rotated-key',
		p=>p.saved.network.wan.auto='1',
		p=>delete p.saved.wireless.radio1,
		p=>p.pending={wireless:[['set','radio0','disabled','1']]}
	]) {
		const p=page();
		change(p);
		p.band.value='5g';
		await assert.rejects(p.apply(),/刷新|UCI/);
		assert.equal(p.writes,0);
		assert.equal(p.applies,0);
	}
});

test('hotspot band is always derived from the uplink, including LAN-only operation', async()=>{
	for(const mode of ['2g-5g','5g-2g','2g-lan','5g-lan','wan-5g','wan-lan']){
		const p=page();
		const [source,dest]=mode.split('-');
		p.share.checked=dest!=='lan';
		if(source==='wan')p.strategy.value='wan';else p.band.value=source;
		await p.apply();
		assert.equal(p.saved.network.wan.auto,source==='wan'?'1':'0');
		assert.equal(p.saved.network.wwan.auto,source==='wan'?'0':'1');
		assert.deepEqual(Object.keys(p.saved.network),['wan','wwan']);
		for(const [device,band] of [['radio0','5g'],['radio1','2g']]){
			const sta=source===band, enabled=sta||dest==='both'||dest===band;
			const radio=p.saved.wireless[device], iface=p.saved.wireless['default_'+device];
			assert.equal(radio.disabled,enabled?'0':'1');
			assert.equal(iface.disabled,radio.disabled);
			if(!enabled) continue;
			assert.equal(iface.mode,sta?'sta':'ap');
			assert.equal(iface.network,sta?'wwan':'lan');
			assert.equal(iface.key,sta?'test-uplink':'test-local');
			assert.equal(radio.channel,'auto');
			assert.equal(radio.acs_exclude_dfs,'1');
			assert.equal(radio.htmode,band==='5g'?'HE80':'HE20');
			assert.deepEqual(radio.chanlist,band==='5g'?['36','40','44','48','149','153','157','161']:['1','6','11']);
		}
	}
});

test('5 GHz fallback remains saved on wired WAN without sharing station secrets',async()=>{
	const p=page('1');
	p.band.value='5g';
	p.links=[{interface:'wan',up:true,'ipv4-address':[{address:'192.168.0.11'}],route:[{target:'0.0.0.0',mask:0}]}];
	await p.apply();
	const w=p.saved.wireless;
	assert.equal(w.ax_wired.key,'test-local');
	assert.equal(w.ax_wired.disabled,'0');
	assert.equal(w.default_radio0.key,'test-uplink');
	assert.equal(w.default_radio0.disabled,'1');
	assert.equal(w.default_radio1.disabled,'1');
	assert.equal(w.radio1.disabled,'1');
	p.strategy.value='wifi';
	await p.apply();
	assert.equal(p.saved.wireless.ax_wired,undefined);
	assert.equal(p.saved.wireless.default_radio0.disabled,'0');
});
test('a dual-band network is offered once, without preferring a weak 5 GHz link',async()=>{
	for(const [signal,expected] of [[-59,'5g'],[-77,'2g']]){
		const p=page('1');
		const entry={ssid:'travel',mode:'Master',signal:-55,encryption:{enabled:true,wpa:[2],authentication:['psk']}};
		p.found={radio1:[entry],radio0:[{...entry,signal}]};
		await p.scan();
		assert.equal(p.nearby.children.length,1);
		p.nearby.children[0].onclick();
		assert.equal(p.band.value,expected);
	}
});
test('idle optimization is enabled by default and can be disabled across uplink changes',async()=>{
	const p=page('1');
	assert.equal(p.optimize.checked,true);
	p.optimize.checked=false;
	p.strategy.value='wan';
	await p.apply();
	for(const id of ['radio0','radio1'])assert.equal(p.saved.wireless[id].ax_optimize,'0');
});
