package singbridge

import (
	"context"
	"io"
	"net"
	"time"

	N "github.com/sagernet/sing/common/network"
	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/buf"
	"github.com/xtls/xray-core/common/signal"
	"github.com/xtls/xray-core/common/task"
	"github.com/xtls/xray-core/transport"
)

const (
	tcpConnIdleTimeout      = 300 * time.Second
	tcpHalfCloseGracePeriod = 5 * time.Second
)

func CopyConn(ctx context.Context, inboundConn net.Conn, link *transport.Link, serverConn net.Conn) error {
	ctx, cancel := context.WithCancel(ctx)
	timer := signal.CancelAfterInactivity(ctx, cancel, tcpConnIdleTimeout)
	defer func() {
		_ = serverConn.Close()
		common.Interrupt(link.Reader)
		_ = common.Close(link.Writer)
		timer.SetTimeout(0)
		cancel()
	}()

	linkToConn := func() error {
		defer timer.SetTimeout(tcpHalfCloseGracePeriod)
		if err := buf.Copy(link.Reader, buf.NewWriter(serverConn), buf.UpdateActivity(timer)); err != nil {
			return err
		}
		_ = N.CloseWrite(serverConn)
		return nil
	}

	connToLink := func() error {
		defer timer.SetTimeout(tcpHalfCloseGracePeriod)
		return buf.Copy(buf.NewReader(serverConn), link.Writer, buf.UpdateActivity(timer))
	}

	connToLinkAndCloseWriter := task.OnSuccess(connToLink, task.Close(link.Writer))
	return ReturnError(task.Run(ctx, linkToConn, connToLinkAndCloseWriter))
}

type PipeConnWrapper struct {
	R io.Reader
	W buf.Writer
	net.Conn
}

func (w *PipeConnWrapper) Close() error {
	common.Interrupt(w.R)
	return common.Close(w.W)
}

func (w *PipeConnWrapper) CloseWrite() error {
	return common.Close(w.W)
}

func (w *PipeConnWrapper) CloseRead() error {
	common.Interrupt(w.R)
	return nil
}

func (w *PipeConnWrapper) Read(b []byte) (n int, err error) {
	type readResult struct {
		n   int
		err error
	}
	c := make(chan readResult, 1)
	go func() {
		n, err := w.R.Read(b)
		c <- readResult{n: n, err: err}
	}()
	timer := time.NewTimer(tcpConnIdleTimeout)
	defer timer.Stop()
	select {
	case result := <-c:
		return result.n, result.err
	case <-timer.C:
		common.Close(w.R)
		common.Interrupt(w.R)
		return 0, buf.ErrReadTimeout
	}
}

func (w *PipeConnWrapper) Write(p []byte) (n int, err error) {
	n = len(p)
	var mb buf.MultiBuffer
	pLen := len(p)
	for pLen > 0 {
		buffer := buf.New()
		if pLen > buf.Size {
			_, err = buffer.Write(p[:buf.Size])
			p = p[buf.Size:]
		} else {
			buffer.Write(p)
		}
		pLen -= int(buffer.Len())
		mb = append(mb, buffer)
	}
	err = w.W.WriteMultiBuffer(mb)
	if err != nil {
		n = 0
		buf.ReleaseMulti(mb)
	}
	return
}
