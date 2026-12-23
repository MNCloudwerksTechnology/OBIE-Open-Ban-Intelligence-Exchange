//go:build docker

package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Images: dind is the server, web the container on it.
const (
	dindImage = "docker:29-dind"
	webImage  = "busybox:1.37"
)

// reconcileInterval is enforce.reconcile_interval of the node under test;
// recovery bounds how long a reload of the firewall may leave it open: the
// interval, the first retry (1 s) and slack for a slow host.
const (
	reconcileInterval = 3 * time.Second
	recovery          = reconcileInterval + 3*time.Second
)

// The clients, each a network namespace behind the server with an IPv4 and
// an IPv6 address, and the server's address on each link. They are public
// addresses, which OBIE blocks, and never leave the container.
var (
	attacker = client{name: "attacker", v4: "85.10.0", v6: "2a0a:33"}
	visitor  = client{name: "visitor", v4: "85.10.1", v6: "2a0a:22"}
)

type client struct{ name, v4, v6 string }

// ip returns the client's address of the family v.
func (c client) ip(v string) string {
	if v == "IPv6" {
		return c.v6 + "::7"
	}
	return c.v4 + ".7"
}

// url returns the URL of port of the server for the family v.
func (c client) url(v, port string) string {
	if v == "IPv6" {
		return "http://[" + c.v6 + "::1]:" + port + "/"
	}
	return "http://" + c.v4 + ".1:" + port + "/"
}

// The two ports of the server: one of a program on the server itself, one
// that a container publishes.
var ports = map[string]string{"host port": "8080", "published port": "80"}

// server is the privileged container that runs Docker, obied and the
// clients.
type server struct {
	t    *testing.T
	name string
}

// sh runs script in the server.
func (s *server) sh(script string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return run(ctx, nil, "docker", "exec", s.name, "sh", "-c", script)
}

func (s *server) must(script string) string {
	s.t.Helper()
	out, err := s.sh(script)
	if err != nil {
		s.t.Fatalf("%s: %v", script, err)
	}
	return out
}

// spawn starts script in the server and leaves it running, its output in
// /var/log/<log>.
func (s *server) spawn(log, script string) {
	s.t.Helper()
	if _, err := run(context.Background(), nil, "docker", "exec", "-d", s.name, "sh", "-c",
		"exec >>/var/log/"+log+" 2>&1; "+script); err != nil {
		s.t.Fatal(err)
	}
}

// within polls check until it succeeds, for at most d.
func (s *server) within(d time.Duration, what string, check func() error) {
	s.t.Helper()
	start := time.Now()
	for {
		err := check()
		if err == nil {
			s.t.Logf("%s after %s", what, time.Since(start).Round(100*time.Millisecond))
			return
		}
		if time.Since(start) > d {
			s.t.Fatalf("%s: not within %s: %v", what, d, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// reaches reports whether c gets an answer from port over the family v.
func (s *server) reaches(c client, v, port string) bool {
	_, err := s.sh(fmt.Sprintf("nsenter -t $(cat /run/%s.pid) -n wget -q -T 1 -O /dev/null '%s'", c.name, c.url(v, port)))
	return err == nil
}

// expect checks which clients reach which port over both families: the
// visitor always, the attacker only the ports in open.
func (s *server) expect(open ...string) error {
	var wrong []error
	for _, v := range []string{"IPv4", "IPv6"} {
		for what, port := range ports {
			if !s.reaches(visitor, v, port) {
				wrong = append(wrong, fmt.Errorf("the visitor does not reach the %s over %s", what, v))
			}
			want := strings.Contains(strings.Join(open, ","), what)
			if got := s.reaches(attacker, v, port); got != want {
				wrong = append(wrong, fmt.Errorf("the attacker reaches the %s over %s: %v, want %v", what, v, got, want))
			}
		}
	}
	return errors.Join(wrong...)
}

func (s *server) startDocker() {
	s.t.Helper()
	s.spawn("dockerd.log", "exec dind dockerd --host unix:///var/run/docker.sock")
	s.within(30*time.Second, "Docker runs", func() error { _, err := s.sh("docker info"); return err })
}

// startNode writes the configuration with enforce.nftables.forward and
// (re)starts obied with it.
func (s *server) startNode(forward bool) {
	s.t.Helper()
	s.must(fmt.Sprintf(`mkdir -p /etc/obie; cat >/etc/obie/obie.yaml <<EOF
node: {mode: enforce}
mesh: {listen: [/ip4/127.0.0.1/tcp/4001]}
allowlist: {cidrs: [%s.0/24]}
enforce:
  backend: nftables
  reconcile_interval: %s
  nftables: {forward: %v}
EOF
mkdir -p /run/obie; pkill obied; while pgrep obied; do sleep 0.1; done; obied run --check-config`, visitor.v4, reconcileInterval, forward))
	s.spawn("obied.log", "exec obied run")
	s.within(20*time.Second, "obied runs", func() error { _, err := s.sh("obiectl status"); return err })
}

// TestPublishedPorts: with enforce.nftables.forward a blocked IPv4 and a
// blocked IPv6 address reach neither a port of the server nor one that a
// container publishes, while another client reaches both, also after a
// restart of Docker and after a reload of the firewall removed OBIE's
// table. Without it the self-check says which port is open.
func TestPublishedPorts(t *testing.T) {
	s := newServer(t)
	s.within(20*time.Second, "both clients reach both ports", func() error { return s.expect("host port", "published port") })

	s.startNode(false)
	s.must("obiectl block " + attacker.ip("IPv4") + "; obiectl block " + attacker.ip("IPv6"))
	s.within(10*time.Second, "without enforce.nftables.forward only the host port is protected", func() error { return s.expect("published port") })
	const warning = "ports published by containers are not protected: blocked addresses still reach 80/tcp"
	if out, _ := s.sh("obied self-check"); !strings.Contains(out, warning) || !strings.Contains(out, "enforce.nftables.forward: true") {
		t.Errorf("the self-check does not warn:\n%s", out)
	}
	if out := s.must("obied setup --non-interactive --config /tmp/new.yaml; cat /tmp/new.yaml"); !strings.Contains(out, "Containers publish 80/tcp") ||
		!strings.Contains(out, "forward: true") {
		t.Errorf("the setup does not propose the setting:\n%s", out)
	}

	s.startNode(true)
	s.within(10*time.Second, "with enforce.nftables.forward both ports are protected", func() error { return s.expect() })
	if out, _ := s.sh("obied self-check"); !strings.Contains(out, "ports published by containers are protected too: 80/tcp") {
		t.Errorf("the self-check does not see the protection:\n%s", out)
	}

	s.must("kill $(cat /var/run/docker.pid); while [ -e /var/run/docker.pid ]; do sleep 0.1; done")
	s.startDocker()
	s.within(20*time.Second, "after a restart of Docker both ports are protected", func() error { return s.expect() })

	// What nft flush ruleset does to OBIE's table. The rest of the
	// firewall is Docker's, which needs its own restart after a flush.
	s.must("obied teardown-firewall")
	s.within(recovery, "the reconciler restores the table", func() error {
		if s.reaches(attacker, "IPv4", ports["published port"]) {
			return errors.New("the attacker reaches the published port")
		}
		return nil
	})
	if err := s.expect(); err != nil {
		t.Error(err)
	}
}

// newServer starts the server with Docker, a web server on a host port,
// one in a container with a published port, and the clients.
func newServer(t *testing.T) *server {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	bin := t.TempDir()
	build := exec.CommandContext(ctx, "go", "build", "-trimpath", "-o", bin, "../../cmd/obied", "../../cmd/obiectl") // #nosec G204 -- fixed command of this test.
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	for _, image := range []string{dindImage, webImage} {
		if _, err := run(ctx, nil, "docker", "image", "inspect", image); err == nil {
			continue
		}
		if _, err := run(ctx, nil, "docker", "pull", "-q", image); err != nil {
			t.Fatal(err)
		}
	}
	s := &server{t: t, name: fmt.Sprintf("obie-docker-check-%d", os.Getpid())}
	if _, err := run(ctx, nil, "docker", "run", "-d", "--rm", "--privileged", "--name", s.name,
		"--entrypoint", "sleep", dindImage, "infinity"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := s.sh("tail -n 40 /var/log/dockerd.log /var/log/obied.log; iptables-save -t nat")
			t.Logf("the server:\n%s", out)
		}
		if _, err := run(context.Background(), nil, "docker", "rm", "-f", "-v", s.name); err != nil {
			t.Error(err)
		}
	})
	for _, name := range []string{"obied", "obiectl"} {
		if _, err := run(ctx, nil, "docker", "cp", filepath.Join(bin, name), s.name+":/usr/local/bin/"); err != nil {
			t.Fatal(err)
		}
	}
	s.startDocker()
	image, err := run(ctx, nil, "docker", "save", webImage)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(ctx, strings.NewReader(image), "docker", "exec", "-i", s.name, "docker", "load"); err != nil {
		t.Fatal(err)
	}
	s.must("docker network create --ipv6 web")
	httpd := webImage + " sh -c 'echo ok >/tmp/index.html; exec httpd -f -h /tmp -p %s'"
	s.must("docker run -d --restart always --network web -p 80:80 " + fmt.Sprintf(httpd, "80"))
	s.must("docker run -d --restart always --network host " + fmt.Sprintf(httpd, ports["host port"]))
	for _, c := range []client{attacker, visitor} {
		s.spawn(c.name+".log", "unshare -n sh -c 'echo $$ >/run/"+c.name+".pid; exec sleep infinity'")
		s.within(5*time.Second, c.name+" has a network namespace", func() error { _, err := s.sh("test -s /run/" + c.name + ".pid"); return err })
		s.must(strings.NewReplacer("NAME", c.name, "V4", c.v4, "V6", c.v6).Replace(`set -e
pid=$(cat /run/NAME.pid)
ip link add NAME type veth
uplink=$(ip link | sed -n 's/^[0-9]*: \(.*\)@NAME: .*/\1/p') # BusyBox names the peer itself
ip link set $uplink netns $pid
ip addr add V4.1/24 dev NAME; ip addr add V6::1/64 dev NAME; ip link set NAME up
ns() { nsenter -t $pid -n "$@"; }
ns ip addr add V4.7/24 dev $uplink; ns ip addr add V6::7/64 dev $uplink; ns ip link set $uplink up`))
	}
	return s
}

// run runs a program with stdin and returns its standard output; an error
// holds its standard error.
func run(ctx context.Context, stdin *strings.Reader, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- fixed commands of this test.
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String(), nil
}
