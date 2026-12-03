package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/vibeslop/rustle-mcp/v2/internal/fetch"
)

type roundTrip func(req *http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// fakeReleases serves GitHub's release downloads from files, and records what was asked.
type fakeReleases struct {
	latest string
	files  map[string][]byte
	asked  []string
}

func (f *fakeReleases) install(t *testing.T) {
	fetch.SetTransport(roundTrip(func(req *http.Request) (*http.Response, error) {
		url := req.URL.String()
		f.asked = append(f.asked, url)
		answer := &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("Not Found")), Request: req}
		if url == releases+"/latest" {
			answer.StatusCode = 302
			answer.Header.Set("Location", releases+"/tag/"+f.latest)
		} else if data, ok := f.files[url]; ok {
			answer.StatusCode = 200
			answer.Body = io.NopCloser(bytes.NewReader(data))
			answer.ContentLength = int64(len(data))
		} else if strings.Contains(url, "/releases/tag/") {
			answer.StatusCode = 200
		}
		return answer, nil
	}))
	t.Cleanup(func() { fetch.SetTransport(nil) })
}

// publish adds a release's archive for one platform, with its checksum.
func (f *fakeReleases) publish(tag, goos, goarch string, program []byte) {
	name := "rustle-mcp_" + goos + "_" + goarch
	var archive bytes.Buffer
	file := name + ".tar.gz"
	if goos == "windows" {
		file = name + ".zip"
		z := zip.NewWriter(&archive)
		w, _ := z.Create(name + "/rustle-mcp.exe")
		w.Write(program)
		w, _ = z.Create(name + "/README.md")
		w.Write([]byte("readme"))
		z.Close()
	} else {
		gz := gzip.NewWriter(&archive)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0o755})
		tw.WriteHeader(&tar.Header{Name: name + "/rustle-mcp", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(program))})
		tw.Write(program)
		tw.Close()
		gz.Close()
	}
	sum := sha256.Sum256(archive.Bytes())
	base := releases + "/download/" + tag + "/"
	f.files[base+file] = archive.Bytes()
	f.files[base+"checksums.txt"] = append(f.files[base+"checksums.txt"], fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), file)...)
}

func installed(t *testing.T, name, content string) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(exe, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

func contents(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// noDeployments points the user config folder at an empty one.
func noDeployments(t *testing.T) string {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("AppData", dir)
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func TestUpdateInstallsTheLatestReleaseAfterCheckingIt(t *testing.T) {
	noDeployments(t)
	f := &fakeReleases{latest: "v2.0.0", files: map[string][]byte{}}
	f.publish("v2.0.0", "linux", "amd64", []byte("new program"))
	f.publish("v2.0.0", "darwin", "arm64", []byte("other platform"))
	f.install(t)
	exe := installed(t, "rustle-mcp", "old program")
	var out bytes.Buffer
	if err := updateTo(context.Background(), updateTarget{exe, "linux", "amd64", "1.2.0"}, "", &out); err != nil {
		t.Fatal(err)
	}
	if got := contents(t, exe); got != "new program" {
		t.Errorf("binary is %q", got)
	}
	// Windows has no executable bit to check.
	if info, _ := os.Stat(exe); runtime.GOOS != "windows" && info.Mode().Perm()&0o100 == 0 {
		t.Errorf("binary mode %v", info.Mode())
	}
	if _, err := os.Stat(exe + ".new"); !os.IsNotExist(err) {
		t.Error("the .new file was left behind")
	}
	text := out.String()
	for _, want := range []string{"from 1.2.0 to 2.0.0", "CHANGELOG.md#v200"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "deploy") {
		t.Errorf("deploy mentioned with no deployments:\n%s", text)
	}
}

func TestUpdateRefusesADownloadThatDoesNotMatchItsChecksum(t *testing.T) {
	noDeployments(t)
	f := &fakeReleases{latest: "v2.0.0", files: map[string][]byte{}}
	f.publish("v2.0.0", "darwin", "arm64", []byte("new program"))
	archive := releases + "/download/v2.0.0/rustle-mcp_darwin_arm64.tar.gz"
	f.files[archive] = append(bytes.Clone(f.files[archive]), 0)
	f.install(t)
	exe := installed(t, "rustle-mcp", "old program")
	err := updateTo(context.Background(), updateTarget{exe, "darwin", "arm64", "1.2.0"}, "", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "does not match its checksum") {
		t.Fatalf("error %v", err)
	}
	if got := contents(t, exe); got != "old program" {
		t.Errorf("binary replaced with %q", got)
	}
	entries, _ := os.ReadDir(filepath.Dir(exe))
	if len(entries) != 1 {
		t.Errorf("files left: %v", entries)
	}
}

func TestUpdateOnWindowsMovesTheRunningBinaryAside(t *testing.T) {
	noDeployments(t)
	f := &fakeReleases{files: map[string][]byte{}}
	f.publish("v2.1.0", "windows", "arm64", []byte("new program"))
	f.install(t)
	exe := installed(t, "rustle-mcp.exe", "old program")
	if err := os.WriteFile(exe+".old", []byte("older program"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := updateTo(context.Background(), updateTarget{exe, "windows", "arm64", "2.0.0"}, "2.1.0", io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, old := contents(t, exe), contents(t, exe+".old"); got != "new program" || old != "old program" {
		t.Errorf("binary %q, .old %q", got, old)
	}
	// The version given is downloaded directly, without asking for the latest.
	if slices.Contains(f.asked, releases+"/latest") {
		t.Errorf("asked %v", f.asked)
	}
}

func TestUpdateSaysWhenThereIsNothingToDo(t *testing.T) {
	noDeployments(t)
	f := &fakeReleases{latest: "v2.0.0", files: map[string][]byte{}}
	f.install(t)
	exe := installed(t, "rustle-mcp", "program")
	var out bytes.Buffer
	if err := updateTo(context.Background(), updateTarget{exe, "linux", "arm64", "2.0.0"}, "", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "2.0.0 is already installed") || slices.ContainsFunc(f.asked, func(url string) bool { return strings.Contains(url, "/download/") }) {
		t.Errorf("output %q after asking %v", out.String(), f.asked)
	}
	err := updateTo(context.Background(), updateTarget{exe, "linux", "arm64", "2.0.0"}, "9.9.9", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "v9.9.9 has no checksums.txt") {
		t.Errorf("a missing version: %v", err)
	}
	for _, bad := range []string{"latest", "2.0", "v2.0.0-rc1"} {
		if err := updateTo(context.Background(), updateTarget{exe, "linux", "arm64", "2.0.0"}, bad, io.Discard); err == nil || !strings.Contains(err.Error(), "not a version") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if err := updateTo(context.Background(), updateTarget{exe, "freebsd", "amd64", "2.0.0"}, "", io.Discard); err == nil {
		t.Error("a platform without a release was updated")
	}
	if got := contents(t, exe); got != "program" {
		t.Errorf("binary replaced with %q", got)
	}
}

func TestUpdateRemindsToRedeploy(t *testing.T) {
	config := noDeployments(t)
	folder := filepath.Join(config, "rustle-mcp")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"rustle-mcp", "team-rustle"} {
		if err := os.WriteFile(filepath.Join(folder, "vercel-"+name+".token"), []byte(strings.Repeat("a", 48)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeReleases{latest: "v2.0.0", files: map[string][]byte{}}
	f.publish("v2.0.0", "linux", "amd64", []byte("new program"))
	f.install(t)
	var out bytes.Buffer
	if err := updateTo(context.Background(), updateTarget{installed(t, "rustle-mcp", "old"), "linux", "amd64", "dev"}, "", &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"from a development build to 2.0.0", "\n  rustle-mcp deploy\n", "\n  rustle-mcp deploy --name team-rustle\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}
