"""Read one Linux guest sample as the unprivileged SSH user."""
import json
import os
import sys
import time


def cpu():
    # guest and guest_nice are already included in user and nice.
    with open("/proc/stat") as stats:
        ticks = list(map(int, stats.readline().split()[1:9]))
        count = sum(row.startswith("cpu") for row in stats)
    return sum(ticks), ticks[3] + ticks[4], count


def storage(path):
    fs = os.statvfs(path)
    return dict(total=fs.f_blocks * fs.f_frsize,
                used=(fs.f_blocks - fs.f_bfree) * fs.f_frsize,
                available=fs.f_bavail * fs.f_frsize)


start, idle, _ = cpu()
time.sleep(0.5)
end, now_idle, count = cpu()
busy = (end - start) - (now_idle - idle)
with open("/proc/meminfo") as info:
    mem = {row.split()[0]: int(row.split()[1]) * 1024 for row in info}
total, available = mem["MemTotal:"], mem["MemAvailable:"]
with open("/proc/uptime") as uptime:
    seconds = int(float(uptime.read().split()[0]))
sample = dict(cpuPercent=100 * busy / (end - start), cpus=count,
              load=os.getloadavg()[0], uptimeSeconds=seconds,
              memory=dict(total=total, used=total - available, available=available),
              system=storage("/"))
# An unmounted /data directory reports the root filesystem a second time.
if sys.argv[1] == "sandbox" and os.path.ismount("/data"):
    sample["workspace"] = storage("/data")
print(json.dumps(sample))
