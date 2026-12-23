package patch

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/shutdown"
	"github.com/Spacegoose02/den-controller/internal/sshx"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

const (
	secretName = "update-key"
	// entry is the row for the address that the owner gave. A cluster's other
	// nodes are learned through it.
	entry = "@"
)

var errKey = errors.New("update key")

type keyError string

func (e keyError) Error() string        { return string(e) }
func (e keyError) Is(target error) bool { return target == errKey }

// A cluster shares /etc/pve, so one setup reaches all of its nodes. Only root
// can read or write there.
const (
	pveScript = "/etc/pve/priv/den-update.sh"
	aptScript = "/usr/local/sbin/den-update.sh"
)

// setup is what the owner runs on the server, or on any one node of a cluster.
func setup(kind, public string) string {
	file := aptScript
	if kind == plugin.Proxmox.ID {
		file = pveScript
	}
	line := `restrict,command="/bin/sh ` + file + `" ` + public + ` den-controller-update`
	s := "cat > " + file + " <<'DEN_UPDATE'\n" + script + "DEN_UPDATE\n" +
		"chmod 700 " + file + " 2>/dev/null\n" +
		"mkdir -p /root/.ssh\n" +
		`printf '\n%s\n' '` + line + "' >> /root/.ssh/authorized_keys\n" +
		"chmod 600 /root/.ssh/authorized_keys 2>/dev/null\n"
	if kind == plugin.Proxmox.ID {
		// Each node's address and SSH host keys, asked for over the cluster's
		// own trusted connections.
		s += `for n in $(ls /etc/pve/nodes); do
  ip=$(sed -n "s/^.*\"$n\": *{[^}]*\"ip\": *\"\([^\"]*\)\".*/\1/p" /etc/pve/.members)
  if [ "$n" = "$(hostname)" ]; then keys=$(cat /etc/ssh/ssh_host_*_key.pub)
  else keys=$(ssh -n -o BatchMode=yes -o ConnectTimeout=5 -o HostKeyAlias=$n $([ -f /etc/pve/nodes/$n/ssh_known_hosts ] && echo "-o UserKnownHostsFile=/etc/pve/nodes/$n/ssh_known_hosts") root@${ip:-$n} 'cat /etc/ssh/ssh_host_*_key.pub'); fi
  echo "$keys" | while read -r type key rest; do [ -z "$key" ] || echo "node=$n|$ip|$type $key"; done
done > /etc/pve/priv/den-update.nodes
`
	}
	return s + "for f in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf $f; done\n"
}

// Prepare makes a new key for a system. It does nothing until Verify has
// proved that it is restricted.
func (m *Manager) Prepare(ctx context.Context, system, address string) (name string, err error) {
	s, err := m.sys.Get(system)
	if err != nil {
		return "", err
	}
	if !can(s.Kind) {
		return s.Name, bad("this type of system can't be updated from here")
	}
	addr, err := shutdown.CleanAddress(address)
	if err != nil {
		return s.Name, err
	}
	if m.running() {
		return s.Name, bad("wait until the updates that are running are done")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	hostKey, fp, err := m.shell.HostKey(ctx, addr)
	if err != nil {
		return s.Name, bad("SSH on %s: %v", addr, plugin.Explain(err))
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return s.Name, err
	}
	block, err := ssh.MarshalPrivateKey(priv, "den-controller-update")
	if err != nil {
		return s.Name, err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return s.Name, err
	}
	tx, err := m.db.Begin()
	if err != nil {
		return s.Name, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM patch_servers WHERE system_id=?`, system); err != nil {
		return s.Name, err
	}
	if _, err := tx.Exec(`INSERT INTO patch_access (system_id,public_key) VALUES (?,?) ON CONFLICT DO UPDATE SET public_key=excluded.public_key`,
		system, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp)))); err != nil {
		return s.Name, err
	}
	if _, err := tx.Exec(`INSERT INTO patch_servers (system_id,node,address,host_key,fingerprint) VALUES (?,?,?,?,?)`, system, entry, addr, hostKey, fp); err != nil {
		return s.Name, err
	}
	// Like the shutdown key, this is in "always" because its forced command
	// limits it, which Verify proves. Otherwise nothing could run at night.
	if err := m.vault.Put(tx, system, vault.Always, secretName, string(pem.EncodeToMemory(block))); err != nil {
		return s.Name, err
	}
	return s.Name, tx.Commit()
}

// Forget deletes a system's update key.
func (m *Manager) Forget(system string) (name string, err error) {
	s, err := m.sys.Get(system)
	if err != nil {
		return "", err
	}
	if m.running() {
		return s.Name, bad("wait until the updates that are running are done")
	}
	tx, err := m.db.Begin()
	if err != nil {
		return s.Name, err
	}
	defer tx.Rollback()
	for _, q := range []string{`DELETE FROM patch_servers WHERE system_id=?`, `DELETE FROM patch_access WHERE system_id=?`,
		`DELETE FROM credentials WHERE system_id=? AND grp='always' AND name='` + secretName + `'`} {
		if _, err := tx.Exec(q, system); err != nil {
			return s.Name, err
		}
	}
	return s.Name, tx.Commit()
}

// probe asks for something that only an unrestricted key would do.
func (m *Manager) probe(ctx context.Context, system, address, hostKey string) error {
	a, _ := rand.Int(rand.Reader, big.NewInt(1<<30))
	b, _ := rand.Int(rand.Reader, big.NewInt(1<<30))
	out, err := m.ask(ctx, system, address, hostKey, fmt.Sprintf("echo den=$((%d+%d))", a, b))
	if out.one("den") != "" {
		return keyError("this key can run any command there. Remove its line from authorized_keys, and run all of the setup commands again")
	}
	if errors.Is(err, sshx.ErrLogin) {
		return errors.New("the server refused the key. Run the setup commands there first")
	}
	return err
}

// Verify proves that the key works and is restricted, finds the nodes of a
// cluster, and reads what each server would install.
func (m *Manager) Verify(ctx context.Context, system string) (name string, err error) {
	s, err := m.sys.Get(system)
	if err != nil {
		return "", err
	}
	rows, _, err := m.stored()
	if err != nil {
		return s.Name, err
	}
	first, ok := rows[system][entry]
	if !ok {
		return s.Name, bad("set up update access first")
	}
	err = m.probe(ctx, system, first.address, first.hostKey)
	m.record(system, entry, first, nil, err)
	if err != nil {
		return s.Name, bad("%s: %v", s.Name, err)
	}
	if s.Kind != plugin.Proxmox.ID {
		if err := m.keep(system, "", first); err != nil {
			return s.Name, err
		}
		return s.Name, m.check(ctx, system, "", s.Name)
	}
	out, err := m.ask(ctx, system, first.address, first.hostKey, "nodes")
	if err != nil {
		return s.Name, bad("%s: %v", s.Name, err)
	}
	nodes := map[string]*row{}
	offers := map[string]sshx.HostKey{}
	var order []string
	for _, l := range out["node"] {
		p := strings.SplitN(l, "|", 3)
		if len(p) != 3 {
			continue
		}
		if nodes[p[0]] == nil {
			ip := p[1]
			if ip == "" { // a server without a cluster
				ip, _, _ = net.SplitHostPort(first.address)
			}
			_, port, _ := net.SplitHostPort(first.address)
			nodes[p[0]] = &row{address: net.JoinHostPort(ip, port)}
			order = append(order, p[0])
		}
		// The key that this server offers has to be one that the cluster vouched for.
		k, e := sshx.ParseHostKey(p[2])
		if x := nodes[p[0]]; e == nil && x.hostKey == "" {
			o, seen := offers[p[0]]
			if !seen {
				c, cancel := context.WithTimeout(ctx, 10*time.Second)
				o.Key, o.Fingerprint, e = m.shell.HostKey(c, x.address)
				cancel()
				offers[p[0]] = o
				x.err = "its SSH key isn't the one that the cluster knows"
				if e != nil {
					x.err = plugin.Explain(e).Error()
				}
			}
			if o.Key == k.Key {
				x.hostKey, x.fingerprint, x.err = o.Key, o.Fingerprint, ""
			}
		}
	}
	if len(nodes) == 0 {
		return s.Name, bad("the setup found no nodes. Run all of the setup commands again")
	}
	var failed []string
	for _, n := range order {
		x := nodes[n]
		if x.hostKey != "" {
			if err := m.probe(ctx, system, x.address, x.hostKey); err != nil {
				x.err = err.Error()
			}
		}
		if x.err != "" {
			failed = append(failed, n+": "+x.err)
			if old, ok := rows[system][n]; ok && x.hostKey == "" {
				m.record(system, n, old, nil, errors.New(x.err))
				continue
			}
			x.ready = false
			if _, err := m.db.Exec(`INSERT INTO patch_servers (system_id,node,address,host_key,fingerprint,checked_at,error) VALUES (?,?,?,?,?,?,?)
				ON CONFLICT DO UPDATE SET address=excluded.address,host_key=excluded.host_key,fingerprint=excluded.fingerprint,ready=0,checked_at=excluded.checked_at,error=excluded.error`,
				system, n, x.address, x.hostKey, x.fingerprint, m.now().Unix(), x.err); err != nil {
				return s.Name, err
			}
			continue
		}
		if err := m.keep(system, n, *x); err != nil {
			return s.Name, err
		}
		if err := m.check(ctx, system, n, n); err != nil {
			failed = append(failed, err.Error())
		}
	}
	if len(failed) > 0 {
		return s.Name, bad("%s", strings.Join(failed, ". "))
	}
	return s.Name, nil
}

func (m *Manager) keep(system, node string, x row) error {
	_, err := m.db.Exec(`INSERT INTO patch_servers (system_id,node,address,host_key,fingerprint,ready,checked_at) VALUES (?,?,?,?,?,1,?)
		ON CONFLICT DO UPDATE SET address=excluded.address,host_key=excluded.host_key,fingerprint=excluded.fingerprint,ready=1,checked_at=excluded.checked_at,error=''`,
		system, node, x.address, x.hostKey, x.fingerprint, m.now().Unix())
	return err
}

// check reads what a server would install, from the package lists it has.
func (m *Manager) check(ctx context.Context, system, node, name string) error {
	rows, _, err := m.stored()
	if err != nil {
		return err
	}
	x, ok := rows[system][node]
	if !ok || !x.ready {
		return bad("set up update access for %s first", name)
	}
	out, err := m.ask(ctx, system, x.address, x.hostKey, "list")
	if err == nil && out.one("listed") == "" {
		err = errSilent
	}
	if err != nil {
		m.record(system, node, x, nil, err)
		return bad("%s: %v", name, err)
	}
	r := &Report{Count: len(out["pkg"]), Remove: out["remove"], Restart: out.one("restart") != "", Ceph: out.one("ceph") != ""}
	for _, p := range out["pkg"] {
		if f := strings.Split(p, "|"); len(f) == 4 && f[3] == "1" {
			r.Security = append(r.Security, f[0])
		}
	}
	m.record(system, node, x, r, nil)
	return nil
}

// record stores the result of a check. A key that turned out to be too powerful
// stops being used. A server that just couldn't be reached stays ready.
func (m *Manager) record(system, node string, x row, r *Report, err error) {
	text, ready := "", x.ready || node == entry
	if err != nil {
		text, ready = err.Error(), x.ready && !errors.Is(err, errKey)
	}
	if r == nil {
		r = &x.report
	}
	raw, _ := json.Marshal(r)
	// The host key is part of the condition, so an answer from an earlier setup
	// never marks a newer one as ready.
	_, _ = m.db.Exec(`UPDATE patch_servers SET ready=?,checked_at=?,error=?,report=? WHERE system_id=? AND node=? AND address=? AND host_key=?`,
		ready, m.now().Unix(), text, raw, system, node, x.address, x.hostKey)
}
