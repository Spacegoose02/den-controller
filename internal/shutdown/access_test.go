package shutdown

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"net"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// TestLine takes the entry the way an SSH server does: it reads the options,
// and runs the forced command in a shell instead of what the client asked for.
func TestLine(t *testing.T) {
	t.Parallel()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, _ := ssh.MarshalPrivateKey(priv, "")
	sp, _ := ssh.NewPublicKey(pub)
	entry := line(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))))
	key, _, options, _, err := ssh.ParseAuthorizedKey([]byte(entry))
	if err != nil || !slices.Contains(options, "restrict") || strings.Contains(entry, "'") {
		t.Fatalf("%v %q", err, entry)
	}
	forced := ""
	for _, o := range options {
		if c, ok := strings.CutPrefix(o, `command="`); ok {
			forced = strings.TrimSuffix(c, `"`)
		}
	}
	// Nothing here may really shut down.
	forced = strings.ReplaceAll(strings.Replace(forced, "/sbin/shutdown -h now", "echo down", 1), "/sbin/shutdown", "/bin/sh")

	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	host, _ := ssh.NewSignerFromKey(hostPriv)
	conf := &ssh.ServerConfig{PublicKeyCallback: func(m ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if m.User() != "root" || string(k.Marshal()) != string(key.Marshal()) {
			return nil, ssh.ErrNoAuth
		}
		return nil, nil
	}}
	conf.AddHostKey(host)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serve(c, conf, forced)
		}
	}()

	addr := l.Addr().String()
	hk, fp, err := SSH{}.HostKey(context.Background(), addr)
	if err != nil || fp != ssh.FingerprintSHA256(host.PublicKey()) {
		t.Fatalf("%s %v", fp, err)
	}
	run := func(cmd string) string {
		out, err := SSH{}.Run(context.Background(), addr, hk, string(pem.EncodeToMemory(block)), cmd)
		if err != nil {
			t.Errorf("%s: %v", cmd, err)
		}
		return strings.TrimSpace(out)
	}
	for _, cmd := range []string{"echo $((1+2))", "", "den-off; id", "den-off x", "$(id)", "*", "den-off) id;; esac"} {
		if got := run(cmd); got != ready {
			t.Errorf("%q gave %q", cmd, got)
		}
	}
	if got := run(cmdOff); got != "down" {
		t.Errorf("off gave %q", got)
	}
}

func serve(c net.Conn, conf *ssh.ServerConfig, forced string) {
	_, chans, reqs, err := ssh.NewServerConn(c, conf)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for n := range chans {
		ch, in, err := n.Accept()
		if err != nil {
			return
		}
		go func() {
			for r := range in {
				var x struct{ Command string }
				if r.Type != "exec" || ssh.Unmarshal(r.Payload, &x) != nil {
					r.Reply(false, nil)
					continue
				}
				r.Reply(true, nil)
				p := exec.Command("sh", "-c", forced)
				p.Env = append(p.Environ(), "SSH_ORIGINAL_COMMAND="+x.Command)
				p.Stdout, p.Stderr = ch, ch.Stderr()
				_ = p.Run()
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ N uint32 }{uint32(p.ProcessState.ExitCode())}))
				ch.Close()
			}
		}()
	}
}
