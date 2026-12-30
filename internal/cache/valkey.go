// Package cache is a small Valkey (Redis-compatible) client for the
// payment cache-aside layer.
//
// It speaks RESP directly using only the standard library, so the
// service needs no extra dependency for three commands (GET/SET/DEL).
// Each operation opens one short-lived connection, which is fine for
// this lab's traffic. A high-traffic production service would use
// go-redis with a connection pool instead; the PaymentCache interface
// in the payment package means that swap touches only this package.
package cache

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/muntaha747/fintech-payment-service/internal/payment"
)

// ValkeyCache implements payment.PaymentCache against one Valkey node.
type ValkeyCache struct {
	addr string        // host:port, e.g. the ElastiCache endpoint:6379
	ttl  time.Duration // how long a cached payment lives
}

// NewValkeyCache creates a cache client. It does not connect yet:
// a Valkey outage must not stop the payment service from starting,
// cache errors are handled per-request by the service layer.
func NewValkeyCache(addr string, ttl time.Duration) *ValkeyCache {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &ValkeyCache{addr: addr, ttl: ttl}
}

func cacheKey(id string) string { return "payment:" + id }

// Get returns the cached payment, or found=false on a miss.
func (c *ValkeyCache) Get(ctx context.Context, id string) (payment.Payment, bool, error) {
	reply, err := c.do(ctx, "GET", cacheKey(id))
	if err != nil {
		return payment.Payment{}, false, err
	}
	if reply == nil { // RESP null bulk string = cache miss
		return payment.Payment{}, false, nil
	}
	var p payment.Payment
	if err := json.Unmarshal(reply, &p); err != nil {
		return payment.Payment{}, false, fmt.Errorf("decode cached payment %s: %w", id, err)
	}
	return p, true, nil
}

// Set stores the payment as JSON with the configured TTL (SET ... PX).
func (c *ValkeyCache) Set(ctx context.Context, p payment.Payment) error {
	value, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("encode payment %s for cache: %w", p.ID, err)
	}
	ttlMillis := strconv.FormatInt(c.ttl.Milliseconds(), 10)
	_, err = c.do(ctx, "SET", cacheKey(p.ID), string(value), "PX", ttlMillis)
	return err
}

// Delete removes the cached payment (used after a refund).
func (c *ValkeyCache) Delete(ctx context.Context, id string) error {
	_, err := c.do(ctx, "DEL", cacheKey(id))
	return err
}

// do sends one RESP command and returns the reply payload:
// bulk string bytes for GET, nil for a null reply, and the raw line
// for simple-string/integer replies (SET/DEL callers ignore it).
func (c *ValkeyCache) do(ctx context.Context, args ...string) ([]byte, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", c.addr)
	if err != nil {
		return nil, fmt.Errorf("connect valkey %s: %w", c.addr, err)
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	}

	var cmd strings.Builder
	fmt.Fprintf(&cmd, "*%d\r\n", len(args))
	for _, arg := range args {
		fmt.Fprintf(&cmd, "$%d\r\n%s\r\n", len(arg), arg)
	}
	if _, err := io.WriteString(conn, cmd.String()); err != nil {
		return nil, fmt.Errorf("send valkey %s: %w", args[0], err)
	}
	return readReply(bufio.NewReader(conn))
}

// readReply parses one RESP reply: +simple, -error, :integer,
// $bulk (with $-1 as null/miss). Arrays are not needed here.
func readReply(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, fmt.Errorf("read valkey reply: %w", err)
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return nil, fmt.Errorf("empty valkey reply")
	}
	switch line[0] {
	case '+', ':': // +OK, :1 (deleted count)
		return []byte(line[1:]), nil
	case '-':
		return nil, fmt.Errorf("valkey error: %s", line[1:])
	case '$':
		size, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, fmt.Errorf("bad valkey bulk length %q", line)
		}
		if size < 0 {
			return nil, nil // null bulk string = miss
		}
		buf := make([]byte, size+2) // payload + trailing CRLF
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, fmt.Errorf("read valkey bulk reply: %w", err)
		}
		return buf[:size], nil
	default:
		return nil, fmt.Errorf("unexpected valkey reply %q", line)
	}
}
