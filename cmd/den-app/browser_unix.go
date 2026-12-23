//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// browsers that open app windows, with the names their commands and Flatpaks have.
var browsers = []struct {
	desktop  string // part of the .desktop file's name
	commands []string
}{
	{"chrome", []string{"google-chrome-stable", "google-chrome", "com.google.Chrome"}},
	{"chromium", []string{"chromium", "chromium-browser", "org.chromium.Chromium"}},
	{"brave", []string{"brave-browser", "brave", "com.brave.Browser"}},
	{"edge", []string{"microsoft-edge-stable", "microsoft-edge", "com.microsoft.Edge"}},
	{"vivaldi", []string{"vivaldi-stable", "vivaldi", "com.vivaldi.Vivaldi"}},
}

func findBrowser() string {
	preferred := ""
	if out, err := exec.Command("xdg-settings", "get", "default-web-browser").Output(); err == nil {
		preferred = strings.ToLower(string(out))
	}
	other := ""
	for _, b := range browsers {
		for _, c := range b.commands {
			exe := lookup(c)
			if exe == "" {
				continue
			}
			if strings.Contains(preferred, b.desktop) {
				return exe
			}
			if other == "" {
				other = exe
			}
			break
		}
	}
	return other
}

// lookup also checks where Flatpak puts its commands, which PATH often lacks.
func lookup(name string) string {
	if exe, err := exec.LookPath(name); err == nil {
		return exe
	}
	dirs := []string{"/var/lib/flatpak/exports/bin"}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local/share/flatpak/exports/bin"))
	}
	for _, d := range dirs {
		if exe, err := exec.LookPath(filepath.Join(d, name)); err == nil {
			return exe
		}
	}
	return ""
}

func openTab(url string) error { return start("xdg-open", url) }

func detach(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
