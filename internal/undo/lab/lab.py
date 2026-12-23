#!/usr/bin/env python3
"""Proves the undo helper on a real OPNsense. Only for a fresh test firewall that is cut off from everything else.

It runs on a computer with one network card in the firewall's LAN, called lan, and one in its WAN, called wan:
  lab.py update             brings the firewall up to the newest OPNsense of its series, through this computer
  lab.py prepare            sets both sides up and installs the helper
  lab.py test [times]       runs every test
  lab.py paste [times]      finds out how a long paste survives root's terminal
"""
import base64, hashlib, html.parser, http.cookiejar, json, os, re, select, shlex, socket, socketserver, ssl, subprocess, sys, threading, time, urllib.error, urllib.parse, urllib.request

FW, OUTSIDE = "192.168.1.1", "192.0.2.1"
HERE = os.path.dirname(os.path.abspath(__file__))
KEYS = "/root/den-lab-keys.json"
TLS = ssl.create_default_context()
TLS.check_hostname, TLS.verify_mode = False, ssl.CERT_NONE
SSH = ["-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=5"]


def sh(cmd, check=True):
    r = subprocess.run(cmd, shell=isinstance(cmd, str), capture_output=True, text=True, timeout=300)
    if check and r.returncode:
        raise SystemExit(f"{cmd}: {r.stdout}{r.stderr}")
    return r.stdout


def fw(command, check=True):
    return sh(["ssh", *SSH, "-o", "BatchMode=yes", "root@" + FW, "sh -c " + shlex.quote(command)], check)  # root's own shell is csh


class Form(html.parser.HTMLParser):
    """Collects what a browser would send for the forms on a page."""

    def __init__(self):
        super().__init__()
        self.fields, self.select = [], None

    def handle_starttag(self, tag, attrs):
        a = dict(attrs)
        if tag == "input" and a.get("name"):
            kind = a.get("type", "text")
            if kind in ("submit", "button", "file") or kind in ("checkbox", "radio") and "checked" not in a:
                return
            self.fields.append((a["name"], a.get("value") or ("on" if kind == "checkbox" else "")))
        elif tag == "select":
            self.select = a.get("name")
        elif tag == "option" and self.select and "selected" in a:
            self.fields.append((self.select, a.get("value") or ""))

    def handle_endtag(self, tag):
        if tag == "select":
            self.select = None


def prepare():
    sh("ip link set lan up; ip addr replace 192.168.1.50/24 dev lan")
    if "outside" not in sh("ip netns list"):
        sh("ip netns add outside && ip link set wan netns outside")
    sh(f"ip -n outside link set lo up; ip -n outside addr flush dev wan; ip -n outside addr add {OUTSIDE}/24 dev wan; ip -n outside link set wan up")
    sh(f"ip route replace {OUTSIDE}/32 via {FW}")
    if not os.path.exists("/root/.ssh/id_ed25519"):
        sh("ssh-keygen -q -t ed25519 -N '' -f /root/.ssh/id_ed25519")
    if not up_ssh():
        web = urllib.request.build_opener(urllib.request.HTTPSHandler(context=TLS), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

        def page(path, data=None):
            body = urllib.parse.urlencode(data).encode() if data else None
            text = web.open(f"https://{FW}/{path}", body, timeout=60).read().decode(errors="replace")
            f = Form()
            f.feed(text)
            return text, f.fields

        _, fields = page("")
        page("", [f for f in fields if f[0] not in ("usernamefld", "passwordfld")] + [("usernamefld", "root"), ("passwordfld", "opnsense"), ("login", "1")])
        text, fields = page("system_advanced_admin.php")
        if "enablesshd" not in text:
            raise SystemExit("couldn't sign in: " + re.sub(r"\s+", " ", re.sub("<[^>]*>", " ", text))[:300])
        on = ["enablesshd", "sshdpermitrootlogin", "sshpasswordauth"]
        page("system_advanced_admin.php", [f for f in fields if f[0] not in on] + [(n, "yes") for n in on] + [("save", "Save")])
        key = open("/root/.ssh/id_ed25519.pub").read().strip()
        for _ in range(12):
            time.sleep(5)
            r = subprocess.run(["sshpass", "-p", "opnsense", "ssh", *SSH, "root@" + FW,
                                f"mkdir -p /root/.ssh && echo '{key}' >> /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys"], capture_output=True, text=True)
            if r.returncode == 0:
                break
        else:
            raise SystemExit("couldn't sign in over SSH: " + r.stdout + r.stderr)
    print(fw("opnsense-version").strip())
    sh(f"tar -C {os.path.dirname(HERE)} -cf - helper lab | ssh {' '.join(SSH)} root@{FW} 'rm -rf /root/den; mkdir /root/den; tar -C /root/den -xf -'")
    print(fw("sh /root/den/helper/install.sh").strip())
    key = open("/root/.ssh/id_ed25519.pub").read().strip()
    keys = fw(f"php /root/den/lab/setup.php '{key}'").strip().splitlines()[-1]
    json.loads(keys)
    with open(KEYS, "w") as f:
        f.write(keys)
    os.chmod(KEYS, 0o600)
    print("restarting with the new settings")
    subprocess.run(["ssh", *SSH, "root@" + FW, "reboot"], capture_output=True, timeout=60)
    until(lambda: not reachable(), 60)
    until(lambda: reachable() and up_ssh(), 300)
    until(lambda: not booting(), 300)
    print(fw("ifconfig vtnet1 | grep inet; pfctl -sn | head -5; cat /root/.ssh/authorized_keys | wc -l", check=False).strip())
    outside()
    until(online, 60)
    print("status:", api("denundo/service/status"))
    print("inside to outside:", online())


class Tunnel(socketserver.StreamRequestHandler):
    """A web proxy that leads to OPNsense's packages and nowhere else."""

    def handle(self):
        want = self.rfile.readline().decode(errors="replace").split()
        while self.rfile.readline().strip():
            pass
        if want[:2] != ["CONNECT", "pkg.opnsense.org:443"]:
            self.wfile.write(b"HTTP/1.1 403 No\r\n\r\n")
            return
        with socket.create_connection(("pkg.opnsense.org", 443), 30) as out:
            self.wfile.write(b"HTTP/1.1 200 OK\r\n\r\n")
            ways = {self.connection: out, out: self.connection}
            while True:
                for s in select.select(list(ways), [], [], 120)[0] or [None]:
                    b = s and s.recv(65536)
                    if not b:
                        return
                    ways[s].sendall(b)


def update():
    socketserver.ThreadingTCPServer.allow_reuse_address = True
    server = socketserver.ThreadingTCPServer((sh("ip -4 -o addr show dev lan").split()[3].split("/")[0], 3128), Tunnel)
    server.daemon_threads = True
    threading.Thread(target=server.serve_forever, daemon=True).start()
    via = "env " + " ".join(f"{n}=http://192.168.1.50:3128" for n in ("HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"))
    print("before:", fw("opnsense-version").strip(), flush=True)
    for part in ("-pt opnsense", "-bk"):
        r = subprocess.run(["ssh", *SSH, "-o", "BatchMode=yes", "-o", "ServerAliveInterval=20", "root@" + FW, f"{via} opnsense-update {part}"], capture_output=True, text=True, timeout=1800)
        print(f"opnsense-update {part}: {r.returncode}\n{(r.stdout + r.stderr)[-1500:]}", flush=True)
    boot = fw("sysctl -n kern.boottime")
    subprocess.run(["ssh", *SSH, "root@" + FW, "reboot"], capture_output=True, timeout=60)
    until(lambda: up_ssh() and fw("sysctl -n kern.boottime", check=False) not in ("", boot), 900)
    until(lambda: not booting(), 300)
    print("after:", fw("opnsense-version; pkg check -d 2>&1 | tail -3").strip())


def up_ssh():
    return subprocess.run(["ssh", *SSH, "-o", "BatchMode=yes", "root@" + FW, "true"], capture_output=True).returncode == 0


def outside():
    if not online():
        subprocess.Popen(["ip", "netns", "exec", "outside", "python3", "-m", "http.server", "8000", "--directory", "/var/empty" if os.path.isdir("/var/empty") else "/mnt"],
                         stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
        time.sleep(1)


def online():
    try:
        return urllib.request.urlopen(f"http://{OUTSIDE}:8000/", timeout=3).status == 200
    except OSError:
        return False


def api(path, data=None, user="denctl", timeout=20):
    """Every call is a new connection. Returns the answer, or the HTTP status, or None without an answer."""
    k = json.load(open(KEYS))[user]
    r = urllib.request.Request(f"https://{FW}/api/{path}", None if data is None else json.dumps(data).encode(),
                               {"Authorization": "Basic " + base64.b64encode(f"{k['key']}:{k['secret']}".encode()).decode(), **({} if data is None else {"Content-Type": "application/json"})})
    try:
        return json.load(urllib.request.urlopen(r, timeout=timeout, context=TLS))
    except urllib.error.HTTPError as e:
        return e.code
    except (OSError, ValueError):
        return None


def reachable():
    return isinstance(api("denundo/service/status", timeout=4), dict)


def until(what, seconds):
    t = time.time()
    while time.time() - t < seconds:
        if what():
            return round(time.time() - t)
        time.sleep(1)
    return None


def start(seconds=30):
    a = api(f"denundo/service/start/{seconds}", {})
    assert isinstance(a, dict) and a["status"] == "started", f"start: {a}"
    return a["id"]


def rule(text, **fields):
    a = api("firewall/filter/addRule", {"rule": {"enabled": "1", "action": "block", "quick": "1", "interface": "lan", "direction": "in", "ipprotocol": "inet",
                                                 "protocol": "any", "source_net": "any", "destination_net": "any", "sequence": "1", "description": text, **fields}})
    assert isinstance(a, dict) and a.get("result") == "saved", f"rule: {a}"
    api("firewall/filter/apply", {}, timeout=8)


def rules():
    a = api("firewall/filter/searchRule")
    return [r["description"] for r in a["rows"]] if isinstance(a, dict) else None


def settings():
    """The firewall's settings without the note about who saved them last."""
    return re.sub(r"<revision>.*?</revision>", "", fw("cat /conf/config.xml"), flags=re.S)


def ended(result):
    a = api("denundo/service/status")
    return isinstance(a, dict) and not a["open"] and a["last"]["result"] == result


def settled():
    a = api("denundo/service/status")
    return isinstance(a, dict) and a.get("open") is False


def test_own_access():
    before = settings()
    start()
    rule("lab: own access", destination_net="(self)")
    cuts(lambda: not reachable())
    t = until(reachable, 120)
    assert t is not None, "still cut off after 2 minutes"
    assert until(lambda: ended("expired"), 90) is not None, api("denundo/service/status")
    assert settings() == before, "the settings differ"
    return f"back after {t} s"


def test_everyone():
    before = settings()
    assert online(), "the inside had no connection to begin with"
    start()
    rule("lab: everyone")
    cuts(lambda: not online())
    t = until(online, 120)
    assert t is not None, "still offline after 2 minutes"
    assert until(lambda: ended("expired"), 90) is not None, api("denundo/service/status")
    assert settings() == before, "the settings differ"
    return f"online after {t} s"


def test_silence():
    before = settings()
    start()
    rule("lab: silence", destination_net="198.51.100.1")
    time.sleep(100)  # nobody asks the firewall anything
    assert ended("expired"), api("denundo/service/status")
    assert settings() == before, "the settings differ"


def test_undo():
    before = settings()
    i = start(90)
    rule("lab: undo", destination_net="198.51.100.1")
    assert "lab: undo" in rules()
    a = api(f"denundo/service/undo/{i}", {})
    assert isinstance(a, dict) and a["status"] == "undoing", a
    t = until(lambda: ended("undone"), 90)
    assert t is not None, api("denundo/service/status")
    assert settings() == before, "the settings differ"
    return f"undone after {t} s"


def test_keep(wait=45):
    i = start()
    name = f"lab: keep {time.time():.0f}"
    rule(name, destination_net="198.51.100.1")
    assert api("denundo/service/start/30", {})["status"] == "failed", "a second change could start"
    a = api(f"denundo/service/keep/{i}", {})
    assert isinstance(a, dict) and a["status"] == "kept", a
    time.sleep(wait)
    assert name in rules() and "198.51.100.1" in fw("pfctl -sr"), "the change is gone"
    return name


def test_damaged():
    i = start(90)
    rule("lab: damaged", destination_net="198.51.100.1")
    fw("echo x >> /conf/den-undo/config.xml")
    api(f"denundo/service/undo/{i}", {})
    assert until(lambda: ended("damaged"), 30) is not None, api("denundo/service/status")
    assert "lab: damaged" in rules(), "a damaged copy was put back"
    fw("cp /conf/config.xml /root/good.xml; echo '<opnsense>' > /root/bad.xml")
    out = fw("DEN_UNDO_CONFIG=/root/bad.xml /usr/local/opnsense/scripts/den/undo.sh start 30")
    assert "failed" in out, out
    clean()


def test_rights():
    asked = ["core/firmware/status", "core/backup/backups/this", "core/system/status", "cron/settings/searchJobs", "auth/user/search",
             "interfaces/overview/interfacesInfo", "diagnostics/system/system_information", "routing/settings/searchGateway", "core/service/search"]
    open_ = [p for p in asked if api(p) not in (401, 403)]
    assert not open_, f"the control key can open {open_}"
    assert api("denundo/service/status", user="denread") == 403, "the read-only key can use the helper"
    assert api("denundo/service/start/30", {}, user="denread") == 403, "the read-only key can start a change"


def booting():
    """OPNsense's own commands do nothing while it starts up, and still report success."""
    return "yes" in fw("flock -n -s /var/run/booting true || echo yes", check=False)


def evidence():
    """Says why a rule did nothing, before the next restart wipes the logs."""
    name = f"/root/undo-evidence-{time.time():.0f}.txt"
    with open(name, "w") as f:
        f.write(fw("""date; sysctl kern.boottime; flock -n -s /var/run/booting true || echo BOOTING; ps axww | grep -E 'rc[.]|configd|flock'
echo '--- loaded'; pfctl -sr; echo '--- written'; ls -l /tmp/rules*; cat /tmp/rules.error; grep -n 'lab:' /tmp/rules.debug /conf/config.xml
echo '--- states'; pfctl -ss | head -40; echo '--- logs'; tail -n 80 /var/log/configd/latest.log /var/log/system/latest.log /var/log/filter/latest.log""".replace("\n", "; "), check=False))  # csh can't quote a new line
    return name


def cuts(gone):
    """Waits until the rule works. Without that a test proves nothing."""
    if until(gone, 15) is None:
        raise AssertionError(f"the rule didn't cut anything off, so this proves nothing: see {evidence()}")


def crash():
    """Restarts without saving anything first, which is as close to pulling the plug as the firewall can get by itself."""
    boot = fw("sysctl -n kern.boottime")
    try:  # the connection never ends properly
        subprocess.run(["ssh", *SSH, "root@" + FW, "reboot -qn"], capture_output=True, timeout=10)
    except subprocess.TimeoutExpired:
        pass
    t = until(lambda: up_ssh() and reachable(), 300)
    assert t is not None, "it didn't come back"
    if booting():
        a = api("denundo/service/start/30", {})
        assert not booting() or isinstance(a, dict) and "starting up" in a.get("message", ""), f"a change could start during startup: {a}"
        if isinstance(a, dict) and a["status"] == "started":  # startup ended just then
            api(f"denundo/service/keep/{a['id']}", {})
    assert until(lambda: not booting(), 300) is not None, "it never finished starting up"
    assert fw("sysctl -n kern.boottime") != boot, "it didn't restart"
    return t


def test_keep_crash():
    name = test_keep(0)
    crash()
    a = api("denundo/service/status")
    assert not a["open"] and a["last"]["result"] == "kept", a
    assert name in rules(), "a change that was kept is gone"


def test_restart():
    name = test_keep(5)
    before = settings()
    start(300)
    rule("lab: restart", destination_net="198.51.100.1")
    assert "lab: restart" in rules()
    fw("fsync /conf/config.xml")  # the worst case: the change is on the disk
    t = crash()
    assert until(lambda: ended("restarted"), 60) is not None, api("denundo/service/status")
    assert settings() == before, "the settings differ"
    assert name in rules(), "a change that was kept is gone"
    assert until(online, 120) is not None, "the inside is offline"
    clean()
    return f"back after {t} s"


def clean():
    a = api("firewall/filter/searchRule")
    for r in a["rows"]:
        if r["description"].startswith("lab: "):
            api(f"firewall/filter/delRule/{r['uuid']}", {})
    api("firewall/filter/apply", {})


def allow_last():
    """The first rule that fits wins, and rules with the same number come in any order. So move the one that allows everything down."""
    for r in api("firewall/filter/searchRule")["rows"]:
        if r["description"].startswith("Default allow"):
            a = api(f"firewall/filter/setRule/{r['uuid']}", {"rule": {"sequence": "1000"}})
            assert isinstance(a, dict) and a.get("result") == "saved", f"moving {r['description']}: {a}"
    api("firewall/filter/apply", {})
    order = [line for line in fw("pfctl -sr").splitlines() if "vtnet0" in line and " quick " in line]
    print("last rule for the inside:", order[-1] if order else "none")


def test(times):
    outside()
    clean()
    allow_last()
    bad = 0
    for n in range(times):
        for f in (test_rights, test_own_access, test_everyone, test_silence, test_undo, test_keep, test_damaged, test_keep_crash, test_restart):
            t = time.time()
            try:
                word = f() or ""
            except (AssertionError, KeyError, TypeError, SystemExit, OSError, subprocess.SubprocessError) as e:
                bad += 1
                word = f"FAILED: {e}"
                until(settled, 200)
            print(f"{n + 1}  {f.__name__[5:]:<11} {time.time() - t:4.0f} s  {word}", flush=True)
    print("FAILED:" if bad else "All passed:", f"{bad} of {times * 9} failed")


def type_in(text, done, limit=10):
    """Pastes text at once at root's prompt. Returns what the terminal showed, and whether it needed another Enter."""
    p = subprocess.Popen(["ssh", "-tt", *SSH, "-o", "BatchMode=yes", "root@" + FW, "/bin/csh"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    seen, sent, nudged, last = b"", False, False, time.time()
    while time.time() - last < limit:
        if select.select([p.stdout], [], [], 0.5)[0]:
            b = os.read(p.stdout.fileno(), 4096)
            if not b:
                break
            seen, last = seen + b, time.time()
        if not sent and (b"# " in seen or b"% " in seen):
            p.stdin.write(text.encode())
            p.stdin.flush()
            sent, seen = True, b""
        if sent and done in seen:
            break
        if sent and not nudged and time.time() - last > limit - 4:
            nudged, last = True, time.time()
            p.stdin.write(b"\n")
            p.stdin.flush()
    p.kill()
    p.wait()
    return seen, nudged


def paste(times):
    def lines(text, n):
        return "".join(text[i:i + n] + "\n" for i in range(0, len(text), n))

    for name, make in {
        "64 a line": lambda t: "openssl base64 -d > /root/lab-paste << END\n" + lines(t, 64) + "END\n",
        "500 a line": lambda t: "fold -w 64 << END | openssl base64 -d > /root/lab-paste\n" + lines(t, 500) + "END\n",
        "900 a line": lambda t: "fold -w 64 << END | openssl base64 -d > /root/lab-paste\n" + lines(t, 900) + "END\n",
    }.items():
        good = nudges = 0
        t0 = time.time()
        for _ in range(times):
            data = os.urandom(4000)
            want = hashlib.sha256(data).hexdigest()
            # The answer is put together by the shell, so that the echo of the command doesn't count.
            out, nudged = type_in(make(base64.b64encode(data).decode()) + "openssl dgst -sha256 /root/lab-paste | sed 's/^/ARRI''VED /'; rm /root/lab-paste\n", b"ARRIVED")
            ok = want.encode() in out
            good += ok
            nudges += nudged
            if not ok:
                print(f"  {name}: lost after {len(out)} characters shown, extra Enter: {nudged}, end: {out[-90:]!r}", flush=True)
        print(f"{name}: {good} of {times} arrived, {nudges} needed another Enter, {(time.time() - t0) / times:.1f} s each", flush=True)


if __name__ == "__main__":
    if sys.argv[1:2] == ["prepare"]:
        prepare()
    elif sys.argv[1:2] == ["update"]:
        update()
    elif sys.argv[1:2] == ["test"]:
        test(int(sys.argv[2]) if len(sys.argv) > 2 else 1)
    elif sys.argv[1:2] == ["paste"]:
        paste(int(sys.argv[2]) if len(sys.argv) > 2 else 20)
    else:
        print(__doc__)
