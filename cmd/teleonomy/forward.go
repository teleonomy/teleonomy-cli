package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// forwards are the ports machines ssh opens for as long as it runs: those of
// local here, which lead to the machine, and those of remote on the machine,
// which lead here.
type forwards struct{ local, remote []forward }

// forward is a port that is opened on localhost, and the address that a
// connection to it goes to, as the other end sees it.
type forward struct{ port, to string }

var forwardForm = regexp.MustCompile(`^([0-9]+):((?:\[[0-9a-fA-F:]+\]|[A-Za-z0-9._-]+):([0-9]+))$`)

func (f *forwards) flags(fs *flag.FlagSet) {
	fs.Func("L", "", func(s string) error { return add(&f.local, s, 1) })
	// The machine's user may not open a port below 1024.
	fs.Func("R", "", func(s string) error { return add(&f.remote, s, 1024) })
}

func add(to *[]forward, s string, lowest int) error {
	m := forwardForm.FindStringSubmatch(s)
	if m == nil {
		return errors.New("a forwarded port is PORT:HOST:HOSTPORT, such as 3000:localhost:3000")
	}
	port, err := strconv.Atoi(m[1])
	if err != nil || port < lowest || port > 65535 {
		return fmt.Errorf("the port to open is %d to 65535", lowest)
	}
	if p, err := strconv.Atoi(m[3]); err != nil || p < 1 || p > 65535 {
		return errors.New("the port to connect to is 1 to 65535")
	}
	*to = append(*to, forward{strconv.Itoa(port), m[2]})
	return nil
}

// options are the ssh options that open the ports, on localhost whatever the
// person's own ssh settings say.
func (f forwards) options() []string {
	if len(f.local)+len(f.remote) == 0 {
		return nil
	}
	o := []string{"-o", "ExitOnForwardFailure=yes"}
	for _, l := range f.local {
		o = append(o, "-L", "localhost:"+l.port+":"+l.to)
	}
	for _, r := range f.remote {
		o = append(o, "-R", "localhost:"+r.port+":"+r.to)
	}
	return o
}

// checkLocal finds a port that is in use here. ssh does not: localhost is an
// IPv4 and an IPv6 address, and it goes on when it gets one of them, with the
// other leading to another program.
func (f forwards) checkLocal() error {
	for _, l := range f.local {
		for _, host := range []string{"127.0.0.1", "::1"} {
			ln, err := net.Listen("tcp", net.JoinHostPort(host, l.port))
			switch {
			case err == nil:
				_ = ln.Close()
			case errors.Is(err, syscall.EADDRINUSE):
				return fmt.Errorf("port %s is in use on this computer: choose another, as in -L PORT:%s", l.port, l.to)
			case errors.Is(err, syscall.EACCES):
				return fmt.Errorf("port %s needs administrator rights on this computer: choose one from 1024, as in -L PORT:%s", l.port, l.to)
			}
		}
	}
	return nil
}

// remoteInUse is the exit code of prepareRemote's command for a port in use.
const remoteInUse = 3

// prepareRemote is the command that makes the machine ready for the ports of
// remote. It ends what is left of the sessions before, names of this run of
// the CLI: when a connection is lost without a word, as when this computer
// changes networks, the machine's sshd holds its ports until TCP gives up,
// many minutes later. Then it looks for a port in use, which sshd, like ssh
// in checkLocal, takes only in part and does not report.
func (f forwards) prepareRemote(before []string) string {
	var b strings.Builder
	for _, name := range before {
		fmt.Fprintf(&b, `p=$(cat /tmp/teleonomy-%[1]s.pid 2>/dev/null) && case $(cat /proc/$p/comm 2>/dev/null) in sshd*) kill $p; i=0; while [ -e /proc/$p ] && [ $i -lt 50 ]; do sleep 0.1; i=$((i+1)); done; esac; rm -f /tmp/teleonomy-%[1]s.pid /tmp/teleonomy-%[1]s.sock; `, name)
	}
	b.WriteString("u=0; for p in")
	for _, r := range f.remote {
		b.WriteString(" " + r.port)
	}
	fmt.Fprintf(&b, `; do [ -z "$(ss -Hltn "sport = :$p")" ] || { echo "Port $p is in use on the machine." >&2; u=%d; }; done; exit $u`, remoteInUse)
	return b.String()
}
