//go:build signing && linux

package packaging_test

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// signing runs the release scripts for one release of a copy of this
// repository that holds a throw-away release key.
type signing struct {
	t       *testing.T
	clone   string
	version string
	forge   *fakeForge
	image   string // without a tag, in the project's registry
	crane   string
	cosign  string
	// artifacts is the directory of the built release.
	artifacts string
}

// TestSignedRelease takes a release through the whole procedure of ADR 0052
// with a throw-away key, a fake forge and registries of its own on this
// machine: CI's part leaves a draft and no tag latest; the maintainer's part
// refuses an image that is not built from the tag, signs, publishes and moves
// latest. Then it runs the commands of documentation/operations/verify.md: a
// tampered file and an unsigned image fail, and the signature still verifies
// in a second registry with the first one gone.
func TestSignedRelease(t *testing.T) {
	s := &signing{t: t, crane: os.Getenv("CRANE"), cosign: os.Getenv("COSIGN")}
	if s.crane == "" || s.cosign == "" {
		t.Fatal("CRANE and COSIGN are not set; run the check with make signing-check")
	}
	private, public := writeKeyPair(t)
	project, stopProject := s.registry()
	mirror, _ := s.registry()
	s.image = project + "/acme/obie"
	s.version = describedVersion(t)
	s.cloneWithKey(public)
	s.forge = newFakeForge(t, false)
	s.forge.tag = "v" + s.version

	// What the release workflow does.
	digest := s.buildImage()
	s.must("packaging/check-image-sbom.sh", s.image+"@"+digest)
	s.must("make", "release", "VERSION="+s.version)
	s.artifacts = filepath.Join(s.clone, "dist", "release")
	s.must("packaging/publish-release.sh", s.artifacts)
	if r := s.forge.current(); r["draft"] != true {
		t.Fatalf("the release is not a draft: %v", r)
	}
	verify := command(t, "cosign verify ")
	verify = strings.NewReplacer("cosign ", s.cosign+" ", "obie-release-key.pub", public, "version=0.1.0", "version="+s.version).Replace(verify)
	on := func(verify, ref string) string {
		return regexp.MustCompile(`\S+$`).ReplaceAllString(verify, ref)
	}
	s.fails("no signatures found", "sh", "-c", on(verify, s.image+":"+s.version))

	// The maintainer's part. Nothing is published before the signatures.
	signDir := filepath.Join(t.TempDir(), "to-sign")
	s.fails("holds nothing to attach", "packaging/sign-release.sh", "attach", s.version, signDir)
	t.Setenv("INTEROP_NAME", "")
	s.fails("needs the cross-test", "packaging/sign-release.sh", "prepare", s.version, signDir)
	t.Setenv("INTEROP_NAME", "obied "+s.version) // in place of another implementation
	t.Setenv("INTEROP_TARGET", "exit 1")
	s.refusesForeignImages(digest, signDir)
	s.refusesUnlistedFile(signDir)
	s.fails("the cross-test failed", "packaging/sign-release.sh", "prepare", s.version, signDir)
	s.fails("is not what \"prepare\" writes", "packaging/sign-release.sh", "sign", signDir, private)
	t.Setenv("INTEROP_TARGET", "test/interop/obied.sh")
	s.must("packaging/sign-release.sh", "prepare", s.version, signDir)
	s.fails("not signed yet", "packaging/sign-release.sh", "attach", s.version, signDir)
	if r := s.forge.current(); r["draft"] != true {
		t.Fatalf("published without a signature: %v", r)
	}
	if out, err := s.run(s.crane, "digest", s.image+":latest"); err == nil {
		t.Fatalf("latest moved before the image was signed: %s", out)
	}
	s.must("sh", filepath.Join(signDir, "sign-release.sh"), "sign", signDir, private)

	// An image that changed after "prepare" is not published.
	s.must(s.crane, "tag", s.image+"@"+s.platformDigest(digest, "amd64"), s.version)
	s.fails("has no image for linux/amd64", "packaging/sign-release.sh", "attach", s.version, signDir)
	s.must(s.crane, "tag", s.image+"@"+digest, s.version)

	s.must("packaging/sign-release.sh", "attach", s.version, signDir)
	if r := s.forge.current(); r["draft"] != false {
		t.Errorf("the signed release is still a draft: %v", r)
	}
	if got := strings.TrimSpace(s.must(s.crane, "digest", s.image+":latest")); got != digest {
		t.Errorf("latest is %s, want the signed image %s", got, digest)
	}
	// A second run changes nothing and succeeds; once a newer version is out,
	// it does not move latest back.
	s.must("packaging/sign-release.sh", "attach", s.version, signDir)
	s.must(s.crane, "tag", s.image+"@"+s.platformDigest(digest, "amd64"), "latest")
	s.forge.mu.Lock()
	s.forge.newer = "v99.10.0"
	s.forge.mu.Unlock()
	if out := s.must("packaging/sign-release.sh", "attach", s.version, signDir); !strings.Contains(out, "99.10.0 is published") {
		t.Errorf("attach does not say that latest stays:\n%s", out)
	}
	if got := strings.TrimSpace(s.must(s.crane, "digest", s.image+":latest")); got == digest {
		t.Error("latest moved back to an older version")
	}
	s.must(s.crane, "tag", s.image+"@"+digest, "latest")

	// What a user does: verify.md's commands.
	for _, ref := range []string{s.image + ":" + s.version, s.image + ":latest",
		s.image + "@" + s.platformDigest(digest, "amd64"), s.image + "@" + s.platformDigest(digest, "arm64")} {
		if out := s.must("sh", "-c", on(verify, ref)); !strings.Contains(out, "sha256:") {
			t.Errorf("cosign verify %s names no digest:\n%s", ref, out)
		}
	}
	s.fails("no matching signatures", "sh", "-c", on(strings.Replace(verify, "version="+s.version, "version=99.0.0", 1), s.image+":"+s.version))
	_, other := writeKeyPair(t)
	s.fails("no matching signatures", "sh", "-c", on(strings.Replace(verify, public, other, 1), s.image+":"+s.version))
	s.checksDownloads(public)

	// Into a private registry, which verifies on its own.
	copied := mirror + "/private/obie:" + s.version
	s.must("sh", "-c", strings.NewReplacer("cosign ", s.cosign+" ",
		"ghcr.io/mncloudwerkstechnology/obie:0.1.0", s.image+":"+s.version, "registry.example/obie:0.1.0", copied).
		Replace(command(t, "cosign copy ")))
	s.must(s.crane, "copy", s.image+":"+s.version, mirror+"/unsigned/obie:"+s.version)
	stopProject()
	s.must("sh", "-c", on(verify, copied))
	s.fails("no signatures found", "sh", "-c", on(verify, mirror+"/unsigned/obie:"+s.version))
}

// checksDownloads downloads the release as a user and checks it with the
// commands of verify.md, untouched and tampered with.
func (s *signing) checksDownloads(public string) {
	t := s.t
	signature, sums := command(t, "openssl dgst "), command(t, "sha256sum -c ")
	archive := "obie-" + s.version + "-linux-amd64.tar.gz"
	key, err := os.ReadFile(public) // #nosec G304 -- the test's own file.
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, tampered                string
		signatureFails, checksumFails bool
	}{
		{"untouched", "", false, false},
		{"tampered archive", archive, false, true},
		{"tampered checksums", "SHA256SUMS", true, false},
		{"tampered signature", "SHA256SUMS.sig", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			_, uploaded := s.forge.state()
			writeFile(t, filepath.Join(dir, "obie-release-key.pub"), string(key), 0o644)
			for _, name := range []string{archive, "SHA256SUMS", "SHA256SUMS.sig"} {
				data := uploaded[name]
				if data == "" {
					t.Fatalf("the release has no %s", name)
				}
				if name == tc.tampered {
					// One bit in the middle: openssl does not read what is
					// appended to a signature.
					changed := []byte(data)
					changed[len(changed)/2] ^= 1
					data = string(changed)
				}
				writeFile(t, filepath.Join(dir, name), data, 0o644)
			}
			run := func(line string) (string, error) {
				cmd := exec.Command("sh", "-c", line) // #nosec G204 -- a command of the documentation.
				cmd.Dir = dir
				out, err := cmd.CombinedOutput()
				return string(out), err
			}
			if out, err := run(signature); (err != nil) != tc.signatureFails || (err == nil) != strings.Contains(out, "Verified OK") {
				t.Errorf("%s: %v, want failure %v:\n%s", signature, err, tc.signatureFails, out)
			}
			if out, err := run(sums); (err != nil) != tc.checksumFails {
				t.Errorf("%s: %v, want failure %v:\n%s", sums, err, tc.checksumFails, out)
			}
		})
	}
}

// refusesForeignImages checks that "prepare" stops at an image that the
// release does not name, and at one whose program was replaced.
func (s *signing) refusesForeignImages(digest, dir string) {
	t := s.t
	layer := filepath.Join(t.TempDir(), "layer.tar")
	writeTar(t, layer, "usr/local/bin/obied", "not obied")
	tags := []string{}
	for _, arch := range []string{"amd64", "arm64"} {
		tag := s.image + ":foreign-" + arch
		s.must(s.crane, "append", "--platform", "linux/"+arch, "-b", s.image+"@"+digest, "-f", layer, "-t", tag)
		tags = append(tags, "-m", tag)
	}
	// The genuine image with one more platform: the signature would cover it.
	s.must(s.crane, append([]string{"index", "append", s.image + "@" + digest, "-t", s.image + ":" + s.version}, tags[:2]...)...)
	s.fails("has other images than one for each platform", "packaging/sign-release.sh", "prepare", s.version, dir)

	s.must(s.crane, append([]string{"index", "append", "-t", s.image + ":" + s.version}, tags...)...)
	s.fails("does not name the image", "packaging/sign-release.sh", "prepare", s.version, dir)

	s.forge.mu.Lock()
	body := s.forge.release["body"]
	s.forge.release["body"] = strings.ReplaceAll(body.(string), digest, strings.TrimSpace(s.must(s.crane, "digest", s.image+":"+s.version)))
	s.forge.mu.Unlock()
	s.fails("obied in the image for linux/amd64 is not the one built from", "packaging/sign-release.sh", "prepare", s.version, dir)

	s.forge.mu.Lock()
	s.forge.release["body"] = body
	s.forge.mu.Unlock()
	s.must(s.crane, "tag", s.image+"@"+digest, s.version)
}

// refusesUnlistedFile checks that "prepare" stops at a file in the draft that
// the signed checksums would not cover.
func (s *signing) refusesUnlistedFile(dir string) {
	const extra = "obie-extra.tar.gz"
	s.forge.mu.Lock()
	s.forge.uploaded[extra] = "not in SHA256SUMS"
	s.forge.mu.Unlock()
	s.fails("does not list: "+extra, "packaging/sign-release.sh", "prepare", s.version, dir)
	s.forge.mu.Lock()
	delete(s.forge.uploaded, extra)
	s.forge.mu.Unlock()
}

// describedVersion is the final version that release.sh builds.
func describedVersion(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../documentation/capabilities.md")
	if err != nil {
		t.Fatal(err)
	}
	m := describedRelease.FindSubmatch(data)
	if m == nil {
		t.Fatal("documentation/capabilities.md names no release as **OBIE x.y.z**")
	}
	return string(m[1])
}

// command returns the command of verify.md that starts with prefix.
func command(t *testing.T, prefix string) string {
	t.Helper()
	data, err := os.ReadFile("../documentation/operations/verify.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(prefix) + `.*$`).FindString(string(data))
	if m == "" {
		t.Fatalf("verify.md has no command %q", prefix)
	}
	return m
}

// cloneWithKey clones the repository with the working tree's changes, adds
// the public key and tags the result.
func (s *signing) cloneWithKey(public string) {
	t := s.t
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	s.clone = filepath.Join(t.TempDir(), "repo")
	script := `git clone -q --shared --no-tags . "$1"
git ls-files -z -co --exclude-standard | xargs -0 sh -c 'for f; do [ ! -f "$f" ] || printf "%s\0" "$f"; done' _ | tar --null -T - -cf - | tar -xf - -C "$1"
cp "$2" "$1/security/release-key.pub"
mkdir -p "$1/bin" && ln -s "$PWD/bin/tools" "$1/bin/tools"
cd "$1"
git add -A && git -c user.name=test -c user.email=test@example.org -c commit.gpgsign=false commit -q -m "add a throw-away release key"
git -c user.name=test -c user.email=test@example.org -c tag.gpgsign=false tag -a "$3" -m test`
	cmd := exec.Command("sh", "-ec", script, "_", s.clone, public, "v"+s.version) // #nosec G204 -- the test's own script.
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cloning the repository: %v\n%s", err, out)
	}
}

// registry starts a registry on this machine and returns its address and
// how to stop it.
func (s *signing) registry() (address string, stop func()) {
	t := s.t
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address = l.Addr().String()
	_ = l.Close()
	cmd := exec.Command(s.crane, "registry", "serve", "--address", address) // #nosec G204 G702 -- the pinned crane.
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop = func() {
		if !stopped {
			stopped = true
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}
	t.Cleanup(stop)
	for range 100 {
		if resp, err := http.Get("http://" + address + "/v2/"); err == nil { // #nosec G107 -- the registry just started.
			_ = resp.Body.Close()
			return address, stop
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the registry does not answer")
	return "", nil
}

// buildImage builds the image as release.yml does, pushes it with the
// version's tag only and returns its digest.
func (s *signing) buildImage() string {
	t := s.t
	workflow, err := os.ReadFile("../.gitea/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	sbom := regexp.MustCompile(`(?m)^ +sbom: (generator=\S+@sha256:[0-9a-f]{64})$`).FindSubmatch(workflow)
	if sbom == nil {
		t.Fatal("release.yml builds the image without a component list")
	}
	builder := fmt.Sprintf("obie-signing-check-%d", os.Getpid())
	// The host's network, so that the builder reaches the registry.
	s.must("docker", "buildx", "create", "--name", builder, "--driver", "docker-container", "--driver-opt", "network=host")
	t.Cleanup(func() { _, _ = s.run("docker", "buildx", "rm", builder) })
	metadata := filepath.Join(t.TempDir(), "metadata.json")
	s.must("docker", "buildx", "build", "--quiet", "--builder", builder, "--platform", "linux/amd64,linux/arm64",
		"--build-arg", "VERSION="+s.version, "--sbom="+string(sbom[1]), "--provenance=mode=min",
		"-t", s.image+":"+s.version, "--metadata-file", metadata, "--push", ".")
	data, err := os.ReadFile(metadata) // #nosec G304 -- the test's own file.
	if err != nil {
		t.Fatal(err)
	}
	var built struct {
		Digest string `json:"containerimage.digest"`
	}
	if err := json.Unmarshal(data, &built); err != nil || built.Digest == "" {
		t.Fatalf("buildx names no digest: %v\n%s", err, data)
	}
	s.t.Setenv("IMAGE", s.image)
	s.t.Setenv("IMAGE_DIGEST", built.Digest)
	return built.Digest
}

// platformDigest returns the digest of the image for one platform.
func (s *signing) platformDigest(digest, arch string) string {
	return strings.TrimSpace(s.must(s.crane, "digest", "--platform", "linux/"+arch, s.image+"@"+digest))
}

// run runs a command in the clone, outside "CI", with the fake forge.
func (s *signing) run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...) // #nosec G204 G702 -- the repository's scripts and pinned tools.
	if strings.HasPrefix(name, "packaging/") {
		cmd.Path = filepath.Join(s.clone, name)
		cmd.Err = nil
	}
	cmd.Dir = s.clone
	cmd.Env = append(os.Environ(), "CI=", "GITHUB_ACTIONS=")
	if s.forge != nil {
		cmd.Env = append(cmd.Env, s.forge.env()...)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (s *signing) must(name string, args ...string) string {
	s.t.Helper()
	out, err := s.run(name, args...)
	if err != nil {
		s.t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return out
}

// fails runs a command that must fail and say why.
func (s *signing) fails(why, name string, args ...string) {
	s.t.Helper()
	out, err := s.run(name, args...)
	if err == nil || !strings.Contains(out, why) {
		s.t.Fatalf("%s %s: %v, want a failure that says %q:\n%s", name, strings.Join(args, " "), err, why, out)
	}
}

func writeTar(t *testing.T, path, name, content string) {
	t.Helper()
	f, err := os.Create(path) // #nosec G304 -- the test's own file.
	if err != nil {
		t.Fatal(err)
	}
	w := tar.NewWriter(f)
	if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}
