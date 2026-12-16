package singbridge

import (
	"context"
	"io"
	"sync"
	"time"

	B "github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/bufio"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/buf"
	"github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/transport"
)

func CopyPacketConn(ctx context.Context, inboundConn net.Conn, link *transport.Link, destination net.Destination, serverConn net.PacketConn) error {
	conn := &PacketConnWrapper{
		Reader: link.Reader,
		Writer: link.Writer,
		Dest:   destination,
		Conn:   inboundConn,
	}
	return ReturnError(bufio.CopyPacketConn(ctx, conn, bufio.NewPacketConn(serverConn)))
}

type PacketConnWrapper struct {
	buf.Reader
	buf.Writer
	net.Conn
	Dest   net.Destination
	mu     sync.Mutex
	cached buf.MultiBuffer
	closed bool
}

func (w *PacketConnWrapper) popCached(buffer *B.Buffer) (M.Socksaddr, bool, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return M.Socksaddr{}, false, true
	}
	if w.cached == nil {
		return M.Socksaddr{}, false, false
	}
	mb, bb := buf.SplitFirst(w.cached)
	if bb == nil {
		w.cached = nil
		return M.Socksaddr{}, false, false
	}
	buffer.Write(bb.Bytes())
	w.cached = mb
	var destination net.Destination
	if bb.UDP != nil {
		destination = *bb.UDP
	} else {
		destination = w.Dest
	}
	bb.Release()
	return ToSocksaddr(destination), true, false
}

func (w *PacketConnWrapper) ReadPacket(buffer *B.Buffer) (M.Socksaddr, error) {
	if addr, ok, closed := w.popCached(buffer); closed {
		return M.Socksaddr{}, io.EOF
	} else if ok {
		return addr, nil
	}

	type readResult struct {
		mb  buf.MultiBuffer
		err error
	}
	c := make(chan readResult, 1)
	go func() {
		mb, err := w.ReadMultiBuffer()
		c <- readResult{mb: mb, err: err}
	}()
	var mb buf.MultiBuffer
	timer := time.NewTimer(60 * time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
		common.Close(w.Reader)
		common.Interrupt(w.Reader)
		return M.Socksaddr{}, buf.ErrReadTimeout
	case result := <-c:
		if result.err != nil {
			return M.Socksaddr{}, result.err
		}
		mb = result.mb
	}

	nb, bb := buf.SplitFirst(mb)
	if bb == nil {
		buf.ReleaseMulti(nb)
		return M.Socksaddr{}, nil
	}
	buffer.Write(bb.Bytes())
	var destination net.Destination
	if bb.UDP != nil {
		destination = *bb.UDP
	} else {
		destination = w.Dest
	}
	bb.Release()

	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		buf.ReleaseMulti(nb)
		return M.Socksaddr{}, io.EOF
	}
	w.cached = nb
	w.mu.Unlock()
	return ToSocksaddr(destination), nil
}

func (w *PacketConnWrapper) WritePacket(buffer *B.Buffer, destination M.Socksaddr) error {
	vBuf := buf.New()
	vBuf.Write(buffer.Bytes())
	endpoint := ToDestination(destination, net.Network_UDP)
	vBuf.UDP = &endpoint
	return w.Writer.WriteMultiBuffer(buf.MultiBuffer{vBuf})
}

func (w *PacketConnWrapper) Close() error {
	w.mu.Lock()
	w.closed = true
	cached := w.cached
	w.cached = nil
	w.mu.Unlock()
	buf.ReleaseMulti(cached)
	common.Interrupt(w.Reader)
	return common.Close(w.Writer)
}
