"""Run with Python 3 against a running local environment."""
import json, math, sys, time
from pathlib import Path
from urllib.request import Request, urlopen
from urllib.error import HTTPError

def call(path, body=None, code=200, port=8080):
    req = Request(f"http://127.0.0.1:{port}"+path, body,
                  {"Content-Type":"application/x-ndjson"})
    try:
        response = urlopen(req, timeout=60)
    except HTTPError as exc:
        response = exc
    with response:
        raw = response.read()
        if response.status != code:
            raise RuntimeError((path, response.status, raw[:400]))
        return json.loads(raw) if code < 400 else None

def wait(job, port):
    for _ in range(600):
        state = call(f"/jobs/{job}", port=port)
        if state["status"] in ("done","failed"):
            print(state)
            return state
        time.sleep(.1)
    raise TimeoutError(job)

def equal(a,b):
    if isinstance(b,dict):
        return a.keys()==b.keys() and all(equal(a[k],v) for k,v in b.items())
    if isinstance(b,list):
        return len(a)==len(b) and all(equal(x,y) for x,y in zip(a,b))
    if isinstance(b,float):
        return math.isclose(a,b,abs_tol=1e-6,rel_tol=0)
    return a==b

if __name__=="__main__":
    port = int(sys.argv[1]) if len(sys.argv)>1 else 8080
    print(call("/health",port=port))
    call("/jobs/99999999999",code=404,port=port)
    for name in ("access","invalid"):
        job = call("/jobs?filename="+name+".jsonl",Path(f"fixtures/{name}.jsonl").read_bytes(),202,port)["id"]
        state = wait(job,port)
        path = f"/jobs/{job}/report"
        if name=="invalid":
            assert state["status"]=="failed" and "line 2" in state["error"]
            call(path,code=409,port=port)
        else:
            assert state["status"]=="done"
            assert equal(call(path,port=port),json.loads(Path("fixtures/expected.json").read_text()))
    print("OK")
