// SPDX-License-Identifier: Apache-2.0
// Package auth defines schema-independent authorization contracts. It does not
// implement OIDC, JWT signature verification, JWKS retrieval, or key rotation.
// Production use requires an audited TokenVerifier that authenticates the token
// signature and key provenance before returning UntrustedClaims. Implementing
// this interface alone does not establish authentication.
package auth

import (
	"context"
	"errors"
	"reflect"
	"time"
)

var ErrDenied = errors.New("authorization denied")

type CredentialClass uint8

const (
	CredentialHuman CredentialClass = iota + 1
	CredentialInstallationManagement
	CredentialTelemetry
)

type Permission string
type Role string

// UntrustedClaims are claim values, not proof of token authenticity.
type UntrustedClaims struct {
	Issuer   string
	Audience []string
	Subject  string
	Session  string
	Expires  time.Time
}

// TokenVerifier must verify cryptographic signature and key provenance before
// returning claims. No implementation is provided; callers must not use a
// decoder or test verifier in production.
type TokenVerifier interface {
	VerifyToken(context.Context, string) (UntrustedClaims, error)
}

type SessionStore interface {
	IsRevoked(context.Context, string, string, string) (bool, error) // issuer, subject, session
}

// MembershipStore must resolve current membership and authorize permission for
// the requested tenant; this contract does not prove database isolation or
// transactional serialization of mutations.
type MembershipStore interface {
	Authorize(context.Context, string, string, string, Permission) (Role, bool, error) // issuer, subject, tenant, permission
}

// CredentialClassifier classifies verified identity/session metadata. It must
// never receive or log raw bearer tokens.
type CredentialClassifier interface {
	Class(context.Context, UntrustedClaims) (CredentialClass, error)
}

type Config struct {
	Issuer   string
	Audience string
	Now      func() time.Time
}

type Authorizer struct {
	config      Config
	verifier    TokenVerifier
	sessions    SessionStore
	memberships MembershipStore
	credentials CredentialClassifier
}

func nilDependency(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

func New(config Config, verifier TokenVerifier, sessions SessionStore, memberships MembershipStore, credentials CredentialClassifier) (*Authorizer, error) {
	if config.Issuer == "" || config.Audience == "" || nilDependency(verifier) || nilDependency(sessions) || nilDependency(memberships) || nilDependency(credentials) {
		return nil, ErrDenied
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	return &Authorizer{config, verifier, sessions, memberships, credentials}, nil
}

type Principal struct {
	Issuer  string
	Subject string
	Tenant  string
	Role    Role
}

func (a *Authorizer) Authorize(ctx context.Context, bearer, tenant string, permission Permission) (Principal, error) {
	deny := func() (Principal, error) { return Principal{}, ErrDenied }
	if a == nil || ctx == nil || ctx.Err() != nil || bearer == "" || tenant == "" || permission == "" {
		return deny()
	}
	claims, err := a.verifier.VerifyToken(ctx, bearer)
	if err != nil || ctx.Err() != nil || claims.Issuer == "" || claims.Issuer != a.config.Issuer || claims.Subject == "" || claims.Session == "" || !claims.Expires.After(a.config.Now()) {
		return deny()
	}
	audienceOK := false
	for _, aud := range claims.Audience {
		if aud == a.config.Audience {
			audienceOK = true
			break
		}
	}
	if !audienceOK {
		return deny()
	}
	class, err := a.credentials.Class(ctx, claims)
	if err != nil || class != CredentialHuman || ctx.Err() != nil {
		return deny()
	}
	revoked, err := a.sessions.IsRevoked(ctx, claims.Issuer, claims.Subject, claims.Session)
	if err != nil || revoked || ctx.Err() != nil {
		return deny()
	}
	role, active, err := a.memberships.Authorize(ctx, claims.Issuer, claims.Subject, tenant, permission)
	if err != nil || !active || role == "" || ctx.Err() != nil {
		return deny()
	}
	return Principal{Issuer: claims.Issuer, Subject: claims.Subject, Tenant: tenant, Role: role}, nil
}
