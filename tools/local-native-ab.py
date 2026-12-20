#!/usr/bin/env python3
"""Explicitly authorized fixture replay only: own loopback endpoint, max60s.
No payload/headers/cookies/results values are printed. Units always stopped.
"""
import argparse,concurrent.futures,contextlib,http.cookiejar,json,os,resource,subprocess,sys,time,urllib.request,urllib.parse
from pathlib import Path
p=argparse.ArgumentParser();p.add_argument('--baseline',required=True);p.add_argument('--candidate',required=True);p.add_argument('--phase-baseline',required=True);p.add_argument('--phase-candidate',required=True);p.add_argument('--fixture',required=True);p.add_argument('--coreadi',required=True);p.add_argument('--password-file',required=True);p.add_argument('--state',required=True);p.add_argument('--limits',required=True);p.add_argument('--report',required=True);a=p.parse_args()
if sys.platform!='linux' or os.geteuid()!=0:raise SystemExit('Linux service-admin test runner required')
os.umask(0o077)
subprocess.run(['install','-d','-o','www','-g','www','-m','700',a.state],check=True)
network=urllib.request.build_opener(urllib.request.ProxyHandler({}))
end=time.monotonic()+57;unit='qqtjs-native-ab-local.service';base='http://127.0.0.1:18081';rows=[]
def remaining():
 r=end-time.monotonic()
 if r<=0:raise TimeoutError('replay budget reached')
 return r
def save():Path(a.report).write_text(json.dumps({'results':rows,'raw_payload_logged':False,'loopback_only':True},indent=2)+'\n')
def ticks(pid):
 fields=Path('/proc/%s/stat'%pid).read_text().rsplit(')',1)[1].split();return int(fields[11])+int(fields[12])
def stats():
 jar=http.cookiejar.CookieJar();op=urllib.request.build_opener(urllib.request.ProxyHandler({}),urllib.request.HTTPCookieProcessor(jar))
 pw=Path(a.password_file).read_text().strip()
 with op.open(urllib.request.Request(base+'/panel/login',data=urllib.parse.urlencode({'password':pw}).encode()),timeout=min(5,remaining())) as r:assert r.status==200
 assert len(list(jar))>0
 with op.open(base+'/api/stats',timeout=min(5,remaining())) as r:return json.load(r)
try:
 for label,binary,phase in [('upstream',a.baseline,a.phase_baseline),('event',a.candidate,a.phase_candidate)]:
  before=resource.getrusage(resource.RUSAGE_CHILDREN);start=time.monotonic()
  command=['runuser','-u','www','--','env','QQTJS_PROFILE_FIXTURE='+a.fixture,'QQTJS_PROFILE_BINARY='+a.coreadi,phase,'--exact','state::authorized_local_profile::phase_profile','--ignored','--nocapture']
  run=subprocess.run(command,universal_newlines=True,stdout=subprocess.PIPE,stderr=subprocess.PIPE,timeout=min(20,remaining()))
  after=resource.getrusage(resource.RUSAGE_CHILDREN);phases=[]
  for line in run.stdout.splitlines():
   if line.startswith('NATIVE_PHASE '):phases.append(json.loads(line[len('NATIVE_PHASE '):]))
  row={'variant':label,'phase_exit':run.returncode,'phase_count':len(phases),'phase_rows':phases,'phase_process_cpu_ms':1000*((after.ru_utime+after.ru_stime)-(before.ru_utime+before.ru_stime)),'phase_elapsed_ms':1000*(time.monotonic()-start)}
  rows.append(row);save();print('NATIVE_PHASE_SUMMARY '+json.dumps(row),flush=True)
  assert run.returncode==0 and len(phases)==4 and all(r['result']=='Headers' for r in phases),'phase or result validation failed (values suppressed)'
  state=Path(a.state)/label;state.mkdir(parents=True,exist_ok=True,mode=0o700);subprocess.run(['chown','www:www',str(state)],check=True);subprocess.run(['install','-o','www','-g','www','-m','600',a.limits,str(state/'limits.json')],check=True)
  config='[Unit]\nDescription=Temporary local native A/B\n[Service]\nType=simple\nUser=www\nWorkingDirectory=/opt/qqtjs\nEnvironment=PANEL_STATE_DIR='+str(state)+'\nEnvironment=PANEL_PASSWORD_FILE='+a.password_file+'\nExecStart='+binary+' -listen 127.0.0.1:18081 -adi-binary '+a.coreadi+' -engine-processes 8 -engine-go-cpus 40\nNoNewPrivileges=true\nPrivateTmp=true\nLimitNOFILE=65536\nMemoryLimit=8G\n'
  Path('/etc/systemd/system/'+unit).write_text(config);subprocess.run(['systemctl','daemon-reload'],check=True);subprocess.run(['systemctl','start',unit],check=True)
  try:
   for _ in range(60):
    remaining()
    try:
     with network.open(base+'/healthz',timeout=.3) as r:
      if r.status==200:break
    except OSError:pass
    time.sleep(.1)
   else:raise RuntimeError('isolated service not ready')
   pid=int(subprocess.check_output(['systemctl','show','-p','MainPID',unit],universal_newlines=True).strip().split('=')[1]);children=list(map(int,subprocess.check_output(['pgrep','-P',str(pid)],universal_newlines=True).split()));assert len(children)==8
   pre=stats();assert pre['engine_ready']==8
   body=Path(a.fixture).read_bytes();assert 0<len(body)<=256*1024
   def call(_):
    started=time.monotonic()
    request=urllib.request.Request(base+'/v3/get_headers',data=body,headers={'Content-Type':'application/json'})
    with network.open(request,timeout=min(10,remaining())) as response:
     data=json.load(response);ok=response.status==200 and data.get('result')=='Headers'
     return ok,1000*(time.monotonic()-started)
   pids=[pid]+children;before_ticks=sum(ticks(x) for x in pids);started=time.monotonic()
   with concurrent.futures.ThreadPoolExecutor(max_workers=8) as pool:responses=list(pool.map(call,range(16)))
   duration=time.monotonic()-started;after_ticks=sum(ticks(x) for x in pids);assert all(x[0] for x in responses)
   post=stats();assert post['engine_ready']==8 and sorted(map(int,subprocess.check_output(['pgrep','-P',str(pid)],universal_newlines=True).split()))==sorted(children)
   latency=sorted(x[1] for x in responses);cpu_ms=1000*(after_ticks-before_ticks)/os.sysconf('SC_CLK_TCK')
   row.update(api_requests=16,api_concurrency=8,api_headers=16,api_elapsed_seconds=duration,api_headers_per_second=16/duration,api_p95_ms=latency[15],all9process_cpu_ms=cpu_ms,cpu_ms_per_headers=cpu_ms/16,post_timing=post.get('post_timing'),global_slots=post['limit'],global_sessions=post['max_sessions'],engine_ready=post['engine_ready'])
   save();print('NATIVE_API_SUMMARY '+json.dumps({k:v for k,v in row.items() if k not in ['phase_rows','post_timing']}),flush=True)
  finally:subprocess.run(['systemctl','stop',unit],check=False)
 print('AUTHORIZED_REPLAY_EXIT=0',flush=True)
except Exception as error:
 rows.append({'stopped':type(error).__name__,'message':'details suppressed; see phase counts and service-admin logs'});save();print('AUTHORIZED_REPLAY_EXIT=1 TYPE='+type(error).__name__,flush=True);raise SystemExit(1)
finally:subprocess.run(['systemctl','stop',unit],check=False)
