"""Record docs/demo.cast: a worker node fails during training.

Runs real commands against the kind cluster and stores their output with
the time it arrived, in asciinema's v2 format. Only the typing of the
commands is simulated. Pauses longer than 2 s are shortened on playback
(idle_time_limit); the recorded times are the real ones.

    python hack/record_demo.py            needs make dev-up workload-images deploy
    asciinema play docs/demo.cast
"""

import json
import os
import subprocess
import sys
import time

NS = "tenant-research-a"
JOB = "train-demo"
OUT = "docs/demo.cast"
CTL = os.path.join("bin", "nexusctl.exe" if os.name == "nt" else "nexusctl")

events = []
start = time.monotonic()


def emit(text):
    events.append([round(time.monotonic() - start, 3), "o", text.replace("\n", "\r\n")])
    sys.stdout.buffer.write(text.encode())
    sys.stdout.flush()


def say(text):
    emit(f"\x1b[2m# {text}\x1b[0m\n")
    time.sleep(1.5)


def run(shown):
    """Show the command as typed, run it, and record its output."""
    emit("$ ")
    for ch in shown:
        emit(ch)
        time.sleep(0.02)
    emit("\n")
    argv = shown.split()
    if argv[0] == "nexusctl":
        argv[0] = CTL
    p = subprocess.Popen(argv, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    for line in p.stdout:
        emit(line.decode("utf-8").replace("\r\n", "\n"))
    if p.wait() != 0:
        raise SystemExit(f"{shown}: exit code {p.returncode}")
    time.sleep(1.5)


def kubectl(*args):
    return subprocess.run(["kubectl", "-n", NS, *args], capture_output=True, encoding="utf-8").stdout


def status():
    out = kubectl("get", "aijob", JOB, "-o", "json")
    return json.loads(out).get("status", {}) if out else {}


def wait(what, ok, timeout=400):
    end = time.monotonic() + timeout
    while not ok():
        if time.monotonic() > end:
            raise SystemExit(f"timed out waiting for {what}")
        time.sleep(1)


def main():
    subprocess.run(["go", "build", "-o", "bin/", "./cmd/nexusctl"], check=True)
    kubectl("delete", "aijob", JOB, "--ignore-not-found", "--wait=true")
    os.environ["NEXUS_LANG"] = "ja"
    global start
    start = time.monotonic()
    paused = None
    try:
        say("Train a model with a checkpoint after every epoch (NEXUS_LANG=ja)")
        run("nexusctl submit -f deploy/samples/node-loss-demo.yaml")
        wait("epoch 3", lambda: "epoch 3/" in kubectl("logs", f"job/{JOB}-a1", "-c", "workload"))
        run(f"nexusctl get -n {NS}")
        run(f"nexusctl logs {JOB} -n {NS}")
        node = status()["attempts"][0]["node"]
        say("Now its worker node stops responding")
        paused = node
        run(f"docker pause {node}")
        say("Kubernetes gives up on the node after about 80 seconds")
        wait("the failure to be noticed", lambda: status().get("phase") == "BackoffWaiting")
        run(f"nexusctl explain {JOB} -n {NS}")
        wait("attempt 2", lambda: "resumed from" in kubectl("logs", f"job/{JOB}-a2", "-c", "workload"))
        say("Attempt 2 runs on the other worker")
        run(f"nexusctl get -n {NS}")
        run(f"docker unpause {node}")
        paused = None
        wait("success", lambda: status().get("phase") == "Succeeded")
        run(f"nexusctl logs {JOB} -n {NS}")
        run(f"nexusctl explain {JOB} -n {NS}")
    finally:
        if paused:
            subprocess.run(["docker", "unpause", paused])
    header = {"version": 2, "width": 120, "height": 32, "timestamp": int(time.time() - (time.monotonic() - start)),
              "idle_time_limit": 2, "title": "NexusCompute: training survives the loss of a worker node"}
    with open(OUT, "w", encoding="utf-8", newline="\n") as f:
        for item in [header, *events]:
            f.write(json.dumps(item, ensure_ascii=False) + "\n")
    print(f"wrote {OUT}: {events[-1][0]:.0f} s, {len(events)} events")


if __name__ == "__main__":
    main()
