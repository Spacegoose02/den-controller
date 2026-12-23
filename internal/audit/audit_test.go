package audit

import (
	"path/filepath"
	"testing"

	"github.com/Spacegoose02/den-controller/internal/db"
)

func TestVerifyFindsChanges(t *testing.T) {
	for name, sql := range map[string]string{
		"edited":  `UPDATE audit SET actor='someone else' WHERE id=2`,
		"removed": `DELETE FROM audit WHERE id=2`,
	} {
		t.Run(name, func(t *testing.T) {
			d, err := db.Open(filepath.Join(t.TempDir(), "x.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			l, _ := New(d, "")
			for range 4 {
				if err := l.Add(Entry{Actor: "me", Action: "Test"}); err != nil {
					t.Fatal(err)
				}
			}
			if id, err := l.Verify(); id != 0 || err != nil {
				t.Fatalf("untouched log: %d, %v", id, err)
			}
			if _, err := d.Exec(sql); err != nil {
				t.Fatal(err)
			}
			if id, _ := l.Verify(); id == 0 {
				t.Error("the change was not noticed")
			}
		})
	}
}
