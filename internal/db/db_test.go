package db

import (
	"path/filepath"
	"testing"
)

func TestFeatureMigrations(t *testing.T) {
	defer func(f []feature) { features = f }(features)
	path := filepath.Join(t.TempDir(), "den.db")
	Add("notes", `CREATE TABLE notes (id INTEGER PRIMARY KEY)`)
	for _, want := range []int{0, 1} {
		d, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM notes`).Scan(&n); err != nil || n != want {
			t.Errorf("%d rows, want %d: %v", n, want, err)
		}
		d.Exec(`INSERT INTO notes DEFAULT VALUES`)
		d.Close()
	}
	// A later step runs on its own, and an older build refuses the database.
	features[len(features)-1].steps = append(features[len(features)-1].steps, `ALTER TABLE notes ADD COLUMN text TEXT`)
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE notes SET text='x'`); err != nil {
		t.Error(err)
	}
	d.Close()
	features[len(features)-1].steps = features[len(features)-1].steps[:1]
	if _, err := Open(path); err == nil {
		t.Error("an older build opened a newer database")
	}
}
