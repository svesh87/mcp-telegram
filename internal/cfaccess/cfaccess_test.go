package cfaccess

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	team  = "example.cloudflareaccess.com"
	aud   = "0123456789abcdef"
	owner = "owner@example.com"
)

// testKey is generated once: an RSA key takes a moment, and every test signs with it.
var testKey, otherKey = mustKey(), mustKey()

func mustKey() *rsa.PrivateKey {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return key
}

// keyServer publishes keys the way the team's certificate endpoint does, and counts how
// often it was asked.
type keyServer struct {
	*httptest.Server
	hits atomic.Int32
	keys map[string]*rsa.PublicKey
	fail bool
}

func newKeyServer(t *testing.T, keys map[string]*rsa.PublicKey) *keyServer {
	t.Helper()

	server := &keyServer{keys: keys}
	server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server.hits.Add(1)
		if r.URL.Path != "/cdn-cgi/access/certs" {
			http.NotFound(w, r)
			return
		}
		if server.fail {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}

		type jwk struct {
			KeyID string `json:"kid"`
			Type  string `json:"kty"`
			Alg   string `json:"alg"`
			N     string `json:"n"`
			E     string `json:"e"`
		}
		set := struct {
			Keys []jwk `json:"keys"`
		}{}
		// Something that is not an RSA key sits in the set too, and is skipped.
		set.Keys = append(set.Keys, jwk{KeyID: "ec", Type: "EC"})
		for id, key := range server.keys {
			set.Keys = append(set.Keys, jwk{
				KeyID: id, Type: "RSA", Alg: "RS256",
				N: base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				E: base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
			})
		}
		_ = json.NewEncoder(w).Encode(set)
	}))
	t.Cleanup(server.Close)

	return server
}

func verifier(t *testing.T, server *keyServer, now time.Time) *Verifier {
	t.Helper()

	v, err := New(Config{TeamDomain: team, AUD: aud, Emails: []string{owner, "second@example.com"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	v.certsURL = server.URL + "/cdn-cgi/access/certs"
	v.http = server.Client()
	v.now = func() time.Time { return now }
	return v
}

func sign(t *testing.T, key *rsa.PrivateKey, head map[string]any, body map[string]any) string {
	t.Helper()

	encode := func(value any) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}

	signing := encode(head) + "." + encode(body)
	digest := sha256.Sum256([]byte(signing))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(signature)
}

var now = time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)

func goodClaims() map[string]any {
	return map[string]any{
		"aud":   []string{aud},
		"iss":   "https://" + team,
		"exp":   now.Add(time.Hour).Unix(),
		"nbf":   now.Add(-time.Minute).Unix(),
		"iat":   now.Add(-time.Minute).Unix(),
		"email": "Owner@Example.com",
		"type":  "app",
	}
}

func goodHead() map[string]any { return map[string]any{"alg": "RS256", "kid": "one", "typ": "JWT"} }

func TestAValidTokenNamesItsEmail(t *testing.T) {
	server := newKeyServer(t, map[string]*rsa.PublicKey{"one": &testKey.PublicKey})
	v := verifier(t, server, now)

	email, err := v.Verify(context.Background(), sign(t, testKey, goodHead(), goodClaims()))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if email != owner {
		t.Errorf("the token was issued to %q", email)
	}

	// The keys are cached: a second token costs no request.
	if _, err := v.Verify(context.Background(), sign(t, testKey, goodHead(), goodClaims())); err != nil {
		t.Fatal(err)
	}
	if server.hits.Load() != 1 {
		t.Errorf("the keys were fetched %d times", server.hits.Load())
	}
}

func TestAudienceAsAString(t *testing.T) {
	server := newKeyServer(t, map[string]*rsa.PublicKey{"one": &testKey.PublicKey})
	claims := goodClaims()
	claims["aud"] = aud

	if _, err := verifier(t, server, now).Verify(context.Background(), sign(t, testKey, goodHead(), claims)); err != nil {
		t.Errorf("a single-string aud was refused: %v", err)
	}
}

// Every way a token can be wrong is refused, with a reason that says which.
func TestRefusals(t *testing.T) {
	change := func(key string, value any) map[string]any {
		claims := goodClaims()
		if value == nil {
			delete(claims, key)
		} else {
			claims[key] = value
		}
		return claims
	}

	cases := []struct {
		name   string
		key    *rsa.PrivateKey
		head   map[string]any
		claims map[string]any
		want   string
	}{
		{"another application", testKey, goodHead(), change("aud", []string{"other"}), "another application"},
		{"another team", testKey, goodHead(), change("iss", "https://evil.cloudflareaccess.com"), "issued by"},
		{"expired", testKey, goodHead(), change("exp", now.Add(-time.Minute).Unix()), "expired"},
		{"no expiry", testKey, goodHead(), change("exp", nil), "expired"},
		{"not yet", testKey, goodHead(), change("nbf", now.Add(time.Minute).Unix()), "not valid yet"},
		{"a stranger", testKey, goodHead(), change("email", "stranger@example.com"), "not allowed"},
		{"a service token", testKey, goodHead(),
			change("email", nil), "service token"},
		{"no e-mail at all", testKey, goodHead(), change("email", ""), "no e-mail"},
		{"signed by someone else", otherKey, goodHead(), goodClaims(), "signature"},
		{"alg none", testKey, map[string]any{"alg": "none", "kid": "one"}, goodClaims(), "RS256"},
		{"HS256", testKey, map[string]any{"alg": "HS256", "kid": "one"}, goodClaims(), "RS256"},
		{"an unknown key", testKey, map[string]any{"alg": "RS256", "kid": "two"}, goodClaims(), "does not publish"},
		{"a bad aud", testKey, goodHead(), change("aud", 5), "claims"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server := newKeyServer(t, map[string]*rsa.PublicKey{"one": &testKey.PublicKey})
			claims := c.claims
			if c.name == "a service token" {
				claims["common_name"] = "abc.access"
			}

			_, err := verifier(t, server, now).Verify(context.Background(), sign(t, c.key, c.head, claims))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Verify = %v, want a refusal mentioning %q", err, c.want)
			}
		})
	}
}

// Small clock differences are forgiven on both ends.
func TestLeeway(t *testing.T) {
	server := newKeyServer(t, map[string]*rsa.PublicKey{"one": &testKey.PublicKey})
	claims := goodClaims()
	claims["exp"] = now.Add(-10 * time.Second).Unix()
	claims["nbf"] = now.Add(10 * time.Second).Unix()

	if _, err := verifier(t, server, now).Verify(context.Background(), sign(t, testKey, goodHead(), claims)); err != nil {
		t.Errorf("a token ten seconds off was refused: %v", err)
	}
}

func TestMalformedTokens(t *testing.T) {
	server := newKeyServer(t, map[string]*rsa.PublicKey{"one": &testKey.PublicKey})
	v := verifier(t, server, now)
	good := sign(t, testKey, goodHead(), goodClaims())
	parts := strings.Split(good, ".")

	for name, token := range map[string]string{
		"not a jwt":        "abc",
		"header not b64":   "!!!." + parts[1] + "." + parts[2],
		"header not json":  base64.RawURLEncoding.EncodeToString([]byte("x")) + "." + parts[1] + "." + parts[2],
		"signature broken": parts[0] + "." + parts[1] + ".!!!",
		"claims swapped":   parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"email":"x"}`)) + "." + parts[2],
	} {
		if _, err := v.Verify(context.Background(), token); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Keys rotate, so an unknown identifier fetches them again, but a flood of made-up
// identifiers does not turn into a flood of requests.
func TestKeyRotationIsRateLimited(t *testing.T) {
	server := newKeyServer(t, map[string]*rsa.PublicKey{"one": &testKey.PublicKey})
	clock := now
	v := verifier(t, server, now)
	v.now = func() time.Time { return clock }

	if _, err := v.Verify(context.Background(), sign(t, testKey, goodHead(), goodClaims())); err != nil {
		t.Fatal(err)
	}

	server.keys = map[string]*rsa.PublicKey{"one": &testKey.PublicKey, "two": &otherKey.PublicKey}
	rotated := sign(t, otherKey, map[string]any{"alg": "RS256", "kid": "two"}, goodClaims())

	if _, err := v.Verify(context.Background(), rotated); err == nil {
		t.Error("a new key was trusted before it could have been fetched")
	}
	if server.hits.Load() != 1 {
		t.Errorf("an unknown key was fetched right away: %d requests", server.hits.Load())
	}

	clock = clock.Add(2 * refetchEvery)
	if _, err := v.Verify(context.Background(), rotated); err != nil {
		t.Errorf("the rotated key was not picked up: %v", err)
	}
	if server.hits.Load() != 2 {
		t.Errorf("the keys were fetched %d times", server.hits.Load())
	}
}

func TestKeysUnavailable(t *testing.T) {
	server := newKeyServer(t, map[string]*rsa.PublicKey{"one": &testKey.PublicKey})
	server.fail = true

	if _, err := verifier(t, server, now).Verify(context.Background(), sign(t, testKey, goodHead(), goodClaims())); err == nil {
		t.Error("a token was accepted without keys")
	}

	empty := newKeyServer(t, map[string]*rsa.PublicKey{})
	if _, err := verifier(t, empty, now).Verify(context.Background(), sign(t, testKey, goodHead(), goodClaims())); err == nil ||
		!strings.Contains(err.Error(), "no RSA keys") {
		t.Errorf("an empty key set: %v", err)
	}

	junk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }))
	defer junk.Close()
	v := verifier(t, empty, now)
	v.certsURL = junk.URL
	if _, err := v.Verify(context.Background(), sign(t, testKey, goodHead(), goodClaims())); err == nil {
		t.Error("keys were read out of HTML")
	}

	v.certsURL = "http://127.0.0.1:1/nothing"
	v.fetchedAt = time.Time{}
	if _, err := v.Verify(context.Background(), sign(t, testKey, goodHead(), goodClaims())); err == nil {
		t.Error("keys were read from nowhere")
	}

	v.certsURL = "://bad"
	v.fetchedAt = time.Time{}
	if _, err := v.Verify(context.Background(), sign(t, testKey, goodHead(), goodClaims())); err == nil {
		t.Error("keys were read from a broken address")
	}
}

func TestNewRefusesAnIncompleteConfiguration(t *testing.T) {
	cases := map[string]Config{
		"no team":         {AUD: aud, Emails: []string{owner}},
		"a team with url": {TeamDomain: "https://" + team + "/path", AUD: aud, Emails: []string{owner}},
		"no aud":          {TeamDomain: team, Emails: []string{owner}},
		"no emails":       {TeamDomain: team, AUD: aud, Emails: []string{" "}},
		"not an email":    {TeamDomain: team, AUD: aud, Emails: []string{"owner"}},
	}
	for name, cfg := range cases {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// A team given with its scheme is the same team.
	v, err := New(Config{TeamDomain: "https://" + team + "/", AUD: aud, Emails: []string{owner}})
	if err != nil || v.issuer != "https://"+team {
		t.Errorf("New with a scheme = (%v, %v)", v, err)
	}
}

func TestParseEmails(t *testing.T) {
	got := ParseEmails(" a@example.com, ,b@example.com ")
	if len(got) != 2 || got[0] != "a@example.com" || got[1] != "b@example.com" {
		t.Errorf("ParseEmails = %q", got)
	}
}

func TestRequire(t *testing.T) {
	server := newKeyServer(t, map[string]*rsa.PublicKey{"one": &testKey.PublicKey})
	v := verifier(t, server, now)

	var logged []string
	handler := v.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello " + Email(r.Context())))
	}), func(format string, args ...any) { logged = append(logged, format) })

	serve := func(token string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/accounts", nil)
		if token != "" {
			request.Header.Set(Header, token)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}

	if got := serve(""); got.Code != http.StatusForbidden {
		t.Errorf("no token: %d", got.Code)
	}

	service := goodClaims()
	delete(service, "email")
	service["common_name"] = "agent.access"
	got := serve(sign(t, testKey, goodHead(), service))
	if got.Code != http.StatusForbidden || strings.Contains(got.Body.String(), "service") {
		t.Errorf("a service token: %d %q", got.Code, got.Body.String())
	}
	if len(logged) != 1 {
		t.Errorf("the refusal was logged %d times", len(logged))
	}

	got = serve(sign(t, testKey, goodHead(), goodClaims()))
	if got.Code != http.StatusOK || got.Body.String() != "hello "+owner {
		t.Errorf("the owner: %d %q", got.Code, got.Body.String())
	}

	if Email(context.Background()) != "" {
		t.Error("a request without a verifier has an e-mail")
	}

	// Without a log function a refusal is still a refusal.
	quiet := v.Require(http.NotFoundHandler(), nil)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set(Header, "abc")
	recorder := httptest.NewRecorder()
	quiet.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Errorf("a broken token without a log: %d", recorder.Code)
	}
}
