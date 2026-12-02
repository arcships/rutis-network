#!/usr/bin/env python3
"""Run one SDK endpoint of host_matrix_test.go on a booted simulator."""
from contextlib import ExitStack
import json
import os
from pathlib import Path
import plistlib
import signal
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlsplit


def stop_process(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=4)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()


def swift(fixture):
    original = Path(os.environ["RCP_XCTESTRUN"])
    plist = plistlib.loads(original.read_bytes())

    def configure(value):
        if isinstance(value, dict):
            if "TestBundlePath" in value:
                env = value.setdefault("EnvironmentVariables", {})
                env["RCP_FIXTURE"] = str(fixture)
                if sibling := os.environ.get("RCP_SIBLING_FIXTURE"):
                    env["RCP_SIBLING_FIXTURE"] = sibling
            for child in value.values():
                configure(child)
        elif isinstance(value, list):
            for child in value:
                configure(child)

    configure(plist)
    # __TESTROOT__ is relative to the xctestrun file.
    with tempfile.NamedTemporaryFile(dir=original.parent, suffix=".xctestrun") as run:
        plistlib.dump(plist, run)
        run.flush()
        proc = subprocess.Popen([
            "xcodebuild", "-xctestrun", run.name, "-destination",
            "platform=iOS Simulator,id=" + os.environ["RCP_IOS_UDID"],
            "-parallel-testing-enabled", "NO",
            "-only-testing:RutisRCPHostTests/InteropTests/testHostPeer", "test-without-building",
        ])
        try:
            return proc.wait()
        finally:
            stop_process(proc)


def kotlin(fixture):
    fixtures = [fixture]
    if sibling := os.environ.get("RCP_SIBLING_FIXTURE"):
        fixtures.append(Path(sibling))
    case = (fixture.parent.parent if len(fixtures) == 2 else fixture.parent).name
    package = "arcships.rcp.host.test"
    adb = ["adb", "-s", os.environ["RCP_ANDROID_SERIAL"]]
    shell = ["exec-out", "run-as", package]
    cache = "cache/" + case

    def call(args, **kwargs):
        return subprocess.run(adb + args, capture_output=True, check=True, **kwargs).stdout

    with ExitStack() as cleanup:
        endpoints = []
        for index, path in enumerate(fixtures):
            config = json.loads(path.read_bytes())
            local = path.parent
            remote = cache + ("/sibling" if index else "")
            call(shell + ["mkdir", "-p", remote])
            if index == 0:
                cleanup.callback(call, shell + ["rm", "-rf", cache])
            call(["shell", "-T", "run-as", package, "tee", remote + "/fixture.json"], input=path.read_bytes())
            listening = config["mode"] == "listen"
            if not listening:
                port = "tcp:" + str(urlsplit(config["address"]).port)
                call(["reverse", "--no-rebind", port, port])
                cleanup.callback(subprocess.run, adb + ["reverse", "--remove", port], check=False)
            markers = {"kotlin.connected", "kotlin.installed", "kotlin.done"}
            if "restart" in config:
                markers.add("denied")
            if listening:
                markers.add("address")
            if len(fixtures) == 2:
                markers.add("B-passed" if index else "A-ended")
            endpoints.append((local, remote, markers, set()))

        with tempfile.TemporaryFile() as output:
            proc = subprocess.Popen(adb + [
                "shell", "am", "instrument", "-w", "-e", "case", case, "-e", "class",
                "arcships.rcp.host.DeviceTest", package + "/androidx.test.runner.AndroidJUnitRunner",
            ], stdout=output, stderr=subprocess.STDOUT)
            try:
                while proc.poll() is None:
                    for local, remote, pending, sent in endpoints:
                        for name in list(pending):
                            raw = subprocess.run(adb + shell + ["cat", remote + "/" + name], capture_output=True).stdout
                            if name == "address" and raw.startswith(b"ws://127.0.0.1:"):
                                device = "tcp:" + str(urlsplit(raw.decode()).port)
                                host_port = call(["forward", "tcp:0", device]).strip().decode()
                                cleanup.callback(subprocess.run, adb + ["forward", "--remove", "tcp:" + host_port], check=False)
                                raw = ("ws://127.0.0.1:" + host_port + "/pair").encode()
                            elif name == "denied" and raw.isdigit():
                                pass
                            elif name == "A-ended":
                                try:
                                    json.loads(raw)
                                except ValueError:
                                    continue
                            elif raw != b"ok":
                                continue
                            tmp = local / (name + ".partial")
                            tmp.write_bytes(raw)
                            tmp.replace(local / name)
                            pending.remove(name)
                        for name in ("turn", "revoke-A", "check-B", "reissue", "stop"):
                            if name not in sent and (local / name).exists():
                                call(shell + ["touch", remote + "/" + name])
                                sent.add(name)
                    time.sleep(0.1)
                output.seek(0)
                result = output.read()
                sys.stdout.buffer.write(result)
                return 0 if proc.returncode == 0 and b"OK (1 test)" in result else 1
            finally:
                if proc.poll() is None:
                    subprocess.run(adb + ["shell", "am", "force-stop", package], check=False)
                    stop_process(proc)


if __name__ == "__main__":
    # Forward cancellation from the Go test through our finally blocks.
    signal.signal(signal.SIGTERM, signal.default_int_handler)
    sys.exit({"swift": swift, "kotlin": kotlin}[sys.argv[1]](Path(os.environ["RCP_FIXTURE"])))
