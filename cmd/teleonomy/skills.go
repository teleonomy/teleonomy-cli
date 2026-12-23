package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// A project's skills and a managed Principal's Agent Config. A skill is a folder with SKILL.md at its
// root, sent to the API as a zip.

// The API's limits of a skill's folder, checked here to fail before the upload.
const (
	maxSkillArchive = 20 << 20
	maxSkillFiles   = 1000
)

// skillTimeout bounds a request that carries a skill's archive, up to about
// 27 MiB in base64, instead of the client's 30 s.
const skillTimeout = 5 * time.Minute

type skill struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Revision    string    `json:"revision"`
	UpdateTime  time.Time `json:"updateTime"`
}

func (s skill) row() []string {
	return []string{last(s.Name), last(s.Revision), day(s.UpdateTime), s.Description}
}

var skillHeader = []string{"NAME", "REVISION", "UPDATED", "DESCRIPTION"}

type skillRevision struct {
	Name       string    `json:"name"`
	Sha256     string    `json:"sha256"`
	SizeBytes  string    `json:"sizeBytes"` // an int64, a string in JSON
	Creator    string    `json:"creator"`
	CreateTime time.Time `json:"createTime"`
	Archive    []byte    `json:"archive"`
}

func (r skillRevision) row() []string {
	return []string{last(r.Name), day(r.CreateTime), r.SizeBytes, r.Creator, r.Sha256}
}

var skillRevisionHeader = []string{"REVISION", "CREATED", "BYTES", "CREATOR", "SHA256"}

// skillPath is the path of the skill NAME of the project.
func (c *cli) skillPath(name string) (string, error) {
	return c.inProject("skills/" + url.PathEscape(last(name)))
}

// skillsPush sends the folder dir as a new revision of the skill its
// SKILL.md names, and creates the skill when the project has none of that name.
func (c *cli) skillsPush(dir string) error {
	md, err := os.ReadFile(filepath.Join(dir, "SKILL.md")) //nolint:gosec // G304: the folder the user names
	if err != nil {
		return fmt.Errorf("%s needs SKILL.md at its root: %w", dir, err)
	}
	name, err := skillName(md)
	if err != nil {
		return err
	}
	archive, err := zipSkill(dir)
	if err != nil {
		return err
	}
	p, err := c.skillPath(name)
	if err != nil {
		return err
	}
	c.http.Timeout = skillTimeout
	body := map[string]any{"archive": archive}
	_, err = c.call("GET", p, nil)
	var e *apiError
	var b []byte
	switch {
	case errors.As(err, &e) && e.status == http.StatusNotFound:
		parent, perr := c.inProject("skills")
		if perr != nil {
			return perr
		}
		b, err = c.call("POST", parent+"?"+url.Values{"skillId": {name}}.Encode(), body)
	case err == nil:
		b, err = c.call("PATCH", p+"?updateMask=archive", body)
	}
	if err != nil {
		return err
	}
	return show1[skill](c, b, skillHeader)
}

// skillName is the name in the front matter of SKILL.md; the API checks
// the rest.
func skillName(md []byte) (string, error) {
	text := strings.ReplaceAll(string(md), "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	head, _, closed := strings.Cut(rest, "\n---")
	var fm struct {
		Name string `yaml:"name"`
	}
	if !ok || !closed || yaml.Unmarshal([]byte(head), &fm) != nil || fm.Name == "" {
		return "", errors.New("SKILL.md needs front matter between --- lines with a name and a description")
	}
	return fm.Name, nil
}

// zipSkill packs the folder dir as a skill's archive: its files and
// folders, without those whose names start with a dot, such as .git. It
// refuses a link or any other file that is not a regular file, as the API
// would.
func zipSkill(dir string) ([]byte, error) {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	files := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		name := filepath.ToSlash(rel)
		switch {
		case d.IsDir():
			_, err := z.CreateHeader(&zip.FileHeader{Name: name + "/"})
			return err
		case !d.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file: a skill has no links", p)
		}
		if files++; files > maxSkillFiles {
			return fmt.Errorf("%s has more than %d files", dir, maxSkillFiles)
		}
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		if err != nil {
			return err
		}
		f, err := os.Open(p) //nolint:gosec // G304: a file of the folder the user names
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(w, f)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	if buf.Len() > maxSkillArchive {
		return nil, fmt.Errorf("%s zips to more than %d MiB", dir, maxSkillArchive>>20)
	}
	return buf.Bytes(), nil
}

func (c *cli) skillsList([]string) error {
	return showAll[skill](c, "skills", skillHeader)
}

func (c *cli) skillsGet(a []string) error {
	p, err := c.skillPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("GET", p, nil)
	if err != nil {
		return err
	}
	return show1[skill](c, b, skillHeader)
}

func (c *cli) skillsRevisions(a []string) error {
	p, err := c.skillPath(a[0])
	if err != nil {
		return err
	}
	rs, b, err := list[skillRevision](c, p+"/revisions", "skillRevisions")
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, r := range rs {
		rows = append(rows, r.row())
	}
	return c.show(b, skillRevisionHeader, rows)
}

func (c *cli) skillsDelete(a []string) error {
	p, err := c.skillPath(a[0])
	if err != nil {
		return err
	}
	if _, err := c.call("DELETE", p, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.errw, "Deleted the skill %s.\n", last(a[0]))
	return nil
}

// skillsPull writes a revision of the skill, its latest without one, into
// dir, ./NAME without one. dir must be empty or not exist, so that no file
// of another folder is replaced or left mixed in.
func (c *cli) skillsPull(a []string, revision string) error {
	if len(a) < 1 || len(a) > 2 {
		return usagef("usage: teleonomy skills pull NAME [DIR] [--revision R]")
	}
	p, err := c.skillPath(a[0])
	if err != nil {
		return err
	}
	dir := last(a[0])
	if len(a) == 2 {
		dir = a[1]
	}
	c.http.Timeout = skillTimeout
	if revision == "" {
		var s skill
		if err := c.get(p, &s); err != nil {
			return err
		}
		revision = s.Revision
	}
	b, err := c.call("GET", p+"/revisions/"+url.PathEscape(last(revision))+"?view=SKILL_REVISION_VIEW_FULL", nil)
	if err != nil {
		return err
	}
	var r skillRevision
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	if sum := sha256.Sum256(r.Archive); hex.EncodeToString(sum[:]) != r.Sha256 {
		return fmt.Errorf("the archive of %s does not match its SHA-256", r.Name)
	}
	if err := emptyDir(dir); err != nil {
		return err
	}
	if err := unzipSkill(r.Archive, dir); err != nil {
		return err
	}
	fmt.Fprintf(c.errw, "Wrote %s of the skill %s into %s.\n", last(r.Name), last(a[0]), dir)
	return nil
}

// emptyDir makes dir, or checks that it is empty.
func emptyDir(dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return usagef("%s is not empty: pull into a new folder", dir)
	}
	return nil
}

// unzipSkill writes the archive's folders and regular files into dir,
// through an os.Root so that no name leads out of it. It refuses a link,
// a name twice and more than the API's limits, counting what it reads, not
// what the zip says.
func unzipSkill(archive []byte, dir string) error {
	z, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return fmt.Errorf("the archive is not a zip: %w", err)
	}
	if len(z.File) > 2*maxSkillFiles { // folders and files
		return fmt.Errorf("the archive has more than %d entries", 2*maxSkillFiles)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	left := int64(maxSkillArchive)
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		if strings.Contains(f.Name, `\`) || !fs.ValidPath(name) || name == "." {
			return fmt.Errorf("the archive has the path %q", f.Name)
		}
		mode := f.Mode()
		if mode.IsDir() {
			if err := root.MkdirAll(name, 0o750); err != nil {
				return err
			}
			continue
		}
		if !mode.IsRegular() {
			return fmt.Errorf("%s in the archive is not a regular file", name)
		}
		if err := root.MkdirAll(path.Dir(name), 0o750); err != nil {
			return err
		}
		n, err := unzipFile(root, f, name, left)
		if err != nil {
			return err
		}
		left -= n
	}
	return nil
}

func unzipFile(root *os.Root, f *zip.File, name string, left int64) (int64, error) {
	r, err := f.Open()
	if err != nil {
		return 0, fmt.Errorf("%s in the archive: %w", name, err)
	}
	defer r.Close()
	w, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(w, io.LimitReader(r, left+1))
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return 0, fmt.Errorf("%s in the archive: %w", name, err)
	case n > left:
		return 0, fmt.Errorf("the archive unpacks to more than %d MiB", maxSkillArchive>>20)
	}
	return n, nil
}

// configArgs are the flags of principals config set; a field is sent, and
// named in the update mask, only when its flag is given.
type configArgs struct {
	instructions, claudeSettings, codexConfig fileFlag
	skills, mcp                               listFlag
}

// fileFlag is the name of a file, - for stdin, and whether it was given.
type fileFlag struct {
	name string
	set  bool
}

func (f *fileFlag) String() string     { return f.name }
func (f *fileFlag) Set(v string) error { f.name, f.set = v, true; return nil }

func (a *configArgs) flags(fs *flag.FlagSet) {
	fs.Var(&a.instructions, "instructions-file", "")
	fs.Var(&a.claudeSettings, "claude-settings", "")
	fs.Var(&a.codexConfig, "codex-config", "")
	fs.Var(&a.skills, "skill", "")
	fs.Var(&a.mcp, "mcp", "")
}

type skillUse struct {
	Skill    string `json:"skill"`
	Revision string `json:"revision,omitempty"`
}

type mcpServer struct {
	Name       string `json:"name"`
	URI        string `json:"uri"`
	Connection string `json:"credential,omitempty"`
}

// configUpdate is the body and the update mask of an UpdateAgentConfig of
// the project, "projects/prj_x", from the flags. A --skill or --mcp whose
// value is empty clears its list.
func (a configArgs) configUpdate(project string, read func(string) ([]byte, error)) (map[string]any, []string, error) {
	body := map[string]any{}
	var mask []string
	for _, f := range []struct {
		flag  fileFlag
		field string
	}{{a.instructions, "instructions"}, {a.claudeSettings, "claudeSettings"}, {a.codexConfig, "codexConfig"}} {
		if !f.flag.set {
			continue
		}
		b, err := read(f.flag.name)
		if err != nil {
			return nil, nil, err
		}
		body[f.field], mask = string(b), append(mask, f.field)
	}
	if len(a.skills) > 0 {
		uses := []skillUse{}
		for _, s := range a.skills {
			if s == "" {
				continue
			}
			name, rev, _ := strings.Cut(s, "@")
			u := skillUse{Skill: project + "/skills/" + name}
			if rev != "" {
				u.Revision = u.Skill + "/revisions/" + rev
			}
			uses = append(uses, u)
		}
		body["skills"], mask = uses, append(mask, "skills")
	}
	if len(a.mcp) > 0 {
		servers := []mcpServer{}
		for _, m := range a.mcp {
			if m == "" {
				continue
			}
			name, rest, ok := strings.Cut(m, "=")
			uri, conn, _ := strings.Cut(rest, ",credential=")
			if !ok || name == "" || uri == "" {
				return nil, nil, usagef("--mcp is NAME=URL or NAME=URL,credential=CREDENTIAL, not %q", m)
			}
			s := mcpServer{Name: name, URI: uri}
			if conn != "" {
				s.Connection = project + "/credentials/" + last(conn)
			}
			servers = append(servers, s)
		}
		body["mcpServers"], mask = servers, append(mask, "mcpServers")
	}
	if len(mask) == 0 {
		return nil, nil, usagef("identities config set needs --instructions-file, --skill, --mcp, --claude-settings or --codex-config")
	}
	return body, mask, nil
}

// readFile reads a file the user names, or stdin for -.
func (c *cli) readFile(name string) ([]byte, error) {
	if name == "-" {
		return io.ReadAll(io.LimitReader(c.in, 1<<20))
	}
	return os.ReadFile(name) //nolint:gosec // G304: the file the user names
}

func (c *cli) configPath(principal string) (string, error) {
	p, err := c.principalPath(principal)
	if err != nil {
		return "", err
	}
	return p + "/agentConfig", nil
}

// showJSON prints the API's JSON indented, whatever --format is: a config
// holds texts that do not fit a table.
func (c *cli) showJSON(b []byte) error {
	format := c.format
	c.format = "json"
	defer func() { c.format = format }()
	return c.show(b, nil, nil)
}

func (c *cli) principalsConfigGet(a []string) error {
	p, err := c.configPath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call("GET", p, nil)
	if err != nil {
		return err
	}
	return c.showJSON(b)
}

func (c *cli) principalsConfigSet(principal string, a configArgs) error {
	p, err := c.configPath(principal)
	if err != nil {
		return err
	}
	project, _, _ := strings.Cut(strings.TrimPrefix(p, "/v1/"), "/identities/")
	body, mask, err := a.configUpdate(project, c.readFile)
	if err != nil {
		return err
	}
	b, err := c.call("PATCH", p+"?"+url.Values{"updateMask": {strings.Join(mask, ",")}}.Encode(), body)
	if err != nil {
		return err
	}
	return c.showJSON(b)
}
