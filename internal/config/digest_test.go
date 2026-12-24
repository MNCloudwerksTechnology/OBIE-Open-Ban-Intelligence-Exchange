package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestDigest: the digest depends on what a configuration says, not on how it
// is written, and covers every key, the roster entries and what the caller
// adds.
func TestDigest(t *testing.T) {
	dir := t.TempDir()
	roster := filepath.Join(dir, "roster.yaml")
	const peer = "  - {peer_id: 12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf, name: alpha, weight: 1}\n"
	write(t, roster, "peers:\n"+peer+"...\n")
	load := func(text string) *File {
		t.Helper()
		f, err := LoadFile(write(t, filepath.Join(dir, "obie.yaml"), text))
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	base := "roster: {files: [" + roster + "]}\n"
	first := load(base)
	digest := first.Digest()
	if !strings.HasPrefix(digest, "sha256:") || len(digest) != len("sha256:")+64 {
		t.Errorf("Digest = %q", digest)
	}
	if got := load("# a comment\nroster:\n  files:\n    - " + roster + "\ndecision:\n  quorum: 2 # the default\n").Digest(); got != digest {
		t.Error("spelling and defaults written out change the digest")
	}
	if first.Digest("x") == digest || first.Digest("x") == first.Digest("y") {
		t.Error("what the caller adds does not count")
	}
	write(t, roster, "peers:\n"+strings.Replace(peer, "weight: 1", "weight: 0.5", 1)+"...\n")
	if load(base).Digest() == digest {
		t.Error("a changed roster entry does not change the digest")
	}
	for _, s := range Settings() {
		cfg := *first.Config
		v, _ := cfg.field(s.Key)
		switch v.Kind().String() {
		case "string":
			v.SetString("other")
		case "bool":
			v.SetBool(!v.Bool())
		case "int", "int64":
			v.SetInt(v.Int() + 1)
		case "float64":
			v.SetFloat(v.Float() + 1)
		case "slice":
			v.SetZero()
			if slices.Equal([]string{(&cfg).YAML(s.Key)}, []string{first.Config.YAML(s.Key)}) {
				continue // empty by default
			}
		default:
			t.Fatalf("%s: kind %s", s.Key, v.Kind())
		}
		if (&File{Config: &cfg, rosters: first.rosters}).Digest() == digest {
			t.Errorf("a change of %s does not change the digest", s.Key)
		}
	}
}

// TestCheckFileNamesEveryProblem: the mistakes of the file and of all roster
// files come together.
func TestCheckFileNamesEveryProblem(t *testing.T) {
	dir := t.TempDir()
	cut := write(t, filepath.Join(dir, "cut.yaml"), "peers: []\n")
	missing, missing2 := filepath.Join(dir, "missing.yaml"), filepath.Join(dir, "missing2.yaml")
	main := write(t, filepath.Join(dir, "obie.yaml"),
		"node: {mode: block}\ndecision: {quorum: 0}\nroster: {files: ["+cut+", "+missing+", relative.yaml]}\nallowlist: {files: [/a]}\n")
	f, err := CheckFile(main)
	if f == nil || !slices.Equal(f.Config.Allowlist.Files, []string{"/a"}) {
		t.Fatalf("CheckFile = %+v; want what could be decoded", f)
	}
	var got []string
	for _, p := range ProblemsOf(err) {
		got = append(got, strings.TrimPrefix(p.File, dir)+" "+p.Path)
	}
	if want := []string{" node.mode", " roster.files[2]", " decision.quorum", "/cut.yaml (document)", "/missing.yaml "}; !slices.Equal(got, want) {
		t.Errorf("problems = %q, want %q", got, want)
	}
	if f, err := LoadFile(main); f != nil || err == nil {
		t.Errorf("LoadFile = %v, %v; want no file", f, err)
	}

	// Two unreadable files are two problems, one stays a RosterError.
	write(t, main, "roster: {files: ["+missing+", "+missing2+"]}\n")
	if _, err := LoadFile(main); len(ProblemsOf(err)) != 2 || !strings.Contains(err.Error(), missing2) {
		t.Errorf("two missing files: %v", err)
	}
	write(t, main, "roster: {files: ["+missing+"]}\n")
	var roster *RosterError
	if _, err := LoadFile(main); !errors.As(err, &roster) || len(ProblemsOf(err)) != 1 || ProblemsOf(err)[0].File != missing {
		t.Errorf("one missing file: %v", err)
	}
	if f, err := CheckFile(missing); f != nil || len(ProblemsOf(err)) != 1 {
		t.Errorf("no configuration file: %v, %v", f, err)
	}
	if ProblemsOf(nil) != nil {
		t.Error("ProblemsOf(nil) is not empty")
	}
}

// TestDigestSeesNamedAllowlist: adding a host or a provider set is another
// configuration, and the digest does not need the file of the set.
func TestDigestSeesNamedAllowlist(t *testing.T) {
	digest := func(allowlist string) string {
		path := filepath.Join(t.TempDir(), "obie.yaml")
		if err := os.WriteFile(path, []byte("allowlist: "+allowlist+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := LoadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return f.Digest()
	}
	seen := map[string]string{}
	for _, allowlist := range []string{"{}", "{hosts: [{name: Office, host: office.example.org}]}",
		"{hosts: [{name: Office, host: vpn.example.org}]}", "{sets: [/etc/obie/cdn.yaml]}"} {
		d := digest(allowlist)
		if other, dup := seen[d]; dup {
			t.Errorf("%s and %s have the same digest", allowlist, other)
		}
		seen[d] = allowlist
	}
}
