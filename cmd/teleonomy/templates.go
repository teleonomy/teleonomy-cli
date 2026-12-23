package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Templates and their Installations. A version
// is a folder, template.yaml at its root, sent as a ZIP.

// The API's limits of a version, checked here to fail before the
// upload.
const (
	maxTemplateFiles = 500
	maxTemplateSize  = 1 << 20
)

type template struct {
	Name          string    `json:"name"`
	DisplayName   string    `json:"displayName"`
	Description   string    `json:"description"`
	Visibility    string    `json:"visibility"`
	State         string    `json:"state"`
	LatestVersion string    `json:"latestVersion"`
	UpdateTime    time.Time `json:"updateTime"`
}

func (t template) row() []string {
	project, _, _ := strings.Cut(strings.TrimPrefix(t.Name, "projects/"), "/")
	visibility := strings.TrimPrefix(t.Visibility, "VISIBILITY_")
	if t.State == "STATE_TAKEN_DOWN" {
		visibility += " (taken down)"
	}
	return []string{last(t.Name), project, t.DisplayName, visibility, last(t.LatestVersion), day(t.UpdateTime)}
}

var templateHeader = []string{"TEMPLATE", "PROJECT", "DISPLAY NAME", "VISIBILITY", "LATEST", "UPDATED"}

type templateVersion struct {
	Name       string    `json:"name"`
	SizeBytes  string    `json:"sizeBytes"` // an int64, a string in JSON
	CreateTime time.Time `json:"createTime"`
}

func (v templateVersion) row() []string {
	return []string{last(v.Name), v.SizeBytes, day(v.CreateTime), v.Name}
}

var templateVersionHeader = []string{"VERSION", "BYTES", "CREATED", "NAME"}

type templateFile struct {
	Path    string `json:"path"`
	Content []byte `json:"content"`
}

type installation struct {
	Name            string                                                  `json:"name"`
	TemplateVersion string                                                  `json:"templateVersion"`
	Agents          map[string]string                                       `json:"agents"`
	Parts           []struct{ Path, Resource, Action, AuthorizeURI string } `json:"parts"`
	UpdateTime      time.Time                                               `json:"updateTime"`
}

func (i installation) row() []string {
	return []string{last(i.Name), strconv.Itoa(len(i.Agents)), i.TemplateVersion, day(i.UpdateTime)}
}

var installationHeader = []string{"INSTALLATION", "AGENTS", "TEMPLATE VERSION", "UPDATED"}

// templatePath is the path of the Template T: an id of the project, or
// the whole name, projects/…/templates/…, of one in any project, such as
// a public one.
func (c *cli) templatePath(arg string) (string, error) {
	if strings.HasPrefix(arg, "projects/") {
		project, id, ok := strings.Cut(strings.TrimPrefix(arg, "projects/"), "/templates/")
		if !ok || project == "" || id == "" || strings.Contains(id, "/") {
			return "", usagef("%q is not a Template's name, projects/P/templates/T", arg)
		}
		return "/v1/projects/" + url.PathEscape(project) + "/templates/" + url.PathEscape(id), nil
	}
	return c.inProject("templates/" + url.PathEscape(arg))
}

func (c *cli) templatesList(all bool) error {
	p := "/v1/projects/-/templates"
	if !all {
		var err error
		if p, err = c.inProject("templates"); err != nil {
			return err
		}
	}
	ts, b, err := list[template](c, p, "templates")
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, t := range ts {
		rows = append(rows, t.row())
	}
	return c.show(b, templateHeader, rows)
}

func (c *cli) templatesGet(a []string) error {
	p, err := c.templatePath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("GET", p, nil)
	if err != nil {
		return err
	}
	return show1[template](c, b, templateHeader)
}

type templateArgs struct {
	displayName, description string
	public                   bool
}

func (a *templateArgs) flags(fs *flag.FlagSet) {
	fs.StringVar(&a.displayName, "display-name", "", "")
	fs.StringVar(&a.description, "description", "", "")
	fs.BoolVar(&a.public, "public", false, "")
}

func (c *cli) templatesCreate(a templateArgs) error {
	if a.displayName == "" {
		return usagef("templates create needs --display-name")
	}
	p, err := c.inProject("templates")
	if err != nil {
		return err
	}
	body := map[string]any{"displayName": a.displayName, "description": a.description}
	if a.public {
		body["visibility"] = "VISIBILITY_PUBLIC"
	}
	b, err := c.call("POST", p, body)
	if err != nil {
		return err
	}
	return show1[template](c, b, templateHeader)
}

// templatesPublish sends the folder dir as the Template's next version.
// The API checks the manifest and the files, and its error names the
// file and the line.
func (c *cli) templatesPublish(a []string) error {
	p, err := c.templatePath(a[0])
	if err != nil {
		return err
	}
	files, err := templateFiles(a[1])
	if err != nil {
		return err
	}
	var bundle bytes.Buffer
	z := zip.NewWriter(&bundle)
	for _, f := range files {
		w, err := z.Create(f.Path)
		if err != nil {
			return err
		}
		if _, err := w.Write(f.Content); err != nil {
			return err
		}
	}
	if err := z.Close(); err != nil {
		return err
	}
	b, err := c.call("POST", p+"/versions", map[string]any{"bundle": bundle.Bytes()})
	if err != nil {
		return err
	}
	return show1[templateVersion](c, b, templateVersionHeader)
}

// templateFiles reads the folder dir as a version's files: every regular
// file, without those whose names start with a dot, such as .git. It
// refuses a link or any other file that is not a regular file, which a
// version cannot hold.
func templateFiles(dir string) ([]templateFile, error) {
	files := []templateFile{}
	size := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case d.IsDir():
			return nil
		case !d.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file: a Template has no links", p)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p) //nolint:gosec // G304: a file of the folder the user names
		if err != nil {
			return err
		}
		if size += len(b); size > maxTemplateSize {
			return fmt.Errorf("the files of %s are more than %d MiB together", dir, maxTemplateSize>>20)
		}
		if files = append(files, templateFile{Path: filepath.ToSlash(rel), Content: b}); len(files) > maxTemplateFiles {
			return fmt.Errorf("%s has more than %d files", dir, maxTemplateFiles)
		}
		return nil
	})
	return files, err
}

func (c *cli) templatesVersions(a []string) error {
	p, err := c.templatePath(a[0])
	if err != nil {
		return err
	}
	vs, b, err := list[templateVersion](c, p+"/versions", "templateVersions")
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, v := range vs {
		rows = append(rows, v.row())
	}
	return c.show(b, templateVersionHeader, rows)
}

func (c *cli) templatesDelete(arg string, force bool) error {
	p, err := c.templatePath(arg)
	if err != nil {
		return err
	}
	if force {
		p += "?force=true"
	}
	if _, err := c.call("DELETE", p, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.errw, "Deleted the Template %s.\n", last(arg))
	return nil
}

// installArgs are the flags of install and installations update.
type installArgs struct {
	agents, inputs listFlag
	preview        bool
}

func (a *installArgs) flags(fs *flag.FlagSet) {
	fs.Var(&a.agents, "agent", "")
	fs.Var(&a.inputs, "credential", "")
	fs.BoolVar(&a.preview, "validate-only", false, "")
}
func selections(args listFlag, project, kind string) (map[string]string, error) {
	out := map[string]string{}
	for _, x := range args {
		k, id, ok := strings.Cut(x, "=")
		if !ok || k == "" || last(id) == "" || out[k] != "" {
			return nil, usagef("expected a unique NAME=ID")
		}
		out[k] = project + "/" + kind + "/" + last(id)
	}
	return out, nil
}
func (a installArgs) installQuery() url.Values {
	q := url.Values{}
	if a.preview {
		q.Set("validateOnly", "true")
	}
	return q
}

// templateVersionName is the version TEMPLATE@VERSION names, or the
// Template's latest without @VERSION.
func (c *cli) templateVersionName(arg string) (string, error) {
	t, v, pinned := strings.Cut(arg, "@")
	p, err := c.templatePath(t)
	if err != nil {
		return "", err
	}
	name := strings.TrimPrefix(p, "/v1/")
	if pinned {
		return name + "/versions/" + url.PathEscape(v), nil
	}
	var tpl template
	if err := c.get(p, &tpl); err != nil {
		return "", err
	}
	if tpl.LatestVersion == "" {
		return "", fmt.Errorf("the Template %s has no version yet: templates publish sends one", last(t))
	}
	return tpl.LatestVersion, nil
}

func (c *cli) install(arg string, a installArgs) error {
	base, err := c.projectPath()
	if err != nil {
		return err
	}
	project := strings.TrimPrefix(base, "/v1/")
	agents, err := selections(a.agents, project, "identities")
	if err != nil {
		return err
	}
	inputs, err := selections(a.inputs, project, "credentials")
	if err != nil {
		return err
	}
	version, err := c.templateVersionName(arg)
	if err != nil {
		return err
	}
	body := map[string]any{"templateVersion": version, "agents": agents, "credentials": inputs}
	q := a.installQuery()
	p := "/v1/" + project + "/installations"
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	b, err := c.call("POST", p, body)
	if err != nil {
		return err
	}
	return c.showInstallation(b)
}

// showInstallation prints the Installation and, below the table, what it
// wrote.
func (c *cli) showInstallation(b []byte) error {
	if err := show1[installation](c, b, installationHeader); err != nil || c.format == "json" {
		return err
	}
	var i installation
	if err := json.Unmarshal(b, &i); err != nil {
		return err
	}
	for _, part := range i.Parts {
		fmt.Fprintln(c.out, part.Action, part.Path, part.Resource, part.AuthorizeURI)
	}
	return nil
}

func (c *cli) installationPath(arg string) (string, error) {
	return c.inProject("installations/" + url.PathEscape(last(arg)))
}

func (c *cli) installationsList([]string) error {
	return showAll[installation](c, "installations", installationHeader)
}

func (c *cli) installationsGet(a []string) error {
	p, err := c.installationPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("GET", p, nil)
	if err != nil {
		return err
	}
	return c.showInstallation(b)
}

func (c *cli) installationsDelete(a []string) error {
	p, err := c.installationPath(a[0])
	if err != nil {
		return err
	}
	if _, err := c.call("DELETE", p, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.errw, "Removed the parts of Installation %s.\n", last(a[0]))
	return nil
}

// installationsUpdate selects a published version of the same Template.
func (c *cli) installationsUpdate(a []string, ia installArgs) error {
	if len(a) < 1 || len(a) > 2 {
		return usagef("usage: teleonomy installations update INSTALLATION [VERSION] [--credential NAME=C ...]")
	}
	p, err := c.installationPath(a[0])
	if err != nil {
		return err
	}
	project, _, _ := strings.Cut(strings.TrimPrefix(p, "/v1/"), "/installations/")
	body := map[string]any{}
	mask := []string{}
	if len(a) == 2 {
		version := a[1]
		if !strings.HasPrefix(version, "projects/") {
			var cur installation
			if err := c.get(p, &cur); err != nil {
				return err
			}
			t, _, _ := strings.Cut(cur.TemplateVersion, "/versions/")
			version = t + "/versions/" + url.PathEscape(version)
		}
		body["templateVersion"], mask = version, append(mask, "templateVersion")
	}
	if len(ia.inputs) > 0 {
		inputs, err := selections(ia.inputs, project, "credentials")
		if err != nil {
			return err
		}
		body["credentials"], mask = inputs, append(mask, "credentials")
	}
	if len(mask) == 0 {
		var cur installation
		if err := c.get(p, &cur); err != nil {
			return err
		}
		body["templateVersion"], mask = cur.TemplateVersion, append(mask, "templateVersion")
	}
	q := ia.installQuery()
	q.Set("updateMask", strings.Join(mask, ","))
	b, err := c.call("PATCH", p+"?"+q.Encode(), body)
	if err != nil {
		return err
	}
	return c.showInstallation(b)
}

func templateCommands() map[string]command {
	var all, force bool
	var ta templateArgs
	var ia installArgs
	return map[string]command{
		"templates list": {args: "[--all]", flags: func(fs *flag.FlagSet) { fs.BoolVar(&all, "all", false, "") },
			run: func(c *cli, _ []string) error { return c.templatesList(all) }},
		"templates get": {args: "TEMPLATE", nargs: 1, run: (*cli).templatesGet},
		"templates create": {args: "--display-name NAME [--description TEXT] [--public]", flags: ta.flags,
			run: func(c *cli, _ []string) error { return c.templatesCreate(ta) }},
		"templates publish":  {args: "TEMPLATE DIR", nargs: 2, run: (*cli).templatesPublish},
		"templates versions": {args: "TEMPLATE", nargs: 1, run: (*cli).templatesVersions},
		"templates delete": {args: "TEMPLATE [--force]", nargs: 1, flags: func(fs *flag.FlagSet) { fs.BoolVar(&force, "force", false, "") },
			run: func(c *cli, a []string) error { return c.templatesDelete(a[0], force) }},
		"install": {args: "TEMPLATE[@VERSION] [--agent NAME=I ...] [--credential NAME=C ...] [--validate-only]",
			nargs: 1, flags: ia.flags, run: func(c *cli, a []string) error { return c.install(a[0], ia) }},
		"installations list":   {run: (*cli).installationsList},
		"installations get":    {args: "INSTALLATION", nargs: 1, run: (*cli).installationsGet},
		"installations delete": {args: "INSTALLATION", nargs: 1, run: (*cli).installationsDelete},
		"installations update": {args: "INSTALLATION [VERSION] [--credential NAME=C ...] [--validate-only]",
			nargs: anyArgs, flags: ia.flags, run: func(c *cli, a []string) error { return c.installationsUpdate(a, ia) }},
	}
}
