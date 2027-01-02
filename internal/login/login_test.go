package login

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Taki7980/reelvault/internal/config"
	"github.com/Taki7980/reelvault/internal/cookies"
)

func jar(session string) *cookies.Jar {
	exp := time.Now().Add(24 * time.Hour).Unix()
	return &cookies.Jar{Cookies: []cookies.Cookie{
		{Domain: ".instagram.com", Path: "/", Name: "sessionid", Value: session, Secure: true, Expires: exp},
	}}
}

// ownDir points ReelVault's settings folder at an empty one.
func ownDir(t *testing.T) string {
	base := t.TempDir()
	t.Setenv("LOCALAPPDATA", base)
	t.Setenv("XDG_CONFIG_HOME", base)
	dir, err := config.Dir()
	if err != nil || filepath.Dir(dir) != base {
		t.Fatalf("settings folder = %s, %v", dir, err)
	}
	return dir
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, os.ErrNotExist)
}

func TestUpgradeReplacesTheReadableLogin(t *testing.T) {
	dir := ownDir(t)
	old := filepath.Join(dir, "cookies.txt")
	if err := cookies.WriteNetscape(old, jar("one")); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.RememberLogin(old)
	changed, err := Upgrade(&cfg)
	if err != nil || !changed {
		t.Fatalf("changed=%t err=%v", changed, err)
	}
	if exists(old) {
		t.Fatal("the readable login is still there")
	}
	got, err := cookies.LoadFile(cfg.CookiesFile)
	if err != nil || got.SessionID() != "one" {
		t.Fatalf("login after the upgrade: %v", err)
	}
	if changed, err := Upgrade(&cfg); changed || err != nil {
		t.Fatalf("second upgrade: changed=%t err=%v", changed, err)
	}
}

func TestTheUsersOwnFileIsNeverTouched(t *testing.T) {
	ownDir(t)
	mine := filepath.Join(t.TempDir(), "cookies.txt")
	if err := cookies.WriteNetscape(mine, jar("mine")); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.RememberLogin(mine)
	if changed, err := Upgrade(&cfg); changed || err != nil {
		t.Fatalf("upgrade: changed=%t err=%v", changed, err)
	}
	if err := Refresh(mine, jar("mine"), jar("renewed")); err != nil {
		t.Fatal(err)
	}
	if err := Delete(); err != nil {
		t.Fatal(err)
	}
	got, err := cookies.LoadFile(mine)
	if err != nil || got.SessionID() != "mine" {
		t.Fatalf("own file changed: %v", err)
	}
}

func TestSaveRefreshDelete(t *testing.T) {
	ownDir(t)
	first := jar("one")
	path, err := Save(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := Refresh(path, first, jar("two")); err != nil {
		t.Fatal(err)
	}
	if got, err := cookies.LoadFile(path); err != nil || got.SessionID() != "two" {
		t.Fatalf("login after a refresh: %v", err)
	}
	if err := Delete(); err != nil {
		t.Fatal(err)
	}
	if exists(path) {
		t.Fatal("the login is still on disk")
	}
	if err := Delete(); err != nil {
		t.Fatalf("deleting twice: %v", err)
	}
}
