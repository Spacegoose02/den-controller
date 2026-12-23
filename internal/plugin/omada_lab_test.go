package plugin

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestOmadaLab tries blocking on a real Omada controller that nobody needs. It
// has to know at least one Wi-Fi device. DEN_LAB_OMADA holds its address, and
// each of these the client ID and secret of an app, with a space in between:
// DEN_LAB_VIEWER with the role Viewer, DEN_LAB_CONTROL with the one from the
// page, and DEN_LAB_ADMIN with the role Admin.
func TestOmadaLab(t *testing.T) {
	base := os.Getenv("DEN_LAB_OMADA")
	if base == "" {
		t.Skip("needs a test controller")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	app := func(name string) *Client {
		id, secret, _ := strings.Cut(os.Getenv(name), " ")
		secrets := map[string]string{"clientId": id, "clientSecret": secret}
		return &Client{Base: base, HTTP: NewHTTP(os.Getenv("DEN_LAB_PIN")), Secret: func(n string) (string, error) { return secrets[n], nil }}
	}
	viewer, control, admin := app("DEN_LAB_VIEWER"), app("DEN_LAB_CONTROL"), app("DEN_LAB_ADMIN")
	for _, x := range []struct {
		name         string
		c            *Client
		look, change error
	}{{"viewer", viewer, nil, ErrReadOnly}, {"control", control, ErrTooPowerful, nil}, {"admin", admin, ErrTooPowerful, ErrTooMuch}} {
		if err := Omada.ReadOnly(ctx, x.c); !errors.Is(err, x.look) {
			t.Errorf("%s as the read-only credential: %v, want %v", x.name, err, x.look)
		}
		if err := omadaControl(ctx, x.c); !errors.Is(err, x.change) {
			t.Errorf("%s as the control credential: %v, want %v", x.name, err, x.change)
		}
	}
	find := func(id string) NetDevice {
		t.Helper()
		list, err := omadaDevices(ctx, viewer)
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(list, func(d NetDevice) bool { return d.ID == id || id == "" && !d.Blocked && d.Fixed == "" })
		if at < 0 {
			t.Fatalf("%q isn't on the list: %+v", id, list)
		}
		return list[at]
	}
	d := find("")
	if err := omadaBlock(ctx, viewer, d.ID, true); !errors.Is(err, ErrReadOnly) {
		t.Errorf("a viewer could block: %v", err)
	}
	for _, blocked := range []bool{true, false} {
		if err := omadaBlock(ctx, control, d.ID, blocked); err != nil {
			t.Fatal(err)
		}
		if find(d.ID).Blocked != blocked {
			t.Errorf("%s: want blocked %v", d.Name, blocked)
		}
	}
}
