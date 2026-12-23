package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// A machine may open a sign-in here, with the port it returns to, and nothing else.
func TestOpenSignIn(t *testing.T) {
	var opened, forwarded string
	browser := openBrowser
	openBrowser = func(u string) { opened = u }
	t.Cleanup(func() { openBrowser = browser })
	busy := false
	h := openSignIn(func(port string) error {
		forwarded = port
		if busy {
			return errors.New("in use")
		}
		return nil
	})
	for _, c := range []struct {
		url, port string
		busy      bool
		status    int
	}{
		{url: "https://claude.com/cai/oauth/authorize?redirect_uri=http%3A%2F%2Flocalhost%3A44701%2Fcallback&state=s", port: "44701", status: 200},
		{url: "https://auth.openai.com/oauth/authorize?redirect_uri=http%3A%2F%2F127.0.0.1%3A1455%2Fauth%2Fcallback", port: "1455", status: 200},
		{url: "https://github.com/login/device", status: 200},
		{url: "https://claude.ai/oauth?redirect_uri=http%3A%2F%2Flocalhost%3A1455%2F", port: "1455", busy: true, status: 409},
		{url: "https://claude.ai.example.com/", status: 403},
		{url: "https://example.com/?redirect_uri=http%3A%2F%2Flocalhost%3A1%2F", status: 403},
		{url: "http://claude.ai/", status: 403},
		{url: "file:///etc/passwd", status: 403},
		{url: "-a Calculator", status: 403},
	} {
		opened, forwarded, busy = "", "", c.busy
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(c.url)))
		if want := map[bool]string{true: c.url}[c.status == 200]; w.Code != c.status || opened != want || forwarded != c.port {
			t.Errorf("%s: %d, opened %q, forwarded %q", c.url, w.Code, opened, forwarded)
		}
	}
}

// After a cut, a person's session asks for the terminal of the one before it.
// A command, and a session into a pipe, run as they are.
func TestSessionTakesTheOneBefore(t *testing.T) {
	tty := true
	c := &cli{isTerminal: func(io.Writer) bool { return tty }, getenv: func(string) string { return "" }}
	_, first, stop := c.session(nil, "box", "", "")
	stop()
	args, second, stop := c.session(nil, "box", first, "")
	stop()
	script := args[len(args)-1]
	for _, want := range []string{"\nn= k=", "#{==:#{@teleonomy-conn}," + first + "}", "@teleonomy-conn " + second + "\n", "t attach -t \"=$n\""} {
		if !strings.Contains(script, want) {
			t.Errorf("the session lacks %q: %s", want, script)
		}
	}
	if strings.Contains(script, "%!") {
		t.Errorf("the session is not filled in: %s", script)
	}
	tty = false
	if args, name, _ := c.session(nil, "box", "", ""); name != "" || !slices.Equal(args, []string{"box"}) {
		t.Errorf("into a pipe: %q", args)
	}
	tty, c.after = true, []string{"ls"}
	if args, name, _ := c.session(nil, "box", "", ""); name != "" || !slices.Equal(args, []string{"box", "ls"}) {
		t.Errorf("with a command: %q", args)
	}
}

// A session that names a terminal joins it, whatever connection came before.
func TestSessionJoinsTheTerminalNamed(t *testing.T) {
	c := &cli{isTerminal: func(io.Writer) bool { return true }, getenv: func(string) string { return "" }}
	args, name, stop := c.session(nil, "box", "", "build")
	stop()
	script := args[len(args)-1]
	if !strings.Contains(script, "\nn=build k=") || !strings.Contains(script, "/tmp/teleonomy-"+name+".sock") || strings.Contains(script, "%!") {
		t.Errorf("the session does not join build: %s", script)
	}
}

// A machine gets the picture on the clipboard here, or is told there is none.
func TestSendPicture(t *testing.T) {
	clipboard := clipboardPNG
	t.Cleanup(func() { clipboardPNG = clipboard })
	for _, c := range []struct {
		picture string
		err     error
		status  int
	}{{"png", nil, 200}, {"", errors.New("no picture"), 404}} {
		clipboardPNG = func() ([]byte, error) { return []byte(c.picture), c.err }
		w := httptest.NewRecorder()
		sendPicture(w, httptest.NewRequest(http.MethodGet, "/picture", nil))
		if w.Code != c.status || (c.err == nil && w.Body.String() != c.picture) {
			t.Errorf("%q: %d %q", c.picture, w.Code, w.Body)
		}
	}
}
