package main

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/tink-crypto/tink-go/v2/hybrid"
	"github.com/tink-crypto/tink-go/v2/keyset"
	"golang.org/x/term"
)

// Connections live in Identity; the control API passes their routes through. Their JSON is the
// protos' JSON, in lowerCamelCase.

type connection struct {
	Name              string     `json:"name"`
	Provider          string     `json:"provider"`
	Auth              string     `json:"auth"`
	DisplayName       string     `json:"displayName"`
	Route             string     `json:"route"`
	CredentialVersion string     `json:"version"` // an int64, which proto JSON writes as a string
	CreateTime        time.Time  `json:"createTime"`
	DisconnectTime    *time.Time `json:"disconnectTime"`
}

func (c connection) id() string { return c.Name[strings.LastIndex(c.Name, "/")+1:] }

func (c connection) row() []string {
	disconnected := ""
	if c.DisconnectTime != nil {
		disconnected = day(*c.DisconnectTime)
	}
	return []string{c.id(), c.Provider, c.Auth, c.DisplayName, strings.ToLower(strings.TrimPrefix(cmp.Or(c.Route, "ROUTE_DEFAULT"), "ROUTE_")), cmp.Or(c.CredentialVersion, "0"), day(c.CreateTime), disconnected}
}

var connectionHeader = []string{"ID", "PROVIDER", "AUTH", "NAME", "ROUTE", "VERSION", "CREATED", "DISCONNECTED"}

// connPath is the path of a Connection of the project, or of the
// project's Connections with id "".
func (c *cli) connPath(id string) (string, error) {
	project, err := c.projectPath()
	if err != nil {
		return "", err
	}
	p := project + "/credentials"
	if id != "" {
		p += "/" + url.PathEscape(id)
	}
	return p, nil
}

func (c *cli) showConnection(b []byte) error {
	var conn connection
	if err := json.Unmarshal(b, &conn); err != nil {
		return err
	}
	return c.show(b, connectionHeader, [][]string{conn.row()})
}

// service is an outside provider as GET /v1/providers lists it.
type service struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"displayName"`
	APIs        []string `json:"apis"`
	AuthMethods []struct {
		Auth           string `json:"auth"`
		CredentialType string `json:"credentialType"`
		SecretLabel    string `json:"secretLabel"`
		SecretFields   []struct {
			Key   string `json:"key"`
			Label string `json:"label"`
		} `json:"secretFields"`
		Variables []struct {
			Key      string `json:"key"`
			Label    string `json:"label"`
			Example  string `json:"example"`
			Required bool   `json:"required"`
		} `json:"variables"`
	} `json:"authMethods"`
}

// services are those whose name contains query, and the answers as they came.
func (c *cli) services(query string) ([]service, []json.RawMessage, error) {
	var all []service
	raw := []json.RawMessage{}
	for token := ""; ; {
		q := url.Values{"pageSize": {"1000"}}
		if query != "" {
			q.Set("filter", query)
		}
		if token != "" {
			q.Set("pageToken", token)
		}
		b, err := c.call("GET", "/v1/providers?"+q.Encode(), nil)
		if err != nil {
			return nil, nil, err
		}
		var page struct {
			Providers     []json.RawMessage `json:"providers"`
			NextPageToken string            `json:"nextPageToken"`
		}
		if err := json.Unmarshal(b, &page); err != nil {
			return nil, nil, err
		}
		for _, r := range page.Providers {
			var s service
			if err := json.Unmarshal(r, &s); err != nil {
				return nil, nil, err
			}
			all, raw = append(all, s), append(raw, r)
		}
		if token = page.NextPageToken; token == "" {
			return all, raw, nil
		}
	}
}

// service is the one with the name.
func (c *cli) service(name string) (service, error) {
	all, _, err := c.services(name)
	if err != nil {
		return service{}, err
	}
	for _, s := range all {
		if s.Name == name {
			return s, nil
		}
	}
	return service{}, usagef("there is no provider %s: see teleonomy providers list", name)
}

// servicesList has a row for each way to authenticate to each service.
func (c *cli) servicesList(a []string) error {
	query := ""
	if len(a) > 0 {
		query = a[0]
	}
	all, raw, err := c.services(query)
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, s := range all {
		for _, m := range s.AuthMethods {
			var secret, variables []string
			for _, f := range m.SecretFields {
				secret = append(secret, f.Label)
			}
			if len(secret) == 0 {
				secret = []string{m.SecretLabel}
			}
			if m.CredentialType == "CREDENTIAL_TYPE_OAUTH" {
				secret = []string{"(sign-in in the browser)"}
			}
			for _, v := range m.Variables {
				name := v.Key
				if !v.Required {
					name = "[" + name + "]"
				}
				variables = append(variables, name)
			}
			rows = append(rows, []string{s.Name, m.Auth, s.DisplayName, strings.Join(secret, " + "), strings.Join(variables, ", "), strings.Join(s.APIs, ", ")})
		}
	}
	b, _ := json.Marshal(map[string]any{"providers": raw})
	return c.show(b, []string{"PROVIDER", "AUTH", "NAME", "SECRET", "VARIABLES", "APIS"}, rows)
}

type connectionArgs struct {
	auth, name, baseURL, header, prefix, route string
	vars                                       listFlag
}

func (a *connectionArgs) flags(fs *flag.FlagSet) {
	fs.StringVar(&a.auth, "auth", "", "")
	fs.StringVar(&a.name, "name", "", "")
	fs.Var(&a.vars, "var", "")
	fs.StringVar(&a.baseURL, "base-url", "", "")
	fs.StringVar(&a.header, "header", "", "")
	fs.StringVar(&a.prefix, "prefix", "", "")
	fs.StringVar(&a.route, "route", "default", "")
}

// routes are the routes as the CLI names them.
var routes = map[string]string{"default": "ROUTE_UNSPECIFIED", "direct": "ROUTE_DIRECT", "broker": "ROUTE_BROKER"}

// connectionsRoute changes which way a Connection's requests go.
func (c *cli) connectionsRoute(a []string) error {
	route, ok := routes[a[1]]
	if !ok {
		return usagef("a route is default, direct or broker, not %s", a[1])
	}
	p, err := c.connPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("PATCH", p+"?updateMask=route", map[string]any{"route": route})
	if err != nil {
		return err
	}
	return c.showConnection(b)
}

func (c *cli) connectionsCreate(name string, a connectionArgs) error {
	p, err := c.connPath("")
	if err != nil {
		return err
	}
	if a.auth == "" {
		s, err := c.service(name)
		if err != nil {
			return err
		}
		var auths []string
		for _, m := range s.AuthMethods {
			auths = append(auths, m.Auth)
		}
		if len(auths) != 1 {
			return usagef("%s has more than one way to authenticate: pass --auth %s", name, strings.Join(auths, "|"))
		}
		a.auth = auths[0]
	}
	route, ok := routes[a.route]
	if !ok {
		return usagef("--route is default, direct or broker, not %s", a.route)
	}
	body := map[string]any{"provider": name, "auth": a.auth, "route": route}
	if a.name != "" {
		body["displayName"] = a.name
	}
	if len(a.vars) > 0 {
		vars := map[string]string{}
		for _, v := range a.vars {
			key, value, ok := strings.Cut(v, "=")
			if !ok {
				return usagef("--var is KEY=VALUE, such as --var shop=acme")
			}
			vars[key] = value
		}
		body["variables"] = vars
	}
	if a.baseURL != "" {
		body["destination"] = map[string]string{"baseUri": a.baseURL, "credentialHeader": a.header, "credentialPrefix": a.prefix}
	} else if a.header != "" || a.prefix != "" {
		return usagef("--header and --prefix go with --base-url, for the provider custom")
	}
	b, err := c.call("POST", p, body)
	if err != nil {
		return err
	}
	return c.showConnection(b)
}

func (c *cli) connectionsList([]string) error {
	p, err := c.connPath("")
	if err != nil {
		return err
	}
	var all []connection
	raw := []json.RawMessage{}
	token := ""
	for {
		q := url.Values{"pageSize": {"1000"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		b, err := c.call("GET", p+"?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		var page struct {
			Credentials   []json.RawMessage `json:"credentials"`
			NextPageToken string            `json:"nextPageToken"`
		}
		if err := json.Unmarshal(b, &page); err != nil {
			return err
		}
		for _, r := range page.Credentials {
			var conn connection
			if err := json.Unmarshal(r, &conn); err != nil {
				return err
			}
			all, raw = append(all, conn), append(raw, r)
		}
		if token = page.NextPageToken; token == "" {
			break
		}
	}
	rows := [][]string{}
	for _, conn := range all {
		rows = append(rows, conn.row())
	}
	b, _ := json.Marshal(map[string]any{"credentials": raw})
	return c.show(b, connectionHeader, rows)
}

func (c *cli) connectionsGet(a []string) error {
	p, err := c.connPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("GET", p, nil)
	if err != nil {
		return err
	}
	return c.showConnection(b)
}

func (c *cli) connectionsDisconnect(a []string) error {
	p, err := c.connPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("POST", p+":disconnect", map[string]any{})
	if err != nil {
		return err
	}
	return c.showConnection(b)
}

type credentialVersion struct {
	Name        string     `json:"name"`
	State       string     `json:"state"`
	CreateTime  time.Time  `json:"createTime"`
	DisableTime *time.Time `json:"disableTime"`
}

func (v credentialVersion) row() []string {
	disabled := ""
	if v.DisableTime != nil {
		disabled = day(*v.DisableTime)
	}
	return []string{v.Name[strings.LastIndex(v.Name, "/")+1:], strings.TrimPrefix(v.State, "STATE_"), day(v.CreateTime), disabled}
}

var versionHeader = []string{"VERSION", "STATE", "CREATED", "DISABLED"}

func (c *cli) connectionsVersions(a []string) error {
	p, err := c.connPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("GET", p+"/versions", nil)
	if err != nil {
		return err
	}
	var out struct {
		Versions []credentialVersion `json:"versions"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return err
	}
	rows := [][]string{}
	for _, v := range out.Versions {
		rows = append(rows, v.row())
	}
	return c.show(b, versionHeader, rows)
}

func versionArg(s string) (int64, error) {
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 1 {
		return 0, usagef("a version is a number from 1, such as 2")
	}
	return v, nil
}

func (c *cli) connectionsUse(a []string) error {
	v, err := versionArg(a[1])
	if err != nil {
		return err
	}
	p, err := c.connPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("POST", p+":useVersion", map[string]any{"version": v})
	if err != nil {
		return err
	}
	return c.showConnection(b)
}

func (c *cli) connectionsDisable(a []string) error {
	v, err := versionArg(a[1])
	if err != nil {
		return err
	}
	p, err := c.connPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("POST", p+"/versions/"+strconv.FormatInt(v, 10)+":disable", map[string]any{})
	if err != nil {
		return err
	}
	var cv credentialVersion
	if err := json.Unmarshal(b, &cv); err != nil {
		return err
	}
	return c.show(b, versionHeader, [][]string{cv.row()})
}

// maxSecret is Broker's limit on a credential.
const maxSecret = 64 << 10

// readSecret reads the secret from a pipe or file on stdin, or asks for it
// without echo on a terminal. It is never an argument, which other users of
// the computer could read in the process list.
func (c *cli) readSecret() ([]byte, error) { return c.readSecretAs("Secret") }

func (c *cli) readSecretAs(label string) ([]byte, error) {
	if f, ok := c.terminal(); ok {
		fmt.Fprint(c.errw, label+" (not shown): ")
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(c.errw)
		return b, err
	}
	b, err := io.ReadAll(io.LimitReader(c.in, maxSecret+3))
	if err != nil {
		return nil, err
	}
	// echo and most editors end the input with a line break that is not part of an API key.
	b = bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\n")), []byte("\r"))
	return b, nil
}

func (c *cli) terminal() (*os.File, bool) {
	f, ok := c.in.(*os.File)
	return f, ok && term.IsTerminal(int(f.Fd()))
}

// readCredential reads the credential that the Connection's service takes. A
// terminal is asked for each value of one that has several; a pipe gives
// them as a JSON object, which Broker checks.
func (c *cli) readCredential(conn connection) ([]byte, error) {
	if _, ok := c.terminal(); !ok {
		return c.readSecret()
	}
	s, err := c.service(conn.Provider)
	if err != nil {
		return nil, err
	}
	for _, m := range s.AuthMethods {
		if m.Auth != conn.Auth {
			continue
		}
		if len(m.SecretFields) == 0 {
			return c.readSecretAs(cmp.Or(m.SecretLabel, "Secret"))
		}
		values := map[string]string{}
		for _, f := range m.SecretFields {
			b, err := c.readSecretAs(f.Label)
			if err != nil {
				return nil, err
			}
			values[f.Key] = string(b)
		}
		return json.Marshal(values)
	}
	return c.readSecret()
}

// encrypt seals secret with Broker's public key (GET /v1/encryptionKey,
// Tink hybrid HPKE), bound to the resource name it is for as the context
// info, clears secret, and returns the ciphertext in base64.
func (c *cli) encrypt(secret []byte, resource string) (string, error) {
	defer clear(secret)
	b, err := c.call("GET", "/v1/encryptionKey", nil)
	if err != nil {
		return "", err
	}
	var key struct {
		PublicKeyset string `json:"publicKeyset"`
	}
	if err := json.Unmarshal(b, &key); err != nil {
		return "", err
	}
	h, err := keyset.ReadWithNoSecrets(keyset.NewJSONReader(strings.NewReader(key.PublicKeyset)))
	if err != nil {
		return "", fmt.Errorf("the API's encryption key: %w", err)
	}
	enc, err := hybrid.NewHybridEncrypt(h)
	if err != nil {
		return "", fmt.Errorf("the API's encryption key: %w", err)
	}
	ct, err := enc.Encrypt(secret, []byte(resource))
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(ct), nil
}

// connectionsSetSecret encrypts the secret here, with Broker's public key,
// so that the control API and anything between see only ciphertext. The
// Connection's resource name is the context info: the ciphertext opens
// only for this Connection.
func (c *cli) connectionsSetSecret(a []string) error {
	p, err := c.connPath(a[0])
	if err != nil {
		return err
	}
	// Check the Connection first, so a typo does not cost typing the secret.
	b, err := c.call("GET", p, nil)
	if err != nil {
		return err
	}
	var conn connection
	if err := json.Unmarshal(b, &conn); err != nil {
		return err
	}
	secret, err := c.readCredential(conn)
	if err != nil {
		return err
	}
	if len(secret) == 0 || len(secret) > maxSecret {
		return usagef("the secret is 1 byte to 64 KiB, read from stdin")
	}
	ct, err := c.encrypt(secret, conn.Name)
	if err != nil {
		return err
	}
	b, err = c.call("POST", p+":addVersion", map[string]string{
		"encryptedSecret": ct,
	})
	if err != nil {
		return err
	}
	var cv credentialVersion
	if err := json.Unmarshal(b, &cv); err != nil {
		return err
	}
	return c.show(b, versionHeader, [][]string{cv.row()})
}

// oauthWait is how long connections oauth waits for the browser; Broker's
// flows last ten minutes.
var oauthWait, oauthPoll = 10 * time.Minute, 2 * time.Second

// connectionsOAuth opens the connect page and waits until the Connection
// uses a new version. The flow itself runs in the browser, which holds the
// session that started it.
func (c *cli) connectionsOAuth(a []string) error {
	p, err := c.connPath(a[0])
	if err != nil {
		return err
	}
	var before connection
	if err := c.get(p, &before); err != nil {
		return err
	}
	api := c.apiURL()
	project := strings.Split(before.Name, "/")[1] // projects/p/credentials/c
	u := api + "/connect/" + url.PathEscape(project) + "/" + url.PathEscape(before.id())
	fmt.Fprintf(c.errw, "Open this page to connect %s, if it does not open by itself:\n  %s\n", before.id(), u)
	openBrowser(u)
	deadline := time.Now().Add(oauthWait)
	for time.Now().Before(deadline) {
		time.Sleep(oauthPoll)
		b, err := c.call("GET", p, nil)
		if err != nil {
			return err
		}
		var now connection
		if err := json.Unmarshal(b, &now); err != nil {
			return err
		}
		if now.CredentialVersion != before.CredentialVersion {
			return c.show(b, connectionHeader, [][]string{now.row()})
		}
	}
	return errors.New("the credential did not change within 10 minutes; run teleonomy credentials oauth again")
}
