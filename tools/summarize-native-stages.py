#!/usr/bin/env python3
"""Summarize bounded duration metadata only; never read request.json or headers."""
import argparse, json, math
from collections import defaultdict
NAMES = ("json_decode", "input_decode", "state_decode", "state_files", "vm_create", "vm_boot", "header_routing", "header_operation", "header_encode", "ffi_encode", "ws_start", "ws_finish", "ws_routing", "ws_set_routing", "state_export", "native_total")
RESULTS = {"Headers", "GetHeadersError", "GiveStartProvisioningData", "GiveEndProvisioningData", "ProvisioningSuccess", "InvalidIdentifier", "StartProvisioningError", "EndProvisioningError", "Timeout", "other"}
def number(v):
    return isinstance(v,(int,float)) and not isinstance(v,bool) and math.isfinite(v) and 0 <= v <= 3600000

def summarize(path, minimum):
    groups = defaultdict(lambda: {"rows":0,"traced":0,"stages":defaultdict(list),"totals":defaultdict(list)})
    invalid = 0
    with open(path, encoding="utf-8") as source:
        for i,line in enumerate(source):
            if i >= 10000:
                raise ValueError("more than 10000 metadata rows")
            if len(line) > 16384:
                invalid += 1; continue
            try:
                row = json.loads(line)
                if not isinstance(row,dict): raise ValueError()
            except (ValueError,TypeError):
                invalid += 1; continue
            protocol = row.get("protocol", "POST")
            if not isinstance(protocol,str) or protocol not in ("POST","WS"): protocol="other"
            result = row.get("result", "other")
            if not isinstance(result,str) or result not in RESULTS: result="other"
            mode=row.get("native_accounting", "unknown")
            if mode not in ("query","packed-v1"):mode="unknown"
            g=groups[(protocol,result,mode)];g["rows"]+=1
            stages=row.get("native_stages_ms")
            if not row.get("profiled") or not isinstance(stages,dict): continue
            if any(k not in NAMES or not number(v) for k,v in stages.items()):
                invalid += 1; continue
            g["traced"]+=1
            for k,v in stages.items():g["stages"][k].append(v)
            for k in ("queue_ms","backend_ms","child_wall_ms","native_thread_cpu_ms","rpc_and_dispatch_ms","write_ms","total_ms"):
                if number(row.get(k)):g["totals"][k].append(row[k])
    def stats(values):
        s=sorted(values);return {"n":len(s),"avg_ms":sum(s)/len(s),"p95_ms":s[(95*len(s)-1)//100]}
    output=[]
    for (protocol,result,mode),g in sorted(groups.items()):
        stage_stats={k:stats(v) for k,v in g["stages"].items()}
        ranked=sorted((k for k,v in stage_stats.items() if k!="native_total" and v["avg_ms"]>0),key=lambda k:stage_stats[k]["avg_ms"],reverse=True)
        output.append({"protocol":protocol,"result":result,"native_accounting":mode,"metadata_rows":g["rows"],"native_traced_rows":g["traced"],"enough_samples_for_review":g["traced"]>=minimum,"stage_stats":stage_stats,"ranked_non_total_stages":ranked,"boundary_stats":{k:stats(v) for k,v in g["totals"].items()}})
    return {"groups":output,"invalid_rows":invalid,"notes":["Sampled completed operations, not total QPS or success ratio.","Stage walls can nest; do not sum them or label remaining time a lock wait.","Thread CPU is per calling thread, not whole-process CPU.","POST and WS results/stages are separate; rank is not proof a stage can be removed."]}
if __name__ == "__main__":
    p=argparse.ArgumentParser();p.add_argument("timings_jsonl");p.add_argument("--min-samples",type=int,default=20);args=p.parse_args()
    if args.min_samples<1:p.error("minimum must be positive")
    print(json.dumps(summarize(args.timings_jsonl,args.min_samples),ensure_ascii=False,indent=2))
