const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const {test}=require('node:test');
const source=readFileSync('files/usr/share/axgate/drive.html','utf8');
const plan=new Function('tr',source.slice(source.indexOf('const valid='),source.indexOf('const target='))+
	source.slice(source.indexOf('function planUpload('),source.indexOf('function upload('))+';return planUpload;')(zh=>zh);
const file=(path,size=1)=>({webkitRelativePath:path,name:path.split('/').at(-1),size});
const tree=(paths,base=[],existing=[])=>plan(paths.map(p=>file(p)),true,base,new Set(existing));
test('folder selection preserves UTF-8 names, empty files and subdirectories',()=>{
	const r=plan([file('照片/a',0),file('照片/子目录/a'),file('照片/.cache/item'),file('照片/.hidden')],true,['data'],new Set());
	assert.deepEqual([...r.dirs],['照片','照片/子目录']);
	assert.deepEqual(r.jobs.map(j=>j.path),['照片/a','照片/子目录/a']);
	assert.equal(r.skipped,2);
	assert.equal(r.total,1);
	assert.equal(plan([file('a')],false,[],new Set()).jobs[0].path,'a');
});
test('reject collisions and invalid paths before sending any request',()=>{
	for(const paths of [['a/b','a/b'],['a/b','a/b/c'],['a/b/c','a/b'],['a/../b'],['a//b'],['/a'],['a/x\\y'],['a/.c']])
		assert.throws(()=>tree(paths));
	assert.throws(()=>tree(['a/b'],[],['a']),/同名/);
	assert.throws(()=>tree(['a/b'],Array(12).fill('x')),/过长/);
	assert.throws(()=>tree(['a/'+'文'.repeat(74)]),/过长/);
	assert.throws(()=>plan([file('a/b',4294967297)],true,[],new Set()),/4 GiB/);
	assert.throws(()=>tree(Array.from({length:1001},(_,i)=>'dir/'+i)),/1,000/);
});
