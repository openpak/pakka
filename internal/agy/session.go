package agy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const tokenFile = "antigravity-oauth-token-unified"

type loginSnapshot struct {
	source, local string
	original      []byte
}

// Each invocation has a private home. The CLI atomically replaces its token
// file, so a symlink alone would lose the refresh when we remove the home.
func sessionHome(oauth bool) (string, loginSnapshot, error) {
	home, err := os.MkdirTemp("", "pakka-agy-")
	var login loginSnapshot
	if err != nil || !oauth {
		return home, login, err
	}
	if err = login.prepare(home); err != nil {
		os.RemoveAll(home)
		return "", login, fmt.Errorf("agy login setup: %w", err)
	}
	return home, login, nil
}

func (l *loginSnapshot) prepare(home string) error {
	parent, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(".gemini", "antigravity-cli")
	target := filepath.Join(home, dir)
	if err := os.MkdirAll(target, 0700); err != nil {
		return err
	}
	for _, name := range []string{tokenFile + "-session", "installation_id"} {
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
	l.source = filepath.Join(parent, dir, tokenFile)
	l.local = filepath.Join(target, tokenFile)
	l.original, err = os.ReadFile(l.source)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.WriteFile(l.local, l.original, 0600)
}

var refreshMu sync.Mutex

type oauthLogin struct {
	Email string `json:"id_token_email"`
	Token struct {
		Access  string    `json:"access_token"`
		Refresh string    `json:"refresh_token"`
		Expiry  time.Time `json:"expiry"`
	} `json:"token"`
}

// Only promote a newer token from a successful call for the same login.
// Serialize the comparison and rename across all clients in this process.
func (l loginSnapshot) persist() error {
	if len(l.original) == 0 {
		return nil
	}
	info, err := os.Lstat(l.local)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return errors.New("invalid OAuth token file")
	}
	data, err := os.ReadFile(l.local)
	if err != nil || bytes.Equal(data, l.original) {
		return err
	}
	var old, next oauthLogin
	if json.Unmarshal(l.original, &old) != nil || json.Unmarshal(data, &next) != nil ||
		old.Email != next.Email || next.Token.Access == "" || next.Token.Refresh == "" ||
		!next.Token.Expiry.After(old.Token.Expiry) || !next.Token.Expiry.After(time.Now()) {
		return errors.New("invalid OAuth renewal")
	}
	refreshMu.Lock()
	defer refreshMu.Unlock()
	current, err := os.ReadFile(l.source)
	if err != nil || !bytes.Equal(current, l.original) {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(l.source), ".oauth-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), l.source)
}
