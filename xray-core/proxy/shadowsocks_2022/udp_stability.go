package shadowsocks_2022

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"
	stdnet "net"
	"sync"
	"sync/atomic"
	"time"

	shadowsocks "github.com/sagernet/sing-shadowsocks"
	B "github.com/sagernet/sing/common/buf"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/xtls/xray-core/common/net"
)

const udpErrorLogInterval = int64(time.Second)

type udpConnEntry struct {
	conn net.Conn
}

func normalizeUDPAddr(addr M.Socksaddr) M.Socksaddr {
	if addr.IsIP() {
		addr.Addr = addr.Addr.Unmap()
	}
	return addr
}

func isFatalUDPPacketError(err error) bool {
	if err == nil {
		return false
	}
	var packetErr *shadowsocks.ServerPacketError
	if stderrors.As(err, &packetErr) && packetErr.Cause != nil {
		err = packetErr.Cause
	}
	if stderrors.Is(err, context.Canceled) ||
		stderrors.Is(err, context.DeadlineExceeded) ||
		stderrors.Is(err, stdnet.ErrClosed) ||
		stderrors.Is(err, io.EOF) ||
		stderrors.Is(err, io.ErrClosedPipe) ||
		E.IsClosedOrCanceled(err) {
		return true
	}
	return false
}

type udpErrorLogLimiter struct {
	lastLogNano atomic.Int64
	suppressed  atomic.Uint64
	interval    int64
}

func (l *udpErrorLogLimiter) logWithNow(ctx context.Context, nowNano int64, err error, logFn func(context.Context, error)) {
	if err == nil || logFn == nil {
		return
	}
	interval := l.interval
	if interval <= 0 {
		interval = udpErrorLogInterval
	}
	for {
		last := l.lastLogNano.Load()
		if last != 0 && nowNano-last < interval {
			l.suppressed.Add(1)
			return
		}
		if l.lastLogNano.CompareAndSwap(last, nowNano) {
			suppressed := l.suppressed.Swap(0)
			if suppressed > 0 {
				logFn(ctx, fmt.Errorf("%v (suppressed %d similar UDP packet errors)", err, suppressed))
			} else {
				logFn(ctx, err)
			}
			return
		}
	}
}

func (l *udpErrorLogLimiter) Log(ctx context.Context, err error, logFn func(context.Context, error)) {
	l.logWithNow(ctx, time.Now().UnixNano(), err, logFn)
}

type natPacketConn struct {
	net.Conn
	initialAddr M.Socksaddr
	conns       *sync.Map
}

func (c *natPacketConn) ReadPacket(buffer *B.Buffer) (addr M.Socksaddr, err error) {
	_, err = buffer.ReadFrom(c.Conn)
	return
}

func (c *natPacketConn) WritePacket(buffer *B.Buffer, addr M.Socksaddr) error {
	norm := normalizeUDPAddr(addr)
	if c.conns != nil && norm.IsValid() {
		if v, ok := c.conns.Load(norm); ok {
			if entry, ok := v.(*udpConnEntry); ok && entry.conn != nil {
				_, err := buffer.WriteTo(entry.conn)
				return err
			}
		}
		if c.initialAddr.IsValid() && norm != c.initialAddr {
			buffer.Release()
			return stdnet.ErrClosed
		}
	}
	_, err := buffer.WriteTo(c.Conn)
	return err
}
