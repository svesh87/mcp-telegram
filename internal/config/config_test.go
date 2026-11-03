package config

import (
	"strings"
	"testing"
)

func envOf(values map[string]string) Env {
	return func(key string) string { return values[key] }
}

func goodEnv() map[string]string {
	return map[string]string{
		EnvAPIID:     "12345",
		EnvAPIHash:   "hash",
		EnvAuthToken: "token",
	}
}

func goodFlags() Flags {
	return Flags{
		Address:    "127.0.0.1:8815",
		SessionDir: "/session",
		PublicURL:  "https://tg.example.com/",
	}
}

func TestAGoodConfiguration(t *testing.T) {
	cfg, err := Load(goodFlags(), envOf(goodEnv()))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.APIID != 12345 || cfg.APIHash != "hash" || cfg.AuthToken != "token" {
		t.Errorf("credentials are %+v", cfg)
	}
	// The trailing slash is dropped, so links are built by appending a path.
	if cfg.PublicURL != "https://tg.example.com" {
		t.Errorf("public URL is %q", cfg.PublicURL)
	}
	if cfg.Access != nil {
		t.Error("the Access check is on without being asked for")
	}
}

// A prefix the proxy strips is kept, so links point back through it.
func TestPublicURLWithAPrefix(t *testing.T) {
	flags := goodFlags()
	flags.PublicURL = "https://mcp.example.com/telegram/"

	cfg, err := Load(flags, envOf(goodEnv()))
	if err != nil || cfg.PublicURL != "https://mcp.example.com/telegram" {
		t.Errorf("Load = (%v, %v)", cfg, err)
	}
}

// A server that runs bots only needs no application credentials, but one of the two
// without the other is a typo.
func TestCredentials(t *testing.T) {
	env := goodEnv()
	delete(env, EnvAPIID)
	delete(env, EnvAPIHash)
	if cfg, err := Load(goodFlags(), envOf(env)); err != nil || cfg.APIID != 0 {
		t.Errorf("a bot-only server = (%v, %v)", cfg, err)
	}

	env = goodEnv()
	delete(env, EnvAPIHash)
	if _, err := Load(goodFlags(), envOf(env)); err == nil {
		t.Error("an API id without a hash was accepted")
	}

	env = goodEnv()
	env[EnvAPIID] = "abc"
	if _, err := Load(goodFlags(), envOf(env)); err == nil || !strings.Contains(err.Error(), EnvAPIID) {
		t.Errorf("a non-numeric API id: %v", err)
	}

	if _, _, err := Credentials(envOf(map[string]string{})); err == nil {
		t.Error("the login command was given no credentials and did not mind")
	}
	if id, hash, err := Credentials(envOf(goodEnv())); err != nil || id != 12345 || hash != "hash" {
		t.Errorf("Credentials = (%d, %q, %v)", id, hash, err)
	}
}

// The lists of v0 are gone. A server that still has them set refuses to start, rather
// than quietly ignore what somebody still believes is in force.
func TestRetiredVariablesStopTheServer(t *testing.T) {
	for _, name := range retiredEnv {
		env := goodEnv()
		env[name] = "123"

		_, err := Load(goodFlags(), envOf(env))
		if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "page") {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "123") {
			t.Errorf("%s: the refusal quotes the value", name)
		}
	}
}

func TestRequiredSettings(t *testing.T) {
	cases := map[string]struct {
		flags Flags
		env   map[string]string
		want  string
	}{
		"no token":       {goodFlags(), map[string]string{EnvAPIID: "1", EnvAPIHash: "h"}, EnvAuthToken},
		"no address":     {Flags{SessionDir: "/s", PublicURL: "https://x"}, goodEnv(), "--address"},
		"no session dir": {Flags{Address: "a", PublicURL: "https://x"}, goodEnv(), "--session-dir"},
		"no public URL":  {Flags{Address: "a", SessionDir: "/s"}, goodEnv(), "--public-url"},
	}

	for name, c := range cases {
		_, err := Load(c.flags, envOf(c.env))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPublicURLRefusals(t *testing.T) {
	for _, raw := range []string{
		"mcp.example.com",
		"ftp://mcp.example.com",
		"https://",
		"https://user:pass@mcp.example.com",
		"https://mcp.example.com/?x=1",
		"https://mcp.example.com/#top",
		"https://mcp.example.com/%zz",
	} {
		flags := goodFlags()
		flags.PublicURL = raw
		if _, err := Load(flags, envOf(goodEnv())); err == nil {
			t.Errorf("%q was accepted", raw)
		}
	}
}

// The Access check is all three flags or none: two would look like a lock and open for
// anyone.
func TestAccessFlags(t *testing.T) {
	flags := goodFlags()
	flags.AccessTeamDomain = "example.cloudflareaccess.com"
	flags.AccessAUD = "aud-tag"
	flags.AccessEmail = "owner@example.com, second@example.com"

	cfg, err := Load(flags, envOf(goodEnv()))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Access == nil || cfg.Access.AUD != "aud-tag" || len(cfg.Access.Emails) != 2 {
		t.Errorf("Access is %+v", cfg.Access)
	}

	partial := flags
	partial.AccessAUD = ""
	if _, err := Load(partial, envOf(goodEnv())); err == nil || !strings.Contains(err.Error(), "go together") {
		t.Errorf("two of three: %v", err)
	}

	bad := flags
	bad.AccessEmail = "not-an-email"
	if _, err := Load(bad, envOf(goodEnv())); err == nil || !strings.Contains(err.Error(), "Access") {
		t.Errorf("a bad e-mail: %v", err)
	}
}

func TestOSEnv(t *testing.T) {
	t.Setenv("MCP_TELEGRAM_TEST_VARIABLE", "value")
	if OSEnv("MCP_TELEGRAM_TEST_VARIABLE") != "value" {
		t.Error("OSEnv does not read the environment")
	}
}
