package main

import (
	"os"
	"os/exec"
	"time"
)

// openWindow shows a page in a window of its own. When no browser that can do
// that is installed, it uses a normal tab and returns false.
func openWindow(url string) (own bool, err error) {
	exe := os.Getenv("DEN_APP_BROWSER")
	if exe == "" {
		exe = findBrowser()
	}
	if exe != "" {
		// The browser's usual profile, because that is where the passkeys are.
		if err := start(exe, "--app="+url); err == nil {
			return true, nil
		}
	}
	return false, openTab(url)
}

func start(exe string, args ...string) error {
	c := exec.Command(exe, args...)
	detach(c)
	if err := c.Start(); err != nil {
		return err
	}
	// A browser that is already running takes the page over, and this second
	// one ends. Closing the app's own window before then could end them both.
	done := make(chan struct{})
	go func() { c.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(handover):
	}
	return nil
}

// handover is how long a running browser gets to take a page over.
const handover = 3 * time.Second
