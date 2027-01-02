"""Exercise the production TProxy path and warning stream on isolated loopback."""
import http.client
import json
import os
from pathlib import Path
import re
import socket
import socketserver
import ssl
import subprocess
import tempfile
import threading
import time


class Upstream(socketserver.StreamRequestHandler):
    def handle(self):
        self.connection.settimeout(4)
        if self.server.mode == "udp":
            # Decline the SOCKS5 handshake before UDP association.
            if self.connection.recv(256).startswith(b"\x05"):
                self.server.attempts += 1
                self.wfile.write(b"\x05\xff")
            return
        if not self.rfile.readline(1024).startswith(b"CONNECT "):
            return
        while self.rfile.readline(1024) not in (b"\r\n", b""):
            pass
        self.server.attempts += 1
        mode = self.server.mode
        if mode == "refused" or (mode == "recovered" and self.server.attempts == 1):
            self.wfile.write(b"HTTP/1.1 503 Unavailable\r\nContent-Length: 0\r\n\r\n")
            return
        self.wfile.write(b"HTTP/1.1 200 Connection Established\r\n\r\n")
        if self.connection.recv(4096).startswith(b"\x16"):
            self.server.hellos += 1
            if mode in ("alert", "recovered"):
                # Even a TLS alert is a reply. It must not count as silence.
                self.wfile.write(bytes.fromhex("15 03 03 00 02 02 28"))


class LogAPI(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.settimeout(20)
        self.sock.connect(self.path)


def ready(path):
    # The core can bind the socket before the proxy group is installed.
    api = LogAPI("localhost")
    api.path = str(path)
    try:
        api.request("GET", "/proxies/AX-OUT")
        response = api.getresponse()
        return response.status == 200 and json.load(response).get("now") == "AX-1"
    except (OSError, http.client.HTTPException):
        return False
    finally:
        api.close()


def observe(path, events, listening):
    api = LogAPI("localhost")
    api.path = str(path)
    try:
        # Use a successful connection through OTHER as a readiness barrier.
        # The controller can answer while TProxy is still dropping packets.
        api.request("GET", "/logs?level=info")
        response = api.getresponse()
        assert response.status == 200
        for line in response:
            entry = json.loads(line)
            message = entry["payload"]
            if message.startswith("[TCP]") and "using OTHER" in message:
                listening.set()
            if entry["type"] == "warning" and message.startswith(("AX-OUT miss", "[TCP] dial AX-OUT", "[UDP] dial AX-OUT")):
                events.append(message)
    except (OSError, http.client.HTTPException):
        pass
    finally:
        api.close()


def connect(ip):
    with socket.create_connection((ip, 443), timeout=8, source_address=("192.168.90.3", 0)) as conn:
        try:
            with ssl.create_default_context().wrap_socket(conn, server_hostname="test.example.org"):
                raise AssertionError("unexpected successful handshake")
        except (ssl.SSLError, ConnectionResetError):
            pass


def udp_failures(server, events):
    server.mode = "udp"
    for source, target, marker in (
        ("192.168.90.3", "192.0.2.12", True),
        ("127.0.0.1", "192.0.2.13", False),
        ("192.168.90.3", "192.168.90.3", False),
    ):
        events.clear()
        server.attempts = 0
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as client:
            client.bind((source, 0))
            client.sendto(b"check", (target, 443))
            # The final callback can follow a backoff after the last attempt.
            for _ in range(160):
                if events:
                    break
                time.sleep(0.05)
            assert server.attempts > 1 and len(events) == 1, (source, target, server.attempts, events)
            if marker:
                assert re.fullmatch(r"AX-OUT miss [0-9a-f]{16}", events[0])
            else:
                assert events[0].startswith("[UDP] dial AX-OUT")
            print("UDP", server.attempts, "attempts,", int(marker), "fault signals")


def exercise(tmp, server, udp=False):
    config = {
        "tproxy-port": 443, "allow-lan": True, "bind-address": "*", "ipv6": False,
        "external-controller-unix": "control.sock", "find-process-mode": "off",
        "log-level": "warning", "mode": "rule",
        "rules": ["IP-CIDR,192.0.2.15/32,OTHER,no-resolve", "MATCH,AX-OUT"],
        "proxies": [{"name": name, "type": "http", "server": "127.0.0.1",
                     "port": server.server_address[1]} for name in ("AX-1", "OTHER")],
        "proxy-groups": [{"name": "AX-OUT", "type": "select", "proxies": ["AX-1"]}],
    }
    if udp:
        config["proxies"][0].update(type="socks5", udp=True)
    Path(tmp, "config.yaml").write_text(json.dumps(config))
    process = subprocess.Popen([os.environ["TEST_MIHOMO"], "-d", tmp], stdout=subprocess.DEVNULL)
    try:
        control = Path(tmp, "control.sock")
        for _ in range(500):
            if control.is_socket() and ready(control):
                break
            assert process.poll() is None
            time.sleep(0.01)
        else:
            raise TimeoutError("proxy group did not become ready")
        events = []
        listening = threading.Event()
        reader = threading.Thread(target=observe, args=(control, events, listening), daemon=True)
        reader.start()
        server.mode = "alert"
        server.attempts = server.hellos = 0
        for _ in range(20):
            assert reader.is_alive()
            try:
                connect("192.0.2.15")
            except (ConnectionRefusedError, ConnectionResetError):
                pass
            if listening.wait(0.2):
                break
        else:
            raise TimeoutError("TProxy and event reader did not become ready")
        assert not events, events
        if udp:
            udp_failures(server, events)
            return
        for mode, suffixes, expected, distinct in (
            ("refused", [12], 1, 1),
            ("recovered", [12], 0, 0),
            ("silent", [12, 13, 14], 3, 3),
            ("silent", [12, 12, 12], 3, 1),
            ("silent", [15], 0, 0),
            ("alert", [12, 13, 14], 0, 0),
        ):
            events.clear()
            server.attempts = server.hellos = 0
            server.mode = mode
            for suffix in suffixes:
                connect("192.0.2." + str(suffix))
            time.sleep(0.2)
            assert reader.is_alive()
            assert server.hellos == (0 if mode == "refused" else len(suffixes))
            if mode in ("refused", "recovered"):
                assert server.attempts > 1
            assert all(re.fullmatch(r"AX-OUT miss [0-9a-f]{16}", e) for e in events)
            print(mode, server.attempts, "attempts,", len(events), "events,", len(set(events)), "targets")
            assert (len(events), len(set(events))) == (expected, distinct)
    finally:
        process.terminate()
        process.wait(timeout=5)


if __name__ == "__main__":
    if [name for _, name in socket.if_nameindex()] != ["lo"]:
        raise RuntimeError("expected isolated loopback")
    with tempfile.TemporaryDirectory() as tmp, socketserver.ThreadingTCPServer(("127.0.0.1", 0), Upstream) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            exercise(tmp, server)
            with tempfile.TemporaryDirectory() as udp_tmp:
                exercise(udp_tmp, server, udp=True)
        finally:
            server.shutdown()
