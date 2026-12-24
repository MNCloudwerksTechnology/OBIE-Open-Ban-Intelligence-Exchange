package tutorial

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/memory"
	"github.com/MNCloudwerksTechnology/obie/internal/setup"
)

const (
	// switchOn is the part of step 10 that switches enforcement on, and
	// switchGuide the guide that does the same.
	switchOn    = "Switch enforcement on"
	switchGuide = "switch-enforcement.md"
	configFile  = "/etc/obie/obie.yaml"
)

// switchSteps returns, by page, the steps that switch enforcement on.
func switchSteps(t *testing.T) map[string][]step {
	t.Helper()
	pages := map[string][]step{}
	for _, s := range parsePage(readRepoFile(t, tutorialPath)).steps {
		if s.section == enforceSection && s.subsection == switchOn {
			s.file = tutorialPath
			pages[tutorialPath] = append(pages[tutorialPath], s)
		}
	}
	for _, g := range readGuides(t) {
		if g.file != switchGuide {
			continue
		}
		for _, s := range g.steps {
			if s.section == stepsSection || s.section == checkSection {
				pages[s.file] = append(pages[s.file], s)
			}
		}
	}
	if len(pages) != 2 {
		t.Fatalf("%d pages switch enforcement on, want %s and %s", len(pages), tutorialPath, switchGuide)
	}
	return pages
}

// TestSwitchingOnBlocksWhateverTheFileHolds runs the commands with which the
// tutorial and the guide change the configuration on every form the file can
// have, as setup writes it now, as it wrote it before, or by hand: the node
// must block through nftables afterwards, and keep every other setting.
func TestSwitchingOnBlocksWhateverTheFileHolds(t *testing.T) {
	render := func(limits memory.Limits) string {
		a := setup.Defaults()
		a.SetLimits(limits)
		data, err := setup.Render(a, configFile)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	small := render(memory.Propose(1536*config.MiB, 0))
	if !strings.Contains(small, "\nenforce:\n") {
		t.Fatalf("setup writes no section enforce: for a small server:\n%s", small)
	}
	const observe = "node:\n  mode: observe\n"
	files := map[string]string{
		"setup":                 render(memory.Limits{}),
		"setup, small server":   small,
		"earlier setup, small":  strings.Replace(small, "  backend: nftables\n", "", 1),
		"no section":            observe,
		"only another setting":  observe + "enforce:\n  max_entries: 75000\nlog:\n  level: debug\n",
		"only nested settings":  observe + "enforce:\n  nftables:\n    forward: true\n",
		"dryrun":                observe + "enforce: # blocking\n  max_entries: 5\n  backend: dryrun # for now\n",
		"nftables already":      observe + "enforce:\n  backend: nftables\n  max_entries: 5\n",
		"the last line is open": observe + "enforce:\n  max_entries: 5",
	}
	for page, steps := range switchSteps(t) {
		var script []string
		for _, s := range steps {
			for _, cmd := range s.commands {
				if strings.Contains(cmd, configFile) && !strings.Contains(cmd, "obied ") {
					script = append(script, cmd)
				}
			}
		}
		for name, text := range files {
			t.Run(filepath.Base(page)+"/"+name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "obie.yaml")
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
				before, err := config.Load(path)
				if err != nil {
					t.Fatal(err)
				}
				commands := "sudo() { \"$@\"; }\n" + strings.ReplaceAll(strings.Join(script, "\n"), configFile, path)
				for range 2 { // a second time changes nothing
					if out, err := exec.Command("bash", "-ec", commands).CombinedOutput(); err != nil { // #nosec G204 -- the page's commands.
						t.Fatalf("%v\n%s\n%s", err, commands, out)
					}
				}
				after, err := config.Load(path)
				if err != nil {
					data, _ := os.ReadFile(path) // #nosec G304 -- the test's own file.
					t.Fatalf("%v\n%s", err, data)
				}
				if after.Node.Mode != config.ModeEnforce || after.Enforce.Backend != config.BackendNFTables {
					t.Errorf("mode %s with the backend %s: the node blocks nothing", after.Node.Mode, after.Enforce.Backend)
				}
				for _, key := range config.Changed(before, after) {
					if !slices.Contains([]string{"node.mode", "enforce.backend"}, key) {
						t.Errorf("the commands change %s too", key)
					}
				}
			})
		}
	}
}
