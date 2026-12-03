// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type capabilityTestStore struct {
	tx       *capabilityTestTx
	beginErr error
	calls    int
}

func (s *capabilityTestStore) BeginCapability(context.Context) (CapabilityTx, error) {
	s.calls++
	return s.tx, s.beginErr
}

type capabilityTestTx struct {
	calls                              []string
	digest                             [32]byte
	result                             CapabilityRead
	readErr, commitErr                 error
	cancelAfterRead, cancelAfterCommit context.CancelFunc
	cleanupLive                        bool
}

func (tx *capabilityTestTx) ConsumeRead(_ context.Context, digest [32]byte) (CapabilityRead, error) {
	tx.calls = append(tx.calls, "consume")
	tx.digest = digest
	if tx.cancelAfterRead != nil {
		tx.cancelAfterRead()
	}
	return tx.result, tx.readErr
}
func (tx *capabilityTestTx) Commit(context.Context) error {
	tx.calls = append(tx.calls, "commit")
	if tx.cancelAfterCommit != nil {
		tx.cancelAfterCommit()
	}
	return tx.commitErr
}
func (tx *capabilityTestTx) Rollback(ctx context.Context) error {
	tx.calls = append(tx.calls, "rollback")
	_, bounded := ctx.Deadline()
	tx.cleanupLive = ctx.Err() == nil && bounded
	return nil
}

func TestReadCapabilityCommitBeforeRelease(t *testing.T) {
	want := CapabilityRead{TenantID: "synthetic-tenant", DeviceID: "synthetic-device"}
	tx := &capabilityTestTx{result: want}
	s := &capabilityTestStore{tx: tx}
	got, err := ReadCapability(context.Background(), s, strings.Repeat("ab", 32))
	if err != nil || got != want || s.calls != 1 || !reflect.DeepEqual(tx.calls, []string{"consume", "commit", "rollback"}) || !tx.cleanupLive {
		t.Fatalf("unexpected result or transaction order: %v %v", err, tx.calls)
	}
	if tx.digest != sha256.Sum256([]byte(strings.Repeat("\xab", 32))) {
		t.Fatal("incorrect digest")
	}
}

func TestReadCapabilityNeverDisclosesOnFailure(t *testing.T) {
	failure := errors.New("internal synthetic failure")
	for _, tc := range []struct {
		name                                    string
		readErr, commitErr                      error
		cancelRead, cancelCommit, invalidResult bool
		want                                    error
		calls                                   []string
	}{
		{"denied", ErrDenied, nil, false, false, false, ErrDenied, []string{"consume", "rollback"}},
		{"read failure", failure, nil, false, false, false, ErrCapabilityUnavailable, []string{"consume", "rollback"}},
		{"commit failure", nil, failure, false, false, false, ErrCapabilityUnavailable, []string{"consume", "commit", "rollback"}},
		{"canceled before commit", nil, nil, true, false, false, ErrCapabilityUnavailable, []string{"consume", "rollback"}},
		{"canceled after commit", nil, nil, false, true, false, ErrCapabilityUnavailable, []string{"consume", "commit", "rollback"}},
		{"invalid result", nil, nil, false, false, true, ErrCapabilityUnavailable, []string{"consume", "rollback"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tx := &capabilityTestTx{result: CapabilityRead{"synthetic-tenant", "synthetic-device"}, readErr: tc.readErr, commitErr: tc.commitErr}
			if tc.cancelRead {
				tx.cancelAfterRead = cancel
			}
			if tc.cancelCommit {
				tx.cancelAfterCommit = cancel
			}
			if tc.invalidResult {
				tx.result.DeviceID = ""
			}
			got, err := ReadCapability(ctx, &capabilityTestStore{tx: tx}, strings.Repeat("ab", 32))
			if got != (CapabilityRead{}) || err != tc.want || !reflect.DeepEqual(tx.calls, tc.calls) || !tx.cleanupLive {
				t.Fatalf("unexpected failure result: %v, calls %v", err, tx.calls)
			}
		})
	}
}

func TestReadCapabilityRejectsInvalidInputBeforeBegin(t *testing.T) {
	s := &capabilityTestStore{}
	for _, token := range []string{"", strings.Repeat("a", 63), strings.Repeat("AB", 32), strings.Repeat("gz", 32)} {
		if got, err := ReadCapability(context.Background(), s, token); got != (CapabilityRead{}) || err != ErrDenied {
			t.Fatal("invalid token accepted")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadCapability(ctx, s, strings.Repeat("ab", 32)); err != ErrDenied || s.calls != 0 {
		t.Fatal("canceled/invalid input reached store")
	}
	if _, err := ReadCapability(context.Background(), (*capabilityTestStore)(nil), strings.Repeat("ab", 32)); err != ErrDenied {
		t.Fatal("typed nil store accepted")
	}
	if _, err := ReadCapability(context.Background(), s, strings.Repeat("ab", 32)); err != ErrCapabilityUnavailable {
		t.Fatal("typed nil tx accepted")
	}
}

func TestReadCapabilityCleansUpFailedBegin(t *testing.T) {
	tx := &capabilityTestTx{result: CapabilityRead{TenantID: "synthetic-tenant", DeviceID: "synthetic-device"}}
	s := &capabilityTestStore{tx: tx, beginErr: errors.New("synthetic begin failure")}
	got, err := ReadCapability(context.Background(), s, strings.Repeat("ab", 32))
	if got != (CapabilityRead{}) || err != ErrCapabilityUnavailable || !reflect.DeepEqual(tx.calls, []string{"rollback"}) || !tx.cleanupLive {
		t.Fatalf("failed begin not safely cleaned up: %v %v", err, tx.calls)
	}
}
