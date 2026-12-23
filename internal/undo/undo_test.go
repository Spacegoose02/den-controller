// Package undo holds the helper that takes back changes on an OPNsense firewall.
package undo

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const before, after = "<opnsense><a>before</a></opnsense>", "<opnsense><a>after</a></opnsense>"

// working is a stand-in for FreeBSD's daemon.
const working = "#!/bin/sh\nshift\nsetsid \"$@\" >/dev/null 2>&1 </dev/null &\n"

type firewall struct {
	t   *testing.T
	dir string
}

type answer struct {
	Status, Message, ID string
	Ready, Open, Loaded bool
	Pending             bool
	System              string
	Left                int
	Last                struct{ ID, Result string }
}

// newFirewall has stand-ins for the parts of OPNsense that the helper calls.
func newFirewall(t *testing.T) *firewall {
	for _, tool := range []string{"sh", "php", "setsid", "flock"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("needs " + tool)
		}
	}
	t.Parallel()
	f := &firewall{t, t.TempDir()}
	script, err := os.ReadFile("helper/undo.sh")
	if err != nil {
		t.Fatal(err)
	}
	f.write("undo.sh", string(script))
	f.write("config.xml", before)
	f.write("daemon", working)
	f.write("reload", "#!/bin/sh\necho reloaded >> \"${0%/*}/reloads\"\n")
	f.write("restore.php", "<?php copy($argv[1], __DIR__ . '/config.xml') || exit(1);")
	f.write("network.php", "<?php copy(__DIR__ . '/config.xml', __DIR__ . '/network'); exit(1);") // it comes first, and may fail
	f.write("opnsense-version", "#!/bin/sh\necho 26.7.11\n")
	t.Cleanup(func() { _ = os.Remove(filepath.Join(f.dir, "state", "open")); time.Sleep(1100 * time.Millisecond) })
	return f
}

func (f *firewall) write(name, text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0o700); err != nil {
		f.t.Fatal(err)
	}
}

func (f *firewall) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.dir, name))
	return string(b)
}

func (f *firewall) run(args ...string) answer {
	f.t.Helper()
	c := exec.Command("sh", append([]string{filepath.Join(f.dir, "undo.sh")}, args...)...)
	c.Env = append(os.Environ(), "PATH="+f.dir+":"+os.Getenv("PATH"), "DEN_UNDO_DIR="+f.dir+"/state",
		"DEN_UNDO_CONFIG="+f.dir+"/config.xml", "DEN_UNDO_RELOAD="+f.dir+"/reload", "DEN_UNDO_REBOOT="+f.dir+"/reboot", "DEN_UNDO_BOOTING="+f.dir+"/booting", "DEN_UNDO_FAILED="+f.dir+"/failed", "DEN_UNDO_PENDING="+f.dir+"/pending")
	out, err := c.Output()
	if err != nil {
		f.t.Fatalf("%v: %v", args, err)
	}
	var a answer
	if len(out) > 0 {
		if err := json.Unmarshal(out, &a); err != nil {
			f.t.Fatalf("%v answered %q", args, out)
		}
	}
	return a
}

func (f *firewall) start(seconds string) string {
	f.t.Helper()
	a := f.run("start", seconds)
	if a.Status != "started" || len(a.ID) != 32 {
		f.t.Fatalf("start: %+v", a)
	}
	f.write("config.xml", after)
	return a.ID
}

func (f *firewall) wait(result string) {
	f.t.Helper()
	for range 100 {
		if a := f.run("status"); !a.Open && a.Last.Result == result {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	f.t.Fatalf("never became %s: %+v", result, f.run("status"))
}

func TestKeep(t *testing.T) {
	f := newFirewall(t)
	if a := f.run("status"); !a.Ready || a.Open || !a.Loaded {
		t.Fatalf("status %+v", a)
	}
	f.write("failed", "")
	if a := f.run("status"); a.Loaded {
		t.Errorf("rules that didn't load: %+v", a)
	}
	id := f.start("30")
	if a := f.run("start", "30"); a.Status != "failed" || !strings.Contains(a.Message, "still open") {
		t.Errorf("a second change: %+v", a)
	}
	if a := f.run("keep", strings.Repeat("0", 32)); a.Status != "failed" {
		t.Errorf("another id: %+v", a)
	}
	if a := f.run("keep", id); a.Status != "kept" {
		t.Errorf("keep: %+v", a)
	}
	if f.read("config.xml") != after || f.read("reloads") != "" {
		t.Error("keep changed the settings")
	}
	if a := f.run("undo", id); a.Status != "failed" {
		t.Errorf("undo after keep: %+v", a)
	}
	f.run("boot")
	if f.read("config.xml") != after {
		t.Error("a restart took back a change that was kept")
	}
	f.run("keep", f.start("30")) // the next one still works
}

func TestUndo(t *testing.T) {
	f := newFirewall(t)
	id := f.start("30")
	if a := f.run("undo", id); a.Status != "undoing" {
		t.Fatalf("undo: %+v", a)
	}
	f.wait("undone")
	if f.read("config.xml") != before || f.read("reloads") != "reloaded\n" || f.read("network") != after {
		t.Error("the change is still there")
	}
}

// OPNsense keeps interface changes in a file until somebody applies them.
func TestPending(t *testing.T) {
	f := newFirewall(t)
	f.write("pending", "{}")
	if a := f.run("start", "30"); a.Status != "failed" || !strings.Contains(a.Message, "Apply") {
		t.Errorf("on top of a change that waits: %+v", a)
	}
	if a := f.run("status"); !a.Pending || a.System != "26.7.11" {
		t.Errorf("status %+v", a)
	}
	f.write("pending", "")
	if f.run("status").Pending {
		t.Error("an empty file counts")
	}
	f.run("boot")
	if _, err := os.Stat(filepath.Join(f.dir, "pending")); err != nil {
		t.Error("a restart without an open change dropped what waits")
	}
	id := f.start("30")
	f.write("pending", "{}") // half of the change
	f.run("undo", id)
	f.wait("undone")
	f.start("30")
	f.write("pending", "{}")
	f.run("boot")
	if f.run("status").Pending {
		t.Error("half of the change still waits after an undo")
	}
}

func TestExpire(t *testing.T) {
	if testing.Short() {
		t.Skip("takes 30 seconds")
	}
	f := newFirewall(t)
	id := f.start("30")
	time.Sleep(25 * time.Second)
	if a := f.run("status"); !a.Open || a.Left < 1 || a.Left > 6 || f.read("config.xml") != after {
		t.Errorf("after 25 seconds: %+v", a)
	}
	f.wait("expired")
	if f.read("config.xml") != before || f.read("reloads") != "reloaded\n" {
		t.Error("the change is still there")
	}
	if a := f.run("keep", id); a.Status != "failed" {
		t.Errorf("keep after the end: %+v", a)
	}
}

func TestRestart(t *testing.T) {
	f := newFirewall(t)
	f.start("30")
	f.run("boot")
	if a := f.run("status"); a.Open || a.Last.Result != "restarted" || f.read("config.xml") != before {
		t.Errorf("after a restart: %+v", a)
	}
}

func TestReloadFails(t *testing.T) {
	f := newFirewall(t)
	id := f.start("30")
	f.write("reload", "#!/bin/sh\nexit 1\n")
	f.write("reboot", "#!/bin/sh\nsh \"${0%/*}/undo.sh\" boot\n")
	f.run("undo", id)
	f.wait("restarted")
	if f.read("config.xml") != before {
		t.Error("the change is still there")
	}
}

func TestPowerCut(t *testing.T) {
	f := newFirewall(t)
	f.run("keep", f.start("30"))
	for _, name := range []string{"left", "last", "open", "pid"} {
		f.write("state/"+name, "")
	}
	if a := f.run("status"); a.Status != "ok" || a.Open || a.Left != 0 {
		t.Errorf("with empty files: %+v", a)
	}
	f.run("boot")
	if f.read("config.xml") != after {
		t.Error("a restart without an open change touched the settings")
	}
	f.run("keep", f.start("30"))
}

func TestBroken(t *testing.T) {
	f := newFirewall(t)
	id := f.start("30")
	f.write("state/config.xml", "<opnsense/>")
	f.run("undo", id)
	f.wait("damaged")
	if f.read("config.xml") != after {
		t.Error("restored a damaged copy")
	}
	f.write("config.xml", "<opnsense><a>")
	if a := f.run("start", "30"); a.Status != "failed" {
		t.Errorf("started with broken settings: %+v", a)
	}
	f.write("config.xml", before)
	f.write("daemon", "#!/bin/sh\n")
	if a := f.run("start", "30"); a.Status != "failed" || f.run("status").Open {
		t.Errorf("started without a timer: %+v", a)
	}
	f.write("daemon", working)
	f.run("keep", f.start("30")) // a failed start leaves nothing behind
	f.write("fsync", "#!/bin/sh\nexit 1\n")
	f.write("uname", "#!/bin/sh\necho FreeBSD\n")
	if a := f.run("start", "30"); a.Status != "failed" || f.run("status").Open {
		t.Errorf("started although nothing reached the disk: %+v", a)
	}
	for _, s := range []string{"", "5", "601", "x"} {
		if a := f.run("start", s); a.Status != "failed" {
			t.Errorf("start %q: %+v", s, a)
		}
	}
}

func TestStarting(t *testing.T) {
	f := newFirewall(t)
	lock := filepath.Join(f.dir, "booting")
	f.write("booting", "")
	c := exec.Command("flock", "-n", lock, "sh", "-c", "echo locked; read _")
	in, _ := c.StdinPipe()
	out, _ := c.StdoutPipe()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = out.Read(make([]byte, 7))
	if a := f.run("start", "30"); a.Status != "failed" || !strings.Contains(a.Message, "starting up") {
		t.Errorf("a change during startup: %+v", a)
	}
	_ = in.Close()
	_ = c.Wait()
	f.run("keep", f.start("30")) // the file stays there, only the lock goes
}

func TestCommands(t *testing.T) {
	text := Commands()
	for _, l := range strings.Split(text, "\n") {
		if len(l) > 900 {
			t.Errorf("a line of %d characters doesn't fit a terminal", len(l))
		}
	}
	// Unpack them the way the firewall does, without installing anything.
	root := t.TempDir()
	text = strings.NewReplacer("&& sh /root/den-undo/install.sh", "&& cp -r "+root+"/den-undo "+root+"/out", "/root", root).Replace(text)
	lines := strings.Split(text, "\n")
	damaged := strings.Join(append(lines[:2:2], lines[3:]...), "\n")
	if out, err := exec.Command("sh", "-c", damaged).CombinedOutput(); err != nil || !strings.Contains(string(out), "NOT installed") {
		t.Errorf("a paste with a line missing: %v %s", err, out)
	}
	if _, err := os.Stat(root + "/out"); err == nil {
		t.Fatal("a damaged paste was installed")
	}
	if out, err := exec.Command("sh", "-c", text).CombinedOutput(); err != nil || strings.Contains(string(out), "NOT") {
		t.Fatalf("%v: %s", err, out)
	}
	for _, name := range []string{"undo.sh", "install.sh", "restore.php", "network.php", "actions_denundo.conf", "ServiceController.php", "ACL.xml", "01-den-undo"} {
		want, _ := os.ReadFile("helper/" + name)
		if got, err := os.ReadFile(root + "/out/" + name); err != nil || len(want) == 0 || string(got) != string(want) {
			t.Errorf("%s didn't arrive whole: %v", name, err)
		}
	}
}
