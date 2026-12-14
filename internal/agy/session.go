package agy

import (
	"fmt"
	"os"
	"path/filepath"
)

// sessionHome gives one CLI invocation its own history, logs and caches.
// Only the CLI's login, refresh lock and installation identity are shared.
func sessionHome(oauth bool) (string, error) {
	home, err := os.MkdirTemp("", "pakka-agy-")
	if err != nil {
		return "", err
	}
	if !oauth {
		return home, nil
	}
	err = linkLogin(home)
	if err != nil {
		os.RemoveAll(home)
		return "", fmt.Errorf("agy login setup: %w", err)
	}
	return home, nil
}

func linkLogin(home string) error {
	parent, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(".gemini", "antigravity-cli")
	target := filepath.Join(home, dir)
	if err := os.MkdirAll(target, 0700); err != nil {
		return err
	}
	for _, name := range []string{"antigravity-oauth-token-unified", "antigravity-oauth-token-unified-session", "installation_id"} {
		src := filepath.Join(parent, dir, name)
		if _, err := os.Stat(src); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		if err := os.Symlink(src, filepath.Join(target, name)); err != nil {
			return err
		}
	}
	return nil
}
