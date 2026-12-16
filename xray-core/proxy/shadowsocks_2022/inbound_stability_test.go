package shadowsocks_2022

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	stderrors "errors"
	"io"
	stdnet "net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	shadowsocks "github.com/sagernet/sing-shadowsocks"
	"github.com/sagernet/sing-shadowsocks/shadowaead_2022"
	B "github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

type captureConn struct {
	stdnet.Conn
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *captureConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *captureConn) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func TestNatPacketConnRoutesByLatestSourceAddrAndUnmapsIPv4(t *testing.T) {
	oldAddr := normalizeUDPAddr(M.SocksaddrFrom(netip.MustParseAddr("188.68.40.206"), 44300))
	newAddr := normalizeUDPAddr(M.SocksaddrFrom(netip.MustParseAddr("188.68.40.206"), 59072))
	mappedNewAddr := M.SocksaddrFrom(netip.MustParseAddr("::ffff:188.68.40.206"), 59072)

	oldConn := &captureConn{}
	newConn := &captureConn{}

	var conns sync.Map
	conns.Store(oldAddr, &udpConnEntry{conn: oldConn})
	conns.Store(newAddr, &udpConnEntry{conn: newConn})

	pc := &natPacketConn{Conn: oldConn, initialAddr: oldAddr, conns: &conns}
	b := B.As([]byte("reply-payload"))
	if err := pc.WritePacket(b, mappedNewAddr); err != nil {
		t.Fatalf("WritePacket failed: %v", err)
	}
	if newConn.String() != "reply-payload" {
		t.Fatalf("expected reply on newConn, got %q (oldConn=%q)", newConn.String(), oldConn.String())
	}
	if oldConn.String() != "" {
		t.Fatalf("oldConn should not receive reply after source port rebind, got %q", oldConn.String())
	}
}

func TestNatPacketConnDoesNotMisrouteAfterMigratedConnCloses(t *testing.T) {
	oldAddr := normalizeUDPAddr(M.SocksaddrFrom(netip.MustParseAddr("188.68.40.206"), 44300))
	newAddr := normalizeUDPAddr(M.SocksaddrFrom(netip.MustParseAddr("188.68.40.206"), 59072))

	oldConn := &captureConn{}
	var conns sync.Map
	conns.Store(oldAddr, &udpConnEntry{conn: oldConn})

	pc := &natPacketConn{Conn: oldConn, initialAddr: oldAddr, conns: &conns}
	b := B.NewPacket()
	b.Write([]byte("orphan-reply"))
	err := pc.WritePacket(b, newAddr)
	if !stderrors.Is(err, stdnet.ErrClosed) {
		t.Fatalf("expected ErrClosed for closed migrated addr, got %v", err)
	}
	if oldConn.String() != "" {
		t.Fatalf("oldConn must not receive reply meant for closed newAddr, got %q", oldConn.String())
	}
}

func TestNatPacketConnMultiClientSameIPConcurrentIsolation(t *testing.T) {
	addrA := normalizeUDPAddr(M.SocksaddrFrom(netip.MustParseAddr("198.51.100.10"), 10001))
	addrB := normalizeUDPAddr(M.SocksaddrFrom(netip.MustParseAddr("198.51.100.10"), 10002))
	connA := &captureConn{}
	connB := &captureConn{}

	var conns sync.Map
	conns.Store(addrA, &udpConnEntry{conn: connA})
	conns.Store(addrB, &udpConnEntry{conn: connB})

	pcA := &natPacketConn{Conn: connA, initialAddr: addrA, conns: &conns}
	pcB := &natPacketConn{Conn: connB, initialAddr: addrB, conns: &conns}

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = pcA.WritePacket(B.As([]byte("A")), addrA)
		}()
		go func() {
			defer wg.Done()
			_ = pcB.WritePacket(B.As([]byte("B")), addrB)
		}()
	}
	wg.Wait()

	if connA.String() != strings.Repeat("A", 50) {
		t.Fatalf("client A saw cross-talk or loss: len=%d val=%q", len(connA.String()), connA.String())
	}
	if connB.String() != strings.Repeat("B", 50) {
		t.Fatalf("client B saw cross-talk or loss: len=%d val=%q", len(connB.String()), connB.String())
	}
}

func TestUDPConnCompareAndDeleteProtectsNewerConn(t *testing.T) {
	addr := normalizeUDPAddr(M.SocksaddrFrom(netip.MustParseAddr("188.68.40.206"), 50000))
	oldEntry := &udpConnEntry{conn: &captureConn{}}
	newEntry := &udpConnEntry{conn: &captureConn{}}

	var conns sync.Map
	conns.Store(addr, oldEntry)
	// Newer worker replaces same IP:Port before old worker exits
	conns.Store(addr, newEntry)
	// Old worker runs defer CompareAndDelete
	deleted := conns.CompareAndDelete(addr, oldEntry)
	if deleted {
		t.Fatal("CompareAndDelete must not delete newer entry")
	}
	got, ok := conns.Load(addr)
	if !ok || got != newEntry {
		t.Fatalf("expected newEntry to remain registered, ok=%v got=%v", ok, got)
	}
}

func TestIsFatalUDPPacketErrorClassification(t *testing.T) {
	fatalCases := []error{
		context.Canceled,
		context.DeadlineExceeded,
		stdnet.ErrClosed,
		io.EOF,
		io.ErrClosedPipe,
		&shadowsocks.ServerPacketError{Cause: context.Canceled},
		&shadowsocks.ServerPacketError{Cause: stdnet.ErrClosed},
	}
	for _, err := range fatalCases {
		if !isFatalUDPPacketError(err) {
			t.Fatalf("expected fatal=true for %v", err)
		}
	}

	recoverableCases := []error{
		shadowaead_2022.ErrPacketTooShort,
		shadowaead_2022.ErrPacketIdNotUnique,
		shadowaead_2022.ErrBadHeaderType,
		shadowaead_2022.ErrBadTimestamp,
		&shadowsocks.ServerPacketError{Cause: shadowaead_2022.ErrPacketIdNotUnique},
		&shadowsocks.ServerPacketError{Cause: stderrors.New("cipher: message authentication failed")},
	}
	for _, err := range recoverableCases {
		if isFatalUDPPacketError(err) {
			t.Fatalf("expected fatal=false for recoverable error %v", err)
		}
	}
}

func TestUDPErrorLogLimiterSuppressesFlood(t *testing.T) {
	var limiter udpErrorLogLimiter
	limiter.interval = int64(time.Second)

	var logged []string
	logFn := func(_ context.Context, err error) {
		logged = append(logged, err.Error())
	}

	t0 := int64(10_000_000_000)
	for i := 0; i < 100; i++ {
		limiter.logWithNow(context.Background(), t0+int64(i)*int64(time.Millisecond), shadowaead_2022.ErrPacketIdNotUnique, logFn)
	}
	if len(logged) != 1 {
		t.Fatalf("expected 1 log during 100ms flood, got %d", len(logged))
	}
	limiter.logWithNow(context.Background(), t0+int64(2*time.Second), shadowaead_2022.ErrPacketIdNotUnique, logFn)
	if len(logged) != 2 {
		t.Fatalf("expected 2nd log after interval, got %d", len(logged))
	}
	if !strings.Contains(logged[1], "suppressed 99 similar UDP packet errors") {
		t.Fatalf("expected suppressed count in 2nd log, got %q", logged[1])
	}
}

type noopHandler struct {
	mu      sync.Mutex
	packets int
}

func (h *noopHandler) NewConnection(context.Context, stdnet.Conn, M.Metadata) error { return nil }
func (h *noopHandler) NewPacketConnection(ctx context.Context, conn N.PacketConn, _ M.Metadata) error {
	defer conn.Close()
	for {
		b := B.NewPacket()
		_, err := conn.ReadPacket(b)
		b.Release()
		if err != nil {
			return nil
		}
		h.mu.Lock()
		h.packets++
		h.mu.Unlock()
	}
}
func (h *noopHandler) NewError(context.Context, error) {}

type memPacketConn struct {
	stdnet.Conn
	mu      sync.Mutex
	written [][]byte
}

func (m *memPacketConn) Write(p []byte) (int, error) {
	cp := append([]byte(nil), p...)
	m.mu.Lock()
	m.written = append(m.written, cp)
	m.mu.Unlock()
	return len(p), nil
}

func (m *memPacketConn) ReadPacket(*B.Buffer) (M.Socksaddr, error) { return M.Socksaddr{}, io.EOF }
func (m *memPacketConn) WritePacket(buffer *B.Buffer, _ M.Socksaddr) error {
	cp := append([]byte(nil), buffer.Bytes()...)
	buffer.Release()
	m.mu.Lock()
	m.written = append(m.written, cp)
	m.mu.Unlock()
	return nil
}

func TestSS2022ReplayProtectionStillRejectsDuplicate(t *testing.T) {
	keyBytes := make([]byte, 32)
	if _, err := rand.Read(keyBytes); err != nil {
		t.Fatal(err)
	}
	psk := base64.StdEncoding.EncodeToString(keyBytes)

	handler := &noopHandler{}
	svc, err := shadowaead_2022.NewServiceWithPassword("2022-blake3-aes-256-gcm", psk, 60, handler, nil)
	if err != nil {
		t.Fatalf("NewServiceWithPassword: %v", err)
	}

	method, err := shadowaead_2022.NewWithPassword("2022-blake3-aes-256-gcm", psk, nil)
	if err != nil {
		t.Fatalf("NewWithPassword: %v", err)
	}

	wire := &memPacketConn{}
	clientPC := method.DialPacketConn(wire)
	dst := M.SocksaddrFrom(netip.MustParseAddr("127.0.0.1"), 38081)

	p1 := B.NewPacket()
	p1.Resize(1024, 0)
	p1.Write([]byte("pkt-one"))
	if err := clientPC.WritePacket(p1, dst); err != nil {
		t.Fatalf("client encode p1: %v", err)
	}
	p2 := B.NewPacket()
	p2.Resize(1024, 0)
	p2.Write([]byte("pkt-two"))
	if err := clientPC.WritePacket(p2, dst); err != nil {
		t.Fatalf("client encode p2: %v", err)
	}

	raw1 := wire.written[0]
	raw2 := wire.written[1]
	meta := M.Metadata{Source: M.SocksaddrFrom(netip.MustParseAddr("198.51.100.2"), 40001)}

	// 1. Valid packet 1 accepted
	if err := svc.NewPacket(context.Background(), wire, B.As(append([]byte(nil), raw1...)).ToOwned(), meta); err != nil {
		t.Fatalf("packet 1 rejected unexpectedly: %v", err)
	}
	// 2. Exact replay of packet 1 MUST be rejected by replay protection and classified recoverable
	replayErr := svc.NewPacket(context.Background(), wire, B.As(append([]byte(nil), raw1...)).ToOwned(), meta)
	if replayErr == nil {
		t.Fatal("replay of packet 1 was accepted! replay protection broken")
	}
	if isFatalUDPPacketError(replayErr) {
		t.Fatalf("replay rejection should be non-fatal so worker continues, got fatal for %v", replayErr)
	}
	// 3. Subsequent valid packet 2 MUST still succeed
	if err := svc.NewPacket(context.Background(), wire, B.As(append([]byte(nil), raw2...)).ToOwned(), meta); err != nil {
		t.Fatalf("packet 2 rejected after replay: %v", err)
	}
}
