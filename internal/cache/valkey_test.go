package cache

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/muntaha747/fintech-payment-service/internal/payment"
)

// fakeValkey is a one-connection-per-command RESP server. It records
// each command it receives and replies from a tiny in-memory map,
// enough to exercise GET (hit + miss), SET and DEL.
type fakeValkey struct {
	listener net.Listener
	store    map[string]string
	commands []string
}

func startFakeValkey(t *testing.T) *fakeValkey {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f := &fakeValkey{listener: listener, store: map[string]string{}}
	go f.serve()
	t.Cleanup(func() { listener.Close() })
	return f
}

func (f *fakeValkey) serve() {
	for {
		conn, err := f.listener.Accept()
		if err != nil {
			return
		}
		f.handle(conn)
	}
}

func (f *fakeValkey) handle(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	args := readCommand(reader)
	if len(args) == 0 {
		return
	}
	f.commands = append(f.commands, strings.Join(args, " "))
	switch strings.ToUpper(args[0]) {
	case "GET":
		value, ok := f.store[args[1]]
		if !ok {
			fmt.Fprint(conn, "$-1\r\n")
			return
		}
		fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(value), value)
	case "SET":
		f.store[args[1]] = args[2]
		fmt.Fprint(conn, "+OK\r\n")
	case "DEL":
		delete(f.store, args[1])
		fmt.Fprint(conn, ":1\r\n")
	default:
		fmt.Fprint(conn, "-ERR unknown command\r\n")
	}
}

// readCommand parses one RESP array of bulk strings.
func readCommand(r *bufio.Reader) []string {
	line, err := r.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "*") {
		return nil
	}
	var count int
	fmt.Sscanf(strings.TrimSpace(line[1:]), "%d", &count)
	args := make([]string, 0, count)
	for i := 0; i < count; i++ {
		lenLine, err := r.ReadString('\n')
		if err != nil {
			return args
		}
		var size int
		fmt.Sscanf(strings.TrimSpace(lenLine[1:]), "%d", &size)
		buf := make([]byte, size+2)
		read := 0
		for read < len(buf) {
			n, err := r.Read(buf[read:])
			if err != nil {
				return args
			}
			read += n
		}
		args = append(args, string(buf[:size]))
	}
	return args
}

func TestValkeyCacheSetGetDelete(t *testing.T) {
	fake := startFakeValkey(t)
	cache := NewValkeyCache(fake.listener.Addr().String(), time.Minute)
	ctx := context.Background()

	p := payment.Payment{ID: "pay-1", Status: payment.StatusCompleted, Currency: "CAD", AmountMinor: 2599}

	if _, found, err := cache.Get(ctx, p.ID); err != nil || found {
		t.Fatalf("expected miss, found=%v err=%v", found, err)
	}
	if err := cache.Set(ctx, p); err != nil {
		t.Fatalf("set: %v", err)
	}
	got, found, err := cache.Get(ctx, p.ID)
	if err != nil || !found || got.ID != p.ID || got.AmountMinor != p.AmountMinor {
		t.Fatalf("get after set: %+v found=%v err=%v", got, found, err)
	}
	if err := cache.Delete(ctx, p.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, found, err := cache.Get(ctx, p.ID); err != nil || found {
		t.Fatalf("expected miss after delete, found=%v err=%v", found, err)
	}

	joined := strings.Join(fake.commands, " | ")
	if !strings.Contains(joined, "SET payment:pay-1") || !strings.Contains(joined, "PX 60000") {
		t.Fatalf("SET with TTL not sent, commands: %s", joined)
	}
}

func TestValkeyCacheStoredJSONShape(t *testing.T) {
	fake := startFakeValkey(t)
	cache := NewValkeyCache(fake.listener.Addr().String(), time.Minute)
	p := payment.Payment{ID: "pay-2", Status: payment.StatusRefunded}
	if err := cache.Set(context.Background(), p); err != nil {
		t.Fatalf("set: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(fake.store["payment:pay-2"]), &decoded); err != nil {
		t.Fatalf("stored value is not JSON: %v", err)
	}
	if decoded["id"] != "pay-2" || decoded["status"] != "REFUNDED" {
		t.Fatalf("unexpected stored JSON: %v", decoded)
	}
}
