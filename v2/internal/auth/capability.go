// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// CapabilityRead is a bounded, value-only candidate result for the isolated
// trusted adapter. This is NOT a live management endpoint or authorization
// decision that can be reused for another operation.
type CapabilityRead struct {
	TenantID string
	DeviceID string
}

// CapabilityTx must atomically check the digest-bound scope, active session,
// membership, expiry and device state, consume the ticket, and read the result.
// The future DB implementation must use an isolated adapter credential, never
// the shared management/runtime LOGIN. It must not expose results elsewhere.
// Rollback is safe to call after an attempted commit (like database/sql Tx).
type CapabilityTx interface {
	ConsumeRead(context.Context, [32]byte) (CapabilityRead, error)
	Commit(context.Context) error
	Rollback(context.Context) error
}

// BeginCapability must clean up its own resources on error and return no
// active transaction on failure.
type CapabilityStore interface {
	BeginCapability(context.Context) (CapabilityTx, error)
}

var ErrCapabilityUnavailable = errors.New("capability read unavailable")

// ReadCapability is a source-only transaction boundary. Never release a
// result before successful commit; an ambiguous commit must not disclose data.
// There is no DB adapter, issuer, RLS or proof of replay prevention here.
func ReadCapability(ctx context.Context, store CapabilityStore, token string) (CapabilityRead, error) {
	if ctx == nil || ctx.Err() != nil || nilDependency(store) || len(token) != 64 || strings.ToLower(token) != token {
		return CapabilityRead{}, ErrDenied
	}
	var decoded [32]byte
	if _, err := hex.Decode(decoded[:], []byte(token)); err != nil {
		return CapabilityRead{}, ErrDenied
	}
	digest := sha256.Sum256(decoded[:])
	clear(decoded[:])
	tx, err := store.BeginCapability(ctx)
	// Defensive cleanup even if a faulty adapter returns a transaction together
	// with a begin error. A nil or typed-nil transaction must not be called.
	if !nilDependency(tx) {
		defer func() {
			cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = tx.Rollback(cleanup)
		}()
	}
	if err != nil || nilDependency(tx) || ctx.Err() != nil {
		return CapabilityRead{}, ErrCapabilityUnavailable
	}
	result, err := tx.ConsumeRead(ctx, digest)
	if err != nil {
		if errors.Is(err, ErrDenied) {
			return CapabilityRead{}, ErrDenied
		}
		return CapabilityRead{}, ErrCapabilityUnavailable
	}
	if ctx.Err() != nil || result.TenantID == "" || result.DeviceID == "" || len(result.TenantID) > 256 || len(result.DeviceID) > 256 {
		return CapabilityRead{}, ErrCapabilityUnavailable
	}
	if err := tx.Commit(ctx); err != nil || ctx.Err() != nil {
		return CapabilityRead{}, ErrCapabilityUnavailable
	}
	return result, nil
}
