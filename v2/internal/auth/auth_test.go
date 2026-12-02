// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"context"
	"errors"
	"testing"
	"time"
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
	revoked          bool
	err              error
	subject, session string
}

func (s *testSessions) IsRevoked(_ context.Context, subject, session string) (bool, error) {
	s.subject, s.session = subject, session
	return s.revoked, s.err
}

type testMembership struct {
	role            Role
	active          bool
	err             error
	subject, tenant string
	permission      Permission
}

func (m *testMembership) Authorize(_ context.Context, subject, tenant string, permission Permission) (Role, bool, error) {
	m.subject, m.tenant, m.permission = subject, tenant, permission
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
			if tc.want && (p.Subject != "user" || p.Tenant != "tenant-a" || p.Role != "operator" || s.subject != "user" || s.session != "session" || m.subject != "user" || m.tenant != "tenant-a" || m.permission != "device.read") {
				t.Fatalf("scope propagation failed: principal=%+v session=%+v membership=%+v", p, s, m)
			}
		})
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
