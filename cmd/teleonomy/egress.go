package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// A project's network policy is Broker's egress policy, which the control
// API serves under that name. Its rules
// decide what the guests of the project's machines can reach; every allowed
// connection leaves through the shared internet route.

type egressPolicy struct {
	Rules []egressRule `json:"rules"`
}

// egressRule is what the tables show of a rule.
type egressRule struct {
	Priority    int32                              `json:"priority"`
	Source      struct{ Machine, Identity string } `json:"source"`
	Destination struct{ Hosts, Cidrs []string }    `json:"destination"`
	Ports       []struct{ Start, End int32 }       `json:"ports"`
	Action      string                             `json:"action"`
	Via         map[string]any                     `json:"via"`
}

func (c *cli) egressPath() (string, error) {
	p, err := c.projectPath()
	if err != nil {
		return "", err
	}
	return p + "/networkPolicy", nil
}

func (c *cli) showEgress(b []byte) error {
	var e egressPolicy
	if err := json.Unmarshal(b, &e); err != nil {
		return err
	}
	rows := [][]string{}
	for _, r := range e.Rules {
		rows = append(rows, r.row())
	}
	return c.show(b, []string{"PRIORITY", "ACTION", "SOURCE", "DESTINATION", "PORTS", "VIA"}, rows)
}

func (r egressRule) row() []string {
	source := strings.TrimSpace(lastPart(r.Source.Machine) + " " + lastPart(r.Source.Identity))
	if source == "" {
		source = "all"
	}
	ports := []string{}
	for _, p := range r.Ports {
		s := strconv.Itoa(int(p.Start))
		if p.End != p.Start {
			s += "-" + strconv.Itoa(int(p.End))
		}
		ports = append(ports, s)
	}
	if len(ports) == 0 {
		ports = []string{"all"}
	}
	return []string{strconv.Itoa(int(r.Priority)), strings.ToLower(strings.TrimPrefix(r.Action, "ACTION_")), source,
		strings.Join(append(r.Destination.Hosts, r.Destination.Cidrs...), ","), strings.Join(ports, ","), routeName(r.Via)}
}

// routeName is a route as a table shows it: its kind, and which one.
func routeName(via map[string]any) string {
	for kind, v := range via {
		if name, ok := v.(string); ok {
			return kind + " " + lastPart(name)
		}
		return kind
	}
	return ""
}

func lastPart(name string) string { return name[strings.LastIndex(name, "/")+1:] }

func (c *cli) egressGet([]string) error {
	p, err := c.egressPath()
	if err != nil {
		return err
	}
	b, err := c.call("GET", p, nil)
	if err != nil {
		return err
	}
	return c.showEgress(b)
}

// egressAttempt is a connection egress check decides.
type egressAttempt struct {
	host, address, machine, agent string
	port                          int
}

func (a *egressAttempt) flags(fs *flag.FlagSet) {
	fs.StringVar(&a.host, "host", "", "")
	fs.StringVar(&a.address, "address", "", "")
	fs.IntVar(&a.port, "port", 443, "")
	fs.StringVar(&a.machine, "machine", "", "")
	fs.StringVar(&a.agent, "identity", "", "")
}

// readEgress reads a policy in the API's form, as egress get --format json
// and egress check --format json print it. It is sent as it is, so that the
// API refuses a field it does not know.
func (c *cli) readEgress(file string) (map[string]any, error) {
	var b []byte
	var err error
	if file == "-" {
		b, err = io.ReadAll(c.in)
	} else {
		b, err = os.ReadFile(file) //nolint:gosec // G304: the file the user names
	}
	if err != nil {
		return nil, err
	}
	var p map[string]any
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	// What egress check --format json printed, before the rename too.
	for _, key := range []string{"networkPolicy", "egressPolicy"} {
		if inner, ok := p[key].(map[string]any); ok {
			p = inner
		}
	}
	return p, nil
}

func (c *cli) egressCheck(args []string, a egressAttempt) error {
	p, err := c.egressPath()
	if err != nil {
		return err
	}
	body := map[string]any{}
	if len(args) > 0 {
		if body["networkPolicy"], err = c.readEgress(args[0]); err != nil {
			return err
		}
	}
	if a.host != "" || a.address != "" {
		source := map[string]string{}
		if a.machine != "" {
			source["machine"] = strings.TrimSuffix(strings.TrimPrefix(p, "/v1/"), "/networkPolicy") + "/machines/" + lastPart(a.machine)
		}
		if a.agent != "" {
			source["identity"] = strings.TrimSuffix(strings.TrimPrefix(p, "/v1/"), "/networkPolicy") + "/identities/" + lastPart(a.agent)
		}
		body["attempts"] = []map[string]any{{"host": a.host, "address": a.address, "port": a.port, "source": source}}
	}
	b, err := c.call("POST", p+":validate", body)
	if err != nil {
		return egressError(err)
	}
	if c.format == "json" {
		return c.show(b, nil, nil)
	}
	var res struct {
		NetworkPolicy json.RawMessage
		Comparisons   []struct {
			Current, Proposed struct {
				Allowed  bool
				Priority int32
				Route    map[string]any
			}
		}
		RefusedCredentialHosts []string
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return err
	}
	if err := c.showEgress(res.NetworkPolicy); err != nil {
		return err
	}
	for _, d := range res.Comparisons {
		say := func(allowed bool, priority int32, route map[string]any) string {
			s := "refused"
			if allowed {
				s = "allowed by " + routeName(route)
			}
			if priority != 0 {
				s += fmt.Sprintf(" (rule %d)", priority)
			}
			return s
		}
		fmt.Fprintf(c.out, "\n%s port %d: now %s; with these rules %s\n", a.host+a.address, a.port,
			say(d.Current.Allowed, d.Current.Priority, d.Current.Route), say(d.Proposed.Allowed, d.Proposed.Priority, d.Proposed.Route))
	}
	if len(res.RefusedCredentialHosts) > 0 {
		fmt.Fprintf(c.out, "\nThe project's credentials use hosts that these rules refuse to every agent: %s\n", strings.Join(res.RefusedCredentialHosts, ", "))
	}
	return nil
}

// egressApply saves the rules of a file. With the etag
// that network-policy get printed in the file, it fails if the policy changed since.
func (c *cli) egressApply(args []string) error {
	p, err := c.egressPath()
	if err != nil {
		return err
	}
	policy, err := c.readEgress(args[0])
	if err != nil {
		return err
	}
	b, err := c.call("PATCH", p+"?updateMask=rules,dnsAllowedHosts", policy)
	if err != nil {
		return egressError(err)
	}
	return c.showEgress(b)
}

// egressError says which rule was refused and why: the API's message is the
// same for every reason.
func egressError(err error) error {
	var e *apiError
	if !errors.As(err, &e) || e.code == "" {
		return err
	}
	at := ""
	if p := e.metadata["priority"]; p != "" {
		at = "the rule with priority " + p + ": "
	}
	return fmt.Errorf("%s%s: %w", at, e.code, err)
}
