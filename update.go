package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/vibeslop/rustle-mcp/v2/internal/fetch"
)

const updateHelp = `rustle-mcp update [version]: replace this binary with a release.

Downloads the latest release, or the version given (2.0.0), for this platform, checks
it against the release's checksums and puts it where this binary is. Clients keep the
server they started until they restart it. Nothing updates on its own.
`

// releases is where install.sh, install.ps1 and update download from.
const releases = "https://github.com/vibeslop/rustle-mcp/releases"

// changelog is the changelog's section for a version, as GitHub anchors "## v2.0.0".
func changelog(tag string) string {
	return "https://github.com/vibeslop/rustle-mcp/blob/main/CHANGELOG.md#" + strings.ReplaceAll(tag, ".", "")
}

func update(argv []string) int {
	want := ""
	for _, arg := range argv {
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Print(updateHelp)
			return 0
		case want == "" && !strings.HasPrefix(arg, "-"):
			want = arg
		default:
			fmt.Print(updateHelp)
			return 2
		}
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "rustle: can't find this binary to replace: %v\n", err)
		return 1
	}
	// go run builds into a temporary folder that is gone when it exits.
	if strings.Contains(exe, "go-build") {
		fmt.Fprintln(os.Stderr, "rustle: update replaces an installed binary, and this one was built by go run. Install with install.sh or install.ps1, or run go run github.com/vibeslop/rustle-mcp/v2@latest.")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	target := updateTarget{exe: exe, goos: runtime.GOOS, goarch: runtime.GOARCH, current: versionString()}
	if err := updateTo(ctx, target, want, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "rustle: %v\n", err)
		return 1
	}
	return 0
}

// updateTarget is the binary an update replaces, and the platform it is for.
type updateTarget struct {
	exe, goos, goarch, current string
}

func updateTo(ctx context.Context, t updateTarget, want string, out io.Writer) error {
	if t.goos != "darwin" && t.goos != "linux" && t.goos != "windows" || t.goarch != "amd64" && t.goarch != "arm64" {
		return fmt.Errorf("there is no release built for %s/%s", t.goos, t.goarch)
	}
	tag, err := releaseTag(ctx, want)
	if err != nil {
		return err
	}
	if "v"+t.current == tag {
		fmt.Fprintf(out, "rustle-mcp %s is already installed at %s\n", t.current, t.exe)
		return nil
	}
	name := "rustle-mcp_" + t.goos + "_" + t.goarch
	archive := name + ".tar.gz"
	binary := "rustle-mcp"
	if t.goos == "windows" {
		archive, binary = name+".zip", "rustle-mcp.exe"
	}
	base := releases + "/download/" + tag + "/"
	sums, err := download(ctx, base+"checksums.txt", tag)
	if err != nil {
		return err
	}
	expected := ""
	for _, line := range strings.Split(string(sums), "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == archive {
			expected = strings.ToLower(fields[0])
		}
	}
	if expected == "" {
		return fmt.Errorf("%s's checksums.txt lists no %s", tag, archive)
	}
	data, err := download(ctx, base+archive, tag)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != expected {
		return fmt.Errorf("%s does not match its checksum in %s's checksums.txt, so nothing was replaced", archive, tag)
	}
	program, err := unpack(data, archive, name+"/"+binary)
	if err != nil {
		return err
	}
	if err := replace(t.exe, program, t.goos == "windows"); err != nil {
		return err
	}
	from := t.current
	if from == "dev" {
		from = "a development build"
	}
	fmt.Fprintf(out, "Updated rustle-mcp from %s to %s at %s\n", from, strings.TrimPrefix(tag, "v"), t.exe)
	fmt.Fprintf(out, "What changed: %s\n", changelog(tag))
	fmt.Fprintln(out, "Clients use the new version once they restart the server.")
	if names := deployments(); len(names) > 0 {
		fmt.Fprintf(out, "Your Vercel deployments run the version they were deployed with. To move them to %s, run:\n", strings.TrimPrefix(tag, "v"))
		for _, name := range names {
			if name == "rustle-mcp" {
				fmt.Fprintln(out, "  rustle-mcp deploy")
			} else {
				fmt.Fprintf(out, "  rustle-mcp deploy --name %s\n", name)
			}
		}
	}
	return nil
}

// releaseTag is the tag of the version asked for, or of the latest release, which GitHub
// names by redirecting releases/latest to it.
func releaseTag(ctx context.Context, want string) (string, error) {
	if want != "" {
		tag := "v" + strings.TrimPrefix(want, "v")
		if !release.MatchString(tag) {
			return "", fmt.Errorf("%q is not a version: pass one like 2.0.0", want)
		}
		return tag, nil
	}
	r, err := fetch.Get(ctx, releases+"/latest", fetch.Options{Method: "HEAD", What: "GitHub"})
	if err != nil {
		return "", fmt.Errorf("can't find the latest release: %v", err)
	}
	tag := path.Base(r.URL)
	if !release.MatchString(tag) {
		return "", fmt.Errorf("can't find the latest release: GitHub sent %s", r.URL)
	}
	return tag, nil
}

func download(ctx context.Context, url, tag string) ([]byte, error) {
	r, err := fetch.Get(ctx, url, fetch.Options{What: "GitHub", Limit: 128 << 20, Timeout: 2 * time.Minute, Allow: []int{404}})
	if err != nil {
		return nil, fmt.Errorf("can't download %s: %v", url, err)
	}
	if r.Status == 404 {
		return nil, fmt.Errorf("%s has no %s: see %s for the versions there are", tag, path.Base(url), releases)
	}
	return r.Body, nil
}

// unpack is the file at name in a release archive.
func unpack(data []byte, archive, name string) ([]byte, error) {
	missing := fmt.Errorf("%s has no %s", archive, name)
	if strings.HasSuffix(archive, ".zip") {
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, fmt.Errorf("%s is not a zip: %v", archive, err)
		}
		for _, f := range z.File {
			if f.Name == name {
				r, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer r.Close()
				return io.ReadAll(r)
			}
		}
		return nil, missing
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%s is not gzipped: %v", archive, err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, missing
		}
		if err != nil {
			return nil, fmt.Errorf("%s is damaged: %v", archive, err)
		}
		if h.Name == name && h.Typeflag == tar.TypeReg {
			return io.ReadAll(tr)
		}
	}
}

// replace puts program at exe as install.sh and install.ps1 do. The file is replaced, not
// rewritten, so a running server keeps the binary it started with. Windows can't replace
// a running program but can rename it, so the old one moves aside to .old first.
func replace(exe string, program []byte, windows bool) error {
	fresh := exe + ".new"
	if err := os.WriteFile(fresh, program, 0o755); err != nil {
		return fmt.Errorf("can't write next to %s: %v", exe, err)
	}
	if windows {
		old := exe + ".old"
		_ = os.Remove(old)
		if err := os.Rename(exe, old); err != nil && !errors.Is(err, os.ErrNotExist) {
			os.Remove(fresh)
			return fmt.Errorf("can't move %s aside: %v", exe, err)
		}
	}
	if err := os.Rename(fresh, exe); err != nil {
		os.Remove(fresh)
		return fmt.Errorf("can't replace %s: %v", exe, err)
	}
	return nil
}

// deployments are the Vercel projects deploy made from this machine, named by the token
// files deployToken keeps.
func deployments() []string {
	config, err := os.UserConfigDir()
	if err != nil {
		config = os.TempDir()
	}
	files, _ := filepath.Glob(filepath.Join(config, "rustle-mcp", "vercel-*.token"))
	var names []string
	for _, f := range files {
		names = append(names, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "vercel-"), ".token"))
	}
	return names
}
