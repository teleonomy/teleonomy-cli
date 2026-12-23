package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// approvalWait is long enough for a person to sign up and give a card first.
const approvalWait = 30 * time.Minute

func random() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// login signs in through the browser and stores a login token. The login
// code is useless without this process's PKCE verifier, so an approval
// alone, phished or not, does not complete someone else's login.
func (c *cli) login(noBrowser bool) error {
	api := c.apiURL()
	verifier, state := random(), random()
	sum := sha256.Sum256([]byte(verifier))
	host, _ := os.Hostname()
	q := url.Values{
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
		"cli_state":      {state},
		"host":           {cmp.Or(host, "unknown")},
	}
	noBrowser = noBrowser || !c.hasBrowser()

	var code string
	var err error
	if noBrowser {
		fmt.Fprintf(c.errw, "Open this address in a browser, sign in and approve:\n\n  %s/login/cli?%s\n\nThen type the code it shows: ", api, q.Encode())
		line, err := bufio.NewReader(c.in).ReadString('\n')
		if err != nil && line == "" {
			return fmt.Errorf("reading the code: %w: nobody can type it here; run teleonomy login --no-browser where its input stays open, such as a terminal", err)
		}
		code = strings.TrimSpace(line)
	} else {
		if code, err = c.loopback(api, q, state); err != nil {
			return err
		}
	}

	b, err := c.send("", "POST", "/v1/loginCodes:exchangeLoginCode", map[string]string{"code": code, "codeVerifier": verifier})
	if err != nil {
		return err
	}
	var tok struct {
		Secret     string    `json:"secret"`
		ExpireTime time.Time `json:"expireTime"`
	}
	if err := json.Unmarshal(b, &tok); err != nil {
		return err
	}
	where, err := c.creds.set(api, tok.Secret)
	if err != nil {
		return err
	}
	var who caller
	if b, err = c.send(tok.Secret, "GET", "/v1/me", nil); err == nil && json.Unmarshal(b, &who) == nil && who.User != "" {
		fmt.Fprintf(c.errw, "Signed in as %s. The login token is in %s and expires on %s.\n",
			cmp.Or(who.Email, who.User), where, day(tok.ExpireTime))
	}
	return nil
}

// loopback opens the browser and waits for the login page to redirect to
// 127.0.0.1 with the code.
func (c *cli) loopback(api string, q url.Values, state string) (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	q.Set("port", strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	got := make(chan string, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" || r.URL.Query().Get("state") != state {
			http.Error(w, "This is not the login this terminal started.", http.StatusBadRequest)
			return
		}
		// The tab ends on the API's page, which still loads after this CLI exits.
		http.Redirect(w, r, api+"/login/cli/done", http.StatusSeeOther)
		select {
		case got <- r.URL.Query().Get("code"):
		default:
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		// Shutdown, unlike Close, lets the redirect reach the browser first. A
		// browser keeps spare connections open, so it would wait to the end.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()

	u := api + "/login/cli?" + q.Encode()
	fmt.Fprintf(c.errw, "Opening the browser to sign in. If it does not open, go to:\n\n  %s\n\nIf this command is stopped before you finish there, run it again.\n", u)
	openBrowser(u)
	select {
	case code := <-got:
		return code, nil
	case <-time.After(approvalWait):
		return "", errors.New("no approval from the browser in time; run the command again")
	}
}

// hasBrowser tells whether this computer can show the person a page.
func (c *cli) hasBrowser() bool {
	return c.getenv("SSH_CONNECTION") == "" &&
		(runtime.GOOS != "linux" || c.getenv("DISPLAY") != "" || c.getenv("WAYLAND_DISPLAY") != "")
}

// openBrowser is a variable so tests can play the browser.
var openBrowser = func(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u) //nolint:gosec // G204: no shell runs the URL
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u) //nolint:gosec // G204: no shell runs the URL
	default:
		cmd = exec.Command("xdg-open", u) //nolint:gosec // G204: no shell runs the URL
	}
	// The URL is also printed, so a browser that does not open is not an error.
	_ = cmd.Start()
}

func (c *cli) logout() error {
	api := c.apiURL()
	tok, _, err := c.creds.get(api)
	if err != nil {
		return err
	}
	if tok == "" {
		fmt.Fprintln(c.errw, "Not signed in.")
		return nil
	}
	// An expired or already revoked token is fine: it is deleted either way.
	var e *apiError
	if _, err := c.send(tok, "POST", "/v1/me:signOut", nil); err != nil && (!errors.As(err, &e) || e.status != http.StatusUnauthorized) {
		return err
	}
	if err := c.creds.delete(api); err != nil {
		return err
	}
	fmt.Fprintln(c.errw, "Signed out.")
	return nil
}

func (c *cli) status() error {
	api := c.apiURL()
	_, source, err := c.token()
	if err != nil {
		return err
	}
	b, err := c.call("GET", "/v1/me", nil)
	if err != nil {
		return err
	}
	var m caller
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	who := cmp.Or(m.Email, m.User) + " (" + m.User + ")"
	tokenProject := last(m.Project)
	if m.Token != "" {
		who = "service token " + last(m.Token)
	}
	projectSource := "the service token"
	if m.User == "" && m.Token == "" {
		who, projectSource = agentCredential, "the agent"
	}
	org, orgFrom, err := c.resolveOrg()
	if err != nil {
		org, orgFrom = "none", err.Error()
	}
	project, projectFrom := "none", ""
	for _, s := range []struct{ v, from string }{
		{c.project, "--project"}, {c.getenv("TELEONOMY_PROJECT"), "TELEONOMY_PROJECT"},
		{c.set.Project, "the settings"}, {tokenProject, projectSource},
	} {
		if s.v != "" {
			project, projectFrom = s.v, s.from
			break
		}
	}
	if c.format == "json" {
		out, _ := json.MarshalIndent(map[string]any{
			"api_url": api, "credential": source, "me": json.RawMessage(b),
			"organization": org, "organization_from": orgFrom, "project": project, "project_from": projectFrom,
		}, "", "  ")
		fmt.Fprintln(c.out, string(out))
		return nil
	}
	return c.show(nil, []string{"API", api}, [][]string{
		{"Credential", source},
		{"Acting as", who},
		{"Organization", strings.TrimSpace(org + "  " + paren(orgFrom))},
		{"Project", strings.TrimSpace(project + "  " + paren(projectFrom))},
	})
}

func paren(s string) string {
	if s == "" {
		return ""
	}
	return "(" + s + ")"
}
