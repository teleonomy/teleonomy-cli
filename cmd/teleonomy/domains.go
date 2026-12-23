package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
)

// A domain is the project's own host name for a public URL.

type customDomain struct {
	Name          string `json:"name,omitempty"`
	Hostname      string `json:"hostname,omitempty"`
	URL           string `json:"url"`
	State         string `json:"state,omitempty"`
	StatusMessage string `json:"statusMessage,omitempty"`
	DNSRecords    []struct {
		Type        string `json:"type"`
		Name        string `json:"name"`
		Data        string `json:"data"`
		Description string `json:"description"`
	} `json:"dnsRecords,omitempty"`
}

var domainHeader = []string{"DOMAIN", "STATE", "LEADS TO", "ID"}

func (d customDomain) row() []string {
	to := "nowhere"
	if d.URL != "" {
		to = path.Base(d.URL)
	}
	return []string{d.Hostname, strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(d.State, "STATE_"), "_", " ")), to, path.Base(d.Name)}
}

// showDomain prints one domain with what is to be done for it.
func (c *cli) showDomain(b []byte) error {
	var d customDomain
	if err := json.Unmarshal(b, &d); err != nil {
		return err
	}
	if err := c.show(b, domainHeader, [][]string{d.row()}); err != nil || c.format == "json" {
		return err
	}
	if d.StatusMessage != "" {
		fmt.Fprintf(c.out, "\n%s\n", d.StatusMessage)
	}
	fmt.Fprintln(c.out)
	rows := [][]string{}
	for _, r := range d.DNSRecords {
		rows = append(rows, []string{r.Type, r.Name, r.Data, r.Description})
	}
	return c.show(b, []string{"RECORD", "NAME", "DATA", "WHAT FOR"}, rows)
}

func (c *cli) domains() ([]customDomain, []byte, error) {
	p, err := c.inProject("domains")
	if err != nil {
		return nil, nil, err
	}
	return list[customDomain](c, p, "domains")
}

// domainPath is the path of the domain that arg names: its host name or id.
func (c *cli) domainPath(arg string) (string, error) {
	if strings.HasPrefix(arg, "dom_") {
		return c.inProject("domains/" + url.PathEscape(arg))
	}
	all, _, err := c.domains()
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(all, func(d customDomain) bool { return strings.EqualFold(d.Hostname, arg) })
	if i < 0 {
		return "", fmt.Errorf("%s is no domain of this project: see teleonomy domains list", arg)
	}
	return "/v1/" + all[i].Name, nil
}

// routeName is the resource name of the public URL that --url gives.
func (c *cli) routeName(arg string) (string, error) {
	if arg == "" {
		return "", nil
	}
	p, err := c.urlPath(arg)
	return strings.TrimPrefix(p, "/v1/"), err
}

func (c *cli) domainsCreate(host, to string) error {
	route, err := c.routeName(to)
	if err != nil {
		return err
	}
	p, err := c.inProject("domains")
	if err != nil {
		return err
	}
	b, err := c.call("POST", p, customDomain{Hostname: host, URL: route})
	if err != nil {
		return err
	}
	return c.showDomain(b)
}

func (c *cli) domainsList([]string) error {
	all, b, err := c.domains()
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, d := range all {
		rows = append(rows, d.row())
	}
	return c.show(b, domainHeader, rows)
}

func (c *cli) domainsGet(a []string) error { return c.domainCall("GET", a[0], "", nil) }

func (c *cli) domainsVerify(a []string) error { return c.domainCall("POST", a[0], ":verify", nil) }

func (c *cli) domainsUpdate(host, to string, nowhere bool) error {
	if (to == "") != nowhere {
		return usagef("say where it leads: --url URL or --no-url")
	}
	route, err := c.routeName(to)
	if err != nil {
		return err
	}
	return c.domainCall("PATCH", host, "?updateMask=url", customDomain{URL: route})
}

func (c *cli) domainCall(method, host, rest string, body any) error {
	p, err := c.domainPath(host)
	if err != nil {
		return err
	}
	b, err := c.call(method, p+rest, body)
	if err != nil {
		return err
	}
	return c.showDomain(b)
}

func (c *cli) domainsDelete(a []string) error {
	p, err := c.domainPath(a[0])
	if err != nil {
		return err
	}
	if _, err := c.call("DELETE", p, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.errw, "Deleted %s.\n", a[0])
	return nil
}
