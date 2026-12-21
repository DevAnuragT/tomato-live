"""Split the simulator's initial simultaneous pings from later five-second bursts."""
import json
import math
import sys

with open(sys.argv[1]) as f:
    latencies = [row["ms"] for row in map(json.loads,f) if row["kind"] == "location" and row["status"] == 200]
size = int(sys.argv[2])
groups = []
for offset in range(0,len(latencies),size):
    times = sorted(latencies[offset:offset+size])
    groups.append({"burst":offset//size, "count":len(times),
                   "p50_ms":times[math.ceil(.5*len(times))-1],
                   "p95_ms":times[math.ceil(.95*len(times))-1],
                   "max_ms":max(times)})
print(json.dumps(groups,indent=2))
