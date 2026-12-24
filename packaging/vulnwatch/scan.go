package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

var (
	platforms = []string{"amd64", "arm64"}
	programs  = []string{"obied", "obiectl"}
)

// maxProgram bounds a program unpacked from an archive.
const maxProgram = 512 << 20

// finding is a vulnerability in released files.
type finding struct {
	id string
	// names are its ID and every alias, sorted.
	names []string
	// where lists the components it is in, sorted.
	where []place
}

// place is a vulnerable component of a released file.
type place struct {
	version   string // of OBIE
	artifact  string // such as "obied (linux/amd64)" or "image (linux/arm64)"
	component string // module or package with its version
	fixed     string // the component's version with the fix, if known
}

// versions returns the versions of OBIE the finding is in.
func (f finding) versions() []string {
	var out []string
	for _, p := range f.where {
		if !slices.Contains(out, p.version) {
			out = append(out, p.version)
		}
	}
	return out
}

// scanner runs the scanners.
type scanner struct {
	image                              string
	govulncheck, db, osvScanner, crane string
	stderr                             io.Writer
}

// scanRelease scans the archives and the image of a release for both
// platforms. A file that is missing or cannot be scanned is an error: a scan
// that skips something would look like a clean one. The rest is scanned all
// the same, so that one broken file hides no finding in the others: the
// findings are valid with an error too.
func (s scanner) scanRelease(ctx context.Context, f *forge, r release) ([]finding, error) {
	dir, err := os.MkdirTemp("", "vulnwatch-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	sums, err := f.download(ctx, r, "SHA256SUMS")
	if err != nil {
		return nil, err
	}
	var found []finding
	var failed []error
	for _, arch := range platforms {
		here, err := s.scanArchive(ctx, f, r, sums, arch, filepath.Join(dir, arch))
		found, failed = append(found, here...), append(failed, err)
		here, err = s.scanImage(ctx, filepath.Join(dir, arch+".tar"), r.version(), arch)
		if err != nil {
			err = fmt.Errorf("image for linux/%s: %w", arch, err)
		}
		found, failed = append(found, here...), append(failed, err)
	}
	return found, errors.Join(failed...)
}

// scanArchive scans the programs in the archive of a release for one
// platform, unpacked into dir. Like scanRelease, it returns what it found
// with an error too.
func (s scanner) scanArchive(ctx context.Context, f *forge, r release, sums []byte, arch, dir string) ([]finding, error) {
	name := fmt.Sprintf("obie-%s-linux-%s.tar.gz", r.version(), arch)
	archive, err := f.download(ctx, r, name)
	if err != nil {
		return nil, err
	}
	if err := checkSum(sums, name, archive); err != nil {
		return nil, err
	}
	if err := unpack(archive, dir); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	var found []finding
	var failed []error
	for _, program := range programs {
		here, err := s.scanProgram(ctx, filepath.Join(dir, program), r.version(), fmt.Sprintf("%s (linux/%s)", program, arch))
		if err != nil {
			failed = append(failed, fmt.Errorf("%s in %s: %w", program, name, err))
		}
		found = append(found, here...)
	}
	return found, errors.Join(failed...)
}

// checkSum checks data against the line of SHA256SUMS for name.
func checkSum(sums []byte, name string, data []byte) error {
	sum := sha256.Sum256(data)
	for _, line := range strings.Split(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name {
			if fields[0] != hex.EncodeToString(sum[:]) {
				return fmt.Errorf("%s does not match SHA256SUMS", name)
			}
			return nil
		}
	}
	return fmt.Errorf("SHA256SUMS does not list %s", name)
}

// unpack writes the programs of a release archive into dir.
func unpack(archive []byte, dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	zipped, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return err
	}
	left := slices.Clone(programs)
	for r := tar.NewReader(zipped); len(left) > 0; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("the archive has no bin/%s", left[0])
		}
		if err != nil {
			return err
		}
		i := slices.Index(left, path.Base(h.Name))
		if h.Typeflag != tar.TypeReg || i < 0 || path.Base(path.Dir(h.Name)) != "bin" {
			continue
		}
		if h.Size > maxProgram {
			return fmt.Errorf("%s has %d bytes", h.Name, h.Size)
		}
		data, err := io.ReadAll(io.LimitReader(r, maxProgram))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, left[i]), data, 0o600); err != nil {
			return err
		}
		left = slices.Delete(left, i, i+1)
	}
	return nil
}

// scanProgram scans a program with govulncheck. It counts every module with
// a vulnerability, also if the vulnerable function is not in the program:
// saying so is the assessment.
func (s scanner) scanProgram(ctx context.Context, file, version, artifact string) ([]finding, error) {
	args := []string{"-mode=binary", "-format=json"}
	if s.db != "" {
		args = append(args, "-db="+s.db)
	}
	out, err := s.command(ctx, s.govulncheck, append(args, file)...)
	if err != nil {
		return nil, err
	}
	aliases := map[string][]string{}
	var found []finding
	// One finding for each function a vulnerability is in; one for each
	// component is enough.
	type key struct{ osv, module, version, fixed string }
	seen := map[key]bool{}
	scanned := false
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var m struct {
			Config *json.RawMessage `json:"config"`
			OSV    *struct {
				ID      string   `json:"id"`
				Aliases []string `json:"aliases"`
			} `json:"osv"`
			Finding *struct {
				OSV   string `json:"osv"`
				Fixed string `json:"fixed_version"`
				Trace []struct {
					Module  string `json:"module"`
					Version string `json:"version"`
				} `json:"trace"`
			} `json:"finding"`
		}
		if err := dec.Decode(&m); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("the output of govulncheck: %w", err)
		}
		switch {
		case m.Config != nil:
			scanned = true
		case m.OSV != nil:
			aliases[m.OSV.ID] = m.OSV.Aliases
		case m.Finding != nil && len(m.Finding.Trace) > 0:
			t := m.Finding.Trace[0]
			k := key{m.Finding.OSV, t.Module, t.Version, m.Finding.Fixed}
			if seen[k] {
				continue
			}
			seen[k] = true
			found = append(found, finding{id: m.Finding.OSV, names: []string{m.Finding.OSV},
				where: []place{{version: version, artifact: artifact, component: t.Module + " " + strings.TrimPrefix(t.Version, "v"), fixed: m.Finding.Fixed}}})
		}
	}
	if !scanned {
		return nil, errors.New("govulncheck printed no result")
	}
	for i := range found {
		found[i].names = append(found[i].names, aliases[found[i].id]...)
	}
	return found, nil
}

// scanImage scans the image of a release for one platform with osv-scanner:
// the packages of the base image and the programs.
func (s scanner) scanImage(ctx context.Context, file, version, arch string) ([]finding, error) {
	if _, err := s.command(ctx, s.crane, "pull", "--platform", "linux/"+arch, s.image+":"+version, file); err != nil {
		return nil, err
	}
	// 0 is nothing found, 1 something; 128, no package at all, is an error
	// like any other.
	out, err := s.command(ctx, s.osvScanner, "scan", "image", "--archive", file, "--format", "json")
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return nil, err
	}
	var result struct {
		Results *[]struct {
			Packages []struct {
				Package struct {
					Name    string `json:"name"`
					Version string `json:"version"`
				} `json:"package"`
				Groups []struct {
					IDs     []string `json:"ids"`
					Aliases []string `json:"aliases"`
				} `json:"groups"`
			} `json:"packages"`
		} `json:"results"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		return nil, fmt.Errorf("the output of osv-scanner: %w", err)
	}
	if result.Results == nil {
		return nil, errors.New("osv-scanner printed no result")
	}
	var found []finding
	for _, r := range *result.Results {
		for _, p := range r.Packages {
			for _, g := range p.Groups {
				if len(g.IDs) == 0 {
					continue
				}
				found = append(found, finding{id: g.IDs[0], names: append(slices.Clone(g.IDs), g.Aliases...),
					where: []place{{version: version, artifact: "image (linux/" + arch + ")", component: p.Package.Name + " " + p.Package.Version}}})
			}
		}
	}
	return found, nil
}

// command runs a scanner and returns its standard output.
func (s scanner) command(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- the pinned scanners of the Makefile.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		text := strings.TrimSpace(stderr.String())
		if len(text) > 500 {
			text = "..." + text[len(text)-500:]
		}
		return out, fmt.Errorf("%s: %w: %s", filepath.Base(name), err, text)
	}
	return out, nil
}

// merge joins findings that share a name, as the two scanners and the
// databases call one vulnerability differently, and sorts them.
func merge(found []finding) []finding {
	var out []finding
	for _, f := range found {
		for i := 0; i < len(out); {
			if !slices.ContainsFunc(out[i].names, func(n string) bool { return slices.Contains(f.names, n) }) {
				i++
				continue
			}
			f.names = append(slices.Clone(f.names), out[i].names...)
			slices.Sort(f.names)
			f.names = slices.Compact(f.names)
			f.where = append(f.where, out[i].where...)
			out = slices.Delete(out, i, i+1)
		}
		out = append(out, f)
	}
	for i := range out {
		f := &out[i]
		slices.Sort(f.names)
		f.names = slices.Compact(f.names)
		f.id = preferred(f.names)
		slices.SortFunc(f.where, func(a, b place) int {
			return strings.Compare(a.version+"\x00"+a.component+"\x00"+a.artifact+"\x00"+b2s(a.fixed == ""),
				b.version+"\x00"+b.component+"\x00"+b.artifact+"\x00"+b2s(b.fixed == ""))
		})
		f.where = slices.Compact(f.where)
	}
	slices.SortFunc(out, func(a, b finding) int { return strings.Compare(a.id, b.id) })
	return out
}

func b2s(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// preferred picks the name a finding goes by: the same one, whichever
// scanner found it.
func preferred(names []string) string {
	for _, prefix := range []string{"GO-", "CVE-", "GHSA-"} {
		for _, n := range names {
			if strings.HasPrefix(n, prefix) {
				return n
			}
		}
	}
	return names[0]
}
