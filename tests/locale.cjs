const assert = require('node:assert/strict');
const {readFileSync, readdirSync} = require('node:fs');
const {test} = require('node:test');
const read = file => readFileSync(file,'utf8');
const resources = 'files/www/luci-static/resources/';
const source = read(resources+'view/axgate.js');
const en = new Function('baseclass',read(resources+'axenglish.js'))({extend:obj=>obj});
const han = /\p{Script=Han}/u;

test('all custom LuCI labels and controller errors have English equivalents',()=>{
	const remaining=source.replace(/tr\('([^'\\]*(?:\\.[^'\\]*)*)'(?:,[^)]*)?\)/g,(_,raw)=>{
		const label=raw.replace(/\\n/g,'\n');
		assert.doesNotMatch(en.text(label),han,label);
		assert.doesNotMatch(en.text(label,1),han,label);
		return '';
	});
	assert.doesNotMatch(remaining,han);
	const controller=read('files/usr/share/ucode/luci/controller/admin/axgate.uc');
	for(const [,msg] of controller.matchAll(/error:'([^']+)'/g))
		assert.doesNotMatch(en.reply({error:msg}).error,han);
	for(const file of ['axgate','zz-ax-order'])
		assert.doesNotMatch(read('files/usr/share/luci/menu.d/'+file+'.json'),han);
});

test('axctl messages remain translatable with formatted values',()=>{
	const path='cmd/axctl/';
	const internal=new Set(['未激活','激活','过期','源 %d']);
	for(const file of readdirSync(path).filter(s=>s.endsWith('.go')&&!s.endsWith('_test.go'))){
		for(const line of read(path+file).split('\n')){
			if(line.trimStart().startsWith('//')||line.includes('driveError(w,'))continue;
			for(const [,raw] of line.matchAll(/"([^"\n]*\p{Script=Han}[^"\n]*)"/gu)){
				if(internal.has(raw))continue;
				let s=raw.replaceAll('%d','8').replaceAll('%s','example.org').replaceAll('%w','下载失败，HTTP 404').replaceAll('%%','%');
				if(s.endsWith('HTTP '))s+='404';
				assert.doesNotMatch(en.reply({error:s}).error,han,file+' · '+raw);
			}
		}
	}
});

test('only message fields are translated, preserving HTTP statuses, rule counts and user data',()=>{
	const data=en.reply({
		error:'去重后超过 100 万条或 32 MiB，保留原表',
		nodes:['手动','中国 1'],rules:['定时'],ssid:'保存',domain:'example.lan',
		watch:{last:{Reason:'定时'}},
		subscription:{error:'订阅服务返回 HTTP 404，请检查订阅地址是否已失效。'},
		feeds:{error:'源 4 下载失败，HTTP 502',issues:['来源 3 与来源 2 地址重复',''],records:[{Problem:'第 12 行与前面的规则冲突'}]}
	});
	assert.match(data.error,/1,000,000/);
	assert.deepEqual(data.nodes,['手动','中国 1']);
	assert.deepEqual(data.rules,['定时']);
	assert.equal(data.ssid,'保存');
	assert.doesNotMatch(JSON.stringify([data.watch,data.subscription,data.feeds]),han);
	assert.match(data.feeds.error,/Source 4.*HTTP 502/);
	assert.match(data.feeds.issues[0],/3 and 2/);
	assert.match(data.feeds.records[0].Problem,/12/);
	assert.match(data.subscription.error,/HTTP 404.*expired/);
	assert.equal(en.text('constructor'),'constructor');
	assert.equal(en.text(' 个来源',1),' source');
	assert.equal(en.text(' 个来源',0),' sources');
});

test('LuCI language selection loads English on demand and tolerates a missing extra resource',async()=>{
	for(const [lang,missing] of [['zh-cn',false],['en',false],['en-US',false],['en',true]]){
		const loads=[];
		const L={env:{dispatchpath:['admin','services','proxy']},url:s=>s,require:async name=>{
			loads.push(name);
			if(missing)throw Error('not found');
			return en;
		}};
		const fetch=async()=>({ok:true,json:async()=>({error:'任务初始化失败'})});
		const app=new Function('rpc','document','view','L','fetch',
			source.replace('return view.extend({','return view.extend({autoHint,hoursPreview,dayCount,driveLang,'))(
				{declare:()=>null},{documentElement:{lang}},{extend:o=>o},L,fetch);
		const [reply]=await app.load();
		const english=lang.startsWith('en')&&!missing;
		assert.deepEqual(loads,lang.startsWith('en')?['axenglish']:[]);
		assert.equal(app.dayCount(1),english?'1 day':'1 天');
		assert.equal(app.driveLang(),english?'?lang=en':'?lang=zh');
		const message=app.autoHint(69,5,{Covered:60,Slots:[1,2],Delay:[300,0]});
		assert.match(message,/60\/69/);
		for(const value of [message,app.hoursPreview('Drive',1,'23:00','06:00'),reply.error])
			assert.equal(han.test(value),!english,value);
	}
});

const script=file=>read(file).split('<script>')[1].split('</script>')[0];
test('storage login and file manager agree on language, even when storage is disabled',async()=>{
	for(const file of ['cmd/axctl/drive_login.html','files/usr/share/axgate/drive.html']){
		const js=script(file);
		new Function(js);
		for(const [search,saved,browser,lang] of [['?lang=en','zh','zh-CN','en'],['?lang=zh','en','en','zh'],['?lang=bad',null,'en-US','en'],['','en','zh-CN','en'],['',null,'fr','zh']]){
			const language={},label={dataset:{en:'Account'},textContent:'账号'};
			const document={documentElement:{},getElementById:()=>language,querySelectorAll:()=>[label]};
			const replaced=[];
			const storage={getItem(){if(!saved)throw Error('blocked');return saved;},setItem(){if(!saved)throw Error('blocked');}};
			const end=js.indexOf('node.textContent=node.dataset.en;')+'node.textContent=node.dataset.en;'.length;
			new Function('document','location','localStorage','navigator',js.slice(0,end))(document,
				{search,replace:s=>replaced.push(s)},storage,{language:browser});
			assert.equal(document.documentElement.lang,lang==='en'?'en-US':'zh-CN');
			assert.equal(label.textContent,lang==='en'?'Account':'账号');
			language.onclick();
			assert.deepEqual(replaced,[lang==='en'?'/?lang=zh':'/?lang=en']);
		}
	}
});

test('the storage redirect forwards only supported language choices',()=>{
	for(const lang of ['zh','en','other']){
		let url;
		const location={href:'https://tvr.lan/drive/?token=private&lang='+lang,search:'?token=private&lang='+lang,replace:s=>url=s};
		new Function('document','location','navigator',script('files/www/drive/index.html'))(
			{documentElement:{},querySelector:()=>({})},location,{language:'zh-CN'});
		assert.equal(url,'https://tvr.lan:8443/'+(lang==='other'?'':'?lang='+lang));
	}
});
