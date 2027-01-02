"""Run only in a private Linux network namespace with loopback up."""
import json
import os
from pathlib import Path
import signal
import socket
import subprocess
import tempfile
import time


def listener():
    for table in ("udp", "udp6"):
        path = Path("/proc/net", table)
        if not path.exists():
            continue
        for line in path.read_text().splitlines()[1:]:
            fields = line.split()
            if fields[1].endswith(":1ED7") and fields[3] == "07":
                return int(fields[4].split(":")[1], 16), int(fields[-1])
    return None


def wait_for(test, process):
    for _ in range(500):
        if process.poll() is not None:
            raise RuntimeError("proxy exited")
        if test():
            return
        time.sleep(0.01)
    raise TimeoutError("proxy did not reach expected state")


def burst(binary, size, count):
    with tempfile.TemporaryDirectory() as tmp:
        config = {"allow-lan": True, "bind-address": "*", "ipv6": False,
                  "log-level": "silent", "tproxy-port": 7895, "mode": "rule",
                  "rules": ["MATCH,REJECT"], "find-process-mode": "off"}
        Path(tmp, "config.yaml").write_text(json.dumps(config))
        p = subprocess.Popen([binary, "-d", tmp], stdout=subprocess.DEVNULL)
        try:
            wait_for(listener, p)
            # Only our isolated child is paused. This removes scheduler timing from the test.
            os.kill(p.pid, signal.SIGSTOP)
            _, status = os.waitpid(p.pid, os.WUNTRACED)
            if not os.WIFSTOPPED(status):
                raise RuntimeError("proxy did not pause")
            with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as tx:
                tx.connect(("127.0.0.1", 7895))
                buf = b"x" * size
                for _ in range(count):
                    tx.send(buf)
            time.sleep(0.01)
            queued, drops = listener()
            if not queued:
                raise RuntimeError("empty UDP receive queue")
            os.kill(p.pid, signal.SIGCONT)
            wait_for(lambda: listener()[0] == 0, p)
            return queued, drops
        finally:
            p.kill()
            p.wait()


if __name__ == "__main__":
    if [name for _, name in socket.if_nameindex()] != ["lo"] or listener():
        raise RuntimeError("expected isolated loopback with no existing listener")
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 512 << 10)
        capacity = sock.getsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF)
    if capacity < 1 << 20:
        print("Skipping UDP burst test on a host with a lower receive limit")
    else:
        queued, drops = burst(os.environ["TEST_MIHOMO"], 1200, 256)
        print(f"TProxy burst queued {queued} bytes, dropped {drops} packets")
        if drops:
            raise RuntimeError("unexpected TProxy receive drops")
