package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/memory"
	"github.com/MNCloudwerksTechnology/obie/internal/published"
	"github.com/MNCloudwerksTechnology/obie/internal/session"
	"github.com/MNCloudwerksTechnology/obie/internal/setup"
)

// TutorialURL is the tutorial the assistant sends the operator to once the
// configuration is written: getting started, from connecting Fail2Ban on.
const TutorialURL = "https://github.com/MNCloudwerksTechnology/OBIE-Open-Ban-Intelligence-Exchange/blob/main/documentation/getting-started.md#6-connect-fail2ban"

// setupGroup is the group that gets the configuration file: the service
// group install.sh creates, in which obied runs.
const setupGroup = "obie"

// setupQuestions is the number of questions the assistant always asks; it
// asks one more on a server with little memory, and one more on a server
// with published ports.
const setupQuestions = 5

// Answers of --protect-published.
const (
	protectAuto = "auto"
	protectYes  = "yes"
	protectNo   = "no"
)

// Answers of --memory-limit besides a size.
const (
	memoryAuto = "auto"
	memoryNone = "none"
)

// publishedTimeout bounds the look for published ports.
const publishedTimeout = 10 * time.Second

// setupEnv is what obied setup learns about the host; tests replace it.
type setupEnv struct {
	// session returns the address of the operator's SSH session.
	session func() (netip.Addr, bool)
	// checkWritable reports whether the configuration file can be written.
	checkWritable func(path string) error
	// group is the group that gets the file; groupExists says whether the
	// host has it.
	group       string
	groupExists func(name string) bool
	// euid is the user running the assistant; userName names it.
	euid     func() int
	userName func() string
	// terminal reports whether the operator's input and output are a
	// terminal, where questions may be asked.
	terminal func() bool
	// published returns the ports containers publish on this host; none
	// if that cannot be told, for example without root.
	published func() []published.Port
	// memory returns the memory of this server; 0 if that cannot be told.
	memory func() config.Size
}

func hostSetupEnv() setupEnv {
	return setupEnv{
		session:       func() (netip.Addr, bool) { return session.ClientAddr(session.Env{}) },
		checkWritable: setup.CheckWritable,
		group:         setupGroup,
		groupExists:   func(name string) bool { _, err := user.LookupGroup(name); return err == nil },
		euid:          os.Geteuid,
		userName:      func() string { return lookupUserName(os.Geteuid()) },
		terminal:      func() bool { return isTerminal(os.Stdin) && isTerminal(os.Stdout) },
		published:     hostPublishedPorts,
		memory:        hostMemory,
	}
}

// hostMemory returns the memory of this server; 0 if it cannot be read.
func hostMemory() config.Size {
	total, err := memory.Total()
	if err != nil {
		return 0
	}
	return total
}

// proposedLimits returns the limits a server with total memory needs instead
// of now, never with more verdicts or blocks; ok is false if now fits or the
// memory is not known.
func proposedLimits(total config.Size, now memory.Limits) (limits memory.Limits, ok bool) {
	if total == 0 || now.Fits(total) {
		return memory.Limits{}, false
	}
	limits = memory.Propose(total, now.Connections)
	limits.MaxIndicators = min(limits.MaxIndicators, now.MaxIndicators)
	limits.MaxEntries = min(limits.MaxEntries, now.MaxEntries)
	return limits, true
}

// defaultLimits are the limits of a configuration that sets none.
func defaultLimits() memory.Limits {
	d := config.Default()
	return memory.Of(&d)
}

// hostPublishedPorts returns the ports containers publish on this host.
func hostPublishedPorts() []published.Port {
	if !published.Forwarding() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), publishedTimeout)
	defer cancel()
	ports, _ := published.Ports(ctx, published.Env{}) // the self-check says why they cannot be told
	return ports
}

// isTerminal reports whether f is a terminal (a character device).
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// lookupUserName returns the name of the user with uid, or the uid.
func lookupUserName(uid int) string {
	if u, err := user.LookupId(strconv.Itoa(uid)); err == nil {
		return u.Username
	}
	return strconv.Itoa(uid)
}

// repeatable is a flag that may be given several times.
type repeatable []string

func (r *repeatable) String() string     { return strings.Join(*r, " ") }
func (r *repeatable) Set(s string) error { *r = append(*r, s); return nil }

// answerFlags are the flags that answer the assistant's questions up front.
var answerFlags = []string{"state-dir", "audit-log", "peer", "mode", "allow", "protect-published", "memory-limit", "force"}

func runSetup(args []string, stdout, stderr io.Writer) int {
	return runSetupWith(args, os.Stdin, stdout, stderr, hostSetupEnv())
}

// runSetupWith is obied setup reading answers from stdin and learning about
// the host from env.
func runSetupWith(args []string, stdin io.Reader, stdout, stderr io.Writer, env setupEnv) int {
	const program = "obied setup"
	defaults := setup.Defaults()
	flags := newFlagSet(program)
	configPath := flags.String("config", config.DefaultPath, "configuration `file` to write")
	nonInteractive := flags.Bool("non-interactive", false, "ask nothing: take the answers from the flags below")
	stateDir := flags.String("state-dir", defaults.StateDir, "state `directory` of the node (node.state_dir)")
	auditLog := flags.String("audit-log", defaults.AuditLog, "audit log `file` (audit.path), or none")
	var peers, allows repeatable
	flags.Var(&peers, "peer", "a peer to connect to and trust: `address[,name=NAME][,weight=0..1]` (weight "+
		strconv.FormatFloat(setup.DefaultWeight, 'f', -1, 64)+" unless given); repeat for more peers (default: no peers)")
	mode := flags.String("mode", string(defaults.Mode), "observe or enforce; observe, which blocks nothing, is recommended at first")
	flags.Var(&allows, "allow", "an `address or network` never to block; repeat for more (default: none besides the protected addresses)")
	protect := flags.String("protect-published", protectAuto, "block attackers on ports published by containers too "+
		"(enforce.nftables.forward): `yes`, no, or auto, which is yes if this server has such ports now")
	memoryLimit := flags.String("memory-limit", memoryAuto, "the memory the node stays within: a `size` such as 290MiB, none, or auto, "+
		"which sets a limit if the default ones do not fit this server (node.memory_limit, store.max_indicators, enforce.max_entries)")
	force := flags.Bool("force", false, "replace an existing configuration file; the old one is kept as a backup")
	if code, done := parseNoArgs(flags, args, stdout, stderr); done {
		return code
	}
	path, err := filepath.Abs(*configPath)
	if err != nil {
		usageProblem(program, err.Error()).write(stderr, program)
		return ExitUsage
	}
	if !*nonInteractive {
		if given := setFlags(flags, answerFlags); len(given) > 0 {
			usageProblem(program, "--"+given[0]+" answers a question up front and needs --non-interactive").write(stderr, program)
			return ExitUsage
		}
		// Questions in a pipe or a file would go unseen.
		if !env.terminal() {
			problem{id: "setup-no-terminal", what: "obied setup asks questions, but its input or output is not a terminal",
				why: "questions written into a pipe or a file would go unseen",
				next: []string{"run it in a terminal: sudo obied setup" + config.PathFlag(path),
					"or give the answers as flags with --non-interactive (see obied setup --help)"}}.write(stderr, program)
			return ExitUsage
		}
	}
	// Before any question: a path the file cannot be written to fails now,
	// not after the last answer.
	if err := setup.CheckPath(path); err != nil {
		what, next, _ := strings.Cut(err.Error(), "; ")
		if next == "" {
			next = "choose another file: --config <file>"
		}
		problem{id: "setup-path-refused", what: what, next: []string{next}}.write(stderr, program)
		return ExitFailure
	}
	if err := env.checkWritable(path); err != nil {
		setupWriteProblem(path, err, env).write(stderr, program)
		return ExitFailure
	}
	existing := describeExisting(path)
	// The unchanged example holds no answer of the operator's.
	var old *config.File
	var oldErr error
	if existing != "" && existing != exampleUnchanged {
		old, oldErr = config.LoadFile(path)
	}

	var answers setup.Answers
	replace := *force
	if *nonInteractive {
		if answers, err = answersFromFlags(*stateDir, *auditLog, *mode, peers, allows); err != nil {
			usageProblem(program, err.Error()).write(stderr, program)
			return ExitUsage
		}
		var ports []published.Port
		switch *protect {
		case protectYes:
			answers.Forward = true
		case protectNo:
		case protectAuto:
			ports = env.published()
			answers.Forward = len(ports) > 0
		default:
			usageProblem(program, fmt.Sprintf("--protect-published: %q is not an answer; give yes, no or auto", *protect)).write(stderr, program)
			return ExitUsage
		}
		total := env.memory()
		limited, err := limitsFromFlag(*memoryLimit, total, &answers)
		if err != nil {
			usageProblem(program, "--memory-limit: "+err.Error()).write(stderr, program)
			return ExitUsage
		}
		losses, _ := lossesOf(old, oldErr, answers, path) // answers that make no configuration fail in writeSetup
		if existing != "" && !replace {
			next := "to replace it, add --force; the old file is kept as a backup"
			if len(losses) > 0 {
				next += "; to keep these settings, run obied setup in a terminal, which suggests them, or edit the file"
			}
			problem{id: "setup-file-exists", what: fmt.Sprintf("%s exists already (%s)", path, existing), details: losses,
				why:  "obied setup never replaces a configuration without your consent",
				next: []string{next}}.write(stderr, program)
			return ExitFailure
		}
		if len(losses) > 0 {
			_, _ = fmt.Fprintf(stdout, "Replacing %s:\n  %s\n", path, strings.Join(losses, "\n  "))
		}
		if len(ports) > 0 {
			_, _ = fmt.Fprintf(stdout, "Containers publish %s on this server. Their traffic is forwarded, so blocks reach it only with\n"+
				"enforce.nftables.forward, which this configuration switches on (to leave it off: --protect-published no).\n",
				published.List(ports))
		}
		if limited {
			l := answers.Limits
			_, _ = fmt.Fprintf(stdout, "This server has %s of memory, too little for the default limits. This configuration keeps the node\n"+
				"within %s: at most %d verdicts and %d blocks (to choose yourself: --memory-limit).\n",
				total, l.MemoryLimit, l.MaxIndicators, l.MaxEntries)
		}
	} else {
		a := &assistant{in: bufio.NewReader(stdin), out: stdout, env: env, old: old, oldErr: oldErr}
		var ok bool
		answers, ok, err = a.run(path, existing)
		switch {
		case errors.Is(err, errInputEnded):
			_, _ = io.WriteString(stderr, "\n")
			problem{id: "setup-input-ended", what: "the input ended before every question was answered; nothing was written",
				next: []string{"to set up without questions, give the answers as flags with --non-interactive (see obied setup --help)"}}.
				write(stderr, program)
			return ExitFailure
		case err != nil:
			_, _ = fmt.Fprintf(stderr, "\n%s: %v\n", program, err)
			return ExitIOError
		case !ok:
			_, _ = fmt.Fprintf(stdout, "Nothing was written.\n")
			return ExitOK
		}
		replace = existing != ""
	}
	return writeSetup(program, path, answers, replace, stdout, stderr, env)
}

// setupWriteProblem explains that the configuration cannot be written to
// path, because of err.
func setupWriteProblem(path string, err error, env setupEnv) problem {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	p := problem{id: "setup-cannot-write", what: fmt.Sprintf("cannot write %s as user %s: %v", path, env.userName(), err)}
	if env.euid() == 0 {
		p.next = []string{"choose a place it can write: --config <file>"}
	} else {
		p.why = "the configuration directory belongs to root"
		p.next = []string{"run it as root: sudo obied setup" + config.PathFlag(path)}
	}
	return p
}

// setFlags returns which of names were given on the command line.
func setFlags(fs *flag.FlagSet, names []string) []string {
	var given []string
	fs.Visit(func(f *flag.Flag) {
		for _, name := range names {
			if f.Name == name {
				given = append(given, name)
			}
		}
	})
	return given
}

// answersFromFlags builds the answers given as flags.
func answersFromFlags(stateDir, auditLog, mode string, peers, allows []string) (setup.Answers, error) {
	var a setup.Answers
	var err error
	if a.StateDir, err = setup.ParseStateDir(stateDir); err != nil {
		return a, fmt.Errorf("--state-dir: %w", err)
	}
	if a.AuditLog, err = setup.ParseAuditLog(auditLog); err != nil {
		return a, fmt.Errorf("--audit-log: %w", err)
	}
	if a.Mode, err = setup.ParseMode(mode); err != nil {
		return a, fmt.Errorf("--mode: %w", err)
	}
	for _, spec := range peers {
		p, err := setup.ParsePeer(spec)
		if err == nil {
			err = a.AddPeer(p)
		}
		if err != nil {
			return a, fmt.Errorf("--peer: %w", err)
		}
	}
	for _, s := range allows {
		p, err := setup.ParseAllow(s)
		if err != nil {
			return a, fmt.Errorf("--allow: %w", err)
		}
		a.AddAllow(p)
	}
	return a, nil
}

// limitsFromFlag sets the limits --memory-limit asks for on a server with
// total memory; proposed is set if they are the assistant's own choice.
func limitsFromFlag(value string, total config.Size, a *setup.Answers) (proposed bool, err error) {
	switch value {
	case memoryNone:
		return false, nil
	case memoryAuto:
		a.Limits, proposed = proposedLimits(total, defaultLimits())
		return proposed, nil
	}
	var limit config.Size
	if err := limit.UnmarshalText([]byte(value)); err != nil {
		return false, fmt.Errorf("%q is not an answer; give auto, none or a size such as 290MiB", value)
	}
	if least := memory.Least(0); limit < least {
		return false, fmt.Errorf("a node needs at least %s", least)
	}
	a.Limits = memory.For(limit, 0)
	return false, nil
}

// describeExisting says what the file at path is: "" if there is none,
// else whether it is still the example install.sh installed next to it.
func describeExisting(path string) string {
	current, err := os.ReadFile(path) // #nosec G304 -- the configuration path the operator chose.
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ""
	case err != nil:
		return "it cannot be read: " + err.Error()
	}
	example, err := os.ReadFile(path + ".example") // #nosec G304 -- next to the configuration.
	if err == nil && bytes.Equal(current, example) {
		return exampleUnchanged
	}
	return "with settings of your own"
}

// exampleUnchanged describes a configuration install.sh installed and
// nobody changed.
const exampleUnchanged = "the unchanged example that install.sh installed"

// writeSetup renders and writes the configuration and tells the operator
// what to do next.
func writeSetup(program, path string, a setup.Answers, replace bool, stdout, stderr io.Writer, env setupEnv) int {
	data, err := setup.Render(a, path)
	var backup string
	if err == nil {
		backup, err = setup.Write(path, data, setup.WriteOptions{Replace: replace, Group: env.group})
	}
	if err == nil {
		_, _ = fmt.Fprintf(stdout, "Wrote %s.\n", path)
	}
	// Also after a failure, the operator must learn where the old file is.
	if backup != "" {
		_, _ = fmt.Fprintf(stdout, "The previous file is kept as %s.\n", backup)
	}
	if err != nil {
		problem{id: "setup-write-failed", what: "cannot write the configuration: " + err.Error(),
			next: []string{"check the directory, its permissions and free space, then run obied setup again"}}.write(stderr, program)
		return ExitFailure
	}
	if !env.groupExists(env.group) {
		_, _ = fmt.Fprintf(stdout, "\nThe group %s does not exist, so obied, running as %s, cannot read the file.\n"+
			"Run install.sh from the release first; it creates the user and the group.\n", env.group, env.group)
	}
	for _, note := range a.Notes() {
		_, _ = fmt.Fprintf(stdout, "\n%s\n", note)
	}
	if addr, ok := env.session(); ok && !a.Protects(addr) {
		_, _ = fmt.Fprintf(stdout, "\n%s", session.LockoutWarning(addr, a.Mode == config.ModeEnforce, "sudo obiectl"))
	}
	if _, err = io.WriteString(stdout, nextSteps(path)); err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: writing the next steps: %v\n", program, err)
		return ExitIOError
	}
	return ExitOK
}

// nextSteps tells the operator what to do after writing the configuration
// file at path: start the node, check it, go on with the tutorial.
func nextSteps(path string) string {
	start := "Start the node (if it runs already, restart it instead):\n"
	if path != config.DefaultPath {
		start = "Start the node (if it runs already, restart it instead). The shipped\n" +
			"     service reads " + config.DefaultPath + ", so first set both --config in it\n" +
			"     to this file:\n" +
			"       sudo systemctl edit --full obied\n"
	}
	return fmt.Sprintf(`
Next steps:
  1. %s       sudo systemctl enable --now obied
       sudo systemctl restart obied
  2. Check the node and this server; every problem comes with what to do:
       sudo obied self-check%s
  3. Open the tutorial and go on with connecting Fail2Ban:
       %s
`, start, config.PathFlag(path), TutorialURL)
}

// errInputEnded means the input ended before every question was answered.
var errInputEnded = errors.New("input ended")

// assistant asks the setup questions on a terminal.
type assistant struct {
	in  *bufio.Reader
	out io.Writer
	env setupEnv
	// ports are the ports containers publish; questions is how many
	// questions there are.
	ports     []published.Port
	questions int
	// old is the configuration to be replaced, whose values are the
	// suggestions; nil without one, or if it is unusable because of oldErr.
	old    *config.File
	oldErr error
	err    error // first error writing to out
}

// printf writes to the operator, remembering the first error.
func (a *assistant) printf(format string, args ...any) {
	if _, err := fmt.Fprintf(a.out, format, args...); err != nil && a.err == nil {
		a.err = err
	}
}

// line prints prompt and reads one answer, trimmed.
func (a *assistant) line(prompt string) (string, error) {
	a.printf("%s", prompt)
	if a.err != nil {
		return "", a.err
	}
	text, err := a.in.ReadString('\n')
	if errors.Is(err, io.EOF) && text == "" {
		return "", errInputEnded
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSpace(text), nil
}

// ask asks until parse accepts the answer; an empty answer takes def.
func (a *assistant) ask(label, def string, parse func(string) error) (string, error) {
	for {
		prompt := label + ": "
		if def != "" {
			prompt = label + " [" + def + "]: "
		}
		answer, err := a.line(prompt)
		if err != nil {
			return "", err
		}
		if answer == "" {
			answer = def
		}
		if err := parse(answer); err != nil {
			a.printf("  %v\n", err)
			continue
		}
		return answer, nil
	}
}

// confirm asks a yes/no question; an empty answer takes def.
func (a *assistant) confirm(label string, def bool) (bool, error) {
	choices := "[y/N]"
	if def {
		choices = "[Y/n]"
	}
	for {
		answer, err := a.line(label + " " + choices + ": ")
		if err != nil {
			return false, err
		}
		switch strings.ToLower(answer) {
		case "":
			return def, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		a.printf("  Please answer y or n.\n")
	}
}

// question prints the number, title and explanation of a question.
func (a *assistant) question(n int, title, explanation string) {
	a.printf("\n%d/%d  %s\n", n, a.questions, title)
	for _, line := range strings.Split(strings.TrimSpace(explanation), "\n") {
		a.printf("      %s\n", line)
	}
}

// run asks every question and the final confirmation. ok is false when
// the operator decided not to write the file.
func (a *assistant) run(path, existing string) (answers setup.Answers, ok bool, err error) {
	answers = setup.Defaults()
	if a.old != nil {
		answers = setup.From(a.old)
	}
	a.questions = setupQuestions
	steps := []func(*setup.Answers) error{a.askStateDir, a.askAuditLog, a.askPeers, a.askMode, a.askAllow}
	now := defaultLimits()
	if a.old != nil {
		now = memory.Of(a.old.Config)
	}
	if limits, small := proposedLimits(a.env.memory(), now); small {
		a.questions++
		steps = append(steps, func(answers *setup.Answers) error { return a.askMemory(answers, now, limits) })
	}
	if a.ports = a.env.published(); len(a.ports) > 0 {
		a.questions++
		steps = append(steps, a.askPublished)
	}
	a.printf("OBIE setup\n\n"+
		"This assistant writes the configuration of this node to %s.\n"+
		"It asks %d questions. Each suggestion in [brackets] is %s:\n"+
		"press Enter to take it. Nothing is written until you confirm at the end.\n",
		path, a.questions, map[bool]string{false: "a safe choice", true: "what the file sets now"}[a.old != nil])
	if existing != "" {
		a.printf("\n%s exists already (%s).\nYou will be asked before it is replaced; the old file is kept as a backup.\n", path, existing)
	}
	switch {
	case a.oldErr != nil:
		a.printf("It cannot be used as it is, so none of its settings are suggested or kept:\n  %s\n",
			strings.ReplaceAll(a.oldErr.Error(), "\n", "\n  "))
	case a.old != nil:
		a.printf("Settings this assistant does not ask about are kept; comments are not.\n")
	}
	for _, step := range steps {
		if err := step(&answers); err != nil {
			return answers, false, err
		}
	}
	losses, err := lossesOf(a.old, nil, answers, path)
	if err != nil {
		return answers, false, err
	}
	a.summary(answers, losses)
	if existing == "" {
		ok, err = a.confirm("Write "+path+"?", true)
	} else {
		ok, err = a.confirm("Replace "+path+"? The old file is kept as a backup.", existing == exampleUnchanged)
	}
	return answers, ok, err
}

func (a *assistant) askStateDir(answers *setup.Answers) error {
	a.question(1, "Where should the node keep its state?", `
The state directory holds the node's identity key, its name on the
network, which you should back up, and its database of verdicts. The
shipped service can only write to `+setup.ServiceStateDir+`; keep it unless you
also adapt the service.`)
	answer, err := a.ask("State directory", answers.StateDir, func(s string) error {
		_, err := setup.ParseStateDir(s)
		return err
	})
	answers.StateDir, _ = setup.ParseStateDir(answer)
	return err
}

func (a *assistant) askAuditLog(answers *setup.Answers) error {
	a.question(2, "Where should the node write its audit log?", `
The node's own log always goes to the system journal (journalctl -u obied).
The audit log also records every decision, override and report, one JSON
line each, for you or your SIEM. Type none to go without it.`)
	def := answers.AuditLog
	if def == "" {
		def = "none"
	}
	answer, err := a.ask("Audit log", def, func(s string) error {
		_, err := setup.ParseAuditLog(s)
		return err
	})
	answers.AuditLog, _ = setup.ParseAuditLog(answer)
	return err
}

func (a *assistant) askPeers(answers *setup.Answers) error {
	a.question(3, "Which peers should this node connect to?", `
A peer is another OBIE node, such as a friend's server. Its operator gives
you its address, which ends in its peer ID, for example
  /dns4/obie.friend.example/tcp/4001/p2p/12D3KooW...
Without peers the node works on its own and acts only on what this server
detects; you can add peers later. Enter one address per line and an empty
line when you are done.`)
	if len(answers.Peers) > 0 {
		a.printf("The node has these peers now:\n  %s\n", strings.Join(peerLines(answers.Peers), "\n  "))
		keep, err := a.confirm("Keep them?", true)
		if err != nil {
			return err
		}
		if !keep {
			answers.Peers = nil
		}
	}
	entered := map[string]bool{} // by peer ID
	for {
		answer, err := a.line("Peer address (empty: done): ")
		if err != nil || answer == "" {
			return err
		}
		p, err := setup.ParsePeerAddress(answer)
		if err == nil && entered[p.PeerID] {
			err = fmt.Errorf("the peer %s is already listed", p.PeerID)
		}
		if err != nil {
			a.printf("  %v\n", err)
			continue
		}
		entered[p.PeerID] = true
		known := slices.IndexFunc(answers.Peers, func(q setup.Peer) bool { return q.PeerID == p.PeerID })
		if known >= 0 {
			q := answers.Peers[known]
			if q.Name != "" {
				p.Name = q.Name
			}
			if !q.Untrusted {
				p.Weight, p.Group, p.Export = q.Weight, q.Group, q.Export
			}
			if old := q.Addresses(); len(old) > 0 && !slices.Equal(old, []string{p.Address}) {
				a.printf("  This node knows that peer already; the address replaces %s.\n", strings.Join(old, " "))
			}
		}
		name, err := a.ask("  Name of this peer", p.Name, func(s string) error { _, err := setup.ParseName(s); return err })
		if err != nil {
			return err
		}
		p.Name, _ = setup.ParseName(name)
		a.printf("  How much do you trust its verdicts, from 0 (not at all) to 1 (fully)?\n" +
			"  With the default settings, one peer alone never gets an address blocked.\n")
		weight, err := a.ask("  Trust weight", strconv.FormatFloat(p.Weight, 'f', -1, 64), func(s string) error {
			_, err := setup.ParseWeight(s)
			return err
		})
		if err != nil {
			return err
		}
		p.Weight, _ = setup.ParseWeight(weight)
		if known >= 0 {
			answers.Peers[known] = p
			continue
		}
		if err := answers.AddPeer(p); err != nil {
			return err
		}
	}
}

func (a *assistant) askMode(answers *setup.Answers) error {
	a.question(4, "Should the node start in observe mode?", `
In observe mode the node decides and shows what it would block, but never
touches the firewall. This is the default, and recommended: watch what it
would do for a few days before you let it block (enforce mode).`)
	enforcing := answers.Mode == config.ModeEnforce
	observe, err := a.confirm("Start in observe mode?", !enforcing)
	if err != nil || enforcing && !observe {
		return err // it goes on enforcing, with the backend it has
	}
	if observe {
		answers.Mode = config.ModeObserve
		return nil
	}
	a.printf("  Enforce mode blocks through nftables from the first start. An address you\n" +
		"  administer this server from that is not protected (next question) can lock\n" +
		"  you out.\n")
	enforce, err := a.confirm("  Start in enforce mode anyway?", false)
	if enforce {
		answers.Mode, answers.Backend = config.ModeEnforce, config.BackendNFTables
	}
	return err
}

func (a *assistant) askAllow(answers *setup.Answers) error {
	explanation := `
Private networks, this server's own addresses and the peer addresses you
entered are always protected. Add the addresses or networks you administer
this server from, so that OBIE can never lock you out.`
	var suggested []string
	for _, p := range answers.Allow {
		suggested = append(suggested, p.String())
	}
	if addr, ok := a.env.session(); ok {
		if answers.Protects(addr) {
			explanation += "\nYour SSH session comes from " + addr.String() + ", which is protected already."
		} else {
			explanation += "\nYour SSH session comes from " + addr.String() + ", which is not protected yet."
			suggested = append(suggested, netip.PrefixFrom(addr, addr.BitLen()).String())
		}
	}
	def := "none"
	if len(suggested) > 0 {
		def = strings.Join(suggested, " ")
	}
	a.question(5, "Which addresses must never be blocked?", explanation)
	var allow []netip.Prefix
	_, err := a.ask("Addresses or networks, separated by spaces, or none", def, func(s string) error {
		var err error
		allow, err = parseAllowList(s)
		return err
	})
	if err != nil {
		return err
	}
	had := answers.Allow
	answers.Allow = nil
	for _, p := range allow {
		answers.AddAllow(p)
	}
	// An answer that only names the new network is easily meant as an
	// addition.
	var gone []string
	for _, p := range had {
		if !slices.ContainsFunc(allow, func(q netip.Prefix) bool { return q.Bits() <= p.Bits() && q.Contains(p.Addr()) }) {
			gone = append(gone, p.String())
		}
	}
	if len(gone) == 0 {
		return nil
	}
	remove, err := a.confirm("  Your answer leaves out "+strings.Join(gone, " ")+", which the file protects now. Remove it?", false)
	if err != nil || remove {
		return err
	}
	answers.Allow = had
	for _, p := range allow {
		answers.AddAllow(p)
	}
	return nil
}

// askMemory proposes limits on a server that is too small for now, the
// default ones or those of the file that is replaced.
func (a *assistant) askMemory(answers *setup.Answers, now, limits memory.Limits) error {
	whose := "the default limits"
	if now != defaultLimits() {
		whose = "the limits in the file"
	}
	a.question(setupQuestions+1, "Should OBIE stay within "+limits.MemoryLimit.String()+" of memory?", `
This server has `+a.env.memory().String()+` of memory. With `+whose+`, a flood of reports
could make OBIE use up to `+now.Peak().String()+` and starve your other programs.
Recommended: keep it within `+limits.MemoryLimit.String()+`. The node then holds at most
`+strconv.Itoa(limits.MaxIndicators)+` verdicts and `+strconv.Itoa(limits.MaxEntries)+` blocks; the verdicts that expire first make room.`)
	yes, err := a.confirm("Limit the memory?", true)
	if yes {
		answers.SetLimits(limits)
	}
	return err
}

// askPublished proposes enforce.nftables.forward on a server whose
// containers publish ports.
func (a *assistant) askPublished(answers *setup.Answers) error {
	a.question(a.questions, "Should blocks cover the ports of your containers too?", `
Containers publish `+published.List(a.ports)+` on this server. This traffic is
forwarded to them and passes by the ordinary blocks: an address that OBIE
blocks would still reach your containers. Recommended: cover it too
(enforce.nftables.forward). Your containers then get no answer from blocked
addresses either.`)
	forwarded := answers.Forward
	var err error
	answers.Forward, err = a.confirm("Protect the published ports too?", forwarded || !a.old.Sets("enforce.nftables.forward"))
	if answers.Forward && !forwarded {
		answers.Backend = config.BackendNFTables
	}
	return err
}

// lossesOf names what writing answers to path takes away from the
// configuration old, which may be nil, or unusable because of oldErr.
func lossesOf(old *config.File, oldErr error, answers setup.Answers, path string) ([]string, error) {
	data, err := setup.Render(answers, path)
	switch {
	case err != nil:
		return nil, err
	case oldErr != nil:
		return []string{"what it sets now cannot be listed, because it cannot be used: " + strings.Join(strings.Fields(oldErr.Error()), " ")}, nil
	case old == nil:
		return nil, nil
	}
	next, err := config.Parse(data)
	if err != nil {
		return nil, err
	}
	return setup.Losses(old.Config, next), nil
}

// peerLines describe peers, one line each.
func peerLines(peers []setup.Peer) []string {
	lines := make([]string, len(peers))
	for i, p := range peers {
		name, trust := p.Name, "trust "+strconv.FormatFloat(p.Weight, 'f', -1, 64)
		if p.Group != "" {
			trust += ", group " + p.Group
		}
		if p.Export {
			trust += ", export"
		}
		if p.External {
			trust += ", external"
		}
		if p.Untrusted {
			name, trust = p.PeerID, "not trusted"
		}
		addrs := strings.Join(p.Addresses(), " ")
		if addrs == "" {
			addrs = p.PeerID + ", without an address: it connects to this node"
			if p.External {
				addrs = p.PeerID + ", which may not connect to this node"
			}
		}
		lines[i] = fmt.Sprintf("%s (%s) %s", name, trust, addrs)
	}
	return lines
}

// parseAllowList parses addresses and networks separated by spaces or
// commas; "none" is the empty list.
func parseAllowList(s string) ([]netip.Prefix, error) {
	if strings.EqualFold(strings.TrimSpace(s), "none") {
		return nil, nil
	}
	var out []netip.Prefix
	for _, field := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' || r == '\t' }) {
		p, err := setup.ParseAllow(field)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// summary shows the answers before they are written, with what they take away
// from the configuration they replace.
func (a *assistant) summary(answers setup.Answers, losses []string) {
	audit := answers.AuditLog
	if audit == "" {
		audit = "none"
	}
	peers := "none: the node works on its own"
	if len(answers.Peers) > 0 {
		peers = strings.Join(peerLines(answers.Peers), "\n                   ")
	}
	allow := "only the always protected addresses"
	if len(answers.Allow) > 0 {
		parts := make([]string, len(answers.Allow))
		for i, p := range answers.Allow {
			parts[i] = p.String()
		}
		allow = strings.Join(parts, " ")
	}
	if len(a.ports) > 0 {
		covered := "not protected: blocked addresses still reach them"
		if answers.Forward {
			covered = "protected too"
		}
		allow += "\n  Published ports: " + covered
	}
	if answers.Limits != (memory.Limits{}) {
		allow += fmt.Sprintf("\n  Memory limit:    %s (%d verdicts, %d blocks)", answers.Limits.MemoryLimit,
			answers.Limits.MaxIndicators, answers.Limits.MaxEntries)
	}
	mode := string(answers.Mode)
	if answers.Mode == config.ModeEnforce && answers.Backend == config.BackendDryRun {
		mode += " with the dryrun backend, which blocks nothing"
	}
	if len(answers.Kept) > 0 {
		keys := make([]string, len(answers.Kept))
		for i, k := range answers.Kept {
			keys[i] = k.Key
		}
		allow += "\n  Kept as well:    " + strings.Join(keys, " ")
	}
	if len(losses) > 0 {
		allow += "\n  Changes the present file:\n                   " + strings.Join(losses, "\n                   ")
	}
	a.printf("\nSummary\n"+
		"  State directory: %s\n"+
		"  Audit log:       %s\n"+
		"  Peers:           %s\n"+
		"  Mode:            %s\n"+
		"  Never blocked:   %s\n\n",
		answers.StateDir, audit, peers, mode, allow)
}
