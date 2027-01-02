import * as fs from 'fs';

function action_axgate() {
 // The dispatcher has already verified the LuCI login and CSRF token.
 if (ctx.authuser != 'root') {
  http.status(403, 'Forbidden');
  return;
 }
 http.header('Cache-Control', 'no-store');
 http.prepare_content('application/json');
 if (+http.getenv('CONTENT_LENGTH') > 32 * 1024 * 1024 + 16384) {
  http.write_json({error:'上传超过 32 MiB'});
  return;
 }
 const tmp = '/tmp/axgate/response-' + dispatcher.randomid(16);
 // All user data, including the URL, travels via stdin. Do not put it into argv or logs.
 let pipe = fs.open(tmp, 'w', 0600);
 if (!pipe) {
  http.write_json({error:'任务初始化失败'});
  return;
 }
 pipe.write(sprintf('%J\n', {
  Op: http.formvalue('op'), Revision: http.formvalue('revision') || '', Peer: http.getenv('REMOTE_ADDR') || '',
  Plan: http.formvalue('plan') || '', Index: http.formvalue('index') == null ? null : int(http.formvalue('index')), URL: http.formvalue('url') || ''
 }));
 pipe.close();
 // LuCI has already spooled a multipart file into an unlinked fd. Stream it once.
 const file = http.formvalue('payload')?.fd;
 let input = 'cat ' + tmp;
 if (file)
  input += sprintf(' /proc/%d/fd/%d', int(fs.readlink('/proc/self')), file.fileno());
 const job = fs.popen(input + ' | GOMEMLIMIT=56MiB GOMAXPROCS=2 /usr/libexec/axctl', 'r');
 let result = job?.read('all');
 const code = job?.close();
 if (file) file.close();
 fs.unlink(tmp);
 if (code || !length(result))
  http.write_json({error:'操作中断，检查内存与网络状态'});
 else
  http.write(result);
}
return { action_axgate };
