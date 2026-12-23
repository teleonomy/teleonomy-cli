// Package tunnel carries one TCP byte stream (a machine's ssh port) over one
// WebSocket connection, so that it passes HTTP load balancers and Cloud Run.
// The wire contract: binary messages
// whose boundaries mean nothing, a ping from the server every 25 s, close
// 1000 when a side is done, 1011 when the stream behind the server failed,
// 1001 when the server is shutting down, 1008 when the caller's access ended.
package tunnel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// maxMessage is the largest message a receiver accepts. Senders write at
// most 64 KiB per message.
const maxMessage = 1 << 20

// PingEvery is how often Relay pings the client. A load balancer that tracks
// connections forgets one idle for 60 s (an external passthrough Network
// Load Balancer), so a quiet session must send something well within that.
// A client answers a ping while it reads, which every Conn does.
const PingEvery = 25 * time.Second

// pingWait is how long a ping waits for its pong. A missing pong is not an
// error: the ping was sent, which is what keeps the connection tracked, and a
// client that is slow to read misses one.
const pingWait = 2 * time.Minute

// ErrRevoked is the cause of a Relay context that ends the tunnel with close
// code 1008: the caller may no longer reach the machine.
var ErrRevoked = errors.New("tunnel: access revoked")

// pingEvery is PingEvery; tests shorten it.
var pingEvery = PingEvery

// Conn is one end of a tunnel: a net.Conn over the WebSocket connection.
type Conn struct {
	net.Conn
	ws *websocket.Conn
}

func newConn(ws *websocket.Conn) *Conn {
	ws.SetReadLimit(maxMessage)
	// The stream lives until Close, not until a context ends.
	return &Conn{Conn: websocket.NetConn(context.Background(), ws, websocket.MessageBinary), ws: ws}
}

// closeWith ends the connection with a close code.
func (c *Conn) closeWith(code websocket.StatusCode, reason string) {
	if len(reason) > 100 { // a close reason holds at most 123 bytes
		reason = reason[:100]
	}
	_ = c.ws.Close(code, reason)
}

// StatusError is a handshake the server refused with an HTTP status.
type StatusError struct {
	Code int
	Body string
}

func (e *StatusError) Error() string { return fmt.Sprintf("tunnel refused: %d %s", e.Code, e.Body) }

// Dial opens the tunnel at url (http, https, ws or wss) and returns its byte
// stream. token, if not empty, is sent as the bearer token, in the two
// headers a service behind Cloud Run needs. hc may be nil. The headers in
// more are sent too.
func Dial(ctx context.Context, url, token string, hc *http.Client, more ...http.Header) (*Conn, error) {
	opts := &websocket.DialOptions{HTTPClient: hc, CompressionMode: websocket.CompressionDisabled, HTTPHeader: http.Header{}}
	for _, h := range more {
		maps.Copy(opts.HTTPHeader, h)
	}
	if token != "" {
		// Cloud Run checks X-Serverless-Authorization and removes it, and passes
		// Authorization on to the service untouched; with Authorization alone it
		// would strip that token's signature before the service sees it.
		opts.HTTPHeader.Set("Authorization", "Bearer "+token)
		opts.HTTPHeader.Set("X-Serverless-Authorization", "Bearer "+token)
	}
	ws, resp, err := websocket.Dial(ctx, url, opts)
	if err != nil {
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			// websocket.Dial closes the network response and returns at most
			// 1024 buffered bytes of its body on failure.
			var body []byte
			if resp.Body != nil {
				body, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<10))
			}
			return nil, &StatusError{Code: resp.StatusCode, Body: strings.TrimSpace(string(body))}
		}
		return nil, err
	}
	return newConn(ws), nil
}

// TrustOnly is an HTTP client for Dial that verifies the server against the
// CA certificates in caPEM and nothing else, such as the SSH gateway's CA
// that GenerateTunnelTicket gives. With an empty caPEM it is nil: the
// system's roots.
func TrustOnly(caPEM string) (*http.Client, error) {
	if caPEM == "" {
		return nil, nil
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(caPEM)) {
		return nil, errors.New("tunnel: the CA certificates are not PEM")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	return &http.Client{Transport: tr}, nil
}

// Accept upgrades the request and returns the tunnel's byte stream. On an
// error it has already answered the request.
func Accept(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	// A server's read and write timeouts are for requests, not for a stream.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})
	// Callers are programs holding a bearer token, not browsers: no origin to check.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return nil, err
	}
	return newConn(ws), nil
}

// Relay copies both ways between a tunnel's client and the stream behind it
// until one side ends, then closes both. The client gets close code 1000 when
// either side ended cleanly, 1011 when upstream failed, 1008 when ctx ended
// with the cause ErrRevoked and 1001 when it ended otherwise (the server is
// shutting down).
func Relay(ctx context.Context, client *Conn, upstream net.Conn) {
	pings, stopPings := context.WithCancel(ctx)
	var workers sync.WaitGroup
	workers.Go(func() { client.ping(pings, pingEvery) })
	done := make(chan error, 2)
	workers.Go(func() {
		_, _ = io.Copy(upstream, client)
		done <- nil
	})
	workers.Go(func() {
		_, err := io.Copy(client, upstream)
		// The other copy closing upstream is not an upstream failure.
		if errors.Is(err, net.ErrClosed) {
			err = nil
		}
		done <- err
	})
	select {
	case <-ctx.Done():
		if errors.Is(context.Cause(ctx), ErrRevoked) {
			client.closeWith(websocket.StatusPolicyViolation, "access revoked")
		} else {
			client.closeWith(websocket.StatusGoingAway, "shutting down")
		}
	case err := <-done:
		if err != nil {
			client.closeWith(websocket.StatusInternalError, "upstream: "+err.Error())
		} else {
			// Not left to Close below: that cancels the read in flight first,
			// which can drop the connection before the close frame is sent.
			client.closeWith(websocket.StatusNormalClosure, "")
		}
	}
	_ = client.Close()
	_ = upstream.Close()
	stopPings()
	workers.Wait()
}

// ping pings the other side every interval until ctx ends.
func (c *Conn) ping(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		wait, cancel := context.WithTimeout(ctx, pingWait)
		_ = c.ws.Ping(wait)
		cancel()
	}
}
