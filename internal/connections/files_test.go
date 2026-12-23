package connections

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spacegoose02/den-controller/internal/db"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

func manager(t *testing.T) *Manager {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "den.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	v, err := vault.Open(d, filepath.Join(t.TempDir(), "k"), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetPassphrase("a vault passphrase"); err != nil {
		t.Fatal(err)
	}
	return New(t.Context(), d, v)
}

func TestPaths(t *testing.T) {
	for in, want := range map[string]string{"": "", "a": "a", "a/b c/ü.txt": `a\b c\ü.txt`, "..a/b..": `..a\b..`} {
		if got, err := cleanPath(in); err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"..", "a/../b", "/a", "a/", "a//b", ".", `a\..\b`, "a:stream", "a\x00"} {
		if got, err := cleanPath(in); err == nil {
			t.Errorf("%q was accepted as %q", in, got)
		}
	}
}

func TestHosts(t *testing.T) {
	for in, want := range map[string]string{" Tower.Example.com ": "tower.example.com", "[2001:DB8::1]": "2001:db8::1", "192.0.2.4": "192.0.2.4", "nas_1": "nas_1"} {
		if got, err := CleanHost(in); err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "https://x", "a b", "a/b", "u@h", "h:22", "-oProxy", `\\nas`} {
		if got, err := CleanHost(in); err == nil {
			t.Errorf("%q was accepted as %q", in, got)
		}
	}
}

// samba starts a real server with the share "Media", or skips the test.
func samba(t *testing.T) (port int, dir, name string) {
	t.Helper()
	smbd, err := exec.LookPath("smbd")
	if err != nil {
		t.Skip("Samba isn't installed")
	}
	me, err := user.Current()
	if err != nil || me.Uid != "0" {
		t.Skip("Samba needs root")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port = l.Addr().(*net.TCPAddr).Port
	l.Close()
	state, err := os.MkdirTemp("", "den-smb") // short, because sockets go in it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(state) })
	dir = filepath.Join(state, "media")
	os.Mkdir(dir, 0o755)
	conf := filepath.Join(state, "smb.conf")
	os.WriteFile(conf, fmt.Appendf(nil, `[global]
smb ports = %d
interfaces = 127.0.0.1
bind interfaces only = yes
private dir = %[2]s
lock directory = %[2]s
state directory = %[2]s
cache directory = %[2]s
pid directory = %[2]s
ncalrpc dir = %[2]s/rpc
log file = %[2]s/log
passdb backend = tdbsam:%[2]s/pass.tdb
map to guest = Bad User
load printers = no
[Media]
path = %[3]s
read only = no
[Open]
path = %[3]s
guest ok = yes
[Closed]
path = %[3]s
valid users = nobody
`, port, state, dir), 0o600)
	add := exec.Command("smbpasswd", "-c", conf, "-s", "-a", me.Username)
	add.Stdin = strings.NewReader("smb-secret\nsmb-secret\n")
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("smbpasswd: %v %s", err, out)
	}
	run := exec.Command(smbd, "--foreground", "--no-process-group", "-s", conf)
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { run.Process.Signal(os.Interrupt); run.Process.Kill(); run.Wait() })
	for range 100 {
		if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			c.Close()
			return port, dir, me.Username
		}
		time.Sleep(50 * time.Millisecond)
	}
	b, _ := os.ReadFile(filepath.Join(state, "log"))
	t.Fatalf("Samba didn't start: %s", b)
	return
}

func TestFiles(t *testing.T) {
	port, dir, name := samba(t)
	big := bytes.Repeat([]byte("0123456789abcdef"), 1<<18) // 4 MB, more than one read
	os.MkdirAll(filepath.Join(dir, "films", "ünïcode"), 0o755)
	os.WriteFile(filepath.Join(dir, "films", "big file.bin"), big, 0o644)
	os.WriteFile(filepath.Join(dir, "empty"), nil, 0o644)
	os.WriteFile(filepath.Join(filepath.Dir(dir), "outside"), []byte("no"), 0o644)
	os.Symlink("../outside", filepath.Join(dir, "escape"))

	m := manager(t)
	ctx := t.Context()
	in := Input{Kind: SMB, Name: "NAS", Host: "127.0.0.1", Port: port, User: name, Password: "smb-secret"}
	refused := func(why string, edit func(*Input)) {
		t.Helper()
		x := in
		edit(&x)
		if _, err := m.Save(ctx, 1, "", x); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("got %v, want %q", err, why)
		}
	}
	refused("refused the login", func(i *Input) { i.Password = "wrong" })
	refused("guest access", func(i *Input) { i.User = "stranger" })
	refused("fill in the credential", func(i *Input) { i.Password = "" })
	c, err := m.Save(ctx, 1, "", in)
	if err != nil {
		t.Fatal(err)
	}
	refused("already has that name", func(*Input) {})

	f, err := m.Files(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if s, err := f.Shares(); err != nil || strings.Join(s, " ") != "Closed Media Open" {
		t.Errorf("shares: %v %v", s, err)
	}
	list := func(p string) string {
		t.Helper()
		l, more, err := f.List(ctx, "Media", p)
		if err != nil || more {
			t.Fatalf("list %q: %v %v", p, more, err)
		}
		var out []string
		for _, e := range l {
			out = append(out, fmt.Sprintf("%s:%v:%d", e.Name, e.Folder, e.Size))
		}
		return strings.Join(out, " ")
	}
	if got := list(""); got != "films:true:0 empty:false:0" {
		t.Errorf("root: %s", got)
	}
	if got := list("films"); got != fmt.Sprintf("ünïcode:true:0 big file.bin:false:%d", len(big)) {
		t.Errorf("films: %s", got)
	}
	if got := list("films/ünïcode"); got != "" {
		t.Errorf("empty folder: %s", got)
	}
	for _, x := range [][2]string{{"films/big file.bin", string(big)}, {"empty", ""}} {
		r, st, err := f.Open(ctx, "Media", x[0])
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		r.Close()
		if err != nil || string(b) != x[1] || st.Size() != int64(len(x[1])) {
			t.Errorf("%s: %d of %d bytes, %v", x[0], len(b), len(x[1]), err)
		}
	}
	for _, x := range [][2]string{{"Media", "films"}, {"Media", ""}, {"Media", "missing"}, {"Media", "escape"}, {"Media", "../outside"}, {"Nope", "x"}, {"Closed", "empty"}, {`..\x`, "a"}} {
		if r, _, err := f.Open(ctx, x[0], x[1]); err == nil {
			r.Close()
			t.Errorf("opened %q", x)
		}
	}

	// The credential works only for the entry it was saved for.
	if _, err := m.db.Exec(`UPDATE connections SET host='localhost'`); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Files(ctx, c.ID); err == nil || !strings.Contains(err.Error(), "doesn't fit") {
		t.Errorf("a moved entry still opened: %v", err)
	}
	if _, err := m.db.Exec(`UPDATE connections SET host='127.0.0.1'`); err != nil {
		t.Fatal(err)
	}
	// Renaming needs no credential, and moving does.
	in.Password, in.Name = "", "New name"
	if _, err := m.Save(ctx, 1, c.ID, in); err != nil {
		t.Error(err)
	}
	in.Host = "localhost"
	if _, err := m.Save(ctx, 1, c.ID, in); err == nil {
		t.Error("the stored password followed the entry to another server")
	}
	m.vault.Lock()
	if _, err := m.Files(ctx, c.ID); err != vault.ErrLocked {
		t.Errorf("with a locked vault: %v", err)
	}
	short, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := dialSMB(short, c, secret{Password: "smb-secret"}); err == nil {
		t.Error("connected after the request ended")
	}
}
