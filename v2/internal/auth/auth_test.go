// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"math/big"
	"strconv"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

const syntheticBearer = "synthetic-test-bearer"

type testVerifier struct {
	claims UntrustedClaims
	err    error
}

func (v testVerifier) VerifyToken(_ context.Context, token string) (UntrustedClaims, error) {
	if token != syntheticBearer {
		return UntrustedClaims{}, errors.New("unexpected synthetic test token")
	}
	return v.claims, v.err
}

type testSessions struct {
	revoked                  bool
	err                      error
	issuer, subject, session string
}

func (s *testSessions) IsRevoked(_ context.Context, issuer, subject, session string) (bool, error) {
	s.issuer, s.subject, s.session = issuer, subject, session
	return s.revoked, s.err
}

type testMembership struct {
	role                    Role
	active                  bool
	err                     error
	issuer, subject, tenant string
	permission              Permission
}

func (m *testMembership) Authorize(_ context.Context, issuer, subject, tenant string, permission Permission) (Role, bool, error) {
	m.issuer, m.subject, m.tenant, m.permission = issuer, subject, tenant, permission
	return m.role, m.active, m.err
}

type testCredentials struct {
	class CredentialClass
	err   error
}

func (c testCredentials) Class(_ context.Context, claims UntrustedClaims) (CredentialClass, error) {
	if claims.Subject == "" || claims.Session == "" {
		return 0, errors.New("missing identity")
	}
	return c.class, c.err
}

func TestAuthorizeCurrentIdentityAndScope(t *testing.T) {
	now := time.Unix(1000, 0)
	base := UntrustedClaims{Issuer: "https://issuer.test", Audience: []string{"api"}, Subject: "user", Session: "session", Expires: now.Add(time.Minute)}
	cases := []struct {
		name            string
		claims          UntrustedClaims
		class           CredentialClass
		revoked, active bool
		role            Role
		want            bool
	}{
		{"valid", base, CredentialHuman, false, true, "operator", true},
		{"wrong issuer", func() UntrustedClaims { c := base; c.Issuer = "other"; return c }(), CredentialHuman, false, true, "operator", false},
		{"wrong audience", func() UntrustedClaims { c := base; c.Audience = []string{"other"}; return c }(), CredentialHuman, false, true, "operator", false},
		{"expired", func() UntrustedClaims { c := base; c.Expires = now; return c }(), CredentialHuman, false, true, "operator", false},
		{"empty subject", func() UntrustedClaims { c := base; c.Subject = ""; return c }(), CredentialHuman, false, true, "operator", false},
		{"revoked session", base, CredentialHuman, true, true, "operator", false},
		{"inactive membership", base, CredentialHuman, false, false, "operator", false},
		{"empty role", base, CredentialHuman, false, true, "", false},
		{"installation credential", base, CredentialInstallationManagement, false, true, "operator", false},
		{"telemetry credential", base, CredentialTelemetry, false, true, "operator", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &testSessions{revoked: tc.revoked}
			m := &testMembership{role: tc.role, active: tc.active}
			a, err := New(Config{Issuer: "https://issuer.test", Audience: "api", Now: func() time.Time { return now }}, testVerifier{claims: tc.claims}, s, m, testCredentials{class: tc.class})
			if err != nil {
				t.Fatal(err)
			}
			p, err := a.Authorize(context.Background(), syntheticBearer, "tenant-a", "device.read")
			if (err == nil) != tc.want {
				t.Fatalf("Authorize error=%v wantSuccess=%v", err, tc.want)
			}
			if tc.want && (p.Issuer != tc.claims.Issuer || p.Subject != "user" || p.Tenant != "tenant-a" || p.Role != "operator" || s.issuer != tc.claims.Issuer || s.subject != "user" || s.session != "session" || m.issuer != tc.claims.Issuer || m.subject != "user" || m.tenant != "tenant-a" || m.permission != "device.read") {
				t.Fatalf("scope propagation failed: principal=%+v session=%+v membership=%+v", p, s, m)
			}
		})
	}
}

type issuerSubject struct {
	issuer, subject string
}

type isolatedSessions map[issuerSubject]map[string]bool

func (s isolatedSessions) IsRevoked(_ context.Context, issuer, subject, session string) (bool, error) {
	return s[issuerSubject{issuer, subject}][session], nil
}

type isolatedMemberships struct {
	roles   map[issuerSubject]Role
	lookups map[issuerSubject]bool
}

func (m isolatedMemberships) Authorize(_ context.Context, issuer, subject, tenant string, _ Permission) (Role, bool, error) {
	key := issuerSubject{issuer, subject}
	m.lookups[key] = true
	role, ok := m.roles[key]
	return role, ok, nil
}

func TestIssuerSeparatesSessionMembershipAndPrincipal(t *testing.T) {
	now := time.Now()
	identity := issuerSubject{"https://issuer-a.test", "same-subject"}
	sessions := isolatedSessions{identity: {"session": true}}
	memberships := isolatedMemberships{roles: map[issuerSubject]Role{identity: "operator"}, lookups: make(map[issuerSubject]bool)}
	claims := UntrustedClaims{Issuer: "https://issuer-b.test", Audience: []string{"api"}, Subject: identity.subject, Session: "session", Expires: now.Add(time.Minute)}
	a, err := New(Config{Issuer: claims.Issuer, Audience: "api", Now: func() time.Time { return now }}, testVerifier{claims: claims}, sessions, memberships, testCredentials{class: CredentialHuman})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Authorize(context.Background(), syntheticBearer, "tenant", "device.read")
	if err == nil {
		t.Fatal("issuer B inherited issuer A membership")
	}
	if !memberships.lookups[issuerSubject{claims.Issuer, claims.Subject}] {
		t.Fatal("issuer B revoked-session lookup did not reach membership store")
	}
	claims.Issuer = identity.issuer
	a, err = New(Config{Issuer: claims.Issuer, Audience: "api", Now: func() time.Time { return now }}, testVerifier{claims: claims}, sessions, memberships, testCredentials{class: CredentialHuman})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Authorize(context.Background(), syntheticBearer, "tenant", "device.read"); err == nil {
		t.Fatal("issuer A revoked session was accepted")
	}
	claims.Session = "unrevoked-session"
	sessions[identity][claims.Session] = false
	a, err = New(Config{Issuer: claims.Issuer, Audience: "api", Now: func() time.Time { return now }}, testVerifier{claims: claims}, sessions, memberships, testCredentials{class: CredentialHuman})
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.Authorize(context.Background(), syntheticBearer, "tenant", "device.read")
	if err != nil {
		t.Fatalf("matching issuer state rejected: %v", err)
	}
	if p.Issuer != claims.Issuer || p.Subject != identity.subject || p.Role != "operator" {
		t.Fatalf("principal identity=%+v", p)
	}
}

func TestAuthorizeDeniesVerifierClassifierAndStoreErrors(t *testing.T) {
	now := time.Now()
	c := UntrustedClaims{Issuer: "i", Audience: []string{"a"}, Subject: "s", Session: "sid", Expires: now.Add(time.Minute)}
	for _, tc := range []struct {
		name                                                  string
		verifierErr, classifierErr, sessionErr, membershipErr error
	}{
		{"verifier", errors.New("bad token"), nil, nil, nil}, {"classifier", nil, errors.New("lookup failed"), nil, nil}, {"session store", nil, nil, errors.New("db unavailable"), nil}, {"membership store", nil, nil, nil, errors.New("db unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, err := New(Config{Issuer: "i", Audience: "a", Now: func() time.Time { return now }}, testVerifier{claims: c, err: tc.verifierErr}, &testSessions{err: tc.sessionErr}, &testMembership{role: "admin", active: true, err: tc.membershipErr}, testCredentials{class: CredentialHuman, err: tc.classifierErr})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = a.Authorize(context.Background(), syntheticBearer, "tenant", "admin.write"); !errors.Is(err, ErrDenied) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestAuthorizeScopesRequestedTenantOnly(t *testing.T) {
	now := time.Now()
	c := UntrustedClaims{Issuer: "i", Audience: []string{"a"}, Subject: "user", Session: "sid", Expires: now.Add(time.Minute)}
	m := &testMembership{role: "viewer", active: true}
	a, err := New(Config{Issuer: "i", Audience: "a", Now: func() time.Time { return now }}, testVerifier{claims: c}, &testSessions{}, m, testCredentials{class: CredentialHuman})
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.Authorize(context.Background(), syntheticBearer, "tenant-b", "device.read")
	if err != nil {
		t.Fatal(err)
	}
	if p.Tenant != "tenant-b" || m.tenant != "tenant-b" {
		t.Fatalf("requested tenant not checked: principal=%+v membership=%+v", p, m)
	}
	// Membership adapter must enforce actual tenant membership and permission.
	m.active = false
	if _, err = a.Authorize(context.Background(), syntheticBearer, "tenant-c", "device.read"); !errors.Is(err, ErrDenied) {
		t.Fatalf("inactive membership accepted: %v", err)
	}
}

func TestNewRejectsTypedNilDependencies(t *testing.T) {
	var verifier *testVerifier
	var sessions *testSessions
	var memberships *testMembership
	var credentials *testCredentials
	for name, deps := range map[string]struct {
		verifier    TokenVerifier
		sessions    SessionStore
		memberships MembershipStore
		credentials CredentialClassifier
	}{
		"verifier":    {verifier: verifier, sessions: &testSessions{}, memberships: &testMembership{}, credentials: testCredentials{class: CredentialHuman}},
		"sessions":    {verifier: testVerifier{}, sessions: sessions, memberships: &testMembership{}, credentials: testCredentials{class: CredentialHuman}},
		"memberships": {verifier: testVerifier{}, sessions: &testSessions{}, memberships: memberships, credentials: testCredentials{class: CredentialHuman}},
		"credentials": {verifier: testVerifier{}, sessions: &testSessions{}, memberships: &testMembership{}, credentials: credentials},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := New(Config{Issuer: "i", Audience: "a"}, deps.verifier, deps.sessions, deps.memberships, deps.credentials); !errors.Is(err, ErrDenied) {
				t.Fatalf("New() error=%v, want ErrDenied", err)
			}
		})
	}
}

func TestAuthorizeRejectsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a, _ := New(Config{Issuer: "i", Audience: "a"}, testVerifier{}, &testSessions{}, &testMembership{}, testCredentials{class: CredentialHuman})
	if _, err := a.Authorize(ctx, syntheticBearer, "tenant", "read"); !errors.Is(err, ErrDenied) {
		t.Fatalf("got %v", err)
	}
}

func TestJWTVerifierAcceptsAndRejectsAccessTokens(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewJWTVerifier(JWTConfig{Issuer: "https://issuer.test", Audience: "management-api", Keys: map[string]*rsa.PublicKey{"kid-1": &key.PublicKey}, MaxLifetime: time.Hour, MaxAge: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	claims := `{"iss":"https://issuer.test","sub":"operator-1","aud":"management-api","exp":1800001200,"nbf":1799999940,"iat":1799999940,"sid":"session-1"}`
	validHeader := map[jose.HeaderKey]any{"kid": "kid-1", "typ": "at+jwt"}
	for _, tc := range []struct {
		name, claimJSON string
		key             *rsa.PrivateKey
		header          map[jose.HeaderKey]any
		want            bool
	}{
		{"valid", claims, key, validHeader, true},
		{"invalid signature", claims, other, validHeader, false},
		{"unknown kid", claims, key, map[jose.HeaderKey]any{"kid": "missing", "typ": "at+jwt"}, false},
		{"wrong audience", strings.Replace(claims, "management-api", "other-api", 1), key, validHeader, false},
		{"audience null with match", strings.Replace(claims, `"aud":"management-api"`, `"aud":[null,"management-api"]`, 1), key, validHeader, false},
		{"audience nonstring with match", strings.Replace(claims, `"aud":"management-api"`, `"aud":[7,"management-api"]`, 1), key, validHeader, false},
		{"audience empty with match", strings.Replace(claims, `"aud":"management-api"`, `"aud":["","management-api"]`, 1), key, validHeader, false},
		{"empty audience array", strings.Replace(claims, `"aud":"management-api"`, `"aud":[]`, 1), key, validHeader, false},
		{"valid audience array", strings.Replace(claims, `"aud":"management-api"`, `"aud":["other","management-api"]`, 1), key, validHeader, true},
		{"untrusted jku", claims, key, map[jose.HeaderKey]any{"kid": "kid-1", "typ": "at+jwt", "jku": "https://invalid.test/jwks"}, false},
		{"untrusted x5u", claims, key, map[jose.HeaderKey]any{"kid": "kid-1", "typ": "at+jwt", "x5u": "https://invalid.test/cert"}, false},
		{"wrong issuer", strings.Replace(claims, "https://issuer.test", "https://other.test", 1), key, validHeader, false},
		{"oversized subject", strings.Replace(claims, "operator-1", strings.Repeat("x", maxIdentityBytes+1), 1), key, validHeader, false},
		{"blank session", strings.Replace(claims, "session-1", " ", 1), key, validHeader, false},
		{"control in subject", strings.Replace(claims, "operator-1", `operator\u0000`, 1), key, validHeader, false},
		{"oversized audience array", strings.Replace(claims, `"aud":"management-api"`, `"aud":["management-api",`+strings.Repeat(`"a",`, maxAudienceCount-1)+`"last"]`, 1), key, validHeader, false},
		{"date outside supported calendar", strings.Replace(claims, `1800001200`, `9223372036854775807`, 1), key, validHeader, false},
		{"exact duplicate claim", strings.Replace(claims, `"sub":"operator-1"`, `"sub":"operator-1","sub":"other"`, 1), key, validHeader, false},
		{"ISS only", strings.Replace(claims, `"iss"`, `"ISS"`, 1), key, validHeader, false},
		{"iss and ISS", strings.Replace(claims, `"sub"`, `"ISS":"https://other.test","sub"`, 1), key, validHeader, false},
		{"Exp alias", strings.Replace(claims, `"exp"`, `"Exp"`, 1), key, validHeader, false},
		{"SID alias", strings.Replace(claims, `"sid"`, `"SID"`, 1), key, validHeader, false},
		{"issued after not-before", strings.Replace(claims, `,"iat":1799999940`, `,"iat":1799999990`, 1), key, validHeader, false},
		{"unknown header", claims, key, map[jose.HeaderKey]any{"kid": "kid-1", "typ": "at+jwt", "foo": "bar"}, false},
		{"case alias header", claims, key, map[jose.HeaderKey]any{"kid": "kid-1", "typ": "at+jwt", "ALG": "RS256"}, false},
		{"nbf after exp", strings.Replace(strings.Replace(claims, `1800001200`, `1799999980`, 1), `1799999940`, `1799999990`, 1), key, validHeader, false},
		{"malformed claims", `{`, key, validHeader, false},
		{"claims too large", strings.Repeat(" ", maxClaimsBytes+1), key, validHeader, false},
		{"missing exp", strings.Replace(claims, `,"exp":1800001200`, "", 1), key, validHeader, false},
		{"expired exp", strings.Replace(claims, `1800001200`, `1799999999`, 1), key, validHeader, false},
		{"future nbf", strings.Replace(claims, `1799999940`, `1800000001`, 1), key, validHeader, false},
		{"future iat", strings.Replace(claims, `1799999940`, `1800000001`, 1), key, validHeader, false},
		{"lifetime too long", strings.Replace(claims, `1800001200`, `1800007201`, 1), key, validHeader, false},
		{"age too long", strings.Replace(claims, `1799999940`, `1799996399`, 1), key, validHeader, false},
		{"missing subject", strings.Replace(claims, `"sub":"operator-1",`, "", 1), key, validHeader, false},
		{"missing session", strings.Replace(claims, `,"sid":"session-1"`, "", 1), key, validHeader, false},
		{"positive exponent dates", strings.Replace(strings.Replace(strings.Replace(claims, `1800001200`, `180000120e1`, 1), `1799999940`, `179999994e1`, 1), `,"iat":1799999940`, `,"iat":179999994e1`, 1), key, validHeader, true},
		{"negative exponent dates", strings.Replace(strings.Replace(strings.Replace(claims, `1800001200`, `1800001200000000000e-9`, 1), `1799999940`, `1799999940000000000e-9`, 1), `,"iat":1799999940`, `,"iat":1799999940000000000e-9`, 1), key, validHeader, true},
		{"exponent overflow", strings.Replace(claims, `1800001200`, `1800001200e1001`, 1), key, validHeader, false},
		{"date trailing decimal point", strings.Replace(claims, `1800001200`, `1.`, 1), key, validHeader, false},
		{"date multiple decimal points", strings.Replace(claims, `1800001200`, `0.01.2`, 1), key, validHeader, false},
		{"date leading zero", strings.Replace(claims, `1800001200`, `01`, 1), key, validHeader, false},
		{"date bare exponent", strings.Replace(claims, `1800001200`, `1e`, 1), key, validHeader, false},
		{"date plus prefix", strings.Replace(claims, `1800001200`, `+1`, 1), key, validHeader, false},
		{"string exp", strings.Replace(claims, `1800001200`, `"1800001200"`, 1), key, validHeader, false},
		{"string nbf", strings.Replace(claims, `1799999940`, `"1799999940"`, 1), key, validHeader, false},
		{"string iat", strings.Replace(claims, `,"iat":1799999940`, `,"iat":"1799999940"`, 1), key, validHeader, false},
		{"subnanosecond fractional date", strings.Replace(claims, `1800001200`, `1800001200.0000000001`, 1), key, validHeader, false},
		{"exact nanosecond fractional date", strings.Replace(strings.Replace(strings.Replace(claims, `1800001200`, `1800001200.000000001`, 1), `1799999940`, `1799999940.000000001`, 1), `,"iat":1799999940`, `,"iat":1799999940.000000001`, 1), key, validHeader, true},
		{"exponent shifted nanosecond date", strings.Replace(strings.Replace(strings.Replace(claims, `1800001200`, `1800001200000000001e-9`, 1), `1799999940`, `1799999940000000001e-9`, 1), `,"iat":1799999940`, `,"iat":1799999940000000001e-9`, 1), key, validHeader, true},
		{"exponent shifted subnanosecond date", strings.Replace(claims, `1800001200`, `18000000000000000001e-10`, 1), key, validHeader, false},
		{"claim count too large", strings.TrimSuffix(claims, "}") + `,"extra1":1,"extra2":2,"extra3":3,"extra4":4,"extra5":5,"extra6":6,"extra7":7,"extra8":8,"extra9":9,"extra10":10,"extra11":11,"extra12":12,"extra13":13,"extra14":14,"extra15":15,"extra16":16,"extra17":17,"extra18":18,"extra19":19,"extra20":20,"extra21":21,"extra22":22,"extra23":23,"extra24":24,"extra25":25,"extra26":26,"extra27":27}`, key, validHeader, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := signAccessToken(t, tc.key, tc.header, tc.claimJSON)
			got, err := v.VerifyToken(context.Background(), token)
			if (err == nil) != tc.want {
				t.Fatalf("%s: VerifyToken error=%v wantSuccess=%v", tc.name, err, tc.want)
			}
			if tc.want && (got.Subject != "operator-1" || got.Session != "session-1" || got.Issuer != "https://issuer.test") {
				t.Fatalf("unexpected claims: %+v", got)
			}
		})
	}
}

func TestJWTVerifierRejectsProtectedHeaderCaseCollisions(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewJWTVerifier(JWTConfig{Issuer: "issuer", Audience: "api", Keys: map[string]*rsa.PublicKey{"kid": &key.PublicKey}, MaxLifetime: time.Hour, MaxAge: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	payload := `{"iss":"issuer","sub":"subject","aud":"api","exp":1800001200,"nbf":1799999940,"iat":1799999940,"sid":"session"}`
	for _, header := range []string{`{"alg":"RS256","ALG":"none","kid":"kid","typ":"at+jwt"}`, `{"alg":"RS256","kid":"kid","typ":"at+jwt","Typ":"JWT"}`, `{"alg":"RS256","alg":"none","kid":"kid","typ":"at+jwt"}`, `{"alg":"RS256","kid":"kid","kid":"other","typ":"at+jwt"}`, `{"alg":"RS256","kid":"kid","typ":"at+jwt","typ":"JWT"}`} {
		t.Run(header, func(t *testing.T) {
			signatureInput := base64.RawURLEncoding.EncodeToString([]byte(header)) + "." + base64.RawURLEncoding.EncodeToString([]byte(payload))
			digest := sha256.Sum256([]byte(signatureInput))
			sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
			if err != nil {
				t.Fatal(err)
			}
			token := signatureInput + "." + base64.RawURLEncoding.EncodeToString(sig)
			if _, err := v.VerifyToken(context.Background(), token); err == nil {
				t.Fatal("accepted duplicate/case-colliding header")
			}
		})
	}
}

func TestJWTVerifierUsesExactFractionalExpiration(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(1_800_000_000, 0).Add(123456789)
	base := JWTConfig{Issuer: "issuer", Audience: "api", Keys: map[string]*rsa.PublicKey{"kid": &key.PublicKey}, MaxLifetime: time.Hour, MaxAge: time.Hour, Now: func() time.Time { return clock }}
	v, err := NewJWTVerifier(base)
	if err != nil {
		t.Fatal(err)
	}
	claims := `{"iss":"issuer","sub":"subject","aud":"api","exp":1800000000.123456790,"nbf":1800000000,"iat":1799999940,"sid":"session"}`
	token := signAccessToken(t, key, map[jose.HeaderKey]any{"kid": "kid", "typ": "at+jwt"}, claims)
	if _, err := v.VerifyToken(context.Background(), token); err != nil {
		t.Fatalf("token before fractional expiry denied: %v", err)
	}
	clock = clock.Add(time.Nanosecond)
	if _, err := v.VerifyToken(context.Background(), token); err == nil {
		t.Fatal("token accepted at fractional expiry")
	}
}

func TestNewJWTVerifierRejectsInvalidConfigAndKeys(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	weak, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	base := JWTConfig{Issuer: "issuer", Audience: "api", Keys: map[string]*rsa.PublicKey{"kid": &key.PublicKey}, MaxLifetime: time.Hour, MaxAge: time.Hour}
	cases := []struct {
		name   string
		config JWTConfig
	}{
		{"missing issuer", func() JWTConfig { c := base; c.Issuer = ""; return c }()},
		{"missing audience", func() JWTConfig { c := base; c.Audience = ""; return c }()},
		{"missing key map", func() JWTConfig { c := base; c.Keys = nil; return c }()},
		{"empty kid", func() JWTConfig { c := base; c.Keys = map[string]*rsa.PublicKey{"": &key.PublicKey}; return c }()},
		{"nil public key", func() JWTConfig { c := base; c.Keys = map[string]*rsa.PublicKey{"kid": nil}; return c }()},
		{"weak RSA key", func() JWTConfig { c := base; c.Keys = map[string]*rsa.PublicKey{"kid": &weak.PublicKey}; return c }()},
		{"zero lifetime", func() JWTConfig { c := base; c.MaxLifetime = 0; return c }()},
		{"zero max age", func() JWTConfig { c := base; c.MaxAge = 0; return c }()},
		{"oversized key id", func() JWTConfig {
			c := base
			c.Keys = map[string]*rsa.PublicKey{strings.Repeat("x", maxIdentityBytes+1): &key.PublicKey}
			return c
		}()},
		{"oversized modulus", func() JWTConfig {
			c := base
			k := key.PublicKey
			k.N = new(big.Int).Lsh(k.N, maxRSABits)
			c.Keys = map[string]*rsa.PublicKey{"kid": &k}
			return c
		}()},
		{"negative modulus", func() JWTConfig {
			c := base
			k := key.PublicKey
			k.N = new(big.Int).Neg(k.N)
			c.Keys = map[string]*rsa.PublicKey{"kid": &k}
			return c
		}()},
		{"too many keys", func() JWTConfig {
			c := base
			c.Keys = map[string]*rsa.PublicKey{}
			for i := 0; i <= maxTrustedKeys; i++ {
				c.Keys[strconv.Itoa(i)] = &key.PublicKey
			}
			return c
		}()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewJWTVerifier(tc.config); err == nil {
				t.Fatal("accepted invalid config")
			}
		})
	}
}

func TestJWTVerifierRejectsCanceledContext(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	v, err := NewJWTVerifier(JWTConfig{Issuer: "issuer", Audience: "api", Keys: map[string]*rsa.PublicKey{"kid": &key.PublicKey}, MaxLifetime: time.Hour, MaxAge: time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	token := signAccessToken(t, key, map[jose.HeaderKey]any{"kid": "kid", "typ": "at+jwt"}, `{"iss":"issuer","sub":"subject","aud":"api","exp":1800001200,"nbf":1799999940,"iat":1799999940,"sid":"session"}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := v.VerifyToken(ctx, token); err == nil {
		t.Fatal("accepted canceled context")
	}
}
func signAccessToken(t *testing.T, key *rsa.PrivateKey, headers map[jose.HeaderKey]any, claims string) string {
	t.Helper()
	options := &jose.SignerOptions{}
	for name, value := range headers {
		options = options.WithHeader(name, value)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, options)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign([]byte(claims))
	if err != nil {
		t.Fatal(err)
	}
	out, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return out
}
