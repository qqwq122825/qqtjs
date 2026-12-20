#!/usr/bin/env python3
"""Loopback-only benchmark. Synthetic lifecycle errors are NEVER business success."""
import argparse, base64, concurrent.futures, ipaddress, json, math, os, time
import urllib.request, urllib.error, urllib.parse
from pathlib import Path

class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None

def cpu():
    v=list(map(int,Path('/proc/stat').read_text().splitlines()[0].split()[1:9]))
    return sum(v[i] for i in (0,1,2,5,6,7)),sum(v)

def generate(path):
    # Public, deliberately unprovisioned local fixture: no credentials, no upstream call.
    ident=[17]*16
    state={'provider':'macos-adid','version':1,'binary_sha256':'4b6b320f08edcf5d65ed1141399b76a8d9323fee2045c577c5d2f30f35a5dae1','identifier':ident,'host_uuid':[34]*16,'files':{}}
    body={'identifier':base64.b64encode(bytes(ident)).decode(),'adi_pb':base64.b64encode(json.dumps(state,separators=(',',':')).encode()).decode()}
    fd=os.open(path,os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600)
    with os.fdopen(fd,'w') as f:json.dump(body,f,separators=(',',':'));f.write('\n')
    print(json.dumps({'fixture':str(Path(path).absolute()),'kind':'synthetic-unprovisioned-lifecycle','contains_production_credentials':False,'business_success_expected':False}))

def valid_headers(v):
    if not isinstance(v,dict) or str(v.get('result','')).endswith('Error'):return False
    try:
        return all(isinstance(v.get(k),str) and bool(base64.b64decode(v[k],validate=True)) for k in ('X-Apple-I-MD','X-Apple-I-MD-M')) and str(v.get('X-Apple-I-MD-RINFO','')).isdigit() and int(v['X-Apple-I-MD-RINFO'])>0
    except (ValueError,TypeError):return False

def main():
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--generate-fixture');p.add_argument('--url',default='http://127.0.0.1:18080');p.add_argument('--fixture');p.add_argument('--kind',choices=['synthetic-lifecycle','real-business'],default='synthetic-lifecycle')
    p.add_argument('--rate',type=int,default=5);p.add_argument('--seconds',type=int,default=10);p.add_argument('--concurrency',type=int,default=8);p.add_argument('--timeout',type=float,default=10);p.add_argument('--cpu-stop-pct',type=float,default=85)
    a=p.parse_args()
    if a.generate_fixture:generate(a.generate_fixture);return
    u=urllib.parse.urlsplit(a.url)
    try:local=ipaddress.ip_address(u.hostname).is_loopback
    except (ValueError,TypeError):local=False
    if not local or u.scheme!='http' or u.username or u.password or u.path not in ('','/') or u.query or u.fragment:p.error('only literal loopback http://IP:port is permitted')
    if not a.fixture or not 1<=a.rate<=20000 or not 1<=a.seconds<=120 or not 1<=a.concurrency<=512 or not 0<a.timeout<=30 or not 1<=a.cpu_stop_pct<=100:p.error('invalid fixture/rate/duration/concurrency/timeout/CPU guard')
    body=Path(a.fixture).read_bytes()
    if len(body)>16384:p.error('fixture exceeds current worker body limit')
    v=json.loads(body)
    if not isinstance(v,dict) or not all(isinstance(v.get(k),str) and v[k] for k in ('identifier','adi_pb')):p.error('fixture must be a POST identity request')
    def call():
        start=time.monotonic()
        opener=urllib.request.build_opener(urllib.request.ProxyHandler({}),NoRedirect())
        req=urllib.request.Request(a.url.rstrip('/')+'/v3/get_headers',data=body,headers={'Content-Type':'application/json'})
        try:
            with opener.open(req,timeout=a.timeout) as r:status=r.status;raw=r.read(65537)
            if len(raw)>65536:return 'invalid',time.monotonic()-start
            try:v=json.loads(raw)
            except (ValueError,TypeError):return 'invalid',time.monotonic()-start
            if status==200 and valid_headers(v):return 'business_success',time.monotonic()-start
            if status==200 and isinstance(v,dict) and v.get('result')=='GetHeadersError':return 'business_error',time.monotonic()-start
            return 'invalid',time.monotonic()-start
        except urllib.error.HTTPError as e:return 'http_'+str(e.code),time.monotonic()-start
        except (OSError,urllib.error.URLError):return 'transport_error',time.monotonic()-start
    counts={};lat=[];pending=set();dropped=0;submitted=0;guard=None
    initial=previous=cpu();last_guard=time.monotonic();start=last_guard
    with concurrent.futures.ThreadPoolExecutor(max_workers=a.concurrency) as pool:
        for i in range(a.rate*a.seconds):
            due=start+i/a.rate;time.sleep(max(0,due-time.monotonic()))
            now=time.monotonic()
            for f in list(pending):
                if f.done():k,t=f.result();counts[k]=counts.get(k,0)+1;lat.append(t);pending.remove(f)
            if now-last_guard>=1:
                current=cpu();busy=(100*(current[0]-previous[0])/(current[1]-previous[1])) if current[1]>previous[1] else 0;previous=current;last_guard=now
                if busy>a.cpu_stop_pct:guard='host CPU above '+str(a.cpu_stop_pct)+'%';break
                mem=dict((s.split(':')[0],int(s.split()[1])) for s in Path('/proc/meminfo').read_text().splitlines() if s.startswith(('MemAvailable:','MemTotal:')))
                if mem.get('MemAvailable',0)<max(2*1024*1024,mem.get('MemTotal',0)//10):guard='memory headroom below guard';break
            if now>=start+a.seconds or now-due>0.05 or len(pending)>=a.concurrency:dropped+=1;continue
            pending.add(pool.submit(call));submitted+=1
        for f in concurrent.futures.as_completed(pending):k,t=f.result();counts[k]=counts.get(k,0)+1;lat.append(t)
    elapsed=time.monotonic()-start;last=cpu();lat.sort()
    percentile=lambda p:round(1000*lat[max(0,math.ceil(len(lat)*p)-1)],2) if lat else None
    out={'kind':a.kind,'url':a.url,'planned_rate':a.rate,'elapsed_s':round(elapsed,3),'submitted':submitted,'dropped':dropped,'counts':counts,'business_success_qps':round(counts.get('business_success',0)/elapsed,3),'completed_qps':round(len(lat)/elapsed,3),'p50_ms':percentile(.5),'p95_ms':percentile(.95),'p99_ms':percentile(.99),'host_cpu_pct':round(100*(last[0]-initial[0])/(last[1]-initial[1]),2) if last[1]>initial[1] else None,'guard_stop':guard,'production_3000rps_proven':False}
    print(json.dumps(out,sort_keys=True))
if __name__=='__main__':main()
