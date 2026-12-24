package docs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	// releaseKeyFile switches signing on (ADR 0052).
	releaseKeyFile = "security/release-key.pub"
	// checkSignature and checkSums are how an operator checks a download.
	checkSignature = "openssl dgst -sha256 -verify "
	checkSums      = "sha256sum -c "
)

// unsigned is how a page says that there is nothing to verify yet.
var unsigned = regexp.MustCompile(`(?i)\bno release is\s+signed\s+yet\b`)

// TestGuidesSayWhetherReleasesAreSigned checks that the pages that install or
// upgrade OBIE tell the truth about signatures: while the repository holds no
// release key, that no release is signed; with a key, how to check the
// signature, before the checksums and never without.
func TestGuidesSayWhetherReleasesAreSigned(t *testing.T) {
	_, err := os.Stat(filepath.Join(repoRoot, releaseKeyFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	signed := err == nil
	pages := map[string]bool{ // whether the page installs from the archive
		"README.md":                           true,
		"documentation/getting-started.md":    true,
		"documentation/guides/upgrade.md":     true,
		"documentation/operations/install.md": true,
		"documentation/operations/verify.md":  true,
		"documentation/capabilities.md":       false,
		"SECURITY.md":                         false,
		"security/README.md":                  false,
	}
	for page, installs := range pages {
		text := readRepoFile(t, page)
		if says := unsigned.MatchString(text); says == signed {
			t.Errorf("%s: says that no release is signed yet: %v; %s exists: %v", page, says, releaseKeyFile, signed)
		}
		if !installs {
			continue
		}
		// Once a page checks the signature, it does so before the sums.
		signature, sums := strings.Index(text, checkSignature), strings.Index(text, "\n"+checkSums)
		if signed && signature < 0 {
			t.Errorf("%s installs a signed release without %q", page, checkSignature)
		}
		if signature >= 0 && sums < signature {
			t.Errorf("%s checks the checksums before their signature", page)
		}
	}
	// The pages for operators who install and upgrade show how already.
	for _, page := range []string{"documentation/guides/upgrade.md", "documentation/operations/install.md", "documentation/operations/verify.md"} {
		if !strings.Contains(readRepoFile(t, page), checkSignature) {
			t.Errorf("%s does not show %q", page, checkSignature)
		}
	}
}
