// Package login keeps the Instagram login ReelVault uses between runs.
//
// Only the cookies Instagram hands out after a login are stored. The password is typed on
// Instagram's own page and never reaches ReelVault.
package login

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Taki7980/reelvault/internal/config"
	"github.com/Taki7980/reelvault/internal/cookies"
)

// Save stores the login in ReelVault's own file and returns its path.
func Save(jar *cookies.Jar) (string, error) {
	path, err := config.LoginPath()
	if err != nil {
		return "", err
	}
	if err := cookies.SaveLogin(path, jar); err != nil {
		return "", fmt.Errorf("save login: %w", err)
	}
	return path, removeIfExists(oldPath(path))
}

// Delete removes the saved login. A cookies.txt the user keeps somewhere else is left alone.
func Delete() error {
	path, err := config.LoginPath()
	if err != nil {
		return err
	}
	return errors.Join(removeIfExists(path), removeIfExists(oldPath(path)))
}

// Owns reports whether path is ReelVault's own login file, and not one the user maintains.
func Owns(path string) bool {
	own, err := config.LoginPath()
	return err == nil && path != "" && (filepath.Clean(path) == own || filepath.Clean(path) == oldPath(own))
}

// Upgrade moves a login that an older release stored as readable text into the current file. The old
// file is removed only after the new one was read back. It reports whether cfg changed.
func Upgrade(cfg *config.Config) (bool, error) {
	path, err := config.LoginPath()
	if err != nil || cfg.CookiesFile == "" || filepath.Clean(cfg.CookiesFile) != oldPath(path) {
		return false, err
	}
	old, err := cookies.LoadFile(cfg.CookiesFile)
	if err != nil || !old.HasSessionID() {
		return false, err
	}
	if err := cookies.SaveLogin(path, old); err != nil {
		return false, err
	}
	back, err := cookies.LoadFile(path)
	if err != nil {
		return false, err
	}
	if back.CookieHeader() != old.CookieHeader() {
		return false, errors.New("the login did not survive being moved, so the old file was kept")
	}
	if err := os.Remove(cfg.CookiesFile); err != nil {
		return false, err
	}
	cfg.CookiesFile = path
	return true, nil
}

// Refresh stores cookies that Instagram renewed during a run, if the login in use is the saved one.
func Refresh(savedAt string, before, after *cookies.Jar) error {
	if !Owns(savedAt) || after == nil || before == after || !after.IsAuthenticated() {
		return nil
	}
	return cookies.SaveLogin(savedAt, after)
}

func oldPath(path string) string {
	return filepath.Join(filepath.Dir(path), config.OldLoginFileName)
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
