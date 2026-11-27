package cli

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Config is ~/.config/ship/config.json. The file holds the token, so it is written 0600.
type Config struct {
	APIURL string `json:"apiUrl,omitempty"`
	Token  string `json:"token,omitempty"`
	Org    string `json:"org,omitempty"`
	// Current is the last sandbox created or forked: the `current` alias.
	Current string `json:"current,omitempty"`
	// Conversations maps sandbox id -> last conversation prompted from this computer.
	Conversations map[string]string `json:"conversations,omitempty"`
	// PendingLogin is an agent sign-in that waits for a human to approve it.
	PendingLogin *PendingLogin `json:"pendingLogin,omitempty"`
}

// PendingLogin remembers a started agent sign-in so `ship login --wait` can resume it.
type PendingLogin struct {
	APIURL    string `json:"apiUrl"`
	PollToken string `json:"pollToken"`
	ClaimURL  string `json:"claimUrl"`
	ClaimCode string `json:"claimCode"`
	ExpiresAt string `json:"expiresAt"`
	Interval  int    `json:"interval"`
}

// configDir returns $SHIP_CONFIG_DIR, $XDG_CONFIG_HOME/ship or ~/.config/ship.
func (a *App) configDir() string {
	if d := a.getenv("SHIP_CONFIG_DIR"); d != "" {
		return d
	}
	if d := a.getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "ship")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".config", "ship")
}

func (a *App) configPath() string { return filepath.Join(a.configDir(), "config.json") }

func (a *App) loadConfig() error {
	b, err := os.ReadFile(a.configPath())
	if errors.Is(err, fs.ErrNotExist) {
		a.cfg = &Config{}
		return nil
	}
	if err != nil {
		return err
	}
	cfg := &Config{}
	if err := json.Unmarshal(b, cfg); err != nil {
		return err
	}
	a.cfg = cfg
	return nil
}

func (a *App) saveConfig() error {
	dir := a.configDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(a.cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), a.configPath())
}
