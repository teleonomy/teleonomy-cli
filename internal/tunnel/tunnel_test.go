package tunnel

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// server relays each tunnel to upstream(), behind a server whose request
// timeouts are far shorter than the streams in the tests.
func server(ctx context.Context, t *testing.T, upstream func() (net.Conn, error)) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		up, err := upstream()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		c, err := Accept(w, r)
		if err != nil {
			return
		}
		Relay(ctx, c, up)
	}))
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = 100*time.Millisecond, 100*time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestTunnel(t *testing.T) {
	echo := func() (net.Conn, error) {
		a, b := net.Pipe()
		go func() { _, _ = io.Copy(b, b) }()
		return a, nil
	}

	t.Run("bytes pass both ways, past the server's request timeouts", func(t *testing.T) {
		c, err := Dial(t.Context(), server(t.Context(), t, echo), "secret", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		time.Sleep(300 * time.Millisecond)
		sent := make([]byte, 300<<10) // several messages
		_, _ = rand.Read(sent)
		go func() { _, _ = c.Write(sent) }()
		got := make([]byte, len(sent))
		if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, sent) {
			t.Fatalf("echo differs or failed: %v", err)
		}
	})

	t.Run("a refused handshake is a StatusError", func(t *testing.T) {
		_, err := Dial(t.Context(), server(t.Context(), t, echo), "wrong", nil)
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusUnauthorized || se.Body != "no" {
			t.Fatalf("err = %v", err)
		}
		_, err = Dial(t.Context(), server(t.Context(), t, func() (net.Conn, error) { return nil, errors.New("guest down") }), "secret", nil)
		if !errors.As(err, &se) || se.Code != http.StatusBadGateway {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a quiet tunnel is pinged", func(t *testing.T) {
		defer func(d time.Duration) { pingEvery = d }(pingEvery)
		pingEvery = 50 * time.Millisecond
		pinged := make(chan struct{}, 10)
		ws, _, err := websocket.Dial(t.Context(), server(t.Context(), t, echo), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer secret"}},
			OnPingReceived: func(context.Context, []byte) bool {
				pinged <- struct{}{}
				return true
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ws.CloseNow() }()
		go func() { _, _, _ = ws.Read(t.Context()) }() // pings are seen while reading
		for range 2 {
			select {
			case <-pinged:
			case <-time.After(5 * time.Second):
				t.Fatal("no ping")
			}
		}
	})

	// closeCode is what the client is told when the tunnel ends.
	closeCode := func(t *testing.T, c *Conn) websocket.StatusCode {
		t.Helper()
		_, _, err := c.ws.Read(t.Context())
		return websocket.CloseStatus(err)
	}

	t.Run("upstream closing ends the tunnel with 1000", func(t *testing.T) {
		c, err := Dial(t.Context(), server(t.Context(), t, func() (net.Conn, error) {
			a, b := net.Pipe()
			go func() { time.Sleep(50 * time.Millisecond); _ = b.Close() }()
			return a, nil
		}), "secret", nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := closeCode(t, c); got != websocket.StatusNormalClosure {
			t.Fatalf("close code = %d", got)
		}
	})

	t.Run("upstream failing ends the tunnel with 1011", func(t *testing.T) {
		c, err := Dial(t.Context(), server(t.Context(), t, func() (net.Conn, error) { return failing{}, nil }), "secret", nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := closeCode(t, c); got != websocket.StatusInternalError {
			t.Fatalf("close code = %d", got)
		}
	})

	t.Run("the server shutting down ends the tunnel with 1001", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		c, err := Dial(t.Context(), server(ctx, t, echo), "secret", nil)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		if got := closeCode(t, c); got != websocket.StatusGoingAway {
			t.Fatalf("close code = %d", got)
		}
	})
}

// failing is an upstream whose reads fail, as when a machine's pod is gone.
type failing struct{ net.Conn }

func (failing) Read([]byte) (int, error)    { return 0, errors.New("connection reset") }
func (failing) Write(p []byte) (int, error) { return len(p), nil }
func (failing) Close() error                { return nil }
