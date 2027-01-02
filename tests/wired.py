"""Exercise wired and wireless isolation with the proxy in disposable namespaces."""
from pathlib import Path
import os
import subprocess as sp
import sys
import time


def run(*cmd, stdin=None):
    return sp.check_output(cmd, input=stdin, text=True).strip()


def nft(batch):
    run("nft", "-f", "-", stdin=batch)


def endpoint(router, address, peer, client, jobs):
    proc = sp.Popen(["unshare", "-n", "sleep", "60"])
    jobs.append(proc)
    ns = ["nsenter", "-t", str(proc.pid), "-n"]
    for _ in range(100):
        if os.readlink("/proc/self/ns/net") != os.readlink(f"/proc/{proc.pid}/ns/net"):
            break
        time.sleep(.01)
    else:
        raise RuntimeError("no endpoint namespace")
    run("ip", "link", "add", router, "type", "veth", "peer", "name", peer, "netns", str(proc.pid))
    for prefix, name, addr in [([], router, address), (ns, peer, client)]:
        run(*prefix, "ip", "addr", "add", addr + "/24", "dev", name)
        run(*prefix, "ip", "link", "set", name, "up")
    run(*ns, "ip", "route", "add", "default", "via", address)
    return ns


def check(jobs):
    if run("ip", "-o", "link").count("\n") or run("nft", "list", "ruleset"):
        raise RuntimeError("expected fresh namespace")
    root = Path(__file__).resolve().parents[1]/"files/usr/share/axgate"
    rules = (root/"wired.nft").read_text()
    proxy = (root/"lan.nft").read_text()
    Path("/proc/sys/net/ipv4/ip_forward").write_text("1\n")
    lan = endpoint("br-lan", "192.168.22.1", "client", "192.168.22.2", jobs)
    wan = endpoint("wan", "192.168.5.2", "hotel", "192.168.5.1", jobs)
    run(*lan, "ip", "addr", "add", "192.168.22.3/24", "dev", "client")
    run(*wan, "ip", "addr", "add", "198.51.100.1/32", "dev", "hotel")
    run("ip", "route", "add", "default", "via", "192.168.5.1")
    mac = run(*lan, "ip", "-o", "link", "show", "client").split("link/ether ")[1].split()[0]
    nft("""
table inet fw4 {
 chain dns {
  type nat hook prerouting priority dstnat; policy accept;
  iifname "br-lan" udp dport 53 redirect to :53
  iifname "wan" tcp dport 8000 dnat ip to 192.168.22.2:80
 }
 chain nat {
  type nat hook postrouting priority srcnat; policy accept;
  oifname "wan" masquerade
 }
}
""")
    for ns in [wan, lan]:
        jobs.append(sp.Popen([*ns, sys.executable, "-c", """
import select,socket
sockets=[]
for port in [80,22,443,53]:
 s=socket.socket(type=socket.SOCK_DGRAM if port==53 else socket.SOCK_STREAM)
 s.bind(('',port))
 if port!=53:s.listen(10)
 sockets.append(s)
while True:
 for s in select.select(sockets,[],[])[0]:
  if s.type==socket.SOCK_DGRAM:
   data,peer=s.recvfrom(64)
   s.sendto(data,peer)
  else:s.accept()[0].close()
"""]))
    time.sleep(.1)

    def expect(ok, host="192.168.5.1", port=80, source="192.168.22.2", ns=lan):
        got = run(*ns, sys.executable, "-c", """
import socket,sys
host,port,source=sys.argv[1:]
port=int(port)
s=socket.socket(type=socket.SOCK_DGRAM if port==53 else socket.SOCK_STREAM)
s.settimeout(.28)
s.bind((source,0))
try:
 s.connect((host,port))
 if port==53:
  s.send(b'hello')
  assert s.recv(64)==b'hello'
 print('pass')
except OSError:print('block')
""", host, str(port), source)
        if (got == "pass") != ok:
            raise AssertionError(f"{source} -> {host}:{port} unexpectedly {got}")

    public = "198.51.100.1"
    inbound = ("192.168.5.2", 8000, "192.168.5.1", wan)
    nft(rules)
    expect(True, public)
    expect(False)
    expect(False, *inbound)
    nft('add element inet axwired home { "wan" timeout 2s }\n')
    expect(True)
    expect(True, *inbound)
    time.sleep(2.1)
    expect(False)
    expect(False, *inbound)
    nft(proxy)
    expect(False, public)
    expect(False)
    nft(rules+f"""
add element inet axwired login {{ 192.168.22.2 . {mac} timeout 4s }}
add rule inet axwired portal_dns ct mark set 0x18a0 dnat ip to 192.168.5.1
""")
    expect(True)
    expect(True, public, 443)
    expect(True, "192.168.22.1", 53)
    expect(False, port=22)
    expect(False, source="192.168.22.3")
    expect(False, public, source="192.168.22.3")
    expect(False, "192.168.22.1", 53, "192.168.22.3")
    expect(False, *inbound)
    time.sleep(4.1)
    expect(False)
    expect(False, public)
    expect(False, "192.168.22.1", 53)
    nft("destroy table inet axgate\n")
    expect(True, public)
    expect(False)
    # Model a separate WWAN zone. The marker skips only its private-address
    # restriction. The LAN guard, NAT, peer identity and lease are all real.
    run("ip", "link", "set", "wan", "name", "phy0-sta0")
    index = int(run("ip", "-o", "link", "show", "phy0-sta0").split(":")[0])
    nft(rules + proxy + """
add chain inet fw4 forward { type filter hook forward priority filter; policy accept; }
add rule inet fw4 forward iifname "br-lan" oifname "phy0-sta0" ip daddr 192.168.0.0/16 meta mark != 0x18a1 reject
add rule inet fw4 nat oifname "phy0-sta0" masquerade
""")
    expect(False)
    expect(False, public)
    def grant(ifindex, seconds, client=mac):
        nft(rules + f"""
add element inet axwired wifi_login {{ 192.168.22.2 . {client} timeout {seconds}s }}
add element inet axwired wifi_dev {{ {ifindex} timeout {seconds}s }}
add rule inet axwired wifi_dns ct mark set 0x18a1 dnat ip to 192.168.5.1
""")
    grant(index+1, 15)
    expect(False)
    expect(False, "192.168.22.1", 53)
    grant(index, 15, "02:00:00:00:00:50" if mac != "02:00:00:00:00:50" else "02:00:00:00:00:51")
    expect(False)
    expect(False, "192.168.22.1", 53)
    grant(index, 4)
    expect(True)
    expect(True, public, 443)
    expect(False, port=22)
    expect(False, source="192.168.22.3")
    expect(True, "192.168.22.1", 53)
    expect(False, "192.168.22.1", 53, "192.168.22.3")
    time.sleep(4.1)
    expect(False)
    expect(False, public)
    expect(False, "192.168.22.1", 53)
    grant(index, 30)
    expect(True)
    # Reuse the same UDP tuple. Conntrack retains its NAT binding after
    # revocation, so a check using only a new source port would miss leaks.
    held = sp.Popen([*lan, sys.executable, "-u", "-c", """
import socket,sys
s=socket.socket(type=socket.SOCK_DGRAM)
s.bind(('192.168.22.2',0))
s.settimeout(1)
s.connect(('192.168.22.1',53))
s.send(b'first')
if s.recv(64)!=b'first':sys.exit(2)
print('ready')
if sys.stdin.readline().strip()!='continue':sys.exit(3)
try:
 s.send(b'second')
 s.recv(64)
except OSError:sys.exit(0)
sys.exit(4)
"""], stdin=sp.PIPE, stdout=sp.PIPE, text=True)
    jobs.append(held)
    if held.stdout.readline().strip() != "ready":
        raise AssertionError("no initial portal DNS reply")
    nft(rules)
    held.communicate("continue\n", timeout=4)
    if held.returncode:
        raise AssertionError("existing DNS binding outlived portal authorization")
    expect(False)
    print("Isolated WWAN portal, wrong interface, single peer, DNS, timeout and revocation passed")
    print("Isolated wired network, inbound DNAT, home expiry, proxy, single-device login and DNS passed")


if __name__ == "__main__":
    sp.run(["unshare", "-Urn", sys.executable, "-B", "-c", """
from wired import check
jobs=[]
try:check(jobs)
finally:
 for p in jobs:p.terminate()
 for p in jobs:p.wait()
"""], cwd=Path(__file__).resolve().parent, check=True)
