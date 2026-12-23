// Command teleonomy is the Teleonomy CLI.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

// version is set by a release.
var version = built

const usageText = `usage: teleonomy <command>

  create [NAME]     create a machine
  ssh [NAME]        open a machine
  list              list your machines
  stop NAME         stop a machine; start NAME starts it again
  delete NAME       delete a machine; undelete NAME brings it back within 7 days
  login | logout    sign in and out
  update            install the newest release of teleonomy

teleonomy help --all lists every command.
`

// usageAll has every command. Those of machines work without that word too, as in usageText.
const usageAll = `usage: teleonomy <command> [arguments] [flags]

  login [--no-browser]                 sign in and store the login token
  logout                               revoke the login token and delete it
  auth status                          who the CLI acts as, and its organization and project
  update                               install the newest release of teleonomy in place of this one
  orgs create NAME | orgs list
  projects create NAME | projects list | projects preview-delete PROJECT
  projects delete PROJECT [--force] | projects deletion-status OPERATION
  tokens create NAME [--project P] [--expires 90d] | tokens list | tokens revoke ID
  providers list [QUERY]               the providers a credential can be for, and what each needs
  credentials create PROVIDER [--auth METHOD] [--var KEY=VALUE ...] [--name N] [--route direct|broker]
                                       --auth is needed when the provider has several ways to authenticate
  credentials create custom --auth api_key|basic|oauth --base-url URL [--header H] [--prefix P]
                                       an HTTPS API that is not in the list
  credentials list | get C | disconnect C
  credentials route C default|direct|broker
                                       which way its requests leave a machine: direct gives the secret to
                                       the machine's host, a fixed key too; broker keeps it in Teleonomy's
                                       Broker; default is direct for a secret that expires
  credentials set-secret C             store a new version of the secret, read from stdin or a prompt
  credentials oauth C                  connect in the browser and wait until the credential uses it
  credentials status C                 whether its OAuth secret works, and the last change Broker reported
  credentials versions C | use C V | disable C V
  credentials oauth-client set C --client-id ID [--client-secret-file F | --public]
      [--issuer URL | --authorization-endpoint URL --token-endpoint URL [--revocation-endpoint URL]]
      [--scope S ...] [--auth-method client_secret_basic|client_secret_post] [--param k=v ...]
                                       register your own OAuth client; the secret is read from F, stdin or a prompt
  credentials oauth-client get C       the registered client and the redirect URI to register with the app
  identities create [--agent] | list | disable I | delete I
                                       the project's identities; --agent creates one that owns machines and
                                       sessions; delete also removes an agent's machine and its volume
  identities config get I              the agent config of the agent I: instructions, skills, MCP servers,
                                       Claude Code's settings and Codex's config, as JSON
  identities config set I [--instructions-file F] [--skill NAME[@REV] ...] [--mcp NAME=URL[,credential=C] ...]
      [--claude-settings F] [--codex-config F]
                                       change only the fields given; --skill and --mcp replace their list,
                                       and an empty one clears it; a file F may be - for stdin. A change
                                       reaches the agent's next turn
  skills push DIR                      zip the folder DIR, SKILL.md at its root, without dotfiles, as a new
                                       revision of the project's skill its SKILL.md names, or a new skill
  skills list | get NAME | revisions NAME | delete NAME
  skills pull NAME [DIR] [--revision R]
                                       write the latest revision, or R, into DIR, ./NAME unless given,
                                       which must be empty
  templates create --display-name NAME [--description TEXT] [--public]
                                       a Template of the project, without versions; --public lets every
                                       caller of the API read and install it
  templates publish T DIR              send every file of the folder DIR, template.yaml at its root, without
                                       dotfiles, as T's next version; a version never changes
  templates list [--all] | get T | versions T | delete T [--force]
                                       --all: every Template you may read, public ones of any project too;
                                       T is an id of the project or projects/P/templates/T; --force deletes
                                       its versions with it
  install T[@VERSION] [--agent NAME=I ...] [--credential NAME=C ...] [--validate-only]
                                       preview or install a version in the project
  installations list | get I | delete I
  installations update INST [VERSION] [--credential NAME=C ...] [--validate-only]
  access get I | remove I C
  access allow I C [--method GET ...] [--path /repos/acme ...] [--tool search ...]
                                       which credentials of the project the identity I may use: only those
                                       allowed; the flags allow only these HTTP methods, paths and what is
                                       below them, or MCP tools; allow replaces what its access said about C
  sessions list I | send I TEXT | resume I SESSION TEXT
  sessions records I SESSION | policy I SESSION wait|inject | start I HARNESS TEXT
  sessions turns I SESSION | cancel I SESSION TURN | take I SESSION
  machines create [NAME] [--cpus N] [--memory 8G] [--size 10G] [--identity I] [--no-wait]
                                       --cpus is 1 to 8, 2 unless set;
                                       --size is the new boot volume's, 10G unless set, 8G to the API's limit;
                                       with --identity, the managed identity and its existing volume
  machines list [--deleted] | get M    M is a machine's name or id; --deleted lists deleted ones too.
                                       CPUS, MEMORY and VOLUME show the share in use, the first two only
                                       while M runs; get and ssh warn from a volume 90% full
  machines delete M [--force]          stop M and keep it, with its volume, until its purge time (7 days
                                       unless the API sets another); --force removes it for good now
  machines undelete M                  bring a deleted machine back, stopped
  machines resize M --size SIZE        grow M's boot volume, while M runs or is stopped
  machines rename M NEW_NAME           give M another name, in any state
  machines suspend M | wake M | stop M | start M [--no-wait]
  machines attach M VOLUME PATH [--read-only] | attach M shared [PATH] [--read-only]
                                       mount a volume of the project, by name or id, in the folder PATH of M,
                                       such as /mnt/data; M runs on. A blank volume gets a file system.
                                       "shared" is the project's shared volume, the same files on every machine
                                       of the project that mounts it, at /mnt/files without PATH. A stopped machine mounts it
                                       when it starts
  machines detach M PATH               unmount it; its files stay. Refused while a program on M uses it
  machines mounts M                    the volumes that M mounts
  machines ps M                        the processes that run on M now: CPU in the last half second,
                                       memory held, CPU time used; M must be running
  machines ssh M [--terminal NAME] [-L PORT:HOST:HOSTPORT ...] [-R PORT:HOST:HOSTPORT ...] [-- COMMAND...]
                                       sign in with the system ssh; a lost session without a command is
                                       started again, up to 5 times in a row. The shell runs in a new
                                       terminal of M, which goes on when the connection is cut and which
                                       others may join; --terminal joins the terminal NAME, or makes it.
                                       While it runs, -L opens PORT on this computer, which leads to
                                       HOST:HOSTPORT as M sees it, and -R opens PORT on M, which leads to
                                       HOST:HOSTPORT as this computer sees it: -R 5432:localhost:5432 lets
                                       M use this computer's database
  machines terminals [M]               M's terminals, the last used first: whether a person named it, how
                                       many connections show it, what runs in it and where; in a machine,
                                       without M, its own. A named terminal stays until its shell exits;
                                       one that nobody named nor shows is closed a day after it was last
                                       typed in or printed, or sooner, the least used first, beyond 20
  machines terminal [NAME] [--rename NAME]
                                       in a machine: open its terminal NAME here, or a new one; in a
                                       terminal, move to that one instead. --rename names the terminal it
                                       runs in. Plain ssh and phone apps get a new one when they sign in
  machines ssh-config M [--jump]       the same connection as lines for ~/.ssh/config. --jump: through the
                                       gateway's jump host instead, for SSH apps without this CLI, such as
                                       Termius on a phone, with what they ask for
  machines tunnel M                    stdin and stdout to the machine's port 22 (ssh's ProxyCommand)
  volumes create NAME [--size 10G] | list | resize V --size SIZE | delete V
                                       the project's disks; one machine at a time boots from a volume or has it
                                       attached (machines attach). delete is refused while a machine has it
  ssh-keys add [FILE] | ssh-keys list | ssh-keys delete ID
                                       the public keys the project's machines accept; without FILE,
                                       ~/.ssh/id_ed25519.pub or a key the CLI makes
  env set KEY [--secret]               set an environment variable of the project, which its machines get;
                                       the value is read from stdin or a prompt; a secret is never shown again
  env list | env unset KEY             the project's environment variables (secrets without their values)
  functions deploy FILE [--identity I] [--cron EXPR --time-zone TZ | --once TIME | --poll INTERVAL |
      --webhook SENDER [--credential C] |
      --websocket discord --credential C --events EVENT[,EVENT...] [--message-content]]
      [--expires DURATION] [--ephemeral]
                                       deploy a JavaScript module as a function of the project; inside a machine
                                       it runs as the agent, outside as the identity I; with --webhook it prints
                                       the URL to give to the sender; SENDER is a provider that signs webhooks,
                                       such as slack, or standard-webhooks or none (no credential);
                                       C holds the signing secret, or, for --websocket, the bot token
  functions update F [FILE] [--cron EXPR --time-zone TZ | --once TIME | --poll INTERVAL | --webhook ... |
      --websocket ...] [--expires DURATION]
                                       change the function F in place: FILE is its new source, a new
                                       version; a trigger flag, as deploy takes it, replaces its trigger;
                                       what is not given stays; a finished or failed function runs again
                                       only with a trigger, which starts its clock again
  functions list | get F | delete F | runs F
  functions invoke F [--data JSON]     start one run now; --data is what the code gets as event.body
  functions call F [--data JSON]       run it now and wait until the run ends; prints its result as JSON,
                                       or its error on stderr with exit code 1
  network-policy get                   the rules of what the project's machines may reach; every allowed
                                       connection leaves through the shared internet route
  network-policy check [FILE] [--host H | --address IP] [--port P] [--machine M] [--identity I]
                                       what the rules in FILE (JSON, - for stdin) would change, without
                                       saving them; with no FILE, the project's current rules
  network-policy apply FILE            save the rules in FILE
  urls create [M] PORT [--name NAME] [--public]
                                       give the app on PORT of the machine M a URL; only who may act in the
                                       project opens it, after signing in, unless --public lets anyone.
                                       Opening it wakes a suspended machine. The address begins with NAME, or the
                                       machine's name, for all who see it: put nothing secret in it
  urls list | delete URL
  urls update URL --public | --private who may open it
  urls token URL                       for a program, 15 minutes: send it to a private URL in the header
                                       Teleonomy-Access-Token
  domains create HOST [--url URL]      let your own host name, such as app.example.com, open a public URL of the
                                       project; prints the DNS records to make. The project owns it
  domains list | get HOST | delete HOST
  domains verify HOST                  look at the DNS records now, and say what is missing
  domains update HOST --url URL | --no-url
                                       where it leads
  config set KEY VALUE | config get [KEY] | config unset KEY    keys: api_url, org, project

flags: --org, --project, --format table|json, --version
environment: TELEONOMY_TOKEN, TELEONOMY_API_URL, TELEONOMY_ORG, TELEONOMY_PROJECT
             TELEONOMY_SSH_NO_LOCAL_ECHO=1 disables predictive SSH input
`

// usageError exits with code 2.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usagef(format string, a ...any) error { return usageError{fmt.Sprintf(format, a...)} }

type settings struct {
	APIURL  string `json:"api_url,omitempty"`
	Org     string `json:"org,omitempty"`
	Project string `json:"project,omitempty"`
}

type cli struct {
	getenv  func(string) string
	in      io.Reader
	out     io.Writer
	errw    io.Writer
	dir     string // settings and the fallback credentials file
	set     settings
	creds   credStore
	http    *http.Client
	org     string   // --org
	project string   // --project
	format  string   // --format
	after   []string // what follows "--": the command of machines ssh
	// ssh runs the system ssh and returns its exit code.
	ssh func(args []string, predict bool) (int, error)
	// isTerminal tells whether w is a terminal; tests replace it.
	isTerminal func(w io.Writer) bool
	// releases is releasesURL; tests replace it.
	releases string
	// agent is inMachine's answer, once asked.
	agent *bool
}

func main() {
	c, err := newCLI(os.Getenv, os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "teleonomy:", err)
		os.Exit(1)
	}
	code := c.run(os.Args[1:])
	// ssh runs machines tunnel in the terminal of the machines ssh that started it.
	if !slices.Contains(os.Args, "tunnel") {
		c.noticeUpdate()
	}
	os.Exit(code)
}

func newCLI(getenv func(string) string, in io.Reader, out, errw io.Writer) (*cli, error) {
	dir := getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(home, ".config")
	}
	dir = filepath.Join(dir, "teleonomy")
	c := &cli{getenv: getenv, in: in, out: out, errw: errw, dir: dir, http: &http.Client{Timeout: 30 * time.Second}, ssh: runSSH, isTerminal: isTerminal, releases: releasesURL}
	c.creds = defaultCredStore(dir, errw)
	b, err := os.ReadFile(filepath.Join(dir, "config.json")) //nolint:gosec // G304: the CLI's own settings directory
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &c.set); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(dir, "config.json"), err)
		}
	}
	return c, nil
}

type command struct {
	args  string // positional arguments, for the usage message
	nargs int    // -1: none or one; anyArgs: any number
	flags func(fs *flag.FlagSet)
	run   func(c *cli, args []string) error
}

// anyArgs is the nargs of a command that takes any number of arguments.
const anyArgs = -2

func commands() map[string]command {
	var noBrowser, principalAgent, projectDeleteForce bool
	var conn connectionArgs
	var expires string
	var oc oauthClientArgs
	var attempt egressAttempt
	var mo machineArgs
	var volumeSize string
	var force, showDeleted, readOnly, jump bool
	var secret bool
	var public, private bool
	var urlName, domainURL string
	var noURL bool
	change := func(verb, want string) command {
		return command{args: "MACHINE", nargs: 1, flags: mo.wait,
			run: func(c *cli, a []string) error { return c.machinesChange(a[0], verb, want, mo.noWait) }}
	}
	var deploy deployArgs
	var only conditions
	var update triggerArgs
	var data string
	var fw forwards
	var terminalFlag, renameFlag string
	var agentConfig configArgs
	var skillRevisionFlag string
	cmds := map[string]command{
		"machines create": {args: "[NAME]", nargs: -1, flags: mo.flags,
			run: func(c *cli, a []string) error { return c.machinesCreate(a, mo) }},
		"sessions records": {args: "IDENTITY SESSION", nargs: 2, run: sessionCommand("records")},
		"sessions policy":  {args: "IDENTITY SESSION POLICY", nargs: 3, run: sessionCommand("policy")},
		"sessions start":   {args: "IDENTITY HARNESS TEXT", nargs: 3, run: sessionCommand("start")},
		"sessions take":    {args: "IDENTITY SESSION", nargs: 2, run: sessionCommand("take")},
		"sessions cancel":  {args: "IDENTITY SESSION TURN", nargs: 3, run: sessionCommand("cancel")},
		"sessions turns":   {args: "IDENTITY SESSION", nargs: 2, run: sessionCommand("turns")},
		"sessions resume":  {args: "IDENTITY SESSION TEXT", nargs: 3, run: sessionCommand("resume")},
		"sessions send":    {args: "IDENTITY TEXT", nargs: 2, run: sessionCommand("send")},
		"sessions list":    {args: "IDENTITY", nargs: 1, run: sessionCommand("list")},
		"machines list": {flags: func(fs *flag.FlagSet) { fs.BoolVar(&showDeleted, "deleted", false, "") },
			run: func(c *cli, _ []string) error { return c.machinesList(showDeleted) }},
		"machines get": {args: "MACHINE", nargs: 1, run: (*cli).machinesGet},
		"machines delete": {args: "MACHINE [--force]", nargs: 1, flags: func(fs *flag.FlagSet) { fs.BoolVar(&force, "force", false, "") },
			run: func(c *cli, a []string) error { return c.machinesDelete(a[0], force) }},
		"machines undelete": {args: "MACHINE", nargs: 1, run: func(c *cli, a []string) error { return c.machinesUndelete(a[0]) }},
		"machines resize": {args: "MACHINE --size SIZE", nargs: 1, flags: func(fs *flag.FlagSet) { fs.StringVar(&volumeSize, "size", "", "") },
			run: func(c *cli, a []string) error {
				if volumeSize == "" {
					return usagef("machines resize needs --size, the volume's new size, such as 20G")
				}
				return c.machinesResize(a[0], volumeSize)
			}},
		"machines rename":  {args: "MACHINE NEW_NAME", nargs: 2, run: func(c *cli, a []string) error { return c.machinesRename(a[0], a[1]) }},
		"machines suspend": change("suspend", "STATE_SUSPENDED"),
		"machines wake":    change("wake", "STATE_RUNNING"),
		"machines stop":    change("stop", "STATE_STOPPED"),
		"machines start":   change("start", "STATE_RUNNING"),
		"machines ps":      {args: "MACHINE", nargs: 1, run: func(c *cli, a []string) error { return c.machinesPs(a[0]) }},
		"machines ssh": {args: "[MACHINE] [--terminal NAME] [-L PORT:HOST:HOSTPORT] [-R PORT:HOST:HOSTPORT] [-- COMMAND...]", nargs: -1,
			flags: func(fs *flag.FlagSet) { fw.flags(fs); fs.StringVar(&terminalFlag, "terminal", "", "") },
			run:   func(c *cli, a []string) error { return c.machinesSSH(a, fw, terminalFlag) }},
		"machines terminal": {args: "[NAME] [--rename NAME]", nargs: -1, flags: func(fs *flag.FlagSet) { fs.StringVar(&renameFlag, "rename", "", "") },
			run: func(c *cli, a []string) error { return c.machinesTerminal(a, renameFlag) }},
		"machines terminals": {args: "[MACHINE]", nargs: -1, run: (*cli).machinesTerminals},
		"machines ssh-config": {args: "MACHINE [--jump]", nargs: 1, flags: func(fs *flag.FlagSet) { fs.BoolVar(&jump, "jump", false, "") },
			run: func(c *cli, a []string) error { return c.machinesSSHConfig(a, jump) }},
		"machines tunnel": {args: "MACHINE", nargs: 1, run: (*cli).machinesTunnel},
		"ssh-keys add":    {args: "[FILE]", nargs: -1, run: (*cli).sshKeysAdd},
		"machines attach": {args: "MACHINE VOLUME|shared [PATH] [--read-only]", nargs: anyArgs, flags: func(fs *flag.FlagSet) { fs.BoolVar(&readOnly, "read-only", false, "") },
			run: func(c *cli, a []string) error {
				if len(a) < 2 || len(a) > 3 {
					return usagef("machines attach takes a machine, a volume or %q, and the folder to mount it in", sharedArg)
				}
				return c.machinesAttach(a[0], a[1], strings.Join(a[2:], ""), readOnly)
			}},
		"machines detach": {args: "MACHINE PATH", nargs: 2, run: func(c *cli, a []string) error { return c.machinesDetach(a[0], a[1]) }},
		"machines mounts": {args: "MACHINE", nargs: 1, run: func(c *cli, a []string) error { return c.machinesMounts(a[0]) }},
		"volumes create": {args: "NAME [--size 10G]", nargs: 1, flags: func(fs *flag.FlagSet) { fs.StringVar(&volumeSize, "size", "", "") },
			run: func(c *cli, a []string) error { return c.volumesCreate(a[0], volumeSize) }},
		"volumes resize": {args: "VOLUME --size SIZE", nargs: 1, flags: func(fs *flag.FlagSet) { fs.StringVar(&volumeSize, "size", "", "") },
			run: func(c *cli, a []string) error { return c.volumesResize(a[0], volumeSize) }},
		"volumes list":    {run: (*cli).volumesList},
		"volumes delete":  {args: "VOLUME", nargs: 1, run: (*cli).volumesDelete},
		"ssh-keys list":   {run: (*cli).sshKeysList},
		"ssh-keys delete": {args: "ID", nargs: 1, run: func(c *cli, a []string) error { return c.deleteIn("sshKeys", a[0]) }},
		"login": {flags: func(fs *flag.FlagSet) { fs.BoolVar(&noBrowser, "no-browser", false, "") },
			run: func(c *cli, _ []string) error { return c.login(noBrowser) }},
		"logout":                  {run: func(c *cli, _ []string) error { return c.logout() }},
		"auth status":             {run: func(c *cli, _ []string) error { return c.status() }},
		"update":                  {run: (*cli).update},
		"orgs create":             {args: "NAME", nargs: 1, run: (*cli).orgsCreate},
		"orgs list":               {run: (*cli).orgsList},
		"projects create":         {args: "NAME", nargs: 1, run: (*cli).projectsCreate},
		"projects list":           {run: (*cli).projectsList},
		"projects preview-delete": {args: "PROJECT", nargs: 1, run: (*cli).projectsPreviewDelete},
		"projects delete": {args: "PROJECT", nargs: 1, flags: func(fs *flag.FlagSet) { fs.BoolVar(&projectDeleteForce, "force", false, "") },
			run: func(c *cli, a []string) error { return c.projectsDelete(a[0], projectDeleteForce) }},
		"projects deletion-status": {args: "OPERATION", nargs: 1, run: (*cli).projectsDeletionStatus},
		"tokens create": {args: "NAME", nargs: 1,
			flags: func(fs *flag.FlagSet) { fs.StringVar(&expires, "expires", "90d", "") },
			// Only the --project flag scopes a token, not TELEONOMY_PROJECT or the settings.
			run: func(c *cli, a []string) error { return c.tokensCreate(a[0], c.project, expires) }},
		"tokens list":    {run: (*cli).tokensList},
		"tokens revoke":  {args: "ID", nargs: 1, run: (*cli).tokensRevoke},
		"providers list": {args: "[QUERY]", nargs: -1, run: (*cli).servicesList},
		"identities create": {args: "[--agent]", flags: func(fs *flag.FlagSet) { fs.BoolVar(&principalAgent, "agent", false, "") },
			run: func(c *cli, _ []string) error { return c.principalsCreate(principalAgent) }},
		"identities list":       {run: (*cli).principalsList},
		"identities delete":     {args: "IDENTITY", nargs: 1, run: (*cli).principalsDelete},
		"identities disable":    {args: "IDENTITY", nargs: 1, run: (*cli).principalsDisable},
		"access get":            {args: "IDENTITY", nargs: 1, run: (*cli).policyGet},
		"identities config get": {args: "IDENTITY", nargs: 1, run: (*cli).principalsConfigGet},
		"identities config set": {args: "IDENTITY [--instructions-file F] [--skill NAME[@REV] ...] [--mcp NAME=URL[,credential=C] ...] [--claude-settings F] [--codex-config F]",
			nargs: 1, flags: agentConfig.flags, run: func(c *cli, a []string) error { return c.principalsConfigSet(a[0], agentConfig) }},
		"skills push":      {args: "DIR", nargs: 1, run: func(c *cli, a []string) error { return c.skillsPush(a[0]) }},
		"skills list":      {run: (*cli).skillsList},
		"skills get":       {args: "NAME", nargs: 1, run: (*cli).skillsGet},
		"skills revisions": {args: "NAME", nargs: 1, run: (*cli).skillsRevisions},
		"skills delete":    {args: "NAME", nargs: 1, run: (*cli).skillsDelete},
		"skills pull": {args: "NAME [DIR] [--revision R]", nargs: anyArgs, flags: func(fs *flag.FlagSet) { fs.StringVar(&skillRevisionFlag, "revision", "", "") },
			run: func(c *cli, a []string) error { return c.skillsPull(a, skillRevisionFlag) }},
		"access allow": {args: "IDENTITY CREDENTIAL [--method M ...] [--path P ...] [--tool T ...]", nargs: 2, flags: only.flags,
			run: func(c *cli, a []string) error { return c.policyAllow(a, only) }},
		"access remove": {args: "IDENTITY CREDENTIAL", nargs: 2, run: (*cli).policyRemove},
		"credentials create": {args: "PROVIDER", nargs: 1, flags: conn.flags,
			run: func(c *cli, a []string) error { return c.connectionsCreate(a[0], conn) }},
		"credentials list":       {run: (*cli).connectionsList},
		"credentials get":        {args: "CREDENTIAL", nargs: 1, run: (*cli).connectionsGet},
		"credentials route":      {args: "CREDENTIAL default|direct|broker", nargs: 2, run: (*cli).connectionsRoute},
		"credentials disconnect": {args: "CREDENTIAL", nargs: 1, run: (*cli).connectionsDisconnect},
		"credentials set-secret": {args: "CREDENTIAL", nargs: 1, run: (*cli).connectionsSetSecret},
		"credentials oauth":      {args: "CREDENTIAL", nargs: 1, run: (*cli).connectionsOAuth},
		"credentials versions":   {args: "CREDENTIAL", nargs: 1, run: (*cli).connectionsVersions},
		"credentials use":        {args: "CREDENTIAL VERSION", nargs: 2, run: (*cli).connectionsUse},
		"credentials disable":    {args: "CREDENTIAL VERSION", nargs: 2, run: (*cli).connectionsDisable},
		"credentials oauth-client set": {args: "CREDENTIAL --client-id ID", nargs: 1, flags: oc.flags,
			run: func(c *cli, a []string) error { return c.oauthClientSet(a[0], oc) }},
		"credentials oauth-client get": {args: "CREDENTIAL", nargs: 1, run: (*cli).oauthClientGet},
		"credentials status":           {args: "CREDENTIAL", nargs: 1, run: (*cli).connectionsStatus},
		"env set": {args: "KEY [--secret]", nargs: 1, flags: func(fs *flag.FlagSet) { fs.BoolVar(&secret, "secret", false, "") },
			run: func(c *cli, a []string) error { return c.envSet(a[0], secret) }},
		"env list":           {run: (*cli).envList},
		"env unset":          {args: "KEY", nargs: 1, run: (*cli).envUnset},
		"network-policy get": {run: (*cli).egressGet},
		"network-policy check": {args: "[FILE]", nargs: -1, flags: attempt.flags,
			run: func(c *cli, a []string) error { return c.egressCheck(a, attempt) }},
		"network-policy apply": {args: "FILE", nargs: 1, run: (*cli).egressApply},
		"urls create": {args: "[MACHINE] PORT [--name NAME] [--public]", nargs: anyArgs, flags: func(fs *flag.FlagSet) {
			fs.StringVar(&urlName, "name", "", "")
			fs.BoolVar(&public, "public", false, "")
		},
			run: func(c *cli, a []string) error { return c.urlsCreate(a, urlName, public) }},
		"urls list": {run: (*cli).urlsList},
		"urls update": {args: "URL --public|--private", nargs: 1, flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&public, "public", false, "")
			fs.BoolVar(&private, "private", false, "")
		}, run: func(c *cli, a []string) error { return c.urlsUpdate(a[0], public, private) }},
		"urls delete": {args: "URL", nargs: 1, run: (*cli).urlsDelete},
		"urls token":  {args: "URL", nargs: 1, run: (*cli).urlsToken},
		"domains create": {args: "HOST [--url URL]", nargs: 1, flags: func(fs *flag.FlagSet) { fs.StringVar(&domainURL, "url", "", "") },
			run: func(c *cli, a []string) error { return c.domainsCreate(a[0], domainURL) }},
		"domains list": {run: (*cli).domainsList},
		"domains get":  {args: "HOST", nargs: 1, run: (*cli).domainsGet},
		"domains update": {args: "HOST --url URL|--no-url", nargs: 1, flags: func(fs *flag.FlagSet) {
			fs.StringVar(&domainURL, "url", "", "")
			fs.BoolVar(&noURL, "no-url", false, "")
		}, run: func(c *cli, a []string) error { return c.domainsUpdate(a[0], domainURL, noURL) }},
		"domains verify": {args: "HOST", nargs: 1, run: (*cli).domainsVerify},
		"domains delete": {args: "HOST", nargs: 1, run: (*cli).domainsDelete},
		"functions deploy": {args: "FILE", nargs: 1, flags: deploy.flags,
			run: func(c *cli, a []string) error { return c.functionsDeploy(a[0], deploy) }},
		"functions update": {args: "FUNCTION [FILE]", nargs: anyArgs, flags: update.flags,
			run: func(c *cli, a []string) error { return c.functionsUpdate(a, update) }},
		"functions list":   {run: (*cli).functionsList},
		"functions get":    {args: "FUNCTION", nargs: 1, run: (*cli).functionsGet},
		"functions delete": {args: "FUNCTION", nargs: 1, run: (*cli).functionsDelete},
		"functions invoke": {args: "FUNCTION [--data JSON]", nargs: 1,
			flags: func(fs *flag.FlagSet) { fs.StringVar(&data, "data", "", "") },
			run:   func(c *cli, a []string) error { return c.functionsInvoke(a[0], data) }},
		"functions call": {args: "FUNCTION [--data JSON]", nargs: 1,
			flags: func(fs *flag.FlagSet) { fs.StringVar(&data, "data", "", "") },
			run:   func(c *cli, a []string) error { return c.functionsCall(a[0], data) }},
		"functions runs": {args: "FUNCTION", nargs: 1, run: (*cli).functionsRuns},
		"config set":     {args: "KEY VALUE", nargs: 2, run: (*cli).configSet},
		"config get":     {args: "[KEY]", nargs: -1, run: (*cli).configGet},
		"config unset":   {args: "KEY", nargs: 1, run: (*cli).configUnset},
	}
	maps.Copy(cmds, templateCommands())
	return cmds
}

func (c *cli) run(args []string) int {
	err := c.dispatch(args)
	var u usageError
	var code exitCode
	switch {
	case err == nil:
		return 0
	case errors.As(err, &code):
		return int(code)
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(c.out, c.shipped(usageText))
		return 0
	case errors.As(err, &u):
		fmt.Fprintf(c.errw, "teleonomy: %s\n", err)
		return 2
	default:
		fmt.Fprintf(c.errw, "teleonomy: %s\n", err)
		return 1
	}
}

// fullRelease is whether this build is a full release, such as 0.3.0, and not
// a pre-release, such as 0.3.0-rc.1, or a build from source. A full release
// leaves out the commands of the alpha features (alphaCommands).
func fullRelease() bool { return version != built && !strings.Contains(version, "-") }

// alphaHidden is the alpha commands this build leaves out. A full release
// leaves out them all. Another build, such as the CLI in a machine, leaves out
// those whose feature the API it talks to does not serve, as in production;
// where that is not known, none.
func (c *cli) alphaHidden() []string {
	var hidden []string
	served := map[string]bool(nil)
	if !fullRelease() {
		if served = c.servedFeatures(); served == nil {
			return nil
		}
	}
	for cmd, feature := range alphaCommands {
		if !served[feature] {
			hidden = append(hidden, cmd)
		}
	}
	return hidden
}

// servedFeatures is the features the API serves (features in GET
// /login/config, which needs no login), or nil where that is not known: no
// answer within 3 s, or an API from before the list.
func (c *cli) servedFeatures() map[string]bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", c.apiURL()+"/login/config", nil)
	if err != nil {
		return nil
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	var cfg struct{ Features *[]string }
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&cfg) != nil || cfg.Features == nil {
		return nil
	}
	served := map[string]bool{}
	for _, f := range *cfg.Features {
		served[f] = true
	}
	return served
}

// entryOf is the command that a line of help text lists, an entry at two
// spaces, if it is an alpha one.
func entryOf(line string) (string, bool) {
	entry, ok := strings.CutPrefix(line, "  ")
	if !ok || strings.HasPrefix(entry, " ") {
		return "", false
	}
	for cmd := range alphaCommands {
		if strings.HasPrefix(entry, cmd+" ") || entry == cmd+"\n" {
			return cmd, true
		}
	}
	return "", false
}

// shipped is the help text u without the commands this build leaves out
// (alphaHidden), each entry with the lines indented under it. It asks the API
// only when u lists an alpha command.
func (c *cli) shipped(u string) string {
	if !slices.ContainsFunc(strings.SplitAfter(u, "\n"), func(l string) bool { _, ok := entryOf(l); return ok }) {
		return u
	}
	hidden := c.alphaHidden()
	if len(hidden) == 0 {
		return u
	}
	var b strings.Builder
	drop := false
	for _, line := range strings.SplitAfter(u, "\n") {
		if !strings.HasPrefix(line, "   ") {
			cmd, ok := entryOf(line)
			drop = ok && slices.Contains(hidden, cmd)
		}
		if !drop {
			b.WriteString(line)
		}
	}
	return b.String()
}

func (c *cli) dispatch(args []string) error {
	// What follows "--" is not the CLI's: machines ssh passes it to ssh.
	if i := slices.Index(args, "--"); i >= 0 {
		args, c.after = args[:i], args[i+1:]
	}
	for _, a := range args {
		if a == "--version" || a == "-version" {
			fmt.Fprintln(c.out, version)
			return nil
		}
	}
	// Global flags may come before the command, as in teleonomy --org acme projects list.
	global := func(fs *flag.FlagSet) {
		fs.StringVar(&c.org, "org", c.org, "")
		fs.StringVar(&c.project, "project", c.project, "")
		fs.StringVar(&c.format, "format", cmp.Or(c.format, "table"), "")
	}
	lead := flag.NewFlagSet("teleonomy", flag.ContinueOnError)
	lead.SetOutput(io.Discard)
	global(lead)
	if err := lead.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usagef("%v", err)
	}
	args = lead.Args()
	cmds := commands()
	asked := args
	name := ""
	for n := min(3, len(args)); n > 0 && name == ""; n-- {
		if _, ok := cmds[strings.Join(args[:n], " ")]; ok {
			name, args = strings.Join(args[:n], " "), args[n:]
		}
	}
	if name == "" && len(args) > 0 {
		if _, ok := cmds["machines "+args[0]]; ok {
			name, args = "machines "+args[0], args[1:]
		}
	}
	// An alpha command this build leaves out is unknown; only one asks the API.
	if _, alpha := alphaCommands[name]; alpha && slices.Contains(c.alphaHidden(), name) {
		name, args = "", asked
	}
	if name == "" {
		if len(args) == 2 && args[0] == "help" && (args[1] == "--all" || args[1] == "all") {
			fmt.Fprint(c.out, c.shipped(usageAll))
			return nil
		}
		// --help also after the first word of a command, such as egress --help.
		if len(args) == 0 || args[0] == "help" || slices.Contains(args, "-h") || slices.Contains(args, "--help") {
			return flag.ErrHelp
		}
		return usagef("unknown command %q; run teleonomy help", strings.Join(args[:min(3, len(args))], " "))
	}
	cmd := cmds[name]
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	global(fs)
	if cmd.flags != nil {
		cmd.flags(fs)
	}
	// Flags may come before or after the positional arguments.
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return err
			}
			return usagef("%s: %v", name, err)
		}
		if fs.NArg() == 0 {
			break
		}
		pos, args = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
	if c.format != "table" && c.format != "json" {
		return usagef("--format is table or json")
	}
	if (cmd.nargs >= 0 && len(pos) != cmd.nargs) || (cmd.nargs == -1 && len(pos) > 1) {
		return usagef("usage: teleonomy %s %s", name, cmd.args)
	}
	return cmd.run(c, pos)
}

// apiError is an error response from the control API.
type apiError struct {
	status int
	msg    string
	// code and metadata are the body's, such as RUN_NOT_FINISHED and the
	// run it names.
	code     string
	metadata map[string]string
}

func (e *apiError) Error() string { return fmt.Sprintf("%s (HTTP %d)", e.msg, e.status) }

// apiURL is production's unless another is set, so a CLI that Homebrew
// installed works without the setting that the install script makes.
func (c *cli) apiURL() string {
	return strings.TrimRight(cmp.Or(c.getenv("TELEONOMY_API_URL"), c.set.APIURL, "https://teleonomy.com"), "/")
}

// token is the credential, and where it came from.
func (c *cli) token() (string, string, error) {
	if t := c.getenv("TELEONOMY_TOKEN"); t != "" {
		return t, "TELEONOMY_TOKEN", nil
	}
	api := c.apiURL()
	t, where, err := c.creds.get(api)
	if err != nil {
		return "", "", err
	}
	if t == "" {
		if c.inMachine() {
			return "", agentCredential, nil
		}
		return "", "", errors.New("not signed in: run teleonomy login, or set TELEONOMY_TOKEN")
	}
	return t, where, nil
}

// agentCredential is where the credential comes from in a machine of a
// Deployment: Broker, which the machine's requests pass through, adds the
// agent's identity to each, so the CLI sends none.
const agentCredential = "the machine's agent"

// inMachine is whether a request without a credential reaches the control
// API as an agent's. It asks once per command.
func (c *cli) inMachine() bool {
	if c.agent == nil {
		var who caller
		b, err := c.send("", "GET", "/v1/me", nil)
		is := err == nil && json.Unmarshal(b, &who) == nil && who.Organization != ""
		c.agent = &is
	}
	return *c.agent
}

// call sends a request with the credential and returns the response body.
func (c *cli) call(method, path string, body any) ([]byte, error) {
	tok, _, err := c.token()
	if err != nil {
		return nil, err
	}
	return c.send(tok, method, path, body)
}

// How long send tries a request again, and the first pause between tries,
// which doubles up to retryPauseMax. The window outlasts one function run
// (60 s), the longest change another request can be waiting for.
var (
	retryWindow   = 90 * time.Second
	retryPause    = time.Second
	retryPauseMax = 8 * time.Second
)

// send sends a request and returns the response body. It sends it again,
// with backoff, while the answer is one a retry can change without running
// anything twice: `aborted` (409),
// another change to the same resource is in progress and nothing was done;
// and, for GET and DELETE alone, `unavailable` (503). A POST or PATCH that
// got 503 may have been carried out, so that answer is the caller's.
func (c *cli) send(token, method, path string, body any) ([]byte, error) {
	pause, end := retryPause, time.Now().Add(retryWindow)
	for said := false; ; said = true {
		b, err := c.sendOnce(token, method, path, body)
		var e *apiError
		if !errors.As(err, &e) || time.Now().Add(pause).After(end) || !retryable(method, e.code) {
			return b, err
		}
		if !said {
			fmt.Fprintf(c.errw, "%s; trying again for up to %s.\n", e.msg, retryWindow)
		}
		time.Sleep(pause)
		pause = min(2*pause, retryPauseMax)
	}
}

func retryable(method, code string) bool {
	return code == "aborted" || code == "unavailable" && (method == http.MethodGet || method == http.MethodDelete)
}

func (c *cli) sendOnce(token, method, path string, body any) ([]byte, error) {
	api := c.apiURL()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, api+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "teleonomy-cli/"+version)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	// 32 MiB, Cloud Run's largest response: a skill's revision with its
	// archive is up to about 27 MiB (skills pull).
	b, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 300 {
		var e struct {
			Error struct {
				Code     string            `json:"code"`
				Message  string            `json:"message"`
				Metadata map[string]string `json:"metadata"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &e) // a body that is not an error object falls back to the status text
		return nil, &apiError{status: res.StatusCode, msg: cmp.Or(e.Error.Message, http.StatusText(res.StatusCode)),
			code: e.Error.Code, metadata: e.Error.Metadata}
	}
	return b, nil
}

func (c *cli) get(path string, out any) error {
	b, err := c.call("GET", path, nil)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// show prints the API's JSON as is with --format json, or a table of rows.
func (c *cli) show(raw []byte, header []string, rows [][]string) error {
	if c.format == "json" {
		var buf bytes.Buffer
		if err := json.Indent(&buf, raw, "", "  "); err != nil {
			return err
		}
		buf.WriteByte('\n')
		_, err := c.out.Write(buf.Bytes())
		return err
	}
	tw := tabwriter.NewWriter(c.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, strings.Join(header, "\t"))
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	return tw.Flush()
}

// last is the id a resource name ends with.
func last(name string) string { return name[strings.LastIndex(name, "/")+1:] }

type org struct {
	Name        string    `json:"name"`
	DisplayName string    `json:"displayName"`
	CreateTime  time.Time `json:"createTime"`
}

func (o org) row() []string { return []string{last(o.Name), o.DisplayName, day(o.CreateTime)} }

type project struct {
	Name        string    `json:"name"`
	DisplayName string    `json:"displayName"`
	CreateTime  time.Time `json:"createTime"`
}

func (p project) row() []string { return []string{last(p.Name), p.DisplayName, day(p.CreateTime)} }

type token struct {
	Name        string     `json:"name"`
	DisplayName string     `json:"displayName"`
	Project     string     `json:"project"`
	ExpireTime  time.Time  `json:"expireTime"`
	RevokeTime  *time.Time `json:"revokeTime"`
	Secret      string     `json:"secret"`
}

// caller is who the token acts as: a person (User), or a service token
// (Token) in an organization and perhaps one project.
type caller struct {
	User         string `json:"user"`
	Email        string `json:"email"`
	Token        string `json:"token"`
	Organization string `json:"organization"`
	Project      string `json:"project"`
}

func day(t time.Time) string { return t.Local().Format("2006-01-02") }

// list reads every page of a List route, whose resources are in the field
// key. It returns them and, for --format json, {key: [all of them]}.
func list[T any](c *cli, path, key string) ([]T, []byte, error) {
	all := []T{}
	token := ""
	for {
		q := url.Values{"pageSize": {"1000"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		b, err := c.call("GET", path+sep+q.Encode(), nil)
		if err != nil {
			return nil, nil, err
		}
		var page map[string]json.RawMessage
		if err := json.Unmarshal(b, &page); err != nil {
			return nil, nil, err
		}
		var items []T
		if raw, ok := page[key]; ok {
			if err := json.Unmarshal(raw, &items); err != nil {
				return nil, nil, err
			}
		}
		all = append(all, items...)
		token = ""
		_ = json.Unmarshal(page["nextPageToken"], &token) // absent means the last page
		if token == "" {
			break
		}
	}
	raw, err := json.Marshal(map[string]any{key: all})
	return all, raw, err
}

func (c *cli) orgs() ([]org, []byte, error) {
	return list[org](c, "/v1/organizations", "organizations")
}

func (c *cli) projects(orgID string) ([]project, []byte, error) {
	return list[project](c, "/v1/organizations/"+url.PathEscape(orgID)+"/projects", "projects")
}

// resolveOrg finds the organization of an organization-level command, in the
// order below, and where the choice came from.
func (c *cli) resolveOrg() (id, from string, err error) {
	for _, s := range []struct{ v, from string }{
		{c.org, "--org"}, {c.getenv("TELEONOMY_ORG"), "TELEONOMY_ORG"}, {c.set.Org, "the settings"},
	} {
		if s.v != "" {
			id, err := c.orgID(s.v)
			return id, s.from, err
		}
	}
	var who caller
	if err := c.get("/v1/me", &who); err != nil {
		return "", "", err
	}
	if who.Token != "" {
		return last(who.Organization), "the service token", nil
	}
	if who.Organization != "" { // an agent in a machine, which has no token
		return last(who.Organization), "the agent", nil
	}
	orgs, _, err := c.orgs()
	if err != nil {
		return "", "", err
	}
	if len(orgs) == 1 {
		return last(orgs[0].Name), "your only organization", nil
	}
	if len(orgs) == 0 {
		return "", "", usagef("you have no organization: create one with teleonomy orgs create NAME")
	}
	return "", "", usagef("no organization chosen: pass --org, set TELEONOMY_ORG, or run teleonomy config set org NAME")
}

// orgID turns an organization name into its id.
func (c *cli) orgID(v string) (string, error) {
	if strings.HasPrefix(v, "org_") {
		return v, nil
	}
	orgs, _, err := c.orgs()
	if err != nil {
		return "", err
	}
	for _, o := range orgs {
		if o.DisplayName == v {
			return last(o.Name), nil
		}
	}
	return "", fmt.Errorf("no organization named %q that you can reach", v)
}

// projectID turns a project name into its id within the organization.
func (c *cli) projectID(orgID, v string) (string, error) {
	if strings.HasPrefix(v, "prj_") {
		return v, nil
	}
	ps, _, err := c.projects(orgID)
	if err != nil {
		return "", err
	}
	for _, p := range ps {
		if p.DisplayName == v {
			return last(p.Name), nil
		}
	}
	return "", fmt.Errorf("no project named %q in organization %s", v, orgID)
}

func (c *cli) orgsCreate(a []string) error {
	b, err := c.call("POST", "/v1/organizations", map[string]string{"displayName": a[0]})
	if err != nil {
		return err
	}
	var o org
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	return c.show(b, []string{"ID", "NAME", "CREATED"}, [][]string{o.row()})
}

func (c *cli) orgsList([]string) error {
	orgs, b, err := c.orgs()
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, o := range orgs {
		rows = append(rows, o.row())
	}
	return c.show(b, []string{"ID", "NAME", "CREATED"}, rows)
}

func (c *cli) projectsCreate(a []string) error {
	orgID, _, err := c.resolveOrg()
	if err != nil {
		return err
	}
	b, err := c.call("POST", "/v1/projects", map[string]string{"displayName": a[0], "parent": "organizations/" + orgID})
	if err != nil {
		return err
	}
	var p project
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	return c.show(b, []string{"ID", "NAME", "CREATED"}, [][]string{p.row()})
}

func (c *cli) projectsList([]string) error {
	orgID, _, err := c.resolveOrg()
	if err != nil {
		return err
	}
	ps, b, err := c.projects(orgID)
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, p := range ps {
		rows = append(rows, p.row())
	}
	return c.show(b, []string{"ID", "NAME", "CREATED"}, rows)
}

func (c *cli) tokensCreate(name, projectArg, expires string) error {
	days, err := strconv.Atoi(strings.TrimSuffix(expires, "d"))
	if err != nil || !strings.HasSuffix(expires, "d") || days < 1 {
		return usagef("--expires is a number of days, such as 90d")
	}
	orgID, _, err := c.resolveOrg()
	if err != nil {
		return err
	}
	body := map[string]any{"displayName": name, "ttl": strconv.Itoa(days*24*60*60) + "s"}
	if projectArg != "" {
		pid, err := c.projectID(orgID, projectArg)
		if err != nil {
			return err
		}
		body["project"] = "projects/" + pid
	}
	b, err := c.call("POST", "/v1/organizations/"+url.PathEscape(orgID)+"/tokens", body)
	if err != nil {
		return err
	}
	var t token
	if err := json.Unmarshal(b, &t); err != nil {
		return err
	}
	if c.format == "table" {
		fmt.Fprintln(c.errw, "The secret is shown only now. Store it where your script reads TELEONOMY_TOKEN.")
	}
	return c.show(b, []string{"ID", "NAME", "PROJECT", "EXPIRES", "SECRET"},
		[][]string{{last(t.Name), t.DisplayName, last(t.Project), day(t.ExpireTime), t.Secret}})
}

func (c *cli) tokensList([]string) error {
	orgID, _, err := c.resolveOrg()
	if err != nil {
		return err
	}
	ts, b, err := list[token](c, "/v1/organizations/"+url.PathEscape(orgID)+"/tokens", "tokens")
	if err != nil {
		return err
	}
	rows := [][]string{}
	for _, t := range ts {
		revoked := ""
		if t.RevokeTime != nil {
			revoked = day(*t.RevokeTime)
		}
		rows = append(rows, []string{last(t.Name), t.DisplayName, last(t.Project), day(t.ExpireTime), revoked})
	}
	return c.show(b, []string{"ID", "NAME", "PROJECT", "EXPIRES", "REVOKED"}, rows)
}

func (c *cli) tokensRevoke(a []string) error {
	orgID, _, err := c.resolveOrg()
	if err != nil {
		return err
	}
	if _, err := c.call("POST", "/v1/organizations/"+url.PathEscape(orgID)+"/tokens/"+url.PathEscape(a[0])+":revoke", nil); err != nil {
		return err
	}
	fmt.Fprintf(c.errw, "Revoked %s.\n", a[0])
	return nil
}

func (c *cli) saveSettings() error {
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c.set, "", "  ")
	return os.WriteFile(filepath.Join(c.dir, "config.json"), append(b, '\n'), 0o600)
}

func (c *cli) setting(key string) (*string, error) {
	switch key {
	case "api_url":
		return &c.set.APIURL, nil
	case "org":
		return &c.set.Org, nil
	case "project":
		return &c.set.Project, nil
	}
	return nil, usagef("unknown key %q: the keys are api_url, org and project", key)
}

func (c *cli) configSet(a []string) error {
	p, err := c.setting(a[0])
	if err != nil {
		return err
	}
	v := a[1]
	if a[0] == "project" && !strings.HasPrefix(v, "prj_") {
		// Saved as an id, so it keeps working when the saved organization changes.
		orgID, _, err := c.resolveOrg()
		if err != nil {
			return err
		}
		if v, err = c.projectID(orgID, v); err != nil {
			return err
		}
	}
	*p = v
	return c.saveSettings()
}

func (c *cli) configGet(a []string) error {
	if len(a) == 1 {
		p, err := c.setting(a[0])
		if err != nil {
			return err
		}
		if c.format == "json" {
			return json.NewEncoder(c.out).Encode(*p)
		}
		fmt.Fprintln(c.out, *p)
		return nil
	}
	if c.format == "json" {
		return json.NewEncoder(c.out).Encode(map[string]string{"api_url": c.set.APIURL, "org": c.set.Org, "project": c.set.Project})
	}
	fmt.Fprintf(c.out, "api_url=%s\norg=%s\nproject=%s\n", c.set.APIURL, c.set.Org, c.set.Project)
	return nil
}

func (c *cli) configUnset(a []string) error {
	p, err := c.setting(a[0])
	if err != nil {
		return err
	}
	*p = ""
	return c.saveSettings()
}
