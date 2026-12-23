package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
)

// A public URL leads from the internet to a port of a machine. The API calls it an ingress route.

type ingressRoute struct {
	Name       string `json:"name,omitempty"`
	Machine    string `json:"machine,omitempty"`
	Port       int    `json:"port,omitempty"`
	Visibility string `json:"visibility,omitempty"`
	URL        string `json:"url,omitempty"`
	Slug       string `json:"slug,omitempty"`
}

var urlHeader = []string{"URL", "MACHINE", "PORT", "WHO", "ID"}

func (r ingressRoute) row() []string {
	who := "project only"
	if r.Visibility == "VISIBILITY_PUBLIC" {
		who = "anyone"
	}
	return []string{r.URL, path.Base(r.Machine), strconv.Itoa(r.Port), who, path.Base(r.Name)}
}

// urlVisibility is what --public and --private say, "" for neither.
func urlVisibility(public, private bool) (string, error) {
	switch {
	case public && private:
		return "", usagef("give --public or --private, not both")
	case public:
		return "VISIBILITY_PUBLIC", nil
	case private:
		return "VISIBILITY_PRIVATE", nil
	}
	return "", nil
}

// urlsCreate takes a machine and a port, or the port alone in a machine,
// whose own it then is.
func (c *cli) urlsCreate(a []string, name string, public bool) error {
	if len(a) < 1 || len(a) > 2 {
		return usagef("usage: teleonomy urls create [MACHINE] PORT [--name NAME] [--public]")
	}
	port, err := strconv.Atoi(a[len(a)-1])
	if err != nil || port < 1 || port > 65535 {
		return usagef("PORT is the port the app listens on in the machine, 1 to 65535")
	}
	m := ""
	if len(a) == 2 {
		if m, err = c.machinePath(a[0]); err != nil {
			return err
		}
	} else if _, where, err := c.token(); err != nil {
		return err
	} else if where != agentCredential {
		return usagef("name the machine: teleonomy urls create MACHINE PORT. Only an agent inside its machine can leave it out")
	}
	p, err := c.projectPath()
	if err != nil {
		return err
	}
	v, _ := urlVisibility(public, false)
	b, err := c.call("POST", p+"/urls", ingressRoute{Machine: strings.TrimPrefix(m, "/v1/"), Port: port, Visibility: v, Slug: name})
	if err != nil {
		return err
	}
	return show1[ingressRoute](c, b, urlHeader)
}

func (c *cli) urlsList([]string) error {
	p, err := c.projectPath()
	if err != nil {
		return err
	}
	all, b, err := list[ingressRoute](c, p+"/urls", "urls")
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, r := range all {
		rows = append(rows, r.row())
	}
	return c.show(b, urlHeader, rows)
}

// urlPath is the path of the route that arg names: its URL or its id.
func (c *cli) urlPath(arg string) (string, error) {
	p, err := c.projectPath()
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(arg, "https://") {
		// An address says nothing about the id, so it is looked for.
		all, _, err := list[ingressRoute](c, p+"/urls", "urls")
		if err != nil {
			return "", err
		}
		i := slices.IndexFunc(all, func(r ingressRoute) bool { return r.URL == strings.TrimRight(arg, "/") })
		if i < 0 {
			return "", fmt.Errorf("%s is no URL of this project: see teleonomy urls list", arg)
		}
		return "/v1/" + all[i].Name, nil
	}
	if !strings.HasPrefix(arg, "ing_") {
		return "", usagef("URL is the address, https://…, or its id, ing_…, as urls list shows them")
	}
	return p + "/urls/" + url.PathEscape(arg), nil
}

func (c *cli) urlsUpdate(arg string, public, private bool) error {
	v, err := urlVisibility(public, private)
	if err != nil {
		return err
	}
	if v == "" {
		return usagef("say who may open it: --public or --private")
	}
	p, err := c.urlPath(arg)
	if err != nil {
		return err
	}
	b, err := c.call("PATCH", p+"?updateMask=visibility", ingressRoute{Visibility: v})
	if err != nil {
		return err
	}
	return show1[ingressRoute](c, b, urlHeader)
}

func (c *cli) urlsDelete(a []string) error {
	p, err := c.urlPath(a[0])
	if err != nil {
		return err
	}
	if _, err := c.call("DELETE", p, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.errw, "Deleted %s.\n", a[0])
	return nil
}

// urlsToken prints an access token alone, so that a script can put it in the
// header Teleonomy-Access-Token.
func (c *cli) urlsToken(a []string) error {
	p, err := c.urlPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("POST", p+":generateAccessToken", nil)
	if err != nil {
		return err
	}
	if c.format == "json" {
		return c.show(b, nil, nil)
	}
	var t struct{ AccessToken string }
	if err := json.Unmarshal(b, &t); err != nil {
		return err
	}
	fmt.Fprintln(c.out, t.AccessToken)
	return nil
}
