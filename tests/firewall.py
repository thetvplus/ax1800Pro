"""Exercise the fw4 SYN budgets in disposable network namespaces."""
import json
import shutil
import socket
import subprocess
import sys
from pathlib import Path


def run(*args, stdin=None):
    return subprocess.check_output(args, text=True, input=stdin)


def check():
    # Never rename an interface or load rules in the calling namespace.
    if socket.if_nameindex() != [(1, "lo")] or run("nft", "list", "ruleset").strip():
        raise SystemExit("Expected a fresh, isolated network namespace")
    run("ip", "link", "set", "lo", "name", "br-lan")
    run("ip", "link", "set", "br-lan", "up")
    root = Path(__file__).resolve().parents[1]
    include = (root/"files/usr/share/nftables.d/chain-pre/syn_flood/20-axgate.nft").read_text()
    # Model the pinned fw4 template ordering. The second loopback address
    # stands in for traffic marked by axgate's prerouting hook.
    rules = """
table inet fw4
delete table inet fw4
table inet fw4 {
 chain input {
  type filter hook input priority 0; policy accept;
  ip daddr 127.0.0.2 meta mark set 0x1800
  tcp flags & (fin | syn | rst | ack) == syn jump syn_flood
  tcp flags & (fin | syn | rst | ack) == syn counter
 }
 set syn_flood_rate {
  type ifname
  flags dynamic,timeout
  timeout 1m
 }
 chain syn_flood {
  @include@
  add @syn_flood_rate { iifname limit rate 25/second burst 50 packets } counter return
  counter drop
 }
}
"""

    def counters(chain):
        table = json.loads(run("nft", "-j", "list", "chain", "inet", "fw4", chain))
        return [e["counter"]["packets"] for entry in table["nftables"]
                for e in entry.get("rule", {}).get("expr", []) if "counter" in e]

    def trial(extra, marked, plain, wan=None):
        run("nft", "-f", "-", stdin=rules.replace("@include@", extra))
        with socket.socket() as listener:
            listener.bind(("0.0.0.0", 0))
            listener.listen(300)
            port = listener.getsockname()[1]
            if wan:
                run(*wan, sys.executable, "-c", """
import socket, sys
for _ in range(96):
    with socket.socket() as client:
        client.setblocking(False)
        client.connect_ex(('192.0.2.1', int(sys.argv[1])))
""", str(port))
                before = counters("syn_flood")
                if not before[-1]:
                    raise SystemExit("WAN budget was not exhausted")
            for host, count in [("127.0.0.2", marked), ("127.0.0.1", plain)]:
                for _ in range(count):
                    with socket.socket() as client:
                        client.setblocking(False)
                        client.connect_ex((host, port))
            passed, = counters("input")
            result = counters("syn_flood")
            if wan:
                passed -= sum(before[::2])
                result = [v - b for v, b in zip(result, before)]
            if sum(result) != marked + plain or passed != sum(result[::2]):
                raise SystemExit("Unexpected packet accounting or early policy bypass")
            return result

    old = trial("", 64, 1)
    new = trial(include, 64, 1)
    limited = trial(include, 240, 64)
    if not old[1] or new != [64, 0, 1, 0] or not limited[1] or not limited[3]:
        raise SystemExit(f"Unexpected SYN limits: {old}, {new}, {limited}")
    print(f"Isolated SYN pass/drop counts: stock {old}, separate {new}, above limits {limited}")
    if shutil.which("nsenter"):
        from wired import endpoint
        jobs = []
        try:
            wan = endpoint("wan", "192.0.2.1", "upstream", "192.0.2.2", jobs)
            if trial(include, 10, 30, wan) != [10, 0, 30, 0]:
                raise SystemExit("WAN traffic consumed a LAN budget")
            print("LAN management and TProxy budgets independent of WAN")
        finally:
            for job in jobs:
                job.terminate()
                job.wait()


if __name__ == "__main__":
    # Run in a fresh user + network namespace, even if invoked directly.
    subprocess.run(["unshare", "-Urn", sys.executable, "-B", "-c",
                    "from firewall import check; check()"],
                   cwd=Path(__file__).resolve().parent, check=True)
