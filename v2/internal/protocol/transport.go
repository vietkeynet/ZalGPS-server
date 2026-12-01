// SPDX-License-Identifier: Apache-2.0
package protocol

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

const MaxTransportConnections = 1024

var ErrTransportClosed = errors.New("protocol transport closed")

// Transport serves only admitted connections; it opens no listeners.
type Transport struct {
	registry *Registry
	mu       sync.Mutex
	active   map[string]map[net.Conn]struct{}
	closed   bool
}

func NewTransport(registry *Registry) *Transport {
	return &Transport{registry: registry, active: make(map[string]map[net.Conn]struct{})}
}

// ServeConn handles frames sequentially. encodeACK must produce wire-specific
// bytes; a nil result is invalid. Store.Accept remains the only persistence path.
func (t *Transport) ServeConn(ctx context.Context, profileID string, conn net.Conn, session *Session, encodeACK func(ACK) []byte) error {
	if t == nil || t.registry == nil || conn == nil || session == nil || encodeACK == nil {
		return ErrInvalidProfile
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	profile, err := t.registry.Lookup(profileID)
	if err != nil {
		return err
	}
	if err := t.admit(profile, conn); err != nil {
		return err
	}
	defer t.release(profile.ID, conn)
	defer conn.Close()

	cancelDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-cancelDone:
		}
	}()
	defer close(cancelDone)

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := conn.SetReadDeadline(time.Now().Add(profile.ReadDeadline)); err != nil {
			return err
		}
		// A new bounded reader per frame prevents a codec from consuming more
		// than the selected profile's total wire-frame budget. Codecs must
		// consume exactly one complete frame or return an error.
		frameCtx, cancel := context.WithTimeout(ctx, profile.ReadDeadline)
		ack, err := session.Accept(frameCtx, &io.LimitedReader{R: conn, N: int64(profile.MaxFrameBytes)})
		cancel()
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return err
		}
		payload := encodeACK(ack)
		if len(payload) == 0 || len(payload) > profile.MaxFrameBytes {
			return ErrInvalidFrame
		}
		if err := conn.SetWriteDeadline(time.Now().Add(profile.ReadDeadline)); err != nil {
			return err
		}
		if err := writeAll(conn, payload); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return err
		}
	}
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if n < 0 || n > len(data) {
			return io.ErrShortWrite
		}
		if n > 0 {
			data = data[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

func (t *Transport) admit(profile Profile, conn net.Conn) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ErrTransportClosed
	}
	total := 0
	for _, group := range t.active {
		if _, exists := group[conn]; exists {
			return ErrConnectionLimit
		}
		total += len(group)
	}
	if total >= MaxTransportConnections {
		return ErrConnectionLimit
	}
	connections := t.active[profile.ID]
	if connections == nil {
		connections = make(map[net.Conn]struct{}, profile.MaxConnections)
		t.active[profile.ID] = connections
	}
	if _, exists := connections[conn]; exists || len(connections) >= profile.MaxConnections {
		return ErrConnectionLimit
	}
	connections[conn] = struct{}{}
	return nil
}

func (t *Transport) release(profileID string, conn net.Conn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	connections := t.active[profileID]
	delete(connections, conn)
	if len(connections) == 0 {
		delete(t.active, profileID)
	}
}

// Close blocks new admissions and closes every active connection to interrupt reads.
func (t *Transport) Close() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	var first error
	for _, connections := range t.active {
		for conn := range connections {
			if err := conn.Close(); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}
