from demo import call, wait
from pathlib import Path
import sys, time
from concurrent.futures import ThreadPoolExecutor

port = int(sys.argv[1])
body = Path("fixtures/access.jsonl").read_bytes()
ids = [call("/jobs", body, 202, port)["id"] for _ in range(3)]
time.sleep(.25)
def status(job):
    return call(f"/jobs/{job}", port=port)["status"]
print(ids, list(map(status,ids)))
call(f"/jobs/{ids[-1]}/report",code=409,port=port)
with ThreadPoolExecutor(10) as pool:
    list(pool.map(status,ids*10))
print(call("/stats",port=port-2020))
for job in ids:
    assert wait(job,port)["status"]=="done"
