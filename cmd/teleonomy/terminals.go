package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// terminalName is the form of a terminal's name: what a person gives, what the
// CLI gives (autoName), and the ten capitals and digits of an older CLI's.
var terminalName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,62}$`)

func checkTerminal(name string) error {
	if !terminalName.MatchString(name) {
		return usagef("%q is not a terminal's name: a letter or digit, then up to 62 letters, digits and -, such as build", name)
	}
	return nil
}

// The words of the names the CLI gives terminals, easy to say and to type on a
// phone. enter adds -2, -3 … to a name another terminal has.
var (
	nameWords = [2][]string{{
		"able", "amber", "azure", "bold", "brave", "bright", "brisk", "calm", "clear", "cool", "coral", "crisp", "deft", "eager", "early", "easy",
		"fair", "fast", "fine", "fond", "free", "fresh", "glad", "gold", "grand", "green", "happy", "hardy", "jolly", "keen", "kind", "light",
		"lively", "lucky", "merry", "mild", "neat", "nimble", "noble", "plain", "polite", "proud", "quick", "quiet", "rapid", "ready", "rosy", "royal",
		"sharp", "shiny", "silver", "smart", "snug", "solid", "steady", "sunny", "swift", "tidy", "true", "vivid", "warm", "wise", "witty", "young",
	}, {
		"badger", "bear", "beaver", "bee", "bison", "crane", "crow", "deer", "dolphin", "dove", "eagle", "falcon", "finch", "fox", "frog", "gecko",
		"goose", "hare", "hawk", "heron", "ibis", "koala", "lark", "lemur", "lion", "llama", "lynx", "marten", "mole", "moose", "newt", "otter",
		"owl", "panda", "parrot", "pelican", "penguin", "pika", "puffin", "quail", "rabbit", "raven", "robin", "salmon", "seal", "shark", "sloth", "snail",
		"sparrow", "squid", "stork", "swan", "tapir", "tiger", "toad", "trout", "turtle", "walrus", "whale", "wolf", "wombat", "wren", "yak", "zebra",
	}}
)

// autoName is a name for a terminal that nobody named, such as brave-otter.
func autoName() string {
	var b [2]byte
	_, _ = rand.Read(b[:])
	return nameWords[0][int(b[0])%len(nameWords[0])] + "-" + nameWords[1][int(b[1])%len(nameWords[1])]
}

// Of the terminals that nobody named, a machine keeps those that a connection
// shows, and those typed in or printing in the last day, up to maxTerminals;
// a named one stays until its shell exits.
const (
	maxTerminals = 20
	idleSeconds  = 86400
)

// sweep is the shell function that closes the terminals a machine no longer
// keeps, for enter and listTerminals: those that nobody named and no connection
// shows that were last used over idleSeconds ago, then, least recently used
// first, those over $1 in number. $2 is the time now and $3 a terminal that
// stays, the one a connection is about to show. A terminal is last used when
// it was last typed in or printed (tmux's session and window activity).
var sweep = `sweep() { l=$(tmux -L teleonomy ls -F '#{?@teleonomy-named,1,0} #{session_attached} #{session_activity} #{window_activity} #{session_name}' 2>/dev/null | grep '^0 '); u=$(echo "$l" | grep -c .)
echo "$l" | awk -v spare="$3" '$2==0 && $5!=spare {print ($3>$4?$3:$4), $5}' | sort -n | while read -r a s; do [ "$u" -gt "$1" ] || [ $(($2-a)) -gt ` + strconv.Itoa(idleSeconds) + ` ] || break; tmux -L teleonomy kill-session -t "=$s" && u=$((u-1)); done; }
`

// onMachine is whether the CLI runs in a machine's guest, which has our
// programs in /run/teleonomy/tools.
// Tests replace it.
var onMachine = func() bool {
	_, err := os.Stat("/run/teleonomy/tools")
	return err == nil
}

// machinesTerminal opens a terminal of this machine, as a session of
// machines ssh does: the one named, else a new one. sshd runs it for a person's
// login without a command.
// In a terminal it moves the connection that typed it to the other one, and
// with rename it names the terminal it runs in.
func (c *cli) machinesTerminal(a []string, rename string) error {
	name := ""
	if len(a) > 0 {
		name = a[0]
		if err := checkTerminal(name); err != nil {
			return err
		}
	}
	if !onMachine() {
		return usagef("teleonomy terminal runs on a machine; from here, run teleonomy ssh M --terminal NAME")
	}
	pane := c.getenv("TELEONOMY_PANE")
	if rename != "" {
		if err := checkTerminal(rename); err != nil {
			return err
		}
		if name != "" || pane == "" {
			return usagef("teleonomy terminal --rename NAME names the terminal it runs in")
		}
		return c.renameTerminal(pane, rename)
	}
	if !c.isTerminal(c.out) {
		return usagef("teleonomy terminal needs a terminal")
	}
	// The shell and tmux take Ctrl-C and Ctrl-\, not the CLI that waits for them.
	signal.Ignore(os.Interrupt, syscall.SIGQUIT)
	cmd := exec.Command("/bin/sh", "-c", fmt.Sprintf(enter, rand.Text()[:10], "", "", name, autoName())) //nolint:gosec // G204: enter, with names terminalName allows
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	var ee *exec.ExitError
	if err := cmd.Run(); errors.As(err, &ee) {
		return exitCode(ee.ExitCode())
	} else if err != nil {
		return err
	}
	return nil
}

// renameTerminal gives the terminal of pane the name, which keeps it. The
// option first: the hook of enter gives a terminal the name it holds back.
func (c *cli) renameTerminal(pane, name string) error {
	t := func(args ...string) ([]byte, error) {
		return exec.Command("tmux", append([]string{"-L", "teleonomy"}, args...)...).CombinedOutput() //nolint:gosec // G204: no shell runs these arguments
	}
	if _, err := t("has-session", "-t", "="+name); err == nil {
		return fmt.Errorf("this machine has a terminal %s already", name)
	}
	if out, err := t("set", "-t", pane, "@teleonomy-terminal", name, ";", "set", "-t", pane, "@teleonomy-named", "1", ";", "rename-session", "-t", pane, name); err != nil {
		return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
	}
	fmt.Fprintf(c.out, "This terminal is %s now, and stays until its shell exits.\n", name)
	return nil
}

// listTerminals closes the terminals the machine no longer keeps (sweep) and
// prints the others, a line each: the name, whether a person named it, how
// many connections show it, when it was last typed in and last printed (Unix
// time), what runs in it and its folder. A machine where none was opened has
// no tmux server, which is no terminal.
var listTerminals = sweep + `sweep ` + strconv.Itoa(maxTerminals) + ` "$(date +%s)"
tmux -L teleonomy ls -F '#{session_name}` + "\t" + `#{?@teleonomy-named,1,0}` + "\t" + `#{session_attached}` + "\t" + `#{session_activity}` + "\t" + `#{window_activity}` + "\t" + `#{pane_current_command}` + "\t" + `#{pane_current_path}' 2>/dev/null; true`

// terminal is one terminal of a machine, as machines terminals shows it.
type terminal struct {
	Name         string `json:"name"`
	Named        bool   `json:"named"`
	Connections  int    `json:"connections"`
	LastUsedTime string `json:"lastUsedTime"`
	Command      string `json:"command"`
	Folder       string `json:"folder"`
}

// machinesTerminals lists the terminals of the machine a names, or of this
// machine when a is empty and the CLI runs in one.
func (c *cli) machinesTerminals(a []string) error {
	var cmd *exec.Cmd
	if len(a) == 0 && onMachine() {
		cmd = exec.Command("/bin/sh", "-c", listTerminals) //nolint:gosec // G204: a fixed script
	} else {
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
		var args []string
		for _, o := range opts {
			args = append(args, "-o", o[0]+"="+o[1])
		}
		cmd = exec.Command("ssh", append(args, "-T", last(m.Name)+".teleonomy", listTerminals)...) //nolint:gosec // G204: the options built in sshOptions and a fixed command
	}
	cmd.Stderr = c.errw
	out, err := cmd.Output()
	if err != nil {
		return err
	}
	ts := parseTerminals(out)
	b, err := json.Marshal(map[string][]terminal{"terminals": ts})
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, t := range ts {
		at, _ := time.Parse(time.RFC3339, t.LastUsedTime)
		rows = append(rows, []string{t.Name, map[bool]string{true: "yes"}[t.Named], strconv.Itoa(t.Connections), at.Local().Format("2006-01-02 15:04"), t.Command, t.Folder})
	}
	return c.show(b, []string{"NAME", "NAMED", "CONNECTIONS", "LAST USED", "RUNNING", "FOLDER"}, rows)
}

// parseTerminals reads what listTerminals prints, the last used first. What
// the guest says is not trusted: a line of another form is left out, and a
// character that does not print becomes ?, so that it cannot move the cursor.
func parseTerminals(out []byte) []terminal {
	ts := []terminal{}
	printable := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsPrint(r) {
				return r
			}
			return '?'
		}, s)
	}
	s := bufio.NewScanner(bytes.NewReader(out))
	for s.Scan() {
		f := strings.Split(s.Text(), "\t")
		if len(f) != 7 || !terminalName.MatchString(f[0]) {
			continue
		}
		n, err1 := strconv.Atoi(f[2])
		typed, err2 := strconv.ParseInt(f[3], 10, 64)
		printed, err3 := strconv.ParseInt(f[4], 10, 64)
		if errors.Join(err1, err2, err3) != nil || n < 0 {
			continue
		}
		folder := f[6]
		if rest, ok := strings.CutPrefix(folder, "/home/ubuntu"); ok && (rest == "" || rest[0] == '/') {
			folder = "~" + rest
		}
		ts = append(ts, terminal{Name: f[0], Named: f[1] == "1", Connections: n, LastUsedTime: time.Unix(max(typed, printed), 0).UTC().Format(time.RFC3339),
			Command: printable(f[5]), Folder: printable(folder)})
	}
	slices.SortStableFunc(ts, func(a, b terminal) int { return strings.Compare(b.LastUsedTime, a.LastUsedTime) })
	return ts
}
