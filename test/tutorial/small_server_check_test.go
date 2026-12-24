//go:build tutorial && linux

package tutorial

import (
	"slices"
	"strings"
	"testing"
)

// smallMemory limits the server's container. The setup reads the limit like
// the memory of a server, so the check needs no small machine.
const smallMemory = "1536m"

// TestSmallServer switches enforcement on as the tutorial and the guide show
// it, on a server with little memory, where the setup writes limits and so a
// section enforce: in observe mode as well (WP-4207). It does so with the
// file as setup writes it, and as it wrote it before, without a backend.
func TestSmallServer(t *testing.T) {
	if *cyclonedx == "" {
		t.Fatal("-tutorial.cyclonedx is not set; run the check with make tutorial-check")
	}
	tutorial := parsePage(readRepoFile(t, tutorialPath))
	c := newCheck(t, "obie-small-server-check", releaseOf(t, tutorial))
	t.Cleanup(c.remove)
	c.release = t.TempDir()
	c.buildRelease(c.version)
	c.buildHostImage()
	c.startServer("--memory="+smallMemory, "--memory-swap="+smallMemory)
	c.asRoot(strings.ReplaceAll(`
tar -xzf /srv/release/VERSION/obie-VERSION-linux-amd64.tar.gz -C /srv
/srv/obie-VERSION-linux-amd64/install.sh`, "VERSION", c.version))

	// Setup with the tutorial's answers, and the suggestion for the question
	// only a small server gets, before the last one.
	i := slices.IndexFunc(tutorial.steps, func(s step) bool { return s.section == "3. Set up the node" && s.hasWant })
	if i < 0 {
		t.Fatal("the tutorial shows no setup")
	}
	typed := answers(tutorial.steps[i].want)
	typed = slices.Insert(typed, len(typed)-1, answer{prompt: "Limit the memory? [Y/n]:"})
	if out, err := c.inTerminal(tutorial.steps[i].commands[0], typed); err != nil {
		t.Fatalf("%s: %v\n%s", tutorial.steps[i].commands[0], err, out)
	}
	c.asRoot(`grep -q '^  mode: observe$' /etc/obie/obie.yaml && grep -q '^  max_entries: ' /etc/obie/obie.yaml
cp /etc/obie/obie.yaml /root/setup.yaml
systemctl enable --now obied
obiectl report --protocol ssh --reason password_bruteforce ` + attacker)

	for page, steps := range switchSteps(t) {
		for _, before := range []struct{ name, change string }{
			{"as setup writes the file", "true"},
			{"as setup wrote it before", "sed -i '/^  backend: /d' /etc/obie/obie.yaml"},
		} {
			t.Logf("%s, %s", page, before.name)
			// A server that has not blocked yet: no table of the round before.
			c.asRoot("systemctl reset-failed obied; systemctl stop obied; obied teardown-firewall\n" +
				"cat /root/setup.yaml >/etc/obie/obie.yaml\n" + before.change + "\nsystemctl start obied")
			c.until("sudo nft list tables", "the node blocks in observe mode",
				func(out string) bool { return !strings.Contains(out, "table inet obie") })
			for _, s := range steps {
				for _, cmd := range s.commands {
					c.run(s, cmd)
				}
			}
			c.until("sudo nft list table inet obie", "the firewall does not block "+attacker,
				func(out string) bool { return strings.Contains(out, attacker) })
		}
	}
}
