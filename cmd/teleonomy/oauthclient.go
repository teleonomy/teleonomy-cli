package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// The OAuth client a user registered with an external app for a Connection. Broker keeps it;
// its secret is encrypted here, as set-secret encrypts a credential.

// maxClientID and maxClientSecret are Broker's limits.
const maxClientID, maxClientSecret = 512, 4 << 10

// listFlag is a flag that may be given more than once.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

type oauthClientArgs struct {
	clientID, secretFile                         string
	public                                       bool
	issuer, authorizationEndpoint, tokenEndpoint string
	revocationEndpoint, authMethod               string
	scopes, params                               listFlag
}

func (o *oauthClientArgs) flags(fs *flag.FlagSet) {
	fs.StringVar(&o.clientID, "client-id", "", "")
	fs.StringVar(&o.secretFile, "client-secret-file", "", "")
	fs.BoolVar(&o.public, "public", false, "")
	fs.StringVar(&o.issuer, "issuer", "", "")
	fs.StringVar(&o.authorizationEndpoint, "authorization-endpoint", "", "")
	fs.StringVar(&o.tokenEndpoint, "token-endpoint", "", "")
	fs.StringVar(&o.revocationEndpoint, "revocation-endpoint", "", "")
	fs.StringVar(&o.authMethod, "auth-method", "", "")
	fs.Var(&o.scopes, "scope", "")
	fs.Var(&o.params, "param", "")
}

// provider is the OauthProvider to send, or nil to use the service's.
func (o *oauthClientArgs) provider() (map[string]any, error) {
	endpoints := o.authorizationEndpoint != "" || o.tokenEndpoint != "" || o.revocationEndpoint != ""
	switch {
	case o.issuer != "" && endpoints:
		return nil, usagef("give --issuer or the endpoints, not both")
	case endpoints && (o.authorizationEndpoint == "" || o.tokenEndpoint == ""):
		return nil, usagef("--authorization-endpoint and --token-endpoint go together")
	case o.public && o.authMethod != "":
		return nil, usagef("a --public client sends no secret, so it has no --auth-method")
	case o.authMethod != "" && o.authMethod != "client_secret_basic" && o.authMethod != "client_secret_post":
		return nil, usagef("--auth-method is client_secret_basic or client_secret_post")
	}
	p := map[string]any{}
	set := func(k, v string) {
		if v != "" {
			p[k] = v
		}
	}
	set("issuer", o.issuer)
	set("authorizationEndpoint", o.authorizationEndpoint)
	set("tokenEndpoint", o.tokenEndpoint)
	set("revocationEndpoint", o.revocationEndpoint)
	set("tokenEndpointAuthMethod", o.authMethod)
	if len(o.scopes) > 0 {
		p["scopes"] = []string(o.scopes)
	}
	if len(o.params) > 0 {
		params := map[string]string{}
		for _, kv := range o.params {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return nil, usagef("--param is key=value, such as access_type=offline")
			}
			params[k] = v
		}
		p["authorizationParams"] = params
	}
	if len(p) == 0 {
		return nil, nil
	}
	return p, nil
}

type oauthClient struct {
	ClientID string `json:"clientId"`
	Provider *struct {
		Issuer                string `json:"issuer"`
		AuthorizationEndpoint string `json:"authorizationEndpoint"`
	} `json:"provider"`
	RedirectURI     string `json:"redirectUri"`
	HasClientSecret bool   `json:"hasClientSecret"`
}

func (c *cli) showOAuthClient(b []byte) error {
	var oc oauthClient
	if err := json.Unmarshal(b, &oc); err != nil {
		return err
	}
	server := "(the provider's)"
	if oc.Provider != nil && (oc.Provider.Issuer != "" || oc.Provider.AuthorizationEndpoint != "") {
		server = oc.Provider.Issuer
		if server == "" {
			server = oc.Provider.AuthorizationEndpoint
		}
	}
	return c.show(b, []string{"CLIENT ID", "AUTHORIZATION SERVER", "SECRET", "REDIRECT URI"},
		[][]string{{oc.ClientID, server, strconv.FormatBool(oc.HasClientSecret), oc.RedirectURI}})
}

// oauthClientSet registers the client, replacing the one before. The
// secret is read from a file or stdin, never from an argument, and is
// encrypted here with Broker's public key, bound to the oauthClient's
// resource name: the control API sees only ciphertext.
func (c *cli) oauthClientSet(conn string, o oauthClientArgs) error {
	if o.clientID == "" || len(o.clientID) > maxClientID {
		return usagef("--client-id is required, up to 512 bytes")
	}
	if o.public && o.secretFile != "" {
		return usagef("give --client-secret-file or --public, not both")
	}
	provider, err := o.provider()
	if err != nil {
		return err
	}
	p, err := c.connPath(conn)
	if err != nil {
		return err
	}
	// Check the Connection first, so a typo does not cost typing the secret.
	var cn connection
	if err := c.get(p, &cn); err != nil {
		return err
	}
	name := cn.Name + "/oauthClient"
	body := map[string]any{"clientId": o.clientID}
	if provider != nil {
		body["provider"] = provider
	}
	if !o.public {
		secret, err := c.readClientSecret(o.secretFile)
		if err != nil {
			return err
		}
		if len(secret) == 0 || len(secret) > maxClientSecret {
			clear(secret)
			return usagef("the client secret is 1 byte to 4 KiB; for a client without one, pass --public")
		}
		ct, err := c.encrypt(secret, name)
		if err != nil {
			return err
		}
		body["encryptedClientSecret"] = ct
	}
	// All three fields, so that what is not given is cleared: no secret for
	// a public client, the service's authorization server without a provider.
	b, err := c.call("PATCH", p+"/oauthClient?updateMask=clientId,encryptedClientSecret,provider", body)
	if err != nil {
		return err
	}
	return c.showOAuthClient(b)
}

// readClientSecret reads the client secret from file, or as readSecret does
// without one.
func (c *cli) readClientSecret(file string) ([]byte, error) {
	if file == "" {
		return c.readSecret()
	}
	f, err := os.Open(file) //nolint:gosec // G304: the file the user named
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxClientSecret+3))
	if err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\n")), []byte("\r")), nil
}

// oauthClientGet shows the registered client, without its secret, and the
// redirect URI to register with the external app.
func (c *cli) oauthClientGet(a []string) error {
	p, err := c.connPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("GET", p+"/oauthClient", nil)
	if ae := (*apiError)(nil); errors.As(err, &ae) && ae.status == http.StatusNotFound {
		// None registered yet: the redirect URI is still known, since it
		// is the control API's own callback. The external app asks for it
		// before it issues the client ID.
		api := c.apiURL()
		redirect := c.callbackBase(api) + "/oauth/callback"
		raw, err := json.Marshal(map[string]any{"redirectUri": redirect})
		if err != nil {
			return err
		}
		return c.show(raw, []string{"CLIENT ID", "AUTHORIZATION SERVER", "SECRET", "REDIRECT URI"},
			[][]string{{"(none registered)", "", "", redirect}})
	}
	if err != nil {
		return err
	}
	return c.showOAuthClient(b)
}

// callbackBase is the address of the control API that takes the OAuth
// callback. Behind the website's proxy (api_url https://teleonomy.com) it is
// the API the proxy sends /connect/ to, not api.
func (c *cli) callbackBase(api string) string {
	hc := *c.http
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := hc.Head(api + "/connect/")
	if err != nil {
		return api
	}
	_ = res.Body.Close()
	u, err := res.Location()
	if err != nil || res.StatusCode/100 != 3 || u.Scheme != "https" && u.Scheme != "http" {
		return api
	}
	return u.Scheme + "://" + u.Host
}

// connectionsStatus shows whether the OAuth credential the Connection uses
// works (Broker's GetOauthStatus), and the last change Broker reported.
func (c *cli) connectionsStatus(a []string) error {
	p, err := c.connPath(a[0])
	if err != nil {
		return err
	}
	status, err := c.call("GET", p+"/oauthStatus", nil)
	if err != nil {
		return err
	}
	b, err := c.call("GET", p+"/events", nil)
	if err != nil {
		return err
	}
	var events struct {
		Events []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(b, &events); err != nil {
		return err
	}
	last := json.RawMessage("null")
	if len(events.Events) > 0 {
		last = events.Events[0]
	}
	raw, err := json.Marshal(map[string]json.RawMessage{"oauthStatus": status, "lastEvent": last})
	if err != nil {
		return err
	}
	var s struct {
		CredentialVersion string     `json:"version"`
		State             string     `json:"state"`
		FailureReason     string     `json:"failureReason"`
		RefreshTime       *time.Time `json:"refreshTime"`
	}
	if err := json.Unmarshal(status, &s); err != nil {
		return err
	}
	var e *struct {
		Type      string    `json:"type"`
		Reason    string    `json:"reason"`
		OccurTime time.Time `json:"occurTime"`
	}
	if err := json.Unmarshal(last, &e); err != nil {
		return err
	}
	refreshed, event := "", ""
	if s.RefreshTime != nil {
		refreshed = s.RefreshTime.Local().Format(time.DateTime)
	}
	if e != nil {
		event = e.OccurTime.Local().Format(time.DateTime) + " " + e.Type
		if e.Reason != "" {
			event += " (" + e.Reason + ")"
		}
	}
	return c.show(raw, []string{"VERSION", "STATE", "REASON", "REFRESHED", "LAST EVENT"}, [][]string{{
		s.CredentialVersion[strings.LastIndex(s.CredentialVersion, "/")+1:], strings.TrimPrefix(s.State, "STATE_"),
		s.FailureReason, refreshed, event,
	}})
}
