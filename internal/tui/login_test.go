package tui

import (
	"testing"

	"github.com/Taki7980/reelvault/internal/config"
	"github.com/Taki7980/reelvault/internal/cookies"
)

// modelSaving returns a model and the config it last saved.
func modelSaving(cfg config.Config, jar *cookies.Jar) (Model, *config.Config) {
	saved := cfg
	m := newTestModel(cfg, jar)
	m.saveConfigFunc = func(c config.Config) error {
		saved = c
		return nil
	}
	return m, &saved
}

func TestFirstLoginInTheAppIsRemembered(t *testing.T) {
	m, saved := modelSaving(config.Defaults(), nil)
	if !m.applyJar(makeAuthJar(), "login.txt") {
		t.Fatal("login was not accepted")
	}
	if saved.CookiesFile != "login.txt" {
		t.Fatalf("saved login = %q, want login.txt", saved.CookiesFile)
	}
}

func TestSignOutLastsUntilTheNextLogin(t *testing.T) {
	cfg := config.Defaults()
	cfg.RememberLogin("login.txt")
	m, saved := modelSaving(cfg, makeAuthJar())
	m.signOut()
	if saved.CookiesFile != "" || !saved.SignedOut {
		t.Fatalf("after sign-out: login=%q signedOut=%t", saved.CookiesFile, saved.SignedOut)
	}
	m.applyJar(makeAuthJar(), "login.txt")
	if saved.CookiesFile != "login.txt" || saved.SignedOut {
		t.Fatalf("after signing in again: login=%q signedOut=%t", saved.CookiesFile, saved.SignedOut)
	}
}

func TestRememberOffKeepsTheLoginOutOfTheConfig(t *testing.T) {
	m, saved := modelSaving(config.Defaults(), nil)
	m.toggleRememberCookie()
	m.applyJar(makeAuthJar(), "login.txt")
	if saved.CookiesFile != "" || !saved.ForgetLogin {
		t.Fatalf("login=%q forget=%t, want nothing remembered", saved.CookiesFile, saved.ForgetLogin)
	}
	next, _ := modelSaving(*saved, nil)
	if next.rememberCookie {
		t.Fatal("remember is on again after a restart")
	}
}
