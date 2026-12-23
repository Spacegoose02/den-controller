package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var capable = map[string]bool{"chrome.exe": true, "msedge.exe": true, "brave.exe": true, "vivaldi.exe": true, "chromium.exe": true}

// findBrowser prefers the default browser. Edge comes with Windows, so there
// is nearly always one.
func findBrowser() string {
	if id := readString(registry.CURRENT_USER, `Software\Microsoft\Windows\Shell\Associations\UrlAssociations\https\UserChoice`, "ProgId"); id != "" {
		if exe := exePath(readString(registry.CLASSES_ROOT, id+`\shell\open\command`, "")); usable(exe) {
			return exe
		}
	}
	for _, name := range []string{"chrome.exe", "msedge.exe", "brave.exe", "vivaldi.exe"} {
		for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
			if exe := exePath(readString(root, `Software\Microsoft\Windows\CurrentVersion\App Paths\`+name, "")); usable(exe) {
				return exe
			}
		}
	}
	return ""
}

func usable(exe string) bool {
	if !capable[strings.ToLower(filepath.Base(exe))] {
		return false
	}
	st, err := os.Stat(exe)
	return err == nil && !st.IsDir()
}

func readString(root registry.Key, path, name string) string {
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	s, kind, err := k.GetStringValue(name)
	if err != nil {
		return ""
	}
	if kind == registry.EXPAND_SZ {
		if x, err := registry.ExpandString(s); err == nil {
			return x
		}
	}
	return s
}

// exePath takes the program out of a command line such as "C:\...\chrome.exe" -- "%1".
func exePath(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if rest, ok := strings.CutPrefix(cmd, `"`); ok {
		exe, _, _ := strings.Cut(rest, `"`)
		return exe
	}
	if i := strings.Index(strings.ToLower(cmd), ".exe"); i >= 0 {
		return cmd[:i+4]
	}
	return cmd
}

func openTab(url string) error {
	u, err := windows.UTF16PtrFromString(url)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, nil, u, nil, nil, windows.SW_SHOWNORMAL)
}

func detach(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
}
