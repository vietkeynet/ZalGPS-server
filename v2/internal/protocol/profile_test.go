// SPDX-License-Identifier: Apache-2.0
package protocol

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/vietkeynet/ZalGPS-server/v2/internal/ingest"
)

func validTestProfile() Profile {
	return Profile{ID: "synthetic-v1", Version: 1, Transport: TransportPipe, MaxFrameBytes: 32, ReadDeadline: time.Second, MaxConnections: 1, ACKPolicy: ACKAfterDurableAccept}
}

func TestTransportRejectsNilRegistry(t *testing.T) {
	transport := NewTransport(nil)
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	session := &Session{Codec: transportCodec{}, Store: &transportStore{}}
	err := transport.ServeConn(context.Background(), "synthetic-v1", server, session, func(ACK) []byte { return []byte{1} })
	if !errors.Is(err, ErrInvalidProfile) {
		t.Fatalf("nil registry error=%v", err)
	}
}

func TestRegistryRejectsInvalidDuplicateAndDisabledProfiles(t *testing.T) {
	base := validTestProfile()
	for _, bad := range []Profile{
		{ID: "x"},
		{ID: "x", Version: 1, Transport: TransportTCP, MaxFrameBytes: MaxFrameBytes + 1, ReadDeadline: time.Second, MaxConnections: 1, ACKPolicy: ACKAfterDurableAccept},
		{ID: "x", Version: 1, Transport: TransportTCP, MaxFrameBytes: 1, ReadDeadline: 0, MaxConnections: 1, ACKPolicy: ACKAfterDurableAccept},
		{ID: "x", Version: 1, Transport: TransportTCP, MaxFrameBytes: 1, ReadDeadline: time.Second, MaxConnections: 1, ACKPolicy: 0},
		{ID: "x", Version: 1, Transport: TransportTCP, MaxFrameBytes: 1, ReadDeadline: time.Second, MaxConnections: 1, ACKPolicy: ACKAfterDurableAccept, MetadataCapabilities: 1},
	} {
		if _, err := NewRegistry([]Profile{bad}, []string{bad.ID}); !errors.Is(err, ErrInvalidProfile) {
			t.Fatalf("bad profile accepted: %+v err=%v", bad, err)
		}
	}
	if _, err := NewRegistry([]Profile{base, base}, []string{base.ID}); !errors.Is(err, ErrInvalidProfile) {
		t.Fatalf("duplicate profile err=%v", err)
	}
	if _, err := NewRegistry([]Profile{base}, []string{"missing"}); !errors.Is(err, ErrInvalidProfile) {
		t.Fatalf("unknown enabled ID err=%v", err)
	}
	registry, err := NewRegistry([]Profile{base}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Lookup(base.ID); !errors.Is(err, ErrProfileDisabled) {
		t.Fatalf("disabled lookup err=%v", err)
	}
	registry, err = NewRegistry([]Profile{base}, []string{base.ID})
	if err != nil {
		t.Fatal(err)
	}
	got, err := registry.Lookup(base.ID)
	if err != nil || got != base {
		t.Fatalf("lookup=%+v err=%v", got, err)
	}
	got.MaxFrameBytes = 1
	if again, _ := registry.Lookup(base.ID); again.MaxFrameBytes != base.MaxFrameBytes {
		t.Fatal("lookup exposed mutable registry state")
	}
}

func TestProfileReadBodyBound(t *testing.T) {
	profile := validTestProfile()
	if _, err := profile.ReadBody(bytes.NewReader([]byte("abc")), 33); !errors.Is(err, ErrFrameSize) {
		t.Fatalf("oversize err=%v", err)
	}
}

type transportStoreOutcome struct {
	inserted bool
	err      error
}

type transportStore struct {
	calls    int
	inserted bool
	err      error
	outcomes []transportStoreOutcome
}

func (s *transportStore) Accept(context.Context, [32]byte, ingest.Position, time.Time) (bool, error) {
	s.calls++
	if len(s.outcomes) > 0 {
		outcome := s.outcomes[0]
		s.outcomes = s.outcomes[1:]
		return outcome.inserted, outcome.err
	}
	return s.inserted, s.err
}
func (*transportStore) Latest(context.Context, [32]byte) (ingest.Record, error) {
	return ingest.Record{}, nil
}

type transportCodec struct {
	position ingest.Position
	started  chan<- struct{}
}

func (c transportCodec) Read(r io.Reader) (ingest.Position, error) {
	if c.started != nil {
		select {
		case c.started <- struct{}{}:
		default:
		}
	}
	var body [1]byte
	if _, err := io.ReadFull(r, body[:]); err != nil {
		return ingest.Position{}, err
	}
	lat, lon := 1.0, 2.0
	c.position.Latitude, c.position.Longitude = &lat, &lon
	c.position.FixTime = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	return c.position, nil
}

func TestTransportDeadlineACKAndConnectionCapacity(t *testing.T) {
	profile := validTestProfile()
	registry, err := NewRegistry([]Profile{profile}, []string{profile.ID})
	if err != nil {
		t.Fatal(err)
	}
	transport := NewTransport(registry)
	server, client := net.Pipe()
	defer client.Close()
	store := &transportStore{inserted: true}
	session := &Session{Codec: transportCodec{}, Store: store, ReceivedAt: func() time.Time { return time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC) }}
	done := make(chan error, 1)
	go func() {
		done <- transport.ServeConn(context.Background(), profile.ID, server, session, func(ack ACK) []byte {
			if ack.Status != AcceptAccepted {
				return nil
			}
			return []byte{0xAC}
		})
	}()
	_ = client.SetWriteDeadline(time.Now().Add(time.Second))
	if _, err := client.Write([]byte{0x01}); err != nil {
		t.Fatal(err)
	}
	var response [1]byte
	if _, err := io.ReadFull(client, response[:]); err != nil || response[0] != 0xAC {
		t.Fatalf("response=%x err=%v", response, err)
	}
	_ = client.Close()
	if err := <-done; err == nil {
		t.Fatal("closed transport connection returned nil")
	}
	if store.calls != 1 {
		t.Fatalf("accept calls=%d", store.calls)
	}
	if err := transport.admit(profile, server); err != nil {
		t.Fatalf("connection capacity leaked: %v", err)
	}
	transport.release(profile.ID, server)
}

func TestSyntheticTransportAcceptedDuplicateAndStoreFailure(t *testing.T) {
	profile := validTestProfile()
	registry, err := NewRegistry([]Profile{profile}, []string{profile.ID})
	if err != nil {
		t.Fatal(err)
	}
	transport := NewTransport(registry)
	server, client := net.Pipe()
	defer client.Close()
	storeErr := errors.New("synthetic durable accept failure")
	store := &transportStore{outcomes: []transportStoreOutcome{{inserted: true}, {inserted: false}, {err: storeErr}}}
	received := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	session := &Session{Codec: SyntheticCodec{}, Store: store, ReceivedAt: func() time.Time { return received }}
	done := make(chan error, 1)
	go func() {
		done <- transport.ServeConn(context.Background(), profile.ID, server, session, func(ack ACK) []byte {
			return []byte{byte(ack.Status)}
		})
	}()
	firstTime := time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC)
	first := fixtureFrame(1000000, -2000000, firstTime)
	// Repeat the identical wire frame to exercise the duplicate ACK path.
	second := append([]byte(nil), first...)
	writeFragmented := func(frame []byte) error {
		for i := 0; i < len(frame); i += 3 {
			end := min(i+3, len(frame))
			if err := client.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
				return err
			}
			if _, err := client.Write(frame[i:end]); err != nil {
				return err
			}
		}
		return nil
	}
	readStatus := func(want AcceptStatus) {
		t.Helper()
		_ = client.SetReadDeadline(time.Now().Add(time.Second))
		var got [1]byte
		if _, err := io.ReadFull(client, got[:]); err != nil || AcceptStatus(got[0]) != want {
			t.Fatalf("ACK=%d want=%d err=%v", got[0], want, err)
		}
	}
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- writeFragmented(append(append([]byte{}, first...), second...))
	}()
	readStatus(AcceptAccepted)
	readStatus(AcceptDuplicate)
	select {
	case err := <-writeDone:
		if err != nil {
			t.Fatalf("write concatenated frames: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("fragmented frame writer did not finish")
	}
	third := fixtureFrame(5000000, 6000000, firstTime.Add(2*time.Minute))
	if err := writeFragmented(third); err != nil {
		t.Fatalf("write failure frame: %v", err)
	}
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	var unexpected [1]byte
	if _, err := io.ReadFull(client, unexpected[:]); err == nil {
		t.Fatalf("store failure emitted ACK %d", unexpected[0])
	}
	select {
	case err := <-done:
		if !errors.Is(err, storeErr) {
			t.Fatalf("transport error=%v, want store failure", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("transport did not terminate after store failure")
	}
	if store.calls != 3 {
		t.Fatalf("Store.Accept calls=%d, want 3", store.calls)
	}
}

func TestTransportReadDeadlineReleasesCapacity(t *testing.T) {
	profile := validTestProfile()
	profile.ReadDeadline = 20 * time.Millisecond
	registry, err := NewRegistry([]Profile{profile}, []string{profile.ID})
	if err != nil {
		t.Fatal(err)
	}
	transport := NewTransport(registry)
	server, client := net.Pipe()
	defer client.Close()
	store := &transportStore{}
	session := &Session{Codec: transportCodec{}, Store: store}
	done := make(chan error, 1)
	go func() {
		done <- transport.ServeConn(context.Background(), profile.ID, server, session, func(ACK) []byte { return []byte{1} })
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("blocked read passed deadline")
		}
	case <-time.After(time.Second):
		t.Fatal("read deadline did not interrupt connection")
	}
	if store.calls != 0 {
		t.Fatalf("timed-out frame reached store: calls=%d", store.calls)
	}
	if err := transport.admit(profile, server); err != nil {
		t.Fatalf("capacity leaked after deadline: %v", err)
	}
	transport.release(profile.ID, server)
	_ = transport.Close()
}

func TestTransportCapacityCloseAndCancellation(t *testing.T) {
	profile := validTestProfile()
	registry, err := NewRegistry([]Profile{profile}, []string{profile.ID})
	if err != nil {
		t.Fatal(err)
	}
	transport := NewTransport(registry)
	server, client := net.Pipe()
	defer client.Close()
	other, peer := net.Pipe()
	defer other.Close()
	defer peer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{}, 1)
	session := &Session{Codec: transportCodec{started: started}, Store: &transportStore{}}
	done := make(chan error, 1)
	go func() {
		done <- transport.ServeConn(ctx, profile.ID, server, session, func(ACK) []byte { return []byte{1} })
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("codec did not begin blocked read")
	}
	if err := transport.admit(profile, other); !errors.Is(err, ErrConnectionLimit) {
		t.Fatalf("over capacity err=%v", err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel err=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled connection did not close")
	}
	if err := transport.admit(profile, other); err != nil {
		t.Fatalf("capacity not released after cancellation: %v", err)
	}
	transport.release(profile.ID, other)
	if err := transport.Close(); err != nil {
		t.Fatal(err)
	}
	if err := transport.admit(profile, other); !errors.Is(err, ErrTransportClosed) {
		t.Fatalf("closed transport admitted connection: %v", err)
	}
}

func TestWriteAllHandlesShortWrites(t *testing.T) {
	w := &shortWriter{}
	if err := writeAll(w, []byte("abcdef")); err != nil || w.String() != "abcdef" {
		t.Fatalf("written=%q err=%v", w.String(), err)
	}
}

type shortWriter struct{ bytes.Buffer }

func (w *shortWriter) Write(p []byte) (int, error) {
	if len(p) > 2 {
		p = p[:2]
	}
	return w.Buffer.Write(p)
}

func TestTransportFrameLengthUsesBoundedHeader(t *testing.T) {
	profile := validTestProfile()
	var header [2]byte
	binary.BigEndian.PutUint16(header[:], 33)
	if _, err := profile.ReadBody(bytes.NewReader(header[:]), int(binary.BigEndian.Uint16(header[:]))); !errors.Is(err, ErrFrameSize) {
		t.Fatalf("oversize err=%v", err)
	}
}

func TestRegistryBoundsAndDuplicateEnabledID(t *testing.T) {
	p := validTestProfile()
	if _, err := NewRegistry([]Profile{p}, []string{p.ID, p.ID}); !errors.Is(err, ErrInvalidProfile) {
		t.Fatalf("duplicate enabled: %v", err)
	}
	if _, err := NewRegistry(make([]Profile, MaxRegistryProfiles+1), nil); !errors.Is(err, ErrInvalidProfile) {
		t.Fatalf("oversized registry: %v", err)
	}
	for _, id := range []string{strings.Repeat("a", MaxProfileIDBytes+1), "bad\nname", "bad name"} {
		p.ID = id
		if _, err := NewRegistry([]Profile{p}, nil); !errors.Is(err, ErrInvalidProfile) {
			t.Fatalf("invalid id accepted: %q", id)
		}
	}
}

type oversizedTransportCodec struct{}

func (oversizedTransportCodec) Read(r io.Reader) (ingest.Position, error) {
	var frame [33]byte
	_, err := io.ReadFull(r, frame[:])
	return ingest.Position{}, err
}
func TestTransportEnforcesWireFrameBudget(t *testing.T) {
	p := validTestProfile()
	reg, err := NewRegistry([]Profile{p}, []string{p.ID})
	if err != nil {
		t.Fatal(err)
	}
	transport := NewTransport(reg)
	server, client := net.Pipe()
	defer client.Close()
	defer server.Close()
	store := &transportStore{}
	session := &Session{Codec: oversizedTransportCodec{}, Store: store}
	done := make(chan error, 1)
	go func() {
		done <- transport.ServeConn(context.Background(), p.ID, server, session, func(ACK) []byte { return []byte{1} })
	}()
	_ = client.SetWriteDeadline(time.Now().Add(time.Second))
	if _, err := client.Write(make([]byte, p.MaxFrameBytes)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, io.ErrUnexpectedEOF) || store.calls != 0 {
			t.Fatalf("oversized err=%v calls=%d", err, store.calls)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("frame budget not enforced")
	}
}
