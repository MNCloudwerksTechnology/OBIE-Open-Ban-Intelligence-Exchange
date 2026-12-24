package testrights

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestMissing runs a test without rights in a process of its own, as a
// contributor's machine and as CI would.
func TestMissing(t *testing.T) {
	const child = "OBIE_TESTRIGHTS_CHILD"
	if os.Getenv(child) != "" {
		Missing(t, "no namespace: %d", 7)
		t.Fatal("Missing returned")
	}
	for _, tt := range []struct {
		name, env, want string
		ok              bool
	}{
		{"skips by default", "", "--- SKIP", true},
		{"fails where rights are required", "1", "--- FAIL", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestMissing$", "-test.v") // #nosec G204 G702 -- this test binary.
			cmd.Env = append(os.Environ(), child+"=1", Env+"="+tt.env)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tt.ok || !strings.Contains(string(out), tt.want) || !strings.Contains(string(out), "no namespace: 7") {
				t.Errorf("err = %v, want success %v and %q with the reason in:\n%s", err, tt.ok, tt.want, out)
			}
		})
	}
}
