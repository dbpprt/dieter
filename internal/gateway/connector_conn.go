package gateway

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"

	gatewayv1 "github.com/dbpprt/dieter/internal/gen/dieter/gateway/v1"
	"github.com/dbpprt/dieter/internal/transport/relay"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// connectorConn is the gateway's end of a connector tunnel: plain HTTP to
// the daemon's in-process MCP server. Unlike client tunnels, whose TLS the
// gateway only forwards, the gateway itself is the client here. It follows
// the same frame protocol: at most relay.TunnelWindow uncredited DATA frames
// of at most relay.ChunkBytes in each direction, credited after use.
type connectorConn struct {
	t *tunnel
	// data carries daemon DATA to Read; the window bounds it.
	data    chan []byte
	credits chan struct{}
	pending []byte
	readMu  sync.Mutex
	writeMu sync.Mutex
	// eof closes when the daemon ended the tunnel; reads then drain data.
	eof chan struct{}

	deadlineMu sync.Mutex
	readBy     time.Time
	writeBy    time.Time
}

var errConnectorConnClosed = errors.New("connector tunnel is closed")

// dialConnector opens a connector tunnel to daemonID and waits until the
// daemon accepts it.
func (h *Hub) dialConnector(ctx context.Context, daemonID string) (*connectorConn, error) {
	opened, err := h.openTunnelTarget(daemonID, relay.Command, gatewayv1.TunnelTarget_TUNNEL_TARGET_CONNECTOR)
	if err != nil {
		return nil, err
	}
	timer := time.NewTimer(tunnelOpenedTimeout)
	defer timer.Stop()
	select {
	case item := <-opened.inbound:
		opened.link.budget.Release(item.bytes)
		switch item.frame.GetKind() {
		case gatewayv1.DaemonLinkFrameKind_DAEMON_LINK_FRAME_KIND_TUNNEL_OPENED:
		case gatewayv1.DaemonLinkFrameKind_DAEMON_LINK_FRAME_KIND_TUNNEL_CLOSE:
			reason := daemonCloseStatus(item.frame)
			opened.close(reason, false)
			return nil, reason.Err()
		default:
			opened.close(status.New(codes.Unavailable, "daemon sent tunnel data before accepting the tunnel"), true)
			return nil, errors.New("daemon sent tunnel data before accepting the tunnel")
		}
	case <-timer.C:
		opened.close(status.New(codes.Unavailable, "daemon did not accept the tunnel"), true)
		return nil, errors.New("daemon did not accept the connector tunnel")
	case <-opened.done:
		return nil, opened.reason.Err()
	case <-ctx.Done():
		opened.close(status.New(codes.Canceled, "connector call canceled"), true)
		return nil, ctx.Err()
	}
	conn := &connectorConn{
		t: opened, data: make(chan []byte, relay.TunnelWindow), credits: make(chan struct{}, relay.TunnelWindow), eof: make(chan struct{}),
	}
	for range relay.TunnelWindow {
		conn.credits <- struct{}{}
	}
	go conn.pump()
	return conn, nil
}

// pump moves daemon frames to the reader and the writer's credits.
func (c *connectorConn) pump() {
	defer close(c.eof)
	for {
		select {
		case <-c.t.done:
			return
		case item := <-c.t.inbound:
			c.t.link.budget.Release(item.bytes)
			frame := item.frame
			switch frame.GetKind() {
			case gatewayv1.DaemonLinkFrameKind_DAEMON_LINK_FRAME_KIND_TUNNEL_DATA:
				select {
				case c.data <- frame.GetPayload():
				default:
					c.t.close(status.New(codes.ResourceExhausted, "daemon exceeded the tunnel window"), true)
					return
				}
			case gatewayv1.DaemonLinkFrameKind_DAEMON_LINK_FRAME_KIND_TUNNEL_WINDOW:
				for range frame.GetCredit() {
					select {
					case c.credits <- struct{}{}:
					default:
						c.t.close(status.New(codes.InvalidArgument, "daemon credited tunnel data it did not receive"), true)
						return
					}
				}
			case gatewayv1.DaemonLinkFrameKind_DAEMON_LINK_FRAME_KIND_TUNNEL_CLOSE:
				c.t.close(daemonCloseStatus(frame), false)
				return
			default:
				c.t.close(status.New(codes.InvalidArgument, "daemon sent an unexpected tunnel frame"), true)
				return
			}
		}
	}
}

func (c *connectorConn) deadline(read bool) <-chan time.Time {
	c.deadlineMu.Lock()
	by := c.writeBy
	if read {
		by = c.readBy
	}
	c.deadlineMu.Unlock()
	if by.IsZero() {
		return nil
	}
	return time.After(time.Until(by))
}

func (c *connectorConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if len(c.pending) == 0 {
		select {
		case chunk := <-c.data:
			c.pending = chunk
		default:
			select {
			case chunk := <-c.data:
				c.pending = chunk
			case <-c.eof:
				// Frames delivered before the close are still read.
				select {
				case chunk := <-c.data:
					c.pending = chunk
				default:
					return 0, io.EOF
				}
			case <-c.deadline(true):
				return 0, os.ErrDeadlineExceeded
			}
		}
		// The frame is consumed: credit it so the daemon may send another.
		if err := c.t.link.outbound.Add(&gatewayv1.DaemonLinkFrame{Kind: gatewayv1.DaemonLinkFrameKind_DAEMON_LINK_FRAME_KIND_TUNNEL_WINDOW, StreamId: c.t.id, Credit: 1}); err != nil {
			c.t.close(status.New(codes.ResourceExhausted, "daemon relay channel is congested"), true)
		}
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

func (c *connectorConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	written := 0
	for len(p) > 0 {
		select {
		case <-c.t.done:
			return written, errConnectorConnClosed
		case <-c.deadline(false):
			return written, os.ErrDeadlineExceeded
		case <-c.credits:
		}
		n := min(len(p), relay.ChunkBytes)
		chunk := append([]byte(nil), p[:n]...)
		if err := c.t.link.outbound.Add(&gatewayv1.DaemonLinkFrame{Kind: gatewayv1.DaemonLinkFrameKind_DAEMON_LINK_FRAME_KIND_TUNNEL_DATA, StreamId: c.t.id, Payload: chunk}); err != nil {
			c.t.close(status.New(codes.ResourceExhausted, "daemon relay channel is congested"), true)
			return written, errConnectorConnClosed
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

func (c *connectorConn) Close() error {
	c.t.close(status.New(codes.OK, "connector call finished"), true)
	return nil
}

func (c *connectorConn) LocalAddr() net.Addr  { return connectorAddr{} }
func (c *connectorConn) RemoteAddr() net.Addr { return connectorAddr{} }

func (c *connectorConn) SetDeadline(t time.Time) error {
	c.deadlineMu.Lock()
	c.readBy, c.writeBy = t, t
	c.deadlineMu.Unlock()
	return nil
}

func (c *connectorConn) SetReadDeadline(t time.Time) error {
	c.deadlineMu.Lock()
	c.readBy = t
	c.deadlineMu.Unlock()
	return nil
}

func (c *connectorConn) SetWriteDeadline(t time.Time) error {
	c.deadlineMu.Lock()
	c.writeBy = t
	c.deadlineMu.Unlock()
	return nil
}

type connectorAddr struct{}

func (connectorAddr) Network() string { return "dieter-connector" }
func (connectorAddr) String() string  { return "dieter-connector" }
