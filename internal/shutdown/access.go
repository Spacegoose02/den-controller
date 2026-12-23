package shutdown

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/sshx"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

// Shell is the SSH access this package needs. It signs in as root with a key
// and nothing else. Tests put a stand-in here.
type Shell interface {
	// HostKey reads a server's host key without signing in.
	HostKey(ctx context.Context, addr string) (key, fingerprint string, err error)
	// Run returns what the command printed. It returns sshx.ErrDropped when the
	// command was sent, but no result came back.
	Run(ctx context.Context, addr, hostKey, privateKey, command string) (string, error)
}

// SSH is the real Shell.
type SSH struct{}

func split(addr string) (string, int) {
	host, port, _ := net.SplitHostPort(addr)
	n, _ := strconv.Atoi(port)
	return host, n
}

func (SSH) HostKey(ctx context.Context, addr string) (string, string, error) {
	host, port := split(addr)
	k, err := sshx.Scan(ctx, host, port)
	return k.Key, k.Fingerprint, err
}

func (SSH) Run(ctx context.Context, addr, hostKey, privateKey, command string) (string, error) {
	host, port := split(addr)
	c, err := sshx.Dial(ctx, sshx.Login{Host: host, Port: port, User: "root", HostKey: hostKey, Key: privateKey})
	if err != nil {
		return "", err
	}
	defer c.Close()
	r, err := c.Run(ctx, command)
	switch {
	case err != nil && ctx.Err() != nil:
		return r.Stdout, sshx.ErrDropped // sent, and still busy with it
	case err == nil && r.Exit != 0:
		return r.Stdout, fmt.Errorf("the server answered with error %d: %s", r.Exit, strings.TrimSpace(r.Stderr))
	}
	return r.Stdout, err
}

// What the restricted key understands. Everything except off is a harmless check.
const (
	cmdOff = "den-off"
	ready  = "den-ready"
)

// line is the authorized_keys entry. It has no quotes inside the command, so it
// survives being pasted. "restrict" turns off terminals and forwarding too.
func line(public string) string {
	return `restrict,command="case $SSH_ORIGINAL_COMMAND in ` + cmdOff + `) /sbin/shutdown -h now;; *) test -x /sbin/shutdown && echo ` + ready + `;; esac" ` + public + ` den-controller-shutdown`
}

// command is what the owner runs on the server, as root. It adds the entry on a
// line of its own and prints the server's fingerprints to compare.
func command(public string) string {
	return `mkdir -p /root/.ssh; printf '\n%s\n' '` + line(public) + `' >> /root/.ssh/authorized_keys; chmod 600 /root/.ssh/authorized_keys 2>/dev/null; for f in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf $f; done`
}

func secretName(node string) string { return "shutdown-key/" + node }

// cleanAddress accepts a name or an IP address, with or without a port.
func cleanAddress(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	host, port := raw, "22"
	if a, err := netip.ParseAddr(strings.Trim(raw, "[]")); err == nil {
		host = a.String()
	} else if h, p, err := net.SplitHostPort(raw); err == nil {
		host, port = h, p
	}
	n, err := strconv.Atoi(port)
	if _, e := netip.ParseAddr(host); host == "" || len(host) > 253 || err != nil || n < 1 || n > 65535 ||
		e != nil && strings.Trim(strings.ToLower(host), "abcdefghijklmnopqrstuvwxyz0123456789-.") != "" {
		return "", bad("enter an address such as 192.168.1.10, or 192.168.1.10:2222 for another SSH port")
	}
	return net.JoinHostPort(host, port), nil
}

// Prepare makes a new key for a server and returns the command that allows it
// there. The key does nothing until Verify has proved that it is restricted.
func (m *Manager) Prepare(ctx context.Context, id, address string) (Target, error) {
	v, err := m.look()
	if err != nil {
		return Target{}, err
	}
	t := v.target(id)
	if t == nil {
		return Target{}, bad("this server isn't connected any more")
	}
	addr, err := cleanAddress(address)
	if err != nil {
		return *t, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	hostKey, fp, err := m.shell.HostKey(ctx, addr)
	if err != nil {
		return *t, bad("SSH on %s: %v", addr, plugin.Explain(err))
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return *t, err
	}
	block, err := ssh.MarshalPrivateKey(priv, "den-controller-shutdown")
	if err != nil {
		return *t, err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return *t, err
	}
	public := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp)))
	tx, err := m.db.Begin()
	if err != nil {
		return *t, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO shutdown_targets (system_id,node,address,ip,host_key,fingerprint,public_key) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT DO UPDATE SET address=excluded.address, ip=excluded.ip, host_key=excluded.host_key, fingerprint=excluded.fingerprint,
		public_key=excluded.public_key, ready=0, checked_at=0, error=''`, t.System, t.Node, addr, resolve(ctx, addr), hostKey, fp, public); err != nil {
		return *t, err
	}
	// The one exception to "always holds read-only credentials": Verify makes
	// sure that this key can shut the server down and do nothing else.
	if err := m.vault.Put(tx, t.System, vault.Always, secretName(t.Node), string(pem.EncodeToMemory(block))); err != nil {
		return *t, err
	}
	if err := tx.Commit(); err != nil {
		return *t, err
	}
	return m.target(id)
}

func (m *Manager) target(id string) (Target, error) {
	v, err := m.look()
	if err != nil {
		return Target{}, err
	}
	if t := v.target(id); t != nil {
		return *t, nil
	}
	return Target{}, bad("this server isn't connected any more")
}

// Forget deletes a server's shutdown key.
func (m *Manager) Forget(id string) (Target, error) {
	t, err := m.target(id)
	if err != nil {
		return t, err
	}
	tx, err := m.db.Begin()
	if err != nil {
		return t, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE shutdown_targets SET address='',ip='',host_key='',fingerprint='',public_key='',ready=0,checked_at=0,error='' WHERE system_id=? AND node=?`, t.System, t.Node); err != nil {
		return t, err
	}
	if _, err := tx.Exec(`DELETE FROM credentials WHERE system_id=? AND grp='always' AND name=?`, t.System, secretName(t.Node)); err != nil {
		return t, err
	}
	return t, tx.Commit()
}

// Verify proves that a key works and can only shut its server down.
func (m *Manager) Verify(ctx context.Context, id string) (Target, error) {
	t, err := m.target(id)
	if err != nil {
		return t, err
	}
	if t.Access.Address == "" {
		return t, bad("set up shutdown access first")
	}
	err = m.probe(ctx, t)
	return t, m.record(ctx, t, err)
}

// record stores the result of a check. A key that turned out to be too powerful
// or refused stops being used. One that just couldn't be reached stays.
func (m *Manager) record(ctx context.Context, t Target, err error) error {
	text, ok := "", err == nil
	if err != nil {
		text = err.Error()
		ok = t.Access.Ready && !errors.Is(err, errKey)
	}
	ip := t.ip
	if err == nil {
		if x := resolve(ctx, t.Access.Address); x != "" {
			ip = x
		}
	}
	// The address is part of the condition, so an answer from an earlier setup
	// never marks a newer one as ready.
	if _, e := m.db.Exec(`UPDATE shutdown_targets SET ready=?,checked_at=?,error=?,ip=? WHERE system_id=? AND node=? AND address=? AND host_key=? AND fingerprint=?`,
		ok, time.Now().Unix(), text, ip, t.System, t.Node, t.Access.Address, t.hostKey, t.Access.Fingerprint); e != nil {
		return e
	}
	if err != nil {
		return bad("%s: %v", t.Name, err)
	}
	return nil
}

var errKey = errors.New("shutdown key")

type keyError string

func (e keyError) Error() string        { return string(e) }
func (e keyError) Is(target error) bool { return target == errKey }

// probe asks for something that only an unrestricted key would do.
func (m *Manager) probe(ctx context.Context, t Target) error {
	key, err := m.vault.Get(t.System, vault.Always, secretName(t.Node))
	if err != nil {
		return err
	}
	a, _ := rand.Int(rand.Reader, big.NewInt(1<<30))
	b, _ := rand.Int(rand.Reader, big.NewInt(1<<30))
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := m.shell.Run(ctx, m.address(ctx, t), t.hostKey, key, fmt.Sprintf("echo $((%d+%d))", a, b))
	sum := new(big.Int).Add(a, b).String()
	switch {
	case strings.Contains(out, sum):
		return keyError("this key can run any command there. Remove it from authorized_keys, and add the whole line that the controller shows")
	case err != nil:
		return plugin.Explain(err)
	case strings.TrimSpace(out) != ready:
		return keyError("the server gave an unexpected answer. Make sure that the whole line was added, and that /sbin/shutdown exists there")
	}
	return nil
}

// address uses the last known IP address when the name can't be looked up,
// because the server that answers DNS may already be off.
func (m *Manager) address(ctx context.Context, t Target) string {
	if t.ip != "" && resolve(ctx, t.Access.Address) == "" {
		_, port, _ := net.SplitHostPort(t.Access.Address)
		return net.JoinHostPort(t.ip, port)
	}
	return t.Access.Address
}

func resolve(ctx context.Context, addr string) string {
	host, _, _ := net.SplitHostPort(addr)
	if _, err := netip.ParseAddr(host); err == nil {
		return host
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return ""
	}
	return ips[0].Unmap().String()
}

// alive reports whether a machine still answers. A refused connection counts,
// because a server that is still stopping its guests has already closed SSH.
func alive(ctx context.Context, addr string) bool {
	d := net.Dialer{Timeout: 3 * time.Second}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err == nil {
		c.Close()
		return true
	}
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET)
}
