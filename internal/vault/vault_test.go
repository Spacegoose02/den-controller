package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Spacegoose02/den-controller/internal/db"
)

const secret = "correct-horse-token-value"

func setup(t *testing.T) (*Vault, string, string) {
	t.Helper()
	dir := t.TempDir()
	data, keys := filepath.Join(dir, "data"), filepath.Join(dir, "keys", "k")
	os.MkdirAll(data, 0o700)
	d, err := db.Open(filepath.Join(data, "den.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := d.Exec(`INSERT INTO systems (id,kind,name,url,created_at) VALUES ('a','x','A','',0),('b','x','B','',0)`); err != nil {
		t.Fatal(err)
	}
	v, err := Open(d, keys, data)
	if err != nil {
		t.Fatal(err)
	}
	return v, data, keys
}

// A stolen copy of the data folder must not give up a credential.
func TestDataFolderHoldsNoSecret(t *testing.T) {
	v, data, keys := setup(t)
	if err := v.SetPassphrase("a long passphrase"); err != nil {
		t.Fatal(err)
	}
	for _, g := range []Group{Always, Locked} {
		if err := v.Put(v.db, "a", g, "token", secret); err != nil {
			t.Fatal(err)
		}
		if got, err := v.Get("a", g, "token"); err != nil || got != secret {
			t.Fatalf("%s: got %q, %v", g, got, err)
		}
	}
	key, _ := os.ReadFile(keys)
	files, _ := filepath.Glob(data + "/*")
	if len(files) == 0 {
		t.Fatal("no files to look at")
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if bytes.Contains(b, []byte(secret)) || bytes.Contains(b, key) || bytes.Contains(b, []byte("a long passphrase")) {
			t.Errorf("%s contains a secret", f)
		}
	}
	// Opening it with another key must fail.
	v.always = random(32)
	if _, err := v.Get("a", Always, "token"); err == nil {
		t.Error("a different key file opened the credential")
	}
}

func TestKeyFileRules(t *testing.T) {
	v, data, keys := setup(t)
	if _, err := Open(v.db, filepath.Join(data, "k"), data); err == nil {
		t.Error("accepted a key file inside the data folder")
	}
	link := filepath.Join(filepath.Dir(data), "link")
	os.Symlink(data, link)
	if _, err := Open(v.db, filepath.Join(link, "k"), data); err == nil {
		t.Error("accepted a key file inside the data folder through a symlink")
	}
	if err := v.Put(v.db, "a", Always, "token", secret); err != nil {
		t.Fatal(err)
	}
	os.Remove(keys)
	if _, err := Open(v.db, keys, data); err == nil {
		t.Error("made a new key although old credentials need the missing one")
	}
}

func TestLockedGroup(t *testing.T) {
	v, _, _ := setup(t)
	now := time.Now()
	v.now = func() time.Time { return now }
	if err := v.SetPassphrase("short"); !errors.Is(err, ErrWeak) {
		t.Errorf("weak passphrase: %v", err)
	}
	if err := v.SetPassphrase("first passphrase"); err != nil {
		t.Fatal(err)
	}
	if err := v.SetPassphrase("other passphrase"); !errors.Is(err, ErrHasPassphrase) {
		t.Errorf("second passphrase: %v", err)
	}
	if err := v.Put(v.db, "a", Locked, "token", secret); err != nil {
		t.Fatal(err)
	}
	now = now.Add(UnlockFor)
	if _, err := v.Get("a", Locked, "token"); !errors.Is(err, ErrLocked) {
		t.Errorf("after the time is up: %v", err)
	}
	if err := v.Unlock("wrong passphrase"); !errors.Is(err, ErrPassphrase) {
		t.Errorf("wrong passphrase: %v", err)
	}
	if err := v.ChangePassphrase("first passphrase", "second passphrase"); err != nil {
		t.Fatal(err)
	}
	if err := v.Unlock("first passphrase"); !errors.Is(err, ErrPassphrase) {
		t.Errorf("old passphrase still works: %v", err)
	}
	if err := v.Unlock("second passphrase"); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Get("a", Locked, "token"); err != nil || got != secret {
		t.Errorf("got %q, %v", got, err)
	}
}

// Moving a sealed value to another system must not work.
func TestSealedValueIsTiedToItsPlace(t *testing.T) {
	v, _, _ := setup(t)
	if err := v.Put(v.db, "a", Always, "token", secret); err != nil {
		t.Fatal(err)
	}
	if _, err := v.db.Exec(`UPDATE credentials SET system_id='b'`); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Get("b", Always, "token"); err == nil {
		t.Error("a credential could be moved to another system")
	}
}
