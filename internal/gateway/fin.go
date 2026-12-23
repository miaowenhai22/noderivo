package gateway

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"time"
)

// CopyFIN is negotiated end-to-end. Relays see an opaque stream. A zero
// length frame signals EOF on one direction only. Truncation is an error.
func CopyFIN(ctx context.Context, local, relay net.Conn) error {
	return copyFIN(ctx, local, relay, 30*time.Second)
}
func copyFIN(ctx context.Context, local, relay net.Conn, idle time.Duration) error {
	const limit = 32 << 10
	start := time.Now()
	var last atomic.Int64
	touch := func() { last.Store(int64(time.Since(start))) }
	encode := func() error {
		buf := make([]byte, limit+4)
		for {
			n, err := local.Read(buf[4:])
			if n > 0 {
				binary.BigEndian.PutUint32(buf, uint32(n))
				if _, e := relay.Write(buf[:n+4]); e != nil {
					return e
				}
				touch()
			}
			if err == io.EOF {
				_, err = relay.Write([]byte{0, 0, 0, 0})
				return err
			}
			if err != nil {
				return err
			}
		}
	}
	decode := func() error {
		buf := make([]byte, limit)
		for {
			if _, err := io.ReadFull(relay, buf[:4]); err != nil {
				return err
			}
			n := binary.BigEndian.Uint32(buf)
			if n > limit {
				return errors.New("invalid FIN frame")
			}
			if n == 0 {
				if half, ok := local.(interface{ CloseWrite() error }); ok {
					return half.CloseWrite()
				}
				return errors.New("half-close unsupported")
			}
			if _, err := io.ReadFull(relay, buf[:n]); err != nil {
				return err
			}
			if _, err := local.Write(buf[:n]); err != nil {
				return err
			}
			touch()
		}
	}
	done := make(chan error, 2)
	go func() { done <- encode() }()
	go func() { done <- decode() }()
	var drain <-chan time.Time
	for {
		var err error
		select {
		case err = <-done:
			if err == nil {
				if drain != nil {
					return nil
				}
				touch()
				drain = time.After(idle)
				continue
			}
		case <-ctx.Done():
			err = ctx.Err()
		case <-drain:
			if remaining := idle - (time.Since(start) - time.Duration(last.Load())); remaining > 0 {
				drain = time.After(remaining)
				continue
			}
			err = errors.New("half-close drain timeout")
		}
		local.Close()
		relay.Close()
		return err
	}
}
