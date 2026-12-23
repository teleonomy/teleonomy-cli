package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/term"

	"github.com/teleonomy/teleonomy-cli/internal/tunnel"
)

// Machines and SSH keys belong to a project. The control API answers a change
// to a machine at once; the commands here wait for its state.

var (
	// How often a waiting command reads the machine, and for how long.
	pollEvery = time.Second
	waitLimit = 5 * time.Minute
	// machines ssh starts ssh again this many times in a row when the
	// connection fails or is cut, this far apart.
	sshRetries    = 5
	sshRetryPause = 2 * time.Second
)

type machine struct {
	Name             string `json:"name"`
	DisplayName      string `json:"displayName"`
	State            string `json:"state"`
	Cpus             int    `json:"cpus"`
	MemoryLimitBytes string `json:"memoryLimitBytes"` // an int64, which proto JSON writes as a string
	// What the machine uses now, absent unless it is running: its guest's
	// memory, and CPUs as the host counts them (0.9 is 90% of one).
	MemoryUsedBytes string   `json:"memoryUsedBytes"`
	CpusUsed        *float64 `json:"cpusUsed"`
	Image           string   `json:"image"`
	// The volume the machine boots from, by its name.
	BootVolume struct {
		Volume string `json:"volume"`
	} `json:"bootVolume"`
	SSHUser   string `json:"sshUser"`
	Principal string `json:"identity"`
	// The version of the platform programs the guest runs, and whether it is
	// not the current release's: a stop and a start update them.
	// Set for a deleted machine: when it was deleted, and when it goes for good.
	DeleteTime string `json:"deleteTime"`
	PurgeTime  string `json:"purgeTime"`
	// The boot volume, as bootVolume reads it; not part of the machine's JSON.
	boot volume
}

// volume is a volume of the project, as the API shows it.
type volume struct {
	Name      string `json:"name"`
	SizeBytes string `json:"sizeBytes"`
	// How much of the volume takes no more files, as the guest last said;
	// empty until it has.
	UsedBytes string `json:"usedBytes"`
}

// bootVolume reads the machine's boot volume into m. A volume that cannot
// be read leaves VOLUME empty rather than failing the command.
func (c *cli) bootVolume(m *machine) {
	if m.BootVolume.Volume != "" {
		_ = c.get("/v1/"+m.BootVolume.Volume, &m.boot)
	}
}

var machineHeader = []string{"ID", "NAME", "STATE", "CPUS", "MEMORY", "VOLUME", "IMAGE"}

func (m machine) row() []string {
	st := strings.TrimPrefix(m.State, "STATE_")
	if m.DeleteTime != "" {
		st = "DELETED"
	}
	return []string{last(m.Name), m.DisplayName, st, m.cpus(), m.memory(), m.volume(), m.Image}
}

// cpus shows the vCPUs and, while the machine runs, the share of them in use now.
func (m machine) cpus() string {
	if m.CpusUsed == nil || m.Cpus <= 0 {
		return strconv.Itoa(m.Cpus)
	}
	return fmt.Sprintf("%d (%.0f%% used)", m.Cpus, 100**m.CpusUsed/float64(m.Cpus))
}

// memory shows the memory limit and, while the machine runs, the share of it the guest uses now.
func (m machine) memory() string {
	share, ok := ratio(m.MemoryUsedBytes, m.MemoryLimitBytes)
	if !ok {
		return size(m.MemoryLimitBytes)
	}
	return fmt.Sprintf("%s (%.0f%% used)", size(m.MemoryLimitBytes), 100*share)
}

// ratio is used over total, both numbers of bytes, and whether both are known.
func ratio(used, total string) (float64, bool) {
	u, err1 := strconv.ParseFloat(used, 64)
	t, err2 := strconv.ParseFloat(total, 64)
	if err1 != nil || err2 != nil || t <= 0 {
		return 0, false
	}
	return u / t, true
}

// fullAt is the share of the volume in use from which get and ssh warn.
const fullAt = 0.9

// used is the share of the volume in use, and whether the guest has said.
func (m machine) used() (float64, bool) {
	return ratio(m.boot.UsedBytes, m.boot.SizeBytes)
}

// volume shows the volume's size and, once the guest has said, how much of it is in use.
func (m machine) volume() string {
	if m.boot.SizeBytes == "" {
		return ""
	}
	share, ok := m.used()
	if !ok {
		return size(m.boot.SizeBytes)
	}
	return fmt.Sprintf("%s (%.0f%% used)", size(m.boot.SizeBytes), 100*share)
}

// warnFull says, on stderr, that the machine's volume is nearly full: when
// it is full the guest's writes fail. Only get and ssh say it, about the one
// machine asked for; list shows the share in VOLUME and says nothing more.
func (c *cli) warnFull(arg string, m machine) {
	if share, ok := m.used(); ok && share >= fullAt && m.DeleteTime == "" {
		fmt.Fprintf(c.errw, "Warning: %s's volume is %.0f%% full. When it is full, programs in the machine cannot write. Delete files, or grow the volume: teleonomy machines resize %s --size SIZE.\n", arg, 100*share, arg)
	}
}

// size shows a number of bytes in GiB.
func size(bytes string) string {
	n, _ := strconv.ParseFloat(bytes, 64)
	return strconv.FormatFloat(n/(1<<30), 'g', 4, 64) + "G"
}

// parseSize reads 8G, 8GiB, 512M, 512MiB or a number of bytes.
func parseSize(s string) (int64, error) {
	num, shift := strings.TrimSuffix(strings.ToUpper(s), "IB"), 0
	switch {
	case strings.HasSuffix(num, "G"):
		num, shift = num[:len(num)-1], 30
	case strings.HasSuffix(num, "M"):
		num, shift = num[:len(num)-1], 20
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n <= 0 || n > 1<<62>>shift {
		return 0, usagef("%q is not a size: write 8G, 512M or a number of bytes", s)
	}
	return n << shift, nil
}

// exitCode ends the CLI with the exit code of the program it ran.
type exitCode int

func (e exitCode) Error() string { return "exit status " + strconv.Itoa(int(e)) }

// projectPath is the path of the project a project-level command acts on.
func (c *cli) projectPath() (string, error) {
	id, err := c.resolveProject()
	if err != nil {
		return "", err
	}
	return "/v1/projects/" + url.PathEscape(id), nil
}

// machinePath is the path of the machine with this id (mch_…) or name.
// A name is a machine that is not deleted.
func (c *cli) machinePath(arg string) (string, error) { return c.machinePathIn(arg, false) }

// machinePathIn is machinePath, where a name may also be that of a deleted
// machine when deleted is true: the machine that has the name now if there
// is one, otherwise the one deleted machine that had it. A name freed at a
// delete may have been taken since, or deleted again.
func (c *cli) machinePathIn(arg string, deleted bool) (string, error) {
	base, err := c.projectPath()
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(arg, "mch_") {
		return base + "/machines/" + url.PathEscape(arg), nil
	}
	path := base + "/machines"
	if deleted {
		path += "?showDeleted=true"
	}
	ms, _, err := list[machine](c, path, "machines")
	if err != nil {
		return "", err
	}
	var gone []string
	for _, m := range ms {
		switch {
		case m.DisplayName != arg:
		case m.DeleteTime == "":
			return "/v1/" + m.Name, nil
		default:
			gone = append(gone, m.Name)
		}
	}
	switch len(gone) {
	case 0:
		return "", fmt.Errorf("no machine named %q in the project", arg)
	case 1:
		return "/v1/" + gone[0], nil
	}
	ids := make([]string, len(gone))
	for i, g := range gone {
		ids[i] = last(g)
	}
	return "", fmt.Errorf("%d deleted machines were named %q; give the id of one: %s", len(gone), arg, strings.Join(ids, ", "))
}

// machineNamed reads the machine; with deleted, as machinePathIn finds it.
func (c *cli) machineNamed(arg string, deleted bool) (machine, []byte, error) {
	var m machine
	p, err := c.machinePathIn(arg, deleted)
	if err != nil {
		return m, nil, err
	}
	b, err := c.call("GET", p, nil)
	if err != nil {
		return m, nil, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, nil, err
	}
	c.bootVolume(&m)
	return m, b, nil
}

// wait reads the machine until it has the state want. A machine that is
// being created may not be readable at first.
func (c *cli) wait(name, want string, creating bool) ([]byte, error) {
	var m machine
	for end := time.Now().Add(waitLimit); ; time.Sleep(pollEvery) {
		b, err := c.call("GET", "/v1/"+name, nil)
		var ae *apiError
		switch {
		case creating && errors.As(err, &ae) && ae.status == http.StatusNotFound:
		case err != nil:
			return nil, err
		default:
			if err := json.Unmarshal(b, &m); err != nil {
				return nil, err
			}
			if m.State == want {
				return b, nil
			}
			if m.State == "STATE_FAILED" {
				return nil, fmt.Errorf("machine %s failed: start it again with teleonomy machines start, or delete it", last(name))
			}
		}
		if time.Now().After(end) {
			return nil, fmt.Errorf("machine %s is still %s after %s; see teleonomy machines get %s",
				last(name), strings.TrimPrefix(m.State, "STATE_"), waitLimit, last(name))
		}
	}
}

func (c *cli) showMachine(b []byte) error {
	var m machine
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	c.bootVolume(&m)
	return c.show(b, machineHeader, [][]string{m.row()})
}

type machineArgs struct {
	cpus      int
	memory    string
	size      string
	principal string
	noWait    bool
}

func (o *machineArgs) flags(fs *flag.FlagSet) {
	fs.IntVar(&o.cpus, "cpus", 0, "")
	fs.StringVar(&o.memory, "memory", "", "")
	fs.StringVar(&o.size, "size", "", "")
	fs.StringVar(&o.principal, "identity", "", "")
	o.wait(fs)
}

func (o *machineArgs) wait(fs *flag.FlagSet) { fs.BoolVar(&o.noWait, "no-wait", false, "") }

func (c *cli) machinesCreate(a []string, o machineArgs) error {
	base, err := c.projectPath()
	if err != nil {
		return err
	}
	body := map[string]any{}
	if len(a) == 1 {
		body["displayName"] = a[0]
	}
	if o.cpus != 0 {
		body["cpus"] = o.cpus
	}
	if o.memory != "" {
		n, err := parseSize(o.memory)
		if err != nil {
			return err
		}
		body["memoryLimitBytes"] = strconv.FormatInt(n, 10)
	}
	if o.size != "" {
		n, err := parseSize(o.size)
		if err != nil {
			return err
		}
		body["bootVolume"] = map[string]string{"sizeBytes": strconv.FormatInt(n, 10)}
	}
	if o.principal != "" {
		path, err := c.principalPath(o.principal)
		if err != nil {
			return err
		}
		body["identity"] = strings.TrimPrefix(path, "/v1/")
	}
	// Before the machine exists, so that the first tunnel to it writes the key into its guest.
	// A machine is still worth having without one: a key can be added later.
	if _, err := c.sshIdentity(base); err != nil {
		fmt.Fprintf(c.errw, "No SSH key was registered (%v); add one with teleonomy ssh-keys add.\n", err)
	}
	b, err := c.call("POST", base+"/machines", body)
	if err != nil {
		return err
	}
	var m machine
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	if !o.noWait {
		if b, err = c.wait(m.Name, "STATE_RUNNING", true); err != nil {
			return err
		}
	}
	return c.showMachine(b)
}

// machinesList lists the project's machines; with deleted, the deleted
// ones too, with the time each goes for good.
func (c *cli) machinesList(deleted bool) error {
	base, err := c.projectPath()
	if err != nil {
		return err
	}
	path, header := base+"/machines", machineHeader
	if deleted {
		path, header = path+"?showDeleted=true", append(slices.Clone(machineHeader), "PURGE")
	}
	ms, b, err := list[machine](c, path, "machines")
	if err != nil {
		return err
	}
	// The project's volumes once, rather than one request per machine. Without
	// them, as from an API that does not have them yet, the column is empty.
	vs, _, _ := list[volume](c, base+"/volumes", "volumes")
	byName := map[string]volume{}
	for _, v := range vs {
		byName[v.Name] = v
	}
	rows := [][]string{}
	for _, m := range ms {
		m.boot = byName[m.BootVolume.Volume]
		r := m.row()
		if deleted {
			r = append(r, m.PurgeTime)
		}
		rows = append(rows, r)
	}
	return c.show(b, header, rows)
}

func (c *cli) machinesGet(a []string) error {
	m, b, err := c.machineNamed(a[0], true)
	if err != nil {
		return err
	}
	c.warnFull(a[0], m)
	return c.showMachine(b)
}

// process is a process of a machine, as the API shows it.
type process struct {
	Pid         int     `json:"pid"`
	User        string  `json:"user"`
	CPUUsage    float64 `json:"cpuUsage"`    // 1 is one whole CPU
	MemoryBytes string  `json:"memoryBytes"` // an int64, which proto JSON writes as a string
	CPUDuration string  `json:"cpuDuration"` // seconds, such as "61.500s"
	Command     string  `json:"command"`
}

// machinesPs lists the processes that run on the machine now, as its guest
// says: the share of one CPU each used in the last half second, the memory
// it holds, and the CPU time it has used.
func (c *cli) machinesPs(arg string) error {
	p, err := c.machinePath(arg)
	if err != nil {
		return err
	}
	b, err := c.call("GET", p+"/processes", nil)
	if err != nil {
		return err
	}
	var out struct {
		Processes []process `json:"processes"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return err
	}
	rows := [][]string{}
	for _, p := range out.Processes {
		mem, _ := strconv.ParseFloat(p.MemoryBytes, 64)
		used, _ := time.ParseDuration(p.CPUDuration)
		rows = append(rows, []string{
			strconv.Itoa(p.Pid), p.User, fmt.Sprintf("%.1f", 100*p.CPUUsage), fmt.Sprintf("%.0fM", mem/(1<<20)),
			used.Round(time.Second).String(), p.Command,
		})
	}
	return c.show(b, []string{"PID", "USER", "%CPU", "MEM", "TIME", "COMMAND"}, rows)
}

// machinesDelete deletes the machine, which is kept until its purge time;
// with force it removes the machine for good now, deleted or not.
func (c *cli) machinesDelete(arg string, force bool) error {
	p, err := c.machinePathIn(arg, force)
	if err != nil {
		return err
	}
	if force {
		var m machine
		if err := c.get(p, &m); err != nil {
			return err
		}
		if _, err := c.call("POST", p+":expunge", nil); err != nil {
			return err
		}
		if m.Principal != "" {
			fmt.Fprintf(c.errw, "Removed %s for good. Its volume is kept for the identity's next machine.\n", arg)
		} else {
			fmt.Fprintf(c.errw, "Removed %s for good, with its volume if that was made with it.\n", arg)
		}
		return nil
	}
	b, err := c.call("DELETE", p, nil)
	if err != nil {
		return err
	}
	var m machine
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	fmt.Fprintf(c.errw, "Deleted %s. It is stopped and kept, with its volume, until %s: bring it back with teleonomy machines undelete %s, or remove it now with teleonomy machines delete %s --force.\n",
		arg, m.PurgeTime, last(m.Name), last(m.Name))
	return nil
}

// machinesUndelete brings a deleted machine back, stopped.
func (c *cli) machinesUndelete(arg string) error {
	p, err := c.machinePathIn(arg, true)
	if err != nil {
		return err
	}
	b, err := c.call("POST", p+":undelete", nil)
	if err != nil {
		return err
	}
	fmt.Fprintf(c.errw, "Undeleted %s. It is stopped: start it with teleonomy machines start %s.\n", arg, arg)
	return c.showMachine(b)
}

// machinesResize grows the machine's boot volume. The API refuses it unless
// the machine is stopped; the guest sees the new size at its next boot.
func (c *cli) machinesResize(arg, sizeArg string) error {
	n, err := parseSize(sizeArg)
	if err != nil {
		return err
	}
	m, b, err := c.machineNamed(arg, false)
	if err != nil {
		return err
	}
	if _, _, err := c.grow(m.BootVolume.Volume, n); err != nil {
		return err
	}
	return c.showMachine(b)
}

// machinesRename gives the machine another name, in any state.
func (c *cli) machinesRename(arg, name string) error {
	p, err := c.machinePath(arg)
	if err != nil {
		return err
	}
	b, err := c.call("PATCH", p+"?updateMask=displayName", map[string]string{"displayName": name})
	if err != nil {
		return err
	}
	return c.showMachine(b)
}

// machinesChange asks for a change of state and waits for it.
func (c *cli) machinesChange(arg, verb, want string, noWait bool) error {
	p, err := c.machinePath(arg)
	if err != nil {
		return err
	}
	b, err := c.call("POST", p+":"+verb, nil)
	if err != nil {
		return err
	}
	if !noWait {
		if b, err = c.wait(strings.TrimPrefix(p, "/v1/"), want, false); err != nil {
			return err
		}
	}
	return c.showMachine(b)
}

// SSH

type sshKey struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	PublicKey   string `json:"publicKey"`
}

// bare is the type and key of a public key line, without its comment.
func bare(line string) string {
	f := strings.Fields(line)
	if len(f) < 2 {
		return ""
	}
	return f[0] + " " + f[1]
}

func (c *cli) addKey(base, pub string) ([]byte, error) {
	host, err := os.Hostname()
	if err != nil {
		host = "" // the server names the key from its comment
	}
	return c.call("POST", base+"/sshKeys", map[string]string{"displayName": host, "publicKey": strings.TrimSpace(pub)})
}

// sshIdentity is the private key file whose public key the project has. It
// is ~/.ssh/id_ed25519, else a key made for the CLI in its own folder; its
// public key is registered with the project if it is not there yet.
func (c *cli) sshIdentity(base string) (string, error) {
	priv := filepath.Join(c.getenv("HOME"), ".ssh", "id_ed25519")
	pub, err := os.ReadFile(priv + ".pub") //nolint:gosec // G304: the person's own public key
	if err != nil {
		priv = filepath.Join(c.dir, "id_ed25519")
		if pub, err = os.ReadFile(priv + ".pub"); err != nil { //nolint:gosec // G304: the CLI's own folder
			if err := os.MkdirAll(c.dir, 0o700); err != nil {
				return "", err
			}
			if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "teleonomy", "-f", priv).CombinedOutput(); err != nil { //nolint:gosec // G204: a fixed command on the CLI's own folder
				return "", fmt.Errorf("ssh-keygen: %w: %s", err, strings.TrimSpace(string(out)))
			}
			if pub, err = os.ReadFile(priv + ".pub"); err != nil { //nolint:gosec // G304: as above
				return "", err
			}
			fmt.Fprintf(c.errw, "You have no ~/.ssh/id_ed25519, so a key for Teleonomy was made at %s.\n", priv)
		}
	}
	keys, _, err := list[sshKey](c, base+"/sshKeys", "sshKeys")
	if err != nil {
		return "", err
	}
	for _, k := range keys {
		if bare(k.PublicKey) == bare(string(pub)) {
			return priv, nil
		}
	}
	if _, err := c.addKey(base, string(pub)); err != nil {
		return "", err
	}
	fmt.Fprintf(c.errw, "Registered your SSH public key %s.pub with the project.\n", priv)
	return priv, nil
}

// sshOptions are the ssh options that reach the machine: through this
// binary as the proxy, with the registered key, and with the machine's host
// key kept under its id in the CLI's own known_hosts file.
func (c *cli) sshOptions(m machine, identity string) ([][2]string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	// ssh does not make the folder of known_hosts, and without it the
	// machine's host key is trusted anew at each connection.
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return nil, err
	}
	quoted := func(path string) string { return `"` + strings.ReplaceAll(path, "%", "%%") + `"` }
	p := strings.Split(m.Name, "/") // projects/p/machines/m
	if len(p) != 4 || p[0] != "projects" {
		return nil, fmt.Errorf("unexpected machine name %q", m.Name)
	}
	return [][2]string{
		{"ProxyCommand", quoted(exe) + " --project " + p[1] + " machines tunnel " + p[3]},
		{"User", m.SSHUser},
		{"IdentityFile", quoted(identity)},
		{"HostKeyAlias", p[3] + ".teleonomy"},
		{"UserKnownHostsFile", quoted(filepath.Join(c.dir, "known_hosts"))},
		{"StrictHostKeyChecking", "accept-new"},
		// Not the language of this computer, which the machine may not have and would warn of.
		{"SetEnv", "LC_ALL=C.UTF-8"},
		// Only errors: not that a new machine's key was added, nor that the connection was closed.
		{"LogLevel", "ERROR"},
		// Traffic at least this often keeps the tunnel from being closed as idle.
		{"ServerAliveInterval", "30"},
	}, nil
}

// sshTarget reads the machine and the options to reach it.
func (c *cli) sshTarget(arg string) (machine, [][2]string, error) {
	m, _, err := c.machineNamed(arg, false)
	if err != nil {
		return m, nil, err
	}
	base, _, _ := strings.Cut("/v1/"+m.Name, "/machines/")
	identity, err := c.sshIdentity(base)
	if err != nil {
		return m, nil, err
	}
	opts, err := c.sshOptions(m, identity)
	return m, opts, err
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// terminalReset undoes what a program on the machine leaves on when the
// connection is cut under it: mouse reporting, focus events, bracketed
// paste, the alternate screen and a hidden cursor. Without it the next shell
// prints every mouse move as text. The cursor is saved first, because some
// terminals restore it on leaving the alternate screen even when that was not on.
const terminalReset = "\x1b7\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?1004l\x1b[?2004l\x1b[?1049l\x1b[?25h"

func runSSH(args []string, predict bool) (int, error) {
	cmd := exec.Command("ssh", args...) //nolint:gosec // G204: the options built in sshOptions and the person's own command
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	var err error
	started := false
	if predict && os.Getenv("TERM") != "" && os.Getenv("TERM") != "dumb" && isTerminal(os.Stdin) && isTerminal(os.Stdout) && isTerminal(os.Stderr) {
		started, err = runSSHWithEcho(cmd, os.Stdin, os.Stdout)
	}
	if !started {
		err = cmd.Run()
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	return 0, err
}

// onlyMachine is the machine of a person who has one and so need not name it.
func (c *cli) onlyMachine() (string, error) {
	base, err := c.projectPath()
	if err != nil {
		return "", err
	}
	ms, _, err := list[machine](c, base+"/machines", "machines")
	if err != nil {
		return "", err
	}
	switch len(ms) {
	case 0:
		return "", errors.New("no machine yet: create one with teleonomy create")
	case 1:
		return ms[0].DisplayName, nil
	}
	names := make([]string, len(ms))
	for i, m := range ms {
		names[i] = m.DisplayName
	}
	return "", usagef("which machine: %s?", strings.Join(names, ", "))
}

// machinesSSH runs the system ssh. A live move, a suspend and a new
// release of the SSH gateway cut the connection, so a session without a command
// is started again when ssh reports a connection failure (exit code 255):
// up to sshRetries times in a row, and is the same shell. A command is not
// run again, because it may have run in part. The ports of fw are open in each
// session. With terminal, the shell is that terminal of the machine.
func (c *cli) machinesSSH(a []string, fw forwards, terminal string) error {
	if terminal != "" {
		if err := checkTerminal(terminal); err != nil {
			return err
		}
		if len(c.after) > 0 || !c.isTerminal(c.out) {
			return usagef("--terminal opens a terminal here; a command, or output into a pipe, runs without one")
		}
	}
	if err := fw.checkLocal(); err != nil {
		return err
	}
	if len(a) == 0 {
		name, err := c.onlyMachine()
		if err != nil {
			return err
		}
		a = []string{name}
	}
	m, opts, err := c.sshTarget(a[0])
	if err != nil {
		return err
	}
	if m.State == "STATE_STOPPED" || m.State == "STATE_FAILED" {
		return fmt.Errorf("machine %s is %s: start it with teleonomy machines start %s", a[0], strings.ToLower(strings.TrimPrefix(m.State, "STATE_")), a[0])
	}
	c.warnFull(a[0], m)
	var args []string
	for _, o := range opts {
		args = append(args, "-o", o[0]+"="+o[1])
	}
	host := last(m.Name) + ".teleonomy"
	name := ""
	var names []string // of the sessions so far
	for try := 1; ; try++ {
		began := time.Now()
		code := 0
		if len(fw.remote) > 0 {
			if code, err = c.ssh(append(slices.Clone(args), "-n", "-T", host, fw.prepareRemote(names)), false); err != nil {
				return err
			}
			if code == remoteInUse {
				return errors.New("a port given with -R could not be opened: choose another")
			}
		}
		if code == 0 {
			var session []string
			var stop func()
			session, name, stop = c.session(append(slices.Clone(args), fw.options()...), host, name, terminal)
			if name != "" {
				names = append(names, name)
			}
			code, err = c.ssh(session, len(c.after) == 0 && c.getenv("TELEONOMY_SSH_NO_LOCAL_ECHO") != "1")
			stop()
			if err != nil {
				return err
			}
		}
		if code == 0 {
			return nil
		}
		if code != 255 || len(c.after) > 0 {
			return exitCode(code)
		}
		if c.isTerminal(c.out) {
			fmt.Fprint(c.out, terminalReset)
		}
		if time.Since(began) > time.Minute {
			try = 1 // a session that was cut, not a failure to connect
		}
		if try > sshRetries {
			return fmt.Errorf("the connection to %s failed %d times in a row", a[0], try)
		}
		fmt.Fprintf(c.errw, "The connection to %s was lost; connecting again.\n", a[0])
		time.Sleep(sshRetryPause)
	}
}

func (c *cli) machinesSSHConfig(a []string, jump bool) error {
	m, opts, err := c.sshTarget(a[0])
	if err != nil {
		return err
	}
	if !jump {
		fmt.Fprintf(c.out, "Host %s\n  HostName %s.teleonomy\n", m.DisplayName, last(m.Name))
		for _, o := range opts {
			fmt.Fprintf(c.out, "  %s %s\n", o[0], o[1])
		}
		return nil
	}
	return c.jumpConfig(m, opts)
}

// jumpConfig prints the connection through the gateway's jump host, which
// stock SSH apps can use without the CLI, and saves the jump host's key in the CLI's known_hosts.
func (c *cli) jumpConfig(m machine, opts [][2]string) error {
	p := strings.Split(m.Name, "/") // projects/p/machines/m
	// A ticket's answer names the gateway and its CA; the ticket itself goes unused.
	b, err := c.call(http.MethodPost, "/v1/"+m.Name+":generateTunnelTicket", map[string]any{})
	if err != nil {
		return err
	}
	var t struct{ URI, CACertificates string }
	if err := json.Unmarshal(b, &t); err != nil {
		return err
	}
	u, err := url.Parse(t.URI)
	if err != nil {
		return err
	}
	hc, err := tunnel.TrustOnly(t.CACertificates)
	if err != nil {
		return err
	}
	res, err := cmp.Or(hc, http.DefaultClient).Get("https://" + u.Host + "/ssh-host-key")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	line, err := io.ReadAll(io.LimitReader(res.Body, 16<<10))
	if err != nil {
		return err
	}
	if res.StatusCode == http.StatusNotFound {
		return errors.New("the gateway has no jump host in this environment yet")
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey(line)
	if res.StatusCode != http.StatusOK || err != nil {
		return fmt.Errorf("the gateway's host key: %s: %q", res.Status, line)
	}
	addr := net.JoinHostPort(u.Hostname(), "22")
	if err := saveKnownHost(filepath.Join(c.dir, "known_hosts"), addr, key); err != nil {
		return err
	}
	opt := map[string]string{}
	for _, o := range opts {
		opt[o[0]] = o[1]
	}
	jumpHost := "teleonomy-jump-" + p[1]
	fmt.Fprintf(c.out, `# For an SSH app such as Termius (Host Chain) or Blink, with a key the project has (teleonomy ssh-keys):
#   jump host  address %s, port 22, user name %s, host key %s
#   machine    address %s, port 22, user name %s, through the jump host
Host %s
  HostName %s
  Port 22
  User %s
  IdentityFile %s
  UserKnownHostsFile %s
  StrictHostKeyChecking yes
  ServerAliveInterval 30
Host %s
  HostName %s
  ProxyJump %s
`, u.Hostname(), p[1], ssh.FingerprintSHA256(key), p[3], m.SSHUser, jumpHost, u.Hostname(), p[1], opt["IdentityFile"], opt["UserKnownHostsFile"], m.DisplayName, p[3], jumpHost)
	for _, o := range opts {
		if o[0] != "ProxyCommand" {
			fmt.Fprintf(c.out, "  %s %s\n", o[0], o[1])
		}
	}
	return nil
}

// saveKnownHost puts addr's key in the known_hosts file at path, in place
// of any key it had there.
func saveKnownHost(path, addr string, key ssh.PublicKey) error {
	host := knownhosts.Normalize(addr)
	b, err := os.ReadFile(path) //nolint:gosec // G304: the CLI's own folder
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var lines []string
	for l := range strings.Lines(string(b)) {
		if f := strings.Fields(l); len(f) == 0 || f[0] != host {
			lines = append(lines, strings.TrimRight(l, "\n"))
		}
	}
	lines = append(lines, knownhosts.Line([]string{addr}, key))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

// machinesTunnel copies stdin and stdout to the machine's port 22 through
// the SSH gateway: what ssh runs as its ProxyCommand. The control API checks
// the caller and gives a ticket for the gateway.
func (c *cli) machinesTunnel(a []string) error {
	p, err := c.machinePath(a[0])
	if err != nil {
		return err
	}
	b, err := c.call(http.MethodPost, p+":generateTunnelTicket", map[string]any{})
	if err != nil {
		return err
	}
	var t struct{ URI, Ticket, CACertificates string }
	if err := json.Unmarshal(b, &t); err != nil {
		return err
	}
	// The gateway's certificate is from a private CA: trust exactly the one
	// the control API, over its own TLS, says.
	hc, err := tunnel.TrustOnly(t.CACertificates)
	if err != nil {
		return err
	}
	// The gateway answers once a suspended machine is awake.
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second) // the handshake only
	defer cancel()
	conn, err := tunnel.Dial(ctx, t.URI, t.Ticket, hc)
	var refused *tunnel.StatusError
	if errors.As(err, &refused) {
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		_ = json.Unmarshal([]byte(refused.Body), &e) // a body that is not an error object falls back to the status text
		return &apiError{status: refused.Code, msg: cmp.Or(e.Error.Message, http.StatusText(refused.Code))}
	}
	if err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(conn, c.in)
		_ = conn.Close() // ssh is done
	}()
	_, _ = io.Copy(c.out, conn) // ends when either side closes; ssh reports it
	_ = conn.Close()
	return nil
}

// deleteIn deletes one of the project's resources by id.
func (c *cli) deleteIn(collection, id string) error {
	base, err := c.projectPath()
	if err != nil {
		return err
	}
	if _, err := c.call("DELETE", base+"/"+collection+"/"+url.PathEscape(id), nil); err != nil {
		return err
	}
	fmt.Fprintf(c.errw, "Deleted %s.\n", id)
	return nil
}

// SSH keys

func (c *cli) sshKeysAdd(a []string) error {
	base, err := c.projectPath()
	if err != nil {
		return err
	}
	if len(a) == 0 {
		_, err := c.sshIdentity(base)
		return err
	}
	pub, err := os.ReadFile(a[0])
	if err != nil {
		return err
	}
	b, err := c.addKey(base, string(pub))
	if err != nil {
		return err
	}
	var k sshKey
	if err := json.Unmarshal(b, &k); err != nil {
		return err
	}
	return c.show(b, []string{"ID", "NAME", "KEY"}, [][]string{{last(k.Name), k.DisplayName, k.PublicKey}})
}

func (c *cli) sshKeysList([]string) error {
	base, err := c.projectPath()
	if err != nil {
		return err
	}
	ks, b, err := list[sshKey](c, base+"/sshKeys", "sshKeys")
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, k := range ks {
		rows = append(rows, []string{last(k.Name), k.DisplayName, k.PublicKey})
	}
	return c.show(b, []string{"ID", "NAME", "KEY"}, rows)
}
