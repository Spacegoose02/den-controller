package undo

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestOpenWrtCommands(t *testing.T) {
	all := OpenWrtCommands()
	if out := os.Getenv("DEN_LAB_COMMANDS"); out != "" { // for lab/openwrt.py
		if err := os.WriteFile(out, []byte(all), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(all, "\t") {
		t.Error("a tab makes the shell complete a word instead")
	}
	if strings.Count(all, "\nEND_OF_FILE\n") != 4 {
		t.Error("a file ends too early")
	}
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(all)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v: %s", err, out)
	}
}
