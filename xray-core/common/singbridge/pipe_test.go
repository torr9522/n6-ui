package singbridge

import (
	"bytes"
	"context"
	"io"
	"net"
	"runtime"
	"sync"
	"testing"
	"time"

	B "github.com/sagernet/sing/common/buf"
	"github.com/xtls/xray-core/common/buf"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/transport"
	"github.com/xtls/xray-core/transport/pipe"
)

type halfClosePipeConn struct {
	net.Conn
	closeWriteCalled chan struct{}
	once             sync.Once
}

func (c *halfClosePipeConn) CloseWrite() error {
	c.once.Do(func() {
		close(c.closeWriteCalled)
	})
	return nil
}

func TestCopyConnPropagatesEOFWithoutHanging(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	defer clientSide.Close()
	defer serverSide.Close()

	reqR, reqW := pipe.New()
	respR, respW := pipe.New()
	link := &transport.Link{Reader: reqR, Writer: respW}

	done := make(chan error, 1)
	go func() {
		done <- CopyConn(context.Background(), nil, link, serverSide)
	}()

	payload := []byte("hello-ss2022-eof")
	go func() {
		_, _ = clientSide.Write(payload)
		_ = clientSide.Close()
	}()

	var got bytes.Buffer
	br := &buf.BufferedReader{Reader: respR}
	if _, err := io.Copy(&got, br); err != nil {
		t.Fatalf("read response: %v", err)
	}
	if got.String() != string(payload) {
		t.Fatalf("got %q, want %q", got.String(), string(payload))
	}
	_ = reqW.Close()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("CopyConn hung after EOF")
	}
}

func TestCopyConnHalfCloseAllowsSlowServerResponse(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	defer clientSide.Close()
	defer serverSide.Close()

	hc := &halfClosePipeConn{
		Conn:             serverSide,
		closeWriteCalled: make(chan struct{}),
	}

	// Simulate inbound direction: link.Reader = upstream response, link.Writer = upstream request, serverConn = client conn
	upRespR, upRespW := pipe.New()
	upReqR, upReqW := pipe.New()
	link := &transport.Link{Reader: upRespR, Writer: upReqW}

	done := make(chan error, 1)
	go func() {
		done <- CopyConn(context.Background(), nil, link, hc)
	}()

	// Client sends request and half-closes its write side (closes clientSide -> serverSide sees EOF after request? wait: net.Pipe has no half-close so emulate client->upstream EOF via linkToConn)
	// Test linkToConn finishing first (request EOF) while connToLink replies after 1500ms (> old 1s timer!)
	_ = upRespW.Close()
	select {
	case <-hc.closeWriteCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected CloseWrite to be propagated")
	}

	time.Sleep(1500 * time.Millisecond)
	payload := []byte("slow-response-after-half-close")
	go func() {
		_, _ = clientSide.Write(payload)
		_ = clientSide.Close()
	}()

	var got bytes.Buffer
	if _, err := io.Copy(&got, &buf.BufferedReader{Reader: upReqR}); err != nil {
		t.Fatalf("read after half-close: %v", err)
	}
	if got.String() != string(payload) {
		t.Fatalf("got %q, want %q", got.String(), string(payload))
	}

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("CopyConn hung after half-close completion")
	}
}

func TestCopyConnContextCancelExitsPromptly(t *testing.T) {
	before := runtime.NumGoroutine()
	clientSide, serverSide := net.Pipe()
	defer clientSide.Close()
	defer serverSide.Close()

	reqR, reqW := pipe.New()
	_, respW := pipe.New()
	defer reqW.Close()
	link := &transport.Link{Reader: reqR, Writer: respW}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- CopyConn(ctx, nil, link, serverSide)
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("CopyConn did not exit after context cancel")
	}

	time.Sleep(100 * time.Millisecond)
	after := runtime.NumGoroutine()
	if after > before+4 {
		t.Fatalf("possible goroutine leak: before=%d after=%d", before, after)
	}
}

func TestPacketConnWrapperCloseConcurrentReadNoRace(t *testing.T) {
	r, w := pipe.New()
	defer w.Close()

	// Seed two buffers so cached is populated
	b1 := buf.New()
	b1.Write([]byte("pkt-1"))
	b2 := buf.New()
	b2.Write([]byte("pkt-2"))
	if err := w.WriteMultiBuffer(buf.MultiBuffer{b1, b2}); err != nil {
		t.Fatalf("seed write: %v", err)
	}

	pc := &PacketConnWrapper{
		Reader: r,
		Writer: w,
		Dest:   xnet.UDPDestination(xnet.LocalHostIP, 53),
	}

	first := B.NewPacket()
	defer first.Release()
	if _, err := pc.ReadPacket(first); err != nil {
		t.Fatalf("first ReadPacket: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		p := B.NewPacket()
		defer p.Release()
		_, _ = pc.ReadPacket(p)
	}()
	go func() {
		defer wg.Done()
		_ = pc.Close()
	}()
	wg.Wait()
}
