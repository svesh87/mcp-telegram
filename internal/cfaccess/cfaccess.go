// Package cfaccess checks the token Cloudflare Access puts in front of every request it
// lets through, so that a page can tell a person from a service token for itself.
//
// Access in front of the server is the first lock. This is the second: if a policy there is
// ever widened by mistake, a page that changes who may read which chat still opens only for
// the e-mail addresses named here. A service token gets a token too, but one without an
// e-mail in it, and that is refused.
//
// It uses the standard library alone. The token is a signed JWT with one algorithm, RS256,
// and the keys come from the team's own certificate endpoint; that is a page of code, and
// a dependency for it would be one more thing with access to every page request.
package cfaccess

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Header is where Cloudflare Access puts the token on the way to the origin.
const Header = "Cf-Access-Jwt-Assertion"

// leeway forgives a clock that is a little off on either side.
const leeway = 30 * time.Second

// refetchEvery bounds how often an unknown key identifier sends this server to fetch the
// keys again. Anyone can send a token with a made-up kid, and each one must not become a
// request to Cloudflare.
const refetchEvery = time.Minute

// maxKeysResponse caps the size of the certificate document. It is a few keys.
const maxKeysResponse = 1 << 20

// Config is what the flags give.
type Config struct {
	// TeamDomain is the team's Access domain, e.g. example.cloudflareaccess.com.
	TeamDomain string
	// AUD is the application's audience tag.
	AUD string
	// Emails are the addresses allowed in.
	Emails []string
}

// Verifier checks tokens against one Access application.
type Verifier struct {
	issuer   string
	certsURL string
	aud      string
	emails   map[string]bool

	http *http.Client
	now  func() time.Time

	mu        sync.Mutex
	keys      map[string]*rsa.PublicKey
	fetchedAt time.Time
}

// New builds a verifier. Keys are fetched on first use, not here, so a server starts even
// while Cloudflare is unreachable; its pages then refuse until the keys arrive.
func New(cfg Config) (*Verifier, error) {
	team := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(cfg.TeamDomain), "https://"), "/")
	if team == "" || strings.ContainsAny(team, "/?#@: ") {
		return nil, fmt.Errorf("the Access team domain must be a bare host name such as "+
			"example.cloudflareaccess.com, got %q", cfg.TeamDomain)
	}

	aud := strings.TrimSpace(cfg.AUD)
	if aud == "" {
		return nil, errors.New("the Access application AUD tag is empty")
	}

	emails := map[string]bool{}
	for _, email := range cfg.Emails {
		email = strings.ToLower(strings.TrimSpace(email))
		if email == "" {
			continue
		}
		if !strings.Contains(email, "@") {
			return nil, fmt.Errorf("%q is not an e-mail address", email)
		}
		emails[email] = true
	}
	if len(emails) == 0 {
		return nil, errors.New("no e-mail addresses are allowed: name at least one")
	}

	return &Verifier{
		issuer:   "https://" + team,
		certsURL: "https://" + team + "/cdn-cgi/access/certs",
		aud:      aud,
		emails:   emails,
		http:     &http.Client{Timeout: 10 * time.Second},
		now:      time.Now,
		keys:     map[string]*rsa.PublicKey{},
	}, nil
}

// ParseEmails splits the comma-separated flag value.
func ParseEmails(raw string) []string {
	var emails []string
	for _, field := range strings.Split(raw, ",") {
		if field = strings.TrimSpace(field); field != "" {
			emails = append(emails, field)
		}
	}
	return emails
}

// claims are the parts of the token this checks. aud is a list in Access tokens, and a
// single string is accepted as well because the JWT standard allows either.
type claims struct {
	Audience   audience `json:"aud"`
	Issuer     string   `json:"iss"`
	Expires    *int64   `json:"exp"`
	NotBefore  *int64   `json:"nbf"`
	Email      string   `json:"email"`
	CommonName string   `json:"common_name"`
}

type audience []string

func (a *audience) UnmarshalJSON(raw []byte) error {
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		*a = audience{one}
		return nil
	}

	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		return errors.New("aud is neither a string nor a list of strings")
	}
	*a = many
	return nil
}

type header struct {
	Algorithm string `json:"alg"`
	KeyID     string `json:"kid"`
}

// Verify checks a token and returns the e-mail it was issued to.
func (v *Verifier) Verify(ctx context.Context, token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errors.New("the token is not a JWT")
	}

	var head header
	if err := decodePart(parts[0], &head); err != nil {
		return "", fmt.Errorf("the token header: %w", err)
	}
	// The algorithm is fixed here rather than taken from the token: a token that names
	// its own algorithm must not get to pick "none" or a shared secret.
	if head.Algorithm != "RS256" {
		return "", fmt.Errorf("the token is signed with %q, only RS256 is accepted", head.Algorithm)
	}

	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", errors.New("the token signature is not base64url")
	}

	key, err := v.key(ctx, head.KeyID)
	if err != nil {
		return "", err
	}

	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature); err != nil {
		return "", errors.New("the token signature does not match")
	}

	var got claims
	if err := decodePart(parts[1], &got); err != nil {
		return "", fmt.Errorf("the token claims: %w", err)
	}

	return v.check(got)
}

// check decides on the claims of a token whose signature already holds.
func (v *Verifier) check(got claims) (string, error) {
	if got.Issuer != v.issuer {
		return "", fmt.Errorf("the token was issued by %q, not by this team", got.Issuer)
	}

	matched := false
	for _, aud := range got.Audience {
		if aud == v.aud {
			matched = true
		}
	}
	if !matched {
		return "", errors.New("the token was issued for another application")
	}

	now := v.now()
	if got.Expires == nil || now.After(time.Unix(*got.Expires, 0).Add(leeway)) {
		return "", errors.New("the token has expired")
	}
	if got.NotBefore != nil && now.Add(leeway).Before(time.Unix(*got.NotBefore, 0)) {
		return "", errors.New("the token is not valid yet")
	}

	if got.Email == "" {
		if got.CommonName != "" {
			return "", errors.New("the token belongs to a service token, and this page is for people")
		}
		return "", errors.New("the token names no e-mail")
	}

	email := strings.ToLower(got.Email)
	if !v.emails[email] {
		return "", fmt.Errorf("%s is not allowed on this page", got.Email)
	}

	return email, nil
}

func decodePart(part string, out any) error {
	raw, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return errors.New("not base64url")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("not the JSON a token carries")
	}
	return nil
}

// key finds the public key a token names, fetching the team's keys when it is not known.
// Keys rotate, so an unknown identifier is a reason to look again, but not more often than
// refetchEvery.
func (v *Verifier) key(ctx context.Context, id string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	if key, ok := v.keys[id]; ok {
		return key, nil
	}

	if !v.fetchedAt.IsZero() && v.now().Sub(v.fetchedAt) < refetchEvery {
		return nil, fmt.Errorf("the token names key %q, which the team does not publish", id)
	}

	v.fetchedAt = v.now()
	keys, err := v.fetch(ctx)
	if err != nil {
		return nil, err
	}
	v.keys = keys

	if key, ok := v.keys[id]; ok {
		return key, nil
	}
	return nil, fmt.Errorf("the token names key %q, which the team does not publish", id)
}

// fetch reads the team's key set. The answer is a JWKS document; only RSA keys are taken.
func (v *Verifier) fetch(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, v.certsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("building the Access keys request: %w", err)
	}

	response, err := v.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("fetching the Access keys: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching the Access keys: status %d", response.StatusCode)
	}

	var set struct {
		Keys []struct {
			KeyID   string `json:"kid"`
			KeyType string `json:"kty"`
			N       string `json:"n"`
			E       string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maxKeysResponse)).Decode(&set); err != nil {
		return nil, fmt.Errorf("the Access keys are not a JWKS document: %w", err)
	}

	keys := map[string]*rsa.PublicKey{}
	for _, raw := range set.Keys {
		if raw.KeyType != "RSA" || raw.KeyID == "" {
			continue
		}

		n, errN := base64.RawURLEncoding.DecodeString(raw.N)
		e, errE := base64.RawURLEncoding.DecodeString(raw.E)
		if errN != nil || errE != nil || len(e) == 0 || len(e) > 4 {
			continue
		}

		exponent := 0
		for _, b := range e {
			exponent = exponent<<8 | int(b)
		}

		keys[raw.KeyID] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: exponent}
	}

	if len(keys) == 0 {
		return nil, errors.New("the Access keys document holds no RSA keys")
	}

	return keys, nil
}

type emailKey struct{}

// Email returns the e-mail the request's token was verified for, if a verifier ran.
func Email(ctx context.Context) string {
	email, _ := ctx.Value(emailKey{}).(string)
	return email
}

// Require lets a request through only with a valid token for an allowed e-mail. The
// reason for a refusal goes to the log, not to the browser: whoever is refused has no
// business learning which part of their token was wrong.
func (v *Verifier) Require(next http.Handler, logf func(format string, args ...any)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimSpace(r.Header.Get(Header))
		if token == "" {
			http.Error(w, "this page needs a Cloudflare Access sign-in", http.StatusForbidden)
			return
		}

		email, err := v.Verify(r.Context(), token)
		if err != nil {
			if logf != nil {
				logf("access: refused %s %s: %v", r.Method, r.URL.Path, err)
			}
			http.Error(w, "this page is not for this sign-in", http.StatusForbidden)
			return
		}

		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), emailKey{}, email)))
	})
}
