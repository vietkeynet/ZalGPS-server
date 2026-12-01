// SPDX-License-Identifier: Apache-2.0
// Package protocol provides bounded primitives for protocol codecs. It opens no listeners.
package protocol

import (
	"errors"
	"fmt"
	"io"
	"time"
)

var ErrInvalidProfile = errors.New("invalid protocol profile")
var ErrProfileDisabled = errors.New("protocol profile is not enabled")
var ErrConnectionLimit = errors.New("protocol connection limit reached")

// TransportKind names transport behavior; this package does not create listeners.
type TransportKind string

const (
	TransportTCP  TransportKind = "tcp"
	TransportPipe TransportKind = "pipe"
)

const (
	MaxProfileConnections  = 1024
	MaxRegistryProfiles    = 64
	MaxProfileIDBytes      = 64
	MaxProfileReadDeadline = time.Minute
)

type ACKPolicy uint8

const (
	ACKAfterDurableAccept ACKPolicy = iota + 1
)

// Profile is copied into Registry and on lookup. MetadataCapabilities is an
// opaque bitset; the current durable ingest contract supports position only.
type Profile struct {
	ID                   string
	Version              uint16
	Transport            TransportKind
	MaxFrameBytes        int
	ReadDeadline         time.Duration
	MaxConnections       int
	ACKPolicy            ACKPolicy
	MetadataCapabilities uint64
}

// Registry stores profiles privately and exposes only value copies.
type Registry struct {
	profiles map[string]Profile
	enabled  map[string]struct{}
}

// NewRegistry rejects malformed or duplicate profiles and requires every enabled
// ID to resolve. An empty enabled list explicitly enables no profiles.
func NewRegistry(profiles []Profile, enabledIDs []string) (*Registry, error) {
	if len(profiles) > MaxRegistryProfiles || len(enabledIDs) > MaxRegistryProfiles {
		return nil, ErrInvalidProfile
	}
	registry := &Registry{profiles: make(map[string]Profile, len(profiles)), enabled: make(map[string]struct{}, len(enabledIDs))}
	for _, profile := range profiles {
		if !validProfile(profile) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidProfile, profile.ID)
		}
		if _, exists := registry.profiles[profile.ID]; exists {
			return nil, fmt.Errorf("%w: duplicate ID %q", ErrInvalidProfile, profile.ID)
		}
		registry.profiles[profile.ID] = profile
	}
	for _, id := range enabledIDs {
		if _, exists := registry.profiles[id]; !exists {
			return nil, fmt.Errorf("%w: enabled ID %q", ErrInvalidProfile, id)
		}
		if _, exists := registry.enabled[id]; exists {
			return nil, fmt.Errorf("%w: duplicate enabled ID %q", ErrInvalidProfile, id)
		}
		registry.enabled[id] = struct{}{}
	}
	return registry, nil
}

func validProfile(p Profile) bool {
	if len(p.ID) == 0 || len(p.ID) > MaxProfileIDBytes {
		return false
	}
	for _, c := range p.ID {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return p.Version > 0 &&
		(p.Transport == TransportTCP || p.Transport == TransportPipe) &&
		p.MaxFrameBytes > 0 && p.MaxFrameBytes <= MaxFrameBytes &&
		p.ReadDeadline > 0 && p.ReadDeadline <= MaxProfileReadDeadline &&
		p.MaxConnections > 0 && p.MaxConnections <= MaxProfileConnections &&
		p.ACKPolicy == ACKAfterDurableAccept && p.MetadataCapabilities == 0
}

// Lookup returns a profile only when explicitly enabled.
func (r *Registry) Lookup(id string) (Profile, error) {
	if r == nil {
		return Profile{}, ErrProfileDisabled
	}
	profile, exists := r.profiles[id]
	if !exists {
		return Profile{}, ErrProfileDisabled
	}
	if _, enabled := r.enabled[id]; !enabled {
		return Profile{}, ErrProfileDisabled
	}
	return profile, nil
}

// ReadBody applies this profile's frame allocation bound.
func (p Profile) ReadBody(r io.Reader, length int) ([]byte, error) {
	if !validProfile(p) {
		return nil, ErrInvalidProfile
	}
	return ReadFrameBody(r, length, p.MaxFrameBytes)
}
