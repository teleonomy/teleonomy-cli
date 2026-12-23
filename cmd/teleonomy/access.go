package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Who may use which credential: an identity's access says which credentials
// of its own project it may use. The commands keep their names of before,
// principals and policy.

type principal struct {
	Name        string     `json:"name"`
	Managed     bool       `json:"managed"`
	CreateTime  time.Time  `json:"createTime"`
	DisableTime *time.Time `json:"disableTime"`
}

func (p principal) row() []string {
	project, _, _ := strings.Cut(p.Name, "/identities/")
	agent := ""
	if p.Managed {
		agent = "yes"
	}
	return []string{last(p.Name), last(project), agent, day(p.CreateTime), dayOf(p.DisableTime)}
}

var principalHeader = []string{"ID", "PROJECT", "AGENT", "CREATED", "DISABLED"}

type statement struct {
	Credential string `json:"credential"`
	Action     string `json:"action"`
	Effect     string `json:"effect"`
	conditions
}

// conditions narrow a statement to some requests; empty ones are every one.
type conditions struct {
	Methods listFlag `json:"methods,omitempty"`
	Paths   listFlag `json:"paths,omitempty"`
	Tools   listFlag `json:"tools,omitempty"`
}

func (o *conditions) flags(fs *flag.FlagSet) {
	fs.Var(&o.Methods, "method", "")
	fs.Var(&o.Paths, "path", "")
	fs.Var(&o.Tools, "tool", "")
}

type policy struct {
	Statements []statement `json:"statements"`
	Etag       string      `json:"etag"`
}

func dayOf(t *time.Time) string {
	if t == nil {
		return ""
	}
	return day(*t)
}

// inProject is the path of a resource of the project, such as
// "identities" or "identities/prn_x:disable".
func (c *cli) inProject(rest string) (string, error) {
	project, err := c.projectPath()
	if err != nil {
		return "", err
	}
	return project + "/" + rest, nil
}

func (c *cli) principalsCreate(agent bool) error {
	path, err := c.inProject("identities")
	if err != nil {
		return err
	}
	var b []byte
	if agent {
		b, err = c.call("POST", path+":createManaged", nil)
	} else {
		b, err = c.call("POST", path, map[string]any{})
	}
	if err != nil {
		return err
	}
	return show1[principal](c, b, principalHeader)
}

func (c *cli) principalsList([]string) error {
	return showAll[principal](c, "identities", principalHeader)
}

func (c *cli) principalPath(arg string) (string, error) {
	if !strings.HasPrefix(last(arg), "prn_") {
		return "", usagef("%q is not an identity ID", arg)
	}
	path, err := c.inProject("identities/" + url.PathEscape(last(arg)))
	if err != nil {
		return "", err
	}
	// A full name may be one of before, a Principal's.
	if strings.Contains(arg, "/") && path != "/v1/"+strings.Replace(arg, "/principals/", "/identities/", 1) {
		return "", usagef("%q is not an identity of this project", arg)
	}
	return path, nil
}

func (c *cli) principalsDelete(a []string) error {
	path, err := c.principalPath(a[0])
	if err != nil {
		return err
	}
	_, err = c.call("DELETE", path, nil)
	return err
}

func (c *cli) principalsDisable(a []string) error {
	return post1[principal](c, "identities/"+url.PathEscape(last(a[0]))+":disable", principalHeader)
}

func (c *cli) policyPath(principal string) (string, error) {
	return c.inProject("identities/" + url.PathEscape(last(principal)) + "/access")
}

func (c *cli) showPolicy(b []byte) error {
	var p policy
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	rows := [][]string{}
	for _, s := range p.Statements {
		rows = append(rows, []string{last(s.Credential), strings.TrimPrefix(s.Action, "ACTION_"), strings.TrimPrefix(s.Effect, "EFFECT_"),
			strings.Join(s.Methods, ","), strings.Join(s.Paths, ","), strings.Join(s.Tools, ",")})
	}
	return c.show(b, []string{"CREDENTIAL", "ACTION", "EFFECT", "METHODS", "PATHS", "TOOLS"}, rows)
}

func (c *cli) policyGet(a []string) error {
	path, err := c.policyPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("GET", path, nil)
	if err != nil {
		return err
	}
	return c.showPolicy(b)
}

// policyAllow lets a Principal use a Connection of its project, for the
// requests only names, in place of what its policy said about that
// Connection.
func (c *cli) policyAllow(a []string, only conditions) error {
	for _, v := range slices.Concat(only.Methods, only.Paths, only.Tools) {
		// An empty list is every request: an unset shell variable must not
		// look like one.
		if v == "" {
			return usagef("--method, --path and --tool need a value")
		}
	}
	for i, m := range only.Methods {
		only.Methods[i] = strings.ToUpper(m)
	}
	return c.policyChange(a[0], a[1], &only)
}

// policyRemove drops what a Principal's policy says about a Connection, so
// it may not use it.
func (c *cli) policyRemove(a []string) error { return c.policyChange(a[0], a[1], nil) }

// policyChange replaces what the policy says about a Connection with an
// allow, or with nothing.
func (c *cli) policyChange(principal, connectionArg string, allow *conditions) error {
	path, err := c.policyPath(principal)
	if err != nil {
		return err
	}
	b, err := c.call("GET", path, nil)
	if err != nil {
		return err
	}
	var p policy
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	project, _, _ := strings.Cut(strings.TrimPrefix(path, "/v1/"), "/identities/")
	name := project + "/credentials/" + last(connectionArg)
	kept := slices.DeleteFunc(slices.Clone(p.Statements), func(s statement) bool { return s.Credential == name })
	if allow != nil {
		kept = append(kept, statement{Credential: name, Action: "ACTION_USE", Effect: "EFFECT_ALLOW", conditions: *allow})
	} else if len(kept) == len(p.Statements) {
		return fmt.Errorf("the access of %s says nothing about %s", last(principal), last(connectionArg))
	}
	// The etag refuses the write if someone changed the policy since.
	b, err = c.call("PATCH", path+"?updateMask=statements", map[string]any{"statements": append([]statement{}, kept...), "etag": p.Etag})
	if err != nil {
		return err
	}
	return c.showPolicy(b)
}

type rower interface{ row() []string }

func show1[T rower](c *cli, b []byte, header []string) error {
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	return c.show(b, header, [][]string{v.row()})
}

func post1[T rower](c *cli, path string, header []string) error {
	p, err := c.inProject(path)
	if err != nil {
		return err
	}
	b, err := c.call("POST", p, map[string]any{})
	if err != nil {
		return err
	}
	return show1[T](c, b, header)
}

func showAll[T rower](c *cli, collection string, header []string) error {
	p, err := c.inProject(collection)
	if err != nil {
		return err
	}
	all, b, err := list[T](c, p, collection)
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, v := range all {
		rows = append(rows, v.row())
	}
	return c.show(b, header, rows)
}
