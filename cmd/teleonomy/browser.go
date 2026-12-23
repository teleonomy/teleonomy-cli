package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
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
)

// signInHosts are the sites a machine may open in the browser here. Any other
// address stays text in the terminal: what runs on a machine is not trusted to
// put pages in front of the person.
var signInHosts = []string{"claude.ai", "claude.com", "platform.claude.com", "auth.openai.com", "github.com"}

// enter is what a person's session runs on the machine, and what
// machines terminal runs there. %[1]s names this connection, %[2]s the one
// before it in this run of the CLI, %[3]s is what a new shell says first, %[4]s
// is the terminal asked for, or empty, and %[5]s a name for a new one.
//
// The first session in a machine takes Ubuntu's greeting and its long prompt
// away, as newer images do. It begins
// in the project folder, where teleonomyd works too: Claude Code asks whether
// to trust the home folder each time, and another folder once.
//
// The shell runs in a terminal of the machine, a session of tmux with a server
// of its own, so what runs in it goes on when the connection is cut. Any
// number of connections may show a terminal at once. A connection joins the
// terminal named, or makes it, and a person's name keeps it
// (@teleonomy-named); without a name it takes the terminal of the one before
// it, after a cut (@teleonomy-conn), else makes a new one with the name given,
// or that name and -2, -3 … when a terminal has it. Each new connection first
// closes the terminals the machine no longer keeps (sweep). Each terminal holds
// its name (@teleonomy-terminal): an older CLI takes any terminal that no
// connection shows and renames it, the hook gives the name back, and that CLI
// makes its own. In a terminal, the connection that typed last there moves to
// the other one instead, and a terminal it leaves that is under a minute old,
// unnamed and shown by no other connection is closed: what a phone app's
// startup command leaves. tmux shows no status line and takes no keys, so
// Ctrl-B, Esc and Shift+Enter are Claude Code's; the mouse wheel scrolls what
// was printed, and what is copied reaches the clipboard here. Without tmux, or
// without a terminal, it is a plain shell.
//
// Claude Code takes a pasted picture from xclip, which has no clipboard to read
// on a machine: the xclip written here asks this computer for it (sendPicture).
// A sign-in and a picture go to the computer of the connection that typed last
// in the terminal: each connection links its tty to its socket, and
// teleonomy-socket finds the tty of the terminal's client with the latest key.
// The shell does not get TMUX_PANE, so it gets the pane as TELEONOMY_PANE. A
// terminal made by an older CLI has none, and is found by its name as before.
// An older CLI writes its own helpers in ~/.cache/teleonomy-bin, so these are
// in ~/.cache/teleonomy/bin.
//
// The process of sshd that holds this connection is left in a file, for
// prepareRemote.
var enter = `echo $PPID >/tmp/teleonomy-%[1]s.pid; here=/tmp/teleonomy-%[1]s.sock
[ -e ~/.hushlogin ] || { touch ~/.hushlogin; echo "PS1='\w \$ '" >>~/.bashrc; }; mkdir -p -m 700 ~/project ~/.cache && cd ~/project
b=~/.cache/teleonomy/bin; mkdir -p $b; cat >$b/teleonomy-socket <<'E'; chmod +x $b/teleonomy-socket
#!/bin/sh
t() { tmux -L teleonomy "$@"; }
[ -n "$TELEONOMY_PANE" ] || exec echo "/tmp/teleonomy-$(t display -p '#S').sock"
c=$(t list-clients -t "$(t display -p -t "$TELEONOMY_PANE" '#{session_id}')" -F '#{client_activity} #{client_tty}' | sort -rn | head -n 1)
echo "/tmp/teleonomy$(echo "${c#* }" | tr / -).sock"
E
printf '#!/bin/sh\nexec curl -fsS --noproxy "*" --unix-socket "$($HOME/.cache/teleonomy/bin/teleonomy-socket)" --data-binary "$1" http://here/\n' >$b/teleonomy-browser; chmod +x $b/teleonomy-browser
cat >$b/xclip <<'E'; chmod +x $b/xclip
#!/bin/sh
get() { curl -fsS --noproxy "*" --unix-socket "$($HOME/.cache/teleonomy/bin/teleonomy-socket)" "$@" http://here/picture; }
case "$*" in *TARGETS*) get -I >/dev/null && echo image/png ;; *image/png*) get ;; *) exit 1 ;; esac
E
infocmp >/dev/null 2>&1 || export TERM=xterm-256color
` + sweep + `t() { tmux -L teleonomy -f /dev/null "$@"; }
if t start \; set -g status off \; set -g prefix None \; set -s escape-time 10 \; set -g mouse on \; set -s set-clipboard on \; set -s extended-keys on \; set -s terminal-features '*:extkeys:clipboard' \; set-hook -g after-rename-session 'if -F "#{&&:#{@teleonomy-terminal},#{!=:#{@teleonomy-terminal},#{session_name}}}" "rename-session -- \"#{@teleonomy-terminal}\""'; then
n=%[4]s k= now=$(date +%%s)
[ -n "$n" ] || [ -z '%[2]s' ] || n=$(t ls -f '#{==:#{@teleonomy-conn},%[2]s}' -F '#S' 2>/dev/null | head -n 1)
if [ -n "$n" ]; then sweep ` + strconv.Itoa(maxTerminals) + ` "$now" "$n"; t has-session -t "=$n" 2>/dev/null || k=1
else sweep ` + strconv.Itoa(maxTerminals-1) + ` "$now"; n=%[5]s i=1 k=0; while t has-session -t "=$n" 2>/dev/null; do i=$((i+1)) n=%[5]s-$i; done; fi
[ -z "$k" ] || t new -d -s "$n" -e BROWSER="$HOME/.cache/teleonomy/bin/teleonomy-browser" '%[3]sexec env -u TMUX -u TMUX_PANE TELEONOMY_PANE="$TMUX_PANE" PATH="$HOME/.cache/teleonomy/bin:$PATH" "$SHELL" -l' \; set @teleonomy-terminal "$n" \; set @teleonomy-named $k
[ -n '%[4]s' ] || t set -t "=$n:" @teleonomy-conn %[1]s
if [ -n "${TELEONOMY_PANE:-}" ]; then
o=$(t display -p -t "$TELEONOMY_PANE" '#S') c=$(t list-clients -t "=$o" -F '#{client_activity} #{client_name}' | sort -rn | head -n 1)
t switch-client -c "${c#* }" -t "=$n" && { t display -p -t "$TELEONOMY_PANE" '#{?@teleonomy-named,1,0} #{session_attached} #{session_created}' | awk -v now="$now" '$1==0 && $2==0 && now-$3<60 {exit 0} {exit 1}' && t kill-session -t "=$o"; true; }
else mine=/tmp/teleonomy$(tty | tr / -).sock; ln -sfn "$here" "$mine"; t attach -t "=$n" || "$SHELL" -l; fi
else "$SHELL" -l; fi
s=$?; rm -f "$here" /tmp/teleonomy-%[1]s.pid; [ -z "${mine:-}" ] || [ "$(readlink "$mine")" != "$here" ] || rm -f "$mine"; exit $s`

// session is the ssh arguments of one session of machines ssh, its name, and
// what ends it here. A person's shell shares the browser and outlives a cut
// connection: the next session is given its name, or joins terminal when one
// is named. A command does neither.
func (c *cli) session(base []string, host, before, terminal string) (args []string, name string, stop func()) {
	args, stop = slices.Clone(base), func() {}
	if len(c.after) > 0 || !c.isTerminal(c.out) {
		return append(append(args, host), c.after...), "", stop
	}
	name = rand.Text()[:10]
	if c.hasBrowser() {
		if options, end, err := shareBrowser("/tmp/teleonomy-"+name+".sock", host); err == nil {
			args, stop = append(args, options...), end
		}
	}
	hint := ""
	if c.getenv("TELEONOMY_HINT") != "" { // the install script's, whose own words tmux covers
		hint = "echo Type claude or codex to start.; echo; "
	}
	return append(args, "-t", host, fmt.Sprintf(enter, name, before, hint, terminal, autoName())), name, stop
}

// shareBrowser lets a program on the machine open its sign-in in the browser
// here, as Claude Code and Codex do through BROWSER, which enter sets to a
// script that sends the address to the socket remote on the machine. It
// returns the ssh options that lead that socket here. The sign-in ends at a
// port of the machine, which is forwarded here under the same number until the
// session ends.
func shareBrowser(remote, host string) (options []string, stop func(), err error) {
	dir, err := os.MkdirTemp("", "tel")
	if err != nil {
		return nil, nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, nil, err
	}
	control := filepath.Join(dir, "s")
	forward := func(port string) error {
		at := "127.0.0.1:" + port
		return exec.Command("ssh", "-S", control, "-O", "forward", "-L", at+":"+at, host).Run() //nolint:gosec // G204: no shell runs these arguments
	}
	mux := http.NewServeMux()
	mux.Handle("POST /", openSignIn(forward))
	mux.HandleFunc("GET /picture", sendPicture)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	options = []string{"-o", "ControlMaster=yes", "-o", "ControlPath=" + control, "-o", "ControlPersist=no", "-R", remote + ":" + ln.Addr().String()}
	return options, func() { _ = srv.Close(); _ = os.RemoveAll(dir) }, nil
}

// openSignIn opens the address it is sent, when it is one of signInHosts. One
// that returns to a port of the machine needs that port first.
func openSignIn(forward func(port string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 16<<10))
		u, err := url.Parse(string(b))
		if err != nil || u.Scheme != "https" || !slices.Contains(signInHosts, u.Host) {
			http.Error(w, "This address is not opened from a machine.", http.StatusForbidden)
			return
		}
		if back, err := url.Parse(u.Query().Get("redirect_uri")); err == nil && (back.Hostname() == "localhost" || back.Hostname() == "127.0.0.1") {
			if err := forward(back.Port()); err != nil {
				http.Error(w, "The port this sign-in returns to is in use.", http.StatusConflict)
				return
			}
		}
		openBrowser(u.String())
	}
}

// sendPicture answers with the picture on the clipboard here, for Claude Code
// on the machine, which asks xclip for it on Ctrl-V. Only a picture: what runs
// on a machine is not trusted with copied text, such as a password.
func sendPicture(w http.ResponseWriter, _ *http.Request) {
	b, err := clipboardPNG()
	if err != nil {
		http.Error(w, "There is no picture on the clipboard.", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(b)
}

// clipboardPNG reads the Mac's clipboard, where AppleScript writes a picture as
// «data PNGf89504E47…». It is a variable so tests can play the clipboard.
var clipboardPNG = func() ([]byte, error) {
	out, err := exec.Command("osascript", "-e", "the clipboard as «class PNGf»").Output()
	if err != nil {
		return nil, err
	}
	_, data, _ := strings.Cut(strings.TrimSpace(string(out)), "PNGf")
	return hex.DecodeString(strings.TrimSuffix(data, "»"))
}
