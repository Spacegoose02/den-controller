#!/usr/bin/env python3
"""Tries the OpenWrt undo helper on a real OpenWrt in a virtual machine.

    openwrt.py build 25.12     make a disk from OpenWrt's official Docker image
    openwrt.py ports 25.12     start it, paste the commands, and try changes with real traffic
    openwrt.py undo 25.12      the same, for losing the connection, the power or the timer
    openwrt.py start 25.12     only start it, for TestOpenWrtLab in internal/plugin

It runs as root on a Linux computer with Docker, Go, QEMU, zstd and an Ubuntu
kernel: KERNEL names its folder, which holds boot/vmlinuz-* and lib/modules
(from the packages linux-image-* and linux-modules-*). The device has three
ports. eth0 leads to this script, and eth1 and eth2 to tap devices here.
Everything lands in WORK. Each one takes about seven minutes.
"""
import glob, json, os, re, socket, struct, subprocess, sys, time, urllib.request

WORK, KERNEL = os.environ.get("WORK", "/tmp/den-openwrt"), os.environ.get("KERNEL", "/tmp/den-openwrt/kernel")
REPO = os.path.realpath(os.path.join(os.path.dirname(__file__), "../../.."))
MODULES = """llc stp garp mrp 8021q bridge nfnetlink libcrc32c nf_defrag_ipv4 nf_defrag_ipv6 nf_conntrack nf_nat nf_tables
nf_reject_ipv4 nf_reject_ipv6 nf_reject_inet nft_ct nft_masq nft_nat nft_chain_nat nft_reject nft_reject_inet nft_reject_ipv4
nft_reject_ipv6 nf_log_syslog nft_log nft_limit nft_fib nft_fib_inet nft_fib_ipv4 nft_fib_ipv6""".split()


def sh(command, **more):
    return subprocess.run(command, shell=True, check=True, text=True, capture_output=True, **more).stdout


def build(version):
    os.makedirs(WORK, exist_ok=True)
    disk, at = f"{WORK}/{version}.img", f"{WORK}/{version}"
    sh(f"rm -f {disk}; truncate -s 300M {disk}; mkfs.ext4 -q {disk}; mkdir -p {at}; mount -o loop {disk} {at}")
    try:
        copy = ("for d in bin etc lib lib64 root sbin usr www; do [ ! -e /$d ] || cp -a /$d /out/; done; ln -s tmp /out/var; "
                "mkdir -p /out/dev /out/proc /out/sys /out/tmp /out/mnt /out/overlay /out/rom")
        sh(f"docker run --rm -v {at}:/out openwrt/rootfs:x86-64-openwrt-{version} sh -c '{copy}'")
        sh(f"rm -f {at}/etc/resolv.conf {at}/etc/hosts {at}/etc/hostname; ln -s /tmp/resolv.conf {at}/etc/resolv.conf")
        release = os.path.basename(glob.glob(f"{KERNEL}/lib/modules/*")[0])
        there = f"{at}/lib/modules/{release}"
        os.makedirs(there)
        with open(f"{at}/etc/modules-boot.d/00-lab", "w") as f:
            for name in MODULES:
                for m in glob.glob(f"{KERNEL}/lib/modules/**/{name}.ko*", recursive=True)[:1]:
                    sh(f"zstd -qdf {m} -o {there}/{name}.ko" if m.endswith(".zst") else f"cp {m} {there}/")
                    f.write(name + "\n")
        with open(f"{at}/etc/config/network", "w") as f:
            f.write("""config interface 'loopback'
	option device 'lo'
	option proto 'static'
	option ipaddr '127.0.0.1'
	option netmask '255.0.0.0'

config device
	option name 'br-lan'
	option type 'bridge'
	list ports 'eth0'
	list ports 'eth1'
	list ports 'eth2'

config interface 'lan'
	option device 'br-lan'
	option proto 'static'
	option ipaddr '192.168.1.1'
	option netmask '255.255.255.0'
""")
    finally:
        sh(f"umount {at}")


class Device:
    def __init__(self, version):
        self.version, n = version, version[:2]
        self.port, self.taps = 8100 + int(n), {"eth1": f"den{n}a", "eth2": f"den{n}b"}
        self.console, self.password, self.vm = f"{WORK}/{version}.console", "", None

    def start(self):
        kernel = glob.glob(f"{KERNEL}/boot/vmlinuz-*")[0]
        nic = lambda i, net: ["-netdev", f"{net},id=n{i}", "-device", f"virtio-net-pci,netdev=n{i},mac=52:54:00:00:{self.version[:2]}:0{i + 1}"]
        tap = lambda name: f"tap,ifname={name},script=no,downscript=no"
        for t in self.taps.values():
            if not os.path.exists("/sys/class/net/" + t):
                sh(f"ip tuntap add {t} mode tap")
        self.vm = subprocess.Popen([
            "qemu-system-x86_64", "-M", "q35", "-m", "256", "-kernel", kernel, "-display", "none",
            "-append", "root=/dev/vda rw init=/sbin/init console=ttyS0 net.ifnames=0 panic=5",
            "-drive", f"file={WORK}/{self.version}.img,format=raw,if=virtio,cache=writethrough",
            "-serial", f"unix:{self.console},server,nowait",
            *nic(0, f"user,net=192.168.1.0/24,host=192.168.1.2,hostfwd=tcp:127.0.0.1:{self.port}-192.168.1.1:80"),
            *nic(1, tap(self.taps["eth1"])), *nic(2, tap(self.taps["eth2"]))], start_new_session=True)
        time.sleep(2)
        for t in self.taps.values():
            sh(f"ip link set {t} up")

    def power_cut(self):
        self.vm.kill()
        self.vm.wait()
        self.start()

    def run(self, command, wait=20):
        """Runs a command at the console and returns what it prints."""
        s = socket.socket(socket.AF_UNIX)
        s.connect(self.console)
        s.settimeout(0.5)
        s.sendall(b"\n")
        time.sleep(0.3)
        s.sendall(f'echo BE""GIN; {command}; echo E""ND\n'.encode())
        got, end = b"", time.time() + wait
        while time.time() < end and not re.search(rb"BEGIN\r?\n.*END\r?\n", got, re.S):
            try:
                got += s.recv(65536)
            except socket.timeout:
                pass
        m = re.search(r"BEGIN\n(.*)END\n", got.decode(errors="replace").replace("\r", ""), re.S)
        return m[1] if m else ""

    def call(self, session, obj, method, **args):
        body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": "call", "params": [session, obj, method, args]}).encode()
        req = urllib.request.Request(f"http://127.0.0.1:{self.port}/ubus", body, {"Content-Type": "application/json"})
        with urllib.request.urlopen(req, timeout=6) as r:
            return json.load(r).get("result", [6])

    def helper(self, method, **args):
        login = self.call("0" * 32, "session", "login", username="den-control", password=self.password)
        return self.call(login[1]["ubus_rpc_session"], "den-switch", method, **args)[1]

    def look(self):
        try:
            s = self.helper("state")
            return s if s["status"] == "ok" else None
        except (OSError, IndexError, KeyError, ValueError):
            return None

    def stable(self, good, wait):
        """Waits for a state that is still there a moment later: the firewall of the device loads last."""
        end = time.time() + wait
        while time.time() < end:
            for _ in range(2):
                s = self.look()
                if not s or not all(b["live"] for b in s["bridges"]) or not good(s):
                    break
                time.sleep(3)
            else:
                return s
            time.sleep(0.5)
        return None

    def live(self):
        return self.stable(lambda s: True, 60)

    def ended(self, change, how, wait=60):
        return self.stable(lambda s: not s["open"] and s["last"] and s["last"]["id"] == change and s["last"]["result"] == how, wait)

    def try_(self, **change):
        r = self.helper("try", bridge="br-lan", **change)
        return r["id"] if r["status"] == "ok" else None

    def config(self):
        got = ""
        while not got:  # the first key after a start only opens the console
            got = self.run("sha256sum /etc/config/network")
        return got

    def passes(self, a, a_tag, b, b_tag):
        """Whether a frame into port a comes out of port b with this tag. None stands for any, 0 for no tag."""
        r = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
        r.bind((self.taps[b], 3))
        r.settimeout(0.2)
        r.setsockopt(263, 8, 1)  # PACKET_AUXDATA, which holds a tag that this kernel took off
        s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW)
        s.bind((self.taps[a], 0))
        mark, seen = os.urandom(8), set()
        frame = b"\xff" * 6 + b"\x02\0\0\0\0" + a[-1].encode() + (struct.pack("!HH", 0x8100, a_tag) if a_tag else b"") + b"\x88\xb5" + mark + bytes(46)
        for _ in range(4):
            s.send(frame)
            end = time.time() + 0.3
            while time.time() < end:
                try:
                    d, extra, _, _ = r.recvmsg(2048, 256)
                except socket.timeout:
                    continue
                if mark not in d:
                    continue
                tag = struct.unpack("!H", d[14:16])[0] & 4095 if d[12:14] == b"\x81\0" else 0
                for _, kind, c in extra:
                    if kind == 8 and struct.unpack("=I", c[:4])[0] & 16:
                        tag = struct.unpack("=H", c[16:18])[0] & 4095
                seen.add(tag)
        return bool(seen) if b_tag is None else b_tag in seen


def install(d):
    out = f"{WORK}/{d.version}.sh"
    sh("go test -count=1 -run '^TestOpenWrtCommands$' ./internal/undo", cwd=REPO, env={**os.environ, "DEN_LAB_COMMANDS": out})
    s = socket.socket(socket.AF_UNIX)
    s.connect(d.console)
    s.settimeout(1)
    s.sendall(b"\n")
    time.sleep(1)
    got, end = b"", time.time() + 240
    with open(out, "rb") as f:
        text = f.read()
    while time.time() < end and not re.search(rb"\nPassword: [0-9a-f]{40}\r?\n", got):
        try:
            if text:  # a console is slower than SSH, so don't fill it up
                s.sendall(text[:512])
                text = text[512:]
            got += s.recv(65536)
        except socket.timeout:
            pass
    m = re.search(rb"\nPassword: ([0-9a-f]{40})", got)
    if not m:
        sys.exit("The commands didn't work:\n" + got.decode(errors="replace")[-1500:])
    d.password = m[1].decode()
    if not d.live():  # rpcd has just started again
        sys.exit("The helper doesn't answer")


results = []


def check(name, good):
    results.append(bool(good))
    print("ok  " if good else "FAIL", name, flush=True)


def ports(d):
    keep = lambda change: d.live() and d.helper("keep", id=change)["status"] == "ok"
    first = d.config()
    c = d.try_(do="start")
    check("VLANs are set up, and it still answers", d.live())
    check("ports still reach each other", d.passes("eth1", 0, "eth2", 0))
    check("a second change has to wait", d.try_(do="add", vlan=20) is None)
    d.helper("undo", id=c)
    check("undo", d.ended(c, "undone") and d.config() == first)
    check("keep", keep(d.try_(do="start")) and keep(d.try_(do="add", vlan=20)))

    c = d.try_(do="port", port="eth2", untagged=20)
    check("a port in another VLAN is cut off from the first", d.live() and not d.passes("eth1", 0, "eth2", None))
    d.helper("undo", id=c)
    check("and back after an undo", d.ended(c, "undone") and d.passes("eth1", 0, "eth2", 0))
    check("trunk", keep(d.try_(do="port", port="eth2", tagged=[20])) and keep(d.try_(do="port", port="eth1", untagged=20)))
    check("a VLAN leaves with its tag", d.passes("eth1", 0, "eth2", 20))
    check("and loses it at a plain port", d.passes("eth2", 20, "eth1", 0))
    check("nothing without the tag gets in", not d.passes("eth2", 0, "eth1", None))

    before, quick = d.config(), []
    for vlan in (30, 31, 32, 33):  # one right after the other
        c = d.try_(do="add", vlan=vlan)
        quick.append(d.live())
        d.helper("undo" if vlan % 2 else "keep", id=c)
        while not (s := d.look()) or s["open"]:
            pass
    check("changes in quick succession are all used", all(quick) and d.live())
    for vlan in (30, 32):
        keep(d.try_(do="remove", vlan=vlan))
    check("and leave nothing behind", d.config() == before)

    for bad in [{"do": "port", "port": "eth9", "untagged": 1}, {"do": "port", "port": "eth1", "untagged": 77}, {"do": "port", "port": "eth1", "tagged": ["1;reboot"]},
                {"do": "add", "vlan": 5000}, {"do": "remove", "vlan": 1}, {"do": "start"}, {"do": "wipe"}]:
        check(f"refused: {bad}", d.try_(**bad) is None)


def undo(d):
    if not d.live()["bridges"][0]["vlans"]:
        d.try_(do="start")
        d.helper("keep", id=d.live()["open"]["id"])
    before = d.config()
    c = d.try_(do="port", port="eth0", tagged=[1])
    time.sleep(14)
    check("a change that cuts this script off", d.look() is None)
    check("goes by itself", d.ended(c, "expired", 150) and d.config() == before)
    check("and can't be kept any more", d.helper("keep", id=c)["status"] == "failed")
    c = d.try_(do="port", port="eth0", tagged=[1])
    time.sleep(6)
    d.power_cut()
    check("a power cut while cut off", d.ended(c, "restarted", 120) and d.config() == before)
    c = d.try_(do="add", vlan=30)
    d.power_cut()
    check("a power cut right after a change", d.ended(c, "restarted", 120) and d.config() == before)
    c = d.try_(do="add", vlan=30)
    d.live()
    d.run('kill -9 $(pgrep -f "den-switch watch"); service rpcd restart')
    check("the timer survives a crash", d.ended(c, "expired", 150) and d.config() == before)


if __name__ == "__main__":
    if len(sys.argv) != 3 or sys.argv[1] not in ("build", "start", "ports", "undo"):
        sys.exit(__doc__)
    what, version = sys.argv[1:]
    if what == "build":
        build(version)
        sys.exit()
    device = Device(version)
    device.start()
    passed = False
    try:
        time.sleep(50)
        install(device)
        print(f"DEN_LAB_OPENWRT=http://127.0.0.1:{device.port} DEN_LAB_PASSWORD={device.password}", flush=True)
        if what != "start":
            {"ports": ports, "undo": undo}[what](device)
            print(f"{sum(results)} of {len(results)} passed")
        passed = all(results)
    finally:
        if what != "start" or not device.password:
            device.vm.kill()
    sys.exit(not passed)
