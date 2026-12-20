package link

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"
)

// serveConnector serves one connector tunnel in process: the gateway speaks
// plain HTTP/1.1 to handler through the returned connection. Nothing listens
// on a socket, so no local process can reach the connector endpoint.
func serveConnector(ctx context.Context, handler http.Handler) net.Conn {
	local, remote := net.Pipe()
	listener := &singleConnListener{conn: remote, closed: make(chan struct{})}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateClosed || state == http.StateHijacked {
				listener.Close()
			}
		},
	}
	go func() { _ = server.Serve(listener) }()
	return local
}

// singleConnListener accepts one connection, then blocks until closed.
type singleConnListener struct {
	mu     sync.Mutex
	conn   net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	conn := l.conn
	l.conn = nil
	l.mu.Unlock()
	if conn != nil {
		return conn, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *singleConnListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *singleConnListener) Addr() net.Addr { return connectorAddr{} }

type connectorAddr struct{}

func (connectorAddr) Network() string { return "dieter-connector" }
func (connectorAddr) String() string  { return "dieter-connector" }
