package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Functions. Their JSON is the protos' JSON.

type function struct {
	Name      string `json:"name"`
	Principal string `json:"identity"`
	State     string `json:"state"`
	Version   string `json:"version"` // an int64, which proto JSON writes as a string
	Cron      *struct {
		Schedule string `json:"schedule"`
		TimeZone string `json:"timeZone"`
	} `json:"cron"`
	Once *struct {
		RunTime time.Time `json:"runTime"`
	} `json:"once"`
	Poll *struct {
		Interval string `json:"interval"`
	} `json:"poll"`
	Webhook *struct {
		Verification struct {
			Provider         string    `json:"provider"`
			Hmac             *struct{} `json:"hmac"`
			StandardWebhooks *struct{} `json:"standardWebhooks"`
		} `json:"verification"`
		URI string `json:"uri"`
	} `json:"webhook"`
	Websocket *struct {
		Discord *struct {
			Events []string `json:"events"`
		} `json:"discord"`
	} `json:"websocket"`
	Ephemeral      bool       `json:"ephemeral"`
	ExpireTime     *time.Time `json:"expireTime"`
	NextRunTime    *time.Time `json:"nextRunTime"`
	FailureMessage string     `json:"failureMessage"`
}

func minute(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04")
}

func (f function) row() []string {
	trigger := "none"
	switch {
	case f.Cron != nil:
		trigger = "cron " + f.Cron.Schedule + " " + f.Cron.TimeZone
	case f.Once != nil:
		trigger = "once"
	case f.Poll != nil:
		trigger = "poll " + f.Poll.Interval
	case f.Webhook != nil:
		v := f.Webhook.Verification
		switch {
		case v.Provider != "":
			trigger = "webhook " + v.Provider
		case v.Hmac != nil:
			trigger = "webhook hmac"
		case v.StandardWebhooks != nil:
			trigger = "webhook " + standardWebhooks
		default:
			trigger = "webhook none"
		}
	case f.Websocket != nil:
		trigger = "websocket"
		if d := f.Websocket.Discord; d != nil {
			trigger += " discord " + strings.Join(d.Events, ",")
		}
	}
	if f.Ephemeral {
		trigger += ", ephemeral"
	}
	return []string{last(f.Name), last(f.Principal), trigger, strings.TrimPrefix(f.State, "STATE_"), f.Version, minute(f.NextRunTime), minute(f.ExpireTime)}
}

// standardWebhooks is what --webhook takes for a sender that follows the
// Standard Webhooks specification; a service is named by its own name.
const standardWebhooks = "standard-webhooks"

var functionHeader = []string{"ID", "IDENTITY", "TRIGGER", "STATE", "VERSION", "NEXT RUN", "EXPIRES"}

type run struct {
	Name      string     `json:"name"`
	Cause     string     `json:"cause"`
	State     string     `json:"state"`
	Version   string     `json:"version"`
	StartTime *time.Time `json:"startTime"`
	EndTime   *time.Time `json:"endTime"`
	Error     string     `json:"error"`
}

func (r run) row() []string {
	// The first line of what was thrown; --format json has the stack.
	failure, _, _ := strings.Cut(r.Error, "\n")
	return []string{last(r.Name), strings.TrimPrefix(r.Cause, "CAUSE_"), strings.TrimPrefix(r.State, "STATE_"), r.Version,
		minute(r.StartTime), minute(r.EndTime), failure}
}

var runHeader = []string{"ID", "CAUSE", "STATE", "VERSION", "STARTED", "ENDED", "ERROR"}

// resolveProject finds the project of a project-level command: --project,
// TELEONOMY_PROJECT, the settings, the project of a project's service token
// or of the agent, then the organization's only project. A project's id
// names it alone (projects/{project}); the organization is looked up only to
// turn a project's name into its id, or to find its only project.
func (c *cli) resolveProject() (string, error) {
	for _, v := range []string{c.project, c.getenv("TELEONOMY_PROJECT"), c.set.Project} {
		if v == "" {
			continue
		}
		if strings.HasPrefix(v, "prj_") {
			return v, nil
		}
		orgID, _, err := c.resolveOrg()
		if err != nil {
			return "", err
		}
		return c.projectID(orgID, v)
	}
	var who caller
	if err := c.get("/v1/me", &who); err != nil {
		return "", err
	}
	if who.Project != "" {
		return last(who.Project), nil
	}
	orgID, _, err := c.resolveOrg()
	if err != nil {
		return "", err
	}
	ps, _, err := c.projects(orgID)
	if err != nil {
		return "", err
	}
	if len(ps) != 1 {
		return "", usagef("no project chosen: pass --project, set TELEONOMY_PROJECT, or run teleonomy config set project NAME")
	}
	return last(ps[0].Name), nil
}

// functionsPath is the path of the project's functions, or of one of them,
// and the project's name, projects/{project}.
func (c *cli) functionsPath(id string) (path, project string, err error) {
	base, err := c.projectPath()
	if err != nil {
		return "", "", err
	}
	path = base + "/functions"
	if id != "" {
		path += "/" + url.PathEscape(id)
	}
	return path, strings.TrimPrefix(base, "/v1/"), nil
}

// triggerArgs are the flags of a function's trigger and expiry, which
// deploy and update both take.
type triggerArgs struct {
	cron, timeZone, once, poll, expires    string
	webhook, websocket, events, connection string
	messageContent                         bool
}

func (a *triggerArgs) flags(fs *flag.FlagSet) {
	fs.StringVar(&a.cron, "cron", "", "")
	fs.StringVar(&a.timeZone, "time-zone", "", "")
	fs.StringVar(&a.once, "once", "", "")
	fs.StringVar(&a.poll, "poll", "", "")
	fs.StringVar(&a.webhook, "webhook", "", "")
	fs.StringVar(&a.websocket, "websocket", "", "")
	fs.StringVar(&a.events, "events", "", "")
	fs.StringVar(&a.connection, "credential", "", "")
	fs.BoolVar(&a.messageContent, "message-content", false, "")
	fs.StringVar(&a.expires, "expires", "", "")
}

type deployArgs struct {
	triggerArgs
	principal string
	ephemeral bool
}

func (a *deployArgs) flags(fs *flag.FlagSet) {
	a.triggerArgs.flags(fs)
	fs.StringVar(&a.principal, "identity", "", "")
	fs.BoolVar(&a.ephemeral, "ephemeral", false, "")
}

// seconds is a duration as proto JSON writes it.
func seconds(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) + "s" }

func (a triggerArgs) hasTrigger() bool {
	return a.cron != "" || a.once != "" || a.poll != "" || a.webhook != "" || a.websocket != ""
}

// check refuses flags that do not make one trigger, before any request.
func (a triggerArgs) check() error {
	triggers := 0
	for _, t := range []string{a.cron, a.once, a.poll, a.webhook, a.websocket} {
		if t != "" {
			triggers++
		}
	}
	switch {
	case triggers > 1:
		return usagef("give one of --cron, --once, --poll, --webhook and --websocket")
	case a.connection != "" && a.webhook == "" && a.websocket == "":
		return usagef("--credential is for --webhook and --websocket")
	case (a.messageContent || a.events != "") && a.websocket == "":
		return usagef("--events and --message-content are for --websocket")
	case a.websocket != "" && a.websocket != "discord":
		return usagef("--websocket is discord: no other provider's websocket is supported")
	case a.websocket != "" && (a.connection == "" || a.events == ""):
		return usagef("--websocket discord needs --credential, the credential that holds the bot token, and --events, such as MESSAGE_CREATE")
	case a.webhook == "hmac":
		return usagef("--webhook hmac needs the sender's header and encoding: create the function with the API")
	case a.webhook != "" && (a.webhook == "none") != (a.connection == ""):
		return usagef("--webhook needs --credential, the credential that holds the signing secret, except --webhook none")
	case (a.cron == "") != (a.timeZone == ""):
		return usagef("--cron and --time-zone go together: --cron '0 9 * * *' --time-zone Asia/Tokyo")
	}
	if _, err := time.Parse(time.RFC3339, a.once); a.once != "" && err != nil {
		return usagef("--once is a time, such as 2026-12-17T09:00:00+09:00")
	}
	if _, err := time.ParseDuration(a.poll); a.poll != "" && err != nil {
		return usagef("--poll is a duration, such as 60s or 5m")
	}
	if _, err := a.ttl(); err != nil {
		return err
	}
	return nil
}

// ttl is --expires as proto JSON writes a duration, or "".
func (a triggerArgs) ttl() (string, error) {
	if a.expires == "" {
		return "", nil
	}
	d, err := time.ParseDuration(a.expires)
	if days, ok := strings.CutSuffix(a.expires, "d"); ok {
		var n int
		n, err = strconv.Atoi(days)
		d = time.Duration(n) * 24 * time.Hour
	}
	if err != nil {
		return "", usagef("--expires is a duration, such as 12h or 7d")
	}
	return seconds(d), nil
}

// set adds the trigger and the ttl to a function's body. The flags passed
// check.
func (a triggerArgs) set(body map[string]any, project string) {
	connection := a.connection
	if connection != "" && !strings.Contains(connection, "/") {
		connection = project + "/credentials/" + connection
	}
	switch {
	case a.cron != "":
		body["cron"] = map[string]string{"schedule": a.cron, "timeZone": a.timeZone}
	case a.once != "":
		body["once"] = map[string]string{"runTime": a.once}
	case a.poll != "":
		d, _ := time.ParseDuration(a.poll)
		body["poll"] = map[string]string{"interval": seconds(d)}
	case a.webhook != "":
		v := map[string]any{}
		switch a.webhook {
		case "none":
			v["unverified"] = struct{}{}
		case standardWebhooks:
			v["standardWebhooks"] = struct{}{}
		default:
			v["provider"] = a.webhook
		}
		if connection != "" {
			v["credential"] = connection
		}
		body["webhook"] = map[string]any{"verification": v}
	case a.websocket != "":
		body["websocket"] = map[string]any{"credential": connection, "discord": map[string]any{"events": strings.Split(a.events, ","), "messageContent": a.messageContent}}
	}
	if ttl, _ := a.ttl(); ttl != "" {
		body["ttl"] = ttl
	}
}

func (c *cli) functionsDeploy(file string, a deployArgs) error {
	if err := a.check(); err != nil {
		return err
	}
	src, err := os.ReadFile(file) //nolint:gosec // G304: the file the person named
	if err != nil {
		return err
	}
	body := map[string]any{"source": string(src)}
	if a.ephemeral {
		body["ephemeral"] = true
	}
	path, project, err := c.functionsPath("")
	if err != nil {
		return err
	}
	a.set(body, project)
	principal := a.principal
	switch {
	case principal == "":
		// Inside a machine the function runs as the agent that deploys it.
		var who struct{ Identity string }
		if err := c.get("/v1/actor", &who); err != nil {
			return usagef("--identity is required: only an agent in a machine has an identity of its own")
		}
		// The actor's Principal by its id, as a Principal of the project.
		principal = last(who.Identity)
		fallthrough
	case !strings.Contains(principal, "/"):
		principal = project + "/identities/" + principal
	}
	body["identity"] = principal
	b, err := c.call("POST", path, body)
	if err != nil {
		return err
	}
	return c.showFunction(b)
}

// functionsUpdate changes the source, the trigger or the expiry of a
// function in place. The update mask names only what was given, so the rest
// stays as it is.
func (c *cli) functionsUpdate(a []string, t triggerArgs) error {
	if err := t.check(); err != nil {
		return err
	}
	if len(a) == 0 || len(a) > 2 {
		return usagef("usage: teleonomy functions update FUNCTION [FILE]")
	}
	body, mask := map[string]any{}, []string{}
	if len(a) == 2 {
		src, err := os.ReadFile(a[1])
		if err != nil {
			return err
		}
		body["source"] = string(src)
		mask = append(mask, "source")
	}
	if t.hasTrigger() {
		mask = append(mask, "trigger")
	}
	if t.expires != "" {
		mask = append(mask, "expireTime")
	}
	if len(mask) == 0 {
		return usagef("give a FILE, a trigger or --expires: nothing else of a function changes")
	}
	path, project, err := c.functionsPath(a[0])
	if err != nil {
		return err
	}
	t.set(body, project)
	b, err := c.call("PATCH", path+"?"+url.Values{"updateMask": {strings.Join(mask, ",")}}.Encode(), body)
	if err != nil {
		return err
	}
	return c.showFunction(b)
}

func (c *cli) showFunction(b []byte) error {
	var f function
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	if err := c.show(b, functionHeader, [][]string{f.row()}); err != nil {
		return err
	}
	// Too long for the table. On stderr, as --format json has both.
	if f.Webhook != nil {
		fmt.Fprintf(c.errw, "Webhook URL, to give to the sender: %s\n", f.Webhook.URI)
	}
	if f.FailureMessage != "" {
		fmt.Fprintf(c.errw, "Failed: %s\n", f.FailureMessage)
	}
	return nil
}

func (c *cli) functionsList([]string) error {
	path, _, err := c.functionsPath("")
	if err != nil {
		return err
	}
	fs, b, err := list[function](c, path, "functions")
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, f := range fs {
		rows = append(rows, f.row())
	}
	return c.show(b, functionHeader, rows)
}

func (c *cli) functionsGet(a []string) error {
	path, _, err := c.functionsPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("GET", path, nil)
	if err != nil {
		return err
	}
	return c.showFunction(b)
}

func (c *cli) functionsDelete(a []string) error {
	path, _, err := c.functionsPath(a[0])
	if err != nil {
		return err
	}
	if _, err := c.call("DELETE", path, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.errw, "Deleted %s.\n", a[0])
	return nil
}

// runBody is the body of :invoke and :call, with data as the code's
// event.body.
func runBody(data string) (map[string]any, error) {
	body := map[string]any{}
	if data != "" {
		if !json.Valid([]byte(data)) {
			return nil, usagef("--data is JSON, such as '{\"since\": 3}'")
		}
		body["body"] = json.RawMessage(data)
	}
	return body, nil
}

func (c *cli) functionsInvoke(id, data string) error {
	body, err := runBody(data)
	if err != nil {
		return err
	}
	path, _, err := c.functionsPath(id)
	if err != nil {
		return err
	}
	b, err := c.call("POST", path+":invoke", body)
	if err != nil {
		return err
	}
	return c.showRun(b)
}

// functionsCall runs the function and waits for the run to end: :call
// answers within 55 s, and a run that goes on is waited for with :wait.
func (c *cli) functionsCall(id, data string) error {
	body, err := runBody(data)
	if err != nil {
		return err
	}
	path, _, err := c.functionsPath(id)
	if err != nil {
		return err
	}
	// The control API holds each request up to 55 s.
	defer func(hc *http.Client) { c.http = hc }(c.http)
	waiting := *c.http
	waiting.Timeout = 90 * time.Second
	c.http = &waiting

	b, err := c.call("POST", path+":call", body)
	var e *apiError
	if !errors.As(err, &e) || e.code != "RUN_NOT_FINISHED" || e.metadata["run"] == "" {
		if err != nil {
			return err
		}
		return c.showCalled(b)
	}
	name := e.metadata["run"]
	fmt.Fprintf(c.errw, "Waiting for %s to end.\n", last(name))
	for {
		if b, err = c.call("POST", "/v1/"+name+":wait", map[string]any{}); err != nil {
			return err
		}
		var r run
		if err := json.Unmarshal(b, &r); err != nil {
			return err
		}
		if r.State != "STATE_RUNNING" {
			return c.showCalled(b)
		}
	}
}

// showCalled prints what an agent's tool call needs: the result as JSON on
// stdout when the run succeeded; else the error on stderr, and exit 1.
// --format json prints the whole run either way.
func (c *cli) showCalled(b []byte) error {
	var r struct {
		run
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	if c.format == "json" {
		if err := c.show(b, nil, nil); err != nil {
			return err
		}
	} else if r.State == "STATE_SUCCEEDED" {
		if len(r.Result) == 0 { // the code returned no result
			r.Result = json.RawMessage("null")
		}
		var buf bytes.Buffer
		if err := json.Indent(&buf, r.Result, "", "  "); err != nil {
			return err
		}
		buf.WriteByte('\n')
		_, err := c.out.Write(buf.Bytes())
		return err
	}
	if r.State == "STATE_SUCCEEDED" {
		return nil
	}
	fmt.Fprintf(c.errw, "%s %s: %s\n", last(r.Name), strings.TrimPrefix(r.State, "STATE_"), r.Error)
	return exitCode(1)
}

func (c *cli) showRun(b []byte) error {
	var r run
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	return c.show(b, runHeader, [][]string{r.row()})
}

func (c *cli) functionsRuns(a []string) error {
	path, _, err := c.functionsPath(a[0])
	if err != nil {
		return err
	}
	rs, b, err := list[run](c, path+"/runs", "runs")
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, r := range rs {
		rows = append(rows, r.row())
	}
	return c.show(b, runHeader, rows)
}
