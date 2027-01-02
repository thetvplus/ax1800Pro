'use strict';
'require view';
'require uci';
'require ui';
'require rpc';

let english, locale='zh-CN';
const tr=(s,n)=>english?english.text(s,n):s;
const driveLang=()=>english?'?lang=en':'?lang=zh';
const dayCount=n=>n+tr(' 天',n);

const links = rpc.declare({object:'network.interface',method:'dump',expect:{interface:[]},reject:true});
const scanRadio = rpc.declare({object:'iwinfo',method:'scan',params:['device'],expect:{results:[]},nobatch:true,reject:true});
const radioInfo = rpc.declare({object:'iwinfo',method:'info',params:['device'],expect:{'':{}},reject:true});
const devices=rpc.declare({object:'luci-rpc',method:'getNetworkDevices',expect:{'':{}},reject:true});
const bandName=r=>r?.frequency>4900?'5 GHz':r?.frequency>2300?'2.4 GHz':'';
const address=i=>(i?.['ipv4-address']||[]).map(a=>a.address+'/'+a.mask).join(', ');
const speed=port=>port?.link?.carrier&&port.link.speed>0?port.link.speed+' Mbps':'';
function activeRoute(list,ports={}){
	if(!list?.length) return {up:false,link:tr('状态读取失败')};
	const routes=list.filter(i=>['wan','wwan'].includes(i.interface) && i.up && i['ipv4-address']?.length &&
		ports[i.l3_device||i.device]?.link?.carrier!==false &&
		i.route?.some(r=>r.target==='0.0.0.0' && Number(r.mask)===0 && !r.table));
	routes.sort((a,b)=>(a.metric||0)-(b.metric||0));
	const best=routes[0];
	if(!best) return {up:false,link:tr('等待上游网络')};
	return {...best,link:best.interface==='wan'?tr('有线 WAN'):'Wi-Fi',standby:routes.length>1};
}
async function upstream(){
	return activeRoute(await links().catch(()=>null));
}
async function networkSnapshot(){
	const [list,ports]=await Promise.all([links().catch(()=>null),devices().catch(()=>null)]);
	const names=ports?Object.keys(ports).filter(n=>ports[n].wireless&&ports[n].up):['radio0','radio1'];
	const radios=await Promise.all(names.map(n=>radioInfo(n).catch(()=>null)));
	const aps=radios.filter((r,i)=>r?.mode==='Master' && r.channel && r.frequency && ports?.[names[i]]?.link?.carrier!==false);
	const sta=radios.find(r=>r?.mode==='Client' && r.ssid);
	return {list,ports,aps,sta,radioError:radios.some(r=>!r),route:activeRoute(list,ports||{})};
}
function networkText(net,config,clock){
	const {route,ports,aps,sta,list}=net;
	const wan=list?.find(i=>i.interface==='wan'),wwan=list?.find(i=>i.interface==='wwan');
	const wired=route.interface==='wan',wireless=route.interface==='wwan';
	const upstream=[route.link, wired?speed(ports?.wan):wireless?sta?.ssid:'',wireless?bandName(sta):''].filter(Boolean).join(' · ');
	const off=clock?.valid&&clock?.ready&&clock.Hotspot?.open===false;
	const downstream=aps.map(r=>[bandName(r),tr('信道 ')+r.channel].join(' · ')).join(' / ')||
		(net.radioError||!config.known?tr('状态未知'):off?tr('定时关闭'):!config.ap?tr('已关闭'):tr('未就绪'));
	const broadcast=aps.map(r=>[r.ssid,bandName(r),tr('信道 ')+r.channel].filter(Boolean).join(' · ')).join(' / ')||downstream;
	const status=(i,used)=>{
		if(!list?.length)return tr('状态未知');
		if(!i)return tr('未配置');
		if(used)return tr('使用中');
		if(i.autostart===false)return tr('已停用');
		if(i.pending)return tr('连接中');
		if(i.errors?.length)return i.errors[0].code==='NO_DEVICE'?tr('设备未就绪'):tr('接口异常');
		if(i.up&&address(i))return route.standby?tr('备用就绪'):tr('无默认路由');
		return i.available===false?tr('设备未就绪'):tr('等待连接');
	};
	const cable=ports?.wan?.link?.carrier;
	const wiredState=!wired&&cable===false?tr('未接网线'):status(wan,wired);
	const sleeping=wired&&config.paired&&wwan&&wwan.autostart!==false&&!wwan.up&&!wwan.pending&&wwan.available===false&&
		!wwan.errors?.some(e=>e.code!=='NO_DEVICE')&&aps.some(r=>r.frequency>4900&&r.ssid===config.wiredSSID);
	const wifiState=!list?.length||!config.known?tr('状态未知'):!config.sta&&!wireless?tr('未配置'):sleeping?tr('待机 · 有线优先'):status(wwan,wireless);
	return {upstream,broadcast,downstream,wiredState,wifiState,wan,wwan};
}
function linkConfig(){
	const sections=uci.sections('wireless','wifi-iface'),paired=uci.get('wireless','ax_wired');
	const active=i=>i.disabled!=='1'&&uci.get('wireless',i.device,'disabled')!=='1';
	const sta=sections.find(i=>i.mode==='sta'&&i.network==='wwan'&&(active(i)||paired&&i.device===paired.device));
	return {known:!!sections.length,sta,wiredSSID:paired?.ssid,paired:!!(sta&&paired?.mode==='ap'&&paired.network==='lan'&&paired.ssid&&sta.device===paired.device&&
		uci.get('network','wan','auto')==='1'&&uci.get('network','wwan','auto')==='1'),
		ap:sections.some(i=>i.mode==='ap'&&i.network==='lan'&&active(i))};
}
function normalizeWanMAC(raw){
	const value=raw.trim();
	if(!/^(?:[0-9a-f]{12}|[0-9a-f]{2}([:-])(?:[0-9a-f]{2}\1){4}[0-9a-f]{2})$/i.test(value))
		throw Error(tr('请输入 12 位十六进制 MAC 地址'));
	const mac=value.replace(/[:-]/g,'').toUpperCase();
	if(mac==='000000000000'||parseInt(mac.slice(0,2),16)&1)throw Error(tr('不能使用全零、广播或组播地址'));
	return mac.match(/../g).join(':');
}

function wanConfig(all){
	const wan=all.find(s=>s['.name']==='wan');
	const devices=all.filter(s=>s['.type']==='device'&&s.name==='wan');
	const device=devices[0];
	if(wan?.device!=='wan'||wan.proto!=='dhcp'||wan.macaddr||devices.length>1||device?.type||
		!device&&all.some(s=>s['.name']==='ax_wan'))return null;
	return {id:device?.['.name'],value:device?.macaddr||''};
}

async function setWanMAC(original,raw,reset){
	const mac=reset?'':normalizeWanMAC(raw);
	if(!original)throw Error(tr('请在“接口与设备”中检查 WAN 配置'));
	if(!window.confirm((reset?tr('恢复 WAN 默认 MAC'):tr('将有线 WAN 的 MAC 改为 ')+mac)+tr('？上网会短暂中断，请确认旧设备已断开。')))return tr('已取消');
	const [network,changes,ports]=await Promise.all([uci.callLoad('network'),uci.changes(),devices()]);
	const live=wanConfig(Object.values(network));
	if(!live||live.id!==original.id||live.value!==original.value||Object.keys(changes).length)
		throw Error(tr('网络配置已变化或有待应用的更改，请先确认后重新打开此页'));
	if(mac===live.value.toUpperCase())return tr('WAN 设置未变');
	if(!ports?.wan?.mac)throw Error(tr('未找到有线 WAN 设备'));
	if(!reset&&Object.entries(ports).some(([name,p])=>name!=='wan'&&p.mac?.toUpperCase()===mac))
		throw Error(tr('与路由器其他接口的 MAC 相同，请换一个地址'));
	if(reset){
		// Remove only a section created here that has no other settings.
		if(live.id==='ax_wan'&&Object.keys(network[live.id]).every(k=>k.startsWith('.')||k==='name'||k==='macaddr'))
			uci.remove('network',live.id);
		else uci.unset('network',live.id,'macaddr');
	}else{
		const id=live.id||uci.add('network','device','ax_wan');
		if(!live.id)uci.set('network',id,'name','wan');
		uci.set('network',id,'macaddr',mac);
	}
	await uci.save();
	ui.changes.apply(true);
	return tr('正在更新有线 WAN，请确认上网是否正常');
}

// New installations separate WWAN. Keep older installations and manual choices.
const publicZone={
	ax_public:{type:'zone',name:'axpublic',network:['wwan'],input:'DROP',output:'ACCEPT',forward:'DROP',masq:'1',mtu_fix:'1'},
	ax_renew:{type:'rule',name:'AX-WWAN-DHCP',src:'axpublic',family:'ipv4',proto:'udp',src_port:'67',dest_port:'68',target:'ACCEPT'},
	ax_private:{type:'rule',name:'AX-WWAN-private',src:'lan',dest:'axpublic',family:'ipv4',proto:'all',mark:'!0x18a1',dest_ip:['10.0.0.0/8','100.64.0.0/10','169.254.0.0/16','172.16.0.0/12','192.168.0.0/16'],target:'REJECT'},
	ax_out:{type:'forwarding',src:'lan',dest:'axpublic'}
};
function travelFirewall(all){
	const zones=all.filter(s=>s['.type']==='zone');
	const names=s=>Array.isArray(s.network)?s.network:(s.network||'').split(/\s+/).filter(Boolean);
	const wan=zones.find(s=>s.name==='wan');
	if(zones.filter(s=>s.name==='wan').length!==1||zones.filter(s=>s.name==='lan').length!==1)return null;
	const assigned=zones.filter(s=>names(s).includes('wwan'));
	if(!names(wan).includes('wan')||assigned.length!==1||!['DROP','REJECT'].includes(wan.input)||!['DROP','REJECT'].includes(wan.forward))return null;
	const enabled=assigned[0]['.name']==='ax_public';
	if(!enabled&&assigned[0]!==wan)return null;
	for(const [id,{type,...options}] of Object.entries(publicZone)){
		const row=all.find(s=>s['.name']===id);
		if(!enabled){if(row)return null;continue;}
		if(!row||row['.type']!==type||Object.keys(row).some(k=>!k.startsWith('.')&&!Object.hasOwn(options,k)))return null;
		if(Object.entries(options).some(([k,v])=>JSON.stringify(k==='network'?names(row):row[k])!==JSON.stringify(v)))return null;
	}
	if(all.some(s=>!Object.hasOwn(publicZone,s['.name'])&&[s.name,s.src,s.dest].includes('axpublic')))return null;
	return {enabled,wan:wan['.name'],networks:[...names(wan)]};
}
async function toggleTravelFirewall(saved){
	if(!saved)throw Error(tr('防火墙配置已自定义，请在防火墙页面检查'));
	const next=!saved.enabled;
	if(!window.confirm(next?tr('加强无线外网隔离？可能无法打开公共 Wi-Fi 登录页。'):tr('恢复常规 WAN 防护？无线外网将重新使用 WAN 规则。')))return tr('已取消');
	const [cfg,changes]=await Promise.all([uci.callLoad('firewall'),uci.changes()]);
	if(Object.keys(changes).length||JSON.stringify(travelFirewall(Object.values(cfg)))!==JSON.stringify(saved))
		throw Error(tr('防火墙配置已变化，请先确认其他更改后再试'));
	for(const [id,{type,...options}] of Object.entries(publicZone)){
		if(next){
			uci.add('firewall',type,id);
			for(const [k,v] of Object.entries(options))uci.set('firewall',id,k,v);
		}else uci.remove('firewall',id);
	}
	uci.set('firewall',saved.wan,'network',next?saved.networks.filter(n=>n!=='wwan'):[...saved.networks,'wwan']);
	await uci.save();
	ui.changes.apply(true);
	return tr('正在应用防火墙设置');
}

function wiredPanel(run,call){
	let token='';
	const title=el('summary'),notice=help('');
	const mark=run(tr('记为家庭网络'),async()=>{
		if(!window.confirm(tr('确定网线接在自己家中？以后匹配这个网关和网段时将允许访问上级内网。')))return tr('已取消');
		await call('wired-home',{plan:token});
		return tr('已记住家庭网络');
	});
	const forget=run(tr('忘记家庭网络'),async()=>{
		if(!window.confirm(tr('清除家庭记录并加强有线隔离？上级内网将无法直接访问。')))return tr('已取消');
		await call('wired-forget');
		return tr('已清除家庭记录');
	});
	const login=run(tr('临时认证 10 分钟'),async()=>{
		if(!window.confirm(tr('仅当前设备的网页连接和普通 DNS 将直连有线上游，临时绕过代理与过滤。请先暂停敏感操作。继续？')))return tr('已取消');
		await call('wired-login',{plan:token});
		return tr('另开普通 HTTP 网页触发认证，完成后点「结束认证」');
	});
	const end=run(tr('结束认证'),async()=>{
		await call('wired-end');
		return tr('临时放行已关闭');
	});
	const panel=el('details',{class:'ax-sub'},[title,notice,buttons(login,end,mark,forget)]);
	function update(w={},connected){
		token=w.token||'';
		const labels={home:tr('家庭网络'),isolated:tr('外出隔离'),login:tr('临时认证'),waiting:connected?tr('识别中 · 隔离'):tr('未连接'),error:tr('请检查防火墙')};
		title.textContent=tr('有线 WAN 防护 · ')+(labels[w.mode]||tr('状态未知'));
		mark.hidden=!token||!!w.saved;
		forget.hidden=!w.saved||w.mode==='login';
		login.hidden=!token;
		end.hidden=w.mode!=='login';
		notice.textContent=w.mode==='login'?tr('本次放行还剩约 ')+Math.ceil(w.seconds/60)+tr(' 分钟（刷新状态可查看）。另开 HTTP 网页完成认证，随后点「结束认证」。'):
			w.mode==='home'?tr('可访问上级内网。换网线后重新识别，陌生网络自动加强隔离。'):
			w.mode==='error'?tr('请检查有线防护规则，当前隔离状态无法确认。'):
			tr('陌生网络限制上级内网访问和外部入站。酒店登录页打不开时，可临时认证。')+(w.saved?'':tr('只在家中记住网络。'));
	}
	return {panel,update};
}

function wifiSignIn(run,call){
	let token='';
	const notice=help('');
	const login=run(tr('无线临时认证'),async()=>{
		if(!token||!window.confirm(tr('仅当前设备的网页连接和普通 DNS 将直连无线外网，临时绕过代理与过滤，最长 10 分钟。继续？')))return tr('已取消');
		await call('wifi-login',{plan:token});
		return tr('另开普通 HTTP 网页触发认证，完成后点「结束认证」');
	});
	const end=run(tr('结束认证'),async()=>{
		await call('wifi-end');
		return tr('临时放行已关闭');
	});
	function update(info,enabled){
		token=enabled&&info?.token||'';
		const active=info?.seconds>0;
		login.hidden=active||!token;
		end.hidden=!active;
		notice.textContent=active?tr('本次放行还剩约 ')+Math.ceil(info.seconds/60)+tr(' 分钟（刷新状态可查看）。另开 HTTP 网页完成认证，随后点「结束认证」。'):
			tr('使用无线外网时可临时认证，换网或超时自动收回。隔离不提供流量加密。');
		return active;
	}
	return {login,end,notice,update};
}

function interfacePanel(run,call){
	const inbound=el('div'),local=el('div');
	const link=(path,name)=>el('a',{href:L.url('admin/'+path)},[txt(name)]);
	const up=box(tr('上游网络'),inbound,buttons(link('home',tr('连接设置')),link('network/diagnostics',tr('网络诊断'))));
	const down=box(tr('下游网络'),local,buttons(link('system/access',tr('局域网地址'))));
	const protection=travelFirewall(uci.sections('firewall'));
	const toggle=run(protection?.enabled?tr('恢复常规防护'):tr('加强隔离'),()=>toggleTravelFirewall(protection));
	toggle.hidden=!protection;
	const wifi=wifiSignIn(run,call);
	const privacy=el('details',{class:'ax-sub'},[
		el('summary',{},[txt(tr('公共 Wi-Fi 防护 · ')+(!protection?tr('请检查防火墙'):protection.enabled?tr('加强隔离'):tr('常规')))]),
		help(protection?tr('仅影响无线外网。加强后不沿用有线端口转发，限制下游设备直连上级私有 IPv4 地址。'):tr('当前区域或规则已自定义，请手动检查无线外网的访问权限。')),
		wifi.notice,buttons(wifi.login,wifi.end,toggle,link('network/firewall',tr('防火墙')))]);
	const wired=wiredPanel(run,call);
	up.querySelector('.ax-body').append(wired.panel,privacy);
	const routeInfo=help('');
	const original=wanConfig(uci.sections('network'));
	const mac=input('text',tr('例如 02:11:22:33:44:55')), liveMAC=help('');
	mac.value=original?.value||'';
	const change=run(tr('应用 MAC'),()=>setWanMAC(original,mac.value,false));
	const reset=run(tr('恢复默认 MAC'),()=>setWanMAC(original,'',true));
	reset.hidden=!original?.value;
	const macPanel=el('details',{class:'ax-sub'},[el('summary',{},[txt(tr('有线 WAN · MAC 地址'))]),liveMAC,
		row(tr('自定义 MAC'),mac),buttons(change,reset),help(tr('仅在上级网络绑定旧路由器时使用。默认沿用设备地址。'))]);
	macPanel.hidden=!original;
	const advanced=box(tr('高级设置'),routeInfo,macPanel,buttons(link('network/network',tr('接口与设备')),link('network/wireless',tr('无线参数')),
		link('network/routes',tr('静态路由')),link('network/dhcp','DHCP'),link('network/dns','DNS')));
	up.open=down.open=true;
	const item=(label,status,...detail)=>el('div',{class:'ax-port'},[el('strong',{},[txt(label)]),
		el('span',{},[txt(status)]),el('span',{},[txt(detail.filter(Boolean).join(' · '))])]);
	function update(net,v,guard,portal){
		const ports=net.ports,lan=net.list?.find(i=>i.interface==='lan');
		wired.update(guard,ports?.wan?.link?.carrier);
		const signingIn=wifi.update(portal,protection?.enabled);
		toggle.hidden=!protection||signingIn;
		if(signingIn)privacy.open=true;
		liveMAC.textContent=tr('当前 ')+(ports?.wan?.mac||tr('未知'))+(original?.value?tr(' · 已自定义'):tr(' · 默认'));
		const wire=p=>[speed(p),p?.link?.carrier?(p.link.duplex==='full'?tr('全双工'):p.link.duplex==='half'?tr('半双工'):''):''].filter(Boolean).join(' · ');
		const proto=i=>i?.proto==='dhcp'?'DHCP':i?.proto==='static'?tr('静态地址'):i?.proto;
		inbound.replaceChildren(item(tr('有线 WAN'),v.wiredState,wire(ports?.wan),proto(v.wan),address(v.wan)),
			item('Wi-Fi',v.wifiState,net.sta?.ssid,bandName(net.sta),address(v.wwan)));
		local.replaceChildren(item(tr('局域网'),lan?.up?tr('已连接'):lan?tr('未连接'):tr('状态未知'),address(lan)),
			item('Wi-Fi',v.broadcast),...['lan1','lan2','lan3'].map(n=>item(n.toUpperCase(),
				!ports?.[n]?.link?tr('状态未知'):ports[n].link.carrier?tr('已连接'):tr('未接网线'),wire(ports?.[n]))));
		hint(up,net.route.link);
		const dev=ports?.[net.route.l3_device||net.route.device];
		const localRule=uci.get('network','axlocal'),mark=uci.get('network','axmark');
		const managed=localRule?.table==='180'&&localRule?.type==='local'&&localRule?.interface==='loopback'&&
			localRule?.target==='0.0.0.0/0'&&mark?.lookup==='180'&&mark?.in==='lan'&&mark?.mark==='0x1800'&&mark?.priority==='10180';
		routeInfo.textContent=[net.route.up?tr('当前路由优先值 ')+(net.route.metric||0):'',dev?.mtu?'MTU '+dev.mtu:'',
			managed?tr('表 180 供透明代理使用，无需手动修改。'):tr('透明代理路由配置与预设不同。')].filter(Boolean).join(' · ');
	}
	return {panels:[up,down,advanced],update};
}

function personalNetwork(ap) {
	const e=ap.encryption;
	if(!ap.ssid?.trim() || /[\r\n\0]/.test(ap.ssid) || ap.mode!=='Master' || !e?.enabled) return;
	if(e.authentication?.includes('sae') && e.wpa?.includes(3)) return 'sae';
	if(e.authentication?.includes('psk') && e.wpa?.includes(2)) return 'psk2';
}

async function action(op, options = {}) {
	const body = new FormData();
	body.append('token', L.env.token);
	body.append('op', op);
	for (const [key, value] of Object.entries(options))
		body.append(key, value);
	const r = await fetch(L.url('admin/network/axctl'), {
		method:'POST', body, credentials:'same-origin', cache:'no-store'
	});
	if (!r.ok) throw Error(tr('管理接口请求失败'));
	let data;
	try { data=await r.json(); }
	catch (_) { throw Error(tr('响应异常，检查 LuCI 会话后刷新')); }
	return english ? english.reply(data) : data;
}

const txt = s => document.createTextNode(String(s));
const el = (tag, attrs, children) => E(tag, attrs || {}, children || []);
const input = (type, hint) => el('input', { type, placeholder:hint, autocomplete:'off', spellcheck:'false' });
const opt = (value, name) => el('option', {value}, [txt(name)]);
const row = (title, field) => el('label', {class:'ax-row'}, [el('span',{},[txt(title)]),field]);
const help = s => el('p',{class:'ax-hint'},[txt(s)]);
const buttons = (...items) => el('div',{class:'ax-actions'},items);
const box = (title, ...items) => el('details',{class:'ax-box'},[
	el('summary',{},[el('strong',{},[txt(title)]),el('span',{class:'ax-value'})]),
	el('div',{class:'ax-body'},items)
]);
const hint = (panel,text) => {panel.querySelector('.ax-value').textContent=text;};
const fmt = n => Number(n).toLocaleString(locale);

// The shortcut only changes the third octet of a standard /24 LAN.
// Keep other addressing schemes in the native interface editor.
function nextLAN(part,interfaces){
	if(!/^(0|[1-9][0-9]{0,2})$/.test(part)||Number(part)>255)
		throw Error(tr('请填写 0 到 255 的整数'));
	if(!interfaces.some(i=>i.interface==='lan' && i.up)) throw Error(tr('无法确认 LAN 状态，请刷新重试'));
	const ip='192.168.'+part+'.1';
	const asNumber=addr=>addr.split('.').reduce((v,b)=>(v<<8)|Number(b),0);
	for(const i of interfaces){
		if(!i.up || i.interface==='lan')continue;
		for(const a of i['ipv4-address']||[]){
			const bits=Math.min(24,Number(a.mask));
			if(!(bits>0) || ((asNumber(a.address)^asNumber(ip)) >>> (32-bits))===0)
				throw Error(tr('与上游或其他接口网段重叠，请换一个数字'));
		}
	}
	return ip;
}

function qualityText(aps,q) {
	if(!q||aps.length!==1||aps[0].frequency!==q.Freq||!Number.isInteger(q.Busy)||q.Busy<0||q.Busy>100)return '';
	return [tr('上次采样，信道忙碌 ')+q.Busy+'%',q.Congested&&tr('持续繁忙'),
		q.Weak&&tr('有设备信号偏弱'),q.Loss&&tr('无线发送失败偏多')].filter(Boolean).join(' · ');
}
function wifi(run,call,reloadRadio) {
	const radios = uci.sections('wireless','wifi-device');
	const dev = band => radios.find(r => r.band === band)?.['.name'];
	const iface = band => uci.get('wireless','default_' + dev(band));
	const available = ['2g','5g'].filter(b => dev(b) && iface(b));
	const active = mode => available.filter(b => uci.get('wireless',dev(b),'disabled') !== '1')
		.map(iface).filter(i => i.mode === mode && i.disabled !== '1');
	// In travel mode the wired AP temporarily takes the station's 5 GHz radio.
	// Keep editing the saved pair, even when both of its interfaces are asleep.
	const managed=uci.get('wireless','ax_wired') && iface('5g')?.mode==='sta' && iface('2g')?.mode==='ap';
	const up = managed ? iface('5g') : active('sta')[0];
	const aps = managed ? [iface('2g')] : active('ap');
	const ap = aps[0];
	const wired = uci.get('network','wan','auto') !== '0';
	const bandOf=i=>available.find(b=>dev(b)===i?.device);
	const incoming=el('select',{'aria-label':tr('上游频段')},available.map(b=>opt(b,b==='5g'?'5 GHz':'2.4 GHz')));
	incoming.value=bandOf(up)||available.at(-1)||'';
	const share=el('input',{type:'checkbox','aria-label':tr('启用 Wi-Fi'),class:'ax-share'});
	share.checked=!!ap;
	const strategy=el('select',{'aria-label':tr('上网策略')},[
		opt('auto',tr('自动 · 网线优先')),opt('wifi',tr('仅 Wi-Fi')),opt('wan',tr('仅网线'))
	]);
	const policy=up&&!wired?'wifi':'auto';
	strategy.value=policy;
	const ssid = input('text',tr('输入上游 Wi-Fi 名称'));
	ssid.value = up?.ssid || '';
	const key = input('password',up ? tr('已保存，留空不更改') : tr('请输入 Wi-Fi 密码'));
	const security = el('select',{},[opt('psk2','WPA2-PSK'),opt('sae','WPA3-SAE')]);
	security.value = up?.encryption === 'sae' ? 'sae' : 'psk2';
	const name = input('text',tr('1–32 字节'));
	name.value = ap?.ssid || '';
	const pass = input('password',ap ? tr('留空保留原密钥') : tr('8–63 字节'));
	const manual=el('details',{class:'ax-sub'},[
		el('summary',{},[txt(tr('手动设置'))]),row(tr('上游频段'),incoming),row(tr('加密方式'),security),row(tr('上网策略'),strategy)
	]);
	const optimize=el('input',{type:'checkbox','aria-label':tr('空闲时优化信道'),class:'ax-share'});
	optimize.checked=available.every(b=>uci.get('wireless',dev(b),'ax_optimize')!=='0');
	const quality=help('');
	quality.hidden=true;
	const tx=el('select',{'aria-label':tr('发射功率')},[
		opt('auto',tr('驱动自动（推荐）')),opt('dynamic',tr('动态节能')),
		...[24,21,18].map(n=>opt(String(n),tr('上限 ')+n+' dBm'))
	]);
	let savedPower;
	const savePower=run(tr('应用功率'),async()=>{
		const plan=tx.value;
		await verifyNetwork();
		await call('wifi-power',{plan});
		if(plan!=='auto' && plan!=='dynamic'){
			const keep=window.confirm(tr('正在试用新功率。请确认连接正常。60 秒内未确认将恢复原设置。保留吗？'));
			await call(keep?'wifi-power-keep':'wifi-power-cancel',{plan});
			if(!keep){
				tx.value=savedPower;
				savePower.hidden=true;
				return tr('已取消');
			}
		}
		await reloadRadio();
		return tr('已应用热点功率设置');
	});
	savePower.hidden=true;
	tx.addEventListener('change',()=>{savePower.hidden=tx.value===savedPower;});
	const powerHint=help('');
	const apFields=el('div',{},[row(tr('网络名称'),name),row(tr('Wi-Fi 密码'),pass),row(tr('空闲时优化信道'),optimize),
		help(tr('每 5 分钟检查一次。持续拥堵且没有设备连接时，才考虑切换信道。')),quality,
		row(tr('发射功率'),tx),powerHint,savePower]);
	const radioInfo=help('');
	const nearby=el('div',{class:'ax-nearby'});
	const scanInfo=help('');
	const filter=input('search',tr('筛选网络名称'));
	filter.hidden=true;
	let results=[];
	function plan(){
		const src=strategy.value==='wan'||!available.length||(!up&&!ssid.value&&strategy.value==='auto')?'wan':incoming.value;
		const preferred=src==='5g'?'2g':'5g';
		const dst=!share.checked?'lan':available.includes(preferred)?preferred:src==='wan'?available[0]||'lan':'lan';
		return {src,dst};
	}
	function selectBand(band) {
		incoming.value=band;
		if(strategy.value==='wan')strategy.value='auto';
	}
	function drawNetworks(){
		const rows=results.filter(r=>r.ssid.toLowerCase().includes(filter.value.toLowerCase()));
		nearby.replaceChildren(...rows.map(r=>{
			const saved=r.ssid===up?.ssid && r.band===bandOf(up);
			const signal=r.signal>=-60?tr('强'):r.signal>=-73?tr('良好'):tr('弱');
			const b=el('button',{type:'button',class:'ax-choice'},[
				el('strong',{},[txt(r.ssid)]),
				el('span',{},[txt((r.band==='5g'?'5':'2.4')+' GHz · '+(r.auth==='sae'?'WPA3':'WPA2')+' · '+signal)]),
				el('span',{},[txt(saved?tr('已保存'):tr('选择'))])
			]);
			b.onclick=()=>{
				selectBand(r.band);
				ssid.value=r.ssid;
				key.value='';
				security.value=r.auth;
				filter.hidden=true;
				nearby.replaceChildren();
				scanInfo.textContent=tr('已选 ')+r.ssid+' · '+(r.band==='5g'?'5':'2.4')+' GHz';
				wanFields.open=true;
				show();
				if(ssid.value!==up?.ssid) key.focus();
			};
			return b;
		}));
		if(!rows.length && results.length) nearby.replaceChildren(help(tr('没有匹配的网络')));
	}
	filter.addEventListener('input',drawNetworks);
	ssid.addEventListener('input',()=>{
		key.value='';
		scanInfo.textContent='';
		show();
	});
	const scan=run(tr('搜索附近 Wi-Fi'),async()=>{
		const seen=new Map();
		let failed=0;
		filter.hidden=true;
		filter.value='';
		nearby.replaceChildren();
		for(const band of available){
			scanInfo.textContent=tr('正在搜索 ')+(band==='5g'?'5':'2.4')+' GHz…';
			try {
				for(const ap of await scanRadio(dev(band))){
					const auth=personalNetwork(ap), id=auth+':'+ap.ssid;
					const score=(Number(ap.signal)||-100)+(band==='5g'&&ap.signal>=-67?8:0);
					if(!auth || aps.some(a=>a.ssid===ap.ssid) || (seen.has(id)&&seen.get(id).score>=score)) continue;
					seen.set(id,{band,ssid:ap.ssid,signal:ap.signal,auth,score});
				}
			} catch(_) { failed++; }
		}
		results=[...seen.values()].sort((a,b)=>Number(b.ssid===up?.ssid)-Number(a.ssid===up?.ssid)||b.score-a.score);
		filter.hidden=results.length<6;
		drawNetworks();
		scanInfo.textContent=results.length?tr('找到 ')+results.length+tr(' 个加密网络，点选后输入密码。'):tr('没有找到可用的 WPA2 / WPA3 个人网络，可手动填写。');
		if(failed) scanInfo.textContent+=tr(' 部分频段暂时无法扫描。');
		if(failed===available.length) throw Error(tr('扫描未成功，请稍后再试或手动输入。'));
		return tr('搜索完成');
	});
	scan.hidden=!available.length;
	const wanFields=el('details',{class:'ax-sub'},[el('summary',{},[txt(tr('上游网络'))]),
		buttons(scan),scanInfo,filter,nearby,row(tr('上游 Wi-Fi'),ssid),row(tr('Wi-Fi 密码'),key),manual]);
	function show() {
		const {src,dst}=plan();
		wanFields.hidden=!available.length;
		ssid.disabled=key.disabled=incoming.disabled=security.disabled=strategy.value==='wan';
		apFields.hidden=dst==='lan';
		key.placeholder=up && ssid.value===up.ssid?tr('已保存，留空不更改'):tr('请输入 Wi-Fi 密码');
		radioInfo.textContent=dst==='lan'?tr('仅 LAN 口连接。'):src==='wan'?tr('有线接入时使用 ')+(dst==='5g'?'5':'2.4')+tr(' GHz。'):
			(strategy.value==='auto'&&src==='5g'?tr('有线接入时用 5 GHz，'):'')+
			(src==='5g'?tr('无线接入时用 2.4 GHz。'):tr('上游 2.4 GHz，下游 5 GHz。'))+tr('自动选信道。');
		hint(panel,strategy.value===policy && ssid.value===(up?.ssid||'') && (!up||bandOf(up)===incoming.value) && share.checked===!!ap?
			(policy==='auto'?tr('自动 · 网线优先'):tr('仅 Wi-Fi')):tr('待应用'));
	}
	// uci.load() caches packages. Read the live sections again after confirmation
	// so another tab's apply or a LuCI rollback cannot silently undo a key change.
	async function verifyNetwork() {
		const radios=available.flatMap(b=>[dev(b),'default_'+dev(b)]);
		const verify=async(pkg,ids)=>{
			const live=await uci.callLoad(pkg);
			const options=s=>Object.keys(s).filter(k=>!k.startsWith('.')).sort().map(k=>[k,s[k]]);
			for(const id of ids){
				const cached=uci.get(pkg,id), saved=live[id];
				if(id==='ax_wired'&&!cached&&!saved) continue;
				if(!cached || !saved || JSON.stringify(options(cached))!==JSON.stringify(options(saved)))
					throw Error(tr('网络配置已变更，刷新页面后重试'));
			}
		};
		const [changes]=await Promise.all([uci.changes(),verify('network',['wan','wwan']),
			radios.length ? verify('wireless',[...radios,'ax_wired']) : null]);
		if (Object.keys(changes).length)
			throw Error(tr('存在未应用的 UCI 变更，先应用或撤销'));
	}
	const apply = run(tr('连接并应用'),async () => {
		const {src,dst}=plan();
		const names = [ssid.value, name.value], auth = security.value;
		const pair=available.map(iface);
		const saved=pair.find(i=>i.mode==='sta' && i.ssid===ssid.value && (i.disabled!=='1'||uci.get('wireless','ax_wired')));
		const local=pair.find(i=>i.mode==='ap' && i.disabled!=='1') || (uci.get('wireless','ax_wired') && iface('2g'));
		const keys = [key.value || saved?.key || '', pass.value || local?.key || ''];
		const length = s => new TextEncoder().encode(s).length;
		const needed = [src!=='wan',dst!=='lan'];
		if (names.some((s,i) => needed[i] && (!s.trim() || length(s)>32 || /[\r\n\0]/.test(s))))
			throw Error(tr('SSID 长度需为 1–32 字节'));
		if (keys.some((s,i) => needed[i] && (length(s)<8 || length(s)>63 || /[\r\n\0]/.test(s))))
			throw Error(tr('请填写 8–63 字节的 Wi-Fi 密码，新网络需单独输入密码'));
		if (needed.every(Boolean) && names[0]===names[1]) throw Error(tr('请为下游 Wi-Fi 和上游 Wi-Fi 使用不同名称'));
		const notice=(src==='wan'&&up?tr('将停用上游 Wi-Fi，重新连接可能需要密码。'):'')+
			(dst==='lan'?tr('下游 Wi-Fi 将关闭，请用 LAN 口管理。'):tr('切换时下游 Wi-Fi 可能短暂断开，重连后请返回本页。'));
		if (!window.confirm(notice+tr('90 秒内未确认将尝试回滚。继续？'))) return tr('已取消');
		const travel=strategy.value==='auto' && src==='5g' && dst==='2g' && dev('5g')==='radio0' && dev('2g')==='radio1';
		const onCable=travel && (await upstream()).interface==='wan';
		await verifyNetwork();
		let changed=false;
		const set=(pkg,id,props)=>{
			for(const [k,v] of Object.entries(props)){
				if(JSON.stringify(uci.get(pkg,id,k))===JSON.stringify(v)) continue;
				uci.set(pkg,id,k,v);
				changed=true;
			}
		};
		set('network','wan',{auto:src==='wan'||strategy.value==='auto'?'1':'0',proto:'dhcp',metric:'5',ipv6:'0'});
		set('network','wwan',{auto:src==='wan'?'0':'1',proto:'dhcp',metric:'10',ipv6:'0'});
		if(travel){
			if(!uci.get('wireless','ax_wired')) uci.add('wireless','wifi-iface','ax_wired');
			set('wireless','ax_wired',{device:dev('5g'),mode:'ap',network:'lan',disabled:onCable?'0':'1',
				ssid:names[1],encryption:'psk2',key:keys[1],ieee80211w:'1'});
		} else if(uci.get('wireless','ax_wired')){
			uci.remove('wireless','ax_wired');
			changed=true;
		}
		for (const band of available) {
			const sta = src===band;
			const id=dev(band);
			set('wireless',id,{ax_optimize:optimize.checked?'1':'0'});
			if (!sta && dst!=='both' && dst!==band) {
				set('wireless',id,{disabled:'1'});
				set('wireless','default_'+id,{disabled:'1'});
				continue;
			}
			set('wireless',id,{country:'CN',disabled:onCable && !sta?'1':'0',channel:'auto',
				...(id==='radio0' && !sta?{ax_travel:dst==='5g'?'1':'0'}:{}),
				chanlist:band==='2g'?['1','6','11']:['36','40','44','48','149','153','157','161'],
				acs_exclude_dfs:'1',htmode:band==='2g'?'HE20':'HE80'});
			set('wireless','default_'+id,{mode:sta?'sta':'ap',network:sta?'wwan':'lan',disabled:onCable?'1':'0',
				ssid:names[sta?0:1], encryption:sta?auth:'psk2',key:keys[sta?0:1],
				ieee80211w:sta?(auth==='sae'?'2':'0'):'1'});
		}
		if (!changed) return tr('网络配置未变');
		await uci.save();
		ui.changes.apply(true);
		return tr('网络切换中，重连后确认变更');
	},true);
	const advanced=el('details',{class:'ax-sub'},[
		el('summary',{},[txt(tr('下游 Wi-Fi'))]),row(tr('启用 Wi-Fi'),share),apFields,radioInfo
	]);
	advanced.hidden=!available.length;
	const panel=box(tr('网络连接'),wanFields,advanced,buttons(apply));
	panel.live=(v,latest,mode,reported)=>{
		wanFields.querySelector('summary').textContent=tr('上游网络 · ')+v.upstream;
		advanced.querySelector('summary').textContent=tr('下游 Wi-Fi · ')+v.broadcast;
		quality.hidden=!latest;
		quality.textContent=latest||'';
		if(savedPower!==mode){
			savedPower=tx.value=mode;
			savePower.hidden=true;
		}
		powerHint.textContent=(reported>0?tr('当前 ')+reported+' dBm · ':'')+
			tr('仅限下游热点。动态节能在近距离稳定时降低 3 dB。手动上限先试用 60 秒。');
	};
	const displayApply=()=>{apply.hidden=!advanced.open && !wanFields.open;};
	advanced.addEventListener('toggle',displayApply);
	wanFields.addEventListener('toggle',displayApply);
	displayApply();
	panel.editHotspot=()=>{panel.open=advanced.open=true;name.focus();};
	panel.findNetwork=()=>{panel.open=wanFields.open=true;scan.focus();};
	for(const control of [incoming,strategy,share])control.addEventListener('change',show);
	show();
	return panel;
}

const localTime=t=>new Date(t*1000).toLocaleString(locale,{timeZone:'Asia/Shanghai',hour12:false});

function scheduleHint(id,state) {
	const clock=state.clock,rule=state.schedule?.[id],slot=clock?.[id];
	if(!clock||!slot) return '';
	if(!clock.valid) return tr('设置异常，请重新选择时间');
	if(id==='Proxy'&&!state.enabled || id==='Drive'&&!state.drive?.enabled) return tr('服务已停用，定时不会自动开启');
	if(id==='Drive'&&(!state.drive.mounted||!state.drive.matched)) return tr('等待已绑定的数据盘');
	if(!rule?.Days) return tr('不按时间开关');
	if(!clock.ready) return tr('等待路由器校时');
	if(!slot.next)return tr('全天开放');
	return (slot.open?tr('下次关闭 '):tr('下次开启 '))+localTime(slot.next);
}

const outsideHours=id=>({Hotspot:tr('其他时间关闭下游 Wi-Fi，网线仍可用。'),Proxy:tr('其他时间直接上网，不经过代理。'),Drive:tr('其他时间无法访问文件，传输会中断。')})[id];
function hoursPreview(id,days,from,to) {
	if(!Number(days))return tr('不定时，保留手动开关。');
	if(!from||!to)return tr('请选择开启和关闭时间。');
	const hours=from===to?tr('全天'):from+tr(' 至 ')+(to<from?tr('次日 '):'')+to;
	return tr('仅在所选日期 ')+hours+tr(' 开放。')+(from===to&&Number(days)===127?'':outsideHours(id));
}

function nodeSubscription(run, call){
	const url=input('password','HTTPS URL');
	url.setAttribute('aria-label',tr('Clash 订阅地址'));
	const days=el('select',{'aria-label':tr('节点刷新周期')},[
		opt('0',tr('0 天 · 仅手动')),...Array.from({length:14},(_,i)=>opt(String(i+1),dayCount(i+1)))
	]);
	const info=help(''), problem=help('');
	problem.classList.add('ax-error');
	let saved={},version;
	const edited=()=>!!url.value.trim() || Number(days.value)!==(saved.days||0);
	async function store(){
		const address=url.value.trim();
		if((!saved.host || address) && !/^https:\/\//i.test(address)) throw Error(tr('请输入公网 HTTPS 订阅地址'));
		if(saved.host && address && !window.confirm(tr('替换已保存的节点订阅地址？'))) return false;
		await call('nodes-save',{url:address,plan:JSON.stringify({Days:Number(days.value)})});
		url.value='';
		return true;
	}
	const save=run(tr('仅保存设置'),async()=>{
		if(!await store()) return tr('已取消');
		return days.value==='0'?tr('已保存，尚未下载。需要时点「立即刷新」。'):tr('已保存，将按周期更新');
	});
	const now=run(tr('立即刷新'),async()=>{
		const changed=!saved.host||edited();
		if(changed && !await store()) return tr('已取消');
		let r;
		try { r=await call('nodes-now'); }
		catch(e){ throw Error((changed?tr('设置已保存。'):'')+e.message); }
		return tr('订阅已刷新 · ')+r.nodes.length+tr(' 个节点 · 跳过 ',r.nodes.length)+r.skipped+tr(' 个')+(r.enabled?'':tr(' · 代理未启用'));
	},true);
	function label(){
		now.textContent=saved.busy?tr('刷新中'):!saved.host||edited()?tr('保存并导入'):tr('立即刷新');
	}
	url.addEventListener('input',label);
	onEnter(url,()=>now.click());
	days.addEventListener('change',label);
	const stop=run(tr('移除节点订阅'),async()=>{
		if(!window.confirm(tr('移除订阅地址并停止刷新？保留已导入的节点和策略。'))) return tr('已取消');
		await call('nodes-stop');
		url.value='';
		return tr('订阅已移除，节点保留');
	});
	const panel=el('details',{class:'ax-sub'},[
		el('summary',{},[txt(tr('Clash 订阅'))]),info,problem,row(tr('订阅地址'),url),row(tr('刷新周期'),days),
		buttons(now,save,stop),
		help(tr('已保存的地址可留空刷新。若需网页激活，先在服务商用户中心激活，再立即刷新。导入不会开启已停用的代理。'))
	]);
	function update(sub,empty){
		saved=sub;
		const key=JSON.stringify([sub.enabled,sub.version]);
		if(version!==key){
			if(version===undefined) panel.open=empty||!!sub.enabled;
			version=key;
			days.value=String(sub.days||0);
			url.placeholder=sub.host?tr('留空保留原地址'):'HTTPS URL';
		}
		problem.textContent=sub.error?(sub.host?tr('上次刷新失败。'):'')+sub.error:'';
		problem.hidden=!sub.error;
		info.hidden=!sub.host;
		save.disabled=now.disabled=!!sub.busy||!!sub.enabled&&!sub.host;
		stop.hidden=!sub.enabled;
		label();
		const next=sub.busy?tr('刷新中'):!sub.days?tr('仅手动'):!sub.next||sub.next*1000<=Date.now()?tr('待刷新'):(sub.error?tr('重试 '):tr('下次 '))+localTime(sub.next);
		info.textContent=[sub.host,sub.last?tr('上次成功 ')+localTime(sub.last):tr('尚未导入'),next].filter(Boolean).join(' · ');
	}
	return {panel,update};
}

function proxyStatus(s){
	if(s.invalid)return tr('配置损坏');
	if(s.dnsPending)return tr('DNS 待恢复');
	if(s.running)return tr('运行中');
	if(s.starting)return tr('等待网络就绪');
	if(s.paused)return tr('定时关闭 · 直连');
	return s.enabled?tr('监听未就绪'):tr('已关闭 · 直连');
}

function autoHint(total, budget, last){
	if(total<2)return tr('单节点运行，不发起探测。');
	const passed=last?.Delay?.filter(ms=>ms>0).length;
	const progress=last?.Covered?tr('累计已测 ')+last.Covered+'/'+total+tr(' · 上轮 ')+last.Slots.length+tr(' 个')+
		(passed==null?'':tr('，通过 ')+passed+tr(' 个'))+tr('。'):'';
	return progress+tr('每轮最多 ')+Math.min(total,budget)+tr(' 个。当前出口可用就保持，故障时优先选稳定、低延迟的备用节点。');
}

// A background response may arrive after a save has already finished.
function statusReads(){
	let generation=0;
	return {
		begin(){
			const ticket=++generation;
			return ()=>ticket===generation;
		},
		cancel(){generation++;}
	};
}

function priority(a,i){ return 'P'+(a.Ranks?.[i]??(i+1)); }

function nodeDetails(){
	const title=el('summary'),filter=input('search',tr('搜索节点名称'));
	const list=el('div',{class:'ax-node-list',tabindex:'0'});
	const panel=el('details',{class:'ax-sub',open:true},[title,filter,list]);
	let lines=[];
	function show(){
		const query=(filter.value||'').trim().toLowerCase();
		list.textContent=lines.filter(line=>line.toLowerCase().includes(query)).join('\n')||tr('无匹配节点');
	}
	filter.addEventListener('input',show);
	function update(names,w={}){
		panel.hidden=!names.length;
		const a=w.plan, ranks=new Map();
		if(a&&!a.Auto)a.Order.forEach((n,i)=>ranks.set(n,priority(a,i)));
		title.textContent=tr('节点列表 · ')+names.length+tr(' 个');
		lines=names.map((name,i)=>[i+1,ranks.get(i),i===a?.Order[w.active]?tr('当前出口'):'',name].filter(Boolean).join('  '));
		show();
	}
	return {panel,update};
}

function priorityEditor(changed){
	const slots=Array.from({length:5},(_,i)=>el('select',{'aria-label':'P'+(i+1)}));
	function move(i,j){
		[slots[i].value,slots[j].value]=[slots[j].value,slots[i].value];
		changed();
	}
	function clear(i){slots[i].value='';changed();}
	const panel=el('div',{},slots.map((s,i)=>{
		s.addEventListener('change',changed);
		const name='P'+(i+1);
		const button=(text,action,label)=>el('button',{type:'button',click:action,'aria-label':name+' '+label,title:label},[txt(text)]);
		const up=button('↑',()=>move(i,i-1),tr('上移')),down=button('↓',()=>move(i,i+1),tr('下移'));
		up.disabled=i===0;down.disabled=i===slots.length-1;
		return el('div',{class:'ax-row'},[el('span',{},[txt(name)]),
			el('div',{class:'ax-actions ax-priority'},[s,up,down,button(tr('清空'),()=>clear(i),tr('清空'))])]);
	}));
	function reset(names,w){
		const a=w.plan;
		slots.forEach(s=>{
			s.replaceChildren(opt('',tr('未配置')),...names.map((n,j)=>opt(String(j),n)));
			s.value='';
		});
		if(a.Auto)slots[0].value=String(a.Order[w.active]??a.Order[0]);
		else a.Order.forEach((n,i)=>slots[(a.Ranks?.[i]??(i+1))-1].value=String(n));
	}
	function get(){
		const Order=[],Ranks=[];
		slots.forEach((s,i)=>{if(s.value!==''){Order.push(Number(s.value));Ranks.push(i+1);}});
		return {Order,Ranks:Ranks.every((r,i)=>r===i+1)?[]:Ranks};
	}
	return {panel,get,reset,move,clear};
}

function feedKey(raw){
	const [,authority,target]=/^https:\/\/([^/?#]+)(.*)$/i.exec(raw)||[];
	if(!authority)return raw;
	return authority.toLowerCase().replace(/:443$/,'')+(!target||target.startsWith('?')?'/':'')+target;
}
function parseFeedPaste(value,existing,limit){
	const found=new Set(existing.filter(Boolean).map(feedKey)),urls=[];
	let duplicates=0;
	for(const raw of value.trim().split(/\s+/).filter(Boolean)){
		let u;
		try{u=new URL(raw);}catch(e){/* checked below */}
		if(!/^https:\/\//i.test(raw)||!u||!u.hostname||u.username||u.password||raw.includes('#')||raw.includes('\\')||
			new TextEncoder().encode(raw).length>4096)throw Error(tr('请粘贴有效的 HTTPS 地址，多个地址用换行或空格分隔'));
		const key=feedKey(raw);
		if(found.has(key)){duplicates++;continue;}
		found.add(key);
		urls.push(raw);
		if(existing.length+urls.length>limit)throw Error(tr('最多 ')+limit+tr(' 个来源'));
	}
	return {urls,duplicates};
}
function onEnter(input,submit){
	input.addEventListener('keydown',e=>{
		if(e.key!=='Enter'||e.shiftKey||e.isComposing||e.keyCode===229)return;
		e.preventDefault();
		if(!e.repeat&&input.value.trim())submit();
	});
}

function skippedFeeds(f){
	if(f?.failedIndex!=null)return f.failed;
	return (f?.records||[]).filter((r,i)=>r.Problem&&!f.disabled?.[i]).length;
}
function feedSummary(f){
	if(!f?.enabled||!f.last||f.busy||f.queued||f.error)return '';
	const enabled=(f.sources||[]).filter((_,i)=>!f.disabled?.[i]).length;
	const failed=skippedFeeds(f);
	return enabled?tr('成功 ')+(enabled-failed)+'/'+enabled+(failed?tr(' · 跳过 ')+failed+tr(' 个来源',failed):''):'';
}
function feedIssue(f,h){
	const missing=(f.sources||[]).filter((_,i)=>!f.disabled?.[i]&&f.issues?.[i]?.includes('HTTP 404')).length;
	const retained=h.Count?tr('已保留上次规则。'):tr('当前没有屏蔽规则。');
	if(missing&&f.error&&!f.busy&&!f.queued&&missing===f.sources.filter((_,i)=>!f.disabled?.[i]).length)
		return tr('HTTP 404 · 未找到订阅文件，请核对分支、路径和文件名。')+retained;
	if(f.error){
		const error=f.error+(f.error.includes('HTTP 404')?tr('，请核对来源地址'):'');
		return (f.attempt?localTime(f.attempt)+' · ':'')+error+(english&&/[.!?]$/.test(error)?' ':tr('。'))+retained;
	}
	return '';
}

function subscriptions(run, call, hostURL, mode, hostFile, importHosts, toggle, limits) {
	const interval=el('select',{'aria-label':tr('更新周期')},Array.from({length:14},(_,i)=>opt(String(i+1),dayCount(i+1))));
	const keep=el('select',{},[opt('fresh',tr('仅使用订阅')),opt('keep',tr('合并本地规则'))]);
	const manual=el('details',{class:'ax-sub'},[el('summary',{},[txt(tr('手动导入'))]),row(tr('规则文件'),hostFile),row(tr('规则 URL'),hostURL),row(tr('写入策略'),mode),importHosts,help(tr('文件和地址二选一。「仅检查」不写入规则。'))]);
	const inputs=el('textarea',{rows:1,placeholder:tr('粘贴 HTTPS 地址，可一次粘贴多行'),'aria-label':tr('新增订阅源'),autocomplete:'off',spellcheck:'false',class:'ax-urls'});
	const current=el('div',{class:'ax-sources'}), status=help(''), sources=help(''), failure=help('');
	failure.classList.add('ax-error');
	const heading=el('strong'), meta=help('');
	let active=false,lastPlan,initialDays,rows=[],edited=false,savedRules='',totalRules=0;
	const rules=el('textarea',{rows:5,placeholder:'ads.example.org\n!news.example.org','aria-label':tr('自定义屏蔽与放行'),spellcheck:'false'});
	const changedRules=()=>!editor.hidden&&rules.value!==savedRules;
	const customize=run(tr('自定义规则'),async()=>{
		if(!editor.hidden){rules.focus();return tr('编辑后点“保存规则”');}
		const r=await call('hosts-custom');
		savedRules=rules.value=r.rules||'';
		editor.hidden=false;
		rules.focus();
		return tr('自定义规则优先于订阅和手动导入');
	});
	const saveRules=run(tr('保存规则'),async()=>{
		if(!changedRules())return tr('规则未变');
		if(new TextEncoder().encode(rules.value).length>65536)throw Error(tr('自定义规则超过 64 KiB'));
		if(!rules.value.trim()&&savedRules&&!window.confirm(tr('删除所有自定义规则？原本放行的域名将重新按订阅和导入表处理。')))return tr('已取消');
		editor.inert=true;
		try{
			const r=await call('hosts-save',{payload:new Blob([JSON.stringify(rules.value)],{type:'application/json'})});
			editor.hidden=true;
			return tr('已保存 · 当前屏蔽 ')+fmt(r.hosts.Count)+tr(' 个域名',r.hosts.Count);
		}finally{editor.inert=false;}
	},true);
	const cancelRules=run(tr('取消编辑'),async()=>{editor.hidden=true;return tr('已取消');});
	const editor=el('div',{},[help(tr('每行一个域名。直接填写可屏蔽，前面加 ! 可放行。仅匹配该域名。')),rules,buttons(saveRules,cancelRules)]);
	editor.hidden=true;
	const clear=run(tr('清空规则'),async()=>{
		if(edited||changedRules())throw Error(tr('请先保存或撤销编辑'));
		if(!window.confirm(tr('确认清空 ')+fmt(totalRules)+tr(' 条屏蔽规则和所有自定义例外？',totalRules)+(active?tr('订阅地址保留，下次更新只使用订阅。如需一直清空，请先移除全部订阅。'):tr('此操作无法撤销。'))))return tr('已取消');
		await call('hosts-clear');
		editor.hidden=true;
		return active?tr('旧表已清空，订阅地址保留'):tr('已清空，当前没有屏蔽规则');
	});
	const retained=()=>rows.flatMap((r,i)=>r.removed?[]:[i]);
	const changed=r=>!r.editor.hidden&&r.editor.value.trim()!==(r.url||'');
	function count(){
		const ids=retained(),selected=ids.filter(i=>rows[i].check.checked).length;
		sources.textContent=selected+tr(' 个启用 / ')+ids.length+tr(' 个来源',ids.length)+(rows.length>ids.length?tr(' · 移除 ')+(rows.length-ids.length)+tr(' 个，保存后生效'):'');
		sources.hidden=!active;
		edited=!!(inputs.value.trim()||rows.some(r=>r.removed||changed(r)||r.check.checked!==r.original)||interval.value!==initialDays);
		const removingAll=active&&!ids.length&&!inputs.value.trim();
		save.textContent=removingAll?tr('确认移除全部订阅'):inputs.value.trim()?tr('保存订阅'):tr('保存更改');
		if(removingAll)sources.textContent=tr('尚未保存。确认移除后停止自动更新，保留现有过滤规则。');
		save.hidden=!edited;
		now.hidden=!active||edited;
	}
	onEnter(inputs,()=>save.click());
	inputs.addEventListener('input',count);
	interval.addEventListener('change',count);
	keep.addEventListener('change',count);
	current.addEventListener('change',count);
	const save=run(tr('保存更改'),async()=>{
		const ids=retained();
		if(!ids.length&&!inputs.value.trim()&&active)return stopAll();
		const retain=ids.filter(i=>!changed(rows[i])),replaced=ids.filter(i=>changed(rows[i]));
		const urls=[],seen=retain.map(i=>rows[i].url);
		for(const i of replaced){
			const parsed=parseFeedPaste(rows[i].editor.value,seen,limits.Sources);
			if(parsed.duplicates||parsed.urls.length!==1)throw Error(tr('来源 ')+(i+1)+tr(' 需要一个不重复的 HTTPS 地址'));
			urls.push(parsed.urls[0]);seen.push(parsed.urls[0]);
		}
		// Private links stay on the router. The server checks those before
		// counting the final 64 slots and never re-enables a paused duplicate.
		const added=parseFeedPaste(inputs.value,seen,limits.Sources*2);
		const total=ids.length+added.urls.length;
		if(!total)throw Error(tr('请先粘贴 HTTPS 地址'));
		if(!added.urls.length&&!replaced.length&&ids.length===rows.length&&interval.value===initialDays&&rows.every(r=>r.check.checked===r.original)){
			inputs.value='';count();
			return added.duplicates?tr('忽略 ')+added.duplicates+tr(' 个重复地址，订阅未变',added.duplicates):tr('订阅未变');
		}
		urls.push(...added.urls);
		const disabled=retain.concat(replaced).map(i=>!rows[i].check.checked).concat(added.urls.map(()=>false));
		if(disabled.every(Boolean)) throw Error(tr('请至少启用一个来源，或停用整个过滤服务'));
		if(ids.length<rows.length && !window.confirm(tr('移除选定的 ')+(rows.length-ids.length)+tr(' 个订阅源？'))) return tr('已取消');
		if(!active && totalRules && keep.value==='fresh' && !window.confirm(tr('首次更新成功后，订阅将替换旧表。自定义规则保留。继续？'))) return tr('已取消');
		const edit={Days:Number(interval.value),URLs:urls,Keep:keep.value==='keep',Retain:retain,Replaced:replaced.length,Disabled:disabled,Deduplicate:true};
		content.inert=true;
		let reply;
		try{reply=await call('feeds-save',{payload:new Blob([JSON.stringify(edit)],{type:'application/json'})});}
		finally{content.inert=false;}
		const skipped=added.duplicates+Math.max(0,total-(reply.feeds.sources?.length||total));
		inputs.value='';
		lastPlan=null;
		edited=false;
		return tr('已保存')+(skipped?tr(' · 忽略 ')+skipped+tr(' 个重复地址',skipped):'')+(reply.feeds.paused?tr(' · 过滤已停用'):reply.feeds.queued?tr(' · 等待更新'):'');
	},true);
	const now=run(tr('立即更新'),async()=>{
		if(edited) throw Error(tr('请先保存更改'));
		await call('feeds-now');
		return tr('已排队，更新后自动刷新');
	});
	async function stopAll(){
		if(!window.confirm(tr('删除全部订阅源并切回手动导入？当前规则将保留。'))) return tr('已取消');
		content.inert=true;
		try{await call('feeds-stop');}finally{content.inert=false;}
		inputs.value='';
		edited=false;
		return tr('订阅已移除，现有规则保留，可手动导入或新建订阅');
	}
	const stop=run(tr('移除全部订阅'),stopAll);
	const base=row(tr('合并策略'),keep);
	const panel=el('details',{class:'ax-sub'},[
		el('summary',{},[txt(tr('更新设置'))]),row(tr('更新周期'),interval),base,
		help(tr('最多 ')+limits.Sources+tr(' 个来源。跳过无效的新来源。已生效的来源更新失败时保留旧表。')),buttons(stop)
	]);
	const content=el('div',{},[heading,meta,buttons(customize,toggle,clear),editor,status,failure,buttons(inputs,save,now),
		help(tr('粘贴多个地址，回车保存。重复链接自动跳过，域名合并去重。')),manual,sources,current,panel]);
	function renderRow(f,host,i){
		const check=el('input',{type:'checkbox','aria-label':tr('启用来源 ')+(i+1)});
		check.checked=!f.disabled?.[i];
		const record=f.records?.[i],n=f.counts?.[i];
		const label=el('strong',{},[txt(host)]);
		const badge=el('span',{class:'ax-badge'});
		const info=help([n?fmt(n)+tr(' 条',n):tr('尚无成功记录'),record?.Bytes&&n>=record.Added?tr('合并新增 ')+fmt(record.Added)+tr(' 条 · 重复 ')+fmt(n-record.Added)+tr(' 条',n-record.Added):'',record?.Bytes?(record.Bytes/1048576).toFixed(2)+' MiB':'',
			record?.Updated||n&&!f.disabled?.[i]&&f.last?tr('上次成功 ')+localTime(record?.Updated||f.last):''].filter(Boolean).join(' · '));
		const detail=el('div',{class:'ax-feed'});
		const remove=el('button',{type:'button'},[txt(tr('移除'))]);
		const reveal=el('button',{type:'button'},[txt(tr('查看地址'))]);
		const edit=el('button',{type:'button'},[txt(tr('编辑地址'))]);
		const editor=input('text',tr('粘贴新的 HTTPS 地址'));
		editor.hidden=true;
		editor.setAttribute('aria-label',tr('来源 ')+(i+1)+tr(' 的新地址'));
		editor.autocomplete='off';
		editor.spellcheck=false;
		editor.addEventListener('input',count);
		const item={check,detail,editor,removed:false,original:check.checked};
		edit.onclick=()=>{
			editor.hidden=!editor.hidden;

			editor.value=editor.hidden?'':item.url||'';
			if(!editor.hidden){editor.focus();editor.select();edit.textContent=tr('取消编辑');}
			else edit.textContent=tr('编辑地址');
			count();
		};
		const paint=()=>{
			const reason=f.error?f.issues?.[i]:f.records?.[i]?.Problem;
			const failed=!f.disabled?.[i]&&!f.busy&&!f.queued&&((f.failedIndex??f.failed)===i+1||!!reason);
			if(failed&&reason)info.textContent=reason;
			info.hidden=!!(failed&&reason?.includes('HTTP 404'));
			badge.textContent=item.removed?tr('移除未保存'):!check.checked?tr('暂停'):f.disabled?.[i]?tr('待启用'):failed?(reason?.includes('HTTP 404')?tr('未找到文件 · 404'):tr('失败')):f.paused?tr('过滤已停用'):
				f.busy?(f.current===i+1?tr('下载中'):f.current>i+1?tr('已检查'):f.current?tr('等待中'):tr('处理中')):f.queued?tr('已排队'):f.error?tr('沿用旧表'):f.last?tr('正常'):tr('待更新');
			badge.className='ax-badge'+(failed&&check.checked?' ax-bad':!check.checked||item.removed?' ax-muted':'');
		};
		item.refresh=next=>{f=next;paint();};
		check.addEventListener('change',paint);
		remove.onclick=()=>{
			item.removed=!item.removed;
			check.disabled=edit.disabled=editor.disabled=item.removed;
			remove.textContent=item.removed?tr('撤销'):tr('移除');
			paint();count();
		};
		reveal.onclick=async()=>{
			reveal.disabled=true;
			try {
				const data=item.url?{link:item.url}:await call('feeds-links',{index:i});
				const field=input('text','');
				field.value=data.link;
				field.readOnly=true;
				const close=el('button',{type:'button',class:'cbi-button'},[txt(tr('关闭'))]);
				close.onclick=()=>{field.value='';ui.hideModal();};
				ui.showModal(tr('订阅地址'),[field,buttons(close)]);
				field.select();
				window.setTimeout(()=>{field.value='';},30000);
			}catch(e){failure.hidden=false;failure.textContent=e.message;}
			finally{reveal.disabled=false;}
		};
		item.link=url=>{
			if(!url)return;
			if(!editor.hidden&&!editor.value)editor.value=url;
			item.url=url;
			label.textContent=url.split('/').pop().replace(/\.(txt|list|conf|hosts)$/i,'').replaceAll('_',' ');
			label.title=url;
		};
		paint();
		detail.append(el('div',{class:'ax-feed-top'},[
			el('label',{},[check,txt((i+1)+'. '),label]),badge,reveal,edit,remove]),editor,info);
		return item;
	}
	function update(f,h){
		active=!!f.enabled;
		totalRules=h.Count||0;
		clear.hidden=!h.Enabled&&!totalRules&&!f.paused;
		clear.disabled=!!f.busy;
		customize.disabled=!h.Enabled&&!!(totalRules||f.paused);
		const key=JSON.stringify([active,f.days,f.version,f.sources,f.issues,f.error]);
		if(key!==lastPlan){
			lastPlan=key;
			edited=false;
			initialDays=interval.value=String(f.days || 1);
			panel.open=false;
			rows=(f.sources||[]).map((host,i)=>renderRow(f,host,i));
			current.replaceChildren(...rows.map(r=>r.detail));
			if(rows.length && L.env.dispatchpath?.at(-1)==='hosts'){
				call('feeds-links').then(data=>{
					if(key===lastPlan && data.version===f.version){
						rows.forEach((r,i)=>r.link(data.links[i]));
					}
				}).catch(()=>{ /* Keep the explicit reveal button available. */ });
			}
			count();
		}else rows.forEach((r,i)=>r.refresh(f,i));
		base.hidden=active||!h.Count;
		stop.hidden=status.hidden=current.hidden=!active;
		count();
		now.disabled=!!(f.paused||f.busy||f.queued);
		const duplicates=f.last?(f.records||[]).reduce((sum,r,i)=>sum+(!f.disabled?.[i]&&!r?.Problem&&r?.Bytes&&f.counts?.[i]>=r.Added?f.counts[i]-r.Added:0),0):0;
		heading.textContent=(h.Enabled?tr('过滤中'):tr('未启用'))+' · '+fmt(h.Count||0)+tr(' 条',h.Count||0)+(duplicates?tr(' · 合并重复域名 ')+fmt(duplicates)+tr(' 条',duplicates):'');
		meta.textContent=active?(f.fixed?tr('本地规则与订阅合并。清空规则会移除本地表，保留订阅地址。'):tr('订阅更新会保留自定义规则。')):h.Count?tr('当前是本地规则，已停止自动更新。停用可保留，清空会删除。'):tr('无订阅，可直接自定义或粘贴订阅地址。');
		failure.textContent=feedIssue(f,h);
		failure.hidden=!failure.textContent;
		const next=f.paused?tr('已暂停'):f.busy?tr('更新中'):f.queued?tr('已排队'):!f.next||f.next*1000<=Date.now()?tr('待更新'):(f.error?tr('重试 '):tr('下次 '))+localTime(f.next);
		status.textContent=[feedSummary(f),f.last?tr('上次更新 ')+localTime(f.last):'',next].filter(Boolean).join(' · ');
	}
	return {content,update,dirty:()=>edited||changedRules()};
}

return view.extend({
	handleSave:null,handleSaveApply:null,handleReset:null,
	async load() {
		if (/^en(?:-|$)/i.test(document.documentElement.lang)) {
			english=await L.require('axenglish').catch(()=>null);
			if(english) locale='en-US';
		}
		if(['access','settings'].includes(L.env.dispatchpath?.at(-1)))
			return Promise.all([action('status'),uci.load('network')]);
		if(['drive','proxy','hosts','timer'].includes(L.env.dispatchpath?.at(-1)))
			return Promise.all([action('status')]);
		return Promise.all([action('status'),uci.load('wireless').catch(()=>{}),networkSnapshot(),uci.load('network'),
			L.env.dispatchpath?.at(-1)==='links'?uci.load('firewall').catch(()=>{}):null]);
	},
	render([initial,,snapshot]) {
		const section=L.env.dispatchpath?.at(-1);
		let state = initial;
		const result = el('p',{'role':'status','aria-live':'polite',class:'ax-result'});
		const summary = el('div',{class:'ax-summary'});

		const nodeFile = input('file',''), hostFile = input('file','');
		const nodeURL = input('password','HTTPS URL'), hostURL = input('password','HTTPS URL');
		const mode = el('select',{},[opt('merge',tr('合并去重')),opt('replace',tr('整表替换'))]);
		const controls = [];
		const reads=statusReads();
		let busy=false;
		function message(s,bad=false) {
			result.textContent=s;
			result.classList.toggle('ax-error',bad);
		}
		function run(label,work,primary=false) {
			const button=el('button',{type:'button',class:'cbi-button '+(primary?'cbi-button-apply':'cbi-button-action')},[txt(label)]);
			controls.push(button);
			button.addEventListener('click',async()=>{
				if (busy) return;
				busy=true;
				reads.cancel();
				controls.forEach(b=>b.disabled=true);
				button.classList.add('spinning');
				message(button.textContent+'…'+(label===tr('导入规则')?tr(' 大表重载期间 DNS 可能短暂停顿。'):''));
				try { message(await work() || tr('已完成')); }
				catch(e) { message(e.message,true); }
				finally {
					busy=false;
					button.classList.remove('spinning');
					controls.forEach(b=>b.disabled=false);
					refresh();
					if(key==='hosts'){checks=0;scheduleFeedCheck();}
				}
			});
			return button;
		}
		const call=async(op,args)=>{
			if(op!=='status' && !state.revision) throw Error(tr('配置版本未知，刷新状态后重试'));
			const data=await action(op,{...args,revision:state.revision || ''});
			if (data.hosts) state=data;
			if (data.error) throw Error(data.error);
			return data;
		};
		function upload(file,link,max) {
			const payload=file.files?.[0],url=link.value.trim();
			if (!!payload===!!url) throw Error(tr('文件与 URL 需二选一'));
			if (payload && !payload.size)throw Error(tr('文件为空'));
			if (payload && payload.size > max*1048576)throw Error(tr('文件超过 ')+(max<1?max*1024+' KiB':max+' MiB'));
			if (url && !/^https:\/\//i.test(url)) throw Error(tr('仅接受 HTTPS URL'));
			return url?{url}:{payload};
		}
		const importNodes=run(tr('导入节点'),async()=>{
			const args=upload(nodeFile,nodeURL,1);
			if(state.subscription?.days && !window.confirm(tr('已开启定时刷新，下次刷新将覆盖本次导入。继续？'))) return tr('已取消');
			const r=await call('import',args);
			nodeFile.value=nodeURL.value='';
			return tr('导入 ')+r.nodes.length+tr(' 个节点 · 跳过 ',r.nodes.length)+r.skipped+tr(' 个')+(r.enabled?tr(' · 新配置已应用'):tr(' · 代理未启用'));
		});

		const policy=el('select',{'aria-label':tr('出口策略')},[opt('auto',tr('自动优选')),opt('manual',tr('手动优先级')),opt('fixed',tr('固定节点'))]);
		const editor=priorityEditor(showSelection);
		const fixed=el('select',{'aria-label':tr('固定节点')});
		const fixedRow=row(tr('固定节点'),fixed);
		const selectionHint=help(''), recent=help('');
		const every=input('number','4');
		const unit=el('select',{},[opt('1',tr('分钟')),opt('60',tr('小时'))]);
		const threshold=input('number','350');
		const from=input('time',''),to=input('time','');
		const target=el('select',{},[opt('cloudflare','Cloudflare'),opt('gstatic','Google')]);
		const timing=el('select',{},[opt('adaptive',tr('定时 + 多目标失败复检')),opt('scheduled',tr('仅定时'))]);
		const schedule=el('details',{class:'ax-sub'},[
			el('summary',{},[txt(tr('健康检查 · HTTPS 204'))]),
			row(tr('探测间隔'),el('div',{style:'display:flex;gap:6px'},[every,unit])),
			row(tr('耗时阈值 (ms)'),threshold),row(tr('窗口起始'),from),row(tr('窗口结束'),to),row(tr('探测目标'),target),
			row(tr('触发策略'),timing),
			help(tr('1 分钟内至少 3 个不同目标 IP 异常才复检。先验证当前出口，正常就停止。复检间隔 5–30 分钟。')),
			help(tr('耗时含代理建连、TLS 握手和 HTTPS 响应。超过阈值仍可用，5 秒超时。')),
			help(tr('间隔 5 分钟–72 小时，默认 4 小时。阈值 50–4,500 ms。UTC+8，起止相同为全天。')),
			help(tr('当前出口失败时换另一个目标复核。两次失败且有可用备用节点才切换，恢复后不自动切回。窗口仅限定时检查。'))
		]);
		let lastPlan,manualReady=false,fixedReady=false;
		function showSelection(){
			const auto=policy.value==='auto', pin=policy.value==='fixed', names=state.nodes||[], w=state.watch, p=w.plan;
			editor.panel.hidden=auto||pin;
			fixedRow.hidden=!pin;
			if(pin&&!fixedReady){
				fixed.replaceChildren(...names.map((n,j)=>opt(String(j),n)));
				fixed.value=String(p.Order[w.active]??p.Order[0]);
				fixedReady=true;
			}
			if(!auto&&!pin&&!manualReady){
				editor.reset(names,w);
				manualReady=true;
			}
			schedule.hidden=pin||(auto?names.length<2:editor.get().Order.length<2);
			selectionHint.textContent=auto?autoHint(names.length,state.limits.Probes,p.Auto?w.last:null)
				:pin?tr('单节点运行，不发起探测。')
				:tr('可留空。上下移动或清空备用项后点应用。只留一个节点时不探测，多个时仅故障切换。');
		}
		policy.addEventListener('change',showSelection);
		const enable=run(tr('应用并启用'),async()=>{
			const auto=policy.value==='auto', w=state.watch;
			const {Order:order,Ranks}=auto?{Order:[]}:policy.value==='fixed'?{Order:[Number(fixed.value)]}:editor.get();
			if (!auto && (!order.length || new Set(order).size!==order.length)) throw Error(tr('需配置 1–5 个互不重复的节点'));
			if (!auto && state.running && !order.includes(w.plan.Order[w.active]) &&
				!window.confirm(tr('当前出口不在新列表中，应用后将更换出口。继续？')))return tr('已取消');
			const minutes=Number(every.value)*Number(unit.value), budget=Number(threshold.value);
			if (!Number.isInteger(minutes)||minutes<5||minutes>4320||!Number.isInteger(budget)||budget<50||budget>4500||!from.value||!to.value)
				throw Error(tr('探测间隔、时间窗口或阈值无效'));
			await call('on',{...(state.running&&w.active>=0?{index:w.plan.Order[w.active]}:{}),plan:JSON.stringify({Auto:auto,Order:order,Ranks,Minutes:minutes,MaxMS:budget,From:from.value,To:to.value,Target:target.value,TimedOnly:timing.value==='scheduled'})});
			return state.paused?tr('已保存，等待定时开启'):state.starting?tr('已保存，等待网络就绪'):tr('代理已启用，出口切换仅影响新连接');
		},true);
		const probe=run(tr('立即探测'),async()=>{
			const r=await call('probe');
			return r.watch.last.Choice<0?tr('本轮探测全部失败，维持当前出口'):tr('探测完成，已按生效策略选择出口');
		});
		function updateNodes(names){
			const w=state.watch || {}, p=w.plan;
			nodePanel.hidden=!names.length;
			probe.hidden=!state.running||!p||p.Order.length<2;
			enable.textContent=state.enabled?tr('应用配置'):tr('应用并启用');
			if(!p || !names.length){
				hint(proxy,state.invalid?tr('配置损坏'):tr('未配置'));
				lastPlan=null;
				return;
			}
			const key=JSON.stringify([names,p]);
			if (key!==lastPlan){
				lastPlan=key;
				manualReady=fixedReady=false;
				policy.value=p.Auto?'auto':p.Order.length===1&&!p.Ranks?.length?'fixed':'manual';
				unit.value=p.Minutes%60===0?'60':'1';every.value=p.Minutes/Number(unit.value);threshold.value=p.MaxMS;from.value=p.From;to.value=p.To;target.value=p.Target;
				timing.value=p.TimedOnly?'scheduled':'adaptive';
			}
			showSelection();
			const selected=names[p.Order[w.active]];
			const active=selected?(p.Auto?tr('自动'):priority(p,w.active))+' · '+selected:tr('出口状态待确认');
			hint(proxy,state.running?active:names.length+tr(' 个节点',names.length));
			const sample=w.last;
			recent.textContent=sample?.When ? new Date(sample.When*1000).toLocaleString(locale,{timeZone:'Asia/Shanghai'})+'  '+sample.Reason+'  '+sample.Delay.map((v,i)=>{
				const label=p.Auto?names[p.Order[sample.Slots[i]]]:priority(p,i);
				return label+' '+(v<0?tr('未测'):v===0?tr('失败'):v+' ms');
			}).join('  /  ')+(sample.Choice<0?tr(' · 本轮失败，出口不变'):''):'';
		}
		const nodePanel=el('div',{},[row(tr('出口策略'),policy),editor.panel,fixedRow,selectionHint,schedule]);
		schedule.append(recent);

		const liveProxy=el('strong',{'aria-live':'polite'});
		const power=run(tr('开启代理'),async()=>{
			await call('on');
			return proxyStatus(state)+tr('，已使用保存的设置');
		},true);
		const startup=el('select',{'aria-label':tr('开机策略')},[opt('last',tr('记住上次开关')),opt('auto',tr('自动开启')),opt('manual',tr('不开启'))]);
		let savedStartup;
		const saveStartup=run(tr('保存开机策略'),async()=>{
			await call('proxy-startup',{plan:startup.value});
			return tr('已保存，下次开机生效');
		});
		startup.addEventListener('change',()=>{saveStartup.hidden=startup.value===savedStartup;});
		const startupPanel=el('details',{class:'ax-sub'},[
			el('summary',{},[txt(tr('开机设置'))]),row(tr('开机策略'),startup),buttons(saveStartup),
			help(tr('开启前检查上游、DNS 和时间，仍遵守定时设置。选择自动开启后，手动关闭只持续到下次开机。'))
		]);
		const disable=run(tr('关闭代理'),async()=>{
			if(state.invalid && !window.confirm(tr('检测到配置损坏。停用代理并隔离当前配置？上次备份保留。'))) return tr('已取消');
			await call('off');
			return state.startup==='auto'?tr('已关闭，当前直连，下次开机自动开启'):tr('代理已关闭，流量直连');
		});
		const restore=run(tr('回滚配置'),async()=>{await call('restore');return tr('已恢复上次代理配置');});

		const strategies = {cn:tr('CN 直连 · 其余代理'),global:tr('全局代理'),imported:tr('订阅规则'),custom:tr('自定义')};
		const routeMode=el('select',{},Object.entries(strategies).map(([id,title])=>opt(id,title)));
		const preview=el('textarea',{rows:5,wrap:'off',spellcheck:'false','aria-label':tr('分流策略'),style:'width:100%;box-sizing:border-box;font-family:monospace;resize:vertical'});
		const fileRules=input('file',''),urlRules=input('password','HTTPS URL');
		const tips=help('');
		const customFields=el('div',{},[row(tr('规则文件'),fileRules),row(tr('规则 URL'),urlRules),
			help(tr('Clash rules 或逐行分流规则，最多 128 KiB、2,047 条。文件或 URL 优先。DNS 上游表不能用于代理分流。'))]);
		const copyRules=el('button',{class:'cbi-button cbi-button-action',type:'button'},[txt(tr('复制为自定义'))]);
		const showRules=()=>{
			const r=state.routes || {};
			const mode=routeMode.value,custom=mode==='custom';
			const lines={cn:state.defaults,global:['MATCH,PROXY'],imported:r.Imported,custom:r.Custom || state.defaults};
			preview.value=(lines[mode] || []).join('\n');
			preview.readOnly=!custom;
			customFields.hidden=!custom;
			copyRules.hidden=custom;
			tips.textContent=mode==='imported'
				?tr('有效 ')+(r.Imported || []).length+tr(' 条（含 MATCH） · 映射 ')+(r.Mapped || 0)+tr(' 条 · 跳过 ')+(r.Skipped || 0)+tr(' 条。节点组按兼容规则映射，不加载远端规则集。')
				:mode==='cn'?tr('国内域名和 IP 直连，其余走代理。网盘和视频共用地址时尝试识别域名。开启直连 DoH 后，部分软件下载优先查找国内节点。')
				:mode==='global'?tr('公网流量统一走代理，LAN 和管理地址除外。')
				:tr('按序匹配 DIRECT、PROXY 或 REJECT。默认兜底 MATCH,PROXY。');
		};
		routeMode.addEventListener('change',showRules);
		copyRules.addEventListener('click',()=>{
			const text=preview.value;
			routeMode.value='custom';
			showRules();
			preview.value=text;
			fileRules.value=urlRules.value='';
			preview.focus();
		});
		const saveRules=run(tr('应用策略'),async()=>{
			const id=routeMode.value;
			if (!state.nodes?.length) throw Error(tr('尚未导入节点'));
			const r=state.routes || {};
			if (id==='imported' && !r.Imported?.length) throw Error(tr('订阅无可用规则'));
			if (id==='imported' && (r.Skipped || r.Mapped) && !window.confirm(tips.textContent+tr(' 应用预览中的规则？'))) return tr('已取消');
			let args={};
			if (id==='custom'){
				if (fileRules.files?.[0] || urlRules.value.trim()) args=upload(fileRules,urlRules,0.125);
				else args.payload=new Blob([preview.value],{type:'text/plain'});
			}
			await call('route-'+id,args);
			fileRules.value=urlRules.value='';
			showRules();
			return tr('分流策略已保存')+(state.enabled?'':tr(' · 代理启用后生效'));
		},true);
		const directDNS=input('text',''),proxyDNS=input('text','');
		const directMode=el('select',{},[opt('plain',tr('普通 DNS')),opt('https',tr('加密 DNS（DoH）'))]);
		const dnsTitle=el('summary');
		const dnsFields=()=>({Direct:directDNS.value.trim(),Proxy:proxyDNS.value.trim(),DirectHTTPS:directMode.value==='https'});
		const dnsHints=()=>{
			const defaults=state.dnsDefaults||{};
			directDNS.placeholder=(directMode.value==='https'?defaults.DirectHTTPS:defaults.Direct)||'';
			proxyDNS.placeholder=defaults.Proxy||'';
		};
		directMode.addEventListener('change',dnsHints);
		const resetDNS=el('button',{type:'button',class:'cbi-button cbi-button-action'},[txt(tr('填入默认值'))]);
		resetDNS.onclick=()=>{
			directMode.value='plain';
			directDNS.value=proxyDNS.value='';
			dnsHints();
		};
		const saveDNS=run(tr('保存 DNS'),async()=>{
			const values=dnsFields();
			if(JSON.stringify(values)===lastDNS)return tr('DNS 设置未变');
			if(state.running&&!window.confirm(tr('应用 DNS 会短暂重连代理。继续？')))return tr('已取消');
			await call('dns-save',{plan:JSON.stringify(values)});
			lastDNS=null;
			return state.running?tr('DNS 设置已生效'):tr('已保存，代理开启后生效');
		},true);
		const dnsPanel=el('details',{class:'ax-sub'},[dnsTitle,
			row(tr('直连解析'),directMode),row(tr('直连 DNS'),directDNS),row(tr('代理 DNS · DoH'),proxyDNS),
			help(tr('每组填 1–2 个公网 IPv4，用空格分隔。留空使用默认值。加密 DNS 需支持 IP 证书和 /dns-query。')),
			help(tr('直连 DNS 用于代理节点和直连的 CN 域名集。内置 CN 模式下，直连 DoH 也用于部分软件下载域名。')),
			buttons(saveDNS,resetDNS,el('a',{href:L.url('admin/network/dns')},[txt(tr('系统 DNS（代理关闭时）'))]))
		]);
		let lastRoutes,lastDNS;
		function updateRules(){
			const r=state.routes || {};
			const key=JSON.stringify(r);
			if(key!==lastRoutes){
				lastRoutes=key;
				routeMode.value=r.Mode || 'cn';
				showRules();
			}
			saveRules.disabled=!state.nodes?.length;
			const dns=state.dns||{};
			const saved=JSON.stringify({Direct:dns.Direct||'',Proxy:dns.Proxy||'',DirectHTTPS:!!dns.DirectHTTPS});
			if(saved!==lastDNS){
				lastDNS=saved;
				directDNS.value=dns.Direct||'';
				proxyDNS.value=dns.Proxy||'';
				directMode.value=dns.DirectHTTPS?'https':'plain';
				dnsHints();
			}
			saveDNS.disabled=!state.nodes?.length;
			dnsTitle.textContent=tr('DNS 设置 · ')+(!state.running?tr('当前使用系统 DNS'):dns.DirectHTTPS?tr('直连和代理均加密'):tr('直连普通 · 代理加密'));
		}
		const rulesPanel=box(tr('分流策略与 DNS'),row(tr('策略模式'),routeMode),tips,preview,customFields,
			buttons(saveRules,copyRules),dnsPanel);

		const checkHosts=run(tr('仅检查'),async()=>{
			const args=upload(hostFile,hostURL,32);
			const r=await call('hosts-check',args);
			const s=r.stats;
			return tr('检查完成 · 去重后 ')+fmt(s.Total)+tr(' 条 · 重复 ')+fmt(s.Duplicates)+tr(' · 忽略 ')+fmt(s.Ignored)+tr(' · 路由器处理 ')+(r.elapsed/1000).toFixed(2)+tr(' 秒 · 未写入');
		},true);
		const importHosts=run(tr('导入规则'),async()=>{
			if(lists.dirty())throw Error(tr('请先保存或撤销订阅和自定义规则的更改'));
			const args=upload(hostFile,hostURL,32);
			if(state.feeds?.enabled){
				const prompt=mode.value==='replace'?tr('替换当前表，订阅下次成功更新时将与本地文件合并。'):tr('将文件与当前表合并并固定为本地规则。以后订阅删掉的域名也会保留在本地表中。');
				if(!window.confirm(prompt+tr('保留订阅地址和自定义规则，并启用过滤。继续？')))return tr('已取消');
				args.plan='base';
			}else if (mode.value==='replace' && state.hosts?.Count && !window.confirm(tr('替换原导入表？自定义规则保留。'))) return tr('已取消');
			const r=await call(mode.value,args);
			hostFile.value=hostURL.value='';
			const s=r.stats;
			return tr('有效 ')+fmt(s.Raw)+tr(' · 重复 ')+fmt(s.Duplicates)+tr(' · 忽略 ')+fmt(s.Ignored)+tr(' · 生效 ')+fmt(s.Total)+tr(' 条',s.Total)+(s.Unchanged?tr(' · 规则未变'):'');
		},true);
		const toggle=run(tr('停用过滤'),async()=>{
			await call(state.hosts.Enabled?'hosts-off':'hosts-on');
			return state.hosts.Enabled?tr('Hosts 过滤已启用'):tr('过滤已停用，规则保留');
		});
		const check=run(tr('刷新状态'),async()=>{if(key==='hosts'&&lists.dirty())throw Error(tr('请先保存或撤销更改'));await call('status');if(key==='home'||key==='links'){snapshot=await networkSnapshot();lastRead=Date.now();}return tr('状态已刷新');});

		const slotsByService={};
		const hours=Object.entries({Hotspot:tr('下游 Wi-Fi'),Proxy:tr('透明代理'),Drive:tr('本地存储')}).map(([id,title])=>{
			const days=el('select',{},[
				opt('0',tr('不定时')),opt('127',tr('每天')),opt('31',tr('周一至周五')),opt('96',tr('周末')),
				...Array.from(english?tr('一二三四五六日').split(' '):tr('一二三四五六日'),(d,i)=>opt(String(1<<i),tr('每周')+d))
			]);
			const start=input('time',''),end=input('time','');
			const range=el('div',{class:'ax-range'},[el('label',{},[txt(tr('开启')),start]),txt(tr('至')),el('label',{},[txt(tr('关闭')),end])]);
			const detail=help(''),preview=help('');
			const show=()=>{
				range.hidden=days.value==='0';
				const saved=state.schedule?.[id];
				const dirty=Number(days.value)!==(saved?.Days||0)||(!range.hidden&&(start.value!==saved?.From||end.value!==saved?.To));
				preview.textContent=dirty||!range.hidden?hoursPreview(id,days.value,start.value,end.value):'';
				detail.hidden=dirty;
			};
			days.addEventListener('change',show);
			start.addEventListener('input',show);
			end.addEventListener('input',show);
			days.setAttribute('aria-label',title+tr('开放日期'));
			start.setAttribute('aria-label',title+tr('开启时间'));
			end.setAttribute('aria-label',title+tr('关闭时间'));
			slotsByService[id]={days,start,end,show,detail};
			return el('div',{class:'ax-row ax-hours'},[el('strong',{},[txt(title)]),el('div',{},[days,range,preview,detail])]);
		});
		let lastSchedule;
		const saveHours=run(tr('保存定时设置'),async()=>{
			const plan={};
			for(const [id,s] of Object.entries(slotsByService)){
				if(Number(s.days.value)&&(!s.start.value||!s.end.value))throw Error(tr('起止时间不完整'));
				plan[id]={Days:Number(s.days.value),From:s.start.value || '00:00',To:s.end.value || '00:00'};
			}
			const warnings=Object.keys(plan).filter(id=>plan[id].Days && (plan[id].Days!==127 || plan[id].From!==plan[id].To)).map(id=>outsideHours(id));
			if(warnings.length&&!window.confirm(tr('按所选时间开放服务？\n')+warnings.join('\n')))return tr('已取消');
			await call('schedule',{plan:JSON.stringify(plan)});
			return tr('已保存，1 分钟内生效');
		},true);
		const clockInfo=help('');
		const timers=box(tr('定时开关'),help(tr('例如每天 07:00 开启下游 Wi-Fi，23:00 关闭下游 Wi-Fi。选「不定时」就只按手动设置运行。')),
			...hours,clockInfo,buttons(saveHours));
		function showClock(data){
			const c=data.clock;
			clockInfo.textContent=!c?'':!c.valid?tr('设置异常，请核对后重新保存。'):
				tr('北京时间 ')+localTime(c.now)+(c.ready?'':tr(' · 等待校时'));
			for(const [id,s] of Object.entries(slotsByService)) s.detail.textContent=scheduleHint(id,data);
		}
		const driveInfo=help('');
		const driveLink=el('a',{href:'/drive'+driveLang(),target:'_blank',rel:'noopener noreferrer'},[txt(tr('本地存储'))]);
		const mount=run(tr('重新挂载'),async()=>{
			await call('drive-mount');
			return tr('已挂载，服务启动后点刷新状态');
		});
		const driveOn=run(tr('启用文件服务'),async()=>{
			const reply=await call('drive-on');
			const pass=input('text','');
			pass.readOnly=true;
			pass.value=reply.drivePassword;
			delete reply.drivePassword;
			const close=el('button',{class:'cbi-button cbi-button-apply',type:'button'},[txt(tr('已保存凭据'))]);
			close.onclick=()=>{pass.value='';ui.hideModal();};
			ui.showModal(tr('文件服务凭据'),[help(tr('账号 disk，初始密码仅显示一次。也可以在本地存储中自定密码。')),pass,buttons(close)]);
			return tr('服务已启用');
		},true);
		const driveOff=run(tr('停用文件服务'),async()=>{
			if(!window.confirm(tr('停用服务并清除凭据？现有传输将中断，文件保留。')))return tr('已取消');
			await call('drive-off');
			return tr('文件服务已停用');
		});
		const newKey=input('password',tr('1–128 个字符')),again=input('password',tr('再次输入新密码'));
		newKey.autocomplete=again.autocomplete='new-password';
		const savePassword=run(tr('设置访问密码'),async()=>{
			if(newKey.value!==again.value)throw Error(tr('两次密码不一致'));
			const v=newKey.value;
			if(!v||[...v].length>128)throw Error(tr('请输入 1–128 个字符'));
			await call('drive-password',{payload:new Blob([v],{type:'application/octet-stream'})});
			newKey.value=again.value='';
			return tr('密码已更新。请用 disk 和新密码重新登录本地存储。');
		},true);
		const passwordSettings=el('div',{},[row(tr('新密码'),newKey),row(tr('确认密码'),again),buttons(savePassword),
			help(tr('可用纯数字。仅修改本地存储密码。'))]);
		const disk=box(section==='settings'?tr('本地存储'):tr('文件访问'),driveInfo,help(tr('账号 disk · 仅下游 Wi-Fi 和 LAN 可访问')),passwordSettings,buttons(mount,driveOn,driveOff));
		const domain=input('text','tvr.lan');
		domain.maxLength=67;
		domain.autocapitalize='none';
		const addresses=el('div',{class:'ax-addresses'});
		const saveDomain=run(tr('保存域名'),async()=>{
			const name=domain.value.trim().toLowerCase().replace(/\.lan$/,'');
			if(!/^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(name))
				throw Error(tr('填写短名称或 .lan 域名，例如 tvr.lan。无需填写网址或路径。'));
			const reply=await call('local-domain',{plan:name+'.lan'});
			domain.value=reply.domain;
			return tr('路由器已确认解析。设备使用独立 DNS 或代理时，请用 IP 入口。');
		},true);
		const access=box(tr('访问地址'),addresses,row(tr('局域网域名'),domain),
			help(tr('自动补上 .lan。改名时 DNS 可能短暂停顿。')),buttons(saveDomain),
			help(tr('使用独立 DNS 或代理时，可选 IP 入口。')));
		const octet=el('input',{type:'number',min:0,max:255,step:1,inputmode:'numeric','aria-label':tr('网段第三段')});
		const rangeInfo=help('');
		const previewLAN=()=>{
			rangeInfo.textContent=octet.value!=='' && octet.validity.valid?
				tr('管理地址 192.168.')+octet.value+tr('.1 · 子网掩码 255.255.255.0'):tr('请填写 0 到 255 的整数');
		};
		octet.addEventListener('input',previewLAN);
		const changeLAN=run(tr('更改网段'),async()=>{
			const [live,interfaces,changes]=await Promise.all([uci.callLoad('network'),links(),uci.changes()]);
			const next=nextLAN(octet.value,interfaces);
			const original=state.lan+'/24', addr=live.lan?.ipaddr;
			if(live.lan?.proto!=='static'||live.lan?.device!=='br-lan'||String(addr)!==original||
				String(uci.get('network','lan','ipaddr'))!==original || Object.keys(changes).length)
				throw Error(tr('配置已变更或有待应用的设置，请先检查网络接口'));
			if(next===state.lan)return tr('网段未变');
			if(!window.confirm(tr('将断开当前连接。重新连接后，请在 ')+L.env.apply_rollback+tr(' 秒内打开 https://')+next+tr('/ 确认。继续？')))return tr('已取消');
			uci.set('network','lan','ipaddr',Array.isArray(addr)?[next+'/24']:next+'/24');
			await uci.save();
			ui.changes.apply(true);
			return tr('请重新连接，再访问 https://')+next+'/';
		});
		const subnet=box(tr('LAN 网段'),el('div',{class:'ax-subnet'},[txt('192.168.'),octet,txt('.1 / 24')]),
			rangeInfo,help(tr('更改后所有设备需重新获取地址。网段不能和上游网络重叠。')),
			buttons(changeLAN,el('a',{href:L.url('admin/network/network')},[txt(tr('网络接口'))])));
		let previousDomain,previousLAN;
		function updateExtras(){
			if(previousDomain!==state.domain || previousLAN!==state.lan){
				previousDomain=state.domain;
				previousLAN=state.lan;
				const match=state.lan?.match(/^192\.168\.(\d{1,3})\.1$/);
				const simple=match && ['access','settings'].includes(section) && String(uci.get('network','lan','ipaddr'))===state.lan+'/24';
				octet.disabled=!simple;
				changeLAN.hidden=!simple;
				octet.parentNode.hidden=!simple;
				hint(subnet,state.lan||tr('未就绪'));
				hint(settings,[state.domain,state.lan].filter(Boolean).join(' · '));
				if(simple){octet.value=match[1];previewLAN();}
				else rangeInfo.textContent=tr('当前地址请在「网络接口」中修改。');
				domain.value=state.domain||'';
				const link=(href,label)=>el('a',{href,target:'_blank',rel:'noopener noreferrer'},[txt(label)]);
				addresses.replaceChildren(...[[tr('管理后台'),'/','/'],[tr('本地存储'),'/drive',':8443/']].map(([label,path,suffix])=>{
					const href='https://'+state.domain+path,query=path==='/drive'?driveLang():'';
					return el('div',{class:'ax-actions'},[el('strong',{},[txt(label)]),
						...(state.domain?[link(href+query,href)]:[]),...(state.lan?[link('https://'+state.lan+suffix+query,tr('IP 入口'))]:[])]);
				}));
			}
			driveLink.href=(!state.lan||location.hostname===state.domain?'/drive':'https://'+state.lan+'/drive')+driveLang();
			showClock(state);
			const table=state.schedule || {}, key=JSON.stringify(table);
			if(key!==lastSchedule){
				lastSchedule=key;
				for(const [id,s] of Object.entries(slotsByService)){
					const rule=table[id] || {};
					s.days.value=String(rule.Days || 0);
					s.start.value=rule.Days?rule.From:'';
					s.end.value=rule.Days?rule.To:'';
					s.show();
				}
			}
			const d=state.drive || {};
			driveInfo.textContent=!d.mounted?(d.bound?tr('数据盘未就绪，可尝试重新挂载。'):tr('未找到已绑定的数据盘。请先核对独立分区。')):
				(d.running?tr('运行中'):!d.enabled?tr('已停用'):!d.matched?tr('数据卷已变化，需重新启用服务'):tr('等待开启'))+tr(' · 可用 ')+(d.free/1024).toFixed(1)+' GiB';
			mount.hidden=d.mounted||!d.bound;
			driveLink.hidden=!d.running;
			driveOn.hidden=!!d.enabled||!d.mounted;
			driveOn.disabled=d.free<1024;
			driveOff.hidden=!d.enabled;
			passwordSettings.hidden=!d.matched;
		}
		const outlet=el('strong',{'aria-live':'polite'});
		const broadcast=el('strong');
		const details=section==='proxy'?nodeDetails():null;
		function updateLink(){
			const v=networkText(snapshot,linkConfig(),state.clock);
			if(key==='links'){interfaces.update(snapshot,v,state.wired,state.wifiPortal);return;}
			network.live(v,qualityText(snapshot.aps,state.radio),state.powerMode||'auto',
				snapshot.aps.length===1?snapshot.aps[0].txpower:0);
			outlet.textContent=snapshot.route.link;
			outlet.title=[v.upstream,address(snapshot.route)].filter(Boolean).join(' · ');
			broadcast.textContent=v.downstream;
			broadcast.title=v.broadcast;
		}
		function refresh() {
			if(['home','settings','drive','timer','access'].includes(key))updateExtras();
			if(key==='proxy')updateRules();
			const h=state.hosts || {}, names=state.nodes || [];
			if(key==='home'||key==='links')updateLink();
			const card=(attrs,label,value)=>el(attrs.href?'a':'button',attrs,[el('small',{},[txt(label)]),value]);
			if(key==='home')summary.replaceChildren(card({type:'button',click:network.findNetwork},tr('上游网络'),outlet),
				card({type:'button',click:network.editHotspot},tr('下游 Wi-Fi'),broadcast),...[
				[tr('透明代理'),!state.hosts?tr('读取中'):proxyStatus(state)],
				[tr('Hosts 过滤'),!state.hosts?tr('读取中'):!h.Count?(state.feeds?.error?tr('来源异常 · 0 条'):state.feeds?.enabled?tr('待更新 · 0 条'):tr('未配置')):(h.Enabled?'':tr('停用 · '))+fmt(h.Count)+tr(' 条',h.Count)+(h.Enabled&&(state.feeds?.error||state.feeds?.last&&skippedFeeds(state.feeds))?tr(' · 来源异常'):'')]
			].map(([a,b],i)=>card({href:L.url('admin/services/'+(i?'hosts':'proxy'))},a,el('strong',{},[txt(b)]))));
			if(key==='proxy'){
				details.update(names,state.watch);
				liveProxy.textContent=proxyStatus(state);
				power.hidden=!names.length||state.enabled||state.running||state.invalid||state.dnsPending;
				if(savedStartup!==(state.startup||'last')){
					savedStartup=startup.value=state.startup||'last';
					saveStartup.hidden=true;
				}
				startupPanel.querySelector('summary').textContent=tr('开机设置 · ')+({last:tr('记住上次开关'),auto:tr('自动开启'),manual:tr('不开启')})[savedStartup];
				updateNodes(names);
				subscription.update(state.subscription||{},!names.length);
			}
			if(section==='hosts')lists.update(state.feeds || {},h);
			hint(rulesPanel,strategies[state.routes?.Mode] || strategies.cn);
			const f=state.feeds || {};
			if(filter)hint(filter,f.error?tr('更新失败'):f.paused?tr('更新暂停'):f.busy?tr('更新中'):f.enabled?(english&&f.days===1?'Daily':tr('周期 ')+dayCount(f.days)):h.Count?tr('手动'):tr('未配置'));
			const n=Object.values(state.schedule || {}).filter(s=>s.Days).length;
			hint(timers,state.clock?.valid===false?tr('请检查设置'):n?n+tr(' 项已定时'):tr('未设置定时'));
			hint(disk,state.drive?.running?tr('可用 ')+(state.drive.free/1024).toFixed(1)+' GiB':state.drive?.mounted?tr('未运行'):tr('未挂载'));
			disable.hidden=!state.invalid&&!state.enabled&&!state.running&&!state.dnsPending;
			enable.hidden=!names.length;
			restore.hidden=!state.backup;
			toggle.hidden=!h.Count&&!h.Enabled&&!f.paused;
			toggle.textContent=h.Enabled?tr('停用过滤'):tr('启用过滤');
		}

		const network=snapshot&&section!=='links'?wifi(run,call,async()=>{
			snapshot=await networkSnapshot();
			lastRead=Date.now();
		}):null;
		const interfaces=section==='links'?interfacePanel(run,call):null;
		const subscription=section==='proxy'?nodeSubscription(run,call):null;
		const once=el('details',{class:'ax-sub'},[
			el('summary',{},[txt(tr('单次导入'))]),row('Clash YAML',nodeFile),row(tr('单次 URL'),nodeURL),buttons(importNodes),
			help(tr('文件或 HTTPS 地址二选一，单次导入不保存 URL。'))
		]);
		const proxy=subscription&&box(tr('透明代理'),buttons(liveProxy,power,disable),details.panel,
			nodePanel,buttons(enable,probe,restore),startupPanel,
			help(tr('Clash YAML · proxies · ≤ 1 MiB · 最多 512 个节点')),subscription.panel,once,
			help(tr('LAN → 公网 IPv4 TCP/UDP。运行状态检查本机 DNS 与透明代理监听，出口可用性看节点探测。')));
		const lists=section==='hosts'?subscriptions(run,call,hostURL,mode,hostFile,buttons(checkHosts,importHosts),toggle,state.limits || {}):null;
		const filter=lists&&box(tr('屏蔽规则'),lists.content,
			help(tr('仅支持屏蔽型 Hosts 和纯域名。建议先用 20–30 万条，上限 ')+(english?fmt(state.limits.Hosts):state.limits.Hosts/10000)+tr(' 万条。单源及合并表各限 32 MiB。')));
		const login=el('a',{class:'ax-login',href:L.url('admin/system/admin')},[txt(tr('登录与访问')),el('span',{},[txt(tr('管理密码与 SSH　›'))])]);
		const settings=el('details',{class:'ax-box'},[el('summary',{},[el('strong',{},[txt(tr('局域网地址'))]),el('span',{class:'ax-value'})])]);
		if(section==='settings'){
			settings.append(el('div',{class:'ax-body'},[access,subnet]));
			access.open=true;
		}
		const pages={home:[network],links:interfaces?.panels,settings:[login,settings,disk],access:[access,subnet],drive:[disk],proxy:[proxy,rulesPanel],hosts:[filter],timer:[timers]};
		const key=Object.hasOwn(pages,section)?section:'home';
		const panels=pages[key];
		if(key!=='settings')panels[0].open=true;
		const titles={home:tr('概览'),settings:tr('访问设置'),links:tr('连接与接口'),access:tr('局域网地址'),drive:tr('本地存储'),hosts:tr('Hosts 过滤'),proxy:tr('透明代理与分流'),timer:tr('定时开关')};
		const page=el('div',{id:'axgate'},[
			el('style',{},[txt(`#axgate{width:auto;margin:0;--ax-line:#9aa6b3;--ax-blue:#153f72;--ax-fill:#e8ebef;--ax-panel:#fff;--ax-ink:#1b2936;--ax-dim:#475968;color:var(--ax-ink);font:14px/1.5 Tahoma,"Microsoft YaHei",sans-serif}
			:root[data-darkmode="false"] #axgate{color-scheme:light}
			:root[data-darkmode="true"] #axgate{color-scheme:dark;--ax-line:#597283;--ax-blue:#225c84;--ax-fill:#263742;--ax-panel:#182530;--ax-ink:#e3ebf0;--ax-dim:#b7cad5;--ax-ok:#84dfb6;--ax-alert:#ffa896;background:var(--ax-panel)}
			:root[data-darkmode="true"] #axgate .ax-result{background:#233d53;color:#cce9ff}
			:root[data-darkmode="true"] #axgate .ax-error{background:#482c28;color:#ffd4c9}
			#axgate .ax-title,#axgate .ax-box>summary,#axgate .ax-feed-top{display:flex;align-items:center;justify-content:space-between;gap:10px}
			#axgate .ax-login{display:flex;align-items:center;justify-content:space-between;gap:8px;border:1px solid var(--ax-line);background:var(--ax-fill);color:inherit;padding:6px 10px;text-decoration:none;font-weight:bold}
			#axgate .ax-login span{font-weight:400}
			#axgate .ax-port{display:grid;grid-template-columns:7rem minmax(0,1fr) minmax(0,2fr);gap:6px;padding:6px 0;border-bottom:1px solid var(--ax-line)}
			#axgate .ax-port span:last-child{color:var(--ax-dim)}
			@media(max-width:640px){#axgate .ax-port{grid-template-columns:6rem minmax(0,1fr)}#axgate .ax-port span:last-child{grid-column:2}#axgate .ax-port span:empty{display:none}}
			#axgate .ax-title{margin-bottom:7px;flex-wrap:wrap}
			#axgate .ax-addresses{overflow-wrap:anywhere}
			#axgate .ax-title h2{font:bold 17px/1.4 Tahoma,sans-serif;margin:0;padding:0;border:0;color:inherit}
			#axgate .ax-box{border:1px solid var(--ax-line);margin:7px 0;background:var(--ax-panel)}
			#axgate summary{cursor:pointer;list-style:none;padding:6px 10px;background:var(--ax-fill);line-height:1.5;overflow-wrap:anywhere}
			#axgate summary::-webkit-details-marker{display:none}
			#axgate :focus-visible{outline:2px solid #299adb;outline-offset:-2px}
			#axgate summary strong{flex-shrink:0}
			#axgate .ax-value{overflow:hidden;text-overflow:ellipsis;white-space:nowrap;margin-left:auto}
			#axgate summary:after{content:"+";font:bold 16px monospace;float:right}
			#axgate details[open]>summary:after{content:"−"}
			#axgate .ax-box[open]>summary{background:var(--ax-blue);color:white}
			#axgate .ax-body{padding:1px 9px 8px;overflow-wrap:anywhere}
			#axgate .ax-body>strong:first-child{display:block;margin-top:10px}
			#axgate .ax-sub{margin-top:7px;border:1px solid var(--ax-line);padding:0 10px}
			#axgate .ax-sub summary{font-weight:600;display:flex;justify-content:space-between;align-items:center;gap:8px;padding:5px 9px;margin:0 -10px}
			#axgate .ax-sub[open]{padding-bottom:7px}
			#axgate .ax-row{display:grid;grid-template-columns:8rem minmax(0,1fr);overflow-wrap:anywhere;align-items:center;margin:8px 0;gap:8px}
			#axgate .ax-sources{border:1px solid var(--ax-line);margin:8px 0}
			#axgate .ax-feed{padding:6px 9px;border-bottom:1px solid var(--ax-line)}
			#axgate .ax-feed:last-child{border:0}
			#axgate .ax-feed-top{flex-wrap:wrap;gap:6px}
			#axgate .ax-feed-top label{display:flex;gap:6px;align-items:center;cursor:pointer;margin:0 auto 0 0;min-width:0}
			#axgate .ax-sources input[type=checkbox],#axgate .ax-row .ax-share{min-height:16px;padding:0;width:16px;height:16px;flex:none;margin:0}
			#axgate .ax-sources input[type=text]{margin:6px 0;min-height:32px;padding:4px 7px}
			#axgate .ax-feed .ax-hint{margin:3px 0 0}
			#axgate textarea{padding:6px 8px}
			#axgate .ax-badge{color:var(--ax-ok,#087247);font-size:13px;font-weight:bold}
			#axgate .ax-bad{color:var(--ax-alert,#a83819)}#axgate .ax-muted{color:var(--ax-dim)}

			#axgate .ax-urls{flex:1 1 14rem;resize:vertical;min-height:36px;line-height:20px;padding:7px 9px;margin:0;-webkit-text-security:disc}
			#axgate input,#axgate select,#axgate textarea{min-width:0;width:100%;max-width:100%;box-sizing:border-box;color:inherit;background:var(--ax-panel);border:1px solid var(--ax-line);border-radius:0;box-shadow:none}
			#axgate input[type=file]{white-space:nowrap;overflow:hidden}
			#axgate .ax-row input,#axgate .ax-row select{min-height:31px;padding-inline:8px}
			#axgate .ax-actions{display:flex;flex-wrap:wrap;align-items:center;gap:6px;margin-top:7px}
			#axgate .ax-node-list{max-height:9rem;overflow:auto;white-space:pre-wrap;overflow-wrap:anywhere;line-height:1.65;margin-top:4px}
			#axgate .ax-sub input[type=search]{margin-top:7px;min-height:30px;padding:3px 7px}
			#axgate .ax-actions.ax-priority{flex-wrap:nowrap;margin:0;gap:4px}
			#axgate .ax-priority select{flex:1 1 0}
			#axgate .ax-actions.ax-priority button{padding:3px 8px;min-width:30px;white-space:nowrap}
			#axgate .ax-title .ax-actions{margin:0;align-items:center;gap:12px}
			#axgate .ax-actions button,#axgate .ax-feed-top button{font:inherit;background:var(--ax-fill);border:1px solid var(--ax-line);color:var(--ax-ink);border-radius:0;min-height:30px;box-shadow:inset 1px 1px #ffffff85,inset -1px -1px #0001;padding:3px 10px;text-shadow:none;cursor:pointer}
			#axgate .ax-actions button.cbi-button-apply,#axgate .ax-actions button:enabled:hover,#axgate .ax-feed-top button:enabled:hover{background:var(--ax-blue);color:white;border-color:var(--ax-blue)}
			#axgate .ax-priority button:disabled{color:var(--ax-dim);opacity:.55;cursor:default;box-shadow:none}
			#axgate .ax-feed-top button{padding:3px 8px;font-size:13px;min-height:28px}
			#axgate .ax-nearby{max-height:19rem;overflow:auto;margin-top:6px}
			#axgate .ax-nearby:empty,#axgate .ax-hint:empty{display:none}
			#axgate .ax-choice{display:grid;grid-template-columns:minmax(0,1fr) auto 4em;gap:8px;align-items:center;text-align:left;width:100%;border:0;border-bottom:1px solid var(--ax-line);padding:10px 4px;cursor:pointer;background:transparent;color:inherit;font:inherit;white-space:normal}
			#axgate .ax-choice span{font-size:.93em}
			#axgate .ax-choice span:last-child{text-align:right;font-weight:bold}
			#axgate .ax-choice:is(:hover,:focus-visible){background:var(--ax-fill)}
			#axgate .ax-choice strong{overflow-wrap:anywhere;white-space:pre-wrap}
			#axgate .ax-actions:not(:has(> :not([hidden]))){display:none}
			#axgate .ax-hint{color:var(--ax-dim);font-size:13px;line-height:1.5;margin:6px 0 0}
			#axgate .ax-range:not([hidden]){display:grid;grid-template-columns:minmax(0,1fr) auto minmax(0,1fr);align-items:center;gap:8px;margin-top:8px}
			#axgate .ax-hours{padding:10px 0;border-bottom:1px solid var(--ax-line);align-items:start}
			#axgate .ax-range label{min-width:0;color:var(--ax-dim);font-size:13px}
			#axgate .ax-range input{display:block;margin:3px 0 0}
			#axgate .ax-subnet{display:flex;align-items:center;gap:5px;margin-top:10px;font-variant-numeric:tabular-nums}
			#axgate .ax-subnet input{width:5em;margin:0;text-align:center;font-size:16px}
			#axgate [hidden],#axgate .ax-result:empty{display:none!important}
			#axgate .ax-summary{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:1px;border:1px solid var(--ax-line);background:var(--ax-line)}
			#axgate .ax-summary>*{display:grid;grid-template-columns:minmax(0,1fr) auto;align-content:center;gap:1px 6px;box-sizing:border-box;min-width:0;min-height:58px;margin:0;padding:7px 11px;background:var(--ax-fill);color:inherit;font:inherit;border:0;border-radius:0;text-align:left;cursor:pointer;text-decoration:none}
			#axgate .ax-summary>*:hover{background:var(--ax-panel)}
			#axgate .ax-summary>*:after{content:'›';grid-column:2;grid-row:1/3;align-self:center;color:var(--ax-dim);font:18px/1 Arial,sans-serif}
			#axgate .ax-summary small{grid-column:1;font-size:13px;line-height:18px;margin:0}
			#axgate .ax-summary strong{grid-column:1;font-size:15px;line-height:21px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
			@media(max-width:880px){#axgate .ax-summary>*{min-height:56px;padding:6px 8px;gap:2px 3px}#axgate .ax-summary strong{font-size:14px;line-height:20px}}
			#axgate small{display:block;color:var(--ax-dim);margin-bottom:3px}
			#axgate .ax-result{position:sticky;top:3.4rem;z-index:3;background:#e5f4ff;color:#16527d;padding:8px 12px;line-height:1.6}
			#axgate .ax-error{background:#fff0ec;color:#8f290e;padding:8px}
			@media(max-width:640px){#axgate .ax-summary{grid-template-columns:repeat(2,minmax(0,1fr))}#axgate .ax-row{grid-template-columns:minmax(0,1fr);gap:4px}
			#axgate .ax-row input,#axgate .ax-row select{font-size:16px;min-height:38px}#axgate .ax-row .ax-share{min-height:16px}#axgate .ax-sub summary{padding-block:9px}#axgate .ax-summary>*:after{display:none}#axgate .ax-summary strong{white-space:normal;overflow-wrap:anywhere}#axgate .ax-title .ax-actions{gap:8px}
			#axgate .ax-choice{grid-template-columns:minmax(0,1fr) 4em;gap:2px}#axgate .ax-choice span:last-child{grid-column:2;grid-row:1/3}#axgate .ax-choice strong{grid-column:1}
			#axgate .ax-box>summary{padding:10px;gap:9px}#axgate .ax-body{padding:1px 9px 10px}#axgate .ax-actions button{min-height:40px}
			#axgate .ax-feed-top button{min-height:34px}#axgate .ax-feed-top label{flex:1 0 100%}#axgate .ax-badge{margin-right:auto}}`)]),
			el('div',{class:'ax-title'},[el('h2',{},[txt(titles[key])]),
				key==='home'?buttons(driveLink,check):buttons(el('a',{href:L.url('admin/home')},[txt(tr('返回首页'))]),check)]),
			...(key==='home'?[summary]:[]),result,...panels
		]);
		refresh();
		// Refresh on return, not on an idle timer. Never replace the wireless form.
		let lastRead=Date.now();
		async function onReturn(){
			if(!page.isConnected){document.removeEventListener('visibilitychange',onReturn);return;}
			if(key==='hosts'){scheduleFeedCheck();return;}
			if(document.hidden||busy||Date.now()-lastRead<30000)return;
			lastRead=Date.now();
			const current=reads.begin();
			const [net,snap]=await Promise.all([networkSnapshot(),action('status').catch(()=>null)]);
			if(!current()||busy||!page.isConnected||document.hidden)return;
			snapshot=net;
			if(snap?.revision){state=snap;refresh();}else updateLink();
		}
		if(key==='home'||key==='links'||key==='hosts')document.addEventListener('visibilitychange',onReturn);
		let feedTimer,checks=0;
		function scheduleFeedCheck(){
			clearTimeout(feedTimer);
			if(key!=='hosts'||document.hidden||busy||lists.dirty()||checks>=16||!(state.feeds?.busy||state.feeds?.queued))return;
			feedTimer=window.setTimeout(async()=>{
				if(!page.isConnected||busy||lists.dirty()||document.hidden)return;
				checks++;
				const current=reads.begin();
				const snap=await action('status').catch(()=>null);
				if(!current()||!page.isConnected||document.hidden||busy||lists.dirty())return;
				if(snap?.revision){
					state=snap;
					refresh();
					if(!snap.feeds.busy&&!snap.feeds.queued)message(snap.feeds.error||feedSummary(snap.feeds)||tr('更新完成'),!!(snap.feeds.error||snap.feeds.partial));
				}
				scheduleFeedCheck();
			},checks<2?1800:checks<4?5000:15000);
		}
		if(key==='hosts')scheduleFeedCheck();
		message(state.error || '',!!state.error);
		return page;
	}
});
