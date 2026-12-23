// Command den-app is the Windows and Linux app. It opens the controller in a
// window of its own, drawn by the Chrome, Edge or similar browser that is
// already installed.
//
// It has no web view of its own on purpose. Passkeys belong to the browser and
// the system: Linux web views have none, and a separate one on Windows wouldn't
// see the passkeys saved in Chrome.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

var version = "dev"

type config struct {
	Address string `json:"address"`
}

func configFile() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "den-controller", "app.json"), nil
}

func loadConfig(file string) (c config, err error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return config{}, fmt.Errorf("the saved settings are damaged: %w", err)
	}
	// The file could have been edited by hand, and the address goes on a command line.
	if c.Address != "" {
		if c.Address, err = normalize(c.Address); err != nil {
			return config{}, err
		}
	}
	return c, nil
}

func saveConfig(file string, c config) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp := file + ".new"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

func main() {
	setup := flag.Bool("setup", false, "choose another controller address")
	show := flag.Bool("version", false, "print the version")
	flag.Parse()
	if *show {
		fmt.Println(version)
		return
	}
	if err := run(*setup); err != nil {
		fmt.Fprintln(os.Stderr, "den-controller:", err)
		os.Exit(1)
	}
}

func run(setup bool) error {
	file, err := configFile()
	if err != nil {
		return err
	}
	c, err := loadConfig(file)
	first := result{}
	if err != nil {
		first = result{State: "error", Message: err.Error()}
	}
	if c.Address != "" && !setup {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		first = probe(ctx, nil, c.Address)
		cancel()
		// The browser explains every other problem well, but not a VPN that is off.
		if first.State != "offline" {
			_, err := openWindow(c.Address)
			return err
		}
	}
	return servePage(file, c.Address, first)
}
